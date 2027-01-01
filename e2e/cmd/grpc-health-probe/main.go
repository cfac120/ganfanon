// Command grpc-health-probe 是标准 grpc.health.v1.Health.Check 客户端（04 阶段 11 操作 3）：
// 仅实现标准 Health Check（-addr / -service，缺省 service=ready），供阶段 12.2 第 15 项在
// payment/ca 容器内实证 gRPC readiness。支持 h2c 明文（credentials/insecure，不引入 TLS 依赖）、
// 有界超时与协议枚举状态输出；不 import 业务 internal、不读取或输出任何 Secret。
//
// 用法：
//
//	grpc-health-probe -addr=localhost:8085 -service=ready -timeout=5s
//
// 退出码：取得 SERVING → 0；其它枚举状态（NOT_SERVING/UNKNOWN/SERVICE_UNKNOWN）→ 1；
// 连接/超时/参数错误 → 非零。stdout 仅输出协议枚举值一行。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("grpc-health-probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "", "gRPC Health 地址 host:port（h2c 明文）")
	service := fs.String("service", "ready", "Health Check 服务名")
	timeout := fs.Duration("timeout", 5*time.Second, "有界 dial+check 超时")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *addr == "" {
		_, _ = fmt.Fprintln(stderr, "缺 -addr（gRPC Health 地址 host:port）")
		return 2
	}
	if *timeout <= 0 {
		_, _ = fmt.Fprintln(stderr, "-timeout 须为正时长")
		return 2
	}
	status, err := check(*addr, *service, *timeout)
	if err != nil {
		// 错误信息不含 Secret（仅地址/服务名/超时与 gRPC 状态码）。
		_, _ = fmt.Fprintln(stderr, "health check 失败:", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, status)
	if status != "SERVING" {
		return 1
	}
	return 0
}

// check 发一次标准 grpc.health.v1.Health.Check，返回协议枚举状态字符串。
func check(addr, service string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return "", fmt.Errorf("dial %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: service})
	if err != nil {
		// 标准 Health 服务对未注册服务返回 gRPC NotFound，语义即协议枚举 SERVICE_UNKNOWN。
		if status.Code(err) == codes.NotFound {
			return "SERVICE_UNKNOWN", nil
		}
		return "", fmt.Errorf("Health.Check(service=%q): %w", service, err)
	}
	return statusString(resp.GetStatus()), nil
}

// statusString 把协议枚举映射为封闭字符串集合（不输出任何其它内容）。
func statusString(s healthpb.HealthCheckResponse_ServingStatus) string {
	switch s {
	case healthpb.HealthCheckResponse_SERVING:
		return "SERVING"
	case healthpb.HealthCheckResponse_NOT_SERVING:
		return "NOT_SERVING"
	case healthpb.HealthCheckResponse_SERVICE_UNKNOWN:
		return "SERVICE_UNKNOWN"
	default:
		return "UNKNOWN"
	}
}
