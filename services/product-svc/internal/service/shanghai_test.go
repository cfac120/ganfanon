package service

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestShanghaiLocation_FailFast 锁 GC28 ④ fail-fast：loader 失败即 panic（不得静默回退 UTC）。
func TestShanghaiLocation_FailFast(t *testing.T) {
	prev := shanghaiLoader
	t.Cleanup(func() { shanghaiLoader = prev })

	shanghaiLoader = func(name string) (*time.Location, error) {
		return nil, errors.New("unknown time zone")
	}
	require.Panics(t, func() { ShanghaiLocation() })

	shanghaiLoader = func(name string) (*time.Location, error) {
		return time.UTC, nil
	}
	require.NotPanics(t, func() { ShanghaiLocation() })
}
