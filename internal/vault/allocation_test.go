package vault

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestM8SchemaV6MigrationAndDefaultSeeding(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "v5-upgrade.huey.db")
	v, err := Create(vp, "alloc-mig-2026")
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.CreateBudget("Portfolio", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a Schema v5 vault (drop v6 tables and downgrade schema_version to '5').
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS investment_holdings`,
		`DROP TABLE IF EXISTS asset_classes`,
		`DROP TABLE IF EXISTS allocation_settings`,
		`UPDATE _huey_meta SET value = '5' WHERE key = 'schema_version'`,
	} {
		if _, err := v.DB().Exec(stmt); err != nil {
			t.Fatalf("simulate v5 (%s): %v", stmt, err)
		}
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: ensureSchemaMigrations must atomically migrate v5 -> v6.
	v2, err := Open(vp, "alloc-mig-2026")
	if err != nil {
		t.Fatalf("reopen v5->v6: %v", err)
	}
	defer v2.Close()

	var ver string
	if err := v2.DB().QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	if ver != SchemaVersion {
		t.Fatalf("schema_version = %q, want %q", ver, SchemaVersion)
	}

	// First GetAssetAllocation must seed the 6 defaults with fixed/variable kinds and 10000 bps sum.
	view, err := v2.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatalf("GetAssetAllocation: %v", err)
	}
	if len(view.Classes) != 6 {
		t.Fatalf("seeded classes = %d, want 6", len(view.Classes))
	}
	if view.TargetSumBps != 10000 {
		t.Fatalf("TargetSumBps = %d, want 10000", view.TargetSumBps)
	}
	if view.FixedTargetPctBps != 4000 || view.VariableTargetPctBps != 6000 {
		t.Fatalf("Fixed/Variable target bps = (%d, %d), want (4000, 6000)", view.FixedTargetPctBps, view.VariableTargetPctBps)
	}

	wantKinds := map[string]string{
		"Global Equities":       "variable",
		"Bonds / Fixed Income":  "fixed",
		"Social Security / CPF": "fixed",
		"Cash & Equivalents":    "fixed",
		"Real Estate / REITs":   "variable",
		"Alternatives":          "variable",
	}
	for _, c := range view.Classes {
		if want, ok := wantKinds[c.Name]; !ok || c.AssetKind != want {
			t.Fatalf("class %q kind = %q, want %q", c.Name, c.AssetKind, want)
		}
	}
}

func TestM8MultiCurrencyAllocationRebalanceAndRekey(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "portfolio.huey.db")
	v, err := Create(vp, "alloc-pass-2026")
	if err != nil {
		t.Fatal(err)
	}

	b, err := v.CreateBudget("SG Global Portfolio", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.35); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("CHF", 1.50); err != nil {
		t.Fatal(err)
	}

	// Create investment accounts: IBKR (USD), CPF OA (SGD), SRS (SGD).
	ibkr, err := v.CreateAccount(b.ID, "IBKR", "InvestmentAccount", "USD", false, 100_000_000) // $100,000.00 USD ledger balance
	if err != nil {
		t.Fatal(err)
	}
	cpfOA, err := v.CreateAccount(b.ID, "CPF OA", "InvestmentAccount", "SGD", false, 40_000_000) // S$40,000.00
	if err != nil {
		t.Fatal(err)
	}
	srs, err := v.CreateAccount(b.ID, "SRS", "InvestmentAccount", "SGD", false, 30_000_000) // S$30,000.00
	if err != nil {
		t.Fatal(err)
	}

	// Seed defaults and locate class IDs.
	initView, err := v.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	clsByName := make(map[string]string)
	for _, c := range initView.Classes {
		clsByName[c.Name] = c.ID
	}

	// IBKR holdings across USD/SGD/CHF:
	// - VWRA: $75,000 USD -> S$101,250.00 (10_125_000 minor) [Global Equities / variable]
	// - VAGU: $20,000 USD -> S$27,000.00 (2_700_000 minor)  [Bonds / fixed]
	// - USD Cash: $10,000 USD -> S$13,500.00 (1_350_000)    [Cash / fixed]
	// - SGD Cash: S$5,000 -> S$5,000.00 (500_000)           [Cash / fixed]
	// - CHF Cash: CHF 2,000 -> S$3,000.00 (300_000)         [Cash / fixed]
	// IBKR market total = S$149,750.00 vs ledger balance S$135,000.00 (+S$14,750.00 unrealized gain)
	if _, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "Vanguard FTSE All-World", "VWRA", clsByName["Global Equities"], "USD", 7_500_000, false, "LSE USD", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "Vanguard Global Aggregate Bond", "VAGU", clsByName["Bonds / Fixed Income"], "USD", 2_000_000, false, "LSE USD", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "IBKR USD Cash", "USD", clsByName["Cash & Equivalents"], "USD", 1_000_000, false, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "IBKR SGD Cash", "SGD", clsByName["Cash & Equivalents"], "SGD", 500_000, false, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "IBKR CHF Cash", "CHF", clsByName["Cash & Equivalents"], "CHF", 200_000, false, "", 0, 0); err != nil {
		t.Fatal(err)
	}

	// CPF OA: synced 100% to live account balance (starts S$40,000.00, then add +S$2,500.00 tx -> S$42,500.00).
	if _, err := v.SaveInvestmentHolding(b.ID, "", cpfOA.ID, "CPF Ordinary Account", "CPF-OA", clsByName["Social Security / CPF"], "", 0, true, "Synced", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: cpfOA.ID, Date: "2026-11-15", Amount: 2_500_000, PayeeName: "CPF Contribution", Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}

	// SRS: Amundi Index MSCI World S$33,000.00 vs S$30,000.00 ledger balance (+S$3,000.00).
	srsHolding, err := v.SaveInvestmentHolding(b.ID, "", srs.ID, "Amundi Index MSCI World", "AMUNDI-WORLD", clsByName["Global Equities"], "SGD", 3_300_000, false, "Retirement Fund", 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Expected totals at USD=1.35, CHF=1.50:
	// Global Equities (variable): 10_125_000 + 3_300_000 = 13_425_000 (S$134,250.00)
	// Bonds (fixed):              2_700_000              (S$27,000.00)
	// Social Security/CPF (fixed):4_250_000              (S$42,500.00)
	// Cash (fixed):               1_350_000 + 500_000 + 300_000 = 2_150_000 (S$21,500.00)
	// Total = 22_525_000 (S$225,250.00), Fixed = 9_100_000, Variable = 13_425_000
	view, err := v.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if view.TotalBaseMinor != 22_525_000 {
		t.Fatalf("TotalBaseMinor = %d, want 22525000", view.TotalBaseMinor)
	}
	if view.FixedBaseMinor != 9_100_000 || view.VariableBaseMinor != 13_425_000 {
		t.Fatalf("Fixed/Variable = (%d, %d), want (9100000, 13425000)", view.FixedBaseMinor, view.VariableBaseMinor)
	}
	if view.FixedPctBps+view.VariablePctBps != 10000 {
		t.Fatalf("FixedPctBps(%d)+VariablePctBps(%d) != 10000", view.FixedPctBps, view.VariablePctBps)
	}

	// Check IBKR Ledger vs Market Value
	var gotIBKR *AllocationAccountSummary
	for i := range view.Accounts {
		if view.Accounts[i].ID == ibkr.ID {
			gotIBKR = &view.Accounts[i]
			break
		}
	}
	if gotIBKR == nil {
		t.Fatal("IBKR account missing from view.Accounts")
	}
	if gotIBKR.BalanceBaseMinor != 13_500_000 || gotIBKR.MarketValueBaseMinor != 14_975_000 || gotIBKR.UnrealizedGainBaseMinor != 1_475_000 {
		t.Fatalf("IBKR ledger/market/gain = (%d, %d, %d), want (13500000, 14975000, 1475000)",
			gotIBKR.BalanceBaseMinor, gotIBKR.MarketValueBaseMinor, gotIBKR.UnrealizedGainBaseMinor)
	}

	// Exact rebalancing math with non-round targets (3333 / 3333 / 3334) and odd newCashMinor!
	targets := map[string]int64{
		clsByName["Global Equities"]:       3334,
		clsByName["Bonds / Fixed Income"]:  3333,
		clsByName["Social Security / CPF"]: 3333,
		clsByName["Cash & Equivalents"]:    0,
		clsByName["Real Estate / REITs"]:   0,
		clsByName["Alternatives"]:          0,
	}
	if err := v.SaveAllocationTargets(b.ID, 38, "110-age", targets, nil); err != nil {
		t.Fatalf("SaveAllocationTargets: %v", err)
	}

	for _, newCash := range []int64{0, 1_000_003, 333_337, 7} {
		rv, err := v.GetAssetAllocation(b.ID, newCash)
		if err != nil {
			t.Fatalf("GetAssetAllocation(newCash=%d): %v", newCash, err)
		}
		if rv.UserAge != 38 || rv.AgeRule != "110-age" {
			t.Fatalf("age/rule = (%d, %q), want (38, 110-age)", rv.UserAge, rv.AgeRule)
		}
		var sumTarget, sumDelta, sumPos, sumNeg int64
		for _, c := range rv.Classes {
			sumTarget += c.TargetBaseMinor
			sumDelta += c.DeltaBaseMinor
			if c.DeltaBaseMinor > 0 {
				sumPos += c.DeltaBaseMinor
			} else if c.DeltaBaseMinor < 0 {
				sumNeg += -c.DeltaBaseMinor
			}
		}
		if sumTarget != rv.ProjectedBaseMinor {
			t.Fatalf("newCash=%d: sum(TargetBaseMinor)=%d != ProjectedBaseMinor=%d", newCash, sumTarget, rv.ProjectedBaseMinor)
		}
		if sumDelta != newCash {
			t.Fatalf("newCash=%d: sum(DeltaBaseMinor)=%d != newCash=%d", newCash, sumDelta, newCash)
		}
		var sumActions int64
		for _, a := range rv.Actions {
			if a.AmountBaseMinor <= 0 {
				t.Fatalf("non-positive action amount: %+v", a)
			}
			sumActions += a.AmountBaseMinor
		}
		if sumActions != sumPos {
			t.Fatalf("newCash=%d: sum(actions)=%d != sum(positive deltas)=%d (sumNeg=%d)", newCash, sumActions, sumPos, sumNeg)
		}
	}

	// Live FX update must immediately reflect in GetAssetAllocation.
	if err := v.SetFXRate("USD", 1.28); err != nil {
		t.Fatal(err)
	}
	fxView, err := v.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	// USD holdings total $105,000 * 1.28 = S$134,400 (was $105,000 * 1.35 = S$141,750 -> delta -S$7,350 = -735_000 minor)
	if fxView.TotalBaseMinor != 22_525_000-735_000 {
		t.Fatalf("after USD FX 1.35->1.28, TotalBaseMinor = %d, want %d", fxView.TotalBaseMinor, 22_525_000-735_000)
	}

	// Custom asset class CRUD + delete guard when holdings exist.
	customCls, err := v.SaveAssetClass(b.ID, "", "Singapore T-Bills", "#0D9488", 0, 70, "fixed", "")
	if err != nil {
		t.Fatalf("SaveAssetClass(create): %v", err)
	}
	if customCls.AssetKind != "fixed" {
		t.Fatalf("customCls.AssetKind = %q, want fixed", customCls.AssetKind)
	}
	if err := v.DeleteAssetClass(b.ID, clsByName["Global Equities"]); err == nil {
		t.Fatal("expected error deleting asset class with assigned holdings")
	}
	if err := v.DeleteAssetClass(b.ID, customCls.ID); err != nil {
		t.Fatalf("DeleteAssetClass(empty): %v", err)
	}

	// Update SRS holding value and verify persistence across ChangePassword rekey!
	if _, err := v.SaveInvestmentHolding(b.ID, srsHolding.ID, srs.ID, "Amundi Index MSCI World", "AMUNDI-WORLD", clsByName["Global Equities"], "SGD", 3_500_000, false, "Updated", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := v.ChangePassword("alloc-pass-2026", "alloc-rekeyed-9999"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	vReopen, err := Open(vp, "alloc-rekeyed-9999")
	if err != nil {
		t.Fatalf("Open after rekey: %v", err)
	}
	defer vReopen.Close()

	afterRekey, err := vReopen.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatalf("GetAssetAllocation after rekey: %v", err)
	}
	// Expected total: previous (22_525_000 - 735_000) + 200_000 (SRS 33k -> 35k) = 21_990_000
	if afterRekey.TotalBaseMinor != 21_990_000 {
		t.Fatalf("after rekey TotalBaseMinor = %d, want 21990000", afterRekey.TotalBaseMinor)
	}
	if afterRekey.UserAge != 38 || afterRekey.AgeRule != "110-age" {
		t.Fatalf("after rekey age/rule = (%d, %q), want (38, 110-age)", afterRekey.UserAge, afterRekey.AgeRule)
	}
	if len(afterRekey.Classes) != 6 {
		t.Fatalf("after rekey classes = %d, want 6", len(afterRekey.Classes))
	}
}

func TestM9EvaluateTargetFormula(t *testing.T) {
	cases := []struct {
		formula string
		age     float64
		want    int64
	}{
		{"110 - age", 35, 7500},
		{"110 - AGE", 5, 10000}, // clamped at 100%
		{"age - 10", 35, 2500},
		{"age - 10", 5, 0}, // clamped at 0%
		{"min(40, age)", 35, 3500},
		{"min(40, age)", 50, 4000},
		{"max(15, age / 2)", 40, 2000},
		{"max(15, age / 2)", 20, 1500},
		{"clamp(110 - age, 20, 80)", 20, 8000},
		{"clamp(110 - age, 20, 80)", 95, 2000},
		{"(100 - age) * 0.5 + 10", 40, 4000},
		{"0", 35, 0},
		{"12.5", 35, 1250},
		{"-10 + 35", 35, 2500},
	}
	for _, tc := range cases {
		got, err := EvaluateTargetFormula(tc.formula, tc.age)
		if err != nil {
			t.Fatalf("EvaluateTargetFormula(%q, %v) unexpected error: %v", tc.formula, tc.age, err)
		}
		if got != tc.want {
			t.Fatalf("EvaluateTargetFormula(%q, %v) = %d, want %d", tc.formula, tc.age, got, tc.want)
		}
	}

	// Invalid formulas must be rejected cleanly.
	badCases := []struct {
		formula string
		age     float64
	}{
		{"", 35},
		{"   ", 35},
		{"100 / 0", 35},
		{"100 / (age - 35)", 35},
		{"foo + 10", 35},
		{"pow(2, 3)", 35},
		{"10 + * 5", 35},
		{"(10 + 5", 35},
		{"10 + 5)", 35},
		{"min(10)", 35},
		{"clamp(10, 50, 20)", 35},
		{strings.Repeat("(", 35) + "10" + strings.Repeat(")", 35), 35},
	}
	for _, tc := range badCases {
		if got, err := EvaluateTargetFormula(tc.formula, tc.age); err == nil {
			t.Fatalf("EvaluateTargetFormula(%q, %v) succeeded with %d, expected error", tc.formula, tc.age, got)
		}
	}
}

func TestM9UnitsUnitPriceAndFormulaAutoSplit(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "m9-units-formula.huey.db")
	v, err := Create(vp, "m9-pass-2026")
	if err != nil {
		t.Fatal(err)
	}

	b, err := v.CreateBudget("M9 Portfolio", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.30); err != nil {
		t.Fatal(err)
	}

	// Simulate Schema v6 vault -> reopen to prove atomic v6->v7 column migration.
	if _, err := v.DB().Exec(`UPDATE _huey_meta SET value = '6' WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v, err = Open(vp, "m9-pass-2026")
	if err != nil {
		t.Fatalf("reopen v6->v7: %v", err)
	}
	defer v.Close()

	var ver string
	if err := v.DB().QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver); err != nil || ver != SchemaVersion {
		t.Fatalf("schema_version = %q (err=%v), want %q", ver, err, SchemaVersion)
	}

	ibkr, err := v.CreateAccount(b.ID, "IBKR", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	initView, err := v.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	clsByName := make(map[string]string)
	for _, c := range initView.Classes {
		clsByName[c.Name] = c.ID
	}

	// 2485 units of GRAB @ USD 4.85 (485 minor) = USD 12,052.25 (1_205_225 USD minor)
	// @ 1.30 SGD/USD = ConvertMinorWithRate(1_205_225, 2, 1.30, 2) = 1_566_792 SGD minor
	grab, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "Grab Holdings", "GRAB", clsByName["Global Equities"], "USD", 0, false, "NASDAQ", 2485, 485)
	if err != nil {
		t.Fatalf("SaveInvestmentHolding(GRAB): %v", err)
	}
	if grab.Units != 2485 || grab.UnitPriceMinor != 485 || grab.ValueMinor != 1_205_225 {
		t.Fatalf("GRAB holding = (units=%v, price=%d, val=%d), want (2485, 485, 1205225)", grab.Units, grab.UnitPriceMinor, grab.ValueMinor)
	}
	wantGrabBase := ConvertMinorWithRate(1_205_225, 2, 1.30, 2)
	if grab.BaseValueMinor != wantGrabBase {
		t.Fatalf("GRAB BaseValueMinor = %d, want %d", grab.BaseValueMinor, wantGrabBase)
	}

	// 10900 units of VWRA @ USD 142.50 (14250 minor) = USD 1,553,250.00 (155_325_000 USD minor)
	// @ 1.30 SGD/USD = SGD 2,019,225.00 (201_922_500 SGD minor)
	vwra, err := v.SaveInvestmentHolding(b.ID, "", ibkr.ID, "Vanguard FTSE All-World", "VWRA", clsByName["Global Equities"], "USD", 0, false, "LSE", 10900, 14250)
	if err != nil {
		t.Fatalf("SaveInvestmentHolding(VWRA): %v", err)
	}
	if vwra.Units != 10900 || vwra.UnitPriceMinor != 14250 || vwra.ValueMinor != 155_325_000 {
		t.Fatalf("VWRA holding = (units=%v, price=%d, val=%d), want (10900, 14250, 155325000)", vwra.Units, vwra.UnitPriceMinor, vwra.ValueMinor)
	}
	if vwra.BaseValueMinor != 201_922_500 {
		t.Fatalf("VWRA BaseValueMinor = %d, want 201922500", vwra.BaseValueMinor)
	}

	// Formula-based target allocation with equal remainder split across 3 blank classes:
	// age=35:
	// - Global Equities: "110 - age" -> 7500 bps (75.00%)
	// - Real Estate / REITs: "0" -> 0 bps (isAutoSplit=false)
	// - Alternatives: "0" -> 0 bps (isAutoSplit=false)
	// - Blank classes (Bonds, CPF, Cash): remaining 2500 bps split equally -> 834, 833, 833 bps (sum = 10000!)
	formulas := map[string]string{
		clsByName["Global Equities"]:       "110 - age",
		clsByName["Bonds / Fixed Income"]:  "",
		clsByName["Social Security / CPF"]: "",
		clsByName["Cash & Equivalents"]:    "",
		clsByName["Real Estate / REITs"]:   "0",
		clsByName["Alternatives"]:          "0",
	}
	if err := v.SaveAllocationTargets(b.ID, 35, "formula", nil, formulas); err != nil {
		t.Fatalf("SaveAllocationTargets(formula): %v", err)
	}

	// Invalid formula must be rejected on save.
	if err := v.SaveAllocationTargets(b.ID, 35, "formula", nil, map[string]string{
		clsByName["Global Equities"]: "unknown_var + 10",
	}); err == nil {
		t.Fatal("expected SaveAllocationTargets to reject unknown_var formula")
	}

	view35, err := v.GetAssetAllocation(b.ID, 500_000)
	if err != nil {
		t.Fatalf("GetAssetAllocation(age=35): %v", err)
	}
	if view35.TotalBaseMinor != wantGrabBase+201_922_500 {
		t.Fatalf("TotalBaseMinor = %d, want %d", view35.TotalBaseMinor, wantGrabBase+201_922_500)
	}
	if view35.TargetSumBps != 10000 {
		t.Fatalf("TargetSumBps = %d, want 10000", view35.TargetSumBps)
	}
	gotByName := make(map[string]AssetClassSummary)
	var sumDelta int64
	for _, c := range view35.Classes {
		gotByName[c.Name] = c
		sumDelta += c.DeltaBaseMinor
	}
	if gotByName["Global Equities"].TargetPctBps != 7500 || gotByName["Global Equities"].IsAutoSplit {
		t.Fatalf("Global Equities = (%d, auto=%v), want (7500, false)", gotByName["Global Equities"].TargetPctBps, gotByName["Global Equities"].IsAutoSplit)
	}
	if gotByName["Real Estate / REITs"].TargetPctBps != 0 || gotByName["Real Estate / REITs"].IsAutoSplit {
		t.Fatalf("REITs = (%d, auto=%v), want (0, false)", gotByName["Real Estate / REITs"].TargetPctBps, gotByName["Real Estate / REITs"].IsAutoSplit)
	}
	if gotByName["Bonds / Fixed Income"].TargetPctBps != 834 || !gotByName["Bonds / Fixed Income"].IsAutoSplit {
		t.Fatalf("Bonds = (%d, auto=%v), want (834, true)", gotByName["Bonds / Fixed Income"].TargetPctBps, gotByName["Bonds / Fixed Income"].IsAutoSplit)
	}
	if gotByName["Social Security / CPF"].TargetPctBps != 833 || !gotByName["Social Security / CPF"].IsAutoSplit {
		t.Fatalf("CPF = (%d, auto=%v), want (833, true)", gotByName["Social Security / CPF"].TargetPctBps, gotByName["Social Security / CPF"].IsAutoSplit)
	}
	if gotByName["Cash & Equivalents"].TargetPctBps != 833 || !gotByName["Cash & Equivalents"].IsAutoSplit {
		t.Fatalf("Cash = (%d, auto=%v), want (833, true)", gotByName["Cash & Equivalents"].TargetPctBps, gotByName["Cash & Equivalents"].IsAutoSplit)
	}
	if sumDelta != 500_000 {
		t.Fatalf("sum(DeltaBaseMinor) = %d, want 500000", sumDelta)
	}

	// Updating age to 45 dynamically recomputes "110 - age" -> 6500 bps and auto-splits 3500 -> 1167, 1167, 1166.
	if err := v.SaveAllocationTargets(b.ID, 45, "formula", nil, nil); err != nil {
		t.Fatalf("SaveAllocationTargets(age=45): %v", err)
	}
	view45, err := v.GetAssetAllocation(b.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if view45.TargetSumBps != 10000 {
		t.Fatalf("age=45 TargetSumBps = %d, want 10000", view45.TargetSumBps)
	}
	for _, c := range view45.Classes {
		switch c.Name {
		case "Global Equities":
			if c.TargetPctBps != 6500 {
				t.Fatalf("age=45 Equities = %d, want 6500", c.TargetPctBps)
			}
		case "Bonds / Fixed Income":
			if c.TargetPctBps != 1167 || !c.IsAutoSplit {
				t.Fatalf("age=45 Bonds = (%d, %v), want (1167, true)", c.TargetPctBps, c.IsAutoSplit)
			}
		case "Social Security / CPF":
			if c.TargetPctBps != 1167 || !c.IsAutoSplit {
				t.Fatalf("age=45 CPF = (%d, %v), want (1167, true)", c.TargetPctBps, c.IsAutoSplit)
			}
		case "Cash & Equivalents":
			if c.TargetPctBps != 1166 || !c.IsAutoSplit {
				t.Fatalf("age=45 Cash = (%d, %v), want (1166, true)", c.TargetPctBps, c.IsAutoSplit)
			}
		}
	}
}
