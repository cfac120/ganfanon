package model

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// decodeDoc 以生产同款设置解码：cmd 装配 options.BSONOptions{DefaultDocumentM: true}，
// 使 `Payload any` 落为 bson.M 而非 bson.D——否则 json.Marshal 会输出 [{Key,Value}]
// 数组、破坏 N44 的 chat_message 帧形状（N26 / N30）。
func decodeDoc(t *testing.T, raw []byte, out any) {
	t.Helper()
	dec := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(raw)))
	dec.DefaultDocumentM()
	if err := dec.Decode(out); err != nil {
		t.Fatalf("bson decode: %v", err)
	}
}

// docKeys 返回 BSON 文档的键名顺序，用于把 struct 的 bson 标签锁死到需求字段名。
func docKeys(t *testing.T, v any) []string {
	t.Helper()
	raw, err := bson.Marshal(v)
	if err != nil {
		t.Fatalf("bson marshal: %v", err)
	}
	elems, err := bson.Raw(raw).Elements()
	if err != nil {
		t.Fatalf("bson elements: %v", err)
	}
	keys := make([]string, 0, len(elems))
	for _, e := range elems {
		k, err := e.KeyErr()
		if err != nil {
			t.Fatalf("bson key: %v", err)
		}
		keys = append(keys, k)
	}
	return keys
}

func assertKeys(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("bson keys =\n  %v\nwant\n  %v", got, want)
	}
}

// TestMessage_BSONKeys — N26：messages 7 字段 + _id，键名逐个等于需求字段名。
func TestMessage_BSONKeys(t *testing.T) {
	m := Message{
		ID:             bson.NewObjectID(),
		ConversationID: "conv-1",
		Seq:            7,
		Kind:           KindText,
		Payload:        "hello",
		ClientMsgID:    "cmid-1",
		SenderID:       "user-1",
		SentAt:         time.UnixMilli(1764115200000).UTC(),
	}
	assertKeys(t, docKeys(t, m), []string{
		"_id", "conversation_id", "seq", "kind", "payload",
		"client_msg_id", "sender_id", "sent_at",
	})
}

// TestMessage_PayloadRoundTrip — N26 / N30：text 为正文串、product_list 为子文档；
// 入站 json.Unmarshal（不启用 UseNumber，qty 以 float64 承载）→ BSON → 出站 json.Marshal
// 须还原 qty 的整数形态（不得变成 3.0 或字符串）。
func TestMessage_PayloadRoundTrip(t *testing.T) {
	const productJSON = `{"items":[{"product_id":"0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0",` +
		`"name":"陶瓷餐盘 × 10","spec":"26cm 白瓷","qty":3,"snapshot_price":"12.50"}],` +
		`"total":"37.50","currency_code":"USD","sent_at":"2026-11-26T00:00:00Z"}`

	cases := []struct {
		name    string
		kind    string
		payload string // text 形态为 JSON 串字面量，product_list 为 JSON 对象
	}{
		{"text", KindText, `"第一行\n第二行 中文 ×"`},
		{"product_list", KindProductList, productJSON},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var in any
			if err := json.Unmarshal([]byte(c.payload), &in); err != nil {
				t.Fatalf("json unmarshal: %v", err)
			}
			m := Message{
				ID: bson.NewObjectID(), ConversationID: "conv-1", Seq: 1,
				Kind: c.kind, Payload: in, ClientMsgID: "cmid-1", SenderID: "user-1",
				SentAt: time.UnixMilli(1764115200000).UTC(),
			}
			raw, err := bson.Marshal(m)
			if err != nil {
				t.Fatalf("bson marshal: %v", err)
			}
			var got Message
			decodeDoc(t, raw, &got)

			if got.Kind != c.kind || got.ConversationID != m.ConversationID ||
				got.Seq != m.Seq || got.ClientMsgID != m.ClientMsgID || got.SenderID != m.SenderID {
				t.Errorf("scalar fields lost: %+v", got)
			}
			if !got.SentAt.Equal(m.SentAt) {
				t.Errorf("sent_at = %v, want %v", got.SentAt, m.SentAt)
			}
			if got.ID != m.ID {
				t.Errorf("_id = %v, want %v", got.ID, m.ID)
			}
			outJSON, err := json.Marshal(got.Payload)
			if err != nil {
				t.Fatalf("json marshal payload: %v", err)
			}
			var wantAny, gotAny any
			if err := json.Unmarshal([]byte(c.payload), &wantAny); err != nil {
				t.Fatalf("re-unmarshal want: %v", err)
			}
			if err := json.Unmarshal(outJSON, &gotAny); err != nil {
				t.Fatalf("payload not a JSON value: %s (%v)", outJSON, err)
			}
			if !reflect.DeepEqual(gotAny, wantAny) {
				t.Errorf("payload JSON roundtrip =\n  %s\nwant\n  %s", outJSON, c.payload)
			}
			if c.kind == KindProductList {
				doc, ok := got.Payload.(bson.M)
				if !ok {
					t.Fatalf("product_list payload type = %T, want bson.M", got.Payload)
				}
				items, ok := doc["items"].(bson.A)
				if !ok || len(items) != 1 {
					t.Fatalf("items = %#v, want bson.A of 1", doc["items"])
				}
				item := items[0].(bson.M)
				if qty, ok := item["qty"].(float64); !ok || qty != 3 {
					t.Errorf("qty = %#v, want float64(3)", item["qty"])
				}
				if !bytes.Contains(outJSON, []byte(`"qty":3`)) {
					t.Errorf("qty not integer form in JSON: %s", outJSON)
				}
			}
		})
	}
}

// TestNotification_BSONKeys — N32：notifications 12 字段 + _id（ObjectId，GC27 例外）。
func TestNotification_BSONKeys(t *testing.T) {
	refID, lang := "order-1", "en"
	n := Notification{
		ID: bson.NewObjectID(), UserID: "u1", Type: NtfDepositPaid,
		Title: "t", Body: "b", Read: false, EventID: "e1", TargetUserID: "u1",
		RefType: RefTypeOrder, RefID: &refID, Language: &lang,
		EmailStatus: EmailPending, CreatedAt: time.UnixMilli(1764115200000).UTC(),
	}
	assertKeys(t, docKeys(t, n), []string{
		"_id", "user_id", "type", "title", "body", "read", "event_id",
		"target_user_id", "ref_type", "ref_id", "language", "email_status", "created_at",
	})
}

// TestNotification_NullablePointers — N32：ref_id / language 可为 NULL，
// 往返后 nil 仍为 nil（不得被解码成空串，否则前端回链与语言备查失真）。
func TestNotification_NullablePointers(t *testing.T) {
	refID, lang := "order-1", "zh"
	cases := []struct {
		name        string
		refID, lang *string
		wantNilRef  bool
		wantNilLang bool
	}{
		{"both_nil", nil, nil, true, true},
		{"both_set", &refID, &lang, false, false},
		{"ref_only", &refID, nil, false, true},
		{"lang_only", nil, &lang, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := Notification{
				ID: bson.NewObjectID(), UserID: "u1", Type: NtfDepositPaid,
				RefType: RefTypeOrder, RefID: c.refID, Language: c.lang,
				EmailStatus: EmailNone, CreatedAt: time.UnixMilli(1764115200000).UTC(),
			}
			raw, err := bson.Marshal(n)
			if err != nil {
				t.Fatalf("bson marshal: %v", err)
			}
			var got Notification
			decodeDoc(t, raw, &got)
			if (got.RefID == nil) != c.wantNilRef {
				t.Errorf("ref_id nil = %v, want %v", got.RefID == nil, c.wantNilRef)
			}
			if (got.Language == nil) != c.wantNilLang {
				t.Errorf("language nil = %v, want %v", got.Language == nil, c.wantNilLang)
			}
			if c.refID != nil && (got.RefID == nil || *got.RefID != *c.refID) {
				t.Errorf("ref_id = %v, want %q", got.RefID, *c.refID)
			}
			if c.lang != nil && (got.Language == nil || *got.Language != *c.lang) {
				t.Errorf("language = %v, want %q", got.Language, *c.lang)
			}
		})
	}
}

// TestConversation_BSONKeys — N42：conversations 的 _id 即 conversation_id（UUIDv4，GC27）；
// participants 为定长 2 的子文档数组，子文档三字段。
func TestConversation_BSONKeys(t *testing.T) {
	summary := "hello"
	at := time.UnixMilli(1764115200000).UTC()
	c := Conversation{
		ID: "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0", CustomerID: "cust-1", SalesID: "sales-1",
		Participants: [2]Participant{
			{UserID: "cust-1", Role: "customer", LastReadSeq: 0},
			{UserID: "sales-1", Role: "sales", LastReadSeq: 4},
		},
		LastSeq: 9, LastMessage: &summary, LastMessageAt: &at,
		CreatedAt: time.UnixMilli(1764115200000).UTC(),
	}
	assertKeys(t, docKeys(t, c), []string{
		"_id", "customer_id", "sales_id", "participants", "last_seq",
		"last_message", "last_message_at", "created_at",
	})
	assertKeys(t, docKeys(t, c.Participants[0]), []string{"user_id", "role", "last_read_seq"})

	raw, err := bson.Marshal(c)
	if err != nil {
		t.Fatalf("bson marshal: %v", err)
	}
	var got Conversation
	decodeDoc(t, raw, &got)
	if !reflect.DeepEqual(got.Participants, c.Participants) {
		t.Errorf("participants = %+v, want %+v", got.Participants, c.Participants)
	}
	if got.ID != c.ID || got.CustomerID != c.CustomerID || got.SalesID != c.SalesID || got.LastSeq != c.LastSeq {
		t.Errorf("scalar fields lost: %+v", got)
	}
	if got.LastMessage == nil || *got.LastMessage != summary {
		t.Errorf("last_message = %v, want %q", got.LastMessage, summary)
	}
	if got.LastMessageAt == nil || !got.LastMessageAt.Equal(at) {
		t.Errorf("last_message_at = %v, want %v", got.LastMessageAt, at)
	}
}

// TestConversation_NullableCache — N42 / N39：TTL 清空消息后 last_message /
// last_message_at 为 NULL，会话仍可见；nil 往返不得变零值时间。
func TestConversation_NullableCache(t *testing.T) {
	c := Conversation{
		ID: "conv-1", CustomerID: "cust-1", SalesID: "sales-1",
		Participants: [2]Participant{
			{UserID: "cust-1", Role: "customer"}, {UserID: "sales-1", Role: "sales"},
		},
		CreatedAt: time.UnixMilli(1764115200000).UTC(),
	}
	raw, err := bson.Marshal(c)
	if err != nil {
		t.Fatalf("bson marshal: %v", err)
	}
	var got Conversation
	decodeDoc(t, raw, &got)
	if got.LastMessage != nil || got.LastMessageAt != nil {
		t.Errorf("nullable cache = %v / %v, want nil / nil", got.LastMessage, got.LastMessageAt)
	}
}

// TestConsumption_BSONKeys — N37：processed_events 以 event_id 为键（_id ObjectId）；
// consumer_dead_letter 以应用层 UUID v4 为 _id；payload / trace_context 落为**子文档**
// （OR20 ④「payload JSON」「trace_context JSON」的 MongoDB 等效形态），解码后仍为 bson.M。
func TestConsumption_BSONKeys(t *testing.T) {
	pe := ProcessedEvent{
		ID: bson.NewObjectID(), EventID: "e1", EventType: "order.deposit.paid",
		ProcessedAt: time.UnixMilli(1764115200000).UTC(),
	}
	assertKeys(t, docKeys(t, pe), []string{"_id", "event_id", "event_type", "processed_at"})

	errMsg := "boom"
	dl := DeadLetter{
		ID: "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0", EventID: "e1", EventType: "order.bl.generated",
		Topic: "topic-from-env", ConsumerGroup: "notify-svc-order",
		Payload:      bson.M{"event_id": "e1", "qty": int32(3), "nested": bson.M{"tags": bson.A{"a", "b"}}},
		ErrorMessage: &errMsg,
		TraceContext: bson.M{"traceparent": "00-abc-def-01"},
		RetryCount:   5,
		CreatedAt:    time.UnixMilli(1764115200000).UTC(),
	}
	assertKeys(t, docKeys(t, dl), []string{
		"_id", "event_id", "event_type", "topic", "consumer_group", "payload",
		"error_message", "trace_context", "retry_count", "created_at",
	})

	raw, err := bson.Marshal(dl)
	if err != nil {
		t.Fatalf("bson marshal: %v", err)
	}
	// 两个 JSON 列的 BSON 类型必须是 embedded document（0x03），不是 string / binary。
	for _, key := range []string{"payload", "trace_context"} {
		if got := bson.Raw(raw).Lookup(key).Type; got != bson.TypeEmbeddedDocument {
			t.Errorf("%s BSON type = 0x%02x, want embedded document (0x03)", key, byte(got))
		}
	}
	var got DeadLetter
	decodeDoc(t, raw, &got)
	if !reflect.DeepEqual(got, dl) {
		t.Errorf("dead letter roundtrip =\n  %+v\nwant\n  %+v", got, dl)
	}
}

// TestDeadLetter_LegacyTextRowsStillDecode — 2026-11-26 之前 payload / trace_context 落的是
// 文本串、无链路时 trace_context 落空串：新模型必须照常解码（由 service 归一为 JSON 值），
// 存量死信行不得因列形态升级而读不出来。
func TestDeadLetter_LegacyTextRowsStillDecode(t *testing.T) {
	for _, c := range []struct {
		name string
		doc  bson.M
	}{
		{"legacy_text", bson.M{"_id": "id-1", "payload": `{"event_id":"e1"}`, "trace_context": "00-abc-def-01"}},
		{"legacy_null_trace", bson.M{"_id": "id-2", "payload": bson.M{"event_id": "e2"}, "trace_context": nil}},
		{"legacy_empty_trace", bson.M{"_id": "id-3", "payload": bson.M{"event_id": "e3"}, "trace_context": ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw, err := bson.Marshal(c.doc)
			if err != nil {
				t.Fatalf("bson marshal: %v", err)
			}
			var got DeadLetter
			decodeDoc(t, raw, &got)
			if !reflect.DeepEqual(got.Payload, c.doc["payload"]) {
				t.Errorf("payload = %#v, want %#v", got.Payload, c.doc["payload"])
			}
			if !reflect.DeepEqual(got.TraceContext, c.doc["trace_context"]) {
				t.Errorf("trace_context = %#v, want %#v", got.TraceContext, c.doc["trace_context"])
			}
		})
	}
}

// TestDeadLetter_NullableErrorMessage — N37：error_message 可空，nil 往返保持 nil。
func TestDeadLetter_NullableErrorMessage(t *testing.T) {
	dl := DeadLetter{ID: "id-1", EventID: "e1", EventType: "x", Payload: bson.M{"event_id": "e1"},
		CreatedAt: time.UnixMilli(1764115200000).UTC()}
	raw, err := bson.Marshal(dl)
	if err != nil {
		t.Fatalf("bson marshal: %v", err)
	}
	var got DeadLetter
	decodeDoc(t, raw, &got)
	if got.ErrorMessage != nil {
		t.Errorf("error_message = %v, want nil", got.ErrorMessage)
	}
}
