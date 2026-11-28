package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

func (s *mongoStore) InsertMessage(ctx context.Context, m *model.Message) (bool, error) {
	doc := *m // 不改动调用方对象：ID 由本层补齐
	if doc.ID.IsZero() {
		doc.ID = bson.NewObjectID()
	}
	_, err := s.coll(model.CollMessages).InsertOne(ctx, &doc)
	if mongo.IsDuplicateKeyError(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: insert message: %w", err)
	}
	return false, nil
}

func (s *mongoStore) FindMessageByClientMsgID(ctx context.Context, convID, clientMsgID string) (*model.Message, error) {
	var m model.Message
	err := decodeOne(s.coll(model.CollMessages).FindOne(ctx, bson.M{
		"conversation_id": convID, "client_msg_id": clientMsgID,
	}), &m, "find message by client_msg_id")
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ListMessagesAfter 取 seq > afterSeq 的增量，按 seq 升序、多取一行（limit+1）
// 供调用方判 hasMore（N24 / N44）；本方法不截断，截断与闸门在 service / Conn。
func (s *mongoStore) ListMessagesAfter(ctx context.Context, convID string, afterSeq uint64, limit int) ([]model.Message, error) {
	cur, err := s.coll(model.CollMessages).Find(ctx,
		bson.M{"conversation_id": convID, "seq": bson.M{"$gt": afterSeq}},
		options.Find().SetSort(bson.D{{Key: "seq", Value: 1}}).SetLimit(int64(limit+1)))
	if err != nil {
		return nil, fmt.Errorf("store: list messages after: %w", err)
	}
	out := make([]model.Message, 0, limit+1)
	if err := cur.All(ctx, &out); err != nil {
		return nil, fmt.Errorf("store: decode messages: %w", err)
	}
	return out, nil
}

// NextSeq 只原子递增 conversations.last_seq（N27 ①）——不得在同一步写摘要或参与者位点。
func (s *mongoStore) NextSeq(ctx context.Context, convID string) (uint64, error) {
	var doc struct {
		LastSeq uint64 `bson:"last_seq"`
	}
	err := decodeOne(s.coll(model.CollConversations).FindOneAndUpdate(ctx,
		bson.M{"_id": convID},
		bson.M{"$inc": bson.M{"last_seq": 1}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	), &doc, "next seq")
	if err != nil {
		return 0, err
	}
	return doc.LastSeq, nil
}
