package observability

import (
	"strings"
	"testing"
)

func TestURLCredentialParams_ErrorDoesNotEchoURL(t *testing.T) {
	raw := "http://localhost:9000/b/k?X-Amz-Credential=fake-cred&X-Amz-Signature=bad\x01"
	_, _, err := urlCredentialParams(raw)
	if err == nil {
		t.Fatal("非法签名 URL 应返回错误")
	}
	if strings.Contains(err.Error(), "fake-cred") || strings.Contains(err.Error(), "bad\x01") {
		t.Fatalf("错误泄露签名 URL: %v", err)
	}
}

func TestURLCredentialParams_Valid(t *testing.T) {
	cred, sig, err := urlCredentialParams("http://localhost:9000/b/k?X-Amz-Credential=fake-cred&X-Amz-Signature=fake-signature")
	if err != nil {
		t.Fatal(err)
	}
	if cred != "fake-cred" || sig != "fake-signature" {
		t.Fatalf("签名参数解析不符: cred=%q sig=%q", cred, sig)
	}
}

func TestCheckDocCount_UsesQueryLimit(t *testing.T) {
	if err := checkDocCount("trace", 499, 500); err != nil {
		t.Fatalf("未达上限不应失败: %v", err)
	}
	if err := checkDocCount("trace", 500, 500); err == nil {
		t.Fatal("达到单次 trace 查询上限必须失败")
	}
	if err := checkDocCount("trace", 500, 10000); err != nil {
		t.Fatalf("同一批文档是否超限必须按本次查询 limit 判断: %v", err)
	}
}
