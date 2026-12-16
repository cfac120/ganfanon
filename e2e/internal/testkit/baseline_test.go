package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestKit(t *testing.T) (*Kit, string) {
	t.Helper()
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "baserun")
	dir := t.TempDir()
	t.Setenv("E2E_EVIDENCE_DIR", dir)
	return New(t), dir
}

func readStateLines(t *testing.T, dir string) []StateEvidence {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, sanitizeName(t.Name())+".state.jsonl"))
	if err != nil {
		t.Fatalf("读状态证据: %v", err)
	}
	var out []StateEvidence
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e StateEvidence
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("状态证据非 JSON 行: %v", err)
		}
		out = append(out, e)
	}
	return out
}

// TestRecordBaseline_WritesBaselineAndCurrentOnFailure 基线在轮首落盘；用例失败时 Cleanup 取当前值写成
// 同名 current，形成对比；落盘前经 GC46 脱敏。
func TestRecordBaseline_WritesBaselineAndCurrentOnFailure(t *testing.T) {
	status := "PENDING"
	ro := func() (any, error) {
		return map[string]any{"order_no": "ORD-1", "status": status, "password": "CANARY-PW", "email": "alice@example.com"}, nil
	}
	kit, dir := newTestKit(t)
	if err := kit.RecordBaseline("order ORD-1", "ORD-1", ro); err != nil {
		t.Fatalf("RecordBaseline: %v", err)
	}
	// 直接驱动失败现场转储（真实失败由 t.Cleanup 触发；这里不能让本用例真失败）。
	status = "CONFIRMED"
	kit.dumpBaselinesOnFailure() // 未失败：不写 current
	if n := len(readStateLines(t, dir)); n != 1 {
		t.Fatalf("未失败时只应有 baseline 一行, got %d", n)
	}

	if err := kit.dumpBaselines(); err != nil {
		t.Fatalf("dumpBaselines: %v", err)
	}
	lines := readStateLines(t, dir)
	if len(lines) != 2 {
		t.Fatalf("失败后应有 baseline + current 两行, got %d", len(lines))
	}
	base, cur := lines[0], lines[1]
	if base.Kind != StateBaseline || base.BusinessID != "ORD-1" || base.At.IsZero() {
		t.Error("baseline 的 kind/business_id/时间字段不符")
	}
	if cur.Kind != StateCurrent || cur.Name != base.Name {
		t.Error("current 须与 baseline 同名对比")
	}
	if cur.Error != "" {
		t.Error("getter 成功时不应有 error")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, sanitizeName(t.Name())+".state.jsonl"))
	if strings.Contains(string(raw), "CANARY-PW") || strings.Contains(string(raw), "alice@example.com") {
		t.Error("状态证据须经 GC46 脱敏")
	}
	if !strings.Contains(string(raw), "CONFIRMED") {
		t.Error("当前值应可见")
	}
}

func TestRecordBaseline_GetterErrorRecorded(t *testing.T) {
	calls := 0
	kit, dir := newTestKit(t)
	ro := func() (any, error) {
		calls++
		if calls > 1 {
			return nil, errors.New("GET /api/v1/orders/ORD-2: 503")
		}
		return map[string]any{"status": "PENDING"}, nil
	}
	if err := kit.RecordBaseline("order ORD-2", "ORD-2", ro); err != nil {
		t.Fatalf("RecordBaseline: %v", err)
	}
	if err := kit.dumpBaselines(); err != nil {
		t.Fatalf("dumpBaselines: %v", err)
	}
	lines := readStateLines(t, dir)
	if len(lines) != 2 || lines[1].Error == "" {
		t.Fatalf("getter 失败应记入 current.error: %+v", lines)
	}
}

func TestRecordBaseline_RejectsNilGetter(t *testing.T) {
	kit, _ := newTestKit(t)
	if err := kit.RecordBaseline("x", "", nil); err == nil {
		t.Error("缺只读 getter 应报错")
	}
}

// TestKitEventually_TimeoutWritesLastPoll 异步等待超时：最后快照与错误以 last_poll 落证据，
// 返回的错误带业务 ID（超时输出最后响应 + 业务 ID + trace ID，4.2）。
func TestKitEventually_TimeoutWritesLastPoll(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.Eventually(context.Background(), "订单 ORD-3 状态→CONFIRMED", "ORD-3", 60*time.Millisecond, func() (bool, string, error) {
		return false, `{"status":"PENDING","access_token":"CANARY-AT"}`, nil
	})
	if err == nil {
		t.Fatal("expected timeout")
	}
	if !strings.Contains(err.Error(), "ORD-3") {
		t.Errorf("失败错误应带业务 ID: %v", err)
	}
	lines := readStateLines(t, dir)
	if len(lines) != 1 || lines[0].Kind != StateLastPoll {
		t.Fatalf("应写入一条 last_poll: %+v", lines)
	}
	if lines[0].BusinessID != "ORD-3" || lines[0].Error == "" {
		t.Error("last_poll 须带业务 ID 与错误")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, sanitizeName(t.Name())+".state.jsonl"))
	if strings.Contains(string(raw), "CANARY-AT") {
		t.Error("快照须经 GC46 脱敏")
	}
	if !strings.Contains(string(raw), "PENDING") {
		t.Error("最后快照的非敏感内容应保留")
	}
}

func TestKitEventually_SuccessWritesNothing(t *testing.T) {
	kit, dir := newTestKit(t)
	if err := kit.Eventually(context.Background(), "x", "ORD-4", time.Second, func() (bool, string, error) {
		return true, "done", nil
	}); err != nil {
		t.Fatalf("Eventually: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, sanitizeName(t.Name())+".state.jsonl"))
	if err != nil || len(data) != 0 {
		t.Errorf("成功时不应写状态证据（文件由 New 建立但须为空）: %q, err=%v", data, err)
	}
}

// TestKitEventuallyTolerant_WritesLastPoll 容错版超时同样落证据，且错误里保留瞬态历史。
func TestKitEventuallyTolerant_WritesLastPoll(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.EventuallyTolerant(context.Background(), "会话列表恢复", "ORD-5", 60*time.Millisecond,
		func(error) bool { return true },
		func() (bool, string, error) { return false, "status=503", errors.New("upstream 503") })
	if err == nil || !strings.Contains(err.Error(), "upstream 503") {
		t.Fatalf("容错超时应带最后一次瞬态错误: %v", err)
	}
	if lines := readStateLines(t, dir); len(lines) != 1 || lines[0].Kind != StateLastPoll {
		t.Fatalf("容错超时应写入一条 last_poll: %+v", lines)
	}
}

func TestKitEventually_StateWriteFailureSurfaced(t *testing.T) {
	state, err := NewStateWriter(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	kit := &Kit{state: state}
	err = kit.Eventually(context.Background(), "状态收敛", "ORD-1", 20*time.Millisecond, func() (bool, string, error) {
		return false, "pending", nil
	})
	if err == nil || !strings.Contains(err.Error(), "写 last_poll 失败现场") {
		t.Fatalf("last_poll 写盘失败须上浮: %v", err)
	}
}

func TestDumpBaselines_WriteFailureSurfaced(t *testing.T) {
	state, err := NewStateWriter(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	kit := &Kit{state: state, baselines: []baselineEntry{{
		name: "order", current: func() (any, error) { return map[string]any{"status": "PENDING"}, nil },
	}}}
	if err := kit.dumpBaselines(); err == nil {
		t.Error("baseline/current 写盘失败须上浮")
	}
}

// TestStateEvidenceSeparateFileFromRequests 状态证据与请求证据分文件，请求证据的解析方不受影响。
func TestStateEvidenceSeparateFileFromRequests(t *testing.T) {
	kit, dir := newTestKit(t)
	if err := kit.SaveState(StateCurrent, "n", "", map[string]any{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, sanitizeName(t.Name())+".state.jsonl")); err != nil {
		t.Errorf("state.jsonl 未创建: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, sanitizeName(t.Name())+".requests.jsonl")); err != nil {
		t.Errorf("requests.jsonl 应由 New 创建: %v", err)
	}
	_ = kit
}
