package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAccessToken 是含 sub=u1 的合法形态 JWT（仅供 AccessTokenSubject 读本地限速键，非真实鉴权）。
const fakeAccessToken = "x.eyJzdWIiOiJ1MSJ9.y"

// TestBootstrapChangePasswordRestoresEvenIfReloginFails 验证 fix #3：改密 204 落库后立即注册还原，
// 即便随后重登失败（429），轮末 Cleanup 仍把口令还原为配置值（纪律 3：凡改过引导账号口令须还原）。
func TestBootstrapChangePasswordRestoresEvenIfReloginFails(t *testing.T) {
	var mu sync.Mutex
	var changeNewPasswords []string
	loginCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/change-password", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]string
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		changeNewPasswords = append(changeNewPasswords, m["new_password"])
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		loginCalls++
		n := loginCalls
		mu.Unlock()
		if n == 1 {
			// 改密后的首次重登失败（模拟 429）——还原仍须已登记。
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":42900,"message":"too many requests, please try again later","trace_id":"t"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token":"` + fakeAccessToken + `","refresh_token":"r","expires_in":900,"must_change_password":false}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// 子测试结束时触发其 Cleanup（还原），父测试再断言还原确实发生。
	t.Run("change-then-relogin-fails", func(sub *testing.T) {
		client, err := NewClient(srv.URL, nil)
		if err != nil {
			sub.Fatal(err)
		}
		kit := &Kit{T: sub, HTTP: client, Cfg: &Config{}}
		a := &Actor{kit: kit, Email: "boot@e2e.invalid", UserID: "u1", accessToken: fakeAccessToken, http: client}
		f, err := NewFactory("run1")
		if err != nil {
			sub.Fatal(err)
		}
		err = bootstrapChangePassword(context.Background(), kit, a, "configPwd", "configPwd", f)
		if err == nil {
			sub.Fatal("改密后重登失败应返回错误")
		}
	})

	// 子测试 Cleanup 已跑：还原把口令改回 configPwd（最后一次 change-password 的 new_password）。
	mu.Lock()
	defer mu.Unlock()
	if len(changeNewPasswords) < 2 {
		t.Fatalf("期望 ≥2 次改密（改工作口令 + 还原），实得 %d", len(changeNewPasswords))
	}
	if last := changeNewPasswords[len(changeNewPasswords)-1]; last != "configPwd" {
		t.Errorf("重登失败后仍须还原为配置口令，最后一次改密 new_password=%q, want configPwd", last)
	}
}

// newBootstrapKit 构造只带 HTTP 与预算的 Kit（不经 New，不依赖全栈）；consumed 为已登记的负向登录次数。
func newBootstrapKit(t *testing.T, baseURL string, consumed int) *Kit {
	t.Helper()
	now := time.Unix(1764115200, 0).UTC()
	b, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	for i := 0; i < consumed; i++ {
		if err := b.ConsumeNegativeLogin(); err != nil {
			t.Fatalf("ConsumeNegativeLogin %d: %v", i, err)
		}
	}
	client, err := NewClient(baseURL, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return &Kit{
		T: t, HTTP: client, Budget: b,
		Cfg: &Config{BootstrapAdminEmail: "boot@e2e.invalid", BootstrapAdminPassword: "configPwd"},
	}
}

// TestBootstrapAdmin_BlockedBeforeLoginWhenNegativeBudgetExhausted 配置口令登录若失败即一次凭证错误：
// 负向登录预算余量为 0 时须在发请求前 BLOCKED，不得先打一次超预算的错误登录、等到 401 再事后登记（纪律 2）。
func TestBootstrapAdmin_BlockedBeforeLoginWhenNegativeBudgetExhausted(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":40100,"message":"invalid email or password","trace_id":"t"}`))
	}))
	t.Cleanup(srv.Close)

	kit := newBootstrapKit(t, srv.URL, defaultNegativeLoginBudget)
	if _, err := bootstrapAdmin(kit, mustFactory(t, "run1")); !errors.Is(err, ErrBlocked) {
		t.Fatalf("预算耗尽时 err = %v, want ErrBlocked", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("预算耗尽仍发出 %d 个登录请求，want 0", n)
	}
}

// TestBootstrapAdmin_LoginsWhileNegativeBudgetRemains 余量不为 0 时登录照常发出：非凭证不符的失败
// （此处 403 禁用）直接报错、不进自愈。证明上面的闸门只在余量为 0 时生效。
func TestBootstrapAdmin_LoginsWhileNegativeBudgetRemains(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":40300,"message":"account is disabled","trace_id":"t"}`))
	}))
	t.Cleanup(srv.Close)

	kit := newBootstrapKit(t, srv.URL, defaultNegativeLoginBudget-1)
	_, err := bootstrapAdmin(kit, mustFactory(t, "run1"))
	if err == nil || errors.Is(err, ErrBlocked) {
		t.Fatalf("余量为 1 时 403 应报非 BLOCKED 错误，got %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("登录请求数 = %d, want 1", n)
	}
}
