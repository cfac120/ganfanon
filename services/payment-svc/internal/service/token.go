package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"

	"github.com/google/uuid"
)

// payTokenTimeLayout 是 HMAC 签名串中 expire_at 段的固定格式（PAY2：UTC 毫秒精度）。
const payTokenTimeLayout = "2006-01-02T15:04:05.000Z"

// paymentNoCharset 是 payment_no 随机段字符集 [0-9A-Z]（PAY1）。
const paymentNoCharset = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// payTokenPayload 构造签名串 {payment_no}|{amount}|{expire_at}（PAY2 唯一登记处）：
// amount 段取库内回读值并渲染两位小数（"1000" → "1000.00"），
// expire_at 段按 UTC 毫秒格式化——两侧取值源不一致会导致合法 token 验签失败。
func payTokenPayload(record *model.Transaction) (string, error) {
	r, err := parseAmount(record.Amount)
	if err != nil {
		return "", fmt.Errorf("payment: token payload amount: %w", err)
	}
	amount, err := formatAmount2(r)
	if err != nil {
		return "", fmt.Errorf("payment: token payload amount: %w", err)
	}
	return record.PaymentNo + "|" + amount + "|" + record.ExpireAt.UTC().Format(payTokenTimeLayout), nil
}

// signPayToken 以 PAYMENT_HMAC_KEY 对签名串计算 HMAC-SHA256 摘要（32B）。
// 密钥 = env 原始字符串的字节（≥32B），不作 base64 解码（PAY2）。
// 下发路径再编码 hex，验签路径直接比对摘要，避免把刚编码的 hex 又解码回字节（GR101）。
func signPayToken(record *model.Transaction, key []byte) ([]byte, error) {
	payload, err := payTokenPayload(record)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	if _, err := mac.Write([]byte(payload)); err != nil {
		return nil, fmt.Errorf("payment: token hmac write: %w", err)
	}
	return mac.Sum(nil), nil
}

// derivePayToken 把签名串的 HMAC-SHA256 摘要编码为 64 字符小写 hex（PAY2）。
func derivePayToken(record *model.Transaction, key []byte) (string, error) {
	sum, err := signPayToken(record, key)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

// verifyPayToken 对提交值重算比对，经 hmac.Equal 常量时间比较（PAY6）。
// 格式不符（非 64 位 hex）直接判为验签失败，不误报成入参校验。
func verifyPayToken(token string, record *model.Transaction, key []byte) bool {
	wantBytes, err := signPayToken(record, key)
	if err != nil {
		return false
	}
	gotBytes, err := hex.DecodeString(token)
	if err != nil {
		return false
	}
	return hmac.Equal(gotBytes, wantBytes)
}

// newPaymentNo 生成 PAY + yyyyMMdd + 10 位 [0-9A-Z] 随机段，共 21 字符（PAY1）。
// 随机源注入（crypto/rand 为生产缺省）。字符映射取拒绝采样：直接 `b%36` 会因
// 256%36=4 使前 4 个字符概率 8/256、其余 7/256；拒绝 ≥ 252（=36×7）的尾段后均匀。
func newPaymentNo(now time.Time, r io.Reader) (string, error) {
	seg := make([]byte, 0, 10)
	buf := make([]byte, 10)
	for len(seg) < cap(seg) {
		n := cap(seg) - len(seg)
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return "", fmt.Errorf("payment: generate payment_no: %w", err)
		}
		for _, b := range buf[:n] {
			if int(b) >= 252 {
				continue // 拒绝采样：保证 36 个字符等概率
			}
			seg = append(seg, paymentNoCharset[int(b)%len(paymentNoCharset)])
		}
	}
	return "PAY" + now.UTC().Format("20060102") + string(seg), nil
}

// newTradeNo 生成模拟第三方交易号 TRD- + uuid，固定 40 字符（PAY1）。
func newTradeNo() string {
	return "TRD-" + uuid.NewString()
}
