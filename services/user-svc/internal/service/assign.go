package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"go.uber.org/zap"
)

// 审计 action（审计随各 service 内联实现，§4.2 审计日志约定；L18 登记值 sales_assign）。
const auditActionSalesAssigned = "sales_assign"

// U8 打分常量：score = -load*loadWeight + min(recent, recentCap)*recentWeight。
// 负载权重最高（当前绑定 active 客户数每多 1 个扣 loadWeight 分），
// 业绩仅作微调（近 90 天新绑定客户数每多 1 个加 recentWeight 分），
// recentCap 封顶防止短期业绩冲垮负载信号。调参只需改这里。
const (
	recentWindow = 90 * 24 * time.Hour
	loadWeight   = 10.0
	recentWeight = 0.5
	recentCap    = 10
)

// Assigner 销售分配引擎（实施计划 §4.2 U3/U8）。
type Assigner struct {
	store store.Store
}

// NewAssigner 组装 Assigner。
func NewAssigner(store store.Store) *Assigner {
	return &Assigner{store: store}
}

// Assign 为新注册客户分配销售，返回 sales_id 与 fallback 标志。
// sales_id 为 "" 表示无候选可分配，不报错；fallback=true 表示客户填写的工号
// 未生效、系统已回退自动分配（注册响应据此携带 sales_bind_fallback 供前端提示，CL62）。
// 两种入口语义：
//   - salesNo 非空：U3 显式绑定——按工号查 role=sales 且 active 的员工，
//     不做语言校验；工号无效（不存在/非销售/已禁用）不返 400，
//     记 WARN（含 sales_no 与原因）后回退自动分配，不阻塞注册；
//     基础设施故障（DB 不可用）仍透传错误，不静默降级；
//   - salesNo 为空（或回退）：U8 自动分配——语言两级匹配为必要条件
//     （精确匹配 → 英语回退 → 无则返空 + WARN，后台人工后补），
//     打分仅负载+业绩双因子，选最高分，平分取先创建者（确定性）。
//
// 分配成功内联写审计 action=sales_assigned（对实际分配到的销售）；无候选记 WARN 不审计。
// 分配结果由注册单事务的 INSERT users 直写 sales_id（U4 步骤⑤），本方法不落库。
func (a *Assigner) Assign(ctx context.Context, email, language, salesNo string) (string, bool, error) {
	if salesNo != "" {
		salesID, err := a.resolveSalesID(ctx, email, salesNo)
		if err == nil {
			return salesID, false, nil
		}
		// 仅业务性无效（AppError 400）回退自动分配；DB 等基础设施错误透传，不静默降级
		var appErr *apperr.AppError
		if !errors.As(err, &appErr) {
			return "", false, err
		}
		logger.LFromContext(ctx).Warn("assign: explicit sales binding invalid, fallback to auto assignment",
			zap.String("customer_email", logger.MaskEmail(email)),
			zap.String("sales_no", salesNo),
			zap.String("reason", appErr.Message))
		salesID, err = a.autoAssign(ctx, email, language)
		if err != nil {
			return "", false, err
		}
		return salesID, true, nil
	}
	salesID, err := a.autoAssign(ctx, email, language)
	return salesID, false, err
}

// resolveSalesID 显式绑定路径（U3）：按工号验证并获取 sales_id。
// store 层只做持久化，角色/状态校验在此完成；业务性无效返回 AppError(400)
// 供 Assign 识别并回退自动分配，基础设施错误包装透传。
func (a *Assigner) resolveSalesID(ctx context.Context, email, salesNo string) (string, error) {
	u, err := a.store.GetUserByEmployeeNo(ctx, salesNo)
	if errors.Is(err, model.ErrUserNotFound) {
		return "", apperr.ErrInvalidParam.WithMessage("sales employee number does not exist")
	}
	if err != nil {
		return "", fmt.Errorf("assign: get user by employee no: %w", err)
	}
	if u.Status != model.UserStatusActive {
		return "", apperr.ErrInvalidParam.WithMessage("sales account is not active")
	}
	if u.Role != jwtx.RoleSales {
		return "", apperr.ErrInvalidParam.WithMessage("that employee number does not hold a sales role")
	}

	a.auditAssigned(ctx, email, u.ID)
	return u.ID, nil
}

// autoAssign 自动分配路径（U8）：语言两级匹配过滤后负载/业绩打分选最优。
// 无候选返空不报错（注册不阻塞，后台人工后补）。
func (a *Assigner) autoAssign(ctx context.Context, email, language string) (string, error) {
	l := logger.LFromContext(ctx)

	all, err := a.store.ListActiveSales(ctx)
	if err != nil {
		return "", fmt.Errorf("assign: list active sales: %w", err)
	}

	// 语言为必要条件（语言不通无法服务，过滤优先于均衡），两级匹配在 filterByLanguage 内完成
	matched := filterByLanguage(all, language)
	if len(matched) == 0 {
		// U8「无销售客户的可观测性」：分配失败（含自动分配无匹配）一律 WARN + 审计
		// action=sales_assign result=unassigned（L19 登记值）
		l.Warn("assign: no sales candidates match language",
			zap.String("customer_email", logger.MaskEmail(email)),
			zap.String("language", language))
		pseudo := logger.Pseudonymize(email)
		logger.AuditFailure(l, pseudo, auditActionSalesAssigned, "user:"+pseudo, "unassigned")
		return "", nil
	}

	loads, err := a.store.CountCustomersBySales(ctx)
	if err != nil {
		return "", fmt.Errorf("assign: count customers by sales: %w", err)
	}
	recents, err := a.store.CountNewCustomersBySalesSince(ctx, time.Now().Add(-recentWindow))
	if err != nil {
		return "", fmt.Errorf("assign: count new customers by sales: %w", err)
	}

	// matched 保持 store 返回的创建时间升序：仅在分数严格更大时替换，
	// 平分自然落在先创建者上（确定性，不依赖 map 遍历序）
	best := matched[0]
	bestScore := calculateSalesScore(int(loads[best.ID]), int(recents[best.ID]))
	for _, c := range matched[1:] {
		score := calculateSalesScore(int(loads[c.ID]), int(recents[c.ID]))
		if score > bestScore {
			best, bestScore = c, score
		}
	}

	a.auditAssigned(ctx, email, best.ID)
	return best.ID, nil
}

// filterByLanguage 语言两级匹配过滤候选（保持原切片顺序）：先取 language 与客户一致的
// 销售；无匹配回退英语销售（国际通用语言）；再无返回空切片（调用方记 WARN 不分配）。
func filterByLanguage(users []*model.User, language string) []*model.User {
	matched := filterExactLanguage(users, language)
	if len(matched) == 0 {
		matched = filterExactLanguage(users, model.LanguageEnglish)
	}
	return matched
}

// filterExactLanguage 按单一语言过滤候选（保持原切片顺序）。
func filterExactLanguage(users []*model.User, language string) []*model.User {
	matched := make([]*model.User, 0, len(users))
	for _, u := range users {
		if u.Language == language {
			matched = append(matched, u)
		}
	}
	return matched
}

// calculateSalesScore 计算销售得分：负载权重最高，业绩仅微调（常量注释见文件头）。
func calculateSalesScore(load, recent int) float64 {
	if recent > recentCap {
		recent = recentCap
	}
	return -float64(load)*loadWeight + float64(recent)*recentWeight
}

// auditAssigned 内联写 sales_assigned 审计（U11 随 service 内联口径）。
// 注册路径此时用户尚未落库且早于 U4 的 UUID 预生成（分配在注册事务 ③、UUID 在 ④），
// user_id 承载 Pseudonymize 伪匿名标识（L26）——确定性哈希保住与该客户的关联能力，
// 原始邮箱不进审计（GC46 / L21）；resource 指向被分配的销售。不含密码/hash/token 等敏感字段。
func (a *Assigner) auditAssigned(ctx context.Context, email, salesID string) {
	pseudo := logger.Pseudonymize(email)
	logger.AuditWithFields(logger.LFromContext(ctx), pseudo, auditActionSalesAssigned,
		"user:"+salesID, "success", zap.String("sales_id", salesID))
}
