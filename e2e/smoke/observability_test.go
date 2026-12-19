package smoke

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestSmoke_ObservabilityConnectivity 只读观测连通性（阶段 6 第 7 条，必需项：环境须提供
// ES / Prometheus / Jaeger，缺即 Fatal、不 Skip）：三者的只读接口可达且返回合法 JSON。
// **不断言目标数、指标值或 trace 内容**——那是阶段 10 的可观测性套件；连通不代表 trace 链路可用。
func TestSmoke_ObservabilityConnectivity(t *testing.T) {
	kit := testkit.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, probe := range []struct{ name, baseURL, path string }{
		{"elasticsearch", kit.Cfg.ESURL, "/"},
		{"prometheus", kit.Cfg.PrometheusURL, "/api/v1/query?query=up"},
		{"jaeger", kit.Cfg.JaegerURL, "/api/services"},
	} {
		t.Run(probe.name, func(sub *testing.T) {
			client, err := kit.ProbeClient(probe.baseURL)
			if err != nil {
				sub.Fatalf("建 %s 探针客户端: %v", probe.name, err)
			}
			resp, err := client.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: probe.path})
			if err != nil {
				sub.Fatalf("%s 只读连通性失败（base=%s，观测组件是否已启动？）: %v", probe.name, probe.baseURL, err)
			}
			testkit.ExpectStatus(sub, resp, http.StatusOK)
			var body any
			if err := json.Unmarshal(resp.Body, &body); err != nil {
				sub.Errorf("%s 响应非合法 JSON: %v", probe.name, err)
			}
		})
	}
}
