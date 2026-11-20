//go:build integration
// +build integration

package integration_test

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	couponmodel "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	couponstore "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
	productstore "github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// newServices 装配两域 service（真实 MySQL/Redis）。
func newServices(t *testing.T) (*sql.DB, *product.Service, *coupon.Service, *redis.Client) {
	t.Helper()
	database := setupDB(t)
	rdb := newRedis(t)
	prodStore := productstore.NewMySQLStore(database)
	cpnStore := couponstore.NewMySQLStore(database)
	bizLoc := service.ShanghaiLocation()
	txRunner := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
	prodSvc := product.NewService(product.Deps{
		Store: prodStore, RDB: rdb, Tx: txRunner, RegionDefault: 1, Loc: bizLoc,
	})
	cpnSvc := coupon.NewService(coupon.Deps{
		Store: cpnStore, RDB: rdb, Tx: txRunner, Loc: bizLoc, Now: time.Now,
		Catalog: prodSvc,
	})
	return database, prodSvc, cpnSvc, rdb
}

func seedProduct(t *testing.T, prodSvc *product.Service) string {
	t.Helper()
	resp, err := prodSvc.CreateProduct(context.Background(), product.CreateProductReq{
		Name: "牡丹", Category: "bone-china", Pattern: "blue-peony",
		Skus: []product.SkuInput{{ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "10.00", Moq: 10}},
	})
	require.NoError(t, err)
	_, err = prodSvc.SetProductStatus(context.Background(), resp.ProductID, "on_sale")
	require.NoError(t, err)
	return resp.ProductID
}

func seedTemplate(t *testing.T, cpnSvc *coupon.Service, quota *uint32) string {
	t.Helper()
	resp, err := cpnSvc.CreateTemplate(context.Background(), coupon.TemplateCreateReq{
		Name: "VIP-" + uuid.NewString()[:8], DiscountRate: "0.05",
		ValidFrom: time.Now().Add(-time.Hour), ValidTo: time.Now().Add(24 * time.Hour),
		ScheduleType: "none", TriggerType: "none", TargetScope: "all_customer",
		Enabled: new(true), Quota: quota,
	})
	require.NoError(t, err)
	return resp.ID
}

type staticCouponDirectory struct {
	coupon.UserReader
	ids []string
}

func (d staticCouponDirectory) ListUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error) {
	return append([]string(nil), d.ids...), nil
}
func (d staticCouponDirectory) ListUsersByIDs(ctx context.Context, ids []string) ([]*userv1.UserContact, error) {
	out := make([]*userv1.UserContact, 0, len(ids))
	for _, id := range ids {
		out = append(out, &userv1.UserContact{UserId: id})
	}
	return out, nil
}

// TestIntegration_ConcurrentIssueNoOversell 必测 1：quota=5 模板经真实 service 并发定向发放，
// 十笔均无错误、恰五户成功，其余五户留下 quota_exceeded 审计。
func TestIntegration_ConcurrentIssueNoOversell(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	database, _, seedSvc, rdb := newServices(t)
	quota := uint32(5)
	tid := seedTemplate(t, seedSvc, &quota)
	ids := make([]string, 10)
	for i := range ids {
		ids[i] = "c-" + uuid.NewString()[:8]
	}
	cpnSvc := coupon.NewService(coupon.Deps{
		Store: cpnStoreForTest(database), User: staticCouponDirectory{ids: ids}, RDB: rdb,
		Tx:  func(ctx context.Context, fn func(tx *sql.Tx) error) error { return db.WithTx(ctx, database, fn) },
		Loc: service.ShanghaiLocation(), Now: time.Now,
	})

	var wg sync.WaitGroup
	var successes atomic.Int32
	errCh := make(chan error, len(ids))
	for _, id := range ids {
		wg.Add(1)
		go func(customerID string) {
			defer wg.Done()
			resp, err := cpnSvc.IssueCoupons(context.Background(), "admin-1", coupon.IssueReq{TemplateID: tid, CustomerIDs: []string{customerID}})
			if err != nil {
				errCh <- err
				return
			}
			successes.Add(int32(resp.IssuedCount))
			errCh <- nil
		}(id)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	var n int64
	require.NoError(t, database.QueryRow("SELECT COUNT(*) FROM coupon_instances WHERE template_id = ?", tid).Scan(&n))
	require.Equal(t, int64(quota), n, "十户并发必须恰好写满配额，零发放或事务失败不得通过")
	require.Equal(t, int32(quota), successes.Load())
	quotaAudits := 0
	for _, entry := range obs.FilterMessage("audit").All() {
		fields := entry.ContextMap()
		if fields["action"] == "issue_coupon" && fields["result"] == "quota_exceeded" {
			quotaAudits++
		}
	}
	require.Equal(t, 5, quotaAudits)
}

func cpnStoreForTest(database *sql.DB) couponstore.Store {
	return couponstore.NewMySQLStore(database)
}

// TestIntegration_ConcurrentRedeem 必测 2：同券两订单并发核销 → 恰一 SUCCESS 另一 ALREADY_USED；
// 回滚后 unused、查询 UNSPECIFIED、重复回滚 NOOP。
func TestIntegration_ConcurrentRedeem(t *testing.T) {
	testutil.ObserverLogger(t)
	database, _, cpnSvc, _ := newServices(t)

	// 直接落一张券实例（不经 user-svc 目录）
	instID := uuid.NewString()
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return cpnStoreForTest(database).InsertInstanceTx(context.Background(), tx, couponmodel.CouponInstance{
			ID: instID, TemplateID: "t-x", CustomerID: "c-1", CouponName: "VIP",
			DiscountRate: "0.05", ValidFrom: time.Now().Add(-time.Hour),
			Status: "unused", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(24 * time.Hour),
		})
	}))

	results := make(chan string, 2)
	var wg sync.WaitGroup
	for _, orderID := range []string{"o-1", "o-2"} {
		wg.Add(1)
		go func(oid string) {
			defer wg.Done()
			resp, err := cpnSvc.RedeemCoupon(context.Background(), coupon.RedeemReq{
				CouponID: instID, OrderID: oid, CustomerID: "c-1",
				CouponAmount: "5.00", CurrencyCode: "USD",
			})
			if err != nil {
				results <- "ERR:" + err.Error()
				return
			}
			results <- resp.Result + ":" + oid
		}(orderID)
	}
	wg.Wait()
	close(results)
	got := map[string]bool{}
	for r := range results {
		got[r] = true
	}
	require.Len(t, got, 2)
	var successOrder string
	alreadyUsed := false
	for r := range got {
		require.NotContains(t, r, "ERR")
		switch {
		case len(r) > 8 && r[:8] == "SUCCESS:":
			successOrder = r[8:]
		case len(r) > 13 && r[:13] == "ALREADY_USED:":
			alreadyUsed = true
		}
	}
	require.True(t, alreadyUsed, "另一方 ALREADY_USED")
	require.NotEmpty(t, successOrder, "恰一方 SUCCESS")

	// 回滚 SUCCESS 方 → unused
	resp, err := cpnSvc.RollbackCoupon(context.Background(), coupon.RollbackReq{CouponID: instID, OrderID: successOrder})
	require.NoError(t, err)
	require.Equal(t, "ROLLED_BACK", resp.Result)

	var status string
	require.NoError(t, database.QueryRow("SELECT status FROM coupon_instances WHERE id = ?", instID).Scan(&status))
	require.Equal(t, "unused", status)

	q, err := cpnSvc.QueryCouponOperation(context.Background(), successOrder)
	require.NoError(t, err)
	require.Equal(t, "UNSPECIFIED", q.Result, "回滚后查询 UNSPECIFIED")

	resp2, err := cpnSvc.RollbackCoupon(context.Background(), coupon.RollbackReq{CouponID: instID, OrderID: successOrder})
	require.NoError(t, err)
	require.Equal(t, "NOOP_NOT_REDEEMED", resp2.Result, "重复回滚幂等")
}

func TestIntegration_ConcurrentRollback(t *testing.T) {
	testutil.ObserverLogger(t)
	database, _, cpnSvc, _ := newServices(t)
	instID := uuid.NewString()
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return cpnStoreForTest(database).InsertInstanceTx(context.Background(), tx, couponmodel.CouponInstance{
			ID: instID, TemplateID: "t-x", CustomerID: "c-1", CouponName: "VIP",
			DiscountRate: "0.05", ValidFrom: time.Now().Add(-time.Hour),
			Status: "unused", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(24 * time.Hour),
		})
	}))
	redeem, err := cpnSvc.RedeemCoupon(context.Background(), coupon.RedeemReq{
		CouponID: instID, OrderID: "o-concurrent-rollback", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD",
	})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", redeem.Result)

	results := make(chan string, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := cpnSvc.RollbackCoupon(context.Background(), coupon.RollbackReq{CouponID: instID, OrderID: "o-concurrent-rollback"})
			if err != nil {
				results <- "ERR:" + err.Error()
				return
			}
			results <- resp.Result
		}()
	}
	wg.Wait()
	close(results)
	got := map[string]int{}
	for result := range results {
		got[result]++
	}
	require.Equal(t, 1, got["ROLLED_BACK"], "恰一个回滚实际删除 usage")
	require.Equal(t, 1, got["NOOP_NOT_REDEEMED"], "并发败者必须空操作")
}

// TestIntegration_QualityPriceSixLevels 必测 3：真库系数表六档展示价断言
// ROUND(base×区域系数×质量系数,2)（0→0.95 … 5→1.20）。
func TestIntegration_QualityPriceSixLevels(t *testing.T) {
	database, prodSvc, _, _ := newServices(t)
	pid := seedProduct(t, prodSvc)

	want := []string{"9.50", "10.00", "10.50", "11.00", "11.50", "12.00"}
	for level, exp := range want {
		price, err := prodSvc.GetProductPrice(context.Background(), firstSkuID(t, database, pid), 1, u32ptr(uint32(level)))
		require.NoError(t, err)
		require.Equal(t, exp, price, "quality=%d", level)
	}
	// 缺省 = SGS(1)
	price, err := prodSvc.GetProductPrice(context.Background(), firstSkuID(t, database, pid), 1, nil)
	require.NoError(t, err)
	require.Equal(t, "10.00", price, "nil qualityStd = SGS(1)")
}

func firstSkuID(t *testing.T, database *sql.DB, pid string) string {
	t.Helper()
	var id string
	require.NoError(t, database.QueryRow("SELECT id FROM skus WHERE product_id = ? LIMIT 1", pid).Scan(&id))
	return id
}

func u32ptr(v uint32) *uint32 { return &v }

// TestIntegration_SchemaAlignment 必测 4 + D14：model db tag 与真库列全表对齐。
func TestIntegration_SchemaAlignment(t *testing.T) {
	database := setupDB(t)
	VerifyColumnsAll(t, database)
}

// TestIntegration_RedeemPersistence 落库断言：coupon_usages.coupon_amount = 请求原值、
// currency_code = 请求币种。
func TestIntegration_RedeemPersistence(t *testing.T) {
	testutil.ObserverLogger(t)
	database, _, cpnSvc, _ := newServices(t)
	instID := uuid.NewString()
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return cpnStoreForTest(database).InsertInstanceTx(context.Background(), tx, couponmodel.CouponInstance{
			ID: instID, TemplateID: "t-x", CustomerID: "c-1", CouponName: "VIP",
			DiscountRate: "0.05", ValidFrom: time.Now().Add(-time.Hour),
			Status: "unused", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(24 * time.Hour),
		})
	}))
	resp, err := cpnSvc.RedeemCoupon(context.Background(), coupon.RedeemReq{
		CouponID: instID, OrderID: "o-rp", CustomerID: "c-1",
		CouponAmount: "7.77", CurrencyCode: "USD",
	})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)

	var amount, currency string
	require.NoError(t, database.QueryRow(
		"SELECT coupon_amount, currency_code FROM coupon_usages WHERE idempotency_key = 'o-rp'").Scan(&amount, &currency))
	require.Equal(t, "7.77", amount, "coupon_amount 落请求原值（不重算）")
	require.Equal(t, "USD", currency)
}

// TestIntegration_ValidateCouponRealDB 真库短路顺序与命中行金额断言（PR16/PR20）。
func TestIntegration_ValidateCouponRealDB(t *testing.T) {
	testutil.ObserverLogger(t)
	database, prodSvc, cpnSvc, _ := newServices(t)
	pid := seedProduct(t, prodSvc)
	skuID := firstSkuID(t, database, pid)

	instID := uuid.NewString()
	catScope := `["bone-china"]`
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return cpnStoreForTest(database).InsertInstanceTx(context.Background(), tx, couponmodel.CouponInstance{
			ID: instID, TemplateID: "t-x", CustomerID: "c-1", CouponName: "VIP",
			DiscountRate: "0.05", CategoryScope: &catScope, Pattern: nil,
			ValidFrom: time.Now().Add(-time.Hour), Status: "unused",
			IssuedAt: time.Now(), ExpiresAt: time.Now().Add(24 * time.Hour),
		})
	}))

	resp, err := cpnSvc.ValidateCoupon(context.Background(), coupon.ValidateReq{
		CouponID: instID, CustomerID: "c-1", RegionID: 1,
		Items: []coupon.SkuQty{{SKUID: skuID, Qty: 10, OriginalPrice: "10.00"}},
	})
	require.NoError(t, err)
	require.True(t, resp.Valid)
	// ROUND(10.00 × 0.05, 2) × 10 = 5.00
	require.Equal(t, "5.00", resp.CouponAmount)

	// 非券主客户 → CUSTOMER_NOT_MATCHED（短路顺序首位命中）
	resp, err = cpnSvc.ValidateCoupon(context.Background(), coupon.ValidateReq{
		CouponID: instID, CustomerID: "c-other", RegionID: 1,
		Items: []coupon.SkuQty{{SKUID: skuID, Qty: 10, OriginalPrice: "10.00"}},
	})
	require.NoError(t, err)
	require.False(t, resp.Valid)
	require.Equal(t, "CUSTOMER_NOT_MATCHED", resp.InvalidReason)
}

// TestIntegration_RedeemTimeBranches 真库时间分支：过期 EXPIRED、未生效 NOT_YET_EFFECTIVE。
func TestIntegration_RedeemTimeBranches(t *testing.T) {
	testutil.ObserverLogger(t)
	database, _, cpnSvc, _ := newServices(t)

	expiredID := uuid.NewString()
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return cpnStoreForTest(database).InsertInstanceTx(context.Background(), tx, couponmodel.CouponInstance{
			ID: expiredID, TemplateID: "t-x", CustomerID: "c-1", CouponName: "VIP",
			DiscountRate: "0.05", ValidFrom: time.Now().Add(-2 * time.Hour),
			Status: "unused", IssuedAt: time.Now().Add(-2 * time.Hour), ExpiresAt: time.Now().Add(-time.Hour),
		})
	}))
	resp, err := cpnSvc.RedeemCoupon(context.Background(), coupon.RedeemReq{
		CouponID: expiredID, OrderID: "o-exp", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "EXPIRED", resp.Result)

	futureID := uuid.NewString()
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return cpnStoreForTest(database).InsertInstanceTx(context.Background(), tx, couponmodel.CouponInstance{
			ID: futureID, TemplateID: "t-x", CustomerID: "c-1", CouponName: "VIP",
			DiscountRate: "0.05", ValidFrom: time.Now().Add(time.Hour),
			Status: "unused", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(48 * time.Hour),
		})
	}))
	resp, err = cpnSvc.RedeemCoupon(context.Background(), coupon.RedeemReq{
		CouponID: futureID, OrderID: "o-fut", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "NOT_YET_EFFECTIVE", resp.Result)
}

// TestIntegration_ListProductsSearchAndPriceFrom 锁 PR8/PR4 真库：关键词 + L1 材质筛选组合、
// price_from = min(SKU 展示价)、分页结构。
func TestIntegration_ListProductsSearchAndPriceFrom(t *testing.T) {
	database, prodSvc, _, _ := newServices(t)
	// 唯一关键词防共享库累积串扰（他测试也建「牡丹」产品）
	kw := "搜珠-" + uuid.NewString()[:8]
	_, err := prodSvc.CreateProduct(context.Background(), product.CreateProductReq{
		Name: kw, Category: "bone-china", Pattern: "blue-peony",
		Skus: []product.SkuInput{{ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "10.00", Moq: 10}},
	})
	require.NoError(t, err)
	g, err := prodSvc.CreateProduct(context.Background(), product.CreateProductReq{
		Name: "玻璃杯", Category: "glass", Pattern: "clear",
		Skus: []product.SkuInput{{ShapeCode: "cups-mugs", SizeLabel: "300ml", BasePrice: "8.00", Moq: 20}},
	})
	require.NoError(t, err)
	_, err = prodSvc.SetProductStatus(context.Background(), g.ProductID, "on_sale")
	require.NoError(t, err)
	// bone-china 那个 SPU 也上架
	var pid string
	require.NoError(t, database.QueryRow("SELECT id FROM products WHERE name = ?", kw).Scan(&pid))
	_, err = prodSvc.SetProductStatus(context.Background(), pid, "on_sale")
	require.NoError(t, err)

	resp, err := prodSvc.ListProducts(context.Background(), product.ListProductsQuery{Keyword: kw, Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1, "关键词命中仅本测试产品")
	require.Equal(t, "bone-china", resp.Items[0].Category)
	require.Equal(t, "10.00", resp.Items[0].PriceFrom)

	resp, err = prodSvc.ListProducts(context.Background(), product.ListProductsQuery{CategoryCode: "glass", Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1, "材质筛选命中仅玻璃杯")
	require.Equal(t, "glass", resp.Items[0].Category)

	resp, err = prodSvc.ListProducts(context.Background(), product.ListProductsQuery{Keyword: kw, CategoryCode: "glass", Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Empty(t, resp.Items, "关键词 ∩ 材质无交集")
}

// TestIntegration_GetSkuNotOnSale 锁 PR9：非在售 SPU 的 GetSku → FailedPrecondition。
func TestIntegration_GetSkuNotOnSale(t *testing.T) {
	database, prodSvc, _, _ := newServices(t)
	pid := seedProduct(t, prodSvc)
	_, err := prodSvc.SetProductStatus(context.Background(), pid, "off_shelf")
	require.NoError(t, err)

	var skuID string
	require.NoError(t, database.QueryRow("SELECT id FROM skus WHERE product_id = ? LIMIT 1", pid).Scan(&skuID))
	_, err = prodSvc.GetSkuSnapshot(context.Background(), skuID)
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	require.ErrorContains(t, err, "product is not on sale")
}
