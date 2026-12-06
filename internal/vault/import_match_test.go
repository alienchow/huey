package vault

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestImportMatchApproveRejectAndEdgeCases(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "match.huey.db"), "match-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Main Checking", "checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	acc2, err := v.CreateAccount(bud.ID, "Secondary Checking", "checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount acc2: %v", err)
	}
	mc, _ := v.CreateMasterCategory(bud.ID, "Everyday")
	catCoffee, _ := v.CreateCategory(bud.ID, mc.ID, "Coffee")
	catFood, _ := v.CreateCategory(bud.ID, mc.ID, "Dining")

	// Existing tx 1: manual uncleared split transaction for Corner Coffee -$9.90 on 2026-12-02 (no external_id, blank memo).
	exCoffee, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-12-02",
		PayeeName:  "Corner Coffee",
		CategoryID: CatSplit,
		Amount:     -9_900,
		Cleared:    "Uncleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catCoffee.ID, Amount: -6_500, Memo: "Latte"},
			{CategoryID: catFood.ID, Amount: -3_400, Memo: "Croissant"},
		},
	})
	if err != nil {
		t.Fatalf("SaveTransaction exCoffee: %v", err)
	}

	// Existing tx 2: manual cleared transaction for Fresh Mart -$42.50 on 2026-12-03 with memo.
	exMarket, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-12-03",
		PayeeName:  "Fresh Mart",
		CategoryID: catFood.ID,
		Amount:     -42_500,
		Memo:       "Weekly groceries",
		Cleared:    "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction exMarket: %v", err)
	}

	// Existing tx 3: unrelated payee "Fuel Station" -$15.00 on 2026-12-04 (must NOT match "Metro Ride" -$15.00).
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-12-04",
		PayeeName:  "Fuel Station",
		CategoryID: catFood.ID,
		Amount:     -15_000,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction exFuel: %v", err)
	}

	// Short mid-word false-positive guards: "ING" must NOT match "CITY PARKING", "TEA" must NOT match "STEAKHOUSE".
	if isFuzzyPayeeMatch("ING", "CITY PARKING") {
		t.Fatalf("expected 'ING' NOT to match 'CITY PARKING'")
	}
	if isFuzzyPayeeMatch("TEA", "STEAKHOUSE") {
		t.Fatalf("expected 'TEA' NOT to match 'STEAKHOUSE'")
	}
	if !isFuzzyPayeeMatch("CVS", "CVS PHARMACY #102") {
		t.Fatalf("expected 3-char word-prefix 'CVS' to match 'CVS PHARMACY #102'")
	}

	script := `
def parse(content, meta):
    rows = csv_parse(content)
    out = []
    for r in rows[1:]:
        out.append({
            "date": r[0],
            "payee": r[1],
            "amount": parse_amount(r[2]),
            "memo": r[3],
            "cleared": "Cleared",
            "external_id": r[4],
        })
    return out
`
	csvData := strings.Join([]string{
		"date,payee,amount,memo,ext",
		// 1. Exact date + amount + fuzzy payee (substring) -> MUST match exCoffee
		"2026-12-02,CORNER COFFEE #1234 DOWNTOWN,-9.90,CARD 1234,ext-coffee-1",
		// 2. Exact date + amount + fuzzy payee -> MUST match exMarket
		"2026-12-03,CENTRAL FRESH MART FINEST,-42.50,BANK REF 99,ext-mkt-1",
		// 3. Same date + amount, unrelated payee -> must NOT match Fuel Station
		"2026-12-04,METRO RIDE TRANSPORT,-15.00,RIDE,ext-ride-1",
		// 4. Different date (2026-12-01 vs 2026-12-02), same amount & payee -> must NOT match
		"2026-12-01,CORNER COFFEE,-9.90,EARLIER,ext-coffee-2",
		// 5. Different amount (-9.80 vs -9.90), same date & payee -> must NOT match
		"2026-12-02,CORNER COFFEE,-9.80,DIFF AMT,ext-coffee-3",
	}, "\n")
	b64 := base64.StdEncoding.EncodeToString([]byte(csvData))

	// Preview must report MatchCount == 2.
	prev, err := v.PreviewImportParser(bud.ID, "", script, acc.ID, "stmt.csv", b64)
	if err != nil {
		t.Fatalf("PreviewImportParser: %v", err)
	}
	if prev.MatchCount != 2 {
		t.Fatalf("prev.MatchCount = %d, want 2 (rows=%+v)", prev.MatchCount, prev.Transactions)
	}
	if prev.Transactions[0].MatchedTxID != exCoffee.ID || prev.Transactions[1].MatchedTxID != exMarket.ID {
		t.Fatalf("unexpected preview matches: [0]=%q [1]=%q", prev.Transactions[0].MatchedTxID, prev.Transactions[1].MatchedTxID)
	}
	if prev.Transactions[2].MatchedTxID != "" || prev.Transactions[3].MatchedTxID != "" || prev.Transactions[4].MatchedTxID != "" {
		t.Fatalf("expected non-matching rows to have empty MatchedTxID, got %+v", prev.Transactions[2:])
	}

	// Execute import -> 5 imported, 2 matched.
	execRes, err := v.ExecuteImportParserWithScript(bud.ID, "", script, acc.ID, "stmt.csv", b64, true)
	if err != nil {
		t.Fatalf("ExecuteImportParserWithScript: %v", err)
	}
	if execRes.ImportedCount != 5 || execRes.MatchedCount != 2 {
		t.Fatalf("execRes = imported:%d matched:%d, want 5/2", execRes.ImportedCount, execRes.MatchedCount)
	}

	impCoffee := execRes.Transactions[0]
	impMarket := execRes.Transactions[1]
	if impCoffee.MatchedTxID != exCoffee.ID || impMarket.MatchedTxID != exMarket.ID {
		t.Fatalf("imported matchedTxIds mismatch: %q / %q", impCoffee.MatchedTxID, impMarket.MatchedTxID)
	}

	// ListPendingImportMatches returns both.
	pending, err := v.ListPendingImportMatches(bud.ID)
	if err != nil || len(pending) != 2 {
		t.Fatalf("ListPendingImportMatches = %v (len=%d), want 2", err, len(pending))
	}

	// 1. Approve Merge on Corner Coffee:
	//    - Preserves exCoffee split category & sub_transactions & payee "Corner Coffee"
	//    - Fills blank memo with "CARD 1234"
	//    - Promotes Uncleared -> Cleared
	//    - Copies external_id "ext-coffee-1" (so re-importing stmt.csv skips it as exact duplicate!)
	//    - Deletes impCoffee so account balance no longer double-counts -$9.90
	merged, err := v.ApproveImportMatch(bud.ID, impCoffee.ID)
	if err != nil {
		t.Fatalf("ApproveImportMatch: %v", err)
	}
	if merged.ID != exCoffee.ID || merged.PayeeName != "Corner Coffee" || merged.CategoryID != CatSplit || len(merged.SubTransactions) != 2 {
		t.Fatalf("merged tx lost identity/splits: %+v", merged)
	}
	if merged.Memo != "CARD 1234" || merged.Cleared != "Cleared" || merged.MatchedTxID != "" {
		t.Fatalf("merged tx fields unexpected: memo=%q cleared=%q matched=%q", merged.Memo, merged.Cleared, merged.MatchedTxID)
	}
	if _, err := v.GetTransaction(bud.ID, impCoffee.ID); err == nil {
		t.Fatalf("expected imported duplicate %s to be deleted after ApproveImportMatch", impCoffee.ID)
	}
	// Verify external_id was copied onto exCoffee by re-previewing stmt.csv -> row 0 is now IsDuplicate=true!
	prev2, err := v.PreviewImportParser(bud.ID, "", script, acc.ID, "stmt.csv", b64)
	if err != nil {
		t.Fatalf("re-preview after approve: %v", err)
	}
	if !prev2.Transactions[0].IsDuplicate {
		t.Fatalf("expected row 0 (ext-coffee-1) to be detected as exact external_id duplicate after merge")
	}

	// 2. Reject Match (Keep Separate) on Fresh Mart:
	//    - Both exMarket and impMarket remain, and impMarket.MatchedTxID becomes "".
	if err := v.RejectImportMatch(bud.ID, impMarket.ID); err != nil {
		t.Fatalf("RejectImportMatch: %v", err)
	}
	gotImpMkt, err := v.GetTransaction(bud.ID, impMarket.ID)
	if err != nil || gotImpMkt.MatchedTxID != "" {
		t.Fatalf("expected impMarket unlinked after reject, got %v %+v", err, gotImpMkt)
	}
	pendingAfter, err := v.ListPendingImportMatches(bud.ID)
	if err != nil || len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending matches after approve+reject, got %v len=%d", err, len(pendingAfter))
	}

	// 3. Deleting a matched target clears orphan matched_tx_id cleanly.
	exDel, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-12-05",
		PayeeName: "Roastery Cafe", Amount: -7_000, Cleared: "Uncleared",
	})
	csvDel := "date,payee,amount,memo,ext\n2026-12-05,ROASTERY CAFE DOWNTOWN,-7.00,CAFE,ext-rc-1\n"
	execDel, err := v.ExecuteImportParserWithScript(bud.ID, "", script, acc.ID, "rc.csv", base64.StdEncoding.EncodeToString([]byte(csvDel)), true)
	if err != nil || execDel.MatchedCount != 1 {
		t.Fatalf("rc import: %v %+v", err, execDel)
	}
	if err := v.DeleteTransaction(bud.ID, exDel.ID); err != nil {
		t.Fatalf("DeleteTransaction exDel: %v", err)
	}
	gotRC, err := v.GetTransaction(bud.ID, execDel.Transactions[0].ID)
	if err != nil || gotRC.MatchedTxID != "" {
		t.Fatalf("expected orphan matched_tx_id cleared on DeleteTransaction, got %v %+v", err, gotRC)
	}

	// 4. Moving a matched transaction to another account clears matched_tx_id cleanly.
	exMove, _ := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-12-06",
		PayeeName: "Bakery House", Amount: -8_000, Cleared: "Uncleared",
	})
	csvMove := "date,payee,amount,memo,ext\n2026-12-06,BAKERY HOUSE CENTRAL,-8.00,BREAD,ext-bh-1\n"
	execMove, err := v.ExecuteImportParserWithScript(bud.ID, "", script, acc.ID, "bh.csv", base64.StdEncoding.EncodeToString([]byte(csvMove)), true)
	if err != nil || execMove.MatchedCount != 1 {
		t.Fatalf("bh import: %v %+v", err, execMove)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: exMove.ID, BudgetID: bud.ID, AccountID: acc2.ID, Date: "2026-12-06",
		PayeeName: "Bakery House", Amount: -8_000, Cleared: "Uncleared",
	}); err != nil {
		t.Fatalf("SaveTransaction move account: %v", err)
	}
	gotBH, err := v.GetTransaction(bud.ID, execMove.Transactions[0].ID)
	if err != nil || gotBH.MatchedTxID != "" {
		t.Fatalf("expected matched_tx_id cleared when target moved to another account, got %v %+v", err, gotBH)
	}

	// 5. Concurrent -race read check
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.ListPendingImportMatches(bud.ID); err != nil {
				t.Errorf("ListPendingImportMatches race: %v", err)
			}
			if _, err := v.ListTransactions(bud.ID, acc.ID, "", "", 50, 0); err != nil {
				t.Errorf("ListTransactions race: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestFuzzyImportAutoCategorizationAndNeedsCategorySearch(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "autocat.huey.db"), "autocat-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	accMain, _ := v.CreateAccount(bud.ID, "Main Checking", "checking", "USD", true, 0)
	accCard, _ := v.CreateAccount(bud.ID, "Rewards Card", "credit_card", "USD", true, 0)
	accOff, _ := v.CreateAccount(bud.ID, "Investment Account", "investment", "USD", false, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Everyday")
	catCoffee, _ := v.CreateCategory(bud.ID, mc.ID, "Coffee")
	catDining, _ := v.CreateCategory(bud.ID, mc.ID, "Dining")
	catGroceries, _ := v.CreateCategory(bud.ID, mc.ID, "Groceries")

	// Seed history on accMain: older Corner Coffee -> Dining, newer Corner Coffee -> Coffee (most recent wins!).
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, Date: "2026-10-01",
		PayeeName: "Corner Coffee", CategoryID: catDining.ID, Amount: -5_000, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, Date: "2026-11-15",
		PayeeName: "Corner Coffee", CategoryID: catCoffee.ID, Amount: -6_000, Cleared: "Cleared",
	})
	// Seed history on accCard only (tests budget-wide fallback): Fresh Mart -> Groceries.
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accCard.ID, Date: "2026-11-20",
		PayeeName: "Fresh Mart", CategoryID: catGroceries.ID, Amount: -40_000, Cleared: "Cleared",
	})

	script := `
def parse(content, meta):
    rows = csv_parse(content)
    out = []
    for r in rows[1:]:
        out.append({
            "date": r[0],
            "payee": r[1],
            "amount": parse_amount(r[2]),
            "category": r[3],
            "external_id": r[4],
        })
    return out
`
	csvData := strings.Join([]string{
		"date,payee,amount,category,ext",
		// 0. Same-account fuzzy match -> must infer most recent category "Coffee"
		"2026-12-01,CORNER COFFEE #8812,-5.50,,ac-1",
		// 1. Budget-wide fallback fuzzy match -> must infer "Groceries"
		"2026-12-02,FRESH MART EXPRESS,-32.00,,ac-2",
		// 2. Explicit category from parser -> must NOT be overwritten
		"2026-12-03,CORNER COFFEE #8812,-7.00,Dining,ac-3",
		// 3. Transfer payee -> must NEVER be auto-categorized
		"2026-12-04,Transfer : Rewards Card,-100.00,,ac-4",
		// 4. Unrelated payee -> must stay uncategorized
		"2026-12-05,NEW HARDWARE SHOP,-25.00,,ac-5",
	}, "\n")
	b64 := base64.StdEncoding.EncodeToString([]byte(csvData))

	// Preview must show inferred categories before committing.
	prev, err := v.PreviewImportParser(bud.ID, "", script, accMain.ID, "stmt.csv", b64)
	if err != nil {
		t.Fatalf("PreviewImportParser: %v", err)
	}
	if prev.Transactions[0].CategoryID != catCoffee.ID || prev.Transactions[0].CategoryName != "Coffee" {
		t.Fatalf("row 0 expected Coffee (%s), got %q (%q)", catCoffee.ID, prev.Transactions[0].CategoryID, prev.Transactions[0].CategoryName)
	}
	if prev.Transactions[1].CategoryID != catGroceries.ID {
		t.Fatalf("row 1 expected budget-fallback Groceries (%s), got %q", catGroceries.ID, prev.Transactions[1].CategoryID)
	}
	if prev.Transactions[2].CategoryID != catDining.ID {
		t.Fatalf("row 2 explicit Dining (%s) must not be overwritten, got %q", catDining.ID, prev.Transactions[2].CategoryID)
	}
	if prev.Transactions[3].CategoryID != "" {
		t.Fatalf("row 3 transfer must not be auto-categorized, got %q", prev.Transactions[3].CategoryID)
	}
	if prev.Transactions[4].CategoryID != "" {
		t.Fatalf("row 4 unrelated payee must stay uncategorized, got %q", prev.Transactions[4].CategoryID)
	}

	// Commit and verify persisted categories.
	execRes, err := v.ExecuteImportParserWithScript(bud.ID, "", script, accMain.ID, "stmt.csv", b64, true)
	if err != nil || execRes.ImportedCount != 5 {
		t.Fatalf("ExecuteImportParserWithScript: %v %+v", err, execRes)
	}
	if execRes.Transactions[0].CategoryID != catCoffee.ID || execRes.Transactions[1].CategoryID != catGroceries.ID || execRes.Transactions[2].CategoryID != catDining.ID {
		t.Fatalf("committed categories mismatch: %+v", execRes.Transactions[:3])
	}

	// Also add an off-budget uncategorized tx, an on-budget transfer, and an on-budget split tx to test is:needscategory.
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accOff.ID, Date: "2026-12-06",
		PayeeName: "Brokerage Fee", Amount: -10_000, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, TransferAccountID: accCard.ID, Date: "2026-12-07",
		Amount: -50_000, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, Date: "2026-12-08",
		PayeeName: "Split Store", CategoryID: CatSplit, Amount: -20_000, Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catCoffee.ID, Amount: -10_000},
			{CategoryID: catDining.ID, Amount: -10_000},
		},
	})

	// is:NeedsCategory (case-insensitive) must return ONLY on-budget, non-transfer, non-split uncategorized rows
	// (row 3 had string payee "Transfer : Rewards Card" without transfer_account_id and row 4 "NEW HARDWARE SHOP" -> 2 rows;
	// off-budget Brokerage Fee, real transfer, split tx, and categorized txs must all be excluded!).
	resNeeds, err := v.ListTransactions(bud.ID, "", "is:NeedsCategory", "", 50, 0)
	if err != nil {
		t.Fatalf("ListTransactions is:NeedsCategory: %v", err)
	}
	for _, tx := range resNeeds.Transactions {
		if tx.CategoryID != "" || tx.AccountID == accOff.ID || tx.TransferAccountID != "" || tx.TransferTxID != "" {
			t.Fatalf("is:NeedsCategory returned invalid row: %+v", tx)
		}
	}
	foundHardware := false
	for _, tx := range resNeeds.Transactions {
		if tx.PayeeName == "NEW HARDWARE SHOP" {
			foundHardware = true
		}
	}
	if !foundHardware {
		t.Fatalf("expected NEW HARDWARE SHOP in is:NeedsCategory results, got %+v", resNeeds.Transactions)
	}

	// Off-budget target account must NOT be auto-categorized from on-budget history.
	offPrev, err := v.PreviewImportParser(bud.ID, "", script, accOff.ID, "off.csv", base64.StdEncoding.EncodeToString([]byte("date,payee,amount,category,ext\n2026-12-09,CORNER COFFEE #8812,-5.50,,off-1\n")))
	if err != nil {
		t.Fatalf("PreviewImportParser off-budget: %v", err)
	}
	if offPrev.Transactions[0].CategoryID != "" {
		t.Fatalf("off-budget import must NOT auto-assign on-budget category, got %q", offPrev.Transactions[0].CategoryID)
	}

	// Hidden/archived category must NOT be inferred from history.
	catArchived, _ := v.CreateCategory(bud.ID, mc.ID, "Old Archived Cat")
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, Date: "2026-11-25",
		PayeeName: "Vintage Store", CategoryID: catArchived.ID, Amount: -15_000, Cleared: "Cleared",
	})
	if err := v.UpdateCategory(bud.ID, catArchived.ID, "Old Archived Cat", true); err != nil {
		t.Fatalf("UpdateCategory hide: %v", err)
	}
	hidPrev, err := v.PreviewImportParser(bud.ID, "", script, accMain.ID, "hid.csv", base64.StdEncoding.EncodeToString([]byte("date,payee,amount,category,ext\n2026-12-10,VINTAGE STORE #2,-18.00,,hid-1\n")))
	if err != nil {
		t.Fatalf("PreviewImportParser hidden cat: %v", err)
	}
	if hidPrev.Transactions[0].CategoryID != "" {
		t.Fatalf("hidden category must NOT be inferred, got %q", hidPrev.Transactions[0].CategoryID)
	}

	// Transfer accounting rules for SaveTransaction + is:needscategory:
	// 1. On-Budget <-> On-Budget transfer: SaveTransaction clears category_id; is:needscategory must NOT match.
	onToOn, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, TransferAccountID: accCard.ID,
		CategoryID: catDining.ID, Date: "2026-12-11", Amount: -100_000, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction on->on transfer: %v", err)
	}
	if onToOn.CategoryID != "" {
		t.Fatalf("expected On-Budget<->On-Budget transfer category cleared, got %q", onToOn.CategoryID)
	}

	// 2. On-Budget <-> Off-Budget transfer (uncategorized): is:needscategory MUST match the on-budget leg
	//    and MUST NOT match the off-budget leg.
	onToOffUncat, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accMain.ID, TransferAccountID: accOff.ID,
		Date: "2026-12-12", Amount: -250_000, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction on->off uncategorized: %v", err)
	}
	resAfterTransfers, err := v.ListTransactions(bud.ID, "", "is:needscategory", "", 100, 0)
	if err != nil {
		t.Fatalf("ListTransactions is:needscategory after transfers: %v", err)
	}
	foundOnToOff := false
	for _, tx := range resAfterTransfers.Transactions {
		if tx.ID == onToOn.ID || tx.ID == onToOn.TransferTxID {
			t.Fatalf("On-Budget<->On-Budget transfer must NOT match is:needscategory: %+v", tx)
		}
		if tx.ID == onToOffUncat.TransferTxID {
			t.Fatalf("Off-Budget leg of transfer must NOT match is:needscategory: %+v", tx)
		}
		if tx.ID == onToOffUncat.ID {
			foundOnToOff = true
		}
	}
	if !foundOnToOff {
		t.Fatalf("expected uncategorized On-Budget->Off-Budget transfer leg %s in is:needscategory results", onToOffUncat.ID)
	}

	// 3. Categorizing the On-Budget <-> Off-Budget transfer preserves category_id on the on-budget leg
	//    and removes it from is:needscategory.
	onToOffCat, err := v.SaveTransaction(SaveTransactionRequest{
		ID: onToOffUncat.ID, BudgetID: bud.ID, AccountID: accMain.ID, TransferAccountID: accOff.ID,
		CategoryID: catGroceries.ID, Date: "2026-12-12", Amount: -250_000, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction on->off categorized: %v", err)
	}
	if onToOffCat.CategoryID != catGroceries.ID {
		t.Fatalf("expected On-Budget->Off-Budget transfer to preserve category %s, got %q", catGroceries.ID, onToOffCat.CategoryID)
	}
	resAfterCat, err := v.ListTransactions(bud.ID, "", "is:needscategory", "", 100, 0)
	if err != nil {
		t.Fatalf("ListTransactions is:needscategory after categorizing: %v", err)
	}
	for _, tx := range resAfterCat.Transactions {
		if tx.ID == onToOffCat.ID {
			t.Fatalf("categorized On-Budget->Off-Budget transfer must no longer match is:needscategory")
		}
	}
}

func TestAutoCreateAndDedupeTransfersOnImport(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "xfer-import.huey.db"), "xfer-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Main", "USD", false)
	accCheck, _ := v.CreateAccount(bud.ID, "Main Checking", "checking", "USD", true, 0)
	accCard, _ := v.CreateAccount(bud.ID, "Rewards Card", "credit_card", "USD", true, 0)
	accInvest, _ := v.CreateAccount(bud.ID, "Brokerage Vault", "investment", "USD", false, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Savings")
	catInvest, _ := v.CreateCategory(bud.ID, mc.ID, "Investing")

	// Seed a historical transfer with memo "Monthly Brokerage Topup" to test memo-history transfer inference.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accCheck.ID, TransferAccountID: accInvest.ID,
		CategoryID: catInvest.ID, Date: "2026-11-01", Amount: -1000_000, Memo: "Monthly Brokerage Topup", Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("seed transfer history: %v", err)
	}

	script := `
def parse(content, meta):
    rows = csv_parse(content)
    out = []
    for r in rows[1:]:
        out.append({
            "date": r[0],
            "payee": r[1],
            "amount": parse_amount(r[2]),
            "memo": r[3],
            "category": r[4],
            "cleared": "Cleared",
            "external_id": r[5],
        })
    return out
`

	// 1. Import Main Checking statement containing:
	//    - Row 0: "Bill Payment iBK - Rewards Card" -$500.00 -> auto-creates On->On transfer (CategoryID cleared)
	//    - Row 1: "Automated Contribution" with memo "Monthly Brokerage Topup" -$800.00 -> auto-creates On->Off transfer (keeps Investing category)
	checkCSV := strings.Join([]string{
		"date,payee,amount,memo,category,ext",
		"2026-12-02,Bill Payment iBK - Rewards Card,-500.00,Card payment,Investing,chk-1",
		"2026-12-03,Automated Contribution,-800.00,Monthly Brokerage Topup,Investing,chk-2",
	}, "\n")
	checkB64 := base64.StdEncoding.EncodeToString([]byte(checkCSV))

	prevCheck, err := v.PreviewImportParser(bud.ID, "", script, accCheck.ID, "check.csv", checkB64)
	if err != nil {
		t.Fatalf("PreviewImportParser check: %v", err)
	}
	if prevCheck.Transactions[0].TransferAccountID != accCard.ID || prevCheck.Transactions[0].CategoryID != "" {
		t.Fatalf("row 0 expected On->On transfer to Rewards Card with empty cat, got %+v", prevCheck.Transactions[0])
	}
	if prevCheck.Transactions[1].TransferAccountID != accInvest.ID || prevCheck.Transactions[1].CategoryID != catInvest.ID {
		t.Fatalf("row 1 expected On->Off transfer to Brokerage Vault keeping Investing cat, got %+v", prevCheck.Transactions[1])
	}

	execCheck, err := v.ExecuteImportParserWithScript(bud.ID, "", script, accCheck.ID, "check.csv", checkB64, true)
	if err != nil || execCheck.ImportedCount != 2 {
		t.Fatalf("ExecuteImportParserWithScript check: %v %+v", err, execCheck)
	}
	cardCounterLegID := execCheck.Transactions[0].TransferTxID
	if cardCounterLegID == "" {
		t.Fatalf("expected linked counter-leg on Rewards Card, got %+v", execCheck.Transactions[0])
	}

	// Verify counter-leg exists on Rewards Card as +$500.00 Uncleared.
	counterLeg, err := v.GetTransaction(bud.ID, cardCounterLegID)
	if err != nil || counterLeg.AccountID != accCard.ID || counterLeg.Amount != 500_000 || counterLeg.Cleared != "Uncleared" {
		t.Fatalf("unexpected counter-leg on Rewards Card: %v %+v", err, counterLeg)
	}

	// 2. Now import Rewards Card statement 1 day later (2026-12-03, within ±2 days) with +$500.00 and generic bank payee
	//    "PAYMENT RECEIVED - THANK YOU". Must dedupe as a pending Import Match (NOT create a duplicate transfer!).
	cardCSV := strings.Join([]string{
		"date,payee,amount,memo,category,ext",
		"2026-12-03,PAYMENT RECEIVED - THANK YOU,500.00,FAST CR,,card-pmt-1",
	}, "\n")
	cardB64 := base64.StdEncoding.EncodeToString([]byte(cardCSV))

	prevCard, err := v.PreviewImportParser(bud.ID, "", script, accCard.ID, "card.csv", cardB64)
	if err != nil {
		t.Fatalf("PreviewImportParser card: %v", err)
	}
	if prevCard.MatchCount != 1 || prevCard.Transactions[0].MatchedTxID != cardCounterLegID || prevCard.Transactions[0].TransferAccountID != "" {
		t.Fatalf("expected card payment matched to counterLeg %s without new transfer, got %+v", cardCounterLegID, prevCard.Transactions[0])
	}

	execCard, err := v.ExecuteImportParserWithScript(bud.ID, "", script, accCard.ID, "card.csv", cardB64, true)
	if err != nil || execCard.MatchedCount != 1 {
		t.Fatalf("ExecuteImportParserWithScript card: %v %+v", err, execCard)
	}

	// 3. ApproveImportMatch merges external_id "card-pmt-1", promotes Uncleared -> Cleared, and deletes the duplicate!
	merged, err := v.ApproveImportMatch(bud.ID, execCard.Transactions[0].ID)
	if err != nil {
		t.Fatalf("ApproveImportMatch on transfer counter-leg: %v", err)
	}
	if merged.ID != cardCounterLegID || merged.Cleared != "Cleared" || merged.TransferTxID != execCheck.Transactions[0].ID {
		t.Fatalf("unexpected merged transfer counter-leg: %+v", merged)
	}
	// Re-previewing card.csv must now mark "card-pmt-1" as exact external_id duplicate!
	prevCard2, err := v.PreviewImportParser(bud.ID, "", script, accCard.ID, "card.csv", cardB64)
	if err != nil || !prevCard2.Transactions[0].IsDuplicate {
		t.Fatalf("expected card-pmt-1 to be exact duplicate after merge, got %v %+v", err, prevCard2)
	}
	// Main Checking should still have exactly 3 rows (1 seed + 2 imported), Rewards Card exactly 1 row (+$500.00).
	cardList, _ := v.ListTransactions(bud.ID, accCard.ID, "", "", 50, 0)
	if len(cardList.Transactions) != 1 || cardList.Transactions[0].Amount != 500_000 {
		t.Fatalf("expected exactly 1 transfer leg (+$500) on Rewards Card, got %+v", cardList.Transactions)
	}

	// 4. Negative false-positive guard: "BREAKFAST AT CASH CAFE" must NOT match "fast" keyword + "Cash" account!
	_, _ = v.CreateAccount(bud.ID, "Cash", "cash", "USD", true, 0)
	breakfastCSV := "date,payee,amount,memo,category,ext\n2026-12-04,BREAKFAST AT CASH CAFE,-12.00,Morning meal,,brk-1\n"
	prevBrk, err := v.PreviewImportParser(bud.ID, "", script, accCheck.ID, "brk.csv", base64.StdEncoding.EncodeToString([]byte(breakfastCSV)))
	if err != nil {
		t.Fatalf("PreviewImportParser breakfast: %v", err)
	}
	if prevBrk.Transactions[0].TransferAccountID != "" {
		t.Fatalf("BREAKFAST AT CASH CAFE must NOT auto-create a transfer, got %+v", prevBrk.Transactions[0])
	}
}

func TestSelectiveRowImport(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "selective.huey.db"), "selective-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Main", "USD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "checking", "USD", true, 0)

	script := `
def parse(content, meta):
    rows = csv_parse(content)
    return [{"date": r[0], "payee": r[1], "amount": parse_amount(r[2]), "external_id": r[3]} for r in rows[1:]]
`
	csv5 := strings.Join([]string{
		"date,payee,amount,ext",
		"2026-12-01,Row Zero,-10.00,sel-0",
		"2026-12-02,Row One,-20.00,sel-1",
		"2026-12-03,Row Two,-30.00,sel-2",
		"2026-12-04,Row Three,-40.00,sel-3",
		"2026-12-05,Row Four,-50.00,sel-4",
	}, "\n")
	b64 := base64.StdEncoding.EncodeToString([]byte(csv5))

	prev, err := v.PreviewImportParser(bud.ID, "", script, acc.ID, "five.csv", b64)
	if err != nil || len(prev.Transactions) != 5 {
		t.Fatalf("PreviewImportParser: %v len=%d", err, len(prev.Transactions))
	}

	// 1. Select only preview rows 0, 2, 4 (by their exact row.RowIndex values: 1, 3, 5) -> imports 3, skips 2.
	selIndexes := []int{prev.Transactions[0].RowIndex, prev.Transactions[2].RowIndex, prev.Transactions[4].RowIndex}
	resSel, err := v.ExecuteImportParserRows(bud.ID, "", script, acc.ID, "five.csv", b64, true, selIndexes)
	if err != nil {
		t.Fatalf("ExecuteImportParserRows([0,2,4]): %v", err)
	}
	if resSel.ImportedCount != 3 || resSel.SkippedCount != 2 {
		t.Fatalf("expected 3 imported / 2 skipped, got %d / %d", resSel.ImportedCount, resSel.SkippedCount)
	}
	wantPayees := []string{"Row Zero", "Row Two", "Row Four"}
	for i, w := range wantPayees {
		if resSel.Transactions[i].PayeeName != w {
			t.Fatalf("tx[%d] = %q, want %q", i, resSel.Transactions[i].PayeeName, w)
		}
	}

	// 2. Empty selection with skipDuplicates=true imports the remaining 2 rows (and skips the 3 already imported).
	resAll, err := v.ExecuteImportParserRows(bud.ID, "", script, acc.ID, "five.csv", b64, true, nil)
	if err != nil {
		t.Fatalf("ExecuteImportParserRows(nil): %v", err)
	}
	if resAll.ImportedCount != 2 || resAll.SkippedCount != 3 {
		t.Fatalf("expected remaining 2 imported / 3 dup-skipped, got %d / %d", resAll.ImportedCount, resAll.SkippedCount)
	}
}

func TestTokenPairFuzzyMatchAndReconciledAndBulkImportMatches(t *testing.T) {
	// 1. Token-pair & processor-prefix ('*') fuzzy payee matching + negative guards.
	posCases := [][2]string{
		{"Pinduouo", "WEIXIN*Panduo platform Beijing CN"},
		{"Pinduoduo", "WEIXIN*Panduo platform Beijing CN"},
		{"TaoBao", "ALP*Taobao Shanghai CN"},
		{"Mercato", "PAY*Mercato Online City"},
		{"Mercato", "PAY*Merkato Online City"},
	}
	for _, tc := range posCases {
		sc := payeeMatchScore(tc[0], tc[1])
		if sc < importMatchScoreThreshold {
			t.Fatalf("expected match for %q vs %q, got score=%.3f (norm: %q vs %q)",
				tc[0], tc[1], sc, normalizePayeeCore(tc[0]), normalizePayeeCore(tc[1]))
		}
	}
	negCases := [][2]string{
		{"ING", "CITY PARKING"},
		{"TEA", "STEAKHOUSE"},
		{"Pinduoduo", "WEIXIN*OtherShop platform Beijing CN"},
		{"Whole Foods", "Trader Joes"},
		{"Starbucks", "McDonalds"},
		{"Apple Store", "Grocery Store"},
		{"Coffee Shop", "Bus Stop"},
		{"Checking Account", "Bank Transfer to Landlord Account"},
		{"Uber", "User"},
	}
	for _, tc := range negCases {
		sc := payeeMatchScore(tc[0], tc[1])
		if sc >= importMatchScoreThreshold {
			t.Fatalf("expected NO match for %q vs %q, got score=%.3f", tc[0], tc[1], sc)
		}
		scNorm := payeeMatchScoreNormalized(normalizePayeeCore(tc[0]), normalizePayeeCore(tc[1]))
		if scNorm >= importMatchScoreThreshold {
			t.Fatalf("expected NO normalized match for %q vs %q, got score=%.3f", tc[0], tc[1], scNorm)
		}
	}

	// 2. Live vault test: matching against Reconciled transactions + BulkApproveImportMatches + BulkRejectImportMatches.
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "bulk-match"+VaultExtension), "test-passphrase-123")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Card", "CreditCard", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	mc, err := v.CreateMasterCategory(bud.ID, "Shopping")
	if err != nil {
		t.Fatalf("CreateMasterCategory: %v", err)
	}
	cat, err := v.CreateCategory(bud.ID, mc.ID, "Online")
	if err != nil {
		t.Fatalf("CreateCategory: %v", err)
	}

	// Existing transactions:
	// - tx1: Pinduouo (Reconciled, -15.96)
	// - tx2: TaoBao (Reconciled, -52.74)
	// - tx3: Mercato (Uncleared, -24.50)
	// - tx4: Unrelated (Cleared, -9.99)
	tx1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-05",
		Amount: -15960, PayeeName: "Pinduouo", CategoryID: cat.ID, Cleared: "Reconciled",
	})
	if err != nil {
		t.Fatalf("SaveTransaction tx1: %v", err)
	}
	tx2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-06",
		Amount: -52740, PayeeName: "TaoBao", CategoryID: cat.ID, Cleared: "Reconciled",
	})
	if err != nil {
		t.Fatalf("SaveTransaction tx2: %v", err)
	}
	tx3, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-07",
		Amount: -24500, PayeeName: "Mercato", CategoryID: cat.ID, Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction tx3: %v", err)
	}
	tx4, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-08",
		Amount: -9990, PayeeName: "Coffee Corner", CategoryID: cat.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction tx4: %v", err)
	}

	script := `
def parse(text, filename):
    rows = []
    for line in text.strip().split("\n")[1:]:
        parts = line.split(",")
        rows.append({
            "date": parts[0],
            "amount": float(parts[1]),
            "payee": parts[2],
            "cleared": "Cleared",
            "external_id": parts[3],
        })
    return rows
`
	csv := "date,amount,payee,ext\n" +
		"2026-11-05,-15.96,WEIXIN*Panduo platform Beijing CN,ext-pdd-1\n" +
		"2026-11-06,-52.74,ALP*Taobao Shanghai CN,ext-tb-1\n" +
		"2026-11-07,-24.50,PAY*Mercato Online City,ext-mc-1\n"
	b64 := base64.StdEncoding.EncodeToString([]byte(csv))

	impRes, err := v.ExecuteImportParserRows(bud.ID, "", script, acc.ID, "stmt.csv", b64, true, nil)
	if err != nil {
		t.Fatalf("ExecuteImportParserRows: %v", err)
	}
	if impRes.ImportedCount != 3 || impRes.MatchedCount != 3 {
		t.Fatalf("expected 3 imported / 3 matched, got %d / %d", impRes.ImportedCount, impRes.MatchedCount)
	}

	pending, err := v.ListPendingImportMatches(bud.ID)
	if err != nil {
		t.Fatalf("ListPendingImportMatches: %v", err)
	}
	if len(pending) != 3 {
		t.Fatalf("expected 3 pending matches, got %d", len(pending))
	}
	byTarget := make(map[string]Transaction, 3)
	for _, p := range pending {
		byTarget[p.MatchedTxID] = p
	}
	if byTarget[tx1.ID].ID == "" || byTarget[tx2.ID].ID == "" || byTarget[tx3.ID].ID == "" {
		t.Fatalf("expected matches for tx1, tx2, tx3; got %+v", byTarget)
	}

	// Bulk approve: pass imported side + target side of pair 1 (dedup), target side of pair 2 (Reconciled), plus unrelated tx4.
	approved, err := v.BulkApproveImportMatches(bud.ID, []string{
		byTarget[tx1.ID].ID,
		tx1.ID, // duplicate side of same pair
		tx2.ID, // target side only!
		tx4.ID, // unrelated non-match row
	})
	if err != nil {
		t.Fatalf("BulkApproveImportMatches: %v", err)
	}
	if approved != 2 {
		t.Fatalf("expected 2 approved merges, got %d", approved)
	}

	// Verify tx2 (TaoBao) stayed Reconciled (never downgraded to Cleared) and received external_id "ext-tb-1".
	gotTx2, err := v.GetTransaction(bud.ID, tx2.ID)
	if err != nil {
		t.Fatalf("GetTransaction tx2: %v", err)
	}
	if gotTx2.Cleared != "Reconciled" {
		t.Fatalf("expected tx2 to preserve Reconciled status, got %q", gotTx2.Cleared)
	}
	var extID2 string
	if err := v.db.QueryRow(`SELECT external_id FROM transactions WHERE id = ?`, tx2.ID).Scan(&extID2); err != nil {
		t.Fatalf("query tx2 external_id: %v", err)
	}
	if extID2 != "ext-tb-1" {
		t.Fatalf("expected tx2 external_id = 'ext-tb-1', got %q", extID2)
	}

	// Verify only pair 3 remains pending, then BulkRejectImportMatches via target side tx3.ID.
	pendingAfter, err := v.ListPendingImportMatches(bud.ID)
	if err != nil {
		t.Fatalf("ListPendingImportMatches after approve: %v", err)
	}
	if len(pendingAfter) != 1 || pendingAfter[0].MatchedTxID != tx3.ID {
		t.Fatalf("expected only tx3 pending, got %+v", pendingAfter)
	}

	rejected, err := v.BulkRejectImportMatches(bud.ID, []string{tx3.ID, tx4.ID})
	if err != nil {
		t.Fatalf("BulkRejectImportMatches: %v", err)
	}
	if rejected != 1 {
		t.Fatalf("expected 1 rejected match, got %d", rejected)
	}
	pendingFinal, err := v.ListPendingImportMatches(bud.ID)
	if err != nil {
		t.Fatalf("ListPendingImportMatches final: %v", err)
	}
	if len(pendingFinal) != 0 {
		t.Fatalf("expected 0 pending matches, got %d", len(pendingFinal))
	}

	// 3. BulkUpdateTransactions with AccountID: currency FX recompute, off-budget category clear, transfer counter-leg update, self-transfer skip.
	if err := v.SetFXRate("SGD", 0.75); err != nil {
		t.Fatalf("SetFXRate SGD: %v", err)
	}
	sgdOff, err := v.CreateAccount(bud.ID, "SGD Brokerage", "Investment", "SGD", false, 0)
	if err != nil {
		t.Fatalf("CreateAccount sgdOff: %v", err)
	}
	usdAlt, err := v.CreateAccount(bud.ID, "Alt Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount usdAlt: %v", err)
	}
	// Create a transfer from acc -> usdAlt
	xfer, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-09",
		Amount: -100_000, TransferAccountID: usdAlt.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction transfer: %v", err)
	}

	// Moving tx4 (USD on-budget) -> sgdOff (SGD off-budget) clears category & recomputes FX/base_amount_minor.
	// Moving xfer (acc -> usdAlt) -> usdAlt is skipped (self-transfer); moving xfer -> sgdOff updates counter-leg payee.
	nMoved, err := v.BulkUpdateTransactions(bud.ID, []string{tx4.ID}, BulkTransactionPatch{AccountID: &sgdOff.ID})
	if err != nil {
		t.Fatalf("BulkUpdateTransactions AccountID->sgdOff: %v", err)
	}
	if nMoved != 1 {
		t.Fatalf("expected 1 moved, got %d", nMoved)
	}
	gotTx4, err := v.GetTransaction(bud.ID, tx4.ID)
	if err != nil {
		t.Fatalf("GetTransaction tx4: %v", err)
	}
	if gotTx4.AccountID != sgdOff.ID || gotTx4.CategoryID != "" || gotTx4.FXRate != 0.75 {
		t.Fatalf("unexpected moved tx4: acc=%s cat=%q fx=%v", gotTx4.AccountID, gotTx4.CategoryID, gotTx4.FXRate)
	}
	wantBase := ConvertMinorWithRate(-999, 2, 0.75, 2)
	if gotTx4.BaseAmountMinor != wantBase {
		t.Fatalf("moved tx4 BaseAmountMinor=%d, want %d", gotTx4.BaseAmountMinor, wantBase)
	}

	// Self-transfer move (xfer -> usdAlt) must be skipped cleanly (updated == 0).
	nSelf, err := v.BulkUpdateTransactions(bud.ID, []string{xfer.ID}, BulkTransactionPatch{AccountID: &usdAlt.ID})
	if err != nil {
		t.Fatalf("BulkUpdateTransactions self-transfer: %v", err)
	}
	if nSelf != 0 {
		t.Fatalf("expected self-transfer move to be skipped (0 updated), got %d", nSelf)
	}

	// Moving xfer (acc -> usdAlt) to sgdOff updates counter-leg on usdAlt to point to sgdOff ("Transfer : SGD Brokerage").
	nXfer, err := v.BulkUpdateTransactions(bud.ID, []string{xfer.ID}, BulkTransactionPatch{AccountID: &sgdOff.ID})
	if err != nil {
		t.Fatalf("BulkUpdateTransactions xfer->sgdOff: %v", err)
	}
	if nXfer != 1 {
		t.Fatalf("expected 1 xfer moved, got %d", nXfer)
	}
	gotCounter, err := v.GetTransaction(bud.ID, xfer.TransferTxID)
	if err != nil {
		t.Fatalf("GetTransaction counter: %v", err)
	}
	if gotCounter.TransferAccountID != sgdOff.ID || gotCounter.PayeeName != "Transfer : SGD Brokerage" {
		t.Fatalf("unexpected counter-leg after move: transferAcc=%s payee=%q", gotCounter.TransferAccountID, gotCounter.PayeeName)
	}
}
