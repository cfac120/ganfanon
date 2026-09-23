// Package config 提供统一的配置封装，基于 viper 实现 .env 文件与环境变量加载。
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// baseConfigEnvBindings 列出 BaseConfig 中所有需绑定环境变量的嵌套路径。
// 原因：viper.AutomaticEnv() + SetEnvKeyReplacer 仅对已注册（IsSet/AllKeys 可见）的 key
// 自动绑定 env var；对于嵌套路径（mysql.host 等）需显式绑定才能在 K8s ConfigMap/Secret
// 注入场景下正确解析。绑定统一走本包 BindEnv——同时把 .env 文件平键值回填到嵌套 key，
// 使"仅 .env 文件、无 os env"场景（本地裸跑）下 Unmarshal 同样可得值。
var baseConfigEnvBindings = []struct {
	key string
	env string
}{
	{"mysql.host", "MYSQL_HOST"},
	{"mysql.port", "MYSQL_PORT"},
	{"mysql.user", "MYSQL_USER"},
	{"mysql.password", "MYSQL_PASSWORD"},
	// DB 名经 DB_NAME 逐服务注入（GC43 附表 216；键无 MYSQL_ 前缀，同表登记）
	{"mysql.name", "DB_NAME"},
	{"redis.addr", "REDIS_ADDR"},
	{"redis.password", "REDIS_PASSWORD"},
	{"redis.username", "REDIS_USERNAME"},
	{"kafka.brokers", "KAFKA_BROKERS"},
	{"jwt.secret", "JWT_SECRET"},
	{"jwt.secret_prev", "JWT_SECRET_PREV"},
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

// bindMu 串行化 BindEnv 与 Load 的回填清理段。保护两层状态：
//  1. 包级 backfilledKeys map（本包自有）；
//  2. viper 全局实例的 env 绑定表与 default 层——viper.BindEnv / SetDefault 内部
//     写 map 无锁（v1.21.0 viper.go:1123），并发调用会触发 fatal error:
//     concurrent map writes。本 mutex 在 viper 之上补一层串行化，使导出的
//     config.BindEnv 可被并发调用（即使当前服务都只在启动期单线程调）。
//
// 注意：viper 的其他写操作（Set / SetConfigFile / ReadInConfig 等）不在本 mutex
// 保护范围内；Load 文档已声明“must be called once at startup”，不期望与 BindEnv
// 并发。若未来引入配置热重载，需把锁范围扩大到整个 Load 或换用 viper 实例级 API。
var (
	bindMu         sync.Mutex
	backfilledKeys = make(map[string]struct{})
)

// Load reads the .env file at path into viper's global configuration and binds
// the BaseConfig env vars so K8s ConfigMap/Secret injection works even without
// a .env file. It must be called once at startup; repeated calls overwrite
// previous state.
//
// Prerequisite: pkg/logger must be initialized (via logger.New / MustNew /
// NewFromEnv) before calling Load — Load 内部调 logger.L() 写 WARN/INFO（config
// loaded / config file not found），未初始化则 panic（ST8 bootstrap 顺序 logger → config）。
func Load(path string) error {
	// 重复调用：先清掉上一轮回填 default 的文件值，否则旧 .env 的嵌套键残留，
	// 与新文件缺键时读到陈旧值（与上方“repeated calls overwrite previous state”矛盾）。
	bindMu.Lock()
	for k := range backfilledKeys {
		viper.SetDefault(k, nil)
	}
	clear(backfilledKeys)
	bindMu.Unlock()

	viper.SetConfigFile(path)
	l := logger.L()
	if err := viper.ReadInConfig(); err != nil {
		if _, ok := errors.AsType[viper.ConfigFileNotFoundError](err); ok || os.IsNotExist(err) {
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
	// 显式绑定嵌套路径的 env var —— AutomaticEnv 不会自动递归下钻；
	// BindEnv 同时把 .env 文件平键值回填到嵌套 key（见其注释）。
	// 绑定失败 fail-fast：当前列表均为硬编码非空，若未来新增项手误写空串，
	// 静默吞错会造成对应键运行期默默缺失。
	for _, b := range baseConfigEnvBindings {
		if err := BindEnv(b.key, b.env); err != nil {
			return fmt.Errorf("pkg/config: bind %s -> %s: %w", b.key, b.env, err)
		}
	}
	return nil
}

// MustLoad 为 Load 的 panic-on-error 便捷入口，与 pkg/logger.MustNew / MustNewFromEnv
// 风格对齐：启动期配置加载失败已无优雅降级手段（无 config 就无法组装下游），
// panic 使堆栈直接暴露根因，避免调用方重复三行样板。
func MustLoad(path string) {
	if err := Load(path); err != nil {
		panic(fmt.Sprintf("pkg/config: load %s: %v", path, err))
	}
}

// BindEnv 为嵌套 key 提供双来源 env 绑定：os 环境变量（viper.BindEnv）与 .env 文件平键
// （读取文件值回填 default 层）。原因：viper 读到 .env 后，平键（如 MYSQL_HOST）只以平键
// 形式存在于 config 层，嵌套路径（mysql.host）取不到——仅 os env 注入（compose env_file /
// K8s Secret）能命中；回填后“仅 .env 文件”场景（本地裸跑）下 Unmarshal/Get 同样可得值。
// 回填走 SetDefault：default 层低于 env 层，保持“环境变量覆盖 .env 文件值”（C3）语义；
// 空串视为未提供（与 GC43「空串=未设置」一致，缺失可由 Validate 判定）。
// 须在 Load 之后调用（依赖 .env 已由 ReadInConfig 读入）；服务侧 cmd/config.go 的
// 嵌套 key 绑定一并使用本函数（§八 ST8）。
//
// 并发安全：整个函数体经 bindMu 串行化，同时保护 backfilledKeys 与 viper 内部的
// env 绑定表 / default 层（viper.BindEnv / SetDefault 自身无锁）。多个 goroutine
// 并发调用 config.BindEnv 不会触发 concurrent map writes。
//
// 校验：key / envName 空串直接返回 error（fail-fast）。viper.BindEnv 只对零参调用
// 报错、两参（即使空串）静默绑定，不靠本层校验的话空串会被默默吞掉。
func BindEnv(key, envName string) error {
	if key == "" || envName == "" {
		return fmt.Errorf("pkg/config: BindEnv: key and envName must be non-empty (key=%q, env=%q)", key, envName)
	}

	bindMu.Lock()
	defer bindMu.Unlock()

	if err := viper.BindEnv(key, envName); err != nil {
		return err
	}
	if v := viper.GetString(envName); v != "" {
		viper.SetDefault(key, v)
		backfilledKeys[key] = struct{}{}
	}
	return nil
}

// ValidationError 由 Validate 返回，包含全部缺失（或空串）的键清单。
// 结构化错误便于调用方 errors.As 提取后按 key 分组处置（日志/告警/自动补默认），
// 而不用从 error.Error() 文本里反向解析。Error() 输出格式与旧版一致，已有
// assert.Contains(err.Error(), "mysql.port") 类断言不需适配。
type ValidationError struct {
	Missing []string
}

// Error 实现 error 接口；文本格式保持与旧实现一致（"missing config keys: [k1 k2]"）。
func (e *ValidationError) Error() string {
	return fmt.Sprintf("missing config keys: %v", e.Missing)
}

// Validate checks that all required config keys are set in viper AND non-empty.
// 返回 nil 当且仅当每个 key 都已设置且值非空串；否则返回 *ValidationError（包含
// 全部缺失或空串 key，以便调用方一次性看到所有问题）。
//
// “非空”校验（C8「空串即缺失」的兜底扩展）：viper 默认 allowEmptyEnv=false 已使
// env 层空串 IsSet=false；但 .env 文件层（config 层）的空串 IsSet=true，仅靠
// IsSet 无法拦截 `MYSQL_HOST=` 之类静默放行。这里额外拉 viper.GetString 判空，
// 使“空串即缺失”在所有层统一生效（不区分 env / file / default）。
func Validate(keys []string) error {
	var missing []string
	for _, k := range keys {
		if !viper.IsSet(k) {
			missing = append(missing, k)
			continue
		}
		if viper.GetString(k) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return &ValidationError{Missing: missing}
	}
	return nil
}

// BaseConfig holds the shared configuration every service needs.
type BaseConfig struct {
	DB    DBConfig    `mapstructure:"mysql"`
	Redis RedisConfig `mapstructure:"redis"`
	Kafka KafkaConfig `mapstructure:"kafka"`
	JWT   JWTConfig   `mapstructure:"jwt"`
	S3    S3Config    `mapstructure:"s3"`
	Mongo MongoConfig `mapstructure:"mongodb"`
}

// DBConfig holds the database connection settings.
type DBConfig struct {
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	// Name 为本服务连接的库名（DB_NAME 逐服务注入，GC43 附表 216：user_db / product_db /
	// order_db / sourcing_db / payment_db / ca_db）。取值逐服务不同不影响共享承载——
	// 与 Host / Port 等同款：键统一、语义统一（本服务库名），仅值逐服务/逐环境不同；
	// 缺省回退（如本地裸跑）由各服务在 cmd/config.go 决定，不在本层设默认值。
	Name string `mapstructure:"name"`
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
	// SecretPrev 为轮换期保留的前驱密钥（JWT_SECRET_PREV，J12 双密钥轮换：签发只用
	// Secret，验签先 Secret 后 SecretPrev，prev 保留 ≥15min）；空 = 无轮换进行中。
	SecretPrev string `mapstructure:"secret_prev"`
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
