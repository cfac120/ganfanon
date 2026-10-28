package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// --- mock store ---

// certFieldUpdate 记录一次成功的 SetCertFields 调用（issuedAt 为 nil 表示写 NULL）。
type certFieldUpdate struct {
	userID    string
	oldCertID string
	certID    string
	status    string
	issuedAt  *time.Time
}

// certAdminStore 内嵌 store.Store（未覆写方法调用即 panic），仅覆写证书管理路径。
// seq 与 fakeCA.seq 共享，用于断言补发"签发→落库→吊销旧证"时序。
type certAdminStore struct {
	store.Store
	user          *model.User // GetUserByID（nil → ErrUserNotFound）
	userErr       error
	certUser      *model.User // GetUserByCertID（nil → ErrUserNotFound）
	certUserErr   error
	updateErr     error
	updateCASMiss bool
	updates       []certFieldUpdate
	// markRevoked 命中结果（false = U4 守卫不满足：cert_id 已指向新证 / 无对应行）
	markRevokedHit bool
	markRevokedErr error
	markRevokedArg string
	listRows       []store.CertRow
	listTotal      int64
	listErr        error
	listCalls      int
	gotQuery       store.CertQuery
	seq            *[]string
}

func (m *certAdminStore) GetUserByID(_ context.Context, _ string) (*model.User, error) {
	if m.userErr != nil {
		return nil, m.userErr
	}
	if m.user != nil {
		return m.user, nil
	}
	return nil, model.ErrUserNotFound
}

func (m *certAdminStore) GetUserByCertID(_ context.Context, _ string) (*model.User, error) {
	if m.certUserErr != nil {
		return nil, m.certUserErr
	}
	if m.certUser != nil {
		return m.certUser, nil
	}
	return nil, model.ErrUserNotFound
}

// SetCertFields 补发路径三字段 CAS 覆盖（U21 ③）。
func (m *certAdminStore) SetCertFields(_ context.Context, userID, oldCertID, certID, certStatus string, issuedAt *time.Time, _ time.Time) (bool, error) {
	if m.seq != nil {
		*m.seq = append(*m.seq, "update")
	}
	if m.updateErr != nil {
		return false, m.updateErr
	}
	if m.updateCASMiss {
		return false, nil
	}
	m.updates = append(m.updates, certFieldUpdate{userID: userID, oldCertID: oldCertID, certID: certID, status: certStatus, issuedAt: issuedAt})
	return true, nil
}

// MarkCertRevoked U4 守卫回写：返回 markRevokedHit（affected>0）。
func (m *certAdminStore) MarkCertRevoked(_ context.Context, certID string, _ time.Time) (bool, error) {
	m.markRevokedArg = certID
	if m.markRevokedErr != nil {
		return false, m.markRevokedErr
	}
	return m.markRevokedHit, nil
}

func (m *certAdminStore) ListCertificates(_ context.Context, q store.CertQuery) ([]store.CertRow, int64, error) {
	m.listCalls++
	m.gotQuery = q
	if m.listErr != nil {
		return nil, 0, m.listErr
	}
	return m.listRows, m.listTotal, nil
}

// --- PoP 材料（补发强制 PoP，U21 ③） ---

// reissuePop 按 email 现算补发 PoP 材料（真实 RSA-2048 + 双重哈希签名，
// 材料 helper 见 register_test.go）。
func reissuePop(email string) (string, []byte) {
	return testPubPEM, popSigFor(email)
}

// --- U13 证书列表 ---

// TestCertList_OnlyIssued 列表仅含已签发证书行（cert_id IS NOT NULL 过滤在
// store 层 SQL，此处断言响应映射 + GC23 分页字段）；缺省分页归一化为
// page=1/page_size=20。
func TestCertList_OnlyIssued(t *testing.T) {
	newObserverLogger(t)
	issuedAt := time.Now().Truncate(time.Second)
	ms := &certAdminStore{
		listRows: []store.CertRow{
			{UserID: "U-1", Email: "a@example.com", Name: "Alice", CertID: "CERT-1", CertStatus: "active", CertIssuedAt: issuedAt},
			{UserID: "U-2", Email: "b@example.com", Name: "Bob", CertID: "CERT-2", CertStatus: "revoked", CertIssuedAt: issuedAt},
		},
		listTotal: 2,
	}
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	resp, err := svc.ListCertificates(t.Context(), store.CertQuery{})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, int64(2), resp.Total)
	assert.Equal(t, 1, resp.Page, "page 缺省归一化为 1")
	assert.Equal(t, 20, resp.PageSize, "page_size 缺省归一化为 20")
	require.Len(t, resp.Items, 2)
	assert.Equal(t, "CERT-1", resp.Items[0].CertID)
	assert.Equal(t, "active", resp.Items[0].CertStatus)
	assert.Equal(t, issuedAt, resp.Items[0].CertIssuedAt)
	assert.Equal(t, "a@example.com", resp.Items[0].Email)
	assert.Equal(t, "Alice", resp.Items[0].Name)
	assert.Equal(t, "U-1", resp.Items[0].UserID)
}

// TestCertList_FilterByStatus cert_status 筛选参数透传至 store。
func TestCertList_FilterByStatus(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{listTotal: 0}
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	resp, err := svc.ListCertificates(t.Context(), store.CertQuery{Status: "revoked", Page: 2, PageSize: 50})
	require.NoError(t, err)
	assert.Equal(t, "revoked", ms.gotQuery.Status)
	assert.Equal(t, 2, resp.Page)
	assert.Equal(t, 50, resp.PageSize)
}

// TestCertList_Search q 模糊搜索参数原样透传（LIKE 通配符转义在 store 层
// escapeLike 完成，store_test 已覆盖），可与状态筛选叠加（AD68）。
func TestCertList_Search(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{listTotal: 0}
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	_, err := svc.ListCertificates(t.Context(), store.CertQuery{Search: "100%_x", Status: "active"})
	require.NoError(t, err)
	assert.Equal(t, "100%_x", ms.gotQuery.Search, "搜索串原样透传，转义由 store 层负责")
	assert.Equal(t, "active", ms.gotQuery.Status, "搜索可与状态筛选叠加")
}

// TestCertList_PageSizeOverflow page_size>100 或 page<0 → 400，且不查库。
func TestCertList_PageSizeOverflow(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{}
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	resp, err := svc.ListCertificates(t.Context(), store.CertQuery{PageSize: 101})
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)

	resp, err = svc.ListCertificates(t.Context(), store.CertQuery{Page: -1})
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ms.listCalls, "分页参数非法不得查库")

	// page 上界（1e6，与 D5 / GC23 / proto 注解 lte:1000000 同值）同样只在这里判：
	// binding 侧已不再设 max，越界值只能由 db.Paginate 拦下，否则会以负 offset
	// 形式击穿到 SQL。
	resp, err = svc.ListCertificates(t.Context(), store.CertQuery{Page: 1_000_001})
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)

	resp, err = svc.ListCertificates(t.Context(), store.CertQuery{Page: 10_000, PageSize: 100})
	require.NoError(t, err, "上界内（1e4 × 100 = 1e6 偏移）必须放行")
	assert.NotNil(t, resp)
}

// --- U13 管理员吊销 ---

// TestRevoke_Success ca-svc 吊销成功 → 守卫命中时 cert_status='revoked' 落库
// （MarkCertRevoked，U4）+ 审计 revoke_cert（result=revoked，resource=cert:{certID}，
// user_id=证书属主，含 operator_id 字段）。
func TestRevoke_Success(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{
		certUser: &model.User{
			ID:         "U-1",
			CertID:     new("CERT-1"),
			CertStatus: new("active"),
		},
		markRevokedHit: true,
	}
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	err := svc.Revoke(t.Context(), "CERT-1", "key_compromised", "ADMIN-1")
	require.NoError(t, err)

	assert.Equal(t, "CERT-1", ms.markRevokedArg, "守卫回写以被吊销 cert_id 定位")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1, "吊销成功应恰好写一条审计")
	auditFields := audits[0].ContextMap()
	assert.Equal(t, "revoke_cert", auditFields["action"])
	assert.Equal(t, "revoked", auditFields["result"])
	assert.Equal(t, "cert:CERT-1", auditFields["resource"])
	assert.Equal(t, "U-1", auditFields["user_id"])
	assert.Equal(t, "ADMIN-1", auditFields["operator_id"])
}

// TestRevoke_GuardMismatch U4 守卫条件：用户已补发换证（cert_id 指向新证）→
// 不回写三字段（防「补发即作废」），仅 WARN；吊销本身成功，审计仍 revoked。
func TestRevoke_GuardMismatch(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{
		certUser: &model.User{
			ID:     "U-1",
			CertID: new("CERT-NEW"),
		},
		markRevokedHit: false, // WHERE cert_id = CERT-OLD 未命中
	}
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	err := svc.Revoke(t.Context(), "CERT-OLD", "key_compromised", "ADMIN-1")
	require.NoError(t, err)
	assert.NotEmpty(t, recorded.FilterMessageSnippet("certadmin: revoke: cert_id guard mismatch").All(),
		"守卫不满足必须记 WARN")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "revoked", audits[0].ContextMap()["result"])
}

// TestRevoke_OrphanCert 孤儿证书（CA 已吊销但 users 无对应行）→ 仅 WARN 不阻断。
func TestRevoke_OrphanCert(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{} // GetUserByCertID → ErrUserNotFound
	svc := service.NewCertAdminService(ms, &fakeCA{}, newChallenge())

	err := svc.Revoke(t.Context(), "CERT-ORPHAN", "test", "ADMIN-1")
	require.NoError(t, err)
	assert.NotEmpty(t, recorded.FilterMessage("certadmin: revoke: no user row for cert").All())
}

// TestRevoke_CANotFound ca-svc 返回 NotFound → 404，users 不同步，写失败审计。
func TestRevoke_CANotFound(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{}
	ca := &fakeCA{revokeErr: status.Error(codes.NotFound, "cert gone")}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	err := svc.Revoke(t.Context(), "CERT-X", "test", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Empty(t, ms.markRevokedArg, "CA 吊销失败不得同步 users")

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "revoke_cert", audits[0].ContextMap()["action"])
	assert.Equal(t, "failed", audits[0].ContextMap()["result"])
}

// --- U21 用户自助补发 ---

// TestReissue_Flow PoP 通过 → 先签发新证 → 三字段覆盖为新证 → 再吊销旧证
// （reason=superseded，顺序保证无"无有效证书"窗口）+ 审计 reissue_cert。
func TestReissue_Flow(t *testing.T) {
	recorded := newObserverLogger(t)
	seq := []string{}
	ms := &certAdminStore{
		user: &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")},
		seq:  &seq,
	}
	ca := &fakeCA{certID: "CERT-NEW", seq: &seq}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "U-1", resp.UserID)
	assert.Equal(t, "CERT-NEW", resp.CertID)
	assert.False(t, resp.CertIssuedAt.IsZero())

	require.Len(t, ms.updates, 1, "三字段应覆盖为新证")
	assert.Equal(t, "CERT-NEW", ms.updates[0].certID)
	assert.Equal(t, "active", ms.updates[0].status)
	assert.Equal(t, []string{"issue", "update", "revoke"}, seq, "先签发落库再吊销旧证，无有效证书空窗")
	assert.Equal(t, []string{"CERT-OLD"}, ca.revoked, "吊销对象必须是旧证")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "reissue_cert", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "user:U-1", fields["resource"])
	assert.Empty(t, recorded.FilterMessage("audit_failure").All(), "成功补发不应有失败审计")
}

// TestReissue_CASMiss 并发补发已换证 → 409 + 补偿吊销本次新证，旧/新证不串账。
func TestReissue_CASMiss(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{
		user:          &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")},
		updateCASMiss: true,
	}
	ca := &fakeCA{certID: "CERT-NEW"}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Nil(t, resp)
	assert.Equal(t, []string{"CERT-NEW"}, ca.revoked, "CAS 失败必须补偿吊销本次新证")
}

// TestReissue_PopInvalid PoP 验签失败 → 400 + 审计 result=pop_invalid（L19），
// 无任何副作用（不调 CA、不消耗 users 字段）。
func TestReissue_PopInvalid(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")}}
	ca := &fakeCA{certID: "CERT-NEW"}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	// 签名按错误邮箱计算 → 验签必失败
	pem, sig := reissuePop("other@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls)
	assert.Empty(t, ms.updates)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "pop_invalid", audits[0].ContextMap()["result"])
}

// TestReissue_NonceConsumed nonce_id 已被消费（GETDEL 未命中）→ 400（U21 ③ 幂等键口径）。
func TestReissue_NonceConsumed(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")}}
	ca := &fakeCA{certID: "CERT-NEW"}
	svc := service.NewCertAdminService(ms, ca, &fakeChallenge{ok: false})

	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls)
}

// TestReissue_OldAlreadyRevoked 旧证已被管理员吊销 → 补发照常完成
// （ca-svc 吊销幂等，重复吊销返 success）。
func TestReissue_OldAlreadyRevoked(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{
		ID:         "U-1",
		Email:      "u1@example.com",
		CertID:     new("CERT-OLD"),
		CertStatus: new("revoked"),
	}}
	ca := &fakeCA{certID: "CERT-NEW"}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	require.NoError(t, err)
	assert.Equal(t, "CERT-NEW", resp.CertID)
	assert.Equal(t, 1, ca.revokeCalls)
	require.Len(t, ms.updates, 1)
	assert.Equal(t, "CERT-NEW", ms.updates[0].certID)
}

// TestReissue_RevokeOldFails 旧证吊销失败（GetCertificate 查询仍 active）→
// 响应仍成功（新证已生效）+ user_ca_compensation_failure_total +1 + ERROR 日志 +
// 补偿失败审计（result=failed，L19 收敛口径）。
func TestReissue_RevokeOldFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")}}
	ca := &fakeCA{certID: "CERT-NEW", revokeErr: errors.New("revoke down")}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	before := testutil.ToFloat64(service.UserCACompensationFailureTotal)
	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	require.NoError(t, err, "旧证吊销失败不影响补发成功响应")
	assert.Equal(t, "CERT-NEW", resp.CertID)
	require.Len(t, ms.updates, 1, "新证三字段已生效")
	assert.Equal(t, before+1, testutil.ToFloat64(service.UserCACompensationFailureTotal))

	errLogs := recorded.FilterMessage("reissue_cert: compensation revoke failed").All()
	require.Len(t, errLogs, 1, "补偿失败必须记 ERROR 日志")
	assert.Equal(t, zapcore.ErrorLevel, errLogs[0].Level)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "failed", audits[0].ContextMap()["result"])
}

// TestReissue_RevokeOldTimeoutButLanded 吊销超时但 GetCertificate 查询已
// revoked → 幂等跳过：不计补偿指标、无失败审计（U21 ③ 分类口径）。
func TestReissue_RevokeOldTimeoutButLanded(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")}}
	ca := &fakeCA{certID: "CERT-NEW", revokeErr: errors.New("i/o timeout"), getStatus: "revoked"}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	before := testutil.ToFloat64(service.UserCACompensationFailureTotal)
	pem, sig := reissuePop("u1@example.com")
	_, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	require.NoError(t, err)
	assert.Equal(t, before, testutil.ToFloat64(service.UserCACompensationFailureTotal),
		"吊销已落地不得计入补偿失败指标")
	assert.Empty(t, recorded.FilterMessage("audit_failure").All())
	assert.NotEmpty(t, recorded.FilterMessageSnippet("certadmin: revoke already landed on ca-svc").All())
}

// TestReissue_NoCert 无旧证可补 → 400（防御性：注册 Saga 保证正常用户必有证；
// 员工角色 cert 三字段恒 NULL 同落此分支），不调 CA、PoP 先于证书判断之后。
func TestReissue_NoCert(t *testing.T) {
	newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{ID: "U-1", Email: "u1@example.com"}}
	ca := &fakeCA{certID: "CERT-NEW"}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls)
	assert.Empty(t, ms.updates)
}

// TestReissue_IssueFails 签发失败 → 503（gRPC Unavailable 映射），
// 旧证不动，无副作用。
func TestReissue_IssueFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &certAdminStore{user: &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")}}
	ca := &fakeCA{issueErr: status.Error(codes.Unavailable, "ca down")}
	svc := service.NewCertAdminService(ms, ca, newChallenge())

	pem, sig := reissuePop("u1@example.com")
	resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.revokeCalls, "签发失败不得触碰旧证")
	assert.Empty(t, ms.updates, "签发失败三字段不动")

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "failed", audits[0].ContextMap()["result"])
}

// TestReissue_UpdateFails Issue 成功但 SetCertFields 落库失败 →
// 尝试 Revoke 新证补偿 → 503，旧证三字段未动仍有效（与注册 Saga 同款补偿）。
func TestReissue_UpdateFails(t *testing.T) {
	t.Run("补偿成功", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &certAdminStore{
			user:      &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")},
			updateErr: errors.New("update fail"),
		}
		ca := &fakeCA{certID: "CERT-NEW"}
		svc := service.NewCertAdminService(ms, ca, newChallenge())

		pem, sig := reissuePop("u1@example.com")
		resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
		assert.Nil(t, resp)
		require.Equal(t, 1, ca.revokeCalls, "落库失败必须补偿吊销新证")
		assert.Equal(t, []string{"CERT-NEW"}, ca.revoked, "补偿对象必须是新证")
		assert.Empty(t, ms.updates, "旧证三字段未动仍有效")

		audits := recorded.FilterMessage("audit_failure").All()
		require.Len(t, audits, 1)
		assert.Equal(t, "failed", audits[0].ContextMap()["result"])
	})

	t.Run("补偿失败", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &certAdminStore{
			user:      &model.User{ID: "U-1", Email: "u1@example.com", CertID: new("CERT-OLD")},
			updateErr: errors.New("update fail"),
		}
		ca := &fakeCA{certID: "CERT-NEW", revokeErr: errors.New("revoke down")}
		svc := service.NewCertAdminService(ms, ca, newChallenge())

		before := testutil.ToFloat64(service.UserCACompensationFailureTotal)
		pem, sig := reissuePop("u1@example.com")
		resp, err := svc.Reissue(t.Context(), "U-1", pem, "nonce-1", sig)
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
		assert.Nil(t, resp)
		assert.Equal(t, before+1, testutil.ToFloat64(service.UserCACompensationFailureTotal))
		assert.Empty(t, ms.updates)

		audits := recorded.FilterMessage("audit_failure").All()
		require.Len(t, audits, 1)
		assert.Equal(t, "failed", audits[0].ContextMap()["result"])
	})
}

// --- U21 ② 调试验签 ---

// TestDebugVerify 审计 result 收敛 L19（通过 success / 不通过 rejected / 调用失败
// failed）；响应 {valid, reason_code?, message?}（reason 仅 valid=false 时下发）。
func TestDebugVerify(t *testing.T) {
	docHash := []byte("doc-hash-32-bytes-0123456789ab")
	sig := []byte("signature")

	t.Run("验签通过", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ca := &fakeCA{verifyValid: true}
		svc := service.NewCertAdminService(&certAdminStore{}, ca, newChallenge())

		resp, err := svc.DebugVerify(t.Context(), "CERT-1", docHash, sig, nil, "admin-1")
		require.NoError(t, err)
		assert.True(t, resp.Valid)
		assert.Empty(t, resp.ReasonCode, "valid=true 不下发 reason_code")

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		fields := audits[0].ContextMap()
		assert.Equal(t, "verify_cert", fields["action"])
		assert.Equal(t, "success", fields["result"])
		assert.Equal(t, "cert:CERT-1", fields["resource"])
	})

	t.Run("验签不通过-文案映射", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ca := &fakeCA{verifyReason: "signature verification failed"}
		svc := service.NewCertAdminService(&certAdminStore{}, ca, newChallenge())

		resp, err := svc.DebugVerify(t.Context(), "CERT-1", docHash, sig, nil, "admin-1")
		require.NoError(t, err)
		assert.False(t, resp.Valid)
		assert.Equal(t, "signature_verification_failed", resp.ReasonCode, "substring 映射（U21 ②）")
		assert.NotEmpty(t, resp.Message, "message 与 reason_code 同源")

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		assert.Equal(t, "rejected", audits[0].ContextMap()["result"])
	})

	t.Run("验签不通过-未命中文案兜底 other", func(t *testing.T) {
		newObserverLogger(t)
		ca := &fakeCA{verifyReason: "something unexpected happened"}
		svc := service.NewCertAdminService(&certAdminStore{}, ca, newChallenge())

		resp, err := svc.DebugVerify(t.Context(), "CERT-1", docHash, sig, nil, "admin-1")
		require.NoError(t, err)
		assert.False(t, resp.Valid)
		assert.Equal(t, "other", resp.ReasonCode, "未命中一律 other，不得失败或拒绝响应")
	})

	t.Run("verify_at 透传", func(t *testing.T) {
		newObserverLogger(t)
		ca := &fakeCA{verifyValid: true}
		svc := service.NewCertAdminService(&certAdminStore{}, ca, newChallenge())

		at := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
		_, err := svc.DebugVerify(t.Context(), "CERT-1", docHash, sig, &at, "admin-1")
		require.NoError(t, err)
		require.NotNil(t, ca.lastVerifyAt)
		assert.True(t, at.Equal(*ca.lastVerifyAt), "verify_at 必须原样透传 ca-svc（CA9 as-of）")
	})

	t.Run("证书不存在", func(t *testing.T) {
		recorded := newObserverLogger(t)
		// 契约口径（§9.1 L978 / CA3 ①）：证书不存在时 ca-svc 返 FailedPrecondition
		// → user-svc E7 映射 409（ErrFailedPrecondition），不得 404
		ca := &fakeCA{verifyErr: status.Error(codes.FailedPrecondition, "certificate not found")}
		svc := service.NewCertAdminService(&certAdminStore{}, ca, newChallenge())

		resp, err := svc.DebugVerify(t.Context(), "CERT-X", docHash, sig, nil, "admin-1")
		assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
		assert.Nil(t, resp)

		audits := recorded.FilterMessage("audit_failure").All()
		require.Len(t, audits, 1)
		assert.Equal(t, "verify_cert", audits[0].ContextMap()["action"])
		assert.Equal(t, "failed", audits[0].ContextMap()["result"])
	})
}
