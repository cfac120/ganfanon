package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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
		t.Error("Recipients 数量或收件人不符")
	}
}

func TestMailpit_WaitForMessageFiltersRecipientSubject(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msg, err := c.WaitForMessage(context.Background(), "run1", "a-run1-1@e2e.invalid", "Your verification code", 2*time.Second)
	if err != nil {
		t.Fatalf("WaitForMessage: %v", err)
	}
	if msg.ID != "m1" {
		t.Errorf("matched wrong message %q", msg.ID)
	}
	// 命中摘要后须取详情：正文与附件元数据只存在于详情端点。
	if code, ok := ExtractOTP(msg.Text); !ok || code != "012345" {
		t.Errorf("详情正文 OTP 提取状态 = %v, want true", ok)
	}
	if !HasPDFAttachment(msg) {
		t.Error("详情附件元数据应检出 PDF")
	}
	// 不匹配的收件人/主题应超时
	if _, err := c.WaitForMessage(context.Background(), "run1", "nobody@e2e.invalid", "Your verification code", 200*time.Millisecond); err == nil {
		t.Error("无匹配应超时")
	}
}

func TestMailpit_WaitForMessageRequiresRunID(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	if _, err := c.WaitForMessage(context.Background(), "", "a-run1-1@e2e.invalid", "Your verification code", time.Second); err == nil {
		t.Error("空 RunID 应拒绝，不得关闭历史邮件隔离")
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
		t.Errorf("ExtractOTP 提取状态 = %v, want true（含前导零）", ok)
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

// TestExtractOTP_DigitBoundaries OTP 须是独立的 6 位数字串：更长数字串（手机号、时间戳、7 位数）
// 不得被截成前 6 位误当 OTP。
func TestExtractOTP_DigitBoundaries(t *testing.T) {
	cases := []struct {
		in   string
		code string
		ok   bool
	}{
		{"This is your verification code: 012345", "012345", true},
		{"Use this code to reset your password: 654321.", "654321", true},
		{"contact 00000000000 for help", "", false},
		{"ref 20261215 / code 112233", "112233", true},
		{"id 1234567", "", false},
		{"no code here", "", false},
	}
	for i, tc := range cases {
		code, ok := ExtractOTP(tc.in)
		if code != tc.code || ok != tc.ok {
			t.Errorf("ExtractOTP 用例 %d 的提取状态 = %v, want %v", i, ok, tc.ok)
		}
	}
}

func TestMailpit_BLRedownloadHint(t *testing.T) {
	// 正常 #16：附件 + 指引。
	normal := &MailMessage{Text: "The bill of lading is attached. " + BLRedownloadHint}
	if !HasBLRedownloadHint(normal) {
		t.Error("#16 邮件须附「到订单详情页重新获取下载链接」指引")
	}
	// 重放降级（链接已过期、无附件）：正文只保留指引并如实说明无附件（N20）。
	degraded := &MailMessage{Text: "The bill of lading download link has expired, so this email has no attachment. " + BLRedownloadHint}
	if !HasBLRedownloadHint(degraded) || HasPDFAttachment(degraded) {
		t.Error("降级邮件应保留指引且无附件")
	}
	if HasBLRedownloadHint(&MailMessage{Text: "The bill of lading is attached."}) {
		t.Error("缺指引时应返回 false")
	}
	if HasBLRedownloadHint(nil) {
		t.Error("nil 应返回 false")
	}
}

// TestMailMessage_RedactedSummary 邮件全文含明文 OTP 与回链，不得入证据：摘要只含 ID / 主题 / 掩码收件人 / 附件元数据。
func TestMailMessage_RedactedSummary(t *testing.T) {
	srv := mockMailpit(t)
	c := NewMailpitClient(srv.URL)
	msg, err := c.GetMessage(context.Background(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	summary := msg.RedactedSummary()
	for k, v := range summary {
		if k == "Text" {
			t.Error("摘要不得含正文")
		}
		if s, ok := v.(string); ok && (strings.Contains(s, "012345") || strings.Contains(s, "a-run1-1@e2e.invalid")) {
			t.Errorf("摘要字段 %s 含 OTP 或原始邮箱", k)
		}
	}
	if summary["ID"] != "m1" || summary["Subject"] != "Your verification code" {
		t.Error("摘要 ID / 主题不符")
	}
	if to := summary["To"].([]string); len(to) != 1 || to[0] != "a***@e2e.invalid" {
		t.Error("收件人须掩码")
	}
	if att := summary["Attachments"].([]map[string]string); len(att) != 1 || att[0]["ContentType"] != "application/pdf" {
		t.Errorf("附件元数据不符: %v", att)
	}
}
