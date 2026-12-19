package smoke

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// dashboardCardKeys 是管理后台 Dashboard 的五张卡片键（GW6：order/user/product/payment/sourcing，
// 键名与 gateway CardSet 的 JSON tag 逐字一致）。
var dashboardCardKeys = []string{"order", "user", "product", "payment", "sourcing"}

// TestSmoke_BootstrapAdminLoginAndMe 真实登录 + users/me + 登录态公开产品读（阶段 6 第 4 条）。
// 身份来源是可重入引导管理员（§5.1.3）：干净环境首登改密后在 t.Cleanup 还原为配置口令，
// 非干净环境直接用配置口令。成功登录不消耗负向登录预算（U5）；smoke 不需要只读 DSN。
func TestSmoke_BootstrapAdminLoginAndMe(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()

	admin, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员入口身份（须配置 E2E_BOOTSTRAP_ADMIN_EMAIL/PASSWORD 并先 seedadmin）: %v", err)
	}
	me, err := admin.Me(ctx)
	if err != nil {
		t.Fatalf("users/me: %v", err)
	}
	if me.UserID == "" || me.UserID != admin.UserID {
		t.Errorf("users/me user_id 与登录 token sub 不一致")
	}
	if me.Role != "senior_admin" || me.Status != "active" {
		t.Errorf("入口身份 role/status = %q/%q, want senior_admin/active", me.Role, me.Status)
	}
	if me.MustChangePassword {
		t.Error("入口身份 must_change_password 仍为 true（首登改密未生效，后续端点会撞 E10⑨ 409）")
	}
	if !strings.EqualFold(me.Email, kit.Cfg.BootstrapAdminEmail) {
		t.Error("users/me email 与配置的引导管理员邮箱不符（不回显邮箱，GC46）")
	}
	testkit.ExpectISO8601UTC(t, me.CreatedAt)

	// 登录态公开产品读：同一 GC23 信封（计价按 JWT region_id，独立计价比对属 journey 7.2）。
	resp, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products"})
	if err != nil {
		t.Fatalf("登录态 GET /api/v1/products 失败: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	expectProductListShape(t, resp)
}

// TestSmoke_DashboardFiveCards 真实 Dashboard 聚合（GW6：errgroup 并行调 5 个 Get*Stats，
// 一律透传终端用户 JWT）。只确认五卡片键齐备且各卡为成功对象，**不断言卡片数值**（纪律 3）；
// 部分失败/降级语义留故障套件（阶段 10）。
func TestSmoke_DashboardFiveCards(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()

	admin, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员入口身份: %v", err)
	}
	resp, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/dashboard"})
	if err != nil {
		t.Fatalf("GET /api/v1/dashboard 失败: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)

	var body map[string]any
	testkit.DecodeJSON(t, resp, &body)
	// 健康环境下五卡齐备且无 *_error 降级槽（失败卡为 null + 同键 _error，GW8）。
	testkit.ExpectExactKeys(t, body, dashboardCardKeys...)
	for _, key := range dashboardCardKeys {
		card, ok := body[key].(map[string]any)
		if !ok {
			t.Errorf("Dashboard 卡片 %q 非成功对象（null 表示该卡降级）: %T", key, body[key])
			continue
		}
		if len(card) == 0 {
			t.Errorf("Dashboard 卡片 %q 为空对象", key)
		}
	}
}

// TestSmoke_WSHandshakeAndClose WS 合法握手与关闭（N1）：`ws://127.0.0.1:8089/ws/chat?token=<JWT>`
// 直连 notify-svc、**不经 gateway**。token 由 Actor 内部拼接，不入日志与证据（GC46）。
// 关闭码语义（4401 到期 / 1001 无入站帧 / 1009 超限）归 journey 7.6，本套件只证握手与关闭。
func TestSmoke_WSHandshakeAndClose(t *testing.T) {
	kit := testkit.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员入口身份: %v", err)
	}
	ws, err := admin.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("WS 合法握手失败（直连 notify，base=%s）: %v", kit.Cfg.WSURL, err)
	}
	closed := true
	if err := ws.Close(); err != nil {
		closed = false
		t.Errorf("关闭 WS 连接: %v", err)
	}
	// WS 不经 HTTP client，故握手结果另落状态证据（只记业务 ID 与布尔，不落 token / URL query）；
	// 关闭失败时如实记 closed=false。
	if err := kit.SaveState(testkit.StateCurrent, "ws_handshake", admin.UserID, map[string]any{
		"handshake_ok": true, "direct_notify": true, "closed": closed,
	}); err != nil {
		t.Errorf("写 WS 握手证据: %v", err)
	}
}
