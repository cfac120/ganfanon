package testutil

import (
	"strconv"

	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// AuditField 取审计日志条目中 key 字段的字符串形态，供各服务断言 user_id / action /
// resource / result / http_status 等审计字段：字符串字段原样返回，整数字段转十进制
// （zap.Int("http_status", 403) → "403"），字段缺失或为其他类型时返回空串。
// 条目取自 [ObserverLogger] 的返回值。
func AuditField(e observer.LoggedEntry, key string) string {
	for _, f := range e.Context {
		if f.Key != key {
			continue
		}
		switch f.Type {
		case zapcore.StringType:
			return f.String
		case zapcore.Int64Type, zapcore.Int32Type, zapcore.Int16Type, zapcore.Int8Type:
			return strconv.FormatInt(f.Integer, 10)
		}
		return ""
	}
	return ""
}
