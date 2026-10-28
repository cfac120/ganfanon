//go:build integration
// +build integration

// 集成测试：验证合同模块与真实 MySQL 的交互（testcontainers 官方 mysql:8.4，禁 bitnami）。
//
// 运行方式：
//
//	go test -tags=integration -count=1 ./internal/contract/
//
// 覆盖 mock 无法替代的边界：
//   - MySQL schema ↔ Go struct 对齐（contracts / signatures，000004 / 000005）
//   - 真实 INSERT / SELECT / UPDATE / 事务路径（幂等重入、并发签章恰 1 行）
//   - 证书模块进程内装配（真实证书签发 + 验签 + 空 CRL stub——CRL 语义属证书模块）
//
// 合同模块集成面不需要 Redis：CRL 语义属证书模块（CA5），本包 stub 恒返回未吊销。
package contract

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	"github.com/cfac120/ganfanon/pkg/testutil"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// =============================================================================
// testcontainers 基础设施（MySQL-only；样板复制证书模块 integration_test.go）
// =============================================================================

var (
	containerOnce  sync.Once
	containerErr   error
	mysqlHost      string
	mysqlPort      int
	mysqlContainer testcontainers.Container
)

// initContainers 启动共享 MySQL 8.4 容器，整个测试包共享一套。
func initContainers() {
	containerOnce.Do(func() {
		ctx := context.Background()
		mysqlReq := testcontainers.ContainerRequest{
			Image: "mysql:8.4",
			// 与本地 compose / helm 同口径钉死服务端时区 UTC（详见证书模块 integration_test.go 同款注释）
			Cmd:          []string{"--default-time-zone=+00:00"},
			ExposedPorts: []string{"3306/tcp"},
			Env: map[string]string{
				"MYSQL_ROOT_PASSWORD": "test",
				"MYSQL_USER":          "test",
				"MYSQL_PASSWORD":      "test",
				"MYSQL_DATABASE":      "test",
			},
			WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").
				WithStartupTimeout(60 * time.Second),
		}
		mysqlContainer, containerErr = testcontainers.GenericContainer(ctx,
			testcontainers.GenericContainerRequest{
				ContainerRequest: mysqlReq,
				Started:          true,
			})
		if containerErr != nil {
			return
		}
		mysqlHost, containerErr = mysqlContainer.Host(ctx)
		if containerErr != nil {
			return
		}
		p, err := mysqlContainer.MappedPort(ctx, "3306/tcp")
		if err != nil {
			containerErr = err
			return
		}
		mysqlPort, containerErr = strconv.Atoi(p.Port())
	})
}

// skipIfShort 是集成测试的统一 skip 入口：make test 默认带 -short，
// 只有显式 go test -tags=integration（不带 -short）才会执行。
func skipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in short mode; run with -tags=integration")
	}
}

// integrationDB 创建带纳秒时间戳的隔离测试数据库，执行 000001 / 000002 / 000004 / 000005
// （序号 3 空缺，见需求 CT1 迁移登记块 ①）后返回 *sql.DB。
func integrationDB(t *testing.T) *sql.DB {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr, "start MySQL container")

	rootDSN := fmt.Sprintf("root:test@tcp(%s:%d)/?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		mysqlHost, mysqlPort)
	rootDB, err := sql.Open("mysql", rootDSN)
	require.NoError(t, err, "connect to MySQL container (root)")
	t.Cleanup(func() { rootDB.Close() })

	dbName := fmt.Sprintf("ca_db_test_%d", time.Now().UnixNano())
	_, err = rootDB.ExecContext(context.Background(),
		fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci", dbName))
	require.NoError(t, err, "create test database")
	t.Cleanup(func() {
		rootDB.ExecContext(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName))
	})

	dsn := db.MySQLDSN("root", "test", mysqlHost, mysqlPort, dbName)

	// 迁移专用连接：multiStatements 保留为样板统一项（合并原 000003 后各迁移文件均为单条 DDL）
	migrateDB, err := sql.Open("mysql", dsn+"&multiStatements=true")
	require.NoError(t, err, "connect for migrations")
	runMigrations(t, migrateDB)
	require.NoError(t, migrateDB.Close())

	testDB, err := db.NewMySQL(context.Background(), dsn)
	require.NoError(t, err, "connect to test database")
	t.Cleanup(func() { testDB.Close() })
	return testDB
}

// runMigrations 读取迁移 SQL（相对于 internal/contract/）并按序执行，与生产 DDL 严格一致。
func runMigrations(t *testing.T, database *sql.DB) {
	t.Helper()
	migrations := []string{
		"../../migrations/000001_create_certificates.up.sql",
		"../../migrations/000002_create_ca_root.up.sql",
		"../../migrations/000004_create_contracts.up.sql",
		"../../migrations/000005_create_signatures.up.sql",
	}
	for _, path := range migrations {
		sqlBytes, err := os.ReadFile(path)
		require.NoErrorf(t, err, "read migration %s", path)
		_, err = database.ExecContext(context.Background(), string(sqlBytes))
		require.NoErrorf(t, err, "execute migration %s", path)
	}
}

// noCRLCache 是 certificate.Cache 的空 CRL stub——合同模块集成面不需要 Redis，
// CRL 语义属证书模块（CA5），恒返回未吊销。
type noCRLCache struct{}

func (noCRLCache) AddRevoked(context.Context, string) error { return nil }
func (noCRLCache) IsRevoked(context.Context, string) (bool, error) {
	return false, nil
}

// integrationContractService 装配真实 MySQL store + 真实证书模块（InitCA + 空 CRL stub）+
// 合同 Service（withTx = pkg/db.WithTx 闭包，与 main.go 装配同构）。
func integrationContractService(t *testing.T) (*Service, *sql.DB, *certificate.Service, certificate.Store) {
	t.Helper()
	database := integrationDB(t)

	certStore := certificate.NewMySQLStore(database)
	masterKey := make([]byte, 32)
	_, err := rand.Read(masterKey)
	require.NoError(t, err, "generate master key")

	rootCert, rootKey, err := certificate.InitCA(context.Background(), certStore, masterKey)
	require.NoError(t, err, "InitCA")
	certSvc := certificate.NewService(certStore, noCRLCache{}, rootCert, rootKey)

	svc := NewService(
		NewMySQLStore(database),
		certStore,
		certSvc,
		masterKey,
		func(ctx context.Context, fn func(tx *sql.Tx) error) error {
			return db.WithTx(ctx, database, fn)
		},
	)
	return svc, database, certSvc, certStore
}

// =============================================================================
// 测试助手
// =============================================================================

// decodeHex32 将 64 位 hex 字符串解码为 32 字节 document_hash。
func decodeHex32(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(s)
	require.NoError(t, err)
	require.Len(t, raw, 32)
	return raw
}

// signDocumentHash 按 CT3 ③ / CL2 契约对 32 字节 document_hash 签名：
// 覆盖 SHA256(document_hash) 后 RSA PKCS1v15（与浏览器 WebCrypto 等价）。
func signDocumentHash(t *testing.T, privKey *rsa.PrivateKey, documentHash []byte) []byte {
	t.Helper()
	digest := sha256.Sum256(documentHash)
	sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
	require.NoError(t, err)
	return sig
}

// issueCertForCustomer 以指定 customer_id 签发证书并返回证书与私钥。
func issueCertForCustomer(t *testing.T, certSvc *certificate.Service, customerID string) (string, *rsa.PrivateKey) {
	t.Helper()
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	publicDER, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	require.NoError(t, err)
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))

	issueRes, err := certSvc.IssueCertificate(context.Background(), &ca.IssueCertificateRequest{
		UserId:       customerID,
		Email:        customerID + "@example.com",
		PublicKeyPem: publicPEM,
	})
	require.NoError(t, err)
	return issueRes.CertId, privKey
}

// integrationRender 渲染一份金额自洽的合同并返回响应。
func integrationRender(t *testing.T, svc *Service, orderID, customerID string) *ca.ContractRenderResponse {
	t.Helper()
	res, err := svc.ContractRender(context.Background(),
		renderReq(orderID, customerID, []string{"250.00"}, "250.00"))
	require.NoError(t, err)
	require.NotNil(t, res)
	return res
}

// =============================================================================
// 用例
// =============================================================================

// TestIntegration_SchemaStructAlignment：model db: tags 与 000004 / 000005 逐字段一致。
func TestIntegration_SchemaStructAlignment(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)

	t.Run("contracts", func(t *testing.T) {
		missing, extra, err := dbtest.VerifyColumns[ContractRecord](database, "contracts")
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, extra)
	})
	t.Run("signatures", func(t *testing.T) {
		missing, extra, err := dbtest.VerifyColumns[SignatureRecord](database, "signatures")
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, extra)
	})
}

// TestIntegration_RenderIdempotent：CT2 幂等——重入不覆盖、不重渲染、恰 1 行。
func TestIntegration_RenderIdempotent(t *testing.T) {
	skipIfShort(t)
	svc, database, _, _ := integrationContractService(t)

	res1 := integrationRender(t, svc, "order-idem", "cust-idem")
	res2 := integrationRender(t, svc, "order-idem", "cust-idem")

	assert.Equal(t, res1.ContractId, res2.ContractId)
	assert.Equal(t, res1.HtmlContent, res2.HtmlContent)
	assert.Equal(t, res1.DocumentHash, res2.DocumentHash)
	assert.Regexp(t, `^[0-9a-f]{64}$`, res1.DocumentHash)
	assert.Equal(t, sha256Hex([]byte(res1.HtmlContent)), res1.DocumentHash)

	var n int
	err := database.QueryRow("SELECT COUNT(*) FROM contracts WHERE order_id = ?", "order-idem").Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "重入不得产生第二行")
}

// TestIntegration_SignHashMismatch（必测「签章哈希比对」）：错误哈希 → InvalidArgument、
// 不落库、审计 hash_mismatch。
func TestIntegration_SignHashMismatch(t *testing.T) {
	skipIfShort(t)
	recorded := testutil.ObserverLogger(t)
	svc, database, certSvc, _ := integrationContractService(t)

	res := integrationRender(t, svc, "order-hm", "cust-hm")
	certID, privKey := issueCertForCustomer(t, certSvc, "cust-hm")
	sig := signDocumentHash(t, privKey, decodeHex32(t, res.DocumentHash))

	req := submitReq(t, "order-hm", certID, res.HtmlContent, sig)
	req.DocumentHash = make([]byte, 32) // 错误哈希
	_, err := svc.SubmitSignature(context.Background(), req)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	var sigRows int
	err = database.QueryRow("SELECT COUNT(*) FROM signatures WHERE order_id = ?", "order-hm").Scan(&sigRows)
	require.NoError(t, err)
	assert.Zero(t, sigRows, "哈希不等不得落库")
	var statusCol string
	err = database.QueryRow("SELECT status FROM contracts WHERE order_id = ?", "order-hm").Scan(&statusCol)
	require.NoError(t, err)
	assert.Equal(t, statusGenerated, statusCol)

	requireAudit(t, collectAudits(recorded), "sign_contract", "hash_mismatch")
}

// TestIntegration_ConcurrentSignSingleRow（并发竞态强制项，CT8）：并发签章恰 1 行——
// signatures.order_id UNIQUE 兜底，双请求均得 verified=true（一胜一重放或双赢）。
func TestIntegration_ConcurrentSignSingleRow(t *testing.T) {
	skipIfShort(t)
	svc, database, certSvc, _ := integrationContractService(t)

	res := integrationRender(t, svc, "order-cc", "cust-cc")
	certID, privKey := issueCertForCustomer(t, certSvc, "cust-cc")
	req := submitReq(t, "order-cc", certID, res.HtmlContent,
		signDocumentHash(t, privKey, decodeHex32(t, res.DocumentHash)))

	var wg sync.WaitGroup
	results := make([]*ca.SubmitSignatureResponse, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			results[i], errs[i] = svc.SubmitSignature(context.Background(), req)
		})
	}
	wg.Wait()
	for i := range 2 {
		require.NoError(t, errs[i], "并发签章请求 %d", i)
		require.NotNil(t, results[i])
		assert.True(t, results[i].Verified, "请求 %d 应 verified=true（一胜一重放或双赢）", i)
	}

	var sigRows int
	err := database.QueryRow("SELECT COUNT(*) FROM signatures WHERE order_id = ?", "order-cc").Scan(&sigRows)
	require.NoError(t, err)
	assert.Equal(t, 1, sigRows, "并发签章必须恰 1 行（UNIQUE 兜底）")

	var statusCol string
	err = database.QueryRow("SELECT status FROM contracts WHERE order_id = ?", "order-cc").Scan(&statusCol)
	require.NoError(t, err)
	assert.Equal(t, statusSigned, statusCol)

	// 落库值：服务端计算 hex、base64 标准编码可解码并可用证书公钥重验、signed_ip 明文
	var storedHash, storedSig, storedIP string
	err = database.QueryRow(
		"SELECT document_hash, signature, signed_ip FROM signatures WHERE order_id = ?", "order-cc",
	).Scan(&storedHash, &storedSig, &storedIP)
	require.NoError(t, err)
	assert.Equal(t, res.DocumentHash, storedHash)
	decodedSig, err := base64.StdEncoding.DecodeString(storedSig)
	require.NoError(t, err)
	assert.Equal(t, req.Signature, decodedSig, "库内 base64 解码后必须逐字节等于提交的签名")
	// 按注释所言真的重验一次（只校长度即永真断言）：库内 hash 经 SHA-256 后验 base64 解码值
	digest := sha256.Sum256(decodeHex32(t, storedHash))
	require.NoError(t, rsa.VerifyPKCS1v15(&privKey.PublicKey, crypto.SHA256, digest[:], decodedSig),
		"库内签名必须可由签发证书公钥验证")
	assert.Equal(t, req.ClientIp, storedIP)
}

// TestIntegration_FullFlow：签发 → 渲染 → 签章 → 状态 → 作废 → 重放全链路（CT7 两行审计）。
func TestIntegration_FullFlow(t *testing.T) {
	skipIfShort(t)
	recorded := testutil.ObserverLogger(t)
	svc, _, certSvc, _ := integrationContractService(t)
	ctx := context.Background()

	certID, privKey := issueCertForCustomer(t, certSvc, "cust-full")
	res := integrationRender(t, svc, "order-full", "cust-full")

	sig := signDocumentHash(t, privKey, decodeHex32(t, res.DocumentHash))
	signRes, err := svc.SubmitSignature(ctx, submitReq(t, "order-full", certID, res.HtmlContent, sig))
	require.NoError(t, err)
	require.NotNil(t, signRes)
	assert.True(t, signRes.Verified)
	assert.NotEmpty(t, signRes.SignatureId)
	require.NotNil(t, signRes.Timestamp)

	statusRes, err := svc.GetContractStatus(ctx, &ca.GetContractStatusRequest{OrderId: "order-full"})
	require.NoError(t, err)
	assert.Equal(t, ca.ContractStatus_CONTRACT_STATUS_SIGNED, statusRes.Status)
	assert.Equal(t, res.DocumentHash, statusRes.DocumentHash)
	require.NotNil(t, statusRes.SignedAt)
	assert.Nil(t, statusRes.VoidedAt)

	voidRes, err := svc.VoidContract(ctx, &ca.VoidContractRequest{OrderId: "order-full"})
	require.NoError(t, err)
	assert.True(t, voidRes.Success)

	statusAfter, err := svc.GetContractStatus(ctx, &ca.GetContractStatusRequest{OrderId: "order-full"})
	require.NoError(t, err)
	assert.Equal(t, ca.ContractStatus_CONTRACT_STATUS_VOIDED, statusAfter.Status)
	require.NotNil(t, statusAfter.VoidedAt)

	// 作废重放幂等成功
	voidAgain, err := svc.VoidContract(ctx, &ca.VoidContractRequest{OrderId: "order-full"})
	require.NoError(t, err)
	assert.True(t, voidAgain.Success)

	// CT7：一次成功签章产生两行审计（sign_contract/signed + verify_cert）
	audits := collectAudits(recorded)
	requireAudit(t, audits, "sign_contract", "signed")
	requireAudit(t, audits, "verify_cert", "success")
}

// TestIntegration_VoidNotFound：随机 order_id → NotFound（订单取消 Saga 空操作语义）。
func TestIntegration_VoidNotFound(t *testing.T) {
	skipIfShort(t)
	svc, _, _, _ := integrationContractService(t)
	ctx := context.Background()

	_, err := svc.VoidContract(ctx, &ca.VoidContractRequest{OrderId: "order-nonexistent"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))

	_, err = svc.GetContractStatus(ctx, &ca.GetContractStatusRequest{OrderId: "order-nonexistent"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestIntegration_CertOwnerMismatch：以另一客户的证书签章 → PermissionDenied、零落库。
func TestIntegration_CertOwnerMismatch(t *testing.T) {
	skipIfShort(t)
	recorded := testutil.ObserverLogger(t)
	svc, database, certSvc, _ := integrationContractService(t)

	res := integrationRender(t, svc, "order-own", "cust-own")
	otherCertID, otherKey := issueCertForCustomer(t, certSvc, "cust-other")
	sig := signDocumentHash(t, otherKey, decodeHex32(t, res.DocumentHash))

	_, err := svc.SubmitSignature(context.Background(),
		submitReq(t, "order-own", otherCertID, res.HtmlContent, sig))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	var sigRows int
	err = database.QueryRow("SELECT COUNT(*) FROM signatures WHERE order_id = ?", "order-own").Scan(&sigRows)
	require.NoError(t, err)
	assert.Zero(t, sigRows)

	requireAudit(t, collectAudits(recorded), "sign_contract", "cert_owner_mismatch")
}

// TestIntegration_DeadlineExceededNoWrite：预算耗尽 → DeadlineExceeded、零落库（§4.5）。
func TestIntegration_DeadlineExceededNoWrite(t *testing.T) {
	skipIfShort(t)
	svc, database, _, _ := integrationContractService(t)

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := svc.SubmitSignature(ctx, submitReq(t, "order-dl", "CERT-x", "x", []byte("sig")))
	require.Error(t, err)
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err))

	var sigRows int
	err = database.QueryRow("SELECT COUNT(*) FROM signatures WHERE order_id = ?", "order-dl").Scan(&sigRows)
	require.NoError(t, err)
	assert.Zero(t, sigRows)
}
