//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// TestConsumer_DuplicateDeliveryIdempotent — N22 / N32 / N37：同一 event_id 投递两次
// → notifications 1 行、processed_events 1 行、commit 两次、handler 只执行一次；
// inbox 行 language 经目录解析回填持久化。
func TestConsumer_DuplicateDeliveryIdempotent(t *testing.T) {
	a := newApp(t)
	const uid = "aaaaaaaa-1111-4111-8111-111111111111"
	a.seedUser(uid, jwtx.RoleSales, "", "user@example.com")
	const evID = "ev-dup-1"
	payload := map[string]any{"event_id": evID, "order_id": "ord-1", "target_user_ids": []string{uid}}

	c1, err := a.deliverEventWithCommit("order.shipped", evID, payload)
	require.NoError(t, err)
	require.Equal(t, 1, c1)
	c2, err := a.deliverEventWithCommit("order.shipped", evID, payload)
	require.NoError(t, err)
	require.Equal(t, 1, c2, "重复投递仍须 commit 推进位点")

	require.Equal(t, int64(1), a.countDocs(model.CollNotifications, bson.M{"event_id": evID}))
	require.Equal(t, int64(1), a.countDocs(model.CollProcessedEvents, bson.M{"event_id": evID}))
	_, calls := a.mailer.snapshot()
	require.Equal(t, 1, calls, "handler 只执行一次（邮件事件以发信次数为判据）")

	rows := a.notificationRows(evID)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].Language, "language 须经目录解析回填")
	require.Equal(t, "en", *rows[0].Language)
	require.Equal(t, model.EmailSent, rows[0].EmailStatus)
}

// TestEmailFailure_DeadLetter_Replay — N20 / N22 / OR20 ④：邮件失败 5 次耗尽 → 死信 →
// 人工重放成功；再次重放不重复发信。另覆盖 #16 过期附件的重放降级。
func TestEmailFailure_DeadLetter_Replay(t *testing.T) {
	a := newApp(t)
	const uid = "aaaaaaaa-1111-4111-8111-111111111111"
	a.seedUser(uid, jwtx.RoleSales, "", "user@example.com")
	a.mailer.setFailN(5) // 前 5 次（即首轮全部尝试）失败

	const evID = "ev-fail-1"
	payload := map[string]any{"event_id": evID, "order_id": "ord-1", "target_user_ids": []string{uid}}
	commits, err := a.deliverEventWithCommit("order.shipped", evID, payload)
	require.NoError(t, err, "耗尽后仍 commit，不阻塞后续消费")
	require.Equal(t, 1, commits)

	a.waitDeadLetter(1)
	require.Equal(t, int64(1), a.deadLetterCount())

	// OR20 ④：经真实 Processor 落库的死信行，REST 下发的 payload 是 JSON 对象（库内为子文档，
	// 可按字段查），trace_context 在消息无 traceparent 头时为 null。
	n, err := a.client.Database(a.dbName).Collection(model.CollConsumerDeadLetter).
		CountDocuments(context.Background(), bson.M{"payload.event_id": evID})
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "payload 须落为可按字段查询的子文档")
	const admin = "ffffffff-6666-4666-8666-666666666666"
	a.seedUser(admin, jwtx.RoleSeniorAdmin, "", "admin@example.com")
	code, m := getJSON(t, a, "/api/v1/admin/ops/notify-svc/dead-letters", admin, jwtx.RoleSeniorAdmin)
	require.Equal(t, 200, code)
	row := m["items"].([]any)[0].(map[string]any)
	require.Equal(t, map[string]any{"event_id": evID, "order_id": "ord-1", "target_user_ids": []any{uid}}, row["payload"])
	require.Nil(t, row["trace_context"], "无 traceparent 头 → null")
	rows := a.notificationRows(evID)
	require.Len(t, rows, 1)
	require.Equal(t, model.EmailPending, rows[0].EmailStatus, "失败保留 pending")

	dls, _, err := a.store.ListDeadLetters(context.Background(), "", "", 20)
	require.NoError(t, err)
	require.Len(t, dls, 1)

	// 重放：mailer 已恢复（failN=5 已用尽）→ 发信成功、置 sent
	res, err := a.svc.ReplayDeadLetter(context.Background(), "admin-1", dls[0].ID)
	require.NoError(t, err)
	require.True(t, res.Replayed)
	require.False(t, res.Degraded)
	rows = a.notificationRows(evID)
	require.Equal(t, model.EmailSent, rows[0].EmailStatus)
	_, calls := a.mailer.snapshot()
	require.Equal(t, 6, calls, "5 次失败 + 重放 1 次成功")

	// 再次重放：sent 不重发（N22）
	res2, err := a.svc.ReplayDeadLetter(context.Background(), "admin-1", dls[0].ID)
	require.NoError(t, err)
	require.True(t, res2.Replayed)
	_, calls2 := a.mailer.snapshot()
	require.Equal(t, 6, calls2, "sent 判据防重复发信")

	t.Run("bl_expired_first_consume_then_degraded_replay", func(t *testing.T) {
		b := newApp(t, withNow(func() time.Time { return time.UnixMilli(1764115200000).UTC() }))
		b.seedUser(uid, jwtx.RoleCustomer, "", "cust@example.com")
		const blEv = "ev-bl-1"
		blPayload := map[string]any{
			"event_id": blEv, "order_id": "ord-2", "target_user_ids": []string{uid},
			"bl_download_url": "http://127.0.0.1:1/bl.pdf?X-Amz-Signature=supersecret",
			"url_expires_at":  "2020-01-01T00:00:00Z",
		}
		_, err := b.deliverEventWithCommit("order.bl.generated", blEv, blPayload)
		require.NoError(t, err)
		b.waitDeadLetter(1)
		_, calls := b.mailer.snapshot()
		require.Equal(t, 0, calls, "过期且非重放：不得发无附件邮件")
		rows := b.notificationRows(blEv)
		require.Equal(t, model.EmailPending, rows[0].EmailStatus)

		dls, _, err := b.store.ListDeadLetters(context.Background(), "", "", 20)
		require.NoError(t, err)
		require.Len(t, dls, 1)
		res, err := b.svc.ReplayDeadLetter(context.Background(), "admin-1", dls[0].ID)
		require.NoError(t, err)
		require.True(t, res.Replayed)
		require.True(t, res.Degraded, "重放降级为无附件邮件")
		mails, _ := b.mailer.snapshot()
		require.Len(t, mails, 1)
		require.Nil(t, mails[0].Attachment)
		require.Contains(t, mails[0].Body, "order detail page")
	})
}
