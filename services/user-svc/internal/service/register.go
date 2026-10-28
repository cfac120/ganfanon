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
//	③ bcrypt → argon2id 哈希（签发前完成：弱输入直接 400，不产生孤儿证书）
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

	// ① 服务层校验（binding 层已拦截，此处防御性复查）
	if req.Role == "" {
		req.Role = jwtx.RoleCustomer // 缺省 customer（binding 层同口径）
	}
	if req.Role != jwtx.RoleCustomer && req.Role != jwtx.RoleSupplier {
		return nil, apperr.ErrInvalidParam.WithMessage("role must be customer or supplier")
	}
	// 先按 int 值域校验再收窄 int8（int8() 位截断会绕过：int8(264)=8 命中区域 8）
	if !model.ValidRegionIDInt(req.RegionID) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid region_id")
	}
	if !model.ValidCountry(req.Country) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid country code")
	}
	if !model.ValidLanguage(req.Language) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid language")
	}
	// 密码强度与姓名在注册入口服务层强制（与员工创建 U18 同款，
	// 不单独悬在 handler binding 上；U25：min 10 且字母+数字）
	if !model.ValidPassword(req.Password) {
		return nil, apperr.ErrInvalidParam.WithMessage("password too weak: at least 10 characters containing letters and digits")
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > model.MaxNameLen {
		return nil, apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
	}

	// ② 邮箱唯一预检查（快速失败：不消耗 OTP、不调 ca-svc）
	if existing, err := s.store.GetUserByEmail(ctx, req.Email); err == nil {
		s.auditRegisterFailure(ctx, existing.ID, req.Email, "rejected")
		return nil, apperr.ErrFailedPrecondition.WithMessage("email already exists")
	} else if !errors.Is(err, model.ErrUserNotFound) {
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return nil, fmt.Errorf("register: check email: %w", err)
	}

	// ② 核验 OTP（purpose=register；一致即消耗；AppError 透传 400，基础设施错误 5xx）
	if err := s.otp.VerifyOTP(ctx, req.Email, req.Code, OTPPurposeRegister); err != nil {
		if _, ok := errors.AsType[*apperr.AppError](err); ok {
			s.auditRegisterFailure(ctx, "", req.Email, "rejected")
			return nil, err
		}
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return nil, fmt.Errorf("register: verify OTP: %w", err)
	}

	// ③ 解析销售绑定（supplier 跳过，sales_id 恒 NULL，U3）
	sales := ""
	fallback := false
	if req.Role == jwtx.RoleCustomer {
		var err error
		sales, fallback, err = s.assigner.Assign(ctx, req.Email, req.Language, req.SalesEmployeeNo)
		if err != nil {
			s.auditRegisterFailure(ctx, "", req.Email, "failed")
			return nil, fmt.Errorf("register: assign sales: %w", err)
		}
	}

	// ③½ argon2id 哈希在签发前完成：弱输入已在 ① 拦截，此处仅可能为系统错误；
	// 此时无证书产生，不会留下需补偿的孤儿证书。
	newHash, err := model.HashPassword(req.Password)
	if err != nil {
		return nil, fmt.Errorf("register: hash password: %w", err)
	}

	// ④ PoP 验签（U2：GETDEL 单次消耗 nonce + 公钥校验 + 双重哈希验签）——
	// 通过后才转 CA 签发。nonce_id 缺失 / 已消费 / 验签失败一律 400
	//（验签失败审计 result=pop_invalid，L19）。
	if req.NonceID == "" {
		return nil, apperr.ErrInvalidParam.WithMessage("nonce_id is required")
	}
	nonce, ok, err := s.challenge.Consume(ctx, req.NonceID)
	if err != nil {
		s.auditRegisterFailure(ctx, "", req.Email, "failed")
		return nil, fmt.Errorf("register: consume nonce: %w", err)
	}
	if !ok {
		return nil, apperr.ErrInvalidParam.WithMessage("nonce_id is invalid or has been consumed")
	}
	if err := VerifyPoP(rawEmail, req.PublicKeyPem, nonce, req.PopSignature); err != nil {
		s.auditRegisterFailure(ctx, "", req.Email, "pop_invalid")
		return nil, apperr.ErrInvalidParam.WithMessage("invalid proof of possession")
	}

	// ⑤ CA 先行签发（事务外，两角色均即时签发；失败无残留无需补偿）。
	// user_id 在注册事务开始「前」由应用层预生成（U4：先签发证书再写 user 记录）。
	userID := uuid.NewString()
	certID, certStatus, err := s.ca.Issue(ctx, userID, req.Email, req.PublicKeyPem)
	if err != nil {
		// E11：gRPC 出站一律用 FromGRPCErrorWithFallback；fellBack=true（未登记 code 兜底
		// ErrInternal）必须输出携带原始 error 的 WARN 审计（E9），单条落盘、随审计分流
		// 与 365 天保留策略归档，不再拆成「审计 + 配对业务 WARN」两条。
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			logger.AuditFailureWithFields(logger.LFromContext(ctx), userID,
				auditActionRegister, "user:"+userID, "failed", zap.Error(err))
		} else {
			s.auditRegisterFailure(ctx, userID, req.Email, "failed")
		}
		return nil, appErr.WithMessage("failed to issue certificate")
	}

	now := time.Now()
	u := buildRegisterUser(req, userID, certID, certStatus, newHash, now, sales)

	// compensate 步骤⑥ 失败后的证书补偿吊销（复用 compensateRevoke 统一补偿出口，
	// certadmin 补发路径同款）；成功补偿的失败审计由本闭包按业务原因补记。
	// revokeCtx 用 context.WithoutCancel 剥离请求取消——写入失败常伴随客户端断连，
	// 补偿必须独立完成（3s 上限由 client 拦截器兜底）；operator 记 userID 便于追踪。
	revokeCtx := context.WithoutCancel(ctx)
	compensate := func(reason string) {
		if compensateRevoke(revokeCtx, s.ca, certID, revokeReasonUserWriteFailed, userID,
			auditActionRegister, "user:"+userID, zap.String("email", logger.MaskEmail(req.Email))) == nil {
			logger.AuditFailure(l, userID, auditActionRegister, "user:"+userID, reason)
		}
	}

	// #31 事件的 target_user_ids 在开事务前本地解析（N18 发布方解析口径，缩短事务）
	var adminIDs []string
	if req.Role == jwtx.RoleSupplier {
		adminIDs, err = s.store.GetUserIDsByRoles(ctx, []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}, true)
		if err != nil {
			compensate("failed")
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create user, please try again later")
		}
	}

	// ⑥ 单事务：INSERT users + 供应商 #31 outbox（谁持有事务谁 Append）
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
		compensate("failed")
		if errors.Is(err, model.ErrEmailDuplicate) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("email already exists")
		}
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create user, please try again later")
	}

	logger.AuditWithFields(l, userID, auditActionRegister, "user:"+userID, "success",
		zap.String("role", u.Role))
	if u.Role == jwtx.RoleSupplier {
		// U11 / L18：供应商注册提交另落一行（action=supplier_registration_submitted），
		// 与 #31 事件同源同语义；审计 user_id 有内部 UUID 一律传 UUID（L26）。
		logger.Audit(l, userID, auditActionSupplierRegistrationSubmitted, "supplier:"+userID, "success")
	}
	return &RegisterResponse{
		UserID:            userID,
		Role:              u.Role,
		Status:            u.Status,
		CertID:            certID,
		SalesID:           sales,
		SalesBindFallBack: fallback,
	}, nil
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
