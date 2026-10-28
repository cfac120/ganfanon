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
	// DB 名经 DB_NAME 逐服务注入（键无 MYSQL_ 前缀）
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
	// MongoDB 唯一入口是 MONGO_URI（凭证与库名都在 URI 内）：
	// 不设 MONGO_HOST / MONGO_PORT / MONGO_USER / MONGO_PASSWORD / MONGO_DATABASE，防第二事实源
	{"mongodb.uri", "MONGO_URI"},
}

// bindMu 串行化对 viper 全局实例的一切写操作。viper 的 BindEnv / SetDefault /
// SetConfigFile / ReadInConfig 内部写 map 均无锁，并发调用
// 会触发 fatal error: concurrent map writes。本 mutex 在 viper 之上补一层串行化，
// 覆盖两个层次：
//   - 导出的 BindEnv：函数体整体串行化，故多个 goroutine 可并发调用；
//   - Load：全程持锁（清理 → SetConfigFile → ReadInConfig → 批量回填），使这三段
//     不被并发 BindEnv 穿插，避免 default 层残留另一份 .env 的回填值。
//
// 代价：Load 持锁期间含文件 IO（ReadInConfig）与 logger.L()，并发 BindEnv 会被阻塞到
// Load 结束——启动期单线程调用下无实际影响。若未来引入配置热重载，应改用 viper
// 实例级 API（per-instance Viper）而非继续扩大本锁。
var bindMu sync.Mutex

// Load reads the .env file at path into viper's global configuration and binds
// the BaseConfig env vars so K8s ConfigMap/Secret injection works even without
// a .env file. It must be called once at startup; repeated calls overwrite
// previous state.
//
// Prerequisite：pkg/logger 必须先于 Load 初始化（ST8 bootstrap 顺序 logger →
// config，以保留 Load 写出的 WARN/INFO；config loaded / config file not found）。
// 未初始化时 logger.L() 按 L13 panic——错序属装配错误，fail-fast 暴露，不静默丢日志。
func Load(path string) error {
	// 全程持锁：viper 的 SetConfigFile / ReadInConfig 与下面 18 次回填若与并发 BindEnv
	// 交错，default 层可能残留另一份 .env 的回填值（config 层与 default 层来自不同文件）。
	bindMu.Lock()
	defer bindMu.Unlock()

	// 重复调用：清掉上一轮**本函数**回填进 default 层的文件值，否则旧 .env 的嵌套键残留，
	// 与新文件缺键时读到陈旧值（与上方“repeated calls overwrite previous state”矛盾）。
	// 清理范围固定为 baseConfigEnvBindings——只有本函数会批量回填，且回填哪几个键完全
	// 由该表决定，故无需记账；导出的 BindEnv（服务侧专项键）回填的 default 值**不属于**
	// 本函数的清理范围，否则重复 Load 会静默清掉服务配置。
	for _, b := range baseConfigEnvBindings {
		viper.SetDefault(b.key, nil)
	}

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
		if err := bindEnvLocked(b.key, b.env); err != nil { // 已持锁，走私有版避免重复加锁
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
// 回填走 SetDefault：default 层低于 env 层，保持"环境变量覆盖 .env 文件值"语义；
// 空串视为未提供（缺失可由 Validate 判定）。
// 须在 Load 之后调用（依赖 .env 已由 ReadInConfig 读入）；服务侧 cmd/config.go 的
// 嵌套 key 绑定一并使用本函数。
//
// 并发安全：整个函数体经 bindMu 串行化，覆盖 viper.BindEnv / GetString / SetDefault
// **全部三步**（viper 自身写 map 无锁），故多个 goroutine 并发调用 config.BindEnv
// 不会触发 concurrent map writes，同 key 与异 key 均安全（Load 会整段持锁，见其注释）。
//
// 校验：key / envName 空串直接返回 error（fail-fast）。viper.BindEnv 只对零参调用
// 报错、两参（即使空串）静默绑定，不靠本层校验的话空串会被默默吞掉。
func BindEnv(key, envName string) error {
	if key == "" || envName == "" {
		return fmt.Errorf("pkg/config: BindEnv: key and envName must be non-empty (key=%q, env=%q)", key, envName)
	}

	bindMu.Lock()
	defer bindMu.Unlock()
	return bindEnvLocked(key, envName)
}

// bindEnvLocked 执行「os env 绑定 + .env 平键回填 default 层」两步。调用方必须已持有
// bindMu（导出的 BindEnv 与 Load 各自持锁后调用），故本函数自身不再加锁。
// 不记账回填键：清理「上一轮 Load 回填残留」的范围由 baseConfigEnvBindings 静态决定，
// 无需运行时记账（记账反而会让 Load 误清服务侧 BindEnv 的回填值）。
func bindEnvLocked(key, envName string) error {
	if err := viper.BindEnv(key, envName); err != nil {
		return err
	}
	if v := viper.GetString(envName); v != "" {
		viper.SetDefault(key, v)
	}
	return nil
}

// ValidationError 由 Validate 返回，包含全部缺失（或空串）的键清单。
// 结构化错误便于调用方 errors.As 提取后按 key 分组处置（日志/告警/自动补默认），
// 而不用从 error.Error() 文本里反向解析。
type ValidationError struct {
	Missing []string
}

// Error 实现 error 接口；输出文本格式为 "missing config keys: [k1 k2]"。
func (e *ValidationError) Error() string {
	return fmt.Sprintf("missing config keys: %v", e.Missing)
}

// Validate checks that all required config keys are set in viper AND non-empty.
// 返回 nil 当且仅当每个 key 都已设置且值非空串；否则返回 *ValidationError（包含
// 全部缺失或空串 key，以便调用方一次性看到所有问题）。
//
// "非空"校验：viper 默认 allowEmptyEnv=false 已使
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

// serviceRequiredKeys 是 GC43-B「各服务启动必需配置键」的唯一代码目录。
// 各服务 cmd/config.go 只按服务名取用，不得自行复制键清单。
var serviceRequiredKeys = map[string][]string{
	"gateway":      {"redis.addr", "jwt.secret"},
	"user-svc":     {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr", "jwt.secret", "kafka.brokers"},
	"product-svc":  {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr", "jwt.secret", "kafka.brokers", "s3.endpoint", "s3.access_key", "s3.secret_key"},
	"order-svc":    {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr", "jwt.secret", "kafka.brokers", "s3.endpoint", "s3.access_key", "s3.secret_key"},
	"sourcing-svc": {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr", "jwt.secret", "kafka.brokers"},
	"payment-svc":  {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr", "jwt.secret", "kafka.brokers"},
	"ca-svc":       {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr"},
	"notify-svc":   {"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name", "redis.addr", "jwt.secret", "kafka.brokers", "mongodb.uri"},
}

// RequiredKeys 返回某服务在 GC43-B 登记的必需键副本；未知服务返回错误。
func RequiredKeys(service string) ([]string, error) {
	keys, ok := serviceRequiredKeys[service]
	if !ok {
		return nil, fmt.Errorf("unknown service %q", service)
	}
	return append([]string(nil), keys...), nil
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
	// Name 为本服务连接的库名（DB_NAME 逐服务注入）。取值逐服务不同不影响共享承载——
	// 与 Host / Port 等同款：键统一、语义统一（本服务库名），仅值逐服务/逐环境不同；
	// 缺省回退（如本地裸跑）由各服务在 cmd/config.go 决定，不在本层设默认值。
	Name string `mapstructure:"name"`
}

// RedisConfig holds the Redis connection settings.
// Addr 为单值 "host:port"（规范名 REDIS_ADDR）；Password 为空时不发 AUTH
// （本地无 requirepass 可留空；生产设 requirepass + ACL 分账号）。
type RedisConfig struct {
	Addr     string `mapstructure:"addr"`
	Password string `mapstructure:"password"`
	// Username 为 ACL 分账号名；为空表示用 default 账号（本地未启用 ACL 时的回退）。
	Username string `mapstructure:"username"`
}

// KafkaConfig holds the Kafka broker settings.
type KafkaConfig struct {
	Brokers string `mapstructure:"brokers"`
}

// JWTConfig holds the JWT signing settings.
type JWTConfig struct {
	Secret string `mapstructure:"secret"`
	// SecretPrev 为轮换期保留的前驱密钥（JWT_SECRET_PREV，双密钥轮换：签发只用
	// Secret，验签先 Secret 后 SecretPrev，prev 保留 ≥15min）；空 = 无轮换进行中。
	SecretPrev string `mapstructure:"secret_prev"`
}

// S3Config holds the S3-compatible object storage settings.
// 类型名与字段名刻意保持存储中立（不叫 MinIOConfig）：MVP 自建 RustFS，二期迁云 OSS
// 时只改 S3_ENDPOINT 与凭证，本结构体与调用方代码均无需改动。
type S3Config struct {
	Endpoint       string `mapstructure:"endpoint"`        // SDK 出站端点（双端点之一）
	PublicEndpoint string `mapstructure:"public_endpoint"` // 预签名 URL 的对外端点（双端点之二）
	Region         string `mapstructure:"region"`          // aws-sdk-go-v2 必填；RustFS 不校验取值
	AccessKey      string `mapstructure:"access_key"`
	SecretKey      string `mapstructure:"secret_key"`
	BucketPrefix   string `mapstructure:"bucket_prefix"`
}

// MongoConfig holds the MongoDB connection settings (notify-svc 专用)。
// 唯一来源是 MONGO_URI：凭证与库名都在 URI 内，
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
