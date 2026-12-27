package contract

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.5 安全基线（落位 ./contract 的 ①②③④⑥ 与 ⑤ 的对象键/匿名读/登记行缺失、⑦ 的单用户上限）。
// ③ 伪造 XFF 与 ④ 暴露边界在 gateway_test.go / ratelimit_test.go；⑤ 的预签名过期在 journey 末尾（已 PASS）、
// 用途/角色归属 403 在 ./timetravel；⑦ 的实例上限在 ./disruptive。

// TestContract_SecurityJWTForgery 安全基线①：每个向量分别锁定 E10⑦ 的四条文案，REST 与 WS 握手同口径。
func TestContract_SecurityJWTForgery(t *testing.T) {
	s := setupLight(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	s.ensureDisposable(t)
	forger, err := testkit.NewTokenForger(kit.Cfg.JWTSecret)
	if err != nil {
		t.Fatalf("JWT forger: %v", err)
	}
	uid := fx.CustomerA.UserID

	// 四条文案分组（不得合并成一个宽松断言）。
	t.Run("rest_missing_and_empty", func(t *testing.T) {
		resp := s.doAnon(t, http.MethodGet, "/api/v1/users/me", nil, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
		})
		// 空 token 分支：HTTP 头值的首尾空白会被 net/textproto 修剪，"Bearer " 到达服务端即 "Bearer"，
		// 落 E10⑦ 的格式错分支（不是空 token 分支）。空 token 分支由 WS 握手的 token query 承载（见下）。
		resp = s.doAnonHdr(t, http.MethodGet, "/api/v1/users/me", nil, "",
			http.Header{"Authorization": []string{"Bearer "}})
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "invalid authorization header format",
		})
	})

	t.Run("rest_bad_format", func(t *testing.T) {
		for _, h := range []string{"Basic abc", "Bearer", "Token abc.def.ghi"} {
			resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/users/me", nil, "",
				http.Header{"Authorization": []string{h}})
			testkit.ExpectError(t, resp, testkit.ErrorWant{
				HTTP: http.StatusUnauthorized, Code: 40100, Message: "invalid authorization header format",
			})
		}
	})

	vectors := []struct {
		name string
		tok  func() (string, error)
	}{
		{"alg_none", func() (string, error) { return forger.AlgNone(uid) }},
		{"wrong_alg_hs384", func() (string, error) { return forger.WrongAlg(uid) }},
		{"wrong_signature", func() (string, error) { return forger.WrongSignature(uid) }},
		{"expired", func() (string, error) { return forger.Expired(uid) }},
		{"wrong_issuer", func() (string, error) { return forger.WrongIssuer(uid) }},
		{"wrong_audience", func() (string, error) { return forger.WrongAudience(uid) }},
		{"wrong_token_type", func() (string, error) { return forger.WrongTokenType(uid) }},
		{"future_iat", func() (string, error) { return forger.FutureIat(uid) }},
		{"kid_k0_routing", func() (string, error) { return forger.KidPrev(uid) }},
	}

	t.Run("rest_invalid_or_expired", func(t *testing.T) {
		for _, v := range vectors {
			t.Run(v.name, func(t *testing.T) {
				tok, err := v.tok()
				if err != nil {
					t.Fatalf("构造向量: %v", err)
				}
				resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/users/me", nil, "",
					http.Header{"Authorization": []string{"Bearer " + tok}})
				testkit.ExpectError(t, resp, testkit.ErrorWant{
					HTTP: http.StatusUnauthorized, Code: 40100, Message: "invalid or expired token",
				})
			})
		}
	})

	t.Run("rest_revoked", func(t *testing.T) {
		cust := s.res.dispCustomer
		oldToken := cust.AccessTokenValue()
		if err := cust.Logout(ctx); err != nil {
			t.Fatalf("登出: %v", err)
		}
		resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/users/me", nil, "",
			http.Header{"Authorization": []string{"Bearer " + oldToken}})
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked",
		})
	})

	// E10⑦ 空 token 分支：HTTP 头值修剪使其在 REST 侧不可达，故以 WS `?token=` 真实拨号断言。
	t.Run("ws_empty_and_missing_token", func(t *testing.T) {
		status, body, err := testkit.WSHandshakeRejection(ctx, kit.Cfg.WSURL, "")
		if err != nil {
			t.Fatalf("空 token 握手: %v", err)
		}
		expectWSHandshakeError(t, status, body, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
		})
		// 完全不带 token query 同口径。
		noTok := strings.Split(kit.Cfg.WSURL, "?")[0]
		status, body, err = testkit.WSHandshakeRejection(ctx, noTok, "")
		if err != nil {
			t.Fatalf("缺 token 握手: %v", err)
		}
		expectWSHandshakeError(t, status, body, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
		})
	})

	// WS 握手同口径（N2 与 M4 共用同一验签面）。
	t.Run("ws_handshake_same_vectors", func(t *testing.T) {
		for _, v := range vectors {
			t.Run(v.name, func(t *testing.T) {
				tok, err := v.tok()
				if err != nil {
					t.Fatalf("构造向量: %v", err)
				}
				status, body, err := testkit.WSHandshakeRejection(ctx, kit.Cfg.WSURL, tok)
				if err != nil {
					t.Fatalf("WS 握手: %v", err)
				}
				expectWSHandshakeError(t, status, body, testkit.ErrorWant{
					HTTP: http.StatusUnauthorized, Code: 40100, Message: "invalid or expired token",
				})
			})
		}
		// 吊销 token 的 WS 握手。
		cust := s.res.dispCustomer2
		oldToken := cust.AccessTokenValue()
		if err := cust.Logout(ctx); err != nil {
			t.Fatalf("登出: %v", err)
		}
		status, body, err := testkit.WSHandshakeRejection(ctx, kit.Cfg.WSURL, oldToken)
		if err != nil {
			t.Fatalf("WS 握手: %v", err)
		}
		expectWSHandshakeError(t, status, body, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked",
		})
	})
}

// TestContract_SSROutputSafety 安全基线②：GW9a⑤ 必测向量经真实 gateway 渲染后被剥离，正文文本保留；
// 产品 REST 出库仍为原文（净化只在渲染端，PR2）。
func TestContract_SSROutputSafety(t *testing.T) {
	s := setupLight(t)
	ctx, kit := s.ctx, s.kit

	const plainText = "E2E-SAFETY-TEXT 陶瓷餐具 🍽️"
	desc := plainText + ` <script>alert(1)</script>` +
		` <img src=x onerror=alert(2)>` +
		` <a href="javascript:alert(3)">link</a>` +
		` <img src="data:image/png;base64,AAAA">` +
		` <iframe src="https://evil.invalid"></iframe><object data="x"></object><embed src="x">` +
		` <p style="color:red" id="evil" name="evil">styled</p>` +
		` <form action="/x"><input name="y"></form>`

	pf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
		Category: "bone-china", Pattern: "ct-xss-" + s.f.ClientMsgID(), Description: desc,
		Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "15.00", Moq: 1}},
	})
	if err != nil {
		t.Fatalf("创建产品: %v", err)
	}
	if err := testkit.SetProductStatus(ctx, kit, s.admin, pf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架: %v", err)
	}

	t.Run("rest_returns_raw", func(t *testing.T) {
		resp := s.doAnon(t, http.MethodGet, "/api/v1/products/"+pf.ProductID, nil, pf.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if mapOf(t, resp)["description"] != desc {
			t.Fatal("产品 REST 出库须为原文（净化只在渲染端，PR2 / GW9a⑤）")
		}
	})

	t.Run("html_strips_vectors_keeps_text", func(t *testing.T) {
		resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/products/"+pf.ProductID, nil, pf.ProductID,
			http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, resp, http.StatusOK)
		body := string(resp.Body)
		// 只对本轮 description 区块执行完整 GW9a⑤ 检查，避免 base 布局的合法脚本/表单干扰。
		// testkit 按标签与属性边界逐项覆盖 script、事件属性、javascript:/data: URL、
		// iframe/object/embed、style/id/name、form/input；正文另作保留断言。
		rendered := htmlSection(t, body, "description")
		testkit.ExpectHTMLSanitized(t, rendered)
		testkit.ExpectTextPreserved(t, rendered, plainText)
		t.Logf("GW9a⑤ 必测向量 %d 族全部剥离，正文保留", len(testkit.XSSVectorNames()))
	})
}

// TestContract_UploadSecurity 安全基线⑤（contract 部分）：对象键由服务端生成、私有桶匿名读被拒、
// 下载登记行缺失 404（后者在 rest_order 已断言，此处绑定）。
func TestContract_UploadSecurity(t *testing.T) {
	s := setupContract(t)
	ctx, kit := s.ctx, s.kit

	t.Run("object_key_server_generated", func(t *testing.T) {
		// 客户端不得指定对象键：预签名请求体只含 bucket/product_id/kind/content_type，
		// 返回的 object_key 由服务端生成且每次签发为新键。
		// 预签名预算占用须逐次释放；释放失败会让后续签发因预算耗尽而失败并掩盖真实原因。
		release := func() {
			t.Helper()
			if err := testkit.ReleasePresign(kit.Budget, s.admin.UserID); err != nil {
				t.Fatalf("释放预签名预算: %v", err)
			}
		}
		p1, err := testkit.PresignMedia(ctx, kit, s.admin, "product-media", s.res.product.ProductID, "gallery", "image/jpeg")
		if err != nil {
			t.Fatalf("预签名 1: %v", err)
		}
		release()
		p2, err := testkit.PresignMedia(ctx, kit, s.admin, "product-media", s.res.product.ProductID, "gallery", "image/jpeg")
		if err != nil {
			t.Fatalf("预签名 2: %v", err)
		}
		release()
		if p1.ObjectKey == "" || p2.ObjectKey == "" || p1.ObjectKey == p2.ObjectKey {
			t.Fatal("对象键须由服务端生成且每次签发为新键（天然非幂等）")
		}
		if !strings.Contains(p1.ObjectKey, kit.RunID) && !strings.Contains(p1.ObjectKey, s.res.product.ProductID) {
			t.Logf("对象键不含 RunID/产品 ID（服务端自有命名口径）: 长度=%d", len(p1.ObjectKey))
		}
		// 试图在预签名请求体注入 object_key 不被采纳（服务端仍自行生成）。
		body := map[string]any{
			"bucket": "product-media", "product_id": s.res.product.ProductID,
			"kind": "gallery", "content_type": "image/jpeg", "object_key": "attacker/injected.jpg",
		}
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/media/presign", body, s.res.product.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		if m["object_key"] == "attacker/injected.jpg" {
			t.Fatal("客户端注入的 object_key 不得被采纳")
		}
		release()
	})

	t.Run("private_bucket_anonymous_read_denied", func(t *testing.T) {
		probe, err := kit.ProbeClient("http://localhost:9000")
		if err != nil {
			t.Fatalf("S3 探针: %v", err)
		}
		// order-media 私有桶：匿名 GET 一律被拒（不存在对象也不得泄露存在性）。
		resp, err := probe.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/order-media/" + s.res.galleryKey,
		})
		if err != nil {
			t.Fatalf("匿名读: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusForbidden)
		if !strings.Contains(string(resp.Body), "AccessDenied") {
			t.Fatal("私有桶匿名读须返回 AccessDenied，不能接受对象不存在造成的 404 假阴性")
		}
		// 对照：公开桶 product-media 匿名可读（证明上一步不是网络不通）。
		pub, err := probe.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/product-media/" + s.res.galleryKey,
		})
		if err != nil {
			t.Fatalf("公开桶匿名读: %v", err)
		}
		testkit.ExpectStatus(t, pub, http.StatusOK)
	})

	t.Run("post_deadline_branches_blocked", func(t *testing.T) {
		s.bindBlocked(t, "E2E-CT-SEC5-OWN", http.MethodGet, "/api/v1/orders/{id}/media/download", "./timetravel",
			"预签名 GET 的用途/角色归属校验 403 分支依赖 IN_PRODUCTION/QC_PASSED（阶段 12 回填）")
	})
}

// TestContract_MaliciousInput 安全基线⑥：注入样式串 / 超长 / 控制字符只得到 400 或正常结果，
// 不产生 5xx 与副作用。
func TestContract_MaliciousInput(t *testing.T) {
	s := setupContract(t)
	fx := s.fx

	payloads := []string{
		`' OR '1'='1`,
		`"; DROP TABLE users; --`,
		`{"$gt":""}`,
		`{"$ne":null}`,
		`../../etc/passwd`,
		`<script>alert(1)</script>`,
		strings.Repeat("A", 20000),
		"line1\x00\x01\x02line2",
		"正常中文'; UPDATE orders SET status='CANCELLED' WHERE '1'='1",
	}

	t.Run("login_email_injection", func(t *testing.T) {
		// 登录注入取 3 个代表向量，其余向量走查询参数与字段入口。
		// 这三个载荷都不是合法邮箱格式，服务端在参数绑定校验即拒（实测 400），
		// 不进入凭证校验、**不计入 U5 的 IP 凭证错误窗口**，故不消耗负向登录预算。
		// 若实现改为先查凭证再校验格式（返回 401/404），本断言会失败并暴露该口径变化。
		for _, p := range payloads[:3] {
			resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
				map[string]string{"email": p, "password": "whatever12345"}, "")
			if resp.Status >= 500 {
				t.Fatalf("恶意输入产生 5xx（长度=%d）: %d", len(p), resp.Status)
			}
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		}
	})

	t.Run("query_param_injection", func(t *testing.T) {
		for _, p := range []string{`' OR '1'='1`, `{"$gt":""}`, strings.Repeat("B", 5000), "a\x00b"} {
			// 控制字符须百分号编码后才构成合法 URL（客户端 url.Parse 会拒绝裸控制字符，
			// 那是客户端守卫、不是服务端行为）；编码后由服务端解码并处置。
			q := url.QueryEscape(p)
			resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?cursor="+q, nil, "")
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})

			resp = s.do(t, s.admin, http.MethodGet, "/api/v1/admin/customers?q="+q, nil, "")
			if resp.Status != http.StatusOK && resp.Status != http.StatusBadRequest {
				t.Fatalf("搜索注入应返回 200 或 400, got %d", resp.Status)
			}
			if resp.Status == http.StatusOK {
				// 本轮所有姓名/邮箱均不含这些恶意字面量；返回全量或放宽匹配即说明注入改变了查询语义。
				if got := intValue(t, mapOf(t, resp)["total"]); got != 0 {
					t.Fatalf("恶意搜索不得绕过过滤并返回其他用户, got total=%d", got)
				}
			} else {
				testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
			}
		}
	})

	t.Run("overlong_and_control_char_fields", func(t *testing.T) {
		before, err := fx.CustomerA.Me(s.ctx)
		if err != nil {
			t.Fatalf("读姓名基线: %v", err)
		}
		resp := s.do(t, fx.CustomerA, http.MethodPut, "/api/v1/users/me/name",
			map[string]string{"name": strings.Repeat("C", 20000)}, fx.CustomerA.UserID)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		after, err := fx.CustomerA.Me(s.ctx)
		if err != nil {
			t.Fatalf("回读超长请求后的姓名: %v", err)
		}
		if after.Name != before.Name {
			t.Fatal("超长姓名不得写入")
		}

		// U16 对姓名只约束 trim 后非空与 ≤128，控制字符可得到 200 或 400。
		// 200 时必须精确返回并落库该 name；400 时不得有写入。两种路径都不得影响其他业务状态。
		payload := "bad\x00\x01name"
		resp = s.do(t, fx.CustomerA, http.MethodPut, "/api/v1/users/me/name",
			map[string]string{"name": payload}, fx.CustomerA.UserID)
		changed := false
		t.Cleanup(func() {
			if !changed {
				return
			}
			restore := s.do(t, fx.CustomerA, http.MethodPut, "/api/v1/users/me/name",
				map[string]string{"name": before.Name}, fx.CustomerA.UserID)
			testkit.ExpectStatus(t, restore, http.StatusOK)
		})
		if resp.Status == http.StatusOK {
			changed = true
			if got := mapOf(t, resp)["name"]; got != payload {
				t.Fatalf("姓名变更响应不符: got %v", got)
			}
			after, err = fx.CustomerA.Me(s.ctx)
			if err != nil {
				t.Fatalf("回读控制字符姓名: %v", err)
			}
			if after.Name != payload {
				t.Fatal("200 姓名变更未按请求值落库")
			}
		} else {
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
			after, err = fx.CustomerA.Me(s.ctx)
			if err != nil {
				t.Fatalf("回读控制字符拒绝后的姓名: %v", err)
			}
			if after.Name != before.Name {
				t.Fatal("400 控制字符请求不得写入姓名")
			}
		}
	})
}

// TestContract_WSConnectionLimit 安全基线⑦（单用户部分）：同实例第 21 个连接握手 429。
// 实例上限须调小 WS_MAX_CONNECTIONS → ./disruptive。
func TestContract_WSConnectionLimit(t *testing.T) {
	s := setupLight(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx

	const singleUserLimit = 20
	conns := make([]*testkit.WSClient, 0, singleUserLimit)
	t.Cleanup(func() {
		for _, c := range conns {
			_ = c.Close()
		}
	})
	for i := 0; i < singleUserLimit; i++ {
		ws, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("第 %d 个连接应成功: %v", i+1, err)
		}
		conns = append(conns, ws)
	}
	// 第 21 个握手 429。
	status, _, err := testkit.WSHandshakeRejection(ctx, kit.Cfg.WSURL, fx.CustomerA.AccessTokenValue())
	if err != nil {
		t.Fatalf("第 21 个握手: %v", err)
	}
	if status != http.StatusTooManyRequests {
		t.Fatalf("单用户第 21 个连接应握手 429, got %d", status)
	}
	// 释放一个连接后新连接可建立（证明是上限而非永久封禁）。
	_ = conns[0].Close()
	conns = conns[1:]
	ws, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("释放后应可建连: %v", err)
	}
	conns = append(conns, ws)

	s.bindBlocked(t, "E2E-CT-SEC7-INSTANCE", http.MethodGet, "/ws/chat", "./disruptive",
		"实例上限 503 须调小 WS_MAX_CONNECTIONS（阶段 12 override）")
}
