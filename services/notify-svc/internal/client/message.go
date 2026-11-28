package client

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
)

const (
	base64LineLen = 76 // RFC 2045 行宽
	// base64InPerLine 是恰好编成 base64LineLen 字符的输入字节数（57 字节 → 76 字符）。
	base64InPerLine = base64LineLen / 4 * 3
)

// buildMessage 组装 RFC 5322 头 + 正文；有附件时为 multipart/mixed（N19）。
// 全程只写同一个缓冲：multipart 不经中间缓冲再整体拷贝，附件的 base64 以定长块流式写入 part——
// 此前每个附件要产生约 6 倍 base64 体积的累计分配（上限 32MB 的附件单封即 273MB，超过进程内存限额）。
func buildMessage(from string, m Mail) ([]byte, error) {
	var buf bytes.Buffer
	writeHeaders(&buf, [][2]string{
		{"From", from},
		{"To", m.To},
		{"Subject", m.Subject},
		{"MIME-Version", "1.0"},
	})

	if m.Attachment == nil {
		writeHeaders(&buf, [][2]string{
			{"Content-Type", `text/plain; charset="utf-8"`},
			{"Content-Transfer-Encoding", "8bit"},
		})
		buf.WriteString("\r\n")
		buf.WriteString(m.Body)
		buf.WriteString("\r\n")
		return buf.Bytes(), nil
	}

	mw := multipart.NewWriter(&buf)
	writeHeaders(&buf, [][2]string{
		{"Content-Type", "multipart/mixed; boundary=" + mw.Boundary()},
	})
	buf.WriteString("\r\n")

	textPart := textproto.MIMEHeader{}
	textPart.Set("Content-Type", `text/plain; charset="utf-8"`)
	textPart.Set("Content-Transfer-Encoding", "8bit")
	pw, err := mw.CreatePart(textPart)
	if err != nil {
		return nil, fmt.Errorf("smtp: text part: %w", err)
	}
	if _, err := io.WriteString(pw, m.Body); err != nil {
		return nil, fmt.Errorf("smtp: write text part: %w", err)
	}
	if _, err := pw.Write([]byte("\r\n")); err != nil {
		return nil, fmt.Errorf("smtp: write text part: %w", err)
	}

	att := m.Attachment
	ct := att.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	attPart := textproto.MIMEHeader{}
	attPart.Set("Content-Type", mime.FormatMediaType(ct, map[string]string{"name": att.Filename}))
	attPart.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": att.Filename}))
	attPart.Set("Content-Transfer-Encoding", "base64")
	aw, err := mw.CreatePart(attPart)
	if err != nil {
		return nil, fmt.Errorf("smtp: attachment part: %w", err)
	}
	if err := writeBase64Lines(aw, att.Data); err != nil {
		return nil, fmt.Errorf("smtp: write attachment: %w", err)
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("smtp: close multipart: %w", err)
	}
	return buf.Bytes(), nil
}

// writeHeaders 按固定顺序写头（map 遍历顺序不定，会让邮件字节不可复现）。
func writeHeaders(buf *bytes.Buffer, pairs [][2]string) {
	for _, p := range pairs {
		buf.WriteString(p[0])
		buf.WriteString(": ")
		buf.WriteString(p[1])
		buf.WriteString("\r\n")
	}
}

// writeBase64Lines 把 data 以 base64（RFC 2045 的 76 字符行宽、CRLF 折行，末行同样以 CRLF 结束）
// 流式写入 w：按 base64InPerLine 字节一块编码进定长缓冲、攒满一批再写，不产生与附件同量级的中间副本。
func writeBase64Lines(w io.Writer, data []byte) error {
	const linesPerWrite = 72
	var block [linesPerWrite * (base64LineLen + 2)]byte
	for len(data) > 0 {
		n := 0
		for n < len(block) && len(data) > 0 {
			c := min(len(data), base64InPerLine)
			base64.StdEncoding.Encode(block[n:n+base64.StdEncoding.EncodedLen(c)], data[:c])
			n += base64.StdEncoding.EncodedLen(c)
			block[n], block[n+1] = '\r', '\n'
			n += 2
			data = data[c:]
		}
		if _, err := w.Write(block[:n]); err != nil {
			return err
		}
	}
	return nil
}
