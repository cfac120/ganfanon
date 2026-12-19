package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestActorLogout_CrossesSecondBoundaryBeforeReturning logout 走 RevokeAll（U6），吊销时刻与新 token
// iat 均为秒粒度，M4「iat 不晚于 revoked_at（含同秒）」fail-closed 会拒同秒签发的新 token（GC37/J10）。
// 引导管理员是跨用例共享入口身份：本用例 logout 后，下一用例紧接着登录取到的 token 必须可用，
// 故 Logout 返回前须跨过秒边界（与改密/自助重置同一口径，有界等待、非异步收敛 sleep）。
func TestActorLogout_CrossesSecondBoundaryBeforeReturning(t *testing.T) {
	var logoutSec atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/logout" {
			logoutSec.Store(time.Now().Unix())
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	kit := &Kit{T: t, HTTP: client, Cfg: &Config{}}
	a := &Actor{kit: kit, UserID: "u1", Email: "boot@e2e.invalid", accessToken: fakeAccessToken, http: client}

	if err := a.Logout(context.Background()); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if now := time.Now().Unix(); now <= logoutSec.Load() {
		t.Errorf("Logout 返回时仍在吊销同秒（logoutSec=%d now=%d）：下一用例同秒登录的 token 会被 M4 拒",
			logoutSec.Load(), now)
	}
}

// TestActorLogout_RejectsNon204 logout 非 204 即报错（成功码逐端点断言，C.5⑦）。
func TestActorLogout_RejectsNon204(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	kit := &Kit{T: t, HTTP: client, Cfg: &Config{}}
	a := &Actor{kit: kit, UserID: "u1", accessToken: fakeAccessToken, http: client}
	if err := a.Logout(context.Background()); err == nil {
		t.Fatal("logout 200 应报错（登记成功码为 204）")
	}
}
