package testkit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestContainsCanary_JSONEscapedForms(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nMIIB&<key>\n-----END PRIVATE KEY-----"
	inner, _ := json.Marshal(map[string]string{"key": pem})
	data, _ := json.Marshal(map[string]string{"body": string(inner)})
	if !ContainsCanary(data, pem) {
		t.Fatal("多层 JSON 转义后的 PEM 必须命中")
	}
	redacted := RedactValues(data, pem)
	if ContainsCanary(redacted, pem) {
		t.Fatal("按值脱敏后不得残留 PEM")
	}
	if !strings.Contains(string(redacted), redactedPlaceholder) {
		t.Fatal("按值脱敏应留下占位符")
	}
}

func TestESCanarySearch_ErrorRedactsCanaryFromErrorAndEvidence(t *testing.T) {
	const canary = "CANARY-SECRET-012345"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("{\"error\":{\"query\":\"\\\"" + canary + "\\\"\"}}"))
	}))
	t.Cleanup(srv.Close)

	ev, err := NewEvidenceWriter(t.TempDir(), "TestESCanarySearch_Error")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ev.Close() })
	kit := &Kit{Cfg: &Config{BaseURL: "http://127.0.0.1:8080", ESURL: srv.URL}, evidence: ev}
	_, err = kit.ESCanarySearch(t.Context(), canary)
	if err == nil {
		t.Fatal("ES 非 200 必须返回错误")
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatal("返回错误泄露 canary")
	}
	data, readErr := os.ReadFile(ev.Path())
	if readErr != nil {
		t.Fatal(readErr)
	}
	if ContainsCanary(data, canary) {
		t.Fatal("请求证据泄露 canary")
	}
}
