package certificate_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMain(m *testing.M) {
	// 初始化全局 logger 单例，否则 handler 内 LFromContext 触发 panic。
	// MustNew 失败会 panic —— 启动阶段合理的 fail-fast。
	cleanup := logger.MustNew(
		logger.WithMode("development"),
		logger.WithServiceName("ca-svc-test"),
		logger.WithLogDir("./logs/ca-svc-test"),
	)
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestIssueCertificate_Success(t *testing.T) {
	svc, rootCA := initSvc(t)

	private, _ := rsa.GenerateKey(rand.Reader, 2048)
	publicDER, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	require.NoError(t, err)
	// PKIX (SubjectPublicKeyInfo) 格式对应 PEM 类型 "PUBLIC KEY"
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))

	certReq := ca.IssueCertificateRequest{
		UserId:       "user-001",
		Email:        "test@example.com",
		PublicKeyPem: publicPEM,
	}

	res, err := svc.IssueCertificate(context.Background(), &certReq)
	require.NoError(t, err)

	assert.Len(t, res.CertId, 41)
	assert.Contains(t, res.CertId, "CERT-")

	assert.NotEmpty(t, res.CertificatePem)
	block, _ := pem.Decode([]byte(res.CertificatePem))
	if block == nil || block.Type != "CERTIFICATE" {
		t.Error("persisted CertPEM is not a valid PEM CERTIFICATE block")
	}

	userCert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	err = userCert.CheckSignatureFrom(rootCA)
	assert.NoError(t, err)

	assert.Equal(t, certReq.UserId, userCert.Subject.CommonName)
	assert.Equal(t, certReq.Email, userCert.EmailAddresses[0])
	assert.WithinDuration(t, userCert.NotBefore.Add(365*24*time.Hour), userCert.NotAfter, 24*time.Hour)
	assert.False(t, userCert.IsCA, "user certificate must not be a CA")
}

func TestIssueCertificate_InvalidPublicKey(t *testing.T) {
	svc, _ := initSvc(t)

	// 生成一段证书 DER（不是公钥），用于触发 ParsePKIXPublicKey 失败
	priv, _ := rsa.GenerateKey(rand.Reader, 2048)
	certDER, _ := x509.CreateCertificate(rand.Reader,
		&x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)},
		&x509.Certificate{}, &priv.PublicKey, priv,
	)
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))

	tests := []struct {
		name     string
		pem      string
		wantCode codes.Code
	}{
		{
			name:     "garbage string",
			pem:      "not-a-pem-string",
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "valid PEM but certificate instead of public key",
			pem:      certPEM,
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "valid PEM header but empty body",
			pem:      "-----BEGIN PUBLIC KEY-----\n-----END PUBLIC KEY-----\n",
			wantCode: codes.InvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &ca.IssueCertificateRequest{
				UserId:       "user-001",
				Email:        "test@example.com",
				PublicKeyPem: tt.pem,
			}
			_, err := svc.IssueCertificate(context.Background(), req)
			require.Error(t, err)

			assert.Equal(t, tt.wantCode, status.Code(err))
		})
	}
}

func TestIssueCertificate_DuplicateUserID(t *testing.T) {
	// 模拟 DB 返回 duplicate key 错误
	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)

	store := &mockStore{
		rootCA:        persisted,
		certInsertErr: fmt.Errorf("simulated DB write failure"),
	}

	ctx := context.Background()
	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := certpkg.NewRedisCache(rdb)

	svc := certpkg.NewService(store, cache, cert, private)

	req := &ca.IssueCertificateRequest{
		UserId:       "user-001",
		Email:        "test@example.com",
		PublicKeyPem: validPublicKeyPEM(t),
	}

	_, err = svc.IssueCertificate(context.Background(), req)
	require.Error(t, err)

	// 依赖层写入失败 → Unavailable（瞬时错误，调用方可据此决策）
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "insert certificate failed")
}

func TestIssueCertificate_PKCS1Fallback(t *testing.T) {
	// PKCS#1 格式（RSA PUBLIC KEY）是旧格式，应能 fallback 解析并记录 WARN。
	svc, rootCA := initSvc(t)

	private, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pkcs1DER := x509.MarshalPKCS1PublicKey(&private.PublicKey)
	// PKCS#1 格式对应 PEM 类型 "RSA PUBLIC KEY"
	pkcs1PEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: pkcs1DER}))

	req := &ca.IssueCertificateRequest{
		UserId:       "user-pkcs1",
		Email:        "pkcs1@example.com",
		PublicKeyPem: pkcs1PEM,
	}
	res, err := svc.IssueCertificate(context.Background(), req)
	require.NoError(t, err)

	// 验证签发的证书可被根 CA 验证
	block, _ := pem.Decode([]byte(res.CertificatePem))
	require.NotNil(t, block)
	userCert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.NoError(t, userCert.CheckSignatureFrom(rootCA))
}

func TestIssueCertificate_WeakRSAKey(t *testing.T) {
	svc, _ := initSvc(t)

	private, err := rsa.GenerateKey(rand.Reader, 1024) // 低于 minRSAKeyBits(2048)
	require.NoError(t, err)
	publicDER, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	require.NoError(t, err)
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))

	req := &ca.IssueCertificateRequest{
		UserId:       "user-weak",
		Email:        "weak@example.com",
		PublicKeyPem: publicPEM,
	}
	_, err = svc.IssueCertificate(context.Background(), req)
	require.Error(t, err)

	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "below minimum")
}

// =============================================================================
// CA4: RevokeCertificate 测试
// =============================================================================

func TestRevokeCertificate_Success(t *testing.T) {
	svc, store, rdb, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-001",
		Email:        "test@example.com",
		PublicKeyPem: validPublicKeyPEM(t),
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 吊销证书
	revokeReq := &ca.RevokeCertificateRequest{
		CertId: issueRes.CertId,
		Reason: "user requested",
	}
	revokeRes, err := svc.RevokeCertificate(ctx, revokeReq)
	require.NoError(t, err)

	// 验证响应
	assert.True(t, revokeRes.Success)
	assert.Equal(t, ca.CertificateStatus_CERTIFICATE_STATUS_REVOKED, revokeRes.Status)

	// 验证 MySQL status 已更新
	stored, ok := store.record(issueRes.CertId)
	require.True(t, ok, "cert record should exist in store")
	assert.Equal(t, "revoked", stored.Status)

	// 验证 Revoke 被调用
	assert.Equal(t, "revoked", store.statusUpdates()[issueRes.CertId])

	// 验证 Redis CRL Set 已写入
	serial := stored.SerialNumber
	isRevoked, err := certpkg.NewRedisCache(rdb).IsRevoked(ctx, serial)
	require.NoError(t, err)
	assert.True(t, isRevoked, "serial should be in Redis CRL Set")
}

func TestRevokeCertificate_NotFound(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	req := &ca.RevokeCertificateRequest{
		CertId: "CERT-nonexistent",
		Reason: "test",
	}
	_, err := svc.RevokeCertificate(ctx, req)
	require.Error(t, err)

	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestRevokeCertificate_AlreadyRevoked(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-002",
		Email:        "test2@example.com",
		PublicKeyPem: validPublicKeyPEM(t),
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 第一次吊销
	revokeReq := &ca.RevokeCertificateRequest{
		CertId: issueRes.CertId,
		Reason: "first revoke",
	}
	res1, err := svc.RevokeCertificate(ctx, revokeReq)
	require.NoError(t, err)
	assert.True(t, res1.Success)

	// Step 3: 第二次吊销同一证书（幂等）
	res2, err := svc.RevokeCertificate(ctx, revokeReq)
	require.NoError(t, err)
	assert.True(t, res2.Success)
	assert.Equal(t, ca.CertificateStatus_CERTIFICATE_STATUS_REVOKED, res2.Status)

	// 验证 Revoke 只被调用了一次（幂等：第二次不写 DB）
	assert.Len(t, store.statusUpdates(), 1)
}

// =============================================================================
// CA10: GetCertificate 测试（单证查询原语）
// =============================================================================

func TestGetCertificate_Active(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	issueRes, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId:       "user-get-1",
		Email:        "get1@example.com",
		PublicKeyPem: validPublicKeyPEM(t),
	})
	require.NoError(t, err)

	res, err := svc.GetCertificate(ctx, &ca.GetCertificateRequest{CertId: issueRes.CertId})
	require.NoError(t, err)

	// CA10 出参六字段：未吊销 → revoked_at / reason 不返回（proto 零值）
	assert.Equal(t, issueRes.CertId, res.CertId)
	assert.Equal(t, ca.CertificateStatus_CERTIFICATE_STATUS_ACTIVE, res.Status)
	stored, ok := store.record(issueRes.CertId)
	require.True(t, ok)
	assert.Equal(t, stored.SerialNumber, res.SerialNumber)
	require.NotNil(t, res.IssuedAt)
	assert.WithinDuration(t, stored.IssuedAt, res.IssuedAt.AsTime(), time.Second)
	assert.Nil(t, res.RevokedAt)
	assert.Empty(t, res.Reason)
}

func TestGetCertificate_Revoked(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	issueRes, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId:       "user-get-2",
		Email:        "get2@example.com",
		PublicKeyPem: validPublicKeyPEM(t),
	})
	require.NoError(t, err)

	_, err = svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{CertId: issueRes.CertId, Reason: "superseded"})
	require.NoError(t, err)

	res, err := svc.GetCertificate(ctx, &ca.GetCertificateRequest{CertId: issueRes.CertId})
	require.NoError(t, err)

	assert.Equal(t, ca.CertificateStatus_CERTIFICATE_STATUS_REVOKED, res.Status)
	require.NotNil(t, res.RevokedAt)
	assert.WithinDuration(t, time.Now(), res.RevokedAt.AsTime(), time.Minute)
	assert.Equal(t, "superseded", res.Reason)
}

func TestGetCertificate_NotFound(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)

	_, err := svc.GetCertificate(context.Background(), &ca.GetCertificateRequest{CertId: "CERT-nonexistent"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestGetCertificate_DBError(t *testing.T) {
	// MySQL 不可用 → Unavailable（fail-closed，CA5 同口径；findCertRecord 复用）
	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)
	store := &mockStore{rootCA: persisted, findByCertIDErr: fmt.Errorf("mysql down")}

	ctx := context.Background()
	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	svc := certpkg.NewService(store, certpkg.NewRedisCache(rdb), cert, private)

	_, err = svc.GetCertificate(ctx, &ca.GetCertificateRequest{CertId: "CERT-any"})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

// =============================================================================
// CA3 ② / CA5：Redis 故障降级（GC32 必测场景「CRL 四段判定」服务级覆盖）
// =============================================================================

// TestVerifySignature_RedisDown_FallbackToMySQL Redis 不可用 → WARN +
// ca_crl_fallback_total 递增（计数部分见 metrics_internal_test.go，计数器已不导出）后
// 继续第 ③ 段：MySQL status=active + 合法签名 → 降级放行（CRL 模型里唯一允许的降级分支）。
func TestVerifySignature_RedisDown_FallbackToMySQL(t *testing.T) {
	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)
	store := &mockStore{rootCA: persisted}

	ctx := context.Background()
	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	mr := miniredis.RunT(t)
	mr.SetError("redis unavailable")
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	svc := certpkg.NewService(store, certpkg.NewRedisCache(rdb), cert, private)

	pubPEM, privKey := validKeyPair(t)
	issueRes, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId:       "user-crl-down",
		Email:        "crldown@example.com",
		PublicKeyPem: pubPEM,
	})
	require.NoError(t, err)

	docHash := sha256.Sum256([]byte("doc-crl-down"))

	res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signSHA256(t, privKey, docHash[:]),
	})
	require.NoError(t, err)

	// Redis 故障绝不拒绝合法验签（降级放行，CA5 允许的唯一降级分支）
	assert.True(t, res.Valid)
}

// =============================================================================
// 辅助函数
// =============================================================================

// initSvc 创建完整的 *certificate.Service 测试环境（只要根证书，不对外暴露 store/redis）。
func initSvc(t *testing.T) (*certpkg.Service, *x509.Certificate) {
	svc, _, _, rootCA := initSvcWithStore(t)
	return svc, rootCA
}

// initSvcWithStore 创建 Service 并返回 mockStore、*redis.Client 和根证书，
// 供 RevokeCertificate / GetCertificate 测试验证 DB 与 Redis 状态。
func initSvcWithStore(t *testing.T) (*certpkg.Service, *mockStore, *redis.Client, *x509.Certificate) {
	t.Helper()

	ctx := context.Background()
	masterKey := validMasterKey(t)

	// 预先生成一个根 CA 记录（模拟上次启动时持久化的）
	persisted := generateRootCARecord(t, masterKey)

	// mock Store 返回已有记录
	store := &mockStore{
		rootCA: persisted,
	}

	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	if err != nil {
		t.Fatalf("InitCA (restart): %v", err)
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := certpkg.NewRedisCache(rdb)

	return certpkg.NewService(store, cache, cert, private), store, rdb, cert
}

// validPublicKeyPEM 生成一个合法的 PKIX 公钥 PEM 字符串。
func validPublicKeyPEM(t *testing.T) string {
	t.Helper()
	pemStr, _ := validKeyPair(t)
	return pemStr
}

// validKeyPair 生成 RSA 密钥对，返回 PKIX 公钥 PEM 和对应的私钥。
// VerifySignature 测试需要私钥来生成签名。
func validKeyPair(t *testing.T) (publicKeyPEM string, privateKey *rsa.PrivateKey) {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), private
}

// signSHA256 用私钥对 data 做 SHA256 哈希后 RSA PKCS1v15 签名。
// CA3 ④ / CT3 ③ 契约：签名覆盖 SHA256(document_hash)，调用方传 document_hash（32B），
// 产出即「对 document_hash 的 WebCrypto 等价签名」。
func signSHA256(t *testing.T, privateKey *rsa.PrivateKey, data []byte) []byte {
	t.Helper()
	hash := sha256.Sum256(data)
	sig, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, hash[:])
	require.NoError(t, err)
	return sig
}

// =============================================================================
// CA5: VerifySignature 测试
// =============================================================================

func TestVerifySignature_Success(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 生成密钥对并签发证书
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-verify-001",
		Email:        "verify@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 对文档哈希签名（CA3 ④：签名覆盖 SHA256(document_hash)）
	document := []byte("contract-content-for-signing")
	docHash := sha256.Sum256(document)
	signature := signSHA256(t, privKey, docHash[:])

	// Step 3: 验签
	verifyReq := &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
	}
	verifyRes, err := svc.VerifySignature(ctx, verifyReq)
	require.NoError(t, err)

	assert.True(t, verifyRes.Valid, "signature should be valid")
	assert.Empty(t, verifyRes.Reason)
}

func TestVerifySignature_CertificateNotFound(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	req := &ca.VerifySignatureRequest{
		CertId:       "CERT-nonexistent",
		DocumentHash: make([]byte, 32),
		Signature:    []byte("fake-signature"),
	}
	// CA3 ①：记录不存在 → FailedPrecondition（业务拒绝，不伪装成 valid=false）
	res, err := svc.VerifySignature(ctx, req)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "certificate not found")
}

func TestVerifySignature_RevokedInMySQL(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-revoked-mysql",
		Email:        "revoked-mysql@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 吊销证书（写 MySQL + Redis CRL）
	_, err = svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{
		CertId: issueRes.CertId,
		Reason: "test revoke for MySQL check",
	})
	require.NoError(t, err)

	// Step 3: 构造签名
	document := []byte("data-signed-before-revoke")
	docHash := sha256.Sum256(document)
	signature := signSHA256(t, privKey, docHash[:])

	// Step 4: 验签 → 应返回 revoked（从 MySQL status 命中）
	verifyReq := &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
	}
	verifyRes, err := svc.VerifySignature(ctx, verifyReq)
	require.NoError(t, err)

	assert.False(t, verifyRes.Valid)
	assert.Equal(t, "certificate revoked", verifyRes.Reason)

	// 验证 MySQL status 确实是 revoked（本用例走的是第 ③ 段 MySQL 兜底，
	// 不确认这一列就等于只测了 mock 的默认行为）
	stored, ok := store.record(issueRes.CertId)
	require.True(t, ok, "cert record should exist in store")
	assert.Equal(t, "revoked", stored.Status)
	require.NotNil(t, stored.RevokedAt, "revoked_at 列必须已写入（CA9 as-of 的时间基准）")
}

func TestVerifySignature_RevokedInRedisCRL(t *testing.T) {
	svc, store, cacheRdb, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-revoked-redis",
		Email:        "revoked-redis@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 仅写 Redis CRL，不更新 MySQL status
	// 模拟 Redis CRL 中有记录但 MySQL status 仍为 active 的场景
	stored, ok := store.record(issueRes.CertId)
	require.True(t, ok, "cert record should exist")
	cache := certpkg.NewRedisCache(cacheRdb)
	err = cache.AddRevoked(ctx, stored.SerialNumber)
	require.NoError(t, err)

	// 确认 MySQL status 仍为 active
	assert.Equal(t, "active", stored.Status)

	// Step 3: 构造签名
	document := []byte("data-for-redis-crl-check")
	docHash := sha256.Sum256(document)
	signature := signSHA256(t, privKey, docHash[:])

	// Step 4: 验签 → 应返回 revoked（从 Redis CRL 命中）
	verifyReq := &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
	}
	verifyRes, err := svc.VerifySignature(ctx, verifyReq)
	require.NoError(t, err)

	assert.False(t, verifyRes.Valid)
	assert.Equal(t, "certificate revoked", verifyRes.Reason)
}

func TestVerifySignature_InvalidSignature(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-bad-sig",
		Email:        "bad-sig@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 签名文档 A（签名覆盖 SHA256(documentA 的 hash)）
	documentA := []byte("original-document")
	docHashA := sha256.Sum256(documentA)
	signature := signSHA256(t, privKey, docHashA[:])

	// Step 3: 用文档 B 的哈希去验签 → 应失败
	documentB := []byte("tampered-document")
	docHashB := sha256.Sum256(documentB)

	verifyReq := &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHashB[:],
		Signature:    signature,
	}
	verifyRes, err := svc.VerifySignature(ctx, verifyReq)
	require.NoError(t, err)

	assert.False(t, verifyRes.Valid)
	assert.Equal(t, "signature verification failed", verifyRes.Reason)
}

func TestVerifySignature_WrongSignerKey(t *testing.T) {
	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 用密钥 A 签发证书
	pubPEM, _ := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-wrong-key",
		Email:        "wrong-key@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// Step 2: 用密钥 B（不同密钥）签名
	_, otherPriv := validKeyPair(t)
	document := []byte("some-document")
	docHash := sha256.Sum256(document)
	signature := signSHA256(t, otherPriv, docHash[:])

	// Step 3: 验签 → 应失败（签名密钥与证书公钥不配对）
	verifyReq := &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
	}
	verifyRes, err := svc.VerifySignature(ctx, verifyReq)
	require.NoError(t, err)

	assert.False(t, verifyRes.Valid)
	assert.Equal(t, "signature verification failed", verifyRes.Reason)
}

func TestVerifySignature_DBError(t *testing.T) {
	svc, store := initServiceWithStoreForDBError(t)
	ctx := context.Background()

	store.setFindByErr(fmt.Errorf("mysql connection refused"))

	req := &ca.VerifySignatureRequest{
		CertId:       "CERT-any",
		DocumentHash: make([]byte, 32),
		Signature:    []byte("fake-signature"),
	}
	_, err := svc.VerifySignature(ctx, req)
	require.Error(t, err)

	// fail-closed（CA5）：MySQL 不可用 → Unavailable，绝不伪装成业务否定
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "find certificate failed")
}

func TestVerifySignature_CorruptedPublicKeyPEM(t *testing.T) {
	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)

	store := &mockStore{
		rootCA: persisted,
		// 预置一条 PublicKeyPEM 损坏的证书记录（有效期列正常——实时路径不再解析 PEM，
		// 记录损坏在 verifyWithStoredKey 的公钥解析段 fail-closed 拒绝，不会静默放行）
		certRecords: map[string]*certpkg.CertRecord{
			"CERT-corrupt": {
				CertID:         "CERT-corrupt",
				UserID:         "user-corrupt",
				Email:          "corrupt@example.com",
				PublicKeyPEM:   "-----BEGIN PUBLIC KEY-----\nnot-valid-base64!@#\n-----END PUBLIC KEY-----",
				CertificatePEM: "fake-cert-pem",
				SerialNumber:   "123456",
				Status:         "active",
				IssuedAt:       time.Now(),
				NotBefore:      time.Now().Add(-5 * time.Minute),
				NotAfter:       time.Now().Add(365 * 24 * time.Hour),
				CreatedAt:      time.Now(),
			},
		},
	}

	ctx := context.Background()
	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := certpkg.NewRedisCache(rdb)

	svc := certpkg.NewService(store, cache, cert, private)

	req := &ca.VerifySignatureRequest{
		CertId:       "CERT-corrupt",
		DocumentHash: make([]byte, 32),
		Signature:    []byte("fake-signature"),
	}
	res, err := svc.VerifySignature(ctx, req)
	require.NoError(t, err)

	assert.False(t, res.Valid)
	assert.Equal(t, "invalid public key in certificate record", res.Reason)
}

func TestVerifySignature_ExpiredCertificate(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书后，将有效期列改为已过期窗口
	//（CA7：not_before / not_after 列为 CA3 ④ 唯一判据——PEM 不参与实时判定）
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-expired",
		Email:        "expired@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	stored, ok := store.record(issueRes.CertId)
	require.True(t, ok)
	stored.NotBefore = time.Now().Add(-2 * time.Hour)
	stored.NotAfter = time.Now().Add(-1 * time.Hour)

	// Step 2: 验签 → 过期检查优先于签名验证，应返回 expired
	document := []byte("test-data")
	docHash := sha256.Sum256(document)
	signature := signSHA256(t, privKey, docHash[:])

	verifyReq := &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
	}
	verifyRes, err := svc.VerifySignature(ctx, verifyReq)
	require.NoError(t, err)

	assert.False(t, verifyRes.Valid)
	assert.Equal(t, "certificate expired", verifyRes.Reason)
}

// TestVerifySignature_NotYetValid 有效期列判定的另一分支：not_before 晚于当前时刻
// → reason "certificate not yet valid"（实时路径此前仅经 PEM 解析覆盖本分支）。
func TestVerifySignature_NotYetValid(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	pubPEM, privKey := validKeyPair(t)
	issueRes, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId:       "user-future",
		Email:        "future@example.com",
		PublicKeyPem: pubPEM,
	})
	require.NoError(t, err)

	stored, ok := store.record(issueRes.CertId)
	require.True(t, ok)
	stored.NotBefore = time.Now().Add(1 * time.Hour)
	stored.NotAfter = time.Now().Add(2 * time.Hour)

	docHash := sha256.Sum256([]byte("test-data-future"))
	verifyRes, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signSHA256(t, privKey, docHash[:]),
	})
	require.NoError(t, err)

	assert.False(t, verifyRes.Valid)
	assert.Equal(t, "certificate not yet valid", verifyRes.Reason)
}

// TestVerifySignature_ValidityNotRecorded_Realtime 实时路径的列缺失防御
// （CA7 建表即 NOT NULL、正常不可达的损坏行）：按记录损坏拒绝（reason "invalid certificate record"），
// 不得按零值日期判「尚未生效 / 已过期」（CA9 取向；FailedPrecondition 兜底仅限显式 verify_at）。
func TestVerifySignature_ValidityNotRecorded_Realtime(t *testing.T) {
	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)
	store := &mockStore{
		rootCA: persisted,
		// 有效期两列零值、公钥合法：期望在有效期段按 invalid_certificate 拒绝
		certRecords: map[string]*certpkg.CertRecord{
			"CERT-unrecorded": {
				CertID:         "CERT-unrecorded",
				UserID:         "user-unrecorded",
				Email:          "unrecorded@example.com",
				PublicKeyPEM:   validPublicKeyPEM(t),
				CertificatePEM: "unused-in-realtime-path",
				SerialNumber:   "123457",
				Status:         "active",
				IssuedAt:       time.Now(),
				CreatedAt:      time.Now(),
			},
		},
	}

	ctx := context.Background()
	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	svc := certpkg.NewService(store, certpkg.NewRedisCache(rdb), cert, private)

	docHash := sha256.Sum256([]byte("doc-unrecorded"))
	res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       "CERT-unrecorded",
		DocumentHash: docHash[:],
		Signature:    []byte("any-signature"),
	})
	require.NoError(t, err)

	assert.False(t, res.Valid)
	assert.Equal(t, "invalid certificate record", res.Reason)
}

// initServiceWithStoreForDBError 创建可注入 FindByCertID 错误的 Service。
// 只返回 Service 与 mockStore（redis 客户端由本函数内部持有并随测试关闭）。
func initServiceWithStoreForDBError(t *testing.T) (*certpkg.Service, *mockStore) {
	t.Helper()

	ctx := context.Background()
	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)

	store := &mockStore{
		rootCA: persisted,
	}

	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	if err != nil {
		t.Fatalf("InitCA: %v", err)
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := certpkg.NewRedisCache(rdb)

	return certpkg.NewService(store, cache, cert, private), store
}

// =============================================================================
// CA6: 审计日志测试
// =============================================================================

// initAuditLogger 已废除：审计断言改走 pkg/testutil.ObserverLogger（内存收集 + 自动恢复全局 logger）。
// 旧写法是「t.TempDir + 重设 env + 重写日志文件」，代价有二：
//   - 依赖 lumberjack 落盘时机，得逐处手工 `_ = logger.L().Sync()`——典型 flaky 源；
//   - logger.New 的 cleanup 会把全局置 nil 而不恢复 TestMain 的实例，本包后续测试静默丢日志。

type auditLine struct {
	level    string
	msg      string
	userID   string
	action   string
	resource string
	result   string
}

// collectAudits 从 observer 收集审计行（Info 级 audit + WARN 级 audit_failure），
// 与合同模块 service_test.go 的 collectAudits 同款式。
func collectAudits(recorded *observer.ObservedLogs) []auditLine {
	var out []auditLine
	for _, e := range append(recorded.FilterMessage("audit").All(), recorded.FilterMessage("audit_failure").All()...) {
		a := auditLine{level: e.Level.String(), msg: e.Message}
		for _, f := range e.Context {
			switch f.Key {
			case "user_id":
				a.userID = f.String
			case "action":
				a.action = f.String
			case "resource":
				a.resource = f.String
			case "result":
				a.result = f.String
			}
		}
		out = append(out, a)
	}
	return out
}

// findAudit 取恰好一条匹配 action+result 的审计行；多条即失败（重复落审计本身是缺陷）。
func findAudit(t *testing.T, recorded *observer.ObservedLogs, action, result string) auditLine {
	t.Helper()

	var found []auditLine
	for _, a := range collectAudits(recorded) {
		if a.action == action && a.result == result {
			found = append(found, a)
		}
	}
	require.Lenf(t, found, 1, "expected exactly one audit %s/%s, got %d", action, result, len(found))
	return found[0]
}

func TestAudit_IssueCertificate_Success(t *testing.T) {
	recorded := testutil.ObserverLogger(t)

	svc, _ := initSvc(t)
	ctx := context.Background()

	pubPEM, _ := validKeyPair(t)
	req := &ca.IssueCertificateRequest{
		UserId:       "user-audit-001",
		Email:        "audit@example.com",
		PublicKeyPem: pubPEM,
	}
	res, err := svc.IssueCertificate(ctx, req)
	require.NoError(t, err)

	// service 字段由 logger 实例本身携带（pkg/logger 已测），observer 注入的 core 不带，
	// 本处只断言审计四元组 + level/msg。
	a := findAudit(t, recorded, "issue_cert", "success")
	assert.Equal(t, "info", a.level)
	assert.Equal(t, "audit", a.msg)
	assert.Equal(t, "user-audit-001", a.userID)
	assert.Equal(t, "issue_cert", a.action)
	assert.Equal(t, "cert:"+res.CertId, a.resource)
	assert.Equal(t, "success", a.result)
}

func TestAudit_IssueCertificate_Failure(t *testing.T) {
	recorded := testutil.ObserverLogger(t)

	masterKey := validMasterKey(t)
	persisted := generateRootCARecord(t, masterKey)

	store := &mockStore{
		rootCA:        persisted,
		certInsertErr: fmt.Errorf("simulated DB failure"),
	}

	ctx := context.Background()
	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := certpkg.NewRedisCache(rdb)
	svc := certpkg.NewService(store, cache, cert, private)

	pubPEM, _ := validKeyPair(t)
	req := &ca.IssueCertificateRequest{
		UserId:       "user-fail-001",
		Email:        "fail@example.com",
		PublicKeyPem: pubPEM,
	}
	_, err = svc.IssueCertificate(ctx, req)
	require.Error(t, err)

	a := findAudit(t, recorded, "issue_cert", "failed")
	assert.Equal(t, "warn", a.level)
	assert.Equal(t, "audit_failure", a.msg)
	assert.Equal(t, "user-fail-001", a.userID)
	assert.Equal(t, "issue_cert", a.action)
	assert.Equal(t, "failed", a.result)
}

func TestAudit_VerifySignature_Results(t *testing.T) {
	recorded := testutil.ObserverLogger(t)

	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// 场景 1：签发证书 + 正确验签 → result=success
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-verify-audit",
		Email:        "verify-audit@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	document := []byte("audit-test-document")
	docHash := sha256.Sum256(document)
	sig := signSHA256(t, privKey, docHash[:])

	_, err = svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    sig,
	})
	require.NoError(t, err)

	// 场景 2：不存在的证书 → FailedPrecondition + result=rejected（CA3 ①）
	_, err = svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       "CERT-deadbeef",
		DocumentHash: make([]byte, 32),
		Signature:    []byte("fake"),
	})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// 场景 3：错误签名 → result=signature_invalid（CA3 ④）
	_, otherPriv := validKeyPair(t)
	badSig := signSHA256(t, otherPriv, docHash[:])
	_, err = svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    badSig,
	})
	require.NoError(t, err)

	validEntry := findAudit(t, recorded, "verify_cert", "success")
	assert.Equal(t, "user-verify-audit", validEntry.userID)

	// 场景 2 与「记录已吊销」类拒绝同取 rejected；本用例只造了记录不存在一条 rejected，
	// findAudit 恰好一条的断言因此同时反证了「不存在分支付不重复落审计」。
	notFoundEntry := findAudit(t, recorded, "verify_cert", "rejected")
	assert.Equal(t, "-", notFoundEntry.userID, "无属主可取时记 `-`（L26 第三情形）")

	invalidEntry := findAudit(t, recorded, "verify_cert", "signature_invalid")
	assert.Equal(t, "user-verify-audit", invalidEntry.userID)
}

func TestAudit_RevokeCertificate_Success(t *testing.T) {
	recorded := testutil.ObserverLogger(t)

	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// 签发证书
	pubPEM, _ := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-revoke-audit",
		Email:        "revoke-audit@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	// 吊销证书（CA4：发起人不作为入参，本服务无终端用户身份通道）
	_, err = svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{
		CertId: issueRes.CertId,
		Reason: "audit test revoke",
	})
	require.NoError(t, err)

	a := findAudit(t, recorded, "revoke_cert", "revoked")
	assert.Equal(t, "info", a.level)
	assert.Equal(t, "audit", a.msg)
	assert.Equal(t, "-", a.userID)
	assert.Equal(t, "revoke_cert", a.action)
	assert.Equal(t, "cert:"+issueRes.CertId, a.resource)
	assert.Equal(t, "revoked", a.result)
}

func TestAudit_RevokeCertificate_NotFound(t *testing.T) {
	recorded := testutil.ObserverLogger(t)

	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	_, err := svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{
		CertId: "CERT-ghost",
		Reason: "test",
	})
	require.Error(t, err)

	a := findAudit(t, recorded, "revoke_cert", "rejected")
	assert.Equal(t, "warn", a.level)
	assert.Equal(t, "audit_failure", a.msg)
	assert.Equal(t, "revoke_cert", a.action)
	assert.Equal(t, "cert:CERT-ghost", a.resource)
	assert.Equal(t, "rejected", a.result)
}
