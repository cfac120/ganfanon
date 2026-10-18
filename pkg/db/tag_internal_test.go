package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TagColumn：列名解析口径的唯一权威源（InsertRow / ScanRows /
// dbtest.VerifyColumns 三方共用，无独立拷贝）。
func TestTagColumn(t *testing.T) {
	cases := []struct {
		tag    string
		want   string
		wantOK bool
	}{
		{"id", "id", true},
		{"id,omitempty", "id", true},
		{"-", "", false},
		{"-,omitempty", "", false},
		{"", "", false},
		{",omitempty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.tag, func(t *testing.T) {
			got, ok := TagColumn(tc.tag)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
