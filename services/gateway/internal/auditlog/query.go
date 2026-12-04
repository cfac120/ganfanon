package auditlog

import (
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// queryWhitelist 是 GW5 登记的九个参数，其余键一律丢弃 + WARN，绝不透传客户端 DSL。
var queryWhitelist = []string{
	"time_from", "time_to", "service", "action", "user_id", "resource", "result", "page", "page_size",
}

// 时间与分页边界（GW5 / GC23）。
const (
	defaultWindow = 24 * time.Hour
	maxSpan       = 90 * 24 * time.Hour
	// maxResultWindow 是 ES 默认 max_result_window：from+size 超出即 400。
	maxResultWindow = 10000
)

// queryForm 内嵌 middleware.PagingQuery 复用分页下界 binding（M6）；
// 缺省归一与全部上界交给 db.Paginate，数值口径只有 pkg/db 一份定义。
type queryForm struct {
	middleware.PagingQuery
	TimeFrom string `form:"time_from"`
	TimeTo   string `form:"time_to"`
	Service  string `form:"service"`
	Action   string `form:"action"`
	UserID   string `form:"user_id"`
	Resource string `form:"resource"`
	Result   string `form:"result"`
}

// ParseQuery 解析白名单参数。非法时间、逆序、跨度 >90d、分页越界与 from+size>10000
// 统一 400 ErrInvalidParam；白名单外的键丢弃并聚合一条 WARN。
// 键名完全由客户端控制，逐键写日志会把邮箱 / JWT / 凭据形态的原值带进
// logs-app-*（GC46 第一道防线），且单请求可放大出等量 WARN；故只记计数。
func ParseQuery(c *gin.Context) (Query, *apperr.AppError) {
	values := c.Request.URL.Query()
	droppedKeys := 0
	for key := range values {
		if !slices.Contains(queryWhitelist, key) {
			droppedKeys++
		}
	}
	if droppedKeys > 0 {
		logger.LFromContext(c.Request.Context()).Warn("auditlog: dropping non-whitelisted query keys",
			zap.Int("dropped_keys", droppedKeys))
	}

	var f queryForm
	if err := c.ShouldBindQuery(&f); err != nil {
		return Query{}, apperr.ErrInvalidParam.WithMessage("invalid audit log query parameters")
	}

	from, appErr := parseOptionalTime(values, "time_from")
	if appErr != nil {
		return Query{}, appErr
	}
	to, appErr := parseOptionalTime(values, "time_to")
	if appErr != nil {
		return Query{}, appErr
	}
	if from == nil && to == nil {
		// 二者均缺省 → 最近 24h（不是「不限」，避免全索引扫描）。
		now := time.Now().UTC()
		start := now.Add(-defaultWindow)
		from, to = &start, &now
	}
	if from != nil && to != nil {
		if from.After(*to) {
			return Query{}, apperr.ErrInvalidParam.WithMessage("time_from must not be after time_to")
		}
		if to.Sub(*from) > maxSpan {
			return Query{}, apperr.ErrInvalidParam.WithMessage(fmt.Sprintf("time span must not exceed %d days", maxSpan/(24*time.Hour)))
		}
	}

	limit, offset, err := db.Paginate(f.Page, f.PageSize)
	if err != nil {
		return Query{}, apperr.ErrInvalidParam.WithMessage(err.Error())
	}
	if offset+limit > maxResultWindow {
		return Query{}, apperr.ErrInvalidParam.WithMessage(fmt.Sprintf("from + size must not exceed %d", maxResultWindow))
	}
	page := f.Page
	if page == 0 {
		page = 1
	}

	return Query{
		TimeFrom: from, TimeTo: to,
		Service: f.Service, Action: f.Action, UserID: f.UserID,
		Resource: f.Resource, Result: f.Result,
		Page: page, PageSize: limit,
	}, nil
}

func parseOptionalTime(values url.Values, key string) (*time.Time, *apperr.AppError) {
	raw, present := values[key]
	if !present {
		return nil, nil
	}
	if len(raw) != 1 || raw[0] == "" {
		return nil, apperr.ErrInvalidParam.WithMessage(key + " must be a single ISO 8601 UTC timestamp")
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw[0])
	if err != nil {
		return nil, apperr.ErrInvalidParam.WithMessage(key + " must be ISO 8601 (RFC 3339)")
	}
	utc := parsed.UTC()
	return &utc, nil
}
