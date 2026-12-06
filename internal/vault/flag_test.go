package vault

import (
	"path/filepath"
	"sync"
	"testing"
)

func TestTransactionAndSubTransactionFlags(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "flags"+VaultExtension), "flag-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Flags", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	otherBud, err := v.CreateBudget("Other", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget other: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	mc, err := v.CreateMasterCategory(bud.ID, "Living")
	if err != nil {
		t.Fatalf("CreateMasterCategory: %v", err)
	}
	catA, err := v.CreateCategory(bud.ID, mc.ID, "Groceries")
	if err != nil {
		t.Fatalf("CreateCategory A: %v", err)
	}
	catB, err := v.CreateCategory(bud.ID, mc.ID, "Dining")
	if err != nil {
		t.Fatalf("CreateCategory B: %v", err)
	}

	// 1. Save regular tx with case-insensitive flag normalization + reject invalid flag
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-05-01", Amount: -10_000,
		PayeeName: "Bad Flag", CategoryID: catA.ID, Flag: "Pink",
	}); err == nil {
		t.Fatalf("expected invalid flag 'Pink' to be rejected")
	}

	tx1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-05-01", Amount: -12_000,
		PayeeName: "Alpha Store", CategoryID: catA.ID, Flag: "red",
	})
	if err != nil {
		t.Fatalf("SaveTransaction tx1: %v", err)
	}
	if tx1.Flag != "Red" {
		t.Fatalf("tx1.Flag = %q, want Red", tx1.Flag)
	}

	tx2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-05-02", Amount: -25_000,
		PayeeName: "Beta Cafe", CategoryID: catB.ID,
	})
	if err != nil {
		t.Fatalf("SaveTransaction tx2: %v", err)
	}

	// 2. Split transaction with independent sub-transaction flags
	txSplit, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-05-03", Amount: -50_000,
		PayeeName: "Supermarket", Flag: "blue",
		SubTransactions: []SubTransaction{
			{CategoryID: catA.ID, Amount: -30_000, Memo: "produce", Flag: "orange"},
			{CategoryID: catB.ID, Amount: -20_000, Memo: "bakery", Flag: ""},
		},
	})
	if err != nil {
		t.Fatalf("SaveTransaction txSplit: %v", err)
	}
	if txSplit.Flag != "Blue" || len(txSplit.SubTransactions) != 2 {
		t.Fatalf("unexpected split save: flag=%q subs=%d", txSplit.Flag, len(txSplit.SubTransactions))
	}
	if txSplit.SubTransactions[0].Flag != "Orange" || txSplit.SubTransactions[1].Flag != "" {
		t.Fatalf("unexpected sub flags on save: %+v", txSplit.SubTransactions)
	}

	// 3. Independent SetSubTransactionFlag (does not touch parent or sibling)
	sub0ID := txSplit.SubTransactions[0].ID
	sub1ID := txSplit.SubTransactions[1].ID
	if err := v.SetSubTransactionFlag(bud.ID, sub1ID, "purple"); err != nil {
		t.Fatalf("SetSubTransactionFlag sub1: %v", err)
	}
	if err := v.SetSubTransactionFlag(bud.ID, sub0ID, "invalid"); err == nil {
		t.Fatalf("expected invalid sub flag to fail")
	}
	if err := v.SetSubTransactionFlag(otherBud.ID, sub1ID, "green"); err == nil {
		t.Fatalf("expected cross-budget SetSubTransactionFlag to fail")
	}
	gotSplit, err := v.GetTransaction(bud.ID, txSplit.ID)
	if err != nil {
		t.Fatalf("GetTransaction txSplit: %v", err)
	}
	if gotSplit.Flag != "Blue" || gotSplit.SubTransactions[0].Flag != "Orange" || gotSplit.SubTransactions[1].Flag != "Purple" {
		t.Fatalf("after SetSubTransactionFlag: parent=%q sub0=%q sub1=%q",
			gotSplit.Flag, gotSplit.SubTransactions[0].Flag, gotSplit.SubTransactions[1].Flag)
	}

	// 4. Single SetTransactionFlag + invalid/cross-budget rejection
	if err := v.SetTransactionFlag(bud.ID, tx2.ID, "green"); err != nil {
		t.Fatalf("SetTransactionFlag tx2: %v", err)
	}
	if err := v.SetTransactionFlag(bud.ID, tx2.ID, "magenta"); err == nil {
		t.Fatalf("expected invalid tx flag to fail")
	}
	if err := v.SetTransactionFlag(otherBud.ID, tx2.ID, "yellow"); err == nil {
		t.Fatalf("expected cross-budget SetTransactionFlag to fail")
	}
	got2, _ := v.GetTransaction(bud.ID, tx2.ID)
	if got2.Flag != "Green" {
		t.Fatalf("tx2.Flag = %q, want Green", got2.Flag)
	}

	// 5. Search: flag:red, flag:purple (via sub-tx!), flag:any, flag:none, -flag:red
	assertSearchCount := func(q string, want int) {
		t.Helper()
		res, err := v.ListTransactions(bud.ID, "", q, "", 50, 0)
		if err != nil {
			t.Fatalf("ListTransactions(%q): %v", q, err)
		}
		if res.TotalCount != want {
			t.Fatalf("search %q: got %d, want %d", q, res.TotalCount, want)
		}
	}
	assertSearchCount("flag:red", 1)
	assertSearchCount("flag:purple", 1) // matches txSplit via sub1!
	assertSearchCount("flag:orange", 1) // matches txSplit via sub0!
	assertSearchCount("flag:yellow", 0)
	assertSearchCount("flag:any", 3)
	assertSearchCount("flag:none", 0)
	assertSearchCount("-flag:red", 2)

	// 6. BulkUpdateTransactions Flag set + clear + invalid rollback
	yellow := "yellow"
	if n, err := v.BulkUpdateTransactions(bud.ID, []string{tx1.ID, tx2.ID}, BulkTransactionPatch{Flag: &yellow}); err != nil || n != 2 {
		t.Fatalf("BulkUpdateTransactions yellow: n=%d err=%v", n, err)
	}
	assertSearchCount("flag:yellow", 2)

	empty := ""
	if n, err := v.BulkUpdateTransactions(bud.ID, []string{tx1.ID, tx2.ID}, BulkTransactionPatch{Flag: &empty}); err != nil || n != 2 {
		t.Fatalf("BulkUpdateTransactions clear: n=%d err=%v", n, err)
	}
	assertSearchCount("flag:none", 2)
	assertSearchCount("flag:any", 1) // only txSplit still has flags

	bad := "Chartreuse"
	if _, err := v.BulkUpdateTransactions(bud.ID, []string{tx1.ID}, BulkTransactionPatch{Flag: &bad}); err == nil {
		t.Fatalf("expected invalid bulk flag to fail")
	}

	// 7. Concurrent -race flagging on parent & sub-transactions
	colors := []string{"Red", "Orange", "Yellow", "Green", "Blue", "Purple", ""}
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				c := colors[(worker+i)%len(colors)]
				switch (worker + i) % 3 {
				case 0:
					_ = v.SetTransactionFlag(bud.ID, tx1.ID, c)
				case 1:
					_ = v.SetSubTransactionFlag(bud.ID, sub0ID, c)
				case 2:
					_, _ = v.ListTransactions(bud.ID, "", "flag:any", "", 20, 0)
				}
			}
		}(g)
	}
	wg.Wait()
}
