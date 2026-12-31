package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 只读观测通道（总述 §4.2）：ES 审计检索 / Jaeger trace 服务覆盖 / Prometheus 指标。
// 一律经 Kit.ProbeClient（非 gateway、不挂两层限速、共用脱敏证据写入器），只读取不造数。

// ESAuditSearch 按 keyword term 过滤检索 logs-audit-*（L17–L20：user_id/action/resource/result/service）。
// must 为空则匹配全部；since 非零时按 ts（epoch 毫秒）下界过滤，避免命中历史轮次。返回 _source 列表。
// 审计经 Filebeat 入 ES 有延迟，调用方用 Eventually 有界轮询至命中（或断言无命中）。
func (k *Kit) ESAuditSearch(ctx context.Context, must map[string]string, since time.Time, size int) ([]map[string]any, error) {
	return k.esSearch(ctx, "logs-audit-*", must, since, size)
}

// ESAppSearch 按 keyword term 过滤检索 logs-app-*（OBS-001 ③ 应用日志按 trace ID 检索；
// GC46 负向「SSR 页面访问进 logs-app-* 不进 logs-audit-*」的阳性对照）。形态同 ESAuditSearch。
func (k *Kit) ESAppSearch(ctx context.Context, must map[string]string, since time.Time, size int) ([]map[string]any, error) {
	return k.esSearch(ctx, "logs-app-*", must, since, size)
}

func (k *Kit) esSearch(ctx context.Context, index string, must map[string]string, since time.Time, size int) ([]map[string]any, error) {
	if size <= 0 {
		size = 50
	}
	clauses := make([]map[string]any, 0, len(must)+1)
	for field, val := range must {
		clauses = append(clauses, map[string]any{"term": map[string]any{field: val}})
	}
	if !since.IsZero() {
		clauses = append(clauses, map[string]any{"range": map[string]any{"ts": map[string]any{"gte": since.UnixMilli()}}})
	}
	body, _ := json.Marshal(map[string]any{
		"size":  size,
		"query": map[string]any{"bool": map[string]any{"must": clauses}},
		"sort":  []any{map[string]any{"ts": map[string]any{"order": "asc"}}},
	})
	c, err := k.ProbeClient(k.Cfg.ESURL)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/" + index + "/_search", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return nil, fmt.Errorf("ES 检索 %s: %w", index, err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("ES 检索 %s: %w", index, err)
	}
	var out struct {
		Hits struct {
			Hits []struct {
				Source map[string]any `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("解码 ES %s 响应: %w", index, err)
	}
	docs := make([]map[string]any, 0, len(out.Hits.Hits))
	for _, h := range out.Hits.Hits {
		docs = append(docs, h.Source)
	}
	return docs, nil
}

// canaryQueryStringSpecials 是 ES query_string 的语法字符（须逐个反斜杠转义，
// 否则 canary 值里的 + / = : 等会被解释为运算符，检索语义失真）。
const canaryQueryStringSpecials = `+-=&|><!(){}[]^"~*?:\/`

// escapeCanaryQuery 把 canary 值转义为 query_string 短语（含外层引号）。
func escapeCanaryQuery(v string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		if strings.ContainsRune(canaryQueryStringSpecials, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

// ESCanarySearch 在 logs-app-* 与 logs-audit-* 全索引检索 canary 精确值（GC46 逐项验证），
// 返回两索引命中数合计。query_string 短语形态 + fields ["*"]：text 字段按短语匹配、keyword
// 字段按整值匹配；lenient 跳过数值字段的解析错误。命中须 = 0；值本身不回显（纪律 5）。
// 分析器盲区（keyword 长值内嵌 canary）由调用方对本轮文档做客户端精确子串检索补齐。
func (k *Kit) ESCanarySearch(ctx context.Context, canary string) (int, error) {
	if canary == "" {
		return 0, fmt.Errorf("canary 值为空（检索无意义）")
	}
	body, _ := json.Marshal(map[string]any{
		"size":             0,
		"track_total_hits": true,
		"query": map[string]any{"query_string": map[string]any{
			"query":   escapeCanaryQuery(canary),
			"fields":  []string{"*"},
			"lenient": true,
		}},
	})
	c, err := k.ProbeClient(k.Cfg.ESURL)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, index := range []string{"logs-app-*", "logs-audit-*"} {
		resp, err := c.Do(ctx, RequestSpec{
			Method: http.MethodPost, Path: "/" + index + "/_search", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, SensitiveValues: []string{canary},
		})
		if err != nil {
			return 0, fmt.Errorf("ES canary 检索 %s: %w", index, err)
		}
		if err := CheckStatus(resp, http.StatusOK); err != nil {
			return 0, fmt.Errorf("ES canary 检索 %s: %w", index, err)
		}
		var out struct {
			Hits struct {
				Total struct {
					Value int `json:"value"`
				} `json:"total"`
			} `json:"hits"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			return 0, fmt.Errorf("解码 ES canary %s 响应: %w", index, err)
		}
		total += out.Hits.Total.Value
	}
	return total, nil
}

// auditLocatorKeys 是能把审计行定位到本轮的键（纪律 3：禁全局计数）。must 至少含其一且取值非 `-`
// （`-` 是 L20 的「无单一实体」占位，不具定位作用）：
//   - trace_id：触发该审计的入站请求注入的 trace ID（RawResponse.RequestTraceID）——审计日志与错误体
//     的 trace_id 同源，适用于 resource 为 `-` 或伪匿名标识的动作（readonly_reject、PoP 失败的 register）；
//   - resource：L20 资源串（如 `cert:<cert_id>` / `user:<user_id>` / `order:<order_id>`）；
//   - user_id：审计主体（本轮身份的 UUID）；
//   - target_user_id.keyword：通知投递的接收方本轮身份 UUID（notify-svc 的 notify_deliver 审计，
//     本轮身份即具定位作用；该字段在 ES 是 text + keyword 子字段，term 过滤须用 .keyword）。
var auditLocatorKeys = []string{"trace_id", "resource", "user_id", "target_user_id.keyword"}

// auditFieldsL17 是 L17 的四个业务审计字段（每条审计断言须齐查，不只查 action）。
var auditFieldsL17 = []string{"user_id", "action", "resource", "result"}

func checkAuditLocator(must map[string]string) error {
	for _, k := range auditLocatorKeys {
		if v := must[k]; v != "" && v != "-" {
			return nil
		}
	}
	return fmt.Errorf("审计过滤条件缺本轮定位键（%s 之一，取值不得为 `-`）——只靠 service/action/result 会被历史轮次的行满足", strings.Join(auditLocatorKeys, " / "))
}

// CheckAuditL17 断言每条审计文档 L17 四字段（user_id / action / resource / result）齐备且为非空字符串
// （C.6：每条审计断言四个字段齐查）。`-` 是合法取值（系统动作 / 无单一实体）。缺键、空值或非字符串即报错。
func CheckAuditL17(docs []map[string]any) error {
	for i, d := range docs {
		for _, k := range auditFieldsL17 {
			v, ok := d[k].(string)
			if !ok || v == "" {
				return fmt.Errorf("审计文档[%d] 的 %q 缺失、为空或非字符串（L17 四字段须齐备）", i, k)
			}
		}
	}
	return nil
}

// WaitAuditLog 有界轮询至命中 ≥min 条审计（must 过滤 + since 下界），校验 L17 四字段后返回命中文档。
// what 说明在等哪条审计，businessID 是本轮业务 ID（随失败现场落证据，判据 3）。
// must 须含本轮定位键（trace_id / resource / user_id 之一），min 须 ≥1（0 会使等待恒真）。
// since 非零时按 ts 设下界：宿主时钟回拨会使本轮行的 ts 短暂早于动作时刻，下界须留余量——
// 精确归因由 must 的本轮键保证，不靠收紧时间窗。
func (k *Kit) WaitAuditLog(ctx context.Context, what, businessID string, must map[string]string, since time.Time, min int, budget time.Duration) ([]map[string]any, error) {
	if min < 1 {
		return nil, fmt.Errorf("审计 %s: min 须 ≥1（0 会使等待恒真）", what)
	}
	if err := checkAuditLocator(must); err != nil {
		return nil, fmt.Errorf("审计 %s: %w", what, err)
	}
	var last []map[string]any
	err := k.Eventually(ctx, "审计 "+what, businessID, budget, func() (bool, string, error) {
		docs, err := k.ESAuditSearch(ctx, must, since, 100)
		if err != nil {
			return false, "", err
		}
		last = docs
		if len(docs) >= min {
			return true, fmt.Sprintf("hits=%d", len(docs)), nil
		}
		return false, fmt.Sprintf("hits=%d want>=%d", len(docs), min), nil
	})
	if err != nil {
		return last, err
	}
	if err := CheckAuditL17(last); err != nil {
		return last, fmt.Errorf("审计 %s（business_id=%s）: %w", what, businessID, err)
	}
	return last, nil
}

// JaegerSpan 是 Jaeger span 的只读断言视图。StartTime/Duration 供阶段 9 竞态重叠证据
// （批内请求 server span 的时间区间相交）；Jaeger 以微秒记 startTime（epoch）与 duration。
// SpanID/ParentSpanID 供阶段 10 OBS-001 ② 父子拓扑断言：ParentSpanID 取首个 CHILD_OF
// 引用的 spanID（OTel span 链接一律 CHILD_OF）；无引用（trace 内根 span）为空。
type JaegerSpan struct {
	ServiceName   string
	OperationName string
	Kind          string
	SpanID        string
	ParentSpanID  string
	StartTime     time.Time
	Duration      time.Duration
	Tags          map[string]any
}

// JaegerTraceSpans 取单条 trace 的 span 及其服务名、类型和标签；trace 不存在返回空切片。
func (k *Kit) JaegerTraceSpans(ctx context.Context, traceID string) ([]JaegerSpan, error) {
	c, err := k.ProbeClient(k.Cfg.JaegerURL)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/traces/" + url.PathEscape(traceID)})
	if err != nil {
		return nil, fmt.Errorf("检索 Jaeger trace: %w", err)
	}
	if resp.Status == http.StatusNotFound {
		return []JaegerSpan{}, nil
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("检索 Jaeger trace: %w", err)
	}
	var out struct {
		Data []struct {
			Spans []struct {
				OperationName string `json:"operationName"`
				SpanID        string `json:"spanID"`
				ProcessID     string `json:"processID"`
				StartTime     int64  `json:"startTime"`
				Duration      int64  `json:"duration"`
				References    []struct {
					RefType string `json:"refType"`
					SpanID  string `json:"spanID"`
				} `json:"references"`
				Tags []struct {
					Key   string `json:"key"`
					Value any    `json:"value"`
				} `json:"tags"`
			} `json:"spans"`
			Processes map[string]struct {
				ServiceName string `json:"serviceName"`
			} `json:"processes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("解码 Jaeger trace: %w", err)
	}
	var spans []JaegerSpan
	for _, tr := range out.Data {
		for _, sp := range tr.Spans {
			span := JaegerSpan{
				OperationName: sp.OperationName,
				SpanID:        sp.SpanID,
				StartTime:     time.UnixMicro(sp.StartTime).UTC(),
				Duration:      time.Duration(sp.Duration) * time.Microsecond,
				Tags:          map[string]any{},
			}
			for _, ref := range sp.References {
				if ref.RefType == "CHILD_OF" {
					span.ParentSpanID = ref.SpanID
					break
				}
			}
			if p, ok := tr.Processes[sp.ProcessID]; ok {
				span.ServiceName = p.ServiceName
			}
			for _, tag := range sp.Tags {
				span.Tags[tag.Key] = tag.Value
				if tag.Key == "span.kind" {
					span.Kind, _ = tag.Value.(string)
				}
			}
			spans = append(spans, span)
		}
	}
	return spans, nil
}

// JaegerTraceServices 取单条 trace 内全部 span 的服务名集合（processes[processID].serviceName）。
// trace 不存在返回空集合（不报错），由调用方按覆盖判据裁决。
func (k *Kit) JaegerTraceServices(ctx context.Context, traceID string) (map[string]bool, error) {
	spans, err := k.JaegerTraceSpans(ctx, traceID)
	if err != nil {
		return nil, err
	}
	services := map[string]bool{}
	for _, span := range spans {
		if span.ServiceName != "" {
			services[span.ServiceName] = true
		}
	}
	return services, nil
}

// PromSample 是 Prometheus 即时查询的一个样本（metric 标签 + 值）。
type PromSample struct {
	Metric map[string]string
	Value  string
}

// PromQuery 经 /api/v1/query 做即时查询（只读）。返回样本列表；status!=success 报错。
func (k *Kit) PromQuery(ctx context.Context, query string) ([]PromSample, error) {
	c, err := k.ProbeClient(k.Cfg.PrometheusURL)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/query?query=" + url.QueryEscape(query)})
	if err != nil {
		return nil, fmt.Errorf("查询 Prometheus: %w", err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("查询 Prometheus: %w", err)
	}
	var out struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("解码 Prometheus 响应: %w", err)
	}
	if out.Status != "success" {
		return nil, fmt.Errorf("prometheus 返回 status=%q want success", out.Status)
	}
	samples := make([]PromSample, 0, len(out.Data.Result))
	for _, r := range out.Data.Result {
		v := ""
		if len(r.Value) >= 2 {
			if s, ok := r.Value[1].(string); ok {
				v = s
			}
		}
		samples = append(samples, PromSample{Metric: r.Metric, Value: v})
	}
	return samples, nil
}

// PromCounterValue 取某 counter 指标全部样本值之和（十进制字符串解析为 float 仅用于指标比较，
// 非金额——GC26 只约束金额）。无样本返回 0。指标可能尚未被首次递增而缺序列，调用方按判据处理。
func (k *Kit) PromCounterValue(ctx context.Context, metric string) (float64, error) {
	samples, err := k.PromQuery(ctx, metric)
	if err != nil {
		return 0, err
	}
	var sum float64
	for _, s := range samples {
		var v float64
		if _, err := fmt.Sscanf(s.Value, "%g", &v); err != nil {
			return 0, fmt.Errorf("指标 %s 值 %q 非数值: %w", metric, s.Value, err)
		}
		sum += v
	}
	return sum, nil
}
