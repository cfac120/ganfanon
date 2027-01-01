package journey

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.4 优惠券。coupon_amount 按 PR20 以发放时 discount_rate 快照独立重算。
// 券有效期「已过期 + 过期模板再发放」归末尾长等待批（zz_longwait）；PR10 到期提醒 BLOCKED（阶段 12）。

// createTemplate 建券模板（admin），返回模板 ID。fields 覆盖默认。
func createTemplate(t *testing.T, s *orderSetup, fields map[string]any) string {
	t.Helper()
	now := time.Now().UTC()
	base := map[string]any{
		"name":          "e2e-tpl-" + s.f.ClientMsgID(),
		"discount_rate": "0.5",
		"valid_from":    now.Add(-1 * time.Hour).Format(time.RFC3339),
		"valid_to":      now.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope":  "all_customer",
	}
	for k, v := range fields {
		base[k] = v
	}
	body, _ := json.Marshal(base)
	resp, err := s.admin.Do(s.ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("创建券模板: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var tpl struct {
		ID string `json:"id"`
	}
	testkit.DecodeJSON(t, resp, &tpl)
	if tpl.ID == "" {
		t.Fatalf("券模板响应缺 id")
	}
	return tpl.ID
}

// availableHas 判断客户可用券列表是否含指定 coupon_id。
func availableHas(t *testing.T, ctx context.Context, cust *testkit.Actor, couponID string) bool {
	t.Helper()
	resp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/coupons/available"})
	if err != nil {
		t.Fatalf("可用券列表: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var list []struct {
		CouponID string `json:"coupon_id"`
	}
	testkit.DecodeJSON(t, resp, &list)
	for _, c := range list {
		if c.CouponID == couponID {
			return true
		}
	}
	return false
}

// TestJourney_CouponIssueUseRedeem 发券（销售定向/管理定向/无效跳过/缺省解析）+ 可用可见 +
// 用券下单 coupon_amount 独立重算 + 签章定金核销 + 取消回滚 unused。
func TestJourney_CouponIssueUseRedeem(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	custA, custB, custC := fx.CustomerA, fx.CustomerB, fx.CustomerC

	// 销售定向：本人绑定客户 200，非本人客户 403。
	tplSales := createTemplate(t, s, map[string]any{"category_scope": []string{"bone-china"}})
	issueBody, _ := json.Marshal(map[string]any{"template_id": tplSales, "customer_id": custA.UserID})
	resp, err := fx.SalesA.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/sales/coupons/issue", Body: issueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("销售定向发券: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var salesIssue struct {
		CouponID string `json:"coupon_id"`
	}
	testkit.DecodeJSON(t, resp, &salesIssue)
	if salesIssue.CouponID == "" {
		t.Fatalf("销售发券缺 coupon_id")
	}
	// 非本人客户（custC 归销售乙）→ 403。
	nonOwnBody, _ := json.Marshal(map[string]any{"template_id": tplSales, "customer_id": custC.UserID})
	resp, err = fx.SalesA.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/sales/coupons/issue", Body: nonOwnBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("销售非本人发券: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})

	// 管理定向 [custA] → 1。
	tplAdmin := createTemplate(t, s, map[string]any{"category_scope": []string{"bone-china"}})
	adminIssue := func(customerIDs []string) (int, []string, *testkit.RawResponse) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"template_id": tplAdmin, "customer_ids": customerIDs})
		r, err := s.admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}},
		})
		if err != nil {
			t.Fatalf("管理发券: %v", err)
		}
		if r.Status != http.StatusOK {
			return 0, nil, r
		}
		var out struct {
			IssuedCount int      `json:"issued_count"`
			CouponIDs   []string `json:"coupon_ids"`
		}
		testkit.DecodeJSON(t, r, &out)
		return out.IssuedCount, out.CouponIDs, r
	}
	n, ids, _ := adminIssue([]string{custA.UserID})
	if n != 1 || len(ids) != 1 {
		t.Fatalf("管理定向应 1 张: n=%d", n)
	}
	couponID := ids[0]
	// 无效 user_id 跳过照发 [custB, fake] → 1。
	n, _, _ = adminIssue([]string{custB.UserID, "00000000-0000-0000-0000-000000000000"})
	if n != 1 {
		t.Fatalf("无效项跳过应发 1 张: n=%d", n)
	}
	// 全无效 → 400。
	_, _, r := adminIssue([]string{"00000000-0000-0000-0000-000000000000"})
	testkit.ExpectError(t, r, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	// 缺省按 target_scope=region 解析（custC 所在区域）。
	tplRegion := createTemplate(t, s, map[string]any{
		"category_scope": []string{"bone-china"}, "target_scope": "region", "region_scope": []int{custC.RegionID},
	})
	regionBody, _ := json.Marshal(map[string]any{"template_id": tplRegion})
	regionResp, err := s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: regionBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("区域缺省发券: %v", err)
	}
	testkit.ExpectStatus(t, regionResp, http.StatusOK)
	var regionIssued struct {
		IssuedCount int      `json:"issued_count"`
		CouponIDs   []string `json:"coupon_ids"`
	}
	testkit.DecodeJSON(t, regionResp, &regionIssued)
	if regionIssued.IssuedCount <= 0 || regionIssued.IssuedCount != len(regionIssued.CouponIDs) {
		t.Fatalf("区域缺省发券计数不符: count=%d ids=%d", regionIssued.IssuedCount, len(regionIssued.CouponIDs))
	}
	// 区域缺省发放给该区域全部在册客户（含历史轮次——纪律 3 不删历史，人数随轮次累积）。只读一次 custC 的
	// 可用券、按 template_id 判定：不得对发放回执逐张回查——回查次数与耗时随该区域历史客户数线性增长
	//（实测 304 次请求 / 约 100s，2026-12-24 RunID s7r2b0d78e35），直接挤占 journey 包的时间预算。
	// 以有界轮询读取，兼顾读取面短暂滞后的情形。
	issuedSet := make(map[string]bool, len(regionIssued.CouponIDs))
	for _, id := range regionIssued.CouponIDs {
		issuedSet[id] = true
	}
	var regionCouponID string
	if err := kit.Eventually(ctx, "区域缺省发券到 custC", custC.UserID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		resp, err := custC.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/coupons/available"})
		if err != nil {
			return false, "", err
		}
		if resp.Status != http.StatusOK {
			return false, "status=" + strconv.Itoa(resp.Status), nil
		}
		var list []struct {
			CouponID   string `json:"coupon_id"`
			TemplateID string `json:"template_id"`
		}
		if err := json.Unmarshal(resp.Body, &list); err != nil {
			return false, "available 解码失败: " + err.Error(), nil
		}
		for _, c := range list {
			if c.TemplateID == tplRegion && issuedSet[c.CouponID] {
				regionCouponID = c.CouponID
				return true, "issued", nil
			}
		}
		return false, "available 暂无本模板的券", nil
	}); err != nil {
		t.Fatalf("区域缺省发券未使 custC 获得本次发放的本模板券（发放 %d 张）: %v", regionIssued.IssuedCount, err)
	}
	// 留证：custC 实得的那张券与本次发放规模（issued_count 随该区域历史客户数增长，只记录、不断言）。
	if err := kit.SaveState(testkit.StateCurrent, "region_default_issue_received", custC.UserID, map[string]any{
		"template_id": tplRegion, "coupon_id": regionCouponID, "issued_count": regionIssued.IssuedCount,
	}); err != nil {
		t.Fatalf("写区域缺省发券证据失败: %v", err)
	}

	// 客户可用券可见。
	if !availableHas(t, ctx, custA, couponID) {
		t.Fatalf("custA 可用券应含发放的券")
	}

	// PR20 快照语义判别（复审 R3）：发放后把模板 discount_rate 由 0.5 改为 0.3，再用同一张券下单——
	// coupon_amount 必须仍按**发放时**快照 0.5 计算（下方 wantCoupon 以 0.5 独立重算）；若实现读模板当前值，
	// 断言即转红并暴露与 PR20 的偏差。PUT 为全字段入参（name/discount_rate/valid_from/valid_to 必填，
	// schedule_type/trigger_type/target_scope/enabled 省略时由 service 层 withUpdateDefaults 补缺省）。
	updNow := time.Now().UTC()
	updBody, _ := json.Marshal(map[string]any{
		"name":           "e2e-tpl-upd-" + s.f.ClientMsgID(),
		"discount_rate":  "0.3",
		"category_scope": []string{"bone-china"},
		"valid_from":     updNow.Add(-1 * time.Hour).Format(time.RFC3339),
		"valid_to":       updNow.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope":   "all_customer",
	})
	updResp, err := s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/admin/coupon-templates/" + tplAdmin, Body: updBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: tplAdmin,
	})
	if err != nil {
		t.Fatalf("改模板 discount_rate: %v", err)
	}
	testkit.ExpectStatus(t, updResp, http.StatusOK)
	// 已发放实例仍可用（改模板折扣率不得使实例失效），否则下面的金额断言失去归因。
	if !availableHas(t, ctx, custA, couponID) {
		t.Fatalf("改模板 discount_rate 后已发放实例应仍可用")
	}

	// 用券下单：coupon_amount 按 PR20 独立重算（发放时快照 0.5）。
	pf := s.newProduct(t, "100.00", 1)
	items := s.itemsFor(t, pf, custA.RegionID, 1, 2) // qty 2
	of, err := testkit.NewOrderFlow(ctx, kit, custA, items, &couponID, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("用券下单: %v", err)
	}
	if err := kit.VerifyL18Audit(ctx, "券核验审计", couponID, map[string]string{
		"resource": "coupon:" + couponID, "service": "product-svc", "action": "validate_coupon", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("validate_coupon 审计未命中: %v", err)
	}
	// 独立重算（PR20）：逐命中行 ROUND(price×discount_rate,2)×qty；total = Σ(price×qty) − coupon_amount。
	price := items[0].SnapshotPrice
	row, found, err := obs.OrderByID(ctx, of.OrderID)
	if err != nil || !found {
		t.Fatalf("读订单行（落库金额）: %v found=%v", err, found)
	}
	lineDiscount := roundRat2(new(big.Rat).Mul(ratOf(price), ratOf("0.5"))) // ROUND(price×0.5,2)
	wantCoupon := render2(new(big.Rat).Mul(ratOf(lineDiscount), big.NewRat(2, 1)))
	wantTotal := render2(new(big.Rat).Sub(new(big.Rat).Mul(ratOf(price), big.NewRat(2, 1)), ratOf(wantCoupon)))
	testkit.ExpectDecimalEqual(t, row.CouponAmount, wantCoupon)
	testkit.ExpectDecimalEqual(t, row.TotalAmount, wantTotal)

	// 签章 + 定金 → 核销（券 used）。
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	signResp, err := of.SignContract(ctx, custA.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	if err := kit.Eventually(ctx, "券核销 used", couponID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		ci, found, err := obs.CouponInstanceByID(ctx, couponID)
		if err != nil || !found {
			return false, "", err
		}
		return ci.Status == "used", "status=" + ci.Status, nil
	}); err != nil {
		t.Fatalf("券未核销: %v", err)
	}
	if err := kit.VerifyL18Audit(ctx, "券核销审计", couponID, map[string]string{
		"resource": "coupon:" + couponID, "service": "product-svc", "action": "redeem_coupon", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("redeem_coupon 审计未命中: %v", err)
	}
	// 取消已核销订单 → 券回滚 unused 可再用。
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("未到 SOURCING: %v", err)
	}
	cancelResp, err := custA.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/cancel", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("取消: %v", err)
	}
	testkit.ExpectStatus(t, cancelResp, http.StatusOK)
	if err := kit.Eventually(ctx, "券回滚 unused", couponID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		ci, found, err := obs.CouponInstanceByID(ctx, couponID)
		if err != nil || !found {
			return false, "", err
		}
		return ci.Status == "unused", "status=" + ci.Status, nil
	}); err != nil {
		t.Fatalf("取消后券未回滚 unused: %v", err)
	}
	if !availableHas(t, ctx, custA, couponID) {
		t.Fatalf("回滚后券应重新可用")
	}
}

// TestJourney_CouponTemplateNameUnique 模板名唯一，重名 409（含软删提示，E10⑪/PR12）。
func TestJourney_CouponTemplateNameUnique(t *testing.T) {
	s := setupOrder(t)
	ctx := s.ctx
	name := "e2e-unique-" + s.f.ClientMsgID()
	tplID := createTemplate(t, s, map[string]any{"name": name})
	// 重名 → 409。
	dupBody, _ := json.Marshal(map[string]any{
		"name": name, "discount_rate": "0.5",
		"valid_from": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		"valid_to":   time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),
	})
	resp, err := s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: dupBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("重名创建: %v", err)
	}
	// E10⑪ 基础文案与含软删提示均登记；实现恒用含软删提示（msgTemplateNameExists），两者皆接受。
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900,
		MessageAnyOf: []string{"template name already exists", "template name already exists (including deleted)"}})
	// 软删后重名 → 409 含 (including deleted)。
	delResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodDelete, Path: "/api/v1/admin/coupon-templates/" + tplID, BusinessID: tplID})
	if err != nil {
		t.Fatalf("软删: %v", err)
	}
	testkit.ExpectStatus(t, delResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, delResp) // 204 须验无响应体（纪律 4；DELETE 券模板在 C.5⑦ 的 15 个之内）
	resp, err = s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: dupBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("软删后重名: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900, Message: "template name already exists (including deleted)"})
}

// TestJourney_CouponNotYetEffective 未生效券（valid_from 未来）立即用券下单 → 400 40004 +
// 审计 coupon_invalid、无订单、available 不含（PR16①）。
func TestJourney_CouponNotYetEffective(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	custA := fx.CustomerA
	future := time.Now().UTC().Add(2 * time.Hour)
	tplID := createTemplate(t, s, map[string]any{
		"category_scope": []string{"bone-china"},
		"valid_from":     future.Format(time.RFC3339),
		"valid_to":       future.Add(24 * time.Hour).Format(time.RFC3339),
	})
	issueBody, _ := json.Marshal(map[string]any{"template_id": tplID, "customer_ids": []string{custA.UserID}})
	issueResp, err := s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: issueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("发券: %v", err)
	}
	testkit.ExpectStatus(t, issueResp, http.StatusOK)
	var issued struct {
		CouponIDs []string `json:"coupon_ids"`
	}
	testkit.DecodeJSON(t, issueResp, &issued)
	if len(issued.CouponIDs) != 1 {
		t.Fatalf("发券应恰返回 1 张: %d", len(issued.CouponIDs))
	}
	couponID := issued.CouponIDs[0]
	// available 不含未生效券。
	if availableHas(t, ctx, custA, couponID) {
		t.Fatalf("未生效券不应在 available")
	}
	// 用券下单 → 400 40004。
	pf := s.newProduct(t, "100.00", 1)
	items := s.itemsFor(t, pf, custA.RegionID, 1, 1)
	notYetKey := s.f.IdempotencyKey()
	resp, err := testkit.CreateOrderRaw(ctx, custA, items, &couponID, nil, "e2e delivery "+kit.RunID, notYetKey)
	if err != nil {
		t.Fatalf("未生效券下单: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40004})
	expectNoOrderEffects(t, ctx, obs, notYetKey)
	// 审计 coupon_invalid：resource 恒为 `-`，按审计主体（本轮客户）精确归因（纪律 3）。
	if _, err := kit.WaitAuditLog(ctx, "readonly_reject coupon_invalid", custA.UserID, map[string]string{
		"service": "order-svc", "action": "readonly_reject", "result": "coupon_invalid",
		"user_id": custA.UserID,
	}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("coupon_invalid 审计未命中: %v", err)
	}
}

// TestJourney_CouponScheduledIssue PR14① 定时发放：schedule_type=once、schedule_at 今日已过时刻
// （Asia/Shanghai），等真实 leader/cron（>100s），客户获券（#26）。
func TestJourney_CouponScheduledIssue(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	custA := fx.CustomerA
	// schedule_at = 上海「今日已过时刻」。缺省取 now-1h；上海时间 00:00–01:00 运行时 now-1h 落在昨天，
	// 而 once 须 schedule_at 所在自然日内（昨日时刻永不触发）——故下限取今日 00:05。早于 00:05 时今日尚无
	// 可用的已过时刻，属前置不满足：明确失败而非静默等待或 Skip。
	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	nowSH := time.Now().In(shanghai)
	dayStart := time.Date(nowSH.Year(), nowSH.Month(), nowSH.Day(), 0, 5, 0, 0, shanghai)
	if nowSH.Before(dayStart) {
		t.Fatalf("前置不满足：上海时间 %s 早于 00:05，今日不存在可用的已过 schedule_at（once 不跨日补发）",
			nowSH.Format(time.TimeOnly))
	}
	schedAt := nowSH.Add(-1 * time.Hour)
	if schedAt.Before(dayStart) {
		schedAt = dayStart
	}
	tplID := createTemplate(t, s, map[string]any{
		"category_scope": []string{"bone-china"},
		"schedule_type":  "once",
		"schedule_at":    schedAt.Format(time.RFC3339),
		"target_scope":   "customers",
		"customer_scope": []string{custA.UserID},
	})
	// 等真实 leader/cron（任务周期 60s + leader 切换 ≤40s，预算 >100s）。
	if err := kit.Eventually(ctx, "定时发放获券", custA.UserID, testkit.LeaderCronBudget, func() (bool, string, error) {
		resp, err := custA.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/coupons/available"})
		if err != nil {
			return false, "", err
		}
		// 轮询内不用 DecodeJSON（失败即 Fatal）：非 200（瞬时限流等）或解码失败按可重试处理，交给预算；
		// 预算内始终如此则超时，最后快照给出 status 便于定位。
		if resp.Status != http.StatusOK {
			return false, "status=" + strconv.Itoa(resp.Status), nil
		}
		var list []struct {
			TemplateID string `json:"template_id"`
		}
		if err := json.Unmarshal(resp.Body, &list); err != nil {
			return false, "available 解码失败: " + err.Error(), nil
		}
		for _, c := range list {
			if c.TemplateID == tplID {
				return true, "issued", nil
			}
		}
		return false, "not yet", nil
	}); err != nil {
		t.Fatalf("定时发放未在预算内获券: %v", err)
	}
	// #26 新券发放通知到客户 inbox + 邮件。
	if _, err := testkit.WaitInbox(ctx, kit, custA, "#26", "", 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#26 未到客户 inbox: %v", err)
	}
}
