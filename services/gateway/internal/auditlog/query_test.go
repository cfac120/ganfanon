package auditlog

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

func queryCtx(t *testing.T, rawQuery string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs?"+rawQuery, nil)
	return c
}

func TestParseQuery_Whitelist(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	c := queryCtx(t, "service=order-svc&action=create_order&user_id=u1&resource=order:1&result=success&page=2&page_size=50")
	q, appErr := ParseQuery(c)
	require.Nil(t, appErr)
	assert.Equal(t, "order-svc", q.Service)
	assert.Equal(t, "create_order", q.Action)
	assert.Equal(t, "u1", q.UserID)
	assert.Equal(t, "order:1", q.Resource)
	assert.Equal(t, "success", q.Result)
	assert.Equal(t, 2, q.Page)
	assert.Equal(t, 50, q.PageSize)
	assert.Empty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestParseQuery_UnknownKeysDroppedWithWarn(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	c := queryCtx(t, "service=order-svc&query=match_all&dsl=%7B%7D&sort=ts:asc&foo=bar")
	q, appErr := ParseQuery(c)
	require.Nil(t, appErr)
	assert.Equal(t, "order-svc", q.Service)
	warns := obs.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warns, 1, "白名单外的键聚合成一条 WARN，不逐键放大")
	assert.Equal(t, "auditlog: dropping non-whitelisted query keys", warns[0].Message,
		"消息为固定文案，不含任何客户端可控键名")
	fields := warns[0].ContextMap()
	assert.Equal(t, map[string]any{"dropped_keys": int64(4)}, fields,
		"字段集只有计数，不写键名")
}

// TestParseQuery_UnknownKeysNeverLeakValues 守住 GC46 第一道防线：客户端可把
// 邮箱 / JWT 形态的串放进键名，落盘日志不得出现其原值。
func TestParseQuery_UnknownKeysNeverLeakValues(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	c := queryCtx(t, "service=order-svc&alice%40corp.com=1&eyJhbGciOiJIUzI1NiJ9.payload.sig=1")
	q, appErr := ParseQuery(c)
	require.Nil(t, appErr)
	assert.Equal(t, "order-svc", q.Service)
	warns := obs.FilterLevelExact(zapcore.WarnLevel).All()
	require.Len(t, warns, 1)
	assert.Equal(t, int64(2), warns[0].ContextMap()["dropped_keys"])
	for _, entry := range obs.All() {
		for _, f := range entry.Context {
			assert.NotContains(t, f.String, "alice@corp.com")
			assert.NotContains(t, f.String, "eyJhbGciOiJIUzI1NiJ9")
		}
		assert.NotContains(t, entry.Message, "alice@corp.com")
		assert.NotContains(t, entry.Message, "eyJhbGciOiJIUzI1NiJ9")
	}
	assert.Empty(t, q.Action, "白名单外的键不进入查询条件")
}

func TestParseQuery_TimeBounds(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name     string
		raw      string
		wantFrom bool
		wantTo   bool
		want24h  bool
		wantErr  bool
	}{
		{name: "均缺省取最近 24h", raw: "", wantFrom: true, wantTo: true, want24h: true},
		{name: "仅 time_from", raw: "time_from=2026-01-01T00:00:00Z", wantFrom: true},
		{name: "仅 time_to", raw: "time_to=2026-01-01T00:00:00Z", wantTo: true},
		{name: "双侧合法", raw: "time_from=2026-01-01T00:00:00Z&time_to=2026-02-01T00:00:00Z", wantFrom: true, wantTo: true},
		{name: "逆序", raw: "time_from=2026-02-01T00:00:00Z&time_to=2026-01-01T00:00:00Z", wantErr: true},
		{name: "跨度超 90d", raw: "time_from=2026-01-01T00:00:00Z&time_to=2026-05-01T00:00:00Z", wantErr: true},
		{name: "跨度恰 90d", raw: "time_from=2026-01-01T00:00:00Z&time_to=2026-04-01T00:00:00Z", wantFrom: true, wantTo: true},
		{name: "格式非法", raw: "time_from=2026-01-01", wantErr: true},
		{name: "空串", raw: "time_from=", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.ObserverLogger(t)
			q, appErr := ParseQuery(queryCtx(t, tt.raw))
			if tt.wantErr {
				require.NotNil(t, appErr)
				assert.Equal(t, 40001, appErr.Code)
				return
			}
			require.Nil(t, appErr)
			assert.Equal(t, tt.wantFrom, q.TimeFrom != nil)
			assert.Equal(t, tt.wantTo, q.TimeTo != nil)
			if tt.want24h {
				require.NotNil(t, q.TimeFrom)
				require.NotNil(t, q.TimeTo)
				assert.InDelta(t, 24*time.Hour, q.TimeTo.Sub(*q.TimeFrom), float64(2*time.Second))
				assert.WithinDuration(t, now, *q.TimeTo, 5*time.Second)
			}
		})
	}
}

func TestParseQuery_Paging(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantPage     int
		wantPageSize int
		wantErr      bool
	}{
		{name: "缺省归一", raw: "", wantPage: 1, wantPageSize: 20},
		{name: "page 0 归一为 1", raw: "page=0", wantPage: 1, wantPageSize: 20},
		{name: "page_size 0 归一为 20", raw: "page_size=0", wantPage: 1, wantPageSize: 20},
		{name: "上界 100", raw: "page_size=100", wantPage: 1, wantPageSize: 100},
		{name: "page 负数", raw: "page=-1", wantErr: true},
		{name: "page_size 超 100", raw: "page_size=101", wantErr: true},
		{name: "page_size 负数", raw: "page_size=-5", wantErr: true},
		{name: "from+size 恰 10000", raw: "page=100&page_size=100", wantPage: 100, wantPageSize: 100},
		{name: "from+size 10001", raw: "page=101&page_size=100", wantErr: true},
		{name: "page 非整数", raw: "page=abc", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.ObserverLogger(t)
			q, appErr := ParseQuery(queryCtx(t, tt.raw))
			if tt.wantErr {
				require.NotNil(t, appErr)
				assert.Equal(t, 40001, appErr.Code)
				assert.Equal(t, 400, appErr.HTTPStatus)
				return
			}
			require.Nil(t, appErr)
			assert.Equal(t, tt.wantPage, q.Page)
			assert.Equal(t, tt.wantPageSize, q.PageSize)
		})
	}
}

// TestParseQuery_BoundMessages 锁定跨度与分页窗口两条边界的拒绝文案。
func TestParseQuery_BoundMessages(t *testing.T) {
	testutil.ObserverLogger(t)
	_, appErr := ParseQuery(queryCtx(t, "time_from=2026-01-01T00:00:00Z&time_to=2026-05-01T00:00:00Z"))
	require.NotNil(t, appErr)
	assert.Equal(t, "time span must not exceed 90 days", appErr.Message)

	_, appErr = ParseQuery(queryCtx(t, "page=101&page_size=100"))
	require.NotNil(t, appErr)
	assert.Equal(t, "from + size must not exceed 10000", appErr.Message)
}
