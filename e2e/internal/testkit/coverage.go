package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// coverage 组件（总述 §5.3 / 03 §8.1）：把「哪个测试覆盖哪个 operation / RPC」在运行时落盘。
// 落盘格式即 04 §14.3 覆盖报告（tools/coverage.py）的输入；阶段 8 的完成以本组件的未绑定检查
// 为准（对照阶段 0 登记的 operation 清单），不以 coverage.py 已存在为前提。
//
// 结论口径（总述 §4.4）：Bind 只登记绑定与证据来源，operation 的结论由覆盖报告把绑定记录与
// `go test -json` 实际结果对账得出——不得在 Bind 时预先宣称 PASS。BLOCKED 的结论与落位无法由测试
// 结果派生（未执行），由调用方显式登记；RPC 记录分两型：有真实外部观察路径的结论同样留空待对账
// （BindRPCExternal），仅由同 commit 直接证据承接的才显式登记结论（BindRPCIntegration）。

// 证据来源（总述 §4.4）。
const (
	EvidenceE2E         = "E2E"
	EvidenceIntegration = "INTEGRATION"
	EvidenceBoth        = "BOTH"
)

// 结论取值（总述 §4.4）。
const (
	ConclusionPass    = "PASS"
	ConclusionFail    = "FAIL"
	ConclusionBlocked = "BLOCKED"
	ConclusionNotRun  = "NOT_RUN"
	ConclusionNA      = "N/A"
)

// operation 登记类别。
const (
	KindOpenAPI   = "openapi"    // §九 逐行登记、openapi_diff 双向一致的业务 operation
	KindSSRStatic = "ssr_static" // openapi_diff 排除但须单独登记的 SSR/static 路径
	KindWS        = "ws"         // GET /ws/chat 握手（直连 notify，不经 gateway）
)

const (
	coverageFileName      = "coverage-bindings.jsonl"
	coverageKindOperation = "operation"
	coverageKindRPC       = "rpc"
)

// CoverageRecord 是一条覆盖绑定记录（04 §14.3 覆盖报告输入）。
// Kind=operation 时 Method/Path 有值；Kind=rpc 时 RPC 有值。
// Conclusion 为空表示「由报告与 go test 结果对账得出」（Bind 路径与外部观察型 RPC 记录）；
// BLOCKED 与 INTEGRATION 型 RPC 记录显式携带结论。Profile/Dependency 承载 BLOCKED 的落位与解锁条件。
// EvidenceTests 是结论所依赖的用例/子用例全名（RPC 记录）：外部观察型记录由覆盖报告核对其本轮
// 结果后得出结论；INTEGRATION 记录列出同 commit 直接证据里承接该 RPC 的测试函数。
type CoverageRecord struct {
	Kind          string    `json:"kind"`
	RunID         string    `json:"run_id"`
	CaseID        string    `json:"case_id"`
	TestName      string    `json:"test_name"`
	Method        string    `json:"method,omitempty"`
	Path          string    `json:"path,omitempty"`
	RPC           string    `json:"rpc,omitempty"`
	EvidenceLevel string    `json:"evidence_level"`
	Conclusion    string    `json:"conclusion,omitempty"`
	Profile       string    `json:"profile,omitempty"`
	Dependency    string    `json:"dependency,omitempty"`
	Observation   string    `json:"observation,omitempty"`
	EvidenceTests []string  `json:"evidence_tests,omitempty"`
	EvidenceRef   string    `json:"evidence_ref,omitempty"`
	At            time.Time `json:"at"`
}

var validEvidenceLevels = map[string]bool{EvidenceE2E: true, EvidenceIntegration: true, EvidenceBoth: true}

var validConclusions = map[string]bool{
	ConclusionPass: true, ConclusionFail: true, ConclusionBlocked: true,
	ConclusionNotRun: true, ConclusionNA: true,
}

// Bind 登记「caseID 覆盖 method+path 这条 operation」，证据来源为 evidenceLevel。
// method+path 必须在阶段 0 清单内——拼错即拒绝，避免未绑定检查漏报。
func (k *Kit) Bind(caseID, method, path, evidenceLevel string) error {
	if caseID == "" {
		return fmt.Errorf("coverage.Bind: 用例 ID 不能为空")
	}
	if !validEvidenceLevels[evidenceLevel] {
		return fmt.Errorf("coverage.Bind: 非法证据来源 %q（须 E2E/INTEGRATION/BOTH）", evidenceLevel)
	}
	if !isRegisteredOperation(method, path) {
		return fmt.Errorf("coverage.Bind: %s %s 不在阶段 0 operation 清单内（核对路径模板与 method）", method, path)
	}
	return k.appendCoverage(CoverageRecord{
		Kind: coverageKindOperation, CaseID: caseID, Method: method, Path: path,
		EvidenceLevel: evidenceLevel,
	})
}

// BindBlocked 登记 PR 线不可达的 operation/分支：结论 BLOCKED，并写明落位 profile 与解锁条件
// （03 §8.1 三类不可达 / 总述 §4.4 裁决规则：写不出原因的一律视为 GAP）。
func (k *Kit) BindBlocked(caseID, method, path, profile, dependency string) error {
	if caseID == "" {
		return fmt.Errorf("coverage.BindBlocked: 用例 ID 不能为空")
	}
	if profile == "" || dependency == "" {
		return fmt.Errorf("coverage.BindBlocked: BLOCKED 须写明落位 profile 与解锁条件")
	}
	if !isRegisteredOperation(method, path) {
		return fmt.Errorf("coverage.BindBlocked: %s %s 不在阶段 0 operation 清单内", method, path)
	}
	return k.appendCoverage(CoverageRecord{
		Kind: coverageKindOperation, CaseID: caseID, Method: method, Path: path,
		EvidenceLevel: EvidenceE2E, Conclusion: ConclusionBlocked,
		Profile: profile, Dependency: dependency,
	})
}

// BindBehavior 登记某 operation 的「重放/并发行为结论」绑定（阶段 9 第 11 类）：证据来源 E2E，
// 结论留空，由覆盖报告把 evidenceTests 列出的 resilience 子用例本轮 go test 结果对账得出
// （与 BindRPCExternal 同口径——不得在绑定时预写 PASS）。映射表仍单一事实源于阶段 8
// contract/idempotency_mapping_test.go，本绑定只把每个写端点指向承接其行为结论的 resilience 子用例。
func (k *Kit) BindBehavior(caseID, method, path string, evidenceTests []string, evidenceRef string) error {
	if caseID == "" {
		return fmt.Errorf("coverage.BindBehavior: 用例 ID 不能为空")
	}
	if !isRegisteredOperation(method, path) {
		return fmt.Errorf("coverage.BindBehavior: %s %s 不在阶段 0 operation 清单内", method, path)
	}
	tests, err := normalizeEvidenceTests(evidenceTests)
	if err != nil {
		return fmt.Errorf("coverage.BindBehavior: %w", err)
	}
	if evidenceRef == "" {
		return fmt.Errorf("coverage.BindBehavior: 须附行为结论依据（需求编号）")
	}
	return k.appendCoverage(CoverageRecord{
		Kind: coverageKindOperation, CaseID: caseID, Method: method, Path: path,
		EvidenceLevel: EvidenceE2E, EvidenceTests: tests, EvidenceRef: evidenceRef,
	})
}

// BindRPCExternal 按覆盖台账 F 落账「有真实外部观察路径」的 RPC（全名 package.service/method，
// 证据来源 BOTH）。E2E 半侧由 evidenceTests 列出的用例/子用例在本轮通过来证明：**结论留空**，
// 由覆盖报告把本记录与 `go test -json` 结果对账得出（与 operation 同口径——不得在 Bind 时预先
// 宣称 PASS）；直接证据半侧由调用方先按当前 commit 校验直接证据索引，再经 evidenceRef 登记。
// evidenceTests 须为本轮真实执行的用例/子用例全名（至少 1 个），不得为空。
func (k *Kit) BindRPCExternal(caseID, rpc, observation string, evidenceTests []string, evidenceRef string) error {
	if caseID == "" {
		return fmt.Errorf("coverage.BindRPCExternal: 用例 ID 不能为空")
	}
	if !isRegisteredRPC(rpc) {
		return fmt.Errorf("coverage.BindRPCExternal: %q 不在 29 个 proto RPC 清单内", rpc)
	}
	if observation == "" {
		return fmt.Errorf("coverage.BindRPCExternal: 须写明真实外部观察路径")
	}
	tests, err := normalizeEvidenceTests(evidenceTests)
	if err != nil {
		return fmt.Errorf("coverage.BindRPCExternal: %w", err)
	}
	if evidenceRef == "" {
		return fmt.Errorf("coverage.BindRPCExternal: 须附证据引用（commit/job 或 RunID）")
	}
	return k.appendCoverage(CoverageRecord{
		Kind: coverageKindRPC, CaseID: caseID, RPC: rpc,
		EvidenceLevel: EvidenceBoth, Observation: observation,
		EvidenceTests: tests, EvidenceRef: evidenceRef,
	})
}

// BindRPCIntegration 落账「无真实外部观察路径、由同 commit 直接契约/集成测试承接」的 RPC
// （证据来源 INTEGRATION；公网不可达不自动标 N/A）。其结论无法由套件结果派生，由调用方在核对
// 当前 commit 的直接证据后显式登记（纪律 9）；evidenceTests 为直接证据里承接该 RPC 的测试函数全名
// （至少 1 个），覆盖报告据此列出「仅集成覆盖」及原因，不得虚构 REST 路径。
func (k *Kit) BindRPCIntegration(caseID, rpc, observation, conclusion string, evidenceTests []string, evidenceRef string) error {
	if caseID == "" {
		return fmt.Errorf("coverage.BindRPCIntegration: 用例 ID 不能为空")
	}
	if !isRegisteredRPC(rpc) {
		return fmt.Errorf("coverage.BindRPCIntegration: %q 不在 29 个 proto RPC 清单内", rpc)
	}
	if observation == "" {
		return fmt.Errorf("coverage.BindRPCIntegration: 须写明无法黑盒构造的原因与直接证据说明")
	}
	if !validConclusions[conclusion] {
		return fmt.Errorf("coverage.BindRPCIntegration: 非法结论 %q", conclusion)
	}
	tests, err := normalizeEvidenceTests(evidenceTests)
	if err != nil {
		return fmt.Errorf("coverage.BindRPCIntegration: %w", err)
	}
	if evidenceRef == "" {
		return fmt.Errorf("coverage.BindRPCIntegration: 须附证据引用（commit/job 或 RunID）")
	}
	return k.appendCoverage(CoverageRecord{
		Kind: coverageKindRPC, CaseID: caseID, RPC: rpc,
		EvidenceLevel: EvidenceIntegration, Conclusion: conclusion,
		Observation: observation, EvidenceTests: tests, EvidenceRef: evidenceRef,
	})
}

// normalizeEvidenceTests 去空白、去空项并校验用例名形态；一个不剩即拒绝（空清单会让对账恒真）。
func normalizeEvidenceTests(tests []string) ([]string, error) {
	out := make([]string, 0, len(tests))
	for _, name := range tests {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if strings.ContainsAny(name, " \t\n") {
			return nil, fmt.Errorf("用例名 %q 含空白（须为 go test 的用例/子用例全名）", name)
		}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("须列出至少一个承接该 RPC 的用例名")
	}
	return out, nil
}

func (k *Kit) appendCoverage(r CoverageRecord) error {
	if k == nil || k.Cfg == nil {
		return fmt.Errorf("coverage: Kit 未初始化")
	}
	r.RunID = k.RunID
	r.TestName = k.TestName
	r.At = time.Now().UTC()
	// 落盘前统一脱敏（GC46）：依赖说明/观察路径是自由文本，可能误带 key=value 形态凭据，
	// 故走 redactText（含键值兜底），不只做 URL/DSN 形态剥离。
	r.Dependency = redactText(r.Dependency)
	r.Observation = redactText(r.Observation)
	r.EvidenceRef = redactText(r.EvidenceRef)
	r.CaseID = redactText(r.CaseID)
	for i, name := range r.EvidenceTests {
		r.EvidenceTests[i] = redactText(name)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("序列化覆盖记录: %w", err)
	}
	if err := os.MkdirAll(k.Cfg.EvidenceDir, 0o755); err != nil {
		return fmt.Errorf("创建证据目录: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(k.Cfg.EvidenceDir, coverageFileName),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("打开覆盖记录文件: %w", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("写覆盖记录: %w", err)
	}
	return nil
}

// ReadCoverageRecords 读取一个证据目录（= 一轮 RunID）内累积的全部覆盖记录。
// 文件不存在返回空切片（该轮尚未登记），不报错。
func ReadCoverageRecords(dir string) ([]CoverageRecord, error) {
	data, err := os.ReadFile(filepath.Join(dir, coverageFileName))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读覆盖记录: %w", err)
	}
	var out []CoverageRecord
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var r CoverageRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("覆盖记录第 %d 行非 JSON: %w", i+1, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// DuplicateCoverageRecords 返回同一证据目录内「定位键 + 用例 ID + 测试名 + 结论/落位」重复的记录
// （每组重复只返回第二次出现的那条）。
// 覆盖记录文件与其它证据一样只追加不截断（纪律 7：重跑定位沿用同一 RunID 留首次失败证据），
// 一旦出现重复即说明该目录混入了上一次尝试的记录——未绑定检查会被旧记录虚满足，
// 调用方须据此失败并换新 RunID（或归档旧目录），而不是带着混合记录继续对账。
func DuplicateCoverageRecords(records []CoverageRecord) []CoverageRecord {
	seen := make(map[string]int, len(records))
	var out []CoverageRecord
	for _, r := range records {
		key := strings.Join([]string{
			r.Kind, r.Method, r.Path, r.RPC, r.CaseID, r.TestName, r.Conclusion, r.Profile, r.Dependency,
		}, "\x00")
		seen[key]++
		if seen[key] == 2 {
			out = append(out, r)
		}
	}
	return out
}

// UnboundOperations 返回阶段 0 清单中尚无绑定（含 BLOCKED 登记）的 operation。
// 只认 operation 记录——RPC 记录不得顶替 operation 绑定（横向规则与 operation 绑定互不替代）。
func UnboundOperations(records []CoverageRecord) []Operation {
	bound := make(map[string]bool, len(records))
	for _, r := range records {
		if r.Kind == coverageKindOperation {
			bound[r.Method+" "+r.Path] = true
		}
	}
	var out []Operation
	for _, op := range operationRegistry {
		if !bound[op.Key()] {
			out = append(out, op)
		}
	}
	return out
}

func isRegisteredOperation(method, path string) bool {
	return slices.ContainsFunc(operationRegistry, func(op Operation) bool {
		return op.Method == method && op.Path == path
	})
}

// rpcRegistry 是 29 个 proto RPC 的全名（8 service；common.proto 无 RPC）。
// 来源：proto/{ca,order,payment,product,sourcing,user}/v1/*.proto 实测。
var rpcRegistry = []string{
	"ceramic_trade.ca.v1.CertificateService/IssueCertificate",
	"ceramic_trade.ca.v1.CertificateService/VerifySignature",
	"ceramic_trade.ca.v1.CertificateService/RevokeCertificate",
	"ceramic_trade.ca.v1.CertificateService/GetCertificate",
	"ceramic_trade.ca.v1.ContractService/ContractRender",
	"ceramic_trade.ca.v1.ContractService/SubmitSignature",
	"ceramic_trade.ca.v1.ContractService/VoidContract",
	"ceramic_trade.ca.v1.ContractService/GetContractStatus",
	"ceramic_trade.order.v1.OrderService/GetOrderStats",
	"ceramic_trade.payment.v1.PaymentService/CreatePayment",
	"ceramic_trade.payment.v1.PaymentService/Refund",
	"ceramic_trade.payment.v1.PaymentService/ConfirmPay",
	"ceramic_trade.payment.v1.PaymentService/ClosePayment",
	"ceramic_trade.payment.v1.PaymentService/QueryPayment",
	"ceramic_trade.payment.v1.PaymentService/GetPaymentStats",
	"ceramic_trade.product.v1.ProductService/GetProduct",
	"ceramic_trade.product.v1.ProductService/GetSku",
	"ceramic_trade.product.v1.ProductService/ListProducts",
	"ceramic_trade.product.v1.ProductService/GetProductPrice",
	"ceramic_trade.product.v1.ProductService/GetProductStats",
	"ceramic_trade.product.v1.CouponService/ValidateCoupon",
	"ceramic_trade.product.v1.CouponService/RedeemCoupon",
	"ceramic_trade.product.v1.CouponService/RollbackCoupon",
	"ceramic_trade.product.v1.CouponService/QueryCouponOperation",
	"ceramic_trade.sourcing.v1.SourcingService/GetSourcingStats",
	"ceramic_trade.user.v1.UserService/GetUser",
	"ceramic_trade.user.v1.UserService/GetUserStats",
	"ceramic_trade.user.v1.UserService/ListUserIDsByRole",
	"ceramic_trade.user.v1.UserService/ListUsersByIDs",
}

// RPCRegistry 返回 29 个 proto RPC 全名副本。
func RPCRegistry() []string {
	out := make([]string, len(rpcRegistry))
	copy(out, rpcRegistry)
	return out
}

func isRegisteredRPC(rpc string) bool {
	return slices.Contains(rpcRegistry, rpc)
}

// UnboundRPCs 返回尚无落账记录的 RPC 全名（覆盖台账 F 逐条有结论的对账基准）。
func UnboundRPCs(records []CoverageRecord) []string {
	bound := make(map[string]bool, len(records))
	for _, r := range records {
		if r.Kind == coverageKindRPC {
			bound[r.RPC] = true
		}
	}
	var out []string
	for _, r := range rpcRegistry {
		if !bound[r] {
			out = append(out, r)
		}
	}
	return out
}
