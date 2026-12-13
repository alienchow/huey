package vault

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// sanitizeAssetCode builds a clean uppercase asset code from a ticker or holding name.
func sanitizeAssetCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if unicode.IsSpace(r) && b.Len() > 0 {
			b.WriteByte('-')
		}
		if b.Len() >= 24 {
			break
		}
	}
	code := strings.Trim(b.String(), "-_.")
	if code == "" {
		code = "ASSET"
	}
	return code
}

// EnsureCashAssetTx ensures a kind='cash' Asset exists in budgetID for currencyCode and returns its ID.
func EnsureCashAssetTx(tx *sql.Tx, budgetID, currencyCode, cashClassID string) (string, error) {
	return ensureCashAssetTx(tx, budgetID, currencyCode, cashClassID)
}

// ensureCashAssetTx ensures a kind='cash' Asset exists in budgetID for currencyCode and returns its ID (Schema v20).
func ensureCashAssetTx(tx *sql.Tx, budgetID, currencyCode, cashClassID string) (string, error) {
	cc := strings.ToUpper(strings.TrimSpace(currencyCode))
	if cc == "" {
		cc = "USD"
	}
	if strings.TrimSpace(cashClassID) == "" {
		cashClassID = findCashClassID(tx, budgetID)
	}
	var existingID, existingClassID string
	err := tx.QueryRow(`SELECT id, asset_class_id FROM assets WHERE budget_id = ? AND upper(code) = ? LIMIT 1`, budgetID, cc).Scan(&existingID, &existingClassID)
	if err == nil && existingID != "" {
		if existingClassID == "" && cashClassID != "" {
			_, _ = tx.Exec(`UPDATE assets SET asset_class_id = ? WHERE id = ?`, cashClassID, existingID)
		}
		return existingID, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	id := uuid.NewString()
	dp := CurrencyDecimalPlaces(cc)
	if _, err := tx.Exec(`
		INSERT INTO assets (
			id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
			ticker, valuation_mode, unit_price_int, unit_price_scale, price_plugin_id, price_params_json, price_updated_at, price_error, notes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', 'manual', '1000000', 6, '', '', '', '', '')
	`, id, budgetID, cc, cc, AssetKindCash, cc, dp, cashClassID); err != nil {
		return "", err
	}
	return id, nil
}

// ensureCashAssetV18Tx is used exclusively during pre-v18 -> v18 migration before v19/v20 columns exist.
func ensureCashAssetV18Tx(tx *sql.Tx, budgetID, currencyCode, cashClassID string) (string, error) {
	cc := strings.ToUpper(strings.TrimSpace(currencyCode))
	if cc == "" {
		cc = "USD"
	}
	if strings.TrimSpace(cashClassID) == "" {
		cashClassID = findCashClassID(tx, budgetID)
	}
	var existingID, existingClassID string
	err := tx.QueryRow(`SELECT id, asset_class_id FROM assets WHERE budget_id = ? AND upper(code) = ? LIMIT 1`, budgetID, cc).Scan(&existingID, &existingClassID)
	if err == nil && existingID != "" {
		if existingClassID == "" && cashClassID != "" {
			_, _ = tx.Exec(`UPDATE assets SET asset_class_id = ? WHERE id = ?`, cashClassID, existingID)
		}
		return existingID, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	id := uuid.NewString()
	dp := CurrencyDecimalPlaces(cc)
	if _, err := tx.Exec(`
		INSERT INTO assets (
			id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
			ticker, valuation_mode, unit_price_micros, price_plugin_id, price_params_json, price_updated_at, price_error, notes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', 'manual', 1000000, '', '', '', '', '')
	`, id, budgetID, cc, cc, AssetKindCash, cc, dp, cashClassID); err != nil {
		return "", err
	}
	return id, nil
}

// migrateToSchemaV18 upgrades any pre-v18 vault to the Multi-Asset Unified Ledger (Schema v18)
// inside a single atomic SQLite transaction with zero Net Worth or Budget drift.
func (v *Vault) migrateToSchemaV18(currentSchema string) error {
	if currentSchema == "18" || currentSchema == "19" || currentSchema == "20" || currentSchema == SchemaVersion {
		return nil
	}
	// If transactions already uses v20 amount_int (e.g., downgraded-version test on a v20 DB), skip v18 legacy backfill.
	if hasTxAmt, _ := columnExists(v.db, "transactions", "amount"); !hasTxAmt {
		if hasTxAmtInt, _ := columnExists(v.db, "transactions", "amount_int"); hasTxAmtInt {
			return nil
		}
	}
	if hasAssetMicros, _ := columnExists(v.db, "assets", "unit_price_micros"); !hasAssetMicros {
		if hasAssetPriceInt, _ := columnExists(v.db, "assets", "unit_price_int"); hasAssetPriceInt {
			return nil
		}
	}

	// Disable foreign key checks during the accounts table rebuild, then re-enable afterward.
	if _, err := v.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, _ = v.db.Exec(`PRAGMA foreign_keys = ON`)
	}()

	hasAccCurrency, _ := columnExists(v.db, "accounts", "currency_code")
	hasAccOnBudget, _ := columnExists(v.db, "accounts", "on_budget")
	hasAccAllocMode, _ := columnExists(v.db, "accounts", "allocation_mode")
	hasHoldingsTable, _ := tableExists(v.db, "investment_holdings")

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339)
	migDate := time.Now().Format("2006-01-02")

	// 1. Load all budgets.
	type budRow struct {
		id, currency string
	}
	bRows, err := tx.Query(`SELECT id, currency_code FROM budgets ORDER BY created_at ASC`)
	if err != nil {
		return err
	}
	defer bRows.Close()
	var budgets []budRow
	for bRows.Next() {
		var br budRow
		if err := bRows.Scan(&br.id, &br.currency); err != nil {
			bRows.Close()
			return err
		}
		if br.currency == "" {
			br.currency = "USD"
		}
		budgets = append(budgets, br)
	}
	if err := bRows.Err(); err != nil {
		bRows.Close()
		return err
	}
	bRows.Close()

	// Preload all fx_rates currency codes.
	var fxCurrencies []string
	fxRows, err := tx.Query(`SELECT currency_code FROM fx_rates`)
	if err == nil {
		defer fxRows.Close()
		for fxRows.Next() {
			var cc string
			if fxRows.Scan(&cc) == nil && strings.TrimSpace(cc) != "" {
				fxCurrencies = append(fxCurrencies, strings.ToUpper(strings.TrimSpace(cc)))
			}
		}
		if err := fxRows.Err(); err != nil {
			return err
		}
		fxRows.Close()
	}

	for _, bud := range budgets {
		baseCurrency := strings.ToUpper(strings.TrimSpace(bud.currency))
		if baseCurrency == "" {
			baseCurrency = "USD"
		}
		baseDP := CurrencyDecimalPlaces(baseCurrency)
		fxRates, err := LoadFXRatesMap(tx, baseCurrency)
		if err != nil {
			return err
		}

		// Find the budget's Cash asset class (if any).
		cashClassID := findCashClassID(tx, bud.id)

		// Seed cash assets for baseCurrency + all tracked fx_rates currencies, plus initial daily asset_prices FX snapshots.
		if baseAssetID, err := ensureCashAssetV18Tx(tx, bud.id, baseCurrency, cashClassID); err != nil {
			return err
		} else {
			_, _ = tx.Exec(`
				INSERT OR IGNORE INTO asset_prices (asset_id, date, price_micros, rate, quote_currency, source, updated_at)
				VALUES (?, ?, 1000000, 1.0, ?, 'migration', ?)
			`, baseAssetID, migDate, baseCurrency, now)
		}
		for _, cc := range fxCurrencies {
			cashID, err := ensureCashAssetV18Tx(tx, bud.id, cc, cashClassID)
			if err != nil {
				return err
			}
			if rate := liveRateForCurrency(fxRates, cc, baseCurrency); rate > 0 {
				_, _ = tx.Exec(`
					INSERT OR IGNORE INTO asset_prices (asset_id, date, price_micros, rate, quote_currency, source, updated_at)
					VALUES (?, ?, 1000000, ?, ?, 'migration', ?)
				`, cashID, migDate, rate, baseCurrency, now)
			}
		}

		// Load legacy accounts for this budget.
		type legacyAcc struct {
			id, name, accType, currency, note, allocMode string
			onBudget, hidden                             bool
			sortIdx                                      int64
		}
		accQuery := `SELECT id, name, account_type, hidden, sortable_index, note`
		if hasAccCurrency {
			accQuery += `, currency_code`
		} else {
			accQuery += `, ''`
		}
		if hasAccOnBudget {
			accQuery += `, on_budget`
		} else {
			accQuery += `, 1`
		}
		if hasAccAllocMode {
			accQuery += `, allocation_mode`
		} else {
			accQuery += `, 'holdings_valued'`
		}
		accQuery += ` FROM accounts WHERE budget_id = ? ORDER BY sortable_index ASC, name ASC`

		aRows, err := tx.Query(accQuery, bud.id)
		if err != nil {
			return err
		}
		defer aRows.Close()
		var accounts []legacyAcc
		for aRows.Next() {
			var a legacyAcc
			if err := aRows.Scan(&a.id, &a.name, &a.accType, &a.hidden, &a.sortIdx, &a.note, &a.currency, &a.onBudget, &a.allocMode); err != nil {
				aRows.Close()
				return err
			}
			if strings.TrimSpace(a.currency) == "" {
				a.currency = baseCurrency
			} else {
				a.currency = strings.ToUpper(strings.TrimSpace(a.currency))
			}
			if a.allocMode == "" {
				a.allocMode = AllocModeHoldingsValued
			}
			accounts = append(accounts, a)
		}
		if err := aRows.Err(); err != nil {
			aRows.Close()
			return err
		}
		aRows.Close()

		// Load legacy investment_holdings if table exists.
		type legacyHolding struct {
			id, accID, name, ticker, classID, currency, notes string
			valMode, pluginID, paramsJSON, catID              string
			priceUpdatedAt, priceError                        string
			valMinor, unitPriceMicros                         int64
			dp                                                int
			units                                             float64
		}
		accBalanceHolding := make(map[string]legacyHolding)
		secHoldingsByAcc := make(map[string][]legacyHolding)
		var unlinkedHoldings []legacyHolding

		if hasHoldingsTable {
			hRows, err := tx.Query(`
				SELECT id, account_id, name, ticker, asset_class_id, currency_code,
				       value_minor, decimal_places, units, unit_price_micros, notes,
				       valuation_mode, price_plugin_id, price_params_json, category_id,
				       price_updated_at, price_error
				FROM investment_holdings
				WHERE budget_id = ?
				ORDER BY rowid ASC
			`, bud.id)
			if err != nil {
				return err
			}
			defer hRows.Close()
			var allHoldings []legacyHolding
			for hRows.Next() {
				var h legacyHolding
				if err := hRows.Scan(
					&h.id, &h.accID, &h.name, &h.ticker, &h.classID, &h.currency,
					&h.valMinor, &h.dp, &h.units, &h.unitPriceMicros, &h.notes,
					&h.valMode, &h.pluginID, &h.paramsJSON, &h.catID,
					&h.priceUpdatedAt, &h.priceError,
				); err != nil {
					hRows.Close()
					return err
				}
				if strings.TrimSpace(h.currency) == "" {
					h.currency = baseCurrency
				} else {
					h.currency = strings.ToUpper(strings.TrimSpace(h.currency))
				}
				allHoldings = append(allHoldings, h)
			}
			if err := hRows.Err(); err != nil {
				hRows.Close()
				return err
			}
			hRows.Close()

			for _, h := range allHoldings {
				// Seed cash asset for holding currency.
				if _, err := ensureCashAssetV18Tx(tx, bud.id, h.currency, cashClassID); err != nil {
					return err
				}
				switch h.valMode {
				case ValuationCategoryAvailable:
					if h.catID != "" && h.classID != "" {
						if _, err := tx.Exec(`UPDATE categories SET allocation_asset_class_id = ? WHERE id = ? AND budget_id = ?`, h.classID, h.catID, bud.id); err != nil {
							return err
						}
					}
				case ValuationAccountBalance:
					if h.accID != "" {
						accBalanceHolding[h.accID] = h
					}
				default:
					if h.accID != "" {
						secHoldingsByAcc[h.accID] = append(secHoldingsByAcc[h.accID], h)
					} else {
						unlinkedHoldings = append(unlinkedHoldings, h)
					}
				}
			}
		}

		// Helper to create or reuse a security Asset for a legacy holding.
		secAssetByTickerCur := make(map[string]string)
		ensureSecurityAsset := func(h legacyHolding) (assetID string, qtyScaled int64, priceMicros int64, err error) {
			hDP := CurrencyDecimalPlaces(h.currency)
			const secPrec = 6
			switch {
			case h.units > 0 && h.unitPriceMicros > 0:
				qtyScaled = int64(math.RoundToEven(h.units * 1e6))
				priceMicros = h.unitPriceMicros
			case h.units > 0 && h.valMinor > 0:
				// Units with a stored value but no price: derive the per-unit price, nudging by +/-1 micro so
				// units x price reproduces the legacy value_minor exactly; else value it as 1.000000 unit.
				qtyScaled = int64(math.RoundToEven(h.units * 1e6))
				derived := int64(math.RoundToEven((float64(h.valMinor) / pow10Int(hDP)) / h.units * 1e6))
				priceMicros = 0
				for _, cand := range []int64{derived, derived - 1, derived + 1} {
					if cand > 0 && positionMarketValueQuoteMinor(AssetKindSecurity, qtyScaled, secPrec, cand, hDP) == h.valMinor {
						priceMicros = cand
						break
					}
				}
				if priceMicros == 0 {
					qtyScaled = 1_000_000
					priceMicros = microsFromMinor(h.valMinor, hDP)
				}
			case h.units > 0:
				// Unpriced live/plugin holding: keep the exact units; the first price refresh values it.
				qtyScaled = int64(math.RoundToEven(h.units * 1e6))
			case h.valMinor != 0:
				// Value-only manual holding: 1.000000 unit priced at valueMinor so units * price == valueMinor identically.
				qtyScaled = 1_000_000
				priceMicros = microsFromMinor(h.valMinor, hDP)
			}

			normTicker := strings.ToUpper(strings.TrimSpace(h.ticker))
			if normTicker != "" {
				// Deduplicate shared assets by (ticker, currency, price) so every position keeps its exact legacy value.
				key := fmt.Sprintf("%s|%s|%d", normTicker, h.currency, priceMicros)
				if existing, ok := secAssetByTickerCur[key]; ok {
					return existing, qtyScaled, priceMicros, nil
				}
			}

			baseCode := sanitizeAssetCode(normTicker)
			if normTicker == "" {
				baseCode = sanitizeAssetCode(h.name)
			}
			// Ensure unique code in budget (never collide with cash codes or other securities).
			code := baseCode
			for suffix := 2; ; suffix++ {
				var cnt int
				_ = tx.QueryRow(`SELECT COUNT(*) FROM assets WHERE budget_id = ? AND upper(code) = ?`, bud.id, strings.ToUpper(code)).Scan(&cnt)
				if cnt == 0 {
					break
				}
				code = fmt.Sprintf("%s-%d", baseCode, suffix)
			}

			valMode := h.valMode
			if valMode == "" || valMode == ValuationAccountBalance || valMode == ValuationCategoryAvailable {
				valMode = ValuationManual
			}
			assetID = uuid.NewString()
			if _, err := tx.Exec(`
				INSERT INTO assets (
					id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
					ticker, valuation_mode, unit_price_micros, price_plugin_id, price_params_json,
					price_updated_at, price_error, notes
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, assetID, bud.id, code, h.name, AssetKindSecurity, h.currency, secPrec, h.classID,
				h.ticker, valMode, priceMicros, h.pluginID, h.paramsJSON, h.priceUpdatedAt, h.priceError, h.notes); err != nil {
				return "", 0, 0, err
			}
			if normTicker != "" {
				secAssetByTickerCur[fmt.Sprintf("%s|%s|%d", normTicker, h.currency, priceMicros)] = assetID
			}
			if priceMicros > 0 {
				if _, err := tx.Exec(`
					INSERT OR REPLACE INTO asset_prices (asset_id, date, price_micros, rate, quote_currency, source, updated_at)
					VALUES (?, ?, ?, 0, ?, 'migration', ?)
				`, assetID, migDate, priceMicros, h.currency, now); err != nil {
					return "", 0, 0, err
				}
			}
			return assetID, qtyScaled, priceMicros, nil
		}

		primaryPosByAcc := make(map[string]string, len(accounts))

		for _, acc := range accounts {
			cashAssetID, err := ensureCashAssetV18Tx(tx, bud.id, acc.currency, cashClassID)
			if err != nil {
				return err
			}
			accDP := CurrencyDecimalPlaces(acc.currency)
			accFX := liveRateForCurrency(fxRates, acc.currency, baseCurrency)

			secList := secHoldingsByAcc[acc.id]
			inAlloc := 0
			overrideClass := ""
			if bh, ok := accBalanceHolding[acc.id]; ok {
				inAlloc = 1
				if bh.classID != cashClassID {
					overrideClass = bh.classID
				}
			} else if !acc.onBudget && len(secList) > 0 && acc.allocMode == AllocModeLedgerRemainder {
				// Preserve exact pre-v18 Asset Allocation membership: only accounts explicitly included via
				// an account_balance holding or brokerage ledger_remainder carry in_allocation = 1 on migration.
				inAlloc = 1
			}
			onBudgetInt := 0
			if acc.onBudget {
				onBudgetInt = 1
			}
			hiddenInt := 0
			if acc.hidden {
				hiddenInt = 1
			}

			var cashPosID string
			posErr := tx.QueryRow(`SELECT id FROM positions WHERE account_id = ? AND asset_id = ? LIMIT 1`, acc.id, cashAssetID).Scan(&cashPosID)
			if posErr == sql.ErrNoRows {
				cashPosID = uuid.NewString()
				if _, err := tx.Exec(`
					INSERT INTO positions (
						id, budget_id, account_id, asset_id, on_budget, in_allocation,
						asset_class_override_id, hidden, sortable_index, note
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				`, cashPosID, bud.id, acc.id, cashAssetID, onBudgetInt, inAlloc, overrideClass, hiddenInt, acc.sortIdx, acc.note); err != nil {
					return err
				}
			} else if posErr != nil {
				return posErr
			}
			primaryPosByAcc[acc.id] = cashPosID

			// Move 100% of existing transactions, scheduled_transactions, and import_parsers onto cashPosID.
			if _, err := tx.Exec(`
				UPDATE transactions
				SET position_id = ?, quantity_scaled = amount_minor
				WHERE budget_id = ? AND account_id = ? AND position_id = ''
			`, cashPosID, bud.id, acc.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				UPDATE scheduled_transactions
				SET position_id = ?
				WHERE budget_id = ? AND account_id = ? AND position_id = ''
			`, cashPosID, bud.id, acc.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				UPDATE import_parsers
				SET position_id = ?
				WHERE budget_id = ? AND account_id = ? AND position_id = ''
			`, cashPosID, bud.id, acc.id); err != nil {
				return err
			}

			// Migrate linked security holdings on this brokerage account.
			if len(secList) > 0 {
				var ledgerMinor int64
				_ = tx.QueryRow(`SELECT COALESCE(SUM(quantity_scaled), 0) FROM transactions WHERE position_id = ?`, cashPosID).Scan(&ledgerMinor)

				// Reproduce the pre-v18 Net Worth rule for this account exactly: open, off-budget, Holdings-Valued
				// accounts whose holdings are all priced were valued at Sum(holdings market value); every other
				// account (on-budget, hidden, ledger_remainder, unpriced live/plugin holdings) was valued at its ledger.
				mvValued := !acc.onBudget && !acc.hidden && acc.allocMode != AllocModeLedgerRemainder
				if _, ok := accBalanceHolding[acc.id]; ok {
					mvValued = false
				}
				var legacyMVBase int64
				priced := 0
				for _, h := range secList {
					if (h.valMode == ValuationLiveTicker || h.valMode == ValuationPricePlugin) && h.unitPriceMicros == 0 && h.valMinor == 0 {
						mvValued = false
						continue
					}
					hdp := CurrencyDecimalPlaces(h.currency)
					hv := calcHoldingValueMinor(h.units, h.unitPriceMicros, hdp, h.valMinor)
					legacyMVBase += ConvertMinorWithRate(hv, hdp, liveRateForCurrency(fxRates, h.currency, baseCurrency), baseDP)
					priced++
				}
				if priced == 0 || legacyMVBase <= 0 {
					mvValued = false
				}

				type preparedSec struct {
					h           legacyHolding
					assetID     string
					posID       string
					code        string
					qtyScaled   int64
					priceMicros int64
					hAccMinor   int64
					hBaseMinor  int64
				}
				prepared := make([]preparedSec, 0, len(secList))
				var totalHAccMinor int64
				for idx, h := range secList {
					secAssetID, qtyScaled, priceMicros, err := ensureSecurityAsset(h)
					if err != nil {
						return err
					}
					// If two legacy holdings in the same account deduplicated to the same asset, reuse its position.
					var secPosID string
					err = tx.QueryRow(`SELECT id FROM positions WHERE account_id = ? AND asset_id = ?`, acc.id, secAssetID).Scan(&secPosID)
					if errors.Is(err, sql.ErrNoRows) {
						secPosID = uuid.NewString()
						var assetDefClass string
						_ = tx.QueryRow(`SELECT asset_class_id FROM assets WHERE id = ?`, secAssetID).Scan(&assetDefClass)
						posOverride := ""
						if h.classID != "" && h.classID != assetDefClass {
							posOverride = h.classID
						}
						// Security positions inherit the account's budget scope so the 2-leg conversion of an
						// on-budget brokerage's cash moves frozen book value 1:1 (zero ToBeBudgeted drift).
						if _, err := tx.Exec(`
							INSERT INTO positions (
								id, budget_id, account_id, asset_id, on_budget, in_allocation,
								asset_class_override_id, hidden, sortable_index, note
							) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?)
						`, secPosID, bud.id, acc.id, secAssetID, onBudgetInt, posOverride, hiddenInt, acc.sortIdx+int64(idx+1), h.notes); err != nil {
							return err
						}
					} else if err != nil {
						return err
					}

					hDP := CurrencyDecimalPlaces(h.currency)
					hQuoteMinor := positionMarketValueQuoteMinor(AssetKindSecurity, qtyScaled, 6, priceMicros, hDP)
					hFX := liveRateForCurrency(fxRates, h.currency, baseCurrency)
					hBaseMinor := ConvertMinorWithRate(hQuoteMinor, hDP, hFX, baseDP)
					var hAccMinor int64
					if strings.EqualFold(h.currency, acc.currency) {
						hAccMinor = hQuoteMinor
					} else if accFX > 0 {
						hAccMinor = ConvertMinorWithRate(hQuoteMinor, hDP, hFX/accFX, accDP)
					}
					var secCode string
					_ = tx.QueryRow(`SELECT code FROM assets WHERE id = ?`, secAssetID).Scan(&secCode)
					if qtyScaled != 0 {
						totalHAccMinor += hAccMinor
					}
					prepared = append(prepared, preparedSec{
						h: h, assetID: secAssetID, posID: secPosID, code: secCode,
						qtyScaled: qtyScaled, priceMicros: priceMicros,
						hAccMinor: hAccMinor, hBaseMinor: hBaseMinor,
					})
				}

				// Cash leg per holding:
				//   - market-valued accounts: distribute 100% of the ledger proportionally so Brokerage · Cash nets
				//     to exactly 0 and Net Worth == Sum(holdings market value), as before;
				//   - ledger-valued accounts: move exactly each holding's market value (Brokerage · Cash may go
				//     negative) so Net Worth == ledger balance, as before.
				legCash := make([]int64, len(prepared))
				if mvValued && ledgerMinor != 0 {
					lastIdx := -1
					for i, ps := range prepared {
						if ps.qtyScaled != 0 {
							lastIdx = i
						}
					}
					remCash := ledgerMinor
					for i, ps := range prepared {
						if ps.qtyScaled == 0 {
							continue
						}
						if i == lastIdx {
							legCash[i] = remCash
						} else if totalHAccMinor != 0 {
							legCash[i] = int64(math.RoundToEven(float64(ledgerMinor) * float64(ps.hAccMinor) / float64(totalHAccMinor)))
						}
						remCash -= legCash[i]
					}
				} else if !mvValued {
					for i, ps := range prepared {
						if ps.qtyScaled != 0 {
							legCash[i] = ps.hAccMinor
						}
					}
				}

				for i, ps := range prepared {
					if ps.qtyScaled == 0 {
						continue
					}
					secFX := liveRateForCurrency(fxRates, ps.h.currency, baseCurrency)
					if legCash[i] == 0 {
						// Holdings-only (or unpriced) position: clean 1-leg Opening Balance at market value.
						obPayeeID, err := ensurePayeeTx(tx, bud.id, "Opening Balance")
						if err != nil {
							return err
						}
						obBase := ps.hBaseMinor
						if acc.onBudget {
							obBase = 0 // never inject unbudgeted income into an on-budget scope
						}
						if _, err := tx.Exec(`
							INSERT INTO transactions (
								id, budget_id, account_id, position_id, date,
								amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
								base_amount_minor, base_decimal_places, payee_id, category_id, memo,
								cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
								exchange_rate, fx_rate, external_id, matched_tx_id
							) VALUES (?, ?, ?, ?, ?, 0, 0, 6, ?, ?, ?, ?, ?, '', 'Opening balance (migrated holding)', 'Cleared', '', '', '', '', 1.0, ?, '', '')
						`, uuid.NewString(), bud.id, acc.id, ps.posID, migDate,
							ps.qtyScaled, ps.priceMicros, obBase, baseDP, obPayeeID, secFX); err != nil {
							return err
						}
						continue
					}

					// Clean 2-leg Brokerage · Cash -> Brokerage · Security conversion (zero fake offsets).
					fromTxID := uuid.NewString()
					toTxID := uuid.NewString()
					legCashMilli := MinorToMilli(legCash[i], accDP)
					legBaseMinor := ConvertMinorWithRate(legCash[i], accDP, accFX, baseDP)
					cashLegPayeeID, err := ensurePositionTransferPayeeTx(tx, bud.id, acc.id, ps.posID, "Transfer : "+acc.name+" · "+ps.code)
					if err != nil {
						return err
					}
					secLegPayeeID, err := ensurePositionTransferPayeeTx(tx, bud.id, acc.id, cashPosID, "Transfer : "+acc.name+" · "+acc.currency)
					if err != nil {
						return err
					}
					if _, err := tx.Exec(`
						INSERT INTO transactions (
							id, budget_id, account_id, position_id, date,
							amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
							base_amount_minor, base_decimal_places, payee_id, category_id, memo,
							cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
							exchange_rate, fx_rate, external_id, matched_tx_id
						) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1000000, ?, ?, ?, '', 'Migrated to security position', 'Cleared', '', ?, ?, ?, 1.0, ?, '', '')
					`, fromTxID, bud.id, acc.id, cashPosID, migDate,
						-legCashMilli, -legCash[i], accDP, -legCash[i],
						-legBaseMinor, baseDP, cashLegPayeeID,
						acc.id, ps.posID, toTxID, accFX); err != nil {
						return err
					}
					if _, err := tx.Exec(`
						INSERT INTO transactions (
							id, budget_id, account_id, position_id, date,
							amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
							base_amount_minor, base_decimal_places, payee_id, category_id, memo,
							cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
							exchange_rate, fx_rate, external_id, matched_tx_id
						) VALUES (?, ?, ?, ?, ?, 0, 0, 6, ?, ?, ?, ?, ?, '', 'Migrated holding position', 'Cleared', '', ?, ?, ?, 1.0, ?, '', '')
					`, toTxID, bud.id, acc.id, ps.posID, migDate,
						ps.qtyScaled, ps.priceMicros,
						legBaseMinor, baseDP, secLegPayeeID,
						acc.id, cashPosID, fromTxID, secFX); err != nil {
						return err
					}
				}
			}
		}

		// Migrate unlinked holdings into a clean "Unassigned Holdings" account.
		if len(unlinkedHoldings) > 0 {
			unassignedAccID := uuid.NewString()
			if _, err := tx.Exec(`
				INSERT INTO accounts (id, budget_id, name, account_type, hidden, sortable_index, note)
				VALUES (?, ?, 'Unassigned Holdings', 'Investment', 0, 999, 'Migrated unlinked holdings')
			`, unassignedAccID, bud.id); err != nil {
				return err
			}
			obPayeeID, err := ensurePayeeTx(tx, bud.id, "Opening Balance")
			if err != nil {
				return err
			}
			for idx, h := range unlinkedHoldings {
				secAssetID, qtyScaled, priceMicros, err := ensureSecurityAsset(h)
				if err != nil {
					return err
				}
				var secPosID string
				err = tx.QueryRow(`SELECT id FROM positions WHERE account_id = ? AND asset_id = ?`, unassignedAccID, secAssetID).Scan(&secPosID)
				if errors.Is(err, sql.ErrNoRows) {
					secPosID = uuid.NewString()
					if _, err := tx.Exec(`
						INSERT INTO positions (
							id, budget_id, account_id, asset_id, on_budget, in_allocation,
							asset_class_override_id, hidden, sortable_index, note
						) VALUES (?, ?, ?, ?, 0, 1, '', 0, ?, ?)
					`, secPosID, bud.id, unassignedAccID, secAssetID, idx, h.notes); err != nil {
						return err
					}
				} else if err != nil {
					return err
				}
				if qtyScaled != 0 {
					hDP := CurrencyDecimalPlaces(h.currency)
					hQuoteMinor := calcHoldingValueMinor(float64(qtyScaled)/1e6, priceMicros, hDP, h.valMinor)
					hFX := liveRateForCurrency(fxRates, h.currency, baseCurrency)
					hBaseMinor := ConvertMinorWithRate(hQuoteMinor, hDP, hFX, baseDP)
					if _, err := tx.Exec(`
						INSERT INTO transactions (
							id, budget_id, account_id, position_id, date,
							amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
							base_amount_minor, base_decimal_places, payee_id, category_id, memo,
							cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
							exchange_rate, fx_rate, external_id, matched_tx_id
						) VALUES (?, ?, ?, ?, ?, 0, 0, 6, ?, ?, ?, ?, ?, '', 'Opening balance (migrated holding)', 'Cleared', '', '', '', '', 1.0, ?, '', '')
					`, uuid.NewString(), bud.id, unassignedAccID, secPosID, migDate,
						qtyScaled, priceMicros, hBaseMinor, baseDP, obPayeeID, hFX); err != nil {
						return err
					}
				}
			}
		}

		// Backfill transfer_position_id and payees.target_position_id for existing accounts.
		for accID, posID := range primaryPosByAcc {
			if _, err := tx.Exec(`
				UPDATE transactions SET transfer_position_id = ?
				WHERE budget_id = ? AND transfer_account_id = ? AND transfer_position_id = ''
			`, posID, bud.id, accID); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				UPDATE sub_transactions SET transfer_position_id = ?
				WHERE transfer_account_id = ? AND transfer_position_id = ''
				  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
			`, posID, accID, bud.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				UPDATE payees SET target_position_id = ?
				WHERE budget_id = ? AND target_account_id = ? AND target_position_id = ''
			`, posID, bud.id, accID); err != nil {
				return err
			}
		}
	}

	// Rebuild accounts table cleanly without legacy currency_code / on_budget / allocation_mode columns.
	if hasAccCurrency || hasAccOnBudget || hasAccAllocMode {
		if _, err := tx.Exec(`
			CREATE TABLE accounts_v18 (
				id TEXT PRIMARY KEY,
				budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
				name TEXT NOT NULL,
				account_type TEXT NOT NULL DEFAULT 'Checking',
				hidden BOOLEAN NOT NULL DEFAULT 0,
				sortable_index INTEGER NOT NULL DEFAULT 0,
				note TEXT NOT NULL DEFAULT ''
			)
		`); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			INSERT INTO accounts_v18 (id, budget_id, name, account_type, hidden, sortable_index, note)
			SELECT id, budget_id, name, account_type, hidden, sortable_index, note FROM accounts
		`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TABLE accounts`); err != nil {
			return err
		}
		if _, err := tx.Exec(`ALTER TABLE accounts_v18 RENAME TO accounts`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_accounts_budget ON accounts(budget_id)`); err != nil {
			return err
		}
	}

	// Retire investment_holdings table cleanly.
	if _, err := tx.Exec(`DROP TABLE IF EXISTS investment_holdings`); err != nil {
		return err
	}

	if _, err := tx.Exec(`INSERT OR REPLACE INTO _huey_meta (key, value) VALUES ('schema_version', '18')`); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	if _, err := v.db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	return nil
}

// ensurePositionTransferPayeeTx finds or creates a transfer payee anchored to targetPositionID.
func ensurePositionTransferPayeeTx(tx *sql.Tx, budgetID, targetAccID, targetPosID, displayName string) (string, error) {
	targetPosID = strings.TrimSpace(targetPosID)
	if targetPosID == "" {
		return "", fmt.Errorf("targetPositionId is required for transfer payee")
	}
	var id string
	if err := tx.QueryRow(`SELECT id FROM payees WHERE budget_id = ? AND target_position_id = ? LIMIT 1`, budgetID, targetPosID).Scan(&id); err == nil && id != "" {
		return id, nil
	}
	id = uuid.NewString()
	if _, err := tx.Exec(`
		INSERT INTO payees (id, budget_id, name, target_account_id, target_position_id, auto_fill_category_id)
		VALUES (?, ?, ?, ?, ?, '')
	`, id, budgetID, displayName, targetAccID, targetPosID); err != nil {
		return "", err
	}
	return id, nil
}
