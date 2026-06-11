// Package outbox 提供通用 Outbox Worker 框架，供 order/product/user/sourcing
// 四个服务共用。各服务仅实现事件序列化接口和表名配置。
package outbox
