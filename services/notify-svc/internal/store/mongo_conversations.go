package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

func (s *mongoStore) GetOrCreateConversation(ctx context.Context, customerID, salesID string) (*model.Conversation, bool, error) {
	conv := model.Conversation{
		ID:         uuid.NewString(), // GC27：对外 ID 应用层生成
		CustomerID: customerID,
		SalesID:    salesID,
		Participants: [2]model.Participant{
			{UserID: customerID, Role: jwtx.RoleCustomer, LastReadSeq: 0},
			{UserID: salesID, Role: jwtx.RoleSales, LastReadSeq: 0},
		},
		CreatedAt: nowMillis(),
	}
	_, err := s.coll(model.CollConversations).InsertOne(ctx, &conv)
	if err == nil {
		return &conv, true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return nil, false, fmt.Errorf("store: create conversation: %w", err)
	}
	// 并发创建冲突转读（customer_id 唯一索引保证一客一会话）。
	existing, err := s.conversationByCustomer(ctx, customerID)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (s *mongoStore) conversationByCustomer(ctx context.Context, customerID string) (*model.Conversation, error) {
	var c model.Conversation
	if err := decodeOne(s.coll(model.CollConversations).FindOne(ctx, bson.M{"customer_id": customerID}),
		&c, "find conversation by customer"); err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *mongoStore) GetConversation(ctx context.Context, convID string) (*model.Conversation, error) {
	var c model.Conversation
	if err := decodeOne(s.coll(model.CollConversations).FindOne(ctx, bson.M{"_id": convID}),
		&c, "get conversation"); err != nil {
		return nil, err
	}
	return &c, nil
}

// TouchConversation 是 N27 ② 的单独原子更新：写物化缓存摘要 / 时间，
// 并把发送方 participant 的 last_read_seq 以 $max 推进（N42 ②，发送方自己的消息不计未读）。
// 失败由 service 仅 WARN——不回滚已落库消息、不回收序号。
func (s *mongoStore) TouchConversation(ctx context.Context, touch ConversationTouch) error {
	res, err := s.coll(model.CollConversations).UpdateOne(ctx,
		bson.M{"_id": touch.ConvID},
		bson.M{
			"$set": bson.M{"last_message": touch.Summary, "last_message_at": touch.At},
			"$max": bson.M{"participants.$[p].last_read_seq": touch.Seq},
		},
		options.UpdateOne().SetArrayFilters([]any{bson.M{"p.user_id": touch.SenderID}}))
	if err != nil {
		return fmt.Errorf("store: touch conversation: %w", err)
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// AdvanceReadSeq 以 $max 单调推进调用方自己那条 participant 的位点（N42 ③，只增不退）。
func (s *mongoStore) AdvanceReadSeq(ctx context.Context, convID, userID string, seq uint64) error {
	res, err := s.coll(model.CollConversations).UpdateOne(ctx,
		bson.M{"_id": convID, "participants.user_id": userID},
		bson.M{"$max": bson.M{"participants.$.last_read_seq": seq}})
	if err != nil {
		return fmt.Errorf("store: advance read seq: %w", err)
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// RebindSales 换绑（N42）：更新 sales_id 与 role=sales 的 participant，新销售位点置 0。
// 无会话或销售未变 → changed=false 且 error 为 nil（不建行）。历史消息留在同一会话。
func (s *mongoStore) RebindSales(ctx context.Context, customerID, newSalesID string) (bool, error) {
	res, err := s.coll(model.CollConversations).UpdateOne(ctx,
		bson.M{"customer_id": customerID, "sales_id": bson.M{"$ne": newSalesID}},
		bson.M{"$set": bson.M{
			"sales_id":                        newSalesID,
			"participants.$[p].user_id":       newSalesID,
			"participants.$[p].last_read_seq": 0,
		}},
		options.UpdateOne().SetArrayFilters([]any{bson.M{"p.role": jwtx.RoleSales}}))
	if err != nil {
		return false, fmt.Errorf("store: rebind sales: %w", err)
	}
	return res.MatchedCount > 0, nil
}

// conversationRow 承接聚合结果：effective_at 是实际 messages 的最新 sent_at
// （无消息 → NULL），只用于排序与游标，不写入 model（缓存字段不得被污染）。
type conversationRow struct {
	model.Conversation `bson:",inline"`
	EffectiveAt        *time.Time `bson:"effective_at"`
}

// ListConversations 以 conversations 为主集合、按实际 messages 的 effective_at 倒序（N39）。
// desc 下 NULL 自然置后——TTL 清空消息的会话仍返回且排末位。游标 (effective_at, _id) 严格小于。
func (s *mongoStore) ListConversations(ctx context.Context, userID string, cursor string, limit int) ([]model.Conversation, string, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"participants.user_id": userID}}},
		{{Key: "$lookup", Value: bson.M{
			"from":         model.CollMessages,
			"localField":   "_id",
			"foreignField": "conversation_id",
			// 取最新一行的 sent_at：$max 聚合，内存 O(1)。此前是 $sort + $limit 1——messages 上没有
			// 能供 {sent_at, seq} 排序的索引，那是一个覆盖该会话全部历史消息的阻塞排序，只为留一行。
			"pipeline": ConversationLastMessageStages(),
			"as":       "messages",
		}}},
		{{Key: "$addFields", Value: bson.M{"effective_at": bson.M{"$max": "$messages.sent_at"}}}},
		{{Key: "$unset", Value: "messages"}},
	}
	if cursor != "" {
		at, id, err := DecodeCursor(cursor)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrInvalidCursor, err)
		}
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: conversationCursorFilter(at, id)}})
	}
	pipeline = append(pipeline,
		bson.D{{Key: "$sort", Value: bson.D{{Key: "effective_at", Value: -1}, {Key: "_id", Value: -1}}}},
		bson.D{{Key: "$limit", Value: int64(limit + 1)}},
	)

	cur, err := s.coll(model.CollConversations).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, "", fmt.Errorf("store: list conversations: %w", err)
	}
	rows := make([]conversationRow, 0, limit+1)
	if err := cur.All(ctx, &rows); err != nil {
		return nil, "", fmt.Errorf("store: decode conversations: %w", err)
	}
	n := min(len(rows), limit)
	out := make([]model.Conversation, 0, n)
	for i := range n {
		out = append(out, rows[i].Conversation)
	}
	next := ""
	if len(rows) > limit {
		last := rows[n-1]
		at := time.Time{} // NULL effective_at → 零值时间游标（可往返）
		if last.EffectiveAt != nil {
			at = *last.EffectiveAt
		}
		next = EncodeCursor(at, last.ID)
	}
	return out, next, nil
}

// ConversationLastMessageStages 是 ListConversations 中 $lookup 的内层管道：对该会话的全部消息取
// 最大 sent_at（即实际最新行的时间）。导出仅供集成测试对同一管道跑 explain 断言无阻塞排序。
func ConversationLastMessageStages() mongo.Pipeline {
	return mongo.Pipeline{
		{{Key: "$group", Value: bson.M{"_id": nil, "sent_at": bson.M{"$max": "$sent_at"}}}},
	}
}

// conversationCursorFilter 表达 desc 排序下的「严格小于」：
// 时间更小、或同时间且 _id 更小；NULL 排在所有日期之后，故非零时间游标须显式带上 NULL 分支。
func conversationCursorFilter(at time.Time, id string) bson.M {
	if at.IsZero() {
		return bson.M{"effective_at": nil, "_id": bson.M{"$lt": id}}
	}
	return bson.M{"$or": []any{
		bson.M{"effective_at": bson.M{"$lt": at}},
		bson.M{"effective_at": at, "_id": bson.M{"$lt": id}},
		bson.M{"effective_at": nil},
	}}
}

// LatestMessages 一次聚合取各会话实际最新行，按 (sent_at, seq) 决胜（N39）——
// 同毫秒以 seq 大者胜，逆序落库不得只看 seq。
func (s *mongoStore) LatestMessages(ctx context.Context, convIDs []string) (map[string]model.Message, error) {
	out := make(map[string]model.Message, len(convIDs))
	if len(convIDs) == 0 {
		return out, nil
	}
	cur, err := s.coll(model.CollMessages).Aggregate(ctx, LatestMessagesStages(convIDs))
	if err != nil {
		return nil, fmt.Errorf("store: latest messages: %w", err)
	}
	var rows []model.Message
	if err := cur.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("store: decode latest messages: %w", err)
	}
	for _, m := range rows {
		out[m.ConversationID] = m
	}
	return out, nil
}

// LatestMessagesStages 是 LatestMessages 的聚合管道：按会话分组，$top 每组只留 (sent_at, seq) 最大的一行。
// 此前是 $match 后整集 $sort 再 $group $first——对页内全部会话的全部消息做阻塞排序。
// 导出仅供集成测试对同一管道跑 explain 断言无阻塞排序。
func LatestMessagesStages(convIDs []string) mongo.Pipeline {
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"conversation_id": bson.M{"$in": convIDs}}}},
		{{Key: "$group", Value: bson.M{
			"_id": "$conversation_id",
			"doc": bson.M{"$top": bson.M{
				"output": "$$ROOT",
				"sortBy": bson.D{{Key: "sent_at", Value: -1}, {Key: "seq", Value: -1}},
			}},
		}}},
		{{Key: "$replaceRoot", Value: bson.M{"newRoot": "$doc"}}},
	}
}

// UnreadStages 构造「以本人 participant 位点为基准、对实际 messages 计数」的公共聚合段。
// $lookup 用 localField/foreignField 走 {conversation_id, seq} 索引，内层 $expr 只留
// seq > lastRead 且 sender_id != 本人（N39：永久空洞、TTL 已清理、本人消息均不计）。
// 导出仅供集成测试对**同一管道**跑 explain 断言走索引（N39「禁止全表扫描」的可复算证据）。
func UnreadStages(userID string, convIDs []string) mongo.Pipeline {
	match := bson.M{"participants.user_id": userID}
	if convIDs != nil {
		match["_id"] = bson.M{"$in": convIDs}
	}
	return mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$addFields", Value: bson.M{"my_read": bson.M{"$let": bson.M{
			"vars": bson.M{"p": bson.M{"$filter": bson.M{
				"input": "$participants",
				"as":    "p",
				"cond":  bson.M{"$eq": []any{"$$p.user_id", userID}},
			}}},
			"in": bson.M{"$ifNull": []any{bson.M{"$arrayElemAt": []any{"$$p.last_read_seq", 0}}, 0}},
		}}}}},
		{{Key: "$lookup", Value: bson.M{
			"from":         model.CollMessages,
			"localField":   "_id",
			"foreignField": "conversation_id",
			"let":          bson.M{"lastRead": "$my_read", "me": userID},
			"pipeline": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{"$expr": bson.M{"$and": []any{
					bson.M{"$gt": []any{"$seq", "$$lastRead"}},
					bson.M{"$ne": []any{"$sender_id", "$$me"}},
				}}}}},
				{{Key: "$count", Value: "n"}},
			},
			"as": "unread",
		}}},
		{{Key: "$addFields", Value: bson.M{
			"n": bson.M{"$ifNull": []any{bson.M{"$arrayElemAt": []any{"$unread.n", 0}}, 0}},
		}}},
	}
}

// UnreadCounts 是页内接口：只算传入的 convIDs。convIDs 为 nil / 空 → 空 map，
// 不得默认为「全部会话」（跨会话汇总是 ConversationUnread 的职责，N40）。
func (s *mongoStore) UnreadCounts(ctx context.Context, userID string, convIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(convIDs))
	if len(convIDs) == 0 {
		return out, nil
	}
	pipeline := append(UnreadStages(userID, convIDs),
		bson.D{{Key: "$project", Value: bson.M{"_id": 1, "n": 1}}})
	cur, err := s.coll(model.CollConversations).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("store: unread counts: %w", err)
	}
	var rows []struct {
		ID string `bson:"_id"`
		N  int64  `bson:"n"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("store: decode unread counts: %w", err)
	}
	for _, r := range rows {
		out[r.ID] = r.N
	}
	return out, nil
}

// ConversationUnread 对本人全部会话跨会话汇总（N40），不经会话列表分页。
func (s *mongoStore) ConversationUnread(ctx context.Context, userID string) (int64, error) {
	pipeline := append(UnreadStages(userID, nil),
		bson.D{{Key: "$group", Value: bson.M{"_id": nil, "total": bson.M{"$sum": "$n"}}}})
	cur, err := s.coll(model.CollConversations).Aggregate(ctx, pipeline)
	if err != nil {
		return 0, fmt.Errorf("store: conversation unread: %w", err)
	}
	var rows []struct {
		Total int64 `bson:"total"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return 0, fmt.Errorf("store: decode conversation unread: %w", err)
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].Total, nil
}
