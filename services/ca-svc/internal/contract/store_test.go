package contract

import (
	"errors"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
)

// TestIsDuplicateKey 覆盖 1062 哨兵判定（CT8 幂等权威判据：signatures.order_id / contracts.order_id UNIQUE）。
func TestIsDuplicateKey(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "MySQL 1062 重复键 → true",
			err:  &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"},
			want: true,
		},
		{
			name: "MySQL 1061 其他错误 → false",
			err:  &mysql.MySQLError{Number: 1061, Message: "Duplicate key name"},
			want: false,
		},
		{
			name: "普通错误 → false",
			err:  errors.New("some other error"),
			want: false,
		},
		{
			name: "nil → false",
			err:  nil,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsDuplicateKey(tt.err))
		})
	}
}

// TestStatusConstants 断言状态常量与 DDL ENUM 逐字一致（防与 000004 迁移漂移，CT5）；
// N4 守护：同时扫 store 侧两条 CAS SQL 字面量——库内值与 Go 常量双轨处均可测。
func TestStatusConstants(t *testing.T) {
	assert.Equal(t, "generated", statusGenerated)
	assert.Equal(t, "signed", statusSigned)
	assert.Equal(t, "voided", statusVoided)

	assert.Contains(t, voidContractSQL, "status = '"+statusVoided+"'")
	assert.Contains(t, voidContractSQL, "status IN ('"+statusGenerated+"','"+statusSigned+"')")
	assert.Contains(t, markSignedTxSQL, "status = '"+statusSigned+"'")
	assert.Contains(t, markSignedTxSQL, "status = '"+statusGenerated+"'")
}
