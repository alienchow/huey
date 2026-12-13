package vault

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CreateTradeOrConvert atomically creates a unified 2-leg Transfer, FX Conversion, or Buy/Sell Trade
// between FromPositionID and ToPositionID, with an optional brokerage fee split line on the cash leg.
func (v *Vault) CreateTradeOrConvert(req TradeOrConvertRequest) (*TradeOrConvertResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	fromPosID := strings.TrimSpace(req.FromPositionID)
	toPosID := strings.TrimSpace(req.ToPositionID)
	if budgetID == "" || fromPosID == "" || toPosID == "" {
		return nil, fmt.Errorf("budgetId, fromPositionId, and toPositionId are required")
	}
	if fromPosID == toPosID {
		return nil, fmt.Errorf("fromPositionId and toPositionId must be different")
	}
	hasFromDec := strings.TrimSpace(req.FromUnitsDecimal) != ""
	hasToDec := strings.TrimSpace(req.ToUnitsDecimal) != ""
	hasFeeDec := strings.TrimSpace(req.FeeDecimal) != ""
	if !hasFromDec && req.FromQuantityScaled <= 0 {
		return nil, fmt.Errorf("fromQuantityScaled and toQuantityScaled must be positive")
	}
	if !hasToDec && req.ToQuantityScaled <= 0 {
		return nil, fmt.Errorf("fromQuantityScaled and toQuantityScaled must be positive")
	}
	if !hasFeeDec && req.FeeQuantityScaled < 0 {
		return nil, fmt.Errorf("feeQuantityScaled cannot be negative")
	}
	if req.FeeMinor == 0 && req.FeeQuantityScaled > 0 {
		req.FeeMinor = req.FeeQuantityScaled
	}
	if (!hasFromDec && req.FromQuantityScaled > MaxMonetaryMilliunits) ||
		(!hasToDec && req.ToQuantityScaled > MaxMonetaryMilliunits) ||
		(!hasFeeDec && req.FeeMinor > MaxMonetaryMilliunits) {
		return nil, fmt.Errorf("trade quantity or fee exceeds maximum allowed range")
	}
	if !hasFeeDec && req.FeeMinor < 0 {
		return nil, fmt.Errorf("feeMinor cannot be negative")
	}
	date := strings.TrimSpace(req.Date)
	if date == "" {
		date = time.Now().Format("2006-01-02")
	} else if !validateDateYMD(date) {
		return nil, fmt.Errorf("invalid date %q: expected YYYY-MM-DD", date)
	}
	cleared := strings.TrimSpace(req.Cleared)
	if cleared == "" {
		cleared = "Cleared"
	} else if cleared != "Uncleared" && cleared != "Cleared" && cleared != "Reconciled" {
		return nil, fmt.Errorf("invalid cleared status %q", cleared)
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	type posInfo struct {
		posID, accID, accName, assetID, code, kind, quoteCur string
		prec                                                 int
		onBudget                                             bool
		priceDec                                             Decimal
		priceMicros                                          int64
	}
	loadPos := func(pid string) (posInfo, error) {
		var p posInfo
		var onB, priceScale int
		var priceInt string
		err := tx.QueryRow(`
			SELECT p.id, p.account_id, acc.name, p.asset_id, ast.code, ast.kind,
			       ast.quote_currency, ast.precision, p.on_budget, ast.unit_price_int, ast.unit_price_scale
			FROM positions p
			JOIN accounts acc ON acc.id = p.account_id
			JOIN assets ast ON ast.id = p.asset_id
			WHERE p.id = ? AND p.budget_id = ?
		`, pid, budgetID).Scan(&p.posID, &p.accID, &p.accName, &p.assetID, &p.code, &p.kind, &p.quoteCur, &p.prec, &onB, &priceInt, &priceScale)
		p.onBudget = onB != 0
		p.priceDec = MustDecimalFromDB(priceInt, priceScale)
		p.priceMicros = p.priceDec.Int64AtScale(6)
		return p, err
	}

	fromPos, err := loadPos(fromPosID)
	if err != nil {
		return nil, fmt.Errorf("fromPosition %q not found: %w", fromPosID, err)
	}
	toPos, err := loadPos(toPosID)
	if err != nil {
		return nil, fmt.Errorf("toPosition %q not found: %w", toPosID, err)
	}

	// Parse exact Decimal quantities (supporting up to 24 decimal places without int64 overflow).
	var fromQtyDec, toQtyDec, feeDec Decimal
	if hasFromDec {
		parsed, perr := ParseDecimal(req.FromUnitsDecimal)
		if perr != nil || !parsed.IsPos() {
			return nil, fmt.Errorf("fromUnitsDecimal must be a positive decimal")
		}
		fromQtyDec = parsed.Rescale(fromPos.prec)
	} else {
		fromQtyDec = DecimalFromInt64(req.FromQuantityScaled, fromPos.prec)
	}
	if hasToDec {
		parsed, perr := ParseDecimal(req.ToUnitsDecimal)
		if perr != nil || !parsed.IsPos() {
			return nil, fmt.Errorf("toUnitsDecimal must be a positive decimal")
		}
		toQtyDec = parsed.Rescale(toPos.prec)
	} else {
		toQtyDec = DecimalFromInt64(req.ToQuantityScaled, toPos.prec)
	}
	if hasFeeDec {
		parsed, perr := ParseDecimal(req.FeeDecimal)
		if perr != nil || parsed.IsNeg() {
			return nil, fmt.Errorf("feeDecimal must be a non-negative decimal")
		}
		feeDec = parsed.Rescale(fromPos.prec)
		req.FeeMinor = feeDec.Int64AtScale(fromPos.prec)
	} else {
		feeDec = DecimalFromInt64(req.FeeMinor, fromPos.prec)
	}

	var baseCurrency string
	if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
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

	fromQuoteCur := fromPos.quoteCur
	if fromQuoteCur == "" {
		fromQuoteCur = baseCurrency
	}
	toQuoteCur := toPos.quoteCur
	if toQuoteCur == "" {
		toQuoteCur = baseCurrency
	}
	fromFXDec := liveRateForCurrencyDecimal(fxRatesDec, fromQuoteCur, baseCurrency)
	toFXDec := liveRateForCurrencyDecimal(fxRatesDec, toQuoteCur, baseCurrency)
	fromFX := fromFXDec.Float64()
	toFX := toFXDec.Float64()
	fromQuoteDP := CurrencyDecimalPlaces(fromQuoteCur)

	// Determine exact implied unit price when trading between cash and security.
	fromUnitPriceDec := fromPos.priceDec
	toUnitPriceDec := toPos.priceDec
	onePrice := DecimalFromInt64(1_000_000, 6)
	var snapshotAssetID, snapshotQuoteCur string
	var snapshotPriceDec Decimal
	if fromPos.kind == AssetKindCash && toPos.kind == AssetKindSecurity {
		fromUnitPriceDec = onePrice
		if implied, derr := fromQtyDec.Div(toQtyDec, DefaultRateScale); derr == nil && implied.IsPos() {
			toUnitPriceDec = implied.Normalize()
			if strings.EqualFold(fromPos.code, toQuoteCur) {
				snapshotAssetID = toPos.assetID
				snapshotQuoteCur = toQuoteCur
				snapshotPriceDec = toUnitPriceDec
			}
		}
	} else if fromPos.kind == AssetKindSecurity && toPos.kind == AssetKindCash {
		toUnitPriceDec = onePrice
		if implied, derr := toQtyDec.Div(fromQtyDec, DefaultRateScale); derr == nil && implied.IsPos() {
			fromUnitPriceDec = implied.Normalize()
			if strings.EqualFold(toPos.code, fromQuoteCur) {
				snapshotAssetID = fromPos.assetID
				snapshotQuoteCur = fromQuoteCur
				snapshotPriceDec = fromUnitPriceDec
			}
		}
	} else if fromPos.kind == AssetKindCash && toPos.kind == AssetKindCash {
		fromUnitPriceDec = onePrice
		toUnitPriceDec = onePrice
	}
	fromUnitPrice := fromUnitPriceDec.Int64AtScale(6)
	toUnitPrice := toUnitPriceDec.Int64AtScale(6)

	// Compute frozen base_amount_minor for both legs.
	// When moving between On-Budget positions (e.g. Checking SGD -> CashFund MMF), base_amount_minor transfers 1:1
	// so ToBeBudgeted + TotalAvailable == Sum(BookValueBase of on_budget positions) remains exact.
	var fromBaseMinor, toBaseMinor int64
	if fromPos.kind == AssetKindCash {
		fromBaseMinor = -ConvertDecimalWithFX(fromQtyDec, fromFXDec, baseDP).Int64AtScale(baseDP)
		toBaseMinor = -fromBaseMinor
	} else if toPos.kind == AssetKindCash {
		toBaseMinor = ConvertDecimalWithFX(toQtyDec, toFXDec, baseDP).Int64AtScale(baseDP)
		fromBaseMinor = -toBaseMinor
	} else {
		qMinor := positionMarketValueQuoteMinorDec(fromPos.kind, fromQtyDec, fromUnitPriceDec, fromQuoteDP)
		fromBaseMinor = -ConvertDecimalWithFX(DecimalFromInt64(qMinor, fromQuoteDP), fromFXDec, baseDP).Int64AtScale(baseDP)
		toBaseMinor = -fromBaseMinor
	}

	validateTradeCat := func(cid string) error {
		if cid == "" {
			return nil
		}
		if cid == CatSplit {
			return fmt.Errorf("trade cannot use Split category")
		}
		if cid == CatImmediateIncome || cid == CatDeferredIncome {
			return nil
		}
		var exists int
		if err := tx.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, cid, budgetID).Scan(&exists); err != nil {
			return fmt.Errorf("category %q not found in budget", cid)
		}
		return nil
	}

	// Category placement rules: only cross-scope On<->Off transfers take a budget category.
	fromCatID, toCatID := "", ""
	switch {
	case fromPos.onBudget && !toPos.onBudget:
		fromCatID = strings.TrimSpace(req.CategoryID)
	case !fromPos.onBudget && toPos.onBudget:
		toCatID = strings.TrimSpace(req.CategoryID)
	}
	if err := validateTradeCat(fromCatID); err != nil {
		return nil, err
	}
	if err := validateTradeCat(toCatID); err != nil {
		return nil, err
	}

	fromPayeeName := smartTransferPayeeNameTx(tx, budgetID, toPos.accID, toPos.accName, toPos.code)
	toPayeeName := smartTransferPayeeNameTx(tx, budgetID, fromPos.accID, fromPos.accName, fromPos.code)
	fromPayeeID, err := ensurePositionTransferPayeeTx(tx, budgetID, toPos.accID, toPos.posID, fromPayeeName)
	if err != nil {
		return nil, err
	}
	toPayeeID, err := ensurePositionTransferPayeeTx(tx, budgetID, fromPos.accID, fromPos.posID, toPayeeName)
	if err != nil {
		return nil, err
	}

	fromTxID := uuid.NewString()
	toTxID := uuid.NewString()
	memo := strings.TrimSpace(req.Memo)

	// Optional fee split on the cash leg (when feeDec > 0 and fromPos is cash).
	hasFeeSplit := feeDec.IsPos() && fromPos.kind == AssetKindCash
	principalCatID := fromCatID
	fromTotalQtyDec := fromQtyDec.Neg()
	fromTotalBase := fromBaseMinor
	if hasFeeSplit {
		feeBaseMinor := -ConvertDecimalWithFX(feeDec, fromFXDec, baseDP).Int64AtScale(baseDP)
		fromTotalQtyDec = fromQtyDec.Add(feeDec).Neg().Rescale(fromPos.prec)
		fromTotalBase = fromBaseMinor + feeBaseMinor
		fromCatID = CatSplit
	}
	fromTotalQty := fromTotalQtyDec.Int64AtScale(fromPos.prec)

	fromAmtMinor, fromAmtMilli := int64(0), int64(0)
	if fromPos.kind == AssetKindCash {
		fromAmtMinor = fromTotalQty
		fromAmtMilli = MinorToMilli(fromAmtMinor, fromPos.prec)
	}
	toAmtMinor, toAmtMilli := int64(0), int64(0)
	if toPos.kind == AssetKindCash {
		toAmtMinor = toQtyDec.Int64AtScale(toPos.prec)
		toAmtMilli = MinorToMilli(toAmtMinor, toPos.prec)
	}

	fromLinkAccID, fromLinkPosID, fromLinkTxID := toPos.accID, toPos.posID, toTxID
	toLinkTxID := fromTxID
	subTransferID := ""
	if hasFeeSplit {
		subTransferID = uuid.NewString()
		fromLinkAccID, fromLinkPosID, fromLinkTxID = "", "", ""
		toLinkTxID = subTransferID
	}

	fromExchRate, toExchRate := 1.0, 1.0
	if fromPos.kind == AssetKindCash && toPos.kind == AssetKindCash && !strings.EqualFold(fromPos.code, toPos.code) {
		if r1, derr := toQtyDec.Div(fromQtyDec, DefaultRateScale); derr == nil && r1.IsPos() {
			fromExchRate = r1.Float64()
		}
		if r2, derr := fromQtyDec.Div(toQtyDec, DefaultRateScale); derr == nil && r2.IsPos() {
			toExchRate = r2.Float64()
		}
	}

	fromExInt, fromExScale := rateToDB(fromExchRate)
	if _, err := tx.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date,
			amount_int, amount_scale, quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, '', '')
	`, fromTxID, budgetID, fromPos.accID, fromPos.posID, date,
		DecimalFromInt64(fromAmtMinor, fromPos.prec).IntString(), fromPos.prec,
		fromTotalQtyDec.IntString(), fromTotalQtyDec.Scale,
		fromUnitPriceDec.IntString(), fromUnitPriceDec.Scale,
		DecimalFromInt64(fromTotalBase, baseDP).IntString(), baseDP,
		fromPayeeID, fromCatID, memo, cleared,
		fromLinkAccID, fromLinkPosID, fromLinkTxID, fromExInt, fromExScale, fromFXDec.IntString(), fromFXDec.Scale); err != nil {
		return nil, err
	}

	if hasFeeSplit {
		feeBaseMinor := -ConvertDecimalWithFX(feeDec, fromFXDec, baseDP).Int64AtScale(baseDP)
		// Sub 1: transfer principal leg (preserves principalCatID on cross-scope On-Budget -> Off-Budget buys)
		if _, err := tx.Exec(`
			INSERT INTO sub_transactions (
				id, transaction_id, category_id, amount_int, amount_scale,
				base_amount_int, base_amount_scale, memo, flag, payee_id,
				transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, transfer_amount_int, transfer_amount_scale
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, 3)
		`, subTransferID, fromTxID, principalCatID,
			fromQtyDec.Neg().IntString(), fromQtyDec.Scale,
			DecimalFromInt64(fromBaseMinor, baseDP).IntString(), baseDP,
			memo, fromPayeeID, toPos.accID, toPos.posID, toTxID,
			fromExInt, fromExScale, DecimalFromInt64(toAmtMilli, 3).IntString()); err != nil {
			return nil, err
		}
		// Sub 2: brokerage fee leg
		feeCatID := strings.TrimSpace(req.FeeCategoryID)
		if !fromPos.onBudget {
			feeCatID = ""
		} else if err := validateTradeCat(feeCatID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`
			INSERT INTO sub_transactions (
				id, transaction_id, category_id, amount_int, amount_scale,
				base_amount_int, base_amount_scale, memo, flag, payee_id,
				transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, transfer_amount_int, transfer_amount_scale
			) VALUES (?, ?, ?, ?, ?, ?, ?, 'Brokerage fee', '', '', '', '', '', '1', 0, '0', 3)
		`, uuid.NewString(), fromTxID, feeCatID,
			feeDec.Neg().IntString(), feeDec.Scale,
			DecimalFromInt64(feeBaseMinor, baseDP).IntString(), baseDP); err != nil {
			return nil, err
		}
	}

	toExInt, toExScale := rateToDB(toExchRate)
	if _, err := tx.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date,
			amount_int, amount_scale, quantity_int, quantity_scale, unit_price_int, unit_price_scale,
			base_amount_int, base_amount_scale, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, '', '')
	`, toTxID, budgetID, toPos.accID, toPos.posID, date,
		DecimalFromInt64(toAmtMinor, toPos.prec).IntString(), toPos.prec,
		toQtyDec.IntString(), toQtyDec.Scale,
		toUnitPriceDec.IntString(), toUnitPriceDec.Scale,
		DecimalFromInt64(toBaseMinor, baseDP).IntString(), baseDP,
		toPayeeID, toCatID, memo, cleared,
		fromPos.accID, fromPos.posID, toLinkTxID, toExInt, toExScale, toFXDec.IntString(), toFXDec.Scale); err != nil {
		return nil, err
	}

	// Upsert dated asset_prices snapshot from trade unit price.
	if snapshotAssetID != "" && snapshotPriceDec.IsPos() {
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
			VALUES (?, ?, ?, ?, '0', 0, ?, 'trade', ?)
		`, snapshotAssetID, date, snapshotPriceDec.IntString(), snapshotPriceDec.ScaleInt(), snapshotQuoteCur, now); err != nil {
			return nil, err
		}
		var maxDate string
		_ = tx.QueryRow(`SELECT COALESCE(MAX(date), '') FROM asset_prices WHERE asset_id = ?`, snapshotAssetID).Scan(&maxDate)
		if date >= maxDate {
			_, _ = tx.Exec(`UPDATE assets SET unit_price_int = ?, unit_price_scale = ?, price_updated_at = ? WHERE id = ?`,
				snapshotPriceDec.IntString(), snapshotPriceDec.ScaleInt(), now, snapshotAssetID)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &TradeOrConvertResult{
		FromTx: &Transaction{
			ID: fromTxID, BudgetID: budgetID, AccountID: fromPos.accID, AccountName: fromPos.accName,
			PositionID: fromPos.posID, AssetID: fromPos.assetID, AssetCode: fromPos.code, AssetKind: fromPos.kind, AssetPrecision: fromPos.prec,
			Date: date, Amount: fromAmtMilli, AmountMinor: fromAmtMinor, DecimalPlaces: fromPos.prec,
			QuantityScaled: fromTotalQty, QuantityDecimal: fromTotalQtyDec.TrimString(), UnitPriceMicros: fromUnitPrice, UnitPriceDecimal: fromUnitPriceDec.TrimString(),
			BaseAmountMinor: fromTotalBase, BaseDecimalPlaces: baseDP,
			PayeeID: fromPayeeID, PayeeName: fromPayeeName, CategoryID: fromCatID,
			Memo: memo, Cleared: cleared, TransferAccountID: fromLinkAccID, TransferPositionID: fromLinkPosID, TransferTxID: fromLinkTxID, ExchangeRate: fromExchRate, FXRate: fromFX,
		},
		ToTx: &Transaction{
			ID: toTxID, BudgetID: budgetID, AccountID: toPos.accID, AccountName: toPos.accName,
			PositionID: toPos.posID, AssetID: toPos.assetID, AssetCode: toPos.code, AssetKind: toPos.kind, AssetPrecision: toPos.prec,
			Date: date, Amount: toAmtMilli, AmountMinor: toAmtMinor, DecimalPlaces: toPos.prec,
			QuantityScaled: toQtyDec.Int64AtScale(toPos.prec), QuantityDecimal: toQtyDec.TrimString(), UnitPriceMicros: toUnitPrice, UnitPriceDecimal: toUnitPriceDec.TrimString(),
			BaseAmountMinor: toBaseMinor, BaseDecimalPlaces: baseDP,
			PayeeID: toPayeeID, PayeeName: toPayeeName, CategoryID: toCatID,
			Memo: memo, Cleared: cleared, TransferAccountID: fromPos.accID, TransferPositionID: fromPos.posID, TransferTxID: toLinkTxID, ExchangeRate: toExchRate, FXRate: toFX,
		},
	}, nil
}
