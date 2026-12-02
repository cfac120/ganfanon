package proxy

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requirementsPath 是 §九 权威源相对本包的位置（services/gateway/internal/proxy → 仓库根）。
const requirementsPath = "../../../../docs/superpowers/requirements.md"

// deadLetterServices 是 §九 通用约定 ⑥ 登记的 {service} 白名单（恰五个，无 ca-svc）。
var deadLetterServices = []string{"order-svc", "user-svc", "sourcing-svc", "product-svc", "notify-svc"}

var (
	section9Re = regexp.MustCompile(`^### 9\.[1-6]\b`)
	nextHeadRe = regexp.MustCompile(`^(## |### )`)
	backtickRe = regexp.MustCompile("`([^`]+)`")
)

// parseSection9 解析 §9.1–§9.6 的端点表，返回 "METHOD PATH" 集合。
//
// 规则（与计划组件 04 的契约口径逐字对应）：
//   - 只取行首为 "|" 的表格行，跳过表头与分隔行；blockquote（"> |"）里的
//     partial 例外表与补充说明不是端点定义，天然排除；
//   - 一格多路径（`/health` `/ready` `/metrics`）逐个拆分；
//   - {service} 行按五服务白名单展开；
//   - 排除不经 gateway 的 GET /ws/chat 与通配行 "* /api/v1/**"。
func parseSection9(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(requirementsPath))
	require.NoError(t, err, "§九 权威源缺失，契约测试无法执行")
	lines := strings.Split(string(raw), "\n")

	set := make(map[string]struct{})
	inSection := false
	for _, line := range lines {
		if section9Re.MatchString(line) {
			inSection = true
			continue
		}
		if inSection && nextHeadRe.MatchString(line) {
			inSection = false
			continue
		}
		if !inSection || !strings.HasPrefix(line, "|") {
			continue
		}
		cells := splitRow(line)
		if len(cells) < 2 {
			continue
		}
		method := strings.TrimSpace(cells[0])
		if method == "方法" || strings.HasPrefix(method, "---") || method == "*" {
			continue // 表头 / 分隔行 / 通配行
		}
		for _, m := range backtickRe.FindAllStringSubmatch(cells[1], -1) {
			path := m[1]
			if i := strings.IndexAny(path, "?#"); i >= 0 {
				path = path[:i]
			}
			if path == "/ws/chat" {
				continue // 不经 gateway（N1 / DP1b）
			}
			if strings.Contains(path, "{service}") {
				for _, svc := range deadLetterServices {
					set[method+" "+strings.ReplaceAll(path, "{service}", svc)] = struct{}{}
				}
				continue
			}
			set[method+" "+path] = struct{}{}
		}
	}
	require.NotEmpty(t, set, "§九 解析结果为空，说明解析器与文档形态不符")
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// splitRow 按未转义的 "|" 切分表格行（备注列含 `\|` 转义竖线，不得误切）。
func splitRow(line string) []string {
	var cells []string
	var cur strings.Builder
	escaped := false
	for _, r := range strings.TrimPrefix(line, "|") {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == '|':
			cells = append(cells, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	cells = append(cells, cur.String())
	return cells
}

// TestRouteTableMatchesSection9 双向集合相等：路由表相对 §九 无缺失、无额外。
func TestRouteTableMatchesSection9(t *testing.T) {
	doc := parseSection9(t)

	registered := make([]string, 0, len(RegisterRoutes()))
	seen := make(map[string]struct{})
	for _, r := range RegisterRoutes() {
		key := r.Method + " " + r.Pattern
		_, dup := seen[key]
		assert.False(t, dup, "路由表重复登记 %s", key)
		seen[key] = struct{}{}
		registered = append(registered, key)
	}
	slices.Sort(registered)

	assert.Equal(t, len(doc), len(registered), "路由条数与 §九 不一致")
	assert.Empty(t, difference(doc, registered), "§九 有而路由表缺失")
	assert.Empty(t, difference(registered, doc), "路由表有而 §九 未登记")
}

func difference(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}