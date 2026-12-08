package vault

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestCategorySavingsAnalyticsAndToggle(t *testing.T) {
	t.Setenv(EnvDisableLiveFX, "1")
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "savings.huey.db"), "test-pass-savings")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Personal", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	mcLiving, err := v.CreateMasterCategory(bud.ID, "Living")
	if err != nil {
		t.Fatalf("CreateMasterCategory Living: %v", err)
	}
	mcWealth, err := v.CreateMasterCategory(bud.ID, "Wealth Building")
	if err != nil {
		t.Fatalf("CreateMasterCategory Wealth: %v", err)
	}

	catGroceries, err := v.CreateCategory(bud.ID, mcLiving.ID, "Groceries")
	if err != nil {
		t.Fatalf("CreateCategory Groceries: %v", err)
	}
	catDining, err := v.CreateCategory(bud.ID, mcLiving.ID, "Dining")
	if err != nil {
		t.Fatalf("CreateCategory Dining: %v", err)
	}
	catETF, err := v.CreateCategory(bud.ID, mcWealth.ID, "ETF Investing")
	if err != nil {
		t.Fatalf("CreateCategory ETF: %v", err)
	}
	catEmergency, err := v.CreateCategory(bud.ID, mcWealth.ID, "Emergency Fund")
	if err != nil {
		t.Fatalf("CreateCategory Emergency: %v", err)
	}

	// Income: +$10,000
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-01",
		Amount:     10_000_000,
		PayeeName:  "Employer",
		CategoryID: CatImmediateIncome,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction income: %v", err)
	}

	// Regular expense: -$1,500 Groceries
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-05",
		Amount:     -1_500_000,
		PayeeName:  "Whole Foods",
		CategoryID: catGroceries.ID,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction groceries: %v", err)
	}

	// Regular outflow in ETF Investing: -$2,000
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-10",
		Amount:     -2_000_000,
		PayeeName:  "Vanguard",
		CategoryID: catETF.ID,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction ETF: %v", err)
	}

	// Refund / inflow in ETF Investing: +$200 (must also be excluded when is_savings = true so it doesn't reduce normal expenses)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-12",
		Amount:     200_000,
		PayeeName:  "Vanguard",
		CategoryID: catETF.ID,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction ETF refund: %v", err)
	}

	// Split transaction: -$1,000 total -> -$600 Dining (Bistro), -$400 Emergency Fund (Treasury Direct)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-15",
		Amount:     -1_000_000,
		PayeeName:  "Split Parent",
		CategoryID: CatSplit,
		Cleared:    "Cleared",
		SubTransactions: []SubTransaction{
			{
				CategoryID: catDining.ID,
				PayeeName:  "Bistro",
				Amount:     -600_000,
			},
			{
				CategoryID: catEmergency.ID,
				PayeeName:  "Treasury Direct",
				Amount:     -400_000,
			},
		},
	}); err != nil {
		t.Fatalf("SaveTransaction split: %v", err)
	}

	// 1. Baseline (is_savings = false for all categories)
	repBefore, err := v.GetReportContext(context.Background(), bud.ID, "2026-03", "2026-03")
	if err != nil {
		t.Fatalf("GetReportContext baseline: %v", err)
	}
	if repBefore.TotalIncome != 10_000_000 {
		t.Fatalf("baseline TotalIncome = %d, want 10000000", repBefore.TotalIncome)
	}
	if repBefore.TotalExpense != 4_300_000 {
		t.Fatalf("baseline TotalExpense = %d, want 4300000", repBefore.TotalExpense)
	}
	if repBefore.NetSavings != 5_700_000 {
		t.Fatalf("baseline NetSavings = %d, want 5700000", repBefore.NetSavings)
	}
	if repBefore.SavingsRate != 57.0 {
		t.Fatalf("baseline SavingsRate = %v, want 57.0", repBefore.SavingsRate)
	}
	if len(repBefore.CategorySpending) != 2 {
		t.Fatalf("baseline CategorySpending len = %d, want 2: %+v", len(repBefore.CategorySpending), repBefore.CategorySpending)
	}
	if len(repBefore.TopPayees) != 4 {
		t.Fatalf("baseline TopPayees len = %d, want 4: %+v", len(repBefore.TopPayees), repBefore.TopPayees)
	}

	// 2. Mark ETF Investing and Emergency Fund as Savings
	if err := v.SetCategorySavings(bud.ID, catETF.ID, true); err != nil {
		t.Fatalf("SetCategorySavings ETF true: %v", err)
	}
	if err := v.SetCategorySavings(bud.ID, catEmergency.ID, true); err != nil {
		t.Fatalf("SetCategorySavings Emergency true: %v", err)
	}

	repSavings, err := v.GetReportContext(context.Background(), bud.ID, "2026-03", "2026-03")
	if err != nil {
		t.Fatalf("GetReportContext savings: %v", err)
	}
	if repSavings.TotalIncome != 10_000_000 {
		t.Fatalf("savings TotalIncome = %d, want 10000000", repSavings.TotalIncome)
	}
	if repSavings.TotalExpense != 2_100_000 {
		t.Fatalf("savings TotalExpense = %d, want 2100000 (Groceries 1500 + Dining 600)", repSavings.TotalExpense)
	}
	if repSavings.NetSavings != 7_900_000 {
		t.Fatalf("savings NetSavings = %d, want 7900000", repSavings.NetSavings)
	}
	if repSavings.SavingsRate != 79.0 {
		t.Fatalf("savings SavingsRate = %v, want 79.0", repSavings.SavingsRate)
	}

	// CategorySpending must contain ONLY "Living" at 100.0%, and must NOT leak savings outflows into "__uncategorized__"
	if len(repSavings.CategorySpending) != 1 {
		t.Fatalf("savings CategorySpending len = %d, want 1: %+v", len(repSavings.CategorySpending), repSavings.CategorySpending)
	}
	if repSavings.CategorySpending[0].ID != mcLiving.ID || repSavings.CategorySpending[0].Amount != 2_100_000 || repSavings.CategorySpending[0].Percentage != 100.0 {
		t.Fatalf("unexpected CategorySpending[0]: %+v", repSavings.CategorySpending[0])
	}

	// TopPayees must contain ONLY Whole Foods ($1,500, 71.4%) and Bistro ($600, 28.6%)
	if len(repSavings.TopPayees) != 2 {
		t.Fatalf("savings TopPayees len = %d, want 2: %+v", len(repSavings.TopPayees), repSavings.TopPayees)
	}
	if repSavings.TopPayees[0].Name != "Whole Foods" || repSavings.TopPayees[0].Amount != 1_500_000 || repSavings.TopPayees[0].Percentage != 71.4 {
		t.Fatalf("unexpected TopPayees[0]: %+v", repSavings.TopPayees[0])
	}
	if repSavings.TopPayees[1].Name != "Bistro" || repSavings.TopPayees[1].Amount != 600_000 || repSavings.TopPayees[1].Percentage != 28.6 {
		t.Fatalf("unexpected TopPayees[1]: %+v", repSavings.TopPayees[1])
	}

	// 3. Unmark is_savings = false and verify immediate restoration to Expenses
	if err := v.SetCategorySavings(bud.ID, catETF.ID, false); err != nil {
		t.Fatalf("SetCategorySavings ETF false: %v", err)
	}
	if err := v.SetCategorySavings(bud.ID, catEmergency.ID, false); err != nil {
		t.Fatalf("SetCategorySavings Emergency false: %v", err)
	}

	repRestored, err := v.GetReportContext(context.Background(), bud.ID, "2026-03", "2026-03")
	if err != nil {
		t.Fatalf("GetReportContext restored: %v", err)
	}
	if repRestored.TotalExpense != repBefore.TotalExpense ||
		repRestored.NetSavings != repBefore.NetSavings ||
		repRestored.SavingsRate != repBefore.SavingsRate ||
		len(repRestored.CategorySpending) != len(repBefore.CategorySpending) ||
		len(repRestored.TopPayees) != len(repBefore.TopPayees) {
		t.Fatalf("restored report mismatch:\ngot:  %+v\nwant: %+v", repRestored, repBefore)
	}
}

func TestCategorySavingsBudgetEnvelopeInvariant(t *testing.T) {
	t.Setenv(EnvDisableLiveFX, "1")
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "envelope.huey.db"), "test-pass-env")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Envelope", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-01",
		Amount:     5_000_000,
		PayeeName:  "Employer",
		CategoryID: CatImmediateIncome,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction income: %v", err)
	}
	mc, err := v.CreateMasterCategory(bud.ID, "Core")
	if err != nil {
		t.Fatalf("CreateMasterCategory: %v", err)
	}
	catRent, _ := v.CreateCategory(bud.ID, mc.ID, "Rent")
	catSav, _ := v.CreateCategory(bud.ID, mc.ID, "Index Funds")

	if err := v.SetCategorySavings(bud.ID, catSav.ID, true); err != nil {
		t.Fatalf("SetCategorySavings: %v", err)
	}

	// Budget $1,500 to Rent and $2,000 to Index Funds
	if err := v.SetCategoryBudget(bud.ID, "2026-03", catRent.ID, 1_500_000); err != nil {
		t.Fatalf("SetCategoryBudget Rent: %v", err)
	}
	if err := v.SetCategoryBudget(bud.ID, "2026-03", catSav.ID, 2_000_000); err != nil {
		t.Fatalf("SetCategoryBudget Index Funds: %v", err)
	}

	// Spend $1,500 on Rent and transfer/contribute $1,200 to Index Funds
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-02",
		Amount:     -1_500_000,
		PayeeName:  "Landlord",
		CategoryID: catRent.ID,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction Rent: %v", err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-03",
		Amount:     -1_200_000,
		PayeeName:  "Vanguard",
		CategoryID: catSav.ID,
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction Index Funds: %v", err)
	}

	// On-budget cash = 5000 - 1500 - 1200 = $2,300 (2_300_000 milliunits)
	const expectedOnBudgetCash int64 = 2_300_000

	bm, err := v.GetBudgetMonth(bud.ID, "2026-03")
	if err != nil {
		t.Fatalf("GetBudgetMonth: %v", err)
	}
	if bm.ToBeBudgeted+bm.TotalAvailable != expectedOnBudgetCash {
		t.Fatalf("envelope identity violated: ToBeBudgeted(%d) + TotalAvailable(%d) = %d, want %d",
			bm.ToBeBudgeted, bm.TotalAvailable, bm.ToBeBudgeted+bm.TotalAvailable, expectedOnBudgetCash)
	}
	savRow := findCatRow(t, bm, catSav.ID)
	if !savRow.IsSavings {
		t.Fatalf("expected IsSavings=true on BudgetMonth row for %s", catSav.Name)
	}
	if savRow.Available != 800_000 {
		t.Fatalf("savings category Available = %d, want 800000", savRow.Available)
	}
	rentRow := findCatRow(t, bm, catRent.ID)
	if rentRow.IsSavings {
		t.Fatalf("expected IsSavings=false on BudgetMonth row for %s", catRent.Name)
	}
}

func TestCategorySavingsPersistenceMigrationAndErrors(t *testing.T) {
	t.Setenv(EnvDisableLiveFX, "1")
	dir := t.TempDir()
	vp := filepath.Join(dir, "persist.huey.db")
	pass := "test-pass-persist"

	v, err := Create(vp, pass)
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	bud, err := v.CreateBudget("Persist", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	mc, err := v.CreateMasterCategory(bud.ID, "Savings")
	if err != nil {
		t.Fatalf("CreateMasterCategory: %v", err)
	}
	cat, err := v.CreateCategory(bud.ID, mc.ID, "Retirement")
	if err != nil {
		t.Fatalf("CreateCategory: %v", err)
	}

	// Validation errors
	if err := v.SetCategorySavings(bud.ID, "", true); err == nil {
		t.Fatalf("expected error for empty categoryID")
	}
	if err := v.SetCategorySavings(bud.ID, "nonexistent-cat", true); err == nil {
		t.Fatalf("expected error for nonexistent categoryID")
	}
	if err := v.SetCategorySavings("wrong-budget", cat.ID, true); err == nil {
		t.Fatalf("expected error for mismatched budgetID")
	}

	if err := v.SetCategorySavings(bud.ID, cat.ID, true); err != nil {
		t.Fatalf("SetCategorySavings: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close vault: %v", err)
	}

	// Locked vault returns ErrVaultLocked
	if err := v.SetCategorySavings(bud.ID, cat.ID, false); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("expected ErrVaultLocked on closed vault, got %v", err)
	}

	// Reopen and verify persistence
	v2, err := Open(vp, pass)
	if err != nil {
		t.Fatalf("Reopen vault: %v", err)
	}
	groups, err := v2.ListCategoryGroups(bud.ID)
	if err != nil {
		t.Fatalf("ListCategoryGroups after reopen: %v", err)
	}
	found := false
	for _, g := range groups {
		for _, c := range g.Categories {
			if c.ID == cat.ID {
				found = true
				if !c.IsSavings {
					t.Fatalf("expected IsSavings=true after reopen")
				}
			}
		}
	}
	if !found {
		t.Fatalf("category %s not found after reopen", cat.ID)
	}

	// Simulate an existing current-schema vault missing categories.is_savings and verify ensureSchemaMigrations upgrades it.
	if _, err := v2.db.Exec(`ALTER TABLE categories DROP COLUMN is_savings`); err != nil {
		t.Fatalf("DROP COLUMN is_savings: %v", err)
	}
	if err := v2.Close(); err != nil {
		t.Fatalf("Close v2: %v", err)
	}

	v3, err := Open(vp, pass)
	if err != nil {
		t.Fatalf("Reopen vault after dropping is_savings: %v", err)
	}
	defer v3.Close()
	if _, err := v3.ListCategoryGroups(bud.ID); err != nil {
		t.Fatalf("ListCategoryGroups after migration failed: %v", err)
	}
	if err := v3.SetCategorySavings(bud.ID, cat.ID, true); err != nil {
		t.Fatalf("SetCategorySavings after migration failed: %v", err)
	}
}

func TestCategorySavingsConcurrentRace(t *testing.T) {
	t.Setenv(EnvDisableLiveFX, "1")
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "race.huey.db"), "test-pass-race")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Race", "USD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 1_000_000)
	mc, _ := v.CreateMasterCategory(bud.ID, "Group")
	cat, _ := v.CreateCategory(bud.ID, mc.ID, "Brokerage")
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-10",
		Amount:     -250_000,
		PayeeName:  "IBKR",
		CategoryID: cat.ID,
		Cleared:    "Cleared",
	})

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = v.SetCategorySavings(bud.ID, cat.ID, (id+j)%2 == 0)
				if _, err := v.GetReportContext(context.Background(), bud.ID, "2026-03", "2026-03"); err != nil {
					t.Errorf("GetReportContext race error: %v", err)
				}
				if _, err := v.GetBudgetMonth(bud.ID, "2026-03"); err != nil {
					t.Errorf("GetBudgetMonth race error: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}
