package contract

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// countingStore 记录方法调用次数并返回预置值，供壳边界测试（组件三）。
// 组件四的 service 流程测试使用各自的 fake store，与本替身不混用。
type countingStore struct {
	calls    int
	contract *ContractRecord // FindContractByOrderID / FindContractByOrderIDTx 的预置返回值
}

func (f *countingStore) CreateContract(context.Context, *ContractRecord) error {
	f.calls++
	return nil
}
func (f *countingStore) FindContractByOrderID(context.Context, string) (*ContractRecord, error) {
	f.calls++
	return f.contract, nil
}
func (f *countingStore) FindContractMetaByOrderID(context.Context, string) (*ContractMeta, error) {
	f.calls++
	return metaOf(f.contract), nil
}
func (f *countingStore) VoidContract(context.Context, string, time.Time) error {
	f.calls++
	return nil
}
func (f *countingStore) FindSignatureByOrderID(context.Context, string) (*SignatureRecord, error) {
	f.calls++
	return nil, nil
}
func (f *countingStore) FindContractByOrderIDTx(context.Context, *sql.Tx, string) (*ContractRecord, error) {
	f.calls++
	return f.contract, nil
}
func (f *countingStore) FindSignatureByOrderIDTx(context.Context, *sql.Tx, string) (*SignatureRecord, error) {
	f.calls++
	return nil, nil
}
func (f *countingStore) MarkSignedTx(context.Context, *sql.Tx, string, time.Time) error {
	f.calls++
	return nil
}
func (f *countingStore) InsertSignatureTx(context.Context, *sql.Tx, *SignatureRecord) error {
	f.calls++
	return nil
}

// TestMapDomainErr 覆盖计划错误映射表全部 16 个非空组合 + ErrDependency 包装判定。
func TestMapDomainErr(t *testing.T) {
	tests := []struct {
		name   string
		method string
		err    error
		want   codes.Code
	}{
		{"render: voided → FailedPrecondition", "render", ErrContractVoided, codes.FailedPrecondition},
		{"render: amount inconsistent → InvalidArgument", "render", ErrAmountInconsistent, codes.InvalidArgument},
		{"render: content too large → FailedPrecondition", "render", ErrContentTooLarge, codes.FailedPrecondition},
		{"render: dependency → Unavailable", "render", ErrDependency, codes.Unavailable},
		{"submit: not found → FailedPrecondition", "submit", ErrContractNotFound, codes.FailedPrecondition},
		{"submit: cert not found → FailedPrecondition", "submit", ErrCertNotFound, codes.FailedPrecondition},
		{"submit: voided → FailedPrecondition", "submit", ErrContractVoided, codes.FailedPrecondition},
		{"submit: hash mismatch → InvalidArgument", "submit", ErrHashMismatch, codes.InvalidArgument},
		{"submit: cert owner mismatch → PermissionDenied", "submit", ErrCertOwnerMismatch, codes.PermissionDenied},
		{"submit: signed without signature → FailedPrecondition", "submit", ErrSignedNoSignature, codes.FailedPrecondition},
		{"submit: stored hash mismatch → Internal", "submit", ErrStoredHashMismatch, codes.Internal},
		{"submit: dependency → Unavailable", "submit", ErrDependency, codes.Unavailable},
		{"void: not found → NotFound", "void", ErrContractNotFound, codes.NotFound},
		{"void: dependency → Unavailable", "void", ErrDependency, codes.Unavailable},
		{"status: not found → NotFound", "status", ErrContractNotFound, codes.NotFound},
		{"status: dependency → Unavailable", "status", ErrDependency, codes.Unavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mapDomainErr(context.Background(), tt.method, tt.err)
			require.Error(t, got)
			assert.Equal(t, tt.want, status.Code(got))
		})
	}

	t.Run("ErrDependency 包装 → Unavailable（errors.Is 判定）", func(t *testing.T) {
		wrapped := fmt.Errorf("store: insert contract: %w", ErrDependency)
		got := mapDomainErr(context.Background(), "render", wrapped)
		require.Error(t, got)
		assert.Equal(t, codes.Unavailable, status.Code(got))
	})

	// 未登记错误走兜底 Internal 时必须留 WARN（否则错误原文既不入链也不入日志，运维侧零诊断）。
	t.Run("兜底分支 → Internal + WARN 留原始错误", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		got := mapDomainErr(context.Background(), "render", errors.New("bug: unmapped error"))
		require.Error(t, got)
		assert.Equal(t, codes.Internal, status.Code(got))
		assert.Equal(t, 1, recorded.FilterMessage("mapDomainErr: unmapped contract error").Len(),
			"兜底分支必须 WARN 留原文")
	})
}

// TestSubmitSignatureDeadlineExceeded 覆盖 §4.5 超时传播：预算耗尽最先执行，
// 不进领域层、不查库、不落审计（CT7 已登记口径）。
func TestSubmitSignatureDeadlineExceeded(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	store := &countingStore{}
	svc := NewService(store, nil, nil, nil, nil)

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	res, err := svc.SubmitSignature(ctx, &ca.SubmitSignatureRequest{OrderId: "order-deadline"})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
	assert.Zero(t, store.calls, "预算耗尽必须不经领域层、不查库")
	assert.Zero(t, recorded.FilterMessage("audit").Len(), "预算检查不落审计")
}

// TestContractStatusToProto 覆盖三态映射（CT5 ↔ proto 枚举 2/3/4）与未知值防御分支。
func TestContractStatusToProto(t *testing.T) {
	recorded := testutil.ObserverLogger(t)

	tests := []struct {
		name string
		in   string
		want ca.ContractStatus
	}{
		{"generated", statusGenerated, ca.ContractStatus_CONTRACT_STATUS_GENERATED},
		{"signed", statusSigned, ca.ContractStatus_CONTRACT_STATUS_SIGNED},
		{"voided", statusVoided, ca.ContractStatus_CONTRACT_STATUS_VOIDED},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, contractStatusToProto(logger.L(), tt.in))
		})
	}

	t.Run("未知值 → UNSPECIFIED + WARN", func(t *testing.T) {
		assert.Equal(t, ca.ContractStatus_CONTRACT_STATUS_UNSPECIFIED, contractStatusToProto(logger.L(), "draft"))
		assert.Equal(t, 1, recorded.FilterMessage("contractStatusToProto: unknown contract status").Len(),
			"防御分支必须 WARN 留痕")
	})
}

// TestTsProto 覆盖时间指针 → protobuf Timestamp 的可空转换。
func TestTsProto(t *testing.T) {
	assert.Nil(t, tsProto(nil), "nil → nil（可空字段不返回）")

	now := time.Now().Truncate(time.Second).UTC()
	ts := tsProto(&now)
	require.NotNil(t, ts)
	assert.Equal(t, now, ts.AsTime())
}

// TestRenderResponseShape 覆盖幂等命中响应的出参形状：document_hash 为 64 位小写 hex、
// content 原样返回、contract_id 取自既有行。
func TestRenderResponseShape(t *testing.T) {
	content := "<html>contract-content</html>"
	store := &countingStore{contract: &ContractRecord{
		ID:           "contract-shape-1",
		OrderID:      "order-shape-1",
		CustomerID:   "cust-shape-1",
		Status:       statusGenerated,
		Content:      content,
		DocumentHash: strings.Repeat("ab", 32),
	}}
	svc := NewService(store, nil, nil, nil, nil)

	res, err := svc.ContractRender(context.Background(), &ca.ContractRenderRequest{OrderId: "order-shape-1"})
	require.NoError(t, err)
	assert.Equal(t, "contract-shape-1", res.ContractId)
	assert.Equal(t, content, res.HtmlContent)
	assert.Regexp(t, `^[0-9a-f]{64}$`, res.DocumentHash)
}
