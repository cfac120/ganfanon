package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// MailAttachment 是邮件附件元数据（#16 提单 PDF 附件存在性，N14/N19/FF8）。
type MailAttachment struct {
	FileName    string `json:"FileName"`
	ContentType string `json:"ContentType"`
}

// MailSummary 是列表端点 GET /api/v1/messages 的消息摘要。该端点的 Attachments 是附件
// **计数**（数字），与详情端点的数组不同，故与 MailMessage 分开建模（实测：数字解码进
// []MailAttachment 会使整个列表解码失败）。摘要不含 Text，提取 OTP 须再取详情。
type MailSummary struct {
	ID          string        `json:"ID"`
	Subject     string        `json:"Subject"`
	To          []mailAddress `json:"To"`
	Attachments int           `json:"Attachments"`
}

// MailMessage 是详情端点 GET /api/v1/message/{id} 的邮件全文（含正文与附件元数据）。
// 证据只留 ID + 脱敏元数据，不落明文 OTP（GC46）。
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

func recipientsOf(to []mailAddress) []string {
	out := make([]string, 0, len(to))
	for _, a := range to {
		out = append(out, a.Address)
	}
	return out
}

// Recipients 返回收件人地址列表。
func (m *MailSummary) Recipients() []string { return recipientsOf(m.To) }

// Recipients 返回收件人地址列表。
func (m *MailMessage) Recipients() []string { return recipientsOf(m.To) }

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

// ListMessages 拉取最近邮件摘要列表（Attachments 为计数；正文与附件元数据须经 GetMessage 取）。
func (c *MailpitClient) ListMessages(ctx context.Context) ([]MailSummary, error) {
	var wrap struct {
		Messages []MailSummary `json:"messages"`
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

// WaitForMessage 按 RunID + 收件人 + 主题有界轮询（避免读历史邮件），首次立即检查；
// 命中摘要后取详情返回（含正文与附件元数据）。RunID 必须合法且非空。
func (c *MailpitClient) WaitForMessage(ctx context.Context, runID, recipient, subject string, budget time.Duration) (*MailMessage, error) {
	if !runIDRe.MatchString(runID) {
		return nil, fmt.Errorf("邮件检索 RunID 须为 1–12 字符 [A-Za-z0-9_-]")
	}
	var foundID string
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
				if addr != recipient {
					continue
				}
				if runID != "" && !strings.Contains(addr, runID) && !strings.Contains(subject, runID) {
					continue
				}
				foundID = msgs[i].ID
				return true, foundID, nil
			}
		}
		return false, "no matching message", nil
	})
	if err != nil {
		return nil, fmt.Errorf("等待邮件（recipient=%s subject=%q）: %w", MaskEmailInString(recipient), subject, err)
	}
	msg, err := c.GetMessage(ctx, foundID)
	if err != nil {
		return nil, fmt.Errorf("取邮件详情（id=%s）: %w", foundID, err)
	}
	return msg, nil
}

// otpRe 匹配独立的 6 位数字串（前后不能再接数字）：不吞更长数字串的前 6 位（如 10 位手机号、时间戳）。
var otpRe = regexp.MustCompile(`(?:^|\D)(\d{6})(?:\D|$)`)

// ExtractOTP 从正文提取 6 位 OTP（含前导零）；证据不落明文码（GC46）。
func ExtractOTP(body string) (string, bool) {
	m := otpRe.FindStringSubmatch(body)
	if len(m) < 2 {
		return "", false
	}
	return m[1], true
}

// BLRedownloadHint 是 #16 的「到订单详情页重新获取下载链接」指引（N43 / FF8：预签名 URL 一律 1h 过期，
// 不当持久链接，inbox 与邮件正文均须附）。与 notify-svc 的 blRedownloadHint 同一登记文案。
const BLRedownloadHint = "To download it again, open the order detail page."

// HasPDFAttachment 判定邮件是否含 PDF 附件（#16 提单附件存在性）。
func HasPDFAttachment(m *MailMessage) bool {
	for _, a := range m.Attachments {
		if a.ContentType == "application/pdf" {
			return true
		}
	}
	return false
}

// HasBLRedownloadHint 判定 #16 邮件正文是否附「到订单详情页重新获取下载链接」指引（N14 / N19 / N43 / FF8）；
// 重放降级邮件（无附件）同样须保留该指引（N20）。
func HasBLRedownloadHint(m *MailMessage) bool {
	return m != nil && strings.Contains(m.Text, BLRedownloadHint)
}

// RedactedSummary 返回可入证据的邮件元数据：ID、主题、掩码收件人与附件元数据。
// 不含正文（正文含明文 OTP / 回链）——邮件全文不得入证据（GC46 / 阶段 4.3）。
func (m *MailMessage) RedactedSummary() map[string]any {
	recipients := make([]string, 0, len(m.To))
	for _, a := range m.To {
		recipients = append(recipients, MaskEmailInString(a.Address))
	}
	attachments := make([]map[string]string, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		attachments = append(attachments, map[string]string{"FileName": a.FileName, "ContentType": a.ContentType})
	}
	return map[string]any{
		"ID":          m.ID,
		"Subject":     m.Subject,
		"To":          recipients,
		"Attachments": attachments,
	}
}
