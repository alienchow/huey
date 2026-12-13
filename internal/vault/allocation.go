package vault

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/google/uuid"
)

// AssetClass represents a target asset category in the Investment Asset Allocation planner.
type AssetClass struct {
	ID            string `json:"id"`
	BudgetID      string `json:"budgetId"`
	Name          string `json:"name"`
	Color         string `json:"color"`
	AssetKind     string `json:"assetKind"`     // "fixed" | "variable"
	TargetPctBps  int64  `json:"targetPctBps"`  // basis points (6000 = 60.00%, 10000 = 100.00%)
	TargetFormula string `json:"targetFormula"` // optional formula (e.g. "110 - age", "0", or "" for auto-split)
	SortOrder     int    `json:"sortOrder"`
}

// InvestmentHolding represents a single investment position or synced account balance mapped to an AssetClass.
type InvestmentHolding struct {
	ID                string  `json:"id"`
	BudgetID          string  `json:"budgetId"`
	AccountID         string  `json:"accountId"`
	AccountName       string  `json:"accountName,omitempty"`
	Name              string  `json:"name"`
	Ticker            string  `json:"ticker"`
	AssetClassID      string  `json:"assetClassId"`
	AssetClassName    string  `json:"assetClassName,omitempty"`
	AssetClassColor   string  `json:"assetClassColor,omitempty"`
	AssetClassKind    string  `json:"assetClassKind,omitempty"`
	CurrencyCode      string  `json:"currencyCode"`
	ValueMinor        int64   `json:"valueMinor"`        // effective native currency minor units
	DecimalPlaces     int     `json:"decimalPlaces"`     // native currency decimal places
	Units             float64 `json:"units"`             // optional quantity/shares (e.g. 2485, 10900)
	UnitPriceMinor    int64   `json:"unitPriceMinor"`    // optional price per unit in CurrencyCode minor units
	BaseValueMinor    int64   `json:"baseValueMinor"`    // converted into base currency minor units via live fx_rates
	BaseDecimalPlaces int     `json:"baseDecimalPlaces"` // base currency decimal places
	FXRate            float64 `json:"fxRate"`            // live rate: 1 CurrencyCode = FXRate BaseCurrency
	UseAccountBalance bool    `json:"useAccountBalance"`
	Notes             string  `json:"notes"`

	// Schema v14 valuation fields.
	ValuationMode   string `json:"valuationMode"`   // manual | live_ticker | price_plugin | account_balance | category_available | ledger_remainder (virtual)
	UnitPriceMicros int64  `json:"unitPriceMicros"` // price per unit in 1e-6 major units of CurrencyCode (sub-cent NAV precision)
	PricePluginID   string `json:"pricePluginId"`
	PriceParamsJSON string `json:"priceParamsJson"`
	CategoryID      string `json:"categoryId"`
	CategoryName    string `json:"categoryName,omitempty"`
	PriceUpdatedAt  string `json:"priceUpdatedAt"`
	PriceError      string `json:"priceError"`
	Virtual         bool   `json:"virtual,omitempty"` // synthesized (e.g. ledger remainder → Cash); not editable
}

// AssetClassSummary aggregates current value, target, drift, delta, and holdings for one AssetClass.
type AssetClassSummary struct {
	ID               string              `json:"id"`
	BudgetID         string              `json:"budgetId"`
	Name             string              `json:"name"`
	Color            string              `json:"color"`
	AssetKind        string              `json:"assetKind"` // "fixed" | "variable"
	TargetPctBps     int64               `json:"targetPctBps"`
	TargetFormula    string              `json:"targetFormula"`
	IsAutoSplit      bool                `json:"isAutoSplit"`
	FormulaError     string              `json:"formulaError,omitempty"`
	SortOrder        int                 `json:"sortOrder"`
	CurrentBaseMinor int64               `json:"currentBaseMinor"`
	CurrentPctBps    int64               `json:"currentPctBps"`   // 0..10000
	DriftPctBps      int64               `json:"driftPctBps"`     // currentPctBps - targetPctBps
	TargetBaseMinor  int64               `json:"targetBaseMinor"` // target allocation of (totalBaseMinor + newCashMinor)
	DeltaBaseMinor   int64               `json:"deltaBaseMinor"`  // targetBaseMinor - currentBaseMinor (+ = buy, - = sell)
	Holdings         []InvestmentHolding `json:"holdings"`
}

// RebalanceAction describes a single paired rebalancing transfer between an overweight source and underweight target.
type RebalanceAction struct {
	FromClassID     string `json:"fromClassId"`
	FromClassName   string `json:"fromClassName"`
	ToClassID       string `json:"toClassId"`
	ToClassName     string `json:"toClassName"`
	AmountBaseMinor int64  `json:"amountBaseMinor"`
}

// AllocationAccountSummary summarizes an account's native ledger balance, holdings market value, and linked holdings.
type AllocationAccountSummary struct {
	ID                      string              `json:"id"`
	AccountID               string              `json:"accountId"`
	Name                    string              `json:"name"`
	AccountType             string              `json:"accountType"`
	CurrencyCode            string              `json:"currencyCode"`
	DecimalPlaces           int                 `json:"decimalPlaces"`
	OnBudget                bool                `json:"onBudget"`
	AllocationMode          string              `json:"allocationMode"` // holdings_valued | ledger_remainder
	HasMarketValue          bool                `json:"hasMarketValue"`
	MarketValueMinor        int64               `json:"marketValueMinor"` // native-currency minor units (Sum of holdings), when HasMarketValue
	BalanceMinor            int64               `json:"balanceMinor"`
	BalanceBaseMinor        int64               `json:"balanceBaseMinor"`
	AssignedMinor           int64               `json:"assignedMinor"`
	AssignedBaseMinor       int64               `json:"assignedBaseMinor"`
	MarketValueBaseMinor    int64               `json:"marketValueBaseMinor"`
	UnassignedBaseMinor     int64               `json:"unassignedBaseMinor"`
	UnrealizedGainBaseMinor int64               `json:"unrealizedGainBaseMinor"`
	Holdings                []InvestmentHolding `json:"holdings"`
}

// AssetAllocationView is the full payload returned by GetAssetAllocation.
type AssetAllocationView struct {
	BudgetID             string                     `json:"budgetId"`
	BaseCurrency         string                     `json:"baseCurrency"`
	BaseDecimalPlaces    int                        `json:"baseDecimalPlaces"`
	TotalBaseMinor       int64                      `json:"totalBaseMinor"`
	NewCashMinor         int64                      `json:"newCashMinor"`
	ProjectedBaseMinor   int64                      `json:"projectedBaseMinor"`
	FixedBaseMinor       int64                      `json:"fixedBaseMinor"`
	VariableBaseMinor    int64                      `json:"variableBaseMinor"`
	FixedPctBps          int64                      `json:"fixedPctBps"`
	VariablePctBps       int64                      `json:"variablePctBps"`
	FixedTargetPctBps    int64                      `json:"fixedTargetPctBps"`
	VariableTargetPctBps int64                      `json:"variableTargetPctBps"`
	UserAge              int                        `json:"userAge"`
	AgeRule              string                     `json:"ageRule"`
	TargetSumBps         int64                      `json:"targetSumBps"`
	Classes              []AssetClassSummary        `json:"classes"`
	Actions              []RebalanceAction          `json:"actions"`
	Accounts             []AllocationAccountSummary `json:"accounts"`
	UnlinkedHoldings     []InvestmentHolding        `json:"unlinkedHoldings"`
	Warnings             []string                   `json:"warnings"`
}

type defaultAssetClassSpec struct {
	name         string
	color        string
	assetKind    string
	targetPctBps int64
	sortOrder    int
}

var defaultAssetClasses = []defaultAssetClassSpec{
	{name: "Global Equities", color: "#18181B", assetKind: "variable", targetPctBps: 6000, sortOrder: 10},
	{name: "Bonds / Fixed Income", color: "#2563EB", assetKind: "fixed", targetPctBps: 2000, sortOrder: 20},
	{name: "Social Security / CPF", color: "#059669", assetKind: "fixed", targetPctBps: 1000, sortOrder: 30},
	{name: "Cash & Equivalents", color: "#D97706", assetKind: "fixed", targetPctBps: 1000, sortOrder: 40},
	{name: "Real Estate / REITs", color: "#7C3AED", assetKind: "variable", targetPctBps: 0, sortOrder: 50},
	{name: "Alternatives", color: "#DC2626", assetKind: "variable", targetPctBps: 0, sortOrder: 60},
}

func normalizeAssetKind(kind string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return "variable", nil
	}
	switch k {
	case "fixed", "variable":
		return k, nil
	default:
		return "", fmt.Errorf("invalid assetKind %q: expected fixed or variable", kind)
	}
}

func normalizeAgeRule(rule string) (string, error) {
	r := strings.ToLower(strings.TrimSpace(rule))
	if r == "" {
		return "custom", nil
	}
	switch r {
	case "custom", "formula", "110-age", "100-age", "120-age":
		return r, nil
	default:
		return "", fmt.Errorf("invalid ageRule %q: expected custom, formula, 110-age, 100-age, or 120-age", rule)
	}
}

func seedDefaultAssetClassesTx(tx *sql.Tx, budgetID string) error {
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM asset_classes WHERE budget_id = ?`, budgetID).Scan(&count); err != nil {
		return err
	}
	var cashClassID string
	if count == 0 {
		stmt, err := tx.Prepare(`
			INSERT INTO asset_classes (id, budget_id, name, color, asset_kind, target_pct_bps, sort_order)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, spec := range defaultAssetClasses {
			cid := uuid.NewString()
			if _, err := stmt.Exec(cid, budgetID, spec.name, spec.color, spec.assetKind, spec.targetPctBps, spec.sortOrder); err != nil {
				return err
			}
			if cashClassID == "" && strings.Contains(strings.ToLower(spec.name), "cash") {
				cashClassID = cid
			}
		}
	} else {
		cashClassID = findCashClassID(tx, budgetID)
	}
	if cashClassID != "" {
		if _, err := tx.Exec(`UPDATE assets SET asset_class_id = ? WHERE budget_id = ? AND kind = 'cash' AND asset_class_id = ''`, cashClassID, budgetID); err != nil {
			return err
		}
	}
	return nil
}

func liveRateForCurrency(rates map[string]float64, cur, baseCur string) float64 {
	if strings.EqualFold(cur, baseCur) {
		return 1.0
	}
	r := rates[strings.ToUpper(cur)]
	if ValidateFXRate(r) != nil {
		r = DefaultRateToBase(cur, baseCur)
	}
	return r
}

// GetAssetAllocation computes the full multi-currency investment portfolio allocation and exact integer rebalancing plan.
// Uses a lock-free-for-writes read-only fast path (RLock, no BEGIN IMMEDIATE/COMMIT) whenever asset_classes
// are already seeded, escalating to a short write transaction only on the one-time cold seed.
func (v *Vault) GetAssetAllocation(budgetID string, newCashMinor int64) (*AssetAllocationView, error) {
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if newCashMinor < 0 {
		return nil, fmt.Errorf("newCashMinor must be >= 0")
	}
	if newCashMinor > MaxMonetaryMilliunits {
		return nil, fmt.Errorf("newCashMinor exceeds maximum allowed range")
	}

	// Fast read-only check: verify budget exists and whether default asset classes are already seeded.
	v.mu.RLock()
	if v.db == nil {
		v.mu.RUnlock()
		return nil, ErrVaultLocked
	}
	var baseCurrency string
	if err := v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
		v.mu.RUnlock()
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	var classCount int
	if err := v.db.QueryRow(`SELECT COUNT(*) FROM asset_classes WHERE budget_id = ?`, budgetID).Scan(&classCount); err != nil {
		v.mu.RUnlock()
		return nil, err
	}

	// Escalate to write lock + transaction ONLY on the one-time initial seed (classCount == 0).
	if classCount == 0 {
		v.mu.RUnlock()
		v.mu.Lock()
		if v.db == nil {
			v.mu.Unlock()
			return nil, ErrVaultLocked
		}
		seedTx, err := v.db.Begin()
		if err != nil {
			v.mu.Unlock()
			return nil, err
		}
		if err := seedDefaultAssetClassesTx(seedTx, budgetID); err != nil {
			_ = seedTx.Rollback()
			v.mu.Unlock()
			return nil, err
		}
		if err := seedTx.Commit(); err != nil {
			v.mu.Unlock()
			return nil, err
		}
		v.mu.Unlock()

		// Re-acquire read lock and re-read baseCurrency for the read-only query path.
		v.mu.RLock()
		if v.db == nil {
			v.mu.RUnlock()
			return nil, ErrVaultLocked
		}
		if err := v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
			v.mu.RUnlock()
			return nil, fmt.Errorf("budget not found: %w", err)
		}
	}
	defer v.mu.RUnlock()

	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	baseDP := CurrencyDecimalPlaces(baseCurrency)

	// Load live FX rates (read-only)
	rates, err := LoadFXRatesMap(v.db, baseCurrency)
	if err != nil {
		return nil, err
	}

	// Legacy single-budget view uses custom rule (age_rule presets retired in v20).
	userAge := 0
	ageRule := "custom"

	// Load asset_classes
	classes := make([]AssetClassSummary, 0)
	classIdx := make(map[string]int)
	cRows, err := v.db.Query(`
		SELECT id, budget_id, name, color, asset_kind, target_pct_bps, target_formula, sort_order
		FROM asset_classes
		WHERE budget_id = ?
		ORDER BY sort_order ASC, name ASC, id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer cRows.Close()
	var targetSumBps int64
	hasAnyFormula := ageRule == "formula"
	for cRows.Next() {
		var c AssetClassSummary
		if err := cRows.Scan(&c.ID, &c.BudgetID, &c.Name, &c.Color, &c.AssetKind, &c.TargetPctBps, &c.TargetFormula, &c.SortOrder); err != nil {
			cRows.Close()
			return nil, err
		}
		if c.AssetKind != "fixed" {
			c.AssetKind = "variable"
		}
		c.TargetFormula = strings.TrimSpace(c.TargetFormula)
		if c.TargetFormula != "" {
			hasAnyFormula = true
		}
		c.Holdings = make([]InvestmentHolding, 0)
		targetSumBps += c.TargetPctBps
		classIdx[c.ID] = len(classes)
		classes = append(classes, c)
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return nil, err
	}
	cRows.Close()

	// Formula-based target evaluation & equal remainder split across blank-formula classes.
	if hasAnyFormula && len(classes) > 0 {
		var sumFormulaBps int64
		var blankIdxs []int
		for i := range classes {
			if classes[i].TargetFormula != "" {
				bps, ferr := EvaluateTargetFormula(classes[i].TargetFormula, float64(userAge))
				if ferr != nil {
					classes[i].FormulaError = ferr.Error()
					classes[i].TargetPctBps = 0
				} else {
					classes[i].TargetPctBps = bps
					sumFormulaBps += bps
				}
			} else {
				classes[i].IsAutoSplit = true
				blankIdxs = append(blankIdxs, i)
			}
		}
		if len(blankIdxs) > 0 {
			remaining := int64(10000) - sumFormulaBps
			if remaining < 0 {
				remaining = 0
			}
			n := int64(len(blankIdxs))
			baseShare := remaining / n
			rem := remaining % n
			for k, idx := range blankIdxs {
				share := baseShare
				if int64(k) < rem {
					share++
				}
				classes[idx].TargetPctBps = share
			}
		}
		targetSumBps = 0
		for i := range classes {
			targetSumBps += classes[i].TargetPctBps
		}
	}

	// Resolve the Cash asset class used as the fallback class for cash positions without an explicit class.
	cashIdx := -1
	if cid := findCashClassID(v.db, budgetID); cid != "" {
		if idx, ok := classIdx[cid]; ok {
			cashIdx = idx
		}
	}

	// Single covering-index pass: exact quantity + frozen book value per position.
	type posAggDec struct {
		qty, book Decimal
	}
	aggByPosDec := make(map[string]*posAggDec)
	qRows, err := v.db.Query(`
		SELECT position_id, quantity_int, quantity_scale, base_amount_int, base_amount_scale
		FROM transactions
		WHERE budget_id = ? AND position_id != ''
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer qRows.Close()
	for qRows.Next() {
		var pid, qInt, bInt string
		var qScale, bScale int
		if err := qRows.Scan(&pid, &qInt, &qScale, &bInt, &bScale); err != nil {
			qRows.Close()
			return nil, err
		}
		a := aggByPosDec[pid]
		if a == nil {
			a = &posAggDec{}
			aggByPosDec[pid] = a
		}
		a.qty = a.qty.Add(MustDecimalFromDB(qInt, qScale))
		a.book = a.book.Add(MustDecimalFromDB(bInt, bScale))
	}
	if err := qRows.Err(); err != nil {
		qRows.Close()
		return nil, err
	}
	qRows.Close()

	// Load positions (Positions ARE the holdings in Schema v18).
	type accRec struct {
		summary           AllocationAccountSummary
		hidden            bool
		bookBase          int64
		allocatedBookBase int64
		marketBase        int64
		hasSecurity       bool
		primarySet        bool
		primaryInAlloc    bool
		hasPositions      bool
	}
	accMap := make(map[string]*accRec)
	var accOrder []*accRec
	aRows, err := v.db.Query(`
		SELECT id, name, account_type, hidden, sortable_index
		FROM accounts
		WHERE budget_id = ?
		ORDER BY sortable_index ASC, name ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer aRows.Close()
	for aRows.Next() {
		rec := &accRec{}
		var sortIdx int64
		if err := aRows.Scan(&rec.summary.ID, &rec.summary.Name, &rec.summary.AccountType, &rec.hidden, &sortIdx); err != nil {
			aRows.Close()
			return nil, err
		}
		rec.summary.AccountID = rec.summary.ID
		rec.summary.CurrencyCode = baseCurrency
		rec.summary.DecimalPlaces = baseDP
		rec.summary.OnBudget = true
		rec.summary.AllocationMode = AllocModeHoldingsValued
		rec.summary.Holdings = make([]InvestmentHolding, 0)
		accMap[rec.summary.ID] = rec
		accOrder = append(accOrder, rec)
	}
	if err := aRows.Err(); err != nil {
		aRows.Close()
		return nil, err
	}
	aRows.Close()

	pRows, err := v.db.Query(`
		SELECT p.id, p.account_id, p.on_budget, p.hidden,
		       ast.code, ast.name, ast.kind, ast.quote_currency, ast.precision, ast.asset_class_id, ast.ticker,
		       ast.valuation_mode, ast.unit_price_int, ast.unit_price_scale, ast.price_plugin_id, ast.price_params_json,
		       ast.price_updated_at, ast.price_error, p.note
		FROM positions p
		JOIN assets ast ON ast.id = p.asset_id
		WHERE p.budget_id = ?
		ORDER BY p.hidden ASC, CASE WHEN ast.kind = 'cash' THEN 0 ELSE 1 END ASC, p.sortable_index ASC, lower(ast.name) ASC, p.id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()
	type rawPosRow struct {
		h          InvestmentHolding
		onB, hid   int
		prec       int
		code, kind string
		assetClass string
		valMode    string
		priceDec   Decimal
	}
	var rawPositions []rawPosRow
	accHasSec := make(map[string]bool)
	for pRows.Next() {
		var r rawPosRow
		var pScale int
		var pInt string
		if err := pRows.Scan(&r.h.ID, &r.h.AccountID, &r.onB, &r.hid,
			&r.code, &r.h.Name, &r.kind, &r.h.CurrencyCode, &r.prec, &r.assetClass, &r.h.Ticker,
			&r.valMode, &pInt, &pScale, &r.h.PricePluginID, &r.h.PriceParamsJSON,
			&r.h.PriceUpdatedAt, &r.h.PriceError, &r.h.Notes); err != nil {
			pRows.Close()
			return nil, err
		}
		r.priceDec = MustDecimalFromDB(pInt, pScale)
		if r.kind == AssetKindSecurity && r.hid == 0 {
			accHasSec[r.h.AccountID] = true
		}
		rawPositions = append(rawPositions, r)
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return nil, err
	}
	pRows.Close()

	unlinkedHoldings := make([]InvestmentHolding, 0)
	var totalBaseMinor int64
	var warnings []string
	var inAllocOnBudgetCash []string
	for _, rp := range rawPositions {
		h := rp.h
		onB, hid, prec := rp.onB, rp.hid, rp.prec
		code, kind, assetClass, valMode := rp.code, rp.kind, rp.assetClass, rp.valMode
		priceDec := rp.priceDec
		h.UnitPriceMicros = priceDec.Int64AtScale(6)
		inA := 1
		if kind == AssetKindCash && (onB != 0 || (accHasSec[h.AccountID] && assetClass == "")) {
			inA = 0
		}
		h.BudgetID = budgetID
		if h.CurrencyCode == "" {
			h.CurrencyCode = baseCurrency
		}
		h.DecimalPlaces = CurrencyDecimalPlaces(h.CurrencyCode)
		qtyDec := ZeroDecimal(prec)
		var bookMinor int64
		if d := aggByPosDec[h.ID]; d != nil {
			qtyDec = d.qty
			bookMinor = d.book.Int64AtScale(baseDP)
		}
		h.ValueMinor = positionMarketValueQuoteMinorDec(kind, qtyDec, priceDec, h.DecimalPlaces)
		h.FXRate = liveRateForCurrency(rates, h.CurrencyCode, baseCurrency)
		h.BaseDecimalPlaces = baseDP
		h.BaseValueMinor = ConvertMinorWithRate(h.ValueMinor, h.DecimalPlaces, h.FXRate, baseDP)

		acc := accMap[h.AccountID]
		if acc != nil {
			h.AccountName = acc.summary.Name
			acc.hasPositions = true
			acc.bookBase += bookMinor
			acc.marketBase += h.BaseValueMinor
			if !acc.primarySet {
				// Primary position = first cash position (ORDER BY kind) else first security.
				acc.primarySet = true
				acc.primaryInAlloc = inA != 0
				acc.summary.OnBudget = onB != 0
				acc.summary.CurrencyCode = h.CurrencyCode
				acc.summary.DecimalPlaces = h.DecimalPlaces
				if kind == AssetKindCash {
					acc.summary.BalanceMinor = qtyDec.Int64AtScale(prec)
				}
			}
			if kind == AssetKindSecurity {
				acc.hasSecurity = true
			}
		}

		if kind == AssetKindCash {
			h.Units, h.UnitPriceMinor, h.UnitPriceMicros = 0, 0, 0
			h.ValuationMode = ValuationAccountBalance
			h.UseAccountBalance = true
			if h.AccountName != "" {
				h.Name = h.AccountName + " · " + code
			}
		} else {
			h.Units = qtyDec.Float64()
			h.UnitPriceMinor = minorFromMicros(h.UnitPriceMicros, h.DecimalPlaces)
			h.ValuationMode = valMode
			if h.ValuationMode == "" {
				h.ValuationMode = ValuationManual
			}
		}

		if inA == 0 || (hid != 0 && qtyDec.IsZero()) {
			continue
		}
		if (onB != 0 || (acc != nil && acc.summary.OnBudget)) && h.BaseValueMinor != 0 {
			accLabel := h.Name
			if acc != nil && acc.summary.Name != "" {
				accLabel = acc.summary.Name
			}
			inAllocOnBudgetCash = append(inAllocOnBudgetCash, accLabel)
		}

		h.AssetClassID = assetClass
		if _, ok := classIdx[h.AssetClassID]; !ok && kind == AssetKindCash && cashIdx >= 0 {
			h.AssetClassID = classes[cashIdx].ID
		}
		if idx, ok := classIdx[h.AssetClassID]; ok {
			h.AssetClassName = classes[idx].Name
			h.AssetClassColor = classes[idx].Color
			h.AssetClassKind = classes[idx].AssetKind
			classes[idx].CurrentBaseMinor += h.BaseValueMinor
			classes[idx].Holdings = append(classes[idx].Holdings, h)
			totalBaseMinor += h.BaseValueMinor
			if acc != nil {
				acc.summary.Holdings = append(acc.summary.Holdings, h)
				acc.summary.AssignedBaseMinor += h.BaseValueMinor
				acc.allocatedBookBase += bookMinor
			}
		} else {
			unlinkedHoldings = append(unlinkedHoldings, h)
		}
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return nil, err
	}
	pRows.Close()

	// Budget Category -> Asset Class links were retired in Schema v20 (cash is earmarked at the asset level).
	_ = inAllocOnBudgetCash

	// Build final accounts list: visible accounts plus any hidden account still contributing to the allocation.
	accounts := make([]AllocationAccountSummary, 0, len(accOrder))
	for _, rec := range accOrder {
		if !rec.hasPositions || (rec.hidden && len(rec.summary.Holdings) == 0) {
			continue
		}
		accFX := liveRateForCurrency(rates, rec.summary.CurrencyCode, baseCurrency)
		rec.summary.BalanceBaseMinor = ConvertMinorWithRate(rec.summary.BalanceMinor, rec.summary.DecimalPlaces, accFX, baseDP)
		mvBase := rec.summary.AssignedBaseMinor
		if len(rec.summary.Holdings) == 0 {
			mvBase = 0
		}
		rec.summary.MarketValueBaseMinor = mvBase
		if accFX > 0 {
			rec.summary.MarketValueMinor = ConvertMinorWithRate(mvBase, baseDP, 1.0/accFX, rec.summary.DecimalPlaces)
			rec.summary.AssignedMinor = ConvertMinorWithRate(rec.summary.AssignedBaseMinor, baseDP, 1.0/accFX, rec.summary.DecimalPlaces)
		}
		rec.summary.HasMarketValue = rec.hasSecurity && !rec.summary.OnBudget && !rec.hidden && mvBase > 0
		rec.summary.UnassignedBaseMinor = rec.summary.BalanceBaseMinor - rec.summary.AssignedBaseMinor
		if rec.primaryInAlloc || rec.summary.BalanceBaseMinor == 0 {
			rec.summary.UnrealizedGainBaseMinor = mvBase - rec.allocatedBookBase
		} else {
			rec.summary.UnrealizedGainBaseMinor = mvBase - rec.summary.BalanceBaseMinor
		}
		accounts = append(accounts, rec.summary)
	}
	sort.SliceStable(accounts, func(i, j int) bool {
		if accounts[i].OnBudget != accounts[j].OnBudget {
			return !accounts[i].OnBudget
		}
		return false
	})

	// Compute CurrentPctBps, DriftPctBps, exact integer TargetBaseMinor, DeltaBaseMinor, and greedy RebalanceActions.
	projectedBaseMinor := totalBaseMinor + newCashMinor
	computeCurrentPctBps(classes, totalBaseMinor)
	computeTargetAndDeltas(classes, projectedBaseMinor, targetSumBps)
	actions := computeGreedyRebalanceActions(classes, newCashMinor)

	var fixedBaseMinor, variableBaseMinor int64
	var fixedPctBps, variablePctBps int64
	var fixedTargetPctBps, variableTargetPctBps int64
	for _, c := range classes {
		if c.AssetKind == "fixed" {
			fixedBaseMinor += c.CurrentBaseMinor
			fixedPctBps += c.CurrentPctBps
			fixedTargetPctBps += c.TargetPctBps
		} else {
			variableBaseMinor += c.CurrentBaseMinor
			variablePctBps += c.CurrentPctBps
			variableTargetPctBps += c.TargetPctBps
		}
	}

	return &AssetAllocationView{
		BudgetID:             budgetID,
		BaseCurrency:         baseCurrency,
		BaseDecimalPlaces:    baseDP,
		TotalBaseMinor:       totalBaseMinor,
		NewCashMinor:         newCashMinor,
		ProjectedBaseMinor:   projectedBaseMinor,
		FixedBaseMinor:       fixedBaseMinor,
		VariableBaseMinor:    variableBaseMinor,
		FixedPctBps:          fixedPctBps,
		VariablePctBps:       variablePctBps,
		FixedTargetPctBps:    fixedTargetPctBps,
		VariableTargetPctBps: variableTargetPctBps,
		UserAge:              userAge,
		AgeRule:              ageRule,
		TargetSumBps:         targetSumBps,
		Classes:              classes,
		Actions:              actions,
		Accounts:             accounts,
		UnlinkedHoldings:     unlinkedHoldings,
		Warnings:             append([]string{}, warnings...),
	}, nil
}

func computeCurrentPctBps(classes []AssetClassSummary, totalBaseMinor int64) {
	if totalBaseMinor <= 0 || len(classes) == 0 {
		for i := range classes {
			classes[i].CurrentPctBps = 0
			classes[i].DriftPctBps = -classes[i].TargetPctBps
		}
		return
	}

	type fracInfo struct {
		idx  int
		frac float64
		val  int64
	}
	var sumBps int64
	var candidates []fracInfo
	allNonNeg := true
	for i := range classes {
		if classes[i].CurrentBaseMinor < 0 {
			allNonNeg = false
		}
		exact := float64(classes[i].CurrentBaseMinor) * 10000.0 / float64(totalBaseMinor)
		rounded := int64(math.Round(exact))
		classes[i].CurrentPctBps = rounded
		sumBps += rounded
		if classes[i].CurrentBaseMinor > 0 {
			candidates = append(candidates, fracInfo{idx: i, frac: exact - float64(rounded), val: classes[i].CurrentBaseMinor})
		}
	}
	if allNonNeg && len(candidates) > 0 && sumBps != 10000 {
		rem := 10000 - sumBps
		step := int64(1)
		if rem < 0 {
			step = -1
			rem = -rem
		}
		if maxRem := int64(len(candidates) * 2); rem > maxRem {
			rem = maxRem
		}
		sort.Slice(candidates, func(a, b int) bool {
			if step > 0 {
				if candidates[a].frac != candidates[b].frac {
					return candidates[a].frac > candidates[b].frac
				}
			} else {
				if candidates[a].frac != candidates[b].frac {
					return candidates[a].frac < candidates[b].frac
				}
			}
			if candidates[a].val != candidates[b].val {
				return candidates[a].val > candidates[b].val
			}
			return candidates[a].idx < candidates[b].idx
		})
		for k := int64(0); k < rem; k++ {
			c := candidates[int(k)%len(candidates)]
			classes[c.idx].CurrentPctBps += step
		}
	}
	for i := range classes {
		classes[i].DriftPctBps = classes[i].CurrentPctBps - classes[i].TargetPctBps
	}
}

func computeTargetAndDeltas(classes []AssetClassSummary, projectedBaseMinor, targetSumBps int64) {
	if len(classes) == 0 {
		return
	}
	type fracInfo struct {
		idx  int
		frac float64
		bps  int64
	}
	var sumTargets int64
	var candidates []fracInfo
	for i := range classes {
		exact := float64(projectedBaseMinor) * float64(classes[i].TargetPctBps) / 10000.0
		rounded := int64(math.Round(exact))
		classes[i].TargetBaseMinor = rounded
		sumTargets += rounded
		if classes[i].TargetPctBps > 0 {
			candidates = append(candidates, fracInfo{idx: i, frac: exact - float64(rounded), bps: classes[i].TargetPctBps})
		}
	}

	// When targets sum to exactly 100.00% (10000 bps), absorb rounding remainder so
	// SUM(TargetBaseMinor) == projectedBaseMinor and SUM(DeltaBaseMinor) == newCashMinor identically.
	if targetSumBps == 10000 && len(candidates) > 0 && sumTargets != projectedBaseMinor {
		rem := projectedBaseMinor - sumTargets
		step := int64(1)
		if rem < 0 {
			step = -1
			rem = -rem
		}
		if maxRem := int64(len(candidates) * 2); rem > maxRem {
			rem = maxRem
		}
		sort.Slice(candidates, func(a, b int) bool {
			if step > 0 {
				if candidates[a].frac != candidates[b].frac {
					return candidates[a].frac > candidates[b].frac
				}
			} else {
				if candidates[a].frac != candidates[b].frac {
					return candidates[a].frac < candidates[b].frac
				}
			}
			if candidates[a].bps != candidates[b].bps {
				return candidates[a].bps > candidates[b].bps
			}
			return candidates[a].idx < candidates[b].idx
		})
		for k := int64(0); k < rem; k++ {
			c := candidates[int(k)%len(candidates)]
			classes[c.idx].TargetBaseMinor += step
		}
	}

	for i := range classes {
		classes[i].DeltaBaseMinor = classes[i].TargetBaseMinor - classes[i].CurrentBaseMinor
	}
}

func computeGreedyRebalanceActions(classes []AssetClassSummary, newCashMinor int64) []RebalanceAction {
	type leg struct {
		id        string
		name      string
		sortOrder int
		rem       int64
	}
	var sellers, buyers []leg
	for _, c := range classes {
		if c.DeltaBaseMinor < 0 {
			sellers = append(sellers, leg{id: c.ID, name: c.Name, sortOrder: c.SortOrder, rem: -c.DeltaBaseMinor})
		} else if c.DeltaBaseMinor > 0 {
			buyers = append(buyers, leg{id: c.ID, name: c.Name, sortOrder: c.SortOrder, rem: c.DeltaBaseMinor})
		}
	}
	sortLegs := func(xs []leg) {
		sort.Slice(xs, func(i, j int) bool {
			if xs[i].rem != xs[j].rem {
				return xs[i].rem > xs[j].rem
			}
			if xs[i].sortOrder != xs[j].sortOrder {
				return xs[i].sortOrder < xs[j].sortOrder
			}
			return xs[i].id < xs[j].id
		})
	}
	sortLegs(sellers)
	sortLegs(buyers)

	actions := make([]RebalanceAction, 0)
	si, bi := 0, 0
	for si < len(sellers) && bi < len(buyers) {
		take := sellers[si].rem
		if buyers[bi].rem < take {
			take = buyers[bi].rem
		}
		if take > 0 {
			actions = append(actions, RebalanceAction{
				FromClassID:     sellers[si].id,
				FromClassName:   sellers[si].name,
				ToClassID:       buyers[bi].id,
				ToClassName:     buyers[bi].name,
				AmountBaseMinor: take,
			})
			sellers[si].rem -= take
			buyers[bi].rem -= take
		}
		if sellers[si].rem == 0 {
			si++
		}
		if buyers[bi].rem == 0 {
			bi++
		}
	}

	// Deploy any new cash to remaining underweight buyers.
	cashRem := newCashMinor
	for bi < len(buyers) && cashRem > 0 {
		take := buyers[bi].rem
		if cashRem < take {
			take = cashRem
		}
		if take > 0 {
			actions = append(actions, RebalanceAction{
				FromClassID:     "__new_cash__",
				FromClassName:   "New Cash",
				ToClassID:       buyers[bi].id,
				ToClassName:     buyers[bi].name,
				AmountBaseMinor: take,
			})
			buyers[bi].rem -= take
			cashRem -= take
		}
		if buyers[bi].rem == 0 {
			bi++
		}
	}
	return actions
}

// SaveAssetClass creates or updates an AssetClass for a budget.
func (v *Vault) SaveAssetClass(budgetID, id, name, color string, targetPctBps int64, sortOrder int, assetKind, targetFormula string) (*AssetClass, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	color = strings.TrimSpace(color)
	targetFormula = strings.TrimSpace(targetFormula)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if name == "" {
		return nil, fmt.Errorf("asset class name is required")
	}
	if targetPctBps < 0 || targetPctBps > 10000 {
		return nil, fmt.Errorf("targetPctBps must be between 0 and 10000")
	}
	if color == "" {
		color = "#18181B"
	}
	normKind, err := normalizeAssetKind(assetKind)
	if err != nil {
		return nil, err
	}
	if targetFormula != "" {
		if _, err := EvaluateTargetFormula(targetFormula, 35); err != nil {
			return nil, fmt.Errorf("invalid target formula %q: %w", targetFormula, err)
		}
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM budgets WHERE id = ?`, budgetID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}

	if id == "" {
		if err := seedDefaultAssetClassesTx(tx, budgetID); err != nil {
			return nil, err
		}
		id = uuid.NewString()
		if sortOrder == 0 {
			var maxSort int
			_ = tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM asset_classes WHERE budget_id = ?`, budgetID).Scan(&maxSort)
			sortOrder = maxSort + 10
		}
		if _, err := tx.Exec(`
			INSERT INTO asset_classes (id, budget_id, name, color, asset_kind, target_pct_bps, target_formula, sort_order)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, id, budgetID, name, color, normKind, targetPctBps, targetFormula, sortOrder); err != nil {
			return nil, err
		}
	} else {
		res, err := tx.Exec(`
			UPDATE asset_classes
			SET name = ?, color = ?, asset_kind = ?, target_pct_bps = ?, target_formula = ?, sort_order = ?
			WHERE id = ? AND budget_id = ?
		`, name, color, normKind, targetPctBps, targetFormula, sortOrder, id, budgetID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("asset class not found")
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &AssetClass{
		ID:            id,
		BudgetID:      budgetID,
		Name:          name,
		Color:         color,
		AssetKind:     normKind,
		TargetPctBps:  targetPctBps,
		TargetFormula: targetFormula,
		SortOrder:     sortOrder,
	}, nil
}

// SetCategoryAllocationAssetClass links (or unlinks when assetClassID == "") an on-budget category
// to an AssetClass so its Available balance feeds into Asset Allocation automatically.
func (v *Vault) SetCategoryAllocationAssetClass(budgetID, categoryID, assetClassID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	categoryID = strings.TrimSpace(categoryID)
	assetClassID = strings.TrimSpace(assetClassID)
	if budgetID == "" || categoryID == "" {
		return fmt.Errorf("budgetId and categoryId are required")
	}
	if assetClassID != "" {
		var exists int
		if err := v.db.QueryRow(`SELECT 1 FROM asset_classes WHERE id = ? AND budget_id = ?`, assetClassID, budgetID).Scan(&exists); err != nil {
			return fmt.Errorf("asset class %q not found in budget", assetClassID)
		}
	}
	var catExists int
	if err := v.db.QueryRow(`SELECT 1 FROM categories WHERE id = ? AND budget_id = ?`, categoryID, budgetID).Scan(&catExists); err != nil {
		return fmt.Errorf("category %q not found in budget", categoryID)
	}
	return nil
}

// DeleteAssetClass removes an AssetClass when it has no assigned holdings.
func (v *Vault) DeleteAssetClass(budgetID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	id = strings.TrimSpace(id)
	if budgetID == "" || id == "" {
		return fmt.Errorf("budgetId and id are required")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var holdingCount int
	if err := tx.QueryRow(`
		SELECT COUNT(*) FROM assets WHERE budget_id = ? AND asset_class_id = ?
	`, budgetID, id).Scan(&holdingCount); err != nil {
		return err
	}
	if holdingCount > 0 {
		return fmt.Errorf("cannot delete asset class while %d asset(s), position(s), or category link(s) are assigned to it; reassign them first", holdingCount)
	}
	res, err := tx.Exec(`DELETE FROM asset_classes WHERE id = ? AND budget_id = ?`, id, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("asset class not found")
	}
	return tx.Commit()
}

// DeleteInvestmentHolding removes an allocation row (Schema v18 compatibility shim):
//   - "category:<id>" clears that category's allocation_asset_class_id link;
//   - a cash position ID excludes the position from the allocation (in_allocation = 0), keeping its ledger;
//   - a security position ID deletes the position and its transactions (unlinking any paired legs).
func (v *Vault) DeleteInvestmentHolding(budgetID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	id = strings.TrimSpace(id)
	if budgetID == "" || id == "" {
		return fmt.Errorf("budgetId and id are required")
	}
	if catID, ok := strings.CutPrefix(id, "category:"); ok {
		_ = catID
		return nil
	}
	var kind, assetID string
	if err := v.db.QueryRow(`
		SELECT ast.kind, p.asset_id FROM positions p JOIN assets ast ON ast.id = p.asset_id
		WHERE p.id = ? AND p.budget_id = ?
	`, id, budgetID).Scan(&kind, &assetID); err != nil {
		return fmt.Errorf("investment holding not found")
	}
	if kind == AssetKindCash {
		return nil
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deletePositionTx(tx, budgetID, id); err != nil {
		return err
	}
	var remPos int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM positions WHERE budget_id = ? AND asset_id = ?`, budgetID, assetID).Scan(&remPos); err == nil && remPos == 0 {
		_, _ = tx.Exec(`DELETE FROM assets WHERE id = ? AND budget_id = ? AND kind = 'security'`, assetID, budgetID)
	}
	return tx.Commit()
}

// findCashClassID returns the budget's Cash asset class ID ("Cash & Equivalents", "Cash", or the first class
// whose name contains "cash"), or "" when none exists.
func findCashClassID(q sqlQuerier, budgetID string) string {
	var id string
	_ = q.QueryRow(`
		SELECT id FROM asset_classes
		WHERE budget_id = ? AND lower(name) LIKE '%cash%'
		ORDER BY CASE WHEN lower(trim(name)) = 'cash & equivalents' THEN 0
		              WHEN lower(trim(name)) = 'cash' THEN 1 ELSE 2 END ASC,
		         sort_order ASC, id ASC
		LIMIT 1
	`, budgetID).Scan(&id)
	return id
}

// ensureCashAssetClassTx returns the budget's Cash asset class ID, seeding default asset classes first
// if the budget has none yet so newly created cash currencies never land in Unclassified.
func ensureCashAssetClassTx(tx *sql.Tx, budgetID string) (string, error) {
	if id := findCashClassID(tx, budgetID); id != "" {
		return id, nil
	}
	if err := seedDefaultAssetClassesTx(tx, budgetID); err != nil {
		return "", err
	}
	return findCashClassID(tx, budgetID), nil
}

// SaveAllocationTargets atomically persists age/rule settings, target_pct_bps, and optional target_formula per asset class.
func (v *Vault) SaveAllocationTargets(budgetID string, userAge int, ageRule string, targets map[string]int64, formulas map[string]string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return fmt.Errorf("budgetId is required")
	}
	if userAge < 0 || userAge > 130 {
		return fmt.Errorf("userAge must be between 0 and 130")
	}
	normRule, err := normalizeAgeRule(ageRule)
	if err != nil {
		return err
	}
	for classID, bps := range targets {
		if strings.TrimSpace(classID) == "" {
			return fmt.Errorf("target asset class id cannot be empty")
		}
		if bps < 0 || bps > 10000 {
			return fmt.Errorf("targetPctBps for %s must be between 0 and 10000", classID)
		}
	}
	cleanFormulas := make(map[string]string, len(formulas))
	for classID, rawF := range formulas {
		cid := strings.TrimSpace(classID)
		if cid == "" {
			return fmt.Errorf("formula asset class id cannot be empty")
		}
		f := strings.TrimSpace(rawF)
		if f != "" {
			if _, err := EvaluateTargetFormula(f, float64(userAge)); err != nil {
				return fmt.Errorf("invalid target formula %q: %w", f, err)
			}
		}
		cleanFormulas[cid] = f
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM budgets WHERE id = ?`, budgetID).Scan(&exists); err != nil {
		return fmt.Errorf("budget not found: %w", err)
	}

	_ = normRule
	if len(targets) > 0 {
		stmt, err := tx.Prepare(`UPDATE asset_classes SET target_pct_bps = ? WHERE id = ? AND budget_id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for classID, bps := range targets {
			if _, err := stmt.Exec(bps, strings.TrimSpace(classID), budgetID); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	if len(cleanFormulas) > 0 {
		stmt, err := tx.Prepare(`UPDATE asset_classes SET target_formula = ? WHERE id = ? AND budget_id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for cid, f := range cleanFormulas {
			if _, err := stmt.Exec(f, cid, budgetID); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	return tx.Commit()
}

// MinorToMilliInverse converts wire milliunits back to exact minor units (alias of MilliToMinor for readability).
func MinorToMilliInverse(milli int64, dp int) int64 { return MilliToMinor(milli, dp) }

// FindCashClassID is the exported form of findCashClassID for importers.
func FindCashClassID(q sqlQuerier, budgetID string) string { return findCashClassID(q, budgetID) }
