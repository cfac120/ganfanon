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

func TestBindRPCExternal_LeavesConclusionToReport(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.BindRPCExternal("E2E-CT-RPC", "ceramic_trade.user.v1.UserService/GetUser", "下单取客户/销售",
		[]string{"TestContract_RESTContract/order_ops/create_list_detail"}, "RunID "+kit.RunID)
	if err != nil {
		t.Fatalf("BindRPCExternal: %v", err)
	}
	recs := readCoverageLines(t, dir)
	if len(recs) != 1 {
		t.Fatalf("应落 1 条 RPC 记录, got %d", len(recs))
	}
	r := recs[0]
	if r.Kind != coverageKindRPC || r.RPC != "ceramic_trade.user.v1.UserService/GetUser" {
		t.Fatalf("RPC 记录不符: %+v", r)
	}
	if r.EvidenceLevel != EvidenceBoth {
		t.Fatalf("外部观察型 RPC 证据来源应 BOTH, got %q", r.EvidenceLevel)
	}
	// 结论不得在 Bind 时预先宣称：留空，由覆盖报告与 go test 结果对账。
	if r.Conclusion != "" {
		t.Fatalf("外部观察型 RPC 记录不得预填结论, got %q", r.Conclusion)
	}
	if r.Observation == "" || r.EvidenceRef == "" {
		t.Fatalf("RPC 记录缺外部观察路径或证据引用: %+v", r)
	}
	if len(r.EvidenceTests) != 1 || r.EvidenceTests[0] != "TestContract_RESTContract/order_ops/create_list_detail" {
		t.Fatalf("RPC 记录须列出承接该 RPC 的用例全名: %v", r.EvidenceTests)
	}
}

func TestBindRPCExternal_RejectsMissingTestsOrUnknownRPC(t *testing.T) {
	kit, _ := newTestKit(t)
	const rpc = "ceramic_trade.user.v1.UserService/GetUser"
	// 空用例清单会让「由对账得出结论」恒真——必须拒绝。
	if err := kit.BindRPCExternal("C", rpc, "obs", nil, "ref"); err == nil {
		t.Fatal("缺承接用例名应拒绝")
	}
	if err := kit.BindRPCExternal("C", rpc, "obs", []string{" ", ""}, "ref"); err == nil {
		t.Fatal("全空白的用例名应拒绝")
	}
	if err := kit.BindRPCExternal("C", rpc, "obs", []string{"TestX/sub name"}, "ref"); err == nil {
		t.Fatal("含空白的用例名应拒绝")
	}
	if err := kit.BindRPCExternal("C", "ceramic_trade.user.v1.UserService/NoSuchMethod", "obs", []string{"T"}, "ref"); err == nil {
		t.Fatal("未登记的 RPC 全名应拒绝")
	}
	if err := kit.BindRPCExternal("C", rpc, "", []string{"T"}, "ref"); err == nil {
		t.Fatal("缺外部观察路径应拒绝")
	}
}

func TestBindRPCIntegration_RecordsExplicitConclusion(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.BindRPCIntegration("E2E-CT-RPC", "ceramic_trade.ca.v1.CertificateService/GetCertificate",
		"无公开 REST 端点，由 ca 集成测试承接", ConclusionPass,
		[]string{"TestIntegration_GetCertificate"}, "本地同 commit：tmp/e2e/s8-direct/ca-integration.json")
	if err != nil {
		t.Fatalf("BindRPCIntegration: %v", err)
	}
	recs := readCoverageLines(t, dir)
	if len(recs) != 1 {
		t.Fatalf("应落 1 条 INTEGRATION 记录, got %d", len(recs))
	}
	r := recs[0]
	if r.EvidenceLevel != EvidenceIntegration || r.Conclusion != ConclusionPass {
		t.Fatalf("INTEGRATION 记录须显式登记结论与来源: %+v", r)
	}
	if len(r.EvidenceTests) != 1 || r.EvidenceTests[0] != "TestIntegration_GetCertificate" {
		t.Fatalf("INTEGRATION 记录须列出承接的集成测试函数: %v", r.EvidenceTests)
	}
	if err := kit.BindRPCIntegration("C", "ceramic_trade.ca.v1.CertificateService/GetCertificate", "obs",
		"MAYBE", []string{"T"}, "ref"); err == nil {
		t.Fatal("非法结论应拒绝")
	}
	if err := kit.BindRPCIntegration("C", "ceramic_trade.ca.v1.CertificateService/GetCertificate", "obs",
		ConclusionPass, nil, "ref"); err == nil {
		t.Fatal("缺承接的集成测试函数应拒绝")
	}
}

func TestDuplicateCoverageRecords_DetectsSameRunIDRerun(t *testing.T) {
	// 同 RunID 重跑会让只追加的覆盖文件混入上一次尝试的记录；未绑定检查会被旧记录虚满足。
	rec := CoverageRecord{Kind: coverageKindOperation, CaseID: "C", Method: "GET", Path: "/api/v1/products",
		TestName: "TestX", EvidenceLevel: EvidenceE2E}
	if dups := DuplicateCoverageRecords([]CoverageRecord{rec}); len(dups) != 0 {
		t.Fatalf("单条记录不应判重复, got %d", len(dups))
	}
	if dups := DuplicateCoverageRecords([]CoverageRecord{rec, rec, rec}); len(dups) != 1 {
		t.Fatalf("三条同记录应报出第二、三次合并为 1 组重复, got %d", len(dups))
	}
	// 同 operation 不同结论/落位（Bind 与 BindBlocked）不是重复。
	blocked := rec
	blocked.Conclusion, blocked.Profile = ConclusionBlocked, "./timetravel"
	if dups := DuplicateCoverageRecords([]CoverageRecord{rec, blocked}); len(dups) != 0 {
		t.Fatalf("同 operation 的 Bind 与 BindBlocked 不是重复, got %d", len(dups))
	}
	// 外部观察型与同 commit 集成型是两条不同的 RPC 记录。
	ext := CoverageRecord{Kind: coverageKindRPC, CaseID: "C", RPC: "ceramic_trade.user.v1.UserService/GetUser", TestName: "TestX"}
	intg := ext
	intg.EvidenceLevel, intg.Conclusion = EvidenceIntegration, ConclusionPass
	if dups := DuplicateCoverageRecords([]CoverageRecord{ext, intg}); len(dups) != 0 {
		t.Fatalf("同一 RPC 的两型记录不是重复, got %d", len(dups))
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

func TestBindBehavior_ReferencesEvidenceTests(t *testing.T) {
	kit, dir := newTestKit(t)
	err := kit.BindBehavior("E2E-RS-IDEM", "POST", "/api/v1/auth/register",
		[]string{"TestResilience_IdempotencyBehavior/auth_register"}, "阶段 9 第 11 类行为结论")
	if err != nil {
		t.Fatal(err)
	}
	recs, err := ReadCoverageRecords(dir)
	if err != nil || len(recs) != 1 {
		t.Fatalf("应 1 条记录: recs=%d err=%v", len(recs), err)
	}
	r := recs[0]
	if r.Kind != coverageKindOperation || r.Method != "POST" || r.Path != "/api/v1/auth/register" {
		t.Errorf("operation 定位不符: %+v", r)
	}
	if r.EvidenceLevel != EvidenceE2E || r.Conclusion != "" {
		t.Errorf("行为绑定结论须留空待对账、证据来源 E2E: %+v", r)
	}
	if len(r.EvidenceTests) != 1 || r.EvidenceTests[0] != "TestResilience_IdempotencyBehavior/auth_register" {
		t.Errorf("EvidenceTests 不符: %+v", r.EvidenceTests)
	}
	// 空 evidenceTests / 空 caseID / 未登记 operation 均拒绝。
	if err := kit.BindBehavior("C", "POST", "/api/v1/auth/register", nil, "r"); err == nil {
		t.Error("空 evidenceTests 应拒绝")
	}
	if err := kit.BindBehavior("", "POST", "/api/v1/auth/register", []string{"X"}, "r"); err == nil {
		t.Error("空 caseID 应拒绝")
	}
	if err := kit.BindBehavior("C", "POST", "/api/v1/not/registered", []string{"X"}, "r"); err == nil {
		t.Error("未登记 operation 应拒绝")
	}
}
