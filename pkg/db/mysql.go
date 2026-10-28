// mysql.go：MySQL 连接池装配（NewMySQL / MySQLDSN / 池参数）。
// package doc 见 helper.go。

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
//
// 口令本身允许含 '@'，故以**最后一个** '@' 作为 userinfo 结束符：
// 取首个 '@' 会把口令残余（及主机）留在脱敏结果里，违反「禁止口令入日志」。
func safeDSNPrefix(dsn string) string {
	// DSN format: user:password@protocol(...)/dbname?params
	if before, _, ok := strings.Cut(dsn, ":"); ok {
		user := before
		if j := strings.LastIndex(dsn, "@"); j != -1 {
			return user + ":****" + dsn[j:]
		}
		return user + ":****"
	}
	return dsn
}

// logError 记录 ERROR 日志。
//
// pkg/db 是库：错误路径不得因全局 logger 未就绪而 panic，进而吞掉调用方的原始
// error / panic。该不变量由 pkg/logger 在根上保证——L() / LFromContext() 在
// 未初始化 / 已 Reset / 已 cleanup 时回退为进程级 zap.NewNop()（恒非 nil、
// 不 panic，日志静默丢弃），装配正确性由 main() 的 MustNew* 保证。故此处无需
// recover：历史上它的唯一理由是「LFromContext 未初始化时 panic」，该 panic 源
// 已被 Nop 兜底消除，继续保留只是死代码。
//
// ctx 只用于经 LFromContext 携带 trace_id（事务回滚失败这类运行期信号必须能与
// 请求链路对齐）。
func logError(ctx context.Context, msg string, fields ...zap.Field) {
	logger.LFromContext(ctx).Error(msg, fields...)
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

// applyPoolDefaults 施加规定的连接池参数。拆出本函数以便单测直接断言
// （ConnMaxLifetime / ConnMaxIdleTime 无法从 sql.DBStats 读回，仅 MaxOpenConns 可断言）。
func applyPoolDefaults(db *sql.DB) {
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxIdleTime(1 * time.Minute)
	db.SetConnMaxLifetime(5 * time.Minute)
}

// NewMySQL 在 ctx 下打开 MySQL 连接池并探活。
//
// ctx 由调用方注入（服务启动用启动 ctx / 测试用已取消 ctx），探活预算为
// ctx 与 3s 中的更早者；失败即关闭连接池并返回 error，不返回半可用的 *sql.DB。
func NewMySQL(ctx context.Context, dsn string) (*sql.DB, error) {
	if ctx == nil {
		return nil, fmt.Errorf("pkg/db: NewMySQL: ctx is nil")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("pkg/db: sql.Open: %w", err)
	}
	applyPoolDefaults(db)
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		logError(ctx, "mysql ping failed",
			zap.Error(err), zap.String("dsn_prefix", safeDSNPrefix(dsn)),
		)
		_ = db.Close()
		return nil, fmt.Errorf("pkg/db: ping: %w", err)
	}

	return db, nil
}
