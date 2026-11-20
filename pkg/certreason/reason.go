// Package certreason 提供 ca-svc 证书验签自由文本 reason 到稳定 reason_code 的
// 唯一映射，供 user-svc 调试验签与 order-svc 合同签章共用（U21 ② / CT3）。
package certreason

import "strings"

const (
	CodeCertificateRevoked = "certificate_revoked"
	CodeCertExpired        = "cert_expired"
	CodeCertNotYetValid    = "cert_not_yet_valid"
	CodeSignatureInvalid   = "signature_verification_failed"
	CodeOther              = "other"
)

// Map 按 U21 ② 的最佳努力 substring 规则转换 ca-svc 自由文本 reason。
// 未命中一律返回 other；调用方只用于展示，不得按 reason 文本做业务分支。
func Map(reason string) string {
	r := strings.ToLower(reason)
	switch {
	case strings.Contains(r, "certificate revoked"):
		return CodeCertificateRevoked
	case strings.Contains(r, "certificate expired"):
		return CodeCertExpired
	case strings.Contains(r, "certificate not yet valid"):
		return CodeCertNotYetValid
	case strings.Contains(r, "signature verification failed"):
		return CodeSignatureInvalid
	default:
		return CodeOther
	}
}

// Message 返回 reason_code 同源的稳定英文展示文案（E10）。
func Message(code string) string {
	switch code {
	case CodeCertificateRevoked:
		return "certificate has been revoked"
	case CodeCertExpired:
		return "certificate has expired"
	case CodeCertNotYetValid:
		return "certificate is not yet valid"
	case CodeSignatureInvalid:
		return "signature verification failed"
	default:
		return "verification failed"
	}
}
