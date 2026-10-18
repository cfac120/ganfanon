package outbox

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

// ProducerMetrics 包含 Outbox Worker（发布端）的所有 Prometheus 指标。
// 通过 NewProducerMetrics 创建。
type ProducerMetrics struct {
	PublishedTotal        *prometheus.CounterVec
	PublishErrorsTotal    *prometheus.CounterVec
	DeadLetterTotal       *prometheus.CounterVec
	DeadLetterErrorsTotal *prometheus.CounterVec
	PollDurationSeconds   *prometheus.HistogramVec
	PendingCount          *prometheus.GaugeVec
}

// ConsumerMetrics 包含 Kafka 消费端重试耗尽的 Prometheus 指标。
// 通过 NewConsumerMetrics 创建，消费端无需创建完整的 ProducerMetrics。
//
// kafka_dlq_total 为消费端指标，命名不带 outbox_ 前缀。
type ConsumerMetrics struct {
	KafkaDLQTotal *prometheus.CounterVec
}

// NewProducerMetrics 创建并注册所有发布端指标。
// reg 为 nil 时使用 prometheus.DefaultRegisterer。
func NewProducerMetrics(reg prometheus.Registerer) *ProducerMetrics {
	if reg == nil {
		reg = prometheus.DefaultRegisterer
	}
	m := &ProducerMetrics{}

	m.PublishedTotal = mustRegisterCounterVec(reg, prometheus.CounterOpts{
		Name: "outbox_published_total",
		Help: "Total number of events successfully published to Kafka",
	}, []string{"topic", "event_type"})

	m.PublishErrorsTotal = mustRegisterCounterVec(reg, prometheus.CounterOpts{
		Name: "outbox_publish_errors_total",
		Help: "Total number of failed publish attempts",
	}, []string{"topic", "event_type"})

	m.DeadLetterTotal = mustRegisterCounterVec(reg, prometheus.CounterOpts{
		Name: "outbox_dead_letter_total",
		Help: "Total number of events moved to producer dead letter table after exhausting retries",
	}, []string{"topic", "event_type"})

	m.DeadLetterErrorsTotal = mustRegisterCounterVec(reg, prometheus.CounterOpts{
		Name: "outbox_dead_letter_errors_total",
		Help: "Total number of failed attempts to move events to producer dead letter table",
	}, []string{"topic", "event_type"})

	m.PollDurationSeconds = mustRegisterHistogramVec(reg, prometheus.HistogramOpts{
		Name:    "outbox_poll_duration_seconds",
		Help:    "Latency histogram of outbox poll operations in seconds",
		Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5},
	}, []string{"topic"})

	m.PendingCount = mustRegisterGaugeVec(reg, prometheus.GaugeOpts{
		Name: "outbox_pending_count",
		Help: "Number of events pending publish",
	}, []string{"topic"})

	return m
}

// NewConsumerMetrics 创建并注册消费端重试耗尽指标。
// 消费端仅需此结构体，无需依赖 ProducerMetrics。
// reg 为 nil 时使用 prometheus.DefaultRegisterer。
func NewConsumerMetrics(reg prometheus.Registerer) *ConsumerMetrics {
	if reg == nil {
		reg = prometheus.DefaultRegisterer
	}
	return &ConsumerMetrics{
		KafkaDLQTotal: mustRegisterCounterVec(reg, prometheus.CounterOpts{
			Name: "kafka_dlq_total",
			Help: "Total number of events exhausted consumer retries and moved to consumer dead letter table",
		}, []string{"consumer_group", "topic"}),
	}
}

// mustRegisterCounterVec 注册 CounterVec，已注册时复用已有 collector。
func mustRegisterCounterVec(reg prometheus.Registerer, opts prometheus.CounterOpts, labelNames []string) *prometheus.CounterVec {
	cv := prometheus.NewCounterVec(opts, labelNames)
	if err := reg.Register(cv); err != nil {
		if are, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); ok {
			existing, ok := are.ExistingCollector.(*prometheus.CounterVec)
			if !ok {
				panic("outbox: metric " + opts.Name + " already registered with a different collector type")
			}
			return existing
		}
		panic("outbox: failed to register metric " + opts.Name + ": " + err.Error())
	}
	return cv
}

// mustRegisterHistogramVec 注册 HistogramVec，已注册时复用已有 collector。
func mustRegisterHistogramVec(reg prometheus.Registerer, opts prometheus.HistogramOpts, labelNames []string) *prometheus.HistogramVec {
	hv := prometheus.NewHistogramVec(opts, labelNames)
	if err := reg.Register(hv); err != nil {
		if are, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); ok {
			existing, ok := are.ExistingCollector.(*prometheus.HistogramVec)
			if !ok {
				panic("outbox: metric " + opts.Name + " already registered with a different collector type")
			}
			return existing
		}
		panic("outbox: failed to register metric " + opts.Name + ": " + err.Error())
	}
	return hv
}

// mustRegisterGaugeVec 注册 GaugeVec，已注册时复用已有 collector。
func mustRegisterGaugeVec(reg prometheus.Registerer, opts prometheus.GaugeOpts, labelNames []string) *prometheus.GaugeVec {
	gv := prometheus.NewGaugeVec(opts, labelNames)
	if err := reg.Register(gv); err != nil {
		if are, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); ok {
			existing, ok := are.ExistingCollector.(*prometheus.GaugeVec)
			if !ok {
				panic("outbox: metric " + opts.Name + " already registered with a different collector type")
			}
			return existing
		}
		panic("outbox: failed to register metric " + opts.Name + ": " + err.Error())
	}
	return gv
}
