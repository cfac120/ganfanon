package apperr

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sentinelDecl 承载从源码解析出的一个 AppError 哨兵声明。
type sentinelDecl struct {
	name       string
	code       int
	httpStatus int
}

// parseSentinelDecls 直接解析本包非测试源文件中的包级 `AppError{...}` 声明。
//
// Go 无法在运行时枚举包级变量，而外部测试包 apperr_test 又访问不到 registeredErrors，
// 手抄清单的断言因此测不到「新哨兵是否漏登记」——漏登记时 HTTPStatus(code) 会静默落进
// 兜底段（400 / 500），而所有既有测试仍通过。这里用 AST 从源码取权威清单来堵住这个缺口。
func parseSentinelDecls(t *testing.T) []sentinelDecl {
	t.Helper()

	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok, "取当前测试文件路径失败")

	fset := token.NewFileSet()
	//nolint:staticcheck // 有意从源码解析本包哨兵声明；apperr 源文件无 build tag，SA1019 所指
	// ParseDir 局限（不认 build tags）在本用例不成立；改写 go/packages 只会引入多余依赖。
	pkgs, err := parser.ParseDir(fset, filepath.Dir(thisFile), func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.SkipObjectResolution)
	require.NoError(t, err, "解析本包源码失败")

	var decls []sentinelDecl
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				genDecl, ok := decl.(*ast.GenDecl)
				if !ok || genDecl.Tok != token.VAR {
					continue
				}
				for _, spec := range genDecl.Specs {
					valueSpec, ok := spec.(*ast.ValueSpec)
					if !ok || len(valueSpec.Names) == 0 || len(valueSpec.Values) != 1 {
						continue
					}
					lit, ok := valueSpec.Values[0].(*ast.CompositeLit)
					if !ok {
						continue
					}
					// 只认 `Xxx = AppError{...}`（`[]AppError{...}` / `map[...]AppError{...}` 不算哨兵）。
					ident, ok := lit.Type.(*ast.Ident)
					if !ok || ident.Name != "AppError" {
						continue
					}
					decl := sentinelDecl{name: valueSpec.Names[0].Name}
					for _, elt := range lit.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						value, ok := kv.Value.(*ast.BasicLit)
						if !ok || value.Kind != token.INT {
							continue
						}
						n, err := strconv.Atoi(value.Value)
						require.NoError(t, err)
						switch key.Name {
						case "Code":
							decl.code = n
						case "HTTPStatus":
							decl.httpStatus = n
						}
					}
					decls = append(decls, decl)
				}
			}
		}
	}
	return decls
}

// TestSentinels_AllRegistered 守护「新增哨兵必须登记进 registeredErrors」这一步。
func TestSentinels_AllRegistered(t *testing.T) {
	decls := parseSentinelDecls(t)
	require.NotEmpty(t, decls, "须能解析出哨兵声明，否则本断言失去意义")
	require.Len(t, decls, len(registeredErrors), "每个包级 AppError 哨兵都必须登记进 registeredErrors")

	for _, decl := range decls {
		var found bool
		for _, e := range registeredErrors {
			if e.Code == decl.code {
				found = true
				break
			}
		}
		assert.True(t, found,
			"哨兵 %s（Code=%d）未登记进 registeredErrors：HTTPStatus(%d) 会误落入 E4 兜底段",
			decl.name, decl.code, decl.code)
	}
}

// TestSentinels_UniqueCode 守护业务码唯一：HTTPStatus 由 codeToHTTP 查表，
// 重复码会让后声明者静默覆盖先声明者，且无任何运行时信号。
func TestSentinels_UniqueCode(t *testing.T) {
	seen := make(map[int]string, len(registeredErrors))
	for _, decl := range parseSentinelDecls(t) {
		prev, dup := seen[decl.code]
		assert.False(t, dup, "业务码 %d 重复：%s 与 %s", decl.code, prev, decl.name)
		seen[decl.code] = decl.name
	}
	assert.Len(t, seen, len(registeredErrors), "registeredErrors 的元素个数须与唯一业务码个数一致")
}

// TestSentinels_HTTPStatusMatchesDeclaration 守护哨兵声明行与该码的映射结果不漂移：
// 这里以源码声明的 HTTPStatus 为准，与 HTTPStatus(Code) 的查表结果交叉比对。
func TestSentinels_HTTPStatusMatchesDeclaration(t *testing.T) {
	for _, decl := range parseSentinelDecls(t) {
		require.NotZero(t, decl.code, "哨兵 %s 缺少 Code 字段", decl.name)
		assert.Equal(t, decl.httpStatus, HTTPStatus(decl.code), "哨兵 %s 的 HTTP 状态与 HTTPStatus 表不一致", decl.name)
	}
}
