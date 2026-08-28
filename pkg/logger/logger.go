// Package logger provides a zap-based structured logger with rotation, trace context,
// and audit helpers for CeramicTrade microservices.
package logger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gopkg.in/natefinch/lumberjack.v2"
)

// logger is the package-level singleton, initialized by New, MustNew, or NewFromEnv.
var logger *zap.Logger

// logOptions holds all configurable parameters for the logger.
type logOptions struct {
	mode    string
	service string
	logDir  string
	level   zapcore.Level
	// levelSet distinguishes explicit user level from the zero-value default,
	// since zapcore.InfoLevel is 0 and could be either.
	levelSet   bool
	maxSizeMB  int
	maxBackups int
	maxAgeDays int
}

// WithOption is a functional option for New, following the Go functional options pattern.
type WithOption func(options *logOptions) error

// New creates a logger with the given functional options and returns a cleanup function.
// The caller must defer or call the cleanup function before process exit.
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

	// sync.Once prevents a double-Sync panic if the cleanup function is
	// called more than once (e.g., deferred in multiple places).
	var once sync.Once
	return func() {
		once.Do(func() {
			if err := logger.Sync(); err != nil {
				if strings.Contains(err.Error(), "invalid argument") {
					return // /dev/stderr 不支持 fsync，忽略
				}
				fmt.Fprintf(os.Stderr, "logger sync failed: %v\n", err)
			}
		})
	}, nil
}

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

// L returns the global zap.Logger. Must be called after initialization.
func L() *zap.Logger {
	if logger == nil {
		panic("Logger need initial")
	}
	return logger
}

// S returns the global zap.SugaredLogger for printf-style logging.
func S() *zap.SugaredLogger {
	if logger == nil {
		panic("Logger need initial")
	}
	return logger.Sugar()
}

// LFromContext returns a logger with trace_id and span_id from ctx, or the base logger if unavailable.
func LFromContext(ctx context.Context) *zap.Logger {
	if logger == nil {
		panic("Logger need initial")
	}

	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.IsValid() {
		// Gracefully degrade: return the base logger so callers never get nil.
		return logger
	}

	return logger.With(
		zap.String("trace_id", spanCtx.TraceID().String()),
		zap.String("span_id", spanCtx.SpanID().String()),
	)
}

// SFromContext returns a sugared logger with trace context from ctx.
func SFromContext(ctx context.Context) *zap.SugaredLogger {
	return LFromContext(ctx).Sugar()
}

// WithMode sets the logger mode: "development" (console + file) or "production" (file only).
func WithMode(mode string) WithOption {
	return func(options *logOptions) error {
		if mode != "development" && mode != "production" {
			return fmt.Errorf("invalid log mode: %s", mode)
		}
		options.mode = mode
		return nil
	}
}

// WithLogDir sets the log output directory, creating it if it does not exist.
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

// WithServiceName sets the service name field in every log entry.
func WithServiceName(svc string) WithOption {
	return func(options *logOptions) error {
		if svc == "" {
			return errors.New("service name must not be empty")
		}
		options.service = svc
		return nil
	}
}

// WithLevel sets the minimum log level. Overrides the mode-based default.
func WithLevel(level string) WithOption {
	return func(options *logOptions) error {
		level, err := strToLevel(level)
		if err != nil {
			return err
		}
		options.level = level
		// Mark explicitly set so defaultLevelForMode does not overwrite it.
		options.levelSet = true
		return nil
	}
}

// WithRotation configures log file rotation: max file size (MB), max retained backups, and max age (days).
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

// buildCore assembles the zapcore.Core: always writes JSON to file; development mode also writes text to stderr.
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

// defaultLevelForMode returns InfoLevel for production, DebugLevel otherwise.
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
// When any are set, missing ones fall back to defaults via getEnvIntOrDefault.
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

// getEnvIntOrDefault reads an env var as int, returning the default if unset.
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

// SetTestLogger replaces the global logger with the given one. Intended for
// tests only (e.g. injecting a zaptest observer core for audit assertions);
// pair with Reset in test cleanup.
func SetTestLogger(l *zap.Logger) {
	logger = l
}

// Reset clears the global logger. Intended for tests only.
func Reset() {
	logger = nil
}
