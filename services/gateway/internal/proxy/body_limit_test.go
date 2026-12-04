package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBodyLimit_ChunkedTooLargeRejectedBeforeHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	for _, path := range []string{"/string", "/header-now", "/early-response"} {
		r.POST(path, BodyLimit(), func(c *gin.Context) {
			if c.Request.URL.Path != "/early-response" {
				_, _ = io.ReadAll(c.Request.Body)
			}
			c.String(http.StatusOK, "must not reach client")
		})
	}

	for _, path := range []string{"/string", "/header-now", "/early-response"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("b", MaxBodyBytes+10)))
			req.ContentLength = -1
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
			assert.Empty(t, w.Body.String())
		})
	}
}

func TestBodyLimit_ExactLimitAllowed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/exact", BodyLimit(), func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.Len(t, body, MaxBodyBytes)
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodPost, "/exact", strings.NewReader(strings.Repeat("a", MaxBodyBytes)))
	req.ContentLength = -1
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)
}

func TestBodyLimit_KnownLengthTooLargeRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reached := false
	r := gin.New()
	r.POST("/known", BodyLimit(), func(c *gin.Context) {
		reached = true
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/known", nil)
	req.ContentLength = MaxBodyBytes + 1
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Empty(t, w.Body.String())
	assert.False(t, reached)
}
