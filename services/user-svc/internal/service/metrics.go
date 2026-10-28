package service

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	// UserCACompensationFailureTotal 统计 CA 补偿吊销失败次数
	// （注册/补发路径写入失败后的补偿吊销；失败即产生孤儿证书——MVP 接受此残留、
	// 不引入清理任务，见 §4.1 进程崩溃边界）。ca-svc 指标注册同款模式。
	UserCACompensationFailureTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "user_ca_compensation_failure_total",
			Help: "Total times user-svc CA compensation revoke failed.",
		},
	)
)

func init() {
	if err := prometheus.Register(UserCACompensationFailureTotal); err != nil {
		regErr, ok := errors.AsType[prometheus.AlreadyRegisteredError](err)
		if !ok {
			panic("service: failed to register metric: " + err.Error())
		}
		existing, ok := regErr.ExistingCollector.(prometheus.Counter)
		if !ok {
			panic("service: existing user_ca_compensation_failure_total collector is not a Counter")
		}
		UserCACompensationFailureTotal = existing
	}
}
