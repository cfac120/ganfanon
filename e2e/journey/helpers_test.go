package journey

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 journey 共享 setup helper。全部经真实外部入口；只读断言经只读观察账号。

// setupObservers 打开 6 库只读观察账号并自检 SHOW GRANTS 仅 SELECT（§5.4 判据）。
func setupObservers(t *testing.T, kit *testkit.Kit, ctx context.Context) *testkit.Observers {
	t.Helper()
	obs, err := testkit.OpenObservers(kit)
	if err != nil {
		t.Fatalf("打开只读观察账号失败（journey 必需，先跑 e2e-bootstrap 并导出 DSN）: %v", err)
	}
	t.Cleanup(func() { obs.Close() })
	if err := obs.CheckReadOnly(ctx); err != nil {
		t.Fatalf("只读账号权限自检失败: %v", err)
	}
	return obs
}

func mustFactory(t *testing.T, kit *testkit.Kit) *testkit.Factory {
	t.Helper()
	f, err := testkit.NewFactory(kit.RunID)
	if err != nil {
		t.Fatalf("构造随机工厂: %v", err)
	}
	return f
}

func mustBootstrap(t *testing.T, kit *testkit.Kit) *testkit.Actor {
	t.Helper()
	a, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员入口身份: %v", err)
	}
	return a
}

// mustFullFixture 构建 §5.2 全部角色（业务写规模 journey 用）。
func mustFullFixture(t *testing.T, kit *testkit.Kit) *testkit.IdentityFixture {
	t.Helper()
	fx, err := testkit.BuildIdentityFixture(kit)
	if err != nil {
		t.Fatalf("构建身份 fixture: %v", err)
	}
	return fx
}

// coefficientMaps 读取区域/质量系数种子（独立计算展示价用）。
func coefficientMaps(t *testing.T, ctx context.Context, obs *testkit.Observers) (region, quality map[int]string) {
	t.Helper()
	region, quality, err := obs.ProductCoefficients(ctx)
	if err != nil {
		t.Fatalf("读系数种子: %v", err)
	}
	return region, quality
}

func expectNoOrderEffects(t *testing.T, ctx context.Context, obs *testkit.Observers, idemKey string) {
	t.Helper()
	got, err := obs.OrderSideEffectsByIdempotencyKey(ctx, idemKey)
	if err != nil {
		t.Fatalf("查负向订单/支付副作用: %v", err)
	}
	if got.Orders != 0 || got.PaymentLedgers != 0 || got.PaymentTransactions != 0 {
		t.Fatalf("负向不得产生订单/支付副作用: %+v", got)
	}
}

func assertTagsEqual(t *testing.T, got, want []testkit.Tag) {
	t.Helper()
	toMap := func(tags []testkit.Tag) map[string]int {
		m := make(map[string]int, len(tags))
		for _, tag := range tags {
			m[tag.Category] = tag.QualityStandard
		}
		return m
	}
	gm, wm := toMap(got), toMap(want)
	if len(got) != len(gm) || len(want) != len(wm) || len(gm) != len(wm) {
		t.Fatalf("标签集合不符: got=%v want=%v", got, want)
	}
	for k, v := range wm {
		if gv, ok := gm[k]; !ok || gv != v {
			t.Fatalf("标签不符: got=%v want=%v", got, want)
		}
	}
}

func assertOrderSnapshotKeys(t *testing.T, m map[string]any, orderID, wantStatus string) {
	t.Helper()
	testkit.ExpectExactKeys(t, m,
		"order_id", "order_no", "status", "quality_standard", "customer_id", "customer_name",
		"sales_id", "supplier_id", "supplier_lead_days", "created_at", "total_amount", "coupon_amount",
		"order_items", "confirmed_at", "sourcing_at", "sourcing_review_at", "supplier_selected_at",
		"production_at", "qc_passed_at", "shipped_at", "completed_at", "cancelled_at",
		"payment_no", "payment_status", "shipping", "fulfillment_progress", "qc_reports", "prepared_at")
	if m["order_id"] != orderID || m["status"] != wantStatus {
		t.Fatalf("订单快照不符: order_id=%v status=%v, want %s/%s", m["order_id"], m["status"], orderID, wantStatus)
	}
	if _, ok := m["payment_status"].(string); !ok || m["payment_status"] == "" {
		t.Fatalf("订单快照 payment_status 非空字符串: %v", m["payment_status"])
	}
	if _, ok := m["order_items"].([]any); !ok || len(m["order_items"].([]any)) == 0 {
		t.Fatalf("订单快照 order_items 非空数组: %T", m["order_items"])
	}
	created, _ := m["created_at"].(string)
	testkit.ExpectISO8601UTC(t, created)
	for _, k := range []string{"confirmed_at", "sourcing_at", "sourcing_review_at", "supplier_selected_at", "production_at", "qc_passed_at", "shipped_at", "completed_at", "cancelled_at", "prepared_at"} {
		if v, ok := m[k]; ok && v != nil {
			s, ok := v.(string)
			if !ok {
				t.Fatalf("时间字段 %s 非字符串", k)
			}
			testkit.ExpectISO8601UTC(t, s)
		}
	}
}
