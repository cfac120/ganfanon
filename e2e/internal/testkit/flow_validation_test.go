package testkit

import (
	"strings"
	"testing"
)

func TestDecodeCreateOrder_ValidatesExpireAtUTC(t *testing.T) {
	base := `{"order":{"order_id":"o1","total_amount":"10.00","coupon_amount":"0.00"},"payment_no":"P1","pay_token":"in-memory-only","expire_at":%s}`
	if _, err := DecodeCreateOrder(&RawResponse{Body: []byte(strings.Replace(base, "%s", `"2026-12-23T01:02:03Z"`, 1))}); err != nil {
		t.Fatalf("合法 UTC expire_at 应通过: %v", err)
	}
	if _, err := DecodeCreateOrder(&RawResponse{Body: []byte(strings.Replace(base, "%s", `"2026-12-23T01:02:03+08:00"`, 1))}); err == nil {
		t.Fatalf("非 UTC expire_at 必须报错")
	}
}

func TestOrderFlowMatchesPaymentCredentials(t *testing.T) {
	of := &OrderFlow{PaymentNo: "P1", ExpireAt: "2026-12-23T01:02:03Z", payToken: "pt"}
	if !of.MatchesPaymentCredentials("P1", "pt", of.ExpireAt) {
		t.Fatalf("相同支付凭据应匹配")
	}
	if of.MatchesPaymentCredentials("P1", "other", of.ExpireAt) || of.MatchesPaymentCredentials("P1", "pt", "other") {
		t.Fatalf("不同 pay_token/expire_at 不得匹配")
	}
}

func TestFindNotificationByRef(t *testing.T) {
	ref := "r1"
	items := []InboxItem{{ID: "a", Type: "#26", RefID: &ref}, {ID: "b", Type: "#30", RefID: &ref}}
	if got := FindNotificationByRef(items, "#30", ref); got == nil || got.ID != "b" {
		t.Fatalf("应按 type+ref_id 定位，got %+v", got)
	}
	if got := FindNotificationByRef(items, "#26", "other"); got != nil {
		t.Fatalf("不匹配 ref_id 不应返回")
	}
}
