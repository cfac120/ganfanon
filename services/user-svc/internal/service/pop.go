package service

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
)

// errInvalidPoP PoP 验签失败的统一哨兵（调用方映射 400 + 审计 result=pop_invalid）。
var errInvalidPoP = errors.New("pop: invalid proof of possession")

// VerifyPoP 注册 / 补发的 PoP 验签（U2 / U21 ③，与 CT3 签约数据契约同款）：
//
//	消息 = email ‖ public_key_pem ‖ nonce（不含 user_id）；
//	摘要 = SHA256(SHA256(消息))——双重哈希（单双哈希混用会令全部验签失败）；
//	签名 = RSASSA-PKCS1-v1_5(SHA-256) over 摘要。
//
// 同校验公钥约束：SPKI PEM（PKIX）、RSA、模长 ≥ 2048（U2「user-svc 校验公钥算法
// 为 RSA、模长 ≥ 2048、PEM 为合法 PKIX」；ca-svc IssueCertificate 不接收 pop_signature）。
func VerifyPoP(email, publicKeyPEM, nonce string, popSignature []byte) error {
	if email == "" || publicKeyPEM == "" || nonce == "" || len(popSignature) == 0 {
		return errInvalidPoP
	}
	block, _ := pem.Decode([]byte(publicKeyPEM))
	if block == nil || block.Type != "PUBLIC KEY" {
		return errInvalidPoP
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return errInvalidPoP
	}
	pub, ok := parsed.(*rsa.PublicKey)
	if !ok || pub.N == nil || pub.N.BitLen() < 2048 {
		return errInvalidPoP
	}
	// 双重哈希（U2 / GC32-39）：客户端先算 inner = SHA-256(email ‖ pem ‖ nonce)，再经 WebCrypto
	// RSASSA-PKCS1-v1_5(SHA-256) 对该 32 字节摘要签名（WebCrypto 会对输入再做一次 SHA-256）；
	// Go 标准库 rsa.VerifyPKCS1v15 不对 hashed 入参再次哈希，故此处须显式计算外层 SHA-256。
	inner := sha256.Sum256([]byte(email + publicKeyPEM + nonce))
	outer := sha256.Sum256(inner[:])
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, outer[:], popSignature); err != nil {
		return errInvalidPoP
	}
	return nil
}
