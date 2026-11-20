package product

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
)

// --- CRUD 其余分支 ---

func TestCreateProduct_Success(t *testing.T) {
	fs := seedStore()
	fs.insertErr = nil
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)

	req := createReq()
	resp, err := s.CreateProduct(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, 1, obs.FilterMessage("audit").Len(), "product_create 审计")
}

// TestProductResponses_NullSpecsMarshal 锁 PR1 / §9.2：合法 SQL NULL 必须序列化为 JSON null，
// 覆盖创建、公开/管理详情、编辑与上下架的详情响应。
func TestProductResponses_NullSpecsMarshal(t *testing.T) {
	tests := []struct {
		name string
		call func(*Service) (any, error)
	}{
		{"创建", func(s *Service) (any, error) { return s.CreateProduct(t.Context(), createReq()) }},
		{"公开详情", func(s *Service) (any, error) { return s.GetProductDetail(t.Context(), 1, 1, "p-1", "") }},
		{"管理详情", func(s *Service) (any, error) { return s.GetAdminProduct(t.Context(), "p-1") }},
		{"编辑", func(s *Service) (any, error) { return s.UpdateProduct(t.Context(), "p-1", createReq()) }},
		{"上下架", func(s *Service) (any, error) { return s.SetProductStatus(t.Context(), "p-1", "off_shelf") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestService(t, seedStore())
			resp, err := tt.call(s)
			require.NoError(t, err)
			raw, err := json.Marshal(resp)
			require.NoError(t, err)
			require.Contains(t, string(raw), `"specs":null`)
		})
	}
}

func TestCreateProduct_InvalidInputs(t *testing.T) {
	s := newTestService(t, seedStore())
	req := createReq()
	req.Category = "nope"
	_, err := s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	req = createReq()
	req.Pattern = ""
	_, err = s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	req = createReq()
	req.Skus = nil
	_, err = s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	req = createReq()
	req.Skus[0].ShapeCode = "bowl-x"
	_, err = s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	req = createReq()
	req.Skus[0].BasePrice = "x"
	_, err = s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	req = createReq()
	req.Skus[0].Moq = 0
	_, err = s.CreateProduct(t.Context(), req)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestUpdateProduct_Change(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	req := createReq()
	req.Name = "牡丹二"
	_, err := s.UpdateProduct(t.Context(), "p-1", req)
	require.NoError(t, err)
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
	require.NotEmpty(t, fs.skus)
	for _, sku := range fs.skus {
		require.Equal(t, "p-1", sku.ProductID, "全量覆盖的 SKU 必须归属路径中的 SPU")
	}
}

func TestUpdateProduct_SameDecimalValueIsIdempotent(t *testing.T) {
	fs := seedStore()
	fs.skus = fs.skus[:1]
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	req := createReq()
	req.Skus[0].BasePrice = "10.0"

	_, err := s.UpdateProduct(t.Context(), "p-1", req)
	require.NoError(t, err)
	require.Equal(t, 0, fs.updateCalls, "数值相同不得重删重插 SKU")
	require.Equal(t, 0, obs.FilterMessage("audit").Len(), "同值 PUT 不写审计")
}

func TestDeleteProduct_BestEffortObjects(t *testing.T) {
	fs := seedStore()
	fs.media = []model.Media{{ObjectKey: "product-media/p-1/k1.jpg", Bucket: "product-media", Kind: "gallery",
		ThumbnailObjectKey: strp("product-media/p-1/k1.card.webp")}}
	objs := &fakeObjects{objects: map[string][]byte{}}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })
	obs := testutil.ObserverLogger(t)

	require.NoError(t, s.DeleteProduct(t.Context(), "p-1"))
	require.Contains(t, objs.deleted, "product-media/p-1/k1.jpg", "源对象清理")
	require.Contains(t, objs.deleted, "product-media/p-1/k1.card.webp", "派生对象清理")
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

func TestSetProductStatus_Change(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	_, err := s.SetProductStatus(t.Context(), "p-1", "off_shelf")
	require.NoError(t, err)
	require.Equal(t, "off_shelf", fs.product.Status)
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

// --- 浏览其余分支 ---

func TestListAdminProducts(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	resp, err := s.ListAdminProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	require.Equal(t, "on_sale", resp.Items[0].Status)
}

func TestGetAdminProduct_AllStatuses(t *testing.T) {
	fs := seedStore()
	fs.product.Status = model.StatusDraft
	s := newTestService(t, fs)
	resp, err := s.GetAdminProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Equal(t, "draft", resp.Status, "管理端读不受在售约束")
	require.Equal(t, "10.00", resp.Skus[0].BasePrice, "管理端 SKU 行含 base_price 回填")
}

// TestAdminProducts_FixedEastAsiaPricing 锁 PR4：管理端固定东亚 region_id=1，不受 DEFAULT_REGION_ID 影响。
func TestAdminProducts_FixedEastAsiaPricing(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs, func(d *Deps) { d.RegionDefault = 2 })

	list, err := s.ListAdminProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Equal(t, "5.00", list.Items[0].PriceFrom, "管理列表 min SKU price × 东亚系数 1.00")

	detail, err := s.GetAdminProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Equal(t, "10.00", detail.Skus[0].Price, "管理详情 SKU price × 东亚系数 1.00")
}

func TestListPromotions(t *testing.T) {
	fs := seedStore()
	fs.media = []model.Media{
		{ObjectKey: "promotion-media/promo1.jpg", Bucket: "promotion-media", Kind: "gallery", Usable: true,
			ThumbnailObjectKey: strp("promotion-media/promo1.card.webp")},
		{ObjectKey: "promotion-media/broken.jpg", Bucket: "promotion-media", Kind: "gallery", Usable: true},
	}
	s := newTestService(t, fs)
	items, err := s.ListPromotions(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 1, "无 card 派生键的异常行不得回退展示源图")
	require.Equal(t, "https://s3.example/promotion-media/promo1.card.webp", items[0].PublicURL)
}

func TestGetProductDetail_NotFound(t *testing.T) {
	s := newTestService(t, seedStore())
	_, err := s.GetProductDetail(t.Context(), 1, 1, "p-x", "")
	require.ErrorIs(t, err, apperr.ErrNotFound)
}

// --- 计价与 gRPC 承载其余分支 ---

func TestDisplayPrice_InvalidRegionOrQuality(t *testing.T) {
	s := newTestService(t, seedStore())
	_, err := s.displayPrice(t.Context(), "10.00", 99, 1)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	_, err = s.displayPrice(t.Context(), "10.00", 1, 99)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestPriceCouponLines(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	lines, err := s.PriceCouponLines(t.Context(), []coupon.SkuQty{{SKUID: "s-1", Qty: 10, OriginalPrice: "77.77"}})
	require.NoError(t, err)
	require.Len(t, lines, 1)
	require.Equal(t, "bone-china", lines[0].Category)
	require.Equal(t, "blue-peony", lines[0].Pattern)
	require.Equal(t, "77.77", lines[0].OriginalPrice, "券核验必须复用下单价格快照，不得按当前目录价重算")
}

func TestPriceCouponLines_NotOnSale(t *testing.T) {
	fs := seedStore()
	fs.product.Status = model.StatusOffShelf
	s := newTestService(t, fs)
	_, err := s.PriceCouponLines(t.Context(), []coupon.SkuQty{{SKUID: "s-1", Qty: 10, OriginalPrice: "10.00"}})
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
}

func TestGetProductPrice(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	price, err := s.GetProductPrice(t.Context(), "s-1", 2, nil)
	require.NoError(t, err)
	require.Equal(t, "10.50", price, "nil qualityStd = SGS(1)")

	q0 := uint32(0)
	price, err = s.GetProductPrice(t.Context(), "s-1", 1, &q0)
	require.NoError(t, err)
	require.Equal(t, "9.50", price, "显式 0 = NONE（0.95）")
}

func TestGRPCGetProduct_NotOnSale(t *testing.T) {
	fs := seedStore()
	fs.product.Status = model.StatusDraft
	s := newTestService(t, fs)
	_, err := s.GRPCGetProduct(t.Context(), "p-1")
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
}

func TestGRPCListProducts(t *testing.T) {
	s := newTestService(t, seedStore())
	resp, err := s.GRPCListProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
}

func TestGetProductStats_Success(t *testing.T) {
	fs := seedStore()
	fs.stats = store.ProductStats{TotalProducts: 3, OnSaleProducts: 2, OffShelfProducts: 1,
		CategoryDistribution: map[string]int64{"bone-china": 2}}
	s := newTestService(t, fs)
	resp, err := s.GetProductStats(t.Context(), nil, nil, 0)
	require.NoError(t, err)
	require.Equal(t, int64(3), resp.TotalProducts)
}

// TestGetProductStats_ReversedRangeZeroAndWarn 锁 §3.9 P3 ②（U14 同款，product 实现 stats 时须自行补齐）：
// `start_time > end_time` 属空区间 → 返回全零聚合 **+ WARN**，不得静默返回全零
// （否则 Dashboard 上无法区分「真没有」与「入参写反」）。
func TestGetProductStats_ReversedRangeZeroAndWarn(t *testing.T) {
	fs := seedStore()
	fs.stats = store.ProductStats{TotalProducts: 7, OnSaleProducts: 5, OffShelfProducts: 2,
		CategoryDistribution: map[string]int64{"bone-china": 7}}
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)

	start, end := fixedNow.Add(time.Hour), fixedNow // 逆序
	resp, err := s.GetProductStats(t.Context(), &start, &end, 0)
	require.NoError(t, err)
	require.Zero(t, resp.TotalProducts, "全零聚合")
	require.Zero(t, resp.OnSaleProducts)
	require.Zero(t, resp.OffShelfProducts)
	require.Empty(t, resp.CategoryDistribution)
	require.Equal(t, 1, obs.FilterMessageSnippet("empty time range").Len(), "逆序区间须 WARN")
}

// TestGetProductDetail_AnonymousDefaultRegionAndFeatured 锁两项公开详情契约：
// ① PR4 / §9.2 / M7——匿名（CtxRegionID 返 0）按 DEFAULT_REGION_ID 计价，不得把 0 当区域值
// 带去查系数表（否则客户端详情页（CL13）匿名态整页 400）；
// ② §9.2 详情行 SPU 字段集含 `featured`（公开端与管理端同字段集）。
func TestGetProductDetail_AnonymousDefaultRegionAndFeatured(t *testing.T) {
	fs := seedStore()
	fs.product.Featured = true
	s := newTestService(t, fs)

	detail, err := s.GetProductDetail(t.Context(), 0, 1, "p-1", "")
	require.NoError(t, err, "匿名 region=0 → DEFAULT_REGION_ID 兜底")
	require.NotEmpty(t, detail.Skus)
	explicit, err := s.GetProductDetail(t.Context(), 1, 1, "p-1", "")
	require.NoError(t, err)
	require.Equal(t, explicit.Skus[0].Price, detail.Skus[0].Price, "与显式传默认区域同价")

	require.True(t, detail.Featured, "公开详情须回带 featured")
	admin, err := s.GetAdminProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.True(t, admin.Featured, "管理端详情同字段集")
	require.Equal(t, model.StatusOnSale, admin.Status)
}

// --- 媒体其余分支 ---

func TestPresignMedia_Success(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	resp, err := s.PresignMedia(t.Context(), "admin-1", PresignMediaReq{
		Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
	require.NoError(t, err)
	require.NotEmpty(t, resp.ObjectKey)
	require.Contains(t, resp.UploadURL, resp.ObjectKey)
	require.NotNil(t, fs.mediaByKey, "预签名登记行已写")
	require.False(t, fs.mediaByKey.Usable)
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

func TestPresignMedia_FailuresRollbackQuota(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dbErr      error
		presignErr error
	}{
		{name: "DB 登记失败", dbErr: errors.New("db down")},
		{name: "对象存储签名失败", presignErr: errors.New("signing unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := seedStore()
			fs.insertErr = tc.dbErr
			s := newTestService(t, fs, func(d *Deps) {
				d.S3 = &fakeObjects{objects: map[string][]byte{}, presignErr: tc.presignErr}
				d.Now = time.Now
			})
			_, err := s.PresignMedia(t.Context(), "admin-1", PresignMediaReq{
				Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
			require.Error(t, err)

			day := time.Now().In(mustLoc(t)).Format("2006-01-02")
			dayCount, err := s.rdb.Get(t.Context(), "upload:presign:admin-1:"+day).Int()
			require.NoError(t, err)
			require.Equal(t, 0, dayCount, "未签发出 URL 不得消耗日配额")
			pend, err := s.rdb.Get(t.Context(), "upload:presign_pend:admin-1").Int()
			require.NoError(t, err)
			require.Equal(t, 0, pend, "未签发出 URL 不得消耗在飞名额")
			if tc.presignErr != nil {
				require.Nil(t, fs.mediaByKey, "签名失败须清理登记行")
			}
		})
	}
}

func TestPresignMedia_InvalidInputs(t *testing.T) {
	s := newTestService(t, seedStore())
	cases := []PresignMediaReq{
		{Bucket: "bad-bucket", Kind: "gallery", ContentType: "image/jpeg"},
		{Bucket: "promotion-media", Kind: "detail", ContentType: "image/jpeg"},
		{Bucket: "product-media", ProductID: "", Kind: "gallery", ContentType: "image/jpeg"},
		{Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "video/mp4"},
	}
	for _, c := range cases {
		_, err := s.PresignMedia(t.Context(), "admin-1", c)
		require.ErrorIs(t, err, apperr.ErrInvalidParam, "%+v", c)
	}
}

func TestSubmitMedia_GallerySuccess(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = true
	objs := &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}}
	s.s3 = objs
	obs := testutil.ObserverLogger(t)

	resp, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.NoError(t, err)
	require.True(t, resp.Usable)
	require.Equal(t, "k-1.card.webp", *resp.ThumbnailObjectKey)
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

func TestSubmitMedia_UnknownKey(t *testing.T) {
	fs := seedStore() // mediaByKey nil → ErrNotFound
	s := newTestService(t, fs)
	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-x", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestSubmitMedia_SizeExceededRejected(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = true
	big := make([]byte, 10*1024*1024+1)
	objs := &fakeObjects{objects: map[string][]byte{"k-1": big}}
	s.s3 = objs

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	require.Contains(t, objs.deleted, "k-1")
}

func TestSkuSpec_SetComposition(t *testing.T) {
	s := newTestService(t, seedStore())
	specs := `{"composition":"16头:盘×8 碗×4 杯×4"}`
	spec := s.skuSpec(model.Sku{ShapeCode: "set", SizeLabel: "16头", Specs: &specs})
	require.Equal(t, "Set / 16头 (16头:盘×8 碗×4 杯×4)", spec)
}

func TestDerivedKey(t *testing.T) {
	require.Equal(t, "product-media/p-1/k.card.webp", derivedKey("product-media/p-1/k.jpg", "card"))
	require.Equal(t, "product-media/p-1/k.detail.webp", derivedKey("product-media/p-1/k.webp", "detail"))
}

func TestContentTypeHelpers(t *testing.T) {
	ext, ok := contentTypeExt("image/webp")
	require.True(t, ok)
	require.Equal(t, "webp", ext)
	_, ok = contentTypeExt("application/pdf")
	require.False(t, ok)
	require.True(t, mimeAllowed("image/png"))
	require.False(t, mimeAllowed("application/pdf"))
	require.Equal(t, "jpeg", contentTypeFormat("image/jpeg"))
}

// --- 小件分支补齐 ---

func TestHelpers_ZeroValueBranches(t *testing.T) {
	s := &Service{} // now nil → time.Now() 兜底
	require.False(t, s.nowTime().IsZero())

	require.False(t, skusEqual([]model.Sku{{BasePrice: "1"}}, []model.Sku{{BasePrice: "2"}}))
	require.False(t, skusEqual(nil, []model.Sku{{BasePrice: "1"}}))

	require.Equal(t, uint32(1), qualityFromPtr(nil))
	q := uint32(3)
	require.Equal(t, uint32(3), qualityFromPtr(&q))

	page, pageSize := normalizePage(ListProductsQuery{})
	require.Equal(t, 1, page)
	require.Equal(t, 20, pageSize)

	require.ErrorIs(t, mapStoreErr(store.ErrNotFound, "x"), apperr.ErrNotFound)
	require.ErrorContains(t, mapStoreErr(errorsNew("boom"), "x"), "boom")

	require.Equal(t, "Bone China", localizedName(`{"en":"Bone China","zh":"骨瓷"}`, "fr"), "缺语言回退 en")
	require.Equal(t, "", localizedName("not-json", "en"))
}

func TestSubmitMedia_MimeMismatchRejected(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = true
	objs := &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}, ctype: "application/pdf"}
	s.s3 = objs

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	require.Contains(t, objs.deleted, "k-1", "MIME 不合规 DeleteObject")
}

// TestSubmitMedia_StorageTransientKeepsJudgement 锁 §9.2 / GC39：对象存储**瞬态故障**（非「复核不合规」）
// 一律 503，且不得写 judged_at / 不递增 upload_rejected_total / 不写 rejected 审计——
// 否则该 object_key 的首次判定权被烧掉（幂等快速路径会永久返回失败判定），
// 客户端只能重新预签名 + 重新直传；GC52 对该指标的处置口径也会被基础设施抖动误导。
func TestSubmitMedia_StorageTransientKeepsJudgement(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = true
	obs := testutil.ObserverLogger(t)
	s.s3 = &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}, headErr: errorsNew("connection refused")}

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.ErrorIs(t, err, apperr.ErrServiceUnavailable, "瞬态故障 → 503")
	require.Nil(t, fs.mediaByKey.JudgedAt, "不消耗首次判定权")
	require.Zero(t, obs.FilterMessage("audit").Len(), "不写 rejected 审计")
	require.Equal(t, 1, obs.FilterMessageSnippet("transient").Len(), "保留运维 WARN 信号")

	// 同一 object_key 恢复后重试仍可正常判定（判定权未被烧掉）
	s.s3 = &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}}
	resp, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.NoError(t, err)
	require.True(t, resp.Usable)
}

// TestPresignMedia_RecordsPresigner 锁 GC29a 记账方落库：预签名登记行写入 presigned_by。
func TestPresignMedia_RecordsPresigner(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	_, err := s.PresignMedia(t.Context(), "admin-presigner", PresignMediaReq{
		Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg",
	})
	require.NoError(t, err)
	require.NotNil(t, fs.mediaByKey)
	require.NotNil(t, fs.mediaByKey.PresignedBy, "登记行须记住预签名人")
	require.Equal(t, "admin-presigner", *fs.mediaByKey.PresignedBy)
}

// TestSubmitMedia_DecrPendUsesPresigner 锁 GC29a：pend 计数的 DECR 打在**预签名人**键上（登记行
// presigned_by）而非本次提交人——预签名与回流由不同 admin 完成时，打在提交人键上会令
// 预签名人的并发额度（上限 5）只能等 30min TTL 兜底。
func TestSubmitMedia_DecrPendUsesPresigner(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"),
		Kind: "gallery", PresignedBy: strp("admin-presigner")}
	fs.judgedOK = true
	s.s3 = &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}}
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign_pend:admin-presigner", 3, time.Hour).Err())
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign_pend:admin-submitter", 3, time.Hour).Err())

	_, err := s.SubmitMedia(t.Context(), "admin-submitter", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.NoError(t, err)

	presigner, err := s.rdb.Get(t.Context(), "upload:presign_pend:admin-presigner").Int()
	require.NoError(t, err)
	require.Equal(t, 2, presigner, "预签名人计数归位")
	submitter, err := s.rdb.Get(t.Context(), "upload:presign_pend:admin-submitter").Int()
	require.NoError(t, err)
	require.Equal(t, 3, submitter, "提交人计数不得被误扣")
}

func TestDecrPend_ExpiredKeyDoesNotRecreateNegativeKey(t *testing.T) {
	s := newTestService(t, seedStore())
	s.decrPend(t.Context(), &model.Media{ObjectKey: "k-1", PresignedBy: strp("admin-presigner")})

	exists, err := s.rdb.Exists(t.Context(), "upload:presign_pend:admin-presigner").Result()
	require.NoError(t, err)
	require.Zero(t, exists, "兜底 TTL 到期后不得新建无 TTL 的负数 key")
}

// TestDetailRejectReason 锁 PR7 两个拒绝条件分开计数（SC124：预置序列与实发 reason 同源）。
func TestDetailRejectReason(t *testing.T) {
	require.Equal(t, RejectWidthInsufficient, detailRejectReason(fmt.Errorf("wrap: %w", errDetailWidth)))
	require.Equal(t, RejectAspectRatio, detailRejectReason(fmt.Errorf("wrap: %w", errDetailAspect)))
	// 实发的全部 reason 均在启动预置的值域内（否则面板按预置值域配会漏掉实际发生的拒绝）。
	for _, reason := range []string{RejectSizeExceeded, RejectMIMEMismatch, RejectHeadMissing,
		RejectDecodeFailed, RejectAspectRatio, RejectWidthInsufficient} {
		require.Contains(t, uploadRejectReasons, reason)
	}
}

// TestListProducts_CategoryFilterWhitelist 锁 §9.2 / PR8：`category` 查询参数**只接受 L1 材质 code**。
// gRPC 侧由 protovalidate 的 `in` 白名单承载，REST 侧无 tag 可插值常量，故在 service 入口以
// model.ValidCategoryCode 为唯一取值源校验：非法值 → 400，不静默返 200 + 空列表。
func TestListProducts_CategoryFilterWhitelist(t *testing.T) {
	s := newTestService(t, seedStore())

	_, err := s.ListProducts(t.Context(), ListProductsQuery{CategoryCode: "ceramic"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "非 L1 材质 code → 400")
	_, err = s.ListAdminProducts(t.Context(), ListProductsQuery{CategoryCode: "ceramic"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "管理端列表同款口径")

	// 白名单内与缺省（不筛）均放行
	_, err = s.ListProducts(t.Context(), ListProductsQuery{CategoryCode: "bone-china"})
	require.NoError(t, err)
	_, err = s.ListProducts(t.Context(), ListProductsQuery{})
	require.NoError(t, err)
}

// TestCreateProduct_ColumnWidthRejected 锁 PR1 列宽 + GC6：超长入参在 service 入口按**字符**计数拦为 400，
// 不得穿透到 MySQL 严格模式（1406 Data too long）而被兜成 500（与券侧 pattern ≤64 同款口径）。
func TestCreateProduct_ColumnWidthRejected(t *testing.T) {
	s := newTestService(t, seedStore())
	cases := []struct {
		name string
		mut  func(*CreateProductReq)
	}{
		{"name 超 255", func(r *CreateProductReq) { r.Name = strings.Repeat("牡", 256) }},
		{"pattern 超 64", func(r *CreateProductReq) { r.Pattern = strings.Repeat("p", 65) }},
		{"size_label 超 64", func(r *CreateProductReq) { r.Skus[0].SizeLabel = strings.Repeat("s", 65) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := createReq()
			tc.mut(&req)
			_, err := s.CreateProduct(t.Context(), req)
			require.ErrorIs(t, err, apperr.ErrInvalidParam)
		})
	}

	// 边界：恰好等于列宽的多字节值须放行（VARCHAR(n) 计字符、非字节）
	req := createReq()
	req.Name = strings.Repeat("牡", 255)
	req.Pattern = strings.Repeat("花", 64)
	_, err := s.CreateProduct(t.Context(), req)
	require.NoError(t, err, "255 / 64 字符均未超宽")
}

func TestPresignMedia_ConcurrentQuotaReason(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	userID := "admin-1"
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign_pend:"+userID, 5, time.Hour).Err())
	concurrentBefore := counterValue(t, "upload_presign_rejected_total", "reason", "concurrent_limit")
	dailyBefore := counterValue(t, "upload_presign_rejected_total", "reason", "daily_quota")

	_, err := s.PresignMedia(t.Context(), userID, PresignMediaReq{Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
	require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
	require.Equal(t, concurrentBefore+1, counterValue(t, "upload_presign_rejected_total", "reason", "concurrent_limit"))
	require.Equal(t, dailyBefore, counterValue(t, "upload_presign_rejected_total", "reason", "daily_quota"), "并发拒绝不得误记日配额标签")
}

// TestPresignMedia_DailyQuotaRollsBackDayCount 锁 GC29a「日上限计的是**已签发出的预签名数**
// 而非被拒请求数」：日配额超限被拒不得把日计数抬到 51，连续被拒也不得累积增长。
func TestPresignMedia_DailyQuotaRollsBackDayCount(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	userID := "admin-1"
	dayKey := "upload:presign:" + userID + ":" + fixedNow.In(mustLoc(t)).Format("2006-01-02")
	require.NoError(t, s.rdb.Set(t.Context(), dayKey, 50, time.Hour).Err())

	dailyBefore := counterValue(t, "upload_presign_rejected_total", "reason", "daily_quota")
	for range 3 {
		_, err := s.PresignMedia(t.Context(), userID, PresignMediaReq{Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
		require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
	}
	got, err := s.rdb.Get(t.Context(), dayKey).Int()
	require.NoError(t, err)
	require.Equal(t, 50, got, "被拒请求不得抬高日计数（本键恒等于已签发出数）")
	require.Equal(t, dailyBefore+3, counterValue(t, "upload_presign_rejected_total", "reason", "daily_quota"))
}

// TestRollbackPresignQuotaUsesRegisteredOp 锁 GR100：补偿脚本失败时计入**已登记**的
// presign_daily（`redis_write_failed_total{op}` 值域须与 GC17 附表 A 的键族一一对应，
// 此处曾扩出未登记的 "presign_rollback" 因无测试走到本分支而绕过同源校验）。
func TestRollbackPresignQuotaUsesRegisteredOp(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	userID := "admin-1"
	dayKey := "upload:presign:" + userID + ":" + fixedNow.In(mustLoc(t)).Format("2006-01-02")
	// 把日计数键改成 hash：Lua 内 GET 命中 WRONGTYPE，使回滚脚本自身的 Eval 失败。
	require.NoError(t, s.rdb.HSet(t.Context(), dayKey, "x", "y").Err())

	before := counterValue(t, "redis_write_failed_total", "op", "presign_daily")
	s.rollbackPresignQuota(t.Context(), dayKey, "upload:presign_pend:"+userID)
	require.Equal(t, before+1, counterValue(t, "redis_write_failed_total", "op", "presign_daily"),
		"补偿失败计入已登记的 presign_daily，该序列在首个业务样本前即已预置")
}

func errorsNew(s string) error { return errors.New(s) }

// TestGRPCGetProduct_Success 锁预留方法在售放行。
func TestGRPCGetProduct_Success(t *testing.T) {
	s := newTestService(t, seedStore())
	resp, err := s.GRPCGetProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Equal(t, "on_sale", resp.Status)
}

// TestListProducts_LimitHomepage 锁 PR22 limit 首页口径（等价 page_size=N&page=1）。
func TestListProducts_LimitHomepage(t *testing.T) {
	s := newTestService(t, seedStore())
	resp, err := s.ListProducts(t.Context(), ListProductsQuery{Limit: 6})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	require.Equal(t, 1, resp.Page)
	require.Equal(t, 6, resp.PageSize)
}

// TestGetProductDetail_DetailImageAndCouponCounterError 锁 detail 图装配与计数错误透传。
func TestGetProductDetail_DetailImageAndCouponCounterError(t *testing.T) {
	fs := seedStore()
	fs.media = []model.Media{{ObjectKey: "product-media/p-1/k1.jpg", Bucket: "product-media", Kind: "detail",
		Usable: true, DetailObjectKey: strp("product-media/p-1/k1.detail.webp"), JudgedAt: &fixedNow}}
	s := newTestService(t, fs)
	detail, err := s.GetProductDetail(t.Context(), 1, 1, "p-1", "")
	require.NoError(t, err)
	require.NotNil(t, detail.DetailImageURL)
	require.Equal(t, "https://s3.example/product-media/p-1/k1.detail.webp", *detail.DetailImageURL)

	s2 := newTestService(t, fs, func(d *Deps) { d.CouponCounter = &fakeCounter{err: errors.New("db down")} })
	_, err = s2.GetProductDetail(t.Context(), 1, 1, "p-1", "c-1")
	require.ErrorContains(t, err, "db down")
}

// TestListProducts_MediaErrorAndCategoryMissing 锁媒体错误分支与分类缺失。
func TestListProducts_MediaErrorAndCategoryMissing(t *testing.T) {
	fs := seedStore()
	fs.product.CategoryID = "missing-cat"
	fs.products[0].CategoryID = "missing-cat"
	s := newTestService(t, fs)
	_, err := s.ListProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.ErrorIs(t, err, apperr.ErrNotFound)
}

// TestPresignMedia_QuotaExceededAudits 锁 ⑦ 审计四字段：action=presign、result=quota_exceeded、
// resource = media:{object_key}（不得取固定占位 "-"）。
func TestPresignMedia_QuotaExceededAudits(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	userID := "admin-1"
	day := fixedNow.In(mustLoc(t)).Format("2006-01-02")
	require.NoError(t, s.rdb.Set(t.Context(), "upload:presign:"+userID+":"+day, 51, time.Hour).Err())

	_, err := s.PresignMedia(t.Context(), userID, PresignMediaReq{Bucket: "product-media", ProductID: "p-1", Kind: "gallery", ContentType: "image/jpeg"})
	require.ErrorIs(t, err, apperr.ErrRateLimitExceeded)
	entries := obs.FilterMessage("audit")
	require.Equal(t, 1, entries.Len())
	e := entries.All()[0]
	require.Equal(t, "presign", e.ContextMap()["action"])
	require.Equal(t, "quota_exceeded", e.ContextMap()["result"])
	require.Contains(t, e.ContextMap()["resource"], "media:", "resource 带类型前缀")
}

// TestSetProductStatus_KeepsSkus 锁状态变更不触碰 SKU 集（UpdateProductTx 全量覆盖语义的回归防线）。
func TestSetProductStatus_KeepsSkus(t *testing.T) {
	fs := seedStore()
	before := len(fs.skus)
	s := newTestService(t, fs)
	_, err := s.SetProductStatus(t.Context(), "p-1", "off_shelf")
	require.NoError(t, err)
	require.Equal(t, before, len(fs.skus), "状态变更不得清空 SKU")
}

// TestListProducts_PagingOverLimit400 锁 GC23 / D5 / M6：分页上界越界必须在 service 层
// 映射为 400（ErrInvalidParam）——store 层 db.Paginate 的裸 error 穿透会被兜成 500。
// 本用例是 handler 层 mock 无法覆盖的真实映射点（M6：tag 拦下界、D5 拦上界）。
func TestListProducts_PagingOverLimit400(t *testing.T) {
	s := newTestService(t, seedStore())
	for _, q := range []ListProductsQuery{
		{Page: 1, PageSize: 101},        // page_size 上界 100
		{Page: 1_000_001, PageSize: 20}, // page 上界 1e6
	} {
		_, err := s.ListProducts(t.Context(), q)
		require.ErrorIs(t, err, apperr.ErrInvalidParam, "page=%d page_size=%d", q.Page, q.PageSize)
	}
	_, err := s.ListAdminProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 101})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "管理端列表同款口径")

	// 合法值仍正常返回（归一化不受影响）
	resp, err := s.ListProducts(t.Context(), ListProductsQuery{Page: 0, PageSize: 0})
	require.NoError(t, err)
	require.Equal(t, 1, resp.Page)
	require.Equal(t, 20, resp.PageSize)
}

func TestUpdateProduct_SameSKUSetInDifferentOrderDoesNotRewrite(t *testing.T) {
	fs := seedStore()
	fs.skus = []model.Sku{fs.skus[1], fs.skus[0]}
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	req := createReq()
	req.Skus = []SkuInput{
		{ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "10.00", Moq: 100},
		{ShapeCode: "bowls", SizeLabel: "850ml", BasePrice: "5.00", Moq: 50},
	}

	_, err := s.UpdateProduct(t.Context(), "p-1", req)
	require.NoError(t, err)
	require.Zero(t, fs.updateCalls, "SKU 集顺序变化不得触发删旧插新")
	require.Zero(t, obs.FilterMessage("audit").Len())
}

func TestProductMediaReadErrorsPropagate(t *testing.T) {
	fs := seedStore()
	fs.mediaErr = errors.New("media rows unavailable")
	s := newTestService(t, fs)

	_, err := s.ListProducts(t.Context(), ListProductsQuery{Page: 1, PageSize: 20})
	require.ErrorContains(t, err, "media rows unavailable")
	_, err = s.GetProductDetail(t.Context(), 1, 1, "p-1", "")
	require.ErrorContains(t, err, "media rows unavailable")
}

func TestSubmitMedia_CleansDerivedObjectWhenTransactionCannotStart(t *testing.T) {
	for _, tc := range []struct {
		name       string
		kind       string
		source     []byte
		derivedKey string
	}{
		{name: "gallery", kind: model.KindGallery, source: onePixelJPEG(), derivedKey: "k-1.card.webp"},
		{name: "detail", kind: model.KindDetail, source: detailJPEG(1200, 3000), derivedKey: "k-1.detail.webp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := seedStore()
			fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: tc.kind}
			objs := &fakeObjects{objects: map[string][]byte{"k-1": tc.source}}
			s := newTestService(t, fs, func(d *Deps) {
				d.S3 = objs
				d.Tx = func(ctx context.Context, fn func(tx *sql.Tx) error) error { return errors.New("begin failed") }
			})

			_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: tc.kind})
			require.ErrorContains(t, err, "begin failed")
			require.Contains(t, objs.deleted, tc.derivedKey, "未登记成功的派生对象必须清理")
			require.NotContains(t, objs.deleted, "k-1", "不得误删合规源对象")
		})
	}
}

func TestSubmitMedia_ActualBodyTooLargeIsRejected(t *testing.T) {
	fs := seedStore()
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: model.KindGallery}
	fs.judgedOK = true
	objs := &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}, getErr: errMediaTooLarge}
	s := newTestService(t, fs, func(d *Deps) { d.S3 = objs })

	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: model.KindGallery})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	require.Contains(t, objs.deleted, "k-1")
}
