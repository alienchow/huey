package vault

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestReconcileAccountExactAdjustmentAndGuards(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "reconcile.huey.db"), "reconcile-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	accOn, _ := v.CreateAccount(bud.ID, "Main Checking", "checking", "USD", true, 0)
	accOff, _ := v.CreateAccount(bud.ID, "Investment Account", "investment", "USD", false, 0)
	accFX, _ := v.CreateAccount(bud.ID, "Euro Savings", "savings", "EUR", true, 0)
	_ = v.SetFXRate("EUR", 1.10)

	mc, _ := v.CreateMasterCategory(bud.ID, "Everyday")
	catAdj, _ := v.CreateCategory(bud.ID, mc.ID, "Adjustments")

	// Seed transactions on Main Checking:
	// - 2026-12-01 +$1000.00 Cleared
	// - 2026-12-02 -$125.50 Cleared
	// - 2026-12-03 -$50.00 Uncleared (must remain Uncleared!)
	// - 2026-12-10 -$20.00 Cleared (future-dated > 2026-12-05, must remain Cleared!)
	tx1, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, Date: "2026-12-01",
		PayeeName: "Paycheck", CategoryID: CatImmediateIncome, Amount: 1000_000, Cleared: "Cleared",
	})
	tx2, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, Date: "2026-12-02",
		PayeeName: "Fresh Mart", CategoryID: catAdj.ID, Amount: -125_500, Cleared: "Cleared",
	})
	txUnc, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, Date: "2026-12-03",
		PayeeName: "Pending Cafe", CategoryID: catAdj.ID, Amount: -50_000, Cleared: "Uncleared",
	})
	txFuture, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, Date: "2026-12-10",
		PayeeName: "Future Bill", CategoryID: catAdj.ID, Amount: -20_000, Cleared: "Cleared",
	})

	// 1. Deviation with CreateAdjustment=false must fail.
	if _, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "0026-12-05",
		StatementBalanceMinor: 87450, CreateAdjustment: false,
	}); err == nil {
		t.Fatalf("expected out-of-range year 0026 to be rejected")
	}
	if _, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: (MaxMonetaryMilliunits / 10) + 1, CreateAdjustment: true, CategoryID: catAdj.ID,
	}); err == nil {
		t.Fatalf("expected overflowing StatementBalanceMinor to be rejected")
	}
	if _, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: 90000, CreateAdjustment: false,
	}); err == nil {
		t.Fatalf("expected error when statement differs and CreateAdjustment=false")
	}

	// 2. Deviation on On-Budget account without CategoryID must fail.
	if _, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: 90000, CreateAdjustment: true,
	}); err == nil || !strings.Contains(err.Error(), "categoryId is required") {
		t.Fatalf("expected missing categoryId error on on-budget adjustment, got %v", err)
	}

	// 3. Exact-match reconcile (cleared <= 2026-12-05 = $874.50 = 87450 minor units).
	resExact, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: 87450, CreateAdjustment: false,
	})
	if err != nil {
		t.Fatalf("ReconcileAccount exact: %v", err)
	}
	if resExact.ReconciledCount != 2 || resExact.PreviousClearedMinor != 87450 || resExact.AdjustmentMinor != 0 || resExact.AdjustmentTxID != "" {
		t.Fatalf("unexpected exact reconcile result: %+v", resExact)
	}
	if g, _ := v.GetTransaction(bud.ID, tx1.ID); g.Cleared != "Reconciled" {
		t.Fatalf("tx1 expected Reconciled, got %q", g.Cleared)
	}
	if g, _ := v.GetTransaction(bud.ID, tx2.ID); g.Cleared != "Reconciled" {
		t.Fatalf("tx2 expected Reconciled, got %q", g.Cleared)
	}
	if g, _ := v.GetTransaction(bud.ID, txUnc.ID); g.Cleared != "Uncleared" {
		t.Fatalf("txUnc must stay Uncleared, got %q", g.Cleared)
	}
	if g, _ := v.GetTransaction(bud.ID, txFuture.ID); g.Cleared != "Cleared" {
		t.Fatalf("txFuture (> statementDate) must stay Cleared, got %q", g.Cleared)
	}

	// 4. Positive & negative adjustments on On-Budget account with CategoryID.
	// Current reconciled <= 2026-12-05 is 87450; reconcile to 90000 (+2550 = +$25.50).
	resPos, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: 90000, CategoryID: catAdj.ID, CreateAdjustment: true,
	})
	if err != nil {
		t.Fatalf("ReconcileAccount positive adj: %v", err)
	}
	if resPos.AdjustmentMinor != 2550 || resPos.AdjustmentTxID == "" {
		t.Fatalf("unexpected positive adj result: %+v", resPos)
	}
	adjPosTx, err := v.GetTransaction(bud.ID, resPos.AdjustmentTxID)
	if err != nil || adjPosTx.PayeeName != ReconciliationPayeeName || adjPosTx.Memo != ReconciliationDefaultMemo || adjPosTx.Cleared != "Reconciled" || adjPosTx.CategoryID != catAdj.ID || adjPosTx.AmountMinor != 2550 {
		t.Fatalf("unexpected positive adjustment tx: %v %+v", err, adjPosTx)
	}

	// Negative adjustment: reconcile 2026-12-10 (90000 - 2000 = 88000) to 85000 (-3000 = -$30.00).
	resNeg, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOn.ID, StatementDate: "2026-12-10",
		StatementBalanceMinor: 85000, CategoryID: catAdj.ID, Memo: "Bank fee catchup", CreateAdjustment: true,
	})
	if err != nil {
		t.Fatalf("ReconcileAccount negative adj: %v", err)
	}
	if resNeg.ReconciledCount != 1 || resNeg.AdjustmentMinor != -3000 || resNeg.AdjustmentTxID == "" {
		t.Fatalf("unexpected negative adj result: %+v", resNeg)
	}
	adjNegTx, _ := v.GetTransaction(bud.ID, resNeg.AdjustmentTxID)
	if adjNegTx.Memo != "Bank fee catchup" || adjNegTx.AmountMinor != -3000 || adjNegTx.Cleared != "Reconciled" {
		t.Fatalf("unexpected negative adjustment tx: %+v", adjNegTx)
	}

	// 5. Off-Budget account adjustment succeeds WITHOUT CategoryID.
	resOff, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accOff.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: 500000, CreateAdjustment: true,
	})
	if err != nil {
		t.Fatalf("ReconcileAccount off-budget: %v", err)
	}
	adjOffTx, _ := v.GetTransaction(bud.ID, resOff.AdjustmentTxID)
	if adjOffTx.CategoryID != "" || adjOffTx.AmountMinor != 500000 || adjOffTx.Cleared != "Reconciled" {
		t.Fatalf("unexpected off-budget adjustment tx: %+v", adjOffTx)
	}

	// 6. Foreign-currency account adjustment computes frozen FX rate & base_amount_minor cleanly.
	resFX, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: accFX.ID, StatementDate: "2026-12-05",
		StatementBalanceMinor: 10000, CategoryID: catAdj.ID, CreateAdjustment: true,
	})
	if err != nil {
		t.Fatalf("ReconcileAccount EUR: %v", err)
	}
	adjFXTx, _ := v.GetTransaction(bud.ID, resFX.AdjustmentTxID)
	if adjFXTx.AmountMinor != 10000 || adjFXTx.BaseAmountMinor != 11000 {
		t.Fatalf("expected EUR 100.00 -> USD 110.00 baseMinor, got %+v", adjFXTx)
	}

	// 7. Concurrent -race read/reconcile check.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = v.ReconcileAccount(ReconcileAccountRequest{
				BudgetID: bud.ID, AccountID: accOff.ID, StatementDate: "2026-12-05",
				StatementBalanceMinor: 500000, CreateAdjustment: false,
			})
			_, _ = v.ListAccounts(bud.ID)
		}()
	}
	wg.Wait()
}
