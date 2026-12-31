package journey

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.3 订单/合同/定金（E2E-ORD-001..005）。下单 snapshot_price 以种子系数独立重算，
// 支付成功主链仅对同单同 pay_token 的明确 FAILED 有界重试（PAY16，90%/10% 随机不宣称确定性）。

// orderSetup 建完整身份 fixture + 本轮 admin 上架产品 + 观察账号 + 系数。
type orderSetup struct {
	kit     *testkit.Kit
	ctx     context.Context
	obs     *testkit.Observers
	fx      *testkit.IdentityFixture
	admin   *testkit.Actor
	f       *testkit.Factory
	region  map[int]string
	quality map[int]string
}

func setupOrder(t *testing.T) *orderSetup {
	t.Helper()
	kit := testkit.New(t)
	ctx := context.Background()
	fx := mustFullFixture(t, kit)
	obs := setupObservers(t, kit, ctx)
	f := mustFactory(t, kit)
	region, quality := coefficientMaps(t, ctx, obs)
	return &orderSetup{kit: kit, ctx: ctx, obs: obs, fx: fx, admin: fx.Admin, f: f, region: region, quality: quality}
}

// newProduct 建一个上架产品（单 SKU，base_price/moq 指定）。
func (s *orderSetup) newProduct(t *testing.T, basePrice string, moq int) *testkit.ProductFlow {
	t.Helper()
	pf, err := testkit.CreateProductFlow(s.ctx, s.kit, s.admin, s.f, testkit.ProductSpec{
		Category: "bone-china", Pattern: "ord-" + s.f.ClientMsgID(),
		Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: basePrice, Moq: moq}},
	})
	if err != nil {
		t.Fatalf("创建产品: %v", err)
	}
	if err := testkit.SetProductStatus(s.ctx, s.kit, s.admin, pf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架: %v", err)
	}
	return pf
}

// itemsFor 按客户区域 + 质量等级独立重算 snapshot_price，构造下单行。
func (s *orderSetup) itemsFor(t *testing.T, pf *testkit.ProductFlow, customerRegion, quality, qty int) []testkit.OrderItemInput {
	t.Helper()
	items := make([]testkit.OrderItemInput, 0, len(pf.Skus))
	for _, sk := range pf.Skus {
		price, err := testkit.RoundPrice2(sk.BasePrice, s.region[customerRegion], s.quality[quality])
		if err != nil {
			t.Fatalf("重算 snapshot_price: %v", err)
		}
		items = append(items, testkit.OrderItemInput{SkuID: sk.SKUID, Qty: qty, SnapshotPrice: price})
	}
	return items
}

// TestJourney_ORD001 无券下单 → GET contract → 先签章 → 收银台定金成功 → CONFIRMED/SOURCING。
func TestJourney_ORD001(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)

	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery address "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	// 落库 PENDING + prepared_at 非空。
	row, found, err := obs.OrderByID(ctx, of.OrderID)
	if err != nil || !found || row.Status != "PENDING" || row.PreparedAt == nil {
		t.Fatalf("下单后应 PENDING 且 prepared_at 非空: %v found=%v", err, found)
	}

	// GET contract → generated + document_hash。
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	if cv.Status != "generated" || len(cv.DocumentHash) != 64 {
		t.Fatalf("合同应 generated 且 document_hash 64 位 hex: %+v", cv)
	}
	// 先签章（真实客户证书）。
	signResp, err := of.SignContract(ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	var sv struct {
		Verified bool `json:"verified"`
	}
	testkit.DecodeJSON(t, signResp, &sv)
	if !sv.Verified {
		t.Fatalf("签章应 verified=true, trace_id=%s", signResp.RequestTraceID)
	}

	// 定金成功（有界重试）。
	payRes, err := of.PayDepositUntilSuccess(ctx, 20)
	if err != nil {
		t.Fatalf("定金支付: %v", err)
	}
	if payRes.Attempts >= 10 {
		t.Logf("提示：定金尝试 %d 次（≥10，环境异常信号）", payRes.Attempts)
	}
	// 推进 CONFIRMED → SOURCING（异步，有界等待）。
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("未推进到 SOURCING: %v", err)
	}
	if err := kit.VerifyL18Audit(ctx, "订单推进审计", of.OrderNo, map[string]string{
		"resource": "order:" + of.OrderNo, "service": "order-svc", "action": "advance_order", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("advance_order 审计未命中: %v", err)
	}
	if err := kit.VerifyL18Audit(ctx, "支付事件消费审计", of.OrderID, map[string]string{
		"resource": "order:" + of.OrderID, "service": "order-svc", "action": "event_consumed", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("event_consumed 审计未命中: %v", err)
	}
	rowAfter, foundAfter, oerr := obs.OrderByID(ctx, of.OrderID)
	if oerr != nil || !foundAfter {
		t.Fatalf("读 SOURCING 订单行: %v found=%v", oerr, foundAfter)
	}
	if rowAfter.ConfirmedAt == nil || rowAfter.SourcingAt == nil {
		t.Fatalf("CONFIRMED/SOURCING 时间戳应非空")
	}
	// §7.3 横向断言：主链前 2 段（PENDING→CONFIRMED→SOURCING）version 递增（动作前后差值，纪律 3）。
	if rowAfter.Version <= row.Version {
		t.Fatalf("主链前 2 段 version 应递增: PENDING=%d SOURCING=%d", row.Version, rowAfter.Version)
	}
	// #4 定金支付成功 / #6 合同签章 → 绑定销售 inbox。
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#4", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#4 未到绑定销售 inbox: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#6", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#6 未到绑定销售 inbox: %v", err)
	}
	// 寻源单生成（order.confirmed → sourcing）。
	if err := kit.Eventually(ctx, "寻源单生成", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		_, found, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		return found, "", nil
	}); err != nil {
		t.Fatalf("寻源单未生成: %v", err)
	}
}

// TestJourney_ORD002 无券下单 → 先定金成功 → 后签章 → 补推进到同一目标状态（CR5 倒序）。
func TestJourney_ORD002(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	// 先定金成功（合同未签）→ 订单保持 PENDING（定金已付待签章）。
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金支付: %v", err)
	}
	// 查单兜底不应在合同未签时推进。
	row, foundRow, oerr := obs.OrderByID(ctx, of.OrderID)
	if oerr != nil || !foundRow {
		t.Fatalf("读 PENDING 订单行: %v found=%v", oerr, foundRow)
	}
	if row.Status != "PENDING" {
		t.Fatalf("合同未签时定金成功应保持 PENDING, got %s", row.Status)
	}
	// 后签章 → 补推进 CONFIRMED/SOURCING。
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	signResp, err := of.SignContract(ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("倒序补推进未到 SOURCING: %v", err)
	}
	rowAfter, foundAfter, oerrAfter := obs.OrderByID(ctx, of.OrderID)
	if oerrAfter != nil || !foundAfter {
		t.Fatalf("读 SOURCING 订单行: %v found=%v", oerrAfter, foundAfter)
	}
	// §7.3 横向断言：倒序补推进（主链前 2 段）version 递增（动作前后差值，纪律 3）。
	if rowAfter.Version <= row.Version {
		t.Fatalf("倒序补推进 version 应递增: PENDING=%d SOURCING=%d", row.Version, rowAfter.Version)
	}
}

// TestJourney_ORD003 同 Idempotency-Key+同体重放返回同订单/支付凭据；同键异体 400（OR16）。
func TestJourney_ORD003(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	idemKey := s.f.IdempotencyKey()
	addr := "e2e delivery " + kit.RunID

	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, addr, idemKey)
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	// 同键同体重放 → 同订单/支付凭据。
	resp, err := testkit.CreateOrderRaw(ctx, cust, items, nil, nil, addr, idemKey)
	if err != nil {
		t.Fatalf("重放: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	replay, err := testkit.DecodeCreateOrder(resp)
	if err != nil {
		t.Fatalf("解码重放: %v", err)
	}
	if replay.Order.OrderID != of.OrderID || !of.MatchesPaymentCredentials(replay.PaymentNo, replay.PayToken, replay.ExpireAt) {
		t.Fatalf("同键同体重放未返回相同订单与支付凭据: order=%s payment_no=%s", replay.Order.OrderID, replay.PaymentNo)
	}
	// 同键异体 → 400，绝不返回旧订单。
	diffItems := s.itemsFor(t, pf, cust.RegionID, 1, 2) // qty 不同
	respDiff, err := testkit.CreateOrderRaw(ctx, cust, diffItems, nil, nil, addr, idemKey)
	if err != nil {
		t.Fatalf("同键异体: %v", err)
	}
	testkit.ExpectError(t, respDiff, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
}

// TestJourney_ORD004 改质量等级仍提交旧价 → price mismatch（409/40002+details），无订单、不消耗键；
// 同键新价成功（E10⑤/CR2）。
func TestJourney_ORD004(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	idemKey := s.f.IdempotencyKey()
	addr := "e2e delivery " + kit.RunID
	// 旧价（quality1）但提交 quality2 → 服务端按 quality2 实时价复核不一致。
	oldPriceItems := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	q2 := 2
	// quality2 实时价按种子系数独立重算，用于核对差异行（期望值不取自响应）。
	newPriceItems := s.itemsFor(t, pf, cust.RegionID, 2, 1)
	resp, err := testkit.CreateOrderRaw(ctx, cust, oldPriceItems, nil, &q2, addr, idemKey)
	if err != nil {
		t.Fatalf("价格复核: %v", err)
	}
	m := testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40002})
	// 差异行（E5：只含 sku_id / server_price / moq）：单 SKU 恰 1 行，服务端价等于独立重算的 quality2 价。
	details, _ := m["details"].([]any)
	if len(details) != 1 {
		t.Fatalf("price mismatch 应恰回 1 行差异（单 SKU）: %d", len(details))
	}
	diffRow, ok := details[0].(map[string]any)
	if !ok {
		t.Fatalf("差异行须为对象: %T", details[0])
	}
	testkit.ExpectExactKeys(t, diffRow, "sku_id", "server_price", "moq")
	if diffRow["sku_id"] != pf.Skus[0].SKUID || diffRow["server_price"] != newPriceItems[0].SnapshotPrice || diffRow["moq"] != float64(pf.Skus[0].Moq) {
		t.Fatalf("差异行与独立重算不符: %v（want sku=%s server_price=%s moq=%d）", diffRow, pf.Skus[0].SKUID, newPriceItems[0].SnapshotPrice, pf.Skus[0].Moq)
	}
	// 无订单与支付副作用；随后用同键正确价重提成功（证明键未消耗）。
	expectNoOrderEffects(t, ctx, obs, idemKey)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, newPriceItems, nil, &q2, addr, idemKey)
	if err != nil {
		t.Fatalf("同键新价应成功（键未消耗）: %v", err)
	}
	if row, found, oerr := obs.OrderByID(ctx, of.OrderID); oerr != nil || !found || row.QualityStandard != q2 {
		t.Fatalf("新价订单应落库且质量为 %d: found=%v err=%v", q2, found, oerr)
	}
	// L19 审计 readonly_reject result=price_mismatch。该动作的 resource 恒为 `-`（落库前无订单实体），
	// 按审计主体（本轮客户 user_id）精确归因——只靠 service/action/result 会被历史轮次的行满足（纪律 3）。
	if _, err := kit.WaitAuditLog(ctx, "readonly_reject price_mismatch", cust.UserID, map[string]string{
		"service": "order-svc", "action": "readonly_reject", "result": "price_mismatch",
		"user_id": cust.UserID,
	}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("price_mismatch 审计未命中: %v", err)
	}
}

// TestJourney_ORD005 无效券/MOQ/下架/无绑定销售/超百行/Σ原价溢出 均无订单与支付副作用（CR2/E10）。
func TestJourney_ORD005(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 5) // moq=5
	cust := fx.CustomerA
	addr := "e2e delivery " + kit.RunID

	// MOQ 不足（qty=1 < moq=5）→ 40003 + details，文案锁 E10⑮；审计 moq_not_met。
	lowQty := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	moqKey := s.f.IdempotencyKey()
	resp, err := testkit.CreateOrderRaw(ctx, cust, lowQty, nil, nil, addr, moqKey)
	if err != nil {
		t.Fatalf("MOQ: %v", err)
	}
	m := testkit.ExpectError(t, resp, testkit.ErrorWant{
		HTTP: http.StatusBadRequest, Code: 40003, Message: "minimum order quantity not met"})
	if d, _ := m["details"].([]any); len(d) == 0 {
		t.Fatalf("MOQ 应回带差异行 details")
	}
	expectNoOrderEffects(t, ctx, obs, moqKey)

	// 下架产品 → 409 40900（E10⑯ 只断言 code）。
	offPf := s.newProduct(t, "100.00", 1)
	if err := testkit.SetProductStatus(ctx, kit, s.admin, offPf.ProductID, "off_shelf"); err != nil {
		t.Fatalf("下架: %v", err)
	}
	offItems := s.itemsFor(t, offPf, cust.RegionID, 1, 1)
	offKey := s.f.IdempotencyKey()
	resp, err = testkit.CreateOrderRaw(ctx, cust, offItems, nil, nil, addr, offKey)
	if err != nil {
		t.Fatalf("下架下单: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	expectNoOrderEffects(t, ctx, obs, offKey)

	// 无绑定销售客户 D → 409 40900，审计 sales_unbound。
	dItems := s.itemsFor(t, pf, fx.CustomerD.RegionID, 1, 5)
	unboundKey := s.f.IdempotencyKey()
	resp, err = testkit.CreateOrderRaw(ctx, fx.CustomerD, dItems, nil, nil, addr, unboundKey)
	if err != nil {
		t.Fatalf("客户 D 下单: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	expectNoOrderEffects(t, ctx, obs, unboundKey)

	// 超 100 行 → 400 E10⑰。
	manyItems := make([]testkit.OrderItemInput, 101)
	for i := range manyItems {
		manyItems[i] = testkit.OrderItemInput{SkuID: pf.Skus[0].SKUID, Qty: 5, SnapshotPrice: s.itemsFor(t, pf, cust.RegionID, 1, 5)[0].SnapshotPrice}
	}
	tooManyKey := s.f.IdempotencyKey()
	resp, err = testkit.CreateOrderRaw(ctx, cust, manyItems, nil, nil, addr, tooManyKey)
	if err != nil {
		t.Fatalf("超百行: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001, Message: "order items cannot exceed 100"})
	expectNoOrderEffects(t, ctx, obs, tooManyKey)

	// Σ 原价溢出：两 SKU 各 6000000000.00、各买 1，高折扣券 0.5 命中两行 →
	// 券额/净额均在 DECIMAL(12,2) 内，仅 Σ 原价 12000000000.00 超限 → 400 40001，键未消耗。
	bigPf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
		Category: "bone-china", Pattern: "big-" + s.f.ClientMsgID(),
		Skus: []testkit.SkuSpec{
			{ShapeCode: "plates", SizeLabel: "A", BasePrice: "6000000000.00", Moq: 1},
			{ShapeCode: "bowls", SizeLabel: "B", BasePrice: "6000000000.00", Moq: 1},
		},
	})
	if err != nil {
		t.Fatalf("创建大额产品: %v", err)
	}
	if err := testkit.SetProductStatus(ctx, kit, s.admin, bigPf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架大额: %v", err)
	}
	// 固定区域 1（种子系数 1.00）的客户：单价恰为 6000000000.00，两行券额与净额各 6000000000.00，
	// 均在 DECIMAL(12,2) 上限内，仅 Σ 原价 12000000000.00 超限。客户区域随机（种子系数 1.05–1.25）时
	// 单价随区域放大，实际金额与上面的数字不符、距上限的余量也随轮次变化。
	bigCust, _, err := testkit.RegisterCustomer(ctx, kit, s.f, "ord5big", testkit.IdentitySpec{RegionID: 1}, fx.SalesA.EmployeeNo)
	if err != nil {
		t.Fatalf("注册区域 1 客户: %v", err)
	}
	couponID := issueCouponTo(t, s, bigCust, "0.5", []string{"bone-china"})
	bigItems := s.itemsFor(t, bigPf, bigCust.RegionID, 1, 1)
	bigKey := s.f.IdempotencyKey()
	resp, err = testkit.CreateOrderRaw(ctx, bigCust, bigItems, &couponID, nil, addr, bigKey)
	if err != nil {
		t.Fatalf("Σ溢出下单: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	expectNoOrderEffects(t, ctx, obs, bigKey)
	overflowTrace := resp.RequestTraceID
	// 键未消耗：同键换合法体（单行）重提成功；落库金额 6000000000.00 − 3000000000.00，印证单价未被区域系数放大。
	bigFlow, err := testkit.NewOrderFlow(ctx, kit, bigCust, bigItems[:1], &couponID, nil, addr, bigKey)
	if err != nil {
		t.Fatalf("Σ溢出后同键合法体应成功（键未消耗）: %v", err)
	}
	if bigRow, found, rerr := obs.OrderByID(ctx, bigFlow.OrderID); rerr != nil || !found {
		t.Fatalf("读单行大额订单: %v found=%v", rerr, found)
	} else {
		testkit.ExpectDecimalEqual(t, bigRow.CouponAmount, "3000000000.00")
		testkit.ExpectDecimalEqual(t, bigRow.TotalAmount, "3000000000.00")
	}

	// 无效券（品类不符）→ 40004，文案锁 E10⑭；审计 coupon_invalid。
	wrongCoupon := issueCouponTo(t, s, cust, "0.5", []string{"glass"}) // 产品是 bone-china
	okItems := s.itemsFor(t, pf, cust.RegionID, 1, 5)
	badCouponKey := s.f.IdempotencyKey()
	resp, err = testkit.CreateOrderRaw(ctx, cust, okItems, &wrongCoupon, nil, addr, badCouponKey)
	if err != nil {
		t.Fatalf("无效券下单: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{
		HTTP: http.StatusBadRequest, Code: 40004, Message: "coupon is not available for this order"})
	expectNoOrderEffects(t, ctx, obs, badCouponKey)

	// L19 审计：moq_not_met / sales_unbound / coupon_invalid。resource 恒为 `-`，按审计主体归因到发起
	// 下单的本轮身份（MOQ 与无效券由客户 A 触发，无绑定销售由客户 D 触发）。
	for _, want := range []struct{ result, userID string }{
		{"moq_not_met", cust.UserID}, {"sales_unbound", fx.CustomerD.UserID}, {"coupon_invalid", cust.UserID},
	} {
		if _, err := kit.WaitAuditLog(ctx, "readonly_reject "+want.result, want.userID, map[string]string{
			"service": "order-svc", "action": "readonly_reject", "result": want.result,
			"user_id": want.userID,
		}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("readonly_reject %s 审计未命中: %v", want.result, err)
		}
	}
	if docs, err := kit.ESAuditSearch(ctx, map[string]string{
		"service": "order-svc", "action": "readonly_reject", "trace_id": overflowTrace,
	}, time.Time{}, 10); err != nil || len(docs) != 0 {
		t.Fatalf("Σ 原价溢出不应写 readonly_reject 审计: hits=%d err=%v", len(docs), err)
	}
}
