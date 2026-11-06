package service

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testHMACKey 32 字节固定测试密钥（PAY2：len ≥ 32，原始字节直接用）。
var testHMACKey = []byte("0123456789abcdef0123456789abcdef")

// TestToken_DeriveVector — 固定输入 + 固定密钥 → 固定 64 字符小写 hex（python3 hmac 算出的向量）：
// 签名串 = {payment_no}|{amount 两位小数}|{expire_at UTC 2006-01-02T15:04:05.000Z}（PAY2）。
func TestToken_DeriveVector(t *testing.T) {
	expire := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rec := &model.Transaction{PaymentNo: "PAY2026110400000000001", Amount: "100.00", ExpireAt: expire}

	token, err := derivePayToken(rec, testHMACKey)
	require.NoError(t, err)
	assert.Equal(t, "e98027cee2d423fb010d2fcc8140170f3289ef6a1409d721c7037043e0f99a72", token)
	assert.Len(t, token, 64)
	assert.Equal(t, strings.ToLower(token), token)
}

// TestToken_DeriveAmountNormalized — 金额段一律取库内回读值的两位小数规范串：
// "1000" 与 "1000.00" 产出同一 token（PAY2 登记口径）。
func TestToken_DeriveAmountNormalized(t *testing.T) {
	expire := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := &model.Transaction{PaymentNo: "PAY2026110400000000001", Amount: "1000", ExpireAt: expire}
	b := &model.Transaction{PaymentNo: "PAY2026110400000000001", Amount: "1000.00", ExpireAt: expire}

	ta, err := derivePayToken(a, testHMACKey)
	require.NoError(t, err)
	tb, err := derivePayToken(b, testHMACKey)
	require.NoError(t, err)
	assert.Equal(t, ta, tb)
	assert.Equal(t, "53faadd57e9e50f467e4cb01d455e6c8ba5c0646fe1f708236e504fe8ab220c2", ta)
}

// TestToken_Verify — 校验用 hmac.Equal：合法 token 通过；金额 / 过期时刻被篡改 / 异密钥 → 拒绝。
func TestToken_Verify(t *testing.T) {
	expire := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rec := &model.Transaction{PaymentNo: "PAY2026110400000000001", Amount: "100.00", ExpireAt: expire}
	token, err := derivePayToken(rec, testHMACKey)
	require.NoError(t, err)

	assert.True(t, verifyPayToken(token, rec, testHMACKey))

	tamperedAmount := *rec
	tamperedAmount.Amount = "100.01"
	assert.False(t, verifyPayToken(token, &tamperedAmount, testHMACKey))

	tamperedExpire := *rec
	tamperedExpire.ExpireAt = expire.Add(time.Millisecond)
	assert.False(t, verifyPayToken(token, &tamperedExpire, testHMACKey))

	assert.False(t, verifyPayToken(token, rec, []byte("99999999999999999999999999999999")))
	assert.False(t, verifyPayToken("deadbeef", rec, testHMACKey))
}

// TestToken_NewPaymentNo — PAY + yyyyMMdd + 10 位 [0-9A-Z] 随机段，共 21 字符（PAY1）。
func TestToken_NewPaymentNo(t *testing.T) {
	now := time.Date(2026, 11, 4, 10, 30, 0, 0, time.UTC)
	fixed := bytes.Repeat([]byte{0}, 10)
	no, err := newPaymentNo(now, bytes.NewReader(fixed))
	require.NoError(t, err)
	assert.Equal(t, "PAY20261104", no[:11])
	assert.Len(t, no, 21)
	for _, c := range no[11:] {
		assert.Contains(t, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ", string(c))
	}

	// 随机段来自注入 reader 的确定性映射：byte % 36 → 字符集下标
	by := bytes.Repeat([]byte{0, 1, 35}, 4)[:10]
	no2, err := newPaymentNo(now, bytes.NewReader(by))
	require.NoError(t, err)
	assert.Equal(t, "01Z01Z01Z0", no2[11:21])
}

// TestToken_NewTradeNo — TRD- + uuid，固定 40 字符（PAY1）。
func TestToken_NewTradeNo(t *testing.T) {
	no := newTradeNo()
	assert.True(t, strings.HasPrefix(no, "TRD-"))
	assert.Len(t, no, 40)
}
