package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

const (
	auditActionRegister         = "register"
	revokeReasonUserWriteFailed = "user_write_failed" // 补偿吊销原因（步骤⑤ 失败路径）
)

// otpVerifier 是注册 Saga 需要的 OTP 核验能力（*OTPService 满足该接口，窄接口便于 mock）。
type otpVerifier interface {
	VerifyOTP(ctx context.Context, email, code string) error
}

// salesAssigner 是注册 Saga 需要的销售分配能力（*Assigner 满足该接口，窄接口便于 mock）。
type salesAssigner interface {
	Assign(ctx context.Context, email, language, salesNo string) (string, bool, error)
}

// RegisterService 编排注册 Saga（U4：CA 先行五步 + 失败补偿吊销）。
type RegisterService struct {
	store    store.Store
	ca       client.Client
	otp      otpVerifier
	assigner salesAssigner
	withTx   TxFunc
}

type RegisterReq struct {
	Email        string
	Password     string
	Name         string
	Country      string
	RegionID     int
	Language     string
	PublicKeyPem string
	Role         string
	SalesNO      string
	Code         string
}

type RegisterResponse struct {
	UserID            string `json:"user_id"`
	Email             string `json:"email"`
	CertID            string `json:"cert_id"`
	SalesID           string `json:"sales_id"`
	SalesBindFallBack bool   `json:"sales_bind_fallback"`
}

func NewRegisterService(store store.Store, ca client.Client, otp otpVerifier, assigner salesAssigner, withTx TxFunc) *RegisterService {
	return &RegisterService{
		store:    store,
		ca:       ca,
		otp:      otp,
		assigner: assigner,
		withTx:   withTx,
	}
}

// Register 执行注册 Saga（CA 先行五步编排，requirements.md U4 / ganfanon.md §5.1）：
//
//	① role/region/country/language 服务层校验（handler 层 Gin binding 已拦截，
//	   此处防御性复查）；密码强度/姓名同员工创建路径在服务层强制（validPassword/
//	   maxNameLen，不单独依赖 handler binding）
//	② 邮箱唯一预检查（并发竞态由步骤⑤ 1062 兜底）→ OTP 核验（非消耗读）
//	③ 解析销售绑定（supplier 跳过，sales_id 恒 NULL）
//	③½ bcrypt 哈希（签发前完成：超长密码直接 400，不产生孤儿证书）
//	④ CA 先行签发（事务外调用，避免长事务持锁；两角色均即时签发）
//	⑤ 单事务写 users（cert 三字段/sales_id/role 随行直写）+ 供应商 #31 outbox
//
// 失败语义：步骤④ 失败无残留不补偿（OTP 已消耗需重新发送）；步骤⑤ 失败
// （含 1062 邮箱冲突）→ Revoke 补偿吊销 → 5xx（1062 映射 409）；补偿吊销失败
// → ERROR + user_ca_compensation_failure_total + 审计（孤儿证书二期定时清理）。
func (s *RegisterService) Register(ctx context.Context, req RegisterReq) (*RegisterResponse, error) {
	l := logger.LFromContext(ctx)

	// 邮箱入口归一化：唯一预检查/OTP 键/落库/审计同一口径，
	// 否则大小写变体可绕过 uk_email 形成双账号（与 SendOTP 归一化配套）
	req.Email = model.NormalizeEmail(req.Email)

	// ① 服务层校验（binding 层已拦截，此处防御性复查）
	if req.Role == "" {
		req.Role = model.RoleCustomer // 缺省 customer（binding 层同口径）
	}
	if req.Role != model.RoleCustomer && req.Role != model.RoleSupplier {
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
	// 不单独悬在 handler binding 上）
	if !validPassword(req.Password) {
		return nil, apperr.ErrInvalidParam.WithMessage("password too weak: at least 8 characters containing letters and digits")
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > maxNameLen {
		return nil, apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
	}

	// ② 邮箱唯一预检查（快速失败：不消耗 OTP、不调 ca-svc）
	if _, err := s.store.GetUserByEmail(ctx, req.Email); err == nil {
		s.auditRegisterFailure(ctx, "", req.Email, "email_already_exists")
		return nil, apperr.ErrFailedPrecondition.WithMessage("email already exists")
	} else if !errors.Is(err, model.ErrUserNotFound) {
		s.auditRegisterFailure(ctx, "", req.Email, "internal_error")
		return nil, fmt.Errorf("register: check email: %w", err)
	}

	// ② 核验 OTP（非消耗读，成功才 DEL；AppError 透传 400，基础设施错误 5xx）
	if err := s.otp.VerifyOTP(ctx, req.Email, req.Code); err != nil {
		s.auditRegisterFailure(ctx, "", req.Email, "otp_verify_failed")
		if _, ok := errors.AsType[*apperr.AppError](err); ok {
			return nil, err
		}
		return nil, fmt.Errorf("register: verify OTP: %w", err)
	}

	// ③ 解析销售绑定（supplier 跳过，sales_id 恒 NULL）
	sales := ""
	fallback := false
	if req.Role == model.RoleCustomer {
		var err error
		sales, fallback, err = s.assigner.Assign(ctx, req.Email, req.Language, req.SalesNO)
		if err != nil {
			s.auditRegisterFailure(ctx, "", req.Email, "sales_assign_failed")
			return nil, fmt.Errorf("register: assign sales: %w", err)
		}
	}

	// bcrypt 哈希在签发前完成：密码超长（>72 字节，bcrypt 上限）直接 400，
	// 此时尚无证书，不会产生需补偿的孤儿证书。
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, apperr.ErrInvalidParam.WithMessage("password is too long (72 bytes max)")
	}

	// ④ CA 先行签发（事务外，两角色均即时签发；失败无残留无需补偿）
	userID := uuid.NewString()
	certID, certStatus, err := s.ca.Issue(ctx, userID, req.Email, req.PublicKeyPem)
	if err != nil {
		s.auditRegisterFailure(ctx, userID, req.Email, "issue_certificate_failed")
		// E11：gRPC 出站一律用 FromGRPCErrorWithFallback；fellBack=true（未登记 code 兜底
		// ErrInternal）必须留 WARN 痕迹，否则未登记 code 静默 500 无痕（E9）。
		// AuditFailure 无附加字段位（L15），原始 error 走配对业务日志，二者以 trace_id 关联。
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			logger.LFromContext(ctx).Warn("register: issue certificate fell back to ErrInternal",
				zap.Error(err), zap.String("trace_hint", "see preceding audit"))
		}
		return nil, appErr.WithMessage("failed to issue certificate")
	}

	u := buildRegisterUser(req, userID, certID, certStatus, string(newHash), time.Now(), sales)

	// compensate 步骤⑤ 失败后的证书补偿吊销（复用 compensateRevoke 统一补偿出口，
	// certadmin 补发路径同款）；成功补偿的失败审计由本闭包按业务原因补记。
	// revokeCtx 用 context.WithoutCancel 剥离请求取消——写入失败常伴随客户端断连，
	// 补偿必须独立完成（3s 上限由 client 拦截器兜底）；operator 记 userID 便于追踪。
	revokeCtx := context.WithoutCancel(ctx)
	compensate := func(reason string) {
		if compensateRevoke(revokeCtx, s.ca, certID, revokeReasonUserWriteFailed, userID,
			auditActionRegister, "user:"+userID, zap.String("email", req.Email)) == nil {
			logger.AuditFailure(l, userID, auditActionRegister, "user:"+userID, reason)
		}
	}

	// #31 事件的 target_user_ids 在开事务前本地解析（N18 发布方解析口径，缩短事务）
	var adminIDs []string
	if req.Role == model.RoleSupplier {
		adminIDs, err = s.store.GetUserIDsByRoles(ctx, []string{model.RoleAdmin, model.RoleSeniorAdmin}, true)
		if err != nil {
			compensate("resolve_target_failed")
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create user, please try again later")
		}
	}

	// ⑤ 单事务：INSERT users + 供应商 #31 outbox（谁持有事务谁 Append）
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := s.store.CreateUserTx(ctx, tx, u); err != nil {
			return err
		}
		if u.Role == model.RoleSupplier {
			return appendSupplierRegistrationSubmitted(ctx, tx, u.ID, u.Email, u.Name, adminIDs...)
		}
		return nil
	}); err != nil {
		l.Error("register: create user failed",
			zap.String("email", req.Email), zap.Error(err))
		compensate("create_user_failed")
		if errors.Is(err, model.ErrEmailDuplicate) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("email already exists")
		}
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create user, please try again later")
	}

	logger.AuditWithFields(l, userID, auditActionRegister, "user:"+userID, "success",
		zap.String("field", req.Email))
	return &RegisterResponse{
		UserID:            userID,
		Email:             req.Email,
		CertID:            certID,
		SalesID:           sales,
		SalesBindFallBack: fallback,
	}, nil
}

// auditRegisterFailure 注册失败审计。user_id 语义（L26）：userID 非空（U4 预生成
// 之后才发生的失败，如证书签发失败）传内部 UUID；为空（UUID 预生成前的校验 / OTP /
// 销售分配失败）传 Pseudonymize 伪匿名标识——原始邮箱不进审计（GC46 / L21）。
func (s *RegisterService) auditRegisterFailure(ctx context.Context, userID, email, result string) {
	id := userID
	if id == "" {
		id = logger.Pseudonymize(email)
	}
	logger.AuditFailure(logger.LFromContext(ctx), id, auditActionRegister, "user:"+id, result)
}

func statusByRole(role string) string {
	if role == model.RoleSupplier {
		return model.UserStatusPendingReview // U20：供应商注册待审核
	}
	return model.UserStatusActive
}

// buildRegisterUser 组装 users 行：cert 三字段/sales_id/role 随行直写
//（certStatus 取 IssueCertificate 响应 status，签发即 active，CA2 / U4——
// 不硬编码「签发即 active」）；
// SalesID 无候选时留 nil → 列 NULL（前台提示人工后补）；
// CreatedAt 留零值由数据库 DEFAULT 填充（InsertRow 零值跳过）。
func buildRegisterUser(req RegisterReq, userID, certID, certStatus, passwordHash string, certIssuedAt time.Time, sales string) *model.User {
	u := &model.User{
		ID:           userID,
		Email:        req.Email,
		Name:         req.Name,
		PasswordHash: passwordHash,
		RegionID:     int8(req.RegionID),
		Country:      req.Country,
		Language:     req.Language,
		Role:         req.Role,
		Status:       statusByRole(req.Role),
		CertID:       &certID,
		CertStatus:   &certStatus,
		CertIssuedAt: &certIssuedAt,
	}
	if sales != "" {
		u.SalesID = &sales
	}
	return u
}
