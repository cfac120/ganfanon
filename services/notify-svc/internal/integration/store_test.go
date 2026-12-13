//go:build integration

// store 层集成断言（组件② 的 TDD 驱动面；GC14：Mongo 薄持久化方法无单测，
// 正确性在此对真实 MongoDB 断言）。⑧ 的 12 个具名场景在此基础上补全栈路径。

package integration

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// newStore 起独立测试库并返回聚合 Store。
func newStore(t *testing.T) (store.Store, *mongo.Client, string) {
	t.Helper()
	client, dbName := MongoDB(t)
	return store.NewMongoStore(client, dbName), client, dbName
}

func msTime(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

// seedBaseMS 是种子数据的基准毫秒时间戳，对齐到秒、取当前时间。
// 必须新鲜：messages/notifications 有 sent_at/created_at 的 180 天 TTL、processed_events 有 7 天 TTL
// （scripts/init-mongo.js / N35 / OB7③）。此前用固定的过去时间戳（2025-11-26），随真实时间推移
// 超出 TTL 窗口后，MongoDB TTL 监视器（约每 60s 一扫）会在测试运行期间删除种子行——本地快跑赶在
// 扫描前通过、CI 时序下偶发「LatestMessages 返回空」等假失败。用当前时间基准 + 相对偏移永不过期。
var seedBaseMS = time.Now().UnixMilli() / 1000 * 1000

// seedConversation 直接建一条会话（绕过 GetOrCreate，供只读断言用）。
func seedConversation(t *testing.T, st store.Store, customerID, salesID string) *model.Conversation {
	t.Helper()
	conv, created, err := st.GetOrCreateConversation(context.Background(), customerID, salesID)
	require.NoError(t, err)
	require.True(t, created)
	return conv
}

// seedMessage 取号 + 落库 + 缓存三步（N27 的正常路径）。
func seedMessage(t *testing.T, st store.Store, convID, senderID, clientMsgID string, sentAt time.Time) uint64 {
	t.Helper()
	ctx := context.Background()
	seq, err := st.NextSeq(ctx, convID)
	require.NoError(t, err)
	dup, err := st.InsertMessage(ctx, &model.Message{
		ConversationID: convID, Seq: seq, Kind: model.KindText, Payload: "m" + clientMsgID,
		ClientMsgID: clientMsgID, SenderID: senderID, SentAt: sentAt,
	})
	require.NoError(t, err)
	require.False(t, dup)
	summary := "m" + clientMsgID
	require.NoError(t, st.TouchConversation(ctx, store.ConversationTouch{
		ConvID: convID, Summary: &summary, At: sentAt, SenderID: senderID, Seq: seq}))
	return seq
}

// TestIndexManifest_MatchesScript — N17：容器按权威脚本初始化后自检通过；
// 删掉一条索引后自检必须报错且点名集合与键（fail-fast，不得带病就绪）。
func TestIndexManifest_MatchesScript(t *testing.T) {
	st, client, dbName := newStore(t)
	ctx := context.Background()
	require.NoError(t, st.Ping(ctx))
	require.NoError(t, st.VerifyIndexes(ctx), "自检须与 scripts/init-mongo.js 一致")

	// 各集合索引数 = 清单 + MongoDB 自带 _id_（D6 的 [4,6,3,3,4]）。
	for coll, want := range map[string]int64{
		model.CollMessages: 4, model.CollNotifications: 6, model.CollConversations: 3,
		model.CollProcessedEvents: 3, model.CollConsumerDeadLetter: 4,
	} {
		cur, err := client.Database(dbName).Collection(coll).Indexes().List(ctx)
		require.NoError(t, err)
		var docs []bson.M
		require.NoError(t, cur.All(ctx, &docs))
		require.Len(t, docs, int(want), "%s index count", coll)
	}

	require.NoError(t, client.Database(dbName).Collection(model.CollMessages).
		Indexes().DropOne(ctx, "conversation_id_1_seq_1"))
	err := st.VerifyIndexes(ctx)
	require.Error(t, err, "缺索引必须报错")
	require.Contains(t, err.Error(), "messages")
	require.Contains(t, err.Error(), "conversation_id")
}

// TestStore_ConcurrentConversationCreate — N42 / L220：20 并发首条消息只产生一行会话，
// seq 为 1..20 的排列（无重复、无空洞）。
func TestStore_ConcurrentConversationCreate(t *testing.T) {
	st, client, dbName := newStore(t)
	ctx := context.Background()
	customerID, salesID := uuid.NewString(), uuid.NewString()

	const n = 20
	var wg sync.WaitGroup
	seqs := make([]uint64, n)
	errs := make([]error, n)
	convIDs := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conv, _, err := st.GetOrCreateConversation(ctx, customerID, salesID)
			if err != nil {
				errs[i] = err
				return
			}
			convIDs[i] = conv.ID
			seq, err := st.NextSeq(ctx, conv.ID)
			if err != nil {
				errs[i] = err
				return
			}
			_, err = st.InsertMessage(ctx, &model.Message{
				ConversationID: conv.ID, Seq: seq, Kind: model.KindText, Payload: "hi",
				ClientMsgID: fmt.Sprintf("c-%d", i), SenderID: customerID, SentAt: msTime(seedBaseMS),
			})
			errs[i] = err
			seqs[i] = seq
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}

	count, err := client.Database(dbName).Collection(model.CollConversations).
		CountDocuments(ctx, bson.M{"customer_id": customerID})
	require.NoError(t, err)
	require.Equal(t, int64(1), count, "一客一会话")

	for _, id := range convIDs {
		require.Equal(t, convIDs[0], id, "并发创建须转读同一行")
	}
	seen := map[uint64]bool{}
	for _, s := range seqs {
		require.False(t, seen[s], "seq 重复: %d", s)
		seen[s] = true
	}
	for want := uint64(1); want <= n; want++ {
		require.True(t, seen[want], "seq 缺 %d", want)
	}

	conv, err := st.GetConversation(ctx, convIDs[0])
	require.NoError(t, err)
	require.Equal(t, uint64(n), conv.LastSeq)
	require.Len(t, conv.Participants, 2)
}

// TestStore_ReadSeqMonotonicAndRebind — N42 ③ / L179：$max 单调推进、只改自己那条；
// 换绑更新 sales_id 与 sales participant 且新销售位点置 0，历史消息留在同一会话。
func TestStore_ReadSeqMonotonicAndRebind(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	customerID, salesID, newSalesID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	conv := seedConversation(t, st, customerID, salesID)
	seedMessage(t, st, conv.ID, customerID, "a", msTime(seedBaseMS))
	seedMessage(t, st, conv.ID, salesID, "b", msTime((seedBaseMS + 1000)))
	seedMessage(t, st, conv.ID, customerID, "c", msTime((seedBaseMS + 2000)))

	// 客户发过 seq 3，N42 ② 已把发送方自己的位点推进到 3——这是「只改自己那条」的基线。
	before, err := st.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(3), before.Participants[0].LastReadSeq, "发送方位点随落库推进")
	require.Equal(t, uint64(2), before.Participants[1].LastReadSeq)

	require.NoError(t, st.AdvanceReadSeq(ctx, conv.ID, salesID, 3))
	require.NoError(t, st.AdvanceReadSeq(ctx, conv.ID, salesID, 1)) // 回退提交不得生效
	got, err := st.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(3), got.Participants[1].LastReadSeq, "位点只增不退")
	require.Equal(t, before.Participants[0].LastReadSeq, got.Participants[0].LastReadSeq,
		"销售上报位点不得改动客户那条")

	// 换绑：销售未变 → changed=false；变了 → 更新 sales_id 与 participant、位点置 0。
	changed, err := st.RebindSales(ctx, customerID, salesID)
	require.NoError(t, err)
	require.False(t, changed)
	changed, err = st.RebindSales(ctx, customerID, newSalesID)
	require.NoError(t, err)
	require.True(t, changed)

	got, err = st.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, newSalesID, got.SalesID)
	require.Equal(t, newSalesID, got.Participants[1].UserID)
	require.Equal(t, uint64(0), got.Participants[1].LastReadSeq, "新销售未读历史，位点置 0")
	require.Equal(t, customerID, got.Participants[0].UserID)
	require.Equal(t, uint64(3), got.Participants[0].LastReadSeq, "换绑不动客户位点")
	require.Equal(t, uint64(3), got.LastSeq, "历史消息与取号基准不变")

	msgs, err := st.ListMessagesAfter(ctx, conv.ID, 0, 200)
	require.NoError(t, err)
	require.Len(t, msgs, 3, "历史消息保留在同一会话")

	// 无会话的客户：不建行、changed=false、error 为 nil。
	changed, err = st.RebindSales(ctx, uuid.NewString(), newSalesID)
	require.NoError(t, err)
	require.False(t, changed)
}

// TestStore_MessageIdempotencyAndSeqHoles — N27 / N28：client_msg_id 查重命中不取号；
// 并发撞唯一索引回 dup；取号后落库失败形成永久空洞（序号不回收）。
func TestStore_MessageIdempotencyAndSeqHoles(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	conv := seedConversation(t, st, uuid.NewString(), uuid.NewString())

	seq1 := seedMessage(t, st, conv.ID, conv.CustomerID, "dup-key", msTime(seedBaseMS))
	require.Equal(t, uint64(1), seq1)

	// 查重命中：不得取号。
	found, err := st.FindMessageByClientMsgID(ctx, conv.ID, "dup-key")
	require.NoError(t, err)
	require.Equal(t, seq1, found.Seq)
	after, err := st.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(1), after.LastSeq, "查重命中不得递增 last_seq")

	// 同 client_msg_id 再插 → dup=true，不新增行。
	dup, err := st.InsertMessage(ctx, &model.Message{
		ConversationID: conv.ID, Seq: 99, Kind: model.KindText, Payload: "other",
		ClientMsgID: "dup-key", SenderID: conv.CustomerID, SentAt: msTime(seedBaseMS),
	})
	require.NoError(t, err)
	require.True(t, dup)

	// 取号后不落库 → 空洞：下一个 seq 为 3，2 永久缺失。
	seq2, err := st.NextSeq(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, uint64(2), seq2)
	seq3 := seedMessage(t, st, conv.ID, conv.CustomerID, "third", msTime((seedBaseMS + 3000)))
	require.Equal(t, uint64(3), seq3)

	msgs, err := st.ListMessagesAfter(ctx, conv.ID, 0, 200)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	require.Equal(t, uint64(1), msgs[0].Seq)
	require.Equal(t, uint64(3), msgs[1].Seq, "空洞不回收、增量按 seq 升序")

	// limit+1 判据：limit=1 时返回 2 行，供调用方判 hasMore。
	page, err := st.ListMessagesAfter(ctx, conv.ID, 0, 1)
	require.NoError(t, err)
	require.Len(t, page, 2, "store 须多取一行供 hasMore 判定")
	page, err = st.ListMessagesAfter(ctx, conv.ID, 1, 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Equal(t, uint64(3), page[0].Seq)
	page, err = st.ListMessagesAfter(ctx, conv.ID, 3, 1)
	require.NoError(t, err)
	require.Empty(t, page)
}

// TestStore_NotificationIdempotency — N22 / N32：{event_id,target_user_id} 唯一索引判 dup；
// email_status / language 可回填；已读一律按 user_id 过滤（禁止跨用户改已读）。
func TestStore_NotificationIdempotency(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	u1, u2 := uuid.NewString(), uuid.NewString()
	eventID := uuid.NewString()

	mk := func(uid string) *model.Notification {
		return &model.Notification{
			UserID: uid, Type: model.NtfShipped, Title: "t", Body: "b",
			EventID: eventID, TargetUserID: uid, RefType: model.RefTypeOrder,
			EmailStatus: model.EmailPending, CreatedAt: msTime(seedBaseMS),
		}
	}
	insert := func(n *model.Notification) bool {
		results, err := st.InsertNotifications(ctx, []*model.Notification{n})
		require.NoError(t, err)
		require.Len(t, results, 1)
		return results[0].Dup
	}
	require.False(t, insert(mk(u1)))
	require.True(t, insert(mk(u1)), "重复消费不得产生重复站内消息")
	require.False(t, insert(mk(u2)), "不同收件人各一行（写扩散）")

	rows, err := st.FindNotificationsByEvent(ctx, eventID)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	require.NoError(t, st.SetEmailStatus(ctx, u1, eventID, model.EmailSent))
	lang := "zh"
	require.NoError(t, st.SetNotificationLanguages(ctx, []store.LanguageUpdate{{UserID: u1, EventID: eventID, Lang: &lang}}))
	rows, err = st.FindNotificationsByEvent(ctx, eventID)
	require.NoError(t, err)
	for _, r := range rows {
		if r.UserID == u1 {
			require.Equal(t, model.EmailSent, r.EmailStatus)
			require.NotNil(t, r.Language)
			require.Equal(t, "zh", *r.Language)
		} else {
			require.Equal(t, model.EmailPending, r.EmailStatus, "只改目标收件人")
			require.Nil(t, r.Language)
		}
	}

	// 未读数与已读归属。
	n, err := st.CountUnreadNotifications(ctx, u1)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	counts, err := st.CountUnreadNotificationsByUsers(ctx, []string{u1, u2, "missing"})
	require.NoError(t, err)
	require.Equal(t, int64(1), counts[u1])
	require.Equal(t, int64(1), counts[u2])
	require.Zero(t, counts["missing"], "无未读行的用户按零值处理")
	// FindNotificationsByEvent 无排序，rows[0] 不保证属 u1——显式挑 u1 的行，
	// 否则本断言随插入顺序漂移（曾偶发假绿/假红）。
	var u1Row model.Notification
	for _, r := range rows {
		if r.UserID == u1 {
			u1Row = r
		}
	}
	require.NotEmpty(t, u1Row.ID)
	ok, err := st.MarkNotificationRead(ctx, u2, u1Row.ID.Hex())
	require.NoError(t, err)
	require.False(t, ok, "非本人行不得置已读（防枚举 → 404）")
	n, err = st.CountUnreadNotifications(ctx, u1)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)

	ok, err = st.MarkNotificationRead(ctx, u1, u1Row.ID.Hex())
	require.NoError(t, err)
	require.True(t, ok)
	n, err = st.CountUnreadNotifications(ctx, u1)
	require.NoError(t, err)
	require.Equal(t, int64(0), n)

	affected, err := st.MarkAllNotificationsRead(ctx, u2)
	require.NoError(t, err)
	require.Equal(t, int64(1), affected)
	n, err = st.CountUnreadNotifications(ctx, u2)
	require.NoError(t, err)
	require.Equal(t, int64(0), n)
}

// TestStore_InboxCursor — N34 / §9.5：inbox 游标禁 skip、无重复无遗漏，
// 同毫秒 created_at 以 _id 决胜；类型 / 时间筛选与空页 next_cursor 亦在此锁定。
func TestStore_InboxCursor(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	uid := uuid.NewString()

	// 45 条 inbox，其中前 10 条同毫秒（_id 决胜）。
	const total = 45
	for i := range total {
		at := msTime(seedBaseMS + int64(i)*1000)
		if i < 10 {
			at = msTime(seedBaseMS)
		}
		n := &model.Notification{
			UserID: uid, Type: model.NtfDepositPaid, Title: fmt.Sprintf("t%d", i), Body: "b",
			EventID: uuid.NewString(), TargetUserID: uid, RefType: model.RefTypeOrder,
			EmailStatus: model.EmailNone, CreatedAt: at,
		}
		_, err := st.InsertNotifications(ctx, []*model.Notification{n})
		require.NoError(t, err)
	}

	var got []string
	cursor := ""
	pages := 0
	for {
		rows, next, err := st.ListNotifications(ctx, uid, store.NotificationFilter{}, cursor, 20)
		require.NoError(t, err)
		require.LessOrEqual(t, len(rows), 20)
		for _, r := range rows {
			got = append(got, r.ID.Hex())
		}
		pages++
		if next == "" {
			break
		}
		require.Less(t, pages, 10, "游标未推进（死循环）")
		cursor = next
	}
	require.Len(t, got, total, "无遗漏")
	seen := map[string]bool{}
	for _, id := range got {
		require.False(t, seen[id], "重复行 %s", id)
		seen[id] = true
	}
	require.Equal(t, 3, pages, "45 条 / 每页 20 → 3 页")

	// 倒序：created_at 降序，同毫秒按 _id 升序（索引 {user_id,created_at:-1,_id:1}）。
	rows, _, err := st.ListNotifications(ctx, uid, store.NotificationFilter{}, "", 100)
	require.NoError(t, err)
	require.Len(t, rows, total)
	for i := 1; i < len(rows); i++ {
		prev, cur := rows[i-1], rows[i]
		if prev.CreatedAt.Equal(cur.CreatedAt) {
			require.Less(t, prev.ID.Hex(), cur.ID.Hex(), "同毫秒须按 _id 升序决胜")
		} else {
			require.True(t, prev.CreatedAt.After(cur.CreatedAt), "created_at 须降序")
		}
	}

	// 类型与时间筛选。
	f := store.NotificationFilter{Type: model.NtfDepositPaid, From: msTime(seedBaseMS), To: msTime((seedBaseMS + 9000))}
	rows, _, err = st.ListNotifications(ctx, uid, f, "", 100)
	require.NoError(t, err)
	require.Len(t, rows, 10)
	f.Type = model.NtfShipped
	rows, _, err = st.ListNotifications(ctx, uid, f, "", 100)
	require.NoError(t, err)
	require.Empty(t, rows)
}

// TestStore_DeadLetterCursor — N34 / §9.5：死信游标禁 skip、无重复（UUID 主键、按 created_at 倒序），
// 且按消费组筛选只返回本组行。
func TestStore_DeadLetterCursor(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	for i := range 5 {
		dl := &model.DeadLetter{
			ID: uuid.NewString(), EventID: uuid.NewString(), EventType: "order.deposit.paid",
			Topic: "topic-x", ConsumerGroup: "notify-svc-order", Payload: "{}",
			RetryCount: 5, CreatedAt: msTime(seedBaseMS + int64(i)*1000),
		}
		_, err := st.InsertDeadLetter(ctx, dl)
		require.NoError(t, err)
	}
	var dlIDs []string
	cursor := ""
	for {
		rows, next, err := st.ListDeadLetters(ctx, "notify-svc-order", cursor, 2)
		require.NoError(t, err)
		for _, r := range rows {
			dlIDs = append(dlIDs, r.ID)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	require.Len(t, dlIDs, 5)
	require.Equal(t, 5, len(uniqueStrings(dlIDs)))
	other, _, err := st.ListDeadLetters(ctx, "notify-svc-coupon", "", 20)
	require.NoError(t, err)
	require.Empty(t, other)
}

// TestStore_HistoryCursor — N34 / §9.5：会话历史 seq 游标禁 skip、逐条递增不重复。
func TestStore_HistoryCursor(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	conv := seedConversation(t, st, uuid.NewString(), uuid.NewString())
	for i := range 7 {
		seedMessage(t, st, conv.ID, conv.CustomerID, fmt.Sprintf("m%d", i), msTime(seedBaseMS+int64(i)*1000))
	}
	var seqs []uint64
	after := uint64(0)
	for {
		rows, err := st.ListMessagesAfter(ctx, conv.ID, after, 3)
		require.NoError(t, err)
		if len(rows) == 0 {
			break
		}
		n := min(len(rows), 3)
		for _, r := range rows[:n] {
			seqs = append(seqs, r.Seq)
		}
		if len(rows) <= 3 {
			break
		}
		after = rows[n-1].Seq
	}
	require.Equal(t, []uint64{1, 2, 3, 4, 5, 6, 7}, seqs)
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// TestStore_UnreadAggregate — N39 / N40：未读一律取实际 messages
// （seq > last_read_seq && sender_id != 本人），跨本人全部会话汇总、不局限当前页；
// 永久空洞、TTL 清理与本人消息均不计。
func TestStore_UnreadAggregate(t *testing.T) {
	st, client, dbName := newStore(t)
	ctx := context.Background()
	// me 取销售侧：一客一会话（customer_id 唯一），只有销售才可能有多条会话。
	me := uuid.NewString()
	custA, custB, custC := uuid.NewString(), uuid.NewString(), uuid.NewString()

	// 会话 A：客户发 seq 1、3（2 为永久空洞），我（销售）发 seq 4。
	convA := seedConversation(t, st, custA, me)
	require.NoError(t, st.TouchConversation(ctx, store.ConversationTouch{
		ConvID: convA.ID, At: msTime(seedBaseMS), SenderID: custA, Seq: 0}))
	for _, spec := range []struct {
		seq    uint64
		sender string
		at     int64
	}{{1, custA, seedBaseMS}, {3, custA, (seedBaseMS + 2000)}, {4, me, (seedBaseMS + 3000)}} {
		_, err := st.InsertMessage(ctx, &model.Message{
			ConversationID: convA.ID, Seq: spec.seq, Kind: model.KindText, Payload: "x",
			ClientMsgID: fmt.Sprintf("a%d", spec.seq), SenderID: spec.sender, SentAt: msTime(spec.at),
		})
		require.NoError(t, err)
	}
	// 会话 B：客户发 seq 1、2，位点已推进到 1 → 未读 1。
	convB := seedConversation(t, st, custB, me)
	seedMessage(t, st, convB.ID, custB, "b1", msTime((seedBaseMS + 4000)))
	seedMessage(t, st, convB.ID, custB, "b2", msTime((seedBaseMS + 5000)))
	require.NoError(t, st.AdvanceReadSeq(ctx, convB.ID, me, 1))

	// 会话 C：消息被 TTL 清空（直接删），会话仍可见、未读 0。
	convC := seedConversation(t, st, custC, me)
	seedMessage(t, st, convC.ID, custC, "c1", msTime((seedBaseMS + 6000)))
	_, err := client.Database(dbName).Collection(model.CollMessages).
		DeleteMany(ctx, bson.M{"conversation_id": convC.ID})
	require.NoError(t, err)

	counts, err := st.UnreadCounts(ctx, me, []string{convA.ID, convB.ID, convC.ID})
	require.NoError(t, err)
	require.Equal(t, int64(2), counts[convA.ID], "空洞不计、本人消息不计")
	require.Equal(t, int64(1), counts[convB.ID])
	require.Equal(t, int64(0), counts[convC.ID], "TTL 清空后未读 0")

	// 跨会话汇总：只传当前页的一个会话也须返回全部三个会话的合计。
	total, err := st.ConversationUnread(ctx, me)
	require.NoError(t, err)
	require.Equal(t, int64(3), total, "不得只汇总当前分页")

	// 空 convIDs 不得默认为全部（UnreadCounts 是页内接口）。
	empty, err := st.UnreadCounts(ctx, me, nil)
	require.NoError(t, err)
	require.Empty(t, empty)

	// 会话列表：TTL 清空的会话仍返回、排序置后。
	convs, _, err := st.ListConversations(ctx, me, "", 20)
	require.NoError(t, err)
	require.Len(t, convs, 3)
	require.Equal(t, convC.ID, convs[len(convs)-1].ID, "无实际消息的会话排序置后")

	latest, err := st.LatestMessages(ctx, []string{convA.ID, convB.ID, convC.ID})
	require.NoError(t, err)
	require.Len(t, latest, 2, "TTL 清空的会话无最新行")
	require.Equal(t, uint64(4), latest[convA.ID].Seq)
	require.Equal(t, uint64(2), latest[convB.ID].Seq)
}

// TestStore_LatestMessagesTieBreak — N39：实际最新行按 (sent_at, seq) 决胜——
// 先取号后取号但逆序落库、以及同 sent_at 两行，都不得只看 seq 或只看时间。
func TestStore_LatestMessagesTieBreak(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	conv := seedConversation(t, st, uuid.NewString(), uuid.NewString())

	// 同 sent_at：seq 大者胜。
	for _, seq := range []uint64{1, 2} {
		_, err := st.InsertMessage(ctx, &model.Message{
			ConversationID: conv.ID, Seq: seq, Kind: model.KindText, Payload: fmt.Sprintf("s%d", seq),
			ClientMsgID: fmt.Sprintf("k%d", seq), SenderID: conv.CustomerID, SentAt: msTime(seedBaseMS),
		})
		require.NoError(t, err)
	}
	// 逆序落库：seq=3 但 sent_at 更早 → 最新行仍是 seq=2。
	_, err := st.InsertMessage(ctx, &model.Message{
		ConversationID: conv.ID, Seq: 3, Kind: model.KindText, Payload: "s3",
		ClientMsgID: "k3", SenderID: conv.CustomerID, SentAt: msTime((seedBaseMS - 1000)),
	})
	require.NoError(t, err)

	latest, err := st.LatestMessages(ctx, []string{conv.ID})
	require.NoError(t, err)
	require.Equal(t, uint64(2), latest[conv.ID].Seq, "按 (sent_at, seq) 决胜")

	// 缓存不得覆盖真实消息（N39）：conv 的 last_message_at 缓存被写成比其真实最新行更晚的时刻，
	// 另建一个真实消息比 conv 真实最新行更晚的会话（同一销售、可见于同一列表）。列表若按缓存排序
	// 会把 conv 排前；按实际消息排序则 conv2 排前——单会话下两种口径无法区分（曾只有 Len==1 的永真断言）。
	conv2 := seedConversation(t, st, uuid.NewString(), conv.SalesID)
	seedMessage(t, st, conv2.ID, conv2.CustomerID, "newer-actual", msTime((seedBaseMS + 20000)))
	stale := "cache-newer-than-actual"
	require.NoError(t, st.TouchConversation(ctx, store.ConversationTouch{
		ConvID: conv.ID, Summary: &stale, At: msTime((seedBaseMS + 100000)), SenderID: conv.CustomerID, Seq: 1}))
	convs, _, err := st.ListConversations(ctx, conv.SalesID, "", 20)
	require.NoError(t, err)
	require.Len(t, convs, 2)
	require.Equal(t, conv2.ID, convs[0].ID, "列表按实际最新行排序：缓存写得更晚的 conv 不得排前")
	require.Equal(t, conv.ID, convs[1].ID)
}

// TestStore_ProcessedEventsAndDeadLetter — N37 / OB7：幂等标记首次 true、重复 false；
// 死信以 event_id 唯一索引容忍重投不新增行；GetDeadLetter 不存在 → ErrNotFound。
func TestStore_ProcessedEventsAndDeadLetter(t *testing.T) {
	st, client, dbName := newStore(t)
	ctx := context.Background()
	eventID := uuid.NewString()

	processed, err := st.IsProcessed(ctx, eventID)
	require.NoError(t, err)
	require.False(t, processed)
	first, err := st.MarkProcessed(ctx, eventID, "order.deposit.paid")
	require.NoError(t, err)
	require.True(t, first)
	first, err = st.MarkProcessed(ctx, eventID, "order.deposit.paid")
	require.NoError(t, err)
	require.False(t, first, "重复键容忍")
	processed, err = st.IsProcessed(ctx, eventID)
	require.NoError(t, err)
	require.True(t, processed)

	errMsg := "smtp: 550 mailbox unavailable"
	dl := &model.DeadLetter{
		ID: uuid.NewString(), EventID: eventID, EventType: "order.bl.generated",
		Topic: "topic-x", ConsumerGroup: "notify-svc-order",
		// payload / trace_context 落为子文档（OR20 ④「payload JSON」「trace_context JSON」）。
		Payload:      bson.M{"event_id": "x", "big": int64(9007199254740993), "tags": bson.A{"a", "b"}},
		ErrorMessage: &errMsg,
		TraceContext: bson.M{"traceparent": "00-abc-def-01", "tracestate": "vendor=k=v"},
		RetryCount:   5,
		CreatedAt:    msTime(seedBaseMS),
	}
	dup, err := st.InsertDeadLetter(ctx, dl)
	require.NoError(t, err)
	require.False(t, dup)
	dup, err = st.InsertDeadLetter(ctx, dl)
	require.NoError(t, err)
	require.True(t, dup, "重投按 event_id 幂等、不新增行")

	got, err := st.GetDeadLetter(ctx, dl.ID)
	require.NoError(t, err)
	require.Equal(t, dl.Payload, got.Payload, "子文档往返无损（含 int64 精度）")
	require.Equal(t, dl.TraceContext, got.TraceContext)
	require.Equal(t, 5, got.RetryCount)
	require.NotNil(t, got.ErrorMessage)
	require.Equal(t, errMsg, *got.ErrorMessage)

	// 子文档可在库内按字段查询（MySQL 侧 JSON 列的等效能力）；文本串做不到这一点。
	n, err := client.Database(dbName).Collection(model.CollConsumerDeadLetter).
		CountDocuments(ctx, bson.M{"payload.event_id": "x"})
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "payload 须是可按字段查询的子文档")

	// 存量文本行（2026-11-26 前的落库形态）照常读回，由 service 归一为 JSON 值。
	legacy := &model.DeadLetter{
		ID: uuid.NewString(), EventID: uuid.NewString(), EventType: "order.shipped",
		Topic: "topic-x", ConsumerGroup: "notify-svc-order", Payload: `{"event_id":"legacy"}`,
		TraceContext: "00-legacy-def-01", RetryCount: 5, CreatedAt: msTime(seedBaseMS),
	}
	_, err = st.InsertDeadLetter(ctx, legacy)
	require.NoError(t, err)
	lgot, err := st.GetDeadLetter(ctx, legacy.ID)
	require.NoError(t, err)
	require.Equal(t, `{"event_id":"legacy"}`, lgot.Payload)
	require.Equal(t, "00-legacy-def-01", lgot.TraceContext)

	_, err = st.GetDeadLetter(ctx, uuid.NewString())
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetConversation(ctx, uuid.NewString())
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.FindMessageByClientMsgID(ctx, uuid.NewString(), "nope")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// TestStore_TouchConversationFailureIsIsolated — N27 ③：缓存更新失败不回滚已落库消息、
// 不回收序号；发送方位点以 max 推进（N42 ②）。
func TestStore_TouchConversationFailureIsIsolated(t *testing.T) {
	st, _, _ := newStore(t)
	ctx := context.Background()
	conv := seedConversation(t, st, uuid.NewString(), uuid.NewString())
	seq := seedMessage(t, st, conv.ID, conv.CustomerID, "x1", msTime(seedBaseMS))

	got, err := st.GetConversation(ctx, conv.ID)
	require.NoError(t, err)
	require.Equal(t, seq, got.Participants[0].LastReadSeq, "发送方位点推进到新 seq")
	require.Equal(t, uint64(0), got.Participants[1].LastReadSeq)
	require.NotNil(t, got.LastMessage)
	require.Equal(t, "mx1", *got.LastMessage)
	require.NotNil(t, got.LastMessageAt)

	// 对不存在的会话更新缓存 → 报错，但已落库消息不受影响。
	summary := "s"
	err = st.TouchConversation(ctx, store.ConversationTouch{
		ConvID: uuid.NewString(), Summary: &summary, At: msTime(seedBaseMS), SenderID: conv.CustomerID, Seq: 9})
	require.Error(t, err)
	msgs, err := st.ListMessagesAfter(ctx, conv.ID, 0, 200)
	require.NoError(t, err)
	require.Len(t, msgs, 1, "缓存失败不回滚消息")
}
