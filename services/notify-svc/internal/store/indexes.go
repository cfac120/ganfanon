package store

import (
	"context"
	"fmt"
	"math"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// IndexSpec 复用 model 的键模式类型（单一事实源，避免两处定义漂移）。
type IndexSpec = model.IndexSpec

// indexLister 是启动自检的窄接口：只要求「按集合列出实际索引」。
// 生产实现包装 MongoDB listIndexes，测试注入假实现以覆盖四类漂移。
type indexLister interface {
	List(ctx context.Context, coll string) ([]IndexSpec, error)
}

// VerifyIndexes 对照 model.IndexManifest() 逐集合比对实际索引（N17 启动自检）。
//
// 任一清单条目缺失、键模式（含方向与键序）不符、unique 或 TTL 不一致 → 返回 error，
// 由 cmd fail-fast：不得惰性创建、不得带病就绪。清单外的索引（如 MongoDB 自带的
// _id_）一律容忍——否则每个集合都会误报漂移。
func VerifyIndexes(ctx context.Context, l indexLister) error {
	manifest := model.IndexManifest()
	byColl := make(map[string][]IndexSpec, 5)
	order := make([]string, 0, 5)
	for _, s := range manifest {
		if _, seen := byColl[s.Collection]; !seen {
			order = append(order, s.Collection)
		}
		byColl[s.Collection] = append(byColl[s.Collection], s)
	}

	var drift []string
	for _, coll := range order {
		actual, err := l.List(ctx, coll)
		if err != nil {
			return fmt.Errorf("store: list indexes on %s: %w", coll, err)
		}
		for _, want := range byColl[coll] {
			drift = append(drift, indexDriftFor(coll, want, actual)...)
		}
	}
	if len(drift) > 0 {
		return fmt.Errorf("store: index manifest drift (N17): %s", strings.Join(drift, "; "))
	}
	return nil
}

// indexDriftFor 比对单个期望索引与某集合的实际索引：键模式不符即算缺失，
// 命中后 unique / TTL 各自记一条漂移；返回该期望索引的漂移描述列表。
func indexDriftFor(coll string, want IndexSpec, actual []IndexSpec) []string {
	matched := false
	var drift []string
	for _, got := range actual {
		if !sameKeys(got.Keys, want.Keys) {
			continue
		}
		matched = true
		if got.Unique != want.Unique {
			drift = append(drift, fmt.Sprintf("%s %v: unique=%v, want %v", coll, want.Keys, got.Unique, want.Unique))
		}
		if !sameTTL(got.ExpireAfterSeconds, want.ExpireAfterSeconds) {
			drift = append(drift, fmt.Sprintf("%s %v: expireAfterSeconds=%s, want %s",
				coll, want.Keys, ttlText(got.ExpireAfterSeconds), ttlText(want.ExpireAfterSeconds)))
		}
		break
	}
	if !matched {
		drift = append(drift, fmt.Sprintf("%s: missing index %v", coll, want.Keys))
	}
	return drift
}

// sameKeys 比对有序键模式；方向按数值语义比较（MongoDB 回读可能是 int32/int64/double）。
func sameKeys(a, b bson.D) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key {
			return false
		}
		av, aok := indexNumber(a[i].Value)
		bv, bok := indexNumber(b[i].Value)
		if !aok || !bok || av != bv {
			return false
		}
	}
	return true
}

// indexNumber 把索引键方向 / TTL 的 BSON 数值归一为 int64；
// 非整数 double 与非数值（如 "2dsphere"）一律不可比，返回 false。
func indexNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float32:
		return integralInt64(float64(n))
	case float64:
		return integralInt64(n)
	default:
		return 0, false
	}
}

func integralInt64(f float64) (int64, bool) {
	if f != math.Trunc(f) || f > math.MaxInt64 || f < math.MinInt64 {
		return 0, false
	}
	return int64(f), true
}

func sameTTL(a, b *int32) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func ttlText(v *int32) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprintf("%d", *v)
}

// indexDoc 是 listIndexes 的一行；expireAfterSeconds 用 any 承接，
// 因服务端可能回 int32 / int64 / double，交由 indexNumber 归一。
type indexDoc struct {
	Key                bson.D `bson:"key"`
	Unique             bool   `bson:"unique"`
	ExpireAfterSeconds any    `bson:"expireAfterSeconds"`
}

// mongoIndexLister 是 indexLister 的生产实现（薄持久化，正确性由组件⑧ 对真实脚本断言）。
type mongoIndexLister struct {
	db *mongo.Database
}

func (l mongoIndexLister) List(ctx context.Context, coll string) ([]IndexSpec, error) {
	cur, err := l.db.Collection(coll).Indexes().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: listIndexes %s: %w", coll, err)
	}
	defer func() { _ = cur.Close(ctx) }()

	var out []IndexSpec
	for cur.Next(ctx) {
		var doc indexDoc
		if err := cur.Decode(&doc); err != nil {
			return nil, fmt.Errorf("store: decode index spec on %s: %w", coll, err)
		}
		spec := IndexSpec{Collection: coll, Keys: doc.Key, Unique: doc.Unique}
		if doc.ExpireAfterSeconds != nil {
			if n, ok := indexNumber(doc.ExpireAfterSeconds); ok {
				spec.ExpireAfterSeconds = new(int32(n))
			}
		}
		out = append(out, spec)
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("store: index cursor on %s: %w", coll, err)
	}
	return out, nil
}
