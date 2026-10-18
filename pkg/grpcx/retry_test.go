package grpcx_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// TestWithRetryable verifies the context-based retryable marker.
// Go contexts are immutable: WithRetryable must return a new context
// with the marker set, leaving the original unchanged.
func TestWithRetryable(t *testing.T) {
	ctx := context.Background()
	assert.False(t, grpcx.IsRetryable(ctx), "unmarked context must not be retryable")

	marked := grpcx.WithRetryable(ctx)
	assert.True(t, grpcx.IsRetryable(marked), "marked context must be retryable")
	assert.False(t, grpcx.IsRetryable(ctx), "original context must remain unmarked")
}

// TestRetryInterceptor_RetriesOnTransient verifies that a transient error
// triggers retry and the interceptor succeeds once the downstream recovers.
// maxRetries=2 means up to 2 retries after the initial attempt = 3 total calls.
func TestRetryInterceptor_RetriesOnTransient(t *testing.T) {
	// 退避走假时钟：bubble 内 time.After 即时到期，零真实等待且消 timing 抖动。
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		ctx := grpcx.WithRetryable(context.Background())

		invokeN := 0
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			invokeN++
			if invokeN <= 2 {
				return status.Error(codes.Unavailable, "transient")
			}
			return nil
		}

		interceptor := grpcx.RetryInterceptor("test", 2)
		err := interceptor(ctx, "", nil, nil, nil, invoker)
		assert.NoError(t, err)
		assert.Equal(t, 3, invokeN, "initial + 2 retries = 3 total calls")
	})
}

// TestRetryInterceptor_SkipsCircuitOpen verifies that ErrCircuitOpen is
// never retried, even when the context is marked retryable.
func TestRetryInterceptor_SkipsCircuitOpen(t *testing.T) {
	ctx := grpcx.WithRetryable(t.Context())

	invokeN := 0
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		invokeN++
		return grpcx.ErrCircuitOpen
	}

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	interceptor := grpcx.RetryInterceptor("test", 2)
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	assert.ErrorIs(t, err, grpcx.ErrCircuitOpen)
	assert.Equal(t, 1, invokeN, "ErrCircuitOpen must not be retried")
}

// TestRetryInterceptor_NoRetryWithoutMarker verifies that even transient
// errors are not retried when the context lacks the retryable marker.
func TestRetryInterceptor_NoRetryWithoutMarker(t *testing.T) {
	invokeN := 0
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		invokeN++
		return status.Error(codes.Unavailable, "transient")
	}

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	// t.Context() is NOT marked retryable, so no retry should occur.
	interceptor := grpcx.RetryInterceptor("test", 2)
	err = interceptor(t.Context(), "", nil, nil, conn, invoker)
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, invokeN, "without retryable marker, no retry must occur")
}

// TestRetryInterceptor_CtxCancelled verifies that a cancelled context
// stops retry immediately (does not exhaust all retries).
// It uses an explicitly cancelled context to eliminate timing races.
func TestRetryInterceptor_CtxCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // immediately cancel — deterministic, no race
	ctx = grpcx.WithRetryable(ctx)

	invokeN := 0
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		invokeN++
		return status.Error(codes.Unavailable, "transient")
	}

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	interceptor := grpcx.RetryInterceptor("test", 2)
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled, "cancelled context must return context.Canceled")
	assert.Equal(t, codes.Canceled, status.Code(err), "状态码必须保真（H-2：不得退化为 Unknown）")
	assert.Equal(t, 0, invokeN, "cancelled context must not invoke downstream")
}

// TestRetryInterceptor_CtxDeadlineExceeded 验证 deadline 已过的 ctx 在首次调用前
// 即返回，且状态码保真为 DeadlineExceeded（fmt.Errorf 包裹会退化为 Unknown）。
func TestRetryInterceptor_CtxDeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	ctx = grpcx.WithRetryable(ctx)

	invokeN := 0
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		invokeN++
		return status.Error(codes.Unavailable, "transient")
	}

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	err = grpcx.RetryInterceptor("test", 2)(ctx, "", nil, nil, conn, invoker)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
	assert.Equal(t, 0, invokeN, "deadline 已过不得调用下游")
}

// TestRetryInterceptor_ExhaustionLogs verifies that when all retries are
// exhausted (initial attempt + maxRetries all fail), a WARN-level log is
// emitted. Uses a generous timeout to avoid timing races.
func TestRetryInterceptor_ExhaustionLogs(t *testing.T) {
	tmpDir := setFileLogger(t)

	// 预热：lumberjack 首次 open 会启动后台 mill 轮转 goroutine（startMill.Do，全进程
	// 一次）。若它在 bubble 内被首次写触发创建，bubble 主协程退出后会残留一个阻塞协程，
	// synctest 报 "deadlock: main bubble goroutine has exited but blocked goroutines
	// remain"。故在进入 bubble 前先写一行，把该 goroutine 留在 bubble 外——预热内容为
	// INFO 且不含 "retry"，不会被本用例末尾的日志扫描误判。
	logger.L().Info("warmup logger before entering synctest bubble")
	_ = logger.L().Sync()

	// 假时钟：本用例的全部墙钟耗时来自两次**真实**指数退避（100ms + 200ms，见
	// computeBackoff），实测占本包测试总耗时 0.59s 中的 0.35s（59%）。放入 bubble 后
	// RetryInterceptor 内的 time.After(backoff) 走假时钟，退避瞬间推进完毕，用例耗时
	// 归零且不再依赖真实时钟余量（同文件另两个重试用例已用 synctest，见 :44/:243）。
	synctest.Test(t, func(t *testing.T) {

		// Generous timeout — all retries must complete before expiry.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ctx = grpcx.WithRetryable(ctx)

		invokeN := 0
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			invokeN++
			return status.Error(codes.Unavailable, "transient")
		}

		conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()

		interceptor := grpcx.RetryInterceptor("test", 2)
		err = interceptor(ctx, "", nil, nil, conn, invoker)
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.Equal(t, 3, invokeN, "initial + 2 retries = 3 total calls before exhaustion")

		// Flush logs to disk before reading.
		_ = logger.L().Sync()

		entries, readErr := os.ReadDir(tmpDir)
		require.NoError(t, readErr)

		found := false
		for _, entry := range entries {
			f, openErr := os.Open(filepath.Join(tmpDir, entry.Name()))
			require.NoError(t, openErr)
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				var m map[string]any
				if jsonErr := json.Unmarshal(scanner.Bytes(), &m); jsonErr != nil {
					continue
				}
				level, _ := m["level"].(string)
				msg, _ := m["msg"].(string)
				if strings.EqualFold(level, "warn") && strings.Contains(strings.ToLower(msg), "retry") {
					found = true
				}
			}
			_ = f.Close()
		}
		assert.True(t, found, "retry exhaustion must emit a WARN-level log with 'retry' in message")
	})
}

// TestRetryInterceptor_ErrorCodeDecisions is a table-driven test covering
// every error code to verify retry vs skip decisions.
// Transient codes (Unavailable, DeadlineExceeded, ResourceExhausted,
// Aborted) must be retried. Caller errors and all other codes must not.
// ErrCircuitOpen is tested separately in TestRetryInterceptor_SkipsCircuitOpen.
func TestRetryInterceptor_ErrorCodeDecisions(t *testing.T) {
	tests := []struct {
		name      string
		code      codes.Code
		wantRetry bool
	}{
		// Transient errors — retry per CLAUDE.md section 11.4.
		{name: "Unavailable", code: codes.Unavailable, wantRetry: true},
		{name: "DeadlineExceeded", code: codes.DeadlineExceeded, wantRetry: true},
		{name: "ResourceExhausted", code: codes.ResourceExhausted, wantRetry: true},
		{name: "Aborted", code: codes.Aborted, wantRetry: true},
		// Caller errors — no retry per CLAUDE.md section 11.4.
		{name: "InvalidArgument", code: codes.InvalidArgument, wantRetry: false},
		{name: "NotFound", code: codes.NotFound, wantRetry: false},
		{name: "PermissionDenied", code: codes.PermissionDenied, wantRetry: false},
		{name: "Unauthenticated", code: codes.Unauthenticated, wantRetry: false},
		{name: "AlreadyExists", code: codes.AlreadyExists, wantRetry: false},
		{name: "FailedPrecondition", code: codes.FailedPrecondition, wantRetry: false},
		// Other codes — no retry.
		{name: "Internal", code: codes.Internal, wantRetry: false},
		{name: "Canceled", code: codes.Canceled, wantRetry: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 重试路径含真实退避，bubble 内假时钟零等待；conn 不被假 invoker
			// 触达，传 nil 即可（避免在 bubble 内创建 ClientConn）。
			testutil.BubbleSafeLogger(t)

			synctest.Test(t, func(t *testing.T) {
				ctx := grpcx.WithRetryable(context.Background())

				invokeN := 0
				invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
					invokeN++
					return status.Error(tt.code, "test error")
				}

				interceptor := grpcx.RetryInterceptor("test", 2)
				err := interceptor(ctx, "", nil, nil, nil, invoker)
				require.Error(t, err)
				assert.Equal(t, tt.code, status.Code(err))

				if tt.wantRetry {
					assert.Greater(t, invokeN, 1, "transient error %s must be retried", tt.code)
				} else {
					assert.Equal(t, 1, invokeN, "non-transient error %s must not be retried", tt.code)
				}
			})
		})
	}
}

// TestRetryInterceptor_ZeroMaxRetries 验证 maxRetries <= 0 时 panic。
// 零或负重试次数无意义，构造期 fail-fast 比运行期行为异常更易诊断。
func TestRetryInterceptor_ZeroMaxRetries(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.RetryInterceptor("test", 0)
	}, "maxRetries=0 应 panic")

	assert.Panics(t, func() {
		grpcx.RetryInterceptor("test", -1)
	}, "maxRetries<0 应 panic")
}

// TestRetryInterceptor_MaxRetriesLimit 验证重试次数上限守卫：
// 项目口径最多 5 次、上限 10——超过上限退避必然 clamp 到 5s 且位移溢出，
// 构造期 panic 拦截。
func TestRetryInterceptor_MaxRetriesLimit(t *testing.T) {
	assert.NotPanics(t, func() {
		grpcx.RetryInterceptor("test", 10)
	}, "maxRetries=10 是允许的上限")

	assert.Panics(t, func() {
		grpcx.RetryInterceptor("test", 11)
	}, "maxRetries>10 应 panic（退避位移溢出风险）")
}
