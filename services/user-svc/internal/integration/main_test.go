//go:build integration
// +build integration

// 集成测试：验证 user-svc 与真实 MySQL + Redis（+ Kafka）的交互行为。
//
// 运行方式：
//
//	go test -tags=integration -count=1 -v ./internal/integration/
//
// testcontainers-go 自动启动 MySQL 8.4 + Redis 8.4（Kafka 测试另起容器），
// 无需手动 make dev-up。首次运行需拉取镜像，后续秒级启动。
//
// 单元测试已覆盖的场景（mock Store + miniredis + sqlmock）此处不再重复断言：
//   - service 各分支逻辑（校验失败/审计/错误映射）
//   - handler 参数绑定与响应映射
//   - grpc server proto 转换
//
// 集成测试聚焦 mock 无法覆盖的边界：
//   - MySQL schema ↔ Go struct 对齐（NULL 字段扫描、列名映射）
//   - 真实 INSERT / SELECT / UPDATE 路径（pkg/db 扫描链 + 唯一键 1062 映射）
//   - 注册 Saga 全链路（真实 Redis OTP + 真实事务 + outbox 同事务落行）
//   - 认证链路（真实 Redis token store：轮换/复用检测/全量吊销）
//   - Outbox Worker → 真实 Kafka 投递（双轨制 event_type + traceparent 头）
package integration_test

import (
	"context"
	crand "crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// TestMain 初始化全局 logger 单例，否则 service 层 LFromContext 触发 panic。
func TestMain(m *testing.M) {
	cleanup := logger.MustNew(
		logger.WithMode("development"),
		logger.WithServiceName("user-svc-it"),
		logger.WithLogDir("./logs/user-svc-it"),
	)
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// =============================================================================
// 集成测试基础设施 — testcontainers 自动管理 MySQL + Redis 容器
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

	dbName := fmt.Sprintf("user_db_test_%d", time.Now().UnixNano())
	_, err = rootDB.ExecContext(context.Background(),
		fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci", dbName))
	require.NoError(t, err, "create test database")
	t.Cleanup(func() {
		rootDB.ExecContext(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName))
	})

	// 迁移专用连接：000003_create_outbox 单文件含 outbox + outbox_dead_letter 两条 DDL，
	// 需 multiStatements；应用连接不开该参数，避免多语句干扰业务查询。
	dsn := db.MySQLDSN("root", "test", mysqlHost, mysqlPort, dbName)
	migrateDB, err := sql.Open("mysql", dsn+"&multiStatements=true")
	require.NoError(t, err, "connect for migrations")
	runMigrations(t, migrateDB)
	require.NoError(t, migrateDB.Close())

	testDB, err := db.NewMySQL(dsn)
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

// runMigrations 读取迁移 SQL 文件（相对于 internal/integration/）并按序执行。
// 不依赖 golang-migrate CLI，直接执行 SQL 保证与生产 DDL 严格一致。
func runMigrations(t *testing.T, database *sql.DB) {
	t.Helper()

	migrations := []string{
		"../../migrations/000001_create_users.up.sql",
		"../../migrations/000002_create_supplier_tags.up.sql",
		"../../migrations/000003_create_outbox.up.sql",
		"../../migrations/000005_add_users_indexes.up.sql",
		"../../migrations/000006_add_dead_letter_event_type_index.up.sql",
	}
	for _, path := range migrations {
		sqlBytes, err := os.ReadFile(path)
		require.NoErrorf(t, err, "read migration %s", path)
		_, err = database.ExecContext(context.Background(), string(sqlBytes))
		require.NoErrorf(t, err, "execute migration %s", path)
	}
}

// =============================================================================
// 测试装配辅助 — service 组装 / 用户种子 / 出站假件
// =============================================================================

// newTxFunc 返回与 cmd/main.go 同款的事务注入闭包。
func newTxFunc(database *sql.DB) service.TxFunc {
	return func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
}

// seedUser 经真实事务写入一个用户行（绕过 service 校验，直造前置状态）。
func seedUser(t *testing.T, database *sql.DB, st store.Store, u *model.User) {
	t.Helper()
	require.NoError(t, db.WithTx(t.Context(), database, func(tx *sql.Tx) error {
		return st.CreateUserTx(t.Context(), tx, u)
	}), "seed user %s", u.Email)
}

// seedUserWithPassword 种子一个带明文密码（bcrypt 落库）的用户，返回其 ID。
func seedUserWithPassword(t *testing.T, database *sql.DB, st store.Store,
	u *model.User, password string,
) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	require.NoError(t, err, "bcrypt hash")
	u.PasswordHash = string(hash)
	if u.ID == "" {
		u.ID = mustUUID(t)
	}
	seedUser(t, database, st, u)
	return u.ID
}

// mustUUID 生成测试用 UUID（不引入额外依赖，用 crypto/rand 拼 v4）。
func mustUUID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	_, err := crand.Read(b)
	require.NoError(t, err)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// baseUser 构造最小合法用户（调用方覆盖差异字段）。
func baseUser(role, email string) *model.User {
	return &model.User{
		Email:    email,
		Name:     "Test " + role,
		RegionID: 1,
		Country:  "CN",
		Language: "en",
		Role:     role,
		Status:   model.UserStatusActive,
	}
}

// --- 出站假件 ---

// fakeCA 实现 client.Client：内存记录签发/吊销，返回确定性证书 ID。
type fakeCA struct {
	mu      sync.Mutex
	issued  map[string]string // userID → certID
	revoked map[string]string // certID → reason
}

var _ client.Client = (*fakeCA)(nil)

func newFakeCA() *fakeCA {
	return &fakeCA{issued: map[string]string{}, revoked: map[string]string{}}
}

func (f *fakeCA) Issue(_ context.Context, userID, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	certID := "CERT-" + userID[:8]
	f.issued[userID] = certID
	return certID, nil
}

func (f *fakeCA) Verify(_ context.Context, certID string, _, _ []byte) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.revoked[certID]; ok {
		return false, "certificate revoked", nil
	}
	return true, "", nil
}

func (f *fakeCA) Revoke(_ context.Context, certID, reason string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked[certID] = reason
	return true, nil
}

func (f *fakeCA) revokedReason(certID string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.revoked[certID]
	return r, ok
}

func (f *fakeCA) issuedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.issued)
}

// recordingMailer 实现 service.OTPSender：记录验证码供测试读取，不发真实邮件。
type recordingMailer struct {
	mu    sync.Mutex
	codes map[string]string // email → 最近一次验证码
}

var _ service.OTPSender = (*recordingMailer)(nil)

func newRecordingMailer() *recordingMailer {
	return &recordingMailer{codes: map[string]string{}}
}

func (m *recordingMailer) Send(_ context.Context, to, code string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codes[model.NormalizeEmail(to)] = code
	return nil
}

func (m *recordingMailer) codeOf(email string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.codes[model.NormalizeEmail(email)]
}

// failingMailer 实现 service.OTPSender：恒定失败（验证限频配额回滚）。
type failingMailer struct{}

func (failingMailer) Send(context.Context, string, string) error {
	return fmt.Errorf("smtp: connection refused")
}
