package vault

import (
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSetBaseCurrencyRoundTripChaos(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "fx-chaos.huey.db"), "fx-chaos-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("MultiCCY", "SGD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	if err := v.SetFXRate("USD", 1.351351); err != nil {
		t.Fatalf("SetFXRate USD: %v", err)
	}
	if err := v.SetFXRate("CHF", 1.527027); err != nil {
		t.Fatalf("SetFXRate CHF: %v", err)
	}
	if err := v.SetFXRate("EUR", 1.459459); err != nil {
		t.Fatalf("SetFXRate EUR: %v", err)
	}
	if err := v.SetFXRate("JPY", 0.008784); err != nil {
		t.Fatalf("SetFXRate JPY: %v", err)
	}

	accSGD, _ := v.CreateAccount(bud.ID, "DBS SGD", "Checking", "SGD", true, 0)
	accUSD, _ := v.CreateAccount(bud.ID, "Citi USD", "CreditCard", "USD", true, 0)
	accJPY, _ := v.CreateAccount(bud.ID, "Suica JPY", "Cash", "JPY", true, 0)

	mc, _ := v.CreateMasterCategory(bud.ID, "Everyday")
	catGroc, _ := v.CreateCategory(bud.ID, mc.ID, "Groceries")
	catDining, _ := v.CreateCategory(bud.ID, mc.ID, "Dining")

	// Seed transactions across 2-dp (SGD, USD) and 0-dp (JPY) accounts, including a split transaction.
	txInc, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accSGD.ID, Date: "2026-04-01", Amount: 5000_000,
		PayeeName: "Employer", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("txInc: %v", err)
	}
	txSGD, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accSGD.ID, Date: "2026-04-05", Amount: -123_450,
		PayeeName: "FairPrice", CategoryID: catGroc.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("txSGD: %v", err)
	}
	txUSD, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accUSD.ID, Date: "2026-04-06", Amount: -89_990,
		PayeeName: "Amazon US", CategoryID: catDining.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("txUSD: %v", err)
	}
	txJPY, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accJPY.ID, Date: "2026-04-07", Amount: -4500_000, // 4,500 JPY
		PayeeName: "Ramen Tokyo", CategoryID: catDining.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("txJPY: %v", err)
	}
	txSplit, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accSGD.ID, Date: "2026-04-08", Amount: -100_000,
		PayeeName: "Supermart", CategoryID: CatSplit, Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catGroc.ID, Amount: -60_000},
			{CategoryID: catDining.ID, Amount: -40_000},
		},
	})
	if err != nil {
		t.Fatalf("txSplit: %v", err)
	}

	// Set monthly budgets and category target in SGD.
	if err := v.SetCategoryBudget(bud.ID, "2026-04", catGroc.ID, 600_000); err != nil {
		t.Fatalf("SetCategoryBudget groc: %v", err)
	}
	if err := v.SetCategoryBudget(bud.ID, "2026-04", catDining.ID, 350_500); err != nil {
		t.Fatalf("SetCategoryBudget dining: %v", err)
	}
	target800 := int64(800_000)
	if err := v.SetCategoryTarget(bud.ID, catGroc.ID, &target800); err != nil {
		t.Fatalf("SetCategoryTarget: %v", err)
	}

	// Capture exact baseline state in SGD.
	snapRates := func() map[string]float64 {
		list, err := v.ListFXRates()
		if err != nil {
			t.Fatalf("ListFXRates: %v", err)
		}
		m := make(map[string]float64, len(list))
		for _, r := range list {
			m[r.CurrencyCode] = r.RateToBase
		}
		return m
	}
	origRates := snapRates()
	origMV, err := v.GetBudgetMonth(bud.ID, "2026-04")
	if err != nil {
		t.Fatalf("orig GetBudgetMonth: %v", err)
	}
	origTxIDs := []string{txInc.ID, txSGD.ID, txUSD.ID, txJPY.ID, txSplit.ID}
	type txSnap struct {
		fxRate    float64
		baseMinor int64
	}
	origTxs := make(map[string]txSnap, len(origTxIDs))
	for _, id := range origTxIDs {
		got, err := v.GetTransaction(bud.ID, id)
		if err != nil {
			t.Fatalf("orig GetTransaction(%s): %v", id, err)
		}
		origTxs[id] = txSnap{fxRate: got.FXRate, baseMinor: got.BaseAmountMinor}
	}

	// Run 120 rapid cyclic base-currency switches: 24 full cycles of SGD -> USD -> CHF -> EUR -> JPY -> SGD.
	cycle := []string{"USD", "CHF", "EUR", "JPY", "SGD"}
	totalSwitches := 0
	for c := 0; c < 24; c++ {
		for _, nextBase := range cycle {
			totalSwitches++
			if _, err := v.SetBaseCurrency(nextBase); err != nil {
				t.Fatalf("switch #%d -> %s failed: %v", totalSwitches, nextBase, err)
			}

			// Check every FX rate for NaN/Inf, base==1.0, and zero float64 noise strings.
			curRates := snapRates()
			if curRates[nextBase] != 1.0 {
				t.Fatalf("switch #%d (%s): base rate=%v, want 1.0", totalSwitches, nextBase, curRates[nextBase])
			}
			for cc, r := range curRates {
				if math.IsNaN(r) || math.IsInf(r, 0) || r <= 0 {
					t.Fatalf("switch #%d (%s): invalid rate for %s: %v", totalSwitches, nextBase, cc, r)
				}
				formatted := strconv.FormatFloat(r, 'f', -1, 64)
				if strings.Contains(formatted, "0000000") || strings.Contains(formatted, "9999999") {
					t.Fatalf("switch #%d (%s): float64 artifact in %s rate: %s", totalSwitches, nextBase, cc, formatted)
				}
			}

			// Accounting identity must hold at EVERY currency hop.
			mv, err := v.GetBudgetMonth(bud.ID, "2026-04")
			if err != nil {
				t.Fatalf("switch #%d (%s) GetBudgetMonth: %v", totalSwitches, nextBase, err)
			}
			if mv.ToBeBudgeted+mv.TotalAvailable != mv.OnBudgetCash {
				t.Fatalf("switch #%d (%s): accounting identity broken: TBB(%d) + Avail(%d) != Cash(%d)",
					totalSwitches, nextBase, mv.ToBeBudgeted, mv.TotalAvailable, mv.OnBudgetCash)
			}
		}

		// Upon returning to SGD at the end of each cycle, assert EXACT round-trip recovery!
		backRates := snapRates()
		for cc, wantR := range origRates {
			if backRates[cc] != wantR {
				t.Fatalf("cycle %d return to SGD: FX rate %s drifted from %v to %v", c+1, cc, wantR, backRates[cc])
			}
		}
		backMV, err := v.GetBudgetMonth(bud.ID, "2026-04")
		if err != nil {
			t.Fatalf("cycle %d return GetBudgetMonth: %v", c+1, err)
		}
		if backMV.ToBeBudgeted != origMV.ToBeBudgeted || backMV.TotalAvailable != origMV.TotalAvailable || backMV.OnBudgetCash != origMV.OnBudgetCash {
			t.Fatalf("cycle %d return to SGD: budget totals drifted: got (TBB=%d Avail=%d Cash=%d), want (TBB=%d Avail=%d Cash=%d)",
				c+1, backMV.ToBeBudgeted, backMV.TotalAvailable, backMV.OnBudgetCash,
				origMV.ToBeBudgeted, origMV.TotalAvailable, origMV.OnBudgetCash)
		}
		for _, g := range backMV.Groups {
			for _, cat := range g.Categories {
				if cat.CategoryID == catGroc.ID {
					if cat.Budgeted != 600_000 {
						t.Fatalf("cycle %d Groceries budgeted drifted: got %d, want 600000", c+1, cat.Budgeted)
					}
					if cat.TargetAmount == nil || *cat.TargetAmount != 800_000 {
						t.Fatalf("cycle %d Groceries target drifted: got %v, want 800000", c+1, cat.TargetAmount)
					}
				}
				if cat.CategoryID == catDining.ID && cat.Budgeted != 350_500 {
					t.Fatalf("cycle %d Dining budgeted drifted: got %d, want 350500", c+1, cat.Budgeted)
				}
			}
		}
		for _, id := range origTxIDs {
			got, _ := v.GetTransaction(bud.ID, id)
			want := origTxs[id]
			if got.FXRate != want.fxRate || got.BaseAmountMinor != want.baseMinor {
				t.Fatalf("cycle %d tx %s drifted: got (fx=%v base=%d), want (fx=%v base=%d)",
					c+1, id, got.FXRate, got.BaseAmountMinor, want.fxRate, want.baseMinor)
			}
		}
	}

	if totalSwitches != 120 {
		t.Fatalf("expected 120 switches, ran %d", totalSwitches)
	}

	// Verify mid-flight edit in USD is anchored in USD and survives USD -> JPY -> EUR -> USD intact.
	if _, err := v.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("SetBaseCurrency USD: %v", err)
	}
	if err := v.SetCategoryBudget(bud.ID, "2026-04", catDining.ID, 200_000); err != nil {
		t.Fatalf("SetCategoryBudget dining in USD: %v", err)
	}
	for _, next := range []string{"JPY", "EUR", "SGD", "USD"} {
		if _, err := v.SetBaseCurrency(next); err != nil {
			t.Fatalf("switch -> %s: %v", next, err)
		}
	}
	mvUSD, _ := v.GetBudgetMonth(bud.ID, "2026-04")
	for _, g := range mvUSD.Groups {
		for _, cat := range g.Categories {
			if cat.CategoryID == catDining.ID && cat.Budgeted != 200_000 {
				t.Fatalf("USD-edited Dining budget drifted on round-trip: got %d, want 200000", cat.Budgeted)
			}
		}
	}

	// Sub-case (a) + (b): Clean user rate 1.34 (non-terminating 1/1.34) + intermediate SetFXRate between switches
	// must NEVER break native SGD tx fx_rate == 1.0 or TBB + Avail == Cash.
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("return SGD: %v", err)
	}
	if err := v.SetFXRate("USD", 1.34); err != nil {
		t.Fatalf("SetFXRate 1.34: %v", err)
	}
	if _, err := v.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("SGD -> USD: %v", err)
	}
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("USD -> SGD: %v", err)
	}
	if r := snapRates()["USD"]; r != 1.34 {
		t.Fatalf("clean user rate 1.34 drifted after SGD->USD->SGD: got %v", r)
	}

	// Switch SGD -> USD, edit SGD rate to 0.78 (1/1.282), switch back USD -> SGD.
	if _, err := v.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("SGD -> USD (2): %v", err)
	}
	if err := v.SetFXRate("SGD", 0.78); err != nil {
		t.Fatalf("SetFXRate SGD=0.78 in USD: %v", err)
	}
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("USD -> SGD after FX edit: %v", err)
	}
	gotSGDAfter, _ := v.GetTransaction(bud.ID, txSGD.ID)
	if gotSGDAfter.FXRate != 1.0 || gotSGDAfter.BaseAmountMinor != gotSGDAfter.AmountMinor {
		t.Fatalf("native SGD tx drifted after intermediate SetFXRate: fx=%v base=%d amt=%d",
			gotSGDAfter.FXRate, gotSGDAfter.BaseAmountMinor, gotSGDAfter.AmountMinor)
	}
	mvAfterFX, _ := v.GetBudgetMonth(bud.ID, "2026-04")
	// Frozen historical budget pool (TBB + TotalAvailable) in SGD must remain 100% invariant across
	// SGD -> USD -> SetFXRate -> SGD (while live OnBudgetCash reflects unrealized FX revaluation on foreign accounts).
	if mvAfterFX.ToBeBudgeted+mvAfterFX.TotalAvailable != origMV.ToBeBudgeted+origMV.TotalAvailable {
		t.Fatalf("frozen SGD budget pool drifted after intermediate SetFXRate: got %d, want %d",
			mvAfterFX.ToBeBudgeted+mvAfterFX.TotalAvailable, origMV.ToBeBudgeted+origMV.TotalAvailable)
	}

	// Sub-case (c): MergeCategories followed by SGD -> USD -> SGD must preserve merged budget sum.
	catTemp, _ := v.CreateCategory(bud.ID, mc.ID, "Snacks")
	if err := v.SetCategoryBudget(bud.ID, "2026-04", catTemp.ID, 125_000); err != nil {
		t.Fatalf("SetCategoryBudget snacks: %v", err)
	}
	if err := v.MergeCategories(bud.ID, catTemp.ID, catGroc.ID); err != nil {
		t.Fatalf("MergeCategories: %v", err)
	}
	// Groceries was 600_000 + Snacks 125_000 = 725_000 in SGD.
	if _, err := v.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("post-merge -> USD: %v", err)
	}
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("post-merge -> SGD: %v", err)
	}
	mvMerged, _ := v.GetBudgetMonth(bud.ID, "2026-04")
	for _, g := range mvMerged.Groups {
		for _, cat := range g.Categories {
			if cat.CategoryID == catGroc.ID && cat.Budgeted != 725_000 {
				t.Fatalf("merged Groceries budget overwritten by stale anchor: got %d, want 725000", cat.Budgeted)
			}
		}
	}
}
