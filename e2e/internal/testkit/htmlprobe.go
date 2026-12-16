package testkit

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
)

// xssVector 是 GW9a ⑤ 必测向量。按标签 / 属性边界匹配，不做裸子串匹配——
// 裸匹配 "id=" / "name=" / "style=" 会命中 data-id=、?name=、正文里的 "style=x" 等正常内容。
type xssVector struct {
	name string
	re   *regexp.Regexp
}

var xssVectors = []xssVector{
	{"<script>", regexp.MustCompile(`(?i)<\s*script\b`)},
	{"<img onerror>（事件属性）", regexp.MustCompile(`(?i)<\s*[a-z][^>]*\son[a-z]+\s*=`)},
	{`<a href="javascript:">`, regexp.MustCompile(`(?i)\b(?:href|src|action|formaction)\s*=\s*["']?\s*j\s*a\s*v\s*a\s*s\s*c\s*r\s*i\s*p\s*t\s*:`)},
	{`<img src="data:image/...">（data: URL）`, regexp.MustCompile(`(?i)\b(?:href|src)\s*=\s*["']?\s*d\s*a\s*t\s*a\s*:`)},
	{"<iframe> / <object> / <embed>", regexp.MustCompile(`(?i)<\s*(?:iframe|object|embed)\b`)},
	{"style= / id= / name= 属性", regexp.MustCompile(`(?i)<\s*[a-z][^>]*\s(?:style|id|name)\s*=`)},
	{"<form> / <input>", regexp.MustCompile(`(?i)<\s*(?:form|input)\b`)},
}

// XSSVectorNames 返回 GW9a ⑤ 必测向量的名称清单（逐向量断言时遍历用）。
func XSSVectorNames() []string {
	out := make([]string, 0, len(xssVectors))
	for _, v := range xssVectors {
		out = append(out, v.name)
	}
	return out
}

// FindUnsanitizedVector 返回渲染结果中首个未被剥离的 GW9a ⑤ 向量名称；全部已剥离时 ok=false。
// 只返回向量名称，不回显 HTML 内容。
func FindUnsanitizedVector(htmlText string) (string, bool) {
	for _, v := range xssVectors {
		if v.re.MatchString(htmlText) {
			return v.name, true
		}
	}
	return "", false
}

// CheckHTMLSanitized 断言渲染结果不含 GW9a ⑤ 必测向量（安全基线②：经真实 gateway 渲染后被剥离）。
func CheckHTMLSanitized(htmlText string) error {
	if name, ok := FindUnsanitizedVector(htmlText); ok {
		return fmt.Errorf("HTML 含未剥离的 GW9a⑤ 向量「%s」", name)
	}
	return nil
}

// CheckTextPreserved 断言正文文本保留（剥离向量不丢正文）。html/template 会转义 & < > " '
// （如 AT&amp;T、&#34;），故对渲染结果做实体反转义后再比对，各种转义形态均视为保留。
func CheckTextPreserved(htmlText, text string) error {
	if strings.Contains(htmlText, text) || strings.Contains(html.UnescapeString(htmlText), text) {
		return nil
	}
	return fmt.Errorf("正文文本未保留（期望长度=%d）", len(text))
}

// ---- Expect* 薄包装（失败即 t.Fatal；错误信息只含向量名与期望文本，不回显渲染结果）----

func ExpectHTMLSanitized(t *testing.T, htmlText string) {
	t.Helper()
	if err := CheckHTMLSanitized(htmlText); err != nil {
		t.Fatal(err)
	}
}

func ExpectTextPreserved(t *testing.T, htmlText, text string) {
	t.Helper()
	if err := CheckTextPreserved(htmlText, text); err != nil {
		t.Fatal(err)
	}
}
