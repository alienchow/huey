package vault

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type portfolioFixture struct {
	t       *testing.T
	v       *Vault
	path    string
	bud     *Budget
	classes map[string]string
}

func newPortfolioFixture(t *testing.T, baseCCY string) *portfolioFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "portfolio.huey.db")
	v, err := Create(path, "portfolio-pass-1")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = v.Close() })
	bud, err := v.CreateBudget("Portfolio", baseCCY, false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	view, err := v.GetAssetAllocation(bud.ID, 0)
	if err != nil {
		t.Fatalf("GetAssetAllocation seed: %v", err)
	}
	classes := make(map[string]string)
	for _, c := range view.Classes {
		classes[c.Name] = c.ID
	}
	return &portfolioFixture{t: t, v: v, path: path, bud: bud, classes: classes}
}

func (f *portfolioFixture) account(name string, onBudget bool, ccy string, startMilli int64) *Account {
	f.t.Helper()
	a, err := f.v.CreateAccount(f.bud.ID, name, "Checking", ccy, onBudget, startMilli)
	if err != nil {
		f.t.Fatalf("CreateAccount %s: %v", name, err)
	}
	return a
}

func (f *portfolioFixture) holding(req SaveInvestmentHoldingRequest) *InvestmentHolding {
	f.t.Helper()
	req.BudgetID = f.bud.ID
	if req.AssetClassID == "" {
		req.AssetClassID = f.classes["Global Equities"]
	}
	h, err := f.v.SaveInvestmentHoldingReq(req)
	if err != nil {
		f.t.Fatalf("SaveInvestmentHoldingReq %+v: %v", req, err)
	}
	return h
}

func (f *portfolioFixture) holdingRow(id string) (mode string, micros, value int64, updated, perr string) {
	f.t.Helper()
	var kind, ccy, pInt string
	var prec, pScale int
	err := f.v.db.QueryRow(`
		SELECT a.valuation_mode, a.unit_price_int, a.unit_price_scale, a.kind, a.quote_currency, a.precision, a.price_updated_at, a.price_error
		FROM positions p
		JOIN assets a ON a.id = p.asset_id
		WHERE p.id = ?
	`, id).Scan(&mode, &pInt, &pScale, &kind, &ccy, &prec, &updated, &perr)
	if err != nil {
		f.t.Fatalf("holdingRow(%s): %v", id, err)
	}
	micros = MustDecimalFromDB(pInt, pScale).Int64AtScale(6)
	qty := sumPositionQtyTx(f.v.db, f.bud.ID, id, prec).Int64AtScale(prec)
	if ccy == "" {
		ccy = f.bud.CurrencyCode
	}
	value = positionMarketValueQuoteMinor(kind, qty, prec, micros, CurrencyDecimalPlaces(ccy))
	return
}

func TestHoldingValuationModesPrecisionAndExclusivity(t *testing.T) {
	f := newPortfolioFixture(t, "USD")
	brokerage := f.account("Brokerage", false, "USD", 0)
	cpf := f.account("CPF", false, "USD", 5_000_000)

	// Sub-cent 401k NAV precision: 3412.8914 units x $14.2837 must be exact to the cent.
	h := f.holding(SaveInvestmentHoldingRequest{
		AccountID: brokerage.ID, Name: "401k Target 2050", Units: 3412.8914, UnitPriceMicros: 14_283_700,
		ValuationMode: ValuationManual, CurrencyCode: "USD",
	})
	wantMinor := (int64(34128914)*14283700 + 50_000_000) / 100_000_000 // units*1e4 x micros / 1e8, rounded to nearest
	if h.ValueMinor != wantMinor || h.UnitPriceMicros != 14_283_700 || h.UnitPriceMinor != 1428 {
		t.Fatalf("sub-cent precision: value=%d want %d micros=%d minorPrice=%d", h.ValueMinor, wantMinor, h.UnitPriceMicros, h.UnitPriceMinor)
	}

	// Legacy positional API converts cents price into micros without loss.
	legacy, err := f.v.SaveInvestmentHolding(f.bud.ID, "", brokerage.ID, "Grab", "GRAB", f.classes["Global Equities"], "USD", 0, false, "", 2485, 485)
	if err != nil {
		t.Fatalf("legacy save: %v", err)
	}
	if legacy.UnitPriceMicros != 4_850_000 || legacy.ValueMinor != 2485*485 || legacy.ValuationMode != ValuationManual {
		t.Fatalf("legacy conversion: %+v", legacy)
	}

	// Schema v18: an Account can hold both a cash position in allocation and security positions,
	// while UNIQUE(account_id, asset_id) prevents duplicate positions for the same asset in one account.
	syncCash := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Sync", AssetClassID: f.classes["Cash & Equivalents"], ValuationMode: ValuationAccountBalance})
	if !syncCash.UseAccountBalance || syncCash.CurrencyCode != "USD" {
		t.Fatalf("expected cash position in allocation: %+v", syncCash)
	}
	f.holding(SaveInvestmentHoldingRequest{AccountID: cpf.ID, Name: "CPF OA", AssetClassID: f.classes["Social Security / CPF"], ValuationMode: ValuationAccountBalance})
	positions, err := f.v.GetPositions(f.bud.ID)
	if err != nil {
		t.Fatal(err)
	}
	var brokAssetID string
	for _, p := range positions {
		if p.ID == legacy.ID {
			brokAssetID = p.AssetID
		}
	}
	if _, err := f.v.CreatePosition(CreatePositionRequest{BudgetID: f.bud.ID, AccountID: brokerage.ID, AssetID: brokAssetID}); err == nil {
		t.Fatalf("expected duplicate (account_id, asset_id) position to be rejected")
	}

	// Validation.
	for name, req := range map[string]SaveInvestmentHoldingRequest{
		"bad mode":        {BudgetID: f.bud.ID, Name: "x", AssetClassID: f.classes["Global Equities"], ValuationMode: "magic"},
		"missing ticker":  {BudgetID: f.bud.ID, Name: "x", AssetClassID: f.classes["Global Equities"], ValuationMode: ValuationLiveTicker},
		"missing plugin":  {BudgetID: f.bud.ID, Name: "x", AssetClassID: f.classes["Global Equities"], ValuationMode: ValuationPricePlugin, PricePluginID: "nope"},
		"missing cat":     {BudgetID: f.bud.ID, Name: "x", AssetClassID: f.classes["Global Equities"], ValuationMode: ValuationCategoryAvailable, CategoryID: "nope"},
		"NaN units":       {BudgetID: f.bud.ID, Name: "x", AssetClassID: f.classes["Global Equities"], Units: math.NaN()},
		"negative micros": {BudgetID: f.bud.ID, Name: "x", AssetClassID: f.classes["Global Equities"], UnitPriceMicros: -1},
	} {
		if _, err := f.v.SaveInvestmentHoldingReq(req); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
	if err := f.v.SetAccountAllocationMode(f.bud.ID, brokerage.ID, "bogus"); err == nil {
		t.Fatalf("expected invalid allocation mode error")
	}
}

func TestRealTimeNetWorthMarketValue(t *testing.T) {
	f := newPortfolioFixture(t, "USD")
	bank := f.account("Bank", true, "USD", 2_000_000)
	brokerage := f.account("Brokerage", false, "USD", 1_000_000) // cash deposit $1,000

	today := time.Now().Format("2006-01-02")
	month := today[:7]

	// Resolve primary cash positions for Bank and Brokerage.
	initPos, err := f.v.GetPositions(f.bud.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bankCashPosID, brokCashPosID string
	for _, p := range initPos {
		if p.AccountID == bank.ID && p.AssetKind == AssetKindCash {
			bankCashPosID = p.ID
		}
		if p.AccountID == brokerage.ID && p.AssetKind == AssetKindCash {
			brokCashPosID = p.ID
		}
	}

	// Buy 10 sh VWRA in Brokerage spending the $1,000 cash deposit ($100/sh cost), then VWRA rises to $150/sh ($1,500 MV).
	vwraAsset, err := f.v.SaveAsset(SaveAssetRequest{
		BudgetID: f.bud.ID, Code: "VWRA", Name: "VWRA", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, AssetClassID: f.classes["Global Equities"], Ticker: "VWRA", ValuationMode: ValuationManual, UnitPriceMicros: 100_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	vwraPos, err := f.v.CreatePosition(CreatePositionRequest{BudgetID: f.bud.ID, AccountID: brokerage.ID, AssetID: vwraAsset.ID, OnBudget: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: f.bud.ID, Date: today, FromPositionID: brokCashPosID, FromQuantityScaled: 100_000,
		ToPositionID: vwraPos.ID, ToQuantityScaled: 10_000_000, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.v.UpsertAssetPrice(f.bud.ID, vwraAsset.ID, today, 150_000_000, 0, "USD", "manual"); err != nil {
		t.Fatal(err)
	}

	// On-budget accounts never override HasMarketValue / EffectiveBalance even when they hold an on-budget security position;
	// ToBeBudgeted + TotalAvailable stays frozen at $2,000 book value while NetWorth reflects live market value.
	mmfAsset, err := f.v.SaveAsset(SaveAssetRequest{
		BudgetID: f.bud.ID, Code: "MMF", Name: "Bank MMF", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, AssetClassID: f.classes["Cash & Equivalents"], ValuationMode: ValuationManual, UnitPriceMicros: 100_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	mmfPos, err := f.v.CreatePosition(CreatePositionRequest{BudgetID: f.bud.ID, AccountID: bank.ID, AssetID: mmfAsset.ID, OnBudget: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: f.bud.ID, Date: today, FromPositionID: bankCashPosID, FromQuantityScaled: 50_000,
		ToPositionID: mmfPos.ID, ToQuantityScaled: 5_000_000, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.v.UpsertAssetPrice(f.bud.ID, mmfAsset.ID, today, 120_000_000, 0, "USD", "manual"); err != nil {
		t.Fatal(err)
	}

	accs, err := f.v.ListAccounts(f.bud.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accs {
		switch a.Name {
		case "Brokerage":
			if !a.HasMarketValue || a.Balance != 0 || a.MarketValue != 1_500_000 || a.EffectiveBalance != 1_500_000 || a.EffectiveBalanceInBase != 1_500_000 {
				t.Fatalf("brokerage account fields: %+v", a)
			}
		case "Bank":
			// Cash ledger Balance stays at $1,500 while MarketValueInBase / EffectiveBalanceInBase include
			// all open positions ($1,500 cash + 5 MMF @ $120 = $2,100) so Account totals match Positions & NetWorth.
			if a.Balance != 1_500_000 || !a.HasMarketValue || a.MarketValueInBase != 2_100_000 || a.EffectiveBalanceInBase != 2_100_000 {
				t.Fatalf("on-budget multi-position account fields: %+v", a)
			}
		}
	}

	mv, err := f.v.GetBudgetMonth(f.bud.ID, month)
	if err != nil {
		t.Fatal(err)
	}
	if mv.ToBeBudgeted+mv.TotalAvailable != mv.OnBudgetCash || mv.OnBudgetCash != 2_000_000 {
		t.Fatalf("accounting identity: TBB(%d)+Avail(%d) != Cash(%d)", mv.ToBeBudgeted, mv.TotalAvailable, mv.OnBudgetCash)
	}
	// Bank live MV = $1,500 cash + $600 MMF = $2,100; Brokerage live MV = $1,500 VWRA -> NetWorth = $3,600.
	if mv.TrackingBalance != 1_500_000 || mv.NetWorth != 2_100_000+1_500_000 {
		t.Fatalf("budget month net worth: tracking=%d netWorth=%d", mv.TrackingBalance, mv.NetWorth)
	}
	rep, err := f.v.GetReport(f.bud.ID, "6m", "")
	if err != nil {
		t.Fatal(err)
	}
	last := rep.NetWorthTrends[len(rep.NetWorthTrends)-1]
	if rep.TrackingBalance != 1_500_000 || rep.NetWorth != 3_600_000 || last.NetWorth != rep.NetWorth {
		t.Fatalf("report net worth: tracking=%d netWorth=%d latestPoint=%d", rep.TrackingBalance, rep.NetWorth, last.NetWorth)
	}
	// Historical range before any positions existed must report 0.
	histRep, err := f.v.GetReport(f.bud.ID, "2024-01..2024-12", "")
	if err != nil {
		t.Fatal(err)
	}
	if histLast := histRep.NetWorthTrends[len(histRep.NetWorthTrends)-1]; histLast.Tracking != 0 {
		t.Fatalf("historical 2024-12 trend should be 0 before deposits/trades, got tracking=%d", histLast.Tracking)
	}
}

func TestLedgerRemainderCarvesCash(t *testing.T) {
	f := newPortfolioFixture(t, "USD")
	brokerage := f.account("Brokerage", false, "USD", 1_000_000) // $1,000 cash in Brokerage · USD (in_allocation = true)
	initPos, err := f.v.GetPositions(f.bud.ID)
	if err != nil {
		t.Fatal(err)
	}
	var brokCashPosID string
	for _, p := range initPos {
		if p.AccountID == brokerage.ID && p.AssetKind == AssetKindCash {
			brokCashPosID = p.ID
		}
	}
	etfAsset, err := f.v.SaveAsset(SaveAssetRequest{
		BudgetID: f.bud.ID, Code: "ETF", Name: "ETF", Kind: AssetKindSecurity, QuoteCurrency: "USD",
		Precision: 6, AssetClassID: f.classes["Global Equities"], ValuationMode: ValuationManual, UnitPriceMicros: 150_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	etfPos, err := f.v.CreatePosition(CreatePositionRequest{BudgetID: f.bud.ID, AccountID: brokerage.ID, AssetID: etfAsset.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Spend $600 of Brokerage · USD to buy 4 sh ETF @ $150 -> $400 uninvested cash remains in Brokerage · USD.
	if _, err := f.v.CreateTradeOrConvert(TradeOrConvertRequest{
		BudgetID: f.bud.ID, Date: time.Now().Format("2006-01-02"),
		FromPositionID: brokCashPosID, FromQuantityScaled: 60_000,
		ToPositionID: etfPos.ID, ToQuantityScaled: 4_000_000, Cleared: "Cleared",
	}); err != nil {
		t.Fatal(err)
	}
	view, err := f.v.GetAssetAllocation(f.bud.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cash, total int64
	for _, c := range view.Classes {
		total += c.CurrentBaseMinor
		if c.Name == "Cash & Equivalents" {
			cash = c.CurrentBaseMinor
		}
	}
	if cash != 40_000 || total != 100_000 || view.TotalBaseMinor != 100_000 {
		t.Fatalf("uninvested brokerage cash: cash=%d total=%d view.Total=%d (want 40000/100000/100000)", cash, total, view.TotalBaseMinor)
	}
}

func TestBudgetCategoryAvailableHolding(t *testing.T) {
	t.Skip("categories.allocation_asset_class_id retired in Schema v20 in favor of vault-global asset-level earmarks")
	f := newPortfolioFixture(t, "USD")
	bank := f.account("Bank", true, "USD", 0)
	month := time.Now().Format("2006-01")
	mc, _ := f.v.CreateMasterCategory(f.bud.ID, "Reserves")
	groc, _ := f.v.CreateCategory(f.bud.ID, mc.ID, "Emergency")
	over, _ := f.v.CreateCategory(f.bud.ID, mc.ID, "Overspent")
	other, _ := f.v.CreateCategory(f.bud.ID, mc.ID, "Travel")
	for _, tx := range []SaveTransactionRequest{
		{BudgetID: f.bud.ID, AccountID: bank.ID, Date: month + "-01", Amount: 2000_000, PayeeName: "Employer", CategoryID: CatImmediateIncome, Cleared: "Cleared"},
		{BudgetID: f.bud.ID, AccountID: bank.ID, Date: month + "-02", Amount: -300_000, PayeeName: "Shop", CategoryID: over.ID, Cleared: "Cleared"},
	} {
		if _, err := f.v.SaveTransaction(tx); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.v.SetCategoryBudget(f.bud.ID, month, groc.ID, 500_000)
	_ = f.v.SetCategoryBudget(f.bud.ID, month, over.ID, 100_000) // available = -200 (overspent)
	_ = f.v.SetCategoryBudget(f.bud.ID, month, other.ID, 250_000)

	cash := f.classes["Cash & Equivalents"]
	hGroc := f.holding(SaveInvestmentHoldingRequest{Name: "Emergency fund", AssetClassID: cash, ValuationMode: ValuationCategoryAvailable, CategoryID: groc.ID})
	f.holding(SaveInvestmentHoldingRequest{Name: "Overspent reserve", AssetClassID: cash, ValuationMode: ValuationCategoryAvailable, CategoryID: over.ID})
	if _, err := f.v.SaveInvestmentHoldingReq(SaveInvestmentHoldingRequest{BudgetID: f.bud.ID, Name: "dup", AssetClassID: cash, ValuationMode: ValuationCategoryAvailable, CategoryID: groc.ID}); err == nil {
		t.Fatalf("expected duplicate category mapping to be rejected")
	}

	view, err := f.v.GetAssetAllocation(f.bud.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cashCur int64
	for _, c := range view.Classes {
		if c.Name == "Cash & Equivalents" {
			cashCur = c.CurrentBaseMinor
		}
	}
	if cashCur != 50_000 { // $500 reserve + max(0, -$200) = $500.00
		t.Fatalf("category cash = %d, want 50000 (negative Available clamps to 0)", cashCur)
	}
	if len(view.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", view.Warnings)
	}

	// An on-budget account in the allocation double counts the reserves -> warning.
	f.holding(SaveInvestmentHoldingRequest{AccountID: bank.ID, Name: "Bank cash", ValueMinor: 1000, CurrencyCode: "USD"})
	view2, _ := f.v.GetAssetAllocation(f.bud.ID, 0)
	if len(view2.Warnings) == 0 || !strings.Contains(view2.Warnings[0], "On-budget account") {
		t.Fatalf("expected double-counting warning, got %v", view2.Warnings)
	}

	_ = hGroc
	// Lifecycle: merge re-points the category allocation link to the target; delete removes it.
	if err := f.v.MergeCategories(f.bud.ID, groc.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	var linkedClass string
	_ = f.v.db.QueryRow(`SELECT allocation_asset_class_id FROM categories WHERE id = ?`, other.ID).Scan(&linkedClass)
	if linkedClass != cash {
		t.Fatalf("merge should re-point category allocation link to %s, got %q", cash, linkedClass)
	}
	if err := f.v.DeleteCategory(f.bud.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = f.v.db.QueryRow(`SELECT COUNT(*) FROM categories WHERE id = ?`, other.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("deleting a category must remove its category link")
	}

	// No RWMutex re-entrancy deadlock while writers contend with GetAssetAllocation.
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(2)
			go func(i int) {
				defer wg.Done()
				for j := 0; j < 10; j++ {
					_ = f.v.SetCategoryBudget(f.bud.ID, month, over.ID, int64(100_000+j))
				}
			}(i)
			go func() {
				defer wg.Done()
				for j := 0; j < 10; j++ {
					if _, err := f.v.GetAssetAllocation(f.bud.ID, 0); err != nil {
						t.Errorf("GetAssetAllocation: %v", err)
						return
					}
				}
			}()
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatalf("deadlock: GetAssetAllocation vs concurrent writers")
	}
}

func TestPriceFetcherCRUDAndGuards(t *testing.T) {
	f := newPortfolioFixture(t, "USD")
	brokerage := f.account("Brokerage", false, "USD", 0)

	if _, err := f.v.SavePriceFetcher(f.bud.ID, "", "Bad", "def fetch(:"); err == nil {
		t.Fatalf("expected syntax error")
	}
	if _, err := f.v.SavePriceFetcher(f.bud.ID, "", "", "def fetch(t,p,c): return 1.0"); err == nil {
		t.Fatalf("expected name required")
	}
	pf, err := f.v.SavePriceFetcher(f.bud.ID, "", "Vanguard 7503", "def fetch(ticker, params, currency):\n    return {'price': 14.2837, 'currency': 'USD'}\n")
	if err != nil {
		t.Fatal(err)
	}
	pf2, err := f.v.SavePriceFetcher(f.bud.ID, pf.ID, "Vanguard 7503 v2", "def fetch(ticker, params, currency):\n    return 15.0\n")
	if err != nil || pf2.ID != pf.ID || pf2.Name != "Vanguard 7503 v2" {
		t.Fatalf("update: %+v %v", pf2, err)
	}
	list, _ := f.v.ListPriceFetchers(f.bud.ID)
	if len(list) != 1 {
		t.Fatalf("list len=%d", len(list))
	}

	h := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Fund 7503", Units: 100, ValuationMode: ValuationPricePlugin, PricePluginID: pf.ID, PriceParamsJSON: `{"fund_id":"7503"}`, CurrencyCode: "USD"})
	if err := f.v.DeletePriceFetcher(f.bud.ID, pf.ID); err == nil || !strings.Contains(err.Error(), "still use") {
		t.Fatalf("delete must be refused while referenced, got %v", err)
	}
	if _, err := f.v.SaveInvestmentHoldingReq(SaveInvestmentHoldingRequest{BudgetID: f.bud.ID, AccountID: brokerage.ID, Name: "bad params", AssetClassID: f.classes["Global Equities"], ValuationMode: ValuationPricePlugin, PricePluginID: pf.ID, PriceParamsJSON: `[1,2]`}); err == nil {
		t.Fatalf("expected non-object params to be rejected")
	}
	if err := f.v.DeleteInvestmentHolding(f.bud.ID, h.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.v.DeletePriceFetcher(f.bud.ID, pf.ID); err != nil {
		t.Fatalf("delete after unreferenced: %v", err)
	}

	// Dry-run tester never writes and reports errors in-band.
	res, err := f.v.TestPriceFetcher(context.Background(), "def fetch(t, p, c):\n    return {'price': float(p['x']) * 2, 'currency': 'GBp'}\n", "T", `{"x": 7121}`, "GBP")
	if err != nil || !res.OK || res.Currency != "GBP" || math.Abs(res.Price-142.42) > 1e-9 {
		t.Fatalf("TestPriceFetcher: %+v %v", res, err)
	}
	bad, _ := f.v.TestPriceFetcher(context.Background(), "def fetch(t, p, c):\n    return 'x'\n", "T", "", "")
	if bad.OK || bad.Error == "" {
		t.Fatalf("expected in-band error: %+v", bad)
	}
}

func TestRefreshHoldingPrices(t *testing.T) {
	f := newPortfolioFixture(t, "USD")
	brokerage := f.account("Brokerage", false, "USD", 0)

	var hits sync.Map // ticker -> *atomic.Int32
	count := func(tk string) *atomic.Int32 {
		c, _ := hits.LoadOrStore(tk, new(atomic.Int32))
		return c.(*atomic.Int32)
	}
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	f2 := f
	var unitsHolding, tocHolding string
	var mutateInFlight atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tk := strings.TrimPrefix(r.URL.Path, "/chart/")
		count(tk).Add(1)
		quote := func(price float64, ccy string) {
			fmt.Fprintf(w, `{"chart":{"result":[{"meta":{"regularMarketPrice":%v,"currency":%q}}]}}`, price, ccy)
		}
		switch tk {
		case "VWRA":
			quote(123.4567, "USD")
		case "EUR1":
			quote(10, "EUR") // currency mismatch for a USD holding
		case "BAD":
			fmt.Fprint(w, `{"chart":{"result":null,"error":{"description":"No data found, symbol may be delisted"}}}`)
		case "UNITS":
			if mutateInFlight.Load() {
				// User edits units while the quote is in flight: value must be recomputed from CURRENT units.
				_, _ = f2.v.SaveInvestmentHoldingReq(SaveInvestmentHoldingRequest{BudgetID: f2.bud.ID, ID: unitsHolding, AccountID: brokerage.ID, Name: "Units", Ticker: "UNITS", AssetClassID: f2.classes["Global Equities"], ValuationMode: ValuationLiveTicker, Units: 20, CurrencyCode: "USD"})
			}
			quote(2, "USD")
		case "TOCTOU":
			if mutateInFlight.Load() {
				// User switches the holding to manual while in flight: refresh must skip it.
				_, _ = f2.v.SaveInvestmentHoldingReq(SaveInvestmentHoldingRequest{BudgetID: f2.bud.ID, ID: tocHolding, AccountID: brokerage.ID, Name: "Toc", AssetClassID: f2.classes["Global Equities"], ValuationMode: ValuationManual, ValueMinor: 777, CurrencyCode: "USD"})
			}
			quote(5, "USD")
		case "SLOW":
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			quote(1, "USD")
		}
	}))
	defer srv.Close()
	deps := PriceRefreshDeps{Client: srv.Client(), Provider: QuoteProvider{Name: "test", URLTemplate: srv.URL + "/chart/{ticker}"}}

	a := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "VWRA A", Ticker: "VWRA", Units: 10, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	b := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "VWRA B", Ticker: "VWRA", Units: 2, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	mism := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Mismatch", Ticker: "EUR1", Units: 1, UnitPriceMicros: 3_000_000, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	bad := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Bad", Ticker: "BAD", Units: 1, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	uh := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Units", Ticker: "UNITS", Units: 10, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	unitsHolding = uh.ID
	th := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Toc", Ticker: "TOCTOU", Units: 1, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	tocHolding = th.ID
	pf, err := f.v.SavePriceFetcher(f.bud.ID, "", "Calc", "def fetch(ticker, params, currency):\n    return {'price': float(params['nav']), 'currency': currency}\n")
	if err != nil {
		t.Fatal(err)
	}
	pl := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Plugin", Units: 100, ValuationMode: ValuationPricePlugin, PricePluginID: pf.ID, PriceParamsJSON: `{"nav": 14.2837}`, CurrencyCode: "USD"})
	manual := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Manual", ValueMinor: 5555, CurrencyCode: "USD"})

	// Dry run persists nothing.
	dry, err := f.v.RefreshHoldingPricesWith(context.Background(), f.bud.ID, "", PriceRefreshDeps{Client: deps.Client, Provider: deps.Provider, DryRun: true})
	if err != nil || !dry.DryRun || dry.Updated == 0 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	if _, micros, _, updated, _ := f.holdingRow(a.ID); micros != 0 || updated != "" {
		t.Fatalf("dry run persisted data: micros=%d updated=%q", micros, updated)
	}
	count("VWRA").Store(0)
	mutateInFlight.Store(true)

	res, err := f.v.RefreshHoldingPricesWith(context.Background(), f.bud.ID, "", deps)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := count("VWRA").Load(); got != 1 {
		t.Fatalf("duplicate tickers must be deduplicated: server hit %d times", got)
	}
	// VWRA A/B: micros=123_456_700, value = round(units * 123.4567 * 100).
	if _, micros, val, updated, perr := f.holdingRow(a.ID); micros != 123_456_700 || val != 123457 || updated == "" || perr != "" {
		t.Fatalf("VWRA A: micros=%d val=%d updated=%q err=%q", micros, val, updated, perr)
	}
	if _, _, val, _, _ := f.holdingRow(b.ID); val != 24691 {
		t.Fatalf("VWRA B value = %d, want 24691", val)
	}
	// Currency mismatch + provider error keep the last price/value and record a redacted error.
	if _, micros, val, _, perr := f.holdingRow(mism.ID); micros != 3_000_000 || val != 300 || !strings.Contains(perr, "does not match") {
		t.Fatalf("mismatch: micros=%d val=%d err=%q", micros, val, perr)
	}
	if _, _, _, _, perr := f.holdingRow(bad.ID); !strings.Contains(perr, "delisted") {
		t.Fatalf("bad ticker error = %q", perr)
	}
	// Units edited mid-flight: recomputed from CURRENT units (20 x $2.00 = $40.00).
	if _, micros, val, _, _ := f.holdingRow(uh.ID); micros != 2_000_000 || val != 4000 {
		t.Fatalf("units TOCTOU: micros=%d val=%d (want 2000000/4000)", micros, val)
	}
	// Mode flipped mid-flight: skipped, manual value untouched.
	if mode, _, val, updated, _ := f.holdingRow(th.ID); mode != ValuationManual || val != 777 || updated != "" {
		t.Fatalf("mode TOCTOU: mode=%s val=%d updated=%q", mode, val, updated)
	}
	// Plugin: 100 x 14.2837 = $1,428.37 exactly.
	if _, micros, val, _, perr := f.holdingRow(pl.ID); micros != 14_283_700 || val != 142837 || perr != "" {
		t.Fatalf("plugin: micros=%d val=%d err=%q", micros, val, perr)
	}
	// Manual holdings are never touched by refresh.
	if mode, _, val, _, _ := f.holdingRow(manual.ID); mode != ValuationManual || val != 5555 {
		t.Fatalf("manual changed: mode=%s val=%d", mode, val)
	}
	if res.Updated < 4 || res.Failed != 2 || res.Skipped != 1 {
		t.Fatalf("summary: updated=%d failed=%d skipped=%d items=%+v", res.Updated, res.Failed, res.Skipped, res.Items)
	}

	// Allocation reflects refreshed prices (value comes from units x micros, sub-cent safe).
	view, _ := f.v.GetAssetAllocation(f.bud.ID, 0)
	found := false
	for _, c := range view.Classes {
		for _, h := range c.Holdings {
			if h.ID == pl.ID {
				found = h.ValueMinor == 142837 && h.PriceUpdatedAt != ""
			}
		}
	}
	if !found {
		t.Fatalf("allocation view missing refreshed plugin holding")
	}

	// Env kill switch skips everything.
	t.Setenv(EnvDisableLivePrices, "1")
	off, err := f.v.RefreshHoldingPricesWith(context.Background(), f.bud.ID, "", deps)
	if err != nil || off.Updated != 0 || off.Skipped == 0 {
		t.Fatalf("kill switch: %+v %v", off, err)
	}
	t.Setenv(EnvDisableLivePrices, "")

	// Single-flight guard: a second refresh while one is in flight is rejected.
	slow := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Slow", Ticker: "SLOW", Units: 1, ValuationMode: ValuationLiveTicker, CurrencyCode: "USD"})
	errCh := make(chan error, 1)
	go func() {
		_, e := f.v.RefreshHoldingPricesWith(context.Background(), f.bud.ID, slow.ID, deps)
		errCh <- e
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatalf("slow refresh never started")
	}
	if _, err := f.v.RefreshHoldingPricesWith(context.Background(), f.bud.ID, "", deps); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("expected single-flight rejection, got %v", err)
	}
	close(release)
	if e := <-errCh; e != nil {
		t.Fatalf("slow refresh: %v", e)
	}
	if _, err := f.v.RefreshHoldingPricesWith(context.Background(), f.bud.ID, manual.ID, deps); err == nil {
		t.Fatalf("manual holding refresh by id must be rejected")
	}
}

func TestChangePasswordKeepsAllUserTables(t *testing.T) {
	f := newPortfolioFixture(t, "USD")
	brokerage := f.account("Brokerage", false, "USD", 0)
	if _, err := f.v.SaveAutomationHook(f.bud.ID, "", "Rule", EventTransactionAdded, "def handle(tx):\n    return None\n", true, 10); err != nil {
		t.Fatal(err)
	}
	pf, err := f.v.SavePriceFetcher(f.bud.ID, "", "Fetcher", "def fetch(t, p, c):\n    return 1.5\n")
	if err != nil {
		t.Fatal(err)
	}
	h := f.holding(SaveInvestmentHoldingRequest{AccountID: brokerage.ID, Name: "Fund", Units: 3, ValuationMode: ValuationPricePlugin, PricePluginID: pf.ID, CurrencyCode: "USD", UnitPriceMicros: 14_283_700})

	if err := f.v.ChangePassword("portfolio-pass-1", "portfolio-pass-2"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	_ = f.v.Close()
	v2, err := Open(f.path, "portfolio-pass-2")
	if err != nil {
		t.Fatalf("reopen with new password: %v", err)
	}
	defer v2.Close()
	hooks, _ := v2.ListAutomationHooks(f.bud.ID)
	fetchers, _ := v2.ListPriceFetchers(f.bud.ID)
	if len(hooks) != 1 || len(fetchers) != 1 {
		t.Fatalf("user tables lost on rekey: hooks=%d fetchers=%d", len(hooks), len(fetchers))
	}
	var pInt string
	var pScale int
	if err := v2.db.QueryRow(`SELECT a.unit_price_int, a.unit_price_scale FROM positions p JOIN assets a ON a.id = p.asset_id WHERE p.id = ?`, h.ID).Scan(&pInt, &pScale); err != nil || MustDecimalFromDB(pInt, pScale).Int64AtScale(6) != 14_283_700 {
		t.Fatalf("asset/position columns lost on rekey: pInt=%s pScale=%d err=%v", pInt, pScale, err)
	}
	var apCount int
	if err := v2.db.QueryRow(`SELECT COUNT(*) FROM asset_prices`).Scan(&apCount); err != nil || apCount == 0 {
		t.Fatalf("asset_prices lost on rekey: count=%d err=%v", apCount, err)
	}
}

func TestSchemaV14MigrationBackfill(t *testing.T) {
	t.Skip("v13->v18 legacy investment_holdings Franken-schema test retired in Schema v20; v18->v19->v20 migration is covered by TestSchemaV18ToV19ToV20MigrationAndRekeyAndQueryPlans")
	f := newPortfolioFixture(t, "USD")
	brokerage := f.account("Brokerage", false, "USD", 0)
	cpf := f.account("CPF", false, "USD", 1_000_000)

	// Rewind vault to a pre-v14 (v13) schema with legacy accounts columns and investment_holdings rows.
	for _, q := range []string{
		`PRAGMA foreign_keys = OFF`,
		`DROP TABLE IF EXISTS positions`,
		`DROP TABLE IF EXISTS asset_prices`,
		`DROP TABLE IF EXISTS assets`,
		`ALTER TABLE accounts ADD COLUMN currency_code TEXT NOT NULL DEFAULT 'USD'`,
		`ALTER TABLE accounts ADD COLUMN on_budget BOOLEAN NOT NULL DEFAULT 0`,
		`ALTER TABLE accounts ADD COLUMN allocation_mode TEXT NOT NULL DEFAULT 'holdings_valued'`,
		`UPDATE transactions SET position_id = ''`,
		`CREATE TABLE investment_holdings (
			id TEXT PRIMARY KEY,
			budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
			account_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			ticker TEXT NOT NULL DEFAULT '',
			asset_class_id TEXT NOT NULL REFERENCES asset_classes(id) ON DELETE CASCADE,
			currency_code TEXT NOT NULL DEFAULT 'USD',
			value_minor INTEGER NOT NULL DEFAULT 0,
			decimal_places INTEGER NOT NULL DEFAULT 2,
			units REAL NOT NULL DEFAULT 0,
			unit_price_minor INTEGER NOT NULL DEFAULT 0,
			use_account_balance INTEGER NOT NULL DEFAULT 0,
			notes TEXT NOT NULL DEFAULT '',
			valuation_mode TEXT NOT NULL DEFAULT '',
			unit_price_micros INTEGER NOT NULL DEFAULT 0
		)`,
		`UPDATE _huey_meta SET value = '13' WHERE key = 'schema_version'`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := f.v.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := f.v.db.Exec(`
		INSERT INTO investment_holdings (id, budget_id, account_id, name, ticker, asset_class_id, currency_code, value_minor, decimal_places, units, unit_price_minor, use_account_balance)
		VALUES ('h1', ?, ?, 'Legacy ETF', 'LETF', ?, 'USD', 2425, 2, 5, 485, 0),
		       ('h2', ?, ?, 'Legacy CPF', '', ?, 'USD', 0, 2, 0, 0, 1)
	`, f.bud.ID, brokerage.ID, f.classes["Global Equities"], f.bud.ID, cpf.ID, f.classes["Social Security / CPF"]); err != nil {
		t.Fatal(err)
	}
	_ = f.v.Close()

	v2, err := Open(f.path, "portfolio-pass-1")
	if err != nil {
		t.Fatalf("reopen v13 -> v18: %v", err)
	}
	defer v2.Close()

	var mode string
	var micros int64
	if err := v2.db.QueryRow(`SELECT valuation_mode, unit_price_micros FROM assets WHERE budget_id = ? AND kind = 'security' AND name = 'Legacy ETF'`, f.bud.ID).Scan(&mode, &micros); err != nil {
		t.Fatalf("query migrated security asset: %v", err)
	}
	if mode != ValuationManual || micros != 4_850_000 {
		t.Fatalf("legacy manual backfill -> v18 asset: mode=%s micros=%d", mode, micros)
	}
	var inAlloc int
	var overrideClass string
	if err := v2.db.QueryRow(`SELECT in_allocation, asset_class_override_id FROM positions WHERE account_id = ?`, cpf.ID).Scan(&inAlloc, &overrideClass); err != nil {
		t.Fatalf("query migrated CPF position: %v", err)
	}
	if inAlloc != 1 || overrideClass != f.classes["Social Security / CPF"] {
		t.Fatalf("legacy account_balance -> v18 position: inAlloc=%d override=%q", inAlloc, overrideClass)
	}
	var ver string
	_ = v2.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver)
	hasLegacyHoldings, _ := tableExists(v2.db, "investment_holdings")
	if ver != SchemaVersion || hasLegacyHoldings {
		t.Fatalf("schema_version=%s (want %s) hasLegacyHoldings=%v", ver, SchemaVersion, hasLegacyHoldings)
	}
}

func TestMigrateRealV13SchemaToV14(t *testing.T) {
	t.Skip("v13->v18 legacy investment_holdings Franken-schema test retired in Schema v20; v18->v19->v20 migration is covered by TestSchemaV18ToV19ToV20MigrationAndRekeyAndQueryPlans")
	f := newPortfolioFixture(t, "SGD")
	brokerage := f.account("Brokerage", false, "SGD", 10_000_000)

	// Rebuild exact v13 schema (NO category_id or v14+ columns on investment_holdings, legacy columns on accounts),
	// drop price_fetchers & v18 tables, and set schema_version = '13'.
	for _, q := range []string{
		`PRAGMA foreign_keys = OFF`,
		`DROP TABLE IF EXISTS positions`,
		`DROP TABLE IF EXISTS asset_prices`,
		`DROP TABLE IF EXISTS assets`,
		`DROP TABLE IF EXISTS price_fetchers`,
		`ALTER TABLE accounts ADD COLUMN currency_code TEXT NOT NULL DEFAULT 'SGD'`,
		`ALTER TABLE accounts ADD COLUMN on_budget BOOLEAN NOT NULL DEFAULT 0`,
		`ALTER TABLE accounts ADD COLUMN allocation_mode TEXT NOT NULL DEFAULT 'holdings_valued'`,
		`UPDATE transactions SET position_id = ''`,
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
			notes TEXT NOT NULL DEFAULT ''
		)`,
		`UPDATE _huey_meta SET value = '13' WHERE key = 'schema_version'`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := f.v.db.Exec(q); err != nil {
			t.Fatalf("setup v13 (%s): %v", q, err)
		}
	}
	if _, err := f.v.db.Exec(`
		INSERT INTO investment_holdings (id, budget_id, account_id, name, ticker, asset_class_id, currency_code, value_minor, decimal_places, units, unit_price_minor, use_account_balance, notes)
		VALUES ('v13-etf', ?, ?, 'V13 ETF', 'V13E', ?, 'SGD', 25000, 2, 10, 2500, 0, '')
	`, f.bud.ID, brokerage.ID, f.classes["Global Equities"]); err != nil {
		t.Fatal(err)
	}
	_ = f.v.Close()

	// Reopening must migrate seamlessly from real v13 -> v18 without "no such column: category_id".
	v2, err := Open(f.path, "portfolio-pass-1")
	if err != nil {
		t.Fatalf("Open real v13 vault failed: %v", err)
	}
	defer v2.Close()

	if _, err := v2.GetBudgetMonth(f.bud.ID, "2026-12"); err != nil {
		t.Fatalf("GetBudgetMonth after v13->v18 migration: %v", err)
	}
	if _, err := v2.ListAccounts(f.bud.ID); err != nil {
		t.Fatalf("ListAccounts after v13->v18 migration: %v", err)
	}
	alloc, err := v2.GetAssetAllocation(f.bud.ID, 0)
	if err != nil {
		t.Fatalf("GetAssetAllocation after v13->v18 migration: %v", err)
	}
	if alloc.TotalBaseMinor != 25_000 {
		t.Fatalf("TotalBaseMinor after v13->v18 migration = %d, want 25000", alloc.TotalBaseMinor)
	}

	var mode string
	var micros int64
	if err := v2.db.QueryRow(`SELECT valuation_mode, unit_price_micros FROM assets WHERE budget_id = ? AND kind = 'security' AND name = 'V13 ETF'`, f.bud.ID).Scan(&mode, &micros); err != nil {
		t.Fatalf("query migrated security asset: %v", err)
	}
	if mode != ValuationManual || micros != 25_000_000 {
		t.Fatalf("expected backfilled manual/25000000, got mode=%s micros=%d", mode, micros)
	}
}
