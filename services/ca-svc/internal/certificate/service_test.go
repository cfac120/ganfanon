package certificate_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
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

// MR106：本文件保留 TestMain 与 CA2 签发 / CA4 吊销 / CA10 单证查询用例；
// 验签面见 service_verify_test.go，审计面见 service_audit_test.go，
// 装配与断言助手见 helpers_test.go。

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
	// MR121：裸 if 断言改 testify（先判空再取 Bytes，避免 nil block 解引用 panic）
	require.NotNil(t, block, "签发响应必须是可解码 PEM")
	require.Equal(t, "CERTIFICATE", block.Type, "persisted CertPEM is not a valid PEM CERTIFICATE block")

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

// TestGetCertificate_DBError MySQL 不可用 → Unavailable（fail-closed，CA5 同口径；
// findCertRecord 复用）。MR120：改用通用 initSvcWithStore + setFindByErr。
func TestGetCertificate_DBError(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
	store.setFindByErr(fmt.Errorf("mysql down"))

	_, err := svc.GetCertificate(context.Background(), &ca.GetCertificateRequest{CertId: "CERT-any"})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}
