package certificate

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"
)

// caRootValidityYears 是根 CA 自签有效期年数（CA1/CA2 登记：10 年，MR103 常量化）。
const caRootValidityYears = 10

// InitCA 幂等 + 并发安全地得到根 CA：已有记录则解密加载，空表时自签并以 INSERT IGNORE 写入。
// masterKey 必须 32 字节（AES-256-GCM）。
func InitCA(ctx context.Context, store Store, masterKey []byte) (*x509.Certificate, *rsa.PrivateKey, error) {
	if len(masterKey) != aesGCMKeyBytes {
		return nil, nil, fmt.Errorf("ca: master key must be %d bytes, got %d", aesGCMKeyBytes, len(masterKey))
	}

	cert, private, err := parseRootCA(ctx, store, masterKey)
	if err != nil || cert != nil {
		return cert, private, err
	}

	// 根 CA 自举位数与用户证书下限同源（minRSAKeyBits，MR103）。
	private, err = rsa.GenerateKey(rand.Reader, minRSAKeyBits)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: generate private key: %w", err)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, fmt.Errorf("ca: generate serial: %w", err)
	}

	now := time.Now()
	plate := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: "CeramicTrade CA",
		},
		NotBefore:             now,
		NotAfter:              now.AddDate(caRootValidityYears, 0, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, plate, plate, &private.PublicKey, private)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: create certificate: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})

	pkcs1DER := x509.MarshalPKCS1PrivateKey(private)
	encrypted, err := encryptPrivateKey(masterKey, pkcs1DER)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: encrypt private key: %w", err)
	}
	encryptedB64 := base64.StdEncoding.EncodeToString(encrypted)

	r := &RootCARecord{
		ID:            1,
		CertPEM:       string(certPEM),
		PrivateKeyEnc: encryptedB64,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	inserted, err := store.InsertRootCAIgnore(ctx, r)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: insert root CA: %w", err)
	}
	if !inserted {
		// 并发竞态判负：另一副本已先写入，读回胜出者的根证书。
		// INSERT IGNORE 也会静默吞掉非重复键错误（如数据截断）并返回 affected=0，
		// 此时回读可能命中空记录，必须显式拒绝 nil 证书，避免 nil 根证书流入签发路径。
		// 显式赋值而非 `:=`：避免遮蔽外层 cert/private/err（改后返回的即回读结果）。
		cert, private, err = parseRootCA(ctx, store, masterKey)
		if err == nil && (cert == nil || private == nil) {
			return nil, nil, fmt.Errorf("ca: root CA record missing after insert race")
		}
		return cert, private, err
	}

	// 插入成功：直接解析内存中的证书返回，省一次 DB 查询
	parsed, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: parse generated certificate: %w", err)
	}
	return parsed, private, nil
}

func parseRootCA(ctx context.Context, store Store, masterKey []byte) (*x509.Certificate, *rsa.PrivateKey, error) {
	r, err := store.GetRootCA(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: get root CA: %w", err)
	}
	if r == nil {
		return nil, nil, nil
	}

	encrypted, err := base64.StdEncoding.DecodeString(r.PrivateKeyEnc)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: decode private key: %w", err)
	}

	pkcs1DER, err := decryptPrivateKey(masterKey, encrypted)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: decrypt private key: %w", err)
	}

	private, err := x509.ParsePKCS1PrivateKey(pkcs1DER)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: parse private key: %w", err)
	}

	derBytes, err := certDERFromPEM([]byte(r.CertPEM))
	if err != nil {
		return nil, nil, fmt.Errorf("ca: extract DER from PEM: %w", err)
	}
	cert, err := x509.ParseCertificate(derBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("ca: parse certificate: %w", err)
	}

	return cert, private, nil
}

func certDERFromPEM(pemBytes []byte) ([]byte, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("ca: not a valid PEM block")
	}
	if block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("ca: expected CERTIFICATE PEM block, got %q", block.Type)
	}
	return block.Bytes, nil
}
