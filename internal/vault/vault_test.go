package vault

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestVaultEncryptionAtRestAndPasswordLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HUEY_DATA_DIR", filepath.Join(tmpDir, "appdata"))
	t.Setenv(EnvWorkspaceDir, "none")

	vaultPath := filepath.Join(tmpDir, "secret-test.huey.db")
	vaultPath2 := filepath.Join(tmpDir, "secret-test-2.huey.db")

	v, err := Create(vaultPath, "swiss-snowfox-2026")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// Verify per-vault random salt sidecar exists with 0600 permissions.
	saltInfo, err := os.Stat(saltFilePath(vaultPath))
	if err != nil {
		t.Fatalf("expected salt sidecar file: %v", err)
	}
	if perm := saltInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("salt file perms = %o, want 0600", perm)
	}
	vaultInfoStat, err := os.Stat(vaultPath)
	if err != nil {
		t.Fatalf("stat vault failed: %v", err)
	}
	if perm := vaultInfoStat.Mode().Perm(); perm != 0o600 {
		t.Fatalf("vault file perms = %o, want 0600", perm)
	}

	// Second vault with identical password must have a different salt & ciphertext.
	vOther, err := Create(vaultPath2, "swiss-snowfox-2026")
	if err != nil {
		t.Fatalf("Create second vault failed: %v", err)
	}
	if err := vOther.Close(); err != nil {
		t.Fatalf("Close second vault failed: %v", err)
	}
	salt1, _ := os.ReadFile(saltFilePath(vaultPath))
	salt2, _ := os.ReadFile(saltFilePath(vaultPath2))
	if bytes.Equal(salt1, salt2) {
		t.Fatal("two distinct vaults produced identical random salts")
	}

	b, err := v.CreateBudget("Zurich Household", "CHF", true)
	if err != nil {
		t.Fatalf("CreateBudget failed: %v", err)
	}

	accs, err := v.ListAccounts(b.ID)
	if err != nil || len(accs) == 0 {
		t.Fatalf("ListAccounts failed: %v (len=%d)", err, len(accs))
	}

	_, err = v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   b.ID,
		AccountID:  accs[0].ID,
		Date:       "2026-11-15",
		Amount:     5000000, // 5000.00 CHF
		PayeeName:  "SUPERSECRET_ZURICH_EMPLOYER",
		CategoryID: CatImmediateIncome,
		Memo:       "TOPSECRET_SALARY_MEMO",
		Cleared:    "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction failed: %v", err)
	}

	if err := v.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Operations on a closed/locked vault must return ErrVaultLocked.
	if _, err := v.ListBudgets(); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("expected ErrVaultLocked after Close, got %v", err)
	}

	// Verify encryption at rest: raw file must NOT contain SQLite magic or plaintext strings.
	raw, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if len(raw) < 4096 || len(raw)%4096 != 0 {
		t.Fatalf("expected vault size >= 4096 and multiple of 4096, got %d", len(raw))
	}
	if bytes.HasPrefix(raw, []byte("SQLite format 3\x00")) {
		t.Fatal("vault file starts with plaintext SQLite header — NOT encrypted at rest!")
	}
	for _, needle := range []string{"SUPERSECRET_ZURICH_EMPLOYER", "TOPSECRET_SALARY_MEMO", "Zurich Household", "huey-finance"} {
		if bytes.Contains(raw, []byte(needle)) {
			t.Fatalf("plaintext string %q leaked into vault file on disk!", needle)
		}
	}

	// Verify detection finds our encrypted vault via custom dir and respects HUEY_DATA_DIR isolation.
	detectedIsolated := DetectVaults()
	if len(detectedIsolated) != 0 {
		t.Fatalf("expected 0 vaults in isolated empty HUEY_DATA_DIR, got %+v", detectedIsolated)
	}
	detected := DetectVaults(tmpDir)
	found := false
	for _, d := range detected {
		if d.Path == vaultPath && d.Encrypted && d.Compatible {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("DetectVaults did not detect %s (got %+v)", vaultPath, detected)
	}

	// Wrong password must fail.
	if _, err := Open(vaultPath, "wrong-password"); !errors.Is(err, ErrInvalidPasswordOrVault) {
		t.Fatalf("expected ErrInvalidPasswordOrVault on wrong password, got %v", err)
	}

	// Correct password must succeed and decrypt data.
	v2, err := Open(vaultPath, "swiss-snowfox-2026")
	if err != nil {
		t.Fatalf("Open with correct password failed: %v", err)
	}
	budgets, err := v2.ListBudgets()
	if err != nil || len(budgets) != 1 || budgets[0].Name != "Zurich Household" {
		t.Fatalf("unexpected budgets after reopen: %+v err=%v", budgets, err)
	}

	// Re-key / change password must rotate salt and preserve data.
	if err := v2.ChangePassword("swiss-snowfox-2026", "arctic-vault-9999"); err != nil {
		t.Fatalf("ChangePassword failed: %v", err)
	}
	saltAfterRekey, _ := os.ReadFile(saltFilePath(vaultPath))
	if bytes.Equal(salt1, saltAfterRekey) {
		t.Fatal("ChangePassword did not rotate the vault salt")
	}
	if err := v2.Close(); err != nil {
		t.Fatalf("Close after rekey failed: %v", err)
	}

	// Old password must now fail.
	if _, err := Open(vaultPath, "swiss-snowfox-2026"); err == nil {
		t.Fatal("old password should fail after ChangePassword")
	}

	// New password must succeed and preserve transactions.
	v3, err := Open(vaultPath, "arctic-vault-9999")
	if err != nil {
		t.Fatalf("Open with new password failed: %v", err)
	}
	defer v3.Close()

	txRes, err := v3.ListTransactions(b.ID, "", "SUPERSECRET", "", 50, 0)
	if err != nil || txRes.TotalCount != 1 {
		t.Fatalf("expected 1 preserved transaction after rekey, got count=%d err=%v", txRes.TotalCount, err)
	}
}

func TestVaultSecurityEdgeCases(t *testing.T) {
	tmpDir := t.TempDir()

	// Weak passwords must be rejected.
	for _, weak := range []string{"", "   ", "abc", "123"} {
		if _, err := Create(filepath.Join(tmpDir, "weak.huey.db"), weak); !errors.Is(err, ErrWeakPassword) {
			t.Fatalf("Create with weak password %q: want ErrWeakPassword, got %v", weak, err)
		}
	}

	// Duplicate Create at existing path must return ErrVaultAlreadyExists.
	p := filepath.Join(tmpDir, "dup.huey.db")
	v, err := Create(p, "valid-pass")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	_ = v.Close()
	if _, err := Create(p, "valid-pass"); !errors.Is(err, ErrVaultAlreadyExists) {
		t.Fatalf("duplicate Create: want ErrVaultAlreadyExists, got %v", err)
	}

	// Plaintext SQLite file must be rejected by Open and flagged by InspectCandidate.
	plainPath := filepath.Join(tmpDir, "plain.huey.db")
	plainData := make([]byte, 8192)
	copy(plainData, []byte(sqliteMagicHead))
	if err := os.WriteFile(plainPath, plainData, 0o600); err != nil {
		t.Fatal(err)
	}
	dv, ok := InspectCandidate(plainPath, "custom")
	if !ok || dv.Encrypted || dv.Compatible {
		t.Fatalf("InspectCandidate on plaintext SQLite: got ok=%v dv=%+v", ok, dv)
	}
	if _, err := Open(plainPath, "valid-pass"); !errors.Is(err, ErrPlaintextSQLite) {
		t.Fatalf("Open on plaintext SQLite: want ErrPlaintextSQLite, got %v", err)
	}

	// SQL injection / malformed hex key must be rejected by validateHexKey.
	for _, bad := range []string{
		"",
		"deadbeef",
		"000000000000000000000000000000000000000000000000000000000000000'",
		"000000000000000000000000000000000000000000000000000000000000000g",
		"a'; DROP TABLE budgets; --",
	} {
		if err := validateHexKey(bad); !errors.Is(err, ErrInvalidHexKey) {
			t.Fatalf("validateHexKey(%q): want ErrInvalidHexKey, got %v", bad, err)
		}
	}
}

func TestZeroBasedBudgetMathCarryoverAndRedArrow(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "math.huey.db"), "pass1234")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Math Test", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(b.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Living")
	if err != nil {
		t.Fatal(err)
	}
	catFood, err := v.CreateCategory(b.ID, mc.ID, "Groceries")
	if err != nil {
		t.Fatal(err)
	}
	catReimb, err := v.CreateCategory(b.ID, mc.ID, "Work Reimbursements")
	if err != nil {
		t.Fatal(err)
	}
	// Insert a YNAB4-style Pre-YNAB Debt category to verify automatic red-arrow confinement.
	preDebtCatID := b.ID + ":Category/PreYNABDebt/CC-01"
	if _, err := v.DB().Exec(`
		INSERT INTO categories (id, budget_id, master_category_id, name, hidden, sortable_index, note)
		VALUES (?, ?, ?, 'Visa Pre-YNAB Debt', 0, 9000, '')
	`, preDebtCatID, b.ID, mc.ID); err != nil {
		t.Fatal(err)
	}

	// Month 1 (2026-10):
	// - Immediate income: +3000.00
	// - Deferred income (for Nov): +1000.00
	// - Groceries: budgeted 600, spent 750 -> -150 (default overspending -> hits Nov TBB, Dec/Nov groceries starts at 0)
	// - Work Reimbursements: budgeted 0, spent 200, Confined (red arrow) -> carries -200 in category, does NOT hit Nov TBB
	// - PreYNABDebt: budgeted 0, starting debt -500 (no explicit Confined row!) -> MUST auto-confine to -500 in Nov & Dec!
	mustSave := func(req SaveTransactionRequest) {
		t.Helper()
		if _, err := v.SaveTransaction(req); err != nil {
			t.Fatalf("SaveTransaction failed: %v", err)
		}
	}

	mustSave(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-01",
		Amount: 3000_000, PayeeName: "Employer", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	})
	mustSave(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-25",
		Amount: 1000_000, PayeeName: "Employer Next Month", CategoryID: CatDeferredIncome, Cleared: "Cleared",
	})
	if err := v.SetCategoryBudget(b.ID, "2026-10", catFood.ID, 600_000); err != nil {
		t.Fatal(err)
	}
	mustSave(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-12",
		Amount: -750_000, PayeeName: "Migros", CategoryID: catFood.ID, Cleared: "Cleared",
	})
	if err := v.SetOverspendingHandling(b.ID, "2026-10", catReimb.ID, "Confined"); err != nil {
		t.Fatal(err)
	}
	mustSave(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-15",
		Amount: -200_000, PayeeName: "Hotel", CategoryID: catReimb.ID, Cleared: "Cleared",
	})
	mustSave(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-02",
		Amount: -500_000, PayeeName: "Starting Debt", CategoryID: preDebtCatID, Cleared: "Cleared",
	})

	// Check Month 1 (2026-10):
	m1, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if m1.IncomeThisMonth != 3000_000 {
		t.Fatalf("Oct IncomeThisMonth = %d, want 3000000", m1.IncomeThisMonth)
	}
	if m1.ToBeBudgeted != 2400_000 {
		t.Fatalf("Oct ToBeBudgeted = %d, want 2400000", m1.ToBeBudgeted)
	}
	// Accounting identity in Oct: TBB (2400) + TotalAvailable (-150 - 200 - 500 = -850) + DeferredInOct (1000) == OnBudgetCash (2550)
	if got := m1.ToBeBudgeted + m1.TotalAvailable + 1000_000; got != m1.OnBudgetCash {
		t.Fatalf("Oct accounting identity failed: TBB(%d)+Avail(%d)+Def(1000000)=%d != OnBudgetCash(%d)",
			m1.ToBeBudgeted, m1.TotalAvailable, got, m1.OnBudgetCash)
	}

	// Check Month 2 (2026-11):
	// - Deferred income from Oct (+1000) arrives in Nov -> cumIncome = 4000
	// - Oct default overspending (-150 from Groceries) hits Nov TBB -> TBB = 4000 - 600 - 150 = 3250
	// - Groceries starts at 0; budget 500 -> Available = 500, TBB = 2750
	// - Work Reimbursements carries -200 (Confined)
	// - PreYNABDebt carries -500 (auto-Confined without a Nov monthly_budgets row!)
	if err := v.SetCategoryBudget(b.ID, "2026-11", catFood.ID, 500_000); err != nil {
		t.Fatal(err)
	}
	m2, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if m2.IncomeThisMonth != 1000_000 {
		t.Fatalf("Nov IncomeThisMonth = %d, want 1000000 (deferred rollover)", m2.IncomeThisMonth)
	}
	if m2.OverspentLastMon != -150_000 {
		t.Fatalf("Nov OverspentLastMon = %d, want -150000", m2.OverspentLastMon)
	}
	if m2.ToBeBudgeted != 2750_000 {
		t.Fatalf("Nov ToBeBudgeted = %d, want 2750000", m2.ToBeBudgeted)
	}
	rowByID := make(map[string]CategoryBudgetRow)
	for _, r := range m2.Groups[0].Categories {
		rowByID[r.CategoryID] = r
	}
	if rowByID[catFood.ID].Available != 500_000 {
		t.Fatalf("Nov Groceries Available = %d, want 500000", rowByID[catFood.ID].Available)
	}
	if rowByID[catReimb.ID].Available != -200_000 {
		t.Fatalf("Nov Reimb Available = %d, want -200000 (red arrow carryover)", rowByID[catReimb.ID].Available)
	}
	if rowByID[preDebtCatID].Available != -500_000 {
		t.Fatalf("Nov PreYNABDebt Available = %d, want -500000 (auto-confined)", rowByID[preDebtCatID].Available)
	}
	// Accounting identity in Nov (no deferred income in Nov): TBB + TotalAvailable == OnBudgetCash
	if got := m2.ToBeBudgeted + m2.TotalAvailable; got != m2.OnBudgetCash {
		t.Fatalf("Nov accounting identity failed: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			m2.ToBeBudgeted, m2.TotalAvailable, got, m2.OnBudgetCash)
	}

	// Check Month 3 (2026-12): PreYNABDebt MUST still carry -500 without hitting Dec TBB!
	m3, err := v.GetBudgetMonth(b.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	row3 := make(map[string]CategoryBudgetRow)
	for _, r := range m3.Groups[0].Categories {
		row3[r.CategoryID] = r
	}
	if row3[preDebtCatID].Available != -500_000 {
		t.Fatalf("Dec PreYNABDebt Available = %d, want -500000", row3[preDebtCatID].Available)
	}
	if got := m3.ToBeBudgeted + m3.TotalAvailable; got != m3.OnBudgetCash {
		t.Fatalf("Dec accounting identity failed: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			m3.ToBeBudgeted, m3.TotalAvailable, got, m3.OnBudgetCash)
	}
}

func TestSplitAndTransferTransactionInvariants(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "splits.huey.db"), "pass1234")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Split & Transfer", "CHF", false)
	if err != nil {
		t.Fatal(err)
	}
	chk, err := v.CreateAccount(b.ID, "Checking", "Checking", "CHF", true, 1000_000)
	if err != nil {
		t.Fatal(err)
	}
	sav, err := v.CreateAccount(b.ID, "Savings", "Savings", "CHF", true, 500_000)
	if err != nil {
		t.Fatal(err)
	}
	trk, err := v.CreateAccount(b.ID, "Brokerage", "InvestmentAccount", "CHF", false, 2000_000)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Everyday")
	if err != nil {
		t.Fatal(err)
	}
	catGroc, err := v.CreateCategory(b.ID, mc.ID, "Groceries")
	if err != nil {
		t.Fatal(err)
	}
	catHome, err := v.CreateCategory(b.ID, mc.ID, "Household")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Mismatched split sum must be rejected.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-10", Amount: -100_000,
		PayeeName: "Coop", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catGroc.ID, Amount: -60_000},
			{CategoryID: catHome.ID, Amount: -30_000}, // sums to -90, not -100!
		},
	}); err == nil {
		t.Fatal("expected mismatched split sum to fail")
	}

	// 2. Valid split enforces CatSplit and splits activity accurately.
	splitTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-10", Amount: -100_000,
		PayeeName: "Coop_100%_Market", CategoryID: catGroc.ID, Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catGroc.ID, Amount: -60_000, Memo: "cheese_50%"},
			{CategoryID: catHome.ID, Amount: -40_000, Memo: "soap"},
		},
	})
	if err != nil {
		t.Fatalf("SaveTransaction split failed: %v", err)
	}
	if splitTx.CategoryID != CatSplit {
		t.Fatalf("expected split CategoryID=%q, got %q", CatSplit, splitTx.CategoryID)
	}

	// Search with SQL LIKE metacharacters (% and _) and sub-transaction memo!
	searchRes, err := v.ListTransactions(b.ID, "", "cheese_50%", "", 50, 0)
	if err != nil || searchRes.TotalCount != 1 || len(searchRes.Transactions[0].SubTransactions) != 2 {
		t.Fatalf("expected 1 split tx matched by sub_tx memo, got count=%d err=%v", searchRes.TotalCount, err)
	}
	// Searching for literal "%" should NOT match "Starting Balance" (which has no "%").
	pctRes, err := v.ListTransactions(b.ID, "", "%", "", 50, 0)
	if err != nil || pctRes.TotalCount != 1 {
		t.Fatalf("LIKE escaping failed: searching '%%' matched %d rows (want 1)", pctRes.TotalCount)
	}

	// 3. Unsplitting a split transaction must delete old sub_transactions and move full activity.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: splitTx.ID, BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-10", Amount: -100_000,
		PayeeName: "Coop", CategoryID: catGroc.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("unsplit update failed: %v", err)
	}
	mv, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range mv.Groups[0].Categories {
		if r.CategoryID == catGroc.ID && r.Activity != -100_000 {
			t.Fatalf("Groceries activity after unsplit = %d, want -100000", r.Activity)
		}
		if r.CategoryID == catHome.ID && r.Activity != 0 {
			t.Fatalf("Household activity after unsplit = %d, want 0 (stale split leaked!)", r.Activity)
		}
	}

	// 4. Self-transfer must be rejected.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-11", Amount: -50_000,
		TransferAccountID: chk.ID,
	}); err == nil {
		t.Fatal("expected self-transfer to be rejected")
	}

	// 5. On-budget transfer create, edit, target switch, transition to non-transfer, and delete.
	trTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-11", Amount: -200_000,
		TransferAccountID: sav.ID, CategoryID: catGroc.ID, Memo: "Move to savings",
	})
	if err != nil {
		t.Fatalf("transfer create failed: %v", err)
	}
	if trTx.CategoryID != "" {
		t.Fatalf("on-budget to on-budget transfer should clear categoryId, got %q", trTx.CategoryID)
	}
	if trTx.TransferTxID == "" {
		t.Fatal("expected paired transferTransactionId")
	}
	accs, err := v.ListAccounts(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	bal := make(map[string]int64)
	for _, a := range accs {
		bal[a.ID] = a.Balance
	}
	// Checking: 1000 - 100 - 200 = 700; Savings: 500 + 200 = 700
	if bal[chk.ID] != 700_000 || bal[sav.ID] != 700_000 {
		t.Fatalf("unexpected balances after transfer: chk=%d sav=%d", bal[chk.ID], bal[sav.ID])
	}

	// Edit transfer amount (-200 -> -250) and retarget to Brokerage (tracking):
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: trTx.ID, BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-12", Amount: -250_000,
		TransferAccountID: trk.ID, CategoryID: catHome.ID, Memo: "Invest",
	}); err != nil {
		t.Fatalf("transfer edit failed: %v", err)
	}
	accs, _ = v.ListAccounts(b.ID)
	for _, a := range accs {
		bal[a.ID] = a.Balance
	}
	// Checking: 1000 - 100 - 250 = 650; Savings: back to 500; Brokerage: 2000 + 250 = 2250
	if bal[chk.ID] != 650_000 || bal[sav.ID] != 500_000 || bal[trk.ID] != 2250_000 {
		t.Fatalf("unexpected balances after retargeted transfer: chk=%d sav=%d trk=%d", bal[chk.ID], bal[sav.ID], bal[trk.ID])
	}

	// Transition transfer -> non-transfer must delete the counter-row in Brokerage!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: trTx.ID, BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-12", Amount: -250_000,
		PayeeName: "Direct Purchase", CategoryID: catHome.ID,
	}); err != nil {
		t.Fatalf("transfer->non-transfer edit failed: %v", err)
	}
	accs, _ = v.ListAccounts(b.ID)
	for _, a := range accs {
		bal[a.ID] = a.Balance
	}
	if bal[trk.ID] != 2000_000 {
		t.Fatalf("orphan counter-tx remained on Brokerage: balance=%d, want 2000000", bal[trk.ID])
	}

	// DeleteAccount must unlink transfer links on surviving accounts.
	tr2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chk.ID, Date: "2026-11-13", Amount: -100_000,
		TransferAccountID: sav.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.DeleteAccount(b.ID, sav.ID); err != nil {
		t.Fatalf("DeleteAccount failed: %v", err)
	}
	listAfterDel, err := v.ListTransactions(b.ID, chk.ID, "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tx := range listAfterDel.Transactions {
		if tx.ID == tr2.ID && (tx.TransferAccountID != "" || tx.TransferTxID != "") {
			t.Fatalf("DeleteAccount left dangling transfer links on surviving tx: %+v", tx)
		}
	}

	// DeleteCategory must clean monthly_budgets and transaction references.
	if err := v.SetCategoryBudget(b.ID, "2026-11", catHome.ID, 300_000); err != nil {
		t.Fatal(err)
	}
	if err := v.DeleteCategory(b.ID, catHome.ID); err != nil {
		t.Fatalf("DeleteCategory failed: %v", err)
	}
	var mbLeft int
	_ = v.DB().QueryRow(`SELECT COUNT(*) FROM monthly_budgets WHERE budget_id = ? AND category_id = ?`, b.ID, catHome.ID).Scan(&mbLeft)
	if mbLeft != 0 {
		t.Fatalf("DeleteCategory left %d orphaned monthly_budgets rows", mbLeft)
	}
}

func TestGetReportPercentagesAndUncategorized(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "report.huey.db"), "pass1234")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Report Test", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(b.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	trk, err := v.CreateAccount(b.ID, "401k", "InvestmentAccount", "USD", false, 5000_000)
	if err != nil {
		t.Fatal(err)
	}
	_ = trk
	mc, err := v.CreateMasterCategory(b.ID, "Travel")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(b.ID, mc.ID, "Flights")
	if err != nil {
		t.Fatal(err)
	}

	// Income: +2000; Flight outflow: -1000; Reimbursement: +950 (net category spend = 50); Uncategorized outflow: -500.
	// Previously TopPayees divided 1000 / 50 = 2000%! Now must stay <= 100%!
	for _, req := range []SaveTransactionRequest{
		{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-11-01", Amount: 2000_000, PayeeName: "Employer", CategoryID: CatImmediateIncome},
		{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-11-05", Amount: -1000_000, PayeeName: "Swiss Air", CategoryID: cat.ID},
		{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-11-06", Amount: 950_000, PayeeName: "Company Reimb", CategoryID: cat.ID},
		{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-11-08", Amount: -500_000, PayeeName: "Mystery Shop", CategoryID: ""},
	} {
		if _, err := v.SaveTransaction(req); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := v.GetReport(b.ID, "2026-11", "2026-11")
	if err != nil {
		t.Fatalf("GetReport failed: %v", err)
	}
	if rep.TotalIncome != 2000_000 {
		t.Fatalf("TotalIncome = %d, want 2000000", rep.TotalIncome)
	}
	// Net expense = (1000 - 950) + 500 = 550
	if rep.TotalExpense != 550_000 {
		t.Fatalf("TotalExpense = %d, want 550000", rep.TotalExpense)
	}
	if rep.TrackingBalance != 5000_000 {
		t.Fatalf("TrackingBalance = %d, want 5000000", rep.TrackingBalance)
	}
	var sumPayeePct float64
	for _, p := range rep.TopPayees {
		if p.Percentage < 0 || p.Percentage > 100 {
			t.Fatalf("TopPayee %q has invalid percentage %.1f%% (must be 0..100)", p.Name, p.Percentage)
		}
		sumPayeePct += p.Percentage
	}
	if sumPayeePct > 100.1 {
		t.Fatalf("TopPayees percentage sum = %.1f%% > 100%%", sumPayeePct)
	}
	foundUncat := false
	for _, c := range rep.CategorySpending {
		if c.Name == "Uncategorized" && c.Amount == 500_000 {
			foundUncat = true
		}
		if c.Percentage < 0 || c.Percentage > 100 {
			t.Fatalf("CategorySpending %q has invalid percentage %.1f%%", c.Name, c.Percentage)
		}
	}
	if !foundUncat {
		t.Fatalf("expected Uncategorized 500000 in CategorySpending, got %+v", rep.CategorySpending)
	}
}

func TestUncategorizedCashAndTrackingToOnBudgetTransferIdentity(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "identity.huey.db"), "pass1234")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b1, err := v.CreateBudget("B1", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := v.CreateBudget("B2", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	mc1, err := v.CreateMasterCategory(b1.ID, "G1")
	if err != nil {
		t.Fatal(err)
	}
	// Cross-budget masterCategoryId must be rejected by CreateCategory.
	if _, err := v.CreateCategory(b2.ID, mc1.ID, "Illegal"); err == nil {
		t.Fatal("expected CreateCategory with foreign budget masterCategoryId to fail")
	}

	chk, err := v.CreateAccount(b1.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	trk, err := v.CreateAccount(b1.ID, "Brokerage", "InvestmentAccount", "USD", false, 5000_000)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(b1.ID, mc1.ID, "Groceries")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Transfer initiated from Tracking -> On-Budget with Category=ImmediateIncome (+1000.00 into Checking)
	trTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:          b1.ID,
		AccountID:         trk.ID,
		TransferAccountID: chk.ID,
		Date:              "2026-11-05",
		Amount:            -1000_000, // leaves Brokerage -> +1000.00 enters Checking
		CategoryID:        CatImmediateIncome,
		Cleared:           "Cleared",
	})
	if err != nil {
		t.Fatalf("Tracking->OnBudget transfer failed: %v", err)
	}
	if trTx.CategoryID != "" {
		t.Fatalf("Tracking source leg should have empty categoryId, got %q", trTx.CategoryID)
	}

	// 2. Uncategorized outflow (-200.00) on Checking + categorized outflow (-150.00)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b1.ID, AccountID: chk.ID, Date: "2026-11-10",
		Amount: -200_000, PayeeName: "Cash ATM", CategoryID: "", Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b1.ID, AccountID: chk.ID, Date: "2026-11-12",
		Amount: -150_000, PayeeName: "Store", CategoryID: cat.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}

	mv, err := v.GetBudgetMonth(b1.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	// IncomeThisMonth must see +1000.00 on the On-Budget counter-leg!
	if mv.IncomeThisMonth != 1000_000 {
		t.Fatalf("IncomeThisMonth = %d, want 1000000 (from Tracking->OnBudget transfer)", mv.IncomeThisMonth)
	}
	// OnBudgetCash = +1000 - 200 - 150 = +650. TBB = +1000 - 200 = +800. TotalAvailable = -150.
	// Identity: TBB (800) + TotalAvailable (-150) == OnBudgetCash (650)!
	if mv.OnBudgetCash != 650_000 {
		t.Fatalf("OnBudgetCash = %d, want 650000", mv.OnBudgetCash)
	}
	if got := mv.ToBeBudgeted + mv.TotalAvailable; got != mv.OnBudgetCash {
		t.Fatalf("accounting identity violated with uncategorized cash: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			mv.ToBeBudgeted, mv.TotalAvailable, got, mv.OnBudgetCash)
	}
}

func TestMultiCurrencyTransfersFXAndBaseConversion(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "multicurrency.huey.db"), "fx-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Unified", "USD", false)
	if err != nil {
		t.Fatal(err)
	}

	// 1. FX rate validation rejects invalid values and base currency override != 1.0.
	for _, bad := range []float64{0, -1.5, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := v.SetFXRate("CHF", bad); err == nil {
			t.Fatalf("expected SetFXRate(CHF, %v) to fail", bad)
		}
	}
	if err := v.SetFXRate("USD", 1.25); err == nil {
		t.Fatal("expected changing Base Currency (USD) FX rate away from 1.0 to fail")
	}

	if err := v.SetFXRate("CHF", 1.10); err != nil {
		t.Fatalf("SetFXRate CHF: %v", err)
	}
	if err := v.SetFXRate("SGD", 0.75); err != nil {
		t.Fatalf("SetFXRate SGD: %v", err)
	}

	usdAcc, err := v.CreateAccount(b.ID, "US Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	chfAcc, err := v.CreateAccount(b.ID, "UBS CHF", "Checking", "CHF", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	sgdAcc, err := v.CreateAccount(b.ID, "DBS SGD", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Living")
	if err != nil {
		t.Fatal(err)
	}
	catGroc, err := v.CreateCategory(b.ID, mc.ID, "Groceries")
	if err != nil {
		t.Fatal(err)
	}
	catCafe, err := v.CreateCategory(b.ID, mc.ID, "Coffee")
	if err != nil {
		t.Fatal(err)
	}

	// Native inflows: +1000 CHF (= 1100 USD), +1000 SGD (= 750 USD)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chfAcc.ID, Date: "2026-11-01",
		Amount: 1000_000, PayeeName: "Zurich Employer", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: sgdAcc.ID, Date: "2026-11-02",
		Amount: 1000_000, PayeeName: "SG Dividend", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}

	// Reject mismatched transferAmount sign on cross-currency transfer.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chfAcc.ID, TransferAccountID: usdAcc.ID,
		Date: "2026-11-05", Amount: -100_000, TransferAmount: -115_000,
	}); err == nil {
		t.Fatal("expected same-sign transferAmount to be rejected")
	}

	// Cross-currency transfer: -100.00 CHF -> +115.00 USD (point-in-time rate = 1.15 vs table rate 1.10 -> +5.00 USD FX spread).
	fxTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chfAcc.ID, TransferAccountID: usdAcc.ID,
		Date: "2026-11-05", Amount: -100_000, TransferAmount: 115_000, Memo: "Wise FX transfer",
	})
	if err != nil {
		t.Fatalf("cross-currency transfer failed: %v", err)
	}
	if fxTx.AccountCurrency != "CHF" || fxTx.TransferCurrency != "USD" {
		t.Fatalf("unexpected currencies on transfer: %s -> %s", fxTx.AccountCurrency, fxTx.TransferCurrency)
	}
	if math.Abs(fxTx.ExchangeRate-1.15) > 1e-6 || fxTx.TransferAmount != 115_000 {
		t.Fatalf("unexpected FX on transfer: rate=%v transferAmt=%d", fxTx.ExchangeRate, fxTx.TransferAmount)
	}

	// Verify native balances: CHF = 900.00, USD = 115.00, SGD = 1000.00
	accs, err := v.ListAccounts(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]Account)
	for _, a := range accs {
		byID[a.ID] = a
	}
	if byID[chfAcc.ID].Balance != 900_000 || byID[usdAcc.ID].Balance != 115_000 || byID[sgdAcc.ID].Balance != 1000_000 {
		t.Fatalf("unexpected native balances: chf=%d usd=%d sgd=%d",
			byID[chfAcc.ID].Balance, byID[usdAcc.ID].Balance, byID[sgdAcc.ID].Balance)
	}

	// Split transaction on CHF account with non-integer rate (1.137) to test exact split rounding reconciliation!
	if err := v.SetFXRate("CHF", 1.137); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chfAcc.ID, Date: "2026-11-10",
		Amount: -100_000, PayeeName: "Migros Split", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catGroc.ID, Amount: -33_333, Memo: "p1"},
			{CategoryID: catGroc.ID, Amount: -33_333, Memo: "p2"},
			{CategoryID: catCafe.ID, Amount: -33_334, Memo: "p3"},
		},
	}); err != nil {
		t.Fatalf("foreign-currency split failed: %v", err)
	}

	if err := v.SetCategoryBudget(b.ID, "2026-11", catGroc.ID, 200_000); err != nil {
		t.Fatal(err)
	}

	// Check frozen-FX multi-currency accounting:
	// Historical transactions (+1000 CHF @ 1.10, -100 CHF @ 1.10 -> +115 USD, +1000 SGD @ 0.75) stay frozen at 1.10/0.75;
	// new split (-100 CHF @ 1.137) freezes at 1.137 -> frozen cash = 1100 - 110 + 115 + 750 - 113.70 = 1741.30 USD.
	// Live Net Worth (OnBudgetCash) reflects live CHF=1.137 valuation: 800*1.137 + 115 + 750 = 1774.60 USD!
	mv, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if got := mv.ToBeBudgeted + mv.TotalAvailable; got != 1741_300 {
		t.Fatalf("frozen multi-currency budget sum: TBB(%d)+Avail(%d)=%d, want 1741300",
			mv.ToBeBudgeted, mv.TotalAvailable, got)
	}
	if mv.OnBudgetCash != 1774_600 {
		t.Fatalf("live OnBudgetCash = %d, want 1774600 (800 CHF @ 1.137 + 115 USD + 1000 SGD @ 0.75)", mv.OnBudgetCash)
	}

	// Edit cross-currency transfer by exchangeRate (1.20) -> counter USD leg must update to +120.00!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: fxTx.ID, BudgetID: b.ID, AccountID: chfAcc.ID, TransferAccountID: usdAcc.ID,
		Date: "2026-11-05", Amount: -100_000, ExchangeRate: 1.20, Memo: "Wise FX edited",
	}); err != nil {
		t.Fatalf("edit cross-currency transfer failed: %v", err)
	}
	usdList, err := v.ListTransactions(b.ID, usdAcc.ID, "", "", 20, 0)
	if err != nil || usdList.TotalCount != 1 {
		t.Fatalf("expected 1 counter tx on USD account, got count=%d err=%v", usdList.TotalCount, err)
	}
	if usdList.CurrencyCode != "USD" || usdList.Transactions[0].Amount != 120_000 {
		t.Fatalf("counter USD leg = %d (%s), want 120000 USD", usdList.Transactions[0].Amount, usdList.CurrencyCode)
	}

	// Switch Base Currency from USD -> CHF: FX rates re-normalize (CHF=1.0) & accounting identity still holds!
	updatedBud, err := v.SetBaseCurrency("CHF")
	if err != nil {
		t.Fatalf("SetBaseCurrency(CHF) failed: %v", err)
	}
	if updatedBud.CurrencyCode != "CHF" {
		t.Fatalf("CurrencyCode = %q, want CHF", updatedBud.CurrencyCode)
	}
	fxRates, err := v.ListFXRates()
	if err != nil {
		t.Fatal(err)
	}
	rateMap := make(map[string]float64)
	for _, r := range fxRates {
		rateMap[r.CurrencyCode] = r.RateToBase
	}
	if math.Abs(rateMap["CHF"]-1.0) > 1e-6 {
		t.Fatalf("expected CHF rate=1.0 after SetBaseCurrency(CHF), got %v", rateMap["CHF"])
	}
	if math.Abs(rateMap["USD"]-roundRate(1.0/1.137)) > 1e-5 {
		t.Fatalf("expected USD rate ~%.6f after SetBaseCurrency(CHF), got %v", 1.0/1.137, rateMap["USD"])
	}

	mvCHF, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if mvCHF.CurrencyCode != "CHF" {
		t.Fatalf("GetBudgetMonth CurrencyCode = %q, want CHF", mvCHF.CurrencyCode)
	}
	if mvCHF.ToBeBudgeted == 0 && mvCHF.TotalAvailable == 0 {
		t.Fatalf("expected non-zero CHF budget totals after SetBaseCurrency(CHF): %+v", mvCHF)
	}

	// All Accounts register returns Base Currency (CHF); single account register returns native currency (USD).
	allList, err := v.ListTransactions(b.ID, "", "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if allList.CurrencyCode != "CHF" {
		t.Fatalf("All Accounts CurrencyCode = %q, want CHF", allList.CurrencyCode)
	}
}

func TestSplitSubPayeeAndCrossCurrencyTransferLegs(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "split-fx.huey.db"), "wise-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Unified CHF", "CHF", false)
	if err != nil {
		t.Fatal(err)
	}
	// Base Currency is CHF (1.0); set 1 SGD = 0.65 CHF
	if err := v.SetFXRate("SGD", 0.65); err != nil {
		t.Fatal(err)
	}
	chfAcc, err := v.CreateAccount(b.ID, "CHF Checking", "Checking", "CHF", true, 5000_000)
	if err != nil {
		t.Fatal(err)
	}
	// Pin opening balance date to 2026-11-01 so the test is deterministic regardless of wall-clock month.
	if _, err := v.DB().Exec(`UPDATE transactions SET date = '2026-11-01' WHERE account_id = ?`, chfAcc.ID); err != nil {
		t.Fatal(err)
	}
	sgdAcc, err := v.CreateAccount(b.ID, "SGD Checking", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Banking")
	if err != nil {
		t.Fatal(err)
	}
	catFees, err := v.CreateCategory(b.ID, mc.ID, "Bank & FX Fees")
	if err != nil {
		t.Fatal(err)
	}

	// Scenario 1 (#30): Send -1,000.00 CHF from CHF Checking as a Split:
	// - Line 1 (Transfer): -990.00 CHF -> SGD Checking at FX 1.52 -> credits +1,504.80 SGD
	// - Line 2 (Broker Fee): -10.00 CHF -> Sub-Payee "Wise" -> Category "Bank & FX Fees"
	split1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  b.ID,
		AccountID: chfAcc.ID,
		Date:      "2026-11-15",
		Amount:    -1000_000,
		PayeeName: "International Wire",
		Cleared:   "Cleared",
		SubTransactions: []SubTransaction{
			{
				TransferAccountID: sgdAcc.ID,
				Amount:            -990_000,
				ExchangeRate:      1.52,
				Memo:              "FX wire principal",
			},
			{
				PayeeName:  "Wise",
				CategoryID: catFees.ID,
				Amount:     -10_000,
				Memo:       "Wise transfer fee",
			},
		},
	})
	if err != nil {
		t.Fatalf("Scenario 1 split transfer failed: %v", err)
	}
	if len(split1.SubTransactions) != 2 || split1.SubTransactions[0].TransferAmount != 1504_800 {
		t.Fatalf("expected transfer leg +1504800 SGD, got %+v", split1.SubTransactions)
	}

	// Verify SGD Checking received +1,504.80 SGD AND hydrated TransferAmount == -990_000 (from linked sub_transaction)
	sgdList, err := v.ListTransactions(b.ID, sgdAcc.ID, "", "", 20, 0)
	if err != nil || sgdList.TotalCount != 1 || sgdList.Transactions[0].Amount != 1504_800 {
		t.Fatalf("expected +1504800 SGD counter-tx, got count=%d txs=%+v err=%v", sgdList.TotalCount, sgdList.Transactions, err)
	}
	counterTx := sgdList.Transactions[0]
	if counterTx.TransferAmount != -990_000 {
		t.Fatalf("counter-tx TransferAmount = %d, want -990000 (linked sub_transaction amount)", counterTx.TransferAmount)
	}

	// Regression (#34): editing metadata on split-spawned counter-tx C must NOT create phantom rows or corrupt CHF balance;
	// editing amount/accounts/FX on C must be rejected cleanly.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID:                counterTx.ID,
		BudgetID:          b.ID,
		AccountID:         counterTx.AccountID,
		TransferAccountID: counterTx.TransferAccountID,
		Date:              counterTx.Date,
		Amount:            counterTx.Amount,
		ExchangeRate:      counterTx.ExchangeRate,
		TransferAmount:    counterTx.TransferAmount,
		Memo:              "Verified receipt in SGD",
		Cleared:           "Cleared",
	}); err != nil {
		t.Fatalf("metadata-only edit on split counter-tx should succeed: %v", err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID:                counterTx.ID,
		BudgetID:          b.ID,
		AccountID:         counterTx.AccountID,
		TransferAccountID: counterTx.TransferAccountID,
		Date:              counterTx.Date,
		Amount:            1600_000, // illegal amount change on counter-leg
		Cleared:           "Cleared",
	}); err == nil {
		t.Fatal("expected amount change on split-spawned counter-tx to be rejected")
	}
	chfListCheck, err := v.ListTransactions(b.ID, chfAcc.ID, "", "", 20, 0)
	if err != nil || chfListCheck.TotalCount != 2 { // Starting Balance + split1 ONLY (no phantom row!)
		t.Fatalf("CHF Checking tx count = %d (want 2; phantom row check failed), err=%v", chfListCheck.TotalCount, err)
	}

	// Search by sub-payee "Wise" must find the split transaction and hydrate sub-payee/transfer fields!
	wiseRes, err := v.ListTransactions(b.ID, "", "Wise", "", 20, 0)
	if err != nil || wiseRes.TotalCount != 1 || len(wiseRes.Transactions[0].SubTransactions) != 2 {
		t.Fatalf("search by sub-payee 'Wise' failed: count=%d err=%v", wiseRes.TotalCount, err)
	}
	if wiseRes.Transactions[0].SubTransactions[1].PayeeName != "Wise" || wiseRes.Transactions[0].SubTransactions[0].TransferCurrency != "SGD" {
		t.Fatalf("hydrated sub-transactions missing metadata: %+v", wiseRes.Transactions[0].SubTransactions)
	}

	// Verify GetBudgetMonth exact accounting identity & fee tracking:
	// Bank & FX Fees Activity = -10.00 CHF; TBB + TotalAvailable == OnBudgetCash to the exact milliunit!
	mv, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if mv.Groups[0].Categories[0].Activity != -10_000 {
		t.Fatalf("Bank & FX Fees activity = %d, want -10000", mv.Groups[0].Categories[0].Activity)
	}
	if got := mv.ToBeBudgeted + mv.TotalAvailable; got != mv.OnBudgetCash {
		t.Fatalf("accounting identity violated after split cross-currency transfer: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			mv.ToBeBudgeted, mv.TotalAvailable, got, mv.OnBudgetCash)
	}

	// Verify GetReport attributes ONLY the -10.00 CHF Wise fee (NOT the -990 CHF transfer!) to expense & Wise payee!
	rep, err := v.GetReport(b.ID, "2026-11", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalExpense != 10_000 {
		t.Fatalf("Report TotalExpense = %d, want 10000 (transfer principal must not count as expense)", rep.TotalExpense)
	}
	if len(rep.TopPayees) != 1 || rep.TopPayees[0].Name != "Wise" || rep.TopPayees[0].Amount != 10_000 {
		t.Fatalf("Report TopPayees = %+v, want [Wise: 10000]", rep.TopPayees)
	}

	// Scenario 2 (#31): Mixed-sign split on destination account (+1,500 SGD net = +1,520 SGD from CHF + -20 SGD broker fee)
	split2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  b.ID,
		AccountID: sgdAcc.ID,
		Date:      "2026-11-18",
		Amount:    1500_000,
		PayeeName: "Incoming FX Wire",
		Cleared:   "Cleared",
		SubTransactions: []SubTransaction{
			{
				TransferAccountID: chfAcc.ID,
				Amount:            1520_000,  // inflow into SGD
				TransferAmount:    -1000_000, // outflow from CHF (exact opposite sign)
				Memo:              "Principal from CHF",
			},
			{
				PayeeName:  "Wise",
				CategoryID: catFees.ID,
				Amount:     -20_000, // fee deducted on destination SGD side
				Memo:       "Destination fee",
			},
		},
	})
	if err != nil {
		t.Fatalf("Scenario 2 mixed-sign split transfer failed: %v", err)
	}
	if split2.SubTransactions[0].TransferAmount != -1000_000 {
		t.Fatalf("expected CHF counter-leg -1000000, got %+v", split2.SubTransactions[0])
	}

	// Verify exact accounting identity still holds across BOTH split FX transfers!
	mv2, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if got := mv2.ToBeBudgeted + mv2.TotalAvailable; got != mv2.OnBudgetCash {
		t.Fatalf("accounting identity violated after mixed-sign split FX transfer: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			mv2.ToBeBudgeted, mv2.TotalAvailable, got, mv2.OnBudgetCash)
	}

	// Deleting split1 must also delete its paired counter-transaction in SGD Checking!
	if err := v.DeleteTransaction(b.ID, split1.ID); err != nil {
		t.Fatalf("DeleteTransaction(split1) failed: %v", err)
	}
	sgdAfterDel, err := v.ListTransactions(b.ID, sgdAcc.ID, "", "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if sgdAfterDel.TotalCount != 1 || sgdAfterDel.Transactions[0].ID != split2.ID {
		t.Fatalf("expected split1 counter-tx to be deleted from SGD Checking, got %+v", sgdAfterDel.Transactions)
	}
}

func TestMergeCategoriesAndUpdateMasterCategory(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "merge.huey.db"), "merge-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b1, err := v.CreateBudget("Main", "CHF", false)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := v.CreateBudget("Other", "CHF", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(b1.ID, "Checking", "Checking", "CHF", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b1.ID, AccountID: acc.ID, Date: "2026-10-01",
		Amount: 5000_000, PayeeName: "Opening Income", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	mc1, err := v.CreateMasterCategory(b1.ID, "Food & Drink")
	if err != nil {
		t.Fatal(err)
	}
	mcOther, err := v.CreateMasterCategory(b2.ID, "Other Group")
	if err != nil {
		t.Fatal(err)
	}
	catSrc, err := v.CreateCategory(b1.ID, mc1.ID, "Coffee Shops")
	if err != nil {
		t.Fatal(err)
	}
	catDst, err := v.CreateCategory(b1.ID, mc1.ID, "Dining Out")
	if err != nil {
		t.Fatal(err)
	}
	catForeign, err := v.CreateCategory(b2.ID, mcOther.ID, "Foreign Cat")
	if err != nil {
		t.Fatal(err)
	}

	// 1. UpdateMasterCategory validation & rename/hide
	if err := v.UpdateMasterCategory(b1.ID, mc1.ID, "   ", false); err == nil {
		t.Fatal("expected blank master category name to fail")
	}
	if err := v.UpdateMasterCategory(b1.ID, mcOther.ID, "Cross Budget", false); err == nil {
		t.Fatal("expected cross-budget UpdateMasterCategory to fail")
	}
	if err := v.UpdateMasterCategory(b1.ID, mc1.ID, "Everyday Dining", true); err != nil {
		t.Fatalf("UpdateMasterCategory failed: %v", err)
	}
	groups, err := v.ListCategoryGroups(b1.ID)
	if err != nil || len(groups) != 1 || groups[0].Name != "Everyday Dining" || !groups[0].Hidden {
		t.Fatalf("unexpected groups after UpdateMasterCategory: %+v err=%v", groups, err)
	}
	if err := v.UpdateMasterCategory(b1.ID, mc1.ID, "Everyday Dining", false); err != nil {
		t.Fatal(err)
	}

	// 2. Populate transactions, split sub-transaction, scheduled transaction, payee auto-fill, and monthly_budgets
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b1.ID, AccountID: acc.ID, Date: "2026-10-05",
		Amount: -120_000, PayeeName: "Cafe Boréal", CategoryID: catSrc.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b1.ID, AccountID: acc.ID, Date: "2026-10-08",
		Amount: -200_000, PayeeName: "Brasserie", CategoryID: catDst.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b1.ID, AccountID: acc.ID, Date: "2026-10-12",
		Amount: -100_000, PayeeName: "Coop Split", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catSrc.ID, Amount: -40_000, Memo: "beans"},
			{CategoryID: catDst.ID, Amount: -60_000, Memo: "lunch"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sched, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: b1.ID, AccountID: acc.ID, Date: "2026-11-01", Frequency: "Monthly",
		Amount: -50_000, PayeeName: "Coffee Sub", CategoryID: catSrc.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Set payee auto_fill_category_id -> catSrc
	if _, err := v.DB().Exec(`UPDATE payees SET auto_fill_category_id = ? WHERE budget_id = ? AND name = 'Cafe Boréal'`, catSrc.ID, b1.ID); err != nil {
		t.Fatal(err)
	}
	// Month 1 (2026-10): both src (100, Confined) & dst (250, "") -> merged should be 350, Confined
	if err := v.SetCategoryBudget(b1.ID, "2026-10", catSrc.ID, 100_000); err != nil {
		t.Fatal(err)
	}
	if err := v.SetOverspendingHandling(b1.ID, "2026-10", catSrc.ID, "Confined"); err != nil {
		t.Fatal(err)
	}
	if err := v.SetCategoryBudget(b1.ID, "2026-10", catDst.ID, 250_000); err != nil {
		t.Fatal(err)
	}
	// Month 2 (2026-11): only src (75) -> merged should become dst (75)
	if err := v.SetCategoryBudget(b1.ID, "2026-11", catSrc.ID, 75_000); err != nil {
		t.Fatal(err)
	}

	// 3. Reject invalid merges
	if err := v.MergeCategories(b1.ID, catSrc.ID, catSrc.ID); err == nil {
		t.Fatal("expected self-merge to fail")
	}
	if err := v.MergeCategories(b1.ID, catSrc.ID, catForeign.ID); err == nil {
		t.Fatal("expected cross-budget merge to fail")
	}

	// Capture exact pre-merge Nov 2026 TBB and combined Available to prove MergeCategories leaves them invariant!
	m2Before, err := v.GetBudgetMonth(b1.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}

	// 4. Perform atomic merge: catSrc -> catDst
	if err := v.MergeCategories(b1.ID, catSrc.ID, catDst.ID); err != nil {
		t.Fatalf("MergeCategories failed: %v", err)
	}

	// Verify zero orphan references to catSrc across all tables!
	for _, check := range []struct {
		name string
		sql  string
	}{
		{"categories", `SELECT COUNT(*) FROM categories WHERE id = ?`},
		{"monthly_budgets", `SELECT COUNT(*) FROM monthly_budgets WHERE category_id = ?`},
		{"transactions", `SELECT COUNT(*) FROM transactions WHERE category_id = ?`},
		{"sub_transactions", `SELECT COUNT(*) FROM sub_transactions WHERE category_id = ?`},
		{"scheduled_transactions", `SELECT COUNT(*) FROM scheduled_transactions WHERE category_id = ?`},
		{"payees", `SELECT COUNT(*) FROM payees WHERE auto_fill_category_id = ?`},
	} {
		var cnt int
		if err := v.DB().QueryRow(check.sql, catSrc.ID).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("MergeCategories left %d orphan rows referencing source category in %s", cnt, check.name)
		}
	}

	// Verify scheduled transaction reassigned to catDst
	schedList, err := v.ListScheduledTransactions(b1.ID, "")
	if err != nil || len(schedList) != 1 || schedList[0].ID != sched.ID || schedList[0].CategoryID != catDst.ID {
		t.Fatalf("scheduled tx not reassigned to target: %+v err=%v", schedList, err)
	}

	// Verify Month 1 & Month 2 budget totals, Confined preservation, and exact TBB accounting identity!
	m1, err := v.GetBudgetMonth(b1.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(m1.Groups) != 1 || len(m1.Groups[0].Categories) != 1 {
		t.Fatalf("expected 1 merged category remaining, got %+v", m1.Groups)
	}
	row1 := m1.Groups[0].Categories[0]
	if row1.CategoryID != catDst.ID || row1.Budgeted != 350_000 || row1.Activity != -420_000 || row1.Available != -70_000 || row1.OverspendingHandling != "Confined" {
		t.Fatalf("Oct merged row = %+v, want budgeted=350000 activity=-420000 avail=-70000 handling=Confined", row1)
	}
	if got := m1.ToBeBudgeted + m1.TotalAvailable; got != m1.OnBudgetCash {
		t.Fatalf("Oct accounting identity failed after merge: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			m1.ToBeBudgeted, m1.TotalAvailable, got, m1.OnBudgetCash)
	}

	m2, err := v.GetBudgetMonth(b1.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	row2 := m2.Groups[0].Categories[0]
	// MergeCategories preserves exact Nov TBB and combined Available (Oct catDst had -10 non-Confined
	// overspending + catSrc had -60 Confined -> +10 adjustment in Nov preserves TBB=4565 and Avail=15!).
	if m2.ToBeBudgeted != m2Before.ToBeBudgeted {
		t.Fatalf("Nov TBB drifted after MergeCategories: got %d, want %d", m2.ToBeBudgeted, m2Before.ToBeBudgeted)
	}
	if m2.TotalAvailable != m2Before.TotalAvailable {
		t.Fatalf("Nov TotalAvailable drifted after MergeCategories: got %d, want %d", m2.TotalAvailable, m2Before.TotalAvailable)
	}
	if row2.Budgeted != 85_000 || row2.Available != 15_000 {
		t.Fatalf("Nov merged row = %+v, want budgeted=85000 avail=15000", row2)
	}
	if got := m2.ToBeBudgeted + m2.TotalAvailable; got != m2.OnBudgetCash {
		t.Fatalf("Nov accounting identity failed after merge: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			m2.ToBeBudgeted, m2.TotalAvailable, got, m2.OnBudgetCash)
	}
}
