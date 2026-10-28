package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReadyGateHandler_RequestBodyLimit(t *testing.T) {
	var nextCalls int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&nextCalls, 1)
		w.WriteHeader(http.StatusOK)
	})
	handler := readyGateHandler(&atomic.Bool{}, next)

	t.Run("HTTP/1.1 超限 413", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader("x"))
		req.ContentLength = maxRequestBodyBytes + 1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Zero(t, atomic.LoadInt32(&nextCalls))
	})

	t.Run("未知长度小请求放行", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader("x"))
		req.ContentLength = -1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, int32(1), atomic.LoadInt32(&nextCalls),
			"chunked/未知长度请求必须交由 MaxBytesReader 流式限制")
	})

	t.Run("未知长度超限 413", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register",
			strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1)))
		req.ContentLength = -1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Zero(t, atomic.LoadInt32(&nextCalls))
	})

	t.Run("h2c REST 超限 413", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader("x"))
		req.ProtoMajor, req.ProtoMinor = 2, 0
		req.ContentLength = maxRequestBodyBytes + 1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Zero(t, atomic.LoadInt32(&nextCalls))
	})

	t.Run("h2c gRPC 由 MaxRecvMsgSize 限制", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/ceramic_trade.user.v1.UserService/GetUser", strings.NewReader("x"))
		req.ProtoMajor, req.ProtoMinor = 2, 0
		req.Header.Set("Content-Type", "application/grpc")
		req.ContentLength = maxRequestBodyBytes + 1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, int32(1), atomic.LoadInt32(&nextCalls))
	})
}
