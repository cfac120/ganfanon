package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// TestActor_ChangePassword_RetriesWhenReloginHitsRevocationGuard 覆盖环境问题②的另一种表现（真实栈
// RunID s7fxfd44dd 命中 3 次）：改密后重登请求的墙钟时刻早于刚写入的 revoked_at，user-svc 按「签发与吊销
// 交错」fail-closed 回 401。changePassword 须跨秒重试，且只在持续 401 时报错（不吞成成功）。
func TestActor_ChangePassword_RetriesWhenReloginHitsRevocationGuard(t *testing.T) {
	cases := []struct {
		name       string
		rejections int // 前 N 次重登回 401（模拟交错守卫）
		wantLogin  int // 期望的重登次数
		wantErr    bool
	}{
		{name: "一次拒绝后重登成功", rejections: 1, wantLogin: 2},
		{name: "持续拒绝有界报错", rejections: 99, wantLogin: 4, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			loginCalls := 0
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v1/auth/change-password", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			mux.HandleFunc("/api/v1/auth/login", func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				loginCalls++
				n := loginCalls
				mu.Unlock()
				if n <= tc.rejections {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"code":40100,"message":"invalid refresh token","trace_id":"t"}`))
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"access_token":"` + fakeAccessToken + `","refresh_token":"r","expires_in":900,"must_change_password":false}`))
			})
			// 重登成功后以 Me 探针检测「出生即吊销」，mock 须应答 users/me。
			mux.HandleFunc("/api/v1/users/me", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"user_id":"u1","name":"E2E Emp","region_id":1,"country":"CN","language":"en","status":"active","created_at":"2026-12-22T02:00:00Z"}`))
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			client, err := NewClient(srv.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			kit := &Kit{T: t, HTTP: client, Cfg: &Config{}}
			a := &Actor{kit: kit, Email: "emp@e2e.invalid", UserID: "u1", accessToken: fakeAccessToken, http: client}

			err = a.changePassword(context.Background(), "oldPassw0rd", "newPassw0rd")
			mu.Lock()
			got := loginCalls
			mu.Unlock()
			if got != tc.wantLogin {
				t.Fatalf("重登次数 = %d, want %d", got, tc.wantLogin)
			}
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("一次交错拒绝后应重登成功: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "status=401") {
				t.Fatalf("持续 401 须报错并带最后状态码, got %v", err)
			}
		})
	}
}
