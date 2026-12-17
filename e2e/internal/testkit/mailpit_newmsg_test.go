package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// mutableMailpit 模拟固定共享邮箱（地址不含 RunID）的重置 OTP：baseline 时只有历史邮件，
// 之后新到一封重置邮件。WaitForNewMessageTo 须以 baseline 差值命中新邮件、忽略历史。
func mutableMailpit(t *testing.T) (*httptest.Server, func()) {
	t.Helper()
	var mu sync.Mutex
	// 历史邮件（旧重置码）已在箱中；新邮件尚未到。
	messages := []map[string]any{
		{"ID": "old1", "Subject": "Your password reset code", "To": []map[string]string{{"Address": "admin@example.invalid"}}, "Attachments": 0},
	}
	detail := map[string]string{
		"new1": `{"ID":"new1","Subject":"Your password reset code","To":[{"Address":"admin@example.invalid"}],"Text":"This is your password reset code: 654321","Attachments":[]}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"messages": messages})
	})
	mux.HandleFunc("/api/v1/message/new1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detail["new1"]))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	arrive := func() {
		mu.Lock()
		defer mu.Unlock()
		messages = append(messages, map[string]any{
			"ID": "new1", "Subject": "Your password reset code", "To": []map[string]string{{"Address": "admin@example.invalid"}}, "Attachments": 0,
		})
	}
	return srv, arrive
}

func TestMailpit_SnapshotAndWaitNewMessageTo(t *testing.T) {
	srv, arrive := mutableMailpit(t)
	c := NewMailpitClient(srv.URL)
	ctx := context.Background()

	baseline, err := c.SnapshotMessageIDs(ctx)
	if err != nil {
		t.Fatalf("SnapshotMessageIDs: %v", err)
	}
	if !baseline["old1"] {
		t.Fatalf("baseline 应含历史邮件 old1: %v", baseline)
	}

	// 新邮件稍后到达（模拟重置 OTP 投递延迟）。
	go func() {
		time.Sleep(200 * time.Millisecond)
		arrive()
	}()
	msg, err := c.WaitForNewMessageTo(ctx, baseline, "admin@example.invalid", "Your password reset code", 3*time.Second)
	if err != nil {
		t.Fatalf("WaitForNewMessageTo: %v", err)
	}
	if msg.ID != "new1" {
		t.Errorf("命中 %q, want new1（须忽略历史 old1）", msg.ID)
	}
	if code, ok := ExtractOTP(msg.Text); !ok || code != "654321" {
		t.Errorf("新邮件 OTP 提取 = %q/%v, want 654321/true", code, ok)
	}
}

// TestMailpit_WaitForMessageCaseInsensitiveRunID 覆盖大写 RunID/邮箱：服务端按小写投递，
// RunID 值域允许大写，检索须大小写不敏感（否则全部跳过 → 超时，HIGH 回归）。
func TestMailpit_WaitForMessageCaseInsensitiveRunID(t *testing.T) {
	srv := mockMailpit(t) // 投递收件人为小写 a-run1-1@e2e.invalid
	c := NewMailpitClient(srv.URL)
	msg, err := c.WaitForMessage(context.Background(), "RUN1", "A-RUN1-1@e2e.invalid", "Your verification code", 2*time.Second)
	if err != nil {
		t.Fatalf("大写 RunID/邮箱应仍命中小写投递: %v", err)
	}
	if msg.ID != "m1" {
		t.Errorf("命中 %q, want m1", msg.ID)
	}
}

// TestMailpit_WaitNewMessageToCaseInsensitiveRecipient 覆盖大写共享邮箱（引导管理员自愈路径）。
func TestMailpit_WaitNewMessageToCaseInsensitiveRecipient(t *testing.T) {
	srv, arrive := mutableMailpit(t) // 投递收件人小写 admin@example.invalid
	c := NewMailpitClient(srv.URL)
	ctx := context.Background()
	baseline, err := c.SnapshotMessageIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		arrive()
	}()
	msg, err := c.WaitForNewMessageTo(ctx, baseline, "ADMIN@example.invalid", "Your password reset code", 3*time.Second)
	if err != nil {
		t.Fatalf("大写收件人应仍命中小写投递: %v", err)
	}
	if msg.ID != "new1" {
		t.Errorf("命中 %q, want new1", msg.ID)
	}
}

func TestMailpit_WaitNewMessageToTimesOutWithoutNew(t *testing.T) {
	srv, _ := mutableMailpit(t)
	c := NewMailpitClient(srv.URL)
	baseline, err := c.SnapshotMessageIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 无新邮件：仅历史 old1 在 baseline 中，应超时而非命中历史。
	if _, err := c.WaitForNewMessageTo(context.Background(), baseline, "admin@example.invalid", "Your password reset code", 300*time.Millisecond); err == nil {
		t.Error("无新邮件应超时（不得命中 baseline 中的历史邮件）")
	}
}
