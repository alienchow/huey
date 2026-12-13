package vault

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"huey/internal/vault/sqlcdb"
)

func isUnitPricedKind(kind string) bool {
	return kind == AssetKindSecurity
}

func validateSecurityAssetCode(code string) error {
	if len(code) == 0 || len(code) > 32 {
		return fmt.Errorf("security asset code must be 1 to 32 characters")
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isAllowedPunct := c == '.' || c == '_' || c == ':' || c == '/' || c == ' ' || c == '-'
		if !isAlphaNum && !isAllowedPunct {
			return fmt.Errorf("invalid character %q in asset code %q", c, code)
		}
	}
	return nil
}

func assetScaleFactor(precision int) float64 {
	if precision < 0 {
		precision = 0
	}
	if precision > 8 {
		precision = 8
	}
	return math.Pow10(precision)
}

// positionMarketValueQuoteMinorDec computes a position's market value in its asset's quote_currency minor units
// using arbitrary-precision Decimal arithmetic (safe for 18-24 decimal crypto without int64 overflow).
func positionMarketValueQuoteMinorDec(kind string, qty Decimal, unitPrice Decimal, quoteDP int) int64 {
	if !isUnitPricedKind(kind) {
		return qty.Int64AtScale(quoteDP)
	}
	if qty.IsZero() || unitPrice.IsZero() {
		return 0
	}
	return qty.Mul(unitPrice).Int64AtScale(quoteDP)
}

// positionMarketValueQuoteMinor computes a position's market value in its asset's quote_currency minor units.
func positionMarketValueQuoteMinor(kind string, qtyScaled int64, precision int, priceMicros int64, quoteDP int) int64 {
	if !isUnitPricedKind(kind) {
		if precision == quoteDP {
			return qtyScaled
		}
		return ConvertMinorWithRate(qtyScaled, precision, 1.0, quoteDP)
	}
	if qtyScaled == 0 || priceMicros == 0 {
		return 0
	}
	units := float64(qtyScaled) / assetScaleFactor(precision)
	v := units * float64(priceMicros) * pow10Int(quoteDP) / 1e6
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v > float64(MaxMonetaryMilliunits) {
		return MaxMonetaryMilliunits
	}
	if v < -float64(MaxMonetaryMilliunits) {
		return -MaxMonetaryMilliunits
	}
	return int64(math.RoundToEven(v))
}

// GetAssets returns all assets in budgetID with cross-account unit and market-value rollups.
func (v *Vault) GetAssets(budgetID string) ([]Asset, error) {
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

	// Pre-aggregate quantity and position counts per asset_id in exact Decimal arithmetic.
	type assetAgg struct {
		qty      Decimal
		posCount int
	}
	aggMap := make(map[string]*assetAgg)
	cntRows, err := q.ListAssetPositionCountsByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}
	for _, cr := range cntRows {
		aggMap[cr.AssetID] = &assetAgg{posCount: int(cr.PosCount)}
	}
	txQtyRows, err := q.ListAssetTransactionQuantitiesByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}
	for _, tr := range txQtyRows {
		agg := aggMap[tr.AssetID]
		if agg == nil {
			agg = &assetAgg{}
			aggMap[tr.AssetID] = agg
		}
		agg.qty = agg.qty.Add(MustDecimalFromDB(tr.QuantityInt, int(tr.QuantityScale)))
	}

	rows, err := q.ListAssetsByBudget(ctx, budgetID)
	if err != nil {
		return nil, err
	}

	out := make([]Asset, 0, len(rows))
	for _, r := range rows {
		unitPriceDec := MustDecimalFromDB(r.UnitPriceInt, int(r.UnitPriceScale))
		a := Asset{
			ID:               r.ID,
			BudgetID:         r.BudgetID,
			Code:             r.Code,
			Name:             r.Name,
			Kind:             r.Kind,
			QuoteCurrency:    r.QuoteCurrency,
			Precision:        int(r.Precision),
			AssetClassID:     r.AssetClassID,
			AssetClassName:   fmt.Sprint(r.AssetClassName),
			Ticker:           r.Ticker,
			ValuationMode:    r.ValuationMode,
			UnitPriceMicros:  unitPriceDec.Int64AtScale(6),
			UnitPriceDecimal: unitPriceDec.TrimString(),
			PricePluginID:    r.PricePluginID,
			PriceParamsJSON:  r.PriceParamsJson,
			PriceUpdatedAt:   r.PriceUpdatedAt,
			PriceError:       r.PriceError,
			Notes:            r.Notes,
		}
		if agg, ok := aggMap[a.ID]; ok {
			qtyDec := agg.qty.Rescale(a.Precision)
			a.TotalQuantityScaled = qtyDec.Int64AtScale(a.Precision)
			a.TotalUnits = qtyDec.Float64()
			a.TotalUnitsDecimal = qtyDec.TrimString()
			a.PositionCount = agg.posCount
			quoteCur := a.QuoteCurrency
			if quoteCur == "" {
				quoteCur = baseCurrency
			}
			quoteDP := CurrencyDecimalPlaces(quoteCur)
			var quoteValDec Decimal
			if a.Kind == AssetKindCash {
				quoteValDec = qtyDec.Rescale(quoteDP)
			} else {
				quoteValDec = qtyDec.Mul(unitPriceDec).Rescale(quoteDP)
			}
			fxDec := liveRateForCurrencyDecimal(fxRatesDec, quoteCur, baseCurrency)
			a.TotalMarketBaseMinor = ConvertDecimalWithFX(quoteValDec, fxDec, baseDP).Int64AtScale(baseDP)
		}
		out = append(out, a)
	}
	return out, nil
}

// SaveAsset creates or updates a cash or security Asset in the budget's shared catalog.
func (v *Vault) SaveAsset(req SaveAssetRequest) (*Asset, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID := strings.TrimSpace(req.BudgetID)
	id := strings.TrimSpace(req.ID)
	code := strings.ToUpper(strings.TrimSpace(req.Code))
	name := strings.TrimSpace(req.Name)
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	quoteCur := strings.ToUpper(strings.TrimSpace(req.QuoteCurrency))
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if code == "" {
		return nil, fmt.Errorf("asset code is required")
	}
	if name == "" {
		name = code
	}
	if kind == "" {
		kind = AssetKindSecurity
	}
	if kind != AssetKindCash && kind != AssetKindSecurity {
		return nil, fmt.Errorf("invalid asset kind %q (expected cash or security)", req.Kind)
	}
	if kind == AssetKindCash {
		normCode, cerr := NormalizeCurrencyCode(code)
		if cerr != nil {
			return nil, fmt.Errorf("invalid cash currency code %q: %w", req.Code, cerr)
		}
		code = normCode
		quoteCur = code
		req.Precision = CurrencyDecimalPlaces(code)
		req.ValuationMode = ValuationManual
		req.UnitPriceMicros = 1_000_000
	} else {
		if err := validateSecurityAssetCode(code); err != nil {
			return nil, err
		}
		if req.Precision < MinDecimalScale || req.Precision > MaxDecimalScale {
			return nil, fmt.Errorf("precision must be between %d and %d", MinDecimalScale, MaxDecimalScale)
		}
	}
	var unitPriceDec Decimal
	if strings.TrimSpace(req.UnitPriceDecimal) != "" {
		parsedPrice, perr := ParseDecimal(req.UnitPriceDecimal)
		if perr != nil || parsedPrice.IsNeg() {
			return nil, fmt.Errorf("invalid unitPriceDecimal %q", req.UnitPriceDecimal)
		}
		unitPriceDec = parsedPrice
		req.UnitPriceMicros = unitPriceDec.Int64AtScale(6)
	} else {
		if req.UnitPriceMicros < 0 || req.UnitPriceMicros > MaxMonetaryMilliunits {
			return nil, fmt.Errorf("unitPriceMicros out of supported range")
		}
		unitPriceDec = DecimalFromInt64(req.UnitPriceMicros, 6)
	}
	if kind == AssetKindCash {
		unitPriceDec = DecimalFromInt64(1_000_000, 6)
		req.UnitPriceMicros = 1_000_000
	}
	valMode := strings.ToLower(strings.TrimSpace(req.ValuationMode))
	if valMode == "" {
		valMode = ValuationManual
	}
	switch valMode {
	case ValuationManual, ValuationLiveTicker, ValuationPricePlugin:
	default:
		return nil, fmt.Errorf("invalid asset valuationMode %q", req.ValuationMode)
	}
	ticker := strings.TrimSpace(req.Ticker)
	pricePluginID := strings.TrimSpace(req.PricePluginID)
	if valMode == ValuationLiveTicker && ticker == "" {
		return nil, fmt.Errorf("ticker is required for live_ticker valuation")
	}
	if valMode == ValuationPricePlugin {
		if pricePluginID == "" {
			return nil, fmt.Errorf("pricePluginId is required for price_plugin valuation")
		}
		if _, err := parsePriceParams(req.PriceParamsJSON); err != nil {
			return nil, err
		}
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	ctx := context.Background()
	qtx := sqlcdb.New(tx)

	baseCurrency, err := qtx.GetBudgetCurrency(ctx, budgetID)
	if err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if quoteCur == "" {
		quoteCur = baseCurrency
	}
	quoteCur, err = NormalizeCurrencyCode(quoteCur)
	if err != nil {
		return nil, fmt.Errorf("invalid quoteCurrency %q: %w", req.QuoteCurrency, err)
	}
	if err := EnsureFXRateTx(tx, quoteCur, baseCurrency); err != nil {
		return nil, err
	}

	assetClassID := strings.TrimSpace(req.AssetClassID)
	if assetClassID != "" {
		if _, err := qtx.AssetClassExistsInBudget(ctx, sqlcdb.AssetClassExistsInBudgetParams{ID: assetClassID, BudgetID: budgetID}); err != nil {
			return nil, fmt.Errorf("assetClassId not found in budget")
		}
	} else if kind == AssetKindCash {
		var cerr error
		assetClassID, cerr = ensureCashAssetClassTx(tx, budgetID)
		if cerr != nil {
			return nil, cerr
		}
	}

	if valMode == ValuationPricePlugin {
		if _, err := qtx.PriceFetcherExistsInBudget(ctx, sqlcdb.PriceFetcherExistsInBudgetParams{ID: pricePluginID, BudgetID: budgetID}); err != nil {
			return nil, fmt.Errorf("pricePluginId %q not found in budget", pricePluginID)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	today := time.Now().Format("2006-01-02")

	isDuplicateAssetErr := func(err error) bool {
		if err == nil {
			return false
		}
		msg := strings.ToLower(err.Error())
		return strings.Contains(msg, "unique constraint failed") && strings.Contains(msg, "assets.")
	}

	if id == "" {
		id = uuid.NewString()
		if err := qtx.InsertAsset(ctx, sqlcdb.InsertAssetParams{
			ID:              id,
			BudgetID:        budgetID,
			Code:            code,
			Name:            name,
			Kind:            kind,
			QuoteCurrency:   quoteCur,
			Precision:       int64(req.Precision),
			AssetClassID:    assetClassID,
			Ticker:          ticker,
			ValuationMode:   valMode,
			UnitPriceInt:    unitPriceDec.IntString(),
			UnitPriceScale:  int64(unitPriceDec.ScaleInt()),
			PricePluginID:   pricePluginID,
			PriceParamsJson: strings.TrimSpace(req.PriceParamsJSON),
			PriceUpdatedAt:  now,
			Notes:           strings.TrimSpace(req.Notes),
		}); err != nil {
			if isDuplicateAssetErr(err) {
				return nil, fmt.Errorf("asset %q already exists", code)
			}
			return nil, err
		}
	} else {
		existingMeta, err := qtx.GetAssetMutableMeta(ctx, sqlcdb.GetAssetMutableMetaParams{ID: id, BudgetID: budgetID})
		if err != nil {
			return nil, fmt.Errorf("asset %q not found", id)
		}
		if existingMeta.Kind != kind {
			posCnt, err := qtx.CountPositionsByAsset(ctx, sqlcdb.CountPositionsByAssetParams{BudgetID: budgetID, AssetID: id})
			if err != nil {
				return nil, err
			}
			if posCnt > 0 {
				return nil, fmt.Errorf("cannot change asset kind from %q to %q while %d position(s) reference this asset", existingMeta.Kind, kind, posCnt)
			}
		}
		if int(existingMeta.Precision) != req.Precision {
			txCnt, err := qtx.CountTransactionsByAsset(ctx, sqlcdb.CountTransactionsByAssetParams{BudgetID: budgetID, AssetID: id})
			if err != nil {
				return nil, err
			}
			if txCnt > 0 {
				return nil, fmt.Errorf("cannot change asset precision from %d to %d while %d transaction(s) reference this asset", existingMeta.Precision, req.Precision, txCnt)
			}
		}
		res, err := qtx.UpdateAsset(ctx, sqlcdb.UpdateAssetParams{
			Code:            code,
			Name:            name,
			Kind:            kind,
			QuoteCurrency:   quoteCur,
			Precision:       int64(req.Precision),
			AssetClassID:    assetClassID,
			Ticker:          ticker,
			ValuationMode:   valMode,
			UnitPriceInt:    unitPriceDec.IntString(),
			UnitPriceScale:  int64(unitPriceDec.ScaleInt()),
			PricePluginID:   pricePluginID,
			PriceParamsJson: strings.TrimSpace(req.PriceParamsJSON),
			PriceUpdatedAt:  now,
			Notes:           strings.TrimSpace(req.Notes),
			ID:              id,
			BudgetID:        budgetID,
		})
		if err != nil {
			if isDuplicateAssetErr(err) {
				return nil, fmt.Errorf("asset %q already exists", code)
			}
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("asset %q not found", id)
		}
	}

	if isUnitPricedKind(kind) && unitPriceDec.IsPos() {
		if err := qtx.UpsertAssetPrice(ctx, sqlcdb.UpsertAssetPriceParams{
			AssetID:       id,
			Date:          today,
			PriceInt:      unitPriceDec.IntString(),
			PriceScale:    int64(unitPriceDec.ScaleInt()),
			RateInt:       "0",
			RateScale:     0,
			QuoteCurrency: quoteCur,
			Source:        "manual",
			UpdatedAt:     now,
		}); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &Asset{
		ID:               id,
		BudgetID:         budgetID,
		Code:             code,
		Name:             name,
		Kind:             kind,
		QuoteCurrency:    quoteCur,
		Precision:        req.Precision,
		AssetClassID:     assetClassID,
		Ticker:           ticker,
		ValuationMode:    valMode,
		UnitPriceMicros:  unitPriceDec.Int64AtScale(6),
		UnitPriceDecimal: unitPriceDec.TrimString(),
		PricePluginID:    pricePluginID,
		PriceParamsJSON:  strings.TrimSpace(req.PriceParamsJSON),
		PriceUpdatedAt:   now,
		Notes:            strings.TrimSpace(req.Notes),
	}, nil
}

// DeleteAsset deletes an asset from the catalog, refusing when positions still reference it.
func (v *Vault) DeleteAsset(budgetID, assetID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID, assetID = strings.TrimSpace(budgetID), strings.TrimSpace(assetID)
	if budgetID == "" || assetID == "" {
		return fmt.Errorf("budgetId and assetId are required")
	}
	ctx := context.Background()
	q := sqlcdb.New(v.db)
	cnt, err := q.CountPositionsByAsset(ctx, sqlcdb.CountPositionsByAssetParams{BudgetID: budgetID, AssetID: assetID})
	if err != nil {
		return err
	}
	if cnt > 0 {
		return fmt.Errorf("cannot delete asset: %d position(s) still hold it", cnt)
	}
	res, err := q.DeleteAssetByID(ctx, sqlcdb.DeleteAssetByIDParams{ID: assetID, BudgetID: budgetID})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("asset %q not found", assetID)
	}
	return nil
}

// GetAssetPriceHistory returns all dated price/FX snapshots for assetID ordered newest first.
func (v *Vault) GetAssetPriceHistory(budgetID, assetID string) ([]AssetPrice, error) {
	return v.GetAssetPriceHistoryLimit(budgetID, assetID, 0)
}

// GetAssetPriceHistoryLimit returns dated price/FX snapshots for assetID ordered newest first,
// optionally capped to limit rows when limit > 0.
func (v *Vault) GetAssetPriceHistoryLimit(budgetID, assetID string, limit int) ([]AssetPrice, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID, assetID = strings.TrimSpace(budgetID), strings.TrimSpace(assetID)
	if budgetID == "" || assetID == "" {
		return nil, fmt.Errorf("budgetId and assetId are required")
	}
	ctx := context.Background()
	q := sqlcdb.New(v.db)
	if _, err := q.AssetExistsInBudget(ctx, sqlcdb.AssetExistsInBudgetParams{ID: assetID, BudgetID: budgetID}); err != nil {
		return nil, fmt.Errorf("asset %q not found", assetID)
	}
	var dbRows []sqlcdb.AssetPrice
	var err error
	if limit > 0 {
		dbRows, err = q.ListAssetPricesLimit(ctx, sqlcdb.ListAssetPricesLimitParams{AssetID: assetID, Limit: int64(limit)})
	} else {
		dbRows, err = q.ListAssetPricesAll(ctx, assetID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]AssetPrice, 0, len(dbRows))
	for _, r := range dbRows {
		pDec := MustDecimalFromDB(r.PriceInt, int(r.PriceScale))
		rDec := MustDecimalFromDB(r.RateInt, int(r.RateScale))
		out = append(out, AssetPrice{
			AssetID:       r.AssetID,
			Date:          r.Date,
			PriceMicros:   pDec.Int64AtScale(6),
			PriceDecimal:  pDec.TrimString(),
			Rate:          rDec.Float64(),
			RateDecimal:   rDec.TrimString(),
			QuoteCurrency: r.QuoteCurrency,
			Source:        r.Source,
			UpdatedAt:     r.UpdatedAt,
		})
	}
	return out, nil
}

// UpsertAssetPrice records a dated price/FX snapshot for an asset and updates its live unit_price_micros
// if date is the newest snapshot for that asset.
func (v *Vault) UpsertAssetPrice(budgetID, assetID, date string, priceMicros int64, rate float64, quoteCurrency, source string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID, assetID = strings.TrimSpace(budgetID), strings.TrimSpace(assetID)
	date = strings.TrimSpace(date)
	if budgetID == "" || assetID == "" {
		return fmt.Errorf("budgetId and assetId are required")
	}
	if !validateDateYMD(date) {
		return fmt.Errorf("invalid date %q: expected YYYY-MM-DD", date)
	}
	if priceMicros < 0 || priceMicros > MaxMonetaryMilliunits {
		return fmt.Errorf("priceMicros out of supported range")
	}
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate > 1e9 {
		return fmt.Errorf("invalid rate %v", rate)
	}
	source = strings.TrimSpace(source)
	if source == "" {
		source = "manual"
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	ctx := context.Background()
	qtx := sqlcdb.New(tx)

	assetMeta, err := qtx.GetAssetKindAndQuote(ctx, sqlcdb.GetAssetKindAndQuoteParams{ID: assetID, BudgetID: budgetID})
	if err != nil {
		return fmt.Errorf("asset %q not found", assetID)
	}
	if strings.TrimSpace(quoteCurrency) == "" {
		quoteCurrency = assetMeta.QuoteCurrency
	} else {
		quoteCurrency = strings.ToUpper(strings.TrimSpace(quoteCurrency))
	}
	now := time.Now().UTC().Format(time.RFC3339)

	pDec := DecimalFromInt64(priceMicros, 6)
	rDec := ZeroDecimal(0)
	if rate > 0 {
		if rd, rerr := DecimalFromFloat64Trimmed(rate, DefaultRateScale); rerr == nil {
			rDec = rd
		}
	}
	if err := qtx.UpsertAssetPrice(ctx, sqlcdb.UpsertAssetPriceParams{
		AssetID:       assetID,
		Date:          date,
		PriceInt:      pDec.IntString(),
		PriceScale:    int64(pDec.ScaleInt()),
		RateInt:       rDec.IntString(),
		RateScale:     int64(rDec.ScaleInt()),
		QuoteCurrency: quoteCurrency,
		Source:        source,
		UpdatedAt:     now,
	}); err != nil {
		return err
	}

	if isUnitPricedKind(assetMeta.Kind) && priceMicros > 0 {
		maxDate, _ := qtx.GetMaxAssetPriceDate(ctx, assetID)
		if date >= maxDate {
			if err := qtx.UpdateAssetLivePrice(ctx, sqlcdb.UpdateAssetLivePriceParams{
				UnitPriceInt:   pDec.IntString(),
				UnitPriceScale: int64(pDec.ScaleInt()),
				PriceUpdatedAt: now,
				ID:             assetID,
			}); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

// RefreshAllPricesAndFX refreshes live FX rates (preserving canonical anchors) and all live/plugin
// security assets in budgetID, recording daily asset_prices snapshots.
func (v *Vault) RefreshAllPricesAndFX(ctx context.Context, budgetID string) (*PriceRefreshResult, error) {
	return v.RefreshAllPricesAndFXWith(ctx, budgetID, nil, nil)
}

// RefreshAllPricesAndFXWith is RefreshAllPricesAndFX with injectable HTTP client & FX providers (tests).
func (v *Vault) RefreshAllPricesAndFXWith(ctx context.Context, budgetID string, client *http.Client, fxProviders []FXProvider) (*PriceRefreshResult, error) {
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	// 1. Refresh live FX rates (preserving canonical anchors) and snapshot cash FX rates in asset_prices.
	if fxProviders == nil && client == nil {
		fxProviders = DefaultFXProviders()
	}
	var fxErr error
	fxUpdated := false
	if len(fxProviders) > 0 {
		rates, err := v.RefreshLiveFXRatesWith(ctx, client, fxProviders)
		if err != nil {
			fxErr = err
		} else if len(rates) > 0 {
			fxUpdated = true
		}
	}
	// 2. Refresh all live_ticker & price_plugin security assets and snapshot in asset_prices.
	res, err := v.RefreshHoldingPricesWith(ctx, budgetID, "", PriceRefreshDeps{Client: client})
	if err != nil {
		return nil, err
	}
	if fxErr != nil {
		res.Failed++
		res.Items = append(res.Items, PriceRefreshItem{
			Name:  "FX Rates",
			Mode:  "live_fx",
			Error: fxErr.Error(),
		})
	} else if fxUpdated {
		res.Updated++
		res.Items = append(res.Items, PriceRefreshItem{
			Name:    "FX Rates",
			Mode:    "live_fx",
			Updated: true,
		})
	}
	return res, nil
}
