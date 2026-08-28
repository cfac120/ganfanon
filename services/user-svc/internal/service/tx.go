// Package service 是 user-svc 的业务服务层（分层约定见 rbac.go 包注释）。
package service

import (
	"context"
	"database/sql"
)

// TxFunc 执行数据库事务（pkg/db.WithTx 的抽象），是 service 层编排事务的统一注入点。
//
// 装配（cmd/main.go）：每个需要事务的 service（AuthService 改密、RegisterService
// 注册 Saga、StaffService 员工编辑、CustomerService 改名等）传入同一闭包
// func(ctx, fn) { return db.WithTx(ctx, database, fn) }。
//
// 单测：注入假实现（fn(nil) 直接执行事务闭包）即可驱动编排逻辑，避免拖入真实 DB。
type TxFunc func(ctx context.Context, fn func(tx *sql.Tx) error) error
