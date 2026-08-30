package client_test

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 测试策略：不起真实 SMTP 服务，用脚本化 fake SMTP（127.0.0.1:0 监听，
// 只服务单连接、逐条应答）。所有用例走生产构造函数 NewSMTPMailer。
// 仅测 Send() 的分支；sendCode 是 net/smtp 薄封装，其内部错误分支不测。

// capturedMail fake 服务收到的信封与正文。
type capturedMail struct {
	mailFrom string
	rcptTo   string
	body     string
}

// fakeSMTP 极简脚本化 SMTP 服务端：按测试脚本逐条应答，零第三方依赖。
type fakeSMTP struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	w    *bufio.Writer
}

func newFakeSMTP(t *testing.T, conn net.Conn) *fakeSMTP {
	t.Helper()
	return &fakeSMTP{t: t, conn: conn, r: bufio.NewReader(conn), w: bufio.NewWriter(conn)}
}

func (f *fakeSMTP) close() { _ = f.conn.Close() }

// read 读一行命令（去 CRLF）。连接断开返回错误。
func (f *fakeSMTP) read() (string, error) {
	line, err := f.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// expect 读一行命令，断言连接未断开。
func (f *fakeSMTP) expect() string {
	f.t.Helper()
	line, err := f.read()
	require.NoError(f.t, err)
	return line
}

// reply 写一行应答并 flush。
func (f *fakeSMTP) reply(line string) {
	f.t.Helper()
	_, err := f.w.WriteString(line + "\r\n")
	require.NoError(f.t, err)
	require.NoError(f.t, f.w.Flush())
}

// smtpPreamble 走完 greeting → EHLO → MAIL → RCPT → DATA 头，
// 返回捕获的 MAIL/RCPT 命令。任一步连接断开（客户端可能已中止）即返回错误。
func smtpPreamble(s *fakeSMTP) (string, string, error) {
	s.reply("220 fake.example.com ready")
	if _, err := s.read(); err != nil {
		return "", "", err // EHLO
	}
	s.reply("250 fake.example.com")
	mailFrom, err := s.read()
	if err != nil {
		return "", "", err // MAIL
	}
	s.reply("250 ok")
	rcptTo, err := s.read()
	if err != nil {
		return "", "", err // RCPT
	}
	s.reply("250 ok")
	if _, err := s.read(); err != nil {
		return "", "", err // DATA
	}
	s.reply("354 go ahead")
	return mailFrom, rcptTo, nil
}

// startFakeSMTP 起一个只接受单连接的 fake 服务，返回 host/port 供 NewSMTPMailer 使用。
func startFakeSMTP(t *testing.T, handle func(net.Conn)) (host, port string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		conn, err := lis.Accept()
		if err != nil {
			return // listener 已关闭
		}
		handle(conn)
	}()
	host, port, ok := strings.Cut(lis.Addr().String(), ":")
	require.True(t, ok)
	return host, port
}

// closedAddr 返回一个"刚关闭的监听"地址：拨号必然被拒（connection refused）。
func closedAddr(t *testing.T) (host, port string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	host, port, ok := strings.Cut(addr, ":")
	require.True(t, ok)
	return host, port
}

// TestSend_ContextAlreadyCanceled ctx 预先取消时直接返回 ctx.Err()。
// 地址指向必然拒连的端口：若实现未做前置检查而先拨号，会得到 "smtp dial" 而非
// context.Canceled——以此证明拨号未发生（前置快路径生效）。
func TestSend_ContextAlreadyCanceled(t *testing.T) {
	// Arrange
	host, port := closedAddr(t)
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := m.Send(ctx, "buyer@example.com", "654321")

	// Assert
	assert.ErrorIs(t, err, context.Canceled)
}

// TestSend_DialError 拨号失败时返回带 "smtp dial" 前缀、%w 包装的 *net.OpError。
func TestSend_DialError(t *testing.T) {
	// Arrange
	host, port := closedAddr(t)
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "654321")

	// Assert
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp dial")
	var opErr *net.OpError
	assert.ErrorAs(t, err, &opErr, "底层拨号错误应经 %w 透传")
}

// TestSend_HelloError 服务端 accept 后立刻断开：读 greeting 失败 → "smtp hello"。
func TestSend_HelloError(t *testing.T) {
	// Arrange
	host, port := startFakeSMTP(t, func(conn net.Conn) { _ = conn.Close() })
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "654321")

	// Assert
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp hello")
}

// TestSend_StartTLSError EHLO 广告 STARTTLS 但服务端拒绝升级 → "smtp starttls"。
func TestSend_StartTLSError(t *testing.T) {
	// Arrange
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s := newFakeSMTP(t, conn)
		defer s.close()
		s.reply("220 fake.example.com ready")
		s.expect() // EHLO
		// 多行应答广告 STARTTLS 能力
		_, _ = s.w.WriteString("250-fake.example.com at your service\r\n")
		_, _ = s.w.WriteString("250-STARTTLS\r\n")
		s.reply("250 OK")
		require.Equal(t, "STARTTLS", s.expect())
		s.reply("454 4.7.0 TLS not available")
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "654321")

	// Assert
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp starttls")
}

// TestSend_AuthError 配置了凭据时 AUTH 被服务端 535 拒绝 → "smtp auth"。
// EHLO 应答名用 "localhost"：net/smtp 的 PlainAuth 仅对 localhost 放行明文 AUTH，
// 测试借此直达 AUTH 命令，免去 TLS 握手（生产环境走 STARTTLS）。
func TestSend_AuthError(t *testing.T) {
	// Arrange
	closed := make(chan struct{}, 1)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s := newFakeSMTP(t, conn)
		defer s.close()
		s.reply("220 fake.localhost ready")
		s.expect() // EHLO
		s.reply("250 localhost Hello")
		auth := s.expect() // AUTH PLAIN <creds>
		require.True(t, strings.HasPrefix(auth, "AUTH PLAIN "), "unexpected command: %s", auth)
		s.reply("535 5.7.8 authentication failed")
		// AUTH 失败后 net/smtp 自行中止协议：发 "*"（期待 501）→ QUIT（期待 221）→ 关闭连接。
		// 服务端如实应答，最后以 EOF 断言客户端确实关闭（也锁住该中止序列）。
		require.Equal(t, "*", s.expect())
		s.reply("501 5.7.0 abort")
		require.Equal(t, "QUIT", s.expect())
		s.reply("221 2.0.0 bye")
		if _, err := s.read(); err != nil {
			closed <- struct{}{}
		}
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "sender", "secret")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "654321")

	// Assert
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp auth")
	assert.ErrorContains(t, err, "535")
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("AUTH 失败后客户端未关闭连接（泄漏）")
	}
}

// TestSend_Success 全流程走通：断言信封（MAIL FROM/RCPT TO）与正文验证码一致。
func TestSend_Success(t *testing.T) {
	// Arrange
	captured := make(chan capturedMail, 1)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s := newFakeSMTP(t, conn)
		defer s.close()
		mailFrom, rcptTo, err := smtpPreamble(s)
		require.NoError(t, err)
		var body []string
		for {
			line := s.expect()
			if line == "." {
				break
			}
			body = append(body, line)
		}
		captured <- capturedMail{mailFrom: mailFrom, rcptTo: rcptTo, body: strings.Join(body, "\n")}
		s.reply("250 queued")
		s.expect() // QUIT
		s.reply("221 bye")
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "654321")

	// Assert：Send 返回意味着服务端已走完整个会话，captured 必有值
	require.NoError(t, err)
	select {
	case got := <-captured:
		assert.Equal(t, "MAIL FROM:<noreply@ceramic.example>", got.mailFrom)
		assert.Equal(t, "RCPT TO:<buyer@example.com>", got.rcptTo)
		assert.Contains(t, got.body, "This is your register code: 654321")
	case <-time.After(3 * time.Second):
		t.Fatal("fake server 未收到完整邮件")
	}
}

// TestSend_CancelDuringSend 服务端在 DATA 结尾收到 ".\r\n" 后挂起不回 250，
// 取消 ctx 后 Send 必须经 watcher 的 conn.Close() 中断阻塞的 w.Close() 并返回 ctx.Err()，
// 且 3s 内返回（回归防护：若实现删掉 watcher 会永久挂起）。
func TestSend_CancelDuringSend(t *testing.T) {
	// Arrange
	hangReached := make(chan struct{}, 1)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s := newFakeSMTP(t, conn)
		defer s.close()
		if _, _, err := smtpPreamble(s); err != nil {
			return // 客户端可能已中止，直接退出
		}
		for {
			line, err := s.read()
			if err != nil {
				return
			}
			if line == "." {
				break
			}
		}
		hangReached <- struct{}{}
		_, _ = s.read() // 阻塞，等客户端关闭连接
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- m.Send(ctx, "buyer@example.com", "654321") }()

	// 等服务端到达挂起点再取消
	select {
	case <-hangReached:
	case <-time.After(3 * time.Second):
		t.Fatal("fake server 未到达挂起点")
	}
	cancel()

	// Assert
	select {
	case err := <-errCh:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("取消 ctx 后 Send 未在 3s 内返回（疑似挂起）")
	}
}

// TestSend_CancelDuringHello 黑洞服务端 accept 后不发 greeting：
// 取消 ctx 必须也能中断 smtp.NewClient 的 greeting 读取（H1 回归防护，
// 修复前该阶段无 watcher，Send 会永久挂起直至测试超时）。
func TestSend_CancelDuringHello(t *testing.T) {
	// Arrange
	accepted := make(chan struct{}, 1)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		accepted <- struct{}{}
		defer func() { _ = conn.Close() }()
		var buf [1]byte
		_, _ = conn.Read(buf[:]) // 不发 greeting，阻塞至客户端关闭连接
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- m.Send(ctx, "buyer@example.com", "654321") }()

	// 等连接被 accept（保证已过 dial，进入 greeting 读取）
	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("fake server 未收到连接")
	}
	cancel()

	// Assert
	select {
	case err := <-errCh:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("取消 ctx 后 Send 未在 3s 内返回（greeting 阶段不受 ctx 控制）")
	}
}
