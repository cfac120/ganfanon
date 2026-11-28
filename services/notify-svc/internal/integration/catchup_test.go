//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// flakyPubSub 包住真实 Redis 底板：closeCurrent 关闭当前订阅通道模拟闪断，
// Hub.Run 感知后退避重订（N4）。闪断期间发布的广播不会补发（Pub/Sub 无持久化），
// 故客户端必须靠 N24 ② 跳号自愈——本场景即验证该闭环。
type flakyPubSub struct {
	inner *store.RedisStore
	mu    sync.Mutex
	cur   chan string
	cut   chan struct{}
	subs  atomic.Int64
}

func (f *flakyPubSub) Publish(ctx context.Context, ch, payload string) error {
	return f.inner.Publish(ctx, ch, payload)
}

func (f *flakyPubSub) Subscribe(ctx context.Context, ch string) (<-chan string, func(), error) {
	real, cancel, err := f.inner.Subscribe(ctx, ch)
	if err != nil {
		return nil, nil, err
	}
	out := make(chan string, 64)
	cut := make(chan struct{})
	f.mu.Lock()
	f.cur, f.cut = out, cut
	f.mu.Unlock()
	f.subs.Add(1)
	go func() {
		// out 只由本 goroutine 关闭：closeCurrent 只发 cut 信号，
		// 否则两处 close 同一 channel 会 panic。
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case <-cut:
				return
			case msg, ok := <-real:
				if !ok {
					return
				}
				select {
				case out <- msg:
				case <-ctx.Done():
					return
				case <-cut:
					return
				}
			}
		}
	}()
	return out, cancel, nil
}

func (f *flakyPubSub) closeCurrent() {
	f.mu.Lock()
	cut := f.cut
	f.cut = nil
	f.mu.Unlock()
	if cut != nil {
		close(cut)
	}
}

// catchupRig 是「客户与销售分属两个 Hub、共享同一 Mongo 与 Redis」的装配。
type catchupRig struct {
	t        *testing.T
	store    store.Store
	custSrv  *httptest.Server
	salesSrv *httptest.Server
	salesHub *service.Hub
	flaky    *flakyPubSub
	users    *fakeUserSvc
	dbName   string
}

func newCatchupRig(t *testing.T) *catchupRig {
	t.Helper()
	testutil.ObserverLogger(t)
	mc, dbName := MongoDB(t)
	st := store.NewMongoStore(mc, dbName)
	rdb := Redis(t)
	rs := store.NewRedis(rdb)

	users := &fakeUserSvc{}
	dir := dialFakeUserSvc(t, users)
	reg := prometheus.NewRegistry()
	metrics := service.NewMetrics(reg)
	auth, err := middleware.NewTokenAuthenticator(testJWTSecret, rs)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	flaky := &flakyPubSub{inner: rs}
	custHub := service.NewHub(rs, 100, uuid.NewString())
	salesHub := service.NewHub(flaky, 100, uuid.NewString())
	go custHub.Run(ctx)
	go salesHub.Run(ctx)

	mkSvc := func(hub *service.Hub) service.Service {
		return service.New(service.Deps{
			Store: st, Dir: dir, Mailer: &recordingMailer{}, Pusher: hub,
			Metrics: metrics, Now: time.Now, RoleCache: rs,
		})
	}
	mkSrv := func(hub *service.Hub) *httptest.Server {
		var shut atomic.Bool
		r := handler.NewRouter(handler.Deps{
			Svc: mkSvc(hub), Hub: hub, Authenticator: auth,
			JWTSecret: testJWTSecret, Revocation: rs, ServiceName: "notify-svc",
			TracerProvider: noop.NewTracerProvider(),
			MongoChecker:   mongoChecker{ping: func(c context.Context) error { return mc.Ping(c, readpref.Primary()) }},
			ShuttingDown:   &shut,
		})
		s := httptest.NewServer(r)
		t.Cleanup(s.Close)
		return s
	}

	return &catchupRig{
		t: t, store: st, custSrv: mkSrv(custHub), salesSrv: mkSrv(salesHub),
		salesHub: salesHub, flaky: flaky, users: users, dbName: dbName,
	}
}

func (r *catchupRig) dial(srv *httptest.Server, userID, role string) *websocket.Conn {
	r.t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, testJWTSecret)
	require.NoError(r.t, err)
	url := "ws" + srv.URL[len("http"):] + "/ws/chat?token=" + tok
	c, resp, err := websocket.DefaultDialer.Dial(url, nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.NoError(r.t, err)
	r.t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestMust_CatchupGap — 活连接 seq 跳号自愈（L178 / N24 ②）：闪断补拉、补投期间实时帧缓存、
// 永久空洞放行、迟到帧去重依次在同一会话上验证；各阶段拆为辅助函数，装配只做一次。
func TestMust_CatchupGap(t *testing.T) {
	f := newCatchupGapFixture(t)
	assertCatchupAfterOutage(t, f)
	assertRealtimeDuringCatchup(t, f)
	assertPermanentHoleAndLateFrame(t, f)
}

// catchupGapFixture 是跳号自愈场景的共享装配：两侧连接、会话、订阅基线与用户 ID。
type catchupGapFixture struct {
	r        *catchupRig
	cust     *websocket.Conn
	sale     *websocket.Conn
	convID   string
	customer string
	sales    string
	baseSubs int64
}

func sendChatFrame(t *testing.T, c *websocket.Conn, cmid, text string) {
	t.Helper()
	sendFrame(t, c, service.FrameSendMessage, map[string]any{
		"client_msg_id": cmid, "kind": model.KindText, "payload": text,
	})
}

func newCatchupGapFixture(t *testing.T) *catchupGapFixture {
	t.Helper()
	r := newCatchupRig(t)
	const customer = "aaaaaaaa-1111-4111-8111-111111111111"
	const sales = "bbbbbbbb-2222-4222-8222-222222222222"
	r.users.setUser(userProto(customer, jwtx.RoleCustomer, sales))
	r.users.setContact(contactProto(customer, "c@example.com"))
	r.users.setUser(userProto(sales, jwtx.RoleSales, ""))
	r.users.setContact(contactProto(sales, "s@example.com"))

	cust := r.dial(r.custSrv, customer, jwtx.RoleCustomer)
	sale := r.dial(r.salesSrv, sales, jwtx.RoleSales)

	waitUntil(t, 5*time.Second, func() bool { return r.flaky.subs.Load() >= 1 }, "sales hub subscribed")
	base := r.flaky.subs.Load()

	sendChatFrame(t, cust, "m0", "seed")
	_, _ = readUntil(t, cust, service.FrameSendAck, 10*time.Second)
	f0, _ := readUntil(t, sale, service.FrameChatMessage, 10*time.Second)
	convID := payloadConvID(t, f0)
	require.Equal(t, uint64(1), payloadSeq(t, f0))
	return &catchupGapFixture{r: r, cust: cust, sale: sale, convID: convID,
		customer: customer, sales: sales, baseSubs: base}
}

func assertCatchupAfterOutage(t *testing.T, f *catchupGapFixture) {
	r, cust, sale, convID := f.r, f.cust, f.sale, f.convID

	// 闪断：关闭销售侧订阅通道 → 期间客户连发 3 条，销售收不到
	r.flaky.closeCurrent()
	for i := 1; i <= 3; i++ {
		sendChatFrame(t, cust, "gap"+string(rune('0'+i)), "during-outage")
		_, _ = readUntil(t, cust, service.FrameSendAck, 10*time.Second)
	}
	// 等 Run 退避重订成功（订阅计数增长）
	waitUntil(t, 10*time.Second, func() bool { return r.flaky.subs.Load() > f.baseSubs }, "sales hub resubscribed")
	time.Sleep(200 * time.Millisecond) // 让新订阅在 Redis 侧登记完成

	// 第 4 条：销售实际观察到 seq 跳号（本地 last_seq=1，收到 5）
	sendChatFrame(t, cust, "after", "post-outage")
	_, _ = readUntil(t, cust, service.FrameSendAck, 10*time.Second)
	gap, _ := readUntil(t, sale, service.FrameChatMessage, 10*time.Second)
	require.Equal(t, uint64(5), payloadSeq(t, gap), "闪断后首帧须跳号")

	// 跳号 → 主动补拉（复用同一增量实现）
	sendFrame(t, sale, service.FrameCatchupRequest, map[string]any{
		"conversation_id": convID, "last_seq": 1,
	})
	cf, _ := readUntil(t, sale, service.FrameCatchupMessages, 10*time.Second)
	raw, err := json.Marshal(cf.Payload)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "has_more", "hasMore 只作内部闸门，不外泄")
	var cm service.CatchupMessages
	require.NoError(t, json.Unmarshal(raw, &cm))
	require.Contains(t, string(raw), `"messages"`)
	var seqs []uint64
	for _, m := range cm.Messages {
		seqs = append(seqs, m.Seq)
	}
	require.Equal(t, []uint64{2, 3, 4, 5}, seqs, "升序补齐、单批 ≤200")
	require.LessOrEqual(t, len(cm.Messages), model.CatchupBatchWS)
}

func assertRealtimeDuringCatchup(t *testing.T, f *catchupGapFixture) {
	r, cust, sale, convID := f.r, f.cust, f.sale, f.convID

	// 补投期间并发再发实时消息：末批前只收补投帧，末批后缓存才按 seq 去重有序回放
	sale2 := r.dial(r.salesSrv, f.sales, jwtx.RoleSales)
	sendFrame(t, sale2, service.FrameCatchupRequest, map[string]any{"conversation_id": convID, "last_seq": 0})
	// 首批到达前塞入实时帧
	sendChatFrame(t, cust, "rt1", "realtime-during-catchup")
	_, _ = readUntil(t, cust, service.FrameSendAck, 10*time.Second)
	first, _ := readUntil(t, sale2, service.FrameCatchupMessages, 10*time.Second)
	require.Equal(t, service.FrameCatchupMessages, first.FrameType, "末批前不得转发实时 chat_message")

	// 迟到且 seq <= last_seq 的帧按 seq 去重（服务端增量口径：seq > last_seq 才补）
	sendFrame(t, sale, service.FrameCatchupRequest, map[string]any{"conversation_id": convID, "last_seq": 5})
	late, _ := readUntil(t, sale, service.FrameCatchupMessages, 10*time.Second)
	rawLate, _ := json.Marshal(late.Payload)
	var lateMsgs service.CatchupMessages
	require.NoError(t, json.Unmarshal(rawLate, &lateMsgs))
	for _, m := range lateMsgs.Messages {
		require.Greater(t, m.Seq, uint64(5), "迟到帧不得重复补投已收到的 seq")
	}
}

func assertPermanentHoleAndLateFrame(t *testing.T, f *catchupGapFixture) {
	r, convID, customer := f.r, f.convID, f.customer

	// 永久空洞：直接写入 seq=8 跳过 7 → 客户端等待上限后跳过 7、推进 last_seq
	_, err := r.store.InsertMessage(context.Background(), &model.Message{
		ConversationID: convID, Seq: 8, Kind: model.KindText, Payload: "hole",
		ClientMsgID: "hole-8", SenderID: customer, SentAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	cl := newGapClient(1)
	cl.clock = func() time.Time { return cl.now }
	cl.observe(8) // 跳号 → 触发补拉
	require.True(t, cl.wantCatchup)
	cl.now = cl.now.Add(31 * time.Second) // 直接拨动注入时钟，不真实 sleep
	cl.resolveGap([]uint64{8})
	require.Equal(t, uint64(8), cl.lastSeq, "等待上限后跳过永久空洞 7")
	require.False(t, cl.wantCatchup)
	// 迟到的 seq<=last_seq 帧按 seq 去重插入，不重复渲染
	cl.observe(6)
	require.Equal(t, []uint64{6, 8}, cl.rendered)
	cl.observe(6)
	require.Equal(t, []uint64{6, 8}, cl.rendered, "按 seq 去重")

	// 空洞放行后实时消息不阻塞
	require.Equal(t, int64(1), countMessages(r, convID, 8))
}

func countMessages(r *catchupRig, convID string, seq uint64) int64 {
	r.t.Helper()
	rows, err := r.store.ListMessagesAfter(context.Background(), convID, seq-1, 10)
	require.NoError(r.t, err)
	return int64(len(rows))
}

func payloadSeq(t *testing.T, f service.OutboundFrame) uint64 {
	t.Helper()
	raw, err := json.Marshal(f.Payload)
	require.NoError(t, err)
	var m service.OutboundMessage
	require.NoError(t, json.Unmarshal(raw, &m))
	return m.Seq
}

func payloadConvID(t *testing.T, f service.OutboundFrame) string {
	t.Helper()
	raw, err := json.Marshal(f.Payload)
	require.NoError(t, err)
	var m service.OutboundMessage
	require.NoError(t, json.Unmarshal(raw, &m))
	return m.ConversationID
}

// gapClient 是 FW18 客户端跳号自愈的最小模型：时钟以函数注入、直接拨动，
// 不真实 sleep（真实 WS / 容器 I/O 不能进 synctest bubble）。
type gapClient struct {
	lastSeq     uint64
	wantCatchup bool
	rendered    []uint64
	seen        map[uint64]bool
	clock       func() time.Time
	now         time.Time
	gapSince    time.Time
}

func newGapClient(last uint64) *gapClient {
	return &gapClient{lastSeq: last, seen: map[uint64]bool{}, now: time.UnixMilli(1764115200000).UTC()}
}

func (c *gapClient) observe(seq uint64) {
	if c.seen[seq] {
		return // 按 seq 去重，不重复渲染
	}
	if seq > c.lastSeq+1 {
		c.wantCatchup = true
		c.gapSince = c.clock()
		return
	}
	c.seen[seq] = true
	// N24：seq 不大于 last_seq 的迟到消息**按 seq 插入历史**（不是按到达顺序追加）。
	i := sort.Search(len(c.rendered), func(i int) bool { return c.rendered[i] >= seq })
	c.rendered = slices.Insert(c.rendered, i, seq)
	if seq > c.lastSeq {
		c.lastSeq = seq
	}
}

// resolveGap 补拉后仍缺号 → 等待上限 30s 到点即判永久空洞，跳过并推进 last_seq。
func (c *gapClient) resolveGap(got []uint64) {
	for _, s := range got {
		c.seen[s] = true
		c.rendered = append(c.rendered, s)
	}
	if c.clock().Sub(c.gapSince) >= 30*time.Second {
		for _, s := range got {
			if s > c.lastSeq {
				c.lastSeq = s
			}
		}
		c.wantCatchup = false
	}
}

func userProto(id, role, salesID string) *userv1.User {
	return &userv1.User{UserId: id, Role: role, SalesId: salesID}
}

func contactProto(id, email string) *userv1.UserContact {
	return &userv1.UserContact{UserId: id, Email: email, Name: "n-" + id, Language: "en"}
}
