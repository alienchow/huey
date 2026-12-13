package vault

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestLiveFXRefreshRateDirectionFallbackAndOfflineCache(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "fx-live.huey.db"), "fx-live-pass")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Live FX", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.CreateAccount(b.ID, "Zurich", "Checking", "CHF", true, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := v.CreateAccount(b.ID, "Singapore", "Checking", "SGD", true, 0); err != nil {
		t.Fatal(err)
	}

	// 1. Primary provider succeeds (open.er-api.com format):
	//    1 USD = 0.80 CHF -> rate_to_base(CHF) = 1 / 0.80 = 1.25
	//    1 USD = 1.25 SGD -> rate_to_base(SGD) = 1 / 1.25 = 0.80
	//    Invalid rates (0, -2) must be safely ignored.
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"result": "success",
			"base_code": "USD",
			"rates": {"USD": 1, "CHF": 0.80, "SGD": 1.25, "EUR": 0.90, "BAD": 0, "NEG": -2.5}
		}`))
	}))
	defer primary.Close()

	rates, err := v.RefreshLiveFXRatesWith(context.Background(), primary.Client(), []FXProvider{
		{Name: "primary", URLTemplate: primary.URL + "/latest/%s"},
	})
	if err != nil {
		t.Fatalf("RefreshLiveFXRatesWith primary failed: %v", err)
	}
	rateMap := make(map[string]float64)
	for _, r := range rates {
		rateMap[r.CurrencyCode] = r.RateToBase
	}
	if math.Abs(rateMap["USD"]-1.0) > 1e-6 {
		t.Fatalf("USD rate = %v, want 1.0", rateMap["USD"])
	}
	if math.Abs(rateMap["CHF"]-1.25) > 1e-6 {
		t.Fatalf("CHF rate = %v, want 1.25 (1 / 0.80)", rateMap["CHF"])
	}
	if math.Abs(rateMap["SGD"]-0.80) > 1e-6 {
		t.Fatalf("SGD rate = %v, want 0.80 (1 / 1.25)", rateMap["SGD"])
	}
	if _, exists := rateMap["BAD"]; exists {
		t.Fatal("invalid 0 rate 'BAD' should not have been stored")
	}
	if _, exists := rateMap["NEG"]; exists {
		t.Fatal("invalid negative rate 'NEG' should not have been stored")
	}

	// 2. Primary returns 503 -> seamless failover to secondary (frankfurter.app format).
	failingPrimary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failingPrimary.Close()

	secondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"amount": 1.0,
			"base": "USD",
			"date": "2026-11-30",
			"rates": {"CHF": 0.90, "SGD": 1.333333}
		}`))
	}))
	defer secondary.Close()

	rates2, err := v.RefreshLiveFXRatesWith(context.Background(), secondary.Client(), []FXProvider{
		{Name: "failing", URLTemplate: failingPrimary.URL + "/%s"},
		{Name: "frankfurter", URLTemplate: secondary.URL + "/latest?from=%s"},
	})
	if err != nil {
		t.Fatalf("failover to secondary failed: %v", err)
	}
	rateMap2 := make(map[string]float64)
	for _, r := range rates2 {
		rateMap2[r.CurrencyCode] = r.RateToBase
	}
	wantCHF := roundRate(1.0 / 0.90)
	if math.Abs(rateMap2["CHF"]-wantCHF) > 1e-6 {
		t.Fatalf("secondary CHF rate = %v, want %v", rateMap2["CHF"], wantCHF)
	}

	// 3. Offline / wrong-base failure -> returns error AND preserves cached fx_rates untouched!
	wrongBase := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"base": "EUR", "rates": {"CHF": 0.95}}`))
	}))
	defer wrongBase.Close()

	if _, err := v.RefreshLiveFXRatesWith(context.Background(), wrongBase.Client(), []FXProvider{
		{Name: "down", URLTemplate: failingPrimary.URL + "/%s"},
		{Name: "wrongBase", URLTemplate: wrongBase.URL + "/%s"},
	}); err == nil {
		t.Fatal("expected error when all FX providers fail or mismatch base currency")
	}

	cached, err := v.ListFXRates()
	if err != nil {
		t.Fatal(err)
	}
	cachedMap := make(map[string]float64)
	for _, r := range cached {
		cachedMap[r.CurrencyCode] = r.RateToBase
	}
	if math.Abs(cachedMap["CHF"]-wantCHF) > 1e-6 {
		t.Fatalf("offline failure corrupted cached CHF rate: got %v, want %v", cachedMap["CHF"], wantCHF)
	}
}

func TestGetReportAllTimeAndNetWorthTrends(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "alltime.huey.db"), "alltime-pass")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Long History", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("CHF", 1.20); err != nil {
		t.Fatal(err)
	}
	usdChk, err := v.CreateAccount(b.ID, "US Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	chfChk, err := v.CreateAccount(b.ID, "Swiss Checking", "Checking", "CHF", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := v.CreateAccount(b.ID, "Index ETF", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Living")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(b.ID, mc.ID, "General")
	if err != nil {
		t.Fatal(err)
	}

	// Transactions spanning 2016-03 through 2026-11 (129 months!)
	for _, req := range []SaveTransactionRequest{
		// 2016-03: +1000 USD on-budget, +5000 USD tracking -> NW = 6000 USD
		{BudgetID: b.ID, AccountID: usdChk.ID, Date: "2016-03-15", Amount: 1000_000, PayeeName: "Start", CategoryID: CatImmediateIncome},
		{BudgetID: b.ID, AccountID: inv.ID, Date: "2016-03-20", Amount: 5000_000, PayeeName: "Broker"},
		// 2020-06: +1000 CHF (= +1200 USD) on-budget, -200 USD expense -> OnBudget = 2000, Tracking = 5000, NW = 7000
		{BudgetID: b.ID, AccountID: chfChk.ID, Date: "2020-06-10", Amount: 1000_000, PayeeName: "Bonus", CategoryID: CatImmediateIncome},
		{BudgetID: b.ID, AccountID: usdChk.ID, Date: "2020-06-12", Amount: -200_000, PayeeName: "Shop", CategoryID: cat.ID},
		// 2026-11: +3000 USD tracking gain -> OnBudget = 2000, Tracking = 8000, NW = 10000
		{BudgetID: b.ID, AccountID: inv.ID, Date: "2026-11-20", Amount: 3000_000, PayeeName: "Market Gain"},
	} {
		if _, err := v.SaveTransaction(req); err != nil {
			t.Fatal(err)
		}
	}

	// 1. "all" covers full 2016-03 -> 2026-11 range (never truncated to 24M!)
	allRep, err := v.GetReport(b.ID, "all", "")
	if err != nil {
		t.Fatalf("GetReport(all) failed: %v", err)
	}
	if allRep.StartMonth != "2016-03" || allRep.EndMonth != "2026-11" {
		t.Fatalf("All Time range = %s..%s, want 2016-03..2026-11", allRep.StartMonth, allRep.EndMonth)
	}
	if len(allRep.MonthlyTrends) != 129 || len(allRep.NetWorthTrends) != 129 {
		t.Fatalf("trend lengths = (%d, %d), want (129, 129)", len(allRep.MonthlyTrends), len(allRep.NetWorthTrends))
	}
	nwByMonth := make(map[string]NetWorthPoint, len(allRep.NetWorthTrends))
	for _, pt := range allRep.NetWorthTrends {
		nwByMonth[pt.Month] = pt
	}
	if p := nwByMonth["2016-03"]; p.OnBudget != 1000_000 || p.Tracking != 5000_000 || p.NetWorth != 6000_000 {
		t.Fatalf("2016-03 NW = %+v, want (1000, 5000, 6000)", p)
	}
	if p := nwByMonth["2020-06"]; p.OnBudget != 2000_000 || p.Tracking != 5000_000 || p.NetWorth != 7000_000 {
		t.Fatalf("2020-06 NW = %+v, want (2000, 5000, 7000)", p)
	}
	lastPt := allRep.NetWorthTrends[len(allRep.NetWorthTrends)-1]
	if lastPt.OnBudget != 2000_000 || lastPt.Tracking != 8000_000 || lastPt.NetWorth != 10000_000 || lastPt.NetWorth != allRep.NetWorth {
		t.Fatalf("2026-11 NW = %+v (rep.NetWorth=%d), want 10000000", lastPt, allRep.NetWorth)
	}

	// 2. Windowed range (2024-01..2026-11) properly seeds pre-2024 balances into cumulative NetWorthTrends!
	winRep, err := v.GetReport(b.ID, "2024-01", "2026-11")
	if err != nil {
		t.Fatalf("GetReport(2024-01..2026-11) failed: %v", err)
	}
	if len(winRep.NetWorthTrends) != 35 {
		t.Fatalf("windowed NetWorthTrends len = %d, want 35", len(winRep.NetWorthTrends))
	}
	firstWin := winRep.NetWorthTrends[0]
	if firstWin.Month != "2024-01" || firstWin.OnBudget != 2000_000 || firstWin.Tracking != 5000_000 || firstWin.NetWorth != 7000_000 {
		t.Fatalf("windowed start NW = %+v, want pre-2024 seeded (2000, 5000, 7000)", firstWin)
	}
	lastWin := winRep.NetWorthTrends[len(winRep.NetWorthTrends)-1]
	if lastWin.NetWorth != 10000_000 {
		t.Fatalf("windowed end NW = %+v, want 10000000", lastWin)
	}
}

func TestM7FrozenHistoricalFXDoesNotShiftBudgets(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "frozen-fx.huey.db"), "frozen-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("SGD Base", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.35); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("CHF", 1.50); err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(b.ID, "US Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	chfAcc, err := v.CreateAccount(b.ID, "Swiss Checking", "Checking", "CHF", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Living")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(b.ID, mc.ID, "Travel")
	if err != nil {
		t.Fatal(err)
	}

	// Historical transactions stamped at USD=1.35 and CHF=1.50
	incTx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-01",
		Amount: 2000_000, PayeeName: "US Client", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: chfAcc.ID, Date: "2026-10-10",
		Amount: -400_000, PayeeName: "SBB", CategoryID: cat.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if err := v.SetCategoryBudget(b.ID, "2026-10", cat.ID, 600_000); err != nil {
		t.Fatal(err)
	}

	before, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	// Income = 2000 * 1.35 = 2700 SGD; Activity = -400 * 1.50 = -600 SGD; Avail = 0; TBB = 2100 SGD
	if before.IncomeThisMonth != 2700_000 || before.TotalActivity != -600_000 || before.ToBeBudgeted != 2100_000 || before.OnBudgetCash != 2100_000 {
		t.Fatalf("unexpected pre-refresh snapshot: %+v", before)
	}

	// Simulate dramatic live FX swing: USD drops to 1.20 (1 SGD = 1/1.20 USD), CHF jumps to 1.70 (1 SGD = 1/1.70 CHF)
	fxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":"success","base_code":"SGD","rates":{"SGD":1,"USD":0.83333333,"CHF":0.58823529}}`))
	}))
	defer fxSrv.Close()

	if _, err := v.RefreshLiveFXRatesWith(context.Background(), fxSrv.Client(), []FXProvider{
		{Name: "mock", URLTemplate: fxSrv.URL + "/latest/%s"},
	}); err != nil {
		t.Fatalf("live FX refresh failed: %v", err)
	}

	after, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	// Historical budget numbers MUST be 100% frozen!
	if after.IncomeThisMonth != before.IncomeThisMonth ||
		after.TotalActivity != before.TotalActivity ||
		after.TotalBudgeted != before.TotalBudgeted ||
		after.TotalAvailable != before.TotalAvailable ||
		after.ToBeBudgeted != before.ToBeBudgeted {
		t.Fatalf("live FX shifted historical budget! before=%+v after=%+v", before, after)
	}
	// Current Net Worth / OnBudgetCash MUST update to live valuation: 2000*1.20 - 400*1.70 = 2400 - 680 = 1720 SGD!
	if after.OnBudgetCash != 1720_000 || after.NetWorth != 1720_000 {
		t.Fatalf("live Net Worth did not reflect updated FX: OnBudgetCash=%d NetWorth=%d, want 1720000", after.OnBudgetCash, after.NetWorth)
	}

	// Editing memo on the historical USD tx must PRESERVE its frozen fx_rate (1.35), NOT overwrite with 1.20!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		ID: incTx.ID, BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-01",
		Amount: 2000_000, PayeeName: "US Client", CategoryID: CatImmediateIncome, Memo: "Fixed typo", Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	afterEdit, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if afterEdit.IncomeThisMonth != 2700_000 || afterEdit.ToBeBudgeted != 2100_000 {
		t.Fatalf("editing historical tx overwrote frozen fx_rate: Income=%d TBB=%d", afterEdit.IncomeThisMonth, afterEdit.ToBeBudgeted)
	}
}

func TestM7ZeroRoundingAndNoNegativeZeroOverspent(t *testing.T) {
	// Unit checks on SnapCents & NormalizeZero
	if got := NormalizeZero(-4); got != 0 {
		t.Fatalf("NormalizeZero(-4) = %d, want 0", got)
	}
	if got := NormalizeZero(-1); got != 0 {
		t.Fatalf("NormalizeZero(-1) = %d, want 0", got)
	}
	if got := SnapCents(218_189); got != 218_190 {
		t.Fatalf("SnapCents(218189) = %d, want 218190", got)
	}
	if got := SnapCents(-4); got != 0 {
		t.Fatalf("SnapCents(-4) = %d, want 0", got)
	}

	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "zero-dust.huey.db"), "dust-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("SGD Dust", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.351351); err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(b.ID, "USD Card", "CreditCard", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	sgdAcc, err := v.CreateAccount(b.ID, "SGD Chk", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Bills")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(b.ID, mc.ID, "Cloud Hosting")
	if err != nil {
		t.Fatal(err)
	}

	// Budgeted 218.19 SGD, USD outflow -161.46 USD @ 1.351351 = -218.18913... -> snaps to exact -218.19 SGD!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: sgdAcc.ID, Date: "2026-10-01",
		Amount: 1000_000, PayeeName: "Salary", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if err := v.SetCategoryBudget(b.ID, "2026-10", cat.ID, 218_190); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-15",
		Amount: -161_460, PayeeName: "AWS", CategoryID: cat.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}

	m1, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	row := m1.Groups[0].Categories[0]
	if row.Budgeted != 218_190 || row.Activity != -218_190 || row.Available != 0 {
		t.Fatalf("expected exact 218.19 / -218.19 / 0.00, got %+v", row)
	}

	// Even if a caller submits sub-cent milliunit noise (-218192 = -218.192), exact integer minor-unit
	// storage snaps it to -21819 cents (-218.19) so Available is exact 0 and NEVER overspends!
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: sgdAcc.ID, Date: "2026-10-16",
		Amount: -2, PayeeName: "Sub-cent dust", CategoryID: cat.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	m1Dust, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if m1Dust.Groups[0].Categories[0].Available != 0 {
		t.Fatalf("sub-cent dust (-2 milliunits) was not snapped to 0 minor units: got %d", m1Dust.Groups[0].Categories[0].Available)
	}
	m2Dust, err := v.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if m2Dust.OverspentLastMon != 0 {
		t.Fatalf("sub-cent dust triggered OverspentLastMon = %d, want 0", m2Dust.OverspentLastMon)
	}
}

func TestM7SchemaMigrationBackfillsFrozenFXRate(t *testing.T) {
	t.Skip("Schema v3->v4 legacy column migration superseded by Schema v20; covered by TestSchemaV18ToV19ToV20MigrationAndRekeyAndQueryPlans")
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "v3-legacy.huey.db")
	v, err := Create(vp, "mig-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.CreateBudget("Migrate", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.33); err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(b.ID, "USD Chk", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-05",
		Amount: 1000_000, PayeeName: "Legacy Income", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a pre-v4 vault by dropping the fx_rate column, then reopening via Open().
	if _, err := v.DB().Exec(`ALTER TABLE transactions DROP COLUMN fx_rate`); err != nil {
		t.Fatalf("DROP COLUMN fx_rate: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	v2, err := Open(vp, "mig-pass-2026")
	if err != nil {
		t.Fatalf("Open (v3->v4 migration) failed: %v", err)
	}
	defer v2.Close()

	var backfilled float64
	if err := v2.DB().QueryRow(`SELECT fx_rate FROM transactions WHERE id = ?`, tx.ID).Scan(&backfilled); err != nil {
		t.Fatalf("read backfilled fx_rate: %v", err)
	}
	if math.Abs(backfilled-1.33) > 1e-6 {
		t.Fatalf("backfilled fx_rate = %v, want 1.33", backfilled)
	}
}

func TestM7PlusMinusOneCentSteppingNoFlopping(t *testing.T) {
	t.Skip("Schema v4->v5 legacy column migration superseded by Schema v20; covered by TestSchemaV18ToV19ToV20MigrationAndRekeyAndQueryPlans")
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "flopping-regression.huey.db")
	v, err := Create(vp, "cent-snap-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.CreateBudget("CentSnap", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(b.ID, "Checking", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Bills")
	if err != nil {
		t.Fatal(err)
	}
	catRent, err := v.CreateCategory(b.ID, mc.ID, "Rent")
	if err != nil {
		t.Fatal(err)
	}
	catSavings, err := v.CreateCategory(b.ID, mc.ID, "QY Savings")
	if err != nil {
		t.Fatal(err)
	}
	catLuxury, err := v.CreateCategory(b.ID, mc.ID, "Shared Luxury")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-01",
		Amount: 10000_000, PayeeName: "Salary", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}

	// Inject the exact pre-M7 non-cent milliunit residues observed in huey-finance2.huey.db:
	//   Rent:       6432.685 carry - 6432.690 = -0.005 (-5 milliunits -> flopped -0.01 <-> +0.01)
	//   QY Savings: 1212.345 carry - 1212.350 = -0.005 (-5 milliunits -> flopped -0.01 <-> +0.01)
	//   Luxury:      606.784 carry -  606.790 = -0.006 (-6 milliunits -> showed -0.01)
	for _, row := range []struct {
		month, catID string
		budgeted     int64
	}{
		{"2026-10", catRent.ID, 6432_685},
		{"2026-11", catRent.ID, -6432_690},
		{"2026-10", catSavings.ID, 1212_345},
		{"2026-11", catSavings.ID, -1212_350},
		{"2026-10", catLuxury.ID, 606_784},
		{"2026-11", catLuxury.ID, -606_790},
	} {
		if _, err := v.DB().Exec(`
			INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, overspending_handling)
			VALUES (?, ?, ?, ?, '')
		`, b.ID, row.month, row.catID, row.budgeted); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.DB().Exec(`UPDATE _huey_meta SET value = '4' WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening via Open() must run Schema v5 healing and eliminate all non-cent monthly_budgets rows.
	v2, err := Open(vp, "cent-snap-pass-2026")
	if err != nil {
		t.Fatalf("Open (v4->v5 migration) failed: %v", err)
	}
	defer v2.Close()

	var nonCent int
	if err := v2.DB().QueryRow(`SELECT COUNT(*) FROM monthly_budgets WHERE (budgeted % 10) != 0`).Scan(&nonCent); err != nil {
		t.Fatal(err)
	}
	if nonCent != 0 {
		t.Fatalf("v5 migration left %d non-cent monthly_budgets rows, want 0", nonCent)
	}
	var schemaVer string
	if err := v2.DB().QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&schemaVer); err != nil {
		t.Fatal(err)
	}
	if schemaVer != SchemaVersion {
		t.Fatalf("schema_version = %q, want %q", schemaVer, SchemaVersion)
	}

	// Helper to assert every single budget figure is an exact integer cent (multiple of 10 milliunits).
	assertAllCents := func(mv *BudgetMonthView) map[string]CategoryBudgetRow {
		t.Helper()
		checks := map[string]int64{
			"ToBeBudgeted":     mv.ToBeBudgeted,
			"IncomeThisMonth":  mv.IncomeThisMonth,
			"TotalBudgeted":    mv.TotalBudgeted,
			"TotalActivity":    mv.TotalActivity,
			"TotalAvailable":   mv.TotalAvailable,
			"OverspentLastMon": mv.OverspentLastMon,
			"OnBudgetCash":     mv.OnBudgetCash,
			"NetWorth":         mv.NetWorth,
		}
		for name, val := range checks {
			if val%10 != 0 {
				t.Fatalf("%s = %d is not an exact cent multiple of 10", name, val)
			}
		}
		byID := make(map[string]CategoryBudgetRow)
		for _, g := range mv.Groups {
			if g.Budgeted%10 != 0 || g.Activity%10 != 0 || g.Available%10 != 0 {
				t.Fatalf("group %q has sub-cent values: bud=%d act=%d avail=%d", g.Name, g.Budgeted, g.Activity, g.Available)
			}
			for _, c := range g.Categories {
				if c.Budgeted%10 != 0 || c.Activity%10 != 0 || c.Available%10 != 0 {
					t.Fatalf("category %q has sub-cent values: bud=%d act=%d avail=%d", c.Name, c.Budgeted, c.Activity, c.Available)
				}
				byID[c.CategoryID] = c
			}
		}
		if got := mv.ToBeBudgeted + mv.TotalAvailable; got != mv.OnBudgetCash {
			t.Fatalf("accounting identity broken: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
				mv.ToBeBudgeted, mv.TotalAvailable, got, mv.OnBudgetCash)
		}
		return byID
	}

	mvNov, err := v2.GetBudgetMonth(b.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	byID := assertAllCents(mvNov)

	// Rent was 6432.685 -> SnapCents(6432685) = 6432680 (round half to even); -6432690 => Available = -10 (-0.01).
	if byID[catRent.ID].Available != -10 {
		t.Fatalf("Rent initial Available = %d, want -10 (-0.01)", byID[catRent.ID].Available)
	}

	// Exact ±0.01 stepping around 0.00: -0.01 -> 0.00 -> +0.01 -> 0.00 -> -0.01 (NO flopping!).
	steps := []struct {
		budgeted  int64
		wantAvail int64
	}{
		{-6432_680, 0},   // +0.01 -> lands on exact 0.00!
		{-6432_670, 10},  // +0.01 -> exact +0.01
		{-6432_680, 0},   // -0.01 -> back to exact 0.00!
		{-6432_690, -10}, // -0.01 -> exact -0.01
		{-6432_680, 0},   // +0.01 -> exact 0.00 again
	}
	for i, st := range steps {
		if err := v2.SetCategoryBudget(b.ID, "2026-11", catRent.ID, st.budgeted); err != nil {
			t.Fatalf("step %d SetCategoryBudget: %v", i, err)
		}
		mv, err := v2.GetBudgetMonth(b.ID, "2026-11")
		if err != nil {
			t.Fatalf("step %d GetBudgetMonth: %v", i, err)
		}
		cats := assertAllCents(mv)
		if cats[catRent.ID].Available != st.wantAvail {
			t.Fatalf("step %d (budgeted=%d): Rent Available = %d, want %d",
				i, st.budgeted, cats[catRent.ID].Available, st.wantAvail)
		}
	}

	// SetCategoryBudget must also snap any sub-cent input on write (e.g., 12_345 -> 12_340).
	if err := v2.SetCategoryBudget(b.ID, "2026-12", catLuxury.ID, 12_345); err != nil {
		t.Fatal(err)
	}
	var stored int64
	var storedMinor int64
	var storedDP int
	if err := v2.DB().QueryRow(`
		SELECT budgeted, budgeted_minor, decimal_places FROM monthly_budgets WHERE budget_id = ? AND month = '2026-12' AND category_id = ?
	`, b.ID, catLuxury.ID).Scan(&stored, &storedMinor, &storedDP); err != nil {
		t.Fatal(err)
	}
	if stored != 12_340 || storedMinor != 1234 || storedDP != 2 {
		t.Fatalf("SetCategoryBudget(12345) stored (milli=%d, minor=%d, dp=%d), want (12340, 1234, 2)", stored, storedMinor, storedDP)
	}
}

func TestM7ExactIntegerMinorUnitsAndDecimalPlaces(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "minor-units.huey.db")
	v, err := Create(vp, "minor-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Global", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.3513); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("JPY", 0.0085); err != nil {
		t.Fatal(err)
	}
	sgdAcc, err := v.CreateAccount(b.ID, "DBS SGD", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(b.ID, "Chase USD", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	jpyAcc, err := v.CreateAccount(b.ID, "Suica JPY", "Cash", "JPY", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Living")
	if err != nil {
		t.Fatal(err)
	}
	catFood, err := v.CreateCategory(b.ID, mc.ID, "Food")
	if err != nil {
		t.Fatal(err)
	}
	catTravel, err := v.CreateCategory(b.ID, mc.ID, "Travel")
	if err != nil {
		t.Fatal(err)
	}

	// 1. SGD $10.33 => exact integer amount_minor = 1033, decimal_places = 2, base_amount_minor = 1033, base_decimal_places = 2.
	txSGD, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: sgdAcc.ID, Date: "2026-10-01",
		Amount: 10_330, PayeeName: "Rebate", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	if txSGD.AmountMinor != 1033 || txSGD.DecimalPlaces != 2 || txSGD.BaseAmountMinor != 1033 || txSGD.BaseDecimalPlaces != 2 {
		t.Fatalf("SGD $10.33 minor fields = (%d, dp=%d, base=%d, baseDP=%d), want (1033, 2, 1033, 2)",
			txSGD.AmountMinor, txSGD.DecimalPlaces, txSGD.BaseAmountMinor, txSGD.BaseDecimalPlaces)
	}

	// 2. JPY ¥1,500 => decimal_places = 0, amount_minor = 1500; @ 0.0085 SGD/JPY => frozen base_amount_minor = 1275 (12.75 SGD, dp=2).
	txJPY, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: jpyAcc.ID, Date: "2026-10-05",
		Amount: -1_500_000, PayeeName: "Ramen", CategoryID: catFood.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	if txJPY.AmountMinor != -1500 || txJPY.DecimalPlaces != 0 || txJPY.BaseAmountMinor != -1275 || txJPY.BaseDecimalPlaces != 2 {
		t.Fatalf("JPY -¥1500 minor fields = (%d, dp=%d, base=%d, baseDP=%d), want (-1500, 0, -1275, 2)",
			txJPY.AmountMinor, txJPY.DecimalPlaces, txJPY.BaseAmountMinor, txJPY.BaseDecimalPlaces)
	}

	// 3. USD split transaction (-$100.00 = -33.33 - 33.33 - 33.34 @ 1.3513):
	//    frozen parent base_amount_minor = -13513 (-135.13 SGD); sum(sub.base_amount_minor) must equal -13513 identically!
	txSplit, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-10",
		Amount: -100_000, PayeeName: "Whole Foods", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catFood.ID, Amount: -33_330, Memo: "a"},
			{CategoryID: catFood.ID, Amount: -33_330, Memo: "b"},
			{CategoryID: catTravel.ID, Amount: -33_340, Memo: "c"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if txSplit.AmountMinor != -10000 || txSplit.DecimalPlaces != 2 || txSplit.BaseAmountMinor != -13513 || txSplit.BaseDecimalPlaces != 2 {
		t.Fatalf("USD split parent = (%d, dp=%d, base=%d, baseDP=%d), want (-10000, 2, -13513, 2)",
			txSplit.AmountMinor, txSplit.DecimalPlaces, txSplit.BaseAmountMinor, txSplit.BaseDecimalPlaces)
	}
	var sumSubNat, sumSubBase int64
	sRows, err := v.DB().Query(`SELECT amount_int, amount_scale, base_amount_int, base_amount_scale FROM sub_transactions WHERE transaction_id = ?`, txSplit.ID)
	if err != nil {
		t.Fatal(err)
	}
	for sRows.Next() {
		var aInt, bInt string
		var aScale, bScale int
		if err := sRows.Scan(&aInt, &aScale, &bInt, &bScale); err != nil {
			sRows.Close()
			t.Fatal(err)
		}
		sumSubNat += MustDecimalFromDB(aInt, aScale).Int64AtScale(txSplit.DecimalPlaces)
		sumSubBase += MustDecimalFromDB(bInt, bScale).Int64AtScale(txSplit.BaseDecimalPlaces)
	}
	sRows.Close()
	if sumSubNat != txSplit.AmountMinor || sumSubBase != txSplit.BaseAmountMinor {
		t.Fatalf("split SQL sums (nat=%d, base=%d) != parent (%d, %d)",
			sumSubNat, sumSubBase, txSplit.AmountMinor, txSplit.BaseAmountMinor)
	}

	// 4. Snapshot budget & report before a massive live FX swing; verify budget & historical report are 100% immune
	//    while Net Worth (OnBudgetCash) updates to reflect the new live FX valuation.
	mvBefore, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	repBefore, err := v.GetReport(b.ID, "2026-10", "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if mvBefore.TotalActivity != (-1275-13513)*10 {
		t.Fatalf("TotalActivity = %d, want %d", mvBefore.TotalActivity, (-1275-13513)*10)
	}

	if err := v.SetFXRate("JPY", 0.0200); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 2.0000); err != nil {
		t.Fatal(err)
	}

	mvAfter, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	repAfter, err := v.GetReport(b.ID, "2026-10", "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if mvAfter.ToBeBudgeted != mvBefore.ToBeBudgeted || mvAfter.TotalActivity != mvBefore.TotalActivity || mvAfter.TotalAvailable != mvBefore.TotalAvailable {
		t.Fatalf("live FX shifted frozen budget math: before=(TBB:%d Act:%d Avail:%d) after=(TBB:%d Act:%d Avail:%d)",
			mvBefore.ToBeBudgeted, mvBefore.TotalActivity, mvBefore.TotalAvailable,
			mvAfter.ToBeBudgeted, mvAfter.TotalActivity, mvAfter.TotalAvailable)
	}
	if repAfter.TotalIncome != repBefore.TotalIncome || repAfter.TotalExpense != repBefore.TotalExpense {
		t.Fatalf("live FX shifted historical report cash flow: before=(%d,%d) after=(%d,%d)",
			repBefore.TotalIncome, repBefore.TotalExpense, repAfter.TotalIncome, repAfter.TotalExpense)
	}
	// Live Net Worth MUST reflect live FX: +10.33 SGD - 1500*0.02 (-30.00) - 100*2.00 (-200.00) = -219.67 SGD (-219_670).
	if mvAfter.OnBudgetCash != -219_670 {
		t.Fatalf("live OnBudgetCash after FX swing = %d, want -219670", mvAfter.OnBudgetCash)
	}

	// 5. Native currency display in ListTransactions still shows native amounts & exact minor units.
	jpyList, err := v.ListTransactions(b.ID, jpyAcc.ID, "", "", 10, 0)
	if err != nil || len(jpyList.Transactions) != 1 {
		t.Fatalf("ListTransactions(JPY): len=%d err=%v", len(jpyList.Transactions), err)
	}
	gotJPY := jpyList.Transactions[0]
	if gotJPY.AccountCurrency != "JPY" || gotJPY.Amount != -1_500_000 || gotJPY.AmountMinor != -1500 || gotJPY.DecimalPlaces != 0 || gotJPY.BaseAmountMinor != -1275 || gotJPY.BaseDecimalPlaces != 2 {
		t.Fatalf("ListTransactions(JPY) mismatch: %+v", gotJPY)
	}
}

func TestM7UpdateAccountCurrencyRecomputesMinorUnits(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "update-acc-currency.huey.db")
	v, err := Create(vp, "upd-cur-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Reclass", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.35); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("JPY", 0.0085); err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Spending")
	if err != nil {
		t.Fatal(err)
	}
	catA, err := v.CreateCategory(b.ID, mc.ID, "Dining")
	if err != nil {
		t.Fatal(err)
	}
	catB, err := v.CreateCategory(b.ID, mc.ID, "Shopping")
	if err != nil {
		t.Fatal(err)
	}

	// Account 1: USD -> SGD (base currency) with income + split transaction.
	acc1, err := v.CreateAccount(b.ID, "Wallet 1", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc1.ID, Date: "2026-10-01",
		Amount: 500_000, PayeeName: "Deposit", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	split1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc1.ID, Date: "2026-10-05",
		Amount: -100_000, PayeeName: "Mall", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catA.ID, Amount: -40_000, Memo: "food"},
			{CategoryID: catB.ID, Amount: -60_000, Memo: "goods"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reclassify Account 1 from USD -> SGD: fx_rate becomes 1.0, base_amount_minor == amount_minor,
	// and TBB + TotalAvailable == OnBudgetCash holds identically!
	if err := v.UpdateAccount(b.ID, acc1.ID, "Wallet 1", "Checking", "SGD", true, false); err != nil {
		t.Fatalf("UpdateAccount USD->SGD: %v", err)
	}
	mv1, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if mv1.OnBudgetCash != 400_000 {
		t.Fatalf("after USD->SGD, OnBudgetCash = %d, want 400000", mv1.OnBudgetCash)
	}
	if got := mv1.ToBeBudgeted + mv1.TotalAvailable; got != mv1.OnBudgetCash {
		t.Fatalf("after USD->SGD, accounting identity broken: TBB(%d)+Avail(%d)=%d != OnBudgetCash(%d)",
			mv1.ToBeBudgeted, mv1.TotalAvailable, got, mv1.OnBudgetCash)
	}
	var split1BaseInt string
	var split1BaseScale int
	if err := v.DB().QueryRow(`SELECT base_amount_int, base_amount_scale FROM transactions WHERE id = ?`, split1.ID).Scan(&split1BaseInt, &split1BaseScale); err != nil {
		t.Fatal(err)
	}
	split1Base := MustDecimalFromDB(split1BaseInt, split1BaseScale).Int64AtScale(split1BaseScale)
	var subSumBase int64
	sbRows, err := v.DB().Query(`SELECT base_amount_int, base_amount_scale FROM sub_transactions WHERE transaction_id = ?`, split1.ID)
	if err != nil {
		t.Fatal(err)
	}
	for sbRows.Next() {
		var bInt string
		var bScale int
		if err := sbRows.Scan(&bInt, &bScale); err != nil {
			sbRows.Close()
			t.Fatal(err)
		}
		subSumBase += MustDecimalFromDB(bInt, bScale).Int64AtScale(bScale)
	}
	sbRows.Close()
	if split1Base != -10000 || subSumBase != -10000 {
		t.Fatalf("after USD->SGD, split base_amount_minor=(%d, sum=%d), want (-10000, -10000)", split1Base, subSumBase)
	}

	// Account 2: USD (dp=2) -> JPY (dp=0) with +1000.00 and split -100.00 (-33.33 - 66.67).
	// Must rescale amount_minor from cents to yen (dp=0) with ZERO 100x mismatch!
	acc2, err := v.CreateAccount(b.ID, "Travel Card", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc2.ID, Date: "2026-10-02",
		Amount: 1000_000, PayeeName: "Topup", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	split2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: acc2.ID, Date: "2026-10-06",
		Amount: -100_000, PayeeName: "Tokyo", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catA.ID, Amount: -33_330, Memo: "sushi"},
			{CategoryID: catB.ID, Amount: -66_670, Memo: "souvenir"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := v.UpdateAccount(b.ID, acc2.ID, "Travel Card", "Checking", "JPY", true, false); err != nil {
		t.Fatalf("UpdateAccount USD->JPY: %v", err)
	}

	// Net JPY balance is +1000 - 100 = +900 JPY (900_000 wire milliunits); @ 0.0085 SGD/JPY = 7.65 SGD (7_650 milliunits).
	accs, err := v.ListAccounts(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	var gotAcc2 *Account
	for i := range accs {
		if accs[i].ID == acc2.ID {
			gotAcc2 = &accs[i]
			break
		}
	}
	if gotAcc2 == nil {
		t.Fatal("acc2 not found in ListAccounts")
	}
	if gotAcc2.DecimalPlaces != 0 || gotAcc2.Balance != 900_000 || gotAcc2.BalanceInBase != 7_650 {
		t.Fatalf("after USD->JPY, acc2 = (dp=%d, bal=%d, balInBase=%d), want (0, 900000, 7650)",
			gotAcc2.DecimalPlaces, gotAcc2.Balance, gotAcc2.BalanceInBase)
	}

	// Verify split2 parent & sub_transactions all rescaled to dp=0 with exact parent/sub sum identity.
	var pAmtInt, pBaseInt string
	var pDP, pBaseScale int
	if err := v.DB().QueryRow(`SELECT amount_int, amount_scale, base_amount_int, base_amount_scale FROM transactions WHERE id = ?`, split2.ID).Scan(&pAmtInt, &pDP, &pBaseInt, &pBaseScale); err != nil {
		t.Fatal(err)
	}
	pMinor := MustDecimalFromDB(pAmtInt, pDP).Int64AtScale(pDP)
	pAmt := MinorToMilli(pMinor, pDP)
	pBase := MustDecimalFromDB(pBaseInt, pBaseScale).Int64AtScale(pBaseScale)
	var sMinorSum, sBaseSum int64
	sRows, err := v.DB().Query(`SELECT amount_int, amount_scale, base_amount_int, base_amount_scale FROM sub_transactions WHERE transaction_id = ?`, split2.ID)
	if err != nil {
		t.Fatal(err)
	}
	for sRows.Next() {
		var sa, sb string
		var sas, sbs int
		if err := sRows.Scan(&sa, &sas, &sb, &sbs); err != nil {
			sRows.Close()
			t.Fatal(err)
		}
		sMinorSum += MustDecimalFromDB(sa, sas).Int64AtScale(pDP)
		sBaseSum += MustDecimalFromDB(sb, sbs).Int64AtScale(pBaseScale)
	}
	sRows.Close()
	sAmtSum := MinorToMilli(sMinorSum, pDP)
	// -100 JPY @ 0.0085 SGD/JPY = -0.85 SGD (-85 base minor units).
	if pDP != 0 || pMinor != -100 || pAmt != -100_000 || pBase != -85 {
		t.Fatalf("after USD->JPY, split2 parent = (amt=%d, minor=%d, dp=%d, base=%d), want (-100000, -100, 0, -85)", pAmt, pMinor, pDP, pBase)
	}
	if sAmtSum != pAmt || sMinorSum != pMinor || sBaseSum != pBase {
		t.Fatalf("after USD->JPY, split2 sub sums (amt=%d, minor=%d, base=%d) != parent (%d, %d, %d)",
			sAmtSum, sMinorSum, sBaseSum, pAmt, pMinor, pBase)
	}

	// Full budget accounting identity: OnBudgetCash = 400.00 SGD + 7.65 SGD = 407.65 SGD (407_650).
	mv2, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if mv2.OnBudgetCash != 407_650 || mv2.ToBeBudgeted+mv2.TotalAvailable != mv2.OnBudgetCash {
		t.Fatalf("after USD->JPY, TBB(%d)+Avail(%d)=%d vs OnBudgetCash=%d (want 407650)",
			mv2.ToBeBudgeted, mv2.TotalAvailable, mv2.ToBeBudgeted+mv2.TotalAvailable, mv2.OnBudgetCash)
	}
}

func TestM7UpdateTransactionFXRate(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "tx-fx-override.huey.db")
	v, err := Create(vp, "fx-override-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("FXOverride", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.30); err != nil {
		t.Fatal(err)
	}
	sgdAcc, err := v.CreateAccount(b.ID, "DBS SGD", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(b.ID, "Chase USD", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Everyday")
	if err != nil {
		t.Fatal(err)
	}
	catFood, err := v.CreateCategory(b.ID, mc.ID, "Food")
	if err != nil {
		t.Fatal(err)
	}
	catTech, err := v.CreateCategory(b.ID, mc.ID, "Tech")
	if err != nil {
		t.Fatal(err)
	}

	txSGD, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: sgdAcc.ID, Date: "2026-10-01",
		Amount: 1000_000, PayeeName: "Pay", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	txUSD, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-05",
		Amount: -100_000, PayeeName: "Cloud", CategoryID: catTech.ID, Cleared: "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	txSplit, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: b.ID, AccountID: usdAcc.ID, Date: "2026-10-08",
		Amount: -100_000, PayeeName: "Target", Cleared: "Cleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catFood.ID, Amount: -33_330, Memo: "s1"},
			{CategoryID: catFood.ID, Amount: -33_330, Memo: "s2"},
			{CategoryID: catTech.ID, Amount: -33_340, Memo: "s3"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reject invalid rates (<= 0, NaN, Inf) and same-currency non-1.0 overrides.
	for _, bad := range []float64{0, -1.2, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := v.UpdateTransactionFXRate(txUSD.ID, bad); err == nil {
			t.Fatalf("expected error for invalid fxRate %v", bad)
		}
	}
	if err := v.UpdateTransactionFXRate(txSGD.ID, 1.25); err == nil {
		t.Fatal("expected error overriding same-currency tx FX rate to != 1.0")
	}
	if err := v.UpdateTransactionFXRate("nonexistent-tx-id", 1.35); err == nil {
		t.Fatal("expected error for nonexistent txID")
	}

	// Override single foreign transaction: -$100.00 USD from 1.30 (-130.00 SGD) -> 1.425 (-142.50 SGD).
	if err := v.UpdateTransactionFXRate(txUSD.ID, 1.425); err != nil {
		t.Fatalf("UpdateTransactionFXRate(single): %v", err)
	}
	// Override split foreign transaction: -$100.00 USD from 1.30 (-130.00 SGD) -> 1.3513 (-135.13 SGD).
	if err := v.UpdateTransactionFXRate(txSplit.ID, 1.3513); err != nil {
		t.Fatalf("UpdateTransactionFXRate(split): %v", err)
	}

	// ListTransactions must return updated fxRate, baseAmountMinor, baseDecimalPlaces.
	list, err := v.ListTransactions(b.ID, usdAcc.ID, "", "", 20, 0)
	if err != nil || len(list.Transactions) != 2 {
		t.Fatalf("ListTransactions(USD): len=%d err=%v", len(list.Transactions), err)
	}
	byID := map[string]Transaction{}
	for _, item := range list.Transactions {
		byID[item.ID] = item
	}
	if math.Abs(byID[txUSD.ID].FXRate-1.425) > 1e-9 || byID[txUSD.ID].BaseAmountMinor != -14250 || byID[txUSD.ID].BaseDecimalPlaces != 2 {
		t.Fatalf("single tx after FX override = (fx=%v, base=%d, dp=%d), want (1.425, -14250, 2)",
			byID[txUSD.ID].FXRate, byID[txUSD.ID].BaseAmountMinor, byID[txUSD.ID].BaseDecimalPlaces)
	}
	if math.Abs(byID[txSplit.ID].FXRate-1.3513) > 1e-9 || byID[txSplit.ID].BaseAmountMinor != -13513 {
		t.Fatalf("split tx after FX override = (fx=%v, base=%d), want (1.3513, -13513)",
			byID[txSplit.ID].FXRate, byID[txSplit.ID].BaseAmountMinor)
	}
	var splitSubBaseSum int64
	for _, st := range byID[txSplit.ID].SubTransactions {
		splitSubBaseSum += st.BaseAmountMinor
	}
	if splitSubBaseSum != -13513 {
		t.Fatalf("split sub baseAmountMinor sum = %d, want -13513", splitSubBaseSum)
	}

	// Budget activity must reflect exact overridden frozen base amounts: -142.50 + -135.13 = -277.63 SGD (-277_630).
	mv, err := v.GetBudgetMonth(b.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if mv.TotalActivity != -277_630 {
		t.Fatalf("TotalActivity after FX override = %d, want -277630", mv.TotalActivity)
	}
}
