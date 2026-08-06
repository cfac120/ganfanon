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

// MySQLDSN 拼装标准 MySQL DSN（服务启动时从 env 读取 MYSQL_HOST/USER/PASSWORD/DB_NAME 后调用，
// 避免在部署清单中明文存放含密码的完整 DSN）。
// charset=utf8mb4 保证 emoji/特殊字符存储；parseTime=true 自动解析 DATE/DATETIME；
// loc=UTC 显式统一时区：应用侧 time.Now() 与 DB 侧 NOW()/NOW(3) 均以 UTC 比较
// （outbox next_retry_at、processed_events 清理等依赖此一致性）。
func MySQLDSN(user, password, host string, port int, dbName string) string {
	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		user, password, host, port, dbName)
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
		_ = db.Close()
		return nil, fmt.Errorf("pkg/db: ping: %w", err)
	}

	return db, nil
}
