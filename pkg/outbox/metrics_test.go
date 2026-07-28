package outbox_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
)

func TestProducerMetrics_PublishedTotal(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewProducerMetrics(reg)
	m.PublishedTotal.WithLabelValues("order-events", "order.confirmed").Inc()
	assert.Equal(t, float64(1), testutil.ToFloat64(m.PublishedTotal))
}

func TestProducerMetrics_DeadLetterTotal(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewProducerMetrics(reg)
	m.DeadLetterTotal.WithLabelValues("order-events", "order.confirmed").Inc()
	assert.Equal(t, float64(1), testutil.ToFloat64(m.DeadLetterTotal))
}

func TestProducerMetrics_PublishErrorsTotal(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewProducerMetrics(reg)
	m.PublishErrorsTotal.WithLabelValues("order-events", "order.confirmed").Inc()
	m.PublishErrorsTotal.WithLabelValues("order-events", "order.cancelled").Inc()
	assert.Equal(t, float64(1), testutil.ToFloat64(m.PublishErrorsTotal.WithLabelValues("order-events", "order.confirmed")))
	assert.Equal(t, float64(1), testutil.ToFloat64(m.PublishErrorsTotal.WithLabelValues("order-events", "order.cancelled")))
}

func TestProducerMetrics_PendingCount(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewProducerMetrics(reg)
	m.PendingCount.WithLabelValues("order-events").Set(42)
	assert.Equal(t, float64(42), testutil.ToFloat64(m.PendingCount.WithLabelValues("order-events")))
}

func TestConsumerMetrics_KafkaDLQTotal(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewConsumerMetrics(reg)
	m.KafkaDLQTotal.WithLabelValues("order-consumer", "order-events").Inc()
	assert.Equal(t, float64(1), testutil.ToFloat64(m.KafkaDLQTotal.WithLabelValues("order-consumer", "order-events")))
}

func TestProducerMetrics_AllRegistered(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewProducerMetrics(reg)
	m.PublishedTotal.WithLabelValues("t", "e").Inc()
	m.PublishErrorsTotal.WithLabelValues("t", "e").Inc()
	m.DeadLetterTotal.WithLabelValues("t", "e").Inc()
	m.PollDurationSeconds.WithLabelValues("t").Observe(0.1)
	m.PendingCount.WithLabelValues("t").Set(0)

	mfs, err := reg.Gather()
	assert.NoError(t, err)
	names := make(map[string]bool)
	for _, mf := range mfs {
		names[mf.GetName()] = true
	}
	for _, name := range []string{
		"outbox_published_total", "outbox_publish_errors_total",
		"outbox_dead_letter_total", "outbox_poll_duration_seconds",
		"outbox_pending_count",
	} {
		assert.True(t, names[name], "metric %q should be registered", name)
	}
}

func TestConsumerMetrics_AllRegistered(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := outbox.NewConsumerMetrics(reg)
	m.KafkaDLQTotal.WithLabelValues("cg", "t").Inc()

	mfs, err := reg.Gather()
	assert.NoError(t, err)
	names := make(map[string]bool)
	for _, mf := range mfs {
		names[mf.GetName()] = true
	}
	assert.True(t, names["kafka_dlq_total"], "kafka_dlq_total should be registered")
}

func TestProducerMetrics_Reuse(t *testing.T) {
	reg := prometheus.NewRegistry()
	m1 := outbox.NewProducerMetrics(reg)
	m2 := outbox.NewProducerMetrics(reg)
	assert.Same(t, m1.PublishedTotal, m2.PublishedTotal)
	assert.Same(t, m1.PendingCount, m2.PendingCount)
}

func TestProducerMetrics_NilRegistry(t *testing.T) {
	m := outbox.NewProducerMetrics(nil)
	assert.NotNil(t, m.PublishedTotal)
	assert.NotNil(t, m.PendingCount)
}

func TestConsumerMetrics_NilRegistry(t *testing.T) {
	m := outbox.NewConsumerMetrics(nil)
	assert.NotNil(t, m.KafkaDLQTotal)
}
