package vault

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	ReconciliationPayeeName   = "Reconciliation Balance Adjustment"
	ReconciliationDefaultMemo = "Entered automatically by Huey"
)

// ReconcileAccountRequest configures an atomic account reconciliation against a statement balance.
type ReconcileAccountRequest struct {
	BudgetID              string `json:"budgetId"`
	AccountID             string `json:"accountId"`
	StatementDate         string `json:"statementDate"`         // YYYY-MM-DD (defaults to today UTC)
	StatementBalanceMinor int64  `json:"statementBalanceMinor"` // target balance in account currency minor units
	CategoryID            string `json:"categoryId,omitempty"`  // required when diff != 0 on an on-budget account
	Memo                  string `json:"memo,omitempty"`        // defaults to "Entered automatically by Huey"
	CreateAdjustment      bool   `json:"createAdjustment"`
}

// ReconcileAccountResult summarizes an atomic account reconciliation.
type ReconcileAccountResult struct {
	ReconciledCount       int    `json:"reconciledCount"`
	PreviousClearedMinor  int64  `json:"previousClearedMinor"`
	StatementBalanceMinor int64  `json:"statementBalanceMinor"`
	AdjustmentMinor       int64  `json:"adjustmentMinor"`
	AdjustmentTxID        string `json:"adjustmentTxId,omitempty"`
}

// ReconcileAccount atomically locks all Cleared transactions on or before StatementDate as Reconciled.
// If StatementBalanceMinor differs from the Cleared+Reconciled balance on or before StatementDate,
// it posts a Reconciled "Reconciliation Balance Adjustment" transaction (requiring CreateAdjustment=true
// and a valid CategoryID for on-budget accounts). Uncleared and future-dated rows remain untouched.
func (v *Vault) ReconcileAccount(req ReconcileAccountRequest) (*ReconcileAccountResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	budgetID := strings.TrimSpace(req.BudgetID)
	accountID := strings.TrimSpace(req.AccountID)
	if budgetID == "" || accountID == "" {
		return nil, fmt.Errorf("budgetId and accountId are required")
	}

	stmtDate := strings.TrimSpace(req.StatementDate)
	if stmtDate == "" {
		stmtDate = time.Now().UTC().Format("2006-01-02")
	}
	if len(stmtDate) != 10 {
		return nil, fmt.Errorf("statementDate must be YYYY-MM-DD")
	}
	parsedDate, err := time.Parse("2006-01-02", stmtDate)
	if err != nil {
		return nil, fmt.Errorf("invalid statementDate %q: must be YYYY-MM-DD", stmtDate)
	}
	if parsedDate.Year() < minBudgetYear || parsedDate.Year() > maxBudgetYear {
		return nil, fmt.Errorf("statementDate year %d out of supported range (%d..%d)", parsedDate.Year(), minBudgetYear, maxBudgetYear)
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var accName string
	if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&accName); err != nil {
		return nil, fmt.Errorf("account not found: %w", err)
	}
	var posCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM positions WHERE budget_id = ? AND account_id = ?`, budgetID, accountID).Scan(&posCount); err != nil {
		return nil, err
	}
	if posCount > 1 {
		return nil, fmt.Errorf("account %q holds %d positions; use ReconcilePosition with a specific positionId instead of ReconcileAccount", accName, posCount)
	}
	posID, _, _, assetKind, accCur, _, onBudget, err := resolveAccountPrimaryPositionTx(tx, budgetID, accountID)
	if err != nil {
		return nil, fmt.Errorf("position not found for account %q: %w", accName, err)
	}
	if assetKind != AssetKindCash {
		return nil, fmt.Errorf("account %q holds a non-cash asset; use ReconcilePosition instead", accName)
	}
	var baseCur string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCur)
	if baseCur == "" {
		baseCur = "USD"
	}
	if accCur == "" {
		accCur = baseCur
	}

	accDP := CurrencyDecimalPlaces(accCur)
	maxMinor := MaxMonetaryMilliunits / MinorScaleToMilli(accDP)
	if req.StatementBalanceMinor < -maxMinor || req.StatementBalanceMinor > maxMinor {
		return nil, fmt.Errorf("statementBalanceMinor out of supported range")
	}

	clearedDec := ZeroDecimal(accDP)
	cRows, err := tx.Query(`
		SELECT quantity_int, quantity_scale
		FROM transactions
		WHERE budget_id = ? AND position_id = ?
		  AND date <= ?
		  AND lower(cleared) IN ('cleared', 'reconciled')
	`, budgetID, posID, stmtDate)
	if err != nil {
		return nil, err
	}
	defer cRows.Close()
	for cRows.Next() {
		var qInt string
		var qScale int
		if err := cRows.Scan(&qInt, &qScale); err != nil {
			return nil, err
		}
		clearedDec = clearedDec.Add(MustDecimalFromDB(qInt, qScale))
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}
	_ = cRows.Close()
	currentClearedMinor := clearedDec.Int64AtScale(accDP)

	diffMinor := req.StatementBalanceMinor - currentClearedMinor
	if diffMinor < -maxMinor || diffMinor > maxMinor {
		return nil, fmt.Errorf("reconciliation adjustment amount out of supported range")
	}
	adjustmentTxID := ""

	if diffMinor != 0 {
		if !req.CreateAdjustment {
			return nil, fmt.Errorf("cleared balance does not match statement balance (difference: %d minor units); set createAdjustment=true to create a balance adjustment", diffMinor)
		}

		catID := strings.TrimSpace(req.CategoryID)
		if onBudget {
			if catID == "" {
				return nil, fmt.Errorf("categoryId is required for a reconciliation adjustment on an on-budget account")
			}
			if catID == CatSplit {
				return nil, fmt.Errorf("reconciliation adjustment cannot use Split category")
			}
			if catID != CatImmediateIncome && catID != CatDeferredIncome {
				var exists int
				if err := tx.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, catID, budgetID).Scan(&exists); err != nil {
					return nil, fmt.Errorf("category %q not found in budget", catID)
				}
			}
		} else {
			catID = ""
		}

		memo := strings.TrimSpace(req.Memo)
		if memo == "" {
			memo = ReconciliationDefaultMemo
		}

		payeeID, err := ensurePayeeTx(tx, budgetID, ReconciliationPayeeName)
		if err != nil {
			return nil, err
		}

		baseDP := CurrencyDecimalPlaces(baseCur)
		fxToBase := LookupRateToBaseTx(tx, accCur, baseCur)
		fxInt, fxScale := rateToDB(fxToBase)
		baseMinor := ConvertMinorWithRate(diffMinor, accDP, fxToBase, baseDP)

		adjustmentTxID = uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date, amount_int, amount_scale,
				quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '1000000', 6, ?, ?, ?, ?, ?, 'Reconciled', '', '', '', '', '1', 0, ?, ?, '', '')
		`, adjustmentTxID, budgetID, accountID, posID, stmtDate,
			DecimalFromInt64(diffMinor, accDP).IntString(), accDP,
			DecimalFromInt64(diffMinor, accDP).IntString(), accDP,
			DecimalFromInt64(baseMinor, baseDP).IntString(), baseDP,
			payeeID, catID, memo, fxInt, fxScale); err != nil {
			return nil, err
		}
	}

	updRes, err := tx.Exec(`
		UPDATE transactions
		SET cleared = 'Reconciled'
		WHERE budget_id = ? AND position_id = ?
		  AND date <= ?
		  AND lower(cleared) = 'cleared'
	`, budgetID, posID, stmtDate)
	if err != nil {
		return nil, err
	}
	reconciledCount := 0
	if n, err := updRes.RowsAffected(); err == nil {
		reconciledCount = int(n)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &ReconcileAccountResult{
		ReconciledCount:       reconciledCount,
		PreviousClearedMinor:  currentClearedMinor,
		StatementBalanceMinor: req.StatementBalanceMinor,
		AdjustmentMinor:       diffMinor,
		AdjustmentTxID:        adjustmentTxID,
	}, nil
}
