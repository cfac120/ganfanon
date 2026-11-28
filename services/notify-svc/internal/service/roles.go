package service

import (
	"context"
	"fmt"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// roleRegionAll 是 #22 解析 target_roles 时固定下传的区域（N21 登记）：
// 0 = 全部 active 成员，不得从其他事件字段推导区域来缩小收件人；缓存键第三段恒 0。
const roleRegionAll uint32 = 0

// resolveTargets 合并 target_user_ids（发布方已解析）与 target_roles（本服务解析），
// 并集去重（GC18 / N18 / N21）。本服务不反向查询业务实体。
func (s *service) resolveTargets(ctx context.Context, ev Event, p commonPayload) ([]string, error) {
	targets := dedupeStrings(p.TargetUserIDs)
	if len(p.TargetRoles) == 0 {
		return targets, nil
	}
	// 仅 #22 使用 target_roles（N21）；其余事件即便误带也不解析——角色展开会把通知（含邮件）发给该角色的
	// 全部成员，载荷误带时的放大面必须在此截住。只按 target_user_ids 投递并告警。
	if routes[ev.Type].Type != model.NtfReviewStarted {
		logger.LFromContext(ctx).Warn("notify: target_roles on an event that must not carry it, ignored",
			zap.String("event_id", ev.ID), zap.String("event_type", ev.Type), zap.Strings("target_roles", p.TargetRoles))
		return targets, nil
	}
	ids, err := s.resolveRoles(ctx, p.TargetRoles, p.SourcingID, ev.ID)
	if err != nil {
		return nil, err
	}
	return dedupeStrings(append(targets, ids...)), nil
}

// resolveRoles 仅 #22 到达（N21）。缓存命中直接用；未命中调 ListUserIDsByRole(region_id=0)，
// 非空才写缓存；缓存读写失败一律按未命中处理（缓存只是加速层）。
// gRPC 失败（含未登记码的兜底）→ 指标 + 审计 + 返回 error，交 OB7 重试、耗尽进死信——
// #22 不得静默丢弃，否则 user-svc 故障期间高级管理无从得知有竞价待选定。
func (s *service) resolveRoles(ctx context.Context, roles []string, sourcingID, eventID string) ([]string, error) {
	var out []string
	for _, role := range roles {
		ids, hit := s.cachedRoleMembers(ctx, role)
		if !hit {
			var err error
			ids, err = s.dir.RoleMembers(ctx, role, roleRegionAll)
			if err != nil {
				s.metrics.TargetRolesResolveFailed.Inc()
				auditRolesResolveFailed(ctx, sourcingID, eventID, err)
				return nil, fmt.Errorf("service: resolve target_roles %s: %w", role, err)
			}
			if len(ids) > 0 {
				s.cacheRoleMembers(ctx, role, ids)
			}
		}
		if len(ids) == 0 {
			logger.LFromContext(ctx).Warn("notify: target_roles resolved to empty member set",
				zap.String("event_id", eventID), zap.String("role", role))
		}
		out = append(out, ids...)
	}
	return out, nil
}

// cachedRoleMembers 读缓存；未配置缓存或任何失败一律按未命中（不报错）。
func (s *service) cachedRoleMembers(ctx context.Context, role string) ([]string, bool) {
	if s.roles == nil {
		return nil, false
	}
	ids, ok, err := s.roles.GetRoleMembers(ctx, role, roleRegionAll)
	if err != nil || !ok {
		return nil, false
	}
	return ids, true
}

// cacheRoleMembers 写缓存；失败仅 WARN，不影响本次解析结果的使用（N21）。
func (s *service) cacheRoleMembers(ctx context.Context, role string, ids []string) {
	if s.roles == nil {
		return
	}
	if err := s.roles.SetRoleMembers(ctx, role, roleRegionAll, ids); err != nil {
		logger.LFromContext(ctx).Warn("notify: cache role members failed",
			zap.String("role", role), zap.Error(err))
	}
}

// dedupeStrings 去重且保持首次出现顺序（并集语义稳定，便于审计与测试）。
func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
