package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// mongoStore 是 Store 的 MongoDB 实现。过滤器一律 bson.M 参数绑定、集合名取 model 常量
// （GC7 / D12）；分页一律游标、禁 skip（N34：深分页在 MongoDB 上为 O(n) 扫描）。
type mongoStore struct {
	db *mongo.Database
}

func (s *mongoStore) coll(name string) *mongo.Collection { return s.db.Collection(name) }

// nowMillis 统一时间精度：BSON Date 毫秒 UTC（GC56 ②）。
func nowMillis() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// decodeOne 把「无文档」归一为 ErrNotFound，其余错误带上下文上抛。
func decodeOne(sr *mongo.SingleResult, out any, what string) error {
	err := sr.Decode(out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: %s: %w", what, err)
	}
	return nil
}

func (s *mongoStore) Ping(ctx context.Context) error {
	if err := s.db.Client().Ping(ctx, readpref.Primary()); err != nil {
		return fmt.Errorf("store: ping mongodb: %w", err)
	}
	return nil
}

func (s *mongoStore) VerifyIndexes(ctx context.Context) error {
	return VerifyIndexes(ctx, mongoIndexLister{db: s.db})
}
