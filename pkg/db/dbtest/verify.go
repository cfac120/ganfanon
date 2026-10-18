// Package dbtest 提供数据库集成测试辅助函数。
package dbtest

import (
	"database/sql"
	"fmt"
	"reflect"
	"sort"

	pkgdb "github.com/cfac120/ganfanon/pkg/db"
)

// VerifyColumns compares struct db: tags against actual table columns.
// Use in integration tests to detect schema/model drift early.
//
//   - missing: columns in the table but not in any db: tag (struct forgot a field)
//   - extra:   db: tags in the struct with no matching table column (migration not
//     run, column renamed, or typo)
//
// Fields tagged db:"-" are excluded (consistent with pkg/db.ScanRows behavior).
// An error is returned if T is not a struct, or the table doesn't exist / is empty.
func VerifyColumns[T any](db *sql.DB, table string) (missing, extra []string, err error) {
	if db == nil {
		return nil, nil, fmt.Errorf("dbtest: VerifyColumns: db is nil")
	}

	elemType := reflect.TypeFor[T]()
	if elemType.Kind() != reflect.Struct {
		return nil, nil, fmt.Errorf("dbtest: VerifyColumns: T must be a struct, got %s", elemType.Kind())
	}

	// 1. Collect struct db: tag names
	// 列名解析复用 pkg/db.TagColumn（口径唯一权威源，与 InsertRow / ScanRows 同源），
	// 避免本包自带拷贝导致漂移检测口径失真（对「结构体没跟上」误报、对真漂移漏报）。
	structCols := make(map[string]bool, elemType.NumField())
	for field := range elemType.Fields() {
		if name, ok := pkgdb.TagColumn(field.Tag.Get("db")); ok {
			structCols[name] = true
		}
	}

	// 2. Query actual column names from information_schema
	rows, err := db.Query(
		"SELECT COLUMN_NAME FROM information_schema.COLUMNS "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? "+
			"ORDER BY ORDINAL_POSITION",
		table,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("dbtest: VerifyColumns: query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	tableCols := make(map[string]bool)
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			return nil, nil, fmt.Errorf("dbtest: VerifyColumns: scan: %w", err)
		}
		tableCols[col] = true
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("dbtest: VerifyColumns: rows: %w", err)
	}

	if len(tableCols) == 0 {
		return nil, nil, fmt.Errorf("dbtest: VerifyColumns: table %q not found or has no columns", table)
	}

	// 3. Diff
	for col := range tableCols {
		if !structCols[col] {
			missing = append(missing, col)
		}
	}
	sort.Strings(missing)

	for col := range structCols {
		if !tableCols[col] {
			extra = append(extra, col)
		}
	}
	sort.Strings(extra)

	return missing, extra, nil
}
