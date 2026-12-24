package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// 多副本并发认领，无重复投递
// =============================================================================

// TestWorker_Claim_MultiInstanceSingleWinner 断言 claim 的 WHERE 条件竞争语义：
// 两个副本对同一行并发认领时，只有一个能拿到 RowsAffected=1（另一实例 0 → 跳过）。
func TestWorker_Claim_MultiInstanceSingleWinner(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mock.MatchExpectationsInOrder(false)

	// 无序匹配：并发下两条认领事务的到达顺序不影响断言
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(sqlmock.AnyArg(), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1)) // 副本 A 认领成功
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(sqlmock.AnyArg(), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 0)) // 副本 B 未命中
	mock.ExpectCommit()

	// 两个 Worker 共享同一 DB，模拟多副本（user-svc helm replicaCount: 2）
	workers := []*Worker{newTestWorker(t, sqlDB), newTestWorker(t, sqlDB)}

	var wg sync.WaitGroup
	claimed := make([]bool, len(workers))
	claimErrs := make([]error, len(workers))
	for i, w := range workers {
		// Go 1.22+ 循环变量每轮独立，可直接捕获；WaitGroup.Go 替代 Add/Done 三件套
		wg.Go(func() {
			claimed[i], claimErrs[i] = w.claim(context.Background(), "evt-1")
		})
	}
	wg.Wait()

	for i := range workers {
		require.NoError(t, claimErrs[i])
	}
	winners := 0
	for _, c := range claimed {
		if c {
			winners++
		}
	}
	assert.Equal(t, 1, winners, "多副本并发认领必须恰好一个成功（OB3：无重复投递、无漏投）")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestWorker_Claim_AlreadyClaimedRowIsSkipped 已落入退避窗口（next_retry_at 在未来）
// 的记录不被认领：WHERE 子句复述 poll 条件，避免重复投递。
func TestWorker_Claim_AlreadyClaimedRowIsSkipped(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(sqlmock.AnyArg(), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	claimed, err := w.claim(context.Background(), "evt-1")
	require.NoError(t, err)
	assert.False(t, claimed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_Claim_SQLGuardsAggregatePredecessor(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target LEFT JOIN outbox AS predecessor FORCE INDEX \(idx_aggregate_pending\).*predecessor\.published_at IS NULL.*predecessor\.created_at < target\.created_at.*predecessor\.id < target\.id.*target\.published_at IS NULL.*predecessor\.id IS NULL`).
		WithArgs(sqlmock.AnyArg(), "evt-2").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	claimed, err := w.claim(context.Background(), "evt-2")
	require.NoError(t, err)
	assert.False(t, claimed, "同一聚合仍有较早未发布记录时，后续记录不得被认领")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_Poll_SQLUsesDeterministicAggregateOrder(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	})
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+ORDER BY created_at ASC, id ASC LIMIT \?`).
		WithArgs(w.cfg.batchSize).
		WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox WHERE published_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	_, err := w.poll(context.Background())
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestWorker_Poll_NullTraceContextScans — span-less 写入路径落 NULL trace_context 时，
// poll 必须经 SQL 侧 COALESCE 兜底（database/sql 不支持 NULL → *json.RawMessage 直接
// 扫描，扫描失败会让整轮 poll 报错、该行永久卡住队列）。sqlmock 不执行 SQL，
// 故以锚定正则锁定 COALESCE 片段 + 兜底值行验证扫描链路。
func TestWorker_Poll_NullTraceContextScans(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	}).AddRow("evt-null", "agg-1", "OrderConfirmed", json.RawMessage(`{}`), 0,
		json.RawMessage(`{}`), time.Now(), nil, nil)
	mock.ExpectQuery(`(?s)SELECT .+COALESCE\(trace_context, '\{\}'\).+FROM outbox .+ORDER BY created_at ASC, id ASC LIMIT \?`).
		WithArgs(w.cfg.batchSize).
		WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox WHERE published_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	records, err := w.poll(context.Background())
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.NotNil(t, records[0].TraceContext, "COALESCE 兜底后扫描必须拿到非 nil 值")
	assert.NoError(t, mock.ExpectationsWereMet(), "COALESCE 片段缺失即此处失败")
}

// =============================================================================
// 退避：指数增长 + 0~20% 抖动 + clamp
// =============================================================================

func TestComputeNextDelay_ExponentialJitterAndClamp(t *testing.T) {
	const base = 1 * time.Second
	const max = 30 * time.Second

	// 第 1 次重试 = base × 2^0，含 0~20% 抖动
	d := computeNextDelay(1, base, max)
	assert.GreaterOrEqual(t, d, base)
	assert.LessOrEqual(t, d, base+base/5)

	// 第 5 次重试 = base × 2^4 = 16s，抖动上界 16s × 1.2（仍在 max 内）
	d = computeNextDelay(5, base, max)
	assert.GreaterOrEqual(t, d, 16*time.Second)
	assert.LessOrEqual(t, d, max)

	// 越过 max 与指数溢出（2^n 为 +Inf）一律 clamp 到 max
	assert.Equal(t, max, computeNextDelay(10, base, max))
	assert.Equal(t, max, computeNextDelay(1000, base, max))
}

// =============================================================================
// 已发布行分批清理
// =============================================================================

func TestWorker_CleanupPublished_BatchesUntilPartialBatch(t *testing.T) {
	initTestLogger(t) // 清理汇总走 logger.L().Info，需先初始化全局 logger
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	w.cfg.cleanupBatchSize = 2

	// 保留期截止点由 DB 侧时钟折算（`NOW() - INTERVAL 7 DAY`）：SQL 里是
	// DATE_SUB 表达式，第一个参数是「保留期微秒数」而非 Go 侧算好的时间点——
	// 后者在 Pod 时钟快于 DB 时会提前删除已发布行（缩短故障回溯窗口）。
	// 用例锁住两点：SQL 形状 + 保留期参数的**确切值**（newTestWorker 用默认 7天）。
	const wantRetentionMicros = int64(7 * 24 * time.Hour / time.Microsecond)
	mock.ExpectExec(`DELETE FROM outbox WHERE published_at IS NOT NULL AND published_at < DATE_SUB\(NOW\(3\), INTERVAL \? MICROSECOND\) LIMIT \?`).
		WithArgs(wantRetentionMicros, int64(2)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`DELETE FROM outbox WHERE published_at IS NOT NULL AND published_at < DATE_SUB\(NOW\(3\), INTERVAL \? MICROSECOND\) LIMIT \?`).
		WithArgs(wantRetentionMicros, int64(2)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	w.cleanupPublished(context.Background())

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_CleanupPublished_DBErrorDoesNotBlock(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectExec(`DELETE FROM outbox`).WillReturnError(errors.New("db down"))

	w.cleanupPublished(context.Background()) // 仅 WARN，不 panic、不重试风暴

	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// 耗尽入死信：第 10 次失败即移入 outbox_dead_letter
// =============================================================================

func TestWorker_HandlePublishError_MovesToDeadLetterAtMaxAttempts(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox_dead_letter").
		WithArgs(
			sqlmock.AnyArg(), "evt-1", "agg-1", "OrderConfirmed",
			json.RawMessage(`{"k":"v"}`), 10, json.RawMessage(`{}`),
			"kafka timeout", sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM outbox WHERE id").WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	record := &OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 9, // 本次失败后为第 10 次 → 耗尽
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}

	w.handlePublishError(context.Background(), record, errors.New("kafka timeout"))

	assert.Equal(t, 10, record.DeliveryAttempts)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// 关停顺序——producer 只在循环退出后关闭
// =============================================================================

// stubProducerBase 提供 sarama.SyncProducer 事务族方法的零值实现：
// 三个测试 stub（stubProducer / cancelOnFirstSendProducer / allFailCancelProducer）
// 共用，各 stub 只实现自身差异的 SendMessage / Close。
type stubProducerBase struct{}

func (stubProducerBase) SendMessages(msgs []*sarama.ProducerMessage) error { return nil }
func (stubProducerBase) TxnStatus() sarama.ProducerTxnStatusFlag           { return 0 }
func (stubProducerBase) IsTransactional() bool                             { return false }
func (stubProducerBase) BeginTxn() error                                   { return nil }
func (stubProducerBase) CommitTxn() error                                  { return nil }
func (stubProducerBase) AbortTxn() error                                   { return nil }

func (stubProducerBase) AddOffsetsToTxn(offsets map[string][]*sarama.PartitionOffsetMetadata, groupId string) error {
	return nil
}

func (stubProducerBase) AddOffsetsToTxnWithGroupMetadata(offsets map[string][]*sarama.PartitionOffsetMetadata, groupMetadata *sarama.ConsumerGroupMetadata) error {
	return nil
}

func (stubProducerBase) AddMessageToTxn(msg *sarama.ConsumerMessage, groupId string, metadata *string) error {
	return nil
}

func (stubProducerBase) AddMessageToTxnWithGroupMetadata(msg *sarama.ConsumerMessage, groupMetadata *sarama.ConsumerGroupMetadata, metadata *string) error {
	return nil
}

// stubProducer 记录「关闭后仍被调用 SendMessage」的违规，并可在发送中阻塞，
// 用于锁定 shutdown 的关闭顺序。
type stubProducer struct {
	stubProducerBase
	entered     chan struct{}
	enteredOnce sync.Once
	release     chan struct{}
	closed      atomic.Bool
	violation   atomic.Bool
}

func newStubProducer() *stubProducer {
	return &stubProducer{entered: make(chan struct{}), release: make(chan struct{})}
}

func (p *stubProducer) SendMessage(msg *sarama.ProducerMessage) (int32, int64, error) {
	if p.closed.Load() {
		p.violation.Store(true)
		return 0, 0, sarama.ErrClosedClient
	}
	p.enteredOnce.Do(func() { close(p.entered) })
	<-p.release
	return 0, 0, errors.New("kafka timeout")
}

func (p *stubProducer) Close() error { p.closed.Store(true); return nil }

// Closed 暴露 producer 是否已关闭，供断言「循环退出前不得关闭 producer」。
func (p *stubProducer) Closed() bool { return p.closed.Load() }

// TestComputeNextDelay_OverflowClampsToMax 指数乘积超出 int64 纳秒表示范围时
// 一律 clamp 到 max（否则负 next_retry_at 使退避失效、紧循环击穿 MaxAttempts）。
func TestComputeNextDelay_OverflowClampsToMax(t *testing.T) {
	const base = 1 * time.Second
	const max = 30 * time.Second

	assert.Equal(t, max, computeNextDelay(63, base, max))   // 2^62 × 1s > MaxInt64 纳秒
	assert.Equal(t, max, computeNextDelay(64, base, max))   // 2^63 × 1s 会溢出为负数
	assert.Equal(t, max, computeNextDelay(1000, base, max)) // 2^n 为 +Inf 分支
}

// cancelOnFirstSendProducer 首次发送时取消外部 ctx（模拟优雅关停信号在批次中途到达），
// 记录发送次数与「关闭后仍被发送」违规。
type cancelOnFirstSendProducer struct {
	stubProducerBase
	cancel    context.CancelFunc
	sends     atomic.Int32
	closed    atomic.Bool
	violation atomic.Bool
}

func (p *cancelOnFirstSendProducer) SendMessage(msg *sarama.ProducerMessage) (int32, int64, error) {
	if p.closed.Load() {
		p.violation.Store(true)
		return 0, 0, sarama.ErrClosedClient
	}
	if p.sends.Add(1) == 1 {
		p.cancel()
	}
	return 0, 0, nil
}

func (p *cancelOnFirstSendProducer) Close() error { p.closed.Store(true); return nil }

// TestWorker_Shutdown_DrainsBatchAfterCancel 验证优雅关停信号在批次中途到达时，
// 剩余记录仍应完成 claim→投递→标记（不得提前 return 放弃批次——已认领行会被
// claimTTL 锁 5 分钟才重新可见）。
func TestWorker_Shutdown_DrainsBatchAfterCancel(t *testing.T) {
	initTestLogger(t)

	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mock.MatchExpectationsInOrder(false)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	}).
		AddRow("evt-1", "agg-1", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
			json.RawMessage(`{}`), time.Now(), nil, nil).
		AddRow("evt-2", "agg-2", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
			json.RawMessage(`{}`), time.Now(), nil, nil)
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+`).WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(int64(300), "evt-1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(int64(300), "evt-2").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectExec(`UPDATE outbox SET published_at`).
		WithArgs("evt-1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE outbox SET published_at`).
		WithArgs("evt-2").WillReturnResult(sqlmock.NewResult(0, 1))
	// 批后清理在已取消的 ctx 下执行：best-effort，直接失败即可
	mock.ExpectExec(`DELETE FROM outbox`).WillReturnError(context.Canceled)

	ctx, cancel := context.WithCancel(context.Background())
	p := &cancelOnFirstSendProducer{cancel: cancel}
	w := newTestWorkerWithProducer(t, sqlDB, p)
	// 1s tick：远大于首批排空耗时，shutdown 与第二批 tick 无竞争；
	// 与等待预算的关系见 shutdownWaitBudget 注释
	w.cfg.pollInterval = 1 * time.Second

	shutdown := w.Start(ctx)

	// 首次 SendMessage 内触发 cancel（ctx.Done 关闭）：此时首批已拉取、evt-1 已投递，
	// evt-2 尚在批内——shutdown 若在此之前执行会抢在首个 tick 前退出循环
	select {
	case <-ctx.Done():
	case <-time.After(shutdownWaitBudget):
		t.Fatal("SendMessage 未被调用，用例前置条件不成立")
	}

	shutdownDone := make(chan struct{})
	go func() {
		shutdown(5 * time.Second)
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
	case <-time.After(shutdownWaitBudget):
		t.Fatal("shutdown 未返回：批次未排空")
	}
	assert.Equal(t, int32(2), p.sends.Load(), "cancel 后剩余记录应继续投递（GC53 ④ 完成当前批次）")
	assert.False(t, p.violation.Load())
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestWorker_Shutdown_ClosesProducerOnlyAfterLoopExits 关停预算到点时不得立即关闭
// producer：在途 SendMessage 若拿到 ErrClosedClient，会被 handlePublishError 计为
// 投递失败，达上限时把可正常投递的事件误移入死信。
func TestWorker_Shutdown_ClosesProducerOnlyAfterLoopExits(t *testing.T) {
	initTestLogger(t)

	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mock.MatchExpectationsInOrder(false)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	}).AddRow(
		"evt-1", "agg-1", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
		json.RawMessage(`{}`), time.Now(), nil, nil,
	)
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+`).WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	// 后续的重试状态 UPDATE / 清理 DELETE 命中与否均可：只锁定关闭顺序

	p := newStubProducer()
	w := newTestWorkerWithProducer(t, sqlDB, p)
	// 1s tick：在途 SendMessage 阻塞期间不会触发第二批 poll，
	// 「关闭前不得关 producer」的窗口只由 shutdown 预算控制
	w.cfg.pollInterval = 1 * time.Second

	// 0 预算 shutdown 强制走超时分支；「已超时但循环未退出」的窗口以 worker 置位的
	// closed 标志为准（见下方 Eventually），不用固定 sleep——后者在高负载下会退化为永真断言。
	shutdown := w.Start(context.Background())

	select {
	case <-p.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("SendMessage 未被调用，用例前置条件不成立")
	}

	shutdownDone := make(chan struct{})
	go func() {
		shutdown(0) // 0 预算：立即超时，等同 main.go 的强制关停分支
		close(shutdownDone)
	}()

	// 「循环未退出」这一窗口必须先被证实已进入，否则断言会空洞通过：等 worker 的
	// 超时分支标志 closed 置位（shutdown 里超时后才置位，见 worker.go），把窗口定义
	// 交给被测代码自身，不依赖调度假设。
	require.Eventually(t, w.closed.Load, 5*time.Second, 5*time.Millisecond,
		"shutdown 未进入超时分支，窗口前置不成立")
	assert.False(t, p.closed.Load(), "循环未退出前不得关闭 producer（GC53 ④）")

	close(p.release) // 放行在途 SendMessage

	select {
	case <-shutdownDone:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown 未返回")
	}

	assert.True(t, p.closed.Load(), "循环退出后必须关闭 producer")
	assert.False(t, p.violation.Load(), "producer 关闭后不得再发起发送")
}

// =============================================================================
// 批内熔断——连续投递失败达到阈值即放弃本批剩余记录
// =============================================================================

// allFailCancelProducer 每次发送都失败；第 2 次发送时取消外部 ctx，
// 使循环在本批熔断 break 后经 ctx.Done 确定性退出（不进入下一轮 poll）。
type allFailCancelProducer struct {
	stubProducerBase
	cancel    context.CancelFunc
	sends     atomic.Int32
	closed    atomic.Bool
	violation atomic.Bool
}

func (p *allFailCancelProducer) SendMessage(msg *sarama.ProducerMessage) (int32, int64, error) {
	if p.closed.Load() {
		p.violation.Store(true)
		return 0, 0, sarama.ErrClosedClient
	}
	if p.sends.Add(1) == 2 {
		p.cancel()
	}
	return 0, 0, errors.New("kafka timeout")
}

func (p *allFailCancelProducer) Close() error { p.closed.Store(true); return nil }

// TestWorker_BatchAbortsAfterConsecutiveSendFailures 3 条记录、阈值 2：
// 第 2 次连续失败即熔断——evt-3 不被认领、不发起发送。
func TestWorker_BatchAbortsAfterConsecutiveSendFailures(t *testing.T) {
	initTestLogger(t)

	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mock.MatchExpectationsInOrder(false)

	// 时序比例显式化：负向断言窗口 = 10× tick，高负载 CI 下
	// 下一轮 tick 也不会抢跑进窗口把假通过变假失败。
	const (
		abortTick          = 20 * time.Millisecond
		abortObserveWindow = 10 * abortTick
	)

	now := time.Now()
	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	}).
		AddRow("evt-1", "agg-1", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
			json.RawMessage(`{}`), now, nil, nil).
		AddRow("evt-2", "agg-2", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
			json.RawMessage(`{}`), now, nil, nil).
		AddRow("evt-3", "agg-3", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
			json.RawMessage(`{}`), now, nil, nil)
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+`).WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(3))
	// 仅 evt-1 / evt-2 被认领（熔断后 evt-3 不认领）
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(int64(300), "evt-1").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target .*FORCE INDEX \(idx_aggregate_pending\).*SET target.next_retry_at`).
		WithArgs(int64(300), "evt-2").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	// 两次失败各持久化一次重试状态
	mock.ExpectExec(`UPDATE outbox SET delivery_attempts`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE outbox SET delivery_attempts`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	// 批后清理（ctx 已取消 → 排空上下文执行）
	mock.ExpectExec(`DELETE FROM outbox`).WillReturnResult(sqlmock.NewResult(0, 0))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &allFailCancelProducer{cancel: cancel}
	w := newTestWorkerWithProducer(t, sqlDB, p)
	w.cfg.pollInterval = abortTick
	w.cfg.maxConsecutiveSendFailures = 2

	shutdown := w.Start(ctx)

	// 熔断生效：发送恰好 2 次后不再增长（evt-3 不发送）
	require.Eventually(t, func() bool { return p.sends.Load() == 2 },
		shutdownWaitBudget, 5*time.Millisecond, "应连续失败 2 次后熔断")
	// 负向断言窗口显式取 10× tick
	require.Neverf(t, func() bool { return p.sends.Load() > 2 },
		abortObserveWindow, abortTick/4, "熔断后本批剩余记录不得再发送")
	assert.False(t, p.violation.Load())
	assert.NoError(t, mock.ExpectationsWereMet())

	shutdown(2 * time.Second)
}
