package vault

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func int64Ptr(v int64) *int64 { return &v }

func findCatRow(t *testing.T, view *BudgetMonthView, catID string) CategoryBudgetRow {
	t.Helper()
	for _, g := range view.Groups {
		for _, c := range g.Categories {
			if c.CategoryID == catID {
				return c
			}
		}
	}
	t.Fatalf("category %q not found in BudgetMonthView", catID)
	return CategoryBudgetRow{}
}

func TestTargetBudgetAndAutoBudgetCoreAndEdgeCases(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "target.huey.db"), "test-pass-1234")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 10000_000)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	mcActive, err := v.CreateMasterCategory(bud.ID, "Living")
	if err != nil {
		t.Fatalf("CreateMasterCategory: %v", err)
	}
	mcHidden, err := v.CreateMasterCategory(bud.ID, "Archived Group")
	if err != nil {
		t.Fatalf("CreateMasterCategory hidden: %v", err)
	}
	if err := v.UpdateMasterCategory(bud.ID, mcHidden.ID, mcHidden.Name, true); err != nil {
		t.Fatalf("Hide master category: %v", err)
	}

	catGroceries, _ := v.CreateCategory(bud.ID, mcActive.ID, "Groceries")
	catDining, _ := v.CreateCategory(bud.ID, mcActive.ID, "Dining")
	catOverfunded, _ := v.CreateCategory(bud.ID, mcActive.ID, "Overfunded")
	catOverspentNorm, _ := v.CreateCategory(bud.ID, mcActive.ID, "Overspent Normal")
	catOverspentConf, _ := v.CreateCategory(bud.ID, mcActive.ID, "Overspent Confined")
	catZeroTarget, _ := v.CreateCategory(bud.ID, mcActive.ID, "Zero Target")
	catUntargeted, _ := v.CreateCategory(bud.ID, mcActive.ID, "Untargeted Manual")
	catHiddenSub, _ := v.CreateCategory(bud.ID, mcActive.ID, "Hidden Sub")
	_ = v.UpdateCategory(bud.ID, catHiddenSub.ID, catHiddenSub.Name, true)
	catInHiddenGroup, _ := v.CreateCategory(bud.ID, mcHidden.ID, "In Hidden Group")

	// Validation checks
	if err := v.SetCategoryTarget(bud.ID, catGroceries.ID, int64Ptr(-1000)); err == nil {
		t.Fatalf("expected error for negative target")
	}
	if err := v.SetCategoryTarget(bud.ID, "nonexistent", int64Ptr(100_000)); err == nil {
		t.Fatalf("expected error for nonexistent category")
	}
	if _, err := v.AutoBudgetMonth(bud.ID, "bad-month"); err == nil {
		t.Fatalf("expected error for invalid month")
	}

	// Set targets
	if err := v.SetCategoryTarget(bud.ID, catGroceries.ID, int64Ptr(1200_000)); err != nil {
		t.Fatalf("SetCategoryTarget groceries: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catDining.ID, int64Ptr(1200_000)); err != nil {
		t.Fatalf("SetCategoryTarget dining: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catOverfunded.ID, int64Ptr(1200_000)); err != nil {
		t.Fatalf("SetCategoryTarget overfunded: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catOverspentNorm.ID, int64Ptr(1200_000)); err != nil {
		t.Fatalf("SetCategoryTarget overspent norm: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catOverspentConf.ID, int64Ptr(1200_000)); err != nil {
		t.Fatalf("SetCategoryTarget overspent conf: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catZeroTarget.ID, int64Ptr(0)); err != nil {
		t.Fatalf("SetCategoryTarget zero: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catHiddenSub.ID, int64Ptr(500_000)); err != nil {
		t.Fatalf("SetCategoryTarget hidden sub: %v", err)
	}
	if err := v.SetCategoryTarget(bud.ID, catInHiddenGroup.ID, int64Ptr(500_000)); err != nil {
		t.Fatalf("SetCategoryTarget hidden group cat: %v", err)
	}

	// Verify ListCategoryGroups returns targets properly
	groups, err := v.ListCategoryGroups(bud.ID)
	if err != nil {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	foundGroc := false
	foundUntargeted := false
	for _, g := range groups {
		for _, c := range g.Categories {
			if c.ID == catGroceries.ID {
				foundGroc = true
				if c.TargetAmount == nil || *c.TargetAmount != 1200_000 {
					t.Fatalf("groceries target = %v, want 1200000", c.TargetAmount)
				}
			}
			if c.ID == catUntargeted.ID {
				foundUntargeted = true
				if c.TargetAmount != nil {
					t.Fatalf("untargeted target = %v, want nil", c.TargetAmount)
				}
			}
		}
	}
	if !foundGroc || !foundUntargeted {
		t.Fatalf("missing expected categories in ListCategoryGroups")
	}

	// Set up November 2026 state:
	// 1. Groceries: budgeted $1000, spent $700 -> Nov leftover = $300
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catGroceries.ID, 1000_000)
	_, err = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-10",
		Amount: -700_000, PayeeName: "Market", CategoryID: catGroceries.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction nov groceries: %v", err)
	}

	// 2. Dining: budgeted $1000, spent $700 -> Nov leftover = $300.
	//    AND Dec spent $100 BEFORE clicking Auto!
	//    AND Dec has an existing manual allocation of $500 before clicking Auto!
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catDining.ID, 1000_000)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-12",
		Amount: -700_000, PayeeName: "Bistro", CategoryID: catDining.ID, Cleared: "Cleared",
	})
	_ = v.SetCategoryBudget(bud.ID, "2026-12", catDining.ID, 500_000)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-12-02",
		Amount: -100_000, PayeeName: "Cafe", CategoryID: catDining.ID, Cleared: "Cleared",
	})

	// 3. Overfunded: Nov budgeted $1500, no spend -> Nov leftover = $1500 (>= target $1200)
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catOverfunded.ID, 1500_000)

	// 4. Overspent Normal: Nov budgeted $100, spent $300 -> Nov avail = -$200 (default carryover resets to 0 in Dec)
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catOverspentNorm.ID, 100_000)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-15",
		Amount: -300_000, PayeeName: "Shop", CategoryID: catOverspentNorm.ID, Cleared: "Cleared",
	})

	// 5. Overspent Confined (Red Arrow): Nov budgeted $100, spent $300, Confined -> carries -$200 into Dec
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catOverspentConf.ID, 100_000)
	_ = v.SetOverspendingHandling(bud.ID, "2026-11", catOverspentConf.ID, "Confined")
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-16",
		Amount: -300_000, PayeeName: "Shop2", CategoryID: catOverspentConf.ID, Cleared: "Cleared",
	})

	// 6. Zero Target with confined -$200 in Nov -> Auto should allocate $200 to reach $0
	_ = v.SetOverspendingHandling(bud.ID, "2026-11", catZeroTarget.ID, "Confined")
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-17",
		Amount: -200_000, PayeeName: "Fee", CategoryID: catZeroTarget.ID, Cleared: "Cleared",
	})

	// 7. Untargeted Manual: manually budgeted $450 in Dec -> Auto MUST NOT touch it
	_ = v.SetCategoryBudget(bud.ID, "2026-12", catUntargeted.ID, 450_000)

	// 8. Confined handling set on Dec Groceries should be preserved by Auto
	_ = v.SetOverspendingHandling(bud.ID, "2026-12", catGroceries.ID, "Confined")

	// Run AutoBudgetMonth for 2026-12
	res, err := v.AutoBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("AutoBudgetMonth 2026-12: %v", err)
	}
	if res.Month != "2026-12" {
		t.Fatalf("res.Month = %q, want 2026-12", res.Month)
	}
	if res.UpdatedCount != 6 {
		t.Fatalf("res.UpdatedCount = %d, want 6", res.UpdatedCount)
	}
	if res.SkippedCount != 1 {
		t.Fatalf("res.SkippedCount = %d, want 1", res.SkippedCount)
	}
	// Expected allocations:
	// Groceries: 1200 - 300 = 900
	// Dining: 1200 - 300 = 900 (Dec -$100 expense does NOT increase allocation; overwrites $500 manual)
	// Overfunded: 1200 - 1500 = -300 (pulls $300 excess back to To Be Budgeted so Balance == Target $1200)
	// OverspentNorm: 1200 - 0 = 1200
	// OverspentConf: 1200 - (-200) = 1400
	// ZeroTarget: 0 - (-200) = 200
	// Sum = 4300
	if res.TotalAllocated != 4300_000 {
		t.Fatalf("res.TotalAllocated = %d, want 4300000", res.TotalAllocated)
	}

	decView, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth 2026-12: %v", err)
	}

	groc := findCatRow(t, decView, catGroceries.ID)
	if groc.Budgeted != 900_000 || groc.Available != 1200_000 {
		t.Fatalf("Groceries Dec: budgeted=%d avail=%d, want budgeted=900000 avail=1200000", groc.Budgeted, groc.Available)
	}
	if groc.OverspendingHandling != "Confined" {
		t.Fatalf("Groceries Dec overspendingHandling = %q, want Confined preserved", groc.OverspendingHandling)
	}
	if groc.TargetAmount == nil || *groc.TargetAmount != 1200_000 {
		t.Fatalf("Groceries TargetAmount = %v, want 1200000", groc.TargetAmount)
	}

	dining := findCatRow(t, decView, catDining.ID)
	if dining.Budgeted != 900_000 || dining.Activity != -100_000 || dining.Available != 1100_000 {
		t.Fatalf("Dining Dec: budgeted=%d act=%d avail=%d, want 900000 / -100000 / 1100000", dining.Budgeted, dining.Activity, dining.Available)
	}

	overf := findCatRow(t, decView, catOverfunded.ID)
	if overf.Budgeted != -300_000 || overf.Available != 1200_000 {
		t.Fatalf("Overfunded Dec: budgeted=%d avail=%d, want -300000 / 1200000", overf.Budgeted, overf.Available)
	}

	osNorm := findCatRow(t, decView, catOverspentNorm.ID)
	if osNorm.Budgeted != 1200_000 || osNorm.Available != 1200_000 {
		t.Fatalf("OverspentNorm Dec: budgeted=%d avail=%d, want 1200000 / 1200000", osNorm.Budgeted, osNorm.Available)
	}

	osConf := findCatRow(t, decView, catOverspentConf.ID)
	if osConf.Budgeted != 1400_000 || osConf.Available != 1200_000 {
		t.Fatalf("OverspentConf Dec: budgeted=%d avail=%d, want 1400000 / 1200000", osConf.Budgeted, osConf.Available)
	}

	zeroT := findCatRow(t, decView, catZeroTarget.ID)
	if zeroT.Budgeted != 200_000 || zeroT.Available != 0 {
		t.Fatalf("ZeroTarget Dec: budgeted=%d avail=%d, want 200000 / 0", zeroT.Budgeted, zeroT.Available)
	}

	untargeted := findCatRow(t, decView, catUntargeted.ID)
	if untargeted.Budgeted != 450_000 {
		t.Fatalf("Untargeted Dec budgeted = %d, want 450000 untouched", untargeted.Budgeted)
	}
	if untargeted.TargetAmount != nil {
		t.Fatalf("Untargeted TargetAmount = %v, want nil", untargeted.TargetAmount)
	}

	hiddenSub := findCatRow(t, decView, catHiddenSub.ID)
	if hiddenSub.Budgeted != 0 {
		t.Fatalf("Hidden sub category should be skipped by Auto, got budgeted=%d", hiddenSub.Budgeted)
	}
	hiddenGrpCat := findCatRow(t, decView, catInHiddenGroup.ID)
	if hiddenGrpCat.Budgeted != 0 {
		t.Fatalf("Category in hidden group should be skipped by Auto, got budgeted=%d", hiddenGrpCat.Budgeted)
	}

	// Idempotency: running AutoBudgetMonth again for 2026-12 produces identical allocations
	res2, err := v.AutoBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("AutoBudgetMonth idempotent: %v", err)
	}
	if res2.TotalAllocated != res.TotalAllocated {
		t.Fatalf("idempotent TotalAllocated = %d, want %d", res2.TotalAllocated, res.TotalAllocated)
	}

	// Multi-month rollover: run Auto for 2027-01
	// Dining ended Dec at $1100 -> Jan should allocate $100 to reach $1200.
	// Groceries ended Dec at $1200 -> Jan should allocate $0.
	if _, err := v.AutoBudgetMonth(bud.ID, "2027-01"); err != nil {
		t.Fatalf("AutoBudgetMonth 2027-01: %v", err)
	}
	janView, err := v.GetBudgetMonth(bud.ID, "2027-01")
	if err != nil {
		t.Fatalf("GetBudgetMonth 2027-01: %v", err)
	}
	if r := findCatRow(t, janView, catDining.ID); r.Budgeted != 100_000 || r.Available != 1200_000 {
		t.Fatalf("Dining Jan: budgeted=%d avail=%d, want 100000 / 1200000", r.Budgeted, r.Available)
	}
	if r := findCatRow(t, janView, catGroceries.ID); r.Budgeted != 0 || r.Available != 1200_000 {
		t.Fatalf("Groceries Jan: budgeted=%d avail=%d, want 0 / 1200000", r.Budgeted, r.Available)
	}

	// Clear target on Dining -> Auto for 2027-02 should leave Dining's manual allocation untouched
	if err := v.SetCategoryTarget(bud.ID, catDining.ID, nil); err != nil {
		t.Fatalf("Clear target: %v", err)
	}
	_ = v.SetCategoryBudget(bud.ID, "2027-02", catDining.ID, 333_000)
	if _, err := v.AutoBudgetMonth(bud.ID, "2027-02"); err != nil {
		t.Fatalf("AutoBudgetMonth 2027-02: %v", err)
	}
	febView, err := v.GetBudgetMonth(bud.ID, "2027-02")
	if err != nil {
		t.Fatalf("GetBudgetMonth 2027-02: %v", err)
	}
	if r := findCatRow(t, febView, catDining.ID); r.TargetAmount != nil || r.Budgeted != 333_000 {
		t.Fatalf("Cleared target Dining Feb: target=%v budgeted=%d, want nil / 333000", r.TargetAmount, r.Budgeted)
	}
}

func TestTargetBudgetSetBaseCurrencyAndRekeyAndMigration(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "migrate-target.huey.db")
	v, err := Create(vaultPath, "pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	bud, err := v.CreateBudget("FX Budget", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	mc, _ := v.CreateMasterCategory(bud.ID, "Main")
	cWithTarget, _ := v.CreateCategory(bud.ID, mc.ID, "Rent")
	cNoTarget, _ := v.CreateCategory(bud.ID, mc.ID, "Misc")

	if err := v.SetCategoryTarget(bud.ID, cWithTarget.ID, int64Ptr(1000_000)); err != nil {
		t.Fatalf("SetCategoryTarget: %v", err)
	}

	// Set exact FX rate: 1 SGD = 0.50 USD => switching USD -> SGD doubles numeric amounts (1000 USD -> 2000 SGD)
	if err := v.SetFXRate("SGD", 0.5); err != nil {
		t.Fatalf("SetFXRate: %v", err)
	}
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("SetBaseCurrency: %v", err)
	}

	view, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth after FX: %v", err)
	}
	rent := findCatRow(t, view, cWithTarget.ID)
	if rent.TargetAmount == nil || *rent.TargetAmount != 2000_000 {
		t.Fatalf("Rent target after USD->SGD = %v, want 2000000", rent.TargetAmount)
	}
	misc := findCatRow(t, view, cNoTarget.ID)
	if misc.TargetAmount != nil {
		t.Fatalf("Misc target after USD->SGD = %v, want nil", misc.TargetAmount)
	}

	// ChangePassword rekey must preserve target_amount_minor
	if err := v.ChangePassword("pass-1234", "new-pass-5678"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	v2, err := Open(vaultPath, "new-pass-5678")
	if err != nil {
		t.Fatalf("Open after rekey: %v", err)
	}
	defer v2.Close()

	view2, err := v2.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth after rekey: %v", err)
	}
	rent2 := findCatRow(t, view2, cWithTarget.ID)
	if rent2.TargetAmount == nil || *rent2.TargetAmount != 2000_000 {
		t.Fatalf("Rent target after rekey = %v, want 2000000", rent2.TargetAmount)
	}
}

func TestTargetBudgetSchemaV8ToV9Migration(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "v8-legacy.huey.db")
	v, err := Create(vaultPath, "mig-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	bud, _ := v.CreateBudget("Legacy", "USD", false)
	mc, _ := v.CreateMasterCategory(bud.ID, "Group")
	cat, _ := v.CreateCategory(bud.ID, mc.ID, "Groceries")

	// Downgrade categories table to Schema v8 (without target_amount_minor) and set schema_version = '8'.
	db := v.DB()
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable fk: %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE categories_v8 (
			id TEXT PRIMARY KEY,
			budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
			master_category_id TEXT NOT NULL REFERENCES master_categories(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			hidden BOOLEAN NOT NULL DEFAULT 0,
			sortable_index INTEGER NOT NULL DEFAULT 0,
			note TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO categories_v8 (id, budget_id, master_category_id, name, hidden, sortable_index, note)
		SELECT id, budget_id, master_category_id, name, hidden, sortable_index, note FROM categories;
		DROP TABLE categories;
		ALTER TABLE categories_v8 RENAME TO categories;
		UPDATE _huey_meta SET value = '8' WHERE key = 'schema_version';
	`); err != nil {
		t.Fatalf("downgrade to v8: %v", err)
	}
	_ = v.Close()

	// Reopen: must automatically migrate to Schema v9 and add target_amount_minor.
	v2, err := Open(vaultPath, "mig-pass-1234")
	if err != nil {
		t.Fatalf("Open v8 vault: %v", err)
	}
	defer v2.Close()

	info, err := v2.Info()
	if err != nil || info.SchemaVersion != SchemaVersion {
		t.Fatalf("SchemaVersion after migration = %q (err=%v), want %q", info.SchemaVersion, err, SchemaVersion)
	}
	if err := v2.SetCategoryTarget(bud.ID, cat.ID, int64Ptr(600_000)); err != nil {
		t.Fatalf("SetCategoryTarget after migration: %v", err)
	}
	res, err := v2.AutoBudgetMonth(bud.ID, "2026-12")
	if err != nil || res.UpdatedCount != 1 || res.TotalAllocated != 600_000 {
		t.Fatalf("AutoBudgetMonth after migration: res=%+v err=%v", res, err)
	}
}

func TestTargetBudgetUpperBoundAndMonthRangeValidation(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "bounds.huey.db"), "bounds-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	for _, currency := range []string{"USD", "JPY"} {
		bud, err := v.CreateBudget("Budget "+currency, currency, false)
		if err != nil {
			t.Fatalf("CreateBudget %s: %v", currency, err)
		}
		mc, _ := v.CreateMasterCategory(bud.ID, "Main")
		cat, _ := v.CreateCategory(bud.ID, mc.ID, "CapTest")

		// Huge targets must be rejected (no int64 wraparound).
		for _, bad := range []int64{math.MaxInt64, MaxMonetaryMilliunits + 1, 5_000_000_000_000_000_000} {
			if err := v.SetCategoryTarget(bud.ID, cat.ID, int64Ptr(bad)); err == nil {
				t.Fatalf("%s: expected error for target %d", currency, bad)
			}
		}
		// Huge SetCategoryBudget must also be rejected.
		if err := v.SetCategoryBudget(bud.ID, "2026-12", cat.ID, MaxMonetaryMilliunits+1); err == nil {
			t.Fatalf("%s: expected error for budgeted > MaxMonetaryMilliunits", currency)
		}
		if err := v.SetCategoryBudget(bud.ID, "2026-12", cat.ID, -MaxMonetaryMilliunits-1); err == nil {
			t.Fatalf("%s: expected error for budgeted < -MaxMonetaryMilliunits", currency)
		}

		// Exact MaxMonetaryMilliunits must succeed without overflow on both 2-dp and 0-dp currencies.
		if err := v.SetCategoryTarget(bud.ID, cat.ID, int64Ptr(MaxMonetaryMilliunits)); err != nil {
			t.Fatalf("%s: expected MaxMonetaryMilliunits to succeed, got %v", currency, err)
		}
		res, err := v.AutoBudgetMonth("  "+bud.ID+"  ", " 2026-12 ")
		if err != nil {
			t.Fatalf("%s: AutoBudgetMonth with trimmed args failed: %v", currency, err)
		}
		if res.TotalAllocated != MaxMonetaryMilliunits {
			t.Fatalf("%s: TotalAllocated = %d, want %d", currency, res.TotalAllocated, MaxMonetaryMilliunits)
		}

		// Out-of-range years must be rejected cleanly.
		for _, badMonth := range []string{"0001-01", "1899-12", "2201-01", "9999-12"} {
			if _, err := v.AutoBudgetMonth(bud.ID, badMonth); err == nil {
				t.Fatalf("%s: expected error for out-of-range month %q", currency, badMonth)
			}
		}
		if _, err := v.AutoBudgetMonth("   ", "2026-12"); err == nil {
			t.Fatalf("%s: expected error for blank budgetId", currency)
		}
	}
}

func TestListTransactionsMonthDirectiveFilter(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "month-filter.huey.db"), "month-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Filter Test", "USD", false)
	acc1, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 5000_000)
	acc2, _ := v.CreateAccount(bud.ID, "Card", "CreditCard", "USD", true, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Living")
	catFood, _ := v.CreateCategory(bud.ID, mc.ID, "Food")
	catOther, _ := v.CreateCategory(bud.ID, mc.ID, "Other")

	// Dec 2026 Food across 2 accounts
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc1.ID, Date: "2026-12-03",
		Amount: -100_000, PayeeName: "Cafe Alpha", CategoryID: catFood.ID, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc2.ID, Date: "2026-12-15",
		Amount: -50_000, PayeeName: "Bakery Beta", CategoryID: catFood.ID, Cleared: "Cleared",
	})
	// Nov 2026 Food whose memo mentions "2026-12" — must NOT match month:2026-12!
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc1.ID, Date: "2026-11-28",
		Amount: -75_000, PayeeName: "Prep", CategoryID: catFood.ID, Memo: "for 2026-12 party", Cleared: "Cleared",
	})
	// Dec 2026 Other category — must NOT match catFood filter
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc1.ID, Date: "2026-12-05",
		Amount: -30_000, PayeeName: "Hardware", CategoryID: catOther.ID, Cleared: "Cleared",
	})
	// Off-budget (Tracking) account tx with catFood in Dec 2026 — must be excluded when filtering All Accounts by category!
	accTracking, _ := v.CreateAccount(bud.ID, "Tracking", "InvestmentAccount", "USD", false, 0)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accTracking.ID, Date: "2026-12-10",
		Amount: -99_000, PayeeName: "OffBudgetFood", CategoryID: catFood.ID, Cleared: "Cleared",
	})

	// All Accounts + month:2026-12 + catFood -> exactly 2 on-budget transactions (tracking excluded)
	res, err := v.ListTransactions(bud.ID, "", "month:2026-12", catFood.ID, 50, 0)
	if err != nil {
		t.Fatalf("ListTransactions month:2026-12: %v", err)
	}
	if res.TotalCount != 2 || len(res.Transactions) != 2 {
		t.Fatalf("got %d txs (total %d), want 2", len(res.Transactions), res.TotalCount)
	}
	for _, tx := range res.Transactions {
		if tx.Date[:7] != "2026-12" || tx.CategoryID != catFood.ID || tx.AccountID == accTracking.ID {
			t.Fatalf("unexpected tx in month+cat filter: %+v", tx)
		}
	}
	// AvailableMonths must include 2026-12 and 2026-11 in descending order
	if len(res.AvailableMonths) < 2 || res.AvailableMonths[0] != "2026-12" || res.AvailableMonths[1] != "2026-11" {
		t.Fatalf("AvailableMonths = %v, want [2026-12 2026-11 ...]", res.AvailableMonths)
	}

	// Combined month:2026-12 + text search "bakery" -> exactly 1 transaction
	res2, err := v.ListTransactions(bud.ID, "", "month:2026-12 bakery", catFood.ID, 50, 0)
	if err != nil {
		t.Fatalf("ListTransactions combined: %v", err)
	}
	if res2.TotalCount != 1 || res2.Transactions[0].PayeeName != "Bakery Beta" {
		t.Fatalf("combined filter got %+v, want Bakery Beta", res2.Transactions)
	}
}

func TestAutofillModesRecurringAndAvgAndMigration(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "autofill-modes.huey.db")
	v, err := Create(vaultPath, "auto-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Modes", "USD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 20000_000)
	mc, _ := v.CreateMasterCategory(bud.ID, "Living")

	catRec, _ := v.CreateCategory(bud.ID, mc.ID, "Rent Recurring")
	catRecEmpty, _ := v.CreateCategory(bud.ID, mc.ID, "Recurring No Prev")
	catAvg, _ := v.CreateCategory(bud.ID, mc.ID, "Groceries Avg3")
	catAvgOver, _ := v.CreateCategory(bud.ID, mc.ID, "Avg Overfunded")
	catAvgRefund, _ := v.CreateCategory(bud.ID, mc.ID, "Avg Net Refund")
	catNone, _ := v.CreateCategory(bud.ID, mc.ID, "Manual Untouched")

	// Validation checks
	if err := v.SetCategoryAutofill(bud.ID, catRec.ID, "bogus", nil, 0); err == nil {
		t.Fatalf("expected error for invalid autofill mode")
	}
	if err := v.SetCategoryAutofill(bud.ID, catRec.ID, AutofillModeTarget, nil, 0); err == nil {
		t.Fatalf("expected error for target mode with nil target")
	}
	if err := v.SetCategoryAutofill(bud.ID, catAvg.ID, AutofillModeAvg, nil, 0); err == nil {
		t.Fatalf("expected error for avg mode with 0 months")
	}
	if err := v.SetCategoryAutofill(bud.ID, catAvg.ID, AutofillModeAvg, nil, MaxAutofillAvgMonths+1); err == nil {
		t.Fatalf("expected error for avg mode > MaxAutofillAvgMonths")
	}

	// Configure modes
	if err := v.SetCategoryAutofill(bud.ID, catRec.ID, AutofillModeRecurring, nil, 0); err != nil {
		t.Fatalf("SetCategoryAutofill recurring: %v", err)
	}
	if err := v.SetCategoryAutofill(bud.ID, catRecEmpty.ID, AutofillModeRecurring, nil, 0); err != nil {
		t.Fatalf("SetCategoryAutofill recurring empty: %v", err)
	}
	if err := v.SetCategoryAutofill(bud.ID, catAvg.ID, AutofillModeAvg, nil, 3); err != nil {
		t.Fatalf("SetCategoryAutofill avg 3: %v", err)
	}
	if err := v.SetCategoryAutofill(bud.ID, catAvgOver.ID, AutofillModeAvg, nil, 2); err != nil {
		t.Fatalf("SetCategoryAutofill avg over: %v", err)
	}
	if err := v.SetCategoryAutofill(bud.ID, catAvgRefund.ID, AutofillModeAvg, nil, 2); err != nil {
		t.Fatalf("SetCategoryAutofill avg refund: %v", err)
	}

	// Recurring: Nov budgeted = $1,500 (even with leftover/spending, Dec recurring copies $1,500)
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catRec.ID, 1500_000)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-05",
		Amount: -1200_000, PayeeName: "Landlord", CategoryID: catRec.ID, Cleared: "Cleared",
	})

	// Avg 3 months (Sep, Oct, Nov):
	// Sep spent $300, Oct spent $600, Nov spent $900 -> avg outflow = $600.
	// Budgeted $2,000 total across Sep-Nov -> Nov leftover = 2000 - 1800 = $200.
	// Dec spent $50 BEFORE Auto -> Auto should allocate 600 - 200 = $400, leaving Dec balance = $550 (|50| + 550 == 600).
	_ = v.SetCategoryBudget(bud.ID, "2026-09", catAvg.ID, 500_000)
	_ = v.SetCategoryBudget(bud.ID, "2026-10", catAvg.ID, 600_000)
	_ = v.SetCategoryBudget(bud.ID, "2026-11", catAvg.ID, 900_000)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-09-10",
		Amount: -300_000, PayeeName: "Mkt", CategoryID: catAvg.ID, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-10-10",
		Amount: -600_000, PayeeName: "Mkt", CategoryID: catAvg.ID, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-10",
		Amount: -900_000, PayeeName: "Mkt", CategoryID: catAvg.ID, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-12-02",
		Amount: -50_000, PayeeName: "Mkt", CategoryID: catAvg.ID, Cleared: "Cleared",
	})

	// Avg Overfunded (N=2: Oct $200, Nov $0 -> avg $100; Nov leftover = $500 > $100 -> alloc -$400, avail $100)
	_ = v.SetCategoryBudget(bud.ID, "2026-10", catAvgOver.ID, 700_000)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-10-12",
		Amount: -200_000, PayeeName: "Shop", CategoryID: catAvgOver.ID, Cleared: "Cleared",
	})

	// Avg Net Refund (N=2: Oct +$100 refund, Nov -$40 -> net outflow -$60 -> avg outflow $0, Nov leftover +$60 -> alloc -$60, avail $0)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-10-15",
		Amount: 100_000, PayeeName: "Refund", CategoryID: catAvgRefund.ID, Cleared: "Cleared",
	})
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-11-15",
		Amount: -40_000, PayeeName: "Buy", CategoryID: catAvgRefund.ID, Cleared: "Cleared",
	})

	// Untouched manual category in Dec
	_ = v.SetCategoryBudget(bud.ID, "2026-12", catNone.ID, 321_000)

	res, err := v.AutoBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("AutoBudgetMonth 2026-12: %v", err)
	}
	if res.UpdatedCount != 5 || res.SkippedCount != 1 {
		t.Fatalf("AutoBudgetResult = %+v, want updated=5 skipped=1", res)
	}

	decView, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth 2026-12: %v", err)
	}
	if r := findCatRow(t, decView, catRec.ID); r.Budgeted != 1500_000 || r.AutofillMode != AutofillModeRecurring {
		t.Fatalf("Recurring Dec = %+v, want budgeted=1500000 mode=recurring", r)
	}
	if r := findCatRow(t, decView, catRecEmpty.ID); r.Budgeted != 0 {
		t.Fatalf("Recurring Empty Dec = %+v, want budgeted=0", r)
	}
	if r := findCatRow(t, decView, catAvg.ID); r.Budgeted != 400_000 || r.Available != 550_000 || r.AutofillMode != AutofillModeAvg || r.AutofillAvgMonths != 3 {
		t.Fatalf("Avg3 Dec = %+v, want budgeted=400000 avail=550000 mode=avg avgMonths=3", r)
	}
	if r := findCatRow(t, decView, catAvgOver.ID); r.Budgeted != -400_000 || r.Available != 100_000 {
		t.Fatalf("Avg Overfunded Dec = %+v, want budgeted=-400000 avail=100000", r)
	}
	if r := findCatRow(t, decView, catAvgRefund.ID); r.Budgeted != -60_000 || r.Available != 0 {
		t.Fatalf("Avg Net Refund Dec = %+v, want budgeted=-60000 avail=0", r)
	}
	if r := findCatRow(t, decView, catNone.ID); r.Budgeted != 321_000 || r.AutofillMode != AutofillModeNone {
		t.Fatalf("Manual Untouched Dec = %+v, want budgeted=321000 mode=''", r)
	}

	// Clearing autofill mode to "none" resets fields cleanly
	if err := v.SetCategoryAutofill(bud.ID, catAvg.ID, "none", nil, 0); err != nil {
		t.Fatalf("Clear autofill: %v", err)
	}
	decView2, _ := v.GetBudgetMonth(bud.ID, "2026-12")
	if r := findCatRow(t, decView2, catAvg.ID); r.AutofillMode != "" || r.AutofillAvgMonths != 0 || r.TargetAmount != nil {
		t.Fatalf("Cleared autofill = %+v, want empty/0/nil", r)
	}
}

func TestAssetAllocationPerformanceOptimizations(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "alloc-perf.huey.db")
	v, err := Create(vaultPath, "perf-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 1. Verify PRAGMA cache_size = -16384
	var cacheSize int
	if err := v.DB().QueryRow(`PRAGMA cache_size`).Scan(&cacheSize); err != nil || cacheSize != -16384 {
		t.Fatalf("PRAGMA cache_size = %d (err=%v), want -16384", cacheSize, err)
	}

	// 2. Verify covering index exists on new vault and EXPLAIN QUERY PLAN uses it as COVERING INDEX
	hasIdx, err := indexExists(v.DB(), "idx_tx_budget_account_minor")
	if err != nil || !hasIdx {
		t.Fatalf("idx_tx_budget_account_minor missing on new vault: hasIdx=%v err=%v", hasIdx, err)
	}

	bud, _ := v.CreateBudget("Perf Budget", "USD", false)
	_, _ = v.CreateAccount(bud.ID, "Brokerage", "InvestmentAccount", "USD", false, 50000_000)

	planRows, err := v.DB().Query(`
		EXPLAIN QUERY PLAN
		SELECT a.id, COALESCE(SUM(t.amount_minor), 0)
		FROM accounts a
		LEFT JOIN transactions t ON t.account_id = a.id AND t.budget_id = a.budget_id
		WHERE a.budget_id = ?
		GROUP BY a.id
	`, bud.ID)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	foundCovering := false
	for planRows.Next() {
		var id, parent, notused int
		var detail string
		if err := planRows.Scan(&id, &parent, &notused, &detail); err == nil {
			if strings.Contains(detail, "COVERING INDEX idx_tx_budget_account_minor") {
				foundCovering = true
			}
		}
	}
	planRows.Close()
	if !foundCovering {
		t.Fatalf("expected EXPLAIN QUERY PLAN to use COVERING INDEX idx_tx_budget_account_minor")
	}

	// 3. First call seeds defaults; concurrent read-only fast-path calls succeed cleanly under -race
	first, err := v.GetAssetAllocation(bud.ID, 0)
	if err != nil || len(first.Classes) != len(defaultAssetClasses) {
		t.Fatalf("initial GetAssetAllocation: err=%v classes=%d", err, len(first.Classes))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, gerr := v.GetAssetAllocation(bud.ID, 100_00); gerr != nil {
				errs <- gerr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for gerr := range errs {
		t.Fatalf("concurrent GetAssetAllocation failed: %v", gerr)
	}

	// 4. GetReportContext respects already-cancelled context immediately; GetAssetAllocation rejects huge newCashMinor
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.GetReportContext(cancelledCtx, bud.ID, "all", ""); err == nil {
		t.Fatalf("expected GetReportContext with cancelled ctx to return error")
	}
	if _, err := v.GetAssetAllocation(bud.ID, math.MaxInt64); err == nil {
		t.Fatalf("expected GetAssetAllocation with math.MaxInt64 to be rejected")
	}

	// 5. Simulate Schema v10 vault without covering index -> Open migrates to v11 and creates index
	if _, err := v.DB().Exec(`DROP INDEX idx_tx_budget_account_minor; UPDATE _huey_meta SET value = '10' WHERE key = 'schema_version';`); err != nil {
		t.Fatalf("downgrade to v10: %v", err)
	}
	_ = v.Close()

	v2, err := Open(vaultPath, "perf-pass-1234")
	if err != nil {
		t.Fatalf("Open v10 vault: %v", err)
	}
	defer v2.Close()

	info, err := v2.Info()
	if err != nil || info.SchemaVersion != SchemaVersion {
		t.Fatalf("SchemaVersion = %q (err=%v), want %q", info.SchemaVersion, err, SchemaVersion)
	}
	hasIdx2, err := indexExists(v2.DB(), "idx_tx_budget_account_minor")
	if err != nil || !hasIdx2 {
		t.Fatalf("idx_tx_budget_account_minor missing after v10->v11 migration: hasIdx=%v err=%v", hasIdx2, err)
	}
}
