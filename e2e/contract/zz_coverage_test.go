package contract

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 完成判据的机械对账：testkit 侧未绑定检查 = 0（对照阶段 0 登记的 122 条入口），
// 29 个 proto RPC 逐条落账（覆盖台账 F）。本用例须在其余 contract 用例之后运行（zz_ 前缀）。
// 汇总报告由阶段 14 的 tools/coverage.py 按同一份绑定记录生成，不以该脚本已存在为前提。
//
// RPC 落账口径（总述 §4.4）：
//   - 有真实外部观察路径的 RPC 记 BOTH：结论留空，由覆盖报告把 evidence_tests 与本轮 go test 结果对账；
//     直接证据半侧在本用例按当前 commit 核验索引后登记（不预写 PASS、不硬编码计数）。
//   - 无外部观察路径的 RPC 记 INTEGRATION：结论显式登记，前提是同 commit 直接证据日志里点名的测试
//     函数确有 pass 事件——否则本用例失败，不落账。

// directEvidenceIndexRel 是 tools/rpc_evidence.py 每轮重取的 RPC 直接证据索引（make e2e 依赖 e2e-rpc-evidence）。
const directEvidenceIndexRel = "tmp/e2e/s8-direct/evidence.json"

// directGroupCmd 是每组直接证据必须执行的命令（与 tools/rpc_evidence.py 的 RUNS 一致）。
// 索引里的 cmd 与此不符即拒绝：防止「跑过别的命令」的日志被当作该组的同 commit 直接证据。
var directGroupCmd = map[string]string{
	"user":    "cd services/user-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
	"product": "cd services/product-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
	// 阶段 9 第 6 类：支付随机性使外部 RedeemCoupon 可能先后发生，确定性并发由 product 集成承接。
	"product-integration": "cd services/product-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m -run '^TestIntegration_ConcurrentRedeem$' ./internal/integration",
	"order":               "cd services/order-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
	"sourcing":            "cd services/sourcing-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
	"ca":                  "cd services/ca-svc && GOPROXY=off go test -json -race -count=1 ./internal/certificate ./internal/contract",
	"payment":             "cd services/payment-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m ./internal/integration",
	// 仅集成覆盖的 RPC（见 rpcEvidenceRows）与 E10⑩（03 §8.4）：点名承接的集成测试函数，逐轮重取。
	"ca-integration":    "cd services/ca-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m -run '^TestIntegration_GetCertificate$' ./internal/certificate",
	"order-integration": "cd services/order-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=12m -run '^(TestRedeemTransient_QueryAndRetry|TestCancel_PaymentRace|TestCancelRefund_DoublePathConcurrent)$' ./internal/integration",
	// GW2④（03 §8.3）：上游截断 / 502/504 确定性故障的 gateway 集成证据，逐轮重取。
	"gateway": "cd services/gateway && GOPROXY=off go test -json -short -race -count=1 -run '^TestProxy_UpstreamFailures$' ./internal/integration",
	// 阶段 9 第 8 类：并发首条 WS 消息的 notify 集成证据（WS 帧无逐帧 tracing，并发语义由此承接），逐轮重取。
	"notify": "cd services/notify-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m -run '^TestMust_ConversationConcurrentCreate$' ./internal/integration",
}

type directEvidenceRun struct {
	Group        string `json:"group"`
	Cmd          string `json:"cmd"`
	Log          string `json:"log"`
	TopLevelPass int    `json:"top_level_pass"`
	Failed       int    `json:"failed"`
	Skipped      int    `json:"skipped"`
	ExitCode     int    `json:"exit_code"`
}

type directEvidenceIndex struct {
	Commit            string              `json:"git_commit"`
	WorkspaceClean    bool                `json:"workspace_clean"`
	DirtyPaths        []string            `json:"dirty_paths"`
	ServicesUnchanged bool                `json:"services_unchanged"`
	Runs              []directEvidenceRun `json:"runs"`
}

// directRun 是一组已核验的直接证据：仓库相对日志路径、顶层测试名集合（点名查找用）
// 与逐包口径的顶层通过数。
type directRun struct {
	Log     string
	Passed  map[string]bool
	PassCnt int
}

// verifyDirectEvidence 按当前 commit 核验 RPC 直接证据索引及其日志，并返回各组结果。
// required 为「组 → 该组必须出现 pass 事件的测试函数名」；由 RPC 落账表派生，不另写死清单。
func verifyDirectEvidence(t *testing.T, kit *testkit.Kit, required map[string][]string) map[string]directRun {
	t.Helper()
	path := filepath.Join(kit.Cfg.RepoRoot, filepath.FromSlash(directEvidenceIndexRel))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 RPC 直接证据索引: %v", err)
	}
	var doc directEvidenceIndex
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("解析 RPC 直接证据索引: %v", err)
	}
	if doc.Commit != kit.Header.Commit {
		t.Fatalf("RPC 直接证据 commit 陈旧: evidence=%s current=%s", doc.Commit, kit.Header.Commit)
	}
	// services/ 有未提交改动时，直接证据对应的是工作区而非 commit，不能登记为「同 commit」证据。
	if !doc.ServicesUnchanged {
		t.Fatalf("RPC 直接证据生成时 services/ 有未提交改动，无法归属到 commit %s：%v", doc.Commit, doc.DirtyPaths)
	}
	if len(doc.Runs) == 0 {
		t.Fatalf("RPC 直接证据索引没有任何运行记录: %s", directEvidenceIndexRel)
	}
	runs := make(map[string]directRun, len(doc.Runs))
	for _, run := range doc.Runs {
		wantCmd, known := directGroupCmd[run.Group]
		if !known {
			t.Fatalf("RPC 直接证据 %q 组未登记（须与 tools/rpc_evidence.py 的 RUNS 同步）", run.Group)
		}
		if run.Cmd != wantCmd {
			t.Fatalf("RPC 直接证据 %s 组命令不符:\n  索引 %s\n  期望 %s", run.Group, run.Cmd, wantCmd)
		}
		if run.ExitCode != 0 || run.Failed != 0 || run.Skipped != 0 {
			t.Fatalf("RPC 直接证据 %s 不是全通过结果: %+v", run.Group, run)
		}
		if _, dup := runs[run.Group]; dup {
			t.Fatalf("RPC 直接证据索引 %s 组重复", run.Group)
		}
		if !strings.HasPrefix(run.Log, "tmp/e2e/s8-direct/") {
			t.Fatalf("RPC 直接证据 %s 日志路径不在本轮直接证据目录: %s", run.Group, run.Log)
		}
		logData, err := os.ReadFile(filepath.Join(kit.Cfg.RepoRoot, filepath.FromSlash(run.Log)))
		if err != nil {
			t.Fatalf("读 RPC 直接证据 %s: %v", run.Group, err)
		}
		// 计数按（包, 用例）去重，与索引（tools/check_go_test.py）同口径：ca 组两个包里有同名顶层用例。
		passed, err := testkit.ParseGoTestPassed(logData)
		if err != nil {
			t.Fatalf("RPC 直接证据 %s 日志不可用: %v", run.Group, err)
		}
		if passed.Total != run.TopLevelPass {
			t.Fatalf("RPC 直接证据 %s 计数不符: 索引 %d, 日志 %d", run.Group, run.TopLevelPass, passed.Total)
		}
		runs[run.Group] = directRun{Log: run.Log, Passed: passed.ByName, PassCnt: passed.Total}
	}
	for group, tests := range required {
		run, ok := runs[group]
		if !ok {
			t.Fatalf("RPC 直接证据缺 %s 组（先跑 make e2e-rpc-evidence）", group)
		}
		for _, name := range tests {
			if !run.Passed[name] {
				t.Fatalf("RPC 直接证据 %s 组里承接用例 %s 未通过（-run 模式或用例改名？）", group, name)
			}
		}
	}
	return runs
}

// directEvidenceGroup 按当前 commit 核验某一组直接证据（与 verifyDirectEvidence 同口径：commit、
// services/ 未改、命令与登记一致、退出码/失败/跳过、逐包口径计数、点名用例确有 pass 事件），
// 供 E10⑩ / GW2④ 这类随轮登记同 commit 证据的场景使用（不硬编码 commit 与计数）。
func directEvidenceGroup(t *testing.T, kit *testkit.Kit, group string, required ...string) directRun {
	t.Helper()
	path := filepath.Join(kit.Cfg.RepoRoot, filepath.FromSlash(directEvidenceIndexRel))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 RPC 直接证据索引: %v", err)
	}
	var doc directEvidenceIndex
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("解析 RPC 直接证据索引: %v", err)
	}
	if doc.Commit != kit.Header.Commit {
		t.Fatalf("%s 组直接证据 commit 陈旧: evidence=%s current=%s", group, doc.Commit, kit.Header.Commit)
	}
	if !doc.ServicesUnchanged {
		t.Fatalf("%s 组直接证据生成时 services/ 有未提交改动，无法归属到 commit %s：%v", group, doc.Commit, doc.DirtyPaths)
	}
	wantCmd, known := directGroupCmd[group]
	if !known {
		t.Fatalf("直接证据 %q 组未登记（须与 tools/rpc_evidence.py 的 RUNS 同步）", group)
	}
	for _, run := range doc.Runs {
		if run.Group != group {
			continue
		}
		if run.Cmd != wantCmd {
			t.Fatalf("直接证据 %s 组命令不符:\n  索引 %s\n  期望 %s", group, run.Cmd, wantCmd)
		}
		if run.ExitCode != 0 || run.Failed != 0 || run.Skipped != 0 {
			t.Fatalf("直接证据 %s 不是全通过结果: %+v", group, run)
		}
		if !strings.HasPrefix(run.Log, "tmp/e2e/s8-direct/") {
			t.Fatalf("直接证据 %s 日志路径不在本轮直接证据目录: %s", group, run.Log)
		}
		logData, err := os.ReadFile(filepath.Join(kit.Cfg.RepoRoot, filepath.FromSlash(run.Log)))
		if err != nil {
			t.Fatalf("读直接证据 %s: %v", group, err)
		}
		passed, err := testkit.ParseGoTestPassed(logData)
		if err != nil {
			t.Fatalf("直接证据 %s 日志不可用: %v", group, err)
		}
		if passed.Total != run.TopLevelPass {
			t.Fatalf("直接证据 %s 计数不符: 索引 %d, 日志 %d", group, run.TopLevelPass, passed.Total)
		}
		for _, name := range required {
			if !passed.ByName[name] {
				t.Fatalf("直接证据 %s 组里承接用例 %s 未通过（-run 模式或用例改名？）", group, name)
			}
		}
		return directRun{Log: run.Log, Passed: passed.ByName, PassCnt: passed.Total}
	}
	t.Fatalf("直接证据缺 %s 组（先跑 make e2e-rpc-evidence）", group)
	return directRun{}
}

// rpcEvidenceRow 是覆盖台账 F 的一行。observation 为真实外部观察路径，或无法黑盒构造的原因与直接证据说明。
// e2eTests 是承接该 RPC 的套件用例/子用例全名（结论由覆盖报告对账）；
// directGroup/directTests 仅 INTEGRATION 行填写：同 commit 直接证据里点名承接该 RPC 的测试函数。
type rpcEvidenceRow struct {
	name        string
	observation string
	e2eTests    []string
	directGroup string
	directTests []string
}

func rpcEvidenceRows() []rpcEvidenceRow {
	dash, contractSign, redeemRollback := "TestContract_Dashboard",
		"TestContract_RESTContract/contract_and_signature", "TestContract_RESTContract/coupon_redeem_refund_rollback"
	return []rpcEvidenceRow{
		{"ceramic_trade.user.v1.UserService/GetUser",
			"下单取客户/销售（POST /orders）、销售归属判定（GET /orders?customer_id）、WS 客户绑定握手",
			[]string{"TestContract_AuthzMatrix/sales_scope", "TestContract_RESTContract/order_ops/create_list_detail"}, "", nil},
		{"ceramic_trade.user.v1.UserService/GetUserStats", "GET /api/v1/dashboard 的 user 卡片（五条真实 Stats gRPC 之一）",
			[]string{dash}, "", nil},
		{"ceramic_trade.user.v1.UserService/ListUserIDsByRole",
			"区域定向发券（POST /admin/coupons/issue 的 region 目标）；#22 角色通知解析在 ./timetravel",
			[]string{"TestContract_RESTContract/admin_coupons"}, "", nil},
		{"ceramic_trade.user.v1.UserService/ListUsersByIDs",
			"GET /categories 按登录用户 language 取展示名、通知邮件/inbox 联系信息解析",
			[]string{"TestContract_RESTContract/public_read", "TestContract_HorizontalNotifications"}, "", nil},
		{"ceramic_trade.product.v1.ProductService/GetProduct", "下单只读校验（POST /orders 的产品在售与材质校验）",
			[]string{"TestContract_HorizontalE10/e10_16_product_not_on_sale"}, "", nil},
		{"ceramic_trade.product.v1.ProductService/GetSku", "下单行 SKU 校验与起订量复核（POST /orders）",
			[]string{"TestContract_HorizontalE10/e10_15_moq_not_met"}, "", nil},
		{"ceramic_trade.product.v1.ProductService/ListProducts",
			"无真实外部调用方：公开列表 GET /products 由 product-svc 本地 store 承担；保留 gRPC 契约测试，不虚构 REST 路径",
			nil, "product", []string{"TestListProducts_PaginationClamped"}},
		{"ceramic_trade.product.v1.ProductService/GetProductPrice", "公开定价 GET /products/{id} 与下单实时价复核（ErrPriceMismatch 差异行）",
			[]string{"TestContract_HorizontalE10/e10_5_price_mismatch", "TestContract_RESTContract/public_read"}, "", nil},
		{"ceramic_trade.product.v1.ProductService/GetProductStats", "GET /api/v1/dashboard 的 product 卡片",
			[]string{dash}, "", nil},
		{"ceramic_trade.product.v1.CouponService/ValidateCoupon", "用券下单核验（POST /orders 携 coupon_id，品类/花色/起订量/区域适配）",
			[]string{"TestContract_HorizontalE10/e10_14_coupon_invalid", redeemRollback}, "", nil},
		{"ceramic_trade.product.v1.CouponService/RedeemCoupon", "定金支付成功后核销（coupon_usages.idempotency_key UNIQUE）",
			[]string{redeemRollback}, "", nil},
		{"ceramic_trade.product.v1.CouponService/RollbackCoupon", "取消已核销订单回滚券（CONFIRMED~SUPPLIER_SELECTED 段取消）",
			[]string{redeemRollback}, "", nil},
		{"ceramic_trade.product.v1.CouponService/QueryCouponOperation",
			"普通 E2E 不强造超时：核销瞬态恢复的已核销/未核销两分支由 order 集成 TestRedeemTransient_QueryAndRetry 承接",
			nil, "order-integration", []string{"TestRedeemTransient_QueryAndRetry"}},
		{"ceramic_trade.order.v1.OrderService/GetOrderStats", "GET /api/v1/dashboard 的 order 卡片（外部六态、sales 范围过滤、四维稳定排序）",
			[]string{dash}, "", nil},
		{"ceramic_trade.sourcing.v1.SourcingService/GetSourcingStats", "GET /api/v1/dashboard 的 sourcing 卡片",
			[]string{dash}, "", nil},
		{"ceramic_trade.payment.v1.PaymentService/CreatePayment", "下单首张定金单（POST /orders）与重开（POST /orders/{id}/payments）",
			[]string{"TestContract_RESTContract/payment_lifecycle"}, "", nil},
		{"ceramic_trade.payment.v1.PaymentService/ConfirmPay", "收银台确认付款 POST /cashier/{payment_no}/confirm",
			[]string{"TestContract_RESTContract/payment_lifecycle"}, "", nil},
		{"ceramic_trade.payment.v1.PaymentService/ClosePayment", "收银台关单 POST /cashier/{payment_no}/cancel 与订单取消退款编排",
			[]string{"TestContract_RESTContract/payment_lifecycle"}, "", nil},
		{"ceramic_trade.payment.v1.PaymentService/QueryPayment",
			"收银台取数 GET /payments/{payment_no}、payments/latest 与订单详情权威 payment_status（惰性关单）",
			[]string{"TestContract_RESTContract/three_get_no_store"}, "", nil},
		{"ceramic_trade.payment.v1.PaymentService/Refund", "取消已付订单退款（CONFIRMED~SUPPLIER_SELECTED 段）",
			[]string{redeemRollback}, "", nil},
		{"ceramic_trade.payment.v1.PaymentService/GetPaymentStats", "GET /api/v1/dashboard 的 payment 卡片",
			[]string{dash}, "", nil},
		{"ceramic_trade.ca.v1.CertificateService/IssueCertificate", "客户/供应商注册签发证书（POST /auth/register 响应 cert_id）与补发",
			[]string{"TestContract_RESTContract/me_name_and_reissue"}, "", nil},
		{"ceramic_trade.ca.v1.CertificateService/VerifySignature", "管理员调试验签 POST /admin/certificates/verify 与合同签章验签",
			[]string{"TestContract_RESTContract/admin_certificates", contractSign}, "", nil},
		{"ceramic_trade.ca.v1.CertificateService/RevokeCertificate", "管理吊销 POST /admin/certificates/{cert_id}/revoke 与补发旧证吊销",
			[]string{"TestContract_RESTContract/no_content_204"}, "", nil},
		{"ceramic_trade.ca.v1.CertificateService/GetCertificate",
			"补发异常查询可触发时不强造：无公开 REST 端点，不为覆盖虚构路径；由 ca 集成 TestIntegration_GetCertificate 承接",
			nil, "ca-integration", []string{"TestIntegration_GetCertificate"}},
		{"ceramic_trade.ca.v1.ContractService/ContractRender", "下单后 GET /orders/{id}/contract 的幂等回放（html / document_hash 冻结）",
			[]string{contractSign, "TestContract_GatewayProxyAndSSR/contract_html_byte_equal"}, "", nil},
		{"ceramic_trade.ca.v1.ContractService/SubmitSignature", "合同签章 POST /orders/{id}/contract/signatures（hash 比对、归属、并发单行）",
			[]string{contractSign, "TestContract_AuthzMatrix/signature_cross_owner"}, "", nil},
		{"ceramic_trade.ca.v1.ContractService/VoidContract", "订单取消作废合同（PENDING 段与 CONFIRMED~SUPPLIER_SELECTED 段）",
			[]string{"TestContract_RESTContract/cancel_pending", redeemRollback}, "", nil},
		{"ceramic_trade.ca.v1.ContractService/GetContractStatus",
			"GET /orders/{id}/contract 的 status/signed_at/voided_at 取数（voided 分支不再调 ContractRender）",
			[]string{contractSign, redeemRollback}, "", nil},
	}
}

// rpcServiceGroup 取 RPC 全名的服务段（ceramic_trade.<svc>.v1.<Service>/<Method> → <svc>），
// 即覆盖台账 F「有真实外部观察路径」各行对应的直接证据组。
func rpcServiceGroup(rpc string) string {
	return strings.SplitN(strings.TrimPrefix(rpc, "ceramic_trade."), ".", 2)[0]
}

// e2eTestPackages 是 evidence_tests 可引用的套件包：顶层用例名前缀 → e2e 下的包目录。
var e2eTestPackages = map[string]string{
	"TestContract_":   "contract",
	"TestJourney_":    "journey",
	"TestSmoke_":      "smoke",
	"TestResilience_": "resilience",
}

// declaredTestNames 解析 e2e 各包的 _test.go，返回「包目录 → 顶层用例名与字面量子用例名集合」。
// RPC 记录引用的用例若已改名/删除，覆盖报告对账会查无此名；在落账时即拒绝。
// 动态拼名的子用例（t.Run(fmt.Sprintf)）不参与校验，evidence_tests 须引用字面量名。
func declaredTestNames(t *testing.T, repoRoot string) map[string]map[string]bool {
	t.Helper()
	out := make(map[string]map[string]bool, len(e2eTestPackages))
	for _, dir := range slices.Sorted(maps.Values(e2eTestPackages)) {
		names := map[string]bool{}
		files, err := filepath.Glob(filepath.Join(repoRoot, "e2e", dir, "*_test.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("找不到 e2e/%s 的测试源文件: %v", dir, err)
		}
		fset := token.NewFileSet()
		for _, file := range files {
			f, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				t.Fatalf("解析 %s: %v", file, err)
			}
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") || len(fd.Type.Params.List) != 1 {
					continue
				}
				if star, ok := fd.Type.Params.List[0].Type.(*ast.StarExpr); ok {
					if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "T" {
						names[fd.Name.Name] = true
					}
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Run" || len(call.Args) == 0 {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				if name, err := strconv.Unquote(lit.Value); err == nil {
					names[name] = true
				}
				return true
			})
		}
		out[dir] = names
	}
	return out
}

// checkDeclaredTestName 校验 evidence_tests 的一项：首段须是该包的顶层用例，其余各段须是包内声明的字面量子用例名。
func checkDeclaredTestName(declared map[string]map[string]bool, name string) error {
	parts := strings.Split(name, "/")
	for prefix, dir := range e2eTestPackages {
		if strings.HasPrefix(parts[0], prefix) {
			if !declared[dir][parts[0]] {
				return fmt.Errorf("%s 不是 e2e/%s 的顶层用例", parts[0], dir)
			}
			for _, sub := range parts[1:] {
				if !declared[dir][sub] {
					return fmt.Errorf("子用例名 %q 未在 e2e/%s 以字面量声明", sub, dir)
				}
			}
			return nil
		}
	}
	return fmt.Errorf("%s 的包不在可引用范围 %v", parts[0], slices.Sorted(maps.Keys(e2eTestPackages)))
}

func TestContract_CoverageBinding(t *testing.T) {
	kit := testkit.New(t)
	rows := rpcEvidenceRows()

	// 表须与 29 个 proto RPC 清单双向对应：漏行（静默略过）或多出未登记项（拼错/已改名）均拒绝。
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		if seen[r.name] {
			t.Fatalf("RPC 落账表重复: %s", r.name)
		}
		seen[r.name] = true
	}
	registry := make(map[string]bool, len(testkit.RPCRegistry()))
	for _, rpc := range testkit.RPCRegistry() {
		registry[rpc] = true
		if !seen[rpc] {
			t.Fatalf("RPC 落账表漏登 %s", rpc)
		}
	}
	for name := range seen {
		if !registry[name] {
			t.Fatalf("RPC 落账表含 29 个 proto RPC 清单之外的条目: %s", name)
		}
	}

	// 直接证据需求由表派生：BOTH 行按服务取组，INTEGRATION 行取指定组并点名承接测试。
	required := map[string][]string{}
	for _, r := range rows {
		group := r.directGroup
		if group == "" {
			group = rpcServiceGroup(r.name)
		}
		required[group] = append(required[group], r.directTests...)
	}
	runs := verifyDirectEvidence(t, kit, required)
	// GW2④（03 §8.3）：上游「响应头写出后断开 / 超时 / 连接失败」的截断响应与 502/504 确定性故障，
	// 由 gateway 集成 TestProxy_UpstreamFailures 承接；逐轮按当前 commit 重取并在此核验后登记
	// （真实下游停止仍归阶段 12 ./disruptive）。
	gwRun := directEvidenceGroup(t, kit, "gateway", "TestProxy_UpstreamFailures")
	if err := kit.SaveState(testkit.StateCurrent, "gw2_upstream_truncated", "GW2④", map[string]any{
		"source":               "INTEGRATION",
		"test":                 "TestProxy_UpstreamFailures",
		"evidence":             gwRun.Log,
		"evidence_commit":      kit.Header.Commit,
		"evidence_cmd":         directGroupCmd["gateway"],
		"top_level_pass":       gwRun.PassCnt,
		"real_downstream_stop": "NOT_RUN（归阶段 12 ./disruptive）",
	}); err != nil {
		t.Fatalf("登记 GW2④ 集成证据: %v", err)
	}
	declared := declaredTestNames(t, kit.Cfg.RepoRoot)
	short := kit.Header.Commit
	if len(short) > 7 {
		short = short[:7]
	}

	for _, r := range rows {
		switch {
		case r.directGroup != "":
			run := runs[r.directGroup]
			if len(r.e2eTests) != 0 {
				t.Fatalf("%s: INTEGRATION 行不得同时引用套件用例", r.name)
			}
			ref := fmt.Sprintf("同 commit %s 直接证据 %s：%s（%d 个顶层用例通过，0 FAIL/SKIP，services/ 未改；索引 %s）",
				short, run.Log, directGroupCmd[r.directGroup], run.PassCnt, directEvidenceIndexRel)
			if err := kit.BindRPCIntegration("E2E-CT-RPC", r.name, r.observation, testkit.ConclusionPass, r.directTests, ref); err != nil {
				t.Fatalf("BindRPCIntegration %s: %v", r.name, err)
			}
		default:
			for _, name := range r.e2eTests {
				if err := checkDeclaredTestName(declared, name); err != nil {
					t.Fatalf("%s: evidence_tests 引用无效: %v", r.name, err)
				}
			}
			run := runs[rpcServiceGroup(r.name)]
			ref := fmt.Sprintf("RunID %s；E2E 侧见 evidence_tests；DIRECT 同 commit %s 证据 %s（%d 个顶层用例通过，0 FAIL/SKIP，services/ 未改）",
				kit.RunID, short, run.Log, run.PassCnt)
			if err := kit.BindRPCExternal("E2E-CT-RPC", r.name, r.observation, r.e2eTests, ref); err != nil {
				t.Fatalf("BindRPCExternal %s: %v", r.name, err)
			}
		}
	}

	records, err := testkit.ReadCoverageRecords(kit.Cfg.EvidenceDir)
	if err != nil {
		t.Fatalf("读覆盖记录: %v", err)
	}
	// 记录须全部属于本轮 RunID：混入上一轮记录会让未绑定检查被旧记录虚满足（纪律 3 每轮唯一 RunID）。
	for _, r := range records {
		if r.RunID != kit.RunID {
			t.Errorf("覆盖记录混入其他轮次: kind=%s %s%s run_id=%s want=%s",
				r.Kind, r.Method, r.Path+r.RPC, r.RunID, kit.RunID)
		}
	}
	// 覆盖记录文件只追加：同 RunID 重跑会把上一次尝试的记录混进来，未绑定检查会被旧记录虚满足。
	if dups := testkit.DuplicateCoverageRecords(records); len(dups) != 0 {
		for _, d := range dups {
			t.Errorf("覆盖记录重复（证据目录混入了另一次尝试的记录，须换新 RunID）: %s %s %s case=%s test=%s",
				d.Kind, d.Method, d.Path+d.RPC, d.CaseID, d.TestName)
		}
		t.Fatalf("覆盖记录重复须 = 0, got %d", len(dups))
	}
	if unbound := testkit.UnboundOperations(records); len(unbound) != 0 {
		for _, op := range unbound {
			t.Errorf("未绑定 operation: %s %s（§%s）", op.Method, op.Path, op.Section)
		}
		t.Fatalf("testkit 侧未绑定检查须 = 0, got %d", len(unbound))
	}
	if unbound := testkit.UnboundRPCs(records); len(unbound) != 0 {
		t.Fatalf("RPC 未落账须 = 0, got %d: %v", len(unbound), unbound)
	}
	t.Logf("覆盖对账通过：122 条 REST 入口全部有绑定或 BLOCKED 登记，29 个 RPC 全部落账（RunID %s）", kit.RunID)
}
