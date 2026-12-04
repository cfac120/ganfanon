package webrender

import (
	"context"
	"io/fs"
	"net/http"
	"net/url"

	"github.com/cfac120/ganfanon/pkg/jwtx"
)

// Portal 是三端模板目录名（GW12：三端模板由 JWT 角色选定）。
type Portal string

// 三端常量。匿名一律按 client 渲染（公开页）。
const (
	PortalClient   Portal = "client"
	PortalAdmin    Portal = "admin"
	PortalSupplier Portal = "supplier"
)

// portalForRole 是角色 → 端的唯一映射：customer→client、supplier→supplier、
// 四内部角色→admin、匿名→client。
func portalForRole(role string) Portal {
	if role == jwtx.RoleSupplier {
		return PortalSupplier
	}
	if isInternalRole(role) {
		return PortalAdmin
	}
	return PortalClient
}

// Fetcher 是出站 REST 的窄端口，返回类型全部来自标准库，
// 因此 internal/proxy.RESTClient 可结构化满足，而本包不 import 任何 gateway internal 包。
type Fetcher interface {
	Fetch(ctx context.Context, service, method, path, bearer string, query url.Values) (*http.Response, error)
}

// PageContext 是一次渲染的全部输入。除 Request / Templates / Fetch 外均为被动数据。
// Pattern 由组合根（internal/router）从 proxy.ResolveRouteCtx 的解析结果填入（本包不重复实现路由匹配）。
type PageContext struct {
	Request     *http.Request
	Templates   fs.FS
	Fetch       Fetcher
	AccessToken string // 不带 Bearer 前缀的原 token
	Role        string
	UserID      string
	Pattern     string
	Query       url.Values
	// DeadLetterServices 是运维页需逐服务拉取死信的服务清单（§九 通用约定 ⑥ 的 {service} 白名单），
	// 由组合根从路由表注入——本包不持有拓扑（GW14 / ST3）；为空表示不拉取。
	DeadLetterServices []string

	CurrentUser *CurrentUserPageData
	Error       *ErrorPageData
	// LoginRequired 由组合根（internal/router）在「受保护页完整导航且无有效身份」时置位：
	// 只渲染登录引导占位，零主动取数、不跳转；先于页面登记判定（占位是 gateway 自有表示，
	// 匿名访问他端页面时 portal 与路径可能不匹配）。
	LoginRequired     bool
	Dashboard         *DashboardPageData
	SupplierDashboard *SupplierPageData
	Audit             *AuditPageData
	// Page 承载该页主动取数结果（被动 DTO，类型由 registry 的取数器决定）。
	Page any
}

// pageSpec 是 registry 的一格：模板、公开性、partial 与取数器。
type pageSpec struct {
	template string
	public   bool
	partial  string
	fetch    func(context.Context, *PageContext) error
	// rawContract 标记合同独立原文：不套 base、无 partial、逐字节输出。
	rawContract bool
	// skipCurrentUser 标记登记豁免公共 CurrentUser 取数的页面。
	skipCurrentUser bool
}

// 主内容区默认 partial 的 define 名（§9.6：例外表之外的页面一律返回同页主内容区）。
const defaultPartial = "content"

// registry 固定 (端, 路径模板) → pageSpec。路径模板与 §九 / 三端页面总览逐字一致；
// 不在表内的 (端, path) 一律不渲染（GW12③）。
var registry = map[Portal]map[string]pageSpec{
	PortalClient: {
		"/":                            {template: "home", public: true, partial: "auth_blocks", fetch: fetchHome},
		"/login":                       {template: "login", public: true, skipCurrentUser: true},
		"/register":                    {template: "register", public: true, skipCurrentUser: true},
		"/cart":                        {template: "cart", public: true, skipCurrentUser: true},
		"/api/v1/users/me":             {template: "account"},
		"/api/v1/products":             {template: "products", public: true, partial: "product_list", fetch: fetchProductList},
		"/api/v1/products/{id}":        {template: "product_detail", public: true, fetch: fetchProductDetail},
		"/api/v1/orders":               {template: "orders", partial: "order_list", fetch: fetchOrderList},
		"/api/v1/orders/{id}":          {template: "order_detail", fetch: fetchOrderDetail},
		"/api/v1/orders/{id}/contract": {template: "contract", rawContract: true, skipCurrentUser: true, fetch: fetchContract},
		"/api/v1/cashier/{payment_no}": {template: "cashier", fetch: fetchCashier},
		"/api/v1/notifications":        {template: "notifications", partial: "notification_list", fetch: fetchNotifications},
	},
	PortalAdmin: {
		"/login":                               {template: "login", public: true, skipCurrentUser: true},
		"/api/v1/users/me":                     {template: "account"},
		"/api/v1/dashboard":                    {template: "dashboard"},
		"/api/v1/conversations":                {template: "conversations", partial: "conversation_list", fetch: fetchConversations},
		"/api/v1/orders":                       {template: "orders", partial: "order_list", fetch: fetchOrderList},
		"/api/v1/orders/{id}":                  {template: "order_detail", fetch: fetchOrderDetail},
		"/api/v1/sourcing":                     {template: "sourcing", partial: "sourcing_list", fetch: fetchSourcingList},
		"/api/v1/sourcing/{id}":                {template: "sourcing_detail", fetch: fetchSourcingDetail},
		"/api/v1/admin/products":               {template: "admin_products", fetch: fetchAdminProducts},
		"/api/v1/admin/products/{id}":          {template: "admin_product_detail", fetch: fetchAdminProductDetail},
		"/api/v1/admin/customers":              {template: "admin_customers", fetch: fetchAdminCustomers},
		"/api/v1/admin/customers/{id}":         {template: "admin_customer_detail", fetch: fetchAdminCustomerDetail},
		"/api/v1/admin/suppliers":              {template: "admin_suppliers", fetch: fetchAdminSuppliers},
		"/api/v1/admin/suppliers/{id}":         {template: "admin_supplier_detail", fetch: fetchAdminSupplierDetail},
		"/api/v1/admin/coupon-templates":       {template: "admin_coupons", fetch: fetchAdminCoupons},
		"/api/v1/admin/employees":              {template: "admin_employees", fetch: fetchAdminEmployees},
		"/api/v1/admin/audit-logs":             {template: "audit", partial: "audit_list"},
		"/api/v1/admin/certificates":           {template: "admin_certificates", fetch: fetchAdminCertificates},
		"/api/v1/admin/ops/saga-compensations": {template: "admin_ops", fetch: fetchAdminOps},
		"/api/v1/notifications":                {template: "notifications", partial: "notification_list", fetch: fetchNotifications},
	},
	PortalSupplier: {
		"/login":                {template: "login", public: true, skipCurrentUser: true},
		"/api/v1/users/me":      {template: "account"},
		"/supplier":             {template: "supplier_dashboard"},
		"/api/v1/sourcing":      {template: "sourcing", partial: "sourcing_list", fetch: fetchSourcingList},
		"/api/v1/sourcing/{id}": {template: "sourcing_detail", fetch: fetchSourcingDetail},
		"/api/v1/sourcing/bids": {template: "bids", partial: "bid_list", fetch: fetchBidList},
		"/api/v1/orders":        {template: "orders", partial: "order_list", fetch: fetchOrderList},
		"/api/v1/orders/{id}":   {template: "order_detail", fetch: fetchOrderDetail},
		"/api/v1/notifications": {template: "notifications", partial: "notification_list", fetch: fetchNotifications},
	},
}

// lookupPage 按 (端, 路径模板) 取登记；未登记返回 false（调用方按 GW12③ 处理）。
func lookupPage(portal Portal, pattern string) (pageSpec, bool) {
	spec, ok := registry[portal][pattern]
	return spec, ok
}
