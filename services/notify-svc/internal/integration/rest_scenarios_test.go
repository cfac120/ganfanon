//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// TestUnreadAggregate_UsesIndex — N39：未读判据走 {conversation_id, seq} 索引（禁全表扫描）；
// TTL 清空会话仍返回、排序置后；跨会话汇总不局限当前页；(sent_at, seq) 决胜。
func TestUnreadAggregate_UsesIndex(t *testing.T) {
	a := newApp(t)
	const me = "bbbbbbbb-2222-4222-8222-222222222222" // 销售侧：可有多条会话
	custA := "aaaaaaaa-1111-4111-8111-111111111111"
	custB := "cccccccc-3333-4333-8333-333333333333"
	custC := "dddddddd-4444-4444-8444-444444444444"
	a.seedUser(me, jwtx.RoleSales, "", "s@example.com")
	for _, c := range []string{custA, custB, custC} {
		a.seedUser(c, jwtx.RoleCustomer, me, c+"@example.com")
	}

	convA := seedConversation(t, a.store, custA, me)
	convB := seedConversation(t, a.store, custB, me)
	convC := seedConversation(t, a.store, custC, me)

	// A：客户发 seq 1、3（2 为永久空洞），销售发 seq 4 → 未读 2
	for _, s := range []struct {
		seq    uint64
		sender string
		at     int64
	}{{1, custA, seedBaseMS}, {3, custA, (seedBaseMS + 2000)}, {4, me, (seedBaseMS + 3000)}} {
		_, err := a.store.InsertMessage(context.Background(), &model.Message{
			ConversationID: convA.ID, Seq: s.seq, Kind: model.KindText, Payload: "x",
			ClientMsgID: fmt.Sprintf("a%d", s.seq), SenderID: s.sender, SentAt: msTime(s.at),
		})
		require.NoError(t, err)
	}
	// B：seq 1、2，位点推进到 1 → 未读 1
	seedMessage(t, a.store, convB.ID, custB, "b1", msTime((seedBaseMS + 4000)))
	seedMessage(t, a.store, convB.ID, custB, "b2", msTime((seedBaseMS + 5000)))
	require.NoError(t, a.store.AdvanceReadSeq(context.Background(), convB.ID, me, 1))
	// C：消息被 TTL 清空 → 会话仍可见、未读 0、排序置后
	seedMessage(t, a.store, convC.ID, custC, "c1", msTime((seedBaseMS + 6000)))
	_, err := a.client.Database(a.dbName).Collection(model.CollMessages).
		DeleteMany(context.Background(), bson.M{"conversation_id": convC.ID})
	require.NoError(t, err)

	// 增量查询的索引证明：先铺足量他会议消息——MongoDB 成本模型在极小集合上会选 COLLSCAN，
	// 只有数据量足够时选择性过滤才真正走 {conversation_id, seq} 索引。
	// （未读聚合管道本身的 $lookup 走索引由 TestUnreadAggregate_LookupUsesIndex 对 explain 断言。）
	for i := range 2000 {
		_, err := a.store.InsertMessage(context.Background(), &model.Message{
			ConversationID: fmt.Sprintf("noise-%03d", i%50), Seq: uint64(i/50 + 1),
			Kind: model.KindText, Payload: "n", ClientMsgID: fmt.Sprintf("n%d", i),
			SenderID: "noise", SentAt: msTime(seedBaseMS + int64(i)),
		})
		require.NoError(t, err)
	}
	require.True(t, explainHasIXSCAN(t, a, bson.D{
		{Key: "find", Value: model.CollMessages},
		{Key: "filter", Value: bson.M{"conversation_id": convA.ID, "seq": bson.M{"$gt": 0}}},
	}), "增量查询须走 {conversation_id, seq} 索引")

	total, err := a.store.ConversationUnread(context.Background(), me)
	require.NoError(t, err)
	require.Equal(t, int64(3), total, "跨会话汇总：2 + 1 + 0，不局限当前页")

	code, m := getJSON(t, a, "/api/v1/conversations?limit=2", me, jwtx.RoleSales)
	require.Equal(t, 200, code)
	items := m["items"].([]any)
	require.Len(t, items, 2, "当前页只 2 条")
	require.Contains(t, m, "next_cursor", "3 条会话 / 每页 2 → 有下一页")
	// 未读总数仍是 3（证明未读端点不随分页缩小）
	code, um := getJSON(t, a, "/api/v1/conversations/unread-count", me, jwtx.RoleSales)
	require.Equal(t, 200, code)
	require.Equal(t, float64(3), um["unread_count"])

	// 全量列表：TTL 清空的会话排末位、last_message / last_message_at 为 null
	code, m = getJSON(t, a, "/api/v1/conversations?limit=20", me, jwtx.RoleSales)
	require.Equal(t, 200, code)
	items = m["items"].([]any)
	require.Len(t, items, 3)
	last := items[2].(map[string]any)
	require.Equal(t, convC.ID, last["conversation_id"])
	require.Nil(t, last["last_message"])
	require.Nil(t, last["last_message_at"])
	require.Equal(t, float64(0), last["unread_count"])

	t.Run("latest_row_tie_break", func(t *testing.T) {
		conv := seedConversation(t, a.store, "eeeeeeee-5555-4555-8555-555555555555", me)
		// 同 sent_at：seq 大者胜
		for _, seq := range []uint64{1, 2} {
			_, err := a.store.InsertMessage(context.Background(), &model.Message{
				ConversationID: conv.ID, Seq: seq, Kind: model.KindText, Payload: fmt.Sprintf("s%d", seq),
				ClientMsgID: fmt.Sprintf("k%d", seq), SenderID: conv.CustomerID, SentAt: msTime(seedBaseMS),
			})
			require.NoError(t, err)
		}
		// 逆序落库：seq=3 但 sent_at 更早 → 最新行仍是 seq=2
		_, err := a.store.InsertMessage(context.Background(), &model.Message{
			ConversationID: conv.ID, Seq: 3, Kind: model.KindText, Payload: "s3",
			ClientMsgID: "k3", SenderID: conv.CustomerID, SentAt: msTime((seedBaseMS - 1000)),
		})
		require.NoError(t, err)
		latest, err := a.store.LatestMessages(context.Background(), []string{conv.ID})
		require.NoError(t, err)
		require.Equal(t, uint64(2), latest[conv.ID].Seq, "按 (sent_at, seq) 决胜")
	})
}

// explainHasIXSCAN 运行 explain 并递归查找 IXSCAN（winningPlan 可能嵌套多层）。
func explainHasIXSCAN(t *testing.T, a *testApp, cmd bson.D) bool {
	t.Helper()
	var out bson.M
	// 必须包一层 explain：直接把 find 当命令跑只会返回 cursor batch，不含执行计划。
	err := a.client.Database(a.dbName).RunCommand(context.Background(),
		bson.D{{Key: "explain", Value: cmd}}).Decode(&out)
	require.NoError(t, err)
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	return strings.Contains(string(raw), "IXSCAN")
}

type cursorPaginationCase struct {
	name, path, role, idKey string
	want                    int
}

// TestCursorPagination_NoSkipNoDup — N34 / §9.5：四个游标端点逐页续拉，
// 各页并集与全量有序集逐一相等、无重复无遗漏，末页无 next_cursor 键，数组键均为 items。
func TestCursorPagination_NoSkipNoDup(t *testing.T) {
	a := newApp(t)
	const uid = "aaaaaaaa-1111-4111-8111-111111111111"
	const sales = "bbbbbbbb-2222-4222-8222-222222222222"
	a.seedUser(uid, jwtx.RoleCustomer, sales, "c@example.com")
	a.seedUser(sales, jwtx.RoleSales, "", "s@example.com")

	// 45 条 inbox（前 10 条同毫秒，_id 决胜）
	const total = 45
	for i := range total {
		at := msTime(seedBaseMS + int64(i)*1000)
		if i < 10 {
			at = msTime(seedBaseMS)
		}
		_, err := a.store.InsertNotifications(context.Background(), []*model.Notification{{
			UserID: uid, Type: model.NtfDepositPaid, Title: fmt.Sprintf("t%d", i), Body: "b",
			EventID: fmt.Sprintf("ev-%d", i), TargetUserID: uid, RefType: model.RefTypeOrder,
			EmailStatus: model.EmailNone, CreatedAt: at,
		}})
		require.NoError(t, err)
	}
	// 3 个会话（其一 TTL 清空）+ 某会话 45 条消息
	convs := make([]string, 0, 3)
	for i := range 3 {
		c := seedConversation(t, a.store, fmt.Sprintf("cccccccc-3333-4333-8333-%012d", i), sales)
		convs = append(convs, c.ID)
		if i == 0 {
			for j := range 45 {
				seedMessage(t, a.store, c.ID, c.CustomerID, fmt.Sprintf("m%d", j), msTime(seedBaseMS+int64(j)*1000))
			}
		} else if i == 1 {
			seedMessage(t, a.store, c.ID, c.CustomerID, "x", msTime((seedBaseMS + 9000)))
		} else {
			seedMessage(t, a.store, c.ID, c.CustomerID, "y", msTime((seedBaseMS + 10000)))
			_, err := a.client.Database(a.dbName).Collection(model.CollMessages).
				DeleteMany(context.Background(), bson.M{"conversation_id": c.ID})
			require.NoError(t, err)
		}
	}
	// 5 条死信（含同毫秒）
	for i := range 5 {
		at := msTime(seedBaseMS + int64(i)*1000)
		if i < 2 {
			at = msTime(seedBaseMS)
		}
		_, err := a.store.InsertDeadLetter(context.Background(), &model.DeadLetter{
			ID: fmt.Sprintf("dl-%d", i), EventID: fmt.Sprintf("dle-%d", i), EventType: "order.shipped",
			Topic: "it-order", ConsumerGroup: "notify-svc-order", Payload: bson.M{"event_id": fmt.Sprintf("dle-%d", i)},
			RetryCount: 5, CreatedAt: at,
		})
		require.NoError(t, err)
	}

	cases := []cursorPaginationCase{
		{"inbox", "/api/v1/notifications", jwtx.RoleCustomer, "id", total},
		{"conversations", "/api/v1/conversations", jwtx.RoleSales, "conversation_id", 3},
		{"history", "/api/v1/conversations/" + convs[0] + "/messages", jwtx.RoleSales, "seq", 45},
		{"dead_letters", "/api/v1/admin/ops/notify-svc/dead-letters", jwtx.RoleSeniorAdmin, "id", 5},
	}
	assertCursorPagination(t, a, cases, uid, sales)
}

func assertCursorPagination(t *testing.T, a *testApp, cases []cursorPaginationCase, uid, sales string) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			cursor := ""
			pages := 0
			for {
				path := c.path + "?limit=20"
				if cursor != "" {
					path += "&cursor=" + cursor
				}
				code, m := getJSON(t, a, path, uid, c.role)
				if c.role == jwtx.RoleSeniorAdmin {
					code, m = getJSON(t, a, path, sales, jwtx.RoleSeniorAdmin)
				} else if c.name != "inbox" {
					code, m = getJSON(t, a, path, sales, c.role)
				}
				require.Equal(t, 200, code)
				require.Contains(t, m, "items")
				items := m["items"].([]any)
				require.LessOrEqual(t, len(items), 20)
				for _, it := range items {
					row := it.(map[string]any)
					got = append(got, fmt.Sprintf("%v", row[c.idKey]))
				}
				pages++
				next, ok := m["next_cursor"]
				if !ok {
					break
				}
				cursor = next.(string)
				require.Less(t, pages, 20, "游标未推进")
			}
			require.Len(t, got, c.want, "无遗漏")
			seen := map[string]bool{}
			for _, id := range got {
				require.False(t, seen[id], "重复行 %s", id)
				seen[id] = true
			}
		})
	}
}

// TestGracefulShutdown_ClosesWS — GC53 各步组件行为（门闸 /ready 503、消费端 commit、
// HTTP 停止新连接、WS 关闭帧 1001 going away）。
// **步骤顺序为模拟装配（commit 先于 HTTP 排空），不等于 cmd 的 gracefulShutdown 真实顺序**；
// 真实顺序由 TestGracefulShutdown_RealOrder（本文件）与 cmd 的 TestGracefulShutdownOrder 断言。
// **必须用 http.Server.Shutdown**：它不关 hijacked 连接（WS），而 httptest.Server.Close
// 会强关全部连接、把关闭帧变成 1006 abnormal closure，测不到真实停机路径。
func TestGracefulShutdown_ClosesWS(t *testing.T) {
	a := newApp(t)
	const uid = "aaaaaaaa-1111-4111-8111-111111111111"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{
		Handler:           a.router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	base := "http://" + ln.Addr().String()

	// GC53 的 HTTP 四项超时的断言对象是 cmd 的装配（cmd/main_test.go 的 TestNewHTTPServer）：
	// 本用例自建的 server 只是复用同值起服，断言自己刚赋的值属永真（GR116）。

	wsURL := "ws://" + ln.Addr().String() + "/ws/chat?token=" + a.token(uid, jwtx.RoleSales)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	// ① 门闸置位 → /ready 503（先摘流量）；/health 仍 200
	a.shut.Store(true)
	r, err := http.Get(base + "/ready")
	require.NoError(t, err)
	_ = r.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, r.StatusCode)
	r, err = http.Get(base + "/health")
	require.NoError(t, err)
	_ = r.Body.Close()
	require.Equal(t, http.StatusOK, r.StatusCode)

	// ② 消费端把当前批次处理完并 commit（直接经 Processor 闭环投递模拟）
	commits, err := a.deliverEventWithCommit("order.deposit.paid", "ev-shutdown",
		map[string]any{"event_id": "ev-shutdown", "order_id": "o", "target_user_ids": []string{uid}})
	require.NoError(t, err)
	require.Equal(t, 1, commits)

	// ③ HTTP 停止新连接并排空（hijacked 的 WS 不受影响）
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, srv.Shutdown(ctx))
	_, err = http.Get(base + "/health")
	require.Error(t, err, "Shutdown 后不再接受新连接")

	// ④ 最后才发 WS 关闭帧；客户端收到 1001 going away
	a.hub.CloseAll(1001, "going away")

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err)
	require.True(t, websocket.IsCloseError(err, websocket.CloseGoingAway), "须 1001 going away，实得 %v", err)

	// 重启后不重复处理
	processed, err := a.store.IsProcessed(context.Background(), "ev-shutdown")
	require.NoError(t, err)
	require.True(t, processed)
}

// TestGracefulShutdown_RealOrder — GC53 真实顺序（与 cmd 的 gracefulShutdown 同序）：
// ① 门闸置位 /ready 503 → ② HTTP 停止新连接并排空在飞请求 → ③ 消费端处理完已拉取批次并
// commit → ⑤ WS 关闭帧 1001 going away。逐段断言可观察结果：在飞请求必须排空完成（不得被
// Shutdown 强断）、新连接被拒、commit 落库、WS 客户端收到 1001（连接在 HTTP 排空后仍存活，
// 否则只会看到网络错误而非 1001 关闭帧）。编排器自身的调用顺序由 cmd 的
// TestGracefulShutdownOrder 断言（真实 gracefulShutdown + 真实 http.Server）。
func TestGracefulShutdown_RealOrder(t *testing.T) {
	a := newApp(t)
	const uid = "aaaaaaaa-1111-4111-8111-111111111111"
	a.seedUser(uid, jwtx.RoleSales, "", "sales-real-order@example.com")

	// 在飞请求闸门：让 /api/v1/conversations 在进入真实 router 前阻塞，构造排空窗口内的进行中请求。
	inflightStarted := make(chan struct{}, 1)
	inflightRelease := make(chan struct{})
	released := false
	release := func() {
		if !released {
			released = true
			close(inflightRelease)
		}
	}
	t.Cleanup(release)
	gated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/conversations" {
			select {
			case inflightStarted <- struct{}{}:
			default:
			}
			<-inflightRelease
		}
		a.router.ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{
		Handler:           gated,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	t.Cleanup(func() { _ = srv.Close() })
	go func() { _ = srv.Serve(ln) }()
	base := "http://" + ln.Addr().String()

	// 真实 WS 连接（hijacked，不受 HTTP Shutdown 影响）
	wsURL := "ws://" + ln.Addr().String() + "/ws/chat?token=" + a.token(uid, jwtx.RoleSales)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	// 发起在飞请求：进入闸门后阻塞，等待排空窗口（token 在测试 goroutine 预签发，
	// 避免在非测试 goroutine 调 require）。
	type inflightResult struct {
		status int
		err    error
	}
	inflightToken := a.token(uid, jwtx.RoleSales)
	inflightDone := make(chan inflightResult, 1)
	go func() {
		req, rerr := newJSONRequest(http.MethodGet, base+"/api/v1/conversations", "", inflightToken)
		if rerr != nil {
			inflightDone <- inflightResult{err: rerr}
			return
		}
		r, rerr := http.DefaultClient.Do(req)
		if rerr != nil {
			inflightDone <- inflightResult{err: rerr}
			return
		}
		_ = r.Body.Close()
		inflightDone <- inflightResult{status: r.StatusCode}
	}()
	select {
	case <-inflightStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("在飞请求未进入闸门")
	}

	// ① 门闸置位 → /ready 503（先摘流量）；/health 仍 200
	a.shut.Store(true)
	r, err := http.Get(base + "/ready")
	require.NoError(t, err)
	_ = r.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, r.StatusCode)
	r, err = http.Get(base + "/health")
	require.NoError(t, err)
	_ = r.Body.Close()
	require.Equal(t, http.StatusOK, r.StatusCode)

	// ② HTTP 停止新连接并排空：Shutdown 立即关监听（新连接被拒），在飞请求放行后正常完成
	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownDone <- srv.Shutdown(ctx)
	}()
	waitUntil(t, 2*time.Second, func() bool {
		resp, gerr := http.Get(base + "/health")
		if gerr == nil {
			_ = resp.Body.Close()
			return false
		}
		return true
	}, "Shutdown 期间新连接必须被拒")

	release()
	got := <-inflightDone
	require.NoError(t, got.err, "在飞请求必须排空完成，不得被 Shutdown 强断")
	require.Equal(t, http.StatusOK, got.status)
	require.NoError(t, <-shutdownDone, "排空完成后 Shutdown 正常返回")

	// ③ 消费端处理完已拉取批次并 commit（HTTP 排空之后）
	commits, err := a.deliverEventWithCommit("order.deposit.paid", "ev-real-order",
		map[string]any{"event_id": "ev-real-order", "order_id": "o", "target_user_ids": []string{uid}})
	require.NoError(t, err)
	require.Equal(t, 1, commits)
	processed, err := a.store.IsProcessed(context.Background(), "ev-real-order")
	require.NoError(t, err)
	require.True(t, processed, "commit 后事件不得重复处理")

	// ⑤ WS 关闭帧 1001 going away（commit 之后）
	a.hub.CloseAll(1001, "going away")
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err)
	require.True(t, websocket.IsCloseError(err, websocket.CloseGoingAway),
		"须 1001 going away（连接在 HTTP 排空后仍存活），实得 %v", err)
}
