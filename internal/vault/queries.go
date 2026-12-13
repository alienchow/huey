package vault

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"huey/internal/vault/sqlcdb"
)

// ListBudgets returns all budgets inside the encrypted vault.
func (v *Vault) ListBudgets() ([]Budget, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	rows, err := v.db.Query(`
		SELECT
			b.id, b.name, b.currency_code, b.currency_locale, b.date_locale,
			b.source_type, b.source_path, b.created_at,
			COALESCE((SELECT MAX(substr(t.date, 1, 7)) FROM transactions t WHERE t.budget_id = b.id AND length(t.date) >= 7), ''),
			(SELECT COUNT(*) FROM transactions t WHERE t.budget_id = b.id),
			(SELECT COUNT(*) FROM accounts a WHERE a.budget_id = b.id)
		FROM budgets b
		ORDER BY b.created_at DESC, b.name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Budget
	for rows.Next() {
		var b Budget
		if err := rows.Scan(
			&b.ID, &b.Name, &b.CurrencyCode, &b.CurrencyLocale, &b.DateLocale,
			&b.SourceType, &b.SourcePath, &b.CreatedAt,
			&b.LatestMonth, &b.TransactionCount, &b.AccountCount,
		); err != nil {
			return nil, err
		}
		if b.LatestMonth == "" {
			b.LatestMonth = time.Now().Format("2006-01")
		}
		list = append(list, b)
	}
	if list == nil {
		list = []Budget{}
	}
	return list, rows.Err()
}

// CreateBudget creates a new native budget, optionally seeded with Swiss-clean starter categories and a checking account.
func (v *Vault) CreateBudget(name, currencyCode string, withDefaults bool) (*Budget, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name = "Personal Budget"
	}
	if strings.TrimSpace(currencyCode) == "" {
		currencyCode = "USD"
	}
	currencyCode, err := NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return nil, err
	}

	id := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var existingCount int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM budgets`).Scan(&existingCount)
	if existingCount == 0 {
		if err := SeedBaseFXRatesTx(tx, currencyCode); err != nil {
			return nil, err
		}
	} else {
		if err := EnsureFXRateTx(tx, currencyCode, currencyCode); err != nil {
			return nil, err
		}
	}

	if _, err := tx.Exec(`
		INSERT INTO budgets (id, name, currency_code, currency_locale, date_locale, source_type, source_path, created_at)
		VALUES (?, ?, ?, 'en_US', 'en_US', 'native', '', ?)
	`, id, name, currencyCode, now); err != nil {
		return nil, err
	}

	if withDefaults {
		starterGroups := []struct {
			name string
			cats []string
		}{
			{"Fixed Obligations", []string{"Housing / Rent", "Utilities & Internet", "Insurance", "Transit & Mobility"}},
			{"Everyday Living", []string{"Groceries", "Dining & Coffee", "Household Goods", "Health & Wellness"}},
			{"Reserves & Goals", []string{"Emergency Reserve", "Travel Fund", "Annual Subscriptions", "Investments"}},
			{"Personal", []string{"Discretionary", "Education & Books", "Gifts"}},
		}

		for gi, g := range starterGroups {
			mcID := uuid.NewString()
			if _, err := tx.Exec(`
				INSERT INTO master_categories (id, budget_id, name, hidden, sortable_index)
				VALUES (?, ?, ?, 0, ?)
			`, mcID, id, g.name, (gi+1)*1000); err != nil {
				return nil, err
			}
			for ci, cName := range g.cats {
				if _, err := tx.Exec(`
					INSERT INTO categories (id, budget_id, master_category_id, name, hidden, sortable_index, note)
					VALUES (?, ?, ?, ?, 0, ?, '')
				`, uuid.NewString(), id, mcID, cName, (ci+1)*1000); err != nil {
					return nil, err
				}
			}
		}

		// Seed base cash asset for the new budget.
		cashAssetID, err := ensureCashAssetTx(tx, id, currencyCode, "")
		if err != nil {
			return nil, err
		}

		accID := uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO accounts (id, budget_id, name, account_type, hidden, sortable_index, note)
			VALUES (?, ?, 'Main Checking', 'Checking', 0, 1000, '')
		`, accID, id); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`
			INSERT INTO positions (
				id, budget_id, account_id, asset_id, on_budget,
				hidden, sortable_index, note
			) VALUES (?, ?, ?, ?, 1, 0, 1000, '')
		`, uuid.NewString(), id, accID, cashAssetID); err != nil {
			return nil, err
		}
	} else {
		if _, err := ensureCashAssetTx(tx, id, currencyCode, ""); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &Budget{
		ID:           id,
		Name:         name,
		CurrencyCode: currencyCode,
		SourceType:   "native",
		CreatedAt:    now,
		LatestMonth:  time.Now().Format("2006-01"),
		AccountCount: func() int {
			if withDefaults {
				return 1
			}
			return 0
		}(),
	}, nil
}

// DeleteBudget deletes a budget and cascades to all child records, including account-scoped portfolio earmarks.
func (v *Vault) DeleteBudget(budgetID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sqlcdb.New(tx).DeletePortfolioEarmarksByBudget(context.Background(), budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM budgets WHERE id = ?`, budgetID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListAccounts returns all accounts for a budget along with native and Base Currency balances.
func (v *Vault) ListAccounts(budgetID string) ([]Account, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	baseCurrency := "USD"
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	rates, err := LoadFXRatesMap(v.db, baseCurrency)
	if err != nil {
		return nil, err
	}

	// Pre-aggregate transaction sums by position_id via covering index in exact Decimal arithmetic.
	type posAggDec struct {
		qty       Decimal
		cleared   Decimal
		uncleared Decimal
	}
	aggByPosDec := make(map[string]*posAggDec)
	tRows, err := v.db.Query(`
		SELECT position_id, cleared, quantity_int, quantity_scale
		FROM transactions
		WHERE budget_id = ? AND position_id != ''
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var pid, cleared, qInt string
		var qScale int
		if err := tRows.Scan(&pid, &cleared, &qInt, &qScale); err != nil {
			tRows.Close()
			return nil, err
		}
		pa := aggByPosDec[pid]
		if pa == nil {
			pa = &posAggDec{}
			aggByPosDec[pid] = pa
		}
		qd := MustDecimalFromDB(qInt, qScale)
		pa.qty = pa.qty.Add(qd)
		if cleared == "Cleared" || cleared == "Reconciled" {
			pa.cleared = pa.cleared.Add(qd)
		} else {
			pa.uncleared = pa.uncleared.Add(qd)
		}
	}
	if err := tRows.Err(); err != nil {
		tRows.Close()
		return nil, err
	}
	tRows.Close()

	// Load positions per account.
	type posSummary struct {
		id, accID, kind, quoteCur string
		prec                      int
		priceDec                  Decimal
		onBudget, hidden          bool
	}
	posByAcc := make(map[string][]posSummary)
	pRows, err := v.db.Query(`
		SELECT p.id, p.account_id, ast.kind, ast.quote_currency, ast.precision, ast.unit_price_int, ast.unit_price_scale, p.on_budget, p.hidden
		FROM positions p
		JOIN assets ast ON ast.id = p.asset_id
		WHERE p.budget_id = ?
		ORDER BY p.hidden ASC, CASE WHEN ast.kind = 'cash' THEN 0 ELSE 1 END ASC, p.sortable_index ASC, p.id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()
	for pRows.Next() {
		var ps posSummary
		var pInt string
		var pScale, onB, hid int
		if err := pRows.Scan(&ps.id, &ps.accID, &ps.kind, &ps.quoteCur, &ps.prec, &pInt, &pScale, &onB, &hid); err != nil {
			pRows.Close()
			return nil, err
		}
		ps.priceDec = MustDecimalFromDB(pInt, pScale)
		ps.onBudget = onB != 0
		ps.hidden = hid != 0
		posByAcc[ps.accID] = append(posByAcc[ps.accID], ps)
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return nil, err
	}
	pRows.Close()

	accRows, err := sqlcdb.New(v.db).ListAccountsByBudget(context.Background(), budgetID)
	if err != nil {
		return nil, err
	}

	var list []Account
	for _, r := range accRows {
		a := Account{
			ID:            r.ID,
			BudgetID:      r.BudgetID,
			Name:          r.Name,
			AccountType:   r.AccountType,
			Hidden:        r.Hidden,
			SortableIndex: r.SortableIndex,
			Note:          r.Note,
		}
		positions := posByAcc[a.ID]
		a.CurrencyCode = baseCurrency
		a.OnBudget = true
		var balMinor, clearedMinor, unclearedMinor int64
		var totalMVBaseMinor int64
		hasSecurity := false
		openPosCount := 0
		if len(positions) > 0 {
			primary := positions[0]
			a.OnBudget = primary.onBudget
			if primary.quoteCur != "" {
				a.CurrencyCode = primary.quoteCur
			}
			if primary.kind == AssetKindCash {
				if pa := aggByPosDec[primary.id]; pa != nil {
					balMinor = pa.qty.Int64AtScale(primary.prec)
					clearedMinor = pa.cleared.Int64AtScale(primary.prec)
					unclearedMinor = pa.uncleared.Int64AtScale(primary.prec)
				}
			}
			for _, ps := range positions {
				if ps.hidden {
					continue
				}
				openPosCount++
				if ps.kind == AssetKindSecurity {
					hasSecurity = true
				}
				qtyDec := ZeroDecimal(ps.prec)
				if pa := aggByPosDec[ps.id]; pa != nil {
					qtyDec = pa.qty
				}
				qCur := ps.quoteCur
				if qCur == "" {
					qCur = baseCurrency
				}
				qDP := CurrencyDecimalPlaces(qCur)
				qMinor := positionMarketValueQuoteMinorDec(ps.kind, qtyDec, ps.priceDec, qDP)
				fx := liveRateForCurrency(rates, qCur, baseCurrency)
				totalMVBaseMinor += ConvertMinorWithRate(qMinor, qDP, fx, baseDP)
			}
		}

		accDP := CurrencyDecimalPlaces(a.CurrencyCode)
		a.DecimalPlaces = accDP
		a.Balance = MinorToMilli(balMinor, accDP)
		a.ClearedBalance = MinorToMilli(clearedMinor, accDP)
		a.UnclearedBalance = MinorToMilli(unclearedMinor, accDP)

		liveRate := liveRateForCurrency(rates, a.CurrencyCode, baseCurrency)
		a.BalanceInBase = MinorToMilli(ConvertMinorWithRate(balMinor, accDP, liveRate, baseDP), baseDP)
		a.AllocationMode = AllocModeHoldingsValued
		a.EffectiveBalance = a.Balance
		a.EffectiveBalanceInBase = a.BalanceInBase
		if (hasSecurity || openPosCount > 1) && !a.Hidden {
			a.HasMarketValue = true
			a.MarketValueInBase = MinorToMilli(totalMVBaseMinor, baseDP)
			var mvNativeMinor int64
			if liveRate > 0 {
				mvNativeMinor = ConvertMinorWithRate(totalMVBaseMinor, baseDP, 1.0/liveRate, accDP)
			}
			a.MarketValue = MinorToMilli(mvNativeMinor, accDP)
			a.EffectiveBalance = a.MarketValue
			a.EffectiveBalanceInBase = a.MarketValueInBase
		}
		list = append(list, a)
	}
	if list == nil {
		list = []Account{}
	}
	// Preserve legacy sort order: hidden ASC, on_budget DESC, sortable_index ASC, name ASC.
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Hidden != list[j].Hidden {
			return !list[i].Hidden
		}
		if list[i].OnBudget != list[j].OnBudget {
			return list[i].OnBudget
		}
		if list[i].SortableIndex != list[j].SortableIndex {
			return list[i].SortableIndex < list[j].SortableIndex
		}
		return list[i].Name < list[j].Name
	})
	return list, nil
}

// CreateAccount adds a new account + its primary Cash Position (in currencyCode, defaulting to budget Base Currency) and an optional starting balance transaction.
func (v *Vault) CreateAccount(budgetID, name, accountType, currencyCode string, onBudget bool, startingBalance int64) (*Account, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("account name is required")
	}
	if accountType == "" {
		accountType = "Checking"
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
	if strings.TrimSpace(currencyCode) == "" {
		currencyCode = baseCurrency
	}
	currencyCode, err = NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return nil, err
	}
	if err := EnsureFXRateTx(tx, currencyCode, baseCurrency); err != nil {
		return nil, err
	}
	rates, err := LoadFXRatesMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}

	cashClassID := findCashClassID(tx, budgetID)
	cashAssetID, err := ensureCashAssetTx(tx, budgetID, currencyCode, cashClassID)
	if err != nil {
		return nil, err
	}

	var maxSort int64
	_ = tx.QueryRow(`SELECT COALESCE(MAX(sortable_index), 0) FROM accounts WHERE budget_id = ?`, budgetID).Scan(&maxSort)

	accID := uuid.NewString()
	if _, err := tx.Exec(`
		INSERT INTO accounts (id, budget_id, name, account_type, hidden, sortable_index, note)
		VALUES (?, ?, ?, ?, 0, ?, '')
	`, accID, budgetID, name, accountType, maxSort+1000); err != nil {
		return nil, err
	}

	onBInt := 0
	if onBudget {
		onBInt = 1
	}
	posID := uuid.NewString()
	if _, err := tx.Exec(`
		INSERT INTO positions (id, budget_id, account_id, asset_id, on_budget, hidden, sortable_index, note)
		VALUES (?, ?, ?, ?, ?, 0, 0, '')
	`, posID, budgetID, accID, cashAssetID, onBInt); err != nil {
		return nil, err
	}

	accDP := CurrencyDecimalPlaces(currencyCode)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	startAmtMinor := MilliToMinor(startingBalance, accDP)
	startAmtMilli := MinorToMilli(startAmtMinor, accDP)

	if startAmtMinor != 0 {
		payeeID, err := ensurePayeeTx(tx, budgetID, "Starting Balance")
		if err != nil {
			return nil, err
		}
		catID := ""
		if onBudget {
			catID = CatImmediateIncome
		}
		fxToBase := LookupRateToBaseTx(tx, currencyCode, baseCurrency)
		fxInt, fxScale := rateToDB(fxToBase)
		baseMinor := ConvertMinorWithRate(startAmtMinor, accDP, fxToBase, baseDP)
		amtStr := DecimalFromInt64(startAmtMinor, accDP).IntString()
		baseStr := DecimalFromInt64(baseMinor, baseDP).IntString()
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date, amount_int, amount_scale,
				quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, 'Opening balance', 'Cleared', '', '', '', '', '1', 0, ?, ?)
		`, uuid.NewString(), budgetID, accID, posID, time.Now().Format("2006-01-02"), amtStr, accDP, amtStr, accDP, baseStr, baseDP, payeeID, catID, fxInt, fxScale); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	liveRate := liveRateForCurrency(rates, currencyCode, baseCurrency)
	return &Account{
		ID:             accID,
		BudgetID:       budgetID,
		Name:           name,
		AccountType:    accountType,
		CurrencyCode:   currencyCode,
		DecimalPlaces:  accDP,
		OnBudget:       onBudget,
		SortableIndex:  maxSort + 1000,
		Balance:        startAmtMilli,
		BalanceInBase:  MinorToMilli(ConvertMinorWithRate(startAmtMinor, accDP, liveRate, baseDP), baseDP),
		ClearedBalance: startAmtMilli,
	}, nil
}

// UpdateAccount updates account properties and syncs its primary cash position's currency/onBudget/hidden state.
func (v *Vault) UpdateAccount(budgetID, accountID, name, accountType, currencyCode string, onBudget, hidden bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("account name is required")
	}
	if accountType == "" {
		accountType = "Checking"
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var baseCurrency string
	if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
		return fmt.Errorf("budget not found: %w", err)
	}
	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&exists); err != nil {
		return fmt.Errorf("account not found: %w", err)
	}

	primaryPosID, _, _, primaryKind, oldCurrency, _, _, perr := resolveAccountPrimaryPositionTx(tx, budgetID, accountID)
	if oldCurrency == "" {
		oldCurrency = baseCurrency
	}
	if strings.TrimSpace(currencyCode) == "" {
		currencyCode = oldCurrency
	}
	currencyCode, err = NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return err
	}
	if err := EnsureFXRateTx(tx, currencyCode, baseCurrency); err != nil {
		return err
	}

	if err := sqlcdb.New(tx).UpdateAccountMetadata(context.Background(), sqlcdb.UpdateAccountMetadataParams{
		Name:        name,
		AccountType: accountType,
		Hidden:      hidden,
		ID:          accountID,
		BudgetID:    budgetID,
	}); err != nil {
		return err
	}

	onBInt, hidInt := 0, 0
	if onBudget {
		onBInt = 1
	}
	if hidden {
		hidInt = 1
	}
	if perr == nil && primaryPosID != "" {
		var oldOnBInt int
		_ = tx.QueryRow(`SELECT on_budget FROM positions WHERE id = ?`, primaryPosID).Scan(&oldOnBInt)
		if _, err := tx.Exec(`UPDATE positions SET on_budget = ?, hidden = ? WHERE id = ?`, onBInt, hidInt, primaryPosID); err != nil {
			return err
		}
		if (oldOnBInt != 0) != onBudget {
			if err := syncPositionOnBudgetCategoriesTx(tx, budgetID, primaryPosID, onBudget); err != nil {
				return err
			}
		}
	}
	if err := syncAccountTransferPayeeNamesTx(tx, budgetID, accountID, name); err != nil {
		return err
	}

	// When an account's primary cash position currency changes (e.g. USD -> SGD or USD dp=2 -> JPY dp=0),
	// switch its asset_id to the new cash asset and recompute exact integer minor units / quantity_scaled / fx_rate / base_amount_minor.
	if perr == nil && primaryPosID != "" && primaryKind == AssetKindCash && !strings.EqualFold(oldCurrency, currencyCode) {
		cashClassID := findCashClassID(tx, budgetID)
		newCashAssetID, err := ensureCashAssetTx(tx, budgetID, currencyCode, cashClassID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE positions SET asset_id = ? WHERE id = ?`, newCashAssetID, primaryPosID); err != nil {
			return err
		}

		newDP := CurrencyDecimalPlaces(currencyCode)
		baseDP := CurrencyDecimalPlaces(baseCurrency)
		newFX := LookupRateToBaseTx(tx, currencyCode, baseCurrency)

		tRows, err := tx.Query(`
			SELECT id, amount_int, amount_scale FROM transactions WHERE budget_id = ? AND position_id = ?
		`, budgetID, primaryPosID)
		if err != nil {
			return err
		}
		defer tRows.Close()
		type txRecompute struct {
			id        string
			amtMinor  int64
			baseMinor int64
		}
		txByID := make(map[string]txRecompute)
		var txList []txRecompute
		for tRows.Next() {
			var id, amtInt string
			var amtScale int
			if err := tRows.Scan(&id, &amtInt, &amtScale); err != nil {
				tRows.Close()
				return err
			}
			amtMinor := MustDecimalFromDB(amtInt, amtScale).Int64AtScale(newDP)
			rec := txRecompute{
				id:        id,
				amtMinor:  amtMinor,
				baseMinor: ConvertMinorWithRate(amtMinor, newDP, newFX, baseDP),
			}
			txList = append(txList, rec)
			txByID[id] = rec
		}
		if err := tRows.Err(); err != nil {
			tRows.Close()
			return err
		}
		tRows.Close()

		if len(txList) > 0 {
			newFXInt, newFXScale := rateToDB(newFX)
			txUpd, err := tx.Prepare(`
				UPDATE transactions
				SET amount_int = ?, amount_scale = ?, quantity_int = ?, quantity_scale = ?,
				    base_amount_int = ?, base_amount_scale = ?, fx_rate_int = ?, fx_rate_scale = ?
				WHERE id = ? AND budget_id = ?
			`)
			if err != nil {
				return err
			}
			defer txUpd.Close()
			for _, r := range txList {
				aStr := DecimalFromInt64(r.amtMinor, newDP).IntString()
				bStr := DecimalFromInt64(r.baseMinor, baseDP).IntString()
				if _, err := txUpd.Exec(aStr, newDP, aStr, newDP, bStr, baseDP, newFXInt, newFXScale, r.id, budgetID); err != nil {
					txUpd.Close()
					return err
				}
			}
			txUpd.Close()
			changedIDs := make([]string, len(txList))
			for i, r := range txList {
				changedIDs[i] = r.id
			}
			clearTxFXAnchorIDs(tx, tx, changedIDs)

			// Recompute split sub_transactions for this position preserving parent native & base sums identically.
			type subRaw struct {
				id       string
				amtMilli int64
			}
			subsByParent := make(map[string][]subRaw)
			sRows, err := tx.Query(`
				SELECT st.id, st.transaction_id, st.amount_int, st.amount_scale
				FROM sub_transactions st
				JOIN transactions t ON t.id = st.transaction_id
				WHERE t.budget_id = ? AND t.position_id = ?
				ORDER BY st.rowid ASC
			`, budgetID, primaryPosID)
			if err != nil {
				return err
			}
			defer sRows.Close()
			for sRows.Next() {
				var sid, pid, sAmtInt string
				var sAmtScale int
				if err := sRows.Scan(&sid, &pid, &sAmtInt, &sAmtScale); err != nil {
					sRows.Close()
					return err
				}
				subsByParent[pid] = append(subsByParent[pid], subRaw{id: sid, amtMilli: MustDecimalFromDB(sAmtInt, sAmtScale).Int64AtScale(3)})
			}
			if err := sRows.Err(); err != nil {
				sRows.Close()
				return err
			}
			sRows.Close()

			if len(subsByParent) > 0 {
				subUpd, err := tx.Prepare(`
					UPDATE sub_transactions
					SET amount_int = ?, amount_scale = ?, base_amount_int = ?, base_amount_scale = ?
					WHERE id = ?
				`)
				if err != nil {
					return err
				}
				defer subUpd.Close()
				for pid, subs := range subsByParent {
					parent, ok := txByID[pid]
					if !ok {
						continue
					}
					rawMillis := make([]int64, len(subs))
					for i, s := range subs {
						rawMillis[i] = s.amtMilli
					}
					subMinors := ConvertSplitMilliToMinor(parent.amtMinor, rawMillis, newDP)
					subBaseMinors := ConvertSplitMinorWithRate(parent.amtMinor, subMinors, newDP, newFX, baseDP)
					for i, s := range subs {
						if _, err := subUpd.Exec(
							DecimalFromInt64(subMinors[i], newDP).IntString(), newDP,
							DecimalFromInt64(subBaseMinors[i], baseDP).IntString(), baseDP, s.id,
						); err != nil {
							subUpd.Close()
							return err
						}
					}
				}
				subUpd.Close()
			}
		}
	}
	return tx.Commit()
}

// DeleteAccount removes an account, its positions, and its transactions, unlinking any paired transfer rows on other accounts.
func (v *Vault) DeleteAccount(budgetID, accountID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`
		UPDATE transactions
		SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
		WHERE budget_id = ? AND transfer_account_id = ?
	`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions
		SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
		WHERE transfer_account_id = ?
		  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, accountID, budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE payees
		SET target_account_id = '', target_position_id = ''
		WHERE budget_id = ? AND target_account_id = ?
	`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM scheduled_transactions WHERE budget_id = ? AND account_id = ?`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE import_parsers SET account_id = '', position_id = '' WHERE budget_id = ? AND account_id = ?`, budgetID, accountID); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(accountID) != "" {
		if n, _ := res.RowsAffected(); n > 0 {
			if err := sqlcdb.New(tx).DeletePortfolioEarmarksByAccount(context.Background(), accountID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ListCategoryGroups returns all master categories with nested subcategories.
func (v *Vault) ListCategoryGroups(budgetID string) ([]MasterCategory, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	return listCategoryGroupsDB(v.db, budgetID)
}

func listCategoryGroupsDB(q sqlQuerier, budgetID string) ([]MasterCategory, error) {
	var baseCurrency string
	_ = q.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)

	mRows, err := q.Query(`
		SELECT id, budget_id, name, hidden, sortable_index
		FROM master_categories
		WHERE budget_id = ?
		ORDER BY hidden ASC, sortable_index ASC, name ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer mRows.Close()

	var groups []MasterCategory
	groupIdx := make(map[string]int)
	for mRows.Next() {
		var mc MasterCategory
		if err := mRows.Scan(&mc.ID, &mc.BudgetID, &mc.Name, &mc.Hidden, &mc.SortableIndex); err != nil {
			return nil, err
		}
		mc.Categories = []Category{}
		groupIdx[mc.ID] = len(groups)
		groups = append(groups, mc)
	}
	if err := mRows.Err(); err != nil {
		return nil, err
	}

	cRows, err := q.Query(`
		SELECT id, budget_id, master_category_id, name, hidden, sortable_index, note, target_amount_int, target_amount_scale, autofill_mode, autofill_avg_months, is_savings
		FROM categories
		WHERE budget_id = ?
		ORDER BY hidden ASC, sortable_index ASC, name ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer cRows.Close()

	for cRows.Next() {
		var c Category
		var targetInt sql.NullString
		var targetScale sql.NullInt64
		var isSavingsInt int
		if err := cRows.Scan(&c.ID, &c.BudgetID, &c.MasterCategoryID, &c.Name, &c.Hidden, &c.SortableIndex, &c.Note, &targetInt, &targetScale, &c.AutofillMode, &c.AutofillAvgMonths, &isSavingsInt); err != nil {
			return nil, err
		}
		c.IsSavings = isSavingsInt != 0
		if targetInt.Valid {
			tScale := baseDP
			if targetScale.Valid {
				tScale = int(targetScale.Int64)
			}
			milli := MinorToMilli(MustDecimalFromDB(targetInt.String, tScale).Int64AtScale(baseDP), baseDP)
			c.TargetAmount = &milli
			if c.AutofillMode == "" {
				c.AutofillMode = AutofillModeTarget
			}
		}
		if idx, ok := groupIdx[c.MasterCategoryID]; ok {
			groups[idx].Categories = append(groups[idx].Categories, c)
		}
	}
	if groups == nil {
		groups = []MasterCategory{}
	}
	return groups, cRows.Err()
}

// CreateMasterCategory adds a new category group.
func (v *Vault) CreateMasterCategory(budgetID, name string) (*MasterCategory, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("category group name is required")
	}
	var maxSort int64
	_ = v.db.QueryRow(`SELECT COALESCE(MAX(sortable_index), 0) FROM master_categories WHERE budget_id = ?`, budgetID).Scan(&maxSort)
	mc := &MasterCategory{
		ID:            uuid.NewString(),
		BudgetID:      budgetID,
		Name:          name,
		SortableIndex: maxSort + 1000,
		Categories:    []Category{},
	}
	_, err := v.db.Exec(`
		INSERT INTO master_categories (id, budget_id, name, hidden, sortable_index)
		VALUES (?, ?, ?, 0, ?)
	`, mc.ID, mc.BudgetID, mc.Name, mc.SortableIndex)
	if err != nil {
		return nil, err
	}
	return mc, nil
}

// UpdateMasterCategory renames or archives/hides a master category group in place.
func (v *Vault) UpdateMasterCategory(budgetID, masterCategoryID, name string, hidden bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("category group name is required")
	}
	res, err := v.db.Exec(`
		UPDATE master_categories SET name = ?, hidden = ?
		WHERE id = ? AND budget_id = ?
	`, name, hidden, masterCategoryID, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("category group not found in budget")
	}
	return nil
}

// CreateCategory adds a subcategory under a master category.
func (v *Vault) CreateCategory(budgetID, masterCategoryID, name string) (*Category, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("category name is required")
	}
	var exists int
	if err := v.db.QueryRow(`SELECT 1 FROM master_categories WHERE id = ? AND budget_id = ?`, masterCategoryID, budgetID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("category group not found in budget: %w", err)
	}
	var maxSort int64
	_ = v.db.QueryRow(`SELECT COALESCE(MAX(sortable_index), 0) FROM categories WHERE master_category_id = ?`, masterCategoryID).Scan(&maxSort)
	cat := &Category{
		ID:               uuid.NewString(),
		BudgetID:         budgetID,
		MasterCategoryID: masterCategoryID,
		Name:             name,
		SortableIndex:    maxSort + 1000,
	}
	_, err := v.db.Exec(`
		INSERT INTO categories (id, budget_id, master_category_id, name, hidden, sortable_index, note)
		VALUES (?, ?, ?, ?, 0, ?, '')
	`, cat.ID, cat.BudgetID, cat.MasterCategoryID, cat.Name, cat.SortableIndex)
	if err != nil {
		return nil, err
	}
	return cat, nil
}

// UpdateCategory renames or toggles hidden on a category.
func (v *Vault) UpdateCategory(budgetID, categoryID, name string, hidden bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("category name is required")
	}
	_, err := v.db.Exec(`UPDATE categories SET name = ?, hidden = ? WHERE id = ? AND budget_id = ?`,
		name, hidden, categoryID, budgetID)
	return err
}

// MoveCategory atomically moves a category to targetMasterCategoryID (or reorders within the same
// master category) at post-removal index targetIndex (clamped to [0, len(siblings)]), re-normalizing
// sortable_index (0, 1, 2, ...) for all affected master categories. All monthly_budgets, transactions,
// sub_transactions, and autofill settings are preserved untouched.
func (v *Vault) MoveCategory(budgetID, categoryID, targetMasterCategoryID string, targetIndex int) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	categoryID = strings.TrimSpace(categoryID)
	targetMasterCategoryID = strings.TrimSpace(targetMasterCategoryID)
	if budgetID == "" || categoryID == "" || targetMasterCategoryID == "" {
		return fmt.Errorf("budgetId, categoryId, and targetMasterCategoryId are required")
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var sourceMasterID string
	if err := tx.QueryRow(`SELECT master_category_id FROM categories WHERE id = ? AND budget_id = ?`, categoryID, budgetID).Scan(&sourceMasterID); err != nil {
		return fmt.Errorf("category not found: %w", err)
	}
	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM master_categories WHERE id = ? AND budget_id = ?`, targetMasterCategoryID, budgetID).Scan(&exists); err != nil {
		return fmt.Errorf("target master category not found: %w", err)
	}

	// Collect target master siblings excluding categoryID in canonical display order.
	rows, err := tx.Query(`
		SELECT id FROM categories
		WHERE budget_id = ? AND master_category_id = ? AND id != ?
		ORDER BY hidden ASC, sortable_index ASC, name ASC, id ASC
	`, budgetID, targetMasterCategoryID, categoryID)
	if err != nil {
		return err
	}
	defer rows.Close()
	targetIDs := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		targetIDs = append(targetIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	idx := targetIndex
	if idx < 0 {
		idx = 0
	}
	if idx > len(targetIDs) {
		idx = len(targetIDs)
	}
	targetIDs = append(targetIDs, "")
	copy(targetIDs[idx+1:], targetIDs[idx:])
	targetIDs[idx] = categoryID

	if sourceMasterID != targetMasterCategoryID {
		if _, err := tx.Exec(`UPDATE categories SET master_category_id = ? WHERE id = ? AND budget_id = ?`, targetMasterCategoryID, categoryID, budgetID); err != nil {
			return err
		}
		// Re-normalize remaining categories in the source master category.
		srcRows, err := tx.Query(`
			SELECT id FROM categories
			WHERE budget_id = ? AND master_category_id = ?
			ORDER BY hidden ASC, sortable_index ASC, name ASC, id ASC
		`, budgetID, sourceMasterID)
		if err != nil {
			return err
		}
		defer srcRows.Close()
		var srcIDs []string
		for srcRows.Next() {
			var id string
			if err := srcRows.Scan(&id); err != nil {
				srcRows.Close()
				return err
			}
			srcIDs = append(srcIDs, id)
		}
		if err := srcRows.Err(); err != nil {
			srcRows.Close()
			return err
		}
		srcRows.Close()
		for i, id := range srcIDs {
			if _, err := tx.Exec(`UPDATE categories SET sortable_index = ? WHERE id = ? AND budget_id = ?`, i, id, budgetID); err != nil {
				return err
			}
		}
	}

	for i, id := range targetIDs {
		if _, err := tx.Exec(`UPDATE categories SET sortable_index = ? WHERE id = ? AND budget_id = ?`, i, id, budgetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReorderMasterCategory atomically moves masterCategoryID to post-removal index targetIndex
// (clamped to [0, len(siblings)]) within budgetID and re-normalizes sortable_index (0, 1, 2, ...).
func (v *Vault) ReorderMasterCategory(budgetID, masterCategoryID string, targetIndex int) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	masterCategoryID = strings.TrimSpace(masterCategoryID)
	if budgetID == "" || masterCategoryID == "" {
		return fmt.Errorf("budgetId and masterCategoryId are required")
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM master_categories WHERE id = ? AND budget_id = ?`, masterCategoryID, budgetID).Scan(&exists); err != nil {
		return fmt.Errorf("master category not found: %w", err)
	}

	rows, err := tx.Query(`
		SELECT id FROM master_categories
		WHERE budget_id = ? AND id != ?
		ORDER BY hidden ASC, sortable_index ASC, name ASC, id ASC
	`, budgetID, masterCategoryID)
	if err != nil {
		return err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	idx := targetIndex
	if idx < 0 {
		idx = 0
	}
	if idx > len(ids) {
		idx = len(ids)
	}
	ids = append(ids, "")
	copy(ids[idx+1:], ids[idx:])
	ids[idx] = masterCategoryID

	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE master_categories SET sortable_index = ? WHERE id = ? AND budget_id = ?`, i, id, budgetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteCategory removes a subcategory and cleans up its budget entries and transaction references.
func (v *Vault) DeleteCategory(budgetID, categoryID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM monthly_budgets WHERE budget_id = ? AND category_id = ?`, budgetID, categoryID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE transactions SET category_id = '' WHERE budget_id = ? AND category_id = ?`, budgetID, categoryID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions SET category_id = ''
		WHERE category_id = ? AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, categoryID, budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE scheduled_transactions SET category_id = '' WHERE budget_id = ? AND category_id = ?`, budgetID, categoryID); err != nil {
		return err
	}
	if err := reconcileCategoryHoldingsTx(tx, budgetID, categoryID, ""); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM categories WHERE id = ? AND budget_id = ?`, categoryID, budgetID); err != nil {
		return err
	}
	deleteCategoryAnchorsTx(tx, budgetID, categoryID)
	return tx.Commit()
}

func nextMonthYM(ym string) string {
	t, err := time.Parse("2006-01", ym)
	if err != nil {
		return ym
	}
	return t.AddDate(0, 1, 0).Format("2006-01")
}

// MergeCategoriesTx atomically merges sourceCategoryID into targetCategoryID inside an existing SQLite tx,
// preserving exact historical ToBeBudgeted and sum(Available) across any overspending/Confined cliffs.
func MergeCategoriesTx(tx *sql.Tx, budgetID, sourceCategoryID, targetCategoryID string) error {
	sourceCategoryID = strings.TrimSpace(sourceCategoryID)
	targetCategoryID = strings.TrimSpace(targetCategoryID)
	if budgetID == "" || sourceCategoryID == "" || targetCategoryID == "" {
		return fmt.Errorf("budgetId, sourceCategoryId, and targetCategoryId are required")
	}
	if sourceCategoryID == targetCategoryID {
		return fmt.Errorf("cannot merge a category into itself")
	}

	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, sourceCategoryID, budgetID).Scan(&exists); err != nil {
		return fmt.Errorf("source category not found in budget: %w", err)
	}
	if err := tx.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, targetCategoryID, budgetID).Scan(&exists); err != nil {
		return fmt.Errorf("target category not found in budget: %w", err)
	}

	var baseCurrency string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)

	// 1. Compute exact chronological overspending adjustments in pure integer base minor units
	//    before merging so that merging two categories with different historical overspending/Confined
	//    months leaves ToBeBudgeted and combined Available 100% invariant in all future months.
	actSrc := make(map[string]int64)
	actDst := make(map[string]int64)
	monthSet := make(map[string]struct{})

	loadCatActivity := func(catID string, dst map[string]int64) error {
		rows, err := tx.Query(`
			SELECT substr(t.date, 1, 7), t.base_amount_int, t.base_amount_scale
			FROM transactions t
			JOIN positions pos ON pos.id = t.position_id
			WHERE t.budget_id = ? AND pos.on_budget = 1 AND t.category_id = ?
			  AND NOT EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id)
		`, budgetID, catID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m, bInt string
			var bScale int
			if err := rows.Scan(&m, &bInt, &bScale); err != nil {
				rows.Close()
				return err
			}
			if len(m) == 7 {
				monthSet[m] = struct{}{}
				dst[m] += MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		// Sum frozen base_amount directly from split sub_transactions matching catID.
		sRows, err := tx.Query(`
			SELECT substr(t.date, 1, 7), st.base_amount_int, st.base_amount_scale
			FROM sub_transactions st
			JOIN transactions t ON t.id = st.transaction_id
			JOIN positions pos ON pos.id = t.position_id
			WHERE t.budget_id = ? AND pos.on_budget = 1 AND st.category_id = ?
		`, budgetID, catID)
		if err != nil {
			return err
		}
		defer sRows.Close()
		for sRows.Next() {
			var m, bInt string
			var bScale int
			if err := sRows.Scan(&m, &bInt, &bScale); err != nil {
				sRows.Close()
				return err
			}
			if len(m) == 7 {
				monthSet[m] = struct{}{}
				dst[m] += MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
			}
		}
		if err := sRows.Err(); err != nil {
			sRows.Close()
			return err
		}
		sRows.Close()
		return nil
	}

	if err := loadCatActivity(sourceCategoryID, actSrc); err != nil {
		return err
	}
	if err := loadCatActivity(targetCategoryID, actDst); err != nil {
		return err
	}

	type mbRow struct {
		month    string
		budMinor int64
		handling string
	}
	budSrc := make(map[string]mbRow)
	budDst := make(map[string]mbRow)

	loadCatMB := func(catID string, dst map[string]mbRow) error {
		rows, err := tx.Query(`
			SELECT month, budgeted_int, budgeted_scale, overspending_handling
			FROM monthly_budgets
			WHERE budget_id = ? AND category_id = ?
		`, budgetID, catID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r mbRow
			var bInt string
			var bScale int
			if err := rows.Scan(&r.month, &bInt, &bScale, &r.handling); err != nil {
				return err
			}
			r.budMinor = MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
			if len(r.month) == 7 {
				monthSet[r.month] = struct{}{}
				dst[r.month] = r
			}
		}
		return rows.Err()
	}
	if err := loadCatMB(sourceCategoryID, budSrc); err != nil {
		return err
	}
	if err := loadCatMB(targetCategoryID, budDst); err != nil {
		return err
	}

	// Chronological overspending reconciliation in pure integer minor units:
	// adj(m+1) = overMerged(m) - (overSrc(m) + overDst(m))
	adjByMonth := make(map[string]int64)
	if len(monthSet) > 0 {
		allM := make([]string, 0, len(monthSet))
		for m := range monthSet {
			allM = append(allM, m)
		}
		sort.Strings(allM)
		walk := expandMonthRange(allM[0], allM[len(allM)-1])

		var carrySrc, carryDst, carryMerged int64
		srcPreDebt := isPreYNABDebtCategory(sourceCategoryID)
		dstPreDebt := isPreYNABDebtCategory(targetCategoryID)

		for _, m := range walk {
			bS, hS := budSrc[m].budMinor, budSrc[m].handling
			bD, hD := budDst[m].budMinor, budDst[m].handling
			aS, aD := actSrc[m], actDst[m]

			availS := carrySrc + bS + aS
			var overS int64
			if availS < 0 && hS != "Confined" && !srcPreDebt {
				overS = availS
				carrySrc = 0
			} else {
				carrySrc = availS
			}

			availD := carryDst + bD + aD
			var overD int64
			if availD < 0 && hD != "Confined" && !dstPreDebt {
				overD = availD
				carryDst = 0
			} else {
				carryDst = availD
			}

			hM := ""
			if hS == "Confined" || hD == "Confined" {
				hM = "Confined"
			}
			availM := carryMerged + bS + bD + aS + aD
			var overM int64
			if availM < 0 && hM != "Confined" && !dstPreDebt {
				overM = availM
				carryMerged = 0
			} else {
				carryMerged = availM
			}

			if adj := overM - (overS + overD); adj != 0 {
				nextM := nextMonthYM(m)
				adjByMonth[nextM] += adj
				carryMerged += adj
			}
		}
	}

	// 2. Reassign all entity references from sourceCategoryID -> targetCategoryID.
	if _, err := tx.Exec(`UPDATE transactions SET category_id = ? WHERE budget_id = ? AND category_id = ?`, targetCategoryID, budgetID, sourceCategoryID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions SET category_id = ?
		WHERE category_id = ? AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, targetCategoryID, sourceCategoryID, budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE scheduled_transactions SET category_id = ? WHERE budget_id = ? AND category_id = ?`, targetCategoryID, budgetID, sourceCategoryID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE payees SET auto_fill_category_id = ? WHERE budget_id = ? AND auto_fill_category_id = ?`, targetCategoryID, budgetID, sourceCategoryID); err != nil {
		return err
	}

	// 3. Merge monthly_budgets: sum exact budgeted per month in Go and preserve 'Confined'.
	mergedMB := make(map[string]mbRow)
	for m, d := range budDst {
		mergedMB[m] = d
	}
	for m, s := range budSrc {
		cur := mergedMB[m]
		cur.month = m
		cur.budMinor += s.budMinor
		if s.handling == "Confined" {
			cur.handling = "Confined"
		}
		mergedMB[m] = cur
	}
	for m, adj := range adjByMonth {
		if adj == 0 {
			continue
		}
		cur := mergedMB[m]
		cur.month = m
		cur.budMinor += adj
		mergedMB[m] = cur
	}
	for m, r := range mergedMB {
		if _, err := tx.Exec(`
			INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
				budgeted_int = excluded.budgeted_int,
				budgeted_scale = excluded.budgeted_scale,
				overspending_handling = excluded.overspending_handling
		`, budgetID, m, targetCategoryID, DecimalFromInt64(r.budMinor, baseDP).IntString(), baseDP, r.handling); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`DELETE FROM monthly_budgets WHERE budget_id = ? AND category_id = ?`, budgetID, sourceCategoryID); err != nil {
		return err
	}
	if err := reconcileCategoryHoldingsTx(tx, budgetID, sourceCategoryID, targetCategoryID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM categories WHERE id = ? AND budget_id = ?`, sourceCategoryID, budgetID); err != nil {
		return err
	}
	reanchorCategoryBudgetsTx(tx, budgetID, targetCategoryID, baseCurrency, baseDP)
	deleteCategoryAnchorsTx(tx, budgetID, sourceCategoryID)
	return nil
}

// MergeCategories atomically merges sourceCategoryID into targetCategoryID within the same budget.
func (v *Vault) MergeCategories(budgetID, sourceCategoryID, targetCategoryID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := MergeCategoriesTx(tx, budgetID, sourceCategoryID, targetCategoryID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListPayees returns all payees for a budget.
func (v *Vault) ListPayees(budgetID string) ([]Payee, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	rows, err := v.db.Query(`
		SELECT id, budget_id, name, target_account_id, auto_fill_category_id
		FROM payees
		WHERE budget_id = ?
		ORDER BY name COLLATE NOCASE ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Payee
	for rows.Next() {
		var p Payee
		if err := rows.Scan(&p.ID, &p.BudgetID, &p.Name, &p.TargetAccountID, &p.AutoFillCatID); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	if list == nil {
		list = []Payee{}
	}
	return list, rows.Err()
}

func ensurePayeeTx(tx *sql.Tx, budgetID, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	var existingID string
	err := tx.QueryRow(`SELECT id FROM payees WHERE budget_id = ? AND lower(name) = lower(?) LIMIT 1`, budgetID, name).Scan(&existingID)
	if err == nil && existingID != "" {
		return existingID, nil
	}
	newID := uuid.NewString()
	if _, err := tx.Exec(`
		INSERT INTO payees (id, budget_id, name, target_account_id, auto_fill_category_id)
		VALUES (?, ?, ?, '', '')
	`, newID, budgetID, name); err != nil {
		return "", err
	}
	return newID, nil
}

// MaxMonetaryMilliunits bounds user-supplied wire milliunits (1e15 = 1e12 major units),
// staying safely inside exact 53-bit IEEE-754 integers with >9000x headroom below math.MaxInt64.
const MaxMonetaryMilliunits int64 = 1_000_000_000_000_000

const (
	MaxAutofillAvgMonths = 120
	minBudgetYear        = 1900
	maxBudgetYear        = 2200
)

func shiftMonthYM(ym string, deltaMonths int) string {
	t, err := time.Parse("2006-01", ym)
	if err != nil {
		return ym
	}
	return t.AddDate(0, deltaMonths, 0).Format("2006-01")
}

func validateMonthYM(month string) error {
	if len(month) != 7 {
		return fmt.Errorf("invalid month %q: expected YYYY-MM", month)
	}
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return fmt.Errorf("invalid month %q: expected YYYY-MM", month)
	}
	if y := t.Year(); y < minBudgetYear || y > maxBudgetYear {
		return fmt.Errorf("invalid month %q: year must be between %d and %d", month, minBudgetYear, maxBudgetYear)
	}
	return nil
}

func isPreYNABDebtCategory(catID string) bool {
	return strings.Contains(catID, "Category/PreYNABDebt/")
}

// SetCategoryBudget upserts the budgeted amount (wire milliunits -> exact integer minor units) for a category in a YYYY-MM month.
func (v *Vault) SetCategoryBudget(budgetID, month, categoryID string, budgeted int64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	if err := validateMonthYM(month); err != nil {
		return err
	}
	if strings.TrimSpace(categoryID) == "" {
		return fmt.Errorf("categoryId is required")
	}
	if budgeted > MaxMonetaryMilliunits || budgeted < -MaxMonetaryMilliunits {
		return fmt.Errorf("budgeted amount exceeds maximum allowed range")
	}
	var baseCurrency string
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	budMinor := MilliToMinor(budgeted, baseDP)
	if _, err := v.db.Exec(`
		INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling)
		VALUES (?, ?, ?, ?, ?, '')
		ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
			budgeted_int = excluded.budgeted_int,
			budgeted_scale = excluded.budgeted_scale
	`, budgetID, month, categoryID, DecimalFromInt64(budMinor, baseDP).IntString(), baseDP); err != nil {
		return err
	}
	recordBudgetAnchor(v.db, v.db, budgetID, month, categoryID, baseCurrency, budMinor, baseDP)
	return nil
}

// SetOverspendingHandling toggles YNAB4-style "Confined" (red arrow) vs default overspending carryover.
func (v *Vault) SetOverspendingHandling(budgetID, month, categoryID, handling string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	if err := validateMonthYM(month); err != nil {
		return err
	}
	if strings.TrimSpace(categoryID) == "" {
		return fmt.Errorf("categoryId is required")
	}
	if handling != "" && handling != "Confined" {
		return fmt.Errorf("invalid overspendingHandling %q: expected '' or 'Confined'", handling)
	}
	var baseCurrency string
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	_, err := v.db.Exec(`
		INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling)
		VALUES (?, ?, ?, '0', ?, ?)
		ON CONFLICT(budget_id, month, category_id) DO UPDATE SET overspending_handling = excluded.overspending_handling
	`, budgetID, month, categoryID, baseDP, handling)
	return err
}

// SetCategoryAutofill configures a category's monthly autofill mode ("", "target", "recurring", "avg")
// and its mode-specific parameter (target milliunits for "target", lookback avgMonths for "avg").
func (v *Vault) SetCategoryAutofill(budgetID, categoryID, mode string, target *int64, avgMonths int) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	categoryID = strings.TrimSpace(categoryID)
	if budgetID == "" || categoryID == "" {
		return fmt.Errorf("budgetId and categoryId are required")
	}

	normMode := strings.ToLower(strings.TrimSpace(mode))
	if normMode == "none" {
		normMode = AutofillModeNone
	}

	var baseCurrency string
	if err := v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
		return fmt.Errorf("budget not found: %w", err)
	}
	baseDP := CurrencyDecimalPlaces(baseCurrency)

	var targetMinor any = nil
	storeAvgMonths := 0

	switch normMode {
	case AutofillModeNone:
		// Clear all autofill parameters.
	case AutofillModeTarget:
		if target == nil {
			return fmt.Errorf("target amount is required for target autofill mode")
		}
		if *target < 0 {
			return fmt.Errorf("target amount must be non-negative")
		}
		if *target > MaxMonetaryMilliunits {
			return fmt.Errorf("target amount exceeds maximum allowed range")
		}
		targetMinor = MilliToMinor(*target, baseDP)
	case AutofillModeRecurring:
		// No extra parameters.
	case AutofillModeAvg:
		if avgMonths < 1 || avgMonths > MaxAutofillAvgMonths {
			return fmt.Errorf("lookback months must be between 1 and %d", MaxAutofillAvgMonths)
		}
		storeAvgMonths = avgMonths
	default:
		return fmt.Errorf("invalid autofill mode %q: expected '', 'target', 'recurring', or 'avg'", mode)
	}

	var targetIntArg any = nil
	var targetScaleArg any = nil
	if tm, ok := targetMinor.(int64); ok {
		targetIntArg = DecimalFromInt64(tm, baseDP).IntString()
		targetScaleArg = baseDP
	}
	res, err := v.db.Exec(`
		UPDATE categories
		SET autofill_mode = ?, target_amount_int = ?, target_amount_scale = ?, autofill_avg_months = ?
		WHERE id = ? AND budget_id = ?
	`, normMode, targetIntArg, targetScaleArg, storeAvgMonths, categoryID, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("category not found in budget")
	}
	var anchorTarget *int64
	if tm, ok := targetMinor.(int64); ok {
		anchorTarget = &tm
	}
	recordTargetAnchor(v.db, v.db, budgetID, categoryID, baseCurrency, anchorTarget, baseDP)
	return nil
}

// SetCategoryTarget sets or clears (when target == nil) the optional fixed monthly target amount
// (wire milliunits -> exact integer base-currency minor units) on a category.
func (v *Vault) SetCategoryTarget(budgetID, categoryID string, target *int64) error {
	if target == nil {
		return v.SetCategoryAutofill(budgetID, categoryID, AutofillModeNone, nil, 0)
	}
	return v.SetCategoryAutofill(budgetID, categoryID, AutofillModeTarget, target, 0)
}

type mbEntry struct {
	budMinor int64
	handling string
}

type budgetSimInput struct {
	allCatIDs       []string
	catExists       map[string]bool
	activity        map[string]map[string]int64
	uncatCash       map[string]int64
	monthlyBudgeted map[string]map[string]mbEntry
	walkMonths      []string
	targetMonth     string
}

type budgetSimResult struct {
	prevCarry        map[string]int64 // category carryover entering targetMonth (previous month leftover)
	targetAvail      map[string]int64 // category available at end of targetMonth
	toBeBudgeted     int64
	incomeTarget     int64
	overspentLastMon int64
}

func simulateBudgetMonths(in budgetSimInput) budgetSimResult {
	catCarry := make(map[string]int64, len(in.allCatIDs))
	prevCarry := make(map[string]int64, len(in.allCatIDs))
	targetAvail := make(map[string]int64, len(in.allCatIDs))

	var (
		cumIncome         int64
		cumUncatCash      int64
		cumBudgeted       int64
		cumOverspentToTBB int64
		pendingDeferred   int64
		pendingOverspent  int64
		incomeTarget      int64
		overspentLastMon  int64
	)

	for _, m := range in.walkMonths {
		overspentIntoThisMonth := pendingOverspent
		cumOverspentToTBB += overspentIntoThisMonth
		pendingOverspent = 0

		mAct := in.activity[m]
		mBud := in.monthlyBudgeted[m]
		cumUncatCash += in.uncatCash[m]

		incomeM := pendingDeferred
		if mAct != nil {
			incomeM += mAct[CatImmediateIncome]
			pendingDeferred = mAct[CatDeferredIncome]
		} else {
			pendingDeferred = 0
		}
		cumIncome += incomeM

		// Account for any budgeted amounts targeting categories not in current category list
		for cid, ent := range mBud {
			if !in.catExists[cid] {
				cumBudgeted += ent.budMinor
			}
		}

		for _, cid := range in.allCatIDs {
			if m == in.targetMonth {
				prevCarry[cid] = catCarry[cid]
			}

			var b, a int64
			var handling string
			if mBud != nil {
				b = mBud[cid].budMinor
				handling = mBud[cid].handling
			}
			if mAct != nil {
				a = mAct[cid]
			}
			cumBudgeted += b
			avail := catCarry[cid] + b + a

			if m == in.targetMonth {
				targetAvail[cid] = avail
			}

			// Classic YNAB4 Pre-YNAB Debt categories always confine negative debt balances
			// forward in the category rather than deducting them from next month's TBB.
			if avail < 0 && handling != "Confined" && !isPreYNABDebtCategory(cid) {
				pendingOverspent += avail
				catCarry[cid] = 0
			} else {
				catCarry[cid] = avail
			}
		}

		if m == in.targetMonth {
			incomeTarget = incomeM
			overspentLastMon = overspentIntoThisMonth
		}
	}

	return budgetSimResult{
		prevCarry:        prevCarry,
		targetAvail:      targetAvail,
		toBeBudgeted:     cumIncome + cumUncatCash - cumBudgeted + cumOverspentToTBB,
		incomeTarget:     incomeTarget,
		overspentLastMon: overspentLastMon,
	}
}

// AutoBudgetMonth calculates and sets the budgeted allocation for targetMonth on every active
// (non-hidden) category that has an autofill mode configured:
//   - target:    allocated = target - previous_month_leftover (negative when overfunded, pulling excess back to To Be Budgeted)
//   - recurring: allocated = previous_month_budgeted
//   - avg:       allocated = avg_outflow(N prev months) - previous_month_leftover (negative when overfunded)
//
// Categories without an autofill mode are left untouched. Expenses in targetMonth do not
// increase the auto-set allocation.
func (v *Vault) AutoBudgetMonth(budgetID, targetMonth string) (*AutoBudgetResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	targetMonth = strings.TrimSpace(targetMonth)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if err := validateMonthYM(targetMonth); err != nil {
		return nil, err
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var currencyCode string
	if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&currencyCode); err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	baseDP := CurrencyDecimalPlaces(currencyCode)

	groups, err := listCategoryGroupsDB(tx, budgetID)
	if err != nil {
		return nil, err
	}

	allCatIDs := make([]string, 0)
	catExists := make(map[string]bool)
	type autofillCat struct {
		catID       string
		mode        string
		targetMinor int64
		avgMonths   int
	}
	var configured []autofillCat
	skippedCount := 0
	for _, g := range groups {
		for _, c := range g.Categories {
			allCatIDs = append(allCatIDs, c.ID)
			catExists[c.ID] = true
			if g.Hidden || c.Hidden {
				continue
			}
			mode := c.AutofillMode
			if mode == "" && c.TargetAmount != nil {
				mode = AutofillModeTarget
			}
			switch mode {
			case AutofillModeTarget:
				if c.TargetAmount != nil {
					configured = append(configured, autofillCat{
						catID:       c.ID,
						mode:        AutofillModeTarget,
						targetMinor: MilliToMinor(*c.TargetAmount, baseDP),
					})
				} else {
					skippedCount++
				}
			case AutofillModeRecurring:
				configured = append(configured, autofillCat{
					catID: c.ID,
					mode:  AutofillModeRecurring,
				})
			case AutofillModeAvg:
				if c.AutofillAvgMonths >= 1 {
					configured = append(configured, autofillCat{
						catID:     c.ID,
						mode:      AutofillModeAvg,
						avgMonths: c.AutofillAvgMonths,
					})
				} else {
					skippedCount++
				}
			default:
				skippedCount++
			}
		}
	}

	if len(configured) == 0 {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &AutoBudgetResult{
			Month:          targetMonth,
			UpdatedCount:   0,
			SkippedCount:   skippedCount,
			TotalAllocated: 0,
		}, nil
	}

	// Load on-budget frozen base_amount_minor for split sub_transactions and regular transactions.
	type rawSub struct {
		catID     string
		baseMinor int64
	}
	subsByTx := make(map[string][]rawSub)
	subRows, err := tx.Query(`
		SELECT st.transaction_id, st.category_id, st.base_amount_int, st.base_amount_scale
		FROM sub_transactions st
		JOIN transactions t ON t.id = st.transaction_id
		JOIN positions pos ON pos.id = t.position_id
		WHERE t.budget_id = ? AND pos.on_budget = 1
		ORDER BY st.rowid ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer subRows.Close()
	for subRows.Next() {
		var txID, cid, bInt string
		var bScale int
		if err := subRows.Scan(&txID, &cid, &bInt, &bScale); err != nil {
			subRows.Close()
			return nil, err
		}
		subsByTx[txID] = append(subsByTx[txID], rawSub{catID: cid, baseMinor: MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)})
	}
	if err := subRows.Err(); err != nil {
		subRows.Close()
		return nil, err
	}
	subRows.Close()

	activity := make(map[string]map[string]int64)
	uncatCash := make(map[string]int64)
	monthSet := make(map[string]struct{})
	monthSet[targetMonth] = struct{}{}

	addActivity := func(m, catID string, baseMinor int64) {
		if len(m) != 7 {
			return
		}
		monthSet[m] = struct{}{}
		if catID == CatImmediateIncome || catID == CatDeferredIncome || catExists[catID] {
			if activity[m] == nil {
				activity[m] = make(map[string]int64)
			}
			activity[m][catID] += baseMinor
		} else {
			uncatCash[m] += baseMinor
		}
	}

	txRows, err := tx.Query(`
		SELECT t.id, substr(t.date, 1, 7), t.category_id, t.base_amount_int, t.base_amount_scale
		FROM transactions t
		JOIN positions pos ON pos.id = t.position_id
		WHERE t.budget_id = ? AND pos.on_budget = 1
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer txRows.Close()
	for txRows.Next() {
		var txID, m, cid, bInt string
		var bScale int
		if err := txRows.Scan(&txID, &m, &cid, &bInt, &bScale); err != nil {
			txRows.Close()
			return nil, err
		}
		baseMinor := MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
		if subs := subsByTx[txID]; len(subs) > 0 {
			for _, s := range subs {
				if s.catID != "" {
					addActivity(m, s.catID, s.baseMinor)
				} else if len(m) == 7 {
					monthSet[m] = struct{}{}
					uncatCash[m] += s.baseMinor
				}
			}
		} else if cid != "" && cid != CatSplit {
			addActivity(m, cid, baseMinor)
		} else if len(m) == 7 && baseMinor != 0 {
			monthSet[m] = struct{}{}
			uncatCash[m] += baseMinor
		}
	}
	if err := txRows.Err(); err != nil {
		txRows.Close()
		return nil, err
	}
	txRows.Close()

	monthlyBudgeted := make(map[string]map[string]mbEntry)
	mbRows, err := tx.Query(`
		SELECT month, category_id, budgeted_int, budgeted_scale, overspending_handling
		FROM monthly_budgets
		WHERE budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer mbRows.Close()
	for mbRows.Next() {
		var m, cid, bInt, handling string
		var bScale int
		if err := mbRows.Scan(&m, &cid, &bInt, &bScale, &handling); err != nil {
			mbRows.Close()
			return nil, err
		}
		if len(m) != 7 {
			continue
		}
		monthSet[m] = struct{}{}
		if monthlyBudgeted[m] == nil {
			monthlyBudgeted[m] = make(map[string]mbEntry)
		}
		monthlyBudgeted[m][cid] = mbEntry{budMinor: MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP), handling: handling}
	}
	if err := mbRows.Err(); err != nil {
		mbRows.Close()
		return nil, err
	}
	mbRows.Close()

	minMonth := targetMonth
	for m := range monthSet {
		if m < minMonth {
			minMonth = m
		}
	}
	walkMonths := expandMonthRange(minMonth, targetMonth)

	sim := simulateBudgetMonths(budgetSimInput{
		allCatIDs:       allCatIDs,
		catExists:       catExists,
		activity:        activity,
		uncatCash:       uncatCash,
		monthlyBudgeted: monthlyBudgeted,
		walkMonths:      walkMonths,
		targetMonth:     targetMonth,
	})

	stmt, err := tx.Prepare(`
		INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling)
		VALUES (?, ?, ?, ?, ?, '')
		ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
			budgeted_int = excluded.budgeted_int,
			budgeted_scale = excluded.budgeted_scale
	`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()

	prevMonth := shiftMonthYM(targetMonth, -1)
	var totalAllocMinor int64
	for _, ac := range configured {
		var allocMinor int64
		switch ac.mode {
		case AutofillModeTarget:
			prevLeftover := sim.prevCarry[ac.catID]
			allocMinor = ac.targetMinor - prevLeftover
		case AutofillModeRecurring:
			if mBudPrev := monthlyBudgeted[prevMonth]; mBudPrev != nil {
				allocMinor = mBudPrev[ac.catID].budMinor
			}
		case AutofillModeAvg:
			var sumOutflowMinor int64
			for i := 1; i <= ac.avgMonths; i++ {
				m := shiftMonthYM(targetMonth, -i)
				if mAct := activity[m]; mAct != nil {
					// Activity is negative for outflows, positive for inflows/refunds.
					sumOutflowMinor += -mAct[ac.catID]
				}
			}
			var avgOutflowMinor int64
			if sumOutflowMinor > 0 {
				avgOutflowMinor = int64(math.RoundToEven(float64(sumOutflowMinor) / float64(ac.avgMonths)))
			}
			prevLeftover := sim.prevCarry[ac.catID]
			allocMinor = avgOutflowMinor - prevLeftover
		}
		if _, err := stmt.Exec(budgetID, targetMonth, ac.catID, DecimalFromInt64(allocMinor, baseDP).IntString(), baseDP); err != nil {
			return nil, err
		}
		ensureMetaAnchorTx(tx, budgetID, targetMonth, ac.catID, currencyCode, allocMinor, baseDP)
		totalAllocMinor += allocMinor
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &AutoBudgetResult{
		Month:          targetMonth,
		UpdatedCount:   len(configured),
		SkippedCount:   skippedCount,
		TotalAllocated: MinorToMilli(totalAllocMinor, baseDP),
	}, nil
}

// GetBudgetMonth calculates the complete zero-based envelope budget for a given YYYY-MM month.
func (v *Vault) GetBudgetMonth(budgetID, targetMonth string) (*BudgetMonthView, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.getBudgetMonthLocked(budgetID, targetMonth)
}

// getBudgetMonthLocked computes the budget month view; the caller must already hold v.mu (read or write).
func (v *Vault) getBudgetMonthLocked(budgetID, targetMonth string) (*BudgetMonthView, error) {
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	if len(targetMonth) != 7 {
		targetMonth = time.Now().Format("2006-01")
	}

	var currencyCode string
	if err := v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&currencyCode); err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	baseDP := CurrencyDecimalPlaces(currencyCode)
	rates, err := LoadFXRatesMap(v.db, currencyCode)
	if err != nil {
		return nil, err
	}

	groups, err := listCategoryGroupsDB(v.db, budgetID)
	if err != nil {
		return nil, err
	}

	// Build known category set up front so orphaned/deleted categories reconcile cleanly to TBB.
	allCatIDs := make([]string, 0)
	catExists := make(map[string]bool)
	for _, g := range groups {
		for _, c := range g.Categories {
			allCatIDs = append(allCatIDs, c.ID)
			catExists[c.ID] = true
		}
	}

	// Pre-load frozen integer base_amount_minor for split sub_transactions on on-budget accounts.
	type rawSub struct {
		catID     string
		baseMinor int64
	}
	subsByTx := make(map[string][]rawSub)
	subRows, err := v.db.Query(`
		SELECT st.transaction_id, st.category_id, st.base_amount_int, st.base_amount_scale
		FROM sub_transactions st
		JOIN transactions t ON t.id = st.transaction_id
		JOIN positions pos ON pos.id = t.position_id
		WHERE t.budget_id = ? AND pos.on_budget = 1
		ORDER BY st.rowid ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer subRows.Close()
	for subRows.Next() {
		var txID, cid, bInt string
		var bScale int
		if err := subRows.Scan(&txID, &cid, &bInt, &bScale); err != nil {
			subRows.Close()
			return nil, err
		}
		subsByTx[txID] = append(subsByTx[txID], rawSub{catID: cid, baseMinor: MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)})
	}
	if err := subRows.Err(); err != nil {
		subRows.Close()
		return nil, err
	}
	subRows.Close()

	// Single-pass aggregation in exact integer base-currency minor units:
	// - Budget math (Income, Outflows, Overspent, Available, ToBeBudgeted) sums ONLY frozen integer
	//   base_amount_minor (zero floating-point math, zero sub-cent residues, zero live FX drift).
	// - Current Net Worth valuation (OnBudgetCash, TrackingBalance, NetWorth) converts each transaction's
	//   native amount_minor using live fx_rates into base minor units.
	var onBudgetCashMinor, onBudgetMarketMinor, trackingBalanceMinor int64
	activity := make(map[string]map[string]int64)
	uncatCash := make(map[string]int64)
	monthSet := make(map[string]struct{})
	monthSet[targetMonth] = struct{}{}

	addActivity := func(m, catID string, baseMinor int64) {
		if len(m) != 7 {
			return
		}
		monthSet[m] = struct{}{}
		if catID == CatImmediateIncome || catID == CatDeferredIncome || catExists[catID] {
			if activity[m] == nil {
				activity[m] = make(map[string]int64)
			}
			activity[m][catID] += baseMinor
		} else {
			uncatCash[m] += baseMinor
		}
	}

	type posNetWorth struct {
		accID        string
		onBudget     bool
		kind         string
		quoteCur     string
		prec         int
		priceDec     Decimal
		qtyDec       Decimal
		liveCashBase int64
	}
	posNW := make(map[string]*posNetWorth)
	accHasSec := make(map[string]bool)

	txRows, err := v.db.Query(`
		SELECT t.id, substr(t.date, 1, 7), t.category_id, t.amount_int, t.amount_scale,
		       t.quantity_int, t.quantity_scale, t.base_amount_int, t.base_amount_scale,
		       pos.id, pos.account_id, pos.on_budget, ast.kind, ast.quote_currency, ast.precision,
		       ast.unit_price_int, ast.unit_price_scale
		FROM transactions t
		JOIN positions pos ON pos.id = t.position_id
		JOIN assets ast ON ast.id = pos.asset_id
		WHERE t.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer txRows.Close()
	for txRows.Next() {
		var txID, m, cid, amtInt, qtyInt, baseInt, posID, accID, kind, quoteCur, priceInt string
		var dp, qtyScale, baseScale, onBInt, prec, priceScale int
		if err := txRows.Scan(&txID, &m, &cid, &amtInt, &dp, &qtyInt, &qtyScale, &baseInt, &baseScale,
			&posID, &accID, &onBInt, &kind, &quoteCur, &prec, &priceInt, &priceScale); err != nil {
			txRows.Close()
			return nil, err
		}
		amtMinor := MustDecimalFromDB(amtInt, dp).Int64AtScale(dp)
		qtyDec := MustDecimalFromDB(qtyInt, qtyScale)
		baseMinor := MustDecimalFromDB(baseInt, baseScale).Int64AtScale(baseDP)
		priceDec := MustDecimalFromDB(priceInt, priceScale)
		onBudget := onBInt != 0
		if quoteCur == "" {
			quoteCur = currencyCode
		}
		if kind == AssetKindSecurity {
			accHasSec[accID] = true
		}
		entry := posNW[posID]
		if entry == nil {
			entry = &posNetWorth{accID: accID, onBudget: onBudget, kind: kind, quoteCur: quoteCur, prec: prec, priceDec: priceDec, qtyDec: ZeroDecimal(prec)}
			posNW[posID] = entry
		}
		entry.qtyDec = entry.qtyDec.Add(qtyDec)

		var liveBase int64
		if kind == AssetKindCash {
			liveRate := liveRateForCurrency(rates, quoteCur, currencyCode)
			liveBase = ConvertMinorWithRate(amtMinor, dp, liveRate, baseDP)
			entry.liveCashBase += liveBase
		}

		if !onBudget {
			continue
		}
		if kind == AssetKindCash {
			// Per-transaction live FX valuation for on-budget cash matches SetBaseCurrency per-tx rescaling
			// identically to the cent and reflects live FX changes on foreign on-budget cash.
			onBudgetCashMinor += liveBase
			onBudgetMarketMinor += liveBase
		} else {
			// On-budget security positions stay on frozen book value for OnBudgetCash / Budget math
			// (TBB + TotalAvailable == OnBudgetCash invariant), while NetWorth uses live market value.
			onBudgetCashMinor += baseMinor
		}

		// Pure integer frozen base minor units for zero-based budget math.
		if subs := subsByTx[txID]; len(subs) > 0 {
			for _, s := range subs {
				if s.catID != "" {
					addActivity(m, s.catID, s.baseMinor)
				} else if len(m) == 7 {
					monthSet[m] = struct{}{}
					uncatCash[m] += s.baseMinor
				}
			}
		} else if cid != "" && cid != CatSplit {
			addActivity(m, cid, baseMinor)
		} else if len(m) == 7 && baseMinor != 0 {
			monthSet[m] = struct{}{}
			uncatCash[m] += baseMinor
		}
	}
	if err := txRows.Err(); err != nil {
		txRows.Close()
		return nil, err
	}
	txRows.Close()

	// Compute live Net Worth readout for off-budget positions and on-budget security positions.
	for _, entry := range posNW {
		if entry.onBudget && entry.kind == AssetKindCash {
			continue
		}
		var liveBaseMinor int64
		if entry.kind == AssetKindCash {
			if entry.qtyDec.IsZero() && accHasSec[entry.accID] {
				liveBaseMinor = 0
			} else {
				liveBaseMinor = entry.liveCashBase
			}
		} else if !entry.qtyDec.IsZero() {
			qDP := CurrencyDecimalPlaces(entry.quoteCur)
			qMinor := positionMarketValueQuoteMinorDec(entry.kind, entry.qtyDec, entry.priceDec, qDP)
			fx := liveRateForCurrency(rates, entry.quoteCur, currencyCode)
			liveBaseMinor = ConvertMinorWithRate(qMinor, qDP, fx, baseDP)
		}
		if entry.onBudget {
			onBudgetMarketMinor += liveBaseMinor
		} else {
			trackingBalanceMinor += liveBaseMinor
		}
	}

	// Load all monthly_budgets entries as exact minor units.
	monthlyBudgeted := make(map[string]map[string]mbEntry)
	mbRows, err := v.db.Query(`
		SELECT month, category_id, budgeted_int, budgeted_scale, overspending_handling
		FROM monthly_budgets
		WHERE budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer mbRows.Close()
	for mbRows.Next() {
		var m, cid, bInt, handling string
		var bScale int
		if err := mbRows.Scan(&m, &cid, &bInt, &bScale, &handling); err != nil {
			mbRows.Close()
			return nil, err
		}
		if len(m) != 7 {
			continue
		}
		monthSet[m] = struct{}{}
		if monthlyBudgeted[m] == nil {
			monthlyBudgeted[m] = make(map[string]mbEntry)
		}
		monthlyBudgeted[m][cid] = mbEntry{budMinor: MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP), handling: handling}
	}
	if err := mbRows.Err(); err != nil {
		mbRows.Close()
		return nil, err
	}
	mbRows.Close()

	// Build contiguous chronological months from earliest to max(latest, targetMonth)
	availableMonths := make([]string, 0, len(monthSet))
	for m := range monthSet {
		availableMonths = append(availableMonths, m)
	}
	sort.Strings(availableMonths)

	minMonth := targetMonth
	if len(availableMonths) > 0 && availableMonths[0] < minMonth {
		minMonth = availableMonths[0]
	}
	walkMonths := expandMonthRange(minMonth, targetMonth)

	// Chronological simulation in pure integer base-currency minor units up to targetMonth.
	sim := simulateBudgetMonths(budgetSimInput{
		allCatIDs:       allCatIDs,
		catExists:       catExists,
		activity:        activity,
		uncatCash:       uncatCash,
		monthlyBudgeted: monthlyBudgeted,
		walkMonths:      walkMonths,
		targetMonth:     targetMonth,
	})
	targetAvail := sim.targetAvail
	toBeBudgetedMinor := sim.toBeBudgeted
	incomeTarget := sim.incomeTarget
	overspentLastMon := sim.overspentLastMon

	// Assemble response groups, converting exact integer base minor units -> wire milliunits via MinorToMilli.
	resGroups := make([]MasterCategoryBudgetGroup, 0, len(groups))
	var totalBudgetedMinor, totalActivityMinor, totalAvailableMinor int64
	mBudTarget := monthlyBudgeted[targetMonth]
	mActTarget := activity[targetMonth]

	for _, g := range groups {
		mg := MasterCategoryBudgetGroup{
			MasterCategoryID: g.ID,
			Name:             g.Name,
			Hidden:           g.Hidden,
			SortableIndex:    g.SortableIndex,
			Categories:       make([]CategoryBudgetRow, 0, len(g.Categories)),
		}
		var gBud, gAct, gAvail int64
		for _, c := range g.Categories {
			var b, a int64
			var handling string
			if mBudTarget != nil {
				b = mBudTarget[c.ID].budMinor
				handling = mBudTarget[c.ID].handling
			}
			if handling == "" && isPreYNABDebtCategory(c.ID) {
				handling = "Confined"
			}
			if mActTarget != nil {
				a = mActTarget[c.ID]
			}
			av := targetAvail[c.ID]

			gBud += b
			gAct += a
			gAvail += av

			mg.Categories = append(mg.Categories, CategoryBudgetRow{
				CategoryID:           c.ID,
				MasterCategoryID:     c.MasterCategoryID,
				Name:                 c.Name,
				Hidden:               c.Hidden,
				SortableIndex:        c.SortableIndex,
				Budgeted:             MinorToMilli(b, baseDP),
				Activity:             MinorToMilli(a, baseDP),
				Available:            MinorToMilli(av, baseDP),
				OverspendingHandling: handling,
				TargetAmount:         c.TargetAmount,
				AutofillMode:         c.AutofillMode,
				AutofillAvgMonths:    c.AutofillAvgMonths,
				IsSavings:            c.IsSavings,
			})
		}
		mg.Budgeted = MinorToMilli(gBud, baseDP)
		mg.Activity = MinorToMilli(gAct, baseDP)
		mg.Available = MinorToMilli(gAvail, baseDP)
		totalBudgetedMinor += gBud
		totalActivityMinor += gAct
		totalAvailableMinor += gAvail
		resGroups = append(resGroups, mg)
	}

	return &BudgetMonthView{
		BudgetID:         budgetID,
		Month:            targetMonth,
		CurrencyCode:     currencyCode,
		DecimalPlaces:    baseDP,
		ToBeBudgeted:     MinorToMilli(toBeBudgetedMinor, baseDP),
		IncomeThisMonth:  MinorToMilli(incomeTarget, baseDP),
		TotalBudgeted:    MinorToMilli(totalBudgetedMinor, baseDP),
		TotalActivity:    MinorToMilli(totalActivityMinor, baseDP),
		TotalAvailable:   MinorToMilli(totalAvailableMinor, baseDP),
		OverspentLastMon: MinorToMilli(overspentLastMon, baseDP),
		OnBudgetCash:     MinorToMilli(onBudgetCashMinor, baseDP),
		TrackingBalance:  MinorToMilli(trackingBalanceMinor, baseDP),
		NetWorth:         MinorToMilli(onBudgetMarketMinor+trackingBalanceMinor, baseDP),
		AvailableMonths:  availableMonths,
		Groups:           resGroups,
	}, nil
}

func expandMonthRange(startYM, endYM string) []string {
	st, err1 := time.Parse("2006-01", startYM)
	en, err2 := time.Parse("2006-01", endYM)
	if err1 != nil || err2 != nil || st.After(en) {
		return []string{endYM}
	}
	var res []string
	cur := st
	for !cur.After(en) {
		res = append(res, cur.Format("2006-01"))
		cur = cur.AddDate(0, 1, 0)
	}
	return res
}

func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return "%" + strings.ToLower(s) + "%"
}

// ListTransactions queries transactions with optional account, supercharged search
// (timeframe tokens, column filters with negation & blank matching, amount ranges, and fuzzy free-text),
// and category filters.
func (v *Vault) ListTransactions(budgetID, accountID, search, categoryID string, limit, offset int) (*TransactionListResult, error) {
	return v.ListTransactionsFiltered(TransactionFilterRequest{
		BudgetID:   budgetID,
		AccountID:  accountID,
		Search:     search,
		CategoryID: categoryID,
		Limit:      limit,
		Offset:     offset,
	})
}

// ListTransactionsFiltered queries transactions with optional positionId, accountId, assetId,
// supercharged search, and category filters.
func (v *Vault) ListTransactionsFiltered(req TransactionFilterRequest) (*TransactionListResult, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	accountID := strings.TrimSpace(req.AccountID)
	positionID := strings.TrimSpace(req.PositionID)
	assetID := strings.TrimSpace(req.AssetID)
	search := req.Search
	categoryID := strings.TrimSpace(req.CategoryID)
	limit := req.Limit
	offset := req.Offset
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	baseWhere := []string{"t.budget_id = ?"}
	baseArgs := []any{budgetID}

	if positionID != "" {
		baseWhere = append(baseWhere, "t.position_id = ?")
		baseArgs = append(baseArgs, positionID)
	}
	if accountID != "" {
		baseWhere = append(baseWhere, "t.account_id = ?")
		baseArgs = append(baseArgs, accountID)
	}
	if assetID != "" {
		baseWhere = append(baseWhere, "pos.asset_id = ?")
		baseArgs = append(baseArgs, assetID)
	}
	if categoryID != "" {
		baseWhere = append(baseWhere, "(t.category_id = ? OR EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND st.category_id = ?))")
		baseArgs = append(baseArgs, categoryID, categoryID)
		if accountID == "" && positionID == "" && assetID == "" {
			baseWhere = append(baseWhere, "COALESCE(pos.on_budget, 0) = 1")
		}
	}

	parsed := parseTransactionSearch(search)
	if len(parsed.sqlClauses) > 0 {
		baseWhere = append(baseWhere, parsed.sqlClauses...)
		baseArgs = append(baseArgs, parsed.sqlArgs...)
	}

	exactWhere := append([]string{}, baseWhere...)
	exactArgs := append([]any{}, baseArgs...)
	for _, term := range parsed.bareTerms {
		c, a := bareTermSQLClause(term)
		exactWhere = append(exactWhere, c)
		exactArgs = append(exactArgs, a...)
	}

	whereClause := strings.Join(exactWhere, " AND ")

	baseCurrency := "USD"
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	summaryCurrency := baseCurrency
	useNativeAmount := false
	if positionID != "" {
		var pKind, pCode, pQuote string
		if perr := v.db.QueryRow(`
			SELECT ast.kind, ast.code, ast.quote_currency
			FROM positions p JOIN assets ast ON ast.id = p.asset_id
			WHERE p.id = ? AND p.budget_id = ?
		`, positionID, budgetID).Scan(&pKind, &pCode, &pQuote); perr == nil && pKind == AssetKindCash {
			if pCode != "" {
				summaryCurrency = pCode
			} else if pQuote != "" {
				summaryCurrency = pQuote
			}
			useNativeAmount = true
		}
	} else if accountID != "" && assetID == "" {
		var posCount int
		_ = v.db.QueryRow(`SELECT COUNT(*) FROM positions WHERE budget_id = ? AND account_id = ?`, budgetID, accountID).Scan(&posCount)
		if posCount <= 1 {
			if _, _, aCode, aKind, qCur, _, _, perr := resolveAccountPrimaryPositionTx(v.db, budgetID, accountID); perr == nil && aKind == AssetKindCash {
				if qCur != "" {
					summaryCurrency = qCur
				} else if aCode != "" {
					summaryCurrency = aCode
				}
				useNativeAmount = true
			}
		}
	}

	var totalCount int
	var totalInflow, totalOutflow int64
	if useNativeAmount {
		//nolint:gosec // parameterized placeholders only
		countSQL := fmt.Sprintf(`
			SELECT t.amount_int, t.amount_scale
			FROM transactions t
			JOIN accounts a ON a.id = t.account_id
			LEFT JOIN positions pos ON pos.id = t.position_id
			LEFT JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			LEFT JOIN master_categories mc ON mc.id = c.master_category_id
			WHERE %s
		`, whereClause)
		cRows, err := v.db.Query(countSQL, exactArgs...)
		if err != nil {
			return nil, err
		}
		defer cRows.Close()
		for cRows.Next() {
			var aInt string
			var aScale int
			if err := cRows.Scan(&aInt, &aScale); err != nil {
				return nil, err
			}
			totalCount++
			milli := MinorToMilli(MustDecimalFromDB(aInt, aScale).Int64AtScale(aScale), aScale)
			if milli > 0 {
				totalInflow += milli
			} else if milli < 0 {
				totalOutflow += milli
			}
		}
		if err := cRows.Err(); err != nil {
			return nil, err
		}
		_ = cRows.Close()
	} else {
		// All Accounts / Multi-Position / Security / Asset Group: sum exact frozen base_amount in Base Currency.
		//nolint:gosec // parameterized placeholders only
		countSQL := fmt.Sprintf(`
			SELECT t.base_amount_int, t.base_amount_scale
			FROM transactions t
			JOIN accounts a ON a.id = t.account_id
			LEFT JOIN positions pos ON pos.id = t.position_id
			LEFT JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			LEFT JOIN master_categories mc ON mc.id = c.master_category_id
			WHERE %s
		`, whereClause)
		cRows, err := v.db.Query(countSQL, exactArgs...)
		if err != nil {
			return nil, err
		}
		defer cRows.Close()
		var infMinor, outfMinor int64
		for cRows.Next() {
			var bInt string
			var bScale int
			if err := cRows.Scan(&bInt, &bScale); err != nil {
				return nil, err
			}
			totalCount++
			bm := MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
			if bm > 0 {
				infMinor += bm
			} else if bm < 0 {
				outfMinor += bm
			}
		}
		if err := cRows.Err(); err != nil {
			return nil, err
		}
		_ = cRows.Close()
		totalInflow = MinorToMilli(infMinor, baseDP)
		totalOutflow = MinorToMilli(outfMinor, baseDP)
	}

	// Fetch distinct calendar months (YYYY-MM, descending) in this budget for the register timeframe picker.
	availMonths := make([]string, 0)
	if mRows, merr := v.db.Query(`
		SELECT DISTINCT substr(date, 1, 7)
		FROM transactions
		WHERE budget_id = ? AND length(date) >= 7
		ORDER BY 1 DESC
	`, budgetID); merr == nil {
		defer mRows.Close()
		for mRows.Next() {
			var ym string
			if err := mRows.Scan(&ym); err == nil && len(ym) == 7 {
				availMonths = append(availMonths, ym)
			}
		}
		_ = mRows.Err()
		_ = mRows.Close()
	}

	// Fuzzy fallback: when bare free-text terms exist and exact substring LIKE returned 0 matches,
	// evaluate typo-tolerant / ordered-subsequence fuzzy matching over candidates matching all structured SQL filters.
	if totalCount == 0 && len(parsed.bareTerms) > 0 {
		fuzzyTxs, fTotal, fInflow, fOutflow, err := v.listTransactionsFuzzyFallback(
			strings.Join(baseWhere, " AND "),
			baseArgs,
			parsed.bareTerms,
			accountID,
			baseCurrency,
			baseDP,
			limit,
			offset,
		)
		if err != nil {
			return nil, err
		}
		return &TransactionListResult{
			Transactions:    fuzzyTxs,
			CurrencyCode:    summaryCurrency,
			TotalCount:      fTotal,
			TotalInflow:     fInflow,
			TotalOutflow:    fOutflow,
			AvailableMonths: availMonths,
		}, nil
	}

	//nolint:gosec // parameterized placeholders only
	querySQL := fmt.Sprintf(`
		SELECT `+txSelectColsV20+`
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN positions tpos ON tpos.id = t.transfer_position_id
		LEFT JOIN assets tast ON tast.id = tpos.asset_id
		LEFT JOIN transactions tt ON tt.id = t.transfer_transaction_id
		LEFT JOIN sub_transactions st_link ON st_link.id = t.transfer_transaction_id
		WHERE %s
		ORDER BY t.date DESC, t.rowid DESC
		LIMIT ? OFFSET ?
	`, whereClause)
	qArgs := append(append([]any{}, exactArgs...), limit, offset)

	rows, err := v.db.Query(querySQL, qArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	txs := make([]Transaction, 0)
	txIdx := make(map[string]int)
	var splitIDs []string

	for rows.Next() {
		t, err := scanTxV20(rows)
		if err != nil {
			return nil, err
		}
		if t.AccountCurrency == "" {
			t.AccountCurrency = baseCurrency
		}
		if t.ExchangeRate <= 0 {
			t.ExchangeRate = 1.0
		}
		if t.FXRate <= 0 {
			t.FXRate = 1.0
		}
		if t.CategoryName == "" {
			switch t.CategoryID {
			case CatImmediateIncome:
				t.CategoryName = "Income: Available This Month"
			case CatDeferredIncome:
				t.CategoryName = "Income: Available Next Month"
			case CatSplit:
				t.CategoryName = "Split Transaction"
				splitIDs = append(splitIDs, t.ID)
			default:
				if t.TransferAccountID != "" {
					t.CategoryName = "Transfer"
				}
			}
		}
		txIdx[t.ID] = len(txs)
		txs = append(txs, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fetch sub_transactions for any split transactions in this page
	if len(splitIDs) > 0 {
		placeholders := make([]string, len(splitIDs))
		sArgs := make([]any, len(splitIDs))
		for i, id := range splitIDs {
			placeholders[i] = "?"
			sArgs[i] = id
		}
		sRows, err := v.db.Query(fmt.Sprintf(`
			SELECT `+subTxSelectColsV20+`
			FROM sub_transactions st
			LEFT JOIN categories c ON c.id = st.category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			LEFT JOIN positions stpos ON stpos.id = st.transfer_position_id
			LEFT JOIN assets stast ON stast.id = stpos.asset_id
			WHERE st.transaction_id IN (%s)
			ORDER BY st.rowid ASC
		`, strings.Join(placeholders, ",")), sArgs...)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		for sRows.Next() {
			st, err := scanSubTxV20(sRows)
			if err != nil {
				return nil, err
			}
			if st.CategoryName == "" {
				if st.CategoryID == CatImmediateIncome {
					st.CategoryName = "Income: Available This Month"
				} else if st.CategoryID == CatDeferredIncome {
					st.CategoryName = "Income: Available Next Month"
				} else if st.TransferAccountID != "" {
					st.CategoryName = "Transfer"
				}
			}
			if idx, ok := txIdx[st.TransactionID]; ok {
				txs[idx].SubTransactions = append(txs[idx].SubTransactions, st)
			}
		}
		if err := sRows.Err(); err != nil {
			return nil, err
		}
	}

	return &TransactionListResult{
		Transactions:    txs,
		CurrencyCode:    summaryCurrency,
		TotalCount:      totalCount,
		TotalInflow:     totalInflow,
		TotalOutflow:    totalOutflow,
		AvailableMonths: availMonths,
	}, nil
}

const txSelectColsV20 = `
	t.id, t.budget_id, t.account_id, a.name, COALESCE(ast.quote_currency, ''),
	t.position_id, COALESCE(ast.id, ''), COALESCE(ast.code, ''), COALESCE(ast.kind, 'cash'), COALESCE(ast.precision, 2),
	t.date, t.amount_int, t.amount_scale, t.quantity_int, t.quantity_scale, t.unit_price_int, t.unit_price_scale,
	t.base_amount_int, t.base_amount_scale,
	t.payee_id, COALESCE(p.name, ''),
	t.category_id, COALESCE(c.name, ''), COALESCE(mc.name, ''),
	t.memo, t.cleared, t.flag, t.transfer_account_id, t.transfer_position_id, t.transfer_transaction_id,
	COALESCE(tast.quote_currency, ''), t.exchange_rate_int, t.exchange_rate_scale, t.fx_rate_int, t.fx_rate_scale,
	COALESCE(tt.amount_int, st_link.amount_int, '0'), COALESCE(tt.amount_scale, st_link.amount_scale, 2), t.matched_tx_id
`

const subTxSelectColsV20 = `
	st.id, st.transaction_id, st.category_id, COALESCE(c.name, ''),
	st.amount_int, st.amount_scale, st.base_amount_int, st.base_amount_scale,
	st.memo, st.flag, st.payee_id, COALESCE(sp.name, ''), st.transfer_account_id, st.transfer_position_id, st.transfer_transaction_id,
	COALESCE(stast.quote_currency, ''), st.exchange_rate_int, st.exchange_rate_scale, st.transfer_amount_int, st.transfer_amount_scale
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTxV20(s rowScanner) (Transaction, error) {
	var t Transaction
	var amtInt, qtyInt, priceInt, baseInt, exInt, fxInt, trAmtInt string
	var qtyScale, priceScale, exScale, fxScale, trAmtScale int
	if err := s.Scan(
		&t.ID, &t.BudgetID, &t.AccountID, &t.AccountName, &t.AccountCurrency,
		&t.PositionID, &t.AssetID, &t.AssetCode, &t.AssetKind, &t.AssetPrecision,
		&t.Date, &amtInt, &t.DecimalPlaces, &qtyInt, &qtyScale, &priceInt, &priceScale,
		&baseInt, &t.BaseDecimalPlaces,
		&t.PayeeID, &t.PayeeName,
		&t.CategoryID, &t.CategoryName, &t.MasterCatName,
		&t.Memo, &t.Cleared, &t.Flag, &t.TransferAccountID, &t.TransferPositionID, &t.TransferTxID,
		&t.TransferCurrency, &exInt, &exScale, &fxInt, &fxScale, &trAmtInt, &trAmtScale, &t.MatchedTxID,
	); err != nil {
		return Transaction{}, err
	}
	amtDec := MustDecimalFromDB(amtInt, t.DecimalPlaces)
	qtyDec := MustDecimalFromDB(qtyInt, qtyScale)
	priceDec := MustDecimalFromDB(priceInt, priceScale)
	baseDec := MustDecimalFromDB(baseInt, t.BaseDecimalPlaces)
	t.AmountMinor = amtDec.Int64AtScale(t.DecimalPlaces)
	t.Amount = MinorToMilli(t.AmountMinor, t.DecimalPlaces)
	t.AmountDecimal = amtDec.String()
	t.QuantityScaled = qtyDec.Int64AtScale(t.AssetPrecision)
	t.QuantityDecimal = qtyDec.TrimString()
	t.UnitPriceMicros = priceDec.Int64AtScale(6)
	t.UnitPriceDecimal = priceDec.TrimString()
	t.BaseAmountMinor = baseDec.Int64AtScale(t.BaseDecimalPlaces)
	t.BaseAmountDecimal = baseDec.String()
	t.ExchangeRate = MustDecimalFromDB(exInt, exScale).Float64()
	t.FXRate = MustDecimalFromDB(fxInt, fxScale).Float64()
	t.TransferAmount = MinorToMilli(MustDecimalFromDB(trAmtInt, trAmtScale).Int64AtScale(trAmtScale), trAmtScale)
	return t, nil
}

func scanSubTxV20(s rowScanner) (SubTransaction, error) {
	var st SubTransaction
	var amtInt, baseInt, exInt, trAmtInt string
	var exScale, trAmtScale int
	if err := s.Scan(
		&st.ID, &st.TransactionID, &st.CategoryID, &st.CategoryName,
		&amtInt, &st.DecimalPlaces, &baseInt, &st.BaseDecimalPlaces,
		&st.Memo, &st.Flag, &st.PayeeID, &st.PayeeName, &st.TransferAccountID, &st.TransferPositionID, &st.TransferTxID,
		&st.TransferCurrency, &exInt, &exScale, &trAmtInt, &trAmtScale,
	); err != nil {
		return SubTransaction{}, err
	}
	amtDec := MustDecimalFromDB(amtInt, st.DecimalPlaces)
	baseDec := MustDecimalFromDB(baseInt, st.BaseDecimalPlaces)
	st.AmountMinor = amtDec.Int64AtScale(st.DecimalPlaces)
	st.Amount = MinorToMilli(st.AmountMinor, st.DecimalPlaces)
	st.BaseAmountMinor = baseDec.Int64AtScale(st.BaseDecimalPlaces)
	st.ExchangeRate = MustDecimalFromDB(exInt, exScale).Float64()
	st.TransferAmount = MustDecimalFromDB(trAmtInt, trAmtScale).Int64AtScale(3)
	return st, nil
}

func (v *Vault) listTransactionsFuzzyFallback(
	baseWhereClause string,
	baseArgs []any,
	bareTerms []string,
	accountID string,
	baseCurrency string,
	baseDP int,
	limit, offset int,
) ([]Transaction, int, int64, int64, error) {
	//nolint:gosec // parameterized placeholders only
	querySQL := fmt.Sprintf(`
		SELECT `+txSelectColsV20+`
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN positions tpos ON tpos.id = t.transfer_position_id
		LEFT JOIN assets tast ON tast.id = tpos.asset_id
		LEFT JOIN transactions tt ON tt.id = t.transfer_transaction_id
		LEFT JOIN sub_transactions st_link ON st_link.id = t.transfer_transaction_id
		WHERE %s
		ORDER BY t.date DESC, t.rowid DESC
	`, baseWhereClause)

	rows, err := v.db.Query(querySQL, baseArgs...)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	defer rows.Close()

	candidates := make([]Transaction, 0)
	candIdx := make(map[string]int)
	var splitIDs []string
	for rows.Next() {
		t, err := scanTxV20(rows)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		if t.AccountCurrency == "" {
			t.AccountCurrency = baseCurrency
		}
		if t.ExchangeRate <= 0 {
			t.ExchangeRate = 1.0
		}
		if t.FXRate <= 0 {
			t.FXRate = 1.0
		}
		if t.CategoryName == "" {
			switch t.CategoryID {
			case CatImmediateIncome:
				t.CategoryName = "Income: Available This Month"
			case CatDeferredIncome:
				t.CategoryName = "Income: Available Next Month"
			case CatSplit:
				t.CategoryName = "Split Transaction"
				splitIDs = append(splitIDs, t.ID)
			default:
				if t.TransferAccountID != "" {
					t.CategoryName = "Transfer"
				}
			}
		}
		candIdx[t.ID] = len(candidates)
		candidates = append(candidates, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, 0, err
	}

	// Hydrate split sub-transactions in batches of 400 (avoiding SQLite variable limits).
	for start := 0; start < len(splitIDs); start += 400 {
		end := start + 400
		if end > len(splitIDs) {
			end = len(splitIDs)
		}
		batch := splitIDs[start:end]
		placeholders := make([]string, len(batch))
		sArgs := make([]any, len(batch))
		for i, id := range batch {
			placeholders[i] = "?"
			sArgs[i] = id
		}
		sRows, err := v.db.Query(fmt.Sprintf(`
			SELECT `+subTxSelectColsV20+`
			FROM sub_transactions st
			LEFT JOIN categories c ON c.id = st.category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			LEFT JOIN positions stpos ON stpos.id = st.transfer_position_id
			LEFT JOIN assets stast ON stast.id = stpos.asset_id
			WHERE st.transaction_id IN (%s)
			ORDER BY st.rowid ASC
		`, strings.Join(placeholders, ",")), sArgs...)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		defer sRows.Close()
		for sRows.Next() {
			st, err := scanSubTxV20(sRows)
			if err != nil {
				sRows.Close()
				return nil, 0, 0, 0, err
			}
			if idx, ok := candIdx[st.TransactionID]; ok {
				candidates[idx].SubTransactions = append(candidates[idx].SubTransactions, st)
			}
		}
		if err := sRows.Err(); err != nil {
			sRows.Close()
			return nil, 0, 0, 0, err
		}
		sRows.Close()
	}

	matched := make([]Transaction, 0)
	var totalInflow, totalOutflow int64
	var infBaseMinor, outfBaseMinor int64

	for _, t := range candidates {
		var sb strings.Builder
		sb.WriteString(t.PayeeName)
		sb.WriteByte(' ')
		sb.WriteString(t.CategoryName)
		sb.WriteByte(' ')
		sb.WriteString(t.MasterCatName)
		sb.WriteByte(' ')
		sb.WriteString(t.Memo)
		sb.WriteByte(' ')
		sb.WriteString(t.AccountName)
		sb.WriteByte(' ')
		sb.WriteString(t.Date)
		sb.WriteByte(' ')
		fmt.Fprintf(&sb, "%.2f", math.Abs(float64(t.Amount))/1000.0)
		for _, st := range t.SubTransactions {
			sb.WriteByte(' ')
			sb.WriteString(st.PayeeName)
			sb.WriteByte(' ')
			sb.WriteString(st.CategoryName)
			sb.WriteByte(' ')
			sb.WriteString(st.Memo)
		}
		if !fuzzyMatchAllTerms(sb.String(), bareTerms) {
			continue
		}
		matched = append(matched, t)
		if accountID != "" {
			if t.Amount > 0 {
				totalInflow += t.Amount
			} else if t.Amount < 0 {
				totalOutflow += t.Amount
			}
		} else {
			if t.BaseAmountMinor > 0 {
				infBaseMinor += t.BaseAmountMinor
			} else if t.BaseAmountMinor < 0 {
				outfBaseMinor += t.BaseAmountMinor
			}
		}
	}

	if accountID == "" {
		totalInflow = MinorToMilli(infBaseMinor, baseDP)
		totalOutflow = MinorToMilli(outfBaseMinor, baseDP)
	}

	totalCount := len(matched)
	if offset >= totalCount {
		return []Transaction{}, totalCount, totalInflow, totalOutflow, nil
	}
	end := offset + limit
	if end > totalCount {
		end = totalCount
	}
	return matched[offset:end], totalCount, totalInflow, totalOutflow, nil
}

// GetTransaction loads a single transaction by ID (including hydrated split SubTransactions) in O(1).
func (v *Vault) GetTransaction(budgetID, txID string) (*Transaction, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	txID = strings.TrimSpace(txID)
	if budgetID == "" || txID == "" {
		return nil, fmt.Errorf("budgetId and txId are required")
	}

	baseCurrency := "USD"
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)

	t, err := scanTxV20(v.db.QueryRow(`
		SELECT `+txSelectColsV20+`
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN positions tpos ON tpos.id = t.transfer_position_id
		LEFT JOIN assets tast ON tast.id = tpos.asset_id
		LEFT JOIN transactions tt ON tt.id = t.transfer_transaction_id
		LEFT JOIN sub_transactions st_link ON st_link.id = t.transfer_transaction_id
		WHERE t.budget_id = ? AND t.id = ?
	`, budgetID, txID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("transaction %q not found", txID)
		}
		return nil, err
	}
	if t.AccountCurrency == "" {
		t.AccountCurrency = baseCurrency
	}
	if t.ExchangeRate <= 0 {
		t.ExchangeRate = 1.0
	}
	if t.FXRate <= 0 {
		t.FXRate = 1.0
	}
	if t.CategoryName == "" {
		switch t.CategoryID {
		case CatImmediateIncome:
			t.CategoryName = "Income: Available This Month"
		case CatDeferredIncome:
			t.CategoryName = "Income: Available Next Month"
		case CatSplit:
			t.CategoryName = "Split Transaction"
		default:
			if t.TransferAccountID != "" {
				t.CategoryName = "Transfer"
			}
		}
	}

	if t.CategoryID == CatSplit {
		sRows, err := v.db.Query(`
			SELECT `+subTxSelectColsV20+`
			FROM sub_transactions st
			LEFT JOIN categories c ON c.id = st.category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			LEFT JOIN positions stpos ON stpos.id = st.transfer_position_id
			LEFT JOIN assets stast ON stast.id = stpos.asset_id
			WHERE st.transaction_id = ?
			ORDER BY st.rowid ASC
		`, t.ID)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		for sRows.Next() {
			st, err := scanSubTxV20(sRows)
			if err != nil {
				return nil, err
			}
			if st.CategoryName == "" {
				if st.CategoryID == CatImmediateIncome {
					st.CategoryName = "Income: Available This Month"
				} else if st.CategoryID == CatDeferredIncome {
					st.CategoryName = "Income: Available Next Month"
				} else if st.TransferAccountID != "" {
					st.CategoryName = "Transfer"
				}
			}
			t.SubTransactions = append(t.SubTransactions, st)
		}
		if err := sRows.Err(); err != nil {
			return nil, err
		}
	}

	return &t, nil
}

// resolveTransferFX computes paired counter-leg native amount and point-in-time FX rates
// for both top-level transfers and split-line transfers.
func resolveTransferFX(tx *sql.Tx, baseCurrency, srcCurrency, targetCurrency string, srcAmount, reqTransferAmount int64, reqExchangeRate float64) (counterAmount int64, srcRate, counterRate float64, err error) {
	if strings.EqualFold(srcCurrency, targetCurrency) {
		if reqExchangeRate != 0 {
			if err := ValidateFXRate(reqExchangeRate); err != nil {
				return 0, 0, 0, err
			}
		}
		return -srcAmount, 1.0, 1.0, nil
	}

	if reqTransferAmount != 0 {
		if srcAmount != 0 && ((srcAmount > 0) == (reqTransferAmount > 0)) {
			return 0, 0, 0, fmt.Errorf("transferAmount (%d) must have opposite sign to amount (%d)", reqTransferAmount, srcAmount)
		}
		counterAmount = reqTransferAmount
		if srcAmount != 0 {
			srcRate = roundRate(math.Abs(float64(counterAmount)) / math.Abs(float64(srcAmount)))
		} else if reqExchangeRate != 0 {
			if err := ValidateFXRate(reqExchangeRate); err != nil {
				return 0, 0, 0, err
			}
			srcRate = reqExchangeRate
		} else {
			srcRate = 1.0
		}
	} else if reqExchangeRate != 0 {
		if err := ValidateFXRate(reqExchangeRate); err != nil {
			return 0, 0, 0, err
		}
		srcRate = reqExchangeRate
		counterAmount = -int64(math.Round(float64(srcAmount) * srcRate))
	} else {
		rates, rerr := LoadFXRatesMap(tx, baseCurrency)
		if rerr != nil {
			return 0, 0, 0, rerr
		}
		sRate := rates[strings.ToUpper(srcCurrency)]
		if ValidateFXRate(sRate) != nil {
			sRate = DefaultRateToBase(srcCurrency, baseCurrency)
		}
		dRate := rates[strings.ToUpper(targetCurrency)]
		if ValidateFXRate(dRate) != nil {
			dRate = DefaultRateToBase(targetCurrency, baseCurrency)
		}
		srcRate = roundRate(sRate / dRate)
		counterAmount = -int64(math.Round(float64(srcAmount) * srcRate))
	}
	if err := ValidateFXRate(srcRate); err != nil {
		return 0, 0, 0, err
	}
	counterRate = roundRate(1.0 / srcRate)
	return counterAmount, srcRate, counterRate, nil
}

// SaveTransaction creates or updates a transaction (including splits with optional sub-payees/transfers and top-level transfers),
// then executes any enabled Starlark automation hooks for on_transaction_added / on_transaction_updated.
func (v *Vault) SaveTransaction(req SaveTransactionRequest) (*Transaction, error) {
	isNew := strings.TrimSpace(req.ID) == ""
	saved, err := v.saveTransactionCore(req)
	if err != nil {
		return nil, err
	}
	ev := EventTransactionUpdated
	if isNew {
		ev = EventTransactionAdded
	}
	v.runAutomationHooksForTx(ev, saved, nil)
	return saved, nil
}

func (v *Vault) saveTransactionCore(req SaveTransactionRequest) (*Transaction, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	req.BudgetID = strings.TrimSpace(req.BudgetID)
	req.AccountID = strings.TrimSpace(req.AccountID)
	req.PositionID = strings.TrimSpace(req.PositionID)
	req.TransferAccountID = strings.TrimSpace(req.TransferAccountID)
	req.TransferPositionID = strings.TrimSpace(req.TransferPositionID)
	if req.BudgetID == "" || (req.AccountID == "" && req.PositionID == "") {
		return nil, fmt.Errorf("budgetId and accountId (or positionId) are required")
	}
	if req.Date == "" {
		req.Date = time.Now().Format("2006-01-02")
	} else if len(req.Date) != 10 {
		return nil, fmt.Errorf("invalid date %q: expected YYYY-MM-DD", req.Date)
	} else if _, err := time.Parse("2006-01-02", req.Date); err != nil {
		return nil, fmt.Errorf("invalid date %q: expected YYYY-MM-DD", req.Date)
	}
	if req.Cleared == "" {
		req.Cleared = "Uncleared"
	} else if req.Cleared != "Uncleared" && req.Cleared != "Cleared" && req.Cleared != "Reconciled" {
		return nil, fmt.Errorf("invalid cleared status %q", req.Cleared)
	}
	normFlag, flagErr := NormalizeFlagColor(req.Flag)
	if flagErr != nil {
		return nil, flagErr
	}
	req.Flag = normFlag
	if req.QuantityScaled != nil && (*req.QuantityScaled > MaxMonetaryMilliunits || *req.QuantityScaled < -MaxMonetaryMilliunits) {
		return nil, fmt.Errorf("quantityScaled out of supported range")
	}
	if req.UnitPriceMicros < 0 || req.UnitPriceMicros > MaxMonetaryMilliunits {
		return nil, fmt.Errorf("unitPriceMicros out of supported range")
	}
	if req.TransferPositionID != "" && req.PositionID != "" && req.TransferPositionID == req.PositionID {
		return nil, fmt.Errorf("cannot transfer to the same position")
	}
	if req.TransferPositionID == "" && req.TransferAccountID != "" && req.AccountID != "" && req.TransferAccountID == req.AccountID {
		return nil, fmt.Errorf("cannot transfer to the same account")
	}
	if len(req.SubTransactions) > 0 {
		if req.TransferAccountID != "" || req.TransferPositionID != "" {
			return nil, fmt.Errorf("split transaction cannot also be a top-level transfer")
		}
		var subSum int64
		for i := range req.SubTransactions {
			subFlag, sfErr := NormalizeFlagColor(req.SubTransactions[i].Flag)
			if sfErr != nil {
				return nil, sfErr
			}
			req.SubTransactions[i].Flag = subFlag
			subSum += req.SubTransactions[i].Amount
		}
		if subSum != req.Amount {
			return nil, fmt.Errorf("split sub-transactions sum (%d) does not match transaction amount (%d)", subSum, req.Amount)
		}
		req.CategoryID = CatSplit
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var srcAccName, srcCurrency, srcPosID, srcAssetID, srcAssetCode, srcAssetKind string
	var srcAssetPrec int
	var srcOnBudget bool
	if req.PositionID != "" {
		srcPosID = req.PositionID
		var posAccID string
		var onBInt int
		if err := tx.QueryRow(`
			SELECT p.account_id, acc.name, p.asset_id, ast.code, ast.kind, ast.quote_currency, ast.precision, p.on_budget
			FROM positions p
			JOIN accounts acc ON acc.id = p.account_id
			JOIN assets ast ON ast.id = p.asset_id
			WHERE p.id = ? AND p.budget_id = ?
		`, srcPosID, req.BudgetID).Scan(&posAccID, &srcAccName, &srcAssetID, &srcAssetCode, &srcAssetKind, &srcCurrency, &srcAssetPrec, &onBInt); err != nil {
			return nil, fmt.Errorf("position %q not found in budget: %w", srcPosID, err)
		}
		if req.AccountID != "" && req.AccountID != posAccID {
			return nil, fmt.Errorf("position %q does not belong to account %q", srcPosID, req.AccountID)
		}
		req.AccountID = posAccID
		srcOnBudget = onBInt != 0
	} else {
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, req.AccountID, req.BudgetID).Scan(&srcAccName); err != nil {
			return nil, fmt.Errorf("account not found in budget: %w", err)
		}
		pID, aID, aCode, aKind, qCur, aPrec, ob, perr := resolveAccountPrimaryPositionTx(tx, req.BudgetID, req.AccountID)
		if perr != nil {
			return nil, fmt.Errorf("position not found for account: %w", perr)
		}
		srcPosID, srcAssetID, srcAssetCode, srcAssetKind, srcCurrency, srcAssetPrec, srcOnBudget = pID, aID, aCode, aKind, qCur, aPrec, ob
	}
	var baseCurrency string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, req.BudgetID).Scan(&baseCurrency)
	if srcCurrency == "" {
		srcCurrency = baseCurrency
	}

	payeeName := strings.TrimSpace(req.PayeeName)
	var targetAccName, targetCurrency, targetPosID, targetAssetCode string
	var targetOnBudget bool
	isTransfer := req.TransferAccountID != "" || strings.TrimSpace(req.TransferPositionID) != ""
	srcCatID := req.CategoryID
	counterCatID := ""
	exchangeRate := 1.0
	counterExchangeRate := 1.0
	counterAmount := -req.Amount

	if isTransfer {
		if strings.TrimSpace(req.TransferPositionID) != "" {
			targetPosID = strings.TrimSpace(req.TransferPositionID)
			var onBInt int
			if err := tx.QueryRow(`
				SELECT p.account_id, acc.name, ast.code, ast.quote_currency, p.on_budget
				FROM positions p
				JOIN accounts acc ON acc.id = p.account_id
				JOIN assets ast ON ast.id = p.asset_id
				WHERE p.id = ? AND p.budget_id = ?
			`, targetPosID, req.BudgetID).Scan(&req.TransferAccountID, &targetAccName, &targetAssetCode, &targetCurrency, &onBInt); err != nil {
				return nil, fmt.Errorf("transfer position not found: %w", err)
			}
			targetOnBudget = onBInt != 0
		} else {
			if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, req.TransferAccountID, req.BudgetID).Scan(&targetAccName); err != nil {
				return nil, fmt.Errorf("transfer account not found: %w", err)
			}
			tpID, _, tCode, _, tCur, _, tOB, tperr := resolveAccountPrimaryPositionTx(tx, req.BudgetID, req.TransferAccountID)
			if tperr != nil {
				return nil, fmt.Errorf("transfer position not found: %w", tperr)
			}
			targetPosID, targetAssetCode, targetCurrency, targetOnBudget = tpID, tCode, tCur, tOB
		}
		if targetCurrency == "" {
			targetCurrency = baseCurrency
		}
		if targetPosID == srcPosID {
			return nil, fmt.Errorf("cannot transfer to the same position")
		}
		payeeName = smartTransferPayeeNameTx(tx, req.BudgetID, req.TransferAccountID, targetAccName, targetAssetCode)
		switch {
		case srcOnBudget && targetOnBudget:
			// On-budget to on-budget transfers do not change envelope balances.
			srcCatID = ""
			counterCatID = ""
		case !srcOnBudget && !targetOnBudget:
			// Tracking to tracking transfers do not affect the budget.
			srcCatID = ""
			counterCatID = ""
		case !srcOnBudget && targetOnBudget:
			// Tracking -> On-Budget transfer: category belongs on the On-Budget counter-row.
			srcCatID = ""
			counterCatID = req.CategoryID
		default:
			// On-Budget -> Tracking transfer: category belongs on the On-Budget source row.
			srcCatID = req.CategoryID
			counterCatID = ""
		}
		req.CategoryID = srcCatID

		// Point-in-time FX calculation for cross-currency transfers.
		var fxErr error
		counterAmount, exchangeRate, counterExchangeRate, fxErr = resolveTransferFX(
			tx, baseCurrency, srcCurrency, targetCurrency, req.Amount, req.TransferAmount, req.ExchangeRate,
		)
		if fxErr != nil {
			return nil, fxErr
		}
	}

	var payeeID string
	if isTransfer {
		payeeID, err = ensurePositionTransferPayeeTx(tx, req.BudgetID, req.TransferAccountID, targetPosID, payeeName)
	} else {
		var splitTransferAccID, splitTransferPosID string
		if req.CategoryID == CatSplit {
			for _, st := range req.SubTransactions {
				if strings.TrimSpace(st.TransferAccountID) != "" || strings.TrimSpace(st.TransferPositionID) != "" {
					splitTransferAccID = strings.TrimSpace(st.TransferAccountID)
					splitTransferPosID = strings.TrimSpace(st.TransferPositionID)
					break
				}
			}
		}
		if isReservedTransferPayeeName(payeeName) {
			if splitTransferAccID == "" && splitTransferPosID == "" {
				return nil, fmt.Errorf("payee name %q uses reserved 'Transfer :' prefix; select a transfer account instead", payeeName)
			}
			var tAccID, tPosID, tAccName, tAssetCode string
			if splitTransferPosID != "" {
				if err := tx.QueryRow(`
					SELECT p.account_id, acc.name, ast.code
					FROM positions p
					JOIN accounts acc ON acc.id = p.account_id
					JOIN assets ast ON ast.id = p.asset_id
					WHERE p.id = ? AND p.budget_id = ?
				`, splitTransferPosID, req.BudgetID).Scan(&tAccID, &tAccName, &tAssetCode); err != nil {
					return nil, fmt.Errorf("split transfer target position not found: %w", err)
				}
				tPosID = splitTransferPosID
			} else {
				if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, splitTransferAccID, req.BudgetID).Scan(&tAccName); err != nil {
					return nil, fmt.Errorf("split transfer target account not found: %w", err)
				}
				tpID, _, tCode, _, _, _, _, tperr := resolveAccountPrimaryPositionTx(tx, req.BudgetID, splitTransferAccID)
				if tperr != nil {
					return nil, fmt.Errorf("split transfer target position not found: %w", tperr)
				}
				tAccID, tPosID, tAssetCode = splitTransferAccID, tpID, tCode
			}
			canonical := smartTransferPayeeNameTx(tx, req.BudgetID, tAccID, tAccName, tAssetCode)
			payeeID, err = ensurePositionTransferPayeeTx(tx, req.BudgetID, tAccID, tPosID, canonical)
		} else {
			payeeID, err = ensurePayeeTx(tx, req.BudgetID, payeeName)
		}
	}
	if err != nil {
		return nil, err
	}

	isNew := req.ID == ""
	txID := req.ID
	var existingTransferTxID string
	var isSplitCounterLeg bool
	var isSecurityTradePair bool
	var linkedSubAmt, linkedSubAmtMinor int64
	var linkedSubDP int
	var existingQtyScaled, existingUnitPrice, existingBaseMinor int64
	var existingQtyDec, existingPriceDec Decimal
	srcFXToBase := LookupRateToBaseTx(tx, srcCurrency, baseCurrency)
	counterFXToBase := 1.0
	if isTransfer {
		counterFXToBase = LookupRateToBaseTx(tx, targetCurrency, baseCurrency)
	}
	if isNew {
		txID = uuid.NewString()
	} else {
		var existingAccID, existingPosID, existingTransferAccID, existingTransferPosID, existingCatID string
		var exAmtInt, exQtyInt, exPriceInt, exBaseInt, exRateInt, exFXInt string
		var exAmtScale, exQtyScale, exPriceScale, exBaseScale, exRateScale, exFXScale int
		if err := tx.QueryRow(`
			SELECT account_id, position_id, amount_int, amount_scale, quantity_int, quantity_scale,
			       unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
			       category_id, transfer_account_id, transfer_position_id, transfer_transaction_id,
			       exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
			FROM transactions WHERE id = ? AND budget_id = ?
		`, txID, req.BudgetID).Scan(&existingAccID, &existingPosID, &exAmtInt, &exAmtScale, &exQtyInt, &exQtyScale,
			&exPriceInt, &exPriceScale, &exBaseInt, &exBaseScale, &existingCatID, &existingTransferAccID,
			&existingTransferPosID, &existingTransferTxID, &exRateInt, &exRateScale, &exFXInt, &exFXScale); err != nil {
			return nil, fmt.Errorf("transaction not found: %w", err)
		}
		existingAmt := MinorToMilli(MustDecimalFromDB(exAmtInt, exAmtScale).Int64AtScale(exAmtScale), exAmtScale)
		existingQtyDec = MustDecimalFromDB(exQtyInt, exQtyScale)
		existingPriceDec = MustDecimalFromDB(exPriceInt, exPriceScale)
		existingQtyScaled = existingQtyDec.Int64AtScale(exQtyScale)
		existingUnitPrice = existingPriceDec.Int64AtScale(6)
		existingBaseMinor = MustDecimalFromDB(exBaseInt, exBaseScale).Int64AtScale(exBaseScale)
		existingFX := MustDecimalFromDB(exRateInt, exRateScale).Float64()
		existingFXToBase := MustDecimalFromDB(exFXInt, exFXScale).Float64()
		if req.AccountID != existingAccID {
			_, _ = tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND (id = ? OR matched_tx_id = ?)`, req.BudgetID, txID, txID)
		}
		// Preserve historical frozen fx_rate when editing within the same account/position currency.
		var existingAccCur string
		if existingPosID != "" {
			_ = tx.QueryRow(`SELECT ast.quote_currency FROM positions p JOIN assets ast ON ast.id = p.asset_id WHERE p.id = ?`, existingPosID).Scan(&existingAccCur)
		}
		if strings.EqualFold(existingAccCur, srcCurrency) && ValidateFXRate(existingFXToBase) == nil {
			srcFXToBase = existingFXToBase
		} else if !strings.EqualFold(existingAccCur, srcCurrency) {
			clearTxFXAnchor(tx, tx, txID)
		}
		if existingTransferTxID != "" {
			var lSubAmtInt string
			if err := tx.QueryRow(`SELECT amount_int, amount_scale FROM sub_transactions WHERE id = ?`, existingTransferTxID).Scan(&lSubAmtInt, &linkedSubDP); err == nil {
				linkedSubAmtMinor = MustDecimalFromDB(lSubAmtInt, linkedSubDP).Int64AtScale(linkedSubDP)
				linkedSubAmt = MinorToMilli(linkedSubAmtMinor, linkedSubDP)
				isSplitCounterLeg = true
				// Counter-leg spawned by a split transfer (or fee-split trade): allow metadata edits
				// (date, memo, cleared, flag), and for security counter-legs also allow updating QuantityScaled
				// (recomputing implied unit_price_micros so the parent cash split stays balanced).
				structuralChange := req.AccountID != existingAccID ||
					srcPosID != existingPosID ||
					(req.TransferAccountID != "" && req.TransferAccountID != existingTransferAccID) ||
					(req.TransferPositionID != "" && req.TransferPositionID != existingTransferPosID) ||
					len(req.SubTransactions) > 0
				if srcAssetKind != AssetKindSecurity {
					if req.Amount != existingAmt ||
						(req.TransferAmount != 0 && req.TransferAmount != linkedSubAmt) ||
						(req.ExchangeRate > 0 && math.Abs(req.ExchangeRate-existingFX) > 1e-4) {
						structuralChange = true
					}
				}
				if structuralChange {
					return nil, fmt.Errorf("this transfer is linked to a split transaction in another account; edit the parent split transaction to change amount, accounts, or FX rate")
				}
				req.TransferAccountID = existingTransferAccID
				targetPosID = existingTransferPosID
				srcCatID = existingCatID
				exchangeRate = existingFX
				counterAmount = linkedSubAmt
			} else {
				// Check if this existing 2-leg transfer pair involves a security on either leg (no-fee trade pair).
				var counterAssetKind string
				var counterOnBInt int
				_ = tx.QueryRow(`
					SELECT COALESCE(ast.kind, 'cash'), COALESCE(p.on_budget, 0)
					FROM transactions ct
					LEFT JOIN positions p ON p.id = ct.position_id
					LEFT JOIN assets ast ON ast.id = p.asset_id
					WHERE ct.id = ? AND ct.budget_id = ?
				`, existingTransferTxID, req.BudgetID).Scan(&counterAssetKind, &counterOnBInt)
				if srcAssetKind == AssetKindSecurity || counterAssetKind == AssetKindSecurity {
					isSecurityTradePair = true
					structuralChange := req.AccountID != existingAccID ||
						srcPosID != existingPosID ||
						(req.TransferAccountID != "" && req.TransferAccountID != existingTransferAccID) ||
						(req.TransferPositionID != "" && req.TransferPositionID != existingTransferPosID) ||
						len(req.SubTransactions) > 0
					if srcAssetKind != AssetKindSecurity {
						if req.Amount != existingAmt {
							structuralChange = true
						}
					}
					if structuralChange {
						return nil, fmt.Errorf("cannot change amount, quantity, or positions on an existing trade pair; delete and re-create the trade instead")
					}
					req.TransferAccountID = existingTransferAccID
					targetPosID = existingTransferPosID
					exchangeRate = existingFX
					if srcAssetKind == AssetKindCash && srcOnBudget && counterOnBInt == 0 {
						// Cross-scope on-budget cash leg: allow updating category_id.
						srcCatID = req.CategoryID
					} else {
						srcCatID = existingCatID
					}
					req.CategoryID = srcCatID
				} else if isTransfer && req.TransferAmount == 0 && req.ExchangeRate == 0 &&
					req.Amount == existingAmt && targetPosID == existingTransferPosID && existingFX > 0 {
					// Metadata-only edit on an existing cross-currency cash-to-cash transfer/FX conversion:
					// preserve the counter-leg's exact agreed amount & frozen exchange_rate instead of overwriting with live FX.
					var exCAmtInt, exCFXInt string
					var exCAmtScale, exCFXScale int
					if cerr := tx.QueryRow(`SELECT amount_int, amount_scale, exchange_rate_int, exchange_rate_scale FROM transactions WHERE id = ? AND budget_id = ?`, existingTransferTxID, req.BudgetID).Scan(&exCAmtInt, &exCAmtScale, &exCFXInt, &exCFXScale); cerr == nil {
						existingCounterAmt := MinorToMilli(MustDecimalFromDB(exCAmtInt, exCAmtScale).Int64AtScale(exCAmtScale), exCAmtScale)
						existingCounterFX := MustDecimalFromDB(exCFXInt, exCFXScale).Float64()
						if existingCounterAmt != 0 {
							counterAmount = existingCounterAmt
							exchangeRate = existingFX
							if existingCounterFX > 0 {
								counterExchangeRate = existingCounterFX
							} else {
								counterExchangeRate = 1.0 / existingFX
							}
						}
					}
				}
			}
		}
	}

	srcDP := CurrencyDecimalPlaces(srcCurrency)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	targetDP := srcDP
	if isTransfer {
		targetDP = CurrencyDecimalPlaces(targetCurrency)
	}
	srcAmtMinor := MilliToMinor(req.Amount, srcDP)
	srcAmtMilli := MinorToMilli(srcAmtMinor, srcDP)
	srcQtyScaled := srcAmtMinor
	srcUnitPrice := int64(1_000_000)
	srcQtyDec := DecimalFromInt64(srcQtyScaled, srcDP)
	srcPriceDec := DecimalFromInt64(1_000_000, 6)
	hasQtyDec := strings.TrimSpace(req.QuantityDecimal) != ""
	hasPriceDec := strings.TrimSpace(req.UnitPriceDecimal) != ""
	var reqQtyDec, reqPriceDec Decimal
	if hasQtyDec {
		parsed, perr := ParseDecimal(req.QuantityDecimal)
		if perr != nil {
			return nil, fmt.Errorf("invalid quantityDecimal %q: %w", req.QuantityDecimal, perr)
		}
		reqQtyDec = parsed.Rescale(srcAssetPrec)
	}
	if hasPriceDec {
		parsed, perr := ParseDecimal(req.UnitPriceDecimal)
		if perr != nil || parsed.IsNeg() {
			return nil, fmt.Errorf("invalid unitPriceDecimal %q", req.UnitPriceDecimal)
		}
		reqPriceDec = parsed
	}
	var srcBaseMinor int64
	if srcAssetKind == AssetKindSecurity {
		srcAmtMinor = 0
		srcAmtMilli = 0
		srcDP = srcAssetPrec
		if !isNew && req.QuantityScaled == nil && !hasQtyDec {
			srcQtyDec = existingQtyDec
			srcQtyScaled = existingQtyScaled
			srcPriceDec = existingPriceDec
			srcUnitPrice = existingUnitPrice
			if hasPriceDec {
				srcPriceDec = reqPriceDec
				srcUnitPrice = reqPriceDec.Int64AtScale(6)
			} else if req.UnitPriceMicros > 0 {
				srcUnitPrice = req.UnitPriceMicros
				srcPriceDec = DecimalFromInt64(req.UnitPriceMicros, 6)
			}
			srcBaseMinor = existingBaseMinor
		} else {
			if hasQtyDec {
				srcQtyDec = reqQtyDec
				srcQtyScaled = reqQtyDec.Int64AtScale(srcAssetPrec)
			} else if req.QuantityScaled != nil {
				srcQtyScaled = *req.QuantityScaled
				srcQtyDec = DecimalFromInt64(srcQtyScaled, srcAssetPrec)
			} else {
				srcQtyScaled = 0
				srcQtyDec = ZeroDecimal(srcAssetPrec)
			}
			if hasPriceDec {
				srcPriceDec = reqPriceDec
				srcUnitPrice = reqPriceDec.Int64AtScale(6)
			} else {
				srcUnitPrice = req.UnitPriceMicros
				srcPriceDec = DecimalFromInt64(srcUnitPrice, 6)
			}
			if !isNew && srcQtyDec.IsZero() && existingQtyDec.IsZero() && existingBaseMinor != 0 {
				srcBaseMinor = existingBaseMinor
			} else {
				quoteDP := CurrencyDecimalPlaces(srcCurrency)
				qMinor := positionMarketValueQuoteMinorDec(srcAssetKind, srcQtyDec, srcPriceDec, quoteDP)
				srcBaseMinor = ConvertMinorWithRate(qMinor, quoteDP, srcFXToBase, baseDP)
			}
		}
	} else {
		if hasQtyDec {
			srcQtyDec = reqQtyDec
			srcQtyScaled = reqQtyDec.Int64AtScale(srcDP)
		} else if req.QuantityScaled != nil {
			srcQtyScaled = *req.QuantityScaled
			srcQtyDec = DecimalFromInt64(srcQtyScaled, srcDP)
		}
		srcBaseMinor = ConvertMinorWithRate(srcAmtMinor, srcDP, srcFXToBase, baseDP)
	}
	var counterAmtMinor, counterAmtMilli, counterBaseMinor int64
	if isTransfer {
		counterAmtMinor = MilliToMinor(counterAmount, targetDP)
		counterAmtMilli = MinorToMilli(counterAmtMinor, targetDP)
		counterBaseMinor = ConvertMinorWithRate(counterAmtMinor, targetDP, counterFXToBase, baseDP)
	}

	var transferTxID string
	sExInt, sExScale := rateToDB(exchangeRate)
	sFXInt, sFXScale := rateToDB(srcFXToBase)
	if isNew {
		if isTransfer {
			transferTxID = uuid.NewString()
		}
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date, amount_int, amount_scale,
				quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, txID, req.BudgetID, req.AccountID, srcPosID, req.Date,
			DecimalFromInt64(srcAmtMinor, srcDP).IntString(), srcDP,
			srcQtyDec.IntString(), srcQtyDec.Scale,
			srcPriceDec.IntString(), srcPriceDec.Scale,
			DecimalFromInt64(srcBaseMinor, baseDP).IntString(), baseDP,
			payeeID, srcCatID, req.Memo, req.Cleared, req.Flag, req.TransferAccountID, targetPosID, transferTxID,
			sExInt, sExScale, sFXInt, sFXScale); err != nil {
			return nil, err
		}

		if isTransfer {
			counterPayeeName := smartTransferPayeeNameTx(tx, req.BudgetID, req.AccountID, srcAccName, srcAssetCode)
			counterPayeeID, err := ensurePositionTransferPayeeTx(tx, req.BudgetID, req.AccountID, srcPosID, counterPayeeName)
			if err != nil {
				return nil, err
			}
			cExInt, cExScale := rateToDB(counterExchangeRate)
			cFXInt, cFXScale := rateToDB(counterFXToBase)
			cAmtStr := DecimalFromInt64(counterAmtMinor, targetDP).IntString()
			cBaseStr := DecimalFromInt64(counterBaseMinor, baseDP).IntString()
			if _, err := tx.Exec(`
				INSERT INTO transactions (
					id, budget_id, account_id, position_id, date, amount_int, amount_scale,
					quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
					payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
					exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?, ?, ?, ?)
			`, transferTxID, req.BudgetID, req.TransferAccountID, targetPosID, req.Date,
				cAmtStr, targetDP, cAmtStr, targetDP, cBaseStr, baseDP,
				counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, srcPosID, txID, cExInt, cExScale, cFXInt, cFXScale); err != nil {
				return nil, err
			}
		}
	} else if isSplitCounterLeg {
		// Metadata-only update on a split-spawned counter-leg, or QuantityScaled update on a fee-split security counter-leg
		// (recomputing implied unit_price_micros from the linked cash principal so the parent cash split stays balanced).
		transferTxID = existingTransferTxID
		if srcAssetKind == AssetKindSecurity && req.QuantityScaled != nil && *req.QuantityScaled != existingQtyScaled {
			srcQtyScaled = *req.QuantityScaled
			srcBaseMinor = existingBaseMinor
			srcUnitPrice = existingUnitPrice
			cashMajor := math.Abs(float64(linkedSubAmtMinor)) / pow10Int(linkedSubDP)
			secUnits := math.Abs(float64(srcQtyScaled)) / assetScaleFactor(srcAssetPrec)
			if secUnits > 0 && cashMajor > 0 {
				if implied := int64(math.RoundToEven((cashMajor / secUnits) * 1e6)); implied > 0 {
					srcUnitPrice = implied
				}
			}
			if _, err := tx.Exec(`
				UPDATE transactions
				SET date = ?, memo = ?, cleared = ?, flag = ?, quantity_int = ?, quantity_scale = ?, unit_price_int = ?, unit_price_scale = 6
				WHERE id = ? AND budget_id = ?
			`, req.Date, req.Memo, req.Cleared, req.Flag,
				DecimalFromInt64(srcQtyScaled, srcAssetPrec).IntString(), srcAssetPrec,
				DecimalFromInt64(srcUnitPrice, 6).IntString(), txID, req.BudgetID); err != nil {
				return nil, err
			}
		} else {
			if srcAssetKind == AssetKindSecurity {
				srcQtyScaled = existingQtyScaled
				srcUnitPrice = existingUnitPrice
				srcBaseMinor = existingBaseMinor
			}
			if _, err := tx.Exec(`
				UPDATE transactions
				SET date = ?, memo = ?, cleared = ?, flag = ?
				WHERE id = ? AND budget_id = ?
			`, req.Date, req.Memo, req.Cleared, req.Flag, txID, req.BudgetID); err != nil {
				return nil, err
			}
		}
	} else if isSecurityTradePair {
		// Update on either leg of a no-fee security trade pair:
		// - Metadata-only edit (QuantityScaled == nil and UnitPriceMicros unchanged): sync only date/memo/flag.
		// - Security leg QuantityScaled / UnitPriceMicros edit: update security leg & keep paired cash leg balanced.
		transferTxID = existingTransferTxID
		secQtyOrPriceChanged := srcAssetKind == AssetKindSecurity &&
			((req.QuantityScaled != nil && *req.QuantityScaled != existingQtyScaled) ||
				(req.UnitPriceMicros > 0 && req.UnitPriceMicros != existingUnitPrice))
		if secQtyOrPriceChanged {
			newQty := existingQtyScaled
			if req.QuantityScaled != nil {
				newQty = *req.QuantityScaled
			}
			newPrice := existingUnitPrice
			if req.UnitPriceMicros > 0 {
				newPrice = req.UnitPriceMicros
			}
			quoteDP := CurrencyDecimalPlaces(srcCurrency)
			newQuoteMinor := positionMarketValueQuoteMinor(srcAssetKind, newQty, srcAssetPrec, newPrice, quoteDP)
			newBaseMinor := ConvertMinorWithRate(newQuoteMinor, quoteDP, srcFXToBase, baseDP)
			srcQtyScaled = newQty
			srcUnitPrice = newPrice
			srcBaseMinor = newBaseMinor

			if _, err := tx.Exec(`
				UPDATE transactions
				SET date = ?, memo = ?, cleared = ?, flag = ?, quantity_int = ?, quantity_scale = ?,
				    unit_price_int = ?, unit_price_scale = 6, base_amount_int = ?, base_amount_scale = ?
				WHERE id = ? AND budget_id = ?
			`, req.Date, req.Memo, req.Cleared, req.Flag,
				DecimalFromInt64(newQty, srcAssetPrec).IntString(), srcAssetPrec,
				DecimalFromInt64(newPrice, 6).IntString(),
				DecimalFromInt64(newBaseMinor, baseDP).IntString(), baseDP, txID, req.BudgetID); err != nil {
				return nil, err
			}
			if newPrice > 0 {
				now := time.Now().UTC().Format(time.RFC3339)
				npStr := DecimalFromInt64(newPrice, 6).IntString()
				_, _ = tx.Exec(`
					INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
					VALUES (?, ?, ?, 6, '0', 0, ?, 'trade', ?)
				`, srcAssetID, req.Date, npStr, srcCurrency, now)
				var maxDate string
				_ = tx.QueryRow(`SELECT COALESCE(MAX(date), '') FROM asset_prices WHERE asset_id = ?`, srcAssetID).Scan(&maxDate)
				if req.Date >= maxDate {
					_, _ = tx.Exec(`UPDATE assets SET unit_price_int = ?, unit_price_scale = 6, price_updated_at = ? WHERE id = ?`, npStr, now, srcAssetID)
				}
			}

			var counterKind, counterCode, cFXInt string
			var counterPrec, cFXScale int
			if cerr := tx.QueryRow(`
				SELECT COALESCE(ast.kind, 'cash'), COALESCE(ast.code, ''), COALESCE(ast.precision, 2), ct.fx_rate_int, ct.fx_rate_scale
				FROM transactions ct
				LEFT JOIN positions cp ON cp.id = ct.position_id
				LEFT JOIN assets ast ON ast.id = cp.asset_id
				WHERE ct.id = ? AND ct.budget_id = ?
			`, transferTxID, req.BudgetID).Scan(&counterKind, &counterCode, &counterPrec, &cFXInt, &cFXScale); cerr == nil && counterKind == AssetKindCash {
				counterFX := MustDecimalFromDB(cFXInt, cFXScale).Float64()
				counterCashMinor := -newQuoteMinor
				if !strings.EqualFold(counterCode, srcCurrency) && counterFX > 0 {
					counterCashMinor = ConvertMinorWithRate(-newBaseMinor, baseDP, 1.0/counterFX, counterPrec)
				}
				counterCashBase := -newBaseMinor
				cCashStr := DecimalFromInt64(counterCashMinor, counterPrec).IntString()
				cBaseStr := DecimalFromInt64(counterCashBase, baseDP).IntString()
				if _, err := tx.Exec(`
					UPDATE transactions
					SET date = ?, memo = ?, flag = ?, amount_int = ?, amount_scale = ?,
					    quantity_int = ?, quantity_scale = ?, base_amount_int = ?, base_amount_scale = ?
					WHERE id = ? AND budget_id = ?
				`, req.Date, req.Memo, req.Flag, cCashStr, counterPrec, cCashStr, counterPrec, cBaseStr, baseDP, transferTxID, req.BudgetID); err != nil {
					return nil, err
				}
			} else {
				if _, err := tx.Exec(`
					UPDATE transactions
					SET date = ?, memo = ?, flag = ?
					WHERE id = ? AND budget_id = ?
				`, req.Date, req.Memo, req.Flag, transferTxID, req.BudgetID); err != nil {
					return nil, err
				}
			}
		} else {
			if _, err := tx.Exec(`
				UPDATE transactions
				SET date = ?, memo = ?, cleared = ?, flag = ?, category_id = ?
				WHERE id = ? AND budget_id = ?
			`, req.Date, req.Memo, req.Cleared, req.Flag, srcCatID, txID, req.BudgetID); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`
				UPDATE transactions
				SET date = ?, memo = ?, flag = ?
				WHERE id = ? AND budget_id = ?
			`, req.Date, req.Memo, req.Flag, transferTxID, req.BudgetID); err != nil {
				return nil, err
			}
		}
	} else {
		switch {
		case isTransfer && existingTransferTxID != "":
			// Update existing transfer pair (including possible account, target account, or FX rate change).
			transferTxID = existingTransferTxID
			counterPayeeName := smartTransferPayeeNameTx(tx, req.BudgetID, req.AccountID, srcAccName, srcAssetCode)
			counterPayeeID, err := ensurePositionTransferPayeeTx(tx, req.BudgetID, req.AccountID, srcPosID, counterPayeeName)
			if err != nil {
				return nil, err
			}
			// Preserve existing counter fx_rate if target position currency hasn't changed.
			var oldCounterPosID, oldCFXInt string
			var oldCFXScale int
			if err := tx.QueryRow(`SELECT position_id, fx_rate_int, fx_rate_scale FROM transactions WHERE id = ? AND budget_id = ?`, transferTxID, req.BudgetID).Scan(&oldCounterPosID, &oldCFXInt, &oldCFXScale); err == nil {
				oldCounterFXToBase := MustDecimalFromDB(oldCFXInt, oldCFXScale).Float64()
				var oldCounterCur string
				if oldCounterPosID != "" {
					_ = tx.QueryRow(`SELECT ast.quote_currency FROM positions p JOIN assets ast ON ast.id = p.asset_id WHERE p.id = ?`, oldCounterPosID).Scan(&oldCounterCur)
				}
				if strings.EqualFold(oldCounterCur, targetCurrency) && ValidateFXRate(oldCounterFXToBase) == nil {
					counterFXToBase = oldCounterFXToBase
				}
			}
			counterBaseMinor = ConvertMinorWithRate(counterAmtMinor, targetDP, counterFXToBase, baseDP)
			cExInt, cExScale := rateToDB(counterExchangeRate)
			cFXInt, cFXScale := rateToDB(counterFXToBase)
			cAmtStr := DecimalFromInt64(counterAmtMinor, targetDP).IntString()
			cBaseStr := DecimalFromInt64(counterBaseMinor, baseDP).IntString()
			res, err := tx.Exec(`
				UPDATE transactions
				SET account_id = ?, position_id = ?, date = ?, amount_int = ?, amount_scale = ?,
				    quantity_int = ?, quantity_scale = ?, base_amount_int = ?, base_amount_scale = ?,
				    payee_id = ?, category_id = ?, memo = ?, flag = ?, transfer_account_id = ?, transfer_position_id = ?,
				    exchange_rate_int = ?, exchange_rate_scale = ?, fx_rate_int = ?, fx_rate_scale = ?
				WHERE id = ? AND budget_id = ?
			`, req.TransferAccountID, targetPosID, req.Date, cAmtStr, targetDP, cAmtStr, targetDP, cBaseStr, baseDP,
				counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, srcPosID, cExInt, cExScale, cFXInt, cFXScale, transferTxID, req.BudgetID)
			if err != nil {
				return nil, err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				// Counter-row was missing; recreate it cleanly.
				if _, err := tx.Exec(`
					INSERT INTO transactions (
						id, budget_id, account_id, position_id, date, amount_int, amount_scale,
						quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
						payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
						exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?, ?, ?, ?)
				`, transferTxID, req.BudgetID, req.TransferAccountID, targetPosID, req.Date, cAmtStr, targetDP, cAmtStr, targetDP, cBaseStr, baseDP,
					counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, srcPosID, txID, cExInt, cExScale, cFXInt, cFXScale); err != nil {
					return nil, err
				}
			}
		case isTransfer && existingTransferTxID == "":
			// Transition non-transfer -> transfer: create paired counter-transaction.
			transferTxID = uuid.NewString()
			counterPayeeName := smartTransferPayeeNameTx(tx, req.BudgetID, req.AccountID, srcAccName, srcAssetCode)
			counterPayeeID, err := ensurePositionTransferPayeeTx(tx, req.BudgetID, req.AccountID, srcPosID, counterPayeeName)
			if err != nil {
				return nil, err
			}
			cExInt, cExScale := rateToDB(counterExchangeRate)
			cFXInt, cFXScale := rateToDB(counterFXToBase)
			cAmtStr := DecimalFromInt64(counterAmtMinor, targetDP).IntString()
			cBaseStr := DecimalFromInt64(counterBaseMinor, baseDP).IntString()
			if _, err := tx.Exec(`
				INSERT INTO transactions (
					id, budget_id, account_id, position_id, date, amount_int, amount_scale,
					quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
					payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
					exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?, ?, ?, ?)
			`, transferTxID, req.BudgetID, req.TransferAccountID, targetPosID, req.Date, cAmtStr, targetDP, cAmtStr, targetDP, cBaseStr, baseDP,
				counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, srcPosID, txID, cExInt, cExScale, cFXInt, cFXScale); err != nil {
				return nil, err
			}
		case !isTransfer && existingTransferTxID != "":
			// Transition transfer -> non-transfer: remove orphaned counter-transaction.
			if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, existingTransferTxID, req.BudgetID); err != nil {
				return nil, err
			}
			transferTxID = ""
		}

		if _, err := tx.Exec(`
			UPDATE transactions
			SET account_id = ?, position_id = ?, date = ?, amount_int = ?, amount_scale = ?,
			    quantity_int = ?, quantity_scale = ?, unit_price_int = ?, unit_price_scale = ?,
			    base_amount_int = ?, base_amount_scale = ?,
			    payee_id = ?, category_id = ?, memo = ?, cleared = ?, flag = ?,
			    transfer_account_id = ?, transfer_position_id = ?, transfer_transaction_id = ?,
			    exchange_rate_int = ?, exchange_rate_scale = ?, fx_rate_int = ?, fx_rate_scale = ?
			WHERE id = ? AND budget_id = ?
		`, req.AccountID, srcPosID, req.Date,
			DecimalFromInt64(srcAmtMinor, srcDP).IntString(), srcDP,
			srcQtyDec.IntString(), srcQtyDec.Scale,
			srcPriceDec.IntString(), srcPriceDec.Scale,
			DecimalFromInt64(srcBaseMinor, baseDP).IntString(), baseDP,
			payeeID, srcCatID, req.Memo, req.Cleared, req.Flag, req.TransferAccountID, targetPosID, transferTxID,
			sExInt, sExScale, sFXInt, sFXScale, txID, req.BudgetID); err != nil {
			return nil, err
		}
	}

	// Always clean up old sub-transactions and any counter-transactions linked from old split transfer legs,
	// while preserving linked security trade counter-legs (e.g. fee-split trades from CreateTradeOrConvert)
	// when the parent split row is edited.
	type oldSecSplitLink struct {
		subID          string
		counterTxID    string
		transferAccID  string
		transferPosID  string
		amtMinor       int64
		payeeID        string
		exchangeRate   float64
		transferAmt    int64
		targetOnBudget bool
		matched        bool
	}
	var oldSecLinks []*oldSecSplitLink
	if !isNew || len(req.SubTransactions) > 0 {
		if !isNew {
			oldSubRows, err := tx.Query(`
				SELECT st.id, st.transfer_transaction_id, st.transfer_account_id, st.transfer_position_id,
				       st.amount_int, st.amount_scale, st.payee_id, st.exchange_rate_int, st.exchange_rate_scale,
				       st.transfer_amount_int, st.transfer_amount_scale,
				       COALESCE(ast.kind, 'cash'), COALESCE(cp.on_budget, 0)
				FROM sub_transactions st
				LEFT JOIN transactions ct ON ct.id = st.transfer_transaction_id AND ct.budget_id = ?
				LEFT JOIN positions cp ON cp.id = ct.position_id
				LEFT JOIN assets ast ON ast.id = cp.asset_id
				WHERE st.transaction_id = ? AND st.transfer_transaction_id != ''
			`, req.BudgetID, txID)
			if err != nil {
				return nil, err
			}
			defer oldSubRows.Close()
			var oldCashCounterIDs []string
			for oldSubRows.Next() {
				var l oldSecSplitLink
				var amtInt, exInt, trInt, kind string
				var amtScale, exScale, trScale, targetOnBInt int
				if err := oldSubRows.Scan(&l.subID, &l.counterTxID, &l.transferAccID, &l.transferPosID,
					&amtInt, &amtScale, &l.payeeID, &exInt, &exScale, &trInt, &trScale, &kind, &targetOnBInt); err != nil {
					oldSubRows.Close()
					return nil, err
				}
				l.amtMinor = MustDecimalFromDB(amtInt, amtScale).Int64AtScale(amtScale)
				l.exchangeRate = MustDecimalFromDB(exInt, exScale).Float64()
				l.transferAmt = MustDecimalFromDB(trInt, trScale).Int64AtScale(3)
				l.targetOnBudget = targetOnBInt != 0
				if kind == AssetKindSecurity && len(req.SubTransactions) > 0 {
					copyL := l
					oldSecLinks = append(oldSecLinks, &copyL)
				} else {
					oldCashCounterIDs = append(oldCashCounterIDs, l.counterTxID)
				}
			}
			if err := oldSubRows.Err(); err != nil {
				oldSubRows.Close()
				return nil, err
			}
			oldSubRows.Close()
			for _, cid := range oldCashCounterIDs {
				if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, cid, req.BudgetID); err != nil {
					return nil, err
				}
			}
		}
		if _, err := tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, txID); err != nil {
			return nil, err
		}
	}
	var savedSubs []SubTransaction
	if len(req.SubTransactions) > 0 {
		rawSubMillis := make([]int64, len(req.SubTransactions))
		for i, st := range req.SubTransactions {
			rawSubMillis[i] = st.Amount
		}
		subNativeMinors := ConvertSplitMilliToMinor(srcAmtMinor, rawSubMillis, srcDP)
		subBaseMinors := ConvertSplitMinorWithRate(srcAmtMinor, subNativeMinors, srcDP, srcFXToBase, baseDP)

		savedSubs = make([]SubTransaction, 0, len(req.SubTransactions))
		for idx, st := range req.SubTransactions {
			stID := st.ID
			if stID == "" {
				stID = uuid.NewString()
			}
			subCatID := st.CategoryID
			subPayeeName := strings.TrimSpace(st.PayeeName)
			subPayeeID := ""
			subTransferAccID := strings.TrimSpace(st.TransferAccountID)
			subTransferPosID := strings.TrimSpace(st.TransferPositionID)
			subTransferTxID := ""
			subTransferCurrency := ""
			subFXRate := 1.0
			var subTransferAmt int64

			subAmtMilli := MinorToMilli(subNativeMinors[idx], srcDP)

			// Match against any preserved security trade split line first.
			var matchedSecLink *oldSecSplitLink
			for _, l := range oldSecLinks {
				if l.matched {
					continue
				}
				if (st.ID != "" && st.ID == l.subID) || (subTransferPosID != "" && subTransferPosID == l.transferPosID) {
					matchedSecLink = l
					break
				}
			}
			if matchedSecLink != nil {
				matchedSecLink.matched = true
				if subNativeMinors[idx] != matchedSecLink.amtMinor ||
					(subTransferPosID != "" && subTransferPosID != matchedSecLink.transferPosID) ||
					(subTransferAccID != "" && subTransferAccID != matchedSecLink.transferAccID) {
					return nil, fmt.Errorf("cannot change amount or target position of a linked security trade split line; delete and re-create the trade instead")
				}
				stID = matchedSecLink.subID
				if srcOnBudget && !matchedSecLink.targetOnBudget {
					cat := strings.TrimSpace(st.CategoryID)
					if cat == CatSplit {
						return nil, fmt.Errorf("split transfer line cannot use Split category")
					}
					subCatID = cat
				} else {
					subCatID = ""
				}
				subTransferAccID = matchedSecLink.transferAccID
				subTransferPosID = matchedSecLink.transferPosID
				subTransferTxID = matchedSecLink.counterTxID
				subPayeeID = matchedSecLink.payeeID
				subFXRate = matchedSecLink.exchangeRate
				if subFXRate <= 0 {
					subFXRate = 1.0
				}
				subTransferAmt = matchedSecLink.transferAmt
				subMemo := st.Memo
				if subMemo == "" {
					subMemo = req.Memo
				}
				if _, err := tx.Exec(`
					UPDATE transactions SET date = ?, memo = ?, flag = ?
					WHERE id = ? AND budget_id = ?
				`, req.Date, subMemo, req.Flag, subTransferTxID, req.BudgetID); err != nil {
					return nil, err
				}
			} else if subTransferAccID != "" || subTransferPosID != "" {
				if subTransferPosID != "" && subTransferPosID == srcPosID {
					return nil, fmt.Errorf("split transfer cannot target the same position")
				}
				if subTransferPosID == "" && subTransferAccID == req.AccountID {
					return nil, fmt.Errorf("split transfer cannot target the same account")
				}
				var tAccName, tCurrency, tAssetCode string
				var tOnBudget bool
				if subTransferPosID != "" {
					var posAccID string
					var onBInt int
					if err := tx.QueryRow(`
						SELECT p.account_id, acc.name, ast.code, ast.quote_currency, p.on_budget
						FROM positions p
						JOIN accounts acc ON acc.id = p.account_id
						JOIN assets ast ON ast.id = p.asset_id
						WHERE p.id = ? AND p.budget_id = ?
					`, subTransferPosID, req.BudgetID).Scan(&posAccID, &tAccName, &tAssetCode, &tCurrency, &onBInt); err != nil {
						return nil, fmt.Errorf("split transfer target position not found: %w", err)
					}
					subTransferAccID = posAccID
					tOnBudget = onBInt != 0
				} else {
					if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, subTransferAccID, req.BudgetID).Scan(&tAccName); err != nil {
						return nil, fmt.Errorf("split transfer target account not found: %w", err)
					}
					tpID, _, tCode, _, tCur, _, tOB, tperr := resolveAccountPrimaryPositionTx(tx, req.BudgetID, subTransferAccID)
					if tperr != nil {
						return nil, fmt.Errorf("split transfer target position not found: %w", tperr)
					}
					subTransferPosID, tAssetCode, tCurrency, tOnBudget = tpID, tCode, tCur, tOB
				}
				if tCurrency == "" {
					tCurrency = baseCurrency
				}
				subTransferCurrency = tCurrency

				var counterCatID string
				switch {
				case srcOnBudget && tOnBudget:
					subCatID = ""
					counterCatID = ""
				case !srcOnBudget && !tOnBudget:
					subCatID = ""
					counterCatID = ""
				case !srcOnBudget && tOnBudget:
					subCatID = ""
					counterCatID = st.CategoryID
				default:
					subCatID = st.CategoryID
					counterCatID = ""
				}

				var counterFXRate float64
				var fxErr error
				subTransferAmt, subFXRate, counterFXRate, fxErr = resolveTransferFX(
					tx, baseCurrency, srcCurrency, tCurrency, subAmtMilli, st.TransferAmount, st.ExchangeRate,
				)
				if fxErr != nil {
					return nil, fmt.Errorf("split transfer FX: %w", fxErr)
				}

				subPayeeName = smartTransferPayeeNameTx(tx, req.BudgetID, subTransferAccID, tAccName, tAssetCode)
				subPayeeID, err = ensurePositionTransferPayeeTx(tx, req.BudgetID, subTransferAccID, subTransferPosID, subPayeeName)
				if err != nil {
					return nil, err
				}
				counterPayeeName := smartTransferPayeeNameTx(tx, req.BudgetID, req.AccountID, srcAccName, srcAssetCode)
				counterPayeeID, err := ensurePositionTransferPayeeTx(tx, req.BudgetID, req.AccountID, srcPosID, counterPayeeName)
				if err != nil {
					return nil, err
				}
				subMemo := st.Memo
				if subMemo == "" {
					subMemo = req.Memo
				}
				subTransferTxID = uuid.NewString()
				subCounterFXToBase := LookupRateToBaseTx(tx, tCurrency, baseCurrency)
				subTargetDP := CurrencyDecimalPlaces(tCurrency)
				subCounterAmtMinor := MilliToMinor(subTransferAmt, subTargetDP)
				subCounterAmtMilli := MinorToMilli(subCounterAmtMinor, subTargetDP)
				subTransferAmt = subCounterAmtMilli
				subCounterBaseMinor := ConvertMinorWithRate(subCounterAmtMinor, subTargetDP, subCounterFXToBase, baseDP)
				subCExInt, subCExScale := rateToDB(counterFXRate)
				subCFXInt, subCFXScale := rateToDB(subCounterFXToBase)
				subCAmtStr := DecimalFromInt64(subCounterAmtMinor, subTargetDP).IntString()
				subCBaseStr := DecimalFromInt64(subCounterBaseMinor, baseDP).IntString()
				if _, err := tx.Exec(`
					INSERT INTO transactions (
						id, budget_id, account_id, position_id, date, amount_int, amount_scale,
						quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
						payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
						exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?, ?, ?, ?)
				`, subTransferTxID, req.BudgetID, subTransferAccID, subTransferPosID, req.Date,
					subCAmtStr, subTargetDP, subCAmtStr, subTargetDP, subCBaseStr, baseDP,
					counterPayeeID, counterCatID, subMemo, req.Flag, req.AccountID, srcPosID, stID,
					subCExInt, subCExScale, subCFXInt, subCFXScale); err != nil {
					return nil, err
				}
			} else if subPayeeName != "" {
				if isReservedTransferPayeeName(subPayeeName) {
					return nil, fmt.Errorf("sub-transaction payee name %q uses reserved 'Transfer :' prefix; select a transfer account instead", subPayeeName)
				}
				subPayeeID, err = ensurePayeeTx(tx, req.BudgetID, subPayeeName)
				if err != nil {
					return nil, err
				}
			}

			subFXInt, subFXScale := rateToDB(subFXRate)
			if _, err := tx.Exec(`
				INSERT INTO sub_transactions (
					id, transaction_id, category_id, amount_int, amount_scale, base_amount_int, base_amount_scale,
					memo, flag, payee_id, transfer_account_id, transfer_position_id, transfer_transaction_id,
					exchange_rate_int, exchange_rate_scale, transfer_amount_int, transfer_amount_scale
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 3)
			`, stID, txID, subCatID,
				DecimalFromInt64(subNativeMinors[idx], srcDP).IntString(), srcDP,
				DecimalFromInt64(subBaseMinors[idx], baseDP).IntString(), baseDP,
				st.Memo, st.Flag, subPayeeID, subTransferAccID, subTransferPosID, subTransferTxID,
				subFXInt, subFXScale, DecimalFromInt64(subTransferAmt, 3).IntString()); err != nil {
				return nil, err
			}
			savedSubs = append(savedSubs, SubTransaction{
				ID:                 stID,
				TransactionID:      txID,
				CategoryID:         subCatID,
				Amount:             subAmtMilli,
				AmountMinor:        subNativeMinors[idx],
				DecimalPlaces:      srcDP,
				BaseAmountMinor:    subBaseMinors[idx],
				BaseDecimalPlaces:  baseDP,
				Memo:               st.Memo,
				Flag:               st.Flag,
				PayeeID:            subPayeeID,
				PayeeName:          subPayeeName,
				TransferAccountID:  subTransferAccID,
				TransferPositionID: subTransferPosID,
				TransferTxID:       subTransferTxID,
				TransferCurrency:   subTransferCurrency,
				ExchangeRate:       subFXRate,
				TransferAmount:     subTransferAmt,
			})
		}
		// Any previously linked security counter-leg whose split line was removed gets deleted cleanly.
		for _, l := range oldSecLinks {
			if !l.matched {
				if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, l.counterTxID, req.BudgetID); err != nil {
					return nil, err
				}
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	var retTransferAmt int64
	if isTransfer {
		retTransferAmt = counterAmtMilli
	}

	return &Transaction{
		ID:                 txID,
		BudgetID:           req.BudgetID,
		AccountID:          req.AccountID,
		AccountName:        srcAccName,
		AccountCurrency:    srcCurrency,
		PositionID:         srcPosID,
		AssetID:            srcAssetID,
		AssetCode:          srcAssetCode,
		AssetKind:          srcAssetKind,
		AssetPrecision:     srcAssetPrec,
		Date:               req.Date,
		Amount:             srcAmtMilli,
		AmountMinor:        srcAmtMinor,
		DecimalPlaces:      srcDP,
		QuantityScaled:     srcQtyScaled,
		UnitPriceMicros:    srcUnitPrice,
		BaseAmountMinor:    srcBaseMinor,
		BaseDecimalPlaces:  baseDP,
		PayeeID:            payeeID,
		PayeeName:          payeeName,
		CategoryID:         req.CategoryID,
		Memo:               req.Memo,
		Cleared:            req.Cleared,
		Flag:               req.Flag,
		TransferAccountID:  req.TransferAccountID,
		TransferPositionID: targetPosID,
		TransferTxID:       transferTxID,
		TransferCurrency:   targetCurrency,
		ExchangeRate:       exchangeRate,
		FXRate:             srcFXToBase,
		TransferAmount:     retTransferAmt,
		SubTransactions:    savedSubs,
	}, nil
}

// UpdateTransactionFXRate overrides a transaction's frozen point-in-time fx_rate (1 accountCurrency = fxRate baseCurrency)
// and atomically recomputes exact integer base_amount_minor on the transaction and any split sub_transactions.
func (v *Vault) UpdateTransactionFXRate(txID string, fxRate float64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	txID = strings.TrimSpace(txID)
	if txID == "" {
		return fmt.Errorf("txId is required")
	}
	if err := ValidateFXRate(fxRate); err != nil {
		return err
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var amtInt, accCur, baseCur string
	var dp int
	if err := tx.QueryRow(`
		SELECT t.amount_int, t.amount_scale, COALESCE(ast.quote_currency, b.currency_code, 'USD'), COALESCE(b.currency_code, 'USD')
		FROM transactions t
		LEFT JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		JOIN budgets b ON b.id = t.budget_id
		WHERE t.id = ?
	`, txID).Scan(&amtInt, &dp, &accCur, &baseCur); err != nil {
		return fmt.Errorf("transaction not found: %w", err)
	}
	amtMinor := MustDecimalFromDB(amtInt, dp).Int64AtScale(dp)
	if strings.EqualFold(accCur, baseCur) && math.Abs(fxRate-1.0) > 1e-9 {
		return fmt.Errorf("same-currency transaction (%s) FX rate must remain 1.0", baseCur)
	}

	baseDP := CurrencyDecimalPlaces(baseCur)
	newBaseMinor := ConvertMinorWithRate(amtMinor, dp, fxRate, baseDP)
	fxInt, fxScale := rateToDB(fxRate)
	if _, err := tx.Exec(`
		UPDATE transactions
		SET fx_rate_int = ?, fx_rate_scale = ?, base_amount_int = ?, base_amount_scale = ?
		WHERE id = ?
	`, fxInt, fxScale, DecimalFromInt64(newBaseMinor, baseDP).IntString(), baseDP, txID); err != nil {
		return err
	}
	clearTxFXAnchor(tx, tx, txID)

	sRows, err := tx.Query(`SELECT id, amount_int, amount_scale FROM sub_transactions WHERE transaction_id = ? ORDER BY rowid ASC`, txID)
	if err != nil {
		return err
	}
	defer sRows.Close()
	type subEntry struct {
		id       string
		amtMinor int64
	}
	var subs []subEntry
	for sRows.Next() {
		var s subEntry
		var sAmtInt string
		var sAmtScale int
		if err := sRows.Scan(&s.id, &sAmtInt, &sAmtScale); err != nil {
			sRows.Close()
			return err
		}
		s.amtMinor = MustDecimalFromDB(sAmtInt, sAmtScale).Int64AtScale(dp)
		subs = append(subs, s)
	}
	if err := sRows.Err(); err != nil {
		sRows.Close()
		return err
	}
	sRows.Close()

	if len(subs) > 0 {
		rawMinors := make([]int64, len(subs))
		for i, s := range subs {
			rawMinors[i] = s.amtMinor
		}
		subBaseMinors := ConvertSplitMinorWithRate(amtMinor, rawMinors, dp, fxRate, baseDP)
		stmt, err := tx.Prepare(`UPDATE sub_transactions SET base_amount_int = ?, base_amount_scale = ? WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i, s := range subs {
			if _, err := stmt.Exec(DecimalFromInt64(subBaseMinors[i], baseDP).IntString(), baseDP, s.id); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}

	return tx.Commit()
}

// ToggleCleared cycles Uncleared -> Cleared -> Reconciled -> Uncleared.
func (v *Vault) ToggleCleared(budgetID, txID string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return "", ErrVaultLocked
	}
	var current string
	if err := v.db.QueryRow(`SELECT cleared FROM transactions WHERE id = ? AND budget_id = ?`, txID, budgetID).Scan(&current); err != nil {
		return "", err
	}
	next := "Cleared"
	switch current {
	case "Uncleared":
		next = "Cleared"
	case "Cleared":
		next = "Reconciled"
	case "Reconciled":
		next = "Uncleared"
	}
	if _, err := v.db.Exec(`UPDATE transactions SET cleared = ? WHERE id = ? AND budget_id = ?`, next, txID, budgetID); err != nil {
		return "", err
	}
	return next, nil
}

// DeleteTransaction deletes a transaction and any paired transfer transactions (top-level or split-level).
func (v *Vault) DeleteTransaction(budgetID, txID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var linkedID string
	_ = tx.QueryRow(`SELECT transfer_transaction_id FROM transactions WHERE id = ? AND budget_id = ?`, txID, budgetID).Scan(&linkedID)

	// Collect any counter-transactions spawned by split-level transfer legs.
	subRows, err := tx.Query(`
		SELECT transfer_transaction_id FROM sub_transactions
		WHERE transaction_id = ? AND transfer_transaction_id != ''
	`, txID)
	if err != nil {
		return err
	}
	defer subRows.Close()
	var subCounterIDs []string
	for subRows.Next() {
		var cid string
		if err := subRows.Scan(&cid); err != nil {
			subRows.Close()
			return err
		}
		subCounterIDs = append(subCounterIDs, cid)
	}
	if err := subRows.Err(); err != nil {
		subRows.Close()
		return err
	}
	subRows.Close()

	// If deleting the counter-leg of a split transfer, unlink the referencing sub_transaction.
	if _, err := tx.Exec(`
		UPDATE sub_transactions
		SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
		WHERE transfer_transaction_id = ?
		  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, txID, budgetID); err != nil {
		return err
	}

	if _, err := tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, txID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, txID, budgetID); err != nil {
		return err
	}
	if linkedID != "" {
		_, _ = tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, linkedID)
		_, _ = tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, linkedID, budgetID)
	}
	for _, cid := range subCounterIDs {
		_, _ = tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, cid)
		if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, cid, budgetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetCategorySavings marks or unmarks a category as Savings / Investing.
// Categories marked as savings still function identically as budget envelopes,
// but their outflows are excluded from Total Expense and Spending charts in Analytics
// so Net Savings and Savings Rate accurately reflect wealth-building contributions.
func (v *Vault) SetCategorySavings(budgetID, categoryID string, isSavings bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	if strings.TrimSpace(categoryID) == "" {
		return fmt.Errorf("category ID is required")
	}
	flag := 0
	if isSavings {
		flag = 1
	}
	res, err := v.db.Exec(
		`UPDATE categories SET is_savings = ? WHERE id = ? AND budget_id = ?`,
		flag, categoryID, budgetID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("category not found")
	}
	return nil
}

// GetReport computes analytics for a month range (YYYY-MM to YYYY-MM).
// GetReport computes analytics and trends for a YYYY-MM month range.
func (v *Vault) GetReport(budgetID, startMonth, endMonth string) (*ReportData, error) {
	return v.GetReportContext(context.Background(), budgetID, startMonth, endMonth)
}

// GetReportContext computes analytics and trends for a YYYY-MM month range, aborting cleanly if ctx is cancelled.
func (v *Vault) GetReportContext(ctx context.Context, budgetID, startMonth, endMonth string) (*ReportData, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var currencyCode string
	if err := v.db.QueryRowContext(ctx, `SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&currencyCode); err != nil {
		return nil, err
	}
	rates, err := LoadFXRatesMap(v.db, currencyCode)
	if err != nil {
		return nil, err
	}

	// Fetch distinct calendar months (YYYY-MM, descending) once for range resolution and frontend picker dropdowns.
	availMonths := make([]string, 0)
	if mRows, merr := v.db.QueryContext(ctx, `
		SELECT DISTINCT substr(date, 1, 7)
		FROM transactions
		WHERE budget_id = ? AND length(date) >= 7
		ORDER BY 1 DESC
	`, budgetID); merr == nil {
		defer mRows.Close()
		for mRows.Next() {
			var ym string
			if err := mRows.Scan(&ym); err == nil && len(ym) == 7 {
				availMonths = append(availMonths, ym)
			}
		}
		_ = mRows.Err()
		_ = mRows.Close()
	}

	latestAvail := time.Now().Format("2006-01")
	earliestAvail := latestAvail
	if len(availMonths) > 0 {
		latestAvail = availMonths[0]
		earliestAvail = availMonths[len(availMonths)-1]
	}

	startMonth = strings.TrimSpace(startMonth)
	endMonth = strings.TrimSpace(endMonth)

	// Support combined range syntax in startMonth: "YYYY-MM..YYYY-MM" (inclusive on both ends),
	// as well as preset shorthands ("6m", "12m", "24m") when endMonth is omitted.
	if idx := strings.Index(startMonth, ".."); idx >= 0 {
		s := strings.TrimSpace(startMonth[:idx])
		e := strings.TrimSpace(startMonth[idx+2:])
		if err := validateMonthYM(s); err != nil {
			return nil, fmt.Errorf("invalid report start month: %w", err)
		}
		if err := validateMonthYM(e); err != nil {
			return nil, fmt.Errorf("invalid report end month: %w", err)
		}
		if s > e {
			return nil, fmt.Errorf("invalid report range %q: start month must be <= end month", startMonth)
		}
		startMonth = s
		endMonth = e
	} else {
		switch strings.ToLower(startMonth) {
		case "6m", "12m", "24m":
			if endMonth == "" || strings.EqualFold(endMonth, "all") {
				endMonth = latestAvail
			} else if err := validateMonthYM(endMonth); err != nil {
				return nil, fmt.Errorf("invalid report end month: %w", err)
			}
			span := 12
			if strings.EqualFold(startMonth, "6m") {
				span = 6
			} else if strings.EqualFold(startMonth, "24m") {
				span = 24
			}
			startMonth = shiftMonthYM(endMonth, -(span - 1))
		default:
			if endMonth == "" || strings.EqualFold(endMonth, "all") {
				endMonth = latestAvail
			} else if err := validateMonthYM(endMonth); err != nil {
				return nil, fmt.Errorf("invalid report end month: %w", err)
			}
			if startMonth == "" || strings.EqualFold(startMonth, "all") {
				startMonth = earliestAvail
				if startMonth > endMonth {
					startMonth = endMonth
				}
			} else {
				if err := validateMonthYM(startMonth); err != nil {
					return nil, fmt.Errorf("invalid report start month: %w", err)
				}
				if startMonth > endMonth {
					return nil, fmt.Errorf("invalid report range %s..%s: start month must be <= end month", startMonth, endMonth)
				}
			}
		}
	}

	// Build category -> master category lookup map and savings-category flag map
	type mcRef struct {
		id   string
		name string
	}
	catToMC := make(map[string]mcRef)
	catIsSavings := make(map[string]bool)
	catRows, err := v.db.QueryContext(ctx, `
		SELECT c.id, mc.id, mc.name, c.is_savings
		FROM categories c
		JOIN master_categories mc ON mc.id = c.master_category_id
		WHERE c.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer catRows.Close()
	for catRows.Next() {
		var cid, mcid, mcname string
		var isSavInt int
		if err := catRows.Scan(&cid, &mcid, &mcname, &isSavInt); err != nil {
			catRows.Close()
			return nil, err
		}
		catToMC[cid] = mcRef{id: mcid, name: mcname}
		if isSavInt != 0 {
			catIsSavings[cid] = true
		}
	}
	if err := catRows.Err(); err != nil {
		catRows.Close()
		return nil, err
	}
	catRows.Close()

	baseDP := CurrencyDecimalPlaces(currencyCode)

	// Pre-load split sub-transactions in range with frozen integer base_amount_minor.
	type rawSub struct {
		catID         string
		baseMinor     int64
		payeeID       string
		payeeName     string
		transferAccID string
	}
	subsByTx := make(map[string][]rawSub)
	stRows, err := v.db.QueryContext(ctx, `
		SELECT st.transaction_id, st.category_id, st.base_amount_int, st.base_amount_scale, st.payee_id, COALESCE(sp.name, ''), st.transfer_account_id
		FROM sub_transactions st
		JOIN transactions t ON t.id = st.transaction_id
		JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN payees sp ON sp.id = st.payee_id
		WHERE t.budget_id = ? AND pos.on_budget = 1
		  AND substr(t.date, 1, 7) >= ? AND substr(t.date, 1, 7) <= ?
		ORDER BY st.rowid ASC
	`, budgetID, startMonth, endMonth)
	if err != nil {
		return nil, err
	}
	defer stRows.Close()
	for stRows.Next() {
		var txID, bInt string
		var bScale int
		var rs rawSub
		if err := stRows.Scan(&txID, &rs.catID, &bInt, &bScale, &rs.payeeID, &rs.payeeName, &rs.transferAccID); err != nil {
			stRows.Close()
			return nil, err
		}
		rs.baseMinor = MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
		subsByTx[txID] = append(subsByTx[txID], rs)
	}
	if err := stRows.Err(); err != nil {
		stRows.Close()
		return nil, err
	}
	stRows.Close()

	months := expandMonthRange(startMonth, endMonth)
	trendMap := make(map[string]*MonthlyTrendPoint, len(months))
	for _, m := range months {
		trendMap[m] = &MonthlyTrendPoint{Month: m}
	}

	// Preload dated price/FX snapshots from asset_prices for historical month-end Net Worth valuation.
	type priceSnap struct {
		date     string
		priceDec Decimal
		rate     float64
		quoteCur string
	}
	priceHistByAsset := make(map[string][]priceSnap)
	fxHistByCur := make(map[string][]priceSnap)
	if apRows, apErr := v.db.QueryContext(ctx, `
		SELECT ap.asset_id, ast.kind, upper(ast.code), ap.date, ap.price_int, ap.price_scale, ap.rate_int, ap.rate_scale, COALESCE(ap.quote_currency, '')
		FROM asset_prices ap
		JOIN assets ast ON ast.id = ap.asset_id
		WHERE ast.budget_id = ?
		ORDER BY ap.date ASC
	`, budgetID); apErr == nil {
		defer apRows.Close()
		for apRows.Next() {
			var aid, kind, code, dt, pInt, rInt, qCur string
			var pScale, rScale int
			if apRows.Scan(&aid, &kind, &code, &dt, &pInt, &pScale, &rInt, &rScale, &qCur) == nil {
				pDec := MustDecimalFromDB(pInt, pScale)
				rt := MustDecimalFromDB(rInt, rScale).Float64()
				if kind == AssetKindCash && rt > 0 {
					fxHistByCur[code] = append(fxHistByCur[code], priceSnap{date: dt, rate: rt, quoteCur: strings.ToUpper(strings.TrimSpace(qCur))})
				} else if pDec.IsPos() {
					priceHistByAsset[aid] = append(priceHistByAsset[aid], priceSnap{date: dt, priceDec: pDec, quoteCur: strings.ToUpper(strings.TrimSpace(qCur))})
				}
			}
		}
		_ = apRows.Err()
		apRows.Close()
	}

	priceAsOf := func(assetID, month string, fallbackDec Decimal) Decimal {
		snaps := priceHistByAsset[assetID]
		if len(snaps) == 0 {
			return fallbackDec
		}
		cutoff := month + "-31"
		var chosen Decimal
		for _, s := range snaps {
			if s.date <= cutoff {
				chosen = s.priceDec
			} else {
				break
			}
		}
		if chosen.IsPos() {
			return chosen
		}
		return fallbackDec
	}
	fxAsOf := func(quoteCur, month string) float64 {
		if strings.EqualFold(quoteCur, currencyCode) {
			return 1.0
		}
		snaps := fxHistByCur[strings.ToUpper(quoteCur)]
		cutoff := month + "-31"
		var chosen float64
		var chosenBase string
		for _, s := range snaps {
			if s.date <= cutoff {
				chosen = s.rate
				chosenBase = s.quoteCur
			} else {
				break
			}
		}
		if chosen > 0 {
			if chosenBase == "" || strings.EqualFold(chosenBase, currencyCode) {
				return chosen
			}
			// Re-express historical FX snapshot stored under a previous base currency into current baseCurrency.
			return chosen * liveRateForCurrency(rates, chosenBase, currencyCode)
		}
		return liveRateForCurrency(rates, quoteCur, currencyCode)
	}

	type posReportState struct {
		assetID      string
		kind         string
		quoteCur     string
		prec         int
		livePriceDec Decimal
		onBudget     bool
		totalQtyDec  Decimal
		priorQtyDec  Decimal
		deltaByMon   map[string]Decimal
	}
	posStates := make(map[string]*posReportState)
	catSpendMap := make(map[string]*CategorySpendItem)
	payeeSpendMap := make(map[string]*CategorySpendItem)
	var totalPayeeOutflow int64

	addCatSpend := func(id, name string, delta int64) {
		if existing, ok := catSpendMap[id]; ok {
			existing.Amount += delta
		} else {
			catSpendMap[id] = &CategorySpendItem{ID: id, Name: name, Amount: delta}
		}
	}

	tRows, err := v.db.QueryContext(ctx, `
		SELECT
			t.id, substr(t.date, 1, 7), t.category_id, t.quantity_int, t.quantity_scale, t.base_amount_int, t.base_amount_scale,
			t.transfer_account_id, t.payee_id, COALESCE(p.name, ''),
			pos.id, pos.on_budget, ast.id, ast.kind, ast.quote_currency, ast.precision, ast.unit_price_int, ast.unit_price_scale
		FROM transactions t
		JOIN positions pos ON pos.id = t.position_id
		JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = t.payee_id
		WHERE t.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var txID, m, cid, qInt, bInt, transferAccID, payeeID, payeeName, posID, assetID, kind, quoteCur, pInt string
		var qScale, bScale, onBInt, prec, pScale int
		if err := tRows.Scan(&txID, &m, &cid, &qInt, &qScale, &bInt, &bScale, &transferAccID, &payeeID, &payeeName, &posID, &onBInt, &assetID, &kind, &quoteCur, &prec, &pInt, &pScale); err != nil {
			tRows.Close()
			return nil, err
		}
		qtyDec := MustDecimalFromDB(qInt, qScale)
		baseMinor := MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP)
		livePriceDec := MustDecimalFromDB(pInt, pScale)
		onBud := onBInt != 0
		if quoteCur == "" {
			quoteCur = currencyCode
		}
		ps := posStates[posID]
		if ps == nil {
			ps = &posReportState{
				assetID: assetID, kind: kind, quoteCur: quoteCur, prec: prec,
				livePriceDec: livePriceDec, onBudget: onBud,
				totalQtyDec: ZeroDecimal(prec), priorQtyDec: ZeroDecimal(prec),
				deltaByMon: make(map[string]Decimal),
			}
			posStates[posID] = ps
		}
		ps.totalQtyDec = ps.totalQtyDec.Add(qtyDec)
		if len(m) != 7 || m < startMonth {
			ps.priorQtyDec = ps.priorQtyDec.Add(qtyDec)
		} else if m <= endMonth {
			if cur, ok := ps.deltaByMon[m]; ok {
				ps.deltaByMon[m] = cur.Add(qtyDec)
			} else {
				ps.deltaByMon[m] = qtyDec
			}
		}
		if !onBud {
			continue
		}

		if m < startMonth || m > endMonth {
			continue
		}
		pt := trendMap[m]

		if subs := subsByTx[txID]; len(subs) > 0 {
			for _, s := range subs {
				sb := s.baseMinor
				isSav := catIsSavings[s.catID]
				// Attribute non-transfer, non-savings outflow split lines to sub-payee (falling back to parent payee).
				if sb < 0 && s.transferAccID == "" && !isSav {
					pid, pname := s.payeeID, s.payeeName
					if pid == "" || pname == "" {
						pid, pname = payeeID, payeeName
					}
					if pid != "" && pname != "" {
						outflow := -sb
						totalPayeeOutflow += outflow
						if existing, ok := payeeSpendMap[pid]; ok {
							existing.Amount += outflow
						} else {
							payeeSpendMap[pid] = &CategorySpendItem{ID: pid, Name: pname, Amount: outflow}
						}
					}
				}
				if pt != nil && s.catID != "" && !isSav {
					if s.catID == CatImmediateIncome || s.catID == CatDeferredIncome {
						pt.Income += sb
					} else if sb < 0 {
						pt.Expense += -sb
					} else if sb > 0 {
						pt.Expense -= sb
					}
				}
				if !isSav {
					if mc, ok := catToMC[s.catID]; ok {
						addCatSpend(mc.id, mc.name, -sb)
					}
				}
			}
			continue
		}

		isSav := catIsSavings[cid]

		// Non-split payee gross outflow (on-budget, non-transfer, non-savings, negative amount)
		if baseMinor < 0 && transferAccID == "" && !isSav && payeeID != "" && payeeName != "" {
			outflow := -baseMinor
			totalPayeeOutflow += outflow
			if existing, ok := payeeSpendMap[payeeID]; ok {
				existing.Amount += outflow
			} else {
				payeeSpendMap[payeeID] = &CategorySpendItem{ID: payeeID, Name: payeeName, Amount: outflow}
			}
		}

		// Non-split transaction
		if pt != nil && (cid != "" || transferAccID == "") && cid != CatSplit && !isSav {
			if cid == CatImmediateIncome || cid == CatDeferredIncome {
				pt.Income += baseMinor
			} else if baseMinor < 0 {
				pt.Expense += -baseMinor
			} else if baseMinor > 0 {
				pt.Expense -= baseMinor
			}
		}

		if cid != "" {
			if !isSav {
				if mc, ok := catToMC[cid]; ok {
					addCatSpend(mc.id, mc.name, -baseMinor)
				}
			}
		} else if transferAccID == "" {
			addCatSpend("__uncategorized__", "Uncategorized", -baseMinor)
		}
	}
	if err := tRows.Err(); err != nil {
		tRows.Close()
		return nil, err
	}
	tRows.Close()

	// Headline current Net Worth across all positions (live prices + live FX).
	var onBudget, tracking int64
	for _, ps := range posStates {
		qDP := CurrencyDecimalPlaces(ps.quoteCur)
		qMinor := positionMarketValueQuoteMinorDec(ps.kind, ps.totalQtyDec, ps.livePriceDec, qDP)
		fx := liveRateForCurrency(rates, ps.quoteCur, currencyCode)
		baseVal := ConvertMinorWithRate(qMinor, qDP, fx, baseDP)
		if ps.onBudget {
			onBudget += baseVal
		} else {
			tracking += baseVal
		}
	}

	var totalIncome, totalExpense int64
	trends := make([]MonthlyTrendPoint, 0, len(months))
	netWorthTrends := make([]NetWorthPoint, 0, len(months))
	cumQtyByPos := make(map[string]Decimal, len(posStates))
	for pid, ps := range posStates {
		cumQtyByPos[pid] = ps.priorQtyDec
	}
	for _, m := range months {
		pt := trendMap[m]
		if pt.Expense < 0 {
			pt.Expense = 0
		}
		pt.Net = pt.Income - pt.Expense
		totalIncome += pt.Income
		totalExpense += pt.Expense
		trends = append(trends, MonthlyTrendPoint{
			Month:   pt.Month,
			Income:  MinorToMilli(pt.Income, baseDP),
			Expense: MinorToMilli(pt.Expense, baseDP),
			Net:     MinorToMilli(pt.Net, baseDP),
		})

		var monthOnBudget, monthTracking int64
		for pid, ps := range posStates {
			if delta, ok := ps.deltaByMon[m]; ok {
				cumQtyByPos[pid] = cumQtyByPos[pid].Add(delta)
			}
			qty := cumQtyByPos[pid]
			if qty.IsZero() {
				continue
			}
			qDP := CurrencyDecimalPlaces(ps.quoteCur)
			pDec := ps.livePriceDec
			if ps.kind == AssetKindSecurity {
				pDec = priceAsOf(ps.assetID, m, ps.livePriceDec)
			}
			qMinor := positionMarketValueQuoteMinorDec(ps.kind, qty, pDec, qDP)
			fx := fxAsOf(ps.quoteCur, m)
			valBase := ConvertMinorWithRate(qMinor, qDP, fx, baseDP)
			if ps.onBudget {
				monthOnBudget += valBase
			} else {
				monthTracking += valBase
			}
		}
		netWorthTrends = append(netWorthTrends, NetWorthPoint{
			Month:    m,
			OnBudget: MinorToMilli(monthOnBudget, baseDP),
			Tracking: MinorToMilli(monthTracking, baseDP),
			NetWorth: MinorToMilli(monthOnBudget+monthTracking, baseDP),
		})
	}

	var catSpending []CategorySpendItem
	var totalCatSpend int64
	for _, item := range catSpendMap {
		if item.Amount > 0 {
			totalCatSpend += item.Amount
			catSpending = append(catSpending, *item)
		}
	}
	sort.Slice(catSpending, func(i, j int) bool {
		return catSpending[i].Amount > catSpending[j].Amount
	})
	for i := range catSpending {
		if totalCatSpend > 0 {
			catSpending[i].Percentage = math.Round(float64(catSpending[i].Amount)/float64(totalCatSpend)*1000) / 10
		}
		catSpending[i].Amount = MinorToMilli(catSpending[i].Amount, baseDP)
	}
	if catSpending == nil {
		catSpending = []CategorySpendItem{}
	}

	var topPayees []CategorySpendItem
	for _, item := range payeeSpendMap {
		if item.Amount > 0 {
			topPayees = append(topPayees, *item)
		}
	}
	sort.Slice(topPayees, func(i, j int) bool {
		if topPayees[i].Amount != topPayees[j].Amount {
			return topPayees[i].Amount > topPayees[j].Amount
		}
		return topPayees[i].Name < topPayees[j].Name
	})
	if len(topPayees) > 8 {
		topPayees = topPayees[:8]
	}
	for i := range topPayees {
		if totalPayeeOutflow > 0 {
			topPayees[i].Percentage = math.Round(float64(topPayees[i].Amount)/float64(totalPayeeOutflow)*1000) / 10
		}
		topPayees[i].Amount = MinorToMilli(topPayees[i].Amount, baseDP)
	}
	if topPayees == nil {
		topPayees = []CategorySpendItem{}
	}

	netSavings := totalIncome - totalExpense
	var savingsRate float64
	if totalIncome > 0 {
		savingsRate = math.Round(float64(netSavings)/float64(totalIncome)*1000) / 10
	}

	return &ReportData{
		BudgetID:         budgetID,
		CurrencyCode:     currencyCode,
		StartMonth:       startMonth,
		EndMonth:         endMonth,
		TotalIncome:      MinorToMilli(totalIncome, baseDP),
		TotalExpense:     MinorToMilli(totalExpense, baseDP),
		NetSavings:       MinorToMilli(netSavings, baseDP),
		SavingsRate:      savingsRate,
		OnBudgetBalance:  MinorToMilli(onBudget, baseDP),
		TrackingBalance:  MinorToMilli(tracking, baseDP),
		NetWorth:         MinorToMilli(onBudget+tracking, baseDP),
		MonthlyTrends:    trends,
		NetWorthTrends:   netWorthTrends,
		CategorySpending: catSpending,
		TopPayees:        topPayees,
		AvailableMonths:  availMonths,
	}, nil
}
