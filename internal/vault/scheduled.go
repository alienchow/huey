package vault

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

var validScheduledFrequencies = map[string]bool{
	"Once":            true,
	"Weekly":          true,
	"EveryOtherWeek":  true,
	"TwiceAMonth":     true,
	"Monthly":         true,
	"EveryOtherMonth": true,
	"Quarterly":       true,
	"TwiceAYear":      true,
	"Yearly":          true,
}

// NormalizeScheduledFrequency validates and normalizes a scheduled transaction frequency.
func NormalizeScheduledFrequency(freq string) (string, error) {
	f := strings.TrimSpace(freq)
	if f == "" || strings.EqualFold(f, "Never") {
		return "Once", nil
	}
	// Map legacy YNAB4 aliases cleanly.
	switch f {
	case "Every3Months":
		return "Quarterly", nil
	case "Every6Months":
		return "TwiceAYear", nil
	case "EveryOtherYear":
		return "Yearly", nil
	}
	if validScheduledFrequencies[f] {
		return f, nil
	}
	return "", fmt.Errorf("invalid scheduled frequency %q", freq)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// addMonthsClamped adds deltaMonths to t while clamping the day-of-month to the target month's
// last valid day (e.g., 2026-01-31 + 1 month -> 2026-02-28, 2024-01-31 + 1 month -> 2024-02-29).
func addMonthsClamped(t time.Time, deltaMonths int) time.Time {
	totalMonths := (t.Year()*12 + int(t.Month()-1)) + deltaMonths
	targetYear := totalMonths / 12
	targetMonthIdx := totalMonths % 12
	if targetMonthIdx < 0 {
		targetMonthIdx += 12
		targetYear--
	}
	targetMonth := time.Month(targetMonthIdx + 1)
	day := t.Day()
	maxDay := daysInMonth(targetYear, targetMonth)
	if day > maxDay {
		day = maxDay
	}
	return time.Date(targetYear, targetMonth, day, 0, 0, 0, 0, time.UTC)
}

// AdvanceScheduledDate computes the next YYYY-MM-DD occurrence date for a scheduled transaction.
// Returns deleteAfter = true when the frequency is "Once" (no future recurrence).
func AdvanceScheduledDate(dateStr, frequency string) (nextDate string, deleteAfter bool, err error) {
	t, perr := time.Parse("2006-01-02", strings.TrimSpace(dateStr))
	if perr != nil {
		return "", false, fmt.Errorf("invalid scheduled date %q: expected YYYY-MM-DD", dateStr)
	}
	normFreq, ferr := NormalizeScheduledFrequency(frequency)
	if ferr != nil {
		return "", false, ferr
	}

	switch normFreq {
	case "Once":
		return "", true, nil
	case "Weekly":
		return t.AddDate(0, 0, 7).Format("2006-01-02"), false, nil
	case "EveryOtherWeek":
		return t.AddDate(0, 0, 14).Format("2006-01-02"), false, nil
	case "TwiceAMonth":
		if t.Day() <= 15 {
			day := t.Day() + 15
			maxDay := daysInMonth(t.Year(), t.Month())
			if day > maxDay {
				day = maxDay
			}
			return time.Date(t.Year(), t.Month(), day, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), false, nil
		}
		nextMonth := addMonthsClamped(time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), 1)
		day := t.Day() - 15
		if day < 1 {
			day = 1
		}
		return time.Date(nextMonth.Year(), nextMonth.Month(), day, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), false, nil
	case "Monthly":
		return addMonthsClamped(t, 1).Format("2006-01-02"), false, nil
	case "EveryOtherMonth":
		return addMonthsClamped(t, 2).Format("2006-01-02"), false, nil
	case "Quarterly":
		return addMonthsClamped(t, 3).Format("2006-01-02"), false, nil
	case "TwiceAYear":
		return addMonthsClamped(t, 6).Format("2006-01-02"), false, nil
	case "Yearly":
		return addMonthsClamped(t, 12).Format("2006-01-02"), false, nil
	default:
		return "", true, nil
	}
}

func resolveSpecialCategoryName(catID, catName string) string {
	if catName != "" {
		return catName
	}
	switch catID {
	case CatImmediateIncome:
		return "Income: Available This Month"
	case CatDeferredIncome:
		return "Income: Available Next Month"
	case CatSplit:
		return "Split Transaction"
	default:
		return ""
	}
}

// ListScheduledTransactions returns scheduled transactions for a budget (optionally filtered by accountID), ordered by date ASC.
func (v *Vault) ListScheduledTransactions(budgetID, accountID string) ([]ScheduledTransaction, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	baseCurrency := "USD"
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)

	query := `
		SELECT
			st.id, st.budget_id, st.account_id, st.position_id, COALESCE(a.name, ''),
			COALESCE(ast.quote_currency, ''),
			st.date, st.frequency, st.amount_int, st.amount_scale, st.payee_id, COALESCE(p.name, ''),
			st.category_id, COALESCE(c.name, ''), st.memo
		FROM scheduled_transactions st
		JOIN accounts a ON a.id = st.account_id
		LEFT JOIN positions pos ON pos.id = st.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = st.payee_id
		LEFT JOIN categories c ON c.id = st.category_id
		WHERE st.budget_id = ?
	`
	args := []any{budgetID}
	if strings.TrimSpace(accountID) != "" {
		query += ` AND st.account_id = ?`
		args = append(args, accountID)
	}
	query += ` ORDER BY st.date ASC, st.rowid ASC`

	rows, err := v.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]ScheduledTransaction, 0)
	for rows.Next() {
		var st ScheduledTransaction
		var amtInt string
		var amtScale int
		if err := rows.Scan(
			&st.ID, &st.BudgetID, &st.AccountID, &st.PositionID, &st.AccountName, &st.AccountCurrency,
			&st.Date, &st.Frequency, &amtInt, &amtScale, &st.PayeeID, &st.PayeeName,
			&st.CategoryID, &st.CategoryName, &st.Memo,
		); err != nil {
			return nil, err
		}
		st.Amount = MustDecimalFromDB(amtInt, amtScale).Int64AtScale(3)
		if st.AccountCurrency == "" {
			st.AccountCurrency = baseCurrency
		}
		if normFreq, ferr := NormalizeScheduledFrequency(st.Frequency); ferr == nil {
			st.Frequency = normFreq
		}
		st.CategoryName = resolveSpecialCategoryName(st.CategoryID, st.CategoryName)
		list = append(list, st)
	}
	return list, rows.Err()
}

// SaveScheduledTransaction creates or updates a scheduled transaction.
func (v *Vault) SaveScheduledTransaction(req SaveScheduledTransactionRequest) (*ScheduledTransaction, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	if req.BudgetID == "" || req.AccountID == "" {
		return nil, fmt.Errorf("budgetId and accountId are required")
	}
	if req.Amount > MaxMonetaryMilliunits || req.Amount < -MaxMonetaryMilliunits {
		return nil, fmt.Errorf("amount out of supported range")
	}
	if req.Date == "" {
		req.Date = time.Now().Format("2006-01-02")
	} else if len(req.Date) != 10 {
		return nil, fmt.Errorf("invalid date %q: expected YYYY-MM-DD", req.Date)
	} else if _, err := time.Parse("2006-01-02", req.Date); err != nil {
		return nil, fmt.Errorf("invalid date %q: expected YYYY-MM-DD", req.Date)
	}
	freq, err := NormalizeScheduledFrequency(req.Frequency)
	if err != nil {
		return nil, err
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var accName, accCur string
	if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, req.AccountID, req.BudgetID).Scan(&accName); err != nil {
		return nil, fmt.Errorf("account not found in budget: %w", err)
	}
	posID := strings.TrimSpace(req.PositionID)
	if posID != "" {
		var posAccID string
		if err := tx.QueryRow(`
			SELECT p.account_id, COALESCE(ast.quote_currency, '')
			FROM positions p JOIN assets ast ON ast.id = p.asset_id
			WHERE p.id = ? AND p.budget_id = ?
		`, posID, req.BudgetID).Scan(&posAccID, &accCur); err != nil {
			return nil, fmt.Errorf("position %q not found in budget", posID)
		}
		if posAccID != req.AccountID {
			return nil, fmt.Errorf("position %q does not belong to account %q", posID, req.AccountID)
		}
	} else {
		pID, _, _, _, qCur, _, _, perr := resolveAccountPrimaryPositionTx(tx, req.BudgetID, req.AccountID)
		if perr == nil {
			posID = pID
			accCur = qCur
		}
	}

	payeeName := strings.TrimSpace(req.PayeeName)
	var payeeID string
	if isReservedTransferPayeeName(payeeName) {
		if qerr := tx.QueryRow(`
			SELECT id FROM payees
			WHERE budget_id = ? AND target_account_id != '' AND lower(name) = lower(?)
			LIMIT 1
		`, req.BudgetID, payeeName).Scan(&payeeID); qerr != nil || payeeID == "" {
			return nil, fmt.Errorf("payee name %q uses reserved 'Transfer :' prefix", payeeName)
		}
	} else {
		payeeID, err = ensurePayeeTx(tx, req.BudgetID, payeeName)
		if err != nil {
			return nil, err
		}
	}

	var catName string
	if req.CategoryID != "" {
		_ = tx.QueryRow(`SELECT name FROM categories WHERE id = ? AND budget_id = ?`, req.CategoryID, req.BudgetID).Scan(&catName)
	}
	catName = resolveSpecialCategoryName(req.CategoryID, catName)

	stID := strings.TrimSpace(req.ID)
	amtDec := DecimalFromInt64(req.Amount, 3)
	if stID == "" {
		stID = uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO scheduled_transactions (id, budget_id, account_id, position_id, date, frequency, amount_int, amount_scale, payee_id, category_id, memo)
			VALUES (?, ?, ?, ?, ?, ?, ?, 3, ?, ?, ?)
		`, stID, req.BudgetID, req.AccountID, posID, req.Date, freq, amtDec.IntString(), payeeID, req.CategoryID, req.Memo); err != nil {
			return nil, err
		}
	} else {
		res, err := tx.Exec(`
			UPDATE scheduled_transactions
			SET account_id = ?, position_id = ?, date = ?, frequency = ?, amount_int = ?, amount_scale = 3, payee_id = ?, category_id = ?, memo = ?
			WHERE id = ? AND budget_id = ?
		`, req.AccountID, posID, req.Date, freq, amtDec.IntString(), payeeID, req.CategoryID, req.Memo, stID, req.BudgetID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("scheduled transaction not found")
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &ScheduledTransaction{
		ID:              stID,
		BudgetID:        req.BudgetID,
		AccountID:       req.AccountID,
		PositionID:      posID,
		AccountName:     accName,
		AccountCurrency: accCur,
		Date:            req.Date,
		Frequency:       freq,
		Amount:          req.Amount,
		PayeeID:         payeeID,
		PayeeName:       payeeName,
		CategoryID:      req.CategoryID,
		CategoryName:    catName,
		Memo:            req.Memo,
	}, nil
}

// DeleteScheduledTransaction removes a scheduled transaction from the vault.
func (v *Vault) DeleteScheduledTransaction(budgetID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	_, err := v.db.Exec(`DELETE FROM scheduled_transactions WHERE id = ? AND budget_id = ?`, id, budgetID)
	return err
}

const maxScheduledCatchupIterations = 60

// enterScheduledTxOnceTx posts one occurrence of scheduled transaction id inside an active SQL tx
// and advances its date (or deletes it when frequency == "Once").
func enterScheduledTxOnceTx(tx *sql.Tx, budgetID, id string) (*Transaction, string, bool, error) {
	var (
		accountID, posID, accName, accCur string
		srcOnBudgetInt                    int
		date, freq, payeeID               string
		payeeName, targetAccID, tgtPosID  string
		catID, catName, memo              string
		amount                            int64
	)
	var amtInt string
	var amtScale int
	if err := tx.QueryRow(`
		SELECT
			st.account_id, st.position_id, a.name, COALESCE(ast.quote_currency, ''), COALESCE(pos.on_budget, 1),
			st.date, st.frequency, st.amount_int, st.amount_scale, st.payee_id,
			COALESCE(p.name, ''), COALESCE(p.target_account_id, ''), COALESCE(p.target_position_id, ''),
			st.category_id, COALESCE(c.name, ''), st.memo
		FROM scheduled_transactions st
		JOIN accounts a ON a.id = st.account_id
		LEFT JOIN positions pos ON pos.id = st.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = st.payee_id
		LEFT JOIN categories c ON c.id = st.category_id
		WHERE st.id = ? AND st.budget_id = ?
	`, id, budgetID).Scan(
		&accountID, &posID, &accName, &accCur, &srcOnBudgetInt,
		&date, &freq, &amtInt, &amtScale, &payeeID,
		&payeeName, &targetAccID, &tgtPosID,
		&catID, &catName, &memo,
	); err != nil {
		return nil, "", false, fmt.Errorf("scheduled transaction not found: %w", err)
	}
	amount = MustDecimalFromDB(amtInt, amtScale).Int64AtScale(3)
	srcOnBudget := srcOnBudgetInt != 0
	if posID == "" {
		if pID, _, _, _, qCur, _, ob, perr := resolveAccountPrimaryPositionTx(tx, budgetID, accountID); perr == nil {
			posID = pID
			if accCur == "" {
				accCur = qCur
			}
			srcOnBudget = ob
		}
	}

	nextDate, deleteAfter, err := AdvanceScheduledDate(date, freq)
	if err != nil {
		return nil, "", false, err
	}

	var baseCurrency string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	if accCur == "" {
		accCur = baseCurrency
	}

	txID := uuid.NewString()
	srcCatID := catID
	var transferAccID, transferPosID, transferTxID, targetCurrency string
	var transferAmount int64
	exchangeRate := 1.0
	srcFXToBase := LookupRateToBaseTx(tx, accCur, baseCurrency)

	srcDP := CurrencyDecimalPlaces(accCur)
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	srcAmtMinor := MilliToMinor(amount, srcDP)
	srcAmtMilli := MinorToMilli(srcAmtMinor, srcDP)
	srcBaseMinor := ConvertMinorWithRate(srcAmtMinor, srcDP, srcFXToBase, baseDP)

	// If the scheduled payee is a transfer payee referencing another account/position in this budget, create the paired leg cleanly.
	if targetAccID != "" && targetAccID != accountID {
		var tAccName, tCur string
		var tOnBudget bool
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, targetAccID, budgetID).Scan(&tAccName); err == nil {
			if tgtPosID == "" {
				if tpID, _, _, _, qCur, _, ob, perr := resolveAccountPrimaryPositionTx(tx, budgetID, targetAccID); perr == nil {
					tgtPosID = tpID
					tCur = qCur
					tOnBudget = ob
				}
			} else {
				var tOnB int
				_ = tx.QueryRow(`
					SELECT COALESCE(ast.quote_currency, ''), pos.on_budget
					FROM positions pos JOIN assets ast ON ast.id = pos.asset_id
					WHERE pos.id = ? AND pos.budget_id = ?
				`, tgtPosID, budgetID).Scan(&tCur, &tOnB)
				tOnBudget = tOnB != 0
			}
			if tCur == "" {
				tCur = baseCurrency
			}
			var counterCatID string
			switch {
			case srcOnBudget && tOnBudget, !srcOnBudget && !tOnBudget:
				srcCatID = ""
				counterCatID = ""
			case !srcOnBudget && tOnBudget:
				srcCatID = ""
				counterCatID = catID
			default:
				srcCatID = catID
				counterCatID = ""
			}
			cAmt, sRate, cRate, fxErr := resolveTransferFX(tx, baseCurrency, accCur, tCur, srcAmtMilli, 0, 0)
			if fxErr != nil {
				return nil, "", false, fxErr
			}
			counterPayeeName := smartTransferPayeeNameTx(tx, budgetID, accountID, accName, accCur)
			counterPayeeID, err := ensurePositionTransferPayeeTx(tx, budgetID, accountID, posID, counterPayeeName)
			if err != nil {
				return nil, "", false, err
			}
			transferAccID = targetAccID
			transferPosID = tgtPosID
			transferTxID = uuid.NewString()
			targetCurrency = tCur
			exchangeRate = sRate
			counterFXToBase := LookupRateToBaseTx(tx, tCur, baseCurrency)
			targetDP := CurrencyDecimalPlaces(tCur)
			cAmtMinor := MilliToMinor(cAmt, targetDP)
			cAmtMilli := MinorToMilli(cAmtMinor, targetDP)
			transferAmount = cAmtMilli
			cBaseMinor := ConvertMinorWithRate(cAmtMinor, targetDP, counterFXToBase, baseDP)

			cRateInt, cRateScale := rateToDB(cRate)
			cFXInt, cFXScale := rateToDB(counterFXToBase)
			if _, err := tx.Exec(`
				INSERT INTO transactions (
					id, budget_id, account_id, position_id, date, amount_int, amount_scale,
					quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
					payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
					exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Uncleared', '', ?, ?, ?, ?, ?, ?, ?)
			`, transferTxID, budgetID, targetAccID, tgtPosID, date,
				DecimalFromInt64(cAmtMinor, targetDP).IntString(), targetDP,
				DecimalFromInt64(cAmtMinor, targetDP).IntString(), targetDP,
				DecimalFromInt64(cBaseMinor, baseDP).IntString(), baseDP,
				counterPayeeID, counterCatID, memo, accountID, posID, txID, cRateInt, cRateScale, cFXInt, cFXScale); err != nil {
				return nil, "", false, err
			}
		}
	}

	sExInt, sExScale := rateToDB(exchangeRate)
	sFXInt, sFXScale := rateToDB(srcFXToBase)
	if _, err := tx.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date, amount_int, amount_scale,
			quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
			payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Uncleared', '', ?, ?, ?, ?, ?, ?, ?)
	`, txID, budgetID, accountID, posID, date,
		DecimalFromInt64(srcAmtMinor, srcDP).IntString(), srcDP,
		DecimalFromInt64(srcAmtMinor, srcDP).IntString(), srcDP,
		DecimalFromInt64(srcBaseMinor, baseDP).IntString(), baseDP,
		payeeID, srcCatID, memo, transferAccID, transferPosID, transferTxID, sExInt, sExScale, sFXInt, sFXScale); err != nil {
		return nil, "", false, err
	}

	if deleteAfter {
		if _, err := tx.Exec(`DELETE FROM scheduled_transactions WHERE id = ? AND budget_id = ?`, id, budgetID); err != nil {
			return nil, "", false, err
		}
	} else {
		if _, err := tx.Exec(`UPDATE scheduled_transactions SET date = ? WHERE id = ? AND budget_id = ?`, nextDate, id, budgetID); err != nil {
			return nil, "", false, err
		}
	}

	return &Transaction{
		ID:                 txID,
		BudgetID:           budgetID,
		AccountID:          accountID,
		PositionID:         posID,
		AccountName:        accName,
		AccountCurrency:    accCur,
		Date:               date,
		Amount:             srcAmtMilli,
		AmountMinor:        srcAmtMinor,
		DecimalPlaces:      srcDP,
		BaseAmountMinor:    srcBaseMinor,
		BaseDecimalPlaces:  baseDP,
		PayeeID:            payeeID,
		PayeeName:          payeeName,
		CategoryID:         srcCatID,
		CategoryName:       resolveSpecialCategoryName(srcCatID, catName),
		Memo:               memo,
		Cleared:            "Uncleared",
		TransferAccountID:  transferAccID,
		TransferPositionID: transferPosID,
		TransferTxID:       transferTxID,
		TransferCurrency:   targetCurrency,
		ExchangeRate:       exchangeRate,
		FXRate:             srcFXToBase,
		TransferAmount:     transferAmount,
	}, nextDate, deleteAfter, nil
}

// EnterScheduledTransactionNow posts the scheduled item as an Uncleared transaction into the ledger
// and atomically advances its date by its frequency (or deletes it if frequency == "Once").
func (v *Vault) EnterScheduledTransactionNow(budgetID, id string) (*Transaction, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	postedTx, _, _, err := enterScheduledTxOnceTx(tx, budgetID, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return postedTx, nil
}

// ProcessDueScheduledTransactions atomically posts all due occurrences (date <= asOfDate) of
// scheduled transactions in budgetID, advancing recurring items (capped at 60 iterations per item)
// and deleting "Once" items after posting. Returns the total count of newly posted transactions.
func (v *Vault) ProcessDueScheduledTransactions(budgetID, asOfDate string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return 0, fmt.Errorf("budgetId is required")
	}
	asOfDate = strings.TrimSpace(asOfDate)
	if asOfDate == "" {
		asOfDate = time.Now().Format("2006-01-02")
	} else if len(asOfDate) != 10 {
		return 0, fmt.Errorf("invalid asOfDate %q: expected YYYY-MM-DD", asOfDate)
	} else if _, err := time.Parse("2006-01-02", asOfDate); err != nil {
		return 0, fmt.Errorf("invalid asOfDate %q: expected YYYY-MM-DD", asOfDate)
	}

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`
		SELECT id, date
		FROM scheduled_transactions
		WHERE budget_id = ? AND date <= ?
		ORDER BY date ASC, rowid ASC
	`, budgetID, asOfDate)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type dueItem struct {
		id   string
		date string
	}
	var items []dueItem
	for rows.Next() {
		var d dueItem
		if err := rows.Scan(&d.id, &d.date); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	if len(items) == 0 {
		return 0, nil
	}

	posted := 0
	for _, item := range items {
		curDate := item.date
		for iter := 0; iter < maxScheduledCatchupIterations && curDate != "" && curDate <= asOfDate; iter++ {
			_, nextDate, deleteAfter, err := enterScheduledTxOnceTx(tx, budgetID, item.id)
			if err != nil {
				return 0, err
			}
			posted++
			if deleteAfter || nextDate == "" || nextDate <= curDate {
				break
			}
			curDate = nextDate
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return posted, nil
}
