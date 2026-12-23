package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Worker 是 Outbox 发布端 Worker，负责轮询 outbox 表、投递 Kafka、重试与死信处理。
// 日志直连 logger.L()/LFromContext（运行前 main 侧 MustNew 初始化；未初始化时
// L() 按 L13 panic——Start/shutdown 路径均在 bootstrap 之后）。
// 测试时通过 sarama.MockBroker（真实 TCP）验证序列化→Kafka 完整链路。
type Worker struct {
	db         *sql.DB
	producer   sarama.SyncProducer
	serializer EventSerializer
	cfg        WorkerConfig
	metrics    *ProducerMetrics
	// pollCycle 用 atomic：并发调用 Start 时两个 goroutine 都会读写计数，
	// 裸 int 会被 -race 判为数据竞争。
	pollCycle atomic.Int64
	closed    atomic.Bool
	// started 保证轮询循环只启动一次：二次 Start 直接返回首次的 shutdown 闭包
	// （无此保护时每次调用都会新起一个循环——认领虽原子、不会重复投递，但每
	// pollInterval 的 DB 轮询与 COUNT 查询翻倍、两个循环并发对同一张表跑
	// cleanupPublished 的 DELETE 循环，且 pending_count gauge 被互相覆盖而失真）。
	// shutdownDone 仅用于让「已关停后又 Start」的装配错误在日志中可辨。
	// startMu 串行化「检查 started → 启动循环 → 发布 shutdown」三步：atomic.Bool
	// 只保证单次读写的原子性，不保证三步整体的原子性，并发 Start 会双双通过
	// 检查、各自起循环并对普通字段 shutdown 产生数据竞争。
	startMu      sync.Mutex
	started      atomic.Bool
	shutdownDone atomic.Bool
	// shutdown 缓存首次 Start 返回的闭包，供二次 Start 复用（写入在 startMu 内）。
	shutdown func(timeout time.Duration)
}

// NewWorker 创建 Outbox Worker。
// cfg.metricsReg 为 nil 时默认使用 prometheus.DefaultRegisterer。
//
// serializer 为 *DefaultSerializer 时，W3C trace header 注入默认已开启
// （无条件口径）；确需关闭时在传入前调用 serializer.DisableTraceInjection()。
//
// db 与 serializer 为 nil 属装配期编程错误，此处 fail-fast 返回 error，
// 不延迟到首轮轮询（后台协程内 panic 会带走进程）。
func NewWorker(db *sql.DB, serializer EventSerializer, cfg WorkerConfig) (*Worker, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, fmt.Errorf("outbox: NewWorker: db is nil")
	}
	if serializer == nil {
		return nil, fmt.Errorf("outbox: NewWorker: serializer is nil")
	}

	saraCfg := sarama.NewConfig()
	kafkaVersion, err := sarama.ParseKafkaVersion(cfg.kafkaVersion)
	if err != nil {
		return nil, fmt.Errorf("outbox: parse kafka version %q: %w", cfg.kafkaVersion, err)
	}
	saraCfg.Version = kafkaVersion
	saraCfg.Producer.Return.Successes = true
	saraCfg.Producer.RequiredAcks = sarama.WaitForAll
	saraCfg.Producer.Compression = sarama.CompressionSnappy
	saraCfg.Producer.Idempotent = true
	saraCfg.Producer.Timeout = 5 * time.Second
	saraCfg.Net.MaxOpenRequests = 1

	producer, err := sarama.NewSyncProducer(cfg.kafkaBrokers, saraCfg)
	if err != nil {
		return nil, fmt.Errorf("outbox: create kafka producer: %w", err)
	}

	return &Worker{
		db:         db,
		producer:   producer,
		serializer: serializer,
		cfg:        cfg,
		metrics:    NewProducerMetrics(cfg.metricsReg),
	}, nil
}

// Start 启动 Worker 的轮询—投递循环，ctx 用于接收外部取消信号。
// 返回的 shutdown 函数用于优雅关闭：取消循环并等待退出，timeout 为最长等待时间。
// 超时后仍给 shutdownFinalWait 收尾宽限；循环仍未退出则放弃等待直接返回
// （不关闭 producer，由进程退出回收），保证 shutdown 有限时间返回。
// 调用方应在进程退出前调用 shutdown。
//
//	shutdown := w.Start(ctx)
//	defer shutdown(30 * time.Second)
//
// **幂等**：重复调用只启动一次轮询循环，每次返回**同一个** shutdown 闭包
// （见 startOnce）。首次调用即已启动的场景下重复调用是安全的空操作。
func (w *Worker) Start(ctx context.Context) func(timeout time.Duration) {
	// 兜底校验：WorkerConfig 字段已非导出，包外只能经 NewWorkerConfig 装配，
	// 但零值 WorkerConfig{} 字面量在包外仍合法（绕过校验直达此处）；且字段在
	// 包内被改坏时 NewWorker 的 cfg.validate 早于改动。PollInterval<=0 会让下面的
	// time.NewTicker panic 并带走进程。此处不启动循环，返回 no-op shutdown 并关闭
	// producer（Start 是此路径上唯一持有 producer 的地方，不关即永久泄漏连接）。
	if err := w.cfg.validate(); err != nil {
		w.rejectInvalidConfig(err)
		return func(time.Duration) {}
	}

	// startMu 串行化以下全程：并发二次 Start 阻塞到首次完成后才走到检查，
	// 恒取到同一 shutdown 闭包（幂等契约 + 无数据竞争）。
	w.startMu.Lock()
	defer w.startMu.Unlock()

	// 已启动过：直接返回同一个 shutdown（不新起循环），并留一条 WARN 让
	// 「重复 Start」这一装配错误可观测——静默多一个后台循环只会表现为
	// DB 轮询翻倍与 pending_count 指标失真，极难定位。
	if w.started.Load() {
		logger.LFromContext(ctx).Warn("outbox worker Start called more than once, reusing the existing poll loop",
			zap.Bool("already_shutdown", w.shutdownDone.Load()))
		return w.shutdown
	}

	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var shutdownOnce sync.Once

	go func() {
		defer close(done)

		ticker := time.NewTicker(w.cfg.pollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				records, err := w.poll(loopCtx)
				if err != nil {
					logger.LFromContext(loopCtx).Warn("outbox poll failed", zap.Error(err))
					continue
				}
				w.processBatch(loopCtx, records)
			}
		}
	}()

	shutdown := w.buildShutdownFn(cancel, done, &shutdownOnce)

	// 发布 shutdown 闭包、再置 started（均在 startMu 保护内，无竞态）。
	w.shutdown = shutdown
	w.started.Store(true)
	return w.shutdown
}

// rejectInvalidConfig 处理 Start 的零值 / 被改坏配置兜底路径：记 ERROR 并关闭
// producer。Start 是此路径上唯一持有 producer 的地方，不关即永久泄漏连接。
func (w *Worker) rejectInvalidConfig(err error) {
	logger.L().Error("outbox worker config invalid, worker not started", zap.Error(err))
	if w.producer == nil {
		return
	}
	if cerr := w.producer.Close(); cerr != nil {
		logger.L().Warn("outbox failed to close producer after invalid config",
			zap.Error(cerr))
	}
}

// buildShutdownFn 构造优雅关闭闭包：取消循环并等待退出，timeout 为最长等待
// 时间；超时后仍给 shutdownFinalWait 收尾宽限，循环仍未退出则放弃等待直接
// 返回（不关闭 producer，由进程退出回收），保证 shutdown 有限时间返回。
// once 由调用方持有并传入：二次 Start 复用同一闭包时不得重复执行关闭流程。
func (w *Worker) buildShutdownFn(cancel context.CancelFunc, done chan struct{}, once *sync.Once) func(timeout time.Duration) {
	return func(timeout time.Duration) {
		once.Do(func() {
			w.shutdownDone.Store(true)
			cancel()
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			select {
			case <-done:
			case <-timer.C:
				// 超时语义：只跳过**新发起**的投递，不中断在途
				// SendMessage；producer 必须等循环退出后才关——否则在途发送会拿到
				// ErrClosedClient，被 handlePublishError 计为投递失败并在
				// 达上限时误入死信。宁可关停略超预算，也不产生误判死信。
				w.closed.Store(true)
				logger.L().Warn("outbox worker shutdown timed out",
					zap.Duration("timeout", timeout))
				// 收尾宽限封顶：在途发送最慢 ≈ Producer.Timeout×(Retry.Max+1)，
				// 仍不退出则放弃等待并直接返回。不关 producer——在途发送可能未
				// 完成，关闭会误判 ErrClosedClient；未关闭的 producer 由进程退出回收。
				finalTimer := time.NewTimer(shutdownFinalWait)
				defer finalTimer.Stop()
				select {
				case <-done:
				case <-finalTimer.C:
					logger.L().Warn("outbox worker loop did not exit within final wait, giving up",
						zap.Duration("wait", shutdownFinalWait))
					return
				}
			}
			if w.producer != nil {
				if err := w.producer.Close(); err != nil {
					logger.L().Warn("outbox failed to close producer", zap.Error(err))
				}
			}
		})
	}
}

// shutdownFinalWait 是 shutdown 超时后等待循环退出的收尾宽限上限，
// 保证 shutdown(timeout) 有限时间返回（超时 + 本宽限即为实际返回上界）。
const shutdownFinalWait = 5 * time.Second

// shutdownWaitBudget 是启停类用例的等待安全预算：这类用例依赖真实 ticker，
// tick 间隔取 1s 量级后，10s 预算不会被抢跑的第二批 tick 或调度抖动耗尽
// （本仓暂不使用 synctest 覆盖该类用例）。
const shutdownWaitBudget = 10 * time.Second

// processBatch 处理一批 poll 出的记录：逐条 claim → 投递 → 标记，批后顺带清理。
// 关停信号到达后不放弃本批剩余记录（已认领行会被 claimTTL 锁 5 分钟
// 才重新可见）；排空期间的每次 DB 操作经 withOpDone 派生独立短超时
// （WithoutCancel 去掉已取消的关停信号）并在操作返回后**立即释放**，
// 不再整批共享一个预算——DB 稍慢不会耗尽整批排空窗口。
// 仅当关停预算超时（closed 置位）才跳过新投递。
func (w *Worker) processBatch(ctx context.Context, records []*OutboxRecord) {
	// withOpDone 在单个操作作用域内执行 do：ctx 未取消直接复用父 ctx（零分配），
	// 已取消（关停排空）则派生一次性短超时并 defer cancel——关停路径遗留的
	// timer / cancelFunc 随操作归零，将来本循环若并发化也不会变成真泄漏。
	withOpDone := func(do func(context.Context) error) error {
		if ctx.Err() == nil {
			return do(ctx)
		}
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.cfg.pollInterval)
		defer cancel()
		return do(opCtx)
	}
	consecutiveFailures := 0
	for _, record := range records {
		// 关停预算已超时：不再认领/发起新投递。先 claim 后发现超时会白白把
		// 记录锁进 claimTTL 窗口，重启后多等 5 分钟才重投。
		if w.closed.Load() {
			break
		}
		// 多实例部署时原子认领，未抢到的记录由其他实例处理（防重复投递）
		var claimed bool
		err := withOpDone(func(c context.Context) error {
			var cerr error
			claimed, cerr = w.claim(c, record.ID)
			return cerr
		})
		if err != nil {
			logger.LFromContext(ctx).Warn("outbox claim failed",
				zap.String("id", record.ID), zap.Error(err))
			continue
		}
		if !claimed {
			continue
		}
		// 已达到投递上限但上次死信移入失败：本轮只重试移入死信，禁止再次投递 Kafka。
		// 否则 DLQFallbackDelay 到期后会把本应进入 outbox_dead_letter 的事件重新发出，
		// 绕过 EV7 / OR20 的死信可见性与人工重放口径。
		if record.DeliveryAttempts >= w.cfg.maxAttempts {
			w.moveToDeadLetterOrPersist(ctx, record, errDeadLetterMovePending)
			continue
		}
		if err := w.publishToKafka(record); err != nil {
			_ = withOpDone(func(c context.Context) error {
				w.handlePublishError(c, record, err)
				return nil
			})
			// Kafka 故障时避免批内串行阻塞（100 条 × 超时），
			// 连续失败即放弃本批，剩余记录下一轮 poll 重试
			consecutiveFailures++
			if consecutiveFailures >= w.cfg.maxConsecutiveSendFailures {
				logger.LFromContext(ctx).Warn("outbox aborting batch after consecutive send failures",
					zap.Int("failures", consecutiveFailures))
				break
			}
			continue
		}
		consecutiveFailures = 0
		if err := withOpDone(func(c context.Context) error {
			return w.markPublished(c, record.ID, record.EventType)
		}); err != nil {
			logger.LFromContext(ctx).Warn("outbox mark published failed",
				zap.String("id", record.ID), zap.Error(err))
		}
	}
	// 每轮顺带清理已发布行（保留期 publishedRetention，默认 7 天）
	_ = withOpDone(func(c context.Context) error {
		w.cleanupPublished(c)
		return nil
	})
}

// cleanupPublished 分批删除已发布且超过保留期的 outbox 行。
// 每批 CleanupBatchSize 行，删到不足一批即停；DB 错误仅 WARN，不阻断主流程。
//
// 保留期截止点由 **DB 侧时钟**折算（`NOW() - INTERVAL 7 DAY`），写成
// DATE_SUB(NOW(3), …) 表达式而非 Go 侧算好的 `?` 参数：Pod 时钟快于 DB 时会**提前**
// 删除已发布行、缩短故障回溯窗口。认领 / 退避同样以 DB 侧时钟计算
// （`DATE_ADD(NOW(3),…)`），统一规避 Pod 与 DB 的时钟偏移。
// 单位取 MICROSECOND（DATETIME(3) 只保证毫秒精度，Duration 不整除毫秒时向下取整）；
// 保留期仍在配置面经 WithPublishedRetention 注入，配置面不变。
func (w *Worker) cleanupPublished(ctx context.Context) {
	query := fmt.Sprintf(
		`DELETE FROM %s WHERE published_at IS NOT NULL
		 AND published_at < DATE_SUB(NOW(3), INTERVAL ? MICROSECOND) LIMIT ?`,
		w.cfg.tableName,
	)
	var total int64
	for {
		result, err := w.db.ExecContext(ctx, query,
			persistDelayMicroseconds(w.cfg.publishedRetention), w.cfg.cleanupBatchSize)
		if err != nil {
			logger.LFromContext(ctx).Warn("outbox cleanup published rows failed", zap.Error(err))
			return
		}
		n, err := result.RowsAffected()
		if err != nil {
			logger.LFromContext(ctx).Warn("outbox get rows affected after cleanup failed", zap.Error(err))
			return
		}
		total += n
		if n < int64(w.cfg.cleanupBatchSize) {
			break
		}
	}
	if total > 0 {
		logger.LFromContext(ctx).Info("outbox published rows cleaned up",
			zap.Int64("deleted", total),
			zap.Duration("retention", w.cfg.publishedRetention),
		)
	}
}

// poll 查询 outbox 表中待投递的记录。
func (w *Worker) poll(ctx context.Context) ([]*OutboxRecord, error) {
	cycle := w.pollCycle.Add(1)
	start := time.Now()
	defer func() {
		w.metrics.PollDurationSeconds.WithLabelValues(w.serializer.Topic()).Observe(time.Since(start).Seconds())
	}()
	// trace_context 经 COALESCE 兜底：无 span 的写入路径（span-less 消费 / 测试直插）
	// 会落 NULL，而 database/sql 不支持 NULL → *json.RawMessage 直接扫描——扫描失败
	// 会让整轮 poll 报错、该行永久卡住队列。空对象与 nil 在 InjectTraceHeader 语义等价
	// （都不产生 trace 头）。
	query := fmt.Sprintf(
		`SELECT id, aggregate_id, event_type, payload, delivery_attempts,
		        COALESCE(trace_context, '{}') AS trace_context,
		        created_at, published_at, next_retry_at
		 FROM %s
		 WHERE published_at IS NULL
		   AND (next_retry_at IS NULL OR next_retry_at <= NOW())
		 ORDER BY created_at ASC, id ASC
		 LIMIT ?`,
		w.cfg.tableName,
	)
	rows, err := w.db.QueryContext(ctx, query, w.cfg.batchSize)
	if err != nil {
		return nil, fmt.Errorf("outbox poll query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var records []*OutboxRecord
	// db.ScanRows 按 db tag 列名映射（列序无关），替代手写的位置对位 Scan——
	// SELECT 列序调整时后者会静默错位；rows.Err() / 0 列边界已由其内建。
	if err := db.ScanRows(rows, &records); err != nil {
		return nil, fmt.Errorf("outbox poll scan: %w", err)
	}

	// 刷新待投递 gauge：每 10 轮 poll 执行一次 COUNT，减少 DB 查询频率。
	// cycle 取局部快照：并发 Start 时两个循环交错也不会整体跳过刷新。
	// 失败不阻断主流程，仅降级为指标缺失。
	if cycle%10 == 1 {
		var pending int64
		countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE published_at IS NULL`, w.cfg.tableName)
		if err := w.db.QueryRowContext(ctx, countQuery).Scan(&pending); err != nil {
			logger.LFromContext(ctx).Warn("outbox pending count query failed", zap.Error(err))
		} else {
			w.metrics.PendingCount.WithLabelValues(w.serializer.Topic()).Set(float64(pending))
		}
	}

	return records, nil
}

// claimTTL 是认领有效期：Worker 在投递前崩溃时，被认领的记录最迟在此时间后
// 重新对其他实例可见（等价于 at-least-once 的可见性超时）。
const claimTTL = 5 * time.Minute

// maxConsecutiveSendFailures / dlqFallbackDelay 为 WorkerConfig 字段
// （默认值 3 / 1h，见 config.go）。

// claim 以原子 UPDATE 认领一条待投递记录（多实例部署防重复投递，替代
// SELECT ... FOR UPDATE SKIP LOCKED 的长事务方案）。
//
// 原理：将 next_retry_at 推迟到 claimTTL 后，其他实例的 poll 条件
// (next_retry_at IS NULL OR next_retry_at <= NOW()) 不再匹配该记录；
// WHERE 子句复述 poll 条件保证只有一个实例能更新成功（RowsAffected=1）。
// 投递成功后 markPublished 清除 next_retry_at；失败由 handlePublishError
// 覆盖为真实重试时间；Worker 崩溃则记录最迟 claimTTL 后重新可见。
//
// 同一 aggregate_id 只允许当前最早的未发布行被认领，顺序为 created_at ASC、id ASC。
// predecessor 不考虑其认领或退避状态：较早行处于重试、认领 TTL 或发送失败时，
// 后续行仍不得越过；较早行发布成功或移入死信并删除后，后续行才可被认领。
// LEFT JOIN 与认领 UPDATE 是单条原子语句，多副本不能分别认领同聚合的前后两行。
//
// 前序检查强制走 (aggregate_id, published_at, created_at, id) 覆盖索引，避免误走
// idx_poll_retry 扫描全部待发布区间；认领在 READ COMMITTED 事务内执行，关闭
// next-key / 间隙锁，避免与业务事务同事务插入多条 Outbox 事件形成 1213 死锁。
//
// 截止点用 DB 侧 DATE_ADD(NOW(3), …) 计算（非 Go 时钟）：认领窗口与
// poll/claim 的 NOW() 比较共用同一时钟源，消除 Pod 与 DB 时钟偏移导致的
// 认领保护失效 / 窗口拉长。
func (w *Worker) claim(ctx context.Context, id string) (bool, error) {
	query := fmt.Sprintf(
		`UPDATE %s AS target
		 LEFT JOIN %s AS predecessor FORCE INDEX (idx_aggregate_pending)
		   ON predecessor.aggregate_id = target.aggregate_id
		  AND predecessor.published_at IS NULL
		  AND (predecessor.created_at < target.created_at
		       OR (predecessor.created_at = target.created_at AND predecessor.id < target.id))
		 SET target.next_retry_at = DATE_ADD(NOW(3), INTERVAL ? SECOND)
		 WHERE target.id = ? AND target.published_at IS NULL
		   AND (target.next_retry_at IS NULL OR target.next_retry_at <= NOW())
		   AND predecessor.id IS NULL`,
		w.cfg.tableName, w.cfg.tableName,
	)
	tx, err := w.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, fmt.Errorf("outbox claim begin tx %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, query, int64(claimTTL.Seconds()), id)
	if err != nil {
		return false, fmt.Errorf("outbox claim %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("outbox claim rows affected %s: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("outbox claim commit %s: %w", id, err)
	}
	return n == 1, nil
}

// publishToKafka 序列化并投递单条记录到 Kafka。
func (w *Worker) publishToKafka(record *OutboxRecord) error {
	msg, err := w.serializer.Serialize(record)
	if err != nil {
		return fmt.Errorf("serialize: %w", err)
	}
	if _, _, err := w.producer.SendMessage(msg); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// markPublished 标记记录为已发布，递增 PublishedTotal 指标。
// 使用乐观锁（AND published_at IS NULL）防止多实例并发时重复投递：
// 若另一实例已抢先标记，RowsAffected=0，静默跳过不递增指标。
func (w *Worker) markPublished(ctx context.Context, id, eventType string) error {
	query := fmt.Sprintf(
		// NOW(3) 与列类型 DATETIME(3) 及 claim / 重试侧毫秒级 Go 时间同精度
		`UPDATE %s SET published_at = NOW(3), next_retry_at = NULL WHERE id = ? AND published_at IS NULL`,
		w.cfg.tableName,
	)
	result, err := w.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("mark published %s: %w", id, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("outbox: get rows affected after mark published %s: %w", id, err)
	}
	if n == 0 {
		return nil // 已被另一实例标记，跳过
	}
	w.metrics.PublishedTotal.WithLabelValues(w.serializer.Topic(), w.resolveEventType(eventType)).Inc()
	return nil
}

var errDeadLetterMovePending = errors.New("outbox: delivery attempts exhausted; dead-letter move pending")

// moveToDeadLetterOrPersist 尝试把已耗尽记录移入死信；移入失败时持久化 attempts 与
// DLQFallbackDelay，供下一轮只重试移入，不再重新投递 Kafka（OB10）。
func (w *Worker) moveToDeadLetterOrPersist(ctx context.Context, record *OutboxRecord, cause error) {
	dlqErr := w.moveToDeadLetter(ctx, *record, cause)
	if dlqErr == nil {
		return
	}
	topic := w.serializer.Topic()
	w.metrics.DeadLetterErrorsTotal.WithLabelValues(topic, w.resolveEventType(record.EventType)).Inc()
	logger.LFromContext(ctx).Error("outbox move to dead letter failed",
		zap.String("id", record.ID),
		zap.String("event_type", record.EventType),
		zap.Int("attempts", record.DeliveryAttempts),
		zap.Error(dlqErr),
	)
	// 关停窗口内 ctx 已取消时仍须落盘计数与认领保护：用 WithoutCancel + 独立守卫
	// （AND published_at IS NULL，不得复活已被其他实例发布/认领的行）。
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), w.cfg.pollInterval)
	defer persistCancel()
	persistQuery := fmt.Sprintf(
		`UPDATE %s SET delivery_attempts = ?, next_retry_at = DATE_ADD(NOW(3), INTERVAL ? MICROSECOND) WHERE id = ? AND published_at IS NULL`,
		w.cfg.tableName,
	)
	if _, dbErr := w.db.ExecContext(persistCtx, persistQuery, record.DeliveryAttempts, persistDelayMicroseconds(w.cfg.dlqFallbackDelay), record.ID); dbErr != nil {
		logger.LFromContext(persistCtx).Warn("outbox persist attempts after dlq failure failed",
			zap.String("id", record.ID), zap.Error(dbErr))
	}
}

// handlePublishError 处理投递失败：计算下次重试或移入死信。
func (w *Worker) handlePublishError(ctx context.Context, record *OutboxRecord, err error) {
	w.metrics.PublishErrorsTotal.WithLabelValues(
		w.serializer.Topic(), w.resolveEventType(record.EventType),
	).Inc()

	logger.LFromContext(ctx).Warn("outbox publish failed",
		zap.String("id", record.ID),
		zap.String("event_type", record.EventType),
		zap.Int("attempt", record.DeliveryAttempts+1),
		zap.Error(err),
	)
	// 计算下次重试、持久化到 DB，或移入死信
	// 第 1 次失败（DeliveryAttempts=0）对应第 1 次重试，延迟应为 base × 2^0
	retryDelay := computeNextDelay(
		record.DeliveryAttempts+1, w.cfg.baseRetryDelay, w.cfg.maxRetryDelay,
	)
	record.DeliveryAttempts++
	if record.DeliveryAttempts >= w.cfg.maxAttempts {
		w.moveToDeadLetterOrPersist(ctx, record, err)
		return
	}

	// 持久化重试状态到 DB，下次 poll 通过 next_retry_at <= NOW() 条件匹配。
	// 退避截止点同 claim 一律 DB 侧时钟；关停窗口内 ctx 已取消时仍须落盘，
	// 用 WithoutCancel + 独立短超时，避免 attempt 计数丢失后紧循环击穿 MaxAttempts。
	updateQuery := fmt.Sprintf(
		`UPDATE %s SET delivery_attempts = ?, next_retry_at = DATE_ADD(NOW(3), INTERVAL ? MICROSECOND) WHERE id = ? AND published_at IS NULL`,
		w.cfg.tableName,
	)
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), w.cfg.pollInterval)
	defer persistCancel()
	if _, dbErr := w.db.ExecContext(persistCtx, updateQuery, record.DeliveryAttempts, persistDelayMicroseconds(retryDelay), record.ID); dbErr != nil {
		logger.LFromContext(persistCtx).Warn("outbox retry state update failed",
			zap.String("id", record.ID), zap.Error(dbErr))
	}
}

// persistDelayMicroseconds 将退避时长转为 DATETIME(3) 可表示的整数微秒（向下取整）。
func persistDelayMicroseconds(d time.Duration) int64 {
	return d.Microseconds()
}

func (w *Worker) moveToDeadLetter(ctx context.Context, record OutboxRecord, lastErr error) error {
	err := db.WithTx(ctx, w.db, func(tx *sql.Tx) error {
		id := uuid.NewString()
		errMsg := lastErr.Error()
		insertQuery := fmt.Sprintf(
			`INSERT INTO %s (id, original_id, aggregate_id, event_type, payload,
				delivery_attempts, trace_context, error_message, original_created_at, moved_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NOW(3))
			ON DUPLICATE KEY UPDATE
				delivery_attempts = VALUES(delivery_attempts),
				trace_context = VALUES(trace_context),
				error_message = VALUES(error_message),
				original_created_at = VALUES(original_created_at),
				moved_at = NOW(3)`,
			w.cfg.deadLetterTableName,
		)
		_, err := tx.ExecContext(ctx, insertQuery, id,
			record.ID, record.AggregateID, record.EventType, record.Payload, record.DeliveryAttempts,
			record.TraceContext, errMsg, record.CreatedAt,
		)
		if err != nil {
			return err
		}
		// original_id 已存在时保留死信行 id，仅刷新本轮失败、创建与移入时刻；
		// 既覆盖首次移入后 DELETE 失败的重试，也覆盖人工重放后的再次耗尽。

		deleteQuery := fmt.Sprintf(`DELETE FROM %s WHERE id = ?`, w.cfg.tableName)
		_, err = tx.ExecContext(ctx, deleteQuery, record.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("outbox: move outbox message to dead letter failed: %w", err)
	}
	topic := w.serializer.Topic()
	w.metrics.DeadLetterTotal.WithLabelValues(topic, w.resolveEventType(record.EventType)).Inc()
	logger.LFromContext(ctx).Warn("outbox message moved to dead letter",
		zap.String("id", record.ID),
		zap.String("event_type", record.EventType),
		zap.Error(lastErr),
	)
	return nil
}

// resolveEventType 将 record.EventType (PascalCase) 解析为对外传输格式作为指标标签。
// 若 serializer 实现了 EventTypeMapper 接口，使用映射后的值；否则 fallback 为原值。
func (w *Worker) resolveEventType(pascalCase string) string {
	if mapper, ok := w.serializer.(EventTypeMapper); ok {
		return mapper.MapEventType(pascalCase)
	}
	return pascalCase
}

// isDuplicateKeyError 检测重复键错误。
// 优先对 go-sql-driver/mysql 做类型断言（1062 ER_DUP_ENTRY），
// 其他驱动 fallback 为字符串匹配。
func isDuplicateKeyError(err error) bool {
	// errors.AsType 是 errors.As 的泛型等价物，替代「声明零值指针 + 取址传参」样板
	// （与本包 metrics.go / consumer.go 的用法一致）。
	if mysqlErr, ok := errors.AsType[*mysql.MySQLError](err); ok {
		return mysqlErr.Number == 1062
	}
	msg := err.Error()
	return strings.Contains(msg, "Duplicate") ||
		strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key")
}
