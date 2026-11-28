package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/client"
)

// ErrSalesUnassigned 仅标识客户无绑定销售，供握手选用 E10 ⑲ 的专属文案。
var ErrSalesUnassigned = errors.New("service: sales unassigned")

// AuthorizeConn 是握手判定（N5 / N42）。
//
// **仅 role=customer** 调 user-svc GetUser 取 sales_id：
//   - NotFound → 401（身份无法建立，文案同验签失败 E10 ⑦）
//   - Unavailable / DeadlineExceeded（含重试耗尽、熔断拒绝）→ 503
//   - 其余码经通用映射，fellBack=true 落 user_directory_fallback 审计（N38 / E11）
//   - sales_id 为空 → 403（文案由 handler 按 E10 ⑲ 覆写）；**不得创建 sales_id=NULL
//     的会话行、不得接收该客户的消息**（N3 / N42，杜绝消息落库却无接收方的静默黑洞）
//
// sales / supplier / admin / senior_admin / inspector 跳过查询与「NULL 即拒」直接注册——
// 销售与供应商自身无绑定销售（销售绑定是客户维度概念 U3），对其执行本逻辑会误拒全部连接；
// #22 的 WS 接收端正是 senior_admin。
func (s *service) AuthorizeConn(ctx context.Context, claims *jwtx.CustomClaims) (ConnIdentity, error) {
	id := ConnIdentity{UserID: claims.Subject, Role: claims.Role}
	if claims.ExpiresAt != nil {
		id.Exp = claims.ExpiresAt.Time // 连接有效期 = 握手 token 剩余寿命（N2，到期 4401）
	}
	if claims.Role != jwtx.RoleCustomer {
		return id, nil
	}

	u, err := s.dir.User(ctx, id.UserID)
	if err != nil {
		appErr, fellBack := client.HandshakeAppError(err)
		if fellBack {
			auditDirectoryFallback(ctx, id.UserID, err)
		}
		return ConnIdentity{}, appErr
	}
	if u.SalesID == "" {
		return ConnIdentity{}, fmt.Errorf("%w: %w", ErrSalesUnassigned, apperr.ErrForbidden)
	}
	// N42：既有会话的销售与本次取到的不同即换绑（新销售位点置 0，历史消息留同一会话）；
	// 无会话不建行。报错则握手失败。
	if _, err := s.store.RebindSales(ctx, id.UserID, u.SalesID); err != nil {
		return ConnIdentity{}, err
	}
	id.SalesID = u.SalesID
	return id, nil
}
