// Package service 承载跨域共享件（事务端口 / 时区）。
package service

import (
	"context"
	"database/sql"
)

// TxRunner 是事务执行端口（组件④ 自有；main 以 db.WithTx 实现，组件⑨ 注入）。
type TxRunner func(ctx context.Context, fn func(tx *sql.Tx) error) error
