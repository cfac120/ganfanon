package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	pkgtestutil "github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// revocationStub 是可注入的吊销读源。
type revocationStub struct {
	at  time.Time
	err error
}

func (r revocationStub) RevokedAt(context.Context, string) (time.Time, error) { return r.at, r.err }

func testHandlers(t *testing.T, svc service.Service, rev middleware.RevocationChecker, max int) *Handlers {
	t.Helper()
	// M4 在降级 / fail-closed 路径经 LFromContext 落 WARN，pkg/logger 未初始化即 panic（L13）。
	pkgtestutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	auth, err := middleware.NewTokenAuthenticator(testSecret, rev)
	require.NoError(t, err)
	return newHandlers(Deps{
		Svc: svc, Hub: service.NewHub(nil, max, "test"), Authenticator: auth,
		JWTSecret: testSecret, Revocation: rev, ServiceName: "notify-svc",
	})
}

// newWSTestServer 按生产同款挂载 wsTokenScrub + 握手路由，并起真实 WS 服务。
func newWSTestServer(t *testing.T, h *Handlers) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(wsTokenScrub())
	r.GET(wsHandshakePath, h.wsHandshake)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

// dialWS 以 userID / role 的 token 建连。
func dialWS(t *testing.T, srv *httptest.Server, userID, role string) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(srv.URL, "http")+wsHandshakePath+"?token="+tokenFor(t, userID, role), nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// sendWS 发一帧上行 envelope。
func sendWS(t *testing.T, conn *websocket.Conn, frameType string, payload any) {
	t.Helper()
	raw, err := json.Marshal(service.OutboundFrame{FrameType: frameType, Payload: payload})
	require.NoError(t, err)
	require.NoError(t, conn.SetWriteDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, raw))
}

// readWS 读一帧下行 envelope。
func readWS(t *testing.T, conn *websocket.Conn) service.OutboundFrame {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, raw, err := conn.ReadMessage()
	require.NoError(t, err)
	var f service.OutboundFrame
	require.NoError(t, json.Unmarshal(raw, &f))
	return f
}

// errorCode 取 error 帧 payload 的 code。
func errorCode(t *testing.T, f service.OutboundFrame) float64 {
	t.Helper()
	m, ok := f.Payload.(map[string]any)
	require.True(t, ok)
	code, ok := m["code"].(float64)
	require.True(t, ok)
	return code
}

// TestAuthorizeHandshake — N1 / N2 / N5 / N10：握手认证必须走 M4 token 级入口，
// 失败一律 401 envelope；customer 无销售 403（E10 ⑲）；目录不可用 503。
func TestAuthorizeHandshake(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"

	t.Run("missing_token", func(t *testing.T) {
		h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 100)
		_, ae := h.authorizeHandshake(context.Background(), "")
		require.NotNil(t, ae)
		require.Equal(t, 40100, ae.Code)
		require.Equal(t, "authorization token required", ae.Message)
	})

	t.Run("invalid_signature", func(t *testing.T) {
		h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 100)
		_, ae := h.authorizeHandshake(context.Background(), "not-a-jwt")
		require.NotNil(t, ae)
		require.Equal(t, 40100, ae.Code)
		require.Equal(t, "invalid or expired token", ae.Message, "E10 ⑦")
	})

	t.Run("malformed_revocation_time_fails_closed", func(t *testing.T) {
		// GC37 / M4：解析失败 → 401，不进降级、不增不可用指标。
		before := promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal)
		pe := &time.ParseError{Layout: time.RFC3339Nano, Value: "garbage"}
		h := testHandlers(t, &fakeSvc{}, revocationStub{err: fmt.Errorf("read: %w", pe)}, 100)
		_, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "sales"))
		require.NotNil(t, ae)
		require.Equal(t, 40100, ae.Code)
		require.Equal(t, "token has been revoked", ae.Message)
		require.Equal(t, before, promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal),
			"解析失败不得计入不可用指标")
	})

	t.Run("store_unavailable_degrades", func(t *testing.T) {
		before := promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal)
		h := testHandlers(t, &fakeSvc{}, revocationStub{err: errors.New("redis down")}, 100)
		id, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "sales"))
		require.Nil(t, ae, "仅 Redis 不可用按 M4 降级放行")
		require.Equal(t, uid, id.UserID)
		require.Equal(t, before+1, promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal))
	})

	t.Run("customer_without_sales_403", func(t *testing.T) {
		svc := &fakeSvc{authorizeConnFn: func(context.Context, *jwtx.CustomClaims) (service.ConnIdentity, error) {
			return service.ConnIdentity{}, fmt.Errorf("%w: %w", service.ErrSalesUnassigned, apperr.ErrForbidden)
		}}
		h := testHandlers(t, svc, zeroRevocation{}, 100)
		_, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "customer"))
		require.NotNil(t, ae)
		require.Equal(t, 40300, ae.Code)
		require.Equal(t, "no sales assigned yet, please wait for assignment", ae.Message, "E10 ⑲")
	})

	t.Run("directory_permission_denied_keeps_generic_message", func(t *testing.T) {
		svc := &fakeSvc{authorizeConnFn: func(context.Context, *jwtx.CustomClaims) (service.ConnIdentity, error) {
			return service.ConnIdentity{}, apperr.ErrForbidden.WithMessage("caller not allowed")
		}}
		h := testHandlers(t, svc, zeroRevocation{}, 100)
		_, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "customer"))
		require.NotNil(t, ae)
		require.Equal(t, 40300, ae.Code)
		require.Equal(t, "caller not allowed", ae.Message, "不得误写成未分配销售")
	})

	t.Run("directory_unavailable_503", func(t *testing.T) {
		svc := &fakeSvc{authorizeConnFn: func(context.Context, *jwtx.CustomClaims) (service.ConnIdentity, error) {
			return service.ConnIdentity{}, apperr.ErrServiceUnavailable
		}}
		h := testHandlers(t, svc, zeroRevocation{}, 100)
		_, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "customer"))
		require.NotNil(t, ae)
		require.Equal(t, 50300, ae.Code)
	})

	t.Run("not_found_maps_401", func(t *testing.T) {
		svc := &fakeSvc{authorizeConnFn: func(context.Context, *jwtx.CustomClaims) (service.ConnIdentity, error) {
			return service.ConnIdentity{}, apperr.ErrUnauthorized.WithMessage("invalid or expired token")
		}}
		h := testHandlers(t, svc, zeroRevocation{}, 100)
		_, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "customer"))
		require.NotNil(t, ae)
		require.Equal(t, 40100, ae.Code)
	})

	t.Run("success_records_exp", func(t *testing.T) {
		h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 100)
		id, ae := h.authorizeHandshake(context.Background(), tokenFor(t, uid, "sales"))
		require.Nil(t, ae)
		require.False(t, id.Exp.IsZero(), "须记录 token exp 供到期 4401")
		require.True(t, id.Exp.After(time.Now()))
	})
}

// TestWSHandshake_AdmitLimits — N10：升级前判定，实例上限 → 503 envelope（不升级）。
func TestWSHandshake_AdmitLimits(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 0) // max=0 → 任何连接都超实例上限
	r := gin.New()
	r.Use(wsTokenScrub())
	r.GET(wsHandshakePath, h.wsHandshake)

	req := httptest.NewRequest(http.MethodGet, wsHandshakePath+"?token="+tokenFor(t, uid, "sales"), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	m := decode(t, w)
	require.Equal(t, float64(50300), m["code"])
	require.Contains(t, m, "trace_id")
}

// TestWSHandshake_AuthFailureEnvelope — 认证失败经 apperr.NewErrorResponse 写 JSON，
// 且响应与日志均不含 token / 原始查询串（N2 ①）。
func TestWSHandshake_AuthFailureEnvelope(t *testing.T) {
	h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 100)
	r := gin.New()
	r.Use(wsTokenScrub())
	r.GET(wsHandshakePath, h.wsHandshake)

	req := httptest.NewRequest(http.MethodGet, wsHandshakePath+"?token=definitely-invalid", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, float64(40100), decode(t, w)["code"])
	require.NotContains(t, w.Body.String(), "definitely-invalid")
}

// TestWSHandshake_FailsClosedWithoutScrub — 握手只认 wsTokenScrub 放入上下文的 token：中间件漏挂时，
// 即便查询串里有合法 token 也一律 401（fail-closed）。不回退到 c.Query——那等于让 token 重新
// 留在请求对象上、重新可被下游日志带出。
func TestWSHandshake_FailsClosedWithoutScrub(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 100)
	r := gin.New() // 故意不挂 wsTokenScrub
	r.GET(wsHandshakePath, h.wsHandshake)

	req := httptest.NewRequest(http.MethodGet, wsHandshakePath+"?token="+tokenFor(t, uid, "sales"), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, float64(40100), decode(t, w)["code"])
}

// TestWSTokenScrub — token 从请求对象上抹掉、其余查询参数保留；RequestURI 同步改写；
// 查询串解析不了时整串丢弃（宁可少记，不漏凭据）。
func TestWSTokenScrub(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const token = "eyJFAKE.TOKEN.SIGNATURE-NOT-A-REAL-SECRET"

	t.Run("strips_token_keeps_others", func(t *testing.T) {
		r := gin.New()
		r.Use(wsTokenScrub())
		var gotToken string
		var req *http.Request
		r.GET(wsHandshakePath, func(c *gin.Context) {
			gotToken, req = wsToken(c), c.Request
			c.Status(http.StatusNoContent)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, wsHandshakePath+"?token="+token+"&tab=1", nil))
		require.Equal(t, token, gotToken, "握手仍取得到 token")
		require.Equal(t, "tab=1", req.URL.RawQuery)
		require.NotContains(t, req.RequestURI, token)
		require.Equal(t, wsHandshakePath+"?tab=1", req.RequestURI)
	})

	t.Run("unparseable_query_dropped_entirely", func(t *testing.T) {
		require.Equal(t, "", stripTokenParam("token="+token+"&bad=%zz"))
	})

	t.Run("other_paths_untouched", func(t *testing.T) {
		r := gin.New()
		r.Use(wsTokenScrub())
		var raw string
		r.GET("/api/v1/x", func(c *gin.Context) { raw = c.Request.URL.RawQuery; c.Status(http.StatusOK) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/x?token=abc", nil))
		require.Equal(t, "token=abc", raw, "非握手路径不改写")
	})
}

// TestWSHandshake_PanicDumpHasNoToken — N2 ①「记录升级请求时剥离 token 查询参数」：gin.Recovery 在 debug
// 模式（本地 compose 注入 GIN_MODE=debug）与 broken-pipe 分支会 dump 整个请求行，且只遮蔽 Authorization 头。
// wsTokenScrub 排在 Recovery 之前，panic dump 里不得出现 token；对照组证明不挂它时 token 会被 dump 出来。
func TestWSHandshake_PanicDumpHasNoToken(t *testing.T) {
	const token = "eyJFAKE.TOKEN.SIGNATURE-NOT-A-REAL-SECRET"
	newPanicRouter := func(withScrub bool) (*gin.Engine, *bytes.Buffer) {
		var buf bytes.Buffer
		origWriter, origMode := gin.DefaultErrorWriter, gin.Mode()
		gin.DefaultErrorWriter = &buf
		gin.SetMode(gin.DebugMode) // debug 模式下 gin.Recovery 才 dump 请求（release 模式只记 panic 与栈）
		t.Cleanup(func() {
			gin.DefaultErrorWriter = origWriter
			gin.SetMode(origMode)
		})
		r := gin.New()
		if withScrub {
			r.Use(wsTokenScrub())
		}
		r.Use(gin.Recovery()) // 构造时读取 DefaultErrorWriter
		r.GET(wsHandshakePath, func(c *gin.Context) {
			if withScrub {
				require.Equal(t, token, wsToken(c))
			}
			panic("boom")
		})
		return r, &buf
	}
	request := func(t *testing.T, r *gin.Engine) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, wsHandshakePath+"?token="+token, nil))
		require.Equal(t, http.StatusInternalServerError, w.Code)
	}

	t.Run("control_without_scrub_token_is_dumped", func(t *testing.T) {
		r, buf := newPanicRouter(false)
		request(t, r)
		require.Contains(t, buf.String(), "boom")
		require.Contains(t, buf.String(), token, "对照组：不剥离时 gin 的 panic dump 会带出 token")
	})

	t.Run("with_scrub_no_token_in_dump", func(t *testing.T) {
		r, buf := newPanicRouter(true)
		request(t, r)
		require.Contains(t, buf.String(), "boom", "panic 照常被记录")
		require.Contains(t, buf.String(), wsHandshakePath, "请求行仍在，便于定位")
		require.NotContains(t, buf.String(), token, "token 不得出现在 panic dump 里")
	})
}

// TestDispatch_CatchupFailureClosesWithErrorFrame — 补投请求无法处理：回 error 帧（N44，不静默丢弃），
// 补投期间缓存的实时帧不得冲刷；随后以 1013 关闭连接——闸门没有「完成」的保证，保持它会令此后所有会话的
// 实时帧只进缓存不下发、且缓存只增不减。客户端先收到 error 帧、后收到关闭帧。
func TestDispatch_CatchupFailureClosesWithErrorFrame(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	var h *Handlers
	var buffered atomic.Bool
	svc := &fakeSvc{catchupFn: func(context.Context, service.ConnIdentity, string, uint64, int) ([]service.OutboundMessage, bool, error) {
		// 闸门已抬起：此刻到达的实时 chat_message 只会进补投缓存。
		_ = h.hub.Push([]string{uid}, service.OutboundFrame{
			FrameType: service.FrameChatMessage,
			Payload:   service.OutboundMessage{ConversationID: "conv-1", Seq: 9, Kind: "text", Payload: "pending"},
		})
		buffered.Store(true)
		return nil, false, errors.New("catchup failed")
	}}
	h = testHandlers(t, svc, zeroRevocation{}, 100)
	conn := dialWS(t, newWSTestServer(t, h), uid, "sales")

	sendWS(t, conn, service.FrameCatchupRequest, service.CatchupRequest{ConversationID: "conv-1", LastSeq: 1})

	got := readWS(t, conn)
	require.Equal(t, service.FrameError, got.FrameType, "失败只能回 error，不得伪造空补投末批")
	require.Equal(t, float64(apperr.ErrInternal.Code), errorCode(t, got))
	require.True(t, buffered.Load())

	// 下一帧即关闭：其间不得出现被冲刷的 chat_message。
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err := conn.ReadMessage()
	require.Error(t, err)
	require.True(t, websocket.IsCloseError(err, closeTryAgainLater), "补投失败后以 1013 关闭，实得 %v", err)
}

// TestDispatch_SendMessageRateLimited — 上行限流按 user_id 计（进程内令牌桶，注入假时钟）：
// 突发 sendBurst 帧放行，其后超限帧回 error 帧（code=42900）且不入站处理；连接不断开；
// 令牌随时间恢复后继续放行。
func TestDispatch_SendMessageRateLimited(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	var handled atomic.Int64
	svc := &fakeSvc{handleSendFn: func(_ context.Context, _ service.ConnIdentity, in service.InboundMessage) (service.SendAck, error) {
		handled.Add(1)
		return service.SendAck{ClientMsgID: in.ClientMsgID, ConversationID: "conv-1", Seq: 1}, nil
	}}
	h := testHandlers(t, svc, zeroRevocation{}, 100)
	var clock atomic.Int64
	clock.Store(time.UnixMilli(1764115200000).UnixNano())
	h.sendLimit = newSendLimiter(func() time.Time { return time.Unix(0, clock.Load()) })
	conn := dialWS(t, newWSTestServer(t, h), uid, "sales")

	const over = 3
	for i := range sendBurst + over {
		sendWS(t, conn, service.FrameSendMessage, map[string]any{"client_msg_id": fmt.Sprintf("c-%d", i), "kind": "text", "payload": "hi"})
	}
	for i := range sendBurst {
		require.Equal(t, service.FrameSendAck, readWS(t, conn).FrameType, "突发内的第 %d 帧放行", i)
	}
	for i := range over {
		got := readWS(t, conn)
		require.Equal(t, service.FrameError, got.FrameType, "超限的第 %d 帧回 error", i)
		require.Equal(t, float64(apperr.ErrRateLimitExceeded.Code), errorCode(t, got))
	}
	require.Equal(t, int64(sendBurst), handled.Load(), "被限的帧不入站处理")

	// 时钟前进 1s：恢复 sendMessagesPerSecond 个令牌，连接仍在、继续放行。
	clock.Add(int64(time.Second))
	sendWS(t, conn, service.FrameSendMessage, map[string]any{"client_msg_id": "after", "kind": "text", "payload": "hi"})
	require.Equal(t, service.FrameSendAck, readWS(t, conn).FrameType, "限流不断连；令牌恢复后继续放行")
	require.Equal(t, int64(sendBurst+1), handled.Load())
}

// TestSendLimiter — 令牌桶语义：突发 sendBurst、按 user_id 独立、每秒恢复 sendMessagesPerSecond；
// 长期不发帧的用户条目被惰性清理。
func TestSendLimiter(t *testing.T) {
	now := time.UnixMilli(1764115200000)
	lim := newSendLimiter(func() time.Time { return now })

	for range sendBurst {
		require.True(t, lim.allow("u1"))
	}
	require.False(t, lim.allow("u1"), "突发用尽后超限")
	require.True(t, lim.allow("u2"), "按 user_id 独立计数")

	now = now.Add(time.Second)
	allowed := 0
	for lim.allow("u1") && allowed < 100 {
		allowed++
	}
	require.Equal(t, sendMessagesPerSecond, allowed, "每秒恢复 sendMessagesPerSecond 个令牌")

	// 惰性清理：距上次清理超过间隔、且用户超过 idle 时长没发帧 → 条目回收。
	now = now.Add(sendLimitIdleTTL + sendLimitSweepInterval)
	require.True(t, lim.allow("u3"))
	_, ok := lim.entries.Load("u1")
	require.False(t, ok, "长期不发帧的用户被回收")
	_, ok = lim.entries.Load("u3")
	require.True(t, ok, "刚发帧的用户保留")

	// 回收后再发帧：重新拿到完整突发（新令牌桶）。
	for range sendBurst {
		require.True(t, lim.allow("u2"))
	}
	require.False(t, lim.allow("u2"))
}

// capacityHijackWriter 在升级期间占满 Hub，稳定制造 Admit 之后、Register 之前的容量竞态。
type capacityHijackWriter struct {
	gin.ResponseWriter
	hub *service.Hub
}

func (w *capacityHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	dummy := service.NewConn(nil, service.ConnIdentity{UserID: "capacity-holder"}, w.hub)
	if err := w.hub.Register(dummy); err != nil {
		return nil, nil, err
	}
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

func TestWSHandshake_RegisterCapacityRaceCloses1013(t *testing.T) {
	const uid = "11111111-1111-4111-8111-111111111111"
	h := testHandlers(t, &fakeSvc{}, zeroRevocation{}, 1)
	r := gin.New()
	r.Use(wsTokenScrub())
	r.GET(wsHandshakePath, func(c *gin.Context) {
		c.Writer = &capacityHijackWriter{ResponseWriter: c.Writer, hub: h.hub}
		h.wsHandshake(c)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	conn := dialWS(t, srv, uid, "sales")
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, _, err := conn.ReadMessage()
	require.Error(t, err)
	require.True(t, websocket.IsCloseError(err, closeTryAgainLater), "Register 容量竞态须收到 1013，实得 %v", err)
}
