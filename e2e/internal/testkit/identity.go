package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// 身份 fixture 核心（阶段 5 §5.2/§5.3）：注册工厂与员工创建，全部经真实外部入口
// （Gateway/Mailpit/真实 CA），不 import services/*/internal、不写业务表。
// 引导管理员可重入见 bootstrap.go；fixture 编排与验收闸门见 fixture.go。

// IdentitySpec 是身份创建的可选项；零值由随机工厂补齐（语言/区域/国家/姓名）。
type IdentitySpec struct {
	Name     string
	Language string
	RegionID int
	Country  string
}

// RegisterResult 是注册响应（§9.1 注册 6 键）。Status 为 HTTP 状态（手动赋值，不参与 JSON）。
// RawBody 是注册请求原始体（仅内存持有，含口令/OTP/PoP，绝不入证据/日志，GC46）；供重放负向用例构造同体请求。
type RegisterResult struct {
	Status            int    `json:"-"` // HTTP 201
	UserID            string `json:"user_id"`
	Role              string `json:"role"`
	AccountStatus     string `json:"status"`
	CertID            string `json:"cert_id"`
	SalesID           string `json:"sales_id"`
	SalesBindFallback bool   `json:"sales_bind_fallback"`
	RawBody           []byte `json:"-"`
}

// AcceptanceEvidence 是 helper 验收闸门证据（只含本轮业务 ID 与布尔/状态，不含 OTP/私钥/token）。
type AcceptanceEvidence struct {
	RegisterStatus      int    `json:"register_status"`
	CustomerID          string `json:"customer_id"`
	SalesID             string `json:"sales_id"`
	CertID              string `json:"cert_id"`
	SalesBindFallback   bool   `json:"sales_bind_fallback"`
	CertActive          bool   `json:"cert_active"`
	ConversationID      string `json:"conversation_id"`
	Seq                 uint64 `json:"seq"`
	CustomerChatMessage bool   `json:"customer_chat_message"`
	SalesChatMessage    bool   `json:"sales_chat_message"`
	DuplicateAckSameSeq bool   `json:"duplicate_ack_same_seq"`
	DuplicateNewSeq     bool   `json:"duplicate_new_seq"`
	FollowUpSeq         uint64 `json:"follow_up_seq"`
	HelperSalesDisabled bool   `json:"helper_sales_disabled"`
}

// IdentityFixture 是 §5.2 全部角色的可组合句柄。
type IdentityFixture struct {
	Bootstrap     *Actor // 跨轮共享入口 senior_admin（轮末还原口令）
	SeniorAdmin   *Actor // 本轮 SA 员工（journey SA 角色）
	DestructiveSA *Actor // 本轮另一名 SA 员工（破坏性 SA 用例作用对象）
	Admin         *Actor
	SalesA        *Actor // 销售甲（客户 A/B 归属）
	SalesB        *Actor // 销售乙（客户 C 归属）
	Inspector     *Actor
	CustomerA     *Actor
	CustomerB     *Actor
	CustomerC     *Actor
	CustomerD     *Actor // 无绑定销售
	SupplierA     *Actor
	SupplierB     *Actor
	SupplierC     *Actor
	SupplierD     *Actor
	SupplierE     *Actor // 未受邀（单材质低等级）
	SupplierF     *Actor // 归属/跨租户测试
	SupplierTags  map[string][]Tag
	Acceptance    AcceptanceEvidence
}

// EvidenceSummary 返回可入证据的本轮业务 ID 汇总（不含口令/token/私钥/OTP）。
func (fx *IdentityFixture) EvidenceSummary() map[string]any {
	ids := func(a *Actor) string {
		if a == nil {
			return ""
		}
		return a.UserID
	}
	return map[string]any{
		"senior_admin":   ids(fx.SeniorAdmin),
		"destructive_sa": ids(fx.DestructiveSA),
		"admin":          ids(fx.Admin),
		"sales_a":        ids(fx.SalesA),
		"sales_b":        ids(fx.SalesB),
		"inspector":      ids(fx.Inspector),
		"customer_a":     ids(fx.CustomerA),
		"customer_b":     ids(fx.CustomerB),
		"customer_c":     ids(fx.CustomerC),
		"customer_d":     ids(fx.CustomerD),
		"supplier_a":     ids(fx.SupplierA),
		"supplier_b":     ids(fx.SupplierB),
		"supplier_c":     ids(fx.SupplierC),
		"supplier_d":     ids(fx.SupplierD),
		"supplier_e":     ids(fx.SupplierE),
		"supplier_f":     ids(fx.SupplierF),
		"acceptance":     fx.Acceptance,
	}
}

// fillSpec 以工厂补齐零值字段（姓名带 RunID）。
func fillSpec(f *Factory, label string, spec IdentitySpec) IdentitySpec {
	if spec.Name == "" {
		spec.Name = fmt.Sprintf("E2E %s %s", label, f.runID)
	}
	if spec.Language == "" {
		spec.Language = f.Language()
	}
	if spec.RegionID == 0 {
		spec.RegionID = f.Region()
	}
	if spec.Country == "" {
		spec.Country = f.Country()
	}
	return spec
}

// registerIdentity 走完整注册链路（§5.3）：challenge → OTP send（预算闸门）→ Mailpit 取码 →
// RSA-2048 → U2 双重哈希 PoP → register 201。返回未登录的 Actor（客户/供应商后续分别登录）。
func registerIdentity(ctx context.Context, kit *Kit, f *Factory, role, label string, spec IdentitySpec, salesEmployeeNo string) (*Actor, *RegisterResult, error) {
	spec = fillSpec(f, label, spec)
	// 邮箱归一化为小写：服务端 PoP 用客户端原始 email、OTP/存储/Mailpit 收件人用归一化 email
	// （register.go rawEmail 口径）。RunID 值域允许大写，统一小写使 PoP/OTP/Mailpit 检索三者一致。
	email := strings.ToLower(f.Email(label))
	password := f.Password()

	key, err := GenerateRSAKey(2048)
	if err != nil {
		return nil, nil, fmt.Errorf("生成 RSA 密钥: %w", err)
	}
	pubPEM, err := PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		return nil, nil, err
	}

	// 注册 OTP：每身份每轮只发 1 次（预算原子闸门，含 60s 冷却 / 日 10 次）。
	if err := kit.Budget.AcquireOTP(email, kit.RunID, OTPRegistration); err != nil {
		return nil, nil, fmt.Errorf("注册 OTP 闸门（%s）: %w", MaskEmailInString(email), err)
	}
	otpBody, _ := json.Marshal(map[string]string{"email": email})
	otpResp, err := kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/otp/send", Body: otpBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("OTP 发送: %w", err)
	}
	if err := CheckStatus(otpResp, http.StatusNoContent); err != nil {
		return nil, nil, fmt.Errorf("OTP 发送: %w", err)
	}
	if err := CheckNoBody(otpResp); err != nil {
		return nil, nil, fmt.Errorf("OTP 发送: %w", err)
	}
	if err := kit.Budget.RecordOTPSendCompleted(email); err != nil {
		return nil, nil, fmt.Errorf("校正 OTP 实际发送完成时刻: %w", err)
	}
	mailpit := NewMailpitClient(kit.Cfg.MailpitURL)
	msg, err := mailpit.WaitForMessage(ctx, kit.RunID, email, "Your verification code", AsyncConvergeBudget)
	if err != nil {
		return nil, nil, fmt.Errorf("取注册 OTP 邮件: %w", err)
	}
	code, ok := ExtractOTP(msg.Text)
	if !ok {
		return nil, nil, fmt.Errorf("注册 OTP 邮件未提取到 6 位码（id=%s）", msg.ID)
	}

	// challenge nonce（注册前取，避免 nonce 过期）。
	chResp, err := kit.HTTP.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/auth/challenge"})
	if err != nil {
		return nil, nil, fmt.Errorf("challenge: %w", err)
	}
	if err := CheckStatus(chResp, http.StatusOK); err != nil {
		return nil, nil, fmt.Errorf("challenge: %w", err)
	}
	var challenge struct {
		NonceID string `json:"nonce_id"`
		Nonce   string `json:"nonce"`
	}
	if err := json.Unmarshal(chResp.Body, &challenge); err != nil {
		return nil, nil, fmt.Errorf("解码 challenge: %w", err)
	}
	popSig, err := PoPSign(key, email, pubPEM, challenge.Nonce)
	if err != nil {
		return nil, nil, err
	}

	regBody, _ := json.Marshal(map[string]any{
		"email": email, "password": password, "name": spec.Name,
		"country": spec.Country, "region_id": spec.RegionID, "language": spec.Language,
		"public_key_pem": pubPEM, "role": role, "sales_employee_no": salesEmployeeNo,
		"code": code, "nonce_id": challenge.NonceID, "pop_signature": popSig,
	})
	regResp, err := kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/register", Body: regBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("注册: %w", err)
	}
	if err := CheckStatus(regResp, http.StatusCreated); err != nil {
		return nil, nil, fmt.Errorf("注册: %w", err)
	}
	var res RegisterResult
	if err := json.Unmarshal(regResp.Body, &res); err != nil {
		return nil, nil, fmt.Errorf("解码注册响应: %w", err)
	}
	res.Status = regResp.Status
	res.RawBody = regBody
	a := &Actor{
		kit: kit, UserID: res.UserID, Email: email, Name: spec.Name, Role: role,
		RegionID: spec.RegionID, Country: spec.Country, Language: spec.Language,
		CertID: res.CertID, RSAKey: key, password: password,
		RegisterTraceID: regResp.RequestTraceID,
	}
	return a, &res, nil
}

// RegisterCustomer 注册客户（active）并登录 + users/me（§5.3）。salesEmployeeNo 非空即显式绑定。
func RegisterCustomer(ctx context.Context, kit *Kit, f *Factory, label string, spec IdentitySpec, salesEmployeeNo string) (*Actor, *RegisterResult, error) {
	a, res, err := registerIdentity(ctx, kit, f, "customer", label, spec, salesEmployeeNo)
	if err != nil {
		return nil, nil, err
	}
	if res.UserID == "" || res.CertID == "" || res.Role != "customer" || res.AccountStatus != "active" {
		return nil, nil, fmt.Errorf("客户注册响应身份/证书状态不符: user_id=%q role=%q status=%q cert_id=%q", res.UserID, res.Role, res.AccountStatus, res.CertID)
	}
	loginResp, err := a.login(ctx, a.password)
	if err != nil {
		return nil, nil, err
	}
	if loginResp.Status != http.StatusOK {
		return nil, nil, fmt.Errorf("客户登录失败 status=%d", loginResp.Status)
	}
	me, err := a.Me(ctx)
	if err != nil {
		return nil, nil, err
	}
	if me.UserID != res.UserID || me.Role != "customer" || me.Status != "active" ||
		me.CertID == nil || *me.CertID != res.CertID || me.CertStatus == nil || *me.CertStatus != "active" {
		return nil, nil, fmt.Errorf("客户 users/me 身份/证书与注册响应不符")
	}
	return a, res, nil
}

// SetupSupplier 注册供应商（pending_review）→ 待审登录 403（E10③）→ admin approve（204）→
// 登录 → admin 设材质/质量标签（§5.3）。返回已登录、已打标的供应商 Actor。
func SetupSupplier(ctx context.Context, kit *Kit, admin *Actor, f *Factory, label string, spec IdentitySpec, tags []Tag) (*Actor, error) {
	a, res, err := registerIdentity(ctx, kit, f, "supplier", label, spec, "")
	if err != nil {
		return nil, err
	}
	if res.UserID == "" || res.CertID == "" || res.Role != "supplier" {
		return nil, fmt.Errorf("供应商注册响应身份/证书不符: user_id=%q role=%q cert_id=%q", res.UserID, res.Role, res.CertID)
	}
	if res.AccountStatus != "pending_review" {
		return nil, fmt.Errorf("供应商注册状态 = %q, want pending_review", res.AccountStatus)
	}
	kit.RegisterRoundSupplier(a.UserID) // 轮末置 disabled；本函数后续任一步失败时仍待审则 409 跳过
	// 待审登录 403（状态拒绝，不计负向登录预算）。
	pendingResp, err := a.login(ctx, a.password)
	if err != nil {
		return nil, err
	}
	if _, err := CheckError(pendingResp, ErrorWant{
		HTTP: http.StatusForbidden, Code: 40300,
		Message: "supplier account is under review, please wait for admin approval before signing in",
	}); err != nil {
		return nil, fmt.Errorf("供应商待审登录 403 口径不符: %w", err)
	}
	// admin approve → 204 无体。
	approveResp, err := admin.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + a.UserID + "/approve", BusinessID: a.UserID,
	})
	if err != nil {
		return nil, fmt.Errorf("approve 供应商: %w", err)
	}
	if err := CheckStatus(approveResp, http.StatusNoContent); err != nil {
		return nil, fmt.Errorf("approve 供应商: %w", err)
	}
	if err := CheckNoBody(approveResp); err != nil {
		return nil, fmt.Errorf("approve 供应商: %w", err)
	}
	// 登录后设标签。
	loginResp, err := a.login(ctx, a.password)
	if err != nil {
		return nil, err
	}
	if loginResp.Status != http.StatusOK {
		return nil, fmt.Errorf("供应商审核后登录失败 status=%d", loginResp.Status)
	}
	for _, tag := range tags {
		body, _ := json.Marshal(map[string]any{"category": tag.Category, "quality_standard": tag.QualityStandard})
		resp, err := admin.Do(ctx, RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + a.UserID + "/tags", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: a.UserID,
		})
		if err != nil {
			return nil, fmt.Errorf("设标签 %s: %w", tag.Category, err)
		}
		if err := CheckStatus(resp, http.StatusOK); err != nil {
			return nil, fmt.Errorf("设标签 %s: %w", tag.Category, err)
		}
	}
	return a, nil
}

// RegisterPendingSupplier 注册供应商（pending_review，不登录——待审登录 403），返回未登录 Actor。
// 供并发 approve/reject 等以供应商 user_id 为作用对象的用例；审核经 admin 入口。
func RegisterPendingSupplier(ctx context.Context, kit *Kit, f *Factory, label string, spec IdentitySpec) (*Actor, error) {
	a, res, err := registerIdentity(ctx, kit, f, "supplier", label, spec, "")
	if err != nil {
		return nil, err
	}
	if res.UserID == "" || res.Role != "supplier" || res.AccountStatus != "pending_review" {
		return nil, fmt.Errorf("供应商注册响应身份/状态不符: user_id=%q role=%q status=%q", res.UserID, res.Role, res.AccountStatus)
	}
	kit.RegisterRoundSupplier(a.UserID) // 审核经任意 admin 入口，故在注册时登记轮末收尾
	return a, nil
}

// CreateEmployee 经 SA 创建员工（U18，200，must_change_password=1）→ 首登 → 改初始密码 → 重登（§5.1.4）。
func CreateEmployee(ctx context.Context, kit *Kit, sa *Actor, f *Factory, role, label string, spec IdentitySpec) (*Actor, error) {
	spec = fillSpec(f, label, spec)
	email := strings.ToLower(f.Email(label)) // 与服务端归一化存储一致
	employeeNo := f.EmployeeNo()
	initialPwd := f.Password()
	body, _ := json.Marshal(map[string]any{
		"email": email, "password": initialPwd, "name": spec.Name, "employee_no": employeeNo,
		"role": role, "language": spec.Language, "region_id": spec.RegionID, "country": spec.Country,
	})
	resp, err := sa.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/employees", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return nil, fmt.Errorf("创建员工 %s: %w", label, err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("创建员工 %s: %w", label, err)
	}
	var item struct {
		UserID             string `json:"user_id"`
		Role               string `json:"role"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	if err := json.Unmarshal(resp.Body, &item); err != nil {
		return nil, fmt.Errorf("解码员工创建响应: %w", err)
	}
	if item.UserID == "" || item.Role != role {
		return nil, fmt.Errorf("员工 %s 创建响应身份不符: user_id=%q role=%q want_role=%q", label, item.UserID, item.Role, role)
	}
	if !item.MustChangePassword {
		return nil, fmt.Errorf("员工 %s 创建响应 must_change_password != true", label)
	}
	// admin / senior_admin 员工是 #31 等「全部 active admin/SA」扇出通知的收件人：登记供用例结束
	// 统一置 disabled，避免跨轮累积把扇出量推到等待预算之外（纪律 3：不删数据，只置状态）。
	if role == "admin" || role == "senior_admin" {
		kit.RegisterRoundAdmin(item.UserID)
	}
	// 销售同属轮末收尾（在岗销售占语言位，阶段 7 N2/N3）；英语销售另登记，供客户 D 回退绑定单独核对。
	if role == "sales" {
		kit.RegisterRoundSales(item.UserID)
		if spec.Language == "en" {
			kit.RegisterRoundEnglishSales(item.UserID)
		}
	}
	a := &Actor{
		kit: kit, UserID: item.UserID, Email: email, Name: spec.Name, Role: role,
		RegionID: spec.RegionID, Country: spec.Country, Language: spec.Language,
		EmployeeNo: employeeNo,
	}
	// 首登（初始口令）→ 改密 → 重登。
	loginResp, err := a.login(ctx, initialPwd)
	if err != nil {
		return nil, err
	}
	if loginResp.Status != http.StatusOK {
		return nil, fmt.Errorf("员工 %s 首登失败 status=%d", label, loginResp.Status)
	}
	if !a.mustChangePassword {
		return nil, fmt.Errorf("员工 %s 首登 must_change_password != true", label)
	}
	workingPwd := f.Password()
	if err := a.changePassword(ctx, initialPwd, workingPwd); err != nil {
		return nil, fmt.Errorf("员工 %s 首登改密: %w", label, err)
	}
	if a.mustChangePassword {
		return nil, fmt.Errorf("员工 %s 改密后 must_change_password 仍为 true", label)
	}
	return a, nil
}

// fiveMaterialTags 生成 PR3 固定 5 个 L1 材质 code 的全量标签（同质量等级）。
func fiveMaterialTags(quality int) []Tag {
	cats := []string{"bone-china", "porcelain", "stoneware", "earthenware", "glass"}
	tags := make([]Tag, 0, len(cats))
	for _, c := range cats {
		tags = append(tags, Tag{Category: c, QualityStandard: quality})
	}
	return tags
}
