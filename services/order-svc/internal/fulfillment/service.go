// Package fulfillment 是履约业务编排（生产 / 进度 / 质检 / 出运 / 提单，FF1–FF8）。
// 复用 order.Deps 显式注入（GC25 编排在 service；不引入 DI 框架）。
package fulfillment

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Service 履约服务。
type Service struct {
	deps order.Deps
}

// NewService 构造履约服务。
func NewService(d order.Deps) *Service { return &Service{deps: d} }

// emit 事件插入单点（Deps.InsertEvent 缺省回退 event.InsertTx）。
func (s *Service) emit(ctx context.Context, tx *sql.Tx, orderID, pascalType string, payload any) error {
	if s.deps.InsertEvent != nil {
		return s.deps.InsertEvent(ctx, tx, orderID, pascalType, payload)
	}
	return event.InsertTx(ctx, tx, orderID, pascalType, payload)
}

// ProgressInput FF2 进度入参（stage_name ≤64 / percent 0–100 / remark ≤512）。
type ProgressInput struct {
	StageName string
	Percent   int
	Remark    *string
}

// QCInput FF5 质检入参（failed 必填 rework_reason；report_object_keys 非空）。
type QCInput struct {
	Result           string
	ReworkReason     *string
	ReportObjectKeys []string
}

// ShipmentInput FF7 订舱入参（四项必填）。
type ShipmentInput struct {
	VesselName  string
	VoyageNo    string
	ContainerNo string
	Etd         time.Time
	Remark      *string
}

// ShipmentView 订舱响应（七字段，bl_object_key 恒 null，FF7）。
type ShipmentView struct {
	OrderID     string    `json:"order_id"`
	Status      string    `json:"status"`
	VesselName  string    `json:"vessel_name"`
	VoyageNo    string    `json:"voyage_no"`
	ContainerNo string    `json:"container_no"`
	Etd         time.Time `json:"etd"`
	BlObjectKey *string   `json:"bl_object_key"`
}

// BLView 提单响应（FF8）。
type BLView struct {
	OrderID     string `json:"order_id"`
	Status      string `json:"status"`
	BlObjectKey string `json:"bl_object_key"`
}

const (
	maxImageBytes = 10 * 1024 * 1024
	maxPDFBytes   = 20 * 1024 * 1024
	blTTL         = 24 * time.Hour // #16 邮件附件唯一 24h 例外（GC29 / FF8）
)

// AssignInspector OR15 指派 / 改派（A/SA 门禁在 handler；前置 CONFIRMED 至
// IN_PRODUCTION（含两端）且未取消；只校验 role 显式不校验 status；同值幂等无审计；改派覆盖 + 审计）。
func (s *Service) AssignInspector(ctx context.Context, orderID string, actor model.Actor, inspectorID string) (*model.OrderDetail, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if !canAssign(o.Status) || o.CancelRequestedAt != nil {
		return nil, apperr.ErrFailedPrecondition
	}
	if o.InspectorID != nil && *o.InspectorID == inspectorID {
		return s.deps.Store.GetOrderDetail(ctx, orderID) // 同值幂等，不写审计不发事件
	}
	resp, err := s.deps.Users.GetUser(ctx, &userv1.GetUserRequest{UserId: inspectorID})
	if err != nil {
		return nil, err // NotFound → 404，其余按 E7（适配器已映射）
	}
	if resp.GetUser().GetRole() != jwtx.RoleInspector {
		return nil, apperr.ErrInvalidParam // 错角色：不写字段、不写审计
	}
	old := ""
	if o.InspectorID != nil {
		old = *o.InspectorID
	}
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := s.deps.Store.AssignInspectorTx(ctx, tx, orderID, o.Version, inspectorID)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	logger.AuditWithFields(logger.LFromContext(ctx), actor.UserID, order.ActionOrderStaffAssigned, "order:"+o.OrderNo, order.ResultSuccess,
		zap.String("old_inspector_id", old), zap.String("new_inspector_id", inspectorID))
	return s.deps.Store.GetOrderDetail(ctx, orderID)
}

// canAssign OR15 指派窗口：CONFIRMED 起至 IN_PRODUCTION 止（含两端）。
// 前界 CONFIRMED——订单已确认即可预先指派，保证 FF1 确认生产开始前 inspector_id 已就位；
// PENDING 未确认、CANCELLED 已取消，均不可指派。后界 IN_PRODUCTION——监造职责区间是
// 「生产开始 → 质检提交」，QC_PASSED 及之后职责已完成，改派会让 FF2 / FF4 / FF5 的归属
// 判定与已归档的进度 / 质检记录作者脱节。状态集与 AssignInspectorTx 的 SQL 谓词同源。
func canAssign(st model.Status) bool {
	switch st {
	case model.StatusConfirmed, model.StatusSourcing, model.StatusSourcingReview, model.StatusSupplierSelected, model.StatusInProduction:
		return true
	default:
		return false
	}
}

// StartProduction FF1 确认生产开始（当前 inspector 本人；未指派 409；#11）。
func (s *Service) StartProduction(ctx context.Context, orderID string, actor model.Actor) (*model.OrderDetail, error) {
	o, err := s.inspectorOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if o.Status != model.StatusSupplierSelected {
		return nil, apperr.ErrFailedPrecondition
	}
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := s.deps.Store.AdvanceOrderTx(ctx, tx, orderID, model.StatusSupplierSelected, o.Version, "production_at")
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		return s.emit(ctx, tx, orderID, event.TypeOrderProductionStarted, model.OrderProductionStartedEvent{
			OrderID: orderID, TargetUserIDs: model.ProductionTargets(o),
		})
	})
	if err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), actor.UserID, order.ActionStartProduction, "order:"+o.OrderNo, order.ResultSuccess)
	return s.deps.Store.GetOrderDetail(ctx, orderID)
}

// AddProgress FF2 进度追加（天然非幂等，每次一行 + 一条 #12）。
func (s *Service) AddProgress(ctx context.Context, orderID string, actor model.Actor, in ProgressInput) (*model.OrderDetail, error) {
	o, err := s.inspectorOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if o.Status != model.StatusInProduction {
		return nil, apperr.ErrFailedPrecondition
	}
	if in.StageName == "" || utf8.RuneCountInString(in.StageName) > 64 || in.Percent < 0 || in.Percent > 100 {
		return nil, apperr.ErrInvalidParam
	}
	if in.Remark != nil && utf8.RuneCountInString(*in.Remark) > 512 {
		return nil, apperr.ErrInvalidParam
	}
	now := s.deps.Clock.Now()
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.deps.Store.GetOrderTx(ctx, tx, orderID, true)
		if err != nil {
			return err
		}
		if cur == nil || cur.Status != model.StatusInProduction || cur.CancelRequestedAt != nil {
			return apperr.ErrFailedPrecondition
		}
		if cur.InspectorID == nil {
			return apperr.ErrFailedPrecondition
		}
		if *cur.InspectorID != actor.UserID {
			return apperr.ErrForbidden
		}
		ok, err := s.deps.Store.TouchOrderTx(ctx, tx, orderID, cur.Status, cur.Version)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		if err := s.deps.Store.InsertProgressTx(ctx, tx, model.FulfillmentProgress{
			ID: uuid.NewString(), OrderID: orderID, StageName: in.StageName,
			Percent: in.Percent, Remark: in.Remark, CreatedAt: now,
		}); err != nil {
			return err
		}
		if targets := order.SalesTargetsOrWarn(ctx, cur); len(targets) > 0 {
			return s.emit(ctx, tx, orderID, event.TypeOrderProgressUpdated, model.OrderProgressUpdatedEvent{
				OrderID: orderID, TargetUserIDs: targets,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.deps.Store.GetOrderDetail(ctx, orderID)
}

// RecordQC FF5 / FF6 质检录入（指纹判重：result + 归一化 reason + 归一化键集合；
// 同指纹幂等 / 同键异结论 409 / 新集合追加 + #13；passed 才推进 QC_PASSED）。
func (s *Service) RecordQC(ctx context.Context, orderID string, actor model.Actor, in QCInput) (*model.OrderDetail, error) {
	o, err := s.inspectorOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if err := validateQCInput(o, in); err != nil {
		return nil, err
	}
	in.ReportObjectKeys = normalizedKeySet(in.ReportObjectKeys)
	// 逐 key 回流复核（注册行是 purpose 与归属唯一依据；HeadObject 核 MIME/大小）。
	if err := s.verifyReportKeys(ctx, o, in.ReportObjectKeys, actor.UserID); err != nil {
		return nil, err
	}
	now := s.deps.Clock.Now()
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.deps.Store.GetOrderTx(ctx, tx, orderID, true) // 先锁订单行再重读最新一条
		if err != nil {
			return err
		}
		if cur == nil || (cur.Status != model.StatusInProduction && cur.Status != model.StatusQcPassed) || cur.CancelRequestedAt != nil {
			return apperr.ErrFailedPrecondition
		}
		if cur.InspectorID == nil {
			return apperr.ErrFailedPrecondition
		}
		if *cur.InspectorID != actor.UserID {
			return apperr.ErrForbidden
		}
		latest, err := s.deps.Store.GetLatestQCReportTx(ctx, tx, orderID)
		if err != nil {
			return err
		}
		if latest != nil && sameKeySet(latest.ReportObjectKeys, in.ReportObjectKeys) {
			if latest.Result == in.Result && normReason(latest.ReworkReason) == normReason(in.ReworkReason) {
				return nil // 同指纹幂等：不新增、不发 #13、不重复推进
			}
			return apperr.ErrFailedPrecondition // 同键异结论 409
		}
		if cur.Status != model.StatusInProduction {
			return apperr.ErrFailedPrecondition
		}
		if err := s.deps.Store.InsertQCReportTx(ctx, tx, model.QCReport{
			ID: uuid.NewString(), OrderID: orderID, Result: in.Result,
			ReworkReason: in.ReworkReason, ReportObjectKeys: in.ReportObjectKeys, CreatedAt: now,
		}); err != nil {
			return err
		}
		reason := ""
		if in.ReworkReason != nil {
			reason = *in.ReworkReason
		}
		if targets := order.SalesTargetsOrWarn(ctx, cur); len(targets) > 0 {
			if err := s.emit(ctx, tx, orderID, event.TypeOrderQcRecorded, model.OrderQcRecordedEvent{
				OrderID: orderID, TargetUserIDs: targets, Result: in.Result, ReworkReason: reason,
			}); err != nil {
				return err
			}
		}
		if in.Result == "passed" {
			ok, err := s.deps.Store.AdvanceOrderTx(ctx, tx, orderID, model.StatusInProduction, cur.Version, "qc_passed_at")
			if err != nil {
				return err
			}
			if !ok {
				return apperr.ErrFailedPrecondition
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), actor.UserID, order.ActionRecordQC, "order:"+o.OrderNo, in.Result)
	return s.deps.Store.GetOrderDetail(ctx, orderID)
}

func validateQCInput(o *model.Order, in QCInput) error {
	if o.CancelRequestedAt != nil {
		return apperr.ErrFailedPrecondition
	}
	if o.Status != model.StatusInProduction && (o.Status != model.StatusQcPassed || in.Result != "passed") {
		return apperr.ErrFailedPrecondition
	}
	if in.Result != "passed" && in.Result != "failed" {
		return apperr.ErrInvalidParam
	}
	if in.Result == "failed" && (in.ReworkReason == nil || strings.TrimSpace(*in.ReworkReason) == "" || utf8.RuneCountInString(*in.ReworkReason) > 512) {
		return apperr.ErrInvalidParam
	}
	if len(in.ReportObjectKeys) == 0 {
		return apperr.ErrInvalidParam
	}
	return nil
}

func (s *Service) verifyReportKeys(ctx context.Context, o *model.Order, keys []string, actorID string) error {
	for _, key := range keys {
		if err := s.verifyReportKey(ctx, o, key, actorID); err != nil {
			return err
		}
	}
	return nil
}

// verifyReportKey 单键回流复核（FF4 / GC39）：登记缺失 / 非本单 / 已判定失败 → 404；
// **用途不符 → 403**（§9.3 presign 行「用途 / 角色不符仍按下载行规则 403」、download 行
// 「404 仅用于登记行缺失、非本订单或未通过复核」）；未判定 → HeadObject 核 MIME/大小，
// 不合规 DeleteObject + 失败判定。
func (s *Service) verifyReportKey(ctx context.Context, o *model.Order, key, actorID string) error {
	m, err := s.deps.Store.GetMedia(ctx, key)
	if err != nil {
		return err
	}
	if m == nil || m.OrderID != o.ID {
		return apperr.ErrNotFound
	}
	if m.Purpose != model.MediaPurposeQCReport {
		return apperr.ErrForbidden
	}
	if m.CleanupClaimedAt != nil {
		return apperr.ErrFailedPrecondition.WithMessage("media upload expired")
	}
	if m.Usable {
		return nil // 已复核通过（重复提交幂等）
	}
	if m.JudgedAt != nil {
		return apperr.ErrNotFound // 已判定失败，不得进入展示
	}
	size, mime, err := s.deps.Media.HeadObject(ctx, "order-media", key)
	if err != nil {
		if client.IsObjectNotFound(err) {
			if _, err := s.judgeMedia(ctx, m, false, actorID); err != nil {
				return err
			}
			return apperr.ErrNotFound
		}
		return apperr.ErrServiceUnavailable // 基础设施错误不烧掉首次判定
	}
	if !qcMIMEAllowed(mime) || size > mimeLimit(mime) {
		if delErr := s.deps.Media.DeleteObject(ctx, "order-media", key); delErr != nil {
			logger.LFromContext(ctx).Warn("fulfillment: delete non-compliant object failed", zap.Error(delErr))
		}
		if _, err := s.judgeMedia(ctx, m, false, actorID); err != nil {
			return err
		}
		if s.deps.Metrics != nil {
			s.deps.Metrics.IncUploadRejected(rejectReason(mime, size))
		}
		return apperr.ErrInvalidParam
	}
	_, err = s.judgeMedia(ctx, m, true, actorID)
	return err
}

func qcMIMEAllowed(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/webp", "application/pdf":
		return true
	default:
		return false
	}
}

func mimeLimit(mime string) int64 {
	if mime == "application/pdf" {
		return maxPDFBytes
	}
	return maxImageBytes
}

func rejectReason(mime string, size int64) string {
	if !qcMIMEAllowed(mime) {
		return order.RejectMIMEMismatch
	}
	return order.RejectSizeExceeded
}

// judgeMedia 首次判定写库 + GC29a DECR（键归属取登记行 uploaded_by，非提交人）。
// CAS 未命中后重读：并发同结论可继续后续幂等判重，但不重复 DECR。
func (s *Service) judgeMedia(ctx context.Context, m *model.OrderMedia, usable bool, actorID string) (bool, error) {
	var first bool
	err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		first, err = s.deps.Store.JudgeMediaTx(ctx, tx, m.ObjectKey, usable, s.deps.Clock.Now())
		return err
	})
	if err != nil {
		logger.LFromContext(ctx).Warn("fulfillment: judge media failed", zap.Error(err))
		return false, err
	}
	if !first {
		current, err := s.deps.Store.GetMedia(ctx, m.ObjectKey)
		if err != nil {
			return false, err
		}
		if current == nil {
			return false, apperr.ErrNotFound
		}
		if current.CleanupClaimedAt != nil {
			return false, apperr.ErrFailedPrecondition.WithMessage("media upload expired")
		}
		if current.JudgedAt == nil || current.Usable != usable {
			return false, apperr.ErrFailedPrecondition
		}
		return false, nil
	}
	if s.deps.UploadCounter != nil {
		s.deps.UploadCounter.DecrPending(ctx, m.UploadedBy)
	}
	result := order.ResultRejected
	if usable {
		result = order.ResultPassed
	}
	logger.Audit(logger.LFromContext(ctx), actorID, order.ActionMediaUpload, "media:"+m.ObjectKey, result)
	return true, nil
}

func normReason(r *string) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(*r)
}

func normalizedKeySet(keys []string) []string {
	set := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		set[key] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func sameKeySet(a, b []string) bool {
	as := normalizedKeySet(a)
	bs := normalizedKeySet(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

// inspectorOrder 当前 inspector 本人校验（FF1 / FF2 / FF5 对称；未指派 409）。
func (s *Service) inspectorOrder(ctx context.Context, orderID string, actor model.Actor) (*model.Order, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if o.InspectorID == nil {
		return nil, apperr.ErrFailedPrecondition
	}
	if *o.InspectorID != actor.UserID {
		return nil, apperr.ErrForbidden
	}
	return o, nil
}

// salesOrder 快照 sales 本人校验（FF7 / FF8；A/SA 豁免）。
func (s *Service) salesOrder(ctx context.Context, orderID string, actor model.Actor) (*model.Order, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if actor.Role == jwtx.RoleAdmin || actor.Role == jwtx.RoleSeniorAdmin {
		return o, nil
	}
	if o.SalesID == nil || *o.SalesID != actor.UserID {
		return nil, apperr.ErrForbidden
	}
	return o, nil
}

// BookShipment FF7 订舱（同内容重放 200 / 异内容 409 / SHIPPED 固定 409）。
func (s *Service) BookShipment(ctx context.Context, orderID string, actor model.Actor, in ShipmentInput) (*ShipmentView, error) {
	// Etd 按毫秒舍入归一（与 shipping.etd DATETIME(3) 落库舍入一致），
	// 保证亚毫秒入参的同内容重放可比（GR102）。
	in.Etd = in.Etd.Round(time.Millisecond)
	o, err := s.salesOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if o.Status == model.StatusShipped {
		return nil, apperr.ErrFailedPrecondition.WithMessage("order already shipped")
	}
	if model.IsTerminal(o.Status) {
		return nil, apperr.ErrFailedPrecondition
	}
	if o.Status != model.StatusQcPassed {
		return nil, apperr.ErrFailedPrecondition
	}
	if in.VesselName == "" || utf8.RuneCountInString(in.VesselName) > 128 ||
		in.VoyageNo == "" || utf8.RuneCountInString(in.VoyageNo) > 64 ||
		in.ContainerNo == "" || utf8.RuneCountInString(in.ContainerNo) > 64 || in.Etd.IsZero() {
		return nil, apperr.ErrInvalidParam
	}
	if in.Remark != nil && utf8.RuneCountInString(*in.Remark) > 512 {
		return nil, apperr.ErrInvalidParam
	}
	var view *ShipmentView
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.deps.Store.GetOrderTx(ctx, tx, orderID, true)
		if err != nil {
			return err
		}
		if cur == nil || cur.Status != model.StatusQcPassed || cur.CancelRequestedAt != nil {
			return apperr.ErrFailedPrecondition
		}
		if actor.Role != jwtx.RoleAdmin && actor.Role != jwtx.RoleSeniorAdmin &&
			(cur.SalesID == nil || *cur.SalesID != actor.UserID) {
			return apperr.ErrForbidden
		}
		existing, err := s.deps.Store.GetShippingTx(ctx, tx, orderID)
		if err != nil {
			return err
		}
		if existing != nil {
			sameRemark := (existing.Remark == nil) == (in.Remark == nil) &&
				(existing.Remark == nil || *existing.Remark == *in.Remark)
			if existing.VesselName == in.VesselName && existing.VoyageNo == in.VoyageNo &&
				existing.ContainerNo == in.ContainerNo && existing.Etd.Equal(in.Etd) && sameRemark {
				view = shipmentView(cur, existing) // 同内容重放 200
				return nil
			}
			return apperr.ErrFailedPrecondition // 异内容不得覆盖
		}
		row := model.Shipping{
			OrderID: orderID, VesselName: in.VesselName, VoyageNo: in.VoyageNo,
			ContainerNo: in.ContainerNo, Etd: in.Etd, Remark: in.Remark, CreatedAt: s.deps.Clock.Now(),
		}
		if err := s.deps.Store.InsertShippingTx(ctx, tx, row); err != nil {
			if errors.Is(err, store.ErrDuplicateShipping) {
				return apperr.ErrFailedPrecondition // 并发订舱：重读比对由重试承担
			}
			return err
		}
		ok, err := s.deps.Store.TouchOrderTx(ctx, tx, orderID, cur.Status, cur.Version)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		view = shipmentView(cur, &row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), actor.UserID, order.ActionRecordShipping, "order:"+o.OrderNo, order.ResultSuccess)
	return view, nil
}

func shipmentView(o *model.Order, sh *model.Shipping) *ShipmentView {
	return &ShipmentView{
		OrderID: o.ID, Status: string(o.Status), VesselName: sh.VesselName,
		VoyageNo: sh.VoyageNo, ContainerNo: sh.ContainerNo, Etd: sh.Etd, BlObjectKey: sh.BlObjectKey,
	}
}

// SubmitBL FF8 提单落库（复核成功才同事务 shipping+media+CAS SHIPPED+#16/#17；
// 两条独立 outbox 行投递无原子性；#16 URL 用 public endpoint 签 24h）。
func (s *Service) SubmitBL(ctx context.Context, orderID string, actor model.Actor, objectKey string) (*BLView, error) {
	o, err := s.salesOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if o.CancelRequestedAt != nil {
		return nil, apperr.ErrFailedPrecondition
	}
	if o.Status == model.StatusShipped {
		return nil, apperr.ErrFailedPrecondition.WithMessage("order already shipped")
	}
	if model.IsTerminal(o.Status) {
		return nil, apperr.ErrFailedPrecondition
	}
	if o.Status != model.StatusQcPassed {
		return nil, apperr.ErrFailedPrecondition
	}
	if err := s.verifyBLKey(ctx, orderID, objectKey, actor.UserID); err != nil {
		return nil, err
	}
	// #16 预签名 GET 24h（本地签名计算，无网络调用，可入事务）。
	url, expiresAt, err := s.deps.Media.PresignGet(ctx, "order-media", objectKey, blTTL)
	if err != nil {
		return nil, err
	}
	if err := s.commitBL(ctx, orderID, objectKey, url, expiresAt); err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), actor.UserID, order.ActionRecordShipping, "order:"+o.OrderNo, order.ResultSuccess)
	return &BLView{OrderID: orderID, Status: string(model.StatusShipped), BlObjectKey: objectKey}, nil
}

// verifyBLKey 提单键回流复核（FF8）：登记行 purpose 与归属校验；未判定 → HeadObject
// 核 MIME / 大小，不合规 DeleteObject + 失败判定。已复核通过则直接返回。
func (s *Service) verifyBLKey(ctx context.Context, orderID, objectKey, actorID string) error {
	m, err := s.deps.Store.GetMedia(ctx, objectKey)
	if err != nil {
		return err
	}
	if m == nil || m.OrderID != orderID {
		return apperr.ErrNotFound
	}
	// 用途不符 → 403（§9.3 presign 行「用途 / 角色不符仍按下载行规则 403」）；
	// 404 只用于登记行缺失 / 非本订单 / 未通过复核。
	if m.Purpose != model.MediaPurposeBL {
		return apperr.ErrForbidden
	}
	if m.CleanupClaimedAt != nil {
		return apperr.ErrFailedPrecondition.WithMessage("media upload expired")
	}
	if m.Usable {
		return nil
	}
	if m.JudgedAt != nil {
		return apperr.ErrNotFound
	}
	size, mime, err := s.deps.Media.HeadObject(ctx, "order-media", objectKey)
	if err != nil {
		if client.IsObjectNotFound(err) {
			if _, err := s.judgeMedia(ctx, m, false, actorID); err != nil {
				return err
			}
			return apperr.ErrNotFound
		}
		return apperr.ErrServiceUnavailable
	}
	if mime != "application/pdf" || size > maxPDFBytes {
		if delErr := s.deps.Media.DeleteObject(ctx, "order-media", objectKey); delErr != nil {
			logger.LFromContext(ctx).Warn("fulfillment: delete non-compliant bl failed", zap.Error(delErr))
		}
		if _, err := s.judgeMedia(ctx, m, false, actorID); err != nil {
			return err
		}
		if s.deps.Metrics != nil {
			s.deps.Metrics.IncUploadRejected(rejectReason(mime, size))
		}
		return apperr.ErrInvalidParam
	}
	_, err = s.judgeMedia(ctx, m, true, actorID)
	return err
}

// commitBL 提单落库单事务（FF8）：锁行复核 QC_PASSED 且无取消声明 → shipping.bl_object_key
// → CAS SHIPPED → #16 / #17 两条独立 outbox 行。
func (s *Service) commitBL(ctx context.Context, orderID, objectKey, url string, expiresAt time.Time) error {
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.deps.Store.GetOrderTx(ctx, tx, orderID, true)
		if err != nil {
			return err
		}
		if cur == nil || cur.Status != model.StatusQcPassed || cur.CancelRequestedAt != nil {
			return apperr.ErrFailedPrecondition
		}
		shipping, err := s.deps.Store.GetShippingTx(ctx, tx, orderID)
		if err != nil {
			return err
		}
		if shipping == nil {
			return apperr.ErrFailedPrecondition
		}
		if err := s.deps.Store.UpdateShippingBLTx(ctx, tx, orderID, objectKey); err != nil {
			return err
		}
		ok, err := s.deps.Store.AdvanceOrderTx(ctx, tx, orderID, model.StatusQcPassed, cur.Version, "shipped_at")
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		if err := s.emit(ctx, tx, orderID, event.TypeOrderBlGenerated, model.OrderBlGeneratedEvent{
			OrderID: orderID, TargetUserIDs: []string{cur.CustomerID},
			BlObjectKey: objectKey, BlDownloadURL: url, URLExpiresAt: expiresAt,
		}); err != nil {
			return err
		}
		return s.emit(ctx, tx, orderID, event.TypeOrderShipped, model.OrderShippedEvent{
			OrderID: orderID, TargetUserIDs: model.ShippedTargets(cur),
		})
	})
}
