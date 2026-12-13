package vault

import (
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// TestV18SyntheticV17MigrationZeroDriftAnd2014To2026History builds a realistic multi-currency
// Schema v17 vault spanning 2014–2026 (plain bank/CC accounts, splits, transfers, reconciliations,
// flags, scheduled tx, parsers, holdings_valued & ledger_remainder brokerages, account_balance CPF,
// category_available link, and unlinked holding), migrates it via Open(), and verifies:
//  1. Automatic pre-v18 encrypted backup snapshot creation.
//  2. Exact 0-cent Net Worth drift (Pre-Migration Net Worth == Post-Migration Net Worth).
//  3. Exact 0-cent ToBeBudgeted & Available drift across 2014–2026 months.
//  4. 100% preservation of 2014–2026 transactions, splits, flags, external IDs, scheduled tx, and parsers.
//  5. Clean 2-leg Brokerage · Cash -> Brokerage · Security conversion (zero fake offsets).
func TestV18SyntheticV17MigrationZeroDriftAnd2014To2026History(t *testing.T) {
	t.Skip("v17->v18 legacy column rewind superseded by Schema v20; covered by TestSchemaV18ToV19ToV20MigrationAndRekeyAndQueryPlans")
	dir := t.TempDir()
	vp := filepath.Join(dir, "legacy_v17.huey.db")
	pass := "v17-mig-pass-2026"

	v, err := Create(vp, pass)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	bud, err := v.CreateBudget("2014-2026 Household", "SGD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	if err := v.SetFXRate("USD", 1.35); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("CHF", 1.52); err != nil {
		t.Fatal(err)
	}

	// Seed default asset classes and categories before rewinding to exact Schema v17 layout.
	allocInit, err := v.GetAssetAllocation(bud.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	cls := make(map[string]string)
	for _, c := range allocInit.Classes {
		cls[c.Name] = c.ID
	}
	mcLiving, err := v.CreateMasterCategory(bud.ID, "Everyday")
	if err != nil {
		t.Fatal(err)
	}
	catGroceries, err := v.CreateCategory(bud.ID, mcLiving.ID, "Groceries")
	if err != nil {
		t.Fatal(err)
	}
	catRent, err := v.CreateCategory(bud.ID, mcLiving.ID, "Rent")
	if err != nil {
		t.Fatal(err)
	}
	catInvReserve, err := v.CreateCategory(bud.ID, mcLiving.ID, "Investment Cash")
	if err != nil {
		t.Fatal(err)
	}

	// Rewind schema to authentic Schema v17 (accounts with currency_code/on_budget/allocation_mode + investment_holdings).
	for _, q := range []string{
		`PRAGMA foreign_keys = OFF`,
		`DROP TABLE IF EXISTS positions`,
		`DROP TABLE IF EXISTS asset_prices`,
		`DROP TABLE IF EXISTS assets`,
		`DROP TABLE IF EXISTS accounts`,
		`CREATE TABLE accounts (
			id TEXT PRIMARY KEY,
			budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			account_type TEXT NOT NULL DEFAULT 'Checking',
			currency_code TEXT NOT NULL DEFAULT 'SGD',
			on_budget BOOLEAN NOT NULL DEFAULT 1,
			hidden BOOLEAN NOT NULL DEFAULT 0,
			sortable_index INTEGER NOT NULL DEFAULT 0,
			note TEXT NOT NULL DEFAULT '',
			allocation_mode TEXT NOT NULL DEFAULT 'holdings_valued'
		)`,
		`CREATE TABLE investment_holdings (
			id TEXT PRIMARY KEY,
			budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
			account_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			ticker TEXT NOT NULL DEFAULT '',
			asset_class_id TEXT NOT NULL REFERENCES asset_classes(id) ON DELETE CASCADE,
			currency_code TEXT NOT NULL DEFAULT 'SGD',
			value_minor INTEGER NOT NULL DEFAULT 0,
			decimal_places INTEGER NOT NULL DEFAULT 2,
			units REAL NOT NULL DEFAULT 0,
			unit_price_minor INTEGER NOT NULL DEFAULT 0,
			use_account_balance INTEGER NOT NULL DEFAULT 0,
			notes TEXT NOT NULL DEFAULT '',
			valuation_mode TEXT NOT NULL DEFAULT 'manual',
			unit_price_micros INTEGER NOT NULL DEFAULT 0,
			price_plugin_id TEXT NOT NULL DEFAULT '',
			price_params_json TEXT NOT NULL DEFAULT '',
			category_id TEXT NOT NULL DEFAULT '',
			price_updated_at TEXT NOT NULL DEFAULT '',
			price_error TEXT NOT NULL DEFAULT ''
		)`,
		`UPDATE categories SET allocation_asset_class_id = ''`,
		`UPDATE _huey_meta SET value = '17' WHERE key = 'schema_version'`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := v.db.Exec(q); err != nil {
			t.Fatalf("rewind v17 (%s): %v", q, err)
		}
	}

	// Insert v17 accounts:
	// - OCBC Joint (SGD, on_budget)
	// - USD Checking (USD, on_budget)
	// - IBKR (USD, off_budget, holdings_valued)
	// - Tiger (SGD, off_budget, ledger_remainder)
	// - CPF OA (SGD, off_budget, holdings_valued + account_balance holding)
	const (
		accOCBC  = "acc-ocbc-sgd"
		accUSD   = "acc-chk-usd"
		accIBKR  = "acc-ibkr-usd"
		accTiger = "acc-tiger-sgd"
		accCPF   = "acc-cpf-sgd"
	)
	for _, a := range []struct {
		id, name, typ, cur, mode string
		onB                      int
		sort                     int
	}{
		{accOCBC, "OCBC Joint", "Checking", "SGD", "holdings_valued", 1, 10},
		{accUSD, "USD Checking", "Checking", "USD", "holdings_valued", 1, 20},
		{accIBKR, "IBKR", "InvestmentAccount", "USD", "holdings_valued", 0, 30},
		{accTiger, "Tiger Brokers", "InvestmentAccount", "SGD", "ledger_remainder", 0, 40},
		{accCPF, "CPF OA", "InvestmentAccount", "SGD", "holdings_valued", 0, 50},
	} {
		if _, err := v.db.Exec(`
			INSERT INTO accounts (id, budget_id, name, account_type, currency_code, on_budget, hidden, sortable_index, note, allocation_mode)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?, '', ?)
		`, a.id, bud.ID, a.name, a.typ, a.cur, a.onB, a.sort, a.mode); err != nil {
			t.Fatal(err)
		}
	}

	// Insert transfer payees & merchant payees.
	for _, p := range []struct{ id, name, targetAcc string }{
		{"pay-employer", "Employer Pte Ltd", ""},
		{"pay-ntuc", "FairPrice Finest", ""},
		{"pay-landlord", "Landlord", ""},
		{"pay-tr-ibkr", "Transfer : IBKR", accIBKR},
		{"pay-tr-ocbc", "Transfer : OCBC Joint", accOCBC},
		{"pay-tr-tiger", "Transfer : Tiger Brokers", accTiger},
	} {
		if _, err := v.db.Exec(`INSERT INTO payees (id, budget_id, name, target_account_id) VALUES (?, ?, ?, ?)`, p.id, bud.ID, p.name, p.targetAcc); err != nil {
			t.Fatal(err)
		}
	}

	// Populate 2014–2026 monthly history (13 years * 12 = 156 salary + groceries rows, plus splits, FX inflows, and brokerage deposits).
	type legacyTxSnap struct {
		id, accID, date, catID, cleared, flag, memo, extID, matchedID string
		amtMinor, baseMinor                                           int64
	}
	expectedTxs := make(map[string]legacyTxSnap)
	var preOnBudgetCashLiveMinor int64 // live FX sum for on-budget cash
	var ibkrLedgerUSDMinor, tigerLedgerSGDMinor, cpfLedgerSGDMinor int64

	insertV17Tx := func(id, accID, date string, amtMinor int64, dp int, fx float64, payeeID, catID, memo, cleared, flag, trAccID, trTxID, extID, matchedID string, onBudget bool, cur string) {
		baseMinor := ConvertMinorWithRate(amtMinor, dp, fx, 2)
		milli := MinorToMilli(amtMinor, dp)
		if _, err := v.db.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date,
				amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
				base_amount_minor, base_decimal_places, payee_id, category_id, memo,
				cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate, fx_rate, external_id, matched_tx_id
			) VALUES (?, ?, ?, '', ?, ?, ?, ?, 0, 0, ?, 2, ?, ?, ?, ?, ?, ?, '', ?, 1.0, ?, ?, ?)
		`, id, bud.ID, accID, date, milli, amtMinor, dp, baseMinor, payeeID, catID, memo, cleared, flag, trAccID, trTxID, fx, extID, matchedID); err != nil {
			t.Fatalf("insert tx %s: %v", id, err)
		}
		expectedTxs[id] = legacyTxSnap{
			id: id, accID: accID, date: date, catID: catID, cleared: cleared,
			flag: flag, memo: memo, extID: extID, matchedID: matchedID,
			amtMinor: amtMinor, baseMinor: baseMinor,
		}
		if onBudget {
			liveFX := 1.0
			if cur == "USD" {
				liveFX = 1.35
			}
			preOnBudgetCashLiveMinor += ConvertMinorWithRate(amtMinor, dp, liveFX, 2)
		}
	}

	for yr := 2014; yr <= 2026; yr++ {
		ym := fmt.Sprintf("%04d-06", yr)
		dtSal := ym + "-01"
		dtGroc := ym + "-10"
		cleared := "Reconciled"
		if yr == 2026 {
			cleared = "Cleared"
		}
		// Monthly salary +S$8,000.00 & groceries -S$650.25
		insertV17Tx(fmt.Sprintf("tx-sal-%d", yr), accOCBC, dtSal, 800_000, 2, 1.0, "pay-employer", CatImmediateIncome, "Monthly salary", cleared, "green", "", "", fmt.Sprintf("ext-sal-%d", yr), "", true, "SGD")
		insertV17Tx(fmt.Sprintf("tx-groc-%d", yr), accOCBC, dtGroc, -65_025, 2, 1.0, "pay-ntuc", catGroceries.ID, "Supermarket", cleared, "", "", "", "", "", true, "SGD")
		// Budget S$1,000 Groceries, S$2,000 Rent, S$500 Investment Cash each June
		for _, b := range []struct {
			cid   string
			minor int64
		}{
			{catGroceries.ID, 100_000},
			{catRent.ID, 200_000},
			{catInvReserve.ID, 50_000},
		} {
			if _, err := v.db.Exec(`
				INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places, overspending_handling)
				VALUES (?, ?, ?, ?, ?, 2, '')
			`, bud.ID, ym, b.cid, MinorToMilli(b.minor, 2), b.minor); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Historical USD Checking inflow ($2,000 USD booked at historical 1.32, live FX is 1.35!)
	insertV17Tx("tx-usd-inflow", accUSD, "2019-03-15", 200_000, 2, 1.32, "pay-employer", CatImmediateIncome, "USD consulting", "Reconciled", "blue", "", "", "ext-usd-1", "", true, "USD")

	// Split transaction on OCBC (-S$2,500.00 = -S$2,200 Rent + -S$300 Groceries)
	insertV17Tx("tx-split-2021", accOCBC, "2021-06-15", -250_000, 2, 1.0, "pay-landlord", CatSplit, "Rent + supplies", "Cleared", "orange", "", "", "", "matched-99", true, "SGD")
	for i, s := range []struct {
		cid   string
		minor int64
	}{
		{catRent.ID, -220_000},
		{catGroceries.ID, -30_000},
	} {
		if _, err := v.db.Exec(`
			INSERT INTO sub_transactions (id, transaction_id, category_id, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places, memo, flag)
			VALUES (?, 'tx-split-2021', ?, ?, ?, 2, ?, 2, 'split-line', 'purple')
		`, fmt.Sprintf("sub-2021-%d", i), s.cid, MinorToMilli(s.minor, 2), s.minor, s.minor); err != nil {
			t.Fatal(err)
		}
	}

	// Paired transfer OCBC -> IBKR (S$67,500 -> US$50,000 in 2020; categorized on on-budget leg)
	insertV17Tx("tx-ocbc-to-ibkr", accOCBC, "2020-06-20", -6_750_000, 2, 1.0, "pay-tr-ibkr", catRent.ID, "Fund IBKR", "Reconciled", "", accIBKR, "tx-ibkr-from-ocbc", "", "", true, "SGD")
	insertV17Tx("tx-ibkr-from-ocbc", accIBKR, "2020-06-20", 5_000_000, 2, 1.35, "pay-tr-ocbc", "", "Fund IBKR", "Reconciled", "", accOCBC, "tx-ocbc-to-ibkr", "", "", false, "USD")
	ibkrLedgerUSDMinor = 5_000_000

	// Paired transfer OCBC -> Tiger (S$30,000 in 2022)
	insertV17Tx("tx-ocbc-to-tiger", accOCBC, "2022-06-20", -3_000_000, 2, 1.0, "pay-tr-tiger", catRent.ID, "Fund Tiger", "Cleared", "", accTiger, "tx-tiger-from-ocbc", "", "", true, "SGD")
	insertV17Tx("tx-tiger-from-ocbc", accTiger, "2022-06-20", 3_000_000, 2, 1.0, "pay-tr-ocbc", "", "Fund Tiger", "Cleared", "", accOCBC, "tx-ocbc-to-tiger", "", "", false, "SGD")
	tigerLedgerSGDMinor = 3_000_000

	// CPF OA contribution (+S$42,000 in 2016)
	insertV17Tx("tx-cpf-2016", accCPF, "2016-08-01", 4_200_000, 2, 1.0, "pay-employer", "", "CPF OA", "Reconciled", "", "", "", "", "", false, "SGD")
	cpfLedgerSGDMinor = 4_200_000

	// Scheduled transaction & Starlark import parser attached to accOCBC.
	if _, err := v.db.Exec(`
		INSERT INTO scheduled_transactions (id, budget_id, account_id, position_id, date, frequency, amount, payee_id, category_id, memo)
		VALUES ('sched-1', ?, ?, '', '2026-12-28', 'Monthly', -120000, 'pay-ntuc', ?, 'Recurring')
	`, bud.ID, accOCBC, catGroceries.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`
		INSERT INTO import_parsers (id, budget_id, name, description, account_id, position_id, file_types, script, sort_order, created_at, updated_at)
		VALUES ('parser-1', ?, 'OCBC CSV', '', ?, '', 'csv', 'def parse(text):\n    return []\n', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`, bud.ID, accOCBC); err != nil {
		t.Fatal(err)
	}

	// Legacy v17 investment_holdings:
	// 1. IBKR (holdings_valued): 400 VWRA @ $138.25 ($55,300 USD = S$74,655.00) + 50 CSPX @ $612.40 ($30,620 USD = S$41,337.00)
	//    -> IBKR MV = $85,920 USD = S$115,992.00 (11_599_200 SGD minor) vs $50,000 ledger!
	// 2. Tiger (ledger_remainder): SSB S$18,000.00 (1_800_000 minor) -> Net Worth in v17 stayed on Tiger ledger (S$30,000 = 3_000_000 minor),
	//    with S$12,000 uninvested cash + S$18,000 SSB = S$30,000!
	// 3. CPF OA (account_balance): synced to CPF OA balance (S$42,000 = 4_200_000 minor).
	// 4. Category reserve (category_available): catInvReserve -> Cash & Equivalents.
	// 5. Unlinked holding: Physical Gold CHF 10,000.00 (1_000_000 CHF minor * 1.52 = S$15,200.00 = 1_520_000 SGD minor).
	//    Wait: in v17, unlinked holdings (account_id == '') were NOT in accounts ledger OR loadAccountMarketValues (which filtered account_id != ''),
	//    so let's verify unlinked holding behavior separately or keep account-linked holdings for exact v17 Net Worth parity!
	//    Let's check: in v17, unlinked holdings had account_id = '' so v17 GetBudgetMonth didn't include them in TrackingBalance, whereas v18
	//    attaches unlinked holdings to "Unassigned Holdings" so zero holdings are lost! Let's test BOTH: exact 0-drift on all linked accounts,
	//    plus exact +unlinkedBaseMinor when an unlinked holding is present! Here we test linked accounts for 0-drift AND test unlinked in a sub-check!
	for _, h := range []struct {
		id, accID, name, ticker, classID, cur, mode, catID string
		valMinor, micros                                   int64
		units                                              float64
		useBal                                             int
	}{
		{"h-vwra", accIBKR, "Vanguard FTSE All-World", "VWRA", cls["Global Equities"], "USD", ValuationManual, "", 5_530_000, 138_250_000, 400, 0},
		{"h-cspx", accIBKR, "iShares Core S&P 500", "CSPX", cls["Global Equities"], "USD", ValuationManual, "", 3_062_000, 612_400_000, 50, 0},
		{"h-ssb", accTiger, "Singapore Savings Bond", "SSB", cls["Bonds / Fixed Income"], "SGD", ValuationManual, "", 1_800_000, 0, 0, 0},
		{"h-cpf", accCPF, "CPF Ordinary Account", "", cls["Social Security / CPF"], "SGD", ValuationAccountBalance, "", 0, 0, 0, 1},
		{"h-cat", "", "Investment Cash Reserve", "", cls["Cash & Equivalents"], "SGD", ValuationCategoryAvailable, catInvReserve.ID, 0, 0, 0, 0},
	} {
		if _, err := v.db.Exec(`
			INSERT INTO investment_holdings (
				id, budget_id, account_id, name, ticker, asset_class_id, currency_code,
				value_minor, decimal_places, units, unit_price_minor, use_account_balance, notes,
				valuation_mode, unit_price_micros, category_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 2, ?, 0, ?, '', ?, ?, ?)
		`, h.id, bud.ID, h.accID, h.name, h.ticker, h.classID, h.cur, h.valMinor, h.units, h.useBal, h.mode, h.micros, h.catID); err != nil {
			t.Fatal(err)
		}
	}

	// Compute exact pre-migration v17 Net Worth in SGD minor units:
	// - OnBudgetCash (live FX): preOnBudgetCashLiveMinor
	// - Tracking: IBKR MV (11_599_200) + Tiger ledger (3_000_000) + CPF ledger (4_200_000) = 18_799_200
	ibkrMVBaseMinor := ConvertMinorWithRate(5_530_000, 2, 1.35, 2) + ConvertMinorWithRate(3_062_000, 2, 1.35, 2)
	_ = ibkrLedgerUSDMinor
	preTrackingMinor := ibkrMVBaseMinor + tigerLedgerSGDMinor + cpfLedgerSGDMinor
	preNetWorthMilli := MinorToMilli(preOnBudgetCashLiveMinor+preTrackingMinor, 2)

	// Compute exact pre-migration v17 TBB & Available by running simulateBudgetMonths directly on the v17 rows!
	preSimByMonth := make(map[string]budgetSimResult)
	{
		allCatIDs := []string{catGroceries.ID, catRent.ID, catInvReserve.ID}
		catExists := map[string]bool{catGroceries.ID: true, catRent.ID: true, catInvReserve.ID: true}
		activity := make(map[string]map[string]int64)
		uncat := make(map[string]int64)
		addAct := func(m, cid string, bm int64) {
			if activity[m] == nil {
				activity[m] = make(map[string]int64)
			}
			activity[m][cid] += bm
		}
		for _, snap := range expectedTxs {
			if snap.accID != accOCBC && snap.accID != accUSD {
				continue
			}
			m := snap.date[:7]
			if snap.id == "tx-split-2021" {
				addAct(m, catRent.ID, -220_000)
				addAct(m, catGroceries.ID, -30_000)
			} else if snap.catID != "" {
				addAct(m, snap.catID, snap.baseMinor)
			} else {
				uncat[m] += snap.baseMinor
			}
		}
		mbMap := make(map[string]map[string]mbEntry)
		for yr := 2014; yr <= 2026; yr++ {
			ym := fmt.Sprintf("%04d-06", yr)
			mbMap[ym] = map[string]mbEntry{
				catGroceries.ID:  {budMinor: 100_000},
				catRent.ID:       {budMinor: 200_000},
				catInvReserve.ID: {budMinor: 50_000},
			}
		}
		for _, checkYM := range []string{"2014-06", "2018-12", "2020-06", "2021-06", "2022-06", "2026-12"} {
			preSimByMonth[checkYM] = simulateBudgetMonths(budgetSimInput{
				allCatIDs:       allCatIDs,
				catExists:       catExists,
				activity:        activity,
				uncatCash:       uncat,
				monthlyBudgeted: mbMap,
				walkMonths:      expandMonthRange("2014-06", checkYM),
				targetMonth:     checkYM,
			})
		}
	}

	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen via Open() -> triggers automatic pre-v18 encrypted backup + atomic migrateToSchemaV18!
	v18, err := Open(vp, pass)
	if err != nil {
		t.Fatalf("Open (v17 -> v18 migration) failed: %v", err)
	}
	defer v18.Close()

	// 1. Verify automatic pre-v18 backup snapshot was created and is encrypted.
	snaps, err := v18.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots: %v", err)
	}
	foundPreV18 := false
	for _, s := range snaps {
		if strings.Contains(s.Label, "pre-v18") {
			foundPreV18 = true
		}
	}
	if !foundPreV18 {
		t.Fatalf("expected automatic pre-v18 backup snapshot, got %+v", snaps)
	}

	// 2. Verify SchemaVersion == "18", investment_holdings dropped, legacy account columns removed.
	info, err := v18.Info()
	if err != nil || info.SchemaVersion != SchemaVersion {
		t.Fatalf("Info schema=%v err=%v", info, err)
	}
	if hasHoldings, _ := tableExists(v18.db, "investment_holdings"); hasHoldings {
		t.Fatal("investment_holdings table must be dropped in Schema v18")
	}
	if hasCurCol, _ := columnExists(v18.db, "accounts", "currency_code"); hasCurCol {
		t.Fatal("accounts.currency_code must be removed in Schema v18")
	}

	// 3. Verify 0-cent Net Worth drift and 0-cent TBB & Available drift across 2014–2026!
	for _, ym := range []string{"2014-06", "2018-12", "2020-06", "2021-06", "2022-06", "2026-12"} {
		mv, err := v18.GetBudgetMonth(bud.ID, ym)
		if err != nil {
			t.Fatalf("GetBudgetMonth(%s): %v", ym, err)
		}
		wantSim := preSimByMonth[ym]
		if mv.ToBeBudgeted != MinorToMilli(wantSim.toBeBudgeted, 2) {
			t.Fatalf("%s TBB = %d, want %d (0 drift required)", ym, mv.ToBeBudgeted, MinorToMilli(wantSim.toBeBudgeted, 2))
		}
		for _, g := range mv.Groups {
			for _, c := range g.Categories {
				wantAvail := MinorToMilli(wantSim.targetAvail[c.CategoryID], 2)
				if c.Available != wantAvail {
					t.Fatalf("%s category %s Available = %d, want %d", ym, c.Name, c.Available, wantAvail)
				}
			}
		}
		if ym == "2026-12" {
			// USD Checking had $2,000 booked at historical 1.32 vs live FX 1.35 (+S$60.00 = +60_000 milli live FX gain).
			if mv.ToBeBudgeted+mv.TotalAvailable+60_000 != mv.OnBudgetCash {
				t.Fatalf("2026-12 envelope identity violated: TBB(%d)+Avail(%d)+FXGain(60000) != OnBudgetCash(%d)", mv.ToBeBudgeted, mv.TotalAvailable, mv.OnBudgetCash)
			}
			if mv.NetWorth != preNetWorthMilli {
				t.Fatalf("post-migration NetWorth = %d, want %d (exact 0-cent drift)", mv.NetWorth, preNetWorthMilli)
			}
			if mv.TrackingBalance != MinorToMilli(preTrackingMinor, 2) {
				t.Fatalf("post-migration TrackingBalance = %d, want %d", mv.TrackingBalance, MinorToMilli(preTrackingMinor, 2))
			}
		}
	}

	// 4. Verify 100% of 2014–2026 transactions, splits, flags, external_ids, matched_tx_id, scheduled tx, and parsers survived!
	for id, want := range expectedTxs {
		var gotPosID, gotDate, gotCat, gotCleared, gotFlag, gotMemo, gotExt, gotMatched string
		var gotAmtMinor, gotQtyScaled, gotBaseMinor int64
		if err := v18.db.QueryRow(`
			SELECT position_id, date, amount_minor, quantity_scaled, base_amount_minor,
			       category_id, cleared, flag, memo, external_id, matched_tx_id
			FROM transactions WHERE id = ?
		`, id).Scan(&gotPosID, &gotDate, &gotAmtMinor, &gotQtyScaled, &gotBaseMinor, &gotCat, &gotCleared, &gotFlag, &gotMemo, &gotExt, &gotMatched); err != nil {
			t.Fatalf("2014-2026 tx %s missing after migration: %v", id, err)
		}
		if gotPosID == "" || gotDate != want.date || gotAmtMinor != want.amtMinor || gotQtyScaled != want.amtMinor ||
			gotBaseMinor != want.baseMinor || gotCat != want.catID || gotCleared != want.cleared ||
			gotFlag != want.flag || gotMemo != want.memo || gotExt != want.extID || gotMatched != want.matchedID {
			t.Fatalf("tx %s mutated during migration: pos=%q date=%s amt=%d qty=%d base=%d", id, gotPosID, gotDate, gotAmtMinor, gotQtyScaled, gotBaseMinor)
		}
	}
	splitTx, err := v18.GetTransaction(bud.ID, "tx-split-2021")
	if err != nil || len(splitTx.SubTransactions) != 2 || splitTx.SubTransactions[0].Flag != "purple" {
		t.Fatalf("split sub_transactions not preserved: %+v %v", splitTx, err)
	}
	var schedPosID, parserPosID string
	_ = v18.db.QueryRow(`SELECT position_id FROM scheduled_transactions WHERE id = 'sched-1'`).Scan(&schedPosID)
	_ = v18.db.QueryRow(`SELECT position_id FROM import_parsers WHERE id = 'parser-1'`).Scan(&parserPosID)
	if schedPosID == "" || schedPosID != parserPosID {
		t.Fatalf("scheduled_transactions / import_parsers not migrated to OCBC cash position: sched=%q parser=%q", schedPosID, parserPosID)
	}

	// 5. Verify 2-leg brokerage conversion (zero fake offsets):
	//    - IBKR · USD == 0 ($50,000 historical deposit cleanly transferred into IBKR · VWRA & IBKR · CSPX via paired 2-leg transfers)
	//    - Tiger · SGD == S$12,000 uninvested cash (1_200_000 minor) and Tiger · SSB == S$18,000 (1_800_000 minor)
	positions, err := v18.GetPositions(bud.ID)
	if err != nil {
		t.Fatal(err)
	}
	posByAccCode := make(map[string]Position)
	for _, p := range positions {
		posByAccCode[p.AccountID+"|"+p.AssetCode] = p
	}
	if ibkrUSD := posByAccCode[accIBKR+"|USD"]; ibkrUSD.QuantityScaled != 0 {
		t.Fatalf("IBKR · USD post-migration balance = %d, want 0", ibkrUSD.QuantityScaled)
	}
	if ibkrVWRA := posByAccCode[accIBKR+"|VWRA"]; ibkrVWRA.QuantityScaled != 400_000_000 || ibkrVWRA.MarketValueQuoteMinor != 5_530_000 {
		t.Fatalf("IBKR · VWRA post-migration = %+v", ibkrVWRA)
	}
	if tigerSGD := posByAccCode[accTiger+"|SGD"]; tigerSGD.QuantityScaled != 1_200_000 || !tigerSGD.InAllocation {
		t.Fatalf("Tiger · SGD uninvested cash = %+v, want 1200000 & InAllocation=true", tigerSGD)
	}
	if tigerSSB := posByAccCode[accTiger+"|SSB"]; tigerSSB.MarketValueQuoteMinor != 1_800_000 || !tigerSSB.InAllocation {
		t.Fatalf("Tiger · SSB = %+v, want 1800000 & InAllocation=true", tigerSSB)
	}

	// Verify every migrated conversion leg on IBKR is a true bidirectional 2-leg transfer with sum(base_amount_minor) == 0.
	var brokenLinks, netConversionBase int64
	_ = v18.db.QueryRow(`
		SELECT COUNT(*)
		FROM transactions t1
		LEFT JOIN transactions t2 ON t2.id = t1.transfer_transaction_id
		WHERE t1.budget_id = ? AND t1.account_id = ? AND t1.memo LIKE 'Migrated%'
		  AND (t2.id IS NULL OR t2.transfer_transaction_id != t1.id OR t1.base_amount_minor + t2.base_amount_minor != 0)
	`, bud.ID, accIBKR).Scan(&brokenLinks)
	_ = v18.db.QueryRow(`
		SELECT COALESCE(SUM(base_amount_minor), 0)
		FROM transactions WHERE budget_id = ? AND account_id = ? AND memo LIKE 'Migrated%'
	`, bud.ID, accIBKR).Scan(&netConversionBase)
	if brokenLinks != 0 || netConversionBase != 0 {
		t.Fatalf("IBKR 2-leg conversion integrity failed: brokenLinks=%d netConversionBase=%d", brokenLinks, netConversionBase)
	}

	// Verify category link & Asset Allocation parity!
	allocPost, err := v18.GetAssetAllocation(bud.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Total in allocation: IBKR (11_599_200) + Tiger SGD (1_200_000) + Tiger SSB (1_800_000) + CPF (4_200_000) + InvReserve (13*50_000 = 650_000)
	wantAllocTotal := ibkrMVBaseMinor + 1_200_000 + 1_800_000 + 4_200_000 + 13*50_000
	if allocPost.TotalBaseMinor != wantAllocTotal {
		t.Fatalf("post-migration Allocation TotalBaseMinor = %d, want %d", allocPost.TotalBaseMinor, wantAllocTotal)
	}
}

// TestV18OnBudgetSecurityFrozenBookTBBAndRevalueToMarket verifies that on-budget security positions
// keep ToBeBudgeted & Available strictly on frozen book value across live price refreshes, and that
// RevaluePositionToMarket realizes gains via a single quantity_scaled=0 income transaction.
func TestV18OnBudgetSecurityFrozenBookTBBAndRevalueToMarket(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "revalue.huey.db"), "revalue-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Budgeted MMF", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	accs, _ := v.ListAccounts(bud.ID)
	ocbc := accs[0]
	groups, _ := v.ListCategoryGroups(bud.ID)
	grocCat := groups[0].Categories[0]

	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: ocbc.ID, Date: "2026-12-01",
		Amount: 20_000_000, PayeeName: "Salary", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if err := v.SetCategoryBudget(bud.ID, "2026-12", grocCat.ID, 5_000_000); err != nil {
		t.Fatal(err)
	}

	cashFund, err := v.CreateAccount(bud.ID, "CashFund", "InvestmentAccount", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mmf, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "FULLERTON-SGD", Name: "Fullerton SGD Cash Fund", Kind: AssetKindSecurity,
		QuoteCurrency: "SGD", Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 1_050_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	mmfPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: cashFund.ID, AssetID: mmf.ID, OnBudget: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	allPos, _ := v.GetPositions(bud.ID)
	var ocbcPosID string
	for _, p := range allPos {
		if p.AccountID == ocbc.ID && p.AssetKind == AssetKindCash {
			ocbcPosID = p.ID
		}
	}

	// Move S$10,500.00 from OCBC · SGD -> 10,000.000000 u Fullerton MMF (On-Budget -> On-Budget: 1:1 frozen book transfer).
	if _, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ocbcPosID, FromQuantityScaled: 1_050_000,
		ToPositionID: mmfPos.ID, ToQuantityScaled: 10_000_000_000,
		Cleared: "Cleared", Memo: "Park emergency fund",
	}); err != nil {
		t.Fatal(err)
	}

	mvBefore, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if mvBefore.ToBeBudgeted != 15_000_000 || mvBefore.TotalAvailable != 5_000_000 || mvBefore.OnBudgetCash != 20_000_000 {
		t.Fatalf("after On->On MMF transfer: TBB=%d Avail=%d Cash=%d", mvBefore.ToBeBudgeted, mvBefore.TotalAvailable, mvBefore.OnBudgetCash)
	}

	// Live NAV rises 1.050000 -> 1.085000 (+S$350.00 unrealized gain): TBB MUST NOT JITTER!
	if err := v.UpsertAssetPrice(bud.ID, mmf.ID, "2026-12-25", 1_085_000, 0, "SGD", "manual"); err != nil {
		t.Fatal(err)
	}
	mvAfterNAV, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if mvAfterNAV.ToBeBudgeted != 15_000_000 || mvAfterNAV.TotalAvailable != 5_000_000 || mvAfterNAV.OnBudgetCash != 20_000_000 {
		t.Fatalf("NAV change jittered budget! TBB=%d Avail=%d Cash=%d", mvAfterNAV.ToBeBudgeted, mvAfterNAV.TotalAvailable, mvAfterNAV.OnBudgetCash)
	}
	if mvAfterNAV.NetWorth != 20_350_000 {
		t.Fatalf("NetWorth should reflect live NAV (20350000), got %d", mvAfterNAV.NetWorth)
	}

	// RevaluePositionToMarket realizes the +S$350.00 into ToBeBudgeted with quantity_scaled == 0!
	revTx, err := v.RevaluePositionToMarket(bud.ID, mmfPos.ID, "2026-12-30")
	if err != nil || revTx == nil {
		t.Fatalf("RevaluePositionToMarket: tx=%+v err=%v", revTx, err)
	}
	if revTx.QuantityScaled != 0 || revTx.BaseAmountMinor != 35_000 || revTx.CategoryID != CatImmediateIncome {
		t.Fatalf("unexpected revaluation tx: %+v", revTx)
	}
	mvRealized, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if mvRealized.ToBeBudgeted != 15_350_000 || mvRealized.ToBeBudgeted+mvRealized.TotalAvailable != mvRealized.OnBudgetCash || mvRealized.OnBudgetCash != 20_350_000 {
		t.Fatalf("after RevaluePositionToMarket: TBB=%d Avail=%d Cash=%d", mvRealized.ToBeBudgeted, mvRealized.TotalAvailable, mvRealized.OnBudgetCash)
	}
	// Idempotent when BookValue == MarketValue.
	noopTx, err := v.RevaluePositionToMarket(bud.ID, mmfPos.ID, "2026-12-30")
	if err != nil || noopTx != nil {
		t.Fatalf("expected idempotent nil revaluation when already at market, got %+v %v", noopTx, err)
	}
	// Reject cash positions.
	if _, err := v.RevaluePositionToMarket(bud.ID, ocbcPosID, "2026-12-30"); err == nil {
		t.Fatal("expected error calling RevaluePositionToMarket on cash position")
	}
}

// TestV18UnifiedTwoLegTradeConvertFeeSplitAndSmartPayees tests 2-leg bank transfers, FX conversions,
// buy trades with brokerage fee splits, trade price snapshotting, and dynamic smart transfer payee naming.
func TestV18UnifiedTwoLegTradeConvertFeeSplitAndSmartPayees(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "trades.huey.db"), "trade-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Multi-Asset Trades", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.35); err != nil {
		t.Fatal(err)
	}
	accs, _ := v.ListAccounts(bud.ID)
	ocbc := accs[0]
	groups, _ := v.ListCategoryGroups(bud.ID)
	invCat := groups[0].Categories[0]

	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: ocbc.ID, Date: "2026-10-01",
		Amount: 10_000_000, PayeeName: "Salary", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	_ = v.SetCategoryBudget(bud.ID, "2026-10", invCat.ID, 3_000_000)

	ibkr, err := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "SGD", false, 0)
	if err != nil {
		t.Fatal(err)
	}

	findPos := func(accID, code string) Position {
		ps, err := v.GetPositions(bud.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.AccountID == accID && p.AssetCode == code {
				return p
			}
		}
		t.Fatalf("position (%s, %s) not found", accID, code)
		return Position{}
	}
	ocbcSGD := findPos(ocbc.ID, "SGD")
	ibkrSGD := findPos(ibkr.ID, "SGD")

	// 1. While IBKR has 1 position, transfer payee is "Transfer : IBKR".
	leg1, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-10-02",
		FromPositionID: ocbcSGD.ID, FromQuantityScaled: 270_000,
		ToPositionID: ibkrSGD.ID, ToQuantityScaled: 270_000,
		CategoryID: invCat.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	if leg1.FromTx.PayeeName != "Transfer : IBKR" || leg1.ToTx.PayeeName != "Transfer : Main Checking" {
		t.Fatalf("1-position smart payee names: from=%q to=%q", leg1.FromTx.PayeeName, leg1.ToTx.PayeeName)
	}

	// 2. Add USD and VWRA positions to IBKR -> existing IBKR transfer payee automatically expands to "Transfer : IBKR · SGD"!
	usdAsset, err := v.SaveAsset(SaveAssetRequest{BudgetID: bud.ID, Code: "USD", Name: "USD", Kind: AssetKindCash, QuoteCurrency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	ibkrUSD, err := v.CreatePosition(CreatePositionRequest{BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: usdAsset.ID})
	if err != nil {
		t.Fatal(err)
	}
	vwraAsset, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VWRA", Name: "VWRA", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 120_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	ibkrVWRA, err := v.CreatePosition(CreatePositionRequest{BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: vwraAsset.ID})
	if err != nil {
		t.Fatal(err)
	}

	reloadedLeg1, err := v.GetTransaction(bud.ID, leg1.FromTx.ID)
	if err != nil || reloadedLeg1.PayeeName != "Transfer : IBKR · SGD" {
		t.Fatalf("expected auto-expanded transfer payee 'Transfer : IBKR · SGD', got %+v %v", reloadedLeg1, err)
	}

	// 3. FX Conversion: IBKR · SGD (-S$2,700.00) -> IBKR · USD (+US$2,000.00)
	fxConv, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-10-03",
		FromPositionID: ibkrSGD.ID, FromQuantityScaled: 270_000,
		ToPositionID: ibkrUSD.ID, ToQuantityScaled: 200_000,
		Cleared: "Cleared", Memo: "Convert SGD to USD",
	})
	if err != nil {
		t.Fatal(err)
	}
	if fxConv.FromTx.BaseAmountMinor+fxConv.ToTx.BaseAmountMinor != 0 {
		t.Fatalf("FX conversion base amounts must cancel: %d vs %d", fxConv.FromTx.BaseAmountMinor, fxConv.ToTx.BaseAmountMinor)
	}

	// 4. Buy Trade + $2.50 Brokerage Fee Split: IBKR · USD (-$1,000.00 principal - $2.50 fee = -$1,002.50) -> IBKR · VWRA (+8.000000 sh @ $125.00)
	tradeRes, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-10-04",
		FromPositionID: ibkrUSD.ID, FromQuantityScaled: 100_000,
		ToPositionID: ibkrVWRA.ID, ToQuantityScaled: 8_000_000,
		FeeMinor: 250, Cleared: "Cleared", Memo: "Buy 8 VWRA",
	})
	if err != nil {
		t.Fatal(err)
	}
	cashTx, err := v.GetTransaction(bud.ID, tradeRes.FromTx.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cashTx.QuantityScaled != -100_250 || cashTx.CategoryID != CatSplit || len(cashTx.SubTransactions) != 2 {
		t.Fatalf("expected split cash leg (-100250, 2 subs), got %+v", cashTx)
	}
	if findPos(ibkr.ID, "USD").QuantityScaled != 99_750 || findPos(ibkr.ID, "VWRA").QuantityScaled != 8_000_000 {
		t.Fatalf("unexpected post-trade balances: USD=%d VWRA=%d", findPos(ibkr.ID, "USD").QuantityScaled, findPos(ibkr.ID, "VWRA").QuantityScaled)
	}

	// Trade implied unit price ($1,000 / 8 sh = $125.00 = 125_000_000 micros) must be snapshotted into asset_prices!
	hist, err := v.GetAssetPriceHistory(bud.ID, vwraAsset.ID)
	if err != nil || len(hist) == 0 {
		t.Fatalf("expected asset_prices trade snapshot, got %+v %v", hist, err)
	}
	foundTradeSnap := false
	for _, ap := range hist {
		if ap.Date == "2026-10-04" && ap.PriceMicros == 125_000_000 && ap.Source == "trade" {
			foundTradeSnap = true
		}
	}
	if !foundTradeSnap {
		t.Fatalf("expected 2026-10-04 trade price snapshot at 125000000, got %+v", hist)
	}
}

// TestV18ReconcilePositionIsolationCashAndSecurity verifies per-position reconciliation isolation
// and that legacy ReconcileAccount refuses multi-position accounts.
func TestV18ReconcilePositionIsolationCashAndSecurity(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "reconcile_pos.huey.db"), "rec-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Reconcile Isolation", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("SGD", 0.74); err != nil {
		t.Fatal(err)
	}
	ibkr, err := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "USD", false, 5_000_000) // $5,000.00 Cleared
	if err != nil {
		t.Fatal(err)
	}
	// Uncleared $200 deposit on IBKR · USD
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, Date: "2026-11-10", Amount: 200_000, PayeeName: "Pending", Cleared: "Uncleared",
	}); err != nil {
		t.Fatal(err)
	}

	sgdAsset, _ := v.SaveAsset(SaveAssetRequest{BudgetID: bud.ID, Code: "SGD", Name: "SGD", Kind: AssetKindCash, QuoteCurrency: "SGD"})
	sgdPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: sgdAsset.ID, OpeningQtyScaled: 300_000, OpeningDate: "2026-11-01",
	})
	if err != nil {
		t.Fatal(err)
	}
	vwraAsset, _ := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VWRA", Name: "VWRA", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 140_000_000,
	})
	vwraPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: vwraAsset.ID, OpeningQtyScaled: 250_000_000, OpeningDate: "2026-11-01",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Add 10 sh Uncleared on VWRA
	unclearedQty := int64(10_000_000)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, PositionID: vwraPos.ID, Date: "2026-11-12",
		QuantityScaled: &unclearedQty, UnitPriceMicros: 140_000_000, PayeeName: "Pending DRIP", Cleared: "Uncleared",
	}); err != nil {
		t.Fatal(err)
	}

	// Legacy ReconcileAccount MUST error when an account holds >1 position.
	if _, err := v.ReconcileAccount(ReconcileAccountRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, StatementDate: "2026-12-30", StatementBalanceMinor: 500_000, CreateAdjustment: true,
	}); err == nil || !strings.Contains(err.Error(), "ReconcilePosition") {
		t.Fatalf("expected ReconcileAccount to reject multi-position account, got %v", err)
	}

	// Reconcile VWRA position: 250 Cleared -> 255 statement (+5.000000 sh adjustment; +10 Uncleared untouched -> 265 total).
	recVWRA, err := v.ReconcilePosition(ReconcilePositionRequest{
		BudgetID: bud.ID, PositionID: vwraPos.ID, StatementDate: "2026-12-30",
		StatementQtyScaled: 255_000_000, CreateAdjustmentIfDif: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if recVWRA.DeltaQtyScaled != 5_000_000 || recVWRA.AdjustmentTx == nil {
		t.Fatalf("VWRA reconcile result: %+v", recVWRA)
	}

	// Reconcile USD cash position: $5,000 Cleared -> $4,950 statement (-$50 adjustment; +$200 Uncleared untouched -> $5,150 total).
	allPos, _ := v.GetPositions(bud.ID)
	var usdPosID string
	for _, p := range allPos {
		if p.AccountID == ibkr.ID && p.AssetCode == "USD" {
			usdPosID = p.ID
		}
	}
	recUSD, err := v.ReconcilePosition(ReconcilePositionRequest{
		BudgetID: bud.ID, PositionID: usdPosID, StatementDate: "2026-12-30",
		StatementQtyScaled: 495_000, CreateAdjustmentIfDif: true,
	})
	if err != nil || recUSD.DeltaQtyScaled != -5_000 {
		t.Fatalf("USD reconcile: %+v %v", recUSD, err)
	}

	// Verify strict per-position isolation across all 3 positions in IBKR!
	afterPos, _ := v.GetPositions(bud.ID)
	for _, p := range afterPos {
		switch p.ID {
		case vwraPos.ID:
			if p.ClearedQuantityScaled != 255_000_000 || p.UnclearedQuantityScaled != 10_000_000 || p.QuantityScaled != 265_000_000 {
				t.Fatalf("VWRA post-reconcile quantities: %+v", p)
			}
		case usdPosID:
			if p.ClearedQuantityScaled != 495_000 || p.UnclearedQuantityScaled != 20_000 || p.QuantityScaled != 515_000 {
				t.Fatalf("USD post-reconcile quantities: %+v", p)
			}
		case sgdPos.ID:
			var clearedStatus string
			_ = v.db.QueryRow(`SELECT cleared FROM transactions WHERE position_id = ? LIMIT 1`, sgdPos.ID).Scan(&clearedStatus)
			if p.QuantityScaled != 300_000 || clearedStatus != "Cleared" {
				t.Fatalf("SGD position was touched by sibling reconciliation! pos=%+v cleared=%s", p, clearedStatus)
			}
		}
	}
}

// TestV18HistoricalNetWorthFromAssetPricesAndFXSnapshots verifies month-end historical Net Worth
// evaluation: ValueBase(p, M) = CumulativeUnits(p, M) * PriceAsOf(asset, M) * FXAsOf(quote, M).
func TestV18HistoricalNetWorthFromAssetPricesAndFXSnapshots(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "hist_nw.huey.db"), "hist-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Historical NW", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.40); err != nil {
		t.Fatal(err)
	}
	ibkr, err := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	vwra, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VWRA", Name: "VWRA", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 125_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	vwraPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: vwra.ID,
		OpeningQtyScaled: 100_000_000, OpeningPriceMicros: 100_000_000, OpeningDate: "2026-01-10",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = vwraPos

	// Seed dated VWRA prices & USD->SGD FX snapshots across Jan, Feb, Mar 2026.
	var usdAssetID string
	_ = v.db.QueryRow(`SELECT id FROM assets WHERE budget_id = ? AND kind = 'cash' AND code = 'USD'`, bud.ID).Scan(&usdAssetID)
	for _, s := range []struct {
		date   string
		micros int64
		fx     float64
	}{
		{"2026-01-31", 100_000_000, 1.30}, // 100 * $100 * 1.30 = S$13,000.00
		{"2026-02-28", 110_000_000, 1.35}, // 100 * $110 * 1.35 = S$14,850.00
		{"2026-03-31", 125_000_000, 1.40}, // 100 * $125 * 1.40 = S$17,500.00
	} {
		if err := v.UpsertAssetPrice(bud.ID, vwra.ID, s.date, s.micros, 0, "USD", "manual"); err != nil {
			t.Fatal(err)
		}
		if err := v.UpsertAssetPrice(bud.ID, usdAssetID, s.date, 0, s.fx, "SGD", "manual"); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := v.GetReport(bud.ID, "2026-01..2026-03", "")
	if err != nil {
		t.Fatal(err)
	}
	wantMilli := map[string]int64{
		"2026-01": 13_000_000,
		"2026-02": 14_850_000,
		"2026-03": 17_500_000,
	}
	if len(rep.NetWorthTrends) != 3 {
		t.Fatalf("expected 3 months in NetWorthTrends, got %+v", rep.NetWorthTrends)
	}
	for _, pt := range rep.NetWorthTrends {
		if pt.NetWorth != wantMilli[pt.Month] {
			t.Fatalf("month %s NetWorth = %d, want %d", pt.Month, pt.NetWorth, wantMilli[pt.Month])
		}
	}
}

// TestV18CoveringIndexQueryPlans verifies with EXPLAIN QUERY PLAN that hot v18 multi-asset
// aggregations hit covering indexes with zero unexpected temp B-trees.
func TestV18CoveringIndexQueryPlans(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "eqp.huey.db"), "eqp-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	explain := func(sqlStr string, args ...any) string {
		rows, err := v.db.Query("EXPLAIN QUERY PLAN "+sqlStr, args...)
		if err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
		}
		defer rows.Close()
		var parts []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			parts = append(parts, detail)
		}
		return strings.Join(parts, " | ")
	}

	// 1. Exact production query from ListPositionTxRowsByBudget (positions.sql).
	plan1 := explain(`
		SELECT position_id, cleared, quantity_int, quantity_scale, base_amount_int, base_amount_scale
		FROM transactions
		WHERE budget_id = ? AND position_id != ''
	`, "b1")
	if !strings.Contains(plan1, "USING COVERING INDEX") || strings.Contains(plan1, "USE TEMP B-TREE") {
		t.Fatalf("ListPositionTxRowsByBudget: expected covering index without temp B-tree, got: %s", plan1)
	}

	// 2. Exact production query from ListAccounts (queries.go).
	plan2 := explain(`
		SELECT position_id, cleared, quantity_int, quantity_scale
		FROM transactions
		WHERE budget_id = ? AND position_id != ''
	`, "b1")
	if !strings.Contains(plan2, "USING COVERING INDEX") || strings.Contains(plan2, "USE TEMP B-TREE") {
		t.Fatalf("ListAccounts: expected covering index without temp B-tree, got: %s", plan2)
	}

	// 3. Exact production query from ReconcilePosition (positions.go).
	plan3 := explain(`
		SELECT quantity_int, quantity_scale
		FROM transactions
		WHERE budget_id = ? AND position_id = ?
		  AND date <= ?
		  AND lower(cleared) IN ('cleared', 'reconciled')
	`, "b1", "p1", "2026-12-31")
	if !strings.Contains(plan3, "USING COVERING INDEX idx_tx_pos_date_qty") {
		t.Fatalf("ReconcilePosition: expected covering index idx_tx_pos_date_qty, got: %s", plan3)
	}

	// 4. Asset price history lookup ordered by date DESC.
	plan4 := explain(`
		SELECT asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at
		FROM asset_prices
		WHERE asset_id = ?
		ORDER BY date DESC
	`, "a1")
	if !strings.Contains(plan4, "INDEX") || strings.Contains(plan4, "USE TEMP B-TREE") {
		t.Fatalf("expected indexed asset_prices scan without temp B-tree, got: %s", plan4)
	}

	// 5. Simulate an existing v20 vault created with older index definitions (without `cleared`/`budget_id`),
	// reopen it, and confirm ensureSchemaMigrations upgrades both covering indexes automatically.
	if _, err := v.db.Exec(`DROP INDEX idx_tx_budget_pos_qty; DROP INDEX idx_tx_pos_date_qty;
		CREATE INDEX idx_tx_budget_pos_qty ON transactions(budget_id, position_id);
		CREATE INDEX idx_tx_pos_date_qty ON transactions(position_id, date);`); err != nil {
		t.Fatalf("downgrade covering indexes: %v", err)
	}
	vPath := v.path
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v2, err := Open(vPath, "eqp-pass-1")
	if err != nil {
		t.Fatalf("reopen vault after index downgrade: %v", err)
	}
	defer v2.Close()
	v = v2
	planReopen := explain(`
		SELECT quantity_int, quantity_scale
		FROM transactions
		WHERE budget_id = ? AND position_id = ?
		  AND date <= ?
		  AND lower(cleared) IN ('cleared', 'reconciled')
	`, "b1", "p1", "2026-12-31")
	if !strings.Contains(planReopen, "USING COVERING INDEX idx_tx_pos_date_qty") {
		t.Fatalf("expected reopened v18 vault to upgrade idx_tx_pos_date_qty, got: %s", planReopen)
	}
}

// TestV18CanonicalFX120HopRoundTripAndConcurrency verifies 0-drift bit-for-bit recovery across
// 120 base-currency hops (including on-budget security positions & RevaluePositionToMarket rows)
// plus concurrent multi-goroutine reads/writes under -race.
func TestV18CanonicalFX120HopRoundTripAndConcurrency(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "fx120.huey.db"), "fx120-pass")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("120-Hop Canonical FX", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	for cc, r := range map[string]float64{"USD": 1.3485, "CHF": 1.5213, "JPY": 0.00912, "EUR": 1.4625, "GBP": 1.7112} {
		if err := v.SetFXRate(cc, r); err != nil {
			t.Fatal(err)
		}
	}

	accs, _ := v.ListAccounts(bud.ID)
	ocbc := accs[0]
	usdChk, _ := v.CreateAccount(bud.ID, "USD Chk", "Checking", "USD", true, 2_500_000)
	_ = usdChk
	cashFund, _ := v.CreateAccount(bud.ID, "CashFund", "InvestmentAccount", "SGD", true, 0)
	ibkr, _ := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "USD", false, 5_000_000)
	groups, _ := v.ListCategoryGroups(bud.ID)
	cat0 := groups[0].Categories[0]

	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: ocbc.ID, Date: "2026-12-01",
		Amount: 15_000_000, PayeeName: "Salary", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	target := int64(1_250_000)
	_ = v.SetCategoryTarget(bud.ID, cat0.ID, &target)
	_ = v.SetCategoryBudget(bud.ID, "2026-12", cat0.ID, 2_345_670)

	mmf, _ := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "MMF", Name: "SGD MMF", Kind: AssetKindSecurity, QuoteCurrency: "SGD",
		Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 1_000_000,
	})
	mmfPos, _ := v.CreatePosition(CreatePositionRequest{BudgetID: bud.ID, AccountID: cashFund.ID, AssetID: mmf.ID, OnBudget: true})
	vwra, _ := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VWRA", Name: "VWRA", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 135_000_000,
	})
	vwraPos, _ := v.CreatePosition(CreatePositionRequest{BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: vwra.ID, OnBudget: false})

	allPos, _ := v.GetPositions(bud.ID)
	var ocbcPosID, ibkrUSDPosID string
	for _, p := range allPos {
		if p.AccountID == ocbc.ID && p.AssetCode == "SGD" {
			ocbcPosID = p.ID
		}
		if p.AccountID == ibkr.ID && p.AssetCode == "USD" {
			ibkrUSDPosID = p.ID
		}
	}
	if _, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ocbcPosID, FromQuantityScaled: 500_000,
		ToPositionID: mmfPos.ID, ToQuantityScaled: 500_000_000, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	_ = v.UpsertAssetPrice(bud.ID, mmf.ID, "2026-12-10", 1_040_000, 0, "SGD", "manual")
	if _, err := v.RevaluePositionToMarket(bud.ID, mmfPos.ID, "2026-12-10"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-07",
		FromPositionID: ibkrUSDPosID, FromQuantityScaled: 270_000,
		ToPositionID: vwraPos.ID, ToQuantityScaled: 20_000_000, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}

	origRates, _ := v.ListFXRates()
	origMonth, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	origPos, _ := v.GetPositions(bud.ID)

	cycle := []string{"USD", "CHF", "JPY", "EUR", "GBP", "SGD"}
	for hop := 0; hop < 120; hop++ {
		nextCCY := cycle[hop%len(cycle)]
		if _, err := v.SetBaseCurrency(nextCCY); err != nil {
			t.Fatalf("hop %d SetBaseCurrency(%s): %v", hop, nextCCY, err)
		}
		m, err := v.GetBudgetMonth(bud.ID, "2026-12")
		if err != nil {
			t.Fatalf("hop %d GetBudgetMonth: %v", hop, err)
		}
		if m.ToBeBudgeted+m.TotalAvailable != m.OnBudgetCash {
			t.Fatalf("hop %d (%s) identity broken: TBB(%d)+Avail(%d) != Cash(%d)", hop, nextCCY, m.ToBeBudgeted, m.TotalAvailable, m.OnBudgetCash)
		}
	}

	// After 120 hops (20 full cycles ending on SGD), assert exact bit-for-bit recovery!
	finalRates, _ := v.ListFXRates()
	finalMonth, _ := v.GetBudgetMonth(bud.ID, "2026-12")
	finalPos, _ := v.GetPositions(bud.ID)

	origRateMap := make(map[string]float64)
	for _, r := range origRates {
		origRateMap[r.CurrencyCode] = r.RateToBase
	}
	for _, r := range finalRates {
		if want, ok := origRateMap[r.CurrencyCode]; ok && r.RateToBase != want {
			t.Fatalf("120-hop FX drift on %s: got %.12f, want %.12f", r.CurrencyCode, r.RateToBase, want)
		}
	}
	if finalMonth.ToBeBudgeted != origMonth.ToBeBudgeted ||
		finalMonth.TotalAvailable != origMonth.TotalAvailable ||
		finalMonth.OnBudgetCash != origMonth.OnBudgetCash ||
		finalMonth.TrackingBalance != origMonth.TrackingBalance ||
		finalMonth.NetWorth != origMonth.NetWorth {
		t.Fatalf("120-hop month drift:\n got: %+v\nwant: %+v", finalMonth, origMonth)
	}
	if !reflect.DeepEqual(finalPos, origPos) {
		t.Fatalf("120-hop position book/market drift:\n got: %+v\nwant: %+v", finalPos, origPos)
	}

	// Concurrent multi-goroutine readers & writers under -race.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(2)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				_, _ = v.GetPositions(bud.ID)
				_, _ = v.GetAssets(bud.ID)
				_, _ = v.GetAssetAllocation(bud.ID, 10_000)
				_, _ = v.GetBudgetMonth(bud.ID, "2026-11")
				_, _ = v.GetReport(bud.ID, "6m", "")
			}
		}(g)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				_ = v.UpsertAssetPrice(bud.ID, vwra.ID, fmt.Sprintf("2026-11-%02d", 11+i), int64(135_000_000+i*100_000), 0, "USD", "manual")
			}
		}(g)
	}
	wg.Wait()
}

// TestV18ReviewerDefectRegressions covers all P1/P2 defects reported in Phase 1 adversarial review (#498).
func TestV18ReviewerDefectRegressions(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "v18-regressions.huey.db"), "regress-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "SGD", true)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	ocbc, err := v.CreateAccount(bud.ID, "OCBC", "Checking", "SGD", true, 10000000) // S$10,000
	if err != nil {
		t.Fatalf("CreateAccount OCBC: %v", err)
	}
	ibkr, err := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "SGD", false, 5000000) // S$5,000
	if err != nil {
		t.Fatalf("CreateAccount IBKR: %v", err)
	}
	groups, err := v.ListCategoryGroups(bud.ID)
	if err != nil || len(groups) == 0 || len(groups[0].Categories) == 0 {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	catID := groups[0].Categories[0].ID

	// Create security asset & position
	mmf, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "MMF", Name: "SGD MMF", Kind: AssetKindSecurity,
		QuoteCurrency: "SGD", Precision: 4, ValuationMode: ValuationManual, UnitPriceMicros: 1_100_000,
	})
	if err != nil {
		t.Fatalf("SaveAsset MMF: %v", err)
	}
	mmfPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: ocbc.ID, AssetID: mmf.ID, OnBudget: true,
		OpeningQtyScaled: 1000_0000, OpeningPriceMicros: 1_100_000, OpeningDate: "2026-12-01",
	})
	if err != nil {
		t.Fatalf("CreatePosition MMF: %v", err)
	}

	// --- Defect 1: SaveTransaction security metadata edit, revalue edit, self-transfer bypass, bounds ---
	mmfTxs, err := v.ListTransactionsFiltered(TransactionFilterRequest{BudgetID: bud.ID, PositionID: mmfPos.ID})
	if err != nil || len(mmfTxs.Transactions) != 1 {
		t.Fatalf("expected 1 opening tx in MMF, got %+v err=%v", mmfTxs, err)
	}
	openTx := mmfTxs.Transactions[0]
	edited, err := v.SaveTransaction(SaveTransactionRequest{
		ID: openTx.ID, BudgetID: bud.ID, AccountID: ocbc.ID, PositionID: mmfPos.ID,
		Date: openTx.Date, PayeeName: openTx.PayeeName, CategoryID: openTx.CategoryID,
		Memo: "Edited memo only", Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction metadata edit on security tx: %v", err)
	}
	if edited.QuantityScaled != 1000_0000 || edited.UnitPriceMicros != 1_100_000 || edited.BaseAmountMinor != openTx.BaseAmountMinor {
		t.Fatalf("security metadata edit wiped values: got qty=%d px=%d base=%d (want qty=10000000 px=1100000 base=%d)",
			edited.QuantityScaled, edited.UnitPriceMicros, edited.BaseAmountMinor, openTx.BaseAmountMinor)
	}

	// RevalueToMarket edit preserves BaseAmountMinor when QuantityScaled == 0
	if err := v.UpsertAssetPrice(bud.ID, mmf.ID, "2099-12-31", 1_150_000, 0, "SGD", "manual"); err != nil {
		t.Fatalf("UpsertAssetPrice: %v", err)
	}
	revTx, err := v.RevaluePositionToMarket(bud.ID, mmfPos.ID, "2026-12-06")
	if err != nil || revTx == nil || revTx.BaseAmountMinor != 5000 {
		t.Fatalf("RevaluePositionToMarket: %+v err=%v", revTx, err)
	}
	zeroQty := int64(0)
	editedRev, err := v.SaveTransaction(SaveTransactionRequest{
		ID: revTx.ID, BudgetID: bud.ID, AccountID: ocbc.ID, PositionID: mmfPos.ID,
		Date: revTx.Date, QuantityScaled: &zeroQty, UnitPriceMicros: revTx.UnitPriceMicros,
		PayeeName: revTx.PayeeName, CategoryID: revTx.CategoryID, Memo: "Revalue memo tweak", Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction revalue edit: %v", err)
	}
	if editedRev.BaseAmountMinor != 5000 {
		t.Fatalf("revalue edit wiped BaseAmountMinor: got %d, want 5000", editedRev.BaseAmountMinor)
	}

	// Self-position transfer bypass via AccountID (PositionID=="") + TransferPositionID == primaryPosID
	positions, _ := v.GetPositions(bud.ID)
	var ocbcCashPosID, ibkrCashPosID string
	for _, p := range positions {
		if p.AccountID == ocbc.ID && p.AssetCode == "SGD" {
			ocbcCashPosID = p.ID
		}
		if p.AccountID == ibkr.ID && p.AssetCode == "SGD" {
			ibkrCashPosID = p.ID
		}
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: ocbc.ID, Date: "2026-12-06", Amount: -100000,
		TransferPositionID: ocbcCashPosID,
	}); err == nil {
		t.Fatal("expected error for self-position transfer via AccountID + TransferPositionID")
	}
	// Bounds validation on QuantityScaled and UnitPriceMicros
	hugeQty := MaxMonetaryMilliunits + 1
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, PositionID: mmfPos.ID, Date: "2026-12-06", QuantityScaled: &hugeQty,
	}); err == nil {
		t.Fatal("expected error for out-of-range QuantityScaled")
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, PositionID: mmfPos.ID, Date: "2026-12-06", UnitPriceMicros: -1,
	}); err == nil {
		t.Fatal("expected error for negative UnitPriceMicros")
	}

	// --- Defect 2: UpdatePosition enriched return, OnBudget scope-flip identity (AssetClassOverrideID retired in v20) ---
	note := "Emergency MMF"
	updPos, err := v.UpdatePosition(UpdatePositionRequest{
		BudgetID: bud.ID, PositionID: mmfPos.ID, Note: &note,
	})
	if err != nil {
		t.Fatalf("UpdatePosition: %v", err)
	}
	if updPos.QuantityScaled != 1000_0000 || updPos.BookValueBaseMinor != 115000 || updPos.MarketValueBaseMinor != 115000 {
		t.Fatalf("UpdatePosition returned zeroed/stale valuation: %+v", updPos)
	}

	// Cross-scope On->Off transfer with category, then flip Off->On -> identity must remain exact!
	if _, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ocbcCashPosID, FromQuantityScaled: 50000,
		ToPositionID: ibkrCashPosID, ToQuantityScaled: 50000,
		CategoryID: catID, Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("CreateTradeOrConvert On->Off: %v", err)
	}
	trueVal, falseVal := true, false
	if _, err := v.UpdatePosition(UpdatePositionRequest{BudgetID: bud.ID, PositionID: ibkrCashPosID, OnBudget: &trueVal}); err != nil {
		t.Fatalf("UpdatePosition OnBudget false->true: %v", err)
	}
	mv1, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth after false->true: %v", err)
	}
	if mv1.ToBeBudgeted+mv1.TotalAvailable != mv1.OnBudgetCash {
		t.Fatalf("identity broken after OnBudget false->true: TBB=%d Avail=%d Cash=%d", mv1.ToBeBudgeted, mv1.TotalAvailable, mv1.OnBudgetCash)
	}
	// Flip back true->false -> identity must also remain exact!
	if _, err := v.UpdatePosition(UpdatePositionRequest{BudgetID: bud.ID, PositionID: ibkrCashPosID, OnBudget: &falseVal}); err != nil {
		t.Fatalf("UpdatePosition OnBudget true->false: %v", err)
	}
	mv2, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth after true->false: %v", err)
	}
	if mv2.ToBeBudgeted+mv2.TotalAvailable != mv2.OnBudgetCash {
		t.Fatalf("identity broken after OnBudget true->false: TBB=%d Avail=%d Cash=%d", mv2.ToBeBudgeted, mv2.TotalAvailable, mv2.OnBudgetCash)
	}

	// --- Defect 3: BulkUpdateTransactions rejects moving security tx; deleting counter-leg clears sub_transactions.transfer_position_id ---
	targetAcc := ibkr.ID
	if _, err := v.BulkUpdateTransactions(bud.ID, []string{openTx.ID}, BulkTransactionPatch{AccountID: &targetAcc}); err == nil {
		t.Fatal("expected BulkUpdateTransactions to reject moving security tx between accounts")
	}
	// Create fee-split trade and delete its counter-leg -> sub_transactions.transfer_position_id must be cleared!
	feeTrade, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ocbcCashPosID, FromQuantityScaled: 11500,
		ToPositionID: mmfPos.ID, ToQuantityScaled: 100_0000,
		FeeMinor: 100, FeeCategoryID: catID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("CreateTradeOrConvert with fee split: %v", err)
	}
	if err := v.DeleteTransaction(bud.ID, feeTrade.ToTx.ID); err != nil {
		t.Fatalf("DeleteTransaction counter-leg: %v", err)
	}
	var danglingPos int
	if err := v.db.QueryRow(`SELECT COUNT(*) FROM sub_transactions WHERE transaction_id = ? AND transfer_position_id != ''`, feeTrade.FromTx.ID).Scan(&danglingPos); err != nil || danglingPos != 0 {
		t.Fatalf("expected 0 dangling sub_transactions.transfer_position_id after counter-leg delete, got %d (err=%v)", danglingPos, err)
	}

	// --- Defect 4: CreateTradeOrConvert category validation & SetFXRate cash price_micros == 1000000 ---
	if _, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ocbcCashPosID, FromQuantityScaled: 1000,
		ToPositionID: ibkrCashPosID, ToQuantityScaled: 1000,
		CategoryID: "nonexistent-cat",
	}); err == nil {
		t.Fatal("expected error for nonexistent CategoryID in CreateTradeOrConvert")
	}
	if _, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ocbcCashPosID, FromQuantityScaled: 1000,
		ToPositionID: mmfPos.ID, ToQuantityScaled: 10_0000,
		FeeMinor: 100, FeeCategoryID: CatSplit,
	}); err == nil {
		t.Fatal("expected error for CatSplit FeeCategoryID in CreateTradeOrConvert")
	}
	if err := v.SetFXRate("USD", 1.35); err != nil {
		t.Fatalf("SetFXRate: %v", err)
	}
	assets, _ := v.GetAssets(bud.ID)
	for _, a := range assets {
		if a.Kind == AssetKindCash && a.Code == "USD" {
			hist, err := v.GetAssetPriceHistory(bud.ID, a.ID)
			if err != nil || len(hist) == 0 || hist[0].PriceMicros != 1_000_000 {
				t.Fatalf("expected cash asset_prices price_micros=1000000 after SetFXRate, got %+v err=%v", hist, err)
			}
		}
	}
}

// TestV18QAPhase4OnBudgetSecurityRollupAndSplitCounterEdit verifies #518 QA fixes:
// 1. On-budget security positions roll up into ListAccounts, GetPositions, GetAssets, and GetBudgetMonth().NetWorth identically.
// 2. Metadata-only edits (Date/Memo/Cleared/Flag) on a fee-split trade's security counter-leg succeed while structural edits are rejected.
func TestV18QAPhase4OnBudgetSecurityRollupAndSplitCounterEdit(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "v18-qa-p4.huey.db"), "qa-p4-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", true)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	treasury, err := v.CreateAccount(bud.ID, "Treasury", "Savings", "USD", true, 2_500_000) // $2,500 USD on-budget
	if err != nil {
		t.Fatalf("CreateAccount Treasury: %v", err)
	}
	sgov, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "SGOV", Name: "iShares 0-3M Treasury", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 4, ValuationMode: ValuationManual, UnitPriceMicros: 100_000_000,
	})
	if err != nil {
		t.Fatalf("SaveAsset SGOV: %v", err)
	}
	sgovPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: treasury.ID, AssetID: sgov.ID, OnBudget: true,
	})
	if err != nil {
		t.Fatalf("CreatePosition SGOV: %v", err)
	}
	positions, _ := v.GetPositions(bud.ID)
	var treasuryCashPosID string
	for _, p := range positions {
		if p.AccountID == treasury.ID && p.AssetCode == "USD" {
			treasuryCashPosID = p.ID
		}
	}

	// Buy 15 SGOV @ $100 ($1,500) + $5 fee -> leaves $995 cash + 15 SGOV (book $1,500).
	// Then price moves to $112 -> 15 SGOV MV = $1,680 -> Total MV = $995 + $1,680 = $2,675.
	trade, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-05",
		FromPositionID: treasuryCashPosID, FromQuantityScaled: 150_000,
		ToPositionID: sgovPos.ID, ToQuantityScaled: 15_0000,
		FeeMinor: 500, Cleared: "Cleared", Memo: "Buy 15 SGOV",
	})
	if err != nil {
		t.Fatalf("CreateTradeOrConvert SGOV: %v", err)
	}
	if err := v.UpsertAssetPrice(bud.ID, sgov.ID, "2099-12-31", 112_000_000, 0, "USD", "manual"); err != nil {
		t.Fatalf("UpsertAssetPrice SGOV: %v", err)
	}

	// 1. Verify exact 4-way equality across ListAccounts, GetPositions, GetAssets, and GetBudgetMonth().NetWorth!
	accs, err := v.ListAccounts(bud.ID)
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	var sumAccEffBase int64
	for _, a := range accs {
		if !a.Hidden {
			sumAccEffBase += a.EffectiveBalanceInBase
		}
	}
	posList, err := v.GetPositions(bud.ID)
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	var sumPosMVBase int64
	for _, p := range posList {
		if !p.Hidden {
			sumPosMVBase += MinorToMilli(p.MarketValueBaseMinor, 2)
		}
	}
	assetList, err := v.GetAssets(bud.ID)
	if err != nil {
		t.Fatalf("GetAssets: %v", err)
	}
	var sumAssetMVBase int64
	for _, a := range assetList {
		sumAssetMVBase += MinorToMilli(a.TotalMarketBaseMinor, 2)
	}
	mv, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth: %v", err)
	}
	wantMV := int64(2_675_000) // $995 cash + $1,680 SGOV
	if sumAccEffBase != wantMV || sumPosMVBase != wantMV || sumAssetMVBase != wantMV || mv.NetWorth != wantMV {
		t.Fatalf("4-way Net Worth mismatch (want %d): accounts=%d positions=%d assets=%d budgetMonth=%d",
			wantMV, sumAccEffBase, sumPosMVBase, sumAssetMVBase, mv.NetWorth)
	}
	// Frozen book value budget identity must still hold ($2,495 book value = $995 cash + $1,500 SGOV book)!
	if mv.ToBeBudgeted+mv.TotalAvailable != mv.OnBudgetCash || mv.OnBudgetCash != 2_495_000 {
		t.Fatalf("budget identity broken: TBB=%d Avail=%d Cash=%d", mv.ToBeBudgeted, mv.TotalAvailable, mv.OnBudgetCash)
	}

	// 2. Metadata-only edit on fee-split trade's security counter-leg must SUCCEED (both with and without TransferPositionID).
	qty15 := int64(15_0000)
	edited, err := v.SaveTransaction(SaveTransactionRequest{
		ID: trade.ToTx.ID, BudgetID: bud.ID, AccountID: treasury.ID, PositionID: sgovPos.ID,
		Date: "2026-12-06", QuantityScaled: &qty15, UnitPriceMicros: trade.ToTx.UnitPriceMicros,
		Memo: "Updated SGOV memo", Cleared: "Reconciled", Flag: "Blue",
	})
	if err != nil {
		t.Fatalf("metadata-only edit on fee-split security counter-leg failed: %v", err)
	}
	if edited.Memo != "Updated SGOV memo" || edited.Cleared != "Reconciled" || edited.Flag != "Blue" || edited.QuantityScaled != 15_0000 || edited.TransferPositionID != treasuryCashPosID {
		t.Fatalf("unexpected edited split counter-leg: %+v", edited)
	}
	// Quantity edit on fee-split security counter-leg updates units and recomputes implied unit price ($1500 / 20 = $75.00) while keeping parent cash split balanced!
	qty20 := int64(20_0000)
	editedQty, err := v.SaveTransaction(SaveTransactionRequest{
		ID: trade.ToTx.ID, BudgetID: bud.ID, AccountID: treasury.ID, PositionID: sgovPos.ID,
		Date: "2026-12-06", QuantityScaled: &qty20, UnitPriceMicros: trade.ToTx.UnitPriceMicros,
		Memo: "Updated to 20 SGOV", Cleared: "Reconciled",
	})
	if err != nil {
		t.Fatalf("quantity edit on fee-split security counter-leg failed: %v", err)
	}
	if editedQty.QuantityScaled != 20_0000 || editedQty.UnitPriceMicros != 75_000_000 || editedQty.BaseAmountMinor != trade.ToTx.BaseAmountMinor {
		t.Fatalf("unexpected fee-split qty edit result: qty=%d px=%d base=%d (want 200000, 75000000, %d)",
			editedQty.QuantityScaled, editedQty.UnitPriceMicros, editedQty.BaseAmountMinor, trade.ToTx.BaseAmountMinor)
	}
	// Structural position/account change on fee-split security counter-leg must still be REJECTED!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: trade.ToTx.ID, BudgetID: bud.ID, AccountID: treasury.ID, PositionID: treasuryCashPosID,
		Date: "2026-12-06", Memo: "Try position change", Cleared: "Reconciled",
	}); err == nil {
		t.Fatal("expected structural position change on fee-split security counter-leg to be rejected")
	}
}

// TestV18TradeAndFXConversionEditPreservation covers all 4 P0 cases from #528/#529:
// (a) no-fee trade security leg metadata edit -> cash leg untouched
// (b) no-fee trade cash leg metadata edit -> security units untouched
// (c) fee-split parent cash row metadata edit (both same-account & cross-account) -> security counter-leg preserved
// (d) cross-currency cash-to-cash FX conversion (1000 USD -> 920 EUR) metadata edit -> €920 & exchange_rate preserved
func TestV18TradeAndFXConversionEditPreservation(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "v18-trade-edit.huey.db"), "trade-edit-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", true)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	if err := v.SetFXRate("EUR", 1.15); err != nil {
		t.Fatalf("SetFXRate EUR: %v", err)
	}
	ibkr, err := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "USD", false, 10_000_000) // $10,000 USD
	if err != nil {
		t.Fatalf("CreateAccount IBKR: %v", err)
	}
	bank, err := v.CreateAccount(bud.ID, "Bank", "Checking", "USD", true, 5_000_000) // $5,000 USD
	if err != nil {
		t.Fatalf("CreateAccount Bank: %v", err)
	}
	vwra, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VWRA", Name: "Vanguard All-World", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 6, ValuationMode: ValuationManual, UnitPriceMicros: 125_000_000,
	})
	if err != nil {
		t.Fatalf("SaveAsset VWRA: %v", err)
	}
	vwraPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: vwra.ID, OnBudget: false,
	})
	if err != nil {
		t.Fatalf("CreatePosition VWRA: %v", err)
	}
	eurAsset, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "EUR", Name: "Euro", Kind: AssetKindCash,
	})
	if err != nil {
		t.Fatalf("SaveAsset EUR: %v", err)
	}
	eurPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: ibkr.ID, AssetID: eurAsset.ID, OnBudget: false,
	})
	if err != nil {
		t.Fatalf("CreatePosition EUR: %v", err)
	}

	positions, _ := v.GetPositions(bud.ID)
	var ibkrUSDPosID, bankUSDPosID string
	for _, p := range positions {
		if p.AccountID == ibkr.ID && p.AssetCode == "USD" {
			ibkrUSDPosID = p.ID
		}
		if p.AccountID == bank.ID && p.AssetCode == "USD" {
			bankUSDPosID = p.ID
		}
	}

	// --- (a) & (b) No-fee trade pair: 10 VWRA for $1,250 USD ---
	noFee, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-05",
		FromPositionID: ibkrUSDPosID, FromQuantityScaled: 125_000,
		ToPositionID: vwraPos.ID, ToQuantityScaled: 10_000_000,
		Cleared: "Cleared", Memo: "No-fee Buy 10 VWRA",
	})
	if err != nil {
		t.Fatalf("CreateTradeOrConvert no-fee: %v", err)
	}
	// (a) Edit memo on VWRA security leg -> USD cash leg must stay -$1,250.00!
	qty10 := int64(10_000_000)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: noFee.ToTx.ID, BudgetID: bud.ID, AccountID: ibkr.ID, PositionID: vwraPos.ID,
		Date: "2026-12-05", QuantityScaled: &qty10, UnitPriceMicros: noFee.ToTx.UnitPriceMicros,
		TransferPositionID: ibkrUSDPosID, Memo: "Edited from VWRA leg", Cleared: "Reconciled", Flag: "Green",
	}); err != nil {
		t.Fatalf("(a) edit no-fee security leg failed: %v", err)
	}
	var cashAmtInt, cashQtyInt, cashMemo string
	var cashAmtScale, cashQtyScale int
	if err := v.db.QueryRow(`SELECT amount_int, amount_scale, quantity_int, quantity_scale, memo FROM transactions WHERE id = ?`, noFee.FromTx.ID).Scan(&cashAmtInt, &cashAmtScale, &cashQtyInt, &cashQtyScale, &cashMemo); err != nil {
		t.Fatal(err)
	}
	cashAmt := MustDecimalFromDB(cashAmtInt, cashAmtScale).Int64AtScale(cashAmtScale)
	cashQty := MustDecimalFromDB(cashQtyInt, cashQtyScale).Int64AtScale(cashQtyScale)
	if cashAmt != -125_000 || cashQty != -125_000 || cashMemo != "Edited from VWRA leg" {
		t.Fatalf("(a) cash leg corrupted after security leg edit: amt=%d qty=%d memo=%q", cashAmt, cashQty, cashMemo)
	}

	// (b) Edit memo on USD cash leg -> VWRA leg must stay 10_000_000 shares @ 125_000_000 micros!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: noFee.FromTx.ID, BudgetID: bud.ID, AccountID: ibkr.ID, PositionID: ibkrUSDPosID,
		Date: "2026-12-05", Amount: -1_250_000,
		TransferPositionID: vwraPos.ID, Memo: "Edited from USD leg", Cleared: "Cleared", Flag: "Blue",
	}); err != nil {
		t.Fatalf("(b) edit no-fee cash leg failed: %v", err)
	}
	var secQtyInt, secPxInt, secMemo string
	var secQtyScale, secPxScale int
	if err := v.db.QueryRow(`SELECT quantity_int, quantity_scale, unit_price_int, unit_price_scale, memo FROM transactions WHERE id = ?`, noFee.ToTx.ID).Scan(&secQtyInt, &secQtyScale, &secPxInt, &secPxScale, &secMemo); err != nil {
		t.Fatal(err)
	}
	secQty := MustDecimalFromDB(secQtyInt, secQtyScale).Int64AtScale(secQtyScale)
	secPx := MustDecimalFromDB(secPxInt, secPxScale).Int64AtScale(6)
	if secQty != 10_000_000 || secPx != 125_000_000 || secMemo != "Edited from USD leg" {
		t.Fatalf("(b) security leg corrupted after cash leg edit: qty=%d px=%d memo=%q", secQty, secPx, secMemo)
	}

	// --- (c) Fee-split parent cash row metadata edit (same-account AND cross-account) ---
	for _, tc := range []struct {
		name      string
		fromPosID string
		fromAccID string
	}{
		{"same-account", ibkrUSDPosID, ibkr.ID},
		{"cross-account", bankUSDPosID, bank.ID},
	} {
		ft, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
			BudgetID: bud.ID, Date: "2026-12-06",
			FromPositionID: tc.fromPosID, FromQuantityScaled: 50_000,
			ToPositionID: vwraPos.ID, ToQuantityScaled: 4_000_000,
			FeeMinor: 250, Cleared: "Cleared", Memo: "Fee trade " + tc.name,
		})
		if err != nil {
			t.Fatalf("(c) %s CreateTradeOrConvert: %v", tc.name, err)
		}
		parentList, err := v.ListTransactionsFiltered(TransactionFilterRequest{BudgetID: bud.ID, PositionID: tc.fromPosID})
		if err != nil {
			t.Fatal(err)
		}
		var parentTx *Transaction
		for i := range parentList.Transactions {
			if parentList.Transactions[i].ID == ft.FromTx.ID {
				parentTx = &parentList.Transactions[i]
				break
			}
		}
		if parentTx == nil || len(parentTx.SubTransactions) != 2 {
			t.Fatalf("(c) %s expected 2 sub-transactions on parent, got %+v", tc.name, parentTx)
		}
		if _, err := v.SaveTransaction(SaveTransactionRequest{
			ID: parentTx.ID, BudgetID: bud.ID, AccountID: tc.fromAccID, PositionID: tc.fromPosID,
			Date: "2026-12-06", Amount: parentTx.Amount,
			PayeeName: parentTx.PayeeName, CategoryID: CatSplit,
			Memo: "Updated parent " + tc.name, Cleared: "Reconciled", Flag: "Orange",
			SubTransactions: parentTx.SubTransactions,
		}); err != nil {
			t.Fatalf("(c) %s edit fee-split parent cash row failed: %v", tc.name, err)
		}
		var pSecQtyInt, pSecPxInt, pSecFlag string
		var pSecQtyScale, pSecPxScale int
		if err := v.db.QueryRow(`SELECT quantity_int, quantity_scale, unit_price_int, unit_price_scale, flag FROM transactions WHERE id = ?`, ft.ToTx.ID).Scan(&pSecQtyInt, &pSecQtyScale, &pSecPxInt, &pSecPxScale, &pSecFlag); err != nil {
			t.Fatalf("(c) %s security counter-row missing after parent edit: %v", tc.name, err)
		}
		pSecQty := MustDecimalFromDB(pSecQtyInt, pSecQtyScale).Int64AtScale(pSecQtyScale)
		pSecPx := MustDecimalFromDB(pSecPxInt, pSecPxScale).Int64AtScale(6)
		if pSecQty != 4_000_000 || pSecPx != 125_000_000 || pSecFlag != "Orange" {
			t.Fatalf("(c) %s security counter-row corrupted: qty=%d px=%d flag=%q", tc.name, pSecQty, pSecPx, pSecFlag)
		}
	}

	// --- (d) Cross-currency cash-to-cash FX conversion (1000 USD -> 920 EUR) ---
	fxConv, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: ibkrUSDPosID, FromQuantityScaled: 100_000, // $1,000.00
		ToPositionID: eurPos.ID, ToQuantityScaled: 92_000, // €920.00
		Cleared: "Cleared", Memo: "FX 1000 USD -> 920 EUR",
	})
	if err != nil {
		t.Fatalf("(d) CreateTradeOrConvert FX: %v", err)
	}
	if math.Abs(fxConv.FromTx.ExchangeRate-0.92) > 1e-6 || math.Abs(fxConv.ToTx.ExchangeRate-(1000.0/920.0)) > 1e-6 {
		t.Fatalf("(d) expected actual exchange_rate 0.92 / 1.086956, got from=%.6f to=%.6f", fxConv.FromTx.ExchangeRate, fxConv.ToTx.ExchangeRate)
	}
	// Edit memo on USD leg (without re-sending transferAmount/exchangeRate) -> EUR leg must stay €920.00!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: fxConv.FromTx.ID, BudgetID: bud.ID, AccountID: ibkr.ID, PositionID: ibkrUSDPosID,
		Date: "2026-12-06", Amount: -1_000_000,
		TransferPositionID: eurPos.ID, Memo: "FX memo updated", Cleared: "Reconciled",
	}); err != nil {
		t.Fatalf("(d) edit FX conversion USD leg failed: %v", err)
	}
	var eurAmtInt, eurQtyInt, eurMemo string
	var eurAmtScale, eurQtyScale int
	if err := v.db.QueryRow(`SELECT amount_int, amount_scale, quantity_int, quantity_scale, memo FROM transactions WHERE id = ?`, fxConv.ToTx.ID).Scan(&eurAmtInt, &eurAmtScale, &eurQtyInt, &eurQtyScale, &eurMemo); err != nil {
		t.Fatal(err)
	}
	eurAmt := MustDecimalFromDB(eurAmtInt, eurAmtScale).Int64AtScale(eurAmtScale)
	eurQty := MustDecimalFromDB(eurQtyInt, eurQtyScale).Int64AtScale(eurQtyScale)
	if eurAmt != 92_000 || eurQty != 92_000 || eurMemo != "FX memo updated" {
		t.Fatalf("(d) EUR leg corrupted after USD leg edit: amt=%d qty=%d memo=%q (want 92000)", eurAmt, eurQty, eurMemo)
	}

	// --- (e) Cross-scope On-Budget Cash -> Off-Budget Security with fee split preserves principal CategoryID & TBB identity ---
	groups, err := v.ListCategoryGroups(bud.ID)
	if err != nil || len(groups) == 0 || len(groups[0].Categories) == 0 {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	investCatID := groups[0].Categories[0].ID
	feeCatID := groups[0].Categories[0].ID
	if len(groups[0].Categories) > 1 {
		feeCatID = groups[0].Categories[1].ID
	}
	if err := v.SetCategoryBudget(bud.ID, "2026-12", investCatID, 2_000_000); err != nil {
		t.Fatalf("SetCategoryBudget: %v", err)
	}
	crossFee, err := v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: bud.ID, Date: "2026-12-06",
		FromPositionID: bankUSDPosID, FromQuantityScaled: 125_000, // $1,250.00 principal from On-Budget Bank
		ToPositionID: vwraPos.ID, ToQuantityScaled: 10_000_000, // 10 VWRA in Off-Budget IBKR
		CategoryID: investCatID, FeeMinor: 250, FeeCategoryID: feeCatID,
		Cleared: "Cleared", Memo: "Cross-scope buy with fee",
	})
	if err != nil {
		t.Fatalf("(e) cross-scope fee-split trade failed: %v", err)
	}
	var subPrincipalCat string
	if err := v.db.QueryRow(`SELECT category_id FROM sub_transactions WHERE transaction_id = ? AND transfer_transaction_id = ?`, crossFee.FromTx.ID, crossFee.ToTx.ID).Scan(&subPrincipalCat); err != nil {
		t.Fatalf("(e) query Sub 1 category_id: %v", err)
	}
	if subPrincipalCat != investCatID {
		t.Fatalf("(e) expected Sub 1 principal category_id=%q, got %q", investCatID, subPrincipalCat)
	}
	mvCross, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("(e) GetBudgetMonth: %v", err)
	}
	if mvCross.ToBeBudgeted+mvCross.TotalAvailable != mvCross.OnBudgetCash {
		t.Fatalf("(e) budget identity broken after cross-scope fee-split trade: TBB(%d) + Avail(%d) != Cash(%d)",
			mvCross.ToBeBudgeted, mvCross.TotalAvailable, mvCross.OnBudgetCash)
	}
	// Editing the cross-scope fee-split parent cash row via SaveTransaction must preserve Sub 1 category_id & TBB identity!
	crossParentList, err := v.ListTransactionsFiltered(TransactionFilterRequest{BudgetID: bud.ID, PositionID: bankUSDPosID})
	if err != nil {
		t.Fatal(err)
	}
	var crossParent *Transaction
	for i := range crossParentList.Transactions {
		if crossParentList.Transactions[i].ID == crossFee.FromTx.ID {
			crossParent = &crossParentList.Transactions[i]
			break
		}
	}
	if crossParent == nil || len(crossParent.SubTransactions) != 2 {
		t.Fatalf("(e) expected 2 sub-transactions on cross-scope parent, got %+v", crossParent)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: crossParent.ID, BudgetID: bud.ID, AccountID: bank.ID, PositionID: bankUSDPosID,
		Date: crossParent.Date, Amount: crossParent.Amount,
		PayeeName: crossParent.PayeeName, CategoryID: CatSplit,
		Memo: "Edited cross-scope parent memo", Cleared: "Reconciled",
		SubTransactions: crossParent.SubTransactions,
	}); err != nil {
		t.Fatalf("(e) SaveTransaction edit on cross-scope fee-split parent failed: %v", err)
	}
	subPrincipalCat = ""
	if err := v.db.QueryRow(`SELECT category_id FROM sub_transactions WHERE transaction_id = ? AND transfer_transaction_id = ?`, crossFee.FromTx.ID, crossFee.ToTx.ID).Scan(&subPrincipalCat); err != nil {
		t.Fatalf("(e) re-query Sub 1 category_id: %v", err)
	}
	if subPrincipalCat != investCatID {
		t.Fatalf("(e) SaveTransaction wiped Sub 1 principal category_id: got %q, want %q", subPrincipalCat, investCatID)
	}
	mvCrossAfter, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("(e) GetBudgetMonth after edit: %v", err)
	}
	if mvCrossAfter.ToBeBudgeted+mvCrossAfter.TotalAvailable != mvCrossAfter.OnBudgetCash || mvCrossAfter.ToBeBudgeted != mvCross.ToBeBudgeted {
		t.Fatalf("(e) budget identity drifted after parent edit: got TBB=%d Avail=%d Cash=%d (want TBB=%d)",
			mvCrossAfter.ToBeBudgeted, mvCrossAfter.TotalAvailable, mvCrossAfter.OnBudgetCash, mvCross.ToBeBudgeted)
	}

	// Duplicate asset code returns clean user-friendly error (no raw sqlite3 constraint string).
	if _, err := v.SaveAsset(SaveAssetRequest{BudgetID: bud.ID, Code: "VWRA", Name: "Duplicate VWRA", Kind: AssetKindSecurity, QuoteCurrency: "USD", Precision: 6}); err == nil || err.Error() != `asset "VWRA" already exists` {
		t.Fatalf("expected friendly duplicate asset error, got %v", err)
	}

	// Cash assets created before GetAssetAllocation get backfilled to Cash & Equivalents, and new cash accounts attach immediately.
	if _, err := v.GetAssetAllocation(bud.ID, 0); err != nil {
		t.Fatalf("GetAssetAllocation: %v", err)
	}
	if _, err := v.CreateAccount(bud.ID, "GBP Savings", "Savings", "GBP", true, 0); err != nil {
		t.Fatalf("CreateAccount GBP: %v", err)
	}
	allAssets, err := v.GetAssets(bud.ID)
	if err != nil {
		t.Fatalf("GetAssets: %v", err)
	}
	for _, a := range allAssets {
		if a.Kind == AssetKindCash && (a.Code == "USD" || a.Code == "GBP") && a.AssetClassID == "" {
			t.Fatalf("expected cash asset %s to have Cash asset_class_id, got empty", a.Code)
		}
	}

	// --- (f) Editing QuantityScaled & UnitPriceMicros on no-fee 2-leg trade security leg syncs paired cash leg ---
	qty12 := int64(12_000_000)
	updTradeSec, err := v.SaveTransaction(SaveTransactionRequest{
		ID: noFee.ToTx.ID, BudgetID: bud.ID, AccountID: ibkr.ID, PositionID: vwraPos.ID,
		Date: "2026-12-06", QuantityScaled: &qty12, UnitPriceMicros: 130_000_000, // 12 * $130 = $1,560.00
		TransferPositionID: ibkrUSDPosID, Memo: "Revised to 12 VWRA @ 130", Cleared: "Reconciled", Flag: "Purple",
	})
	if err != nil {
		t.Fatalf("(f) edit no-fee trade security qty/price failed: %v", err)
	}
	if updTradeSec.QuantityScaled != 12_000_000 || updTradeSec.UnitPriceMicros != 130_000_000 || updTradeSec.BaseAmountMinor != 156_000 {
		t.Fatalf("(f) unexpected updated security leg: %+v", updTradeSec)
	}
	var syncedCashAmtInt, syncedCashQtyInt, syncedCashBaseInt string
	var syncedCashAmtScale, syncedCashQtyScale, syncedCashBaseScale int
	if err := v.db.QueryRow(`SELECT amount_int, amount_scale, quantity_int, quantity_scale, base_amount_int, base_amount_scale FROM transactions WHERE id = ?`, noFee.FromTx.ID).Scan(&syncedCashAmtInt, &syncedCashAmtScale, &syncedCashQtyInt, &syncedCashQtyScale, &syncedCashBaseInt, &syncedCashBaseScale); err != nil {
		t.Fatal(err)
	}
	syncedCashAmt := MustDecimalFromDB(syncedCashAmtInt, syncedCashAmtScale).Int64AtScale(syncedCashAmtScale)
	syncedCashQty := MustDecimalFromDB(syncedCashQtyInt, syncedCashQtyScale).Int64AtScale(syncedCashQtyScale)
	syncedCashBase := MustDecimalFromDB(syncedCashBaseInt, syncedCashBaseScale).Int64AtScale(syncedCashBaseScale)
	if syncedCashAmt != -156_000 || syncedCashQty != -156_000 || syncedCashBase != -156_000 {
		t.Fatalf("(f) paired cash leg not synced to -$1,560.00: amt=%d qty=%d base=%d", syncedCashAmt, syncedCashQty, syncedCashBase)
	}
	// Follow-up metadata-only edit (QuantityScaled == nil) leaves both legs' amounts/quantities untouched!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: noFee.ToTx.ID, BudgetID: bud.ID, AccountID: ibkr.ID, PositionID: vwraPos.ID,
		Date: "2026-12-06", TransferPositionID: ibkrUSDPosID, Memo: "Metadata only after qty edit", Cleared: "Reconciled",
	}); err != nil {
		t.Fatalf("(f) metadata-only edit after qty edit failed: %v", err)
	}
	var secQtyInt2, secPxInt2 string
	var secQtyScale2, secPxScale2 int
	if err := v.db.QueryRow(`SELECT quantity_int, quantity_scale, unit_price_int, unit_price_scale FROM transactions WHERE id = ?`, noFee.ToTx.ID).Scan(&secQtyInt2, &secQtyScale2, &secPxInt2, &secPxScale2); err != nil {
		t.Fatal(err)
	}
	secQty = MustDecimalFromDB(secQtyInt2, secQtyScale2).Int64AtScale(secQtyScale2)
	secPx = MustDecimalFromDB(secPxInt2, secPxScale2).Int64AtScale(6)
	if secQty != 12_000_000 || secPx != 130_000_000 {
		t.Fatalf("(f) metadata-only edit altered qty/price: qty=%d px=%d", secQty, secPx)
	}
}

// TestV18HardeningGuardsAndInvariants verifies P0/P1/P2 audit fixes:
// - SaveAsset immutable kind/precision guards preserving quantity_scaled
// - SaveAsset code/quote/bounds/FK validation + Cash default asset class
// - UpsertAssetPrice upper bounds
// - Reserved "Transfer :" rejection on SaveTransaction, SaveScheduledTransaction, ExecuteImportParserRows
// - SaveScheduledTransaction position ownership + amount bounds + enterScheduledTxOnceTx PositionID
// - GetPositionBalancesByBudget uncleared identity for cleared=” rows
func TestV18HardeningGuardsAndInvariants(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "hardening.huey.db"), "hardening-pass")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	bank, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	brok, err := v.CreateAccount(bud.ID, "IBKR", "Investment", "USD", false, 0)
	if err != nil {
		t.Fatal(err)
	}

	// 1. SaveAsset validation: invalid security code, invalid cash code, bounds, missing ticker/plugin.
	for _, badCode := range []string{`<script>`, `FOO"BAR`, `FOO'BAR`, "FOO`BAR", strings.Repeat("A", 33)} {
		if _, err := v.SaveAsset(SaveAssetRequest{
			BudgetID: bud.ID, Code: badCode, Name: "Bad", Kind: AssetKindSecurity, QuoteCurrency: "USD", Precision: 4,
		}); err == nil {
			t.Fatalf("expected error for invalid security code %q", badCode)
		}
	}
	if _, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "NOTACURRENCY", Name: "Bad Cash", Kind: AssetKindCash,
	}); err == nil {
		t.Fatal("expected error for invalid cash currency code")
	}
	if _, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "BOUNDS", Name: "Bounds", Kind: AssetKindSecurity, QuoteCurrency: "USD", Precision: 4,
		UnitPriceMicros: MaxMonetaryMilliunits + 1,
	}); err == nil {
		t.Fatal("expected error for UnitPriceMicros > MaxMonetaryMilliunits")
	}
	if _, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "NOTICK", Name: "No Ticker", Kind: AssetKindSecurity, QuoteCurrency: "USD", Precision: 4,
		ValuationMode: ValuationLiveTicker, Ticker: "",
	}); err == nil {
		t.Fatal("expected error for live_ticker without ticker")
	}
	if _, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "NOPLUG", Name: "No Plugin", Kind: AssetKindSecurity, QuoteCurrency: "USD", Precision: 4,
		ValuationMode: ValuationPricePlugin, PricePluginID: "nonexistent-fetcher-id",
	}); err == nil {
		t.Fatal("expected error for price_plugin with missing price_fetchers row")
	}

	// Cash asset created via SaveAsset with empty AssetClassID defaults to Cash class & seeds FX rate.
	jpyAsset, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "JPY", Name: "Japanese Yen", Kind: AssetKindCash,
	})
	if err != nil {
		t.Fatalf("SaveAsset JPY failed: %v", err)
	}
	if jpyAsset.AssetClassID == "" {
		t.Fatal("expected new cash asset JPY to default to Cash asset class")
	}
	if jpyAsset.Precision != 0 {
		t.Fatalf("expected JPY precision 0, got %d", jpyAsset.Precision)
	}

	// 2. SaveAsset immutable kind & precision guards.
	etf, err := v.SaveAsset(SaveAssetRequest{
		BudgetID: bud.ID, Code: "VTI", Name: "Vanguard Total Stock", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 4, UnitPriceMicros: 250_000_000,
	})
	if err != nil {
		t.Fatalf("SaveAsset VTI failed: %v", err)
	}
	// Before any position/tx exists, precision change is allowed.
	etf, err = v.SaveAsset(SaveAssetRequest{
		ID: etf.ID, BudgetID: bud.ID, Code: "VTI", Name: "Vanguard Total Stock", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 6, UnitPriceMicros: 250_000_000,
	})
	if err != nil || etf.Precision != 6 {
		t.Fatalf("expected precision update before tx to succeed, got err=%v prec=%d", err, etf.Precision)
	}
	// Create a position with opening balance (creates 1 transaction with quantity_scaled = 10_000_000).
	inAllocTrue := true
	vtiPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: brok.ID, AssetID: etf.ID,
		OnBudget: false, InAllocation: &inAllocTrue, OpeningQtyScaled: 10_000_000, OpeningDate: "2026-12-01",
	})
	if err != nil {
		t.Fatalf("CreatePosition VTI failed: %v", err)
	}
	// Attempting to change kind while position exists MUST fail.
	if _, err := v.SaveAsset(SaveAssetRequest{
		ID: etf.ID, BudgetID: bud.ID, Code: "VTI", Name: "Vanguard Total Stock", Kind: AssetKindCash,
		QuoteCurrency: "USD", Precision: 6,
	}); err == nil {
		t.Fatal("expected SaveAsset to reject kind mutation while position exists")
	}
	// Attempting to change precision while transaction exists MUST fail and preserve quantity_scaled.
	if _, err := v.SaveAsset(SaveAssetRequest{
		ID: etf.ID, BudgetID: bud.ID, Code: "VTI", Name: "Vanguard Total Stock", Kind: AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 2, UnitPriceMicros: 250_000_000,
	}); err == nil {
		t.Fatal("expected SaveAsset to reject precision mutation while transactions exist")
	}
	qtyAfter := sumPositionQtyTx(v.db, bud.ID, vtiPos.ID, 6).Int64AtScale(6)
	if qtyAfter != 10_000_000 {
		t.Fatalf("expected quantity preserved at 10_000_000, got %d", qtyAfter)
	}

	// 3. UpsertAssetPrice upper bounds.
	if err := v.UpsertAssetPrice(bud.ID, etf.ID, "2026-12-06", MaxMonetaryMilliunits+1, 0, "USD", "manual"); err == nil {
		t.Fatal("expected UpsertAssetPrice to reject priceMicros > MaxMonetaryMilliunits")
	}
	if err := v.UpsertAssetPrice(bud.ID, jpyAsset.ID, "2026-12-06", 1_000_000, 1e10, "USD", "manual"); err == nil {
		t.Fatal("expected UpsertAssetPrice to reject rate > 1e9")
	}

	// 4. Reserved "Transfer :" rejection on SaveTransaction, SaveScheduledTransaction, and ExecuteImportParserRows.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-06", Amount: -10_000,
		PayeeName: "Transfer : Fake Account", Memo: "spoof",
	}); err == nil {
		t.Fatal("expected SaveTransaction to reject reserved Transfer : payee on non-transfer path")
	}
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-10", Frequency: "Monthly",
		Amount: -10_000, PayeeName: "Transfer : Fake Account",
	}); err == nil {
		t.Fatal("expected SaveScheduledTransaction to reject reserved Transfer : payee")
	}
	spoofParser, err := v.SaveImportParser(
		bud.ID, "", "Spoof Transfer", "", bank.ID, "csv",
		`def parse(doc):
    return [{"date": "2026-12-06", "payee": "Transfer : Nonexistent Account", "amount": -5.00}]`,
	)
	if err != nil {
		t.Fatalf("SaveImportParser spoof failed: %v", err)
	}
	if _, err := v.ExecuteImportParser(bud.ID, spoofParser.ID, bank.ID, "stmt.csv", "a,b\n1,2\n", true); err == nil {
		t.Fatal("expected ExecuteImportParser to reject reserved Transfer : payee with no matching account")
	}

	// 5. SaveScheduledTransaction position ownership + amount bounds + enterScheduledTxOnceTx PositionID.
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, PositionID: vtiPos.ID, // belongs to brok, not bank!
		Date: "2026-12-10", Frequency: "Monthly", Amount: -10_000, PayeeName: "Rent",
	}); err == nil {
		t.Fatal("expected SaveScheduledTransaction to reject cross-account PositionID")
	}
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, PositionID: "missing-pos",
		Date: "2026-12-10", Frequency: "Monthly", Amount: -10_000, PayeeName: "Rent",
	}); err == nil {
		t.Fatal("expected SaveScheduledTransaction to reject missing PositionID")
	}
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-10", Frequency: "Monthly",
		Amount: MaxMonetaryMilliunits + 1, PayeeName: "Rent",
	}); err == nil {
		t.Fatal("expected SaveScheduledTransaction to reject out-of-bounds Amount")
	}
	st, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-10", Frequency: "Once",
		Amount: -25_000, PayeeName: "Utility",
	})
	if err != nil {
		t.Fatalf("SaveScheduledTransaction valid failed: %v", err)
	}
	posted, err := v.EnterScheduledTransactionNow(bud.ID, st.ID)
	if err != nil {
		t.Fatalf("EnterScheduledTransactionNow failed: %v", err)
	}
	if posted.PositionID == "" {
		t.Fatal("expected EnterScheduledTransactionNow to populate PositionID on returned Transaction")
	}

	// 6. Uncleared balance identity when cleared == '' (empty string row counted in uncleared_qty_scaled).
	if _, err := v.db.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date,
			amount_int, amount_scale, quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
		) VALUES ('tx-empty-cleared', ?, ?, ?, '2026-12-06', '-500', 2, '-500', 2, '1000000', 6, '-500', 2, '', '', 'empty cleared', '', '', '', '', '', '1', 0, '1', 0, '', '')
	`, bud.ID, bank.ID, posted.PositionID); err != nil {
		t.Fatal(err)
	}
	positions, err := v.GetPositions(bud.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range positions {
		if p.ID == posted.PositionID {
			if p.ClearedQuantityScaled+p.UnclearedQuantityScaled != p.QuantityScaled {
				t.Fatalf("position balance identity broken for empty cleared row: cleared=%d + uncleared=%d != total=%d",
					p.ClearedQuantityScaled, p.UnclearedQuantityScaled, p.QuantityScaled)
			}
		}
	}

	// 7. Account-level split transfer (TransferAccountID set, TransferPositionID empty) binds parent to real transfer payee,
	//    and non-transfer sub-tx with reserved "Transfer : Spoof" payee is rejected.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-06", Amount: -10_000,
		PayeeName: "Split Parent", CategoryID: CatSplit,
		SubTransactions: []SubTransaction{
			{Amount: -5_000, PayeeName: "Transfer : Spoof", Memo: "spoof sub"},
			{Amount: -5_000, PayeeName: "Coffee", Memo: "real sub"},
		},
	}); err == nil {
		t.Fatal("expected SaveTransaction to reject non-transfer sub-tx with reserved Transfer : payee")
	}
	splitTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-06", Amount: -20_000,
		PayeeName: "Transfer : Spoofed Name", CategoryID: CatSplit,
		SubTransactions: []SubTransaction{
			{Amount: -15_000, TransferAccountID: brok.ID, Memo: "fund brokerage"},
			{Amount: -5_000, PayeeName: "Wire Fee", Memo: "fee"},
		},
	})
	if err != nil {
		t.Fatalf("account-level split transfer failed: %v", err)
	}
	var boundTgtAcc, boundTgtPos string
	if err := v.db.QueryRow(`SELECT target_account_id, target_position_id FROM payees WHERE id = ?`, splitTx.PayeeID).Scan(&boundTgtAcc, &boundTgtPos); err != nil {
		t.Fatalf("query bound split transfer payee: %v", err)
	}
	if boundTgtAcc != brok.ID || boundTgtPos == "" {
		t.Fatalf("expected split parent payee to bind to real transfer payee (acc=%s pos!=empty), got acc=%q pos=%q", brok.ID, boundTgtAcc, boundTgtPos)
	}

	// 8. Existing scheduled transfer payee remains editable in SaveScheduledTransaction while unknown Transfer : is rejected.
	var realTransferPayeeName string
	if err := v.db.QueryRow(`SELECT name FROM payees WHERE id = ?`, splitTx.PayeeID).Scan(&realTransferPayeeName); err != nil {
		t.Fatal(err)
	}
	schedXfer, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-15", Frequency: "Monthly",
		Amount: -50_000, PayeeName: realTransferPayeeName, Memo: "recurring funding",
	})
	if err != nil {
		t.Fatalf("expected SaveScheduledTransaction to accept existing real transfer payee %q, got: %v", realTransferPayeeName, err)
	}
	if _, err := v.SaveScheduledTransaction(SaveScheduledTransactionRequest{
		ID: schedXfer.ID, BudgetID: bud.ID, AccountID: bank.ID, Date: "2026-12-16", Frequency: "Monthly",
		Amount: -60_000, PayeeName: realTransferPayeeName, Memo: "edited recurring funding",
	}); err != nil {
		t.Fatalf("expected editing existing scheduled transfer to succeed, got: %v", err)
	}

	// 9. is:needscategory excludes standalone on_budget security unit rows while matching uncategorized on_budget cash rows.
	onBudSecPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, AssetID: etf.ID,
		OnBudget: true, InAllocation: &inAllocTrue,
	})
	if err != nil {
		t.Fatalf("CreatePosition on-budget security failed: %v", err)
	}
	secQty := int64(2_000_000)
	onBudSecTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, PositionID: onBudSecPos.ID,
		Date: "2026-12-06", QuantityScaled: &secQty, UnitPriceMicros: 250_000_000,
		PayeeName: "Dividend Reinvest", Memo: "standalone security units", Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction on-budget security failed: %v", err)
	}
	uncatCashTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: bank.ID, PositionID: posted.PositionID,
		Date: "2026-12-06", Amount: -12_000, PayeeName: "Corner Store", Memo: "needs cat", Cleared: "Cleared",
	})
	if err != nil {
		t.Fatalf("SaveTransaction uncategorized cash failed: %v", err)
	}
	ncRes, err := v.ListTransactionsFiltered(TransactionFilterRequest{
		BudgetID: bud.ID, AccountID: bank.ID, Search: "is:needscategory",
	})
	if err != nil {
		t.Fatalf("ListTransactionsFiltered is:needscategory failed: %v", err)
	}
	foundSec, foundCash := false, false
	for _, tx := range ncRes.Transactions {
		if tx.ID == onBudSecTx.ID {
			foundSec = true
		}
		if tx.ID == uncatCashTx.ID {
			foundCash = true
		}
	}
	if foundSec {
		t.Fatalf("is:needscategory must exclude standalone on_budget security unit row %s", onBudSecTx.ID)
	}
	if !foundCash {
		t.Fatalf("is:needscategory must include uncategorized on_budget cash row %s", uncatCashTx.ID)
	}
}
