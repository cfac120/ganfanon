package dashboard

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Query 是 Dashboard 的入口参数（GW6：同一组参数下发给五个 Get*Stats）。
// Start / End 为 nil 表示该侧不限——**不得把 epoch 0 当缺省**，否则上游会按
// 1970 年起算而把「不限」变成「有下限」。
type Query struct {
	Start *time.Time
	End   *time.Time
	TopN  int32
}

// ParseQuery 只读 start_time / end_time / top_n 三个键，其余键忽略（反代不改 query，
// 但本地聚合只消费登记参数）。非法格式、逆序、负值与 int32 溢出统一 400 ErrInvalidParam。
func ParseQuery(values url.Values) (Query, *apperr.AppError) {
	var q Query
	start, err := parseOptionalTime(values, "start_time")
	if err != nil {
		return Query{}, err
	}
	end, err := parseOptionalTime(values, "end_time")
	if err != nil {
		return Query{}, err
	}
	if start != nil && end != nil && start.After(*end) {
		return Query{}, apperr.ErrInvalidParam.WithMessage("start_time must not be after end_time")
	}
	q.Start, q.End = start, end

	if raw, present := values["top_n"]; present {
		if len(raw) != 1 || strings.TrimSpace(raw[0]) == "" {
			return Query{}, apperr.ErrInvalidParam.WithMessage("top_n must be a single non-negative integer")
		}
		// ParseInt 位宽 32：溢出在此拦下，不做 int32 位截断。
		n, convErr := strconv.ParseInt(strings.TrimSpace(raw[0]), 10, 32)
		if convErr != nil || n < 0 {
			return Query{}, apperr.ErrInvalidParam.WithMessage("top_n must be a non-negative int32")
		}
		q.TopN = int32(n)
	}
	return q, nil
}

func parseOptionalTime(values url.Values, key string) (*time.Time, *apperr.AppError) {
	raw, present := values[key]
	if !present {
		return nil, nil
	}
	if len(raw) != 1 || strings.TrimSpace(raw[0]) == "" {
		return nil, apperr.ErrInvalidParam.WithMessage(key + " must be a single ISO 8601 UTC timestamp")
	}
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw[0]))
	if err != nil {
		return nil, apperr.ErrInvalidParam.WithMessage(key + " must be ISO 8601 (RFC 3339)")
	}
	utc := parsed.UTC()
	return &utc, nil
}

// timeRange 映射 common.v1.TimeRange：nil 侧保持 nil（该侧不限）。
func (q Query) timeRange() *commonv1.TimeRange {
	tr := &commonv1.TimeRange{}
	if q.Start != nil {
		tr.StartTime = timestamppb.New(*q.Start)
	}
	if q.End != nil {
		tr.EndTime = timestamppb.New(*q.End)
	}
	return tr
}

// options 映射 common.v1.StatsOptions（top_n 的唯一登记处，0 = 不限）。
func (q Query) options() *commonv1.StatsOptions {
	return &commonv1.StatsOptions{TopN: q.TopN}
}
