package testkit

import (
	"strings"
	"testing"
)

func TestCheckHTMLSanitized_CleanPasses(t *testing.T) {
	for _, html := range []string{
		"<p>hello world</p>",
		// 正常属性与正文不得误报：data-id=、?name=x、data-name=、正文里的 style= 都不是 GW9a ⑤ 向量。
		`<div data-id="5" class="card" data-name="tile">Glazed porcelain tile</div>`,
		`<a href="/products?page=2&amp;name=vase" rel="noopener noreferrer nofollow">Next</a>`,
		`<p>The style=industrial look; username=admin; id=42</p>`,
		`<img src="https://cdn.example.com/a.jpg" alt="vase" width="800" height="600">`,
	} {
		if err := CheckHTMLSanitized(html); err != nil {
			t.Errorf("干净 HTML 应通过（%v）: %s", err, html)
		}
	}
}

// TestCheckHTMLSanitized_GW9aVectorsRejected GW9a ⑤ 必测向量逐个检出（未剥离即失败）。
func TestCheckHTMLSanitized_GW9aVectorsRejected(t *testing.T) {
	for _, v := range []struct{ name, html string }{
		{"<script>", `<script>alert(1)</script>`},
		{"<img onerror>", `<img src="x" onerror="alert(1)">`},
		{"<a href=javascript:>", `<a href="javascript:alert(1)">go</a>`},
		{"<img src=data:image>", `<img src="data:image/png;base64,AAAA">`},
		{"<iframe>", `<iframe src="https://evil.example"></iframe>`},
		{"<object>", `<object data="x"></object>`},
		{"<embed>", `<embed src="x">`},
		{"style=", `<p style="color:red">t</p>`},
		{"id=", `<p id="x">t</p>`},
		{"name=", `<p name="x">t</p>`},
		{"<form>", `<form action="/x"><button>go</button></form>`},
		{"<input>", `<input type="text">`},
	} {
		t.Run(v.name, func(t *testing.T) {
			if err := CheckHTMLSanitized(v.html); err == nil {
				t.Errorf("向量 %s 未被剥离，应检出", v.name)
			}
		})
	}
}

// TestCheckHTMLSanitized_ObfuscatedForms 大小写、标签内空白、属性值内换行、未加引号的向量同样检出。
func TestCheckHTMLSanitized_ObfuscatedForms(t *testing.T) {
	for _, html := range []string{
		"<SCRIPT>x</SCRIPT>",
		"< script >x</script>",
		`<IMG SRC=x ONERROR = "alert(1)">`,
		`<a href=javascript:alert(1)>x</a>`,
		"<a href=\"java\nscript:alert(1)\">x</a>",
		`<a href = 'data:text/html;base64,PHNjcmlwdD4='>x</a>`,
		`<p STYLE ="x">t</p>`,
	} {
		if err := CheckHTMLSanitized(html); err == nil {
			t.Errorf("变形向量应被检出: %q", html)
		}
	}
}

// TestFindUnsanitizedVector_NameOnly 错误信息只给向量名，不回显渲染内容（正文可能含邮箱等 PII）。
func TestFindUnsanitizedVector_NameOnly(t *testing.T) {
	err := CheckHTMLSanitized(`<p id="x">contact alice@example.com</p>`)
	if err == nil {
		t.Fatal("expected error")
	}
	if msg := err.Error(); msg == "" || strings.Contains(msg, "alice@example.com") || strings.Contains(msg, "contact") {
		t.Errorf("错误信息不应回显渲染内容: %v", err)
	}
	if len(XSSVectorNames()) != len(xssVectors) {
		t.Errorf("XSSVectorNames 须覆盖全部向量")
	}
}

func TestCheckTextPreserved(t *testing.T) {
	if err := CheckTextPreserved("<p>hello world</p>", "hello world"); err != nil {
		t.Errorf("正文保留应通过: %v", err)
	}
	// html/template 转义后的正文同样算保留（AT&T → AT&amp;T，" → &#34; 或 &quot;）。
	if err := CheckTextPreserved("<p>AT&amp;T &#34;pro&#34;</p>", `AT&T "pro"`); err != nil {
		t.Errorf("转义形态的正文应视为保留: %v", err)
	}
	if err := CheckTextPreserved("<p>AT&amp;T &quot;pro&quot;</p>", `AT&T "pro"`); err != nil {
		t.Errorf("实体形态的正文应视为保留: %v", err)
	}
	if err := CheckTextPreserved("<p>hello</p>", "missing text"); err == nil {
		t.Error("缺正文应报错")
	}
}
