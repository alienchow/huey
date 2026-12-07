package vault

import (
	"fmt"
	"math"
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
	if req.FromQuantityScaled <= 0 || req.ToQuantityScaled <= 0 {
		return nil, fmt.Errorf("fromQuantityScaled and toQuantityScaled must be positive")
	}
	if req.FeeQuantityScaled < 0 {
		return nil, fmt.Errorf("feeQuantityScaled cannot be negative")
	}
	if req.FeeMinor == 0 && req.FeeQuantityScaled > 0 {
		req.FeeMinor = req.FeeQuantityScaled
	}
	if req.FromQuantityScaled > MaxMonetaryMilliunits || req.ToQuantityScaled > MaxMonetaryMilliunits || req.FeeMinor > MaxMonetaryMilliunits {
		return nil, fmt.Errorf("trade quantity or fee exceeds maximum allowed range")
	}
	if req.FeeMinor < 0 {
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
		priceMicros                                          int64
	}
	loadPos := func(pid string) (posInfo, error) {
		var p posInfo
		var onB int
		err := tx.QueryRow(`
			SELECT p.id, p.account_id, acc.name, p.asset_id, ast.code, ast.kind,
			       ast.quote_currency, ast.precision, p.on_budget, ast.unit_price_micros
			FROM positions p
			JOIN accounts acc ON acc.id = p.account_id
			JOIN assets ast ON ast.id = p.asset_id
			WHERE p.id = ? AND p.budget_id = ?
		`, pid, budgetID).Scan(&p.posID, &p.accID, &p.accName, &p.assetID, &p.code, &p.kind, &p.quoteCur, &p.prec, &onB, &p.priceMicros)
		p.onBudget = onB != 0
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

	var baseCurrency string
	if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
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

	fromQuoteCur := fromPos.quoteCur
	if fromQuoteCur == "" {
		fromQuoteCur = baseCurrency
	}
	toQuoteCur := toPos.quoteCur
	if toQuoteCur == "" {
		toQuoteCur = baseCurrency
	}
	fromFX := liveRateForCurrency(fxRates, fromQuoteCur, baseCurrency)
	toFX := liveRateForCurrency(fxRates, toQuoteCur, baseCurrency)
	fromQuoteDP := CurrencyDecimalPlaces(fromQuoteCur)

	// Determine implied unit price when trading between cash and security.
	fromUnitPrice := fromPos.priceMicros
	toUnitPrice := toPos.priceMicros
	var snapshotAssetID, snapshotQuoteCur string
	var snapshotPriceMicros int64
	if fromPos.kind == AssetKindCash && toPos.kind == AssetKindSecurity {
		fromUnitPrice = 1_000_000
		cashMajor := float64(req.FromQuantityScaled) / assetScaleFactor(fromPos.prec)
		secUnits := float64(req.ToQuantityScaled) / assetScaleFactor(toPos.prec)
		if secUnits > 0 {
			implied := int64(math.RoundToEven((cashMajor / secUnits) * 1e6))
			if implied > 0 {
				toUnitPrice = implied
				if strings.EqualFold(fromPos.code, toQuoteCur) {
					snapshotAssetID = toPos.assetID
					snapshotQuoteCur = toQuoteCur
					snapshotPriceMicros = implied
				}
			}
		}
	} else if fromPos.kind == AssetKindSecurity && toPos.kind == AssetKindCash {
		toUnitPrice = 1_000_000
		cashMajor := float64(req.ToQuantityScaled) / assetScaleFactor(toPos.prec)
		secUnits := float64(req.FromQuantityScaled) / assetScaleFactor(fromPos.prec)
		if secUnits > 0 {
			implied := int64(math.RoundToEven((cashMajor / secUnits) * 1e6))
			if implied > 0 {
				fromUnitPrice = implied
				if strings.EqualFold(toPos.code, fromQuoteCur) {
					snapshotAssetID = fromPos.assetID
					snapshotQuoteCur = fromQuoteCur
					snapshotPriceMicros = implied
				}
			}
		}
	} else if fromPos.kind == AssetKindCash && toPos.kind == AssetKindCash {
		fromUnitPrice = 1_000_000
		toUnitPrice = 1_000_000
	}

	// Compute frozen base_amount_minor for both legs.
	// When moving between On-Budget positions (e.g. Checking SGD -> CashFund MMF), base_amount_minor transfers 1:1
	// so ToBeBudgeted + TotalAvailable == Sum(BookValueBase of on_budget positions) remains exact.
	var fromBaseMinor, toBaseMinor int64
	if fromPos.kind == AssetKindCash {
		fromBaseMinor = -ConvertMinorWithRate(req.FromQuantityScaled, fromPos.prec, fromFX, baseDP)
		toBaseMinor = -fromBaseMinor
	} else if toPos.kind == AssetKindCash {
		toBaseMinor = ConvertMinorWithRate(req.ToQuantityScaled, toPos.prec, toFX, baseDP)
		fromBaseMinor = -toBaseMinor
	} else {
		qMinor := positionMarketValueQuoteMinor(fromPos.kind, req.FromQuantityScaled, fromPos.prec, fromUnitPrice, fromQuoteDP)
		fromBaseMinor = -ConvertMinorWithRate(qMinor, fromQuoteDP, fromFX, baseDP)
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

	// Optional fee split on the cash leg (when FeeMinor > 0 and fromPos is cash).
	hasFeeSplit := req.FeeMinor > 0 && fromPos.kind == AssetKindCash
	principalCatID := fromCatID
	fromTotalQty := -req.FromQuantityScaled
	fromTotalBase := fromBaseMinor
	if hasFeeSplit {
		feeBaseMinor := -ConvertMinorWithRate(req.FeeMinor, fromPos.prec, fromFX, baseDP)
		fromTotalQty = -(req.FromQuantityScaled + req.FeeMinor)
		fromTotalBase = fromBaseMinor + feeBaseMinor
		fromCatID = CatSplit
	}

	fromAmtMinor, fromAmtMilli := int64(0), int64(0)
	if fromPos.kind == AssetKindCash {
		fromAmtMinor = fromTotalQty
		fromAmtMilli = MinorToMilli(fromAmtMinor, fromPos.prec)
	}
	toAmtMinor, toAmtMilli := int64(0), int64(0)
	if toPos.kind == AssetKindCash {
		toAmtMinor = req.ToQuantityScaled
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
		fromMajor := float64(req.FromQuantityScaled) / assetScaleFactor(fromPos.prec)
		toMajor := float64(req.ToQuantityScaled) / assetScaleFactor(toPos.prec)
		if fromMajor > 0 && toMajor > 0 {
			fromExchRate = toMajor / fromMajor
			toExchRate = fromMajor / toMajor
		}
	}

	if _, err := tx.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date,
			amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
			base_amount_minor, base_decimal_places, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate, fx_rate, external_id, matched_tx_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, '', '')
	`, fromTxID, budgetID, fromPos.accID, fromPos.posID, date,
		fromAmtMilli, fromAmtMinor, fromPos.prec, fromTotalQty, fromUnitPrice,
		fromTotalBase, baseDP, fromPayeeID, fromCatID, memo,
		cleared, fromLinkAccID, fromLinkPosID, fromLinkTxID, fromExchRate, fromFX); err != nil {
		return nil, err
	}

	if hasFeeSplit {
		principalMilli := MinorToMilli(-req.FromQuantityScaled, fromPos.prec)
		feeMilli := MinorToMilli(-req.FeeMinor, fromPos.prec)
		feeBaseMinor := -ConvertMinorWithRate(req.FeeMinor, fromPos.prec, fromFX, baseDP)
		// Sub 1: transfer principal leg (preserves principalCatID on cross-scope On-Budget -> Off-Budget buys)
		if _, err := tx.Exec(`
			INSERT INTO sub_transactions (
				id, transaction_id, category_id, amount, amount_minor, decimal_places,
				base_amount_minor, base_decimal_places, memo, flag, payee_id,
				transfer_account_id, transfer_position_id, transfer_transaction_id, exchange_rate, transfer_amount
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?)
		`, subTransferID, fromTxID, principalCatID, principalMilli, -req.FromQuantityScaled, fromPos.prec,
			fromBaseMinor, baseDP, memo, fromPayeeID, toPos.accID, toPos.posID, toTxID, fromExchRate, toAmtMilli); err != nil {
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
				id, transaction_id, category_id, amount, amount_minor, decimal_places,
				base_amount_minor, base_decimal_places, memo, flag, payee_id,
				transfer_account_id, transfer_position_id, transfer_transaction_id, exchange_rate, transfer_amount
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'Brokerage fee', '', '', '', '', '', 1.0, 0)
		`, uuid.NewString(), fromTxID, feeCatID, feeMilli, -req.FeeMinor, fromPos.prec,
			feeBaseMinor, baseDP); err != nil {
			return nil, err
		}
	}

	if _, err := tx.Exec(`
		INSERT INTO transactions (
			id, budget_id, account_id, position_id, date,
			amount, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
			base_amount_minor, base_decimal_places, payee_id, category_id, memo,
			cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
			exchange_rate, fx_rate, external_id, matched_tx_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, '', '')
	`, toTxID, budgetID, toPos.accID, toPos.posID, date,
		toAmtMilli, toAmtMinor, toPos.prec, req.ToQuantityScaled, toUnitPrice,
		toBaseMinor, baseDP, toPayeeID, toCatID, memo,
		cleared, fromPos.accID, fromPos.posID, toLinkTxID, toExchRate, toFX); err != nil {
		return nil, err
	}

	// Upsert dated asset_prices snapshot from trade unit price.
	if snapshotAssetID != "" && snapshotPriceMicros > 0 {
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO asset_prices (asset_id, date, price_micros, rate, quote_currency, source, updated_at)
			VALUES (?, ?, ?, 0, ?, 'trade', ?)
		`, snapshotAssetID, date, snapshotPriceMicros, snapshotQuoteCur, now); err != nil {
			return nil, err
		}
		var maxDate string
		_ = tx.QueryRow(`SELECT COALESCE(MAX(date), '') FROM asset_prices WHERE asset_id = ?`, snapshotAssetID).Scan(&maxDate)
		if date >= maxDate {
			_, _ = tx.Exec(`UPDATE assets SET unit_price_micros = ?, price_updated_at = ? WHERE id = ?`, snapshotPriceMicros, now, snapshotAssetID)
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
			QuantityScaled: fromTotalQty, UnitPriceMicros: fromUnitPrice,
			BaseAmountMinor: fromTotalBase, BaseDecimalPlaces: baseDP,
			PayeeID: fromPayeeID, PayeeName: fromPayeeName, CategoryID: fromCatID,
			Memo: memo, Cleared: cleared, TransferAccountID: fromLinkAccID, TransferPositionID: fromLinkPosID, TransferTxID: fromLinkTxID, ExchangeRate: fromExchRate, FXRate: fromFX,
		},
		ToTx: &Transaction{
			ID: toTxID, BudgetID: budgetID, AccountID: toPos.accID, AccountName: toPos.accName,
			PositionID: toPos.posID, AssetID: toPos.assetID, AssetCode: toPos.code, AssetKind: toPos.kind, AssetPrecision: toPos.prec,
			Date: date, Amount: toAmtMilli, AmountMinor: toAmtMinor, DecimalPlaces: toPos.prec,
			QuantityScaled: req.ToQuantityScaled, UnitPriceMicros: toUnitPrice,
			BaseAmountMinor: toBaseMinor, BaseDecimalPlaces: baseDP,
			PayeeID: toPayeeID, PayeeName: toPayeeName, CategoryID: toCatID,
			Memo: memo, Cleared: cleared, TransferAccountID: fromPos.accID, TransferPositionID: fromPos.posID, TransferTxID: toLinkTxID, ExchangeRate: toExchRate, FXRate: toFX,
		},
	}, nil
}
