package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSHA256Hex(t *testing.T) {
	// 已知向量：SHA-256("") 的 64 位小写 hex（FIPS 180-4 示例向量）
	empty := sha256Hex(nil)
	assert.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", empty)
	assert.Len(t, empty, 64)
	assert.Regexp(t, `^[0-9a-f]{64}$`, empty)

	// 与标准库直算一致
	sum := sha256.Sum256([]byte("contract-content"))
	assert.Equal(t, hex.EncodeToString(sum[:]), sha256Hex([]byte("contract-content")))
}

func TestIPDigestHMAC(t *testing.T) {
	masterKey := make([]byte, 32)
	for i := range masterKey {
		masterKey[i] = byte(i + 1)
	}

	t.Run("同 IP 同摘要", func(t *testing.T) {
		d1, err := ipDigestHMAC(masterKey, "192.0.2.1")
		require.NoError(t, err)
		d2, err := ipDigestHMAC(masterKey, "192.0.2.1")
		require.NoError(t, err)
		assert.Equal(t, d1, d2)
		assert.Len(t, d1, 64)
		assert.Regexp(t, `^[0-9a-f]{64}$`, d1)
	})

	t.Run("IPv6 压缩与展开同摘要（规范化字节，CT4）", func(t *testing.T) {
		d1, err := ipDigestHMAC(masterKey, "2001:db8::1")
		require.NoError(t, err)
		d2, err := ipDigestHMAC(masterKey, "2001:0db8:0:0:0:0:0:1")
		require.NoError(t, err)
		assert.Equal(t, d1, d2)
	})

	// v4-mapped 与纯 v4 必须同摘要：netip 对 "::ffff:192.0.2.1" 报 Is4()=false，
	// 不加 Unmap 则两形态各走 4 / 16 字节分支、摘要不等，CT4 的等值比对失效。
	t.Run("IPv4-mapped 与纯 IPv4 同摘要", func(t *testing.T) {
		plain, err := ipDigestHMAC(masterKey, "192.0.2.1")
		require.NoError(t, err)
		mapped, err := ipDigestHMAC(masterKey, "::ffff:192.0.2.1")
		require.NoError(t, err)
		assert.Equal(t, plain, mapped, "同一 IPv4 地址不得因书写形态不同得出两个摘要")
	})

	t.Run("不同 IP 不同摘要", func(t *testing.T) {
		d1, err := ipDigestHMAC(masterKey, "192.0.2.1")
		require.NoError(t, err)
		d2, err := ipDigestHMAC(masterKey, "192.0.2.2")
		require.NoError(t, err)
		assert.NotEqual(t, d1, d2)
	})

	t.Run("换 masterKey 摘要变化", func(t *testing.T) {
		other := make([]byte, 32)
		other[0] = 0xFF
		d1, err := ipDigestHMAC(masterKey, "192.0.2.1")
		require.NoError(t, err)
		d2, err := ipDigestHMAC(other, "192.0.2.1")
		require.NoError(t, err)
		assert.NotEqual(t, d1, d2)
	})

	t.Run("非法 IP → 防御分支报错（protovalidate ip:true 后不可达）", func(t *testing.T) {
		_, err := ipDigestHMAC(masterKey, "not-an-ip")
		require.Error(t, err)
	})
}
