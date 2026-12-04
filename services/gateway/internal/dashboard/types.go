package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// RESTFetcher 是出站 REST 的窄端口，由 internal/proxy.RESTClient 结构化满足。
// 定义为接口以便注入 fake，并让本包不反向依赖 proxy 的具体类型。
type RESTFetcher interface {
	Fetch(ctx context.Context, service, method, path, bearer string, query url.Values) (*http.Response, error)
}

// CardError 是失败卡片的同键 _error 对象，只含 code 与 message（E5 / E11）。
type CardError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// CardSet 是管理后台 Dashboard 的 JSON 信封：五卡 + 五个同键 _error。
// 成功卡为 protojson 原始字段全集；失败卡的 json.RawMessage 零值序列化为 **null**（不是 {}），
// 另填对应 _error；整页仍 200（GW6 / GW8）。
type CardSet struct {
	Order    json.RawMessage `json:"order"`
	User     json.RawMessage `json:"user"`
	Product  json.RawMessage `json:"product"`
	Payment  json.RawMessage `json:"payment"`
	Sourcing json.RawMessage `json:"sourcing"`

	OrderError    *CardError `json:"order_error,omitempty"`
	UserError     *CardError `json:"user_error,omitempty"`
	ProductError  *CardError `json:"product_error,omitempty"`
	PaymentError  *CardError `json:"payment_error,omitempty"`
	SourcingError *CardError `json:"sourcing_error,omitempty"`
}

// CardEntry 把一张卡片的固定键名与它在 CardSet 中的两个槽位绑在一起，供按卡片遍历的调用方
// （降级标记、SSR 展示适配）使用，免得各处再抄一份键名 / 下标清单。
type CardEntry struct {
	Name  string
	Raw   func(CardSet) json.RawMessage
	Error func(CardSet) *CardError
}

// CardEntries 是五张卡片的有序登记表，顺序即展示顺序；键名与 CardSet 的 JSON tag 逐字一致。只读。
var CardEntries = []CardEntry{
	{Name: "order", Raw: func(c CardSet) json.RawMessage { return c.Order }, Error: func(c CardSet) *CardError { return c.OrderError }},
	{Name: "user", Raw: func(c CardSet) json.RawMessage { return c.User }, Error: func(c CardSet) *CardError { return c.UserError }},
	{Name: "product", Raw: func(c CardSet) json.RawMessage { return c.Product }, Error: func(c CardSet) *CardError { return c.ProductError }},
	{Name: "payment", Raw: func(c CardSet) json.RawMessage { return c.Payment }, Error: func(c CardSet) *CardError { return c.PaymentError }},
	{Name: "sourcing", Raw: func(c CardSet) json.RawMessage { return c.Sourcing }, Error: func(c CardSet) *CardError { return c.SourcingError }},
}

// RegionRow 是 by_region 的展示行：region_id 保留 uint32 原值，区域名经 LO1 映射。
// 脏值行在 enrichment 阶段被 WARN 跳过，不进入本切片。
type RegionRow struct {
	RegionID     uint32
	RegionName   string
	OrderCount   int64
	TotalAmount  string
	CurrencyCode string
}

// CategoryRow 是订单 by_category 的展示行（code → 显示名，取数失败回退 code）。
type CategoryRow struct {
	Code         string
	Name         string
	OrderCount   int64
	TotalAmount  string
	CurrencyCode string
}

// CategoryCount 是 product category_distribution 的展示行（SPU 计数，非订单数）。
type CategoryCount struct {
	Code  string
	Name  string
	Count int64
}

// AdminView 是管理后台 Dashboard 的 SSR 展示模型。
// Cards 保留原始 JSON 卡片不被改写；Regions / *Categories 只承载展示增量；
// Degraded 标记哪些卡片在页面上显示 "—"（GW8）。
type AdminView struct {
	Cards             CardSet
	Regions           []RegionRow
	OrderCategories   []CategoryRow
	ProductCategories []CategoryCount
	Degraded          map[string]bool
}

// SupplierView 是供应商 Portal Dashboard 的展示模型（GW7 / SP4–SP7）。
// 任一服务组失败只让该组指标显示 "—"（对应 *Error 非 nil），另一组照常。
type SupplierView struct {
	PendingQuotes int64 // SP4：status=OPEN&bid_submitted=false 的 total
	WonAuctions   int64 // SP5：status=SUPPLIER_SELECTED&win=true 的 total
	ActiveOrders  int64 // SP6：IN_PRODUCTION + QC_PASSED + SHIPPED 的 total

	SourcingError *CardError
	OrderError    *CardError
}
