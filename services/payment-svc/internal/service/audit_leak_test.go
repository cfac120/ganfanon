package service

import (
	"fmt"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLogs_NoSensitiveFields 全路径（创建 → 确认成功 → 退款）后扫描 observer：
// 任何日志条目不得含 pay_token 明文、HMAC 密钥或密钥字段名（GC46 禁入日志字段）。
func TestLogs_NoSensitiveFields(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	st := newFakeStore()
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))

	_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	rec, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-1")
	require.NoError(t, err)
	require.NotNil(t, rec)
	_, err = s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	_, err = s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.NoError(t, err)

	// 验签 token 是敏感值：取库内行现算，确认它不出现在任何日志里。
	token, err := derivePayToken(rec, testHMACKey)
	require.NoError(t, err)

	for _, e := range recorded.All() {
		text := e.Message + " " + fmt.Sprint(e.Context)
		assert.NotContains(t, text, token, "pay_token 明文禁入日志")
		assert.NotContains(t, text, string(testHMACKey), "HMAC 密钥禁入日志")
		assert.NotContains(t, text, "PAYMENT_HMAC_KEY")
		assert.NotContains(t, text, "authorization")
	}
}
