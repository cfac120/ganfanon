// Package product 承载产品域的业务规则与事务编排（GC25：编排只在 service 层）。
package product

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/services/product-svc/internal/client"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// objectStore 是对象存储端口（*MediaClient 直接满足；测试注入假实现）。
type objectStore interface {
	HeadObject(ctx context.Context, logicalBucket, key string) (size int64, contentType string, err error)
	GetObject(ctx context.Context, logicalBucket, key string) ([]byte, string, error)
	PutObject(ctx context.Context, logicalBucket, key, contentType string, data []byte) error
	DeleteObject(ctx context.Context, logicalBucket, key string) error
	PresignPut(ctx context.Context, logicalBucket, key, contentType string, ttl time.Duration) (string, error)
	PublicURL(objectKey string) string
}

// UserReader 是 user-svc 只读调用端口（*client.UserClient 直接满足；测试注入假实现）。
type UserReader interface {
	ListUsersByIDs(ctx context.Context, ids []string) ([]*userv1.UserContact, error)
}

// CouponCounter 是可用券计数端口（coupon.Service 实现，SV102 available_coupon_count 数据源）。
type CouponCounter interface {
	CountAvailableForProduct(ctx context.Context, customerID, categoryCode, pattern string) (int, error)
}

// errAlreadyJudged 是媒体回流 CAS 败者哨兵：使 TxRunner 回滚后重读登记行返回既有判定
// （PR1 / GC29a「仅一次首次判定」的并发败者口径）。
var errAlreadyJudged = errors.New("product: media already judged")

// Service 是产品域聚合服务（显式注入，ST8）。
type Service struct {
	store         store.Store
	userClient    UserReader
	rdb           *redis.Client
	s3            objectStore
	couponCounter CouponCounter
	tx            service.TxRunner
	regionDefault int8
	bizLoc        *time.Location
	now           func() time.Time
}

// Deps 是 Service 的显式依赖集合。
type Deps struct {
	Store         store.Store
	UserClient    UserReader
	RDB           *redis.Client
	S3            objectStore
	CouponCounter CouponCounter
	Tx            service.TxRunner
	RegionDefault int8
	Loc           *time.Location
	Now           func() time.Time
}

// NewService 构造产品服务。
func NewService(d Deps) *Service {
	return &Service{
		store: d.Store, userClient: d.UserClient, rdb: d.RDB, s3: d.S3,
		couponCounter: d.CouponCounter, tx: d.Tx, regionDefault: d.RegionDefault,
		bizLoc: d.Loc, now: d.Now,
	}
}

// SetCouponCounter 注入可用券计数端口（coupon.Service 实现）。
// 用于解除 CouponCounter ↔ CatalogPricer 的回环依赖：coupon.Service 构造时需 Catalog=本服务，
// 故本服务的计数端口只能在其后回填——main 必须调用一次，否则 §9.2 GET /products/{id} 的
// `available_coupon_count` 在 customer 登录态恒为 null（匿名态才允许 null）。
func (s *Service) SetCouponCounter(c CouponCounter) { s.couponCounter = c }

func (s *Service) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

var basePricePattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})([.][0-9]{1,2})?$`)

// NormalizeBasePrice 校验并归一化 REST DECIMAL(12,2) 金额（GC26 / PR1）。
func NormalizeBasePrice(raw string) (string, error) {
	if !basePricePattern.MatchString(raw) {
		return "", apperr.ErrInvalidParam.WithMessage("base_price must be a canonical DECIMAL(12,2)")
	}
	price, ok := new(big.Rat).SetString(raw)
	if !ok || price.Sign() <= 0 {
		return "", apperr.ErrInvalidParam.WithMessage("base_price must be greater than 0")
	}
	return price.FloatString(2), nil
}

// --- 产品 CRUD（PR2） ---

// CreateProduct 创建 SPU + skus[]（同事务）：校验白名单 / base_price>0 / moq>0 → 落库 → 审计。
func (s *Service) CreateProduct(ctx context.Context, in CreateProductReq) (*AdminProductDetailResp, error) {
	p, skus, err := s.buildProduct(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.CreateProductTx(ctx, tx, *p, skus)
	}); err != nil {
		return nil, fmt.Errorf("product: create: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "product_create", "product:"+p.ID, "success")
	return s.GetAdminProduct(ctx, p.ID)
}

// UpdateProduct 编辑 SPU（skus[] 全量覆盖同事务）：同值 → 直接返回现值不写审计（PR2）。
func (s *Service) UpdateProduct(ctx context.Context, productID string, in CreateProductReq) (*AdminProductDetailResp, error) {
	cur, err := s.store.GetProduct(ctx, productID)
	if err != nil {
		return nil, mapStoreErr(err, "get product")
	}
	curSkus, err := s.store.ListSkusByProduct(ctx, productID)
	if err != nil {
		return nil, fmt.Errorf("product: list skus: %w", err)
	}
	next, nextSkus, err := s.buildProduct(ctx, in)
	if err != nil {
		return nil, err
	}
	next.ID = productID
	for i := range nextSkus {
		nextSkus[i].ProductID = productID
	}
	next.CreatedAt = cur.CreatedAt
	next.Status = cur.Status
	next.Featured = in.Featured
	now := s.nowTime()
	next.UpdatedAt = now
	if productEqual(*cur, *next) && skusEqual(curSkus, nextSkus) {
		return s.GetAdminProduct(ctx, productID)
	}
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdateProductTx(ctx, tx, *next, nextSkus)
	}); err != nil {
		return nil, fmt.Errorf("product: update: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "product_update", "product:"+productID, "success")
	return s.GetAdminProduct(ctx, productID)
}

// DeleteProduct 删除 SPU：先枚举媒体行 → 事务级联删行 → 提交后 best-effort 删对象（PR2/PR7）。
func (s *Service) DeleteProduct(ctx context.Context, productID string) error {
	if _, err := s.store.GetProduct(ctx, productID); err != nil {
		return mapStoreErr(err, "get product")
	}
	media, err := s.store.ListMediaByProductAll(ctx, productID)
	if err != nil {
		return fmt.Errorf("product: list media: %w", err)
	}
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.DeleteProductTx(ctx, tx, productID)
	}); err != nil {
		return fmt.Errorf("product: delete: %w", err)
	}
	for _, m := range media {
		for _, key := range mediaObjectKeys(m) {
			if err := s.s3.DeleteObject(ctx, m.Bucket, key); err != nil {
				logger.LFromContext(ctx).Warn("product: delete object failed (best-effort)",
					zap.String("object_key", key), zap.Error(err))
			}
		}
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "product_delete", "product:"+productID, "success")
	return nil
}

// SetProductStatus 上下架：status ∈ {on_sale, off_shelf}（draft 不可设，PR2）；同值不写审计。
func (s *Service) SetProductStatus(ctx context.Context, productID, status string) (*AdminProductDetailResp, error) {
	if status != model.StatusOnSale && status != model.StatusOffShelf {
		return nil, apperr.ErrInvalidParam.WithMessage("status must be on_sale or off_shelf")
	}
	cur, err := s.store.GetProduct(ctx, productID)
	if err != nil {
		return nil, mapStoreErr(err, "get product")
	}
	if cur.Status == status {
		return s.GetAdminProduct(ctx, productID)
	}
	// 状态变更不动 SKU 集：UpdateProductTx 是 skus[] 全量覆盖语义（PR2），
	// 空列表会把 SKU 删光——此处读现行并原样回传。
	curSkus, err := s.store.ListSkusByProduct(ctx, productID)
	if err != nil {
		return nil, fmt.Errorf("product: list skus: %w", err)
	}
	cur.Status = status
	cur.UpdatedAt = s.nowTime()
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdateProductTx(ctx, tx, *cur, curSkus)
	}); err != nil {
		return nil, fmt.Errorf("product: set status: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "product_update", "product:"+productID, "success")
	return s.GetAdminProduct(ctx, productID)
}

// buildProduct 校验并组装 SPU + SKU 模型（PR1/PR2/PR3 校验口径）。
func (s *Service) buildProduct(ctx context.Context, in CreateProductReq) (*model.Product, []model.Sku, error) {
	if !model.ValidCategoryCode(in.Category) {
		return nil, nil, apperr.ErrInvalidParam.WithMessage("invalid category")
	}
	cat, err := s.store.GetCategoryByCode(ctx, in.Category)
	if err != nil {
		return nil, nil, mapStoreErr(err, "get category")
	}
	if in.Pattern == "" {
		return nil, nil, apperr.ErrInvalidParam.WithMessage("pattern is required")
	}
	// PR1 列宽前置校验（GC6）：utf8mb4 下 VARCHAR(n) 计**字符**而非字节，故按 rune 计数、
	// 与券侧 buildTemplate 对同一 `pattern VARCHAR(64)` 的校验同款。不前置拦则超长值穿透到
	// MySQL 严格模式（1406 Data too long）→ 裸 error → 500，而非 400。
	if runeLen(in.Name) > 255 {
		return nil, nil, apperr.ErrInvalidParam.WithMessage("name exceeds 255 characters")
	}
	if runeLen(in.Pattern) > 64 {
		return nil, nil, apperr.ErrInvalidParam.WithMessage("pattern exceeds 64 characters")
	}
	if len(in.Skus) == 0 {
		return nil, nil, apperr.ErrInvalidParam.WithMessage("skus must not be empty")
	}
	now := s.nowTime()
	p := &model.Product{
		ID:          uuid.NewString(),
		CategoryID:  cat.ID,
		Name:        in.Name,
		Description: in.Description,
		Pattern:     in.Pattern,
		Status:      model.StatusDraft,
		Featured:    in.Featured,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	skus := make([]model.Sku, 0, len(in.Skus))
	for _, si := range in.Skus {
		if !model.ValidShapeCode(si.ShapeCode) {
			return nil, nil, apperr.ErrInvalidParam.WithMessage("invalid shape_code")
		}
		if runeLen(si.SizeLabel) > 64 {
			return nil, nil, apperr.ErrInvalidParam.WithMessage("size_label exceeds 64 characters")
		}
		basePrice, err := NormalizeBasePrice(si.BasePrice)
		if err != nil {
			return nil, nil, err
		}
		if si.Moq == 0 {
			return nil, nil, apperr.ErrInvalidParam.WithMessage("moq must be greater than 0")
		}
		specs := (*string)(nil)
		if len(si.Specs) > 0 {
			raw := string(si.Specs)
			specs = &raw
		}
		skus = append(skus, model.Sku{
			ID:        uuid.NewString(),
			ProductID: p.ID,
			ShapeCode: si.ShapeCode,
			SizeLabel: si.SizeLabel,
			Specs:     specs,
			BasePrice: basePrice,
			Moq:       si.Moq,
			CreatedAt: now,
			UpdatedAt: now,
		})
	}
	return p, skus, nil
}

// --- 浏览（PR4 / PR8 / PR22） ---

// ListProducts 浏览侧列表：在售谓词 + 逐 SPU price_from（全 SKU 展示价最小值）+
// thumbnail_url（judged_at 升序首张 usable gallery card，§9.2 唯一登记规则）。
func (s *Service) ListProducts(ctx context.Context, q ListProductsQuery) (*ProductListResp, error) {
	if err := service.CheckPaging(q.Page, q.PageSize); err != nil {
		return nil, err // GC23：上界越界 → 400，不得穿透成 500
	}
	if err := checkCategoryFilter(q.CategoryCode); err != nil {
		return nil, err
	}
	region := q.RegionID
	if region == 0 {
		region = s.regionDefault
	}
	quality := qualityFromPtr(q.QualityStandard)
	items, total, err := s.store.ListProducts(ctx, store.ProductQuery{
		Keyword: q.Keyword, CategoryCode: q.CategoryCode,
		Page: q.Page, PageSize: q.PageSize, Sort: q.Sort, Limit: q.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("product: list: %w", err)
	}
	page, pageSize := normalizePage(q)
	listItems, err := s.productListItems(ctx, items, region, quality)
	if err != nil {
		return nil, err
	}
	return &ProductListResp{Total: total, Page: page, PageSize: pageSize, Items: listItems}, nil
}

// checkCategoryFilter §9.2 / PR8：`category` 查询参数**只接受 L1 材质 code**（PR3 五值）。
// gRPC 侧由 protovalidate 的 `in` 白名单承载（ListProductsRequest.category_id）；REST 侧 binding tag
// 是字符串字面量、无法插值常量（再写一份即成白名单的第四份副本，proto 已就三份副本给出同改提示），
// 故在 service 入口以 model.ValidCategoryCode 为唯一取值源校验；非法值 → 400，不静默返空列表。
func checkCategoryFilter(code string) error {
	if code != "" && !model.ValidCategoryCode(code) {
		return apperr.ErrInvalidParam.WithMessage("invalid category")
	}
	return nil
}

// GetProductDetail 公开详情：非在售 → ErrNotFound（PR9 公开浏览不暴露非在售商品）。
// customerID 非空（customer 登录态）时回带 available_coupon_count（SV102 口径，
// 匿名 / 非 customer 为 null）。
func (s *Service) GetProductDetail(ctx context.Context, regionID int8, qualityStd uint32, productID, customerID string) (*ProductDetailResp, error) {
	// PR4 / §9.2 本行：未登录访客 / claim 缺失（M7 匿名放行 → CtxRegionID 返 0）
	// 一律按 DEFAULT_REGION_ID 取系数计算展示价，不得把 0 当区域值带去查系数表（0 非合法区域，LO1）。
	if regionID == 0 {
		regionID = s.regionDefault
	}
	p, err := s.store.GetProduct(ctx, productID)
	if err != nil {
		return nil, mapStoreErr(err, "get product")
	}
	if p.Status != model.StatusOnSale {
		return nil, apperr.ErrNotFound
	}
	return s.detailResp(ctx, *p, detailOpts{region: regionID, quality: qualityStd, customerID: customerID})
}

// adminPricingRegionID 固定东亚区域，管理端预览不受管理员 JWT region 或 DEFAULT_REGION_ID 影响。
const adminPricingRegionID = int8(1)

// GetAdminProduct 管理端详情（全状态，PR9 管理端读不受在售约束）。
func (s *Service) GetAdminProduct(ctx context.Context, productID string) (*AdminProductDetailResp, error) {
	p, err := s.store.GetProduct(ctx, productID)
	if err != nil {
		return nil, mapStoreErr(err, "get product")
	}
	base, err := s.detailResp(ctx, *p, detailOpts{region: adminPricingRegionID, quality: service.QualitySGS, admin: true})
	if err != nil {
		return nil, err
	}
	return &AdminProductDetailResp{ProductDetailResp: *base, Status: p.Status}, nil
}

// detailOpts 是详情响应的取价区域 / 质量标准与可见性上下文（admin = 编辑表单回填 base_price）。
type detailOpts struct {
	region     int8
	quality    uint32
	customerID string
	admin      bool
}

// detailResp 组装详情响应（SKU 矩阵逐行价 + gallery/detail 图 + 可选可用券计数）。
func (s *Service) detailResp(ctx context.Context, p model.Product, opts detailOpts) (*ProductDetailResp, error) {
	skus, err := s.store.ListSkusByProduct(ctx, p.ID)
	if err != nil {
		return nil, fmt.Errorf("product: list skus: %w", err)
	}
	categoryCode, err := s.categoryCodeByID(ctx, p.CategoryID)
	if err != nil {
		return nil, err
	}
	tables := pricingTables{}
	if len(skus) > 0 {
		tables, err = s.loadPricingTables(ctx)
		if err != nil {
			return nil, err
		}
	}
	resp := &ProductDetailResp{
		ProductID: p.ID, Name: p.Name, Pattern: p.Pattern, Category: categoryCode,
		Description: p.Description, Featured: p.Featured,
		GalleryImages: []GalleryImage{}, Skus: []DetailSkuItem{},
	}
	for _, sku := range skus {
		price, err := tables.price(sku.BasePrice, opts.region, opts.quality)
		if err != nil {
			return nil, err
		}
		var specs json.RawMessage
		if sku.Specs != nil {
			specs = json.RawMessage(*sku.Specs)
		}
		item := DetailSkuItem{
			SKUID: sku.ID, ShapeCode: sku.ShapeCode, SizeLabel: sku.SizeLabel,
			Specs: specs, Moq: sku.Moq, Price: price,
		}
		if opts.admin {
			item.BasePrice = sku.BasePrice // 编辑表单回填，不得以区域展示价替代
		}
		resp.Skus = append(resp.Skus, item)
	}
	media, err := s.store.ListUsableMediaByProduct(ctx, p.ID)
	if err != nil {
		return nil, fmt.Errorf("product: list usable media: %w", err)
	}
	for _, m := range media {
		switch {
		case m.Kind == model.KindGallery && m.ThumbnailObjectKey != nil:
			resp.GalleryImages = append(resp.GalleryImages, GalleryImage{ThumbnailURL: s.s3.PublicURL(*m.ThumbnailObjectKey)})
		case m.Kind == model.KindDetail && m.DetailObjectKey != nil:
			u := s.s3.PublicURL(*m.DetailObjectKey)
			resp.DetailImageURL = &u
		}
	}
	if opts.customerID != "" && s.couponCounter != nil {
		n, err := s.couponCounter.CountAvailableForProduct(ctx, opts.customerID, categoryCode, p.Pattern)
		if err != nil {
			return nil, err
		}
		resp.AvailableCouponCount = &n
	}
	return resp, nil
}

// ListAdminProducts 管理端列表（全状态 + description + featured）。
func (s *Service) ListAdminProducts(ctx context.Context, q ListProductsQuery) (*AdminProductListResp, error) {
	if err := service.CheckPaging(q.Page, q.PageSize); err != nil {
		return nil, err // GC23：上界越界 → 400，不得穿透成 500
	}
	if err := checkCategoryFilter(q.CategoryCode); err != nil {
		return nil, err
	}
	items, total, err := s.store.ListAdminProducts(ctx, store.ProductQuery{
		Keyword: q.Keyword, CategoryCode: q.CategoryCode,
		Page: q.Page, PageSize: q.PageSize, Sort: q.Sort, Limit: q.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("product: list admin: %w", err)
	}
	page, pageSize := normalizePage(q)
	listItems, err := s.productListItems(ctx, items, adminPricingRegionID, service.QualitySGS)
	if err != nil {
		return nil, err
	}
	resp := &AdminProductListResp{Total: total, Page: page, PageSize: pageSize, Items: make([]AdminProductListItem, 0, len(listItems))}
	for i, item := range listItems {
		p := items[i]
		resp.Items = append(resp.Items, AdminProductListItem{
			ProductID: item.ProductID, Name: item.Name, Pattern: item.Pattern,
			Category: item.Category, Status: p.Status, Description: p.Description,
			Featured: p.Featured, ThumbnailURL: item.ThumbnailURL, PriceFrom: item.PriceFrom,
		})
	}
	return resp, nil
}

// auditActionCategoryList 是 PR3 分类语言取数的审计 action（L18 product-svc 组登记值）。
// E11 要求出站兜底必须落 WARN 审计，而 L18 是 action 清单的唯一事实源，故本值与 L18 同改。
const auditActionCategoryList = "category_list"

// ListCategories 分类列表：登录态按用户语言取展示名（ListUsersByIDs），
// 失败 / 未命中 / 缺失回退 en（fail-open WARN，PR3 取数回退口径）。
func (s *Service) ListCategories(ctx context.Context, userID string) ([]CategoryItem, error) {
	lang := "en"
	if userID != "" && s.userClient != nil {
		contacts, err := s.userClient.ListUsersByIDs(ctx, []string{userID})
		switch {
		case errors.Is(err, apperr.ErrServiceUnavailable):
			logger.LFromContext(ctx).Warn("list categories: user-svc unavailable, fallback en", zap.Error(err))
		case err != nil:
			// E11：未登记 code 兜底 → WARN 审计（resource 取固定占位 `-`，L20 ②：无单一实体关联）。
			// 两路均 fail-open 回退 en（PR3：分类列表不得因 user-svc 抖动整体 503）。
			if client.FellBack(err) {
				logger.AuditFailureWithFields(logger.LFromContext(ctx), userID,
					auditActionCategoryList, "-", "failed", zap.Error(err))
			} else {
				logger.LFromContext(ctx).Warn("list categories: list users failed, fallback en", zap.Error(err))
			}
		case len(contacts) > 0 && contacts[0].Language != "":
			lang = contacts[0].Language
		}
	}
	cats, err := s.store.ListCategories(ctx)
	if err != nil {
		return nil, fmt.Errorf("product: list categories: %w", err)
	}
	out := make([]CategoryItem, 0, len(cats))
	for _, c := range cats {
		out = append(out, CategoryItem{ID: c.ID, Code: c.Code, Name: localizedName(c.NameI18N, lang)})
	}
	return out, nil
}

// ListPromotions 首页宣传位：固定 5 条 usable 宣传 card + public_url 拼接（PR22）。
func (s *Service) ListPromotions(ctx context.Context) ([]PromotionItem, error) {
	media, err := s.store.ListPromotionCards(ctx, 5)
	if err != nil {
		return nil, fmt.Errorf("product: list promotions: %w", err)
	}
	out := make([]PromotionItem, 0, len(media))
	for _, m := range media {
		if m.ThumbnailObjectKey == nil || *m.ThumbnailObjectKey == "" {
			logger.LFromContext(ctx).Warn("product: usable promotion missing card object", zap.String("object_key", m.ObjectKey))
			continue
		}
		out = append(out, PromotionItem{ObjectKey: m.ObjectKey, PublicURL: s.s3.PublicURL(*m.ThumbnailObjectKey)})
	}
	return out, nil
}

// --- 计价（PR4 / PR13 / PR23 / GC26——唯一计价点） ---

// displayPrice ROUND(base × 区域系数 × 质量系数, 2)（big.Rat half-up，禁浮点）。
func (s *Service) displayPrice(ctx context.Context, basePrice string, regionID int8, qualityStd uint32) (string, error) {
	tables, err := s.loadPricingTables(ctx)
	if err != nil {
		return "", err
	}
	return tables.price(basePrice, regionID, qualityStd)
}

// PriceCouponLines 逐行反查 SKU/SPU 并复用调用方提交的下单复核价（PR16 / PR20）。
// 品类、花色与在售状态仍由本服务权威校验，但不再读取当前系数表重算价格，避免与 CR2 ② 分叉。
func (s *Service) PriceCouponLines(ctx context.Context, items []coupon.SkuQty) ([]coupon.PricedCouponLine, error) {
	cats, err := s.store.ListCategories(ctx)
	if err != nil {
		return nil, fmt.Errorf("product: list categories: %w", err)
	}
	codeByID := make(map[string]string, len(cats))
	for _, c := range cats {
		codeByID[c.ID] = c.Code
	}
	out := make([]coupon.PricedCouponLine, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	skuIDs := make([]string, len(items))
	for i, item := range items {
		skuIDs[i] = item.SKUID
	}
	skus, err := s.store.GetSkusByIDs(ctx, skuIDs)
	if err != nil {
		return nil, fmt.Errorf("product: batch get skus: %w", err)
	}
	productIDs := make([]string, 0, len(items))
	seenProducts := make(map[string]bool, len(items))
	for _, item := range items {
		sku, ok := skus[item.SKUID]
		if !ok {
			return nil, mapStoreErr(store.ErrNotFound, "get sku")
		}
		if !seenProducts[sku.ProductID] {
			seenProducts[sku.ProductID] = true
			productIDs = append(productIDs, sku.ProductID)
		}
	}
	products, err := s.store.GetProductsByIDs(ctx, productIDs)
	if err != nil {
		return nil, fmt.Errorf("product: batch get products: %w", err)
	}
	for _, item := range items {
		sku := skus[item.SKUID]
		p, ok := products[sku.ProductID]
		if !ok {
			return nil, mapStoreErr(store.ErrNotFound, "get product")
		}
		if p.Status != model.StatusOnSale {
			return nil, apperr.ErrFailedPrecondition.WithMessage("product is not on sale")
		}
		out = append(out, coupon.PricedCouponLine{
			SKUID: sku.ID, ProductID: p.ID, Category: codeByID[p.CategoryID],
			Pattern: p.Pattern, Qty: item.Qty, OriginalPrice: item.OriginalPrice,
		})
	}
	return out, nil
}

// --- gRPC 被调承载（PR9——组件③ 薄壳直接转发） ---

// GetSkuSnapshot 反查 skus→products；所属 SPU 非在售 → FailedPrecondition（PR9）。
func (s *Service) GetSkuSnapshot(ctx context.Context, skuID string) (*SkuSnapshot, error) {
	sku, err := s.store.GetSku(ctx, skuID)
	if err != nil {
		return nil, mapStoreErr(err, "get sku")
	}
	p, err := s.store.GetProduct(ctx, sku.ProductID)
	if err != nil {
		return nil, mapStoreErr(err, "get product")
	}
	if p.Status != model.StatusOnSale {
		return nil, apperr.ErrFailedPrecondition.WithMessage("product is not on sale")
	}
	code, err := s.categoryCodeByID(ctx, p.CategoryID)
	if err != nil {
		return nil, err
	}
	return &SkuSnapshot{
		SKUID: sku.ID, ProductID: p.ID, Category: code,
		ProductName: p.Name, Spec: s.skuSpec(*sku), Moq: sku.Moq, Pattern: p.Pattern,
	}, nil
}

// skuSpec 单行规格摘要 "{model.ShapeDisplay} / {size_label}"；套装追加 specs.composition（PR9）。
func (s *Service) skuSpec(sku model.Sku) string {
	spec := model.ShapeDisplay[sku.ShapeCode] + " / " + sku.SizeLabel
	if sku.ShapeCode == "set" && sku.Specs != nil {
		var m map[string]any
		if json.Unmarshal([]byte(*sku.Specs), &m) == nil {
			if comp, ok := m["composition"].(string); ok && comp != "" {
				spec += " (" + comp + ")"
			}
		}
	}
	return spec
}

// GetProductPrice 区域价查询（PR9）：非在售 → FailedPrecondition；qualityStd nil = SGS(1)。
func (s *Service) GetProductPrice(ctx context.Context, skuID string, regionID uint32, qualityStd *uint32) (string, error) {
	sku, err := s.store.GetSku(ctx, skuID)
	if err != nil {
		return "", mapStoreErr(err, "get sku")
	}
	p, err := s.store.GetProduct(ctx, sku.ProductID)
	if err != nil {
		return "", mapStoreErr(err, "get product")
	}
	if p.Status != model.StatusOnSale {
		return "", apperr.ErrFailedPrecondition.WithMessage("product is not on sale")
	}
	quality := service.QualitySGS
	if qualityStd != nil {
		quality = *qualityStd
	}
	return s.displayPrice(ctx, sku.BasePrice, int8(regionID), quality)
}

// GRPCGetProduct 预留方法：非在售 SPU → FailedPrecondition（PR9 登记口径）。
func (s *Service) GRPCGetProduct(ctx context.Context, productID string) (*AdminProductDetailResp, error) {
	detail, err := s.GetAdminProduct(ctx, productID)
	if err != nil {
		return nil, err
	}
	if detail.Status != model.StatusOnSale {
		return nil, apperr.ErrFailedPrecondition.WithMessage("product is not on sale")
	}
	return detail, nil
}

// GRPCListProducts 预留方法：仅返回在售 SPU（PR9 登记口径）。
func (s *Service) GRPCListProducts(ctx context.Context, q ListProductsQuery) (*ProductListResp, error) {
	return s.ListProducts(ctx, q)
}

// GetProductStats Dashboard 统计（PR9）：topN<0 → InvalidArgument；按 products.created_at 过滤。
func (s *Service) GetProductStats(ctx context.Context, start, end *time.Time, topN int) (*ProductStatsResp, error) {
	if topN < 0 {
		return nil, apperr.ErrInvalidParam.WithMessage("top_n must not be negative")
	}
	// §3.9 P3 ②：`TimeRange` 的 start_time > end_time 属空区间，**返回全零聚合 + WARN**
	// （U14 同款，服务层承担、proto 注解不拦：Timestamp 具显式存在性，epoch 0 是合法边界值）。
	// 不补本判定则逆序区间静默返回全零，Dashboard 上无法区分「真没有」与「入参写反」。
	if start != nil && end != nil && start.After(*end) {
		logger.LFromContext(ctx).Warn("product stats: empty time range (start_time > end_time), returning zero aggregate",
			zap.Time("start_time", *start), zap.Time("end_time", *end))
		return &ProductStatsResp{CategoryDistribution: map[string]int64{}}, nil
	}
	stats, err := s.store.GetProductStats(ctx, start, end, topN)
	if err != nil {
		return nil, fmt.Errorf("product: stats: %w", err)
	}
	return &ProductStatsResp{
		TotalProducts: stats.TotalProducts, OnSaleProducts: stats.OnSaleProducts,
		OffShelfProducts: stats.OffShelfProducts, CategoryDistribution: stats.CategoryDistribution,
	}, nil
}

// --- 媒体（PR5 / PR7 / GC29 / GC29a / GC39 / GC47） ---

// PresignMedia 预签名 PUT：GC29a 双闸门 Lua 计数 → 白名单校验 → object_key 生成 →
// 同事务登记行（usable=0）→ 预签名 5min（限定 Content-Type）→ 审计。
func (s *Service) PresignMedia(ctx context.Context, userID string, in PresignMediaReq) (*PresignMediaResp, error) {
	if in.Bucket != model.BucketProductMedia && in.Bucket != model.BucketPromotionMedia {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid bucket")
	}
	if in.Bucket == model.BucketPromotionMedia && in.Kind != model.KindGallery {
		return nil, apperr.ErrInvalidParam.WithMessage("promotion-media only supports gallery")
	}
	if in.Bucket == model.BucketProductMedia && in.Kind != model.KindGallery && in.Kind != model.KindDetail {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid kind")
	}
	if in.Bucket == model.BucketProductMedia && in.ProductID == "" {
		return nil, apperr.ErrInvalidParam.WithMessage("product_id required for product-media")
	}
	ext, ok := contentTypeExt(in.ContentType)
	if !ok {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid content_type")
	}

	// object key 先生成（服务端生成，GC39）：quota 超限的审计 resource = media:{object_key}。
	entity := "promo"
	if in.ProductID != "" {
		entity = in.ProductID
	}
	objectKey := fmt.Sprintf("%s/%s/%s.%s", in.Bucket, entity, uuid.NewString(), ext)

	// GC29a 双闸门（单个 Lua 原子脚本）。
	day := s.bizLocTime().Format("2006-01-02")
	dayKey := "upload:presign:" + userID + ":" + day
	pendKey := "upload:presign_pend:" + userID
	res, err := s.rdb.Eval(ctx, presignQuotaLua, []string{dayKey, pendKey}, nextMidnightUnix(s.bizLocTime())).Result()
	if err != nil {
		service.IncRedisWriteFailed("presign_daily")
		return nil, fmt.Errorf("product: presign quota: %w", err)
	}
	parts, ok := res.([]any)
	if !ok || len(parts) < 1 {
		s.rollbackPresignQuota(ctx, dayKey, pendKey)
		return nil, fmt.Errorf("product: presign quota: bad lua result")
	}
	if code, _ := parts[0].(int64); code != 0 {
		reason := "daily_quota"
		if code == 2 {
			reason = "concurrent_limit"
		}
		IncUploadPresignRejected(reason)
		logger.Audit(logger.LFromContext(ctx), userID, "presign", "media:"+objectKey, "quota_exceeded")
		return nil, apperr.ErrRateLimitExceeded
	}
	row := model.Media{
		ObjectKey: objectKey,
		Bucket:    in.Bucket,
		Kind:      in.Kind,
		// GC29a：pend 计数的记账方——回流首次判定后的 DECR 必须打在同一键上（见 decrPend）。
		PresignedBy: &userID,
		CreatedAt:   s.nowTime(),
	}
	if in.ProductID != "" {
		row.ProductID = &in.ProductID
	}
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.InsertMediaTx(ctx, tx, row)
	}); err != nil {
		s.rollbackPresignQuota(ctx, dayKey, pendKey)
		return nil, fmt.Errorf("product: presign insert: %w", err)
	}

	url, err := s.s3.PresignPut(ctx, in.Bucket, objectKey, in.ContentType, 5*time.Minute)
	if err != nil {
		s.rollbackPresignQuota(ctx, dayKey, pendKey)
		if cleanupErr := s.tx(ctx, func(tx *sql.Tx) error {
			return s.store.DeleteMediaTx(ctx, tx, objectKey)
		}); cleanupErr != nil {
			logger.LFromContext(ctx).Warn("product: cleanup failed presign row", zap.String("object_key", objectKey), zap.Error(cleanupErr))
		}
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), userID, "presign", "media:"+objectKey, "success")
	return &PresignMediaResp{ObjectKey: objectKey, UploadURL: url, ExpiresAt: s.nowTime().Add(5 * time.Minute)}, nil
}

// SubmitMedia 媒体回流：幂等快速路径 → HeadObject 复核 → 事务外派生图 → 事务内 CAS 收口 →
// 提交后删旧对象 / DECR pend / 审计；复核不合规路径同款 CAS 写失败判定行。
// userID = **本次回流提交人**（media_upload 审计的发起人，L26）；pend 计数的 DECR 则按
// GC29a 打在**预签名人**键上（取登记行 presigned_by，与 INCR 同一记账方）。
func (s *Service) SubmitMedia(ctx context.Context, userID string, in SubmitMediaReq) (*SubmitMediaResp, error) {
	row, replay, err := s.loadPresignRow(ctx, in)
	if replay != nil || err != nil {
		return replay, err
	}
	thumbKey, detailKey, replay, err := s.deriveMedia(ctx, userID, in, row)
	if replay != nil || err != nil {
		return replay, err
	}
	return s.judgeMedia(ctx, userID, in, row, thumbKey, detailKey)
}

// loadPresignRow 读登记行并做元数据比对；已判定行直接重放既有判定（replay 非 nil）。
func (s *Service) loadPresignRow(ctx context.Context, in SubmitMediaReq) (*model.Media, *SubmitMediaResp, error) {
	row, err := s.store.GetMediaByObjectKey(ctx, in.ObjectKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, apperr.ErrInvalidParam.WithMessage("unknown object_key")
		}
		return nil, nil, mapStoreErr(err, "get media")
	}
	// 字段与登记行逐项比对对首次与重复回流均生效（不一致 → 400，不 DECR、不写 judged_at）。
	if row.Bucket != in.Bucket || derefStr(row.ProductID) != in.ProductID || row.Kind != in.Kind {
		return nil, nil, apperr.ErrInvalidParam.WithMessage("metadata mismatch with presign row")
	}
	// 幂等快速路径：已判定 → 返回既有判定；失败判定仍按 §9.2 返回 400。
	if row.JudgedAt != nil {
		resp, err := replayJudgedMedia(row, s.s3)
		return row, resp, err
	}
	// 已被 24h 未回流清理认领 → 拒绝回流（§9.2 该行：409 + 固定文案，不写 judged_at、不 DECR）。
	// 判定 CAS 亦带 cleanup_claimed_at IS NULL 守卫，此处提前拦截可省掉无谓的 HeadObject 与派生图生成。
	if row.CleanupClaimedAt != nil {
		return nil, nil, apperr.ErrFailedPrecondition.WithMessage("media upload expired")
	}
	return row, nil, nil
}

// deriveMedia 事务外复核（存在性 / 大小 / MIME）与派生图生成上传。
// 不合规走 submitReject 的失败判定行、瞬态故障走 mediaUnavailable，二者均可带回终止性响应。
func (s *Service) deriveMedia(ctx context.Context, userID string, in SubmitMediaReq, row *model.Media) (thumbKey, detailKey *string, replay *SubmitMediaResp, err error) {
	// 首次判定：HeadObject 复核存在性 / 大小 / MIME（SDK 端点，GC39 ②）。
	// **对象不存在 = 复核不通过**（写失败判定行）；其余错误 = 基础设施瞬态故障（不消耗判定权）。
	size, contentType, err := s.s3.HeadObject(ctx, in.Bucket, in.ObjectKey)
	if err != nil {
		if !IsObjectNotFound(err) {
			return nil, nil, nil, s.mediaUnavailable(ctx, "head", in.ObjectKey, err)
		}
		resp, err := s.submitReject(ctx, userID, in, row, RejectHeadMissing)
		return nil, nil, resp, err
	}
	if size <= 0 || size > maxMediaBytes {
		resp, err := s.submitReject(ctx, userID, in, row, RejectSizeExceeded)
		return nil, nil, resp, err
	}
	if !mimeAllowed(contentType) {
		resp, err := s.submitReject(ctx, userID, in, row, RejectMIMEMismatch)
		return nil, nil, resp, err
	}

	// 事务外生成派生图（PR7：card ≤800×600 保比例；detail 2:5 且宽 ≥1200 等比缩放）。
	format := contentTypeFormat(contentType)
	src, _, err := s.s3.GetObject(ctx, in.Bucket, in.ObjectKey)
	if err != nil {
		if errors.Is(err, errMediaTooLarge) {
			resp, err := s.submitReject(ctx, userID, in, row, RejectSizeExceeded)
			return nil, nil, resp, err
		}
		if !IsObjectNotFound(err) {
			return nil, nil, nil, s.mediaUnavailable(ctx, "get", in.ObjectKey, err)
		}
		resp, err := s.submitReject(ctx, userID, in, row, RejectHeadMissing)
		return nil, nil, resp, err
	}
	switch row.Kind {
	case model.KindGallery:
		card, err := generateCardWebP(src, format)
		if err != nil {
			resp, err := s.submitReject(ctx, userID, in, row, RejectDecodeFailed)
			return nil, nil, resp, err
		}
		key := derivedKey(in.ObjectKey, "card")
		if err := s.s3.PutObject(ctx, in.Bucket, key, "image/webp", card); err != nil {
			// 派生图上传失败：源图合规，不得据此判定该 object_key 不合规。
			return nil, nil, nil, s.mediaUnavailable(ctx, "put_card", key, err)
		}
		thumbKey = &key
	case model.KindDetail:
		detail, err := generateDetailWebP(src, format)
		if err != nil {
			resp, err := s.submitReject(ctx, userID, in, row, detailRejectReason(err))
			return nil, nil, resp, err
		}
		key := derivedKey(in.ObjectKey, "detail")
		if err := s.s3.PutObject(ctx, in.Bucket, key, "image/webp", detail); err != nil {
			return nil, nil, nil, s.mediaUnavailable(ctx, "put_detail", key, err)
		}
		detailKey = &key
	}
	return thumbKey, detailKey, nil, nil
}

// judgeMedia 事务内 CAS 收口（「仅一次首次判定」）→ 提交后删旧对象 / DECR pend / 审计 / 响应。
func (s *Service) judgeMedia(ctx context.Context, userID string, in SubmitMediaReq, row *model.Media, thumbKey, detailKey *string) (*SubmitMediaResp, error) {
	// 事务内 CAS 收口（「仅一次首次判定」，PR1 / GC29a）。
	var oldDetail *model.Media
	judged := model.Media{ObjectKey: in.ObjectKey, ThumbnailObjectKey: thumbKey, DetailObjectKey: detailKey}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if row.Kind == model.KindDetail {
			if err := s.store.LockProductTx(ctx, tx, in.ProductID); err != nil {
				return err
			}
		}
		first, err := s.store.UpdateMediaJudgedTx(ctx, tx, judged, s.nowTime())
		if err != nil {
			return err
		}
		if !first {
			return errAlreadyJudged // 并发败者：回滚，重读返回既有判定
		}
		if row.Kind == model.KindDetail {
			old, err := s.store.GetDetailMediaForUpdateTx(ctx, tx, in.ProductID, in.ObjectKey)
			if err != nil {
				return err
			}
			oldDetail = old
			if old != nil {
				if err := s.store.DeleteMediaTx(ctx, tx, old.ObjectKey); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if errors.Is(err, errAlreadyJudged) {
		row, gerr := s.store.GetMediaByObjectKey(ctx, in.ObjectKey)
		if gerr != nil {
			return nil, mapStoreErr(gerr, "get media")
		}
		return replayJudgedMedia(row, s.s3)
	}
	if err != nil {
		s.cleanupDerivedAfterJudgeFailure(ctx, in.ObjectKey, in.Bucket, thumbKey, detailKey)
		return nil, mapStoreErr(err, "judge media")
	}

	// 提交后：best-effort 删旧源/派生对象 → DECR pend → 审计 passed。
	if oldDetail != nil {
		for _, key := range mediaObjectKeys(*oldDetail) {
			if err := s.s3.DeleteObject(ctx, oldDetail.Bucket, key); err != nil {
				logger.LFromContext(ctx).Warn("media: delete old object failed", zap.String("object_key", key), zap.Error(err))
			}
		}
	}
	s.decrPend(ctx, row)
	logger.Audit(logger.LFromContext(ctx), userID, "media_upload", "media:"+in.ObjectKey, "passed")
	judged.Usable = true
	judgedAt := s.nowTime()
	judged.JudgedAt = &judgedAt
	judged.Bucket = row.Bucket
	judged.ProductID = row.ProductID
	judged.Kind = row.Kind
	judged.CreatedAt = row.CreatedAt
	return mediaResp(judged, s.s3), nil
}

// submitReject 首次**复核不合规**路径：DeleteObject → 事务内同款 CAS 写失败判定行 → DECR pend →
// 指标 / 审计 → 400。CAS 败者同并发口径（返回既有判定）。
// 基础设施瞬态故障不走本路径（见 mediaUnavailable）——写了 judged_at 就烧掉了首次判定权。
// head_missing 时对象本就不存在（无需删除）；其余 reason 一律先删不合规对象再写判定行。
func (s *Service) submitReject(ctx context.Context, userID string, in SubmitMediaReq, row *model.Media, reason string) (*SubmitMediaResp, error) {
	if reason != RejectHeadMissing {
		if err := s.s3.DeleteObject(ctx, in.Bucket, in.ObjectKey); err != nil {
			logger.LFromContext(ctx).Warn("media: delete rejected object failed", zap.String("object_key", in.ObjectKey), zap.Error(err))
		}
	}
	// 失败判定行：usable=0 + judged_at=now（GC29a / GC39：不得进入展示）。
	err := s.tx(ctx, func(tx *sql.Tx) error {
		first, err := s.store.UpdateMediaRejectedTx(ctx, tx, in.ObjectKey, s.nowTime())
		if err != nil {
			return err
		}
		if !first {
			return errAlreadyJudged
		}
		return nil
	})
	if errors.Is(err, errAlreadyJudged) {
		row, gerr := s.store.GetMediaByObjectKey(ctx, in.ObjectKey)
		if gerr != nil {
			return nil, mapStoreErr(gerr, "get media")
		}
		return replayJudgedMedia(row, s.s3)
	}
	if err != nil {
		return nil, mapStoreErr(err, "judge media")
	}
	s.decrPend(ctx, row)
	IncUploadRejected(reason)
	logger.Audit(logger.LFromContext(ctx), userID, "media_upload", "media:"+in.ObjectKey, "rejected")
	return nil, apperr.ErrInvalidParam.WithMessage("media upload rejected")
}

// detailRejectReason PR7 两个独立拒绝条件 → GC52 `upload_rejected_total{reason}` 的两个标签值。
// 不得合并成一个 reason：否则告警无法区分「客户端传错比例」与「分辨率不足」（两者处置不同）。
func detailRejectReason(err error) string {
	if errors.Is(err, errDetailWidth) {
		return RejectWidthInsufficient
	}
	if errors.Is(err, errDetailAspect) {
		return RejectAspectRatio
	}
	return RejectDecodeFailed
}

// mediaCleanupBatch 单轮清理候选上限（PR5 任务 C；与 order 侧同量级）。
const mediaCleanupBatch = 100

// CleanupExpiredMedia 24h 未回流登记行清理（PR5 定时任务 C / §9.2 该行）。
// 逐行 CAS 认领 → DeleteObject 源对象与派生对象 → 成功后删登记行；对象删除失败保留登记行
// 并清空本次认领待下轮重试。本服务两个 bucket 均为公开读（GC29），故失败仅 WARN + 聚合错误返回，
// **不阻断任务 A / B 与业务请求**（同 PR2 的 SPU 删除口径：公开桶孤儿对象无泄露风险）。
// 已判定行（judged_at 非空，含失败判定 usable=0）保留不清理，供 GC29a 重复回流幂等与审计追溯。
// 返回本轮已清理行数与聚合错误（cron 记 WARN 后继续）。
func (s *Service) CleanupExpiredMedia(ctx context.Context) (int, error) {
	candidates, err := s.store.ListMediaCleanupCandidates(ctx, mediaCleanupBatch)
	if err != nil {
		return 0, fmt.Errorf("product: list media cleanup candidates: %w", err)
	}
	var errs []error
	cleaned := 0
	for _, m := range candidates {
		var claimed bool
		if err := s.tx(ctx, func(tx *sql.Tx) error {
			var err error
			claimed, err = s.store.ClaimMediaCleanupTx(ctx, tx, m.ObjectKey)
			return err
		}); err != nil {
			errs = append(errs, fmt.Errorf("product: claim media cleanup %s: %w", m.ObjectKey, err))
			logger.LFromContext(ctx).Warn("media: claim cleanup failed",
				zap.String("object_key", m.ObjectKey), zap.Error(err))
			continue
		}
		if !claimed {
			continue
		}
		// 源对象 + 派生对象（未回流时派生键通常为 NULL，防御性处理；对象不存在按成功，幂等）。
		deleteFailed := false
		for _, key := range mediaObjectKeys(m) {
			if err := s.s3.DeleteObject(ctx, m.Bucket, key); err != nil && !IsObjectNotFound(err) {
				deleteFailed = true
				errs = append(errs, fmt.Errorf("product: delete expired media object %s: %w", key, err))
				logger.LFromContext(ctx).Warn("media: delete expired object failed",
					zap.String("object_key", key), zap.Error(err))
			}
		}
		if deleteFailed {
			// 对象删除失败：保留登记行、清空本次认领待下轮重试。
			if err := s.tx(ctx, func(tx *sql.Tx) error {
				return s.store.ClearMediaCleanupClaimTx(ctx, tx, m.ObjectKey)
			}); err != nil {
				errs = append(errs, fmt.Errorf("product: clear media cleanup claim %s: %w", m.ObjectKey, err))
				logger.LFromContext(ctx).Warn("media: clear cleanup claim failed",
					zap.String("object_key", m.ObjectKey), zap.Error(err))
			}
			continue
		}
		if err := s.tx(ctx, func(tx *sql.Tx) error {
			return s.store.DeleteMediaTx(ctx, tx, m.ObjectKey)
		}); err != nil {
			errs = append(errs, fmt.Errorf("product: delete media row %s: %w", m.ObjectKey, err))
			logger.LFromContext(ctx).Warn("media: delete media row failed",
				zap.String("object_key", m.ObjectKey), zap.Error(err))
			continue
		}
		cleaned++
	}
	return cleaned, errors.Join(errs...)
}

// cleanupDerivedAfterJudgeFailure 清理未成功登记的派生对象；提交结果不确定时先复读，
// 若行已引用该键则保留，避免把“commit 已生效但返回错误”误当成可删除孤儿。
func (s *Service) cleanupDerivedAfterJudgeFailure(ctx context.Context, objectKey, bucket string, keys ...*string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	row, readErr := s.store.GetMediaByObjectKey(cleanupCtx, objectKey)
	if readErr != nil && !errors.Is(readErr, store.ErrNotFound) {
		logger.LFromContext(ctx).Warn("media: cannot verify derived object after judge failure",
			zap.String("object_key", objectKey), zap.Error(readErr))
		return
	}
	for _, ptr := range keys {
		if ptr == nil || *ptr == "" {
			continue
		}
		key := *ptr
		if readErr == nil && row.JudgedAt != nil && row.Usable &&
			(derefStr(row.ThumbnailObjectKey) == key || derefStr(row.DetailObjectKey) == key) {
			continue
		}
		if err := s.s3.DeleteObject(cleanupCtx, bucket, key); err != nil {
			logger.LFromContext(ctx).Warn("media: cleanup unreferenced derived object failed",
				zap.String("object_key", key), zap.Error(err))
		}
	}
}

// mediaUnavailable 对象存储瞬态故障（连接被拒 / 超时 / 5xx）的统一出口：返 503、
// **不写 judged_at、不 DECR pend、不递增 upload_rejected_total**。否则该 object_key 的首次判定权
// 被烧掉（幂等快速路径会永久返回失败判定），客户端只能重新预签名 + 重新直传；
// 且 GC52 对该指标的处置口径是「排查前端预校验与 MIME / 大小声明」，混入基础设施抖动会误导排查。
// §9.2 / GC39 只对「不合规」写 usable=0 的失败判定行。
func (s *Service) mediaUnavailable(ctx context.Context, op, objectKey string, err error) error {
	logger.LFromContext(ctx).Warn("media: object storage unavailable (transient, first judgement not consumed)",
		zap.String("op", op), zap.String("object_key", objectKey), zap.Error(err))
	return apperr.ErrServiceUnavailable.WithMessage("media storage unavailable")
}

// decrPend 首次判定后 DECR pend（GC29a；CAS 保证以 object_key 粒度幂等——仅首次判定执行）。
// **键取登记行的 presigned_by（预签名人）**，与 PresignMedia 的 INCR 同一记账方：
// 预签名与回流由不同 admin 完成时，打在提交人键上会令预签名人的并发额度（上限 5）只能等 30min TTL 兜底。
func (s *Service) decrPend(ctx context.Context, row *model.Media) {
	presignedBy := derefStr(row.PresignedBy)
	if presignedBy == "" {
		// 无记账方（旧行 / 未经预签名端点写入）：不猜用户、不误扣他人额度，仅留运维信号。
		logger.LFromContext(ctx).Warn("media: presigned_by missing, skip pend DECR",
			zap.String("object_key", row.ObjectKey))
		return
	}
	const decrExisting = `
local value = redis.call('GET', KEYS[1])
if not value then
  return 0
end
if tonumber(value) > 0 then
  return redis.call('DECR', KEYS[1])
end
return 0
`
	if err := s.rdb.Eval(ctx, decrExisting, []string{"upload:presign_pend:" + presignedBy}).Err(); err != nil {
		service.IncRedisWriteFailed("presign_pend")
		logger.LFromContext(ctx).Warn("media: decr pend failed", zap.Error(err))
	}
}

// --- 小件 ---

// bizLocTime 业务时区当前时刻（GC28 ④：次日零点等口径一律 Asia/Shanghai）。
func (s *Service) bizLocTime() time.Time {
	return s.nowTime().In(s.bizLoc)
}

// categoryCodeByID 分类 ID → code（内存映射自 ListCategories，categories 仅 5 行）。
func (s *Service) categoryCodeByID(ctx context.Context, id string) (string, error) {
	cats, err := s.store.ListCategories(ctx)
	if err != nil {
		return "", fmt.Errorf("product: list categories: %w", err)
	}
	for _, c := range cats {
		if c.ID == id {
			return c.Code, nil
		}
	}
	return "", apperr.ErrNotFound.WithMessage("category not found")
}

func productEqual(a, b model.Product) bool {
	return a.CategoryID == b.CategoryID && a.Name == b.Name &&
		derefStr(a.Description) == derefStr(b.Description) &&
		a.Pattern == b.Pattern && a.Status == b.Status && a.Featured == b.Featured
}

type skuComparisonKey struct {
	shape, size, specs, basePrice string
	moq                           uint32
}

func skuComparisonKeyOf(s model.Sku) skuComparisonKey {
	return skuComparisonKey{shape: s.ShapeCode, size: s.SizeLabel, specs: derefStr(s.Specs), basePrice: s.BasePrice, moq: s.Moq}
}

func skusEqual(a []model.Sku, b []model.Sku) bool {
	if len(a) != len(b) {
		return false
	}
	// DB 按 created_at,id 返回，而请求按表单顺序到达；按多重集比较，重复 SKU 也不会漏判。
	counts := make(map[skuComparisonKey]int, len(a))
	for _, sku := range a {
		counts[skuComparisonKeyOf(sku)]++
	}
	for _, sku := range b {
		key := skuComparisonKeyOf(sku)
		if counts[key] == 0 {
			return false
		}
		counts[key]--
	}
	return true
}

func qualityFromPtr(q *uint32) uint32 {
	if q == nil {
		return service.QualitySGS // SGS 基准（PR4）
	}
	return *q
}

func normalizePage(q ListProductsQuery) (int, int) {
	page, pageSize := q.Page, q.PageSize
	// PR22：limit=N 等价 page_size=N&page=1（仅未传分页参数时；同传以分页为准由 store 层实现）。
	if q.Limit > 0 && q.Page <= 0 && q.PageSize <= 0 {
		pageSize = q.Limit
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if page <= 0 {
		page = 1
	}
	return page, pageSize
}

func mapStoreErr(err error, op string) error {
	if errors.Is(err, store.ErrNotFound) {
		return apperr.ErrNotFound
	}
	return fmt.Errorf("product: %s: %w", op, err)
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// runeLen 按字符计数（utf8mb4 下 VARCHAR(n) 的 n 为字符数，非字节数）。
func runeLen(s string) int { return len([]rune(s)) }

// localizedName 从 name_i18n JSON 取语言展示名，缺失回退 en（PR3 种子口径）。
func localizedName(nameI18N, lang string) string {
	var m map[string]string
	if err := json.Unmarshal([]byte(nameI18N), &m); err != nil {
		return ""
	}
	if v, ok := m[lang]; ok {
		return v
	}
	return m["en"]
}

// imageFormat 是一条 MIME 登记项：对象键扩展名（GC39 ①）与 x/image 解码器注册名。
type imageFormat struct {
	ext   string
	codec string
}

// imageFormats 是两桶允许的图片 MIME 唯一副本（PR6 / GC29 / GC39）：
// 预签名扩展名、回流复核白名单、派生图解码格式三处均派生自本表，新增格式只改这里。
var imageFormats = map[string]imageFormat{
	"image/jpeg": {ext: "jpg", codec: "jpeg"},
	"image/png":  {ext: "png", codec: "png"},
	"image/webp": {ext: "webp", codec: "webp"},
}

// contentTypeExt 声明 MIME → 扩展名（GC39：ext 按声明 MIME 映射，客户端不可指定）。
func contentTypeExt(ct string) (string, bool) {
	f, ok := imageFormats[ct]
	return f.ext, ok
}

// mimeAllowed 回流 MIME 白名单（PR6：本服务两桶仅三类图片 MIME）。
func mimeAllowed(ct string) bool {
	_, ok := imageFormats[ct]
	return ok
}

// contentTypeFormat MIME → 解码格式名（x/image 解码器注册名；未登记回退 jpeg）。
func contentTypeFormat(ct string) string {
	if f, ok := imageFormats[ct]; ok {
		return f.codec
	}
	return "jpeg"
}

// derivedKey 派生键：原扩展名确定性替换为 .card.webp / .detail.webp（PR7）。
func derivedKey(objectKey, kind string) string {
	base := objectKey
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	return base + "." + kind + ".webp"
}

// mediaObjectKeys 枚举媒体行的全部对象键（源 + 派生，PR2/PR7 清理范围）。
func mediaObjectKeys(m model.Media) []string {
	keys := []string{m.ObjectKey}
	if m.ThumbnailObjectKey != nil {
		keys = append(keys, *m.ThumbnailObjectKey)
	}
	if m.DetailObjectKey != nil {
		keys = append(keys, *m.DetailObjectKey)
	}
	return keys
}

// replayJudgedMedia 重放既有判定：成功返回原响应，失败保持 §9.2 的 400。
func replayJudgedMedia(row *model.Media, s3 objectStore) (*SubmitMediaResp, error) {
	if !row.Usable {
		return nil, apperr.ErrInvalidParam.WithMessage("media upload rejected")
	}
	return mediaResp(*row, s3), nil
}

// mediaResp 由 media 行组装回流响应（kind 二选一，§9.2）。
func mediaResp(m model.Media, s3 objectStore) *SubmitMediaResp {
	resp := &SubmitMediaResp{ObjectKey: m.ObjectKey, Usable: m.Usable}
	if m.Kind == model.KindGallery && m.ThumbnailObjectKey != nil {
		resp.ThumbnailObjectKey = m.ThumbnailObjectKey
		u := s3.PublicURL(*m.ThumbnailObjectKey)
		resp.ThumbnailURL = &u
	}
	if m.Kind == model.KindDetail && m.DetailObjectKey != nil {
		resp.DetailObjectKey = m.DetailObjectKey
		u := s3.PublicURL(*m.DetailObjectKey)
		resp.DetailURL = &u
	}
	return resp
}

// presignQuotaLua GC29a 双闸门原子脚本：KEYS[1]=日计数、KEYS[2]=在飞计数、
// ARGV[1]=次日零点 unix（Asia/Shanghai）。返回 [0, day, pend] 放行 /
// [1, day] daily_quota / [2, pend] concurrent_limit——两道超限分支均已回滚本次增量：
// GC29a 登记「日上限计的是已签发出的预签名数而非被拒请求数」，故 day 值不会越过 50。
const presignQuotaLua = `
local day = redis.call('INCR', KEYS[1])
if day == 1 then
  redis.call('EXPIREAT', KEYS[1], ARGV[1])
end
if day > 50 then
  redis.call('DECR', KEYS[1])
  return {1, day}
end
local pend = redis.call('INCR', KEYS[2])
if pend == 1 then
  redis.call('EXPIRE', KEYS[2], 1800)
end
if pend > 5 then
  redis.call('DECR', KEYS[1])
  redis.call('DECR', KEYS[2])
  return {2, pend}
end
return {0, day, pend}
`

// rollbackPresignQuota 补偿一次已执行但未签发出 URL 的双计数增量；键已过期时不新建负数键。
func (s *Service) rollbackPresignQuota(ctx context.Context, dayKey, pendKey string) {
	const rollback = `
for i = 1, 2 do
  local value = redis.call('GET', KEYS[i])
  if value and tonumber(value) > 0 then
    redis.call('DECR', KEYS[i])
  end
end
return 1
`
	if err := s.rdb.Eval(ctx, rollback, []string{dayKey, pendKey}).Err(); err != nil {
		// op 取 presign_daily：`redis_write_failed_total{op}` 的值域须与 GC17 附表 A 的键族一一
		// 对应（见 internal/service/metrics.go 的 redisOps——历史上此处曾发未登记的
		// "presign_rollback"，因无用例走到本分支而绕过了同源校验）。本脚本写的是日计数 / 在飞
		// 两族，其中日计数未回滚会烧掉当日配额，属主要后果，故归 presign_daily；
		// 「闸门 Lua 失败」与「回滚 Lua 失败」靠下方 WARN 文案区分。
		service.IncRedisWriteFailed("presign_daily")
		logger.LFromContext(ctx).Warn("product: rollback presign quota failed", zap.Error(err))
	}
}

// nextMidnightUnix 次日零点（Asia/Shanghai）unix 秒（GC29a EXPIREAT 口径）。
func nextMidnightUnix(now time.Time) int64 {
	next := now.AddDate(0, 0, 1)
	return time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, next.Location()).Unix()
}

// ctxUser 审计用户取值（handler 经 WithAuditUser 注入的 JWT 身份，L26：有 UUID 传 UUID）。
func ctxUser(ctx context.Context) string {
	if v := ctx.Value(auditUserCtxKey{}); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

type auditUserCtxKey struct{}

// WithAuditUser 注入审计用户 ID（handler 从 JWT 取数后调用；L26 / GC46：
// 管理端敏感操作的审计 `user_id` 不得留空）。
func WithAuditUser(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, auditUserCtxKey{}, userID)
}
