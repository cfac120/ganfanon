package testkit

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func testRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := GenerateRSAKey(2048)
	if err != nil {
		t.Fatalf("GenerateRSAKey: %v", err)
	}
	return k
}

func TestGenerateRSAKey_RejectsBelow2048(t *testing.T) {
	if _, err := GenerateRSAKey(1024); err == nil {
		t.Error("GenerateRSAKey(1024) should error (RSA>=2048)")
	}
}

func TestPublicKeySPKIPEM_Format(t *testing.T) {
	k := testRSAKey(t)
	pem, err := PublicKeySPKIPEM(&k.PublicKey)
	if err != nil {
		t.Fatalf("PublicKeySPKIPEM: %v", err)
	}
	if !strings.HasPrefix(pem, "-----BEGIN PUBLIC KEY-----") {
		t.Errorf("须 SPKI PKIX PEM（BEGIN PUBLIC KEY），got %q", pem[:40])
	}
}

// TestPoP_KnownAnswer_DoubleHash 锁定 U2/GC32-39：outer=SHA256(SHA256(email‖pem‖nonce))，
// SignPKCS1v15 传入外层 32 字节摘要（不再哈希）。签名须对双层 outer 验签通过、对单层 inner 失败。
func TestPoP_KnownAnswer_DoubleHash(t *testing.T) {
	k := testRSAKey(t)
	pem, err := PublicKeySPKIPEM(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	const email, nonce = "a@e2e.invalid", "nonce-xyz"
	msg := email + pem + nonce
	inner := sha256.Sum256([]byte(msg))
	outer := sha256.Sum256(inner[:])

	if got := PoPDigest(email, pem, nonce); got != outer {
		t.Fatalf("PoPDigest 不等于独立计算的双层哈希 outer")
	}

	sigB64, err := PoPSign(k, email, pem, nonce)
	if err != nil {
		t.Fatalf("PoPSign: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		t.Fatalf("PoP 签名须标准 base64: %v", err)
	}
	// 双层 outer 验签通过
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, outer[:], sig); err != nil {
		t.Fatalf("PoP 签名须对双层哈希 outer 验签通过: %v", err)
	}
	// 单层 inner 验签必须失败（防 helper 误用单层）
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, inner[:], sig); err == nil {
		t.Error("PoP 签名不应对单层 inner 验签通过（须双层哈希）")
	}
}

// TestContract_KnownAnswer_DoubleHash 锁定 CT3③：docHashHex(64hex)→hex解码32字节→digest=SHA256(docHashBytes)，
// SignPKCS1v15 传 digest[:]。签名须对 digest 验签通过、对原始 docHashBytes 失败。
func TestContract_KnownAnswer_DoubleHash(t *testing.T) {
	k := testRSAKey(t)
	docHash := sha256.Sum256([]byte("canonical contract text"))
	docHashHex := hex.EncodeToString(docHash[:]) // 64 字符小写 hex
	if len(docHashHex) != 64 {
		t.Fatalf("docHashHex len %d != 64", len(docHashHex))
	}
	docHashBytes, _ := hex.DecodeString(docHashHex)
	digest := sha256.Sum256(docHashBytes)

	gotDigest, err := ContractDigest(docHashHex)
	if err != nil {
		t.Fatalf("ContractDigest: %v", err)
	}
	if gotDigest != digest {
		t.Fatal("ContractDigest 不等于独立计算的 SHA256(docHashBytes)")
	}

	sigB64, err := ContractSign(k, docHashHex)
	if err != nil {
		t.Fatalf("ContractSign: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		t.Fatalf("合同签名须标准 base64: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("合同签名须对 digest=SHA256(docHashBytes) 验签通过: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, docHashBytes, sig); err == nil {
		t.Error("合同签名不应对原始 docHashBytes 验签通过（须再哈希一层）")
	}
}

// TestPoPContract_PathsNotMixed 两套路径摘要口径不同，互不混用。
func TestPoPContract_PathsNotMixed(t *testing.T) {
	k := testRSAKey(t)
	pem, _ := PublicKeySPKIPEM(&k.PublicKey)
	// 用合同 docHashHex 当作 PoP 的 nonce 输入，两套 digest 不应相同。
	docHash := sha256.Sum256([]byte("doc"))
	docHashHex := hex.EncodeToString(docHash[:])
	popDigest := PoPDigest("a@e2e.invalid", pem, docHashHex)
	contractDigest, _ := ContractDigest(docHashHex)
	if popDigest == contractDigest {
		t.Error("PoP 与合同签章摘要口径不应相同（防混用）")
	}
	// PoP 签名不能用合同 digest 验签通过。
	sigB64, _ := PoPSign(k, "a@e2e.invalid", pem, docHashHex)
	sig, _ := base64.StdEncoding.DecodeString(sigB64)
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, contractDigest[:], sig); err == nil {
		t.Error("PoP 签名不应用合同 digest 验签通过")
	}
}

// 已知答案向量（KAT）：公钥为一次性生成的 RSA-2048 公钥（私钥已弃，不入库）；期望摘要由独立实现
// （Python hashlib / openssl）离线算出，用来锚定拼接顺序与哈希层数——不靠与实现同公式的即时重算。
const (
	katPublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAlOZTQtiP7EO5xzBHtqUL
jEbOvjeHHQJ6sAGoyvPBz51i3mZRxFC1OIcrLueSPzTIo49OAYwfW7pib2ru2MX8
YmAWzw6sSYr1ghfFaRjV/HrrymVVP4caWZUXTYc/zRSuGoElBGzPBqucfldbImCX
mm56V2u34BF/zPEd/8f9KaJrBp1sWbo/08ad0XX5oDt3FBSLKBtYFiA/cLcQ54Ok
9vwmxDIG1nD3qY1Md3lUDDEK66WEmsGHb2/oC6isNbO299PwFzRFpF3fJwIOMaJU
tKrA34RrMforA/+z9Eip90ViWEtKQqho8Q5JEW7268B56MaSi4DDqlPFsoawfo+W
zwIDAQAB
-----END PUBLIC KEY-----
`
	katEmail    = "kat@e2e.invalid"
	katNonce    = "e2e-pop-kat-nonce-0001"
	katInnerHex = "9fc669253f8b9f4bf6cee4115855babf1c8268d3b960122caf92a12f82aebe41" // SHA256(email‖pem‖nonce)
	katOuterHex = "2347e53fdf9739b3dce31873954f5045e8004394500807b1f30d1e8e7513ada1" // SHA256(inner)
	katDocHash  = "544b2448c5599fb1e8f56f611ef38bf4bb5f14ccc125738c16f41d5374630cc6" // 64 字符小写 hex
	katContract = "9b3f77f5f5462c8a38c8f4a587b058fa641f53bdf11301851ebfc5213784293a" // SHA256(hexdecode(doc_hash))
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex: %v", err)
	}
	return b
}

// TestPoP_KnownAnswer_FixedVector 固定向量锚定 U2 双重哈希的拼接顺序与层数：
// PoPDigest 须等于独立算出的 outer；PoPSign 的签名须对外层摘要验签通过、对单层 inner 失败
// （rsa.SignPKCS1v15 不再哈希入参，必须显式传外层 32 字节）。
func TestPoP_KnownAnswer_FixedVector(t *testing.T) {
	inner, outer := mustHex(t, katInnerHex), mustHex(t, katOuterHex)
	if got := PoPDigest(katEmail, katPublicKeyPEM, katNonce); hex.EncodeToString(got[:]) != katOuterHex {
		t.Fatalf("PoPDigest = %x, want %s（email‖pem‖nonce 的双层哈希）", got, katOuterHex)
	}
	k := testRSAKey(t)
	sig, err := base64.StdEncoding.DecodeString(mustPoPSign(t, k))
	if err != nil {
		t.Fatalf("PoP 签名须标准 base64: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, outer, sig); err != nil {
		t.Fatalf("PoP 签名须对已知答案 outer 验签通过: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, inner, sig); err == nil {
		t.Error("PoP 签名不得对单层 inner 验签通过")
	}
}

func mustPoPSign(t *testing.T, k *rsa.PrivateKey) string {
	t.Helper()
	sig, err := PoPSign(k, katEmail, katPublicKeyPEM, katNonce)
	if err != nil {
		t.Fatalf("PoPSign: %v", err)
	}
	return sig
}

// TestContract_KnownAnswer_FixedVector 固定向量锚定 CT3 ③：document_hash hex 解码为 32 字节后再取
// SHA256；签名对该 digest 验签通过、对原始 docHashBytes 失败。
func TestContract_KnownAnswer_FixedVector(t *testing.T) {
	digest, docHashBytes := mustHex(t, katContract), mustHex(t, katDocHash)
	got, err := ContractDigest(katDocHash)
	if err != nil {
		t.Fatalf("ContractDigest: %v", err)
	}
	if hex.EncodeToString(got[:]) != katContract {
		t.Fatalf("ContractDigest = %x, want %s", got[:], katContract)
	}
	k := testRSAKey(t)
	sigB64, err := ContractSign(k, katDocHash)
	if err != nil {
		t.Fatalf("ContractSign: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		t.Fatalf("合同签名须标准 base64: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, digest, sig); err != nil {
		t.Fatalf("合同签名须对已知答案 digest 验签通过: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, docHashBytes, sig); err == nil {
		t.Error("合同签名不得对原始 docHashBytes 验签通过")
	}
}

// TestPoPContract_FixedVectorsNotInterchangeable 两套已知答案互不通用：PoP 签名过不了合同 digest，反之亦然。
func TestPoPContract_FixedVectorsNotInterchangeable(t *testing.T) {
	k := testRSAKey(t)
	outer, digest := mustHex(t, katOuterHex), mustHex(t, katContract)
	popSig, _ := base64.StdEncoding.DecodeString(mustPoPSign(t, k))
	contractSig, _ := base64.StdEncoding.DecodeString(func() string {
		s, err := ContractSign(k, katDocHash)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}())
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, digest, popSig); err == nil {
		t.Error("PoP 签名不应对合同 digest 验签通过")
	}
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, outer, contractSig); err == nil {
		t.Error("合同签名不应对 PoP outer 验签通过")
	}
}

func TestContractDigest_RejectsInvalidHex(t *testing.T) {
	if _, err := ContractDigest("not-hex"); err == nil {
		t.Error("ContractDigest 非法 hex 应报错")
	}
	if _, err := ContractDigest("abcd"); err == nil {
		t.Error("ContractDigest 非 64 字符应报错")
	}
	if _, err := ContractDigest(strings.ToUpper(katDocHash)); err == nil {
		t.Error("ContractDigest 大写 hex 应报错")
	}
}
