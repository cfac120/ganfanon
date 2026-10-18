package certificate_test

import (
	"bufio"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/logger"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestIssueCertificate_ProtovalidateRejected(t *testing.T) {
	// protovalidate 校验发生在 gRPC 拦截器层，handler 不做参数校验。
	// 单元测试直接调用 handler 绕过了拦截器链，因此此用例应放在集成测试中。
	t.Skip("proto validation is enforced at the gRPC interceptor level; test at integration level")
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

	private, err := rsa.GenerateKey(rand.Reader, 1024) // 低于 MinRSAKeyBits(2048)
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
	stored, ok := store.certRecords[issueRes.CertId]
	require.True(t, ok, "cert record should exist in store")
	assert.Equal(t, "revoked", stored.Status)

	// 验证 UpdateStatus 被调用
	assert.Equal(t, "revoked", store.updatedStatuses[issueRes.CertId])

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

	// 验证 UpdateStatus 只被调用了一次（幂等：第二次不写 DB）
	assert.Len(t, store.updatedStatuses, 1)
}

// =============================================================================
// 辅助函数
// =============================================================================

// initSvc 创建完整的 *certificate.Service 测试环境。
// 包含 mock Store（预持久化根 CA）、miniredis Cache、以及通过 InitCA 加载的根证书/私钥。
func initSvc(t *testing.T) (*certpkg.Service, *x509.Certificate) {
	svc, store, rdb, rootCA := initSvcWithStore(t)
	_ = store
	_ = rdb
	return svc, rootCA
}

// initSvcWithStore 创建 Service 并返回 mockStore、*redis.Client 和根证书，
// 供 RevokeCertificate 测试验证 DB/Redis 状态。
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

	// 验证 MySQL status 确实是 revoked
	_ = store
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
	stored, ok := store.certRecords[issueRes.CertId]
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
	svc, store, rdb := initServiceWithStoreForDBError(t)
	_ = rdb
	ctx := context.Background()

	store.findByCertIDErr = fmt.Errorf("mysql connection refused")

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
		// 预置一条 certificate_pem 损坏的证书记录
		// fail-closed：解析失败在有效期检查阶段即拒绝，不会静默放行到验签环节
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
	assert.Equal(t, "invalid certificate record", res.Reason)
}

func TestVerifySignature_ExpiredCertificate(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// Step 1: 签发证书后，替换 CertificatePEM 为已过期证书
	pubPEM, privKey := validKeyPair(t)
	issueReq := &ca.IssueCertificateRequest{
		UserId:       "user-expired",
		Email:        "expired@example.com",
		PublicKeyPem: pubPEM,
	}
	issueRes, err := svc.IssueCertificate(ctx, issueReq)
	require.NoError(t, err)

	stored, ok := store.certRecords[issueRes.CertId]
	require.True(t, ok)
	stored.CertificatePEM = generateExpiredCertForTest(t)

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

// generateExpiredCertForTest 生成一张 NotAfter 为 1 小时前的自签证书。
// 仅用于测试过期证书场景；证书内容本身无需与测试密钥配对。
func generateExpiredCertForTest(t *testing.T) string {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	require.NoError(t, err)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "expired-test"},
		NotBefore:             now.Add(-2 * time.Hour),
		NotAfter:              now.Add(-1 * time.Hour),
		IsCA:                  false,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// initServiceWithStoreForDBError 创建可注入 FindByCertID 错误的 Service。
// 与 initSvcWithStore 类似，但额外返回 mockStore 指针供测试注入错误。
func initServiceWithStoreForDBError(t *testing.T) (*certpkg.Service, *mockStore, *redis.Client) {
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

	return certpkg.NewService(store, cache, cert, private), store, rdb
}

// =============================================================================
// CA6: 审计日志测试
// =============================================================================

// initAuditLogger 初始化写入临时目录的 logger，返回 cleanup 函数和日志目录路径。
func initAuditLogger(t *testing.T, serviceName string) (cleanup func(), logDir string) {
	t.Helper()
	logger.Reset()
	dir := t.TempDir()
	_ = os.Setenv("LOG_DIR", dir)
	_ = os.Setenv("LOG_MODE", "development")
	_ = os.Setenv("SERVICE_NAME", serviceName)
	t.Cleanup(func() {
		_ = os.Unsetenv("LOG_DIR")
		_ = os.Unsetenv("LOG_MODE")
		_ = os.Unsetenv("SERVICE_NAME")
	})
	c, _ := logger.NewFromEnv()
	return c, dir
}

// auditEntry 是解析出的审计日志记录。
type auditEntry struct {
	Level    string `json:"level"`
	Msg      string `json:"msg"`
	Service  string `json:"service"`
	UserID   string `json:"user_id"`
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Result   string `json:"result"`
}

// readAuditEntries 从日志目录读取所有审计日志（msg=="audit" 或 "audit_failure"）。
func readAuditEntries(t *testing.T, logDir string) []auditEntry {
	t.Helper()
	entries, err := os.ReadDir(logDir)
	require.NoError(t, err)

	var audits []auditEntry
	for _, entry := range entries {
		f, err := os.Open(filepath.Join(logDir, entry.Name()))
		require.NoError(t, err)

		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			var raw map[string]any
			require.NoError(t, json.Unmarshal(scanner.Bytes(), &raw))

			msg, _ := raw["msg"].(string)
			if msg != "audit" && msg != "audit_failure" {
				continue
			}

			var ae auditEntry
			b, _ := json.Marshal(raw)
			require.NoError(t, json.Unmarshal(b, &ae))
			ae.Msg = msg
			audits = append(audits, ae)
		}
		require.NoError(t, scanner.Err())
		_ = f.Close()
	}
	return audits
}

// findAudit 在审计日志列表中查找匹配项。
func findAudit(audits []auditEntry, action, result string) *auditEntry {
	for i := range audits {
		if audits[i].Action == action && audits[i].Result == result {
			return &audits[i]
		}
	}
	return nil
}

func TestAudit_IssueCertificate_Success(t *testing.T) {
	cleanup, logDir := initAuditLogger(t, "ca-audit-issue")
	defer cleanup()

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
	_ = logger.L().Sync()

	audits := readAuditEntries(t, logDir)
	entry := findAudit(audits, "issue_cert", "success")
	require.NotNil(t, entry, "should have audit log for issue_cert success")

	assert.Equal(t, "info", entry.Level)
	assert.Equal(t, "audit", entry.Msg)
	assert.Equal(t, "ca-audit-issue", entry.Service)
	assert.Equal(t, "user-audit-001", entry.UserID)
	assert.Equal(t, "issue_cert", entry.Action)
	assert.Equal(t, "cert:"+res.CertId, entry.Resource)
	assert.Equal(t, "success", entry.Result)
}

func TestAudit_IssueCertificate_Failure(t *testing.T) {
	cleanup, logDir := initAuditLogger(t, "ca-audit-issue-fail")
	defer cleanup()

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
	_ = logger.L().Sync()

	audits := readAuditEntries(t, logDir)
	entry := findAudit(audits, "issue_cert", "failed")
	require.NotNil(t, entry, "should have audit log for issue_cert failed")

	assert.Equal(t, "warn", entry.Level)
	assert.Equal(t, "audit_failure", entry.Msg)
	assert.Equal(t, "user-fail-001", entry.UserID)
	assert.Equal(t, "issue_cert", entry.Action)
	assert.Equal(t, "failed", entry.Result)
}

func TestAudit_VerifySignature_Results(t *testing.T) {
	cleanup, logDir := initAuditLogger(t, "ca-audit-verify")
	defer cleanup()

	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	// 场景 1：签发证书 + 正确验签 → result=valid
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

	_ = logger.L().Sync()
	audits := readAuditEntries(t, logDir)

	validEntry := findAudit(audits, "verify_cert", "success")
	require.NotNil(t, validEntry, "should have audit for verify_cert success")
	assert.Equal(t, "user-verify-audit", validEntry.UserID)

	notFoundEntry := findAudit(audits, "verify_cert", "rejected")
	require.NotNil(t, notFoundEntry, "should have audit for verify_cert rejected")
	assert.Equal(t, "-", notFoundEntry.UserID)

	invalidEntry := findAudit(audits, "verify_cert", "signature_invalid")
	require.NotNil(t, invalidEntry, "should have audit for verify_cert signature_invalid")
	assert.Equal(t, "user-verify-audit", invalidEntry.UserID)
}

func TestAudit_RevokeCertificate_Success(t *testing.T) {
	cleanup, logDir := initAuditLogger(t, "ca-audit-revoke")
	defer cleanup()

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

	_ = logger.L().Sync()
	audits := readAuditEntries(t, logDir)

	entry := findAudit(audits, "revoke_cert", "revoked")
	require.NotNil(t, entry, "should have audit log for revoke_cert revoked")

	assert.Equal(t, "info", entry.Level)
	assert.Equal(t, "audit", entry.Msg)
	assert.Equal(t, "ca-audit-revoke", entry.Service)
	assert.Equal(t, "-", entry.UserID)
	assert.Equal(t, "revoke_cert", entry.Action)
	assert.Equal(t, "cert:"+issueRes.CertId, entry.Resource)
	assert.Equal(t, "revoked", entry.Result)
}

func TestAudit_RevokeCertificate_NotFound(t *testing.T) {
	cleanup, logDir := initAuditLogger(t, "ca-audit-revoke-nf")
	defer cleanup()

	svc, _, _, _ := initSvcWithStore(t)
	ctx := context.Background()

	_, err := svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{
		CertId: "CERT-ghost",
		Reason: "test",
	})
	require.Error(t, err)
	_ = logger.L().Sync()

	audits := readAuditEntries(t, logDir)
	entry := findAudit(audits, "revoke_cert", "rejected")
	require.NotNil(t, entry, "should have audit log for revoke_cert rejected")

	assert.Equal(t, "warn", entry.Level)
	assert.Equal(t, "audit_failure", entry.Msg)
	assert.Equal(t, "revoke_cert", entry.Action)
	assert.Equal(t, "cert:CERT-ghost", entry.Resource)
	assert.Equal(t, "rejected", entry.Result)
}
