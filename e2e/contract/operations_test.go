package contract

import (
	"net/http"
	"strings"
	"testing"
)

// §九 端点总表的允许角色矩阵（阶段 8 §8.2）。唯一权威源 = requirements.md §九 各行角色列；
// 本表只搬角色列与路径模板，不复制需求内容。tmpl 用于 coverage.Bind（与阶段 0 清单同键），
// 请求时经 resolvePath 代入本轮真实资源 ID。

type opRole struct {
	method string
	tmpl   string
	roles  []string // §九 角色列：公 / 登录 / C / S / I / A / SA / SUP 的集合
}

// 角色缩写 → claim 取值。
var roleAbbrev = map[string]string{
	"C": roleCustomer, "S": roleSales, "I": roleInspector,
	"A": roleAdmin, "SA": roleSeniorAdmin, "SUP": roleSupplier,
}

func roles(abbrevs ...string) []string {
	out := make([]string, 0, len(abbrevs))
	for _, a := range abbrevs {
		if a == rolePublic || a == roleLoggedIn {
			out = append(out, a)
			continue
		}
		out = append(out, roleAbbrev[a])
	}
	return out
}

// allRoles 是「登录」的展开：六角色两两互不包含（GC54 仅 admin ⊇ senior_admin 的放行方向）。
var allRoles = []string{roleCustomer, roleSales, roleInspector, roleAdmin, roleSeniorAdmin, roleSupplier}

var opRoles = []opRole{
	// 9.1 user-svc（33）
	{http.MethodGet, "/api/v1/admin/certificates", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/certificates/verify", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/certificates/{cert_id}/revoke", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/customers", roles("S", "A", "SA")},
	{http.MethodGet, "/api/v1/admin/customers/{id}", roles("S", "A", "SA")},
	{http.MethodPut, "/api/v1/admin/customers/{id}/sales", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/employees", roles("SA")},
	{http.MethodPost, "/api/v1/admin/employees", roles("SA")},
	{http.MethodGet, "/api/v1/admin/employees/options", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/employees/{id}", roles("SA")},
	{http.MethodPut, "/api/v1/admin/employees/{id}", roles("SA")},
	{http.MethodPost, "/api/v1/admin/employees/{id}/reset-password", roles("SA")},
	{http.MethodPost, "/api/v1/admin/employees/{id}/status", roles("SA")},
	{http.MethodGet, "/api/v1/admin/suppliers", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/suppliers/{id}", roles("A", "SA")},
	{http.MethodPut, "/api/v1/admin/suppliers/{id}", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/suppliers/{id}/approve", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/suppliers/{id}/reject", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/suppliers/{id}/status", roles("A", "SA")},
	{http.MethodPut, "/api/v1/admin/suppliers/{id}/tags", roles("A", "SA")},
	{http.MethodDelete, "/api/v1/admin/suppliers/{id}/tags/{category}", roles("A", "SA")},
	{http.MethodGet, "/api/v1/auth/challenge", roles(rolePublic)},
	{http.MethodPost, "/api/v1/auth/change-password", roles(roleLoggedIn)},
	{http.MethodPost, "/api/v1/auth/login", roles(rolePublic)},
	{http.MethodPost, "/api/v1/auth/logout", roles(roleLoggedIn)},
	{http.MethodPost, "/api/v1/auth/otp/send", roles(rolePublic)},
	{http.MethodPost, "/api/v1/auth/password-reset", roles(rolePublic)},
	{http.MethodPost, "/api/v1/auth/password-reset/otp/send", roles(rolePublic)},
	{http.MethodPost, "/api/v1/auth/refresh", roles(rolePublic)},
	{http.MethodPost, "/api/v1/auth/register", roles(rolePublic)},
	{http.MethodGet, "/api/v1/users/me", roles(roleLoggedIn)},
	{http.MethodPost, "/api/v1/users/me/certificate/reissue", roles(roleLoggedIn)},
	{http.MethodPut, "/api/v1/users/me/name", roles(roleLoggedIn)},

	// 9.2 product-svc（22）
	{http.MethodGet, "/api/v1/admin/coupon-templates", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/coupon-templates", roles("A", "SA")},
	{http.MethodDelete, "/api/v1/admin/coupon-templates/{id}", roles("A", "SA")},
	{http.MethodPut, "/api/v1/admin/coupon-templates/{id}", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/coupons/issue", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/coupons/stats", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/coupons/usages", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/media", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/media/presign", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/products", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/products", roles("A", "SA")},
	{http.MethodDelete, "/api/v1/admin/products/{id}", roles("A", "SA")},
	{http.MethodGet, "/api/v1/admin/products/{id}", roles("A", "SA")},
	{http.MethodPut, "/api/v1/admin/products/{id}", roles("A", "SA")},
	{http.MethodPost, "/api/v1/admin/products/{id}/status", roles("A", "SA")},
	{http.MethodGet, "/api/v1/categories", roles(rolePublic)},
	{http.MethodGet, "/api/v1/coupons/available", roles("C")},
	{http.MethodGet, "/api/v1/products", roles(rolePublic)},
	{http.MethodGet, "/api/v1/products/{id}", roles(rolePublic)},
	{http.MethodGet, "/api/v1/promotions", roles(rolePublic)},
	{http.MethodGet, "/api/v1/sales/coupon-templates", roles("S")},
	{http.MethodPost, "/api/v1/sales/coupons/issue", roles("S")},

	// 9.3 order-svc（25）
	{http.MethodGet, "/api/v1/admin/ops/payment-reopen-exhausted", roles("SA")},
	{http.MethodGet, "/api/v1/admin/ops/saga-compensations", roles("SA")},
	{http.MethodPost, "/api/v1/admin/ops/saga-compensations/{id}/replay", roles("SA")},
	{http.MethodGet, "/api/v1/admin/ops/stuck-orders", roles("SA")},
	{http.MethodPost, "/api/v1/admin/ops/stuck-orders/{id}/finish", roles("SA")},
	{http.MethodPost, "/api/v1/cashier/{payment_no}/cancel", roles("C")},
	{http.MethodPost, "/api/v1/cashier/{payment_no}/confirm", roles("C")},
	{http.MethodGet, "/api/v1/orders", roles(roleLoggedIn)},
	{http.MethodPost, "/api/v1/orders", roles("C")},
	{http.MethodGet, "/api/v1/orders/{id}", roles("C", "S", "I", "SUP", "A", "SA")},
	{http.MethodPost, "/api/v1/orders/{id}/acceptance", roles("C")},
	{http.MethodPut, "/api/v1/orders/{id}/assignment", roles("A", "SA")},
	{http.MethodPost, "/api/v1/orders/{id}/cancel", roles("C", "A", "SA")},
	{http.MethodGet, "/api/v1/orders/{id}/contract", roles("C")},
	{http.MethodPost, "/api/v1/orders/{id}/contract/signatures", roles("C")},
	{http.MethodGet, "/api/v1/orders/{id}/media/download", roles("C", "S", "I", "SUP", "A", "SA")},
	{http.MethodPost, "/api/v1/orders/{id}/media/presign", roles("I", "S", "A", "SA")},
	{http.MethodPost, "/api/v1/orders/{id}/payments", roles("C")},
	{http.MethodGet, "/api/v1/orders/{id}/payments/latest", roles("C", "S", "I", "SUP", "A", "SA")},
	{http.MethodPost, "/api/v1/orders/{id}/production", roles("I")},
	{http.MethodPost, "/api/v1/orders/{id}/progress", roles("I")},
	{http.MethodPost, "/api/v1/orders/{id}/qc", roles("I")},
	{http.MethodPost, "/api/v1/orders/{id}/shipment", roles("S", "A", "SA")},
	{http.MethodPost, "/api/v1/orders/{id}/shipment/bl", roles("S", "A", "SA")},
	{http.MethodGet, "/api/v1/payments/{payment_no}", roles("C")},

	// 9.4 sourcing-svc（7）
	{http.MethodGet, "/api/v1/sourcing", roles("A", "SA", "S", "SUP")},
	{http.MethodGet, "/api/v1/sourcing/bids", roles("SUP")},
	{http.MethodGet, "/api/v1/sourcing/suppliers", roles("SA")},
	{http.MethodGet, "/api/v1/sourcing/suppliers/stats", roles("A", "SA")},
	{http.MethodGet, "/api/v1/sourcing/{id}", roles("A", "SA", "S", "SUP")},
	{http.MethodPost, "/api/v1/sourcing/{id}/bids", roles("SUP")},
	{http.MethodPost, "/api/v1/sourcing/{id}/select", roles("SA")},

	// 9.5 notify-svc（18）
	{http.MethodGet, "/api/v1/conversations", roles(roleLoggedIn)},
	{http.MethodGet, "/api/v1/conversations/unread-count", roles(roleLoggedIn)},
	{http.MethodGet, "/api/v1/conversations/{id}/messages", roles("C", "S")},
	{http.MethodPost, "/api/v1/conversations/{id}/read", roles("C", "S")},
	{http.MethodGet, "/api/v1/notifications", roles(roleLoggedIn)},
	{http.MethodPost, "/api/v1/notifications/read-all", roles(roleLoggedIn)},
	{http.MethodGet, "/api/v1/notifications/unread-count", roles(roleLoggedIn)},
	{http.MethodPost, "/api/v1/notifications/{id}/read", roles(roleLoggedIn)},

	// 9.6 gateway（8）
	{http.MethodGet, "/api/docs", roles(rolePublic)},
	{http.MethodGet, "/api/docs/openapi.json", roles(rolePublic)},
	{http.MethodGet, "/api/v1/admin/audit-logs", roles("SA")},
	{http.MethodGet, "/api/v1/cashier/{payment_no}", roles("C")},
	{http.MethodGet, "/api/v1/dashboard", roles("S", "I", "A", "SA")},
	{http.MethodGet, "/health", roles(rolePublic)},
	{http.MethodGet, "/metrics", roles(rolePublic)},
	{http.MethodGet, "/ready", roles(rolePublic)},
}

// deadLetterServices 是 §九⑥ 的 {service} 白名单（五合法服务）。
var deadLetterServices = []string{"order-svc", "user-svc", "sourcing-svc", "product-svc", "notify-svc"}

// deadLetterOps 把死信两行按五服务展开（阶段 0 清单已展开，本表与之同键）。
func deadLetterOps() []opRole {
	var out []opRole
	for _, svc := range deadLetterServices {
		out = append(out,
			opRole{http.MethodGet, "/api/v1/admin/ops/" + svc + "/dead-letters", roles("SA")},
			opRole{http.MethodPost, "/api/v1/admin/ops/" + svc + "/dead-letters/{id}/replay", roles("SA")},
		)
	}
	return out
}

// ssrStaticOps 是 openapi_diff 排除但须单独登记的 8 个 SSR/static 路径（§9.6 页面表）。
var ssrStaticOps = []opRole{
	{http.MethodGet, "/", roles(rolePublic)},
	{http.MethodGet, "/login", roles(rolePublic)},
	{http.MethodGet, "/register", roles(rolePublic)},
	{http.MethodGet, "/cart", roles(rolePublic)},
	{http.MethodGet, "/admin", roles(roleLoggedIn)},
	{http.MethodGet, "/supplier", roles("SUP")},
	{http.MethodGet, "/static/vendor/*", roles(rolePublic)},
	{http.MethodGet, "/static/app/*", roles(rolePublic)},
}

// wsOp 是 GET /ws/chat 握手（直连 notify :8089，不经 gateway）。
var wsOp = opRole{http.MethodGet, "/ws/chat", roles(roleLoggedIn)}

// allOpRoles 返回 122 条入口的角色矩阵（113 OpenAPI + 8 SSR/static + 1 WS）。
func allOpRoles() []opRole {
	out := make([]opRole, 0, 122)
	out = append(out, opRoles...)
	out = append(out, deadLetterOps()...)
	out = append(out, ssrStaticOps...)
	out = append(out, wsOp)
	return out
}

// isPublic 判断该 operation 是否公开（角色列含「公」）。
func (o opRole) isPublic() bool {
	for _, r := range o.roles {
		if r == rolePublic {
			return true
		}
	}
	return false
}

// allowedRoles 展开「登录」为六角色。
func (o opRole) allowedRoles() []string {
	var out []string
	for _, r := range o.roles {
		if r == roleLoggedIn {
			out = append(out, allRoles...)
			continue
		}
		if r != rolePublic {
			out = append(out, r)
		}
	}
	return out
}

// deniedRoles 返回明确拒绝的角色（不在允许集合内）。admin 隐含放行 senior_admin（GC54），
// 故允许集合含 admin 时 senior_admin 不算拒绝角色。
func (o opRole) deniedRoles() []string {
	allowed := map[string]bool{}
	for _, r := range o.allowedRoles() {
		allowed[r] = true
	}
	if allowed[roleAdmin] {
		allowed[roleSeniorAdmin] = true
	}
	var out []string
	for _, r := range allRoles {
		if !allowed[r] {
			out = append(out, r)
		}
	}
	return out
}

// resolvePath 把 §九 路径模板代入本轮真实资源 ID（按路径前缀判定 {id} 的实体类别）。
func (s *contractSetup) resolvePath(t *testing.T, tmpl string) string {
	t.Helper()
	r := s.res
	rep := map[string]string{
		"{cert_id}":    s.fx.CustomerA.CertID,
		"{payment_no}": r.orderA.PaymentNo,
		"{category}":   "bone-china",
		"{service}":    "order-svc",
	}
	switch {
	case strings.HasPrefix(tmpl, "/api/v1/admin/customers"):
		rep["{id}"] = s.fx.CustomerA.UserID
	case strings.HasPrefix(tmpl, "/api/v1/admin/employees"):
		rep["{id}"] = r.dispEmployee.UserID
	case strings.HasPrefix(tmpl, "/api/v1/admin/suppliers"):
		rep["{id}"] = r.dispSupplier.UserID
	case strings.HasPrefix(tmpl, "/api/v1/admin/products"):
		rep["{id}"] = r.product.ProductID
	case strings.HasPrefix(tmpl, "/api/v1/admin/coupon-templates"):
		rep["{id}"] = r.couponTplID
	case strings.HasPrefix(tmpl, "/api/v1/admin/ops/stuck-orders"):
		rep["{id}"] = r.orderA.OrderID
	case strings.HasPrefix(tmpl, "/api/v1/admin/ops/saga-compensations"):
		rep["{id}"] = "00000000-0000-4000-8000-000000000000"
	case strings.Contains(tmpl, "/dead-letters"):
		rep["{id}"] = "00000000-0000-4000-8000-000000000000"
	case strings.HasPrefix(tmpl, "/api/v1/orders"):
		rep["{id}"] = r.orderA.OrderID
	case strings.HasPrefix(tmpl, "/api/v1/sourcing"):
		s.ensureSourcing(t)
		rep["{id}"] = r.sourcingID
	case strings.HasPrefix(tmpl, "/api/v1/conversations"):
		rep["{id}"] = r.convID
	case strings.HasPrefix(tmpl, "/api/v1/notifications"):
		rep["{id}"] = r.notifID
	case strings.HasPrefix(tmpl, "/api/v1/products/"):
		rep["{id}"] = r.product.ProductID
	}
	out := tmpl
	for k, v := range rep {
		out = strings.ReplaceAll(out, k, v)
	}
	if strings.Contains(out, "{") {
		t.Fatalf("路径模板未完全代入: %s → %s", tmpl, out)
	}
	return out
}

// staticSample 把 SSR/static 通配路径代入一个真实存在的资源。
func staticSample(tmpl string) string {
	switch tmpl {
	case "/static/vendor/*":
		return "/static/vendor/htmx.min.js"
	case "/static/app/*":
		return "/static/app/ws.js"
	}
	return tmpl
}
