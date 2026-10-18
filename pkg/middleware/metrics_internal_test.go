// 内部测试: 指标注册与包变量一致性
package middleware

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegisteredCollectorsArePackageVars 锁 init() 的回填不变量：
// **包变量必须就是 prometheus 注册表里那个 collector 实例**。
//
// 为什么这条要断言：若包变量指向自己那个从未被注册的 collector（同值但不同实例），
// 降级分支的 Inc() 会全部打进无人暴露的计数器 → /metrics 上永远看不到
// auth_revocation_check_unavailable_total → 「Redis 不可用降级」告警静默失效
// （fail-silent）。而生产与测试读的是同一个包变量，故任何其他用例都不会变红，
// 只能在此处显式比对身份。
//
// 坑点：重复注册必须逐字复制 Name + Help，否则 prometheus 返回的是描述符一致性错误
// （"a previously registered descriptor with the same fully-qualified name ... has a
// different help string"）而非 AlreadyRegisteredError，本用例会以误导性的方式失败。
func TestRegisteredCollectorsArePackageVars(t *testing.T) {
	cases := []struct {
		name   string
		help   string
		pkgVar prometheus.Counter
	}{
		{
			name:   "auth_revocation_check_unavailable_total",
			help:   "Total number of access-token revocation checks skipped because the revocation store was unavailable (M4: fallback to exp-only).",
			pkgVar: AuthRevocationCheckUnavailableTotal,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dup := prometheus.NewCounter(prometheus.CounterOpts{Name: c.name, Help: c.help})
			err := prometheus.Register(dup)
			are, ok := err.(prometheus.AlreadyRegisteredError)
			require.Truef(t, ok, "期望 AlreadyRegisteredError，实际 %v（Name/Help 须与注册时逐字一致）", err)
			assert.Samef(t, c.pkgVar, are.ExistingCollector,
				"包变量未回填为已注册实例：Inc() 会打进未暴露的计数器，告警静默失效")
		})
	}
}
