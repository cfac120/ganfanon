package service

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// HandleSupplierChanged 消费 user.supplier.changed（S22）：主数据一律按 supplier_id upsert；
// full_snapshot=true 时在同一事务内以 payload tags[] 替换该供应商全部标签——
// 先删该供应商旧标签再批量写入（含 tags=[] 的删除语义），不影响其他供应商；
// false 不改标签副本。不引入 source_version、不做版本拒绝（乱序重放风险已裁决接受，
// 最迟由下一轮每日全量快照自愈）。
func (s *Service) HandleSupplierChanged(ctx context.Context, tx *sql.Tx, ev model.SupplierChangedEvent) error {
	first, err := s.processed.ClaimProcessed(ctx, tx, ev.EventID, EventSupplierChanged)
	if err != nil {
		return fmt.Errorf("service: claim %s: %w", EventSupplierChanged, err)
	}
	if !first {
		return nil
	}
	if ev.SupplierID == "" || ev.Name == "" || ev.Status == "" {
		return fmt.Errorf("service: user.supplier.changed: missing supplier_id/name/status")
	}
	if ev.FullSnapshot && ev.Tags == nil {
		return fmt.Errorf("service: user.supplier.changed: full snapshot tags missing")
	}
	if ev.Tags != nil {
		for i, t := range *ev.Tags {
			if !validMaterial(t.Category) || t.QualityStandard == nil || *t.QualityStandard < model.QualityNone || *t.QualityStandard > model.QualityLFGB {
				return fmt.Errorf("service: user.supplier.changed: tag[%d] invalid", i)
			}
		}
	}

	now := s.nowUTC()
	if err := s.store.UpsertSupplierTx(ctx, tx, model.Supplier{
		SupplierID: ev.SupplierID, Name: ev.Name, Status: ev.Status, UpdatedAt: now,
	}); err != nil {
		return fmt.Errorf("service: upsert supplier %s: %w", ev.SupplierID, err)
	}
	if !ev.FullSnapshot {
		return nil // 增量事件：不动标签副本（S22）
	}
	if err := s.store.DeleteAllSupplierTagsTx(ctx, tx, ev.SupplierID); err != nil {
		return fmt.Errorf("service: delete supplier tags: %w", err)
	}
	tags := make([]model.SupplierTag, 0, len(*ev.Tags))
	for _, t := range *ev.Tags {
		tags = append(tags, model.SupplierTag{
			SupplierID: ev.SupplierID, Category: t.Category, QualityStandard: *t.QualityStandard, UpdatedAt: now,
		})
	}
	if len(tags) == 0 {
		return nil // tags=[]：删除语义已由上步完成，不写行
	}
	if err := s.store.UpsertSupplierTagsTx(ctx, tx, tags); err != nil {
		return fmt.Errorf("service: upsert supplier tags: %w", err)
	}
	return nil
}

// HandleSupplierTagChanged 消费 user.supplier_tag.changed（S5）：单行增量——
// quality 非 NULL 按 (supplier_id, category) upsert 该一行；NULL 删除该行、其余行不动。
func (s *Service) HandleSupplierTagChanged(ctx context.Context, tx *sql.Tx, ev model.SupplierTagChangedEvent) error {
	first, err := s.processed.ClaimProcessed(ctx, tx, ev.EventID, EventSupplierTagChanged)
	if err != nil {
		return fmt.Errorf("service: claim %s: %w", EventSupplierTagChanged, err)
	}
	if !first {
		return nil
	}
	if ev.SupplierID == "" || !validMaterial(ev.Category) {
		return fmt.Errorf("service: user.supplier_tag.changed: invalid supplier_id/category")
	}
	if ev.QualityStandard == nil {
		return s.store.DeleteSupplierTagTx(ctx, tx, ev.SupplierID, ev.Category)
	}
	if *ev.QualityStandard < model.QualityNone || *ev.QualityStandard > model.QualityLFGB {
		return fmt.Errorf("service: user.supplier_tag.changed: quality_standard %d out of range", *ev.QualityStandard)
	}
	return s.store.UpsertSupplierTagTx(ctx, tx, model.SupplierTag{
		SupplierID: ev.SupplierID, Category: ev.Category, QualityStandard: *ev.QualityStandard, UpdatedAt: s.nowUTC(),
	})
}

// validMaterial 校验 U9/PR3 的 L1 材质五值枚举。
func validMaterial(category string) bool {
	switch category {
	case model.MaterialBoneChina, model.MaterialPorcelain, model.MaterialStoneware, model.MaterialEarthenware, model.MaterialGlass:
		return true
	default:
		return false
	}
}
