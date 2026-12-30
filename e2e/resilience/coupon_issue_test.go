package resilience

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 5 类：同券模板并发发放不超配额（PR14 配额 FOR UPDATE，GC32-42）。
// quota=3，6 个并发发放（各 1 张）→ 最终实例数恰 3、各响应 issued_count 之和恰 3；
// 配额耗尽的发放返回 issued_count=0（200，非错误）。齐射留 product-svc span 重叠证据。

func TestResilience_CouponIssueQuota(t *testing.T) {
	s := newSetup(t)
	ctx, obs := s.ctx, s.obs
	sales := s.sales(t, "rss5")
	cust := s.customer(t, "rso5", sales.EmployeeNo)
	admin := s.admin

	const quota = 3
	now := time.Now().UTC()
	tplBody, _ := json.Marshal(map[string]any{
		"name": "e2e-rs-quota-" + s.f.ClientMsgID(), "discount_rate": "0.5",
		"category_scope": []string{"bone-china"},
		"valid_from":     now.Add(-time.Hour).Format(time.RFC3339),
		"valid_to":       now.Add(24 * time.Hour).Format(time.RFC3339),
		"target_scope":   "all_customer", "quota": quota,
	})
	tplResp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: tplBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("建券模板: %v", err)
	}
	testkit.ExpectStatus(t, tplResp, http.StatusOK)
	var tpl struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(tplResp.Body, &tpl); err != nil || tpl.ID == "" {
		t.Fatalf("模板响应缺 id: %v", err)
	}

	issueBody, _ := json.Marshal(map[string]any{"template_id": tpl.ID, "customer_ids": []string{cust.UserID}})
	const n = 6
	results := s.fireSalvo(t, admin, "并发发券", tpl.ID, "product-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		return admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: issueBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: tpl.ID,
		})
	})
	var totalIssued int
	for i, r := range results {
		testkit.ExpectStatus(t, r, http.StatusOK)
		var out struct {
			IssuedCount int      `json:"issued_count"`
			CouponIDs   []string `json:"coupon_ids"`
		}
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("齐射[%d] 解码发放: %v", i, err)
		}
		if out.IssuedCount != len(out.CouponIDs) {
			t.Fatalf("齐射[%d] issued_count 与 coupon_ids 不符: %d/%d", i, out.IssuedCount, len(out.CouponIDs))
		}
		totalIssued += out.IssuedCount
	}
	if totalIssued != quota {
		t.Fatalf("并发发放总数应恰等于配额 %d，得 %d", quota, totalIssued)
	}
	count, err := obs.CouponInstanceCountByTemplate(ctx, tpl.ID)
	if err != nil {
		t.Fatalf("统计模板实例: %v", err)
	}
	if count != quota {
		t.Fatalf("落库实例数应恰 %d（不超配额），得 %d", quota, count)
	}
}
