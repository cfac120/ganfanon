// Package coupon 承载优惠券域的业务规则与事务编排（GC25：编排只在 service 层）。
package coupon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/cfac120/ganfanon/pkg/logger"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/services/product-svc/internal/client"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
	productmodel "github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// ErrLockAborted 是核销锁等待超时的哨兵（PR17：等待上限 = 3s；gRPC 层映射为
// Aborted——瞬态、E8 集合，order-svc 补偿链按瞬态重试）。
var ErrLockAborted = errors.New("coupon: redeem lock wait aborted")

// UserReader 是 user-svc 只读调用端口（*client.UserClient 直接满足；测试注入假实现）。
type UserReader interface {
	GetUser(ctx context.Context, userID string) (*userv1.User, error)
	ListUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error)
	ListUsersByIDs(ctx context.Context, ids []string) ([]*userv1.UserContact, error)
}

// CatalogPricer 是产品目录计价端口（product.Service 实现：逐行反查 + 展示价）。
type CatalogPricer interface {
	PriceCouponLines(ctx context.Context, items []SkuQty, regionID int8, qualityStd uint32) ([]PricedCouponLine, error)
}

// EventPublisher 是事件发布端口（组件⑤ 直发实现）。
type EventPublisher interface {
	Publish(ctx context.Context, eventType, key string, payload any) error
}

// EventClaimer 是消费事件行内认领端口（*outbox.ProcessedEvents 直接满足，OB7）。
type EventClaimer interface {
	ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error)
}

// Service 是优惠券域聚合服务（显式注入，ST8）。
type Service struct {
	store     store.Store
	user      UserReader
	rdb       *redis.Client
	publisher EventPublisher
	catalog   CatalogPricer
	claim     EventClaimer
	tx        service.TxRunner
	now       func() time.Time
	bizLoc    *time.Location
	lockWait  time.Duration // 锁等待上限（PR17 口径 3s；测试可缩短）
	lockPoll  time.Duration // 锁轮询间隔（PR17 口径 100ms）
	// after 是锁轮询的计时钩子（缺省 time.After）。等待预算必须按真实时间推进（s.now 注入的
	// 是业务时钟，不做等待计时），但钩子可注入，使用例无需靠 wall-clock sleep 去同步
	// 「协程已陷入等待」——见 lockPollTimer。
	after func(ctx context.Context, d time.Duration) <-chan time.Time
}

// Deps 是 Service 的显式依赖集合。
type Deps struct {
	Store     store.Store
	User      UserReader
	RDB       *redis.Client
	Publisher EventPublisher
	Catalog   CatalogPricer
	Claim     EventClaimer
	Tx        service.TxRunner
	Now       func() time.Time
	Loc       *time.Location
}

// NewService 构造优惠券服务。
func NewService(d Deps) *Service {
	return &Service{
		store: d.Store, user: d.User, rdb: d.RDB, publisher: d.Publisher,
		catalog: d.Catalog, claim: d.Claim, tx: d.Tx, now: d.Now, bizLoc: d.Loc,
		lockWait: 3 * time.Second, lockPoll: 100 * time.Millisecond,
		after: func(ctx context.Context, d time.Duration) <-chan time.Time {
			return time.After(d)
		},
	}
}

func (s *Service) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// --- 模板（PR12） ---

// msgTemplateNameExists 是 PR12 重名 409 的 message（E10 ⑪ 登记文案；唯一范围含软删行，
// 故一律带 "(including deleted)"）。创建与改名共用同一常量，防两条路径文案漂移。
const msgTemplateNameExists = "template name already exists (including deleted)"

// CreateTemplate 创建券模板：补 PR12 / PR1 登记缺省 → 校验 → 同事务落库 → 审计（重名 409 E10 ⑪ 完整文案）。
func (s *Service) CreateTemplate(ctx context.Context, in TemplateCreateReq) (*TemplateResp, error) {
	t, err := s.buildTemplate(ctx, in.withCreateDefaults())
	if err != nil {
		return nil, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.CreateTemplateTx(ctx, tx, *t)
	})
	if errors.Is(err, store.ErrNameExists) {
		return nil, apperr.ErrFailedPrecondition.WithMessage(msgTemplateNameExists)
	}
	if err != nil {
		return nil, fmt.Errorf("coupon: create template: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "coupon_template_create", "coupon_template:"+t.ID, "success")
	return templateResp(*t), nil
}

// UpdateTemplate 编辑模板：同值 → 直接返回现值且不写审计（PR12 快照语义：不回写已发实例）。
func (s *Service) UpdateTemplate(ctx context.Context, id string, in TemplateUpdateReq) (*TemplateResp, error) {
	cur, err := s.store.GetTemplate(ctx, id)
	if err != nil {
		return nil, mapStoreErr(err, "get template")
	}
	next, err := s.buildTemplate(ctx, in.withUpdateDefaults(cur))
	if err != nil {
		return nil, err
	}
	next.ID = cur.ID
	next.CreatedAt = cur.CreatedAt
	if templatesEqual(*cur, *next) {
		return templateResp(*cur), nil
	}
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdateTemplateTx(ctx, tx, *next)
	}); errors.Is(err, store.ErrNameExists) {
		// 改名撞 uk_name（含已软删行）与创建同码同文案：用户输入冲突不得落 500（PR12 / §九 ⑧①）。
		return nil, apperr.ErrFailedPrecondition.WithMessage(msgTemplateNameExists)
	} else if err != nil {
		return nil, fmt.Errorf("coupon: update template: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "coupon_template_update", "coupon_template:"+id, "success")
	return templateResp(*next), nil
}

// DeleteTemplate 软删模板：已 enabled=0 → 直接返回不写审计（PR12）。
func (s *Service) DeleteTemplate(ctx context.Context, id string) error {
	cur, err := s.store.GetTemplate(ctx, id)
	if err != nil {
		return mapStoreErr(err, "get template")
	}
	if !cur.Enabled {
		return nil
	}
	cur.Enabled = false
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdateTemplateTx(ctx, tx, *cur)
	}); err != nil {
		return fmt.Errorf("coupon: delete template: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), ctxUser(ctx), "coupon_template_update", "coupon_template:"+id, "success")
	return nil
}

// ListTemplates 模板列表（管理端含软删行 / 销售端仅 enabled）。
func (s *Service) ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) (*TemplateListResp, error) {
	page, pageSize, err := service.NormalizePaging(page, pageSize)
	if err != nil {
		return nil, err // GC23：上界越界 → 400，不得穿透成 500
	}
	items, total, err := s.store.ListTemplates(ctx, onlyEnabled, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("coupon: list templates: %w", err)
	}
	resp := &TemplateListResp{Total: total, Page: page, PageSize: pageSize, Items: make([]TemplateResp, 0, len(items))}
	for _, t := range items {
		resp.Items = append(resp.Items, *templateResp(t))
	}
	return resp, nil
}

// buildTemplate 校验并组装模板模型（PR12 校验：0<rate<1、category_scope 白名单、pattern ≤64、
// schedule_at 按类型解析、region_scope 值域 1–9）。
func (s *Service) buildTemplate(ctx context.Context, in TemplateCreateReq) (*model.CouponTemplate, error) {
	if err := s.validateTemplateFields(in); err != nil {
		return nil, err
	}
	categoryScope, err := marshalStringSlice(in.CategoryScope)
	if err != nil {
		return nil, err
	}
	customerScope, err := marshalStringSlice(in.CustomerScope)
	if err != nil {
		return nil, err
	}
	regionScope, err := marshalInt8Slice(in.RegionScope)
	if err != nil {
		return nil, err
	}
	discountRate := canonicalRate(in.DiscountRate)
	normalizedRate, _ := new(big.Rat).SetString(discountRate)
	if normalizedRate.Cmp(big.NewRat(0, 1)) <= 0 || normalizedRate.Cmp(big.NewRat(1, 1)) >= 0 {
		return nil, apperr.ErrInvalidParam.WithMessage("discount_rate must remain between 0 and 1 at DECIMAL(4,3)")
	}
	return &model.CouponTemplate{
		ID:            uuid.NewString(),
		Name:          in.Name,
		DiscountRate:  discountRate,
		CategoryScope: categoryScope,
		Pattern:       in.Pattern,
		MinOrderQty:   in.MinOrderQty,
		CustomerScope: customerScope,
		RegionScope:   regionScope,
		ValidFrom:     in.ValidFrom.UTC(),
		ValidTo:       in.ValidTo.UTC(),
		Quota:         in.Quota,
		ScheduleType:  in.ScheduleType,
		ScheduleAt:    in.ScheduleAt,
		TriggerType:   in.TriggerType,
		TargetScope:   in.TargetScope,
		Enabled:       derefBool(in.Enabled),
	}, nil
}

// validateTemplateFields 校验模板入参（PR12 值域 + PR1 列宽），失败一律 400。
func (s *Service) validateTemplateFields(in TemplateCreateReq) error {
	rate := new(big.Rat)
	if _, ok := rate.SetString(in.DiscountRate); !ok {
		return apperr.ErrInvalidParam.WithMessage("discount_rate must be a decimal")
	}
	if rate.Cmp(big.NewRat(0, 1)) <= 0 || rate.Cmp(big.NewRat(1, 1)) >= 0 {
		return apperr.ErrInvalidParam.WithMessage("discount_rate must be between 0 and 1")
	}
	for _, c := range in.CategoryScope {
		if !productmodel.ValidCategoryCode(c) {
			return apperr.ErrInvalidParam.WithMessage("invalid category in category_scope")
		}
	}
	// PR1 列宽前置校验（GC6）：name VARCHAR(128) / pattern VARCHAR(64) 在 utf8mb4 下按**字符**计数。
	// 不前置拦则超长值穿透到 MySQL 严格模式（1406 Data too long）→ 裸 error → 500，而非 400
	// （与 product.buildProduct 对 products.name 的同款口径）。
	if runeLen(in.Name) > 128 {
		return apperr.ErrInvalidParam.WithMessage("name exceeds 128 characters")
	}
	if in.Pattern != nil && runeLen(*in.Pattern) > 64 {
		return apperr.ErrInvalidParam.WithMessage("pattern exceeds 64 characters")
	}
	if in.ScheduleType != model.ScheduleTypeNone && in.ScheduleType != model.ScheduleTypeOnce && in.ScheduleType != model.ScheduleTypeYearly {
		return apperr.ErrInvalidParam.WithMessage("invalid schedule_type")
	}
	switch in.ScheduleType {
	case model.ScheduleTypeOnce:
		if in.ScheduleAt == nil {
			return apperr.ErrInvalidParam.WithMessage("schedule_at required for once")
		}
		if _, err := time.Parse(time.RFC3339, *in.ScheduleAt); err != nil {
			return apperr.ErrInvalidParam.WithMessage("schedule_at must be ISO 8601 for once")
		}
	case model.ScheduleTypeYearly:
		if in.ScheduleAt == nil {
			return apperr.ErrInvalidParam.WithMessage("schedule_at required for yearly")
		}
		if _, err := time.ParseInLocation("01-02", *in.ScheduleAt, s.bizLoc); err != nil {
			return apperr.ErrInvalidParam.WithMessage("schedule_at must be MM-DD for yearly")
		}
	}
	if in.TriggerType != model.TriggerTypeNone && in.TriggerType != model.TriggerTypeOrderCompleted {
		return apperr.ErrInvalidParam.WithMessage("invalid trigger_type")
	}
	if in.TargetScope != model.TargetScopeAllCustomer && in.TargetScope != model.TargetScopeRegion && in.TargetScope != model.TargetScopeCustomers {
		return apperr.ErrInvalidParam.WithMessage("invalid target_scope")
	}
	for _, r := range in.RegionScope {
		if !locale.ValidRegionIDInt(int(r)) {
			return apperr.ErrInvalidParam.WithMessage("invalid region in region_scope")
		}
	}
	return nil
}

// withCreateDefaults 创建路径补 PR12 / PR1 登记缺省（= DDL DEFAULT 的同款语义）：
// schedule_type / trigger_type 缺省 `none`、target_scope 缺省 `all_customer`、enabled 缺省 1。
// §9.2 POST 行「请求体 = PR12 全部字段」指字段集，不等于逐字段必填；不补缺省则省略
// `enabled` 会直接创建出软删态模板（从 AD57 / AD58 / AD13 发放入口消失、issuePrecheck 返 409）。
func (r TemplateCreateReq) withCreateDefaults() TemplateCreateReq {
	if r.ScheduleType == "" {
		r.ScheduleType = model.ScheduleTypeNone
	}
	if r.TriggerType == "" {
		r.TriggerType = model.TriggerTypeNone
	}
	if r.TargetScope == "" {
		r.TargetScope = model.TargetScopeAllCustomer
	}
	if r.Enabled == nil {
		r.Enabled = new(true) // PR1：enabled TINYINT(1) NOT NULL DEFAULT 1
	}
	return r
}

// withUpdateDefaults 编辑路径：省略的字段**沿用现值**。PUT 为全量覆盖语义（§9.2），但
// `enabled` 不得因省略而静默软删或静默恢复——PR12「软删恢复即 enabled=1 的编辑」要求显式表达。
func (r TemplateCreateReq) withUpdateDefaults(cur *model.CouponTemplate) TemplateCreateReq {
	if r.ScheduleType == "" {
		r.ScheduleType = cur.ScheduleType
	}
	if r.TriggerType == "" {
		r.TriggerType = cur.TriggerType
	}
	if r.TargetScope == "" {
		r.TargetScope = cur.TargetScope
	}
	if r.Enabled == nil {
		enabled := cur.Enabled
		r.Enabled = &enabled
	}
	return r
}

// derefBool *bool → bool（缺省语义已由 withCreate/UpdateDefaults 补齐，此处 nil 仅防御性归 false）。
func derefBool(p *bool) bool { return p != nil && *p }

// --- 发放（PR14 三模式） ---

// IssueCoupons 管理手动发券：前置校验 → 接收人解析（SV104 清单校验）→ 逐户事务发放 →
// 提交后逐户发布 #26（失败仅 WARN）。
func (s *Service) IssueCoupons(ctx context.Context, operatorID string, in IssueReq) (*IssueResp, error) {
	template, err := s.issuePrecheck(ctx, in.TemplateID)
	if err != nil {
		return nil, err
	}
	recipients, err := s.resolveManualRecipients(ctx, template, in.CustomerIDs, operatorID)
	if err != nil {
		return nil, err
	}

	resp := &IssueResp{IssuedCount: 0, CouponIDs: []string{}}
	for _, customerID := range recipients {
		var notif *IssuedNotification
		err := s.tx(ctx, func(tx *sql.Tx) error {
			n, err := s.issueOne(ctx, tx, template, customerID, nil, operatorID)
			if err != nil {
				return err
			}
			notif = n
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("coupon: issue: %w", err)
		}
		if notif != nil {
			AuditIssuedNotification(ctx, *notif)
			// 每户提交后立即发布，后续接收人失败不得吞掉已提交实例的 #26。
			s.publishIssued(ctx, []IssuedNotification{*notif})
			resp.CouponIDs = append(resp.CouponIDs, notif.Payload.CouponInstanceID)
			resp.IssuedCount++
		}
	}
	return resp, nil
}

// IssueCouponForSales 销售定向发券（PR15）：GetUser 归属校验 → 单发 → #26。
func (s *Service) IssueCouponForSales(ctx context.Context, salesID string, in SalesIssueReq) (*SalesIssueResp, error) {
	user, err := s.user.GetUser(ctx, in.CustomerID)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, apperr.ErrNotFound
		}
		if errors.Is(err, apperr.ErrServiceUnavailable) {
			return nil, apperr.ErrServiceUnavailable
		}
		// E11：未登记 code 兜底 → WARN 审计（action=issue_coupon，L18 product-svc 组）。
		s.auditCatalogFallback(ctx, err, salesID, in.TemplateID)
		return nil, fmt.Errorf("coupon: get customer: %w", err)
	}
	if user.SalesId != salesID {
		logger.Audit(logger.LFromContext(ctx), salesID, "issue_coupon", "coupon_template:"+in.TemplateID, "cross_bound_rejected")
		return nil, apperr.ErrForbidden
	}
	template, err := s.issuePrecheck(ctx, in.TemplateID)
	if err != nil {
		return nil, err
	}
	var notif *IssuedNotification
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		n, err := s.issueOne(ctx, tx, template, in.CustomerID, nil, salesID)
		if err != nil {
			return err
		}
		notif = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("coupon: sales issue: %w", err)
	}
	if notif != nil {
		AuditIssuedNotification(ctx, *notif)
		s.publishIssued(ctx, []IssuedNotification{*notif})
		return &SalesIssueResp{CouponID: notif.Payload.CouponInstanceID}, nil
	}
	return nil, apperr.ErrFailedPrecondition.WithMessage("quota exceeded")
}

// issuePrecheck 三种发放模式统一前置（PR14）：模板存在 404 / enabled=1 409 / 有效期 409。
func (s *Service) issuePrecheck(ctx context.Context, templateID string) (*model.CouponTemplate, error) {
	template, err := s.store.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, mapStoreErr(err, "get template")
	}
	if !template.Enabled {
		return nil, apperr.ErrFailedPrecondition
	}
	if template.ValidTo.Before(s.nowTime()) {
		return nil, apperr.ErrFailedPrecondition
	}
	return template, nil
}

// resolveManualRecipients 管理手动接收人解析（PR14 ③ + §9.2 该行唯一登记处）：
// 清单非空 → 逐两项校验（**存在性**由 ListUsersByIDs、**角色与 active** 由
// ListUserIDsByRole("customer") 求交集承担），无效项跳过 + WARN、全部无效 400；
// 缺省按 target_scope 目录规则。角色维度不得依赖 ListUsersByIDs：其 UserContact 为
// 排他最小集（U10 ②：user_id / email / name / language，无 role，且含批量 PII 不宜扩字段）。
func (s *Service) resolveManualRecipients(ctx context.Context, template *model.CouponTemplate, customerIDs []string, actorID string) ([]string, error) {
	if len(customerIDs) > 0 {
		contacts, err := s.user.ListUsersByIDs(ctx, customerIDs)
		if err != nil {
			s.auditCatalogFallback(ctx, err, actorID, template.ID)
			return nil, apperr.ErrServiceUnavailable // PR14 ③：目录失败 → 503 且不落任何实例
		}
		exists := make(map[string]bool, len(contacts))
		for _, c := range contacts {
			exists[c.UserId] = true
		}
		activeCustomers, err := s.user.ListUserIDsByRole(ctx, jwtx.RoleCustomer, 0)
		if err != nil {
			s.auditCatalogFallback(ctx, err, actorID, template.ID)
			return nil, apperr.ErrServiceUnavailable
		}
		isCustomer := make(map[string]bool, len(activeCustomers))
		for _, id := range activeCustomers {
			isCustomer[id] = true
		}
		seen := make(map[string]bool, len(customerIDs))
		ordered := make([]string, 0, len(customerIDs))
		for _, id := range customerIDs {
			switch {
			case seen[id]:
				continue // 请求内重复项只发一张（幂等口径同 §9.2：无请求级幂等键，但不得因重复入参而重复发放）
			case !exists[id]:
				logger.LFromContext(ctx).Warn("issue: unknown customer id skipped", zap.String("customer_id", id))
			case !isCustomer[id]:
				// 非 customer 角色或非 active：跳过 + WARN（#26 对其不产生有效投递）
				logger.LFromContext(ctx).Warn("issue: non-customer or inactive id skipped", zap.String("customer_id", id))
			default:
				seen[id] = true
				ordered = append(ordered, id)
			}
		}
		if len(ordered) == 0 {
			return nil, apperr.ErrInvalidParam.WithMessage("no valid customer in customer_ids")
		}
		return ordered, nil
	}
	ids, err := s.resolveByTargetScope(ctx, template, actorID)
	if errors.Is(err, errDirectoryUnavailable) {
		// PR14 ③ / §9.2 `POST /admin/coupons/issue` 行（唯一登记处）：管理手动发放的目录调用
		// **任一**失败一律 503 且不落任何实例（E3：503 = 上游依赖故障）。必须与上方显式清单分支
		// 同款收敛——按 gRPC 原码透传会让 user-svc 超时经 E7 落 504，同一端点两条解析路径口径分叉。
		// 定时模式不经此处（PR14 要求「本轮跳过 + WARN、下一轮重试」，须保留原始错误文本）。
		return nil, apperr.ErrServiceUnavailable
	}
	return ids, err
}

// auditCatalogFallback E11：目录 / 归属调用命中未登记 gRPC code 兜底时输出 WARN 审计
// （`action=issue_coupon` / `resource=coupon_template:{id}` / `result=failed`，L18 / L19 / L20）。
// 非兜底错误不重复落审计——业务侧已按 PR14 / PR15 的失败语义各自留痕。
func (s *Service) auditCatalogFallback(ctx context.Context, err error, actorID, templateID string) {
	if !client.FellBack(err) {
		return
	}
	logger.AuditFailureWithFields(logger.LFromContext(ctx), actorID, "issue_coupon",
		"coupon_template:"+templateID, "failed", zap.Error(err))
}

// errDirectoryUnavailable 标记「user-svc 目录调用失败」并以 %w 保留原始错误文本：定时模式
// 据此落 WARN 时仍可查到原码，手动模式由 resolveManualRecipients 收敛为 503。
// 只有目录调用被本哨兵包裹——非目录错误（payload 解析、target_scope 非法）不得被误收敛成 503。
var errDirectoryUnavailable = errors.New("coupon: user directory unavailable")

// resolveByTargetScope 目录规则解析（PR14 接收人矩阵 ① 与 ③ 缺省同款目录规则）：all_customer 全量 /
// region 逐区域合并去重 / customers 清单必填（缺省清单即错误）。目录调用失败以
// errDirectoryUnavailable 包裹上抛，由调用方按发放模式分流（定时跳过重试 / 手动 503）。
func (s *Service) resolveByTargetScope(ctx context.Context, template *model.CouponTemplate, actorID string) ([]string, error) {
	switch template.TargetScope {
	case model.TargetScopeAllCustomer:
		ids, err := s.user.ListUserIDsByRole(ctx, jwtx.RoleCustomer, 0)
		if err != nil {
			s.auditCatalogFallback(ctx, err, actorID, template.ID)
			return nil, fmt.Errorf("%w: %w", errDirectoryUnavailable, err)
		}
		return ids, nil
	case model.TargetScopeRegion:
		var regions []int8
		if err := json.Unmarshal([]byte(derefStr(template.RegionScope)), &regions); err != nil {
			return nil, fmt.Errorf("coupon: parse region_scope: %w", err)
		}
		seen := make(map[string]bool)
		var out []string
		for _, r := range regions {
			ids, err := s.user.ListUserIDsByRole(ctx, jwtx.RoleCustomer, r)
			if err != nil {
				s.auditCatalogFallback(ctx, err, actorID, template.ID)
				return nil, fmt.Errorf("%w: %w", errDirectoryUnavailable, err)
			}
			for _, id := range ids {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
			}
		}
		return out, nil
	case model.TargetScopeCustomers:
		return nil, apperr.ErrInvalidParam.WithMessage("customer_ids required when target_scope=customers")
	default:
		return nil, apperr.ErrInvalidParam.WithMessage("invalid target_scope")
	}
}

// issueOne 是三种发放模式共用的 DB helper：同事务配额 FOR UPDATE + 实例快照 INSERT。
// 成功审计与事件发布都在事务提交后进行；仅定时模式写 schedule_date。
func (s *Service) issueOne(ctx context.Context, tx *sql.Tx, template *model.CouponTemplate, customerID string, scheduleDate *string, actorID string) (*IssuedNotification, error) {
	if template.Quota != nil {
		count, err := s.store.CountInstancesForUpdateTx(ctx, tx, template.ID)
		if err != nil {
			return nil, err
		}
		if count >= int64(*template.Quota) {
			logger.LFromContext(ctx).Warn("issue: quota exceeded, skip",
				zap.String("template_id", template.ID))
			logger.Audit(logger.LFromContext(ctx), actorID, "issue_coupon", "coupon_template:"+template.ID, "quota_exceeded")
			return nil, nil
		}
	}
	inst := model.CouponInstance{
		ID:            uuid.NewString(),
		TemplateID:    template.ID,
		CustomerID:    customerID,
		CouponName:    template.Name,
		DiscountRate:  template.DiscountRate,
		CategoryScope: template.CategoryScope,
		Pattern:       template.Pattern,
		MinOrderQty:   template.MinOrderQty,
		CustomerScope: template.CustomerScope,
		RegionScope:   template.RegionScope,
		ValidFrom:     template.ValidFrom,
		Status:        model.InstanceStatusUnused,
		IssuedAt:      s.nowTime(),
		ExpiresAt:     template.ValidTo,
		ScheduleDate:  scheduleDate,
	}
	if err := s.store.InsertInstanceTx(ctx, tx, inst); err != nil {
		if errors.Is(err, store.ErrDuplicateIssue) {
			return nil, nil // 唯一键兜底：同发放日同客户已有实例 → 幂等跳过（PR14 ① 续发）
		}
		return nil, err
	}
	eventID := uuid.NewString()
	return &IssuedNotification{
		EventID:       eventID,
		TargetUserIDs: []string{customerID},
		ActorID:       actorID,
		Payload: CouponIssuedPayload{
			EventID:          eventID,
			TargetUserIDs:    []string{customerID},
			CouponInstanceID: inst.ID,
			CouponName:       inst.CouponName,
			DiscountRate:     inst.DiscountRate,
			ValidTo:          inst.ExpiresAt,
		},
	}, nil
}

// AuditIssuedNotification 在发券事务已提交后记录成功审计（PR11 / L19）。
func AuditIssuedNotification(ctx context.Context, n IssuedNotification) {
	actor := n.ActorID
	if actor == "" {
		actor = auditActorNone
	}
	logger.Audit(logger.LFromContext(ctx), actor, "issue_coupon", "coupon:"+n.Payload.CouponInstanceID, "success")
}

// publishIssued 发布已提交且已审计的 #26（PR10：发布失败仅 WARN，不阻塞发放流程）。
func (s *Service) publishIssued(ctx context.Context, notifs []IssuedNotification) {
	s.publishIssuedWhile(ctx, notifs, nil)
}

func (s *Service) publishIssuedWhile(ctx context.Context, notifs []IssuedNotification, shouldContinue func() bool) {
	if s.publisher == nil {
		return
	}
	for _, n := range notifs {
		if shouldContinue != nil && !shouldContinue() {
			return
		}
		// GC19 附表：`coupon-events` 分区键 = customer_id。
		key := ""
		if len(n.Payload.TargetUserIDs) > 0 {
			key = n.Payload.TargetUserIDs[0]
		}
		if err := s.publisher.Publish(ctx, EventCouponIssued, key, n.Payload); err != nil {
			logger.LFromContext(ctx).Warn("issue: publish coupon.issued failed",
				zap.String("event_id", n.EventID), zap.Error(err))
		}
	}
}

// --- 核验（PR16，只读） ---

// ValidateCoupon 核验券：PR16 短路顺序 客户 → status → 区域 → 有效期 → 品类 → 花色 → 最小数量；
// 命中行按 CatalogPricer 计价，coupon_amount = Σ ROUND(original_price×rate,2)×qty。
func (s *Service) ValidateCoupon(ctx context.Context, in ValidateReq) (*ValidateResp, error) {
	now := s.nowTime()
	qualityStd := service.QualitySGS
	if in.QualityStandard != nil {
		qualityStd = *in.QualityStandard
	}

	inst, err := s.store.GetInstance(ctx, in.CouponID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			// 先判错再比归属：store 未命中与出错一律返 nil 实例，短路条件里直接解引用
			// 会在 MySQL 抖动（非 ErrNotFound）时 panic → 被 recovery 兜成 Internal，而非 E7 的 Unavailable→503。
			return nil, fmt.Errorf("coupon: get instance: %w", err)
		}
		// PR16：券不存在按客户维度同码表达（不外泄券实例存在性）；无实例即无快照可回。
		return s.validateInvalid(ctx, in, "CUSTOMER_NOT_MATCHED", ""), nil
	}
	if inst.CustomerID != in.CustomerID {
		// 同上：不属于该客户与券不存在同码，且**不回带他人券的折扣率快照**。
		return s.validateInvalid(ctx, in, "CUSTOMER_NOT_MATCHED", ""), nil
	}
	switch inst.Status {
	case model.InstanceStatusUsed:
		return s.validateInvalid(ctx, in, "ALREADY_USED", inst.DiscountRate), nil
	case model.InstanceStatusExpired:
		return s.validateInvalid(ctx, in, "EXPIRED", inst.DiscountRate), nil
	}
	if inst.RegionScope != nil {
		// PR16：NULL=不限；空数组或非法快照均 fail-closed，不得跳过区域维度。
		var regions []int8
		if err := json.Unmarshal([]byte(*inst.RegionScope), &regions); err != nil {
			logger.LFromContext(ctx).Warn("validate: invalid region_scope snapshot, fail closed",
				zap.String("coupon_id", in.CouponID), zap.Error(err))
			return s.validateInvalid(ctx, in, "REGION_NOT_MATCHED", inst.DiscountRate), nil
		}
		if !containsInt8(regions, in.RegionID) {
			return s.validateInvalid(ctx, in, "REGION_NOT_MATCHED", inst.DiscountRate), nil
		}
	}
	if now.Before(inst.ValidFrom) {
		return s.validateInvalid(ctx, in, "NOT_YET_EFFECTIVE", inst.DiscountRate), nil
	}
	if now.After(inst.ExpiresAt) {
		return s.validateInvalid(ctx, in, "EXPIRED", inst.DiscountRate), nil
	}

	lines, err := s.catalog.PriceCouponLines(ctx, in.Items, in.RegionID, qualityStd)
	if err != nil {
		return nil, err
	}
	byCategory := filterByCategory(lines, inst.CategoryScope)
	if len(byCategory) == 0 && inst.CategoryScope != nil {
		return s.validateInvalid(ctx, in, "CATEGORY_NOT_MATCHED", inst.DiscountRate), nil
	}
	hits := filterByPattern(byCategory, inst.Pattern)
	if len(hits) == 0 && inst.Pattern != nil {
		return s.validateInvalid(ctx, in, "PATTERN_NOT_MATCHED", inst.DiscountRate), nil
	}
	if inst.MinOrderQty != nil {
		var qty uint64
		for _, l := range hits {
			qty += uint64(l.Qty)
		}
		if qty < uint64(*inst.MinOrderQty) {
			return s.validateInvalid(ctx, in, "MIN_QTY_NOT_MET", inst.DiscountRate), nil
		}
	}

	amount, err := couponAmount(hits, inst.DiscountRate)
	if err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), in.CustomerID, "validate_coupon", "coupon:"+in.CouponID, "success")
	return &ValidateResp{Valid: true, InvalidReason: "UNSPECIFIED", CouponAmount: amount, DiscountRate: inst.DiscountRate}, nil
}

// validateInvalid 组装 valid=false 响应：`coupon_amount` 恒 0（PR16）；`discount_rate` 取**已读到的
// 实例发放时快照**（PR16 出参契约），仅券不存在 / 不属于该客户时无快照可取而回空串——
// 回 "0" 会落在 PR12 登记的 `0 < rate < 1` 值域之外，且令调用方按响应渲染出「0 折」。
func (s *Service) validateInvalid(ctx context.Context, in ValidateReq, reason, discountRate string) *ValidateResp {
	logger.Audit(logger.LFromContext(ctx), in.CustomerID, "validate_coupon", "coupon:"+in.CouponID, "coupon_invalid")
	return &ValidateResp{Valid: false, InvalidReason: reason, CouponAmount: "0", DiscountRate: discountRate}
}

// --- 核销（PR17） ---

// RedeemCoupon 核销券：cache-aside → 锁（SETNX + Lua 释放）→ 幂等行 → 状态与归属 →
// 行锁 CAS + 核销行 → 缓存 24h → 审计。
func (s *Service) RedeemCoupon(ctx context.Context, in RedeemReq) (*RedeemResp, error) {
	// ① cache-aside：命中 SUCCESS 直接返回（PR17 读取方仅为 RedeemCoupon）。
	if resp := s.cachedRedeem(ctx, in.OrderID); resp != nil {
		return resp, nil
	}

	// ② 并发互斥锁（SETNX 5s）；未获锁轮询 100ms，总等待上限 3s（PR17）。
	holder, err := s.lockOrder(ctx, in.OrderID)
	if err != nil {
		return nil, err
	}
	defer s.releaseLock(ctx, in.OrderID, holder)
	now := s.nowTime() // 获锁后重新取时，锁等待期间跨期不得按旧时间核销（PR17）

	// ③ DB 幂等权威（PR18）：同订单已核销 → SUCCESS + 原 redeem_id。
	if usage, err := s.store.GetUsageByIdempotencyKey(ctx, in.OrderID); err == nil {
		return &RedeemResp{Result: "SUCCESS", RedeemID: usage.ID}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("coupon: get usage: %w", err)
	}

	// ④ 实例状态与归属（券不存在 / 归属不符 → CUSTOMER_NOT_MATCHED，不外泄存在性）。
	inst, terminal, err := s.redeemableInstance(ctx, in, now)
	if terminal != nil || err != nil {
		return terminal, err
	}

	// ⑤ 事务内行锁 CAS + 核销行（1062 → 幂等回读）。
	usageID, err := s.redeemTx(ctx, in, inst, now)
	if errors.Is(err, store.ErrDuplicateRedeem) {
		if usage, gerr := s.store.GetUsageByIdempotencyKey(ctx, in.OrderID); gerr == nil {
			return &RedeemResp{Result: "SUCCESS", RedeemID: usage.ID}, nil
		}
		return nil, fmt.Errorf("coupon: idempotent reread: %w", err)
	}
	if errors.Is(err, store.ErrNotFound) {
		return s.redeemAfterCASConflict(ctx, in, now)
	}
	if err != nil {
		return nil, fmt.Errorf("coupon: redeem tx: %w", err)
	}

	// ⑥ 缓存 24h（DB 权威；写失败仅 WARN，PR17）。
	s.cacheRedeemSuccess(ctx, in.OrderID, usageID)
	logger.Audit(logger.LFromContext(ctx), in.CustomerID, "redeem_coupon", "coupon:"+in.CouponID, "success")
	return &RedeemResp{Result: "SUCCESS", RedeemID: usageID}, nil
}

// cachedRedeem 读核销幂等缓存；未命中 / 脏值 / 读失败一律返回 nil 回落 DB 权威（PR17）。
func (s *Service) cachedRedeem(ctx context.Context, orderID string) *RedeemResp {
	cached, err := s.rdb.Get(ctx, "coupon:idem:"+orderID).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			logger.LFromContext(ctx).Warn("redeem: read idem cache failed", zap.Error(err))
		}
		return nil
	}
	resp, _ := parseCachedRedeem(cached)
	return resp
}

// lockOrder 取同订单核销锁，返回 holder 供 Lua 校验释放；等待超时 → ErrLockAborted（PR17）。
func (s *Service) lockOrder(ctx context.Context, orderID string) (string, error) {
	holder := uuid.NewString()
	acquired, err := s.acquireLock(ctx, orderID, holder)
	if err != nil {
		return "", err
	}
	if !acquired {
		return "", ErrLockAborted
	}
	return holder, nil
}

// redeemableInstance 读实例并判定可核销性；不可核销时返回已审计的终止响应（PR17 短路顺序）。
func (s *Service) redeemableInstance(ctx context.Context, in RedeemReq, now time.Time) (*model.CouponInstance, *RedeemResp, error) {
	inst, err := s.store.GetInstance(ctx, in.CouponID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			// 先判错再比归属（同 ValidateCoupon）：store 出错一律返 nil 实例，直接解引用会 panic。
			return nil, nil, fmt.Errorf("coupon: get instance: %w", err)
		}
		logger.Audit(logger.LFromContext(ctx), in.CustomerID, "redeem_coupon", "coupon:"+in.CouponID, "coupon_invalid")
		return nil, &RedeemResp{Result: "CUSTOMER_NOT_MATCHED"}, nil
	}
	if result, ok := classifyRedeemInstance(inst, in.CustomerID, now); ok {
		logger.Audit(logger.LFromContext(ctx), in.CustomerID, "redeem_coupon", "coupon:"+in.CouponID, "coupon_invalid")
		return nil, &RedeemResp{Result: result}, nil
	}
	return inst, nil, nil
}

// classifyRedeemInstance 按 PR17 状态与归属判定核销结果（主路径与 CAS 败者回读共用一份判据）；
// ok=false 表示实例仍可核销（无终止态）。
func classifyRedeemInstance(inst *model.CouponInstance, customerID string, now time.Time) (string, bool) {
	switch {
	case inst.CustomerID != customerID:
		return "CUSTOMER_NOT_MATCHED", true
	case inst.Status == model.InstanceStatusUsed:
		return "ALREADY_USED", true
	case inst.Status == model.InstanceStatusExpired || now.After(inst.ExpiresAt):
		return "EXPIRED", true
	case now.Before(inst.ValidFrom):
		return "NOT_YET_EFFECTIVE", true
	}
	return "", false
}

// redeemTx 事务内行锁 CAS + 核销行；1062 → ErrDuplicateRedeem、CAS 败者 → store.ErrNotFound。
func (s *Service) redeemTx(ctx context.Context, in RedeemReq, inst *model.CouponInstance, now time.Time) (string, error) {
	var usageID string
	err := s.tx(ctx, func(tx *sql.Tx) error {
		ok, err := s.store.MarkUsedTx(ctx, tx, inst.ID, now)
		if err != nil {
			return err
		}
		if !ok {
			return store.ErrNotFound // 并发败者：提交后按 ALREADY_USED 回读
		}
		u := model.CouponUsage{
			ID:               uuid.NewString(),
			CouponInstanceID: inst.ID,
			OrderID:          in.OrderID,
			CustomerID:       in.CustomerID,
			IdempotencyKey:   in.OrderID,
			CouponAmount:     in.CouponAmount, // PR17：原值落库，不重算
			CurrencyCode:     in.CurrencyCode,
			UsedAt:           now,
		}
		if err := s.store.InsertUsageTx(ctx, tx, u); err != nil {
			return err
		}
		usageID = u.ID
		return nil
	})
	return usageID, err
}

// cacheRedeemSuccess 回写 24h 幂等缓存（DB 权威；写失败仅 WARN，PR17）。
func (s *Service) cacheRedeemSuccess(ctx context.Context, orderID, usageID string) {
	if err := s.rdb.Set(ctx, "coupon:idem:"+orderID, "SUCCESS|"+usageID, 24*time.Hour).Err(); err != nil {
		service.IncRedisWriteFailed("coupon_idem")
		logger.LFromContext(ctx).Warn("redeem: write idem cache failed", zap.Error(err))
	}
}

func (s *Service) redeemAfterCASConflict(ctx context.Context, in RedeemReq, now time.Time) (*RedeemResp, error) {
	inst, err := s.store.GetInstance(ctx, in.CouponID)
	if errors.Is(err, store.ErrNotFound) {
		return &RedeemResp{Result: "CUSTOMER_NOT_MATCHED"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("coupon: reread after CAS conflict: %w", err)
	}
	result, ok := classifyRedeemInstance(inst, in.CustomerID, now)
	if !ok {
		return nil, fmt.Errorf("coupon: CAS conflict without terminal instance state")
	}
	logger.Audit(logger.LFromContext(ctx), in.CustomerID, "redeem_coupon", "coupon:"+in.CouponID, "coupon_invalid")
	return &RedeemResp{Result: result}, nil
}

func (s *Service) acquireLock(ctx context.Context, orderID, holder string) (bool, error) {
	// PR17 口径：3s；等待按真实时间推进（now() 注入的是业务时钟，不做等待计时）。
	deadline := time.Now().Add(s.lockWait)
	for {
		ok, err := s.rdb.SetNX(ctx, "coupon:lock:"+orderID, holder, 5*time.Second).Result()
		if err != nil {
			service.IncRedisWriteFailed("coupon_lock")
			return false, fmt.Errorf("coupon: acquire lock: %w", err)
		}
		if ok {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-s.lockPollTimer(ctx):
		}
	}
}

// lockPollTimer 轮询一次的计时；after 未设置（含测试直接构造 Service）时回退真实 time.After。
func (s *Service) lockPollTimer(ctx context.Context) <-chan time.Time {
	if s.after != nil {
		return s.after(ctx, s.lockPoll)
	}
	return time.After(s.lockPoll)
}

// releaseLock 经 Lua compare-and-del 仅释放本次 holder（GC28 ⑤，禁止裸 DEL）。
func (s *Service) releaseLock(ctx context.Context, orderID, holder string) {
	const lua = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
	// 业务请求可能已经取消；释锁仍需执行，否则只能等 TTL 并阻塞后续幂等请求。
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if _, err := s.rdb.Eval(releaseCtx, lua, []string{"coupon:lock:" + orderID}, holder).Result(); err != nil {
		service.IncRedisWriteFailed("coupon_lock")
		logger.LFromContext(ctx).Warn("redeem: release lock failed", zap.Error(err))
	}
}

// --- 查询 / 回滚（PR18 / PR19） ---

// QueryCouponOperation 幂等查询：直读 coupon_usages（不读缓存，PR18）。
func (s *Service) QueryCouponOperation(ctx context.Context, orderID string) (*QueryResp, error) {
	usage, err := s.store.GetUsageByIdempotencyKey(ctx, orderID)
	if errors.Is(err, store.ErrNotFound) {
		return &QueryResp{Result: "UNSPECIFIED"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("coupon: query operation: %w", err)
	}
	return &QueryResp{Result: "SUCCESS", RedeemID: usage.ID}, nil
}

// RollbackCoupon 幂等回滚：与核销共用订单锁，锁内完成单事务及 DEL，避免旧 SUCCESS 缓存复生。
func (s *Service) RollbackCoupon(ctx context.Context, in RollbackReq) (*RollbackResp, error) {
	holder := uuid.NewString()
	acquired, lockErr := s.acquireLock(ctx, in.OrderID, holder)
	if lockErr != nil {
		return nil, lockErr
	}
	if !acquired {
		logger.Audit(logger.LFromContext(ctx), auditActorNone, "rollback_coupon", "coupon:"+in.CouponID, "failed")
		return &RollbackResp{Result: "FAILED"}, nil
	}
	defer s.releaseLock(ctx, in.OrderID, holder)
	now := s.nowTime() // 获锁后重新取时，与核销路径一致
	noop := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		usage, err := s.store.DeleteUsageTx(ctx, tx, in.OrderID)
		if errors.Is(err, store.ErrNotFound) {
			noop = true
			return nil
		}
		if err != nil {
			return err
		}
		if usage.CouponInstanceID != in.CouponID {
			return errCouponIDMismatch
		}
		return s.store.RestoreInstanceTx(ctx, tx, usage.CouponInstanceID, now)
	})
	if errors.Is(err, errCouponIDMismatch) {
		logger.Audit(logger.LFromContext(ctx), auditActorNone, "rollback_coupon", "coupon:"+in.CouponID, "failed")
		return &RollbackResp{Result: "FAILED"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("coupon: rollback tx: %w", err)
	}
	// 回滚（含 NOOP）后一律 DEL 缓存；DEL 失败 → FAILED（Saga 重试仍会再 DEL，PR19）。
	if err := s.rdb.Del(ctx, "coupon:idem:"+in.OrderID).Err(); err != nil {
		service.IncRedisWriteFailed("coupon_idem")
		logger.LFromContext(ctx).Warn("rollback: delete idem cache failed", zap.Error(err))
		logger.Audit(logger.LFromContext(ctx), auditActorNone, "rollback_coupon", "coupon:"+in.CouponID, "failed")
		return &RollbackResp{Result: "FAILED"}, nil
	}
	if noop {
		logger.Audit(logger.LFromContext(ctx), auditActorNone, "rollback_coupon", "coupon:"+in.CouponID, "success")
		return &RollbackResp{Result: "NOOP_NOT_REDEEMED"}, nil
	}
	logger.Audit(logger.LFromContext(ctx), auditActorNone, "rollback_coupon", "coupon:"+in.CouponID, "success")
	return &RollbackResp{Result: "ROLLED_BACK"}, nil
}

var errCouponIDMismatch = errors.New("coupon: coupon_id mismatch")

// auditActorNone 是「无终端用户身份通道」的审计 `user_id` 占位（L26 第三情形：**禁留空**、禁写自由文本）。
// RollbackCoupon 由 order-svc Saga 补偿链触发，gRPC metadata 仅有 `x-caller-service`（§2.5），
// 拿不到发起人 UUID，故与 ca-svc `revoke_cert`（CA4）同款取 `-`。
const auditActorNone = "-"

// --- 客户侧 / 统计 / 死信（§9.2 / OR20 ④） ---

// ListAvailable 客户可用券（全量不分页，GC23 例外）。
func (s *Service) ListAvailable(ctx context.Context, customerID string) ([]AvailableCoupon, error) {
	insts, err := s.store.ListAvailable(ctx, customerID)
	if err != nil {
		return nil, fmt.Errorf("coupon: list available: %w", err)
	}
	out := make([]AvailableCoupon, 0, len(insts))
	for _, i := range insts {
		var categoryScope []string
		_ = json.Unmarshal([]byte(derefStr(i.CategoryScope)), &categoryScope)
		var regionScope []int8
		_ = json.Unmarshal([]byte(derefStr(i.RegionScope)), &regionScope)
		out = append(out, AvailableCoupon{
			CouponID:      i.ID,
			TemplateID:    i.TemplateID,
			Name:          i.CouponName,
			DiscountRate:  i.DiscountRate,
			CategoryScope: categoryScope,
			Pattern:       i.Pattern,
			MinOrderQty:   i.MinOrderQty,
			RegionScope:   regionScope,
			ValidFrom:     i.ValidFrom,
			ValidTo:       i.ExpiresAt,
		})
	}
	return out, nil
}

// CouponStats 发放统计（按 template_id 分组）。
func (s *Service) CouponStats(ctx context.Context, q StatsQuery) (*StatsResp, error) {
	page, pageSize, err := service.NormalizePaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err // GC23：上界越界 → 400，不得穿透成 500
	}
	var templateID *string
	if q.TemplateID != "" {
		templateID = &q.TemplateID
	}
	rows, total, err := s.store.IssueStats(ctx, templateID, q.IssuedFrom, q.IssuedTo, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("coupon: issue stats: %w", err)
	}
	resp := &StatsResp{Total: total, Page: page, PageSize: pageSize, Items: make([]IssueStatItem, 0, len(rows))}
	for _, r := range rows {
		resp.Items = append(resp.Items, IssueStatItem{TemplateID: r.TemplateID, IssuedCount: r.IssuedCount, UsedCount: r.UsedCount, ExpiredCount: r.ExpiredCount})
	}
	return resp, nil
}

// ListUsages 核销记录列表。
func (s *Service) ListUsages(ctx context.Context, page, pageSize int) (*UsagesResp, error) {
	page, pageSize, err := service.NormalizePaging(page, pageSize)
	if err != nil {
		return nil, err // GC23：上界越界 → 400，不得穿透成 500
	}
	usages, total, err := s.store.ListUsages(ctx, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("coupon: list usages: %w", err)
	}
	resp := &UsagesResp{Total: total, Page: page, PageSize: pageSize, Items: make([]UsageItem, 0, len(usages))}
	for _, u := range usages {
		resp.Items = append(resp.Items, UsageItem{OrderID: u.OrderID, CustomerID: u.CustomerID, CouponAmount: u.CouponAmount, CurrencyCode: u.CurrencyCode, UsedAt: u.UsedAt})
	}
	return resp, nil
}

// ListDeadLetters 死信列表（source 恒 "consume"，OR20 ④ 归一字段）。
func (s *Service) ListDeadLetters(ctx context.Context, page, pageSize int) (*DeadLetterListResp, error) {
	page, pageSize, err := service.NormalizePaging(page, pageSize)
	if err != nil {
		return nil, err // GC23：上界越界 → 400，不得穿透成 500
	}
	rows, total, err := s.store.ListDeadLetters(ctx, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("coupon: list dead letters: %w", err)
	}
	resp := &DeadLetterListResp{Total: total, Page: page, PageSize: pageSize, Items: make([]DeadLetterItem, 0, len(rows))}
	for _, r := range rows {
		resp.Items = append(resp.Items, DeadLetterItem{
			ID: r.ID, Source: "consume", EventID: r.EventID, EventType: r.EventType,
			Topic: r.Topic, ConsumerGroup: r.ConsumerGroup, Payload: r.Payload,
			ErrorMessage: r.ErrorMessage, DeliveryAttempts: r.DeliveryAttempts,
			TraceContext: r.TraceContext, CreatedAt: r.CreatedAt, MovedAt: "",
			Replayable: true,
		})
	}
	return resp, nil
}

// ReplayDeadLetter 死信人工重放（OR20 ④ / §9.2）：以死信行 event_id 经 ClaimProcessed +
// OrderCompletedHandler 同事务重跑；claim 已存在 → 幂等空操作；提交后再发布收集的 #26。
func (s *Service) ReplayDeadLetter(ctx context.Context, operatorID, id string) error {
	row, err := s.store.GetDeadLetter(ctx, id)
	if err != nil {
		return mapStoreErr(err, "get dead letter")
	}
	var ev OrderCompletedEvent
	if err := json.Unmarshal(row.Payload, &ev); err != nil {
		return apperr.ErrInvalidParam.WithMessage("dead letter payload is not order.completed")
	}
	var notifications []IssuedNotification
	err = s.tx(ctx, func(tx *sql.Tx) error {
		first, err := s.claim.ClaimProcessed(ctx, tx, row.EventID, row.EventType)
		if err != nil {
			return err
		}
		if !first {
			return nil // 已认领：幂等空操作（OB7 口径）
		}
		ns, err := s.issueByOrderCompleted(ctx, tx, ev, operatorID)
		if err != nil {
			return err
		}
		notifications = ns
		return nil
	})
	if err != nil {
		return fmt.Errorf("coupon: replay dead letter: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), operatorID, "ops_replay", "dead_letter:"+id, "success")
	for _, n := range notifications {
		AuditIssuedNotification(ctx, n)
	}
	s.publishIssued(ctx, notifications)
	return nil
}

// --- 行为发券（PR14 ②，组件⑤ 消费闭环的编排主体） ---

// ProcessOrderCompleted 是 order.completed 行为发券的入口（组件⑤ 注入 OrderCompletedHandler）：
// 单事务内 ClaimProcessed + 模板匹配发放；返回提交后需发布的 #26 通知。
func (s *Service) ProcessOrderCompleted(ctx context.Context, ev OrderCompletedEvent, eventID, eventType string) ([]IssuedNotification, error) {
	var notifications []IssuedNotification
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if s.claim != nil {
			first, err := s.claim.ClaimProcessed(ctx, tx, eventID, eventType)
			if err != nil {
				return err
			}
			if !first {
				return nil
			}
		}
		ns, err := s.issueByOrderCompleted(ctx, tx, ev, ev.CustomerID)
		if err != nil {
			return err
		}
		notifications = ns
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, n := range notifications {
		AuditIssuedNotification(ctx, n)
	}
	s.publishIssued(ctx, notifications)
	return notifications, nil
}

// IssueByOrderCompleted 行为发放判定矩阵（PR14 ②，组件⑤ OrderCompletedHandler 与
// ReplayDeadLetter 的事务内编排主体）：enabled+trigger 模板逐客户按
// 品类 / 花色 / 最小数量（命中行 qty 合计）/ 有效期校验；载荷缺 items 或行缺字段 → error
// （GC16 重试、耗尽入消费死信，严禁降级为无视条件全量发券）。
func (s *Service) IssueByOrderCompleted(ctx context.Context, tx *sql.Tx, ev OrderCompletedEvent) ([]IssuedNotification, error) {
	return s.issueByOrderCompleted(ctx, tx, ev, ev.CustomerID)
}

func (s *Service) issueByOrderCompleted(ctx context.Context, tx *sql.Tx, ev OrderCompletedEvent, actorID string) ([]IssuedNotification, error) {
	if ev.CustomerID == "" {
		return nil, errors.New("coupon: order.completed payload missing customer_id")
	}
	if !locale.ValidRegionIDInt(int(ev.RegionID)) {
		return nil, fmt.Errorf("coupon: order.completed payload invalid region_id: %d", ev.RegionID)
	}
	if len(ev.Items) == 0 {
		return nil, errors.New("coupon: order.completed payload missing items")
	}
	for _, it := range ev.Items {
		if it.Category == "" || it.Pattern == "" || it.Qty == 0 {
			return nil, errors.New("coupon: order.completed item missing category/pattern/qty")
		}
	}
	templates, err := s.store.ListOrderTriggeredTemplates(ctx)
	if err != nil {
		return nil, err
	}
	now := s.nowTime()
	var out []IssuedNotification
	for _, t := range templates {
		if now.Before(t.ValidFrom) || now.After(t.ValidTo) {
			continue // 有效期不满足：跳过该模板（不发不适配的券，PR14 ②）
		}
		if !behaviorTargetHit(t, ev) {
			continue
		}
		hits := behaviorHitRows(ev.Items, t.CategoryScope, t.Pattern)
		if len(hits) == 0 {
			continue
		}
		if t.MinOrderQty != nil {
			var qty uint64
			for _, h := range hits {
				qty += uint64(h.Qty)
			}
			if qty < uint64(*t.MinOrderQty) {
				continue
			}
		}
		n, err := s.issueOne(ctx, tx, &t, ev.CustomerID, nil, actorID)
		if err != nil {
			return nil, err
		}
		if n != nil {
			out = append(out, *n)
		}
	}
	return out, nil
}

// behaviorTargetHit 行为模式接收人矩阵（PR14 ②）：三种 target_scope 均只发给事件客户本人，
// 不得扩成全量、区域或清单广播；all_customer 不做额外范围过滤。
func behaviorTargetHit(t model.CouponTemplate, ev OrderCompletedEvent) bool {
	switch t.TargetScope {
	case model.TargetScopeAllCustomer:
		return true
	case model.TargetScopeRegion:
		var regions []int8
		if err := json.Unmarshal([]byte(derefStr(t.RegionScope)), &regions); err != nil {
			return false
		}
		return containsInt8(regions, int8(ev.RegionID))
	case model.TargetScopeCustomers:
		var customers []string
		if err := json.Unmarshal([]byte(derefStr(t.CustomerScope)), &customers); err != nil {
			return false
		}
		return containsString(customers, ev.CustomerID)
	default:
		return false
	}
}

// behaviorHitRows 行为模式命中行判定（PR14 ② 数据源 = 载荷 items，不得回查当前商品）。
func behaviorHitRows(items []OrderCompletedItem, categoryScope *string, pattern *string) []OrderCompletedItem {
	return filterByPatternItems(filterByCategoryItems(items, categoryScope), pattern)
}

// filterByCategoryItems 按品类命中（NULL=不限、空数组=无命中，PR16 谓词）。
func filterByCategoryItems(items []OrderCompletedItem, scope *string) []OrderCompletedItem {
	if scope == nil {
		return items
	}
	var codes []string
	if err := json.Unmarshal([]byte(*scope), &codes); err != nil || len(codes) == 0 {
		return nil
	}
	set := make(map[string]bool, len(codes))
	for _, c := range codes {
		set[c] = true
	}
	var out []OrderCompletedItem
	for _, it := range items {
		if set[it.Category] {
			out = append(out, it)
		}
	}
	return out
}

func filterByPatternItems(items []OrderCompletedItem, pattern *string) []OrderCompletedItem {
	if pattern == nil {
		return items
	}
	var out []OrderCompletedItem
	for _, it := range items {
		if it.Pattern == *pattern {
			out = append(out, it)
		}
	}
	return out
}

// --- 共用小件 ---

func filterByCategory(lines []PricedCouponLine, scope *string) []PricedCouponLine {
	if scope == nil {
		return lines
	}
	var codes []string
	if err := json.Unmarshal([]byte(*scope), &codes); err != nil || len(codes) == 0 {
		return nil // 空数组 = 无命中行（PR16）
	}
	set := make(map[string]bool, len(codes))
	for _, c := range codes {
		set[c] = true
	}
	var out []PricedCouponLine
	for _, l := range lines {
		if set[l.Category] {
			out = append(out, l)
		}
	}
	return out
}

func filterByPattern(lines []PricedCouponLine, pattern *string) []PricedCouponLine {
	if pattern == nil {
		return lines
	}
	var out []PricedCouponLine
	for _, l := range lines {
		if l.Pattern == *pattern {
			out = append(out, l)
		}
	}
	return out
}

// couponAmount 按 PR20：Σ ROUND(original_price × discount_rate, 2) × qty（big.Rat，禁浮点）。
func couponAmount(hits []PricedCouponLine, rateStr string) (string, error) {
	rate := new(big.Rat)
	if _, ok := rate.SetString(rateStr); !ok {
		return "", fmt.Errorf("coupon: invalid discount rate %q", rateStr)
	}
	total := new(big.Rat)
	for _, l := range hits {
		line := round2(mulRat(l.OriginalPrice, rate))
		qty := new(big.Rat).SetInt64(int64(l.Qty))
		total.Add(total, new(big.Rat).Mul(line, qty))
	}
	return total.FloatString(2), nil
}

// round2 十进制字符串 × rat → ROUND half-up 到分的十进制字符串（GC26 口径，不转浮点）。
func round2(r *big.Rat) *big.Rat {
	hundred := big.NewRat(100, 1)
	half := big.NewRat(1, 2)
	scaled := new(big.Rat).Mul(r, hundred)
	scaled.Add(scaled, half)
	cents := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	return new(big.Rat).SetFrac(cents, big.NewInt(100))
}

func mulRat(dec string, r *big.Rat) *big.Rat {
	d := new(big.Rat)
	if _, ok := d.SetString(dec); !ok {
		return big.NewRat(0, 1)
	}
	return d.Mul(d, r)
}

func canonicalRate(s string) string {
	r := new(big.Rat)
	r.SetString(s)
	return r.FloatString(3)
}

func templatesEqual(a, b model.CouponTemplate) bool {
	return a.Name == b.Name && ratesEqual(a.DiscountRate, b.DiscountRate) &&
		derefStr(a.CategoryScope) == derefStr(b.CategoryScope) &&
		derefStr(a.Pattern) == derefStr(b.Pattern) &&
		ptrEqU32(a.MinOrderQty, b.MinOrderQty) &&
		derefStr(a.CustomerScope) == derefStr(b.CustomerScope) &&
		derefStr(a.RegionScope) == derefStr(b.RegionScope) &&
		a.ValidFrom.Equal(b.ValidFrom) && a.ValidTo.Equal(b.ValidTo) &&
		ptrEqU32(a.Quota, b.Quota) &&
		a.ScheduleType == b.ScheduleType && derefStr(a.ScheduleAt) == derefStr(b.ScheduleAt) &&
		a.TriggerType == b.TriggerType && a.TargetScope == b.TargetScope &&
		a.Enabled == b.Enabled
}

// ratesEqual 数值比较（"0.05" 与 "0.050" 同值，big.Rat 归一，防正则化口径破坏同值判定）。
func ratesEqual(a, b string) bool {
	ra, ok1 := new(big.Rat).SetString(a)
	rb, ok2 := new(big.Rat).SetString(b)
	if !ok1 || !ok2 {
		return a == b
	}
	return ra.Cmp(rb) == 0
}

func ptrEqU32(a, b *uint32) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func templateResp(t model.CouponTemplate) *TemplateResp {
	var categoryScope []string
	_ = json.Unmarshal([]byte(derefStr(t.CategoryScope)), &categoryScope)
	var customerScope []string
	_ = json.Unmarshal([]byte(derefStr(t.CustomerScope)), &customerScope)
	var regionScope []int8
	_ = json.Unmarshal([]byte(derefStr(t.RegionScope)), &regionScope)
	return &TemplateResp{
		ID: t.ID, Name: t.Name, DiscountRate: t.DiscountRate,
		CategoryScope: categoryScope, Pattern: t.Pattern, MinOrderQty: t.MinOrderQty,
		CustomerScope: customerScope, RegionScope: regionScope,
		ValidFrom: t.ValidFrom, ValidTo: t.ValidTo, Quota: t.Quota,
		ScheduleType: t.ScheduleType, ScheduleAt: t.ScheduleAt,
		TriggerType: t.TriggerType, TargetScope: t.TargetScope,
		Enabled: t.Enabled, CreatedAt: t.CreatedAt,
	}
}

func marshalStringSlice(in []string) (*string, error) {
	if in == nil {
		return nil, nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("coupon: marshal scope: %w", err)
	}
	s := string(b)
	return &s, nil
}

func marshalInt8Slice(in []int8) (*string, error) {
	if in == nil {
		return nil, nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("coupon: marshal scope: %w", err)
	}
	s := string(b)
	return &s, nil
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// runeLen 按字符计数（utf8mb4 下 VARCHAR(n) 的 n 为字符数，非字节数）。
func runeLen(s string) int { return len([]rune(s)) }

func containsInt8(list []int8, v int8) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// parseCachedRedeem 解析缓存值 "SUCCESS|redeem_id"（PR17 cache-aside）。
// 格式不符（含长度不足）一律视为**未命中** → 回落 DB 权威，不得因切片越界 panic。
func parseCachedRedeem(v string) (*RedeemResp, bool) {
	const prefix = "SUCCESS|"
	if !strings.HasPrefix(v, prefix) {
		return nil, false
	}
	return &RedeemResp{Result: "SUCCESS", RedeemID: v[len(prefix):]}, true
}

// mapStoreErr 把 store 哨兵统一映射为 apperr（业务侧唯一映射点）。
func mapStoreErr(err error, op string) error {
	if errors.Is(err, store.ErrNotFound) {
		return apperr.ErrNotFound
	}
	return fmt.Errorf("coupon: %s: %w", op, err)
}

// ctxUser 审计用户取值（handler 经 WithAuditUser 注入的 JWT 身份；L26：有 UUID 传 UUID，
// 无身份通道的纯服务间动作一律取 auditActorNone 占位，不得留空）。
func ctxUser(ctx context.Context) string {
	if v := ctx.Value(userCtxKey{}); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

type userCtxKey struct{}

// WithAuditUser 注入审计用户 ID（handler 从 JWT 取数后调用；L26 / GC46：
// PR12 券模板维护属 GC8 敏感操作，审计 `user_id` 不得留空）。
func WithAuditUser(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, userCtxKey{}, userID)
}

// CountAvailableForProduct 实现 product.CouponCounter（SV102 available_coupon_count 口径）：
// 该客户 status='unused' 且 NOW() 在快照有效期内、且按 PR16「命中行」谓词的品类 ∩ 花色
// 两维（不含最小订单数量——详情页无订单行）命中本 SPU 的实例数。
func (s *Service) CountAvailableForProduct(ctx context.Context, customerID, categoryCode, pattern string) (int, error) {
	insts, err := s.store.ListAvailable(ctx, customerID)
	if err != nil {
		return 0, fmt.Errorf("coupon: count available for product: %w", err)
	}
	n := 0
	for _, i := range insts {
		if !categoryScopeHits(i.CategoryScope, categoryCode) {
			continue
		}
		if i.Pattern != nil && *i.Pattern != pattern {
			continue
		}
		n++
	}
	return n, nil
}

// categoryScopeHits 品类命中判定（NULL=不限；空数组=无命中；PR16 谓词）。
func categoryScopeHits(scope *string, code string) bool {
	if scope == nil {
		return true
	}
	var codes []string
	if err := json.Unmarshal([]byte(*scope), &codes); err != nil || len(codes) == 0 {
		return false
	}
	for _, c := range codes {
		if c == code {
			return true
		}
	}
	return false
}
