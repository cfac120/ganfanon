package model_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

func TestRegionName(t *testing.T) {
	tests := []struct {
		name    string
		id      int8
		want    string
		wantErr bool
	}{
		{name: "东亚", id: 1, want: "East Asia"},
		{name: "中东欧", id: 5, want: "Central Eastern Europe"},
		{name: "大洋洲", id: 9, want: "Oceania"},
		{name: "非法 0", id: 0, wantErr: true},
		{name: "非法 10", id: 10, wantErr: true},
		{name: "负数", id: -1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := model.RegionName(tt.id)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestValidRegionID(t *testing.T) {
	assert.True(t, model.ValidRegionID(1))
	assert.True(t, model.ValidRegionID(9))
	assert.False(t, model.ValidRegionID(0))
	assert.False(t, model.ValidRegionID(10))
}

func TestValidQualityStandard(t *testing.T) {
	for v := model.QualityStandardNone; v <= model.QualityStandardLFGB; v++ {
		assert.True(t, model.ValidQualityStandard(v), "v=%d", v)
	}
	assert.False(t, model.ValidQualityStandard(-1))
	assert.False(t, model.ValidQualityStandard(model.QualityStandardLFGB+1))
}

func TestQualityStandardName(t *testing.T) {
	tests := []struct {
		v    int
		want string
	}{
		{model.QualityStandardNone, "NONE"},
		{model.QualityStandardSGS, "SGS"},
		{model.QualityStandardISO9001, "ISO9001"},
		{model.QualityStandardCE, "CE"},
		{model.QualityStandardFDA, "FDA"},
		{model.QualityStandardLFGB, "LFGB"},
		{99, "UNKNOWN"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, model.QualityStandardName(tt.v), "v=%d", tt.v)
	}
}

func TestValidCountry(t *testing.T) {
	for _, code := range []string{"CN", "US", "DE", "AX", "SS", "BQ"} {
		assert.True(t, model.ValidCountry(code), "code=%s", code)
	}
	for _, code := range []string{"XX", "cn", ""} {
		assert.False(t, model.ValidCountry(code), "code=%s", code)
	}
}
