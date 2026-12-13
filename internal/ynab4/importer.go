package ynab4

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"huey/internal/vault"
)

// ImportBundle parses a classic .ynab4 directory bundle and merges it into the vault's
// single unified multi-currency budget inside one atomic SQLite transaction.
func ImportBundle(v *vault.Vault, bundlePath, customName string) (*vault.Budget, error) {
	if v == nil {
		return nil, vault.ErrVaultLocked
	}
	canon := canonicalPath(bundlePath)
	parsed, err := ParseBundle(canon)
	if err != nil {
		return nil, err
	}
	return ImportParsed(v, parsed, customName)
}

// ImportParsed merges an already-parsed YNAB4 budget into the vault's single unified
// multi-currency budget inside one atomic SQLite transaction.
//   - If no budget exists in the vault yet, creates the unified budget with Base Currency = parsed.CurrencyCode.
//   - Tags every imported account with parsed.CurrencyCode (e.g. CHF, SGD, USD).
//   - Merges master categories and subcategories by case-insensitive name to avoid duplicate envelopes.
//   - Converts imported monthly budgeted amounts from parsed.CurrencyCode into the unified Base Currency
//     via fx_rates and adds them into existing monthly_budgets rows on conflict.
//   - Records source_path in imported_ynab_sources so multi-currency imports all report AlreadyImported=true.
func ImportParsed(v *vault.Vault, parsed *ParsedBudget, customName string) (*vault.Budget, error) {
	if v == nil {
		return nil, vault.ErrVaultLocked
	}
	if parsed == nil {
		return nil, fmt.Errorf("parsed budget is nil")
	}

	bundleCurrency, err := vault.NormalizeCurrencyCode(parsed.CurrencyCode)
	if err != nil {
		bundleCurrency = "USD"
	}
	currencyLocale := parsed.CurrencyLocale
	if currencyLocale == "" {
		currencyLocale = "en_US"
	}
	dateLocale := parsed.DateLocale
	if dateLocale == "" {
		dateLocale = "en_US"
	}
	sourcePath := parsed.Path
	if sourcePath != "" {
		sourcePath = canonicalPath(sourcePath)
	}
	now := time.Now().UTC().Format(time.RFC3339)

	// Unique per-import prefix prevents PRIMARY KEY collisions across multiple merged YNAB4 bundles.
	importScope := uuid.NewString()[:8]

	// Safety auto-snapshot before importing a legacy budget bundle.
	_, _ = v.CreateBackupSnapshot("pre-import", true)

	var resultBudget vault.Budget

	err = v.WithTx(func(tx *sql.Tx) error {
		// 1. Find or create the single unified budget.
		var (
			budgetID     string
			budgetName   string
			baseCurrency string
			bCurLoc      string
			bDateLoc     string
			bSourceType  string
			bSourcePath  string
			bCreatedAt   string
		)
		rowErr := tx.QueryRow(`
			SELECT id, name, currency_code, currency_locale, date_locale, source_type, source_path, created_at
			FROM budgets ORDER BY created_at ASC LIMIT 1
		`).Scan(&budgetID, &budgetName, &baseCurrency, &bCurLoc, &bDateLoc, &bSourceType, &bSourcePath, &bCreatedAt)

		if rowErr == sql.ErrNoRows {
			budgetID = uuid.NewString()
			budgetName = strings.TrimSpace(customName)
			if budgetName == "" {
				budgetName = "Huey Budget"
			}
			baseCurrency = bundleCurrency
			bCurLoc = currencyLocale
			bDateLoc = dateLocale
			bSourceType = "ynab4"
			bSourcePath = sourcePath
			bCreatedAt = now

			if err := vault.SeedBaseFXRatesTx(tx, baseCurrency); err != nil {
				return fmt.Errorf("seed fx rates: %w", err)
			}
			if _, err := tx.Exec(`
				INSERT INTO budgets (id, name, currency_code, currency_locale, date_locale, source_type, source_path, created_at)
				VALUES (?, ?, ?, ?, ?, 'ynab4', ?, ?)
			`, budgetID, budgetName, baseCurrency, bCurLoc, bDateLoc, bSourcePath, bCreatedAt); err != nil {
				return fmt.Errorf("insert unified budget: %w", err)
			}
		} else if rowErr != nil {
			return fmt.Errorf("lookup unified budget: %w", rowErr)
		} else {
			if err := vault.EnsureFXRateTx(tx, bundleCurrency, baseCurrency); err != nil {
				return fmt.Errorf("ensure fx rate for %s: %w", bundleCurrency, err)
			}
		}

		rates, err := vault.LoadFXRatesMap(tx, baseCurrency)
		if err != nil {
			return fmt.Errorf("load fx rates: %w", err)
		}
		importFXToBase := 1.0
		if !strings.EqualFold(bundleCurrency, baseCurrency) {
			if r, ok := rates[bundleCurrency]; ok && vault.ValidateFXRate(r) == nil {
				importFXToBase = r
			} else {
				importFXToBase = vault.DefaultRateToBase(bundleCurrency, baseCurrency)
			}
		}

		// Record this YNAB4 bundle in imported_ynab_sources so all merged bundles show AlreadyImported=true.
		if sourcePath != "" {
			if _, err := tx.Exec(`
				INSERT OR REPLACE INTO imported_ynab_sources (source_path, budget_id, name, currency_code, imported_at)
				VALUES (?, ?, ?, ?, ?)
			`, sourcePath, budgetID, parsed.Name, bundleCurrency, now); err != nil {
				return fmt.Errorf("record imported ynab source: %w", err)
			}
		}

		mapScopedID := func(raw string) string {
			if raw == "" {
				return ""
			}
			return budgetID + ":" + importScope + ":" + raw
		}

		// 2. Accounts + Primary Cash Positions (tagged with the bundle's native currencyCode).
		cashClassID := vault.FindCashClassID(tx, budgetID)
		cashAssetID, err := vault.EnsureCashAssetTx(tx, budgetID, bundleCurrency, cashClassID)
		if err != nil {
			return fmt.Errorf("ensure cash asset %s: %w", bundleCurrency, err)
		}

		var maxAccSort int64
		_ = tx.QueryRow(`SELECT COALESCE(MAX(sortable_index), 0) FROM accounts WHERE budget_id = ?`, budgetID).Scan(&maxAccSort)

		accStmt, err := tx.Prepare(`
			INSERT INTO accounts (id, budget_id, name, account_type, hidden, sortable_index, note)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer accStmt.Close()

		posStmt, err := tx.Prepare(`
			INSERT INTO positions (id, budget_id, account_id, asset_id, on_budget, hidden, sortable_index, note)
			VALUES (?, ?, ?, ?, ?, ?, 0, '')
		`)
		if err != nil {
			return err
		}
		defer posStmt.Close()

		validAccounts := make(map[string]bool, len(parsed.Accounts))
		posIDByAcc := make(map[string]string, len(parsed.Accounts))
		for idx, a := range parsed.Accounts {
			accID := mapScopedID(a.EntityID)
			posID := accID + ":pos"
			validAccounts[a.EntityID] = true
			posIDByAcc[a.EntityID] = posID
			accName := a.Name
			if accName == "" {
				accName = "Account"
			}
			sortIdx := a.SortableIndex
			if maxAccSort > 0 {
				sortIdx = maxAccSort + int64(idx+1)*1000
			}
			if _, err := accStmt.Exec(accID, budgetID, accName, a.AccountType, a.Hidden, sortIdx, a.Note); err != nil {
				return fmt.Errorf("insert account %s: %w", a.EntityID, err)
			}
			onBInt, hidInt := 0, 0
			if a.OnBudget {
				onBInt = 1
			}
			if a.Hidden {
				hidInt = 1
			}
			if _, err := posStmt.Exec(posID, budgetID, accID, cashAssetID, onBInt, hidInt); err != nil {
				return fmt.Errorf("insert position %s: %w", a.EntityID, err)
			}
		}

		// 3. Master Categories (merge by case-insensitive name into unified budget).
		existingMCByName := make(map[string]string)
		mcRows, err := tx.Query(`SELECT id, name FROM master_categories WHERE budget_id = ?`, budgetID)
		if err != nil {
			return err
		}
		defer mcRows.Close()
		for mcRows.Next() {
			var id, nm string
			if err := mcRows.Scan(&id, &nm); err != nil {
				mcRows.Close()
				return err
			}
			existingMCByName[strings.ToLower(strings.TrimSpace(nm))] = id
		}
		if err := mcRows.Err(); err != nil {
			mcRows.Close()
			return err
		}
		mcRows.Close()

		mcStmt, err := tx.Prepare(`
			INSERT INTO master_categories (id, budget_id, name, hidden, sortable_index)
			VALUES (?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer mcStmt.Close()

		mcIDMap := make(map[string]string, len(parsed.MasterCategories))
		for _, mc := range parsed.MasterCategories {
			key := strings.ToLower(strings.TrimSpace(mc.Name))
			if existingID, ok := existingMCByName[key]; ok {
				mcIDMap[mc.EntityID] = existingID
				continue
			}
			newID := mapScopedID(mc.EntityID)
			if _, err := mcStmt.Exec(newID, budgetID, mc.Name, mc.Hidden, mc.SortableIndex); err != nil {
				return fmt.Errorf("insert master category %s: %w", mc.EntityID, err)
			}
			existingMCByName[key] = newID
			mcIDMap[mc.EntityID] = newID
		}

		// 4. Subcategories (merge by masterCategoryID + case-insensitive name; preserve PreYNABDebt IDs distinctly).
		existingCatByKey := make(map[string]string)
		catRows, err := tx.Query(`SELECT id, master_category_id, name FROM categories WHERE budget_id = ?`, budgetID)
		if err != nil {
			return err
		}
		defer catRows.Close()
		for catRows.Next() {
			var id, mcid, nm string
			if err := catRows.Scan(&id, &mcid, &nm); err != nil {
				catRows.Close()
				return err
			}
			existingCatByKey[mcid+"|"+strings.ToLower(strings.TrimSpace(nm))] = id
		}
		if err := catRows.Err(); err != nil {
			catRows.Close()
			return err
		}
		catRows.Close()

		catStmt, err := tx.Prepare(`
			INSERT INTO categories (id, budget_id, master_category_id, name, hidden, sortable_index, note)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer catStmt.Close()

		catIDMap := make(map[string]string, len(parsed.Categories))
		type pendingCatMerge struct {
			tempID   string
			targetID string
		}
		var pendingMerges []pendingCatMerge
		for _, c := range parsed.Categories {
			mappedMCID, ok := mcIDMap[c.MasterCategoryID]
			if !ok {
				continue
			}
			catName := c.Name
			if catName == "" {
				catName = "Category"
			}
			isPreDebt := strings.Contains(c.EntityID, PreYNABDebtCatPrefix)
			mergeKey := mappedMCID + "|" + strings.ToLower(strings.TrimSpace(catName))
			newCatID := mapScopedID(c.EntityID)
			if !isPreDebt {
				if existingID, exists := existingCatByKey[mergeKey]; exists {
					// Insert under a scoped temp ID first, import its transactions & monthly_budgets,
					// then call MergeCategoriesTx at the end of the import tx so historical overspending
					// cliffs between the two currencies are reconciled with zero TBB drift.
					if _, err := catStmt.Exec(newCatID, budgetID, mappedMCID, catName, c.Hidden, c.SortableIndex, c.Note); err != nil {
						return fmt.Errorf("insert merge-staged category %s: %w", c.EntityID, err)
					}
					catIDMap[c.EntityID] = newCatID
					pendingMerges = append(pendingMerges, pendingCatMerge{tempID: newCatID, targetID: existingID})
					continue
				}
			}
			if _, err := catStmt.Exec(newCatID, budgetID, mappedMCID, catName, c.Hidden, c.SortableIndex, c.Note); err != nil {
				return fmt.Errorf("insert category %s: %w", c.EntityID, err)
			}
			if !isPreDebt {
				existingCatByKey[mergeKey] = newCatID
			}
			catIDMap[c.EntityID] = newCatID
		}

		mapCategoryID := func(raw string) string {
			switch raw {
			case "", vault.CatImmediateIncome, vault.CatDeferredIncome, vault.CatSplit:
				return raw
			default:
				if mapped, ok := catIDMap[raw]; ok {
					return mapped
				}
				return mapScopedID(raw)
			}
		}

		// 5. Payees
		payeeStmt, err := tx.Prepare(`
			INSERT INTO payees (id, budget_id, name, target_account_id, target_position_id, auto_fill_category_id)
			VALUES (?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer payeeStmt.Close()

		for _, p := range parsed.Payees {
			targetAcc := ""
			targetPos := ""
			if p.TargetAccountID != "" && validAccounts[p.TargetAccountID] {
				targetAcc = mapScopedID(p.TargetAccountID)
				targetPos = posIDByAcc[p.TargetAccountID]
			}
			if _, err := payeeStmt.Exec(mapScopedID(p.EntityID), budgetID, p.Name, targetAcc, targetPos, mapCategoryID(p.AutoFillCategoryID)); err != nil {
				return fmt.Errorf("insert payee %s: %w", p.EntityID, err)
			}
		}

		// 6. Monthly Budgets (convert bundleCurrency -> baseCurrency in exact integer minor units).
		// For foreign-currency bundles (importFXToBase != 1.0 or nativeDP != baseDP), reconcile each
		// category's monthly budgeted figure against its exact converted integer activity so categories
		// balanced to 0.00 in YNAB4 remain exact 0.00 in Base Currency with zero phantom overspending cascades.
		nativeDP := vault.CurrencyDecimalPlaces(bundleCurrency)
		baseDP := vault.CurrencyDecimalPlaces(baseCurrency)

		vault.ClearFXBudgetAnchorsTx(tx, budgetID)
		type mbKey struct{ month, catID string }
		existingMB := make(map[mbKey]struct {
			minor    int64
			handling string
		})
		if exRows, err := tx.Query(`SELECT month, category_id, budgeted_int, budgeted_scale, overspending_handling FROM monthly_budgets WHERE budget_id = ?`, budgetID); err == nil {
			defer exRows.Close()
			for exRows.Next() {
				var m, cid, bInt, h string
				var bScale int
				if exRows.Scan(&m, &cid, &bInt, &bScale, &h) == nil {
					existingMB[mbKey{m, cid}] = struct {
						minor    int64
						handling string
					}{minor: vault.MustDecimalFromDB(bInt, bScale).Int64AtScale(baseDP), handling: h}
				}
			}
			_ = exRows.Err()
			_ = exRows.Close()
		}
		mbStmt, err := tx.Prepare(`
			INSERT INTO monthly_budgets (budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(budget_id, month, category_id) DO UPDATE SET
				budgeted_int = excluded.budgeted_int,
				budgeted_scale = excluded.budgeted_scale,
				overspending_handling = excluded.overspending_handling
		`)
		if err != nil {
			return err
		}
		defer mbStmt.Close()

		upsertMB := func(month, catID string, addMinor int64, handling string) error {
			k := mbKey{month, catID}
			cur := existingMB[k]
			cur.minor += addMinor
			if handling == "Confined" {
				cur.handling = "Confined"
			}
			existingMB[k] = cur
			_, err := mbStmt.Exec(budgetID, month, catID, vault.DecimalFromInt64(cur.minor, baseDP).IntString(), baseDP, cur.handling)
			return err
		}

		if math.Abs(importFXToBase-1.0) <= 1e-9 && nativeDP == baseDP {
			for _, mb := range parsed.MonthlyBudgets {
				if len(mb.Month) != 7 {
					continue
				}
				budMinor := vault.MilliToMinor(mb.Budgeted, baseDP)
				if err := upsertMB(mb.Month, mapCategoryID(mb.CategoryID), budMinor, mb.OverspendingHandling); err != nil {
					return fmt.Errorf("insert monthly budget %s/%s: %w", mb.Month, mb.CategoryID, err)
				}
			}
		} else {
			reconciled := reconcileForeignMonthlyBudgets(parsed, validAccounts, nativeDP, importFXToBase, baseDP)
			for _, mb := range reconciled {
				if len(mb.Month) != 7 {
					continue
				}
				if err := upsertMB(mb.Month, mapCategoryID(mb.CategoryID), mb.Budgeted, mb.OverspendingHandling); err != nil {
					return fmt.Errorf("insert monthly budget %s/%s: %w", mb.Month, mb.CategoryID, err)
				}
			}
		}

		// 7. Transactions & SubTransactions (exact TEXT+scale storage).
		importFXDec, _ := vault.DecimalFromFloat64Trimmed(importFXToBase, vault.DefaultRateScale)
		if importFXDec.Sign() <= 0 {
			importFXDec = vault.DecimalFromInt64(1, 0)
		}
		txStmt, err := tx.Prepare(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date, amount_int, amount_scale,
				quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '1', 0, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer txStmt.Close()

		subStmt, err := tx.Prepare(`
			INSERT INTO sub_transactions (
				id, transaction_id, category_id, amount_int, amount_scale, base_amount_int, base_amount_scale, memo
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer subStmt.Close()

		for _, t := range parsed.Transactions {
			if !validAccounts[t.AccountID] {
				continue
			}
			txID := mapScopedID(t.EntityID)
			targetAcc := ""
			targetPos := ""
			transferTx := ""
			if t.TargetAccountID != "" && validAccounts[t.TargetAccountID] {
				targetAcc = mapScopedID(t.TargetAccountID)
				targetPos = posIDByAcc[t.TargetAccountID]
				transferTx = mapScopedID(t.TransferTransactionID)
			}
			amtMinor := vault.MilliToMinor(t.Amount, nativeDP)
			baseMinor := vault.ConvertMinorWithRate(amtMinor, nativeDP, importFXToBase, baseDP)
			amtStr := vault.DecimalFromInt64(amtMinor, nativeDP).IntString()
			baseStr := vault.DecimalFromInt64(baseMinor, baseDP).IntString()
			if _, err := txStmt.Exec(
				txID, budgetID, mapScopedID(t.AccountID), posIDByAcc[t.AccountID], t.Date,
				amtStr, nativeDP, amtStr, nativeDP, baseStr, baseDP,
				mapScopedID(t.PayeeID), mapCategoryID(t.CategoryID),
				t.Memo, t.Cleared, t.Flag, targetAcc, targetPos, transferTx,
				importFXDec.IntString(), importFXDec.ScaleInt(),
			); err != nil {
				return fmt.Errorf("insert transaction %s: %w", t.EntityID, err)
			}
			if len(t.SubTransactions) > 0 {
				rawSubMillis := make([]int64, len(t.SubTransactions))
				for i, st := range t.SubTransactions {
					rawSubMillis[i] = st.Amount
				}
				subMinors := vault.ConvertSplitMilliToMinor(amtMinor, rawSubMillis, nativeDP)
				subBaseMinors := vault.ConvertSplitMinorWithRate(amtMinor, subMinors, nativeDP, importFXToBase, baseDP)
				for i, st := range t.SubTransactions {
					if _, err := subStmt.Exec(
						mapScopedID(st.EntityID), txID, mapCategoryID(st.CategoryID),
						vault.DecimalFromInt64(subMinors[i], nativeDP).IntString(), nativeDP,
						vault.DecimalFromInt64(subBaseMinors[i], baseDP).IntString(), baseDP, st.Memo,
					); err != nil {
						return fmt.Errorf("insert sub-transaction %s: %w", st.EntityID, err)
					}
				}
			}
		}

		// 8. Scheduled Transactions
		schedStmt, err := tx.Prepare(`
			INSERT INTO scheduled_transactions (id, budget_id, account_id, position_id, date, frequency, amount_int, amount_scale, payee_id, category_id, memo)
			VALUES (?, ?, ?, ?, ?, ?, ?, 3, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer schedStmt.Close()

		for _, st := range parsed.ScheduledTransactions {
			if !validAccounts[st.AccountID] {
				continue
			}
			if _, err := schedStmt.Exec(
				mapScopedID(st.EntityID), budgetID, mapScopedID(st.AccountID), posIDByAcc[st.AccountID],
				st.Date, st.Frequency, vault.DecimalFromInt64(st.Amount, 3).IntString(),
				mapScopedID(st.PayeeID), mapCategoryID(st.CategoryID), st.Memo,
			); err != nil {
				return fmt.Errorf("insert scheduled transaction %s: %w", st.EntityID, err)
			}
		}

		// 9. Reconcile any name-colliding categories via overspending-preserving MergeCategoriesTx.
		for _, pm := range pendingMerges {
			if err := vault.MergeCategoriesTx(tx, budgetID, pm.tempID, pm.targetID); err != nil {
				return fmt.Errorf("merge colliding category %s -> %s: %w", pm.tempID, pm.targetID, err)
			}
		}

		// Compute updated summary for the unified budget
		var latestMonth string
		var txCount, accCount int
		_ = tx.QueryRow(`SELECT COALESCE(MAX(substr(date, 1, 7)), '') FROM transactions WHERE budget_id = ? AND length(date) >= 7`, budgetID).Scan(&latestMonth)
		if latestMonth == "" {
			latestMonth = time.Now().Format("2006-01")
		}
		_ = tx.QueryRow(`SELECT COUNT(*) FROM transactions WHERE budget_id = ?`, budgetID).Scan(&txCount)
		_ = tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE budget_id = ?`, budgetID).Scan(&accCount)

		resultBudget = vault.Budget{
			ID:               budgetID,
			Name:             budgetName,
			CurrencyCode:     baseCurrency,
			CurrencyLocale:   bCurLoc,
			DateLocale:       bDateLoc,
			SourceType:       bSourceType,
			SourcePath:       bSourcePath,
			CreatedAt:        bCreatedAt,
			LatestMonth:      latestMonth,
			TransactionCount: txCount,
			AccountCount:     accCount,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &resultBudget, nil
}

// reconcileForeignMonthlyBudgets converts a foreign-currency YNAB4 bundle's monthly budgets into exact
// integer Base Currency minor units (baseDP) while eliminating per-transaction 1-minor-unit rounding drift
// between activity and budgeted amounts. Every category's ending Available balance in Base Currency matches
// ConvertMinorWithRate(nativeAvailableMinor, nativeDP, rate, baseDP) to the exact minor unit, preventing
// balanced 0.00 YNAB4 categories from becoming -0.01 overspent.
// Returned MonthlyCategoryBudget.Budgeted values are in exact integer Base Currency minor units.
func reconcileForeignMonthlyBudgets(parsed *ParsedBudget, validAccounts map[string]bool, nativeDP int, fxRate float64, baseDP int) []MonthlyCategoryBudget {
	onBudgetAcc := make(map[string]bool, len(parsed.Accounts))
	for _, a := range parsed.Accounts {
		if validAccounts[a.EntityID] && a.OnBudget {
			onBudgetAcc[a.EntityID] = true
		}
	}

	actNat := make(map[string]map[string]int64)
	actBase := make(map[string]map[string]int64)
	monthSet := make(map[string]struct{})
	catSet := make(map[string]struct{})

	addAct := func(m, cid string, natMinor, baseMinor int64) {
		if len(m) != 7 || cid == "" || cid == CatImmediateIncome || cid == CatDeferredIncome || cid == CatSplit {
			return
		}
		monthSet[m] = struct{}{}
		catSet[cid] = struct{}{}
		if actNat[m] == nil {
			actNat[m] = make(map[string]int64)
			actBase[m] = make(map[string]int64)
		}
		actNat[m][cid] += natMinor
		actBase[m][cid] += baseMinor
	}

	for _, t := range parsed.Transactions {
		if !onBudgetAcc[t.AccountID] || len(t.Date) < 7 {
			continue
		}
		m := t.Date[:7]
		amtMinor := vault.MilliToMinor(t.Amount, nativeDP)
		if len(t.SubTransactions) > 0 {
			rawMillis := make([]int64, len(t.SubTransactions))
			for i, st := range t.SubTransactions {
				rawMillis[i] = st.Amount
			}
			subMinors := vault.ConvertSplitMilliToMinor(amtMinor, rawMillis, nativeDP)
			subBases := vault.ConvertSplitMinorWithRate(amtMinor, subMinors, nativeDP, fxRate, baseDP)
			for i, st := range t.SubTransactions {
				addAct(m, st.CategoryID, subMinors[i], subBases[i])
			}
		} else {
			addAct(m, t.CategoryID, amtMinor, vault.ConvertMinorWithRate(amtMinor, nativeDP, fxRate, baseDP))
		}
	}

	type mbNatEntry struct {
		budMinor int64
		handling string
	}
	mbNat := make(map[string]map[string]mbNatEntry)
	for _, mb := range parsed.MonthlyBudgets {
		if len(mb.Month) != 7 || mb.CategoryID == "" {
			continue
		}
		monthSet[mb.Month] = struct{}{}
		catSet[mb.CategoryID] = struct{}{}
		if mbNat[mb.Month] == nil {
			mbNat[mb.Month] = make(map[string]mbNatEntry)
		}
		mbNat[mb.Month][mb.CategoryID] = mbNatEntry{
			budMinor: vault.MilliToMinor(mb.Budgeted, nativeDP),
			handling: mb.OverspendingHandling,
		}
	}

	if len(monthSet) == 0 || len(catSet) == 0 {
		return nil
	}
	months := make([]string, 0, len(monthSet))
	for m := range monthSet {
		months = append(months, m)
	}
	sort.Strings(months)
	walk := expandMonthRangeYM(months[0], months[len(months)-1])

	cats := make([]string, 0, len(catSet))
	for c := range catSet {
		cats = append(cats, c)
	}
	sort.Strings(cats)

	carryNat := make(map[string]int64, len(cats))
	carryBase := make(map[string]int64, len(cats))
	out := make([]MonthlyCategoryBudget, 0, len(parsed.MonthlyBudgets))

	for _, m := range walk {
		mActNat := actNat[m]
		mActBase := actBase[m]
		mBudNat := mbNat[m]

		for _, cid := range cats {
			var bn, an, ab int64
			var h string
			if mBudNat != nil {
				bn = mBudNat[cid].budMinor
				h = mBudNat[cid].handling
			}
			if mActNat != nil {
				an = mActNat[cid]
				ab = mActBase[cid]
			}
			isPreDebt := strings.Contains(cid, PreYNABDebtCatPrefix)

			availNat := carryNat[cid] + bn + an
			if availNat < 0 && h != "Confined" && !isPreDebt {
				carryNat[cid] = 0
			} else {
				carryNat[cid] = availNat
			}

			var bb int64
			if bn != 0 || an != 0 {
				wantAvailBase := vault.ConvertMinorWithRate(availNat, nativeDP, fxRate, baseDP)
				bb = wantAvailBase - carryBase[cid] - ab
			}
			availBase := carryBase[cid] + bb + ab
			if availBase < 0 && h != "Confined" && !isPreDebt {
				carryBase[cid] = 0
			} else {
				carryBase[cid] = availBase
			}

			if bb != 0 || h != "" {
				out = append(out, MonthlyCategoryBudget{
					Month:                m,
					CategoryID:           cid,
					Budgeted:             bb,
					OverspendingHandling: h,
				})
			}
		}
	}
	return out
}

func expandMonthRangeYM(startYM, endYM string) []string {
	st, err1 := time.Parse("2006-01", startYM)
	en, err2 := time.Parse("2006-01", endYM)
	if err1 != nil || err2 != nil || st.After(en) {
		return []string{endYM}
	}
	var res []string
	for cur := st; !cur.After(en); cur = cur.AddDate(0, 1, 0) {
		res = append(res, cur.Format("2006-01"))
	}
	return res
}
