// insert.go：InsertRow（db tag 结构体插入）。package doc 见 helper.go。

package db

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// identPattern 为合法 SQL 标识符的字符口径（表名 / 列名 / db tag 列名）。
//
// 单点维护：ValidTableName 的完整正则与 helper.go 中 SET / WHERE 片段的
// 词法白名单都由本常量拼出，避免两处口径各自漂移。
const identPattern = `[a-zA-Z_][a-zA-Z0-9_]*`

// ValidTableNamePattern 为合法 SQL 标识符（表名 / 列名）的正则口径。
// 导出供 pkg/outbox 等包复用，避免正则重复定义：校验与错误文案共用同一来源。
const ValidTableNamePattern = `^` + identPattern + `$`

var validTableName = regexp.MustCompile(ValidTableNamePattern)

// ValidTableName 判定 s 是否为合法 SQL 标识符（表名 / 列名），防止 SQL 注入。
//
// 以函数而非导出变量暴露：正则不可被外部包改写，注入校验不会被静默失效。
func ValidTableName(s string) bool {
	return validTableName.MatchString(s)
}

// TagColumn 解析 db struct tag 的列名（`db:"col,opt"` → `"col"`）。
//
// ok=false 表示该字段不参与持久化（无 tag、空列名或 db:"-"）。
//
// 导出理由：本函数是 `db:` tag 列名口径的唯一权威源，InsertRow /
// ScanRows / dbtest.VerifyColumns 三方共用，避免各持一份拷贝导致口径漂移。
// 以函数（而非变量）导出：口径不可被外部包改写而失效。
func TagColumn(tag string) (string, bool) {
	name, _, _ := strings.Cut(tag, ",")
	if name == "" || name == "-" {
		return "", false
	}
	return name, true
}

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
//
// 仅平铺 struct：字段为嵌套/嵌入 struct（time.Time 与 database/sql.Null* 族除外）
// 时返回错误（与 ScanRows 同口径）——嵌套 struct 值会被原样塞进参数、
// 到 exec 期驱动才报 unsupported type，校验期即拒绝。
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
	if !ValidTableName(table) {
		return nil, fmt.Errorf("pkg/db: InsertRow: invalid table name %q", table)
	}

	// 确保泛型类型是结构体
	elemType := reflect.TypeFor[T]()
	if elemType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("pkg/db: InsertRow: T must be a struct, got %s", elemType.Kind())
	}

	// 与 ScanRows 同口径，仅平铺 struct（time.Time / sql.Null* 族除外）。
	// 判定按类型缓存（见 pkg/db 的 typeEntry），本函数不重复反射遍历。
	if err := getTypeEntry(elemType).nestedError("InsertRow"); err != nil {
		return nil, err
	}

	v := reflect.ValueOf(src).Elem()

	// 提取带 db 标签的字段，跳过零值（列由数据库默认值填充）
	columns := make([]string, 0, v.NumField())
	args := make([]any, 0, v.NumField())
	for field, value := range v.Fields() {
		name, ok := TagColumn(field.Tag.Get("db"))
		if !ok {
			continue
		}
		// 未导出字段：reflect 取址/取值后 Interface() 会 panic
		// （cannot return value obtained from unexported field），必须在零值
		// 判定之前拒绝，否则同一结构体「零值静默跳列、非零值 panic」行为分叉。
		if field.PkgPath != "" {
			return nil, fmt.Errorf("pkg/db: InsertRow: unexported field %q must not carry db tag", field.Name)
		}
		// 列名与表名同口径校验：tag 是开发者可控字面量，但校验成本极低，
		// 且与 InClause 列名校验保持一致，避免"表名校验、列名裸拼"的口径分裂。
		if !ValidTableName(name) {
			return nil, fmt.Errorf("pkg/db: InsertRow: invalid column name %q", name)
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

	// 生成 INSERT 语句
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		table,
		strings.Join(columns, ", "),
		placeholders(len(columns)),
	)

	return exec.ExecContext(ctx, query, args...)
}
