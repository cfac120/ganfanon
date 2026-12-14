package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/jwtx"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

const (
	auditActionRegister = "register"
	// auditActionSupplierRegistrationSubmitted 供应商注册提交单列审计行（U11 / L18
	// user-svc 组）：与 register 行并存——GW5 按 action 检索待审提交依赖本行。
	auditActionSupplierRegistrationSubmitted = "supplier_registration_submitted"
	revokeReasonUserWriteFailed              = "user_write_failed" // 补偿吊销原因（步骤⑤ 失败路径）
)

// otpService 注册 Saga 消费的 OTP 能力（*OTPService 满足；窄接口便于 mock）。
type otpService interface {
	SendOTP(ctx context.Context, email, purpose string) (string, error)
	VerifyOTP(ctx context.Context, email, code, purpose string) error
	// AcquireMailGate 占用 U2 两道闸门（冷却 + 日配额），返回投递失败时的回滚关包。
	AcquireMailGate(ctx context.Context, email string) (func(), error)
}

// challengeConsumer PoP nonce 的单次消耗能力（*ChallengeService 满足）。
type challengeConsumer interface {
	Consume(ctx context.Context, nonceID string) (string, bool, error)
}

// salesAssigner 是注册 Saga 需要的销售分配能力（*Assigner 满足该接口，窄接口便于 mock）。
type salesAssigner interface {
	Assign(ctx context.Context, email, language, salesNo string) (string, bool, error)
}

// RegisterService 编排注册 Saga（U4：CA 先行五步 + 失败补偿吊销）。
type RegisterService struct {
	store     store.Store
	ca        client.Client
	otp       otpService
	assigner  salesAssigner
	challenge challengeConsumer
	mailer    Mailer
	withTx    TxFunc
}

// RegisterReq 注册请求（§9.1 L966：必填 code + public_key_pem + nonce_id + pop_signature；
// 可选 sales_employee_no；role 白名单 customer|supplier 缺省 customer）。
type RegisterReq struct {
	Email           string
	Password        string
	Name            string
	Country         string
	RegionID        int
	Language        string
	PublicKeyPem    string
	Role            string
	SalesEmployeeNo string
	Code            string
	NonceID         string
	PopSignature    []byte
}

// RegisterResponse 注册响应（§9.1 L966：{user_id, role, status, cert_id, sales_id,
// sales_bind_fallback}；supplier 落 pending_review，前端据此提示待审核）。
type RegisterResponse struct {
	UserID            string `json:"user_id"`
	Role              string `json:"role"`
	Status            string `json:"status"`
	CertID            string `json:"cert_id"`
	SalesID           string `json:"sales_id"`
	SalesBindFallBack bool   `json:"sales_bind_fallback"`
}

func NewRegisterService(store store.Store, ca client.Client, otp otpService, assigner salesAssigner, challenge challengeConsumer, mailer Mailer, withTx TxFunc) *RegisterService {
	return &RegisterService{
		store:     store,
		ca:        ca,
		otp:       otp,
		assigner:  assigner,
		challenge: challenge,
		mailer:    mailer,
		withTx:    withTx,
	}
}

// SendRegisterOTP 注册 OTP 发送编排（U2 防枚举）：已注册邮箱同样成功（204 由
// handler 统一），但不发注册 OTP，改发「账号已存在」提示邮件；未注册邮箱正常
// 走 U2 两道闸门发注册 OTP。失败语义：账号存在提示邮件发送失败按 503 上抛
// （邮件未送达；不泄漏账号存在性——失败文案与 OTP 发送失败一致）。
func (s *RegisterService) SendRegisterOTP(ctx context.Context, email string) error {
	email = model.NormalizeEmail(email)
	if _, err := s.store.GetUserByEmail(ctx, email); err == nil {
		// 已注册：改发「账号已存在」提示邮件（防枚举口径：响应与正常发送一致）。
		// 同样先过 U2 两道闸门——§9.1「otp/send」行登记「重复提交由 60s 冷却 /
		// 每日 10 次两道闸门拦为 429」未按分支豁免，否则可对已注册邮箱无限制触发 SMTP 投递。
		releaseGate, err := s.otp.AcquireMailGate(ctx, email)
		if err != nil {
			return err
		}
		subject := "Account already exists"
		body := "An account with this email address already exists. Please sign in directly, or use \"forgot password\" if you cannot access it."
		if err := s.mailer.Send(ctx, email, subject, body); err != nil {
			releaseGate()
			logger.LFromContext(ctx).Warn("register: send account-exists notice failed",
				zap.String("email", logger.MaskEmail(email)), zap.Error(err))
			return apperr.ErrServiceUnavailable.WithMessage("email send failed")
		}
		return nil
	} else if !errors.Is(err, model.ErrUserNotFound) {
		return fmt.Errorf("register: check email for otp: %w", err)
	}
	_, err := s.otp.SendOTP(ctx, email, OTPPurposeRegister)
	return err
}

// Register 执行注册 Saga（CA 先行五步编排，U2/U4）：
//
//	① role/region/country/language 服务层校验（handler 层 Gin binding 已拦截，
//	   此处防御性复查）；密码强度/姓名同员工创建路径在服务层强制
//	② 邮箱唯一预检查（并发竞态由步骤⑤ 1062 兜底）→ OTP 核验（purpose=register，
//	   一致即消耗）→ 销售分配（supplier 跳过）
//	③ argon2id 哈希（签发前完成：弱输入直接 400，不产生孤儿证书）
//	④ PoP 验签（GETDEL 单次消耗 user:challenge:{nonce_id} + 公钥 RSA/模长/PKIX
//	   校验 + 双重哈希验签，U2）通过后才转 CA 签发——ca-svc 不接收 pop_signature
//	⑤ CA 先行签发（事务外调用，避免长事务持锁；两角色均即时签发）
//	⑥ 单事务写 users（cert 三字段/sales_id/sales_bound_at/role 随行直写）
//	   + 供应商 #31 outbox
//
// 失败语义：步骤⑤ 失败无残留不补偿（OTP 已消耗需重新发送）；步骤⑥ 失败
// （含 1062 邮箱冲突）→ Revoke 补偿吊销 → 5xx（1062 映射 409）；补偿吊销失败
// → ERROR + user_ca_compensation_failure_total + 审计（孤儿证书 MVP 接受残留）。
func (s *RegisterService) Register(ctx context.Context, req RegisterReq) (*RegisterResponse, error) {
	l := logger.LFromContext(ctx)

	// PoP 消息使用客户端原始 email 输入（与浏览器端签名口径一致）；存储与 OTP 键
	// 一律用归一化 email——先留原始值再归一化。
	rawEmail := req.Email
	req.Email = model.NormalizeEmail(req.Email)

	// ① 服务层值域校验（binding 层已拦截，此处防御性复查）
	if err := validateRegisterReq(&req); err != nil {
		return nil, err
	}

	// ② 邮箱唯一预检查 + OTP 核验
	if err := s.precheckEmailAndOTP(ctx, req); err != nil {
		return nil, err
	}

	// ③ 解析销售绑定（supplier 跳过，sales_id 恒 NULL，U3）
	sales, fallback, err := s.assignSales(ctx, req)
	if err != nil {
		return nil, err
	}

	// ③½ argon2id 哈希在签发前完成：弱输入已在 ① 拦截，此处仅可能为系统错误；
	// 此时无证书产生，不会留下需补偿的孤儿证书。
	newHash, err := model.HashPassword(req.Password)
	if err != nil {
		return nil, fmt.Errorf("register: hash password: %w", err)
	}

	// ④ PoP 验签（通过后才转 CA 签发）
	if err := s.verifyRegistrationPoP(ctx, req, rawEmail); err != nil {
		return nil, err
	}

	// ⑤ CA 先行签发（事务外，两角色均即时签发；失败无残留无需补偿）。
	// user_id 在注册事务开始「前」由应用层预生成（U4：先签发证书再写 user 记录）。
	userID := uuid.NewString()
	certID, certStatus, err := s.ca.Issue(ctx, userID, req.Email, req.PublicKeyPem)
	if err != nil {
		// E11：未登记 code 兜底必须输出携带原始 error 的审计（E9），单条落盘、随审计分流归档。
		return nil, auditGRPCFailure(l, userID, auditActionRegister, "user:"+userID, err).
			WithMessage("failed to issue certificate")
	}

	// ⑥ 单事务写 users + 供应商 #31 outbox（含失败补偿吊销与成功审计）
	return s.persistRegistration(ctx, registerPersistInput{
		req:          req,
		userID:       userID,
		certID:       certID,
		certStatus:   certStatus,
		passwordHash: newHash,
		sales:        sales,
		fallback:     fallback,
	})
}

// auditRegisterFailure 注册失败审计。user_id 语义（L26）：userID 非空（U4 预生成
// 之后才发生的失败，如证书签发失败）传内部 UUID；为空（UUID 预生成前的校验 / OTP /
// PoP / 销售分配失败）传 Pseudonymize 伪匿名标识——原始邮箱不进审计（GC46 / L21）。
// result 收敛 L19：rejected（校验拒绝，含 pop_invalid）/ failed（调用或落库失败）/
// pop_invalid（PoP 验签失败，L19 登记值）。
func (s *RegisterService) auditRegisterFailure(ctx context.Context, userID, email, result string) {
	id := userID
	if id == "" {
		id = logger.Pseudonymize(email)
	}
	logger.AuditFailure(logger.LFromContext(ctx), id, auditActionRegister, "user:"+id, result)
}

func statusByRole(role string) string {
	if role == jwtx.RoleSupplier {
		return model.UserStatusPendingReview // U20：供应商注册待审核
	}
	return model.UserStatusActive
}

// validateRegisterReq ① 服务层值域校验（binding 层已拦截，此处防御性复查）：
// 就地补缺省 role、trim 姓名；密码强度与姓名同员工创建路径（U25 / GC6）。
func validateRegisterReq(req *RegisterReq) error {
	if req.Role == "" {
		req.Role = jwtx.RoleCustomer // 缺省 customer（binding 层同口径）
	}
	if req.Role != jwtx.RoleCustomer && req.Role != jwtx.RoleSupplier {
		return apperr.ErrInvalidParam.WithMessage("role must be customer or supplier")
	}
	// 先按 int 值域校验再收窄 int8（int8() 位截断会绕过：int8(264)=8 命中区域 8）
	if !model.ValidRegionIDInt(req.RegionID) {
		return apperr.ErrInvalidParam.WithMessage("invalid region_id")
	}
	if !model.ValidCountry(req.Country) {
		return apperr.ErrInvalidParam.WithMessage("invalid country code")
	}
	if !model.ValidLanguage(req.Language) {
		return apperr.ErrInvalidParam.WithMessage("invalid language")
	}
	// 密码强度与姓名在注册入口服务层强制（与员工创建 U18 同款，
	// 不单独悬在 handler binding 上；U25：10–128 字符且字母+数字）
	if !model.ValidPassword(req.Password) {
		return apperr.ErrInvalidParam.WithMessage("password too weak: 10-128 characters containing letters and digits")
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > model.MaxNameLen {
		return apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
	}
	return nil
}

// precheckEmailAndOTP ② 邮箱唯一预检查（快速失败：不消耗 OTP、不调 ca-svc）+ OTP 核验
// （purpose=register；一致即消耗；AppError 透传 400，基础设施错误 5xx）。失败按
// rejected / failed 落审计（L19 取值）。
func (s *RegisterService) precheckEmailAndOTP(ctx context.Context, req RegisterReq) error {
	if existing, err := s.store.GetUserByEmail(ctx, req.Email); err == nil {
		s.auditRegisterFailure(ctx, existing.ID, req.Email, "rejected")
		return apperr.ErrFailedPrecondition.WithMessage("email already exists")
	} else if !errors.Is(err, model.ErrUserNotFound) {
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return fmt.Errorf("register: check email: %w", err)
	}

	if err := s.otp.VerifyOTP(ctx, req.Email, req.Code, OTPPurposeRegister); err != nil {
		if errors.Is(err, apperr.ErrServiceUnavailable) {
			// Redis 故障（U2「Redis 故障分支」）：基础设施失败，fail-closed 503 透传，
			// 不得记成 rejected（那是客户端输入问题）。
			s.auditRegisterFailure(ctx, "", req.Email, "failed")
			return err
		}
		if _, ok := errors.AsType[*apperr.AppError](err); ok {
			s.auditRegisterFailure(ctx, "", req.Email, "rejected")
			return err
		}
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return fmt.Errorf("register: verify OTP: %w", err)
	}
	return nil
}

// assignSales ③ 销售绑定解析：supplier 跳过（sales_id 恒 NULL，U3），
// 其余走 U3 显式工号 / U8 自动分配（回退标志用于响应 CL62 提示）。
func (s *RegisterService) assignSales(ctx context.Context, req RegisterReq) (string, bool, error) {
	if req.Role != jwtx.RoleCustomer {
		return "", false, nil
	}
	sales, fallback, err := s.assigner.Assign(ctx, req.Email, req.Language, req.SalesEmployeeNo)
	if err != nil {
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return "", false, fmt.Errorf("register: assign sales: %w", err)
	}
	return sales, fallback, nil
}

// verifyRegistrationPoP ④ PoP 验签（U2：GETDEL 单次消耗 nonce + 公钥校验 + 双重哈希
// 验签）——通过后才转 CA 签发。nonce_id 缺失 / 已消费 / 验签失败一律 400
// （验签失败审计 result=pop_invalid，L19）。rawEmail 为归一化前的客户端原值，与浏览器
// 端签名口径一致。
func (s *RegisterService) verifyRegistrationPoP(ctx context.Context, req RegisterReq, rawEmail string) error {
	if req.NonceID == "" {
		return apperr.ErrInvalidParam.WithMessage("nonce_id is required")
	}
	nonce, ok, err := s.challenge.Consume(ctx, req.NonceID)
	if err != nil {
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return fmt.Errorf("register: consume nonce: %w", err)
	}
	if !ok {
		return apperr.ErrInvalidParam.WithMessage("nonce_id is invalid or has been consumed")
	}
	if err := VerifyPoP(rawEmail, req.PublicKeyPem, nonce, req.PopSignature); err != nil {
		s.auditRegisterFailure(ctx, "", req.Email, "pop_invalid")
		return apperr.ErrInvalidParam.WithMessage("invalid proof of possession")
	}
	return nil
}

// registerPersistInput ⑥ 落库编排入参：⑤ 已产生的签发结果与 ①–④ 的派生成分。
type registerPersistInput struct {
	req          RegisterReq
	userID       string
	certID       string
	certStatus   string
	passwordHash string
	sales        string
	fallback     bool
}

// persistRegistration ⑥ 单事务：INSERT users + 供应商 #31 outbox（谁持有事务谁 Append）。
// 事务失败（含 1062 邮箱冲突）→ Revoke 补偿吊销 → 5xx（1062 映射 409）；补偿吊销失败
// → ERROR + user_ca_compensation_failure_total + 审计（孤儿证书 MVP 接受残留）。
// 事务内并发销售复核失败时清空 sales_id 并置回退标志，响应随之透传（CL62）。
func (s *RegisterService) persistRegistration(ctx context.Context, in registerPersistInput) (*RegisterResponse, error) {
	l := logger.LFromContext(ctx)
	req := in.req
	sales, fallback := in.sales, in.fallback
	now := time.Now()
	u := buildRegisterUser(req, in.userID, in.certID, in.certStatus, in.passwordHash, now, sales)

	// #31 事件的 target_user_ids 在开事务前本地解析（N18 发布方解析口径，缩短事务）
	var adminIDs []string
	var err error
	if req.Role == jwtx.RoleSupplier {
		adminIDs, err = s.store.GetUserIDsByRoles(ctx, []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}, true)
		if err != nil {
			s.compensateRegistrationCert(ctx, in, "failed")
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create user, please try again later")
		}
	}

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		// 最终写入前以共享锁复核销售仍 active；并发禁用后不得把新客户绑定到失效销售。
		if u.Role == jwtx.RoleCustomer && u.SalesID != nil {
			active, err := s.store.EnsureActiveSalesTx(ctx, tx, *u.SalesID)
			if err != nil {
				return err
			}
			if !active {
				u.SalesID = nil
				u.SalesBoundAt = nil
				sales = ""
				fallback = true
			}
		}
		if err := s.store.CreateUserTx(ctx, tx, u); err != nil {
			return err
		}
		if u.Role == jwtx.RoleSupplier {
			return appendSupplierRegistrationSubmitted(ctx, tx, u.ID, u.Email, u.Name, adminIDs...)
		}
		return nil
	}); err != nil {
		l.Error("register: create user failed",
			zap.String("email", logger.MaskEmail(req.Email)), zap.Error(err))
		s.compensateRegistrationCert(ctx, in, "failed")
		if errors.Is(err, model.ErrEmailDuplicate) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("email already exists")
		}
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create user, please try again later")
	}

	logger.AuditWithFields(l, in.userID, auditActionRegister, "user:"+in.userID, "success",
		zap.String("role", u.Role))
	if u.Role == jwtx.RoleSupplier {
		// U11 / L18：供应商注册提交另落一行（action=supplier_registration_submitted），
		// 与 #31 事件同源同语义；审计 user_id 有内部 UUID 一律传 UUID（L26）。
		logger.Audit(l, in.userID, auditActionSupplierRegistrationSubmitted, "supplier:"+in.userID, "success")
	}
	return &RegisterResponse{
		UserID:            in.userID,
		Role:              u.Role,
		Status:            u.Status,
		CertID:            in.certID,
		SalesID:           sales,
		SalesBindFallBack: fallback,
	}, nil
}

// compensateRegistrationCert 步骤⑥ 失败后的证书补偿吊销（复用 compensateRevoke 统一出口，
// certadmin 补发路径同款）；成功补偿后按业务原因补记失败审计。
// context.WithoutCancel 剥离请求取消——写入失败常伴随客户端断连，补偿必须独立完成
// （3s 上限由 client 拦截器兜底）；operator 记 userID 便于追踪。
func (s *RegisterService) compensateRegistrationCert(ctx context.Context, in registerPersistInput, reason string) {
	if compensateRevoke(context.WithoutCancel(ctx), s.ca, compensateTarget{
		certID:   in.certID,
		reason:   revokeReasonUserWriteFailed,
		operator: in.userID,
		action:   auditActionRegister,
		resource: "user:" + in.userID,
		extra:    []zap.Field{zap.String("email", logger.MaskEmail(in.req.Email))},
	}) == nil {
		logger.AuditFailure(logger.LFromContext(ctx), in.userID, auditActionRegister, "user:"+in.userID, reason)
	}
}

// buildRegisterUser 组装 users 行：cert 三字段/sales_id/sales_bound_at/role 随行直写
// （certStatus 取 IssueCertificate 响应 status，签发即 active，CA2 / U4——
// 不硬编码「签发即 active」）；sales 分配成功（显式或自动）同写 sales_bound_at
// （U3/U8 业绩因子 90 天窗口的聚合依据）；CreatedAt 留零值由数据库 DEFAULT 填充。
func buildRegisterUser(req RegisterReq, userID, certID, certStatus, passwordHash string, now time.Time, sales string) *model.User {
	u := &model.User{
		ID:           userID,
		Email:        req.Email,
		Name:         req.Name,
		PasswordHash: passwordHash,
		RegionID:     int16(req.RegionID),
		Country:      req.Country,
		Language:     req.Language,
		Role:         req.Role,
		Status:       statusByRole(req.Role),
		CertID:       &certID,
		CertStatus:   &certStatus,
		CertIssuedAt: &now,
	}
	if sales != "" {
		u.SalesID = &sales
		u.SalesBoundAt = &now
	}
	return u
}
