package logger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"strconv"
	"sync"

	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gopkg.in/natefinch/lumberjack.v2"
)

var logger *zap.Logger

type logOptions struct {
	mode       string
	service    string
	logDir     string
	level      zapcore.Level
	levelSet   bool
	maxSizeMB  int
	maxBackups int
	maxAgeDays int
}

type WithOption func(options *logOptions) error

func New(options ...WithOption) (func(), error) {
	defaultopt := logOptions{
		mode:       "development",
		service:    "test_svc",
		logDir:     "./logs",
		level:      zapcore.DebugLevel,
		maxSizeMB:  100,
		maxBackups: 10,
		maxAgeDays: 30,
	}

	for _, f := range options {
		err := f(&defaultopt)
		if err != nil {
			return nil, fmt.Errorf("logger init failed: %w", err)
		}
	}

	if !defaultopt.levelSet {
		defaultopt.level = defaultLevelForMode(defaultopt.mode)
	}

	core := buildCore(&defaultopt)
	logger = zap.New(core, zap.Fields(zap.String("service", defaultopt.service)))

	var once sync.Once
	return func() {
		once.Do(func() {
			if err := logger.Sync(); err != nil {
				fmt.Fprintf(os.Stderr, "logger sync failed: %v\n", err)
			}
		})
	}, nil
}

func MustNew(options ...WithOption) func() {
	cleanup, err := New(options...)
	if err != nil {
		panic(fmt.Sprintf("logger init failed: %v", err))
	}
	return cleanup
}

func NewFromEnv() (func(), error) {
	service, ok := os.LookupEnv("SERVICE_NAME")
	if !ok || service == "" {
		return nil, errors.New("SERVICE_NAME environment variable is required")
	}

	var options []WithOption
	options = append(options, WithServiceName(service))

	if mode, ok := os.LookupEnv("LOG_MODE"); ok {
		options = append(options, WithMode(mode))
	}

	if levelStr, ok := os.LookupEnv("LOG_LEVEL"); ok {
		options = append(options, WithLevel(levelStr))
	}

	if logDir, ok := os.LookupEnv("LOG_DIR"); ok {
		options = append(options, WithLogDir(logDir))
	}

	rotOpts, err := rotationFromEnv()
	if err != nil {
		return nil, err
	}
	options = append(options, rotOpts...)

	return New(options...)
}

// Must invoke the L() after New()/MustNew()/NewFromEnv()
func L() *zap.Logger {
	if logger == nil {
		panic("Logger need initial")
	}
	return logger
}

func S() *zap.SugaredLogger {
	if logger == nil {
		panic("Logger need initial")
	}
	return logger.Sugar()
}

// Must invoke the L() after New()/MustNew()/NewFromEnv()
func LFromContext(ctx context.Context) *zap.Logger {
	if logger == nil {
		panic("Logger need initial")
	}

	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.IsValid() {
		return logger
	}

	return logger.With(
		zap.String("trace_id", spanCtx.TraceID().String()),
		zap.String("span_id", spanCtx.SpanID().String()),
	)
}

func SFromContext(ctx context.Context) *zap.SugaredLogger {
	return LFromContext(ctx).Sugar()
}

func WithMode(mode string) WithOption {
	return func(options *logOptions) error {
		if mode != "development" && mode != "production" {
			return fmt.Errorf("invalid log mode: %s", mode)
		}
		options.mode = mode
		return nil
	}
}

func WithLogDir(dir string) WithOption {
	return func(options *logOptions) error {
		err := os.MkdirAll(dir, 0755)
		if err != nil {
			return fmt.Errorf("failed to create directory: %v", err)
		}
		options.logDir = dir
		return nil
	}
}

func WithServiceName(svc string) WithOption {
	return func(options *logOptions) error {
		if svc == "" {
			return errors.New("service name must not be empty")
		}
		options.service = svc
		return nil
	}
}

func WithLevel(level string) WithOption {
	return func(options *logOptions) error {
		level, err := strToLevel(level)
		if err != nil {
			return err
		}
		options.level = level
		options.levelSet = true
		return nil
	}
}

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
		options.maxSizeMB = maxSizeMB
		options.maxBackups = maxBackups
		options.maxAgeDays = maxAgeDays
		return nil
	}
}

func buildCore(option *logOptions) zapcore.Core {
	jsonEncoderCfg := zap.NewProductionEncoderConfig()
	jsonEncoder := zapcore.NewJSONEncoder(jsonEncoderCfg)

	fileWriter := lumberjack.Logger{
		Filename:   filepath.Join(option.logDir, option.service+"_log.json"),
		MaxSize:    option.maxSizeMB,
		MaxAge:     option.maxAgeDays,
		MaxBackups: option.maxBackups,
	}
	fileSyncer := zapcore.AddSync(&fileWriter)
	fileCore := zapcore.NewCore(jsonEncoder, fileSyncer, option.level)

	var core zapcore.Core
	if option.mode == "development" {
		consoleEncoderCfg := zap.NewDevelopmentEncoderConfig()
		consoleEncoder := zapcore.NewConsoleEncoder(consoleEncoderCfg)
		consoleSyncer := zapcore.AddSync(os.Stderr)
		consoleCore := zapcore.NewCore(consoleEncoder, consoleSyncer, option.level)
		core = zapcore.NewTee(consoleCore, fileCore)
	} else {
		core = fileCore
	}

	return core
}

func defaultLevelForMode(mode string) zapcore.Level {
	if mode == "production" {
		return zapcore.InfoLevel
	}
	return zapcore.DebugLevel
}

var levelMap = map[string]zapcore.Level{
	"debug":  zapcore.DebugLevel,
	"info":   zapcore.InfoLevel,
	"warn":   zapcore.WarnLevel,
	"error":  zapcore.ErrorLevel,
	"dpanic": zapcore.DPanicLevel,
	"panic":  zapcore.PanicLevel,
	"fatal":  zapcore.FatalLevel,
}

// 辅助函数:日志级别字符串到zapcore.Level的映射
func strToLevel(levelstr string) (zapcore.Level, error) {
	level, ok := levelMap[strings.ToLower(levelstr)]
	if !ok {
		return 0, fmt.Errorf("invalid log level: %s", levelstr)
	}
	return level, nil
}

// rotationFromEnv 从环境变量组装日志分割参数。
// 全不提供 → 返回空切片，使用 logOptions 默认值。
// 部分提供 → 提供的用 env 值，未提供的用默认值填充。
func rotationFromEnv() ([]WithOption, error) {
	_, hasSize := os.LookupEnv("LOG_MAX_SIZE_MB")
	_, hasBackups := os.LookupEnv("LOG_MAX_BACKUPS")
	_, hasAge := os.LookupEnv("LOG_MAX_AGE_DAYS")
	if !hasSize && !hasBackups && !hasAge {
		return nil, nil
	}

	maxSizeMB, err := getEnvIntOrDefault("LOG_MAX_SIZE_MB", 100)
	if err != nil {
		return nil, fmt.Errorf("logger: %w", err)
	}
	maxBackups, err := getEnvIntOrDefault("LOG_MAX_BACKUPS", 10)
	if err != nil {
		return nil, fmt.Errorf("logger: %w", err)
	}
	maxAgeDays, err := getEnvIntOrDefault("LOG_MAX_AGE_DAYS", 30)
	if err != nil {
		return nil, fmt.Errorf("logger: %w", err)
	}

	return []WithOption{WithRotation(maxSizeMB, maxBackups, maxAgeDays)}, nil
}

// getEnvIntOrDefault 读取环境变量并转为 int。未设置时返回默认值，设置了但非法则返回错误。
func getEnvIntOrDefault(key string, defaultVal int) (int, error) {
	s, ok := os.LookupEnv(key)
	if !ok {
		return defaultVal, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value for %s: %w", key, err)
	}
	return v, nil
}

// 辅助函数:仅供测试用
func Reset() {
	logger = nil
}
