package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 长时运行能力（04 阶段 11 操作 2 / 总述 §4.2 ./longrun）：≥48h 的有界轮询监控（Eventually 非 sleep）、
// 按 RunID 断点续跑（证据与业务 ID 已落盘，中断后恢复监控不重造数）、「恰好一次」语义断言、
// 每轮 tick 观测记录持久化。独立启动保护：E2E_ALLOW_LONG_RUN=true、全部目标 loopback、明确
// RunID/证据目录、独占环境确认（E2E_ENV_EXCLUSIVE=true）、断点续跑状态可写。任一不满足即失败、不 Skip。
// 它不解锁 DB bootstrap、时间回拨或 disruptive 能力。跨天/准点 7 项场景的执行归 P1（覆盖台账 D.2）。
// 恢复清理的注册与核验随阶段 12 场景一并落地（阶段 11 审查裁定）。

// 每日任务的自然日时区复用 ratelimit.go 的 shanghai（Asia/Shanghai，U22/PR10/日配额口径）。

// CheckLongRunStartup 核验 longrun 独立启动保护（不满足返回错误，调用方 Fatal/退出，不 Skip）。
func CheckLongRunStartup(cfg *Config) error {
	if os.Getenv("E2E_ALLOW_LONG_RUN") != "true" {
		return fmt.Errorf("长时运行需要 E2E_ALLOW_LONG_RUN=true（独立开关，不 Skip）")
	}
	if os.Getenv("E2E_ENV_EXCLUSIVE") != "true" {
		return fmt.Errorf("长时运行须独占环境：须显式 E2E_ENV_EXCLUSIVE=true 确认（不跑其他套件/不重启无关服务/不 down -v，不 Skip）")
	}
	if cfg == nil {
		return fmt.Errorf("长时运行配置未初始化")
	}
	if err := validateLoopbackURL(cfg.BaseURL, "http", "https"); err != nil {
		return fmt.Errorf("长时运行目标须 loopback（E2E_BASE_URL）: %w", err)
	}
	if err := validateLoopbackURL(cfg.WSURL, "ws", "wss"); err != nil {
		return fmt.Errorf("长时运行目标须 loopback（E2E_WS_URL）: %w", err)
	}
	if cfg.RunID == "" || cfg.EvidenceDir == "" {
		return fmt.Errorf("长时运行须明确 RunID 与证据目录")
	}
	// 断点续跑状态可写：证据目录可创建且可写探针文件。
	if err := os.MkdirAll(cfg.EvidenceDir, 0o755); err != nil {
		return fmt.Errorf("长时运行证据目录不可创建: %w", err)
	}
	probe, err := os.CreateTemp(cfg.EvidenceDir, ".longrun-probe-*.tmp")
	if err != nil {
		return fmt.Errorf("长时运行断点状态目录不可写: %w", err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return nil
}

// TickObservation 是一轮监控 tick 的观测记录（持久化到断点状态）。Day 为上海自然日
//（留空按 At 推算；须为 2006-01-02），供「当日恰好一次」断言；Key 标识被监控的任务/触发；
// Snapshot 为该轮公开状态快照——落盘前经 GC46 脱敏（状态文件是证据，纪律 5），不得承载需逐字取回再用的敏感值。
type TickObservation struct {
	At       time.Time `json:"at"`
	Day      string    `json:"day"`
	Key      string    `json:"key"`
	Snapshot string    `json:"snapshot,omitempty"`
}

// LongRunState 是按 RunID 持久化的断点续跑状态：业务 ID 与 tick 观测落盘后，中断恢复不重造数。
// 全部字符串字段在进入状态时即经 GC46 脱敏（内存态与落盘一致，续跑读回的值与首跑同口径）。
type LongRunState struct {
	RunID       string            `json:"run_id"`
	Name        string            `json:"name"`
	Phase       string            `json:"phase,omitempty"`
	BusinessIDs []string          `json:"business_ids"`
	Ticks       []TickObservation `json:"ticks"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

const dayLayout = "2006-01-02"

// redacted 返回状态的 GC46 脱敏副本：业务 ID 按凭据形态/邮箱，Phase 与快照按 redactText（含内嵌 JSON 键级）。
// RunID/Name/Key 是调用方常量标签，不脱敏。时间统一 UTC。
func (s LongRunState) redacted() LongRunState {
	s.Phase = redactText(s.Phase)
	if s.BusinessIDs != nil {
		ids := make([]string, len(s.BusinessIDs))
		for i, id := range s.BusinessIDs {
			ids[i] = RedactString(id)
		}
		s.BusinessIDs = ids
	}
	ticks := make([]TickObservation, len(s.Ticks))
	for i, tk := range s.Ticks {
		tk.At = tk.At.UTC()
		tk.Snapshot = redactText(tk.Snapshot)
		ticks[i] = tk
	}
	s.Ticks = ticks
	s.UpdatedAt = s.UpdatedAt.UTC()
	return s
}

// LongRunMonitor 是单个长时监控任务的有界轮询 + 断点续跑句柄。
type LongRunMonitor struct {
	mu    sync.Mutex
	kit   *Kit
	name  string
	path  string
	state LongRunState
}

// NewLongRunMonitor 执行启动保护并加载/创建断点状态：同 RunID/同 name 的既有状态被恢复
// （业务 ID 与 tick 延续，不重造数）；状态属另一 RunID 时拒绝恢复。
func NewLongRunMonitor(kit *Kit, name string) (*LongRunMonitor, error) {
	if err := CheckLongRunStartup(kit.Cfg); err != nil {
		return nil, err
	}
	path := filepath.Join(kit.EvidenceDir, "longrun-"+sanitizeName(name)+".state.json")
	m := &LongRunMonitor{kit: kit, name: name, path: path}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &m.state); err != nil {
			return nil, fmt.Errorf("断点状态文件损坏: %w", err)
		}
		if m.state.RunID != kit.RunID {
			return nil, fmt.Errorf("断点状态属 RunID %s，与本轮 %s 不符，拒绝跨轮恢复", m.state.RunID, kit.RunID)
		}
		if m.state.Name != name {
			return nil, fmt.Errorf("断点状态属任务 %q，与本轮 %q 不符（sanitizeName 碰撞），拒绝恢复", m.state.Name, name)
		}
		// 读回的状态按同口径脱敏（旧版本或人工编辑过的文件也不让敏感值进入内存与后续落盘）。
		m.state = m.state.redacted()
	case os.IsNotExist(err):
		m.state = LongRunState{RunID: kit.RunID, Name: name}
	default:
		return nil, fmt.Errorf("读断点状态: %w", err)
	}
	if err := m.persist(); err != nil {
		return nil, err
	}
	return m, nil
}

// persist 原子写断点状态：序列化脱敏副本（进入状态时已脱敏，这里是兜底），临时文件 + rename。
func (m *LongRunMonitor) persist() error {
	m.state.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(m.state.redacted(), "", "  ")
	if err != nil {
		return fmt.Errorf("序列化断点状态: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(m.path), ".longrun-*.tmp")
	if err != nil {
		return fmt.Errorf("写断点状态: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写断点状态: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("写断点状态: %w", err)
	}
	return os.Rename(tmpName, m.path)
}

// RegisterBusinessIDs 登记本任务的业务 ID（脱敏后落盘，中断恢复不重造数）。空 ID 拒绝。
func (m *LongRunMonitor) RegisterBusinessIDs(ids ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			return fmt.Errorf("长时运行业务 ID 不得为空（任务 %q）", m.name)
		}
		clean = append(clean, RedactString(id))
	}
	m.state.BusinessIDs = append(m.state.BusinessIDs, clean...)
	return m.persist()
}

// SetPhase 记录断点阶段（供跨天专项恢复时定位）。空阶段拒绝。
func (m *LongRunMonitor) SetPhase(phase string) error {
	phase = strings.TrimSpace(phase)
	if phase == "" {
		return fmt.Errorf("长时运行阶段不得为空（任务 %q）", m.name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Phase = redactText(phase)
	return m.persist()
}

// RecordTick 持久化一轮 tick 观测：At 统一 UTC；Day 留空按上海日界推算，给定则须为 2006-01-02；
// Snapshot 脱敏后落盘；Key 不得为空。
func (m *LongRunMonitor) RecordTick(obs TickObservation) error {
	obs.Key = strings.TrimSpace(obs.Key)
	if obs.Key == "" {
		return fmt.Errorf("长时运行 tick 须指定 Key（任务 %q）", m.name)
	}
	if obs.At.IsZero() {
		obs.At = time.Now()
	}
	obs.At = obs.At.UTC()
	obs.Day = strings.TrimSpace(obs.Day)
	if obs.Day == "" {
		obs.Day = obs.At.In(shanghai).Format(dayLayout)
	} else if _, err := time.Parse(dayLayout, obs.Day); err != nil {
		return fmt.Errorf("长时运行 tick Day %q 须为 %s", obs.Day, dayLayout)
	}
	obs.Snapshot = redactText(obs.Snapshot)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Ticks = append(m.state.Ticks, obs)
	return m.persist()
}

// State 返回当前断点状态副本（已脱敏值）。
func (m *LongRunMonitor) State() LongRunState {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.state
	cp.BusinessIDs = append([]string(nil), m.state.BusinessIDs...)
	cp.Ticks = append([]TickObservation(nil), m.state.Ticks...)
	return cp
}

// Monitor 有界轮询监控（Eventually 非 sleep）：每轮 probe 调用落一条 tick 观测，预算到点退出。
// **非容错**：probe 返回 error 即整体中止（状态已落盘，可续跑）。跨 ≥48h 的监控里单次瞬态错误很常见，
// 需要续等的应用 MonitorTolerant，或在 probe 内自行吸收瞬态错误后返回 done=false。
// interval 决定 tick 粒度（长时运行宜取分钟级，避免 tick 文件无界膨胀）。tick 持久化失败即上抛中止
//（不得静默吞错，否则续跑/恰好一次会基于残缺数据）。
//
// Key 约定：每轮 poll 以 m.name 为 Key 落 tick（轮询观测）；「触发」观测须由场景经 RecordTick
// 用**与 name 不同的独立 Key**记录，AssertExactlyOnce/PerDay 按该触发 Key 计数——否则会把轮询次数误当触发次数。
func (m *LongRunMonitor) Monitor(ctx context.Context, budget, interval time.Duration, probe Probe) error {
	return m.monitor(ctx, budget, interval, nil, probe)
}

// MonitorTolerant 与 Monitor 相同，但 probe 返回被 tolerate 判定为「可重试的瞬态错误」时不中止，
// 按间隔继续轮询到预算用尽（口径同 EventuallyTolerant）。tolerate 为 nil 等价于 Monitor。
func (m *LongRunMonitor) MonitorTolerant(ctx context.Context, budget, interval time.Duration, tolerate func(error) bool, probe Probe) error {
	return m.monitor(ctx, budget, interval, tolerate, probe)
}

func (m *LongRunMonitor) monitor(ctx context.Context, budget, interval time.Duration, tolerate func(error) bool, probe Probe) error {
	if probe == nil {
		return fmt.Errorf("长时运行监控缺 probe（任务 %q）", m.name)
	}
	tick := func() (bool, string, error) {
		done, snap, err := probe()
		if recErr := m.RecordTick(TickObservation{At: time.Now().UTC(), Key: m.name, Snapshot: snap}); recErr != nil {
			return false, snap, fmt.Errorf("长时运行 tick 持久化失败（中止监控，防续跑/恰好一次基于残缺数据）: %w", recErr)
		}
		return done, snap, err
	}
	return EventuallyTolerant(ctx, budget, interval, tolerate, tick)
}

// CountByKey 统计某 key 的 tick 观测条数。
func CountByKey(ticks []TickObservation, key string) int {
	n := 0
	for _, t := range ticks {
		if t.Key == key {
			n++
		}
	}
	return n
}

// AssertExactlyOnce 断言某 key 恰好触发一次（0 次与 ≥2 次均失败，区别于「至少一次」）。
func AssertExactlyOnce(ticks []TickObservation, key string) error {
	if n := CountByKey(ticks, key); n != 1 {
		return fmt.Errorf("%s 触发次数 = %d, want 恰好 1（非至少一次）", key, n)
	}
	return nil
}

// AssertExactlyOncePerDay 断言某 key 在**监控窗口内的每一个自然日**恰好触发一次：expectedDays 须列出
// 窗口覆盖的全部上海日期（缺一天就检不出漏触发，故空列表直接拒绝）。窗口外的日期出现触发同样失败。
func AssertExactlyOncePerDay(ticks []TickObservation, key string, expectedDays []string) error {
	if len(expectedDays) == 0 {
		return fmt.Errorf("%s 当日恰好一次断言须给出监控窗口内的全部自然日（expectedDays），否则漏触发日检不出", key)
	}
	perDay := map[string]int{}
	for _, t := range ticks {
		if t.Key == key {
			perDay[t.Day]++
		}
	}
	want := map[string]bool{}
	for _, d := range expectedDays {
		if _, err := time.Parse(dayLayout, d); err != nil {
			return fmt.Errorf("expectedDays 含非法日期 %q（须 %s）", d, dayLayout)
		}
		want[d] = true
	}
	for day, n := range perDay {
		if !want[day] {
			return fmt.Errorf("%s 在窗口外日期 %s 有 %d 次触发观测", key, day, n)
		}
	}
	for _, d := range expectedDays {
		if n := perDay[d]; n != 1 {
			return fmt.Errorf("%s 在 %s 触发次数 = %d, want 当日恰好 1（0=漏触发；>1=重复）", key, d, n)
		}
	}
	return nil
}
