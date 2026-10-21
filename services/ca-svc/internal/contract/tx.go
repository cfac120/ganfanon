package contract

import (
	"context"
	"database/sql"
)

// TxFunc 执行数据库事务（pkg/db.WithTx 的抽象，D8），是 service 层编排事务的统一注入点。
// 与 services/user-svc/internal/service/tx.go 同款：store 层不开事务，
// 签章的状态迁移与签名插入同事务（CT3）由 service 层经本注入点开启。
//
// 装配（cmd/main.go）：由 *sql.DB 构造闭包 func(ctx, fn) { return db.WithTx(ctx, database, fn) } 注入；
// 单测：注入假实现（fn(nil) 直接执行事务闭包）即可驱动编排逻辑，避免拖入真实 DB。
type TxFunc func(ctx context.Context, fn func(tx *sql.Tx) error) error
