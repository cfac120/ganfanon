// Package outbox 提供 MySQL 和 Kafka 之间的事件可靠投递工具包。
//
// 本包涵盖两个方向：
//
//   - 发布端（Outbox Worker）—— 轮询 outbox 表、投递 Kafka、重试、死信。供 order-svc、
//     product-svc、user-svc、sourcing-svc 共用。
//   - 消费端（Inbox 幂等）—— processed_events 表去重 + 指数退避重试。供 order-svc、
//     sourcing-svc、coupon-svc、review-svc 共用。消费端工具独立于 Worker，不发布 Outbox
//     的服务（coupon-svc、review-svc）可单独引入。
//
// notify-svc 使用 MongoDB，在自身 internal/ 中实现等效消费端幂等，不使用本包。
//
// 关键设计规则：
//
//   - 发布端：event_type 双轨制（PascalCase → dot.case），W3C trace context 注入
//   - 消费端：processed_events.event_id 唯一索引去重，重试耗尽写入 consumer_dead_letter
//     表 + WARN + kafka_dlq_total 指标
//   - 指标命名：发布端指标带 outbox_ 前缀；kafka_dlq_total 为消费端指标，不带前缀
package outbox
