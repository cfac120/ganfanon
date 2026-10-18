package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newViperTest 初始化 logger 与 viper 的测试样板：logger 以 development 模式落盘到
// t.TempDir()（部分用例读取 test_svc_log.json 断言日志），viper 在测试结束时 Reset。
// 返回的 dir 可直接用于放置 .env 文件。
func newViperTest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logger.Reset()
	t.Cleanup(logger.MustNew(logger.WithMode("development"), logger.WithLogDir(dir)))
	t.Cleanup(func() { viper.Reset() })
	return dir
}

func TestLoad_ReadsEnvFile(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	err := os.WriteFile(envPath, []byte("TMP_K=tmp_v"), 0o644)
	require.NoError(t, err)

	err = config.Load(envPath)
	require.NoError(t, err)

	assert.Equal(t, "tmp_v", viper.GetString("TMP_K"))

	content, err := os.ReadFile(filepath.Join(dir, "test_svc_log.json"))
	require.NoError(t, err)

	assert.Contains(t, string(content), `"path":"`+envPath+`"`)
}

// TestLoad_FlatKeyEnvOverridesFile 验证 AutomaticEnv + SetEnvKeyReplacer 对平键的
// env-over-file 覆盖行为（DB_HOST 不在 baseConfigEnvBindings 中，走顶层 AutomaticEnv
// 路径）。嵌套 key（mysql.host）的覆盖语义由 TestUnmarshalBaseConfig_EnvOverridesEnvFile
// 与 TestBindEnv_BackfillFromFile 锁定。
func TestLoad_FlatKeyEnvOverridesFile(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	err := os.WriteFile(envPath, []byte("DB_HOST=file_val"), 0o644)
	require.NoError(t, err)

	t.Setenv("DB_HOST", "env_val")

	err = config.Load(envPath)
	require.NoError(t, err)

	assert.Equal(t, "env_val", viper.GetString("DB_HOST"))

	content, err := os.ReadFile(filepath.Join(dir, "test_svc_log.json"))
	require.NoError(t, err)

	assert.Contains(t, string(content), `"path":"`+envPath+`"`)
}

func TestLoad_AutomaticEnv(t *testing.T) {
	dir := newViperTest(t)

	t.Setenv("DB_HOST", "env_val")

	missPath := filepath.Join(dir, "missing", ".env")
	err := config.Load(missPath)

	require.NoError(t, err)

	assert.Equal(t, "env_val", viper.GetString("DB_HOST"))

	content, err := os.ReadFile(filepath.Join(dir, "test_svc_log.json"))
	require.NoError(t, err)

	assert.Contains(t, string(content), "config file not found, falling back to env/defaults")
}

// TestLoad_ParseErrorFails 验证：.env 文件存在但解析失败时必须返回 error（fail-fast），
// 避免静默降级用错配置。
func TestLoad_ParseErrorFails(t *testing.T) {
	dir := newViperTest(t)

	// 用目录冒充配置文件：读取必然失败（"is a directory"），且不是 IsNotExist，
	// 稳定触发"文件存在但不可读/解析失败"分支（viper env 解析器对内容过于宽容）
	badPath := filepath.Join(dir, "bad.env")
	require.NoError(t, os.Mkdir(badPath, 0o755))

	err := config.Load(badPath)
	require.Error(t, err, "读取失败必须返回 error")
	assert.Contains(t, err.Error(), "parse")
}

func TestValidate_AllPresent(t *testing.T) {
	t.Cleanup(func() { viper.Reset() })
	viper.Set("mysql.host", "localhost")
	viper.Set("mysql.port", 3306)
	viper.Set("redis.addr", "redis:6379")

	err := config.Validate([]string{"mysql.host", "mysql.port", "redis.addr"})
	require.NoError(t, err)
}

func TestValidate_MissingKey(t *testing.T) {
	t.Cleanup(func() { viper.Reset() })
	viper.Set("mysql.host", "localhost")
	viper.Set("redis.addr", "redis:6379")

	err := config.Validate([]string{"mysql.host", "mysql.port", "redis.addr", "jwt.secret"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mysql.port")
	assert.Contains(t, err.Error(), "jwt.secret")
}

func TestUnmarshalBaseConfig(t *testing.T) {
	t.Cleanup(func() { viper.Reset() })
	viper.Set("mysql.host", "localhost")
	viper.Set("mysql.port", 3306)
	viper.Set("mysql.user", "root")
	viper.Set("mysql.password", "secret")
	viper.Set("redis.addr", "redis:6379")
	viper.Set("redis.password", "redis-dev")
	viper.Set("kafka.brokers", "kafka:9092")
	viper.Set("jwt.secret", "jwt-secret-123")
	viper.Set("s3.endpoint", "localhost:9000")
	viper.Set("s3.public_endpoint", "https://s3.example.com")
	viper.Set("s3.region", "us-east-1")
	viper.Set("s3.access_key", "rustfsadmin")
	viper.Set("s3.secret_key", "rustfsadmin")
	viper.Set("s3.bucket_prefix", "ceramic")
	viper.Set("mongodb.uri", "mongodb://notify:notify-dev@mongo:27017/notify_db")

	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)

	assert.Equal(t, "localhost", cfg.DB.Host)
	assert.Equal(t, 3306, cfg.DB.Port)
	assert.Equal(t, "root", cfg.DB.User)
	assert.Equal(t, "secret", cfg.DB.Password)
	assert.Equal(t, "redis:6379", cfg.Redis.Addr)
	assert.Equal(t, "redis-dev", cfg.Redis.Password)
	assert.Equal(t, "kafka:9092", cfg.Kafka.Brokers)
	assert.Equal(t, "jwt-secret-123", cfg.JWT.Secret)
	assert.Equal(t, "localhost:9000", cfg.S3.Endpoint)
	assert.Equal(t, "https://s3.example.com", cfg.S3.PublicEndpoint)
	assert.Equal(t, "us-east-1", cfg.S3.Region)
	assert.Equal(t, "rustfsadmin", cfg.S3.AccessKey)
	assert.Equal(t, "rustfsadmin", cfg.S3.SecretKey)
	assert.Equal(t, "ceramic", cfg.S3.BucketPrefix)
	assert.Equal(t, "mongodb://notify:notify-dev@mongo:27017/notify_db", cfg.Mongo.URI)
}

func TestUnmarshalBaseConfig_EnvOnly(t *testing.T) {
	// 关键场景：K8s 部署仅注入 env var，无 .env 文件 —— 验证 BindEnv
	dir := newViperTest(t)

	t.Setenv("MYSQL_HOST", "mysql-svc")
	t.Setenv("MYSQL_PORT", "3306")
	t.Setenv("REDIS_ADDR", "redis-svc:6379")
	t.Setenv("KAFKA_BROKERS", "kafka-svc:9092")
	t.Setenv("JWT_SECRET", "k8s-secret")
	t.Setenv("S3_ENDPOINT", "rustfs-svc:9000")
	t.Setenv("MONGO_URI", "mongodb://notify:notify-dev@mongo-svc:27017/notify_db")

	missPath := filepath.Join(dir, "missing", ".env")
	err := config.Load(missPath)
	require.NoError(t, err)

	// 顶层 key（无 BindEnv 也能解析 —— AutomaticEnv + Replacer 工作正常）
	assert.Equal(t, "mysql-svc", viper.GetString("MYSQL_HOST"))
	assert.Equal(t, "k8s-secret", viper.GetString("JWT_SECRET"))

	// 嵌套 key（必须 BindEnv 才能解析）
	assert.Equal(t, "mysql-svc", viper.GetString("mysql.host"))
	assert.Equal(t, "redis-svc:6379", viper.GetString("redis.addr"))
	assert.Equal(t, "kafka-svc:9092", viper.GetString("kafka.brokers"))
	assert.Equal(t, "rustfs-svc:9000", viper.GetString("s3.endpoint"))
	assert.Equal(t, "mongodb://notify:notify-dev@mongo-svc:27017/notify_db", viper.GetString("mongodb.uri"))

	// Unmarshal 也能正确解析
	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)
	assert.Equal(t, "mysql-svc", cfg.DB.Host)
	assert.Equal(t, 3306, cfg.DB.Port, "env 路径 string→int 弱类型转换")
	assert.Equal(t, "kafka-svc:9092", cfg.Kafka.Brokers)
	assert.Equal(t, "mongodb://notify:notify-dev@mongo-svc:27017/notify_db", cfg.Mongo.URI)
}

func TestUnmarshalBaseConfig_S3EnvVars(t *testing.T) {
	dir := newViperTest(t)

	t.Setenv("S3_ENDPOINT", "rustfs:9000")
	t.Setenv("S3_PUBLIC_ENDPOINT", "https://s3.example.com")
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_ACCESS_KEY", "ak")
	t.Setenv("S3_SECRET_KEY", "sk")
	t.Setenv("S3_BUCKET_PREFIX", "ceramic")

	missPath := filepath.Join(dir, "missing", ".env")
	err := config.Load(missPath)
	require.NoError(t, err)

	// BindEnv + Replacer 协同：S3_BUCKET_PREFIX → s3.bucket_prefix
	assert.Equal(t, "rustfs:9000", viper.GetString("s3.endpoint"))
	assert.Equal(t, "ak", viper.GetString("s3.access_key"))
	assert.Equal(t, "sk", viper.GetString("s3.secret_key"))
	assert.Equal(t, "ceramic", viper.GetString("s3.bucket_prefix"))
	assert.Equal(t, "https://s3.example.com", viper.GetString("s3.public_endpoint"))
	assert.Equal(t, "us-east-1", viper.GetString("s3.region"))
}

// TestUnmarshalBaseConfig_FromEnvFile 验证"仅 .env 文件、无 os env"场景（本地裸跑）：
// 文件平键经 BindEnv 回填 default 层后，UnmarshalBaseConfig 可得全部嵌套值。
func TestUnmarshalBaseConfig_FromEnvFile(t *testing.T) {
	dir := newViperTest(t)

	// 空串在 viper 语义中等同未设置（allowEmptyEnv=false），用于隔离宿主 os env
	for _, k := range []string{
		"MYSQL_HOST", "MYSQL_PORT", "MYSQL_USER", "MYSQL_PASSWORD", "DB_NAME",
		"JWT_SECRET", "JWT_SECRET_PREV", "REDIS_ADDR", "KAFKA_BROKERS", "S3_ENDPOINT", "MONGO_URI",
	} {
		t.Setenv(k, "")
	}

	envPath := filepath.Join(dir, ".env")
	content := "MYSQL_HOST=file_mysql\n" +
		"MYSQL_PORT=3306\n" +
		"MYSQL_USER=file_user\n" +
		"MYSQL_PASSWORD=file_pass\n" +
		"DB_NAME=file_db\n" +
		"JWT_SECRET=file_jwt\n" +
		"JWT_SECRET_PREV=file_prev\n" +
		"REDIS_ADDR=file_redis:6379\n" +
		"KAFKA_BROKERS=file_kafka:9092\n" +
		"S3_ENDPOINT=file_s3:9000\n" +
		"MONGO_URI=mongodb://file:mongo@file_mongo:27017/file_db"
	require.NoError(t, os.WriteFile(envPath, []byte(content), 0o644))

	require.NoError(t, config.Load(envPath))
	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)

	assert.Equal(t, "file_mysql", cfg.DB.Host)
	assert.Equal(t, 3306, cfg.DB.Port)
	assert.Equal(t, "file_user", cfg.DB.User)
	assert.Equal(t, "file_pass", cfg.DB.Password)
	assert.Equal(t, "file_db", cfg.DB.Name)
	assert.Equal(t, "file_jwt", cfg.JWT.Secret)
	assert.Equal(t, "file_prev", cfg.JWT.SecretPrev)
	assert.Equal(t, "file_redis:6379", cfg.Redis.Addr)
	assert.Equal(t, "file_kafka:9092", cfg.Kafka.Brokers)
	assert.Equal(t, "file_s3:9000", cfg.S3.Endpoint)
	assert.Equal(t, "mongodb://file:mongo@file_mongo:27017/file_db", cfg.Mongo.URI)
}

// TestUnmarshalBaseConfig_EnvOverridesEnvFile 验证环境变量覆盖 .env 文件值
// （回填走 default 层，env 层仍优先）。
func TestUnmarshalBaseConfig_EnvOverridesEnvFile(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	require.NoError(t, os.WriteFile(envPath, []byte("MYSQL_HOST=file_mysql\nJWT_SECRET=file_jwt"), 0o644))
	t.Setenv("MYSQL_HOST", "env_mysql")
	t.Setenv("JWT_SECRET", "env_jwt")

	require.NoError(t, config.Load(envPath))
	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)

	assert.Equal(t, "env_mysql", cfg.DB.Host)
	assert.Equal(t, "env_jwt", cfg.JWT.Secret)
}

// TestValidate_EmptyEnvStringIsMissing 验证"空串 env = 未设置"：Validate 报缺失。
func TestValidate_EmptyEnvStringIsMissing(t *testing.T) {
	dir := newViperTest(t)

	t.Setenv("JWT_SECRET", "")
	require.NoError(t, config.Load(filepath.Join(dir, "missing.env")))

	err := config.Validate([]string{"jwt.secret"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "jwt.secret")
}

// TestLoad_RepeatCallReplacesPreviousFileKeys 锁定重复 Load 语义：文件层被替换
// （首次加载的 .env 键在第二次 Load 后消失），env/override 层不受影响。
func TestLoad_RepeatCallReplacesPreviousFileKeys(t *testing.T) {
	dir := newViperTest(t)

	a := filepath.Join(dir, "a.env")
	b := filepath.Join(dir, "b.env")
	require.NoError(t, os.WriteFile(a, []byte("K_A=a_val\nK_SAME=from_a"), 0o644))
	require.NoError(t, os.WriteFile(b, []byte("K_B=b_val\nK_SAME=from_b"), 0o644))

	require.NoError(t, config.Load(a))
	require.NoError(t, config.Load(b))

	assert.Empty(t, viper.GetString("K_A"), "第二次 Load 后首次文件键应消失")
	assert.Equal(t, "b_val", viper.GetString("K_B"))
	assert.Equal(t, "from_b", viper.GetString("K_SAME"))
}

// TestLoad_RepeatCallClearsBackfilledDefaults 锁定重复 Load 语义的嵌套键侧：
// 上一轮回填 default 的文件值不得残留到新文件。
func TestLoad_RepeatCallClearsBackfilledDefaults(t *testing.T) {
	dir := newViperTest(t)

	a := filepath.Join(dir, "a.env")
	b := filepath.Join(dir, "b.env")
	require.NoError(t, os.WriteFile(a, []byte("MYSQL_HOST=from_a"), 0o644))
	require.NoError(t, os.WriteFile(b, []byte("OTHER_K=only_b"), 0o644))

	require.NoError(t, config.Load(a))
	assert.Equal(t, "from_a", viper.GetString("mysql.host"))

	require.NoError(t, config.Load(b))
	assert.Empty(t, viper.GetString("mysql.host"), "第二次 Load 后首次文件回填的嵌套值应消失")
	assert.False(t, viper.IsSet("mysql.host"), "清理后 Validate 应判缺失")
}

// TestLoad_RepeatCallKeepsExternalBindEnvBackfill 锁定重复 Load 的清理边界：
// Load 只清理**自己**经 baseConfigEnvBindings 回填的 default 值，不得连带清掉服务侧
// 显式 BindEnv 的回填（否则本地裸跑 + 测试重入场景下 topic 名 / gRPC 地址等会静默变空）。
func TestLoad_RepeatCallKeepsExternalBindEnvBackfill(t *testing.T) {
	dir := newViperTest(t)

	first := filepath.Join(dir, "a.env")
	second := filepath.Join(dir, "b.env")
	// a.env 提供服务专项平键与一个 base 键；b.env 故意不含这两者
	require.NoError(t, os.WriteFile(first, []byte("KAFKA_TOPIC_USER=topic.a\nMYSQL_HOST=from_a"), 0o644))
	require.NoError(t, os.WriteFile(second, []byte("OTHER_K=only_b"), 0o644))

	require.NoError(t, config.Load(first))
	// 服务侧在 Load 之后绑定自己的专项键（user-svc / ca-svc 的 cmd/config.go 即此形态）
	require.NoError(t, config.BindEnv("kafka.topic_user", "KAFKA_TOPIC_USER"))
	require.NoError(t, config.BindEnv("svc_only.key", "SVC_ONLY_ENV"))
	// 键不在 .env 中 → 无回填、无值（对照组：下面断言它始终为空）
	assert.Empty(t, viper.GetString("svc_only.key"))
	assert.Equal(t, "topic.a", viper.GetString("kafka.topic_user"))

	require.NoError(t, config.Load(second))

	assert.Equal(t, "topic.a", viper.GetString("kafka.topic_user"),
		"服务侧 BindEnv 的回填不得被重复 Load 清理（否则 topic 名静默变空）")
	assert.Empty(t, viper.GetString("mysql.host"),
		"Load 自身回填的 base 键仍应按原语义清掉")
}

// TestBindEnv_BackfillFromFile 直接锁定导出 BindEnv 的双来源契约：
// os env 命中走 env 层；未命中时回填 .env 文件平键值；两者皆无则不回填。
func TestBindEnv_BackfillFromFile(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	require.NoError(t, os.WriteFile(envPath, []byte("SMTP_HOST=file_smtp\nSMTP_PORT=1025"), 0o644))
	require.NoError(t, config.Load(envPath))

	// 仅文件：回填生效
	require.NoError(t, config.BindEnv("smtp.host", "SMTP_HOST"))
	require.NoError(t, config.BindEnv("smtp.port", "SMTP_PORT"))
	assert.Equal(t, "file_smtp", viper.GetString("smtp.host"))
	assert.Equal(t, "1025", viper.GetString("smtp.port"))
	assert.True(t, viper.IsSet("smtp.host"))

	// os env 覆盖文件值
	t.Setenv("SMTP_HOST", "env_smtp")
	require.NoError(t, config.BindEnv("smtp.host", "SMTP_HOST"))
	assert.Equal(t, "env_smtp", viper.GetString("smtp.host"))

	// 两者皆无：不回填，Validate 判缺失
	require.NoError(t, config.BindEnv("smtp.from", "SMTP_FROM"))
	assert.Empty(t, viper.GetString("smtp.from"))
	assert.False(t, viper.IsSet("smtp.from"))
}

// TestBindEnv_EmptyKeyOrEnvNameFails 验证入口校验：空 key / 空 envName 直接返回 error。
// viper.BindEnv 对两参调用（即使空串）不报错，防护靠本层显式校验。
func TestBindEnv_EmptyKeyOrEnvNameFails(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		envName string
	}{
		{"empty key", "", "FOO_ENV"},
		{"empty env name", "foo.key", ""},
		{"both empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := config.BindEnv(tt.key, tt.envName)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "must be non-empty")
		})
	}
}

// TestUnmarshalBaseConfig_DBNameAndSecretPrevEnvOnly 验证 DB_NAME / JWT_SECRET_PREV
// 的 os env 路径（K8s Secret 注入场景）。
func TestUnmarshalBaseConfig_DBNameAndSecretPrevEnvOnly(t *testing.T) {
	dir := newViperTest(t)

	t.Setenv("DB_NAME", "env_db")
	t.Setenv("JWT_SECRET_PREV", "env_prev")

	require.NoError(t, config.Load(filepath.Join(dir, "missing.env")))
	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)

	assert.Equal(t, "env_db", cfg.DB.Name)
	assert.Equal(t, "env_prev", cfg.JWT.SecretPrev)
}

// TestBindEnv_ConcurrentSafe 验证并发调用 BindEnv 不会触发 race detector：
// BindEnv 全函数体经 bindMu 串行化（含 viper 自身的 env 绑定表 / default 层写入）。
// 本用例必须在 `-race` 下跑才有拦截价值（CI 已默认带 -race）。
func TestBindEnv_ConcurrentSafe(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	require.NoError(t, os.WriteFile(envPath, []byte("K1=v1\nK2=v2\nK3=v3\nK4=v4"), 0o644))
	require.NoError(t, config.Load(envPath))

	// 32 个 goroutine 并发调 BindEnv，key 各不重叠——实现已把 BindEnv 全函数体串行化
	// （含 viper.BindEnv / GetString / SetDefault 三步），同 key 与异 key 并发均安全；
	// 此处用异 key 是为了让每个 goroutine 的断言互不干扰、可分辨归属。
	const n = 32
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			key := fmt.Sprintf("svc%d.field", i)
			env := fmt.Sprintf("SVC%d_ENV", i)
			assert.NoError(t, config.BindEnv(key, env))
		})
	}
	wg.Wait()
	// 能跑到这里就意味着 race detector 未报错（若 map 写入未上锁，-race 下必报）
}

// TestUnmarshalBaseConfig_InvalidPortType 验证类型不匹配时 Unmarshal 报错而非静默返 0：
// MYSQL_PORT=abc 无法转成 int，viper/mapstructure 应返回 error，UnmarshalBaseConfig 包装后上抛。
func TestUnmarshalBaseConfig_InvalidPortType(t *testing.T) {
	dir := newViperTest(t)

	t.Setenv("MYSQL_PORT", "abc")
	require.NoError(t, config.Load(filepath.Join(dir, "missing.env")))

	_, err := config.UnmarshalBaseConfig()
	require.Error(t, err, "MYSQL_PORT=abc 转 int 应报错，不得静默返 0")
	assert.Contains(t, err.Error(), "unmarshal base config")
}

// TestLoad_SucceedsWithoutLogger 锁定 logger 前置依赖已解耦：pkg/logger 回退为 no-op 后
// Load 内部 logger.L() 不再 panic——即便调用方错序 bootstrap（config 先于 logger），
// Load 仍正常返回（WARN/INFO 静默落 no-op），不把可恢复的装配问题升级成 panic。
func TestLoad_SucceedsWithoutLogger(t *testing.T) {
	logger.Reset()
	t.Cleanup(func() { viper.Reset() })

	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	require.NoError(t, os.WriteFile(envPath, []byte("K=v"), 0o644))

	var err error
	require.NotPanics(t, func() { err = config.Load(envPath) },
		"logger 未初始化时 Load 不得 panic（logger.L() 已回退为 no-op）")
	require.NoError(t, err, "Load 在无 logger 时仍应正常返回")
}

// TestMustLoad_PanicsOnError 验证 MustLoad 在 Load 返错时 panic（panic-on-error 契约）。
func TestMustLoad_PanicsOnError(t *testing.T) {
	dir := newViperTest(t)

	// 用目录冒充配置文件：触发 ReadInConfig 非 NotFound 错误，Load 返错 → MustLoad panic
	badPath := filepath.Join(dir, "bad.env")
	require.NoError(t, os.Mkdir(badPath, 0o755))

	assert.Panics(t, func() { config.MustLoad(badPath) })
}

// TestMustLoad_Success 验证 MustLoad 在正常路径上不 panic，且与 Load 行为一致。
func TestMustLoad_Success(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	require.NoError(t, os.WriteFile(envPath, []byte("MYSQL_HOST=must_load_host"), 0o644))

	assert.NotPanics(t, func() { config.MustLoad(envPath) })
	assert.Equal(t, "must_load_host", viper.GetString("mysql.host"))
}

// TestValidate_ReturnsStructuredError 验证 Validate 返回的是 *config.ValidationError，
// 调用方可用 errors.As 提取 Missing 清单（而不是从 error.Error() 文本里反向解析）。
func TestValidate_ReturnsStructuredError(t *testing.T) {
	t.Cleanup(func() { viper.Reset() })
	viper.Set("mysql.host", "localhost")
	// mysql.port / jwt.secret 缺失

	err := config.Validate([]string{"mysql.host", "mysql.port", "jwt.secret"})
	require.Error(t, err)

	ve, ok := errors.AsType[*config.ValidationError](err)
	require.True(t, ok, "Validate 应返回 *ValidationError")
	assert.ElementsMatch(t, []string{"mysql.port", "jwt.secret"}, ve.Missing)
	// Error() 文本包含缺失键名
	assert.Contains(t, ve.Error(), "mysql.port")
	assert.Contains(t, ve.Error(), "jwt.secret")
}

// TestValidate_EmptyFileValueIsMissing 验证“空串即缺失”在文件层也生效：
// .env 中 `MYSQL_HOST=` 使 config 层持有该键但值为空串，viper.IsSet("MYSQL_HOST")=true，
// 仅靠 IsSet 会静默放行；Validate 额外拉 GetString 判空后将其归入 missing。
func TestValidate_EmptyFileValueIsMissing(t *testing.T) {
	dir := newViperTest(t)

	envPath := filepath.Join(dir, ".env")
	// 平键 MYSQL_HOST 空串（文件层）；同时 MYSQL_PORT 有值作对比
	require.NoError(t, os.WriteFile(envPath, []byte("MYSQL_HOST=\nMYSQL_PORT=3306"), 0o644))
	require.NoError(t, config.Load(envPath))

	// 嵌套键 mysql.host 经 BindEnv 回填时空串被跳过（不回填），IsSet=false → 缺失
	// 平键 MYSQL_HOST 在 config 层 IsSet=true 但值为空串 → 新增非空校验同样判为缺失
	err := config.Validate([]string{"mysql.host", "MYSQL_HOST", "MYSQL_PORT"})
	require.Error(t, err)

	ve, ok := errors.AsType[*config.ValidationError](err)
	require.True(t, ok)
	assert.Contains(t, ve.Missing, "mysql.host", "嵌套键未回填空串应列为缺失")
	assert.Contains(t, ve.Missing, "MYSQL_HOST", "平键空串也应列为缺失")
	assert.NotContains(t, ve.Missing, "MYSQL_PORT", "非空值不应被列为缺失")
}

// TestValidate_EmptyOverrideIsMissing 验证 viper.Set(key, "") 显式写入空串同样被判为缺失，
// 保证“空串即缺失”在 override 层也生效（与 file / env / default 层一致）。
func TestValidate_EmptyOverrideIsMissing(t *testing.T) {
	t.Cleanup(func() { viper.Reset() })
	viper.Set("jwt.secret", "") // override 层显式置空

	err := config.Validate([]string{"jwt.secret"})
	require.Error(t, err)

	ve, ok := errors.AsType[*config.ValidationError](err)
	require.True(t, ok)
	assert.Equal(t, []string{"jwt.secret"}, ve.Missing)
}
