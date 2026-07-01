package db

import (
	"fmt"
	"strings"
)

// Paginate normalizes pagination parameters and returns limit, offset, and error.
//
// Defaults: pageSize=20 when <= 0, page=1 when <= 0.
// Maximum pageSize is 100; exceeding it returns an error.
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

// InClause generates a parameterized SQL IN clause from a column name and values.
// The caller is responsible for prepending WHERE/AND/OR.
//
// Example:
//
//	query, args, _ := db.InClause("status", []any{"active", "pending"})
//	// query = "status IN (?,?)", args = ["active", "pending"]
//	// Use: db.Query("SELECT * FROM orders WHERE " + query, args...)
func InClause(column string, values []any) (string, []any, error) {
	if column == "" || len(values) == 0 {
		return "", nil, fmt.Errorf("pkg/db: InClause: column/values must not be empty")
	}
	placeholders := make([]string, len(values))
	for i := range values {
		placeholders[i] = "?"
	}
	query := fmt.Sprintf("%s IN (%s)", column, strings.Join(placeholders, ","))
	return query, values, nil
}
