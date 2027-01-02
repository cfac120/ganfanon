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

// newLongRunKit 构造满足 longrun 启动保护的最小 Kit（loopback 配置 + 临时证据目录 + 开关）。
func newLongRunKit(t *testing.T) *Kit {
	t.Helper()
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_LONG_RUN", "true")
	t.Setenv("E2E_ENV_EXCLUSIVE", "true")
	dir := t.TempDir()
	cfg := &Config{
		BaseURL:     "http://127.0.0.1:8080",
		WSURL:       "ws://127.0.0.1:8089/ws/chat",
		RunID:       "lrun",
		EvidenceDir: dir,
	}
	return &Kit{RunID: "lrun", TestName: "longrun", EvidenceDir: dir, Cfg: cfg}
}

func TestCheckLongRunStartup_RequiresSwitch(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ENV_EXCLUSIVE", "true")
	cfg := &Config{BaseURL: "http://127.0.0.1:8080", WSURL: "ws://127.0.0.1:8089/ws/chat", RunID: "r", EvidenceDir: t.TempDir()}
	if err := CheckLongRunStartup(cfg); err == nil {
		t.Fatal("E2E_ALLOW_LONG_RUN 关闭应拒绝启动")
	}
}

func TestCheckLongRunStartup_RequiresExclusive(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_LONG_RUN", "true")
	cfg := &Config{BaseURL: "http://127.0.0.1:8080", WSURL: "ws://127.0.0.1:8089/ws/chat", RunID: "r", EvidenceDir: t.TempDir()}
	if err := CheckLongRunStartup(cfg); err == nil {
		t.Fatal("未确认独占环境应拒绝启动")
	}
}

func TestCheckLongRunStartup_RejectsNonLoopback(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_LONG_RUN", "true")
	t.Setenv("E2E_ENV_EXCLUSIVE", "true")
	cfg := &Config{BaseURL: "http://10.0.0.9:8080", WSURL: "ws://127.0.0.1:8089/ws/chat", RunID: "r", EvidenceDir: t.TempDir()}
	if err := CheckLongRunStartup(cfg); err == nil {
		t.Fatal("非 loopback 目标应拒绝启动")
	}
}

func TestCheckLongRunStartup_OK(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_LONG_RUN", "true")
	t.Setenv("E2E_ENV_EXCLUSIVE", "true")
	cfg := &Config{BaseURL: "http://127.0.0.1:8080", WSURL: "ws://127.0.0.1:8089/ws/chat", RunID: "r", EvidenceDir: t.TempDir()}
	if err := CheckLongRunStartup(cfg); err != nil {
		t.Fatalf("满足全部保护应通过: %v", err)
	}
}

// TestLongRunMonitor_ResumeByRunID 中断后按 RunID 恢复：业务 ID 与 tick 已落盘，重建 monitor
// 不重造数、续跑监控（状态延续）。
func TestLongRunMonitor_ResumeByRunID(t *testing.T) {
	kit := newLongRunKit(t)
	m1, err := NewLongRunMonitor(kit, "pr10")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	if err := m1.RegisterBusinessIDs("coupon-1", "coupon-2"); err != nil {
		t.Fatalf("登记业务 ID: %v", err)
	}
	if err := m1.RecordTick(TickObservation{At: time.Now().UTC(), Day: "2027-01-01", Key: "pr10", Snapshot: "triggered"}); err != nil {
		t.Fatalf("记录 tick: %v", err)
	}
	// 模拟中断后重建（同 RunID/同 name）。
	m2, err := NewLongRunMonitor(kit, "pr10")
	if err != nil {
		t.Fatalf("恢复 monitor: %v", err)
	}
	st := m2.State()
	if st.RunID != "lrun" || len(st.BusinessIDs) != 2 || st.BusinessIDs[0] != "coupon-1" {
		t.Fatalf("恢复后业务 ID 应延续: %+v", st)
	}
	if len(st.Ticks) != 1 || st.Ticks[0].Snapshot != "triggered" {
		t.Fatalf("恢复后 tick 应延续: %+v", st.Ticks)
	}
}

// TestLongRunMonitor_ResumeRejectsDifferentRunID 断点状态属另一 RunID 时拒绝恢复（不混轮）。
func TestLongRunMonitor_ResumeRejectsDifferentRunID(t *testing.T) {
	kit := newLongRunKit(t)
	m1, err := NewLongRunMonitor(kit, "pr10")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	if err := m1.RegisterBusinessIDs("coupon-1"); err != nil {
		t.Fatalf("登记: %v", err)
	}
	kit2 := newLongRunKit(t)
	kit2.RunID = "other"
	kit2.Cfg.RunID = "other"
	// 指向同一证据目录以读到上一 RunID 的状态文件。
	kit2.EvidenceDir = kit.EvidenceDir
	if _, err := NewLongRunMonitor(kit2, "pr10"); err == nil {
		t.Fatal("不同 RunID 的断点状态应拒绝恢复")
	}
}

// TestLongRunMonitor_RecordTickPersists 每轮 tick 观测落盘（读回文件核验）。
func TestLongRunMonitor_RecordTickPersists(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "u22")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	if err := m.RecordTick(TickObservation{At: time.Now().UTC(), Day: "2027-01-01", Key: "u22", Snapshot: "snap-1"}); err != nil {
		t.Fatalf("记录 tick: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(kit.EvidenceDir, "longrun-u22.state.json"))
	if err != nil {
		t.Fatalf("读断点状态文件: %v", err)
	}
	var st LongRunState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("状态文件非 JSON: %v", err)
	}
	if len(st.Ticks) != 1 || st.Ticks[0].Snapshot != "snap-1" {
		t.Fatalf("tick 未持久化: %+v", st.Ticks)
	}
}

// TestLongRunMonitor_BoundedPolling 有界轮询（非一次性 sleep）：probe 多次调用后收敛，
// 每轮 tick 落盘；预算内返回 nil。
func TestLongRunMonitor_BoundedPolling(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "poll")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	calls := 0
	probe := func() (bool, string, error) {
		calls++
		if calls >= 3 {
			return true, "done", nil
		}
		return false, "pending", nil
	}
	if err := m.Monitor(context.Background(), 2*time.Second, 10*time.Millisecond, probe); err != nil {
		t.Fatalf("有界轮询应收敛: %v", err)
	}
	if calls < 3 {
		t.Fatalf("应为多次轮询而非一次性 sleep: calls=%d", calls)
	}
	if len(m.State().Ticks) < 3 {
		t.Fatalf("每轮 tick 应落盘: ticks=%d", len(m.State().Ticks))
	}
}

// TestLongRunMonitor_BoundedPollingTimeout probe 永不收敛时在预算到点退出（有界，非无限等待）。
func TestLongRunMonitor_BoundedPollingTimeout(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "poll")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	start := time.Now()
	probe := func() (bool, string, error) { return false, "pending", nil }
	err = m.Monitor(context.Background(), 120*time.Millisecond, 20*time.Millisecond, probe)
	if err == nil {
		t.Fatal("永不收敛应超时退出")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("应在预算附近退出而非无限等待: %v", elapsed)
	}
}

// TestLongRunMonitor_PersistFailureAborts tick 持久化失败时 Monitor 须上抛中止（不得静默吞错，
// 否则 ≥48h 运行磁盘满后续 tick 全丢、续跑/恰好一次基于残缺数据）。
func TestLongRunMonitor_PersistFailureAborts(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "persist")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	if err := os.RemoveAll(kit.EvidenceDir); err != nil {
		t.Fatalf("破坏证据目录: %v", err)
	}
	probe := func() (bool, string, error) { return true, "done", nil }
	if err := m.Monitor(context.Background(), time.Second, 10*time.Millisecond, probe); err == nil {
		t.Fatal("tick 持久化失败应中止监控并上抛，不得静默吞错")
	}
}

// TestLongRunMonitor_ResumeRejectsNameCollision sanitizeName 碰撞（"pr10/a" 与 "pr10 a" 同路径）
// 但 name 不同时拒绝恢复，防一任务静默续跑另一任务的业务 ID/tick。
func TestLongRunMonitor_ResumeRejectsNameCollision(t *testing.T) {
	kit := newLongRunKit(t)
	m1, err := NewLongRunMonitor(kit, "pr10/a")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	if err := m1.RegisterBusinessIDs("c1"); err != nil {
		t.Fatalf("登记: %v", err)
	}
	if _, err := NewLongRunMonitor(kit, "pr10 a"); err == nil {
		t.Fatal("sanitize 同名但 name 不同的断点状态应拒绝恢复")
	}
}

// TestAssertExactlyOnce 恰好一次：0 次与 ≥2 次均拒绝（区别于「至少一次」）。
func TestAssertExactlyOnce(t *testing.T) {
	mk := func(n int) []TickObservation {
		var out []TickObservation
		for range n {
			out = append(out, TickObservation{Key: "pr10", Day: "2027-01-01"})
		}
		return out
	}
	if err := AssertExactlyOnce(mk(1), "pr10"); err != nil {
		t.Errorf("恰 1 次应通过: %v", err)
	}
	if err := AssertExactlyOnce(mk(0), "pr10"); err == nil {
		t.Error("0 次应拒绝（非至少一次）")
	}
	if err := AssertExactlyOnce(mk(2), "pr10"); err == nil {
		t.Error("2 次应拒绝（恰好一次而非至少一次）")
	}
}

// TestAssertExactlyOncePerDay 窗口内每个自然日恰好一次：每日各 1 次通过；某日 2 次拒绝；
// 窗口内某日 0 次（漏触发）拒绝；窗口外日期出现拒绝；不给 expectedDays 拒绝（否则漏触发检不出）。
func TestAssertExactlyOncePerDay(t *testing.T) {
	ok := []TickObservation{
		{Key: "u22", Day: "2027-01-01"},
		{Key: "u22", Day: "2027-01-02"},
		// 轮询观测用别的 key，不计入触发。
		{Key: "poll", Day: "2027-01-01"},
	}
	days := []string{"2027-01-01", "2027-01-02"}
	if err := AssertExactlyOncePerDay(ok, "u22", days); err != nil {
		t.Errorf("每日各 1 次应通过: %v", err)
	}
	bad := []struct {
		name  string
		ticks []TickObservation
		days  []string
	}{
		{"same_day_twice", []TickObservation{{Key: "u22", Day: "2027-01-01"}, {Key: "u22", Day: "2027-01-01"}}, days},
		{"missing_day", []TickObservation{{Key: "u22", Day: "2027-01-01"}}, days},
		{"outside_window", []TickObservation{{Key: "u22", Day: "2027-01-01"}, {Key: "u22", Day: "2027-01-02"}, {Key: "u22", Day: "2027-01-03"}}, days},
		{"no_ticks", nil, days},
		{"no_expected_days", ok, nil},
		{"bad_day_format", ok, []string{"2027-01-01", "20270102"}},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			if err := AssertExactlyOncePerDay(tt.ticks, "u22", tt.days); err == nil {
				t.Fatal("应拒绝")
			}
		})
	}
}

// TestLongRunMonitor_StateRedactedOnDisk 断点状态文件是证据：业务 ID、阶段与快照在进入状态时即经 GC46
// 脱敏，文件与 State() 都不得残留 canary（纪律 5；不得绕过 EvidenceWriter 的脱敏口径直接落盘）。
func TestLongRunMonitor_StateRedactedOnDisk(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "u22")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	const (
		token = "CANARY-ACCESS-TOKEN-0123456789"
		mail  = "canary@e2e.invalid"
	)
	if err := m.RegisterBusinessIDs("coupon-1", mail); err != nil {
		t.Fatalf("登记业务 ID: %v", err)
	}
	if err := m.SetPhase("day1 armed token=" + token); err != nil {
		t.Fatalf("设阶段: %v", err)
	}
	snap := `{"access_token":"` + token + `","email":"` + mail + `","status":"triggered"}`
	if err := m.RecordTick(TickObservation{At: time.Now().UTC(), Key: "u22", Snapshot: snap}); err != nil {
		t.Fatalf("记录 tick: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(kit.EvidenceDir, "longrun-u22.state.json"))
	if err != nil {
		t.Fatalf("读断点状态文件: %v", err)
	}
	for _, canary := range []string{token, mail} {
		if ContainsCanary(data, canary) {
			t.Errorf("断点状态文件泄露 canary %q", canary)
		}
	}
	st := m.State()
	if len(st.Ticks) != 1 || ContainsCanary([]byte(st.Ticks[0].Snapshot), token) || !strings.Contains(st.Ticks[0].Snapshot, "triggered") {
		t.Errorf("State() 快照应脱敏但保留非敏感内容: %+v", st.Ticks)
	}
	if ContainsCanary([]byte(strings.Join(st.BusinessIDs, "\n")), mail) || st.BusinessIDs[0] != "coupon-1" {
		t.Errorf("State() 业务 ID 应脱敏且非敏感 ID 原样: %v", st.BusinessIDs)
	}
	if ContainsCanary([]byte(st.Phase), token) {
		t.Errorf("State() 阶段应脱敏: %q", st.Phase)
	}
	// 续跑读回同口径：重建 monitor 不把 canary 带回内存或再写回文件。
	m2, err := NewLongRunMonitor(kit, "u22")
	if err != nil {
		t.Fatalf("恢复 monitor: %v", err)
	}
	if ContainsCanary([]byte(m2.State().Ticks[0].Snapshot), token) {
		t.Errorf("续跑读回的快照应已脱敏: %+v", m2.State().Ticks)
	}
}

// TestLongRunMonitor_RecordTickNormalizesTime Day 留空按上海日界推算、At 统一 UTC；非法 Day 与空 Key 拒绝。
func TestLongRunMonitor_RecordTickNormalizesTime(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "pr10")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	// 2027-01-01 17:00Z = 上海 2027-01-02 01:00。
	at := time.Date(2027, 1, 1, 17, 0, 0, 0, time.FixedZone("X", 3600))
	if err := m.RecordTick(TickObservation{At: at, Key: "pr10"}); err != nil {
		t.Fatalf("记录 tick: %v", err)
	}
	tk := m.State().Ticks[0]
	if tk.Day != "2027-01-02" {
		t.Errorf("Day 应按上海日界推算: %q", tk.Day)
	}
	if tk.At != at.UTC() {
		t.Errorf("At 应统一 UTC: %v", tk.At)
	}
	if err := m.RecordTick(TickObservation{At: at, Key: "pr10", Day: "20270102"}); err == nil {
		t.Error("非法 Day 应拒绝")
	}
	if err := m.RecordTick(TickObservation{At: at, Key: "  "}); err == nil {
		t.Error("空 Key 应拒绝")
	}
	if err := m.RegisterBusinessIDs("ok-1", " "); err == nil {
		t.Error("空业务 ID 应拒绝")
	}
}

// TestLongRunMonitor_Tolerant 瞬态容错：probe 前两次返回可容忍错误、第三次收敛——MonitorTolerant 继续
// 轮询到收敛且每轮都落 tick；非容错的 Monitor 遇同一错误即中止。
func TestLongRunMonitor_Tolerant(t *testing.T) {
	kit := newLongRunKit(t)
	m, err := NewLongRunMonitor(kit, "poll")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	transient := errors.New("transient 502")
	calls := 0
	probe := func() (bool, string, error) {
		calls++
		if calls < 3 {
			return false, "blip", transient
		}
		return true, "done", nil
	}
	tolerate := func(err error) bool { return errors.Is(err, transient) }
	if err := m.MonitorTolerant(context.Background(), 2*time.Second, 10*time.Millisecond, tolerate, probe); err != nil {
		t.Fatalf("可容忍的瞬态错误不应中止监控: %v", err)
	}
	if calls != 3 || len(m.State().Ticks) != 3 {
		t.Fatalf("应轮询 3 次并每轮落 tick: calls=%d ticks=%d", calls, len(m.State().Ticks))
	}

	kit2 := newLongRunKit(t)
	m2, err := NewLongRunMonitor(kit2, "poll")
	if err != nil {
		t.Fatalf("创建 monitor: %v", err)
	}
	calls = 0
	if err := m2.Monitor(context.Background(), 2*time.Second, 10*time.Millisecond, probe); err == nil {
		t.Fatal("非容错 Monitor 遇 probe 错误应中止")
	}
	// 不可容忍的错误在容错版同样立即上抛。
	calls = 0
	if err := m.MonitorTolerant(context.Background(), 2*time.Second, 10*time.Millisecond, func(error) bool { return false }, probe); err == nil {
		t.Fatal("不可容忍的错误应立即上抛")
	}
}
