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

type SMTPMailer struct {
	addr string
	host string
	from string
	auth smtp.Auth
}

func NewSMTPMailer(host, port, from, user, password string) *SMTPMailer {
	var auth smtp.Auth
	if user != "" {
		auth = smtp.PlainAuth("", user, password, host)
	}
	return &SMTPMailer{
		addr: net.JoinHostPort(host, port),
		host: host,
		from: from,
		auth: auth,
	}
}

// Send 发送验证码邮件。
// net/smtp 不接收 ctx：dial 用 DialContext，dial 之后的 greeting/STARTTLS/AUTH/DATA
// 全程由 watcher 在 ctx 取消时关闭连接打断，各阶段错误经 cancelOrErr 归因到 ctx。
// at-most-once 边界：ctx 取消与 sendCode 成功同时发生时，可能返回 ctx.Err() 而邮件
// 实际已投递——调用方重试会发出第二封验证码（后者覆盖前者，无安全影响），该窗口无法消除。
func (m *SMTPMailer) Send(ctx context.Context, to, code string) error {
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
	// 兜底关闭：StartTLS 失败路径 net/smtp 不关连接（AUTH 失败它自关、sendCode 有
	// 自己的 defer，双关均无害），保证任何前置阶段失败都不泄漏。
	defer func() { _ = c.Close() }()

	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: m.host}); err != nil {
			return cancelOrErr(ctx, fmt.Errorf("smtp starttls: %w", err))
		}
	}
	if m.auth != nil {
		if err := c.Auth(m.auth); err != nil {
			return cancelOrErr(ctx, fmt.Errorf("smtp auth: %w", err))
		}
	}

	done := make(chan error, 1)
	go func() {
		done <- sendCode(c, m.from, to, code)
	}()
	select {
	case err := <-done:
		// ctx 已取消时优先归因 ctx（watcher 关连接会让 sendCode 以协议错误返回）
		return cancelOrErr(ctx, err)
	case <-ctx.Done():
		<-done // 等 sendCode 退出，避免 defer c.Close 与其并发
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

// sendCode 发送一封正文为验证码的邮件（net/smtp 薄封装）。
// DATA 必须自带完整头部（From/To/Subject/MIME）：裸正文邮件会被多数
// 收件方判为格式异常或直接进垃圾箱，OTP 时效性不允许依赖对端宽容。
func sendCode(client *smtp.Client, from, to, code string) error {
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
		"From: %s\r\nTo: %s\r\nSubject: Your verification code\r\n"+
			"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n"+
			"This is your register code: %s",
		from, to, code); err != nil {
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp data close: %w", err)
	}
	// QUIT 失败不影响投递结果（DATA 已被 250 确认），best-effort 忽略：
	// 若当整体失败，SendOTP 会回滚配额返 503，用户重试造成双邮件。
	_ = client.Quit()
	return nil
}
