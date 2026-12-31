package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	sharedRLOnce sync.Once
	sharedRL     *RateLimiter
)

// sharedRateLimiterFor 每进程一个两层限速器：所有 HTTP（含 fixture 准备）统一经过（纪律 2）。
// 全局 rps 取配置 E2E_RATE_LIMIT_RPS（默认 8，< IP 桶 10），burst 与账号桶沿用默认常量。
func sharedRateLimiterFor(cfg *Config) *RateLimiter {
	sharedRLOnce.Do(func() {
		sharedRL = NewRateLimiter(float64(cfg.RateLimitRPS), defaultAccountRPS, defaultGlobalBurst, defaultAccountBurst)
	})
	return sharedRL
}

// sharedHeader 每进程采集一次被测构建事实（commit / 工作区状态 / 8 业务镜像 ID / 契约生成物 hash）；
// 各测试复用同一采集结果，仅覆盖 RunID 与测试名（纪律 9）。
var sharedHeader = sync.OnceValues(func() (*EvidenceHeader, error) {
	root, err := findRepoRoot()
	if err != nil {
		return nil, err
	}
	return CollectEvidenceHeader("", "", root)
})

// budgetStatePath 预算状态文件：相对仓库根解析、不落 e2e/，跨 RunID 跨轮累计（纪律 2 / 总述 §5.4）。
func budgetStatePath(repoRoot string) string {
	return filepath.Join(repoRoot, "tmp", "e2e", "budget.json")
}

// Kit 是单个测试的命名空间与底座句柄（总述 §5.3 / 阶段 1 步骤 3）。
type Kit struct {
	T           *testing.T
	Cfg         *Config
	RunID       string
	TestName    string
	Namespace   string // runID/testName，唯一命名空间
	EvidenceDir string
	HTTP        *Client
	Budget      *Budget         // 负向登录 IP 预算与邮箱/账号闸门（纪律 2）
	Header      *EvidenceHeader // 本轮证据头部（纪律 9）

	evidence  *EvidenceWriter // 每请求脱敏记录 <测试名>.requests.jsonl
	state     *EvidenceWriter // 失败现场公开状态 <测试名>.state.jsonl
	baselines []baselineEntry // 轮首只读基线快照（失败时取当前值对比）

	// roundAdmins 是本测试创建的 admin / senior_admin 员工（#31 等按「全部 active admin/SA」
	// 扇出的通知收件人）；用例结束统一置 disabled，避免跨轮累积把扇出量推到等待预算之外
	// （纪律 3：不删数据，只经真实外部入口置状态）。bootstrapSA 是轮末执行该清理的入口身份。
	roundAdmins       []string
	roundEnglishSales []string
	// roundSales / roundSuppliers 是本测试创建的全部销售与供应商（供应商含待审）。在岗销售占语言位
	// （阶段 7 N2/N3），在岗供应商是寻源邀约（#8 / #25）按名录全集扇出的收件人（阶段 9 NOTE-1..9）：
	// 跨轮累积会推高投递与审计量，用例结束统一置 disabled（纪律 3：只置状态不删数据）。
	roundSales     []string
	roundSuppliers []string
	bootstrapSA    *Actor
}

// RegisterRoundAdmin 登记本测试创建的管理/高级管理员工（CreateEmployee 内部调用）。
func (k *Kit) RegisterRoundAdmin(userID string) {
	if k == nil || userID == "" {
		return
	}
	k.roundAdmins = append(k.roundAdmins, userID)
}

// RegisterRoundEnglishSales 登记本轮 language=en 的销售，轮末禁用以免客户 D 的英语回退绑定误中历史身份。
func (k *Kit) RegisterRoundEnglishSales(userID string) {
	if k == nil || userID == "" {
		return
	}
	k.roundEnglishSales = append(k.roundEnglishSales, userID)
}

// RegisterRoundSales 登记本测试创建的销售员工（CreateEmployee 内部调用；英语销售同时登记于
// roundEnglishSales，轮末由 disableRoundEnglishSales 处理，disableRoundSalesAndSuppliers 不重复请求）。
func (k *Kit) RegisterRoundSales(userID string) {
	if k == nil || userID == "" {
		return
	}
	k.roundSales = append(k.roundSales, userID)
}

// RegisterRoundSupplier 登记本测试创建的供应商，含待审（SetupSupplier / RegisterPendingSupplier 内部调用）。
// 测试可能经任意 admin 入口自行 approve，故在注册时登记而非审核后，轮末统一收尾。
func (k *Kit) RegisterRoundSupplier(userID string) {
	if k == nil || userID == "" {
		return
	}
	k.roundSuppliers = append(k.roundSuppliers, userID)
}

func (k *Kit) disableRoundEnglishSales() {
	if len(k.roundEnglishSales) == 0 {
		return
	}
	ctx := context.Background()
	body, _ := json.Marshal(map[string]string{"status": "disabled"})
	disabled := 0
	for _, id := range k.roundEnglishSales {
		resp, err := k.bootstrapSA.Do(ctx, RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + id + "/status",
			Body: body, Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id,
		})
		switch {
		case err != nil:
			k.T.Logf("轮末禁用本轮英语销售 %s 失败（请求错误）：%v", id, err)
		case resp.Status != http.StatusOK:
			k.T.Logf("轮末禁用本轮英语销售 %s 未成功：status=%d", id, resp.Status)
		default:
			disabled++
		}
	}
	k.T.Logf("轮末禁用本轮英语销售 %d/%d（避免客户 D 的英语回退绑定误中历史身份）", disabled, len(k.roundEnglishSales))
}

// disableRoundAdmins 把本测试创建的 admin/SA 员工经 `POST /admin/employees/{id}/status` 置 disabled
// （U18，SA 专属；覆盖语义，同值重复提交 200）。失败只记日志不判失败：清理失败不得把已通过的用例
// 判红（纪律 7），残留会在日志里可见并继续累积。
func (k *Kit) disableRoundAdmins() {
	if k == nil || k.bootstrapSA == nil {
		return
	}
	k.disableRoundEnglishSales()
	if len(k.roundAdmins) == 0 {
		return
	}
	ctx := context.Background()
	body, _ := json.Marshal(map[string]string{"status": "disabled"})
	disabled := 0
	for _, id := range k.roundAdmins {
		resp, err := k.bootstrapSA.Do(ctx, RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + id + "/status",
			Body: body, Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id,
		})
		switch {
		case err != nil:
			k.T.Logf("轮末禁用本轮 admin/SA %s 失败（请求错误）：%v", id, err)
		case resp.Status != http.StatusOK:
			k.T.Logf("轮末禁用本轮 admin/SA %s 未成功：status=%d", id, resp.Status)
		default:
			disabled++
		}
	}
	k.T.Logf("轮末禁用本轮 admin/SA 员工 %d/%d（避免 #31 等按角色扇出的收件人跨轮累积）", disabled, len(k.roundAdmins))
}

// disableRoundSalesAndSuppliers 把本测试创建的销售（`POST /admin/employees/{id}/status`，200）与供应商
// （`POST /admin/suppliers/{id}/status`，204）置 disabled，均为覆盖语义的真实外部入口。供应商端点作用域仅
// active ↔ disabled（U19）：仍待审的供应商 409，按跳过计——待审不进寻源名录、不参与扇出，走审核端点。
// 与 disableRoundAdmins 同口径：失败只记日志不判失败（纪律 7），残留会在日志里可见并继续累积。
func (k *Kit) disableRoundSalesAndSuppliers() {
	if k == nil || k.bootstrapSA == nil {
		return
	}
	english := make(map[string]struct{}, len(k.roundEnglishSales))
	for _, id := range k.roundEnglishSales {
		english[id] = struct{}{}
	}
	sales := make([]string, 0, len(k.roundSales))
	for _, id := range k.roundSales {
		if _, dup := english[id]; !dup {
			sales = append(sales, id)
		}
	}
	if len(sales) == 0 && len(k.roundSuppliers) == 0 {
		return
	}
	ctx := context.Background()
	body, _ := json.Marshal(map[string]string{"status": "disabled"})
	disabled, pending, total := 0, 0, 0
	disable := func(path, id string) {
		total++
		resp, err := k.bootstrapSA.Do(ctx, RequestSpec{
			Method: http.MethodPost, Path: path + id + "/status",
			Body: body, Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id,
		})
		switch {
		case err != nil:
			k.T.Logf("轮末禁用本轮销售/供应商 %s 失败（请求错误）：%v", id, err)
		case resp.Status == http.StatusOK || resp.Status == http.StatusNoContent:
			disabled++
		case resp.Status == http.StatusConflict && strings.HasSuffix(path, "/suppliers/"):
			pending++
		default:
			k.T.Logf("轮末禁用本轮销售/供应商 %s 未成功：status=%d", id, resp.Status)
		}
	}
	for _, id := range sales {
		disable("/api/v1/admin/employees/", id)
	}
	for _, id := range k.roundSuppliers {
		disable("/api/v1/admin/suppliers/", id)
	}
	k.T.Logf("轮末禁用本轮销售/供应商 %d/%d（跳过仍待审供应商 %d；避免占语言位与推高寻源邀约扇出）", disabled, total, pending)
}

// ProbeClient 建一个指向给定 base URL 的只读探针客户端（阶段 6 第 7 条：ES/Prometheus/Jaeger
// 连通性），与本测试共用同一脱敏证据写入器，故探针请求同样留痕。不经 gateway，故不挂 gateway
// 桶的两层限速器——正因如此它不得指向 gateway：base URL 在此重新做启动保护校验（http/https +
// loopback、拒 query/userinfo，总述 §5.4），且与本机 gateway 端口相同即拒绝、缺配置亦拒绝（fail-closed），
// 使本入口既不是绕过 Config.Load loopback 限制的旁路，也不是绕过两层限速的旁路（纪律 2：故意击穿
// 桶只走 RequestSpec.BypassRateLimit 的用例名登记）。
func (k *Kit) ProbeClient(baseURL string) (*Client, error) {
	probePort, err := loopbackPortOf(baseURL)
	if err != nil {
		return nil, fmt.Errorf("探针 base URL: %w", err)
	}
	if k.Cfg == nil {
		return nil, fmt.Errorf("探针 base URL: 配置未初始化（kit.Cfg 为空），无从确认探针不指向 gateway")
	}
	gatewayPort, err := loopbackPortOf(k.Cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("探针 base URL: gateway base URL 不可用（%w），无从确认探针不指向 gateway", err)
	}
	if probePort == gatewayPort {
		return nil, fmt.Errorf("探针 base URL 与 gateway 同为本机 %s 端口：探针 client 不挂两层限速器，经 gateway 的请求须走 kit.HTTP", probePort)
	}
	c, err := NewClient(baseURL, k.evidence)
	if err != nil {
		return nil, err
	}
	c.testName = k.TestName
	return c, nil
}

// LastRequestTrace 返回本测试最近一条已落盘请求注入的 trace ID（供 helper 内部发出的请求
// 在调用方按 trace 精确检索审计，如 UploadMediaOK 的回流请求）。尚无请求时 ok=false。
func (k *Kit) LastRequestTrace() (string, bool) {
	r, ok := k.evidence.LastRequest()
	if !ok || r.TraceID == "" {
		return "", false
	}
	return r.TraceID, true
}

// RequestsEvidencePath 返回本测试请求证据文件路径（<测试名>.requests.jsonl）。
// 供 Jaeger 覆盖用例从已记录的请求 trace_id 并集检索链路 span。
func (k *Kit) RequestsEvidencePath() string { return k.evidence.Path() }

// New 加载配置（失败即 Fatal，不 Skip）、生成唯一命名空间、采集并写证据头部、加载预算状态、
// 建证据写入器与 HTTP 客户端，并注册 t.Cleanup 关闭证据文件。
func New(t *testing.T) *Kit {
	t.Helper()
	cfg, err := Load()
	if err != nil {
		t.Fatalf("E2E 配置加载失败（检查 E2E_ 环境变量与全栈准备链）: %v", err)
	}

	// 证据头部绑定被测构建（纪律 9）：取不到镜像 ID 或契约生成物即证据不完整，
	// 直接 Fatal——不得以不完整证据继续跑出 PASS。
	base, err := sharedHeader()
	if err != nil {
		t.Fatalf("采集证据头部失败（须全栈运行且 make proto/make swag 生成物在；证据不完整不得继续）: %v", err)
	}
	hdr := *base
	hdr.RunID = cfg.RunID
	hdr.TestName = t.Name()
	if err := WriteHeader(cfg.EvidenceDir, &hdr); err != nil {
		t.Fatalf("写证据头部失败: %v", err)
	}

	ev, err := NewEvidenceWriter(cfg.EvidenceDir, t.Name())
	if err != nil {
		t.Fatalf("创建证据写入器失败: %v", err)
	}
	state, err := NewStateWriter(cfg.EvidenceDir, t.Name())
	if err != nil {
		_ = ev.Close()
		t.Fatalf("创建状态证据写入器失败: %v", err)
	}
	client, err := NewClient(cfg.BaseURL, ev)
	if err != nil {
		_ = ev.Close()
		_ = state.Close()
		t.Fatalf("创建 HTTP 客户端失败: %v", err)
	}
	client.testName = t.Name()
	client.WithRateLimiter(sharedRateLimiterFor(cfg), "anonymous")

	budget, err := NewBudget(budgetStatePath(cfg.RepoRoot), time.Now, cfg.NegativeLoginBudget)
	if err != nil {
		_ = ev.Close()
		_ = state.Close()
		t.Fatalf("加载预算状态失败: %v", err)
	}
	budget.testName = t.Name()
	if err := budget.CheckIPNotLocked(); err != nil {
		_ = ev.Close()
		_ = state.Close()
		t.Fatalf("E2E 启动保护: %v", err)
	}
	t.Logf("预算余量：负向登录 IP %d/%d（滚动 1h 窗口，跨轮累计）",
		budget.RemainingNegativeLogin(), cfg.NegativeLoginBudget)

	kit := &Kit{
		T:           t,
		Cfg:         cfg,
		RunID:       cfg.RunID,
		TestName:    t.Name(),
		Namespace:   cfg.RunID + "/" + t.Name(),
		EvidenceDir: cfg.EvidenceDir,
		HTTP:        client,
		Budget:      budget,
		Header:      &hdr,
		evidence:    ev,
		state:       state,
	}
	// 非预期 429 计数=0（阶段 3 判据 / 总述 §7）：每用例收尾统一断言，覆盖本用例经该 Client 发出的
	// 全部请求——只由个别用例读计数会漏掉其余请求。预期 429（声明成立的击穿桶用例）与
	// WaitBucketRecovery 探针不计入。
	t.Cleanup(func() {
		if n := kit.HTTP.Unexpected429Count(); n != 0 {
			t.Errorf("非预期 429 计数 = %d, want 0（限流契约与伪造 XFF 的预期 429 须经 RateLimitBypassCase 声明）", n)
		}
	})
	t.Cleanup(func() {
		_ = ev.Close()
		_ = state.Close()
	})
	// 后注册的 Cleanup 先执行：失败现场（基线 vs 当前值）写完再关证据文件。
	t.Cleanup(kit.dumpBaselinesOnFailure)
	// 轮末把本测试创建的 admin/SA 与英语销售置 disabled（登记在证据写入器关闭之前 → LIFO 先执行）。
	t.Cleanup(kit.disableRoundAdmins)
	// 同口径收尾本轮销售与供应商（后注册先执行；与上一条互不依赖，均经 bootstrapSA 发出）。
	t.Cleanup(kit.disableRoundSalesAndSuppliers)
	return kit
}
