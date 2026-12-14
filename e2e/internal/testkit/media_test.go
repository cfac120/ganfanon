package testkit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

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

func TestPutPresigned_ContentTypePassthrough(t *testing.T) {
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
