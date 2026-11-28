package store

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// cursorDoc 是时间游标的内部载荷。用指针区分「键缺失」与「空串」——
// 会话列表的 last_message_at 可为 NULL（TTL 清空后），零值时间须能往返，
// 但缺键的畸形串必须报错（N34：不透明串、解码失败即 400）。
type cursorDoc struct {
	T  *string `json:"t"`
	ID *string `json:"id"`
}

// EncodeCursor 把 (时间, id) 编为不透明游标：base64url(JSON {"t":RFC3339Nano,"id":…})。
// inbox 与死信按 created_at + _id、会话列表按 effective_at + _id 共用本函数（N34）。
func EncodeCursor(t time.Time, id string) string {
	ts := t.UTC().Format(time.RFC3339Nano)
	raw, err := json.Marshal(cursorDoc{T: &ts, ID: &id})
	if err != nil {
		// 两个 string 字段的 marshal 不会失败；真失败时返回空串由调用方按「无下一页」处理，
		// 不得把错误泄漏成半成品游标。
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor 还原时间游标；任何非法形态（非 base64url / 非 JSON 对象 / 缺键 /
// 时间非 RFC3339Nano）一律返回 error，由 handler 映射为 ErrInvalidParam（400）。
// 空串不是合法游标——首页由调用方以 cursor == "" 分支跳过解码。
func DecodeCursor(s string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("store: cursor not base64url: %w", err)
	}
	var doc cursorDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return time.Time{}, "", fmt.Errorf("store: cursor not a JSON object: %w", err)
	}
	if doc.T == nil || doc.ID == nil {
		return time.Time{}, "", fmt.Errorf("store: cursor missing t or id")
	}
	at, err := time.Parse(time.RFC3339Nano, *doc.T)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("store: cursor time not RFC3339Nano: %w", err)
	}
	return at.UTC(), *doc.ID, nil
}

// EncodeSeqCursor 把会话历史游标编为十进制 seq 串（N34：cursor = 上一页末条 seq）。
func EncodeSeqCursor(seq uint64) string { return strconv.FormatUint(seq, 10) }

// DecodeSeqCursor 还原 seq 游标。只接受规范十进制形态：符号、小数、指数、
// 前导零、空白与超 uint64 一律 error（→ 400）。位点是否越界由 service 判，不在此处。
func DecodeSeqCursor(s string) (uint64, error) {
	seq, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("store: seq cursor not a uint64: %w", err)
	}
	if strconv.FormatUint(seq, 10) != s {
		return 0, fmt.Errorf("store: seq cursor not canonical decimal: %q", s)
	}
	return seq, nil
}
