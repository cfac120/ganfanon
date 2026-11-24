//go:build integration

package integration

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newS3Client 测试用原生 S3 客户端（直传对象 / 确保桶存在）。
func newS3Client(t *testing.T) *s3.Client {
	t.Helper()
	addr := RustFS(t)
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(rustfsKey, rustfsSecret, "")),
	)
	require.NoError(t, err)
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("http://" + addr)
		o.UsePathStyle = true
	})
}

func ensureBucket(t *testing.T, c *s3.Client, bucket string) {
	t.Helper()
	_, _ = c.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	// RustFS 桶创建一致性等待（HeadBucket 轮询直至可见）。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, err := c.HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String(bucket)})
		if err == nil {
			return
		}
		_, _ = c.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("bucket %s not visible after create", bucket)
}

// TestMedia_RealRustFS — FF4 / FF8 / GC29 / GC39：真实直传回流复核 + MIME/大小
// 门禁 + 失败删除 + GC29a DECR 归属 uploaded_by + 24h 清理 CAS。
func TestMedia_RealRustFS(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	s3c := newS3Client(t)
	ensureBucket(t, s3c, "itest-order-media")

	// 订单推进到 QC_PASSED（供 bl 预签名）。
	id := app.createTestOrder(t)
	_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'QC_PASSED', inspector_id = 'i1', qc_passed_at = NOW(3) WHERE id = ?`, id)
	require.NoError(t, err)

	t.Run("BL 直传回流 → SHIPPED + #16/#17", func(t *testing.T) {
		_, err := app.ful.BookShipment(ctx, id, model.Actor{UserID: "s1", Role: "sales"}, fulfillment.ShipmentInput{
			VesselName: "EVER GIVEN", VoyageNo: "V001", ContainerNo: "CSLU1234567", Etd: time.Now().UTC().Add(24 * time.Hour),
		})
		require.NoError(t, err)
		res, err := app.media.Presign(ctx, id, model.Actor{UserID: "s1", Role: "sales"}, "bl", "application/pdf")
		require.NoError(t, err)
		// 直传 PDF（≤20MB）。
		_, err = s3c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("itest-order-media"), Key: aws.String(res.ObjectKey),
			Body: bytes.NewReader([]byte("%PDF-1.4 test")), ContentType: aws.String("application/pdf"),
		})
		require.NoError(t, err)
		view, err := app.ful.SubmitBL(ctx, id, model.Actor{UserID: "s1", Role: "sales"}, res.ObjectKey)
		require.NoError(t, err)
		assert.Equal(t, "SHIPPED", view.Status)
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderBlGenerated'`, id))
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderShipped'`, id))
		var usable bool
		require.NoError(t, app.db.QueryRowContext(ctx, `SELECT usable FROM order_media WHERE object_key = ?`, res.ObjectKey).Scan(&usable))
		assert.True(t, usable)
		// 重放 → 409 不重复事件。
		_, err = app.ful.SubmitBL(ctx, id, model.Actor{UserID: "s1", Role: "sales"}, res.ObjectKey)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderBlGenerated'`, id))
	})

	t.Run("MIME 不符 → 拒绝 + 删除对象 + 失败判定", func(t *testing.T) {
		ensureBucket(t, s3c, "itest-order-media")
		id2 := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'QC_PASSED', inspector_id = 'i1' WHERE id = ?`, id2)
		require.NoError(t, err)
		res, err := app.media.Presign(ctx, id2, model.Actor{UserID: "s1", Role: "sales"}, "bl", "application/pdf")
		require.NoError(t, err)
		_, err = s3c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("itest-order-media"), Key: aws.String(res.ObjectKey),
			Body: bytes.NewReader([]byte("not a pdf")), ContentType: aws.String("image/png"),
		})
		require.NoError(t, err)
		_, err = app.ful.SubmitBL(ctx, id2, model.Actor{UserID: "s1", Role: "sales"}, res.ObjectKey)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
		var usable bool
		var judged bool
		require.NoError(t, app.db.QueryRowContext(ctx, `SELECT usable, judged_at IS NOT NULL FROM order_media WHERE object_key = ?`, res.ObjectKey).Scan(&usable, &judged))
		assert.False(t, usable)
		assert.True(t, judged, "失败判定写 judged_at")
		_, err = s3c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("itest-order-media"), Key: aws.String(res.ObjectKey)})
		assert.Error(t, err, "不合规对象必须删除")
	})

	t.Run("预签与回流不同用户 → DECR 命中 uploaded_by", func(t *testing.T) {
		ensureBucket(t, s3c, "itest-order-media")
		id3 := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'IN_PRODUCTION', inspector_id = 'i1' WHERE id = ?`, id3)
		require.NoError(t, err)
		// i1 预签后改派 i2，由 i2 回流，验证 DECR 归属预签发行人。
		res, err := app.media.Presign(ctx, id3, model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
		require.NoError(t, err)
		pendKey := "upload:presign_pend:i1"
		before, _ := app.rdb.Get(ctx, pendKey).Int()
		_, err = s3c.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String("itest-order-media"), Key: aws.String(res.ObjectKey),
			Body: bytes.NewReader([]byte("png-data")), ContentType: aws.String("image/png"),
		})
		require.NoError(t, err)
		_, err = app.db.ExecContext(ctx, `UPDATE orders SET inspector_id = 'i2', version = version + 1 WHERE id = ?`, id3)
		require.NoError(t, err)
		_, err = app.ful.RecordQC(ctx, id3, model.Actor{UserID: "i2", Role: "inspector"}, fulfillment.QCInput{
			Result: "passed", ReportObjectKeys: []string{res.ObjectKey},
		})
		require.NoError(t, err)
		after, _ := app.rdb.Get(ctx, pendKey).Int()
		assert.Equal(t, before-1, after, "DECR 命中预签发行人 i1 而非回流人 i2")
	})

	t.Run("24h 清理 CAS 认领 + 成功删行", func(t *testing.T) {
		id4 := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'IN_PRODUCTION', inspector_id = 'i1' WHERE id = ?`, id4)
		require.NoError(t, err)
		res, err := app.media.Presign(ctx, id4, model.Actor{UserID: "i1", Role: "inspector"}, "qc_report", "image/png")
		require.NoError(t, err)
		// 登记时间回拨 25h（模拟未回流过期）。
		_, err = app.db.ExecContext(ctx, `UPDATE order_media SET created_at = ? WHERE object_key = ?`, time.Now().Add(-25*time.Hour), res.ObjectKey)
		require.NoError(t, err)
		// 清理按生产语义可重试（基础设施瞬态失败保留行待下轮）。
		var remaining int64 = 1
		for range 5 {
			if err := app.media.CleanupExpired(ctx); err != nil {
				t.Logf("media cleanup retry after transient failure: %v", err)
			}
			remaining = countRows(t, app.db, `SELECT COUNT(*) FROM order_media WHERE object_key = ?`, res.ObjectKey)
			if remaining == 0 {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		assert.Equal(t, int64(0), remaining)
	})
}

// TestStuck_FourTiers — EV8：四档计时起点 + Gauge 逐轮 Set + PENDING 自动取消 +
// OR20③ stuck_since 分支取值。
func TestStuck_FourTiers(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	now := time.Now().UTC()
	// 四档各造一行满足阈值。
	seedOrder(t, app.db, "st-p", "ORD-ST-P", "PENDING", "100.00", now.Add(-72*time.Hour))
	seedOrder(t, app.db, "st-s", "ORD-ST-S", "SOURCING", "100.00", now.Add(-200*time.Hour))
	_, err := app.db.ExecContext(ctx, `UPDATE orders SET sourcing_at = ? WHERE id = 'st-s'`, now.Add(-100*time.Hour))
	require.NoError(t, err)
	seedOrder(t, app.db, "st-r", "ORD-ST-R", "SOURCING_REVIEW", "100.00", now.Add(-100*time.Hour))
	_, err = app.db.ExecContext(ctx, `UPDATE orders SET sourcing_review_at = ? WHERE id = 'st-r'`, now.Add(-30*time.Hour))
	require.NoError(t, err)
	seedShipped(t, app, "st-sh")

	lw := order.NewLeaderWorker(app.deps, app.rdb, "itest-leader", app.saga, app.media)
	require.NoError(t, lw.RunOnce(ctx))

	fams, err := app.reg.Gather()
	require.NoError(t, err)
	gauges := map[string]float64{}
	for _, f := range fams {
		if f.GetName() == "order_stuck_count" {
			for _, m := range f.GetMetric() {
				for _, lp := range m.GetLabel() {
					if lp.GetName() == "status" {
						gauges[lp.GetValue()] = m.GetGauge().GetValue()
					}
				}
			}
		}
	}
	assert.Equal(t, float64(1), gauges["SOURCING"])
	assert.Equal(t, float64(1), gauges["SOURCING_REVIEW"])
	assert.Equal(t, float64(1), gauges["SHIPPED"])
	// PENDING 自动取消（复用 OR7）。
	var status string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = 'st-p'`).Scan(&status))
	assert.Equal(t, "CANCELLED", status)

	// 运维列表 stuck_since 分支取值 + 排序。
	items, total, err := app.orders.ListStuckOrders(ctx, 1, 20)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, total, int64(1))
	shippedFound := false
	for _, it := range items {
		if it.Status == model.StatusShipped {
			shippedFound = true
			assert.Equal(t, "st-sh", it.OrderID)
		}
	}
	require.True(t, shippedFound, "须含 SHIPPED 档，否则排序断言零次执行")
}
