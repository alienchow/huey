package vault

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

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
	if count > 0 {
		return nil
	}
	stmt, err := tx.Prepare(`
		INSERT INTO asset_classes (id, budget_id, name, color, asset_kind, target_pct_bps, sort_order)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, spec := range defaultAssetClasses {
		if _, err := stmt.Exec(uuid.NewString(), budgetID, spec.name, spec.color, spec.assetKind, spec.targetPctBps, spec.sortOrder); err != nil {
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

	// Load allocation_settings
	userAge := 0
	ageRule := "custom"
	_ = v.db.QueryRow(`SELECT user_age, age_rule FROM allocation_settings WHERE budget_id = ?`, budgetID).Scan(&userAge, &ageRule)
	if ageRule == "" {
		ageRule = "custom"
	}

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

	// Load accounts with native minor-unit balances
	type accRec struct {
		summary       AllocationAccountSummary
		hidden        bool
		sortableIndex int64
		liveFX        float64
		disqualifiedMV bool
	}
	accMap := make(map[string]*accRec)
	var accOrder []*accRec
	aRows, err := v.db.Query(`
		SELECT a.id, a.name, a.account_type, a.currency_code, a.on_budget, a.hidden, a.sortable_index, a.allocation_mode,
		       COALESCE(SUM(t.amount_minor), 0)
		FROM accounts a
		LEFT JOIN transactions t ON t.account_id = a.id AND t.budget_id = a.budget_id
		WHERE a.budget_id = ?
		GROUP BY a.id
		ORDER BY a.on_budget ASC,
		         CASE WHEN a.account_type = 'InvestmentAccount' THEN 0 ELSE 1 END ASC,
		         a.sortable_index ASC, a.name ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	for aRows.Next() {
		var rec accRec
		var id, name, accType, accCur, allocMode string
		var onBudget, hidden bool
		var sortIdx, balMinor int64
		if err := aRows.Scan(&id, &name, &accType, &accCur, &onBudget, &hidden, &sortIdx, &allocMode, &balMinor); err != nil {
			aRows.Close()
			return nil, err
		}
		if accCur == "" {
			accCur = baseCurrency
		}
		accDP := CurrencyDecimalPlaces(accCur)
		accFX := liveRateForCurrency(rates, accCur, baseCurrency)
		balBase := ConvertMinorWithRate(balMinor, accDP, accFX, baseDP)
		rec = accRec{
			summary: AllocationAccountSummary{
				ID:               id,
				AccountID:        id,
				Name:             name,
				AccountType:      accType,
				CurrencyCode:     accCur,
				DecimalPlaces:    accDP,
				OnBudget:         onBudget,
				AllocationMode:   normalizeAllocMode(allocMode),
				BalanceMinor:     balMinor,
				BalanceBaseMinor: balBase,
				Holdings:         make([]InvestmentHolding, 0),
			},
			hidden:        hidden,
			sortableIndex: sortIdx,
			liveFX:        accFX,
		}
		accMap[id] = &rec
		accOrder = append(accOrder, &rec)
	}
	if err := aRows.Err(); err != nil {
		aRows.Close()
		return nil, err
	}
	aRows.Close()

	// Load investment_holdings
	hRows, err := v.db.Query(`
		SELECT id, budget_id, account_id, name, ticker, asset_class_id, currency_code,
		       value_minor, decimal_places, units, unit_price_minor, use_account_balance, notes,
		       valuation_mode, unit_price_micros, price_plugin_id, price_params_json, category_id,
		       price_updated_at, price_error
		FROM investment_holdings
		WHERE budget_id = ?
		ORDER BY name ASC, id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	unlinkedHoldings := make([]InvestmentHolding, 0)
	var totalBaseMinor int64
	var warnings []string

	var rawHoldings []InvestmentHolding
	for hRows.Next() {
		var h InvestmentHolding
		var useAccBal int
		if err := hRows.Scan(
			&h.ID, &h.BudgetID, &h.AccountID, &h.Name, &h.Ticker, &h.AssetClassID,
			&h.CurrencyCode, &h.ValueMinor, &h.DecimalPlaces, &h.Units, &h.UnitPriceMinor, &useAccBal, &h.Notes,
			&h.ValuationMode, &h.UnitPriceMicros, &h.PricePluginID, &h.PriceParamsJSON, &h.CategoryID,
			&h.PriceUpdatedAt, &h.PriceError,
		); err != nil {
			hRows.Close()
			return nil, err
		}
		h.UseAccountBalance = useAccBal != 0
		if h.ValuationMode == "" {
			if h.UseAccountBalance {
				h.ValuationMode = ValuationAccountBalance
			} else {
				h.ValuationMode = ValuationManual
			}
		}
		rawHoldings = append(rawHoldings, h)
	}
	if err := hRows.Err(); err != nil {
		hRows.Close()
		return nil, err
	}
	hRows.Close()

	// Budget Category -> Cash reserves: lazily compute Available only when such holdings exist
	// (lock-free: we already hold v.mu.RLock, so we must NOT re-enter GetBudgetMonth).
	catAvail := map[string]struct {
		name  string
		avail int64
	}{}
	hasCategoryHoldings := false
	for i := range rawHoldings {
		if rawHoldings[i].ValuationMode == ValuationCategoryAvailable {
			hasCategoryHoldings = true
			break
		}
	}
	var onBudgetCashBase int64
	if hasCategoryHoldings {
		month := time.Now().Format("2006-01")
		var latest string
		_ = v.db.QueryRow(`SELECT COALESCE(MAX(substr(date, 1, 7)), '') FROM transactions WHERE budget_id = ? AND length(date) >= 7`, budgetID).Scan(&latest)
		if latest > month {
			month = latest
		}
		if mv, merr := v.getBudgetMonthLocked(budgetID, month); merr == nil {
			onBudgetCashBase = MinorToMilliInverse(mv.OnBudgetCash, baseDP)
			for _, g := range mv.Groups {
				for _, c := range g.Categories {
					catAvail[c.CategoryID] = struct {
						name  string
						avail int64
					}{c.Name, MilliToMinor(c.Available, baseDP)}
				}
			}
		}
	}

	var categoryReserveBase int64
	for _, h := range rawHoldings {
		acc := accMap[h.AccountID]
		if acc != nil {
			h.AccountName = acc.summary.Name
		}
		switch h.ValuationMode {
		case ValuationAccountBalance:
			if acc != nil {
				h.CurrencyCode = acc.summary.CurrencyCode
				h.DecimalPlaces = acc.summary.DecimalPlaces
				h.ValueMinor = acc.summary.BalanceMinor
			}
			h.Units, h.UnitPriceMinor, h.UnitPriceMicros = 0, 0, 0
		case ValuationCategoryAvailable:
			h.CurrencyCode = baseCurrency
			h.DecimalPlaces = baseDP
			ca := catAvail[h.CategoryID]
			h.CategoryName = ca.name
			avail := ca.avail
			if avail < 0 {
				avail = 0 // overspent envelopes never create negative asset-class value
			}
			h.ValueMinor = avail
			h.Units, h.UnitPriceMinor, h.UnitPriceMicros = 0, 0, 0
		default:
			if h.CurrencyCode == "" {
				if acc != nil {
					h.CurrencyCode = acc.summary.CurrencyCode
				} else {
					h.CurrencyCode = baseCurrency
				}
			}
			h.DecimalPlaces = CurrencyDecimalPlaces(h.CurrencyCode)
			h.ValueMinor = calcHoldingValueMinor(h.Units, h.UnitPriceMicros, h.DecimalPlaces, h.ValueMinor)
			h.UnitPriceMinor = minorFromMicros(h.UnitPriceMicros, h.DecimalPlaces)
		}
		hFX := liveRateForCurrency(rates, h.CurrencyCode, baseCurrency)
		h.FXRate = hFX
		h.BaseDecimalPlaces = baseDP
		h.BaseValueMinor = ConvertMinorWithRate(h.ValueMinor, h.DecimalPlaces, hFX, baseDP)
		if h.ValuationMode == ValuationCategoryAvailable {
			categoryReserveBase += h.BaseValueMinor
		}

		if idx, ok := classIdx[h.AssetClassID]; ok {
			h.AssetClassName = classes[idx].Name
			h.AssetClassColor = classes[idx].Color
			h.AssetClassKind = classes[idx].AssetKind
			classes[idx].CurrentBaseMinor += h.BaseValueMinor
			classes[idx].Holdings = append(classes[idx].Holdings, h)
			totalBaseMinor += h.BaseValueMinor
		}

		if acc != nil {
			if h.ValuationMode == ValuationAccountBalance || h.ValuationMode == ValuationCategoryAvailable ||
				((h.ValuationMode == ValuationLiveTicker || h.ValuationMode == ValuationPricePlugin) && h.UnitPriceMicros == 0 && h.ValueMinor == 0) {
				acc.disqualifiedMV = true
			}
			acc.summary.Holdings = append(acc.summary.Holdings, h)
			acc.summary.AssignedBaseMinor += h.BaseValueMinor
			if strings.EqualFold(h.CurrencyCode, acc.summary.CurrencyCode) {
				acc.summary.AssignedMinor += h.ValueMinor
			} else if acc.liveFX > 0 {
				crossRate := hFX / acc.liveFX
				acc.summary.AssignedMinor += ConvertMinorWithRate(h.ValueMinor, h.DecimalPlaces, crossRate, acc.summary.DecimalPlaces)
			}
		} else {
			unlinkedHoldings = append(unlinkedHoldings, h)
		}
	}

	// Ledger carve-out: accounts in ledger_remainder mode contribute max(0, Ledger - Sum(Holdings)) as Cash
	// (Allocation only — never touches Net Worth, which stays on the ledger for these accounts).
	cashIdx := -1
	for i := range classes {
		if strings.EqualFold(strings.TrimSpace(classes[i].Name), "Cash & Equivalents") {
			cashIdx = i
			break
		}
	}
	if cashIdx < 0 {
		for i := range classes {
			if strings.Contains(strings.ToLower(classes[i].Name), "cash") {
				cashIdx = i
				break
			}
		}
	}
	for _, rec := range accOrder {
		if rec.summary.AllocationMode != AllocModeLedgerRemainder || cashIdx < 0 {
			continue
		}
		rem := rec.summary.BalanceMinor - rec.summary.AssignedMinor
		if rem <= 0 {
			continue
		}
		dp := rec.summary.DecimalPlaces
		cur := rec.summary.CurrencyCode
		fx := rec.liveFX
		if fx <= 0 {
			fx = liveRateForCurrency(rates, cur, baseCurrency)
		}
		vh := InvestmentHolding{
			ID:                "remainder:" + rec.summary.ID,
			BudgetID:          budgetID,
			AccountID:         rec.summary.ID,
			AccountName:       rec.summary.Name,
			Name:              rec.summary.Name + " uninvested cash",
			AssetClassID:      classes[cashIdx].ID,
			AssetClassName:    classes[cashIdx].Name,
			AssetClassColor:   classes[cashIdx].Color,
			AssetClassKind:    classes[cashIdx].AssetKind,
			CurrencyCode:      cur,
			ValueMinor:        rem,
			DecimalPlaces:     dp,
			FXRate:            fx,
			BaseDecimalPlaces: baseDP,
			BaseValueMinor:    ConvertMinorWithRate(rem, dp, fx, baseDP),
			ValuationMode:     ValuationLedgerRemainder,
			Virtual:           true,
		}
		classes[cashIdx].CurrentBaseMinor += vh.BaseValueMinor
		classes[cashIdx].Holdings = append(classes[cashIdx].Holdings, vh)
		totalBaseMinor += vh.BaseValueMinor
		rec.summary.Holdings = append(rec.summary.Holdings, vh)
		rec.summary.AssignedBaseMinor += vh.BaseValueMinor
		rec.summary.AssignedMinor += rem
	}

	// Double-counting guards: budget reserves already live inside on-budget accounts.
	if hasCategoryHoldings {
		for _, rec := range accOrder {
			if rec.summary.OnBudget && len(rec.summary.Holdings) > 0 {
				warnings = append(warnings, fmt.Sprintf("On-budget account %q is also included in the allocation; budget category reserves already live inside it, so its balance is counted twice.", rec.summary.Name))
			}
		}
		if onBudgetCashBase > 0 && categoryReserveBase > onBudgetCashBase {
			warnings = append(warnings, "Budget category reserves exceed total on-budget cash.")
		}
	}

	// Build final accounts list: all non-closed accounts (plus any hidden account that has existing holdings).
	accounts := make([]AllocationAccountSummary, 0, len(accOrder))
	for _, rec := range accOrder {
		if rec.hidden && len(rec.summary.Holdings) == 0 {
			continue
		}
		rec.summary.MarketValueBaseMinor = rec.summary.AssignedBaseMinor
		rec.summary.MarketValueMinor = rec.summary.AssignedMinor
		rec.summary.HasMarketValue = !rec.summary.OnBudget && !rec.hidden && !rec.disqualifiedMV && rec.summary.AllocationMode == AllocModeHoldingsValued && rec.summary.AssignedBaseMinor > 0
		rec.summary.UnassignedBaseMinor = rec.summary.BalanceBaseMinor - rec.summary.AssignedBaseMinor
		rec.summary.UnrealizedGainBaseMinor = rec.summary.MarketValueBaseMinor - rec.summary.BalanceBaseMinor
		accounts = append(accounts, rec.summary)
	}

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
	if err := tx.QueryRow(`SELECT COUNT(*) FROM investment_holdings WHERE budget_id = ? AND asset_class_id = ?`, budgetID, id).Scan(&holdingCount); err != nil {
		return err
	}
	if holdingCount > 0 {
		return fmt.Errorf("cannot delete asset class while %d holding(s) are assigned to it; reassign or delete those holdings first", holdingCount)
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

// DeleteInvestmentHolding deletes a single investment holding by ID.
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
	res, err := v.db.Exec(`DELETE FROM investment_holdings WHERE id = ? AND budget_id = ?`, id, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("investment holding not found")
	}
	return nil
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

	if _, err := tx.Exec(`
		INSERT OR REPLACE INTO allocation_settings (budget_id, user_age, age_rule)
		VALUES (?, ?, ?)
	`, budgetID, userAge, normRule); err != nil {
		return err
	}

	if len(targets) > 0 {
		stmt, err := tx.Prepare(`UPDATE asset_classes SET target_pct_bps = ? WHERE id = ? AND budget_id = ?`)
		if err != nil {
			return err
		}
		for classID, bps := range targets {
			if _, err := stmt.Exec(bps, strings.TrimSpace(classID), budgetID); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}

	if len(cleanFormulas) > 0 {
		stmt, err := tx.Prepare(`UPDATE asset_classes SET target_formula = ? WHERE id = ? AND budget_id = ?`)
		if err != nil {
			return err
		}
		for cid, f := range cleanFormulas {
			if _, err := stmt.Exec(f, cid, budgetID); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}

	return tx.Commit()
}

func normalizeAllocMode(m string) string {
	if strings.TrimSpace(m) == AllocModeLedgerRemainder {
		return AllocModeLedgerRemainder
	}
	return AllocModeHoldingsValued
}

// MinorToMilliInverse converts wire milliunits back to exact minor units (alias of MilliToMinor for readability).
func MinorToMilliInverse(milli int64, dp int) int64 { return MilliToMinor(milli, dp) }
