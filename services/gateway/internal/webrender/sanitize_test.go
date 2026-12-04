package webrender

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSafeRichHTML_StripsAttackVectors(t *testing.T) {
	tests := []struct {
		name        string
		in          string
		wantAbsent  []string
		wantPresent []string
	}{
		{name: "script 标签", in: `<p>ok</p><script>alert(1)</script>`,
			wantAbsent: []string{"<script", "alert(1)"}, wantPresent: []string{"<p>ok</p>"}},
		{name: "事件处理器", in: `<p onclick="evil()" onmouseover="x()">text</p>`,
			wantAbsent: []string{"onclick", "onmouseover", "evil()"}, wantPresent: []string{"text"}},
		{name: "javascript 伪协议", in: `<a href="javascript:alert(1)">x</a>`,
			wantAbsent: []string{"javascript:", "alert(1)"}, wantPresent: []string{"x"}},
		{name: "vbscript 伪协议", in: `<a href="vbscript:msgbox(1)">x</a>`,
			wantAbsent: []string{"vbscript:", "msgbox"}, wantPresent: []string{"x"}},
		{name: "data URI 图片", in: `<img src="data:image/png;base64,AAAA" alt="a">keep`,
			wantAbsent: []string{"data:", "base64"}, wantPresent: []string{"keep"}},
		{name: "data URI 链接", in: `<a href="data:text/html,<script>">x</a>`,
			wantAbsent: []string{"data:"}, wantPresent: []string{"x"}},
		{name: "http 明文外链", in: `<a href="http://insecure.example/x">x</a>`,
			wantAbsent: []string{"http://insecure.example"}, wantPresent: []string{"x"}},
		{name: "mailto 外链", in: `<a href="mailto:a@b.c">x</a>`,
			wantAbsent: []string{"mailto:"}, wantPresent: []string{"x"}},
		{name: "大小写与空白变体伪协议", in: `<a href="JaVaScRiPt:alert(1)">x</a>`,
			wantAbsent: []string{"alert(1)"}, wantPresent: []string{"x"}},
		{name: "iframe", in: `<iframe src="https://evil.example"></iframe><p>keep</p>`,
			wantAbsent: []string{"<iframe", "evil.example"}, wantPresent: []string{"<p>keep</p>"}},
		{name: "object 与 embed", in: `<object data="https://evil.example/a.swf"></object><embed src="https://evil.example/b.swf"><p>safe</p>`,
			wantAbsent: []string{"<object", "<embed", "evil.example"}, wantPresent: []string{"<p>safe</p>"}},
		{name: "form 与 input", in: `<form action="https://evil.example"><input name="x" value="1"></form><p>kept</p>`,
			wantAbsent: []string{"<form", "<input", "evil.example"}, wantPresent: []string{"<p>kept</p>"}},
		{name: "协议相对 URL 拒绝", in: `<a href="//evil.example/phish">link</a><img src="//evil.example/a.png" alt="a">`,
			wantAbsent: []string{"//evil.example", "evil.example"}, wantPresent: []string{"link"}},
		{name: "style 标签与属性", in: `<style>body{}</style><p style="color:red">x</p>`,
			wantAbsent: []string{"<style", "style=", "color:red"}, wantPresent: []string{"x"}},
		{name: "class id name 属性", in: `<p class="c" id="i" name="n" data-x="1">x</p>`,
			wantAbsent: []string{"class=", "id=", "name=", "data-x"}, wantPresent: []string{"x"}},
		{name: "img 只留白名单属性", in: `<img src="https://ok.example/a.png" alt="a" width="10" height="20" title="t" class="c" onerror="evil()">`,
			wantAbsent:  []string{"onerror", "title=", "class=", "evil()"},
			wantPresent: []string{`src="https://ok.example/a.png"`, `alt="a"`, `width="10"`, `height="20"`}},
		{name: "https 外链保留并强加 rel", in: `<a href="https://ok.example/p">x</a>`,
			wantPresent: []string{`href="https://ok.example/p"`, `rel="noopener noreferrer nofollow"`}},
		{name: "站内相对路径保留", in: `<a href="/api/v1/products/1">x</a>`,
			wantPresent: []string{`href="/api/v1/products/1"`, `rel="noopener noreferrer nofollow"`}},
		{name: "已有 rel 被覆盖", in: `<a href="https://ok.example" rel="opener">x</a>`,
			wantAbsent: []string{`rel="opener"`}, wantPresent: []string{`rel="noopener noreferrer nofollow"`}},
		{name: "纯文本保留", in: `hello &amp; welcome`, wantPresent: []string{"hello", "welcome"}},
		{name: "空串", in: ``, wantPresent: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := string(safeRichHTML(tt.in))
			for _, absent := range tt.wantAbsent {
				assert.NotContains(t, got, absent, "输出 %q", got)
			}
			for _, present := range tt.wantPresent {
				assert.Contains(t, got, present, "输出 %q", got)
			}
		})
	}
}

// TestTemplateHTMLOnlyInSafeRichHTML 是 GW9a② 的 AST 守护：
// 包内除 safeRichHTML 外出现 template.HTML( 即失败。
func TestTemplateHTMLOnlyInSafeRichHTML(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var offenders []string
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Clean(e.Name())
		file, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err)
		checked++
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HTML" {
				return true
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok || pkgIdent.Name != "template" {
				return true
			}
			fn := enclosingFunc(file, call.Pos())
			if fn != "safeRichHTML" {
				offenders = append(offenders, path+":"+fn)
			}
			return true
		})
	}
	require.Positive(t, checked, "AST 守护未扫到任何源文件")
	assert.Empty(t, offenders, "template.HTML( 只允许出现在 safeRichHTML")
}

func enclosingFunc(file *ast.File, pos token.Pos) string {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Pos() <= pos && pos <= fn.End() {
			return fn.Name.Name
		}
	}
	return "<top-level>"
}

// TestNoTextTemplate 守住 GW9a①：禁 text/template。
func TestNoTextTemplate(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Clean(e.Name()))
		require.NoError(t, err)
		assert.NotContains(t, string(raw), `"text/template"`, "%s 不得 import text/template", e.Name())
	}
}
