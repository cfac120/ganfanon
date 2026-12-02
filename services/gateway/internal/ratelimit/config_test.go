package ratelimit

import (
	"math"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBurstForRPS(t *testing.T) {
	tests := []struct {
		name    string
		rps     int
		want    int
		wantErr bool
	}{
		{name: "默认档 10 → 20", rps: 10, want: 20},
		{name: "1 → 2", rps: 1, want: 2},
		{name: "最大不溢出值", rps: math.MaxInt / 2, want: math.MaxInt - 1},
		{name: "0 非法", rps: 0, wantErr: true},
		{name: "负数非法", rps: -1, wantErr: true},
		{name: "乘法溢出", rps: math.MaxInt/2 + 1, wantErr: true},
		{name: "MaxInt 溢出", rps: math.MaxInt, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := BurstForRPS(tt.rps)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDefaultIPQuota(t *testing.T) {
	assert.Equal(t, 10, DefaultIPRPS, "GW3a：RATELIMIT_IP_RPS 默认 10")
	burst, err := BurstForRPS(DefaultIPRPS)
	require.NoError(t, err)
	assert.Equal(t, 20, burst, "GW3d：burst = rps × 2")
	assert.Equal(t, DefaultIPBurst, burst)
}

func TestOptions_Validate(t *testing.T) {
	validRole := map[string]int{jwtx.RoleCustomer: 5}
	tests := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{name: "IP 默认档 + 单角色", opts: Options{IPRPS: 10, IPBurst: 20, RoleRPS: validRole}},
		{name: "IP 禁用", opts: Options{IPRPS: 0, IPBurst: 0, RoleRPS: validRole}},
		{name: "角色全未配置", opts: Options{IPRPS: 10, IPBurst: 20}},
		{name: "全维度禁用", opts: Options{}},
		{name: "六角色齐备", opts: Options{IPRPS: 10, IPBurst: 20, RoleRPS: map[string]int{
			jwtx.RoleCustomer: 5, jwtx.RoleSupplier: 10, jwtx.RoleSales: 15,
			jwtx.RoleInspector: 10, jwtx.RoleAdmin: 20, jwtx.RoleSeniorAdmin: 20,
		}}},
		{name: "RoleBurst 显式覆盖", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: validRole, RoleBurst: map[string]int{jwtx.RoleCustomer: 30}}},
		{name: "IP 负数", opts: Options{IPRPS: -1, IPBurst: 20}, wantErr: true},
		{name: "IP burst 小于 rps", opts: Options{IPRPS: 10, IPBurst: 9}, wantErr: true},
		{name: "IP burst 为 0 而 rps 正", opts: Options{IPRPS: 10, IPBurst: 0}, wantErr: true},
		{name: "IP burst 负数", opts: Options{IPRPS: 10, IPBurst: -5}, wantErr: true},
		{name: "IP rps 溢出", opts: Options{IPRPS: math.MaxInt/2 + 1, IPBurst: math.MaxInt}, wantErr: true},
		{name: "IP rps 最大不溢出值", opts: Options{IPRPS: math.MaxInt / 2, IPBurst: math.MaxInt - 1}},
		{name: "角色 rps 为 0", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: map[string]int{jwtx.RoleCustomer: 0}}, wantErr: true},
		{name: "角色 rps 负数", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: map[string]int{jwtx.RoleCustomer: -3}}, wantErr: true},
		{name: "角色 rps 溢出", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: map[string]int{jwtx.RoleCustomer: math.MaxInt/2 + 1}}, wantErr: true},
		{name: "未知角色 order_tracker", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: map[string]int{"order_tracker": 5}}, wantErr: true},
		{name: "未知角色大小写变体", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: map[string]int{"CUSTOMER": 5}}, wantErr: true},
		{name: "RoleBurst 键不在 RoleRPS 内", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: validRole, RoleBurst: map[string]int{jwtx.RoleSales: 30}}, wantErr: true},
		{name: "RoleBurst 小于 rps", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: validRole, RoleBurst: map[string]int{jwtx.RoleCustomer: 4}}, wantErr: true},
		{name: "RoleBurst 为 0", opts: Options{IPRPS: 10, IPBurst: 20,
			RoleRPS: validRole, RoleBurst: map[string]int{jwtx.RoleCustomer: 0}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.opts.validate()
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestOptions_RoleVocabulary 守住 GW3b：角色集合只含 6 角色，无 order_tracker 档。
func TestOptions_RoleVocabulary(t *testing.T) {
	six := []string{
		jwtx.RoleCustomer, jwtx.RoleSupplier, jwtx.RoleSales,
		jwtx.RoleInspector, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin,
	}
	for _, role := range six {
		t.Run("接受_"+role, func(t *testing.T) {
			o := Options{IPRPS: 10, IPBurst: 20, RoleRPS: map[string]int{role: 5}}
			require.NoError(t, o.validate())
		})
	}
	for _, role := range []string{"order_tracker", "coordinator", "guest", ""} {
		t.Run("拒绝_"+role, func(t *testing.T) {
			o := Options{IPRPS: 10, IPBurst: 20, RoleRPS: map[string]int{role: 5}}
			require.Error(t, o.validate())
		})
	}
}

// TestOptions_ValidateDoesNotMutate 校验只读：不得就地改写调用方传入的 map（immutable 约定）。
func TestOptions_ValidateDoesNotMutate(t *testing.T) {
	roleRPS := map[string]int{jwtx.RoleCustomer: 5}
	roleBurst := map[string]int{jwtx.RoleCustomer: 30}
	o := Options{IPRPS: 10, IPBurst: 20, RoleRPS: roleRPS, RoleBurst: roleBurst}
	require.NoError(t, o.validate())
	assert.Equal(t, map[string]int{jwtx.RoleCustomer: 5}, roleRPS)
	assert.Equal(t, map[string]int{jwtx.RoleCustomer: 30}, roleBurst)
	assert.Equal(t, 10, o.IPRPS)
	assert.Equal(t, 20, o.IPBurst)
}