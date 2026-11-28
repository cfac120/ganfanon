package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// fakeLister 是 indexLister 的测试替身：按集合返回键模式，并记录调用。
type fakeLister struct {
	byColl map[string][]IndexSpec
	err    error
	calls  []string
}

func (f *fakeLister) List(_ context.Context, coll string) ([]IndexSpec, error) {
	f.calls = append(f.calls, coll)
	if f.err != nil {
		return nil, f.err
	}
	return f.byColl[coll], nil
}

// manifestLister 构造与清单一致的假 lister，并额外带上真实 MongoDB 必有的 _id_
// 索引——清单不含它，自检必须容忍「多余索引」，否则每个集合都会误报漂移。
func manifestLister() *fakeLister {
	f := &fakeLister{byColl: map[string][]IndexSpec{}}
	for _, s := range model.IndexManifest() {
		f.byColl[s.Collection] = append(f.byColl[s.Collection], s)
	}
	for coll := range f.byColl {
		f.byColl[coll] = append(f.byColl[coll], IndexSpec{
			Collection: coll, Keys: bson.D{{Key: "_id", Value: int32(1)}},
		})
	}
	return f
}

// mutate 返回清单中第 i 条的副本修改器（保持其余条目不变）。
func mutate(f *fakeLister, i int, fn func(*IndexSpec)) *fakeLister {
	target := model.IndexManifest()[i]
	out := &fakeLister{byColl: map[string][]IndexSpec{}}
	for coll, specs := range f.byColl {
		for _, s := range specs {
			if s.Collection == target.Collection && sameKeys(s.Keys, target.Keys) &&
				s.Unique == target.Unique && sameTTL(s.ExpireAfterSeconds, target.ExpireAfterSeconds) {
				fn(&s)
			}
			out.byColl[coll] = append(out.byColl[coll], s)
		}
	}
	return out
}

// TestVerifyIndexes_OK — N17：键模式逐项一致 → nil；五个集合各读一次 listIndexes。
func TestVerifyIndexes_OK(t *testing.T) {
	f := manifestLister()
	if err := VerifyIndexes(context.Background(), f); err != nil {
		t.Fatalf("VerifyIndexes on matching manifest: %v", err)
	}
	if len(f.calls) != 5 {
		t.Errorf("listed %d collections (%v), want 5", len(f.calls), f.calls)
	}
}

// TestVerifyIndexes_Missing — N17：任一索引缺失即启动失败，error 须含集合与键。
func TestVerifyIndexes_Missing(t *testing.T) {
	base := manifestLister()
	f := &fakeLister{byColl: map[string][]IndexSpec{}}
	for coll, specs := range base.byColl {
		for _, s := range specs {
			if s.Collection == model.CollMessages && s.Keys[0].Key == "conversation_id" && len(s.Keys) == 2 && s.Keys[1].Key == "seq" {
				continue // 删掉 {conversation_id, seq}
			}
			f.byColl[coll] = append(f.byColl[coll], s)
		}
	}
	err := VerifyIndexes(context.Background(), f)
	if err == nil {
		t.Fatal("missing index not detected")
	}
	if !strings.Contains(err.Error(), "messages") || !strings.Contains(err.Error(), "conversation_id") {
		t.Errorf("error %q must name collection and key", err)
	}
}

// TestVerifyIndexes_Drift — N17：方向翻转 / 去 unique / 改 TTL / 加 TTL / 多余键
// 都属键模式漂移，必须报错（漏检会让 inbox 幂等与游标排序静默失效）。
func TestVerifyIndexes_Drift(t *testing.T) {
	manifest := model.IndexManifest()
	// 按「集合 + 完整键名序列」定位下标：只按首键会选错条目
	// （notifications 有三个以 user_id 开头的索引），使变异成为空操作而假绿。
	idxOf := func(coll string, keys ...string) int {
		for i, s := range manifest {
			if s.Collection != coll || len(s.Keys) != len(keys) {
				continue
			}
			match := true
			for j, k := range keys {
				if s.Keys[j].Key != k {
					match = false
					break
				}
			}
			if match {
				return i
			}
		}
		t.Fatalf("manifest entry not found: %s %v", coll, keys)
		return -1
	}

	cases := []struct {
		name string
		at   int
		fn   func(*IndexSpec)
		want string
	}{
		{
			name: "direction_flipped",
			at:   idxOf(model.CollNotifications, "user_id", "created_at", "_id"),
			fn:   func(s *IndexSpec) { s.Keys[1].Value = int32(1) }, // created_at:-1 → 1
			want: "notifications",
		},
		{
			name: "unique_lost",
			at:   idxOf(model.CollNotifications, "event_id", "target_user_id"),
			fn:   func(s *IndexSpec) { s.Unique = false },
			want: "notifications",
		},
		{
			name: "ttl_changed",
			at:   idxOf(model.CollMessages, "sent_at"),
			fn:   func(s *IndexSpec) { s.ExpireAfterSeconds = new(int32(604800)) },
			want: "messages",
		},
		{
			name: "ttl_removed",
			at:   idxOf(model.CollProcessedEvents, "processed_at"),
			fn:   func(s *IndexSpec) { s.ExpireAfterSeconds = nil },
			want: "processed_events",
		},
		{
			name: "ttl_added_to_conversations",
			at:   idxOf(model.CollConversations, "customer_id"),
			fn:   func(s *IndexSpec) { s.ExpireAfterSeconds = new(int32(15552000)) },
			want: "conversations",
		},
		{
			name: "extra_key_in_pattern",
			at:   idxOf(model.CollMessages, "conversation_id", "seq"),
			fn: func(s *IndexSpec) {
				s.Keys = append(s.Keys, bson.E{Key: "sender_id", Value: int32(1)})
			},
			want: "messages",
		},
		{
			name: "key_order_swapped",
			at:   idxOf(model.CollConsumerDeadLetter, "consumer_group", "created_at"),
			fn:   func(s *IndexSpec) { s.Keys[0], s.Keys[1] = s.Keys[1], s.Keys[0] },
			want: "consumer_dead_letter",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := mutate(manifestLister(), c.at, c.fn)
			err := VerifyIndexes(context.Background(), f)
			if err == nil {
				t.Fatalf("drift %s not detected", c.name)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q must name collection %q", err, c.want)
			}
		})
	}
}

// TestVerifyIndexes_NumericDirectionTolerance — MongoDB 回读的方向可能是
// int32 / int64 / double，语义同为 ±1；不得因数值类型不同误报漂移。
func TestVerifyIndexes_NumericDirectionTolerance(t *testing.T) {
	for _, dir := range []any{int32(1), int64(1), float64(1), int(1)} {
		f := manifestLister()
		specs := f.byColl[model.CollMessages]
		for i := range specs {
			if specs[i].Keys[0].Key == "conversation_id" && len(specs[i].Keys) == 2 && specs[i].Keys[1].Key == "seq" {
				specs[i].Keys = bson.D{
					{Key: "conversation_id", Value: dir}, {Key: "seq", Value: dir},
				}
			}
		}
		if err := VerifyIndexes(context.Background(), f); err != nil {
			t.Errorf("direction type %T rejected: %v", dir, err)
		}
	}
}

// TestVerifyIndexes_ListerError — listIndexes 本身失败须上抛（不得当作「无索引」静默通过）。
func TestVerifyIndexes_ListerError(t *testing.T) {
	f := manifestLister()
	f.err = errors.New("mongo down")
	err := VerifyIndexes(context.Background(), f)
	if err == nil {
		t.Fatal("lister error swallowed")
	}
	if !errors.Is(err, f.err) {
		t.Errorf("error %v does not wrap the lister error", err)
	}
}

// TestVerifyIndexes_EmptyCollection — 集合完全无索引（外部托管库未跑初始化 Job）
// 必须报错，不得带病就绪（N17）。
func TestVerifyIndexes_EmptyCollection(t *testing.T) {
	f := &fakeLister{byColl: map[string][]IndexSpec{}}
	if err := VerifyIndexes(context.Background(), f); err == nil {
		t.Fatal("empty database accepted; N17 requires fail-fast")
	}
}
