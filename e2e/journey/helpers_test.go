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