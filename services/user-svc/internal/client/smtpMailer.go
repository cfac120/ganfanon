package client

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/smtp"
	"time"
)

const dialTimeout = 10 * time.Second

// SMTPMailer 通用邮件发送（service.Mailer 接口的 SMTP 实现）：
// 注册/重置 OTP 验证码邮件（U2/U6）、「账号已存在」提示邮件（U2 防枚举）、
// 员工一次性口令邮件（U18b）共用同一通道——均由 user-svc 自身 SMTP 直发、
// 不经 notify-svc。主题与正文由 service 层按用途组装（E10：契约文案英文）。
type SMTPMailer struct {
	addr      string
	host      string
	from      string
	auth      smtp.Auth
	tlsConfig *tls.Config
}

// NewSMTPMailer 创建 mailer。可选 tlsConfig 仅用于自定义 CA（测试/私有 SMTP）；
// 未提供时使用系统根证书。无论是否配置认证，STARTTLS 都是强制要求。
func NewSMTPMailer(host, port, from, user, password string, tlsConfig ...*tls.Config) *SMTPMailer {
	var auth smtp.Auth
	if user != "" {
		auth = smtp.PlainAuth("", user, password, host)
	}
	m := &SMTPMailer{
		addr: net.JoinHostPort(host, port),
		host: host,
		from: from,
		auth: auth,
	}
	if len(tlsConfig) > 0 {
		m.tlsConfig = tlsConfig[0]
	}
	return m
}

// Send 发送一封纯文本邮件（完整 From/To/Subject/MIME 头由 sendMail 组装）。
// net/smtp 不接收 ctx：dial 用 DialContext，dial 之后的 greeting/STARTTLS/AUTH/DATA
// 全程由 watcher 在 ctx 取消时关闭连接打断，各阶段错误经 cancelOrErr 归因到 ctx。
// at-most-once 边界：ctx 取消与投递成功同时发生时，可能返回 ctx.Err() 而邮件
// 实际已投递——调用方重试会发出第二封（OTP 场景后发覆盖先发，无安全影响），
// 该窗口无法消除。
func (m *SMTPMailer) Send(ctx context.Context, to, subject, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return fmt.Errorf("smtp dial: %w", err)
	}

	// watcher：dial 成功后整个会话期间监听 ctx，取消即关连接。
	// net/smtp 的阻塞读写只在 conn 关闭时立即失败，否则会永久挂起。
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()

	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		_ = conn.Close()
		return cancelOrErr(ctx, fmt.Errorf("smtp hello: %w", err))
	}
	// 兜底关闭：StartTLS 失败路径 net/smtp 不关连接（AUTH 失败它自关、sendMail 有
	// 自己的 defer，双关均无害），保证任何前置阶段失败都不泄漏。
	defer func() { _ = c.Close() }()

	ok, _ := c.Extension("STARTTLS")
	if !ok {
		return cancelOrErr(ctx, fmt.Errorf("smtp starttls: server does not advertise STARTTLS"))
	}
	tlsConfig := &tls.Config{ServerName: m.host}
	if m.tlsConfig != nil {
		tlsConfig = m.tlsConfig.Clone()
		if tlsConfig.ServerName == "" {
			tlsConfig.ServerName = m.host
		}
	}
	if err := c.StartTLS(tlsConfig); err != nil {
		return cancelOrErr(ctx, fmt.Errorf("smtp starttls: %w", err))
	}
	if m.auth != nil {
		if err := c.Auth(m.auth); err != nil {
			return cancelOrErr(ctx, fmt.Errorf("smtp auth: %w", err))
		}
	}

	done := make(chan error, 1)
	go func() {
		done <- sendMail(c, m.from, to, subject, body)
	}()
	select {
	case err := <-done:
		// ctx 已取消时优先归因 ctx（watcher 关连接会让 sendMail 以协议错误返回）
		return cancelOrErr(ctx, err)
	case <-ctx.Done():
		<-done // 等 sendMail 退出，避免 defer c.Close 与其并发
		return ctx.Err()
	}
}

// cancelOrErr ctx 已取消时返回 ctx.Err()，否则返回原错误。
// watcher 因取消关掉连接后，各阻塞步骤会以"连接已关闭"之类的协议错误返回，
// 统一归因到 ctx，调用方可用 errors.Is(err, context.Canceled) 分支。
func cancelOrErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// sendMail 发送一封正文为纯文本的邮件（net/smtp 薄封装）。
// DATA 必须自带完整头部（From/To/Subject/MIME）：裸正文邮件会被多数
// 收件方判为格式异常或直接进垃圾箱，OTP 时效性不允许依赖对端宽容。
func sendMail(client *smtp.Client, from, to, subject, body string) error {
	defer func() { _ = client.Close() }()

	if err := client.Mail(from); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}

	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("smtp rcpt: %w", err)
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if _, err := fmt.Fprintf(w,
		"From: %s\r\nTo: %s\r\nSubject: %s\r\n"+
			"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n"+
			"%s",
		from, to, subject, body); err != nil {
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp data close: %w", err)
	}
	// QUIT 失败不影响投递结果（DATA 已被 250 确认），best-effort 忽略：
	// 若当整体失败，调用方会回滚配额返 503，用户重试造成双邮件。
	_ = client.Quit()
	return nil
}
