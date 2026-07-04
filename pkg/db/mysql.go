// Package db 提供 database/sql 轻量封装（列名映射、Scan 辅助）。
package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// safeDSNPrefix returns a masked DSN for logging (password replaced with ****).
func safeDSNPrefix(dsn string) string {
	// DSN format: user:password@protocol(...)/dbname?params
	if before, _, ok := strings.Cut(dsn, ":"); ok {
		user := before
		if j := strings.Index(dsn, "@"); j != -1 {
			return user + ":****" + dsn[j:]
		}
		return user + ":****"
	}
	return dsn
}

func NewMySQL(dsn string) (*sql.DB, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("pkg/db: sql.Open: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxIdleTime(1 * time.Minute)
	db.SetConnMaxLifetime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		logger.L().Error("mysql ping failed",
			zap.Error(err), zap.String("dsn_prefix", safeDSNPrefix(dsn)),
		)
		db.Close()
		return nil, fmt.Errorf("pkg/db: ping: %w", err)
	}

	return db, nil
}
