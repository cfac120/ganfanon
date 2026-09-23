package jwtx_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerateRefreshToken 锁 J3：不透明随机串（32B → base64url）、非 JWT、可大量不重复。
func TestGenerateRefreshToken(t *testing.T) {
	seen := make(map[string]struct{}, 64)
	for range 64 {
		tok, err := jwtx.GenerateRefreshToken()
		require.NoError(t, err)
		assert.Len(t, tok, 43, "32B base64url 无填充 = 43 字符")
		assert.NotContains(t, tok, ".", "不是 JWT（无三段点号结构）")
		_, dup := seen[tok]
		assert.False(t, dup, "refresh token 不得重复")
		seen[tok] = struct{}{}
	}
}

// TestHashRefreshToken 锁 J4：SHA-256 hex、同串同哈希、异串异哈希。
func TestHashRefreshToken(t *testing.T) {
	tok, err := jwtx.GenerateRefreshToken()
	require.NoError(t, err)

	h := jwtx.HashRefreshToken(tok)
	assert.Len(t, h, 64, "SHA-256 hex 长度")
	assert.Equal(t, h, jwtx.HashRefreshToken(tok), "同串同哈希")
	assert.NotEqual(t, h, jwtx.HashRefreshToken(tok+"x"), "异串异哈希")
	assert.NotContains(t, h, tok, "哈希不得可由明文推出")
}

// TestEncryptDecryptRefreshPayload 锁 J13：AES-256-GCM 往返、随机 nonce、错密钥 / 篡改 /
// 空密钥一律拒绝（密文属凭据材料，禁止入日志由调用方遵守 GC46）。
func TestEncryptDecryptRefreshPayload(t *testing.T) {
	tok, err := jwtx.GenerateRefreshToken()
	require.NoError(t, err)

	ct, err := jwtx.EncryptRefreshPayload(testSecret, tok)
	require.NoError(t, err)
	assert.NotContains(t, ct, tok, "密文不得含明文")

	got, err := jwtx.DecryptRefreshPayload(testSecret, ct)
	require.NoError(t, err)
	assert.Equal(t, tok, got)

	ct2, err := jwtx.EncryptRefreshPayload(testSecret, tok)
	require.NoError(t, err)
	assert.NotEqual(t, ct, ct2, "随机 nonce：同明文两次加密不得同密文")

	// 轮换前的旧密钥不得解开当前密钥封装的密文（HKDF 以 JWT_SECRET 为 IKM）
	_, err = jwtx.DecryptRefreshPayload(testPrev, ct)
	assert.ErrorIs(t, err, jwtx.ErrInvalidRefreshPayload)

	tampered := ct[:len(ct)-4] + "AAAA"
	_, err = jwtx.DecryptRefreshPayload(testSecret, tampered)
	assert.ErrorIs(t, err, jwtx.ErrInvalidRefreshPayload)

	_, err = jwtx.DecryptRefreshPayload(testSecret, "not-base64!!")
	assert.ErrorIs(t, err, jwtx.ErrInvalidRefreshPayload)

	// 合法 base64 但长度不足：3B 短于 nonce（12B）与 15B（nonce 满、tag 缺）两条
	// 短密文路径都必须归哨兵，不得进 gcm.Open 后裸返错
	for _, short := range []string{"AAAA", "AAAAAAAAAAAAAAAAAAAA"} {
		_, err = jwtx.DecryptRefreshPayload(testSecret, short)
		assert.ErrorIs(t, err, jwtx.ErrInvalidRefreshPayload, "short=%q", short)
	}

	_, err = jwtx.EncryptRefreshPayload("", tok)
	assert.ErrorIs(t, err, jwtx.ErrEmptySecret)
	_, err = jwtx.DecryptRefreshPayload("", ct)
	assert.ErrorIs(t, err, jwtx.ErrEmptySecret)
}
