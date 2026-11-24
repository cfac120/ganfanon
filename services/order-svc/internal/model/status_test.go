package model

import "testing"

// TestValidQualityStandard — CR2 / O1：0–5 白名单（与 U9 六值同源），
// 越界即 400；显式 0（NONE）合法、缺省才为 1。
func TestValidQualityStandard(t *testing.T) {
	cases := []struct {
		q    int
		want bool
	}{
		{0, true}, {1, true}, {2, true}, {3, true}, {4, true}, {5, true},
		{-1, false}, {6, false}, {255, false}, {-2147483648, false},
	}
	for _, c := range cases {
		if got := ValidQualityStandard(c.q); got != c.want {
			t.Errorf("ValidQualityStandard(%d) = %v, want %v", c.q, got, c.want)
		}
	}
}

// TestIsTerminal — OR1：COMPLETED / CANCELLED 为绝对终态，其余八态非终态。
func TestIsTerminal(t *testing.T) {
	terminal := []Status{StatusCompleted, StatusCancelled}
	nonTerminal := []Status{
		StatusPending, StatusConfirmed, StatusSourcing, StatusSourcingReview,
		StatusSupplierSelected, StatusInProduction, StatusQcPassed, StatusShipped,
	}
	for _, s := range terminal {
		if !IsTerminal(s) {
			t.Errorf("IsTerminal(%s) = false, want true", s)
		}
	}
	for _, s := range nonTerminal {
		if IsTerminal(s) {
			t.Errorf("IsTerminal(%s) = true, want false", s)
		}
	}
}

// TestToExternalStatus — OR10 外部六态合并映射（内部细分态不得外泄）：
// CONFIRMED/SOURCING/SOURCING_REVIEW/SUPPLIER_SELECTED → CONFIRMED；
// IN_PRODUCTION/QC_PASSED → IN_PRODUCTION；其余同名；未知态返回空串。
func TestToExternalStatus(t *testing.T) {
	cases := []struct {
		in   Status
		want ExternalStatus
	}{
		{StatusPending, ExternalPending},
		{StatusConfirmed, ExternalConfirmed},
		{StatusSourcing, ExternalConfirmed},
		{StatusSourcingReview, ExternalConfirmed},
		{StatusSupplierSelected, ExternalConfirmed},
		{StatusInProduction, ExternalInProduction},
		{StatusQcPassed, ExternalInProduction},
		{StatusShipped, ExternalShipped},
		{StatusCompleted, ExternalCompleted},
		{StatusCancelled, ExternalCancelled},
		{Status("DRAFT"), ""},
	}
	for _, c := range cases {
		if got := ToExternalStatus(c.in); got != c.want {
			t.Errorf("ToExternalStatus(%s) = %q, want %q", c.in, got, c.want)
		}
	}
	// 固定返回顺序 = proto 枚举值号 1–6（OR10：全部 6 行含零值）。
	wantOrder := []ExternalStatus{
		ExternalPending, ExternalConfirmed, ExternalInProduction,
		ExternalShipped, ExternalCompleted, ExternalCancelled,
	}
	if len(ExternalStatusOrder) != len(wantOrder) {
		t.Fatalf("ExternalStatusOrder len = %d, want 6", len(ExternalStatusOrder))
	}
	for i, s := range wantOrder {
		if ExternalStatusOrder[i] != s {
			t.Errorf("ExternalStatusOrder[%d] = %s, want %s", i, ExternalStatusOrder[i], s)
		}
	}
}

// TestIsCancelAction — OR13 worker 分派判据：三取消类重入完整编排，
// 两退款类只做单笔支付调和。
func TestIsCancelAction(t *testing.T) {
	cancel := []SagaAction{SagaCancelPending, SagaCancelBeforeProduction, SagaCancelInProduction}
	refund := []SagaAction{SagaRefundAfterCancel, SagaRefundAfterCompleted}
	for _, a := range cancel {
		if !IsCancelAction(a) {
			t.Errorf("IsCancelAction(%s) = false, want true", a)
		}
	}
	for _, a := range refund {
		if IsCancelAction(a) {
			t.Errorf("IsCancelAction(%s) = true, want false", a)
		}
	}
}

// TestValidPaymentType — §9.3 收银台重开入参白名单（DEPOSIT / BALANCE）。
func TestValidPaymentType(t *testing.T) {
	if !ValidPaymentType(PaymentDeposit) || !ValidPaymentType(PaymentBalance) {
		t.Error("DEPOSIT / BALANCE must be valid")
	}
	if ValidPaymentType("REFUND") || ValidPaymentType("") {
		t.Error("unknown payment type must be invalid")
	}
}
