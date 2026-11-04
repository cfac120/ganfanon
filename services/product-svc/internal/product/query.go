package product

import (
	"context"
	"fmt"
	"math/big"

	"github.com/cfac120/ganfanon/pkg/apperr"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

// 计价用十进制有理数小件（GC26：金额一律 big.Rat，禁浮点）；与 pricingTables 同文件相邻维护。
func mustRat(s string) *big.Rat {
	r := new(big.Rat)
	r.SetString(s)
	return r
}

func mulRat(a string, b *big.Rat) *big.Rat {
	r := mustRat(a)
	return r.Mul(r, b)
}

// round2String ROUND half-up 到分的十进制字符串（负数按 0.00 处理）。
func round2String(r *big.Rat) string {
	hundred := big.NewRat(100, 1)
	half := big.NewRat(1, 2)
	scaled := new(big.Rat).Mul(r, hundred)
	scaled.Add(scaled, half)
	cents := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	if cents.Sign() < 0 {
		return "0.00"
	}
	return fmt.Sprintf("%d.%02d", new(big.Int).Quo(cents, big.NewInt(100)).Int64(), new(big.Int).Rem(cents, big.NewInt(100)).Int64())
}

type pricingTables struct {
	regions   map[int8]string
	qualities map[int8]string
}

func (s *Service) loadPricingTables(ctx context.Context) (pricingTables, error) {
	regions, err := s.store.GetRegionCoefficients(ctx)
	if err != nil {
		return pricingTables{}, fmt.Errorf("product: region coefficients: %w", err)
	}
	qualities, err := s.store.GetQualityCoefficients(ctx)
	if err != nil {
		return pricingTables{}, fmt.Errorf("product: quality coefficients: %w", err)
	}
	return pricingTables{regions: regions, qualities: qualities}, nil
}

func (t pricingTables) price(basePrice string, regionID int8, qualityStd uint32) (string, error) {
	rCoef, ok := t.regions[regionID]
	if !ok {
		return "", apperr.ErrInvalidParam.WithMessage("invalid region_id")
	}
	qCoef, ok := t.qualities[int8(qualityStd)]
	if !ok {
		return "", apperr.ErrInvalidParam.WithMessage("invalid quality_standard")
	}
	value := mulRat(basePrice, mulRat(rCoef, mustRat(qCoef)))
	return round2String(value), nil
}

func minDisplayPriceForSKUs(skus []model.Sku, tables pricingTables, region int8, quality uint32) (string, error) {
	if len(skus) == 0 {
		return "", apperr.ErrInvalidParam.WithMessage("product has no skus")
	}
	var minV *big.Rat
	for _, sku := range skus {
		value, err := tables.price(sku.BasePrice, region, quality)
		if err != nil {
			return "", err
		}
		r := mustRat(value)
		if minV == nil || r.Cmp(minV) < 0 {
			minV = r
		}
	}
	return round2String(minV), nil
}

func (s *Service) productListItems(ctx context.Context, products []model.Product, region int8, quality uint32) ([]ProductListItem, error) {
	out := make([]ProductListItem, 0, len(products))
	if len(products) == 0 {
		return out, nil
	}
	ids := make([]string, len(products))
	for i, p := range products {
		ids[i] = p.ID
	}
	skusByProduct, err := s.store.ListSkusByProducts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("product: batch list skus: %w", err)
	}
	mediaByProduct, err := s.store.ListUsableMediaByProducts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("product: batch list usable media: %w", err)
	}
	cats, err := s.store.ListCategories(ctx)
	if err != nil {
		return nil, fmt.Errorf("product: list categories: %w", err)
	}
	categoryCodes := make(map[string]string, len(cats))
	for _, c := range cats {
		categoryCodes[c.ID] = c.Code
	}
	tables, err := s.loadPricingTables(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range products {
		minPrice, err := minDisplayPriceForSKUs(skusByProduct[p.ID], tables, region, quality)
		if err != nil {
			return nil, err
		}
		categoryCode, ok := categoryCodes[p.CategoryID]
		if !ok {
			return nil, apperr.ErrNotFound.WithMessage("category not found")
		}
		var thumb *string
		for _, media := range mediaByProduct[p.ID] {
			if media.Kind == model.KindGallery && media.ThumbnailObjectKey != nil {
				url := s.s3.PublicURL(*media.ThumbnailObjectKey)
				thumb = &url
				break
			}
		}
		out = append(out, ProductListItem{
			ProductID: p.ID, Name: p.Name, Pattern: p.Pattern, Category: categoryCode,
			ThumbnailURL: thumb, PriceFrom: minPrice,
		})
	}
	return out, nil
}
