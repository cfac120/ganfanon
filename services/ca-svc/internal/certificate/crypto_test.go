package certificate

import (
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// MR121：裸 if 断言统一为 testify（断言值不变）；MR103 附带的测试侧重复：
// 32 字节随机密钥构造收敛为 randKey32 单源（此前 7 处手抄 make+rand.Read+判错）。

// randKey32 生成 aesGCMKeyBytes 长度的随机密钥；读取失败即终止测试。
func randKey32(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, aesGCMKeyBytes)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return key
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := randKey32(t)

	plaintext := []byte("this is a test private key — PKCS1 DER bytes go here")

	ciphertext, err := encryptPrivateKey(key, plaintext)
	require.NoError(t, err, "encryptPrivateKey")

	assert.Greater(t, len(ciphertext), len(plaintext), "ciphertext len should be > plaintext len")

	decrypted, err := decryptPrivateKey(key, ciphertext)
	require.NoError(t, err, "decryptPrivateKey")

	assert.Equal(t, string(plaintext), string(decrypted), "round-trip mismatch")
}

func TestEncrypt_WrongKeyLength(t *testing.T) {
	plaintext := []byte("sensitive key bytes")

	_, err := encryptPrivateKey(make([]byte, 16), plaintext)
	assert.Error(t, err, "expected error for 16-byte key")

	_, err = encryptPrivateKey(make([]byte, 64), plaintext)
	assert.Error(t, err, "expected error for 64-byte key")
}

func TestDecrypt_WrongKey(t *testing.T) {
	key1 := randKey32(t)
	key2 := randKey32(t)

	plaintext := []byte("test private key bytes")

	ciphertext, err := encryptPrivateKey(key1, plaintext)
	require.NoError(t, err)

	_, err = decryptPrivateKey(key2, ciphertext)
	assert.Error(t, err, "expected error when decrypting with wrong key")
}

func TestDecrypt_TamperedCiphertext(t *testing.T) {
	key := randKey32(t)

	plaintext := []byte("test private key bytes")

	ciphertext, err := encryptPrivateKey(key, plaintext)
	require.NoError(t, err)

	tampered := make([]byte, len(ciphertext))
	copy(tampered, ciphertext)
	tampered[len(tampered)/2] ^= 0xFF

	_, err = decryptPrivateKey(key, tampered)
	assert.Error(t, err, "expected error for tampered ciphertext")
}

func TestDecrypt_TooShort(t *testing.T) {
	key := randKey32(t)

	_, err := decryptPrivateKey(key, []byte{0x01, 0x02})
	assert.Error(t, err, "expected error for short ciphertext")
}

func TestEncryptDecrypt_EmptyPlaintext(t *testing.T) {
	key := randKey32(t)

	ciphertext, err := encryptPrivateKey(key, []byte{})
	require.NoError(t, err, "encryptPrivateKey empty")

	decrypted, err := decryptPrivateKey(key, ciphertext)
	require.NoError(t, err, "decryptPrivateKey empty")

	assert.Empty(t, decrypted, "expected empty plaintext")
}

func TestDecrypt_WrongKeyLength(t *testing.T) {
	_, err := decryptPrivateKey(make([]byte, 16), []byte("some ciphertext with enough bytes to pass length check"))
	assert.Error(t, err, "expected error for 16-byte key")
}

func TestEncryptDecrypt_SamePlaintextDifferentCiphertext(t *testing.T) {
	key := randKey32(t)
	plaintext := []byte("same private key")

	c1, err := encryptPrivateKey(key, plaintext)
	require.NoError(t, err)
	c2, err := encryptPrivateKey(key, plaintext)
	require.NoError(t, err)

	assert.NotEqual(t, string(c1), string(c2), "same plaintext produced identical ciphertext — nonce reuse?")

	// 解密错误不得吞掉：旧写法 `d1, _ :=` 丢错误后拿 nil 比文本，失败时只能看到「不匹配」而看不到原因。
	d1, err := decryptPrivateKey(key, c1)
	require.NoError(t, err, "c1 应可解密")
	d2, err := decryptPrivateKey(key, c2)
	require.NoError(t, err, "c2 应可解密")
	assert.Equal(t, string(plaintext), string(d1), "d1 should match plaintext")
	assert.Equal(t, string(plaintext), string(d2), "d2 should match plaintext")
}
