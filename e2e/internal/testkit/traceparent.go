package testkit

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
)

var traceparentFormatRe = regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`)

// GenerateTraceparent 生成合法 W3C traceparent：版本 00、32 位小写 hex trace ID、
// 16 位小写 hex parent ID、采样标志 01（阶段 4.1 / OT2）。trace ID 非全零。
func GenerateTraceparent() string {
	var trace [16]byte
	var parent [8]byte
	for {
		_, _ = rand.Read(trace[:])
		if hex.EncodeToString(trace[:]) != "00000000000000000000000000000000" {
			break
		}
	}
	_, _ = rand.Read(parent[:])
	return "00-" + hex.EncodeToString(trace[:]) + "-" + hex.EncodeToString(parent[:]) + "-01"
}

// TraceIDFromTraceparent 提取 32 位 hex trace ID；非法格式返回空。
func TraceIDFromTraceparent(tp string) string {
	parts := strings.Split(tp, "-")
	if len(parts) != 4 || parts[0] != "00" || len(parts[1]) != 32 {
		return ""
	}
	return parts[1]
}

// ValidateTraceparent 校验版本 00 / 32hex trace / 16hex parent / 采样 01，且 trace/parent 非全零。
func ValidateTraceparent(tp string) bool {
	if !traceparentFormatRe.MatchString(tp) {
		return false
	}
	parts := strings.Split(tp, "-")
	if parts[1] == "00000000000000000000000000000000" || parts[2] == "0000000000000000" {
		return false
	}
	return true
}
