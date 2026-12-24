package journey

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.1 IDN-008（字段集精确断言 / 入参校验）。与 identity_admin_test.go 同域，因 800 行文件上限
// 再次拆分；文件名排在 identity_admin_test.go 之后、identity_test.go 之前，保持用例执行顺序不变。
// 作用对象均为本轮身份，引导管理员只作管理端入口。

func assertMapUTCTimes(t *testing.T, m map[string]any, required, optional []string) {
	t.Helper()
	for _, k := range required {
		s, ok := m[k].(string)
		if !ok {
			t.Fatalf("时间字段 %s 缺失或非字符串", k)
		}
		testkit.ExpectISO8601UTC(t, s)
	}
	for _, k := range optional {
		v, exists := m[k]
		if !exists {
			t.Fatalf("可空时间字段 %s 缺键", k)
		}
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			t.Fatalf("可空时间字段 %s 非字符串或 null", k)
		}
		testkit.ExpectISO8601UTC(t, s)
	}
}

// TestJourney_IDN008 字段集精确断言（封闭清单）与入参校验（region/language/country/弱口令）。
func TestJourney_IDN008(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	f := mustFactory(t, kit)
	bootstrap := mustBootstrap(t, kit)

	// challenge {nonce_id, nonce}。
	chResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/auth/challenge"})
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}
	testkit.ExpectStatus(t, chResp, http.StatusOK)
	var chMap map[string]any
	testkit.DecodeJSON(t, chResp, &chMap)
	testkit.ExpectExactKeys(t, chMap, "nonce_id", "nonce")

	// users/me 15 字段（注册响应 6 键在文末入参校验的正向对照上断言）。
	cust, _, err := testkit.RegisterCustomer(ctx, kit, f, "idn8cust", testkit.IdentitySpec{}, "")
	if err != nil {
		t.Fatalf("注册: %v", err)
	}
	meResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	testkit.ExpectStatus(t, meResp, http.StatusOK)
	var meMap map[string]any
	testkit.DecodeJSON(t, meResp, &meMap)
	testkit.ExpectExactKeys(t, meMap, "user_id", "email", "name", "role", "language", "country",
		"region_id", "region_name", "status", "must_change_password", "sales_id", "cert_id",
		"cert_status", "cert_issued_at", "created_at")
	assertMapUTCTimes(t, meMap, []string{"created_at"}, []string{"cert_issued_at"})

	// 登录/刷新响应字段集（U6）：登录 4 键、刷新 3 键（token 必需但不入证据）。
	loginBody, _ := json.Marshal(map[string]string{"email": cust.Email, "password": cust.PasswordValue()})
	loginResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: loginBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("登录: %v", err)
	}
	testkit.ExpectStatus(t, loginResp, http.StatusOK)
	var loginMap map[string]any
	testkit.DecodeJSON(t, loginResp, &loginMap)
	testkit.ExpectExactKeys(t, loginMap, "access_token", "refresh_token", "expires_in", "must_change_password")
	_, refresh, err := testkit.DecodeTokens(loginResp)
	if err != nil {
		t.Fatalf("解码登录: %v", err)
	}
	refResp, err := testkit.RefreshRaw(ctx, kit, refresh)
	if err != nil {
		t.Fatalf("刷新: %v", err)
	}
	testkit.ExpectStatus(t, refResp, http.StatusOK)
	var refMap map[string]any
	testkit.DecodeJSON(t, refResp, &refMap)
	testkit.ExpectExactKeys(t, refMap, "access_token", "refresh_token", "expires_in")

	// 客户列表项/详情/换绑响应 10 字段（U16/U17）。
	custListResp, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/customers?page_size=5"})
	if err != nil {
		t.Fatalf("客户列表: %v", err)
	}
	testkit.ExpectStatus(t, custListResp, http.StatusOK)
	var custList struct {
		Items []map[string]any `json:"items"`
	}
	testkit.DecodeJSON(t, custListResp, &custList)
	if len(custList.Items) == 0 {
		t.Fatalf("客户列表为空")
	}
	testkit.ExpectExactKeys(t, custList.Items[0], "user_id", "email", "name", "region_id", "country",
		"language", "status", "sales_id", "sales_bound_at", "created_at")
	assertMapUTCTimes(t, custList.Items[0], []string{"created_at"}, []string{"sales_bound_at"})
	// 客户详情（U16）同 10 键。
	custDetailResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/admin/customers/" + cust.UserID, BusinessID: cust.UserID,
	})
	if err != nil {
		t.Fatalf("客户详情: %v", err)
	}
	testkit.ExpectStatus(t, custDetailResp, http.StatusOK)
	var custDetail map[string]any
	testkit.DecodeJSON(t, custDetailResp, &custDetail)
	testkit.ExpectExactKeys(t, custDetail, "user_id", "email", "name", "region_id", "country",
		"language", "status", "sales_id", "sales_bound_at", "created_at")
	assertMapUTCTimes(t, custDetail, []string{"created_at"}, []string{"sales_bound_at"})

	// 员工列表/详情 12 字段 + options 3 字段（U18）。
	emp, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "inspector", "idn8emp", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("创建员工: %v", err)
	}
	empGetResp, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/employees/" + emp.UserID, BusinessID: emp.UserID})
	if err != nil {
		t.Fatalf("员工详情: %v", err)
	}
	testkit.ExpectStatus(t, empGetResp, http.StatusOK)
	var empMap map[string]any
	testkit.DecodeJSON(t, empGetResp, &empMap)
	testkit.ExpectExactKeys(t, empMap, "user_id", "email", "name", "role", "employee_no", "region_id",
		"country", "language", "status", "must_change_password", "disabled_at", "created_at")
	assertMapUTCTimes(t, empMap, []string{"created_at"}, []string{"disabled_at"})
	// 员工列表项与详情同为 12 键结构（列表 SA 独占）。
	empListResp, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/employees?page_size=5"})
	if err != nil {
		t.Fatalf("员工列表: %v", err)
	}
	testkit.ExpectStatus(t, empListResp, http.StatusOK)
	var empList struct {
		Items []map[string]any `json:"items"`
	}
	testkit.DecodeJSON(t, empListResp, &empList)
	if len(empList.Items) == 0 {
		t.Fatalf("员工列表为空")
	}
	testkit.ExpectExactKeys(t, empList.Items[0], "user_id", "email", "name", "role", "employee_no", "region_id",
		"country", "language", "status", "must_change_password", "disabled_at", "created_at")
	assertMapUTCTimes(t, empList.Items[0], []string{"created_at"}, []string{"disabled_at"})

	// 销售绑定响应（U17 PUT /sales，200 回带变更后客户项）同 10 键。另建本轮销售作绑定目标；用例结束
	//（含中途失败）经 /status 禁用，避免残留 active 销售影响后续用例的语言自检与自动分配。
	salesEmp, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "sales", "idn8sales", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("创建销售: %v", err)
	}
	t.Cleanup(func() {
		disBody, _ := json.Marshal(map[string]string{"status": "disabled"})
		r, err := bootstrap.Do(context.Background(), testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + salesEmp.UserID + "/status", Body: disBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: salesEmp.UserID,
		})
		status := 0
		if r != nil {
			status = r.Status
		}
		if err != nil || status != http.StatusOK {
			t.Errorf("清理禁用销售 idn8sales 失败: err=%v status=%d", err, status)
		}
	})
	bindBody, _ := json.Marshal(map[string]string{"sales_id": salesEmp.UserID})
	bindResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/admin/customers/" + cust.UserID + "/sales", Body: bindBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID,
	})
	if err != nil {
		t.Fatalf("销售绑定: %v", err)
	}
	testkit.ExpectStatus(t, bindResp, http.StatusOK)
	var bindMap map[string]any
	testkit.DecodeJSON(t, bindResp, &bindMap)
	testkit.ExpectExactKeys(t, bindMap, "user_id", "email", "name", "region_id", "country",
		"language", "status", "sales_id", "sales_bound_at", "created_at")
	assertMapUTCTimes(t, bindMap, []string{"created_at"}, []string{"sales_bound_at"})
	if bindMap["user_id"] != cust.UserID || bindMap["sales_id"] != salesEmp.UserID || bindMap["sales_bound_at"] == nil {
		t.Fatalf("销售绑定响应快照不符: user_id=%v sales_id=%v trace=%s", bindMap["user_id"], bindMap["sales_id"], bindResp.RequestTraceID)
	}
	optResp, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/employees/options?role=inspector"})
	if err != nil {
		t.Fatalf("员工 options: %v", err)
	}
	testkit.ExpectStatus(t, optResp, http.StatusOK)
	var optList []map[string]any
	testkit.DecodeJSON(t, optResp, &optList)
	if len(optList) == 0 {
		t.Fatalf("options 为空")
	}
	testkit.ExpectExactKeys(t, optList[0], "user_id", "name", "employee_no")

	// 供应商详情 9 字段 + 标签写端点 {"tags":[…]}（U19/U9）。
	supEmail, _, supID := registerPendingSupplier(t, ctx, kit, f, "idn8sup")
	if !strings.Contains(strings.ToLower(supEmail), strings.ToLower(kit.RunID)) {
		t.Fatalf("供应商邮箱应含本轮 RunID（去真实化，纪律 3）: %s", testkit.MaskEmailInString(supEmail))
	}
	approveResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + supID + "/approve", BusinessID: supID,
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	testkit.ExpectStatus(t, approveResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, approveResp)
	supDetailResp, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/suppliers/" + supID, BusinessID: supID})
	if err != nil {
		t.Fatalf("供应商详情: %v", err)
	}
	testkit.ExpectStatus(t, supDetailResp, http.StatusOK)
	var supMap map[string]any
	testkit.DecodeJSON(t, supDetailResp, &supMap)
	testkit.ExpectExactKeys(t, supMap, "user_id", "email", "name", "country", "region_id", "language",
		"status", "created_at", "tags")
	assertMapUTCTimes(t, supMap, []string{"created_at"}, nil)
	tagBody, _ := json.Marshal(map[string]any{"category": "porcelain", "quality_standard": 1})
	tagResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + supID + "/tags", Body: tagBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: supID,
	})
	if err != nil {
		t.Fatalf("标签写: %v", err)
	}
	testkit.ExpectStatus(t, tagResp, http.StatusOK)
	var tagMap map[string]any
	testkit.DecodeJSON(t, tagResp, &tagMap)
	testkit.ExpectExactKeys(t, tagMap, "tags")

	// 入参校验（E10⑱）：对照式归因。同一邮箱、同一封 OTP，三份请求体只把被测字段（region_id / language /
	// country）换成非法值，其余字段全部合法（真实 2048 位密钥、每次新 challenge、正确 PoP）。服务端值域校验
	// 先于 OTP 核验与 nonce 消费，被拒的请求不消耗 OTP——最后用全合法体拿到 201 作正向对照，证明上面三个
	// 400 只能归因于被测字段。原写法公钥/验证码/签名全是占位值，任何原因的 400 都能让断言通过。
	// 三个校验文案未在 E10 登记，只锁 HTTP/code；201 响应用于注册响应 6 键断言（§9.1）。
	ctlKey, err := testkit.GenerateRSAKey(2048)
	if err != nil {
		t.Fatalf("生成对照 RSA: %v", err)
	}
	ctlPub, err := testkit.PublicKeySPKIPEM(&ctlKey.PublicKey)
	if err != nil {
		t.Fatalf("导出对照公钥: %v", err)
	}
	ctlEmail := strings.ToLower(f.Email("idn8ctl"))
	ctlCode := issueRegisterOTP(t, ctx, kit, ctlEmail)
	registerWith := func(over map[string]any) *testkit.RawResponse {
		t.Helper()
		nonceID, nonce := getChallenge(t, ctx, kit)
		sig, err := testkit.PoPSign(ctlKey, ctlEmail, ctlPub, nonce)
		if err != nil {
			t.Fatalf("对照 PoP 签名: %v", err)
		}
		bodyMap := map[string]any{
			"email": ctlEmail, "password": f.Password(), "name": "E2E idn8 control",
			"country": f.Country(), "region_id": f.Region(), "language": f.Language(),
			"public_key_pem": ctlPub, "role": "customer", "code": ctlCode,
			"nonce_id": nonceID, "pop_signature": sig,
		}
		for k, v := range over {
			bodyMap[k] = v
		}
		body, _ := json.Marshal(bodyMap)
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/auth/register", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}},
		})
		if err != nil {
			t.Fatalf("入参校验注册（over=%v）: %v", over, err)
		}
		return resp
	}
	for _, over := range []map[string]any{{"region_id": 10}, {"language": "xx"}, {"country": "ZZZ"}} {
		testkit.ExpectError(t, registerWith(over), testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	}
	// 员工创建的 region/language/country 非法值同样逐项 400。
	for _, over := range []map[string]any{{"region_id": 10}, {"language": "xx"}, {"country": "ZZZ"}} {
		fields := map[string]any{
			"email": f.Email("idn8empbad"), "password": f.Password(), "name": "x", "employee_no": f.EmployeeNo(),
			"role": "sales", "language": "zh", "region_id": 1, "country": "CN",
		}
		for k, v := range over {
			fields[k] = v
		}
		body, _ := json.Marshal(fields)
		r, err := bootstrap.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}},
		})
		if err != nil {
			t.Fatalf("员工入参校验请求: %v", err)
		}
		testkit.ExpectError(t, r, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	}

	weakMessages := []string{
		"password too weak: 10-128 characters containing letters and digits",
		"password must be 10-128 characters and contain letters and digits",
	}
	weakReg := registerWith(map[string]any{"password": "short"})
	testkit.ExpectError(t, weakReg, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001, MessageAnyOf: weakMessages})

	// 正向对照放在所有注册负向之后：同邮箱同 OTP 的全合法体仍须 201，证明前述 400 未消耗 OTP。
	okResp := registerWith(nil)
	testkit.ExpectStatus(t, okResp, http.StatusCreated)
	var regMap map[string]any
	testkit.DecodeJSON(t, okResp, &regMap)
	testkit.ExpectExactKeys(t, regMap, "user_id", "role", "status", "cert_id", "sales_id", "sales_bind_fallback")

	// 弱口令 → 400 E10⑱（员工创建入口同义文案）。
	weakBody, _ := json.Marshal(map[string]any{
		"email": f.Email("idn8weak"), "password": "short", "name": "x", "employee_no": f.EmployeeNo(),
		"role": "sales", "language": "zh", "region_id": 1, "country": "CN",
	})
	weakResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/employees", Body: weakBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("弱口令员工创建: %v", err)
	}
	testkit.ExpectError(t, weakResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001, MessageAnyOf: weakMessages})
}
