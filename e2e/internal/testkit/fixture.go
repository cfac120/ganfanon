package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// 身份 fixture 编排（阶段 5 §5.1 引导顺序 / §5.2 角色 / §5.3 客户 D）：引导管理员 → helper 验收闸门
// （通过后才批量生成）→ 员工 → 客户 A/B/C/D → 供应商 A–F。全部经真实外部入口，不写业务表。

// BuildIdentityFixture 按 §5.1 引导顺序构建 §5.2 全部角色。任一前置失败即停止后续生成。
func BuildIdentityFixture(kit *Kit) (*IdentityFixture, error) {
	ctx := context.Background()
	f, err := NewFactory(kit.RunID)
	if err != nil {
		return nil, err
	}
	fx := &IdentityFixture{SupplierTags: map[string][]Tag{}}

	bootstrap, err := bootstrapAdmin(kit, f)
	if err != nil {
		return nil, err
	}
	fx.Bootstrap = bootstrap
	if err := kit.RecordBaseline("active_sales", bootstrap.UserID, func() (any, error) {
		return activeSales(ctx, bootstrap)
	}); err != nil {
		return nil, fmt.Errorf("记录 active sales 基线: %w", err)
	}

	// helper 验收闸门：真实注册 + WS 收发，通过后才批量生成完整 fixture（§5.1.4）。
	acc, err := helperAcceptance(ctx, kit, f, bootstrap)
	if err != nil {
		return nil, fmt.Errorf("helper 验收闸门失败（停止后续 fixture 生成）: %w", err)
	}
	fx.Acceptance = acc

	// §5.2 员工（均为本轮员工，已首登改密）。销售甲/乙语言不取 en（客户 D 前提）。
	if fx.SeniorAdmin, err = CreateEmployee(ctx, kit, bootstrap, f, "senior_admin", "sa", IdentitySpec{}); err != nil {
		return nil, err
	}
	if fx.DestructiveSA, err = CreateEmployee(ctx, kit, bootstrap, f, "senior_admin", "dsa", IdentitySpec{}); err != nil {
		return nil, err
	}
	if fx.Admin, err = CreateEmployee(ctx, kit, bootstrap, f, "admin", "admin", IdentitySpec{}); err != nil {
		return nil, err
	}
	if fx.SalesA, err = CreateEmployee(ctx, kit, bootstrap, f, "sales", "salesa", IdentitySpec{Language: "zh"}); err != nil {
		return nil, err
	}
	if fx.SalesB, err = CreateEmployee(ctx, kit, bootstrap, f, "sales", "salesb", IdentitySpec{Language: "fr"}); err != nil {
		return nil, err
	}
	if fx.Inspector, err = CreateEmployee(ctx, kit, bootstrap, f, "inspector", "insp", IdentitySpec{}); err != nil {
		return nil, err
	}

	// 客户 A/B 归销售甲，C 归销售乙（注册携有效工号显式绑定）。
	if fx.CustomerA, _, err = RegisterCustomer(ctx, kit, f, "custa", IdentitySpec{}, fx.SalesA.EmployeeNo); err != nil {
		return nil, err
	}
	if fx.CustomerB, _, err = RegisterCustomer(ctx, kit, f, "custb", IdentitySpec{}, fx.SalesA.EmployeeNo); err != nil {
		return nil, err
	}
	if fx.CustomerC, _, err = RegisterCustomer(ctx, kit, f, "custc", IdentitySpec{}, fx.SalesB.EmployeeNo); err != nil {
		return nil, err
	}
	// 客户 D 无绑定（语言自检 + 自动分配不命中）。
	if fx.CustomerD, err = registerUnboundCustomer(ctx, kit, bootstrap, f); err != nil {
		return nil, err
	}

	// 供应商 A/B/C/D/F 全 5 材质 SGS（受邀报价/受邀不报价/跨租户）；E 单材质低等级（未受邀）。
	fullTags := fiveMaterialTags(1)
	supSpecs := []struct {
		label string
		tags  []Tag
		dst   **Actor
	}{
		{"supa", fullTags, &fx.SupplierA},
		{"supb", fullTags, &fx.SupplierB},
		{"supc", fullTags, &fx.SupplierC},
		{"supd", fullTags, &fx.SupplierD},
		{"supe", []Tag{{Category: "bone-china", QualityStandard: 0}}, &fx.SupplierE},
		{"supf", fullTags, &fx.SupplierF},
	}
	for _, s := range supSpecs {
		a, err := SetupSupplier(ctx, kit, bootstrap, f, s.label, IdentitySpec{}, s.tags)
		if err != nil {
			return nil, fmt.Errorf("供应商 %s: %w", s.label, err)
		}
		*s.dst = a
		fx.SupplierTags[a.UserID] = s.tags
	}
	return fx, nil
}

// helperAcceptance 是完整 fixture 生成前的 helper 验收闸门（§5.1.4）：专用 helper sales（不计入完整
// fixture）+ 携其工号注册 helper 客户 + WS 收发验收；通过后关闭 WS 并禁用该 sales。失败即返回错误停止生成。
func helperAcceptance(ctx context.Context, kit *Kit, f *Factory, bootstrap *Actor) (AcceptanceEvidence, error) {
	acc := AcceptanceEvidence{}
	helperSales, err := CreateEmployee(ctx, kit, bootstrap, f, "sales", "helpersales", IdentitySpec{Language: "zh"})
	if err != nil {
		return acc, fmt.Errorf("创建专用 helper sales: %w", err)
	}
	helperCust, res, err := RegisterCustomer(ctx, kit, f, "helpercust", IdentitySpec{}, helperSales.EmployeeNo)
	if err != nil {
		return acc, fmt.Errorf("注册 helper 客户: %w", err)
	}
	acc.RegisterStatus = res.Status
	acc.CustomerID = res.UserID
	acc.SalesID = res.SalesID
	acc.CertID = res.CertID
	acc.SalesBindFallback = res.SalesBindFallback
	if res.UserID == "" || res.CertID == "" {
		return acc, fmt.Errorf("helper 客户注册响应缺用户或证书 ID: user_id=%q cert_id=%q", res.UserID, res.CertID)
	}
	if res.SalesID != helperSales.UserID || res.SalesBindFallback {
		return acc, fmt.Errorf("helper 客户显式绑定失败: sales_id=%q fallback=%v want %q/false", res.SalesID, res.SalesBindFallback, helperSales.UserID)
	}
	me, err := helperCust.Me(ctx)
	if err != nil {
		return acc, err
	}
	acc.CertActive = me.CertID != nil && *me.CertID == res.CertID && me.CertStatus != nil && *me.CertStatus == "active"
	if !acc.CertActive {
		return acc, fmt.Errorf("helper 客户证书未 active 或与注册响应不符")
	}

	var followUpSeq uint64
	convID, seq, dupSame, dupNew, custChat, salesChat, err := wsAcceptance(ctx, kit, f, helperCust, helperSales, &followUpSeq)
	if err != nil {
		return acc, fmt.Errorf("WS 收发验收: %w", err)
	}
	acc.ConversationID = convID
	acc.Seq = seq
	acc.FollowUpSeq = followUpSeq
	acc.DuplicateAckSameSeq = dupSame
	acc.DuplicateNewSeq = dupNew
	acc.CustomerChatMessage = custChat
	acc.SalesChatMessage = salesChat
	if !custChat || !salesChat || !dupSame || dupNew {
		return acc, fmt.Errorf("WS 验收断言不符: custChat=%v salesChat=%v dupSame=%v dupNew=%v", custChat, salesChat, dupSame, dupNew)
	}

	// 关闭 helper WS 后禁用专用 sales（避免影响后续销售自动分配与无绑定客户构造）。
	statusBody, _ := json.Marshal(map[string]string{"status": "disabled"})
	disResp, err := bootstrap.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/employees/" + helperSales.UserID + "/status", Body: statusBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: helperSales.UserID,
	})
	if err != nil {
		return acc, fmt.Errorf("禁用 helper sales: %w", err)
	}
	if err := CheckStatus(disResp, http.StatusOK); err != nil {
		return acc, fmt.Errorf("禁用 helper sales: %w", err)
	}
	var disabled EmployeeView
	if err := json.Unmarshal(disResp.Body, &disabled); err != nil {
		return acc, fmt.Errorf("解码 helper sales 禁用响应: %w", err)
	}
	if err := validateEmployeeView(&disabled); err != nil {
		return acc, fmt.Errorf("helper sales 禁用响应时间字段: %w", err)
	}
	if disabled.UserID != helperSales.UserID || disabled.Status != "disabled" || disabled.DisabledAt == nil {
		return acc, fmt.Errorf("helper sales 禁用响应最终状态不符: user_id=%q status=%q", disabled.UserID, disabled.Status)
	}
	active, err := activeSales(ctx, bootstrap)
	if err != nil {
		return acc, fmt.Errorf("复核 active sales 不含 helper: %w", err)
	}
	for _, s := range active {
		if s.UserID == helperSales.UserID {
			return acc, fmt.Errorf("helper sales 禁用后仍在 active 列表")
		}
	}
	acc.HelperSalesDisabled = true

	if err := writeAcceptanceEvidence(kit, acc); err != nil {
		return acc, fmt.Errorf("写 helper 验收证据: %w", err)
	}
	return acc, nil
}

// wsAcceptance 客户与销售分别建连，客户发带本轮 client_msg_id 的 text 帧，断言 send_ack 与双方
// chat_message 同会话/seq。重复帧须回既有 seq 且历史仅一条；随后正向 marker 必须取 seq+1，
// 证明重复帧没有消耗序号，也排除重复广播被误当 marker。
func wsAcceptance(ctx context.Context, kit *Kit, f *Factory, cust, sales *Actor, followUpSeq *uint64) (convID string, seq uint64, dupSame, dupNew, custChat, salesChat bool, err error) {
	custWS, err := DialWS(kit.T, ctx, kit.Cfg.WSURL+"?token="+cust.accessToken, true)
	if err != nil {
		return "", 0, false, false, false, false, fmt.Errorf("客户 WS 建连: %w", err)
	}
	defer func() { _ = custWS.Close() }()
	salesWS, err := DialWS(kit.T, ctx, kit.Cfg.WSURL+"?token="+sales.accessToken, true)
	if err != nil {
		return "", 0, false, false, false, false, fmt.Errorf("销售 WS 建连: %w", err)
	}
	defer func() { _ = salesWS.Close() }()

	clientMsgID := f.ClientMsgID()
	text := "e2e acceptance " + kit.RunID
	send := SendMessageFrame{ClientMsgID: clientMsgID, Kind: "text", Payload: text}
	if err := custWS.Send(ctx, FrameSendMessage, send); err != nil {
		return "", 0, false, false, false, false, fmt.Errorf("客户发送: %w", err)
	}
	var ack SendAckFrame
	if err := custWS.ReadType(ctx, FrameSendAck, &ack); err != nil {
		return "", 0, false, false, false, false, fmt.Errorf("读 send_ack: %w", err)
	}
	convID, seq = ack.ConversationID, ack.Seq
	if ack.ClientMsgID != clientMsgID || convID == "" || seq == 0 {
		return convID, seq, false, false, false, false, fmt.Errorf("首个 send_ack 与发送帧不符: client_msg_id=%q conversation_id=%q seq=%d", ack.ClientMsgID, convID, seq)
	}
	var custMsg ChatMessageFrame
	if err := custWS.ReadType(ctx, FrameChatMessage, &custMsg); err != nil {
		return convID, seq, false, false, false, false, fmt.Errorf("客户读 chat_message: %w", err)
	}
	custChat = custMsg.ConversationID == convID && custMsg.Seq == seq && custMsg.ClientMsgID == clientMsgID &&
		custMsg.Kind == "text" && custMsg.Payload == text && custMsg.SenderID == cust.UserID
	var salesMsg ChatMessageFrame
	if err := salesWS.ReadType(ctx, FrameChatMessage, &salesMsg); err != nil {
		return convID, seq, false, false, custChat, false, fmt.Errorf("销售读 chat_message: %w", err)
	}
	salesChat = salesMsg.ConversationID == convID && salesMsg.Seq == seq && salesMsg.ClientMsgID == clientMsgID &&
		salesMsg.Kind == "text" && salesMsg.Payload == text && salesMsg.SenderID == cust.UserID

	// 重复 client_msg_id：回既有 seq、不取号、不落库、不广播。
	if err := custWS.Send(ctx, FrameSendMessage, send); err != nil {
		return convID, seq, false, false, custChat, salesChat, fmt.Errorf("重复发送: %w", err)
	}
	var ack2 SendAckFrame
	if err := custWS.ReadType(ctx, FrameSendAck, &ack2); err != nil {
		return convID, seq, false, false, custChat, salesChat, fmt.Errorf("读重复 send_ack: %w", err)
	}
	dupSame = ack2.Seq == seq && ack2.ConversationID == convID && ack2.ClientMsgID == clientMsgID
	count, storedSeq, err := countClientMsg(ctx, cust, convID, clientMsgID)
	if err != nil {
		return convID, seq, dupSame, false, custChat, salesChat, err
	}
	dupNew = !dupSame || count != 1 || storedSeq != seq
	if dupNew {
		return convID, seq, dupSame, true, custChat, salesChat, nil
	}

	markerID := f.ClientMsgID()
	markerText := "e2e acceptance seq marker " + kit.RunID
	if err := custWS.Send(ctx, FrameSendMessage, SendMessageFrame{ClientMsgID: markerID, Kind: "text", Payload: markerText}); err != nil {
		return convID, seq, dupSame, false, custChat, salesChat, fmt.Errorf("发送 seq 正向 marker: %w", err)
	}
	var markerAck SendAckFrame
	if err := custWS.ReadType(ctx, FrameSendAck, &markerAck); err != nil {
		return convID, seq, dupSame, false, custChat, salesChat, fmt.Errorf("读 seq 正向 marker ack: %w", err)
	}
	*followUpSeq = markerAck.Seq
	var custMarker, salesMarker ChatMessageFrame
	if err := custWS.ReadType(ctx, FrameChatMessage, &custMarker); err != nil {
		return convID, seq, dupSame, false, custChat, salesChat, fmt.Errorf("客户读 seq 正向 marker: %w", err)
	}
	if err := salesWS.ReadType(ctx, FrameChatMessage, &salesMarker); err != nil {
		return convID, seq, dupSame, false, custChat, salesChat, fmt.Errorf("销售读 seq 正向 marker: %w", err)
	}
	dupNew = markerAck.ClientMsgID != markerID || markerAck.ConversationID != convID || markerAck.Seq != seq+1 ||
		custMarker.ConversationID != convID || custMarker.Seq != seq+1 || custMarker.ClientMsgID != markerID ||
		custMarker.Kind != "text" || custMarker.Payload != markerText || custMarker.SenderID != cust.UserID ||
		salesMarker.ConversationID != convID || salesMarker.Seq != seq+1 || salesMarker.ClientMsgID != markerID ||
		salesMarker.Kind != "text" || salesMarker.Payload != markerText || salesMarker.SenderID != cust.UserID
	return convID, seq, dupSame, dupNew, custChat, salesChat, nil
}

// maxConversationHistoryPages 会话历史游标分页的页数上限：验收会话只有个位数消息，数页即尽；
// 服务端若对同一 next_cursor 反复回非空值，不设上限的循环会挂死用例。
const maxConversationHistoryPages = 20

// countClientMsg 经 REST 会话历史按本轮 client_msg_id 精确计数并返回其存储 seq（游标分页，不做全局计数）。
// cursor 重复或超过 maxConversationHistoryPages 仍未到末页即报错。
func countClientMsg(ctx context.Context, cust *Actor, convID, clientMsgID string) (int, uint64, error) {
	count := 0
	var storedSeq uint64
	var cursor string
	seen := map[string]bool{}
	for pageNo := 1; ; pageNo++ {
		path := "/api/v1/conversations/" + convID + "/messages?limit=100"
		if cursor != "" {
			// 游标原样拼接会让 + / = 等字符被服务端按 query 语义改写（+ → 空格），
			// 表现为翻页错位或游标重复；一律转义后再发。
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		resp, err := cust.Do(ctx, RequestSpec{Method: http.MethodGet, Path: path, BusinessID: convID})
		if err != nil {
			return 0, 0, err
		}
		if err := CheckStatus(resp, http.StatusOK); err != nil {
			return 0, 0, err
		}
		var page struct {
			Items []struct {
				ClientMsgID string `json:"client_msg_id"`
				Seq         uint64 `json:"seq"`
			} `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal(resp.Body, &page); err != nil {
			return 0, 0, fmt.Errorf("解码会话历史: %w", err)
		}
		for _, m := range page.Items {
			if m.ClientMsgID == clientMsgID {
				count++
				storedSeq = m.Seq
			}
		}
		if page.NextCursor == "" {
			break
		}
		if seen[page.NextCursor] || pageNo >= maxConversationHistoryPages {
			return 0, 0, fmt.Errorf("会话历史游标分页未在 %d 页内结束（next_cursor 重复或无限翻页）", maxConversationHistoryPages)
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return count, storedSeq, nil
}

// registerUnboundCustomer 构造无绑定销售客户 D（§5.3 / ORD-005）：注册前自检 active 销售语言，
// 取与全部 active 销售均不同且非 en 的白名单语言；冲突即 BLOCKED（写明冲突销售 ID 与解锁条件），不改库绕过。
func registerUnboundCustomer(ctx context.Context, kit *Kit, admin *Actor, f *Factory) (*Actor, error) {
	sales, err := activeSales(ctx, admin)
	if err != nil {
		return nil, err
	}
	var enConflicts []string
	langs := map[string]bool{}
	for _, s := range sales {
		langs[s.Language] = true
		if s.Language == "en" {
			enConflicts = append(enConflicts, s.UserID)
		}
	}
	if len(enConflicts) > 0 {
		return nil, fmt.Errorf("%w: 存在 language=en 的 active 销售 %v，客户 D 会经英语回退被分配；解锁：经 /status 禁用这些销售或改用独立环境", ErrBlocked, enConflicts)
	}
	lang := pickUnboundLanguage(langs)
	if lang == "" {
		ids := make([]string, 0, len(sales))
		for _, s := range sales {
			ids = append(ids, s.UserID)
		}
		return nil, fmt.Errorf("%w: 全部非 en 白名单语言均被 active 销售占用，无法构造无绑定客户 D；冲突销售 %v；解锁：禁用部分销售或改用独立环境", ErrBlocked, ids)
	}
	a, res, err := registerIdentity(ctx, kit, f, "customer", "custd", IdentitySpec{Language: lang}, "")
	if err != nil {
		return nil, err
	}
	if res.UserID == "" || res.CertID == "" || res.Role != "customer" || res.AccountStatus != "active" {
		return nil, fmt.Errorf("客户 D 注册响应身份/证书状态不符")
	}
	if res.SalesID != "" {
		return nil, fmt.Errorf("客户 D 意外绑定销售 %q（语言 %q 应不命中任何 active 销售）", res.SalesID, lang)
	}
	loginResp, err := a.login(ctx, a.password)
	if err != nil {
		return nil, err
	}
	if loginResp.Status != http.StatusOK {
		return nil, fmt.Errorf("客户 D 登录失败 status=%d", loginResp.Status)
	}
	me, err := a.Me(ctx)
	if err != nil {
		return nil, err
	}
	if me.UserID != res.UserID || me.Role != "customer" || me.Status != "active" ||
		me.CertID == nil || *me.CertID != res.CertID || me.CertStatus == nil || *me.CertStatus != "active" {
		return nil, fmt.Errorf("客户 D users/me 身份/证书与注册响应不符")
	}
	return a, nil
}

// pickUnboundLanguage 取首个不在 active 销售语言集合且非 en 的白名单语言（确定性）。
func pickUnboundLanguage(activeLangs map[string]bool) string {
	for _, l := range Languages {
		if l == "en" || activeLangs[l] {
			continue
		}
		return l
	}
	return ""
}

type salesRef struct {
	UserID   string
	Language string
}

// activeSales 分页拉取全部 active 销售（GET /admin/employees?role=sales&status=active，SA 门禁）。
func activeSales(ctx context.Context, admin *Actor) ([]salesRef, error) {
	var out []salesRef
	page := 1
	for {
		path := fmt.Sprintf("/api/v1/admin/employees?role=sales&status=active&page=%d&page_size=100", page)
		resp, err := admin.Do(ctx, RequestSpec{Method: http.MethodGet, Path: path})
		if err != nil {
			return nil, err
		}
		if err := CheckStatus(resp, http.StatusOK); err != nil {
			return nil, err
		}
		var list struct {
			Items []struct {
				UserID   string `json:"user_id"`
				Language string `json:"language"`
			} `json:"items"`
			Total    int64 `json:"total"`
			Page     int   `json:"page"`
			PageSize int   `json:"page_size"`
		}
		if err := json.Unmarshal(resp.Body, &list); err != nil {
			return nil, fmt.Errorf("解码员工列表: %w", err)
		}
		for _, it := range list.Items {
			out = append(out, salesRef{UserID: it.UserID, Language: it.Language})
		}
		if int64(page*list.PageSize) >= list.Total || len(list.Items) == 0 {
			break
		}
		page++
	}
	return out, nil
}

// GetCustomer 取客户详情（U16，管理端）。
func GetCustomer(ctx context.Context, admin *Actor, customerID string) (*CustomerView, error) {
	resp, err := admin.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/customers/" + customerID, BusinessID: customerID})
	if err != nil {
		return nil, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var v CustomerView
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("解码客户详情: %w", err)
	}
	if err := validateCustomerView(&v); err != nil {
		return nil, fmt.Errorf("客户详情时间字段: %w", err)
	}
	return &v, nil
}

// GetEmployee 取员工详情（U18，含时间字段 UTC 校验）。
func GetEmployee(ctx context.Context, sa *Actor, employeeID string) (*EmployeeView, error) {
	resp, err := sa.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/employees/" + employeeID, BusinessID: employeeID})
	if err != nil {
		return nil, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var v EmployeeView
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("解码员工详情: %w", err)
	}
	if err := validateEmployeeView(&v); err != nil {
		return nil, err
	}
	return &v, nil
}

// BindCustomerSales 管理端换绑（U17，PUT，200 返回变更后快照；同值幂等不刷新 sales_bound_at）。
func BindCustomerSales(ctx context.Context, admin *Actor, customerID, salesID string) (*CustomerView, error) {
	body, _ := json.Marshal(map[string]string{"sales_id": salesID})
	resp, err := admin.Do(ctx, RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/admin/customers/" + customerID + "/sales", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: customerID,
	})
	if err != nil {
		return nil, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var v CustomerView
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("解码换绑响应: %w", err)
	}
	if err := validateCustomerView(&v); err != nil {
		return nil, fmt.Errorf("换绑响应时间字段: %w", err)
	}
	return &v, nil
}

// CustomerInUnassignedList 在 sales_id=unassigned 待分配清单中按本轮客户 ID 精确定位（分页，不做全局计数）。
func CustomerInUnassignedList(ctx context.Context, admin *Actor, customerID string) (bool, error) {
	page := 1
	for {
		path := fmt.Sprintf("/api/v1/admin/customers?sales_id=unassigned&page=%d&page_size=100", page)
		resp, err := admin.Do(ctx, RequestSpec{Method: http.MethodGet, Path: path})
		if err != nil {
			return false, err
		}
		if err := CheckStatus(resp, http.StatusOK); err != nil {
			return false, err
		}
		var list struct {
			Items []struct {
				UserID string `json:"user_id"`
			} `json:"items"`
			Total    int64 `json:"total"`
			PageSize int   `json:"page_size"`
		}
		if err := json.Unmarshal(resp.Body, &list); err != nil {
			return false, fmt.Errorf("解码待分配客户清单: %w", err)
		}
		for _, it := range list.Items {
			if it.UserID == customerID {
				return true, nil
			}
		}
		if int64(page*list.PageSize) >= list.Total || len(list.Items) == 0 {
			return false, nil
		}
		page++
	}
}

// writeAcceptanceEvidence 把 helper 验收证据落盘（只含业务 ID 与布尔/状态，经 GC46 脱敏兜底）。
func writeAcceptanceEvidence(kit *Kit, acc AcceptanceEvidence) error {
	w, err := NewStateWriter(kit.EvidenceDir, "helper-acceptance")
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	return w.Append(StateEvidence{
		Kind: StateCurrent, Name: "helper_acceptance", BusinessID: acc.CustomerID,
		At: time.Now().UTC(), Value: acc,
	})
}
