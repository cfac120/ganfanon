package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestActorDialWS_AppendsLoginTokenWithoutExposingIt WS 握手凭据是查询参数 token（N1，直连 notify
// 不经 gateway）。Actor.DialWS 须在内部拼上当前 access token，调用方不接触裸 token——避免它经
// t.Fatalf / 证据泄漏（GC46）。
func TestActorDialWS_AppendsLoginTokenWithoutExposingIt(t *testing.T) {
	var gotToken atomic.Value
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken.Store(r.URL.Query().Get("token"))
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient("http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	kit := &Kit{T: t, HTTP: client, Cfg: &Config{}}
	a := &Actor{kit: kit, UserID: "u1", Email: "cust@e2e.invalid", accessToken: fakeAccessToken, http: client}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := a.DialWS(t, ctx, wsURL(srv), true)
	if err != nil {
		t.Fatalf("Actor.DialWS: %v", err)
	}
	if got := gotToken.Load(); got != fakeAccessToken {
		t.Errorf("服务端收到的 token = %v, want 当前 access token", got)
	}
	if err := ws.Close(); err != nil {
		t.Errorf("关闭连接: %v", err)
	}
}

// TestActorDialWS_RejectsWhenNotLoggedIn 未登录即报错，且错误文本不含 token 键值（GC46）。
func TestActorDialWS_RejectsWhenNotLoggedIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	kit := &Kit{T: t, Cfg: &Config{}}
	a := &Actor{kit: kit, UserID: "u1", Email: "cust@e2e.invalid"}
	_, err := a.DialWS(t, context.Background(), wsURL(srv), true)
	if err == nil {
		t.Fatal("未登录应报错")
	}
	if strings.Contains(err.Error(), "token=") {
		t.Errorf("错误文本不得回显 token 查询参数: %v", err)
	}
}
