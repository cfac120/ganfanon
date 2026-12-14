package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func mockMailpit(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"messages":[{"ID":"m1","Subject":"Your verification code","To":[{"Address":"a@e2e.invalid"}]},{"ID":"m2","Subject":"Other","To":[{"Address":"b@e2e.invalid"}]}]}`))
	})
	mux.HandleFunc("/api/v1/message/m1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ID":"m1","Subject":"Your verification code","Text":"This is your verification code: 012345","Attachments":[{"FileName":"bl.pdf","ContentType":"application/pdf"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestMailpit_WaitForMessageFiltersRecipientSubject(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msg, err := c.WaitForMessage(context.Background(), "a@e2e.invalid", "Your verification code", 2*time.Second)
	if err != nil {
		t.Fatalf("WaitForMessage: %v", err)
	}
	if msg.ID != "m1" {
		t.Errorf("matched wrong message %q", msg.ID)
	}
	// 不匹配的收件人/主题应超时
	if _, err := c.WaitForMessage(context.Background(), "nobody@e2e.invalid", "Your verification code", 200*time.Millisecond); err == nil {
		t.Error("无匹配应超时")
	}
}

func TestMailpit_ExtractOTP(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msg, err := c.GetMessage(context.Background(), "m1")
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	code, ok := ExtractOTP(msg.Text)
	if !ok || code != "012345" {
		t.Errorf("ExtractOTP = %q,%v want 012345,true（含前导零）", code, ok)
	}
	if _, ok := ExtractOTP("no code here"); ok {
		t.Error("无 6 位码应返回 false")
	}
}

func TestMailpit_PDFAttachment(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msg, _ := c.GetMessage(context.Background(), "m1")
	if !HasPDFAttachment(msg) {
		t.Error("#16 提单 PDF 附件应检出")
	}
	noAtt := &MailMessage{ID: "x"}
	if HasPDFAttachment(noAtt) {
		t.Error("无附件应返回 false")
	}
}
