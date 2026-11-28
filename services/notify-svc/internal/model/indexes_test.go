package model

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestIndexManifest — N17：清单恰 15 条，逐项镜像 scripts/init-mongo.js 的键模式
// （含排序方向、unique、expireAfterSeconds）。方向翻转 / 去 unique / 改 TTL 都属漂移，
// 会让 inbox 幂等与游标排序静默失效，故逐字段锁死而非只数字段集。
func TestIndexManifest(t *testing.T) {
	want := []IndexSpec{
		// messages 3 条
		{Collection: "messages", Keys: bson.D{{Key: "conversation_id", Value: int32(1)}, {Key: "seq", Value: int32(1)}}},
		{Collection: "messages", Keys: bson.D{{Key: "conversation_id", Value: int32(1)}, {Key: "client_msg_id", Value: int32(1)}}, Unique: true},
		{Collection: "messages", Keys: bson.D{{Key: "sent_at", Value: int32(1)}}, ExpireAfterSeconds: new(int32(15552000))},
		// notifications 5 条
		{Collection: "notifications", Keys: bson.D{{Key: "user_id", Value: int32(1)}, {Key: "read", Value: int32(1)}, {Key: "created_at", Value: int32(-1)}}},
		{Collection: "notifications", Keys: bson.D{{Key: "user_id", Value: int32(1)}, {Key: "created_at", Value: int32(-1)}, {Key: "_id", Value: int32(1)}}},
		{Collection: "notifications", Keys: bson.D{{Key: "user_id", Value: int32(1)}, {Key: "type", Value: int32(1)}, {Key: "created_at", Value: int32(-1)}}},
		{Collection: "notifications", Keys: bson.D{{Key: "event_id", Value: int32(1)}, {Key: "target_user_id", Value: int32(1)}}, Unique: true},
		{Collection: "notifications", Keys: bson.D{{Key: "created_at", Value: int32(1)}}, ExpireAfterSeconds: new(int32(15552000))},
		// conversations 2 条（不设 TTL）
		{Collection: "conversations", Keys: bson.D{{Key: "customer_id", Value: int32(1)}}, Unique: true},
		{Collection: "conversations", Keys: bson.D{{Key: "participants.user_id", Value: int32(1)}, {Key: "last_message_at", Value: int32(-1)}}},
		// processed_events 2 条（TTL 7 天，与 180 天分列）
		{Collection: "processed_events", Keys: bson.D{{Key: "event_id", Value: int32(1)}}, Unique: true},
		{Collection: "processed_events", Keys: bson.D{{Key: "processed_at", Value: int32(1)}}, ExpireAfterSeconds: new(int32(604800))},
		// consumer_dead_letter 3 条
		{Collection: "consumer_dead_letter", Keys: bson.D{{Key: "event_id", Value: int32(1)}}, Unique: true},
		{Collection: "consumer_dead_letter", Keys: bson.D{{Key: "created_at", Value: int32(1)}}},
		{Collection: "consumer_dead_letter", Keys: bson.D{{Key: "consumer_group", Value: int32(1)}, {Key: "created_at", Value: int32(1)}}},
	}

	got := IndexManifest()
	if len(got) != 15 {
		t.Fatalf("len(IndexManifest()) = %d, want 15", len(got))
	}
	if len(got) != len(want) {
		t.Fatalf("manifest length %d != expected table %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Collection != w.Collection {
			t.Errorf("[%d] collection = %q, want %q", i, g.Collection, w.Collection)
		}
		if len(g.Keys) != len(w.Keys) {
			t.Errorf("[%d] %s keys = %v, want %v", i, g.Collection, g.Keys, w.Keys)
			continue
		}
		for j, wk := range w.Keys {
			gk := g.Keys[j]
			if gk.Key != wk.Key {
				t.Errorf("[%d] %s key[%d] = %q, want %q", i, g.Collection, j, gk.Key, wk.Key)
			}
			if gk.Value != wk.Value {
				t.Errorf("[%d] %s key %q direction = %v, want %v", i, g.Collection, wk.Key, gk.Value, wk.Value)
			}
		}
		if g.Unique != w.Unique {
			t.Errorf("[%d] %s %v unique = %v, want %v", i, g.Collection, w.Keys, g.Unique, w.Unique)
		}
		switch {
		case w.ExpireAfterSeconds == nil && g.ExpireAfterSeconds != nil:
			t.Errorf("[%d] %s %v unexpected TTL %d", i, g.Collection, w.Keys, *g.ExpireAfterSeconds)
		case w.ExpireAfterSeconds != nil && g.ExpireAfterSeconds == nil:
			t.Errorf("[%d] %s %v missing TTL %d", i, g.Collection, w.Keys, *w.ExpireAfterSeconds)
		case w.ExpireAfterSeconds != nil && *g.ExpireAfterSeconds != *w.ExpireAfterSeconds:
			t.Errorf("[%d] %s %v TTL = %d, want %d", i, g.Collection, w.Keys, *g.ExpireAfterSeconds, *w.ExpireAfterSeconds)
		}
	}
}

// TestIndexManifest_PerCollectionCountAndNoConversationTTL — N17 的分布：messages 3 /
// notifications 5 / conversations 2 / processed_events 2 / consumer_dead_letter 3；
// conversations 不得有 TTL。
func TestIndexManifest_PerCollectionCountAndNoConversationTTL(t *testing.T) {
	wantCount := map[string]int{
		"messages": 3, "notifications": 5, "conversations": 2,
		"processed_events": 2, "consumer_dead_letter": 3,
	}
	gotCount := map[string]int{}
	for _, s := range IndexManifest() {
		gotCount[s.Collection]++
		if s.Collection == "conversations" && s.ExpireAfterSeconds != nil {
			t.Errorf("conversations must not carry a TTL index (N17 / N42): %v", s.Keys)
		}
	}
	for coll, n := range wantCount {
		if gotCount[coll] != n {
			t.Errorf("%s index count = %d, want %d", coll, gotCount[coll], n)
		}
	}
	if len(gotCount) != len(wantCount) {
		t.Errorf("collections = %v, want exactly %v", gotCount, wantCount)
	}
}

// TestIndexManifest_UniqueKeys — N17 / N32 / N37：四个唯一索引是幂等与一客一会话的判据，
// 漏掉 unique 会让 Kafka 重复消费产生重复行、并发建会话产生多行。
func TestIndexManifest_UniqueKeys(t *testing.T) {
	want := map[string]string{
		"messages":             "conversation_id,client_msg_id",
		"notifications":        "event_id,target_user_id",
		"conversations":        "customer_id",
		"processed_events":     "event_id",
		"consumer_dead_letter": "event_id",
	}
	got := map[string]string{}
	for _, s := range IndexManifest() {
		if !s.Unique {
			continue
		}
		keys := ""
		for i, k := range s.Keys {
			if i > 0 {
				keys += ","
			}
			keys += k.Key
		}
		if prev, dup := got[s.Collection]; dup {
			t.Errorf("%s has more than one unique index: %q and %q", s.Collection, prev, keys)
		}
		got[s.Collection] = keys
	}
	for coll, keys := range want {
		if got[coll] != keys {
			t.Errorf("%s unique index = %q, want %q", coll, got[coll], keys)
		}
	}
}
