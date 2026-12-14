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

func TestContractDigest_RejectsInvalidHex(t *testing.T) {
	if _, err := ContractDigest("not-hex"); err == nil {
		t.Error("ContractDigest 非法 hex 应报错")
	}
	if _, err := ContractDigest("abcd"); err == nil {
		t.Error("ContractDigest 非 64 字符应报错")
	}
}
