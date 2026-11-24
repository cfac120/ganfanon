package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/cfac120/ganfanon/pkg/config"
)

// S3MediaClient order-media 私有桶的对象存储适配器（GC47 双端点：SDK 出站用
// S3_ENDPOINT，预签名 PUT/GET 一律 S3_PUBLIC_ENDPOINT；物理桶 = 前缀 + 逻辑桶）。
// 实现组件④定义的 MediaClient 四方法契约；service 不直接持有 S3 SDK。
// 真实 RustFS 行为归组件⑧，本层只以配置断言覆盖端点派生。
type S3MediaClient struct {
	sdk          *s3.Client
	presign      *s3.Client
	presigner    *s3.PresignClient
	bucketPrefix string
}

// NewS3MediaClient 构造媒体客户端：SDK endpoint 无 scheme 补 http://；
// PublicEndpoint 空串由 Endpoint 派生（GC47 / pkg/config 口径）。
func NewS3MediaClient(ctx context.Context, cfg config.S3Config) (*S3MediaClient, error) {
	sdkEndpoint := normalizeEndpoint(cfg.Endpoint)
	publicEndpoint := cfg.PublicEndpoint
	if publicEndpoint == "" {
		publicEndpoint = sdkEndpoint
	}
	publicEndpoint = normalizeEndpoint(publicEndpoint)
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(cfg.Region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, "")),
	)
	if err != nil {
		return nil, fmt.Errorf("media client: load aws config: %w", err)
	}
	sdkClient := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(sdkEndpoint)
		o.UsePathStyle = true
	})
	presignClient := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(publicEndpoint)
		o.UsePathStyle = true
	})
	return &S3MediaClient{
		sdk:          sdkClient,
		presign:      presignClient,
		presigner:    s3.NewPresignClient(presignClient),
		bucketPrefix: cfg.BucketPrefix,
	}, nil
}

// normalizeEndpoint 无 scheme 补 http://（RustFS 默认明文，TLS 由 Ingress 终止，GC40）。
func normalizeEndpoint(ep string) string {
	if ep == "" {
		return ep
	}
	if strings.Contains(ep, "://") {
		return strings.TrimRight(ep, "/")
	}
	return "http://" + strings.TrimRight(ep, "/")
}

// bucket 物理桶名（S3_BUCKET_PREFIX + 逻辑桶，GC47）。
func (m *S3MediaClient) bucket(logical string) string { return m.bucketPrefix + logical }

// PresignPut 预签名 PUT（5min 由 service 传入；限定 Content-Type；URL 经 public endpoint）。
func (m *S3MediaClient) PresignPut(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (string, time.Time, error) {
	req, err := m.presigner.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(m.bucket(bucket)),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return "", time.Time{}, fmt.Errorf("media client: presign put: %w", err)
	}
	return req.URL, time.Now().UTC().Add(ttl), nil
}

// PresignGet 预签名 GET（下载端 1h；#16 邮件附件 24h 是唯一例外，GC29 / FF8）。
func (m *S3MediaClient) PresignGet(ctx context.Context, bucket, key string, ttl time.Duration) (string, time.Time, error) {
	req, err := m.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(m.bucket(bucket)),
		Key:    aws.String(key),
	}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return "", time.Time{}, fmt.Errorf("media client: presign get: %w", err)
	}
	return req.URL, time.Now().UTC().Add(ttl), nil
}

// HeadObject 回流复核取数（存在性 / 大小 / MIME，GC39）。错误原样上抛供 service
// 分类：明确不存在 → 失败判定 + DeleteObject；基础设施错误不得烧掉首次判定（FF8）。
func (m *S3MediaClient) HeadObject(ctx context.Context, bucket, key string) (int64, string, error) {
	out, err := m.sdk.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(m.bucket(bucket)),
		Key:    aws.String(key),
	})
	if err != nil {
		return 0, "", fmt.Errorf("media client: head: %w", err)
	}
	ct := ""
	if out.ContentType != nil {
		ct = *out.ContentType
	}
	var size int64
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	return size, ct, nil
}

// DeleteObject 删除对象（失败判定清理 / 24h 未回流清理；对象不存在按成功由 service 判定）。
func (m *S3MediaClient) DeleteObject(ctx context.Context, bucket, key string) error {
	_, err := m.sdk.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(m.bucket(bucket)),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("media client: delete: %w", err)
	}
	return nil
}

// IsObjectNotFound 判「对象不存在」——HeadObject 对缺失键返 *types.NotFound（HEAD 无
// 响应体）、GetObject 返 *types.NoSuchKey；其余错误（连接拒绝 / 超时 / 5xx）属基础
// 设施瞬态故障，不得据此写失败判定（GC39 / FF8）。
func IsObjectNotFound(err error) bool {
	if _, ok := errors.AsType[*types.NotFound](err); ok {
		return true
	}
	_, ok := errors.AsType[*types.NoSuchKey](err)
	return ok
}
