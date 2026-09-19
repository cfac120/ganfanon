// Package logger provides a zap-based structured logger with rotation, trace context,
// and audit helpers for CeramicTrade microservices.
//
// 契约要点（requirements.md §3.1 / GC43 / GC46）：
//   - 输出落点（L2 / L7）：development = stderr console（彩色）+ JSON 文件（本地 compose 采集链路）；
//     production = JSON 单流 stdout（K8s 容器日志：kubelet → Filebeat，按 msg 分流到 ES）。
//   - 文件分流（仅 development 落点）：业务日志落 <svc>_log.json（默认保留 30 天），
//     审计日志落 <svc>_audit.json（默认保留 365 天），两个 lumberjack 独立轮转互不干扰；
//     production 落点为单流 stdout，业务/审计仍分两个 core 输出，由 Filebeat 按 msg 路由（GC46）。
//   - 默认值：mode=production、level=info（GC43 登记默认；LOG_MODE / LOG_LEVEL 显式注入时覆盖）。
//   - 环境变量：SERVICE_NAME（必填）、LOG_MODE / LOG_LEVEL / LOG_DIR /
//     LOG_MAX_SIZE_MB / LOG_MAX_BACKUPS / LOG_MAX_AGE_DAYS /
//     LOG_AUDIT_MAX_SIZE_MB / LOG_AUDIT_MAX_BACKUPS / LOG_AUDIT_MAX_AGE_DAYS；
//     **空串一律视为未设置**（走默认值）。
//   - 脱敏（GC46 / L21）：Audit / AuditFailure / AuditWithFields 的字符串字段统一做邮箱脱敏
//     （a***@b.com）；应用日志需脱敏时直接复用 MaskEmail。
//     口令 / OTP code / access·refresh token / pay_token / 私钥与证书 PEM / S3·SMTP 凭据
//     属「禁止入日志字段」，一律不得作为日志字段传入；redactCore 在 core 树内层做
//     key deny-list 兜底，命中即替换为 [REDACTED]，防止调用方误传。
//   - 审计不受 LOG_LEVEL 过滤（§3.1 收尾口径）：审计按 msg 走独立 core、固定 Info 门槛，
//     LOG_LEVEL=error 时 Audit / AuditFailure 仍照常落盘，保证 GC46 的 365 天审计链不断档。
package logger

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gopkg.in/natefinch/lumberjack.v2"
)

// logger is the package-level singleton, initialized by New, MustNew, or NewFromEnv.
// 用 atomic.Pointer 承载：初始化 / 测试注入与并发读取（L、LFromContext）之间无数据竞争。
var logger atomic.Pointer[zap.Logger]

// logOptions holds all configurable parameters for the logger.
type logOptions struct {
	mode    string
	service string
	logDir  string
	// logDirSet 区分「显式配置了日志目录」与零值默认：production 落点为 stdout，
	// 显式配置 LOG_DIR / WithLogDir 却用 production 属配置冲突，fail-fast 而非静默忽略。
	logDirSet bool
	level     zapcore.Level
	// 默认级别一律 info（GC43），与 mode 无关；WithLevel 显式设置时覆盖。
	maxSizeMB  int
	maxBackups int
	maxAgeDays int
	// 审计侧独立保留窗口（GC46：365 天审计链）——不与业务侧共用 lumberjack，
	// 避免业务日志 30 天轮转把审计备份一起清掉。
	auditMaxSizeMB  int
	auditMaxBackups int
	auditMaxAgeDays int
}

// WithOption is a functional option for New, following the Go functional options pattern.
type WithOption func(options *logOptions) error

// New creates a logger with the given functional options and returns a cleanup function.
// The caller must defer or call the cleanup function before process exit.
func New(options ...WithOption) (func(), error) {
	defaultopt := logOptions{
		// GC43 环境变量全表的登记默认：LOG_MODE=production、LOG_LEVEL=info。
		mode:       "production",
		service:    "test_svc",
		logDir:     "./logs",
		level:      zapcore.InfoLevel,
		maxSizeMB:  100,
		maxBackups: 10,
		maxAgeDays: 30,
		// 文件落点默认（仅 development 生效）：审计保留 365 天（GC46），备份数放大到 100。
		auditMaxSizeMB:  100,
		auditMaxBackups: 100,
		auditMaxAgeDays: 365,
	}

	for _, f := range options {
		err := f(&defaultopt)
		if err != nil {
			return nil, fmt.Errorf("logger init failed: %w", err)
		}
	}

	// 落点选择（L2 / L7）：production = JSON 单流 stdout（K8s 容器日志）；
	// development = console(stderr) + 业务/审计两个 JSON 文件（本地 compose 采集链路）。
	// 显式配置日志目录却用 production 属配置冲突：fail-fast，避免「以为在写文件、实际丢弃」。
	if defaultopt.mode == "production" && defaultopt.logDirSet {
		return nil, fmt.Errorf("logger init failed: LOG_DIR/WithLogDir is only used by development mode (production writes to stdout)")
	}

	var (
		core    zapcore.Core
		closers []io.Closer
	)
	if defaultopt.mode == "development" {
		// 初始化期验证日志目录/两个日志文件均可写（fail-fast）：挂载或权限异常不必等到首次写日志才暴露。
		if err := probeLogFiles(defaultopt.logDir, defaultopt.service); err != nil {
			return nil, fmt.Errorf("logger init failed: %w", err)
		}

		businessWriter := &lumberjack.Logger{
			Filename:   filepath.Join(defaultopt.logDir, defaultopt.service+businessLogSuffix),
			MaxSize:    defaultopt.maxSizeMB,
			MaxAge:     defaultopt.maxAgeDays,
			MaxBackups: defaultopt.maxBackups,
		}
		auditWriter := &lumberjack.Logger{
			Filename:   filepath.Join(defaultopt.logDir, defaultopt.service+auditLogSuffix),
			MaxSize:    defaultopt.auditMaxSizeMB,
			MaxAge:     defaultopt.auditMaxAgeDays,
			MaxBackups: defaultopt.auditMaxBackups,
		}
		closers = append(closers, businessWriter, auditWriter)
		core = buildDevCore(&defaultopt, businessWriter, auditWriter)
	} else {
		core = buildProdCore(&defaultopt, os.Stdout)
	}

	l := zap.New(core, zap.Fields(zap.String("service", defaultopt.service)))
	logger.Store(l)

	// sync.Once prevents a double-Sync panic if the cleanup function is
	// called more than once (e.g., deferred in multiple places).
	var once sync.Once
	return func() {
		once.Do(func() {
			syncQuietly(l)
			// 关闭文件句柄（仅 development 落点有）：重复 New 不再累积写入器。
			for _, c := range closers {
				if err := c.Close(); err != nil {
					fmt.Fprintf(os.Stderr, "logger close writer failed: %v\n", err)
				}
			}
		})
	}, nil
}

// 日志文件名后缀：业务与审计各一份，两个 lumberjack 独立轮转，互不干扰保留窗口。
const (
	businessLogSuffix = "_log.json"
	auditLogSuffix    = "_audit.json"
)

// MustNew creates a logger with the given options. It panics on error.
func MustNew(options ...WithOption) func() {
	cleanup, err := New(options...)
	if err != nil {
		panic(fmt.Sprintf("logger init failed: %v", err))
	}
	return cleanup
}

// MustNewFromEnv creates a logger configured from environment variables.
// It panics on error (e.g., SERVICE_NAME is missing), which is appropriate
// during startup before any logger is available.
func MustNewFromEnv() func() {
	cleanup, err := NewFromEnv()
	if err != nil {
		panic(fmt.Sprintf("logger init from env failed: %v", err))
	}
	return cleanup
}

// NewFromEnv creates a logger configured from environment variables.
// SERVICE_NAME is required; all other env vars fall back to defaults.
// 空串按未设置处理（`.env` 中 `LOG_LEVEL=` 表示「留空随 mode 自动选择」，不得视为非法值）。
func NewFromEnv() (func(), error) {
	service := os.Getenv("SERVICE_NAME")
	if service == "" {
		return nil, errors.New("SERVICE_NAME environment variable is required")
	}

	options := []WithOption{WithServiceName(service)}

	if mode := os.Getenv("LOG_MODE"); mode != "" {
		options = append(options, WithMode(mode))
	}

	if levelStr := os.Getenv("LOG_LEVEL"); levelStr != "" {
		options = append(options, WithLevel(levelStr))
	}

	if logDir := os.Getenv("LOG_DIR"); logDir != "" {
		options = append(options, WithLogDir(logDir))
	}

	rotOpts, err := rotationFromEnv()
	if err != nil {
		return nil, err
	}
	options = append(options, rotOpts...)

	return New(options...)
}

// L returns the global zap.Logger. Must be called after initialization.
func L() *zap.Logger {
	l := logger.Load()
	if l == nil {
		panic("pkg/logger: not initialized (call New/MustNew/NewFromEnv first)")
	}
	return l
}

// S returns the global zap.SugaredLogger for printf-style logging.
func S() *zap.SugaredLogger {
	return L().Sugar()
}

// LFromContext returns a logger with trace_id and span_id from ctx, or the base logger if unavailable.
func LFromContext(ctx context.Context) *zap.Logger {
	base := L()

	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.IsValid() {
		// Gracefully degrade: return the base logger so callers never get nil.
		return base
	}

	return base.With(
		zap.String("trace_id", spanCtx.TraceID().String()),
		zap.String("span_id", spanCtx.SpanID().String()),
	)
}

// SFromContext returns a sugared logger with trace context from ctx.
func SFromContext(ctx context.Context) *zap.SugaredLogger {
	return LFromContext(ctx).Sugar()
}

// WithMode sets the logger mode: "development" (stderr console + JSON files) or
// "production" (single JSON stream to stdout).
func WithMode(mode string) WithOption {
	return func(options *logOptions) error {
		if mode != "development" && mode != "production" {
			return fmt.Errorf("invalid log mode: %s", mode)
		}
		options.mode = mode
		return nil
	}
}

// WithLogDir sets the log output directory（仅 development 落点生效）。
// 只赋值不建目录：建目录与可写探测统一收敛到 probeLogFiles 单一职责，避免
// 同一条错误消息（"failed to create directory"）在 New 调用链上出现两次分不清来源。
// 显式配置本项即视为「文件落点」意图，与 production（stdout 落点）冲突时 New 会 fail-fast。
func WithLogDir(dir string) WithOption {
	return func(options *logOptions) error {
		if dir == "" {
			return errors.New("log dir must not be empty")
		}
		options.logDir = dir
		options.logDirSet = true
		return nil
	}
}

// serviceNameRe 限定 SERVICE_NAME 只能包含安全字符：首字符为字母/数字，后续允许
// 字母/数字/下划线/点/连字符，长度 1-64。目的是拦截路径穿越（../ / 绝对路径 / 控制字符），
// 因为 SERVICE_NAME 直接拼接到 filepath.Join(logDir, service+"_log.json") 与探针路径上。
var serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// WithServiceName sets the service name field in every log entry.
// 同时作为日志文件名前缀，因此必须拦截 ../ / 控制字符等非法字符（GR100 路径穿越）。
func WithServiceName(svc string) WithOption {
	return func(options *logOptions) error {
		if svc == "" {
			return errors.New("service name must not be empty")
		}
		if !serviceNameRe.MatchString(svc) {
			return fmt.Errorf("service name %q must match %s (alnum start; alnum/._- follow; len 1-64)", svc, serviceNameRe.String())
		}
		options.service = svc
		return nil
	}
}

// WithLevel sets the minimum log level. Overrides the mode-based default.
// 仅接受 L5 登记的四档：debug / info / warn / error（大小写不敏感）。
func WithLevel(level string) WithOption {
	return func(options *logOptions) error {
		level, err := strToLevel(level)
		if err != nil {
			return err
		}
		options.level = level
		return nil
	}
}

// WithRotation configures log file rotation for the business log (<svc>_log.json):
// max file size (MB), max retained backups, and max age (days).
// maxBackups 与 maxAgeDays 不允许同时为 0：lumberjack 在该组合下永不清理备份（磁盘无界增长）。
func WithRotation(maxSizeMB, maxBackups, maxAgeDays int) WithOption {
	return func(options *logOptions) error {
		if maxSizeMB < 1 || maxSizeMB > 1024 {
			return fmt.Errorf("maxSizeMB must be between 1 and 1024, got %d", maxSizeMB)
		}
		if maxBackups < 0 || maxBackups > 100 {
			return fmt.Errorf("maxBackups must be between 0 and 100, got %d", maxBackups)
		}
		if maxAgeDays < 0 || maxAgeDays > 365 {
			return fmt.Errorf("maxAgeDays must be between 0 and 365, got %d", maxAgeDays)
		}
		if maxBackups == 0 && maxAgeDays == 0 {
			return errors.New("maxBackups and maxAgeDays cannot both be 0 (backups would never be cleaned up)")
		}
		options.maxSizeMB = maxSizeMB
		options.maxBackups = maxBackups
		options.maxAgeDays = maxAgeDays
		return nil
	}
}

// WithAuditRotation configures rotation for the audit log (<svc>_audit.json，仅 development 落点).
// 审计链保留下限 365 天（GC46），不允许设得更短；上限 3650 天（~10 年）避免误配导致磁盘爆。
// maxBackups 上限 1000：100MB × 1000 = 100GB 已是单服务审计合理上限。
func WithAuditRotation(maxSizeMB, maxBackups, maxAgeDays int) WithOption {
	return func(options *logOptions) error {
		if maxSizeMB < 1 || maxSizeMB > 1024 {
			return fmt.Errorf("audit maxSizeMB must be between 1 and 1024, got %d", maxSizeMB)
		}
		if maxBackups < 0 || maxBackups > 1000 {
			return fmt.Errorf("audit maxBackups must be between 0 and 1000, got %d", maxBackups)
		}
		if maxAgeDays < 365 || maxAgeDays > 3650 {
			return fmt.Errorf("audit maxAgeDays must be between 365 (GC46) and 3650, got %d", maxAgeDays)
		}
		options.auditMaxSizeMB = maxSizeMB
		options.auditMaxBackups = maxBackups
		options.auditMaxAgeDays = maxAgeDays
		return nil
	}
}

// newJSONEncoder 构造文件 / stdout 共用的 JSON 编码器。
//
// ts 用整数毫秒：与 ES 索引模板（scripts/init-es.sh）`ts: date` 的默认 format
// （strict_date_optional_time||epoch_millis）对齐，避免浮点秒被按毫秒解释。
// 注：zap 自带的 EpochMillisTimeEncoder 输出浮点毫秒，故此处自定义整数编码器。
func newJSONEncoder() zapcore.Encoder {
	cfg := zap.NewProductionEncoderConfig()
	cfg.EncodeTime = epochMillisEncoder
	return zapcore.NewJSONEncoder(cfg)
}

// buildDevCore 组装 development 落点：stderr console（彩色，不分流）+ 业务/审计两个 JSON 文件。
//
// core 树结构（由内到外）：
//
//	ioCore (encoder + writer + level)
//	  └─ redactCore (GC46 key deny-list 兜底)
//	       └─ auditFilterCore (msg 分流：keepAudit true/false)
//
// 两个 auditFilterCore 各挂各的 lumberjack（业务 vs 审计），Tee 后给到 logger。
// redactCore 置于 auditFilterCore 内层保证：（1）auditFilterCore.Check 先做 msg 分流，
// （2）内层 ioCore.Check 再做 level 判定，（3）命中后 AddCore(redactCore)，写出前统一 redact。
func buildDevCore(option *logOptions, businessWriter, auditWriter *lumberjack.Logger) zapcore.Core {
	jsonEncoder := newJSONEncoder()

	businessFileCore := auditFilterCore{
		Core: redactCore{
			Core: zapcore.NewCore(jsonEncoder, zapcore.AddSync(businessWriter), option.level),
		},
		keepAudit: false,
	}
	auditFileCore := auditFilterCore{
		// 审计固定 Info 门槛：LOG_LEVEL 调高（如 error）时 Audit(Info) / AuditFailure(Warn)
		// 仍照常落盘，审计链不得因日志级别调整而断档（§3.1 收尾口径）。
		Core: redactCore{
			Core: zapcore.NewCore(jsonEncoder, zapcore.AddSync(auditWriter), zapcore.InfoLevel),
		},
		keepAudit: true,
	}

	consoleEncoderCfg := zap.NewDevelopmentEncoderConfig()
	// L2：dev console 为彩色
	consoleEncoderCfg.EncodeLevel = zapcore.CapitalColorLevelEncoder
	consoleEncoder := zapcore.NewConsoleEncoder(consoleEncoderCfg)
	// console 不做 msg 分流（dev 时业务与审计都要看到），但仍过 deny-list 兜底。
	consoleCore := redactCore{
		Core: zapcore.NewCore(consoleEncoder, zapcore.AddSync(os.Stderr), option.level),
	}

	return zapcore.NewTee(consoleCore, businessFileCore, auditFileCore)
}

// buildProdCore 组装 production 落点：JSON 单流 stdout（K8s 容器日志）。
// 业务/审计仍分两个 core（审计固定 Info 门槛，不受 LOG_LEVEL 影响），互斥分流后写同一个
// stdout，由 Filebeat 按 msg 路由到 logs-app-* / logs-audit-*（GC46）。
// 无文件写入器、无目录探测、无 lumberjack：轮转与保留交给 kubelet 与 ES ILM。
func buildProdCore(option *logOptions, w io.Writer) zapcore.Core {
	jsonEncoder := newJSONEncoder()
	syncer := zapcore.AddSync(w)

	businessCore := auditFilterCore{
		Core: redactCore{
			Core: zapcore.NewCore(jsonEncoder, syncer, option.level),
		},
		keepAudit: false,
	}
	auditCore := auditFilterCore{
		Core: redactCore{
			Core: zapcore.NewCore(jsonEncoder, syncer, zapcore.InfoLevel),
		},
		keepAudit: true,
	}
	return zapcore.NewTee(businessCore, auditCore)
}

// auditFilterCore 按 msg 是否审计消息（GC46 分流判据，与 Filebeat 路由同源）过滤日志：
// keepAudit=true 只放行审计、false 只放行业务日志；两者互斥，配合 NewTee 实现分流不重复。
type auditFilterCore struct {
	zapcore.Core
	keepAudit bool
}

// With 保留过滤器（zap 在 WithFields / LFromContext 注入字段时会重建 core）。
func (c auditFilterCore) With(fields []zapcore.Field) zapcore.Core {
	return auditFilterCore{Core: c.Core.With(fields), keepAudit: c.keepAudit}
}

// Check 先按 msg 判据分流，再交给内层 core 做级别判定。
func (c auditFilterCore) Check(ent zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if isAuditMessage(ent.Message) != c.keepAudit {
		return ce
	}
	return c.Core.Check(ent, ce)
}

// isAuditMessage 判断 msg 是否为审计消息（Audit / AuditWithFields 为 audit；AuditFailure 为 audit_failure）。
func isAuditMessage(msg string) bool {
	return msg == auditLogMessage || msg == auditFailureMessage
}

// epochMillisEncoder 输出整数毫秒（ES `date` 默认 format epoch_millis 的整数语义；
// zap 自带 EpochMillisTimeEncoder 为浮点毫秒，可能被 ES 拒收）。
func epochMillisEncoder(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
	enc.AppendInt64(t.UnixMilli())
}

// levelMap 为 L5 登记的四档级别（dpanic / panic / fatal 不在契约内，不接受）。
var levelMap = map[string]zapcore.Level{
	"debug": zapcore.DebugLevel,
	"info":  zapcore.InfoLevel,
	"warn":  zapcore.WarnLevel,
	"error": zapcore.ErrorLevel,
}

// strToLevel converts a case-insensitive level string to a zapcore.Level.
func strToLevel(levelstr string) (zapcore.Level, error) {
	level, ok := levelMap[strings.ToLower(levelstr)]
	if !ok {
		return 0, fmt.Errorf("invalid log level: %s", levelstr)
	}
	return level, nil
}

// rotationFromEnv assembles rotation options from environment variables.
// Returns nil if no rotation env vars are set, so defaults apply.
// When any are set, missing (or empty) ones fall back to defaults via getEnvIntOrDefault.
// 业务与审计两组环境变量各自独立触发：只设 LOG_AUDIT_MAX_* 不会影响业务默认，反之亦然。
func rotationFromEnv() ([]WithOption, error) {
	var opts []WithOption

	if envAnySet("LOG_MAX_SIZE_MB", "LOG_MAX_BACKUPS", "LOG_MAX_AGE_DAYS") {
		sizeMB, err := getEnvIntOrDefault("LOG_MAX_SIZE_MB", 100)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		backups, err := getEnvIntOrDefault("LOG_MAX_BACKUPS", 10)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		age, err := getEnvIntOrDefault("LOG_MAX_AGE_DAYS", 30)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		opts = append(opts, WithRotation(sizeMB, backups, age))
	}

	if envAnySet("LOG_AUDIT_MAX_SIZE_MB", "LOG_AUDIT_MAX_BACKUPS", "LOG_AUDIT_MAX_AGE_DAYS") {
		sizeMB, err := getEnvIntOrDefault("LOG_AUDIT_MAX_SIZE_MB", 100)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		backups, err := getEnvIntOrDefault("LOG_AUDIT_MAX_BACKUPS", 100)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		age, err := getEnvIntOrDefault("LOG_AUDIT_MAX_AGE_DAYS", 365)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		opts = append(opts, WithAuditRotation(sizeMB, backups, age))
	}

	return opts, nil
}

// envAnySet 任一 key 非空即视为已设置（空串一律视为未设置，走默认值）。
func envAnySet(keys ...string) bool {
	for _, k := range keys {
		if os.Getenv(k) != "" {
			return true
		}
	}
	return false
}

// getEnvIntOrDefault reads an env var as int, returning the default if unset or empty.
func getEnvIntOrDefault(key string, defaultVal int) (int, error) {
	s := os.Getenv(key)
	if s == "" {
		return defaultVal, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value for %s: %w", key, err)
	}
	return v, nil
}

// probeLogFiles 初始化期检查日志目录与两个日志文件均可写（fail-fast，仅 development 落点）：
// 目录不可创建 / 不可写，或既有日志文件不可写时立即返回 error。
// 目录可写探测用临时文件（用后即删），避免提前落空日志文件干扰 Filebeat 采集。
// Remove 失败不致命：探针目的（能否写）已达成，仅在 stderr 留面包屑便于运维排查。
func probeLogFiles(logDir, service string) error {
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", logDir, err)
	}
	if err := probeDirWritable(logDir); err != nil {
		return err
	}
	for _, suffix := range []string{businessLogSuffix, auditLogSuffix} {
		path := filepath.Join(logDir, service+suffix)
		if _, err := os.Stat(path); err != nil {
			continue // 文件尚未产生，目录可写已足够（lumberjack 首次写入时会创建）
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return fmt.Errorf("%s not writable: %w", path, err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("%s close failed: %w", path, err)
		}
	}
	return nil
}

// probeDirWritable 在目录内创建临时文件以验证可写性，Close 后 Remove。
// Remove 失败仅警告不返错：目录可写已验证，残留 .write-probe-* 下次启动会重新创建，
// 不致于让整个日志初始化因一次瞬时文件系统异常（EBUSY 等）失败。
func probeDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".write-probe-*")
	if err != nil {
		return fmt.Errorf("log directory %s not writable: %w", dir, err)
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("probe close failed: %w", err)
	}
	if err := os.Remove(name); err != nil {
		fmt.Fprintf(os.Stderr, "logger: probe file %s remove failed (non-fatal): %v\n", name, err)
	}
	return nil
}

// syncQuietly 落盘并忽略全部错误：cleanup 属进程收尾，Sync 失败（如 dev 模式
// stderr 不支持 fsync、写入器已关闭）已无处置手段，打印噪声反而不如静默。
func syncQuietly(l *zap.Logger) {
	_ = l.Sync()
}

// SetTestLogger replaces the global logger with the given one. Intended for
// tests only (e.g. injecting a zaptest observer core for audit assertions);
// pair with Reset in test cleanup. nil 传入直接 panic，避免后续 L() 以
// "not initialized" 报错时排障方向跑偏（Reset 是清空的唯一合法路径）。
func SetTestLogger(l *zap.Logger) {
	if l == nil {
		panic("pkg/logger: SetTestLogger(nil) not allowed; use Reset() to clear")
	}
	logger.Store(l)
}

// Reset clears the global logger. Intended for tests only.
func Reset() {
	logger.Store(nil)
}
