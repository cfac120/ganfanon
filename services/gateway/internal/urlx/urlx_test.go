package urlx

import (
	"errors"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseHTTPURL(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantHost  string
		wantErr   error
		wantParse bool
	}{
		{name: "http 带 host", raw: "http://localhost:9200", wantHost: "localhost:9200"},
		{name: "https 带端口", raw: "https://user-svc:8081", wantHost: "user-svc:8081"},
		{name: "scheme 大小写不敏感", raw: "HTTP://Example.com", wantHost: "Example.com"},
		{name: "带路径仍通过内核（路径取舍归调用方）", raw: "http://localhost:9200/base", wantHost: "localhost:9200"},
		{name: "非 http scheme", raw: "ftp://localhost:9200", wantErr: ErrScheme},
		{name: "无 scheme", raw: "localhost:9200", wantErr: ErrScheme},
		{name: "缺 host", raw: "http://", wantErr: ErrNoHost},
		{name: "空串", raw: "", wantErr: ErrScheme},
		{name: "解析失败", raw: "http://[::1", wantParse: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := ParseHTTPURL(tt.raw)
			switch {
			case tt.wantParse:
				require.Error(t, err)
				assert.Nil(t, u)
				var uerr *url.Error
				assert.True(t, errors.As(err, &uerr), "解析失败须原样返回 *url.Error，got %T", err)
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
				require.NotNil(t, u, "scheme/host 不合格时仍返回已解析的 URL 供调用方回显")
			default:
				require.NoError(t, err)
				require.NotNil(t, u)
				assert.Equal(t, tt.wantHost, u.Host)
			}
		})
	}
}
