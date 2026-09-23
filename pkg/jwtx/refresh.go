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

// refresh token 算法原语常量（J3 / J13）。
const (
	// refreshTokenBytes = 32（J3：32B `crypto/rand` → base64url）。
	refreshTokenBytes = 32
	// refreshPayloadKeyLen = 32（J13：AES-256-GCM）。
	refreshPayloadKeyLen = 32
	// refreshPayloadSalt / refreshPayloadInfo 为 J13 密文封装的 HKDF-SHA256 域分隔串：
	// **必须独立**，不得与 JWT 签名（HMAC）、`PAYMENT_HMAC_KEY`、`CA_MASTER_KEY` 等用途复用。
	refreshPayloadSalt = "ceramic-trade/jwtx/refresh-payload/v1/salt"
	refreshPayloadInfo = "ceramic-trade/jwtx/refresh-payload/v1"
)

// ErrInvalidRefreshPayload 在 J13 密文格式非法或校验失败（错密钥 / 被篡改）时返回。
// 属服务端数据或凭据异常，**不得**映射为 4xx 用户输入错误。
var ErrInvalidRefreshPayload = errors.New("refresh payload is not a valid ciphertext")

// GenerateRefreshToken 生成不透明 refresh token（J3）：32B `crypto/rand` → base64url。
// **不是 JWT、不经 `JWT_SECRET` 签发**；服务端只存 [HashRefreshToken] 的哈希，禁止明文。
func GenerateRefreshToken() (string, error) {
	buf := make([]byte, refreshTokenBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("generate refresh token failed: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashRefreshToken 返回 `SHA-256(token)` 的 hex（J4）：作为
// `user:refresh:{user_id}:{token_hash}` 的键后缀，并以
// `user:refresh_lookup:{token_hash}` 反查 user_id（GC17 附表 A）。
func HashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// EncryptRefreshPayload 用 `JWT_SECRET` 经 HKDF-SHA256 派生的 AES-256-GCM 密钥封装
// refresh token 明文（J13），返回 base64url(nonce ‖ ciphertext‖tag)。
//
// 用途限 J9：`status=active` 条目持有该密文，供 60s 窗口内复用「返回同一条 token」；
// rotation 时迁移至新条目、被替换条目**立即摘除**（不保留），`RevokeAll` 随键删除。
func EncryptRefreshPayload(secret, token string) (string, error) {
	if secret == "" {
		return "", ErrEmptySecret
	}
	gcm, err := refreshPayloadGCM(secret)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate refresh payload nonce failed: %w", err)
	}
	// Seal 把密文追加在 nonce 之后：返回值为 nonce ‖ ciphertext（自包含，便于单字段存储）。
	return base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(token), nil)), nil
}

// DecryptRefreshPayload 解开 J13 密文（J9「窗口内返回同一 token」的前提）。
// 明文属凭据材料：**禁止入日志**（GC46），调用方只能用于把该 token 原样回传客户端。
func DecryptRefreshPayload(secret, ciphertext string) (string, error) {
	if secret == "" {
		return "", ErrEmptySecret
	}
	raw, err := base64.RawURLEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRefreshPayload, err)
	}
	gcm, err := refreshPayloadGCM(secret)
	if err != nil {
		return "", err
	}
	n := gcm.NonceSize()
	if len(raw) <= n {
		return "", ErrInvalidRefreshPayload
	}
	plain, err := gcm.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRefreshPayload, err)
	}
	return string(plain), nil
}

// refreshPayloadGCM 派生并装配 J13 的 AEAD：HKDF-SHA256(ikm=secret, salt, info) → AES-256-GCM。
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
