package service

import (
	"encoding/json"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// chanSet 是通知通道集（N13 / N14 / N15）。inbox 恒在（除 #1，N22）；
// WS 与邮件互斥——WS 收窄判据是「接收方需立即行动或立即停止行动」（N23）。
type chanSet uint8

const (
	chanInbox chanSet = 1 << iota
	chanWS
	chanEmail
)

func (c chanSet) has(x chanSet) bool { return c&x != 0 }

// route 是一条事件的路由：通知编号、通道集、ref_type 取键（N12 矩阵）。
type route struct {
	Type     string
	Channels chanSet
	RefType  string
}

// routes 恰 18 项，与需求 §1.5 矩阵逐项一致（编号非连续、缺号封存不复用）。
// #1（在线询盘）为 WS 直传不经 Kafka，故不在此表；payment-events 不订阅（N41 / PAY13）；
// user-events 只消费 #31 / #32（user.name.changed / user.supplier* 不消费）。
var routes = map[string]route{
	model.EventOrderDepositPaid:                  {model.NtfDepositPaid, chanInbox, model.RefTypeOrder},
	model.EventContractSigned:                    {model.NtfContractSigned, chanInbox, model.RefTypeOrder},
	model.EventSourcingPublished:                 {model.NtfSourcingPublished, chanInbox | chanEmail, model.RefTypeSourcing},
	model.EventSourcingQuoteDeadline:             {model.NtfQuoteDeadline, chanInbox | chanWS, model.RefTypeSourcing},
	model.EventSourcingSupplierSelected:          {model.NtfSupplierSelected, chanInbox | chanWS, model.RefTypeSourcing},
	model.EventOrderProductionStarted:            {model.NtfProductionStarted, chanInbox, model.RefTypeOrder},
	model.EventOrderProgressUpdated:              {model.NtfProgressUpdated, chanInbox, model.RefTypeOrder},
	model.EventOrderQCRecorded:                   {model.NtfQCRecorded, chanInbox, model.RefTypeOrder},
	model.EventOrderBLGenerated:                  {model.NtfBLGenerated, chanInbox | chanEmail, model.RefTypeOrder},
	model.EventOrderShipped:                      {model.NtfShipped, chanInbox | chanEmail, model.RefTypeOrder},
	model.EventOrderCompleted:                    {model.NtfCompleted, chanInbox, model.RefTypeOrder},
	model.EventSourcingReviewStarted:             {model.NtfReviewStarted, chanInbox | chanWS, model.RefTypeSourcing},
	model.EventCouponExpiring:                    {model.NtfCouponExpiring, chanInbox | chanEmail, model.RefTypeCouponInstance},
	model.EventCouponIssued:                      {model.NtfCouponIssued, chanInbox | chanEmail, model.RefTypeCouponInstance},
	model.EventOrderCancelledNotified:            {model.NtfOrderCancelled, chanInbox | chanEmail, model.RefTypeOrder},
	model.EventUserSupplierRegistrationSubmitted: {model.NtfSupplierRegistrationSubmitted, chanInbox, model.RefTypeSupplier},
	model.EventUserSupplierReviewCompleted:       {model.NtfSupplierReviewCompleted, chanInbox, model.RefTypeSupplier},
	model.EventSourcingCancelled:                 {model.NtfSourcingCancelled, chanInbox | chanWS, model.RefTypeSourcing},
}

// initialEmailStatus 是 inbox 行的 email_status 初值（N32）：
// 邮件 6 条 pending、其余 none。N22 幂等命中分支据此判「已成功则不重发」。
func initialEmailStatus(r route) string {
	if r.Channels.has(chanEmail) {
		return model.EmailPending
	}
	return model.EmailNone
}

// Event 是消费端交给 service 的事件（ST10 ③：事件契约不 proto 化）。
//
// Replay 显式区分首次消费与人工重放：false 仅 Kafka 首次消费，true 仅 OR20 ④ 重放。
// N20 的过期附件降级只在 Replay=true 时允许——禁止借 Topic / Group 空值猜测。
// 链路 ctx 由消费端先经 outbox.ContextFromTraceHeaders 恢复再传入，service 不感知消息头。
type Event struct {
	ID      string
	Type    string
	Topic   string
	Group   string
	Payload json.RawMessage
	Replay  bool
}

// commonPayload 是 18 条通知的公共载荷契约（§2.2 ①②③④）。
//
// 关联实体 ID 按事件取一；sourcing 五条一律 sourcing_id（不用 order_id 回链）。
// #25 / #26 的 coupon_name / discount_rate / valid_to 为专属展示字段，直接渲染、
// 不反查 product-svc（N18 / N43）。#16 的 bl_download_url 是 24h 预签名 URL——
// **不入任何日志、审计字段与错误文本**（N19），故载荷解析失败的 error / WARN
// 只记 event_id / event_type 与错误类别，不携 payload 原文。
type commonPayload struct {
	EventID          string   `json:"event_id"`
	TargetUserIDs    []string `json:"target_user_ids"`
	TargetRoles      []string `json:"target_roles"`
	OrderID          string   `json:"order_id"`
	SourcingID       string   `json:"sourcing_id"`
	SupplierID       string   `json:"supplier_id"`
	CouponInstanceID string   `json:"coupon_instance_id"`
	BLDownloadURL    string   `json:"bl_download_url"`
	URLExpiresAt     string   `json:"url_expires_at"`
	CouponName       string   `json:"coupon_name"`
	DiscountRate     string   `json:"discount_rate"`
	ValidTo          string   `json:"valid_to"`
	Result           string   `json:"result"`
	ReworkReason     string   `json:"rework_reason"`
	Email            string   `json:"email"`
	Name             string   `json:"name"`
}

// resolveRef 按 ref_type 取关联实体 ID（N32）；空值 → nil（inbox 行 ref_id 为 NULL）。
func resolveRef(p commonPayload, refType string) *string {
	var id string
	switch refType {
	case model.RefTypeOrder:
		id = p.OrderID
	case model.RefTypeSourcing:
		id = p.SourcingID
	case model.RefTypeSupplier:
		id = p.SupplierID
	case model.RefTypeCouponInstance:
		id = p.CouponInstanceID
	}
	if id == "" {
		return nil
	}
	return &id
}
