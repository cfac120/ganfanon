// Package client 承载 order-svc 的出站 gRPC 适配器与 S3 媒体客户端（GC25 入站薄壳
// 的出站对偶：适配器只做调用标记、错误映射与端点配置，业务编排在 service）。
// 四条链的弹性配置（G14）在本包定义、组件⑨经 New*Conn 各构造一次物理连接；
// 重试语义由 grpcx.WithRetryable 标记决定——写方法永不标记（超时改走幂等查询）。
package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// fallbackError 包裹「未登记 gRPC code 兜底为 ErrInternal」的映射结果，保留 E9 / E11
// 的 fellBack 信号。映射点在本包（出站唯一出口），但 WARN 审计需业务 action / resource
// 上下文（L18 / L20），故由 service 层调用点经 FellBack 判定后落审计。
type fallbackError struct {
	mapped   error
	original error
}

func (e *fallbackError) Error() string {
	return fmt.Sprintf("%s; original gRPC error: %v", e.mapped, e.original)
}
func (e *fallbackError) Unwrap() []error { return []error{e.mapped, e.original} }

// FellBack 报告 err 是否为 E9 的兜底结果（未登记 code / 非 gRPC 错误 → ErrInternal）。
// 为 true 时调用方必须输出携带原始 error 的 WARN 审计（E11 / E13）。
func FellBack(err error) bool {
	var fe *fallbackError
	return errors.As(err, &fe)
}

// AuditFallback 在调用方的响应 / 消费边界为未登记 gRPC code 补 WARN 审计。
// action / resource 由最懂业务语义的调用方给出；error 字段保留上游原始错误。
func AuditFallback(ctx context.Context, err error, userID, action, resource, result string) {
	if !FellBack(err) {
		return
	}
	logger.AuditFailureWithFields(logger.LFromContext(ctx), userID, action, resource, result, zap.Error(err))
}

// mappedError 已登记 code 的映射结果：apperr 哨兵供 errors.Is 业务分类，
// 原始 gRPC error 经 Unwrap 保留——Aborted 与 FailedPrecondition 同映射为
// ErrFailedPrecondition，但 O1 台账清理 / OR4 瞬态裁决须按真实 code 区分
// （计划组件③「适配器保留真实 gRPC code」）。
type mappedError struct {
	mapped   error
	original error
}

func (e *mappedError) Error() string   { return e.mapped.Error() }
func (e *mappedError) Unwrap() []error { return []error{e.mapped, e.original} }

// call 统一出站调用口径：retryable=true 标记 grpcx.WithRetryable（仅幂等读方法，
// §一弹性表）；错误经 apperr.FromGRPCErrorWithFallback 映射并保留真实 gRPC code
// 语义（Aborted/Unavailable 等不得提前吞成普通错误）；兜底信号经 fallbackError 上抛。
// 适配器层每方法只发一次调用——重试是拦截器职责，写方法不标记即不会被重试。
func call[Resp any](ctx context.Context, retryable bool, fn func(context.Context) (Resp, error)) (Resp, error) {
	if retryable {
		ctx = grpcx.WithRetryable(ctx)
	}
	resp, err := fn(ctx)
	if err != nil {
		var zero Resp
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			return zero, &fallbackError{mapped: appErr, original: err}
		}
		return zero, &mappedError{mapped: appErr, original: err}
	}
	return resp, nil
}
