package main

import (
	"bytes"
	"net"
	"regexp"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// startHealthServer 起一个真实 gRPC Health 服务（loopback 随机端口），注册 ready=SERVING、
// other=NOT_SERVING，供探针发标准 grpc.health.v1.Health.Check。
func startHealthServer(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	s := grpc.NewServer()
	hs := health.NewServer()
	hs.SetServingStatus("ready", healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus("other", healthpb.HealthCheckResponse_NOT_SERVING)
	healthpb.RegisterHealthServer(s, hs)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(func() { s.Stop() })
	return lis.Addr().String()
}

// TestProbe_ServingReady 按 -service=ready 发标准 Health.Check，SERVING 时退出 0、stdout 仅枚举值。
func TestProbe_ServingReady(t *testing.T) {
	addr := startHealthServer(t)
	var out, errBuf bytes.Buffer
	code := run([]string{"-addr", addr, "-service", "ready", "-timeout", "3s"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("SERVING 应退出 0: code=%d stderr=%s", code, errBuf.String())
	}
	if got := out.String(); got != "SERVING\n" {
		t.Fatalf("stdout 应仅为枚举值 SERVING: %q", got)
	}
}

// TestProbe_ServiceFlagHonored -service 决定查询的服务名：other=NOT_SERVING（非 ready 的 SERVING）。
func TestProbe_ServiceFlagHonored(t *testing.T) {
	addr := startHealthServer(t)
	var out, errBuf bytes.Buffer
	code := run([]string{"-addr", addr, "-service", "other", "-timeout", "3s"}, &out, &errBuf)
	if out.String() != "NOT_SERVING\n" {
		t.Fatalf("-service=other 应查得 NOT_SERVING: %q", out.String())
	}
	if code == 0 {
		t.Fatal("NOT_SERVING 应退出非零")
	}
}

// TestProbe_ServiceUnknown 未注册服务返回 SERVICE_UNKNOWN（协议枚举）；非 SERVING 枚举按文档退出非零。
func TestProbe_ServiceUnknown(t *testing.T) {
	addr := startHealthServer(t)
	var out, errBuf bytes.Buffer
	code := run([]string{"-addr", addr, "-service", "nonexistent", "-timeout", "3s"}, &out, &errBuf)
	if out.String() != "SERVICE_UNKNOWN\n" {
		t.Fatalf("未注册服务应输出 SERVICE_UNKNOWN: %q", out.String())
	}
	if code == 0 {
		t.Fatal("SERVICE_UNKNOWN 非 SERVING，应退出非零")
	}
}

// TestProbe_TimeoutNonZero 有界超时：连接被接受但不应答 → 超时退出非零。
func TestProbe_TimeoutNonZero(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	var (
		accepted []net.Conn
		acceptWG sync.WaitGroup
	)
	t.Cleanup(func() {
		_ = lis.Close()
		acceptWG.Wait()
		for _, conn := range accepted {
			_ = conn.Close()
		}
	})
	// 接受连接但挂起不应答（模拟停机窗口不应答的 gRPC 端口）。
	acceptWG.Add(1)
	go func() {
		defer acceptWG.Done()
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			accepted = append(accepted, conn)
		}
	}()
	var out, errBuf bytes.Buffer
	start := time.Now()
	code := run([]string{"-addr", lis.Addr().String(), "-service", "ready", "-timeout", "300ms"}, &out, &errBuf)
	if code == 0 {
		t.Fatal("超时应退出非零")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("应在有界超时附近退出: %v", elapsed)
	}
}

// TestProbe_StatusEnumOnly_NoSecret stdout 仅协议枚举值，不含任何 Secret 形态。
func TestProbe_StatusEnumOnly_NoSecret(t *testing.T) {
	addr := startHealthServer(t)
	enum := regexp.MustCompile(`^(SERVING|NOT_SERVING|UNKNOWN|SERVICE_UNKNOWN)\n$`)
	for _, svc := range []string{"ready", "other", "nonexistent"} {
		var out, errBuf bytes.Buffer
		_ = run([]string{"-addr", addr, "-service", svc, "-timeout", "3s"}, &out, &errBuf)
		if !enum.MatchString(out.String()) {
			t.Errorf("stdout 非协议枚举值: %q", out.String())
		}
	}
}

// TestProbe_MissingAddr 缺 -addr 退出非零并说明。
func TestProbe_MissingAddr(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run([]string{"-service", "ready"}, &out, &errBuf); code == 0 {
		t.Fatal("缺 -addr 应退出非零")
	}
}
