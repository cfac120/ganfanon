package db

import "fmt"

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