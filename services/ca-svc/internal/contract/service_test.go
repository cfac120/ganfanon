package contract

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TestMain 初始化全局 logger 单例，否则服务层 LFromContext 触发 panic
// （仿证书模块 service_test.go；ObserverLogger 在单个测试内再替换为 observer）。
func TestMain(m *testing.M) {
	cleanup := logger.MustNew(
		logger.WithMode("development"),
		logger.WithServiceName("ca-svc-test"),
		logger.WithLogDir("./logs/ca-svc-test"),
	)
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// =============================================================================
// 测试替身
// =============================================================================

// fakeContractStore 是 Store 的内存实现：按 order_id 存合同与签名，
// 支持错误注入与调用计数；Tx 变体忽略 tx、直接操作同一 map（单测不测行锁语义）。
type fakeContractStore struct {
	contracts  map[string]*ContractRecord
	signatures map[string]*SignatureRecord

	findErr       error // FindContractByOrderID(非 Tx) 可注入错误
	createErr     error
	voidErr       error
	voidDisappear bool // VoidContract 删除行并返 ErrStatusNotChanged（并发删除竞态）
	findSigErr    error

	// MarkSignedTx 模拟并发窗口（预检查读到 generated、CAS 时状态已变——测试 ⑪ 等竞态形态）：
	voidOnMarkSigned    bool  // 翻为 voided + ErrStatusNotChanged（并发作废）
	markSignedToSigned  bool  // 翻为 signed + 预置签名行 + ErrStatusNotChanged（并发签章）
	markSignedToMissing bool  // 合同消失 + ErrStatusNotChanged
	markSignedErr       error // 直接返回非 CAS 错误（依赖故障）
	insertSigDuplicate  bool  // InsertSignatureTx 预置既有签名行后返 ErrDuplicateKey（真实 1062 竞态：胜者已落库）
	insertSigErr        error // InsertSignatureTx 直接返回错误

	createContractCalls int
	voidCalls           int
	markSignedCalls     int
	insertSigCalls      int
}

func (f *fakeContractStore) CreateContract(_ context.Context, r *ContractRecord) error {
	f.createContractCalls++
	if f.createErr != nil {
		return f.createErr
	}
	if f.contracts == nil {
		f.contracts = make(map[string]*ContractRecord)
	}
	f.contracts[r.OrderID] = r
	return nil
}

func (f *fakeContractStore) FindContractByOrderID(_ context.Context, orderID string) (*ContractRecord, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return f.contracts[orderID], nil
}

func (f *fakeContractStore) VoidContract(_ context.Context, orderID string, voidedAt time.Time) error {
	f.voidCalls++
	if f.voidErr != nil {
		return f.voidErr
	}
	if f.voidDisappear {
		// 模拟并发窗口：预检查后合同被并发删除，CAS 未命中
		delete(f.contracts, orderID)
		return ErrStatusNotChanged
	}
	c := f.contracts[orderID]
	if c == nil || c.Status == StatusVoided {
		return ErrStatusNotChanged
	}
	c.Status = StatusVoided
	c.VoidedAt = &voidedAt
	return nil
}

func (f *fakeContractStore) FindSignatureByOrderID(_ context.Context, orderID string) (*SignatureRecord, error) {
	if f.findSigErr != nil {
		return nil, f.findSigErr
	}
	return f.signatures[orderID], nil
}

func (f *fakeContractStore) FindContractByOrderIDTx(_ context.Context, _ *sql.Tx, orderID string) (*ContractRecord, error) {
	return f.contracts[orderID], nil
}

func (f *fakeContractStore) FindSignatureByOrderIDTx(_ context.Context, _ *sql.Tx, orderID string) (*SignatureRecord, error) {
	return f.signatures[orderID], nil
}

func (f *fakeContractStore) MarkSignedTx(_ context.Context, _ *sql.Tx, orderID string, signedAt time.Time) error {
	f.markSignedCalls++
	if f.markSignedErr != nil {
		return f.markSignedErr
	}
	switch {
	case f.voidOnMarkSigned:
		if c := f.contracts[orderID]; c != nil {
			c.Status = StatusVoided
		}
		return ErrStatusNotChanged
	case f.markSignedToSigned:
		if c := f.contracts[orderID]; c != nil {
			c.Status = StatusSigned
		}
		if f.signatures == nil {
			f.signatures = make(map[string]*SignatureRecord)
		}
		f.signatures[orderID] = &SignatureRecord{ID: "sig-race", OrderID: orderID, SignedAt: signedAt}
		return ErrStatusNotChanged
	case f.markSignedToMissing:
		delete(f.contracts, orderID)
		return ErrStatusNotChanged
	}
	c := f.contracts[orderID]
	if c == nil || c.Status != StatusGenerated {
		return ErrStatusNotChanged
	}
	c.Status = StatusSigned
	c.SignedAt = &signedAt
	return nil
}

func (f *fakeContractStore) InsertSignatureTx(_ context.Context, _ *sql.Tx, r *SignatureRecord) error {
	f.insertSigCalls++
	if f.signatures == nil {
		f.signatures = make(map[string]*SignatureRecord)
	}
	if f.insertSigDuplicate {
		// 模拟真实 1062 竞态：胜者的签名行已落库
		f.signatures[r.OrderID] = &SignatureRecord{ID: "sig-dup-race", OrderID: r.OrderID, SignedAt: r.SignedAt}
		return fmt.Errorf("%w: %v", ErrDuplicateKey, ErrDuplicateKey)
	}
	if f.insertSigErr != nil {
		return f.insertSigErr
	}
	f.signatures[r.OrderID] = r
	return nil
}

// fakeCertFinder 是 CertFinder 的替身。
type fakeCertFinder struct {
	record *certificate.CertRecord
	err    error
}

func (f *fakeCertFinder) FindByCertID(_ context.Context, _ string) (*certificate.CertRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.record, nil
}

// fakeVerifier 是 SignatureVerifier 的替身，记录调用次数与最后收到的请求。
type fakeVerifier struct {
	calls int
	req   *ca.VerifySignatureRequest
	resp  *ca.VerifySignatureResponse
	err   error
}

func (f *fakeVerifier) VerifySignature(_ context.Context, req *ca.VerifySignatureRequest) (*ca.VerifySignatureResponse, error) {
	f.calls++
	f.req = req
	if f.err != nil {
		return nil, f.err
	}
	return f.resp, nil
}

// fakeTx 直接执行事务闭包（fn(nil)）——fake store 的 Tx 变体忽略 tx 参数。
func fakeTx(_ context.Context, fn func(tx *sql.Tx) error) error {
	return fn(nil)
}

// testService 装配带替身的 Service；masterKey 用 32B 定值（测试只需确定性摘要）。
func testService(store *fakeContractStore, certRec *certificate.CertRecord, verifier *fakeVerifier) *Service {
	return testServiceWithFinder(store, &fakeCertFinder{record: certRec}, verifier)
}

// testServiceWithFinder 允许注入自定义 CertFinder（如错误注入）。
func testServiceWithFinder(store *fakeContractStore, finder CertFinder, verifier *fakeVerifier) *Service {
	masterKey := make([]byte, 32)
	for i := range masterKey {
		masterKey[i] = byte(i + 1)
	}
	return NewService(store, finder, verifier, masterKey, fakeTx)
}

// =============================================================================
// 审计断言助手
// =============================================================================

// auditLine 是审计日志行的四元组 + 附加字段。
type auditLine struct {
	userID   string
	action   string
	resource string
	result   string
	fields   map[string]string
}

// collectAudits 收集 observer 中的全部审计行（Info 级 audit + WARN 级 audit_failure）。
func collectAudits(recorded *observer.ObservedLogs) []auditLine {
	var out []auditLine
	for _, e := range append(recorded.FilterMessage("audit").All(), recorded.FilterMessage("audit_failure").All()...) {
		a := auditLine{fields: make(map[string]string)}
		for _, f := range e.Context {
			switch f.Key {
			case "user_id":
				a.userID = f.String
			case "action":
				a.action = f.String
			case "resource":
				a.resource = f.String
			case "result":
				a.result = f.String
			default:
				a.fields[f.Key] = f.String
			}
		}
		out = append(out, a)
	}
	return out
}

// requireAudit 断言恰好一条指定 action+result 的审计行并返回之。
func requireAudit(t *testing.T, audits []auditLine, action, result string) *auditLine {
	t.Helper()
	var found []auditLine
	for _, a := range audits {
		if a.action == action && a.result == result {
			found = append(found, a)
		}
	}
	require.Lenf(t, found, 1, "expected exactly one audit %s/%s, got %d", action, result, len(found))
	return &found[0]
}

// =============================================================================
// 请求构造助手
// =============================================================================

// renderReq 构造合法渲染请求（subtotals 与 total 可调出 discount 场景）。
func renderReq(orderID, customerID string, subtotals []string, total string) *ca.ContractRenderRequest {
	items := make([]*ca.ContractProductLine, len(subtotals))
	for i, s := range subtotals {
		items[i] = &ca.ContractProductLine{
			ProductName: "Dinner Plate", Specification: "10 inch", Quantity: 10,
			UnitPrice: money(s), Subtotal: money(s),
		}
	}
	return &ca.ContractRenderRequest{
		OrderId:         orderID,
		CustomerId:      customerID,
		Buyer:           &ca.ContractParty{Name: "Acme Ltd.", Address: "Harbor Rd 1"},
		SalesName:       "Zhang Sales",
		Items:           items,
		TotalAmount:     money(total),
		ContractDate:    timestamppb.New(time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC)),
		QualityStandard: uint32(commonv1.QualityStandard_QUALITY_STANDARD_SGS),
	}
}

// presetContract 在 fake store 中预置一份 generated 合同（content 与 document_hash 自洽）。
func presetContract(store *fakeContractStore, orderID, customerID string) *ContractRecord {
	if store.contracts == nil {
		store.contracts = make(map[string]*ContractRecord)
	}
	c := &ContractRecord{
		ID:           "contract-" + orderID,
		OrderID:      orderID,
		CustomerID:   customerID,
		Status:       StatusGenerated,
		Content:      "canonical-content-" + orderID,
		DocumentHash: sha256Hex([]byte("canonical-content-" + orderID)),
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	store.contracts[orderID] = c
	return c
}

// submitReq 构造签章请求：document_hash 为 content 的 32 字节二进制哈希
// （CT3 ③ 编码口径：客户端 hex 解码后传入 32 字节）、signature 为任意字节。
func submitReq(t *testing.T, orderID, certID string, content string, signature []byte) *ca.SubmitSignatureRequest {
	t.Helper()
	return &ca.SubmitSignatureRequest{
		OrderId:      orderID,
		CertId:       certID,
		DocumentHash: sha256Bytes(t, content),
		Signature:    signature,
		ClientIp:     "192.0.2.10",
	}
}

func sha256Bytes(t *testing.T, content string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(sha256Hex([]byte(content)))
	require.NoError(t, err, "hex 输出必可解码")
	return raw
}

// =============================================================================
// ContractRender 流程
// =============================================================================

func TestRender_Success(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	svc := testService(store, nil, nil)

	res, err := svc.ContractRender(context.Background(), renderReq("order-1", "cust-1", []string{"250.00"}, "250.00"))
	require.NoError(t, err)

	// document_hash = 服务端重算值（canonical_text 的 SHA-256 hex）
	assert.Equal(t, sha256Hex([]byte(res.HtmlContent)), res.DocumentHash)
	assert.Regexp(t, `^[0-9a-f]{64}$`, res.DocumentHash)
	// 落库行 generated（CT2）
	c := store.contracts["order-1"]
	require.NotNil(t, c)
	assert.Equal(t, StatusGenerated, c.Status)
	assert.Equal(t, res.DocumentHash, c.DocumentHash)
	assert.Equal(t, res.HtmlContent, c.Content)
	// 审计四元组（CT7）：contract_render / success / contract:{id} / user_id=customer_id
	a := requireAudit(t, collectAudits(recorded), "contract_render", "success")
	assert.Equal(t, "contract:"+res.ContractId, a.resource)
	assert.Equal(t, "cust-1", a.userID)
}

func TestRender_IdempotentHit(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	preset := presetContract(store, "order-hit", "cust-hit")
	svc := testService(store, nil, nil)

	res, err := svc.ContractRender(context.Background(), renderReq("order-hit", "cust-hit", []string{"1.00"}, "1.00"))
	require.NoError(t, err)

	// 返回既有行、不重渲染、不覆盖（CT2）
	assert.Equal(t, preset.ID, res.ContractId)
	assert.Equal(t, preset.Content, res.HtmlContent)
	assert.Equal(t, preset.DocumentHash, res.DocumentHash)
	// 幂等命中不落审计、不写库（CT7 / CT2）
	assert.Empty(t, collectAudits(recorded))
	assert.Zero(t, store.createContractCalls)
}

func TestRender_VoidedHit(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	preset := presetContract(store, "order-voided", "cust-v")
	preset.Status = StatusVoided
	svc := testService(store, nil, nil)

	res, err := svc.ContractRender(context.Background(), renderReq("order-voided", "cust-v", []string{"1.00"}, "1.00"))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "contract_render", "rejected")
	assert.Equal(t, "contract:"+preset.ID, a.resource)
	assert.Equal(t, "cust-v", a.userID)
}

func TestRender_DiscountNegative(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	svc := testService(store, nil, nil)

	// Σ subtotal = 90 < total = 100 → 金额链不自洽
	res, err := svc.ContractRender(context.Background(), renderReq("order-neg", "cust-n", []string{"90.00"}, "100.00"))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "contract_render", "rejected")
	assert.Equal(t, "order:order-neg", a.resource)
	assert.Equal(t, "cust-n", a.userID)
	assert.Zero(t, store.createContractCalls)
}

func TestRender_ContentTooLarge(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	svc := testService(store, nil, nil)

	// 注入 4 字节闸门覆盖 2MB 分支（包级变量，测试后还原）
	prev := maxContractContentBytes
	maxContractContentBytes = 4
	t.Cleanup(func() { maxContractContentBytes = prev })

	res, err := svc.ContractRender(context.Background(), renderReq("order-big", "cust-b", []string{"1.00"}, "1.00"))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "contract_render", "failed")
	assert.Equal(t, "order:order-big", a.resource)
	assert.Zero(t, store.createContractCalls)
}

func TestRender_StoreError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{createErr: errors.New("mysql down")}
	svc := testService(store, nil, nil)

	res, err := svc.ContractRender(context.Background(), renderReq("order-err", "cust-e", []string{"1.00"}, "1.00"))
	require.Error(t, err)
	assert.Nil(t, res)
	// 依赖故障一律 Unavailable（fail-closed，绝不伪装成业务否定）
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "contract_render", "failed")
	assert.Equal(t, "order:order-err", a.resource)
}

// =============================================================================
// SubmitSignature 流程（CT3 步骤序固定；CT8 重放优先）
// =============================================================================

func TestSubmit_Replay(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	signedAt := time.Now().Truncate(time.Second).UTC()
	store.signatures = map[string]*SignatureRecord{
		"order-rp": {ID: "sig-rp", OrderID: "order-rp", SignedAt: signedAt},
	}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, nil, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-rp", "CERT-x", "whatever", []byte("sig")))
	require.NoError(t, err)
	assert.True(t, res.Verified)
	assert.Equal(t, "sig-rp", res.SignatureId)
	require.NotNil(t, res.Timestamp)
	assert.Equal(t, signedAt, res.Timestamp.AsTime())

	// 重放：零审计、零验签、零写（CT8）
	assert.Empty(t, collectAudits(recorded))
	assert.Zero(t, verifier.calls)
	assert.Zero(t, store.markSignedCalls)
	assert.Zero(t, store.insertSigCalls)
}

func TestSubmit_HashMismatch(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	presetContract(store, "order-hm", "cust-hm")
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, nil, verifier)

	req := submitReq(t, "order-hm", "CERT-x", "canonical-content-order-hm", []byte("sig"))
	req.DocumentHash = make([]byte, 32) // 错误哈希
	res, err := svc.SubmitSignature(context.Background(), req)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "hash_mismatch")
	assert.Equal(t, "order:order-hm", a.resource)
	assert.Equal(t, "cust-hm", a.userID)
	// 不落库、不调 verifier（CT3 ② 步序）
	assert.Zero(t, verifier.calls)
	assert.Zero(t, store.markSignedCalls)
	assert.Zero(t, store.insertSigCalls)
}

func TestSubmit_ContractAbsentOrVoided(t *testing.T) {
	t.Run("缺席", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		store := &fakeContractStore{}
		verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
		svc := testService(store, nil, verifier)

		res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-vd", "CERT-x", "x", []byte("sig")))
		require.Error(t, err)
		assert.Nil(t, res)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))

		a := requireAudit(t, collectAudits(recorded), "sign_contract", "rejected")
		assert.Equal(t, "order:order-vd", a.resource)
		assert.Zero(t, verifier.calls)
	})

	t.Run("已作废", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		store := &fakeContractStore{}
		c := presetContract(store, "order-vd", "cust-vd")
		c.Status = StatusVoided
		verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
		svc := testService(store, nil, verifier)

		// 客户端哈希与库内 content 一致（hash 比对先行于状态前置，CT3 步骤序）
		res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-vd", "CERT-x", c.Content, []byte("sig")))
		require.Error(t, err)
		assert.Nil(t, res)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))

		a := requireAudit(t, collectAudits(recorded), "sign_contract", "rejected")
		assert.Equal(t, "order:order-vd", a.resource)
		assert.Zero(t, verifier.calls)
	})
}

func TestSubmit_SignedWithoutSignature(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-sns", "cust-sns")
	c.Status = StatusSigned // CT3 ①：signed 但无签名行（外部篡改形态）
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, nil, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-sns", "CERT-x", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "rejected")
	assert.Equal(t, "order:order-sns", a.resource)
	// 不得补写签名（否则突破 signatures.order_id UNIQUE）
	assert.Zero(t, store.markSignedCalls)
	assert.Zero(t, store.insertSigCalls)
	// CT3 ① 必须 WARN
	assert.Greater(t, recorded.FilterMessage("submit: contract signed without signature row").Len(), 0)
}

func TestSubmit_StoredHashMismatch(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-shm", "cust-shm")
	c.DocumentHash = strings.Repeat("f", 64) // 列值被篡改，客户端哈希与 content 一致
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, nil, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-shm", "CERT-x", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	// CT3 ②：Internal，不得返 hash_mismatch / InvalidArgument
	assert.Equal(t, codes.Internal, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "order:order-shm", a.resource)
	assert.Zero(t, verifier.calls)
	assert.Greater(t, recorded.FilterMessage("submit: stored document_hash mismatch").Len(), 0)
}

func TestSubmit_CertOwnerMismatch(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-own", "cust-own")
	// 证书属于另一用户
	certRec := &certificate.CertRecord{CertID: "CERT-other", UserID: "cust-other", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-own", "CERT-other", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "cert_owner_mismatch")
	assert.Equal(t, "order:order-own", a.resource)
	// 不落库
	assert.Zero(t, store.markSignedCalls)
	assert.Zero(t, store.insertSigCalls)
	assert.Zero(t, verifier.calls)
}

func TestSubmit_CertNotFound(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-nc", "cust-nc")
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, nil, verifier) // fakeCertFinder 返回 nil

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-nc", "CERT-x", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "rejected")
	assert.Equal(t, "order:order-nc", a.resource)
	assert.Zero(t, verifier.calls)
}

func TestSubmit_VerifierError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-ve", "cust-ve")
	certRec := &certificate.CertRecord{CertID: "CERT-ve", UserID: "cust-ve", Status: "active"}
	verifier := &fakeVerifier{err: errors.New("mysql down in verify")}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-ve", "CERT-ve", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	// 依赖故障一律 Unavailable，绝不伪装成 verified=false（CT3 抬头）
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "order:order-ve", a.resource)
}

func TestSubmit_VerifierInvalid(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-vi", "cust-vi")
	certRec := &certificate.CertRecord{CertID: "CERT-vi", UserID: "cust-vi", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: false, Reason: "certificate expired"}}
	svc := testService(store, certRec, verifier)

	req := submitReq(t, "order-vi", "CERT-vi", c.Content, []byte("sig"))
	res, err := svc.SubmitSignature(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, res)
	// OK + verified=false + reason 原值透传（CT3 登记）
	assert.False(t, res.Verified)
	assert.Equal(t, "certificate expired", res.Reason)
	assert.Empty(t, res.SignatureId)

	// 进程内调用参数透传（cert_id / document_hash / signature）
	assert.Equal(t, "CERT-vi", verifier.req.CertId)
	assert.Equal(t, req.DocumentHash, verifier.req.DocumentHash)
	assert.Equal(t, req.Signature, verifier.req.Signature)

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "signature_invalid")
	assert.Equal(t, "order:order-vi", a.resource)
	// 不写库
	assert.Zero(t, store.markSignedCalls)
	assert.Zero(t, store.insertSigCalls)
}

func TestSubmit_Success(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-ok", "cust-ok")
	certRec := &certificate.CertRecord{CertID: "CERT-ok", UserID: "cust-ok", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	sigBytes := []byte{0x30, 0x01, 0x02, 0x03}
	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-ok", "CERT-ok", c.Content, sigBytes))
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.True(t, res.Verified)
	assert.NotEmpty(t, res.SignatureId)
	require.NotNil(t, res.Timestamp)
	assert.WithinDuration(t, time.Now(), res.Timestamp.AsTime(), 5*time.Second)

	// 同一事务：contracts → signed + signatures 一行
	signed := store.contracts["order-ok"]
	assert.Equal(t, StatusSigned, signed.Status)
	sig := store.signatures["order-ok"]
	require.NotNil(t, sig)
	assert.Equal(t, res.SignatureId, sig.ID)
	// 落库值为服务端计算 hex（CT4），base64 标准编码无换行（CT1），signed_ip 明文（CT4）
	assert.Equal(t, sha256Hex([]byte(c.Content)), sig.DocumentHash)
	decoded, err := base64.StdEncoding.DecodeString(sig.Signature)
	require.NoError(t, err)
	assert.Equal(t, sigBytes, decoded)
	assert.NotContains(t, sig.Signature, "\n")
	assert.Equal(t, "192.0.2.10", sig.SignedIP)

	// 审计：signed + 附加字段 ip_digest（hex）+ resource=order:{order_id}（CT7 / CT4）
	a := requireAudit(t, collectAudits(recorded), "sign_contract", "signed")
	assert.Equal(t, "order:order-ok", a.resource)
	assert.Equal(t, "cust-ok", a.userID)
	assert.Regexp(t, `^[0-9a-f]{64}$`, a.fields["ip_digest"])
	// 同 IP 同密钥摘要确定性
	again, err := ipDigestHMAC(svc.masterKey, "192.0.2.10")
	require.NoError(t, err)
	assert.Equal(t, again, a.fields["ip_digest"])
}

func TestSubmit_MarkSignedRaceVoided(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-race", "cust-race")
	store.voidOnMarkSigned = true // 预检查后、CAS 时被并发作废
	certRec := &certificate.CertRecord{CertID: "CERT-race", UserID: "cust-race", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-race", "CERT-race", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "rejected")
	assert.Equal(t, "order:order-race", a.resource)
	// 签名不得落库
	assert.Nil(t, store.signatures["order-race"])
}

// =============================================================================
// VoidContract 流程
// =============================================================================

func TestVoid_Absent(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-missing"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.NotFound, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "void_contract", "rejected")
	assert.Equal(t, "order:order-missing", a.resource)
	assert.Equal(t, "-", a.userID)
}

func TestVoid_Success(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	preset := presetContract(store, "order-vok", "cust-vok")
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-vok"})
	require.NoError(t, err)
	assert.True(t, res.Success)
	assert.Equal(t, StatusVoided, store.contracts["order-vok"].Status)

	a := requireAudit(t, collectAudits(recorded), "void_contract", "success")
	assert.Equal(t, "contract:"+preset.ID, a.resource)
	assert.Equal(t, "-", a.userID)
}

func TestVoid_ReplayIdempotent(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-vrp", "cust-vrp")
	c.Status = StatusVoided
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-vrp"})
	require.NoError(t, err)
	assert.True(t, res.Success)
	// 重放留痕（CT7 审计表：void 的成功对首次与重放都落审计）
	a := requireAudit(t, collectAudits(recorded), "void_contract", "success")
	assert.Equal(t, "contract:"+c.ID, a.resource)
}

func TestVoid_StoreError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	presetContract(store, "order-verr", "cust-verr")
	store.voidErr = errors.New("mysql down")
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-verr"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "void_contract", "failed")
	assert.Equal(t, "order:order-verr", a.resource)
}

// =============================================================================
// GetContractStatus 流程
// =============================================================================

func TestGetStatus_Absent(t *testing.T) {
	store := &fakeContractStore{}
	svc := testService(store, nil, nil)

	res, err := svc.GetContractStatus(context.Background(), &ca.GetContractStatusRequest{OrderId: "order-none"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestGetStatus_Hit(t *testing.T) {
	store := &fakeContractStore{}
	signedAt := time.Now().Add(-time.Hour).Truncate(time.Second).UTC()
	voidedAt := time.Now().Truncate(time.Second).UTC()

	tests := []struct {
		name       string
		status     string
		signedAt   *time.Time
		voidedAt   *time.Time
		wantStatus ca.ContractStatus
	}{
		{"generated 无时间戳", StatusGenerated, nil, nil, ca.ContractStatus_CONTRACT_STATUS_GENERATED},
		{"signed 带 signed_at", StatusSigned, &signedAt, nil, ca.ContractStatus_CONTRACT_STATUS_SIGNED},
		{"voided 带 voided_at", StatusVoided, &signedAt, &voidedAt, ca.ContractStatus_CONTRACT_STATUS_VOIDED},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := presetContract(store, "order-st-"+tt.name, "cust-st")
			c.Status = tt.status
			c.SignedAt = tt.signedAt
			c.VoidedAt = tt.voidedAt

			svc := testService(store, nil, nil)
			res, err := svc.GetContractStatus(context.Background(), &ca.GetContractStatusRequest{OrderId: "order-st-" + tt.name})
			require.NoError(t, err)
			assert.Equal(t, tt.wantStatus, res.Status)
			assert.Equal(t, c.DocumentHash, res.DocumentHash)
			if tt.signedAt == nil {
				assert.Nil(t, res.SignedAt, "未签署不返回 signed_at")
			} else {
				require.NotNil(t, res.SignedAt)
				assert.Equal(t, *tt.signedAt, res.SignedAt.AsTime())
			}
			if tt.voidedAt == nil {
				assert.Nil(t, res.VoidedAt, "未作废不返回 voided_at")
			} else {
				require.NotNil(t, res.VoidedAt)
				assert.Equal(t, *tt.voidedAt, res.VoidedAt.AsTime())
			}
		})
	}
}

// =============================================================================
// Submit 防御与并发分支（补充覆盖，C4-01 覆盖率裁决面）
// =============================================================================

func TestSubmit_FindSignatureError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{findSigErr: errors.New("mysql down")}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, nil, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-fse", "CERT-x", "x", []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "-", a.userID, "合同行尚未读到、无属主可取（L26 第三情形）")
	assert.Zero(t, verifier.calls)
}

func TestSubmit_CertFinderError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-cfe", "cust-cfe")
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testServiceWithFinder(store, &fakeCertFinder{err: errors.New("mysql down")}, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-cfe", "CERT-x", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "cust-cfe", a.userID)
}

func TestSubmit_IPDigestError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-ipd", "cust-ipd")
	certRec := &certificate.CertRecord{CertID: "CERT-ipd", UserID: "cust-ipd", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	req := submitReq(t, "order-ipd", "CERT-ipd", c.Content, []byte("sig"))
	req.ClientIp = "not-an-ip" // 绕过 protovalidate 的防御分支（CT4：ip:true 后不可达）
	res, err := svc.SubmitSignature(context.Background(), req)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "cust-ipd", a.userID)
	assert.Zero(t, verifier.calls, "摘要失败必须先于验签")
}

func TestSubmit_MarkSignedRaceSignedReplay(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-rrs", "cust-rrs")
	store.markSignedToSigned = true // 并发签章：CAS 时已被他人签掉
	certRec := &certificate.CertRecord{CertID: "CERT-rrs", UserID: "cust-rrs", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-rrs", "CERT-rrs", c.Content, []byte("sig")))
	require.NoError(t, err)
	assert.True(t, res.Verified)
	assert.Equal(t, "sig-race", res.SignatureId)
	// tx 内重读发现既有签名行 → 幂等返回既有、不落审计（同重放分支）
	assert.Empty(t, collectAudits(recorded))
}

func TestSubmit_MarkSignedRaceMissing(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-rms", "cust-rms")
	store.markSignedToMissing = true // CAS 时合同消失
	certRec := &certificate.CertRecord{CertID: "CERT-rms", UserID: "cust-rms", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-rms", "CERT-rms", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "rejected")
	assert.Equal(t, "cust-rms", a.userID)
}

func TestSubmit_MarkSignedTxError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-mte", "cust-mte")
	store.markSignedErr = errors.New("mysql down")
	certRec := &certificate.CertRecord{CertID: "CERT-mte", UserID: "cust-mte", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-mte", "CERT-mte", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "cust-mte", a.userID)
}

func TestSubmit_InsertSignatureDuplicateReplay(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-dup", "cust-dup")
	store.insertSigDuplicate = true // 1062 竞态：胜者已落库
	certRec := &certificate.CertRecord{CertID: "CERT-dup", UserID: "cust-dup", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-dup", "CERT-dup", c.Content, []byte("sig")))
	require.NoError(t, err)
	assert.True(t, res.Verified)
	assert.Equal(t, "sig-dup-race", res.SignatureId, "回滚后读回胜者行")
	assert.Empty(t, collectAudits(recorded), "1062 幂等返回不落审计")
}

func TestSubmit_InsertSignatureTxError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	c := presetContract(store, "order-ise", "cust-ise")
	store.insertSigErr = errors.New("mysql down")
	certRec := &certificate.CertRecord{CertID: "CERT-ise", UserID: "cust-ise", Status: "active"}
	verifier := &fakeVerifier{resp: &ca.VerifySignatureResponse{Valid: true}}
	svc := testService(store, certRec, verifier)

	res, err := svc.SubmitSignature(context.Background(), submitReq(t, "order-ise", "CERT-ise", c.Content, []byte("sig")))
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "sign_contract", "failed")
	assert.Equal(t, "cust-ise", a.userID)
}

// =============================================================================
// render / void / getStatus 错误与并发分支（补充覆盖）
// =============================================================================

func TestRender_InvalidAmounts(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	svc := testService(store, nil, nil)

	// 绕过 protovalidate 的非法总额（防御分支，parseAmount 失败）
	req := renderReq("order-badamt", "cust-ba", []string{"1.00"}, "1.00")
	req.TotalAmount = money("not-a-number")
	res, err := svc.ContractRender(context.Background(), req)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	a := requireAudit(t, collectAudits(recorded), "contract_render", "failed")
	assert.Equal(t, "order:order-badamt", a.resource)
	assert.Zero(t, store.createContractCalls)

	t.Run("行单价非法", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		req2 := renderReq("order-badunit", "cust-bu", []string{"1.00"}, "1.00")
		req2.Items[0].UnitPrice = money("abc")
		_, err := svc.ContractRender(context.Background(), req2)
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		requireAudit(t, collectAudits(recorded), "contract_render", "failed")
	})
}

func TestVoid_FindError(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{findErr: errors.New("mysql down")}
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-vfe"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "void_contract", "failed")
	assert.Equal(t, "order:order-vfe", a.resource)
}

func TestVoid_CASRaceMissing(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	presetContract(store, "order-vrm", "cust-vrm")
	store.voidDisappear = true // CAS 未命中且重读时合同已消失 → NotFound
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-vrm"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.NotFound, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "void_contract", "rejected")
	assert.Equal(t, "order:order-vrm", a.resource)
}

func TestVoid_CASRaceAnomaly(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &fakeContractStore{}
	presetContract(store, "order-vra", "cust-vra")
	store.voidErr = ErrStatusNotChanged // CAS 未命中且重读仍 generated → 服务端异常
	svc := testService(store, nil, nil)

	res, err := svc.VoidContract(context.Background(), &ca.VoidContractRequest{OrderId: "order-vra"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	a := requireAudit(t, collectAudits(recorded), "void_contract", "failed")
	assert.Equal(t, "order:order-vra", a.resource)
}

func TestGetStatus_FindError(t *testing.T) {
	store := &fakeContractStore{findErr: errors.New("mysql down")}
	svc := testService(store, nil, nil)

	res, err := svc.GetContractStatus(context.Background(), &ca.GetContractStatusRequest{OrderId: "order-ge"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}
