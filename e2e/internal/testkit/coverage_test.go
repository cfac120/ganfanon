package testkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// coverage 组件单测（阶段 8 §8.1）：Bind 运行时落盘、BLOCKED 登记、RPC 登记、
// 阶段 0 清单对账与未绑定检查。全部用临时证据目录，不依赖业务栈。

func readCoverageLines(t *testing.T, dir string) []CoverageRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, coverageFileName))
	if err != nil {
		t.Fatalf("读覆盖绑定记录: %v", err)
	}
	var out []CoverageRecord
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var r CoverageRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("覆盖记录非 JSON 行: %v", err)
		}
		out = append(out, r)
	}
	return out
}

func TestBind_WritesRuntimeRecord(t *testing.T) {
	kit, dir := newTestKit(t)
	if err := kit.Bind("E2E-CT-001", "GET", "/api/v1/products", EvidenceE2E); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	recs := readCoverageLines(t, dir)
	if len(recs) != 1 {
		t.Fatalf("应落 1 条绑定记录, got %d", len(recs))
	}
	r := recs[0]
	if r.RunID != kit.RunID || r.CaseID != "E2E-CT-001" || r.Method != "GET" ||
		r.Path != "/api/v1/products" || r.EvidenceLevel != EvidenceE2E || r.TestName != t.Name() {
		t.Fatalf("绑定记录字段不符: %+v", r)
	}
	if r.Kind != coverageKindOperation {
		t.Fatalf("记录 kind = %q, want %q", r.Kind, coverageKindOperation)
	}
	if r.At.IsZero() {
		t.Fatal("绑定记录缺时间戳")
	}
}

func TestBind_RejectsUnknownOperation(t *testing.T) {
	kit, _ := newTestKit(t)
	// 拼错路径不得静默落成「已绑定」——未绑定检查会因此漏报。
	if err := kit.Bind("E2E-CT-X", "GET", "/api/v1/productz", EvidenceE2E); err == nil {
		t.Fatal("未登记的 operation 应拒绝绑定")
	}
	if err := kit.Bind("E2E-CT-X", "PATCH", "/api/v1/products", EvidenceE2E); err == nil {
		t.Fatal("未登记的 method+path 组合应拒绝绑定")
	}
}

func TestBind_RejectsInvalidEvidenceLevelOrCaseID(t *testing.T) {
	kit, _ := newTestKit(t)
	if err := kit.Bind("E2E-CT-1", "GET", "/api/v1/products", "GUESS"); err == nil {
		t.Fatal("非法证据来源应拒绝")
	}
	if err := kit.Bind("", "GET", "/api/v1/products", EvidenceE2E); err == nil {
		t.Fatal("空用例 ID 应拒绝")
	}
}

func TestBindBlocked_RecordsConclusionProfileDependency(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.BindBlocked("E2E-CT-BLK", "POST", "/api/v1/sourcing/{id}/select",
		"./timetravel", "依赖寻源截止后状态（阶段 12 回拨 deadline）")
	if err != nil {
		t.Fatalf("BindBlocked: %v", err)
	}
	recs := readCoverageLines(t, dir)
	if len(recs) != 1 {
		t.Fatalf("应落 1 条 BLOCKED 记录, got %d", len(recs))
	}
	r := recs[0]
	if r.Conclusion != ConclusionBlocked || r.Profile != "./timetravel" || r.Dependency == "" {
		t.Fatalf("BLOCKED 记录缺结论/落位/依赖: %+v", r)
	}
	// BLOCKED 也算「已登记」，未绑定检查不得把它算成未绑定。
	if unbound := UnboundOperations(recs); len(unbound) != len(OperationRegistry())-1 {
		t.Fatalf("BLOCKED 登记后未绑定数应减 1, got %d", len(unbound))
	}
}

func TestBindBlocked_RequiresProfileAndDependency(t *testing.T) {
	kit, _ := newTestKit(t)
	if err := kit.BindBlocked("C", "POST", "/api/v1/sourcing/{id}/select", "", "dep"); err == nil {
		t.Fatal("缺落位 profile 应拒绝（BLOCKED 须写明依赖与落位）")
	}
	if err := kit.BindBlocked("C", "POST", "/api/v1/sourcing/{id}/select", "./timetravel", ""); err == nil {
		t.Fatal("缺解锁条件应拒绝")
	}
}

func TestBindRPC_RecordsFullNameAndEvidence(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.BindRPC("E2E-CT-RPC", "ceramic_trade.user.v1.UserService/GetUser", "下单取客户/销售",
		EvidenceBoth, ConclusionPass, "RunID "+kit.RunID)
	if err != nil {
		t.Fatalf("BindRPC: %v", err)
	}
	recs := readCoverageLines(t, dir)
	if len(recs) != 1 || recs[0].Kind != coverageKindRPC || recs[0].RPC != "ceramic_trade.user.v1.UserService/GetUser" {
		t.Fatalf("RPC 记录不符: %+v", recs)
	}
	if recs[0].Observation == "" || recs[0].EvidenceRef == "" {
		t.Fatalf("RPC 记录缺外部观察路径或证据引用: %+v", recs[0])
	}
}

func TestBindRPC_RejectsUnknownRPCOrConclusion(t *testing.T) {
	kit, _ := newTestKit(t)
	if err := kit.BindRPC("C", "ceramic_trade.user.v1.UserService/NoSuchMethod", "obs", EvidenceE2E, ConclusionPass, "ref"); err == nil {
		t.Fatal("未登记的 RPC 全名应拒绝")
	}
	if err := kit.BindRPC("C", "ceramic_trade.user.v1.UserService/GetUser", "obs", EvidenceE2E, "MAYBE", "ref"); err == nil {
		t.Fatal("非法结论应拒绝")
	}
	if err := kit.BindRPC("C", "ceramic_trade.user.v1.UserService/GetUser", "", EvidenceE2E, ConclusionPass, "ref"); err == nil {
		t.Fatal("缺外部观察路径/直接证据说明应拒绝")
	}
}

func TestOperationRegistry_MatchesStage0Counts(t *testing.T) {
	reg := OperationRegistry()
	byKind := map[string]int{}
	keys := map[string]bool{}
	for _, op := range reg {
		byKind[op.Kind]++
		k := op.Method + " " + op.Path
		if keys[k] {
			t.Fatalf("operation 唯一键重复: %s", k)
		}
		keys[k] = true
		if op.Section == "" {
			t.Fatalf("operation 缺所属小节: %s", k)
		}
	}
	if byKind[KindOpenAPI] != 113 || byKind[KindSSRStatic] != 8 || byKind[KindWS] != 1 {
		t.Fatalf("阶段 0 清单计数不符（113 OpenAPI + 8 SSR/static + 1 WS）: %v", byKind)
	}
	if len(reg) != 122 {
		t.Fatalf("合计应 122 条, got %d", len(reg))
	}
	// {service} 按五合法服务展开：死信两行 × 5 服务 = 10 条。
	deadLetters := 0
	for _, op := range reg {
		if strings.Contains(op.Path, "/admin/ops/") && strings.Contains(op.Path, "/dead-letters") {
			deadLetters++
			if strings.Contains(op.Path, "{service}") {
				t.Fatalf("死信行须已按五服务展开, 仍含占位: %s", op.Path)
			}
		}
	}
	if deadLetters != 10 {
		t.Fatalf("死信两行 × 五服务应 10 条, got %d", deadLetters)
	}
}

func TestRPCRegistry_Matches29(t *testing.T) {
	rpcs := RPCRegistry()
	if len(rpcs) != 29 {
		t.Fatalf("proto RPC 应 29 条, got %d", len(rpcs))
	}
	seen := map[string]bool{}
	for _, r := range rpcs {
		if !strings.Contains(r, "/") || strings.Count(r, ".") < 1 {
			t.Fatalf("RPC 须为 package.service/method 全名: %s", r)
		}
		if seen[r] {
			t.Fatalf("RPC 重复: %s", r)
		}
		seen[r] = true
	}
}

func TestUnboundOperations_DetectsMissingBindings(t *testing.T) {
	if got := len(UnboundOperations(nil)); got != 122 {
		t.Fatalf("无记录时未绑定应 122, got %d", got)
	}
	var recs []CoverageRecord
	for _, op := range OperationRegistry() {
		recs = append(recs, CoverageRecord{
			Kind: coverageKindOperation, Method: op.Method, Path: op.Path,
			EvidenceLevel: EvidenceE2E, CaseID: "C",
		})
	}
	if got := UnboundOperations(recs); len(got) != 0 {
		t.Fatalf("全绑定后未绑定应 0, got %d (%v)", len(got), got[:min(5, len(got))])
	}
}

func TestUnboundOperations_IgnoresRPCRecords(t *testing.T) {
	recs := []CoverageRecord{{Kind: coverageKindRPC, RPC: "ceramic_trade.user.v1.UserService/GetUser", CaseID: "C"}}
	if got := len(UnboundOperations(recs)); got != 122 {
		t.Fatalf("RPC 记录不得顶替 operation 绑定, got %d", got)
	}
}

func TestReadCoverageRecords_AccumulatesAcrossKits(t *testing.T) {
	kit1, dir := newTestKit(t)
	if err := kit1.Bind("C1", "GET", "/api/v1/products", EvidenceE2E); err != nil {
		t.Fatal(err)
	}
	// 第二个 Kit 指向同一证据目录（同一轮跨用例/跨包累积）。
	t.Setenv("E2E_EVIDENCE_DIR", dir)
	kit2 := New(t)
	if err := kit2.Bind("C2", "GET", "/api/v1/categories", EvidenceE2E); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadCoverageRecords(dir)
	if err != nil {
		t.Fatalf("ReadCoverageRecords: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("同目录应累积 2 条, got %d", len(recs))
	}
}

func TestReadCoverageRecords_MissingFileIsEmpty(t *testing.T) {
	recs, err := ReadCoverageRecords(t.TempDir())
	if err != nil || len(recs) != 0 {
		t.Fatalf("无记录文件应返回空切片而非错误: recs=%d err=%v", len(recs), err)
	}
}

func TestCoverageRecords_RedactSensitiveDependency(t *testing.T) {
	kit, dir := newTestKit(t)
	// 依赖说明里若误带凭据，落盘前须脱敏（GC46）。
	err := kit.BindBlocked("C", "POST", "/api/v1/sourcing/{id}/select", "./timetravel",
		"password=CANARY-PW-VALUE token=abc123secret")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, coverageFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "CANARY-PW-VALUE") || strings.Contains(string(data), "abc123secret") {
		t.Fatal("覆盖记录泄漏禁入值（GC46）")
	}
}
