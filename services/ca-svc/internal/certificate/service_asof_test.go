package certificate_test

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"testing"
	"time"

	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// =============================================================================
// CA9 历史签章重验（as-of 判定）——VerifySignature 显式传 verify_at 时的四点修正
// =============================================================================

// spyCache 记录 IsRevoked 调用次数，用于证明 as-of 分支跳过 Redis CRL 段（CA9 ①）。
// 手写轻量替身，与 mockStore 同风格。
type spyCache struct {
	isRevokedCalls int
	revoked        bool // IsRevoked 的固定返回值（true = 命中 CRL）
}

func (c *spyCache) AddRevoked(_ context.Context, _ string) error { return nil }
func (c *spyCache) IsRevoked(_ context.Context, _ string) (bool, error) {
	c.isRevokedCalls++
	return c.revoked, nil
}

// newAsOfSvc 构造 as-of 测试专用 Service：mockStore + spyCache（可控 CRL 行为与调用计数）。
func newAsOfSvc(t *testing.T) (*certpkg.Service, *mockStore, *spyCache) {
	t.Helper()

	ctx := context.Background()
	masterKey := validMasterKey(t)
	store := &mockStore{rootCA: generateRootCARecord(t, masterKey)}

	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)

	cache := &spyCache{}
	return certpkg.NewService(store, cache, cert, private), store, cache
}

// issueAsOfCert 经真实签发路径落一张证书（NotBefore / NotAfter 随 X.509 模板落库），
// 返回签发结果与对应私钥。
func issueAsOfCert(t *testing.T, svc *certpkg.Service, userID string) (*ca.IssueCertificateResponse, *rsa.PrivateKey) {
	t.Helper()

	pubPEM, privKey := validKeyPair(t)
	issueRes, err := svc.IssueCertificate(context.Background(), &ca.IssueCertificateRequest{
		UserId:       userID,
		Email:        "asof@example.com",
		PublicKeyPem: pubPEM,
	})
	require.NoError(t, err)
	return issueRes, privKey
}

// findIssuedCert 从 mockStore 读回签发记录（as-of 用例需篡改 RevokedAt / NotBefore 等列）。
func findIssuedCert(t *testing.T, store *mockStore, certID string) *certpkg.CertRecord {
	t.Helper()
	record, err := store.FindByCertID(context.Background(), certID)
	require.NoError(t, err)
	require.NotNil(t, record)
	return record
}

func TestVerifySignature_AsOf_SkipsCRL(t *testing.T) {
	svc, store, cache := newAsOfSvc(t)
	ctx := context.Background()

	issueRes, privKey := issueAsOfCert(t, svc, "user-asof-001")
	cache.revoked = true // CRL 命中：若走实时判定必拒

	docHash := sha256.Sum256([]byte("asof-doc"))
	signature := signSHA256(t, privKey, docHash[:])

	record := findIssuedCert(t, store, issueRes.CertId)
	require.Nil(t, record.RevokedAt, "as-of 判定按 revoked_at 列，此处未吊销")

	res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
		VerifyAt:     timestamppb.Now(),
	})
	require.NoError(t, err)
	assert.True(t, res.Valid)
	assert.Zero(t, cache.isRevokedCalls, "CA9 ①：显式 verify_at 必须跳过 Redis CRL 段")
}

func TestVerifySignature_AsOf_RevokedAtJudgement(t *testing.T) {
	svc, store, _ := newAsOfSvc(t)
	ctx := context.Background()

	verifyAt := time.Now()
	revokedBefore := verifyAt.Add(-time.Hour)
	revokedAfter := verifyAt.Add(time.Hour)

	tests := []struct {
		name       string
		revokedAt  *time.Time
		status     string
		wantValid  bool
		wantReason string
	}{
		{
			name:       "revoked_at <= verify_at → 拒",
			revokedAt:  &revokedBefore,
			status:     "active",
			wantValid:  false,
			wantReason: "certificate revoked",
		},
		{
			name:       "revoked_at > verify_at → 放行",
			revokedAt:  &revokedAfter,
			status:     "active",
			wantValid:  true,
			wantReason: "",
		},
		{
			// CA9 ②：as-of 第 ③ 段只认 revoked_at 列、不看当前 status——
			// status=revoked 但吊销时间晚于 verify_at 时历史判定仍放行。
			name:       "status=revoked 但 revoked_at > verify_at → 放行",
			revokedAt:  &revokedAfter,
			status:     "revoked",
			wantValid:  true,
			wantReason: "",
		},
		{
			// CA9 ② 的等号边界：实现写的是 `!revokedAt.After(verifyAt)`（即 ≤ 即拒），
			// 不盖这一行则「恰好同时刻」的回退（改成严格 <）不会让任何用例失败。
			name:       "revoked_at == verify_at → 拒（等号边界）",
			revokedAt:  &verifyAt,
			status:     "revoked",
			wantValid:  false,
			wantReason: "certificate revoked",
		},
		{
			name:       "status=revoked 且 revoked_at 缺失 → 放行（as-of 忽略 status）",
			revokedAt:  nil,
			status:     "revoked",
			wantValid:  true,
			wantReason: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issueRes, privKey := issueAsOfCert(t, svc, "user-asof-002")
			record := findIssuedCert(t, store, issueRes.CertId)
			record.RevokedAt = tt.revokedAt
			record.Status = tt.status

			docHash := sha256.Sum256([]byte("asof-doc-2"))
			signature := signSHA256(t, privKey, docHash[:])

			res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
				CertId:       issueRes.CertId,
				DocumentHash: docHash[:],
				Signature:    signature,
				VerifyAt:     timestamppb.New(verifyAt),
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantValid, res.Valid)
			assert.Equal(t, tt.wantReason, res.Reason)
		})
	}
}

func TestVerifySignature_AsOf_ValidityWindow(t *testing.T) {
	svc, store, _ := newAsOfSvc(t)
	ctx := context.Background()

	issueRes, privKey := issueAsOfCert(t, svc, "user-asof-003")
	record := findIssuedCert(t, store, issueRes.CertId)
	notBefore := record.NotBefore
	notAfter := record.NotAfter
	require.False(t, notBefore.IsZero())
	require.False(t, notAfter.IsZero())

	docHash := sha256.Sum256([]byte("asof-doc-3"))
	signature := signSHA256(t, privKey, docHash[:])

	tests := []struct {
		name        string
		verifyAt    time.Time
		wantValid   bool
		wantReason  string
		wrongSigner bool // true = 用另一密钥签名（CA9 ③：验签公式不变的负向用例）
	}{
		{
			name:       "verify_at 早于 not_before → 尚未生效",
			verifyAt:   notBefore.Add(-time.Hour),
			wantValid:  false,
			wantReason: "certificate not yet valid",
		},
		{
			name:       "verify_at 晚于 not_after → 已过期",
			verifyAt:   notAfter.Add(time.Hour),
			wantValid:  false,
			wantReason: "certificate expired",
		},
		{
			name:       "verify_at 在窗口内 → 放行",
			verifyAt:   notBefore.Add(time.Hour),
			wantValid:  true,
			wantReason: "",
		},
		{
			// CA9 ③：验签公式不变（SHA256(document_hash) + PKCS1v15），错误签名仍拒
			name:        "窗口内但签名错误 → signature_invalid",
			verifyAt:    notBefore.Add(time.Hour),
			wantValid:   false,
			wantReason:  "signature verification failed",
			wrongSigner: true,
		},
		{
			// CA9 ③ 的等号边界：实现取 `not_before ≤ verify_at ≤ not_after`（含端点）——
			// 两个端点各占一行，回退为严格不等时立即失败。
			name:       "verify_at == not_before → 窗口内（左端点）",
			verifyAt:   notBefore,
			wantValid:  true,
			wantReason: "",
		},
		{
			name:       "verify_at == not_after → 窗口内（右端点）",
			verifyAt:   notAfter,
			wantValid:  true,
			wantReason: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 错签名场景由表字段驱动（旧写法按 tt.name 文本比对分支，改用例名即静默走错路）
			sig := signature
			if tt.wrongSigner {
				_, wrongKey := validKeyPair(t)
				sig = signSHA256(t, wrongKey, docHash[:])
			}
			res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
				CertId:       issueRes.CertId,
				DocumentHash: docHash[:],
				Signature:    sig,
				VerifyAt:     timestamppb.New(tt.verifyAt),
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantValid, res.Valid)
			assert.Equal(t, tt.wantReason, res.Reason)
		})
	}
}

func TestVerifySignature_AsOf_UnrecordedValidity(t *testing.T) {
	svc, store, _ := newAsOfSvc(t)
	ctx := context.Background()

	issueRes, privKey := issueAsOfCert(t, svc, "user-asof-004")
	record := findIssuedCert(t, store, issueRes.CertId)
	// 损坏行构造：CA7 建表即 NOT NULL、签发路径必写两列，正常不可达，此处手工置零值验证兜底分支
	record.NotBefore = time.Time{}
	record.NotAfter = time.Time{}

	docHash := sha256.Sum256([]byte("asof-doc-4"))
	signature := signSHA256(t, privKey, docHash[:])

	// CA9 ④：显式 verify_at 下不得按零值判「尚未生效 / 已过期」，一律 FailedPrecondition
	res, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    signature,
		VerifyAt:     timestamppb.Now(),
	})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "certificate validity not recorded")
}
