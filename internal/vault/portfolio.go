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

// SaveInvestmentHoldingReq is the Schema v18 compatibility shim for the legacy holdings editor. Positions ARE the
// holdings, so it maps each legacy valuation mode onto the unified ledger:
//   - category_available: links the category to the asset class (categories.allocation_asset_class_id);
//   - account_balance: includes the account's primary cash position in the allocation (with class override);
//   - manual / live_ticker / price_plugin: upserts a shared security Asset and its (account, asset) Position,
//     posting a single 1-leg units adjustment so the position holds exactly req.Units.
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
	if req.ValueMinor > MaxMonetaryMilliunits || req.ValueMinor < -MaxMonetaryMilliunits {
		return nil, fmt.Errorf("valueMinor exceeds maximum allowed range")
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
	out := &InvestmentHolding{
		BudgetID: budgetID, AssetClassID: assetClassID, AssetClassName: clsName, AssetClassColor: clsColor,
		AssetClassKind: clsKind, Notes: notes, ValuationMode: mode, BaseDecimalPlaces: baseDP,
	}

	switch mode {
	case ValuationCategoryAvailable:
		if categoryID == "" {
			return nil, fmt.Errorf("categoryId is required for category_available valuation")
		}
		var catName, existingClassID string
		if err := tx.QueryRow(`SELECT name, allocation_asset_class_id FROM categories WHERE id = ? AND budget_id = ?`, categoryID, budgetID).Scan(&catName, &existingClassID); err != nil {
			return nil, fmt.Errorf("category not found in budget")
		}
		if id == "" && existingClassID != "" {
			return nil, fmt.Errorf("category %q is already mapped to an asset class", catName)
		}
		if oldCat, ok := strings.CutPrefix(id, "category:"); ok && oldCat != categoryID {
			if _, err := tx.Exec(`UPDATE categories SET allocation_asset_class_id = '' WHERE id = ? AND budget_id = ?`, oldCat, budgetID); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(`UPDATE categories SET allocation_asset_class_id = ? WHERE id = ? AND budget_id = ?`, assetClassID, categoryID, budgetID); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		out.ID = "category:" + categoryID
		out.Name, out.CategoryID, out.CategoryName = catName, categoryID, catName
		out.CurrencyCode, out.DecimalPlaces, out.FXRate = baseCurrency, baseDP, 1.0
		return out, nil

	case ValuationAccountBalance:
		if accountID == "" {
			return nil, fmt.Errorf("accountId is required for account_balance valuation")
		}
		var accName string
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&accName); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
		posID, _, code, kind, quoteCur, prec, _, perr := resolveAccountPrimaryPositionTx(tx, budgetID, accountID)
		if perr != nil || kind != AssetKindCash {
			return nil, fmt.Errorf("account %q has no cash position", accName)
		}
		var defClass string
		_ = tx.QueryRow(`SELECT ast.asset_class_id FROM positions p JOIN assets ast ON ast.id = p.asset_id WHERE p.id = ?`, posID).Scan(&defClass)
		override := assetClassID
		if override == defClass {
			override = ""
		}
		if _, err := tx.Exec(`UPDATE positions SET in_allocation = 1, asset_class_override_id = ? WHERE id = ?`, override, posID); err != nil {
			return nil, err
		}
		var qty int64
		_ = tx.QueryRow(`SELECT COALESCE(SUM(quantity_scaled), 0) FROM transactions WHERE budget_id = ? AND position_id = ?`, budgetID, posID).Scan(&qty)
		rates, err := LoadFXRatesMap(tx, baseCurrency)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		if quoteCur == "" {
			quoteCur = baseCurrency
		}
		qDP := CurrencyDecimalPlaces(quoteCur)
		out.ID, out.AccountID, out.AccountName, out.Name = posID, accountID, accName, accName+" · "+code
		out.CurrencyCode, out.DecimalPlaces, out.UseAccountBalance = quoteCur, qDP, true
		out.ValueMinor = positionMarketValueQuoteMinor(AssetKindCash, qty, prec, 1_000_000, qDP)
		out.FXRate = liveRateForCurrency(rates, quoteCur, baseCurrency)
		out.BaseValueMinor = ConvertMinorWithRate(out.ValueMinor, qDP, out.FXRate, baseDP)
		return out, nil
	}

	// manual | live_ticker | price_plugin -> security Asset + Position.
	switch mode {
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
		pluginID, paramsJSON = "", ""
	}

	// Editing an existing holding: resolve its position and keep it on the same account.
	existingAssetID := ""
	if id != "" {
		var posAccID, posKind string
		if err := tx.QueryRow(`
			SELECT p.account_id, p.asset_id, ast.kind FROM positions p JOIN assets ast ON ast.id = p.asset_id
			WHERE p.id = ? AND p.budget_id = ?
		`, id, budgetID).Scan(&posAccID, &existingAssetID, &posKind); err != nil || posKind != AssetKindSecurity {
			return nil, fmt.Errorf("investment holding not found")
		}
		accountID = posAccID
	}

	var accName string
	if accountID != "" {
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&accName); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
	} else {
		accName = "Unassigned Holdings"
		if err := tx.QueryRow(`SELECT id FROM accounts WHERE budget_id = ? AND name = ? ORDER BY sortable_index ASC LIMIT 1`, budgetID, accName).Scan(&accountID); err != nil {
			accountID = uuid.NewString()
			var maxSort int64
			_ = tx.QueryRow(`SELECT COALESCE(MAX(sortable_index), 0) FROM accounts WHERE budget_id = ?`, budgetID).Scan(&maxSort)
			if _, err := tx.Exec(`
				INSERT INTO accounts (id, budget_id, name, account_type, hidden, sortable_index, note)
				VALUES (?, ?, ?, 'InvestmentAccount', 0, ?, '')
			`, accountID, budgetID, accName, maxSort+1000); err != nil {
				return nil, err
			}
		}
	}

	if currencyCode == "" {
		if _, _, _, _, accCur, _, _, perr := resolveAccountPrimaryPositionTx(tx, budgetID, accountID); perr == nil && accCur != "" {
			currencyCode = accCur
		} else {
			currencyCode = baseCurrency
		}
	}
	currencyCode, err = NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return nil, err
	}
	if err := EnsureFXRateTx(tx, currencyCode, baseCurrency); err != nil {
		return nil, err
	}
	dp := CurrencyDecimalPlaces(currencyCode)

	micros := req.UnitPriceMicros
	if micros == 0 && req.UnitPriceMinor > 0 {
		micros = microsFromMinor(req.UnitPriceMinor, dp)
	}
	const secPrec = 6
	targetUnits := units
	if targetUnits == 0 && req.ValueMinor != 0 {
		// Value-only manual holding: 1.000000 unit priced at valueMinor so units x price == valueMinor exactly.
		targetUnits = 1
		micros = microsFromMinor(req.ValueMinor, dp)
	}

	// Resolve or create the shared security Asset (reusing an existing asset only if accountID does not already hold it).
	assetID := existingAssetID
	if assetID == "" {
		var found string
		if ticker != "" {
			_ = tx.QueryRow(`
				SELECT a.id FROM assets a
				WHERE a.budget_id = ? AND a.kind = 'security' AND upper(a.ticker) = upper(?) AND upper(a.quote_currency) = ?
				  AND NOT EXISTS (SELECT 1 FROM positions p WHERE p.account_id = ? AND p.asset_id = a.id)
				ORDER BY a.id LIMIT 1
			`, budgetID, ticker, currencyCode, accountID).Scan(&found)
		}
		if found == "" {
			_ = tx.QueryRow(`
				SELECT a.id FROM assets a
				WHERE a.budget_id = ? AND a.kind = 'security' AND lower(a.name) = lower(?) AND upper(a.quote_currency) = ?
				  AND NOT EXISTS (SELECT 1 FROM positions p WHERE p.account_id = ? AND p.asset_id = a.id)
				ORDER BY a.id LIMIT 1
			`, budgetID, name, currencyCode, accountID).Scan(&found)
		}
		assetID = found
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if assetID == "" {
		baseCode := sanitizeAssetCode(ticker)
		if ticker == "" {
			baseCode = sanitizeAssetCode(name)
		}
		code := baseCode
		for suffix := 2; ; suffix++ {
			var cnt int
			_ = tx.QueryRow(`SELECT COUNT(*) FROM assets WHERE budget_id = ? AND upper(code) = ?`, budgetID, strings.ToUpper(code)).Scan(&cnt)
			if cnt == 0 {
				break
			}
			code = fmt.Sprintf("%s-%d", baseCode, suffix)
		}
		assetID = uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO assets (
				id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
				ticker, valuation_mode, unit_price_micros, price_plugin_id, price_params_json,
				price_updated_at, price_error, notes
			) VALUES (?, ?, ?, ?, 'security', ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?)
		`, assetID, budgetID, code, name, currencyCode, secPrec, assetClassID, ticker, mode, micros, pluginID, paramsJSON, notes); err != nil {
			return nil, err
		}
	} else {
		var prevMode, prevTicker, prevPlugin, prevParams string
		var prevMicros int64
		if err := tx.QueryRow(`SELECT valuation_mode, ticker, price_plugin_id, price_params_json, unit_price_micros FROM assets WHERE id = ?`, assetID).
			Scan(&prevMode, &prevTicker, &prevPlugin, &prevParams, &prevMicros); err != nil {
			return nil, err
		}
		if micros == 0 {
			micros = prevMicros
		}
		resetPrice := prevMode != mode || prevTicker != ticker || prevPlugin != pluginID || prevParams != paramsJSON
		q := `UPDATE assets SET name = ?, ticker = ?, asset_class_id = ?, quote_currency = ?, valuation_mode = ?,
		             unit_price_micros = ?, price_plugin_id = ?, price_params_json = ?, notes = ?`
		if resetPrice {
			q += `, price_updated_at = '', price_error = ''`
		}
		if _, err := tx.Exec(q+` WHERE id = ?`, name, ticker, assetClassID, currencyCode, mode, micros, pluginID, paramsJSON, notes, assetID); err != nil {
			return nil, err
		}
	}
	var prec int
	var priceUpdatedAt, priceError string
	if err := tx.QueryRow(`SELECT precision, price_updated_at, price_error FROM assets WHERE id = ?`, assetID).Scan(&prec, &priceUpdatedAt, &priceError); err != nil {
		return nil, err
	}
	if micros > 0 {
		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO asset_prices (asset_id, date, price_micros, rate, quote_currency, source, updated_at)
			VALUES (?, ?, ?, 0, ?, 'manual', ?)
		`, assetID, time.Now().Format("2006-01-02"), micros, currencyCode, now); err != nil {
			return nil, err
		}
	}

	// Resolve or create the (account, asset) Position.
	posID := id
	if posID == "" {
		if err := tx.QueryRow(`SELECT id FROM positions WHERE account_id = ? AND asset_id = ?`, accountID, assetID).Scan(&posID); err != nil {
			posID = uuid.NewString()
			var sortIdx int64
			_ = tx.QueryRow(`SELECT COALESCE(MAX(sortable_index), -1) + 1 FROM positions WHERE account_id = ?`, accountID).Scan(&sortIdx)
			if _, err := tx.Exec(`
				INSERT INTO positions (id, budget_id, account_id, asset_id, on_budget, in_allocation, asset_class_override_id, hidden, sortable_index, note)
				VALUES (?, ?, ?, ?, 0, 1, '', 0, ?, ?)
			`, posID, budgetID, accountID, assetID, sortIdx, notes); err != nil {
				return nil, err
			}
			if err := syncAccountTransferPayeeNamesTx(tx, budgetID, accountID, accName); err != nil {
				return nil, err
			}
		}
	}
	if _, err := tx.Exec(`UPDATE positions SET in_allocation = 1, asset_class_override_id = '' WHERE id = ?`, posID); err != nil {
		return nil, err
	}
	// Legacy "holdings_valued" default: once an account carries holdings, its cash is excluded from the allocation
	// unless the account opted into "ledger_remainder" via SetAccountAllocationMode afterwards.
	if id == "" {
		if _, err := tx.Exec(`
			UPDATE positions SET in_allocation = 0
			WHERE budget_id = ? AND account_id = ? AND on_budget = 0
			  AND asset_id IN (SELECT id FROM assets WHERE budget_id = ? AND kind = 'cash')
			  AND NOT EXISTS (SELECT 1 FROM positions p2 JOIN assets a2 ON a2.id = p2.asset_id
			                  WHERE p2.account_id = positions.account_id AND a2.kind = 'security' AND p2.id != ?)
		`, budgetID, accountID, budgetID, posID); err != nil {
			return nil, err
		}
	}

	// Post one 1-leg units adjustment so the position holds exactly targetUnits.
	rates, err := LoadFXRatesMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}
	fx := liveRateForCurrency(rates, currencyCode, baseCurrency)
	targetQty := int64(math.RoundToEven(targetUnits * assetScaleFactor(prec)))
	var curQty int64
	var onBInt int
	_ = tx.QueryRow(`SELECT COALESCE(SUM(quantity_scaled), 0) FROM transactions WHERE budget_id = ? AND position_id = ?`, budgetID, posID).Scan(&curQty)
	_ = tx.QueryRow(`SELECT on_budget FROM positions WHERE id = ?`, posID).Scan(&onBInt)
	if delta := targetQty - curQty; delta != 0 {
		quoteMinor := positionMarketValueQuoteMinor(AssetKindSecurity, delta, prec, micros, dp)
		baseMinor := ConvertMinorWithRate(quoteMinor, dp, fx, baseDP)
		catID := ""
		if onBInt != 0 {
			catID = CatImmediateIncome
		}
		payeeID, err := ensurePayeeTx(tx, budgetID, "Reconciliation Balance Adjustment")
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date,
				amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
				base_amount_minor, base_decimal_places, payee_id, category_id, memo,
				cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate, fx_rate, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?, ?, ?, ?, 'Holding units adjustment', 'Cleared', '', '', '', '', 1.0, ?, '', '')
		`, uuid.NewString(), budgetID, accountID, posID, time.Now().Format("2006-01-02"),
			prec, delta, micros, baseMinor, baseDP, payeeID, catID, fx); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	out.ID, out.AccountID, out.AccountName, out.Name, out.Ticker = posID, accountID, accName, name, ticker
	out.CurrencyCode, out.DecimalPlaces = currencyCode, dp
	out.Units = float64(targetQty) / assetScaleFactor(prec)
	out.UnitPriceMicros = micros
	out.UnitPriceMinor = minorFromMicros(micros, dp)
	out.ValueMinor = positionMarketValueQuoteMinor(AssetKindSecurity, targetQty, prec, micros, dp)
	out.FXRate = fx
	out.BaseValueMinor = ConvertMinorWithRate(out.ValueMinor, dp, fx, baseDP)
	out.PricePluginID, out.PriceParamsJSON = pluginID, paramsJSON
	out.PriceUpdatedAt, out.PriceError = priceUpdatedAt, priceError
	return out, nil
}

// SetAccountAllocationMode is the Schema v18 compatibility shim for the retired per-account allocation mode:
// "ledger_remainder" includes the account's cash positions (uninvested cash) in the allocation, while
// "holdings_valued" excludes them so only the account's security positions count.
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
	budgetID, accountID = strings.TrimSpace(budgetID), strings.TrimSpace(accountID)
	var one int
	if err := v.db.QueryRow(`SELECT 1 FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&one); err != nil {
		return fmt.Errorf("account not found")
	}
	inAlloc := 0
	if m == AllocModeLedgerRemainder {
		inAlloc = 1
	}
	_, err := v.db.Exec(`
		UPDATE positions SET in_allocation = ?
		WHERE budget_id = ? AND account_id = ?
		  AND asset_id IN (SELECT id FROM assets WHERE budget_id = ? AND kind = 'cash')
	`, inAlloc, budgetID, accountID, budgetID)
	return err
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
	if err := v.db.QueryRow(`SELECT COUNT(*) FROM assets WHERE budget_id = ? AND price_plugin_id = ?`, budgetID, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("cannot delete price fetcher: %d asset(s) still use it", n)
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
		return &PriceFetchTestResult{Error: err.Error()}, nil //nolint:nilerr // structured RPC result carries validation error
	}
	q, err := parser.RunPriceFetcher(ctx, script, strings.TrimSpace(ticker), params, strings.TrimSpace(currency), parser.PriceFetchOptions{Client: client})
	if err != nil {
		return &PriceFetchTestResult{Error: err.Error()}, nil //nolint:nilerr // structured RPC result carries fetch error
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

// reconcileCategoryHoldingsTx keeps Budget Category -> Asset Class links consistent when a category is deleted
// (target == "": the link disappears with the category) or merged (the link moves to target unless target has one).
func reconcileCategoryHoldingsTx(tx *sql.Tx, budgetID, source, target string) error {
	if target == "" {
		return nil
	}
	_, err := tx.Exec(`
		UPDATE categories
		SET allocation_asset_class_id = (SELECT c2.allocation_asset_class_id FROM categories c2 WHERE c2.id = ? AND c2.budget_id = ?)
		WHERE id = ? AND budget_id = ? AND allocation_asset_class_id = ''
	`, source, budgetID, target, budgetID)
	return err
}
