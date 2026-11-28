// Package client 承载 notify-svc 的出站适配器：user-svc 只读 gRPC（唯一一条物理连接）
// 与自建 SMTP / 附件下载（N19）。适配器只做调用标记、错误映射与端点配置，
// 业务编排在 service（GC25）。ST2：本包自写，不 import 他服务 internal。
package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/apperr"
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

// Unwrap 同时保留映射哨兵与原始 gRPC error：errors.Is 命中 apperr.Err*，
// status.Code 仍取真实码（握手 NotFound / Unavailable 分流据此判定）。
func (e *fallbackError) Unwrap() []error { return []error{e.mapped, e.original} }

// mappedError 是已登记 code 的映射结果，同样保留原始 gRPC error。
type mappedError struct {
	mapped   error
	original error
}

func (e *mappedError) Error() string   { return e.mapped.Error() }
func (e *mappedError) Unwrap() []error { return []error{e.mapped, e.original} }

// FellBack 报告 err 是否为 E9 的兜底结果（未登记 code / 非 gRPC 错误 → ErrInternal）。
// 为 true 时调用方必须落携带原始 error 的 WARN 审计（E11 / N38）。
func FellBack(err error) bool {
	_, ok := errors.AsType[*fallbackError](err)
	return ok
}

// wrapCallError 是出站错误的唯一映射出口。
func wrapCallError(err error) error {
	appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
	if fellBack {
		return &fallbackError{mapped: appErr, original: err}
	}
	return &mappedError{mapped: appErr, original: err}
}

// call 发一次调用并映射错误。重试是拦截器职责（由 grpcx.WithRetryable 标记决定），
// 适配器每方法只发一次——不得在此自行循环重试。
func call[Resp any](ctx context.Context, fn func(context.Context) (Resp, error)) (Resp, error) {
	resp, err := fn(ctx)
	if err != nil {
		var zero Resp
		return zero, wrapCallError(err)
	}
	return resp, nil
}

// mappedAppError 取适配器包裹里的 *AppError；非适配器错误返回 nil。
func mappedAppError(err error) (*apperr.AppError, bool) {
	if me, ok := errors.AsType[*mappedError](err); ok {
		if ae, ok := me.mapped.(*apperr.AppError); ok {
			return ae, false
		}
	}
	if fe, ok := errors.AsType[*fallbackError](err); ok {
		if ae, ok := fe.mapped.(*apperr.AppError); ok {
			return ae, true
		}
	}
	return nil, false
}
