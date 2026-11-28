//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// kafkaTopics 是集成包内一致的 topic 名（与 newApp / groupFor 同值）。
var kafkaTopics = consumer.Topics{Order: "it-order", Sourcing: "it-sourcing", User: "it-user", Coupon: "it-coupon"}

// gatingHandler 包住真实 service：被 hold 的 event_id 在进入业务处理前阻塞到放行，用来把某个
// 消费组稳定卡在「已拉取、未提交」的状态；calls 按 event_id 计数（跨 Runner 重启累计）。
type gatingHandler struct {
	svc   service.Service
	mu    sync.Mutex
	gates map[string]chan struct{}
	calls map[string]int
}

func newGatingHandler(svc service.Service) *gatingHandler {
	return &gatingHandler{svc: svc, gates: map[string]chan struct{}{}, calls: map[string]int{}}
}

func (h *gatingHandler) hold(eventID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gates[eventID] = make(chan struct{})
}

func (h *gatingHandler) release(eventID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g, ok := h.gates[eventID]; ok {
		close(g)
		delete(h.gates, eventID)
	}
}

func (h *gatingHandler) callsOf(eventID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[eventID]
}

func (h *gatingHandler) HandleEvent(ctx context.Context, ev service.Event) (bool, error) {
	h.mu.Lock()
	h.calls[ev.ID]++
	gate := h.gates[ev.ID]
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return h.svc.HandleEvent(ctx, ev)
}

func kafkaTestConfig() *sarama.Config {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Producer.Return.Successes = true
	return cfg
}

// createKafkaTopics 显式建 topic（各 1 分区），不依赖 broker 的自动建 topic。
func createKafkaTopics(t *testing.T, addr string, names ...string) {
	t.Helper()
	admin, err := sarama.NewClusterAdmin([]string{addr}, kafkaTestConfig())
	require.NoError(t, err)
	defer func() { _ = admin.Close() }()
	for _, n := range names {
		err := admin.CreateTopic(n, &sarama.TopicDetail{NumPartitions: 1, ReplicationFactor: 1}, false)
		if err != nil && !errors.Is(err, sarama.ErrTopicAlreadyExists) {
			require.NoError(t, err)
		}
	}
}

// committedOffset 取某消费组在 topic 第 0 分区的已提交位点（-1 = 从未提交）。
// sarama 的语义：提交值 = 下一条待消费的 offset（已处理 offset + 1）。
func committedOffset(t *testing.T, admin sarama.ClusterAdmin, group, topic string) int64 {
	t.Helper()
	resp, err := admin.ListConsumerGroupOffsets(group, map[string][]int32{topic: {0}})
	require.NoError(t, err)
	block, ok := resp.Blocks[topic][0]
	require.True(t, ok, "消费组 %s 在 %s 无位点块", group, topic)
	// block.Err 是具体类型 KError（int16），error code 0 即 ErrNoError：只有非 0 才算失败
	// （它实现了 error，直接丢给 require.NoError 会把「无错误」误判成失败）。
	if block.Err != sarama.ErrNoError {
		require.NoError(t, block.Err)
	}
	return block.Offset
}

// TestKafka_RunnerGroupOffsets — 真实消费组上的 GC19 / GC44 / GC53 ③（Runner 此前只有配置断言）。
// 断言直接取各组的**已提交位点**：processed_events 的去重会掩盖「处理了但位点没提交」，
// 只数 handler 调用次数证明不了位点推进。三段：
// ① 位点隔离：review 组卡在某条消息（已拉取未提交）期间，同 topic 的 bid 组与 order 组照常处理并提交；
// ② 关停：已处理批次的 offset 提交后才退出，重启不重投；
// ③ 在途消息处理途中关停：Stop 等在途消息处理完并提交才返回，重启后余下的继续、每条只进 handler 一次。
type kafkaRunnerFixture struct {
	a       *testApp
	addr    string
	specs   []consumer.GroupSpec
	admin   sarama.ClusterAdmin
	prod    sarama.SyncProducer
	h       *gatingHandler
	proc    *consumer.Processor
	offsets map[string]int64
	uid     string
	current *consumer.Runner
}

func newKafkaRunnerFixture(t *testing.T) *kafkaRunnerFixture {
	t.Helper()
	a := newApp(t)
	addr := Kafka(t)
	specs := consumer.GroupSpecs(kafkaTopics)
	createKafkaTopics(t, addr, kafkaTopics.Order, kafkaTopics.Sourcing, kafkaTopics.User, kafkaTopics.Coupon)

	admin, err := sarama.NewClusterAdmin([]string{addr}, kafkaTestConfig())
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	prod, err := sarama.NewSyncProducer([]string{addr}, kafkaTestConfig())
	require.NoError(t, err)
	t.Cleanup(func() { _ = prod.Close() })

	const uid = "aaaaaaaa-1111-4111-8111-111111111111"
	a.seedUser(uid, jwtx.RoleCustomer, "", "u@example.com")
	h := newGatingHandler(a.svc)
	proc := consumer.NewProcessor(a.store, h, a.cm,
		consumer.WithGroupEvents(consumer.GroupEvents(specs)),
		consumer.WithSleep(func(context.Context, time.Duration) bool { return true }), consumer.WithNow(time.Now))
	return &kafkaRunnerFixture{
		a: a, addr: addr, specs: specs, admin: admin, prod: prod,
		h: h, proc: proc, offsets: map[string]int64{}, uid: uid,
	}
}

func (f *kafkaRunnerFixture) start(t *testing.T) *consumer.Runner {
	t.Helper()
	r, err := consumer.NewRunner([]string{f.addr}, f.specs, f.proc)
	require.NoError(t, err)
	require.NoError(t, r.Start(context.Background()))
	f.current = r
	return r
}

func (f *kafkaRunnerFixture) processed(id string) bool {
	ok, err := f.a.store.IsProcessed(context.Background(), id)
	return err == nil && ok
}

// send 以生产者返回的 offset 记录每条消息在分区内的位置（测试专用生产者；
// notify-svc 自身不发布任何事件，N12 / GC19）。
func (f *kafkaRunnerFixture) send(t *testing.T, topic, eventType, id string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"event_id": id, "target_user_ids": []string{f.uid}, "sourcing_id": "src-1", "order_id": "ord-1",
	})
	require.NoError(t, err)
	_, off, err := f.prod.SendMessage(&sarama.ProducerMessage{
		Topic: topic, Value: sarama.ByteEncoder(raw),
		Headers: []sarama.RecordHeader{{Key: sarama.ByteEncoder("event_type"), Value: sarama.ByteEncoder(eventType)}},
	})
	require.NoError(t, err)
	f.offsets[id] = off
}

func TestKafka_RunnerGroupOffsets(t *testing.T) {
	f := newKafkaRunnerFixture(t)
	f.testGroupOffsetIsolation(t)
	f.testRestartDoesNotRedeliver(t)
	f.testShutdownDrainsInFlight(t)
}

// ① 位点隔离：review 组卡在某条消息（已拉取未提交）期间，同 topic 的 bid 组与 order 组照常处理并提交。
func (f *kafkaRunnerFixture) testGroupOffsetIsolation(t *testing.T) {
	f.h.hold("rev-1")
	r1 := f.start(t)
	f.send(t, kafkaTopics.Sourcing, "sourcing.review.started", "rev-1")
	waitUntil(t, 60*time.Second, func() bool { return f.h.callsOf("rev-1") > 0 },
		"review 组拉到 rev-1 并卡在 handler（首次建组含 rebalance）")

	f.send(t, kafkaTopics.Sourcing, "sourcing.quote.deadline", "bid-1")
	f.send(t, kafkaTopics.Order, "order.deposit.paid", "ord-1")
	waitUntil(t, 20*time.Second, func() bool { return f.processed("bid-1") && f.processed("ord-1") },
		"review 组卡住期间，bid 组与 order 组照常处理")
	require.False(t, f.processed("rev-1"), "rev-1 仍被 hold，尚未处理")

	f.h.release("rev-1")
	waitUntil(t, 20*time.Second, func() bool { return f.processed("rev-1") }, "放行后 review 组处理 rev-1")
	r1.Stop()
	for _, c := range []struct{ group, topic, last string }{
		{consumer.GroupOrder, kafkaTopics.Order, "ord-1"},
		{consumer.GroupSourcingBid, kafkaTopics.Sourcing, "bid-1"},
		{consumer.GroupSourcingReview, kafkaTopics.Sourcing, "rev-1"},
	} {
		require.GreaterOrEqual(t, committedOffset(t, f.admin, c.group, c.topic), f.offsets[c.last]+1,
			"%s：关停前位点须提交到已处理消息之后", c.group)
	}
}

// ② 关停：已处理批次的 offset 提交后才退出，重启不重投。
func (f *kafkaRunnerFixture) testRestartDoesNotRedeliver(t *testing.T) {
	f.start(t)
	f.send(t, kafkaTopics.Order, "order.deposit.paid", "ord-2")
	f.send(t, kafkaTopics.Sourcing, "sourcing.cancelled", "bid-2")
	waitUntil(t, 30*time.Second, func() bool { return f.processed("ord-2") && f.processed("bid-2") }, "重启后继续消费新消息")
	for _, id := range []string{"rev-1", "bid-1", "ord-1"} {
		require.Equal(t, 1, f.h.callsOf(id), "%s 重启后不得重投", id)
	}
}

// ③ 在途消息处理途中关停：Stop 等在途消息处理完并提交才返回，重启后余下的继续。
func (f *kafkaRunnerFixture) testShutdownDrainsInFlight(t *testing.T) {
	f.current.Stop()
	const burst, held = 200, "burst-010"
	ids := make([]string, burst)
	r3 := f.start(t)
	f.h.hold(held)
	for i := range ids {
		ids[i] = fmt.Sprintf("burst-%03d", i)
		f.send(t, kafkaTopics.Order, "order.deposit.paid", ids[i])
	}
	waitUntil(t, 30*time.Second, func() bool { return f.h.callsOf(held) > 0 }, "order 组卡在在途消息 burst-010")

	stopped := make(chan struct{})
	go func() { r3.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop 不得在在途消息处理完并提交之前返回（GC53 ③）")
	case <-time.After(500 * time.Millisecond):
	}
	f.h.release(held)
	select {
	case <-stopped:
	case <-time.After(60 * time.Second):
		t.Fatal("放行后 Stop 仍未返回：排空未完成")
	}

	var processedN int
	var maxProcessed int64 = -1
	for _, id := range ids {
		if f.processed(id) {
			processedN++
			if f.offsets[id] > maxProcessed {
				maxProcessed = f.offsets[id]
			}
		}
	}
	require.Positive(t, processedN)
	require.GreaterOrEqual(t, committedOffset(t, f.admin, consumer.GroupOrder, kafkaTopics.Order), maxProcessed+1,
		"已处理消息的位点须全部提交")

	r4 := f.start(t)
	waitUntil(t, 60*time.Second, func() bool {
		for _, id := range ids {
			if !f.processed(id) {
				return false
			}
		}
		return true
	}, "重启后余下的突发消息全部处理完")
	for _, id := range ids {
		require.Equal(t, 1, f.h.callsOf(id), "%s 每条消息恰好进入 handler 一次", id)
	}
	r4.Stop()
	require.Equal(t, f.offsets[ids[burst-1]]+1, committedOffset(t, f.admin, consumer.GroupOrder, kafkaTopics.Order),
		"全部处理完并关停后，order 组位点须到分区末尾")
}
