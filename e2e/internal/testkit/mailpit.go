package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"
)

// MailAttachment 是邮件附件元数据（#16 提单 PDF 附件存在性，N14/N19/FF8）。
type MailAttachment struct {
	FileName    string `json:"FileName"`
	ContentType string `json:"ContentType"`
}

// MailMessage 是 Mailpit 邮件（证据只留 ID + 脱敏元数据，不落明文 OTP，GC46）。
type MailMessage struct {
	ID          string           `json:"ID"`
	Subject     string           `json:"Subject"`
	To          []mailAddress    `json:"To"`
	Text        string           `json:"Text"`
	Attachments []MailAttachment `json:"Attachments"`
}

type mailAddress struct {
	Address string `json:"Address"`
}

// Recipients 返回收件人地址列表。
func (m *MailMessage) Recipients() []string {
	out := make([]string, 0, len(m.To))
	for _, a := range m.To {
		out = append(out, a.Address)
	}
	return out
}

// MailpitClient 读 Mailpit HTTP API（:8025），不直连 SMTP。
type MailpitClient struct {
	baseURL string
	hc      *http.Client
}

func NewMailpitClient(baseURL string) *MailpitClient {
	return &MailpitClient{baseURL: baseURL, hc: &http.Client{Timeout: 10 * time.Second}}
}

func (c *MailpitClient) getJSON(ctx context.Context, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mailpit %s status %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

// ListMessages 拉取最近邮件列表。
func (c *MailpitClient) ListMessages(ctx context.Context) ([]MailMessage, error) {
	var wrap struct {
		Messages []MailMessage `json:"messages"`
	}
	if err := c.getJSON(ctx, "/api/v1/messages", &wrap); err != nil {
		return nil, err
	}
	return wrap.Messages, nil
}

// GetMessage 取单封邮件全文（含附件元数据）。
func (c *MailpitClient) GetMessage(ctx context.Context, id string) (*MailMessage, error) {
	var m MailMessage
	if err := c.getJSON(ctx, "/api/v1/message/"+id, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// WaitForMessage 按收件人 + 主题有界轮询（避免读历史邮件），首次立即检查。
func (c *MailpitClient) WaitForMessage(ctx context.Context, recipient, subject string, budget time.Duration) (*MailMessage, error) {
	var found *MailMessage
	err := Eventually(ctx, budget, 500*time.Millisecond, func() (bool, string, error) {
		msgs, err := c.ListMessages(ctx)
		if err != nil {
			return false, "", err
		}
		for i := range msgs {
			if msgs[i].Subject != subject {
				continue
			}
			for _, addr := range msgs[i].Recipients() {
				if addr == recipient {
					found = &msgs[i]
					return true, found.ID, nil
				}
			}
		}
		return false, "no matching message", nil
	})
	if err != nil {
		return nil, fmt.Errorf("等待邮件（recipient=%s subject=%q）: %w", MaskEmailInString(recipient), subject, err)
	}
	return found, nil
}

var otpRe = regexp.MustCompile(`\d{6}`)

// ExtractOTP 从正文提取 6 位 OTP（含前导零）；证据不落明文码（GC46）。
func ExtractOTP(body string) (string, bool) {
	m := otpRe.FindString(body)
	if m == "" {
		return "", false
	}
	return m, true
}

// HasPDFAttachment 判定邮件是否含 PDF 附件（#16 提单附件存在性）。
func HasPDFAttachment(m *MailMessage) bool {
	for _, a := range m.Attachments {
		if a.ContentType == "application/pdf" {
			return true
		}
	}
	return false
}
