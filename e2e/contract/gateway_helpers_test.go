package contract

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// Gateway 断言 helper：SSR cookie 形态、CSP 指令集、Dashboard 排序键与公开价读取。

// findCookie 从响应 Set-Cookie 中取指定名的 cookie（不存在即 Fatal）。
func findCookie(t *testing.T, resp *testkit.RawResponse, name string) *http.Cookie {
	t.Helper()
	r := &http.Response{Header: resp.Header}
	for _, c := range r.Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("响应缺 %s cookie（GC55 要求登录/刷新补发 SSR 会话 cookie）", name)
	return nil
}

// assertCookieCleared 断言 logout / 改密清除 SSR cookie（Max-Age<=0 或过期时刻在过去）。
func assertCookieCleared(t *testing.T, resp *testkit.RawResponse, name string) {
	t.Helper()
	r := &http.Response{Header: resp.Header}
	for _, c := range r.Cookies() {
		if c.Name != name {
			continue
		}
		if c.MaxAge < 0 || c.Value == "" || (!c.Expires.IsZero() && c.Expires.Before(time.Now())) {
			return
		}
		t.Fatalf("%s cookie 未被清除: MaxAge=%d valueLen=%d", name, c.MaxAge, len(c.Value))
	}
	t.Fatalf("响应缺清除 %s 的 Set-Cookie", name)
}

// tamperCookie 破坏 cookie 的 HMAC 完整性（篡改后须按未登录处理）。
// **不能只翻转末位字符**：base64 末组可能只有部分位有效（如 3 字符组的第 3 字符低 2 位被忽略），
// 'A'↔'B' 恰好只改被忽略位时解码字节不变、HMAC 仍成立——表现为偶发假通过。
// 这里同时改首字符并追加一段，保证解码字节与长度都变化。
func tamperCookie(v string) string {
	if v == "" {
		return "tampered"
	}
	b := []byte(v)
	if b[0] == 'A' {
		b[0] = 'B'
	} else {
		b[0] = 'A'
	}
	out := string(b) + "tamper"
	if out == v {
		panic("tamperCookie 未改变原值")
	}
	return out
}

// assertCSP 逐条断言 GW15 的 8 条 CSP 指令（含本地 connect-src 例外）。
func assertCSP(t *testing.T, resp *testkit.RawResponse) {
	t.Helper()
	csp := resp.Header.Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("HTML 表示缺 Content-Security-Policy")
	}
	directives := map[string]string{}
	for _, part := range strings.Split(csp, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Fields(part)
		directives[fields[0]] = strings.Join(fields[1:], " ")
	}
	want := map[string]string{
		"default-src":     "'self'",
		"script-src":      "'self' 'unsafe-inline'",
		"style-src":       "'self' 'unsafe-inline'",
		"frame-ancestors": "'none'",
		"base-uri":        "'self'",
	}
	for k, v := range want {
		if directives[k] != v {
			t.Fatalf("CSP %s = %q, want %q", k, directives[k], v)
		}
	}
	if strings.Contains(directives["script-src"], "'unsafe-eval'") {
		t.Fatal("CSP script-src 不得含 'unsafe-eval'（前端库一律 CSP 构建）")
	}
	// img-src 'self' <S3 origin> data:；media-src <S3 origin>；connect-src 含 'self'/wss://<host>/<S3 origin>/本地 ws 例外。
	for _, k := range []string{"img-src", "media-src", "connect-src"} {
		if directives[k] == "" {
			t.Fatalf("CSP 缺 %s 指令", k)
		}
	}
	if !strings.Contains(directives["img-src"], "'self'") || !strings.Contains(directives["img-src"], "data:") {
		t.Fatalf("CSP img-src 须含 'self' 与 data:（FW15 本地预览）: %q", directives["img-src"])
	}
	// <S3 origin> 逐指令核对：gallery 图直取对象存储靠 img-src，漏掉时页面图被 CSP 拦截而 media-src 仍通过。
	for _, k := range []string{"img-src", "media-src"} {
		if !strings.Contains(directives[k], "http://localhost:9000") {
			t.Fatalf("CSP %s 须含 <S3 origin>（GW15）: %q", k, directives[k])
		}
	}
	cs := directives["connect-src"]
	for _, need := range []string{"'self'", "wss://", "http://localhost:9000", "ws://localhost:8089"} {
		if !strings.Contains(cs, need) {
			t.Fatalf("CSP connect-src 缺 %q: %q", need, cs)
		}
	}
	if len(directives) != 8 {
		t.Fatalf("GW15 共 8 条指令, got %d: %v", len(directives), directives)
	}
}

var expectedRegionNames = map[int]string{
	1: "East Asia", 2: "Southeast Asia", 3: "Middle East", 4: "Western Europe",
	5: "Central Eastern Europe", 6: "North America", 7: "South America", 8: "Africa", 9: "Oceania",
}

// identityKey 取排序决胜键的可比较文本（region_id 数值 / 其余字符串）。
func identityKey(row map[string]any, key string) string {
	v := row[key]
	if v == nil {
		return ""
	}
	switch n := v.(type) {
	case float64:
		return fmt.Sprintf("%020d", int64(n))
	case string:
		// protojson 的 int64 为字符串：数值键按数值零填充，非数值键原样。
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return fmt.Sprintf("%020d", i)
		}
		return n
	}
	return ""
}

// publicPrice 读公开产品详情的展示价（price_from / skus[].price 口径以实测响应为准）。
func publicPrice(t *testing.T, resp *testkit.RawResponse) string {
	t.Helper()
	m := mapOf(t, resp)
	if v, ok := m["price_from"].(string); ok && v != "" {
		return v
	}
	if skus, ok := m["skus"].([]any); ok && len(skus) > 0 {
		if v, ok := skus[0].(map[string]any)["price"].(string); ok {
			return v
		}
	}
	t.Fatalf("公开产品详情缺展示价字段: %v", m)
	return ""
}

// htmlSection 取 data-testid=<name> 起、到下一个 data-testid 或 4000 字节为止的原始 HTML。
// 用于把断言限定在该区块内，避免整页裸匹配命中 base 布局自有内容。
func htmlSection(t *testing.T, body, testid string) string {
	t.Helper()
	marker := `data-testid="` + testid + `"`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("HTML 缺 data-testid=%s 区块", testid)
	}
	rest := body[i+len(marker):]
	if j := strings.Index(rest, `data-testid="`); j >= 0 {
		rest = rest[:j]
	}
	if len(rest) > 4000 {
		rest = rest[:4000]
	}
	return rest
}

func htmlSectionText(t *testing.T, body, testid string) string {
	t.Helper()
	tagRe := regexp.MustCompile(`<[^>]+>`)
	txt := tagRe.ReplaceAllString(htmlSection(t, body, testid), " ")
	return html.UnescapeString(txt)
}

// probeExpect 是 Compose 为 8 个业务容器配置的探针端点（docker-compose.yml healthcheck）。
// 容器 healthy 即该端点在其配置端口上真实可用——这是「gateway admin / 普通 REST / 独立 metrics」
// 三类端口的正向证据（宿主不可达不等于端点不存在）。
var probeExpect = map[string]string{
	"ceramic-gateway":      "9080/health",
	"ceramic-user-svc":     "8081/health",
	"ceramic-product-svc":  "8082/health",
	"ceramic-order-svc":    "8083/health",
	"ceramic-sourcing-svc": "8084/health",
	"ceramic-notify-svc":   "8089/health",
	"ceramic-payment-svc":  "9085/metrics",
	"ceramic-ca-svc":       "9086/metrics",
}

// assertProbePortsServe 只读采集容器健康状态与其 healthcheck 命令，断言 healthy 且探针端点与登记一致。
func assertProbePortsServe(t *testing.T) {
	t.Helper()
	for name, want := range probeExpect {
		out, err := exec.Command("docker", "inspect", "--format",
			"{{.State.Health.Status}}|{{json .Config.Healthcheck.Test}}", name).Output()
		if err != nil {
			t.Fatalf("读容器 %s 健康状态失败（须全栈运行）: %v", name, err)
		}
		parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 2)
		if len(parts) != 2 {
			t.Fatalf("容器 %s 健康状态输出形态不符", name)
		}
		if parts[0] != "healthy" {
			t.Fatalf("容器 %s 非 healthy（探针端点 %s 未真实可用）: %s", name, want, parts[0])
		}
		if !strings.Contains(parts[1], want) {
			t.Fatalf("容器 %s 的 healthcheck 未指向登记端点 %s: %s", name, want, parts[1])
		}
	}
}

// buildDashboardGroups 为 GW6 四维排序构造本轮前置数据（可构造的三个维度各 ≥3 个分组）：
//   - by_region：三个不同区域的新客户各下一单（不依赖 fixture 的随机区域）；
//   - by_sales：CustomerC（SalesB 名下）一单 + 新建销售名下客户一单，与 SalesA 并列成三个销售；
//   - by_category：stoneware / glass 两个在售产品各下一单，与 bone-china 并列成三个品类。
//
// by_supplier 的分组键是订单的 supplier_id，须截止后选定供应商后才有非空值——PR 线不可构造。
func (s *contractSetup) buildDashboardGroups(t *testing.T) {
	t.Helper()
	ctx, kit, fx := s.ctx, s.kit, s.fx
	for _, region := range []int{3, 5, 7} {
		cust, _, err := testkit.RegisterCustomer(ctx, kit, s.f, "ctdash-r"+strconv.Itoa(region),
			testkit.IdentitySpec{RegionID: region}, fx.SalesA.EmployeeNo)
		if err != nil {
			t.Fatalf("区域 %d 客户: %v", region, err)
		}
		s.newOrder(t, cust, s.res.product)
	}
	s.newOrder(t, fx.CustomerC, s.res.product)
	sales3, err := testkit.CreateEmployee(ctx, kit, fx.SeniorAdmin, s.f, roleSales, "ctdash-s3", testkit.IdentitySpec{Language: "en"})
	if err != nil {
		t.Fatalf("新建销售: %v", err)
	}
	cust3, _, err := testkit.RegisterCustomer(ctx, kit, s.f, "ctdash-c3", testkit.IdentitySpec{}, sales3.EmployeeNo)
	if err != nil {
		t.Fatalf("新销售名下客户: %v", err)
	}
	if got := s.readBackCustomer(t, s.admin, cust3.UserID); got.SalesID == nil || *got.SalesID != sales3.UserID {
		t.Fatalf("前置失败：客户未绑定到新销售: sales_id=%v want=%s", got.SalesID, sales3.UserID)
	}
	s.newOrder(t, cust3, s.res.product)
	for _, category := range []string{"stoneware", "glass"} {
		pf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
			Category: category, Pattern: "ct-dash-" + category + "-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "bowls", SizeLabel: "6in", BasePrice: "30.00", Moq: 1}},
		})
		if err != nil {
			t.Fatalf("建 %s 产品: %v", category, err)
		}
		if err := testkit.SetProductStatus(ctx, kit, s.admin, pf.ProductID, "on_sale"); err != nil {
			t.Fatalf("上架 %s 产品: %v", category, err)
		}
		s.newOrder(t, fx.CustomerA, pf)
	}
}

// assertPrometheusTargetsUp 断言两个 job 的 8 个抓取目标 up=1（观测接口，只读）。
func assertPrometheusTargetsUp(t *testing.T, kit *testkit.Kit) {
	t.Helper()
	samples, err := kit.PromQuery(context.Background(), `up{job=~"ceramic-services|ceramic-metrics-standalone"}`)
	if err != nil {
		t.Fatalf("Prometheus 查询 up: %v", err)
	}
	if len(samples) != 8 {
		t.Fatalf("两个 job 应共 8 个抓取目标, got %d", len(samples))
	}
	for _, sm := range samples {
		if sm.Value != "1" {
			t.Fatalf("抓取目标 %v up=%q, want 1", sm.Metric, sm.Value)
		}
	}
}
