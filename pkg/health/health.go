// Package health 提供 /health 和 /ready Gin handler，用于 K8s 探针。
package health

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// checkTimeout 是单个 checker 的超时上限，与 readiness 探针显式 timeoutSeconds 2 对齐。
// REST（并行）与 gRPC（串行）两种调度共用同一常量，避免探针预算调整时出现两处漂移。
const checkTimeout = 2 * time.Second

// Checker 健康检查器接口。Check 在给定上下文中执行依赖健康检查，成功返回 nil，
// 失败返回描述性错误。调用方负责设置超时上下文。
type Checker interface {
	Check(ctx context.Context) error
}

// NamedChecker 带名称的健康检查器。嵌入 Checker 并额外提供 Name()，
// 用于错误报告中标识具体依赖（如 "mysql"、"redis"、"kafka"）。
type NamedChecker interface {
	Checker
	Name() string
}

// HealthHandler 返回 K8s liveness probe 使用的 Gin handler。
// 始终返回 200 OK —— liveness 仅验证进程存活，不检查外部依赖；
// 即使所有依赖不可用也不重启 Pod（避免级联重启风暴）。
func HealthHandler() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{"status": "ok"})
	}
}

// warnFromContext 是 checker panic WARN 的取源（H4：可替换的包级变量，默认
// logger.LFromContext；测试可注入 observer core 或自定义取源做断言）。
var warnFromContext = logger.LFromContext

// warnCheckerPanic 记录 checker panic 的 WARN。调用点位于外层 recover 的 deferred
// 函数内：若 WARN 取源自身 panic（如 logger 未初始化时 LFromContext 按 L13 panic），
// 该 panic 会从 deferred 函数逃逸并终止轮询协程，故 H4 要求由本内层 recover 兜住——
// 外层仍返回原 checker panic 对应的检查失败，WARN 失败只丢留痕不扩故障面。
func warnCheckerPanic(ctx context.Context, name string, r any) {
	defer func() { _ = recover() }()
	warnFromContext(ctx).Warn("health: checker panicked",
		zap.String("dependency", name),
		zap.String("panic", fmt.Sprint(r)),
	)
}

// checkWithRecover 执行单个 checker，返回依赖名与错误（错误文案已含依赖名）。
// checker 运行在 WaitGroup / 后台轮询协程内，panic 若不收敛会直接终止整个进程
// （gin.Recovery 只覆盖请求协程）；这里统一把 panic 收敛为检查失败，并记一条 WARN——
// K8s 探针只记状态码、不落响应体，WARN 是 checker panic 的唯一留痕。
//
// 语义边界：`checker.Name()` / `checker.Check()` 任一 panic（含
// `checker == nil` 时的 nil 指针 panic）均在此收敛，无需上层预先判 nil；nil checker
// 同 panic 一律归为「依赖检查失败」，readiness 置 NOT_SERVING。
//
// WARN 在错误值写回 err 命名返回值之后执行；取源经 warnFromContext 包级变量
// （H4 可替换），且由 warnCheckerPanic 的内层 recover 兜住 WARN 自身的 panic。
func checkWithRecover(ctx context.Context, checker NamedChecker) (name string, err error) {
	name = "unknown"
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: panic: %v", name, r)
			warnCheckerPanic(ctx, name, r)
		}
	}()
	name = checker.Name()
	if cerr := checker.Check(ctx); cerr != nil {
		return name, fmt.Errorf("%s: %w", name, cerr)
	}
	return name, nil
}

// ReadyHandler 返回 K8s readiness probe 使用的 Gin handler。
// 并行检查所有 checker（WaitGroup.Go），总耗时 = max(单个 checker 耗时) 而非 sum。
// 每个 checker 独立 checkTimeout（2s）超时，与 readiness 探针显式 timeoutSeconds 对齐。
// 收集所有失败的 checker 名称+错误（含 panic 收敛结果），以 503 响应一次性返回；
// 全部通过则返回 200 OK。
func ReadyHandler(checkers ...NamedChecker) gin.HandlerFunc {
	// 与 RegisterGRPCHealthInterval 同款防御：调用方以 `slice...` 传入的切片在注册后被改写
	// （追加复用底层数组 / 原地覆盖元素）会改变此后每个请求的检查集合，并与写入方形成数据竞争。
	// handler 每个请求都读该切片，克隆一次即可彻底解耦。
	checkers = slices.Clone(checkers)
	return func(ctx *gin.Context) {
		// 每个 checker 只写自己的下标（无共享可变状态、无需加锁），错误顺序与注册顺序一致
		results := make([]string, len(checkers))
		var wg sync.WaitGroup
		for i, checker := range checkers {
			wg.Go(func() {
				// 每个 checker 独立超时，确保总耗时不超过 K8s readiness 探针预算
				c, cancel := context.WithTimeout(ctx.Request.Context(), checkTimeout)
				defer cancel()
				if _, err := checkWithRecover(c, checker); err != nil {
					results[i] = err.Error()
				}
			})
		}
		wg.Wait()

		failed := make([]string, 0, len(results))
		for _, e := range results {
			if e != "" {
				failed = append(failed, e)
			}
		}
		// 任一 checker 失败返回 503 并列出全部错误；全通过则 200
		if len(failed) != 0 {
			ctx.JSON(http.StatusServiceUnavailable, gin.H{
				"status": "not ready",
				"errors": failed,
			})
		} else {
			ctx.JSON(http.StatusOK, gin.H{"status": "ready"})
		}
	}
}
