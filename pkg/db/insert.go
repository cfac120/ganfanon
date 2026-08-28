// Package db 提供 database/sql 轻量封装（列名映射、Scan 辅助）。
package db

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// ValidTableName 验证表名/列名是否为合法 SQL 标识符，防止 SQL 注入。
// 导出供 pkg/outbox 等包复用，避免正则重复定义。
var ValidTableName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// Execer 抽象可执行写语句的数据库句柄，*sql.DB 与 *sql.Tx 均实现该接口。
// InsertRow 据此既可用于普通写入，也可在 db.WithTx 事务内使用
// （多表事务插入场景：如注册同事务写 users + user_roles）。
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// InsertRow 将带 db 标签的结构体插入到指定表。
//
// exec 可传 *sql.DB（普通写入）或 *sql.Tx（事务内写入，配合 WithTx）。
//
// 零值字段（0 / "" / false / nil 指针 / time.Time 零值等）会被跳过，
// 对应列交由数据库默认值（DEFAULT / ON UPDATE 等）填充——避免将
// 0001-01-01 之类的零值时间写入 TIMESTAMP 列导致严格模式下 INSERT 失败。
// 注意：若某列为 NOT NULL 且无默认值，调用方必须显式赋非零值，
// 否则数据库会拒绝插入。
func InsertRow[T any](ctx context.Context, exec Execer, table string, src *T) (sql.Result, error) {
	// 参数验证
	if exec == nil {
		return nil, fmt.Errorf("pkg/db: InsertRow: db is nil")
	}
	if src == nil {
		return nil, fmt.Errorf("pkg/db: InsertRow: src is nil")
	}
	if table == "" {
		return nil, fmt.Errorf("pkg/db: InsertRow: table must not be empty")
	}
	if !ValidTableName.MatchString(table) {
		return nil, fmt.Errorf("pkg/db: InsertRow: invalid table name %q", table)
	}

	// 确保泛型类型是结构体
	elemType := reflect.TypeFor[T]()
	if elemType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("pkg/db: InsertRow: T must be a struct, got %s", elemType.Kind())
	}

	v := reflect.ValueOf(src).Elem()

	// 提取带 db 标签的字段，跳过零值（列由数据库默认值填充）
	columns := make([]string, 0, v.NumField())
	args := make([]any, 0, v.NumField())
	for field, value := range v.Fields() {
		tag := field.Tag.Get("db")
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		if value.IsZero() {
			continue
		}
		columns = append(columns, name)
		args = append(args, value.Interface())
	}

	if len(columns) == 0 {
		return nil, fmt.Errorf("pkg/db: InsertRow: no db:-tagged non-zero fields found on %s", elemType.Name())
	}

	// 构建 ? 占位符
	placeholders := strings.Repeat("?,", len(columns))
	placeholders = placeholders[:len(placeholders)-1]

	// 生成 INSERT 语句
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		table,
		strings.Join(columns, ", "),
		placeholders,
	)

	return exec.ExecContext(ctx, query, args...)
}
