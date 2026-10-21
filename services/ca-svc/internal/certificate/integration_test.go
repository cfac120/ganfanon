//go:build integration
// +build integration

// 集成测试：验证 ca-svc 与真实 MySQL + Redis 的交互行为。
//
// 运行方式：
//
//	go test -tags=igo integration -count=1 -v ./internal/certificate/
//
// testcontainers-go 自动启动 MySQL 8.4 + Redis 8.4 容器，
// 无需手动 make dev-up。首次运行需拉取镜像（~30s），后续秒级启动。
//
// 单元测试已覆盖的场景（mock Store + miniredis）此处不再重复断言：
//   - handler 各分支逻辑（valid/invalid/revoked/expired/corrupt）
//   - 审计日志格式与内容
//   - 指标计数器递增
//   - crypto 加解密、PEM 解析
//
// 集成测试聚焦 mock 无法覆盖的边界：
//   - MySQL schema ↔ Go struct 对齐（NULL 字段扫描、列名映射）
//   - 真实 INSERT / SELECT / UPDATE 路径（pkg/db 扫描链）
//   - InitCA 持久化 → 解密恢复闭环
//   - Redis CRL Set 读写闭环
package certificate_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	certpkg "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// =============================================================================
// 集成测试基础设施 — testcontainers 自动管理 MySQL + Redis 容器
// logger 由 service_test.go 中的 TestMain 统一初始化。
// =============================================================================

// 容器连接信息：首次调用 initContainers 时从 testcontainers 获取并缓存。
var (
	containerOnce  sync.Once
	containerErr   error
	mysqlHost      string
	mysqlPort      int
	redisHost      string
	redisPort      int
	mysqlContainer testcontainers.Container
	redisContainer testcontainers.Container
)

// initContainers 启动 MySQL 8.4 和 Redis 8.4 容器，整个测试包共享一套。
// sync.Once 保证并行测试也只启动一次；testcontainers 的 ryuk 容器
// 在 go test 进程退出后自动清理，无需显式 Stop。
func initContainers() {
	containerOnce.Do(func() {
		ctx := context.Background()

		// --- MySQL 8.4 ---
		mysqlReq := testcontainers.ContainerRequest{
			Image:        "mysql:8.4",
			ExposedPorts: []string{"3306/tcp"},
			Env: map[string]string{
				"MYSQL_ROOT_PASSWORD": "test",
				"MYSQL_USER":          "test",
				"MYSQL_PASSWORD":      "test",
				"MYSQL_DATABASE":      "test",
			},
			WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").
				WithStartupTimeout(60 * time.Second),
		}
		mysqlContainer, containerErr = testcontainers.GenericContainer(ctx,
			testcontainers.GenericContainerRequest{
				ContainerRequest: mysqlReq,
				Started:          true,
			})
		if containerErr != nil {
			return
		}
		mysqlHost, containerErr = mysqlContainer.Host(ctx)
		if containerErr != nil {
			return
		}
		p, err := mysqlContainer.MappedPort(ctx, "3306/tcp")
		if err != nil {
			containerErr = err
			return
		}
		mysqlPort, containerErr = strconv.Atoi(p.Port())
		if containerErr != nil {
			return
		}

		// --- Redis 8.4 ---
		redisReq := testcontainers.ContainerRequest{
			Image:        "redis:8.4-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor: wait.ForLog("Ready to accept connections").
				WithStartupTimeout(30 * time.Second),
		}
		redisContainer, containerErr = testcontainers.GenericContainer(ctx,
			testcontainers.GenericContainerRequest{
				ContainerRequest: redisReq,
				Started:          true,
			})
		if containerErr != nil {
			return
		}
		redisHost, containerErr = redisContainer.Host(ctx)
		if containerErr != nil {
			return
		}
		p2, err := redisContainer.MappedPort(ctx, "6379/tcp")
		if err != nil {
			containerErr = err
			return
		}
		redisPort, containerErr = strconv.Atoi(p2.Port())
		if containerErr != nil {
			return
		}
	})
}

// skipIfShort 是集成测试的统一 skip 入口：make test 默认带 -short，
// 只有显式 go test -tags=integration（不带 -short）才会执行。
func skipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in short mode; run with -tags=integration")
	}
}

// integrationDB 从共享 MySQL 容器创建带纳秒时间戳的隔离测试数据库，
// 执行迁移 SQL 后返回 *sql.DB。测试结束自动 DROP DATABASE。
func integrationDB(t *testing.T) *sql.DB {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr, "start MySQL container")

	// root 用于建库/删库（MYSQL_USER 仅有单库权限）
	rootDSN := fmt.Sprintf("root:test@tcp(%s:%d)/?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		mysqlHost, mysqlPort)
	rootDB, err := sql.Open("mysql", rootDSN)
	require.NoError(t, err, "connect to MySQL container (root)")
	t.Cleanup(func() { rootDB.Close() })

	dbName := fmt.Sprintf("ca_db_test_%d", time.Now().UnixNano())
	_, err = rootDB.ExecContext(context.Background(),
		fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci", dbName))
	require.NoError(t, err, "create test database")
	t.Cleanup(func() {
		rootDB.ExecContext(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName))
	})

	dsn := db.MySQLDSN("root", "test", mysqlHost, mysqlPort, dbName)

	// 迁移专用连接：000003_alter_certificates_as_of 单文件含多条 DDL，
	// 需 multiStatements；应用连接不开该参数，避免多语句干扰业务查询（同 user-svc 集成样板）。
	migrateDB, err := sql.Open("mysql", dsn+"&multiStatements=true")
	require.NoError(t, err, "connect for migrations")
	runMigrations(t, migrateDB)
	require.NoError(t, migrateDB.Close())

	testDB, err := db.NewMySQL(context.Background(), dsn)
	require.NoError(t, err, "connect to test database")
	t.Cleanup(func() { testDB.Close() })

	return testDB
}

// integrationRedis 从共享 Redis 容器创建连接，测试前 FLUSHDB 清空当前 db。
func integrationRedis(t *testing.T) *redis.Client {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr, "start Redis container")

	rdb := redis.NewClient(&redis.Options{
		Addr: fmt.Sprintf("%s:%d", redisHost, redisPort),
	})
	require.NoError(t, rdb.Ping(context.Background()).Err(), "connect to Redis container")
	t.Cleanup(func() { rdb.Close() })

	require.NoError(t, rdb.FlushDB(context.Background()).Err(), "flush Redis test db")
	return rdb
}

// integrationService 创建完整 Service 实例：真实 Store + 真实 Cache + InitCA。
// 返回 Service、*sql.DB（供直接验证 DB 状态）、*redis.Client、根证书。
func integrationService(t *testing.T) (*certpkg.Service, *sql.DB, *redis.Client, *x509.Certificate) {
	t.Helper()

	database := integrationDB(t)
	rdb := integrationRedis(t)
	store := certpkg.NewMySQLStore(database)
	cache := certpkg.NewRedisCache(rdb)

	masterKey := make([]byte, 32)
	_, err := rand.Read(masterKey)
	require.NoError(t, err, "generate master key")

	rootCert, rootKey, err := certpkg.InitCA(context.Background(), store, masterKey)
	require.NoError(t, err, "InitCA")

	return certpkg.NewService(store, cache, rootCert, rootKey), database, rdb, rootCert
}

// runMigrations 读取迁移 SQL 文件（相对于 internal/certificate/）并执行。
// 不依赖 golang-migrate CLI，直接执行 SQL 保证与生产 DDL 严格一致。
func runMigrations(t *testing.T, database *sql.DB) {
	t.Helper()

	migrations := []string{
		"../../migrations/000001_create_certificates.up.sql",
		"../../migrations/000002_create_ca_root.up.sql",
		"../../migrations/000003_alter_certificates_as_of.up.sql",
	}
	for _, path := range migrations {
		sqlBytes, err := os.ReadFile(path)
		require.NoErrorf(t, err, "read migration %s", path)
		_, err = database.ExecContext(context.Background(), string(sqlBytes))
		require.NoErrorf(t, err, "execute migration %s", path)
	}
}

// =============================================================================
// MySQL Schema ↔ Go Struct 对齐
// =============================================================================

func TestIntegration_SchemaStructAlignment(t *testing.T) {
	skipIfShort(t)
	t.Run("certificates", func(t *testing.T) {
		database := integrationDB(t)
		missing, extra, err := dbtest.VerifyColumns[certpkg.CertRecord](database, "certificates")
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, extra)
	})
	t.Run("ca_root", func(t *testing.T) {
		database := integrationDB(t)
		missing, extra, err := dbtest.VerifyColumns[certpkg.RootCARecord](database, "ca_root")
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, extra)
	})
}

// =============================================================================
// MySQL CRUD
// =============================================================================

func TestIntegration_CertificateInsertAndFind(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	store := certpkg.NewMySQLStore(database)
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	record := &certpkg.CertRecord{
		CertID:         "CERT-integration-001",
		UserID:         "user-int-001",
		Email:          "int@example.com",
		PublicKeyPEM:   "-----BEGIN PUBLIC KEY-----\nint-test\n-----END PUBLIC KEY-----",
		CertificatePEM: "-----BEGIN CERTIFICATE-----\nint-test\n-----END CERTIFICATE-----",
		SerialNumber:   "123456789",
		Status:         "active",
		Reason:         nil,
		IssuedAt:       now,
		RevokedAt:      nil,
		NotBefore:      now,
		NotAfter:       now.AddDate(1, 0, 0),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	err := store.Insert(ctx, record)
	require.NoError(t, err)

	found, err := store.FindByCertID(ctx, "CERT-integration-001")
	require.NoError(t, err)
	require.NotNil(t, found)

	assert.Equal(t, "active", found.Status)
	assert.Nil(t, found.Reason, "NULL reason must be nil pointer")
	assert.Nil(t, found.RevokedAt, "NULL revoked_at must be nil pointer")
	assert.WithinDuration(t, now, found.IssuedAt, time.Second)
	// 000003 后 not_before / not_after 为 NOT NULL 列，非零且逐值往返（CA7 / CA9 as-of 判据）
	assert.WithinDuration(t, now, found.NotBefore, time.Second)
	assert.WithinDuration(t, now.AddDate(1, 0, 0), found.NotAfter, time.Second)
}

func TestIntegration_CertificateUpdateStatus(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	store := certpkg.NewMySQLStore(database)
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	// UpdatedAt 刻意取 1 小时前：000003 后 UpdateStatus 须显式写 updated_at = NOW()，
	// 若该列未随吊销更新，下面 After 断言恒失败（与插入时刻同秒也不影响判定）。
	record := &certpkg.CertRecord{
		CertID: "CERT-intupd-001", UserID: "user-upd-001", Email: "upd@example.com",
		PublicKeyPEM: "pk", CertificatePEM: "cert", SerialNumber: "sn-upd-001",
		Status: "active", IssuedAt: now, RevokedAt: nil,
		NotBefore: now, NotAfter: now.AddDate(1, 0, 0),
		CreatedAt: now, UpdatedAt: now.Add(-time.Hour),
	}
	require.NoError(t, store.Insert(ctx, record))

	err := store.UpdateStatus(ctx, "CERT-intupd-001", "revoked", "key compromised")
	require.NoError(t, err)

	found, err := store.FindByCertID(ctx, "CERT-intupd-001")
	require.NoError(t, err)
	assert.Equal(t, "revoked", found.Status)
	require.NotNil(t, found.Reason)
	assert.Equal(t, "key compromised", *found.Reason)
	require.NotNil(t, found.RevokedAt)
	assert.WithinDuration(t, time.Now(), *found.RevokedAt, 5*time.Second)
	// updated_at 随吊销被应用侧显式刷新（GC56 ③ / 000003 去 ON UPDATE）
	assert.True(t, found.UpdatedAt.After(record.UpdatedAt), "updated_at must be refreshed by UpdateStatus")

	// 再次吊销：WHERE status='active' 不命中 → ErrStatusNotChanged
	err = store.UpdateStatus(ctx, "CERT-intupd-001", "revoked", "duplicate")
	assert.ErrorIs(t, err, certpkg.ErrStatusNotChanged)
}

func TestIntegration_CertificateFindByCertID_NotFound(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	store := certpkg.NewMySQLStore(database)

	found, err := store.FindByCertID(context.Background(), "CERT-does-not-exist")
	require.NoError(t, err)
	assert.Nil(t, found)
}

func TestIntegration_CertificateInsert_DuplicateCertID(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	store := certpkg.NewMySQLStore(database)
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	rec := &certpkg.CertRecord{
		CertID: "CERT-dup", UserID: "user-dup", Email: "dup@example.com",
		PublicKeyPEM: "pk", CertificatePEM: "cert", SerialNumber: "sn-dup-1",
		Status: "active", IssuedAt: now,
		NotBefore: now, NotAfter: now.AddDate(1, 0, 0),
		CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, store.Insert(ctx, rec))

	rec2 := &certpkg.CertRecord{
		CertID: "CERT-dup", UserID: "user-dup2", Email: "dup2@example.com",
		PublicKeyPEM: "pk2", CertificatePEM: "cert2", SerialNumber: "sn-dup-2",
		Status: "active", IssuedAt: now,
		NotBefore: now, NotAfter: now.AddDate(1, 0, 0),
		CreatedAt: now, UpdatedAt: now,
	}
	err := store.Insert(ctx, rec2)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "store: insert certificate")
}

// =============================================================================
// InitCA — 根 CA 自举闭环（持久化 → 解密恢复）
// =============================================================================

func TestIntegration_InitCA_FirstBootAndRestart(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	store := certpkg.NewMySQLStore(database)
	ctx := context.Background()
	masterKey := make([]byte, 32)
	_, err := rand.Read(masterKey)
	require.NoError(t, err)

	// First boot
	rootCert1, rootKey1, err := certpkg.InitCA(ctx, store, masterKey)
	require.NoError(t, err)
	require.NotNil(t, rootCert1)
	require.NotNil(t, rootKey1)

	rootRec, err := store.GetRootCA(ctx)
	require.NoError(t, err)
	require.NotNil(t, rootRec)
	assert.Equal(t, int8(1), rootRec.ID)
	assert.NotEmpty(t, rootRec.CertPEM)
	assert.NotEmpty(t, rootRec.PrivateKeyEnc)
	assert.NotContains(t, rootRec.PrivateKeyEnc, "PRIVATE KEY")
	// 000003 后 created_at / updated_at 无 DEFAULT、由应用显式写入，须非零
	assert.False(t, rootRec.CreatedAt.IsZero(), "created_at must be written explicitly")
	assert.False(t, rootRec.UpdatedAt.IsZero(), "updated_at must be written explicitly")

	caCert, err := x509.ParseCertificate(rootCert1.Raw)
	require.NoError(t, err)
	assert.True(t, caCert.IsCA)
	assert.Contains(t, caCert.Subject.CommonName, "CeramicTrade")
	assert.WithinDuration(t, caCert.NotBefore.AddDate(10, 0, 0), caCert.NotAfter, 24*time.Hour)

	// Restart: 新的 Store 实例从已有记录解密恢复
	store2 := certpkg.NewMySQLStore(database)
	rootCert2, rootKey2, err := certpkg.InitCA(ctx, store2, masterKey)
	require.NoError(t, err)
	assert.Equal(t, rootCert1.Raw, rootCert2.Raw)
	assert.True(t, rootKey1.Equal(rootKey2))
}

// =============================================================================
// Service 全链路 — Issue → Verify → Revoke（真实 MySQL + Redis CRL）
// =============================================================================

func TestIntegration_FullLifecycle(t *testing.T) {
	skipIfShort(t)
	svc, database, rdb, rootCA := integrationService(t)
	ctx := context.Background()

	// Phase 1: Issue
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	publicDER, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	require.NoError(t, err)
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))

	issueRes, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId:       "user-lifecycle",
		Email:        "lifecycle@example.com",
		PublicKeyPem: publicPEM,
	})
	require.NoError(t, err)

	block, _ := pem.Decode([]byte(issueRes.CertificatePem))
	require.NotNil(t, block)
	userCert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.NoError(t, userCert.CheckSignatureFrom(rootCA))

	stored, err := certpkg.NewMySQLStore(database).FindByCertID(ctx, issueRes.CertId)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, "active", stored.Status)
	assert.Nil(t, stored.Reason)
	assert.Nil(t, stored.RevokedAt)

	// Phase 2: Verify (valid)
	// CA3 ④ / CT3 ③：签名覆盖 SHA256(document_hash)，服务端对入参 document_hash 再哈希后验签
	message := []byte("contract-v1-content")
	hash := sha256.Sum256(message)
	digest := sha256.Sum256(hash[:])
	sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
	require.NoError(t, err)

	verifyRes, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: issueRes.CertId, DocumentHash: hash[:], Signature: sig,
	})
	require.NoError(t, err)
	assert.True(t, verifyRes.Valid)

	// Phase 3: Revoke
	revokeRes, err := svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{
		CertId: issueRes.CertId, Reason: "integration test cleanup",
	})
	require.NoError(t, err)
	assert.True(t, revokeRes.Success)

	storedAfter, err := certpkg.NewMySQLStore(database).FindByCertID(ctx, issueRes.CertId)
	require.NoError(t, err)
	assert.Equal(t, "revoked", storedAfter.Status)
	require.NotNil(t, storedAfter.Reason)
	assert.Equal(t, "integration test cleanup", *storedAfter.Reason)
	require.NotNil(t, storedAfter.RevokedAt)

	isRevoked, err := certpkg.NewRedisCache(rdb).IsRevoked(ctx, stored.SerialNumber)
	require.NoError(t, err)
	assert.True(t, isRevoked)

	// Phase 4: Verify after revoke → revoked
	verifyAfter, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: issueRes.CertId, DocumentHash: hash[:], Signature: sig,
	})
	require.NoError(t, err)
	assert.False(t, verifyAfter.Valid)
	assert.Equal(t, "certificate revoked", verifyAfter.Reason)
}

// TestIntegration_VerifySignatureAsOf 回归 CA9 as-of 判定：not_before / not_after 经
// 真实 MySQL 列往返；显式 verify_at 跳过 Redis CRL、以 revoked_at 列判定吊销时刻；
// 不传 verify_at 的实时判定现状不变（CRL 命中即拒）。
func TestIntegration_VerifySignatureAsOf(t *testing.T) {
	skipIfShort(t)
	svc, database, _, _ := integrationService(t)
	ctx := context.Background()

	// 签发 + 签名（CA3 ④：签名覆盖 SHA256(document_hash)）
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	publicDER, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	require.NoError(t, err)
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))

	issueRes, err := svc.IssueCertificate(ctx, &ca.IssueCertificateRequest{
		UserId: "user-asof-int", Email: "asof-int@example.com", PublicKeyPem: publicPEM,
	})
	require.NoError(t, err)

	docHash := sha256.Sum256([]byte("asof-integration-doc"))
	digest := sha256.Sum256(docHash[:])
	sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
	require.NoError(t, err)

	// 000003 两列经 MySQL 往返非零（CA7 / CA9 判据）
	stored, err := certpkg.NewMySQLStore(database).FindByCertID(ctx, issueRes.CertId)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.False(t, stored.NotBefore.IsZero(), "not_before must round-trip from DB")
	assert.False(t, stored.NotAfter.IsZero(), "not_after must round-trip from DB")

	// 吊销：写 revoked_at 列 + Redis CRL
	revokeRes, err := svc.RevokeCertificate(ctx, &ca.RevokeCertificateRequest{
		CertId: issueRes.CertId, Reason: "as-of integration test",
	})
	require.NoError(t, err)
	assert.True(t, revokeRes.Success)

	// ① CRL 已含该 serial（实时判定必拒）；as-of 跳过 CRL、
	// ② 吊销时刻晚于 verify_at → 该历史时刻仍有效
	verifyAtBefore := time.Now().Add(-2 * time.Minute)
	resBefore, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    sig,
		VerifyAt:     timestamppb.New(verifyAtBefore),
	})
	require.NoError(t, err)
	assert.True(t, resBefore.Valid)

	// 吊销时刻早于 verify_at → 该历史时刻已吊销
	verifyAtAfter := time.Now().Add(2 * time.Minute)
	resAfter, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       issueRes.CertId,
		DocumentHash: docHash[:],
		Signature:    sig,
		VerifyAt:     timestamppb.New(verifyAtAfter),
	})
	require.NoError(t, err)
	assert.False(t, resAfter.Valid)
	assert.Equal(t, "certificate revoked", resAfter.Reason)

	// 实时判定（不传 verify_at）仍拒——CA3 现状不变回归
	resRealTime, err := svc.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId: issueRes.CertId, DocumentHash: docHash[:], Signature: sig,
	})
	require.NoError(t, err)
	assert.False(t, resRealTime.Valid)
}
