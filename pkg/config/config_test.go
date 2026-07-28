package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_ReadsEnvFile(t *testing.T) {
	dir := t.TempDir()

	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()
	t.Cleanup(func() { viper.Reset() })

	envPath := filepath.Join(dir, ".env")
	err := os.WriteFile(envPath, []byte("TMP_K=tmp_v"), 0644)
	require.NoError(t, err)

	err = config.Load(envPath)
	require.NoError(t, err)

	assert.Equal(t, "tmp_v", viper.GetString("TMP_K"))

	content, err := os.ReadFile(filepath.Join(dir, "test_svc_log.json"))
	require.NoError(t, err)

	assert.Contains(t, string(content), `"path":"`+envPath+`"`)
}

func TestLoad_EnvVarOverride(t *testing.T) {
	dir := t.TempDir()

	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()
	t.Cleanup(func() { viper.Reset() })

	envPath := filepath.Join(dir, ".env")
	err := os.WriteFile(envPath, []byte("DB_HOST=file_val"), 0644)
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
	dir := t.TempDir()

	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()
	t.Cleanup(func() { viper.Reset() })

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
	dir := t.TempDir()

	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()
	t.Cleanup(func() { viper.Reset() })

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
	viper.Set("redis.host", "redis")

	err := config.Validate([]string{"mysql.host", "mysql.port", "redis.host"})
	require.NoError(t, err)
}

func TestValidate_MissingKey(t *testing.T) {
	t.Cleanup(func() { viper.Reset() })
	viper.Set("mysql.host", "localhost")
	viper.Set("redis.host", "redis")

	err := config.Validate([]string{"mysql.host", "mysql.port", "redis.host", "jwt.secret"})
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
	viper.Set("redis.host", "redis")
	viper.Set("redis.port", 6379)
	viper.Set("kafka.brokers", "kafka:9092")
	viper.Set("jwt.secret", "jwt-secret-123")
	viper.Set("s3.endpoint", "localhost:9000")
	viper.Set("s3.access_key", "minioadmin")
	viper.Set("s3.secret_key", "minioadmin")
	viper.Set("s3.bucket_prefix", "ceramic")
	viper.Set("mongodb.host", "mongo")
	viper.Set("mongodb.port", 27017)
	viper.Set("mongodb.user", "notify")
	viper.Set("mongodb.password", "notify-dev")
	viper.Set("mongodb.database", "notify_db")
	viper.Set("mongodb.uri", "mongodb://notify:notify-dev@mongo:27017/notify_db")

	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)

	assert.Equal(t, "localhost", cfg.DB.Host)
	assert.Equal(t, 3306, cfg.DB.Port)
	assert.Equal(t, "root", cfg.DB.User)
	assert.Equal(t, "secret", cfg.DB.Password)
	assert.Equal(t, "redis", cfg.Redis.Host)
	assert.Equal(t, 6379, cfg.Redis.Port)
	assert.Equal(t, "kafka:9092", cfg.Kafka.Brokers)
	assert.Equal(t, "jwt-secret-123", cfg.JWT.Secret)
	assert.Equal(t, "localhost:9000", cfg.MinIO.Endpoint)
	assert.Equal(t, "minioadmin", cfg.MinIO.AccessKey)
	assert.Equal(t, "minioadmin", cfg.MinIO.SecretKey)
	assert.Equal(t, "ceramic", cfg.MinIO.BucketPrefix)
	assert.Equal(t, "mongo", cfg.Mongo.Host)
	assert.Equal(t, 27017, cfg.Mongo.Port)
	assert.Equal(t, "notify", cfg.Mongo.User)
	assert.Equal(t, "notify-dev", cfg.Mongo.Password)
	assert.Equal(t, "notify_db", cfg.Mongo.Database)
	assert.Equal(t, "mongodb://notify:notify-dev@mongo:27017/notify_db", cfg.Mongo.URI)
}

func TestUnmarshalBaseConfig_EnvOnly(t *testing.T) {
	// 关键场景：K8s 部署仅注入 env var，无 .env 文件 —— 验证 BindEnv 修复
	dir := t.TempDir()

	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()
	t.Cleanup(func() { viper.Reset() })

	t.Setenv("MYSQL_HOST", "mysql-svc")
	t.Setenv("MYSQL_PORT", "3306")
	t.Setenv("REDIS_HOST", "redis-svc")
	t.Setenv("KAFKA_BROKERS", "kafka-svc:9092")
	t.Setenv("JWT_SECRET", "k8s-secret")
	t.Setenv("S3_ENDPOINT", "minio-svc:9000")
	t.Setenv("MONGO_URI", "mongodb://notify:notify-dev@mongo-svc:27017/notify_db")

	missPath := filepath.Join(dir, "missing", ".env")
	err := config.Load(missPath)
	require.NoError(t, err)

	// 顶层 key（无 BindEnv 也能解析 —— AutomaticEnv + Replacer 工作正常）
	assert.Equal(t, "mysql-svc", viper.GetString("MYSQL_HOST"))
	assert.Equal(t, "k8s-secret", viper.GetString("JWT_SECRET"))

	// 嵌套 key（必须 BindEnv 才能解析 —— 这是修复点）
	assert.Equal(t, "mysql-svc", viper.GetString("mysql.host"))
	assert.Equal(t, "redis-svc", viper.GetString("redis.host"))
	assert.Equal(t, "kafka-svc:9092", viper.GetString("kafka.brokers"))
	assert.Equal(t, "minio-svc:9000", viper.GetString("s3.endpoint"))
	assert.Equal(t, "mongodb://notify:notify-dev@mongo-svc:27017/notify_db", viper.GetString("mongodb.uri"))

	// Unmarshal 也能正确解析
	cfg, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)
	assert.Equal(t, "mysql-svc", cfg.DB.Host)
	assert.Equal(t, "kafka-svc:9092", cfg.Kafka.Brokers)
	assert.Equal(t, "mongodb://notify:notify-dev@mongo-svc:27017/notify_db", cfg.Mongo.URI)
}

func TestUnmarshalBaseConfig_S3EnvVars(t *testing.T) {
	dir := t.TempDir()

	logger.Reset()
	cleanup := logger.MustNew(logger.WithLogDir(dir))
	defer cleanup()
	t.Cleanup(func() { viper.Reset() })

	t.Setenv("S3_ENDPOINT", "minio:9000")
	t.Setenv("S3_ACCESS_KEY", "ak")
	t.Setenv("S3_SECRET_KEY", "sk")
	t.Setenv("S3_BUCKET_PREFIX", "ceramic")

	missPath := filepath.Join(dir, "missing", ".env")
	err := config.Load(missPath)
	require.NoError(t, err)

	// BindEnv + Replacer 协同：S3_BUCKET_PREFIX → s3.bucket_prefix
	assert.Equal(t, "minio:9000", viper.GetString("s3.endpoint"))
	assert.Equal(t, "ak", viper.GetString("s3.access_key"))
	assert.Equal(t, "sk", viper.GetString("s3.secret_key"))
	assert.Equal(t, "ceramic", viper.GetString("s3.bucket_prefix"))
}
