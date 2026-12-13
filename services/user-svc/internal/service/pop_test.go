package service_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
)

// popCase 组装一份 PoP 材料（PKIX 公钥 PEM + 按 U2 双重哈希口径的签名）：
// digest = SHA256(SHA256(email ‖ public_key_pem ‖ nonce))，签名走 RSASSA-PKCS1-v1_5。
// Go 标准库 rsa.SignPKCS1v15 不对 hashed 入参再次哈希，须显式传入外层 32 字节摘要（与 WebCrypto
// crypto.subtle.sign({name:"RSASSA-PKCS1-v1_5", hash:"SHA-256"}, key, inner) 等价）。
func popCase(t *testing.T, key *rsa.PrivateKey, email, nonce string) (pubPEM string, signature []byte) {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	pubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	inner := sha256.Sum256([]byte(email + pubPEM + nonce))
	outer := sha256.Sum256(inner[:])
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, outer[:])
	require.NoError(t, err)
	return pubPEM, sig
}

// TestVerifyPoP_KeyConstraintsAndDigest 断言 U2 的 PoP 与公钥约束（GC32 必测场景：
// pop_signature 无效或公钥模长 < 2048 → 拒绝签发）：合法 RSA-2048 + 双重哈希通过；
// 单重哈希、1024 位模长、签名与被签内容不符、非 PKIX、空入参一律拒绝。
func TestVerifyPoP_KeyConstraintsAndDigest(t *testing.T) {
	const email = "buyer@example.com"

	require.NotNil(t, testRSAKey, "register_test.go 的 RSA-2048 测试密钥应已就绪")
	pub2048, sig2048 := popCase(t, testRSAKey, email, testNonce)

	t.Run("RSA-2048 双重哈希通过", func(t *testing.T) {
		require.NoError(t, service.VerifyPoP(email, pub2048, testNonce, sig2048))
	})

	t.Run("单重哈希拒绝（U2 / GC32 双重哈希护栏）", func(t *testing.T) {
		inner := sha256.Sum256([]byte(email + pub2048 + testNonce))
		singleSig, err := rsa.SignPKCS1v15(rand.Reader, testRSAKey, crypto.SHA256, inner[:])
		require.NoError(t, err)
		assert.Error(t, service.VerifyPoP(email, pub2048, testNonce, singleSig),
			"单重哈希签名必须被拒绝（U2 要求 SHA256(SHA256(email‖pem‖nonce))）")
	})

	t.Run("模长 1024 拒绝", func(t *testing.T) {
		key1024, err := rsa.GenerateKey(rand.Reader, 1024)
		require.NoError(t, err)
		pub, sig := popCase(t, key1024, email, testNonce)
		assert.Error(t, service.VerifyPoP(email, pub, testNonce, sig),
			"模长 <2048 必须拒绝（U2 / GC32）")
	})

	t.Run("签名与被签 email 不一致拒绝", func(t *testing.T) {
		assert.Error(t, service.VerifyPoP("other@example.com", pub2048, testNonce, sig2048))
	})

	t.Run("nonce 不一致拒绝", func(t *testing.T) {
		assert.Error(t, service.VerifyPoP(email, pub2048, "other-nonce", sig2048))
	})

	t.Run("PEM 非 PKIX 段拒绝", func(t *testing.T) {
		privPEM := string(pem.EncodeToMemory(&pem.Block{
			Type: "PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testRSAKey),
		}))
		assert.Error(t, service.VerifyPoP(email, privPEM, testNonce, sig2048))
	})

	t.Run("空入参拒绝", func(t *testing.T) {
		assert.Error(t, service.VerifyPoP("", pub2048, testNonce, sig2048))
		assert.Error(t, service.VerifyPoP(email, "", testNonce, sig2048))
		assert.Error(t, service.VerifyPoP(email, pub2048, "", sig2048))
		assert.Error(t, service.VerifyPoP(email, pub2048, testNonce, nil))
	})
}

// TestRegister_PoPShortKeyRejected 服务级断言：模长 <2048 的公钥在 user-svc 侧即被拒
// （400 + 审计 result=pop_invalid），**不得转 ca-svc 签发**（U2 顺序：PoP 通过后才签），
// 也不得写 users 行（sqlmock 只登记邮箱预检查，误写即 ExpectationsWereMet 失败）。
func TestRegister_PoPShortKeyRejected(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, _, mock := newSQLStore(t)
	ca := &fakeCA{certID: "CERT-1"}

	key1024, err := rsa.GenerateKey(rand.Reader, 1024)
	require.NoError(t, err)
	pubPEM, sig := popCase(t, key1024, "buyer@example.com", testNonce)

	mock.ExpectQuery("SELECT .+ FROM users WHERE email").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{salesID: "S-9"},
		newChallenge(), nil, fakeWithTx())

	req := validRegisterReq() // PoP 材料默认 2048，此处整体换成 1024
	req.Email = "buyer@example.com"
	req.PublicKeyPem = pubPEM
	req.PopSignature = sig

	resp, err := svc.Register(t.Context(), req)
	require.Error(t, err)
	assert.Nil(t, resp)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "invalid proof of possession")
	assert.Zero(t, ca.issueCalls, "PoP 未通过不得转 CA 签发（U2）")
	require.NoError(t, mock.ExpectationsWereMet())

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1, "验签失败落审计 result=pop_invalid（L19）")
	assert.Equal(t, "pop_invalid", audits[0].ContextMap()["result"])
}
