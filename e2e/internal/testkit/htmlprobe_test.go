package testkit

import "testing"

func TestCheckHTMLSanitized_CleanPasses(t *testing.T) {
	if err := CheckHTMLSanitized("<p>hello world</p>"); err != nil {
		t.Errorf("干净 HTML 应通过: %v", err)
	}
}

func TestCheckHTMLSanitized_VectorsRejected(t *testing.T) {
	for _, v := range XSSVectorPatterns {
		html := "<div>" + v + "alert(1)</div>"
		if err := CheckHTMLSanitized(html); err == nil {
			t.Errorf("向量 %q 应被检出", v)
		}
	}
	// 大小写不敏感
	if err := CheckHTMLSanitized("<SCRIPT>x</SCRIPT>"); err == nil {
		t.Error("大写 SCRIPT 应被检出")
	}
}

func TestCheckTextPreserved(t *testing.T) {
	if err := CheckTextPreserved("<p>hello world</p>", "hello world"); err != nil {
		t.Errorf("正文保留应通过: %v", err)
	}
	if err := CheckTextPreserved("<p>hello</p>", "missing text"); err == nil {
		t.Error("缺正文应报错")
	}
}
