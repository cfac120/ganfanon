package service

import "github.com/prometheus/client_golang/prometheus"

var (
	// UserCACompensationFailureTotal 统计 CA 补偿吊销失败次数
	// （注册/补发路径写入失败后的补偿吊销；失败即产生孤儿证书，二期定时清理，
	// requirements.md §4.1 崩溃边界）。ca-svc 指标注册同款模式。
	UserCACompensationFailureTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "user_ca_compensation_failure_total",
			Help: "Total times user-svc CA compensation revoke failed.",
		},
	)
)

func init() {
	if err := prometheus.Register(UserCACompensationFailureTotal); err != nil {
		if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
			panic("service: failed to register metric: " + err.Error())
		}
	}
}
