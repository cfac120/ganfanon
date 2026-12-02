package proxy

import (
	"context"
	"io"
	"net/http"
)

// MaxBodyBytes 是 GC53 的业务端口请求体上限（1MB）。
const MaxBodyBytes = 1 << 20

// BodyLimit 包在 gin engine **之外**（最外层），超限一律 **413 空 body**：
// 无业务 code、不进业务 handler 的响应写出、不写审计。
//
// 两种形态都拦：
//   - 已知 Content-Length > 1MB：直接 413，不读 body；
//   - chunked / 未知长度：计数读取，越限即 cancel 请求 ctx（下游按客户端取消处理，
//     不写 502/504、不审计），并把此后任何响应写出改写为 413 空 body。
//
// admin 探针 listener 不挂本中间件。
func BodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxBodyBytes {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		lw := &limitWriter{ResponseWriter: w}
		r.Body = &limitBody{ReadCloser: r.Body, limit: MaxBodyBytes, onExceed: func() {
			lw.tripped = true
			cancel()
		}}
		next.ServeHTTP(lw, r.WithContext(ctx))
		if lw.tripped && !lw.wrote {
			lw.wrote = true
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	})
}

// limitWriter 在越限后把任何响应改写为 413 空 body（含 gin 的默认错误文本）。
type limitWriter struct {
	http.ResponseWriter
	tripped bool
	wrote   bool
}

func (w *limitWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if w.tripped {
		w.ResponseWriter.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *limitWriter) Write(b []byte) (int, error) {
	if w.tripped {
		if !w.wrote {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
		return len(b), nil // 丢弃 body，保持空
	}
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// limitBody 计数读取，越过上限即触发 onExceed（cancel + 标记）。
type limitBody struct {
	io.ReadCloser
	limit    int64
	read     int64
	onExceed func()
	done     bool
}

func (b *limitBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if !b.done && b.read > b.limit {
		b.done = true
		b.onExceed()
	}
	return n, err
}