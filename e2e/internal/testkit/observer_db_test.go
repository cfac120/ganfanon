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
