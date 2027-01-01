package observability

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 10 可观测性 E2E 共享底座（03 阶段 10）。全部经真实外部入口；副作用断言经只读观察账号；
// 观测接口（ES/Prometheus/Jaeger）只读。普通 observability 只执行不中断服务的部分；
// 停服务/改配置子用例在 TestObservability_DisruptiveBlocked 登记 BLOCKED（阶段 12 回填）。

// obSetup 是单个用例的底座句柄（轻量身份集，仿 resilience newSetup；不建全量 fixture）。
type obSetup struct {
	kit       *testkit.Kit
	ctx       context.Context
	obs       *testkit.Observers
	f         *testkit.Factory
	bootstrap *testkit.Actor
	admin     *testkit.Actor
	sales     *testkit.Actor
	customer  *testkit.Actor
	product   *testkit.ProductFlow
	region    map[int]string
	quality   map[int]string
	// since 是本轮 ES 检索的 ts 下界（留 10 分钟余量覆盖宿主时钟偏差；精确归因靠本轮定位键）。
	since time.Time
}

func newSetup(t *testing.T) *obSetup {
	t.Helper()
	kit := testkit.New(t)
	ctx := context.Background()
	obs, err := testkit.OpenObservers(kit)
	if err != nil {
		t.Fatalf("打开只读观察账号（observability 必需，先跑 e2e-bootstrap 并导出 DSN）: %v", err)
	}
	t.Cleanup(func() { obs.Close() })
	if err := obs.CheckReadOnly(ctx); err != nil {
		t.Fatalf("只读账号权限自检: %v", err)
	}
	f, err := testkit.NewFactoryForKit(kit)
	if err != nil {
		t.Fatalf("随机工厂: %v", err)
	}
	bootstrap, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员: %v", err)
	}
	admin, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "admin", "obadmin", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("本轮 admin: %v", err)
	}
	sales, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "sales", "obsales", testkit.IdentitySpec{Language: "zh"})
	if err != nil {
		t.Fatalf("本轮销售: %v", err)
	}
	customer, _, err := testkit.RegisterCustomer(ctx, kit, f, "obcust", testkit.IdentitySpec{}, sales.EmployeeNo)
	if err != nil {
		t.Fatalf("注册客户（显式绑定销售）: %v", err)
	}
	pf, err := testkit.CreateProductFlow(ctx, kit, admin, f, testkit.ProductSpec{
		Category: "bone-china", Pattern: "ob-" + f.ClientMsgID(),
		Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "100.00", Moq: 1}},
	})
	if err != nil {
		t.Fatalf("创建产品: %v", err)
	}
	if err := testkit.SetProductStatus(ctx, kit, admin, pf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架: %v", err)
	}
	region, quality, err := obs.ProductCoefficients(ctx)
	if err != nil {
		t.Fatalf("读系数种子: %v", err)
	}
	return &obSetup{
		kit: kit, ctx: ctx, obs: obs, f: f, bootstrap: bootstrap, admin: admin,
		sales: sales, customer: customer, product: pf, region: region, quality: quality,
		since: time.Now().Add(-10 * time.Minute),
	}
}

// itemsFor 按客户区域 + 质量等级独立重算 snapshot_price（禁 float64）。
func (s *obSetup) itemsFor(t *testing.T, pf *testkit.ProductFlow, customerRegion, quality, qty int) []testkit.OrderItemInput {
	t.Helper()
	items := make([]testkit.OrderItemInput, 0, len(pf.Skus))
	for _, sk := range pf.Skus {
		price, err := testkit.RoundPrice2(sk.BasePrice, s.region[customerRegion], s.quality[quality])
		if err != nil {
			t.Fatalf("重算 snapshot_price: %v", err)
		}
		items = append(items, testkit.OrderItemInput{SkuID: sk.SKUID, Qty: qty, SnapshotPrice: price})
	}
	return items
}

// promTargets 是 configs/prometheus.yml 两个 job 的 8 个抓取目标（GC52 抓取目标表，OBS-001 ⑤）。
var promTargets = map[string]string{
	"gateway:8080":      "ceramic-services",
	"product-svc:8082":  "ceramic-services",
	"order-svc:8083":    "ceramic-services",
	"sourcing-svc:8084": "ceramic-services",
	"notify-svc:8089":   "ceramic-services",
	"user-svc:9081":     "ceramic-metrics-standalone",
	"ca-svc:9086":       "ceramic-metrics-standalone",
	"payment-svc:9085":  "ceramic-metrics-standalone",
}

// assertPromTargetsUp 断言两个 job 的 8 个抓取目标全部 up=1，且 instance→job 归属与配置一致；
// 返回 instance→"job=… up=…" 的实测映射（随状态证据落盘，供按证据内容复核）。
func assertPromTargetsUp(t *testing.T, kit *testkit.Kit) map[string]string {
	t.Helper()
	samples, err := kit.PromQuery(context.Background(), `up{job=~"ceramic-services|ceramic-metrics-standalone"}`)
	if err != nil {
		t.Fatalf("Prometheus 查询 up: %v", err)
	}
	if len(samples) != len(promTargets) {
		t.Fatalf("两个 job 应共 %d 个抓取目标, got %d", len(promTargets), len(samples))
	}
	seen := map[string]bool{}
	observed := make(map[string]string, len(promTargets))
	for _, sm := range samples {
		instance, job := sm.Metric["instance"], sm.Metric["job"]
		wantJob, ok := promTargets[instance]
		if !ok {
			t.Fatalf("抓取目标 %q 不在 configs/prometheus.yml 登记的 8 目标内", instance)
		}
		if job != wantJob {
			t.Fatalf("目标 %s job=%q, want %q", instance, job, wantJob)
		}
		if sm.Value != "1" {
			t.Fatalf("抓取目标 %s up=%q, want 1", instance, sm.Value)
		}
		seen[instance] = true
		observed[instance] = fmt.Sprintf("job=%s up=%s", job, sm.Value)
	}
	if len(seen) != len(promTargets) {
		t.Fatalf("8 目标未全部出现: %v", seen)
	}
	return observed
}

// promSeriesValue 读取单条指标序列的当前值（label 精确匹配；无序列返回 0——counter 可能尚未首次递增）。
// 仅用于指标比较（非金额，GC26 只约束金额）。
func promSeriesValue(ctx context.Context, kit *testkit.Kit, query string) (float64, error) {
	samples, err := kit.PromQuery(ctx, query)
	if err != nil {
		return 0, err
	}
	var sum float64
	for _, sm := range samples {
		var v float64
		if _, err := fmt.Sscanf(sm.Value, "%g", &v); err != nil {
			return 0, fmt.Errorf("指标值 %q 非数值: %w", sm.Value, err)
		}
		sum += v
	}
	return sum, nil
}

// httpCountQuery 构造 http_request_duration_seconds_count 的精确序列查询（Histogram 的 _count
// 序列，GC52；不把指标族名当计数序列）。instance 区分服务（每服务独立抓取目标）。
func httpCountQuery(instance, method, path, status string) string {
	return fmt.Sprintf(`http_request_duration_seconds_count{instance=%q,method=%q,path=%q,status=%q}`,
		instance, method, path, status)
}

// waitPromDelta 有界轮询至序列值 ≥ before+wantDelta（Prometheus scrape_interval=15s，
// 动作后的增量须等下一次抓取落盘；预算覆盖抓取间隔 + 余量）。返回收敛后的实际差值。
func (s *obSetup) waitPromDelta(t *testing.T, what, query string, before, wantDelta float64) float64 {
	t.Helper()
	var delta float64
	err := s.kit.Eventually(s.ctx, what, query, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		v, err := promSeriesValue(s.ctx, s.kit, query)
		if err != nil {
			return false, "", err
		}
		delta = v - before
		if delta >= wantDelta {
			return true, fmt.Sprintf("delta=%g", delta), nil
		}
		return false, fmt.Sprintf("delta=%g want>=%g", delta, wantDelta), nil
	})
	if err != nil {
		t.Fatalf("%s 指标增量未收敛: %v", what, err)
	}
	return delta
}

// publicObjectStatus 匿名 GET 公开桶对象（product-media/promotion-media 公开读，GC29）：
// 200=对象存在，404=已被 DeleteObject。URL 经 testkit 本地 RustFS 校验（localhost:9000）。
func publicObjectStatus(ctx context.Context, bucket, objectKey string) (int, error) {
	status, _, err := testkit.GetPresigned(ctx, "http://localhost:9000/"+bucket+"/"+objectKey)
	return status, err
}

// saveL18Retrieval 把一次真实的 L18 action 审计检索登记到状态证据（zz_l18 对账读取）。
// locator 是本轮定位键（trace_id / resource / user_id），value 只含公开字段，不含凭据。
func saveL18Retrieval(kit *testkit.Kit, service, action string, locator map[string]string, result string) error {
	return kit.SaveState(testkit.StateCurrent, "l18_retrieval", service+"/"+action, map[string]any{
		"service": service, "action": action, "locator": locator, "result": result, "fields_l17_ok": true,
	})
}

// waitAuditByTrace 按本轮 trace + service + action 有界等待审计命中，校验 L17 四字段后返回首条。
func (s *obSetup) waitAuditByTrace(t *testing.T, what, traceID, service, action string) map[string]any {
	t.Helper()
	docs, err := s.kit.WaitAuditLog(s.ctx, what, traceID, map[string]string{
		"trace_id": traceID, "service": service, "action": action,
	}, s.since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return docs[0]
}

// expectAuditField 断言审计文档某字段等于期望值（失败只报字段名与期望，不回显敏感值）。
func expectAuditField(t *testing.T, doc map[string]any, field, want string) {
	t.Helper()
	got, _ := doc[field].(string)
	if got != want {
		t.Fatalf("审计字段 %s 不符（want 长度 %d, got 长度 %d）", field, len(want), len(got))
	}
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// doJSON 发一个 JSON 请求（Content-Type 自动附加）。
func doJSON(ctx context.Context, a *testkit.Actor, method, path string, body []byte, businessID string) (*testkit.RawResponse, error) {
	return a.Do(ctx, testkit.RequestSpec{
		Method: method, Path: path, Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: businessID,
	})
}
