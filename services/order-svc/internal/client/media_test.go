package client

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewS3MediaClient_Endpoints — GC47 双端点：SDK 出站用 S3_ENDPOINT（无 scheme
// 补 http://）；预签名一律 S3_PUBLIC_ENDPOINT（空串派生 http://+S3_ENDPOINT）；
// 物理桶名 = S3_BUCKET_PREFIX + 逻辑桶。真实 RustFS 行为归组件⑧。
func TestNewS3MediaClient_Endpoints(t *testing.T) {
	base := config.S3Config{
		Endpoint:     "rustfs:9000",
		Region:       "us-east-1",
		AccessKey:    "test-ak",
		SecretKey:    "test-sk",
		BucketPrefix: "dev-",
	}
	t.Run("显式 public endpoint 覆盖（含 scheme 归一化去尾斜杠）", func(t *testing.T) {
		cfg := base
		cfg.PublicEndpoint = "https://public.example.com/"
		m, err := NewS3MediaClient(context.Background(), cfg)
		require.NoError(t, err)
		require.NotNil(t, m.sdk.Options().BaseEndpoint)
		assert.Equal(t, "http://rustfs:9000", *m.sdk.Options().BaseEndpoint, "SDK 端点无 scheme 补 http://")
		require.NotNil(t, m.presign.Options().BaseEndpoint)
		assert.Equal(t, "https://public.example.com", *m.presign.Options().BaseEndpoint, "预签名端点取 public 且去尾斜杠")
		assert.Equal(t, "dev-order-media", m.bucket("order-media"))
	})
	t.Run("public 空串派生自 SDK endpoint", func(t *testing.T) {
		cfg := base
		cfg.PublicEndpoint = ""
		m, err := NewS3MediaClient(context.Background(), cfg)
		require.NoError(t, err)
		assert.Equal(t, "http://rustfs:9000", *m.presign.Options().BaseEndpoint)
	})
	t.Run("SDK endpoint 已带 scheme 不重复补", func(t *testing.T) {
		cfg := base
		cfg.Endpoint = "http://rustfs:9000/"
		m, err := NewS3MediaClient(context.Background(), cfg)
		require.NoError(t, err)
		assert.Equal(t, "http://rustfs:9000", *m.sdk.Options().BaseEndpoint)
		assert.Equal(t, "http://rustfs:9000", *m.presign.Options().BaseEndpoint)
	})
	t.Run("空前缀物理桶即逻辑桶", func(t *testing.T) {
		cfg := base
		cfg.BucketPrefix = ""
		m, err := NewS3MediaClient(context.Background(), cfg)
		require.NoError(t, err)
		assert.Equal(t, "order-media", m.bucket("order-media"))
	})
}

// TestNormalizeEndpoint — 端点归一化纯函数边界。
func TestNormalizeEndpoint(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"rustfs:9000", "http://rustfs:9000"},
		{"http://rustfs:9000", "http://rustfs:9000"},
		{"https://s3.example.com/", "https://s3.example.com"},
		{"rustfs:9000/", "http://rustfs:9000"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, normalizeEndpoint(c.in), "input=%q", c.in)
	}
}
