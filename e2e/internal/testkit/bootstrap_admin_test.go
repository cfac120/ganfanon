package testkit

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// TestBootstrapAdmin_ExportedWrapperReusesReentrantPath 导出入口须复用 §5.1.3 的可重入路径：
// 干净环境首登 must_change_password=true → 改本轮工作口令 → 轮末还原为配置口令并核验 200。
// smoke 经它取引导管理员身份（阶段 6 第 4 条），不得另写一套登录逻辑。
func TestBootstrapAdmin_ExportedWrapperReusesReentrantPath(t *testing.T) {
	var mu sync.Mutex
	currentPwd := "configPwd"
	var loginPasswords []string
	var changePasswords []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]string
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		loginPasswords = append(loginPasswords, m["password"])
		ok := m["password"] == currentPwd
		first := len(loginPasswords) == 1
		mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":40100,"message":"invalid email or password","trace_id":"t"}`))
			return
		}
		mustChange := "false"
		if first {
			mustChange = "true"
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token":"` + fakeAccessToken + `","refresh_token":"r","expires_in":900,"must_change_password":` + mustChange + `}`))
	})
	mux.HandleFunc("/api/v1/auth/change-password", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]string
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		changePasswords = append(changePasswords, m["new_password"])
		currentPwd = m["new_password"]
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/users/me", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"user_id":"u1","name":"E2E Admin","role":"senior_admin","region_id":1,"country":"CN","language":"en","status":"active","created_at":"2026-12-19T00:00:00Z"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ok := t.Run("round", func(sub *testing.T) {
		kit := newBootstrapKit(sub, srv.URL, 0)
		kit.RunID = "run1"
		a, err := BootstrapAdmin(kit)
		if err != nil {
			sub.Fatalf("BootstrapAdmin: %v", err)
		}
		if a == nil || a.UserID != "u1" || a.Role != "senior_admin" {
			sub.Fatalf("BootstrapAdmin 未返回已登录 senior_admin Actor: %+v", a)
		}
		if a.accessToken == "" || a.http == nil {
			sub.Fatal("BootstrapAdmin 返回的 Actor 未持有 token / 账号级 client")
		}
	})
	if !ok {
		t.Fatal("首登改密轮的 Cleanup 链（还原 → 轮末核验）应全部通过")
	}
	mu.Lock()
	defer mu.Unlock()
	// 失败信息只报次数与布尔，不回显口令值——即便是 mock 随机口令也不入日志（GC46 / 纪律 5 无例外）。
	if len(changePasswords) != 2 {
		t.Errorf("改密次数 = %d, want 2（改本轮工作口令 + 轮末还原）", len(changePasswords))
	} else if changePasswords[1] != "configPwd" {
		t.Error("第二次改密未把口令还原为配置值（轮末还原失败）")
	}
	if len(loginPasswords) == 0 {
		t.Fatal("未发生任何登录")
	}
	if last := loginPasswords[len(loginPasswords)-1]; last != "configPwd" {
		t.Error("最后一次登录未用配置口令（轮末核验须在还原之后）")
	}
}

// TestBootstrapAdmin_ExportedWrapperRequiresConfig 缺引导身份配置即报错（不 Skip），
// 且不发任何请求——与内部入口同一前置校验。
func TestBootstrapAdmin_ExportedWrapperRequiresConfig(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	kit := newBootstrapKit(t, srv.URL, 0)
	kit.RunID = "run1"
	kit.Cfg.BootstrapAdminEmail = ""
	if _, err := BootstrapAdmin(kit); err == nil {
		t.Fatal("缺 E2E_BOOTSTRAP_ADMIN_EMAIL 应报错")
	}
	if hits != 0 {
		t.Errorf("配置缺失仍发出 %d 个请求, want 0", hits)
	}
}
