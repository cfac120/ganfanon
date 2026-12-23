package testkit

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// 状态证据种类（阶段 4.3 失败现场：相关公开状态最后轮询 / 只读基线快照与当前值对比）。
const (
	StateBaseline = "baseline"  // 动作前（轮首）的只读基线快照
	StateCurrent  = "current"   // 用例失败时重新读取的当前值，与同名 baseline 对比
	StateLastPoll = "last_poll" // 异步等待失败时的最后一次轮询快照
)

// baselineEntry 是一项已登记的基线快照：名称 + 失败时重新取当前值的只读 getter。
type baselineEntry struct {
	name       string
	businessID string
	current    func() (any, error)
}

// SaveState 把一条公开状态写入状态证据（<测试名>.state.jsonl），落盘前经 GC46 脱敏。
// 只记公开状态与业务 ID；不记请求头、完整 .env、Helm values、邮件全文或 DB dump。
func (k *Kit) SaveState(kind, name, businessID string, value any) error {
	if k.state == nil {
		return fmt.Errorf("状态证据写入器未初始化")
	}
	return k.state.Append(StateEvidence{
		Kind: kind, Name: name, BusinessID: businessID,
		At: time.Now().UTC(), Value: value,
	})
}

// RecordBaseline 记录轮首只读基线快照（纪律 3：每轮启动记只读基线快照），并登记 current：
// 本用例失败时由 t.Cleanup 重新读取当前值并写入证据，形成「基线 vs 当前」对比。
// current 只能经只读通道取数（公开状态、列表、详情、只读观察账号），不得用来造数或推进状态；
// 取数范围须按本轮业务 ID 过滤，不做全局计数（纪律 3）。
func (k *Kit) RecordBaseline(name, businessID string, current func() (any, error)) error {
	k.T.Helper()
	if current == nil {
		return fmt.Errorf("基线快照 %q 缺只读 getter", name)
	}
	v, err := current()
	if err != nil {
		return fmt.Errorf("记录基线快照 %q: %w", name, err)
	}
	k.baselines = append(k.baselines, baselineEntry{name: name, businessID: businessID, current: current})
	return k.SaveState(StateBaseline, name, businessID, v)
}

// dumpBaselinesOnFailure 用例失败时把各基线对应的当前值写入证据。注册为 t.Cleanup，
// 且须晚于证据文件关闭的 Cleanup 注册——Cleanup 后注册先执行，写完再关文件。
func (k *Kit) dumpBaselinesOnFailure() {
	if !k.T.Failed() {
		return
	}
	if err := k.dumpBaselines(); err != nil {
		k.T.Errorf("写 baseline/current 失败现场: %v", err)
	}
}

func (k *Kit) dumpBaselines() error {
	var errs []error
	for _, e := range k.baselines {
		rec := StateEvidence{Kind: StateCurrent, Name: e.name, BusinessID: e.businessID, At: time.Now().UTC()}
		v, err := e.current()
		if err != nil {
			rec.Error = err.Error()
		}
		rec.Value = v
		if err := k.state.Append(rec); err != nil {
			errs = append(errs, fmt.Errorf("状态 %q: %w", e.name, err))
		}
	}
	return errors.Join(errs...)
}

// Eventually 在 kit 上做有界异步等待：失败时把最后快照（响应 / 业务 ID / trace ID）与错误
// 以 last_poll 写入状态证据后再返回——失败现场自带最后轮询结果与最后一次请求的 trace ID，不靠人事后复述。
// what 说明在等什么（如「订单 ORD-1 状态→CONFIRMED」），businessID 是本轮业务 ID（空串仅限确无业务 ID 的等待）。
func (k *Kit) Eventually(ctx context.Context, what, businessID string, budget time.Duration, probe Probe) error {
	return k.eventually(ctx, what, businessID, budget, nil, probe)
}

// EventuallyTolerant 是 Kit.Eventually 的瞬态容错版（口径见包级 EventuallyTolerant）。
func (k *Kit) EventuallyTolerant(ctx context.Context, what, businessID string, budget time.Duration, tolerate func(error) bool, probe Probe) error {
	return k.eventually(ctx, what, businessID, budget, tolerate, probe)
}

func (k *Kit) eventually(ctx context.Context, what, businessID string, budget time.Duration, tolerate func(error) bool, probe Probe) error {
	var lastSnapshot string
	track := func() (bool, string, error) {
		done, snap, err := probe()
		if snap != "" {
			lastSnapshot = snap
		}
		return done, snap, err
	}
	var err error
	if tolerate == nil {
		err = Eventually(ctx, budget, DefaultPollInterval, track)
	} else {
		err = EventuallyTolerant(ctx, budget, DefaultPollInterval, tolerate, track)
	}
	if err == nil {
		return nil
	}
	// 判据 3：超时失败须给出业务 ID 与 trace ID。trace ID 取本测试最后一次落盘请求的注入值
	//（公共 / 账号级 / 探针 client 共用写入器），审计与 Jaeger 均可按它检索该次请求的链路。
	lr, _ := k.lastRequest()
	result := fmt.Errorf("%s（business_id=%s）%s: %w", what, businessID, formatRequestLocator(lr), err)
	if writeErr := k.state.Append(StateEvidence{
		Kind: StateLastPoll, Name: what, BusinessID: businessID, TraceID: lr.TraceID,
		At: time.Now().UTC(), Value: lastSnapshot, Error: err.Error(),
	}); writeErr != nil {
		return errors.Join(result, fmt.Errorf("写 last_poll 失败现场: %w", writeErr))
	}
	return result
}

// lastRequest 返回本测试最后一次落盘请求的定位字段（无记录或无写入器时为零值）。
func (k *Kit) lastRequest() (RequestEvidence, bool) {
	if k.evidence == nil {
		return RequestEvidence{}, false
	}
	return k.evidence.LastRequest()
}

// formatRequestLocator 把请求定位字段渲染为「（最后一次请求 METHOD path status=N trace_id=X）」；无记录时为空串。
func formatRequestLocator(lr RequestEvidence) string {
	if lr.Method == "" && lr.Path == "" {
		return ""
	}
	return fmt.Sprintf("（最后一次请求 %s %s status=%d trace_id=%s）", lr.Method, lr.Path, lr.Status, lr.TraceID)
}
