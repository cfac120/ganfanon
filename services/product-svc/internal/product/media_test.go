package product

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"net/url"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/chai2010/webp"
	"github.com/stretchr/testify/require"
)

// TestNewMediaClient_BucketPublicURLFallback 锁双端点、桶前缀与**公开 URL 路径 = 直传 URL 路径**。
// path-style 下对象实际位于 `{endpoint}/{物理桶}/{object_key}`（GC39 ① 的 object_key 已含一段桶名），
// 故 PublicURL 必须补物理桶段——少补一段会使 thumbnail_url / detail_image_url / public_url
// 全量指向不存在的 key（PR5 公开直链失效、前端与 SSR 直接 404）。
func TestNewMediaClient_BucketPublicURLFallback(t *testing.T) {
	const key = "product-media/p-1/k.jpg"
	m, err := NewMediaClient(config.S3Config{
		Endpoint: "rustfs:9000", PublicEndpoint: "http://public.example:9000",
		Region: "us-east-1", AccessKey: "ak", SecretKey: "sk", BucketPrefix: "dev-",
	})
	require.NoError(t, err)
	require.Equal(t, "dev-product-media", m.bucket("product-media"))
	require.Equal(t, "http://public.example:9000/dev-product-media/"+key, m.PublicURL(key))
	signed, err := m.PresignPut(t.Context(), "product-media", key, "image/jpeg", 5*time.Minute)
	require.NoError(t, err)
	signedURL, err := url.Parse(signed)
	require.NoError(t, err)
	require.Equal(t, "public.example:9000", signedURL.Host, "预签名必须绑定公开端点而非内部 SDK 端点")

	m2, err := NewMediaClient(config.S3Config{
		Endpoint: "http://rustfs:9000", Region: "us-east-1", AccessKey: "ak", SecretKey: "sk",
	})
	require.NoError(t, err)
	require.Equal(t, "http://rustfs:9000", m2.publicBase, "PublicEndpoint 空串回退由 Endpoint 派生")
	require.Equal(t, "http://rustfs:9000/product-media/"+key, m2.PublicURL(key), "前缀为空时物理桶 = 逻辑桶")

	// 核心不变量：公开 URL 的路径与预签名直传 URL 的路径逐字相同（指向同一对象），
	// 仅 host / query 不同（GC47 双端点）。
	for _, tc := range []struct {
		name   string
		prefix string
		path   string
	}{
		{"无前缀", "", "/product-media/" + key},
		{"有前缀", "ct-", "/ct-product-media/" + key},
	} {
		mc, err := NewMediaClient(config.S3Config{
			Endpoint: "http://rustfs:9000", Region: "us-east-1",
			AccessKey: "ak", SecretKey: "sk", BucketPrefix: tc.prefix,
		})
		require.NoError(t, err)
		signed, err := mc.PresignPut(t.Context(), "product-media", key, "image/jpeg", 5*time.Minute)
		require.NoError(t, err)
		su, err := url.Parse(signed)
		require.NoError(t, err)
		require.Equal(t, tc.path, su.Path, "%s：直传 URL 路径", tc.name)
		pu, err := url.Parse(mc.PublicURL(key))
		require.NoError(t, err)
		require.Equal(t, su.Path, pu.Path, "%s：公开 URL 路径须与直传 URL 一致", tc.name)
	}

	// object_key 不符合 GC39 格式（无 `/` 分隔）时降级为直接拼接，不猜桶名。
	require.Equal(t, "http://rustfs:9000/k.jpg", m2.PublicURL("k.jpg"))
}

// TestNormalizeEndpoint 锁 scheme 补全（无 scheme 补 http://、有 scheme 原样、去尾斜杠）。
func TestNormalizeEndpoint(t *testing.T) {
	require.Equal(t, "http://rustfs:9000", normalizeEndpoint("rustfs:9000"))
	require.Equal(t, "https://s3.example", normalizeEndpoint("https://s3.example/"))
	require.Equal(t, "", normalizeEndpoint(""))
}

// TestGenerateCardWebP_ScaleBranch 锁 card 缩放：>800×600 保比例缩至 600×600（不放大不裁剪）。
func TestGenerateCardWebP_ScaleBranch(t *testing.T) {
	src := jpegBytes(t, 1000, 1000)
	out, err := generateCardWebP(src, "jpeg")
	require.NoError(t, err)
	img, err := webp.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	require.Equal(t, 600, img.Bounds().Dx())
	require.Equal(t, 600, img.Bounds().Dy())
}

// TestGenerateCardWebP_NoUpscale 锁 card 不放大：小图保持原尺寸。
func TestGenerateCardWebP_NoUpscale(t *testing.T) {
	src := jpegBytes(t, 100, 50)
	out, err := generateCardWebP(src, "jpeg")
	require.NoError(t, err)
	img, err := webp.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	require.Equal(t, 100, img.Bounds().Dx())
	require.Equal(t, 50, img.Bounds().Dy())
}

func TestGenerateCardWebP_ExtremeAspectRatioKeepsOnePixel(t *testing.T) {
	for _, tc := range []struct{ w, h, wantW, wantH int }{
		{1, 1000, 1, 600},
		{1000, 1, 800, 1},
	} {
		out, err := generateCardWebP(jpegBytes(t, tc.w, tc.h), "jpeg")
		require.NoError(t, err)
		img, err := webp.Decode(bytes.NewReader(out))
		require.NoError(t, err)
		require.Equal(t, tc.wantW, img.Bounds().Dx())
		require.Equal(t, tc.wantH, img.Bounds().Dy())
	}
}

// TestDecodeImage_PNGWebP 锁解码注册：png 与 webp 分支。
func TestDecodeImage_PNGWebP(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))))
	img, err := decodeImage(buf.Bytes(), "png")
	require.NoError(t, err)
	require.Equal(t, 4, img.Bounds().Dx())

	var wbuf bytes.Buffer
	require.NoError(t, webp.Encode(&wbuf, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil))
	img, err = decodeImage(wbuf.Bytes(), "webp")
	require.NoError(t, err)
	require.Equal(t, 4, img.Bounds().Dx())
}

// TestGenerateDetailWebP_Invalid 锁 detail 拒绝：非 2:5 与宽度不足均报错。
func TestGenerateDetailWebP_Invalid(t *testing.T) {
	_, err := generateDetailWebP(jpegBytes(t, 100, 200), "jpeg")
	require.ErrorContains(t, err, "width")

	_, err = generateDetailWebP(jpegBytes(t, 1300, 1000), "jpeg")
	require.ErrorContains(t, err, "aspect")
}

// TestGenerateDetailWebP_Exact 锁 detail 等比缩放 1200×3000。
func TestGenerateDetailWebP_Exact(t *testing.T) {
	out, err := generateDetailWebP(jpegBytes(t, 1200, 3000), "jpeg")
	require.NoError(t, err)
	img, err := webp.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	require.Equal(t, 1200, img.Bounds().Dx())
	require.Equal(t, 3000, img.Bounds().Dy())
}

func TestReadMediaBody_EnforcesActualBytes(t *testing.T) {
	got, err := readMediaBody(bytes.NewReader([]byte("ok")))
	require.NoError(t, err)
	require.Equal(t, []byte("ok"), got)

	_, err = readMediaBody(bytes.NewReader(make([]byte, maxMediaBytes+1)))
	require.ErrorIs(t, err, errMediaTooLarge)
}

func TestValidateImageDimensions_BoundsPixelsSafely(t *testing.T) {
	require.NoError(t, validateImageDimensions(image.Config{Width: 1200, Height: 3000}))
	for _, cfg := range []image.Config{
		{Width: 0, Height: 1},
		{Width: maxImagePixels + 1, Height: 1},
		{Width: int(^uint(0) >> 1), Height: 2},
	} {
		require.Error(t, validateImageDimensions(cfg), "%+v", cfg)
	}
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil))
	return buf.Bytes()
}
