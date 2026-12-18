// Package journey 承载核心业务链路用例（阶段 7）。本文件是阶段 5 的身份 fixture 验收：
// TestFixtureIdentityLifecycle 独立创建 §5.2 全部角色（不依赖任何已有业务数据），并核验
// 引导顺序、helper 验收闸门、只读观察账号权限与供应商副本同步。全部经真实外部入口（Gateway/WS），
// 只读断言经只读观察账号；不 import services/*/internal、不写业务表。
package journey

import (
	"context"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

func strPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func strPtrVal(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// TestFixtureIdentityLifecycle 阶段 5 完成判据的主用例：
//   - 真实客户注册 + WS 收发 helper 验收在完整 fixture 批量生成前通过（BuildIdentityFixture 内置闸门）；
//   - 独立创建 §5.2 全部角色（员工 SA/admin/sales×2/inspector + 破坏性 SA；客户 A/B/C/D；供应商 A–F）；
//   - 只读观察账号 SHOW GRANTS 仅含 SELECT；供应商副本与标签同步到 sourcing。
//
// 运行前置：全栈已起、引导管理员已 seedadmin、e2e-bootstrap 已建只读账号并导出 DSN。
// 两个不同 RunID 连续两轮均须通过（无唯一键冲突）；引导管理员轮末还原口令。
func TestFixtureIdentityLifecycle(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()

	// fail-fast：journey 必需只读观察 DSN，先于 fixture 生成核验，避免误配时白耗注册 OTP 预算。
	for _, svc := range testkit.ObserverServices {
		if kit.Cfg.ObserverDSNs[svc] == "" {
			t.Fatalf("缺只读观察 DSN %s（journey 必需；先跑 e2e-bootstrap 并导出 DSN）", testkit.ObserverDSNKeys[svc])
		}
	}

	fx, err := testkit.BuildIdentityFixture(kit)
	if err != nil {
		t.Fatalf("构建身份 fixture 失败（引导顺序/helper 验收/角色创建）: %v", err)
	}

	// --- helper 验收闸门证据（完整 fixture 生成前已通过）---
	acc := fx.Acceptance
	if acc.RegisterStatus != http.StatusCreated {
		t.Errorf("helper 客户注册 status = %d, want 201", acc.RegisterStatus)
	}
	if acc.CustomerID == "" || acc.SalesID == "" || acc.CertID == "" {
		t.Errorf("helper 验收缺业务 ID: customer=%q sales=%q cert=%q", acc.CustomerID, acc.SalesID, acc.CertID)
	}
	if acc.SalesBindFallback {
		t.Errorf("helper 客户 sales_bind_fallback = true, want false（显式工号绑定）")
	}
	if !acc.CertActive {
		t.Errorf("helper 客户证书未 active")
	}
	if acc.ConversationID == "" || acc.Seq == 0 {
		t.Errorf("helper WS 验收缺会话/seq: conv=%q seq=%d", acc.ConversationID, acc.Seq)
	}
	if !acc.CustomerChatMessage || !acc.SalesChatMessage {
		t.Errorf("helper WS 双方 chat_message 未齐: customer=%v sales=%v", acc.CustomerChatMessage, acc.SalesChatMessage)
	}
	if !acc.DuplicateAckSameSeq {
		t.Errorf("重复 client_msg_id 未回同 seq")
	}
	if acc.DuplicateNewSeq {
		t.Errorf("重复 client_msg_id 派生了新 seq")
	}
	if acc.FollowUpSeq != acc.Seq+1 {
		t.Errorf("重复 client_msg_id 后正向 marker seq = %d, want %d（证明未消耗序号）", acc.FollowUpSeq, acc.Seq+1)
	}
	if !acc.HelperSalesDisabled {
		t.Errorf("专用 helper sales 未在关闭 WS 后禁用")
	}

	// --- §5.2 员工角色（均为本轮员工，已首登改密）---
	employees := map[string]struct {
		actor *testkit.Actor
		role  string
	}{
		"senior_admin":  {fx.SeniorAdmin, "senior_admin"},
		"destructiveSA": {fx.DestructiveSA, "senior_admin"},
		"admin":         {fx.Admin, "admin"},
		"salesA":        {fx.SalesA, "sales"},
		"salesB":        {fx.SalesB, "sales"},
		"inspector":     {fx.Inspector, "inspector"},
	}
	employeeMe := map[string]*testkit.MeView{}
	for name, expected := range employees {
		a := expected.actor
		if a == nil {
			t.Fatalf("fixture 缺员工 %s", name)
		}
		me, err := a.Me(ctx)
		if err != nil {
			t.Fatalf("员工 %s users/me 失败: %v", name, err)
		}
		employeeMe[name] = me
		if me.UserID != a.UserID || me.Role != expected.role {
			t.Errorf("员工 %s 身份不符: user_id=%q role=%q, want %q/%q", name, me.UserID, me.Role, a.UserID, expected.role)
		}
		if me.MustChangePassword {
			t.Errorf("员工 %s 未完成首登改密（must_change_password=true）", name)
		}
		if me.Status != "active" {
			t.Errorf("员工 %s status = %q, want active", name, me.Status)
		}
	}
	if fx.SeniorAdmin.UserID == fx.DestructiveSA.UserID {
		t.Errorf("破坏性 SA 须为另一名本轮 senior_admin 员工")
	}
	// 销售甲/乙语言不取 en（客户 D 英语回退负向用例的前提，§5.3）。
	if employeeMe["salesA"].Language == "en" || employeeMe["salesB"].Language == "en" {
		t.Errorf("fixture 销售语言不得为 en: 甲=%q 乙=%q", employeeMe["salesA"].Language, employeeMe["salesB"].Language)
	}

	// --- 客户归属：A/B 归销售甲，C 归销售乙，D 无绑定 ---
	assertBound := func(name string, a, sales *testkit.Actor) {
		t.Helper()
		me, err := a.Me(ctx)
		if err != nil {
			t.Fatalf("客户 %s users/me 失败: %v", name, err)
		}
		if me.UserID != a.UserID || me.Role != "customer" || me.Status != "active" {
			t.Errorf("客户 %s 身份状态不符: user_id=%q role=%q status=%q", name, me.UserID, me.Role, me.Status)
		}
		if me.SalesID == nil || *me.SalesID != sales.UserID {
			t.Errorf("客户 %s 绑定销售不符: got %v want %s", name, me.SalesID, sales.UserID)
		}
		if me.CertID == nil || *me.CertID != a.CertID || me.CertStatus == nil || *me.CertStatus != "active" {
			t.Errorf("客户 %s 证书无效或与注册响应不符: cert_id=%v cert_status=%v", name, me.CertID, me.CertStatus)
		}
	}
	assertBound("A", fx.CustomerA, fx.SalesA)
	assertBound("B", fx.CustomerB, fx.SalesA)
	assertBound("C", fx.CustomerC, fx.SalesB)

	meD, err := fx.CustomerD.Me(ctx)
	if err != nil {
		t.Fatalf("客户 D users/me 失败: %v", err)
	}
	if meD.UserID != fx.CustomerD.UserID || meD.Role != "customer" || meD.Status != "active" {
		t.Errorf("客户 D 身份状态不符: user_id=%q role=%q status=%q", meD.UserID, meD.Role, meD.Status)
	}
	if meD.SalesID != nil && *meD.SalesID != "" {
		t.Errorf("客户 D 应无绑定销售, got %v", meD.SalesID)
	}
	if meD.CertID == nil || *meD.CertID != fx.CustomerD.CertID || meD.CertStatus == nil || *meD.CertStatus != "active" {
		t.Errorf("客户 D 证书无效或与注册响应不符")
	}
	// 管理端待分配清单含 D（按本轮 ID 精确定位，不做全局计数）。
	found, err := testkit.CustomerInUnassignedList(ctx, fx.Admin, fx.CustomerD.UserID)
	if err != nil {
		t.Fatalf("查待分配客户清单失败: %v", err)
	}
	if !found {
		t.Errorf("客户 D 未出现在 sales_id=unassigned 清单")
	}

	// --- 供应商 A–F：均已审核 active、登录可用、标签已设 ---
	suppliers := map[string]*testkit.Actor{
		"A": fx.SupplierA, "B": fx.SupplierB, "C": fx.SupplierC,
		"D": fx.SupplierD, "E": fx.SupplierE, "F": fx.SupplierF,
	}
	for name, s := range suppliers {
		if s == nil {
			t.Fatalf("fixture 缺供应商 %s", name)
		}
		me, err := s.Me(ctx)
		if err != nil {
			t.Fatalf("供应商 %s users/me 失败: %v", name, err)
		}
		if me.UserID != s.UserID || me.Role != "supplier" || me.Status != "active" {
			t.Errorf("供应商 %s 身份状态不符: user_id=%q role=%q status=%q", name, me.UserID, me.Role, me.Status)
		}
		if me.CertID == nil || *me.CertID != s.CertID || me.CertStatus == nil || *me.CertStatus != "active" {
			t.Errorf("供应商 %s 证书无效或与注册响应不符", name)
		}
	}

	// --- 管理端绑定接口：真实换绑 + 同值幂等（§5.3 / U17）---
	// 绑定时间的前后比较一律取 GET（落库值）：PUT 响应回带的是应用侧时钟值，与落库后读回的值精度不同，
	// 只断言其非空，不逐字符比较。
	beforeRebind, err := testkit.GetCustomer(ctx, fx.Admin, fx.CustomerA.UserID)
	if err != nil {
		t.Fatalf("取客户 A 换绑前详情失败: %v", err)
	}
	if beforeRebind.SalesID == nil || *beforeRebind.SalesID != fx.SalesA.UserID {
		t.Fatalf("客户 A 换绑前归属不符: sales_id=%v want %s", beforeRebind.SalesID, fx.SalesA.UserID)
	}
	if beforeRebind.SalesBoundAt == nil {
		t.Fatal("客户 A 换绑前 sales_bound_at 为空（注册即显式绑定，应有绑定时间）")
	}
	toB, err := testkit.BindCustomerSales(ctx, fx.Admin, fx.CustomerA.UserID, fx.SalesB.UserID)
	if err != nil {
		t.Fatalf("客户 A 换绑到销售乙失败: %v", err)
	}
	if toB.SalesID == nil || *toB.SalesID != fx.SalesB.UserID || toB.SalesBoundAt == nil {
		t.Errorf("客户 A 换绑响应快照不符: sales_id=%v sales_bound_at=%v", toB.SalesID, strPtrVal(toB.SalesBoundAt))
	}
	afterB, err := testkit.GetCustomer(ctx, fx.Admin, fx.CustomerA.UserID)
	if err != nil {
		t.Fatalf("取客户 A 换绑到销售乙后的详情失败: %v", err)
	}
	if afterB.SalesID == nil || *afterB.SalesID != fx.SalesB.UserID {
		t.Errorf("客户 A 换绑后最终归属不符: sales_id=%v want %s", afterB.SalesID, fx.SalesB.UserID)
	}
	// 正向对照：真实换绑须刷新 sales_bound_at（U17）。它成立，下面「同值不刷新」才说明问题。
	if afterB.SalesBoundAt == nil || strPtrEqual(beforeRebind.SalesBoundAt, afterB.SalesBoundAt) {
		t.Errorf("真实换绑未刷新 sales_bound_at: before=%v after=%v", strPtrVal(beforeRebind.SalesBoundAt), strPtrVal(afterB.SalesBoundAt))
	}
	backToA, err := testkit.BindCustomerSales(ctx, fx.Admin, fx.CustomerA.UserID, fx.SalesA.UserID)
	if err != nil {
		t.Fatalf("客户 A 换绑回销售甲失败: %v", err)
	}
	if backToA.SalesID == nil || *backToA.SalesID != fx.SalesA.UserID || backToA.SalesBoundAt == nil {
		t.Errorf("客户 A 换绑回销售甲的响应快照不符: sales_id=%v sales_bound_at=%v", backToA.SalesID, strPtrVal(backToA.SalesBoundAt))
	}
	beforeSame, err := testkit.GetCustomer(ctx, fx.Admin, fx.CustomerA.UserID)
	if err != nil {
		t.Fatalf("取客户 A 同值换绑前详情失败: %v", err)
	}
	if beforeSame.SalesID == nil || *beforeSame.SalesID != fx.SalesA.UserID {
		t.Fatalf("客户 A 换绑回销售甲后归属不符: sales_id=%v", beforeSame.SalesID)
	}
	if beforeSame.SalesBoundAt == nil {
		t.Fatal("客户 A 同值换绑前 sales_bound_at 为空，同值幂等断言无从成立")
	}
	if strPtrEqual(afterB.SalesBoundAt, beforeSame.SalesBoundAt) {
		t.Errorf("换绑回销售甲未刷新 sales_bound_at: %v → %v", strPtrVal(afterB.SalesBoundAt), strPtrVal(beforeSame.SalesBoundAt))
	}
	same, err := testkit.BindCustomerSales(ctx, fx.Admin, fx.CustomerA.UserID, fx.SalesA.UserID)
	if err != nil {
		t.Fatalf("同值换绑失败: %v", err)
	}
	if same.SalesID == nil || *same.SalesID != fx.SalesA.UserID || same.SalesBoundAt == nil {
		t.Fatalf("客户 A 同值换绑响应快照不符: sales_id=%v sales_bound_at=%v", same.SalesID, strPtrVal(same.SalesBoundAt))
	}
	afterSame, err := testkit.GetCustomer(ctx, fx.Admin, fx.CustomerA.UserID)
	if err != nil {
		t.Fatalf("取客户 A 同值换绑后详情失败: %v", err)
	}
	if afterSame.SalesBoundAt == nil {
		t.Fatal("客户 A 同值换绑后 sales_bound_at 为空，同值幂等断言无从成立")
	}
	// 三个值已由上面的 Fatal 保证非空，比较不会因 nil == nil 恒真。
	if !strPtrEqual(beforeSame.SalesBoundAt, same.SalesBoundAt) || !strPtrEqual(beforeSame.SalesBoundAt, afterSame.SalesBoundAt) {
		t.Errorf("同值换绑刷新了 sales_bound_at: before=%v response=%v final=%v", strPtrVal(beforeSame.SalesBoundAt), strPtrVal(same.SalesBoundAt), strPtrVal(afterSame.SalesBoundAt))
	}
	assertBound("A（换绑恢复后）", fx.CustomerA, fx.SalesA)

	// --- 只读观察账号：SHOW GRANTS 仅含 SELECT（普通 fixture 无业务表写即证）---
	obs, err := testkit.OpenObservers(kit)
	if err != nil {
		t.Fatalf("打开只读观察账号失败（journey 必需，先跑 e2e-bootstrap 并导出 DSN）: %v", err)
	}
	defer obs.Close()
	if err := obs.CheckReadOnly(ctx); err != nil {
		t.Errorf("只读账号权限自检失败: %v", err)
	}

	// --- 供应商副本与标签同步到 sourcing（只读 DSN，有界等待）---
	for name, s := range suppliers {
		want := fx.SupplierTags[s.UserID]
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, s.UserID, want, testkit.AsyncConvergeBudget); err != nil {
			t.Errorf("供应商 %s 副本/标签同步失败: %v", name, err)
		}
	}

	// --- 证据：本轮业务 ID 入证据，不含 OTP/私钥/token ---
	if err := kit.SaveState(testkit.StateCurrent, "identity_fixture", fx.CustomerA.UserID, fx.EvidenceSummary()); err != nil {
		t.Errorf("写 fixture 证据失败: %v", err)
	}
}
