package testkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrGoTestNotPassed 表示 go test -json 事件流里有 fail / skip / build-fail 事件（必需用例不得 t.Skip）。
var ErrGoTestNotPassed = errors.New("go test 事件流含失败、跳过或构建失败")

// GoTestPassed 是一段 go test -json 事件流的顶层通过统计。
//
// ByName 以用例名为键，供点名查找；Total 以（包, 用例）去重——同一段日志可含多个包（如 ca 组的
// certificate 与 contract），同名顶层用例可各出现一次，只按用例名去重会少数，与
// tools/check_go_test.py「逐包顶层通过求和」的口径不一致。
type GoTestPassed struct {
	ByName map[string]bool
	Total  int
}

// ParseGoTestPassed 解析 go test -json 事件流（每行一个事件）。子测试、run 与包级结果事件不计入；
// 遇任何 fail / skip / build-fail 事件返回包裹 ErrGoTestNotPassed 的错误，非事件行返回解析错误。
func ParseGoTestPassed(logData []byte) (GoTestPassed, error) {
	passed := GoTestPassed{ByName: map[string]bool{}}
	seen := map[[2]string]bool{}
	for lineno, line := range strings.Split(string(logData), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev struct {
			Action     string `json:"Action"`
			Package    string `json:"Package"`
			ImportPath string `json:"ImportPath"`
			Test       string `json:"Test"`
		}
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &ev) != nil {
			return GoTestPassed{}, fmt.Errorf("第 %d 行不是 go test -json 事件: %.80s", lineno+1, line)
		}
		// 构建事件只有 ImportPath（形如 "<pkg> [<pkg>.test]"），与 check_go_test.py 同法归入所属包。
		pkg := ev.Package
		if pkg == "" {
			pkg = strings.SplitN(ev.ImportPath, " [", 2)[0]
		}
		if ev.Action == "fail" || ev.Action == "skip" || ev.Action == "build-fail" {
			where := pkg
			if ev.Test != "" {
				where += " " + ev.Test
			}
			return GoTestPassed{}, fmt.Errorf("%w（%s %s）", ErrGoTestNotPassed, ev.Action, where)
		}
		if ev.Action != "pass" || ev.Test == "" || strings.Contains(ev.Test, "/") {
			continue
		}
		passed.ByName[ev.Test] = true
		seen[[2]string{pkg, ev.Test}] = true
	}
	passed.Total = len(seen)
	return passed, nil
}
