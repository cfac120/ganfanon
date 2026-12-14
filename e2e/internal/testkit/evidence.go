package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// RequestEvidence 是每请求的脱敏证据记录（method/path/status/duration/trace_id +
// 脱敏后的响应头与响应体副本，阶段 4.1/4.3）。path 已剥离 query；头与体经 GC46 脱敏后落盘，
// 禁入键的值一律为 [REDACTED]（键名本身合法出现，总述 §7 以 canary 值检索为准）。
type RequestEvidence struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Status     int               `json:"status"`
	DurationMS int64             `json:"duration_ms"`
	TraceID    string            `json:"trace_id"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
}

// EvidenceWriter 把脱敏请求证据按 JSON Lines 追加到证据目录。
type EvidenceWriter struct {
	mu   sync.Mutex
	f    *os.File
	path string
}

// NewEvidenceWriter 创建证据目录并打开 <name>.requests.jsonl。
func NewEvidenceWriter(dir, name string) (*EvidenceWriter, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建证据目录 %q: %w", dir, err)
	}
	p := filepath.Join(dir, sanitizeName(name)+".requests.jsonl")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开证据文件 %q: %w", p, err)
	}
	return &EvidenceWriter{f: f, path: p}, nil
}

// Path 返回证据文件绝对路径。
func (w *EvidenceWriter) Path() string { return w.path }

// Record 追加一条脱敏证据。
func (w *EvidenceWriter) Record(e RequestEvidence) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("序列化证据: %w", err)
	}
	if _, err := w.f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("写证据: %w", err)
	}
	return nil
}

// Close 关闭证据文件（由 t.Cleanup 调用）。
func (w *EvidenceWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// sanitizeName 把测试名转成安全文件名（替换路径分隔与空格）。
func sanitizeName(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		switch r {
		case '/', '\\', ' ', ':':
			out = append(out, '_')
		default:
			out = append(out, r)
		}
	}
	return string(out)
}
