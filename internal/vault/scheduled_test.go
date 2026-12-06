package vault

import (
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
)

func TestAdvanceScheduledDateFrequenciesAndMonthEndClamping(t *testing.T) {
	cases := []struct {
		date       string
		freq       string
		wantNext   string
		wantDelete bool
	}{
		{"2026-11-15", "Once", "", true},
		{"2026-11-15", "Never", "", true},
		{"2026-11-15", "Weekly", "2026-11-22", false},
		{"2026-11-15", "EveryOtherWeek", "2026-11-29", false},
		{"2026-01-01", "TwiceAMonth", "2026-01-16", false},
		{"2026-01-16", "TwiceAMonth", "2026-02-01", false},
		{"2026-02-15", "TwiceAMonth", "2026-02-28", false}, // Feb non-leap clamping
		{"2024-02-15", "TwiceAMonth", "2024-02-29", false}, // Feb leap clamping
		{"2026-01-31", "Monthly", "2026-02-28", false},     // Jan 31 -> Feb 28 (NOT Mar 3!)
		{"2024-01-31", "Monthly", "2024-02-29", false},     // Leap year Jan 31 -> Feb 29
		{"2026-01-31", "EveryOtherMonth", "2026-03-31", false},
		{"2026-01-31", "Quarterly", "2026-04-30", false}, // Apr 30 clamping
		{"2026-01-31", "Every3Months", "2026-04-30", false},
		{"2026-08-31", "TwiceAYear", "2027-02-28", false}, // +6 months clamped to Feb 28
		{"2024-02-29", "Yearly", "2025-02-28", false},     // Leap day + 1 year -> Feb 28
	}

	for _, tc := range cases {
		next, del, err := AdvanceScheduledDate(tc.date, tc.freq)
		if err != nil {
			t.Errorf("AdvanceScheduledDate(%q, %q) unexpected error: %v", tc.date, tc.freq, err)
			continue
		}
		if next != tc.wantNext || del != tc.wantDelete {
			t.Errorf("AdvanceScheduledDate(%q, %q) = (%q, %v), want (%q, %v)",
				tc.date, tc.freq, next, del, tc.wantNext, tc.wantDelete)
		}
	}

	if _, _, err := AdvanceScheduledDate("2026-11-15", "BogusFrequency"); err == nil {
		t.Fatal("expected invalid frequency to return error")
	}
	if _, _, err := AdvanceScheduledDate("not-a-date", "Monthly"); err == nil {
		t.Fatal("expected invalid date to return error")
	}
}

func TestScheduledTransactionsCRUDAndEnterNow(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "sched.huey.db"), "sched-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Scheduled Test", "CHF", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(b.ID, "UBS Checking", "Checking", "CHF", true, 5000_000)
	if err != nil {
		t.Fatal(err)
	}
	acc2, err := v.CreateAccount(b.ID, "Savings", "Savings", "CHF", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Fixed")
	if err != nil {
		t.Fatal(err)
	}
	catRent, err := v.CreateCategory(b.ID, mc.ID, "Rent")
	if err != nil {
		t.Fatal(err)
	}

	// Reject invalid frequency
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-01-31", Frequency: "Hourly", Amount: -100_000, PayeeName: "Bad",
	}); err == nil {
		t.Fatal("expected invalid frequency to fail")
	}

	// Create recurring Monthly item on Jan 31 + one-off Once item on Jan 15
	rent, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID:   b.ID,
		AccountID:  acc.ID,
		Date:       "2026-01-31",
		Frequency:  "Monthly",
		Amount:     -2200_000,
		PayeeName:  "Zurich Landlord",
		CategoryID: catRent.ID,
		Memo:       "Monthly rent",
	})
	if err != nil {
		t.Fatalf("SaveScheduledTransaction(rent): %v", err)
	}
	oneOff, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID:   b.ID,
		AccountID:  acc2.ID,
		Date:       "2026-01-15",
		Frequency:  "Once",
		Amount:     500_000,
		PayeeName:  "Tax Refund",
		CategoryID: CatImmediateIncome,
		Memo:       "One-time refund",
	})
	if err != nil {
		t.Fatalf("SaveScheduledTransaction(oneOff): %v", err)
	}

	// List all ordered by date ASC (oneOff Jan 15 first, rent Jan 31 second)
	all, err := v.ListScheduledTransactions(b.ID, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("ListScheduledTransactions(all) = %d err=%v, want 2", len(all), err)
	}
	if all[0].ID != oneOff.ID || all[1].ID != rent.ID {
		t.Fatalf("unexpected ordering: %+v", all)
	}
	if all[0].CategoryName != "Income: Available This Month" || all[1].AccountCurrency != "CHF" {
		t.Fatalf("unexpected hydrated fields: %+v", all)
	}

	// Account-filtered list returns only acc's scheduled items
	accOnly, err := v.ListScheduledTransactions(b.ID, acc.ID)
	if err != nil || len(accOnly) != 1 || accOnly[0].ID != rent.ID {
		t.Fatalf("ListScheduledTransactions(acc) = %+v err=%v", accOnly, err)
	}

	// Update rent amount (-2200 -> -2250)
	updated, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		ID: rent.ID, BudgetID: b.ID, AccountID: acc.ID,
		Date: "2026-01-31", Frequency: "Monthly", Amount: -2250_000,
		PayeeName: "Zurich Landlord", CategoryID: catRent.ID, Memo: "Updated rent",
	})
	if err != nil || updated.Amount != -2250_000 {
		t.Fatalf("update rent failed: %+v err=%v", updated, err)
	}

	// EnterScheduledTransactionNow on Monthly item: posts Uncleared tx AND advances date 2026-01-31 -> 2026-02-28!
	posted, err := v.EnterScheduledTransactionNow(b.ID, rent.ID)
	if err != nil {
		t.Fatalf("EnterScheduledTransactionNow(rent): %v", err)
	}
	if posted.Cleared != "Uncleared" || posted.Amount != -2250_000 || posted.Date != "2026-01-31" {
		t.Fatalf("unexpected posted tx: %+v", posted)
	}
	afterRent, err := v.ListScheduledTransactions(b.ID, acc.ID)
	if err != nil || len(afterRent) != 1 || afterRent[0].Date != "2026-02-28" {
		t.Fatalf("rent scheduled date should have advanced to 2026-02-28, got %+v err=%v", afterRent, err)
	}

	// EnterScheduledTransactionNow on Once item: posts Uncleared tx AND deletes scheduled row!
	postedOnce, err := v.EnterScheduledTransactionNow(b.ID, oneOff.ID)
	if err != nil {
		t.Fatalf("EnterScheduledTransactionNow(oneOff): %v", err)
	}
	if postedOnce.Amount != 500_000 || postedOnce.Cleared != "Uncleared" {
		t.Fatalf("unexpected posted once tx: %+v", postedOnce)
	}
	afterOnce, err := v.ListScheduledTransactions(b.ID, acc2.ID)
	if err != nil || len(afterOnce) != 0 {
		t.Fatalf("Once scheduled item should have been deleted after EnterNow, got %+v err=%v", afterOnce, err)
	}

	// DeleteScheduledTransaction removes remaining rent schedule cleanly
	if err := v.DeleteScheduledTransaction(b.ID, rent.ID); err != nil {
		t.Fatalf("DeleteScheduledTransaction: %v", err)
	}
	remaining, err := v.ListScheduledTransactions(b.ID, "")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 scheduled items after delete, got %+v err=%v", remaining, err)
	}
}

func TestProcessDueScheduledTransactions_TimeTravelAndRace(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "sched-due"+VaultExtension), "sched-due-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Due Test", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(b.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Bills")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(b.ID, mc.ID, "Rent")
	if err != nil {
		t.Fatal(err)
	}

	// Monthly scheduled tx dated 2026-10-01 + Once scheduled tx dated 2026-11-15 + future Monthly dated 2027-02-01.
	monthly, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-01", Frequency: "Monthly",
		Amount: -1500_000, PayeeName: "Landlord", CategoryID: cat.ID, Memo: "Monthly rent",
	})
	if err != nil {
		t.Fatalf("SaveScheduledTransaction monthly: %v", err)
	}
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-11-15", Frequency: "Once",
		Amount: -85_000, PayeeName: "OneTime Fee", CategoryID: cat.ID, Memo: "Annual fee",
	}); err != nil {
		t.Fatalf("SaveScheduledTransaction once: %v", err)
	}
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2027-02-01", Frequency: "Monthly",
		Amount: -50_000, PayeeName: "Future Sub", CategoryID: cat.ID,
	}); err != nil {
		t.Fatalf("SaveScheduledTransaction future: %v", err)
	}

	// Invalid asOfDate rejected.
	if _, err := v.ProcessDueScheduledTransactions(b.ID, "bad-date"); err == nil {
		t.Fatalf("expected invalid asOfDate to fail")
	}

	// Time-travel to 2026-12-06: expect 4 newly posted transactions (10-01, 11-01, 12-01, 11-15).
	posted, err := v.ProcessDueScheduledTransactions(b.ID, "2026-12-06")
	if err != nil {
		t.Fatalf("ProcessDueScheduledTransactions: %v", err)
	}
	if posted != 4 {
		t.Fatalf("posted = %d, want 4", posted)
	}

	txList, err := v.ListTransactions(b.ID, acc.ID, "", "", 50, 0)
	if err != nil {
		t.Fatalf("ListTransactions: %v", err)
	}
	if txList.TotalCount != 4 {
		t.Fatalf("register count = %d, want 4", txList.TotalCount)
	}
	gotDates := make([]string, len(txList.Transactions))
	for i, tx := range txList.Transactions {
		if tx.Cleared != "Uncleared" {
			t.Fatalf("posted tx %s cleared=%q, want Uncleared", tx.ID, tx.Cleared)
		}
		gotDates[i] = tx.Date
	}
	sort.Strings(gotDates)
	wantDates := []string{"2026-10-01", "2026-11-01", "2026-11-15", "2026-12-01"}
	if !reflect.DeepEqual(gotDates, wantDates) {
		t.Fatalf("posted dates = %v, want %v", gotDates, wantDates)
	}

	// Verify Once item deleted and Monthly item advanced to 2027-01-01 (future item untouched at 2027-02-01).
	scheds, err := v.ListScheduledTransactions(b.ID, "")
	if err != nil {
		t.Fatalf("ListScheduledTransactions: %v", err)
	}
	if len(scheds) != 2 {
		t.Fatalf("remaining scheduled len = %d, want 2: %+v", len(scheds), scheds)
	}
	if scheds[0].ID != monthly.ID || scheds[0].Date != "2027-01-01" {
		t.Fatalf("monthly next date = %s (id=%s), want 2027-01-01 (id=%s)", scheds[0].Date, scheds[0].ID, monthly.ID)
	}
	if scheds[1].Date != "2027-02-01" {
		t.Fatalf("future item date = %s, want 2027-02-01", scheds[1].Date)
	}

	// Idempotent re-run: 0 posted, zero duplicates.
	again, err := v.ProcessDueScheduledTransactions(b.ID, "2026-12-06")
	if err != nil {
		t.Fatalf("second ProcessDueScheduledTransactions: %v", err)
	}
	if again != 0 {
		t.Fatalf("second run posted = %d, want 0", again)
	}

	// Concurrent -race calls on 2027-01-01: total posted across all goroutines must be exactly 1.
	var wg sync.WaitGroup
	var mu sync.Mutex
	totalConcurrent := 0
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := v.ProcessDueScheduledTransactions(b.ID, "2027-01-01")
			if err != nil {
				t.Errorf("concurrent ProcessDueScheduledTransactions: %v", err)
				return
			}
			mu.Lock()
			totalConcurrent += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	if totalConcurrent != 1 {
		t.Fatalf("concurrent total posted = %d, want exactly 1", totalConcurrent)
	}
}
