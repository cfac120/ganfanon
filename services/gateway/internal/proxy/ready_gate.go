package proxy

import (
	"net/http"
	"sync/atomic"
)

// ReadyGate 是关停门闸：SIGTERM 置位 shuttingDown 后，admin /ready 立即返回
// **503 空 body**（不含任何依赖错误文本），/health 仍按 H1 恒 200，业务请求继续排空。
//
// 只拦 /ready；其余路径原样交给 next，避免把 liveness 也拖成非 200 触发重启风暴。
func ReadyGate(shuttingDown *atomic.Bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ReadyPath && shuttingDown != nil && shuttingDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}
