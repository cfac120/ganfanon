package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// RequestEvidence 是每请求的脱敏证据记录（method/path/status/duration/trace_id +
// 脱敏后的响应头与响应体副本，阶段 4.1/4.3）。path 已剥离 query；头与体经 GC46 脱敏后落盘，
// 禁入键的值一律为 [REDACTED]（键名本身合法出现，总述 §7 以 canary 值检索为准）。
// BusinessID 是请求关联的业务实体 ID（订单号等），失败时与请求注入的 trace ID 一起定位链路。
type RequestEvidence struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	BusinessID string            `json:"business_id,omitempty"`
	Status     int               `json:"status"`
	DurationMS int64             `json:"duration_ms"`
	TraceID    string            `json:"trace_id"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
}

// StateEvidence 是失败现场的公开状态记录（阶段 4.3）：kind 取 baseline / current / last_poll。
// Value 落盘前经 GC46 脱敏；只记公开状态与业务 ID，不记请求头、完整 .env、邮件全文或 DB dump。
// TraceID 是最后一次请求注入的 trace ID（异步等待失败现场据此检索该请求的审计与链路，判据 3）。
type StateEvidence struct {
	Kind       string    `json:"kind"` // baseline | current | last_poll
	Name       string    `json:"name"`
	BusinessID string    `json:"business_id,omitempty"`
	TraceID    string    `json:"trace_id,omitempty"`
	At         time.Time `json:"at"`
	Value      any       `json:"value,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// EvidenceWriter 把脱敏证据按 JSON Lines 追加到证据目录（请求记录与状态记录各一个文件）。
// last 保存最近一条已落盘请求记录的定位字段（method / path / business_id / status / trace_id），
// 供异步等待超时时附带「最后一次请求」的 trace ID（阶段 7 判据 3：超时失败给出业务 ID 与 trace ID）；
// 同一测试的公共 client、账号级 client 与探针 client 共用本写入器，故覆盖全部请求。不含响应体与头。
type EvidenceWriter struct {
	mu   sync.Mutex
	f    *os.File
	path string
	last atomic.Pointer[RequestEvidence]
}

// NewEvidenceWriter 创建证据目录并打开 <name>.requests.jsonl。
func NewEvidenceWriter(dir, name string) (*EvidenceWriter, error) {
	return newEvidenceFile(dir, name, "requests")
}

// NewStateWriter 打开 <name>.state.jsonl：基线快照、当前值与最后一次轮询结果。
func NewStateWriter(dir, name string) (*EvidenceWriter, error) {
	return newEvidenceFile(dir, name, "state")
}

func newEvidenceFile(dir, name, kind string) (*EvidenceWriter, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建证据目录 %q: %w", dir, err)
	}
	p := filepath.Join(dir, sanitizeName(name)+"."+kind+".jsonl")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("打开证据文件 %q: %w", p, err)
	}
	return &EvidenceWriter{f: f, path: p}, nil
}

// Path 返回证据文件绝对路径。
func (w *EvidenceWriter) Path() string { return w.path }

// LastRequest 返回最近一条已落盘请求记录的定位字段（不含响应体与头）；尚无请求时 ok=false。
func (w *EvidenceWriter) LastRequest() (RequestEvidence, bool) {
	if w == nil {
		return RequestEvidence{}, false
	}
	if r := w.last.Load(); r != nil {
		return *r, true
	}
	return RequestEvidence{}, false
}

// Record 追加一条脱敏请求证据：写入前统一做 GC46 脱敏（头按敏感键、体按键级/键值兜底），
// 避免调用方漏脱敏把凭据落盘。
func (w *EvidenceWriter) Record(e RequestEvidence) error {
	e.Path = RedactString(e.Path)
	e.BusinessID = RedactString(e.BusinessID)
	e.Headers = redactHeaderMap(e.Headers)
	e.Body = redactBody([]byte(e.Body))
	if err := w.AppendLine(e); err != nil {
		return err
	}
	loc := e
	loc.Headers = nil
	loc.Body = ""
	w.last.Store(&loc)
	return nil
}

// Append 追加一条脱敏状态证据（Value 与 Error 先经 GC46 脱敏；内嵌 JSON 的字符串同样按键级脱敏）。
func (w *EvidenceWriter) Append(e StateEvidence) error {
	e.Value = redactAny(e.Value)
	e.Error = redactText(e.Error)
	return w.AppendLine(e)
}

// AppendLine 序列化并追加一行 JSON（E 须为脱敏后的证据结构）。
func (w *EvidenceWriter) AppendLine(e any) error {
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
