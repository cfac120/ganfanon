package jwtx

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// refresh token 算法原语常量。
const (
	// refreshTokenBytes = 32（32B `crypto/rand` → base64url）。
	refreshTokenBytes = 32
	// refreshPayloadKeyLen = 32（AES-256-GCM）。
	refreshPayloadKeyLen = 32
	// refreshPayloadSalt / refreshPayloadInfo 为密文封装的 HKDF-SHA256 域分隔串：
	// **必须独立**，不得与 JWT 签名（HMAC）、`PAYMENT_HMAC_KEY`、`CA_MASTER_KEY` 等用途复用。
	refreshPayloadSalt = "ceramic-trade/jwtx/refresh-payload/v1/salt"
	refreshPayloadInfo = "ceramic-trade/jwtx/refresh-payload/v1"
)

// ErrInvalidRefreshPayload 在密文格式非法或校验失败（错密钥 / 被篡改）时返回。
// 属服务端数据或凭据异常，**不得**映射为 4xx 用户输入错误。
var ErrInvalidRefreshPayload = errors.New("refresh payload is not a valid ciphertext")

// GenerateRefreshToken 生成不透明 refresh token：32B `crypto/rand` → base64url。
// **不是 JWT、不经 `JWT_SECRET` 签发**；服务端只存 [HashRefreshToken] 的哈希，禁止明文。
func GenerateRefreshToken() (string, error) {
	buf := make([]byte, refreshTokenBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("generate refresh token failed: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashRefreshToken 返回 `SHA-256(token)` 的 hex：作为
// `user:refresh:{user_id}:{token_hash}` 的键后缀，并以
// `user:refresh_lookup:{token_hash}` 反查 user_id。
func HashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// PayloadCipher 是密文封装的**可复用**装配体：HKDF-SHA256 派生与 AES-256-GCM
// 装配在构造期各做一次，之后每次 Encrypt / Decrypt 只做 nonce + Seal/Open。
// secret 在服务生命周期内固定，而 refresh 路径的 rotation 与窗口内复用会频繁调用，
// 复用本装配体可避免每次重新派生密钥的开销。
//
// 并发安全：Encrypt / Decrypt 只读持有的 AEAD（`cipher.AEAD` 本身并发安全，
// 唯一可变状态是每次新生成的 nonce），故同一实例可被多 goroutine 复用。
type PayloadCipher struct{ aead cipher.AEAD }

// NewPayloadCipher 由 `JWT_SECRET` 派生并装配 AEAD
// （HKDF-SHA256 → AES-256-GCM）。secret 为空返回 [ErrEmptySecret]，
// 与 [EncryptRefreshPayload] / [DecryptRefreshPayload] 同口径。
//
// 空密钥必须在此拒：**HKDF 本身接受空 IKM 并正常派生**（`hkdf.Key` 不校验
// secret 非空），空 secret 会派生出一个「全进程可复现」的固定密钥、密文照样能
// 加解密——鉴权材料缺失却静默通过，属 fail-open。fail-closed 闸门因此落在本构造点。
func NewPayloadCipher(secret string) (*PayloadCipher, error) {
	if secret == "" {
		return nil, ErrEmptySecret
	}
	aead, err := refreshPayloadGCM(secret)
	if err != nil {
		return nil, err
	}
	return &PayloadCipher{aead: aead}, nil
}

// Encrypt 封装密文，返回 base64url(nonce ‖ ciphertext‖tag)。
func (p *PayloadCipher) Encrypt(token string) (string, error) {
	nonce := make([]byte, p.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate refresh payload nonce failed: %w", err)
	}
	// Seal 把密文追加在 nonce 之后：返回值为 nonce ‖ ciphertext（自包含，便于单字段存储）。
	return base64.RawURLEncoding.EncodeToString(p.aead.Seal(nonce, nonce, []byte(token), nil)), nil
}

// Decrypt 解开密文，返回 token 明文。
// 明文属凭据材料：**禁止入日志**，调用方只能用于把该 token 原样回传客户端。
func (p *PayloadCipher) Decrypt(ciphertext string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRefreshPayload, err)
	}
	n := p.aead.NonceSize()
	if len(raw) <= n {
		return "", ErrInvalidRefreshPayload
	}
	plain, err := p.aead.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRefreshPayload, err)
	}
	return string(plain), nil
}

// EncryptRefreshPayload 用 `JWT_SECRET` 经 HKDF-SHA256 派生的 AES-256-GCM 密钥封装
// refresh token 明文，返回 base64url(nonce ‖ ciphertext‖tag)。
//
// 每次调用都重新派生密钥。**服务内重复调用应改用 [NewPayloadCipher] 复用装配体**；
// 本函数保留为一次性/低频场景的便捷入口。
func EncryptRefreshPayload(secret, token string) (string, error) {
	c, err := NewPayloadCipher(secret)
	if err != nil {
		return "", err
	}
	return c.Encrypt(token)
}

// DecryptRefreshPayload 解开封装的密文，返回 token 明文。
// 明文属凭据材料：**禁止入日志**，调用方只能用于把该 token 原样回传客户端。
//
// 每次调用都重新派生密钥。**服务内重复调用应改用 [NewPayloadCipher] 复用装配体**；
// 本函数保留为一次性/低频场景的便捷入口。
func DecryptRefreshPayload(secret, ciphertext string) (string, error) {
	c, err := NewPayloadCipher(secret)
	if err != nil {
		return "", err
	}
	return c.Decrypt(ciphertext)
}

// refreshPayloadGCM 派生并装配 AEAD：HKDF-SHA256(ikm=secret, salt, info) → AES-256-GCM。
func refreshPayloadGCM(secret string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, []byte(secret), []byte(refreshPayloadSalt), refreshPayloadInfo, refreshPayloadKeyLen)
	if err != nil {
		return nil, fmt.Errorf("derive refresh payload key failed: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init refresh payload cipher failed: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init refresh payload gcm failed: %w", err)
	}
	return gcm, nil
}
