package contract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 共享 setup 与请求 helper。全部经真实外部入口（gateway / WS / 预签名 URL / Mailpit），
// 只读断言经只读观察账号；不 import services/*/internal、不写业务表（总述 §4.2）。

// 六角色词汇（外部 JWT role claim 的取值；黑盒套件不 import 生产 pkg，故在本包单点定义）。
const (
	roleCustomer    = "customer"
	roleSales       = "sales"
	roleInspector   = "inspector"
	roleAdmin       = "admin"
	roleSeniorAdmin = "senior_admin"
	roleSupplier    = "supplier"
)

// rolePublic / roleLoggedIn 是 §九 角色列的两个非枚举取值。
const (
	rolePublic   = "公"
	roleLoggedIn = "登录"
)

// contractSetup 是一轮契约测试的共享底座：身份 fixture + 只读观察账号 + 本轮业务资源。
type contractSetup struct {
	kit   *testkit.Kit
	ctx   context.Context
	obs   *testkit.Observers
	fx    *testkit.IdentityFixture
	f     *testkit.Factory
	admin *testkit.Actor

	region  map[int]string
	quality map[int]string

	// biz429 非空时，本 setup 的请求声明为 E10①/② 业务 429 契约用例（只重分类非 gateway 限流的 429，
	// 不跳过两层限速）。仅 TestContract_HorizontalE10 设置。
	biz429 *testkit.Business429Case

	res resources
}

// resources 是本轮经真实外部入口建立的业务资源（供各 operation 的功能用例与归属用例复用）。
type resources struct {
	product *testkit.ProductFlow // on_sale，bone-china 单 SKU
	draft   *testkit.ProductFlow // 非在售（下单负向 / 删除用）

	couponTplID string // 可删除的券模板
	couponID    string // 发给 CustomerA 的券实例

	orderA *testkit.OrderFlow // CustomerA PENDING（prepared_at 非空）
	orderB *testkit.OrderFlow // CustomerB PENDING（跨归属对照）

	orderCancel    *testkit.OrderFlow // 专供取消用例（一次性）
	orderLifecycle *testkit.OrderFlow // 支付生命周期用例专用（关单→重开→付款）

	sourcingOf2 *testkit.OrderFlow // 第二张寻源订单（负向帧断言的正向标记用）
	sourcingID2 string

	sourcingOf *testkit.OrderFlow // CustomerA 已定金+签章 → SOURCING
	sourcingID string
	// sourcingVersions 记录创建、签章、CONFIRMED、SOURCING 各节点的 version，供逐段严格递增断言。
	sourcingVersions map[string]map[string]int

	galleryKey string // 产品 gallery 回流对象键（公开读）

	convID  string // CustomerA ↔ SalesA 会话
	notifID string // CustomerA 的一条 inbox 通知

	// 一次性身份：破坏性端点（登出/改密/重置口令/补发吊销/员工编辑禁用/供应商审核）作用对象，
	// 不动 fixture 的共享身份（纪律 3）。
	dispCustomer  *testkit.Actor // 登出 / 改密 / 补发 / 吊销
	dispCustomer2 *testkit.Actor // 自助密码重置
	dispEmployee  *testkit.Actor // 员工编辑 / 禁用 / 重置口令
	dispSupplier  *testkit.Actor // 供应商编辑 / 状态 / 标签
	pendingSup    *pendingSupplier
}

// pendingSupplier 是待审核供应商（approve/reject 的成功分支前置）。
type pendingSupplier struct {
	userID   string
	email    string
	password string
}

// setupContract 建完整底座 + 本轮业务资源（需要产品/订单/券/媒体/会话的用例）。
func setupContract(t *testing.T) *contractSetup {
	t.Helper()
	s := setupLight(t)
	s.buildResources(t)
	return s
}

// setupLight 只建身份 fixture 与只读观察账号，不建业务资源。
// 只需身份（角色门禁 / CSP / 审计查询 / WS 上限 / 诱签面）的用例用它，避免重复建产品与订单。
func setupLight(t *testing.T) *contractSetup {
	t.Helper()
	kit := testkit.New(t)
	ctx := context.Background()
	fx, err := testkit.BuildIdentityFixture(kit)
	if err != nil {
		t.Fatalf("构建身份 fixture: %v", err)
	}
	obs, err := testkit.OpenObservers(kit)
	if err != nil {
		t.Fatalf("打开只读观察账号（contract 的副作用断言必需，先跑 e2e-bootstrap 并导出 DSN）: %v", err)
	}
	t.Cleanup(func() { obs.Close() })
	if err := obs.CheckReadOnly(ctx); err != nil {
		t.Fatalf("只读账号权限自检: %v", err)
	}
	f, err := testkit.NewFactoryForKit(kit)
	if err != nil {
		t.Fatalf("随机工厂: %v", err)
	}
	region, quality, err := obs.ProductCoefficients(ctx)
	if err != nil {
		t.Fatalf("读系数种子: %v", err)
	}
	return &contractSetup{
		kit: kit, ctx: ctx, obs: obs, fx: fx, f: f, admin: fx.Admin,
		region: region, quality: quality,
	}
}

// ensureDisposable 懒建两枚一次性客户（登出/改密/补发/吊销等破坏性端点作用对象）。
func (s *contractSetup) ensureDisposable(t *testing.T) {
	t.Helper()
	if s.res.dispCustomer != nil {
		return
	}
	var err error
	if s.res.dispCustomer, _, err = testkit.RegisterCustomer(s.ctx, s.kit, s.f, "ctdisp", testkit.IdentitySpec{}, s.fx.SalesA.EmployeeNo); err != nil {
		t.Fatalf("一次性客户: %v", err)
	}
	if s.res.dispCustomer2, _, err = testkit.RegisterCustomer(s.ctx, s.kit, s.f, "ctdisp2", testkit.IdentitySpec{}, s.fx.SalesA.EmployeeNo); err != nil {
		t.Fatalf("一次性客户 2: %v", err)
	}
}

// buildResources 经真实外部入口建立本轮资源。任一前置失败即 Fatal（不 Skip）。
func (s *contractSetup) buildResources(t *testing.T) {
	t.Helper()
	ctx, kit, fx := s.ctx, s.kit, s.fx

	// 产品：一个上架、一个非在售。
	pf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
		Category: "bone-china", Pattern: "ct-" + s.f.ClientMsgID(),
		Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "100.00", Moq: 1}},
	})
	if err != nil {
		t.Fatalf("创建产品: %v", err)
	}
	if err := testkit.SetProductStatus(ctx, kit, s.admin, pf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架产品: %v", err)
	}
	s.res.product = pf
	draft, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
		Category: "porcelain", Pattern: "ct-draft-" + s.f.ClientMsgID(),
		Skus: []testkit.SkuSpec{{ShapeCode: "cups-mugs", SizeLabel: "8oz", BasePrice: "50.00", Moq: 1}},
	})
	if err != nil {
		t.Fatalf("创建非在售产品: %v", err)
	}
	s.res.draft = draft

	// 产品 gallery 媒体（公开读资产 + 宣传位数据源）。
	mr, err := testkit.UploadMediaOK(ctx, kit, s.admin, "product-media", pf.ProductID, "gallery", "gallery-ok-1.jpg", "image/jpeg")
	if err != nil {
		t.Fatalf("产品 gallery 上传: %v", err)
	}
	s.res.galleryKey = mr.ObjectKey

	// 券模板 + 定向发放给 CustomerA。
	s.res.couponTplID = s.createCouponTemplate(t, "ct-tpl-"+s.f.ClientMsgID())
	s.res.couponID = s.issueCoupon(t, s.res.couponTplID, fx.CustomerA.UserID)

	// 订单：CustomerA / CustomerB 各一张 PENDING；另备一张专供取消。
	s.res.orderA = s.newOrder(t, fx.CustomerA, pf)
	s.res.orderB = s.newOrder(t, fx.CustomerB, pf)
	s.res.orderCancel = s.newOrder(t, fx.CustomerA, pf)

	// 一次性身份。
	s.ensureDisposable(t)
	if s.res.dispEmployee, err = testkit.CreateEmployee(ctx, kit, fx.SeniorAdmin, s.f, roleAdmin, "ctemp", testkit.IdentitySpec{}); err != nil {
		t.Fatalf("一次性员工: %v", err)
	}
	if s.res.dispSupplier, err = testkit.SetupSupplier(ctx, kit, s.admin, s.f, "ctsup", testkit.IdentitySpec{},
		[]testkit.Tag{{Category: "bone-china", QualityStandard: 1}}); err != nil {
		t.Fatalf("一次性供应商: %v", err)
	}
	s.res.pendingSup = s.registerPendingSupplier(t)

	// 会话与通知：CustomerA ↔ SalesA 发一条消息建会话；取一条 inbox 通知。
	s.res.convID = s.createConversation(t)
	s.res.notifID = s.anyNotification(t, fx.CustomerA)
}

// ensureSourcing 建立「已定金+签章 → SOURCING → 寻源单 OPEN + 三家报价」的资源（懒建，只建一次）。
func (s *contractSetup) ensureSourcing(t *testing.T) {
	t.Helper()
	if s.res.sourcingID != "" {
		return
	}
	of, sid := s.buildSourcingOrder(t)
	s.res.sourcingOf, s.res.sourcingID = of, sid
}

// ensureSourcing2 另建一张同构寻源订单（供「仅 inbox 不推帧」负向断言的正向标记）。
func (s *contractSetup) ensureSourcing2(t *testing.T) {
	t.Helper()
	if s.res.sourcingID2 != "" {
		return
	}
	of, sid := s.buildSourcingOrder(t)
	s.res.sourcingOf2, s.res.sourcingID2 = of, sid
}

// buildSourcingOrder 下单 → 签章 → 定金 → SOURCING → 寻源单 OPEN → A/B/C 三家报价。
func (s *contractSetup) buildSourcingOrder(t *testing.T) (*testkit.OrderFlow, string) {
	t.Helper()
	ctx, kit, fx := s.ctx, s.kit, s.fx
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, s.obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("供应商副本同步 %s: %v", sup.UserID, err)
		}
	}
	of := s.newOrder(t, fx.CustomerA, s.res.product)
	initial, found, err := s.obs.OrderByID(ctx, of.OrderID)
	if err != nil || !found {
		t.Fatalf("读订单创建 version: %v found=%t", err, found)
	}
	if s.res.sourcingVersions == nil {
		s.res.sourcingVersions = map[string]map[string]int{}
	}
	s.res.sourcingVersions[of.OrderID] = map[string]int{"created": initial.Version}
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	signResp, err := of.SignContract(ctx, fx.CustomerA.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	signed, found, err := s.obs.OrderByID(ctx, of.OrderID)
	if err != nil || !found {
		t.Fatalf("读签章后 version: %v found=%t", err, found)
	}
	s.res.sourcingVersions[of.OrderID]["signed"] = signed.Version
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	// 主链前两段（CONFIRMED → SOURCING）逐段观测：快速轮询记录中途经过的 CONFIRMED 节点；
	// 两段可能在同一轮询间隔内连续到达，未捕获时由调用方以两个状态时间戳 + version 差值证明两段迁移。
	var sourcing *testkit.OrderRow
	seen := map[string]int{}
	deadline := time.Now().Add(testkit.AsyncConvergeBudget)
	for {
		row, found, err := s.obs.OrderByID(ctx, of.OrderID)
		if err != nil {
			t.Fatalf("轮询订单状态: %v", err)
		}
		if found {
			if _, ok := seen[row.Status]; !ok {
				seen[row.Status] = row.Version
			}
			if row.Status == "SOURCING" {
				sourcing = row
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("订单未到 SOURCING（观测到的状态 %v）", seen)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v, ok := seen["CONFIRMED"]; ok {
		s.res.sourcingVersions[of.OrderID]["confirmed"] = v
	}
	s.res.sourcingVersions[of.OrderID]["sourcing"] = sourcing.Version
	var row *testkit.SourcingRequestRow
	if err := kit.Eventually(ctx, "寻源单生成", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		r, found, err := s.obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		if found {
			row = r
		}
		return found, "", nil
	}); err != nil {
		t.Fatalf("寻源单未生成: %v", err)
	}
	// 三家报价（A/B/C），D 受邀不报价。
	for _, b := range []struct {
		sup    *testkit.Actor
		amount string
		lead   int
	}{
		{fx.SupplierA, "90.00", 10},
		{fx.SupplierB, "85.00", 15},
		{fx.SupplierC, "95.00", 8},
	} {
		body, _ := json.Marshal(map[string]any{"quote_amount": b.amount, "quote_lead_days": b.lead})
		resp, err := b.sup.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/sourcing/" + row.ID + "/bids", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: row.ID,
		})
		if err != nil {
			t.Fatalf("供应商报价: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if b.sup == fx.SupplierA {
			if err := kit.VerifyL18Audit(ctx, "供应商首次报价审计", row.ID, map[string]string{
				"trace_id": resp.RequestTraceID, "service": "sourcing-svc", "action": "submit_bid", "result": "success",
			}, time.Now().Add(-5*time.Minute), "success"); err != nil {
				t.Fatalf("submit_bid 审计未命中: %v", err)
			}
		}
	}
	return of, row.ID
}

func (s *contractSetup) newOrder(t *testing.T, cust *testkit.Actor, pf *testkit.ProductFlow) *testkit.OrderFlow {
	t.Helper()
	items := make([]testkit.OrderItemInput, 0, len(pf.Skus))
	for _, sk := range pf.Skus {
		price, err := testkit.RoundPrice2(sk.BasePrice, s.region[cust.RegionID], s.quality[1])
		if err != nil {
			t.Fatalf("重算 snapshot_price: %v", err)
		}
		items = append(items, testkit.OrderItemInput{SkuID: sk.SKUID, Qty: 1, SnapshotPrice: price})
	}
	of, err := testkit.NewOrderFlow(s.ctx, s.kit, cust, items, nil, nil, "e2e contract delivery "+s.kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	return of
}

func (s *contractSetup) createCouponTemplate(t *testing.T, name string) string {
	t.Helper()
	now := time.Now().UTC()
	body, _ := json.Marshal(map[string]any{
		"name": name, "discount_rate": "0.10",
		"category_scope": []string{"bone-china"},
		"valid_from":     now.Add(-1 * time.Hour).Format(time.RFC3339),
		"valid_to":       now.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope":   "all_customer",
	})
	resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupon-templates", body, "")
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var out struct {
		ID string `json:"id"`
	}
	testkit.DecodeJSON(t, resp, &out)
	if out.ID == "" {
		t.Fatal("券模板响应缺 id")
	}
	return out.ID
}

func (s *contractSetup) issueCoupon(t *testing.T, tplID, customerID string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"template_id": tplID, "customer_ids": []string{customerID}})
	resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupons/issue", body, customerID)
	testkit.ExpectStatus(t, resp, http.StatusOK)
	// §9.2 发券响应（封闭清单）：{issued_count, coupon_ids[]}。
	testkit.ExpectExactKeys(t, mapOf(t, resp), "issued_count", "coupon_ids")
	var out struct {
		IssuedCount int      `json:"issued_count"`
		CouponIDs   []string `json:"coupon_ids"`
	}
	testkit.DecodeJSON(t, resp, &out)
	if out.IssuedCount != len(out.CouponIDs) {
		t.Fatalf("issued_count=%d 与 coupon_ids 长度 %d 不一致", out.IssuedCount, len(out.CouponIDs))
	}
	if len(out.CouponIDs) != 1 {
		t.Fatalf("发券应 1 张, got %d", len(out.CouponIDs))
	}
	return out.CouponIDs[0]
}

// registerPendingSupplier 经真实注册入口建一个待审核供应商（不 approve），供 approve/reject 成功分支。
func (s *contractSetup) registerPendingSupplier(t *testing.T) *pendingSupplier {
	t.Helper()
	ctx, kit, f := s.ctx, s.kit, s.f
	email := strings.ToLower(f.Email("ctpend"))
	password := f.Password()
	if err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPRegistration); err != nil {
		t.Fatalf("待审供应商 OTP 预算: %v", err)
	}
	otpResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/otp/send", map[string]string{"email": email}, "")
	testkit.ExpectStatus(t, otpResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, otpResp)
	if err := kit.Budget.RecordOTPSendCompleted(email); err != nil {
		t.Fatalf("登记 OTP 发送完成: %v", err)
	}
	mail := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	msg, err := mail.WaitForMessage(ctx, kit.RunID, email, "Your verification code", kit.Cfg.AsyncTimeout)
	if err != nil {
		t.Fatalf("待审供应商注册邮件: %v", err)
	}
	code, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatal("注册邮件未含 6 位 OTP")
	}
	chResp := s.doAnon(t, http.MethodGet, "/api/v1/auth/challenge", nil, "")
	testkit.ExpectStatus(t, chResp, http.StatusOK)
	var ch struct {
		NonceID string `json:"nonce_id"`
		Nonce   string `json:"nonce"`
	}
	testkit.DecodeJSON(t, chResp, &ch)
	key, err := testkit.GenerateRSAKey(2048)
	if err != nil {
		t.Fatalf("RSA: %v", err)
	}
	pem, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		t.Fatalf("SPKI PEM: %v", err)
	}
	sig, err := testkit.PoPSign(key, email, pem, ch.Nonce)
	if err != nil {
		t.Fatalf("PoP: %v", err)
	}
	regResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"email": email, "password": password, "name": "E2E Pending " + kit.RunID,
		"country": "CN", "region_id": 1, "language": "zh", "role": roleSupplier,
		"public_key_pem": pem, "code": code, "nonce_id": ch.NonceID, "pop_signature": sig,
	}, "")
	testkit.ExpectStatus(t, regResp, http.StatusCreated)
	var reg struct {
		UserID string `json:"user_id"`
		Status string `json:"status"`
	}
	testkit.DecodeJSON(t, regResp, &reg)
	if reg.UserID == "" || reg.Status != "pending_review" {
		t.Fatalf("待审供应商注册结果不符: %+v", reg)
	}
	kit.RegisterRoundSupplier(reg.UserID) // 本地裸注册路径不经 testkit 登记点；轮末置 disabled
	return &pendingSupplier{userID: reg.UserID, email: email, password: password}
}

// createConversation 由客户发一条真实 WS 消息建立本人唯一会话，返回 conversation_id。
func (s *contractSetup) createConversation(t *testing.T) string {
	t.Helper()
	ctx, kit, fx := s.ctx, s.kit, s.fx
	ws, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS 建连: %v", err)
	}
	defer func() { _ = ws.Close() }()
	msgID := s.f.ClientMsgID()
	text := "contract probe " + kit.RunID
	if err := ws.Send(ctx, "send_message", map[string]any{
		"client_msg_id": msgID, "kind": "text", "payload": text,
	}); err != nil {
		t.Fatalf("发消息: %v", err)
	}
	var ack testkit.SendAckFrame
	if err := ws.ReadType(ctx, "send_ack", &ack); err != nil {
		t.Fatalf("send_ack: %v", err)
	}
	if ack.ConversationID == "" {
		t.Fatal("send_ack 缺 conversation_id")
	}
	return ack.ConversationID
}

func (s *contractSetup) anyNotification(t *testing.T, a *testkit.Actor) string {
	t.Helper()
	items, _, err := testkit.ListNotifications(s.ctx, a, "", "", 20)
	if err != nil {
		t.Fatalf("取 inbox: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("本轮身份 inbox 为空，无法构造已读用例（前置失败）")
	}
	return items[0].ID
}

// ---- 写操作回读 helper ----
// 写端点返回 200 只证明请求被接受；写进去的是什么须经 GET 读回核对（rest_user / rest_product 与
// SA 放行探针共用，避免各处只断言成功码）。

// readBackCustomer 读回客户详情（U16 同构 10 字段）。viewer 须对该客户有可见范围（A/SA 或其绑定销售）。
func (s *contractSetup) readBackCustomer(t *testing.T, viewer *testkit.Actor, customerID string) *testkit.CustomerView {
	t.Helper()
	resp := s.do(t, viewer, http.MethodGet, "/api/v1/admin/customers/"+customerID, nil, customerID)
	testkit.ExpectStatus(t, resp, http.StatusOK)
	testkit.ExpectUTCFields(t, mapOf(t, resp), "created_at", "sales_bound_at")
	var v testkit.CustomerView
	testkit.DecodeJSON(t, resp, &v)
	if v.UserID != customerID {
		t.Fatalf("客户详情 user_id = %q, want %q", v.UserID, customerID)
	}
	return &v
}

// readBackEmployee 由 SA 读回员工详情（U18 同构 12 字段）。
func (s *contractSetup) readBackEmployee(t *testing.T, employeeID string) *testkit.EmployeeView {
	t.Helper()
	resp := s.do(t, s.fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/employees/"+employeeID, nil, employeeID)
	testkit.ExpectStatus(t, resp, http.StatusOK)
	testkit.ExpectUTCFields(t, mapOf(t, resp), "created_at", "disabled_at")
	var v testkit.EmployeeView
	testkit.DecodeJSON(t, resp, &v)
	if v.UserID != employeeID {
		t.Fatalf("员工详情 user_id = %q, want %q", v.UserID, employeeID)
	}
	return &v
}

// supplierView 是管理端供应商详情的可断言子集（基础信息 + 全量 tags，U9）。
type supplierView struct {
	UserID string        `json:"user_id"`
	Name   string        `json:"name"`
	Status string        `json:"status"`
	Tags   []testkit.Tag `json:"tags"`
}

func (s *contractSetup) readBackSupplier(t *testing.T, supplierID string) supplierView {
	t.Helper()
	resp := s.do(t, s.admin, http.MethodGet, "/api/v1/admin/suppliers/"+supplierID, nil, supplierID)
	testkit.ExpectStatus(t, resp, http.StatusOK)
	testkit.ExpectUTCFields(t, mapOf(t, resp), "created_at")
	var v supplierView
	testkit.DecodeJSON(t, resp, &v)
	if v.UserID != supplierID {
		t.Fatalf("供应商详情 user_id = %q, want %q", v.UserID, supplierID)
	}
	if v.Tags == nil {
		t.Fatal("供应商详情 tags 须为数组（可为空，不得缺省或为 null）")
	}
	return v
}

// assertSupplierListItems 断言 §九 `GET /api/v1/admin/suppliers` 列表项的封闭清单：
// {user_id, email, name, country, region_id, language, status, created_at, tags[{category, quality_standard}]}
// （§8.1 硬判据：缺键、多键均 FAIL）。列表为空即前置失败，避免精确键集合断言空转。
func assertSupplierListItems(t *testing.T, resp *testkit.RawResponse) {
	t.Helper()
	items := itemsOf(t, resp)
	if len(items) == 0 {
		t.Fatal("本轮已有供应商，供应商列表不应为空（否则精确键集合断言空转）")
	}
	for _, it := range items {
		row, ok := it.(map[string]any)
		if !ok {
			t.Fatal("供应商列表项不是对象")
		}
		testkit.ExpectExactKeys(t, row, "user_id", "email", "name", "country", "region_id",
			"language", "status", "created_at", "tags")
		testkit.ExpectUTCFields(t, row, "created_at")
		tags, ok := row["tags"].([]any)
		if !ok {
			t.Fatal("供应商列表项 tags 须为数组（可为空，不得缺省或为 null）")
		}
		for _, tg := range tags {
			tag, ok := tg.(map[string]any)
			if !ok {
				t.Fatal("供应商标签项不是对象")
			}
			testkit.ExpectExactKeys(t, tag, "category", "quality_standard")
		}
	}
}

func hasSupplierTag(tags []testkit.Tag, want testkit.Tag) bool {
	return countSupplierTag(tags, want) > 0
}

// countSupplierTag 统计某标签在供应商标签集合里的出现次数（同值 upsert 重放不得产生重复标签）。
func countSupplierTag(tags []testkit.Tag, want testkit.Tag) int {
	n := 0
	for _, tag := range tags {
		if tag == want {
			n++
		}
	}
	return n
}

// readBackCouponTemplate 经管理端列表读回券模板（§9.2 无详情端点；列表按 created_at DESC，
// 最多翻 3 页定位本轮模板）。
func (s *contractSetup) readBackCouponTemplate(t *testing.T, tplID string) map[string]any {
	t.Helper()
	for page := 1; page <= 3; page++ {
		resp := s.do(t, s.admin, http.MethodGet,
			fmt.Sprintf("/api/v1/admin/coupon-templates?page=%d&page_size=100", page), nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		items := itemsOf(t, resp)
		for _, it := range items {
			row := it.(map[string]any)
			if row["id"] == tplID {
				testkit.ExpectUTCFields(t, row, "valid_from", "valid_to", "created_at")
				return row
			}
		}
		if len(items) < 100 {
			break
		}
	}
	t.Fatalf("券模板列表未见本轮模板 %s", tplID)
	return nil
}

// ---- 请求 helper ----

func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	if v == nil {
		return nil
	}
	if b, ok := v.([]byte); ok {
		return b
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化请求体: %v", err)
	}
	return b
}

// do 以 actor 发认证请求（body 可为 map / struct / []byte / nil）。
func (s *contractSetup) do(t *testing.T, a *testkit.Actor, method, path string, body any, businessID string) *testkit.RawResponse {
	t.Helper()
	return s.doHdr(t, a, method, path, body, businessID, nil)
}

func (s *contractSetup) doHdr(t *testing.T, a *testkit.Actor, method, path string, body any, businessID string, hdr http.Header) *testkit.RawResponse {
	t.Helper()
	spec := testkit.RequestSpec{Method: method, Path: path, Body: jsonBody(t, body), BusinessID: businessID, Header: hdr,
		DeclaredBusiness429: s.biz429}
	if spec.Header == nil {
		spec.Header = http.Header{}
	}
	if len(spec.Body) > 0 && spec.Header.Get("Content-Type") == "" {
		spec.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.Do(s.ctx, spec)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// doAnon 经 kit.HTTP 发公开请求（匿名）。
func (s *contractSetup) doAnon(t *testing.T, method, path string, body any, businessID string) *testkit.RawResponse {
	t.Helper()
	return s.doAnonHdr(t, method, path, body, businessID, nil)
}

func (s *contractSetup) doAnonHdr(t *testing.T, method, path string, body any, businessID string, hdr http.Header) *testkit.RawResponse {
	t.Helper()
	spec := testkit.RequestSpec{Method: method, Path: path, Body: jsonBody(t, body), BusinessID: businessID, Header: hdr,
		DeclaredBusiness429: s.biz429}
	if spec.Header == nil {
		spec.Header = http.Header{}
	}
	if len(spec.Body) > 0 && spec.Header.Get("Content-Type") == "" {
		spec.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.kit.HTTP.Do(s.ctx, spec)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// asRole 返回该角色的本轮代表身份（六角色矩阵用）。
func (s *contractSetup) asRole(role string) *testkit.Actor {
	switch role {
	case roleCustomer:
		return s.fx.CustomerA
	case roleSales:
		return s.fx.SalesA
	case roleInspector:
		return s.fx.Inspector
	case roleAdmin:
		return s.fx.Admin
	case roleSeniorAdmin:
		return s.fx.SeniorAdmin
	case roleSupplier:
		return s.fx.SupplierA
	}
	return nil
}

// mapOf 解码 JSON 对象响应。
func mapOf(t *testing.T, resp *testkit.RawResponse) map[string]any {
	t.Helper()
	var m map[string]any
	testkit.DecodeJSON(t, resp, &m)
	return m
}

// itemsOf 取游标/offset 列表的 items 数组。
func itemsOf(t *testing.T, resp *testkit.RawResponse) []any {
	t.Helper()
	m := mapOf(t, resp)
	items, ok := m["items"].([]any)
	if !ok {
		t.Fatalf("响应缺 items[]: %v", m)
	}
	return items
}

// bind 登记本 operation 的绑定（用例 ID 由调用方给出）。
func (s *contractSetup) bind(t *testing.T, caseID, method, path string) {
	t.Helper()
	if err := s.kit.Bind(caseID, method, path, testkit.EvidenceE2E); err != nil {
		t.Fatalf("coverage.Bind %s %s: %v", method, path, err)
	}
}

func (s *contractSetup) bindBlocked(t *testing.T, caseID, method, path, profile, dependency string) {
	t.Helper()
	if err := s.kit.BindBlocked(caseID, method, path, profile, dependency); err != nil {
		t.Fatalf("coverage.BindBlocked %s %s: %v", method, path, err)
	}
}

// doAnonNoFollow / doActorNoFollow 保留跳转响应本身（302 的 Location 判据，GW12 / §9.6）。
func (s *contractSetup) doAnonNoFollow(t *testing.T, method, path string, hdr http.Header) *testkit.RawResponse {
	t.Helper()
	resp, err := s.kit.HTTP.Do(s.ctx, testkit.RequestSpec{Method: method, Path: path, Header: hdr, NoFollowRedirect: true})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func (s *contractSetup) doActorNoFollow(t *testing.T, a *testkit.Actor, method, path string, hdr http.Header) *testkit.RawResponse {
	t.Helper()
	resp, err := a.Do(s.ctx, testkit.RequestSpec{Method: method, Path: path, Header: hdr, NoFollowRedirect: true})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// ---- OTP / 注册 helper（全部经真实外部入口 + Mailpit，预算经 kit.Budget 闸门）----

func (s *contractSetup) waitOTPCooldown(t *testing.T, email string) {
	t.Helper()
	rem := s.kit.Budget.OTPCooldownRemaining(email)
	if rem <= 0 {
		return
	}
	// 有界等待至该邮箱 60s 冷却结束（纪律 2：注册/重置共用同一邮箱闸门）。
	deadline := time.Now().Add(rem + 5*time.Second)
	for time.Now().Before(deadline) {
		if s.kit.Budget.OTPCooldownRemaining(email) <= 0 {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("等 OTP 冷却超时（%s）", testkit.MaskEmailInString(email))
}

func (s *contractSetup) sendRegistrationOTP(t *testing.T, email string) {
	t.Helper()
	if err := s.kit.Budget.AcquireOTP(email, s.kit.RunID, testkit.OTPRegistration); err != nil {
		t.Fatalf("注册 OTP 预算: %v", err)
	}
	resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/otp/send", map[string]string{"email": email}, "")
	testkit.ExpectStatus(t, resp, http.StatusNoContent)
	testkit.ExpectNoBody(t, resp)
	if err := s.kit.Budget.RecordOTPSendCompleted(email); err != nil {
		t.Fatalf("登记 OTP 完成时刻: %v", err)
	}
}

func (s *contractSetup) sendResetOTP(t *testing.T, email string) string {
	t.Helper()
	s.waitOTPCooldown(t, email)
	if err := s.kit.Budget.AcquireOTP(email, s.kit.RunID, testkit.OTPReset); err != nil {
		t.Fatalf("重置 OTP 预算: %v", err)
	}
	resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/password-reset/otp/send", map[string]string{"email": email}, "")
	testkit.ExpectStatus(t, resp, http.StatusNoContent)
	testkit.ExpectNoBody(t, resp)
	if err := s.kit.Budget.RecordOTPSendCompleted(email); err != nil {
		t.Fatalf("登记重置 OTP 完成时刻: %v", err)
	}
	mail := testkit.NewMailpitClient(s.kit.Cfg.MailpitURL)
	msg, err := mail.WaitForMessage(s.ctx, s.kit.RunID, email, "Your password reset code", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("取重置 OTP 邮件: %v", err)
	}
	code, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatal("重置邮件未含 6 位 OTP")
	}
	return code
}

func (s *contractSetup) registrationOTP(t *testing.T, email string) string {
	t.Helper()
	mail := testkit.NewMailpitClient(s.kit.Cfg.MailpitURL)
	msg, err := mail.WaitForMessage(s.ctx, s.kit.RunID, email, "Your verification code", s.kit.Cfg.AsyncTimeout)
	if err != nil {
		t.Fatalf("取注册 OTP 邮件: %v", err)
	}
	code, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatal("注册邮件未含 6 位 OTP")
	}
	return code
}

func (s *contractSetup) challenge(t *testing.T) (nonceID, nonce string) {
	t.Helper()
	resp := s.doAnon(t, http.MethodGet, "/api/v1/auth/challenge", nil, "")
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var ch struct {
		NonceID string `json:"nonce_id"`
		Nonce   string `json:"nonce"`
	}
	testkit.DecodeJSON(t, resp, &ch)
	if ch.NonceID == "" || ch.Nonce == "" {
		t.Fatal("challenge 响应缺 nonce_id/nonce")
	}
	return ch.NonceID, ch.Nonce
}

// registerRaw 经真实 challenge → OTP → RSA → PoP → register 注册一个身份，返回原始响应。
func (s *contractSetup) registerRaw(t *testing.T, email, password, role, salesEmployeeNo string) *testkit.RawResponse {
	t.Helper()
	email = strings.ToLower(email) // 与服务端归一化存储一致
	s.sendRegistrationOTP(t, email)
	code := s.registrationOTP(t, email)
	nonceID, nonce := s.challenge(t)
	key, err := testkit.GenerateRSAKey(2048)
	if err != nil {
		t.Fatalf("RSA: %v", err)
	}
	pem, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		t.Fatalf("SPKI PEM: %v", err)
	}
	sig, err := testkit.PoPSign(key, email, pem, nonce)
	if err != nil {
		t.Fatalf("PoP: %v", err)
	}
	body := map[string]any{
		"email": email, "password": password, "name": "E2E " + s.kit.RunID,
		"country": "CN", "region_id": 1, "language": "zh", "role": role,
		"public_key_pem": pem, "code": code, "nonce_id": nonceID, "pop_signature": sig,
	}
	if salesEmployeeNo != "" {
		body["sales_employee_no"] = salesEmployeeNo
	}
	return s.doAnon(t, http.MethodPost, "/api/v1/auth/register", body, "")
}

func (s *contractSetup) registerDisposableCustomer(t *testing.T, label string) *testkit.RawResponse {
	t.Helper()
	return s.registerRaw(t, strings.ToLower(s.f.Email(label)), s.f.Password(), roleCustomer, "")
}

// expectCursorPage 断言游标分页信封 items[] + next_cursor（缺省=无更多）。
func expectCursorPage(t *testing.T, resp *testkit.RawResponse) {
	t.Helper()
	if err := testkit.CheckCursorPage(mapOf(t, resp)); err != nil {
		t.Fatal(err)
	}
}

// get 是只读 GET 的便捷入口（无请求体、无业务 ID）。
func (s *contractSetup) get(t *testing.T, a *testkit.Actor, path string) *testkit.RawResponse {
	t.Helper()
	return s.do(t, a, http.MethodGet, path, nil, "")
}

// arrayOf 解码扁平数组响应（categories / coupons/available 为全量扁平列表，无 items 信封）。
func arrayOf(t *testing.T, resp *testkit.RawResponse) []any {
	t.Helper()
	var arr []any
	testkit.DecodeJSON(t, resp, &arr)
	return arr
}

// confirmUntilSuccess 以指定支付单 + pay_token 做有界重试（仅对明确 FAILED 重试，PAY16）。
// 429 按 Retry-After 等待且不计付款尝试；总预算与尝试次数均有界。
func (s *contractSetup) confirmUntilSuccess(t *testing.T, of *testkit.OrderFlow, paymentNo, payToken string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	attempts := 0
	record := func(outcome string) {
		t.Helper()
		if err := s.kit.SaveState(testkit.StateCurrent, "contract_payment_attempts", of.OrderID, map[string]any{
			"payment_no": paymentNo, "attempts": attempts, "outcome": outcome,
			"env_hint_attempts_ge_10": attempts >= 10,
		}); err != nil {
			t.Fatalf("记录付款尝试数: %v", err)
		}
	}
	for attempts < 20 {
		resp, err := of.CashierConfirm(ctx, paymentNo, payToken)
		if err != nil {
			t.Fatalf("收银台付款（已尝试 %d 次）: %v", attempts, err)
		}
		if resp.Status == http.StatusTooManyRequests {
			wait := time.Second
			if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
				wait = time.Duration(seconds) * time.Second
			}
			select {
			case <-ctx.Done():
				t.Fatalf("付款限流重试超时（已尝试 %d 次）: %v", attempts, ctx.Err())
			case <-time.After(wait):
			}
			continue
		}
		attempts++
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "payment_no", "status")
		switch m["status"] {
		case "SUCCESS":
			record("success")
			return
		case "FAILED":
			continue
		default:
			t.Fatalf("付款返回非 SUCCESS/FAILED: %v", m["status"])
		}
	}
	record("exhausted")
	t.Fatalf("付款 %d 次仍 FAILED（超限）", attempts)
}

// rawEmployee 是未经首登改密的员工句柄（E10⑨ must_change_password 前置）。
type rawEmployee struct {
	userID   string
	email    string
	password string
}

// createEmployeeRaw 经 SA 创建员工但不改初始口令（U18：must_change_password=true）。
func (s *contractSetup) createEmployeeRaw(t *testing.T, label string) rawEmployee {
	t.Helper()
	email := strings.ToLower(s.f.Email(label))
	password := s.f.Password()
	body := map[string]any{
		"email": email, "password": password, "name": "E2E " + label + " " + s.kit.RunID,
		"employee_no": s.f.EmployeeNo(), "role": roleInspector,
		"language": "zh", "region_id": 1, "country": "CN",
	}
	resp := s.do(t, s.fx.SeniorAdmin, http.MethodPost, "/api/v1/admin/employees", body, "")
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var out struct {
		UserID             string `json:"user_id"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	testkit.DecodeJSON(t, resp, &out)
	if out.UserID == "" || !out.MustChangePassword {
		t.Fatalf("员工创建应 must_change_password=true: %+v", out)
	}
	return rawEmployee{userID: out.UserID, email: email, password: password}
}

// createCouponTemplateScoped 建指定适用品类的券模板（E10⑭ 品类不匹配前置）。
func (s *contractSetup) createCouponTemplateScoped(t *testing.T, name string, categories []string) string {
	t.Helper()
	now := time.Now().UTC()
	body := map[string]any{
		"name": name, "discount_rate": "0.10", "category_scope": categories,
		"valid_from":   now.Add(-time.Hour).Format(time.RFC3339),
		"valid_to":     now.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope": "all_customer",
	}
	resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupon-templates", body, "")
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var out struct {
		ID string `json:"id"`
	}
	testkit.DecodeJSON(t, resp, &out)
	if out.ID == "" {
		t.Fatal("券模板响应缺 id")
	}
	return out.ID
}

// expectNotificationEmail 以 Mailpit 核对邮件通道：收件人 = 该身份邮箱、主题 = inbox title、
// 正文 = inbox body（N43 摘要与回链引用同源）。仅 #7 因单次 publish 收件人击穿 Mailpit 容量
// 而按 02 §7.6 追记改走 ES 审计，其余邮件类一律走本核对。
func (s *contractSetup) expectNotificationEmail(t *testing.T, baseline map[string]bool, a *testkit.Actor, item testkit.InboxItem) {
	t.Helper()
	mail := testkit.NewMailpitClient(s.kit.Cfg.MailpitURL)
	msg, err := mail.WaitForNewMessageTo(s.ctx, baseline, a.Email, item.Title, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("Mailpit 未收到 %s 给本轮身份的邮件: %v", item.Type, err)
	}
	if msg.Subject != item.Title {
		t.Fatalf("邮件主题与 inbox title 不一致（长度 %d vs %d）", len(msg.Subject), len(item.Title))
	}
	if strings.TrimSpace(msg.Text) != strings.TrimSpace(item.Body) {
		t.Fatalf("邮件正文与 inbox body 不一致（回链引用须同源，长度 %d vs %d）", len(msg.Text), len(item.Body))
	}
	recips := msg.Recipients()
	found := false
	for _, r := range recips {
		if strings.EqualFold(r, a.Email) {
			found = true
		}
	}
	if !found {
		t.Fatalf("邮件收件人不含本轮身份（收件人数=%d）", len(recips))
	}
}

// assertNotifyRouteNoWS 取 notify-svc 路由表配置事实（N14）：指定事件的通道只含 inbox/email、不含 chanWS。
func assertNotifyRouteNoWS(t *testing.T, kit *testkit.Kit, eventConst string) {
	t.Helper()
	path := filepath.Join(kit.Cfg.RepoRoot, "services", "notify-svc", "internal", "service", "event.go")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 notify-svc 路由事实: %v", err)
	}
	for _, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "model."+eventConst+":") {
			if strings.Contains(line, "chanWS") {
				t.Fatalf("%s 路由含 chanWS（N14：邮件条目不得推 notification 帧）", eventConst)
			}
			if !strings.Contains(line, "chanInbox") || !strings.Contains(line, "chanEmail") {
				t.Fatalf("%s 路由应含 inbox+email: %s", eventConst, strings.TrimSpace(line))
			}
			return
		}
	}
	t.Fatalf("notify-svc 路由表未登记 %s", eventConst)
}

// assertNoInboxType 有界负向观察：窗口内轮询 inbox，出现指定 type 即失败
// （纪律 3：负向结论须经有界观察证伪，不以单次首页扫描代替）。
func assertNoInboxType(t *testing.T, ctx context.Context, actor *testkit.Actor, typeID string, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	for {
		items, err := listAllNotifications(ctx, actor, typeID)
		if err != nil {
			t.Fatalf("查 inbox(%s): %v", typeID, err)
		}
		for _, it := range items {
			if it.Type == typeID {
				t.Fatalf("%s 不得进 inbox（WS 直传）", typeID)
			}
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// assertNoNotificationFrame 「仅 inbox 不推 WS」负向断言：
// 先确认 inbox 行已到达（正向：事件确已投递），再以**被拒 send_message 的 error 帧**作连接活标记
// （证明该连接仍在被服务端处理，不是「连接已死所以没帧」的假负向），随后做一段有界负向读
// （期间到达的任何帧进缓冲），最后断言无 notification 帧。
// 不用 catchup_request 作标记：无法处理的补投请求回 error 帧后**随即关闭连接（1013）**，
// 同一连接上第二次断言会拿到 close 而非 error 帧。被拒 send_message 只回 error 帧、不断连（N44）。
func listAllNotifications(ctx context.Context, actor *testkit.Actor, typeID string) ([]testkit.InboxItem, error) {
	var out []testkit.InboxItem
	cursor := ""
	for page := 1; page <= 20; page++ {
		items, next, err := testkit.ListNotifications(ctx, actor, typeID, cursor, 100)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if next == "" {
			return out, nil
		}
		if next == cursor {
			return nil, fmt.Errorf("通知游标重复")
		}
		cursor = next
	}
	return nil, fmt.Errorf("通知游标分页超过 20 页")
}

func waitInboxExact(ctx context.Context, kit *testkit.Kit, actor *testkit.Actor, typeID, refID string, want int, budget time.Duration) ([]testkit.InboxItem, error) {
	var matched []testkit.InboxItem
	stable := 0
	err := kit.Eventually(ctx, "inbox 精确计数 "+typeID, actor.UserID, budget, func() (bool, string, error) {
		items, err := listAllNotifications(ctx, actor, typeID)
		if err != nil {
			return false, "", err
		}
		matched = matched[:0]
		for _, item := range items {
			if item.Type == typeID && (refID == "" || (item.RefID != nil && *item.RefID == refID)) {
				matched = append(matched, item)
			}
		}
		if len(matched) == want {
			stable++
		} else {
			stable = 0
		}
		return stable >= 2, fmt.Sprintf("matched=%d want=%d stable=%d", len(matched), want, stable), nil
	})
	return matched, err
}

func expectWSHandshakeError(t *testing.T, status int, body []byte, want testkit.ErrorWant) {
	t.Helper()
	testkit.ExpectError(t, &testkit.RawResponse{Status: status, Body: body}, want)
}

func assertNoNotificationFrame(t *testing.T, ctx context.Context, ws *testkit.WSClient, items []testkit.InboxItem, typeID string) {
	t.Helper()
	if len(items) == 0 {
		t.Fatalf("%s inbox 未到达，负向断言无正向前提", typeID)
	}
	if err := ws.Send(ctx, "send_message", map[string]any{
		"conversation_id": "00000000-0000-4000-8000-000000000000",
		"client_msg_id":   "liveness-" + typeID + "-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"kind":            "text", "payload": "liveness probe",
	}); err != nil {
		t.Fatalf("活标记 send_message: %v", err)
	}
	var ef testkit.ErrorFrame
	if err := ws.ReadType(ctx, "error", &ef); err != nil {
		t.Fatalf("活标记 error 帧未到达（连接不活，负向断言无意义）: %v", err)
	}
	// 有界负向等待：error 帧之后才写出的 notification 帧也能被读到（与 #33 负向同口径）。
	negCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	var leaked testkit.NotificationFrame
	if err := ws.ReadType(negCtx, "notification", &leaked); err == nil {
		t.Fatalf("仅 inbox 的 %s 错误推送 notification 帧: type=%q", typeID, leaked.Type)
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("仅 inbox 的 %s 负向等待异常结束: %v", typeID, err)
	}
	cancel()
	for _, ft := range ws.BufferedTypes() {
		if ft == "notification" {
			t.Fatalf("仅 inbox 的 %s 错误推送 notification 帧", typeID)
		}
	}
}
