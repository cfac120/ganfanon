package service

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// deadLetterSource 恒 "consume"：本服务是 Kafka 纯消费方，无发布侧死信（OB1 / N37）。
const deadLetterSource = "consume"

// sensitivePayloadKeys 是死信列表下发前须遮蔽的 payload 字段。bl_download_url 是 24h 预签名的提单
// 下载直链（电子提单属物权凭证，staging / prod 为公网可达端点），N19 口径「不入前端与日志」；
// 库内原值保留供重放（N20 降级判据），只在 REST 投影上替换——排障凭 url_expires_at 与 error_message 已足够。
var sensitivePayloadKeys = map[string]struct{}{"bl_download_url": {}}

// redactedPayloadValue 是敏感字段在 REST 投影中的替代值（保留键名以便定位）。
const redactedPayloadValue = "[REDACTED]"

// redactionFailedPayload 是遮蔽本身失败时的保守取值：宁可不下发 payload，也不回退到原文。
var redactionFailedPayload = json.RawMessage(`{"payload_redacted":true}`)

// ListDeadLetters 是死信列表（OR20 ④ / §9.5，游标分页、不适用 GC23 的偏移口径）。
func (s *service) ListDeadLetters(ctx context.Context, group, cursor string, limit int) (DeadLetterPage, error) {
	rows, next, err := s.store.ListDeadLetters(ctx, group, cursor, normalizeLimit(limit))
	if err != nil {
		return DeadLetterPage{}, mapStoreError(err)
	}
	items := make([]DeadLetterRow, 0, len(rows))
	for _, d := range rows {
		items = append(items, toDeadLetterRow(d))
	}
	return DeadLetterPage{Items: items, NextCursor: next}, nil
}

// toDeadLetterRow 归一为 OR20 ④ 字段：payload / trace_context 一律是 JSON 值（与其余四个
// 死信端点服务同形），不是被转义的字符串；payload 中的敏感字段（见 payloadForREST）遮蔽后下发。
// Replayable **恒 true**——同 order / sourcing /
// product-svc：OR20 ④ 的「硬性不可重放」在 notify-svc 无登记情形（N20 的 url_expires_at
// 已过走降级、N21 的 #22 在 user-svc 恢复后可重放）。§9.5 的「replayable=false → 409」
// 在本服务无可达分支，故不写；不可重放的死信经「重放失败 → 500 + ops_replay failed」暴露。
func toDeadLetterRow(d model.DeadLetter) DeadLetterRow {
	return DeadLetterRow{
		ID: d.ID, Source: deadLetterSource, EventID: d.EventID, EventType: d.EventType,
		Topic: d.Topic, ConsumerGroup: d.ConsumerGroup, Payload: payloadForREST(d.Payload),
		ErrorMessage: d.ErrorMessage, DeliveryAttempts: d.RetryCount,
		TraceContext: traceContextJSON(d.TraceContext), CreatedAt: d.CreatedAt,
		MovedAt: "", Replayable: true,
	}
}

// payloadForREST 把死信行 payload 归一为下发的 JSON 值并遮蔽敏感字段。不含敏感键的行原样透传
// （不改写键序与数值形态）；含敏感键的行以 UseNumber 解码后替换再编码，整数字面量不失真。
func payloadForREST(v any) json.RawMessage {
	raw := payloadJSON(v)
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return raw
	}
	sensitive := false
	for k := range probe {
		if _, ok := sensitivePayloadKeys[k]; ok {
			sensitive = true
			break
		}
	}
	if !sensitive {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return redactionFailedPayload
	}
	for k := range obj {
		if _, ok := sensitivePayloadKeys[k]; ok {
			obj[k] = redactedPayloadValue
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return redactionFailedPayload
	}
	return out
}

// payloadJSON 把死信行 payload 归一为 JSON 值。新行是 BSON 子文档（bson.M 等），直接序列化为
// JSON 对象；存量行（2026-11-26 前）是事件 JSON 文本，本身即合法 JSON → 同样按 JSON 值下发，
// 非法 JSON 才退回 JSON 字符串（不得因坏数据让整个列表 500）。
func payloadJSON(v any) json.RawMessage {
	if s, ok := v.(string); ok && json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return marshalJSONValue(v)
}

// traceContextJSON 把死信行 trace_context 归一为 JSON 值：子文档 → JSON 对象；nil → null；
// 存量行是裸 traceparent 文本 → 包成 {"traceparent": …}，与其余服务的 W3C JSON 同形。
func traceContextJSON(v any) json.RawMessage {
	if s, ok := v.(string); ok && s != "" {
		return marshalJSONValue(map[string]string{"traceparent": s})
	}
	return marshalJSONValue(v)
}

func marshalJSONValue(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return raw
}

// replayEvent 以原 payload 构造重放事件，**显式置 Replay=true**（N20 分流判据，
// 禁止借 Topic / Group 空值猜测）。只有本路径允许过期附件降级。
func replayEvent(d *model.DeadLetter) Event {
	return Event{
		ID: d.EventID, Type: d.EventType, Topic: d.Topic, Group: d.ConsumerGroup,
		Payload: payloadJSON(d.Payload), Replay: true,
	}
}

// ReplayDeadLetter 人工重放（OR20 ④ / AD77）。消费链路以原 event_id 重跑：
// inbox 幂等分支保证不重复写入、email_status=sent 不重发（N22）。
// 失败（含事件类型已不在 routes、载荷不可解析）→ 500 + ops_replay failed 审计，
// 死信行保留、不返 replayed=true。
func (s *service) ReplayDeadLetter(ctx context.Context, actor, id string) (ReplayResult, error) {
	d, err := s.store.GetDeadLetter(ctx, id)
	if err != nil {
		return ReplayResult{}, mapStoreError(err)
	}
	degraded, err := s.HandleEvent(ctx, replayEvent(d))
	if err != nil {
		auditReplayFailed(ctx, actor, id, err)
		return ReplayResult{}, apperr.ErrInternal
	}
	auditReplay(ctx, actor, id)
	return ReplayResult{Replayed: true, ID: id, Source: deadLetterSource, Degraded: degraded}, nil
}
