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

// InsertRow 将带 db 标签的结构体插入到指定表
func InsertRow[T any](ctx context.Context, db *sql.DB, table string, src *T) (sql.Result, error) {
	// 参数验证
	if db == nil {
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

	// 提取带 db 标签的字段
	columns := make([]string, 0, v.NumField())
	args := make([]any, 0, v.NumField())
	for field, value := range v.Fields() {
		tag := field.Tag.Get("db")
		name, _, _ := strings.Cut(tag, ",")
		if name != "" && name != "-" {
			columns = append(columns, name)
			args = append(args, value.Interface())
		}
	}

	if len(columns) == 0 {
		return nil, fmt.Errorf("pkg/db: InsertRow: no db:-tagged fields found on %s", elemType.Name())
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

	return db.ExecContext(ctx, query, args...)
}
