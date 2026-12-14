package testkit

import (
	"fmt"
	"net"
	"testing"
	"time"
)

// InternalPorts 是 Compose 下不应对宿主映射的内部端口（安全基线④ / GW17 / INF3 / INF9）：
// 内部 REST/gRPC 8081–8086、gateway admin 9080、独立 metrics 9081/9085/9086。
// 不含公开 :8080 与本地直连 WS :8089。
var InternalPorts = []int{8081, 8082, 8083, 8084, 8085, 8086, 9080, 9081, 9085, 9086}

// TCPReachable 探测 host:port 是否可建立 TCP 连接（可达=true）。
func TCPReachable(host string, port int, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", host, port), timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// AssertHostUnreachable 断言内部端口对宿主不可达（安全基线④）。
func AssertHostUnreachable(t *testing.T, host string, ports []int) {
	t.Helper()
	for _, p := range ports {
		if TCPReachable(host, p, time.Second) {
			t.Errorf("内部端口 %s:%d 不应对宿主可达（安全基线④）", host, p)
		}
	}
}
