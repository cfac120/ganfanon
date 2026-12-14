package testkit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// allowAnyPresignURL 单测用：把预签名 URL 校验换成放行（httptest 端口非 9000）。
func allowAnyPresignURL(t *testing.T) {
	t.Helper()
	orig := presignURLValidator
	presignURLValidator = func(string) error { return nil }
	t.Cleanup(func() { presignURLValidator = orig })
}

func TestValidateLocalRustFSURL(t *testing.T) {
	for _, ok := range []string{"http://localhost:9000/bucket/key", "http://127.0.0.1:9000/b/k?X-Amz-Signature=x"} {
		if err := ValidateLocalRustFSURL(ok); err != nil {
			t.Errorf("%q 应合法（本地 RustFS）: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://remote.example.com:9000/b/k", "http://localhost:9999/b/k", "http://localhost/b/k", "://bad"} {
		if err := ValidateLocalRustFSURL(bad); err == nil {
			t.Errorf("%q 应拒绝（须本地 localhost:9000）", bad)
		}
	}
}

// TestPutPresigned_RejectsNonLocalURL 校验与执行不得分离：远程 URL 在发请求前即被拒。
func TestPutPresigned_RejectsNonLocalURL(t *testing.T) {
	if _, err := PutPresigned(context.Background(), "http://remote.example.com:9000/b/k", "image/jpeg", []byte("x")); err == nil {
		t.Error("远程预签名 URL 应在发请求前被拒")
	}
	if _, _, err := GetPresigned(context.Background(), "http://remote.example.com:9000/b/k"); err == nil {
		t.Error("远程预签名 GET URL 应在发请求前被拒")
	}
}

func TestPutPresigned_ContentTypePassthrough(t *testing.T) {
	allowAnyPresignURL(t)
	var gotCT, gotMethod string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		gotMethod = r.Method
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	status, err := PutPresigned(context.Background(), srv.URL+"/b/k", "image/jpeg", []byte("imgbytes"))
	if err != nil {
		t.Fatalf("PutPresigned: %v", err)
	}
	if status != 200 || gotMethod != "PUT" || gotCT != "image/jpeg" || string(gotBody) != "imgbytes" {
		t.Errorf("PUT 透传不符: status=%d method=%s ct=%s body=%s", status, gotMethod, gotCT, gotBody)
	}
}

func TestGetPresigned(t *testing.T) {
	allowAnyPresignURL(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("method %s != GET", r.Method)
		}
		_, _ = w.Write([]byte("downloaded"))
	}))
	defer srv.Close()
	status, body, err := GetPresigned(context.Background(), srv.URL+"/b/k")
	if err != nil {
		t.Fatalf("GetPresigned: %v", err)
	}
	if status != 200 || string(body) != "downloaded" {
		t.Errorf("GET 不符: status=%d body=%s", status, body)
	}
}

// TestAcquirePresign_QuotaLedger GC29a 配额记账：在飞 5 与日 50 由 media 入口统一登记/释放。
func TestAcquirePresign_QuotaLedger(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	const u = "admin-e2e"
	for i := 0; i < 5; i++ {
		if err := AcquirePresign(b, u); err != nil {
			t.Fatalf("AcquirePresign %d: %v", i, err)
		}
	}
	if err := AcquirePresign(b, u); !errors.Is(err, ErrBlocked) {
		t.Errorf("第 6 个在飞 err = %v, want ErrBlocked（在飞 5）", err)
	}
	if err := ReleasePresign(b, u); err != nil {
		t.Fatalf("ReleasePresign: %v", err)
	}
	if err := AcquirePresign(b, u); err != nil {
		t.Errorf("释放后应可再签发: %v", err)
	}
}
