package main

import (
	"fmt"

	"github.com/spf13/viper"
)

// svcConfig user-svc 特有配置（BaseConfig 已覆盖 DB/Redis/JWT/Kafka 公共项，
// 本结构收敛服务专项——配置项集中声明，不允许多处散落 viper.GetString，
// 服务模板约定见 docs/service-template.md）。
type svcConfig struct {
	CAAddress    string
	SMTPHost     string
	SMTPPort     string
	SMTPFrom     string
	SMTPUsername string
	SMTPPassword string
	HTTPAddr     string
	MetricsAddr  string
	DBName       string
}

// loadSvcConfig 读取服务专项 env：BindEnv 集中声明 + 端口缺省。
// DB 名经 DB_NAME env 逐服务注入（deployments.yaml 下发），本地裸跑回退 user_db。
func loadSvcConfig() svcConfig {
	_ = viper.BindEnv("ca.address", "CA_ADDRESS")
	_ = viper.BindEnv("smtp.host", "SMTP_HOST")
	_ = viper.BindEnv("smtp.port", "SMTP_PORT")
	_ = viper.BindEnv("smtp.username", "SMTP_USERNAME")
	_ = viper.BindEnv("smtp.password", "SMTP_PASSWORD")
	_ = viper.BindEnv("smtp.from", "SMTP_FROM")
	_ = viper.BindEnv("http.port", "HTTP_PORT")
	_ = viper.BindEnv("metrics.port", "METRICS_PORT")
	viper.SetDefault("http.port", 8081)
	viper.SetDefault("metrics.port", 9081)

	dbName := viper.GetString("DB_NAME")
	if dbName == "" {
		dbName = "user_db"
	}
	return svcConfig{
		CAAddress:    viper.GetString("ca.address"),
		SMTPHost:     viper.GetString("smtp.host"),
		SMTPPort:     viper.GetString("smtp.port"),
		SMTPFrom:     viper.GetString("smtp.from"),
		SMTPUsername: viper.GetString("smtp.username"),
		SMTPPassword: viper.GetString("smtp.password"),
		HTTPAddr:     fmt.Sprintf(":%d", viper.GetInt("http.port")),
		MetricsAddr:  fmt.Sprintf(":%d", viper.GetInt("metrics.port")),
		DBName:       dbName,
	}
}
