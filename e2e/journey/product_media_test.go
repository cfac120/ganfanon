package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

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
	sales, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "sales", "prdsales", testkit.IdentitySpec{Language: "zh"})
	if err != nil {
		t.Fatalf("创建本轮专属销售: %v", err)
	}
	custR1, res1, err := testkit.RegisterCustomer(ctx, kit, f, "prdcust1", testkit.IdentitySpec{RegionID: 1}, sales.EmployeeNo)
	if err != nil || res1.SalesID != sales.UserID {
		t.Fatalf("注册 region1 客户未显式绑定销售: %v", err)
	}
	custR6, res6, err := testkit.RegisterCustomer(ctx, kit, f, "prdcust6", testkit.IdentitySpec{RegionID: 6}, sales.EmployeeNo)
	if err != nil || res6.SalesID != sales.UserID {
		t.Fatalf("注册 region6 客户未显式绑定销售: %v", err)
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
	if err := kit.VerifyL18Audit(ctx, "产品编辑审计", pf.ProductID, map[string]string{
		"trace_id": editResp.RequestTraceID, "service": "product-svc", "action": "product_update", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("product_update 审计未命中: %v", err)
	}
	after, err := testkit.GetAdminProduct(ctx, kit, admin, pf.ProductID)
	if err != nil || len(after.Skus) != 2 {
		t.Fatalf("编辑后 SKU 数 = %d, want 2: %v", len(after.Skus), err)
	}

	// 再建两个同关键词产品，验证跨页稳定、无重复、页参数与重复请求顺序一致。
	pf2 := s.createOnSaleProduct(t, pf.Pattern, []testkit.SkuSpec{{ShapeCode: "bowls", SizeLabel: "6in", BasePrice: "80.00", Moq: 1}}, false)
	pf3 := s.createOnSaleProduct(t, pf.Pattern, []testkit.SkuSpec{{ShapeCode: "cups-mugs", SizeLabel: "8oz", BasePrice: "60.00", Moq: 1}}, false)
	basePath := "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&category=bone-china"
	getPage := func(path string) (ids []string, page, size int, total int64) {
		r, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: path})
		if err != nil {
			t.Fatalf("列表请求: %v", err)
		}
		testkit.ExpectStatus(t, r, http.StatusOK)
		var list struct {
			Items []struct {
				ProductID string `json:"product_id"`
			} `json:"items"`
			Total    int64 `json:"total"`
			Page     int   `json:"page"`
			PageSize int   `json:"page_size"`
		}
		testkit.DecodeJSON(t, r, &list)
		for _, it := range list.Items {
			ids = append(ids, it.ProductID)
		}
		return ids, list.Page, list.PageSize, list.Total
	}
	page1, p, sz, total := getPage(basePath + "&page=1&page_size=1")
	if p != 1 || sz != 1 || total < 3 {
		t.Fatalf("分页元数据不符: page=%d size=%d total=%d", p, sz, total)
	}
	again, _, _, _ := getPage(basePath + "&page=1&page_size=1")
	if len(page1) != 1 || len(again) != 1 || page1[0] != again[0] {
		t.Fatalf("相同分页请求顺序不稳定: %v vs %v", page1, again)
	}
	page2, p2, _, _ := getPage(basePath + "&page=2&page_size=1")
	if p2 != 2 || len(page2) != 1 || page2[0] == page1[0] {
		t.Fatalf("第二页应与第一页无重复: %v vs %v", page1, page2)
	}
	page3, p3, _, _ := getPage(basePath + "&page=3&page_size=1")
	if p3 != 3 || len(page3) != 1 || page3[0] == page1[0] || page3[0] == page2[0] {
		t.Fatalf("第三页应与前两页无重复: %v / %v / %v", page1, page2, page3)
	}
	found := map[string]bool{pf.ProductID: false, pf2.ProductID: false, pf3.ProductID: false}
	for _, id := range []string{page1[0], page2[0], page3[0]} {
		if _, expected := found[id]; expected {
			found[id] = true
		}
	}
	for id, seen := range found {
		if !seen {
			t.Fatalf("前三页未找到预期本轮产品 %s", id)
		}
	}

	// 下架：公开列表不含、公开详情 404，管理端仍可读。列表须先断言 200——请求失败（如 429/5xx）解码出
	// 空列表同样「不含」本轮产品；正向对照是相同筛选条件在上架时命中过本轮产品。
	if err := testkit.SetProductStatus(s.ctx, s.kit, admin, pf.ProductID, "off_shelf"); err != nil {
		t.Fatalf("下架: %v", err)
	}
	offListResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&category=bone-china&page_size=50"})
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
	var sku0 string
	for _, sk := range pf.Skus {
		if sk.BasePrice == "100.00" {
			sku0 = sk.SKUID
		}
	}
	if sku0 == "" {
		t.Fatalf("未找到 base_price=100.00 的 SKU")
	}
	roundPrice := func(base, region, quality string) string {
		t.Helper()
		v, err := testkit.RoundPrice2(base, region, quality)
		if err != nil {
			t.Fatalf("独立计算价格: %v", err)
		}
		return v
	}

	anon := publicDetail(t, ctx, kit, nil, pf.ProductID, nil)
	want0 := roundPrice("100.00", s.region[1], s.quality[1])
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, anon, sku0), want0)
	c6 := publicDetail(t, ctx, kit, s.custR6, pf.ProductID, nil)
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, c6, sku0), roundPrice("100.00", s.region[6], s.quality[1]))
	c1 := publicDetail(t, ctx, kit, s.custR1, pf.ProductID, nil)
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, c1, sku0), want0)

	// 六档质量（0–5）均走真实公开价与下单价格复核。
	for q := 0; q <= 5; q++ {
		q := q
		detail := publicDetail(t, ctx, kit, s.custR6, pf.ProductID, &q)
		want := roundPrice("100.00", s.region[6], s.quality[q])
		testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, detail, sku0), want)
		resp, err := testkit.CreateOrderRaw(ctx, s.custR6, []testkit.OrderItemInput{{SkuID: sku0, Qty: 1, SnapshotPrice: want}}, nil, &q, "e2e price "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("质量 %d 下单: %v", q, err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		created, err := testkit.DecodeCreateOrder(resp)
		if err != nil {
			t.Fatalf("质量 %d 下单解码: %v", q, err)
		}
		if created.Order.QualityStandard != q {
			t.Fatalf("订单 quality_standard=%d, want %d", created.Order.QualityStandard, q)
		}
		testkit.ExpectDecimalEqual(t, created.Order.TotalAmount, want)
	}

	// 管理端详情与列表均固定 region 1 + SGS（不取管理员 JWT region）。
	adResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("管理端详情 raw: %v", err)
	}
	testkit.ExpectStatus(t, adResp, http.StatusOK)
	var ad map[string]any
	testkit.DecodeJSON(t, adResp, &ad)
	testkit.ExpectDecimalEqual(t, skuPriceFromDetail(t, ad, sku0), want0)

	adminListResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/products?keyword=" + url.QueryEscape(pf.Name) + "&page_size=50"})
	if err != nil {
		t.Fatalf("管理端列表: %v", err)
	}
	testkit.ExpectStatus(t, adminListResp, http.StatusOK)
	var adminList struct {
		Items []struct {
			ProductID string `json:"product_id"`
			PriceFrom string `json:"price_from"`
		} `json:"items"`
	}
	testkit.DecodeJSON(t, adminListResp, &adminList)
	foundAdmin := false
	for _, item := range adminList.Items {
		if item.ProductID == pf.ProductID {
			foundAdmin = true
			testkit.ExpectDecimalEqual(t, item.PriceFrom, roundPrice("50.00", s.region[1], s.quality[1]))
		}
	}
	if !foundAdmin {
		t.Fatalf("管理端列表未命中本轮产品")
	}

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
		testkit.ExpectDecimalEqual(t, it.PriceFrom, roundPrice("50.00", s.region[1], s.quality[1]))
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
	// 派生图真实生成且可公开读取（与宣传图同口径）：回流响应回带的公开 URL 取回须 200 且非空，
	// 否则「生成」只有 usable 标记与一个未经验证的地址。
	for _, img := range []struct{ what, url string }{{"gallery card", gal.ThumbnailURL}, {"detail", det.DetailURL}} {
		st, body, err := testkit.GetPresigned(ctx, img.url)
		if err != nil || st != http.StatusOK || len(body) == 0 {
			t.Fatalf("%s 派生图公开读取失败: status=%d err=%v", img.what, st, err)
		}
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
	put2Status, err := testkit.PutPresigned(ctx, pr2.UploadURL, "image/jpeg", badRatio)
	if err != nil {
		t.Fatalf("直传 detail: %v", err)
	}
	if put2Status != http.StatusOK {
		t.Fatalf("直传 detail status=%d want 200", put2Status)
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
	for _, tc := range []struct {
		key  string
		kind string
	}{{pr.ObjectKey, "gallery"}, {pr2.ObjectKey, "detail"}} {
		row, found, err := s.obs.MediaByObjectKey(ctx, tc.key)
		if err != nil || !found {
			t.Fatalf("失败判定行不存在: key=%s found=%v err=%v", tc.key, found, err)
		}
		if row.Usable || row.JudgedAt == nil || row.Kind != tc.kind {
			t.Fatalf("失败判定行状态不符: %+v", row)
		}
	}
}

// TestJourney_ProductPromotion 宣传图 + 首页推荐（PR22）：promotion-media 回流 → GET /promotions 非空形态；
// 产品列表 sort=newest / limit / featured 置顶（仅本轮产品间相对次序）。
func TestJourney_ProductPromotion(t *testing.T) {
	s := setupProduct(t)
	ctx, kit, admin := s.ctx, s.kit, s.admin

	promo, err := testkit.UploadMediaOK(ctx, kit, admin, "promotion-media", "", "gallery", "promo-ok-1.jpg", "image/jpeg")
	if err != nil {
		t.Fatalf("宣传图上传: %v", err)
	}
	if !promo.Usable {
		t.Fatalf("宣传图应 usable")
	}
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
	keys := make([]string, 0, len(promoList.Items))
	for _, it := range promoList.Items {
		testkit.ExpectExactKeys(t, it, "object_key", "public_url")
		key, ok := it["object_key"].(string)
		if !ok {
			t.Fatalf("promotions object_key 非字符串")
		}
		keys = append(keys, key)
	}
	mediaRows, err := s.obs.MediaByObjectKeys(ctx, keys)
	if err != nil {
		t.Fatalf("读宣传图判定行: %v", err)
	}
	foundPromo := false
	var prevTime time.Time
	for i, it := range promoList.Items {
		key := keys[i]
		row, ok := mediaRows[key]
		if !ok || row.JudgedAt == nil || row.Usable != true {
			t.Fatalf("宣传图判定行无效: %s", key)
		}
		if i > 0 && row.JudgedAt.After(prevTime) {
			t.Fatalf("宣传图未按 judged_at 倒序")
		}
		prevTime = *row.JudgedAt
		if row.ThumbnailObjectKey == nil || *row.ThumbnailObjectKey == "" {
			t.Fatalf("宣传图缺 card 派生键: %s", key)
		}
		u, err := url.Parse(it["public_url"].(string))
		if err != nil || !strings.HasSuffix(u.Path, "/"+*row.ThumbnailObjectKey) || !strings.HasSuffix(u.Path, ".card.webp") {
			t.Fatalf("public_url 未指向 card 派生图: %v", err)
		}
		if key == promo.ObjectKey {
			foundPromo = true
		}
	}
	if !foundPromo {
		t.Fatalf("promotions 未含本轮宣传图")
	}
	ownRow := mediaRows[promo.ObjectKey]
	ownURL := ""
	for _, it := range promoList.Items {
		if it["object_key"] == promo.ObjectKey {
			ownURL, _ = it["public_url"].(string)
		}
	}
	if ownURL == "" || ownRow.ThumbnailObjectKey == nil {
		t.Fatalf("本轮宣传图公开 URL 缺失")
	}
	st, body, err := testkit.GetPresigned(ctx, ownURL)
	if err != nil || st != http.StatusOK || len(body) == 0 {
		t.Fatalf("card 派生图公开读取失败: status=%d err=%v", st, err)
	}

	// 推荐排序只在本轮产品之间断言（纪律 3）：历史轮次每个都留下一个在售 featured 产品，不带筛选的
	// `sort=newest&limit=20` 会被它们占满，本轮产品迟早被挤出窗口（2026-12-23 RunID s7def004 即此转红）。
	// 三个产品共用一个本轮唯一关键字，列表按关键字过滤后恰为本轮三件。
	//
	// featured 最先创建（最旧）：只有「置顶优先」成立时它才排在两个更新的普通产品之前。若把 featured
	// 放在最后创建，期望顺序与纯 created_at 倒序相同，置顶失效也测不出来。
	grp := "promogrp-" + s.f.ClientMsgID()
	pfFeatured := s.createOnSaleProduct(t, grp+"-feat", []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "10.00", Moq: 1},
	}, true)
	featCreated, err := s.obs.ProductCreatedAt(ctx, pfFeatured.ProductID)
	if err != nil {
		t.Fatalf("读 featured 产品创建时刻: %v", err)
	}
	pfNormal1 := s.createOnSaleProduct(t, grp+"-n1", []testkit.SkuSpec{
		{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "10.00", Moq: 1},
	}, false)
	firstCreated, err := s.obs.ProductCreatedAt(ctx, pfNormal1.ProductID)
	if err != nil || !firstCreated.After(featCreated) {
		t.Fatalf("featured 须早于普通产品创建: feat=%v n1=%v err=%v", featCreated, firstCreated, err)
	}
	// 等过创建时间刻度，确保两个普通产品的 created_at 有严格先后。
	if err := kit.Eventually(ctx, "跨过分割时间刻度", pfNormal1.ProductID, 2*time.Second, func() (bool, string, error) {
		return time.Now().UTC().Sub(firstCreated) >= 10*time.Millisecond, "", nil
	}); err != nil {
		t.Fatalf("等创建时间刻度失败: %v", err)
	}
	pfNormal2 := s.createOnSaleProduct(t, grp+"-n2", []testkit.SkuSpec{
		{ShapeCode: "bowls", SizeLabel: "6in", BasePrice: "10.00", Moq: 1},
	}, false)
	secondCreated, err := s.obs.ProductCreatedAt(ctx, pfNormal2.ProductID)
	if err != nil || !secondCreated.After(firstCreated) {
		t.Fatalf("两个普通产品创建时刻未递增: %v err=%v", secondCreated, err)
	}

	listPath := "/api/v1/products?keyword=" + url.QueryEscape(grp) + "&sort=newest"
	type listProduct struct {
		ProductID string `json:"product_id"`
	}
	sortResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: listPath + "&limit=20"})
	if err != nil {
		t.Fatalf("sort=newest: %v", err)
	}
	testkit.ExpectStatus(t, sortResp, http.StatusOK)
	var sortList struct {
		Items []listProduct `json:"items"`
		Total int64         `json:"total"`
	}
	testkit.DecodeJSON(t, sortResp, &sortList)
	// 关键字限定后恰为本轮三件（按本轮 ID 精确定位，不做全局计数）。
	if len(sortList.Items) != 3 || sortList.Total != 3 {
		t.Fatalf("关键字 %s 应恰命中本轮 3 件产品: items=%d total=%d", grp, len(sortList.Items), sortList.Total)
	}
	pos := map[string]int{}
	for i, it := range sortList.Items {
		if _, dup := pos[it.ProductID]; dup {
			t.Fatalf("列表出现重复产品 %s", it.ProductID)
		}
		pos[it.ProductID] = i
	}
	// 存在性先判键：map 缺键取零值 0，直接读下标会把「不在列表里」当成「排第一」。
	posOf := func(id string) int {
		i, ok := pos[id]
		if !ok {
			t.Fatalf("sort=newest 未含本轮产品 %s（实得 %v）", id, sortList.Items)
		}
		return i
	}
	iF, i2, i1 := posOf(pfFeatured.ProductID), posOf(pfNormal2.ProductID), posOf(pfNormal1.ProductID)
	if iF >= i2 || i2 >= i1 {
		t.Fatalf("推荐顺序应为 featured(置顶，最早创建) → 新普通产品 → 旧普通产品: %d, %d, %d", iF, i2, i1)
	}

	// limit=1：首页首件是置顶的 featured——它创建最早，纯按 created_at 倒序首件应是 n2。
	oneResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: listPath + "&limit=1"})
	if err != nil {
		t.Fatalf("limit=1: %v", err)
	}
	testkit.ExpectStatus(t, oneResp, http.StatusOK)
	var oneList struct {
		Items []listProduct `json:"items"`
	}
	testkit.DecodeJSON(t, oneResp, &oneList)
	if len(oneList.Items) != 1 || oneList.Items[0].ProductID != pfFeatured.ProductID {
		ids := make([]string, 0, len(oneList.Items))
		for _, it := range oneList.Items {
			ids = append(ids, it.ProductID)
		}
		t.Fatalf("limit=1 应只返回置顶的 featured 产品，实得 %v", ids)
	}
	// limit 上界（PR22，≤20）：超限 → 400 40001。上界只在未显式传 page/page_size 时生效，故沿用
	// 同一关键字路径只加 limit=21（不锁 message：E10 未登记该文案，只锁 HTTP+code）。
	overResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: listPath + "&limit=21"})
	if err != nil {
		t.Fatalf("limit 超限: %v", err)
	}
	testkit.ExpectError(t, overResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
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
	// 公开列表（按本轮产品名精确过滤）是否含该产品：删除前先取正向对照，删除后再断言不含——
	// 请求失败时解码出空列表同样「不含」，没有对照的负向恒真。
	listPath := "/api/v1/products?keyword=" + url.QueryEscape(pf.Name) + "&page_size=50"
	publicListHas := func() bool {
		t.Helper()
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: listPath})
		if err != nil {
			t.Fatalf("公开列表: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		var list struct {
			Items []struct {
				ProductID string `json:"product_id"`
			} `json:"items"`
		}
		testkit.DecodeJSON(t, resp, &list)
		for _, it := range list.Items {
			if it.ProductID == pf.ProductID {
				return true
			}
		}
		return false
	}
	if !publicListHas() {
		t.Fatalf("删除前公开列表应含本轮产品 %s（正向对照）", pf.ProductID)
	}
	delResp, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodDelete, Path: "/api/v1/admin/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("删除: %v", err)
	}
	testkit.ExpectStatus(t, delResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, delResp)
	if err := kit.VerifyL18Audit(ctx, "产品删除审计", pf.ProductID, map[string]string{
		"trace_id": delResp.RequestTraceID, "service": "product-svc", "action": "product_delete", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("product_delete 审计未命中: %v", err)
	}
	// 公开详情 404、公开列表不含。
	detailResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/products/" + pf.ProductID, BusinessID: pf.ProductID})
	if err != nil {
		t.Fatalf("删除后详情: %v", err)
	}
	testkit.ExpectError(t, detailResp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	if publicListHas() {
		t.Fatalf("删除后公开列表仍含本轮产品 %s", pf.ProductID)
	}
}
