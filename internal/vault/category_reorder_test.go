package vault

import (
	"path/filepath"
	"sync"
	"testing"
)

func catOrder(t *testing.T, v *Vault, budgetID, masterID string) ([]string, []int64) {
	t.Helper()
	groups, err := v.ListCategoryGroups(budgetID)
	if err != nil {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	for _, g := range groups {
		if g.ID == masterID {
			ids := make([]string, 0, len(g.Categories))
			sorts := make([]int64, 0, len(g.Categories))
			for _, c := range g.Categories {
				ids = append(ids, c.ID)
				sorts = append(sorts, c.SortableIndex)
			}
			return ids, sorts
		}
	}
	t.Fatalf("master category %s not found", masterID)
	return nil, nil
}

func masterOrder(t *testing.T, v *Vault, budgetID string) ([]string, []int64) {
	t.Helper()
	groups, err := v.ListCategoryGroups(budgetID)
	if err != nil {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	ids := make([]string, 0, len(groups))
	sorts := make([]int64, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.ID)
		sorts = append(sorts, g.SortableIndex)
	}
	return ids, sorts
}

func TestMoveCategoryAndReorderMasterCategory(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "reorder.huey.db"), "reorder-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	budA, err := v.CreateBudget("Budget A", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget A: %v", err)
	}
	budB, err := v.CreateBudget("Budget B", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget B: %v", err)
	}

	m1, _ := v.CreateMasterCategory(budA.ID, "Essentials")
	m2, _ := v.CreateMasterCategory(budA.ID, "Lifestyle")
	m3, _ := v.CreateMasterCategory(budA.ID, "Savings")
	mOther, _ := v.CreateMasterCategory(budB.ID, "Other Budget Group")

	cA, _ := v.CreateCategory(budA.ID, m1.ID, "Rent")
	cB, _ := v.CreateCategory(budA.ID, m1.ID, "Groceries")
	cC, _ := v.CreateCategory(budA.ID, m1.ID, "Utilities")
	cD, _ := v.CreateCategory(budA.ID, m2.ID, "Dining")
	cE, _ := v.CreateCategory(budA.ID, m2.ID, "Travel")
	cOther, _ := v.CreateCategory(budB.ID, mOther.ID, "Other Cat")

	// Attach budget allocation, autofill target, transaction, and split sub-transaction to cB ("Groceries").
	acc, err := v.CreateAccount(budA.ID, "Checking", "checking", "USD", true, 10000_000)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	if err := v.SetCategoryBudget(budA.ID, "2026-12", cB.ID, 600_000); err != nil {
		t.Fatalf("SetCategoryBudget: %v", err)
	}
	target := int64(800_000)
	if err := v.SetCategoryAutofill(budA.ID, cB.ID, AutofillModeTarget, &target, 0); err != nil {
		t.Fatalf("SetCategoryAutofill: %v", err)
	}
	tx1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: budA.ID, AccountID: acc.ID, Date: "2026-12-05",
		PayeeName: "Market", CategoryID: cB.ID, Amount: -120_000, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction: %v", err)
	}
	txSplit, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: budA.ID, AccountID: acc.ID, Date: "2026-12-06",
		PayeeName: "Superstore", CategoryID: CatSplit, Amount: -80_000, Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: cB.ID, Amount: -50_000, Memo: "Food"},
			{CategoryID: cD.ID, Amount: -30_000, Memo: "Snacks"},
		},
	})
	if err != nil {
		t.Fatalf("SaveTransaction split: %v", err)
	}

	// 1. Intra-master reorder: [cA, cB, cC] -> move cA to index 1 => [cB, cA, cC]
	if err := v.MoveCategory(budA.ID, cA.ID, m1.ID, 1); err != nil {
		t.Fatalf("MoveCategory intra 1: %v", err)
	}
	ids, sorts := catOrder(t, v, budA.ID, m1.ID)
	if len(ids) != 3 || ids[0] != cB.ID || ids[1] != cA.ID || ids[2] != cC.ID {
		t.Fatalf("intra order = %v, want [%s %s %s]", ids, cB.ID, cA.ID, cC.ID)
	}
	if sorts[0] != 0 || sorts[1] != 1 || sorts[2] != 2 {
		t.Fatalf("expected contiguous sorts [0 1 2], got %v", sorts)
	}

	// Bounds clamping: negative -> 0, large -> end
	if err := v.MoveCategory(budA.ID, cC.ID, m1.ID, -10); err != nil {
		t.Fatalf("MoveCategory clamp low: %v", err)
	}
	ids, _ = catOrder(t, v, budA.ID, m1.ID)
	if ids[0] != cC.ID || ids[1] != cB.ID || ids[2] != cA.ID {
		t.Fatalf("clamp low order = %v, want [cC cB cA]", ids)
	}
	if err := v.MoveCategory(budA.ID, cC.ID, m1.ID, 999); err != nil {
		t.Fatalf("MoveCategory clamp high: %v", err)
	}
	ids, _ = catOrder(t, v, budA.ID, m1.ID)
	if ids[0] != cB.ID || ids[1] != cA.ID || ids[2] != cC.ID {
		t.Fatalf("clamp high order = %v, want [cB cA cC]", ids)
	}

	// 2. Cross-master move: move cB ("Groceries") from m1 into m2 at index 1 => m1=[cA, cC], m2=[cD, cB, cE]
	if err := v.MoveCategory(budA.ID, cB.ID, m2.ID, 1); err != nil {
		t.Fatalf("MoveCategory cross-master: %v", err)
	}
	m1IDs, m1Sorts := catOrder(t, v, budA.ID, m1.ID)
	if len(m1IDs) != 2 || m1IDs[0] != cA.ID || m1IDs[1] != cC.ID || m1Sorts[0] != 0 || m1Sorts[1] != 1 {
		t.Fatalf("m1 after cross-move: ids=%v sorts=%v", m1IDs, m1Sorts)
	}
	m2IDs, m2Sorts := catOrder(t, v, budA.ID, m2.ID)
	if len(m2IDs) != 3 || m2IDs[0] != cD.ID || m2IDs[1] != cB.ID || m2IDs[2] != cE.ID || m2Sorts[0] != 0 || m2Sorts[1] != 1 || m2Sorts[2] != 2 {
		t.Fatalf("m2 after cross-move: ids=%v sorts=%v", m2IDs, m2Sorts)
	}

	// Verify monthly_budgets, transactions, sub_transactions, and autofill fields survived intact!
	decView, err := v.GetBudgetMonth(budA.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth: %v", err)
	}
	rowB := findCatRow(t, decView, cB.ID)
	if rowB.Budgeted != 600_000 || rowB.Activity != -170_000 || rowB.Available != 430_000 {
		t.Fatalf("cB budget/activity altered after move: %+v", rowB)
	}
	if rowB.AutofillMode != AutofillModeTarget || rowB.TargetAmount == nil || *rowB.TargetAmount != 800_000 {
		t.Fatalf("cB autofill altered after move: %+v", rowB)
	}
	gotTx1, err := v.GetTransaction(budA.ID, tx1.ID)
	if err != nil || gotTx1.CategoryID != cB.ID {
		t.Fatalf("tx1 category altered: %v %+v", err, gotTx1)
	}
	gotSplit, err := v.GetTransaction(budA.ID, txSplit.ID)
	if err != nil || len(gotSplit.SubTransactions) != 2 || gotSplit.SubTransactions[0].CategoryID != cB.ID {
		t.Fatalf("txSplit sub_transactions altered: %v %+v", err, gotSplit)
	}

	// 3. ReorderMasterCategory: [m1, m2, m3] -> move m3 to index 0 => [m3, m1, m2]
	if err := v.ReorderMasterCategory(budA.ID, m3.ID, 0); err != nil {
		t.Fatalf("ReorderMasterCategory to 0: %v", err)
	}
	mIDs, mSorts := masterOrder(t, v, budA.ID)
	if len(mIDs) != 3 || mIDs[0] != m3.ID || mIDs[1] != m1.ID || mIDs[2] != m2.ID || mSorts[0] != 0 || mSorts[1] != 1 || mSorts[2] != 2 {
		t.Fatalf("master order = %v sorts=%v, want [m3 m1 m2] [0 1 2]", mIDs, mSorts)
	}
	// Clamp high & low on master reorder
	if err := v.ReorderMasterCategory(budA.ID, m3.ID, 999); err != nil {
		t.Fatalf("ReorderMasterCategory clamp high: %v", err)
	}
	mIDs, _ = masterOrder(t, v, budA.ID)
	if mIDs[0] != m1.ID || mIDs[1] != m2.ID || mIDs[2] != m3.ID {
		t.Fatalf("master clamp high = %v, want [m1 m2 m3]", mIDs)
	}
	if err := v.ReorderMasterCategory(budA.ID, m2.ID, -3); err != nil {
		t.Fatalf("ReorderMasterCategory clamp low: %v", err)
	}
	mIDs, _ = masterOrder(t, v, budA.ID)
	if mIDs[0] != m2.ID || mIDs[1] != m1.ID || mIDs[2] != m3.ID {
		t.Fatalf("master clamp low = %v, want [m2 m1 m3]", mIDs)
	}

	// 4. Cross-budget rejection
	if err := v.MoveCategory(budA.ID, cA.ID, mOther.ID, 0); err == nil {
		t.Fatalf("expected cross-budget target master rejection")
	}
	if err := v.MoveCategory(budA.ID, cOther.ID, m1.ID, 0); err == nil {
		t.Fatalf("expected cross-budget source category rejection")
	}
	if err := v.ReorderMasterCategory(budA.ID, mOther.ID, 0); err == nil {
		t.Fatalf("expected cross-budget master reorder rejection")
	}

	// 5. Concurrent -race stress
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				_ = v.MoveCategory(budA.ID, cA.ID, m1.ID, (idx+j)%3)
				_ = v.ReorderMasterCategory(budA.ID, m1.ID, (idx+j)%3)
				if _, err := v.ListCategoryGroups(budA.ID); err != nil {
					t.Errorf("ListCategoryGroups race: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}
