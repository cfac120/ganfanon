package testkit

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// 阶段 9 竞态重叠证据（03 阶段 9 实现纪律）：每类齐射须留「服务端确有请求重叠」的证据——
// 取该批请求各自 trace 在目标服务的 server span 时间区间：至少一对真实重叠，且全部起点在限速窗口内。
// 客户端同时发出或 HTTP 成功数不构成重叠证明。无重叠或起点跨度过大 = 存在串行请求，确定性失败
// （按未验证处理，重跑定位）；span 尚未导出（Jaeger 延迟）在预算内重试。
// WS 帧类（第 8 类）无逐帧 span，按用户裁决以同 commit 集成证据 + 外部终态承接，不走本 helper。

// SpanInterval 是一条请求在目标服务的 server span 时间区间（闭开 [Start, End)）。
type SpanInterval struct {
	TraceID   string    `json:"trace_id"`
	Service   string    `json:"service"`
	Operation string    `json:"operation"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
}

// IntervalsOverlap 判定两区间是否相交（端点相接不算：a.end == b.start 时处理首尾相接、无重叠）。
func IntervalsOverlap(aStart, aEnd, bStart, bEnd time.Time) bool {
	return aStart.Before(bEnd) && bStart.Before(aEnd)
}

// FindOverlapPairs 返回所有相交的区间对（下标 i<j）。无相交对返回 ok=false。
func FindOverlapPairs(intervals []SpanInterval) ([][2]int, bool) {
	var pairs [][2]int
	for i := range intervals {
		for j := i + 1; j < len(intervals); j++ {
			a, b := intervals[i], intervals[j]
			if IntervalsOverlap(a.Start, a.End, b.Start, b.End) {
				pairs = append(pairs, [2]int{i, j})
			}
		}
	}
	return pairs, len(pairs) > 0
}

// HasSalvoTimingEvidence 要求至少一对真实重叠，且全部请求起点在 maxStartGap 内。
// 起点窗口防止只有早批次重叠、其余请求被限速器串行化；短 span 的正常毫秒级调度不受影响。
func HasSalvoTimingEvidence(intervals []SpanInterval, maxStartGap time.Duration) bool {
	if len(intervals) < 2 || maxStartGap <= 0 {
		return false
	}
	if _, ok := FindOverlapPairs(intervals); !ok {
		return false
	}
	earliest, latest := intervals[0].Start, intervals[0].Start
	for _, iv := range intervals[1:] {
		if iv.Start.Before(earliest) {
			earliest = iv.Start
		}
		if iv.Start.After(latest) {
			latest = iv.Start
		}
	}
	return latest.Sub(earliest) <= maxStartGap
}

func salvoStartGap(intervals []SpanInterval) time.Duration {
	if len(intervals) == 0 {
		return 0
	}
	earliest, latest := intervals[0].Start, intervals[0].Start
	for _, iv := range intervals[1:] {
		if iv.Start.Before(earliest) {
			earliest = iv.Start
		}
		if iv.Start.After(latest) {
			latest = iv.Start
		}
	}
	return latest.Sub(earliest)
}

// ExtractServerInterval 取 trace 内目标服务的 server span 区间（首个匹配）；
// 无该服务 server span 返回 ok=false（client/consumer span 不顶替）。
func ExtractServerInterval(spans []JaegerSpan, service, traceID string) (SpanInterval, bool) {
	return ExtractServerIntervalOperation(spans, service, "", traceID)
}

// ExtractServerIntervalOperation 按服务与 operation 精确提取 server span；operation 为空时仅按服务筛选。
func ExtractServerIntervalOperation(spans []JaegerSpan, service, operation, traceID string) (SpanInterval, bool) {
	for _, sp := range spans {
		if sp.ServiceName != service || sp.Kind != "server" || operation != "" && sp.OperationName != operation {
			continue
		}
		return SpanInterval{
			TraceID:   traceID,
			Service:   service,
			Operation: sp.OperationName,
			Start:     sp.StartTime,
			End:       sp.StartTime.Add(sp.Duration),
		}, true
	}
	return SpanInterval{}, false
}

// salvoMaxStartGap 低于全局 8rps（125ms）与账号 4rps（250ms）的单请求间隔，专门识别限速串行。
const salvoMaxStartGap = 100 * time.Millisecond

// OverlapEvidence 是一批齐射的重叠证据（随状态证据落盘）。
type OverlapEvidence struct {
	What            string         `json:"what"`
	BusinessID      string         `json:"business_id"`
	Service         string         `json:"service"`
	Intervals       []SpanInterval `json:"intervals"`
	OverlapPairs    [][2]int       `json:"overlap_pairs"`
	MaxStartGapMS   int64          `json:"max_start_gap_ms"`
	StartGapLimitMS int64          `json:"start_gap_limit_ms"`
}

// WaitSalvoOverlap 有界等待齐射各请求的 server span 到齐并断言真实重叠与起点窗口。
func (k *Kit) WaitSalvoOverlap(ctx context.Context, what, businessID string, traceIDs []string, service string, budget time.Duration) (*OverlapEvidence, error) {
	return k.waitSalvoOverlap(ctx, what, businessID, traceIDs, service, "", budget)
}

// WaitSalvoOverlapOperation 按服务与 operation 精确选择 span，避免拿上游 HTTP 请求代替目标 RPC 的竞态证据。
func (k *Kit) WaitSalvoOverlapOperation(ctx context.Context, what, businessID string, traceIDs []string, service, operation string, budget time.Duration) (*OverlapEvidence, error) {
	if operation == "" {
		return nil, fmt.Errorf("齐射重叠证据须指定 operation")
	}
	return k.waitSalvoOverlap(ctx, what, businessID, traceIDs, service, operation, budget)
}

// traceIDs 须为齐射各请求注入的 trace ID（RawResponse.RequestTraceID，≥2 且互异）；
// service 是处理该批请求的业务服务名（server span 归属）。成功把重叠证据写入状态证据并返回；
// 区间全到齐但无重叠或起点跨度过大立即失败（不重试——span 区间不可变，等待不会改变结论）。
func (k *Kit) waitSalvoOverlap(ctx context.Context, what, businessID string, traceIDs []string, service, operation string, budget time.Duration) (*OverlapEvidence, error) {
	if len(traceIDs) < 2 {
		return nil, fmt.Errorf("齐射重叠证据须 ≥2 个请求 trace，得 %d", len(traceIDs))
	}
	seen := map[string]bool{}
	for _, tid := range traceIDs {
		if tid == "" {
			return nil, fmt.Errorf("齐射含空 trace ID（请求未发出或 transport 失败）")
		}
		if seen[tid] {
			return nil, fmt.Errorf("齐射 trace ID 重复: %s", tid)
		}
		seen[tid] = true
	}
	if service == "" {
		return nil, fmt.Errorf("齐射重叠证据须指定目标服务")
	}
	var evidence *OverlapEvidence
	err := k.Eventually(ctx, what+"（服务端 span 重叠）", businessID, budget, func() (bool, string, error) {
		intervals := make([]SpanInterval, 0, len(traceIDs))
		var missing []string
		for _, tid := range traceIDs {
			spans, err := k.JaegerTraceSpans(ctx, tid)
			if err != nil {
				// Jaeger 检索瞬态失败按可重试处理（预算内重试）。
				return false, fmt.Sprintf("jaeger 检索 %s 失败: %v", tid, err), nil
			}
			iv, ok := ExtractServerIntervalOperation(spans, service, operation, tid)
			if !ok {
				missing = append(missing, tid)
				continue
			}
			intervals = append(intervals, iv)
		}
		if len(missing) > 0 {
			return false, fmt.Sprintf("%s server span 未到齐（缺 %d/%d: %s）", service, len(missing), len(traceIDs), strings.Join(missing, ",")), nil
		}
		if !HasSalvoTimingEvidence(intervals, salvoMaxStartGap) {
			return false, "", fmt.Errorf("齐射 %d 个请求的 %s server span 无真实重叠或起点跨度超过 %s——存在串行请求，本轮不得记为竞态覆盖（区间: %s）",
				len(intervals), service, salvoMaxStartGap, formatIntervals(intervals))
		}
		pairs, _ := FindOverlapPairs(intervals)
		evidence = &OverlapEvidence{What: what, BusinessID: businessID, Service: service, Intervals: intervals, OverlapPairs: pairs,
			MaxStartGapMS: salvoStartGap(intervals).Milliseconds(), StartGapLimitMS: salvoMaxStartGap.Milliseconds()}
		return true, fmt.Sprintf("overlap_pairs=%d", len(pairs)), nil
	})
	if err != nil {
		return nil, err
	}
	if err := k.SaveState(StateCurrent, "salvo_overlap", businessID, evidence); err != nil {
		return nil, fmt.Errorf("写重叠证据: %w", err)
	}
	return evidence, nil
}

func formatIntervals(intervals []SpanInterval) string {
	parts := make([]string, 0, len(intervals))
	for _, iv := range intervals {
		parts = append(parts, fmt.Sprintf("%s[%s,+%s)", iv.TraceID, iv.Start.Format("15:04:05.000"), iv.End.Sub(iv.Start)))
	}
	return strings.Join(parts, " ")
}
