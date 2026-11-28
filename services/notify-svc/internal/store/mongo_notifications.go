package store

import (
	"context"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// InsertNotifications 批量写入多条 inbox 行（写扩散一次往返，取代逐人 InsertOne 的 N 次往返）。
// 无序插入：撞 {event_id, target_user_id} 唯一索引的行按下标回填 Dup（N22 幂等判据），其余行照常插入；
// 只有全部写错误都是重复键时才算成功。出现其他写错误时返回逐行结果与错误：能定位的失败行标 Failed，
// 无法确认的行（写关注错误等）一律按 Failed 保守上报——已插入的行由重试时的幂等分支兜住。
func (s *mongoStore) InsertNotifications(ctx context.Context, ns []*model.Notification) ([]NotificationInsertResult, error) {
	if len(ns) == 0 {
		return nil, nil
	}
	docs := make([]any, 0, len(ns))
	for _, n := range ns {
		doc := *n // 不改动调用方对象：ID 由本层补齐
		if doc.ID.IsZero() {
			doc.ID = bson.NewObjectID()
		}
		docs = append(docs, &doc)
	}
	results := make([]NotificationInsertResult, len(ns))
	_, err := s.coll(model.CollNotifications).InsertMany(ctx, docs, options.InsertMany().SetOrdered(false))
	if err == nil {
		return results, nil
	}
	var bwe mongo.BulkWriteException
	if !errors.As(err, &bwe) {
		return nil, fmt.Errorf("store: insert notifications: %w", err)
	}
	// 驱动不保证 WriteErrors 按下标有序，且曾有越界下标导致 panic 的历史：逐条做范围校验。
	other := bwe.WriteConcernError != nil
	for _, we := range bwe.WriteErrors {
		if we.Index < 0 || we.Index >= len(ns) || !mongo.IsDuplicateKeyError(we.WriteError) {
			other = true
			if we.Index >= 0 && we.Index < len(ns) {
				results[we.Index].Failed = true
			}
			continue
		}
		results[we.Index].Dup = true
	}
	if !other {
		return results, nil
	}
	for i := range results {
		if !results[i].Dup {
			results[i].Failed = true
		}
	}
	return results, fmt.Errorf("store: insert notifications: %w", err)
}

// ListNotifications 按 {created_at:-1, _id:1} 游标分页（N34，对齐 N17 的
// {user_id, created_at, _id} 索引）；同毫秒以 _id 升序决胜。
func (s *mongoStore) ListNotifications(ctx context.Context, userID string, f NotificationFilter,
	cursor string, limit int) ([]model.Notification, string, error) {
	filter := bson.M{"user_id": userID}
	if f.Type != "" {
		filter["type"] = f.Type
	}
	if !f.From.IsZero() || !f.To.IsZero() {
		rng := bson.M{}
		if !f.From.IsZero() {
			rng["$gte"] = f.From
		}
		if !f.To.IsZero() {
			rng["$lte"] = f.To
		}
		filter["created_at"] = rng
	}
	if cursor != "" {
		at, id, err := DecodeCursor(cursor)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrInvalidCursor, err)
		}
		oid, err := bson.ObjectIDFromHex(id)
		if err != nil {
			return nil, "", fmt.Errorf("%w: notification cursor id: %w", ErrInvalidCursor, err)
		}
		filter["$or"] = []any{
			bson.M{"created_at": bson.M{"$lt": at}},
			bson.M{"created_at": at, "_id": bson.M{"$gt": oid}},
		}
	}
	cur, err := s.coll(model.CollNotifications).Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: 1}}).
			SetLimit(int64(limit+1)))
	if err != nil {
		return nil, "", fmt.Errorf("store: list notifications: %w", err)
	}
	rows := make([]model.Notification, 0, limit+1)
	if err := cur.All(ctx, &rows); err != nil {
		return nil, "", fmt.Errorf("store: decode notifications: %w", err)
	}
	n := min(len(rows), limit)
	next := ""
	if len(rows) > limit {
		last := rows[n-1]
		next = EncodeCursor(last.CreatedAt, last.ID.Hex())
	}
	return rows[:n], next, nil
}

func (s *mongoStore) CountUnreadNotifications(ctx context.Context, userID string) (int64, error) {
	n, err := s.coll(model.CollNotifications).CountDocuments(ctx, bson.M{"user_id": userID, "read": false})
	if err != nil {
		return 0, fmt.Errorf("store: count unread notifications: %w", err)
	}
	return n, nil
}

// CountUnreadNotificationsByUsers 一次聚合取全部目标用户的未读数；未返回的用户由调用方按零值处理。
func (s *mongoStore) CountUnreadNotificationsByUsers(ctx context.Context, userIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(userIDs))
	if len(userIDs) == 0 {
		return out, nil
	}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"user_id": bson.M{"$in": userIDs}, "read": false}}},
		{{Key: "$group", Value: bson.M{"_id": "$user_id", "n": bson.M{"$sum": 1}}}},
	}
	cur, err := s.coll(model.CollNotifications).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("store: count unread notifications by users: %w", err)
	}
	var rows []struct {
		UserID string `bson:"_id"`
		N      int64  `bson:"n"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("store: decode unread notifications by users: %w", err)
	}
	for _, row := range rows {
		out[row.UserID] = row.N
	}
	return out, nil
}

// MarkNotificationRead 一律按 user_id 过滤（N33：禁止跨用户改已读）；
// 不存在或非本人 → false，由 service 映射 404 防枚举。已读行重复置位仍返回 true（天然幂等）。
func (s *mongoStore) MarkNotificationRead(ctx context.Context, userID, id string) (bool, error) {
	oid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return false, fmt.Errorf("store: notification id: %w", err)
	}
	res, err := s.coll(model.CollNotifications).UpdateOne(ctx,
		bson.M{"_id": oid, "user_id": userID},
		bson.M{"$set": bson.M{"read": true}})
	if err != nil {
		return false, fmt.Errorf("store: mark notification read: %w", err)
	}
	return res.MatchedCount > 0, nil
}

func (s *mongoStore) MarkAllNotificationsRead(ctx context.Context, userID string) (int64, error) {
	res, err := s.coll(model.CollNotifications).UpdateMany(ctx,
		bson.M{"user_id": userID, "read": false},
		bson.M{"$set": bson.M{"read": true}})
	if err != nil {
		return 0, fmt.Errorf("store: mark all notifications read: %w", err)
	}
	return res.ModifiedCount, nil
}

func (s *mongoStore) FindNotificationsByEvent(ctx context.Context, eventID string) ([]model.Notification, error) {
	cur, err := s.coll(model.CollNotifications).Find(ctx, bson.M{"event_id": eventID})
	if err != nil {
		return nil, fmt.Errorf("store: find notifications by event: %w", err)
	}
	var out []model.Notification
	if err := cur.All(ctx, &out); err != nil {
		return nil, fmt.Errorf("store: decode notifications by event: %w", err)
	}
	return out, nil
}

func (s *mongoStore) SetEmailStatus(ctx context.Context, userID, eventID, status string) error {
	_, err := s.coll(model.CollNotifications).UpdateOne(ctx,
		bson.M{"user_id": userID, "event_id": eventID},
		bson.M{"$set": bson.M{"email_status": status}})
	if err != nil {
		return fmt.Errorf("store: set email status: %w", err)
	}
	return nil
}

// SetNotificationLanguages 批量回填 language（一次往返）：每条按 {user_id, event_id} 定位该收件人自己的
// inbox 行；Lang 为 nil 即置 NULL。
func (s *mongoStore) SetNotificationLanguages(ctx context.Context, updates []LanguageUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	writes := make([]mongo.WriteModel, 0, len(updates))
	for _, u := range updates {
		writes = append(writes, mongo.NewUpdateOneModel().
			SetFilter(bson.M{"user_id": u.UserID, "event_id": u.EventID}).
			SetUpdate(bson.M{"$set": bson.M{"language": u.Lang}}))
	}
	if _, err := s.coll(model.CollNotifications).BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false)); err != nil {
		return fmt.Errorf("store: set notification languages: %w", err)
	}
	return nil
}
