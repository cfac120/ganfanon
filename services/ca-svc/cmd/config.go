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
	// ServiceName 服务名（SERVICE_NAME，GC43 主表「全部服务」）：logger 已要求该键才能
	// bootstrap，此处再经 config.BindEnv 取一份供 tracer 使用，不让 main 散落 os.Getenv（ST8）。
	ServiceName string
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

// caStartupTimeout 启动链（MySQL 连接 / InitCA）统一超时：
// 启动期依赖挂起时 fail-fast，而非无限卡在启动阶段等 K8s 探针兜底。
// 30s 覆盖首启 RSA 2048 密钥生成（秒级）与依赖连接握手；属启动期固定预算，
// 非 env 配置项（CT9 零新 env 口径）。
const caStartupTimeout = 30 * time.Second

// caSvcRequiredKeys 取 GC43-B 中央目录中 ca-svc 的必需键（C8：键清单的唯一代码
// 承载点是 pkg/config.serviceRequiredKeys，各服务不得自行硬编码一份；ca-svc
// 不校 jwt.secret——纯 gRPC 被调方，无验签消费点，GC43-B 同口径）。
func caSvcRequiredKeys() ([]string, error) {
	return config.RequiredKeys("ca-svc")
}

// loadSvcConfig 读取服务专项 env：BindEnv 集中声明 + 端口缺省与 values.yaml
// 对齐（K8s 由 deployments.yaml 显式注入，缺省仅供本地裸跑）。
// DB 名取 BaseConfig 的 DB.Name（DB_NAME 逐服务注入）。
// 注意全部服务专项键一律走 config.BindEnv（ST8）——viper.BindEnv 只覆盖 os env，
// 「仅 .env 文件」场景（本地裸跑）取不到值。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	requiredKeys, err := caSvcRequiredKeys()
	if err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: %w", err)
	}
	if err := config.Validate(requiredKeys); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: 必需配置校验失败: %w", err)
	}

	// N2：不再吞错。当前四处入参均为非空字面量，config.BindEnv 的空参守卫与
	// viper.BindEnv 均不会报错——本组检查是防御性 fail-fast（不新建可触发该路径的用例）。
	if err := config.BindEnv("http.port", "HTTP_PORT"); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: %w", err)
	}
	if err := config.BindEnv("metrics.port", "METRICS_PORT"); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: %w", err)
	}
	if err := config.BindEnv("service.name", "SERVICE_NAME"); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: %w", err)
	}
	if err := config.BindEnv("ca.master_key", "CA_MASTER_KEY"); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: %w", err)
	}
	if err := config.BindEnv("shutdown.grace", "SHUTDOWN_GRACE"); err != nil {
		return svcConfig{}, fmt.Errorf("ca-svc: %w", err)
	}
	viper.SetDefault("http.port", 8086)
	viper.SetDefault("metrics.port", 9086)

	// 服务名：logger bootstrap 已强制要求，此处防御性 fail-fast（避免 tracer 拿到空 service.name）。
	serviceName := viper.GetString("service.name")
	if serviceName == "" {
		return svcConfig{}, errors.New("SERVICE_NAME 未设置（GC43 主表；logger bootstrap 已要求该键）")
	}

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
		ServiceName:   serviceName,
		DBName:        dbName,
		MasterKey:     masterKey,
		ShutdownGrace: shutdownGrace,
	}, nil
}
