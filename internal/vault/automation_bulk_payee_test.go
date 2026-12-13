package vault

import (
	"encoding/base64"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func strPtr(s string) *string { return &s }

func TestBulkUpdateAndDeleteTransactions(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "bulk.huey.db"), "bulk-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Bulk", "USD", false)
	accChk, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	accSav, _ := v.CreateAccount(bud.ID, "Savings", "Savings", "USD", true, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Living")
	catFood, _ := v.CreateCategory(bud.ID, mc.ID, "Food")
	catFun, _ := v.CreateCategory(bud.ID, mc.ID, "Fun")

	tx1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-01", Amount: -15_000,
		PayeeName: "Cafe A", CategoryID: catFood.ID, Memo: "coffee", Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatalf("tx1: %v", err)
	}
	tx2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-02", Amount: -30_000,
		PayeeName: "Cafe B", CategoryID: catFood.ID, Memo: "lunch", Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatalf("tx2: %v", err)
	}
	txTransfer, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, TransferAccountID: accSav.ID, Date: "2026-04-03", Amount: -100_000,
		Memo: "move", Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatalf("txTransfer: %v", err)
	}
	txSplit, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-04", Amount: -40_000,
		PayeeName: "Target", CategoryID: CatSplit, Memo: "split", Cleared: "Uncleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catFood.ID, Amount: -25_000},
			{CategoryID: catFun.ID, Amount: -15_000},
		},
	})
	if err != nil {
		t.Fatalf("txSplit: %v", err)
	}

	// Bulk update all 4: cleared=Cleared, category=catFun, payee=Merged Cafe, memo=batch
	n, err := v.BulkUpdateTransactions(bud.ID, []string{tx1.ID, tx2.ID, txTransfer.ID, txSplit.ID}, BulkTransactionPatch{
		Cleared:    strPtr("Cleared"),
		CategoryID: strPtr(catFun.ID),
		PayeeName:  strPtr("Merged Cafe"),
		Memo:       strPtr("batch"),
	})
	if err != nil {
		t.Fatalf("BulkUpdateTransactions: %v", err)
	}
	if n != 4 {
		t.Fatalf("updated=%d, want 4", n)
	}

	got1, _ := v.GetTransaction(bud.ID, tx1.ID)
	if got1.Cleared != "Cleared" || got1.CategoryID != catFun.ID || got1.PayeeName != "Merged Cafe" || got1.Memo != "batch" {
		t.Fatalf("tx1 after bulk update: %+v", got1)
	}
	gotTransfer, _ := v.GetTransaction(bud.ID, txTransfer.ID)
	if gotTransfer.Cleared != "Cleared" || gotTransfer.Memo != "batch" || gotTransfer.CategoryID != "" || !strings.HasPrefix(gotTransfer.PayeeName, "Transfer : ") {
		t.Fatalf("transfer should skip category/payee update: %+v", gotTransfer)
	}
	gotSplit, _ := v.GetTransaction(bud.ID, txSplit.ID)
	if gotSplit.Cleared != "Cleared" || gotSplit.CategoryID != CatSplit || gotSplit.PayeeName != "Merged Cafe" {
		t.Fatalf("split should preserve CatSplit: %+v", gotSplit)
	}

	// Clear category via pointer to ""
	if _, err := v.BulkUpdateTransactions(bud.ID, []string{tx2.ID}, BulkTransactionPatch{CategoryID: strPtr("")}); err != nil {
		t.Fatalf("clear category: %v", err)
	}
	got2, _ := v.GetTransaction(bud.ID, tx2.ID)
	if got2.CategoryID != "" {
		t.Fatalf("expected cleared category on tx2, got %q", got2.CategoryID)
	}

	// Bulk delete tx1, txTransfer (and its peer), and txSplit
	delCount, err := v.BulkDeleteTransactions(bud.ID, []string{tx1.ID, txTransfer.ID, txTransfer.TransferTxID, txSplit.ID})
	if err != nil {
		t.Fatalf("BulkDeleteTransactions: %v", err)
	}
	if delCount != 3 {
		// txTransfer deletes its own TransferTxID peer, so 3 primary deletions occur
		t.Fatalf("delCount=%d, want 3", delCount)
	}
	remaining, err := v.ListTransactions(bud.ID, "", "", "", 50, 0)
	if err != nil {
		t.Fatalf("ListTransactions: %v", err)
	}
	if remaining.TotalCount != 1 || remaining.Transactions[0].ID != tx2.ID {
		t.Fatalf("expected only tx2 remaining, got %d", remaining.TotalCount)
	}

	// Off<->On transfer moved onto an On-Budget account becomes On<->On same-scope:
	// category_id must be cleared on both legs and ToBeBudgeted + TotalAvailable == OnBudgetCash must hold.
	accOff, err := v.CreateAccount(bud.ID, "Brokerage", "Investment", "USD", false, 0)
	if err != nil {
		t.Fatalf("CreateAccount off-budget: %v", err)
	}
	xferOnOff, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-10",
		Amount: -250_000, TransferAccountID: accOff.ID, CategoryID: catFood.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction On<->Off transfer: %v", err)
	}
	// Move the off-budget counter-leg into accSav (On-Budget): now accChk <-> accSav (On<->On).
	if n, err := v.BulkUpdateTransactions(bud.ID, []string{xferOnOff.TransferTxID}, BulkTransactionPatch{AccountID: &accSav.ID}); err != nil || n != 1 {
		t.Fatalf("BulkUpdateTransactions move off-leg to on-budget: n=%d err=%v", n, err)
	}
	gotOnLeg, err := v.GetTransaction(bud.ID, xferOnOff.ID)
	if err != nil {
		t.Fatalf("GetTransaction on-leg: %v", err)
	}
	gotMovedLeg, err := v.GetTransaction(bud.ID, xferOnOff.TransferTxID)
	if err != nil {
		t.Fatalf("GetTransaction moved-leg: %v", err)
	}
	if gotOnLeg.CategoryID != "" || gotMovedLeg.CategoryID != "" {
		t.Fatalf("expected On<->On transfer categories cleared, got onLeg=%q movedLeg=%q", gotOnLeg.CategoryID, gotMovedLeg.CategoryID)
	}
	bm, err := v.GetBudgetMonth(bud.ID, "2026-04")
	if err != nil {
		t.Fatalf("GetBudgetMonth: %v", err)
	}
	accs, err := v.ListAccounts(bud.ID)
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	var onBudgetCash int64
	for _, a := range accs {
		if a.OnBudget {
			onBudgetCash += a.Balance
		}
	}
	if bm.ToBeBudgeted+bm.TotalAvailable != onBudgetCash {
		t.Fatalf("accounting identity violated: TBB(%d) + TotalAvailable(%d) != OnBudgetCash(%d)",
			bm.ToBeBudgeted, bm.TotalAvailable, onBudgetCash)
	}
}

func TestPayeeManagement(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "payees.huey.db"), "payee-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Payees", "USD", false)
	accChk, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	accSav, _ := v.CreateAccount(bud.ID, "Savings", "Savings", "USD", true, 0)

	t1, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-01-10", Amount: -10_000, PayeeName: "7-11 Orchard"})
	t2, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-02-15", Amount: -12_000, PayeeName: "SEVEN ELEVENT"})
	t3, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-03-01", Amount: -8_000, PayeeName: "7/11"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, TransferAccountID: accSav.ID, Date: "2026-03-05", Amount: -50_000})

	stats, err := v.ListPayeesWithStats(bud.ID)
	if err != nil {
		t.Fatalf("ListPayeesWithStats: %v", err)
	}
	byName := make(map[string]PayeeStats)
	for _, s := range stats {
		byName[s.Name] = s
	}
	if byName["7/11"].TxCount != 1 || byName["7/11"].LastDate != "2026-03-01" || byName["7/11"].IsTransfer {
		t.Fatalf("unexpected 7/11 stats: %+v", byName["7/11"])
	}
	if !byName["Transfer : Savings"].IsTransfer {
		t.Fatalf("expected Transfer : Savings to be marked isTransfer")
	}

	// Reject renaming transfer payee, empty rename, and case-insensitive reserved Transfer namespace
	if err := v.RenamePayee(bud.ID, byName["Transfer : Savings"].ID, "Hacked"); err == nil {
		t.Fatalf("expected error renaming transfer payee")
	}
	if err := v.RenamePayee(bud.ID, t3.PayeeID, "   "); err == nil {
		t.Fatalf("expected error renaming to empty")
	}
	if err := v.RenamePayee(bud.ID, t3.PayeeID, "transfer : Savings"); err == nil {
		t.Fatalf("expected error renaming into case-insensitive Transfer namespace")
	}
	if _, err := v.BulkUpdateTransactions(bud.ID, []string{t3.ID}, BulkTransactionPatch{PayeeName: strPtr("transfer : Checking")}); err == nil {
		t.Fatalf("expected error bulk-updating payee into reserved Transfer namespace")
	}

	// Rename 7/11 -> 7-Eleven
	if err := v.RenamePayee(bud.ID, t3.PayeeID, "7-Eleven"); err != nil {
		t.Fatalf("RenamePayee: %v", err)
	}

	// Reject self-merge and transfer merge
	if _, err := v.MergePayees(bud.ID, []string{t3.PayeeID}, t3.PayeeID); err == nil {
		t.Fatalf("expected error on self-merge")
	}
	if _, err := v.MergePayees(bud.ID, []string{byName["Transfer : Savings"].ID}, t3.PayeeID); err == nil {
		t.Fatalf("expected error merging transfer payee")
	}

	// Merge t1 + t2 payees into t3 ("7-Eleven")
	reassigned, err := v.MergePayees(bud.ID, []string{t1.PayeeID, t2.PayeeID}, t3.PayeeID)
	if err != nil {
		t.Fatalf("MergePayees: %v", err)
	}
	if reassigned != 2 {
		t.Fatalf("reassigned=%d, want 2", reassigned)
	}

	stats2, _ := v.ListPayeesWithStats(bud.ID)
	found711 := false
	for _, s := range stats2 {
		if s.ID == t1.PayeeID || s.ID == t2.PayeeID {
			t.Fatalf("merged source payee still exists: %+v", s)
		}
		if s.ID == t3.PayeeID {
			found711 = true
			if s.Name != "7-Eleven" || s.TxCount != 3 || s.LastDate != "2026-03-01" {
				t.Fatalf("unexpected merged payee stats: %+v", s)
			}
		}
	}
	if !found711 {
		t.Fatalf("target payee missing after merge")
	}

	// DeleteUnusedPayee: reject in-use, succeed once transactions are deleted
	if err := v.DeleteUnusedPayee(bud.ID, t3.PayeeID); err == nil {
		t.Fatalf("expected error deleting in-use payee")
	}
	// Create a tx then delete it so payee has 0 tx
	tUnused, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-03-10", Amount: -5_000, PayeeName: "Ghost Vendor"})
	if err := v.DeleteTransaction(bud.ID, tUnused.ID); err != nil {
		t.Fatalf("DeleteTransaction: %v", err)
	}
	if err := v.DeleteUnusedPayee(bud.ID, tUnused.PayeeID); err != nil {
		t.Fatalf("DeleteUnusedPayee: %v", err)
	}
}

func TestAutomationHooksAndLoopPrevention(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "hooks.huey.db"), "hooks-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Hooks", "SGD", false)
	accCiti, _ := v.CreateAccount(bud.ID, "Citi Rewards", "CreditCard", "SGD", true, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Lifestyle")
	catShop, _ := v.CreateCategory(bud.ID, mc.ID, "Shopping")
	catConv, _ := v.CreateCategory(bud.ID, mc.ID, "Convenience")

	// Hook 1: Regex payee normalizer for 7/11 variants
	script711 := `
def handle(tx):
    if re_match(r"(?i)(7-11|SEVEN ELEVENT|7\s*-\s*11)", tx["payee"]):
        return {"payee": "7/11", "category": "Convenience"}
    return None
`
	h1, err := v.SaveAutomationHook(bud.ID, "", "7/11 Normalizer", EventTransactionAdded, script711, true, 10)
	if err != nil {
		t.Fatalf("SaveAutomationHook h1: %v", err)
	}

	// Hook 2: Shopee + Citi Rewards -> Shopping + memo
	scriptShopee := `
def handle(tx):
    if re_search(r"(?i)shopee", tx["payee"]) and tx["account"] == "Citi Rewards":
        return {"category": "Shopping", "memo": "auto-shopee"}
    return None
`
	h2, err := v.SaveAutomationHook(bud.ID, "", "Shopee Auto-Cat", EventTransactionAdded, scriptShopee, true, 20)
	if err != nil {
		t.Fatalf("SaveAutomationHook h2: %v", err)
	}

	// TestAutomationHook dry-run
	testRes, err := v.TestAutomationHook(bud.ID, script711, AutomationTxEvent{
		Payee: "POS SEVEN ELEVENT SG", Account: "Citi Rewards", Amount: -4.50,
	})
	if err != nil || testRes.Error != "" || !testRes.Matched {
		t.Fatalf("TestAutomationHook failed: res=%+v err=%v", testRes, err)
	}
	if testRes.After.Payee != "7/11" || testRes.ResolvedCatID != catConv.ID {
		t.Fatalf("TestAutomationHook unexpected output: %+v", testRes)
	}

	// Live firing on SaveTransaction (on_transaction_added)
	saved711, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accCiti.ID, Date: "2026-04-10", Amount: -6_500,
		PayeeName: "NETS 7 - 11 ORCHARD", Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction 7-11: %v", err)
	}
	if saved711.PayeeName != "7/11" || saved711.CategoryID != catConv.ID {
		t.Fatalf("expected 7/11 hook to fire, got payee=%q cat=%q", saved711.PayeeName, saved711.CategoryID)
	}

	savedShopee, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accCiti.ID, Date: "2026-04-11", Amount: -42_000,
		PayeeName: "SHOPEE SINGAPORE PTE", Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction shopee: %v", err)
	}
	if savedShopee.CategoryID != catShop.ID || savedShopee.Memo != "auto-shopee" {
		t.Fatalf("expected Shopee hook to fire, got cat=%q memo=%q", savedShopee.CategoryID, savedShopee.Memo)
	}

	// Toggle off h2 and verify it stops firing
	if err := v.ToggleAutomationHook(bud.ID, h2.ID, false); err != nil {
		t.Fatalf("ToggleAutomationHook: %v", err)
	}
	savedShopee2, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accCiti.ID, Date: "2026-04-12", Amount: -15_000,
		PayeeName: "SHOPEE SINGAPORE PTE", Cleared: "Uncleared",
	})
	if savedShopee2.CategoryID != "" || savedShopee2.Memo != "" {
		t.Fatalf("disabled hook should not fire: %+v", savedShopee2)
	}

	// Infinite loop prevention:
	// 1. Hook on_transaction_updated appends "|upd" to memo — must NOT fire when on_transaction_added mutates a tx!
	scriptUpd := `
def handle(tx):
    return {"memo": tx["memo"] + "|upd"}
`
	hUpd, err := v.SaveAutomationHook(bud.ID, "", "Update Marker", EventTransactionUpdated, scriptUpd, true, 10)
	if err != nil {
		t.Fatalf("SaveAutomationHook hUpd: %v", err)
	}
	// Create a 7-11 tx -> h1 mutates payee & category; hUpd must NOT cascade!
	noCascade, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accCiti.ID, Date: "2026-04-13", Amount: -3_000,
		PayeeName: "7-11 BUGIS", Memo: "orig",
	})
	if noCascade.PayeeName != "7/11" || noCascade.Memo != "orig" {
		t.Fatalf("hook mutation must NOT re-emit on_transaction_updated: payee=%q memo=%q", noCascade.PayeeName, noCascade.Memo)
	}

	// 2. Explicit user update fires on_transaction_updated exactly ONCE (not infinitely)
	updatedTx, err := v.SaveTransaction(SaveTransactionRequest{
		ID: noCascade.ID, BudgetID: bud.ID, AccountID: accCiti.ID, Date: "2026-04-13", Amount: -3_000,
		PayeeName: noCascade.PayeeName, CategoryID: noCascade.CategoryID, Memo: "edited",
	})
	if err != nil {
		t.Fatalf("SaveTransaction update: %v", err)
	}
	if updatedTx.Memo != "edited|upd" {
		t.Fatalf("expected on_transaction_updated to fire once, got memo=%q", updatedTx.Memo)
	}

	// 3. Infinite Starlark loop hits step limit cleanly without hanging
	infScript := `
def handle(tx):
    while True:
        pass
    return {"memo": "never"}
`
	infRes, err := v.TestAutomationHook(bud.ID, infScript, AutomationTxEvent{Payee: "Test"})
	if err != nil {
		t.Fatalf("TestAutomationHook should return error inside result, got err=%v", err)
	}
	if infRes.Error == "" {
		t.Fatalf("expected step-limit or timeout error for infinite loop script")
	}

	// 4. Imported transactions also trigger on_transaction_added
	csvParser := `
def parse(content, meta):
    return [{"date": "2026-04-14", "amount": -5.50, "payee": "SEVEN ELEVENT", "memo": "imp"}]
`
	p, err := v.SaveImportParser(bud.ID, "", "MiniCSV", "", accCiti.ID, "csv", csvParser)
	if err != nil {
		t.Fatalf("SaveImportParser: %v", err)
	}
	impRes, err := v.ExecuteImportParser(bud.ID, p.ID, accCiti.ID, "a.csv", base64.StdEncoding.EncodeToString([]byte("x")), true)
	if err != nil || impRes.ImportedCount != 1 {
		t.Fatalf("ExecuteImportParser: res=%+v err=%v", impRes, err)
	}
	if impRes.Transactions[0].PayeeName != "7/11" || impRes.Transactions[0].CategoryID != catConv.ID {
		t.Fatalf("expected on_transaction_added hook on imported tx, got %+v", impRes.Transactions[0])
	}

	// 5. on_transaction_imported fires ONLY on statement imports, NEVER on manual SaveTransaction (add or update)
	impOnlyScript := `
def handle(tx):
    if tx.get("event") != "on_transaction_imported":
        return None
    if re_search("(?i)imp-only-merchant", tx["payee"]):
        return {"payee": "Normalized Imported Merchant"}
    return None
`
	hImp, err := v.SaveAutomationHook(bud.ID, "", "Import-Only Normalizer", EventTransactionImported, impOnlyScript, true, 5)
	if err != nil {
		t.Fatalf("SaveAutomationHook(on_transaction_imported): %v", err)
	}
	manualTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  bud.ID,
		AccountID: accCiti.ID,
		Date:      "2026-04-15",
		Amount:    -9_000,
		PayeeName: "IMP-ONLY-MERCHANT",
		Memo:      "manual entry",
		Cleared:   "Cleared",
	})
	if err != nil {
		t.Fatalf("manual SaveTransaction: %v", err)
	}
	if manualTx.PayeeName != "IMP-ONLY-MERCHANT" {
		t.Fatalf("on_transaction_imported MUST NOT fire on manual add, got payee=%q", manualTx.PayeeName)
	}
	manualUpdated, err := v.SaveTransaction(SaveTransactionRequest{
		ID:        manualTx.ID,
		BudgetID:  bud.ID,
		AccountID: accCiti.ID,
		Date:      "2026-04-15",
		Amount:    -9_000,
		PayeeName: "IMP-ONLY-MERCHANT",
		Memo:      "manual edit",
		Cleared:   "Cleared",
	})
	if err != nil {
		t.Fatalf("manual SaveTransaction update: %v", err)
	}
	if manualUpdated.PayeeName != "IMP-ONLY-MERCHANT" {
		t.Fatalf("on_transaction_imported MUST NOT fire on manual update, got payee=%q", manualUpdated.PayeeName)
	}
	impOnlyParser := `
def parse(content, meta):
    return [{"date": "2026-04-16", "amount": -12.00, "payee": "IMP-ONLY-MERCHANT", "memo": "from bank csv"}]
`
	pImp, err := v.SaveImportParser(bud.ID, "", "ImpOnlyCSV", "", accCiti.ID, "csv", impOnlyParser)
	if err != nil {
		t.Fatalf("SaveImportParser(impOnly): %v", err)
	}
	impOnlyRes, err := v.ExecuteImportParser(bud.ID, pImp.ID, accCiti.ID, "b.csv", base64.StdEncoding.EncodeToString([]byte("x")), true)
	if err != nil || impOnlyRes.ImportedCount != 1 {
		t.Fatalf("ExecuteImportParser(impOnly): res=%+v err=%v", impOnlyRes, err)
	}
	if impOnlyRes.Transactions[0].PayeeName != "Normalized Imported Merchant" {
		t.Fatalf("expected on_transaction_imported hook to normalize imported tx, got %q", impOnlyRes.Transactions[0].PayeeName)
	}
	if err := v.DeleteAutomationHook(bud.ID, hImp.ID); err != nil {
		t.Fatalf("DeleteAutomationHook(hImp): %v", err)
	}

	// NaN/Inf sample amount rejected cleanly
	if _, err := v.TestAutomationHook(bud.ID, script711, AutomationTxEvent{Payee: "7-11", Amount: math.NaN()}); err == nil {
		t.Fatalf("expected error for NaN sample amount")
	}

	// Clean up & verify List/Delete
	if err := v.DeleteAutomationHook(bud.ID, hUpd.ID); err != nil {
		t.Fatalf("DeleteAutomationHook: %v", err)
	}
	hooks, err := v.ListAutomationHooks(bud.ID)
	if err != nil || len(hooks) != 2 || hooks[0].ID != h1.ID {
		t.Fatalf("ListAutomationHooks: len=%d err=%v", len(hooks), err)
	}
}

func TestListPayeesWithStatsScaleAndQueryPlan(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "payees-scale.huey.db"), "scale-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Scale", "USD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)

	// Bulk-insert 3,000 payees and 30,000 transactions inside a single SQL transaction.
	const numPayees = 3000
	const numTx = 30000
	tx, err := v.db.Begin()
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	pStmt, err := tx.Prepare(`INSERT INTO payees (id, budget_id, name, target_account_id, auto_fill_category_id) VALUES (?, ?, ?, '', '')`)
	if err != nil {
		t.Fatalf("prepare payee: %v", err)
	}
	for i := 0; i < numPayees; i++ {
		if _, err := pStmt.Exec(fmt.Sprintf("p-%04d", i), bud.ID, fmt.Sprintf("Merchant %04d", i)); err != nil {
			t.Fatalf("insert payee %d: %v", i, err)
		}
	}
	pStmt.Close()

	tStmt, err := tx.Prepare(`
		INSERT INTO transactions (
			id, budget_id, account_id, date, amount_int, amount_scale,
			quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo, cleared, flag,
			transfer_account_id, transfer_transaction_id, exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id
		) VALUES (?, ?, ?, ?, '-1000', 2, '-1000', 2, '1000000', 6, '-1000', 2, ?, '', '', 'Cleared', '', '', '', '1', 0, '1', 0, '')
	`)
	if err != nil {
		t.Fatalf("prepare tx: %v", err)
	}
	for i := 0; i < numTx; i++ {
		pid := fmt.Sprintf("p-%04d", i%numPayees)
		date := fmt.Sprintf("2026-%02d-%02d", (i%12)+1, (i%28)+1)
		if _, err := tStmt.Exec(fmt.Sprintf("tx-%05d", i), bud.ID, acc.ID, date, pid); err != nil {
			t.Fatalf("insert tx %d: %v", i, err)
		}
	}
	tStmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// 1. Verify EXPLAIN QUERY PLAN uses covering index idx_tx_budget_payee_date and idx_subtx_payee_tx.
	explainPlan := func(q string, args ...any) string {
		rows, err := v.db.Query("EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatalf("EXPLAIN failed: %v", err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatalf("scan plan: %v", err)
			}
			lines = append(lines, detail)
		}
		return strings.Join(lines, " | ")
	}

	txPlan := explainPlan(`SELECT payee_id, COUNT(*), COALESCE(MAX(date), '') FROM transactions WHERE budget_id = ? AND payee_id != '' GROUP BY payee_id`, bud.ID)
	subPlan := explainPlan(`SELECT st.payee_id, COUNT(*), COALESCE(MAX(t.date), '') FROM sub_transactions st CROSS JOIN transactions t ON t.id = st.transaction_id WHERE st.payee_id > '' AND t.budget_id = ? GROUP BY st.payee_id`, bud.ID)
	t.Logf("txPlan:  %s", txPlan)
	t.Logf("subPlan: %s", subPlan)
	if !strings.Contains(txPlan, "COVERING INDEX idx_tx_budget_payee_date") {
		t.Fatalf("expected COVERING INDEX idx_tx_budget_payee_date in txPlan, got: %s", txPlan)
	}
	if !strings.Contains(subPlan, "idx_subtx_payee_tx") {
		t.Fatalf("expected idx_subtx_payee_tx in subPlan, got: %s", subPlan)
	}

	// 2. Measure ListPayeesWithStats latency (warm + cold check).
	start := time.Now()
	stats, err := v.ListPayeesWithStats(bud.ID)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ListPayeesWithStats: %v", err)
	}
	t.Logf("ListPayeesWithStats(3000 payees, 30000 tx) elapsed: %v", elapsed)
	if len(stats) < numPayees {
		t.Fatalf("expected >= %d payees, got %d", numPayees, len(stats))
	}
	if stats[0].TxCount != 10 || stats[0].LastDate == "" {
		t.Fatalf("unexpected first payee stats: %+v", stats[0])
	}
	// Production (non-race) completes in ~7ms for 3k payees / 30k tx; allow generous margin for -race WASM instrumentation.
	if elapsed > 1*time.Second {
		t.Fatalf("ListPayeesWithStats too slow: %v (want < 50ms non-race)", elapsed)
	}
}

func TestMergePayeesIntoName(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "merge-name.huey.db"), "merge-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("MergeName", "SGD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "SGD", true, 0)

	t1, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-04-01", Amount: -10_000, PayeeName: "Grab *1234"})
	t2, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-04-02", Amount: -12_000, PayeeName: "Grab *5678"})
	t3, _ := v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-04-03", Amount: -15_000, PayeeName: "GrabSG"})

	// Reject reserved Transfer namespace and empty name
	if _, err := v.MergePayeesIntoName(bud.ID, []string{t1.PayeeID}, "transfer : Checking"); err == nil {
		t.Fatalf("expected error for reserved transfer targetName")
	}
	if _, err := v.MergePayeesIntoName(bud.ID, []string{t1.PayeeID}, "   "); err == nil {
		t.Fatalf("expected error for empty targetName")
	}

	// 1. Merge into brand-new name "Grab"
	reassigned, err := v.MergePayeesIntoName(bud.ID, []string{t1.PayeeID, t2.PayeeID}, "Grab")
	if err != nil {
		t.Fatalf("MergePayeesIntoName new: %v", err)
	}
	if reassigned != 2 {
		t.Fatalf("reassigned=%d, want 2", reassigned)
	}

	stats, _ := v.ListPayeesWithStats(bud.ID)
	var grabID string
	for _, s := range stats {
		if s.Name == "Grab" {
			grabID = s.ID
			if s.TxCount != 2 {
				t.Fatalf("expected Grab txCount=2, got %d", s.TxCount)
			}
		}
	}
	if grabID == "" {
		t.Fatalf("expected newly created Grab payee")
	}

	// 2. Merge existing Grab + GrabSG into existing name "Grab" (case-insensitive; target included in sources)
	reassigned2, err := v.MergePayeesIntoName(bud.ID, []string{grabID, t3.PayeeID}, "grab")
	if err != nil {
		t.Fatalf("MergePayeesIntoName existing: %v", err)
	}
	if reassigned2 != 1 {
		t.Fatalf("reassigned2=%d, want 1", reassigned2)
	}
	stats2, _ := v.ListPayeesWithStats(bud.ID)
	found := false
	for _, s := range stats2 {
		if s.ID == grabID {
			found = true
			if s.Name != "grab" || s.TxCount != 3 || s.LastDate != "2026-04-03" {
				t.Fatalf("unexpected merged payee stats: %+v", s)
			}
		}
		if s.ID == t3.PayeeID {
			t.Fatalf("expected GrabSG source to be deleted")
		}
	}
	if !found {
		t.Fatalf("expected Grab target payee to remain")
	}

	// 3. Duplicate payees ("USD" #1 and "USD" #2): checking only #1 (lexicographically first ID) and merging into "USD"
	// must merge #1 into its unselected twin #2 rather than skipping itself.
	if _, err := v.db.Exec(`INSERT INTO payees (id, budget_id, name, target_account_id, auto_fill_category_id) VALUES ('aaa-usd', ?, 'USD', '', ''), ('bbb-usd', ?, 'USD', '', '')`, bud.ID, bud.ID); err != nil {
		t.Fatalf("insert dup payees: %v", err)
	}
	if _, err := v.db.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, date, amount_int, amount_scale,
			quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo, cleared, flag,
			transfer_account_id, transfer_transaction_id, exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id
		) VALUES ('tx-usd-1', ?, ?, '2026-04-04', '-500', 2, '-500', 2, '1000000', 6, '-500', 2, 'aaa-usd', '', '', 'Cleared', '', '', '', '1', 0, '1', 0, '')
	`, bud.ID, acc.ID); err != nil {
		t.Fatalf("insert dup tx: %v", err)
	}
	reassignedDup, err := v.MergePayeesIntoName(bud.ID, []string{"aaa-usd"}, "USD")
	if err != nil {
		t.Fatalf("MergePayeesIntoName duplicate twin: %v", err)
	}
	if reassignedDup != 1 {
		t.Fatalf("reassignedDup=%d, want 1", reassignedDup)
	}
	stats3, _ := v.ListPayeesWithStats(bud.ID)
	usdCount := 0
	for _, s := range stats3 {
		if s.Name == "USD" {
			usdCount++
			if s.ID != "bbb-usd" || s.TxCount != 1 {
				t.Fatalf("expected surviving twin bbb-usd with txCount=1, got %+v", s)
			}
		}
	}
	if usdCount != 1 {
		t.Fatalf("expected exactly 1 USD payee remaining, got %d", usdCount)
	}
}

func TestImportBatchAutomationHooksConcurrent(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "batch-hooks.huey.db"), "batch-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("BatchHooks", "SGD", false)
	acc, _ := v.CreateAccount(bud.ID, "Citi Rewards", "CreditCard", "SGD", true, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Lifestyle")
	catConv, _ := v.CreateCategory(bud.ID, mc.ID, "Convenience")
	catShop, _ := v.CreateCategory(bud.ID, mc.ID, "Shopping")

	_, err = v.SaveAutomationHook(bud.ID, "", "7/11 Normalizer", EventTransactionAdded, `
def handle(tx):
    if re_match(r"(?i)(7-11|SEVEN ELEVENT|7\s*-\s*11)", tx["payee"]):
        return {"payee": "7/11", "category": "Convenience"}
    return None
`, true, 10)
	if err != nil {
		t.Fatalf("save h1: %v", err)
	}
	_, err = v.SaveAutomationHook(bud.ID, "", "Shopee Auto-Cat", EventTransactionAdded, `
def handle(tx):
    if re_search(r"(?i)shopee", tx["payee"]) and tx["account"] == "Citi Rewards":
        return {"category": "Shopping", "memo": "auto-shopee"}
    return None
`, true, 20)
	if err != nil {
		t.Fatalf("save h2: %v", err)
	}

	// Build a 500-row CSV (250 7-11 variants + 250 Shopee rows)
	var csvBuilder strings.Builder
	csvBuilder.WriteString("date,amount,payee,memo\n")
	for i := 0; i < 500; i++ {
		if i%2 == 0 {
			fmt.Fprintf(&csvBuilder, "2026-04-%02d,-4.50,POS SEVEN ELEVENT #%04d,snack\n", (i%28)+1, i)
		} else {
			fmt.Fprintf(&csvBuilder, "2026-04-%02d,-29.90,SHOPEE SINGAPORE #%04d,order\n", (i%28)+1, i)
		}
	}

	parserScript := `
def parse(content, meta):
    rows = []
    for i, line in enumerate(content.splitlines()):
        if i == 0 or not line.strip():
            continue
        parts = line.split(",")
        rows.append({
            "date": parts[0],
            "amount": float(parts[1]),
            "payee": parts[2],
            "memo": parts[3],
            "external_id": "batch-" + str(i),
        })
    return rows
`
	p, err := v.SaveImportParser(bud.ID, "", "BatchCSV", "", acc.ID, "csv", parserScript)
	if err != nil {
		t.Fatalf("SaveImportParser: %v", err)
	}

	start := time.Now()
	res, err := v.ExecuteImportParser(bud.ID, p.ID, acc.ID, "batch500.csv", base64.StdEncoding.EncodeToString([]byte(csvBuilder.String())), true)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ExecuteImportParser: %v", err)
	}
	t.Logf("ExecuteImportParser(500 rows x 2 regex hooks) elapsed: %v", elapsed)
	if res.ImportedCount != 500 || len(res.Transactions) != 500 {
		t.Fatalf("ImportedCount=%d len=%d, want 500", res.ImportedCount, len(res.Transactions))
	}

	convCount, shopCount := 0, 0
	for _, tx := range res.Transactions {
		if tx.PayeeName == "7/11" && tx.CategoryID == catConv.ID {
			convCount++
		} else if tx.CategoryID == catShop.ID && tx.Memo == "auto-shopee" {
			shopCount++
		}
	}
	if convCount != 250 || shopCount != 250 {
		t.Fatalf("expected 250 Convenience + 250 Shopping, got conv=%d shop=%d", convCount, shopCount)
	}
}

func TestFindDuplicateAndSimilarPayees(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "clusters.huey.db"), "cluster-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Clusters", "SGD", false)
	accChk, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "SGD", true, 0)
	accSav, _ := v.CreateAccount(bud.ID, "Savings", "Savings", "SGD", true, 0)

	// Duplicate payees (two "USD" entries)
	if _, err := v.db.Exec(`INSERT INTO payees (id, budget_id, name, target_account_id, auto_fill_category_id) VALUES ('dup-1', ?, 'USD', '', ''), ('dup-2', ?, 'usd', '', '')`, bud.ID, bud.ID); err != nil {
		t.Fatalf("insert dup: %v", err)
	}
	if _, err := v.db.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, date, amount_int, amount_scale,
			quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo, cleared, flag,
			transfer_account_id, transfer_transaction_id, exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id
		) VALUES
			('t-dup-1', ?, ?, '2026-04-01', '-100', 2, '-100', 2, '1000000', 6, '-100', 2, 'dup-1', '', '', 'Cleared', '', '', '', '1', 0, '1', 0, ''),
			('t-dup-2', ?, ?, '2026-04-02', '-100', 2, '-100', 2, '1000000', 6, '-100', 2, 'dup-1', '', '', 'Cleared', '', '', '', '1', 0, '1', 0, '')
	`, bud.ID, accChk.ID, bud.ID, accChk.ID); err != nil {
		t.Fatalf("insert dup txs: %v", err)
	}

	// Similar clusters: 7-11 / 7-11 #0421, Grab *1234 / Grab *5678, plus unrelated Unique Bakery + transfer
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-01", Amount: -5_000, PayeeName: "7-11"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-02", Amount: -6_000, PayeeName: "7-11 #0421"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-03", Amount: -15_000, PayeeName: "Grab *1234"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-04", Amount: -16_000, PayeeName: "Grab *5678"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-05", Amount: -17_000, PayeeName: "Grab *1234"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-06", Amount: -9_000, PayeeName: "Unique Bakery"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, TransferAccountID: accSav.ID, Date: "2026-04-07", Amount: -50_000})

	dups, err := v.FindDuplicatePayees(bud.ID)
	if err != nil {
		t.Fatalf("FindDuplicatePayees: %v", err)
	}
	if len(dups) != 1 || dups[0].Key != "usd" || dups[0].TotalTx != 2 || dups[0].RecommendedName != "USD" || len(dups[0].Payees) != 2 {
		t.Fatalf("unexpected duplicates: %+v", dups)
	}

	sim, err := v.FindSimilarPayees(bud.ID, 0) // defaults to 0.76
	if err != nil {
		t.Fatalf("FindSimilarPayees: %v", err)
	}
	// Expect 3 clusters: grab (3 tx), 7 11 (2 tx), usd (2 tx) — ordered TotalTx DESC, Key ASC!
	if len(sim) != 3 {
		t.Fatalf("expected 3 similar clusters, got %d: %+v", len(sim), sim)
	}
	if sim[0].Key != "grab" || sim[0].TotalTx != 3 || sim[0].RecommendedName != "Grab *1234" {
		t.Fatalf("expected grab first with 3 tx, got %+v", sim[0])
	}
	if sim[1].Key != "7 11" || sim[1].TotalTx != 2 {
		t.Fatalf("expected '7 11' second, got %+v", sim[1])
	}
	if sim[2].Key != "usd" || sim[2].TotalTx != 2 {
		t.Fatalf("expected 'usd' third, got %+v", sim[2])
	}
	// Reject invalid threshold > 1.0 or NaN
	if _, err := v.FindSimilarPayees(bud.ID, 1.5); err == nil {
		t.Fatalf("expected error for threshold > 1.0")
	}
	if _, err := v.FindSimilarPayees(bud.ID, math.NaN()); err == nil {
		t.Fatalf("expected error for NaN threshold")
	}

	// Non-ASCII / Unicode payee clustering ("Zürich Café" & "東京電力")
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-08", Amount: -10_000, PayeeName: "Zürich Café"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-09", Amount: -11_000, PayeeName: "Zürich Café #01"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-10", Amount: -12_000, PayeeName: "東京電力"})
	_, _ = v.SaveTransaction(SaveTransactionRequest{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-04-11", Amount: -13_000, PayeeName: "東京電力 #99"})
	simUni, err := v.FindSimilarPayees(bud.ID, 0.76)
	if err != nil {
		t.Fatalf("FindSimilarPayees unicode: %v", err)
	}
	foundZurich, foundTokyo := false, false
	for _, c := range simUni {
		if c.Key == "zürich café" && len(c.Payees) == 2 {
			foundZurich = true
		}
		if c.Key == "東京電力" && len(c.Payees) == 2 {
			foundTokyo = true
		}
	}
	if !foundZurich || !foundTokyo {
		t.Fatalf("expected Unicode clusters zürich café and 東京電力, got %+v", simUni)
	}
}
