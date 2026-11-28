//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// unreadAggregatePipeline 是 ConversationUnread 的生产管道：公共聚合段 + 跨会话 $group。
// 聚合段取自 store.UnreadStages（同一实现），保证 explain 的对象就是线上跑的 $lookup。
func unreadAggregatePipeline(userID string) any {
	return append(store.UnreadStages(userID, nil),
		bson.D{{Key: "$group", Value: bson.M{"_id": nil, "total": bson.M{"$sum": "$n"}}}})
}

// explainAggregate 对聚合管道跑 explain，返回解析后的文档。
// verbosity 是 explain 命令里与 `explain` 同级的选项，不能放进被解释的命令内部
// （否则 MongoDB 报 "BSON field 'aggregate.verbosity' is an unknown field"）。
func explainAggregate(t *testing.T, a *testApp, coll string, pipeline any) bson.M {
	t.Helper()
	var out bson.M
	err := a.client.Database(a.dbName).RunCommand(context.Background(), bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "aggregate", Value: coll},
			{Key: "pipeline", Value: pipeline},
			{Key: "cursor", Value: bson.M{}},
		}},
		{Key: "verbosity", Value: "executionStats"},
	}).Decode(&out)
	require.NoError(t, err)
	return out
}

// lookupStage 取 explain.stages 里 $lookup(from=messages) 那一项的执行统计。
func lookupStage(t *testing.T, out bson.M) bson.M {
	t.Helper()
	stages, _ := out["stages"].(bson.A)
	for _, s := range stages {
		m, ok := s.(bson.M)
		if !ok {
			continue
		}
		if lk, ok := m["$lookup"].(bson.M); ok && lk["from"] == model.CollMessages {
			return m
		}
	}
	t.Fatalf("explain 里找不到 $lookup(messages) 阶段: %v", out["stages"])
	return nil
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int32:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return -1
}

// TestUnreadAggregate_LookupUsesIndex — N39「经 {conversation_id, seq} 索引批量聚合、禁止全表扫描」：
// 断言对象是**未读聚合管道本身**的 explain（不是增量 find）。$lookup 内层计划必须命中
// conversation_id_1_seq_1、collectionScans=0，且只扫该会话的消息行而非全表。
func TestUnreadAggregate_LookupUsesIndex(t *testing.T) {
	a := newApp(t)
	const me = "bbbbbbbb-2222-4222-8222-222222222222"
	custA := "aaaaaaaa-1111-4111-8111-111111111111"
	a.seedUser(me, jwtx.RoleSales, "", "s@example.com")
	a.seedUser(custA, jwtx.RoleCustomer, me, "a@example.com")

	convA := seedConversation(t, a.store, custA, me)
	for _, s := range []struct {
		seq    uint64
		sender string
	}{{1, custA}, {3, custA}, {4, me}} {
		_, err := a.store.InsertMessage(context.Background(), &model.Message{
			ConversationID: convA.ID, Seq: s.seq, Kind: model.KindText, Payload: "x",
			ClientMsgID: fmt.Sprintf("a%d", s.seq), SenderID: s.sender, SentAt: msTime(1764115200000 + int64(s.seq)),
		})
		require.NoError(t, err)
	}
	// 铺足量他会议消息：极小集合上成本模型会选 COLLSCAN，数据量足够才能证明走的是索引。
	const noise = 2000
	for i := range noise {
		_, err := a.store.InsertMessage(context.Background(), &model.Message{
			ConversationID: fmt.Sprintf("noise-%03d", i%50), Seq: uint64(i/50 + 1),
			Kind: model.KindText, Payload: "n", ClientMsgID: fmt.Sprintf("n%d", i),
			SenderID: "noise", SentAt: msTime(1764115200000 + int64(i)),
		})
		require.NoError(t, err)
	}

	lk := lookupStage(t, explainAggregate(t, a, model.CollConversations, unreadAggregatePipeline(me)))
	require.Equal(t, int64(0), asInt64(lk["collectionScans"]), "$lookup 不得集合扫描（N39 禁止全表扫描）")
	require.Contains(t, lk["indexesUsed"], "conversation_id_1_seq_1", "$lookup 内层须走 {conversation_id, seq} 索引")
	require.Equal(t, int64(3), asInt64(lk["totalDocsExamined"]),
		"只扫该会话的 3 行消息；若为全表扫描则 ≥ %d", noise+3)
}

// TestLatestMessagesPipelines_NoBlockingSort — GR101：取各会话最新行的两条聚合
// （LatestMessages 的 $group $top、ListConversations $lookup 内层的 $group $max）不得引入阻塞排序——
// messages 上没有能供 {sent_at, seq} 排序的索引，旧写法（$sort + $limit 1 / 整集 $sort）是对该会话
// 全部历史消息的内存排序。对同一实现（导出的管道构造函数）跑 explain：计划须含 IXSCAN 且不含 SORT。
func TestLatestMessagesPipelines_NoBlockingSort(t *testing.T) {
	a := newApp(t)
	const me = "bbbbbbbb-2222-4222-8222-222222222222"
	const cust = "aaaaaaaa-1111-4111-8111-111111111111"
	a.seedUser(me, jwtx.RoleSales, "", "s@example.com")
	a.seedUser(cust, jwtx.RoleCustomer, me, "a@example.com")
	conv := seedConversation(t, a.store, cust, me)
	seedMessage(t, a.store, conv.ID, cust, "m1", msTime(1764115200000))
	seedMessage(t, a.store, conv.ID, cust, "m2", msTime(1764115200000)) // 同 sent_at：seq 决胜
	// 铺足量噪声消息：极小集合上成本模型会选 COLLSCAN（同 TestUnreadAggregate_UsesIndex），
	// 数据量足够才能证明 $match 走 {conversation_id, seq} 索引。
	const noise = 2000
	for i := range noise {
		_, err := a.store.InsertMessage(context.Background(), &model.Message{
			ConversationID: fmt.Sprintf("noise-%03d", i%50), Seq: uint64(i/50 + 1),
			Kind: model.KindText, Payload: "n", ClientMsgID: fmt.Sprintf("n%d", i),
			SenderID: "noise", SentAt: msTime(1764115200000 + int64(i)),
		})
		require.NoError(t, err)
	}

	names1 := collectStages(explainAggregate(t, a, model.CollMessages, store.LatestMessagesStages([]string{conv.ID})))
	require.Contains(t, names1, "IXSCAN")
	require.Contains(t, names1, "GROUP")
	require.NotContains(t, names1, "SORT", "LatestMessages 不得整集排序")

	// 裸 $group（$lookup 内层形态，$match 由外层的 localField/foreignField 承担）必然扫集合，
	// 断言点只有「无阻塞排序」：此前它是 $sort + $limit 1——对该会话全部历史消息的内存排序。
	names2 := collectStages(explainAggregate(t, a, model.CollMessages, store.ConversationLastMessageStages()))
	require.Contains(t, names2, "GROUP")
	require.NotContains(t, names2, "SORT")

	// $top 的 (sent_at, seq) 决胜在真实服务端成立：同 sent_at 时 seq 大者胜（N39）。
	latest, err := a.store.LatestMessages(context.Background(), []string{conv.ID})
	require.NoError(t, err)
	require.Len(t, latest, 1)
	require.Equal(t, uint64(2), latest[conv.ID].Seq)
}

// collectStages 从 explain 结果收集全部 stage 名（递归 $cursor / winningPlan / $lookup 内层等节点；
// 只走执行计划节点，不碰 command 回显，避免把管道源码里的 sortBy 误当排序阶段）。
func collectStages(out bson.M) []string {
	var names []string
	var walk func(v any)
	walk = func(v any) {
		switch n := v.(type) {
		case bson.M:
			walk(map[string]any(n))
		case bson.A:
			walk([]any(n))
		case map[string]any:
			if s, ok := n["stage"].(string); ok {
				names = append(names, s)
			}
			for _, k := range []string{"stages", "$cursor", "queryPlanner", "winningPlan", "queryPlan",
				"inputStage", "innerPlans", "outerStage", "thenStage", "inputStages"} {
				if c, ok := n[k]; ok {
					walk(c)
				}
			}
		case []any:
			for _, e := range n {
				walk(e)
			}
		}
	}
	walk(out)
	return names
}
