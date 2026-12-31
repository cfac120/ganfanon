package testkit

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRecordL18Retrieval(t *testing.T) {
	dir := t.TempDir()
	state, err := NewStateWriter(dir, "TestRecordL18Retrieval")
	if err != nil {
		t.Fatal(err)
	}
	kit := &Kit{state: state}
	docs := []map[string]any{{
		"service": "user-svc", "action": "role_changed", "result": "success",
		"user_id": "u1", "resource": "user:u1", "trace_id": "0123456789abcdef0123456789abcdef",
	}}
	locator := map[string]string{"trace_id": "0123456789abcdef0123456789abcdef"}
	if err := kit.RecordL18Retrieval(docs, "user-svc", "role_changed", "success", locator); err != nil {
		t.Fatalf("登记 L18: %v", err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(state.Path())
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Name       string `json:"name"`
		BusinessID string `json:"business_id"`
		Value      struct {
			Service string `json:"service"`
			Action  string `json:"action"`
			Result  string `json:"result"`
		} `json:"value"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Name != "l18_retrieval" || rec.BusinessID != "user-svc/role_changed" ||
		rec.Value.Service != "user-svc" || rec.Value.Action != "role_changed" || rec.Value.Result != "success" {
		t.Fatalf("L18 证据不符: %+v", rec)
	}
	if err := kit.RecordL18Retrieval(docs, "user-svc", "role_changed", "failed", locator); err == nil {
		t.Fatal("result 不符必须拒绝登记")
	}
	if err := kit.RecordL18Retrieval(nil, "user-svc", "role_changed", "success", locator); err == nil {
		t.Fatal("空检索结果必须拒绝登记")
	}
}
