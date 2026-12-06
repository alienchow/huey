package vault

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"huey/internal/parser"
)

// Holding valuation modes (mutually exclusive).
const (
	ValuationManual            = "manual"
	ValuationLiveTicker        = "live_ticker"
	ValuationPricePlugin       = "price_plugin"
	ValuationAccountBalance    = "account_balance"
	ValuationCategoryAvailable = "category_available"
	ValuationLedgerRemainder   = "ledger_remainder" // virtual (synthesized) only

	AllocModeHoldingsValued  = "holdings_valued"
	AllocModeLedgerRemainder = "ledger_remainder"

	maxHolding1e = 1e12
)

// SaveInvestmentHoldingRequest is the single-struct form of SaveInvestmentHolding.
type SaveInvestmentHoldingRequest struct {
	BudgetID        string  `json:"budgetId"`
	ID              string  `json:"id"`
	AccountID       string  `json:"accountId"`
	Name            string  `json:"name"`
	Ticker          string  `json:"ticker"`
	AssetClassID    string  `json:"assetClassId"`
	CurrencyCode    string  `json:"currencyCode"`
	ValueMinor      int64   `json:"valueMinor"`
	Units           float64 `json:"units"`
	UnitPriceMinor  int64   `json:"unitPriceMinor"`  // legacy cents-precision price
	UnitPriceMicros int64   `json:"unitPriceMicros"` // preferred: 1e-6 major units (4-6dp NAVs)
	ValuationMode   string  `json:"valuationMode"`   // manual | live_ticker | price_plugin | account_balance | category_available
	PricePluginID   string  `json:"pricePluginId"`
	PriceParamsJSON string  `json:"priceParamsJson"`
	CategoryID      string  `json:"categoryId"`
	Notes           string  `json:"notes"`

	// Deprecated: use ValuationMode = "account_balance".
	UseAccountBalance bool `json:"useAccountBalance"`
}

// PriceFetcher is a user-defined Starlark price plugin stored in the encrypted vault.
type PriceFetcher struct {
	ID        string `json:"id"`
	BudgetID  string `json:"budgetId"`
	Name      string `json:"name"`
	Script    string `json:"script"`
	SortOrder int    `json:"sortOrder"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// PriceFetchTestResult is the dry-run result of TestPriceFetcher (never touches the vault data).
type PriceFetchTestResult struct {
	OK       bool    `json:"ok"`
	Price    float64 `json:"price"`
	Currency string  `json:"currency"`
	Error    string  `json:"error,omitempty"`
}

func normalizeValuationMode(mode string, useAccountBalance bool) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		if useAccountBalance {
			return ValuationAccountBalance, nil
		}
		return ValuationManual, nil
	}
	switch m {
	case ValuationManual, ValuationLiveTicker, ValuationPricePlugin, ValuationAccountBalance, ValuationCategoryAvailable:
		return m, nil
	}
	return "", fmt.Errorf("invalid valuationMode %q (expected manual, live_ticker, price_plugin, account_balance, or category_available)", mode)
}

func pow10Int(n int) float64 { return math.Pow10(n) }

func microsFromMinor(minor int64, dp int) int64 {
	if dp < 0 || dp > 3 {
		dp = 2
	}
	return minor * int64(pow10Int(6-dp))
}

func minorFromMicros(micros int64, dp int) int64 {
	if dp < 0 || dp > 3 {
		dp = 2
	}
	div := pow10Int(6 - dp)
	return int64(math.RoundToEven(float64(micros) / div))
}

// calcHoldingValueMinor returns RoundToEven(units * price * 10^dp) in the holding's currency minor units
// when both units and a price are present, else the stored value.
func calcHoldingValueMinor(units float64, micros int64, dp int, stored int64) int64 {
	if units > 0 && micros > 0 {
		v := units * float64(micros) * pow10Int(dp) / 1e6
		if math.IsNaN(v) || v > float64(MaxMonetaryMilliunits) {
			return MaxMonetaryMilliunits
		}
		return int64(math.RoundToEven(v))
	}
	return stored
}

// SaveInvestmentHolding is the legacy positional form (kept for CLI/tests); see SaveInvestmentHoldingReq.
func (v *Vault) SaveInvestmentHolding(
	budgetID, id, accountID, name, ticker, assetClassID, currencyCode string,
	valueMinor int64, useAccountBalance bool, notes string, units float64, unitPriceMinor int64,
) (*InvestmentHolding, error) {
	return v.SaveInvestmentHoldingReq(SaveInvestmentHoldingRequest{
		BudgetID: budgetID, ID: id, AccountID: accountID, Name: name, Ticker: ticker, AssetClassID: assetClassID,
		CurrencyCode: currencyCode, ValueMinor: valueMinor, UseAccountBalance: useAccountBalance, Notes: notes,
		Units: units, UnitPriceMinor: unitPriceMinor,
	})
}

// SaveInvestmentHoldingReq creates or updates an investment holding with a mutually exclusive valuation mode.
func (v *Vault) SaveInvestmentHoldingReq(req SaveInvestmentHoldingRequest) (*InvestmentHolding, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	id := strings.TrimSpace(req.ID)
	accountID := strings.TrimSpace(req.AccountID)
	name := strings.TrimSpace(req.Name)
	ticker := strings.TrimSpace(req.Ticker)
	assetClassID := strings.TrimSpace(req.AssetClassID)
	currencyCode := strings.TrimSpace(req.CurrencyCode)
	notes := strings.TrimSpace(req.Notes)
	pluginID := strings.TrimSpace(req.PricePluginID)
	paramsJSON := strings.TrimSpace(req.PriceParamsJSON)
	categoryID := strings.TrimSpace(req.CategoryID)

	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if name == "" {
		return nil, fmt.Errorf("holding name is required")
	}
	if assetClassID == "" {
		return nil, fmt.Errorf("assetClassId is required")
	}
	mode, err := normalizeValuationMode(req.ValuationMode, req.UseAccountBalance)
	if err != nil {
		return nil, err
	}
	units := req.Units
	if math.IsNaN(units) || math.IsInf(units, 0) || units < 0 || units > maxHolding1e {
		return nil, fmt.Errorf("units must be a finite number >= 0")
	}
	if req.UnitPriceMinor < 0 || req.UnitPriceMicros < 0 || req.UnitPriceMicros > MaxMonetaryMilliunits {
		return nil, fmt.Errorf("unit price must be >= 0 and within range")
	}
	if req.ValueMinor < 0 && mode != ValuationManual {
		return nil, fmt.Errorf("valueMinor must be >= 0")
	}
	if req.ValueMinor > MaxMonetaryMilliunits {
		return nil, fmt.Errorf("valueMinor exceeds maximum allowed range")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var baseCurrency string
	if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	baseDP := CurrencyDecimalPlaces(baseCurrency)

	var clsName, clsColor, clsKind string
	if err := tx.QueryRow(`SELECT name, color, asset_kind FROM asset_classes WHERE id = ? AND budget_id = ?`, assetClassID, budgetID).Scan(&clsName, &clsColor, &clsKind); err != nil {
		return nil, fmt.Errorf("asset class not found: %w", err)
	}

	// Mode-specific validation & normalization.
	switch mode {
	case ValuationAccountBalance:
		if accountID == "" {
			return nil, fmt.Errorf("accountId is required for account_balance valuation")
		}
	case ValuationCategoryAvailable:
		if categoryID == "" {
			return nil, fmt.Errorf("categoryId is required for category_available valuation")
		}
		accountID = "" // a budget reserve is not tied to an account
	case ValuationLiveTicker:
		if ticker == "" {
			return nil, fmt.Errorf("ticker is required for live_ticker valuation")
		}
	case ValuationPricePlugin:
		if pluginID == "" {
			return nil, fmt.Errorf("pricePluginId is required for price_plugin valuation")
		}
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM price_fetchers WHERE id = ? AND budget_id = ?`, pluginID, budgetID).Scan(&one); err != nil {
			return nil, fmt.Errorf("price fetcher not found")
		}
	}
	if mode != ValuationPricePlugin {
		pluginID = ""
		if mode != ValuationPricePlugin {
			paramsJSON = ""
		}
	}
	if mode != ValuationCategoryAvailable {
		categoryID = ""
	}
	if paramsJSON != "" {
		if len(paramsJSON) > 4096 {
			return nil, fmt.Errorf("priceParamsJson exceeds 4096 bytes")
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(paramsJSON), &obj); err != nil {
			return nil, fmt.Errorf("priceParamsJson must be a JSON object: %w", err)
		}
	}

	var accName, accCur string
	if accountID != "" {
		if err := tx.QueryRow(`SELECT name, currency_code FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&accName, &accCur); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
		if accCur == "" {
			accCur = baseCurrency
		}
		// account_balance is mutually exclusive with every other holding on the same account.
		rows, err := tx.Query(`SELECT valuation_mode FROM investment_holdings WHERE budget_id = ? AND account_id = ? AND id != ?`, budgetID, accountID, id)
		if err != nil {
			return nil, err
		}
		others := 0
		othersHaveBalance := false
		for rows.Next() {
			var m string
			if err := rows.Scan(&m); err != nil {
				rows.Close()
				return nil, err
			}
			others++
			if m == ValuationAccountBalance {
				othersHaveBalance = true
			}
		}
		rows.Close()
		if mode == ValuationAccountBalance && others > 0 {
			return nil, fmt.Errorf("account %q already has other holdings; an Account Balance holding must be the only holding on its account", accName)
		}
		if mode != ValuationAccountBalance && othersHaveBalance {
			return nil, fmt.Errorf("account %q is valued by an Account Balance holding; remove it before adding other holdings", accName)
		}
	}

	var catName string
	if mode == ValuationCategoryAvailable {
		if err := tx.QueryRow(`SELECT name FROM categories WHERE id = ? AND budget_id = ?`, categoryID, budgetID).Scan(&catName); err != nil {
			return nil, fmt.Errorf("category not found in budget")
		}
		var dup string
		if err := tx.QueryRow(`SELECT id FROM investment_holdings WHERE budget_id = ? AND category_id = ? AND id != ?`, budgetID, categoryID, id).Scan(&dup); err == nil {
			return nil, fmt.Errorf("category %q is already mapped to another holding", catName)
		}
	}

	// Currency resolution.
	switch mode {
	case ValuationAccountBalance:
		currencyCode = accCur
	case ValuationCategoryAvailable:
		currencyCode = baseCurrency
	default:
		if currencyCode == "" {
			if accCur != "" {
				currencyCode = accCur
			} else {
				currencyCode = baseCurrency
			}
		}
		currencyCode, err = NormalizeCurrencyCode(currencyCode)
		if err != nil {
			return nil, err
		}
	}
	dp := CurrencyDecimalPlaces(currencyCode)

	// Price & value normalization.
	micros := req.UnitPriceMicros
	if micros == 0 && req.UnitPriceMinor > 0 {
		micros = microsFromMinor(req.UnitPriceMinor, dp)
	}
	storedVal := req.ValueMinor
	storedUnits := units
	switch mode {
	case ValuationAccountBalance, ValuationCategoryAvailable:
		storedVal, storedUnits, micros = 0, 0, 0
	default:
		storedVal = calcHoldingValueMinor(storedUnits, micros, dp, storedVal)
		if storedVal < 0 {
			storedVal = 0
		}
	}
	if err := EnsureFXRateTx(tx, currencyCode, baseCurrency); err != nil {
		return nil, err
	}
	useAccInt := 0
	if mode == ValuationAccountBalance {
		useAccInt = 1
	}
	storedUnitPriceMinor := minorFromMicros(micros, dp)

	var priceUpdatedAt, priceError string
	if id == "" {
		id = uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO investment_holdings (
				id, budget_id, account_id, name, ticker, asset_class_id, currency_code,
				value_minor, decimal_places, units, unit_price_minor, use_account_balance, notes,
				valuation_mode, unit_price_micros, price_plugin_id, price_params_json, category_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, budgetID, accountID, name, ticker, assetClassID, currencyCode, storedVal, dp, storedUnits, storedUnitPriceMinor, useAccInt, notes,
			mode, micros, pluginID, paramsJSON, categoryID); err != nil {
			return nil, err
		}
	} else {
		var prevMode, prevTicker, prevPlugin, prevParams string
		if err := tx.QueryRow(`SELECT valuation_mode, ticker, price_plugin_id, price_params_json, price_updated_at, price_error FROM investment_holdings WHERE id = ? AND budget_id = ?`, id, budgetID).
			Scan(&prevMode, &prevTicker, &prevPlugin, &prevParams, &priceUpdatedAt, &priceError); err != nil {
			return nil, fmt.Errorf("investment holding not found")
		}
		if prevMode != mode || prevTicker != ticker || prevPlugin != pluginID || prevParams != paramsJSON {
			priceUpdatedAt, priceError = "", ""
		}
		if _, err := tx.Exec(`
			UPDATE investment_holdings
			SET account_id = ?, name = ?, ticker = ?, asset_class_id = ?, currency_code = ?,
			    value_minor = ?, decimal_places = ?, units = ?, unit_price_minor = ?, use_account_balance = ?, notes = ?,
			    valuation_mode = ?, unit_price_micros = ?, price_plugin_id = ?, price_params_json = ?, category_id = ?,
			    price_updated_at = ?, price_error = ?
			WHERE id = ? AND budget_id = ?
		`, accountID, name, ticker, assetClassID, currencyCode, storedVal, dp, storedUnits, storedUnitPriceMinor, useAccInt, notes,
			mode, micros, pluginID, paramsJSON, categoryID, priceUpdatedAt, priceError, id, budgetID); err != nil {
			return nil, err
		}
	}

	rates, err := LoadFXRatesMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	effectiveVal := storedVal
	fxRate := liveRateForCurrency(rates, currencyCode, baseCurrency)
	baseVal := ConvertMinorWithRate(effectiveVal, dp, fxRate, baseDP)
	return &InvestmentHolding{
		ID: id, BudgetID: budgetID, AccountID: accountID, AccountName: accName, Name: name, Ticker: ticker,
		AssetClassID: assetClassID, AssetClassName: clsName, AssetClassColor: clsColor, AssetClassKind: clsKind,
		CurrencyCode: currencyCode, ValueMinor: effectiveVal, DecimalPlaces: dp, Units: storedUnits,
		UnitPriceMinor: storedUnitPriceMinor, BaseValueMinor: baseVal, BaseDecimalPlaces: baseDP, FXRate: fxRate,
		UseAccountBalance: mode == ValuationAccountBalance, Notes: notes,
		ValuationMode: mode, UnitPriceMicros: micros, PricePluginID: pluginID, PriceParamsJSON: paramsJSON,
		CategoryID: categoryID, CategoryName: catName, PriceUpdatedAt: priceUpdatedAt, PriceError: priceError,
	}, nil
}

// SetAccountAllocationMode sets an account's allocation mode (holdings_valued | ledger_remainder).
func (v *Vault) SetAccountAllocationMode(budgetID, accountID, mode string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	m := strings.ToLower(strings.TrimSpace(mode))
	if m != AllocModeHoldingsValued && m != AllocModeLedgerRemainder {
		return fmt.Errorf("invalid allocation mode %q (expected holdings_valued or ledger_remainder)", mode)
	}
	res, err := v.db.Exec(`UPDATE accounts SET allocation_mode = ? WHERE id = ? AND budget_id = ?`, m, strings.TrimSpace(accountID), strings.TrimSpace(budgetID))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("account not found")
	}
	return nil
}

// ---------------------------------------------------------------------------------------------
// Price fetcher plugins CRUD + dry-run
// ---------------------------------------------------------------------------------------------

// ListPriceFetchers returns all Starlark price fetchers for a budget.
func (v *Vault) ListPriceFetchers(budgetID string) ([]PriceFetcher, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	rows, err := v.db.Query(`SELECT id, budget_id, name, script, sort_order, created_at, updated_at FROM price_fetchers WHERE budget_id = ? ORDER BY sort_order ASC, lower(name) ASC, id ASC`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PriceFetcher, 0)
	for rows.Next() {
		var p PriceFetcher
		if err := rows.Scan(&p.ID, &p.BudgetID, &p.Name, &p.Script, &p.SortOrder, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SavePriceFetcher validates and creates or updates a price fetcher plugin.
func (v *Vault) SavePriceFetcher(budgetID, id, name, script string) (*PriceFetcher, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID, id, name = strings.TrimSpace(budgetID), strings.TrimSpace(id), strings.TrimSpace(name)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if name == "" {
		return nil, fmt.Errorf("price fetcher name is required")
	}
	if len(script) > 256*1024 {
		return nil, fmt.Errorf("script exceeds 256 KiB")
	}
	if err := parser.ValidatePriceFetcherScript(script); err != nil {
		return nil, err
	}
	var one int
	if err := v.db.QueryRow(`SELECT 1 FROM budgets WHERE id = ?`, budgetID).Scan(&one); err != nil {
		return nil, fmt.Errorf("budget not found")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if id == "" {
		id = uuid.NewString()
		var sortOrder int
		if err := v.db.QueryRow(`SELECT COALESCE(MAX(sort_order), -1) + 1 FROM price_fetchers WHERE budget_id = ?`, budgetID).Scan(&sortOrder); err != nil {
			return nil, err
		}
		if _, err := v.db.Exec(`INSERT INTO price_fetchers (id, budget_id, name, script, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, id, budgetID, name, script, sortOrder, now, now); err != nil {
			return nil, err
		}
		return &PriceFetcher{ID: id, BudgetID: budgetID, Name: name, Script: script, SortOrder: sortOrder, CreatedAt: now, UpdatedAt: now}, nil
	}
	var createdAt string
	var sortOrder int
	if err := v.db.QueryRow(`SELECT created_at, sort_order FROM price_fetchers WHERE id = ? AND budget_id = ?`, id, budgetID).Scan(&createdAt, &sortOrder); err != nil {
		return nil, fmt.Errorf("price fetcher not found")
	}
	if _, err := v.db.Exec(`UPDATE price_fetchers SET name = ?, script = ?, updated_at = ? WHERE id = ? AND budget_id = ?`, name, script, now, id, budgetID); err != nil {
		return nil, err
	}
	return &PriceFetcher{ID: id, BudgetID: budgetID, Name: name, Script: script, SortOrder: sortOrder, CreatedAt: createdAt, UpdatedAt: now}, nil
}

// DeletePriceFetcher deletes a price fetcher, refusing when holdings still reference it.
func (v *Vault) DeletePriceFetcher(budgetID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID, id = strings.TrimSpace(budgetID), strings.TrimSpace(id)
	if budgetID == "" || id == "" {
		return fmt.Errorf("budgetId and id are required")
	}
	var n int
	if err := v.db.QueryRow(`SELECT COUNT(*) FROM investment_holdings WHERE budget_id = ? AND price_plugin_id = ?`, budgetID, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("cannot delete price fetcher: %d holding(s) still use it", n)
	}
	res, err := v.db.Exec(`DELETE FROM price_fetchers WHERE id = ? AND budget_id = ?`, id, budgetID)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		return fmt.Errorf("price fetcher not found")
	}
	return nil
}

// TestPriceFetcher dry-runs a script (no vault writes). paramsJSON must be a JSON object or empty.
func (v *Vault) TestPriceFetcher(ctx context.Context, script, ticker, paramsJSON, currency string) (*PriceFetchTestResult, error) {
	return v.TestPriceFetcherWith(ctx, nil, script, ticker, paramsJSON, currency)
}

// TestPriceFetcherWith is TestPriceFetcher with an injectable HTTP client (tests).
func (v *Vault) TestPriceFetcherWith(ctx context.Context, client *http.Client, script, ticker, paramsJSON, currency string) (*PriceFetchTestResult, error) {
	params, err := parsePriceParams(paramsJSON)
	if err != nil {
		return &PriceFetchTestResult{Error: err.Error()}, nil
	}
	q, err := parser.RunPriceFetcher(ctx, script, strings.TrimSpace(ticker), params, strings.TrimSpace(currency), parser.PriceFetchOptions{Client: client})
	if err != nil {
		return &PriceFetchTestResult{Error: err.Error()}, nil
	}
	return &PriceFetchTestResult{OK: true, Price: q.Price, Currency: q.Currency}, nil
}

func parsePriceParams(paramsJSON string) (map[string]any, error) {
	paramsJSON = strings.TrimSpace(paramsJSON)
	if paramsJSON == "" {
		return map[string]any{}, nil
	}
	if len(paramsJSON) > 4096 {
		return nil, fmt.Errorf("params exceed 4096 bytes")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(paramsJSON), &obj); err != nil {
		return nil, fmt.Errorf("params must be a JSON object: %w", err)
	}
	if obj == nil {
		obj = map[string]any{}
	}
	return obj, nil
}

// ---------------------------------------------------------------------------------------------
// Real-time account market value (Net Worth)
// ---------------------------------------------------------------------------------------------

type accountMV struct {
	nativeMinor int64
	baseMinor   int64
}

// loadAccountMarketValues computes market value for open, off-budget, Holdings-Valued accounts whose holdings
// are priced (manual / live_ticker / price_plugin). On-budget accounts and accounts valued by an Account
// Balance or Budget Category holding are never overridden. Lock-free: callers supply a querier.
func loadAccountMarketValues(q sqlQuerier, budgetID, baseCurrency string, baseDP int, rates map[string]float64) (map[string]accountMV, error) {
	rows, err := q.Query(`
		SELECT h.account_id, h.currency_code, h.value_minor, h.units, h.unit_price_micros, h.valuation_mode,
		       a.currency_code
		FROM investment_holdings h
		JOIN accounts a ON a.id = h.account_id AND a.budget_id = h.budget_id
		WHERE h.budget_id = ? AND h.account_id != '' AND a.on_budget = 0 AND a.hidden = 0
		  AND a.allocation_mode = 'holdings_valued'
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type agg struct {
		native, base int64
		priced       int
		disqualified bool
	}
	accs := make(map[string]*agg)
	for rows.Next() {
		var accID, hCur, mode, accCur string
		var valMinor, micros int64
		var units float64
		if err := rows.Scan(&accID, &hCur, &valMinor, &units, &micros, &mode, &accCur); err != nil {
			return nil, err
		}
		a := accs[accID]
		if a == nil {
			a = &agg{}
			accs[accID] = a
		}
		if mode == ValuationAccountBalance || mode == ValuationCategoryAvailable {
			a.disqualified = true
			continue
		}
		if (mode == ValuationLiveTicker || mode == ValuationPricePlugin) && micros == 0 && valMinor == 0 {
			// Unpriced live/plugin holding on this account: fall back to ledger balance until all
			// live/plugin holdings have an initial price so Net Worth never drops prematurely.
			a.disqualified = true
			continue
		}
		if hCur == "" {
			hCur = accCur
		}
		if accCur == "" {
			accCur = baseCurrency
		}
		hdp := CurrencyDecimalPlaces(hCur)
		hv := calcHoldingValueMinor(units, micros, hdp, valMinor)
		hFX := liveRateForCurrency(rates, hCur, baseCurrency)
		a.base += ConvertMinorWithRate(hv, hdp, hFX, baseDP)
		if strings.EqualFold(hCur, accCur) {
			a.native += hv
		} else {
			accFX := liveRateForCurrency(rates, accCur, baseCurrency)
			if accFX > 0 {
				a.native += ConvertMinorWithRate(hv, hdp, hFX/accFX, CurrencyDecimalPlaces(accCur))
			}
		}
		a.priced++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]accountMV, len(accs))
	for id, a := range accs {
		if a.disqualified || a.priced == 0 || a.base <= 0 {
			continue
		}
		out[id] = accountMV{nativeMinor: a.native, baseMinor: a.base}
	}
	return out, nil
}

// applyMarketValueAdjustment returns the net-worth delta (market value base − live ledger base) across qualifying accounts.
func applyMarketValueAdjustment(mv map[string]accountMV, ledgerLiveBase map[string]int64) int64 {
	var adj int64
	for id, m := range mv {
		adj += m.baseMinor - ledgerLiveBase[id]
	}
	return adj
}

// reconcileCategoryHoldingsTx keeps Budget Category -> Cash holdings consistent when a category is deleted
// (target == "": holding is removed) or merged (re-pointed to target, or dropped when target already has one).
func reconcileCategoryHoldingsTx(tx *sql.Tx, budgetID, source, target string) error {
	var srcID string
	err := tx.QueryRow(`SELECT id FROM investment_holdings WHERE budget_id = ? AND category_id = ?`, budgetID, source).Scan(&srcID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if target != "" {
		var tgtID string
		if e := tx.QueryRow(`SELECT id FROM investment_holdings WHERE budget_id = ? AND category_id = ?`, budgetID, target).Scan(&tgtID); e == sql.ErrNoRows {
			_, err = tx.Exec(`UPDATE investment_holdings SET category_id = ? WHERE id = ?`, target, srcID)
			return err
		} else if e != nil {
			return e
		}
	}
	_, err = tx.Exec(`DELETE FROM investment_holdings WHERE id = ?`, srcID)
	return err
}
