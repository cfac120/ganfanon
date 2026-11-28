package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

const (
	testConvID   = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	testCustomer = "11111111-1111-4111-8111-111111111111"
	testSales    = "22222222-2222-4222-8222-222222222222"
	testProduct  = "33333333-3333-4333-8333-333333333333"
)

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// productListPayload 构造一份合法的选品清单载荷（可覆写单字段做边界测试）。
func productListPayload(t *testing.T, mutate func(map[string]any)) json.RawMessage {
	t.Helper()
	m := map[string]any{
		"items": []any{map[string]any{
			"product_id": testProduct, "name": "陶瓷餐盘 × 10", "spec": "26cm 白瓷",
			"qty": 3, "snapshot_price": "12.50",
		}},
		"total": "37.50", "currency_code": "USD", "sent_at": "2026-11-26T00:00:00Z",
	}
	if mutate != nil {
		mutate(m)
	}
	return rawJSON(t, m)
}

func itemOf(m map[string]any) map[string]any { return m["items"].([]any)[0].(map[string]any) }

// TestChatValidationAndIdempotency — N30 入站校验上限（唯一登记处）+ N28 幂等 + N31 先落库再广播。
func TestChatValidationAndIdempotency(t *testing.T) {
	text := func(s string) json.RawMessage { return rawJSON(t, s) }
	cases := []struct {
		name    string
		kind    string
		cmid    string
		payload json.RawMessage
		wantOK  bool
	}{
		// text 长度边界 0 / 1 / 2000 / 2001
		{"text_empty", model.KindText, "c1", text(""), false},
		{"text_one", model.KindText, "c1", text("a"), true},
		{"text_max", model.KindText, "c1", text(strings.Repeat("字", 2000)), true},
		{"text_over", model.KindText, "c1", text(strings.Repeat("字", 2001)), false},
		{"text_newline_allowed", model.KindText, "c1", text("第一行\n第二行"), true},
		{"text_tab_rejected", model.KindText, "c1", text("a\tb"), false},
		{"text_control_char_rejected", model.KindText, "c1", text("a\x01b"), false},
		{"text_not_a_string", model.KindText, "c1", rawJSON(t, map[string]any{"a": 1}), false},
		{"text_chinese_and_symbols", model.KindText, "c1", text("陶瓷 × 10 “引号”"), true},

		// client_msg_id：空 / 64 / 65 / 非法字符
		{"cmid_empty", model.KindText, "", text("a"), false},
		{"cmid_max64", model.KindText, strings.Repeat("a", 64), text("a"), true},
		{"cmid_over65", model.KindText, strings.Repeat("a", 65), text("a"), false},
		{"cmid_bad_char", model.KindText, "c 1", text("a"), false},
		{"cmid_slash", model.KindText, "c/1", text("a"), false},
		{"cmid_allowed_punct", model.KindText, "a.b_c-d", text("a"), true},

		// kind 白名单
		{"kind_unknown", "image", "c1", text("a"), false},
		{"kind_empty", "", "c1", text("a"), false},

		// product_list：items 0 / 1 / 100 / 101
		{"pl_ok", model.KindProductList, "c1", productListPayload(t, nil), true},
		{"pl_items_empty", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { m["items"] = []any{} }), false},
		{"pl_items_100", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) {
			one := itemOf(m)
			items := make([]any, 0, 100)
			for range 100 {
				items = append(items, one)
			}
			m["items"] = items
		}), true},
		{"pl_items_101", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) {
			one := itemOf(m)
			items := make([]any, 0, 101)
			for range 101 {
				items = append(items, one)
			}
			m["items"] = items
		}), false},

		// name / spec 各自独立 0 / 255 / 256
		{"pl_name_empty", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["name"] = "" }), false},
		{"pl_name_255", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["name"] = strings.Repeat("名", 255) }), true},
		{"pl_name_256", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["name"] = strings.Repeat("名", 256) }), false},
		{"pl_spec_empty", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["spec"] = "" }), false},
		{"pl_spec_255", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["spec"] = strings.Repeat("s", 255) }), true},
		{"pl_spec_256", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["spec"] = strings.Repeat("s", 256) }), false},
		{"pl_name_newline_rejected", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["name"] = "a\nb" }), false},
		{"pl_spec_newline_rejected", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["spec"] = "a\nb" }), false},

		// product_id UUID
		{"pl_pid_short", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["product_id"] = "not-a-uuid" }), false},
		{"pl_pid_empty", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["product_id"] = "" }), false},

		// qty 0 / 1 / 1000000 / 1000001 / 非整数 / 字符串
		{"pl_qty_zero", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["qty"] = 0 }), false},
		{"pl_qty_one", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["qty"] = 1 }), true},
		{"pl_qty_max", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["qty"] = 1000000 }), true},
		{"pl_qty_over", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["qty"] = 1000001 }), false},
		{"pl_qty_fraction", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["qty"] = 3.5 }), false},
		{"pl_qty_string", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["qty"] = "3" }), false},

		// 十进制串形态：整数位 ≤10、小数位 ≤2
		{"pl_price_ok", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "9999999999.99" }), true},
		{"pl_price_11_int_digits", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "12345678901.00" }), false},
		{"pl_price_3_scale", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "12.345" }), false},
		{"pl_price_number_not_string", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = 12.5 }), false},
		{"pl_total_bad", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { m["total"] = "abc" }), false},
		{"pl_total_11_int_digits", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { m["total"] = "12345678901" }), false},

		// 无多余前导零（GC26 十进制字符串形态）："0" / "0.50" 合法，"00" / "007.5" / "037.50" 非法
		{"pl_price_zero_ok", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "0" }), true},
		{"pl_price_zero_frac_ok", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "0.50" }), true},
		{"pl_price_leading_zero", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "007.5" }), false},
		{"pl_price_double_zero", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { itemOf(m)["snapshot_price"] = "00.50" }), false},
		{"pl_total_leading_zero", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { m["total"] = "037.50" }), false},

		// currency_code 固定 USD、sent_at RFC3339
		{"pl_currency_eur", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { m["currency_code"] = "EUR" }), false},
		{"pl_currency_missing", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { delete(m, "currency_code") }), false},
		{"pl_sent_at_bad", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { m["sent_at"] = "26-11-2026" }), false},
		{"pl_sent_at_missing", model.KindProductList, "c1", productListPayload(t, func(m map[string]any) { delete(m, "sent_at") }), false},
		{"pl_not_object", model.KindProductList, "c1", text("a"), false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := InboundMessage{ConversationID: testConvID, ClientMsgID: c.cmid, Kind: c.kind, Payload: c.payload}
			_, err := validateInbound(in)
			if c.wantOK {
				require.NoError(t, err)
				return
			}
			require.Error(t, err, "不合规必须拒绝（不落库）")
			require.True(t, errors.Is(err, apperr.ErrInvalidParam), "须映射 40001，实得 %v", err)
		})
	}
}

// TestChatValidation_PayloadRoundTrip — N26 / N30：校验通过的载荷以 float64 承载整数量，
// 出站 json.Marshal 须还原 qty 的整数形态（不得变成 3.5 或字符串）。
func TestChatValidation_PayloadRoundTrip(t *testing.T) {
	in := InboundMessage{ClientMsgID: "c1", Kind: model.KindProductList, Payload: productListPayload(t, nil)}
	payload, err := validateInbound(in)
	require.NoError(t, err)
	out, err := json.Marshal(payload)
	require.NoError(t, err)
	require.Contains(t, string(out), `"qty":3`)
	require.NotContains(t, string(out), `"qty":3.`)

	textIn := InboundMessage{ClientMsgID: "c2", Kind: model.KindText, Payload: rawJSON(t, "你好\n世界")}
	tp, err := validateInbound(textIn)
	require.NoError(t, err)
	require.Equal(t, "你好\n世界", tp)
}

// chatSvc 组装一个用于 HandleSend 的 service 与替身。
func chatSvc(t *testing.T, st *fakeStore, pusher *fakePusher) *service {
	t.Helper()
	return New(Deps{
		Store: st, Dir: &fakeDir{}, Mailer: &fakeMailer{}, Pusher: pusher,
		Metrics: NewMetrics(prometheus.NewRegistry()),
		Now:     func() time.Time { return time.UnixMilli(1764115200000).UTC() },
	}).(*service)
}

func twoPartyConv() *model.Conversation {
	return &model.Conversation{
		ID: testConvID, CustomerID: testCustomer, SalesID: testSales,
		Participants: [2]model.Participant{
			{UserID: testCustomer, Role: jwtx.RoleCustomer},
			{UserID: testSales, Role: jwtx.RoleSales},
		},
		LastSeq: 5,
	}
}

// TestChatValidationAndIdempotency_Send — N28 / N31 / N42：
// 查重命中回既有 seq 且不取号不广播；并发撞唯一索引同样回既有 seq、不触碰缓存；
// 新写入成功后 Pusher 恰一次、目标 = 会话两方、帧为 chat_message。
func TestChatValidationAndIdempotency_Send(t *testing.T) {
	conv := twoPartyConv()
	in := InboundMessage{ConversationID: testConvID, ClientMsgID: "c1", Kind: model.KindText, Payload: rawJSON(t, "hi")}
	customer := ConnIdentity{UserID: testCustomer, Role: jwtx.RoleCustomer, SalesID: testSales}
	testChatSendPersistence(t, conv, in, customer)
	testChatSendDuplicates(t, conv, in, customer)
	testChatSendRecovery(t, conv, in, customer)
	testChatSendValidation(t, conv, in, customer)
}

func testChatSendPersistence(t *testing.T, conv *model.Conversation, in InboundMessage, customer ConnIdentity) {
	t.Run("new_message_persists_then_broadcasts", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		st := &fakeStore{
			getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil },
			nextSeqFn:         func(context.Context, string) (uint64, error) { return 6, nil },
		}
		pusher := &fakePusher{}
		s := chatSvc(t, st, pusher)
		ack, err := s.HandleSend(context.Background(), customer, in)
		require.NoError(t, err)
		require.Equal(t, SendAck{ClientMsgID: "c1", ConversationID: testConvID, Seq: 6}, ack)

		require.Len(t, st.insertedMessages, 1, "先落库")
		require.Equal(t, uint64(6), st.insertedMessages[0].Seq)
		require.Equal(t, testCustomer, st.insertedMessages[0].SenderID)
		require.Equal(t, "hi", st.insertedMessages[0].Payload)

		calls := pusher.snapshot()
		require.Len(t, calls, 1, "Pusher 恰一次")
		require.ElementsMatch(t, []string{testCustomer, testSales}, calls[0].targets, "目标 = 会话两方（含发送方其他连接，N11）")
		require.Equal(t, FrameChatMessage, calls[0].frame.FrameType)
		om, ok := calls[0].frame.Payload.(OutboundMessage)
		require.True(t, ok)
		require.Equal(t, uint64(6), om.Seq)
		require.Equal(t, testConvID, om.ConversationID)

		// N42 ②：缓存更新携发送方与新 seq。
		require.Len(t, st.touchCalls, 1)
		require.Equal(t, testConvID, st.touchCalls[0].convID)
		require.Equal(t, testCustomer, st.touchCalls[0].senderID)
		require.Equal(t, uint64(6), st.touchCalls[0].seq)
		require.Empty(t, obs.FilterLevelExact(zapcore.WarnLevel).All(), "成功路径不得有 WARN 噪声")
	})
}

func testChatSendDuplicates(t *testing.T, conv *model.Conversation, in InboundMessage, customer ConnIdentity) {
	t.Run("duplicate_client_msg_id_returns_existing_seq", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{
			getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil },
			findByClientMsgIDFn: func(context.Context, string, string) (*model.Message, error) {
				return &model.Message{ConversationID: testConvID, Seq: 4, ClientMsgID: "c1"}, nil
			},
		}
		pusher := &fakePusher{}
		s := chatSvc(t, st, pusher)
		ack, err := s.HandleSend(context.Background(), customer, in)
		require.NoError(t, err)
		require.Equal(t, uint64(4), ack.Seq, "回既有 seq")
		require.Zero(t, st.nextSeqCalls, "命中不取号")
		require.Empty(t, st.insertedMessages, "命中不落库")
		require.Empty(t, st.touchCalls, "命中不触碰缓存")
		require.Empty(t, pusher.snapshot(), "命中不广播")
	})

	t.Run("concurrent_duplicate_unique_index", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{
			getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil },
			nextSeqFn:         func(context.Context, string) (uint64, error) { return 7, nil },
			insertMessageFn:   func(context.Context, *model.Message) (bool, error) { return true, nil },
		}
		st.findByClientMsgIDFn = func(_ context.Context, _, _ string) (*model.Message, error) {
			// 首次查重未命中（取号前），撞索引后再查命中已入库行。
			if st.nextSeqCalls == 0 {
				return nil, store.ErrNotFound
			}
			return &model.Message{ConversationID: testConvID, Seq: 3, ClientMsgID: "c1"}, nil
		}
		pusher := &fakePusher{}
		s := chatSvc(t, st, pusher)
		ack, err := s.HandleSend(context.Background(), customer, in)
		require.NoError(t, err)
		require.Equal(t, uint64(3), ack.Seq, "回已入库的 seq，被占用的 7 成为空洞")
		require.Empty(t, st.touchCalls, "不得用未入库的竞争 payload 更新缓存")
		require.Empty(t, pusher.snapshot(), "不广播")
	})
}

func testChatSendRecovery(t *testing.T, conv *model.Conversation, in InboundMessage, customer ConnIdentity) {
	t.Run("touch_failure_only_warns", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		st := &fakeStore{
			getConversationFn:   func(context.Context, string) (*model.Conversation, error) { return conv, nil },
			nextSeqFn:           func(context.Context, string) (uint64, error) { return 6, nil },
			touchConversationFn: func(context.Context, string, *string, time.Time, string, uint64) error { return errBoom },
		}
		pusher := &fakePusher{}
		s := chatSvc(t, st, pusher)
		ack, err := s.HandleSend(context.Background(), customer, in)
		require.NoError(t, err, "缓存失败不回滚消息、不回收序号")
		require.Equal(t, uint64(6), ack.Seq)
		require.Len(t, pusher.snapshot(), 1, "仍须广播")
		warns := obs.FilterLevelExact(zapcore.WarnLevel).All()
		require.NotEmpty(t, warns)
		var found bool
		for _, w := range warns {
			if w.ContextMap()["conversation_id"] == testConvID {
				found = true
				require.Equal(t, uint64(6), w.ContextMap()["seq"], "WARN 须附被占用的 seq")
			}
		}
		require.True(t, found, "WARN 须附 conversation_id")
	})

	t.Run("push_failure_only_warns", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		st := &fakeStore{
			getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil },
			nextSeqFn:         func(context.Context, string) (uint64, error) { return 6, nil },
		}
		pusher := &fakePusher{pushFn: func([]string, OutboundFrame) error { return errBoom }}
		s := chatSvc(t, st, pusher)
		ack, err := s.HandleSend(context.Background(), customer, in)
		require.NoError(t, err, "推送失败不影响可达性（N31）")
		require.Equal(t, uint64(6), ack.Seq)
		require.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
	})
}

func testChatSendValidation(t *testing.T, conv *model.Conversation, in InboundMessage, customer ConnIdentity) {
	t.Run("customer_omits_conversation_id_creates_lazily", func(t *testing.T) {
		testutil.ObserverLogger(t)
		var created [][2]string
		st := &fakeStore{
			getOrCreateConvFn: func(_ context.Context, c, s string) (*model.Conversation, bool, error) {
				created = append(created, [2]string{c, s})
				return conv, true, nil
			},
			nextSeqFn: func(context.Context, string) (uint64, error) { return 1, nil },
		}
		s := chatSvc(t, st, &fakePusher{})
		ack, err := s.HandleSend(context.Background(), customer,
			InboundMessage{ClientMsgID: "c1", Kind: model.KindText, Payload: rawJSON(t, "hi")})
		require.NoError(t, err)
		require.Equal(t, testConvID, ack.ConversationID)
		require.Equal(t, [][2]string{{testCustomer, testSales}}, created, "省略即惰性创建本人唯一会话")
	})

	t.Run("sales_must_supply_conversation_id", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{}
		s := chatSvc(t, st, &fakePusher{})
		sales := ConnIdentity{UserID: testSales, Role: jwtx.RoleSales}
		_, err := s.HandleSend(context.Background(), sales,
			InboundMessage{ClientMsgID: "c1", Kind: model.KindText, Payload: rawJSON(t, "hi")})
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})

	t.Run("non_participant_forbidden", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }}
		s := chatSvc(t, st, &fakePusher{})
		outsider := ConnIdentity{UserID: "99999999-9999-4999-8999-999999999999", Role: jwtx.RoleSales}
		_, err := s.HandleSend(context.Background(), outsider, in)
		require.ErrorIs(t, err, apperr.ErrForbidden, "GC8 归属校验")
		require.Empty(t, st.insertedMessages)
	})

	t.Run("conversation_not_found", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{}
		s := chatSvc(t, st, &fakePusher{})
		_, err := s.HandleSend(context.Background(), customer, in)
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("supplier_cannot_send", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }}
		s := chatSvc(t, st, &fakePusher{})
		_, err := s.HandleSend(context.Background(), ConnIdentity{UserID: testCustomer, Role: jwtx.RoleSupplier}, in)
		require.ErrorIs(t, err, apperr.ErrForbidden)
	})

	t.Run("invalid_frame_not_persisted", func(t *testing.T) {
		testutil.ObserverLogger(t)
		st := &fakeStore{getConversationFn: func(context.Context, string) (*model.Conversation, error) { return conv, nil }}
		pusher := &fakePusher{}
		s := chatSvc(t, st, pusher)
		_, err := s.HandleSend(context.Background(), customer,
			InboundMessage{ConversationID: testConvID, ClientMsgID: "c1", Kind: model.KindText, Payload: rawJSON(t, "")})
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
		require.Empty(t, st.insertedMessages, "不合规不落库")
		require.Zero(t, st.nextSeqCalls)
		require.Empty(t, pusher.snapshot())
	})
}

// TestChatValidation_Summary — N43：会话摘要 ≤120 字符；product_list 给中性摘要。
func TestChatValidation_Summary(t *testing.T) {
	long := strings.Repeat("字", 500)
	got := messageSummary(model.KindText, long)
	require.NotNil(t, got)
	require.LessOrEqual(t, len([]rune(*got)), model.MaxSummaryRunes)
	require.Equal(t, "hi", *messageSummary(model.KindText, "hi"))
	pl := messageSummary(model.KindProductList, map[string]any{"items": []any{1, 2, 3}})
	require.NotNil(t, pl)
	require.LessOrEqual(t, len([]rune(*pl)), model.MaxSummaryRunes)
	require.Nil(t, messageSummary(model.KindText, nil))
}
