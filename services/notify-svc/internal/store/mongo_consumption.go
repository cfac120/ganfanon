package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

func (s *mongoStore) MarkProcessed(ctx context.Context, eventID, eventType string) (bool, error) {
	_, err := s.coll(model.CollProcessedEvents).InsertOne(ctx, &model.ProcessedEvent{
		ID: bson.NewObjectID(), EventID: eventID, EventType: eventType, ProcessedAt: nowMillis(),
	})
	if mongo.IsDuplicateKeyError(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: mark processed: %w", err)
	}
	return true, nil
}

func (s *mongoStore) IsProcessed(ctx context.Context, eventID string) (bool, error) {
	n, err := s.coll(model.CollProcessedEvents).CountDocuments(ctx, bson.M{"event_id": eventID})
	if err != nil {
		return false, fmt.Errorf("store: is processed: %w", err)
	}
	return n > 0, nil
}

func (s *mongoStore) InsertDeadLetter(ctx context.Context, d *model.DeadLetter) (bool, error) {
	_, err := s.coll(model.CollConsumerDeadLetter).InsertOne(ctx, d)
	if mongo.IsDuplicateKeyError(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: insert dead letter: %w", err)
	}
	return false, nil
}

func (s *mongoStore) GetDeadLetter(ctx context.Context, id string) (*model.DeadLetter, error) {
	var d model.DeadLetter
	if err := decodeOne(s.coll(model.CollConsumerDeadLetter).FindOne(ctx, bson.M{"_id": id}),
		&d, "get dead letter"); err != nil {
		return nil, err
	}
	return &d, nil
}

// ListDeadLetters 按 created_at 倒序 + _id 决胜游标分页（N37 / §9.5）；group 非空则筛选消费组。
func (s *mongoStore) ListDeadLetters(ctx context.Context, group, cursor string, limit int) ([]model.DeadLetter, string, error) {
	filter := bson.M{}
	if group != "" {
		filter["consumer_group"] = group
	}
	if cursor != "" {
		at, id, err := DecodeCursor(cursor)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrInvalidCursor, err)
		}
		filter["$or"] = []any{
			bson.M{"created_at": bson.M{"$lt": at}},
			bson.M{"created_at": at, "_id": bson.M{"$lt": id}},
		}
	}
	cur, err := s.coll(model.CollConsumerDeadLetter).Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).
			SetLimit(int64(limit+1)))
	if err != nil {
		return nil, "", fmt.Errorf("store: list dead letters: %w", err)
	}
	rows := make([]model.DeadLetter, 0, limit+1)
	if err := cur.All(ctx, &rows); err != nil {
		return nil, "", fmt.Errorf("store: decode dead letters: %w", err)
	}
	n := min(len(rows), limit)
	next := ""
	if len(rows) > limit {
		last := rows[n-1]
		next = EncodeCursor(last.CreatedAt, last.ID)
	}
	return rows[:n], next, nil
}
