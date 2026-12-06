package vault

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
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

		if _, err := tx.Exec(`
			INSERT INTO accounts (id, budget_id, name, account_type, currency_code, on_budget, hidden, sortable_index, note)
			VALUES (?, ?, 'Main Checking', 'Checking', ?, 1, 0, 1000, '')
		`, uuid.NewString(), id, currencyCode); err != nil {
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

// DeleteBudget deletes a budget and cascades to all child records.
func (v *Vault) DeleteBudget(budgetID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	_, err := v.db.Exec(`DELETE FROM budgets WHERE id = ?`, budgetID)
	return err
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

	mvMap, err := loadAccountMarketValues(v.db, budgetID, baseCurrency, baseDP, rates)
	if err != nil {
		return nil, err
	}
	allocModes := map[string]string{}
	if amRows, amErr := v.db.Query(`SELECT id, allocation_mode FROM accounts WHERE budget_id = ?`, budgetID); amErr == nil {
		for amRows.Next() {
			var id, m string
			if amRows.Scan(&id, &m) == nil {
				allocModes[id] = m
			}
		}
		amRows.Close()
	}

	rows, err := v.db.Query(`
		SELECT
			a.id, a.budget_id, a.name, a.account_type, a.currency_code, a.on_budget, a.hidden, a.sortable_index, a.note,
			COALESCE(SUM(t.amount), 0) AS total_bal,
			COALESCE(SUM(t.amount_minor), 0) AS total_bal_minor,
			COALESCE(SUM(CASE WHEN t.cleared IN ('Cleared', 'Reconciled') THEN t.amount ELSE 0 END), 0) AS cleared_bal,
			COALESCE(SUM(CASE WHEN t.cleared NOT IN ('Cleared', 'Reconciled') THEN t.amount ELSE 0 END), 0) AS uncleared_bal
		FROM accounts a
		LEFT JOIN transactions t ON t.account_id = a.id
		WHERE a.budget_id = ?
		GROUP BY a.id
		ORDER BY a.hidden ASC, a.on_budget DESC, a.sortable_index ASC, a.name ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []Account
	for rows.Next() {
		var a Account
		var balMinor int64
		if err := rows.Scan(
			&a.ID, &a.BudgetID, &a.Name, &a.AccountType, &a.CurrencyCode, &a.OnBudget, &a.Hidden, &a.SortableIndex, &a.Note,
			&a.Balance, &balMinor, &a.ClearedBalance, &a.UnclearedBalance,
		); err != nil {
			return nil, err
		}
		if a.CurrencyCode == "" {
			a.CurrencyCode = baseCurrency
		}
		accDP := CurrencyDecimalPlaces(a.CurrencyCode)
		a.DecimalPlaces = accDP
		liveRate := rates[strings.ToUpper(a.CurrencyCode)]
		if ValidateFXRate(liveRate) != nil {
			liveRate = DefaultRateToBase(a.CurrencyCode, baseCurrency)
		}
		if strings.EqualFold(a.CurrencyCode, baseCurrency) {
			liveRate = 1.0
		}
		a.BalanceInBase = MinorToMilli(ConvertMinorWithRate(balMinor, accDP, liveRate, baseDP), baseDP)
		a.AllocationMode = normalizeAllocMode(allocModes[a.ID])
		a.EffectiveBalance = a.Balance
		a.EffectiveBalanceInBase = a.BalanceInBase
		if mv, ok := mvMap[a.ID]; ok {
			a.HasMarketValue = true
			a.MarketValue = MinorToMilli(mv.nativeMinor, accDP)
			a.MarketValueInBase = MinorToMilli(mv.baseMinor, baseDP)
			a.EffectiveBalance = a.MarketValue
			a.EffectiveBalanceInBase = a.MarketValueInBase
		}
		list = append(list, a)
	}
	if list == nil {
		list = []Account{}
	}
	return list, rows.Err()
}

// CreateAccount adds a new account (in currencyCode, defaulting to budget Base Currency) and an optional starting balance transaction.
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

	var maxSort int64
	_ = tx.QueryRow(`SELECT COALESCE(MAX(sortable_index), 0) FROM accounts WHERE budget_id = ?`, budgetID).Scan(&maxSort)

	accID := uuid.NewString()
	if _, err := tx.Exec(`
		INSERT INTO accounts (id, budget_id, name, account_type, currency_code, on_budget, hidden, sortable_index, note)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, '')
	`, accID, budgetID, name, accountType, currencyCode, onBudget, maxSort+1000); err != nil {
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
		baseMinor := ConvertMinorWithRate(startAmtMinor, accDP, fxToBase, baseDP)
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Opening balance', 'Cleared', '', '', '', 1.0, ?)
		`, uuid.NewString(), budgetID, accID, time.Now().Format("2006-01-02"), startAmtMilli, startAmtMinor, accDP, baseMinor, baseDP, payeeID, catID, fxToBase); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	liveRate := rates[strings.ToUpper(currencyCode)]
	if ValidateFXRate(liveRate) != nil {
		liveRate = DefaultRateToBase(currencyCode, baseCurrency)
	}
	if strings.EqualFold(currencyCode, baseCurrency) {
		liveRate = 1.0
	}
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

// UpdateAccount updates account properties including native currencyCode.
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
	var oldCurrency string
	if err := tx.QueryRow(`SELECT currency_code FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&oldCurrency); err != nil {
		return fmt.Errorf("account not found: %w", err)
	}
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

	if _, err := tx.Exec(`
		UPDATE accounts SET name = ?, account_type = ?, currency_code = ?, on_budget = ?, hidden = ?
		WHERE id = ? AND budget_id = ?
	`, name, accountType, currencyCode, onBudget, hidden, accountID, budgetID); err != nil {
		return err
	}

	// When an account's currency changes (e.g. USD -> SGD or USD dp=2 -> JPY dp=0),
	// recompute exact integer minor units, decimal_places, fx_rate, and frozen base_amount_minor
	// on all transactions and split sub_transactions for this account atomically so balances
	// and budget accounting identities remain 100% consistent.
	if !strings.EqualFold(oldCurrency, currencyCode) {
		newDP := CurrencyDecimalPlaces(currencyCode)
		baseDP := CurrencyDecimalPlaces(baseCurrency)
		newFX := LookupRateToBaseTx(tx, currencyCode, baseCurrency)

		tRows, err := tx.Query(`
			SELECT id, amount FROM transactions WHERE budget_id = ? AND account_id = ?
		`, budgetID, accountID)
		if err != nil {
			return err
		}
		type txRecompute struct {
			id        string
			amtMilli  int64
			amtMinor  int64
			baseMinor int64
		}
		txByID := make(map[string]txRecompute)
		var txList []txRecompute
		for tRows.Next() {
			var id string
			var rawAmt int64
			if err := tRows.Scan(&id, &rawAmt); err != nil {
				tRows.Close()
				return err
			}
			amtMinor := MilliToMinor(rawAmt, newDP)
			rec := txRecompute{
				id:        id,
				amtMilli:  MinorToMilli(amtMinor, newDP),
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
			txUpd, err := tx.Prepare(`
				UPDATE transactions
				SET amount = ?, amount_minor = ?, decimal_places = ?, base_amount_minor = ?, base_decimal_places = ?, fx_rate = ?
				WHERE id = ? AND budget_id = ?
			`)
			if err != nil {
				return err
			}
			for _, r := range txList {
				if _, err := txUpd.Exec(r.amtMilli, r.amtMinor, newDP, r.baseMinor, baseDP, newFX, r.id, budgetID); err != nil {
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

			// Recompute split sub_transactions for this account preserving parent native & base sums identically.
			type subRaw struct {
				id       string
				amtMilli int64
			}
			subsByParent := make(map[string][]subRaw)
			sRows, err := tx.Query(`
				SELECT st.id, st.transaction_id, st.amount
				FROM sub_transactions st
				JOIN transactions t ON t.id = st.transaction_id
				WHERE t.budget_id = ? AND t.account_id = ?
				ORDER BY st.rowid ASC
			`, budgetID, accountID)
			if err != nil {
				return err
			}
			for sRows.Next() {
				var sid, pid string
				var amtMilli int64
				if err := sRows.Scan(&sid, &pid, &amtMilli); err != nil {
					sRows.Close()
					return err
				}
				subsByParent[pid] = append(subsByParent[pid], subRaw{id: sid, amtMilli: amtMilli})
			}
			if err := sRows.Err(); err != nil {
				sRows.Close()
				return err
			}
			sRows.Close()

			if len(subsByParent) > 0 {
				subUpd, err := tx.Prepare(`
					UPDATE sub_transactions
					SET amount = ?, amount_minor = ?, decimal_places = ?, base_amount_minor = ?, base_decimal_places = ?
					WHERE id = ?
				`)
				if err != nil {
					return err
				}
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
						if _, err := subUpd.Exec(MinorToMilli(subMinors[i], newDP), subMinors[i], newDP, subBaseMinors[i], baseDP, s.id); err != nil {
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

// DeleteAccount removes an account and its transactions, unlinking any paired transfer rows on other accounts.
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
		SET transfer_account_id = '', transfer_transaction_id = ''
		WHERE budget_id = ? AND transfer_account_id = ?
	`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions
		SET transfer_account_id = '', transfer_transaction_id = ''
		WHERE transfer_account_id = ?
		  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, accountID, budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE payees
		SET target_account_id = ''
		WHERE budget_id = ? AND target_account_id = ?
	`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM scheduled_transactions WHERE budget_id = ? AND account_id = ?`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM investment_holdings WHERE budget_id = ? AND account_id = ?`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE import_parsers SET account_id = '' WHERE budget_id = ? AND account_id = ?`, budgetID, accountID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID); err != nil {
		return err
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
		SELECT id, budget_id, master_category_id, name, hidden, sortable_index, note, target_amount_minor, autofill_mode, autofill_avg_months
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
		var targetMinor sql.NullInt64
		if err := cRows.Scan(&c.ID, &c.BudgetID, &c.MasterCategoryID, &c.Name, &c.Hidden, &c.SortableIndex, &c.Note, &targetMinor, &c.AutofillMode, &c.AutofillAvgMonths); err != nil {
			return nil, err
		}
		if targetMinor.Valid {
			milli := MinorToMilli(targetMinor.Int64, baseDP)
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
			SELECT substr(t.date, 1, 7), t.base_amount_minor
			FROM transactions t
			JOIN accounts a ON a.id = t.account_id
			WHERE t.budget_id = ? AND a.on_budget = 1 AND t.category_id = ?
			  AND NOT EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id)
		`, budgetID, catID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var m string
			var baseMinor int64
			if err := rows.Scan(&m, &baseMinor); err != nil {
				rows.Close()
				return err
			}
			if len(m) == 7 {
				monthSet[m] = struct{}{}
				dst[m] += baseMinor
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		// Sum frozen integer base_amount_minor directly from split sub_transactions matching catID.
		sRows, err := tx.Query(`
			SELECT substr(t.date, 1, 7), st.base_amount_minor
			FROM sub_transactions st
			JOIN transactions t ON t.id = st.transaction_id
			JOIN accounts a ON a.id = t.account_id
			WHERE t.budget_id = ? AND a.on_budget = 1 AND st.category_id = ?
		`, budgetID, catID)
		if err != nil {
			return err
		}
		for sRows.Next() {
			var m string
			var baseMinor int64
			if err := sRows.Scan(&m, &baseMinor); err != nil {
				sRows.Close()
				return err
			}
			if len(m) == 7 {
				monthSet[m] = struct{}{}
				dst[m] += baseMinor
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
			SELECT month, budgeted_minor, overspending_handling
			FROM monthly_budgets
			WHERE budget_id = ? AND category_id = ?
		`, budgetID, catID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r mbRow
			if err := rows.Scan(&r.month, &r.budMinor, &r.handling); err != nil {
				return err
			}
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

	// 3. Merge monthly_budgets: sum exact integer budgeted_minor per month and preserve 'Confined'.
	for _, r := range budSrc {
		budMilli := MinorToMilli(r.budMinor, baseDP)
		if _, err := tx.Exec(`
			INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places, overspending_handling)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
				budgeted_minor = monthly_budgets.budgeted_minor + excluded.budgeted_minor,
				budgeted = monthly_budgets.budgeted + excluded.budgeted,
				decimal_places = excluded.decimal_places,
				overspending_handling = CASE
					WHEN excluded.overspending_handling = 'Confined' OR monthly_budgets.overspending_handling = 'Confined' THEN 'Confined'
					ELSE ''
				END
		`, budgetID, r.month, targetCategoryID, budMilli, r.budMinor, baseDP, r.handling); err != nil {
			return err
		}
	}

	// 4. Apply exact integer overspending-preservation adjustments to targetCategoryID in subsequent months.
	for m, adj := range adjByMonth {
		if adj == 0 {
			continue
		}
		adjMilli := MinorToMilli(adj, baseDP)
		if _, err := tx.Exec(`
			INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places, overspending_handling)
			VALUES (?, ?, ?, ?, ?, ?, '')
			ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
				budgeted_minor = monthly_budgets.budgeted_minor + excluded.budgeted_minor,
				budgeted = monthly_budgets.budgeted + excluded.budgeted,
				decimal_places = excluded.decimal_places
		`, budgetID, m, targetCategoryID, adjMilli, adj, baseDP); err != nil {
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

const (
	// MaxMonetaryMilliunits bounds user-supplied wire milliunits (1e15 = 1e12 major units),
	// staying safely inside exact 53-bit IEEE-754 integers with >9000x headroom below math.MaxInt64.
	MaxMonetaryMilliunits int64 = 1_000_000_000_000_000
	MaxAutofillAvgMonths        = 120
	minBudgetYear               = 1900
	maxBudgetYear               = 2200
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
	budMilli := MinorToMilli(budMinor, baseDP)
	if _, err := v.db.Exec(`
		INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places, overspending_handling)
		VALUES (?, ?, ?, ?, ?, ?, '')
		ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
			budgeted = excluded.budgeted,
			budgeted_minor = excluded.budgeted_minor,
			decimal_places = excluded.decimal_places
	`, budgetID, month, categoryID, budMilli, budMinor, baseDP); err != nil {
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
		INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places, overspending_handling)
		VALUES (?, ?, ?, 0, 0, ?, ?)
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

	res, err := v.db.Exec(`
		UPDATE categories
		SET autofill_mode = ?, target_amount_minor = ?, autofill_avg_months = ?
		WHERE id = ? AND budget_id = ?
	`, normMode, targetMinor, storeAvgMonths, categoryID, budgetID)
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
		SELECT st.transaction_id, st.category_id, st.base_amount_minor
		FROM sub_transactions st
		JOIN transactions t ON t.id = st.transaction_id
		JOIN accounts a ON a.id = t.account_id
		WHERE t.budget_id = ? AND a.on_budget = 1
		ORDER BY st.rowid ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for subRows.Next() {
		var txID, cid string
		var baseMinor int64
		if err := subRows.Scan(&txID, &cid, &baseMinor); err != nil {
			subRows.Close()
			return nil, err
		}
		subsByTx[txID] = append(subsByTx[txID], rawSub{catID: cid, baseMinor: baseMinor})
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
		SELECT t.id, substr(t.date, 1, 7), t.category_id, t.base_amount_minor
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		WHERE t.budget_id = ? AND a.on_budget = 1
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for txRows.Next() {
		var txID, m, cid string
		var baseMinor int64
		if err := txRows.Scan(&txID, &m, &cid, &baseMinor); err != nil {
			txRows.Close()
			return nil, err
		}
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
		SELECT month, category_id, budgeted_minor, overspending_handling
		FROM monthly_budgets
		WHERE budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for mbRows.Next() {
		var m, cid, handling string
		var budMinor int64
		if err := mbRows.Scan(&m, &cid, &budMinor, &handling); err != nil {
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
		monthlyBudgeted[m][cid] = mbEntry{budMinor: budMinor, handling: handling}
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
		INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted, budgeted_minor, decimal_places, overspending_handling)
		VALUES (?, ?, ?, ?, ?, ?, '')
		ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
			budgeted = excluded.budgeted,
			budgeted_minor = excluded.budgeted_minor,
			decimal_places = excluded.decimal_places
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
		allocMilli := MinorToMilli(allocMinor, baseDP)
		if _, err := stmt.Exec(budgetID, targetMonth, ac.catID, allocMilli, allocMinor, baseDP); err != nil {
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
		SELECT st.transaction_id, st.category_id, st.base_amount_minor
		FROM sub_transactions st
		JOIN transactions t ON t.id = st.transaction_id
		JOIN accounts a ON a.id = t.account_id
		WHERE t.budget_id = ? AND a.on_budget = 1
		ORDER BY st.rowid ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for subRows.Next() {
		var txID, cid string
		var baseMinor int64
		if err := subRows.Scan(&txID, &cid, &baseMinor); err != nil {
			subRows.Close()
			return nil, err
		}
		subsByTx[txID] = append(subsByTx[txID], rawSub{catID: cid, baseMinor: baseMinor})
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
	var onBudgetCashMinor, trackingBalanceMinor int64
	trackingLedgerByAcc := make(map[string]int64)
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

	txRows, err := v.db.Query(`
		SELECT t.id, substr(t.date, 1, 7), t.category_id, t.amount_minor, t.decimal_places, t.base_amount_minor, a.on_budget, a.currency_code, t.account_id
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		WHERE t.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for txRows.Next() {
		var txID, m, cid, accCur, txAccID string
		var amtMinor, baseMinor int64
		var dp int
		var onBudget bool
		if err := txRows.Scan(&txID, &m, &cid, &amtMinor, &dp, &baseMinor, &onBudget, &accCur, &txAccID); err != nil {
			txRows.Close()
			return nil, err
		}
		if accCur == "" {
			accCur = currencyCode
		}
		// Live FX valuation for Net Worth / account cash readout.
		liveRate := 1.0
		if !strings.EqualFold(accCur, currencyCode) {
			liveRate = rates[strings.ToUpper(accCur)]
			if ValidateFXRate(liveRate) != nil {
				liveRate = DefaultRateToBase(accCur, currencyCode)
			}
		}
		liveBaseMinor := ConvertMinorWithRate(amtMinor, dp, liveRate, baseDP)
		if !onBudget {
			trackingBalanceMinor += liveBaseMinor
			trackingLedgerByAcc[txAccID] += liveBaseMinor
			continue
		}
		onBudgetCashMinor += liveBaseMinor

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

	// Real-time Net Worth: open off-budget Holdings-Valued accounts use Sum(Holdings Market Value)
	// instead of their ledger (never touches on-budget cash, so the budget identity is unaffected).
	if mvMap, mvErr := loadAccountMarketValues(v.db, budgetID, currencyCode, baseDP, rates); mvErr == nil && len(mvMap) > 0 {
		trackingBalanceMinor += applyMarketValueAdjustment(mvMap, trackingLedgerByAcc)
	}

	// Load all monthly_budgets entries as exact integer minor units.
	monthlyBudgeted := make(map[string]map[string]mbEntry)
	mbRows, err := v.db.Query(`
		SELECT month, category_id, budgeted_minor, overspending_handling
		FROM monthly_budgets
		WHERE budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for mbRows.Next() {
		var m, cid, handling string
		var budMinor int64
		if err := mbRows.Scan(&m, &cid, &budMinor, &handling); err != nil {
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
		monthlyBudgeted[m][cid] = mbEntry{budMinor: budMinor, handling: handling}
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
		NetWorth:         MinorToMilli(onBudgetCashMinor+trackingBalanceMinor, baseDP),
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
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	baseWhere := []string{"t.budget_id = ?"}
	baseArgs := []any{budgetID}

	if accountID != "" {
		baseWhere = append(baseWhere, "t.account_id = ?")
		baseArgs = append(baseArgs, accountID)
	}
	if categoryID != "" {
		baseWhere = append(baseWhere, "(t.category_id = ? OR EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND st.category_id = ?))")
		baseArgs = append(baseArgs, categoryID, categoryID)
		if accountID == "" {
			baseWhere = append(baseWhere, "a.on_budget = 1")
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
	if accountID != "" {
		_ = v.db.QueryRow(`SELECT currency_code FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&summaryCurrency)
		if summaryCurrency == "" {
			summaryCurrency = baseCurrency
		}
	}

	var totalCount int
	var totalInflow, totalOutflow int64
	if accountID != "" {
		countSQL := fmt.Sprintf(`
			SELECT
				COUNT(*),
				COALESCE(SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN t.amount < 0 THEN t.amount ELSE 0 END), 0)
			FROM transactions t
			JOIN accounts a ON a.id = t.account_id
			LEFT JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			LEFT JOIN master_categories mc ON mc.id = c.master_category_id
			WHERE %s
		`, whereClause)
		if err := v.db.QueryRow(countSQL, exactArgs...).Scan(&totalCount, &totalInflow, &totalOutflow); err != nil {
			return nil, err
		}
	} else {
		// All Accounts: sum exact frozen integer base_amount_minor in Base Currency.
		countSQL := fmt.Sprintf(`
			SELECT
				COUNT(*),
				COALESCE(SUM(CASE WHEN t.base_amount_minor > 0 THEN t.base_amount_minor ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN t.base_amount_minor < 0 THEN t.base_amount_minor ELSE 0 END), 0)
			FROM transactions t
			JOIN accounts a ON a.id = t.account_id
			LEFT JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			LEFT JOIN master_categories mc ON mc.id = c.master_category_id
			WHERE %s
		`, whereClause)
		var infMinor, outfMinor int64
		if err := v.db.QueryRow(countSQL, exactArgs...).Scan(&totalCount, &infMinor, &outfMinor); err != nil {
			return nil, err
		}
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
		for mRows.Next() {
			var ym string
			if err := mRows.Scan(&ym); err == nil && len(ym) == 7 {
				availMonths = append(availMonths, ym)
			}
		}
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

	querySQL := fmt.Sprintf(`
		SELECT
			t.id, t.budget_id, t.account_id, a.name, a.currency_code,
			t.date, t.amount, t.amount_minor, t.decimal_places, t.base_amount_minor, t.base_decimal_places,
			t.payee_id, COALESCE(p.name, ''),
			t.category_id, COALESCE(c.name, ''), COALESCE(mc.name, ''),
			t.memo, t.cleared, t.flag, t.transfer_account_id, t.transfer_transaction_id,
			COALESCE(ta.currency_code, ''), t.exchange_rate, t.fx_rate, COALESCE(tt.amount, st_link.amount, 0), t.matched_tx_id
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN accounts ta ON ta.id = t.transfer_account_id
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
		var t Transaction
		if err := rows.Scan(
			&t.ID, &t.BudgetID, &t.AccountID, &t.AccountName, &t.AccountCurrency,
			&t.Date, &t.Amount, &t.AmountMinor, &t.DecimalPlaces, &t.BaseAmountMinor, &t.BaseDecimalPlaces,
			&t.PayeeID, &t.PayeeName,
			&t.CategoryID, &t.CategoryName, &t.MasterCatName,
			&t.Memo, &t.Cleared, &t.Flag, &t.TransferAccountID, &t.TransferTxID,
			&t.TransferCurrency, &t.ExchangeRate, &t.FXRate, &t.TransferAmount, &t.MatchedTxID,
		); err != nil {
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
			SELECT
				st.id, st.transaction_id, st.category_id, COALESCE(c.name, ''),
				st.amount, st.amount_minor, st.decimal_places, st.base_amount_minor, st.base_decimal_places,
				st.memo, st.flag, st.payee_id, COALESCE(sp.name, ''), st.transfer_account_id, st.transfer_transaction_id,
				COALESCE(sta.currency_code, ''), st.exchange_rate, st.transfer_amount
			FROM sub_transactions st
			LEFT JOIN categories c ON c.id = st.category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			LEFT JOIN accounts sta ON sta.id = st.transfer_account_id
			WHERE st.transaction_id IN (%s)
			ORDER BY st.rowid ASC
		`, strings.Join(placeholders, ",")), sArgs...)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		for sRows.Next() {
			var st SubTransaction
			if err := sRows.Scan(
				&st.ID, &st.TransactionID, &st.CategoryID, &st.CategoryName,
				&st.Amount, &st.AmountMinor, &st.DecimalPlaces, &st.BaseAmountMinor, &st.BaseDecimalPlaces,
				&st.Memo, &st.Flag, &st.PayeeID, &st.PayeeName, &st.TransferAccountID, &st.TransferTxID,
				&st.TransferCurrency, &st.ExchangeRate, &st.TransferAmount,
			); err != nil {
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

func (v *Vault) listTransactionsFuzzyFallback(
	baseWhereClause string,
	baseArgs []any,
	bareTerms []string,
	accountID string,
	baseCurrency string,
	baseDP int,
	limit, offset int,
) ([]Transaction, int, int64, int64, error) {
	querySQL := fmt.Sprintf(`
		SELECT
			t.id, t.budget_id, t.account_id, a.name, a.currency_code,
			t.date, t.amount, t.amount_minor, t.decimal_places, t.base_amount_minor, t.base_decimal_places,
			t.payee_id, COALESCE(p.name, ''),
			t.category_id, COALESCE(c.name, ''), COALESCE(mc.name, ''),
			t.memo, t.cleared, t.flag, t.transfer_account_id, t.transfer_transaction_id,
			COALESCE(ta.currency_code, ''), t.exchange_rate, t.fx_rate, COALESCE(tt.amount, st_link.amount, 0), t.matched_tx_id
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN accounts ta ON ta.id = t.transfer_account_id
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
		var t Transaction
		if err := rows.Scan(
			&t.ID, &t.BudgetID, &t.AccountID, &t.AccountName, &t.AccountCurrency,
			&t.Date, &t.Amount, &t.AmountMinor, &t.DecimalPlaces, &t.BaseAmountMinor, &t.BaseDecimalPlaces,
			&t.PayeeID, &t.PayeeName,
			&t.CategoryID, &t.CategoryName, &t.MasterCatName,
			&t.Memo, &t.Cleared, &t.Flag, &t.TransferAccountID, &t.TransferTxID,
			&t.TransferCurrency, &t.ExchangeRate, &t.FXRate, &t.TransferAmount, &t.MatchedTxID,
		); err != nil {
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
			SELECT
				st.id, st.transaction_id, st.category_id, COALESCE(c.name, ''),
				st.amount, st.amount_minor, st.decimal_places, st.base_amount_minor, st.base_decimal_places,
				st.memo, st.flag, st.payee_id, COALESCE(sp.name, ''), st.transfer_account_id, st.transfer_transaction_id,
				COALESCE(sta.currency_code, ''), st.exchange_rate, st.transfer_amount
			FROM sub_transactions st
			LEFT JOIN categories c ON c.id = st.category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			LEFT JOIN accounts sta ON sta.id = st.transfer_account_id
			WHERE st.transaction_id IN (%s)
			ORDER BY st.rowid ASC
		`, strings.Join(placeholders, ",")), sArgs...)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		for sRows.Next() {
			var st SubTransaction
			if err := sRows.Scan(
				&st.ID, &st.TransactionID, &st.CategoryID, &st.CategoryName,
				&st.Amount, &st.AmountMinor, &st.DecimalPlaces, &st.BaseAmountMinor, &st.BaseDecimalPlaces,
				&st.Memo, &st.Flag, &st.PayeeID, &st.PayeeName, &st.TransferAccountID, &st.TransferTxID,
				&st.TransferCurrency, &st.ExchangeRate, &st.TransferAmount,
			); err != nil {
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
		sb.WriteString(fmt.Sprintf("%.2f", math.Abs(float64(t.Amount))/1000.0))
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

	var t Transaction
	err := v.db.QueryRow(`
		SELECT
			t.id, t.budget_id, t.account_id, a.name, a.currency_code,
			t.date, t.amount, t.amount_minor, t.decimal_places, t.base_amount_minor, t.base_decimal_places,
			t.payee_id, COALESCE(p.name, ''),
			t.category_id, COALESCE(c.name, ''), COALESCE(mc.name, ''),
			t.memo, t.cleared, t.flag, t.transfer_account_id, t.transfer_transaction_id,
			COALESCE(ta.currency_code, ''), t.exchange_rate, t.fx_rate, COALESCE(tt.amount, st_link.amount, 0), t.matched_tx_id
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN accounts ta ON ta.id = t.transfer_account_id
		LEFT JOIN transactions tt ON tt.id = t.transfer_transaction_id
		LEFT JOIN sub_transactions st_link ON st_link.id = t.transfer_transaction_id
		WHERE t.budget_id = ? AND t.id = ?
	`, budgetID, txID).Scan(
		&t.ID, &t.BudgetID, &t.AccountID, &t.AccountName, &t.AccountCurrency,
		&t.Date, &t.Amount, &t.AmountMinor, &t.DecimalPlaces, &t.BaseAmountMinor, &t.BaseDecimalPlaces,
		&t.PayeeID, &t.PayeeName,
		&t.CategoryID, &t.CategoryName, &t.MasterCatName,
		&t.Memo, &t.Cleared, &t.Flag, &t.TransferAccountID, &t.TransferTxID,
		&t.TransferCurrency, &t.ExchangeRate, &t.FXRate, &t.TransferAmount, &t.MatchedTxID,
	)
	if err != nil {
		if err == sql.ErrNoRows {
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
			SELECT
				st.id, st.transaction_id, st.category_id, COALESCE(c.name, ''),
				st.amount, st.amount_minor, st.decimal_places, st.base_amount_minor, st.base_decimal_places,
				st.memo, st.flag, st.payee_id, COALESCE(sp.name, ''), st.transfer_account_id, st.transfer_transaction_id,
				COALESCE(sta.currency_code, ''), st.exchange_rate, st.transfer_amount
			FROM sub_transactions st
			LEFT JOIN categories c ON c.id = st.category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			LEFT JOIN accounts sta ON sta.id = st.transfer_account_id
			WHERE st.transaction_id = ?
			ORDER BY st.rowid ASC
		`, t.ID)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		for sRows.Next() {
			var st SubTransaction
			if err := sRows.Scan(
				&st.ID, &st.TransactionID, &st.CategoryID, &st.CategoryName,
				&st.Amount, &st.AmountMinor, &st.DecimalPlaces, &st.BaseAmountMinor, &st.BaseDecimalPlaces,
				&st.Memo, &st.Flag, &st.PayeeID, &st.PayeeName, &st.TransferAccountID, &st.TransferTxID,
				&st.TransferCurrency, &st.ExchangeRate, &st.TransferAmount,
			); err != nil {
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
	if req.BudgetID == "" || req.AccountID == "" {
		return nil, fmt.Errorf("budgetId and accountId are required")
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
	if req.TransferAccountID != "" && req.TransferAccountID == req.AccountID {
		return nil, fmt.Errorf("cannot transfer to the same account")
	}
	if len(req.SubTransactions) > 0 {
		if req.TransferAccountID != "" {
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

	var srcAccName, srcCurrency string
	var srcOnBudget bool
	if err := tx.QueryRow(`SELECT name, on_budget, currency_code FROM accounts WHERE id = ? AND budget_id = ?`, req.AccountID, req.BudgetID).Scan(&srcAccName, &srcOnBudget, &srcCurrency); err != nil {
		return nil, fmt.Errorf("account not found in budget: %w", err)
	}
	var baseCurrency string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, req.BudgetID).Scan(&baseCurrency)
	if srcCurrency == "" {
		srcCurrency = baseCurrency
	}

	payeeName := strings.TrimSpace(req.PayeeName)
	var targetAccName, targetCurrency string
	var targetOnBudget bool
	isTransfer := req.TransferAccountID != ""
	srcCatID := req.CategoryID
	counterCatID := ""
	exchangeRate := 1.0
	counterExchangeRate := 1.0
	counterAmount := -req.Amount

	if isTransfer {
		if err := tx.QueryRow(`SELECT name, on_budget, currency_code FROM accounts WHERE id = ? AND budget_id = ?`, req.TransferAccountID, req.BudgetID).Scan(&targetAccName, &targetOnBudget, &targetCurrency); err != nil {
			return nil, fmt.Errorf("transfer account not found: %w", err)
		}
		if targetCurrency == "" {
			targetCurrency = baseCurrency
		}
		payeeName = "Transfer : " + targetAccName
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

	payeeID, err := ensurePayeeTx(tx, req.BudgetID, payeeName)
	if err != nil {
		return nil, err
	}

	isNew := req.ID == ""
	txID := req.ID
	var existingTransferTxID string
	var isSplitCounterLeg bool
	var linkedSubAmt int64
	srcFXToBase := LookupRateToBaseTx(tx, srcCurrency, baseCurrency)
	counterFXToBase := 1.0
	if isTransfer {
		counterFXToBase = LookupRateToBaseTx(tx, targetCurrency, baseCurrency)
	}
	if isNew {
		txID = uuid.NewString()
	} else {
		var existingAccID, existingTransferAccID, existingCatID string
		var existingAmt int64
		var existingFX, existingFXToBase float64
		if err := tx.QueryRow(`
			SELECT account_id, amount, category_id, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
			FROM transactions WHERE id = ? AND budget_id = ?
		`, txID, req.BudgetID).Scan(&existingAccID, &existingAmt, &existingCatID, &existingTransferAccID, &existingTransferTxID, &existingFX, &existingFXToBase); err != nil {
			return nil, fmt.Errorf("transaction not found: %w", err)
		}
		if req.AccountID != existingAccID {
			_, _ = tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND (id = ? OR matched_tx_id = ?)`, req.BudgetID, txID, txID)
		}
		// Preserve historical frozen fx_rate when editing within the same account currency.
		var existingAccCur string
		_ = tx.QueryRow(`SELECT currency_code FROM accounts WHERE id = ?`, existingAccID).Scan(&existingAccCur)
		if strings.EqualFold(existingAccCur, srcCurrency) && ValidateFXRate(existingFXToBase) == nil {
			srcFXToBase = existingFXToBase
		} else if !strings.EqualFold(existingAccCur, srcCurrency) {
			clearTxFXAnchor(tx, tx, txID)
		}
		if existingTransferTxID != "" {
			if err := tx.QueryRow(`SELECT amount FROM sub_transactions WHERE id = ?`, existingTransferTxID).Scan(&linkedSubAmt); err == nil {
				isSplitCounterLeg = true
				// Counter-leg spawned by a split transfer in another account: allow harmless metadata edits
				// (date, memo, cleared, flag), but reject structural/amount/FX edits so balances never diverge.
				if req.AccountID != existingAccID ||
					req.Amount != existingAmt ||
					req.TransferAccountID != existingTransferAccID ||
					len(req.SubTransactions) > 0 ||
					(req.TransferAmount != 0 && req.TransferAmount != linkedSubAmt) ||
					(req.ExchangeRate > 0 && math.Abs(req.ExchangeRate-existingFX) > 1e-4) {
					return nil, fmt.Errorf("this transfer is linked to a split transaction in another account; edit the parent split transaction to change amount, accounts, or FX rate")
				}
				srcCatID = existingCatID
				exchangeRate = existingFX
				counterAmount = linkedSubAmt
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
	srcBaseMinor := ConvertMinorWithRate(srcAmtMinor, srcDP, srcFXToBase, baseDP)
	var counterAmtMinor, counterAmtMilli, counterBaseMinor int64
	if isTransfer {
		counterAmtMinor = MilliToMinor(counterAmount, targetDP)
		counterAmtMilli = MinorToMilli(counterAmtMinor, targetDP)
		counterBaseMinor = ConvertMinorWithRate(counterAmtMinor, targetDP, counterFXToBase, baseDP)
	}

	var transferTxID string
	if isNew {
		if isTransfer {
			transferTxID = uuid.NewString()
		}
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, txID, req.BudgetID, req.AccountID, req.Date, srcAmtMilli, srcAmtMinor, srcDP, srcBaseMinor, baseDP, payeeID, srcCatID, req.Memo, req.Cleared, req.Flag, req.TransferAccountID, transferTxID, exchangeRate, srcFXToBase); err != nil {
			return nil, err
		}

		if isTransfer {
			counterPayeeID, err := ensurePayeeTx(tx, req.BudgetID, "Transfer : "+srcAccName)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`
				INSERT INTO transactions (
					id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
					payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?)
			`, transferTxID, req.BudgetID, req.TransferAccountID, req.Date, counterAmtMilli, counterAmtMinor, targetDP, counterBaseMinor, baseDP, counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, txID, counterExchangeRate, counterFXToBase); err != nil {
				return nil, err
			}
		}
	} else if isSplitCounterLeg {
		// Metadata-only update on a split-spawned counter-leg; never touch or insert into transactions for stID.
		transferTxID = existingTransferTxID
		if _, err := tx.Exec(`
			UPDATE transactions
			SET date = ?, memo = ?, cleared = ?, flag = ?
			WHERE id = ? AND budget_id = ?
		`, req.Date, req.Memo, req.Cleared, req.Flag, txID, req.BudgetID); err != nil {
			return nil, err
		}
	} else {
		switch {
		case isTransfer && existingTransferTxID != "":
			// Update existing transfer pair (including possible account, target account, or FX rate change).
			transferTxID = existingTransferTxID
			counterPayeeID, err := ensurePayeeTx(tx, req.BudgetID, "Transfer : "+srcAccName)
			if err != nil {
				return nil, err
			}
			// Preserve existing counter fx_rate if target account currency hasn't changed.
			var oldCounterAccID string
			var oldCounterFXToBase float64
			if err := tx.QueryRow(`SELECT account_id, fx_rate FROM transactions WHERE id = ? AND budget_id = ?`, transferTxID, req.BudgetID).Scan(&oldCounterAccID, &oldCounterFXToBase); err == nil {
				var oldCounterCur string
				_ = tx.QueryRow(`SELECT currency_code FROM accounts WHERE id = ?`, oldCounterAccID).Scan(&oldCounterCur)
				if strings.EqualFold(oldCounterCur, targetCurrency) && ValidateFXRate(oldCounterFXToBase) == nil {
					counterFXToBase = oldCounterFXToBase
				}
			}
			counterBaseMinor = ConvertMinorWithRate(counterAmtMinor, targetDP, counterFXToBase, baseDP)
			res, err := tx.Exec(`
				UPDATE transactions
				SET account_id = ?, date = ?, amount = ?, amount_minor = ?, decimal_places = ?, base_amount_minor = ?, base_decimal_places = ?,
				    payee_id = ?, category_id = ?, memo = ?, flag = ?, transfer_account_id = ?, exchange_rate = ?, fx_rate = ?
				WHERE id = ? AND budget_id = ?
			`, req.TransferAccountID, req.Date, counterAmtMilli, counterAmtMinor, targetDP, counterBaseMinor, baseDP, counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, counterExchangeRate, counterFXToBase, transferTxID, req.BudgetID)
			if err != nil {
				return nil, err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				// Counter-row was missing; recreate it cleanly.
				if _, err := tx.Exec(`
					INSERT INTO transactions (
						id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
						payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?)
				`, transferTxID, req.BudgetID, req.TransferAccountID, req.Date, counterAmtMilli, counterAmtMinor, targetDP, counterBaseMinor, baseDP, counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, txID, counterExchangeRate, counterFXToBase); err != nil {
					return nil, err
				}
			}
		case isTransfer && existingTransferTxID == "":
			// Transition non-transfer -> transfer: create paired counter-transaction.
			transferTxID = uuid.NewString()
			counterPayeeID, err := ensurePayeeTx(tx, req.BudgetID, "Transfer : "+srcAccName)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`
				INSERT INTO transactions (
					id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
					payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?)
			`, transferTxID, req.BudgetID, req.TransferAccountID, req.Date, counterAmtMilli, counterAmtMinor, targetDP, counterBaseMinor, baseDP, counterPayeeID, counterCatID, req.Memo, req.Flag, req.AccountID, txID, counterExchangeRate, counterFXToBase); err != nil {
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
			SET account_id = ?, date = ?, amount = ?, amount_minor = ?, decimal_places = ?, base_amount_minor = ?, base_decimal_places = ?,
			    payee_id = ?, category_id = ?, memo = ?, cleared = ?, flag = ?, transfer_account_id = ?, transfer_transaction_id = ?, exchange_rate = ?, fx_rate = ?
			WHERE id = ? AND budget_id = ?
		`, req.AccountID, req.Date, srcAmtMilli, srcAmtMinor, srcDP, srcBaseMinor, baseDP, payeeID, srcCatID, req.Memo, req.Cleared, req.Flag, req.TransferAccountID, transferTxID, exchangeRate, srcFXToBase, txID, req.BudgetID); err != nil {
			return nil, err
		}
	}

	// Always clean up old sub-transactions and any counter-transactions linked from old split transfer legs.
	if !isNew || len(req.SubTransactions) > 0 {
		if !isNew {
			oldSubRows, err := tx.Query(`
				SELECT transfer_transaction_id FROM sub_transactions
				WHERE transaction_id = ? AND transfer_transaction_id != ''
			`, txID)
			if err != nil {
				return nil, err
			}
			var oldSubCounterIDs []string
			for oldSubRows.Next() {
				var cid string
				if err := oldSubRows.Scan(&cid); err != nil {
					oldSubRows.Close()
					return nil, err
				}
				oldSubCounterIDs = append(oldSubCounterIDs, cid)
			}
			if err := oldSubRows.Err(); err != nil {
				oldSubRows.Close()
				return nil, err
			}
			oldSubRows.Close()
			for _, cid := range oldSubCounterIDs {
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
			subTransferTxID := ""
			subTransferCurrency := ""
			subFXRate := 1.0
			var subTransferAmt int64

			subAmtMilli := MinorToMilli(subNativeMinors[idx], srcDP)

			if subTransferAccID != "" {
				if subTransferAccID == req.AccountID {
					return nil, fmt.Errorf("split transfer cannot target the same account")
				}
				var tAccName, tCurrency string
				var tOnBudget bool
				if err := tx.QueryRow(`SELECT name, on_budget, currency_code FROM accounts WHERE id = ? AND budget_id = ?`, subTransferAccID, req.BudgetID).Scan(&tAccName, &tOnBudget, &tCurrency); err != nil {
					return nil, fmt.Errorf("split transfer target account not found: %w", err)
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

				subPayeeName = "Transfer : " + tAccName
				subPayeeID, err = ensurePayeeTx(tx, req.BudgetID, subPayeeName)
				if err != nil {
					return nil, err
				}
				counterPayeeID, err := ensurePayeeTx(tx, req.BudgetID, "Transfer : "+srcAccName)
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
				if _, err := tx.Exec(`
					INSERT INTO transactions (
						id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
						payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Uncleared', ?, ?, ?, ?, ?)
				`, subTransferTxID, req.BudgetID, subTransferAccID, req.Date, subCounterAmtMilli, subCounterAmtMinor, subTargetDP, subCounterBaseMinor, baseDP, counterPayeeID, counterCatID, subMemo, req.Flag, req.AccountID, stID, counterFXRate, subCounterFXToBase); err != nil {
					return nil, err
				}
			} else if subPayeeName != "" {
				subPayeeID, err = ensurePayeeTx(tx, req.BudgetID, subPayeeName)
				if err != nil {
					return nil, err
				}
			}

			if _, err := tx.Exec(`
				INSERT INTO sub_transactions (
					id, transaction_id, category_id, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
					memo, flag, payee_id, transfer_account_id, transfer_transaction_id, exchange_rate, transfer_amount
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, stID, txID, subCatID, subAmtMilli, subNativeMinors[idx], srcDP, subBaseMinors[idx], baseDP, st.Memo, st.Flag, subPayeeID, subTransferAccID, subTransferTxID, subFXRate, subTransferAmt); err != nil {
				return nil, err
			}
			savedSubs = append(savedSubs, SubTransaction{
				ID:                stID,
				TransactionID:     txID,
				CategoryID:        subCatID,
				Amount:            subAmtMilli,
				AmountMinor:       subNativeMinors[idx],
				DecimalPlaces:     srcDP,
				BaseAmountMinor:   subBaseMinors[idx],
				BaseDecimalPlaces: baseDP,
				Memo:              st.Memo,
				Flag:              st.Flag,
				PayeeID:           subPayeeID,
				PayeeName:         subPayeeName,
				TransferAccountID: subTransferAccID,
				TransferTxID:      subTransferTxID,
				TransferCurrency:  subTransferCurrency,
				ExchangeRate:      subFXRate,
				TransferAmount:    subTransferAmt,
			})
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
		ID:                txID,
		BudgetID:          req.BudgetID,
		AccountID:         req.AccountID,
		AccountName:       srcAccName,
		AccountCurrency:   srcCurrency,
		Date:              req.Date,
		Amount:            srcAmtMilli,
		AmountMinor:       srcAmtMinor,
		DecimalPlaces:     srcDP,
		BaseAmountMinor:   srcBaseMinor,
		BaseDecimalPlaces: baseDP,
		PayeeID:           payeeID,
		PayeeName:         payeeName,
		CategoryID:        req.CategoryID,
		Memo:              req.Memo,
		Cleared:           req.Cleared,
		Flag:              req.Flag,
		TransferAccountID: req.TransferAccountID,
		TransferTxID:      transferTxID,
		TransferCurrency:  targetCurrency,
		ExchangeRate:      exchangeRate,
		FXRate:            srcFXToBase,
		TransferAmount:    retTransferAmt,
		SubTransactions:   savedSubs,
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

	var amtMinor int64
	var dp int
	var accCur, baseCur string
	if err := tx.QueryRow(`
		SELECT t.amount_minor, t.decimal_places, COALESCE(a.currency_code, b.currency_code, 'USD'), COALESCE(b.currency_code, 'USD')
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		JOIN budgets b ON b.id = t.budget_id
		WHERE t.id = ?
	`, txID).Scan(&amtMinor, &dp, &accCur, &baseCur); err != nil {
		return fmt.Errorf("transaction not found: %w", err)
	}
	if strings.EqualFold(accCur, baseCur) && math.Abs(fxRate-1.0) > 1e-9 {
		return fmt.Errorf("same-currency transaction (%s) FX rate must remain 1.0", baseCur)
	}

	baseDP := CurrencyDecimalPlaces(baseCur)
	newBaseMinor := ConvertMinorWithRate(amtMinor, dp, fxRate, baseDP)
	if _, err := tx.Exec(`
		UPDATE transactions
		SET fx_rate = ?, base_amount_minor = ?, base_decimal_places = ?
		WHERE id = ?
	`, fxRate, newBaseMinor, baseDP, txID); err != nil {
		return err
	}
	clearTxFXAnchor(tx, tx, txID)

	sRows, err := tx.Query(`SELECT id, amount_minor FROM sub_transactions WHERE transaction_id = ? ORDER BY rowid ASC`, txID)
	if err != nil {
		return err
	}
	type subEntry struct {
		id       string
		amtMinor int64
	}
	var subs []subEntry
	for sRows.Next() {
		var s subEntry
		if err := sRows.Scan(&s.id, &s.amtMinor); err != nil {
			sRows.Close()
			return err
		}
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
		stmt, err := tx.Prepare(`UPDATE sub_transactions SET base_amount_minor = ?, base_decimal_places = ? WHERE id = ?`)
		if err != nil {
			return err
		}
		for i, s := range subs {
			if _, err := stmt.Exec(subBaseMinors[i], baseDP, s.id); err != nil {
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
		SET transfer_account_id = '', transfer_transaction_id = ''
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
		for mRows.Next() {
			var ym string
			if err := mRows.Scan(&ym); err == nil && len(ym) == 7 {
				availMonths = append(availMonths, ym)
			}
		}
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

	// Build category -> master category lookup map
	type mcRef struct {
		id   string
		name string
	}
	catToMC := make(map[string]mcRef)
	catRows, err := v.db.QueryContext(ctx, `
		SELECT c.id, mc.id, mc.name
		FROM categories c
		JOIN master_categories mc ON mc.id = c.master_category_id
		WHERE c.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for catRows.Next() {
		var cid, mcid, mcname string
		if err := catRows.Scan(&cid, &mcid, &mcname); err != nil {
			catRows.Close()
			return nil, err
		}
		catToMC[cid] = mcRef{id: mcid, name: mcname}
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
		SELECT st.transaction_id, st.category_id, st.base_amount_minor, st.payee_id, COALESCE(sp.name, ''), st.transfer_account_id
		FROM sub_transactions st
		JOIN transactions t ON t.id = st.transaction_id
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN payees sp ON sp.id = st.payee_id
		WHERE t.budget_id = ? AND a.on_budget = 1
		  AND substr(t.date, 1, 7) >= ? AND substr(t.date, 1, 7) <= ?
		ORDER BY st.rowid ASC
	`, budgetID, startMonth, endMonth)
	if err != nil {
		return nil, err
	}
	for stRows.Next() {
		var txID string
		var rs rawSub
		if err := stRows.Scan(&txID, &rs.catID, &rs.baseMinor, &rs.payeeID, &rs.payeeName, &rs.transferAccID); err != nil {
			stRows.Close()
			return nil, err
		}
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

	var onBudget, tracking int64
	trackingLedgerByAcc := make(map[string]int64)
	var priorOnBudget, priorTracking int64
	deltaOnBudget := make(map[string]int64, len(months))
	deltaTracking := make(map[string]int64, len(months))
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
			t.id, substr(t.date, 1, 7), t.category_id, t.amount_minor, t.decimal_places, t.base_amount_minor,
			t.transfer_account_id, t.payee_id, COALESCE(p.name, ''), a.on_budget, a.currency_code, t.account_id
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN payees p ON p.id = t.payee_id
		WHERE t.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for tRows.Next() {
		var txID, m, cid, transferAccID, payeeID, payeeName, accCur, txAccID string
		var amtMinor, baseMinor int64
		var dp int
		var onBud bool
		if err := tRows.Scan(&txID, &m, &cid, &amtMinor, &dp, &baseMinor, &transferAccID, &payeeID, &payeeName, &onBud, &accCur, &txAccID); err != nil {
			tRows.Close()
			return nil, err
		}
		if accCur == "" {
			accCur = currencyCode
		}
		// Net Worth / balance valuation uses live fx_rates; historical cash flows sum pure frozen integer base_amount_minor.
		liveRate := 1.0
		if !strings.EqualFold(accCur, currencyCode) {
			liveRate = rates[strings.ToUpper(accCur)]
			if ValidateFXRate(liveRate) != nil {
				liveRate = DefaultRateToBase(accCur, currencyCode)
			}
		}
		liveBaseMinor := ConvertMinorWithRate(amtMinor, dp, liveRate, baseDP)
		if !onBud {
			tracking += liveBaseMinor
			trackingLedgerByAcc[txAccID] += liveBaseMinor
			if len(m) != 7 || m < startMonth {
				priorTracking += liveBaseMinor
			} else if m <= endMonth {
				deltaTracking[m] += liveBaseMinor
			}
			continue
		}
		onBudget += liveBaseMinor
		if len(m) != 7 || m < startMonth {
			priorOnBudget += liveBaseMinor
		} else if m <= endMonth {
			deltaOnBudget[m] += liveBaseMinor
		}

		if m < startMonth || m > endMonth {
			continue
		}
		pt := trendMap[m]

		if subs := subsByTx[txID]; len(subs) > 0 {
			for _, s := range subs {
				sb := s.baseMinor
				// Attribute non-transfer outflow split lines to sub-payee (falling back to parent payee).
				if sb < 0 && s.transferAccID == "" {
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
				if pt != nil && s.catID != "" {
					if s.catID == CatImmediateIncome || s.catID == CatDeferredIncome {
						pt.Income += sb
					} else if sb < 0 {
						pt.Expense += -sb
					} else if sb > 0 {
						pt.Expense -= sb
					}
				}
				if mc, ok := catToMC[s.catID]; ok {
					addCatSpend(mc.id, mc.name, -sb)
				}
			}
			continue
		}

		// Non-split payee gross outflow (on-budget, non-transfer, negative amount)
		if baseMinor < 0 && transferAccID == "" && payeeID != "" && payeeName != "" {
			outflow := -baseMinor
			totalPayeeOutflow += outflow
			if existing, ok := payeeSpendMap[payeeID]; ok {
				existing.Amount += outflow
			} else {
				payeeSpendMap[payeeID] = &CategorySpendItem{ID: payeeID, Name: payeeName, Amount: outflow}
			}
		}

		// Non-split transaction
		if pt != nil && (cid != "" || transferAccID == "") && cid != CatSplit {
			if cid == CatImmediateIncome || cid == CatDeferredIncome {
				pt.Income += baseMinor
			} else if baseMinor < 0 {
				pt.Expense += -baseMinor
			} else if baseMinor > 0 {
				pt.Expense -= baseMinor
			}
		}

		if cid != "" {
			if mc, ok := catToMC[cid]; ok {
				addCatSpend(mc.id, mc.name, -baseMinor)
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

	// Real-time Net Worth: priced Holdings-Valued off-budget accounts count at market value in the headline
	// and in the latest NetWorthTrends point ONLY when the range reaches the current/latest month
	// (historical ranges like 2024-01..2024-12 stay on ledger history — no daily price history exists).
	var mvAdjustment int64
	if mvMap, mvErr := loadAccountMarketValues(v.db, budgetID, currencyCode, baseDP, rates); mvErr == nil && len(mvMap) > 0 {
		mvAdjustment = applyMarketValueAdjustment(mvMap, trackingLedgerByAcc)
		tracking += mvAdjustment
	}
	liveThresholdMonth := time.Now().Format("2006-01")
	if len(availMonths) > 0 && availMonths[0] > liveThresholdMonth {
		liveThresholdMonth = availMonths[0]
	}

	var totalIncome, totalExpense int64
	trends := make([]MonthlyTrendPoint, 0, len(months))
	netWorthTrends := make([]NetWorthPoint, 0, len(months))
	cumOnBudget := priorOnBudget
	cumTracking := priorTracking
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

		cumOnBudget += deltaOnBudget[m]
		cumTracking += deltaTracking[m]
		pointTracking := cumTracking
		if m == months[len(months)-1] && m >= liveThresholdMonth {
			pointTracking += mvAdjustment
		}
		netWorthTrends = append(netWorthTrends, NetWorthPoint{
			Month:    m,
			OnBudget: MinorToMilli(cumOnBudget, baseDP),
			Tracking: MinorToMilli(pointTracking, baseDP),
			NetWorth: MinorToMilli(cumOnBudget+pointTracking, baseDP),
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
