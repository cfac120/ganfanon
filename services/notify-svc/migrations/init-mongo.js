// init-mongo.js — MongoDB 容器首次启动初始化（notify_db 用户 / 集合 / 索引）
//
// ⚠️ 单一事实源（INF4）：scripts/init-mongo.js 为权威源；services/notify-svc/migrations/init-mongo.js（ST1）
//    与 helm 内嵌副本 infra-initdb-configmaps.yaml 的 init-mongo.js 块均须同步（三份；CI2 门禁 scripts↔service 漂移）。
// 口径来源（requirements/4.8-notify-svc.md）：
//   N16 — 三套集合（**集合名以 N16 为唯一源**）：messages / conversations / notifications
//   N17 — 索引清单（含 N32 的 inbox 幂等唯一索引、inbox 游标排序与类型筛选索引、
//         processed_events 7 天 TTL（OB7③）、消费死信集合 consumer_dead_letter 索引）
//   N26 — 聊天记录时间字段为 sent_at（TTL 建在该字段，非 created_at）
//   N35 — inbox 与聊天记录均 TTL 180 天（由 MongoDB TTL 索引自动清理）
//   N37 — processed_events（event_id 唯一索引）
//   N42 — 会话元数据（**不设 TTL**：消息清理后会话仍需在列表可见）
// 已废弃集合（本脚本不再创建，亦不做 drop 以免误删历史数据）：
//   chat_messages → messages ／ inbox_messages → notifications ／ message_archive（N16 无此集合）
//   ws_sessions（已废弃：WS 连接表为进程内状态 + Redis Pub/Sub 路由（N4），不落 MongoDB）
// 说明：集合由 createIndex 隐式创建，故本脚本可重复执行；账号已存在时不重建。
//   迁移 Job 以应用账号执行时设 MONGO_SKIP_USER_INIT=1，只建索引。
//   消费死信集合 consumer_dead_letter（MongoDB 等效，N16 / N37 / OR20 ④）由本脚本预建索引（同其余集合，非惰性创建）。

// 应用账号与库名经容器 env 注入（compose 的 MONGO_USER / MONGO_PASSWORD / MONGO_DATABASE、
// helm StatefulSet 的同名 env），与根 .env / values 单一来源联动；缺省回退 dev 值
const APP_DB = process.env.MONGO_DATABASE || "notify_db";
const APP_USER = process.env.MONGO_USER || "notify";
const APP_PASSWORD = process.env.MONGO_PASSWORD || "notify-dev";
const TTL_180_DAYS = 15552000;
const TTL_7_DAYS = 604800;

db = db.getSiblingDB(APP_DB);

// === 1. 应用账号（GC41：MongoDB 用应用账号、禁 root 远程） ===
if (process.env.MONGO_SKIP_USER_INIT !== "1") {
  const existingUser = db.getUser(APP_USER);
  if (!existingUser) {
    db.createUser({
      user: APP_USER,
      pwd: APP_PASSWORD,
      roles: [{ role: "readWrite", db: APP_DB }],
    });
  }
}

// === 2. messages — 聊天记录（N16 / N26；会话维度 conversation_id + seq） ===
db.messages.createIndex({ conversation_id: 1, seq: 1 });                                 // N17：按会话取增量（WS 补投 N24）
db.messages.createIndex({ conversation_id: 1, client_msg_id: 1 }, { unique: true });     // N17：client_msg_id 去重
db.messages.createIndex({ sent_at: 1 }, { expireAfterSeconds: TTL_180_DAYS });               // N35：TTL 180 天（N26 时间字段 sent_at）

// === 3. notifications — 站内消息 / inbox（N16 / N32） ===
db.notifications.createIndex({ user_id: 1, read: 1, created_at: -1 });                   // N17：未读数
db.notifications.createIndex({ user_id: 1, created_at: -1, _id: 1 });                    // N17：inbox 列表游标排序（N34，不带 read 过滤）
db.notifications.createIndex({ user_id: 1, type: 1, created_at: -1 });                   // N17：按类型 / 时间筛选（N32 / AD71）
db.notifications.createIndex({ event_id: 1, target_user_id: 1 }, { unique: true });      // N32 幂等键——漏建则 Kafka 重复消费产生重复站内消息
db.notifications.createIndex({ created_at: 1 }, { expireAfterSeconds: TTL_180_DAYS });       // N35：TTL 180 天

// === 4. conversations — 会话元数据（N16 / N42；不设 TTL） ===
db.conversations.createIndex({ customer_id: 1 }, { unique: true });                      // N17：一客一会话（并发创建冲突转读）
db.conversations.createIndex({ "participants.user_id": 1, last_message_at: -1 });        // N17：会话列表按参与者

// === 5. processed_events — Kafka 消费端幂等（N16 / N37） ===
db.processed_events.createIndex({ event_id: 1 }, { unique: true });                      // N37
db.processed_events.createIndex({ processed_at: 1 }, { expireAfterSeconds: TTL_7_DAYS });    // OB7③：TTL 7 天（与 180 天 TTL 分列）

// === 6. consumer_dead_letter — 消费死信（MongoDB 等效 consumer_dead_letter，N16 / N37 / OR20 ④） ===
db.consumer_dead_letter.createIndex({ event_id: 1 }, { unique: true });                  // OB7：重投按 event_id 幂等容忍、不新增行
db.consumer_dead_letter.createIndex({ created_at: 1 });                                  // N17：死信列表游标排序（§9.5）
db.consumer_dead_letter.createIndex({ consumer_group: 1, created_at: 1 });               // N17：按消费组筛选（OR20 ④）
