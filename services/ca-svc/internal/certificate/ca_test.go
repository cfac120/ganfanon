package certificate_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
)

// =============================================================================
// mockStore — Store 接口的内存实现，用于测试 InitCA / parseRootCA 逻辑
// =============================================================================

// mockStore 是 cert.Store 接口的测试替身。
// 不是 mock 框架生成的——手写一个轻量实现，精确控制每个方法的返回值。
// 这是 Go 社区的主流做法：接口小（5 个方法），手写 mock 比引入 mockgen/gomock 更直观。
//
// 锁纪律：全部字段的读与写均在 mu 保护下（含错误注入字段）；测试断言一律走导出的
// 读取方法（persistedRootCA / record / statusUpdates），不直读字段——本类型可能被
// 真并发用例复用（见 TestIntegration_InitCA_ConcurrentFirstBootSingleRow），无锁读写即成数据竞争。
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
	revokeErr        error                          // Revoke 可注入的错误
	updatedStatuses  map[string]string              // certID → 新 status，验证 Revoke 调用参数
}

func (m *mockStore) Insert(_ context.Context, r *certpkg.CertRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.certInsertErr != nil {
		return m.certInsertErr
	}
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

func (m *mockStore) Revoke(_ context.Context, certID, reason string, revokedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.revokeErr != nil {
		return m.revokeErr
	}
	if m.updatedStatuses == nil {
		m.updatedStatuses = make(map[string]string)
	}
	m.updatedStatuses[certID] = "revoked"
	if m.certRecords != nil {
		if r, ok := m.certRecords[certID]; ok {
			// 对齐真实 store 语义（status='revoked'、revoked_at / updated_at 取入参时刻、
			// reason = NULLIF(?, '')）：GetCertificate（CA10）回读两列，mock 需同步写入
			r.Status = "revoked"
			r.RevokedAt = &revokedAt
			r.UpdatedAt = revokedAt
			if reason != "" {
				r.Reason = &reason
			}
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

// 以下三个方法仅供测试断言读取，全部加锁（不向外暴露字段）。

func (m *mockStore) persistedRootCA() *certpkg.RootCARecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rootCA
}

func (m *mockStore) record(certID string) (*certpkg.CertRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.certRecords[certID]
	return r, ok
}

func (m *mockStore) statusUpdates() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 返回快照副本：断言侧不得与并发写入共享同一 map
	out := make(map[string]string, len(m.updatedStatuses))
	for k, v := range m.updatedStatuses {
		out[k] = v
	}
	return out
}

// setFindByErr 注入 FindByCertID 错误（加锁写，供已启动服务后的用例使用）。
func (m *mockStore) setFindByErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.findByCertIDErr = err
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

// generateRootCARecord 产出一份「已加密落库」的根 CA 记录，用于模拟 MySQL 中已有根证书。
// 走真实 InitCA 路径而非手工加解密：加密原语 encryptPrivateKey 是本包未导出实现，
// 测试不需要（也不应）重复实现它——InitCA 空表自举恰会写入一条加密记录，直接取用即可。
func generateRootCARecord(t *testing.T, masterKey []byte) *certpkg.RootCARecord {
	t.Helper()

	boot := &mockStore{inserted: true} // INSERT IGNORE 成功 → 自举结果落进 mock
	if _, _, err := certpkg.InitCA(context.Background(), boot, masterKey); err != nil {
		t.Fatalf("generateRootCARecord: InitCA boot: %v", err)
	}
	r := boot.persistedRootCA()
	require.NotNil(t, r, "InitCA 应将加密后的根 CA 记录写入 store")
	return r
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
	if store.persistedRootCA() == nil {
		t.Fatal("root CA not persisted")
	}
	// 验证：持久化的是加密数据（不是明文 PKCS1）
	// 密文前有 base64 编码，长度应远超未编码的 PKCS1 DER
	stored := store.persistedRootCA()
	if len(stored.PrivateKeyEnc) < 100 {
		t.Errorf("PrivateKeyEnc too short (%d bytes), expected base64-encoded encrypted data", len(stored.PrivateKeyEnc))
	}
	// 验证：存储的 CertPEM 是有效 PEM
	block, _ := pem.Decode([]byte(stored.CertPEM))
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

// TestInitCA_InsertRaceLoserReadsBackWinner 验证败者分支（INSERT IGNORE affected=0）
// 不得报错、不得退出，必须回读胜出者的记录。
// 真并发形态（两 goroutine 同时自举、ca_root 恰 1 行）由集成层覆盖：
// TestIntegration_InitCA_ConcurrentFirstBootSingleRow（需真实 UNIQUE 索引与 INSERT IGNORE）。
func TestInitCA_InsertRaceLoserReadsBackWinner(t *testing.T) {
	ctx := context.Background()
	masterKey := validMasterKey(t)

	winner := generateRootCARecord(t, masterKey)

	// 使用支持调用序列的 mock：首查空 → 插入败者 → 回读命中胜出者
	seq := &sequenceStore{
		getRootCAResponses: []*certpkg.RootCARecord{nil, winner},
		inserted:           false,
	}

	cert, private, err := certpkg.InitCA(ctx, seq, masterKey)
	require.NoError(t, err)

	// 验证：拿到的证书与私钥都是胜出者的（不是自己刚生成的那张）
	expected, err := x509.ParseCertificate(certDERFromPEMOrFatal(t, []byte(winner.CertPEM)))
	require.NoError(t, err, "胜出者记录的 CertPEM 必须是可解析证书")
	if cert.SerialNumber.Cmp(expected.SerialNumber) != 0 {
		t.Errorf("serial mismatch: loaded %v, expected winner %v",
			cert.SerialNumber, expected.SerialNumber)
	}
	require.NotNil(t, private, "败者分支必须回读到可用私钥，不得返回 nil")
	if !private.Equal(winnerKey(t, winner, masterKey)) {
		t.Error("回读的私钥应与胜出者记录解密所得一致")
	}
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
func (s *sequenceStore) Revoke(_ context.Context, _, _ string, _ time.Time) error { return nil }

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

// certDERFromPEMOrFatal 从 PEM 字节提取 DER 内容；不是合法 CERTIFICATE 块即终止测试——
// 旧写法把失败降级成「原串直传」，使调用点拿到的解析错误被 `_` 吞掉、后续断言对着零值证书跑。
func certDERFromPEMOrFatal(t *testing.T, pemBytes []byte) []byte {
	t.Helper()
	block, _ := pem.Decode(pemBytes)
	require.NotNil(t, block, "期望 PEM 可解码")
	require.Equal(t, "CERTIFICATE", block.Type, "期望 CERTIFICATE 类型块")
	require.NotEmpty(t, block.Bytes, "期望非空 DER")
	return block.Bytes
}

// winnerKey 取胜出者记录解密后的私钥，供败者回读分支断言「拿到的是胜出者的私钥而不是自己生成的」。
// 加解密原语为本包未导出实现，测试不重复实现它：对已含该记录的 store 再调一次 InitCA，
// 走的就是重启加载的同一条解密路径。
func winnerKey(t *testing.T, r *certpkg.RootCARecord, masterKey []byte) *rsa.PrivateKey {
	t.Helper()

	boot := &mockStore{rootCA: r}
	_, private, err := certpkg.InitCA(context.Background(), boot, masterKey)
	require.NoError(t, err, "InitCA 应能从既有记录解密加载")
	require.NotNil(t, private)
	return private
}
