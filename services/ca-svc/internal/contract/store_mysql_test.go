package contract

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 本文件以 sqlmock 覆盖 mysqlStore 的业务承载面（仓库既有惯例，user-svc 同款）：
// ① 1062 → ErrDuplicateKey 映射（CT8 幂等权威判据的应用层判定面）；
// ② CAS affected=0 → ErrStatusNotChanged（调用方重读分类的触发面）；
// ③ ScanRows 列往返（含 NULL 指针列）与参数化查询。
// 纯 DDL / 驱动自身行为不在此测（GC14）；行锁语义由组件五集成层覆盖。

// contractColumns 与 000004 列序一致（SELECT * 的 ScanRows 依赖列名匹配 db: tags）。
func contractColumns() []string {
	return []string{"id", "order_id", "customer_id", "status", "content",
		"document_hash", "created_at", "signed_at", "voided_at", "updated_at"}
}

// signatureColumns 与 000005 列序一致。
func signatureColumns() []string {
	return []string{"id", "order_id", "cert_id", "document_hash", "signature", "signed_ip", "signed_at"}
}

// contractMetaColumns 是只读投影的显式列清单（不含 content，与 store 的查询同序）。
func contractMetaColumns() []string {
	return []string{"id", "order_id", "customer_id", "status", "document_hash",
		"created_at", "signed_at", "voided_at", "updated_at"}
}

func TestMySQLStore_CreateContract(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()

	t.Run("成功", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("INSERT INTO contracts").
			WillReturnResult(sqlmock.NewResult(1, 1))

		store := NewMySQLStore(db)
		err = store.CreateContract(context.Background(), &ContractRecord{
			ID: "c-1", OrderID: "o-1", CustomerID: "cu-1", Status: statusGenerated,
			Content: "content", DocumentHash: "hash", CreatedAt: now, UpdatedAt: now,
		})
		require.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("1062 → ErrDuplicateKey", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("INSERT INTO contracts").
			WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"})

		store := NewMySQLStore(db)
		err = store.CreateContract(context.Background(), &ContractRecord{
			ID: "c-1", OrderID: "o-1", CustomerID: "cu-1", Status: statusGenerated,
			Content: "content", DocumentHash: "hash", CreatedAt: now, UpdatedAt: now,
		})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrDuplicateKey), "1062 必须可经 errors.Is 命中哨兵")
		assert.True(t, IsDuplicateKey(err))
	})

	t.Run("其他错误原样包装", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("INSERT INTO contracts").WillReturnError(errors.New("conn refused"))

		store := NewMySQLStore(db)
		err = store.CreateContract(context.Background(), &ContractRecord{
			ID: "c-1", OrderID: "o-1", CustomerID: "cu-1", Status: statusGenerated,
			Content: "content", DocumentHash: "hash", CreatedAt: now, UpdatedAt: now,
		})
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrDuplicateKey))
		assert.Contains(t, err.Error(), "insert contract")
	})

	t.Run("nil 记录防御", func(t *testing.T) {
		db, _, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		err = NewMySQLStore(db).CreateContract(context.Background(), nil)
		require.Error(t, err)
	})
}

func TestMySQLStore_FindContractByOrderID(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()

	t.Run("命中（含 NULL 指针列）", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		rows := sqlmock.NewRows(contractColumns()).
			AddRow("c-1", "o-1", "cu-1", statusGenerated, "content", "hash", now, nil, nil, now)
		mock.ExpectQuery("SELECT \\* FROM contracts WHERE order_id = \\?").
			WithArgs("o-1").WillReturnRows(rows)

		rec, err := NewMySQLStore(db).FindContractByOrderID(context.Background(), "o-1")
		require.NoError(t, err)
		require.NotNil(t, rec)
		assert.Equal(t, "c-1", rec.ID)
		assert.Equal(t, "cu-1", rec.CustomerID)
		assert.Nil(t, rec.SignedAt, "NULL signed_at 必须为 nil 指针")
		assert.Nil(t, rec.VoidedAt)
		assert.Equal(t, now, rec.CreatedAt)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("未命中 → (nil, nil)", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectQuery("SELECT \\* FROM contracts WHERE order_id = \\?").
			WithArgs("o-x").WillReturnRows(sqlmock.NewRows(contractColumns()))

		rec, err := NewMySQLStore(db).FindContractByOrderID(context.Background(), "o-x")
		require.NoError(t, err)
		assert.Nil(t, rec)
	})

	t.Run("查询错误", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectQuery("SELECT \\* FROM contracts WHERE order_id = \\?").
			WithArgs("o-1").WillReturnError(errors.New("mysql down"))

		_, err = NewMySQLStore(db).FindContractByOrderID(context.Background(), "o-1")
		require.Error(t, err)
	})

	t.Run("空 orderID 防御", func(t *testing.T) {
		db, _, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		_, err = NewMySQLStore(db).FindContractByOrderID(context.Background(), "")
		require.Error(t, err)
	})
}

// TestMySQLStore_FindContractMetaByOrderID 覆盖只读投影：查询必须不取 content LONGTEXT
// （CT2 闸门 ≤2MB，作废 / 状态查询不需要正文），且投影列逐字段往返。
func TestMySQLStore_FindContractMetaByOrderID(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()

	t.Run("命中且查询不取 content", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		rows := sqlmock.NewRows(contractMetaColumns()).
			AddRow("c-1", "o-1", "cu-1", statusGenerated, "hash", now, nil, nil, now)
		// 正则钉住列清单：出现 content 即本用例失败（退回 SELECT * 会被抓到）
		mock.ExpectQuery(`SELECT id, order_id, customer_id, status, document_hash,\s+created_at, signed_at, voided_at, updated_at\s+FROM contracts WHERE order_id = \?`).
			WithArgs("o-1").WillReturnRows(rows)

		meta, err := NewMySQLStore(db).FindContractMetaByOrderID(context.Background(), "o-1")
		require.NoError(t, err)
		require.NotNil(t, meta)
		assert.Equal(t, "c-1", meta.ID)
		assert.Equal(t, statusGenerated, meta.Status)
		assert.Equal(t, "hash", meta.DocumentHash)
		assert.Nil(t, meta.SignedAt, "NULL signed_at 必须为 nil 指针")
		assert.Nil(t, meta.VoidedAt)
		assert.Equal(t, now, meta.UpdatedAt)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("未命中 → (nil, nil)；空 orderID 防御", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectQuery("FROM contracts WHERE order_id = \\?").
			WithArgs("o-x").WillReturnRows(sqlmock.NewRows(contractMetaColumns()))

		meta, err := NewMySQLStore(db).FindContractMetaByOrderID(context.Background(), "o-x")
		require.NoError(t, err)
		assert.Nil(t, meta)

		_, err = NewMySQLStore(db).FindContractMetaByOrderID(context.Background(), "")
		require.Error(t, err)
	})
}

func TestMySQLStore_VoidContract(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()

	t.Run("CAS 命中", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("UPDATE contracts").WillReturnResult(sqlmock.NewResult(0, 1))

		err = NewMySQLStore(db).VoidContract(context.Background(), "o-1", now)
		require.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("affected=0 → ErrStatusNotChanged", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("UPDATE contracts").WillReturnResult(sqlmock.NewResult(0, 0))

		err = NewMySQLStore(db).VoidContract(context.Background(), "o-1", now)
		assert.ErrorIs(t, err, ErrStatusNotChanged)
	})

	t.Run("执行错误", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("UPDATE contracts").WillReturnError(errors.New("mysql down"))

		err = NewMySQLStore(db).VoidContract(context.Background(), "o-1", now)
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrStatusNotChanged))
	})
}

func TestMySQLStore_FindSignatureByOrderID(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()

	t.Run("命中", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		rows := sqlmock.NewRows(signatureColumns()).
			AddRow("s-1", "o-1", "CERT-1", "hash", "c2ln", "192.0.2.1", now)
		mock.ExpectQuery("SELECT \\* FROM signatures WHERE order_id = \\?").
			WithArgs("o-1").WillReturnRows(rows)

		rec, err := NewMySQLStore(db).FindSignatureByOrderID(context.Background(), "o-1")
		require.NoError(t, err)
		require.NotNil(t, rec)
		assert.Equal(t, "s-1", rec.ID)
		assert.Equal(t, "CERT-1", rec.CertID)
		assert.Equal(t, "192.0.2.1", rec.SignedIP)
	})

	t.Run("未命中 → (nil, nil)", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectQuery("SELECT \\* FROM signatures WHERE order_id = \\?").
			WithArgs("o-x").WillReturnRows(sqlmock.NewRows(signatureColumns()))

		rec, err := NewMySQLStore(db).FindSignatureByOrderID(context.Background(), "o-x")
		require.NoError(t, err)
		assert.Nil(t, rec)
	})
}

func TestMySQLStore_TxVariants(t *testing.T) {
	now := time.Now().Truncate(time.Second).UTC()

	// 事务变体与普通变体同构（*sql.Tx 实现同一 Execer/Query 面）；
	// 此处覆盖 Tx 查询路径 + MarkSignedTx 的 CAS 语义 + InsertSignatureTx 的 1062 映射。
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	store := NewMySQLStore(db)

	t.Run("FindContractByOrderIDTx 命中", func(t *testing.T) {
		rows := sqlmock.NewRows(contractColumns()).
			AddRow("c-1", "o-1", "cu-1", statusGenerated, "content", "hash", now, nil, nil, now)
		mock.ExpectQuery("SELECT \\* FROM contracts WHERE order_id = \\?").
			WithArgs("o-1").WillReturnRows(rows)
		rec, err := store.FindContractByOrderIDTx(context.Background(), tx, "o-1")
		require.NoError(t, err)
		require.NotNil(t, rec)
		assert.Equal(t, "c-1", rec.ID)
	})

	t.Run("FindSignatureByOrderIDTx 未命中", func(t *testing.T) {
		mock.ExpectQuery("SELECT \\* FROM signatures WHERE order_id = \\?").
			WithArgs("o-x").WillReturnRows(sqlmock.NewRows(signatureColumns()))
		rec, err := store.FindSignatureByOrderIDTx(context.Background(), tx, "o-x")
		require.NoError(t, err)
		assert.Nil(t, rec)
	})

	t.Run("MarkSignedTx CAS 命中", func(t *testing.T) {
		mock.ExpectExec("UPDATE contracts").WillReturnResult(sqlmock.NewResult(0, 1))
		err := store.MarkSignedTx(context.Background(), tx, "o-1", now)
		require.NoError(t, err)
	})

	t.Run("MarkSignedTx affected=0 → ErrStatusNotChanged", func(t *testing.T) {
		mock.ExpectExec("UPDATE contracts").WillReturnResult(sqlmock.NewResult(0, 0))
		err := store.MarkSignedTx(context.Background(), tx, "o-1", now)
		assert.ErrorIs(t, err, ErrStatusNotChanged)
	})

	t.Run("InsertSignatureTx 成功", func(t *testing.T) {
		mock.ExpectExec("INSERT INTO signatures").WillReturnResult(sqlmock.NewResult(1, 1))
		err := store.InsertSignatureTx(context.Background(), tx, &SignatureRecord{
			ID: "s-1", OrderID: "o-1", CertID: "CERT-1", DocumentHash: "hash",
			Signature: "c2ln", SignedIP: "192.0.2.1", SignedAt: now,
		})
		require.NoError(t, err)
	})

	t.Run("InsertSignatureTx 1062 → ErrDuplicateKey", func(t *testing.T) {
		mock.ExpectExec("INSERT INTO signatures").
			WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"})
		err := store.InsertSignatureTx(context.Background(), tx, &SignatureRecord{
			ID: "s-2", OrderID: "o-1", CertID: "CERT-1", DocumentHash: "hash",
			Signature: "c2ln", SignedIP: "192.0.2.1", SignedAt: now,
		})
		assert.True(t, errors.Is(err, ErrDuplicateKey))
	})

	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	assert.NoError(t, mock.ExpectationsWereMet())
}
