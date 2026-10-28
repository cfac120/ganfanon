// user-svc-seedadmin：首个 senior_admin 引导一次性 Job（requirements.md U18/DP3，
// 迁移完成后执行）。独立 binary（不再是 user-svc 子命令）——引导路径不携带
// 主服务运行时（Redis/Kafka worker/CA client/OTel/HTTP/gRPC server），
// 也避免主 main 的 os.Args 分支与退出码/日志落盘陷阱。
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// bootstrapAdminEnvs 首个 senior_admin 引导凭证：共 7 个，K8s Secret 注入，
// 任一缺失即 fail-fast，不落仓库。
var bootstrapAdminEnvs = []string{
	"BOOTSTRAP_ADMIN_EMAIL",
	"BOOTSTRAP_ADMIN_PASSWORD",
	"BOOTSTRAP_ADMIN_NAME",
	"BOOTSTRAP_ADMIN_EMPLOYEE_NO",
	"BOOTSTRAP_ADMIN_REGION_ID",
	"BOOTSTRAP_ADMIN_COUNTRY",
	"BOOTSTRAP_ADMIN_LANGUAGE",
}

// main 引导失败必须非零退出（部署侧 Job 依赖退出码判定）。
// 失败路径 zap Fatal 自带 Sync；成功路径由 defer cleanup 落盘。
func main() {
	cleanup := logger.MustNewFromEnv()
	defer cleanup()
	ctx := context.Background()
	if err := runSeedAdmin(ctx); err != nil {
		logger.L().Fatal(fmt.Sprintf("seedadmin: %s", err.Error()))
	}
}

// runSeedAdmin 最小化装配——仅 config + MySQL + store + staffSvc，不初始化
// Redis/Kafka worker/CA client/OTel/HTTP/gRPC server（引导只需 MySQL）；
// 幂等——已存在 senior_admin 时 SeedAdmin 记 INFO 直接返回 nil。
func runSeedAdmin(ctx context.Context) error {
	log := logger.L()

	if err := config.Load(".env"); err != nil {
		return fmt.Errorf("config.Load: %w", err)
	}
	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		return fmt.Errorf("UnmarshalBaseConfig: %w", err)
	}

	// DB 名取 BaseConfig 的 DB.Name（DB_NAME 逐服务注入，同主服务）；缺省回退供本地裸跑
	dbName := cfg.DB.Name
	if dbName == "" {
		dbName = "user_db"
	}
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, dbName)
	database, err := db.NewMySQL(ctx, dsn)
	if err != nil {
		return fmt.Errorf("db.NewMySQL: %w", err)
	}
	defer func() { _ = database.Close() }()

	mysqlStore := store.NewMySQLStore(database)
	txFunc := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
	// tokenStore / mailer 传 nil——SeedAdmin 不触碰会话吊销与邮件（最小装配无 Redis/SMTP）
	staffSvc := service.NewStaffService(mysqlStore, nil, nil, txFunc)

	seedCfg, err := loadSeedAdminConfig()
	if err != nil {
		return err
	}

	seedCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := staffSvc.SeedAdmin(seedCtx, seedCfg); err != nil {
		return err
	}
	log.Info("seed-admin: done")
	return nil
}

// loadSeedAdminConfig 读 7 个 BOOTSTRAP_ADMIN_* env：任一缺失/非整数立即报错
// （fail-fast）；值域校验（密码强度/国家码/语言白名单等）委托
// service.SeedAdmin 单一事实源，不在此重复。
func loadSeedAdminConfig() (service.SeedAdminConfig, error) {
	for _, key := range bootstrapAdminEnvs {
		if os.Getenv(key) == "" {
			return service.SeedAdminConfig{}, fmt.Errorf("%s 缺失", key)
		}
	}
	regionID, err := strconv.Atoi(os.Getenv("BOOTSTRAP_ADMIN_REGION_ID"))
	if err != nil {
		return service.SeedAdminConfig{}, fmt.Errorf("BOOTSTRAP_ADMIN_REGION_ID 须为整数: %w", err)
	}
	return service.SeedAdminConfig{
		Email:      os.Getenv("BOOTSTRAP_ADMIN_EMAIL"),
		Password:   os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"),
		Name:       os.Getenv("BOOTSTRAP_ADMIN_NAME"),
		EmployeeNo: os.Getenv("BOOTSTRAP_ADMIN_EMPLOYEE_NO"),
		RegionID:   regionID,
		Country:    os.Getenv("BOOTSTRAP_ADMIN_COUNTRY"),
		Language:   os.Getenv("BOOTSTRAP_ADMIN_LANGUAGE"),
	}, nil
}
