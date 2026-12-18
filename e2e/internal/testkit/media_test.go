package testkit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	for _, ok := range []string{
		"http://localhost:9000/bucket/key",
		"http://127.0.0.1:9000/b/k?X-Amz-Signature=x",
		"https://localhost:9000/b/k",
	} {
		if err := ValidateLocalRustFSURL(ok); err != nil {
			t.Errorf("%q 应合法（本地 RustFS）: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://remote.example.com:9000/b/k",
		"http://localhost:9999/b/k",
		"http://localhost/b/k",
		"://bad",
		// 非 http/https 绝对地址：协议相对、其它协议、无协议
		"//localhost:9000/b/k",
		"ftp://localhost:9000/b/k",
		"file:///tmp/x",
		"localhost:9000/b/k",
	} {
		if err := ValidateLocalRustFSURL(bad); err == nil {
			t.Errorf("%q 应拒绝（须 http/https 本地 localhost:9000）", bad)
		}
	}
}

// TestValidateLocalRustFSURL_ErrorOmitsURL 拒绝原因不含原始 URL（query 带签名值，GC46）。
func TestValidateLocalRustFSURL_ErrorOmitsURL(t *testing.T) {
	raw := "ftp://localhost:9000/b/k?X-Amz-Signature=CANARY-SIGNATURE"
	err := ValidateLocalRustFSURL(raw)
	if err == nil || strings.Contains(err.Error(), "CANARY-") {
		t.Error("拒绝错误不得回显预签名 URL")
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

func TestPresignedErrorsDoNotLeakURLQuery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw := "http://127.0.0.1:9000/b/k?X-Amz-Credential=CANARY-CREDENTIAL&X-Amz-Signature=CANARY-SIGNATURE"
	if _, err := PutPresigned(ctx, raw, "image/jpeg", []byte("x")); err == nil || strings.Contains(err.Error(), "CANARY-") {
		t.Error("PUT 错误不得泄漏预签名 query")
	}
	if _, _, err := GetPresigned(ctx, raw); err == nil || strings.Contains(err.Error(), "CANARY-") {
		t.Error("GET 错误不得泄漏预签名 query")
	}
}

func TestOversizeJPEGGeneratedAtRuntime(t *testing.T) {
	base := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x02, 0xff, 0xd9}
	data, err := OversizeJPEG(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) <= 10*1024*1024 || len(data) != 11*1024*1024 {
		t.Fatalf("oversize 长度 = %d，须为 11MiB", len(data))
	}
	if !bytes.Equal(data[:len(base)], base) {
		t.Error("oversize 资产须保留合法 JPEG 头")
	}
	if _, err := OversizeJPEG([]byte("not jpeg")); err == nil {
		t.Error("非 JPEG 基图应被拒绝")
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

// TestPresignedDoesNotFollowRedirect URL 校验只覆盖第一跳：本地端点回 3xx 时不得跟随，否则上传体
// （307 重发）或带签名的请求会被带到任意主机。3xx 须原样返回给调用方判定。
func TestPresignedDoesNotFollowRedirect(t *testing.T) {
	allowAnyPresignURL(t)
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	status, err := PutPresigned(context.Background(), source.URL+"/b/k", "image/jpeg", []byte("imgbytes"))
	if err != nil {
		t.Fatalf("PutPresigned: %v", err)
	}
	if status != http.StatusTemporaryRedirect {
		t.Errorf("PUT status = %d, want 307 原样返回", status)
	}
	got, _, err := GetPresigned(context.Background(), source.URL+"/b/k")
	if err != nil {
		t.Fatalf("GetPresigned: %v", err)
	}
	if got != http.StatusTemporaryRedirect {
		t.Errorf("GET status = %d, want 307 原样返回", got)
	}
	if n := redirected.Load(); n != 0 {
		t.Errorf("重定向目标收到 %d 个请求，want 0（不得跟随）", n)
	}
}
