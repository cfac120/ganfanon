package main

import (
	"encoding/base64"
	"fmt"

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
	// ca-svc 专属键，不污染 pkg/config.BaseConfig。
	MasterKey []byte
}

// loadSvcConfig 读取服务专项 env：BindEnv 集中声明 + 端口缺省与 values.yaml
// 对齐（K8s 由 deployments.yaml 显式注入，缺省仅供本地裸跑）。
// DB 名取 BaseConfig 的 DB.Name（DB_NAME 逐服务注入）。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	_ = viper.BindEnv("http.port", "HTTP_PORT")
	_ = viper.BindEnv("metrics.port", "METRICS_PORT")
	_ = viper.BindEnv("ca.master_key", "CA_MASTER_KEY")
	viper.SetDefault("http.port", 8086)
	viper.SetDefault("metrics.port", 9086)

	masterKey, err := base64.StdEncoding.DecodeString(viper.GetString("ca.master_key"))
	if err != nil {
		return svcConfig{}, fmt.Errorf("decode CA_MASTER_KEY: %w", err)
	}

	dbName := base.DB.Name
	if dbName == "" {
		dbName = "ca_db" // 本地裸跑回退；K8s 不允许缺省（探针会因连错库失败）
	}
	return svcConfig{
		HTTPAddr:    fmt.Sprintf(":%d", viper.GetInt("http.port")),
		MetricsAddr: fmt.Sprintf(":%d", viper.GetInt("metrics.port")),
		DBName:      dbName,
		MasterKey:   masterKey,
	}, nil
}
