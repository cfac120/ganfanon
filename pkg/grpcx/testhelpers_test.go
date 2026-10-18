package grpcx_test

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"google.golang.org/grpc"
)

// setFileLogger 以 development 模式初始化落盘 logger，返回日志目录（供断言
// 读取日志内容）。仅限 bubble 外的测试使用；bubble 内一律用
// testutil.BubbleSafeLogger（原因见其 doc）。MustNew 返回的 cleanup 只关
// writer 不清全局，故清理须同时 Reset，避免 stale logger 泄漏给后续测试。
func setFileLogger(t *testing.T) string {
	t.Helper()
	logger.Reset()
	dir := t.TempDir()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(dir))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})
	return dir
}

// fakeServerStream 是包内共享的 grpc.ServerStream 最小测试替身：
// Context() 供认证拦截器读身份（只读 ctx 与 FullMethod），RecvMsg 供流式校验层
// 消费——按具体类型填充（测试替身写死类型，避免值拷贝 proto 消息触发 copylocks）。
// 其余方法由嵌入接口承担，测试不触达。
type fakeServerStream struct {
	grpc.ServerStream
	ctx      context.Context
	pageSize int32
}

func (f *fakeServerStream) Context() context.Context { return f.ctx }

func (f *fakeServerStream) RecvMsg(m any) error {
	if dst, ok := m.(*commonv1.Pagination); ok {
		dst.Page, dst.PageSize = 1, f.pageSize
	}
	return nil
}
