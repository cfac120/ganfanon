package client_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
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

// tlsSMTPConfig 生成仅测试使用的自签服务端证书；返回客户端根池。
func tlsSMTPConfig(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, pool
}

// smtpTLSHandshake 完成 greeting → EHLO → STARTTLS → TLS → EHLO，返回加密后的会话。
func smtpTLSHandshake(t *testing.T, conn net.Conn, cfg *tls.Config) (*fakeSMTP, error) {
	t.Helper()
	s := newFakeSMTP(t, conn)
	if err := s.replyErr("220 fake.example.com ready"); err != nil {
		return nil, err
	}
	if _, err := s.read(); err != nil {
		return nil, err
	}
	if err := s.replyErr("250-fake.example.com\r\n250 STARTTLS"); err != nil {
		return nil, err
	}
	line, err := s.read()
	if err != nil || line != "STARTTLS" {
		return nil, err
	}
	if err := s.replyErr("220 2.0.0 continue"); err != nil {
		return nil, err
	}
	tlsConn := tls.Server(conn, cfg)
	if err := tlsConn.Handshake(); err != nil {
		return nil, err
	}
	s = newFakeSMTP(t, tlsConn)
	if _, err := s.read(); err != nil { // post-STARTTLS EHLO
		return nil, err
	}
	if err := s.replyErr("250 fake.example.com"); err != nil {
		return nil, err
	}
	return s, nil
}

func smtpEnvelope(s *fakeSMTP) (string, string, error) {
	mailFrom, err := s.read()
	if err != nil {
		return "", "", err
	}
	if err := s.replyErr("250 ok"); err != nil {
		return "", "", err
	}
	rcptTo, err := s.read()
	if err != nil {
		return "", "", err
	}
	if err := s.replyErr("250 ok"); err != nil {
		return "", "", err
	}
	if _, err := s.read(); err != nil { // DATA
		return "", "", err
	}
	if err := s.replyErr("354 go ahead"); err != nil {
		return "", "", err
	}
	return mailFrom, rcptTo, nil
}

func (f *fakeSMTP) replyErr(line string) error {
	if _, err := f.w.WriteString(line + "\r\n"); err != nil {
		return err
	}
	return f.w.Flush()
}

// read 读一行命令（去 CRLF）。连接断开返回错误。
func (f *fakeSMTP) read() (string, error) {
	line, err := f.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// expect 读一行命令；后台 goroutine 只允许 Errorf（禁止 require/FailNow）。
func (f *fakeSMTP) expect() string {
	f.t.Helper()
	line, err := f.read()
	if err != nil {
		f.t.Errorf("fake SMTP read failed: %v", err)
		return ""
	}
	return line
}

// reply 写一行应答并 flush；后台 goroutine 只允许 Errorf（禁止 require/FailNow）。
func (f *fakeSMTP) reply(line string) {
	f.t.Helper()
	if _, err := f.w.WriteString(line + "\r\n"); err != nil {
		f.t.Errorf("fake SMTP write failed: %v", err)
		return
	}
	if err := f.w.Flush(); err != nil {
		f.t.Errorf("fake SMTP flush failed: %v", err)
	}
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
	err := m.Send(ctx, "buyer@example.com", "Your verification code", "This is your register code: 654321")

	// Assert
	assert.ErrorIs(t, err, context.Canceled)
}

// TestSend_DialError 拨号失败时返回带 "smtp dial" 前缀、%w 包装的 *net.OpError。
func TestSend_DialError(t *testing.T) {
	// Arrange
	host, port := closedAddr(t)
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "Your verification code", "This is your register code: 654321")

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
	err := m.Send(context.Background(), "buyer@example.com", "Your verification code", "This is your register code: 654321")

	// Assert
	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp hello")
}

// TestSend_NoSTARTTLS 服务端不提供 STARTTLS 时必须失败且不得发送 MAIL FROM。
func TestSend_NoSTARTTLS(t *testing.T) {
	mailSeen := make(chan string, 1)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s := newFakeSMTP(t, conn)
		defer s.close()
		_ = s.replyErr("220 fake.example.com ready")
		s.expect()
		_ = s.replyErr("250 fake.example.com")
		line, _ := s.read()
		mailSeen <- line
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")
	err := m.Send(context.Background(), "buyer@example.com", "Subject", "body")
	require.Error(t, err)
	assert.ErrorContains(t, err, "server does not advertise STARTTLS")
	select {
	case line := <-mailSeen:
		assert.Empty(t, line, "未加密时不得进入 MAIL FROM")
	case <-time.After(3 * time.Second):
	}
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
		assert.Equal(t, "STARTTLS", s.expect())
		s.reply("454 4.7.0 TLS not available")
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "")

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "Your verification code", "This is your register code: 654321")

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
	tlsCfg, rootCAs := tlsSMTPConfig(t)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s, err := smtpTLSHandshake(t, conn, tlsCfg)
		if err != nil {
			return
		}
		defer s.close()
		auth := s.expect() // AUTH PLAIN <creds>
		assert.True(t, strings.HasPrefix(auth, "AUTH PLAIN "), "unexpected command: %s", auth)
		_ = s.replyErr("535 5.7.8 authentication failed")
		// AUTH 失败后 net/smtp 自行中止协议：发 "*"（期待 501）→ QUIT（期待 221）→ 关闭连接。
		assert.Equal(t, "*", s.expect())
		_ = s.replyErr("501 5.7.0 abort")
		assert.Equal(t, "QUIT", s.expect())
		_ = s.replyErr("221 2.0.0 bye")
		if _, err := s.read(); err != nil {
			closed <- struct{}{}
		}
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "sender", "secret",
		&tls.Config{RootCAs: rootCAs})

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "Your verification code", "This is your register code: 654321")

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
	tlsCfg, rootCAs := tlsSMTPConfig(t)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s, err := smtpTLSHandshake(t, conn, tlsCfg)
		if err != nil {
			return
		}
		defer s.close()
		mailFrom, rcptTo, err := smtpEnvelope(s)
		if err != nil {
			return
		}
		var body []string
		for {
			line := s.expect()
			if line == "." {
				break
			}
			body = append(body, line)
		}
		captured <- capturedMail{mailFrom: mailFrom, rcptTo: rcptTo, body: strings.Join(body, "\n")}
		_ = s.replyErr("250 queued")
		s.expect() // QUIT
		_ = s.replyErr("221 bye")
	})
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "",
		&tls.Config{RootCAs: rootCAs})

	// Act
	err := m.Send(context.Background(), "buyer@example.com", "Your verification code", "This is your register code: 654321")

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
	tlsCfg, rootCAs := tlsSMTPConfig(t)
	host, port := startFakeSMTP(t, func(conn net.Conn) {
		s, err := smtpTLSHandshake(t, conn, tlsCfg)
		if err != nil {
			return
		}
		defer s.close()
		if _, _, err := smtpEnvelope(s); err != nil {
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
	m := client.NewSMTPMailer(host, port, "noreply@ceramic.example", "", "",
		&tls.Config{RootCAs: rootCAs})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Send(ctx, "buyer@example.com", "Your verification code", "This is your register code: 654321")
	}()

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
	go func() {
		errCh <- m.Send(ctx, "buyer@example.com", "Your verification code", "This is your register code: 654321")
	}()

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
