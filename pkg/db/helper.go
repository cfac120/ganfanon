// Package db 提供 database/sql 轻量封装（列名映射、Scan 辅助）。
// 本包的 package doc 唯一一处即在本文件。
//
// 主要导出面：
//   - 连接与事务：NewMySQL / MySQLDSN / WithTx
//   - 读写辅助：InsertRow / ScanRows / ScanValues / ScanValue
//   - SQL 组装：InClause / Paginate / UpdateWithVersion（乐观锁）
//   - 标识符与 tag 口径：ValidTableName / ValidTableNamePattern / TagColumn
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"
)

// maxPage 为 page 的上界，也是分页数值口径的唯一事实源：HTTP 侧的
// middleware.PagingQuery 不再重复设 max（binding tag 是字符串字面量、无法
// 插值常量），上界一律在本函数判定。
//
// 上界 1e6 与 proto 注解（buf.validate 的 lte:1000000）同值，本包是这套数值的权威源，
// 不得单独收紧：收紧会让 proto 已放行的合法翻页在服务层被拒。
//
// 技术理由：offset = (page-1)*pageSize 在 page 极大时会 int 溢出翻成
// 负数，生成非法的负 OFFSET（MySQL 语法错误 → 500，而非预期的 400）。
// 上界内最大偏移 1e6 × 100 = 1e8，32 位与 64 位 int 均远未溢出。
const maxPage = 1_000_000

// Paginate 标准化分页参数，返回 limit 和 offset。
//
// 默认值：pageSize≤0 时设为 20，page==0 时设为 1。
// page<0 或 page>maxPage 返回错误；pageSize 最大为 100，超过返回错误。
func Paginate(page, pageSize int) (limit, offset int, err error) {
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		return 0, 0, fmt.Errorf("page_size exceeds max 100")
	}
	if page < 0 {
		return 0, 0, fmt.Errorf("page must not be negative")
	}
	if page == 0 {
		page = 1
	}
	if page > maxPage {
		return 0, 0, fmt.Errorf("page exceeds max %d", maxPage)
	}
	offset = (page - 1) * pageSize
	limit = pageSize
	return
}

// InClause 从列名和值列表构建参数化的 SQL IN 子句。
//
// 调用者负责添加 WHERE/AND/OR 前缀。
//
// 示例：
//
//	query, args, _ := db.InClause("status", []any{"active", "pending"})
//	// query = "status IN (?,?)", args = ["active", "pending"]
func InClause(column string, values []any) (string, []any, error) {
	if column == "" || len(values) == 0 {
		return "", nil, fmt.Errorf("pkg/db: InClause: column/values must not be empty")
	}
	if !ValidTableName(column) {
		return "", nil, fmt.Errorf("pkg/db: InClause: invalid column name %q", column)
	}
	query := fmt.Sprintf("%s IN (%s)", column, placeholders(len(values)))
	return query, values, nil
}

// placeholders 生成 n 个逗号分隔的 "?" 占位符（如 3 → "?,?,?"）。
// InClause / InsertRow 共用，占位符生成口径单点维护。
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// UpdateVersionOpt 配置 UpdateWithVersion 乐观锁 UPDATE 的参数。
//
// 函数组装的最终 SQL 为：
//
//	UPDATE {Table} SET version = version + 1, {Set} WHERE {Where} AND version = ?
//
// 调用方不得在 Set 或 Where 中包含任何 version 列逻辑，版本管理由函数全权负责。
//
// Set 与 Where 不接受任意 SQL 片段，只有下列骨架（token 级白名单）：
//
//	Set   := col "=" "?" ( "," col "=" "?" )*
//	Where := cond ( ( "AND" | "OR" ) cond )*
//	cond  := col ( "=" | "<>" | "!=" | "<" | "<=" | ">" | ">=" ) "?" | col "IS" [ "NOT" ] "NULL"
//
// col 必须为合法 SQL 标识符（口径同 ValidTableName），值一律走 "?" 占位符；
// 引号标识符、字面量、函数调用、注释（-- /* #）、语句分隔符（;）等一律拒绝。
type UpdateVersionOpt struct {
	Table   string // 表名，如 "orders"
	Set     string // SET 字段（不含 version），如 "status = ?, updated_at = ?"
	Where   string // WHERE 条件（不含 version），如 "id = ?"
	Version int    // 当前版本号，用于并发校验
}

// UpdateWithVersion 执行带乐观锁的 UPDATE。
//
// 根据 opt.Table / opt.Set / opt.Where 显式组装 SQL，自动注入
// "version = version + 1" 至 SET、"AND version = ?" 至 WHERE，
// opt.Version 作为末尾参数化参数传入。
//
// 成功返回 (true, nil)，版本冲突（RowsAffected == 0）返回 (false, nil)，
// 数据库或参数校验错误返回 (false, error)。
func UpdateWithVersion(
	ctx context.Context, db *sql.DB, opt UpdateVersionOpt, args ...any,
) (bool, error) {
	if db == nil {
		return false, fmt.Errorf("pkg/db: UpdateWithVersion: db is nil")
	}
	if opt.Table == "" || opt.Set == "" || opt.Where == "" {
		return false, fmt.Errorf("pkg/db: UpdateWithVersion: Table, Set, Where must not be empty")
	}
	if !ValidTableName(opt.Table) {
		return false, fmt.Errorf("pkg/db: UpdateWithVersion: invalid table name %q", opt.Table)
	}
	// Set / Where 走 token 级白名单 + 结构校验，
	// 拼进 SQL 的内容只由「已校验列名 + 固定骨架」构成。
	if err := validateFragments(opt); err != nil {
		return false, err
	}

	query := fmt.Sprintf(
		"UPDATE %s SET version = version + 1, %s WHERE %s AND version = ?",
		opt.Table, opt.Set, opt.Where,
	)
	// 不就地 append 调用方的变参切片：若 args 以 vals... 展开且 cap>len，
	// append 会写入 vals 后备数组，覆盖调用方数据。显式拷贝规避别名。
	allArgs := make([]any, 0, len(args)+1)
	allArgs = append(allArgs, args...)
	allArgs = append(allArgs, opt.Version)

	res, err := db.ExecContext(ctx, query, allArgs...)
	if err != nil {
		return false, fmt.Errorf("pkg/db: update with version: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		// 不可静默当作「版本冲突」：驱动不支持 RowsAffected 时应显式报错，
		// 否则调用方会误走冲突分支（false, nil）。
		return false, fmt.Errorf("pkg/db: update with version: rows affected: %w", err)
	}
	return rows > 0, nil
}

// WithTx 执行事务操作，自动处理提交和回滚。
//
// fn 返回 nil 时提交事务；返回 error 或 panic 时回滚。
// panic 回滚后重新抛出，保证调用方能感知到 panic。
func WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	if db == nil {
		return fmt.Errorf("pkg/db: WithTx: db is nil")
	}
	if fn == nil {
		return fmt.Errorf("pkg/db: WithTx: fn is nil")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pkg/db: begin tx: %w", err)
	}

	defer func() {
		if r := recover(); r != nil {
			if rbErr := tx.Rollback(); rbErr != nil {
				// panic 路径无法回传 error，仅记录；logError 自身不会 panic
				// （logger 未就绪时静默丢弃日志，见其注释），不会用新 panic
				// 覆盖原始 panic（r）。
				logError(ctx, "tx rollback failed after panic",
					zap.Error(rbErr),
				)
			}
			panic(r)
		}
	}()

	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			logError(ctx, "tx rollback failed",
				zap.Error(rbErr),
				zap.NamedError("fn_error", err),
			)
			// fn 的 error 仍可由 errors.Is / errors.As 判定（errors.Join 保留链）。
			return errors.Join(err, fmt.Errorf("pkg/db: rollback: %w", rbErr))
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("pkg/db: commit tx: %w", err)
	}
	return nil
}

// fragmentLexeme 把 SET / WHERE 片段切成词法单元：空白 / 占位符 ? / 比较运算符 /
// 标点 / 其余连续字符（词）。
//
// 「词」的口径故意放宽（` " ; - @ $ \ 等字符都算词内字符），是否合法交
// validateSetTokens / validateWhereTokens 按位置判定：列名位置必须过
// ValidTableName，其余位置只接受固定骨架。这样任何未预期构造都会被拒
// （fail-closed），而不是被裸拼进 SQL。
var fragmentLexeme = regexp.MustCompile(`\s+|\?|<=|>=|<>|!=|[=<>(),]|[^\s(),?=<>!]+`)

// fragmentKeywords 为片段骨架关键字，不得出现在列名位置。
var fragmentKeywords = map[string]bool{"and": true, "or": true, "is": true, "not": true, "null": true}

// reservedVersionColumn 是本函数全权管理的列名，不得出现在 Set / Where 中。
//
// 最终 SQL 恒含
// "SET version = version + 1" 与 "AND version = ?"，若调用方的片段再带一次 version：
//
//	Set带 version  → "SET version = version + 1, status = ?, version = ?"，
//	  MySQL 对同列多次赋值**后者覆盖前者**，任意 version 值直接落库，破坏 version
//	  单调性 → 其他写方遇到 ABA（值回退）而误判「无冲突」；
//	Where 带 version → 锁谓词由调用方控制（如 "version >= ?" 恒真），
//	  RowsAffected > 0 恒成立，乐观锁被静默废掉且不报错。
//
// 即便语法合法（version 是合法标识符、能过 ValidTableName），语义已被破坏，故在
// 校验期直接拒绝。
const reservedVersionColumn = "version"

// fragmentComparisonOps 为 cond 允许的比较运算符。
var fragmentComparisonOps = map[string]bool{
	"=": true, "<>": true, "!=": true, "<": true, "<=": true, ">": true, ">=": true,
}

// tokenizeFragment 切分片段并丢弃空白；出现词法白名单外的字符即报错。
func tokenizeFragment(fragment, what string) ([]string, error) {
	tokens := make([]string, 0, 8)
	rest := fragment
	for rest != "" {
		lex := fragmentLexeme.FindString(rest)
		if lex == "" || !strings.HasPrefix(rest, lex) {
			r, _ := utf8.DecodeRuneInString(rest)
			return nil, fmt.Errorf("pkg/db: UpdateWithVersion: %s contains illegal character %q", what, r)
		}
		rest = rest[len(lex):]
		if strings.TrimSpace(lex) == "" {
			continue
		}
		tokens = append(tokens, lex)
	}
	return tokens, nil
}

// validateColumnToken 校验列名位置 token：必须为合法 SQL 标识符
// （口径同 ValidTableName），不是片段骨架关键字，且不是本函数全权管理的 version 列。
func validateColumnToken(tok, what string) error {
	if fragmentKeywords[strings.ToLower(tok)] {
		return fmt.Errorf("pkg/db: UpdateWithVersion: %s: unexpected keyword %q in column position", what, tok)
	}
	if !ValidTableName(tok) {
		return fmt.Errorf("pkg/db: UpdateWithVersion: %s: invalid column name %q", what, tok)
	}
	// version 由本函数统一注入（SET version = version + 1 / AND version = ?），
	// 调用方再带一次会破坏乐观锁语义——即使语法合法也必须拒（见 reservedVersionColumn）。
	if strings.EqualFold(tok, reservedVersionColumn) {
		return fmt.Errorf("pkg/db: UpdateWithVersion: %s: column %q is managed by this function and must not appear in %s", what, tok, what)
	}
	return nil
}

// validateSetTokens 校验 SET 片段结构：col "=" "?"（多列以 , 分隔）。
func validateSetTokens(tokens []string) error {
	if len(tokens) == 0 {
		return fmt.Errorf("pkg/db: UpdateWithVersion: Set must contain at least one column assignment")
	}
	for i := 0; i < len(tokens); {
		col := tokens[i]
		if err := validateColumnToken(col, "Set"); err != nil {
			return err
		}
		i++
		if i >= len(tokens) || tokens[i] != "=" {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Set: column %q must be followed by \"=?\"", col)
		}
		i++
		if i >= len(tokens) || tokens[i] != "?" {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Set: column %q must be assigned a \"?\" placeholder", col)
		}
		i++
		if i == len(tokens) {
			return nil
		}
		if tokens[i] != "," {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Set: expected \",\" between assignments, got %q", tokens[i])
		}
		i++
		// 逗号后必须还有完整赋值：尾随逗号会生成 "col = ?, WHERE ..." 的畸形 SQL，
		// 语法错误延迟到 DB 侧才暴露，校验期即拒绝。
		if i == len(tokens) {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Set: trailing \",\" after last assignment")
		}
	}
	return nil
}

// validateWhereTokens 校验 WHERE 片段结构：
//
//	cond  := col (("="|"<>"|"!="|"<"|"<="|">"|">=") "?" | "IS" ["NOT"] "NULL")
//	where := cond (("AND"|"OR") cond)*
func validateWhereTokens(tokens []string) error {
	for i := 0; ; {
		if i >= len(tokens) {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Where: expected a column condition")
		}
		col := tokens[i]
		if err := validateColumnToken(col, "Where"); err != nil {
			return err
		}
		i++
		if i >= len(tokens) {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Where: column %q must be followed by an operator", col)
		}
		switch op := tokens[i]; {
		case fragmentComparisonOps[op]:
			i++
			if i >= len(tokens) || tokens[i] != "?" {
				return fmt.Errorf("pkg/db: UpdateWithVersion: Where: column %q must be compared to a \"?\" placeholder", col)
			}
			i++
		case strings.EqualFold(op, "IS"):
			i++
			if i < len(tokens) && strings.EqualFold(tokens[i], "NOT") {
				i++
			}
			if i >= len(tokens) || !strings.EqualFold(tokens[i], "NULL") {
				return fmt.Errorf("pkg/db: UpdateWithVersion: Where: expected \"NULL\" after %q IS", col)
			}
			i++
		default:
			return fmt.Errorf("pkg/db: UpdateWithVersion: Where: unsupported operator %q after column %q", op, col)
		}
		if i == len(tokens) {
			return nil
		}
		if conj := tokens[i]; !strings.EqualFold(conj, "AND") && !strings.EqualFold(conj, "OR") {
			return fmt.Errorf("pkg/db: UpdateWithVersion: Where: expected \"AND\" or \"OR\", got %q", conj)
		}
		i++
	}
}

// validateFragments 校验 Set / Where 片段：token 级白名单 + 结构骨架。
func validateFragments(opt UpdateVersionOpt) error {
	setTokens, err := tokenizeFragment(opt.Set, "Set")
	if err != nil {
		return err
	}
	if err := validateSetTokens(setTokens); err != nil {
		return err
	}
	whereTokens, err := tokenizeFragment(opt.Where, "Where")
	if err != nil {
		return err
	}
	return validateWhereTokens(whereTokens)
}
