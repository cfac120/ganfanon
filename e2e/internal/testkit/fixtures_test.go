package testkit

import (
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func mustFactory(t *testing.T, runID string) *Factory {
	t.Helper()
	f, err := NewFactory(runID)
	if err != nil {
		t.Fatalf("NewFactory(%q): %v", runID, err)
	}
	return f
}

func TestNewFactory_RejectsInvalidRunID(t *testing.T) {
	for _, bad := range []string{"", "toolongrunid123", "has space", "bad!char", "../escape"} {
		if _, err := NewFactory(bad); err == nil {
			t.Errorf("NewFactory(%q) expected error", bad)
		}
	}
	if _, err := NewFactory("ab12_-XY"); err != nil {
		t.Errorf("NewFactory(valid) error: %v", err)
	}
}

func TestFixtures_EmailFormat(t *testing.T) {
	f := mustFactory(t, "run1")
	re := regexp.MustCompile(`^[a-z_]+-run1-\d+@e2e\.invalid$`)
	for _, role := range []string{"customer", "sales", "inspector", "admin", "senior_admin", "supplier"} {
		e := f.Email(role)
		if !re.MatchString(e) {
			t.Errorf("Email(%q) 不符合 <role>-run1-<seq>@e2e.invalid", role)
		}
	}
}

func TestFixtures_Password(t *testing.T) {
	f := mustFactory(t, "run1")
	for i := 0; i < 50; i++ {
		p := f.Password()
		if len(p) != 16 {
			t.Errorf("Password len = %d, want 16", len(p))
		}
		if !strings.ContainsAny(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") || !strings.ContainsAny(p, "0123456789") {
			t.Error("生成的口令必须同时包含字母和数字")
		}
	}
}

func TestFixtures_CountryRegionLanguage(t *testing.T) {
	f := mustFactory(t, "run1")
	if len(Countries) != 249 {
		t.Errorf("Countries count = %d, want 249", len(Countries))
	}
	if len(Languages) != 13 {
		t.Errorf("Languages count = %d, want 13", len(Languages))
	}
	cset := map[string]bool{}
	for _, c := range Countries {
		cset[c] = true
	}
	lset := map[string]bool{}
	for _, l := range Languages {
		lset[l] = true
	}
	for i := 0; i < 100; i++ {
		if !cset[f.Country()] {
			t.Errorf("Country not in whitelist")
		}
		if r := f.Region(); r < 1 || r > 9 {
			t.Errorf("Region = %d, want 1..9", r)
		}
		if !lset[f.Language()] {
			t.Errorf("Language not in whitelist")
		}
	}
}

func TestFixtures_EmployeeNoLe32(t *testing.T) {
	f := mustFactory(t, "abcdefghijkl") // 12 字符上限
	for i := 0; i < 200; i++ {
		no := f.EmployeeNo()
		if len(no) > 32 {
			t.Errorf("EmployeeNo %q len %d > 32", no, len(no))
		}
		if !strings.HasPrefix(no, "E2E-abcdefghijkl-") {
			t.Errorf("EmployeeNo %q want prefix E2E-<runid>-", no)
		}
	}
}

func TestFixtures_IdempotencyKeyUUID(t *testing.T) {
	f := mustFactory(t, "run1")
	for i := 0; i < 50; i++ {
		k := f.IdempotencyKey()
		if len(k) != 36 {
			t.Errorf("IdempotencyKey %q len %d != 36", k, len(k))
		}
		if _, err := uuid.Parse(k); err != nil {
			t.Errorf("IdempotencyKey %q not valid UUID: %v", k, err)
		}
	}
}

// TestFixtures_IdempotencyKeyDerivedFromRunID Idempotency-Key 由 RunID + 工厂序号派生（02 §5.1.5）：
// 派生可复算（key = UUIDv5(固定命名空间, RunID/序号)），不同序号或不同 RunID 不碰撞，版本为 5。
// 序号按 RunID 进程级共享（阶段 7）：同 RunID 的多个 Factory 共用一个单调计数器，保证一轮内
// 多测试各自 NewFactory 时无 label 唯一键不跨测试撞号。
func TestFixtures_IdempotencyKeyDerivedFromRunID(t *testing.T) {
	a1, a2 := mustFactory(t, "runA"), mustFactory(t, "runA")
	b := mustFactory(t, "runB")
	first, second, third := a1.IdempotencyKey(), a1.IdempotencyKey(), a2.IdempotencyKey()
	if first == second || second == third || first == third {
		t.Error("同 RunID 共享序号下连续派生的 Idempotency-Key 不得相同")
	}
	if first == b.IdempotencyKey() {
		t.Error("不同 RunID 的 Idempotency-Key 不得相同")
	}
	// 派生可复算：runA 计数器首次使用自 0 起，first 对应序号 1。
	ns := uuid.NewSHA1(uuid.NameSpaceURL, []byte("ganfanon/e2e/idempotency-key"))
	if first != uuid.NewSHA1(ns, []byte("runA/1")).String() {
		t.Error("Idempotency-Key 应可由 RunID+序号按登记命名空间复算")
	}
	for _, k := range []string{first, second, third} {
		id, err := uuid.Parse(k)
		if err != nil {
			t.Fatalf("IdempotencyKey %q 非合法 UUID: %v", k, err)
		}
		if id.Version() != 5 {
			t.Errorf("IdempotencyKey %q 版本 = %d, want 5（由 RunID 派生）", k, id.Version())
		}
	}
}

func TestFixtures_ClientMsgID(t *testing.T) {
	f := mustFactory(t, "run1")
	re := regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	for i := 0; i < 100; i++ {
		id := f.ClientMsgID()
		if len(id) < 1 || len(id) > 64 {
			t.Errorf("ClientMsgID %q len %d not 1..64", id, len(id))
		}
		if !re.MatchString(id) {
			t.Errorf("ClientMsgID %q invalid charset", id)
		}
		if !strings.Contains(id, "run1") {
			t.Errorf("ClientMsgID %q must carry RunID", id)
		}
	}
}

func TestFixtures_OrderItems(t *testing.T) {
	f := mustFactory(t, "run1")
	for i := 0; i < 50; i++ {
		items := f.OrderItems()
		if len(items) < 1 || len(items) > 100 {
			t.Fatalf("OrderItems count %d not 1..100", len(items))
		}
		for _, it := range items {
			if it.MOQ < 1 {
				t.Errorf("MOQ %d < 1", it.MOQ)
			}
			if it.Qty < it.MOQ || it.Qty > 2147483647 {
				t.Errorf("Qty %d not in [MOQ %d, 2147483647]", it.Qty, it.MOQ)
			}
		}
	}
}

func TestFixtures_Quote(t *testing.T) {
	f := mustFactory(t, "run1")
	for i := 0; i < 50; i++ {
		amt := f.QuoteAmount()
		if !isCanonicalDecimal(amt) || amt == "0.00" {
			t.Errorf("QuoteAmount %q must be canonical positive decimal", amt)
		}
		if d := f.QuoteLeadDays(); d < 1 || d > 65535 {
			t.Errorf("QuoteLeadDays %d not 1..65535", d)
		}
	}
}

func TestFixtures_AmountGC26(t *testing.T) {
	f := mustFactory(t, "run1")
	for i := 0; i < 200; i++ {
		a := f.Amount()
		if !isCanonicalDecimal(a) {
			t.Errorf("Amount %q not GC26 canonical decimal", a)
		}
	}
}

// isCanonicalDecimal：非负、整数位<=10、无多余前导零、小数<=2 位。
func isCanonicalDecimal(s string) bool {
	return regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,2})?$`).MatchString(s)
}

func TestFixtures_TwoRoundsNoUniqueKeyCollision(t *testing.T) {
	roles := []string{"customer", "sales", "inspector", "admin", "senior_admin", "supplier"}
	emails := map[string]bool{}
	empNos := map[string]bool{}
	idemKeys := map[string]bool{}
	msgIDs := map[string]bool{}
	skus := map[string]bool{}
	for _, runID := range []string{"roundA", "roundB"} {
		f := mustFactory(t, runID)
		for i := 0; i < 30; i++ {
			for _, role := range roles {
				e := f.Email(role)
				if emails[e] {
					t.Error("email collision across rounds")
				}
				emails[e] = true
			}
			no := f.EmployeeNo()
			if empNos[no] {
				t.Errorf("employee_no collision: %s", no)
			}
			empNos[no] = true
			k := f.IdempotencyKey()
			if idemKeys[k] {
				t.Errorf("idempotency key collision: %s", k)
			}
			idemKeys[k] = true
			m := f.ClientMsgID()
			if msgIDs[m] {
				t.Errorf("client_msg_id collision: %s", m)
			}
			msgIDs[m] = true
			s := f.SKU()
			if skus[s] {
				t.Errorf("SKU collision: %s", s)
			}
			skus[s] = true
		}
	}
	if len(skus) != 60 {
		t.Errorf("两轮共 60 个 SKU，去重后 %d 个", len(skus))
	}
}

func TestNewFactoryForKit_PreservesRunIDAndUsesPackageOffset(t *testing.T) {
	kit := &Kit{RunID: "s8full213752"}
	f, err := NewFactoryForKit(kit)
	if err != nil {
		t.Fatalf("NewFactoryForKit: %v", err)
	}
	if f.runID != kit.RunID {
		t.Fatalf("工厂 RunID = %q, want 完整 %q", f.runID, kit.RunID)
	}
	digest := sha1.Sum([]byte(os.Args[0]))
	wantSeq := int64(binary.BigEndian.Uint32(digest[:4])%1_000_000)*1_000_000 + 1
	if got := f.nextSeq(); got != wantSeq {
		t.Fatalf("包级序号起点 = %d, want %d", got, wantSeq)
	}
	if email := f.Email("customer"); !strings.Contains(email, kit.RunID) {
		t.Fatalf("邮箱未保留完整 RunID: %s", email)
	}
}

// TestNewFactoryForKit_EmployeeNoFitsColumnForAnyBinaryPath 序号偏移曾取哈希全值 × 1e6（至多 16 位），
// RunID 取满 12 字符（make e2e 默认 RunID）时工号达 33 字符、建员工一律 400，只有哈希 < 1e9 的测试
// 二进制路径碰巧通过。偏移须对任意路径都把工号留在 users.employee_no VARCHAR(32)（U1）之内，
// 且不同路径落不同序号块（跨包不重号）。
func TestNewFactoryForKit_EmployeeNoFitsColumnForAnyBinaryPath(t *testing.T) {
	const maxRunID = "2612267174ef" // 12 字符：genRunID / Makefile 默认长度
	prefix := "E2E-" + maxRunID + "-"
	orig := os.Args[0]
	t.Cleanup(func() { os.Args[0] = orig })
	firstSeqs := map[int64]string{}
	maxLen := 0
	for i := 0; i < 500; i++ {
		os.Args[0] = fmt.Sprintf("/tmp/go-build%d/b001/pkg.test", 1000000+i)
		f, err := NewFactoryForKit(&Kit{RunID: maxRunID})
		if err != nil {
			t.Fatalf("NewFactoryForKit: %v", err)
		}
		no := f.EmployeeNo()
		if !strings.HasPrefix(no, prefix) {
			t.Fatalf("EmployeeNo %q want prefix %s", no, prefix)
		}
		if len(no) > maxLen {
			maxLen = len(no)
		}
		if len(no) > 32 {
			t.Fatalf("os.Args[0]=%s: EmployeeNo %q len %d > 32（users.employee_no VARCHAR(32)，U1）",
				os.Args[0], no, len(no))
		}
		seq, err := strconv.ParseInt(strings.TrimPrefix(no, prefix), 10, 64)
		if err != nil {
			t.Fatalf("解析序号 %q: %v", no, err)
		}
		if prev, dup := firstSeqs[seq]; dup {
			t.Fatalf("两个测试二进制路径落到同一序号块: %s 与 %s（起点 %d）", prev, os.Args[0], seq)
		}
		firstSeqs[seq] = os.Args[0]
	}
	if maxLen > len(prefix)+12 {
		t.Fatalf("最长工号 %d 字符：序号起点应 < 1e12（12 位）", maxLen)
	}
}
