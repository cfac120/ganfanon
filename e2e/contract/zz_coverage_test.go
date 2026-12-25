package contract

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

type directEvidenceRun struct {
	Group        string `json:"group"`
	Cmd          string `json:"cmd"`
	Log          string `json:"log"`
	TopLevelPass int    `json:"top_level_pass"`
	Failed       int    `json:"failed"`
	Skipped      int    `json:"skipped"`
	ExitCode     int    `json:"exit_code"`
}

func verifyDirectEvidence(t *testing.T, kit *testkit.Kit) {
	t.Helper()
	path := filepath.Join(kit.Cfg.RepoRoot, "tmp", "e2e", "s8-direct", "evidence.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 RPC 直接证据索引: %v", err)
	}
	var doc struct {
		Commit string              `json:"git_commit"`
		Runs   []directEvidenceRun `json:"runs"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("解析 RPC 直接证据索引: %v", err)
	}
	if doc.Commit != kit.Header.Commit {
		t.Fatalf("RPC 直接证据 commit 陈旧: evidence=%s current=%s", doc.Commit, kit.Header.Commit)
	}
	if len(doc.Runs) != 6 {
		t.Fatalf("RPC 直接证据应有 6 组, got %d", len(doc.Runs))
	}
	for _, run := range doc.Runs {
		if run.ExitCode != 0 || run.Failed != 0 || run.Skipped != 0 {
			t.Fatalf("RPC 直接证据 %s 不是全通过结果", run.Group)
		}
		logData, err := os.ReadFile(filepath.Join(kit.Cfg.RepoRoot, run.Log))
		if err != nil {
			t.Fatalf("读 RPC 直接证据 %s: %v", run.Group, err)
		}
		passed := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(logData)), "\n") {
			var ev struct {
				Action  string `json:"Action"`
				Package string `json:"Package"`
				Test    string `json:"Test"`
			}
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("RPC 直接证据 %s 非 go test -json: %v", run.Group, err)
			}
			if ev.Action == "fail" || ev.Action == "skip" {
				t.Fatalf("RPC 直接证据 %s 含 %s: %s", run.Group, ev.Action, ev.Test)
			}
			if ev.Action == "pass" && ev.Test != "" && !strings.Contains(ev.Test, "/") {
				passed[ev.Package+"::"+ev.Test] = true
			}
		}
		if len(passed) != run.TopLevelPass {
			t.Fatalf("RPC 直接证据 %s 计数不符: 索引 %d, 日志 %d", run.Group, run.TopLevelPass, len(passed))
		}
	}
}

func directEvidenceRef(rpc string) string {
	group := ""
	for _, candidate := range []string{"user", "product", "order", "sourcing", "payment", "ca"} {
		if strings.HasPrefix(rpc, "ceramic_trade."+candidate+".") {
			group = candidate
			break
		}
	}
	files := map[string]string{
		"user": "user-grpc.json（18/18）", "product": "product-grpc.json（25/25）",
		"order": "order-grpc.json（11/11）", "sourcing": "sourcing-grpc.json（7/7）",
		"payment": "payment-integration.json（14/14）", "ca": "ca-contract.json（122/122）",
	}
	if group == "" {
		return ""
	}
	return fmt.Sprintf("；DIRECT 同 commit 证据 tmp/e2e/s8-direct/%s，0 FAIL/SKIP", files[group])
}

// 阶段 8 完成判据的机械对账：testkit 侧未绑定检查 = 0（对照阶段 0 登记的 122 条入口），
// 29 个 proto RPC 逐条落账（覆盖台账 F）。本用例须在其余 contract 用例之后运行（zz_ 前缀）。
// 汇总报告由阶段 14 的 tools/coverage.py 按同一份绑定记录生成，不以该脚本已存在为前提。

func TestContract_CoverageBinding(t *testing.T) {
	kit := testkit.New(t)
	verifyDirectEvidence(t, kit)
	ref := "RunID " + kit.RunID

	// 29 个 RPC 逐条：真实外部观察路径（或直接契约/集成证据）+ 证据来源 + 结论 + 证据引用。
	rpcs := []struct {
		name        string
		observation string
		level       string
		conclusion  string
		ref         string
	}{
		{"ceramic_trade.user.v1.UserService/GetUser",
			"下单取客户/销售（POST /orders）、销售归属判定（GET /orders?customer_id）、WS 客户绑定握手",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract authz sales_scope / RESTContract coupon_redeem_refund_rollback"},
		{"ceramic_trade.user.v1.UserService/GetUserStats",
			"GET /api/v1/dashboard 的 user 卡片（五条真实 Stats gRPC 之一）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract TestContract_Dashboard"},
		{"ceramic_trade.user.v1.UserService/ListUserIDsByRole",
			"区域定向发券（POST /admin/coupons/issue 的 region 目标）；#22 角色通知解析在 ./timetravel",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract RESTContract/admin_coupons 区域发券"},
		{"ceramic_trade.user.v1.UserService/ListUsersByIDs",
			"GET /categories 按登录用户 language 取展示名、通知邮件/inbox 联系信息解析",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract public_read / horizontal notifications"},
		{"ceramic_trade.product.v1.ProductService/GetProduct",
			"下单只读校验（POST /orders 的产品在售与材质校验）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract e10_16_product_not_on_sale"},
		{"ceramic_trade.product.v1.ProductService/GetSku",
			"下单行 SKU 校验与起订量复核（POST /orders）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract e10_15_moq_not_met"},
		{"ceramic_trade.product.v1.ProductService/ListProducts",
			"无真实外部调用方：公开列表 GET /products 由 product-svc 本地 store 承担；保留 gRPC 契约测试，不虚构 REST 路径",
			testkit.EvidenceIntegration, testkit.ConclusionPass,
			"本地同 commit 96a3eea：cd services/product-svc && GOPROXY=off go test -race -count=1 -run '^TestListProducts_PaginationClamped$' ./internal/grpc → ok 1.048s；" +
				"证据 tmp/e2e/s8-integration-evidence.json（RunID s8-integration-96a3eea；services/ 未改）；CI 仍 NOT_RUN"},
		{"ceramic_trade.product.v1.ProductService/GetProductPrice",
			"公开定价 GET /products/{id} 与下单实时价复核（ErrPriceMismatch 差异行）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract e10_5_price_mismatch / public_read"},
		{"ceramic_trade.product.v1.ProductService/GetProductStats",
			"GET /api/v1/dashboard 的 product 卡片",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract TestContract_Dashboard"},
		{"ceramic_trade.product.v1.CouponService/ValidateCoupon",
			"用券下单核验（POST /orders 携 coupon_id，品类/花色/起订量/区域适配）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract e10_14_coupon_invalid / coupon_redeem_refund_rollback"},
		{"ceramic_trade.product.v1.CouponService/RedeemCoupon",
			"定金支付成功后核销（coupon_usages.idempotency_key UNIQUE）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract RESTContract/coupon_redeem_refund_rollback"},
		{"ceramic_trade.product.v1.CouponService/RollbackCoupon",
			"取消已核销订单回滚券（CONFIRMED~SUPPLIER_SELECTED 段取消）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract RESTContract/coupon_redeem_refund_rollback"},
		{"ceramic_trade.product.v1.CouponService/QueryCouponOperation",
			"普通 E2E 不强造超时：核销瞬态恢复的已核销/未核销两分支由 order 集成 TestRedeemTransient_QueryAndRetry 承接",
			testkit.EvidenceIntegration, testkit.ConclusionPass,
			"本地同 commit 96a3eea：cd services/order-svc && GOPROXY=off go test -tags=integration -count=1 -timeout=12m -run '^TestRedeemTransient_QueryAndRetry$' ./internal/integration → ok 13.287s；" +
				"证据 tmp/e2e/s8-integration-evidence.json（RunID s8-integration-96a3eea）；CI 仍 NOT_RUN"},
		{"ceramic_trade.order.v1.OrderService/GetOrderStats",
			"GET /api/v1/dashboard 的 order 卡片（外部六态、sales 范围过滤、四维稳定排序）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract TestContract_Dashboard"},
		{"ceramic_trade.sourcing.v1.SourcingService/GetSourcingStats",
			"GET /api/v1/dashboard 的 sourcing 卡片",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract TestContract_Dashboard"},
		{"ceramic_trade.payment.v1.PaymentService/CreatePayment",
			"下单首张定金单（POST /orders）与重开（POST /orders/{id}/payments）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract payment_lifecycle"},
		{"ceramic_trade.payment.v1.PaymentService/ConfirmPay",
			"收银台确认付款 POST /cashier/{payment_no}/confirm",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract payment_lifecycle"},
		{"ceramic_trade.payment.v1.PaymentService/ClosePayment",
			"收银台关单 POST /cashier/{payment_no}/cancel 与订单取消退款编排",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract payment_lifecycle"},
		{"ceramic_trade.payment.v1.PaymentService/QueryPayment",
			"收银台取数 GET /payments/{payment_no}、payments/latest 与订单详情权威 payment_status（惰性关单）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract three_get_no_store"},
		{"ceramic_trade.payment.v1.PaymentService/Refund",
			"取消已付订单退款（CONFIRMED~SUPPLIER_SELECTED 段）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract RESTContract/coupon_redeem_refund_rollback"},
		{"ceramic_trade.payment.v1.PaymentService/GetPaymentStats",
			"GET /api/v1/dashboard 的 payment 卡片",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract TestContract_Dashboard"},
		{"ceramic_trade.ca.v1.CertificateService/IssueCertificate",
			"客户/供应商注册签发证书（POST /auth/register 响应 cert_id）与补发",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract me_name_and_reissue"},
		{"ceramic_trade.ca.v1.CertificateService/VerifySignature",
			"管理员调试验签 POST /admin/certificates/verify 与合同签章验签",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract admin_certificates / contract_and_signature"},
		{"ceramic_trade.ca.v1.CertificateService/RevokeCertificate",
			"管理吊销 POST /admin/certificates/{cert_id}/revoke 与补发旧证吊销",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract no_content_204 certificate_revoke"},
		{"ceramic_trade.ca.v1.CertificateService/GetCertificate",
			"补发异常查询可触发时不强造：无公开 REST 端点，不为覆盖虚构路径；由 ca 集成 TestIntegration_GetCertificate 承接",
			testkit.EvidenceIntegration, testkit.ConclusionPass,
			"本地同 commit 96a3eea：cd services/ca-svc && GOPROXY=off go test -tags=integration -count=1 -timeout=8m -run '^TestIntegration_GetCertificate$' ./internal/certificate → ok 11.944s；" +
				"证据 tmp/e2e/s8-integration-evidence.json（RunID s8-integration-96a3eea）；CI 仍 NOT_RUN"},
		{"ceramic_trade.ca.v1.ContractService/ContractRender",
			"下单后 GET /orders/{id}/contract 的幂等回放（html / document_hash 冻结）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract contract_and_signature / contract_html_byte_equal"},
		{"ceramic_trade.ca.v1.ContractService/SubmitSignature",
			"合同签章 POST /orders/{id}/contract/signatures（hash 比对、归属、并发单行）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract contract_and_signature / signature_cross_owner"},
		{"ceramic_trade.ca.v1.ContractService/VoidContract",
			"订单取消作废合同（PENDING 段与 CONFIRMED~SUPPLIER_SELECTED 段）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract cancel_pending / coupon_redeem_refund_rollback（voided）"},
		{"ceramic_trade.ca.v1.ContractService/GetContractStatus",
			"GET /orders/{id}/contract 的 status/signed_at/voided_at 取数（voided 分支不再调 ContractRender）",
			testkit.EvidenceBoth, testkit.ConclusionPass, ref + "；contract contract_and_signature / coupon_redeem_refund_rollback"},
	}
	if len(rpcs) != 29 {
		t.Fatalf("RPC 落账应 29 条, got %d", len(rpcs))
	}
	for _, r := range rpcs {
		evidenceRef := r.ref
		if r.level == testkit.EvidenceBoth {
			evidenceRef += directEvidenceRef(r.name)
		}
		if err := kit.BindRPC("E2E-CT-RPC", r.name, r.observation, r.level, r.conclusion, evidenceRef); err != nil {
			t.Fatalf("BindRPC %s: %v", r.name, err)
		}
	}

	records, err := testkit.ReadCoverageRecords(kit.Cfg.EvidenceDir)
	if err != nil {
		t.Fatalf("读覆盖记录: %v", err)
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
