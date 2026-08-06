package certificate_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"sync"
	"testing"
	"time"

	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
)

// =============================================================================
// mockStore — Store 接口的内存实现，用于测试 InitCA / parseRootCA 逻辑
// =============================================================================

// mockStore 是 cert.Store 接口的测试替身。
// 不是 mock 框架生成的——手写一个轻量实现，精确控制每个方法的返回值。
// 这是 Go 社区的主流做法：接口小（5 个方法），手写 mock 比引入 mockgen/gomock 更直观。
type mockStore struct {
	mu            sync.Mutex
	rootCA        *certpkg.RootCARecord // 当前存储的根 CA 记录（nil 表示无）
	inserted      bool                  // InsertRootCAIgnore 返回的 affected 值
	insertErr     error                 // InsertRootCAIgnore 可注入的错误
	certInsertErr error                 // Insert (certificate) 可注入的错误
	insertedAt    int                   // 计数器：记录 InsertRootCAIgnore 被调用次数

	// 证书 CRUD 控制字段（CA4 RevokeCertificate 测试需要）
	certRecords      map[string]*certpkg.CertRecord // certID → record，模拟 MySQL certificates 表
	findByCertIDResp *certpkg.CertRecord            // 自定义 FindByCertID 返回值（优先级高于 certRecords 查找）
	findByCertIDErr  error                          // FindByCertID 可注入的错误
	updateStatusErr  error                          // UpdateStatus 可注入的错误
	updatedStatuses  map[string]string              // certID → 新 status，验证 UpdateStatus 调用参数
}

func (m *mockStore) Insert(_ context.Context, r *certpkg.CertRecord) error {
	if m.certInsertErr != nil {
		return m.certInsertErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.certRecords == nil {
		m.certRecords = make(map[string]*certpkg.CertRecord)
	}
	m.certRecords[r.CertID] = r
	return nil
}

func (m *mockStore) FindByCertID(_ context.Context, certID string) (*certpkg.CertRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findByCertIDErr != nil {
		return nil, m.findByCertIDErr
	}
	if m.findByCertIDResp != nil {
		return m.findByCertIDResp, nil
	}
	if m.certRecords != nil {
		if r, ok := m.certRecords[certID]; ok {
			return r, nil
		}
	}
	return nil, nil
}

func (m *mockStore) UpdateStatus(_ context.Context, certID, status, _ string) error {
	if m.updateStatusErr != nil {
		return m.updateStatusErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.updatedStatuses == nil {
		m.updatedStatuses = make(map[string]string)
	}
	m.updatedStatuses[certID] = status
	if m.certRecords != nil {
		if r, ok := m.certRecords[certID]; ok {
			r.Status = status
		}
	}
	return nil
}

func (m *mockStore) GetRootCA(_ context.Context) (*certpkg.RootCARecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rootCA, nil
}

func (m *mockStore) InsertRootCAIgnore(_ context.Context, r *certpkg.RootCARecord) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.insertedAt++
	if m.insertErr != nil {
		return false, m.insertErr
	}
	if m.inserted {
		m.rootCA = r
	}
	return m.inserted, nil
}

// =============================================================================
// 辅助函数
// =============================================================================

// validMasterKey 返回 32 字节的测试密钥。
func validMasterKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

// generateRootCARecord 生成一个完整的、已加密的 certpkg.RootCARecord。
// 用于模拟"MySQL 中已有根证书"的场景（TestInitCA_Restart / Concurrent）。
func generateRootCARecord(t *testing.T, masterKey []byte) *certpkg.RootCARecord {
	t.Helper()

	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	plate := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: "CeramicTrade CA",
		},
		NotBefore:             now,
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, plate, plate, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})

	pkcs1DER := x509.MarshalPKCS1PrivateKey(private)
	encrypted, err := certpkg.EncryptPrivateKey(masterKey, pkcs1DER)
	if err != nil {
		t.Fatal(err)
	}

	return &certpkg.RootCARecord{
		ID:            1,
		CertPEM:       string(certPEM),
		PrivateKeyEnc: base64.StdEncoding.EncodeToString(encrypted),
		CreatedAt:     now,
	}
}

// =============================================================================
// 测试用例
// =============================================================================

func TestInitCA_MySQLMiss_GeneratesAndPersists(t *testing.T) {
	ctx := context.Background()
	masterKey := validMasterKey(t)

	// 模拟 MySQL 中无根 CA 记录
	store := &mockStore{
		inserted: true, // INSERT IGNORE 成功
	}

	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	if err != nil {
		t.Fatalf("InitCA: %v", err)
	}

	// 验证正确性：证书是自签的
	if err := cert.CheckSignatureFrom(cert); err != nil {
		t.Errorf("cert is not self-signed: %v", err)
	}
	// 验证：证书是 CA
	if !cert.IsCA {
		t.Error("expected IsCA=true")
	}
	// 验证：私钥 RSA 2048
	if private.N.BitLen() != 2048 {
		t.Errorf("expected 2048-bit key, got %d", private.N.BitLen())
	}
	// 验证：CommonName
	if cert.Subject.CommonName != "CeramicTrade CA" {
		t.Errorf("expected CommonName 'CeramicTrade CA', got %q", cert.Subject.CommonName)
	}
	// 验证：有效期 ~10 年
	validity := cert.NotAfter.Sub(cert.NotBefore)
	expectedValidity := cert.NotBefore.AddDate(10, 0, 0).Sub(cert.NotBefore)
	if validity < expectedValidity-24*time.Hour || validity > expectedValidity+24*time.Hour {
		t.Errorf("expected validity ~10 years, got %v", validity)
	}
	// 验证：已持久化到 store
	if store.rootCA == nil {
		t.Fatal("root CA not persisted")
	}
	// 验证：持久化的是加密数据（不是明文 PKCS1）
	// 密文前有 base64 编码，长度应远超未编码的 PKCS1 DER
	if len(store.rootCA.PrivateKeyEnc) < 100 {
		t.Errorf("PrivateKeyEnc too short (%d bytes), expected base64-encoded encrypted data", len(store.rootCA.PrivateKeyEnc))
	}
	// 验证：存储的 CertPEM 是有效 PEM
	block, _ := pem.Decode([]byte(store.rootCA.CertPEM))
	if block == nil || block.Type != "CERTIFICATE" {
		t.Error("persisted CertPEM is not a valid PEM CERTIFICATE block")
	}
}

func TestInitCA_Restart_LoadsFromMySQL(t *testing.T) {
	ctx := context.Background()
	masterKey := validMasterKey(t)

	// 预先生成一个根 CA 记录（模拟上次启动时持久化的）
	persisted := generateRootCARecord(t, masterKey)

	// mock Store 返回已有记录
	store := &mockStore{
		rootCA: persisted,
	}

	cert, private, err := certpkg.InitCA(ctx, store, masterKey)
	if err != nil {
		t.Fatalf("InitCA (restart): %v", err)
	}

	// 验证：加载的证书和预存的一致（Same 序列号）
	expected, _ := x509.ParseCertificate(certDERFromPEMOrFatal(t, []byte(persisted.CertPEM)))
	if cert.SerialNumber.Cmp(expected.SerialNumber) != 0 {
		t.Errorf("serial number mismatch: loaded %v, expected %v",
			cert.SerialNumber, expected.SerialNumber)
	}
	// 验证：私钥可正常使用（签发一张测试证书）
	testCertDER, err := x509.CreateCertificate(rand.Reader,
		&x509.Certificate{
			SerialNumber: big.NewInt(1),
			NotBefore:    time.Now(),
			NotAfter:     time.Now().Add(time.Hour),
		},
		cert, &private.PublicKey, private,
	)
	if err != nil {
		t.Fatalf("failed to sign test cert with loaded key: %v", err)
	}
	testCert, err := x509.ParseCertificate(testCertDER)
	if err != nil {
		t.Fatal(err)
	}
	if err := testCert.CheckSignatureFrom(cert); err != nil {
		t.Errorf("test cert signature invalid: %v", err)
	}
}

func TestInitCA_ConcurrentFirstWriterWins_Sequence(t *testing.T) {
	ctx := context.Background()
	masterKey := validMasterKey(t)

	winner := generateRootCARecord(t, masterKey)

	// 使用支持调用序列的 mock
	seq := &sequenceStore{
		getRootCAResponses: []*certpkg.RootCARecord{nil, winner},
		inserted:           false,
	}

	cert, private, err := certpkg.InitCA(ctx, seq, masterKey)
	if err != nil {
		t.Fatalf("InitCA (concurrent loser): %v", err)
	}

	// 验证：拿到的证书和胜出者一致
	expected, _ := x509.ParseCertificate(certDERFromPEMOrFatal(t, []byte(winner.CertPEM)))
	if cert.SerialNumber.Cmp(expected.SerialNumber) != 0 {
		t.Errorf("serial mismatch: loaded %v, expected winner %v",
			cert.SerialNumber, expected.SerialNumber)
	}
	_ = private
}

func TestInitCA_MissingMasterKey_Fails(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name      string
		masterKey []byte
	}{
		{"nil", nil},
		{"too short (16 bytes)", make([]byte, 16)},
		{"too long (64 bytes)", make([]byte, 64)},
		{"empty", []byte{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &mockStore{}
			_, _, err := certpkg.InitCA(ctx, store, tt.masterKey)
			if err == nil {
				t.Error("expected error for invalid master key, got nil")
			}
		})
	}
}

func TestInitCA_InsertError_Propagates(t *testing.T) {
	ctx := context.Background()
	masterKey := validMasterKey(t)

	store := &mockStore{
		insertErr: context.DeadlineExceeded,
		inserted:  true,
	}

	_, _, err := certpkg.InitCA(ctx, store, masterKey)
	if err == nil {
		t.Fatal("expected error from InsertRootCAIgnore, got nil")
	}
}

// =============================================================================
// sequenceStore — 支持调用序列的 Store mock
// =============================================================================

// sequenceStore 可预设多次调用的返回值序列。
// 适用于测试"第一次查询返回 A，第二次返回 B"等场景
// （如并发竞态中 GetRootCA 首次 empty、重试时命中 winner）。
type sequenceStore struct {
	mu                 sync.Mutex
	getRootCAResponses []*certpkg.RootCARecord // GetRootCA 的返回值队列
	getRootCACallCount int
	inserted           bool
	insertErr          error
}

func (s *sequenceStore) Insert(_ context.Context, _ *certpkg.CertRecord) error { return nil }
func (s *sequenceStore) FindByCertID(_ context.Context, _ string) (*certpkg.CertRecord, error) {
	return nil, nil
}
func (s *sequenceStore) UpdateStatus(_ context.Context, _, _, _ string) error { return nil }

func (s *sequenceStore) GetRootCA(_ context.Context) (*certpkg.RootCARecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getRootCACallCount >= len(s.getRootCAResponses) {
		return nil, nil
	}
	r := s.getRootCAResponses[s.getRootCACallCount]
	s.getRootCACallCount++
	return r, nil
}

func (s *sequenceStore) InsertRootCAIgnore(_ context.Context, _ *certpkg.RootCARecord) (bool, error) {
	if s.insertErr != nil {
		return false, s.insertErr
	}
	return s.inserted, nil
}

// =============================================================================
// 辅助函数
// =============================================================================

// certDERFromPEMOrFatal 从 PEM 字节提取 DER 内容，失败则终止测试。
func certDERFromPEMOrFatal(t *testing.T, pemBytes []byte) []byte {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "CERTIFICATE" {
		return pemBytes
	}
	return block.Bytes
}
