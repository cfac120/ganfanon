package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// 引导管理员可重入入口（阶段 5 §5.1.3 / 纪律 3）：配置口令登录；首登须改密则改为本轮工作口令
// 并立即注册轮末还原；凭证不符则经 U6 自助重置自愈；其余失败 Fatal。

// BootstrapAdmin 是引导管理员入口身份的导出入口（阶段 6 第 4 条）：smoke 等只需入口身份的套件
// 经它取得可重入的 senior_admin Actor，不必构建 §5.2 完整 fixture（那是 journey 的业务写规模）。
// 可重入口径与内部实现完全一致（§5.1.3：配置口令登录 → 首登改密 + 轮末还原 → 凭证不符自愈）。
func BootstrapAdmin(kit *Kit) (*Actor, error) {
	f, err := NewFactoryForKit(kit)
	if err != nil {
		return nil, err
	}
	return bootstrapAdmin(kit, f)
}

// bootstrapAdmin 建立可重入的引导管理员入口身份，返回已登录、可全量访问的 senior_admin Actor。
func bootstrapAdmin(kit *Kit, f *Factory) (*Actor, error) {
	ctx := context.Background()
	// 邮箱归一化小写：服务端按归一化邮箱投递重置 OTP，Mailpit 检索须与之一致（RunID 值域允许大写）。
	email := strings.ToLower(kit.Cfg.BootstrapAdminEmail)
	configPwd := kit.Cfg.BootstrapAdminPassword
	if email == "" || configPwd == "" {
		return nil, fmt.Errorf("缺 E2E_BOOTSTRAP_ADMIN_EMAIL/PASSWORD（引导管理员入口身份，须先 seedadmin）")
	}
	if kit.Budget == nil {
		return nil, fmt.Errorf("预算未初始化（kit.Budget 为空），引导管理员登录无从登记负向预算")
	}
	// 这一次登录预期成功，但口令若已被改，它就是一次凭证错误。余量为 0 时不发请求：
	// 等到下方 401 分支再登记，会让错误登录超出预算一次。
	if kit.Budget.RemainingNegativeLogin() == 0 {
		return nil, fmt.Errorf("%w: 负向登录 IP 预算已耗尽（滚动 1h 窗口），不发引导管理员登录；解锁：窗口滚过最早一次凭证错误后再启动", ErrBlocked)
	}
	a := &Actor{kit: kit, Email: email, Role: "senior_admin"}
	// 轮末核验只登记一次，且须先于任何改密登记：t.Cleanup 为 LIFO，后登记的还原先执行、
	// 本核验在其后执行，才能验证「还原后配置口令仍可用」（纪律 3 / 阶段 5 判据 6）。
	verifyRegistered := false
	registerRoundEndCheck := func() {
		if verifyRegistered {
			return
		}
		verifyRegistered = true
		registerBootstrapRoundEndCheck(kit, a, configPwd)
	}
	loginResp, err := a.login(ctx, configPwd)
	if err != nil {
		return nil, fmt.Errorf("引导管理员登录: %w", err)
	}
	switch loginResp.Status {
	case http.StatusOK:
		if err := recordBootstrapFirstLogin(kit, a); err != nil {
			return nil, err
		}
		if a.mustChangePassword {
			registerRoundEndCheck()
			if err := bootstrapChangePassword(ctx, kit, a, configPwd, configPwd, f); err != nil {
				return nil, fmt.Errorf("引导管理员首登改密: %w", err)
			}
		}
	case http.StatusUnauthorized:
		// 凭证不符（口令被改）：登记负向登录消耗 → 自助重置恢复配置口令 → 重登。
		if _, err := CheckError(loginResp, ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100}); err != nil {
			return nil, fmt.Errorf("引导管理员登录 401 口径不符: %w", err)
		}
		if err := kit.Budget.ConsumeNegativeLogin(); err != nil {
			return nil, fmt.Errorf("引导管理员凭证不符登记预算: %w", err)
		}
		if err := kit.Budget.RecordLoginFail(email); err != nil {
			return nil, fmt.Errorf("登记引导管理员登录失败: %w", err)
		}
		if err := selfHealBootstrap(ctx, kit, email, configPwd); err != nil {
			return nil, fmt.Errorf("引导管理员轮首自愈: %w", err)
		}
		// 自助重置同事务 RevokeAll（U6）：跨过秒边界再重登，避免新 token iat==revoked_at 被拒（GC37）。
		waitNextSecond()
		loginResp, err = a.login(ctx, configPwd)
		if err != nil {
			return nil, err
		}
		if loginResp.Status != http.StatusOK {
			return nil, fmt.Errorf("引导管理员自愈后登录仍失败 status=%d", loginResp.Status)
		}
		if err := recordBootstrapFirstLogin(kit, a); err != nil {
			return nil, err
		}
		// 自愈已把口令置为配置值：轮末核验仍须成立（判据 6「轮末还原」的可观察证据）。
		registerRoundEndCheck()
		if a.mustChangePassword {
			if err := bootstrapChangePassword(ctx, kit, a, configPwd, configPwd, f); err != nil {
				return nil, fmt.Errorf("引导管理员自愈后首登改密: %w", err)
			}
		}
		if err := kit.SaveState(StateCurrent, "bootstrap_self_heal", a.UserID, map[string]any{
			"self_healed": true, "email": MaskEmailInString(email),
		}); err != nil {
			return nil, fmt.Errorf("写自愈证据: %w", err)
		}
	default:
		return nil, fmt.Errorf("引导管理员登录失败 status=%d（非凭证不符：403 禁用 / 429 锁定 / 5xx，须人工核查）", loginResp.Status)
	}
	me, err := a.Me(ctx)
	if err != nil {
		return nil, fmt.Errorf("引导管理员 users/me: %w", err)
	}
	a.Name = me.Name
	a.RegionID = me.RegionID
	a.Country = me.Country
	a.Language = me.Language
	// 轮末清理（禁用本测试创建的 admin/SA）须经 SA 入口身份执行：记下最近一次可用的引导管理员。
	kit.bootstrapSA = a
	return a, nil
}

// bootstrapChangePassword 把引导管理员口令从 currentPwd 改为本轮随机工作口令，并在改密落库（204）后
// **立即**注册轮末还原为 restoreTo 的 Cleanup，再重登。还原登记不依赖重登成功——改密已落库即须保证
// 还原（纪律 3），否则重登失败（429/5xx）会把共享引导账号留在随机口令且无还原。
func bootstrapChangePassword(ctx context.Context, kit *Kit, a *Actor, currentPwd, restoreTo string, f *Factory) error {
	working := f.Password()
	if err := a.postChangePassword(ctx, currentPwd, working); err != nil {
		return err
	}
	// 服务端已置 working + RevokeAll：此刻注册还原（捕获 working/restoreTo，不依赖 a 的后续登录态）。
	kit.T.Cleanup(func() {
		rctx := context.Background()
		lr, err := a.login(rctx, working)
		if err != nil {
			kit.T.Errorf("引导管理员还原前重登失败: %v", err)
			return
		}
		if lr.Status != http.StatusOK {
			kit.T.Errorf("引导管理员还原前重登 status=%d, want 200", lr.Status)
			return
		}
		if err := a.changePassword(rctx, working, restoreTo); err != nil {
			kit.T.Errorf("引导管理员轮末还原口令失败: %v", err)
		}
	})
	loginResp, err := a.login(ctx, working)
	if err != nil {
		return fmt.Errorf("改密后重登: %w", err)
	}
	if loginResp.Status != http.StatusOK {
		return fmt.Errorf("改密后重登失败 status=%d", loginResp.Status)
	}
	return nil
}

// recordBootstrapFirstLogin 把本次成功登录观察到的 must_change_password 落证据（§5.1.3）：
// 干净环境的引导管理员首登为 true、口令已改过的非干净环境为 false——两种状态都留痕，
// 「首次登录验 must_change_password=true」由证据核对，不靠代码分支推断。
func recordBootstrapFirstLogin(kit *Kit, a *Actor) error {
	if kit.state == nil {
		return nil
	}
	if err := kit.SaveState(StateCurrent, "bootstrap_first_login", a.UserID, map[string]any{
		"must_change_password": a.mustChangePassword,
	}); err != nil {
		return fmt.Errorf("写引导管理员首登证据: %w", err)
	}
	return nil
}

// bootstrapRoundEndLogin 以配置口令重新登录并返回 HTTP 状态（轮末核验的可测内核）。
func bootstrapRoundEndLogin(a *Actor, configPwd string) (int, error) {
	resp, err := a.login(context.Background(), configPwd)
	if err != nil {
		return 0, err
	}
	return resp.Status, nil
}

// registerBootstrapRoundEndCheck 注册轮末核验：轮末以配置口令登录须 200（纪律 3 / 阶段 5 判据 6）。
// 须在 bootstrapChangePassword 登记还原之前调用——t.Cleanup 为 LIFO，还原先执行、本核验后执行。
// 核验失败即 t.Errorf：轮末状态不可用，下一轮无法仅凭配置启动。
func registerBootstrapRoundEndCheck(kit *Kit, a *Actor, configPwd string) {
	kit.T.Cleanup(func() {
		status, err := bootstrapRoundEndLogin(a, configPwd)
		if err != nil {
			kit.T.Errorf("引导管理员轮末核验：以配置口令登录失败: %v", err)
			return
		}
		if status == http.StatusUnauthorized && kit.Budget != nil {
			// 轮末仍是凭证不符：按纪律 2 登记负向预算与邮箱锁，不漏计。
			if err := kit.Budget.ConsumeNegativeLogin(); err != nil {
				kit.T.Logf("轮末核验 401 登记负向登录预算失败: %v", err)
			}
			if err := kit.Budget.RecordLoginFail(a.Email); err != nil {
				kit.T.Logf("轮末核验 401 登记邮箱登录失败失败: %v", err)
			}
		}
		if status != http.StatusOK {
			kit.T.Errorf("引导管理员轮末核验：配置口令登录 status=%d, want 200（轮末未还原为 E2E_BOOTSTRAP_ADMIN_PASSWORD）", status)
			return
		}
		if kit.state == nil {
			return
		}
		if err := kit.SaveState(StateCurrent, "bootstrap_round_end", a.UserID, map[string]any{
			"config_password_login": status,
		}); err != nil {
			kit.T.Errorf("写轮末核验证据失败: %v", err)
		}
	})
}

// selfHealBootstrap 经 U6 自助密码重置把引导管理员口令恢复为配置值（OTP 取自 Mailpit）。
// 重置 OTP 与注册 OTP 共用该邮箱 60s 冷却 / 日 10 次闸门，须距上次发送 ≥60s（有界等待）。
func selfHealBootstrap(ctx context.Context, kit *Kit, email, configPwd string) error {
	if err := acquireResetOTP(ctx, kit, email); err != nil {
		return err
	}
	mailpit := NewMailpitClient(kit.Cfg.MailpitURL)
	baseline, err := mailpit.SnapshotMessageIDs(ctx)
	if err != nil {
		return fmt.Errorf("快照邮件基线: %w", err)
	}
	sendBody, _ := json.Marshal(map[string]string{"email": email})
	sendResp, err := kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/password-reset/otp/send", Body: sendBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return fmt.Errorf("发送重置 OTP: %w", err)
	}
	if err := CheckStatus(sendResp, http.StatusNoContent); err != nil {
		return fmt.Errorf("发送重置 OTP: %w", err)
	}
	if err := CheckNoBody(sendResp); err != nil {
		return fmt.Errorf("发送重置 OTP: %w", err)
	}
	if err := kit.Budget.RecordOTPSendCompleted(email); err != nil {
		return fmt.Errorf("校正重置 OTP 发送完成时刻: %w", err)
	}
	msg, err := mailpit.WaitForNewMessageTo(ctx, baseline, email, "Your password reset code", AsyncConvergeBudget)
	if err != nil {
		return fmt.Errorf("取重置 OTP 邮件（账号可能不存在，须先 seedadmin）: %w", err)
	}
	code, ok := ExtractOTP(msg.Text)
	if !ok {
		return fmt.Errorf("重置 OTP 邮件未提取到 6 位码（id=%s）", msg.ID)
	}
	resetBody, _ := json.Marshal(map[string]string{"email": email, "code": code, "new_password": configPwd})
	resetResp, err := kit.HTTP.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/password-reset", Body: resetBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		return fmt.Errorf("自助重置: %w", err)
	}
	if err := CheckStatus(resetResp, http.StatusNoContent); err != nil {
		return fmt.Errorf("自助重置: %w", err)
	}
	return CheckNoBody(resetResp)
}

// acquireResetOTP 原子登记一次重置 OTP；60s 冷却未到期则有限等待至冷却结束再重试。
// 日配额耗尽（冷却结束后仍被拒）返回 BLOCKED，不无限等待（90s 预算上限）。
func acquireResetOTP(ctx context.Context, kit *Kit, email string) error {
	deadline := time.Now().Add(90 * time.Second) // 覆盖 60s 冷却 + 余量
	for {
		err := kit.Budget.AcquireOTP(email, kit.RunID, OTPReset)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrBlocked) {
			return err
		}
		rem := kit.Budget.OTPCooldownRemaining(email)
		if rem <= 0 {
			return err // 日配额耗尽：本轮不可恢复
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: 等重置 OTP 冷却超时（预算 90s）", ErrBlocked)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rem + 100*time.Millisecond):
		}
	}
}
