package proxy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// defaultTestTimeout 是测试用的单请求上游预算（生产默认 25s，GC43）。
const defaultTestTimeout = 25 * time.Second

// newTestProxy 构造一个只填必要字段的 Proxy。
func newTestProxy(t *testing.T, cfg ProxyConfig) *Proxy {
	t.Helper()
	if cfg.Targets == nil {
		cfg.Targets = restTargets("localhost:8081")
	}
	if cfg.UpstreamTimeout == 0 {
		cfg.UpstreamTimeout = defaultTestTimeout
	}
	p, err := NewProxy(cfg)
	require.NoError(t, err)
	return p
}