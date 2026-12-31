package resilience

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 9 非破坏性幂等与并发共享底座（03 阶段 9）。全部经真实外部入口；副作用断言经只读观察账号。
// 齐射纪律：起跑前 WaitBucketRecovery 等令牌桶回满（该等待 ≥2s 同时让本地全局/账号桶自然回满），
// FireSalvo start channel 同步起跑，并发度 ≤ 对应 burst（单客户 ≤6、全局 ≤15）；齐射后按稳态速率冷却。
// goroutine 内不调 require/Fatal——错误经切片回主 goroutine 断言。

// rsSetup 是单个用例的底座句柄。身份按需创建（避免每用例重建完整 fixture 的注册开销）。
type rsSetup struct {
	kit       *testkit.Kit
	ctx       context.Context
	obs       *testkit.Observers
	f         *testkit.Factory
	bootstrap *testkit.Actor
	admin     *testkit.Actor
	region    map[int]string
	quality   map[int]string
	// roundSales / roundSuppliers 是本用例创建的在岗销售与在岗供应商，轮末统一置 disabled
	// （纪律 3：不删数据，只经真实外部入口置状态），避免跨轮累积占满语言位、推高寻源邀约与通知扇出。
	roundSales     []string
	roundSuppliers []string
}

func newSetup(t *testing.T) *rsSetup {
	t.Helper()
	kit := testkit.New(t)
	ctx := context.Background()
	obs, err := testkit.OpenObservers(kit)
	if err != nil {
		t.Fatalf("打开只读观察账号（resilience 必需，先跑 e2e-bootstrap 并导出 DSN）: %v", err)
	}
	t.Cleanup(func() { obs.Close() })
	if err := obs.CheckReadOnly(ctx); err != nil {
		t.Fatalf("只读账号权限自检: %v", err)
	}
	f, err := testkit.NewFactoryForKit(kit)
	if err != nil {
		t.Fatalf("随机工厂: %v", err)
	}
	bootstrap, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员: %v", err)
	}
	admin, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "admin", "rsadmin", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("本轮 admin: %v", err)
	}
	region, quality, err := obs.ProductCoefficients(ctx)
	if err != nil {
		t.Fatalf("读系数种子: %v", err)
	}
	s := &rsSetup{kit: kit, ctx: ctx, obs: obs, f: f, bootstrap: bootstrap, admin: admin, region: region, quality: quality}
	// 轮末把本用例创建的在岗销售/供应商置 disabled；失败只记日志，不把已通过用例判红（纪律 7）。
	t.Cleanup(s.disableRoundSalesAndSuppliers)
	return s
}

// waitRetryAfter 按响应头 Retry-After 有界等待（缺头或非法时取 1s，上限 30s）；ctx 取消即返回。
// 限流 429 仍按纪律 2 计入非预期计数（不获豁免），本函数只避免在桶未恢复时密集重试加剧 429。
func waitRetryAfter(ctx context.Context, resp *testkit.RawResponse) {
	wait := time.Second
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 && secs <= 30 {
			wait = time.Duration(secs) * time.Second
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

// disableRoundSalesAndSuppliers 轮末收尾：销售经 POST /admin/employees/{id}/status、供应商经
// POST /admin/suppliers/{id}/status 置 disabled（均为覆盖语义的真实外部入口）。
func (s *rsSetup) disableRoundSalesAndSuppliers() {
	if len(s.roundSales) == 0 && len(s.roundSuppliers) == 0 {
		return
	}
	ctx := context.Background()
	body, _ := json.Marshal(map[string]string{"status": "disabled"})
	disabled, total := 0, 0
	disable := func(path, id string) {
		total++
		resp, err := s.bootstrap.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: path + id + "/status", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id,
		})
		switch {
		case err != nil:
			s.kit.T.Logf("轮末禁用本轮销售/供应商 %s 失败（请求错误）：%v", id, err)
		case resp.Status != http.StatusOK && resp.Status != http.StatusNoContent:
			s.kit.T.Logf("轮末禁用本轮销售/供应商 %s 未成功：status=%d", id, resp.Status)
		default:
			disabled++
		}
	}
	for _, id := range s.roundSales {
		disable("/api/v1/admin/employees/", id)
	}
	for _, id := range s.roundSuppliers {
		disable("/api/v1/admin/suppliers/", id)
	}
	s.kit.T.Logf("轮末禁用本轮销售/供应商 %d/%d", disabled, total)
}

// customer 注册并登录一个客户（显式绑定给定销售；salesEmployeeNo 空则不绑定）。
func (s *rsSetup) customer(t *testing.T, label, salesEmployeeNo string) *testkit.Actor {
	t.Helper()
	a, _, err := testkit.RegisterCustomer(s.ctx, s.kit, s.f, label, testkit.IdentitySpec{}, salesEmployeeNo)
	if err != nil {
		t.Fatalf("注册客户 %s: %v", label, err)
	}
	return a
}

// sales 创建一个本轮销售员工（轮末随 disableRoundSalesAndSuppliers 置 disabled）。
func (s *rsSetup) sales(t *testing.T, label string) *testkit.Actor {
	t.Helper()
	a, err := testkit.CreateEmployee(s.ctx, s.kit, s.bootstrap, s.f, "sales", label, testkit.IdentitySpec{Language: "zh"})
	if err != nil {
		t.Fatalf("创建销售 %s: %v", label, err)
	}
	s.roundSales = append(s.roundSales, a.UserID)
	return a
}

// supplier 建一个在岗供应商并登记轮末收尾（SetupSupplier：注册 → 审核通过 → 标签）。
func (s *rsSetup) supplier(t *testing.T, label string, tags []testkit.Tag) *testkit.Actor {
	t.Helper()
	a, err := testkit.SetupSupplier(s.ctx, s.kit, s.bootstrap, s.f, label, testkit.IdentitySpec{}, tags)
	if err != nil {
		t.Fatalf("建在岗供应商 %s: %v", label, err)
	}
	s.roundSuppliers = append(s.roundSuppliers, a.UserID)
	return a
}

// newProduct 建一个上架产品（单 SKU，bone-china）。
func (s *rsSetup) newProduct(t *testing.T, basePrice string, moq int) *testkit.ProductFlow {
	t.Helper()
	pf, err := testkit.CreateProductFlow(s.ctx, s.kit, s.admin, s.f, testkit.ProductSpec{
		Category: "bone-china", Pattern: "rs-" + s.f.ClientMsgID(),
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

// itemsFor 按客户区域 + 质量等级独立重算 snapshot_price（禁 float64）。
func (s *rsSetup) itemsFor(t *testing.T, pf *testkit.ProductFlow, customerRegion, quality, qty int) []testkit.OrderItemInput {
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

// supplierTags 经 admin 详情同步回读供应商标签（user-svc 权威，避免 sourcing 副本异步竞态）。
func (s *rsSetup) supplierTags(t *testing.T, supplierID string) []testkit.Tag {
	t.Helper()
	resp, err := s.admin.Do(s.ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/suppliers/" + supplierID, BusinessID: supplierID})
	if err != nil {
		t.Fatalf("供应商详情: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var v struct {
		Tags []testkit.Tag `json:"tags"`
	}
	testkit.DecodeJSON(t, resp, &v)
	return v.Tags
}

// challenge 取注册/补发 challenge nonce（nonce_id, nonce）。
func (s *rsSetup) challenge(t *testing.T) (string, string) {
	t.Helper()
	resp, err := s.kit.HTTP.Do(s.ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/auth/challenge"})
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var ch struct {
		NonceID string `json:"nonce_id"`
		Nonce   string `json:"nonce"`
	}
	testkit.DecodeJSON(t, resp, &ch)
	if ch.NonceID == "" || ch.Nonce == "" {
		t.Fatalf("challenge 缺 nonce_id/nonce")
	}
	return ch.NonceID, ch.Nonce
}

// couponAvailable 判断客户可用券列表是否含指定 coupon_id。
func (s *rsSetup) couponAvailable(t *testing.T, cust *testkit.Actor, couponID string) bool {
	t.Helper()
	resp, err := cust.Do(s.ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/coupons/available"})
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

// issueCoupon 建券模板（admin，bone-china 适用）并定向发放给指定客户，返回 coupon_instance_id。
func (s *rsSetup) issueCoupon(t *testing.T, cust *testkit.Actor) string {
	t.Helper()
	now := time.Now().UTC()
	tplBody, _ := json.Marshal(map[string]any{
		"name": "e2e-rs-tpl-" + s.f.ClientMsgID(), "discount_rate": "0.5",
		"category_scope": []string{"bone-china"},
		"valid_from":     now.Add(-time.Hour).Format(time.RFC3339),
		"valid_to":       now.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope":   "all_customer",
	})
	tplResp, err := s.admin.Do(s.ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: tplBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("建券模板: %v", err)
	}
	testkit.ExpectStatus(t, tplResp, http.StatusOK)
	var tpl struct {
		ID string `json:"id"`
	}
	testkit.DecodeJSON(t, tplResp, &tpl)
	issueBody, _ := json.Marshal(map[string]any{"template_id": tpl.ID, "customer_ids": []string{cust.UserID}})
	issueResp, err := s.admin.Do(s.ctx, testkit.RequestSpec{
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
		t.Fatalf("发券应 1 张: %v", issued.CouponIDs)
	}
	return issued.CouponIDs[0]
}

// signedOrder 下单（PENDING）→ 取合同 → 真实客户签章（200 verified），返回 OrderFlow（含 pay_token）。
func (s *rsSetup) signedOrder(t *testing.T, cust *testkit.Actor, pf *testkit.ProductFlow, couponID *string) *testkit.OrderFlow {
	t.Helper()
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(s.ctx, s.kit, cust, items, couponID, nil, "e2e rs order "+s.kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	cv, err := of.GetContract(s.ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	signResp, err := of.SignContract(s.ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	return of
}

// waitDepositPaid 有界等待定金 SUCCESS 并推进订单（离开 PENDING）。仍 PENDING 时发 confirm 重试
// FAILED / 驱动 SUCCESS（PAY16）；推进后 confirm 经 order-svc 门禁返回 409 属正常，轮询复查状态即可。
func (s *rsSetup) waitDepositPaid(ctx context.Context, of *testkit.OrderFlow) error {
	return s.kit.Eventually(ctx, "定金 SUCCESS 推进", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		row, found, err := s.obs.OrderByID(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		if found && row.Status != "PENDING" && row.Status != "CANCELLED" {
			return true, "status=" + row.Status, nil
		}
		r, err := of.CashierConfirm(ctx, of.PaymentNo, of.PayTokenValue())
		if err != nil {
			return false, "", err
		}
		if r.Status == http.StatusTooManyRequests {
			// 限流：按 Retry-After 有界等待后再轮询（429 仍按纪律 2 计入非预期计数，不获豁免）。
			waitRetryAfter(ctx, r)
			return false, "confirm 429", nil
		}
		return false, "confirm status=" + strconv.Itoa(r.Status), nil
	})
}

// waitDepositTxnSuccess 有界等待上游定金支付单 SUCCESS（**不要求订单离开 PENDING**）。
// 未签章订单恒 PENDING（签章是 CR5 推进的前置），故「先付款后签章」场景只能以支付单状态为准。
// FAILED 同 seq 有界重试（PAY16）；429 按 Retry-After 等待（仍按纪律 2 计入非预期计数）。
func (s *rsSetup) waitDepositTxnSuccess(ctx context.Context, of *testkit.OrderFlow) error {
	return s.kit.Eventually(ctx, "定金支付单 SUCCESS", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		txns, err := s.obs.TransactionsByOrder(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		if len(txns) == 1 && txns[0].Status == "SUCCESS" {
			return true, "txn SUCCESS", nil
		}
		r, err := of.CashierConfirm(ctx, of.PaymentNo, of.PayTokenValue())
		if err != nil {
			return false, "", err
		}
		if r.Status == http.StatusTooManyRequests {
			waitRetryAfter(ctx, r)
			return false, "confirm 429", nil
		}
		return false, "confirm status=" + strconv.Itoa(r.Status) + " txns=" + strconv.Itoa(len(txns)), nil
	})
}

// confirmUntilSuccess 对指定 payment_no + pay_token 的明确 FAILED 有界重试至 SUCCESS（PAY16，90%/10% 随机）。
// 429 按 Retry-After 等待重试；其它非 200 / 非 SUCCESS/FAILED 状态即失败。不宣称数学确定性。
func (s *rsSetup) confirmUntilSuccess(ctx context.Context, cust *testkit.Actor, orderID, paymentNo, payToken string) error {
	body, _ := json.Marshal(map[string]string{"pay_token": payToken})
	deadline := time.Now().Add(2 * time.Minute)
	for attempt := 0; attempt < 20; attempt++ {
		if time.Now().After(deadline) {
			return fmt.Errorf("confirm 重试超预算")
		}
		resp, err := cust.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/cashier/" + paymentNo + "/confirm",
			Body: body, Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: orderID,
		})
		if err != nil {
			return err
		}
		if resp.Status == http.StatusTooManyRequests {
			waitRetryAfter(ctx, resp)
			continue
		}
		if resp.Status != http.StatusOK {
			return fmt.Errorf("confirm: %w", testkit.CheckStatus(resp, http.StatusOK))
		}
		var out struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			return err
		}
		switch out.Status {
		case "SUCCESS":
			return nil
		case "FAILED":
			continue
		default:
			return fmt.Errorf("confirm 非 SUCCESS/FAILED: %q", out.Status)
		}
	}
	return fmt.Errorf("confirm 20 次仍 FAILED")
}

// retryCreateUntilReady 以同一 Idempotency-Key + 同一请求体有界重试下单至就绪 200（CR4/OR16：
// 并发败者编排撞在飞占位返回非 200，客户同键重试即幂等续跑）。仅 409（在飞占位）与 429（限流）
// 属可续跑状态；其余确定性失败立即上抛，避免 5xx / 400 被重试掩盖。预算内始终非 200 即 Fatal。
func (s *rsSetup) retryCreateUntilReady(t *testing.T, cust *testkit.Actor, items []testkit.OrderItemInput, addr, key string) *testkit.RawResponse {
	t.Helper()
	var ready *testkit.RawResponse
	err := s.kit.Eventually(s.ctx, "同键续跑至就绪", key, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		r, err := testkit.CreateOrderRaw(s.ctx, cust, items, nil, nil, addr, key)
		if err != nil {
			return false, "", err
		}
		if r.Status == http.StatusOK {
			ready = r
			return true, "ready", nil
		}
		if r.Status == http.StatusConflict || r.Status == http.StatusTooManyRequests {
			return false, "status=" + strconv.Itoa(r.Status), nil
		}
		return false, "", fmt.Errorf("同键续跑遇到非 409/429 的确定性失败: status=%d body=%s", r.Status, testkit.TruncateBody(r.Body))
	})
	if err != nil {
		t.Fatalf("同键续跑未就绪: %v", err)
	}
	return ready
}

// fireSalvoOnly 仅执行账号桶恢复与齐射，供已由同 commit 确定性集成竞态证据承接的场景使用。
func (s *rsSetup) fireSalvoOnly(t *testing.T, actor *testkit.Actor, what string, n int, fire func(context.Context, int) (*testkit.RawResponse, error)) []*testkit.RawResponse {
	t.Helper()
	if actor == nil {
		t.Fatalf("齐射 %s 须指定实际请求账号以恢复角色桶", what)
	}
	if err := actor.WaitBucketRecovery(s.ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/categories"}); err != nil {
		t.Fatalf("齐射前等账号角色桶恢复: %v", err)
	}
	results, errs := testkit.FireSalvoHTTP(s.ctx, n, fire)
	for i, r := range results {
		if errs[i] != nil {
			t.Fatalf("齐射 %s[%d] transport 错误: %v", what, i, errs[i])
		}
		if r == nil || r.RequestTraceID == "" {
			t.Fatalf("齐射 %s[%d] 缺请求 trace ID", what, i)
		}
	}
	return results
}

// fireSalvo 起跑前等桶恢复 → FireSalvo 齐射 n 个请求 → 断言服务端 span 重叠，返回各请求原始响应。
func (s *rsSetup) fireSalvo(t *testing.T, actor *testkit.Actor, what, businessID, service string, n int, fire func(context.Context, int) (*testkit.RawResponse, error)) []*testkit.RawResponse {
	t.Helper()
	return s.fireSalvoOperation(t, actor, what, businessID, service, "", n, fire)
}

// fireSalvoOperation 可额外按 operation 精确筛选 span，防止拿上游 HTTP 请求代替目标 RPC 的竞态证据。
// fire 返回的响应即使非 2xx 也保留 trace 供重叠判定；transport 错误（resp==nil）即 Fatal。
func (s *rsSetup) fireSalvoOperation(t *testing.T, actor *testkit.Actor, what, businessID, service, operation string, n int, fire func(context.Context, int) (*testkit.RawResponse, error)) []*testkit.RawResponse {
	t.Helper()
	probe := testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/categories"}
	if actor == nil {
		t.Fatalf("齐射 %s 须指定实际请求账号以恢复角色桶", what)
	}
	if err := actor.WaitBucketRecovery(s.ctx, probe); err != nil {
		t.Fatalf("齐射前等账号角色桶恢复: %v", err)
	}
	results, errs := testkit.FireSalvoHTTP(s.ctx, n, fire)
	traces := make([]string, 0, n)
	for i, r := range results {
		if errs[i] != nil {
			t.Fatalf("齐射 %s[%d] transport 错误: %v", what, i, errs[i])
		}
		if r == nil || r.RequestTraceID == "" {
			t.Fatalf("齐射 %s[%d] 缺请求 trace ID", what, i)
		}
		traces = append(traces, r.RequestTraceID)
	}
	var err error
	if operation == "" {
		_, err = s.kit.WaitSalvoOverlap(s.ctx, what, businessID, traces, service, testkit.AsyncConvergeBudget)
	} else {
		_, err = s.kit.WaitSalvoOverlapOperation(s.ctx, what, businessID, traces, service, operation, testkit.AsyncConvergeBudget)
	}
	if err != nil {
		t.Fatalf("齐射 %s 服务端重叠证据: %v", what, err)
	}
	return results
}

// expectNoAuditForReplay 先等重放之后的正向审计 marker 到 ES，再断言重放 trace 无审计。
// 这样「没有发生」有后续正向 marker 佐证，不依赖固定 sleep 或审计导出时延猜测。
func (s *rsSetup) expectNoAuditForReplay(t *testing.T, businessID string, replay, positive *testkit.RawResponse) {
	t.Helper()
	if replay == nil || replay.RequestTraceID == "" || positive == nil || positive.RequestTraceID == "" {
		t.Fatalf("审计重放对照缺请求 trace ID")
	}
	since := time.Now().Add(-10 * time.Minute)
	if _, err := s.kit.WaitAuditLog(s.ctx, "同值重放后的正向审计 marker", businessID, map[string]string{
		"trace_id": positive.RequestTraceID,
	}, since, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("正向审计 marker 未到: %v", err)
	}
	// 正向 marker 已到说明 filebeat 已推进到该时点；再留一个固定有界窗口，
	// 覆盖 replay 审计行晚于 positive 到达的乱序可能（不无限等待、不用固定长 sleep 代替判据）。
	select {
	case <-s.ctx.Done():
	case <-time.After(2 * time.Second):
	}
	docs, err := s.kit.ESAuditSearch(s.ctx, map[string]string{"trace_id": replay.RequestTraceID}, since, 100)
	if err != nil {
		t.Fatalf("检索重放审计: %v", err)
	}
	if len(docs) != 0 {
		t.Fatalf("同值重放不得写审计: replay_trace_docs=%d", len(docs))
	}
}
