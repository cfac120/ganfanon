package certificate_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/alicebob/miniredis/v2"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

// =============================================================================
// 测试装配与通用助手（MR106：自 service_test.go「辅助函数」段集中至此）
// =============================================================================

// initSvc 创建完整的 *certificate.Service 测试环境（只要根证书，不对外暴露 store/redis）。
func initSvc(t *testing.T) (*certpkg.Service, *x509.Certificate) {
	t.Helper() // MR119：失败行号指回调用点（与 initSvcWithStore 同款纪律）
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
	require.NoError(t, err, "InitCA (restart)")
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
// 审计断言助手（原 service_test.go CA6 段迁入；用例见 service_audit_test.go）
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
