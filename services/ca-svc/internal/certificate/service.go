package certificate

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	// MinRSAKeyBits 是 RSA 公钥的最低允许位数。
	MinRSAKeyBits = 2048
)

// Service 实现 proto 定义的 CertificateServiceServer 接口。
// 嵌入 UnimplementedCAServiceServer 保证向前兼容：proto 新增 RPC 方法不会导致编译错误。
type Service struct {
	ca.UnimplementedCertificateServiceServer
	store    Store
	cache    Cache
	rootCert *x509.Certificate
	rootKey  *rsa.PrivateKey
}

// NewService 创建 Service 实例，所有依赖由外部注入。
func NewService(store Store, cache Cache, rootCert *x509.Certificate, rootKey *rsa.PrivateKey) *Service {
	return &Service{
		store:    store,
		cache:    cache,
		rootCert: rootCert,
		rootKey:  rootKey,
	}
}

// =============================================================================
// gRPC Handler
// =============================================================================

func (s *Service) IssueCertificate(ctx context.Context, req *ca.IssueCertificateRequest) (*ca.IssueCertificateResponse, error) {
	log := logger.LFromContext(ctx)

	log.Debug("IssueCertificate: start",
		zap.String("user_id", req.UserId),
		zap.String("email", req.Email),
		zap.Int("key_len", len(req.PublicKeyPem)),
	)

	usrPublicKey, err := parsePublicKeyPEM(log, []byte(req.PublicKeyPem))
	if err != nil {
		log.Warn("IssueCertificate: invalid public key", zap.Error(err))
		return nil, status.Errorf(codes.InvalidArgument, "ca-svc: invalid public key: %v", err)
	}

	// 校验公钥强度：拒绝弱密钥
	if rsaPub, ok := usrPublicKey.(*rsa.PublicKey); !ok {
		return nil, status.Error(codes.InvalidArgument, "ca-svc: only RSA keys are supported")
	} else if rsaPub.N.BitLen() < MinRSAKeyBits {
		return nil, status.Errorf(codes.InvalidArgument,
			"ca-svc: RSA key size %d bits is below minimum %d bits", rsaPub.N.BitLen(), MinRSAKeyBits)
	}

	certid := fmt.Sprintf("CERT-%s", uuid.New().String())
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		log.Error("IssueCertificate: generate serial failed", zap.Error(err))
		return nil, status.Error(codes.Internal, "ca-svc: generate serial number failed")
	}
	now := time.Now()
	plate := &x509.Certificate{
		PublicKey:    usrPublicKey,
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: req.UserId,
		},
		// NotBefore 回拨 5 分钟：容忍客户端/调用方时钟轻微偏快导致的 "not yet valid"
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(1, 0, 0),
		IsCA:                  false,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		EmailAddresses:        []string{req.Email},
	}
	certDer, err := x509.CreateCertificate(rand.Reader, plate, s.rootCert, usrPublicKey, s.rootKey)
	if err != nil {
		log.Error("IssueCertificate: CreateCertificate failed", zap.Error(err))
		logger.AuditFailure(log, req.UserId, "issue_cert", "cert:N/A", "failed")
		// 不向调用方泄露内部错误细节，仅日志保留完整 err
		return nil, status.Error(codes.Internal, "ca-svc: create certificate failed")
	}
	certPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDer})
	certRecord := &CertRecord{
		CertID:         certid,
		UserID:         req.UserId,
		Email:          req.Email,
		PublicKeyPEM:   req.PublicKeyPem,
		CertificatePEM: string(certPem),
		SerialNumber:   serial.String(),
		Status:         "active",
		IssuedAt:       now,
		// CA7 / CA3 ④ / CA9 as-of：X.509 模板有效期即落库口径（CA2「1 年、NotBefore 回拨 5 分钟」）
		NotBefore:      plate.NotBefore,
		NotAfter:       plate.NotAfter,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	err = s.store.Insert(ctx, certRecord)
	if err != nil {
		log.Error("IssueCertificate: store.Insert failed",
			zap.String("cert_id", certid),
			zap.String("user_id", req.UserId),
			zap.Error(err),
		)
		logger.AuditFailure(log, req.UserId, "issue_cert", "cert:"+certid, "failed")
		// 依赖层写入失败属可恢复的瞬时错误 → Unavailable（调用方可据此决策）
		return nil, status.Error(codes.Unavailable, "ca-svc: insert certificate failed")
	}

	log.Info("IssueCertificate: success",
		zap.String("cert_id", certid),
		zap.String("serial", serial.String()),
		zap.String("user_id", req.UserId),
	)
	logger.Audit(log, req.UserId, "issue_cert", "cert:"+certid, "success")
	CACertificatesIssuedTotal.Inc()
	return &ca.IssueCertificateResponse{
		CertId:         certid,
		CertificatePem: string(certPem),
		Status:         ca.CertificateStatus_CERTIFICATE_STATUS_ACTIVE,
	}, nil
}

func (s *Service) VerifySignature(ctx context.Context, req *ca.VerifySignatureRequest) (*ca.VerifySignatureResponse, error) {
	log := logger.LFromContext(ctx)

	record, err := s.findCertRecord(ctx, log, req.CertId)
	if err != nil {
		logger.AuditFailure(log, "-", "verify_cert", "cert:"+req.CertId, "failed")
		CASignatureVerificationsTotal.WithLabelValues("failed").Inc()
		return nil, err
	}

	response := &ca.VerifySignatureResponse{}

	if record == nil {
		log.Info("VerifySignature: CertRecord not found",
			zap.String("cert_id", req.CertId),
		)
		// CA3 ①：记录不存在 → FailedPrecondition（业务拒绝，不计入熔断、不触发重试；
		// §9.1 verify 行与 U21 ② 的 409 分支依赖本语义）
		logger.Audit(log, "-", "verify_cert", "cert:"+req.CertId, "rejected")
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		return nil, status.Error(codes.FailedPrecondition, "certificate not found")
	}

	// CA9：显式传入 verify_at 即历史签章重验（as-of 判定），走四点修正分支；
	// 缺省（nil）= 当前时刻，实时判定走 CA3 四段无条件递进、现状不变。
	if req.VerifyAt != nil {
		return s.verifyAsOf(log, req, record)
	}

	// Redis CRL 优先：快速路径，Redis 不可用时降级到 MySQL。
	isRevoked, crlErr := s.cache.IsRevoked(ctx, record.SerialNumber)
	if crlErr != nil {
		log.Warn("CRL check degraded to mysql", zap.String("cert_id", req.CertId))
		CACRLFallbackTotal.Inc()
	}
	if isRevoked {
		log.Info("VerifySignature: certificate revoked (CRL)",
			zap.String("cert_id", req.CertId),
		)
		logger.Audit(log, record.UserID, "verify_cert", "cert:"+req.CertId, "rejected")
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		response.Reason = "certificate revoked"
		return response, nil
	}

	// MySQL status 兜底：吊销已完成 MySQL UPDATE 但 Redis CRL 尚未同步时生效。
	if record.Status == "revoked" {
		log.Info("VerifySignature: certificate revoked (MySQL fallback)",
			zap.String("cert_id", req.CertId),
		)
		logger.Audit(log, record.UserID, "verify_cert", "cert:"+req.CertId, "rejected")
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		response.Reason = "certificate revoked"
		return response, nil
	}

	// 证书有效期检查：过期或尚未生效的证书不应通过验签。result 收敛为 rejected（CA3），
	// 具体类别只进 reason 自由文本与审计附加字段，调用方不得按文案分支。
	if reason := checkCertValidity(record.CertificatePEM); reason != "" {
		log.Info("VerifySignature: "+reason,
			zap.String("cert_id", req.CertId),
		)
		logger.AuditWithFields(log, record.UserID, "verify_cert", "cert:"+req.CertId, "rejected",
			zap.String("validity_check", reason))
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		response.Reason = formatCertValidityReason(reason)
		return response, nil
	}

	s.verifyWithStoredKey(log, req, record, response)
	return response, nil
}

// verifyWithStoredKey 解析证书记录内的公钥并执行验签——公式不变（CA3 ④ / CT3 ③：
// 签名覆盖 SHA256(document_hash)，服务端先对 document_hash 做一次 SHA-256 再验签），
// 并负责写 verify_cert 审计与 ca_signature_verifications_total 指标。
// 实时（CA3）与 as-of（CA9）两条判定路径共用本段。
func (s *Service) verifyWithStoredKey(log *zap.Logger, req *ca.VerifySignatureRequest, record *CertRecord, response *ca.VerifySignatureResponse) {
	// 各分支保留独立的操作日志，审计收敛为单次调用。
	// result 口径（CA3）：通过 success；签名与哈希不匹配 signature_invalid；其余拒绝类 rejected。
	auditResult := "success"
	pubKey, parseErr := parsePublicKeyPEM(log, []byte(record.PublicKeyPEM))
	if parseErr != nil {
		log.Warn("VerifySignature: invalid public key in record",
			zap.String("cert_id", req.CertId),
			zap.Error(parseErr),
		)
		response.Reason = "invalid public key in certificate record"
		auditResult = "rejected"
	} else if rsaPubKey, ok := pubKey.(*rsa.PublicKey); !ok {
		log.Warn("VerifySignature: public key is not RSA",
			zap.String("cert_id", req.CertId),
		)
		response.Reason = "public key is not RSA"
		auditResult = "rejected"
	} else {
		digest := sha256.Sum256(req.DocumentHash)
		if err := rsa.VerifyPKCS1v15(rsaPubKey, crypto.SHA256, digest[:], req.Signature); err != nil {
			log.Warn("VerifySignature: signature verification failed",
				zap.String("cert_id", req.CertId),
			)
			response.Reason = "signature verification failed"
			auditResult = "signature_invalid"
		} else {
			response.Valid = true
			response.Reason = ""
		}
	}

	logger.Audit(log, record.UserID, "verify_cert", "cert:"+req.CertId, auditResult)
	CASignatureVerificationsTotal.WithLabelValues(auditResult).Inc()
}

// verifyAsOf 执行 CA9 历史签章重验（as-of 判定）：显式传入 verify_at 时对 CA3 四段做四点修正。
// ① 跳过第 ② 段 Redis CRL（CRL 无时间维度，命中只代表「当前已吊销」，不代表 verify_at 时刻已吊销）；
// ② 第 ③ 段改判 revoked_at 列（revoked_at ≤ verify_at → 拒；缺失或晚于 verify_at → 放行，不看当前 status）；
// ③ 第 ④ 段有效期以 not_before ≤ verify_at ≤ not_after 判（读 000003 新增两列），验签公式不变；
// ④ 两列为零值（存量未回填）→ FailedPrecondition + WARN，绝不按零值判「尚未生效 / 已过期」。
func (s *Service) verifyAsOf(log *zap.Logger, req *ca.VerifySignatureRequest, record *CertRecord) (*ca.VerifySignatureResponse, error) {
	verifyAt := req.VerifyAt.AsTime()
	response := &ca.VerifySignatureResponse{}

	// ② 第 ③ 段改判：吊销时间不晚于 verify_at 才构成「该时刻已吊销」
	if record.RevokedAt != nil && !record.RevokedAt.After(verifyAt) {
		log.Info("VerifySignature (as-of): certificate revoked at verify_at",
			zap.String("cert_id", req.CertId),
			zap.Time("verify_at", verifyAt),
			zap.Time("revoked_at", *record.RevokedAt),
		)
		logger.Audit(log, record.UserID, "verify_cert", "cert:"+req.CertId, "rejected")
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		response.Reason = "certificate revoked"
		return response, nil
	}

	// ④ 存量未回填兜底：先于有效期判定，未回填行一律 FailedPrecondition（CA9 明定）
	if record.NotBefore.IsZero() || record.NotAfter.IsZero() {
		log.Warn("VerifySignature (as-of): certificate validity not recorded",
			zap.String("cert_id", req.CertId),
		)
		logger.Audit(log, record.UserID, "verify_cert", "cert:"+req.CertId, "rejected")
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		return nil, status.Error(codes.FailedPrecondition, "certificate validity not recorded")
	}

	// ③ 第 ④ 段有效期以 verify_at 为准（读列，不解析 PEM）
	if reason := asOfValidity(record, verifyAt); reason != "" {
		log.Info("VerifySignature (as-of): "+reason,
			zap.String("cert_id", req.CertId),
			zap.Time("verify_at", verifyAt),
		)
		logger.AuditWithFields(log, record.UserID, "verify_cert", "cert:"+req.CertId, "rejected",
			zap.String("validity_check", reason))
		CASignatureVerificationsTotal.WithLabelValues("rejected").Inc()
		response.Reason = formatCertValidityReason(reason)
		return response, nil
	}

	s.verifyWithStoredKey(log, req, record, response)
	return response, nil
}

// asOfValidity 按 verify_at 判定证书记录有效期（读 not_before / not_after 列，CA9 ③）。
// 返回内部 key（not_yet_valid / expired）供 formatCertValidityReason 映射，有效返回空串。
func asOfValidity(record *CertRecord, verifyAt time.Time) string {
	switch {
	case verifyAt.Before(record.NotBefore):
		return "not_yet_valid"
	case verifyAt.After(record.NotAfter):
		return "expired"
	default:
		return ""
	}
}

func (s *Service) RevokeCertificate(ctx context.Context, req *ca.RevokeCertificateRequest) (*ca.RevokeCertificateResponse, error) {
	log := logger.LFromContext(ctx)

	// caller_service 从 gRPC metadata 提取（不可伪造）。CA4：吊销由 user-svc 编排触发，本服务
	// 无终端用户（管理员）身份通道——proto 已 reserved operator_id，审计 user_id 一律记 `-`
	//（L26 第三情形）；发起人留痕由 user-svc 自己的审计行以 operator_id 附加字段承载（U11 / L18）。
	callerService := resolveCallerService(ctx)

	record, err := s.findCertRecord(ctx, log, req.CertId)
	if err != nil {
		logger.AuditFailure(log, "-", "revoke_cert", "cert:"+req.CertId, "failed")
		return nil, err
	}
	if record == nil {
		log.Info("RevokeCertificate: CertRecord not found",
			zap.String("cert_id", req.CertId),
		)
		logger.AuditFailure(log, "-", "revoke_cert", "cert:"+req.CertId, "rejected")
		return nil, status.Errorf(codes.NotFound, "ca-svc: certificate %s not found", req.CertId)
	}

	response := &ca.RevokeCertificateResponse{
		Success: true,
		Status:  ca.CertificateStatus_CERTIFICATE_STATUS_REVOKED,
	}

	if record.Status == "revoked" {
		log.Warn("RevokeCertificate: already revoked", zap.String("cert_id", req.CertId))
		logger.AuditWithFields(log, "-", "revoke_cert", "cert:"+record.CertID, "success",
			zap.String("caller_service", callerService))
		return response, nil
	}

	if err = s.store.UpdateStatus(ctx, record.CertID, "revoked", req.Reason); err != nil {
		if errors.Is(err, ErrStatusNotChanged) {
			// 并发竞态：另一请求先完成了吊销（UPDATE 带 status='active' 条件未命中）。
			// 重读确认：已 revoked 则幂等返回成功；记录消失或状态异常则报错。
			current, rerr := s.findCertRecord(ctx, log, req.CertId)
			if rerr != nil {
				logger.AuditFailure(log, "-", "revoke_cert", "cert:"+record.CertID, "failed")
				return nil, rerr
			}
			if current != nil && current.Status == "revoked" {
				logger.AuditWithFields(log, "-", "revoke_cert", "cert:"+record.CertID, "success",
					zap.String("caller_service", callerService))
				return response, nil
			}
			log.Error("RevokeCertificate: unexpected state after concurrent update",
				zap.String("cert_id", req.CertId),
			)
			logger.AuditFailure(log, "-", "revoke_cert", "cert:"+record.CertID, "failed")
			return nil, status.Error(codes.Internal, "ca-svc: update certificate status failed")
		}
		log.Error("RevokeCertificate: store.UpdateStatus failed",
			zap.String("cert_id", req.CertId),
			zap.Error(err),
		)
		logger.AuditFailure(log, "-", "revoke_cert", "cert:"+record.CertID, "failed")
		return nil, status.Error(codes.Unavailable, "ca-svc: update certificate status failed")
	}

	// MySQL 写入成功后再写 Redis CRL，最后递增指标（H2：避免 crash 导致指标乐观）。
	if err = s.cache.AddRevoked(ctx, record.SerialNumber); err != nil {
		log.Warn("RevokeCertificate: cache.AddRevoked failed",
			zap.String("cert_id", req.CertId),
			zap.Error(err),
		)
	}
	CACertificatesRevokedTotal.Inc()

	log.Info("RevokeCertificate: success",
		zap.String("cert_id", req.CertId),
		zap.String("serial", record.SerialNumber),
		zap.String("reason", req.Reason),
	)
	logger.AuditWithFields(log, "-", "revoke_cert", "cert:"+record.CertID, "revoked",
		zap.String("caller_service", callerService))

	return response, nil
}

// =============================================================================
// 公共辅助
// =============================================================================

// parsePublicKeyPEM 解析 PEM 编码的公钥，优先 PKIX (SubjectPublicKeyInfo)，
// 失败时 fallback 到 PKCS#1 并记录 WARN 日志。
func parsePublicKeyPEM(log *zap.Logger, pemBytes []byte) (crypto.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("invalid PEM")
	}

	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err == nil {
		return key, nil
	}

	pkcs1Key, pkcs1Err := x509.ParsePKCS1PublicKey(block.Bytes)
	if pkcs1Err != nil {
		return nil, fmt.Errorf("unsupported public key format: %w", pkcs1Err)
	}

	log.Warn("PKCS#1 public key format is deprecated, use PKIX (SubjectPublicKeyInfo)")
	return pkcs1Key, nil
}

// findCertRecord 按 certID 查找证书记录。
// DB 错误时记录日志并返回 gRPC Unavailable（fail-closed，方案 CA5：
// 依赖不可用时拒绝服务而非伪装成业务否定）；未找到返回 (nil, nil)。
// 审计日志不在本方法内记录——调用方根据自身语义（verify_cert vs revoke_cert）决定。
func (s *Service) findCertRecord(ctx context.Context, log *zap.Logger, certID string) (*CertRecord, error) {
	record, err := s.store.FindByCertID(ctx, certID)
	if err != nil {
		log.Error("findCertRecord: FindByCertID failed",
			zap.String("cert_id", certID),
			zap.Error(err),
		)
		return nil, status.Error(codes.Unavailable, "ca-svc: find certificate failed")
	}
	return record, nil
}

// resolveCallerService 从 gRPC metadata 提取调用方服务名称（如 "user-svc"）。
// 不可用时返回 "unknown"——caller_service 是机器身份（调用方服务名），不代表终端用户。
// key 复用 grpcx.MDKeyCallerService，与拦截器校验保持单一来源。
func resolveCallerService(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(grpcx.MDKeyCallerService); len(vals) > 0 && vals[0] != "" {
			return vals[0]
		}
	}
	return "unknown"
}

// checkCertValidity 检查证书 PEM 的有效期。返回空字符串表示有效；
// 返回 "not_yet_valid" / "expired" / "invalid_certificate" 表示无效。
// 解析失败按无效处理（fail-closed）：损坏的证书记录不应静默放行到验签环节。
func checkCertValidity(certPEM string) string {
	certBlock, _ := pem.Decode([]byte(certPEM))
	if certBlock == nil {
		return "invalid_certificate"
	}
	parsedCert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return "invalid_certificate"
	}
	now := time.Now()
	switch {
	case now.Before(parsedCert.NotBefore):
		return "not_yet_valid"
	case now.After(parsedCert.NotAfter):
		return "expired"
	default:
		return ""
	}
}

// formatCertValidityReason 将 checkCertValidity 的内部 key 映射为用户可见的
// reason 字符串。新增有效性类别只需扩展此映射。
func formatCertValidityReason(key string) string {
	switch key {
	case "not_yet_valid":
		return "certificate not yet valid"
	case "expired":
		return "certificate expired"
	case "invalid_certificate":
		return "invalid certificate record"
	default:
		return key
	}
}
