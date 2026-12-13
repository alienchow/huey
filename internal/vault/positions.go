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
	fxRatesDec, err := LoadFXRatesDecimalMap(v.db, baseCurrency)
	if err != nil {
		return nil, err
	}

	// Single covering-index pass over transactions aggregated in exact Decimal arithmetic.
	type posAgg struct {
		qty       Decimal
		cleared   Decimal
		uncleared Decimal
		bookBase  Decimal
	}
	aggByPos := make(map[string]*posAgg)
	balRows, err := q.ListPositionTxRowsByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}
	for _, br := range balRows {
		agg := aggByPos[br.PositionID]
		if agg == nil {
			agg = &posAgg{}
			aggByPos[br.PositionID] = agg
		}
		qd := MustDecimalFromDB(br.QuantityInt, int(br.QuantityScale))
		bd := MustDecimalFromDB(br.BaseAmountInt, int(br.BaseAmountScale))
		agg.qty = agg.qty.Add(qd)
		if br.Cleared == "Cleared" || br.Cleared == "Reconciled" {
			agg.cleared = agg.cleared.Add(qd)
		} else {
			agg.uncleared = agg.uncleared.Add(qd)
		}
		agg.bookBase = agg.bookBase.Add(bd)
	}

	posRows, err := q.ListPositionsWithMetaByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}

	out := make([]Position, 0, len(posRows))
	for _, r := range posRows {
		unitPriceDec := MustDecimalFromDB(r.UnitPriceInt, int(r.UnitPriceScale))
		p := Position{
			ID:                    r.ID,
			BudgetID:              r.BudgetID,
			AccountID:             r.AccountID,
			AccountName:           r.AccountName,
			AccountType:           r.AccountType,
			AssetID:               r.AssetID,
			AssetCode:             r.AssetCode,
			AssetName:             r.AssetName,
			AssetKind:             r.AssetKind,
			QuoteCurrency:         r.QuoteCurrency,
			Precision:             int(r.Precision),
			UnitPriceMicros:       unitPriceDec.Int64AtScale(6),
			UnitPriceDecimal:      unitPriceDec.TrimString(),
			OnBudget:              r.OnBudget != 0,
			InAllocation:          true,
			EffectiveAssetClassID: r.AssetClassID,
			Hidden:                r.Hidden != 0,
			SortableIndex:         r.SortableIndex,
			Note:                  r.Note,
		}
		qtyDec := ZeroDecimal(p.Precision)
		if agg, ok := aggByPos[p.ID]; ok {
			qtyDec = agg.qty.Rescale(p.Precision)
			p.QuantityScaled = qtyDec.Int64AtScale(p.Precision)
			p.ClearedQuantityScaled = agg.cleared.Int64AtScale(p.Precision)
			p.UnclearedQuantityScaled = agg.uncleared.Int64AtScale(p.Precision)
			p.Units = qtyDec.Float64()
			p.UnitsDecimal = qtyDec.TrimString()
			p.BookValueBaseMinor = agg.bookBase.Int64AtScale(baseDP)
		} else {
			p.UnitsDecimal = "0"
		}
		quoteCur := p.QuoteCurrency
		if quoteCur == "" {
			quoteCur = baseCurrency
		}
		quoteDP := CurrencyDecimalPlaces(quoteCur)
		var quoteValDec Decimal
		if p.AssetKind == AssetKindCash {
			quoteValDec = qtyDec.Rescale(quoteDP)
		} else {
			quoteValDec = qtyDec.Mul(unitPriceDec).Rescale(quoteDP)
		}
		fxDec := liveRateForCurrencyDecimal(fxRatesDec, quoteCur, baseCurrency)
		baseValDec := ConvertDecimalWithFX(quoteValDec, fxDec, baseDP)
		p.MarketValueQuoteMinor = quoteValDec.Int64AtScale(quoteDP)
		p.MarketValueBaseMinor = baseValDec.Int64AtScale(baseDP)
		p.MarketValueQuoteDecimal = quoteValDec.String()
		p.MarketValueBaseDecimal = baseValDec.String()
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
	prec := int(astMeta.Precision)
	assetPriceDec := MustDecimalFromDB(astMeta.UnitPriceInt, int(astMeta.UnitPriceScale))
	assetPriceMicros := assetPriceDec.Int64AtScale(6)

	baseCurrency, err := qtx.GetBudgetCurrency(ctx, budgetID)
	if err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if quoteCur == "" {
		quoteCur = baseCurrency
	}

	onBInt := int64(0)
	if req.OnBudget {
		onBInt = 1
	}

	sortIdx, _ := qtx.GetNextPositionSortIndex(ctx, accountID)

	posID := uuid.NewString()
	if err := qtx.InsertPosition(ctx, sqlcdb.InsertPositionParams{
		ID:            posID,
		BudgetID:      budgetID,
		AccountID:     accountID,
		AssetID:       assetID,
		OnBudget:      onBInt,
		SortableIndex: sortIdx,
		Note:          strings.TrimSpace(req.Note),
	}); err != nil {
		return nil, err
	}

	// Update transfer payee display names for this account (e.g. if it just became multi-position).
	if err := syncAccountTransferPayeeNamesTx(tx, budgetID, accountID, accName); err != nil {
		return nil, err
	}

	openQtyDec := DecimalFromInt64(req.OpeningQtyScaled, prec)
	if strings.TrimSpace(req.OpeningUnitsDecimal) != "" {
		parsedQty, qerr := ParseDecimal(req.OpeningUnitsDecimal)
		if qerr != nil {
			return nil, fmt.Errorf("invalid openingUnitsDecimal %q: %w", req.OpeningUnitsDecimal, qerr)
		}
		openQtyDec = parsedQty.Rescale(prec)
	}

	var bookBaseMinor int64
	if !openQtyDec.IsZero() {
		openDate := strings.TrimSpace(req.OpeningDate)
		if openDate == "" {
			openDate = time.Now().Format("2006-01-02")
		} else if !validateDateYMD(openDate) {
			return nil, fmt.Errorf("invalid openingDate %q: expected YYYY-MM-DD", openDate)
		}
		priceDec := assetPriceDec
		if strings.TrimSpace(req.OpeningUnitPriceDecimal) != "" {
			parsedPrice, perr := ParseDecimal(req.OpeningUnitPriceDecimal)
			if perr != nil || parsedPrice.IsNeg() {
				return nil, fmt.Errorf("invalid openingUnitPriceDecimal %q", req.OpeningUnitPriceDecimal)
			}
			priceDec = parsedPrice
		} else if req.OpeningPriceMicros > 0 {
			priceDec = DecimalFromInt64(req.OpeningPriceMicros, 6)
		}
		if assetKind == AssetKindCash {
			priceDec = DecimalFromInt64(1_000_000, 6)
		}
		baseDP := CurrencyDecimalPlaces(baseCurrency)
		quoteDP := CurrencyDecimalPlaces(quoteCur)
		fxRatesDec, err := LoadFXRatesDecimalMap(tx, baseCurrency)
		if err != nil {
			return nil, err
		}
		fxDec := liveRateForCurrencyDecimal(fxRatesDec, quoteCur, baseCurrency)
		var quoteValDec Decimal
		if assetKind == AssetKindCash {
			quoteValDec = openQtyDec.Rescale(quoteDP)
		} else {
			quoteValDec = openQtyDec.Mul(priceDec).Rescale(quoteDP)
		}
		bookBaseDec := ConvertDecimalWithFX(quoteValDec, fxDec, baseDP)
		bookBaseMinor = bookBaseDec.Int64AtScale(baseDP)

		amtDec := ZeroDecimal(prec)
		if assetKind == AssetKindCash {
			amtDec = openQtyDec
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
				amount_int, amount_scale, quantity_int, quantity_scale, unit_price_int, unit_price_scale,
				base_amount_int, base_amount_scale, payee_id, category_id, memo,
				cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Opening balance', 'Cleared', '', '', '', '', '1', 0, ?, ?, '', '')
		`, uuid.NewString(), budgetID, accountID, posID, openDate,
			amtDec.IntString(), amtDec.ScaleInt(), openQtyDec.IntString(), openQtyDec.ScaleInt(),
			priceDec.IntString(), priceDec.ScaleInt(), bookBaseDec.IntString(), bookBaseDec.ScaleInt(),
			obPayeeID, catID, fxDec.IntString(), fxDec.ScaleInt()); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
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
		UnitPriceDecimal:      assetPriceDec.TrimString(),
		OnBudget:              req.OnBudget,
		InAllocation:          true,
		EffectiveAssetClassID: assetDefClass,
		SortableIndex:         sortIdx,
		Note:                  strings.TrimSpace(req.Note),
		QuantityScaled:        openQtyDec.Int64AtScale(prec),
		ClearedQuantityScaled: openQtyDec.Int64AtScale(prec),
		Units:                 openQtyDec.Float64(),
		UnitsDecimal:          openQtyDec.TrimString(),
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
	fxRatesDec, err := LoadFXRatesDecimalMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}

	r, err := qtx.GetPositionWithMetaByID(ctx, sqlcdb.GetPositionWithMetaByIDParams{ID: posID, BudgetID: budgetID})
	if err != nil {
		return nil, err
	}
	unitPriceDec := MustDecimalFromDB(r.UnitPriceInt, int(r.UnitPriceScale))
	p := Position{
		ID:                    r.ID,
		BudgetID:              r.BudgetID,
		AccountID:             r.AccountID,
		AccountName:           r.AccountName,
		AccountType:           r.AccountType,
		AssetID:               r.AssetID,
		AssetCode:             r.AssetCode,
		AssetName:             r.AssetName,
		AssetKind:             r.AssetKind,
		QuoteCurrency:         r.QuoteCurrency,
		Precision:             int(r.Precision),
		UnitPriceMicros:       unitPriceDec.Int64AtScale(6),
		UnitPriceDecimal:      unitPriceDec.TrimString(),
		OnBudget:              r.OnBudget != 0,
		InAllocation:          true,
		EffectiveAssetClassID: r.AssetClassID,
		Hidden:                r.Hidden != 0,
		SortableIndex:         r.SortableIndex,
		Note:                  r.Note,
	}
	txRows, err := qtx.ListPositionTxRowsByID(ctx, sqlcdb.ListPositionTxRowsByIDParams{BudgetID: budgetID, PositionID: posID})
	if err != nil {
		return nil, err
	}
	qtyDec := ZeroDecimal(p.Precision)
	clearedDec := ZeroDecimal(p.Precision)
	unclearedDec := ZeroDecimal(p.Precision)
	bookBaseDec := ZeroDecimal(baseDP)
	for _, tr := range txRows {
		qd := MustDecimalFromDB(tr.QuantityInt, int(tr.QuantityScale))
		bd := MustDecimalFromDB(tr.BaseAmountInt, int(tr.BaseAmountScale))
		qtyDec = qtyDec.Add(qd)
		if tr.Cleared == "Cleared" || tr.Cleared == "Reconciled" {
			clearedDec = clearedDec.Add(qd)
		} else {
			unclearedDec = unclearedDec.Add(qd)
		}
		bookBaseDec = bookBaseDec.Add(bd)
	}
	qtyDec = qtyDec.Rescale(p.Precision)
	p.QuantityScaled = qtyDec.Int64AtScale(p.Precision)
	p.ClearedQuantityScaled = clearedDec.Int64AtScale(p.Precision)
	p.UnclearedQuantityScaled = unclearedDec.Int64AtScale(p.Precision)
	p.BookValueBaseMinor = bookBaseDec.Int64AtScale(baseDP)
	p.Units = qtyDec.Float64()
	p.UnitsDecimal = qtyDec.TrimString()
	quoteCur := p.QuoteCurrency
	if quoteCur == "" {
		quoteCur = baseCurrency
	}
	quoteDP := CurrencyDecimalPlaces(quoteCur)
	var quoteValDec Decimal
	if p.AssetKind == AssetKindCash {
		quoteValDec = qtyDec.Rescale(quoteDP)
	} else {
		quoteValDec = qtyDec.Mul(unitPriceDec).Rescale(quoteDP)
	}
	fxDec := liveRateForCurrencyDecimal(fxRatesDec, quoteCur, baseCurrency)
	baseValDec := ConvertDecimalWithFX(quoteValDec, fxDec, baseDP)
	p.MarketValueQuoteMinor = quoteValDec.Int64AtScale(quoteDP)
	p.MarketValueBaseMinor = baseValDec.Int64AtScale(baseDP)
	p.MarketValueQuoteDecimal = quoteValDec.String()
	p.MarketValueBaseDecimal = baseValDec.String()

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
	if strings.TrimSpace(req.StatementUnitsDecimal) == "" && (req.StatementQtyScaled > MaxMonetaryMilliunits || req.StatementQtyScaled < -MaxMonetaryMilliunits) {
		return nil, fmt.Errorf("statementQuantityScaled out of supported range")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var accID, accName, assetCode, assetKind, quoteCur, priceInt string
	var prec, onBInt, priceScale int
	if err := tx.QueryRow(`
		SELECT p.account_id, acc.name, ast.code, ast.kind, ast.quote_currency, ast.precision,
		       ast.unit_price_int, ast.unit_price_scale, p.on_budget
		FROM positions p
		JOIN accounts acc ON acc.id = p.account_id
		JOIN assets ast ON ast.id = p.asset_id
		WHERE p.id = ? AND p.budget_id = ?
	`, posID, budgetID).Scan(&accID, &accName, &assetCode, &assetKind, &quoteCur, &prec, &priceInt, &priceScale, &onBInt); err != nil {
		return nil, fmt.Errorf("position %q not found", posID)
	}
	onBudget := onBInt != 0
	priceDec := MustDecimalFromDB(priceInt, priceScale)
	priceMicros := priceDec.Int64AtScale(6)

	clearedDec := ZeroDecimal(prec)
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
	var stmtDec Decimal
	if strings.TrimSpace(req.StatementUnitsDecimal) != "" {
		parsed, perr := ParseDecimal(req.StatementUnitsDecimal)
		if perr != nil {
			return nil, fmt.Errorf("invalid statementUnitsDecimal %q: %w", req.StatementUnitsDecimal, perr)
		}
		stmtDec = parsed.Rescale(prec)
	} else {
		stmtDec = DecimalFromInt64(req.StatementQtyScaled, prec)
	}
	clearedDec = clearedDec.Rescale(prec)
	deltaDec := stmtDec.Sub(clearedDec).Rescale(prec)
	delta := deltaDec.Int64AtScale(prec)
	if !deltaDec.IsZero() && !req.CreateAdjustmentIfDif {
		return nil, fmt.Errorf("cleared balance (%s) does not match statement (%s); delta=%s", clearedDec.TrimString(), stmtDec.TrimString(), deltaDec.TrimString())
	}

	var adjTx *Transaction
	if !deltaDec.IsZero() {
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
		fxRatesDec, err := LoadFXRatesDecimalMap(tx, baseCurrency)
		if err != nil {
			return nil, err
		}
		fxDec := liveRateForCurrencyDecimal(fxRatesDec, quoteCur, baseCurrency)
		fx := fxDec.Float64()
		quoteMinor := positionMarketValueQuoteMinorDec(assetKind, deltaDec, priceDec, quoteDP)
		baseMinor := ConvertDecimalWithFX(DecimalFromInt64(quoteMinor, quoteDP), fxDec, baseDP).Int64AtScale(baseDP)

		amtMinor := int64(0)
		amtMilli := int64(0)
		if assetKind == AssetKindCash {
			amtMinor = delta
			amtMilli = MinorToMilli(delta, prec)
			priceMicros = 1_000_000
			priceDec = DecimalFromInt64(1_000_000, 6)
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
				amount_int, amount_scale, quantity_int, quantity_scale, unit_price_int, unit_price_scale,
				base_amount_int, base_amount_scale, payee_id, category_id, memo,
				cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Reconciled', '', '', '', '', '1', 0, ?, ?, '', '')
		`, adjID, budgetID, accID, posID, stmtDate,
			DecimalFromInt64(amtMinor, prec).IntString(), prec,
			deltaDec.IntString(), deltaDec.Scale,
			priceDec.IntString(), priceDec.Scale,
			DecimalFromInt64(baseMinor, baseDP).IntString(), baseDP,
			payeeID, catID, memo, fxDec.IntString(), fxDec.Scale); err != nil {
			return nil, err
		}
		adjTx = &Transaction{
			ID: adjID, BudgetID: budgetID, AccountID: accID, AccountName: accName,
			PositionID: posID, AssetCode: assetCode, AssetKind: assetKind, AssetPrecision: prec,
			Date: stmtDate, Amount: amtMilli, AmountMinor: amtMinor, DecimalPlaces: prec,
			QuantityScaled: delta, QuantityDecimal: deltaDec.TrimString(), UnitPriceMicros: priceMicros, UnitPriceDecimal: priceDec.TrimString(),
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
		PositionID:        posID,
		ReconciledCount:   int(reconciledCnt),
		DeltaQtyScaled:    delta,
		DeltaUnitsDecimal: deltaDec.TrimString(),
		AdjustmentTx:      adjTx,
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

	var accID, accName, assetCode, assetKind, quoteCur, priceInt string
	var prec, onBInt, priceScale int
	if err := tx.QueryRow(`
		SELECT p.account_id, acc.name, ast.code, ast.kind, ast.quote_currency, ast.precision,
		       ast.unit_price_int, ast.unit_price_scale, p.on_budget
		FROM positions p
		JOIN accounts acc ON acc.id = p.account_id
		JOIN assets ast ON ast.id = p.asset_id
		WHERE p.id = ? AND p.budget_id = ?
	`, positionID, budgetID).Scan(&accID, &accName, &assetCode, &assetKind, &quoteCur, &prec, &priceInt, &priceScale, &onBInt); err != nil {
		return nil, fmt.Errorf("position %q not found", positionID)
	}
	priceDec := MustDecimalFromDB(priceInt, priceScale)
	priceMicros := priceDec.Int64AtScale(6)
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
	fxRatesDec, err := LoadFXRatesDecimalMap(tx, baseCurrency)
	if err != nil {
		return nil, err
	}
	fxDec := liveRateForCurrencyDecimal(fxRatesDec, quoteCur, baseCurrency)
	fx := fxDec.Float64()

	qtyDec := ZeroDecimal(prec)
	bookBaseDec := ZeroDecimal(baseDP)
	tRows, err := tx.Query(`
		SELECT quantity_int, quantity_scale, base_amount_int, base_amount_scale
		FROM transactions
		WHERE budget_id = ? AND position_id = ?
	`, budgetID, positionID)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var qInt, bInt string
		var qScale, bScale int
		if err := tRows.Scan(&qInt, &qScale, &bInt, &bScale); err != nil {
			return nil, err
		}
		qtyDec = qtyDec.Add(MustDecimalFromDB(qInt, qScale))
		bookBaseDec = bookBaseDec.Add(MustDecimalFromDB(bInt, bScale))
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	_ = tRows.Close()

	quoteValDec := qtyDec.Mul(priceDec).Rescale(quoteDP)
	marketBaseDec := ConvertDecimalWithFX(quoteValDec, fxDec, baseDP)
	deltaBaseDec := marketBaseDec.Sub(bookBaseDec).Rescale(baseDP)
	deltaBaseMinor := deltaBaseDec.Int64AtScale(baseDP)
	if deltaBaseDec.IsZero() {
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
			amount_int, amount_scale, quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
		) VALUES (?, ?, ?, ?, ?, '0', ?, '0', ?, ?, ?, ?, ?, ?, ?, ?, 'Cleared', '', '', '', '', '1', 0, ?, ?, '', '')
	`, txID, budgetID, accID, positionID, date,
		prec, prec, priceDec.IntString(), priceDec.ScaleInt(), deltaBaseDec.IntString(), deltaBaseDec.ScaleInt(),
		payeeID, CatImmediateIncome, memo, fxDec.IntString(), fxDec.ScaleInt()); err != nil {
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
