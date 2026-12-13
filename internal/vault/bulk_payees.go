package vault

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
)

func isReservedTransferPayeeName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "transfer :")
}

func isTransferPayee(name, targetAccountID string) bool {
	return strings.TrimSpace(targetAccountID) != "" || isReservedTransferPayeeName(name)
}

// NormalizeFlagColor validates and normalizes a transaction/sub-transaction flag color.
// Valid values: "", "Red", "Orange", "Yellow", "Green", "Blue", "Purple" (case-insensitive).
func NormalizeFlagColor(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "red":
		return "Red", nil
	case "orange":
		return "Orange", nil
	case "yellow":
		return "Yellow", nil
	case "green":
		return "Green", nil
	case "blue":
		return "Blue", nil
	case "purple":
		return "Purple", nil
	default:
		return "", fmt.Errorf("invalid flag color %q (expected Red, Orange, Yellow, Green, Blue, Purple, or empty)", raw)
	}
}

// SetTransactionFlag sets or clears the color flag on a single transaction.
func (v *Vault) SetTransactionFlag(budgetID, txID, flag string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	txID = strings.TrimSpace(txID)
	if budgetID == "" || txID == "" {
		return fmt.Errorf("budgetId and txId are required")
	}
	normFlag, err := NormalizeFlagColor(flag)
	if err != nil {
		return err
	}
	res, err := v.db.Exec(`UPDATE transactions SET flag = ? WHERE id = ? AND budget_id = ?`, normFlag, txID, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("transaction %q not found", txID)
	}
	return nil
}

// SetSubTransactionFlag sets or clears the independent color flag on a single split sub-transaction.
func (v *Vault) SetSubTransactionFlag(budgetID, subTxID, flag string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	subTxID = strings.TrimSpace(subTxID)
	if budgetID == "" || subTxID == "" {
		return fmt.Errorf("budgetId and subTxId are required")
	}
	normFlag, err := NormalizeFlagColor(flag)
	if err != nil {
		return err
	}
	res, err := v.db.Exec(`
		UPDATE sub_transactions SET flag = ?
		WHERE id = ? AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, normFlag, subTxID, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sub-transaction %q not found", subTxID)
	}
	return nil
}

// BulkUpdateTransactions atomically applies optional field updates to multiple transactions.
// Transfer rows skip category and payee updates so transfer links remain intact; split rows skip category updates.
func (v *Vault) BulkUpdateTransactions(budgetID string, txIDs []string, patch BulkTransactionPatch) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return 0, fmt.Errorf("budgetId is required")
	}

	// Deduplicate txIDs preserving order.
	seen := make(map[string]struct{}, len(txIDs))
	ids := make([]string, 0, len(txIDs))
	for _, raw := range txIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	if patch.Cleared == nil && patch.CategoryID == nil && patch.PayeeName == nil && patch.Memo == nil && patch.AccountID == nil && patch.Flag == nil {
		return 0, nil
	}

	var flagVal string
	if patch.Flag != nil {
		var err error
		flagVal, err = NormalizeFlagColor(*patch.Flag)
		if err != nil {
			return 0, err
		}
	}

	var clearedVal string
	if patch.Cleared != nil {
		c := strings.TrimSpace(*patch.Cleared)
		switch strings.ToLower(c) {
		case "cleared":
			clearedVal = "Cleared"
		case "uncleared":
			clearedVal = "Uncleared"
		case "reconciled":
			clearedVal = "Reconciled"
		default:
			return 0, fmt.Errorf("invalid cleared status %q", *patch.Cleared)
		}
	}

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var catIDVal string
	if patch.CategoryID != nil {
		catIDVal = strings.TrimSpace(*patch.CategoryID)
		if catIDVal != "" && catIDVal != CatImmediateIncome && catIDVal != CatDeferredIncome {
			var exists int
			if err := tx.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, catIDVal, budgetID).Scan(&exists); err != nil {
				return 0, fmt.Errorf("category %q not found in budget", catIDVal)
			}
		}
	}

	var resolvedPayeeID string
	if patch.PayeeName != nil {
		trimmed := strings.TrimSpace(*patch.PayeeName)
		if isReservedTransferPayeeName(trimmed) {
			return 0, fmt.Errorf("cannot set payee into the reserved Transfer namespace")
		}
		if trimmed != "" {
			pid, err := ensurePayeeTx(tx, budgetID, trimmed)
			if err != nil {
				return 0, err
			}
			resolvedPayeeID = pid
		}
	}

	var targetAccID, targetPosID, targetAccName, targetAccCurrency string
	var targetOnBudgetInt, targetDP, baseDP int
	var targetFX float64
	var targetTransferPayeeID string
	if patch.AccountID != nil {
		targetAccID = strings.TrimSpace(*patch.AccountID)
		if targetAccID == "" {
			return 0, fmt.Errorf("accountId cannot be empty")
		}
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, targetAccID, budgetID).
			Scan(&targetAccName); err != nil {
			return 0, fmt.Errorf("account %q not found in budget", targetAccID)
		}
		pID, _, _, _, qCur, _, ob, perr := resolveAccountPrimaryPositionTx(tx, budgetID, targetAccID)
		if perr != nil {
			return 0, fmt.Errorf("position not found for account %q: %w", targetAccID, perr)
		}
		targetPosID = pID
		targetAccCurrency = qCur
		if ob {
			targetOnBudgetInt = 1
		}
		var baseCurrency string
		if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
			return 0, fmt.Errorf("budget %q not found", budgetID)
		}
		if targetAccCurrency == "" {
			targetAccCurrency = baseCurrency
		}
		fxRates, err := LoadFXRatesMap(tx, baseCurrency)
		if err != nil {
			return 0, err
		}
		targetDP = CurrencyDecimalPlaces(targetAccCurrency)
		baseDP = CurrencyDecimalPlaces(baseCurrency)
		targetFX = 1.0
		if !strings.EqualFold(targetAccCurrency, baseCurrency) {
			if r, ok := fxRates[strings.ToUpper(targetAccCurrency)]; ok && r > 0 {
				targetFX = r
			}
		}
	}

	updated := 0
	for _, txID := range ids {
		var curAccID, transferAccID, transferTxID, curCatID, curAssetKind, curAmtInt string
		var curDP int
		err := tx.QueryRow(`
			SELECT t.account_id, t.transfer_account_id, t.transfer_transaction_id, t.category_id,
			       t.amount_int, t.amount_scale, COALESCE(ast.kind, 'cash')
			FROM transactions t
			LEFT JOIN positions p ON p.id = t.position_id
			LEFT JOIN assets ast ON ast.id = p.asset_id
			WHERE t.id = ? AND t.budget_id = ?
		`, txID, budgetID).Scan(&curAccID, &transferAccID, &transferTxID, &curCatID, &curAmtInt, &curDP, &curAssetKind)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return 0, err
		}
		curAmtMinor := MustDecimalFromDB(curAmtInt, curDP).Int64AtScale(curDP)

		isTransfer := transferAccID != ""
		isSplit := curCatID == CatSplit
		movingAccount := patch.AccountID != nil && curAccID != targetAccID
		if movingAccount && curAssetKind == AssetKindSecurity {
			return 0, fmt.Errorf("cannot bulk-move security transactions between accounts; edit or transfer positions individually")
		}
		if movingAccount && transferAccID == targetAccID {
			// Skip self-transfer: cannot move a transfer leg into its own counter-leg's account.
			movingAccount = false
		}

		var setCols []string
		var args []any
		if patch.Cleared != nil {
			setCols = append(setCols, "cleared = ?")
			args = append(args, clearedVal)
		}
		if patch.Memo != nil {
			setCols = append(setCols, "memo = ?")
			args = append(args, *patch.Memo)
		}
		if patch.Flag != nil {
			setCols = append(setCols, "flag = ?")
			args = append(args, flagVal)
		}
		if movingAccount {
			newAmtMinor := curAmtMinor
			if curDP != targetDP {
				newAmtMinor = ConvertMinorWithRate(curAmtMinor, curDP, 1.0, targetDP)
			}
			newBaseMinor := ConvertMinorWithRate(newAmtMinor, targetDP, targetFX, baseDP)
			tFXInt, tFXScale := rateToDB(targetFX)
			amtStr := DecimalFromInt64(newAmtMinor, targetDP).IntString()
			baseStr := DecimalFromInt64(newBaseMinor, baseDP).IntString()
			setCols = append(setCols,
				"account_id = ?", "position_id = ?", "amount_int = ?", "amount_scale = ?",
				"quantity_int = ?", "quantity_scale = ?", "base_amount_int = ?", "base_amount_scale = ?",
				"fx_rate_int = ?", "fx_rate_scale = ?", "matched_tx_id = ''",
			)
			args = append(args, targetAccID, targetPosID, amtStr, targetDP, amtStr, targetDP, baseStr, baseDP, tFXInt, tFXScale)
			if targetOnBudgetInt == 0 && !isSplit {
				setCols = append(setCols, "category_id = ''")
			}
		}
		if patch.CategoryID != nil && !isTransfer && !isSplit && (!movingAccount || targetOnBudgetInt != 0) {
			setCols = append(setCols, "category_id = ?")
			args = append(args, catIDVal)
		}
		if patch.PayeeName != nil && !isTransfer {
			setCols = append(setCols, "payee_id = ?")
			args = append(args, resolvedPayeeID)
		}
		if len(setCols) == 0 {
			continue
		}
		args = append(args, txID, budgetID)
		if _, err := tx.Exec(`UPDATE transactions SET `+strings.Join(setCols, ", ")+` WHERE id = ? AND budget_id = ?`, args...); err != nil { //nolint:gosec // parameterized placeholders only
			return 0, err
		}

		if movingAccount {
			// Clear any other pending import match pointing at txID (old account).
			if _, err := tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, txID); err != nil {
				return 0, err
			}
			// Recompute split sub_transactions for target account currency and clear categories if off-budget.
			if isSplit {
				type subRow struct {
					id       string
					amtMinor int64
					dp       int
				}
				sRows, err := tx.Query(`SELECT id, amount_int, amount_scale FROM sub_transactions WHERE transaction_id = ? ORDER BY id ASC`, txID)
				if err != nil {
					return 0, err
				}
				defer sRows.Close()
				var subs []subRow
				for sRows.Next() {
					var sr subRow
					var amInt string
					if err := sRows.Scan(&sr.id, &amInt, &sr.dp); err != nil {
						sRows.Close()
						return 0, err
					}
					sr.amtMinor = MustDecimalFromDB(amInt, sr.dp).Int64AtScale(sr.dp)
					subs = append(subs, sr)
				}
				if err := sRows.Err(); err != nil {
					sRows.Close()
					return 0, err
				}
				sRows.Close()
				if len(subs) > 0 {
					newParentMinor := curAmtMinor
					if curDP != targetDP {
						newParentMinor = ConvertMinorWithRate(curAmtMinor, curDP, 1.0, targetDP)
					}
					subNativeMinors := make([]int64, len(subs))
					for i, sr := range subs {
						if sr.dp != targetDP {
							subNativeMinors[i] = ConvertMinorWithRate(sr.amtMinor, sr.dp, 1.0, targetDP)
						} else {
							subNativeMinors[i] = sr.amtMinor
						}
					}
					subBaseMinors := ConvertSplitMinorWithRate(newParentMinor, subNativeMinors, targetDP, targetFX, baseDP)
					for i, sr := range subs {
						sAmtStr := DecimalFromInt64(subNativeMinors[i], targetDP).IntString()
						sBaseStr := DecimalFromInt64(subBaseMinors[i], baseDP).IntString()
						if targetOnBudgetInt == 0 {
							if _, err := tx.Exec(`
								UPDATE sub_transactions
								SET category_id = '', amount_int = ?, amount_scale = ?, base_amount_int = ?, base_amount_scale = ?
								WHERE id = ?
							`, sAmtStr, targetDP, sBaseStr, baseDP, sr.id); err != nil {
								return 0, err
							}
						} else {
							if _, err := tx.Exec(`
								UPDATE sub_transactions
								SET amount_int = ?, amount_scale = ?, base_amount_int = ?, base_amount_scale = ?
								WHERE id = ?
							`, sAmtStr, targetDP, sBaseStr, baseDP, sr.id); err != nil {
								return 0, err
							}
						}
					}
				}
			}
			// Update linked transfer counter-leg's transfer_account_id & "Transfer : <TargetName>" payee.
			if transferTxID != "" {
				if targetTransferPayeeID == "" {
					pid, err := ensurePayeeTx(tx, budgetID, "Transfer : "+targetAccName)
					if err != nil {
						return 0, err
					}
					targetTransferPayeeID = pid
				}
				// If moving onto an On-Budget account turns an Off<->On transfer into an On<->On
				// same-scope transfer, clear category_id on both legs so On-Budget accounting
				// (ToBeBudgeted + TotalAvailable == OnBudgetCash) stays invariant.
				clearSameScopeCat := false
				if targetOnBudgetInt != 0 && transferAccID != "" {
					if _, _, _, _, _, _, counterOB, perr := resolveAccountPrimaryPositionTx(tx, budgetID, transferAccID); perr == nil && counterOB {
						clearSameScopeCat = true
					}
				}
				if clearSameScopeCat {
					if !isSplit {
						if _, err := tx.Exec(`UPDATE transactions SET category_id = '' WHERE id = ? AND budget_id = ?`, txID, budgetID); err != nil {
							return 0, err
						}
					}
					if _, err := tx.Exec(`
						UPDATE transactions SET transfer_account_id = ?, transfer_position_id = ?, payee_id = ?, category_id = ''
						WHERE id = ? AND budget_id = ?
					`, targetAccID, targetPosID, targetTransferPayeeID, transferTxID, budgetID); err != nil {
						return 0, err
					}
					if _, err := tx.Exec(`
						UPDATE sub_transactions SET transfer_account_id = ?, transfer_position_id = ?, payee_id = ?, category_id = ''
						WHERE (transfer_transaction_id = ? OR id = ?)
						  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
					`, targetAccID, targetPosID, targetTransferPayeeID, txID, transferTxID, budgetID); err != nil {
						return 0, err
					}
				} else {
					if _, err := tx.Exec(`
						UPDATE transactions SET transfer_account_id = ?, transfer_position_id = ?, payee_id = ?
						WHERE id = ? AND budget_id = ?
					`, targetAccID, targetPosID, targetTransferPayeeID, transferTxID, budgetID); err != nil {
						return 0, err
					}
					if _, err := tx.Exec(`
						UPDATE sub_transactions SET transfer_account_id = ?, transfer_position_id = ?, payee_id = ?
						WHERE (transfer_transaction_id = ? OR id = ?)
						  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
					`, targetAccID, targetPosID, targetTransferPayeeID, txID, transferTxID, budgetID); err != nil {
						return 0, err
					}
				}
			}
		}
		updated++
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

// BulkDeleteTransactions atomically deletes multiple transactions, their sub_transactions,
// and any linked transfer peers (top-level or split-level).
func (v *Vault) BulkDeleteTransactions(budgetID string, txIDs []string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return 0, fmt.Errorf("budgetId is required")
	}

	seen := make(map[string]struct{}, len(txIDs))
	ids := make([]string, 0, len(txIDs))
	for _, raw := range txIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return 0, nil
	}

	_, _ = v.createBackupSnapshotLocked("pre-bulk-delete", true)

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	deleted := 0
	for _, txID := range ids {
		var linkedID string
		err := tx.QueryRow(`SELECT transfer_transaction_id FROM transactions WHERE id = ? AND budget_id = ?`, txID, budgetID).Scan(&linkedID)
		if errors.Is(err, sql.ErrNoRows) {
			// Already deleted (e.g. as a linked transfer peer of an earlier ID in this batch).
			continue
		}
		if err != nil {
			return 0, err
		}

		subRows, err := tx.Query(`
			SELECT transfer_transaction_id FROM sub_transactions
			WHERE transaction_id = ? AND transfer_transaction_id != ''
		`, txID)
		if err != nil {
			return 0, err
		}
		defer subRows.Close()
		var subCounterIDs []string
		for subRows.Next() {
			var cid string
			if err := subRows.Scan(&cid); err != nil {
				subRows.Close()
				return 0, err
			}
			subCounterIDs = append(subCounterIDs, cid)
		}
		if err := subRows.Err(); err != nil {
			subRows.Close()
			return 0, err
		}
		subRows.Close()

		// Unlink any split sub_transaction pointing to this row as a counter-leg.
		if _, err := tx.Exec(`
			UPDATE sub_transactions
			SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
			WHERE transfer_transaction_id = ?
			  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
		`, txID, budgetID); err != nil {
			return 0, err
		}

		if _, err := tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, txID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, txID); err != nil {
			return 0, err
		}
		res, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, txID, budgetID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted++
		}
		if linkedID != "" {
			if _, err := tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, linkedID); err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, linkedID); err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, linkedID, budgetID); err != nil {
				return 0, err
			}
		}
		for _, cid := range subCounterIDs {
			if _, err := tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, cid); err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, cid); err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, cid, budgetID); err != nil {
				return 0, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

// ListPayeesWithStats returns all payees in a budget with transaction counts and most recent transaction date.
// Uses single-pass indexed GROUP BY aggregations joined in memory (O(P + T), zero correlated subqueries).
func (v *Vault) ListPayeesWithStats(budgetID string) ([]PayeeStats, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}

	type agg struct {
		count    int
		lastDate string
	}
	statsByPayee := make(map[string]*agg)

	// 1. Covering-index scan over transactions(budget_id, payee_id, date) — zero table lookups.
	txRows, err := v.db.Query(`
		SELECT payee_id, COUNT(*), COALESCE(MAX(date), '')
		FROM transactions
		WHERE budget_id = ? AND payee_id != ''
		GROUP BY payee_id
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer txRows.Close()
	for txRows.Next() {
		var pid, maxDate string
		var cnt int
		if err := txRows.Scan(&pid, &cnt, &maxDate); err != nil {
			txRows.Close()
			return nil, err
		}
		statsByPayee[pid] = &agg{count: cnt, lastDate: maxDate}
	}
	if err := txRows.Err(); err != nil {
		txRows.Close()
		return nil, err
	}
	txRows.Close()

	// 2. Drive from sub_transactions covering index (payee_id > '') so empty sub-payees are skipped
	// and GROUP BY st.payee_id streams in index order with zero temp B-tree.
	subRows, err := v.db.Query(`
		SELECT st.payee_id, COUNT(*), COALESCE(MAX(t.date), '')
		FROM sub_transactions st
		CROSS JOIN transactions t ON t.id = st.transaction_id
		WHERE st.payee_id > '' AND t.budget_id = ?
		GROUP BY st.payee_id
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer subRows.Close()
	for subRows.Next() {
		var pid, maxDate string
		var cnt int
		if err := subRows.Scan(&pid, &cnt, &maxDate); err != nil {
			subRows.Close()
			return nil, err
		}
		if cur, ok := statsByPayee[pid]; ok {
			cur.count += cnt
			if maxDate > cur.lastDate {
				cur.lastDate = maxDate
			}
		} else {
			statsByPayee[pid] = &agg{count: cnt, lastDate: maxDate}
		}
	}
	if err := subRows.Err(); err != nil {
		subRows.Close()
		return nil, err
	}
	subRows.Close()

	// 3. Single scan over payees in budget, joined with statsByPayee in O(1) per payee.
	rows, err := v.db.Query(`
		SELECT id, name, target_account_id
		FROM payees
		WHERE budget_id = ?
		ORDER BY name COLLATE NOCASE ASC, id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PayeeStats, 0, len(statsByPayee))
	for rows.Next() {
		var s PayeeStats
		var targetAccID string
		if err := rows.Scan(&s.ID, &s.Name, &targetAccID); err != nil {
			return nil, err
		}
		s.IsTransfer = isTransferPayee(s.Name, targetAccID)
		if a, ok := statsByPayee[s.ID]; ok {
			s.TxCount = a.count
			s.LastDate = a.lastDate
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RenamePayee renames a non-transfer payee in a budget.
func (v *Vault) RenamePayee(budgetID, payeeID, newName string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	payeeID = strings.TrimSpace(payeeID)
	newName = strings.TrimSpace(newName)
	if budgetID == "" || payeeID == "" {
		return fmt.Errorf("budgetId and payeeId are required")
	}
	if newName == "" {
		return fmt.Errorf("payee name cannot be empty")
	}
	if isReservedTransferPayeeName(newName) {
		return fmt.Errorf("cannot rename a payee into the reserved Transfer namespace")
	}

	var curName, targetAccID string
	err := v.db.QueryRow(`SELECT name, target_account_id FROM payees WHERE id = ? AND budget_id = ?`, payeeID, budgetID).Scan(&curName, &targetAccID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("payee not found")
	}
	if err != nil {
		return err
	}
	if isTransferPayee(curName, targetAccID) {
		return fmt.Errorf("cannot rename a transfer payee")
	}

	_, err = v.db.Exec(`UPDATE payees SET name = ? WHERE id = ? AND budget_id = ?`, newName, payeeID, budgetID)
	return err
}

// MergePayees atomically reassigns all transactions (and split sub-transactions / scheduled transactions)
// from sourcePayeeIDs into targetPayeeID and deletes the merged source payees.
// Returns the number of transactions reassigned.
func (v *Vault) MergePayees(budgetID string, sourcePayeeIDs []string, targetPayeeID string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	targetPayeeID = strings.TrimSpace(targetPayeeID)
	if budgetID == "" || targetPayeeID == "" {
		return 0, fmt.Errorf("budgetId and targetPayeeId are required")
	}

	seen := make(map[string]struct{}, len(sourcePayeeIDs))
	sources := make([]string, 0, len(sourcePayeeIDs))
	for _, raw := range sourcePayeeIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if id == targetPayeeID {
			return 0, fmt.Errorf("cannot merge a payee into itself")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sources = append(sources, id)
	}
	if len(sources) == 0 {
		return 0, fmt.Errorf("at least one sourcePayeeId is required")
	}

	_, _ = v.createBackupSnapshotLocked("pre-payee-merge", true)

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var targetName, targetAccID string
	if err := tx.QueryRow(`SELECT name, target_account_id FROM payees WHERE id = ? AND budget_id = ?`, targetPayeeID, budgetID).Scan(&targetName, &targetAccID); err != nil {
		return 0, fmt.Errorf("target payee not found")
	}
	if isTransferPayee(targetName, targetAccID) {
		return 0, fmt.Errorf("cannot merge into a transfer payee")
	}

	reassigned := 0
	for _, srcID := range sources {
		var srcName, srcAccID string
		if err := tx.QueryRow(`SELECT name, target_account_id FROM payees WHERE id = ? AND budget_id = ?`, srcID, budgetID).Scan(&srcName, &srcAccID); err != nil {
			return 0, fmt.Errorf("source payee %q not found", srcID)
		}
		if isTransferPayee(srcName, srcAccID) {
			return 0, fmt.Errorf("cannot merge transfer payee %q", srcName)
		}

		res, err := tx.Exec(`UPDATE transactions SET payee_id = ? WHERE budget_id = ? AND payee_id = ?`, targetPayeeID, budgetID, srcID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			reassigned += int(n)
		}
		subRes, err := tx.Exec(`
			UPDATE sub_transactions SET payee_id = ?
			WHERE payee_id = ? AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
		`, targetPayeeID, srcID, budgetID)
		if err != nil {
			return 0, err
		}
		if n, _ := subRes.RowsAffected(); n > 0 {
			reassigned += int(n)
		}
		if _, err := tx.Exec(`UPDATE scheduled_transactions SET payee_id = ? WHERE budget_id = ? AND payee_id = ?`, targetPayeeID, budgetID, srcID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`DELETE FROM payees WHERE id = ? AND budget_id = ?`, srcID, budgetID); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return reassigned, nil
}

// MergePayeesIntoName atomically merges sourcePayeeIDs into a payee named targetName
// (reusing an existing non-transfer payee with case-insensitive exact match, or creating a new payee).
// If targetID is among sourcePayeeIDs, it is preserved as the merge destination and the remaining sources are merged into it.
func (v *Vault) MergePayeesIntoName(budgetID string, sourcePayeeIDs []string, targetName string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	targetName = strings.TrimSpace(targetName)
	if budgetID == "" {
		return 0, fmt.Errorf("budgetId is required")
	}
	if targetName == "" {
		return 0, fmt.Errorf("targetName cannot be empty")
	}
	if isReservedTransferPayeeName(targetName) {
		return 0, fmt.Errorf("cannot merge into the reserved Transfer namespace")
	}

	seen := make(map[string]struct{}, len(sourcePayeeIDs))
	sources := make([]string, 0, len(sourcePayeeIDs))
	for _, raw := range sourcePayeeIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sources = append(sources, id)
	}
	if len(sources) == 0 {
		return 0, fmt.Errorf("at least one sourcePayeeId is required")
	}

	_, _ = v.createBackupSnapshotLocked("pre-payee-merge", true)

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Find existing non-transfer payee with matching name (case-insensitive), preferring one NOT in sourcePayeeIDs
	// so merging 1 selected duplicate into its unselected twin works cleanly; otherwise fall back to first match or create new.
	matchRows, err := tx.Query(`
		SELECT id, name, target_account_id
		FROM payees
		WHERE budget_id = ? AND lower(name) = lower(?) AND target_account_id = ''
		ORDER BY id ASC
	`, budgetID, targetName)
	if err != nil {
		return 0, err
	}
	defer matchRows.Close()
	var targetID, existingName string
	var fallbackID, fallbackName string
	for matchRows.Next() {
		var mid, mname, macc string
		if scanErr := matchRows.Scan(&mid, &mname, &macc); scanErr != nil {
			matchRows.Close()
			return 0, scanErr
		}
		if isTransferPayee(mname, macc) {
			continue
		}
		if _, isSource := seen[mid]; !isSource {
			if targetID == "" {
				targetID = mid
				existingName = mname
			}
		} else if fallbackID == "" {
			fallbackID = mid
			fallbackName = mname
		}
	}
	if err := matchRows.Err(); err != nil {
		matchRows.Close()
		return 0, err
	}
	matchRows.Close()

	if targetID == "" && fallbackID != "" {
		targetID = fallbackID
		existingName = fallbackName
	}

	if targetID == "" {
		targetID = uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO payees (id, budget_id, name, target_account_id, auto_fill_category_id)
			VALUES (?, ?, ?, '', '')
		`, targetID, budgetID, targetName); err != nil {
			return 0, err
		}
	} else if existingName != targetName {
		if _, err := tx.Exec(`UPDATE payees SET name = ? WHERE id = ? AND budget_id = ?`, targetName, targetID, budgetID); err != nil {
			return 0, err
		}
	}

	reassigned := 0
	for _, srcID := range sources {
		if srcID == targetID {
			continue
		}
		var srcName, srcAccID string
		if err := tx.QueryRow(`SELECT name, target_account_id FROM payees WHERE id = ? AND budget_id = ?`, srcID, budgetID).Scan(&srcName, &srcAccID); err != nil {
			return 0, fmt.Errorf("source payee %q not found", srcID)
		}
		if isTransferPayee(srcName, srcAccID) {
			return 0, fmt.Errorf("cannot merge transfer payee %q", srcName)
		}

		res, err := tx.Exec(`UPDATE transactions SET payee_id = ? WHERE budget_id = ? AND payee_id = ?`, targetID, budgetID, srcID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			reassigned += int(n)
		}
		subRes, err := tx.Exec(`
			UPDATE sub_transactions SET payee_id = ?
			WHERE payee_id = ? AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
		`, targetID, srcID, budgetID)
		if err != nil {
			return 0, err
		}
		if n, _ := subRes.RowsAffected(); n > 0 {
			reassigned += int(n)
		}
		if _, err := tx.Exec(`UPDATE scheduled_transactions SET payee_id = ? WHERE budget_id = ? AND payee_id = ?`, targetID, budgetID, srcID); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`DELETE FROM payees WHERE id = ? AND budget_id = ?`, srcID, budgetID); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return reassigned, nil
}

// DeleteUnusedPayee deletes a non-transfer payee only if it is referenced by zero transactions.
func (v *Vault) DeleteUnusedPayee(budgetID, payeeID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	payeeID = strings.TrimSpace(payeeID)
	if budgetID == "" || payeeID == "" {
		return fmt.Errorf("budgetId and payeeId are required")
	}

	var curName, targetAccID string
	err := v.db.QueryRow(`SELECT name, target_account_id FROM payees WHERE id = ? AND budget_id = ?`, payeeID, budgetID).Scan(&curName, &targetAccID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("payee not found")
	}
	if err != nil {
		return err
	}
	if isTransferPayee(curName, targetAccID) {
		return fmt.Errorf("cannot delete a transfer payee")
	}

	var count int
	if err := v.db.QueryRow(`
		SELECT
			(SELECT COUNT(*) FROM transactions WHERE budget_id = ? AND payee_id = ?) +
			(SELECT COUNT(*) FROM sub_transactions st JOIN transactions t ON t.id = st.transaction_id WHERE t.budget_id = ? AND st.payee_id = ?) +
			(SELECT COUNT(*) FROM scheduled_transactions WHERE budget_id = ? AND payee_id = ?)
	`, budgetID, payeeID, budgetID, payeeID, budgetID, payeeID).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("cannot delete payee %q: still referenced by %d transaction(s)", curName, count)
	}

	_, err = v.db.Exec(`DELETE FROM payees WHERE id = ? AND budget_id = ?`, payeeID, budgetID)
	return err
}

var (
	rePayeeHashStar = regexp.MustCompile(`[#*]\d\S*`)
	rePayeeHasAlpha = regexp.MustCompile(`[\p{L}]{2,}`)
	rePayeeLongNum  = regexp.MustCompile(`\b\d{3,}\b`)
	rePayeeNonAlnum = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

func normalizePayeeCore(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return ""
	}
	s = rePayeeHashStar.ReplaceAllString(s, " ")
	s = rePayeeNonAlnum.ReplaceAllString(s, " ")
	if rePayeeHasAlpha.MatchString(s) {
		s = rePayeeLongNum.ReplaceAllString(s, " ")
		s = rePayeeNonAlnum.ReplaceAllString(s, " ")
	}
	return strings.TrimSpace(s)
}

func payeeBigrams(s string) (map[string]int, int) {
	r := []rune(s)
	if len(r) < 2 {
		return nil, 0
	}
	total := len(r) - 1
	m := make(map[string]int, total)
	for i := 0; i < total; i++ {
		bg := string(r[i : i+2])
		m[bg]++
	}
	return m, total
}

func bigramDice(a, b string, bgA map[string]int, totalA int, bgB map[string]int, totalB int) float64 {
	if a == b {
		return 1.0
	}
	if totalA == 0 || totalB == 0 {
		return 0.0
	}
	// Iterate the smaller map for faster intersection.
	small, large := bgA, bgB
	if len(bgB) < len(bgA) {
		small, large = bgB, bgA
	}
	var inter int
	for k, ca := range small {
		if cb, ok := large[k]; ok {
			if ca < cb {
				inter += ca
			} else {
				inter += cb
			}
		}
	}
	return (2.0 * float64(inter)) / float64(totalA+totalB)
}

func buildPayeeCluster(key string, members []PayeeStats) PayeeCluster {
	sorted := make([]PayeeStats, len(members))
	copy(sorted, members)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].TxCount != sorted[j].TxCount {
			return sorted[i].TxCount > sorted[j].TxCount
		}
		ri, rj := utf8.RuneCountInString(sorted[i].Name), utf8.RuneCountInString(sorted[j].Name)
		if ri != rj {
			return ri < rj
		}
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return sorted[i].ID < sorted[j].ID
	})
	totalTx := 0
	for _, m := range sorted {
		totalTx += m.TxCount
	}
	rec := sorted[0].Name
	return PayeeCluster{
		Key:             key,
		RecommendedName: rec,
		TotalTx:         totalTx,
		Payees:          sorted,
	}
}

func sortPayeeClusters(clusters []PayeeCluster) {
	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].TotalTx != clusters[j].TotalTx {
			return clusters[i].TotalTx > clusters[j].TotalTx
		}
		if clusters[i].Key != clusters[j].Key {
			return clusters[i].Key < clusters[j].Key
		}
		if len(clusters[i].Payees) > 0 && len(clusters[j].Payees) > 0 {
			return clusters[i].Payees[0].ID < clusters[j].Payees[0].ID
		}
		return len(clusters[i].Payees) > len(clusters[j].Payees)
	})
}

// FindDuplicatePayees returns deterministic case-insensitive exact-duplicate payee clusters
// (excluding transfer payees), sorted by TotalTx DESC, Key ASC.
func (v *Vault) FindDuplicatePayees(budgetID string) ([]PayeeCluster, error) {
	stats, err := v.ListPayeesWithStats(budgetID)
	if err != nil {
		return nil, err
	}
	groups := make(map[string][]PayeeStats)
	for _, p := range stats {
		if p.IsTransfer {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(p.Name))
		if key == "" {
			continue
		}
		groups[key] = append(groups[key], p)
	}
	out := make([]PayeeCluster, 0)
	for key, members := range groups {
		if len(members) < 2 {
			continue
		}
		out = append(out, buildPayeeCluster(key, members))
	}
	sortPayeeClusters(out)
	return out, nil
}

// FindSimilarPayees returns deterministic O(N) bucketed normalized-core + bigram Dice payee clusters
// (excluding transfer payees), sorted by TotalTx DESC, Key ASC. Default threshold is 0.76 if <= 0.
func (v *Vault) FindSimilarPayees(budgetID string, threshold float64) ([]PayeeCluster, error) {
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) || threshold > 1.0 {
		return nil, fmt.Errorf("invalid similarity threshold %v (expected 0 < threshold <= 1.0)", threshold)
	}
	stats, err := v.ListPayeesWithStats(budgetID)
	if err != nil {
		return nil, err
	}
	return clusterSimilarPayees(stats, threshold)
}

func clusterSimilarPayees(stats []PayeeStats, threshold float64) ([]PayeeCluster, error) {
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) || threshold > 1.0 {
		return nil, fmt.Errorf("invalid similarity threshold %v (expected 0 < threshold <= 1.0)", threshold)
	}
	if threshold <= 0 {
		threshold = 0.76
	}

	type item struct {
		p       PayeeStats
		core    string
		bg      map[string]int
		bgTotal int
	}
	items := make([]item, 0, len(stats))
	for _, p := range stats {
		if p.IsTransfer {
			continue
		}
		core := normalizePayeeCore(p.Name)
		if utf8.RuneCountInString(core) < 2 {
			continue
		}
		bg, bgTotal := payeeBigrams(core)
		items = append(items, item{p: p, core: core, bg: bg, bgTotal: bgTotal})
	}
	n := len(items)
	if n < 2 {
		return []PayeeCluster{}, nil
	}

	// Deterministic union-find.
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}

	// 1. Exact normalized-core groups: union linearly in O(N) with NO 60-item cap.
	coreFirst := make(map[string]int, n)
	for i, it := range items {
		if firstIdx, ok := coreFirst[it.core]; ok {
			union(firstIdx, i)
		} else {
			coreFirst[it.core] = i
		}
	}

	// 2. Prefix buckets (rune-safe 3-rune prefix, capped at 60/bucket for strict O(N)).
	const maxBucketSize = 60
	prefixBuckets := make(map[string][]int, n)
	for i, it := range items {
		// Only add one representative per unique core into the prefix bucket to avoid redundant Dice checks.
		if coreFirst[it.core] != i {
			continue
		}
		fields := strings.Fields(it.core)
		if len(fields) == 0 {
			continue
		}
		runes := []rune(fields[0])
		if len(runes) > 3 {
			runes = runes[:3]
		}
		pk := string(runes)
		if len(prefixBuckets[pk]) < maxBucketSize {
			prefixBuckets[pk] = append(prefixBuckets[pk], i)
		}
	}

	prefixKeys := make([]string, 0, len(prefixBuckets))
	for k, idxs := range prefixBuckets {
		if len(idxs) >= 2 {
			prefixKeys = append(prefixKeys, k)
		}
	}
	sort.Strings(prefixKeys)

	type edge struct{ a, b int }
	evalBucket := func(idxs []int) []edge {
		var edges []edge
		for i := 0; i < len(idxs); i++ {
			a := idxs[i]
			for j := i + 1; j < len(idxs); j++ {
				b := idxs[j]
				if bigramDice(items[a].core, items[b].core, items[a].bg, items[a].bgTotal, items[b].bg, items[b].bgTotal) >= threshold {
					edges = append(edges, edge{a: a, b: b})
				}
			}
		}
		return edges
	}

	// Fan out prefix-bucket Dice matching across NumCPU workers when bucket count is large,
	// then union edges in deterministic prefixKeys order.
	workers := runtime.NumCPU()
	if len(prefixKeys) >= 64 && workers > 1 {
		bucketEdges := make([][]edge, len(prefixKeys))
		if workers > len(prefixKeys) {
			workers = len(prefixKeys)
		}
		jobs := make(chan int, len(prefixKeys))
		for i := range prefixKeys {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					bucketEdges[idx] = evalBucket(prefixBuckets[prefixKeys[idx]])
				}
			}()
		}
		wg.Wait()
		for _, edges := range bucketEdges {
			for _, e := range edges {
				union(e.a, e.b)
			}
		}
	} else {
		for _, pk := range prefixKeys {
			for _, e := range evalBucket(prefixBuckets[pk]) {
				union(e.a, e.b)
			}
		}
	}

	compMap := make(map[int][]PayeeStats)
	for i, it := range items {
		root := find(i)
		compMap[root] = append(compMap[root], it.p)
	}

	out := make([]PayeeCluster, 0)
	for _, members := range compMap {
		if len(members) < 2 {
			continue
		}
		c := buildPayeeCluster("", members)
		c.Key = normalizePayeeCore(c.RecommendedName)
		out = append(out, c)
	}
	sortPayeeClusters(out)
	return out, nil
}
