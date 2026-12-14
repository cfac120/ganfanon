//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestSeedData_FreshSurvivesTTLSweep 锁定根因：messages.sent_at 有 180 天 TTL（N35），
// 过期种子行会被 MongoDB TTL 监视器删除。此前种子用固定过去时间戳，超出 TTL 窗口后在 CI 时序下
// 偶发被删（TestLatestMessagesPipelines_NoBlockingSort 返回空 map）。本测试把 TTL 监视器加速到 1s，
// 证明：过期行（now-382d）被删、新鲜行（seedBaseMS）存活——即种子时间戳必须新鲜。
func TestSeedData_FreshSurvivesTTLSweep(t *testing.T) {
	st, mc, dbName := newStore(t)
	ctx := context.Background()
	db := mc.Database(dbName)
	// setParameter 须对 admin 库以 root 执行（应用账号无权）。
	rootURI := fmt.Sprintf("mongodb://%s:%s@%s:%d/admin?authSource=admin", mongoRootUser, mongoRootPass, mongoHost, mongoPort)
	rootCli, err := mongo.Connect(options.Client().ApplyURI(rootURI))
	require.NoError(t, err)
	t.Cleanup(func() { _ = rootCli.Disconnect(ctx) })
	require.NoError(t, rootCli.Database("admin").RunCommand(ctx, bson.D{
		{Key: "setParameter", Value: 1},
		{Key: "ttlMonitorSleepSecs", Value: 1},
	}).Err(), "加速 TTL 监视器")

	const conv = "ttl-seed-conv"
	coll := db.Collection(model.CollMessages)
	expired := time.Now().UTC().Add(-382 * 24 * time.Hour) // 远超 180 天 TTL
	_, err = st.InsertMessage(ctx, &model.Message{
		ConversationID: conv, Seq: 1, Kind: model.KindText, Payload: "old",
		ClientMsgID: "ttl-old", SenderID: "s", SentAt: expired,
	})
	require.NoError(t, err)
	_, err = st.InsertMessage(ctx, &model.Message{
		ConversationID: conv, Seq: 2, Kind: model.KindText, Payload: "fresh",
		ClientMsgID: "ttl-fresh", SenderID: "s", SentAt: msTime(seedBaseMS),
	})
	require.NoError(t, err)

	count := func(seq uint64) int64 {
		n, err := coll.CountDocuments(ctx, bson.M{"conversation_id": conv, "seq": seq})
		require.NoError(t, err)
		return n
	}
	// 过期行须在若干次 TTL 扫描内被删除；新鲜行始终存活。
	require.Eventually(t, func() bool { return count(1) == 0 }, 15*time.Second, 500*time.Millisecond,
		"过期种子行（now-382d）应被 TTL 监视器删除")
	require.Equal(t, int64(1), count(2), "新鲜种子行（seedBaseMS）必须存活——种子时间戳新鲜即不受 TTL 影响")
}
