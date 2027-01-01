package journey

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.3 收银台/取消（PAY-001/002）、签章负向、状态机与横向断言。

// TestJourney_PAY001 收银台取数、归属 404、错误 pay_token、主动关单、关单后 confirm 409。
func TestJourney_PAY001(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	// 收银台取数（含 pay_token / order_id，no-store）。
	cv, raw, err := of.CashierGet(ctx, of.PaymentNo)
	if err != nil || cv == nil {
		t.Fatalf("收银台取数: %v", err)
	}
	testkit.ExpectNoStore(t, raw)
	if cv.OrderID != of.OrderID || cv.PayToken == "" || cv.PaymentType != "DEPOSIT" {
		// 失败输出不带 %+v：CashierView 含 pay_token（GC46 禁入日志/证据），其 hex 形态扫描器的
		// JSON 键值规则也识别不了——只打印非敏感字段与「是否已取得」。
		t.Fatalf("收银台字段不符: order_id=%q want=%q payment_type=%q pay_token_set=%v",
			cv.OrderID, of.OrderID, cv.PaymentType, cv.PayToken != "")
	}
	// 归属 404（他人客户探测，防泄露）。
	otherResp, err := fx.CustomerB.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/payments/" + of.PaymentNo, BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("归属探测: %v", err)
	}
	testkit.ExpectError(t, otherResp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	// 错误 pay_token → 400（HMAC 不符，InvalidArgument）。
	badResp, err := of.CashierConfirm(ctx, of.PaymentNo, "0000000000000000000000000000000000000000000000000000000000000000")
	if err != nil {
		t.Fatalf("错误 token: %v", err)
	}
	testkit.ExpectError(t, badResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	// 主动关单 → CLOSED。
	closeResp, err := of.CashierCancel(ctx, of.PaymentNo)
	if err != nil {
		t.Fatalf("关单: %v", err)
	}
	testkit.ExpectStatus(t, closeResp, http.StatusOK)
	var closed struct {
		Status string `json:"status"`
	}
	testkit.DecodeJSON(t, closeResp, &closed)
	if closed.Status != "CLOSED" {
		t.Fatalf("关单后应 CLOSED, got %s", closed.Status)
	}
	// 关单后 confirm → 409。
	afterResp, err := of.CashierConfirm(ctx, of.PaymentNo, cv.PayToken)
	if err != nil {
		t.Fatalf("关单后 confirm: %v", err)
	}
	testkit.ExpectError(t, afterResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
}

// TestJourney_PAY002 取消未支付订单：关闭支付单、合同作废、#30 单一投递（OR7/OR9）。
func TestJourney_PAY002(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	// 取消（PENDING 未支付）→ 200 变更后快照 CANCELLED。
	cancelResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/cancel", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("取消: %v", err)
	}
	testkit.ExpectStatus(t, cancelResp, http.StatusOK)
	if err := kit.VerifyL18Audit(ctx, "订单取消审计", of.OrderNo, map[string]string{
		"resource": "order:" + of.OrderNo, "service": "order-svc", "action": "cancel_order", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("cancel_order 审计未命中: %v", err)
	}
	var snap struct {
		Status      string  `json:"status"`
		CancelledAt *string `json:"cancelled_at"`
	}
	testkit.DecodeJSON(t, cancelResp, &snap)
	if snap.Status != "CANCELLED" || snap.CancelledAt == nil {
		t.Fatalf("取消快照应 CANCELLED 且 cancelled_at 非空: %+v", snap)
	}
	// 订单终态落库核对。
	row, foundRow, oerr := obs.OrderByID(ctx, of.OrderID)
	if oerr != nil || !foundRow {
		t.Fatalf("读取消后订单行: %v found=%v", oerr, foundRow)
	}
	if row.Status != "CANCELLED" {
		t.Fatalf("落库应 CANCELLED")
	}
	// 支付单关闭：直查上游支付状态与订单支付台账；同时取消声明后收银台凭据端点必须拒绝下发 pay_token（OR14）。
	upstreamStatus, ledgerStatus, err := obs.PaymentStatusesByNo(ctx, of.OrderID, of.PaymentNo)
	if err != nil {
		t.Fatalf("取消后查支付状态: %v", err)
	}
	if upstreamStatus != "CLOSED" || ledgerStatus != "CLOSED" {
		t.Fatalf("取消后支付单应 CLOSED: upstream=%s ledger=%s", upstreamStatus, ledgerStatus)
	}
	afterCancel, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/payments/" + of.PaymentNo, BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("取消后收银台凭据读取: %v", err)
	}
	testkit.ExpectError(t, afterCancel, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	latestAfterCancel, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/orders/" + of.OrderID + "/payments/latest", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("取消后 payments/latest: %v", err)
	}
	testkit.ExpectStatus(t, latestAfterCancel, http.StatusOK)
	testkit.ExpectNoStore(t, latestAfterCancel)
	var latestView struct {
		Status string `json:"status"`
	}
	testkit.DecodeJSON(t, latestAfterCancel, &latestView)
	if latestView.Status != "CLOSED" {
		t.Fatalf("payments/latest 状态应 CLOSED: %s", latestView.Status)
	}
	var latestMap map[string]any
	testkit.DecodeJSON(t, latestAfterCancel, &latestMap)
	if _, leaked := latestMap["pay_token"]; leaked {
		t.Fatalf("payments/latest 不得下发 pay_token")
	}
	// 合同作废。
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	if cv.Status != "voided" {
		t.Fatalf("取消后合同应 voided, got %s", cv.Status)
	}
	outboxEvents, err := obs.OutboxEventsByType(ctx, of.OrderID, "OrderCancelledNotified")
	if err != nil || len(outboxEvents) != 1 {
		t.Fatalf("取消通知事件应恰 1 条 OrderCancelledNotified: got=%d err=%v", len(outboxEvents), err)
	}
	// #30 单一投递：客户 + 绑定销售各恰 1 条（ref_id=order_id），不产生重复 inbox。
	if _, err := testkit.WaitInbox(ctx, kit, cust, "#30", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#30 未到客户 inbox: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#30", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#30 未到绑定销售 inbox: %v", err)
	}
	assertInboxCount(t, ctx, cust, "#30", of.OrderID, 1)
	assertInboxCount(t, ctx, fx.SalesA, "#30", of.OrderID, 1)
}

// assertInboxCount 断言某 Actor 的 type+ref_id inbox 恰 n 条（单一投递/不重复）。
func assertInboxCount(t *testing.T, ctx context.Context, actor *testkit.Actor, typeID, refID string, n int) {
	t.Helper()
	items, _, err := testkit.ListNotifications(ctx, actor, typeID, "", 100)
	if err != nil {
		t.Fatalf("inbox 列表: %v", err)
	}
	count := 0
	for _, it := range items {
		if it.Type == typeID && it.RefID != nil && *it.RefID == refID {
			count++
		}
	}
	if count != n {
		t.Fatalf("%s ref=%s inbox 计数 = %d, want %d", typeID, refID, count, n)
	}
}

// TestJourney_SignatureNegatives 签章归属/hash/verified=false/重复签章不重复通知（CT3/CT8）。
func TestJourney_SignatureNegatives(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}

	// 他人证书 → 403 + 审计 cert_owner_mismatch。审计按 L20 资源串 order:<order_id> 精确归因到本轮订单
	//（只靠 service/action/result 会被历史轮次的行满足，纪律 3）。
	otherSig, err := testkit.ContractSign(cust.RSAKey, cv.DocumentHash)
	if err != nil {
		t.Fatalf("构造归属测试签名: %v", err)
	}
	resp, err := of.SignContractWithSig(ctx, fx.CustomerB.CertID, cv.DocumentHash, otherSig)
	if err != nil {
		t.Fatalf("他人证书签章: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
	if _, err := kit.WaitAuditLog(ctx, "sign_contract cert_owner_mismatch", of.OrderID, map[string]string{
		"service": "ca-svc", "action": "sign_contract", "result": "cert_owner_mismatch",
		"resource": "order:" + of.OrderID,
	}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("cert_owner_mismatch 审计未命中: %v", err)
	}

	// hash 不符 → 400 + 审计 sign_contract hash_mismatch。
	wrongHash := "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	wrongSig, err := testkit.ContractSign(cust.RSAKey, wrongHash)
	if err != nil {
		t.Fatalf("构造 hash 测试签名: %v", err)
	}
	resp, err = of.SignContractWithSig(ctx, cust.CertID, wrongHash, wrongSig)
	if err != nil {
		t.Fatalf("hash 不符签章: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	if _, err := kit.WaitAuditLog(ctx, "sign_contract hash_mismatch", of.OrderID, map[string]string{
		"service": "ca-svc", "action": "sign_contract", "result": "hash_mismatch",
		"resource": "order:" + of.OrderID,
	}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("hash_mismatch 审计未命中: %v", err)
	}

	// verified=false：本人证书 + 正确 hash + 错误密钥签名 → 200 verified=false + reason_code，
	// 不写 contract_signed_at、不发 #6。
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成错误签名密钥: %v", err)
	}
	badKeySig, err := testkit.ContractSign(otherKey, cv.DocumentHash)
	if err != nil {
		t.Fatalf("构造 verified=false 签名: %v", err)
	}
	resp, err = of.SignContractWithSig(ctx, cust.CertID, cv.DocumentHash, badKeySig)
	if err != nil {
		t.Fatalf("verified=false 签章: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var vf struct {
		Verified   bool   `json:"verified"`
		ReasonCode string `json:"reason_code"`
	}
	testkit.DecodeJSON(t, resp, &vf)
	if vf.Verified || vf.ReasonCode == "" {
		t.Fatalf("应 verified=false 且带 reason_code: %+v", vf)
	}
	row, foundRow, oerr := obs.OrderByID(ctx, of.OrderID)
	if oerr != nil || !foundRow {
		t.Fatalf("读签章失败后订单行: %v found=%v", oerr, foundRow)
	}
	if row.ContractSignedAt != nil {
		t.Fatalf("verified=false 不应写 contract_signed_at")
	}
	if events, err := obs.OutboxEventsByType(ctx, of.OrderID, "ContractSigned"); err != nil || len(events) != 0 {
		t.Fatalf("verified=false 不应写 #6 Outbox: count=%d err=%v", len(events), err)
	}

	// 正确签章 → verified:true，#6 发绑定销售。
	resp, err = of.SignContract(ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("正确签章: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var signedOK struct {
		Verified bool `json:"verified"`
	}
	testkit.DecodeJSON(t, resp, &signedOK)
	if !signedOK.Verified {
		t.Fatalf("正确签章 verified 应为 true, trace=%s", resp.RequestTraceID)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#6", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#6 未到绑定销售: %v", err)
	}
	// 重复签章幂等 → Outbox 不新增且 inbox 不重复。
	resp, err = of.SignContract(ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("重复签章: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	events, err := obs.OutboxEventsByType(ctx, of.OrderID, "ContractSigned")
	if err != nil || len(events) != 1 {
		t.Fatalf("重复签章后 #6 Outbox 仍应恰 1 条: count=%d err=%v", len(events), err)
	}
	assertInboxCount(t, ctx, fx.SalesA, "#6", of.OrderID, 1)
}

// TestJourney_OrderStateMachine 非法迁移 409（≥3 类）、写端点变更后快照、三 GET no-store。
func TestJourney_OrderStateMachine(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	// 推进到 SOURCING（签章 + 定金）。
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	if signResp, err := of.SignContract(ctx, cust.CertID, cv.DocumentHash); err != nil {
		t.Fatalf("签章: %v", err)
	} else {
		testkit.ExpectStatus(t, signResp, http.StatusOK)
	}
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("未到 SOURCING: %v", err)
	}
	rowBefore, foundBefore, oerrBefore := obs.OrderByID(ctx, of.OrderID)
	if oerrBefore != nil || !foundBefore {
		t.Fatalf("读 SOURCING 订单行: %v found=%v", oerrBefore, foundBefore)
	}

	// 写端点变更后快照：assignment（SOURCING 在指派窗口内）→ 200 详情快照。
	assignBody, _ := json.Marshal(map[string]string{"inspector_id": fx.Inspector.UserID})
	assignResp, err := s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/orders/" + of.OrderID + "/assignment", Body: assignBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID,
	})
	if err != nil {
		t.Fatalf("指派: %v", err)
	}
	testkit.ExpectStatus(t, assignResp, http.StatusOK)
	var assignSnap map[string]any
	testkit.DecodeJSON(t, assignResp, &assignSnap)
	assertOrderSnapshotKeys(t, assignSnap, of.OrderID, "SOURCING")
	rowAfter, foundAfter, oerrAfter := obs.OrderByID(ctx, of.OrderID)
	if oerrAfter != nil || !foundAfter {
		t.Fatalf("读指派后订单行: %v found=%v", oerrAfter, foundAfter)
	}
	if rowAfter.Version <= rowBefore.Version {
		t.Fatalf("指派后 version 应递增: before=%d after=%d", rowBefore.Version, rowAfter.Version)
	}
	if rowAfter.InspectorID == nil || *rowAfter.InspectorID != fx.Inspector.UserID {
		t.Fatalf("指派后 inspector_id 应落库")
	}

	// 三类非法迁移 → 409。须在指派之后发起：StartProduction / AddProgress 先经 inspectorOrder
	// （order-svc fulfillment/service.go：未指派 inspector 即 409，早于状态检查），指派前调用得到的 409
	// 只能归因于「未指派」，证明不了状态机。指派后 inspector 身份校验通过，409 只能来自状态守卫。
	// （已签章订单再签章是 CR5 幂等重放返回 200，不作非法迁移例。）
	// ① SOURCING 追加进度（需 IN_PRODUCTION）→ 409。
	progBody, _ := json.Marshal(map[string]any{"stage_name": "e2e", "percent": 10})
	progResp, err := fx.Inspector.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/progress", Body: progBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID,
	})
	if err != nil {
		t.Fatalf("非法进度: %v", err)
	}
	testkit.ExpectError(t, progResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	// ② SOURCING 开始生产（需 SUPPLIER_SELECTED）→ 409。
	prodResp, err := fx.Inspector.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/production", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("非法生产: %v", err)
	}
	testkit.ExpectError(t, prodResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	// ③ SOURCING 客户验收（需 SHIPPED）→ 409。
	accResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/acceptance", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("非法验收: %v", err)
	}
	testkit.ExpectError(t, accResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	// 非法迁移无副作用：状态仍 SOURCING、version 与指派后相同（动作前后差值）。
	rowRejected, foundRejected, oerrRejected := obs.OrderByID(ctx, of.OrderID)
	if oerrRejected != nil || !foundRejected {
		t.Fatalf("读非法迁移后订单行: %v found=%v", oerrRejected, foundRejected)
	}
	if rowRejected.Status != "SOURCING" || rowRejected.Version != rowAfter.Version {
		t.Fatalf("非法迁移不得改变订单: status=%s version=%d, want SOURCING/%d", rowRejected.Status, rowRejected.Version, rowAfter.Version)
	}

	// 三 GET no-store：先断言 200，再验头——错误响应也可能带 no-store，只验头不能证明是目标端点的响应。
	detailResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/orders/" + of.OrderID, BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("订单详情: %v", err)
	}
	testkit.ExpectStatus(t, detailResp, http.StatusOK)
	testkit.ExpectNoStore(t, detailResp)
	payResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/payments/" + of.PaymentNo, BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("收银台: %v", err)
	}
	testkit.ExpectStatus(t, payResp, http.StatusOK)
	testkit.ExpectNoStore(t, payResp)
	latestResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/orders/" + of.OrderID + "/payments/latest", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	testkit.ExpectStatus(t, latestResp, http.StatusOK)
	testkit.ExpectNoStore(t, latestResp)

	// 取消写端点快照（另一订单 PENDING 取消）。
	of2, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery2 "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单2: %v", err)
	}
	cancelResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of2.OrderID + "/cancel", BusinessID: of2.OrderID})
	if err != nil {
		t.Fatalf("取消2: %v", err)
	}
	testkit.ExpectStatus(t, cancelResp, http.StatusOK)
	var cancelSnap map[string]any
	testkit.DecodeJSON(t, cancelResp, &cancelSnap)
	assertOrderSnapshotKeys(t, cancelSnap, of2.OrderID, "CANCELLED")
}
