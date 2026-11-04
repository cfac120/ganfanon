package product

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

func assertAuditField(t *testing.T, obs *observer.ObservedLogs, action, result, resource, userID string) {
	t.Helper()
	for _, e := range obs.FilterMessage("audit").All() {
		m := e.ContextMap()
		if m["action"] == action {
			require.Equal(t, result, m["result"], action)
			require.Equal(t, resource, m["resource"], action)
			require.Equal(t, userID, m["user_id"], action+" 的发起人（L26：禁留空）")
			return
		}
	}
	t.Fatalf("action=%s 未找到审计条目", action)
}

// TestAudit_ProductCreateUpdateDelete 锁产品域三 action 的 resource = product:{id}，
// 且 user_id = handler 经 WithAuditUser 注入的 JWT 身份（L26 / GC46）。
func TestAudit_ProductCreateUpdateDelete(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	ctx := WithAuditUser(t.Context(), "admin-1")
	created, err := s.CreateProduct(ctx, createReq())
	require.NoError(t, err)
	pid := created.ProductID
	assertAuditField(t, obs, "product_create", "success", "product:"+pid, "admin-1")

	obs2 := testutil.ObserverLogger(t)
	req := createReq()
	req.Name = "牡丹二"
	_, err = s.UpdateProduct(ctx, pid, req)
	require.NoError(t, err)
	assertAuditField(t, obs2, "product_update", "success", "product:"+pid, "admin-1")

	obs3 := testutil.ObserverLogger(t)
	require.NoError(t, s.DeleteProduct(ctx, pid))
	assertAuditField(t, obs3, "product_delete", "success", "product:"+pid, "admin-1")
}

// TestAudit_MediaUploadPassedAndRejected 锁 media_upload 两结果与 resource = media:{key}。
func TestAudit_MediaUploadPassedAndRejected(t *testing.T) {
	fs := seedStore()
	s := newTestService(t, fs)
	fs.mediaByKey = &model.Media{ObjectKey: "k-1", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs.judgedOK = true
	objs := &fakeObjects{objects: map[string][]byte{"k-1": onePixelJPEG()}}
	s.s3 = objs
	obs := testutil.ObserverLogger(t)
	_, err := s.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-1", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.NoError(t, err)
	// media_upload 直接用已有的 userID 入参（预签名 / 回流同一记账方，GC29a），不取 ctxUser。
	assertAuditField(t, obs, "media_upload", "passed", "media:k-1", "admin-1")

	// rejected 分支（object 缺失 → head 失败）
	fs2 := seedStore()
	s2 := newTestService(t, fs2)
	fs2.mediaByKey = &model.Media{ObjectKey: "k-2", Bucket: "product-media", ProductID: strp("p-1"), Kind: "gallery"}
	fs2.judgedOK = true
	s2.s3 = &fakeObjects{objects: map[string][]byte{}}
	obs2 := testutil.ObserverLogger(t)
	_, err = s2.SubmitMedia(t.Context(), "admin-1", SubmitMediaReq{ObjectKey: "k-2", Bucket: "product-media", ProductID: "p-1", Kind: "gallery"})
	require.Error(t, err)
	assertAuditField(t, obs2, "media_upload", "rejected", "media:k-2", "admin-1")
}
