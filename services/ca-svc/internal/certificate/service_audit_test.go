package certificate_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/testutil"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// =============================================================================
// CA6: 审计日志测试（MR106：自 service_test.go 拆入；断言助手见 helpers_test.go）
// =============================================================================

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
