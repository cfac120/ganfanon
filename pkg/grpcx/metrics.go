package grpcx

import "github.com/prometheus/client_golang/prometheus"

var CircuitBreakerState = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "grpc_circuit_breaker_state",
		Help: "Current state of the gRPC circuit breaker (0=inactive, 1=active). States: closed, open, half_open.",
	},
	[]string{"service", "state"},
)

var RetryAttemptsTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "grpc_retry_attempts_total",
		Help: "Total number of gRPC retry attempts made.",
	},
	[]string{"service", "method"},
)

func init() {
	for _, c := range []prometheus.Collector{CircuitBreakerState, RetryAttemptsTotal} {
		if err := prometheus.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
				panic("grpcx: failed to register metric: " + err.Error())
			}
		}
	}
}
