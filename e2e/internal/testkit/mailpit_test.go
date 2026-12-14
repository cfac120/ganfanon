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
	// 列表端点的 Attachments 是**计数**（数字），详情端点才是数组——按真实 Mailpit 形状建模，
	// 防止 mock 与真实 API 形状漂移再次掩盖解码失败。
	mux.HandleFunc("/api/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"messages":[{"ID":"m1","Subject":"Your verification code","To":[{"Address":"a-run1-1@e2e.invalid"}],"Attachments":1},{"ID":"m2","Subject":"Other","To":[{"Address":"b@e2e.invalid"}],"Attachments":0}]}`))
	})
	mux.HandleFunc("/api/v1/message/m1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ID":"m1","Subject":"Your verification code","To":[{"Address":"a-run1-1@e2e.invalid"}],"Text":"This is your verification code: 012345","Attachments":[{"FileName":"bl.pdf","ContentType":"application/pdf"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestMailpit_ListMessagesDecodesNumericAttachments(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msgs, err := c.ListMessages(context.Background())
	if err != nil {
		t.Fatalf("ListMessages（真实形状：Attachments 为数字）: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2", len(msgs))
	}
	if msgs[0].Attachments != 1 || msgs[1].Attachments != 0 {
		t.Errorf("附件计数 = %d/%d, want 1/0", msgs[0].Attachments, msgs[1].Attachments)
	}
	if got := msgs[0].Recipients(); len(got) != 1 || got[0] != "a-run1-1@e2e.invalid" {
		t.Errorf("Recipients = %v", got)
	}
}

func TestMailpit_WaitForMessageFiltersRecipientSubject(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msg, err := c.WaitForMessage(context.Background(), "", "a-run1-1@e2e.invalid", "Your verification code", 2*time.Second)
	if err != nil {
		t.Fatalf("WaitForMessage: %v", err)
	}
	if msg.ID != "m1" {
		t.Errorf("matched wrong message %q", msg.ID)
	}
	// 命中摘要后须取详情：正文与附件元数据只存在于详情端点。
	if code, ok := ExtractOTP(msg.Text); !ok || code != "012345" {
		t.Errorf("详情正文 OTP = %q,%v want 012345,true", code, ok)
	}
	if !HasPDFAttachment(msg) {
		t.Error("详情附件元数据应检出 PDF")
	}
	// 不匹配的收件人/主题应超时
	if _, err := c.WaitForMessage(context.Background(), "", "nobody@e2e.invalid", "Your verification code", 200*time.Millisecond); err == nil {
		t.Error("无匹配应超时")
	}
}

func TestMailpit_WaitForMessageFiltersRunID(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	// 收件人与主题均不含该 RunID → 不得命中历史邮件。
	if _, err := c.WaitForMessage(context.Background(), "otherrun", "a-run1-1@e2e.invalid", "Your verification code", 200*time.Millisecond); err == nil {
		t.Error("RunID 不匹配应超时（避免读历史邮件）")
	}
	// 收件人含该 RunID → 命中。
	if _, err := c.WaitForMessage(context.Background(), "run1", "a-run1-1@e2e.invalid", "Your verification code", 2*time.Second); err != nil {
		t.Errorf("RunID 匹配应命中: %v", err)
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
