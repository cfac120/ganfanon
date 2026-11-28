package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

const testSecret = "0123456789abcdef0123456789abcdef"

// fakeSvc 是 service.Service 替身：逐方法可注入，并记录入参以断言 handler 原样透传。
type fakeSvc struct {
	listInboxFn     func(context.Context, string, service.InboxQuery) (service.InboxPage, error)
	unreadInboxFn   func(context.Context, string) (int64, error)
	markInboxReadFn func(context.Context, string, string) error
	markAllReadFn   func(context.Context, string) (int64, error)
	listConvsFn     func(context.Context, string, string, string, int) (service.ConversationPage, error)
	historyFn       func(context.Context, string, string, string, int) (service.MessagePage, error)
	convUnreadFn    func(context.Context, string) (int64, error)
	markConvReadFn  func(context.Context, string, string, uint64) error
	listDLFn        func(context.Context, string, string, int) (service.DeadLetterPage, error)
	replayFn        func(context.Context, string, string) (service.ReplayResult, error)
	authorizeConnFn func(context.Context, *jwtx.CustomClaims) (service.ConnIdentity, error)
	handleSendFn    func(context.Context, service.ConnIdentity, service.InboundMessage) (service.SendAck, error)
	catchupFn       func(context.Context, service.ConnIdentity, string, uint64, int) ([]service.OutboundMessage, bool, error)

	gotQuery  service.InboxQuery
	gotConvID string
	gotSeq    uint64
	gotGroup  string
	gotActor  string
}

func (f *fakeSvc) ListInbox(ctx context.Context, u string, q service.InboxQuery) (service.InboxPage, error) {
	f.gotQuery = q
	if f.listInboxFn != nil {
		return f.listInboxFn(ctx, u, q)
	}
	return service.InboxPage{Items: []service.InboxRow{}}, nil
}
func (f *fakeSvc) UnreadInbox(ctx context.Context, u string) (int64, error) {
	if f.unreadInboxFn != nil {
		return f.unreadInboxFn(ctx, u)
	}
	return 3, nil
}
func (f *fakeSvc) MarkInboxRead(ctx context.Context, u, id string) error {
	if f.markInboxReadFn != nil {
		return f.markInboxReadFn(ctx, u, id)
	}
	return nil
}
func (f *fakeSvc) MarkAllInboxRead(ctx context.Context, u string) (int64, error) {
	if f.markAllReadFn != nil {
		return f.markAllReadFn(ctx, u)
	}
	return 2, nil
}
func (f *fakeSvc) ListConversations(ctx context.Context, u, role, cursor string, limit int) (service.ConversationPage, error) {
	if f.listConvsFn != nil {
		return f.listConvsFn(ctx, u, role, cursor, limit)
	}
	return service.ConversationPage{Items: []service.ConversationRow{}}, nil
}
func (f *fakeSvc) ConversationHistory(ctx context.Context, u, id, cursor string, limit int) (service.MessagePage, error) {
	f.gotConvID = id
	if f.historyFn != nil {
		return f.historyFn(ctx, u, id, cursor, limit)
	}
	return service.MessagePage{Items: []service.OutboundMessage{}}, nil
}
func (f *fakeSvc) ConversationUnread(ctx context.Context, u string) (int64, error) {
	if f.convUnreadFn != nil {
		return f.convUnreadFn(ctx, u)
	}
	return 5, nil
}
func (f *fakeSvc) MarkConversationRead(ctx context.Context, u, id string, seq uint64) error {
	f.gotConvID, f.gotSeq = id, seq
	if f.markConvReadFn != nil {
		return f.markConvReadFn(ctx, u, id, seq)
	}
	return nil
}
func (f *fakeSvc) ListDeadLetters(ctx context.Context, g, cursor string, limit int) (service.DeadLetterPage, error) {
	f.gotGroup = g
	if f.listDLFn != nil {
		return f.listDLFn(ctx, g, cursor, limit)
	}
	return service.DeadLetterPage{Items: []service.DeadLetterRow{}}, nil
}
func (f *fakeSvc) ReplayDeadLetter(ctx context.Context, actor, id string) (service.ReplayResult, error) {
	f.gotActor = actor
	if f.replayFn != nil {
		return f.replayFn(ctx, actor, id)
	}
	return service.ReplayResult{Replayed: true, ID: id, Source: "consume"}, nil
}
func (f *fakeSvc) AuthorizeConn(ctx context.Context, c *jwtx.CustomClaims) (service.ConnIdentity, error) {
	if f.authorizeConnFn != nil {
		return f.authorizeConnFn(ctx, c)
	}
	return service.ConnIdentity{UserID: c.Subject, Role: c.Role, Exp: time.Now().Add(time.Hour)}, nil
}
func (f *fakeSvc) HandleSend(ctx context.Context, id service.ConnIdentity, in service.InboundMessage) (service.SendAck, error) {
	if f.handleSendFn != nil {
		return f.handleSendFn(ctx, id, in)
	}
	return service.SendAck{ClientMsgID: in.ClientMsgID, ConversationID: in.ConversationID, Seq: 1}, nil
}
func (f *fakeSvc) Catchup(ctx context.Context, id service.ConnIdentity, conv string, after uint64, limit int) ([]service.OutboundMessage, bool, error) {
	if f.catchupFn != nil {
		return f.catchupFn(ctx, id, conv, after, limit)
	}
	return nil, false, nil
}
func (f *fakeSvc) HandleEvent(context.Context, service.Event) (bool, error) {
	return false, nil
}

// zeroRevocation 是恒「从未吊销」的 RevocationChecker。
type zeroRevocation struct{}

func (zeroRevocation) RevokedAt(context.Context, string) (time.Time, error) { return time.Time{}, nil }

func newTestRouter(t *testing.T, svc service.Service) (*gin.Engine, *service.Hub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	hub := service.NewHub(nil, 1000, "test")
	auth, err := middleware.NewTokenAuthenticator(testSecret, zeroRevocation{})
	require.NoError(t, err)
	var shutting atomic.Bool
	r := NewRouter(Deps{
		Svc: svc, Hub: hub, Authenticator: auth,
		JWTSecret: testSecret, Revocation: zeroRevocation{},
		ServiceName: "notify-svc", TracerProvider: noop.NewTracerProvider(),
		MongoChecker: staticChecker{}, ShuttingDown: &shutting,
	})
	return r, hub
}

type staticChecker struct{ err error }

func (staticChecker) Name() string                  { return "mongodb" }
func (c staticChecker) Check(context.Context) error { return c.err }

func tokenFor(t *testing.T, userID, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, testSecret)
	require.NoError(t, err)
	return tok
}

// doReq 是 do 的可选参数：Token 非空时加 Bearer 头，Body 非空时作为 JSON 请求体。
type doReq struct {
	Token string
	Body  string
}

func do(t *testing.T, r *gin.Engine, method, path string, opt doReq) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if opt.Body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(opt.Body))
		req.Header.Set("Content-Type", "application/json")
	}
	if opt.Token != "" {
		req.Header.Set("Authorization", "Bearer "+opt.Token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m), "body=%s", w.Body.String())
	return m
}

// TestRouter — §9.5 十一行逐格：方法 / 路径 / 角色 / 成功码 / 错误码 / 响应字段。
func TestRouter(t *testing.T) {
	testRouterNotificationValidation(t)
	testRouterNotificationActions(t)
	testRouterConversations(t)
	testRouterOps(t)
	testRouterInfrastructure(t)
}

func testRouterNotificationValidation(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	const convID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	const oid = "674a1b2c3d4e5f60718293a4"

	t.Run("row2_notifications_requires_token", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/api/v1/notifications", doReq{})
		require.Equal(t, http.StatusUnauthorized, w.Code)
		m := decode(t, w)
		require.Equal(t, float64(40100), m["code"])
		require.Equal(t, "authorization token required", m["message"])
		require.Contains(t, m, "trace_id")
	})

	t.Run("row2_limit_over_100", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/api/v1/notifications?limit=101", doReq{Token: tokenFor(t, uid, "customer")})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Equal(t, float64(40001), decode(t, w)["code"])
	})

	t.Run("row2_invalid_cursor", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/api/v1/notifications?cursor=!!!", doReq{Token: tokenFor(t, uid, "customer")})
		require.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("row2_type_and_time_validation_forwarded", func(t *testing.T) {
		// 校验本体在 service（组件④ TestConversationAndInbox_Inbox 已断言）；
		// 此处断言 handler 原样透传筛选参数并把 ErrInvalidParam 映射为 400。
		svc := &fakeSvc{listInboxFn: func(context.Context, string, service.InboxQuery) (service.InboxPage, error) {
			return service.InboxPage{}, apperr.ErrInvalidParam
		}}
		r, _ := newTestRouter(t, svc)
		w := do(t, r, "GET", "/api/v1/notifications?type=foo", doReq{Token: tokenFor(t, uid, "customer")})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Equal(t, "foo", svc.gotQuery.Type)

		w = do(t, r, "GET", "/api/v1/notifications?created_from=2026-11-27T00:00:00Z&created_to=2026-11-26T00:00:00Z",
			doReq{Token: tokenFor(t, uid, "customer")})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Equal(t, "2026-11-27T00:00:00Z", svc.gotQuery.CreatedFrom)
		require.Equal(t, "2026-11-26T00:00:00Z", svc.gotQuery.CreatedTo)
	})

	t.Run("row2_items_envelope", func(t *testing.T) {
		svc := &fakeSvc{listInboxFn: func(context.Context, string, service.InboxQuery) (service.InboxPage, error) {
			return service.InboxPage{Items: []service.InboxRow{{ID: oid, Type: "#4", Title: "t", Body: "b"}}, NextCursor: "nc"}, nil
		}}
		r, _ := newTestRouter(t, svc)
		w := do(t, r, "GET", "/api/v1/notifications", doReq{Token: tokenFor(t, uid, "customer")})
		require.Equal(t, http.StatusOK, w.Code)
		m := decode(t, w)
		require.Contains(t, m, "items")
		require.Equal(t, "nc", m["next_cursor"])
		items := m["items"].([]any)
		row := items[0].(map[string]any)
		for _, k := range []string{"id", "type", "title", "body", "read", "ref_type", "ref_id", "created_at"} {
			require.Contains(t, row, k)
		}
		for _, k := range []string{"user_id", "event_id", "target_user_id", "language", "email_status"} {
			require.NotContains(t, row, k, "内部字段不得出 REST 响应")
		}
	})

}

func testRouterNotificationActions(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	const convID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	const oid = "674a1b2c3d4e5f60718293a4"

	t.Run("row3_unread_count", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/api/v1/notifications/unread-count", doReq{Token: tokenFor(t, uid, "supplier")})
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, float64(3), decode(t, w)["unread_count"])
	})

	t.Run("row4_mark_read", func(t *testing.T) {
		svc := &fakeSvc{}
		r, _ := newTestRouter(t, svc)
		tok := tokenFor(t, uid, "customer")
		w := do(t, r, "POST", "/api/v1/notifications/"+oid+"/read", doReq{Token: tok})
		require.Equal(t, http.StatusNoContent, w.Code)
		require.Empty(t, w.Body.String(), "204 无响应体")

		w = do(t, r, "POST", "/api/v1/notifications/not-hex/read", doReq{Token: tok})
		require.Equal(t, http.StatusBadRequest, w.Code, "非 ObjectId hex → 400")

		svc.markInboxReadFn = func(context.Context, string, string) error { return apperr.ErrNotFound }
		w = do(t, r, "POST", "/api/v1/notifications/"+oid+"/read", doReq{Token: tok})
		require.Equal(t, http.StatusNotFound, w.Code, "不存在 / 非本人 → 404")
	})

	t.Run("row5_read_all", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "POST", "/api/v1/notifications/read-all", doReq{Token: tokenFor(t, uid, "customer")})
		require.Equal(t, http.StatusNoContent, w.Code)
		require.Empty(t, w.Body.String())
	})

}

func testRouterConversations(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	const convID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	const oid = "674a1b2c3d4e5f60718293a4"

	t.Run("row6_history_role_and_uuid", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/api/v1/conversations/"+convID+"/messages", doReq{Token: tokenFor(t, uid, "supplier")})
		require.Equal(t, http.StatusForbidden, w.Code, "C/S 之外角色 403")
		w = do(t, r, "GET", "/api/v1/conversations/not-a-uuid/messages", doReq{Token: tokenFor(t, uid, "sales")})
		require.Equal(t, http.StatusBadRequest, w.Code, "非 UUID → 400")
		w = do(t, r, "GET", "/api/v1/conversations/"+convID+"/messages", doReq{Token: tokenFor(t, uid, "sales")})
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, decode(t, w), "items")
	})

	t.Run("row7_conversations_items", func(t *testing.T) {
		svc := &fakeSvc{listConvsFn: func(context.Context, string, string, string, int) (service.ConversationPage, error) {
			return service.ConversationPage{Items: []service.ConversationRow{{ConversationID: convID, PeerUserID: "p", PeerName: "n", PeerRole: "customer"}}}, nil
		}}
		r, _ := newTestRouter(t, svc)
		w := do(t, r, "GET", "/api/v1/conversations", doReq{Token: tokenFor(t, uid, "sales")})
		require.Equal(t, http.StatusOK, w.Code)
		m := decode(t, w)
		require.Contains(t, m, "items")
		require.NotContains(t, m, "next_cursor", "空页 next_cursor 缺省不出现")
	})

	t.Run("row8_conversation_unread_independent", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/api/v1/conversations/unread-count", doReq{Token: tokenFor(t, uid, "sales")})
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, float64(5), decode(t, w)["unread_count"], "与 inbox 未读是两个独立端点")
	})

	t.Run("row9_mark_conversation_read", func(t *testing.T) {
		svc := &fakeSvc{}
		r, _ := newTestRouter(t, svc)
		tok := tokenFor(t, uid, "sales")
		w := do(t, r, "POST", "/api/v1/conversations/"+convID+"/read", doReq{Token: tok, Body: `{"last_read_seq":5}`})
		require.Equal(t, http.StatusNoContent, w.Code)
		require.Empty(t, w.Body.String())
		require.Equal(t, uint64(5), svc.gotSeq)

		w = do(t, r, "POST", "/api/v1/conversations/not-a-uuid/read", doReq{Token: tok, Body: `{"last_read_seq":1}`})
		require.Equal(t, http.StatusBadRequest, w.Code)

		w = do(t, r, "POST", "/api/v1/conversations/"+convID+"/read", doReq{Token: tok, Body: `{"last_read_seq":-1}`})
		require.Equal(t, http.StatusBadRequest, w.Code, "负数 → 400")

		w = do(t, r, "POST", "/api/v1/conversations/"+convID+"/read", doReq{Token: tok, Body: `{"last_read_seq":1.5}`})
		require.Equal(t, http.StatusBadRequest, w.Code, "非整数 → 400")

		w = do(t, r, "POST", "/api/v1/conversations/"+convID+"/read", doReq{Token: tok, Body: `{}`})
		require.Equal(t, http.StatusBadRequest, w.Code, "缺省 → 400")

		w = do(t, r, "POST", "/api/v1/conversations/"+convID+"/read", doReq{Token: tok, Body: `{"last_read_seq":18446744073709551616}`})
		require.Equal(t, http.StatusBadRequest, w.Code, "超 uint64 → 400")

		svc.markConvReadFn = func(context.Context, string, string, uint64) error { return apperr.ErrInvalidParam }
		w = do(t, r, "POST", "/api/v1/conversations/"+convID+"/read", doReq{Token: tok, Body: `{"last_read_seq":9}`})
		require.Equal(t, http.StatusBadRequest, w.Code, "越界 → 400")
	})

}

func testRouterOps(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	const convID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	const oid = "674a1b2c3d4e5f60718293a4"

	t.Run("row10_dead_letters_sa_only", func(t *testing.T) {
		svc := &fakeSvc{listDLFn: func(context.Context, string, string, int) (service.DeadLetterPage, error) {
			return service.DeadLetterPage{Items: []service.DeadLetterRow{{
				ID: "dl-1", Source: "consume", Replayable: true,
				Payload:      json.RawMessage(`{"event_id":"ev-1","order_id":"o-1","n":5}`),
				TraceContext: json.RawMessage(`{"traceparent":"00-abc-def-01"}`),
			}}}, nil
		}}
		r, _ := newTestRouter(t, svc)
		w := do(t, r, "GET", "/api/v1/admin/ops/notify-svc/dead-letters", doReq{Token: tokenFor(t, uid, "admin")})
		require.Equal(t, http.StatusForbidden, w.Code, "SA-only：admin 不含 senior_admin 的反向")
		w = do(t, r, "GET", "/api/v1/admin/ops/notify-svc/dead-letters", doReq{Token: tokenFor(t, uid, "senior_admin")})
		require.Equal(t, http.StatusOK, w.Code)
		m := decode(t, w)
		require.Contains(t, m, "items")
		require.NotContains(t, m, "next_cursor")
		require.Empty(t, svc.gotGroup, "缺省不按消费组筛选（本服务死信全属 notify-svc 五组）")

		// OR20 ④：payload / trace_context 在**线上字节**里是 JSON 对象，不是被转义的字符串。
		row := m["items"].([]any)[0].(map[string]any)
		require.Equal(t, map[string]any{"event_id": "ev-1", "order_id": "o-1", "n": float64(5)}, row["payload"])
		require.Equal(t, map[string]any{"traceparent": "00-abc-def-01"}, row["trace_context"])
		require.Contains(t, w.Body.String(), `"payload":{"event_id"`)
		w = do(t, r, "GET", "/api/v1/admin/ops/notify-svc/dead-letters?consumer_group=notify-svc-order",
			doReq{Token: tokenFor(t, uid, "senior_admin")})
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "notify-svc-order", svc.gotGroup, "可选 consumer_group 筛选原样透传")

		w = do(t, r, "GET", "/api/v1/admin/ops/other-svc/dead-letters", doReq{Token: tokenFor(t, uid, "senior_admin")})
		require.Equal(t, http.StatusBadRequest, w.Code, "service 非 notify-svc → 400")
	})

	t.Run("row11_replay", func(t *testing.T) {
		svc := &fakeSvc{}
		r, _ := newTestRouter(t, svc)
		tok := tokenFor(t, uid, "senior_admin")
		w := do(t, r, "POST", "/api/v1/admin/ops/notify-svc/dead-letters/dl-1/replay", doReq{Token: tok})
		require.Equal(t, http.StatusOK, w.Code)
		m := decode(t, w)
		require.Equal(t, true, m["replayed"])
		require.Equal(t, "dl-1", m["id"])
		require.Equal(t, "consume", m["source"])
		require.Equal(t, false, m["degraded"])
		require.Equal(t, uid, svc.gotActor, "审计发起人取操作者")

		svc.replayFn = func(context.Context, string, string) (service.ReplayResult, error) {
			return service.ReplayResult{}, apperr.ErrInternal
		}
		w = do(t, r, "POST", "/api/v1/admin/ops/notify-svc/dead-letters/dl-1/replay", doReq{Token: tok})
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.NotContains(t, w.Body.String(), `"replayed":true`)

		w = do(t, r, "POST", "/api/v1/admin/ops/other-svc/dead-letters/dl-1/replay", doReq{Token: tok})
		require.Equal(t, http.StatusBadRequest, w.Code)
	})

}

func testRouterInfrastructure(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	const convID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	const oid = "674a1b2c3d4e5f60718293a4"

	t.Run("no_idempotency_key_required", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		tok := tokenFor(t, uid, "customer")
		for _, path := range []string{
			"/api/v1/notifications/" + oid + "/read",
			"/api/v1/notifications/read-all",
			"/api/v1/conversations/" + convID + "/read",
		} {
			body := ""
			if strings.HasSuffix(path, "/read") && strings.Contains(path, "conversations") {
				body = `{"last_read_seq":1}`
			}
			w := do(t, r, "POST", path, doReq{Token: tok, Body: body})
			require.Equal(t, http.StatusNoContent, w.Code, "四个 POST 均不读 Idempotency-Key: %s", path)
		}
	})

	t.Run("health_ready_metrics_same_port", func(t *testing.T) {
		r, _ := newTestRouter(t, &fakeSvc{})
		w := do(t, r, "GET", "/health", doReq{})
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, `{"status":"ok"}`, w.Body.String())
		w = do(t, r, "GET", "/ready", doReq{})
		require.Equal(t, http.StatusOK, w.Code)
		w = do(t, r, "GET", "/metrics", doReq{})
		require.Equal(t, http.StatusOK, w.Code)
	})
}

// TestRouter_CursorItemsEnvelope — 四个游标端点数组键统一 items。
func TestRouter_CursorItemsEnvelope(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	const convID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	svc := &fakeSvc{
		listInboxFn: func(context.Context, string, service.InboxQuery) (service.InboxPage, error) {
			return service.InboxPage{Items: []service.InboxRow{{ID: "x"}}}, nil
		},
		listConvsFn: func(context.Context, string, string, string, int) (service.ConversationPage, error) {
			return service.ConversationPage{Items: []service.ConversationRow{{ConversationID: convID}}}, nil
		},
		historyFn: func(context.Context, string, string, string, int) (service.MessagePage, error) {
			return service.MessagePage{Items: []service.OutboundMessage{{Seq: 1}}}, nil
		},
		listDLFn: func(context.Context, string, string, int) (service.DeadLetterPage, error) {
			// 无链路的死信行：trace_context 下发 null（JSON 值），payload 仍为对象。
			return service.DeadLetterPage{Items: []service.DeadLetterRow{{
				ID: "dl", Payload: json.RawMessage(`{"event_id":"ev"}`), TraceContext: nil,
			}}}, nil
		},
	}
	r, _ := newTestRouter(t, svc)
	cases := []struct{ path, role string }{
		{"/api/v1/notifications", "customer"},
		{"/api/v1/conversations", "sales"},
		{"/api/v1/conversations/" + convID + "/messages", "sales"},
		{"/api/v1/admin/ops/notify-svc/dead-letters", "senior_admin"},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			w := do(t, r, "GET", c.path, doReq{Token: tokenFor(t, uid, c.role)})
			require.Equal(t, http.StatusOK, w.Code)
			m := decode(t, w)
			require.Contains(t, m, "items")
			require.NotContains(t, m, "messages", "数组键统一 items，messages[] 仅属 WS 帧")
			require.NotContains(t, m, "next_cursor", "空页无 next_cursor 键")
			if strings.HasSuffix(c.path, "/dead-letters") {
				row := m["items"].([]any)[0].(map[string]any)
				require.Equal(t, map[string]any{"event_id": "ev"}, row["payload"])
				require.Nil(t, row["trace_context"], "无链路 → null")
			}
		})
	}
}

// TestReplayDeadLetter_TimeBudget — 同步重放套固定时间预算：预算耗尽按 OR20 ④ 的失败语义回 500，
// 不让 handler 撞 http.Server 的 WriteTimeout（届时响应写失败而 handler 仍在跑），也不随客户端断开半途而废。
func TestReplayDeadLetter_TimeBudget(t *testing.T) {
	orig := replayTimeBudget
	replayTimeBudget = 20 * time.Millisecond
	t.Cleanup(func() { replayTimeBudget = orig })

	const uid = "11111111-1111-4111-8111-111111111111"
	var hasDeadline atomic.Bool
	svc := &fakeSvc{replayFn: func(ctx context.Context, actor, id string) (service.ReplayResult, error) {
		_, ok := ctx.Deadline()
		hasDeadline.Store(ok)
		<-ctx.Done() // 模拟重放跑满预算（如多收件人的邮件事件遇到慢 SMTP）
		return service.ReplayResult{}, ctx.Err()
	}}
	r, _ := newTestRouter(t, svc)
	start := time.Now()
	w := do(t, r, "POST", "/api/v1/admin/ops/notify-svc/dead-letters/dl-1/replay", doReq{Token: tokenFor(t, uid, "senior_admin")})
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, float64(apperr.ErrInternal.Code), decode(t, w)["code"])
	require.NotContains(t, w.Body.String(), `"replayed":true`)
	require.True(t, hasDeadline.Load(), "重放的 ctx 须带截止时间")
	require.Less(t, time.Since(start), 5*time.Second, "预算耗尽即返回")
}

// TestReplayTimeBudgetBelowWriteTimeout — 预算缺省值须给写响应留余量：
// cmd/main.go 的 http.Server WriteTimeout 为 30s，预算到点后还要写 500 响应与审计。
func TestReplayTimeBudgetBelowWriteTimeout(t *testing.T) {
	const writeTimeout = 30 * time.Second
	require.Greater(t, replayTimeBudget, 5*time.Second, "预算须容得下常规的多收件人重放")
	require.Less(t, replayTimeBudget, writeTimeout, "预算须低于 WriteTimeout")
}
