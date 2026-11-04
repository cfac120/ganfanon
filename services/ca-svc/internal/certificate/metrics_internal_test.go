package certificate

// metrics_internal_test.go 覆盖四项 ca_* 计数器的**递增语义**（GC52 / CA2 / CA3 / CA4 登记口径）。
// 必须是包内测试：计数器不导出（无包外消费点），而「成功才计数 / 幂等重放不计数 / 失败不计数」
// 这几条正是本包最容易被无声破坏的地方——把 Inc() 删掉或挪进失败分支，此前无任何用例失败。
// 计数器是进程级单例，故一律断「前后差值」而非绝对值；本包无 t.Parallel 用例，差值断言成立。

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gantest "github.com/cfac120/ganfanon/pkg/testutil"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
)

// 两个 testutil 同名：本包内 prometheus 的计数助手用原名，
// 仓内日志注入助手用 gantest 别名（与 contract 模块的 ObserverLogger 用法同源）。

// mStore 是 Store 的最小内存实现（仅本文件使用，与 ca_test.go 的 mockStore 分属两个包）。
type mStore struct {
	root        *RootCARecord
	insertErr   error // Insert 可注入错误（签发失败路径）
	revokeErr   error // Revoke 可注入错误（吊销依赖故障）
	findErr     error // FindByCertID 可注入错误（依赖故障 → failed 标签）
	certs       map[string]*CertRecord
	revokeCalls int
}

func (s *mStore) Insert(_ context.Context, r *CertRecord) error {
	if s.insertErr != nil {
		return s.insertErr
	}
	if s.certs == nil {
		s.certs = make(map[string]*CertRecord)
	}
	s.certs[r.CertID] = r
	return nil
}

func (s *mStore) FindByCertID(_ context.Context, certID string) (*CertRecord, error) {
	if s.findErr != nil {
		return nil, s.findErr
	}
	if r, ok := s.certs[certID]; ok {
		return r, nil
	}
	return nil, nil
}

func (s *mStore) Revoke(_ context.Context, certID, reason string, revokedAt time.Time) error {
	s.revokeCalls++
	if s.revokeErr != nil {
		return s.revokeErr
	}
	if r, ok := s.certs[certID]; ok {
		r.Status = "revoked"
		r.RevokedAt = &revokedAt
		if reason != "" {
			r.Reason = &reason
		}
	}
	return nil
}

func (s *mStore) GetRootCA(_ context.Context) (*RootCARecord, error) { return s.root, nil }

func (s *mStore) InsertRootCAIgnore(_ context.Context, r *RootCARecord) (bool, error) {
	s.root = r
	return true, nil
}

// mCache 是 Cache 的可控替身：crlErr 非空即模拟 Redis 不可用（降级路径）。
type mCache struct {
	crlErr error
}

func (c *mCache) AddRevoked(_ context.Context, _ string) error { return nil }

func (c *mCache) IsRevoked(_ context.Context, _ string) (bool, error) {
	if c.crlErr != nil {
		return false, c.crlErr
	}
	return false, nil
}

// newMetricsSvc 装配带替身的 Service（真实 InitCA 自举根证书，日志经 ObserverLogger 注入）。
func newMetricsSvc(t *testing.T) (*Service, *mStore, *mCache, *rsa.PrivateKey) {
	t.Helper()

	// 业务方法内 logger.LFromContext 需要全局 logger，否则 panic；observer 自动恢复上一实例。
	gantest.ObserverLogger(t)

	masterKey := make([]byte, 32)
	_, err := rand.Read(masterKey)
	require.NoError(t, err)

	store := &mStore{}
	rootCert, rootKey, err := InitCA(context.Background(), store, masterKey)
	require.NoError(t, err)

	cache := &mCache{}
	return NewService(store, cache, rootCert, rootKey), store, cache, rootKey
}

// testPublicKeyPEM 生成一张随机 RSA-2048 密钥的 PKIX 公钥 PEM（MR124：
// 替代原 IIFE 内联写法——那处把生成逻辑就地复制并用 `_` 吞掉私钥）。
func testPublicKeyPEM(t *testing.T) string {
	t.Helper()

	p, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&p.PublicKey)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// issueUserCert 经真实签发路径落一张证书，返回 cert_id 与对应私钥。
func issueUserCert(t *testing.T, svc *Service, userID string) (string, *rsa.PrivateKey) {
	t.Helper()

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	require.NoError(t, err)
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	res, err := svc.IssueCertificate(context.Background(), &ca.IssueCertificateRequest{
		UserId:       userID,
		Email:        userID + "@example.com",
		PublicKeyPem: pubPEM,
	})
	require.NoError(t, err)
	return res.CertId, privKey
}

// signDocHash 按 CA3 ④ / CT3 ③ 契约签名：签名覆盖 SHA256(document_hash)。
func signDocHash(t *testing.T, privKey *rsa.PrivateKey, documentHash []byte) []byte {
	t.Helper()

	digest := sha256.Sum256(documentHash)
	sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
	require.NoError(t, err)
	return sig
}

func docHashOf(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// TestMetrics_CertificatesIssuedTotal 断言 CA2 登记口径：行落库成功后递增，
// CreateCertificate / Insert 失败路径**不递增**（失败计数不得混进签发成功数）。
func TestMetrics_CertificatesIssuedTotal(t *testing.T) {
	svc, store, _, _ := newMetricsSvc(t)
	ctx := context.Background()

	pubPEM := testPublicKeyPEM(t)

	// 1) 写失败：不得递增
	store.insertErr = errors.New("mysql down")
	before := testutil.ToFloat64(caCertificatesIssuedTotal)
	_, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId: "user-metric-fail", Email: "f@example.com", PublicKeyPem: pubPEM,
	})
	require.Error(t, err)
	require.Equal(t, before, testutil.ToFloat64(caCertificatesIssuedTotal),
		"Insert 失败不得递增 ca_certificates_issued_total")

	// 2) 成功签发：恰好 +1
	store.insertErr = nil
	before = testutil.ToFloat64(caCertificatesIssuedTotal)
	_, err = svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId: "user-metric-ok", Email: "o@example.com", PublicKeyPem: pubPEM,
	})
	require.NoError(t, err)
	require.Equal(t, before+1, testutil.ToFloat64(caCertificatesIssuedTotal),
		"成功签发必须恰好递增 1")
}

// TestMetrics_CertificatesRevokedTotal 断言 CA4 登记口径：仅首次落定 revoked 递增，
// 幂等重复吊销与依赖层失败均不计。
func TestMetrics_CertificatesRevokedTotal(t *testing.T) {
	svc, store, _, _ := newMetricsSvc(t)
	ctx := context.Background()

	certID, _ := issueUserCert(t, svc, "user-metric-revoke")

	// 1) 依赖失败：不得递增
	store.revokeErr = errors.New("mysql down")
	before := testutil.ToFloat64(caCertificatesRevokedTotal)
	_, err := svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{CertId: certID, Reason: "r"})
	require.Error(t, err)
	require.Equal(t, before, testutil.ToFloat64(caCertificatesRevokedTotal),
		"吊销失败不得递增 ca_certificates_revoked_total")

	// 2) 首次吊销：恰好 +1
	store.revokeErr = nil
	_, err = svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{CertId: certID, Reason: "r"})
	require.NoError(t, err)
	require.Equal(t, before+1, testutil.ToFloat64(caCertificatesRevokedTotal),
		"首次吊销必须恰好递增 1")

	// 3) 幂等重复吊销：不再递增（CA4）
	_, err = svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{CertId: certID, Reason: "again"})
	require.NoError(t, err)
	require.Equal(t, before+1, testutil.ToFloat64(caCertificatesRevokedTotal),
		"幂等重复吊销不得再递增")
	require.Equal(t, 2, store.revokeCalls, "幂等分支应在 service 层短路，第 3 次不得再调 store.Revoke")
}

// TestMetrics_SignatureVerificationsTotal 断言 CA3 登记的四个 result 标签各自递增一次：
// success（通过）/ rejected（记录不存在）/ signature_invalid（签名不匹配）/ failed（依赖故障）。
func TestMetrics_SignatureVerificationsTotal(t *testing.T) {
	svc, store, _, _ := newMetricsSvc(t)
	ctx := context.Background()

	certID, privKey := issueUserCert(t, svc, "user-metric-verify")
	hash := docHashOf("metric-doc")
	goodSig := signDocHash(t, privKey, hash)
	otherPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	badSig := signDocHash(t, otherPriv, hash)

	// 标签值取自 CA3 / GC52 登记集合，不得自造
	before := map[string]float64{
		"success":           testutil.ToFloat64(caSignatureVerificationsTotal.WithLabelValues("success")),
		"rejected":          testutil.ToFloat64(caSignatureVerificationsTotal.WithLabelValues("rejected")),
		"signature_invalid": testutil.ToFloat64(caSignatureVerificationsTotal.WithLabelValues("signature_invalid")),
		"failed":            testutil.ToFloat64(caSignatureVerificationsTotal.WithLabelValues("failed")),
	}

	// ① success
	_, err = svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: certID, DocumentHash: hash, Signature: goodSig,
	})
	require.NoError(t, err)

	// ② rejected（记录不存在 → FailedPrecondition）
	_, err = svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: "CERT-absent", DocumentHash: hash, Signature: goodSig,
	})
	require.Error(t, err)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))

	// ③ signature_invalid
	res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: certID, DocumentHash: hash, Signature: badSig,
	})
	require.NoError(t, err)
	require.False(t, res.Valid)

	// ④ failed（MySQL 不可用 → Unavailable，绝不伪装成 valid=false）
	store.findErr = errors.New("mysql down")
	_, err = svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: "CERT-any", DocumentHash: hash, Signature: goodSig,
	})
	require.Error(t, err)
	require.Equal(t, codes.Unavailable, status.Code(err))

	for label, want := range map[string]float64{
		"success":           before["success"] + 1,
		"rejected":          before["rejected"] + 1,
		"signature_invalid": before["signature_invalid"] + 1,
		"failed":            before["failed"] + 1,
	} {
		require.Equal(t, want, testutil.ToFloat64(caSignatureVerificationsTotal.WithLabelValues(label)),
			"ca_signature_verifications_total{result=%q} 应恰好递增 1", label)
	}
}

// TestMetrics_CRLFallbackTotal 断言 CA3 ② / CA5 的降级面：Redis 出错时 WARN + 递增一次后
// 继续 MySQL 判定（此前该计数只在外部测试包断言，计数器不导出后移入本包）。
func TestMetrics_CRLFallbackTotal(t *testing.T) {
	svc, _, cache, _ := newMetricsSvc(t)
	ctx := context.Background()

	certID, privKey := issueUserCert(t, svc, "user-metric-crl")
	hash := docHashOf("crl-doc")
	sig := signDocHash(t, privKey, hash)

	cache.crlErr = errors.New("redis unavailable")

	before := testutil.ToFloat64(caCRLFallbackTotal)
	res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: certID, DocumentHash: hash, Signature: sig,
	})
	require.NoError(t, err)
	require.True(t, res.Valid, "Redis 故障不得拒绝合法验签（CA5 允许的唯一降级分支）")
	require.Equal(t, before+1, testutil.ToFloat64(caCRLFallbackTotal),
		"ca_crl_fallback_total 应在降级时恰好递增 1")
}
