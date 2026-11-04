package product

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/chai2010/webp"
	_ "golang.org/x/image/webp" // 注册 webp 解码器（x/image 官方实现）
)

// errDetailWidth / errDetailAspect 是 PR7 detail 长图两个独立拒绝条件的哨兵——
// 二者对应 GC52 `upload_rejected_total{reason}` 的两个不同标签值（width_insufficient /
// aspect_ratio），不得合并成一个 reason（否则告警无法区分「客户端传错比例」与「分辨率不足」）。
const (
	maxMediaBytes  = 10 * 1024 * 1024
	maxImagePixels = 40_000_000

	// card 派生图上限（PR7：最大 800×600、保持比例、不放大）。
	cardMaxWidth  = 800
	cardMaxHeight = 600
	// detail 派生图目标尺寸（PR7：源图须 2:5 且宽 ≥1200，等比缩放至 1200×3000）。
	detailWidth  = 1200
	detailHeight = 3000
)

var (
	errDetailWidth     = fmt.Errorf("product: detail width below %d", detailWidth)
	errDetailAspect    = errors.New("product: detail aspect is not 2:5")
	errMediaTooLarge   = errors.New("product: actual media body exceeds 10 MiB")
	errImagePixelLimit = errors.New("product: image pixel limit exceeded")
)

// MediaClient 是 RustFS 对象存储封装（GC47 双端点：SDK 操作用 S3_ENDPOINT，
// 预签名与公开 URL 用 S3_PUBLIC_ENDPOINT；PR5 双桶公开读）。
type MediaClient struct {
	sdk          *s3.Client
	presigner    *s3.PresignClient
	region       string
	publicBase   string // PublicEndpoint 归一化（去尾斜杠）
	bucketPrefix string
}

// NewMediaClient 构造媒体客户端：SDK endpoint 无 scheme 时补 http://；
// PublicEndpoint 空串回退由 Endpoint 派生 http://{host}（pkg/config 口径）。
func NewMediaClient(cfg config.S3Config) (*MediaClient, error) {
	sdkEndpoint := normalizeEndpoint(cfg.Endpoint)
	publicEndpoint := cfg.PublicEndpoint
	if publicEndpoint == "" {
		publicEndpoint = sdkEndpoint
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(cfg.Region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, "")),
	)
	if err != nil {
		return nil, fmt.Errorf("media client: load aws config: %w", err)
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(sdkEndpoint)
		o.UsePathStyle = true
	})
	publicEndpoint = normalizeEndpoint(publicEndpoint)
	presignClient := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(publicEndpoint)
		o.UsePathStyle = true
	})
	return &MediaClient{
		sdk:          client,
		presigner:    s3.NewPresignClient(presignClient),
		region:       cfg.Region,
		publicBase:   strings.TrimRight(publicEndpoint, "/"),
		bucketPrefix: cfg.BucketPrefix,
	}, nil
}

// normalizeEndpoint 无 scheme 补 http://（RustFS 默认明文，TLS 由部署层处理）。
func normalizeEndpoint(ep string) string {
	if ep == "" {
		return ep
	}
	if strings.Contains(ep, "://") {
		return strings.TrimRight(ep, "/")
	}
	return "http://" + strings.TrimRight(ep, "/")
}

// bucket 返回物理桶名（S3_BUCKET_PREFIX + 逻辑桶，GC43 / PR5）。
func (m *MediaClient) bucket(logical string) string { return m.bucketPrefix + logical }

// PublicURL 拼接完整公开地址（一律 S3_PUBLIC_ENDPOINT，GC47）。
//
// **必须补物理桶段**：path-style URL 的形式为 `{endpoint}/{bucket}/{key}`，而 GC39 ① 的
// object key = `{bucket}/{entity}/{uuid}.{ext}` 已含一段桶名，故公开地址为
// `{public}/{物理桶}/{object_key}`（物理桶 = `S3_BUCKET_PREFIX` + 逻辑桶，GC47）——
// 与 PresignPut 产出的上传 URL 路径同构。少补桶段会让 URL 指向不存在的 key
// （thumbnail_url / detail_image_url / public_url 全量 404，PR5 公开直链失效）。
// object_key 无 `/` 分隔时（不符合 GC39 格式）降级为直接拼接，不猜桶名。
func (m *MediaClient) PublicURL(objectKey string) string {
	logical, _, found := strings.Cut(objectKey, "/")
	if !found || logical == "" {
		return m.publicBase + "/" + objectKey
	}
	return m.publicBase + "/" + m.bucket(logical) + "/" + objectKey
}

// IsObjectNotFound 判「对象不存在」——HeadObject 对缺失键返 `*types.NotFound`（HEAD 无响应体），
// GetObject 返 `*types.NoSuchKey`。二者属 GC39「复核不通过」（写失败判定行 + 递增拒绝指标）；
// **其余错误（连接被拒 / 超时 / 5xx）属基础设施瞬态故障**，不得据此烧掉该 object_key 的
// 首次判定权（§9.2：仅「不合规」写 `usable=0` 的失败判定行）。
func IsObjectNotFound(err error) bool {
	var nf *types.NotFound
	if errors.As(err, &nf) {
		return true
	}
	var nk *types.NoSuchKey
	return errors.As(err, &nk)
}

// HeadObject 回流复核（GC39：存在性 / 大小 / MIME）；不存在返回 errNotFound。
func (m *MediaClient) HeadObject(ctx context.Context, logicalBucket, key string) (size int64, contentType string, err error) {
	out, err := m.sdk.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(m.bucket(logicalBucket)), Key: aws.String(key)})
	if err != nil {
		return 0, "", fmt.Errorf("media client: head: %w", err)
	}
	ct := ""
	if out.ContentType != nil {
		ct = *out.ContentType
	}
	size = 0
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	return size, ct, nil
}

// GetObject 下载对象（派生图生成的源数据）。
func (m *MediaClient) GetObject(ctx context.Context, logicalBucket, key string) ([]byte, string, error) {
	out, err := m.sdk.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(m.bucket(logicalBucket)), Key: aws.String(key)})
	if err != nil {
		return nil, "", fmt.Errorf("media client: get: %w", err)
	}
	defer func() { _ = out.Body.Close() }()
	data, err := readMediaBody(out.Body)
	if err != nil {
		return nil, "", fmt.Errorf("media client: read body: %w", err)
	}
	ct := ""
	if out.ContentType != nil {
		ct = *out.ContentType
	}
	return data, ct, nil
}

// readMediaBody 限制实际 GET 字节数，避免 HEAD 后对象被替换导致的无界读取。
func readMediaBody(r io.Reader) ([]byte, error) {
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(io.LimitReader(r, maxMediaBytes+1)); err != nil {
		return nil, err
	}
	if buf.Len() > maxMediaBytes {
		return nil, errMediaTooLarge
	}
	return buf.Bytes(), nil
}

// PutObject 上传派生对象（card/detail WebP）。
func (m *MediaClient) PutObject(ctx context.Context, logicalBucket, key, contentType string, data []byte) error {
	_, err := m.sdk.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(m.bucket(logicalBucket)),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return fmt.Errorf("media client: put: %w", err)
	}
	return nil
}

// DeleteObject 删除对象（best-effort 调用点由 service 控制；返回 error 供 WARN）。
func (m *MediaClient) DeleteObject(ctx context.Context, logicalBucket, key string) error {
	_, err := m.sdk.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(m.bucket(logicalBucket)), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("media client: delete: %w", err)
	}
	return nil
}

// PresignPut 预签名 PUT（5min、限定 Content-Type；URL 一律经 public endpoint，GC29 / GC47）。
func (m *MediaClient) PresignPut(ctx context.Context, logicalBucket, key, contentType string, ttl time.Duration) (string, error) {
	req, err := m.presigner.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(m.bucket(logicalBucket)),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return "", fmt.Errorf("media client: presign: %w", err)
	}
	return req.URL, nil
}

// decodeImage 先读配置并限制总像素，再按格式完整解码，避免压缩图片造成巨额分配。
func decodeImage(data []byte, format string) (image.Image, error) {
	cfg, err := decodeImageConfig(data, format)
	if err != nil {
		return nil, fmt.Errorf("product: decode config: %w", err)
	}
	if err := validateImageDimensions(cfg); err != nil {
		return nil, err
	}
	switch strings.ToLower(format) {
	case "png":
		return png.Decode(bytes.NewReader(data))
	case "webp":
		return webp.Decode(bytes.NewReader(data))
	default: // jpeg
		return jpeg.Decode(bytes.NewReader(data))
	}
}

func decodeImageConfig(data []byte, format string) (image.Config, error) {
	switch strings.ToLower(format) {
	case "png":
		return png.DecodeConfig(bytes.NewReader(data))
	case "webp":
		return webp.DecodeConfig(bytes.NewReader(data))
	default: // jpeg
		return jpeg.DecodeConfig(bytes.NewReader(data))
	}
}

func validateImageDimensions(cfg image.Config) error {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return fmt.Errorf("product: invalid image dimensions %dx%d", cfg.Width, cfg.Height)
	}
	// 先做除法而非 Width*Height，避免伪造头部造成 int 乘积溢出。
	if cfg.Width > maxImagePixels/cfg.Height {
		return fmt.Errorf("%w: got %dx%d", errImagePixelLimit, cfg.Width, cfg.Height)
	}
	return nil
}

// generateCardWebP 生成 card 列表卡图：最大 800×600、保持宽高比、不放大、不裁剪（PR7）。
func generateCardWebP(src []byte, format string) ([]byte, error) {
	img, err := decodeImage(src, format)
	if err != nil {
		return nil, fmt.Errorf("product: decode source: %w", err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := 1.0
	if w > cardMaxWidth || h > cardMaxHeight {
		sx, sy := float64(cardMaxWidth)/float64(w), float64(cardMaxHeight)/float64(h)
		scale = min(sx, sy)
	}
	targetW := max(1, int(float64(w)*scale))
	targetH := max(1, int(float64(h)*scale))
	target := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	drawScaled(target, img, scale)
	return encodeWebP(target)
}

// generateDetailWebP 生成详情长图：源图宽高比必须恰为 2:5 且宽 ≥1200，等比缩放至
// 1200×3000（不裁剪、不补边）；比例不符或宽度不足返回错误由调用方拒绝（PR7）。
func generateDetailWebP(src []byte, format string) ([]byte, error) {
	img, err := decodeImage(src, format)
	if err != nil {
		return nil, fmt.Errorf("product: decode source: %w", err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < detailWidth {
		return nil, fmt.Errorf("%w: got %d", errDetailWidth, w)
	}
	if w*5 != h*2 {
		return nil, fmt.Errorf("%w: got %d:%d", errDetailAspect, w, h)
	}
	target := image.NewRGBA(image.Rect(0, 0, detailWidth, detailHeight))
	drawScaled(target, img, float64(detailWidth)/float64(w))
	return encodeWebP(target)
}

// drawScaled 等比缩放入 target（scale ≤1，不放大）。
func drawScaled(target *image.RGBA, src image.Image, scale float64) {
	b := src.Bounds()
	for y := range target.Bounds().Dy() {
		for x := range target.Bounds().Dx() {
			sx := b.Min.X + int(float64(x)/scale)
			sy := b.Min.Y + int(float64(y)/scale)
			target.Set(x, y, src.At(sx, sy))
		}
	}
}

// encodeWebP 编码 WebP（默认质量，与 GC47 同步生成口径一致）。
func encodeWebP(img image.Image) ([]byte, error) {
	buf := new(bytes.Buffer)
	if err := webp.Encode(buf, img, &webp.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("product: encode webp: %w", err)
	}
	return buf.Bytes(), nil
}
