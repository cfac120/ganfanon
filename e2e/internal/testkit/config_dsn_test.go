package testkit

import (
	"strings"
	"testing"
)

// TestLoad_ObserverDSNRejectedThroughLoad 观察 DSN 的 loopback 闸门须经 Config.Load 生效（02 §5.4），
// 不只在 validateLoopbackDSN 层成立：非 loopback 主机在 Load 即拒，错误带键名且不回显 DSN 口令。
func TestLoad_ObserverDSNRejectedThroughLoad(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_OBSERVER_DSN_USER", "e2e_ro_user:CANARY-PASSWORD@tcp(10.0.0.5:3306)/user_db")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "E2E_OBSERVER_DSN_USER") {
		t.Fatalf("非 loopback 观察 DSN 应被 Load 拒绝并带键名: %v", err)
	}
	if strings.Contains(err.Error(), "CANARY-PASSWORD") {
		t.Error("Load 的拒绝错误不得回显 DSN 口令")
	}
}

// TestLoad_ObserverDSNOptionalAndStored 缺失不报错（smoke/contract 可选）；合法值按服务名进 ObserverDSNs。
func TestLoad_ObserverDSNOptionalAndStored(t *testing.T) {
	clearE2EEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.ObserverDSNs) != 0 {
		t.Errorf("未设置时 ObserverDSNs = %v, want 空", cfg.ObserverDSNs)
	}
	const userDSN = "e2e_ro_user:pwd@tcp(127.0.0.1:3306)/user_db?parseTime=true"
	const orderDSN = "e2e_ro_order:pwd@tcp(localhost:3306)/order_db"
	t.Setenv("E2E_OBSERVER_DSN_USER", userDSN)
	t.Setenv("E2E_OBSERVER_DSN_ORDER", orderDSN)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ObserverDSNs["user"] != userDSN || cfg.ObserverDSNs["order"] != orderDSN {
		t.Errorf("ObserverDSNs 未按服务名保存: %v", cfg.ObserverDSNs)
	}
	if len(cfg.ObserverDSNs) != 2 {
		t.Errorf("ObserverDSNs 条数 = %d, want 2", len(cfg.ObserverDSNs))
	}
}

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
