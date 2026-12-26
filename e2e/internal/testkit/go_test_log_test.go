package testkit

import (
	"errors"
	"strings"
	"testing"
)

func TestParseGoTestPassed_SameNameInTwoPackagesCountsPerPackage(t *testing.T) {
	// ca 组的日志含 certificate 与 contract 两个包，各有顶层 TestStatusConstants。
	log := strings.Join([]string{
		`{"Action":"run","Package":"svc/internal/certificate","Test":"TestStatusConstants"}`,
		`{"Action":"pass","Package":"svc/internal/certificate","Test":"TestStatusConstants"}`,
		`{"Action":"pass","Package":"svc/internal/certificate","Test":"TestIssueCertificate"}`,
		`{"Action":"pass","Package":"svc/internal/certificate"}`,
		`{"Action":"pass","Package":"svc/internal/contract","Test":"TestStatusConstants"}`,
		`{"Action":"pass","Package":"svc/internal/contract"}`,
		``,
	}, "\n")
	// 逐包口径 3 条（两包各一条 TestStatusConstants + 一条 TestIssueCertificate）；只按用例名去重会得到 2。
	got, err := ParseGoTestPassed([]byte(log))
	if err != nil {
		t.Fatalf("ParseGoTestPassed: %v", err)
	}
	if got.Total != 3 {
		t.Fatalf("Total = %d, want 3（同名顶层用例按包各计一次）", got.Total)
	}
	if len(got.ByName) != 2 || !got.ByName["TestStatusConstants"] || !got.ByName["TestIssueCertificate"] {
		t.Fatalf("ByName = %v, want 2 个顶层用例名", got.ByName)
	}
}

func TestParseGoTestPassed_SubtestsAndBuildEventsNotCounted(t *testing.T) {
	log := strings.Join([]string{
		`{"Action":"build-output","ImportPath":"svc/internal/grpc [svc/internal/grpc.test]","Output":"# svc/internal/grpc\n"}`,
		`{"Action":"run","Package":"svc/internal/grpc","Test":"TestGetUser"}`,
		`{"Action":"run","Package":"svc/internal/grpc","Test":"TestGetUser/sub"}`,
		`{"Action":"pass","Package":"svc/internal/grpc","Test":"TestGetUser/sub","Elapsed":0.01}`,
		`{"Action":"output","Package":"svc/internal/grpc","Test":"TestGetUser","Output":"--- PASS: TestGetUser (0.01s)\n"}`,
		`{"Action":"pass","Package":"svc/internal/grpc","Test":"TestGetUser","Elapsed":0.01}`,
		`{"Action":"pass","Package":"svc/internal/grpc","Elapsed":0.2}`,
	}, "\n")
	got, err := ParseGoTestPassed([]byte(log))
	if err != nil {
		t.Fatalf("ParseGoTestPassed: %v", err)
	}
	if got.Total != 1 || len(got.ByName) != 1 {
		t.Fatalf("got Total=%d ByName=%v, want 1 / 1（子测试、构建事件与包级结果不计入）", got.Total, got.ByName)
	}
}

func TestParseGoTestPassed_RejectsFailSkipAndNonEvents(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		notPass bool // 期望是 ErrGoTestNotPassed（fail / skip），否则为解析错误
	}{
		{"test_fail", `{"Action":"fail","Package":"svc/internal/grpc","Test":"TestGetUser"}`, true},
		{"test_skip", `{"Action":"skip","Package":"svc/internal/grpc","Test":"TestGetUser"}`, true},
		{"subtest_fail", `{"Action":"fail","Package":"svc/internal/grpc","Test":"TestGetUser/sub"}`, true},
		{"package_fail", `{"Action":"fail","Package":"svc/internal/grpc"}`, true},
		{"build_fail", `{"Action":"build-fail","ImportPath":"svc/internal/grpc [svc/internal/grpc.test]"}`, true},
		{"not_json", `--- FAIL: TestGetUser (0.01s)`, false},
		{"not_object", `[1,2,3]`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseGoTestPassed([]byte(" {\"Action\":\"pass\",\"Package\":\"p\",\"Test\":\"TestOk\"}\n" + c.line + "\n"))
			if err == nil {
				t.Fatal("期望报错, got nil")
			}
			if got := errors.Is(err, ErrGoTestNotPassed); got != c.notPass {
				t.Fatalf("errors.Is(ErrGoTestNotPassed) = %t, want %t（err=%v）", got, c.notPass, err)
			}
		})
	}
}

func TestParseGoTestPassed_EmptyStreamIsZeroWithoutError(t *testing.T) {
	got, err := ParseGoTestPassed([]byte("\n \n"))
	if err != nil || got.Total != 0 || len(got.ByName) != 0 {
		t.Fatalf("got %+v, %v; want 全零且无错", got, err)
	}
}
