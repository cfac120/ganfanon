package testkit

import (
	"fmt"
	"strings"
)

// XSSVectorPatterns 是 GW9a⑤ 必测向量（安全基线②）：经真实 gateway 渲染后须被剥离。
var XSSVectorPatterns = []string{
	"<script", "onerror=", "javascript:", "data:image",
	"<iframe", "<object", "<embed",
	"style=", "id=", "name=",
	"<form", "<input",
}

// CheckHTMLSanitized 断言渲染结果不含 GW9a⑤ 必测向量（大小写不敏感）。
func CheckHTMLSanitized(html string) error {
	low := strings.ToLower(html)
	for _, v := range XSSVectorPatterns {
		if strings.Contains(low, v) {
			return fmt.Errorf("HTML 含未剥离的 GW9a⑤ 向量 %q", v)
		}
	}
	return nil
}

// CheckTextPreserved 断言正文文本保留（剥离向量不丢正文）。
func CheckTextPreserved(html, text string) error {
	if !strings.Contains(html, text) {
		return fmt.Errorf("正文文本 %q 未保留", text)
	}
	return nil
}
