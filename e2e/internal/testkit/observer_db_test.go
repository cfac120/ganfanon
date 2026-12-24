package testkit

import "testing"

func TestIsReadOnlyGrant(t *testing.T) {
	tests := []struct {
		grant string
		want  bool
	}{
		{"GRANT USAGE ON *.* TO `e2e_ro_user`@`%`", true},
		{"GRANT SELECT ON `user_db`.* TO `e2e_ro_user`@`%`", true},
		{"GRANT SELECT, INSERT ON `user_db`.* TO `e2e_ro_user`@`%`", false},
		{"GRANT ALL PRIVILEGES ON `user_db`.* TO `e2e_ro_user`@`%`", false},
		{"GRANT UPDATE ON `user_db`.* TO `e2e_ro_user`@`%`", false},
		{"GRANT DELETE ON `user_db`.* TO `e2e_ro_user`@`%`", false},
		{"GRANT SELECT ON `user_db`.`users` TO `e2e_ro_user`@`%`", false}, // 表级（非 .*）不在只读账号口径
		{"GRANT SELECT ON *.* TO `e2e_ro_user`@`%`", false},
		{"GRANT SELECT ON `user_db`.* TO `e2e_ro_user`@`%` WITH GRANT OPTION", false},
		{"GRANT USAGE ON *.* TO `e2e_ro_user`@`%` WITH GRANT OPTION", false},
		{"GRANT CREATE USER ON *.* TO `e2e_ro_user`@`%`", false},
	}
	for _, tt := range tests {
		t.Run(tt.grant, func(t *testing.T) {
			if got := IsReadOnlyGrant(tt.grant); got != tt.want {
				t.Errorf("IsReadOnlyGrant(%q) = %v, want %v", tt.grant, got, tt.want)
			}
		})
	}
}

func TestIsReadOnlyGrantForDB(t *testing.T) {
	tests := []struct {
		grant string
		db    string
		want  bool
	}{
		{"GRANT USAGE ON *.* TO `e2e_ro_user`@`%`", "user_db", true},
		{"GRANT SELECT ON `user_db`.* TO `e2e_ro_user`@`%`", "user_db", true},
		{"GRANT SELECT ON user_db.* TO `e2e_ro_user`@`%`", "user_db", true},
		{"GRANT SELECT ON `order_db`.* TO `e2e_ro_user`@`%`", "user_db", false},
		{"GRANT SELECT ON *.* TO `e2e_ro_user`@`%`", "user_db", false},
		{"GRANT SELECT ON `user_db`.* TO `e2e_ro_user`@`%` WITH GRANT OPTION", "user_db", false},
	}
	for _, tt := range tests {
		t.Run(tt.grant, func(t *testing.T) {
			if got := IsReadOnlyGrantForDB(tt.grant, tt.db); got != tt.want {
				t.Errorf("IsReadOnlyGrantForDB(%q, %q) = %v, want %v", tt.grant, tt.db, got, tt.want)
			}
		})
	}
}

func TestClassifyTimeWriterGrant(t *testing.T) {
	const db, table = "sourcing_db", "sourcing_requests"
	tests := []struct {
		grant string
		want  TimeGrantKind
	}{
		{"GRANT USAGE ON *.* TO `e2e_time_sourcing`@`%`", TimeGrantUsage},
		{"GRANT SELECT, UPDATE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantTableWrite},
		{"GRANT UPDATE, SELECT ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantTableWrite},
		{"GRANT SELECT, UPDATE ON sourcing_db.sourcing_requests TO `e2e_time_sourcing`@`%`", TimeGrantTableWrite},
		// 权限超出：旧实现只排除 INSERT/DELETE/ALL，ALTER/DROP 这类会漏过。
		{"GRANT SELECT, UPDATE, DELETE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, UPDATE, ALTER ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, UPDATE, DROP ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, INSERT, UPDATE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, UPDATE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%` WITH GRANT OPTION", TimeGrantOther},
		// 范围超出：库级、全局、列级、其它库表。
		{"GRANT SELECT, UPDATE ON `sourcing_db`.* TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, UPDATE ON *.* TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT (deadline), UPDATE (deadline) ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, UPDATE ON `order_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT, UPDATE ON `sourcing_db`.`quotes` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT SELECT ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		// 其它形态：角色、动态权限、PROXY、USAGE 带 GRANT OPTION。
		{"GRANT `e2e_writer_role`@`%` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT BACKUP_ADMIN ON *.* TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT PROXY ON `app`@`%` TO `e2e_time_sourcing`@`%`", TimeGrantOther},
		{"GRANT USAGE ON *.* TO `e2e_time_sourcing`@`%` WITH GRANT OPTION", TimeGrantOther},
		{"", TimeGrantOther},
	}
	for _, tt := range tests {
		name := tt.grant
		if name == "" {
			name = "空串"
		}
		t.Run(name, func(t *testing.T) {
			if got := ClassifyTimeWriterGrant(tt.grant, db, table); got != tt.want {
				t.Errorf("ClassifyTimeWriterGrant(%q) = %v, want %v", tt.grant, got, tt.want)
			}
		})
	}
}

func TestTagSetEqual(t *testing.T) {
	tests := []struct {
		name string
		a, b map[string]int
		want bool
	}{
		{"相等", map[string]int{"a": 1, "b": 2}, map[string]int{"b": 2, "a": 1}, true},
		{"值不同", map[string]int{"a": 1}, map[string]int{"a": 2}, false},
		{"键缺失", map[string]int{"a": 1, "b": 2}, map[string]int{"a": 1}, false},
		{"多余键", map[string]int{"a": 1}, map[string]int{"a": 1, "b": 2}, false},
		{"均空", map[string]int{}, map[string]int{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tagSetEqual(tt.a, tt.b); got != tt.want {
				t.Errorf("tagSetEqual = %v, want %v", got, tt.want)
			}
		})
	}
}
