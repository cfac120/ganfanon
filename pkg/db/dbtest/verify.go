// Package dbtest 提供数据库集成测试辅助函数。
package dbtest

import (
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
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
	structCols := make(map[string]bool)
	for i := 0; i < elemType.NumField(); i++ {
		tag := elemType.Field(i).Tag.Get("db")
		name, _, _ := strings.Cut(tag, ",")
		if name != "" && name != "-" {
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
