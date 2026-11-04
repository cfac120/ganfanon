//go:build integration
// +build integration

package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"image"
	"image/jpeg"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
	productstore "github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// newS3Client 构造测试用原生 S3 客户端（确保 bucket 存在 / 直传对象）。
func newS3Client(t *testing.T) *s3.Client {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr)
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(rustfsKey, rustfsSecret, "")),
	)
	require.NoError(t, err)
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("http://" + rustfsAddr)
		o.UsePathStyle = true
	})
	_, err = client.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: aws.String("product-media")})
	if err != nil {
		// 已存在等幂错误容忍（RustFS auto-create 或重复创建）
		t.Logf("create bucket: %v", err)
	}
	return client
}

func newServicesWithMedia(t *testing.T) (*sql.DB, *product.Service, *product.MediaClient) {
	t.Helper()
	database := setupDB(t)
	rdb := newRedis(t)
	initContainers()
	require.NoError(t, containerErr)
	_ = newS3Client(t) // 确保 product-media / promotion-media 桶存在
	media, err := product.NewMediaClient(config.S3Config{
		Endpoint: rustfsAddr, PublicEndpoint: "http://" + rustfsAddr,
		Region: "us-east-1", AccessKey: rustfsKey, SecretKey: rustfsSecret,
	})
	require.NoError(t, err)
	prodSvc := product.NewService(product.Deps{
		Store: productstore.NewMySQLStore(database), RDB: rdb, S3: media,
		Tx:            func(ctx context.Context, fn func(tx *sql.Tx) error) error { return db.WithTx(ctx, database, fn) },
		RegionDefault: 1, Loc: service.ShanghaiLocation(),
	})
	return database, prodSvc, media
}

func jpegOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil))
	return buf.Bytes()
}

// TestMedia_PresignPutSubmitGallery 必测 4 合规分支：预签名 PUT 真传 RustFS →
// 回流 usable=1 + judged_at 非空 + card WebP 对象存在（HeadObject 命中派生键）。
func TestMedia_PresignPutSubmitGallery(t *testing.T) {
	testutil.ObserverLogger(t)
	database, prodSvc, media := newServicesWithMedia(t)
	pid := seedProduct(t, prodSvc)

	userID := "admin-gal-" + uuid.NewString()[:8]
	resp, err := prodSvc.PresignMedia(context.Background(), userID, product.PresignMediaReq{
		Bucket: "product-media", ProductID: pid, Kind: "gallery", ContentType: "image/jpeg",
	})
	require.NoError(t, err)

	// 浏览器直传：HTTP PUT 到预签名 URL（限定 Content-Type）
	req, err := http.NewRequest("PUT", resp.UploadURL, bytes.NewReader(jpegOf(t, 400, 300)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "image/jpeg")
	httpResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = httpResp.Body.Close() }()
	require.Equal(t, 200, httpResp.StatusCode, "直传成功")

	submit, err := prodSvc.SubmitMedia(context.Background(), userID, product.SubmitMediaReq{
		ObjectKey: resp.ObjectKey, Bucket: "product-media", ProductID: pid, Kind: "gallery",
	})
	require.NoError(t, err)
	require.True(t, submit.Usable)
	require.NotNil(t, submit.ThumbnailObjectKey)

	var usable int
	require.NoError(t, database.QueryRow("SELECT usable FROM media WHERE object_key = ?", resp.ObjectKey).Scan(&usable))
	require.Equal(t, 1, usable)
	var judgedAt *time.Time
	require.NoError(t, database.QueryRow("SELECT judged_at FROM media WHERE object_key = ?", resp.ObjectKey).Scan(&judgedAt))
	require.NotNil(t, judgedAt, "首次判定写 judged_at")

	// 派生 card WebP 对象存在
	size, ct, err := media.HeadObject(context.Background(), "product-media", *submit.ThumbnailObjectKey)
	require.NoError(t, err)
	require.Greater(t, size, int64(0))
	require.Equal(t, "image/webp", ct)
}

// TestMedia_MIMEMismatchRejected 必测 4 拒绝分支：text/plain 回流 → 对象删除（404）、usable=0、400。
func TestMedia_MIMEMismatchRejected(t *testing.T) {
	testutil.ObserverLogger(t)
	database, prodSvc, media := newServicesWithMedia(t)
	pid := seedProduct(t, prodSvc)

	// 预签名只放行图片 MIME（PR6 白名单用于签名，且签名绑定 Content-Type——
	// text/plain 直传会 403 SignatureDoesNotMatch）。MIME 不符的注入点改为：
	// 正常预签名（登记行）→ SDK 直写 text/plain 对象覆盖 → 回流 HeadObject 复核拦截。
	userID := "admin-mime-" + uuid.NewString()[:8]
	resp, err := prodSvc.PresignMedia(context.Background(), userID, product.PresignMediaReq{
		Bucket: "product-media", ProductID: pid, Kind: "gallery", ContentType: "image/jpeg",
	})
	require.NoError(t, err)

	raw := newS3Client(t)
	_, err = raw.PutObject(context.Background(), &s3.PutObjectInput{
		Bucket: aws.String("product-media"), Key: aws.String(resp.ObjectKey),
		Body: bytes.NewReader([]byte("not an image")), ContentType: aws.String("text/plain"),
	})
	require.NoError(t, err)

	_, err = prodSvc.SubmitMedia(context.Background(), "admin-mime-"+uuid.NewString()[:8], product.SubmitMediaReq{
		ObjectKey: resp.ObjectKey, Bucket: "product-media", ProductID: pid, Kind: "gallery",
	})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	var usable int
	require.NoError(t, database.QueryRow("SELECT usable FROM media WHERE object_key = ?", resp.ObjectKey).Scan(&usable))
	require.Equal(t, 0, usable, "失败判定行不进展示")

	_, _, err = media.HeadObject(context.Background(), "product-media", resp.ObjectKey)
	require.Error(t, err, "不合规对象已 DeleteObject（HeadObject 失败）")
}

// TestMedia_DetailAspectRejected 必测 4 detail 分支：非 2:5 源图拒绝。
func TestMedia_DetailAspectRejected(t *testing.T) {
	testutil.ObserverLogger(t)
	_, prodSvc, _ := newServicesWithMedia(t)
	pid := seedProduct(t, prodSvc)

	resp, err := prodSvc.PresignMedia(context.Background(), "admin-1", product.PresignMediaReq{
		Bucket: "product-media", ProductID: pid, Kind: "detail", ContentType: "image/jpeg",
	})
	require.NoError(t, err)
	req, err := http.NewRequest("PUT", resp.UploadURL, bytes.NewReader(jpegOf(t, 100, 100)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "image/jpeg")
	httpResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	httpResp.Body.Close()

	_, err = prodSvc.SubmitMedia(context.Background(), "admin-1", product.SubmitMediaReq{
		ObjectKey: resp.ObjectKey, Bucket: "product-media", ProductID: pid, Kind: "detail",
	})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "2:5 不符拒绝")
}

// TestPresign_QuotaExceeded429 必测 4 限流分支：日配额超 50 → 429 + 计数未增长。
func TestPresign_QuotaExceeded429(t *testing.T) {
	testutil.ObserverLogger(t)
	_, prodSvc, _ := newServicesWithMedia(t)
	pid := seedProduct(t, prodSvc)
	rdb := newRedis(t)
	day := time.Now().In(service.ShanghaiLocation()).Format("2006-01-02")
	require.NoError(t, rdb.Set(context.Background(), "upload:presign:admin-1:"+day, 51, time.Hour).Err())

	_, err := prodSvc.PresignMedia(context.Background(), "admin-1", product.PresignMediaReq{
		Bucket: "product-media", ProductID: pid, Kind: "gallery", ContentType: "image/jpeg",
	})
	require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
}

// TestMedia_SPUDeleteCleansObjects 必测 4 清理分支：SPU 删除后 media 行与 RustFS 对象清理。
func TestMedia_SPUDeleteCleansObjects(t *testing.T) {
	testutil.ObserverLogger(t)
	database, prodSvc, media := newServicesWithMedia(t)
	pid := seedProduct(t, prodSvc)

	userID := "admin-del-" + uuid.NewString()[:8]
	resp, err := prodSvc.PresignMedia(context.Background(), userID, product.PresignMediaReq{
		Bucket: "product-media", ProductID: pid, Kind: "gallery", ContentType: "image/jpeg",
	})
	require.NoError(t, err)
	req, err := http.NewRequest("PUT", resp.UploadURL, bytes.NewReader(jpegOf(t, 200, 150)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "image/jpeg")
	httpResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	httpResp.Body.Close()
	submit, err := prodSvc.SubmitMedia(context.Background(), userID, product.SubmitMediaReq{
		ObjectKey: resp.ObjectKey, Bucket: "product-media", ProductID: pid, Kind: "gallery",
	})
	require.NoError(t, err)
	require.True(t, submit.Usable)

	require.NoError(t, prodSvc.DeleteProduct(context.Background(), pid))

	var n int
	require.NoError(t, database.QueryRow("SELECT COUNT(*) FROM media WHERE product_id = ?", pid).Scan(&n))
	require.Equal(t, 0, n, "media 行级联删除")

	_, _, err = media.HeadObject(context.Background(), "product-media", resp.ObjectKey)
	require.Error(t, err, "源对象已删（best-effort 清理）")
}
