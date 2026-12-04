package dashboard

import (
	"math"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseQuery(t *testing.T) {
	const startStr = "2026-01-01T00:00:00Z"
	const endStr = "2026-02-01T00:00:00Z"
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		values    url.Values
		wantStart *time.Time
		wantEnd   *time.Time
		wantTopN  int32
		wantErr   bool
	}{
		{name: "全缺省", values: url.Values{}, wantStart: nil, wantEnd: nil, wantTopN: 0},
		{name: "双侧区间", values: url.Values{"start_time": {startStr}, "end_time": {endStr}}, wantStart: &start, wantEnd: &end},
		{name: "仅 start", values: url.Values{"start_time": {startStr}}, wantStart: &start},
		{name: "仅 end", values: url.Values{"end_time": {endStr}}, wantEnd: &end},
		{name: "top_n 正数", values: url.Values{"top_n": {"5"}}, wantTopN: 5},
		{name: "top_n 0 表示不限", values: url.Values{"top_n": {"0"}}, wantTopN: 0},
		{name: "top_n int32 上界", values: url.Values{"top_n": {strconv.Itoa(math.MaxInt32)}}, wantTopN: math.MaxInt32},
		{name: "带纳秒与偏移归一 UTC", values: url.Values{"start_time": {"2026-01-01T08:00:00.123456789+08:00"}},
			wantStart: ptrTime(time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC))},
		{name: "逆序", values: url.Values{"start_time": {endStr}, "end_time": {startStr}}, wantErr: true},
		{name: "start 格式非法", values: url.Values{"start_time": {"2026-01-01"}}, wantErr: true},
		{name: "end 格式非法", values: url.Values{"end_time": {"yesterday"}}, wantErr: true},
		{name: "top_n 负值", values: url.Values{"top_n": {"-1"}}, wantErr: true},
		{name: "top_n 非整数", values: url.Values{"top_n": {"abc"}}, wantErr: true},
		{name: "top_n int32 溢出", values: url.Values{"top_n": {strconv.Itoa(math.MaxInt32 + 1)}}, wantErr: true},
		{name: "top_n 空串", values: url.Values{"top_n": {""}}, wantErr: true},
		{name: "start_time 空串", values: url.Values{"start_time": {""}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, appErr := ParseQuery(tt.values)
			if tt.wantErr {
				require.NotNil(t, appErr)
				assert.Equal(t, 40001, appErr.Code)
				assert.Equal(t, 400, appErr.HTTPStatus)
				assert.True(t, appErr.Is(apperr.ErrInvalidParam))
				return
			}
			require.Nil(t, appErr)
			assert.Equal(t, tt.wantStart, q.Start, "缺省必须是 nil，不得把 epoch 0 当缺省")
			assert.Equal(t, tt.wantEnd, q.End)
			assert.Equal(t, tt.wantTopN, q.TopN)
		})
	}
}

func TestQueryProtoMapping(t *testing.T) {
	t.Run("缺省不产生 Timestamp", func(t *testing.T) {
		q, appErr := ParseQuery(url.Values{})
		require.Nil(t, appErr)
		tr := q.timeRange()
		require.NotNil(t, tr)
		assert.Nil(t, tr.GetStartTime(), "该侧不限 = nil，不是 epoch 0")
		assert.Nil(t, tr.GetEndTime())
		assert.Equal(t, int32(0), q.options().GetTopN())
	})

	t.Run("双侧与 top_n 填入同一组参数", func(t *testing.T) {
		q, appErr := ParseQuery(url.Values{
			"start_time": {"2026-01-01T00:00:00Z"},
			"end_time":   {"2026-02-01T00:00:00Z"},
			"top_n":      {"7"},
		})
		require.Nil(t, appErr)
		tr := q.timeRange()
		assert.Equal(t, int64(1767225600), tr.GetStartTime().AsTime().Unix())
		assert.Equal(t, int64(1769904000), tr.GetEndTime().AsTime().Unix())
		assert.Equal(t, int32(7), q.options().GetTopN())
	})
}

func ptrTime(v time.Time) *time.Time { return &v }
