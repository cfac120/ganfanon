package webrender

import (
	"html/template"
	"net/url"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// richTextPolicy 是 GC38 / GW9a 的富文本白名单，启动期构建一次。
// 以 UGCPolicy 为基线再收紧：只允许 https 与站内相对路径，
// **不调用 AllowDataURIImages**——全部 data: URI（含图片）一律剥离。
var richTextPolicy = buildRichTextPolicy()

func buildRichTextPolicy() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(true)
	p.AllowURLSchemes("https")
	return p
}

// forbiddenAttrs 是 GW9a② 明令删除的四个属性（样式与选择器钩子）。
var forbiddenAttrs = map[string]struct{}{
	"style": {}, "class": {}, "id": {}, "name": {},
}

// imgAllowedAttrs 是 img 的唯一属性白名单。
var imgAllowedAttrs = map[string]struct{}{
	"src": {}, "alt": {}, "width": {}, "height": {},
}

// safeRichHTML 是包内**唯一**的 template.HTML 产出点（AST 守护见 sanitize_test.go）。
// 仅用于 products.description；其余一切上游字段交 html/template 自动转义。
//
// 顺序不可颠倒：先 bluemonday 白名单净化，再以 x/net/html 删属性 / 收紧 img /
// 强加链接 rel，最后才标记为可信 HTML。合同原文不走本函数（GW9a③ 冻结文档例外）。
func safeRichHTML(raw string) template.HTML {
	cleaned := richTextPolicy.Sanitize(raw)
	stripped, err := stripRichAttributes(cleaned)
	if err != nil {
		// 解析失败不得输出未净化内容：退化为转义纯文本（仍是安全表示）。
		return template.HTML(template.HTMLEscapeString(cleaned))
	}
	return template.HTML(stripped)
}

// stripRichAttributes 在 DOM 上执行属性收紧，并把 body 子节点渲染回片段
// （html.Parse 会补 html/head/body 骨架，不能整树输出）。
func stripRichAttributes(fragment string) (string, error) {
	doc, err := html.Parse(strings.NewReader(fragment))
	if err != nil {
		return "", err
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			n.Attr = filterAttrs(n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	var buf strings.Builder
	body := findBody(doc)
	if body == nil {
		return "", nil
	}
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&buf, c); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

func filterAttrs(n *html.Node) []html.Attribute {
	kept := make([]html.Attribute, 0, len(n.Attr))
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if _, banned := forbiddenAttrs[key]; banned {
			continue
		}
		if strings.HasPrefix(key, "on") {
			continue // 事件处理器：纵深防御，bluemonday 已剥离
		}
		if key == "rel" {
			continue // 统一重设，不信任上游取值
		}
		if n.DataAtom == atom.Img {
			if _, ok := imgAllowedAttrs[key]; !ok {
				continue
			}
		}
		if (key == "href" || key == "src") && isDisallowedURL(a.Val) {
			continue
		}
		kept = append(kept, a)
	}
	if n.DataAtom == atom.A {
		kept = append(kept, html.Attribute{Key: "rel", Val: "noopener noreferrer nofollow"})
	}
	return kept
}

// isDisallowedURL 剥离 javascript: / vbscript: / 全部 data:，并且**只放行 https 绝对 URL
// 与站内相对路径**。bluemonday 的 AllowURLSchemes 是向既有集合追加而非替换，
// UGCPolicy 自带的 http / mailto 不会被 AllowURLSchemes("https") 移除，
// 故必须在此显式收紧（GW9a②：只允许 https 与站内相对路径）。
func isDisallowedURL(value string) bool {
	v := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' || r == 0 {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	lower := strings.ToLower(v)
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "vbscript:") || strings.HasPrefix(lower, "data:") {
		return true
	}
	// 拒绝协议相对 URL（//evil.example）：它不是站内相对路径，会指向任意外部域名（GW9a④）。
	if strings.HasPrefix(v, "//") {
		return true
	}
	// 站内相对路径 / 锚点 / 查询串：无 scheme，放行。
	if strings.HasPrefix(v, "/") || strings.HasPrefix(v, "#") || strings.HasPrefix(v, "?") || !strings.Contains(v, ":") {
		return false
	}
	u, err := url.Parse(v)
	if err != nil {
		return true
	}
	return !strings.EqualFold(u.Scheme, "https")
}

func findBody(n *html.Node) *html.Node {
	if n.Type == html.ElementNode && n.DataAtom == atom.Body {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findBody(c); found != nil {
			return found
		}
	}
	return nil
}
