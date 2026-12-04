// Package auditlog 是 gateway 的 Elasticsearch 审计日志只读查询代理
// （GW5 / GW16④ / GC46 / L18–L20 / AD66–AD67）。
//
// 只读 logs-audit-*；只接受白名单参数并在内部构造 bool filter，绝不透传客户端 DSL；
// 不引入 Kibana，也不给 Grafana 加 ES 数据源（观测栈只接 Prometheus）。
package auditlog

import (
	"context"
	"net/http"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
)

// PageMode 只选择响应表示，不改变查询条件或角色集。
type PageMode uint8

// 三种表示：JSON 信封、完整 HTML 页、登记的 audit_list partial。
const (
	PageModeJSON PageMode = iota
	PageModeFull
	PageModePartial
)

// AuditItem 是 AD67 登记的七字段白名单。**不含 audit_id**：
// 该字段由 pkg/logger 生成、只用于排序决胜，不输出也不开放查询。
type AuditItem struct {
	Timestamp string `json:"timestamp"`
	Service   string `json:"service"`
	UserID    string `json:"user_id"`
	Action    string `json:"action"`
	Resource  string `json:"resource"`
	Result    string `json:"result"`
	TraceID   string `json:"trace_id"`
}

// Page 是 GW5 登记的响应信封 {total,page,page_size,items[]}。
type Page struct {
	Total    int64       `json:"total"`
	Page     int         `json:"page"`
	PageSize int         `json:"page_size"`
	Items    []AuditItem `json:"items"`
}

// Query 是白名单参数的解析结果。TimeFrom / TimeTo 为 nil 表示该侧不限。
type Query struct {
	TimeFrom *time.Time
	TimeTo   *time.Time
	Service  string
	Action   string
	UserID   string
	Resource string
	Result   string
	Page     int
	PageSize int
}

// SearchClient 是 ES 查询的窄端口，便于注入 fake 断言 index / body / deadline。
// 返回的 response body 关闭责任归调用方。
type SearchClient interface {
	Search(ctx context.Context, index string, body []byte) (*http.Response, error)
}

// auditIndex 是只读索引模式（GW5）。
const auditIndex = "logs-audit-*"

// L18 gateway 组的审计查询 action。
const (
	ActionAuditQuery = "audit_query"
	ResultSuccess    = logger.ResultSuccess
	ResultFailed     = logger.ResultFailed
	auditResource    = logger.AuditResourceNone
)
