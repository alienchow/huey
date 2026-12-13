package main

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"huey/internal/vault"
)

func resolveAsset(v *vault.Vault, budgetID, ref string) (*vault.Asset, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return nil, errUsage("asset ID or code is required")
	}
	list, err := v.GetAssets(budgetID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == trimmed {
			return &list[i], nil
		}
	}
	var codeMatches []vault.Asset
	for _, a := range list {
		if strings.EqualFold(strings.TrimSpace(a.Code), trimmed) {
			codeMatches = append(codeMatches, a)
		}
	}
	if len(codeMatches) == 1 {
		return &codeMatches[0], nil
	}
	if len(codeMatches) > 1 {
		return nil, errUsage("ambiguous asset code %q; specify exact asset ID", trimmed)
	}
	var nameMatches []vault.Asset
	for _, a := range list {
		if strings.EqualFold(strings.TrimSpace(a.Name), trimmed) {
			nameMatches = append(nameMatches, a)
		}
	}
	if len(nameMatches) == 1 {
		return &nameMatches[0], nil
	}
	if len(nameMatches) > 1 {
		return nil, errUsage("ambiguous asset name %q; specify exact asset ID", trimmed)
	}
	return nil, fmt.Errorf("asset %q not found", trimmed)
}

func resolvePosition(v *vault.Vault, budgetID, ref string) (*vault.Position, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return nil, errUsage("position ID or 'Account:Asset' is required")
	}
	list, err := v.GetPositions(budgetID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == trimmed {
			return &list[i], nil
		}
	}
	// Support "Account:Asset", "Account · Asset", or "Account/Asset".
	for _, sep := range []string{"·", ":", "/"} {
		if idx := strings.LastIndex(trimmed, sep); idx > 0 {
			accPart := strings.TrimSpace(trimmed[:idx])
			astPart := strings.TrimSpace(trimmed[idx+len(sep):])
			if accPart != "" && astPart != "" {
				var matches []vault.Position
				for _, p := range list {
					if (strings.EqualFold(p.AccountName, accPart) || p.AccountID == accPart) &&
						(strings.EqualFold(p.AssetCode, astPart) || p.AssetID == astPart) {
						matches = append(matches, p)
					}
				}
				if len(matches) == 1 {
					return &matches[0], nil
				}
				if len(matches) > 1 {
					return nil, errUsage("ambiguous position %q; specify exact position ID", trimmed)
				}
			}
		}
	}
	// Fallback: unique account name (when account holds only 1 position).
	var accMatches []vault.Position
	for _, p := range list {
		if strings.EqualFold(p.AccountName, trimmed) || p.AccountID == trimmed {
			accMatches = append(accMatches, p)
		}
	}
	if len(accMatches) == 1 {
		return &accMatches[0], nil
	}
	if len(accMatches) > 1 {
		return nil, errUsage("account %q has %d positions; specify position ID or 'Account:Asset'", trimmed, len(accMatches))
	}
	return nil, fmt.Errorf("position %q not found", trimmed)
}

func cmdAssets(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("assets requires a subcommand: list | save | delete | refresh | prices | set-price")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list", "ls":
		return v.GetAssets(bud.ID)

	case "save":
		fs := newFlagSet("assets save")
		id := fs.String("id", "", "Existing asset ID to update (omit to create)")
		code := fs.String("code", "", "Asset code / ticker (required)")
		name := fs.String("name", "", "Asset display name")
		kind := fs.String("kind", "security", "Asset kind: cash | security")
		quoteCur := fs.String("quote-currency", "", "Quote currency code (defaults to budget base currency)")
		precision := fs.Int("precision", 6, "Decimal precision for quantity_scaled (0-24; cash auto-derived from currency)")
		clsRef := fs.String("asset-class", "", "Asset class ID or name")
		ticker := fs.String("ticker", "", "Live price ticker symbol")
		mode := fs.String("mode", "manual", "Valuation mode: manual | live_ticker | price_plugin")
		unitPriceStr := fs.String("unit-price", "", "Unit price in quote currency decimal units (up to 24dp)")
		pluginRef := fs.String("plugin", "", "Price fetcher plugin ID or name")
		paramsJSON := fs.String("params", "", "Price fetcher params JSON")
		notes := fs.String("notes", "", "Optional notes")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		req := vault.SaveAssetRequest{
			ID:            strings.TrimSpace(*id),
			BudgetID:      bud.ID,
			Kind:          "security",
			Precision:     6,
			ValuationMode: "manual",
		}
		if req.ID != "" {
			existing, err := resolveAsset(v, bud.ID, req.ID)
			if err != nil {
				return nil, err
			}
			req = vault.SaveAssetRequest{
				ID:               existing.ID,
				BudgetID:         bud.ID,
				Code:             existing.Code,
				Name:             existing.Name,
				Kind:             existing.Kind,
				QuoteCurrency:    existing.QuoteCurrency,
				Precision:        existing.Precision,
				AssetClassID:     existing.AssetClassID,
				Ticker:           existing.Ticker,
				ValuationMode:    existing.ValuationMode,
				UnitPriceMicros:  existing.UnitPriceMicros,
				UnitPriceDecimal: existing.UnitPriceDecimal,
				PricePluginID:    existing.PricePluginID,
				PriceParamsJSON:  existing.PriceParamsJSON,
				Notes:            existing.Notes,
			}
		}
		if flagProvided(fs, "code") {
			req.Code = strings.TrimSpace(*code)
		}
		if strings.TrimSpace(req.Code) == "" {
			return nil, errUsage("assets save requires --code")
		}
		if flagProvided(fs, "name") {
			req.Name = strings.TrimSpace(*name)
		}
		if flagProvided(fs, "kind") {
			req.Kind = strings.TrimSpace(*kind)
		}
		if flagProvided(fs, "quote-currency") {
			req.QuoteCurrency = strings.TrimSpace(*quoteCur)
		}
		if flagProvided(fs, "precision") {
			req.Precision = *precision
		}
		if flagProvided(fs, "ticker") {
			req.Ticker = strings.TrimSpace(*ticker)
		}
		if flagProvided(fs, "mode") {
			req.ValuationMode = strings.TrimSpace(*mode)
		}
		if flagProvided(fs, "unit-price") {
			rawPrice := strings.TrimSpace(*unitPriceStr)
			if rawPrice == "" {
				req.UnitPriceMicros = 0
				req.UnitPriceDecimal = "0"
			} else {
				d, err := vault.ParseDecimal(rawPrice)
				if err != nil || d.IsNeg() {
					return nil, errUsage("invalid --unit-price %q: expected non-negative decimal", rawPrice)
				}
				req.UnitPriceDecimal = rawPrice
				req.UnitPriceMicros = d.Int64AtScale(6)
			}
		}
		if flagProvided(fs, "asset-class") {
			rawCls := strings.TrimSpace(*clsRef)
			if rawCls == "" || strings.EqualFold(rawCls, "none") {
				req.AssetClassID = ""
			} else {
				view, err := v.GetAssetAllocation(bud.ID, 0)
				if err != nil {
					return nil, err
				}
				cls, err := resolveAssetClass(view, rawCls)
				if err != nil {
					return nil, err
				}
				req.AssetClassID = cls.ID
			}
		}
		if flagProvided(fs, "plugin") {
			pluginID := strings.TrimSpace(*pluginRef)
			if pluginID == "" || strings.EqualFold(pluginID, "none") {
				req.PricePluginID = ""
			} else {
				fetchers, err := v.ListPriceFetchers(bud.ID)
				if err != nil {
					return nil, err
				}
				matched := false
				for _, pf := range fetchers {
					if pf.ID == pluginID || strings.EqualFold(pf.Name, pluginID) {
						req.PricePluginID = pf.ID
						matched = true
						break
					}
				}
				if !matched {
					return nil, fmt.Errorf("price fetcher %q not found", *pluginRef)
				}
			}
		}
		if flagProvided(fs, "params") {
			req.PriceParamsJSON = strings.TrimSpace(*paramsJSON)
		}
		if flagProvided(fs, "notes") {
			req.Notes = strings.TrimSpace(*notes)
		}
		return v.SaveAsset(req)

	case "delete":
		fs := newFlagSet("assets delete")
		assetRef := fs.String("asset", "", "Asset ID or code")
		idRef := fs.String("id", "", "Asset ID (alias for --asset)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(*assetRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		if ref == "" {
			return nil, errUsage("assets delete requires --asset <id|code>")
		}
		ast, err := resolveAsset(v, bud.ID, ref)
		if err != nil {
			return nil, err
		}
		if err := v.DeleteAsset(bud.ID, ast.ID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": ast.ID, "code": ast.Code}, nil

	case "refresh":
		return v.RefreshAllPricesAndFX(context.Background(), bud.ID)

	case "prices":
		fs := newFlagSet("assets prices")
		assetRef := fs.String("asset", "", "Asset ID or code (required)")
		idRef := fs.String("id", "", "Asset ID (alias for --asset)")
		limit := fs.Int("limit", 0, "Max snapshots to return (0 = all)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(*assetRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		if ref == "" {
			return nil, errUsage("assets prices requires --asset <id|code>")
		}
		ast, err := resolveAsset(v, bud.ID, ref)
		if err != nil {
			return nil, err
		}
		return v.GetAssetPriceHistoryLimit(bud.ID, ast.ID, *limit)

	case "set-price":
		fs := newFlagSet("assets set-price")
		assetRef := fs.String("asset", "", "Asset ID or code (required)")
		idRef := fs.String("id", "", "Asset ID (alias for --asset)")
		date := fs.String("date", time.Now().Format("2006-01-02"), "Snapshot date YYYY-MM-DD")
		priceStr := fs.String("price", "", "Unit price in quote currency decimal units (up to 6dp)")
		rate := fs.Float64("rate", 0, "FX rate to quote/base currency (for cash snapshots)")
		quoteCur := fs.String("quote-currency", "", "Quote currency code (defaults to asset's quote currency)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(*assetRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		if ref == "" {
			return nil, errUsage("assets set-price requires --asset <id|code>")
		}
		if strings.TrimSpace(*priceStr) == "" && !flagProvided(fs, "rate") {
			return nil, errUsage("assets set-price requires --price or --rate")
		}
		ast, err := resolveAsset(v, bud.ID, ref)
		if err != nil {
			return nil, err
		}
		var priceMicros int64
		if strings.TrimSpace(*priceStr) != "" {
			m, err := parseDecimalToMicros(*priceStr)
			if err != nil {
				return nil, err
			}
			priceMicros = m
		}
		if math.IsNaN(*rate) || math.IsInf(*rate, 0) {
			return nil, errUsage("invalid --rate: must be a finite number")
		}
		if err := v.UpsertAssetPrice(bud.ID, ast.ID, strings.TrimSpace(*date), priceMicros, *rate, strings.TrimSpace(*quoteCur), "manual"); err != nil {
			return nil, err
		}
		return map[string]any{
			"assetId":     ast.ID,
			"code":        ast.Code,
			"date":        strings.TrimSpace(*date),
			"priceMicros": priceMicros,
			"rate":        *rate,
		}, nil

	default:
		return nil, errUsage("unknown assets subcommand %q (expected list | save | delete | refresh | prices | set-price)", sub)
	}
}

func cmdPositions(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("positions requires a subcommand: list | create | update | delete | reconcile | revalue")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list", "ls":
		return v.GetPositions(bud.ID)

	case "create":
		fs := newFlagSet("positions create")
		accRef := fs.String("account", "", "Account ID or name (required)")
		assetRef := fs.String("asset", "", "Asset ID or code (required)")
		onBudget := fs.Bool("on-budget", false, "Include position in envelope budget")
		inAlloc := fs.Bool("in-allocation", true, "Include position in asset allocation")
		clsRef := fs.String("asset-class", "", "Optional asset class override ID or name")
		note := fs.String("note", "", "Optional note")
		openQtyStr := fs.String("opening-qty", "", "Optional opening balance/units in decimal")
		openPriceStr := fs.String("opening-price", "", "Optional opening unit price in quote currency decimal")
		openDate := fs.String("opening-date", "", "Optional opening transaction date YYYY-MM-DD")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*accRef) == "" || strings.TrimSpace(*assetRef) == "" {
			return nil, errUsage("positions create requires --account and --asset")
		}
		acc, err := resolveAccount(v, bud.ID, *accRef)
		if err != nil {
			return nil, err
		}
		ast, err := resolveAsset(v, bud.ID, *assetRef)
		if err != nil {
			return nil, err
		}
		req := vault.CreatePositionRequest{
			BudgetID:    bud.ID,
			AccountID:   acc.ID,
			AssetID:     ast.ID,
			OnBudget:    *onBudget,
			Note:        strings.TrimSpace(*note),
			OpeningDate: strings.TrimSpace(*openDate),
		}
		if flagProvided(fs, "in-allocation") {
			val := *inAlloc
			req.InAllocation = &val
		}
		if strings.TrimSpace(*clsRef) != "" {
			view, err := v.GetAssetAllocation(bud.ID, 0)
			if err != nil {
				return nil, err
			}
			cls, err := resolveAssetClass(view, *clsRef)
			if err != nil {
				return nil, err
			}
			req.AssetClassOverrideID = cls.ID
		}
		if rawOpenQty := strings.TrimSpace(*openQtyStr); rawOpenQty != "" {
			if _, err := vault.ParseDecimal(rawOpenQty); err != nil {
				return nil, errUsage("invalid --opening-qty %q: %v", rawOpenQty, err)
			}
			req.OpeningUnitsDecimal = rawOpenQty
		}
		if rawOpenPrice := strings.TrimSpace(*openPriceStr); rawOpenPrice != "" {
			d, err := vault.ParseDecimal(rawOpenPrice)
			if err != nil || d.IsNeg() {
				return nil, errUsage("invalid --opening-price %q: expected non-negative decimal", rawOpenPrice)
			}
			req.OpeningUnitPriceDecimal = rawOpenPrice
		}
		return v.CreatePosition(req)

	case "update":
		fs := newFlagSet("positions update")
		posRef := fs.String("position", "", "Position ID or 'Account:Asset' (required)")
		idRef := fs.String("id", "", "Position ID (alias for --position)")
		onBudget := fs.Bool("on-budget", false, "Include in envelope budget")
		inAlloc := fs.Bool("in-allocation", false, "Include in asset allocation")
		clsRef := fs.String("asset-class", "", "Asset class override ID, name, or 'none' to clear")
		hidden := fs.Bool("hidden", false, "Hide position")
		sortIdx := fs.Int64("sortable-index", 0, "Sort order index")
		note := fs.String("note", "", "Note")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(*posRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		if ref == "" {
			return nil, errUsage("positions update requires --position <id|account:asset>")
		}
		pos, err := resolvePosition(v, bud.ID, ref)
		if err != nil {
			return nil, err
		}
		req := vault.UpdatePositionRequest{
			BudgetID:   bud.ID,
			PositionID: pos.ID,
		}
		if flagProvided(fs, "on-budget") {
			val := *onBudget
			req.OnBudget = &val
		}
		if flagProvided(fs, "in-allocation") {
			val := *inAlloc
			req.InAllocation = &val
		}
		if flagProvided(fs, "asset-class") {
			raw := strings.TrimSpace(*clsRef)
			if raw == "" || strings.EqualFold(raw, "none") {
				empty := ""
				req.AssetClassOverrideID = &empty
			} else {
				view, err := v.GetAssetAllocation(bud.ID, 0)
				if err != nil {
					return nil, err
				}
				cls, err := resolveAssetClass(view, raw)
				if err != nil {
					return nil, err
				}
				cid := cls.ID
				req.AssetClassOverrideID = &cid
			}
		}
		if flagProvided(fs, "hidden") {
			val := *hidden
			req.Hidden = &val
		}
		if flagProvided(fs, "sortable-index") {
			val := *sortIdx
			req.SortableIndex = &val
		}
		if flagProvided(fs, "note") {
			val := *note
			req.Note = &val
		}
		return v.UpdatePosition(req)

	case "delete":
		fs := newFlagSet("positions delete")
		posRef := fs.String("position", "", "Position ID or 'Account:Asset' (required)")
		idRef := fs.String("id", "", "Position ID (alias for --position)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(*posRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		if ref == "" {
			return nil, errUsage("positions delete requires --position <id|account:asset>")
		}
		pos, err := resolvePosition(v, bud.ID, ref)
		if err != nil {
			return nil, err
		}
		if err := v.DeletePosition(bud.ID, pos.ID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": pos.ID}, nil

	case "reconcile":
		fs := newFlagSet("positions reconcile")
		posRef := fs.String("position", "", "Position ID or 'Account:Asset' (required)")
		qtyStr := fs.String("qty", "", "Target statement balance or units in decimal (required)")
		balStr := fs.String("balance", "", "Alias for --qty")
		date := fs.String("date", time.Now().Format("2006-01-02"), "Statement date YYYY-MM-DD")
		catRef := fs.String("category", "", "Optional category ID or name for on-budget adjustment")
		memo := fs.String("memo", "", "Optional adjustment memo")
		noAdj := fs.Bool("no-adjustment", false, "Fail if cleared quantity differs instead of posting an adjustment")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		rawQty := strings.TrimSpace(*qtyStr)
		if rawQty == "" {
			rawQty = strings.TrimSpace(*balStr)
		}
		if strings.TrimSpace(*posRef) == "" || rawQty == "" {
			return nil, errUsage("positions reconcile requires --position and --qty")
		}
		pos, err := resolvePosition(v, bud.ID, *posRef)
		if err != nil {
			return nil, err
		}
		if _, err := vault.ParseDecimal(rawQty); err != nil {
			return nil, errUsage("invalid --qty %q: %v", rawQty, err)
		}
		catID := ""
		if strings.TrimSpace(*catRef) != "" {
			catID, _, err = resolveCategoryID(v, bud.ID, *catRef)
			if err != nil {
				return nil, err
			}
		}
		return v.ReconcilePosition(vault.ReconcilePositionRequest{
			BudgetID:              bud.ID,
			PositionID:            pos.ID,
			StatementUnitsDecimal: rawQty,
			StatementDate:         strings.TrimSpace(*date),
			CategoryID:            catID,
			Memo:                  strings.TrimSpace(*memo),
			CreateAdjustmentIfDif: !*noAdj,
		})

	case "revalue":
		fs := newFlagSet("positions revalue")
		posRef := fs.String("position", "", "Position ID or 'Account:Asset' (required)")
		date := fs.String("date", time.Now().Format("2006-01-02"), "Revaluation date YYYY-MM-DD")
		memo := fs.String("memo", "", "Optional memo")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*posRef) == "" {
			return nil, errUsage("positions revalue requires --position")
		}
		pos, err := resolvePosition(v, bud.ID, *posRef)
		if err != nil {
			return nil, err
		}
		tx, err := v.RevaluePositionToMarketWithMemo(bud.ID, pos.ID, strings.TrimSpace(*date), strings.TrimSpace(*memo))
		if err != nil {
			return nil, err
		}
		if tx == nil {
			return map[string]any{"positionId": pos.ID, "deltaBaseMinor": 0, "revalued": false}, nil
		}
		return tx, nil

	default:
		return nil, errUsage("unknown positions subcommand %q (expected list | create | update | delete | reconcile | revalue)", sub)
	}
}

func cmdTxTrade(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("transactions trade")
	fromRef := fs.String("from-position", "", "Source position ID or 'Account:Asset' (required)")
	fromQtyStr := fs.String("from-qty", "", "Positive decimal quantity leaving source position (required)")
	toRef := fs.String("to-position", "", "Destination position ID or 'Account:Asset' (required)")
	toQtyStr := fs.String("to-qty", "", "Positive decimal quantity entering destination position (required)")
	feeStr := fs.String("fee", "", "Optional brokerage fee in source cash currency decimal units")
	feeCatRef := fs.String("fee-category", "", "Optional budget category ID or name for fee split")
	catRef := fs.String("category", "", "Optional budget category ID or name (for On-Budget <-> Off-Budget)")
	date := fs.String("date", time.Now().Format("2006-01-02"), "Trade date YYYY-MM-DD")
	cleared := fs.String("cleared", "Cleared", "Cleared status (Uncleared|Cleared|Reconciled)")
	memo := fs.String("memo", "", "Optional memo")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	if strings.TrimSpace(*fromRef) == "" || strings.TrimSpace(*fromQtyStr) == "" ||
		strings.TrimSpace(*toRef) == "" || strings.TrimSpace(*toQtyStr) == "" {
		return nil, errUsage("transactions trade requires --from-position, --from-qty, --to-position, and --to-qty")
	}
	fromPos, err := resolvePosition(v, bud.ID, *fromRef)
	if err != nil {
		return nil, err
	}
	toPos, err := resolvePosition(v, bud.ID, *toRef)
	if err != nil {
		return nil, err
	}
	rawFromQty := strings.TrimSpace(*fromQtyStr)
	rawToQty := strings.TrimSpace(*toQtyStr)
	rawFee := strings.TrimSpace(*feeStr)
	if d, err := vault.ParseDecimal(rawFromQty); err != nil || !d.IsPos() {
		return nil, errUsage("invalid --from-qty %q: expected positive decimal", rawFromQty)
	}
	if d, err := vault.ParseDecimal(rawToQty); err != nil || !d.IsPos() {
		return nil, errUsage("invalid --to-qty %q: expected positive decimal", rawToQty)
	}
	if rawFee != "" {
		if d, err := vault.ParseDecimal(rawFee); err != nil || d.IsNeg() {
			return nil, errUsage("invalid --fee %q: expected non-negative decimal", rawFee)
		}
	}
	feeCatID := ""
	if strings.TrimSpace(*feeCatRef) != "" {
		feeCatID, _, err = resolveCategoryID(v, bud.ID, *feeCatRef)
		if err != nil {
			return nil, err
		}
	}
	catID := ""
	if strings.TrimSpace(*catRef) != "" {
		catID, _, err = resolveCategoryID(v, bud.ID, *catRef)
		if err != nil {
			return nil, err
		}
	}
	return v.CreateTradeOrConvert(vault.TradeOrConvertRequest{
		BudgetID:         bud.ID,
		Date:             strings.TrimSpace(*date),
		FromPositionID:   fromPos.ID,
		FromUnitsDecimal: rawFromQty,
		ToPositionID:     toPos.ID,
		ToUnitsDecimal:   rawToQty,
		FeeDecimal:       rawFee,
		FeeCategoryID:    feeCatID,
		CategoryID:       catID,
		Cleared:          strings.TrimSpace(*cleared),
		Memo:             strings.TrimSpace(*memo),
	})
}

func cmdAllocationLinkCategory(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("allocation link-category")
	catRef := fs.String("category", "", "Budget category ID or name (required)")
	clsRef := fs.String("asset-class", "", "Asset class ID or name (omit or 'none' to unlink)")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	if strings.TrimSpace(*catRef) == "" {
		return nil, errUsage("allocation link-category requires --category")
	}
	catID, catName, err := resolveCategoryID(v, bud.ID, *catRef)
	if err != nil {
		return nil, err
	}
	clsID := ""
	rawCls := strings.TrimSpace(*clsRef)
	if rawCls != "" && !strings.EqualFold(rawCls, "none") {
		view, err := v.GetAssetAllocation(bud.ID, 0)
		if err != nil {
			return nil, err
		}
		cls, err := resolveAssetClass(view, rawCls)
		if err != nil {
			return nil, err
		}
		clsID = cls.ID
	}
	if err := v.SetCategoryAllocationAssetClass(bud.ID, catID, clsID); err != nil {
		return nil, err
	}
	return map[string]any{
		"categoryId":   catID,
		"categoryName": catName,
		"assetClassId": clsID,
	}, nil
}
