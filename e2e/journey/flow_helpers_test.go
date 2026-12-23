package journey

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 订单/券链路共享 helper。

func timeNowMinus5m() time.Time { return time.Now().Add(-5 * time.Minute) }

// ratOf 十进制字符串 → big.Rat（精确，禁 float64，GC26）。
func ratOf(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic("非合法十进制: " + s)
	}
	return r
}

// roundRat2 精确十进制 half-up 四舍五入到分，返回两位小数串。
func roundRat2(r *big.Rat) string {
	scaled := new(big.Rat).Mul(r, big.NewRat(100, 1))
	shifted := new(big.Rat).Add(scaled, big.NewRat(1, 2))
	cents := new(big.Int).Quo(shifted.Num(), shifted.Denom()).Int64()
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}

// render2 把「恰为两位小数」的 big.Rat 渲染为 N.NN 串（独立计算预期值用）。
func render2(r *big.Rat) string {
	cents := new(big.Int).Mul(r.Num(), big.NewInt(100))
	cents.Quo(cents, r.Denom())
	c := cents.Int64()
	return fmt.Sprintf("%d.%02d", c/100, c%100)
}

// issueCouponTo 建券模板（admin）并定向发放给指定客户，返回 coupon_instance_id。
// categoryScope 为适用品类（L1 code）；discountRate 为减免比例（如 "0.5"）。
func issueCouponTo(t *testing.T, s *orderSetup, cust *testkit.Actor, discountRate string, categoryScope []string) string {
	t.Helper()
	ctx, admin := s.ctx, s.admin
	now := time.Now().UTC()
	tplBody, _ := json.Marshal(map[string]any{
		"name":           "e2e-tpl-" + s.f.ClientMsgID(),
		"discount_rate":  discountRate,
		"category_scope": categoryScope,
		"valid_from":     now.Add(-1 * time.Hour).Format(time.RFC3339),
		"valid_to":       now.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope":   "all_customer",
	})
	tplResp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: tplBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("创建券模板: %v", err)
	}
	testkit.ExpectStatus(t, tplResp, http.StatusOK)
	var tpl struct {
		ID string `json:"id"`
	}
	testkit.DecodeJSON(t, tplResp, &tpl)
	if tpl.ID == "" {
		t.Fatalf("券模板响应缺 id")
	}
	issueBody, _ := json.Marshal(map[string]any{
		"template_id":  tpl.ID,
		"customer_ids": []string{cust.UserID},
	})
	issueResp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: issueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("发券: %v", err)
	}
	testkit.ExpectStatus(t, issueResp, http.StatusOK)
	var issued struct {
		IssuedCount int      `json:"issued_count"`
		CouponIDs   []string `json:"coupon_ids"`
	}
	testkit.DecodeJSON(t, issueResp, &issued)
	if issued.IssuedCount != 1 || len(issued.CouponIDs) != 1 {
		t.Fatalf("发券应 1 张: count=%d ids=%v", issued.IssuedCount, issued.CouponIDs)
	}
	return issued.CouponIDs[0]
}