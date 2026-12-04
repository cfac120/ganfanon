package apperr_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAs 锁定 As 的取值次序：*AppError（非 nil）优先于 AppError 值，取不到返回 false。
func TestAs(t *testing.T) {
	custom := apperr.ErrNotFound.WithMessage("no such order")

	t.Run("指针形态（含包装）", func(t *testing.T) {
		got, ok := apperr.As(fmt.Errorf("fetch failed: %w", custom))
		require.True(t, ok)
		assert.Equal(t, apperr.AppError{Code: 40400, Message: "no such order", HTTPStatus: 404}, got)
	})
	t.Run("值形态（含包装）", func(t *testing.T) {
		got, ok := apperr.As(fmt.Errorf("upstream: %w", apperr.ErrUpstreamUnavailable))
		require.True(t, ok)
		assert.Equal(t, apperr.ErrUpstreamUnavailable, got)
	})
	t.Run("指针形态优先于链中更靠前的值形态", func(t *testing.T) {
		got, ok := apperr.As(errors.Join(apperr.ErrForbidden, custom))
		require.True(t, ok)
		assert.Equal(t, apperr.AppError{Code: 40400, Message: "no such order", HTTPStatus: 404}, got)
	})
	t.Run("typed-nil 指针不算命中", func(t *testing.T) {
		_, ok := apperr.As(fmt.Errorf("wrap: %w", (*apperr.AppError)(nil)))
		assert.False(t, ok)
	})
	t.Run("typed-nil 指针之后仍有值形态则取值", func(t *testing.T) {
		got, ok := apperr.As(errors.Join(fmt.Errorf("wrap: %w", (*apperr.AppError)(nil)), apperr.ErrNotFound))
		require.True(t, ok)
		assert.Equal(t, apperr.ErrNotFound, got)
	})
	t.Run("非 AppError", func(t *testing.T) {
		_, ok := apperr.As(errors.New("plain"))
		assert.False(t, ok)
	})
	t.Run("nil", func(t *testing.T) {
		_, ok := apperr.As(nil)
		assert.False(t, ok)
	})
}
