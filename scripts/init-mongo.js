// init-mongo.js — MongoDB 容器首次启动时的初始化脚本（按字典序执行）
// 专用于 notify-svc（唯一使用 MongoDB 的微服务，架构 §二 2.2）
// 涵盖需求 N16：聊天记录、站内消息、消息历史、Kafka 幂等、WebSocket 连接路由

// === 1. notify 数据库 — 应用用户 + 集合 + 索引 ===
db = db.getSiblingDB("notify_db");

// 应用专用用户（仅 notify_db 读写权限，遵循最小权限原则）
db.createUser({
  user: "notify",
  pwd: "notify-dev",
  roles: [{ role: "readWrite", db: "notify_db" }],
});

// N16: 聊天记录 — 客户-销售一对一消息 + 客户-客服消息
db.createCollection("chat_messages");
db.chat_messages.createIndex({ room_id: 1, created_at: 1 });   // 按房间查询历史
db.chat_messages.createIndex({ user_id: 1, created_at: -1 });  // 按用户查全部对话

// N16: 站内消息 — 系统通知、营销通知、订单状态通知等
db.createCollection("inbox_messages");
db.inbox_messages.createIndex({ user_id: 1, read: 1, created_at: -1 });  // 未读消息优先
db.inbox_messages.createIndex({ user_id: 1, created_at: -1 });            // 全量时间线

// N16: 消息历史 — 已读/已归档消息从 inbox 搬迁至此，保持 inbox 轻量
db.createCollection("message_archive");
db.message_archive.createIndex({ user_id: 1, created_at: -1 });

// N16: Kafka 消费端幂等去重表（与 MySQL processed_events 同语义，§十一 11.5）
db.createCollection("processed_events");
db.processed_events.createIndex({ event_id: 1 }, { unique: true });  // 唯一索引保证幂等
db.processed_events.createIndex({ processed_at: 1 });  // 按时间定期清理过期记录

// N16: WebSocket 连接表 — notify-svc 多副本路由辅助（§六）
db.createCollection("ws_sessions");
db.ws_sessions.createIndex({ user_id: 1, connected_at: -1 });
db.ws_sessions.createIndex({ ttl: 1 }, { expireAfterSeconds: 0 });  // TTL 索引自动清理过期连接
