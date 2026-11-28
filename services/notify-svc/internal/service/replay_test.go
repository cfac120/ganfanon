package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// deadLetterRowFixture 造一条**存量形态**的死信行：payload 是事件 JSON 文本、
// trace_context 是裸 traceparent 串（2026-11-26 之前的落库形态），用于覆盖兼容读路径。
func deadLetterRowFixture(eventType, payload string) *model.DeadLetter {
	msg := "smtp: 550 mailbox unavailable"
	return &model.DeadLetter{
		ID: "dl-uuid-1", EventID: "ev-1", EventType: eventType,
		Topic: "topic-x", ConsumerGroup: "notify-svc-order", Payload: payload,
		ErrorMessage: &msg, TraceContext: "00-abc-def-01", RetryCount: 5,
		CreatedAt: time.UnixMilli(1764115200000).UTC(),
	}
}

// deadLetterDocFixture 造一条**现行形态**的死信行：payload / trace_context 为 BSON 子文档
// （与 Processor 落库同形）。traceparent 为空即无链路（trace_context 为 nil）。
func deadLetterDocFixture(t *testing.T, eventType, payload, traceparent string) *model.DeadLetter {
	t.Helper()
	var doc bson.M
	require.NoError(t, bson.UnmarshalExtJSON([]byte(payload), false, &doc), "夹具 payload 须是合法 JSON")
	d := &model.DeadLetter{
		ID: "dl-uuid-2", EventID: doc["event_id"].(string), EventType: eventType,
		Topic: "topic-x", ConsumerGroup: "notify-svc-order", Payload: doc,
		RetryCount: 5, CreatedAt: time.UnixMilli(1764115200000).UTC(),
	}
	if traceparent != "" {
		d.TraceContext = bson.M{"traceparent": traceparent}
	}
	return d
}

// TestDeadLetterRow_JSONValueShape — OR20 ④：payload / trace_context 以 **JSON 值**下发
// （对象或 null），不是被转义的字符串——与其余四个死信端点服务同形。
// 现行子文档行、存量文本行（裸 traceparent / 事件 JSON 文本）、无链路行三种形态都归一。
func TestDeadLetterRow_JSONValueShape(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

	t.Run("document_row", func(t *testing.T) {
		row := toDeadLetterRow(*deadLetterDocFixture(t, "order.shipped",
			`{"event_id":"ev-9","target_user_ids":["u-1"],"order_id":"o-1","n":5}`, tp))
		require.JSONEq(t, `{"event_id":"ev-9","target_user_ids":["u-1"],"order_id":"o-1","n":5}`, string(row.Payload))
		require.JSONEq(t, `{"traceparent":"`+tp+`"}`, string(row.TraceContext))
		require.Equal(t, "ev-9", row.EventID)
	})

	t.Run("legacy_text_row", func(t *testing.T) {
		row := toDeadLetterRow(*deadLetterRowFixture("order.shipped", `{"event_id":"ev-1","order_id":"o-1"}`))
		require.JSONEq(t, `{"event_id":"ev-1","order_id":"o-1"}`, string(row.Payload), "存量事件 JSON 文本按 JSON 值下发")
		require.JSONEq(t, `{"traceparent":"00-abc-def-01"}`, string(row.TraceContext), "存量裸 traceparent 包成 W3C JSON 对象")
	})

	t.Run("no_trace_is_null", func(t *testing.T) {
		row := toDeadLetterRow(*deadLetterDocFixture(t, "order.shipped", `{"event_id":"ev-2"}`, ""))
		require.JSONEq(t, `{"event_id":"ev-2"}`, string(row.Payload))
		require.JSONEq(t, `null`, string(row.TraceContext), "无链路 → null，不是空串或空对象")
	})

	t.Run("wire_shape_is_object_not_string", func(t *testing.T) {
		raw, err := json.Marshal(toDeadLetterRow(*deadLetterDocFixture(t, "order.shipped", `{"event_id":"ev-3"}`, "")))
		require.NoError(t, err)
		var wire struct {
			Payload      json.RawMessage `json:"payload"`
			TraceContext json.RawMessage `json:"trace_context"`
		}
		require.NoError(t, json.Unmarshal(raw, &wire))
		require.Equal(t, byte('{'), wire.Payload[0], "payload 的首字节须是对象起始符")
		require.Equal(t, byte('n'), wire.TraceContext[0], "trace_context 缺省为 null")
	})
}

// TestReplay — N37 / OR20 ④：replayable 恒 true、以 Replay=true 重跑、
// 成功 / 失败两分支的响应与审计（失败不返 replayed=true、死信行保留）。
func TestReplay(t *testing.T) {
	testReplayRows(t)
	testReplayOutcome(t)
	testReplayExpiry(t)
}

func testReplayRows(t *testing.T) {
	t.Run("list_rows_always_replayable", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{
			listDeadLettersFn: func(context.Context, string, string, int) ([]model.DeadLetter, string, error) {
				return []model.DeadLetter{
					*deadLetterRowFixture("order.shipped", `{"event_id":"ev-1"}`),
					*deadLetterDocFixture(t, "order.bl.generated", `{"event_id":"ev-2","url_expires_at":"2020-01-01T00:00:00Z"}`, ""),
					*deadLetterRowFixture("sourcing.review.started", `{"event_id":"ev-3"}`),
				}, "next", nil
			},
		}
		s := convSvc(t, st, &fakeDir{})
		page, err := s.ListDeadLetters(context.Background(), "notify-svc-order", "", 20)
		require.NoError(t, err)
		require.Len(t, page.Items, 3)
		require.Equal(t, "next", page.NextCursor)
		for _, row := range page.Items {
			require.True(t, row.Replayable, "本服务无「硬性不可重放」的登记情形")
			require.Equal(t, "consume", row.Source)
			require.Empty(t, row.MovedAt, "消费侧无移入时刻")
			require.Equal(t, 5, row.DeliveryAttempts)
		}
		// payload 恒为 JSON 对象（存量文本行与现行子文档行同形下发）。
		require.JSONEq(t, `{"event_id":"ev-1"}`, string(page.Items[0].Payload))
		require.JSONEq(t, `{"event_id":"ev-2","url_expires_at":"2020-01-01T00:00:00Z"}`, string(page.Items[1].Payload))
		require.JSONEq(t, `{"traceparent":"00-abc-def-01"}`, string(page.Items[0].TraceContext))
		require.JSONEq(t, `null`, string(page.Items[1].TraceContext))
	})

	t.Run("replay_event_carries_replay_true", func(t *testing.T) {
		d := deadLetterRowFixture("order.shipped", `{"event_id":"ev-1"}`)
		ev := replayEvent(d)
		require.True(t, ev.Replay, "显式标志，禁止借 Topic / Group 空值猜测")
		require.Equal(t, d.EventID, ev.ID)
		require.Equal(t, d.EventType, ev.Type)
		require.Equal(t, d.Topic, ev.Topic)
		require.Equal(t, d.ConsumerGroup, ev.Group)
		require.JSONEq(t, `{"event_id":"ev-1"}`, string(ev.Payload))
	})

	t.Run("replay_from_document_payload", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		st := &fakeStore{
			getDeadLetterFn: func(context.Context, string) (*model.DeadLetter, error) {
				return deadLetterDocFixture(t, "order.shipped",
					`{"event_id":"ev-doc","target_user_ids":["u-1"],"order_id":"o-9"}`,
					"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"), nil
			},
		}
		mailer := &fakeMailer{}
		s := New(Deps{
			Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
			Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
		}).(*service)
		got, err := s.ReplayDeadLetter(context.Background(), "admin-1", "dl-uuid-2")
		require.NoError(t, err, "现行子文档形态的死信行可重放")
		require.True(t, got.Replayed)
		require.Equal(t, 1, mailer.count(), "pending 续发（N22 幂等分支）")
		require.Len(t, auditBy(obs, "ops_replay"), 1)
	})
}

func testReplayOutcome(t *testing.T) {
	t.Run("success_returns_replayed_and_audits_actor", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		st := &fakeStore{
			getDeadLetterFn: func(context.Context, string) (*model.DeadLetter, error) {
				return deadLetterRowFixture("order.shipped", `{"event_id":"ev-1","target_user_ids":["u-1"],"order_id":"o-1"}`), nil
			},
		}
		mailer := &fakeMailer{}
		s := New(Deps{
			Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
			Metrics: NewMetrics(prometheus.NewRegistry()), Now: time.Now,
		}).(*service)
		got, err := s.ReplayDeadLetter(context.Background(), "admin-1", "dl-uuid-1")
		require.NoError(t, err)
		require.True(t, got.Replayed)
		require.Equal(t, "dl-uuid-1", got.ID)
		require.Equal(t, "consume", got.Source)
		require.False(t, got.Degraded)
		require.Equal(t, 1, mailer.count(), "pending 续发（N22 幂等分支）")

		audits := auditBy(obs, "ops_replay")
		require.Len(t, audits, 1)
		require.Equal(t, "admin-1", fieldOf(audits[0], "user_id"), "取操作的管理员")
		require.Equal(t, "dead_letter:dl-uuid-1", fieldOf(audits[0], "resource"))
		require.Equal(t, "success", fieldOf(audits[0], "result"))
		require.Equal(t, "audit", audits[0].Message)
	})

	t.Run("failure_returns_500_and_keeps_row", func(t *testing.T) {
		cases := []struct {
			name      string
			eventType string
			payload   string
		}{
			{"unknown_event_type", "payment.succeeded", `{"event_id":"ev-1"}`},
			{"unparseable_payload", "order.shipped", `not json`},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				obs := testutil.ObserverLogger(t)
				st := &fakeStore{
					getDeadLetterFn: func(context.Context, string) (*model.DeadLetter, error) {
						return deadLetterRowFixture(c.eventType, c.payload), nil
					},
				}
				s := convSvc(t, st, &fakeDir{})
				got, err := s.ReplayDeadLetter(context.Background(), "admin-1", "dl-uuid-1")
				require.ErrorIs(t, err, apperr.ErrInternal)
				require.False(t, got.Replayed, "失败不得返 replayed=true")
				require.Empty(t, got.ID)

				audits := auditBy(obs, "ops_replay")
				require.Len(t, audits, 1)
				require.Equal(t, "failed", fieldOf(audits[0], "result"))
				require.Equal(t, "admin-1", fieldOf(audits[0], "user_id"))
				require.Equal(t, "audit_failure", audits[0].Message)
			})
		}
	})
}

func testReplayExpiry(t *testing.T) {
	t.Run("not_found", func(t *testing.T) {
		testutil.ObserverLogger(t)
		s := convSvc(t, &fakeStore{}, &fakeDir{})
		_, err := s.ReplayDeadLetter(context.Background(), "admin-1", "missing")
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("expired_bl_degrades_only_on_replay", func(t *testing.T) {
		testutil.ObserverLogger(t)
		payload := `{"event_id":"ev-bl","target_user_ids":["u-1"],"order_id":"o-1",` +
			`"bl_download_url":"http://127.0.0.1:1/bl.pdf?sig=x","url_expires_at":"2020-01-01T00:00:00Z"}`
		st := &fakeStore{
			getDeadLetterFn: func(context.Context, string) (*model.DeadLetter, error) {
				return deadLetterRowFixture("order.bl.generated", payload), nil
			},
		}
		mailer := &fakeMailer{}
		s := New(Deps{
			Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
			Metrics: NewMetrics(prometheus.NewRegistry()),
			Now:     func() time.Time { return time.UnixMilli(1764115200000).UTC() },
		}).(*service)
		got, err := s.ReplayDeadLetter(context.Background(), "admin-1", "dl-uuid-1")
		require.NoError(t, err, "重放时过期附件降级为无附件邮件、记为成功")
		require.True(t, got.Replayed)
		require.True(t, got.Degraded, "管理端以 degraded=true 标识本次降级")
		require.Equal(t, 1, mailer.count())
		require.Nil(t, mailer.last().Attachment)
	})

	t.Run("first_consume_is_not_replay", func(t *testing.T) {
		// 首次消费路径构造的 Event 必须 Replay=false（组件⑤ processor 断言同款）。
		ev := Event{ID: "ev", Type: "order.bl.generated", Payload: json.RawMessage(`{}`)}
		require.False(t, ev.Replay)
	})
}

// TestReplay_NoURLInErrors — N19：重放失败的错误文本与审计不得含 bl_download_url。
func TestReplay_NoURLInErrors(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	payload := `{"event_id":"ev-bl","target_user_ids":["u-1"],"order_id":"o-1",` +
		`"bl_download_url":"http://127.0.0.1:1/bl.pdf?X-Amz-Signature=supersecret","url_expires_at":"2020-01-01T00:00:00Z"}`
	st := &fakeStore{
		getDeadLetterFn: func(context.Context, string) (*model.DeadLetter, error) {
			return deadLetterRowFixture("order.bl.generated", payload), nil
		},
	}
	s := New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: &fakePusher{},
		Metrics: NewMetrics(prometheus.NewRegistry()),
		Now:     func() time.Time { return time.UnixMilli(1764115200000).UTC() },
	}).(*service)
	// 邮件发送失败 → 重放失败；错误与审计均不得泄漏下载 URL。
	s.mailer = &fakeMailer{sendFn: func(context.Context, Mail) error { return errBoom }}
	_, err := s.ReplayDeadLetter(context.Background(), "admin-1", "dl-uuid-1")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "supersecret")
	require.NotContains(t, err.Error(), "bl.pdf")
	for _, e := range obs.All() {
		require.NotContains(t, e.Message, "supersecret")
		for _, v := range e.ContextMap() {
			if str, ok := v.(string); ok {
				require.NotContains(t, str, "supersecret")
				require.NotContains(t, str, "bl.pdf")
			}
		}
	}
}

// TestDeadLetterRow_RedactsSensitivePayload — N19「bl_download_url 不入前端与日志」与 OR20 ④ / AD77
// 「死信列表展示 payload」的交集：列表的 REST 投影遮蔽该字段，库内原值保留供重放（N20 降级判据）。
func TestDeadLetterRow_RedactsSensitivePayload(t *testing.T) {
	const (
		sign    = "X-Amz-Signature=supersecret"
		blURLJS = "http://files.example.com/bl.pdf?" + sign
	)
	t.Run("document_row", func(t *testing.T) {
		d := deadLetterDocFixture(t, "order.bl.generated",
			`{"event_id":"ev-bl","order_id":"o-1","big":9007199254740993,"bl_download_url":"`+blURLJS+`","url_expires_at":"2026-11-26T00:00:00Z"}`, "")
		row := toDeadLetterRow(*d)
		wire, err := json.Marshal(row)
		require.NoError(t, err)
		require.NotContains(t, string(wire), "supersecret")
		require.NotContains(t, string(wire), "files.example.com")
		require.JSONEq(t, `{"event_id":"ev-bl","order_id":"o-1","big":9007199254740993,"bl_download_url":"[REDACTED]",`+
			`"url_expires_at":"2026-11-26T00:00:00Z"}`, string(row.Payload))
		require.Contains(t, string(row.Payload), `"big":9007199254740993`, "整数字面量不失真")
		// 库内原值未被改写：重放仍取得到原 URL。
		require.Contains(t, string(replayEvent(d).Payload), sign)
		require.Equal(t, blURLJS, d.Payload.(bson.M)["bl_download_url"])
	})

	t.Run("legacy_text_row", func(t *testing.T) {
		d := deadLetterRowFixture("order.bl.generated", `{"event_id":"ev-bl","bl_download_url":"`+blURLJS+`"}`)
		row := toDeadLetterRow(*d)
		require.JSONEq(t, `{"event_id":"ev-bl","bl_download_url":"[REDACTED]"}`, string(row.Payload))
		require.Contains(t, string(replayEvent(d).Payload), sign)
	})

	t.Run("row_without_sensitive_keys_is_untouched", func(t *testing.T) {
		for _, d := range []*model.DeadLetter{
			deadLetterRowFixture("order.shipped", `{"event_id":"ev-1","order_id":"o-1","n":5}`),
			deadLetterDocFixture(t, "order.shipped", `{"event_id":"ev-2","big":9007199254740993}`, ""),
			deadLetterRowFixture("order.shipped", `not json`),
		} {
			require.Equal(t, string(payloadJSON(d.Payload)), string(payloadForREST(d.Payload)), "不含敏感键的行原样透传")
		}
	})

	t.Run("list_still_replays_with_original_url", func(t *testing.T) {
		testutil.ObserverLogger(t)
		dl := deadLetterDocFixture(t, "order.bl.generated",
			`{"event_id":"ev-bl","target_user_ids":["u-1"],"bl_download_url":"`+blURLJS+`","url_expires_at":"2020-01-01T00:00:00Z"}`, "")
		st := &fakeStore{
			getDeadLetterFn: func(context.Context, string) (*model.DeadLetter, error) { return dl, nil },
			listDeadLettersFn: func(context.Context, string, string, int) ([]model.DeadLetter, string, error) {
				return []model.DeadLetter{*dl}, "", nil
			},
		}
		mailer := &fakeMailer{}
		s := New(Deps{
			Store: st, Dir: &fakeDir{}, Mailer: mailer, Pusher: &fakePusher{},
			Metrics: NewMetrics(prometheus.NewRegistry()),
			Now:     func() time.Time { return time.UnixMilli(1764115200000).UTC() },
		}).(*service)
		page, err := s.ListDeadLetters(context.Background(), "", "", 20)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Equal(t, redactedPayloadValue, jsonVal(t, page.Items[0].Payload, "bl_download_url"))

		// 列表下发的是遮蔽值，重放走的仍是库内原值（此处已过期 → 降级，不下载）。
		res, err := s.ReplayDeadLetter(context.Background(), "admin-1", "dl-uuid-2")
		require.NoError(t, err)
		require.True(t, res.Degraded)
	})
}

// jsonVal 取 JSON 对象里某个顶层键的值。
func jsonVal(t *testing.T, raw json.RawMessage, key string) any {
	t.Helper()
	var obj map[string]any
	require.NoError(t, json.Unmarshal(raw, &obj))
	return obj[key]
}
