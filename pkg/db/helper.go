// Package db 提供 database/sql 轻量封装（列名映射、Scan 辅助）。
//
// 包含以下辅助函数：
// - Paginate: 分页参数标准化
// - InClause: 构建安全的 SQL IN 子句
// - UpdateWithVersion: 带乐观锁的更新
// - WithTx: 事务处理包装器
package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// Paginate 标准化分页参数，返回 limit 和 offset。
//
// 默认值：pageSize≤0 时设为 20，page==0 时设为 1。
// page<0 返回错误；pageSize 最大为 100，超过返回错误（GC23）。
func Paginate(page, pageSize int) (limit, offset int, err error) {
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		return 0, 0, fmt.Errorf("page_size exceeds max 100")
	}
	if page < 0 {
		return 0, 0, fmt.Errorf("page must not be negative")
	}
	if page == 0 {
		page = 1
	}
	offset = (page - 1) * pageSize
	limit = pageSize
	return
}

// InClause 从列名和值列表构建参数化的 SQL IN 子句。
//
// 调用者负责添加 WHERE/AND/OR 前缀。
//
// 示例：
//
//	query, args, _ := db.InClause("status", []any{"active", "pending"})
//	// query = "status IN (?,?)", args = ["active", "pending"]
func InClause(column string, values []any) (string, []any, error) {
	if column == "" || len(values) == 0 {
		return "", nil, fmt.Errorf("pkg/db: InClause: column/values must not be empty")
	}
	if !ValidTableName.MatchString(column) {
		return "", nil, fmt.Errorf("pkg/db: InClause: invalid column name %q", column)
	}
	placeholders := make([]string, len(values))
	for i := range values {
		placeholders[i] = "?"
	}
	query := fmt.Sprintf("%s IN (%s)", column, strings.Join(placeholders, ","))
	return query, values, nil
}

// UpdateVersionOpt 配置 UpdateWithVersion 乐观锁 UPDATE 的参数。
//
// 函数组装的最终 SQL 为：
//
//	UPDATE {Table} SET version = version + 1, {Set} WHERE {Where} AND version = ?
//
// 调用方不得在 Set 或 Where 中包含任何 version 列逻辑，版本管理由函数全权负责。
type UpdateVersionOpt struct {
	Table   string // 表名，如 "orders"
	Set     string // SET 字段（不含 version），如 "status = ?, updated_at = ?"
	Where   string // WHERE 条件（不含 version），如 "id = ?"
	Version int    // 当前版本号，用于并发校验
}

// UpdateWithVersion 执行带乐观锁的 UPDATE。
//
// 根据 opt.Table / opt.Set / opt.Where 显式组装 SQL，自动注入
// "version = version + 1" 至 SET、"AND version = ?" 至 WHERE，
// opt.Version 作为末尾参数化参数传入。
//
// 成功返回 (true, nil)，版本冲突（RowsAffected == 0）返回 (false, nil)，
// 数据库或参数校验错误返回 (false, error)。
func UpdateWithVersion(
	ctx context.Context, db *sql.DB, opt UpdateVersionOpt, args ...any,
) (bool, error) {
	if db == nil {
		return false, fmt.Errorf("pkg/db: UpdateWithVersion: db is nil")
	}
	if opt.Table == "" || opt.Set == "" || opt.Where == "" {
		return false, fmt.Errorf("pkg/db: UpdateWithVersion: Table, Set, Where must not be empty")
	}
	if !ValidTableName.MatchString(opt.Table) {
		return false, fmt.Errorf("pkg/db: UpdateWithVersion: invalid table name %q", opt.Table)
	}

	query := fmt.Sprintf(
		"UPDATE %s SET version = version + 1, %s WHERE %s AND version = ?",
		opt.Table, opt.Set, opt.Where,
	)
	allArgs := append(args, opt.Version)

	res, err := db.ExecContext(ctx, query, allArgs...)
	if err != nil {
		return false, fmt.Errorf("pkg/db: update with version: %w", err)
	}
	rows, _ := res.RowsAffected()
	return rows > 0, nil
}

// WithTx 执行事务操作，自动处理提交和回滚。
//
// fn 返回 nil 时提交事务；返回 error 或 panic 时回滚。
// panic 回滚后重新抛出，保证调用方能感知到 panic。
func WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	if db == nil {
		return fmt.Errorf("pkg/db: WithTx: db is nil")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pkg/db: begin tx: %w", err)
	}

	defer func() {
		if r := recover(); r != nil {
			if rbErr := tx.Rollback(); rbErr != nil {
				logger.L().Error("tx rollback failed after panic",
					zap.Error(rbErr),
				)
			}
			panic(r)
		}
	}()

	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			logger.L().Error("tx rollback failed",
				zap.Error(rbErr),
				zap.NamedError("fn_error", err),
			)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("pkg/db: commit tx: %w", err)
	}
	return nil
}
