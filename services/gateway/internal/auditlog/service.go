package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"go.uber.org/zap"
)

// maxESResponseBytes 限制单次 ES 查询响应体上限（16MiB），防止异常超大响应耗尽网关堆内存。
const (
	maxESResponseBytes = 16 << 20
	drainErrorCapBytes = 4096
)

var errESResponseTooLarge = errors.New("auditlog: ES response body exceeds limit")

// Service 只读 logs-audit-*，把白名单 Query 编译为内部 bool filter。
type Service struct {
	search SearchClient
}

// NewService 由注入的 SearchClient 构造。
func NewService(search SearchClient) *Service { return &Service{search: search} }

// esSort 是 GW5 的分页确定性契约：固定五项，跨页完全一致。
// audit_id 只作最终决胜键，不进响应、不开放查询。
var esSort = []map[string]any{
	{"ts": map[string]any{"order": "desc"}},
	{"trace_id": map[string]any{"order": "asc"}},
	{"action": map[string]any{"order": "asc"}},
	{"resource": map[string]any{"order": "asc"}},
	{"audit_id": map[string]any{"order": "asc"}},
}

// Query 执行一次审计查询。ES 不可用 / 超时 / 非 2xx / 响应无法解析统一 503
// ErrServiceUnavailable + WARN + audit_query/failed；成功写 audit_query/success。
func (s *Service) Query(ctx context.Context, q Query) (Page, *apperr.AppError) {
	body, err := json.Marshal(buildESBody(q))
	if err != nil {
		return s.fail(ctx, err)
	}
	resp, err := s.search.Search(ctx, auditIndex, body)
	if err != nil {
		return s.fail(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainErrorCapBytes))
		return s.fail(ctx, &statusError{status: resp.StatusCode})
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxESResponseBytes+1))
	if err != nil {
		return s.fail(ctx, err)
	}
	if int64(len(raw)) > maxESResponseBytes {
		return s.fail(ctx, errESResponseTooLarge)
	}
	page, err := decodePage(raw, q)
	if err != nil {
		return s.fail(ctx, err)
	}

	logger.Audit(logger.LFromContext(ctx), auth.ActorFromCtx(ctx), ActionAuditQuery, auditResource, ResultSuccess)
	return page, nil
}

// fail 是失败路径的唯一出口：WARN + 一条 failed 审计 + 503 envelope，
// 绝不把上游错误原文透给客户端（GC46 / E3）。
func (s *Service) fail(ctx context.Context, cause error) (Page, *apperr.AppError) {
	logger.LFromContext(ctx).Warn("auditlog: audit query failed", zap.Error(cause))
	logger.AuditFailure(logger.LFromContext(ctx), auth.ActorFromCtx(ctx), ActionAuditQuery, auditResource, ResultFailed)
	e := apperr.ErrServiceUnavailable
	return Page{}, &e
}

// buildESBody 内部构造 bool filter + range + from/size + 固定排序。
// 五个筛选字段一律 term 精确匹配（keyword），不用 match / prefix / query_string。
func buildESBody(q Query) map[string]any {
	filters := make([]any, 0, 6)
	// 固定数组保证 filter 顺序确定（提升 ES filter cache 命中率），同时避免每请求分配 map。
	terms := [5]struct{ field, value string }{
		{"service", q.Service},
		{"action", q.Action},
		{"user_id", q.UserID},
		{"resource", q.Resource},
		{"result", q.Result},
	}
	for _, t := range terms {
		if t.value != "" {
			filters = append(filters, map[string]any{"term": map[string]any{t.field: t.value}})
		}
	}
	if q.TimeFrom != nil || q.TimeTo != nil {
		tsRange := map[string]any{}
		if q.TimeFrom != nil {
			tsRange["gte"] = q.TimeFrom.UnixMilli()
		}
		if q.TimeTo != nil {
			tsRange["lte"] = q.TimeTo.UnixMilli()
		}
		filters = append(filters, map[string]any{"range": map[string]any{"ts": tsRange}})
	}
	return map[string]any{
		"from":  (q.Page - 1) * q.PageSize,
		"size":  q.PageSize,
		"query": map[string]any{"bool": map[string]any{"filter": filters}},
		"sort":  esSort,
	}
}

// esResponse 只声明需要的字段：_source 中的额外字段（含 audit_id）一律不反射透传。
type esResponse struct {
	Hits struct {
		Total struct {
			Value int64 `json:"value"`
		} `json:"total"`
		Hits []struct {
			Source struct {
				TS       int64  `json:"ts"`
				Service  string `json:"service"`
				UserID   string `json:"user_id"`
				Action   string `json:"action"`
				Resource string `json:"resource"`
				Result   string `json:"result"`
				TraceID  string `json:"trace_id"`
			} `json:"_source"`
		} `json:"hits"`
	} `json:"hits"`
}

func decodePage(raw []byte, q Query) (Page, error) {
	var resp esResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Page{}, err
	}
	items := make([]AuditItem, 0, len(resp.Hits.Hits))
	for _, hit := range resp.Hits.Hits {
		src := hit.Source
		item := AuditItem{
			Timestamp: time.UnixMilli(src.TS).UTC().Format(time.RFC3339Nano),
			Service:   src.Service, UserID: src.UserID, Action: src.Action,
			Resource: src.Resource, Result: src.Result, TraceID: src.TraceID,
		}
		items = append(items, item)
	}
	return Page{Total: resp.Hits.Total.Value, Page: q.Page, PageSize: q.PageSize, Items: items}, nil
}

// statusError 让非 2xx 带上状态码而不泄露上游响应体。
type statusError struct{ status int }

func (e *statusError) Error() string {
	return "auditlog: ES returned HTTP " + strconv.Itoa(e.status)
}
