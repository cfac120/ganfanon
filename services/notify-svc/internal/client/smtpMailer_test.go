package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/textproto"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// smtpSession 是假 SMTP 服务端记录的一次会话。
// secured = 会话经 STARTTLS 升级后在 TLS 内进行（只有 TLS 内的会话才会被记录并送出）。
type smtpSession struct {
	from     string
	rcpt     []string
	data     string
	authSeen bool
	secured  bool
}

// listenNonLocalhost 尽量起在 127.0.0.2（loopback 别名，Linux 可直接绑定）。
// net/smtp 的 isLocalhost 只认 localhost / 127.0.0.1 / ::1，故 127.0.0.2 等价于「生产远程
// 域名」——PlainAuth 在其明文连接上会被标准库拒绝，能真实复现非 localhost SMTP 的条件。
// 平台不支持（如 macOS 未配别名）时回退 127.0.0.1 并返回 false，调用方跳过非 localhost 断言。
func listenNonLocalhost(t *testing.T, handle func(net.Conn)) (host, port string, nonLocal bool) {
	t.Helper()
	if l, err := net.Listen("tcp", "127.0.0.2:0"); err == nil {
		serve(t, l, handle)
		addr := l.Addr().(*net.TCPAddr)
		return addr.IP.String(), strconv.Itoa(addr.Port), true
	}
	host, port = listen(t, handle)
	return host, port, false
}

func serve(t *testing.T, l net.Listener, handle func(net.Conn)) {
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go handle(conn)
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
}

// listen 起本地最小 SMTP 监听，把每个连接交给 handle（只验本服务的组装与分支，
// 不测 net/smtp 自身，GC14）。
func listen(t *testing.T, handle func(net.Conn)) (host, port string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serve(t, l, handle)
	addr := l.Addr().(*net.TCPAddr)
	return addr.IP.String(), strconv.Itoa(addr.Port)
}

// fakeSMTP 明文假服务端，广告 AUTH 但**不广告 STARTTLS**——只用于「服务端不提供
// STARTTLS 必须拒发」。客户端会在 STARTTLS 缺失处中止，不会有会话被记录。
// channel 先建再起监听：监听协程读的 out 与本函数的赋值之间才有 happens-before。
func fakeSMTP(t *testing.T) (host, port string, out chan smtpSession) {
	t.Helper()
	out = make(chan smtpSession, 8)
	host, port = listen(t, func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		writeLine(conn, "220 fake ESMTP\r\n")
	})
	return host, port, out
}

func writeLine(conn net.Conn, s string) {
	w := bufio.NewWriter(conn)
	_, _ = w.WriteString(s)
	_ = w.Flush()
}

// tlsPair 生成一次性自签名证书（ECDSA P-256），供本地 STARTTLS 假服务端使用。
func tlsPair(t *testing.T) (server *tls.Config, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("127.0.0.2")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	cert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, pool
}

// smtpSOpts 是 fakeSMTPS 的有名选项：AdvertiseAuth 控制 TLS 内是否广告 AUTH，
// Reject 控制是否对 STARTTLS 回 454 拒绝升级（零值 = 不广告 AUTH、不拒绝）。
type smtpSOpts struct {
	AdvertiseAuth bool
	Reject        bool
}

// fakeSMTPS 起本地 STARTTLS 假服务端：明文阶段只广告 STARTTLS（**不广告 AUTH**），
// 客户端发 STARTTLS 后升级 TLS，之后在 TLS 内按普通会话应答。
// 返回值 nonLocal 表示服务端起在非 localhost 地址（见 listenNonLocalhost）。
func fakeSMTPS(t *testing.T, opts smtpSOpts) (host, port string, out chan smtpSession, roots *x509.CertPool, nonLocal bool) {
	t.Helper()
	cfg, roots := tlsPair(t)
	// channel 先建再起监听（同 fakeSMTP）：监听协程读 out 先于任何连接到达。
	out = make(chan smtpSession, 8)
	host, port, nonLocal = listenNonLocalhost(t, func(conn net.Conn) {
		serveSMTPS(conn, opts.AdvertiseAuth, opts.Reject, cfg, out)
	})
	return host, port, out, roots, nonLocal
}

func serveSMTPS(conn net.Conn, advertiseAuth, reject bool, cfg *tls.Config, out chan<- smtpSession) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	writeLine(conn, "220 fake ESMTP ready\r\n")

	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	if err != nil {
		return
	}
	if up := strings.ToUpper(line); !strings.HasPrefix(up, "EHLO") && !strings.HasPrefix(up, "HELO") {
		return
	}
	writeLine(conn, "250-fake\r\n250 STARTTLS\r\n") // 明文阶段不广告 AUTH
	line, err = r.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "STARTTLS" {
		return // 明文阶段就发 AUTH / MAIL：判失败，不记录会话
	}
	if reject {
		writeLine(conn, "454 TLS not available due to temporary reason\r\n")
		return
	}
	writeLine(conn, "220 ready to start TLS\r\n")
	tlsConn := tls.Server(conn, cfg)
	_ = tlsConn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tlsConn.Handshake(); err != nil {
		return
	}
	smtpSessionLoop(tlsConn, advertiseAuth, out)
}

// smtpSessionLoop 在（已升级的）连接上按普通 SMTP 会话应答，QUIT 时把会话记录送出。
func smtpSessionLoop(conn net.Conn, advertiseAuth bool, out chan<- smtpSession) {
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	write := func(s string) { _, _ = w.WriteString(s); _ = w.Flush() }

	var s smtpSession
	s.secured = true
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
			if advertiseAuth {
				write("250-fake\r\n250 AUTH PLAIN LOGIN\r\n")
			} else {
				write("250-fake\r\n250 SIZE 35882577\r\n")
			}
		case strings.HasPrefix(up, "AUTH"):
			s.authSeen = true
			write("235 2.7.0 Accepted\r\n")
		case strings.HasPrefix(up, "MAIL FROM:"):
			s.from = strings.TrimSpace(line[len("MAIL FROM:"):])
			write("250 OK\r\n")
		case strings.HasPrefix(up, "RCPT TO:"):
			s.rcpt = append(s.rcpt, strings.TrimSpace(line[len("RCPT TO:"):]))
			write("250 OK\r\n")
		case up == "DATA":
			write("354 End data with <CR><LF>.<CR><LF>\r\n")
			var sb strings.Builder
			for {
				l2, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l2 == ".\r\n" {
					break
				}
				sb.WriteString(l2)
			}
			s.data = sb.String()
			write("250 OK\r\n")
		case up == "QUIT":
			write("221 Bye\r\n")
			out <- s
			return
		default:
			write("250 OK\r\n")
		}
	}
}

func nextSession(t *testing.T, out chan smtpSession) smtpSession {
	t.Helper()
	select {
	case s := <-out:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SMTP session")
		return smtpSession{}
	}
}

// assertNoSession 断言一段时间内没有任何会话完成（拒发路径不得走到 DATA）。
func assertNoSession(t *testing.T, out chan smtpSession) {
	t.Helper()
	select {
	case s := <-out:
		t.Fatalf("邮件仍被投递: %+v", s)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestSMTPMailer_WithAttachment — N19：multipart/mixed 附件；会话须先 STARTTLS 再投递。
// 边界、附件 filename / Content-Type、To / Subject 与正文；附件字节经 base64 传输后可还原。
func TestSMTPMailer_WithAttachment(t *testing.T) {
	host, port, out, roots, _ := fakeSMTPS(t, smtpSOpts{})
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", TLSConfig: &tls.Config{RootCAs: roots}})
	payload := []byte("%PDF-1.4 fake bill of lading\n%%EOF")
	err := m.Send(context.Background(), Mail{
		To:      "customer@example.com",
		Subject: "Your bill of lading is ready",
		Body:    "See attached. Re-download from the order detail page.",
		Attachment: &Attachment{
			Filename: "bl.pdf", ContentType: "application/pdf", Data: payload,
		},
	})
	require.NoError(t, err)
	s := nextSession(t, out)

	require.True(t, s.secured, "会话须在 STARTTLS 之后（TLS 内）进行")
	require.Equal(t, "<noreply@ceramic.test>", s.from)
	require.Equal(t, []string{"<customer@example.com>"}, s.rcpt)
	require.Contains(t, s.data, "To: customer@example.com")
	require.Contains(t, s.data, "Subject: Your bill of lading is ready")
	require.Contains(t, s.data, "Content-Type: multipart/mixed; boundary=")
	require.Contains(t, s.data, "filename=bl.pdf")
	require.Contains(t, s.data, "application/pdf")
	require.Contains(t, s.data, "Content-Transfer-Encoding: base64")
	require.Contains(t, s.data, "See attached. Re-download from the order detail page.")
	require.Contains(t, s.data, base64.StdEncoding.EncodeToString(payload))
	require.False(t, s.authSeen, "user/pass 空 = 无认证，不得发 AUTH")
}

// TestSMTPMailer_NoAttachment — 无附件时为纯文本正文，不造 multipart 空壳；
// 无凭据同样必须先 STARTTLS（强制升级与是否认证无关）。
func TestSMTPMailer_NoAttachment(t *testing.T) {
	host, port, out, roots, _ := fakeSMTPS(t, smtpSOpts{AdvertiseAuth: true})
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", TLSConfig: &tls.Config{RootCAs: roots}})
	require.NoError(t, m.Send(context.Background(), Mail{
		To: "a@example.com", Subject: "Order shipped", Body: "Your order has shipped.",
	}))
	s := nextSession(t, out)
	require.True(t, s.secured, "无凭据也必须 STARTTLS")
	require.Contains(t, s.data, "Content-Type: text/plain")
	require.NotContains(t, s.data, "multipart/mixed")
	require.Contains(t, s.data, "Your order has shipped.")
	require.False(t, s.authSeen, "无凭据不得发 AUTH，即使服务端广告 AUTH")
}

// TestSMTPMailer_AuthOverSTARTTLS — 凭据非空且服务端在 TLS 内广告 AUTH 时执行认证。
// 假服务端**只在 TLS 内**才广告 AUTH、才记录会话：本用例通过即证明认证发生在 STARTTLS 之后
// （生产 587 端口口径——net/smtp 的 PlainAuth 在非 localhost 的明文连接上会直接拒绝）。
func TestSMTPMailer_AuthOverSTARTTLS(t *testing.T) {
	host, port, out, roots, _ := fakeSMTPS(t, smtpSOpts{AdvertiseAuth: true})
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", Username: "smtp-user", Password: "smtp-pass", TLSConfig: &tls.Config{RootCAs: roots}})
	require.NoError(t, m.Send(context.Background(), Mail{
		To: "a@example.com", Subject: "s", Body: "b",
	}))
	s := nextSession(t, out)
	require.True(t, s.authSeen, "凭据非空须认证")
	require.True(t, s.secured, "认证须在 TLS 内")
}

// TestSMTPMailer_NonLocalhostAuthNeedsTLS — SC101 的生产条件：SMTP_HOST 是非 localhost
// （helm 取 smtp.example.com:587 + 凭据）。对照组先钉住标准库行为：非 localhost 的**明文**
// 连接上 PlainAuth 一律 "unencrypted connection"——这正是修复前（无 STARTTLS）六类邮件认证
// 必然失败的原因；被测路径必须先 STARTTLS 再 AUTH，从而成功。
func TestSMTPMailer_NonLocalhostAuthNeedsTLS(t *testing.T) {
	host, port, out, roots, nonLocal := fakeSMTPS(t, smtpSOpts{AdvertiseAuth: true})
	if !nonLocal {
		t.Skip("平台不支持 127.0.0.2：无法构造非 localhost 条件（其余 STARTTLS 用例已覆盖升级路径）")
	}

	// 对照：标准库对非 localhost 明文连接的 PlainAuth 拒绝；TLS 内才放行。
	auth := smtp.PlainAuth("", "smtp-user", "smtp-pass", host)
	_, _, err := auth.Start(&smtp.ServerInfo{Name: host, Auth: []string{"PLAIN"}})
	require.EqualError(t, err, "unencrypted connection")
	_, _, err = auth.Start(&smtp.ServerInfo{Name: host, TLS: true, Auth: []string{"PLAIN"}})
	require.NoError(t, err)

	// 被测：强制 STARTTLS 之后的认证成功（修复前此路径即上面的 "unencrypted connection"）。
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", Username: "smtp-user", Password: "smtp-pass", TLSConfig: &tls.Config{RootCAs: roots}})
	require.NoError(t, m.Send(context.Background(), Mail{
		To: "a@example.com", Subject: "s", Body: "b",
	}))
	s := nextSession(t, out)
	require.True(t, s.authSeen, "非 localhost + 凭据：经 STARTTLS 后认证成功")
	require.True(t, s.secured, "认证须在 TLS 内")
}

// TestSMTPMailer_NoSTARTTLS_RefusesToSend — STARTTLS 强制（fail-closed）：服务端不广告
// STARTTLS 时，无论是否配置凭据都必须拒发——不得明文认证、不得明文投递。
func TestSMTPMailer_NoSTARTTLS_RefusesToSend(t *testing.T) {
	for _, c := range []struct{ name, user, pass string }{
		{"with_creds", "smtp-user", "smtp-pass"},
		{"without_creds", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			host, port, out := fakeSMTP(t)
			m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", Username: c.user, Password: c.pass})
			err := m.Send(context.Background(), Mail{To: "a@example.com", Subject: "s", Body: "b"})
			require.Error(t, err)
			require.Contains(t, err.Error(), "server does not advertise STARTTLS")
			assertNoSession(t, out)
		})
	}
}

// TestSMTPMailer_StartTLSDeniedByServer — 服务端广告 STARTTLS 但拒绝升级 → 报错拒发。
func TestSMTPMailer_StartTLSDeniedByServer(t *testing.T) {
	host, port, out, roots, _ := fakeSMTPS(t, smtpSOpts{AdvertiseAuth: true, Reject: true})
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", Username: "u", Password: "p", TLSConfig: &tls.Config{RootCAs: roots}})
	err := m.Send(context.Background(), Mail{To: "a@example.com", Subject: "s", Body: "b"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "smtp: starttls")
	assertNoSession(t, out)
}

// TestSMTPMailer_HeaderInjectionGuard — To / Subject 含 CRLF 一律拒发，
// 不得把注入的 Bcc / 额外头送上 SMTP 会话（fail-closed，不做静默清洗）。
func TestSMTPMailer_HeaderInjectionGuard(t *testing.T) {
	cases := []struct{ name, to, subject string }{
		{"to_crlf", "a@example.com\r\nBcc: evil@example.com", "s"},
		{"subject_crlf", "a@example.com", "s\r\nX-Injected: 1"},
		{"empty_to", "", "s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host, port, out := fakeSMTP(t)
			m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test"})
			err := m.Send(context.Background(), Mail{To: c.to, Subject: c.subject, Body: "b"})
			require.Error(t, err, "含 CRLF / 空收件人须拒发")
			assertNoSession(t, out)
		})
	}
}

// TestSMTPMailer_DialFailure — 服务端不可达 → 返回 error（不 panic、不静默成功）。
func TestSMTPMailer_DialFailure(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().(*net.TCPAddr)
	require.NoError(t, l.Close())
	m := NewSMTPMailer(SMTPConfig{Host: addr.IP.String(), Port: strconv.Itoa(addr.Port), From: "f@x.test"})
	err = m.Send(context.Background(), Mail{To: "a@example.com", Subject: "s", Body: "b"})
	require.Error(t, err)
}

// TestFetchAttachment_OK — N19：标准库带超时 GET，不引对象存储 SDK / 不持凭据。
func TestFetchAttachment_OK(t *testing.T) {
	payload := []byte("%PDF-1.4 bl")
	// handler 跑在服务端 goroutine：观测值经 mutex 带回测试 goroutine 再断言
	//（require 的 FailNow 只能在测试 goroutine 调用）。
	var got sync.Mutex
	var method, rawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Lock()
		method, rawQuery = r.Method, r.URL.RawQuery
		got.Unlock()
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	data, err := FetchAttachment(context.Background(), srv.URL+"/bl.pdf?sig=abc123")
	require.NoError(t, err)
	got.Lock()
	m, q := method, rawQuery
	got.Unlock()
	require.Equal(t, http.MethodGet, m)
	require.Equal(t, "sig=abc123", q, "预签名查询串须原样带上")
	require.Equal(t, payload, data)
}

// TestFetchAttachment_Non2xx — 非 2xx → error 只留状态码，不含 URL 与查询串。
func TestFetchAttachment_Non2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	url := srv.URL + "/bl.pdf?X-Amz-Signature=supersecret"
	_, err := FetchAttachment(context.Background(), url)
	require.Error(t, err)
	require.Contains(t, err.Error(), "403")
	require.NotContains(t, err.Error(), srv.URL)
	require.NotContains(t, err.Error(), "supersecret")
	require.NotContains(t, err.Error(), "X-Amz-Signature")
	require.NotContains(t, err.Error(), "bl.pdf")
}

// TestFetchAttachment_Timeout — ctx 到点 → error 归类为超时，且不含 URL / 查询串。
func TestFetchAttachment_Timeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer func() { close(release); srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	url := srv.URL + "/bl.pdf?X-Amz-Signature=supersecret"
	_, err := FetchAttachment(ctx, url)
	require.Error(t, err)
	require.Contains(t, err.Error(), "timeout")
	require.NotContains(t, err.Error(), srv.URL)
	require.NotContains(t, err.Error(), "supersecret")
	require.NotContains(t, err.Error(), "bl.pdf")
}

// TestFetchAttachment_TransportError — 连接被拒 → error 归类，不含 URL / 主机 / 查询串。
func TestFetchAttachment_TransportError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().(*net.TCPAddr)
	require.NoError(t, l.Close())
	url := "http://" + addr.String() + "/bl.pdf?X-Amz-Signature=supersecret"
	_, err = FetchAttachment(context.Background(), url)
	require.Error(t, err)
	require.NotContains(t, err.Error(), addr.String())
	require.NotContains(t, err.Error(), "supersecret")
	require.NotContains(t, err.Error(), "bl.pdf")
	require.NotContains(t, err.Error(), "http://")
}

// TestFetchAttachment_CtxCanceled — ctx 已取消 → 立即失败，不发请求。
func TestFetchAttachment_CtxCanceled(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := FetchAttachment(ctx, srv.URL+"/bl.pdf?sig=x")
	require.Error(t, err)
	require.Zero(t, hits.Load())
	require.NotContains(t, err.Error(), "sig=x")
}

// TestSMTPMailer_CredentialsButNoAuth_RefusesToSend — 鉴权类 fail-closed：配置了凭据而服务端在
// TLS 内未广告 AUTH 时必须拒发，不得静默以匿名身份继续投递，也不得在明文阶段尝试认证。
func TestSMTPMailer_CredentialsButNoAuth_RefusesToSend(t *testing.T) {
	host, port, out, roots, _ := fakeSMTPS(t, smtpSOpts{}) // TLS 内不广告 AUTH
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test", Username: "smtp-user", Password: "smtp-pass", TLSConfig: &tls.Config{RootCAs: roots}})
	err := m.Send(context.Background(), Mail{To: "a@example.com", Subject: "s", Body: "b"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "smtp: auth: server does not advertise AUTH")
	// 错误文本不得带凭据。
	require.NotContains(t, err.Error(), "smtp-user")
	require.NotContains(t, err.Error(), "smtp-pass")
	assertNoSession(t, out) // 拒发发生在 MAIL FROM 之前：不得有任何会话走到投递
}

// TestSMTPMailer_EmptySender_RefusesToSend — 空发件人会以 MAIL FROM:<> 发出，必须在拨号前拒绝。
func TestSMTPMailer_EmptySender_RefusesToSend(t *testing.T) {
	host, port, out := fakeSMTP(t)
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port})
	err := m.Send(context.Background(), Mail{To: "a@example.com", Subject: "s", Body: "b"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "smtp: empty sender")
	assertNoSession(t, out)
}

// TestWriteBase64Lines — RFC 2045 折行：76 字符一行、CRLF 分隔、末行同样以 CRLF 结束，
// 与「整串编码后按 76 字符折行」的参照实现逐字节一致、解码后还原；覆盖跨行边界、整块（72 行）边界与空输入。
func TestWriteBase64Lines(t *testing.T) {
	for _, n := range []int{0, 1, 56, 57, 58, 114, 115, 4096, 57 * 72, 57*72 + 1, 1 << 16} {
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(i*31 + i>>8)
		}
		var buf bytes.Buffer
		require.NoError(t, writeBase64Lines(&buf, data), "n=%d", n)

		enc := base64.StdEncoding.EncodeToString(data)
		var want strings.Builder
		for i := 0; i < len(enc); i += base64LineLen {
			want.WriteString(enc[i:min(i+base64LineLen, len(enc))])
			want.WriteString("\r\n")
		}
		require.Equal(t, want.String(), buf.String(), "n=%d", n)
		if n > 0 {
			require.True(t, strings.HasSuffix(buf.String(), "\r\n"), "末行同样以 CRLF 结束")
			require.Equal(t, (len(enc)+base64LineLen-1)/base64LineLen, strings.Count(buf.String(), "\r\n"))
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(buf.String(), "\r\n", ""))
		require.NoError(t, err)
		require.Equal(t, data, decoded, "n=%d", n)
	}
}

// TestBuildMessage_SingleBufferNoIntermediateCopies — 有附件时报文只有一份：信封缓冲即最终报文，
// 附件 base64 流式写入 part，不再经 string → []byte 往返与中间缓冲整块拷贝。以累计分配字节数把关，
// 参照物是内联的旧写法（整串编码 → strings.Builder 折行 → 转 []byte → multipart 写进独立缓冲再整体拷贝）：
// 同进程同构建模式下比较，不受 -race（部分栈对象逃逸到堆）带来的绝对值漂移影响。
func TestBuildMessage_SingleBufferNoIntermediateCopies(t *testing.T) {
	att := make([]byte, 1<<20) // 1MB：base64 后约 1.4MB
	for i := range att {
		att[i] = byte(i)
	}
	const from = "noreply@ceramic.test"
	newMail := func() Mail {
		return Mail{To: "a@example.com", Subject: "s", Body: "b",
			Attachment: &Attachment{Filename: "bl.pdf", ContentType: "application/pdf", Data: att}}
	}
	msg, err := buildMessage(from, newMail())
	require.NoError(t, err)

	naive := func() []byte {
		enc := base64.StdEncoding.EncodeToString(att)
		var sb strings.Builder
		sb.Grow(len(enc) + len(enc)/base64LineLen*2 + 2)
		for i := 0; i < len(enc); i += base64LineLen {
			sb.WriteString(enc[i:min(i+base64LineLen, len(enc))])
			sb.WriteString("\r\n")
		}
		var buf, body bytes.Buffer
		mw := multipart.NewWriter(&body)
		buf.WriteString("From: " + from + "\r\n\r\n")
		part := textproto.MIMEHeader{}
		part.Set("Content-Transfer-Encoding", "base64")
		aw, _ := mw.CreatePart(part)
		_, _ = aw.Write([]byte(sb.String()))
		_ = mw.Close()
		buf.Write(body.Bytes())
		return buf.Bytes()
	}

	cur := allocBytesPerCall(8, func() { _, _ = buildMessage(from, newMail()) })
	ref := allocBytesPerCall(8, func() { _ = naive() })
	t.Logf("累计分配/次: 现实现 %.0f B, 旧写法 %.0f B", cur, ref)
	require.Less(t, cur, ref*0.75, "现实现的累计分配须明显低于旧写法")

	// 流式编码未破坏结构：附件 part（头块按字母序写，以空行结束）的正文可解回原字节。
	h := bytes.Index(msg, []byte("Content-Disposition: attachment;"))
	require.Positive(t, h)
	start := h + bytes.Index(msg[h:], []byte("\r\n\r\n")) + 4
	end := bytes.Index(msg[start:], []byte("\r\n--"))
	require.Positive(t, end)
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(msg[start:start+end]), "\r\n", ""))
	require.NoError(t, err)
	require.Equal(t, att, decoded)
}

// allocBytesPerCall 返回 fn 单次调用的平均累计分配字节（TotalAlloc 差分；先 GC 清场）。
func allocBytesPerCall(runs int, fn func()) float64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// TestFetchAttachment_RejectsUnsafeURL — bl_download_url 取自事件载荷：只接受 http/https 且主机为
// 域名或非链路本地地址；拒绝 file 等其他 scheme、链路本地地址（云元数据服务）、未指定地址与带 userinfo 的 URL。
// 拒绝发生在发请求之前，错误只留类别、不含 URL。
func TestFetchAttachment_RejectsUnsafeURL(t *testing.T) {
	for _, raw := range []string{
		"file:///etc/passwd",
		"ftp://files.example.com/bl.pdf",
		"javascript:alert(1)",
		"/bl.pdf?sig=x",
		"http://169.254.169.254/latest/meta-data/iam/security-credentials/",
		"http://[fe80::1]/bl.pdf",
		"http://[::ffff:169.254.169.254]/bl.pdf",
		"http://0.0.0.0/bl.pdf",
		"http://224.0.0.1/bl.pdf",
		"http://app:SECRET_PW@files.example.com/bl.pdf",
		"http:///bl.pdf",
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := FetchAttachment(context.Background(), raw)
			require.Error(t, err)
			require.Equal(t, "attachment: invalid url", err.Error())
		})
	}
}

// TestFetchAttachment_RedirectNotFollowed — 不跟随重定向：签名查询串不得被带到第三方主机，
// 主机校验也不得被「合法主机 → 内网地址」的重定向绕过；3xx 按 download_failed 口径只留状态码。
func TestFetchAttachment_RedirectNotFollowed(t *testing.T) {
	var targetHits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte("internal"))
	}))
	defer target.Close()

	var redirectedTo atomic.Value
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedTo.Store(r.URL.RawQuery)
		http.Redirect(w, r, target.URL+"/bl.pdf?X-Amz-Signature=supersecret", http.StatusFound)
	}))
	defer origin.Close()

	_, err := FetchAttachment(context.Background(), origin.URL+"/bl.pdf?X-Amz-Signature=supersecret")
	require.Error(t, err)
	require.Contains(t, err.Error(), "302")
	require.NotContains(t, err.Error(), "supersecret")
	require.Zero(t, targetHits.Load(), "不得跟随重定向")
	q, _ := redirectedTo.Load().(string)
	require.Equal(t, "X-Amz-Signature=supersecret", q, "首跳请求照常携带预签名查询串")
}

func TestFetchAttachment_HostnameResolutionSafety(t *testing.T) {
	t.Run("rejects_link_local_resolution_before_dial", func(t *testing.T) {
		origLookup, origDial := attachmentLookupIPAddr, attachmentDialAddress
		t.Cleanup(func() { attachmentLookupIPAddr, attachmentDialAddress = origLookup, origDial })
		var dials atomic.Int64
		attachmentLookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
		}
		attachmentDialAddress = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("unexpected dial")
		}

		_, err := FetchAttachment(context.Background(), "http://metadata.test/latest/meta-data/")
		require.Error(t, err)
		require.Zero(t, dials.Load(), "危险解析结果必须在任何拨号前拒绝")
	})

	t.Run("dials_the_validated_ip_without_second_resolution", func(t *testing.T) {
		origLookup, origDial := attachmentLookupIPAddr, attachmentDialAddress
		t.Cleanup(func() { attachmentLookupIPAddr, attachmentDialAddress = origLookup, origDial })
		var lookupHost, dialAddress string
		attachmentLookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
			lookupHost = host
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}
		attachmentDialAddress = func(_ context.Context, _, address string) (net.Conn, error) {
			dialAddress = address
			return nil, errors.New("stop after validated dial")
		}

		_, err := FetchAttachment(context.Background(), "http://files.test:9000/bl.pdf?sig=x")
		require.Error(t, err)
		require.Equal(t, "files.test", lookupHost)
		require.Equal(t, "127.0.0.1:9000", dialAddress, "传输层须直接连接已校验 IP，不能再次解析域名")
	})

	t.Run("proxy_cannot_bypass_address_validation", func(t *testing.T) {
		require.Nil(t, attachmentTransport.Proxy)
	})
}

func TestSMTPMailer_ContextCancellationInterruptsSession(t *testing.T) {
	greeting := make(chan struct{})
	host, port := listen(t, func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		writeLine(conn, "220 fake ESMTP ready\r\n")
		close(greeting)
		r := bufio.NewReader(conn)
		_, _ = r.ReadString('\n')
		_, _ = r.ReadString('\n') // 不应答 EHLO；只有取消并关闭客户端连接才能解除阻塞。
	})
	m := NewSMTPMailer(SMTPConfig{Host: host, Port: port, From: "noreply@ceramic.test"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Send(ctx, Mail{To: "a@example.com", Subject: "s", Body: "b"}) }()

	select {
	case <-greeting:
	case <-time.After(5 * time.Second):
		t.Fatal("SMTP 会话未开始")
	}
	cancel()
	select {
	case err := <-done:
		require.Error(t, err, "ctx 取消须中断阻塞的 SMTP 会话")
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消后 SMTP 会话仍阻塞")
	}
}
