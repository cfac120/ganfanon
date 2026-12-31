package observability

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadL18Retrievals_ScopedToTopLevelTest(t *testing.T) {
	dir := t.TempDir()
	line := `{"kind":"baseline","name":"active_sales","business_id":"bootstrap","value":null}` + "\n" +
		`{"kind":"last_poll","name":"审计 x","business_id":"x","value":"hits=0"}` + "\n" +
		`{"kind":"current","name":"l18_retrieval","business_id":"user-svc/refresh","value":{"service":"user-svc","action":"refresh","result":"reuse_detected","locator":{"trace_id":"0123456789abcdef0123456789abcdef"},"fields_l17_ok":true}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "TestJourney_IDN006.state.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	records := readL18Retrievals(t, dir)
	key := "user-svc/refresh"
	if !hasL18Retrieval(records[key], "TestJourney_IDN006") {
		t.Fatal("应识别 IDN006 的实际检索记录")
	}
	if hasL18Retrieval(records[key], "TestJourney_IDN001") {
		t.Fatal("不得把 IDN006 的记录归给 IDN001")
	}
	if !hasL18Retrieval(records[key], "TestJourney_") {
		t.Fatal("journey 前缀匹配失败")
	}
	if hasL18Retrieval(records[key], "TestObservability_") {
		t.Fatal("journey 记录不得冒充 observability here 记录")
	}
}
