package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPickUnboundLanguage(t *testing.T) {
	tests := []struct {
		name   string
		active map[string]bool
		want   string
	}{
		{"空环境取首个非 en", map[string]bool{}, "zh"},
		{"跳过 en 与已占用", map[string]bool{"en": true, "zh": true}, "es"},
		{"全部非 en 占用返回空", func() map[string]bool {
			m := map[string]bool{"en": true}
			for _, l := range Languages {
				m[l] = true
			}
			return m
		}(), ""},
		{"仅 en 占用仍可取 zh", map[string]bool{"en": true}, "zh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pickUnboundLanguage(tt.active); got != tt.want {
				t.Errorf("pickUnboundLanguage = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPickUnboundLanguageNeverEn(t *testing.T) {
	// 任意 active 集合下都不得返回 en（客户 D 须避开英语回退）。
	for _, l := range Languages {
		got := pickUnboundLanguage(map[string]bool{l: true})
		if got == "en" {
			t.Fatalf("pickUnboundLanguage 返回 en（active=%q）", l)
		}
	}
}

func TestFillSpecDefaults(t *testing.T) {
	f, err := NewFactory("run1")
	if err != nil {
		t.Fatal(err)
	}
	got := fillSpec(f, "custa", IdentitySpec{})
	if got.Name == "" || got.Language == "" || got.Country == "" || got.RegionID == 0 {
		t.Errorf("fillSpec 未补齐零值: %+v", got)
	}
	if !containsStr(Languages, got.Language) {
		t.Errorf("语言 %q 不在白名单", got.Language)
	}
	if got.RegionID < 1 || got.RegionID > 9 {
		t.Errorf("区域 %d 越界", got.RegionID)
	}
	// 显式值不被覆盖。
	explicit := fillSpec(f, "x", IdentitySpec{Name: "N", Language: "fr", RegionID: 3, Country: "CN"})
	if explicit.Name != "N" || explicit.Language != "fr" || explicit.RegionID != 3 || explicit.Country != "CN" {
		t.Errorf("fillSpec 覆盖了显式值: %+v", explicit)
	}
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestValidateMeViewUTC(t *testing.T) {
	issued := "2026-12-17T14:12:03.123Z"
	valid := &MeView{CreatedAt: "2026-12-17T14:12:03Z", CertIssuedAt: &issued}
	if err := validateMeView(valid); err != nil {
		t.Errorf("UTC users/me 应通过: %v", err)
	}
	badCreated := *valid
	badCreated.CreatedAt = "2026-12-17T22:12:03+08:00"
	if err := validateMeView(&badCreated); err == nil {
		t.Error("created_at 非 UTC 应拒绝")
	}
	badIssued := *valid
	badIssued.CertIssuedAt = &badCreated.CreatedAt
	if err := validateMeView(&badIssued); err == nil {
		t.Error("cert_issued_at 非 UTC 应拒绝")
	}
}

func TestValidateCustomerViewUTC(t *testing.T) {
	bound := "2026-12-17T14:12:03.123Z"
	valid := &CustomerView{CreatedAt: "2026-12-17T14:12:03Z", SalesBoundAt: &bound}
	if err := validateCustomerView(valid); err != nil {
		t.Errorf("UTC 客户详情应通过: %v", err)
	}
	badCreated := *valid
	badCreated.CreatedAt = "2026-12-17 14:12:03"
	if err := validateCustomerView(&badCreated); err == nil {
		t.Error("客户 created_at 非 ISO8601 UTC 应拒绝")
	}
	badBound := *valid
	badBound.SalesBoundAt = &badCreated.CreatedAt
	if err := validateCustomerView(&badBound); err == nil {
		t.Error("sales_bound_at 非 ISO8601 UTC 应拒绝")
	}
}

func TestValidateEmployeeViewUTC(t *testing.T) {
	disabled := "2026-12-17T14:12:03.123Z"
	valid := &EmployeeView{CreatedAt: "2026-12-17T14:12:03Z", DisabledAt: &disabled}
	if err := validateEmployeeView(valid); err != nil {
		t.Errorf("UTC 员工详情应通过: %v", err)
	}
	badDisabled := *valid
	badDisabled.DisabledAt = &disabled
	*badDisabled.DisabledAt = "2026-12-17T22:12:03+08:00"
	if err := validateEmployeeView(&badDisabled); err == nil {
		t.Error("disabled_at 非 UTC 应拒绝")
	}
}

func TestActorDoUnauthenticatedMasksEmail(t *testing.T) {
	a := &Actor{Email: "alice@example.invalid"}
	_, err := a.Do(context.Background(), RequestSpec{})
	if err == nil {
		t.Fatal("未登录 Actor.Do 应返回错误")
	}
	if strings.Contains(err.Error(), a.Email) || !strings.Contains(err.Error(), "a***@example.invalid") {
		t.Errorf("未登录错误未按口径掩码邮箱: %v", err)
	}
}

// TestCustomerEndpoints_TimeFieldValidation GetCustomer / BindCustomerSales 解码后须经 validateCustomerView
// （纪律 4）：非 UTC 的 created_at / sales_bound_at 在 helper 层即报错，不留给调用方逐个补。
func TestCustomerEndpoints_TimeFieldValidation(t *testing.T) {
	const fields = `"user_id":"u1","email":"c-run1-1@e2e.invalid","name":"C","region_id":1,"country":"CN","language":"zh","status":"active","sales_id":"s1"`
	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"created_at 非 UTC", `{` + fields + `,"sales_bound_at":"2026-12-17T14:12:03Z","created_at":"2026-12-17T22:12:03+08:00"}`, true},
		{"sales_bound_at 非 ISO", `{` + fields + `,"sales_bound_at":"2026-12-17 14:12:03","created_at":"2026-12-17T14:12:03Z"}`, true},
		// 真实栈上 PUT 响应的 sales_bound_at 是应用时钟值，带 9 位小数；纳秒精度的 UTC 须被接受。
		{"纳秒精度 UTC 合法", `{` + fields + `,"sales_bound_at":"2026-12-17T14:28:59.611206011Z","created_at":"2026-12-17T14:28:49.335Z"}`, false},
		{"无绑定时间合法", `{` + fields + `,"sales_bound_at":null,"created_at":"2026-12-17T14:28:49.335Z"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !json.Valid([]byte(tc.body)) {
				t.Fatalf("测试数据本身须是合法 JSON")
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			client, err := NewClient(srv.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			admin := &Actor{
				kit: &Kit{T: t, HTTP: client, Cfg: &Config{}}, UserID: "admin1",
				Email: "admin-run1-1@e2e.invalid", accessToken: fakeAccessToken, http: client,
			}
			_, errGet := GetCustomer(context.Background(), admin, "u1")
			_, errBind := BindCustomerSales(context.Background(), admin, "u1", "s1")
			for name, err := range map[string]error{"GetCustomer": errGet, "BindCustomerSales": errBind} {
				if !tc.wantErr {
					if err != nil {
						t.Errorf("%s 应接受合法时间字段: %v", name, err)
					}
					continue
				}
				// 须是时间字段校验拒绝，不能是解码或其它错误顶替。
				if err == nil || !strings.Contains(err.Error(), "时间字段") {
					t.Errorf("%s 应因非 UTC 时间字段被拒，got %v", name, err)
				}
			}
		})
	}
}

// TestCountClientMsg_BoundedPagination 会话历史游标分页有界：next_cursor 重复或页数超限须报错退出，
// 不得无限翻页；正常翻到末页仍能按本轮 client_msg_id 精确计数。
func TestCountClientMsg_BoundedPagination(t *testing.T) {
	newCust := func(t *testing.T, handler http.HandlerFunc) *Actor {
		t.Helper()
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		client, err := NewClient(srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &Actor{
			kit: &Kit{T: t, HTTP: client, Cfg: &Config{}}, UserID: "u1",
			Email: "cust-run1-1@e2e.invalid", accessToken: fakeAccessToken, http: client,
		}
	}

	t.Run("游标重复即报错", func(t *testing.T) {
		var calls atomic.Int32
		cust := newCust(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(`{"items":[{"client_msg_id":"run1-9","seq":1}],"next_cursor":"c1"}`))
		})
		if _, _, err := countClientMsg(context.Background(), cust, "conv1", "run1-9"); err == nil {
			t.Error("next_cursor 重复时应报错，不得无限翻页")
		}
		// 重复的 cursor 第二次出现就该退出，不靠页数上限兜底：每页都消耗限速预算。
		if n := calls.Load(); n > 2 {
			t.Errorf("游标重复后仍请求了 %d 页，want ≤2", n)
		}
	})
	t.Run("页数超限即报错", func(t *testing.T) {
		var calls atomic.Int32
		cust := newCust(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"items":[],"next_cursor":"c` + strconv.FormatInt(int64(calls.Add(1)), 10) + `"}`))
		})
		if _, _, err := countClientMsg(context.Background(), cust, "conv1", "run1-9"); err == nil {
			t.Error("翻页超过上限时应报错，不得无限翻页")
		}
		if n := calls.Load(); n > maxConversationHistoryPages {
			t.Errorf("请求页数 = %d, 不得超过 %d", n, maxConversationHistoryPages)
		}
	})
	t.Run("翻到末页按 client_msg_id 计数", func(t *testing.T) {
		cust := newCust(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"items":[{"client_msg_id":"other-1","seq":1}],"next_cursor":"c1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"client_msg_id":"run1-9","seq":2}],"next_cursor":""}`))
		})
		count, seq, err := countClientMsg(context.Background(), cust, "conv1", "run1-9")
		if err != nil || count != 1 || seq != 2 {
			t.Errorf("countClientMsg = (%d, %d, %v), want (1, 2, nil)", count, seq, err)
		}
	})
	t.Run("游标含特殊字符须转义", func(t *testing.T) {
		// 不转义时 + 会被服务端解为空格、/ = 会被截断或改写；服务端收到的游标须与下发值逐字相同。
		const rawCursor = "a+b/c="
		var gotCursor string
		cust := newCust(t, func(w http.ResponseWriter, r *http.Request) {
			gotCursor = r.URL.Query().Get("cursor")
			if gotCursor == "" {
				_, _ = w.Write([]byte(`{"items":[],"next_cursor":"` + rawCursor + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"client_msg_id":"run1-9","seq":7}],"next_cursor":""}`))
		})
		count, seq, err := countClientMsg(context.Background(), cust, "conv1", "run1-9")
		if err != nil || count != 1 || seq != 7 {
			t.Errorf("countClientMsg = (%d, %d, %v), want (1, 7, nil)", count, seq, err)
		}
		if gotCursor != rawCursor {
			t.Errorf("服务端收到的 cursor = %q, want %q（须经 URL 转义）", gotCursor, rawCursor)
		}
	})
}
