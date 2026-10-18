package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
)

// svcConfig ca-svc 特有配置（BaseConfig 已覆盖 DB/Redis 公共项，本结构收敛
// 服务专项——配置项集中声明，不允许多处散落 viper.GetString，服务模板约定
// 见需求文档 §八 ST8）。
type svcConfig struct {
	HTTPAddr    string // gRPC 监听地址（helm 统一以 HTTP_PORT 键注入端口，纯 gRPC 服务同键）
	MetricsAddr string // /metrics 监听地址
	DBName      string
	// MasterKey CA 根证书私钥加密主密钥（AES-256-GCM 32 字节，env 为 base64 编码；
	// 此处存解码后字节）。缺失/非法 fail-fast：无主密钥无法解密已持久化的根证书。
	// ca-svc 专属键，不承载于 pkg/config.BaseConfig（C8：由 loadSvcConfig 自校验）。
	MasterKey []byte
	// ShutdownGrace 优雅停机排空预算（GC53 ②；SHUTDOWN_GRACE 注入，缺省 25s / GC43）
	ShutdownGrace time.Duration
}

// caMasterKeyBytes 是 AES-256-GCM 要求的密钥字节数。
const caMasterKeyBytes = 32

// caSvcRequiredKeys 是 C8 校验清单中属于 ca-svc 的子集（ca-svc = 6 个持库服务之一
// + 8 个用 Redis 服务之一；**不接 Kafka**（GC43：ca-svc 与 gateway 不接）、不持 Mongo / S3；
// **不校 jwt.secret**——纯 gRPC 被调方，身份仅 §2.5 `x-caller-service` 声明式白名单（CA8），
// 本服务无任何验签消费点，强制注入即违 C11「注入而不消费即视为缺陷」，GC43-B 同口径）。
// 键名口径以需求 §3.2 C8 为唯一事实源。
func caSvcRequiredKeys() []string {
	return []string{
		"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name",
		"redis.addr",
	}
}

// loadSvcConfig 读取服务专项 env：BindEnv 集中声明 + 端口缺省与 values.yaml
// 对齐（K8s 由 deployments.yaml 显式注入，缺省仅供本地裸跑）。
// DB 名取 BaseConfig 的 DB.Name（DB_NAME 逐服务注入）。
// 注意全部服务专项键一律走 config.BindEnv（ST8）——viper.BindEnv 只覆盖 os env，
// 「仅 .env 文件」场景（本地裸跑）取不到值。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	if err := config.Validate(caSvcRequiredKeys()); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: 必需配置校验失败: %w", err)
	}

	_ = config.BindEnv("http.port", "HTTP_PORT")
	_ = config.BindEnv("metrics.port", "METRICS_PORT")
	_ = config.BindEnv("ca.master_key", "CA_MASTER_KEY")
	_ = config.BindEnv("shutdown.grace", "SHUTDOWN_GRACE")
	viper.SetDefault("http.port", 8086)
	viper.SetDefault("metrics.port", 9086)

	// GC43 标 CA_MASTER_KEY 必填、C8 明令「空值不得经 base64 解码等步骤静默放行」：
	// DecodeString("") 返回 ([]byte{}, nil)——空串解码**成功**，故必须先判空再解码，
	// 并校验解码后长度（AES-256-GCM 固定 32 字节）。
	rawMasterKey := viper.GetString("ca.master_key")
	if rawMasterKey == "" {
		return svcConfig{}, errors.New("CA_MASTER_KEY 未设置（GC43 必填；C8 缺失即 fail-fast）")
	}
	masterKey, err := base64.StdEncoding.DecodeString(rawMasterKey)
	if err != nil {
		return svcConfig{}, fmt.Errorf("decode CA_MASTER_KEY: %w", err)
	}
	if len(masterKey) != caMasterKeyBytes {
		return svcConfig{}, fmt.Errorf("CA_MASTER_KEY 长度非法：got %d bytes, want %d（AES-256-GCM）",
			len(masterKey), caMasterKeyBytes)
	}

	shutdownGrace := viper.GetDuration("shutdown.grace")
	if shutdownGrace <= 0 {
		shutdownGrace = 25 * time.Second // GC43 / GC53 登记缺省
	}

	dbName := base.DB.Name
	if dbName == "" {
		dbName = "ca_db" // 本地裸跑回退；K8s 不允许缺省（探针会因连错库失败）
	}
	return svcConfig{
		HTTPAddr:      fmt.Sprintf(":%d", viper.GetInt("http.port")),
		MetricsAddr:   fmt.Sprintf(":%d", viper.GetInt("metrics.port")),
		DBName:        dbName,
		MasterKey:     masterKey,
		ShutdownGrace: shutdownGrace,
	}, nil
}
