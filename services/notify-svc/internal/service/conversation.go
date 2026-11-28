package service

import (
	"context"
	"errors"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// 分页口径（GC23 例外，N34 / §9.5）：默认 20、上限 100，超限由 handler binding 判 400。
const (
	defaultPageLimit = 20
	maxPageLimit     = 100
)

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return defaultPageLimit
	}
	return min(limit, maxPageLimit)
}

// mapStoreError 把持久化哨兵映射为对外错误码；其余原样上抛（handler 兜底 500）。
func mapStoreError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return apperr.ErrNotFound
	case errors.Is(err, store.ErrInvalidCursor):
		return apperr.ErrInvalidParam
	default:
		return err
	}
}

// ListConversations 是会话列表（N39）。数据范围：客户仅本人会话、销售仅本人绑定客户
// 的会话，其余角色无会话 → 空列表。排序与 last_message / last_message_at 一律以
// messages 实际最新行为准（store 已按 effective_at 排序、TTL 清空置后），
// conversations 同名字段仅为物化缓存、不得覆盖真实消息。
func (s *service) ListConversations(ctx context.Context, userID, role, cursor string, limit int) (ConversationPage, error) {
	if role != jwtx.RoleCustomer && role != jwtx.RoleSales {
		return ConversationPage{Items: []ConversationRow{}}, nil
	}
	limit = normalizeLimit(limit)
	convs, next, err := s.store.ListConversations(ctx, userID, cursor, limit)
	if err != nil {
		return ConversationPage{}, mapStoreError(err)
	}
	if len(convs) == 0 {
		return ConversationPage{Items: []ConversationRow{}}, nil
	}

	ids := make([]string, 0, len(convs))
	peers := make([]string, 0, len(convs))
	for _, c := range convs {
		ids = append(ids, c.ID)
		peers = append(peers, peerOf(c, userID))
	}
	latest, err := s.store.LatestMessages(ctx, ids)
	if err != nil {
		return ConversationPage{}, mapStoreError(err)
	}
	counts, err := s.store.UnreadCounts(ctx, userID, ids)
	if err != nil {
		return ConversationPage{}, mapStoreError(err)
	}

	// 对方姓名不在会话集合内，按当页参与者去重后一次批量解析（每页一次，§2.1）。
	names, err := s.peerNames(ctx, userID, dedupeStrings(peers))
	if err != nil {
		return ConversationPage{}, err
	}

	rows := make([]ConversationRow, 0, len(convs))
	for _, c := range convs {
		peer := peerOf(c, userID)
		row := ConversationRow{
			ConversationID: c.ID,
			PeerUserID:     peer,
			PeerName:       names[peer],
			PeerRole:       peerRoleOf(c, peer),
			UnreadCount:    counts[c.ID],
		}
		if m, ok := latest[c.ID]; ok {
			row.LastMessage = messageSummary(m.Kind, m.Payload)
			at := m.SentAt
			row.LastMessageAt = &at
		}
		rows = append(rows, row)
	}
	return ConversationPage{Items: rows, NextCursor: next}, nil
}

// peerNames 解析当页对方姓名；目录失败 → 503（E7 的 N39 例外，不返回缺姓名的半成品列表），
// fellBack=true 时先落 user_directory_fallback 审计（user_id 取发起用户）。
func (s *service) peerNames(ctx context.Context, userID string, peerIDs []string) (map[string]string, error) {
	if len(peerIDs) == 0 {
		return map[string]string{}, nil
	}
	contacts, err := s.dir.Contacts(ctx, peerIDs)
	if err != nil {
		if client.FellBack(err) {
			auditDirectoryFallback(ctx, userID, err)
		}
		return nil, apperr.ErrServiceUnavailable
	}
	out := make(map[string]string, len(contacts))
	for _, c := range contacts {
		out[c.UserID] = c.Name
	}
	return out, nil
}

func peerOf(c model.Conversation, userID string) string {
	for _, p := range c.Participants {
		if p.UserID != userID {
			return p.UserID
		}
	}
	return ""
}

func peerRoleOf(c model.Conversation, peerID string) string {
	for _, p := range c.Participants {
		if p.UserID == peerID {
			return p.Role
		}
	}
	return ""
}

// ConversationHistory 是会话历史（N36：按 seq 升序、oldest-first、游标分页）。
// 亦供 N24 ② 主动补拉；REST 受 limit ≤100 约束（WS 补投帧 ≤200）。
func (s *service) ConversationHistory(ctx context.Context, userID, convID, cursor string, limit int) (MessagePage, error) {
	conv, err := s.store.GetConversation(ctx, convID)
	if err != nil {
		return MessagePage{}, mapStoreError(err)
	}
	if !isParticipant(conv, userID) {
		return MessagePage{}, apperr.ErrForbidden
	}
	var after uint64
	if cursor != "" {
		after, err = store.DecodeSeqCursor(cursor)
		if err != nil {
			return MessagePage{}, apperr.ErrInvalidParam
		}
	}
	limit = normalizeLimit(limit)
	rows, err := s.store.ListMessagesAfter(ctx, convID, after, limit)
	if err != nil {
		return MessagePage{}, mapStoreError(err)
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items := make([]OutboundMessage, 0, len(rows))
	for _, m := range rows {
		items = append(items, toOutboundMessage(m))
	}
	page := MessagePage{Items: items}
	if hasMore && len(items) > 0 {
		page.NextCursor = store.EncodeSeqCursor(items[len(items)-1].Seq)
	}
	return page, nil
}

// ConversationUnread 是会话维度未读总数（N40）：对本人**全部**会话跨会话聚合，
// 不经会话列表分页；与 inbox 未读数是两个独立端点，禁止合并。
func (s *service) ConversationUnread(ctx context.Context, userID string) (int64, error) {
	n, err := s.store.ConversationUnread(ctx, userID)
	if err != nil {
		return 0, mapStoreError(err)
	}
	return n, nil
}

// MarkConversationRead 是位点上报（N36 / N42 ③）：先校验 0 ≤ 提交值 ≤ 当前 last_seq，
// 越界返回 ErrInvalidParam 且**不写任何 participant**；通过后以 max 单调推进自己那条。
func (s *service) MarkConversationRead(ctx context.Context, userID, convID string, lastReadSeq uint64) error {
	conv, err := s.store.GetConversation(ctx, convID)
	if err != nil {
		return mapStoreError(err)
	}
	if !isParticipant(conv, userID) {
		return apperr.ErrForbidden
	}
	if lastReadSeq > conv.LastSeq {
		return invalidParam("last_read_seq must not exceed the conversation last_seq")
	}
	return mapStoreError(s.store.AdvanceReadSeq(ctx, convID, userID, lastReadSeq))
}
