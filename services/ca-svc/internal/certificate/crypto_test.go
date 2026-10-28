package certificate

import (
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	plaintext := []byte("this is a test private key — PKCS1 DER bytes go here")

	ciphertext, err := encryptPrivateKey(key, plaintext)
	if err != nil {
		t.Fatalf("encryptPrivateKey: %v", err)
	}

	if len(ciphertext) <= len(plaintext) {
		t.Errorf("ciphertext len %d should be > plaintext len %d", len(ciphertext), len(plaintext))
	}

	decrypted, err := decryptPrivateKey(key, ciphertext)
	if err != nil {
		t.Fatalf("decryptPrivateKey: %v", err)
	}

	if string(decrypted) != string(plaintext) {
		t.Errorf("round-trip mismatch: got %q, want %q", decrypted, plaintext)
	}
}

func TestEncrypt_WrongKeyLength(t *testing.T) {
	plaintext := []byte("sensitive key bytes")

	_, err := encryptPrivateKey(make([]byte, 16), plaintext)
	if err == nil {
		t.Error("expected error for 16-byte key, got nil")
	}

	_, err = encryptPrivateKey(make([]byte, 64), plaintext)
	if err == nil {
		t.Error("expected error for 64-byte key, got nil")
	}
}

func TestDecrypt_WrongKey(t *testing.T) {
	key1 := make([]byte, 32)
	key2 := make([]byte, 32)
	if _, err := rand.Read(key1); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(key2); err != nil {
		t.Fatal(err)
	}

	plaintext := []byte("test private key bytes")

	ciphertext, err := encryptPrivateKey(key1, plaintext)
	if err != nil {
		t.Fatal(err)
	}

	_, err = decryptPrivateKey(key2, ciphertext)
	if err == nil {
		t.Error("expected error when decrypting with wrong key, got nil")
	}
}

func TestDecrypt_TamperedCiphertext(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	plaintext := []byte("test private key bytes")

	ciphertext, err := encryptPrivateKey(key, plaintext)
	if err != nil {
		t.Fatal(err)
	}

	tampered := make([]byte, len(ciphertext))
	copy(tampered, ciphertext)
	tampered[len(tampered)/2] ^= 0xFF

	_, err = decryptPrivateKey(key, tampered)
	if err == nil {
		t.Error("expected error for tampered ciphertext, got nil")
	}
}

func TestDecrypt_TooShort(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	_, err := decryptPrivateKey(key, []byte{0x01, 0x02})
	if err == nil {
		t.Error("expected error for short ciphertext, got nil")
	}
}

func TestEncryptDecrypt_EmptyPlaintext(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	ciphertext, err := encryptPrivateKey(key, []byte{})
	if err != nil {
		t.Fatalf("encryptPrivateKey empty: %v", err)
	}

	decrypted, err := decryptPrivateKey(key, ciphertext)
	if err != nil {
		t.Fatalf("decryptPrivateKey empty: %v", err)
	}

	if len(decrypted) != 0 {
		t.Errorf("expected empty plaintext, got %d bytes", len(decrypted))
	}
}

func TestDecrypt_WrongKeyLength(t *testing.T) {
	_, err := decryptPrivateKey(make([]byte, 16), []byte("some ciphertext with enough bytes to pass length check"))
	if err == nil {
		t.Error("expected error for 16-byte key, got nil")
	}
}

func TestEncryptDecrypt_SamePlaintextDifferentCiphertext(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("same private key")

	c1, err := encryptPrivateKey(key, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := encryptPrivateKey(key, plaintext)
	if err != nil {
		t.Fatal(err)
	}

	if string(c1) == string(c2) {
		t.Error("same plaintext produced identical ciphertext — nonce reuse?")
	}

	// 解密错误不得吞掉：旧写法 `d1, _ :=` 丢错误后拿 nil 比文本，失败时只能看到「不匹配」而看不到原因。
	d1, err := decryptPrivateKey(key, c1)
	require.NoError(t, err, "c1 应可解密")
	d2, err := decryptPrivateKey(key, c2)
	require.NoError(t, err, "c2 应可解密")
	if string(d1) != string(plaintext) || string(d2) != string(plaintext) {
		t.Error("decrypted values should both match plaintext")
	}
}
