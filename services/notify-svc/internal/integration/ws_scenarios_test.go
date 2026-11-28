//go:build integration

// §一 必测场景（GC32）与 WS 端到端断言。四个 TestMust_ 前缀供 DoD D15 单独运行。

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/grpc/codes"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// TestMust_RoleScoping — N5 角色限定回归（L213）：五种非 customer 角色建连成功且
// GetUser 计数 0；customer 有销售 → 成功计数 1；无销售 → 403 且不建会话行；
// NotFound → 401；Unavailable → 503（经 2 次重试）。
func TestMust_RoleScoping(t *testing.T) {
	a := newApp(t)
	const customer = "aaaaaaaa-1111-4111-8111-111111111111"
	const sales = "bbbbbbbb-2222-4222-8222-222222222222"
	a.seedUser(sales, jwtx.RoleSales, "", "sales@example.com")

	for _, role := range []string{jwtx.RoleSales, jwtx.RoleSupplier, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleInspector} {
		t.Run(role, func(t *testing.T) {
			before, _, _ := a.users.counts()
			uid := "cccccccc-3333-4333-8333-" + fmt.Sprintf("%012d", len(role))
			conn := a.dialWS(uid, role)
			require.NotNil(t, conn)
			after, _, _ := a.users.counts()
			require.Equal(t, before, after, "%s 不得调 GetUser", role)
		})
	}

	t.Run("customer_with_sales", func(t *testing.T) {
		a.seedUser(customer, jwtx.RoleCustomer, sales, "cust@example.com")
		before, _, _ := a.users.counts()
		conn := a.dialWS(customer, jwtx.RoleCustomer)
		require.NotNil(t, conn)
		after, _, _ := a.users.counts()
		require.Equal(t, before+1, after, "仅连接时查询一次")
	})

	t.Run("customer_without_sales_403", func(t *testing.T) {
		const noSales = "dddddddd-4444-4444-8444-444444444444"
		a.seedUser(noSales, jwtx.RoleCustomer, "", "nosales@example.com")
		require.Equal(t, 403, a.dialWSStatus(noSales, jwtx.RoleCustomer))
		require.Zero(t, a.countDocs(model.CollConversations, bson.M{"customer_id": noSales}),
			"不得创建 sales_id=NULL 的会话行")
	})

	t.Run("getuser_not_found_401", func(t *testing.T) {
		require.Equal(t, 401, a.dialWSStatus("eeeeeeee-5555-4555-8555-555555555555", jwtx.RoleCustomer))
	})

	t.Run("getuser_unavailable_503", func(t *testing.T) {
		a.users.mu.Lock()
		a.users.getUserErr, a.users.hasGetErr = codes.Unavailable, true
		a.users.mu.Unlock()
		t.Cleanup(func() {
			a.users.mu.Lock()
			a.users.hasGetErr = false
			a.users.mu.Unlock()
		})
		require.Equal(t, 503, a.dialWSStatus(customer, jwtx.RoleCustomer))
	})
}

// TestMust_ConversationConcurrentCreate — L220：20 goroutine 并发首条消息（同 customer、
// 省略 conversation_id）→ 会话恰 1 行、messages 20 行、seq 为 1..20 的排列、send_ack 全返回。
func TestMust_ConversationConcurrentCreate(t *testing.T) {
	a := newApp(t)
	const customer = "aaaaaaaa-1111-4111-8111-111111111111"
	const sales = "bbbbbbbb-2222-4222-8222-222222222222"
	a.seedUser(customer, jwtx.RoleCustomer, sales, "c@example.com")
	a.seedUser(sales, jwtx.RoleSales, "", "s@example.com")

	const n = 20
	conns := make([]*websocket.Conn, n)
	for i := range n {
		conns[i] = a.dialWS(customer, jwtx.RoleCustomer)
	}

	// goroutine 内不做 require 断言（FailNow 只能在测试 goroutine 调用）：错误经 errs 带回主测试
	// goroutine 统一判定——errs 不再是此前「从不写入、断言永真」的死变量（GR116 / GR117）。
	var wg sync.WaitGroup
	seqs := make([]uint64, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := sendFrameE(conns[i], service.FrameSendMessage, map[string]any{
				"client_msg_id": fmt.Sprintf("c-%d", i), "kind": model.KindText, "payload": "hi",
			}); err != nil {
				errs[i] = fmt.Errorf("send: %w", err)
				return
			}
			f, _, err := readUntilE(conns[i], service.FrameSendAck, 15*time.Second)
			if err != nil {
				errs[i] = fmt.Errorf("read send_ack: %w", err)
				return
			}
			ack, err := ackOfE(f)
			if err != nil {
				errs[i] = err
				return
			}
			seqs[i] = ack.Seq
		}()
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "第 %d 条连接", i)
	}

	require.Equal(t, int64(1), a.countDocs(model.CollConversations, bson.M{"customer_id": customer}), "一客一会话")
	require.Equal(t, int64(n), a.countDocs(model.CollMessages, bson.M{}))
	seen := map[uint64]bool{}
	for _, s := range seqs {
		require.False(t, seen[s], "seq 重复 %d", s)
		seen[s] = true
	}
	for want := uint64(1); want <= n; want++ {
		require.True(t, seen[want], "seq 缺 %d", want)
	}
}

// TestMust_ReadSeqMonotonic — L179：位点单调且有上界。上报 5 → 未读 0；
// 并发上报 3 与 5 → 仍 5；last_seq+1 / uint64 极大值 / 超 uint64 → 均 400 且位点不变；
// 非参与者 → 403。
func TestMust_ReadSeqMonotonic(t *testing.T) {
	a := newApp(t)
	const customer = "aaaaaaaa-1111-4111-8111-111111111111"
	const sales = "bbbbbbbb-2222-4222-8222-222222222222"
	a.seedUser(customer, jwtx.RoleCustomer, sales, "c@example.com")
	a.seedUser(sales, jwtx.RoleSales, "", "s@example.com")

	conv := seedConversation(t, a.store, customer, sales)
	for i := 1; i <= 5; i++ {
		seedMessage(t, a.store, conv.ID, customer, fmt.Sprintf("m%d", i), msTime(1764115200000+int64(i)*1000))
	}

	post := func(userID, role, body string) int {
		tok := a.token(userID, role)
		req, _ := newJSONRequest("POST", a.server.URL+"/api/v1/conversations/"+conv.ID+"/read", body, tok)
		return doRequest(t, a.server, req)
	}

	require.Equal(t, 204, post(sales, jwtx.RoleSales, `{"last_read_seq":5}`))
	require.Equal(t, int64(0), unreadOf(t, a, sales, conv.ID))

	// 并发上报同样不进 require（token 预先算好）：错误经 channel 带回测试 goroutine 判定。
	tok := a.token(sales, jwtx.RoleSales)
	var wg sync.WaitGroup
	postErrs := make(chan error, 2)
	for _, v := range []string{`{"last_read_seq":3}`, `{"last_read_seq":5}`} {
		wg.Add(1)
		go func(body string) {
			defer wg.Done()
			req, err := newJSONRequest(http.MethodPost, a.server.URL+"/api/v1/conversations/"+conv.ID+"/read", body, tok)
			if err != nil {
				postErrs <- err
				return
			}
			code, err := doRequestE(a.server, req)
			if err != nil {
				postErrs <- err
				return
			}
			if code != http.StatusNoContent {
				postErrs <- fmt.Errorf("并发上报 %s: got HTTP %d", body, code)
			}
		}(v)
	}
	wg.Wait()
	close(postErrs)
	for err := range postErrs {
		require.NoError(t, err, "并发上报不得回退")
	}
	require.Equal(t, uint64(5), readSeqOf(t, a, conv.ID, sales), "并发上报不得回退")

	for _, body := range []string{
		`{"last_read_seq":6}`,
		`{"last_read_seq":18446744073709551615}`,
		`{"last_read_seq":18446744073709551616}`,
		`{"last_read_seq":-1}`,
		`{"last_read_seq":1.5}`,
		`{}`,
	} {
		require.Equal(t, 400, post(sales, jwtx.RoleSales, body), "body=%s", body)
		require.Equal(t, uint64(5), readSeqOf(t, a, conv.ID, sales), "越界不得写位点")
	}
	require.Equal(t, 403, post("cccccccc-3333-4333-8333-333333333333", jwtx.RoleSales, `{"last_read_seq":1}`))
}

// TestRebindSales_ResetsReadSeq — N42：换绑后重新建连 → sales_id 更新、
// 新销售 participant 位点 0、历史消息仍在同一会话。
func TestRebindSales_ResetsReadSeq(t *testing.T) {
	a := newApp(t)
	const customer = "aaaaaaaa-1111-4111-8111-111111111111"
	const oldSales = "bbbbbbbb-2222-4222-8222-222222222222"
	const newSales = "cccccccc-3333-4333-8333-333333333333"
	a.seedUser(customer, jwtx.RoleCustomer, oldSales, "c@example.com")
	a.seedUser(oldSales, jwtx.RoleSales, "", "old@example.com")
	a.seedUser(newSales, jwtx.RoleSales, "", "new@example.com")

	conn := a.dialWS(customer, jwtx.RoleCustomer)
	sendFrame(t, conn, service.FrameSendMessage, map[string]any{
		"client_msg_id": "c1", "kind": model.KindText, "payload": "hello",
	})
	ack, _ := readUntil(t, conn, service.FrameSendAck, 10*time.Second)
	convID := ackOf(t, ack).ConversationID

	// 旧销售读到位点 1
	require.NoError(t, a.store.AdvanceReadSeq(context.Background(), convID, oldSales, 1))

	// 换绑：目录返回新销售 → 下次建连触发 RebindSales
	a.seedUser(customer, jwtx.RoleCustomer, newSales, "c@example.com")
	conn2 := a.dialWS(customer, jwtx.RoleCustomer)
	require.NotNil(t, conn2)

	conv, err := a.store.GetConversation(context.Background(), convID)
	require.NoError(t, err)
	require.Equal(t, newSales, conv.SalesID)
	require.Equal(t, newSales, conv.Participants[1].UserID)
	require.Equal(t, uint64(0), conv.Participants[1].LastReadSeq, "新销售未读历史")
	require.Equal(t, customer, conv.Participants[0].UserID)

	msgs, err := a.store.ListMessagesAfter(context.Background(), convID, 0, 200)
	require.NoError(t, err)
	require.Len(t, msgs, 1, "历史消息保留在同一会话")
	require.Equal(t, int64(1), a.countDocs(model.CollConversations, bson.M{"customer_id": customer}))
}

// TestWSFrames_MultiConnNotification — N11 / N42 ② / N44 / N6 / N10 / N30 ①。
func TestWSFrames_MultiConnNotification(t *testing.T) {
	a := newApp(t)
	const customer = "aaaaaaaa-1111-4111-8111-111111111111"
	const sales = "bbbbbbbb-2222-4222-8222-222222222222"
	const other = "cccccccc-3333-4333-8333-333333333333"
	a.seedUser(customer, jwtx.RoleCustomer, sales, "c@example.com")
	a.seedUser(sales, jwtx.RoleSales, "", "s@example.com")
	a.seedUser(other, jwtx.RoleSupplier, "", "o@example.com")

	sales1 := a.dialWS(sales, jwtx.RoleSales)
	sales2 := a.dialWS(sales, jwtx.RoleSales)
	cust := a.dialWS(customer, jwtx.RoleCustomer)
	otherConn := a.dialWS(other, jwtx.RoleSupplier)

	sendFrame(t, cust, service.FrameSendMessage, map[string]any{
		"client_msg_id": "c1", "kind": model.KindText, "payload": "hi",
	})
	ack, others := readUntil(t, cust, service.FrameSendAck, 10*time.Second)
	sa := ackOf(t, ack)

	// N11：销售两条连接与客户连接均收 chat_message（客户自己的回显可能先于 ack）
	echoed := false
	for _, f := range others {
		if f.FrameType == service.FrameChatMessage {
			echoed = true
		}
	}
	if !echoed {
		f, _ := readUntil(t, cust, service.FrameChatMessage, 10*time.Second)
		require.Equal(t, service.FrameChatMessage, f.FrameType)
	}
	for _, c := range []*websocket.Conn{sales1, sales2} {
		f, _ := readUntil(t, c, service.FrameChatMessage, 10*time.Second)
		b, _ := json.Marshal(f.Payload)
		require.Contains(t, string(b), `"seq":1`)
		require.Contains(t, string(b), sa.ConversationID)
	}
	// N42 ②：发送方（客户）participant 位点已推进到新 seq
	conv, err := a.store.GetConversation(context.Background(), sa.ConversationID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), conv.Participants[0].LastReadSeq)

	// 生产 #8 事件（target_user_ids 含该销售）→ 销售两条连接各收 notification + unread_count
	evID := "ev-ws-1"
	payload := map[string]any{"event_id": evID, "sourcing_id": "src-1", "target_user_ids": []string{sales}}
	require.NoError(t, a.deliverEvent("sourcing.quote.deadline", evID, payload))

	for _, c := range []*websocket.Conn{sales1, sales2} {
		f := readFrame(t, c, 10*time.Second)
		require.Equal(t, service.FrameNotification, f.FrameType)
		b, _ := json.Marshal(f.Payload)
		require.Contains(t, string(b), `"type":"#8"`)
		require.Contains(t, string(b), `"ref_type":"sourcing"`)
		require.Contains(t, string(b), `"ref_id":"src-1"`)
		require.Contains(t, string(b), `"title"`)
		require.Contains(t, string(b), `"body"`)
		uf := readFrame(t, c, 10*time.Second)
		require.Equal(t, service.FrameUnreadCount, uf.FrameType)
		ub, _ := json.Marshal(uf.Payload)
		require.Contains(t, string(ub), `"unread_count":1`)
	}
	// 非目标连接零 notification 帧
	require.NoError(t, otherConn.SetReadDeadline(time.Now().Add(300*time.Millisecond)))
	_, _, err = otherConn.ReadMessage()
	require.Error(t, err, "非目标用户不得收到 notification")

	// unread_count 与 REST 端点同值
	require.Equal(t, int64(1), inboxUnread(t, a, sales))

	// N10：同用户第 21 条连接 → 429
	conns := []*websocket.Conn{sales1, sales2}
	for len(conns) < model.PerPageUserConns {
		conns = append(conns, a.dialWS(sales, jwtx.RoleSales))
	}
	require.Equal(t, 429, a.dialWSStatus(sales, jwtx.RoleSales))

	// N30 ①：> 64KB 帧 → 服务端以 1009 关闭
	big := a.dialWS(other, jwtx.RoleSupplier)
	frame, _ := json.Marshal(service.OutboundFrame{FrameType: service.FrameSendMessage,
		Payload: map[string]any{"client_msg_id": "big", "kind": model.KindText, "payload": string(make([]byte, 70<<10))}})
	_ = big.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = big.WriteMessage(websocket.TextMessage, frame)
	_ = big.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, err = big.ReadMessage()
	require.Error(t, err)
	require.True(t, websocket.IsCloseError(err, websocket.CloseMessageTooBig), "帧超限须 1009，实得 %v", err)
}

// TestWSFrames_InstanceLimit — N10：WS_MAX_CONNECTIONS=2 → 第 3 条连接 503。
func TestWSFrames_InstanceLimit(t *testing.T) {
	a := newApp(t, withMaxConns(2))
	u1 := "aaaaaaaa-1111-4111-8111-111111111111"
	u2 := "bbbbbbbb-2222-4222-8222-222222222222"
	u3 := "cccccccc-3333-4333-8333-333333333333"
	a.dialWS(u1, jwtx.RoleSales)
	a.dialWS(u2, jwtx.RoleSales)
	require.Equal(t, 503, a.dialWSStatus(u3, jwtx.RoleSales))
}
