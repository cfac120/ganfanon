package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
	"unicode"
	"unicode/utf8"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// 入站校验的包级预编译正则（N30 / N28）——热路径不得每次编译。
var (
	// reClientMsgID：1–64 字符 [A-Za-z0-9._-]（N28）。
	reClientMsgID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// reUUID：36 字符 UUID 形态（N30 ③ product_id）。
	reUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// reDecimal：GC26 十进制字符串形态——整数位 1–10、**无多余前导零**、小数位 ≤2，
	// 不接受符号 / 指数 / 裸小数点（"0" 与 "0.xx" 合法，"00"、"007.5" 非法）。
	reDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,2})?$`)
)

func invalidParam(msg string) error { return apperr.ErrInvalidParam.WithMessage(msg) }

// validateInbound 执行 N30 入站校验（上限的唯一登记处），返回可直接落库的 payload。
//
// 不启用 UseNumber：整数量以 float64 承载，出站 json.Marshal 还原整数形态。
// 字符白名单取 unicode.IsGraphic 而非 ASCII 正向枚举——后者覆盖不了 product-svc
// 下发的中文品名、引号与 × 等符号。换行仅 text 允许。
func validateInbound(in InboundMessage) (any, error) {
	if !reClientMsgID.MatchString(in.ClientMsgID) {
		return nil, invalidParam("client_msg_id must be 1-64 characters of [A-Za-z0-9._-]")
	}
	switch in.Kind {
	case model.KindText:
		var text string
		if err := json.Unmarshal(in.Payload, &text); err != nil {
			return nil, invalidParam("text payload must be a JSON string")
		}
		if !validGraphic(text, model.MaxTextRunes, true) {
			return nil, invalidParam("text must be 1-2000 graphic characters")
		}
		return text, nil
	case model.KindProductList:
		var m map[string]any
		if err := json.Unmarshal(in.Payload, &m); err != nil {
			return nil, invalidParam("product_list payload must be a JSON object")
		}
		if err := validateProductList(m); err != nil {
			return nil, err
		}
		return m, nil
	default:
		return nil, invalidParam("kind must be text or product_list")
	}
}

// validGraphic 校验长度（按字符非字节）+ 合法 UTF-8 + 每字符 unicode.IsGraphic。
func validGraphic(s string, max int, allowNewline bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	r := []rune(s)
	if len(r) < 1 || len(r) > max {
		return false
	}
	for _, c := range r {
		if c == '\n' && allowNewline {
			continue
		}
		if !unicode.IsGraphic(c) {
			return false
		}
	}
	return true
}

// validateProductList 校验选品清单卡片（N30 ③）。纯展示数据：不采信价格、
// 不校验 product_id 存在性、不创建任何业务对象、不经 Kafka / order-svc。
func validateProductList(m map[string]any) error {
	items, ok := m["items"].([]any)
	if !ok || len(items) < 1 || len(items) > model.MaxProductItems {
		return invalidParam("items must contain 1-100 entries")
	}
	for _, it := range items {
		item, ok := it.(map[string]any)
		if !ok {
			return invalidParam("each item must be an object")
		}
		if err := validateProductItem(item); err != nil {
			return err
		}
	}
	if total, _ := m["total"].(string); !reDecimal.MatchString(total) {
		return invalidParam("total must be a decimal string (<=10 integer digits, <=2 decimals)")
	}
	if cur, _ := m["currency_code"].(string); cur != "USD" {
		return invalidParam("currency_code must be USD")
	}
	sentAt, _ := m["sent_at"].(string)
	if _, err := time.Parse(time.RFC3339, sentAt); err != nil {
		return invalidParam("sent_at must be RFC 3339")
	}
	return nil
}

func validateProductItem(item map[string]any) error {
	if pid, _ := item["product_id"].(string); !reUUID.MatchString(pid) {
		return invalidParam("product_id must be a 36-character UUID")
	}
	// name / spec 各自独立执行 1–255，禁止只校 name。
	if name, _ := item["name"].(string); !validGraphic(name, model.MaxNameRunes, false) {
		return invalidParam("name must be 1-255 graphic characters")
	}
	if spec, _ := item["spec"].(string); !validGraphic(spec, model.MaxSpecRunes, false) {
		return invalidParam("spec must be 1-255 graphic characters")
	}
	qty, ok := item["qty"].(float64)
	if !ok || qty != math.Trunc(qty) || qty < 1 || qty > model.MaxQty {
		return invalidParam("qty must be an integer between 1 and 1000000")
	}
	if price, _ := item["snapshot_price"].(string); !reDecimal.MatchString(price) {
		return invalidParam("snapshot_price must be a decimal string (<=10 integer digits, <=2 decimals)")
	}
	return nil
}

// messageSummary 生成会话摘要（N43：≤120 字符，原样下发不做服务端出库过滤）。
func messageSummary(kind string, payload any) *string {
	switch kind {
	case model.KindText:
		text, ok := payload.(string)
		if !ok || text == "" {
			return nil
		}
		v := truncateRunes(text, model.MaxSummaryRunes)
		return &v
	case model.KindProductList:
		n := 0
		if m, ok := payload.(map[string]any); ok {
			if items, ok := m["items"].([]any); ok {
				n = len(items)
			}
		}
		v := truncateRunes(fmt.Sprintf("Product list (%d items)", n), model.MaxSummaryRunes)
		return &v
	default:
		return nil
	}
}

// isParticipant 是 GC8 归属校验：会话历史 / 位点上报 / 补投 / 发消息一律校验参与者。
func isParticipant(conv *model.Conversation, userID string) bool {
	for _, p := range conv.Participants {
		if p.UserID == userID {
			return true
		}
	}
	return false
}

// HandleSend 处理 send_message 帧（N26–N31 / N42）。
// 顺序固定：入站校验 → 会话定位（客户省略即惰性创建）→ N28 先查后取号 →
// 取号 → 落库 → 缓存（失败仅 WARN）→ 广播（先落库再推送，N31）。
func (s *service) HandleSend(ctx context.Context, c ConnIdentity, in InboundMessage) (SendAck, error) {
	payload, err := validateInbound(in)
	if err != nil {
		return SendAck{}, err
	}
	conv, err := s.locateConversation(ctx, c, in.ConversationID)
	if err != nil {
		return SendAck{}, err
	}
	ack := SendAck{ClientMsgID: in.ClientMsgID, ConversationID: conv.ID}

	// N28：取号前先按 client_msg_id 查既有消息，命中即以既有 seq 回执（不取号、不落库、不广播）。
	existing, err := s.store.FindMessageByClientMsgID(ctx, conv.ID, in.ClientMsgID)
	if err == nil {
		ack.Seq = existing.Seq
		return ack, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return SendAck{}, err
	}

	seq, err := s.store.NextSeq(ctx, conv.ID)
	if err != nil {
		return SendAck{}, err
	}
	sentAt := s.now().UTC().Truncate(time.Millisecond)
	dup, err := s.store.InsertMessage(ctx, &model.Message{
		ConversationID: conv.ID, Seq: seq, Kind: in.Kind, Payload: payload,
		ClientMsgID: in.ClientMsgID, SenderID: c.UserID, SentAt: sentAt,
	})
	if err != nil {
		return SendAck{}, err
	}
	if dup {
		// 并发重发撞唯一索引：回已入库的 seq，被占用的 seq 成为永久空洞（N27 / N28）；
		// 不得用未入库的竞争 payload 更新会话缓存、不广播。
		existing, err := s.store.FindMessageByClientMsgID(ctx, conv.ID, in.ClientMsgID)
		if err != nil {
			return SendAck{}, err
		}
		ack.Seq = existing.Seq
		return ack, nil
	}
	ack.Seq = seq

	if err := s.store.TouchConversation(ctx, store.ConversationTouch{
		ConvID: conv.ID, Summary: messageSummary(in.Kind, payload), At: sentAt, SenderID: c.UserID, Seq: seq,
	}); err != nil {
		logger.LFromContext(ctx).Warn("chat: touch conversation cache failed, seq becomes a permanent gap",
			zap.String("conversation_id", conv.ID), zap.Uint64("seq", seq), zap.Error(err))
	}

	targets := []string{conv.Participants[0].UserID, conv.Participants[1].UserID}
	frame := OutboundFrame{FrameType: FrameChatMessage, Payload: OutboundMessage{
		ConversationID: conv.ID, Seq: seq, Kind: in.Kind, Payload: payload,
		ClientMsgID: in.ClientMsgID, SenderID: c.UserID, SentAt: sentAt,
	}}
	if err := s.pusher.Push(targets, frame); err != nil {
		// 推送失败不影响可达性：对方重连时经 N24 补投取得（N31）。
		logger.LFromContext(ctx).Warn("chat: broadcast failed",
			zap.String("conversation_id", conv.ID), zap.Uint64("seq", seq), zap.Error(err))
	}
	return ack, nil
}

// locateConversation 定位会话并做归属校验（N42 / GC8）。
// 客户省略 conversation_id 即本人唯一会话（不存在则本帧创建，建连本身不建行）；
// 销售必填且须为本人会话；其余角色不得发消息。
func (s *service) locateConversation(ctx context.Context, c ConnIdentity, convID string) (*model.Conversation, error) {
	switch c.Role {
	case jwtx.RoleCustomer:
		if convID == "" {
			if c.SalesID == "" {
				// N5 已在握手拒绝无销售客户；此处兜底，杜绝无接收方的会话行。
				return nil, apperr.ErrForbidden.WithMessage("no sales assigned yet, please wait for assignment")
			}
			conv, _, err := s.store.GetOrCreateConversation(ctx, c.UserID, c.SalesID)
			if err != nil {
				return nil, err
			}
			return conv, nil
		}
	case jwtx.RoleSales:
		if convID == "" {
			return nil, invalidParam("conversation_id is required for sales")
		}
	default:
		return nil, apperr.ErrForbidden.WithMessage("role cannot send chat messages")
	}

	conv, err := s.store.GetConversation(ctx, convID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !isParticipant(conv, c.UserID) {
		return nil, apperr.ErrForbidden
	}
	return conv, nil
}

// Catchup 是重连补投与活连接跳号自愈的**共用**增量实现（N24）：
// 按 conversation_id + seq > afterSeq 取增量，服务端不做「是否重连」的区分。
// 第二返回值 hasMore 来自 store 的 limit+1 判据，只作连接状态机的内部闸门，
// 不写入 N44 payload（客户端按本批条数续拉）。
func (s *service) Catchup(ctx context.Context, c ConnIdentity, convID string, afterSeq uint64, limit int) ([]OutboundMessage, bool, error) {
	conv, err := s.store.GetConversation(ctx, convID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, apperr.ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if !isParticipant(conv, c.UserID) {
		return nil, false, apperr.ErrForbidden
	}
	if limit <= 0 || limit > model.CatchupBatchWS {
		limit = model.CatchupBatchWS
	}
	rows, err := s.store.ListMessagesAfter(ctx, convID, afterSeq, limit)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := make([]OutboundMessage, 0, len(rows))
	for _, m := range rows {
		out = append(out, toOutboundMessage(m))
	}
	return out, hasMore, nil
}

func toOutboundMessage(m model.Message) OutboundMessage {
	return OutboundMessage{
		ConversationID: m.ConversationID, Seq: m.Seq, Kind: m.Kind, Payload: m.Payload,
		ClientMsgID: m.ClientMsgID, SenderID: m.SenderID, SentAt: m.SentAt,
	}
}
