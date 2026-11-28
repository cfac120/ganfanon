//go:build integration

// 测试装配：按 cmd/main.go 的编号步骤复制（ST10：**不新增 internal/app 包**），
// 仅替换容器地址与假 user-svc / 假 Mailer。真实 store / Redis / Hub / service /
// consumer / router 全链参与，故本层断言的是端到端行为而非替身。

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

const testJWTSecret = "0123456789abcdef0123456789abcdef"

// recordingMailer 是记录型假 Mailer：前 failN 次调用失败（模拟 SMTP 故障 → 死信 → 重放）。
type recordingMailer struct {
	mu    sync.Mutex
	mails []client.Mail
	calls int
	failN int
}

func (m *recordingMailer) Send(_ context.Context, mail client.Mail) error {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.mails = append(m.mails, mail)
	failN := m.failN
	m.mu.Unlock()
	if n <= failN {
		return errors.New("smtp: 550 mailbox unavailable")
	}
	return nil
}

func (m *recordingMailer) snapshot() ([]client.Mail, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]client.Mail(nil), m.mails...), m.calls
}

func (m *recordingMailer) setFailN(n int) {
	m.mu.Lock()
	m.failN = n
	m.mu.Unlock()
}

// testApp 是一次集成装配。
type testApp struct {
	t      *testing.T
	client *mongo.Client
	dbName string
	store  store.Store
	rdb    *redis.Client
	redis  *store.RedisStore
	hub    *service.Hub
	svc    service.Service
	mailer *recordingMailer
	users  *fakeUserSvc
	reg    *prometheus.Registry
	metric *service.Metrics
	cm     *outbox.ConsumerMetrics
	proc   *consumer.Processor
	router http.Handler
	server *httptest.Server
	shut   *atomic.Bool
	ctx    context.Context
	cancel context.CancelFunc
}

type appOption func(*appConfig)

type appConfig struct {
	maxConns int
	now      func() time.Time
}

func withMaxConns(n int) appOption          { return func(c *appConfig) { c.maxConns = n } }
func withNow(fn func() time.Time) appOption { return func(c *appConfig) { c.now = fn } }

// newApp 按 cmd 编号步骤装配（容器 + 假 user-svc + 假 Mailer）。
func newApp(t *testing.T, opts ...appOption) *testApp {
	t.Helper()
	cfg := appConfig{maxConns: 1000, now: time.Now}
	for _, o := range opts {
		o(&cfg)
	}
	// 步骤 1：logger（observer 便于断言日志不含 URL / token）
	testutil.ObserverLogger(t)

	// 步骤 4：Mongo + Redis
	mc, dbName := MongoDB(t)
	st := store.NewMongoStore(mc, dbName)
	require.NoError(t, st.VerifyIndexes(context.Background()), "启动索引自检")
	rdb := Redis(t)
	rs := store.NewRedis(rdb)

	// 步骤 5：clients
	users := &fakeUserSvc{}
	dir := dialFakeUserSvc(t, users)
	mailer := &recordingMailer{}
	reg := prometheus.NewRegistry()
	metrics := service.NewMetrics(reg)
	cm := outbox.NewConsumerMetrics(reg)
	auth, err := middleware.NewTokenAuthenticator(testJWTSecret, rs)
	require.NoError(t, err)

	// 步骤 6：Hub + service + processor
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hub := service.NewHub(rs, cfg.maxConns, uuid.NewString())
	go hub.Run(ctx)
	svc := service.New(service.Deps{
		Store: st, Dir: dir, Mailer: mailer, Pusher: hub,
		Metrics: metrics, Now: cfg.now, RoleCache: rs,
	})
	specs := consumer.GroupSpecs(consumer.Topics{
		Order: "it-order", Sourcing: "it-sourcing", User: "it-user", Coupon: "it-coupon",
	})
	// 退避时长本身由组件⑤单测断言；集成层注入空睡眠以免 5 次重试白等 15s。
	proc := consumer.NewProcessor(st, svc, cm,
		consumer.WithGroupEvents(consumer.GroupEvents(specs)), consumer.WithNow(cfg.now),
		consumer.WithSleep(func(context.Context, time.Duration) bool { return true }))

	// 步骤 7：router + httptest
	var shut atomic.Bool
	r := handler.NewRouter(handler.Deps{
		Svc: svc, Hub: hub, Authenticator: auth,
		JWTSecret: testJWTSecret, Revocation: rs, ServiceName: "notify-svc",
		TracerProvider: noop.NewTracerProvider(), MongoChecker: mongoChecker{ping: func(c context.Context) error {
			return mc.Ping(c, readpref.Primary())
		}},
		ShuttingDown: &shut,
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	return &testApp{
		t: t, client: mc, dbName: dbName, store: st, rdb: rdb, redis: rs,
		hub: hub, svc: svc, mailer: mailer, users: users, reg: reg, metric: metrics,
		cm: cm, proc: proc, router: r, server: srv, shut: &shut, ctx: ctx, cancel: cancel,
	}
}

// token 签发测试 access token。
func (a *testApp) token(userID, role string) string {
	a.t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, testJWTSecret)
	require.NoError(a.t, err)
	return tok
}

// wsURL 把 httptest 的 http URL 换成 ws URL。
func (a *testApp) wsURL(token string) string {
	return "ws" + strings.TrimPrefix(a.server.URL, "http") + "/ws/chat?token=" + token
}

// dialWS 建一条真实 WS 连接（gorilla 客户端）。
func (a *testApp) dialWS(userID, role string) *websocket.Conn {
	a.t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(a.wsURL(a.token(userID, role)), nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.NoError(a.t, err, "WS 握手")
	a.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// dialWSStatus 只取握手 HTTP 状态码（401 / 403 / 429 / 503 分支）。
func (a *testApp) dialWSStatus(userID, role string) int {
	a.t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(a.wsURL(a.token(userID, role)), nil)
	if conn != nil {
		_ = conn.Close()
	}
	if resp == nil {
		require.NoError(a.t, err)
		return 101
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

// readFrameE 是 readFrame 的无断言版本：供测试 goroutine 使用（require 的 FailNow 只能在测试 goroutine 调用）。
func readFrameE(c *websocket.Conn, timeout time.Duration) (service.OutboundFrame, error) {
	if err := c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return service.OutboundFrame{}, err
	}
	_, raw, err := c.ReadMessage()
	if err != nil {
		return service.OutboundFrame{}, err
	}
	var f service.OutboundFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		return service.OutboundFrame{}, err
	}
	return f, nil
}

// readFrame 读一帧下行 envelope（有界等待）。
func readFrame(t *testing.T, c *websocket.Conn, timeout time.Duration) service.OutboundFrame {
	t.Helper()
	f, err := readFrameE(c, timeout)
	require.NoError(t, err, "读下行帧")
	return f
}

// sendFrameE 是 sendFrame 的无断言版本。
func sendFrameE(c *websocket.Conn, frameType string, payload any) error {
	raw, err := json.Marshal(service.OutboundFrame{FrameType: frameType, Payload: payload})
	if err != nil {
		return err
	}
	if err := c.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return c.WriteMessage(websocket.TextMessage, raw)
}

// sendFrame 写一帧上行 envelope。
func sendFrame(t *testing.T, c *websocket.Conn, frameType string, payload any) {
	t.Helper()
	require.NoError(t, sendFrameE(c, frameType, payload))
}

// waitUntil 有界轮询（真实容器 I/O，不进 synctest bubble）。
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", msg)
}

// seedUser 注册一个假目录用户与其联系信息。
func (a *testApp) seedUser(userID, role, salesID, email string) {
	a.t.Helper()
	a.users.setUser(&userv1.User{UserId: userID, Role: role, SalesId: salesID})
	a.users.setContact(&userv1.UserContact{UserId: userID, Email: email, Name: "n-" + userID, Language: "en"})
}

// countDocs 统计集合行数（断言辅助）。
func (a *testApp) countDocs(coll string, filter any) int64 {
	a.t.Helper()
	n, err := a.client.Database(a.dbName).Collection(coll).CountDocuments(context.Background(), filter)
	require.NoError(a.t, err)
	return n
}

// mongoChecker 是 readiness 的唯一 checker（与 cmd/main.go 同款私有类型）：
// Name()=="mongodb"，Check 经注入的 ping 函数，故可测成功 / 失败两分支。
type mongoChecker struct{ ping func(context.Context) error }

func (mongoChecker) Name() string                      { return "mongodb" }
func (m mongoChecker) Check(ctx context.Context) error { return m.ping(ctx) }
