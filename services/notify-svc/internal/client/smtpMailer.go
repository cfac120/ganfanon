package client

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"time"
)

const smtpTimeout = 30 * time.Second

// Attachment 是邮件附件（#16 的电子提单 PDF）。
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// Mail 是一封业务邮件（N19；文案由 service 的 notificationCopy 拟定，N43）。
type Mail struct {
	To         string
	Subject    string
	Body       string
	Attachment *Attachment
}

// Mailer 是邮件投递接口（service 经此接口，便于测试注入记录型替身）。
type Mailer interface {
	Send(ctx context.Context, m Mail) error
}

type smtpMailer struct {
	host, port, from, user, pass string
	tlsConfig                    *tls.Config
}

// SMTPConfig 是 SMTP 投递器的端点与认证配置；Username / Password 为空 = 无认证。
// TLSConfig 仅用于自定义根证书（测试 / 私有 SMTP），未提供时用系统根证书。
type SMTPConfig struct {
	Host      string
	Port      string
	From      string
	Username  string
	Password  string
	TLSConfig *tls.Config
}

// NewSMTPMailer 构造标准库 net/smtp 投递器；Username/Password 为空 = 无认证。
// TLSConfig 仅用于自定义根证书（测试 / 私有 SMTP），未提供时用系统根证书。
// **无论是否配置认证，STARTTLS 都是强制要求**（与 user-svc 同口径，GC40「ca-certificates 供
// 外部 SMTP 的 TLS」）：N14 六类邮件含提单附件与客户邮箱，不得明文出网；且 net/smtp 的
// PlainAuth 在「非 TLS 且非 localhost」的连接上本就拒绝认证——不升级到 TLS 则带凭据的
// 生产 SMTP（587 端口）认证必然失败。
// ST2 自建、ST10 不下沉 pkg/。
func NewSMTPMailer(cfg SMTPConfig) Mailer {
	return &smtpMailer{
		host: cfg.Host, port: cfg.Port, from: cfg.From,
		user: cfg.Username, pass: cfg.Password, tlsConfig: cfg.TLSConfig,
	}
}

// Send 组装并投递一封邮件：STARTTLS 强制 → （有凭据时）认证 → 投递。
// 凭据与收件人地址不入本地产生的错误文本（GC46）；SMTP 服务端应答原文会随错误上抛
// （其中可能回显收件人地址），由调用方在落日志前脱敏。
func (s *smtpMailer) Send(ctx context.Context, m Mail) error {
	if err := validateHeaders(s.from, m.To, m.Subject); err != nil {
		return err
	}
	msg, err := buildMessage(s.from, m)
	if err != nil {
		return err
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(s.host, s.port))
	if err != nil {
		return fmt.Errorf("smtp: dial: %w", err)
	}
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() { _ = stopClose() }()
	deadline := time.Now().Add(smtpTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("smtp: handshake: %w", err)
	}
	// 兜底关闭：StartTLS 失败路径 net/smtp 不关连接（AUTH 失败它自关，双关无害）。
	defer func() { _ = c.Close() }()

	// STARTTLS 强制：必须先升级到 TLS 再认证 / 投递。
	ok, _ := c.Extension("STARTTLS")
	if !ok {
		return errors.New("smtp: starttls: server does not advertise STARTTLS")
	}
	tlsConfig := &tls.Config{ServerName: s.host}
	if s.tlsConfig != nil {
		tlsConfig = s.tlsConfig.Clone()
		if tlsConfig.ServerName == "" {
			tlsConfig.ServerName = s.host
		}
	}
	if err := c.StartTLS(tlsConfig); err != nil {
		return fmt.Errorf("smtp: starttls: %w", err)
	}

	// 升级后 net/smtp 重新 EHLO；AUTH 只在 TLS 内协商。
	if s.user != "" {
		// 配置了凭据即要求认证（fail-closed）：TLS 内未广告 AUTH 时拒发，不得静默以匿名身份继续——
		// 鉴权类不设未登记的降级；服务端若拒绝匿名提交，只表现为 MAIL FROM 报错，难以定位到凭据配置。
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: auth: server does not advertise AUTH over STARTTLS")
		}
		if err := c.Auth(smtp.PlainAuth("", s.user, s.pass, s.host)); err != nil {
			return fmt.Errorf("smtp: auth: %w", err)
		}
	}
	if err := c.Mail(s.from); err != nil {
		return fmt.Errorf("smtp: MAIL FROM: %w", err)
	}
	if err := c.Rcpt(m.To); err != nil {
		return fmt.Errorf("smtp: RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp: DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("smtp: write body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp: close body: %w", err)
	}
	if err := c.Quit(); err != nil {
		return fmt.Errorf("smtp: QUIT: %w", err)
	}
	return nil
}

// validateHeaders 拒绝含 CR/LF 的头值——否则可注入 Bcc 等额外头（邮件头注入）；
// 发件人与收件人均不得为空（空发件人会以 MAIL FROM:<> 发出：易被判垃圾邮件，退信无处可去）。
func validateHeaders(from, to, subject string) error {
	for _, v := range []string{from, to, subject} {
		if strings.ContainsAny(v, "\r\n") {
			return errors.New("smtp: header value contains CR/LF")
		}
	}
	if from == "" {
		return errors.New("smtp: empty sender")
	}
	if to == "" {
		return errors.New("smtp: empty recipient")
	}
	return nil
}
