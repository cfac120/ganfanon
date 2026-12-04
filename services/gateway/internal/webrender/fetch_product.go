package webrender

import (
	"context"
	"net/url"
)

// productRowJSON 是 §9.2 公开列表项。
type productRowJSON struct {
	ProductID    string `json:"product_id"`
	Name         string `json:"name"`
	Pattern      string `json:"pattern"`
	Category     string `json:"category"`
	ThumbnailURL string `json:"thumbnail_url"`
	PriceFrom    string `json:"price_from"`
	Status       string `json:"status"`
	Description  string `json:"description"`
	Featured     bool   `json:"featured"`
}

func (r productRowJSON) view() ProductListItem {
	return ProductListItem{
		ProductID: r.ProductID, Name: r.Name, Pattern: r.Pattern, Category: r.Category,
		ThumbnailURL: r.ThumbnailURL, PriceFrom: r.PriceFrom,
	}
}

func fetchProductList(ctx context.Context, pc *PageContext) error {
	q := url.Values{}
	for _, k := range []string{"category", "quality_standard", "sort", "page", "page_size", "limit", "featured"} {
		if v := pc.Query.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	var raw struct {
		listEnvelope
		Items []productRowJSON `json:"items"`
	}
	categories, err := fetchWithCategories(ctx, pc, func() error {
		return fetchJSON(ctx, pc, "product-svc", "/api/v1/products", q, &raw)
	})
	if err != nil {
		return err
	}
	data := ProductListData{
		Pagination: raw.view(), Categories: categories, Quality: pc.Query.Get("quality_standard"),
		Items: make([]ProductListItem, 0, len(raw.Items)),
	}
	for _, it := range raw.Items {
		data.Items = append(data.Items, it.view())
	}
	pc.Page = data
	return nil
}

func fetchProductDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		productRowJSON
		GalleryImages        []GalleryImage `json:"gallery_images"`
		DetailImageURL       string         `json:"detail_image_url"`
		AvailableCouponCount *int64         `json:"available_coupon_count"`
		SKUs                 []struct {
			SKU       string `json:"sku_id"`
			ShapeCode string `json:"shape_code"`
			SizeLabel string `json:"size_label"`
			Specs     string `json:"specs"`
			MOQ       int64  `json:"moq"`
			Price     string `json:"price"`
		} `json:"skus"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", pc.Request.URL.Path, pc.Query, &raw); err != nil {
		return err
	}
	data := ProductDetailData{
		ProductID: raw.ProductID, Name: raw.Name, Pattern: raw.Pattern, Category: raw.Category,
		// description 是唯一富文本字段：净化后才标记为可信 HTML（GW9a②）。
		Description:          safeRichHTML(raw.Description),
		Featured:             raw.Featured,
		GalleryImages:        raw.GalleryImages,
		DetailImageURL:       raw.DetailImageURL,
		AvailableCouponCount: raw.AvailableCouponCount,
		Quality:              pc.Query.Get("quality_standard"),
	}
	for _, s := range raw.SKUs {
		data.SKUs = append(data.SKUs, SKUView{SKU: s.SKU, ShapeCode: s.ShapeCode, SizeLabel: s.SizeLabel, Specs: s.Specs, MOQ: s.MOQ, Price: s.Price})
	}
	pc.Page = data
	return nil
}

func fetchAdminProducts(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []productRowJSON `json:"items"`
	}
	categories, err := fetchWithCategories(ctx, pc, func() error {
		return fetchJSON(ctx, pc, "product-svc", "/api/v1/admin/products", pc.Query, &raw)
	})
	if err != nil {
		return err
	}
	data := AdminProductListData{
		Pagination: raw.view(), Categories: categories,
		Items: make([]AdminProductRow, 0, len(raw.Items)),
	}
	for _, it := range raw.Items {
		data.Items = append(data.Items, AdminProductRow{ProductListItem: it.view(), Status: it.Status, Description: it.Description, Featured: it.Featured})
	}
	pc.Page = data
	return nil
}

func fetchAdminProductDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		productRowJSON
		GalleryImages  []GalleryImage `json:"gallery_images"`
		DetailImageURL string         `json:"detail_image_url"`
		SKUs           []struct {
			SKU       string `json:"sku_id"`
			ShapeCode string `json:"shape_code"`
			SizeLabel string `json:"size_label"`
			Specs     string `json:"specs"`
			MOQ       int64  `json:"moq"`
			Price     string `json:"price"`
			BasePrice string `json:"base_price"`
		} `json:"skus"`
	}
	categories, err := fetchWithCategories(ctx, pc, func() error {
		return fetchJSON(ctx, pc, "product-svc", pc.Request.URL.Path, nil, &raw)
	})
	if err != nil {
		return err
	}
	data := AdminProductDetailData{
		AdminProductRow: AdminProductRow{ProductListItem: raw.view(), Status: raw.Status, Description: raw.Description, Featured: raw.Featured},
		GalleryImages:   raw.GalleryImages, DetailImageURL: raw.DetailImageURL,
		Categories: categories,
	}
	for _, s := range raw.SKUs {
		data.SKUs = append(data.SKUs, AdminSKUView{
			SKUView:   SKUView{SKU: s.SKU, ShapeCode: s.ShapeCode, SizeLabel: s.SizeLabel, Specs: s.Specs, MOQ: s.MOQ, Price: s.Price},
			BasePrice: s.BasePrice,
		})
	}
	pc.Page = data
	return nil
}
