// scan.go：ScanRows / ScanValues / ScanValue（db tag 列名映射扫描）。
// package doc 见 helper.go。

package db

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sync"
)

// typeEntry 缓存 struct 类型的三项纯类型推导结果：
//   - tagToField：db: tag → 字段索引映射
//   - err：构建期错误（未导出字段带 db tag 时）
//   - nestedBad / nestedField / nestedType：嵌套/嵌入 struct 违规信息
//
// 三项都只依赖类型、与「调用方是哪个函数」无关，故一并按类型缓存：同一种 struct
// 只反射遍历一次，之后 ScanRows / InsertRow 的每次调用直接命中。
//
// nested 三字段只携带错误文案的两个变量部分（字段名 + 类型串），完整文案由调用方
// 按 op 拼装——故 InsertRow 与 ScanRows 共用同一条缓存却仍各自报出自己的函数名。
type typeEntry struct {
	tagToField map[string]int
	err        error
	// nestedBad 为 true 时 nestedField / nestedType 有效
	nestedBad   bool
	nestedField string
	nestedType  string
}

// nestedError 按 op 拼装嵌套违规错误；平铺合规返回 nil。
func (e typeEntry) nestedError(op string) error {
	if !e.nestedBad {
		return nil
	}
	return fmt.Errorf("pkg/db: %s: field %q is a nested struct (type %s); only flat structs with time.Time / sql.Null* fields are supported", op, e.nestedField, e.nestedType)
}

// typeCache 缓存 struct 类型的上述推导结果。
// 同一种 struct 类型只做一次反射遍历，后续查询直接命中。
//
// key: reflect.Type（struct 类型），value: typeEntry
// sync.Map 适合 read-heavy、write-once 场景：每个 struct 类型写入一次，
// 之后所有查询都是无锁读取。
var typeCache sync.Map

// buildTypeEntry 遍历 struct 字段，一次性产出全部缓存项。仅首次遇到该类型时调用，
// 结果被 getTypeEntry 缓存。
//
// 未导出字段即使带 db tag 也在构建期拒绝：ScanRows 需要对其取址后
// Interface() 作为 scan 目标，reflect 会 panic（flagRO），库函数不得把
// 结构体定义问题升级为进程级 panic。错误文案固定为 ScanRows —— InsertRow 有自己的
// 同款检查（须在零值跳过之前执行，故不复用本处），不走本分支。
func buildTypeEntry(t reflect.Type) typeEntry {
	e := typeEntry{tagToField: make(map[string]int, t.NumField())}
	for i := range t.NumField() {
		f := t.Field(i)
		name, ok := TagColumn(f.Tag.Get("db"))
		if !ok {
			continue
		}
		if f.PkgPath != "" {
			e.err = fmt.Errorf("pkg/db: ScanRows: unexported field %q must not carry db tag", f.Name)
			return e
		}
		e.tagToField[name] = i
	}
	e.nestedBad, e.nestedField, e.nestedType = findNestedStruct(t)
	return e
}

// getTypeEntry 从缓存取或构建该类型的全部缓存项。
// 并发安全：多个 goroutine 首次同时访问同一类型时，只会产生一次多余构建
// （后 Store 的覆盖前一个相同值），无正确性问题——故并发下读到任一份都是等价的。
func getTypeEntry(t reflect.Type) typeEntry {
	if v, ok := typeCache.Load(t); ok {
		return v.(typeEntry)
	}
	e := buildTypeEntry(t)
	typeCache.Store(t, e)
	return e
}

// findNestedStruct 逐字段单层检查 struct 字段是否为（解引用一层指针后的）
// 非 time / database/sql 包的嵌套 / 嵌入 struct；任一字段的元素类型
// （slice / map）不深入检查。
// time.Time 和 database/sql.Null* 族是 database/sql 原生支持的"平铺"类型，不触发拒绝。
// 返回首个违规的字段名与类型串（bad=false 表示平铺合规）；结果由 typeEntry 缓存，
// 故本函数每次查询只会被调用一次。
func findNestedStruct(t reflect.Type) (bad bool, field, typeStr string) {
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
		return true, f.Name, ft.String()
	}
	return false, "", ""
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

	// 一次取齐该类型的全部缓存项（tag 映射 + 嵌套判定 + 构建期错误）
	entry := getTypeEntry(elemType)

	// 检测嵌套/嵌入 struct 字段，仅允许 time.Time 和 database/sql.Null* 族。
	if err := entry.nestedError("ScanRows"); err != nil {
		return err
	}

	columns, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("pkg/db: ScanRows: columns: %w", err)
	}
	// 0 列结果集下 rows.Scan 零目标零列直接成功，会把「0 列结果集」静默成
	// 「一行全零值数据」；与 ScanValues 同口径，作为可判定的边界返回 error。
	if len(columns) == 0 {
		return fmt.Errorf("pkg/db: ScanRows: query returned no columns")
	}

	tagToField := entry.tagToField
	if entry.err != nil {
		return entry.err
	}

	// 预构建列索引（列名 → struct 字段位置），避免每行查 tagToField；
	// targets 与「未映射列的丢弃目标」一并提到行循环外：行内只重指已映射列，
	// 省去每行的 make([]any) 与 &局部 堆分配（未映射列共用一个 discard 目标）。
	colFieldIdx := make([]int, len(columns))
	targets := make([]any, len(columns))
	var discard any
	for i, col := range columns {
		colFieldIdx[i] = -1
		if idx, ok := tagToField[col]; ok {
			colFieldIdx[i] = idx
			continue
		}
		targets[i] = &discard
	}

	// 逐行扫描
	for rows.Next() {
		rowPtr := new(T)                          // *T
		rowElem := reflect.ValueOf(rowPtr).Elem() // T (struct)

		for i, idx := range colFieldIdx {
			if idx >= 0 {
				targets[i] = rowElem.Field(idx).Addr().Interface()
			}
		}

		if err := rows.Scan(targets...); err != nil {
			return fmt.Errorf("pkg/db: ScanRows: scan: %w", err)
		}

		*dest = append(*dest, rowPtr)
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("pkg/db: ScanRows: rows: %w", err)
	}
	return nil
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
	// 无列结果集下 targets[0] 会越界 panic：真实驱动不会返回 0 列，
	// 但库函数不得把可判定的边界问题升级为 panic。
	if len(columns) == 0 {
		return fmt.Errorf("pkg/db: ScanValues: query returned no columns")
	}

	// 构建 scan targets：第一列指向 val，多余列共用一个 discard 目标。
	targets := make([]any, len(columns))
	var discard any
	for i := 1; i < len(columns); i++ {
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

	if err := rows.Err(); err != nil {
		return fmt.Errorf("pkg/db: ScanValues: rows: %w", err)
	}
	return nil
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
	// 判等用 errors.Is：驱动/上层若包装 sql.ErrNoRows，等值比较会失效。
	if errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil {
		return fmt.Errorf("pkg/db: ScanValue: %w", err)
	}
	return nil
}
