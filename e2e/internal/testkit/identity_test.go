package testkit

import (
	"context"
	"strings"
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
