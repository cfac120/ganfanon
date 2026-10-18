package middleware_test

import (
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPagingQuery_UpperBoundsAreDBsJob 锁分页数值口径的单一事实源：
// binding 只拦负值，缺省 0 的归一化与全部上界（page_size=100 / page=1e4）一律
// 由 pkg/db.Paginate 判定。tag 是字符串字面量、无法插值常量，一旦上界在 tag 里
// 再写一份就必然与 db 的常量漂移（本包 jwt.go 已就同款问题立过反面口径）。
func TestPagingQuery_UpperBoundsAreDBsJob(t *testing.T) {
	bind := func(query string) (middleware.PagingQuery, error) {
		c, _ := testutil.QueryContext(t, http.MethodGet, "/list?"+query)
		var req struct {
			middleware.PagingQuery
		}
		err := c.ShouldBindQuery(&req)
		return req.PagingQuery, err
	}

	// 负值与下界由 binding 拦下。
	_, err := bind("page=-1")
	assert.Error(t, err, "负值 page 由 binding 拦下")
	_, err = bind("page_size=-1")
	assert.Error(t, err, "负值 page_size 由 binding 拦下")

	// 上界不由 binding 拦：越界值原样透传，由 db.Paginate 判为非法。
	for _, tc := range []struct {
		query    string
		page     int
		pageSize int
		wantErr  bool // db.Paginate 是否判为非法
	}{
		{query: "page_size=101", pageSize: 101, wantErr: true},
		// page 上界为 1e6（与 proto 注解 lte:1000000 同值），1e4 在上界内合法
		{query: "page=10001", page: 10001, wantErr: false},
		{query: "page=1000001", page: 1000001, wantErr: true},
	} {
		got, err := bind(tc.query)
		require.NoError(t, err, "上界不在 binding 判：%s", tc.query)
		assert.Equal(t, tc.page, got.Page)
		assert.Equal(t, tc.pageSize, got.PageSize)

		_, _, err = db.Paginate(got.Page, got.PageSize)
		if tc.wantErr {
			assert.Error(t, err, "越界值必须由 db.Paginate 判为非法：%s", tc.query)
		} else {
			assert.NoError(t, err, "上界内的值不得被判非法：%s", tc.query)
		}
	}

	// 上界内放行：1e6 × 100 = 1e8 偏移仍在口径内，且不溢出。
	got, err := bind("page=1000000&page_size=100")
	require.NoError(t, err)
	limit, offset, err := db.Paginate(got.Page, got.PageSize)
	require.NoError(t, err)
	assert.Equal(t, 100, limit)
	assert.Equal(t, 99_999_900, offset)
}
