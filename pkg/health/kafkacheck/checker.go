// Package kafkacheck provides the Kafka health checker separately from pkg/health.
//
// Kafka is not a dependency of every service using pkg/health (for example ca-svc
// must not carry a Kafka client). Keeping the Sarama types in this subpackage
// prevents those services from compiling Sarama into their binaries.
package kafkacheck

import (
	"context"
	"fmt"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/health"
)

// Client 窄接口：仅暴露 Brokers() 方法用于检查 broker 连接状态。
// sarama.Client 自动满足此接口，无需额外适配器。
type Client interface {
	Brokers() []*sarama.Broker
}

// checker Kafka 健康检查器。通过 Brokers() 获取 broker 列表，
// 检查至少有一个 broker 处于已连接状态。
type checker struct{ client Client }

// Check 遍历 Kafka broker 列表，检查至少有一个 broker 处于已连接状态。
// 全部未连接时保留首个 broker 的底层错误（sarama Broker.Connected 的 connErr，
// 含 dial 失败原因），避免只报 "no connected brokers" 而丢失排障根因。
func (c *checker) Check(ctx context.Context) error {
	brokers := c.client.Brokers()
	if len(brokers) == 0 {
		return fmt.Errorf("kafka: no brokers")
	}
	var firstErr error
	for _, b := range brokers {
		ok, err := b.Connected()
		if ok {
			return nil
		}
		if firstErr == nil && err != nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return fmt.Errorf("kafka: no connected brokers: %w", firstErr)
	}
	return fmt.Errorf("kafka: no connected brokers")
}

// Name 返回依赖标识名称 "kafka"。
func (c *checker) Name() string { return "kafka" }

// NewChecker 创建 Kafka 健康检查器。client 通常为 sarama.Client 实例。
// 传 nil 的后果同 health.NewMySQLChecker：Brokers() 的 nil 解引用 panic 被
// health.checkWithRecover 收敛为「kafka: panic: …」并置 NOT_SERVING。
func NewChecker(client Client) health.NamedChecker {
	return &checker{client: client}
}
