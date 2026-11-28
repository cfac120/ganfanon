// Package outbox 提供 MySQL 和 Kafka 之间的事件可靠投递工具包。
//
// 本包涵盖两个方向：
//
//   - 发布端（Outbox Worker）—— 轮询 outbox 表、投递 Kafka、重试、死信。供 order-svc、
//     user-svc、sourcing-svc 共用。**product-svc / payment-svc 不使用
//     Outbox 发布端**，二者直接发布。
//   - 消费端（Inbox 幂等）—— processed_events 表去重 + 指数退避重试。供 order-svc、
//     sourcing-svc、product-svc 共用。消费端工具独立于 Worker，仅需消费幂等而不发布
//     Outbox 的服务（如 product-svc）可单独引入。
//
// notify-svc 使用 MongoDB，在自身 internal/ 中实现等效消费端幂等，不使用本包的
// Process / MySQL 消费框架；仅复用 NewConsumerMetrics 注册并递增 kafka_dlq_total
// 消费端指标（消费死信集合落盘成功后递增，GC52 / OB7）。
//
// 关键设计规则：
//
//   - 发布端：event_type 双轨制（PascalCase → dot.case），W3C trace context 注入
//   - 消费端：框架闭环入口 Process——processed_events.event_id 主键去重，
//     handler 逐次独立事务指数退避重试，耗尽写入 consumer_dead_letter 表 + WARN +
//     kafka_dlq_total 指标（死信落盘成功后递增）；DB 终态落盘后由框架
//     通过 ProcessParams.Commit 提交 offset（手动 commit 的框架实现）
//   - 指标命名：发布端指标带 outbox_ 前缀；kafka_dlq_total 为消费端指标，不带前缀
package outbox
