package testkit

import "testing"

func TestValidateLoopbackDSN(t *testing.T) {
	tests := []struct {
		name    string
		dsn     string
		wantErr bool
	}{
		{"合法 loopback", "e2e_ro_user:pwd@tcp(127.0.0.1:3306)/user_db?parseTime=true", false},
		{"localhost", "e2e_ro_user:pwd@tcp(localhost:3306)/user_db", false},
		{"无参数", "e2e_ro_user:pwd@tcp(127.0.0.1:3306)/user_db", false},
		{"非 loopback 主机", "e2e_ro_user:pwd@tcp(10.0.0.5:3306)/user_db", true},
		{"缺 tcp", "e2e_ro_user:pwd@127.0.0.1:3306/user_db", true},
		{"tcp 未闭合", "e2e_ro_user:pwd@tcp(127.0.0.1:3306/user_db", true},
		{"缺 dbname", "e2e_ro_user:pwd@tcp(127.0.0.1:3306)/", true},
		{"缺斜杠", "e2e_ro_user:pwd@tcp(127.0.0.1:3306)", true},
		// 多段 DSN：驱动取最后一个 @ 的远程主机，须拒（手写解析取首个 loopback 会被绕过）。
		{"多段 DSN 末段远程", "e2e_ro_user:p@tcp(127.0.0.1:3306)/user_db@tcp(prod.example.com:3306)/user_db", true},
		{"unix socket 拒", "e2e_ro_user:pwd@unix(/tmp/mysql.sock)/user_db", true},
		{"IPv6 loopback", "e2e_ro_user:pwd@tcp([::1]:3306)/user_db", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateLoopbackDSN(tt.dsn)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateLoopbackDSN(%q) err=%v, wantErr=%v", tt.dsn, err, tt.wantErr)
			}
		})
	}
}

func TestObserverDSNKeysCoverSixServices(t *testing.T) {
	if len(ObserverServices) != 6 || len(ObserverDSNKeys) != 6 {
		t.Fatalf("观察库须为 6 个: services=%d keys=%d", len(ObserverServices), len(ObserverDSNKeys))
	}
	for _, svc := range ObserverServices {
		if ObserverDSNKeys[svc] == "" {
			t.Errorf("服务 %s 缺 DSN env 键", svc)
		}
	}
}
