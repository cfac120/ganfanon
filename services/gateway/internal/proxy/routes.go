package proxy

import (
	"net/http"
	"slices"
	"strings"

	"github.com/cfac120/ganfanon/pkg/jwtx"
)

// TargetGateway 标记 gateway 自有路由（本地处理，不反代）。
// 只有 Page==true 或 Target==TargetGateway 的路由才在 gateway 过角色门禁（GW16①）。
const TargetGateway = "gateway"

// PartialContractRaw 是合同原文的独立输出标记（GW9a③）：不套 base 布局、
// 无 partial、逐字节输出 order-svc 透传的 ca-svc html，HTMX 请求同样不得改写字节。
const PartialContractRaw = "contract_raw"

// Route 是 §九 一行端点在 gateway 侧的登记形态。
// Roles 为空且 RequireAuth=false 表示「公」；Roles 为空且 RequireAuth=true 表示
// 「登录」（任意已认证用户）——两者绝不混淆。Roles 非空时为枚举集合，
// admin→senior_admin 的包含关系由 M5 统一处理，此处按 §九 原文逐字登记。
//
// 值由 RegisterRoutes / ResolveRoute 返回，调用方只读、不得就地改写。
type Route struct {
	Method      string
	Pattern     string
	Target      string
	Roles       []string
	RequireAuth bool
	Page        bool
	Partial     string
}

// routeSpec 是路由表的紧凑书写形态：roles 直接用 §九 的角色缩写，
// 便于与权威源逐行对照，展开为 jwtx 常量在 expandRoles 单点完成。
type routeSpec struct {
	method, pattern, target, roles string
	page                           bool
	partial                        string
}

// routeSpecs 逐项收录 §9.1–§9.6（不做前缀转发）。
// dead-letters 两行按 §九 通用约定 ⑥ 的五服务白名单展开为具体路由；
// 通配行 "* /api/v1/**" 不登记——未命中即 404，不得把通配当匿名放行。
var routeSpecs = []routeSpec{
	// §9.1 user-svc
	{"GET", "/api/v1/auth/challenge", "user-svc", "公", false, ""},
	{"POST", "/api/v1/auth/otp/send", "user-svc", "公", false, ""},
	{"POST", "/api/v1/auth/register", "user-svc", "公", false, ""},
	{"POST", "/api/v1/auth/login", "user-svc", "公", false, ""},
	{"POST", "/api/v1/auth/refresh", "user-svc", "公", false, ""},
	{"POST", "/api/v1/auth/logout", "user-svc", "登录", false, ""},
	{"POST", "/api/v1/auth/change-password", "user-svc", "登录", false, ""},
	{"POST", "/api/v1/auth/password-reset/otp/send", "user-svc", "公", false, ""},
	{"POST", "/api/v1/auth/password-reset", "user-svc", "公", false, ""},
	{"GET", "/api/v1/users/me", "user-svc", "登录", true, ""},
	{"PUT", "/api/v1/users/me/name", "user-svc", "登录", false, ""},
	{"POST", "/api/v1/users/me/certificate/reissue", "user-svc", "登录", false, ""},
	{"GET", "/api/v1/admin/certificates", "user-svc", "A/SA", true, ""},
	{"POST", "/api/v1/admin/certificates/{cert_id}/revoke", "user-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/certificates/verify", "user-svc", "A/SA", false, ""},
	{"GET", "/api/v1/admin/customers", "user-svc", "S/A/SA", true, ""},
	{"GET", "/api/v1/admin/customers/{id}", "user-svc", "S/A/SA", true, ""},
	{"PUT", "/api/v1/admin/customers/{id}/sales", "user-svc", "A/SA", false, ""},
	{"GET", "/api/v1/admin/employees", "user-svc", "SA", true, ""},
	{"POST", "/api/v1/admin/employees", "user-svc", "SA", false, ""},
	{"GET", "/api/v1/admin/employees/{id}", "user-svc", "SA", false, ""},
	{"GET", "/api/v1/admin/employees/options", "user-svc", "A/SA", false, ""},
	{"PUT", "/api/v1/admin/employees/{id}", "user-svc", "SA", false, ""},
	{"POST", "/api/v1/admin/employees/{id}/status", "user-svc", "SA", false, ""},
	{"POST", "/api/v1/admin/employees/{id}/reset-password", "user-svc", "SA", false, ""},
	{"GET", "/api/v1/admin/suppliers", "user-svc", "A/SA", true, ""},
	{"GET", "/api/v1/admin/suppliers/{id}", "user-svc", "A/SA", true, ""},
	{"POST", "/api/v1/admin/suppliers/{id}/approve", "user-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/suppliers/{id}/reject", "user-svc", "A/SA", false, ""},
	{"PUT", "/api/v1/admin/suppliers/{id}", "user-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/suppliers/{id}/status", "user-svc", "A/SA", false, ""},
	{"PUT", "/api/v1/admin/suppliers/{id}/tags", "user-svc", "A/SA", false, ""},
	{"DELETE", "/api/v1/admin/suppliers/{id}/tags/{category}", "user-svc", "A/SA", false, ""},

	// §9.2 product-svc（含优惠券模块）
	{"GET", "/api/v1/products", "product-svc", "公", true, "product_list"},
	{"GET", "/api/v1/products/{id}", "product-svc", "公", true, ""},
	{"GET", "/api/v1/categories", "product-svc", "公", false, ""},
	{"GET", "/api/v1/admin/products", "product-svc", "A/SA", true, ""},
	{"GET", "/api/v1/admin/products/{id}", "product-svc", "A/SA", true, ""},
	{"POST", "/api/v1/admin/products", "product-svc", "A/SA", false, ""},
	{"PUT", "/api/v1/admin/products/{id}", "product-svc", "A/SA", false, ""},
	{"DELETE", "/api/v1/admin/products/{id}", "product-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/products/{id}/status", "product-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/media/presign", "product-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/media", "product-svc", "A/SA", false, ""},
	{"GET", "/api/v1/coupons/available", "product-svc", "C", false, ""},
	{"GET", "/api/v1/promotions", "product-svc", "公", false, ""},
	{"GET", "/api/v1/admin/coupon-templates", "product-svc", "A/SA", true, ""},
	{"POST", "/api/v1/admin/coupon-templates", "product-svc", "A/SA", false, ""},
	{"PUT", "/api/v1/admin/coupon-templates/{id}", "product-svc", "A/SA", false, ""},
	{"DELETE", "/api/v1/admin/coupon-templates/{id}", "product-svc", "A/SA", false, ""},
	{"POST", "/api/v1/admin/coupons/issue", "product-svc", "A/SA", false, ""},
	{"POST", "/api/v1/sales/coupons/issue", "product-svc", "S", false, ""},
	{"GET", "/api/v1/sales/coupon-templates", "product-svc", "S", false, ""},
	{"GET", "/api/v1/admin/coupons/stats", "product-svc", "A/SA", false, ""},
	{"GET", "/api/v1/admin/coupons/usages", "product-svc", "A/SA", false, ""},

	// §9.3 order-svc
	{"POST", "/api/v1/orders", "order-svc", "C", false, ""},
	{"GET", "/api/v1/orders", "order-svc", "登录", true, "order_list"},
	{"GET", "/api/v1/orders/{id}", "order-svc", "C/S/I/SUP/A/SA", true, ""},
	{"POST", "/api/v1/orders/{id}/cancel", "order-svc", "C/A/SA", false, ""},
	{"GET", "/api/v1/orders/{id}/contract", "order-svc", "C", true, PartialContractRaw},
	{"POST", "/api/v1/orders/{id}/contract/signatures", "order-svc", "C", false, ""},
	{"POST", "/api/v1/orders/{id}/payments", "order-svc", "C", false, ""},
	{"GET", "/api/v1/orders/{id}/payments/latest", "order-svc", "C/S/I/SUP/A/SA", false, ""},
	{"GET", "/api/v1/payments/{payment_no}", "order-svc", "C", false, ""},
	{"POST", "/api/v1/cashier/{payment_no}/confirm", "order-svc", "C", false, ""},
	{"POST", "/api/v1/cashier/{payment_no}/cancel", "order-svc", "C", false, ""},
	{"POST", "/api/v1/orders/{id}/acceptance", "order-svc", "C", false, ""},
	{"PUT", "/api/v1/orders/{id}/assignment", "order-svc", "A/SA", false, ""},
	{"POST", "/api/v1/orders/{id}/production", "order-svc", "I", false, ""},
	{"POST", "/api/v1/orders/{id}/progress", "order-svc", "I", false, ""},
	{"POST", "/api/v1/orders/{id}/qc", "order-svc", "I", false, ""},
	{"POST", "/api/v1/orders/{id}/shipment", "order-svc", "S/A/SA", false, ""},
	{"POST", "/api/v1/orders/{id}/shipment/bl", "order-svc", "S/A/SA", false, ""},
	{"POST", "/api/v1/orders/{id}/media/presign", "order-svc", "I/S/A/SA", false, ""},
	{"GET", "/api/v1/orders/{id}/media/download", "order-svc", "C/S/I/SUP/A/SA", false, ""},
	{"GET", "/api/v1/admin/ops/saga-compensations", "order-svc", "SA", true, ""},
	{"POST", "/api/v1/admin/ops/saga-compensations/{id}/replay", "order-svc", "SA", false, ""},
	{"GET", "/api/v1/admin/ops/payment-reopen-exhausted", "order-svc", "SA", false, ""},
	{"GET", "/api/v1/admin/ops/stuck-orders", "order-svc", "SA", false, ""},
	{"POST", "/api/v1/admin/ops/stuck-orders/{id}/finish", "order-svc", "SA", false, ""},

	// §9.4 sourcing-svc
	{"GET", "/api/v1/sourcing", "sourcing-svc", "A/SA/S/SUP", true, "sourcing_list"},
	{"GET", "/api/v1/sourcing/{id}", "sourcing-svc", "A/SA/S/SUP", true, ""},
	{"POST", "/api/v1/sourcing/{id}/bids", "sourcing-svc", "SUP", false, ""},
	{"GET", "/api/v1/sourcing/bids", "sourcing-svc", "SUP", true, "bid_list"},
	{"POST", "/api/v1/sourcing/{id}/select", "sourcing-svc", "SA", false, ""},
	{"GET", "/api/v1/sourcing/suppliers", "sourcing-svc", "SA", false, ""},
	{"GET", "/api/v1/sourcing/suppliers/stats", "sourcing-svc", "A/SA", false, ""},

	// §9.5 notify-svc（/ws/chat 不经 gateway，不登记）
	{"GET", "/api/v1/notifications", "notify-svc", "登录", true, "notification_list"},
	{"GET", "/api/v1/notifications/unread-count", "notify-svc", "登录", false, ""},
	{"POST", "/api/v1/notifications/{id}/read", "notify-svc", "登录", false, ""},
	{"POST", "/api/v1/notifications/read-all", "notify-svc", "登录", false, ""},
	{"GET", "/api/v1/conversations/{id}/messages", "notify-svc", "C/S", false, ""},
	{"GET", "/api/v1/conversations", "notify-svc", "登录", true, "conversation_list"},
	{"GET", "/api/v1/conversations/unread-count", "notify-svc", "登录", false, ""},
	{"POST", "/api/v1/conversations/{id}/read", "notify-svc", "C/S", false, ""},

	// §9.6 gateway 自有（/health /ready 只由 cmd 注册在 admin 端口，业务端口不注册）
	{"GET", "/health", TargetGateway, "公", false, ""},
	{"GET", "/ready", TargetGateway, "公", false, ""},
	{"GET", "/metrics", TargetGateway, "公", false, ""},
	{"GET", "/static/vendor/*", TargetGateway, "公", false, ""},
	{"GET", "/static/app/*", TargetGateway, "公", false, ""},
	{"GET", "/", TargetGateway, "公", true, "auth_blocks"},
	{"GET", "/login", TargetGateway, "公", true, ""},
	{"GET", "/register", TargetGateway, "公", true, ""},
	{"GET", "/cart", TargetGateway, "公", true, ""},
	{"GET", "/admin", TargetGateway, "登录", false, ""},
	{"GET", "/supplier", TargetGateway, "SUP", true, ""},
	{"GET", "/api/v1/dashboard", TargetGateway, "S/I/A/SA", true, ""},
	{"GET", "/api/v1/admin/audit-logs", TargetGateway, "SA", true, "audit_list"},
	{"GET", "/api/v1/cashier/{payment_no}", TargetGateway, "C", true, ""},
	{"GET", "/api/docs", TargetGateway, "公", false, ""},
	{"GET", "/api/docs/openapi.json", TargetGateway, "公", false, ""},
}

// DeadLetterServices 是 §九 通用约定 ⑥ 的 {service} 白名单（恰五个，无 ca-svc）。
var DeadLetterServices = []string{"order-svc", "user-svc", "sourcing-svc", "product-svc", "notify-svc"}

// compiledRoute 是启动期预编译的路由：逐段模板 + 静态段计数（优先级判据）。
type compiledRoute struct {
	route       Route
	segments    []string
	staticCount int
	wildcard    bool
}

// compiledRoutes 在包初始化时构建一次，热路径只做逐段比对，不编译正则、不分配。
var compiledRoutes = compileRoutes()

func compileRoutes() []compiledRoute {
	specs := make([]routeSpec, 0, len(routeSpecs)+2*len(DeadLetterServices))
	specs = append(specs, routeSpecs...)
	// dead-letters 两行按五服务展开：路径含 {service} 的行在 §9.1–§9.5 各出现一次，
	// 展开后是同一组具体路由，集合去重由 TestRouteTableMatchesSection9 守护。
	for _, svc := range DeadLetterServices {
		specs = append(specs,
			routeSpec{"GET", "/api/v1/admin/ops/" + svc + "/dead-letters", svc, "SA", false, ""},
			routeSpec{"POST", "/api/v1/admin/ops/" + svc + "/dead-letters/{id}/replay", svc, "SA", false, ""},
		)
	}

	out := make([]compiledRoute, 0, len(specs))
	for _, s := range specs {
		roles, requireAuth := expandRoles(s.roles)
		segs := splitPath(s.pattern)
		wildcard := len(segs) > 0 && segs[len(segs)-1] == "*"
		static := 0
		for _, seg := range segs {
			if !isPlaceholder(seg) && seg != "*" {
				static++
			}
		}
		out = append(out, compiledRoute{
			route: Route{
				Method: s.method, Pattern: s.pattern, Target: s.target,
				Roles: roles, RequireAuth: requireAuth, Page: s.page, Partial: s.partial,
			},
			segments: segs, staticCount: static, wildcard: wildcard,
		})
	}
	return out
}

// RegisterRoutes 返回 §9.1–§9.6 的完整路由登记（含展开后的 dead-letters 具体路由）。
// 返回值为新建切片，元素内的 Roles 指向启动期预编译的只读数组。
func RegisterRoutes() []Route {
	out := make([]Route, 0, len(compiledRoutes))
	for i := range compiledRoutes {
		out = append(out, compiledRoutes[i].route)
	}
	return out
}

// ResolveRoute 按 GW2 / §九 通用约定 ⑥ 的优先级匹配 (method, path)：
// 本地特殊路由与具体业务模板一并按「静态段多者优先」排序，故
// /admin/employees/options、/sourcing/bids、/sourcing/suppliers 不会被同前缀 {id} 抢占。
//
// 三种结果：
//   - (Route{}, false)：未命中 → 调用方回 404 ErrNotFound；
//   - (Route{Target: ""}, true)：dead-letters 形态但 {service} 非法 → 调用方回 400 ErrInvalidParam；
//   - (Route{Target: svc}, true)：正常命中。
func ResolveRoute(method, path string) (Route, bool) {
	segs := splitPath(path)
	best := -1
	bestStatic := -1
	for i := range compiledRoutes {
		c := &compiledRoutes[i]
		if c.route.Method != method || !c.match(segs) {
			continue
		}
		// 静态段多者优先；同分时保留先登记者（gateway 自有行在业务行之后登记，
		// 但自有路径与业务模板不会同分冲突：/api/v1/dashboard 等均为全静态且段数唯一）。
		if c.staticCount > bestStatic {
			bestStatic = c.staticCount
			best = i
		}
	}
	if best >= 0 {
		return compiledRoutes[best].route, true
	}
	if isDeadLetterShape(segs) {
		return Route{Method: method, Pattern: deadLetterPattern(method), RequireAuth: true,
			Roles: []string{jwtx.RoleSeniorAdmin}}, true
	}
	return Route{}, false
}

// match 逐段比对：{name} 占位段匹配任意非空段，尾部 "*" 匹配剩余全部段。
func (c *compiledRoute) match(segs []string) bool {
	if c.wildcard {
		prefix := c.segments[:len(c.segments)-1]
		if len(segs) < len(prefix)+1 {
			return false
		}
		for i, p := range prefix {
			if p != segs[i] {
				return false
			}
		}
		return true
	}
	if len(segs) != len(c.segments) {
		return false
	}
	for i, p := range c.segments {
		if isPlaceholder(p) {
			if segs[i] == "" {
				return false
			}
			continue
		}
		if p != segs[i] {
			return false
		}
	}
	return true
}

// isDeadLetterShape 判定路径是否为 dead-letters 两行的形态（用于把非法 {service}
// 与「未知路径」区分开：前者 400、后者 404）。
func isDeadLetterShape(segs []string) bool {
	if len(segs) != 6 && len(segs) != 8 {
		return false
	}
	if segs[0] != "api" || segs[1] != "v1" || segs[2] != "admin" || segs[3] != "ops" || segs[5] != "dead-letters" {
		return false
	}
	if len(segs) == 6 {
		return true
	}
	return segs[6] != "" && segs[7] == "replay"
}

func deadLetterPattern(method string) string {
	if method == http.MethodPost {
		return "/api/v1/admin/ops/{service}/dead-letters/{id}/replay"
	}
	return "/api/v1/admin/ops/{service}/dead-letters"
}

// expandRoles 把 §九 角色缩写展开为 jwtx 常量（角色词汇单一事实源，禁硬编码）。
func expandRoles(spec string) ([]string, bool) {
	switch spec {
	case "公":
		return nil, false
	case "登录":
		return nil, true
	}
	var roles []string
	for _, abbr := range strings.Split(spec, "/") {
		switch abbr {
		case "C":
			roles = append(roles, jwtx.RoleCustomer)
		case "S":
			roles = append(roles, jwtx.RoleSales)
		case "I":
			roles = append(roles, jwtx.RoleInspector)
		case "A":
			roles = append(roles, jwtx.RoleAdmin)
		case "SA":
			roles = append(roles, jwtx.RoleSeniorAdmin)
		case "SUP":
			roles = append(roles, jwtx.RoleSupplier)
		}
	}
	return roles, true
}

func isPlaceholder(seg string) bool {
	return len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}'
}

// splitPath 切分路径为段，保留中间空段（非法 {service} 为空串时须可判定）。
func splitPath(p string) []string {
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// shellPages 是 §9.6 中不承诺 JSON 表示的 gateway 自有外壳页：
// 非 HTML 协商一律 404 envelope（GW12③）。/admin 是纯跳转路由，不在此列。
var shellPages = []string{"/", "/login", "/register", "/cart", "/supplier"}

// IsShellPage 供组合根在本地分派时复用同一份外壳页清单：
// 未命中 HTML 协商、或该端未登记该页（GW12③）均回 404 envelope。
func IsShellPage(pattern string) bool {
	return slices.Contains(shellPages, pattern)
}