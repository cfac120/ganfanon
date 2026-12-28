package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
)

// 产品/媒体工厂与展示价独立计算（阶段 7 §7.2，R5 归阶段 7）。全部经真实外部入口，
// 展示价以种子系数独立重算比对（PR4/PR13/PR23），不硬编码价格、不采信服务端价自比。

// SkuSpec 是创建产品的 SKU 行入参。
type SkuSpec struct {
	ShapeCode string
	SizeLabel string
	BasePrice string // GC26 十进制字符串，>0
	Moq       int    // >=1
}

// ProductSpec 是创建产品的可选项。
type ProductSpec struct {
	Name        string
	Category    string // L1 材质 code
	Pattern     string
	Description string
	Featured    bool
	Skus        []SkuSpec
}

// SkuFlow 是创建后回读的 SKU 句柄（sku_id 为下单最小单位，PR9）。
type SkuFlow struct {
	SKUID     string
	ShapeCode string
	SizeLabel string
	BasePrice string
	Moq       int
}

// ProductFlow 是可组合产品句柄。
type ProductFlow struct {
	ProductID string
	Name      string
	Category  string
	Pattern   string
	Featured  bool
	Status    string
	Skus      []SkuFlow
}

// adminProductView 是管理端详情响应（AdminProductDetailResp，含 SKU base_price 回填）。
type adminProductView struct {
	ProductID     string `json:"product_id"`
	Name          string `json:"name"`
	Pattern       string `json:"pattern"`
	Category      string `json:"category"`
	Featured      bool   `json:"featured"`
	Status        string `json:"status"`
	GalleryImages []struct {
		ThumbnailURL string `json:"thumbnail_url"`
	} `json:"gallery_images"`
	DetailImageURL *string `json:"detail_image_url"`
	Skus           []struct {
		SKUID     string `json:"sku_id"`
		ShapeCode string `json:"shape_code"`
		SizeLabel string `json:"size_label"`
		Moq       int    `json:"moq"`
		Price     string `json:"price"`
		BasePrice string `json:"base_price"`
	} `json:"skus"`
}

// CreateProductFlow 经 admin 创建 SPU/SKU（POST /admin/products，200），再回读管理端详情取 sku_id。
func CreateProductFlow(ctx context.Context, kit *Kit, admin *Actor, f *Factory, spec ProductSpec) (*ProductFlow, error) {
	if spec.Name == "" {
		spec.Name = fmt.Sprintf("E2E Product %s %s", spec.Pattern, f.runID)
	}
	skus := make([]map[string]any, 0, len(spec.Skus))
	for _, s := range spec.Skus {
		skus = append(skus, map[string]any{
			"shape_code": s.ShapeCode, "size_label": s.SizeLabel,
			"base_price": s.BasePrice, "moq": s.Moq,
		})
	}
	body, _ := json.Marshal(map[string]any{
		"name": spec.Name, "description": spec.Description, "category": spec.Category,
		"pattern": spec.Pattern, "featured": spec.Featured, "skus": skus,
	})
	resp, err := admin.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/products", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return nil, fmt.Errorf("创建产品: %w", err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("创建产品: %w", err)
	}
	var created struct {
		ProductID string `json:"product_id"`
	}
	if err := json.Unmarshal(resp.Body, &created); err != nil {
		return nil, fmt.Errorf("解码创建产品响应: %w", err)
	}
	if created.ProductID == "" {
		return nil, fmt.Errorf("创建产品响应缺 product_id")
	}
	return GetAdminProduct(ctx, kit, admin, created.ProductID)
}

// GetAdminProduct 回读管理端详情（全状态，含 SKU base_price），组装 ProductFlow。
func GetAdminProduct(ctx context.Context, kit *Kit, admin *Actor, productID string) (*ProductFlow, error) {
	resp, err := admin.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/products/" + productID, BusinessID: productID})
	if err != nil {
		return nil, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("管理端产品详情: %w", err)
	}
	var v adminProductView
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("解码管理端产品详情: %w", err)
	}
	pf := &ProductFlow{
		ProductID: v.ProductID, Name: v.Name, Category: v.Category, Pattern: v.Pattern,
		Featured: v.Featured, Status: v.Status,
	}
	for _, s := range v.Skus {
		pf.Skus = append(pf.Skus, SkuFlow{SKUID: s.SKUID, ShapeCode: s.ShapeCode, SizeLabel: s.SizeLabel, BasePrice: s.BasePrice, Moq: s.Moq})
	}
	return pf, nil
}

// SetProductStatus 经 admin 上下架（POST /admin/products/{id}/status，200 返回详情）。
func SetProductStatus(ctx context.Context, kit *Kit, admin *Actor, productID, status string) error {
	body, _ := json.Marshal(map[string]string{"status": status})
	resp, err := admin.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/products/" + productID + "/status", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: productID,
	})
	if err != nil {
		return err
	}
	return CheckStatus(resp, http.StatusOK)
}

// RoundPrice2 独立重算展示价 ROUND(base × region × quality, 2)，精确十进制 half-up（GC26/PR4）。
// 入参均为十进制字符串；禁 float64。
func RoundPrice2(basePrice, regionCoeff, qualityCoeff string) (string, error) {
	b, ok := new(big.Rat).SetString(basePrice)
	if !ok {
		return "", fmt.Errorf("base_price %q 非合法十进制", basePrice)
	}
	r, ok := new(big.Rat).SetString(regionCoeff)
	if !ok {
		return "", fmt.Errorf("区域系数 %q 非合法十进制", regionCoeff)
	}
	q, ok := new(big.Rat).SetString(qualityCoeff)
	if !ok {
		return "", fmt.Errorf("质量系数 %q 非合法十进制", qualityCoeff)
	}
	prod := new(big.Rat).Mul(b, r)
	prod.Mul(prod, q)
	scaled := new(big.Rat).Mul(prod, big.NewRat(100, 1))
	shifted := new(big.Rat).Add(scaled, big.NewRat(1, 2)) // 非负 → half-up = floor(x+0.5)
	cents := new(big.Int).Quo(shifted.Num(), shifted.Denom())
	if !cents.IsInt64() {
		return "", fmt.Errorf("展示价超出 int64 分")
	}
	return formatCents(cents.Int64()), nil
}

// ReadAsset 读取入库媒体固定资产字节（e2e/testdata/media）。
func ReadAsset(kit *Kit, name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(kit.Cfg.MediaDir, name))
	if err != nil {
		return nil, fmt.Errorf("读媒体资产 %s: %w", name, err)
	}
	return b, nil
}

// PresignResult 是预签名响应（object_key / upload_url / expires_at）。
type PresignResult struct {
	ObjectKey string `json:"object_key"`
	UploadURL string `json:"upload_url"`
	ExpiresAt string `json:"expires_at"`
}

// PresignMedia 经 admin 签发产品/宣传图预签名 PUT（GC29a 记账）。调用方负责在直传/回流后
// ReleasePresign 释放在飞额度。upload_url 属签名 URL，不入证据（GC46）。
func PresignMedia(ctx context.Context, kit *Kit, admin *Actor, bucket, productID, kind, contentType string) (*PresignResult, error) {
	if err := AcquirePresign(kit.Budget, admin.UserID); err != nil {
		return nil, fmt.Errorf("预签名配额: %w", err)
	}
	body, _ := json.Marshal(map[string]any{
		"bucket": bucket, "product_id": productID, "kind": kind, "content_type": contentType,
	})
	resp, err := admin.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/media/presign", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: productID,
	})
	if err != nil {
		_ = ReleasePresign(kit.Budget, admin.UserID)
		return nil, fmt.Errorf("预签名: %w", err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		_ = ReleasePresign(kit.Budget, admin.UserID)
		return nil, fmt.Errorf("预签名: %w", err)
	}
	var pr PresignResult
	if err := json.Unmarshal(resp.Body, &pr); err != nil {
		_ = ReleasePresign(kit.Budget, admin.UserID)
		return nil, fmt.Errorf("解码预签名响应: %w", err)
	}
	// 封闭清单（§9.2）：{object_key, upload_url, expires_at}（缺键/多键均拒绝；只报键名不打印 body）。
	var presignMap map[string]any
	if err := json.Unmarshal(resp.Body, &presignMap); err != nil {
		_ = ReleasePresign(kit.Budget, admin.UserID)
		return nil, fmt.Errorf("解码预签名字段集: %w", err)
	}
	if err := CheckExactKeys(presignMap, "object_key", "upload_url", "expires_at"); err != nil {
		_ = ReleasePresign(kit.Budget, admin.UserID)
		return nil, fmt.Errorf("预签名响应: %w", err)
	}
	if err := CheckISO8601UTC(pr.ExpiresAt); err != nil {
		_ = ReleasePresign(kit.Budget, admin.UserID)
		return nil, fmt.Errorf("预签名 expires_at: %w", err)
	}
	return &pr, nil
}

// SubmitMedia 回流提交（POST /admin/media），返回原始响应供调用方断言 200/400。
func SubmitMedia(ctx context.Context, kit *Kit, admin *Actor, bucket, productID, kind, objectKey string) (*RawResponse, error) {
	body, _ := json.Marshal(map[string]any{
		"object_key": objectKey, "bucket": bucket, "product_id": productID, "kind": kind,
	})
	return admin.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/media", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: productID,
	})
}

// MediaResult 是合规回流的可入证据结果（不含签名 URL）。
type MediaResult struct {
	ObjectKey    string
	Usable       bool
	ThumbnailURL string
	DetailURL    string
}

// UploadMediaOK 走完整合规链路：预签名 → 直传 → 回流 200 usable=1，释放在飞额度。
func UploadMediaOK(ctx context.Context, kit *Kit, admin *Actor, bucket, productID, kind, assetFile, contentType string) (*MediaResult, error) {
	data, err := ReadAsset(kit, assetFile)
	if err != nil {
		return nil, err
	}
	pr, err := PresignMedia(ctx, kit, admin, bucket, productID, kind, contentType)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ReleasePresign(kit.Budget, admin.UserID) }()
	putStatus, err := PutPresigned(ctx, pr.UploadURL, contentType, data)
	if err != nil {
		return nil, fmt.Errorf("直传: %w", err)
	}
	if putStatus != http.StatusOK {
		return nil, fmt.Errorf("直传 status=%d want 200", putStatus)
	}
	resp, err := SubmitMedia(ctx, kit, admin, bucket, productID, kind, pr.ObjectKey)
	if err != nil {
		return nil, fmt.Errorf("回流: %w", err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("回流: %w", err)
	}
	// 封闭清单（§9.2）：按 kind 二选一——gallery → {object_key, thumbnail_object_key,
	// thumbnail_url, usable}；detail → {object_key, detail_object_key, detail_url, usable}。
	var rawMap map[string]any
	if err := json.Unmarshal(resp.Body, &rawMap); err != nil {
		return nil, fmt.Errorf("解码回流字段集: %w", err)
	}
	if kind == "detail" {
		if err := CheckExactKeys(rawMap, "object_key", "detail_object_key", "detail_url", "usable"); err != nil {
			return nil, fmt.Errorf("回流响应: %w", err)
		}
	} else {
		if err := CheckExactKeys(rawMap, "object_key", "thumbnail_object_key", "thumbnail_url", "usable"); err != nil {
			return nil, fmt.Errorf("回流响应: %w", err)
		}
	}
	var out struct {
		ObjectKey    string  `json:"object_key"`
		Usable       bool    `json:"usable"`
		ThumbnailURL *string `json:"thumbnail_url"`
		DetailURL    *string `json:"detail_url"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("解码回流响应: %w", err)
	}
	mr := &MediaResult{ObjectKey: out.ObjectKey, Usable: out.Usable}
	if out.ThumbnailURL != nil {
		mr.ThumbnailURL = *out.ThumbnailURL
	}
	if out.DetailURL != nil {
		mr.DetailURL = *out.DetailURL
	}
	return mr, nil
}
