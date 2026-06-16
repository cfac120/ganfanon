// Package health 提供 /health 和 /ready Gin handler，用于 K8s 探针。
package health

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"
)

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

// ReadyHandler 返回 K8s readiness probe 使用的 Gin handler。
// 并行检查所有 checker（通过 errgroup），总耗时 = max(单个 checker 耗时) 而非 sum。
// 每个 checker 独立 2s 超时，确保在 K8s readiness 探针 timeoutSeconds 预算内完成。
// 收集所有失败的 checker 名称+错误，以 503 响应一次性返回；
// 全部通过则返回 200 OK。mutex 保护 errors slice 在并发 append 时无竞态。
func ReadyHandler(checkers ...NamedChecker) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		// 预声明 mutex 和 errors slice，供并发 goroutine 安全收集失败信息
		var (
			mu     sync.Mutex
			errors []string
		)
		// errgroup 提供派生 context，但不依赖其错误传播（goroutine 始终返回 nil）
		g, gctx := errgroup.WithContext(ctx.Request.Context())
		for _, checker := range checkers {
			g.Go(func() error {
				// 每个 checker 独立 2s 超时，确保总耗时不超过 K8s readiness 探针预算
				c, cancel := context.WithTimeout(gctx, 2*time.Second)
				defer cancel()
				if err := checker.Check(c); err != nil {
					// mutex 保护 errors slice 的并发 append
					mu.Lock()
					errors = append(errors, fmt.Sprintf("%s: %v", checker.Name(), err))
					mu.Unlock()
				}
				return nil // 始终返回 nil，错误通过 errors slice 收集
			})
		}
		// errgroup 永不会返回错误，仅用其 Wait 同步所有 goroutine 完成
		_ = g.Wait()
		// 任一 checker 失败返回 503 并列出全部错误；全通过则 200
		if len(errors) != 0 {
			ctx.JSON(http.StatusServiceUnavailable, gin.H{
				"status": "not ready",
				"errors": errors,
			})
		} else {
			ctx.JSON(http.StatusOK, gin.H{"status": "ready"})
		}
	}
}
