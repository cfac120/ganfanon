package testkit

import (
	"net"
	"testing"
	"time"
)

func TestTCPReachable_OpenAndClosed(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if !TCPReachable("127.0.0.1", port, time.Second) {
		t.Errorf("监听端口 %d 应可达", port)
	}
	_ = l.Close()
	if TCPReachable("127.0.0.1", port, 200*time.Millisecond) {
		t.Errorf("关闭端口 %d 应不可达", port)
	}
}

func TestInternalPorts_Coverage(t *testing.T) {
	// 内部 REST/gRPC 8081-8086 + gateway admin 9080 + 独立 metrics 9081/9085/9086；
	// 不含公开 8080 与本地 WS 8089。
	want := map[int]bool{8081: true, 8082: true, 8083: true, 8084: true, 8085: true, 8086: true, 9080: true, 9081: true, 9085: true, 9086: true}
	got := map[int]bool{}
	for _, p := range InternalPorts {
		got[p] = true
	}
	for p := range want {
		if !got[p] {
			t.Errorf("InternalPorts 缺 %d", p)
		}
	}
	if got[8080] || got[8089] {
		t.Error("InternalPorts 不应含公开 8080 / WS 8089")
	}
}
