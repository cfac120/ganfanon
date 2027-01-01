package observability

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestObservability_OBS002Business4xx 是 03 阶段 10 OBS-002 的不中断服务部分：
// 业务 4xx 不计成系统 5xx（按服务/method/路由模板 path/status 的 _count 差值隔离断言），
// 以及 GC32-36 媒体上传拒绝指标（大小超限 / MIME 不符两类 reason 各 +1，并验 DeleteObject 与拒绝入库）。
// 上游失败 502/504 关联、停 Jaeger、停 ES 三支归 ./disruptive（TestObservability_DisruptiveBlocked 登记）。
func TestObservability_OBS002Business4xx(t *testing.T) {
	s := newSetup(t)
	ctx, kit := s.ctx, s.kit

	t.Run("business_4xx_not_5xx", func(t *testing.T) {
		// 已知业务 4xx 批（ORD-004/ORD-005 口径）：2× 价格复核失败 409/40002 + 2× 起订量不足 400/40003。
		// 各携新幂等键；断言无订单副作用（键未消耗、无订单/支付行）。
		moqPf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
			Category: "bone-china", Pattern: "ob-moq-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "11in", BasePrice: "25.00", Moq: 60}},
		})
		if err != nil {
			t.Fatalf("建 MOQ 产品: %v", err)
		}
		if err := testkit.SetProductStatus(ctx, kit, s.admin, moqPf.ProductID, "on_sale"); err != nil {
			t.Fatalf("上架 MOQ 产品: %v", err)
		}
		type req4xx struct {
			items  []testkit.OrderItemInput
			status int
			code   int
		}
		badPrice := s.itemsFor(t, s.product, s.customer.RegionID, 1, 1)
		badPrice[0].SnapshotPrice = "0.01"
		moqPrice, err := testkit.RoundPrice2("25.00", s.region[s.customer.RegionID], s.quality[1])
		if err != nil {
			t.Fatalf("重算 MOQ 价: %v", err)
		}
		batch := []req4xx{
			{badPrice, http.StatusConflict, 40002},
			{badPrice, http.StatusConflict, 40002},
			{[]testkit.OrderItemInput{{SkuID: moqPf.Skus[0].SKUID, Qty: 1, SnapshotPrice: moqPrice}}, http.StatusBadRequest, 40003},
			{[]testkit.OrderItemInput{{SkuID: moqPf.Skus[0].SKUID, Qty: 1, SnapshotPrice: moqPrice}}, http.StatusBadRequest, 40003},
		}
		// 动作前基线：order-svc 与 gateway 两服务的 POST /api/v1/orders 各 status 系列。
		// 串行套件（-p=1、无 t.Parallel）保证断言窗口内无并行流量混入本批系列。
		instances := []string{"order-svc:8083", "gateway:8080"}
		before := map[string]float64{}
		for _, inst := range instances {
			for _, status := range []string{"400", "409"} {
				q := httpCountQuery(inst, http.MethodPost, "/api/v1/orders", status)
				v, err := promSeriesValue(ctx, kit, q)
				if err != nil {
					t.Fatalf("读基线 %s: %v", q, err)
				}
				before[q] = v
			}
		}
		fiveXXQuery := map[string]string{}
		for _, inst := range instances {
			q := fmt.Sprintf(`http_request_duration_seconds_count{instance=%q,method="POST",path="/api/v1/orders",status=~"5.."}`, inst)
			v, err := promSeriesValue(ctx, kit, q)
			if err != nil {
				t.Fatalf("读 5xx 基线: %v", err)
			}
			fiveXXQuery[inst] = q
			before[q] = v
		}

		// 齐发本批（串行发即可——断言的是计数隔离，不是竞态）。
		keys := make([]string, 0, len(batch))
		for i, b := range batch {
			key := s.f.IdempotencyKey()
			keys = append(keys, key)
			resp, err := testkit.CreateOrderRaw(ctx, s.customer, b.items, nil, nil, "e2e obs 4xx "+kit.RunID, key)
			if err != nil {
				t.Fatalf("4xx 批[%d]: %v", i, err)
			}
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: b.status, Code: b.code})
		}
		// 无订单副作用（落库前阻断，幂等键未消耗）。
		for _, key := range keys {
			got, err := s.obs.OrderSideEffectsByIdempotencyKey(ctx, key)
			if err != nil {
				t.Fatalf("查副作用: %v", err)
			}
			if got.Orders != 0 || got.PaymentLedgers != 0 || got.PaymentTransactions != 0 {
				t.Fatalf("业务 4xx 不得产生订单/支付副作用: %+v", got)
			}
		}

		// 4xx 系列增量 == 本轮请求数（等 scrape 收敛）；不得以全局限额或其他路由计数代替。
		isolation := map[string]any{}
		for _, inst := range instances {
			q409 := httpCountQuery(inst, http.MethodPost, "/api/v1/orders", "409")
			q400 := httpCountQuery(inst, http.MethodPost, "/api/v1/orders", "400")
			d409 := s.waitPromDelta(t, inst+" 409 计数", q409, before[q409], 2)
			d400 := s.waitPromDelta(t, inst+" 400 计数", q400, before[q400], 2)
			if d409 != 2 || d400 != 2 {
				t.Fatalf("%s 4xx 增量须恰为本批请求数（409=2, 400=2）, got 409=%g 400=%g", inst, d409, d400)
			}
			isolation[inst] = map[string]any{
				"before_409": before[q409], "after_409": before[q409] + d409, "delta_409": d409,
				"before_400": before[q400], "after_400": before[q400] + d400, "delta_400": d400,
			}
		}
		// 相同服务/方法/路由的 5xx 系列差值为 0（业务 4xx 不计成系统 5xx）。
		for _, inst := range instances {
			q := fiveXXQuery[inst]
			after, err := promSeriesValue(ctx, kit, q)
			if err != nil {
				t.Fatalf("读 5xx 终值: %v", err)
			}
			delta := after - before[q]
			if delta != 0 {
				t.Fatalf("%s 的 POST /api/v1/orders 5xx 系列差值须 0, got %g", inst, delta)
			}
			isolation[inst].(map[string]any)["before_5xx"] = before[q]
			isolation[inst].(map[string]any)["after_5xx"] = after
			isolation[inst].(map[string]any)["delta_5xx"] = delta
		}

		// L19 负向 result 是登记值（不只 HTTP）：readonly_reject 审计按本批 trace 检索。
		// 重发一条同型请求取 trace（上批未留 resp；此条计入后差值已断言完毕，另起窗口不混入）。
		negResp, err := testkit.CreateOrderRaw(ctx, s.customer, badPrice, nil, nil, "e2e obs neg audit "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("负向审计探针: %v", err)
		}
		testkit.ExpectError(t, negResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40002})
		for _, want := range []struct{ result, action string }{
			{"price_mismatch", "readonly_reject"},
		} {
			docs, err := kit.WaitAuditLog(ctx, "L19 负向 "+want.result, negResp.RequestTraceID, map[string]string{
				"trace_id": negResp.RequestTraceID, "service": "order-svc", "action": want.action, "result": want.result,
			}, s.since, 1, testkit.AsyncConvergeBudget)
			if err != nil {
				t.Fatalf("L19 负向审计: %v", err)
			}
			if err := testkit.CheckAuditL17(docs); err != nil {
				t.Fatal(err)
			}
			// L20 ②：落库前拒绝无订单实体，resource 取固定占位 -。
			expectAuditField(t, docs[0], "resource", "-")
			if err := saveL18Retrieval(kit, "order-svc", want.action, map[string]string{
				"trace_id": negResp.RequestTraceID, "result": want.result,
			}, want.result); err != nil {
				t.Fatalf("登记 L18: %v", err)
			}
		}
		// moq_not_met 同法（另起探针）。
		moqResp, err := testkit.CreateOrderRaw(ctx, s.customer,
			[]testkit.OrderItemInput{{SkuID: moqPf.Skus[0].SKUID, Qty: 1, SnapshotPrice: moqPrice}},
			nil, nil, "e2e obs moq audit "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("MOQ 审计探针: %v", err)
		}
		testkit.ExpectError(t, moqResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40003})
		docs, err := kit.WaitAuditLog(ctx, "L19 负向 moq_not_met", moqResp.RequestTraceID, map[string]string{
			"trace_id": moqResp.RequestTraceID, "service": "order-svc", "action": "readonly_reject", "result": "moq_not_met",
		}, s.since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("MOQ 负向审计: %v", err)
		}
		expectAuditField(t, docs[0], "resource", "-")
		if err := saveL18Retrieval(kit, "order-svc", "readonly_reject", map[string]string{
			"trace_id": moqResp.RequestTraceID, "result": "moq_not_met",
		}, "moq_not_met"); err != nil {
			t.Fatalf("登记 L18: %v", err)
		}
		if err := kit.SaveState(testkit.StateCurrent, "obs002_4xx_isolation", kit.RunID, map[string]any{
			"instances": isolation, "negative_results": []string{"price_mismatch", "moq_not_met"},
		}); err != nil {
			t.Fatalf("写隔离证据: %v", err)
		}
	})

	t.Run("media_upload_rejected_metrics", func(t *testing.T) {
		// GC32-36：大小超限与 MIME 不符两类直传回流拒绝，upload_rejected_total 对应 reason 各 +1，
		// 并同时验证 DeleteObject 与拒绝入库——不得只查指标预初始化或 HTTP 拒绝结果。
		//
		// reason 口径（2026-12-31 计划所有者裁决）：黑盒「MIME 不符」= B.1 资产 mime-mismatch.jpg
		//（声明 image/jpeg 但内容非图片字节）——声明 MIME 在白名单内、内容解码失败，实现落
		// reason=decode_failed（service.go deriveMedia：mimeAllowed 通过 → generateCardWebP 解码失败）。
		// reason=mime_mismatch（对象存储 Content-Type 在白名单外）黑盒不可构造：预签名只放行三类
		// 图片 MIME 且签名绑定 Content-Type（换类型直传 403）；该分支拒绝行为由同 commit 集成
		// TestMedia_MIMEMismatchRejected（SDK 直写覆盖注入）承接，其指标增量无测试断言一事记入台账。
		base, err := testkit.ReadAsset(kit, "gallery-ok-1.jpg")
		if err != nil {
			t.Fatalf("读基图: %v", err)
		}
		oversize, err := testkit.OversizeJPEG(base)
		if err != nil {
			t.Fatalf("派生超限资产: %v", err)
		}
		mimeBad, err := testkit.ReadAsset(kit, "mime-mismatch.jpg")
		if err != nil {
			t.Fatalf("读 MIME 负向资产: %v", err)
		}
		for _, tc := range []struct {
			name, reason string
			data         []byte
		}{
			{"size_exceeded", "size_exceeded", oversize},
			{"mime_mismatch", "decode_failed", mimeBad},
		} {
			t.Run(tc.name, func(t *testing.T) {
				query := fmt.Sprintf(`upload_rejected_total{instance="product-svc:8082",reason=%q}`, tc.reason)
				before, err := promSeriesValue(ctx, kit, query)
				if err != nil {
					t.Fatalf("读拒绝指标基线: %v", err)
				}
				pr, err := testkit.PresignMedia(ctx, kit, s.admin, "product-media", s.product.ProductID, "gallery", "image/jpeg")
				if err != nil {
					t.Fatalf("预签名: %v", err)
				}
				defer func() {
					if rerr := testkit.ReleasePresign(kit.Budget, s.admin.UserID); rerr != nil {
						t.Errorf("释放预签名在飞配额: %v", rerr)
					}
				}()
				putStatus, err := testkit.PutPresigned(ctx, pr.UploadURL, "image/jpeg", tc.data)
				if err != nil {
					t.Fatalf("直传: %v", err)
				}
				if putStatus != http.StatusOK {
					t.Fatalf("直传 status=%d want 200", putStatus)
				}
				beforeDeleteStatus, err := publicObjectStatus(ctx, "product-media", pr.ObjectKey)
				if err != nil {
					t.Fatalf("删除前匿名 GET 对象: %v", err)
				}
				if beforeDeleteStatus != http.StatusOK {
					t.Fatalf("删除前匿名 GET 应为 200（DeleteObject 阳性对照）, got %d", beforeDeleteStatus)
				}
				subResp, err := testkit.SubmitMedia(ctx, kit, s.admin, "product-media", s.product.ProductID, "gallery", pr.ObjectKey)
				if err != nil {
					t.Fatalf("回流: %v", err)
				}
				testkit.ExpectError(t, subResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001, Message: "media upload rejected"})
				// 指标差值 +1（等 scrape 收敛；预初始化序列值为 0，差值断言不被预置满足）。
				delta := s.waitPromDelta(t, "upload_rejected_total{"+tc.reason+"}", query, before, 1)
				if delta != 1 {
					t.Fatalf("reason=%s 拒绝指标增量须恰 1, got %g", tc.reason, delta)
				}
				// DeleteObject：公开桶匿名 GET 该对象 404。
				objStatus, err := publicObjectStatus(ctx, "product-media", pr.ObjectKey)
				if err != nil {
					t.Fatalf("匿名 GET 对象: %v", err)
				}
				if objStatus != http.StatusNotFound {
					t.Fatalf("拒绝后对象须被 DeleteObject（匿名 GET 404）, got %d", objStatus)
				}
				// 拒绝入库：失败判定行 usable=false 且 judged_at 非空（GC39）。
				row, found, err := s.obs.MediaByObjectKey(ctx, pr.ObjectKey)
				if err != nil || !found {
					t.Fatalf("拒绝判定行不存在: found=%v err=%v", found, err)
				}
				if row.Usable || row.JudgedAt == nil {
					t.Fatalf("拒绝判定行状态不符: usable=%v judged=%v", row.Usable, row.JudgedAt != nil)
				}
				// 拒绝审计（L18 media_upload / L19 rejected / L20 media:{object_key}）。
				docs, err := kit.WaitAuditLog(ctx, "媒体拒绝审计", pr.ObjectKey, map[string]string{
					"trace_id": subResp.RequestTraceID, "service": "product-svc", "action": "media_upload", "result": "rejected",
				}, s.since, 1, testkit.AsyncConvergeBudget)
				if err != nil {
					t.Fatalf("媒体拒绝审计: %v", err)
				}
				expectAuditField(t, docs[0], "resource", "media:"+pr.ObjectKey)
				if err := saveL18Retrieval(kit, "product-svc", "media_upload", map[string]string{
					"trace_id": subResp.RequestTraceID, "result": "rejected",
				}, "rejected"); err != nil {
					t.Fatalf("登记 L18: %v", err)
				}
				if err := kit.SaveState(testkit.StateCurrent, "obs002_upload_rejected", pr.ObjectKey, map[string]any{
					"construction": tc.name, "reason": tc.reason, "metric_delta": delta,
					"object_get_before": beforeDeleteStatus, "object_get_status": objStatus,
					"db_row_usable": row.Usable, "db_judged": row.JudgedAt != nil,
				}); err != nil {
					t.Fatalf("写拒绝证据: %v", err)
				}
			})
		}
		// presign 签发审计（L18 product-svc presign，GC29a）：本轮两次签发各留痕，按 resource 检索其一。
		// 签发成功审计的 resource 口径以实际落盘为准——此处按 user_id（本轮 admin）+ action 定位。
		docs, err := kit.WaitAuditLog(ctx, "预签名签发审计", s.admin.UserID, map[string]string{
			"user_id": s.admin.UserID, "service": "product-svc", "action": "presign",
		}, s.since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("presign 审计: %v", err)
		}
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
		if err := saveL18Retrieval(kit, "product-svc", "presign", map[string]string{
			"user_id": s.admin.UserID,
		}, docs[0]["result"].(string)); err != nil {
			t.Fatalf("登记 L18: %v", err)
		}
	})
}
