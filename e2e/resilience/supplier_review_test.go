package resilience

import (
	"context"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 4 类：同供应商并发 approve/reject（U20，GC32-45 审核并发双防线）。
// 只一个合法结果（pending_review → active 或 disabled，其余 409），审核完成事件仅一次。
// 齐射留 user-svc span 重叠证据；终态经只读观察账号查 users.status 与 user outbox。

func TestResilience_SupplierReviewRace(t *testing.T) {
	s := newSetup(t)
	ctx, obs := s.ctx, s.obs
	sup, err := testkit.RegisterPendingSupplier(ctx, s.kit, s.f, "rssup4", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("注册待审供应商: %v", err)
	}
	admin := s.admin

	const n = 6
	results := s.fireSalvo(t, admin, "并发审核供应商", sup.UserID, "user-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		if i%2 == 0 {
			return admin.Do(ctx, testkit.RequestSpec{
				Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/approve", BusinessID: sup.UserID,
			})
		}
		return admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/reject",
			Body:   []byte(`{"reason":"e2e concurrent reject"}`),
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup.UserID,
		})
	})

	// 恰一个 204（合法迁移），其余 409（仅 pending_review 可审核）。
	var ok204, conflict409 int
	for i, r := range results {
		switch r.Status {
		case http.StatusNoContent:
			ok204++
		case http.StatusConflict:
			// 纪律 4：错误体必查 HTTP 状态 / code / trace_id / details 排他边界（40900 恒三字段）。
			testkit.ExpectError(t, r, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
			conflict409++
		default:
			t.Fatalf("齐射[%d] 非预期状态 %d: %s", i, r.Status, testkit.TruncateBody(r.Body))
		}
	}
	if ok204 != 1 || conflict409 != n-1 {
		t.Fatalf("应恰 1 个 204 + %d 个 409: 204=%d 409=%d", n-1, ok204, conflict409)
	}
	// 终态：active（approve 胜）或 disabled（reject 胜），不得仍 pending_review。
	status, err := obs.UserStatusByID(ctx, sup.UserID)
	if err != nil {
		t.Fatalf("查供应商终态: %v", err)
	}
	if status != "active" && status != "disabled" {
		t.Fatalf("审核后终态应 active/disabled, got %q", status)
	}
	// 审核完成事件仅一次（user outbox UserSupplierReviewCompleted）。
	events, err := obs.OutboxEventsByTypeIn(ctx, "user", sup.UserID, "UserSupplierReviewCompleted")
	if err != nil {
		t.Fatalf("查审核事件: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("UserSupplierReviewCompleted 应恰 1 次，得 %d", len(events))
	}
}
