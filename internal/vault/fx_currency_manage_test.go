package vault

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAddAndRemoveTrackedCurrencies(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "fx-manage.huey.db"), "fx-manage-pass-123")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Unified", "SGD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}

	// 1. Reject invalid ISO codes and NaN/Inf/negative rates.
	for _, bad := range []string{"", "US", "EURO", "12$", "SG1"} {
		if err := v.AddCurrency(bud.ID, bad, 1.0); err == nil {
			t.Fatalf("expected invalid currency %q to be rejected", bad)
		}
	}
	for _, badRate := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.5} {
		if err := v.AddCurrency(bud.ID, "CAD", badRate); err == nil {
			t.Fatalf("expected invalid rate %v to be rejected", badRate)
		}
	}

	// 2. Add genuinely new NOK with rate == 0 (defaults to 1.0), then update with rate == 0.125,
	//    and confirm idempotent add with rate == 0 preserves existing 0.125 rate.
	if err := v.AddCurrency(bud.ID, " nok ", 0); err != nil {
		t.Fatalf("AddCurrency(NOK, 0): %v", err)
	}
	rates, err := v.ListFXRates()
	if err != nil {
		t.Fatalf("ListFXRates: %v", err)
	}
	findRate := func(list []FXRate, code string) (FXRate, bool) {
		for _, r := range list {
			if r.CurrencyCode == code {
				return r, true
			}
		}
		return FXRate{}, false
	}
	if r, ok := findRate(rates, "NOK"); !ok || r.RateToBase != 1.0 {
		t.Fatalf("expected NOK rate 1.0, got ok=%v %+v", ok, r)
	}
	if err := v.AddCurrency(bud.ID, "NOK", 0.125); err != nil {
		t.Fatalf("AddCurrency(NOK, 0.125): %v", err)
	}
	// Idempotent add with rate == 0 preserves existing 0.125 rate.
	if err := v.AddCurrency(bud.ID, "NOK", 0); err != nil {
		t.Fatalf("AddCurrency idempotent(NOK, 0): %v", err)
	}
	rates, _ = v.ListFXRates()
	if r, ok := findRate(rates, "NOK"); !ok || math.Abs(r.RateToBase-0.125) > 1e-9 {
		t.Fatalf("expected NOK rate preserved at 0.125, got ok=%v %+v", ok, r)
	}

	// 3. Canonical anchor round-trip safety with newly added NOK (SGD -> USD -> SGD).
	if _, err := v.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("SetBaseCurrency(USD): %v", err)
	}
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("SetBaseCurrency(SGD): %v", err)
	}
	rates, _ = v.ListFXRates()
	if r, ok := findRate(rates, "NOK"); !ok || math.Abs(r.RateToBase-0.125) > 1e-6 {
		t.Fatalf("expected NOK rate 0.125 after round-trip, got ok=%v %+v", ok, r)
	}

	// 4. Reject removing active base currency (SGD).
	if err := v.RemoveCurrency(bud.ID, "SGD"); err == nil || !strings.Contains(err.Error(), "base currency") {
		t.Fatalf("expected base currency removal error, got %v", err)
	}

	// 5. Reject removing currency still used by an account (EUR).
	if _, err := v.CreateAccount(bud.ID, "Euro Checking", "checking", "EUR", true, 0); err != nil {
		t.Fatalf("CreateAccount EUR: %v", err)
	}
	if err := v.RemoveCurrency(bud.ID, "EUR"); err == nil || !strings.Contains(err.Error(), "still used by 1 account") {
		t.Fatalf("expected in-use account removal error, got %v", err)
	}

	// 6. Remove unused NOK and GBP cleanly.
	if err := v.RemoveCurrency(bud.ID, "NOK"); err != nil {
		t.Fatalf("RemoveCurrency(NOK): %v", err)
	}
	if err := v.RemoveCurrency(bud.ID, "GBP"); err != nil {
		t.Fatalf("RemoveCurrency(GBP): %v", err)
	}
	// Removing again reports not tracked.
	if err := v.RemoveCurrency(bud.ID, "NOK"); err == nil {
		t.Fatalf("expected error removing already-deleted NOK")
	}

	// 7. RefreshLiveFXRates must refresh newly added NZD and must NOT re-add removed GBP!
	if err := v.AddCurrency(bud.ID, "NZD", 0); err != nil {
		t.Fatalf("AddCurrency(NZD, 0): %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":"success","base_code":"SGD","rates":{"SGD":1,"USD":0.74,"EUR":0.68,"GBP":0.58,"NZD":1.25}}`))
	}))
	defer srv.Close()

	refreshed, err := v.RefreshLiveFXRatesWith(context.Background(), srv.Client(), []FXProvider{
		{Name: "mock", URLTemplate: srv.URL + "/%s"},
	})
	if err != nil {
		t.Fatalf("RefreshLiveFXRatesWith: %v", err)
	}
	if _, ok := findRate(refreshed, "GBP"); ok {
		t.Fatalf("removed currency GBP must NOT be re-added by RefreshLiveFXRates")
	}
	if r, ok := findRate(refreshed, "NZD"); !ok || math.Abs(r.RateToBase-0.8) > 1e-6 {
		t.Fatalf("expected newly added NZD refreshed to 1/1.25 = 0.8, got ok=%v %+v", ok, r)
	}

	// 8. Historical anchor preservation when USD and THB are removed before live refresh + base switch to EUR.
	// Budget 10,000 THB under base THB -> switch to SGD -> remove THB & USD -> refresh live FX -> switch to EUR.
	if err := v.AddCurrency(bud.ID, "THB", 0.038); err != nil {
		t.Fatalf("AddCurrency(THB): %v", err)
	}
	if _, err := v.SetBaseCurrency("THB"); err != nil {
		t.Fatalf("SetBaseCurrency(THB): %v", err)
	}
	mc, _ := v.CreateMasterCategory(bud.ID, "Travel")
	catTrip, _ := v.CreateCategory(bud.ID, mc.ID, "Bangkok")
	if err := v.SetCategoryBudget(bud.ID, "2026-12", catTrip.ID, 10000_000); err != nil {
		t.Fatalf("SetCategoryBudget THB: %v", err)
	}
	if _, err := v.SetBaseCurrency("SGD"); err != nil {
		t.Fatalf("SetBaseCurrency(SGD): %v", err)
	}
	if err := v.RemoveCurrency(bud.ID, "THB"); err != nil {
		t.Fatalf("RemoveCurrency(THB): %v", err)
	}
	if err := v.RemoveCurrency(bud.ID, "USD"); err != nil {
		t.Fatalf("RemoveCurrency(USD): %v", err)
	}
	// Live FX refresh with USD & THB untracked (provider still supplies USD & THB rates relative to SGD).
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":"success","base_code":"SGD","rates":{"SGD":1,"USD":0.75,"EUR":0.69,"THB":26.0,"NZD":1.25}}`))
	}))
	defer srv2.Close()
	ref2, err := v.RefreshLiveFXRatesWith(context.Background(), srv2.Client(), []FXProvider{
		{Name: "mock2", URLTemplate: srv2.URL + "/%s"},
	})
	if err != nil {
		t.Fatalf("RefreshLiveFXRatesWith(no USD/THB): %v", err)
	}
	if _, ok := findRate(ref2, "THB"); ok {
		t.Fatalf("removed THB must not reappear in fx_rates")
	}
	if _, ok := findRate(ref2, "USD"); ok {
		t.Fatalf("removed USD must not reappear in fx_rates")
	}
	// Switch base to EUR: 10,000 THB * (0.69 / 26.0) ≈ 265.38 EUR (definitely NOT 10,000 EUR!).
	if _, err := v.SetBaseCurrency("EUR"); err != nil {
		t.Fatalf("SetBaseCurrency(EUR): %v", err)
	}
	eurView, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatalf("GetBudgetMonth EUR: %v", err)
	}
	var tripRow *CategoryBudgetRow
	for _, g := range eurView.Groups {
		for i := range g.Categories {
			if g.Categories[i].CategoryID == catTrip.ID {
				tripRow = &g.Categories[i]
			}
		}
	}
	if tripRow == nil {
		t.Fatalf("catTrip not found in EUR budget month")
	}
	// 10000 THB -> ~265.38 EUR (265380 milliunits); allow small rounding tolerance, reject 10000 EUR inflation.
	if tripRow.Budgeted < 250_000 || tripRow.Budgeted > 280_000 {
		t.Fatalf("THB-anchored budget in EUR corrupted: got %d milliunits, want ~265380", tripRow.Budgeted)
	}

	// 9. Concurrent -race stress.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = v.AddCurrency(bud.ID, "SEK", 0.12)
			_, _ = v.ListFXRates()
		}()
	}
	wg.Wait()
}
