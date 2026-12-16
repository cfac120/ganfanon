package testkit

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"strings"
)

// GenerateRSAKey 生成 >=2048 位 RSA 私钥（U2 / GC32-39）。
func GenerateRSAKey(bits int) (*rsa.PrivateKey, error) {
	if bits < 2048 {
		return nil, fmt.Errorf("RSA 密钥须 >=2048 位，got %d", bits)
	}
	return rsa.GenerateKey(rand.Reader, bits)
}

// PublicKeySPKIPEM 导出 SPKI PKIX PEM（BEGIN PUBLIC KEY，U2）。
func PublicKeySPKIPEM(pub *rsa.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", fmt.Errorf("marshal PKIX public key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// PoPDigest 注册/补发 PoP 双层哈希（U2 / GC32-39）：
// outer = SHA256(SHA256(email ‖ public_key_pem ‖ nonce))，消息不含 user_id。
func PoPDigest(email, publicKeyPEM, nonce string) [32]byte {
	msg := email + publicKeyPEM + nonce
	inner := sha256.Sum256([]byte(msg))
	return sha256.Sum256(inner[:])
}

// PoPSign 注册/补发 PoP 签名：rsa.SignPKCS1v15 显式传入外层 32 字节摘要（该函数不再哈希入参），
// 提交标准 base64。与合同签章路径严格分离（阶段 4.4）。
func PoPSign(key *rsa.PrivateKey, email, publicKeyPEM, nonce string) (string, error) {
	outer := PoPDigest(email, publicKeyPEM, nonce)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, outer[:])
	if err != nil {
		return "", fmt.Errorf("PoP sign: %w", err)
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// ContractDigest 合同签章双层哈希（CT3③ WebCrypto 等价）：
// document_hash 为 64 字符小写 hex，hex 解码为 32 字节后再算 digest = SHA256(docHashBytes)。
func ContractDigest(documentHashHex string) ([32]byte, error) {
	if len(documentHashHex) != 64 || documentHashHex != strings.ToLower(documentHashHex) {
		return [32]byte{}, fmt.Errorf("document_hash 须为 64 字符小写 hex")
	}
	b, err := hex.DecodeString(documentHashHex)
	if err != nil {
		return [32]byte{}, fmt.Errorf("document_hash 非法 hex: %w", err)
	}
	return sha256.Sum256(b), nil
}

// ContractSign 合同签章：rsa.SignPKCS1v15 显式传入 digest[:]（SHA256(docHashBytes)），提交标准 base64。
func ContractSign(key *rsa.PrivateKey, documentHashHex string) (string, error) {
	digest, err := ContractDigest(documentHashHex)
	if err != nil {
		return "", err
	}
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("contract sign: %w", err)
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}
