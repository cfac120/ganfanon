package product

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// 回流拒绝 reason 值域（GC52 `upload_rejected_total{reason}` 的标签取值集合）。
// **预置序列与递增点共用本清单**——两处各写一份字面量会漂移成「面板按预置值域配置、
// 实发值不在其中」，实际发生的拒绝在告警分组里静默消失。
//
// 取值对应 GC29 / GC39 / PR6 / PR7 的逐条拒绝判据：
//   - size_exceeded      图片 > 10MB（GC29 大小上限，HeadObject 复核）
//   - mime_mismatch      MIME 不在 PR6 白名单（jpeg / png / webp）
//   - head_missing       HeadObject 复核对象不存在（GC39 ①「存在性」）
//   - decode_failed      源图解码失败（gallery card 派生前置）
//   - aspect_ratio       detail 源图宽高比非 2:5（PR7，不裁剪不补边）
//   - width_insufficient detail 源图宽度 < 1200（PR7）
const (
	RejectSizeExceeded      = "size_exceeded"
	RejectMIMEMismatch      = "mime_mismatch"
	RejectHeadMissing       = "head_missing"
	RejectDecodeFailed      = "decode_failed"
	RejectAspectRatio       = "aspect_ratio"
	RejectWidthInsufficient = "width_insufficient"
)

// uploadRejectReasons 是 upload_rejected_total 的 reason 全集（预置与校验同源）。
var uploadRejectReasons = []string{
	RejectSizeExceeded, RejectMIMEMismatch, RejectHeadMissing,
	RejectDecodeFailed, RejectAspectRatio, RejectWidthInsufficient,
}

// presignRejectReasons 是 upload_presign_rejected_total 的 reason 全集（GC29a 两道闸门）。
var presignRejectReasons = []string{"daily_quota", "concurrent_limit"}

// 产品域指标（GC52 §一 指标表登记名）。
var (
	uploadRejectedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "upload_rejected_total",
		Help: "媒体回流复核拒绝计数（reason 值域见 uploadRejectReasons：大小 / MIME / 对象缺失 / 解码 / 比例 / 宽度）",
	}, []string{"reason"})

	uploadPresignRejectedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "upload_presign_rejected_total",
		Help: "预签名限流拒绝计数（reason ∈ daily_quota / concurrent_limit，GC29a）",
	}, []string{"reason"})
)

// IncUploadRejected 递增回流拒绝计数（GC29 / GC39 落地；reason 取上方 Reject* 常量）。
func IncUploadRejected(reason string) { uploadRejectedTotal.WithLabelValues(reason).Inc() }

// IncUploadPresignRejected 递增预签名限流拒绝计数（GC29a 落地）。
func IncUploadPresignRejected(reason string) {
	uploadPresignRejectedTotal.WithLabelValues(reason).Inc()
}

func init() {
	// 预初始化：/metrics 在首个业务样本前即暴露全序列（启动验收不依赖制造失败请求）。
	for _, reason := range uploadRejectReasons {
		uploadRejectedTotal.WithLabelValues(reason).Add(0)
	}
	for _, reason := range presignRejectReasons {
		uploadPresignRejectedTotal.WithLabelValues(reason).Add(0)
	}
}
