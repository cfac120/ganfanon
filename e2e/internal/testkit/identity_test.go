package testkit

import "testing"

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
