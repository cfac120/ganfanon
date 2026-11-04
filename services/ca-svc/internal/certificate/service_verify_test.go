package certificate_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// =============================================================================
// CA5: VerifySignature 测试（MR106：自 service_test.go 拆入）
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

// TestVerifySignature_DBError fail-closed（CA5）：MySQL 不可用 → Unavailable。
// MR120：改用通用 initSvcWithStore + setFindByErr，删除专用装配变体。
func TestVerifySignature_DBError(t *testing.T) {
	svc, store, _, _ := initSvcWithStore(t)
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

// =============================================================================
// CA3 ② / CA5：Redis 故障降级（GC32 必测场景「CRL 四段判定」服务级覆盖）
// （MR106：原夹在 CA10 与辅助函数段之间，随验签面归位本文件）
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
