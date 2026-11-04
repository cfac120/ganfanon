package certificate

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
)

// aesGCMKeyBytes 是 AES-256-GCM 要求的密钥字节数（与 cmd/config.go 的
// caMasterKeyBytes 同值不同层：那侧校 env 解码，本侧校加解密入参，MR103）。
const aesGCMKeyBytes = 32

// encryptPrivateKey 用 AES-256-GCM 加密 plaintext（仅本包消费：ca_root 私钥落库前加密）。
// 返回 nonce(12 字节) + ciphertext(含 16 字节 auth tag)，调用方负责持久化前做编码。
func encryptPrivateKey(key, plaintext []byte) ([]byte, error) {
	if len(key) != aesGCMKeyBytes {
		return nil, fmt.Errorf("crypto: key must be %d bytes, got %d", aesGCMKeyBytes, len(key))
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: new cipher: %w", err)
	}

	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: new gcm: %w", err)
	}

	nonce := make([]byte, aesgcm.NonceSize()) // 12 bytes
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("crypto: generate nonce: %w", err)
	}

	// Seal 追加 ciphertext 到 nonce 后面: nonce + ciphertext + auth_tag
	ciphertext := aesgcm.Seal(nonce, nonce, plaintext, nil)
	return ciphertext, nil
}

// decryptPrivateKey 解密 nonce + ciphertext 格式的密文，返回原始私钥明文（仅本包消费）。
func decryptPrivateKey(key, ciphertext []byte) ([]byte, error) {
	if len(key) != aesGCMKeyBytes {
		return nil, fmt.Errorf("crypto: key must be %d bytes, got %d", aesGCMKeyBytes, len(key))
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: new cipher: %w", err)
	}

	aesgcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: new gcm: %w", err)
	}

	nonceSize := aesgcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, fmt.Errorf("crypto: ciphertext too short (%d bytes, need at least %d)", len(ciphertext), nonceSize)
	}

	nonce, ciphertext := ciphertext[:nonceSize], ciphertext[nonceSize:]

	plaintext, err := aesgcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("crypto: decrypt: %w", err)
	}
	return plaintext, nil
}
