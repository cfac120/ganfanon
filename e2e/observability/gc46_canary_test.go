package observability

import (
	"bufio"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mysql "github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// canaryItem 是 GC46 的单条 canary 项（包级类型：包末全量扫须复用本轮值集合）。
type canaryItem struct {
	name         string
	values       []string // 客户端精确检索值（仅内存）
	globalValues []string // 全索引扫值（空则用 values；PEM 用单行 base64 体）
	skipGlobal   bool     // OTP：6 位数字全索引碰撞风险
	naReason     string   // 非空 = 依据充分的 N/A
}

// roundCanaryValues 是本轮 GC46 收集的全部 canary 值（仅内存持有，绝不入证据/日志，纪律 5）。
// GC46 按文件名序是包内首个用例，其证据目录扫早于 OBS-001/OBS-002/BLOCKED/L18 的写盘；
// 包末 TestObservability_EvidenceCanarySweep 用同一批值对整轮证据目录再全量扫一次。
var roundCanaryValues []string

// collectCanaryValues 汇总 canary 项的客户端检索值与全索引扫值（去重，仅内存）。
func collectCanaryValues(items []canaryItem) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, it := range items {
		for _, v := range it.values {
			add(v)
		}
		for _, v := range it.globalValues {
			add(v)
		}
	}
	return out
}

// TestObservability_GC46Canary 是 03 阶段 10 OBS-002 的 GC46 逐项 canary 验证：
// 口令/OTP/access/refresh token/pay_token/私钥与证书 PEM/签名 base64+hex/S3/SMTP/DB 凭据/
// WS URL token/authorization/cookie/set-cookie 头载体一律不入日志与证据——每项一独立断言，
// 非笼统「无敏感信息」。另验两条负向：SSR 页面访问不进 logs-audit-*；本轮原始邮箱在日志中
// 命中=0（只出现掩码形态，L21 MaskEmail）。
//
// 检索两层：① 本轮定位——敏感操作 trace 与用例执行窗口内的 ES 文档做客户端精确子串检索
// （无分析器盲区）；② 全索引 query_string 短语扫（高熵值无碰撞；OTP 6 位数字有碰撞风险，
// 只做本轮定位，理由随证据登记）。配置类凭据（S3/DB/JWT/引导口令）为跨轮共享值，全索引扫
// 覆盖历史泄露。证据层扫本轮证据目录全部文件。canary 值仅内存持有，绝不入证据/日志（纪律 5）。
func TestObservability_GC46Canary(t *testing.T) {
	testStart := time.Now().Add(-time.Minute)
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs

	// ---- 真实操作收集 canary（全部经真实外部入口）----

	// 显式登录：取登录 trace、新 token 对与 SSR 会话 cookie（GC55 补发）。
	loginBody, _ := json.Marshal(map[string]string{"email": s.customer.Email, "password": s.customer.PasswordValue()})
	loginResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: loginBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("登录: %v", err)
	}
	testkit.ExpectStatus(t, loginResp, http.StatusOK)
	var loginTok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	testkit.DecodeJSON(t, loginResp, &loginTok)
	if loginTok.AccessToken == "" || loginTok.RefreshToken == "" {
		t.Fatalf("登录响应缺 token")
	}
	ssrCookie := ""
	for _, c := range loginResp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, "ssr_session=") {
			ssrCookie = strings.SplitN(strings.SplitN(c, ";", 2)[0], "=", 2)[1]
		}
	}
	if ssrCookie == "" {
		t.Fatalf("登录响应未补发 ssr_session cookie（GC55）")
	}

	// 注册 OTP 码：从 Mailpit 重取本轮注册邮件（已投递，立即命中）。
	mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	otpMsg, err := mailpit.WaitForMessage(ctx, kit.RunID, s.customer.Email, "Your verification code", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("重取注册 OTP 邮件: %v", err)
	}
	otpCode, ok := testkit.ExtractOTP(otpMsg.Text)
	if !ok {
		t.Fatalf("注册 OTP 邮件未提取到 6 位码")
	}

	// 下单 → pay_token；签章 → 签名 base64/hex。
	items := s.itemsFor(t, s.product, s.customer.RegionID, 1, 1)
	createResp, err := testkit.CreateOrderRaw(ctx, s.customer, items, nil, nil, "e2e gc46 order "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	testkit.ExpectStatus(t, createResp, http.StatusOK)
	created, err := testkit.DecodeCreateOrder(createResp)
	if err != nil {
		t.Fatalf("解码下单: %v", err)
	}
	orderID := created.Order.OrderID
	cvResp, err := s.customer.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/orders/" + orderID + "/contract", BusinessID: orderID})
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	testkit.ExpectStatus(t, cvResp, http.StatusOK)
	var cv testkit.ContractView
	testkit.DecodeJSON(t, cvResp, &cv)
	sig, err := testkit.ContractSign(s.customer.RSAKey, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	sigRaw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatalf("签名 base64 解码: %v", err)
	}
	sigHex := hex.EncodeToString(sigRaw)
	signBody, _ := json.Marshal(map[string]string{"cert_id": s.customer.CertID, "document_hash": cv.DocumentHash, "signature": sig})
	signResp, err := doJSON(ctx, s.customer, http.MethodPost, "/api/v1/orders/"+orderID+"/contract/signatures", signBody, orderID)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	if _, err := testkit.WaitInbox(ctx, kit, s.sales, "#6", orderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#6 inbox: %v", err)
	}

	// 预签名 → URL 内 S3 凭据参数（X-Amz-Credential / X-Amz-Signature）。
	pr, err := testkit.PresignMedia(ctx, kit, s.admin, "product-media", s.product.ProductID, "gallery", "image/jpeg")
	if err != nil {
		t.Fatalf("预签名: %v", err)
	}
	defer func() {
		if rerr := testkit.ReleasePresign(kit.Budget, s.admin.UserID); rerr != nil {
			t.Errorf("释放预签名在飞配额: %v", rerr)
		}
	}()
	amzCredential, amzSignature, err := urlCredentialParams(pr.UploadURL)
	if err != nil {
		t.Fatal(err)
	}

	// WS 建连（URL 携 token，GC46 禁入日志的 URL 载体）；notify 建连日志带 trace_id（app 索引阳性对照）。
	ws, err := s.customer.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("WS 建连: %v", err)
	}
	_ = ws.Close()

	// SSR 页面访问（携 cookie 请求头载体）+ 匿名受保护 JSON 请求（gateway auth_failed 正向 marker）。
	ssrResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/",
		Header: http.Header{"Accept": []string{"text/html"}, "Cookie": []string{"ssr_session=" + ssrCookie}},
	})
	if err != nil {
		t.Fatalf("SSR 页面访问: %v", err)
	}
	testkit.ExpectStatus(t, ssrResp, http.StatusOK)
	if !strings.Contains(ssrResp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("SSR 访问应返回 HTML")
	}

	// 私钥 PEM（客户 RSA 私钥，仅内存派生）与根证书 PEM（只读观察账号）。
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(s.customer.RSAKey)}))
	certPEM, err := obs.CaRootCertPEM(ctx)
	if err != nil {
		t.Fatalf("读根证书 PEM: %v", err)
	}

	// 配置类凭据（只读本地配置事实，台账 Ruling）：根 .env 的 S3/RustFS/MySQL/Mongo root 与应用凭据、
	// 六个业务 MySQL 账号、迁移 DSN、观察 DSN 口令、JWT 密钥、引导管理员口令。缺失即 Fatal，不 Skip。
	rootEnv := readEnvFile(t, filepath.Join(kit.Cfg.RepoRoot, ".env"))
	s3Keys := []string{
		envMust(t, rootEnv, "S3_ACCESS_KEY"), envMust(t, rootEnv, "S3_SECRET_KEY"),
		envMust(t, rootEnv, "RUSTFS_ACCESS_KEY"), envMust(t, rootEnv, "RUSTFS_SECRET_KEY"),
	}
	dbSecrets := []string{
		envMust(t, rootEnv, "MYSQL_ROOT_PASSWORD"),
		envMust(t, rootEnv, "REDIS_PASSWORD"),
		envMust(t, rootEnv, "MONGO_ROOT_PASSWORD"),
		envMust(t, rootEnv, "MONGO_PASSWORD"),
		envMust(t, rootEnv, "MONGO_URI"),
	}
	for _, svc := range []string{"user-svc", "product-svc", "order-svc", "sourcing-svc", "payment-svc", "ca-svc"} {
		serviceEnv := readEnvFile(t, filepath.Join(kit.Cfg.RepoRoot, "services", svc, ".env"))
		dbSecrets = append(dbSecrets, envMust(t, serviceEnv, "MYSQL_PASSWORD"))
	}
	for _, key := range []string{
		"MIGRATE_DSN_USER_SVC", "MIGRATE_DSN_PRODUCT_SVC", "MIGRATE_DSN_PAYMENT_SVC",
		"MIGRATE_DSN_CA_SVC", "MIGRATE_DSN_SOURCING_SVC", "MIGRATE_DSN_ORDER_SVC",
	} {
		dbSecrets = append(dbSecrets, envMust(t, rootEnv, key))
	}
	for _, svc := range testkit.ObserverServices {
		dsn := kit.Cfg.ObserverDSNs[svc]
		if dsn == "" {
			t.Fatalf("缺观察 DSN %s", testkit.ObserverDSNKeys[svc])
		}
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil || cfg.Passwd == "" {
			t.Fatalf("观察 DSN %s 解析失败或缺口令", testkit.ObserverDSNKeys[svc])
		}
		dbSecrets = append(dbSecrets, cfg.Passwd)
	}
	dbSecrets = uniqueStrings(dbSecrets)
	if kit.Cfg.JWTSecret == "" || kit.Cfg.BootstrapAdminPassword == "" {
		t.Fatalf("缺 E2E_JWT_SECRET / E2E_BOOTSTRAP_ADMIN_PASSWORD（先导出环境）")
	}

	// SMTP 凭据：本地与 CI 的 Mailpit 无认证（SMTP_USERNAME/PASSWORD 均空）——无凭据值可泄露，
	// 该项按环境事实 N/A（台账 Ruling）；若环境配置了凭据则改为实测。
	smtpValues := []string{}
	for _, svc := range []string{"user-svc", "notify-svc"} {
		env := readEnvFile(t, filepath.Join(kit.Cfg.RepoRoot, "services", svc, ".env"))
		for _, k := range []string{"SMTP_USERNAME", "SMTP_PASSWORD"} {
			if v := env[k]; v != "" {
				smtpValues = append(smtpValues, v)
			}
		}
	}

	// ---- 逐项独立断言 ----
	// SMTP 凭据项：环境配置了凭据则实测；本地/CI Mailpit 无认证（均空）则依据充分的 N/A。
	smtpItem := func(values []string) canaryItem {
		if len(values) == 0 {
			return canaryItem{name: "smtp_credentials", naReason: "本地/CI Mailpit 无认证：services/{user,notify}-svc/.env 的 SMTP_USERNAME/PASSWORD 均空，无凭据值可泄露；配置凭据后自动改实测"}
		}
		return canaryItem{name: "smtp_credentials", values: values}
	}
	items2 := []canaryItem{
		{name: "password", values: []string{s.customer.PasswordValue()}},
		{name: "otp_code", values: []string{otpCode}, skipGlobal: true},
		{name: "access_token", values: []string{loginTok.AccessToken, s.customer.AccessTokenValue()}},
		{name: "refresh_token", values: []string{loginTok.RefreshToken, s.customer.RefreshTokenValue()}},
		{name: "pay_token", values: []string{created.PayToken}},
		{name: "private_key_pem", values: []string{privPEM}, globalValues: []string{pemBodyLine(t, privPEM)}},
		{name: "cert_pem", values: []string{certPEM}, globalValues: []string{pemBodyLine(t, certPEM)}},
		{name: "signature_base64", values: []string{sig}},
		{name: "signature_hex", values: []string{sigHex}},
		{name: "s3_credentials", values: append(s3Keys, amzCredential, amzSignature)},
		smtpItem(smtpValues),
		{name: "db_credentials", values: dbSecrets},
		{name: "ws_url_token", values: []string{s.customer.AccessTokenValue()}},
		{name: "authorization_header", values: []string{"Bearer " + loginTok.AccessToken, "Bearer " + s.customer.AccessTokenValue()}},
		{name: "cookie_header", values: []string{ssrCookie}},
		{name: "set_cookie_header", values: []string{ssrCookie}},
		{name: "jwt_secret", values: []string{kit.Cfg.JWTSecret}},
		{name: "bootstrap_admin_password", values: []string{kit.Cfg.BootstrapAdminPassword}},
	}
	// 本轮值集合交包末全量扫复用（仅内存；GC46 是包内首个用例，其证据扫早于后续用例写盘）。
	roundCanaryValues = collectCanaryValues(items2)
	if len(roundCanaryValues) == 0 {
		t.Fatalf("本轮 canary 值集合为空（负向检索无意义）")
	}
	// 本轮敏感操作 trace（注册/登录/下单/取合同/签章/SSR）——trace 定位检索覆盖这些请求产生的日志；
	// presign/WS 无注入 trace（presign 经 admin、WS 由 notify 服务端生成），由窗口检索 + 上方 marker 覆盖。
	traces := []string{
		s.customer.RegisterTraceID, loginResp.RequestTraceID, createResp.RequestTraceID,
		cvResp.RequestTraceID, signResp.RequestTraceID, ssrResp.RequestTraceID,
	}
	// 正向 marker：各敏感操作的审计/日志必先到达 ES（filebeat 已推进过全部敏感操作时点），
	// 否则「0 命中」是文档未投递的假负向。marker 到齐后再留 2s 有界窗口覆盖乱序（同 resilience 口径）。
	for _, m := range []struct{ trace, service, action string }{
		{s.customer.RegisterTraceID, "user-svc", "register"},
		{loginResp.RequestTraceID, "user-svc", "login"},
		{createResp.RequestTraceID, "order-svc", "create_order"},
		{signResp.RequestTraceID, "order-svc", "submit_signature"},
	} {
		if _, err := kit.WaitAuditLog(ctx, "canary 正向 marker "+m.action, m.trace, map[string]string{
			"trace_id": m.trace, "service": m.service, "action": m.action,
		}, s.since, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("canary 正向 marker 未成立（%s），负向检索无意义: %v", m.action, err)
		}
	}
	// presign 与 WS 建连发生在签章之后，其日志投递须另有 marker 保证——否则 amz/WS token/cookie
	// 项的本轮检索可能落在未投递窗口（假负向）。presign 审计按本轮 admin 定位；WS 建连日志按
	// service+msg 客户端筛（msg 是 text 字段，term 整句不命中）。
	if _, err := kit.WaitAuditLog(ctx, "canary 正向 marker presign", s.admin.UserID, map[string]string{
		"user_id": s.admin.UserID, "service": "product-svc", "action": "presign",
	}, s.since, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("canary 正向 marker presign 未成立，负向检索无意义: %v", err)
	}
	if err := kit.Eventually(ctx, "canary 正向 marker WS 建连日志", kit.RunID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		docs, err := kit.ESAppSearch(ctx, map[string]string{"service": "notify-svc"}, testStart, 500)
		if err != nil {
			return false, "", err
		}
		for _, d := range docs {
			if d["msg"] == "ws: connection established" {
				if tid, _ := d["trace_id"].(string); tid != "" {
					return true, tid, nil
				}
			}
		}
		return false, "WS 建连日志未到", nil
	}); err != nil {
		t.Fatalf("canary 正向 marker WS 建连日志未成立，负向检索无意义: %v", err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(2 * time.Second):
	}
	// 本轮定位文档一次性收集（项间无新敏感操作，文档集不变）。
	roundDocs := collectDocs(t, s, traces, testStart)
	if len(roundDocs) == 0 {
		t.Fatalf("marker 已到齐但本轮定位文档为 0（检索口径异常，负向断言无意义）")
	}
	for _, item := range items2 {
		t.Run(item.name, func(t *testing.T) {
			if item.naReason != "" {
				if err := kit.SaveState(testkit.StateCurrent, "gc46_canary", item.name, map[string]any{
					"verdict": "N/A", "reason": item.naReason,
				}); err != nil {
					t.Fatalf("写 N/A 证据: %v", err)
				}
				return
			}
			// ① 本轮定位：trace 文档 + 用例窗口文档，客户端精确子串检索（含 keyword 长值内嵌）。
			docs := roundDocs
			roundHits := 0
			for _, d := range docs {
				raw, _ := json.Marshal(d)
				for _, v := range item.values {
					if testkit.ContainsCanary(raw, v) {
						roundHits++
					}
				}
			}
			if roundHits != 0 {
				t.Fatalf("GC46 %s 在本轮日志命中 %d 处（值不回显）", item.name, roundHits)
			}
			// ② 全索引扫（高熵值；OTP 除外）。
			globalHits := 0
			if !item.skipGlobal {
				gv := item.globalValues
				if len(gv) == 0 {
					gv = item.values
				}
				for _, v := range gv {
					n, err := kit.ESCanarySearch(ctx, v)
					if err != nil {
						t.Fatalf("GC46 %s 全索引检索: %v", item.name, err)
					}
					globalHits += n
				}
				if globalHits != 0 {
					t.Fatalf("GC46 %s 在全索引日志命中 %d 处（值不回显）", item.name, globalHits)
				}
			}
			// ③ 证据层：本轮证据目录全部文件精确检索。
			evidenceHits, files := scanEvidenceDir(t, kit.Cfg.EvidenceDir, item.values)
			if evidenceHits != 0 {
				t.Fatalf("GC46 %s 在证据文件命中 %d 处（值不回显）", item.name, evidenceHits)
			}
			if err := kit.SaveState(testkit.StateCurrent, "gc46_canary", item.name, map[string]any{
				"verdict": "PASS", "round_docs_checked": len(docs), "global_hits": globalHits,
				"global_skipped": item.skipGlobal, "evidence_files_scanned": files, "evidence_hits": evidenceHits,
			}); err != nil {
				t.Fatalf("写 canary 证据: %v", err)
			}
		})
	}

	// ---- 负向①：SSR 页面访问不进 logs-audit-*（不得带 action 进入 365 天索引）----
	t.Run("ssr_page_not_in_audit_index", func(t *testing.T) {
		// 正向 marker：随后的 gateway 自有 401 确已落 auth_failed——证明 filebeat 已推进过 SSR 访问时点，
		// 负向不是「ES 还没收到」的假象。
		markerResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/dashboard",
			Header: http.Header{"Accept": []string{"application/json"}},
		})
		if err != nil {
			t.Fatalf("正向 marker 请求: %v", err)
		}
		testkit.ExpectStatus(t, markerResp, http.StatusUnauthorized)
		if _, err := kit.WaitAuditLog(ctx, "SSR 负向的正向 marker", markerResp.RequestTraceID, map[string]string{
			"trace_id": markerResp.RequestTraceID, "service": "gateway", "action": "auth_failed",
		}, s.since, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("正向 marker 未成立，负向断言无意义: %v", err)
		}
		// 再留一个固定有界窗口覆盖 filebeat 乱序（同 resilience expectNoAuditForReplay 口径）。
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(2 * time.Second):
		}
		docs, err := kit.ESAuditSearch(ctx, map[string]string{"trace_id": ssrResp.RequestTraceID}, s.since, 100)
		if err != nil {
			t.Fatalf("检索 SSR 审计: %v", err)
		}
		if len(docs) != 0 {
			t.Fatalf("SSR 页面访问不得产生 logs-audit-* 行, got %d", len(docs))
		}
		appDocs, err := kit.ESAppSearch(ctx, map[string]string{"trace_id": ssrResp.RequestTraceID}, s.since, 100)
		if err != nil {
			t.Fatalf("检索 SSR 应用日志: %v", err)
		}
		if err := kit.SaveState(testkit.StateCurrent, "gc46_ssr_not_audit", ssrResp.RequestTraceID, map[string]any{
			"audit_hits": 0, "app_hits": len(appDocs), "positive_marker": markerResp.RequestTraceID,
		}); err != nil {
			t.Fatalf("写 SSR 负向证据: %v", err)
		}
	})

	// ---- 负向②：本轮原始邮箱在日志中命中=0，只出现掩码形态（L21 MaskEmail）----
	t.Run("raw_emails_absent_masked_present", func(t *testing.T) {
		for _, email := range []string{s.customer.Email, s.sales.Email, s.admin.Email} {
			n, err := kit.ESCanarySearch(ctx, email)
			if err != nil {
				t.Fatalf("原始邮箱全索引检索: %v", err)
			}
			if n != 0 {
				t.Fatalf("本轮原始邮箱在日志命中 %d 处（邮箱不回显）", n)
			}
		}
		// 本轮窗口文档客户端精确检索（keyword 长值内嵌盲区补齐）。
		for _, d := range roundDocs {
			raw, _ := json.Marshal(d)
			for _, email := range []string{s.customer.Email, s.sales.Email, s.admin.Email} {
				if testkit.ContainsCanary(raw, email) {
					t.Fatalf("本轮原始邮箱在窗口日志命中（邮箱不回显）")
				}
			}
		}
		// 掩码形态阳性对照：otp_send 审计 user_id 即掩码邮箱（L21），证明邮箱以掩码入日志而非整体缺席。
		masked := testkit.MaskEmailInString(s.customer.Email)
		n, err := kit.ESCanarySearch(ctx, masked)
		if err != nil {
			t.Fatalf("掩码形态检索: %v", err)
		}
		if n == 0 {
			t.Fatalf("掩码形态未出现——邮箱掩码断言失去阳性对照")
		}
		if err := kit.SaveState(testkit.StateCurrent, "gc46_email_masking", kit.RunID, map[string]any{
			"raw_emails_checked": 3, "raw_hits": 0, "masked_present_hits": n,
		}); err != nil {
			t.Fatalf("写邮箱掩码证据: %v", err)
		}
	})

	// ---- app 索引按 trace 检索的阳性对照：WS 建连日志（notify 建连日志带 trace_id）----
	t.Run("app_log_trace_correlation_positive", func(t *testing.T) {
		// WS 握手 trace 由 notify 服务端生成（不经 gateway 注入），按窗口检索建连日志并取其 trace_id，
		// 再按该 trace 精确检索命中——证明 logs-app-* 的 trace 关联真实可用（OBS-001 ③ 的 app 侧对照）。
		var connTrace string
		err := kit.Eventually(ctx, "WS 建连应用日志", kit.RunID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
			// msg 是 text 字段（无 keyword 子字段），term 整句不命中——按 service 过滤后客户端筛 msg。
			docs, err := kit.ESAppSearch(ctx, map[string]string{"service": "notify-svc"}, testStart, 500)
			if err != nil {
				return false, "", err
			}
			for _, d := range docs {
				if d["msg"] != "ws: connection established" {
					continue
				}
				if tid, _ := d["trace_id"].(string); tid != "" {
					connTrace = tid
					return true, tid, nil
				}
			}
			return false, fmt.Sprintf("hits=%d 无带 trace 的建连日志", len(docs)), nil
		})
		if err != nil {
			t.Fatalf("WS 建连日志阳性对照: %v", err)
		}
		docs, err := kit.ESAppSearch(ctx, map[string]string{"trace_id": connTrace}, testStart, 100)
		if err != nil || len(docs) == 0 {
			t.Fatalf("按建连 trace 检索 app 日志应命中: hits=%d err=%v", len(docs), err)
		}
		if err := kit.SaveState(testkit.StateCurrent, "gc46_app_trace_positive", connTrace, map[string]any{
			"app_hits": len(docs),
		}); err != nil {
			t.Fatalf("写 app 对照证据: %v", err)
		}
	})

	// ---- L18 检索登记（本用例触发的 action，供 zz_l18 对账）----
	registerAudit := s.waitAuditByTrace(t, "注册审计", s.customer.RegisterTraceID, "user-svc", "register")
	expectAuditField(t, registerAudit, "result", "success")
	mustSave(t, kit, "user-svc", "register", map[string]string{"trace_id": s.customer.RegisterTraceID}, "success")
	loginAudit := s.waitAuditByTrace(t, "登录审计", loginResp.RequestTraceID, "user-svc", "login")
	expectAuditField(t, loginAudit, "result", "success")
	mustSave(t, kit, "user-svc", "login", map[string]string{"trace_id": loginResp.RequestTraceID}, "success")
	// otp_send 审计：trace 从本用例请求证据取（注册流程的 OTP 发送请求）。
	otpTrace := findRequestTrace(t, kit, "/api/v1/auth/otp/send")
	otpAudit := s.waitAuditByTrace(t, "OTP 发送审计", otpTrace, "user-svc", "otp_send")
	expectAuditField(t, otpAudit, "user_id", testkit.MaskEmailInString(s.customer.Email))
	mustSave(t, kit, "user-svc", "otp_send", map[string]string{"trace_id": otpTrace}, "success")
	salesAssign := s.waitAuditByTrace(t, "销售分配审计", s.customer.RegisterTraceID, "user-svc", "sales_assign")
	expectAuditField(t, salesAssign, "result", "success")
	mustSave(t, kit, "user-svc", "sales_assign", map[string]string{"trace_id": s.customer.RegisterTraceID}, "success")
	issueCert := s.waitAuditByTrace(t, "证书签发审计", s.customer.RegisterTraceID, "ca-svc", "issue_cert")
	expectAuditField(t, issueCert, "result", "success")
	mustSave(t, kit, "ca-svc", "issue_cert", map[string]string{"trace_id": s.customer.RegisterTraceID}, "success")
	// staff_manage / change_password：本轮 admin 员工创建与首登改密（resource/user_id 定位）。
	staffAudit, err := kit.WaitAuditLog(ctx, "员工管理审计", s.admin.UserID, map[string]string{
		"resource": "user:" + s.admin.UserID, "service": "user-svc", "action": "staff_manage",
	}, s.since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("staff_manage 审计: %v", err)
	}
	mustSave(t, kit, "user-svc", "staff_manage", map[string]string{"resource": "user:" + s.admin.UserID}, staffAudit[0]["result"].(string))
	changeAudit, err := kit.WaitAuditLog(ctx, "改密审计", s.admin.UserID, map[string]string{
		"user_id": s.admin.UserID, "service": "user-svc", "action": "change_password",
	}, s.since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("change_password 审计: %v", err)
	}
	mustSave(t, kit, "user-svc", "change_password", map[string]string{"user_id": s.admin.UserID}, changeAudit[0]["result"].(string))
	// product_create（setup 建产品）。
	prodAudit, err := kit.WaitAuditLog(ctx, "产品创建审计", s.product.ProductID, map[string]string{
		"resource": "product:" + s.product.ProductID, "service": "product-svc", "action": "product_create",
	}, s.since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("product_create 审计: %v", err)
	}
	mustSave(t, kit, "product-svc", "product_create", map[string]string{"resource": "product:" + s.product.ProductID}, prodAudit[0]["result"].(string))
	// 本用例的下单/签章链（create_order/create_payment/contract_render/submit_signature/sign_contract/notify_deliver/presign）。
	for _, want := range []struct {
		service, action string
		locator         map[string]string
		result          string
	}{
		{"order-svc", "create_order", map[string]string{"resource": "order:" + created.Order.OrderNo}, "success"},
		{"order-svc", "create_payment", map[string]string{"resource": "payment:" + created.PaymentNo}, "success"},
		// contract_render 审计落在下单 trace（创建时渲染冻结，CR5）；GET contract 是幂等回放，不再渲染。
		{"ca-svc", "contract_render", map[string]string{"trace_id": createResp.RequestTraceID}, "success"},
		{"order-svc", "submit_signature", map[string]string{"trace_id": signResp.RequestTraceID}, "signed"},
		{"ca-svc", "sign_contract", map[string]string{"trace_id": signResp.RequestTraceID}, "signed"},
		{"notify-svc", "notify_deliver", map[string]string{"trace_id": signResp.RequestTraceID, "type.keyword": "#6", "target_user_id.keyword": s.sales.UserID}, "success"},
		{"product-svc", "presign", map[string]string{"user_id": s.admin.UserID}, "success"},
	} {
		must := map[string]string{"service": want.service, "action": want.action}
		maps.Copy(must, want.locator)
		docs, err := kit.WaitAuditLog(ctx, want.service+"/"+want.action, orderID, must, s.since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("L18 检索 %s/%s: %v", want.service, want.action, err)
		}
		expectAuditField(t, docs[0], "result", want.result)
		mustSave(t, kit, want.service, want.action, must, want.result)
	}
}

// mustSave 登记 L18 检索（失败即 Fatal）。
func mustSave(t *testing.T, kit *testkit.Kit, service, action string, locator map[string]string, result string) {
	t.Helper()
	if err := saveL18Retrieval(kit, service, action, locator, result); err != nil {
		t.Fatalf("登记 L18 %s/%s: %v", service, action, err)
	}
}

// collectDocs 收集本轮定位文档：各敏感操作 trace 的 app+audit 文档 + 用例执行窗口的 app+audit 文档。
// 窗口命中数达到 size 上限即失败（可能截断，不得静默漏检）。
func collectDocs(t *testing.T, s *obSetup, traces []string, windowStart time.Time) []map[string]any {
	t.Helper()
	const size = 10000
	var out []map[string]any
	add := func(docs []map[string]any, err error, what string, limit int) {
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := checkDocCount(what, len(docs), limit); err != nil {
			t.Fatal(err)
		}
		out = append(out, docs...)
	}
	for _, tr := range traces {
		if tr == "" {
			continue
		}
		docs, err := s.kit.ESAppSearch(s.ctx, map[string]string{"trace_id": tr}, s.since, 500)
		add(docs, err, "app trace 检索", 500)
		docs, err = s.kit.ESAuditSearch(s.ctx, map[string]string{"trace_id": tr}, s.since, 500)
		add(docs, err, "audit trace 检索", 500)
	}
	docs, err := s.kit.ESAppSearch(s.ctx, nil, windowStart, size)
	add(docs, err, "app 窗口检索", size)
	docs, err = s.kit.ESAuditSearch(s.ctx, nil, windowStart, size)
	add(docs, err, "audit 窗口检索", size)
	return out
}

func checkDocCount(what string, got, limit int) error {
	if got >= limit {
		return fmt.Errorf("%s 命中达上限 %d（可能截断，须收窄窗口）", what, limit)
	}
	return nil
}

// scanEvidenceDir 精确检索证据目录全部文件中的 canary 值，返回命中数与文件数。
func scanEvidenceDir(t *testing.T, dir string, values []string) (int, int) {
	t.Helper()
	hits, files := 0, 0
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		for _, v := range values {
			if testkit.ContainsCanary(data, v) {
				hits++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫证据目录: %v", err)
	}
	if files == 0 {
		t.Fatalf("证据目录为空（canary 检索无意义）")
	}
	return hits, files
}

// urlCredentialParams 从预签名 URL 提取 X-Amz-Credential 与 X-Amz-Signature（S3 凭据载体）。
// 错误不回显原始 URL 或解析错误，避免签名参数进入测试日志。
func urlCredentialParams(rawURL string) (string, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", fmt.Errorf("预签名 URL 解析失败（URL 与错误详情不回显）")
	}
	q := u.Query()
	cred, sig := q.Get("X-Amz-Credential"), q.Get("X-Amz-Signature")
	if cred == "" || sig == "" {
		return "", "", fmt.Errorf("预签名 URL 缺 X-Amz-Credential/X-Amz-Signature")
	}
	return cred, sig, nil
}

// pemBodyLine 取 PEM 的首行 base64 体（全索引扫用——PEM 含换行，分析器按行 tokenize；
// 任何完整 PEM 泄露必含该行）。客户端精确检索仍用完整 PEM。
func pemBodyLine(t *testing.T, pemStr string) string {
	t.Helper()
	for line := range strings.SplitSeq(pemStr, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "-----") && len(line) >= 32 {
			return line
		}
	}
	t.Fatalf("PEM 无 base64 体行")
	return ""
}

// readEnvFile 只读解析 KEY=VALUE 形态的本地 .env（配置事实，非业务内部）。
// 与 compose 同口径：未加引号的值剥离内联注释（空白 + # 起），引号值取闭合引号内内容。
// canary 值必须等于服务实际使用的凭据——带上内联注释会使检索目标失真（假阴性）。
func readEnvFile(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("读配置 %s（环境准备不全）: %v", filepath.Base(path), err)
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') {
			if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
				v = v[1 : 1+end]
			}
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		} else if i := strings.Index(v, "\t#"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[strings.TrimSpace(k)] = v
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("读配置: %v", err)
	}
	return out
}

// envMust 取非空配置值（缺失即 Fatal，不回显值）。
func envMust(t *testing.T, env map[string]string, key string) string {
	t.Helper()
	v := env[key]
	if v == "" {
		t.Fatalf("配置缺 %s（环境准备不全）", key)
	}
	return v
}

// findRequestTrace 从本用例请求证据取指定路径最近一次请求的 trace ID。
func findRequestTrace(t *testing.T, kit *testkit.Kit, path string) string {
	t.Helper()
	f, err := os.Open(kit.RequestsEvidencePath())
	if err != nil {
		t.Fatalf("打开请求证据: %v", err)
	}
	defer func() { _ = f.Close() }()
	var trace string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		var rec struct {
			Path    string `json:"path"`
			TraceID string `json:"trace_id"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			continue
		}
		if rec.Path == path && rec.TraceID != "" {
			trace = rec.TraceID
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("读请求证据: %v", err)
	}
	if trace == "" {
		t.Fatalf("请求证据未找到 %s 的 trace", path)
	}
	return trace
}
