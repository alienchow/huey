package vault

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"huey/internal/vault/sqlcdb"
)

// smartTransferPayeeNameTx returns "Transfer : <Account>" when accountID has <= 1 position,
// or "Transfer : <Account> · <AssetCode>" when accountID holds multiple positions.
func smartTransferPayeeNameTx(q sqlQuerier, budgetID, accountID, accountName, assetCode string) string {
	var cnt int
	_ = q.QueryRow(`SELECT COUNT(*) FROM positions WHERE budget_id = ? AND account_id = ?`, budgetID, accountID).Scan(&cnt)
	if cnt > 1 && strings.TrimSpace(assetCode) != "" {
		return fmt.Sprintf("Transfer : %s · %s", accountName, assetCode)
	}
	return "Transfer : " + accountName
}

// syncAccountTransferPayeeNamesTx updates transfer payee display names for all positions in accountID
// whenever the account crosses between 1 position and multiple positions (or is renamed).
func syncAccountTransferPayeeNamesTx(tx *sql.Tx, budgetID, accountID, accountName string) error {
	list, err := sqlcdb.New(tx).ListAccountPositionCodes(context.Background(), sqlcdb.ListAccountPositionCodesParams{
		BudgetID:  budgetID,
		AccountID: accountID,
	})
	if err != nil {
		return err
	}

	multi := len(list) > 1
	for _, pc := range list {
		name := "Transfer : " + accountName
		if multi {
			name = fmt.Sprintf("Transfer : %s · %s", accountName, pc.Code)
		}
		if _, err := tx.Exec(`UPDATE payees SET name = ? WHERE budget_id = ? AND target_position_id = ?`, name, budgetID, pc.ID); err != nil {
			return err
		}
	}
	return nil
}

// resolveAccountPrimaryPositionTx returns the primary (open-first, cash-first, lowest sortable_index) position ID
// and asset metadata for accountID.
func resolveAccountPrimaryPositionTx(q sqlQuerier, budgetID, accountID string) (posID, assetID, assetCode, assetKind, quoteCur string, prec int, onBudget bool, err error) {
	var onBudgetInt int
	err = q.QueryRow(`
		SELECT p.id, a.id, a.code, a.kind, a.quote_currency, a.precision, p.on_budget
		FROM positions p
		JOIN assets a ON a.id = p.asset_id
		WHERE p.budget_id = ? AND p.account_id = ?
		ORDER BY p.hidden ASC, CASE WHEN a.kind = 'cash' THEN 0 ELSE 1 END ASC, p.sortable_index ASC, p.id ASC
		LIMIT 1
	`, budgetID, accountID).Scan(&posID, &assetID, &assetCode, &assetKind, &quoteCur, &prec, &onBudgetInt)
	onBudget = onBudgetInt != 0
	return
}

// GetPositions returns all positions in budgetID with exact integer balances, book value, and live market value.
func (v *Vault) GetPositions(budgetID string) ([]Position, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}

	ctx := context.Background()
	q := sqlcdb.New(v.db)

	baseCurrency, err := q.GetBudgetCurrency(ctx, budgetID)
	if err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	fxRates, err := LoadFXRatesMap(v.db, baseCurrency)
	if err != nil {
		return nil, err
	}

	// Single indexed pass over transactions grouped by position_id via sqlc.
	aggByPos := make(map[string]sqlcdb.GetPositionBalancesByBudgetRow)
	balRows, err := q.GetPositionBalancesByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}
	for _, br := range balRows {
		aggByPos[br.PositionID] = br
	}

	posRows, err := q.ListPositionsWithMetaByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}

	out := make([]Position, 0, len(posRows))
	for _, r := range posRows {
		p := Position{
			ID:                   r.ID,
			BudgetID:             r.BudgetID,
			AccountID:            r.AccountID,
			AccountName:          r.AccountName,
			AccountType:          r.AccountType,
			AssetID:              r.AssetID,
			AssetCode:            r.AssetCode,
			AssetName:            r.AssetName,
			AssetKind:            r.AssetKind,
			QuoteCurrency:        r.QuoteCurrency,
			Precision:            int(r.Precision),
			UnitPriceMicros:      r.UnitPriceMicros,
			OnBudget:             r.OnBudget != 0,
			InAllocation:         r.InAllocation != 0,
			AssetClassOverrideID: r.AssetClassOverrideID,
			Hidden:               r.Hidden != 0,
			SortableIndex:        r.SortableIndex,
			Note:                 r.Note,
		}
		p.EffectiveAssetClassID = p.AssetClassOverrideID
		if p.EffectiveAssetClassID == "" {
			p.EffectiveAssetClassID = r.AssetClassID
		}
		if agg, ok := aggByPos[p.ID]; ok {
			p.QuantityScaled = agg.QtyScaled
			p.ClearedQuantityScaled = agg.ClearedQtyScaled
			p.UnclearedQuantityScaled = agg.UnclearedQtyScaled
			p.Units = float64(agg.QtyScaled) / assetScaleFactor(p.Precision)
			p.BookValueBaseMinor = agg.BookBaseMinor
		}
		quoteCur := p.QuoteCurrency
		if quoteCur == "" {
			quoteCur = baseCurrency
		}
		quoteDP := CurrencyDecimalPlaces(quoteCur)
		p.MarketValueQuoteMinor = positionMarketValueQuoteMinor(p.AssetKind, p.QuantityScaled, p.Precision, p.UnitPriceMicros, quoteDP)
		fx := liveRateForCurrency(fxRates, quoteCur, baseCurrency)
		p.MarketValueBaseMinor = ConvertMinorWithRate(p.MarketValueQuoteMinor, quoteDP, fx, baseDP)
		out = append(out, p)
	}
	return out, nil
}

// CreatePosition creates a new (account_id, asset_id) position with an optional opening balance/units transaction.
func (v *Vault) CreatePosition(req CreatePositionRequest) (*Position, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	accountID := strings.TrimSpace(req.AccountID)
	assetID := strings.TrimSpace(req.AssetID)
	if budgetID == "" || accountID == "" || assetID == "" {
		return nil, fmt.Errorf("budgetId, accountId, and assetId are required")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	ctx := context.Background()
	qtx := sqlcdb.New(tx)

	accMeta, err := qtx.GetAccountNameAndType(ctx, sqlcdb.GetAccountNameAndTypeParams{ID: accountID, BudgetID: budgetID})
	if err != nil {
		return nil, fmt.Errorf("account %q not found", accountID)
	}
	accName, accType := accMeta.Name, accMeta.AccountType
	astMeta, err := qtx.GetAssetDetailForPosition(ctx, sqlcdb.GetAssetDetailForPositionParams{ID: assetID, BudgetID: budgetID})
	if err != nil {
		return nil, fmt.Errorf("asset %q not found", assetID)
	}
	assetCode, assetName, assetKind, quoteCur, assetDefClass := astMeta.Code, astMeta.Name, astMeta.Kind, astMeta.QuoteCurrency, astMeta.AssetClassID
	prec, assetPriceMicros := int(astMeta.Precision), astMeta.UnitPriceMicros

	baseCurrency, err := qtx.GetBudgetCurrency(ctx, budgetID)
	if err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if quoteCur == "" {
		quoteCur = baseCurrency
	}

	// Default in_allocation: OFF for on_budget cash, ON for off-budget cash & all securities.
	inAlloc := true
	if req.InAllocation != nil {
		inAlloc = *req.InAllocation
	} else if req.OnBudget && assetKind == AssetKindCash {
		inAlloc = false
	}
	onBInt, inAInt := int64(0), int64(0)
	if req.OnBudget {
		onBInt = 1
	}
	if inAlloc {
		inAInt = 1
	}

	sortIdx, _ := qtx.GetNextPositionSortIndex(ctx, accountID)

	posID := uuid.NewString()
	if err := qtx.InsertPosition(ctx, sqlcdb.InsertPositionParams{
		ID:                   posID,
		BudgetID:             budgetID,
		AccountID:            accountID,
		AssetID:              assetID,
		OnBudget:             onBInt,
		InAllocation:         inAInt,
		AssetClassOverrideID: strings.TrimSpace(req.AssetClassOverrideID),
		SortableIndex:        sortIdx,
		Note:                 strings.TrimSpace(req.Note),
	}); err != nil {
		return nil, err
	}

	// Update transfer payee display names for this account (e.g. if it just became multi-position).
	if err := syncAccountTransferPayeeNamesTx(tx, budgetID, accountID, accName); err != nil {
		return nil, err
	}

	var bookBaseMinor int64
	if req.OpeningQtyScaled != 0 {
		openDate := strings.TrimSpace(req.OpeningDate)
		if openDate == "" {
			openDate = time.Now().Format("2006-01-02")
		} else if !validateDateYMD(openDate) {
			return nil, fmt.Errorf("invalid openingDate %q: expected YYYY-MM-DD", openDate)
		}
		priceMicros := req.OpeningPriceMicros
		if priceMicros <= 0 {
			priceMicros = assetPriceMicros
		}
		if assetKind == AssetKindCash {
			priceMicros = 1_000_000
		}
		baseDP := CurrencyDecimalPlaces(baseCurrency)
		quoteDP := CurrencyDecimalPlaces(quoteCur)
		fxRates, err := LoadFXRatesMap(tx, baseCurrency)
		if err != nil {
			return nil, err
		}
		fx := liveRateForCurrency(fxRates, quoteCur, baseCurrency)
		quoteMinor := positionMarketValueQuoteMinor(assetKind, req.OpeningQtyScaled, prec, priceMicros, quoteDP)
		bookBaseMinor = ConvertMinorWithRate(quoteMinor, quoteDP, fx, baseDP)

		amtMinor := int64(0)
		amtMilli := int64(0)
		txDP := prec
		if assetKind == AssetKindCash {
			amtMinor = req.OpeningQtyScaled
			amtMilli = MinorToMilli(amtMinor, prec)
		}
		catID := ""
		if req.OnBudget {
			catID = CatImmediateIncome
		}
		obPayeeID, err := ensurePayeeTx(tx, budgetID, "Opening Balance")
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
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Opening balance', 'Cleared', '', '', '', '', 1.0, ?, '', '')
		`, uuid.NewString(), budgetID, accountID, posID, openDate,
			amtMilli, amtMinor, txDP, req.OpeningQtyScaled, priceMicros,
			bookBaseMinor, baseDP, obPayeeID, catID, fx); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	effClass := strings.TrimSpace(req.AssetClassOverrideID)
	if effClass == "" {
		effClass = assetDefClass
	}
	return &Position{
		ID:                    posID,
		BudgetID:              budgetID,
		AccountID:             accountID,
		AccountName:           accName,
		AccountType:           accType,
		AssetID:               assetID,
		AssetCode:             assetCode,
		AssetName:             assetName,
		AssetKind:             assetKind,
		QuoteCurrency:         quoteCur,
		Precision:             prec,
		UnitPriceMicros:       assetPriceMicros,
		OnBudget:              req.OnBudget,
		InAllocation:          inAlloc,
		AssetClassOverrideID:  strings.TrimSpace(req.AssetClassOverrideID),
		EffectiveAssetClassID: effClass,
		SortableIndex:         sortIdx,
		Note:                  strings.TrimSpace(req.Note),
		QuantityScaled:        req.OpeningQtyScaled,
		ClearedQuantityScaled: req.OpeningQtyScaled,
		Units:                 float64(req.OpeningQtyScaled) / assetScaleFactor(prec),
		BookValueBaseMinor:    bookBaseMinor,
	}, nil
}

// syncPositionOnBudgetCategoriesTx clears stale category assignments whenever a position flips
// between on-budget and off-budget so ToBeBudgeted + TotalAvailable == Sum(OnBudget Book Value) remains exact.
func syncPositionOnBudgetCategoriesTx(tx *sql.Tx, budgetID, posID string, newOnBudget bool) error {
	if newOnBudget {
		// Off -> On: any transfer whose peer is also on-budget is now same-scope On<->On; clear categories on both legs.
		if _, err := tx.Exec(`
			UPDATE transactions SET category_id = ''
			WHERE budget_id = ? AND position_id = ? AND transfer_position_id != '' AND category_id != ?
			  AND transfer_position_id IN (SELECT id FROM positions WHERE budget_id = ? AND on_budget = 1)
		`, budgetID, posID, CatSplit, budgetID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			UPDATE transactions SET category_id = ''
			WHERE budget_id = ? AND transfer_position_id = ? AND category_id != ?
			  AND position_id IN (SELECT id FROM positions WHERE budget_id = ? AND on_budget = 1)
		`, budgetID, posID, CatSplit, budgetID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			UPDATE sub_transactions SET category_id = ''
			WHERE transfer_position_id = ?
			  AND transaction_id IN (
			      SELECT t.id FROM transactions t JOIN positions p ON p.id = t.position_id
			      WHERE t.budget_id = ? AND p.on_budget = 1
			  )
		`, posID, budgetID); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			UPDATE sub_transactions SET category_id = ''
			WHERE transfer_position_id IN (SELECT id FROM positions WHERE budget_id = ? AND on_budget = 1)
			  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ? AND position_id = ?)
		`, budgetID, budgetID, posID); err != nil {
			return err
		}
		return nil
	}
	// On -> Off: off-budget positions never carry budget categories, and transfers with other off-budget positions become Off<->Off.
	if _, err := tx.Exec(`
		UPDATE transactions SET category_id = ''
		WHERE budget_id = ? AND position_id = ? AND category_id != ?
	`, budgetID, posID, CatSplit); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions SET category_id = ''
		WHERE transaction_id IN (SELECT id FROM transactions WHERE budget_id = ? AND position_id = ?)
	`, budgetID, posID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE transactions SET category_id = ''
		WHERE budget_id = ? AND transfer_position_id = ? AND category_id != ?
		  AND position_id IN (SELECT id FROM positions WHERE budget_id = ? AND on_budget = 0)
	`, budgetID, posID, CatSplit, budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions SET category_id = ''
		WHERE transfer_position_id = ?
		  AND transaction_id IN (
		      SELECT t.id FROM transactions t JOIN positions p ON p.id = t.position_id
		      WHERE t.budget_id = ? AND p.on_budget = 0
		  )
	`, posID, budgetID); err != nil {
		return err
	}
	return nil
}

// UpdatePosition updates a position's budget/allocation/visibility flags and returns the fully valued Position.
func (v *Vault) UpdatePosition(req UpdatePositionRequest) (*Position, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	posID := strings.TrimSpace(req.PositionID)
	if budgetID == "" || posID == "" {
		return nil, fmt.Errorf("budgetId and positionId are required")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var oldOnBInt int
	if err := tx.QueryRow(`SELECT on_budget FROM positions WHERE id = ? AND budget_id = ?`, posID, budgetID).Scan(&oldOnBInt); err != nil {
		return nil, fmt.Errorf("position %q not found", posID)
	}
	oldOnBudget := oldOnBInt != 0

	var setCols []string
	var args []any
	if req.OnBudget != nil {
		vInt := 0
		if *req.OnBudget {
			vInt = 1
		}
		setCols = append(setCols, "on_budget = ?")
		args = append(args, vInt)
	}
	if req.InAllocation != nil {
		vInt := 0
		if *req.InAllocation {
			vInt = 1
		}
		setCols = append(setCols, "in_allocation = ?")
		args = append(args, vInt)
	}
	if req.AssetClassOverrideID != nil {
		clsID := strings.TrimSpace(*req.AssetClassOverrideID)
		if clsID != "" {
			var one int
			if err := tx.QueryRow(`SELECT 1 FROM asset_classes WHERE id = ? AND budget_id = ?`, clsID, budgetID).Scan(&one); err != nil {
				return nil, fmt.Errorf("assetClassOverrideId %q not found in budget", clsID)
			}
		}
		setCols = append(setCols, "asset_class_override_id = ?")
		args = append(args, clsID)
	}
	if req.Hidden != nil {
		vInt := 0
		if *req.Hidden {
			vInt = 1
		}
		setCols = append(setCols, "hidden = ?")
		args = append(args, vInt)
	}
	if req.SortableIndex != nil {
		setCols = append(setCols, "sortable_index = ?")
		args = append(args, *req.SortableIndex)
	}
	if req.Note != nil {
		setCols = append(setCols, "note = ?")
		args = append(args, strings.TrimSpace(*req.Note))
	}
	if len(setCols) > 0 {
		args = append(args, posID, budgetID)
		if _, err := tx.Exec(`UPDATE positions SET `+strings.Join(setCols, ", ")+` WHERE id = ? AND budget_id = ?`, args...); err != nil { //nolint:gosec // parameterized placeholders only
			return nil, err
		}
	}
	if req.OnBudget != nil && *req.OnBudget != oldOnBudget {
		if err := syncPositionOnBudgetCategoriesTx(tx, budgetID, posID, *req.OnBudget); err != nil {
			return nil, err
		}
	}

	ctx := context.Background()
	qtx := sqlcdb.New(tx)

	baseCurrency, err := qtx.GetBudgetCurrency(ctx, budgetID)
	if err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	fxRates, err := LoadFXRatesMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}

	r, err := qtx.GetPositionWithMetaByID(ctx, sqlcdb.GetPositionWithMetaByIDParams{ID: posID, BudgetID: budgetID})
	if err != nil {
		return nil, err
	}
	p := Position{
		ID:                   r.ID,
		BudgetID:             r.BudgetID,
		AccountID:            r.AccountID,
		AccountName:          r.AccountName,
		AccountType:          r.AccountType,
		AssetID:              r.AssetID,
		AssetCode:            r.AssetCode,
		AssetName:            r.AssetName,
		AssetKind:            r.AssetKind,
		QuoteCurrency:        r.QuoteCurrency,
		Precision:            int(r.Precision),
		UnitPriceMicros:      r.UnitPriceMicros,
		OnBudget:             r.OnBudget != 0,
		InAllocation:         r.InAllocation != 0,
		AssetClassOverrideID: r.AssetClassOverrideID,
		Hidden:               r.Hidden != 0,
		SortableIndex:        r.SortableIndex,
		Note:                 r.Note,
	}
	p.EffectiveAssetClassID = p.AssetClassOverrideID
	if p.EffectiveAssetClassID == "" {
		p.EffectiveAssetClassID = r.AssetClassID
	}
	bal, err := qtx.GetPositionBalancesByID(ctx, sqlcdb.GetPositionBalancesByIDParams{BudgetID: budgetID, PositionID: posID})
	if err != nil {
		return nil, err
	}
	p.QuantityScaled = bal.QtyScaled
	p.ClearedQuantityScaled = bal.ClearedQtyScaled
	p.UnclearedQuantityScaled = bal.UnclearedQtyScaled
	p.BookValueBaseMinor = bal.BookBaseMinor
	p.Units = float64(p.QuantityScaled) / assetScaleFactor(p.Precision)
	quoteCur := p.QuoteCurrency
	if quoteCur == "" {
		quoteCur = baseCurrency
	}
	quoteDP := CurrencyDecimalPlaces(quoteCur)
	p.MarketValueQuoteMinor = positionMarketValueQuoteMinor(p.AssetKind, p.QuantityScaled, p.Precision, p.UnitPriceMicros, quoteDP)
	fx := liveRateForCurrency(fxRates, quoteCur, baseCurrency)
	p.MarketValueBaseMinor = ConvertMinorWithRate(p.MarketValueQuoteMinor, quoteDP, fx, baseDP)

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &p, nil
}

// DeletePosition removes a position and its transactions atomically.
func (v *Vault) DeletePosition(budgetID, positionID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID, positionID = strings.TrimSpace(budgetID), strings.TrimSpace(positionID)
	if budgetID == "" || positionID == "" {
		return fmt.Errorf("budgetId and positionId are required")
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deletePositionTx(tx, budgetID, positionID); err != nil {
		return err
	}
	return tx.Commit()
}

// deletePositionTx removes a position, its transactions, scheduled rows, and transfer payee, unlinking paired legs.
func deletePositionTx(tx *sql.Tx, budgetID, positionID string) error {
	var accID, accName string
	if err := tx.QueryRow(`
		SELECT p.account_id, a.name
		FROM positions p
		JOIN accounts a ON a.id = p.account_id
		WHERE p.id = ? AND p.budget_id = ?
	`, positionID, budgetID).Scan(&accID, &accName); err != nil {
		return fmt.Errorf("position %q not found", positionID)
	}

	// Unlink any counter-legs (and split sub-legs) pointing to this position.
	if _, err := tx.Exec(`
		UPDATE transactions
		SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
		WHERE budget_id = ? AND transfer_position_id = ?
	`, budgetID, positionID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		UPDATE sub_transactions
		SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
		WHERE transfer_position_id = ?
		  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, positionID, budgetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM transactions WHERE budget_id = ? AND position_id = ?`, budgetID, positionID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM scheduled_transactions WHERE budget_id = ? AND position_id = ?`, budgetID, positionID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE payees SET target_account_id = '', target_position_id = '' WHERE budget_id = ? AND target_position_id = ?`, budgetID, positionID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE import_parsers SET position_id = '' WHERE budget_id = ? AND position_id = ?`, budgetID, positionID); err != nil {
		return err
	}
	if err := sqlcdb.New(tx).DeletePositionByID(context.Background(), sqlcdb.DeletePositionByIDParams{ID: positionID, BudgetID: budgetID}); err != nil {
		return err
	}
	return syncAccountTransferPayeeNamesTx(tx, budgetID, accID, accName)
}

// ReconcilePosition reconciles a cash position (minor units) or security position (quantity_scaled):
// optionally posts a reconciliation adjustment transaction for delta != 0, and marks all Cleared rows Reconciled.
func (v *Vault) ReconcilePosition(req ReconcilePositionRequest) (*ReconcilePositionResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	posID := strings.TrimSpace(req.PositionID)
	if budgetID == "" || posID == "" {
		return nil, fmt.Errorf("budgetId and positionId are required")
	}
	stmtDate := strings.TrimSpace(req.StatementDate)
	if stmtDate == "" {
		stmtDate = time.Now().Format("2006-01-02")
	} else if !validateDateYMD(stmtDate) {
		return nil, fmt.Errorf("invalid statementDate %q: expected YYYY-MM-DD", stmtDate)
	}
	if req.StatementQtyScaled > MaxMonetaryMilliunits || req.StatementQtyScaled < -MaxMonetaryMilliunits {
		return nil, fmt.Errorf("statementQuantityScaled out of supported range")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var accID, accName, assetCode, assetKind, quoteCur string
	var prec, onBInt int
	var priceMicros int64
	if err := tx.QueryRow(`
		SELECT p.account_id, acc.name, ast.code, ast.kind, ast.quote_currency, ast.precision,
		       ast.unit_price_micros, p.on_budget
		FROM positions p
		JOIN accounts acc ON acc.id = p.account_id
		JOIN assets ast ON ast.id = p.asset_id
		WHERE p.id = ? AND p.budget_id = ?
	`, posID, budgetID).Scan(&accID, &accName, &assetCode, &assetKind, &quoteCur, &prec, &priceMicros, &onBInt); err != nil {
		return nil, fmt.Errorf("position %q not found", posID)
	}
	onBudget := onBInt != 0

	var clearedQty int64
	if err := tx.QueryRow(`
		SELECT COALESCE(SUM(quantity_scaled), 0)
		FROM transactions
		WHERE budget_id = ? AND position_id = ?
		  AND date <= ?
		  AND lower(cleared) IN ('cleared', 'reconciled')
	`, budgetID, posID, stmtDate).Scan(&clearedQty); err != nil {
		return nil, err
	}

	delta := req.StatementQtyScaled - clearedQty
	if delta != 0 && !req.CreateAdjustmentIfDif {
		return nil, fmt.Errorf("cleared balance (%d) does not match statement (%d); delta=%d", clearedQty, req.StatementQtyScaled, delta)
	}

	var adjTx *Transaction
	if delta != 0 {
		var baseCurrency string
		_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
		if baseCurrency == "" {
			baseCurrency = "USD"
		}
		if quoteCur == "" {
			quoteCur = baseCurrency
		}
		baseDP := CurrencyDecimalPlaces(baseCurrency)
		quoteDP := CurrencyDecimalPlaces(quoteCur)
		fxRates, err := LoadFXRatesMap(tx, baseCurrency)
		if err != nil {
			return nil, err
		}
		fx := liveRateForCurrency(fxRates, quoteCur, baseCurrency)
		quoteMinor := positionMarketValueQuoteMinor(assetKind, delta, prec, priceMicros, quoteDP)
		baseMinor := ConvertMinorWithRate(quoteMinor, quoteDP, fx, baseDP)

		amtMinor := int64(0)
		amtMilli := int64(0)
		if assetKind == AssetKindCash {
			amtMinor = delta
			amtMilli = MinorToMilli(delta, prec)
			priceMicros = 1_000_000
		}
		catID := ""
		if onBudget {
			catID = strings.TrimSpace(req.CategoryID)
			if catID == "" {
				catID = CatImmediateIncome
			} else if catID == CatSplit {
				return nil, fmt.Errorf("reconciliation adjustment cannot use Split category")
			} else if catID != CatImmediateIncome && catID != CatDeferredIncome {
				var exists int
				if err := tx.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, catID, budgetID).Scan(&exists); err != nil {
					return nil, fmt.Errorf("category %q not found in budget", catID)
				}
			}
		}
		memo := strings.TrimSpace(req.Memo)
		if memo == "" {
			memo = "Reconciliation balance adjustment"
		}
		payeeID, err := ensurePayeeTx(tx, budgetID, "Reconciliation Balance Adjustment")
		if err != nil {
			return nil, err
		}
		adjID := uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date,
				amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
				base_amount_minor, base_decimal_places, payee_id, category_id, memo,
				cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate, fx_rate, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Reconciled', '', '', '', '', 1.0, ?, '', '')
		`, adjID, budgetID, accID, posID, stmtDate,
			amtMilli, amtMinor, prec, delta, priceMicros,
			baseMinor, baseDP, payeeID, catID, memo, fx); err != nil {
			return nil, err
		}
		adjTx = &Transaction{
			ID: adjID, BudgetID: budgetID, AccountID: accID, AccountName: accName,
			PositionID: posID, AssetCode: assetCode, AssetKind: assetKind, AssetPrecision: prec,
			Date: stmtDate, Amount: amtMilli, AmountMinor: amtMinor, DecimalPlaces: prec,
			QuantityScaled: delta, UnitPriceMicros: priceMicros,
			BaseAmountMinor: baseMinor, BaseDecimalPlaces: baseDP,
			PayeeID: payeeID, PayeeName: "Reconciliation Balance Adjustment",
			CategoryID: catID, Memo: memo, Cleared: "Reconciled", FXRate: fx,
		}
	}

	res, err := tx.Exec(`
		UPDATE transactions SET cleared = 'Reconciled'
		WHERE budget_id = ? AND position_id = ?
		  AND date <= ?
		  AND lower(cleared) = 'cleared'
	`, budgetID, posID, stmtDate)
	if err != nil {
		return nil, err
	}
	reconciledCnt, _ := res.RowsAffected()

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &ReconcilePositionResult{
		PositionID:      posID,
		ReconciledCount: int(reconciledCnt),
		DeltaQtyScaled:  delta,
		AdjustmentTx:    adjTx,
	}, nil
}

// RevaluePositionToMarket posts a quantity_scaled=0 realization transaction for an on_budget non-cash
// position so BookValueBase matches MarketValueBase and the gain/loss flows cleanly into ToBeBudgeted.
func (v *Vault) RevaluePositionToMarket(budgetID, positionID, date string) (*Transaction, error) {
	return v.RevaluePositionToMarketWithMemo(budgetID, positionID, date, "")
}

// RevaluePositionToMarketWithMemo is RevaluePositionToMarket with an optional custom memo.
func (v *Vault) RevaluePositionToMarketWithMemo(budgetID, positionID, date, memo string) (*Transaction, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID, positionID = strings.TrimSpace(budgetID), strings.TrimSpace(positionID)
	if budgetID == "" || positionID == "" {
		return nil, fmt.Errorf("budgetId and positionId are required")
	}
	date = strings.TrimSpace(date)
	if date == "" {
		date = time.Now().Format("2006-01-02")
	} else if !validateDateYMD(date) {
		return nil, fmt.Errorf("invalid date %q: expected YYYY-MM-DD", date)
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var accID, accName, assetCode, assetKind, quoteCur string
	var prec, onBInt int
	var priceMicros int64
	if err := tx.QueryRow(`
		SELECT p.account_id, acc.name, ast.code, ast.kind, ast.quote_currency, ast.precision,
		       ast.unit_price_micros, p.on_budget
		FROM positions p
		JOIN accounts acc ON acc.id = p.account_id
		JOIN assets ast ON ast.id = p.asset_id
		WHERE p.id = ? AND p.budget_id = ?
	`, positionID, budgetID).Scan(&accID, &accName, &assetCode, &assetKind, &quoteCur, &prec, &priceMicros, &onBInt); err != nil {
		return nil, fmt.Errorf("position %q not found", positionID)
	}
	if onBInt == 0 {
		return nil, fmt.Errorf("position %q is off-budget; Revalue to Market applies to on-budget positions only", positionID)
	}
	if assetKind == AssetKindCash {
		return nil, fmt.Errorf("position %q is a cash position; Revalue to Market applies to non-cash positions only", positionID)
	}

	var baseCurrency string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	if quoteCur == "" {
		quoteCur = baseCurrency
	}
	baseDP := CurrencyDecimalPlaces(baseCurrency)
	quoteDP := CurrencyDecimalPlaces(quoteCur)
	fxRates, err := LoadFXRatesMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}
	fx := liveRateForCurrency(fxRates, quoteCur, baseCurrency)

	var qtyScaled, bookBaseMinor int64
	if err := tx.QueryRow(`
		SELECT COALESCE(SUM(quantity_scaled), 0), COALESCE(SUM(base_amount_minor), 0)
		FROM transactions
		WHERE budget_id = ? AND position_id = ?
	`, budgetID, positionID).Scan(&qtyScaled, &bookBaseMinor); err != nil {
		return nil, err
	}

	quoteMinor := positionMarketValueQuoteMinor(assetKind, qtyScaled, prec, priceMicros, quoteDP)
	marketBaseMinor := ConvertMinorWithRate(quoteMinor, quoteDP, fx, baseDP)
	deltaBaseMinor := marketBaseMinor - bookBaseMinor
	if deltaBaseMinor == 0 {
		return nil, nil
	}

	memo = strings.TrimSpace(memo)
	if memo == "" {
		memo = "Revalue to market"
	}
	payeeID, err := ensurePayeeTx(tx, budgetID, "Market Revaluation")
	if err != nil {
		return nil, err
	}
	txID := uuid.NewString()
	if _, err := tx.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date,
			amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
			base_amount_minor, base_decimal_places, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate, fx_rate, external_id, matched_tx_id
		) VALUES (?, ?, ?, ?, ?, 0, 0, ?, 0, ?, ?, ?, ?, ?, ?, 'Cleared', '', '', '', '', 1.0, ?, '', '')
	`, txID, budgetID, accID, positionID, date,
		prec, priceMicros, deltaBaseMinor, baseDP, payeeID, CatImmediateIncome, memo, fx); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &Transaction{
		ID: txID, BudgetID: budgetID, AccountID: accID, AccountName: accName,
		PositionID: positionID, AssetCode: assetCode, AssetKind: assetKind, AssetPrecision: prec,
		Date: date, QuantityScaled: 0, UnitPriceMicros: priceMicros,
		BaseAmountMinor: deltaBaseMinor, BaseDecimalPlaces: baseDP,
		PayeeID: payeeID, PayeeName: "Market Revaluation",
		CategoryID: CatImmediateIncome, CategoryName: "Income: Available This Month",
		Memo: memo, Cleared: "Cleared", FXRate: fx,
	}, nil
}
