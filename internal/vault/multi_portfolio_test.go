package vault

import (
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecimal24PrecisionAndCryptoArithmetic(t *testing.T) {
	// ETH wei (18 dp), BTC satoshis (8 dp), micro-cap token (24 dp), and >int64 max balances.
	eth1, err := ParseDecimal("1.123456789012345678")
	if err != nil {
		t.Fatalf("parse eth1: %v", err)
	}
	eth2, err := ParseDecimal("0.000000000000000002")
	if err != nil {
		t.Fatalf("parse eth2: %v", err)
	}
	sumEth := eth1.Add(eth2)
	if got := sumEth.String(); got != "1.123456789012345680" {
		t.Fatalf("expected 1.123456789012345680, got %s", got)
	}
	if got := sumEth.TrimString(); got != "1.12345678901234568" {
		t.Fatalf("expected trimmed 1.12345678901234568, got %s", got)
	}

	btc, err := ParseDecimal("21000000.00000001")
	if err != nil {
		t.Fatalf("parse btc: %v", err)
	}
	if btc.Scale != 8 || btc.String() != "21000000.00000001" {
		t.Fatalf("unexpected btc decimal: %+v", btc)
	}

	micro, err := ParseDecimal("0.000000000000000000000001") // 1e-24
	if err != nil {
		t.Fatalf("parse 24dp: %v", err)
	}
	huge, err := ParseDecimal("999999999999999999999999999999.000000000000000000000000") // far exceeds int64 max
	if err != nil {
		t.Fatalf("parse huge: %v", err)
	}
	hugePlusMicro := huge.Add(micro)
	if got := hugePlusMicro.String(); got != "999999999999999999999999999999.000000000000000000000001" {
		t.Fatalf("huge + 1e-24 drift: got %s", got)
	}

	// Reject >24 decimals, NaN, Inf, garbage.
	for _, bad := range []string{
		"", "   ", "NaN", "Inf", "-Inf", "Infinity",
		"0." + strings.Repeat("0", 24) + "1", // 25 dp
		"1.2.3", "1e-5", "abc", "--1",
	} {
		if _, err := ParseDecimal(bad); err == nil {
			t.Fatalf("expected ParseDecimal(%q) to fail", bad)
		}
	}

	// Largest-remainder allocation invariant: sum(parts) == total exactly.
	total, _ := ParseDecimal("100.00")
	weights := []*big.Rat{big.NewRat(1, 1), big.NewRat(1, 1), big.NewRat(1, 1)}
	parts, err := LargestRemainderAllocate(total, weights, 2)
	if err != nil {
		t.Fatalf("largest remainder: %v", err)
	}
	acc := ZeroDecimal(2)
	for _, p := range parts {
		acc = acc.Add(p)
	}
	if !acc.Equal(total) {
		t.Fatalf("largest remainder sum mismatch: got %s, want %s", acc.String(), total.String())
	}
}

func TestExactRationalFormulaEngine(t *testing.T) {
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	vars := map[string]*big.Rat{
		"age":        big.NewRat(35, 1),
		"university": big.NewRat(2040, 1),
	}

	cases := []struct {
		expr string
		want string
	}{
		{"130 - {age}", "95"},
		{"130 - age", "95"},
		{"max(({university} - {current_year}) / 18 * 100, 0)", "77.777778"}, // 14/18*100 = 700/9
		{"clamp(110 - {age}, 20, 80)", "75"},
		{"min(50, 20, 30)", "20"},
		{"abs(-42.5)", "42.5"},
		{"round(33.6)", "34"},
		{"floor(33.9)", "33"},
		{"floor(-1.1)", "-2"},
		{"ceil(33.1)", "34"},
		{"ceil(-1.9)", "-1"},
		{"2 ^ 3 ^ 2", "512"}, // right-associative: 2^(3^2) = 512
		{"{current_month} + {current_day}", "21"},
		{"1/3 + 1/3 + 1/3", "1"}, // exact rational, zero float64 drift!
	}

	for _, tc := range cases {
		r, err := EvaluateFormulaRat(tc.expr, vars, now)
		if err != nil {
			t.Fatalf("EvaluateFormulaRat(%q) failed: %v", tc.expr, err)
		}
		got := DecimalFromRat(r, 6).TrimString()
		if got != tc.want {
			t.Fatalf("EvaluateFormulaRat(%q) = %s, want %s", tc.expr, got, tc.want)
		}
	}

	// Verify exact rational equality for 1/3 + 1/3 + 1/3 == 1/1.
	r, err := EvaluateFormulaRat("1/3 + 1/3 + 1/3", nil, now)
	if err != nil || r.Cmp(big.NewRat(1, 1)) != 0 {
		t.Fatalf("expected exact 1/1, got %v (err=%v)", r, err)
	}

	// DoS / error guards.
	for _, bad := range []string{
		"1 / 0",
		"2 ^ 100",
		"2 ^ -100",
		"0 ^ -1",
		"2 ^ 1.5",
		"{unknown_var}",
		"unknown_fn(1, 2)",
		strings.Repeat("(", 40) + "1" + strings.Repeat(")", 40),
		"clamp(10, 50, 20)",
	} {
		if _, err := EvaluateFormulaRat(bad, vars, now); err == nil {
			t.Fatalf("expected formula %q to fail", bad)
		}
	}
}

func TestMultiPortfolioZeroDoubleCountingDriftAndTaxLocation(t *testing.T) {
	v, bud := openTestVaultWithBudget(t, "Personal", "USD")
	defer v.Close()

	// Create a second budget to prove vault-global aggregation across budgets!
	bud2, err := v.CreateBudget("Retirement", "USD", false)
	if err != nil {
		t.Fatalf("create second budget: %v", err)
	}

	// Accounts: 401K (in bud2), SRS (in bud), Taxable (in bud).
	acc401K, err := v.CreateAccount(bud2.ID, "401K", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatalf("create 401K: %v", err)
	}
	accSRS, err := v.CreateAccount(bud.ID, "SRS", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatalf("create SRS: %v", err)
	}
	accTaxable, err := v.CreateAccount(bud.ID, "Taxable", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatalf("create Taxable: %v", err)
	}

	// Create VWRA asset in BOTH budgets ($100/unit) and ETH asset (18 decimals, $2000/unit) in bud.
	vwra1, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VWRA", Name: "Vanguard FTSE All-World", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 4, UnitPriceDecimal: "100",
	})
	if err != nil {
		t.Fatalf("save VWRA1: %v", err)
	}
	vwra2, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud2.ID, Code: "VWRA", Name: "Vanguard FTSE All-World", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 4, UnitPriceDecimal: "100",
	})
	if err != nil {
		t.Fatalf("save VWRA2: %v", err)
	}
	ethAsset, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "ETH", Name: "Ethereum", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 18, UnitPriceDecimal: "2000",
	})
	if err != nil {
		t.Fatalf("save ETH: %v", err)
	}

	// Holdings:
	// - VWRA: 60 units in Taxable ($6000) + 40 units in 401K ($4000) = 100 units total ($10,000)
	// - ETH:  1.123456789012345678 units in Taxable ($2246.91)
	posTaxVWRA, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: accTaxable.ID, AssetID: vwra1.ID,
		OpeningUnitsDecimal: "60", OpeningUnitPriceDecimal: "100", OpeningDate: "2026-01-01",
	})
	if err != nil {
		t.Fatalf("create Taxable VWRA pos: %v", err)
	}
	if _, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud2.ID, AccountID: acc401K.ID, AssetID: vwra2.ID,
		OpeningUnitsDecimal: "40", OpeningUnitPriceDecimal: "100", OpeningDate: "2026-01-01",
	}); err != nil {
		t.Fatalf("create 401K VWRA pos: %v", err)
	}
	if _, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: accTaxable.ID, AssetID: ethAsset.ID,
		OpeningUnitsDecimal: "1.123456789012345678", OpeningUnitPriceDecimal: "2000", OpeningDate: "2026-01-01",
	}); err != nil {
		t.Fatalf("create ETH pos: %v", err)
	}

	// Create 2 vault-global portfolios.
	pMain, err := v.SavePortfolio(SavePortfolioRequest{Name: "Main Retirement", BaseCurrency: "USD"})
	if err != nil {
		t.Fatalf("create Main portfolio: %v", err)
	}
	pKids, err := v.SavePortfolio(SavePortfolioRequest{Name: "Kids Education", BaseCurrency: "USD"})
	if err != nil {
		t.Fatalf("create Kids portfolio: %v", err)
	}

	// Add variable {age} = 40 to Main portfolio.
	if _, err := v.SavePortfolioVariable(SavePortfolioVariableRequest{
		PortfolioID: pMain.ID, Name: "age", ValueDecimal: "40",
	}); err != nil {
		t.Fatalf("save age var: %v", err)
	}

	// Asset classes in Main: Equities = "110 - {age}" (70%), Crypto = "" (auto-split 30%).
	clsEq, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: pMain.ID, Name: "Equities", TargetFormula: "110 - {age}",
	})
	if err != nil {
		t.Fatalf("save Equities class: %v", err)
	}
	clsCrypto, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: pMain.ID, Name: "Crypto", TargetFormula: "",
	})
	if err != nil {
		t.Fatalf("save Crypto class: %v", err)
	}
	clsKidsEq, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: pKids.ID, Name: "Growth", TargetFormula: "100",
	})
	if err != nil {
		t.Fatalf("save Kids Growth class: %v", err)
	}

	// Mix earmark modes on VWRA (total 100 units = $10,000):
	// - Main: 60% (= 60 units)
	// - Kids: fixed_value $3000 USD (= 30 units) -> total 90 units (10 units unmarked)
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pMain.ID, AssetClassID: clsEq.ID, AssetCode: "VWRA",
		Mode: EarmarkModePercent, AmountDecimal: "60",
	}); err != nil {
		t.Fatalf("earmark VWRA 60%%: %v", err)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pKids.ID, AssetClassID: clsKidsEq.ID, AssetCode: "VWRA",
		Mode: EarmarkModeFixedValue, AmountDecimal: "3000", CurrencyCode: "USD",
	}); err != nil {
		t.Fatalf("earmark VWRA $3000: %v", err)
	}

	// Strict write-time cap: trying to add 20 fixed_units to Kids (or another class) must fail (60+30+20 > 100)!
	clsMainExtra, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: pMain.ID, Name: "Extra", TargetFormula: "0",
	})
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pMain.ID, AssetClassID: clsMainExtra.ID, AssetCode: "VWRA",
		Mode: EarmarkModeFixedUnits, AmountDecimal: "20",
	}); err == nil {
		t.Fatalf("expected write-time cap error when earmarking >100%% of VWRA")
	}
	// Clean up unused Extra class.
	if err := v.DeletePortfolioAssetClass(pMain.ID, clsMainExtra.ID); err != nil {
		t.Fatalf("delete Extra class: %v", err)
	}

	// Earmark exact 18-decimal ETH into Crypto class.
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pMain.ID, AssetClassID: clsCrypto.ID, AssetCode: "ETH",
		Mode: EarmarkModeFixedUnits, AmountDecimal: "1.000000000000000001",
	}); err != nil {
		t.Fatalf("earmark ETH 18dp: %v", err)
	}

	// Verify aggregated assets view: VWRA has 100 total, 90 earmarked, 10 unmarked across 2 accounts in 2 budgets!
	agg, err := v.GetAggregatedAssets("USD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets: %v", err)
	}
	var vwraView, ethView *AggregatedAssetView
	for i := range agg {
		switch agg[i].AssetCode {
		case "VWRA":
			vwraView = &agg[i]
		case "ETH":
			ethView = &agg[i]
		}
	}
	if vwraView == nil || ethView == nil {
		t.Fatalf("expected VWRA and ETH in aggregated assets, got %+v", agg)
	}
	if vwraView.TotalUnitsDecimal != "100" || vwraView.EarmarkedUnitsDecimal != "90" || vwraView.UnmarkedUnitsDecimal != "10" {
		t.Fatalf("unexpected VWRA aggregation: total=%s earmarked=%s unmarked=%s",
			vwraView.TotalUnitsDecimal, vwraView.EarmarkedUnitsDecimal, vwraView.UnmarkedUnitsDecimal)
	}
	if len(vwraView.Accounts) != 2 {
		t.Fatalf("expected 2 accounts for VWRA across 2 budgets, got %d", len(vwraView.Accounts))
	}
	if ethView.UnmarkedUnitsDecimal != "0.123456789012345677" {
		t.Fatalf("expected exact 18dp unmarked ETH 0.123456789012345677, got %s", ethView.UnmarkedUnitsDecimal)
	}

	// Configure Tax-Location Account Priorities for Equities: 401K (highest) -> SRS -> Taxable (lowest).
	if _, err := v.SetPortfolioAccountPriorities(SetPortfolioAccountPrioritiesRequest{
		PortfolioID:  pMain.ID,
		AssetClassID: clsEq.ID,
		AccountIDs:   []string{acc401K.ID, accSRS.ID, accTaxable.ID},
	}); err != nil {
		t.Fatalf("set account priorities: %v", err)
	}

	// Evaluate Main portfolio with $2,000 new cash:
	// Current: Equities = $6000 (VWRA 60%), Crypto = $2000 (ETH 1.000000000000000001) -> Total = $8000
	// Projected = $10,000 -> Equities target 70% ($7000, BUY $1000 in 401K), Crypto target 30% ($3000, BUY $1000).
	eval, err := v.EvaluatePortfolio(pMain.ID, "2000")
	if err != nil {
		t.Fatalf("EvaluatePortfolio: %v", err)
	}
	if eval.TargetSumWarning != "" {
		t.Fatalf("unexpected target sum warning: %s", eval.TargetSumWarning)
	}
	foundBuy401K := false
	for _, rec := range eval.AssetRecommendations {
		if rec.AssetCode == "VWRA" && rec.Action == "BUY" && rec.AccountID == acc401K.ID {
			foundBuy401K = true
		}
	}
	if !foundBuy401K {
		t.Fatalf("expected BUY VWRA recommendation directed to highest-priority 401K, got %+v", eval.AssetRecommendations)
	}
	// Tax-location hint should fire because VWRA is held in Taxable while 401K is highest priority!
	foundTaxHint := false
	for _, h := range eval.TaxLocationHints {
		if h.AssetCode == "VWRA" && h.CurrentAccountID == accTaxable.ID && h.PreferredAccountID == acc401K.ID {
			foundTaxHint = true
		}
	}
	if !foundTaxHint {
		t.Fatalf("expected TaxLocationHint for VWRA in Taxable -> 401K, got %+v", eval.TaxLocationHints)
	}

	// Live drift protection test: sell 55 units of VWRA from Taxable (leaving 45 total units across vault).
	// Saved earmarks still request: Main 60% (27 units) + Kids $3000 (30 units) = 57 units > 45 units!
	// Engine must proportionally scale so sum(effective) == 45 units EXACTLY and emit over-earmark warning.
	sellQty := int64(-55 * 10000)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accTaxable.ID, PositionID: posTaxVWRA.ID,
		Date: "2026-02-01", QuantityScaled: &sellQty, UnitPriceMicros: 100_000_000, Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("sell 55 VWRA: %v", err)
	}

	aggAfter, err := v.GetAggregatedAssets("USD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets after sell: %v", err)
	}
	var vwraAfter *AggregatedAssetView
	for i := range aggAfter {
		if aggAfter[i].AssetCode == "VWRA" {
			vwraAfter = &aggAfter[i]
		}
	}
	if vwraAfter == nil || !vwraAfter.OverEarmarked || vwraAfter.OverEarmarkWarning == "" {
		t.Fatalf("expected over-earmark warning after sell, got %+v", vwraAfter)
	}
	if vwraAfter.TotalUnitsDecimal != "45" || vwraAfter.EarmarkedUnitsDecimal != "45" || vwraAfter.UnmarkedUnitsDecimal != "0" {
		t.Fatalf("live drift proportional scaling must sum to 100%% (45 units) with 0 unmarked: got total=%s earmarked=%s unmarked=%s",
			vwraAfter.TotalUnitsDecimal, vwraAfter.EarmarkedUnitsDecimal, vwraAfter.UnmarkedUnitsDecimal)
	}

	// Verify SELL recommendation draws from lowest-priority account (Taxable) before 401K when Equities is overweight!
	// Set Equities target = 10%, Crypto target = 90% so Equities must SELL.
	if _, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		ID: clsEq.ID, PortfolioID: pMain.ID, Name: "Equities", TargetFormula: "10",
	}); err != nil {
		t.Fatalf("update Equities target to 10: %v", err)
	}
	evalSell, err := v.EvaluatePortfolio(pMain.ID, "0")
	if err != nil {
		t.Fatalf("EvaluatePortfolio sell: %v", err)
	}
	if len(evalSell.AssetRecommendations) == 0 {
		t.Fatalf("expected asset rebalance recommendations")
	}
	var firstVWRASell *RebalanceRecommendation
	for i := range evalSell.AssetRecommendations {
		r := &evalSell.AssetRecommendations[i]
		if r.AssetCode == "VWRA" && r.Action == "SELL" {
			firstVWRASell = r
			break
		}
	}
	if firstVWRASell == nil || firstVWRASell.AccountID != accTaxable.ID {
		t.Fatalf("expected first VWRA SELL from lowest-priority Taxable account, got %+v", firstVWRASell)
	}
}

func TestSchemaV18ToV19ToV20MigrationAndRekeyAndQueryPlans(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "legacy_v18.huey.db")
	pass := "test-pass-v18"

	// 1. Build an authentic encrypted Schema v18 vault directly.
	salt, err := generateSalt()
	if err != nil {
		t.Fatalf("generateSalt: %v", err)
	}
	key := DeriveKey(pass, salt)
	if err := writeSaltFile(saltFilePath(vaultPath), salt); err != nil {
		t.Fatalf("writeSaltFile: %v", err)
	}
	db, err := openEncryptedDB(vaultPath, key)
	if err != nil {
		t.Fatalf("openEncryptedDB: %v", err)
	}
	if err := execSchemaV18(db); err != nil {
		t.Fatalf("execSchemaV18: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for k, val := range map[string]string{"app": MetaAppID, "schema_version": "18", "cipher": CipherLabel, "created_at": now} {
		if _, err := db.Exec(`INSERT INTO _huey_meta (key, value) VALUES (?, ?)`, k, val); err != nil {
			t.Fatalf("meta %s: %v", k, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO budgets (id, name, currency_code, created_at) VALUES ('b1', 'Main', 'USD', ?)`, now); err != nil {
		t.Fatalf("insert budget: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO fx_rates (currency_code, rate_to_base, updated_at) VALUES ('USD', 1.0, ?), ('SGD', 0.745, ?)`, now, now); err != nil {
		t.Fatalf("insert fx: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO accounts (id, budget_id, name, account_type) VALUES ('a1', 'b1', 'Brokerage', 'InvestmentAccount')`); err != nil {
		t.Fatalf("insert acc: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO master_categories (id, budget_id, name) VALUES ('mc1', 'b1', 'Living')`); err != nil {
		t.Fatalf("insert mc: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO categories (id, budget_id, master_category_id, name, target_amount_minor, allocation_asset_class_id) VALUES ('c1', 'b1', 'mc1', 'Groceries', 50000, 'ac1')`); err != nil {
		t.Fatalf("insert cat: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places) VALUES ('b1', '2026-01', 'c1', 500000, 50000, 2)`); err != nil {
		t.Fatalf("insert mb: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO asset_classes (id, budget_id, name, target_pct_bps, target_formula, sort_order) VALUES ('ac1', 'b1', 'Equities', 7000, '110 - age', 0)`); err != nil {
		t.Fatalf("insert ac: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO allocation_settings (budget_id, user_age, age_rule) VALUES ('b1', 38, 'formula')`); err != nil {
		t.Fatalf("insert alloc_settings: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO assets (id, budget_id, code, name, kind, quote_currency, precision, asset_class_id, unit_price_micros) VALUES ('ast1', 'b1', 'VWRA', 'VWRA', 'security', 'USD', 4, 'ac1', 125500000)`); err != nil {
		t.Fatalf("insert asset: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO positions (id, budget_id, account_id, asset_id, on_budget, in_allocation, asset_class_override_id) VALUES ('p1', 'b1', 'a1', 'ast1', 0, 1, '')`); err != nil {
		t.Fatalf("insert pos: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO asset_prices (asset_id, date, price_micros, rate, quote_currency) VALUES ('ast1', '2026-01-15', 125500000, 0, 'USD')`); err != nil {
		t.Fatalf("insert ap: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO transactions (id, budget_id, account_id, position_id, date, amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros, base_amount_minor, base_decimal_places, fx_rate, exchange_rate)
		VALUES ('t1', 'b1', 'a1', 'p1', '2026-01-15', 0, 0, 4, 100000, 125500000, 125500, 2, 1.0, 1.0)
	`); err != nil {
		t.Fatalf("insert tx: %v", err)
	}

	// 2. Explicitly test v18 -> v19 interim migration!
	if err := MigrateV18ToV19(db); err != nil {
		t.Fatalf("MigrateV18ToV19: %v", err)
	}
	var ver string
	if err := db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver); err != nil || ver != "19" {
		t.Fatalf("expected schema_version '19' after interim migration, got %q (err=%v)", ver, err)
	}
	// Verify v19 interim has BOTH legacy and new columns, and migrated {age} = 38 + portfolio + earmark.
	if ok, _ := columnExists(db, "transactions", "amount_minor"); !ok {
		t.Fatalf("v19 interim should still have legacy transactions.amount_minor")
	}
	if ok, _ := columnExists(db, "transactions", "amount_int"); !ok {
		t.Fatalf("v19 interim must have transactions.amount_int")
	}
	var ageInt string
	if err := db.QueryRow(`SELECT value_int FROM portfolio_variables WHERE name = 'age'`).Scan(&ageInt); err != nil || ageInt != "38" {
		t.Fatalf("expected migrated {age} variable = '38', got %q (err=%v)", ageInt, err)
	}
	var earmarkedCode string
	if err := db.QueryRow(`SELECT asset_code FROM portfolio_earmarks LIMIT 1`).Scan(&earmarkedCode); err != nil || earmarkedCode != "VWRA" {
		t.Fatalf("expected migrated VWRA earmark, got %q (err=%v)", earmarkedCode, err)
	}

	// 3. Explicitly test v19 -> v20 clean migration!
	if err := MigrateV19ToV20(db); err != nil {
		t.Fatalf("MigrateV19ToV20: %v", err)
	}
	if err := db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver); err != nil || ver != "20" {
		t.Fatalf("expected schema_version '20', got %q (err=%v)", ver, err)
	}
	// Verify ALL legacy columns and tables are dropped in v20!
	for _, dropped := range []struct{ tbl, col string }{
		{"fx_rates", "rate_to_base"},
		{"categories", "target_amount_minor"},
		{"categories", "allocation_asset_class_id"},
		{"monthly_budgets", "budgeted_minor"},
		{"transactions", "amount_minor"},
		{"transactions", "quantity_scaled"},
		{"transactions", "unit_price_micros"},
		{"transactions", "fx_rate"},
		{"sub_transactions", "amount_minor"},
		{"scheduled_transactions", "amount"},
		{"assets", "unit_price_micros"},
		{"positions", "in_allocation"},
		{"positions", "asset_class_override_id"},
		{"asset_prices", "price_micros"},
	} {
		if ok, _ := columnExists(db, dropped.tbl, dropped.col); ok {
			t.Fatalf("v20 clean schema must drop %s.%s", dropped.tbl, dropped.col)
		}
	}
	if ok, _ := tableExists(db, "allocation_settings"); ok {
		t.Fatalf("v20 clean schema must drop allocation_settings table")
	}

	// Verify EXPLAIN QUERY PLAN hits covering indexes on hot v20 queries.
	var eqpDetail strings.Builder
	eqpRows, err := db.Query(`
		EXPLAIN QUERY PLAN
		SELECT position_id, cleared, quantity_int, quantity_scale, base_amount_int, base_amount_scale
		FROM transactions
		WHERE budget_id = 'b1' AND position_id != ''
	`)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	for eqpRows.Next() {
		var id, parent, notused int
		var detail string
		if err := eqpRows.Scan(&id, &parent, &notused, &detail); err == nil {
			eqpDetail.WriteString(detail + "\n")
		}
	}
	eqpRows.Close()
	if !strings.Contains(eqpDetail.String(), "USING COVERING INDEX") || strings.Contains(eqpDetail.String(), "USE TEMP B-TREE") {
		t.Fatalf("expected USING COVERING INDEX without temp B-tree, got:\n%s", eqpDetail.String())
	}

	_ = db.Close()

	// 4. Re-open through Vault.Open (idempotency) + ChangePassword dynamic sqlite_master rekeying!
	v, err := Open(vaultPath, pass)
	if err != nil {
		t.Fatalf("reopen v20 vault: %v", err)
	}
	defer v.Close()

	ports, err := v.ListPortfolios()
	if err != nil || len(ports) != 1 {
		t.Fatalf("expected 1 migrated portfolio after reopen, got %d (err=%v)", len(ports), err)
	}

	if err := v.ChangePassword(pass, "new-secure-pass-v20"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	// Verify all multi-portfolio data survived dynamic rekeying!
	eval, err := v.EvaluatePortfolio(ports[0].ID, "0")
	if err != nil {
		t.Fatalf("EvaluatePortfolio after ChangePassword: %v", err)
	}
	if len(eval.Variables) != 1 || eval.Variables[0].Name != "age" || eval.Variables[0].ValueDecimal != "38" {
		t.Fatalf("expected {age}=38 after rekey, got %+v", eval.Variables)
	}
	if len(eval.Classes) != 1 || eval.Classes[0].TargetPctDecimal != "72" {
		t.Fatalf("expected Equities target 110-38=72%% after rekey, got %+v", eval.Classes)
	}
}

func TestConcurrentEarmarksRaceCapProtection(t *testing.T) {
	v, bud := openTestVaultWithBudget(t, "Race", "USD")
	defer v.Close()

	acc, err := v.CreateAccount(bud.ID, "Crypto Wallet", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	btc, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "BTC", Name: "Bitcoin", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 8, UnitPriceDecimal: "50000",
	})
	if err != nil {
		t.Fatalf("save BTC: %v", err)
	}
	if _, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, AssetID: btc.ID,
		OpeningUnitsDecimal: "10.00000000", OpeningUnitPriceDecimal: "50000", OpeningDate: "2026-01-01",
	}); err != nil {
		t.Fatalf("create BTC pos: %v", err)
	}

	// Create 12 portfolios, each with 1 class, then race 12 goroutines each trying to earmark 15% of BTC.
	// At most 6 can succeed (6 * 15% = 90% <= 100%; 7 * 15% = 105% > 100%).
	const n = 12
	type target struct{ portID, clsID string }
	targets := make([]target, n)
	for i := 0; i < n; i++ {
		p, err := v.SavePortfolio(SavePortfolioRequest{Name: fmt.Sprintf("P-%d", i), BaseCurrency: "USD"})
		if err != nil {
			t.Fatalf("create portfolio %d: %v", i, err)
		}
		c, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: p.ID, Name: "Crypto"})
		if err != nil {
			t.Fatalf("create class %d: %v", i, err)
		}
		targets[i] = target{portID: p.ID, clsID: c.ID}
	}

	var succeeded int64
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(idx int) {
			defer wg.Done()
			_, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
				PortfolioID:   targets[idx].portID,
				AssetClassID:  targets[idx].clsID,
				AssetCode:     "BTC",
				Mode:          EarmarkModePercent,
				AmountDecimal: "15",
			})
			if err == nil {
				atomic.AddInt64(&succeeded, 1)
			}
		}(i)
	}
	wg.Wait()

	if succeeded != 6 {
		t.Fatalf("expected exactly 6 concurrent 15%% earmarks to succeed (90%% <= 100%%), got %d", succeeded)
	}

	// Verify final aggregated BTC has 90% earmarked, 10% unmarked, not over-earmarked.
	agg, err := v.GetAggregatedAssets("USD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets: %v", err)
	}
	for _, a := range agg {
		if a.AssetCode == "BTC" {
			if a.OverEarmarked || a.EarmarkedUnitsDecimal != "9" || a.UnmarkedUnitsDecimal != "1" {
				t.Fatalf("concurrent race invariant violated: %+v", a)
			}
		}
	}
}

func TestCrypto18To24DecimalEndToEndAndZeroOverflow(t *testing.T) {
	v, bud := openTestVaultWithBudget(t, "Crypto 18dp", "USD")
	defer v.Close()

	wallet, err := v.CreateAccount(bud.ID, "ETH Wallet", "InvestmentAccount", "USD", false, 50_000_000) // $50,000 cash
	if err != nil {
		t.Fatalf("create wallet: %v", err)
	}
	positions, err := v.GetPositions(bud.ID)
	if err != nil {
		t.Fatalf("get positions: %v", err)
	}
	var usdPosID string
	for _, p := range positions {
		if p.AccountID == wallet.ID && p.AssetKind == AssetKindCash {
			usdPosID = p.ID
		}
	}
	eth, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "ETH", Name: "Ethereum", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 18, UnitPriceDecimal: "3000",
	})
	if err != nil {
		t.Fatalf("save ETH: %v", err)
	}
	ethPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: wallet.ID, AssetID: eth.ID,
	})
	if err != nil {
		t.Fatalf("create ETH pos: %v", err)
	}

	// Buy 10.5 ETH (1.05e19 wei > math.MaxInt64!) for $31,500 via CreateTradeOrConvert using exact decimal strings.
	trade, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID:         bud.ID,
		Date:             "2026-06-01",
		FromPositionID:   usdPosID,
		FromUnitsDecimal: "31500.00",
		ToPositionID:     ethPos.ID,
		ToUnitsDecimal:   "10.5",
		Cleared:          "Cleared",
		Memo:             "Buy 10.5 ETH",
	})
	if err != nil {
		t.Fatalf("CreateTradeOrConvert 10.5 ETH failed: %v", err)
	}
	if trade.ToTx.QuantityDecimal != "10.5" {
		t.Fatalf("expected ToTx QuantityDecimal=10.5, got %q", trade.ToTx.QuantityDecimal)
	}

	// Verify ListAccounts computes exact MarketValue ($18,500 cash + $31,500 ETH = $50,000 = 50_000_000 milliunits).
	accs, err := v.ListAccounts(bud.ID)
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(accs) != 1 || accs[0].MarketValueInBase != 50_000_000 {
		t.Fatalf("expected MarketValueInBase=50000000 ($50,000), got %+v", accs)
	}

	// Metadata-only SaveTransaction edit on the 10.5 ETH tx must NOT truncate quantity_int!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID:         trade.ToTx.ID,
		BudgetID:   bud.ID,
		AccountID:  wallet.ID,
		PositionID: ethPos.ID,
		Date:       "2026-06-01",
		Memo:       "Buy 10.5 ETH (edited memo)",
		Cleared:    "Cleared",
	}); err != nil {
		t.Fatalf("metadata-only SaveTransaction on 10.5 ETH: %v", err)
	}
	posAfterEdit, err := v.GetPositions(bud.ID)
	if err != nil {
		t.Fatalf("GetPositions after edit: %v", err)
	}
	for _, p := range posAfterEdit {
		if p.ID == ethPos.ID && p.UnitsDecimal != "10.5" {
			t.Fatalf("10.5 ETH truncated after metadata-only edit! got %q", p.UnitsDecimal)
		}
	}

	// Reconcile ETH position to 10.500000000000000001 ETH (+1 wei) via StatementUnitsDecimal.
	rec, err := v.ReconcilePosition(ReconcilePositionRequest{
		BudgetID:              bud.ID,
		PositionID:            ethPos.ID,
		StatementUnitsDecimal: "10.500000000000000001",
		StatementDate:         "2026-06-02",
		CreateAdjustmentIfDif: true,
	})
	if err != nil {
		t.Fatalf("ReconcilePosition 18dp ETH: %v", err)
	}
	if rec.DeltaUnitsDecimal != "0.000000000000000001" {
		t.Fatalf("expected 1 wei delta, got %q", rec.DeltaUnitsDecimal)
	}

	// Verify GetReport Net Worth includes full $50,000 ($18,500 cash + $31,500 ETH).
	rep, err := v.GetReport(bud.ID, "2026-06", "2026-06")
	if err != nil {
		t.Fatalf("GetReport: %v", err)
	}
	if rep.NetWorth != 50_000_000 {
		t.Fatalf("expected GetReport NetWorth=50000000, got %d", rep.NetWorth)
	}
}

func TestReviewRegressionsFormulaEarmarksMoveAndCoveringIndexes(t *testing.T) {
	// 1. Unary minus binds looser than exponentiation: -2^2 == -4.
	r, err := EvaluateFormulaRat("-2^2", nil, time.Now())
	if err != nil || r.Cmp(big.NewRat(-4, 1)) != 0 {
		t.Fatalf("expected -2^2 == -4, got %v (err=%v)", r, err)
	}

	v, bud := openTestVaultWithBudget(t, "Regressions", "USD")
	defer v.Close()

	accLow, _ := v.CreateAccount(bud.ID, "Taxable", "InvestmentAccount", "USD", false, 0)
	accHigh, _ := v.CreateAccount(bud.ID, "Roth IRA", "InvestmentAccount", "USD", false, 0)
	vti, _ := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VTI", Name: "Total Market", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 4, UnitPriceDecimal: "100",
	})
	unpriced, _ := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "UNPRICED", Name: "Unpriced Token", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 8, UnitPriceDecimal: "0",
	})
	_, _ = v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: accLow.ID, AssetID: vti.ID,
		OpeningUnitsDecimal: "10", OpeningUnitPriceDecimal: "100", OpeningDate: "2026-01-01",
	})
	_, _ = v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: accLow.ID, AssetID: unpriced.ID,
		OpeningUnitsDecimal: "5", OpeningUnitPriceDecimal: "0", OpeningDate: "2026-01-01",
	})

	port, err := v.SavePortfolio(SavePortfolioRequest{Name: "Test Port", BaseCurrency: "USD"})
	if err != nil {
		t.Fatalf("SavePortfolio: %v", err)
	}
	tmpVar, err := v.SavePortfolioVariable(SavePortfolioVariableRequest{
		PortfolioID: port.ID, Name: "missing_var", ValueDecimal: "60",
	})
	if err != nil {
		t.Fatalf("SavePortfolioVariable: %v", err)
	}
	clsEq, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: port.ID, Name: "Equities", TargetFormula: "{missing_var}",
	})
	if err != nil {
		t.Fatalf("SavePortfolioAssetClass Equities: %v", err)
	}
	if _, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: port.ID, Name: "Bonds", TargetFormula: "", // blank auto-split sibling
	}); err != nil {
		t.Fatalf("SavePortfolioAssetClass Bonds: %v", err)
	}
	// Delete the variable so {missing_var} errors at evaluation time while Bonds is blank.
	if err := v.DeletePortfolioVariable(port.ID, tmpVar.ID); err != nil {
		t.Fatalf("DeletePortfolioVariable: %v", err)
	}

	// 2. Reject fixed_value earmark when asset has unit_price == 0.
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: port.ID, AssetClassID: clsEq.ID, AssetCode: "UNPRICED",
		Mode: EarmarkModeFixedValue, AmountDecimal: "500", CurrencyCode: "USD",
	}); err == nil {
		t.Fatalf("expected fixed_value earmark on unpriced asset to be rejected")
	}

	// 3. Save VTI earmark and set tax-location priority [Roth IRA, Taxable].
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: port.ID, AssetClassID: clsEq.ID, AssetCode: "VTI",
		Mode: EarmarkModePercent, AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("save VTI earmark: %v", err)
	}
	if _, err := v.SetPortfolioAccountPriorities(SetPortfolioAccountPrioritiesRequest{
		PortfolioID: port.ID, AssetClassID: clsEq.ID, AssetCode: "VTI",
		AccountIDs: []string{accHigh.ID, accLow.ID},
	}); err != nil {
		t.Fatalf("set priorities: %v", err)
	}

	// 4. Reject negative newCashDecimal.
	if _, err := v.EvaluatePortfolio(port.ID, "-100"); err == nil {
		t.Fatalf("expected negative newCashDecimal to be rejected")
	}

	// 5. EvaluatePortfolio surfaces TargetSumWarning even when a blank sibling masks a formula error,
	//    populates PortfolioAssetEval.AccountPriorities, and emits a MOVE recommendation.
	eval, err := v.EvaluatePortfolio(port.ID, "0")
	if err != nil {
		t.Fatalf("EvaluatePortfolio: %v", err)
	}
	if eval.TargetSumWarning == "" {
		t.Fatalf("expected TargetSumWarning when sibling formula errors, got empty")
	}
	if len(eval.Classes) < 1 || len(eval.Classes[0].Assets) != 1 || len(eval.Classes[0].Assets[0].AccountPriorities) != 2 {
		t.Fatalf("expected per-asset AccountPriorities populated on PortfolioAssetEval, got %+v", eval.Classes)
	}
	foundMove := false
	for _, rec := range eval.AssetRecommendations {
		if rec.Action == "MOVE" && rec.AssetCode == "VTI" && rec.AccountID == accHigh.ID {
			foundMove = true
		}
	}
	if !foundMove {
		t.Fatalf("expected MOVE recommendation for VTI -> Roth IRA, got %+v", eval.AssetRecommendations)
	}

	// 6. EXPLAIN QUERY PLAN on ListAllPositionTxQuantitiesGlobal asserts USING COVERING INDEX idx_tx_pos_qty_global.
	rows, err := v.DB().Query(`
		EXPLAIN QUERY PLAN
		SELECT position_id, quantity_int, quantity_scale
		FROM transactions
		WHERE position_id != ''
	`)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN global: %v", err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err == nil {
			plan.WriteString(detail)
			plan.WriteString("\n")
		}
	}
	if !strings.Contains(plan.String(), "COVERING INDEX idx_tx_pos_qty_global") {
		t.Fatalf("expected COVERING INDEX idx_tx_pos_qty_global on ListAllPositionTxQuantitiesGlobal, got:\n%s", plan.String())
	}
}

func TestLiabilityAndNegativeBalanceExclusionFromAssetAllocation(t *testing.T) {
	v, bud := openTestVaultWithBudget(t, "Liabilities", "SGD")
	defer v.Close()

	// Positive savings account: +50,000 SGD (50_000_000 milliunits).
	accSav, err := v.CreateAccount(bud.ID, "DBS Savings", "Savings", "SGD", true, 50_000_000)
	if err != nil {
		t.Fatalf("create DBS Savings: %v", err)
	}
	// Overdrawn checking account: -5,000 SGD (must be excluded from positive allocatable supply).
	if _, err := v.CreateAccount(bud.ID, "Overdrawn Checking", "Checking", "SGD", true, -5_000_000); err != nil {
		t.Fatalf("create Overdrawn Checking: %v", err)
	}
	// All liability account types (including one with a positive credit balance — still a liability account!).
	liabilityCases := []struct {
		name  string
		atype string
		bal   int64
	}{
		{"UOB One Credit Card", "CreditCard", -3_500_000},
		{"UOB One Supplementary Card", "creditcard", 200_000}, // positive credit refund still excluded
		{"HDB Mortgage", "Mortgage", -400_000_000},
		{"Car Loan", "AutoLoan", -45_000_000},
		{"Other Debt", "OtherLiability", -10_000_000},
		{"Study Loan", "StudentLoan", -20_000_000},
		{"Credit Line", "LineOfCredit", -8_000_000},
		{"Personal Loan", "PersonalLoan", -6_000_000},
		{"Medical Debt", "MedicalDebt", -2_000_000},
		{"Generic Loan", "Loan", -1_000_000},
	}
	var cardAccID string
	for _, lc := range liabilityCases {
		acc, err := v.CreateAccount(bud.ID, lc.name, lc.atype, "SGD", false, lc.bal)
		if err != nil {
			t.Fatalf("create %s (%s): %v", lc.name, lc.atype, err)
		}
		if lc.name == "UOB One Credit Card" {
			cardAccID = acc.ID
		}
	}

	// Verify GetAggregatedAssets ONLY includes DBS Savings (50,000 SGD) — zero liabilities, zero negative balances!
	agg, err := v.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets: %v", err)
	}
	var sgdView *AggregatedAssetView
	for i := range agg {
		if agg[i].AssetCode == "SGD" {
			sgdView = &agg[i]
		}
	}
	if sgdView == nil {
		t.Fatalf("expected SGD in aggregated assets, got %+v", agg)
	}
	if sgdView.TotalUnitsDecimal != "50000" || sgdView.TotalValueBase != "50000.00" {
		t.Fatalf("expected SGD total=50000 (excluding all liabilities & overdrafts), got total=%s valBase=%s",
			sgdView.TotalUnitsDecimal, sgdView.TotalValueBase)
	}
	if len(sgdView.Accounts) != 1 || sgdView.Accounts[0].AccountID != accSav.ID {
		t.Fatalf("expected ONLY DBS Savings in SGD breakdown, got %+v", sgdView.Accounts)
	}

	// Verify SavePortfolioEarmark rejects earmarking a liability account.
	port, err := v.SavePortfolio(SavePortfolioRequest{Name: "Main", BaseCurrency: "SGD"})
	if err != nil {
		t.Fatalf("create portfolio: %v", err)
	}
	cls, err := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{
		PortfolioID: port.ID, Name: "Cash", TargetFormula: "100",
	})
	if err != nil {
		t.Fatalf("create class: %v", err)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID:   port.ID,
		AssetClassID:  cls.ID,
		AssetCode:     "SGD",
		AccountID:     cardAccID,
		Mode:          EarmarkModePercent,
		AmountDecimal: "100",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "liability") {
		t.Fatalf("expected liability rejection error when earmarking CreditCard, got %v", err)
	}
}

func TestAccountScopedAndPoolEarmarksZeroDoubleCountingAndDrift(t *testing.T) {
	v, bud := openTestVaultWithBudget(t, "SG Wealth", "SGD")
	defer v.Close()

	// Create accounts all holding SGD:
	// - HDB Value: 500,000 SGD (OtherAsset)
	// - CPF Ordinary: 120,000 SGD (InvestmentAccount)
	// - OCBC SRS: 80,000 SGD (InvestmentAccount)
	// - DBS Savings: 50,000 SGD (Savings)
	// Total eligible SGD = 750,000 SGD.
	accHDB, err := v.CreateAccount(bud.ID, "HDB Value", "OtherAsset", "SGD", false, 500_000_000)
	if err != nil {
		t.Fatalf("create HDB Value: %v", err)
	}
	accCPF, err := v.CreateAccount(bud.ID, "CPF Ordinary", "InvestmentAccount", "SGD", false, 120_000_000)
	if err != nil {
		t.Fatalf("create CPF Ordinary: %v", err)
	}
	accSRS, err := v.CreateAccount(bud.ID, "OCBC SRS", "InvestmentAccount", "SGD", false, 80_000_000)
	if err != nil {
		t.Fatalf("create OCBC SRS: %v", err)
	}
	accDBS, err := v.CreateAccount(bud.ID, "DBS Savings", "Savings", "SGD", true, 50_000_000)
	if err != nil {
		t.Fatalf("create DBS Savings: %v", err)
	}

	// Portfolios:
	// 1. Net Worth -> Real Estate (100% of HDB Value = 500,000)
	// 2. Retirement -> CPF/SRS (100% of CPF Ordinary = 120,000 + 100% of OCBC SRS = 80,000 = 200,000)
	// 3. Emergency -> Cash Pool (fixed_units 30,000 from remaining SGD pool of 50,000 -> leaves 20,000 unmarked)
	pNW, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Net Worth", BaseCurrency: "SGD"})
	pRet, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Retirement", BaseCurrency: "SGD"})
	pEmg, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Emergency", BaseCurrency: "SGD"})

	clsRE, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pNW.ID, Name: "Real Estate", TargetFormula: "100"})
	clsRet, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pRet.ID, Name: "CPF & SRS", TargetFormula: "100"})
	clsCash, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pEmg.ID, Name: "Cash Reserve", TargetFormula: "100"})

	emHDB, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pNW.ID, AssetClassID: clsRE.ID, AssetCode: "SGD", AccountID: accHDB.ID,
		Mode: EarmarkModePercent, AmountDecimal: "100",
	})
	if err != nil {
		t.Fatalf("earmark HDB Value 100%%: %v", err)
	}
	if emHDB.AccountID != accHDB.ID || emHDB.AccountName != "HDB Value" {
		t.Fatalf("expected accountId=%s accountName='HDB Value', got %+v", accHDB.ID, emHDB)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pRet.ID, AssetClassID: clsRet.ID, AssetCode: "SGD", AccountID: accCPF.ID,
		Mode: EarmarkModePercent, AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("earmark CPF Ordinary 100%%: %v", err)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pRet.ID, AssetClassID: clsRet.ID, AssetCode: "SGD", AccountID: accSRS.ID,
		Mode: EarmarkModePercent, AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("earmark OCBC SRS 100%%: %v", err)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pEmg.ID, AssetClassID: clsCash.ID, AssetCode: "SGD", AccountID: "",
		Mode: EarmarkModeFixedUnits, AmountDecimal: "30000",
	}); err != nil {
		t.Fatalf("earmark 30,000 SGD pool: %v", err)
	}

	// Verify strict write-time caps:
	// (a) Exceeding 100% on HDB Value must fail.
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pEmg.ID, AssetClassID: clsCash.ID, AssetCode: "SGD", AccountID: accHDB.ID,
		Mode: EarmarkModePercent, AmountDecimal: "1",
	}); err == nil {
		t.Fatalf("expected write-time rejection when exceeding 100%% of HDB Value")
	}
	// (b) Exceeding remaining Stage 2 pool (only 20,000 unmarked left) must fail.
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pNW.ID, AssetClassID: clsRE.ID, AssetCode: "SGD", AccountID: "",
		Mode: EarmarkModeFixedUnits, AmountDecimal: "25000",
	}); err == nil {
		t.Fatalf("expected write-time rejection when exceeding remaining SGD pool")
	}
	// (c) Earmarking 40,000 of DBS Savings (account-scoped) must fail because it would leave only
	//     10,000 in the Stage 2 pool while Emergency already requires 30,000!
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pNW.ID, AssetClassID: clsRE.ID, AssetCode: "SGD", AccountID: accDBS.ID,
		Mode: EarmarkModeFixedUnits, AmountDecimal: "40000",
	}); err == nil {
		t.Fatalf("expected write-time rejection when account earmark pushes existing asset-level earmark over remaining pool")
	}

	// Verify GetAggregatedAssets totals & per-account breakdown stats (zero double-counting).
	agg, err := v.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets: %v", err)
	}
	var sgd *AggregatedAssetView
	for i := range agg {
		if agg[i].AssetCode == "SGD" {
			sgd = &agg[i]
		}
	}
	if sgd == nil {
		t.Fatalf("expected SGD aggregated asset")
	}
	if sgd.TotalUnitsDecimal != "750000" || sgd.EarmarkedUnitsDecimal != "730000" || sgd.UnmarkedUnitsDecimal != "20000" {
		t.Fatalf("expected total=750000 earmarked=730000 unmarked=20000, got total=%s earmarked=%s unmarked=%s",
			sgd.TotalUnitsDecimal, sgd.EarmarkedUnitsDecimal, sgd.UnmarkedUnitsDecimal)
	}
	if sgd.OverEarmarked {
		t.Fatalf("expected OverEarmarked=false, got warning=%q", sgd.OverEarmarkWarning)
	}
	byAcc := make(map[string]AggregatedAssetAccountBreakdown)
	for _, a := range sgd.Accounts {
		byAcc[a.AccountID] = a
	}
	if byAcc[accHDB.ID].EarmarkedUnitsDecimal != "500000" || byAcc[accHDB.ID].UnmarkedUnitsDecimal != "0" || byAcc[accHDB.ID].EarmarkedPctDecimal != "100" {
		t.Fatalf("unexpected HDB breakdown: %+v", byAcc[accHDB.ID])
	}
	if byAcc[accDBS.ID].EarmarkedUnitsDecimal != "0" || byAcc[accDBS.ID].UnmarkedUnitsDecimal != "50000" || byAcc[accDBS.ID].UnmarkedPctDecimal != "100" {
		t.Fatalf("unexpected DBS breakdown: %+v", byAcc[accDBS.ID])
	}

	// Verify EvaluatePortfolioAt on Retirement:
	// - Total = 200,000 SGD (120k CPF + 80k SRS)
	// - Even if we set DBS Savings as highest tax-location priority for CPF & SRS class,
	//   account-locked earmarks MUST NOT emit false TaxLocationHints or MOVE recommendations!
	if _, err := v.SetPortfolioAccountPriorities(SetPortfolioAccountPrioritiesRequest{
		PortfolioID:  pRet.ID,
		AssetClassID: clsRet.ID,
		AccountIDs:   []string{accDBS.ID},
	}); err != nil {
		t.Fatalf("set priorities: %v", err)
	}
	evalRet, err := v.EvaluatePortfolioAt(pRet.ID, "0", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("EvaluatePortfolioAt Retirement: %v", err)
	}
	if evalRet.TotalValueBaseDecimal != "200000.00" {
		t.Fatalf("expected Retirement total=200000.00, got %s", evalRet.TotalValueBaseDecimal)
	}
	if len(evalRet.TaxLocationHints) != 0 {
		t.Fatalf("expected 0 TaxLocationHints for account-locked earmarks, got %+v", evalRet.TaxLocationHints)
	}
	for _, rec := range evalRet.AssetRecommendations {
		if rec.Action == "MOVE" {
			t.Fatalf("expected no MOVE recommendation for account-locked earmarks, got %+v", rec)
		}
	}
	if len(evalRet.Classes) != 1 || len(evalRet.Classes[0].Assets) != 2 {
		t.Fatalf("expected 2 account-scoped assets in Retirement class, got %+v", evalRet.Classes)
	}
	for _, ae := range evalRet.Classes[0].Assets {
		if ae.AccountID == "" || ae.AccountName == "" {
			t.Fatalf("expected AccountID & AccountName on PortfolioAssetEval, got %+v", ae)
		}
	}

	// Live drift proportional scaling on Stage 1 account-scoped earmarks:
	// Add two fixed_units earmarks on DBS Savings (10,000 + 10,000 = 20,000, leaving 30,000 for Emergency pool -> exact 100%).
	pDriftA, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Drift A", BaseCurrency: "SGD"})
	pDriftB, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Drift B", BaseCurrency: "SGD"})
	clsDA, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pDriftA.ID, Name: "Cash A", TargetFormula: "100"})
	clsDB, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pDriftB.ID, Name: "Cash B", TargetFormula: "100"})
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pDriftA.ID, AssetClassID: clsDA.ID, AssetCode: "SGD", AccountID: accDBS.ID,
		Mode: EarmarkModeFixedUnits, AmountDecimal: "10000",
	}); err != nil {
		t.Fatalf("earmark DBS 10k A: %v", err)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pDriftB.ID, AssetClassID: clsDB.ID, AssetCode: "SGD", AccountID: accDBS.ID,
		Mode: EarmarkModeFixedUnits, AmountDecimal: "10000",
	}); err != nil {
		t.Fatalf("earmark DBS 10k B: %v", err)
	}
	// Withdraw 40,000 from DBS Savings -> leaves only 10,000 in DBS!
	// Now Stage 1 on DBS requests 20,000 vs 10,000 supply -> scaled 50% each (5,000 + 5,000 = 10,000),
	// AND Stage 2 pool remaining is 0 vs 30,000 requested -> scaled to 0!
	positions, _ := v.GetPositions(bud.ID)
	var dbsPosID string
	for _, p := range positions {
		if p.AccountID == accDBS.ID {
			dbsPosID = p.ID
		}
	}
	withdrawQty := int64(-40_000_00)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accDBS.ID, PositionID: dbsPosID,
		Date: "2026-06-05", Amount: -40_000_000, QuantityScaled: &withdrawQty, Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("withdraw 40k from DBS: %v", err)
	}
	aggDrift, err := v.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets after drift: %v", err)
	}
	var sgdDrift *AggregatedAssetView
	for i := range aggDrift {
		if aggDrift[i].AssetCode == "SGD" {
			sgdDrift = &aggDrift[i]
		}
	}
	if sgdDrift == nil || !sgdDrift.OverEarmarked || sgdDrift.OverEarmarkWarning == "" {
		t.Fatalf("expected OverEarmarked=true with warning after withdrawal drift, got %+v", sgdDrift)
	}
	// Total eligible SGD is now 710,000 (500k + 120k + 80k + 10k). Sum of all effective slices MUST equal 710,000 (0 double-counting)!
	if sgdDrift.TotalUnitsDecimal != "710000" || sgdDrift.EarmarkedUnitsDecimal != "710000" || sgdDrift.UnmarkedUnitsDecimal != "0" {
		t.Fatalf("drift zero-double-counting violated: total=%s earmarked=%s unmarked=%s",
			sgdDrift.TotalUnitsDecimal, sgdDrift.EarmarkedUnitsDecimal, sgdDrift.UnmarkedUnitsDecimal)
	}
	for _, a := range sgdDrift.Accounts {
		if a.AccountID == accDBS.ID {
			if !a.OverEarmarked || a.OverEarmarkWarning == "" || a.EarmarkedUnitsDecimal != "10000" || a.UnmarkedUnitsDecimal != "0" {
				t.Fatalf("expected DBS account scaled to 10000 with warning, got %+v", a)
			}
		}
	}
}

func TestSchemaV20ToV21MigrationPreservesEarmarksAndAllowsAccountScoped(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "legacy_v20.huey.db")
	pass := "test-pass-v20"

	// 1. Create a vault, then downgrade portfolio_earmarks to authentic Schema v20 DDL (no account_id column)
	//    and schema_version = '20' with an existing earmark row.
	v0, err := Create(vaultPath, pass)
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	bud, err := v0.CreateBudget("Main", "SGD", false)
	if err != nil {
		t.Fatalf("create budget: %v", err)
	}
	accA, err := v0.CreateAccount(bud.ID, "DBS Savings", "Savings", "SGD", true, 100_000_000)
	if err != nil {
		t.Fatalf("create accA: %v", err)
	}
	accB, err := v0.CreateAccount(bud.ID, "HDB Value", "OtherAsset", "SGD", false, 400_000_000)
	if err != nil {
		t.Fatalf("create accB: %v", err)
	}
	port, err := v0.SavePortfolio(SavePortfolioRequest{Name: "Core", BaseCurrency: "SGD"})
	if err != nil {
		t.Fatalf("create portfolio: %v", err)
	}
	cls, err := v0.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: port.ID, Name: "Wealth", TargetFormula: "100"})
	if err != nil {
		t.Fatalf("create class: %v", err)
	}

	db := v0.DB()
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("fk off: %v", err)
	}
	if _, err := db.Exec(`
		DROP TABLE portfolio_earmarks;
		CREATE TABLE portfolio_earmarks (
			id TEXT PRIMARY KEY,
			portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
			asset_class_id TEXT NOT NULL REFERENCES portfolio_asset_classes(id) ON DELETE CASCADE,
			asset_code TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT 'percent',
			amount_int TEXT NOT NULL DEFAULT '0',
			amount_scale INTEGER NOT NULL DEFAULT 0,
			currency_code TEXT NOT NULL DEFAULT '',
			within_class_formula TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			UNIQUE(portfolio_id, asset_class_id, asset_code)
		);
	`); err != nil {
		t.Fatalf("seed v20 schema DDL: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO portfolio_earmarks (id, portfolio_id, asset_class_id, asset_code, mode, amount_int, amount_scale, currency_code, within_class_formula, sort_order)
		VALUES ('em-v20-1', ?, ?, 'SGD', 'percent', '50', 0, '', '', 0)
	`, port.ID, cls.ID); err != nil {
		t.Fatalf("seed v20 earmark: %v", err)
	}
	if _, err := db.Exec(`UPDATE _huey_meta SET value = '20' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("seed v20 schema_version: %v", err)
	}
	_ = v0.Close()

	// 2. Re-open via vault.Open -> must auto-migrate v20 -> v21 atomically!
	v1, err := Open(vaultPath, pass)
	if err != nil {
		t.Fatalf("reopen v20 vault for v21 migration: %v", err)
	}
	defer v1.Close()

	var ver string
	if err := v1.DB().QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver); err != nil || ver != "21" {
		t.Fatalf("expected schema_version '21', got %q (err=%v)", ver, err)
	}
	if ok, err := indexExists(v1.DB(), "idx_portfolio_earmarks_account"); err != nil || !ok {
		t.Fatalf("expected idx_portfolio_earmarks_account to exist (ok=%v, err=%v)", ok, err)
	}
	var fkCount int
	fkRows, err := v1.DB().Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	for fkRows.Next() {
		fkCount++
	}
	fkRows.Close()
	if fkCount != 0 {
		t.Fatalf("expected 0 foreign key violations, got %d", fkCount)
	}

	// Verify existing v20 earmark preserved with account_id == "" and we can ALSO add an account-scoped
	// earmark for the same (portfolio_id, asset_class_id, asset_code) with accB.ID!
	if _, err := v1.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID:   port.ID,
		AssetClassID:  cls.ID,
		AssetCode:     "SGD",
		AccountID:     accB.ID,
		Mode:          EarmarkModePercent,
		AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("save account-scoped SGD earmark alongside migrated pool earmark: %v", err)
	}
	_ = accA

	// Total SGD = 500,000. Stage 1 takes 100% of HDB Value (400,000).
	// Remaining Stage 2 pool = 100,000 (DBS Savings). Migrated 50% pool earmark takes 50,000!
	// Total earmarked = 450,000, unmarked = 50,000.
	agg, err := v1.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets after v21 migration: %v", err)
	}
	var sgd *AggregatedAssetView
	for i := range agg {
		if agg[i].AssetCode == "SGD" {
			sgd = &agg[i]
		}
	}
	if sgd == nil || sgd.TotalUnitsDecimal != "500000" || sgd.EarmarkedUnitsDecimal != "450000" || sgd.UnmarkedUnitsDecimal != "50000" {
		t.Fatalf("unexpected SGD aggregation after v20->v21 migration: %+v", sgd)
	}
}

func TestV21ReviewFixesStageIsolationDeleteAccountAndHiddenLiabilityGuards(t *testing.T) {
	v, bud := openTestVaultWithBudget(t, "V21 Review Fixes", "SGD")
	defer v.Close()

	// 1. Verify normalized isLiabilityAccountType handles space/underscore/hyphen variants.
	for _, variant := range []string{"Credit Card", "other_liability", "line-of-credit", "  Auto_Loan  "} {
		if !isLiabilityAccountType(variant) {
			t.Fatalf("expected isLiabilityAccountType(%q) == true", variant)
		}
	}

	// 2. Accounts: HDB Value (500k, Stage-1 locked), DBS Savings (50k, Stage-2 pool), UOB Card (CreditCard), Hidden Sav.
	accHDB, _ := v.CreateAccount(bud.ID, "HDB Value", "OtherAsset", "SGD", false, 500_000_000)
	accDBS, _ := v.CreateAccount(bud.ID, "DBS Savings", "Savings", "SGD", true, 50_000_000)
	accCard, _ := v.CreateAccount(bud.ID, "UOB Card", "CreditCard", "SGD", false, -2_000_000)
	accHidden, _ := v.CreateAccount(bud.ID, "Closed Vault", "Savings", "SGD", false, 10_000_000)
	if err := v.UpdateAccount(bud.ID, accHidden.ID, "Closed Vault", "Savings", "SGD", false, true); err != nil {
		t.Fatalf("hide account: %v", err)
	}

	// ListAllAccountsGlobal must exclude CreditCard and hidden accounts.
	globalAccs, err := v.ListAllAccountsGlobal()
	if err != nil {
		t.Fatalf("ListAllAccountsGlobal: %v", err)
	}
	for _, ga := range globalAccs {
		if ga.ID == accCard.ID || ga.ID == accHidden.ID {
			t.Fatalf("ListAllAccountsGlobal leaked liability/hidden account: %+v", ga)
		}
	}

	// Portfolio 1: Real Estate -> 100% of HDB Value (Stage 1 locked).
	pRE, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Real Estate", BaseCurrency: "SGD"})
	clsRE, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pRE.ID, Name: "Property", TargetFormula: "100"})
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pRE.ID, AssetClassID: clsRE.ID, AssetCode: "SGD", AccountID: accHDB.ID,
		Mode: EarmarkModePercent, AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("earmark HDB Value: %v", err)
	}

	// Hidden account must be rejected by SavePortfolioEarmark and SetPortfolioAccountPriorities.
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pRE.ID, AssetClassID: clsRE.ID, AssetCode: "SGD", AccountID: accHidden.ID,
		Mode: EarmarkModePercent, AmountDecimal: "50",
	}); err == nil {
		t.Fatalf("expected error earmarking hidden account")
	}
	if _, err := v.SetPortfolioAccountPriorities(SetPortfolioAccountPrioritiesRequest{
		PortfolioID: pRE.ID, AssetClassID: clsRE.ID, AccountIDs: []string{accCard.ID},
	}); err == nil {
		t.Fatalf("expected error setting priority on liability account")
	}
	if _, err := v.SetPortfolioAccountPriorities(SetPortfolioAccountPrioritiesRequest{
		PortfolioID: pRE.ID, AssetClassID: clsRE.ID, AccountIDs: []string{accHidden.ID},
	}); err == nil {
		t.Fatalf("expected error setting priority on hidden account")
	}

	// Portfolio 2: Emergency -> All Accounts 100% SGD pool (= 50k DBS Savings only), plus a 0-holding Gold class
	// with target 60% / Cash target 40% so Cash must SELL 30k, and tax priority #1 = DBS Savings.
	pEmg, _ := v.SavePortfolio(SavePortfolioRequest{Name: "Emergency", BaseCurrency: "SGD"})
	clsCash, _ := v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pEmg.ID, Name: "Cash", TargetFormula: "40"})
	_, _ = v.SavePortfolioAssetClass(SavePortfolioAssetClassRequest{PortfolioID: pEmg.ID, Name: "Gold", TargetFormula: "60"})
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pEmg.ID, AssetClassID: clsCash.ID, AssetCode: "SGD", AccountID: "",
		Mode: EarmarkModePercent, AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("earmark Stage 2 SGD pool: %v", err)
	}
	if _, err := v.SetPortfolioAccountPriorities(SetPortfolioAccountPrioritiesRequest{
		PortfolioID: pEmg.ID, AssetClassID: clsCash.ID, AccountIDs: []string{accDBS.ID},
	}); err != nil {
		t.Fatalf("set DBS priority: %v", err)
	}

	eval, err := v.EvaluatePortfolioAt(pEmg.ID, "0", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("EvaluatePortfolioAt Emergency: %v", err)
	}
	// ZERO TaxLocationHints or MOVE recommendations referencing HDB Value!
	for _, h := range eval.TaxLocationHints {
		if h.CurrentAccountID == accHDB.ID {
			t.Fatalf("Stage 1 locked HDB Value leaked into Stage 2 TaxLocationHints: %+v", h)
		}
	}
	for _, rec := range eval.AssetRecommendations {
		if rec.AccountID == accHDB.ID {
			t.Fatalf("Stage 1 locked HDB Value leaked into Stage 2 AssetRecommendations: %+v", rec)
		}
	}
	for _, rec := range eval.ClassRecommendations {
		if rec.AccountID == accHDB.ID {
			t.Fatalf("Stage 1 locked HDB Value leaked into Stage 2 ClassRecommendations: %+v", rec)
		}
	}
	// Verify SELL targets DBS Savings!
	foundDBSSell := false
	for _, rec := range eval.AssetRecommendations {
		if rec.Action == "SELL" && rec.AssetCode == "SGD" && rec.AccountID == accDBS.ID {
			foundDBSSell = true
		}
	}
	if !foundDBSSell {
		t.Fatalf("expected Stage 2 SELL to target DBS Savings, got %+v", eval.AssetRecommendations)
	}

	// 3. Guard: DeleteAccount with empty accountID or mismatched budgetID must NOT delete any earmarks.
	if err := v.DeleteAccount(bud.ID, ""); err != nil {
		t.Fatalf("DeleteAccount empty id: %v", err)
	}
	if err := v.DeleteAccount("non-existent-budget", accHDB.ID); err != nil {
		t.Fatalf("DeleteAccount wrong budget: %v", err)
	}
	aggBeforeDel, err := v.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets before real DeleteAccount: %v", err)
	}
	foundHDB, foundPool := false, false
	for _, av := range aggBeforeDel {
		for _, em := range av.Earmarks {
			if em.AccountID == accHDB.ID {
				foundHDB = true
			}
			if em.AccountID == "" && em.PortfolioID == pEmg.ID {
				foundPool = true
			}
		}
	}
	if !foundHDB || !foundPool {
		t.Fatalf("guarded DeleteAccount unexpectedly deleted earmarks: foundHDB=%v foundPool=%v", foundHDB, foundPool)
	}

	// 3b. Real DeleteAccount must clean up account-scoped earmarks on HDB Value (zero orphaned UUID earmarks).
	if err := v.DeleteAccount(bud.ID, accHDB.ID); err != nil {
		t.Fatalf("DeleteAccount HDB Value: %v", err)
	}
	aggAfterDel, err := v.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets after DeleteAccount: %v", err)
	}
	for _, av := range aggAfterDel {
		for _, em := range av.Earmarks {
			if em.AccountID == accHDB.ID {
				t.Fatalf("orphaned earmark survived DeleteAccount: %+v", em)
			}
		}
	}

	// 4. DeleteBudget must also clean up account-scoped earmarks for all accounts in that budget
	//    while preserving asset-level (account_id == "") earmarks.
	bud2, err := v.CreateBudget("Side Budget", "SGD", false)
	if err != nil {
		t.Fatalf("create bud2: %v", err)
	}
	accSide, err := v.CreateAccount(bud2.ID, "Side Savings", "Savings", "SGD", true, 25_000_000)
	if err != nil {
		t.Fatalf("create accSide: %v", err)
	}
	if _, err := v.SavePortfolioEarmark(SavePortfolioEarmarkRequest{
		PortfolioID: pRE.ID, AssetClassID: clsRE.ID, AssetCode: "SGD", AccountID: accSide.ID,
		Mode: EarmarkModePercent, AmountDecimal: "100",
	}); err != nil {
		t.Fatalf("earmark Side Savings: %v", err)
	}
	if err := v.DeleteBudget(bud2.ID); err != nil {
		t.Fatalf("DeleteBudget bud2: %v", err)
	}
	aggAfterBudDel, err := v.GetAggregatedAssets("SGD")
	if err != nil {
		t.Fatalf("GetAggregatedAssets after DeleteBudget: %v", err)
	}
	foundPoolAfterBudDel := false
	for _, av := range aggAfterBudDel {
		for _, em := range av.Earmarks {
			if em.AccountID == accSide.ID {
				t.Fatalf("orphaned earmark survived DeleteBudget: %+v", em)
			}
			if em.AccountID == "" && em.PortfolioID == pEmg.ID {
				foundPoolAfterBudDel = true
			}
		}
	}
	if !foundPoolAfterBudDel {
		t.Fatalf("DeleteBudget should preserve asset-level (account_id == '') earmarks")
	}

	// 5. EXPLAIN QUERY PLAN assertions for v21 portfolio_earmarks indexes.
	eqpChecks := []struct {
		name  string
		query string
		index string
	}{
		{
			name:  "idx_portfolio_earmarks_account",
			query: `EXPLAIN QUERY PLAN DELETE FROM portfolio_earmarks WHERE account_id = 'acc-1'`,
			index: "idx_portfolio_earmarks_account",
		},
		{
			name:  "idx_portfolio_earmarks_code",
			query: `EXPLAIN QUERY PLAN SELECT id FROM portfolio_earmarks WHERE asset_code = 'SGD'`,
			index: "idx_portfolio_earmarks_code",
		},
		{
			name:  "idx_portfolio_earmarks_portfolio",
			query: `EXPLAIN QUERY PLAN SELECT id FROM portfolio_earmarks WHERE portfolio_id = 'p-1'`,
			index: "idx_portfolio_earmarks_portfolio",
		},
	}
	for _, chk := range eqpChecks {
		rows, qerr := v.DB().Query(chk.query)
		if qerr != nil {
			t.Fatalf("EXPLAIN QUERY PLAN %s: %v", chk.name, qerr)
		}
		var sb strings.Builder
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err == nil {
				sb.WriteString(detail)
				sb.WriteString("\n")
			}
		}
		rows.Close()
		if !strings.Contains(sb.String(), chk.index) {
			t.Fatalf("expected %s in EXPLAIN QUERY PLAN, got:\n%s", chk.index, sb.String())
		}
	}

	// 6. Authentic Schema v19 (without portfolio_earmarks.account_id) -> v20 -> v21 auto-upgrade via vault.Open
	//    must NOT crash on idx_portfolio_earmarks_account during MigrateV19ToV20.
	v19Path := filepath.Join(t.TempDir(), "legacy_v19.huey.db")
	v19Pass := "test-pass-v19"
	v19, err := Create(v19Path, v19Pass)
	if err != nil {
		t.Fatalf("create v19 base vault: %v", err)
	}
	v19DB := v19.DB()
	if _, err := v19DB.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("v19 fk off: %v", err)
	}
	if _, err := v19DB.Exec(`
		DROP TABLE portfolio_earmarks;
		CREATE TABLE portfolio_earmarks (
			id TEXT PRIMARY KEY,
			portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
			asset_class_id TEXT NOT NULL REFERENCES portfolio_asset_classes(id) ON DELETE CASCADE,
			asset_code TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT 'percent',
			amount_int TEXT NOT NULL DEFAULT '0',
			amount_scale INTEGER NOT NULL DEFAULT 0,
			currency_code TEXT NOT NULL DEFAULT '',
			within_class_formula TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			UNIQUE(portfolio_id, asset_class_id, asset_code)
		);
		UPDATE _huey_meta SET value = '19' WHERE key = 'schema_version';
	`); err != nil {
		t.Fatalf("downgrade to v19: %v", err)
	}
	_ = v19.Close()

	v21FromV19, err := Open(v19Path, v19Pass)
	if err != nil {
		t.Fatalf("vault.Open v19 -> v20 -> v21 upgrade failed: %v", err)
	}
	defer v21FromV19.Close()
	var finalVer string
	if err := v21FromV19.DB().QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&finalVer); err != nil || finalVer != "21" {
		t.Fatalf("expected schema_version '21' after v19 upgrade, got %q (err=%v)", finalVer, err)
	}
}

// Helper for tests in this file.
func openTestVaultWithBudget(t *testing.T, name, currency string) (*Vault, *Budget) {
	t.Helper()
	vaultPath := filepath.Join(t.TempDir(), "test.huey.db")
	v, err := Create(vaultPath, "test-pass-1234")
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	bud, err := v.CreateBudget(name, currency, false)
	if err != nil {
		_ = v.Close()
		t.Fatalf("create budget: %v", err)
	}
	_ = v.DB()
	return v, bud
}
