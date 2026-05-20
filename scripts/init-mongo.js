// CeramicTrade MongoDB 初始化
// MongoDB 容器首次启动时自动执行

db = db.getSiblingDB("notify_db");

db.createUser({
  user: "notify",
  pwd: "notify-dev",
  roles: [{ role: "readWrite", db: "notify_db" }],
});
