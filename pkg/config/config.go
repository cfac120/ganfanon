// Package config 提供统一的配置封装，基于 viper 实现 .env 文件与环境变量加载。
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// baseConfigEnvBindings 列出 BaseConfig 中所有需绑定环境变量的嵌套路径。
// 原因：viper.AutomaticEnv() + SetEnvKeyReplacer 仅对已注册（IsSet/AllKeys 可见）的 key
// 自动绑定 env var；对于嵌套路径（mysql.host 等）需显式 BindEnv 才能在 K8s ConfigMap/Secret
// 注入场景下正确解析。.env 文件存在时不受影响（viper.ReadInConfig 会注册所有 key），
// 关键场景是"仅 env var 无 .env"（K8s 部署）。
var baseConfigEnvBindings = []struct {
	key string
	env string
}{
	{"mysql.host", "MYSQL_HOST"},
	{"mysql.port", "MYSQL_PORT"},
	{"mysql.user", "MYSQL_USER"},
	{"mysql.password", "MYSQL_PASSWORD"},
	{"redis.addr", "REDIS_ADDR"},
	{"redis.password", "REDIS_PASSWORD"},
	{"redis.username", "REDIS_USERNAME"},
	{"kafka.brokers", "KAFKA_BROKERS"},
	{"jwt.secret", "JWT_SECRET"},
	{"s3.endpoint", "S3_ENDPOINT"},
	{"s3.public_endpoint", "S3_PUBLIC_ENDPOINT"},
	{"s3.region", "S3_REGION"},
	{"s3.access_key", "S3_ACCESS_KEY"},
	{"s3.secret_key", "S3_SECRET_KEY"},
	{"s3.bucket_prefix", "S3_BUCKET_PREFIX"},
	// MongoDB 唯一入口是 MONGO_URI（凭证与库名都在 URI 内，GC43 附表 213）：
	// 不设 MONGO_HOST / MONGO_PORT / MONGO_USER / MONGO_PASSWORD / MONGO_DATABASE，防第二事实源
	{"mongodb.uri", "MONGO_URI"},
}

// Load reads the .env file at path into viper's global configuration and binds
// the BaseConfig env vars so K8s ConfigMap/Secret injection works even without
// a .env file. It must be called once at startup; repeated calls overwrite
// previous state.
func Load(path string) error {
	viper.SetConfigFile(path)
	l := logger.L()
	if err := viper.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if errors.As(err, &notFound) || os.IsNotExist(err) {
			// 文件不存在属正常（K8s 仅靠环境变量），降级为 WARN
			l.Warn("config file not found, falling back to env/defaults", zap.String("path", path))
		} else {
			// 文件存在但解析失败（语法错误/无权限）必须 fail-fast，避免静默用错配置
			return fmt.Errorf("pkg/config: parse %s: %w", path, err)
		}
	} else {
		l.Info("config loaded", zap.String("path", path))
	}
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()
	// 显式绑定嵌套路径的 env var —— AutomaticEnv 不会自动递归下钻。
	for _, b := range baseConfigEnvBindings {
		_ = viper.BindEnv(b.key, b.env)
	}
	return nil
}

// Validate checks that all required config keys are set in viper.
// It returns nil if every key is present, or an error listing the missing keys.
func Validate(keys []string) error {
	var missing []string
	for _, k := range keys {
		if !viper.IsSet(k) {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing config keys: %v", missing)
	}
	return nil
}

// BaseConfig holds the shared configuration every service needs.
// 注：DB.Name 字段刻意省略 —— 各服务连不同 Database（user_db / product_db 等），
// K8s 通过 deployment env DB_NAME 逐服务注入；调用方用 viper.GetString("DB_NAME") 显式取。
type BaseConfig struct {
	DB    DBConfig    `mapstructure:"mysql"`
	Redis RedisConfig `mapstructure:"redis"`
	Kafka KafkaConfig `mapstructure:"kafka"`
	JWT   JWTConfig   `mapstructure:"jwt"`
	S3    S3Config    `mapstructure:"s3"`
	Mongo MongoConfig `mapstructure:"mongodb"`
}

// DBConfig holds the database connection settings.
// 不含 Name 字段，原因见 BaseConfig 注释。
type DBConfig struct {
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
}

// RedisConfig holds the Redis connection settings.
// Addr 为单值 "host:port"（GC43 附表规范名 REDIS_ADDR）；Password 为空时不发 AUTH
// （本地无 requirepass 可留空；生产按 GC41 设 requirepass + ACL 分账号）。
type RedisConfig struct {
	Addr     string `mapstructure:"addr"`
	Password string `mapstructure:"password"`
	// Username 为 ACL 分账号名（GC17 附表 B：user / ca / payment / product / sourcing /
	// order / gateway / notify）；为空表示用 default 账号（本地未启用 ACL 时的回退）。
	Username string `mapstructure:"username"`
}

// KafkaConfig holds the Kafka broker settings.
type KafkaConfig struct {
	Brokers string `mapstructure:"brokers"`
}

// JWTConfig holds the JWT signing settings.
type JWTConfig struct {
	Secret string `mapstructure:"secret"`
}

// S3Config holds the S3-compatible object storage settings.
// 类型名与字段名刻意保持存储中立（不叫 MinIOConfig）：MVP 自建 RustFS，二期迁云 OSS
// 时只改 S3_ENDPOINT 与凭证，本结构体与调用方代码均无需改动（方案 §13.13）。
type S3Config struct {
	Endpoint       string `mapstructure:"endpoint"`        // SDK 出站端点（GC47 双端点之一）
	PublicEndpoint string `mapstructure:"public_endpoint"` // 预签名 URL 的对外端点（GC47 双端点之二）
	Region         string `mapstructure:"region"`          // aws-sdk-go-v2 必填；RustFS 不校验取值
	AccessKey      string `mapstructure:"access_key"`
	SecretKey      string `mapstructure:"secret_key"`
	BucketPrefix   string `mapstructure:"bucket_prefix"`
}

// MongoConfig holds the MongoDB connection settings (notify-svc 专用)。
// 唯一来源是 MONGO_URI（GC43 附表 213）：凭证与库名都在 URI 内，
// 不另设 host/port/user/password/database 字段（防第二事实源）。
type MongoConfig struct {
	URI string `mapstructure:"uri"`
}

// UnmarshalBaseConfig unmarshals viper state into a BaseConfig.
func UnmarshalBaseConfig() (*BaseConfig, error) {
	var cfg BaseConfig
	if err := viper.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal base config: %w", err)
	}
	return &cfg, nil
}
