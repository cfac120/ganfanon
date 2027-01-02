package testkit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newFixtureKit 构造一个不触网的最小 Kit（仅状态证据写入器 + RunID），供 timefixture 单测。
func newFixtureKit(t *testing.T) *Kit {
	t.Helper()
	dir := t.TempDir()
	w, err := NewStateWriter(dir, "fixture")
	if err != nil {
		t.Fatalf("创建状态写入器: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return &Kit{RunID: "fixrun", TestName: "fixture", EvidenceDir: dir, state: w}
}

// fakeTimeDB 是 timeDB 的不触网替身：QueryString / QueryTime 各按序返回预设值，记录 ExecUpdate 语句与参数。
type fakeTimeDB struct {
	strs   []sql.NullString
	times  []sql.NullTime
	strIdx int
	tIdx   int

	execAffected int64
	execErr      error
	queries      []string
	execs        []string
	execArgs     [][]any
}

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

func nt(v time.Time) sql.NullTime { return sql.NullTime{Time: v, Valid: true} }

func happyDB(owner string, old time.Time) *fakeTimeDB {
	return &fakeTimeDB{
		strs:         []sql.NullString{ns("1"), ns(owner)},
		times:        []sql.NullTime{nt(old)},
		execAffected: 1,
	}
}

func (f *fakeTimeDB) QueryString(_ context.Context, q string, _ ...any) (string, bool, error) {
	f.queries = append(f.queries, q)
	if f.strIdx >= len(f.strs) {
		return "", false, errors.New("fakeTimeDB: 无更多 QueryString 响应")
	}
	v := f.strs[f.strIdx]
	f.strIdx++
	return v.String, v.Valid, nil
}

func (f *fakeTimeDB) QueryTime(_ context.Context, q string, _ ...any) (sql.NullTime, error) {
	f.queries = append(f.queries, q)
	if f.tIdx >= len(f.times) {
		return sql.NullTime{}, errors.New("fakeTimeDB: 无更多 QueryTime 响应")
	}
	v := f.times[f.tIdx]
	f.tIdx++
	return v, nil
}

func (f *fakeTimeDB) ExecUpdate(_ context.Context, q string, args ...any) (int64, error) {
	f.execs = append(f.execs, q)
	f.execArgs = append(f.execArgs, args)
	return f.execAffected, f.execErr
}

func newOrderFixture(kit *Kit, db timeDB) *TimeFixture {
	return &TimeFixture{kit: kit, svc: "order", db: db, allowed: allowedColumnsFor("order")}
}

func readFixtureState(t *testing.T, kit *Kit) []StateEvidence {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(kit.EvidenceDir, "fixture.state.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("读回拨证据: %v", err)
	}
	var out []StateEvidence
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e StateEvidence
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("回拨证据非 JSON 行: %v", err)
		}
		out = append(out, e)
	}
	return out
}

func rollbackEvidence(t *testing.T, kit *Kit) *StateEvidence {
	t.Helper()
	recs := readFixtureState(t, kit)
	var rec *StateEvidence
	for i := range recs {
		if recs[i].Name == "time_fixture_rollback" {
			rec = &recs[i]
		}
	}
	return rec
}

func rollbackValue(t *testing.T, kit *Kit) map[string]any {
	t.Helper()
	rec := rollbackEvidence(t, kit)
	if rec == nil {
		t.Fatal("缺 time_fixture_rollback 证据记录")
	}
	m, ok := rec.Value.(map[string]any)
	if !ok {
		t.Fatalf("证据 Value 应为对象: %T", rec.Value)
	}
	return m
}

func orderSpec() RollbackSpec {
	return RollbackSpec{
		Table: "orders", PKColumn: "id", PKValue: "ord-1", Column: "created_at",
		OwnerColumn: "customer_id", OwnerValue: "cust-fixrun",
		NewValue:   time.Now().UTC().Add(-49 * time.Hour).Truncate(time.Millisecond),
		RunIDProof: "customer-fixrun@example.com",
	}
}

func assertNoUpdate(t *testing.T, db *fakeTimeDB, kit *Kit) {
	t.Helper()
	if len(db.execs) != 0 {
		t.Fatalf("拒绝后不应发 UPDATE: %v", db.execs)
	}
	if rollbackEvidence(t, kit) != nil {
		t.Fatal("未发 UPDATE 不应落回拨证据")
	}
}

func TestTimeFixture_Rollback_RejectsNonRoundRow(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	spec.RunIDProof = "customer-otherround@example.com"
	if err := tf.Rollback(context.Background(), spec); err == nil {
		t.Fatal("非本轮归属证据应被拒绝")
	}
	if len(db.queries) != 0 || len(db.execs) != 0 {
		t.Fatalf("拒绝后不应有任何 DB 调用: queries=%v execs=%v", db.queries, db.execs)
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsEmptyRunID(t *testing.T) {
	kit := newFixtureKit(t)
	kit.RunID = ""
	db := happyDB("cust-fixrun", time.Now().UTC())
	tf := newOrderFixture(kit, db)
	if err := tf.Rollback(context.Background(), orderSpec()); err == nil {
		t.Fatal("空 RunID 应被拒绝（否则归属守卫恒真）")
	}
	if len(db.queries) != 0 {
		t.Fatalf("空 RunID 不应有 DB 调用: %v", db.queries)
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsOwnerMismatch(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-otherround", time.Now().UTC())
	tf := newOrderFixture(kit, db)
	if err := tf.Rollback(context.Background(), orderSpec()); err == nil {
		t.Fatal("目标行归属他轮主体应被拒绝")
	}
	if !strings.Contains(strings.Join(db.queries, "\n"), "SELECT customer_id FROM orders WHERE id = ?") {
		t.Errorf("拒绝前应已从目标行读归属列: %v", db.queries)
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsNullOwner(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("", time.Now().UTC())
	db.strs[1] = sql.NullString{}
	tf := newOrderFixture(kit, db)
	if err := tf.Rollback(context.Background(), orderSpec()); err == nil {
		t.Fatal("归属列 NULL 应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsMissingOwnerSpec(t *testing.T) {
	for name, mutate := range map[string]func(*RollbackSpec){
		"empty_owner_column": func(s *RollbackSpec) { s.OwnerColumn = "" },
		"empty_owner_value":  func(s *RollbackSpec) { s.OwnerValue = "" },
		"unsafe_owner_column": func(s *RollbackSpec) {
			s.OwnerColumn = "customer_id; DROP TABLE orders"
		},
	} {
		t.Run(name, func(t *testing.T) {
			kit := newFixtureKit(t)
			db := happyDB("cust-fixrun", time.Now().UTC())
			tf := newOrderFixture(kit, db)
			spec := orderSpec()
			mutate(&spec)
			if err := tf.Rollback(context.Background(), spec); err == nil {
				t.Fatal("归属规格缺失/非法应被拒绝")
			}
			if len(db.queries) != 0 {
				t.Fatalf("归属规格校验失败不应读行: %v", db.queries)
			}
			assertNoUpdate(t, db, kit)
		})
	}
}

func TestTimeFixture_Rollback_RejectsNullOldValue(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	db.times[0] = sql.NullTime{}
	tf := newOrderFixture(kit, db)
	if err := tf.Rollback(context.Background(), orderSpec()); err == nil {
		t.Fatal("原值 NULL 应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsUnauthorizedTable(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	spec.Table, spec.Column = "users", "created_at"
	if err := tf.Rollback(context.Background(), spec); err == nil {
		t.Fatal("清单外表应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsUnauthorizedColumn(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	spec.Column = "completed_at"
	if err := tf.Rollback(context.Background(), spec); err == nil {
		t.Fatal("非回拨列应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsMissingRow(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	db.strs[0] = ns("0")
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	spec.PKValue = "ord-missing"
	if err := tf.Rollback(context.Background(), spec); err == nil {
		t.Fatal("业务 ID 不存在应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsNonUniquePK(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	db.strs[0] = ns("3")
	db.execAffected = 3
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	spec.PKColumn, spec.PKValue = "customer_id", "cust-fixrun"
	if err := tf.Rollback(context.Background(), spec); err == nil {
		t.Fatal("主键谓词匹配多行应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestTimeFixture_Rollback_RejectsZeroAffected(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	db.execAffected = 0
	tf := newOrderFixture(kit, db)
	if err := tf.Rollback(context.Background(), orderSpec()); err == nil {
		t.Fatal("影响行数 0 应被拒绝")
	}
	if len(db.execs) != 1 {
		t.Fatalf("应已尝试一条 UPDATE: %v", db.execs)
	}
	m := rollbackValue(t, kit)
	if m["affected"] != float64(0) {
		t.Errorf("证据应记 affected=0: %v", m["affected"])
	}
	if _, present := m["error"]; present {
		t.Errorf("UPDATE 未报错时证据不应有 error 字段: %v", m["error"])
	}
}

func TestTimeFixture_Rollback_RecordsExecError(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	db.execAffected, db.execErr = 0, errors.New("Error 1142: UPDATE command denied")
	tf := newOrderFixture(kit, db)
	err := tf.Rollback(context.Background(), orderSpec())
	if err == nil || !strings.Contains(err.Error(), "1142") {
		t.Fatalf("执行失败应上抛: %v", err)
	}
	m := rollbackValue(t, kit)
	if !strings.Contains(m["error"].(string), "1142") {
		t.Errorf("证据应记执行错误: %v", m["error"])
	}
}

func TestTimeFixture_Rollback_SuccessRecordsEvidence(t *testing.T) {
	kit := newFixtureKit(t)
	old := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	db := happyDB("cust-fixrun", old)
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	if err := tf.Rollback(context.Background(), spec); err != nil {
		t.Fatalf("成功回拨不应报错: %v", err)
	}
	if len(db.execs) != 1 || !strings.HasPrefix(strings.ToUpper(db.execs[0]), "UPDATE") {
		t.Fatalf("应恰发一条 UPDATE: %v", db.execs)
	}
	if strings.Contains(strings.ToUpper(db.execs[0]), "INSERT") {
		t.Fatalf("回拨不得产生 INSERT: %v", db.execs[0])
	}
	if strings.Count(db.execs[0], "?") != 2 {
		t.Errorf("UPDATE 应含 2 个占位符（值参数化）: %v", db.execs[0])
	}
	if strings.Contains(db.execs[0], "ord-1") {
		t.Errorf("主键值不得拼进 UPDATE 字符串: %v", db.execs[0])
	}
	if len(db.execArgs) != 1 || len(db.execArgs[0]) != 2 || db.execArgs[0][1] != "ord-1" {
		t.Errorf("UPDATE 参数应为 [新值, 主键值]: %v", db.execArgs)
	}
	if got, ok := db.execArgs[0][0].(time.Time); !ok || !got.Equal(spec.NewValue) || got.Location() != time.UTC {
		t.Errorf("新值参数应为 UTC time.Time 且等于 spec.NewValue: %v", db.execArgs[0][0])
	}
	m := rollbackValue(t, kit)
	for _, key := range []string{"table", "primary_key", "owner_column", "owner_value", "old_value", "new_value", "sql", "run_id", "executed_at", "affected"} {
		if _, present := m[key]; !present {
			t.Errorf("证据缺字段 %s", key)
		}
	}
	if _, present := m["error"]; present {
		t.Errorf("成功回拨不应有 error 字段: %v", m["error"])
	}
	if m["table"] != "orders" || m["primary_key"] != "ord-1" || m["run_id"] != "fixrun" {
		t.Errorf("证据定位字段不符: %v", m)
	}
	if m["owner_column"] != "customer_id" || m["owner_value"] != "cust-fixrun" {
		t.Errorf("证据应记归属列与本轮主体: %v", m)
	}
	if m["old_value"] != old.Format(time.RFC3339Nano) {
		t.Errorf("证据原值不符（UTC RFC3339Nano）: %v", m["old_value"])
	}
	if m["new_value"] != spec.NewValue.Format(time.RFC3339Nano) {
		t.Errorf("证据新值不符（UTC RFC3339Nano）: %v", m["new_value"])
	}
	if at, ok := m["executed_at"].(string); !ok || !strings.HasSuffix(at, "Z") {
		t.Errorf("执行时间应为 UTC RFC3339 字符串: %v", m["executed_at"])
	}
	if m["affected"] != float64(1) {
		t.Errorf("证据 affected 应为 1: %v", m["affected"])
	}
}

func TestTimeFixture_Rollback_RejectsUnsafePKColumn(t *testing.T) {
	kit := newFixtureKit(t)
	db := happyDB("cust-fixrun", time.Now().UTC())
	tf := newOrderFixture(kit, db)
	spec := orderSpec()
	spec.PKColumn = "id; DROP TABLE orders"
	if err := tf.Rollback(context.Background(), spec); err == nil {
		t.Fatal("非法主键列名应被拒绝")
	}
	assertNoUpdate(t, db, kit)
}

func TestGuardUpdate_RejectsNonUpdate(t *testing.T) {
	for _, stmt := range []string{
		"UPDATE orders SET created_at = NOW(); DELETE FROM orders",
		"UPDATE orders SET created_at = NOW();",
		"INSERT INTO orders (id) VALUES ('x')",
		"DELETE FROM orders WHERE id='x'",
		"DROP TABLE orders",
		"TRUNCATE orders",
		"ALTER TABLE orders ADD COLUMN x INT",
		"CREATE TABLE x (id INT)",
	} {
		if err := guardUpdate(stmt); err == nil {
			t.Errorf("guardUpdate 应拒绝 %q", stmt)
		}
	}
	if err := guardUpdate("UPDATE orders SET created_at = ? WHERE id = ?"); err != nil {
		t.Errorf("guardUpdate 应放行 UPDATE: %v", err)
	}
}

func TestCheckTimeWriterGrants(t *testing.T) {
	usage := "GRANT USAGE ON *.* TO `e2e_time_sourcing`@`%`"
	sr := "GRANT SELECT, UPDATE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`"
	pe := "GRANT SELECT, UPDATE ON `sourcing_db`.`processed_events` TO `e2e_time_sourcing`@`%`"
	tests := []struct {
		name   string
		grants []string
		ok     bool
	}{
		{"full_sourcing_list", []string{usage, sr, pe}, true},
		{"subset_ok", []string{usage, sr}, true},
		{"usage_only", []string{usage}, true},
		{"missing_usage", []string{sr, pe}, false},
		{"insert_rejected", []string{usage, "GRANT SELECT, INSERT, UPDATE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`"}, false},
		{"delete_rejected", []string{usage, "GRANT SELECT, UPDATE, DELETE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`"}, false},
		{"outside_table", []string{usage, sr, "GRANT SELECT, UPDATE ON `sourcing_db`.`bids` TO `e2e_time_sourcing`@`%`"}, false},
		{"outside_db", []string{usage, "GRANT SELECT, UPDATE ON `order_db`.`orders` TO `e2e_time_sourcing`@`%`"}, false},
		{"db_level", []string{usage, "GRANT SELECT, UPDATE ON `sourcing_db`.* TO `e2e_time_sourcing`@`%`"}, false},
		{"column_level", []string{usage, "GRANT SELECT (deadline), UPDATE (deadline) ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`"}, false},
		{"grant_option", []string{usage, sr + " WITH GRANT OPTION"}, false},
		{"role", []string{usage, "GRANT `e2e_writer_role`@`%` TO `e2e_time_sourcing`@`%`"}, false},
		{"dup_table", []string{usage, sr, sr}, false},
		{"select_only", []string{usage, "GRANT SELECT ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckTimeWriterGrants(tt.grants, "sourcing")
			if tt.ok && err != nil {
				t.Errorf("应通过: %v", err)
			}
			if !tt.ok && err == nil {
				t.Error("应拒绝")
			}
		})
	}
}

func TestCheckTimeWriterGrantsComplete(t *testing.T) {
	usage := "GRANT USAGE ON *.* TO `e2e_time_sourcing`@`%`"
	sr := "GRANT SELECT, UPDATE ON `sourcing_db`.`sourcing_requests` TO `e2e_time_sourcing`@`%`"
	pe := "GRANT SELECT, UPDATE ON `sourcing_db`.`processed_events` TO `e2e_time_sourcing`@`%`"
	ob := "GRANT SELECT, UPDATE ON `sourcing_db`.`outbox` TO `e2e_time_sourcing`@`%`"
	if err := CheckTimeWriterGrantsComplete([]string{usage, sr, pe, ob}, "sourcing"); err != nil {
		t.Errorf("清单内各表齐全应通过: %v", err)
	}
	for name, grants := range map[string][]string{
		"subset":     {usage, sr, pe},
		"usage_only": {usage},
		"no_usage":   {sr, pe, ob},
	} {
		if err := CheckTimeWriterGrantsComplete(grants, "sourcing"); err == nil {
			t.Errorf("%s: 不齐全应拒绝", name)
		}
	}
	if err := CheckTimeWriterGrantsComplete([]string{usage, sr, pe, ob, "GRANT SELECT, INSERT ON `sourcing_db`.`outbox` TO `e2e_time_sourcing`@`%`"}, "sourcing"); err == nil {
		t.Error("含 INSERT 应拒绝")
	}
}

func TestOpenTimeFixture_RequiresSwitch(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_TIME_FIXTURES", "false")
	kit := newFixtureKit(t)
	if _, err := OpenTimeFixture(kit, "sourcing"); err == nil {
		t.Fatal("E2E_ALLOW_TIME_FIXTURES 关闭应拒绝")
	}
}

// TestOpenTimeWriterDB_Protections 启动保护各分支（不触网，均在 sql.Open 前拒绝）。
func TestOpenTimeWriterDB_Protections(t *testing.T) {
	on := "true"
	tests := []struct {
		name string
		env  map[string]string
	}{
		{"switch_off", map[string]string{"E2E_ALLOW_TIME_FIXTURES": "false", "E2E_ENV_DISPOSABLE": on, "E2E_TIME_DSN_SOURCING": "e2e_time_sourcing:p@tcp(127.0.0.1:3306)/sourcing_db"}},
		{"not_disposable", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": "false", "E2E_TIME_DSN_SOURCING": "e2e_time_sourcing:p@tcp(127.0.0.1:3306)/sourcing_db"}},
		{"missing_dsn", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": on}},
		{"non_loopback", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": on, "E2E_TIME_DSN_SOURCING": "e2e_time_sourcing:p@tcp(10.0.0.9:3306)/sourcing_db"}},
		{"wrong_prefix", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": on, "E2E_TIME_DSN_SOURCING": "root:p@tcp(127.0.0.1:3306)/sourcing_db"}},
		{"wrong_dbname", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": on, "E2E_TIME_DSN_SOURCING": "e2e_time_sourcing:p@tcp(127.0.0.1:3306)/order_db"}},
		{"missing_parse_time", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": on, "E2E_TIME_DSN_SOURCING": "e2e_time_sourcing:p@tcp(127.0.0.1:3306)/sourcing_db"}},
		{"multi_statements", map[string]string{"E2E_ALLOW_TIME_FIXTURES": on, "E2E_ENV_DISPOSABLE": on, "E2E_TIME_DSN_SOURCING": "e2e_time_sourcing:p@tcp(127.0.0.1:3306)/sourcing_db?parseTime=true&multiStatements=true"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearE2EEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			if _, err := OpenTimeWriterDB("sourcing"); err == nil {
				t.Fatal("启动保护应拒绝")
			}
		})
	}
}
