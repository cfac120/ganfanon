package testkit

import (
	"regexp"
	"testing"
)

var traceparentRe = regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`)

func TestGenerateTraceparent_Format(t *testing.T) {
	for i := 0; i < 50; i++ {
		tp := GenerateTraceparent()
		if !traceparentRe.MatchString(tp) {
			t.Errorf("traceparent %q 须版本00/32位小写hex trace ID/16位小写hex parent ID/采样01", tp)
		}
	}
}

func TestGenerateTraceparent_Unique(t *testing.T) {
	a, b := GenerateTraceparent(), GenerateTraceparent()
	if a == b {
		t.Error("两次生成的 traceparent 应不同")
	}
}

func TestTraceIDFromTraceparent(t *testing.T) {
	tp := "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	if got := TraceIDFromTraceparent(tp); got != "0123456789abcdef0123456789abcdef" {
		t.Errorf("TraceIDFromTraceparent = %q", got)
	}
	if got := TraceIDFromTraceparent("invalid"); got != "" {
		t.Errorf("非法 traceparent 应返回空, got %q", got)
	}
}

func TestValidateTraceparent(t *testing.T) {
	if !ValidateTraceparent(GenerateTraceparent()) {
		t.Error("生成的 traceparent 应合法")
	}
	for _, bad := range []string{
		"00-xyz-0123456789abcdef-01",                              // 非 hex
		"01-0123456789abcdef0123456789abcdef-0123456789abcdef-01", // 版本非 00
		"00-0123456789abcdef0123456789abcdef-0123456789abcdef-00", // 采样非 01
		"00-00000000000000000000000000000000-0123456789abcdef-01", // 全零 trace ID 非法
	} {
		if ValidateTraceparent(bad) {
			t.Errorf("%q 应非法", bad)
		}
	}
}
