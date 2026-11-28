package handler

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
)

// TestRespondError — E12：唯一出口 apperr.NewErrorResponse，三形态均不得手拼 gin.H。
func TestRespondError(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
		wantHTTP int
	}{
		{"pointer_app_error", apperr.ErrNotFound.WithMessage("gone"), 40400, http.StatusNotFound},
		{"value_app_error", apperr.ErrForbidden, 40300, http.StatusForbidden},
		{"plain_error_falls_back_to_500", errors.New("db exploded"), 50000, http.StatusInternalServerError},
		{"wrapped_app_error", errors.Join(errors.New("ctx"), apperr.ErrInvalidParam), 40001, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, w := testutil.JSONContext(t, "GET", "/x", "")
			respondError(ctx, c.err)
			require.Equal(t, c.wantHTTP, w.Code)
			m := decode(t, w)
			require.Equal(t, float64(c.wantCode), m["code"])
			require.Contains(t, m, "message")
			require.Contains(t, m, "trace_id")
			require.Len(t, m, 3, "错误 envelope 恰三字段")
			if c.name == "plain_error_falls_back_to_500" {
				require.NotContains(t, m["message"], "db exploded", "不得泄露内部错误细节")
			}
		})
	}
}

// TestRespondCursor — §九 通用约定 ②：数组键统一 items，空页无 next_cursor 键。
func TestRespondCursor(t *testing.T) {
	t.Run("empty_page_omits_next_cursor", func(t *testing.T) {
		ctx, w := testutil.JSONContext(t, "GET", "/x", "")
		respondCursor(ctx, []string{}, "")
		require.Equal(t, http.StatusOK, w.Code)
		m := decode(t, w)
		require.Contains(t, m, "items")
		require.NotContains(t, m, "next_cursor")
		require.Empty(t, m["items"])
	})
	t.Run("nil_items_still_array", func(t *testing.T) {
		ctx, w := testutil.JSONContext(t, "GET", "/x", "")
		respondCursor(ctx, nil, "")
		m := decode(t, w)
		require.Contains(t, m, "items")
		require.NotNil(t, m["items"], "items 须为数组而非 null")
	})
	t.Run("with_cursor", func(t *testing.T) {
		ctx, w := testutil.JSONContext(t, "GET", "/x", "")
		respondCursor(ctx, []string{"a"}, "nc")
		m := decode(t, w)
		require.Equal(t, "nc", m["next_cursor"])
		require.Len(t, m["items"], 1)
	})
}

// TestRespondNoContent — 204 无响应体。
func TestRespondNoContent(t *testing.T) {
	ctx, w := testutil.JSONContext(t, "POST", "/x", "")
	respondNoContent(ctx)
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Empty(t, w.Body.String())
}
