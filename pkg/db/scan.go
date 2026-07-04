// Package db 提供 database/sql 轻量封装（列名映射、Scan 辅助）。
package db

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"sync"
)

// typeCache 缓存 struct 类型的 db: tag → 字段索引映射。
// 同一种 struct 类型只做一次反射遍历，后续查询直接命中。
//
// key: reflect.Type（struct 类型），value: map[string]int（tag → field index）
// sync.Map 适合 read-heavy、write-once 场景：每个 struct 类型写入一次，
// 之后所有查询都是无锁读取。
var typeCache sync.Map

// buildTagToField 遍历 struct 字段，构建 db: tag → 字段索引映射。
// 仅首次遇到该类型时调用，结果被 getTagToField 缓存。
func buildTagToField(t reflect.Type) map[string]int {
	m := make(map[string]int, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("db")
		name, _, _ := strings.Cut(tag, ",")
		if name != "" && name != "-" {
			m[name] = i
		}
	}
	return m
}

// getTagToField 从缓存取或构建 tag → 字段索引映射。
// 并发安全：多个 goroutine 首次同时访问同一类型时，只会产生一次多余构建
// （后 Store 的覆盖前一个相同值），无正确性问题。
func getTagToField(t reflect.Type) map[string]int {
	if v, ok := typeCache.Load(t); ok {
		return v.(map[string]int)
	}
	m := buildTagToField(t)
	typeCache.Store(t, m)
	return m
}

// rejectNestedStruct 递归检查 struct 类型是否包含嵌套/嵌入的 struct 字段。
// time.Time 和 database/sql.Null* 族是 database/sql 原生支持的"平铺"类型，不触发拒绝。
// 违反 D5 约束时返回带字段名的错误，指导调用方改为平铺字段。
func rejectNestedStruct(t reflect.Type) error {
	for f := range t.Fields() {
		ft := f.Type
		// 解引用指针类型（例如 *time.Time）
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if ft.Kind() != reflect.Struct {
			continue
		}
		pkg := ft.PkgPath()
		if pkg == "time" || pkg == "database/sql" {
			continue
		}
		// 嵌入 struct（Anonymous）或命名嵌套 struct 均拒绝
		return fmt.Errorf("pkg/db: ScanRows: field %q is a nested struct (type %s); only flat structs with time.Time / sql.Null* fields are supported", f.Name, ft.String())
	}
	return nil
}

// ScanRows scans all rows from a *sql.Rows into a slice of struct pointers,
// mapping columns to struct fields by the "db" struct tag.
//
// dest must be *[]*T where T is a struct with "db" tags. The pointer/slice/
// element-pointer constraints are enforced at compile time via generics.
//
// Columns without a matching db: tag are discarded. Struct fields without a
// matching column keep their zero values.
//
// ScanRows 仅支持平铺结构体（字段类型为基础类型 / sql.Null*），
// 不支持嵌套 struct 或关联查询。需要复杂映射时调用方自行 Scan。
func ScanRows[T any](rows *sql.Rows, dest *[]*T) error {
	if rows == nil {
		return fmt.Errorf("pkg/db: ScanRows: rows is nil")
	}
	if dest == nil {
		return fmt.Errorf("pkg/db: ScanRows: dest is nil")
	}

	elemType := reflect.TypeFor[T]()
	if elemType.Kind() != reflect.Struct {
		return fmt.Errorf("pkg/db: ScanRows: T must be a struct, got %s", elemType.Kind())
	}

	// D5：检测嵌套/嵌入 struct 字段，仅允许 time.Time 和 database/sql.Null* 族。
	if err := rejectNestedStruct(elemType); err != nil {
		return err
	}

	columns, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("pkg/db: ScanRows: columns: %w", err)
	}

	tagToField := getTagToField(elemType)

	// 预构建列索引（列名 → struct 字段位置），避免每行查 tagToField
	colFieldIdx := make([]int, len(columns))
	for i, col := range columns {
		colFieldIdx[i] = -1
		if idx, ok := tagToField[col]; ok {
			colFieldIdx[i] = idx
		}
	}

	// 逐行扫描
	for rows.Next() {
		rowPtr := new(T)                          // *T
		rowElem := reflect.ValueOf(rowPtr).Elem() // T (struct)

		targets := make([]any, len(columns))
		for i, idx := range colFieldIdx {
			if idx >= 0 {
				targets[i] = rowElem.Field(idx).Addr().Interface()
			} else {
				var dummy any
				targets[i] = &dummy
			}
		}

		if err := rows.Scan(targets...); err != nil {
			return fmt.Errorf("pkg/db: ScanRows: scan: %w", err)
		}

		*dest = append(*dest, rowPtr)
	}

	return rows.Err()
}

// ScanValues scans all rows from a *sql.Rows into a slice, using only the
// first column of each row. Use for single-column queries like SELECT id FROM users.
//
// dest must be *[]T where T is any type that database/sql can scan directly:
// string, int64, float64, bool, time.Time, []byte, sql.Null*, or pointer types
// for nullable columns (*string, *int64, etc.).
//
// Extra columns beyond the first are discarded.
func ScanValues[T any](rows *sql.Rows, dest *[]T) error {
	if rows == nil {
		return fmt.Errorf("pkg/db: ScanValues: rows is nil")
	}
	if dest == nil {
		return fmt.Errorf("pkg/db: ScanValues: dest is nil")
	}

	columns, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("pkg/db: ScanValues: columns: %w", err)
	}

	// 构建 scan targets：第一列指向 val，多余列 discard。
	targets := make([]any, len(columns))
	for i := 1; i < len(columns); i++ {
		var discard any
		targets[i] = &discard
	}

	for rows.Next() {
		var val T
		targets[0] = &val
		if err := rows.Scan(targets...); err != nil {
			return fmt.Errorf("pkg/db: ScanValues: scan: %w", err)
		}
		*dest = append(*dest, val)
	}

	return rows.Err()
}

// ScanValue scans a single *sql.Row's first column into a value.
// Use for queries like SELECT COUNT(*), SELECT name WHERE id = ?.
//
// dest must be *T where T is a scannable type (see ScanValues for supported types).
// sql.ErrNoRows is returned as-is (not wrapped).
func ScanValue[T any](row *sql.Row, dest *T) error {
	if row == nil {
		return fmt.Errorf("pkg/db: ScanValue: row is nil")
	}
	if dest == nil {
		return fmt.Errorf("pkg/db: ScanValue: dest is nil")
	}

	err := row.Scan(dest)
	if err == sql.ErrNoRows {
		return err
	}
	if err != nil {
		return fmt.Errorf("pkg/db: ScanValue: %w", err)
	}
	return nil
}
