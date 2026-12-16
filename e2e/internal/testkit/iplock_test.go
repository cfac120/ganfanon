package testkit

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

var (
	validIPLockDecl = IPLockCase{Name: "TestDisruptive_E10_13_IPLock", AllowDisruption: true}
	normalLoginDecl = IPLockCase{Name: "TestContract_Login_Invalid", AllowDisruption: true} // 非 disruptive 用例
)

// TestIPLock_RequiresExplicitDeclaration 未显式声明为 E10⑬ 用例时一律 ErrBlocked，且不消耗任何预算。
func TestIPLock_RequiresExplicitDeclaration(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	for _, decl := range []IPLockCase{
		{Name: "TestDisruptive_E10_13_IPLock", AllowDisruption: false}, // 破坏性开关未开
		normalLoginDecl, // 普通套件的用例名
		validIPLockDecl, // 登记名不得冒充当前 TestIPLock 用例
		{Name: "", AllowDisruption: true},
	} {
		if _, err := b.ConsumeNegativeLoginForIPLock(decl); !errors.Is(err, ErrBlocked) {
			t.Errorf("decl %+v 应 ErrBlocked, got %v", decl, err)
		}
		if err := b.RecordIPLockTriggered(decl, now); !errors.Is(err, ErrBlocked) {
			t.Errorf("RecordIPLockTriggered(%+v) 应 ErrBlocked, got %v", decl, err)
		}
	}
	if got := b.RemainingNegativeLogin(); got != 15 {
		t.Errorf("被拒的声明不得消耗预算: remaining = %d, want 15", got)
	}
	if n := len(b.IPLockConsumption()); n != 0 {
		t.Errorf("被拒的声明不得登记消耗: got %d", n)
	}
}

// TestIPLock_ConsumesBeyondNormalBudgetAndRegisters 显式声明的 E10⑬ 用例可越过普通预算 15 把失败次数打到
// 服务端锁线 20；每次消耗单独登记；其后 1h 内普通负向登录一律 ErrBlocked（不会在锁期内误判）。
func TestIPLock_ConsumesBeyondNormalBudgetAndRegisters(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	b.testName = validIPLockDecl.Name
	for i := 0; i < 15; i++ {
		if err := b.ConsumeNegativeLogin(); err != nil {
			t.Fatalf("普通预算第 %d 次: %v", i+1, err)
		}
	}
	if err := b.ConsumeNegativeLogin(); !errors.Is(err, ErrBlocked) {
		t.Fatalf("普通预算耗尽后应 ErrBlocked: %v", err)
	}
	inWindow := 0
	for i := 0; i < 8; i++ {
		now = now.Add(time.Second)
		var err error
		inWindow, err = b.ConsumeNegativeLoginForIPLock(validIPLockDecl)
		if err != nil {
			t.Fatalf("E10⑬ 第 %d 次: %v", i+1, err)
		}
	}
	if inWindow != 23 {
		t.Errorf("窗口内累计 = %d, want 23（15 普通 + 8 E10⑬），须越过锁线 %d", inWindow, ipLockThreshold)
	}
	events := b.IPLockConsumption()
	if len(events) != 8 {
		t.Fatalf("E10⑬ 消耗须逐次单独登记: got %d", len(events))
	}
	for _, e := range events {
		if e.Case != validIPLockDecl.Name || e.At == 0 {
			t.Errorf("登记项须含用例名与时间: %+v", e)
		}
	}
	if err := b.ConsumeNegativeLogin(); !errors.Is(err, ErrBlocked) {
		t.Error("E10⑬ 之后普通负向登录在 1h 内应 ErrBlocked")
	}
}

// TestIPLock_LockPeriodBlocksLoginSuites 观察到 IP 锁 429 后登记锁期：900s 内 CheckIPNotLocked 与
// 普通负向登录均 ErrBlocked；锁期过后解除；锁期与消耗登记跨轮持久化。
func TestIPLock_LockPeriodBlocksLoginSuites(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	path := filepath.Join(t.TempDir(), "budget.json")
	b, err := NewBudget(path, func() time.Time { return now }, 15)
	if err != nil {
		t.Fatal(err)
	}
	b.testName = validIPLockDecl.Name
	if err := b.CheckIPNotLocked(); err != nil {
		t.Fatalf("未触发 IP 锁时不应阻塞: %v", err)
	}
	for i := 0; i < 20; i++ {
		if _, err := b.ConsumeNegativeLoginForIPLock(validIPLockDecl); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.RecordIPLockTriggered(validIPLockDecl, now); err != nil {
		t.Fatal(err)
	}

	// 第二次启动（同轮稍后）：锁期与消耗登记从状态文件延续。
	b2, err := NewBudget(path, func() time.Time { return now }, 15)
	if err != nil {
		t.Fatal(err)
	}
	if err := b2.CheckIPNotLocked(); !errors.Is(err, ErrBlocked) {
		t.Errorf("IP 锁生效中 CheckIPNotLocked 应 ErrBlocked: %v", err)
	}
	if err := b2.ConsumeNegativeLogin(); !errors.Is(err, ErrBlocked) {
		t.Errorf("IP 锁生效中普通负向登录应 ErrBlocked: %v", err)
	}
	if n := len(b2.IPLockConsumption()); n != 20 {
		t.Errorf("消耗登记须跨启动延续: got %d, want 20", n)
	}

	// 锁期 900s 过后解除（其后 1h 负向登录预算仍因窗口内已有 20 次而耗尽，属另一道闸）。
	late := now.Add(ipLockDuration + time.Second)
	b3, err := NewBudget(path, func() time.Time { return late }, 15)
	if err != nil {
		t.Fatal(err)
	}
	if err := b3.CheckIPNotLocked(); err != nil {
		t.Errorf("锁期过后不应再阻塞: %v", err)
	}
}

func TestIPLockCase_Validate(t *testing.T) {
	if err := validIPLockDecl.validate(validIPLockDecl.Name); err != nil {
		t.Errorf("合法声明不应报错: %v", err)
	}
	for _, decl := range []IPLockCase{
		{Name: "TestDisruptive_E10_13_IPLock", AllowDisruption: false},
		{Name: "TestDisruptive_X", AllowDisruption: true},
		{Name: "TestX", AllowDisruption: true},
		{Name: "testdisruptive_lower", AllowDisruption: true},
	} {
		if err := decl.validate(decl.Name); !errors.Is(err, ErrBlocked) {
			t.Errorf("decl %+v 应 ErrBlocked, got %v", decl, err)
		}
	}
	if err := validIPLockDecl.validate("TestDisruptive_Other"); !errors.Is(err, ErrBlocked) {
		t.Errorf("声明与真实用例不符应 ErrBlocked, got %v", err)
	}
}
