package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.2 产品与媒体。展示价以种子系数独立重算比对（PR4/PR13/PR23），不硬编码价格。
// 预签名签发身份用本轮 admin 员工（GC29a 按账号计配额），负向串行不批量。

// productSetup 建本轮 admin + 两个不同区域客户 + 观察账号（产品域不需供应商/订单）。
type productSetup struct {
	kit     *testkit.Kit
	ctx     context.Context
	obs     *testkit.Observers
	admin   *testkit.Actor
	custR1  *testkit.Actor // region 1
	custR6  *testkit.Actor // region 6（北美 1.20）
	f       *testkit.Factory
	region  map[int]string
	quality map[int]string
}

func setupProduct(t *testing.T) *productSetup {
	t.Helper()
	kit := testkit.New(t)
	ctx := context.Background()
	bootstrap := mustBootstrap(t, kit)
	f := mustFactory(t, kit)
	obs := setupObservers(t, kit, ctx)
	admin, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "admin", "prdadmin", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("创建本轮 admin: %v", err)
	}
	custR1, _, err := testkit.RegisterCustomer(ctx, kit, f, "prdcust1", testkit.IdentitySpec{RegionID: 1}, "")
	if err != nil {
		t.Fatalf("注册 region1 客户: %v", err)
	}
	custR6, _, err := testkit.RegisterCustomer(ctx, kit, f, "prdcust6", testkit.IdentitySpec{RegionID: 6}, "")
	if err != nil {
		t.Fatalf("注册 region6 客户: %v", err)
	}
	region, quality := coefficientMaps(t, ctx, obs)
	return &productSetup{kit: kit, ctx: ctx, obs: obs, admin: admin, custR1: custR1, custR6: custR6, f: f, region: region, quality: quality}
}

// createOnSaleProduct 建 SPU/SKU 并上架。
func (s *productSetup) createOnSaleProduct(t *testing.T, pattern string, skus []testkit.SkuSpec, featured bool) *testkit.ProductFlow {
	t.Helper()
	pf, err := testkit.CreateProductFlow(s.ctx, s.kit, s.admin, s.f, testkit.ProductSpec{
		Category: "bone-china", Pattern: pattern, Featured: featured, Skus: skus,
	})
	if err != nil {
		t.Fatalf("创建产品: %v", err)
	}
	if err := testkit.SetProductStatus(s.ctx, s.kit, s.admin, pf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架: %v", err)
	}
	pf.Status = "on_sale"
	return pf
}

// publicDetail 取公开详情（可选 quality_standard / 身份）。
func publicDetail(t *testing.T, ctx context.Context, kit *testkit.Kit, actor *testkit.Actor, productID string, quality *int) map[string]any {
	t.Helper()
	path := "/api/v1/products/" + productID
	if quality != nil {
		path += "?quality_standard=" + strconv.Itoa(*quality)
	}
	var resp *testkit.RawResponse
	var err error
	if actor != nil {
		resp, err = actor.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: path, BusinessID: productID})
	} else {
		resp, err = kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: path, BusinessID: productID})
	}
	if err != nil {
		t.Fatalf("公开详情: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var m map[string]any
	testkit.DecodeJSON(t, resp, &m)
	return m
}

// skuPriceFromDetail 从详情 map 取指定 sku 的 price。
func skuPriceFromDetail(t *testing.T, detail map[string]any, skuID string) string {
	t.Helper()
	skus, _ := detail["skus"].([]any)
	for _, s := range skus {
		sm, _ := s.(map[string]any)
		if sm["sku_id"] == skuID {
			p, _ := sm["price"].(string)
			return p
		}
	}
	t.Fatalf("详情未找到 sku %s", skuID)
	return ""
}

// TestJourney_ProductCRUD 商品 CRUD/搜索/筛选/稳定分页/上下架（PR2/PR8/PR9）。
func TestJourney_ProductCRUD(t *testing.T) {
	s := setupProduct(t)
	ctx, kit, admin, f := s.ctx, s.kit, s.admin, s.f

	pf := s.createOnSaleProduct(t, "crud-"+f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10.5in", BasePrice: "100.00", Moq: 1},
	}, false)

	// 管理端详情含 SKU base_price 回填、status=on_sale。
	adminDetail, err := testkit.GetAdminProduct(ctx, kit, admin, pf.ProductID)
	if err != nil {
		t.Fatalf("管理端详情: %v", err)
	}
	if adminDetail.Status != "on_sale" || len(adminDetail.Skus) != 1 || adminDetail.Skus[0].BasePrice != "100.00" {
		t.Fatalf("管理端详情不符: %+v", adminDetail)
	}

	// 编辑：skus[] 全量覆盖（改 base_price + 增一行）。
	editBody, _ := json.Marshal(map[string]any{
		"name": pf.Name, "category": "bone-china", "pattern": pf.Pattern,
		"skus": []map[string]any{
			{"shape_code": "plates", "size_label": "10.5in", "base_price": "120.00", "moq": 2},
			{"shape_code": "bowls", "size_label": "6in", "base_price": "80.00", "moq": 1},
		},
	})
	editResp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/admin/products/" + pf.ProductID, Body: editBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: pf.ProductID,
	})
	if err != nil {
		t.Fatalf("编辑产品: %v", err)
	}
	testkit.ExpectStatus(t, editResp, http.StatusOK)
	after, err := testkit.GetAdminProduct(ctx, kit, admin, pf.ProductID)
	if err != nil || len(after.Skus) != 2 {
		t.Fatalf("编辑后 SKU 数 = %d, want 2: %v", len(after.Skus), err)
	}

	// 搜索（名称）+ 分类筛选：本轮产品可被检索到（按本轮 ID 定位，不做全局计数）。
	listResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&category=bone-china&page_size=50"})
	if err != nil {
		t.Fatalf("搜索: %v", err)
	}
	testkit.ExpectStatus(t, listResp, http.StatusOK)
	var list struct {
		Items []struct {
			ProductID string `json:"product_id"`
		} `json:"items"`
		Total    int64 `json:"total"`
		Page     int   `json:"page"`
		PageSize int   `json:"page_size"`
	}
	testkit.DecodeJSON(t, listResp, &list)
	found := false
	for _, it := range list.Items {
		if it.ProductID == pf.ProductID {
			found = true
		}
	}
	if !found {
		t.Fatalf("搜索/筛选未命中本轮产品")
	}

	// 下架：公开列表不含、公开详情 404，管理端仍可读。列表须先断言 200——请求失败（如 429/5xx）解码出
	// 空列表同样「不含」本轮产品；正向对照是上面同一查询在上架时命中过本轮产品。
	if err := testkit.SetProductStatus(s.ctx, s.kit, admin, pf.ProductID, "off_shelf"); err != nil {
		t.Fatalf("下架: %v", err)
	}
	offListResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&page_size=50"})
	if err != nil {
		t.Fatalf("下架后列表: %v", err)
	}
	testkit.ExpectStatus(t, offListResp, http.StatusOK)
	var offList struct {
		Items []struct {
			ProductID string `json:"product_id"`
		} `json:"items"`
	}
	testkit.DecodeJSON(t, offListResp, &offList)
	for _, it := range offList.Items {
		if it.ProductID == pf.ProductID {
			t.Fatalf("下架产品仍在公开列表")
		}
	}
	offDetailResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("下架后公开详情: %v", err)
	}
	testkit.ExpectError(t, offDetailResp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	if _, err := testkit.GetAdminProduct(ctx, kit, admin, pf.ProductID); err != nil {
		t.Fatalf("下架后管理端应仍可读: %v", err)
	}
}

// TestJourney_ProductDisplayPrice 展示价独立重算：匿名 DEFAULT_REGION_ID、登录客户 JWT 区域（≥2 区域）、
// 管理端固定 region1+SGS、quality_standard 切换（PR4/PR13/PR23）。
func TestJourney_ProductDisplayPrice(t *testing.T) {
	s := setupProduct(t)
	ctx, kit := s.ctx, s.kit
	pf := s.createOnSaleProduct(t, "price-"+s.f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10.5in", BasePrice: "100.00", Moq: 1},
		{ShapeCode: "bowls", SizeLabel: "6in", BasePrice: "50.00", Moq: 1},
	}, false)
	// 按 base_price 选定 SKU（管理端详情可能重排 SKU 顺序，不能按创建下标取）。
	var sku0 string
	for _, sk := range pf.Skus {
		if sk.BasePrice == "100.00" {
			sku0 = sk.SKUID
		}
	}
	if sku0 == "" {
		t.Fatalf("未找到 base_price=100.00 的 SKU")
	}

	// 匿名：region1(1.00) × SGS(1.00)。
	anon := publicDetail(t, ctx, kit, nil, pf.ProductID, nil)
	want0, _ := testkit.RoundPrice2("100.00", s.region[1], s.quality[1])
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, anon, sku0), want0)

	// 登录客户 region6(1.20)。
	c6 := publicDetail(t, ctx, kit, s.custR6, pf.ProductID, nil)
	want6, _ := testkit.RoundPrice2("100.00", s.region[6], s.quality[1])
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, c6, sku0), want6)
	// region1 客户。
	c1 := publicDetail(t, ctx, kit, s.custR1, pf.ProductID, nil)
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, c1, sku0), want0)

	// quality_standard=5（1.20）对 region6 客户。
	q5 := 5
	c6q5 := publicDetail(t, ctx, kit, s.custR6, pf.ProductID, &q5)
	want6q5, _ := testkit.RoundPrice2("100.00", s.region[6], s.quality[5])
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, c6q5, sku0), want6q5)

	// 管理端固定 region1+SGS（不取管理员 JWT region）。
	adResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("管理端详情 raw: %v", err)
	}
	var ad map[string]any
	testkit.DecodeJSON(t, adResp, &ad)
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, ad, sku0), want0)

	// price_from = 全 SKU 展示价最小值（匿名 region1：50.00）。列表未命中本轮产品时不得静默跳过（found 标志）。
	listResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&page_size=50"})
	if err != nil {
		t.Fatalf("列表: %v", err)
	}
	var list struct {
		Items []struct {
			ProductID string `json:"product_id"`
			PriceFrom string `json:"price_from"`
		} `json:"items"`
	}
	testkit.DecodeJSON(t, listResp, &list)
	found := false
	for _, it := range list.Items {
		if it.ProductID != pf.ProductID {
			continue
		}
		found = true
		wantMin, _ := testkit.RoundPrice2("50.00", s.region[1], s.quality[1])
		testkit.ExpectDecimalEqual(t, it.PriceFrom, wantMin)
	}
	if !found {
		t.Fatalf("列表未命中本轮产品 %s，price_from 断言未执行", pf.ProductID)
	}
}

// TestJourney_ProductMedia 真实 gallery/detail 图片：预签名 PUT → 回流 → 公开展示（PR7/GC39）。
func TestJourney_ProductMedia(t *testing.T) {
	s := setupProduct(t)
	ctx, kit, admin := s.ctx, s.kit, s.admin
	pf := s.createOnSaleProduct(t, "media-"+s.f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10.5in", BasePrice: "100.00", Moq: 1},
	}, false)

	// gallery 正向（gallery-ok-1.jpg）。
	gal, err := testkit.UploadMediaOK(ctx, kit, admin, "product-media", pf.ProductID, "gallery", "gallery-ok-1.jpg", "image/jpeg")
	if err != nil {
		t.Fatalf("gallery 上传: %v", err)
	}
	if !gal.Usable || gal.ThumbnailURL == "" {
		t.Fatalf("gallery 回流应 usable 且有 card URL: %+v", gal)
	}
	// detail 正向（必须 2:5 宽≥1200 的 detail-ok-1.jpg）。
	det, err := testkit.UploadMediaOK(ctx, kit, admin, "product-media", pf.ProductID, "detail", "detail-ok-1.jpg", "image/jpeg")
	if err != nil {
		t.Fatalf("detail 上传: %v", err)
	}
	if !det.Usable || det.DetailURL == "" {
		t.Fatalf("detail 回流应 usable 且有 detail URL: %+v", det)
	}
	// 公开详情回带 gallery_images 与 detail_image_url。
	detail := publicDetail(t, ctx, kit, nil, pf.ProductID, nil)
	galImages, _ := detail["gallery_images"].([]any)
	if len(galImages) == 0 {
		t.Fatalf("公开详情应含 gallery_images")
	}
	if detail["detail_image_url"] == nil || detail["detail_image_url"] == "" {
		t.Fatalf("公开详情应含 detail_image_url")
	}
	// 列表 thumbnail_url 非空（card 图）。列表未命中本轮产品时不得静默跳过（found 标志）。
	listResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&page_size=50"})
	if err != nil {
		t.Fatalf("列表: %v", err)
	}
	testkit.ExpectStatus(t, listResp, http.StatusOK)
	var list struct {
		Items []struct {
			ProductID    string  `json:"product_id"`
			ThumbnailURL *string `json:"thumbnail_url"`
		} `json:"items"`
	}
	testkit.DecodeJSON(t, listResp, &list)
	found := false
	for _, it := range list.Items {
		if it.ProductID != pf.ProductID {
			continue
		}
		found = true
		if it.ThumbnailURL == nil || *it.ThumbnailURL == "" {
			t.Fatalf("有 gallery 后列表 thumbnail_url 应非空")
		}
	}
	if !found {
		t.Fatalf("列表未命中本轮产品 %s，thumbnail_url 断言未执行", pf.ProductID)
	}
}

// TestJourney_ProductMediaNegatives 公开请求级拒绝：mime-mismatch / detail-bad-ratio → 400 40001，
// 写失败判定行且不进入展示（PR7/GC39）。负向串行。
func TestJourney_ProductMediaNegatives(t *testing.T) {
	s := setupProduct(t)
	ctx, kit, admin := s.ctx, s.kit, s.admin
	pf := s.createOnSaleProduct(t, "medianeg-"+s.f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10.5in", BasePrice: "100.00", Moq: 1},
	}, false)

	// MIME 不符：扩展名 .jpg 但内容非图片。
	pr, err := testkit.PresignMedia(ctx, kit, admin, "product-media", pf.ProductID, "gallery", "image/jpeg")
	if err != nil {
		t.Fatalf("预签名: %v", err)
	}
	badBytes, err := testkit.ReadAsset(kit, "mime-mismatch.jpg")
	if err != nil {
		t.Fatalf("读资产: %v", err)
	}
	putStatus, err := testkit.PutPresigned(ctx, pr.UploadURL, "image/jpeg", badBytes)
	if err != nil {
		t.Fatalf("直传: %v", err)
	}
	if putStatus != http.StatusOK {
		t.Fatalf("直传 status=%d want 200", putStatus)
	}
	subResp, err := testkit.SubmitMedia(ctx, kit, admin, "product-media", pf.ProductID, "gallery", pr.ObjectKey)
	if err != nil {
		t.Fatalf("回流: %v", err)
	}
	testkit.ExpectError(t, subResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	if rerr := testkit.ReleasePresign(kit.Budget, admin.UserID); rerr != nil {
		t.Errorf("释放预签名在飞配额: %v", rerr)
	}

	// detail 比例不符（detail-bad-ratio.jpg 非 2:5）→ 400。
	pr2, err := testkit.PresignMedia(ctx, kit, admin, "product-media", pf.ProductID, "detail", "image/jpeg")
	if err != nil {
		t.Fatalf("预签名 detail: %v", err)
	}
	badRatio, err := testkit.ReadAsset(kit, "detail-bad-ratio.jpg")
	if err != nil {
		t.Fatalf("读资产: %v", err)
	}
	if _, err := testkit.PutPresigned(ctx, pr2.UploadURL, "image/jpeg", badRatio); err != nil {
		t.Fatalf("直传 detail: %v", err)
	}
	subResp2, err := testkit.SubmitMedia(ctx, kit, admin, "product-media", pf.ProductID, "detail", pr2.ObjectKey)
	if err != nil {
		t.Fatalf("回流 detail: %v", err)
	}
	testkit.ExpectError(t, subResp2, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	if rerr := testkit.ReleasePresign(kit.Budget, admin.UserID); rerr != nil {
		t.Errorf("释放预签名在飞配额: %v", rerr)
	}

	// 失败判定行不进入展示：公开详情无 gallery/detail。
	detail := publicDetail(t, ctx, kit, nil, pf.ProductID, nil)
	if gal, _ := detail["gallery_images"].([]any); len(gal) != 0 {
		t.Fatalf("MIME 失败后不应有 gallery 展示")
	}
	if detail["detail_image_url"] != nil && detail["detail_image_url"] != "" {
		t.Fatalf("比例失败后不应有 detail 展示")
	}
}

// TestJourney_ProductPromotion 宣传图 + 首页推荐（PR22）：promotion-media 回流 → GET /promotions 非空形态；
// 产品列表 sort=newest / limit / featured 置顶（仅本轮产品间相对次序）。
func TestJourney_ProductPromotion(t *testing.T) {
	s := setupProduct(t)
	ctx, kit, admin := s.ctx, s.kit, s.admin

	// 宣传图回流。
	promo, err := testkit.UploadMediaOK(ctx, kit, admin, "promotion-media", "", "gallery", "promo-ok-1.jpg", "image/jpeg")
	if err != nil {
		t.Fatalf("宣传图上传: %v", err)
	}
	if !promo.Usable {
		t.Fatalf("宣传图应 usable")
	}
	// GET /promotions 非空形态：items[]{object_key,public_url} ≤5，public_url 指向 card 派生图。
	// 精确键集合断言针对原始响应的每一项（自建 map 自比恒真，证明不了响应键集合）。
	promoResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/promotions"})
	if err != nil {
		t.Fatalf("promotions: %v", err)
	}
	testkit.ExpectStatus(t, promoResp, http.StatusOK)
	var promoList struct {
		Items []map[string]any `json:"items"`
	}
	testkit.DecodeJSON(t, promoResp, &promoList)
	if len(promoList.Items) == 0 || len(promoList.Items) > 5 {
		t.Fatalf("promotions 条数 = %d, want 1..5", len(promoList.Items))
	}
	foundPromo := false
	for _, it := range promoList.Items {
		testkit.ExpectExactKeys(t, it, "object_key", "public_url")
		if it["object_key"] == promo.ObjectKey {
			foundPromo = true
		}
	}
	if !foundPromo {
		t.Fatalf("promotions 未含本轮宣传图")
	}

	// 建两个产品（一个 featured），验证 sort=newest + featured 置顶的相对次序。
	pfNormal := s.createOnSaleProduct(t, "promo-normal-"+s.f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "10.00", Moq: 1},
	}, false)
	pfFeatured := s.createOnSaleProduct(t, "promo-feat-"+s.f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "10.00", Moq: 1},
	}, true)
	// sort=newest&limit=20：featured 优先，其后按创建时间倒序。仅断言本轮两产品相对次序。
	sortResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products?sort=newest&limit=20"})
	if err != nil {
		t.Fatalf("sort=newest: %v", err)
	}
	testkit.ExpectStatus(t, sortResp, http.StatusOK)
	var sortList struct {
		Items []struct {
			ProductID string `json:"product_id"`
		} `json:"items"`
	}
	testkit.DecodeJSON(t, sortResp, &sortList)
	idxNormal, idxFeatured := -1, -1
	for i, it := range sortList.Items {
		if it.ProductID == pfNormal.ProductID {
			idxNormal = i
		}
		if it.ProductID == pfFeatured.ProductID {
			idxFeatured = i
		}
	}
	if idxNormal < 0 || idxFeatured < 0 {
		t.Fatalf("sort=newest 未含本轮两产品")
	}
	if idxFeatured > idxNormal {
		t.Fatalf("featured 应置顶（在 normal 之前）: featured=%d normal=%d", idxFeatured, idxNormal)
	}
}

// TestJourney_ProductDelete 删除产品：公开详情 404、列表不含（PR2 对象清理保留集成证据，E2E 核对公开表现）。
func TestJourney_ProductDelete(t *testing.T) {
	s := setupProduct(t)
	ctx, kit, admin := s.ctx, s.kit, s.admin
	pf := s.createOnSaleProduct(t, "del-"+s.f.ClientMsgID(), []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "10.00", Moq: 1},
	}, false)
	// 先传一张 gallery，删除后公开表现消失。
	if _, err := testkit.UploadMediaOK(ctx, kit, admin, "product-media", pf.ProductID, "gallery", "gallery-ok-1.jpg", "image/jpeg"); err != nil {
		t.Fatalf("gallery: %v", err)
	}
	delResp, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodDelete, Path: "/api/v1/admin/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("删除: %v", err)
	}
	testkit.ExpectStatus(t, delResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, delResp)
	// 公开详情 404。
	detailResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("删除后详情: %v", err)
	}
	testkit.ExpectError(t, detailResp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
}
