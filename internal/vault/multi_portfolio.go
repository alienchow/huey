package vault

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"huey/internal/vault/sqlcdb"
)

const (
	EarmarkModePercent    = "percent"
	EarmarkModeFixedUnits = "fixed_units"
	EarmarkModeFixedValue = "fixed_value"
)

// Portfolio represents a vault-global asset allocation portfolio.
type Portfolio struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	BaseCurrency string `json:"baseCurrency"`
	SortOrder    int    `json:"sortOrder"`
	CreatedAt    string `json:"createdAt"`
}

// SavePortfolioRequest creates or updates a vault-global portfolio.
type SavePortfolioRequest struct {
	ID           string `json:"id,omitempty"`
	Name         string `json:"name"`
	BaseCurrency string `json:"baseCurrency"`
	SortOrder    *int   `json:"sortOrder,omitempty"`
}

// PortfolioVariable is a user-defined exact decimal variable scoped to a portfolio (e.g. age = 35).
type PortfolioVariable struct {
	ID           string `json:"id"`
	PortfolioID  string `json:"portfolioId"`
	Name         string `json:"name"`
	ValueDecimal string `json:"valueDecimal"`
	SortOrder    int    `json:"sortOrder"`
}

// SavePortfolioVariableRequest creates or updates a portfolio variable.
type SavePortfolioVariableRequest struct {
	ID           string `json:"id,omitempty"`
	PortfolioID  string `json:"portfolioId"`
	Name         string `json:"name"`
	ValueDecimal string `json:"valueDecimal"`
	SortOrder    *int   `json:"sortOrder,omitempty"`
}

// PortfolioAssetClass is a target asset class within a portfolio.
type PortfolioAssetClass struct {
	ID            string `json:"id"`
	PortfolioID   string `json:"portfolioId"`
	Name          string `json:"name"`
	Color         string `json:"color"`
	AssetKind     string `json:"assetKind"` // "variable" | "fixed"
	TargetFormula string `json:"targetFormula"`
	SortOrder     int    `json:"sortOrder"`
}

// SavePortfolioAssetClassRequest creates or updates a portfolio asset class.
type SavePortfolioAssetClassRequest struct {
	ID            string `json:"id,omitempty"`
	PortfolioID   string `json:"portfolioId"`
	Name          string `json:"name"`
	Color         string `json:"color"`
	AssetKind     string `json:"assetKind"`
	TargetFormula string `json:"targetFormula"`
	SortOrder     *int   `json:"sortOrder,omitempty"`
}

// PortfolioEarmark assigns a portion of a vault-global aggregated asset (or a specific account's position)
// to a portfolio asset class.
type PortfolioEarmark struct {
	ID                 string `json:"id"`
	PortfolioID        string `json:"portfolioId"`
	AssetClassID       string `json:"assetClassId"`
	AssetCode          string `json:"assetCode"`
	AccountID          string `json:"accountId"`
	AccountName        string `json:"accountName,omitempty"`
	Mode               string `json:"mode"` // "percent" | "fixed_units" | "fixed_value"
	AmountDecimal      string `json:"amountDecimal"`
	CurrencyCode       string `json:"currencyCode"`
	WithinClassFormula string `json:"withinClassFormula"`
	SortOrder          int    `json:"sortOrder"`
}

// SavePortfolioEarmarkRequest creates or updates an account-scoped or asset-level earmark
// (strictly capped at <=100% across all portfolios with zero double-counting).
type SavePortfolioEarmarkRequest struct {
	ID                 string `json:"id,omitempty"`
	PortfolioID        string `json:"portfolioId"`
	AssetClassID       string `json:"assetClassId"`
	AssetCode          string `json:"assetCode"`
	AccountID          string `json:"accountId,omitempty"`
	Mode               string `json:"mode"`
	AmountDecimal      string `json:"amountDecimal"`
	CurrencyCode       string `json:"currencyCode,omitempty"`
	WithinClassFormula string `json:"withinClassFormula,omitempty"`
	SortOrder          *int   `json:"sortOrder,omitempty"`
}

// PortfolioAccountPriority defines a tax-location preferred account ordering for an asset class (or optional asset override).
type PortfolioAccountPriority struct {
	ID            string `json:"id"`
	PortfolioID   string `json:"portfolioId"`
	AssetClassID  string `json:"assetClassId"`
	AssetCode     string `json:"assetCode"` // "" for class-level default, or uppercase asset code for per-asset override
	AccountID     string `json:"accountId"`
	AccountName   string `json:"accountName"`
	BudgetID      string `json:"budgetId"`
	BudgetName    string `json:"budgetName"`
	PriorityOrder int    `json:"priorityOrder"`
}

// SetPortfolioAccountPrioritiesRequest replaces the ordered preferred account list for a (portfolio, class, optional assetCode) scope.
type SetPortfolioAccountPrioritiesRequest struct {
	PortfolioID  string   `json:"portfolioId"`
	AssetClassID string   `json:"assetClassId"`
	AssetCode    string   `json:"assetCode,omitempty"`
	AccountIDs   []string `json:"accountIds"`
}

// GlobalAccountInfo describes an open account across any budget in the vault (for tax-location priority pickers).
type GlobalAccountInfo struct {
	ID          string `json:"id"`
	BudgetID    string `json:"budgetId"`
	BudgetName  string `json:"budgetName"`
	Name        string `json:"name"`
	AccountType string `json:"accountType"`
}

// AggregatedAssetAccountBreakdown shows a single account's contribution to a vault-global aggregated asset.
type AggregatedAssetAccountBreakdown struct {
	PositionID                string `json:"positionId"`
	AccountID                 string `json:"accountId"`
	AccountName               string `json:"accountName"`
	AccountType               string `json:"accountType"`
	BudgetID                  string `json:"budgetId"`
	BudgetName                string `json:"budgetName"`
	OnBudget                  bool   `json:"onBudget"`
	UnitsDecimal              string `json:"unitsDecimal"`
	ValueQuoteDecimal         string `json:"valueQuoteDecimal"`
	ValueBaseDecimal          string `json:"valueBaseDecimal"`
	EarmarkedUnitsDecimal     string `json:"earmarkedUnitsDecimal"`
	EarmarkedPctDecimal       string `json:"earmarkedPctDecimal"`
	EarmarkedValueBaseDecimal string `json:"earmarkedValueBaseDecimal"`
	UnmarkedUnitsDecimal      string `json:"unmarkedUnitsDecimal"`
	UnmarkedPctDecimal        string `json:"unmarkedPctDecimal"`
	UnmarkedValueBaseDecimal  string `json:"unmarkedValueBaseDecimal"`
	OverEarmarked             bool   `json:"overEarmarked"`
	OverEarmarkWarning        string `json:"overEarmarkWarning,omitempty"`
}

// AggregatedAssetEarmarkSlice shows one portfolio's effective earmarked slice of an aggregated asset.
type AggregatedAssetEarmarkSlice struct {
	EarmarkID             string `json:"earmarkId"`
	PortfolioID           string `json:"portfolioId"`
	PortfolioName         string `json:"portfolioName"`
	AssetClassID          string `json:"assetClassId"`
	AssetClassName        string `json:"assetClassName"`
	AssetClassColor       string `json:"assetClassColor"`
	AccountID             string `json:"accountId"`
	AccountName           string `json:"accountName,omitempty"`
	Mode                  string `json:"mode"`
	AmountDecimal         string `json:"amountDecimal"`
	CurrencyCode          string `json:"currencyCode"`
	WithinClassFormula    string `json:"withinClassFormula"`
	RequestedUnitsDecimal string `json:"requestedUnitsDecimal"`
	EffectiveUnitsDecimal string `json:"effectiveUnitsDecimal"`
	EffectivePctDecimal   string `json:"effectivePctDecimal"`
	EffectiveValueBase    string `json:"effectiveValueBaseDecimal"`
	WasScaled             bool   `json:"wasScaled"`
}

// AggregatedAssetView represents a canonical vault-global asset aggregated across all budgets and accounts.
type AggregatedAssetView struct {
	AssetCode             string                            `json:"assetCode"`
	AssetName             string                            `json:"assetName"`
	AssetKind             string                            `json:"assetKind"`
	QuoteCurrency         string                            `json:"quoteCurrency"`
	BaseCurrency          string                            `json:"baseCurrency"`
	Precision             int                               `json:"precision"`
	UnitPriceDecimal      string                            `json:"unitPriceDecimal"`
	TotalUnitsDecimal     string                            `json:"totalUnitsDecimal"`
	TotalValueQuote       string                            `json:"totalValueQuoteDecimal"`
	TotalValueBase        string                            `json:"totalValueBaseDecimal"`
	EarmarkedUnitsDecimal string                            `json:"earmarkedUnitsDecimal"`
	EarmarkedPctDecimal   string                            `json:"earmarkedPctDecimal"`
	EarmarkedValueBase    string                            `json:"earmarkedValueBaseDecimal"`
	UnmarkedUnitsDecimal  string                            `json:"unmarkedUnitsDecimal"`
	UnmarkedPctDecimal    string                            `json:"unmarkedPctDecimal"`
	UnmarkedValueBase     string                            `json:"unmarkedValueBaseDecimal"`
	OverEarmarked         bool                              `json:"overEarmarked"`
	OverEarmarkWarning    string                            `json:"overEarmarkWarning,omitempty"`
	Accounts              []AggregatedAssetAccountBreakdown `json:"accounts"`
	Earmarks              []AggregatedAssetEarmarkSlice     `json:"earmarks"`
}

// PortfolioAssetEval is the evaluated status of one earmarked asset within a portfolio asset class.
type PortfolioAssetEval struct {
	EarmarkID                   string                     `json:"earmarkId"`
	AssetCode                   string                     `json:"assetCode"`
	AssetName                   string                     `json:"assetName"`
	AssetKind                   string                     `json:"assetKind"`
	QuoteCurrency               string                     `json:"quoteCurrency"`
	Precision                   int                        `json:"precision"`
	AccountID                   string                     `json:"accountId"`
	AccountName                 string                     `json:"accountName,omitempty"`
	Mode                        string                     `json:"mode"`
	AmountDecimal               string                     `json:"amountDecimal"`
	CurrencyCode                string                     `json:"currencyCode"`
	WithinClassFormula          string                     `json:"withinClassFormula"`
	IsAutoSplit                 bool                       `json:"isAutoSplit"`
	FormulaError                string                     `json:"formulaError,omitempty"`
	WithinClassTargetPctDecimal string                     `json:"withinClassTargetPctDecimal"`
	EffectiveTargetPctDecimal   string                     `json:"effectivePortfolioTargetPctDecimal"`
	ActualUnitsDecimal          string                     `json:"actualUnitsDecimal"`
	ActualValueBaseDecimal      string                     `json:"actualValueBaseDecimal"`
	ActualPctDecimal            string                     `json:"actualPctDecimal"`
	TargetValueBaseDecimal      string                     `json:"targetValueBaseDecimal"`
	DeltaValueBaseDecimal       string                     `json:"deltaValueBaseDecimal"`
	DriftPctDecimal             string                     `json:"driftPctDecimal"`
	WasScaled                   bool                       `json:"wasScaled"`
	OverEarmarkWarning          string                     `json:"overEarmarkWarning,omitempty"`
	AccountPriorities           []PortfolioAccountPriority `json:"accountPriorities,omitempty"`
}

// PortfolioClassEval is the evaluated status of one Asset Class within a portfolio.
type PortfolioClassEval struct {
	ID                       string                     `json:"id"`
	PortfolioID              string                     `json:"portfolioId"`
	Name                     string                     `json:"name"`
	Color                    string                     `json:"color"`
	AssetKind                string                     `json:"assetKind"`
	TargetFormula            string                     `json:"targetFormula"`
	IsAutoSplit              bool                       `json:"isAutoSplit"`
	FormulaError             string                     `json:"formulaError,omitempty"`
	SortOrder                int                        `json:"sortOrder"`
	TargetPctDecimal         string                     `json:"targetPctDecimal"`
	ActualValueBaseDecimal   string                     `json:"actualValueBaseDecimal"`
	ActualPctDecimal         string                     `json:"actualPctDecimal"`
	TargetValueBaseDecimal   string                     `json:"targetValueBaseDecimal"`
	DeltaValueBaseDecimal    string                     `json:"deltaValueBaseDecimal"`
	DriftPctDecimal          string                     `json:"driftPctDecimal"`
	WithinClassTargetSum     string                     `json:"withinClassTargetSumDecimal"`
	WithinClassTargetWarning string                     `json:"withinClassTargetWarning,omitempty"`
	Assets                   []PortfolioAssetEval       `json:"assets"`
	AccountPriorities        []PortfolioAccountPriority `json:"accountPriorities"`
}

// RebalanceRecommendation is an exact BUY / SELL / MOVE recommendation at class or asset level.
type RebalanceRecommendation struct {
	Level             string `json:"level"`  // "class" | "asset"
	Action            string `json:"action"` // "BUY" | "SELL" | "MOVE"
	AssetClassID      string `json:"assetClassId"`
	AssetClassName    string `json:"assetClassName"`
	AssetCode         string `json:"assetCode,omitempty"`
	AccountID         string `json:"accountId,omitempty"`
	AccountName       string `json:"accountName,omitempty"`
	BudgetName        string `json:"budgetName,omitempty"`
	AmountBaseDecimal string `json:"amountBaseDecimal"`
	UnitsDecimal      string `json:"unitsDecimal,omitempty"`
	Reason            string `json:"reason"`
}

// TaxLocationHint surfaces actionable hints when an asset is held in a lower-priority account.
type TaxLocationHint struct {
	AssetClassID         string `json:"assetClassId"`
	AssetClassName       string `json:"assetClassName"`
	AssetCode            string `json:"assetCode"`
	CurrentAccountID     string `json:"currentAccountId"`
	CurrentAccountName   string `json:"currentAccountName"`
	PreferredAccountID   string `json:"preferredAccountId"`
	PreferredAccountName string `json:"preferredAccountName"`
	AmountBaseDecimal    string `json:"amountBaseDecimal"`
	Message              string `json:"message"`
}

// PortfolioEvaluationView is the full evaluation & tax-location rebalancing plan for a portfolio.
type PortfolioEvaluationView struct {
	Portfolio             Portfolio                 `json:"portfolio"`
	BaseCurrency          string                    `json:"baseCurrency"`
	BaseDecimalPlaces     int                       `json:"baseDecimalPlaces"`
	TotalValueBaseDecimal string                    `json:"totalValueBaseDecimal"`
	NewCashBaseDecimal    string                    `json:"newCashBaseDecimal"`
	ProjectedValueBase    string                    `json:"projectedValueBaseDecimal"`
	TargetPctSumDecimal   string                    `json:"targetPctSumDecimal"`
	TargetSumWarning      string                    `json:"targetSumWarning,omitempty"`
	OverEarmarkWarnings   []string                  `json:"overEarmarkWarnings"`
	Variables             []PortfolioVariable       `json:"variables"`
	BuiltInVariables      map[string]string         `json:"builtInVariables"`
	Classes               []PortfolioClassEval      `json:"classes"`
	ClassRecommendations  []RebalanceRecommendation `json:"classRecommendations"`
	AssetRecommendations  []RebalanceRecommendation `json:"assetRecommendations"`
	TaxLocationHints      []TaxLocationHint         `json:"taxLocationHints"`
}

// validatePortfolioVarName validates a variable identifier (letters, digits, underscore; cannot start with digit or collide with built-ins).
func validatePortfolioVarName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return "", fmt.Errorf("variable name is required")
	}
	if len(name) > 48 {
		return "", fmt.Errorf("variable name exceeds 48 characters")
	}
	for i, r := range name {
		isLetter := (r >= 'a' && r <= 'z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLetter {
			return "", fmt.Errorf("variable name %q must start with a letter or underscore", raw)
		}
		if !isLetter && !isDigit {
			return "", fmt.Errorf("variable name %q may only contain letters, digits, and underscores", raw)
		}
	}
	switch name {
	case "current_year", "current_month", "current_day", "min", "max", "clamp", "abs", "round", "floor", "ceil":
		return "", fmt.Errorf("variable name %q is reserved", name)
	}
	return name, nil
}

func validateCanonicalAssetCode(raw string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return "", fmt.Errorf("assetCode is required")
	}
	if len(code) > 32 {
		return "", fmt.Errorf("assetCode exceeds 32 characters")
	}
	for _, r := range code {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '-' && r != '_' {
			return "", fmt.Errorf("invalid assetCode %q", raw)
		}
	}
	return code, nil
}

// isLiabilityAccountType reports whether accountType represents a debt or liability account
// that must be excluded from positive allocatable asset supply.
func isLiabilityAccountType(accountType string) bool {
	norm := strings.NewReplacer(" ", "", "_", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(accountType)))
	switch norm {
	case "creditcard", "otherliability", "mortgage", "loan", "lineofcredit",
		"autoloan", "studentloan", "medicaldebt", "personalloan":
		return true
	default:
		return false
	}
}

// ListPortfolios returns all vault-global portfolios ordered by sort_order.
func (v *Vault) ListPortfolios() ([]Portfolio, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	rows, err := sqlcdb.New(v.db).ListPortfolios(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]Portfolio, 0, len(rows))
	for _, r := range rows {
		out = append(out, Portfolio{
			ID:           r.ID,
			Name:         r.Name,
			BaseCurrency: r.BaseCurrency,
			SortOrder:    int(r.SortOrder),
			CreatedAt:    r.CreatedAt,
		})
	}
	return out, nil
}

// SavePortfolio creates or updates a vault-global portfolio.
func (v *Vault) SavePortfolio(req SavePortfolioRequest) (*Portfolio, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("portfolio name is required")
	}
	ctx := context.Background()
	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := sqlcdb.New(tx)

	baseCur := strings.ToUpper(strings.TrimSpace(req.BaseCurrency))
	if baseCur == "" {
		if defCur, derr := q.GetDefaultBudgetCurrency(ctx); derr == nil && strings.TrimSpace(defCur) != "" {
			baseCur = strings.ToUpper(strings.TrimSpace(defCur))
		} else {
			baseCur = "USD"
		}
	}
	baseCur, err = NormalizeCurrencyCode(baseCur)
	if err != nil {
		return nil, fmt.Errorf("invalid baseCurrency %q: %w", req.BaseCurrency, err)
	}

	id := strings.TrimSpace(req.ID)
	now := time.Now().UTC().Format(time.RFC3339)
	if id == "" {
		id = uuid.NewString()
		sortOrder := 0
		if req.SortOrder != nil {
			sortOrder = *req.SortOrder
		} else if nextSort, serr := q.GetNextPortfolioSortOrder(ctx); serr == nil {
			sortOrder = int(nextSort)
		}
		if err := q.InsertPortfolio(ctx, sqlcdb.InsertPortfolioParams{
			ID:           id,
			Name:         name,
			BaseCurrency: baseCur,
			SortOrder:    int64(sortOrder),
			CreatedAt:    now,
		}); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &Portfolio{
			ID:           id,
			Name:         name,
			BaseCurrency: baseCur,
			SortOrder:    sortOrder,
			CreatedAt:    now,
		}, nil
	}

	existing, err := q.GetPortfolioByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("portfolio %q not found", id)
	}
	sortOrder := int(existing.SortOrder)
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	res, err := q.UpdatePortfolio(ctx, sqlcdb.UpdatePortfolioParams{
		Name:         name,
		BaseCurrency: baseCur,
		SortOrder:    int64(sortOrder),
		ID:           id,
	})
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("portfolio %q not found", id)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &Portfolio{
		ID:           id,
		Name:         name,
		BaseCurrency: baseCur,
		SortOrder:    sortOrder,
		CreatedAt:    existing.CreatedAt,
	}, nil
}

// DeletePortfolio deletes a portfolio and cascades to its variables, asset classes, earmarks, and priorities.
func (v *Vault) DeletePortfolio(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("portfolio id is required")
	}
	res, err := sqlcdb.New(v.db).DeletePortfolio(context.Background(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("portfolio %q not found", id)
	}
	return nil
}

// ListPortfolioVariables returns all user-defined variables for portfolioID.
func (v *Vault) ListPortfolioVariables(portfolioID string) ([]PortfolioVariable, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	portfolioID = strings.TrimSpace(portfolioID)
	if portfolioID == "" {
		return nil, fmt.Errorf("portfolioId is required")
	}
	rows, err := sqlcdb.New(v.db).ListPortfolioVariables(context.Background(), portfolioID)
	if err != nil {
		return nil, err
	}
	out := make([]PortfolioVariable, 0, len(rows))
	for _, r := range rows {
		d := MustDecimalFromDB(r.ValueInt, int(r.ValueScale))
		out = append(out, PortfolioVariable{
			ID:           r.ID,
			PortfolioID:  r.PortfolioID,
			Name:         r.Name,
			ValueDecimal: d.TrimString(),
			SortOrder:    int(r.SortOrder),
		})
	}
	return out, nil
}

// SavePortfolioVariable creates or updates a variable for a portfolio.
func (v *Vault) SavePortfolioVariable(req SavePortfolioVariableRequest) (*PortfolioVariable, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	portfolioID := strings.TrimSpace(req.PortfolioID)
	if portfolioID == "" {
		return nil, fmt.Errorf("portfolioId is required")
	}
	name, err := validatePortfolioVarName(req.Name)
	if err != nil {
		return nil, err
	}
	valDec, err := ParseDecimal(req.ValueDecimal)
	if err != nil {
		return nil, fmt.Errorf("invalid valueDecimal %q: %w", req.ValueDecimal, err)
	}
	valDec = valDec.Normalize()

	ctx := context.Background()
	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := sqlcdb.New(tx)

	if _, err := q.GetPortfolioByID(ctx, portfolioID); err != nil {
		return nil, fmt.Errorf("portfolio %q not found", portfolioID)
	}

	id := strings.TrimSpace(req.ID)
	sortOrder := 0
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	if id == "" {
		id = uuid.NewString()
		if req.SortOrder == nil {
			if nextSort, serr := q.GetNextPortfolioVarSortOrder(ctx, portfolioID); serr == nil {
				sortOrder = int(nextSort)
			}
		}
		if err := q.InsertPortfolioVariable(ctx, sqlcdb.InsertPortfolioVariableParams{
			ID:          id,
			PortfolioID: portfolioID,
			Name:        name,
			ValueInt:    valDec.IntString(),
			ValueScale:  int64(valDec.ScaleInt()),
			SortOrder:   int64(sortOrder),
		}); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				return nil, fmt.Errorf("variable %q already exists in portfolio", name)
			}
			return nil, err
		}
	} else {
		if req.SortOrder == nil {
			existingVar, gerr := q.GetPortfolioVariableByID(ctx, sqlcdb.GetPortfolioVariableByIDParams{
				ID:          id,
				PortfolioID: portfolioID,
			})
			if gerr != nil {
				if errors.Is(gerr, sql.ErrNoRows) {
					return nil, fmt.Errorf("variable %q not found in portfolio", id)
				}
				return nil, gerr
			}
			sortOrder = int(existingVar.SortOrder)
		}
		res, err := q.UpdatePortfolioVariable(ctx, sqlcdb.UpdatePortfolioVariableParams{
			Name:        name,
			ValueInt:    valDec.IntString(),
			ValueScale:  int64(valDec.ScaleInt()),
			SortOrder:   int64(sortOrder),
			ID:          id,
			PortfolioID: portfolioID,
		})
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				return nil, fmt.Errorf("variable %q already exists in portfolio", name)
			}
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("variable %q not found in portfolio", id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PortfolioVariable{
		ID:           id,
		PortfolioID:  portfolioID,
		Name:         name,
		ValueDecimal: valDec.TrimString(),
		SortOrder:    sortOrder,
	}, nil
}

// DeletePortfolioVariable deletes a variable from a portfolio.
func (v *Vault) DeletePortfolioVariable(portfolioID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	res, err := sqlcdb.New(v.db).DeletePortfolioVariable(context.Background(), sqlcdb.DeletePortfolioVariableParams{
		ID:          strings.TrimSpace(id),
		PortfolioID: strings.TrimSpace(portfolioID),
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("variable not found")
	}
	return nil
}

// ListPortfolioAssetClasses returns all asset classes in portfolioID.
func (v *Vault) ListPortfolioAssetClasses(portfolioID string) ([]PortfolioAssetClass, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	rows, err := sqlcdb.New(v.db).ListPortfolioAssetClasses(context.Background(), strings.TrimSpace(portfolioID))
	if err != nil {
		return nil, err
	}
	out := make([]PortfolioAssetClass, 0, len(rows))
	for _, r := range rows {
		out = append(out, PortfolioAssetClass{
			ID:            r.ID,
			PortfolioID:   r.PortfolioID,
			Name:          r.Name,
			Color:         r.Color,
			AssetKind:     r.AssetKind,
			TargetFormula: r.TargetFormula,
			SortOrder:     int(r.SortOrder),
		})
	}
	return out, nil
}

// SavePortfolioAssetClass creates or updates an asset class inside a portfolio.
func (v *Vault) SavePortfolioAssetClass(req SavePortfolioAssetClassRequest) (*PortfolioAssetClass, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	portfolioID := strings.TrimSpace(req.PortfolioID)
	name := strings.TrimSpace(req.Name)
	if portfolioID == "" || name == "" {
		return nil, fmt.Errorf("portfolioId and name are required")
	}
	color := strings.TrimSpace(req.Color)
	if color == "" {
		color = "#18181B"
	}
	kind := strings.ToLower(strings.TrimSpace(req.AssetKind))
	if kind == "" {
		kind = "variable"
	}
	if kind != "variable" && kind != "fixed" {
		return nil, fmt.Errorf("invalid assetKind %q (expected 'variable' or 'fixed')", req.AssetKind)
	}
	formula := strings.TrimSpace(req.TargetFormula)

	ctx := context.Background()
	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := sqlcdb.New(tx)

	if _, err := q.GetPortfolioByID(ctx, portfolioID); err != nil {
		return nil, fmt.Errorf("portfolio %q not found", portfolioID)
	}
	if formula != "" {
		vars, verr := loadPortfolioVarRatMap(ctx, q, portfolioID)
		if verr != nil {
			return nil, verr
		}
		if _, ferr := EvaluateFormulaRat(formula, vars, time.Now()); ferr != nil {
			return nil, fmt.Errorf("invalid targetFormula %q: %w", formula, ferr)
		}
	}

	id := strings.TrimSpace(req.ID)
	sortOrder := 0
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	if id == "" {
		id = uuid.NewString()
		if req.SortOrder == nil {
			if nextSort, serr := q.GetNextPortfolioClassSortOrder(ctx, portfolioID); serr == nil {
				sortOrder = int(nextSort)
			}
		}
		if err := q.InsertPortfolioAssetClass(ctx, sqlcdb.InsertPortfolioAssetClassParams{
			ID:            id,
			PortfolioID:   portfolioID,
			Name:          name,
			Color:         color,
			AssetKind:     kind,
			TargetFormula: formula,
			SortOrder:     int64(sortOrder),
		}); err != nil {
			return nil, err
		}
	} else {
		if req.SortOrder == nil {
			if existing, eerr := q.GetPortfolioAssetClassByID(ctx, sqlcdb.GetPortfolioAssetClassByIDParams{ID: id, PortfolioID: portfolioID}); eerr == nil {
				sortOrder = int(existing.SortOrder)
			}
		}
		res, err := q.UpdatePortfolioAssetClass(ctx, sqlcdb.UpdatePortfolioAssetClassParams{
			Name:          name,
			Color:         color,
			AssetKind:     kind,
			TargetFormula: formula,
			SortOrder:     int64(sortOrder),
			ID:            id,
			PortfolioID:   portfolioID,
		})
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("asset class %q not found in portfolio", id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PortfolioAssetClass{
		ID:            id,
		PortfolioID:   portfolioID,
		Name:          name,
		Color:         color,
		AssetKind:     kind,
		TargetFormula: formula,
		SortOrder:     sortOrder,
	}, nil
}

// DeletePortfolioAssetClass removes an asset class from a portfolio if it has no earmarks.
func (v *Vault) DeletePortfolioAssetClass(portfolioID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	portfolioID, id = strings.TrimSpace(portfolioID), strings.TrimSpace(id)
	ctx := context.Background()
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := sqlcdb.New(tx)

	cnt, err := q.CountEarmarksByPortfolioClass(ctx, sqlcdb.CountEarmarksByPortfolioClassParams{
		PortfolioID:  portfolioID,
		AssetClassID: id,
	})
	if err != nil {
		return err
	}
	if cnt > 0 {
		return fmt.Errorf("cannot delete asset class while %d earmark(s) are assigned to it; remove them first", cnt)
	}
	res, err := q.DeletePortfolioAssetClass(ctx, sqlcdb.DeletePortfolioAssetClassParams{
		ID:          id,
		PortfolioID: portfolioID,
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("asset class %q not found", id)
	}
	return tx.Commit()
}

// SavePortfolioEarmark creates or updates an account-scoped or asset-level earmark while strictly enforcing
// that Stage 1 (per-account) and Stage 2 (remaining asset pool) earmarks across ALL portfolios never exceed
// 100% of allocatable units (exact math/big.Rat check inside the write lock + SQLite transaction).
func (v *Vault) SavePortfolioEarmark(req SavePortfolioEarmarkRequest) (*PortfolioEarmark, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	portfolioID := strings.TrimSpace(req.PortfolioID)
	classID := strings.TrimSpace(req.AssetClassID)
	if portfolioID == "" || classID == "" {
		return nil, fmt.Errorf("portfolioId and assetClassId are required")
	}
	assetCode, err := validateCanonicalAssetCode(req.AssetCode)
	if err != nil {
		return nil, err
	}
	accountID := strings.TrimSpace(req.AccountID)
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = EarmarkModePercent
	}
	switch mode {
	case EarmarkModePercent, EarmarkModeFixedUnits, EarmarkModeFixedValue:
	default:
		return nil, fmt.Errorf("invalid earmark mode %q (expected percent, fixed_units, or fixed_value)", req.Mode)
	}
	amtDec, err := ParseDecimal(req.AmountDecimal)
	if err != nil {
		return nil, fmt.Errorf("invalid amountDecimal %q: %w", req.AmountDecimal, err)
	}
	if amtDec.IsNeg() {
		return nil, fmt.Errorf("earmark amount must be non-negative")
	}
	amtDec = amtDec.Normalize()

	if mode == EarmarkModePercent && amtDec.Rat().Cmp(big.NewRat(100, 1)) > 0 {
		return nil, fmt.Errorf("percent earmark cannot exceed 100%% (got %s%%)", amtDec.TrimString())
	}

	curCode := strings.ToUpper(strings.TrimSpace(req.CurrencyCode))
	if curCode != "" {
		curCode, err = NormalizeCurrencyCode(curCode)
		if err != nil {
			return nil, fmt.Errorf("invalid currencyCode %q: %w", req.CurrencyCode, err)
		}
	}
	withinFormula := strings.TrimSpace(req.WithinClassFormula)

	ctx := context.Background()
	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := sqlcdb.New(tx)

	port, err := q.GetPortfolioByID(ctx, portfolioID)
	if err != nil {
		return nil, fmt.Errorf("portfolio %q not found", portfolioID)
	}
	if _, err := q.GetPortfolioAssetClassByID(ctx, sqlcdb.GetPortfolioAssetClassByIDParams{
		ID:          classID,
		PortfolioID: portfolioID,
	}); err != nil {
		return nil, fmt.Errorf("assetClass %q not found in portfolio %q", classID, portfolioID)
	}
	accountName := ""
	if accountID != "" {
		accRow, aerr := q.GetAccountGlobalByID(ctx, accountID)
		if aerr != nil {
			if errors.Is(aerr, sql.ErrNoRows) {
				return nil, fmt.Errorf("account %q not found", accountID)
			}
			return nil, aerr
		}
		if accRow.Hidden {
			return nil, fmt.Errorf("cannot earmark hidden account %q", accRow.Name)
		}
		if isLiabilityAccountType(accRow.AccountType) {
			return nil, fmt.Errorf("cannot earmark liability account %q (%s)", accRow.Name, accRow.AccountType)
		}
		accountName = accRow.Name
	}
	if withinFormula != "" {
		vars, verr := loadPortfolioVarRatMap(ctx, q, portfolioID)
		if verr != nil {
			return nil, verr
		}
		if _, ferr := EvaluateFormulaRat(withinFormula, vars, time.Now()); ferr != nil {
			return nil, fmt.Errorf("invalid withinClassFormula %q: %w", withinFormula, ferr)
		}
	}
	if mode == EarmarkModeFixedValue && curCode == "" {
		curCode = port.BaseCurrency
	}

	// Strict write-time 2-stage cap check across ALL portfolios for assetCode using exact math/big.Rat!
	aggMap, fxCtx, err := computeRawAssetTotalsTx(ctx, q, port.BaseCurrency)
	if err != nil {
		return nil, err
	}
	agg := aggMap[assetCode]
	var totalUnitsDec Decimal
	var unitPriceRat *big.Rat
	var assetQuoteCur string
	assetPrec := 2
	var accSupplies []TwoStageAccountSupply
	accUnitsByID := make(map[string]Decimal)
	if agg != nil {
		totalUnitsDec = agg.totalUnits
		unitPriceRat = agg.unitPrice.Rat()
		assetQuoteCur = agg.quoteCurrency
		assetPrec = agg.precision
		accSupplies = make([]TwoStageAccountSupply, 0, len(agg.accounts))
		for _, a := range agg.accounts {
			accSupplies = append(accSupplies, TwoStageAccountSupply{
				AccountID: a.accountID,
				Units:     a.units,
			})
			if prev, ok := accUnitsByID[a.accountID]; ok {
				accUnitsByID[a.accountID] = prev.Add(a.units).Rescale(assetPrec)
			} else {
				accUnitsByID[a.accountID] = a.units.Rescale(assetPrec)
			}
		}
	} else {
		totalUnitsDec = ZeroDecimal(assetPrec)
		unitPriceRat = big.NewRat(1, 1)
		assetQuoteCur = port.BaseCurrency
	}

	if mode == EarmarkModeFixedValue && amtDec.IsPos() && (unitPriceRat == nil || unitPriceRat.Sign() <= 0) {
		return nil, fmt.Errorf("cannot save fixed_value earmark for %s: asset has no positive unit price", assetCode)
	}
	existingEarmarks, err := q.ListPortfolioEarmarksByAssetCode(ctx, assetCode)
	if err != nil {
		return nil, err
	}

	type candidateEarmark struct {
		accountID string
		mode      string
		amt       Decimal
		curCode   string
	}
	editID := strings.TrimSpace(req.ID)
	candidates := make([]candidateEarmark, 0, len(existingEarmarks)+1)
	for _, e := range existingEarmarks {
		if editID != "" && e.ID == editID {
			continue
		}
		candidates = append(candidates, candidateEarmark{
			accountID: strings.TrimSpace(e.AccountID),
			mode:      e.Mode,
			amt:       MustDecimalFromDB(e.AmountInt, int(e.AmountScale)),
			curCode:   e.CurrencyCode,
		})
	}
	candidates = append(candidates, candidateEarmark{
		accountID: accountID,
		mode:      mode,
		amt:       amtDec,
		curCode:   curCode,
	})

	hundred := big.NewRat(100, 1)

	// Stage 1 validation (if saving an account-scoped earmark): check against that specific account's supply.
	if accountID != "" {
		accUnits := accUnitsByID[accountID]
		accUnitsRat := accUnits.Rat()
		sumAccPct := new(big.Rat)
		sumAccUnits := new(big.Rat)
		hasPositiveFixedAcc := false
		for _, c := range candidates {
			if c.accountID != accountID {
				continue
			}
			if c.mode == EarmarkModePercent {
				sumAccPct.Add(sumAccPct, c.amt.Rat())
			} else if c.amt.IsPos() {
				hasPositiveFixedAcc = true
			}
			reqU := earmarkRequestedUnitsRat(c.mode, c.amt, c.curCode, accUnitsRat, unitPriceRat, assetQuoteCur, fxCtx)
			sumAccUnits.Add(sumAccUnits, reqU)
		}
		if sumAccPct.Cmp(hundred) > 0 {
			return nil, fmt.Errorf("earmark exceeds 100%% cap for %s in %s: total percent earmarks across portfolios would be %s%%",
				assetCode, accountName, DecimalFromRat(sumAccPct, 4).TrimString())
		}
		if accUnitsRat.Sign() <= 0 {
			if hasPositiveFixedAcc && sumAccUnits.Sign() > 0 {
				return nil, fmt.Errorf("cannot save earmark for %s in %s: current account holdings are 0 while fixed earmarks require %s units",
					assetCode, accountName, DecimalFromRat(sumAccUnits, assetPrec).TrimString())
			}
		} else if sumAccUnits.Cmp(accUnitsRat) > 0 {
			reqPct := new(big.Rat).Mul(new(big.Rat).Quo(sumAccUnits, accUnitsRat), hundred)
			return nil, fmt.Errorf("earmark exceeds 100%% of %s holdings in %s: aggregate earmarks would be %s units (%s%%) vs %s account units",
				assetCode, accountName,
				DecimalFromRat(sumAccUnits, assetPrec).TrimString(),
				DecimalFromRat(reqPct, 2).TrimString(),
				DecimalFromRat(accUnitsRat, assetPrec).TrimString(),
			)
		}
	}

	// Compute Stage 1 effective allocations across all accounts to determine exact Stage 2 remaining unmarked pool.
	twoStageReqs := make([]TwoStageEarmarkRequest, len(candidates))
	for i, c := range candidates {
		twoStageReqs[i] = buildTwoStageRequest(c.accountID, c.mode, c.amt, c.curCode, unitPriceRat, assetQuoteCur, fxCtx)
	}
	res, err := ResolveEarmarksTwoStage(accSupplies, twoStageReqs, assetPrec)
	if err != nil {
		return nil, err
	}

	// Stage 2 validation: verify asset-level (account_id == "") earmarks do not exceed remaining unmarked pool.
	poolRemRat := res.PoolRemainingUnits.Rat()
	sumPoolPct := new(big.Rat)
	sumPoolUnits := new(big.Rat)
	hasPositiveFixedPool := false
	for _, c := range candidates {
		if c.accountID != "" {
			continue
		}
		if c.mode == EarmarkModePercent {
			sumPoolPct.Add(sumPoolPct, c.amt.Rat())
		} else if c.amt.IsPos() {
			hasPositiveFixedPool = true
		}
		reqU := earmarkRequestedUnitsRat(c.mode, c.amt, c.curCode, poolRemRat, unitPriceRat, assetQuoteCur, fxCtx)
		sumPoolUnits.Add(sumPoolUnits, reqU)
	}
	if sumPoolPct.Cmp(hundred) > 0 {
		return nil, fmt.Errorf("earmark exceeds 100%% cap for %s: total percent earmarks across portfolios would be %s%%",
			assetCode, DecimalFromRat(sumPoolPct, 4).TrimString())
	}
	if poolRemRat.Sign() <= 0 {
		if hasPositiveFixedPool && sumPoolUnits.Sign() > 0 {
			if accountID != "" {
				return nil, fmt.Errorf("cannot save account earmark for %s in %s: remaining asset-level pool would be 0 while existing asset-level earmarks require %s units",
					assetCode, accountName, DecimalFromRat(sumPoolUnits, assetPrec).TrimString())
			}
			if totalUnitsDec.Sign() <= 0 {
				return nil, fmt.Errorf("cannot save fixed earmark for %s: current total holdings are 0", assetCode)
			}
			return nil, fmt.Errorf("cannot save fixed earmark for %s: remaining unmarked pool is 0", assetCode)
		}
	} else if sumPoolUnits.Cmp(poolRemRat) > 0 {
		reqPct := new(big.Rat).Mul(new(big.Rat).Quo(sumPoolUnits, poolRemRat), hundred)
		if accountID != "" {
			return nil, fmt.Errorf("cannot save account earmark for %s in %s: it would push existing asset-level earmarks (%s units, %s%%) over the remaining unmarked pool (%s units)",
				assetCode, accountName,
				DecimalFromRat(sumPoolUnits, assetPrec).TrimString(),
				DecimalFromRat(reqPct, 2).TrimString(),
				DecimalFromRat(poolRemRat, assetPrec).TrimString(),
			)
		}
		return nil, fmt.Errorf("earmark exceeds 100%% of %s unmarked pool: aggregate earmarks would be %s units (%s%%) vs %s available pool units",
			assetCode,
			DecimalFromRat(sumPoolUnits, assetPrec).TrimString(),
			DecimalFromRat(reqPct, 2).TrimString(),
			DecimalFromRat(poolRemRat, assetPrec).TrimString(),
		)
	}

	sortOrder := 0
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	if editID == "" {
		editID = uuid.NewString()
		if req.SortOrder == nil {
			if nextSort, serr := q.GetNextPortfolioEarmarkSortOrder(ctx, sqlcdb.GetNextPortfolioEarmarkSortOrderParams{
				PortfolioID:  portfolioID,
				AssetClassID: classID,
			}); serr == nil {
				sortOrder = int(nextSort)
			}
		}
		if err := q.InsertPortfolioEarmark(ctx, sqlcdb.InsertPortfolioEarmarkParams{
			ID:                 editID,
			PortfolioID:        portfolioID,
			AssetClassID:       classID,
			AssetCode:          assetCode,
			AccountID:          accountID,
			Mode:               mode,
			AmountInt:          amtDec.IntString(),
			AmountScale:        int64(amtDec.ScaleInt()),
			CurrencyCode:       curCode,
			WithinClassFormula: withinFormula,
			SortOrder:          int64(sortOrder),
		}); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				if accountID != "" {
					return nil, fmt.Errorf("asset %s in account %s is already earmarked in this asset class", assetCode, accountName)
				}
				return nil, fmt.Errorf("asset %s is already earmarked in this asset class", assetCode)
			}
			return nil, err
		}
	} else {
		if req.SortOrder == nil {
			existingEr, gerr := q.GetPortfolioEarmarkByID(ctx, sqlcdb.GetPortfolioEarmarkByIDParams{
				ID:          editID,
				PortfolioID: portfolioID,
			})
			if gerr != nil {
				if errors.Is(gerr, sql.ErrNoRows) {
					return nil, fmt.Errorf("earmark %q not found in portfolio", editID)
				}
				return nil, gerr
			}
			sortOrder = int(existingEr.SortOrder)
		}
		res, err := q.UpdatePortfolioEarmark(ctx, sqlcdb.UpdatePortfolioEarmarkParams{
			AssetClassID:       classID,
			AssetCode:          assetCode,
			AccountID:          accountID,
			Mode:               mode,
			AmountInt:          amtDec.IntString(),
			AmountScale:        int64(amtDec.ScaleInt()),
			CurrencyCode:       curCode,
			WithinClassFormula: withinFormula,
			SortOrder:          int64(sortOrder),
			ID:                 editID,
			PortfolioID:        portfolioID,
		})
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				if accountID != "" {
					return nil, fmt.Errorf("asset %s in account %s is already earmarked in this asset class", assetCode, accountName)
				}
				return nil, fmt.Errorf("asset %s is already earmarked in this asset class", assetCode)
			}
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("earmark %q not found in portfolio", editID)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PortfolioEarmark{
		ID:                 editID,
		PortfolioID:        portfolioID,
		AssetClassID:       classID,
		AssetCode:          assetCode,
		AccountID:          accountID,
		AccountName:        accountName,
		Mode:               mode,
		AmountDecimal:      amtDec.TrimString(),
		CurrencyCode:       curCode,
		WithinClassFormula: withinFormula,
		SortOrder:          sortOrder,
	}, nil
}

// DeletePortfolioEarmark removes an earmark from a portfolio.
func (v *Vault) DeletePortfolioEarmark(portfolioID, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	res, err := sqlcdb.New(v.db).DeletePortfolioEarmark(context.Background(), sqlcdb.DeletePortfolioEarmarkParams{
		ID:          strings.TrimSpace(id),
		PortfolioID: strings.TrimSpace(portfolioID),
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("earmark not found")
	}
	return nil
}

// ListPortfolioAccountPriorities returns all tax-location account priorities for portfolioID.
func (v *Vault) ListPortfolioAccountPriorities(portfolioID string) ([]PortfolioAccountPriority, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	rows, err := sqlcdb.New(v.db).ListPortfolioAccountPriorities(context.Background(), strings.TrimSpace(portfolioID))
	if err != nil {
		return nil, err
	}
	out := make([]PortfolioAccountPriority, 0, len(rows))
	for _, r := range rows {
		out = append(out, PortfolioAccountPriority{
			ID:            r.ID,
			PortfolioID:   r.PortfolioID,
			AssetClassID:  r.AssetClassID,
			AssetCode:     r.AssetCode,
			AccountID:     r.AccountID,
			AccountName:   r.AccountName,
			BudgetID:      r.BudgetID,
			BudgetName:    r.BudgetName,
			PriorityOrder: int(r.PriorityOrder),
		})
	}
	return out, nil
}

// SetPortfolioAccountPriorities atomically replaces the ordered account priority list for a (portfolio, assetClass, optional assetCode) scope.
func (v *Vault) SetPortfolioAccountPriorities(req SetPortfolioAccountPrioritiesRequest) ([]PortfolioAccountPriority, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	portfolioID := strings.TrimSpace(req.PortfolioID)
	classID := strings.TrimSpace(req.AssetClassID)
	if portfolioID == "" || classID == "" {
		return nil, fmt.Errorf("portfolioId and assetClassId are required")
	}
	assetCode := strings.ToUpper(strings.TrimSpace(req.AssetCode))
	if assetCode != "" {
		var cerr error
		assetCode, cerr = validateCanonicalAssetCode(assetCode)
		if cerr != nil {
			return nil, cerr
		}
	}

	ctx := context.Background()
	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := sqlcdb.New(tx)

	if _, err := q.GetPortfolioAssetClassByID(ctx, sqlcdb.GetPortfolioAssetClassByIDParams{
		ID:          classID,
		PortfolioID: portfolioID,
	}); err != nil {
		return nil, fmt.Errorf("assetClass %q not found in portfolio %q", classID, portfolioID)
	}

	if err := q.DeletePortfolioAccountPrioritiesForScope(ctx, sqlcdb.DeletePortfolioAccountPrioritiesForScopeParams{
		PortfolioID:  portfolioID,
		AssetClassID: classID,
		UPPER:        assetCode,
	}); err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(req.AccountIDs))
	order := 0
	for _, rawAccID := range req.AccountIDs {
		accID := strings.TrimSpace(rawAccID)
		if accID == "" || seen[accID] {
			continue
		}
		accRow, err := q.GetAccountGlobalByID(ctx, accID)
		if err != nil {
			return nil, fmt.Errorf("account %q not found", accID)
		}
		if accRow.Hidden {
			return nil, fmt.Errorf("cannot set tax-location priority for hidden account %q", accRow.Name)
		}
		if isLiabilityAccountType(accRow.AccountType) {
			return nil, fmt.Errorf("cannot set tax-location priority for liability account %q (%s)", accRow.Name, accRow.AccountType)
		}
		seen[accID] = true
		if err := q.InsertPortfolioAccountPriority(ctx, sqlcdb.InsertPortfolioAccountPriorityParams{
			ID:            uuid.NewString(),
			PortfolioID:   portfolioID,
			AssetClassID:  classID,
			AssetCode:     assetCode,
			AccountID:     accID,
			PriorityOrder: int64(order),
		}); err != nil {
			return nil, err
		}
		order++
	}

	rows, err := q.ListPortfolioAccountPriorities(ctx, portfolioID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := make([]PortfolioAccountPriority, 0, len(rows))
	for _, r := range rows {
		out = append(out, PortfolioAccountPriority{
			ID:            r.ID,
			PortfolioID:   r.PortfolioID,
			AssetClassID:  r.AssetClassID,
			AssetCode:     r.AssetCode,
			AccountID:     r.AccountID,
			AccountName:   r.AccountName,
			BudgetID:      r.BudgetID,
			BudgetName:    r.BudgetName,
			PriorityOrder: int(r.PriorityOrder),
		})
	}
	return out, nil
}

// ListAllAccountsGlobal returns all open accounts across all budgets in the vault.
func (v *Vault) ListAllAccountsGlobal() ([]GlobalAccountInfo, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	rows, err := sqlcdb.New(v.db).ListAllAccountsGlobal(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]GlobalAccountInfo, 0, len(rows))
	for _, r := range rows {
		if isLiabilityAccountType(r.AccountType) {
			continue
		}
		out = append(out, GlobalAccountInfo{
			ID:          r.ID,
			BudgetID:    r.BudgetID,
			BudgetName:  r.BudgetName,
			Name:        r.Name,
			AccountType: r.AccountType,
		})
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Exact Vault-Global Asset Aggregation & Proportional Earmark Allocation
// -----------------------------------------------------------------------------

type exactFXContext struct {
	vaultBase  string
	targetBase string
	ratesToVB  map[string]*big.Rat // 1 CCY = rate * vaultBase
}

func loadExactFXContext(ctx context.Context, q *sqlcdb.Queries, targetBase string) (*exactFXContext, error) {
	vaultBase := "USD"
	if defCur, err := q.GetDefaultBudgetCurrency(ctx); err == nil && strings.TrimSpace(defCur) != "" {
		vaultBase = strings.ToUpper(strings.TrimSpace(defCur))
	}
	targetBase = strings.ToUpper(strings.TrimSpace(targetBase))
	if targetBase == "" {
		targetBase = vaultBase
	}
	rows, err := q.ListFXRatesV20(ctx)
	if err != nil {
		return nil, err
	}
	rates := make(map[string]*big.Rat, len(rows)+2)
	for _, r := range rows {
		d, derr := DecimalFromIntScale(r.RateInt, int(r.RateScale))
		if derr == nil && d.IsPos() {
			rates[strings.ToUpper(r.CurrencyCode)] = d.Rat()
		}
	}
	rates[vaultBase] = big.NewRat(1, 1)
	return &exactFXContext{
		vaultBase:  vaultBase,
		targetBase: targetBase,
		ratesToVB:  rates,
	}, nil
}

// rate returns the exact rational multiplier to convert 1 unit of fromCur into toCur.
func (fx *exactFXContext) rate(fromCur, toCur string) *big.Rat {
	f := strings.ToUpper(strings.TrimSpace(fromCur))
	t := strings.ToUpper(strings.TrimSpace(toCur))
	if f == "" {
		f = fx.vaultBase
	}
	if t == "" {
		t = fx.vaultBase
	}
	if f == t {
		return big.NewRat(1, 1)
	}
	fToVB, okF := fx.ratesToVB[f]
	if !okF || fToVB.Sign() <= 0 {
		d, _ := DecimalFromFloat64Trimmed(DefaultRateToBase(f, fx.vaultBase), DefaultRateScale)
		if d.IsPos() {
			fToVB = d.Rat()
		} else {
			fToVB = big.NewRat(1, 1)
		}
	}
	tToVB, okT := fx.ratesToVB[t]
	if !okT || tToVB.Sign() <= 0 {
		d, _ := DecimalFromFloat64Trimmed(DefaultRateToBase(t, fx.vaultBase), DefaultRateScale)
		if d.IsPos() {
			tToVB = d.Rat()
		} else {
			tToVB = big.NewRat(1, 1)
		}
	}
	return new(big.Rat).Quo(fToVB, tToVB)
}

type rawPosAccount struct {
	positionID  string
	accountID   string
	accountName string
	accountType string
	budgetID    string
	budgetName  string
	onBudget    bool
	units       Decimal
	valueQuote  *big.Rat
	valueBase   *big.Rat
}

type rawAssetAgg struct {
	code          string
	name          string
	kind          string
	quoteCurrency string
	precision     int
	unitPrice     Decimal
	totalUnits    Decimal
	totalValQuote *big.Rat
	totalValBase  *big.Rat
	accounts      []rawPosAccount
}

func computeRawAssetTotalsTx(ctx context.Context, q *sqlcdb.Queries, targetBase string) (map[string]*rawAssetAgg, *exactFXContext, error) {
	fxCtx, err := loadExactFXContext(ctx, q, targetBase)
	if err != nil {
		return nil, nil, err
	}
	txRows, err := q.ListAllPositionTxQuantitiesGlobal(ctx)
	if err != nil {
		return nil, nil, err
	}
	qtyByPos := make(map[string]Decimal)
	for _, tr := range txRows {
		d := MustDecimalFromDB(tr.QuantityInt, int(tr.QuantityScale))
		if prev, ok := qtyByPos[tr.PositionID]; ok {
			qtyByPos[tr.PositionID] = prev.Add(d)
		} else {
			qtyByPos[tr.PositionID] = d
		}
	}

	posRows, err := q.ListAllVisiblePositionsGlobal(ctx)
	if err != nil {
		return nil, nil, err
	}

	aggMap := make(map[string]*rawAssetAgg)
	for _, pr := range posRows {
		if isLiabilityAccountType(pr.AccountType) {
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(fmt.Sprint(pr.AssetCode)))
		if code == "" {
			continue
		}
		prec := clampScale(int(pr.Precision))
		quoteCur := strings.ToUpper(strings.TrimSpace(pr.QuoteCurrency))
		if quoteCur == "" {
			quoteCur = strings.ToUpper(strings.TrimSpace(pr.BudgetCurrency))
		}
		if quoteCur == "" {
			quoteCur = fxCtx.vaultBase
		}
		unitPrice := MustDecimalFromDB(pr.UnitPriceInt, int(pr.UnitPriceScale))
		if pr.AssetKind == AssetKindCash {
			unitPrice = DecimalFromInt64(1, 0)
		}
		posUnits := qtyByPos[pr.PositionID].Rescale(prec)
		if posUnits.IsNeg() {
			continue
		}

		agg := aggMap[code]
		if agg == nil {
			agg = &rawAssetAgg{
				code:          code,
				name:          pr.AssetName,
				kind:          pr.AssetKind,
				quoteCurrency: quoteCur,
				precision:     prec,
				unitPrice:     unitPrice,
				totalUnits:    ZeroDecimal(prec),
				totalValQuote: new(big.Rat),
				totalValBase:  new(big.Rat),
			}
			aggMap[code] = agg
		} else {
			if prec > agg.precision {
				agg.precision = prec
				agg.totalUnits = agg.totalUnits.Rescale(prec)
			}
			if agg.unitPrice.IsZero() && unitPrice.IsPos() {
				agg.unitPrice = unitPrice
				agg.quoteCurrency = quoteCur
			}
		}

		// Compute position value in quote currency and targetBase currency in exact big.Rat.
		var valQuoteRat *big.Rat
		if pr.AssetKind == AssetKindCash {
			valQuoteRat = posUnits.Rat()
		} else {
			valQuoteRat = new(big.Rat).Mul(posUnits.Rat(), unitPrice.Rat())
		}
		valBaseRat := new(big.Rat).Mul(valQuoteRat, fxCtx.rate(quoteCur, fxCtx.targetBase))
		valInAggQuoteRat := new(big.Rat).Mul(valQuoteRat, fxCtx.rate(quoteCur, agg.quoteCurrency))

		agg.totalUnits = agg.totalUnits.Add(posUnits).Rescale(agg.precision)
		agg.totalValQuote.Add(agg.totalValQuote, valInAggQuoteRat)
		agg.totalValBase.Add(agg.totalValBase, valBaseRat)
		agg.accounts = append(agg.accounts, rawPosAccount{
			positionID:  pr.PositionID,
			accountID:   pr.AccountID,
			accountName: pr.AccountName,
			accountType: pr.AccountType,
			budgetID:    pr.BudgetID,
			budgetName:  pr.BudgetName,
			onBudget:    pr.OnBudget != 0,
			units:       posUnits,
			valueQuote:  valQuoteRat,
			valueBase:   valBaseRat,
		})
	}
	return aggMap, fxCtx, nil
}

// earmarkRequestedUnitsRat converts any earmark (percent | fixed_units | fixed_value) into exact requested asset units.
func earmarkRequestedUnitsRat(
	mode string,
	amt Decimal,
	earmarkCur string,
	totalUnitsRat *big.Rat,
	unitPriceRat *big.Rat,
	assetQuoteCur string,
	fxCtx *exactFXContext,
) *big.Rat {
	if amt.Sign() <= 0 {
		return new(big.Rat)
	}
	switch mode {
	case EarmarkModePercent:
		if totalUnitsRat == nil || totalUnitsRat.Sign() <= 0 {
			return new(big.Rat)
		}
		frac := new(big.Rat).Quo(amt.Rat(), big.NewRat(100, 1))
		return new(big.Rat).Mul(totalUnitsRat, frac)
	case EarmarkModeFixedUnits:
		return amt.Rat()
	case EarmarkModeFixedValue:
		if unitPriceRat == nil || unitPriceRat.Sign() <= 0 {
			return new(big.Rat)
		}
		cur := strings.ToUpper(strings.TrimSpace(earmarkCur))
		if cur == "" {
			cur = assetQuoteCur
		}
		valInQuote := new(big.Rat).Mul(amt.Rat(), fxCtx.rate(cur, assetQuoteCur))
		return new(big.Rat).Quo(valInQuote, unitPriceRat)
	default:
		return new(big.Rat)
	}
}

// ResolveEarmarksExact computes non-destructive effective units for a slice of requested earmark weights
// against totalUnits (at assetPrec). When sum(requested) > totalUnits, applies exact proportional scaling
// via Hamilton's largest-remainder method so sum(effective) == totalUnits with zero double-counting.
func ResolveEarmarksExact(totalUnits Decimal, requested []*big.Rat, assetPrec int) (effective []Decimal, wasScaled bool, err error) {
	sc := clampScale(assetPrec)
	n := len(requested)
	effective = make([]Decimal, n)
	if n == 0 {
		return effective, false, nil
	}
	totalRat := totalUnits.Rat()
	if totalRat.Sign() <= 0 {
		for i := range effective {
			effective[i] = ZeroDecimal(sc)
		}
		// If any earmark requested > 0 while total holdings <= 0, mark as scaled/over-earmarked.
		for _, r := range requested {
			if r != nil && r.Sign() > 0 {
				return effective, true, nil
			}
		}
		return effective, false, nil
	}

	sumReq := new(big.Rat)
	for _, r := range requested {
		if r == nil {
			continue
		}
		if r.Sign() < 0 {
			return nil, false, fmt.Errorf("negative earmark request")
		}
		sumReq.Add(sumReq, r)
	}

	if sumReq.Cmp(totalRat) > 0 {
		// Live drift protection: exact proportional scaling summing to 100% of totalUnits.
		scaled, serr := LargestRemainderAllocateRat(totalRat, requested, sc)
		if serr != nil {
			return nil, false, serr
		}
		return scaled, true, nil
	}

	// Within 100% cap: round each requested slice to assetPrec, ensuring sum <= totalUnits.
	sumAllocated := ZeroDecimal(sc)
	for i, r := range requested {
		if r == nil || r.Sign() <= 0 {
			effective[i] = ZeroDecimal(sc)
			continue
		}
		effective[i] = DecimalFromRat(r, sc)
		sumAllocated = sumAllocated.Add(effective[i])
	}
	totalRescaled := totalUnits.Rescale(sc)
	if sumAllocated.Cmp(totalRescaled) > 0 {
		// Rare rounding tie where sum of individually rounded slices exceeds total by 1 ULP -> reconcile via largest remainder
		// against sumReq (capped at totalRat) so unmarked units are preserved.
		capRat := sumReq
		if capRat.Cmp(totalRat) > 0 {
			capRat = totalRat
		}
		scaled, serr := LargestRemainderAllocateRat(capRat, requested, sc)
		if serr != nil {
			return nil, false, serr
		}
		return scaled, false, nil
	}
	return effective, false, nil
}

// TwoStageAccountSupply describes an eligible non-liability account's positive/zero unit supply for an asset.
type TwoStageAccountSupply struct {
	AccountID string
	Units     Decimal
}

// TwoStageEarmarkRequest describes a single account-scoped (Stage 1) or asset-pool (Stage 2) earmark request.
type TwoStageEarmarkRequest struct {
	AccountID  string // non-empty = Stage 1 account-scoped; "" = Stage 2 remaining asset-level pool
	IsPercent  bool
	Percent    *big.Rat // percentage (0..100) when IsPercent == true
	FixedUnits *big.Rat // fixed units when IsPercent == false
}

// TwoStageResolution holds the exact, zero-double-counting 2-stage resolution output for an asset.
type TwoStageResolution struct {
	RequestedUnits      []*big.Rat
	EffectiveUnits      []Decimal
	EarmarkScaled       []bool
	AccountEarmarked    map[string]Decimal
	AccountUnmarked     map[string]Decimal
	AccountScaled       map[string]bool
	AccountReqSum       map[string]*big.Rat
	PoolRemainingUnits  Decimal
	PoolEarmarkedUnits  Decimal
	PoolScaled          bool
	PoolReqSum          *big.Rat
	TotalEarmarkedUnits Decimal
	TotalUnmarkedUnits  Decimal
	AnyScaled           bool
}

func buildTwoStageRequest(
	accountID string,
	mode string,
	amt Decimal,
	earmarkCur string,
	unitPriceRat *big.Rat,
	assetQuoteCur string,
	fxCtx *exactFXContext,
) TwoStageEarmarkRequest {
	accID := strings.TrimSpace(accountID)
	if mode == EarmarkModePercent {
		return TwoStageEarmarkRequest{
			AccountID: accID,
			IsPercent: true,
			Percent:   amt.Rat(),
		}
	}
	fixedUnits := earmarkRequestedUnitsRat(mode, amt, earmarkCur, nil, unitPriceRat, assetQuoteCur, fxCtx)
	return TwoStageEarmarkRequest{
		AccountID:  accID,
		IsPercent:  false,
		FixedUnits: fixedUnits,
	}
}

// ResolveEarmarksTwoStage resolves Stage 1 (account-scoped) and Stage 2 (remaining asset-level pool)
// earmarks in exact math/big.Rat arithmetic, mathematically guaranteeing:
//   - For every account a: sum(stage1 effective on a) <= account_units[a]
//   - sum(stage2 effective) <= sum(account_units[a] - stage1_effective[a])
//   - sum(all effective) <= total_units (ZERO double-counting ever)
func ResolveEarmarksTwoStage(accounts []TwoStageAccountSupply, reqs []TwoStageEarmarkRequest, assetPrec int) (*TwoStageResolution, error) {
	sc := clampScale(assetPrec)
	hundred := big.NewRat(100, 1)

	accSupply := make(map[string]Decimal, len(accounts))
	totalUnits := ZeroDecimal(sc)
	for _, a := range accounts {
		u := a.Units.Rescale(sc)
		if u.IsNeg() {
			u = ZeroDecimal(sc)
		}
		if prev, ok := accSupply[a.AccountID]; ok {
			accSupply[a.AccountID] = prev.Add(u).Rescale(sc)
		} else {
			accSupply[a.AccountID] = u
		}
		totalUnits = totalUnits.Add(u).Rescale(sc)
	}

	n := len(reqs)
	res := &TwoStageResolution{
		RequestedUnits:   make([]*big.Rat, n),
		EffectiveUnits:   make([]Decimal, n),
		EarmarkScaled:    make([]bool, n),
		AccountEarmarked: make(map[string]Decimal, len(accSupply)),
		AccountUnmarked:  make(map[string]Decimal, len(accSupply)),
		AccountScaled:    make(map[string]bool, len(accSupply)),
		AccountReqSum:    make(map[string]*big.Rat, len(accSupply)),
		PoolReqSum:       new(big.Rat),
	}
	for i := range res.RequestedUnits {
		res.RequestedUnits[i] = new(big.Rat)
		res.EffectiveUnits[i] = ZeroDecimal(sc)
	}
	for accID, u := range accSupply {
		res.AccountEarmarked[accID] = ZeroDecimal(sc)
		res.AccountUnmarked[accID] = u
	}

	stage1ByAcc := make(map[string][]int)
	var stage2Idx []int
	for i, req := range reqs {
		accID := strings.TrimSpace(req.AccountID)
		if accID != "" {
			stage1ByAcc[accID] = append(stage1ByAcc[accID], i)
		} else {
			stage2Idx = append(stage2Idx, i)
		}
	}

	// Stage 1: resolve account-scoped earmarks against each account's exact supply.
	accIDs := make([]string, 0, len(stage1ByAcc))
	for accID := range stage1ByAcc {
		accIDs = append(accIDs, accID)
	}
	sort.Strings(accIDs)

	stage1Total := ZeroDecimal(sc)
	for _, accID := range accIDs {
		idxs := stage1ByAcc[accID]
		accUnits, ok := accSupply[accID]
		if !ok {
			accUnits = ZeroDecimal(sc)
		}
		accUnitsRat := accUnits.Rat()
		accReqRats := make([]*big.Rat, len(idxs))
		accReqSum := new(big.Rat)
		for k, idx := range idxs {
			req := reqs[idx]
			var r *big.Rat
			if req.IsPercent {
				if req.Percent == nil || req.Percent.Sign() < 0 {
					return nil, fmt.Errorf("negative percent earmark request")
				}
				if accUnitsRat.Sign() > 0 && req.Percent.Sign() > 0 {
					r = new(big.Rat).Mul(accUnitsRat, new(big.Rat).Quo(req.Percent, hundred))
				} else {
					r = new(big.Rat)
				}
			} else {
				if req.FixedUnits == nil {
					r = new(big.Rat)
				} else if req.FixedUnits.Sign() < 0 {
					return nil, fmt.Errorf("negative fixed earmark request")
				} else {
					r = new(big.Rat).Set(req.FixedUnits)
				}
			}
			accReqRats[k] = r
			res.RequestedUnits[idx] = r
			accReqSum.Add(accReqSum, r)
		}

		effDecs, wasScaled, err := ResolveEarmarksExact(accUnits, accReqRats, sc)
		if err != nil {
			return nil, err
		}
		accEarmarked := ZeroDecimal(sc)
		for k, idx := range idxs {
			res.EffectiveUnits[idx] = effDecs[k]
			res.EarmarkScaled[idx] = wasScaled
			accEarmarked = accEarmarked.Add(effDecs[k]).Rescale(sc)
		}
		accUnmarked := accUnits.Sub(accEarmarked).Rescale(sc)
		if accUnmarked.IsNeg() {
			accUnmarked = ZeroDecimal(sc)
		}
		res.AccountEarmarked[accID] = accEarmarked
		res.AccountUnmarked[accID] = accUnmarked
		res.AccountScaled[accID] = wasScaled
		res.AccountReqSum[accID] = accReqSum
		stage1Total = stage1Total.Add(accEarmarked).Rescale(sc)
		if wasScaled {
			res.AnyScaled = true
		}
	}

	// Stage 2: compute remaining unmarked pool across all eligible accounts and resolve asset-level earmarks.
	poolRem := totalUnits.Sub(stage1Total).Rescale(sc)
	if poolRem.IsNeg() {
		poolRem = ZeroDecimal(sc)
	}
	res.PoolRemainingUnits = poolRem
	poolRemRat := poolRem.Rat()

	if len(stage2Idx) > 0 {
		poolReqRats := make([]*big.Rat, len(stage2Idx))
		poolReqSum := new(big.Rat)
		for k, idx := range stage2Idx {
			req := reqs[idx]
			var r *big.Rat
			if req.IsPercent {
				if req.Percent == nil || req.Percent.Sign() < 0 {
					return nil, fmt.Errorf("negative percent earmark request")
				}
				if poolRemRat.Sign() > 0 && req.Percent.Sign() > 0 {
					r = new(big.Rat).Mul(poolRemRat, new(big.Rat).Quo(req.Percent, hundred))
				} else {
					r = new(big.Rat)
				}
			} else {
				if req.FixedUnits == nil {
					r = new(big.Rat)
				} else if req.FixedUnits.Sign() < 0 {
					return nil, fmt.Errorf("negative fixed earmark request")
				} else {
					r = new(big.Rat).Set(req.FixedUnits)
				}
			}
			poolReqRats[k] = r
			res.RequestedUnits[idx] = r
			poolReqSum.Add(poolReqSum, r)
		}

		effDecs, poolScaled, err := ResolveEarmarksExact(poolRem, poolReqRats, sc)
		if err != nil {
			return nil, err
		}
		poolEarmarked := ZeroDecimal(sc)
		for k, idx := range stage2Idx {
			res.EffectiveUnits[idx] = effDecs[k]
			res.EarmarkScaled[idx] = poolScaled
			poolEarmarked = poolEarmarked.Add(effDecs[k]).Rescale(sc)
		}
		res.PoolEarmarkedUnits = poolEarmarked
		res.PoolScaled = poolScaled
		res.PoolReqSum = poolReqSum
		if poolScaled {
			res.AnyScaled = true
		}
	} else {
		res.PoolEarmarkedUnits = ZeroDecimal(sc)
	}

	res.TotalEarmarkedUnits = stage1Total.Add(res.PoolEarmarkedUnits).Rescale(sc)
	res.TotalUnmarkedUnits = totalUnits.Sub(res.TotalEarmarkedUnits).Rescale(sc)
	if res.TotalUnmarkedUnits.IsNeg() {
		res.TotalUnmarkedUnits = ZeroDecimal(sc)
	}
	return res, nil
}

// GetAggregatedAssets returns all vault-global assets aggregated across all budgets & accounts,
// with per-account breakdowns, cross-portfolio earmarks (with live drift protection), and remaining unmarked capacity.
func (v *Vault) GetAggregatedAssets(baseCurrency string) ([]AggregatedAssetView, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	views, _, _, _, err := computeAggregatedAssetsLocked(context.Background(), sqlcdb.New(v.db), baseCurrency)
	return views, err
}

type resolvedEarmarkDetail struct {
	earmarkID     string
	portfolioID   string
	portfolioName string
	classID       string
	className     string
	classColor    string
	assetCode     string
	accountID     string
	accountName   string
	mode          string
	amountDec     Decimal
	currencyCode  string
	withinFormula string
	reqUnitsRat   *big.Rat
	effUnitsDec   Decimal
	effPctRat     *big.Rat
	effValBaseRat *big.Rat
	wasScaled     bool
	overWarning   string
}

func computeAggregatedAssetsLocked(ctx context.Context, q *sqlcdb.Queries, baseCurrency string) ([]AggregatedAssetView, map[string]*resolvedEarmarkDetail, map[string]*rawAssetAgg, *exactFXContext, error) {
	aggMap, fxCtx, err := computeRawAssetTotalsTx(ctx, q, baseCurrency)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	allEarmarks, err := q.ListAllPortfolioEarmarks(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	earmarksByCode := make(map[string][]sqlcdb.ListAllPortfolioEarmarksRow)
	for _, e := range allEarmarks {
		code := strings.ToUpper(strings.TrimSpace(e.AssetCode))
		earmarksByCode[code] = append(earmarksByCode[code], e)
		if aggMap[code] == nil {
			aggMap[code] = &rawAssetAgg{
				code:          code,
				name:          code,
				kind:          AssetKindSecurity,
				quoteCurrency: fxCtx.targetBase,
				precision:     2,
				unitPrice:     DecimalFromInt64(1, 0),
				totalUnits:    ZeroDecimal(2),
				totalValQuote: new(big.Rat),
				totalValBase:  new(big.Rat),
			}
		}
	}

	codes := make([]string, 0, len(aggMap))
	for c := range aggMap {
		codes = append(codes, c)
	}
	sort.Strings(codes)

	baseDP := CurrencyDecimalPlaces(fxCtx.targetBase)
	hundred := big.NewRat(100, 1)
	views := make([]AggregatedAssetView, 0, len(codes))
	resolvedByID := make(map[string]*resolvedEarmarkDetail, len(allEarmarks))

	for _, code := range codes {
		agg := aggMap[code]
		quoteDP := CurrencyDecimalPlaces(agg.quoteCurrency)
		eList := earmarksByCode[code]

		accSupplies := make([]TwoStageAccountSupply, 0, len(agg.accounts))
		accByID := make(map[string]*rawPosAccount, len(agg.accounts))
		for i := range agg.accounts {
			a := &agg.accounts[i]
			accSupplies = append(accSupplies, TwoStageAccountSupply{
				AccountID: a.accountID,
				Units:     a.units,
			})
			accByID[a.accountID] = a
		}

		twoStageReqs := make([]TwoStageEarmarkRequest, len(eList))
		accNameByID := make(map[string]string, len(agg.accounts))
		for _, a := range agg.accounts {
			accNameByID[a.accountID] = a.accountName
		}
		for i, e := range eList {
			amtDec := MustDecimalFromDB(e.AmountInt, int(e.AmountScale))
			accID := strings.TrimSpace(e.AccountID)
			if accID != "" && accNameByID[accID] == "" && strings.TrimSpace(e.AccountName) != "" {
				accNameByID[accID] = strings.TrimSpace(e.AccountName)
			}
			twoStageReqs[i] = buildTwoStageRequest(accID, e.Mode, amtDec, e.CurrencyCode, agg.unitPrice.Rat(), agg.quoteCurrency, fxCtx)
		}

		res, err := ResolveEarmarksTwoStage(accSupplies, twoStageReqs, agg.precision)
		if err != nil {
			return nil, nil, nil, nil, err
		}

		// Build per-account and pool over-earmark warnings.
		accOverWarns := make(map[string]string)
		var allWarns []string
		for accID, scaled := range res.AccountScaled {
			if !scaled {
				continue
			}
			accLabel := accNameByID[accID]
			if accLabel == "" {
				accLabel = accID
			}
			accObj := accByID[accID]
			if accObj != nil && accObj.units.IsPos() {
				reqPct := new(big.Rat).Mul(new(big.Rat).Quo(res.AccountReqSum[accID], accObj.units.Rat()), hundred)
				accOverWarns[accID] = fmt.Sprintf("%s in %s is over-earmarked (%s%% requested across portfolios); proportionally scaled to 100%% of account holdings.",
					code, accLabel, DecimalFromRat(reqPct, 2).TrimString())
			} else {
				accOverWarns[accID] = fmt.Sprintf("%s in %s is over-earmarked with 0 current holdings; effective allocation scaled to 0.", code, accLabel)
			}
			allWarns = append(allWarns, accOverWarns[accID])
		}
		sort.Strings(allWarns)

		poolOverWarn := ""
		if res.PoolScaled {
			if res.PoolRemainingUnits.IsPos() {
				reqPct := new(big.Rat).Mul(new(big.Rat).Quo(res.PoolReqSum, res.PoolRemainingUnits.Rat()), hundred)
				poolOverWarn = fmt.Sprintf("%s is over-earmarked (%s%% requested across portfolios); proportionally scaled to 100%% of remaining pool holdings.",
					code, DecimalFromRat(reqPct, 2).TrimString())
			} else {
				poolOverWarn = fmt.Sprintf("%s is over-earmarked with 0 remaining pool holdings; effective allocation scaled to 0.", code)
			}
			allWarns = append(allWarns, poolOverWarn)
		}
		assetOverWarn := strings.Join(allWarns, " ")

		// First pass: compute exact base values for Stage 1 (account-scoped) slices so Stage 2 pool base value is exact.
		totalUnitsRat := agg.totalUnits.Rat()
		stage1ValBaseByAcc := make(map[string]*big.Rat, len(agg.accounts))
		stage1ValBaseTotal := new(big.Rat)
		sliceValBase := make([]*big.Rat, len(eList))

		for i, e := range eList {
			accID := strings.TrimSpace(e.AccountID)
			if accID == "" {
				continue
			}
			effU := res.EffectiveUnits[i]
			effValBaseRat := new(big.Rat)
			if a := accByID[accID]; a != nil && a.units.IsPos() {
				share := new(big.Rat).Quo(effU.Rat(), a.units.Rat())
				effValBaseRat = new(big.Rat).Mul(a.valueBase, share)
			}
			sliceValBase[i] = effValBaseRat
			if prev, ok := stage1ValBaseByAcc[accID]; ok {
				prev.Add(prev, effValBaseRat)
			} else {
				stage1ValBaseByAcc[accID] = new(big.Rat).Set(effValBaseRat)
			}
			stage1ValBaseTotal.Add(stage1ValBaseTotal, effValBaseRat)
		}

		poolValBase := new(big.Rat).Sub(agg.totalValBase, stage1ValBaseTotal)
		if poolValBase.Sign() < 0 {
			poolValBase = new(big.Rat)
		}
		poolRemRat := res.PoolRemainingUnits.Rat()
		for i, e := range eList {
			if strings.TrimSpace(e.AccountID) != "" {
				continue
			}
			effU := res.EffectiveUnits[i]
			effValBaseRat := new(big.Rat)
			if poolRemRat.Sign() > 0 {
				share := new(big.Rat).Quo(effU.Rat(), poolRemRat)
				effValBaseRat = new(big.Rat).Mul(poolValBase, share)
			}
			sliceValBase[i] = effValBaseRat
		}

		earmarkedUnits := res.TotalEarmarkedUnits
		earmarkedValBaseRat := new(big.Rat)
		slices := make([]AggregatedAssetEarmarkSlice, 0, len(eList))

		for i, e := range eList {
			amtDec := MustDecimalFromDB(e.AmountInt, int(e.AmountScale))
			accID := strings.TrimSpace(e.AccountID)
			accName := accNameByID[accID]
			if accName == "" {
				accName = strings.TrimSpace(e.AccountName)
			}
			effU := res.EffectiveUnits[i]
			effValBaseRat := sliceValBase[i]
			if effValBaseRat == nil {
				effValBaseRat = new(big.Rat)
			}
			earmarkedValBaseRat.Add(earmarkedValBaseRat, effValBaseRat)

			effPctRat := new(big.Rat)
			if totalUnitsRat.Sign() > 0 {
				share := new(big.Rat).Quo(effU.Rat(), totalUnitsRat)
				effPctRat = new(big.Rat).Mul(share, hundred)
			}

			sliceWarn := poolOverWarn
			if accID != "" {
				sliceWarn = accOverWarns[accID]
			}
			sliceScaled := res.EarmarkScaled[i]

			det := &resolvedEarmarkDetail{
				earmarkID:     e.ID,
				portfolioID:   e.PortfolioID,
				portfolioName: e.PortfolioName,
				classID:       e.AssetClassID,
				className:     e.AssetClassName,
				classColor:    e.AssetClassColor,
				assetCode:     code,
				accountID:     accID,
				accountName:   accName,
				mode:          e.Mode,
				amountDec:     amtDec,
				currencyCode:  e.CurrencyCode,
				withinFormula: e.WithinClassFormula,
				reqUnitsRat:   res.RequestedUnits[i],
				effUnitsDec:   effU,
				effPctRat:     effPctRat,
				effValBaseRat: effValBaseRat,
				wasScaled:     sliceScaled,
				overWarning:   sliceWarn,
			}
			resolvedByID[e.ID] = det

			slices = append(slices, AggregatedAssetEarmarkSlice{
				EarmarkID:             e.ID,
				PortfolioID:           e.PortfolioID,
				PortfolioName:         e.PortfolioName,
				AssetClassID:          e.AssetClassID,
				AssetClassName:        e.AssetClassName,
				AssetClassColor:       e.AssetClassColor,
				AccountID:             accID,
				AccountName:           accName,
				Mode:                  e.Mode,
				AmountDecimal:         amtDec.TrimString(),
				CurrencyCode:          e.CurrencyCode,
				WithinClassFormula:    e.WithinClassFormula,
				RequestedUnitsDecimal: DecimalFromRat(res.RequestedUnits[i], agg.precision).TrimString(),
				EffectiveUnitsDecimal: effU.TrimString(),
				EffectivePctDecimal:   DecimalFromRat(effPctRat, 2).TrimString(),
				EffectiveValueBase:    DecimalFromRat(effValBaseRat, baseDP).String(),
				WasScaled:             sliceScaled,
			})
		}

		unmarkedUnits := res.TotalUnmarkedUnits
		earmarkedPctRat := new(big.Rat)
		unmarkedPctRat := new(big.Rat)
		unmarkedValBaseRat := new(big.Rat)
		if totalUnitsRat.Sign() > 0 {
			earmarkedPctRat = new(big.Rat).Mul(new(big.Rat).Quo(earmarkedUnits.Rat(), totalUnitsRat), hundred)
			unmarkedPctRat = new(big.Rat).Sub(hundred, earmarkedPctRat)
			if unmarkedPctRat.Sign() < 0 {
				unmarkedPctRat = new(big.Rat)
			}
			unmarkedValBaseRat = new(big.Rat).Sub(agg.totalValBase, earmarkedValBaseRat)
			if unmarkedValBaseRat.Sign() < 0 {
				unmarkedValBaseRat = new(big.Rat)
			}
		}

		accBreakdowns := make([]AggregatedAssetAccountBreakdown, 0, len(agg.accounts))
		for _, a := range agg.accounts {
			accEarU := res.AccountEarmarked[a.accountID]
			accUnmU := res.AccountUnmarked[a.accountID]
			accEarVal := stage1ValBaseByAcc[a.accountID]
			if accEarVal == nil {
				accEarVal = new(big.Rat)
			}
			accUnmVal := new(big.Rat).Sub(a.valueBase, accEarVal)
			if accUnmVal.Sign() < 0 {
				accUnmVal = new(big.Rat)
			}
			accEarPct := new(big.Rat)
			accUnmPct := new(big.Rat)
			if a.units.IsPos() {
				accEarPct = new(big.Rat).Mul(new(big.Rat).Quo(accEarU.Rat(), a.units.Rat()), hundred)
				accUnmPct = new(big.Rat).Sub(hundred, accEarPct)
				if accUnmPct.Sign() < 0 {
					accUnmPct = new(big.Rat)
				}
			}

			accBreakdowns = append(accBreakdowns, AggregatedAssetAccountBreakdown{
				PositionID:                a.positionID,
				AccountID:                 a.accountID,
				AccountName:               a.accountName,
				AccountType:               a.accountType,
				BudgetID:                  a.budgetID,
				BudgetName:                a.budgetName,
				OnBudget:                  a.onBudget,
				UnitsDecimal:              a.units.TrimString(),
				ValueQuoteDecimal:         DecimalFromRat(a.valueQuote, quoteDP).String(),
				ValueBaseDecimal:          DecimalFromRat(a.valueBase, baseDP).String(),
				EarmarkedUnitsDecimal:     accEarU.TrimString(),
				EarmarkedPctDecimal:       DecimalFromRat(accEarPct, 2).TrimString(),
				EarmarkedValueBaseDecimal: DecimalFromRat(accEarVal, baseDP).String(),
				UnmarkedUnitsDecimal:      accUnmU.TrimString(),
				UnmarkedPctDecimal:        DecimalFromRat(accUnmPct, 2).TrimString(),
				UnmarkedValueBaseDecimal:  DecimalFromRat(accUnmVal, baseDP).String(),
				OverEarmarked:             res.AccountScaled[a.accountID],
				OverEarmarkWarning:        accOverWarns[a.accountID],
			})
		}

		views = append(views, AggregatedAssetView{
			AssetCode:             code,
			AssetName:             agg.name,
			AssetKind:             agg.kind,
			QuoteCurrency:         agg.quoteCurrency,
			BaseCurrency:          fxCtx.targetBase,
			Precision:             agg.precision,
			UnitPriceDecimal:      agg.unitPrice.TrimString(),
			TotalUnitsDecimal:     agg.totalUnits.TrimString(),
			TotalValueQuote:       DecimalFromRat(agg.totalValQuote, quoteDP).String(),
			TotalValueBase:        DecimalFromRat(agg.totalValBase, baseDP).String(),
			EarmarkedUnitsDecimal: earmarkedUnits.TrimString(),
			EarmarkedPctDecimal:   DecimalFromRat(earmarkedPctRat, 2).TrimString(),
			EarmarkedValueBase:    DecimalFromRat(earmarkedValBaseRat, baseDP).String(),
			UnmarkedUnitsDecimal:  unmarkedUnits.TrimString(),
			UnmarkedPctDecimal:    DecimalFromRat(unmarkedPctRat, 2).TrimString(),
			UnmarkedValueBase:     DecimalFromRat(unmarkedValBaseRat, baseDP).String(),
			OverEarmarked:         res.AnyScaled,
			OverEarmarkWarning:    assetOverWarn,
			Accounts:              accBreakdowns,
			Earmarks:              slices,
		})
	}
	return views, resolvedByID, aggMap, fxCtx, nil
}

func loadPortfolioVarRatMap(ctx context.Context, q *sqlcdb.Queries, portfolioID string) (map[string]*big.Rat, error) {
	rows, err := q.ListPortfolioVariables(ctx, portfolioID)
	if err != nil {
		return nil, err
	}
	vars := make(map[string]*big.Rat, len(rows))
	for _, r := range rows {
		vars[strings.ToLower(r.Name)] = MustDecimalFromDB(r.ValueInt, int(r.ValueScale)).Rat()
	}
	return vars, nil
}

// resolveSiblingTargetsRat evaluates formulas for a group of sibling items (asset classes or within-class assets).
// Blank formulas auto-split max(0, 100 - sum(explicit)) / count(blank).
// Returns per-item target % (*big.Rat), isAutoSplit flags, formula errors, total sum, and validation warning.
func resolveSiblingTargetsRat(formulas []string, vars map[string]*big.Rat, now time.Time) (
	targets []*big.Rat,
	isAuto []bool,
	errs []string,
	sumRat *big.Rat,
	warning string,
) {
	n := len(formulas)
	targets = make([]*big.Rat, n)
	isAuto = make([]bool, n)
	errs = make([]string, n)
	sumRat = new(big.Rat)
	if n == 0 {
		return
	}

	hundred := big.NewRat(100, 1)
	explicitSum := new(big.Rat)
	var blankIdx []int

	hasFormulaErr := false
	for i, raw := range formulas {
		f := strings.TrimSpace(raw)
		if f == "" {
			isAuto[i] = true
			blankIdx = append(blankIdx, i)
			targets[i] = new(big.Rat)
			continue
		}
		val, err := EvaluateFormulaRat(f, vars, now)
		if err != nil {
			errs[i] = err.Error()
			hasFormulaErr = true
			targets[i] = new(big.Rat)
			continue
		}
		if val.Sign() < 0 {
			val = new(big.Rat)
		}
		targets[i] = val
		explicitSum.Add(explicitSum, val)
	}

	if len(blankIdx) > 0 {
		rem := new(big.Rat).Sub(hundred, explicitSum)
		if rem.Sign() < 0 {
			rem = new(big.Rat)
		}
		each := new(big.Rat).Quo(rem, big.NewRat(int64(len(blankIdx)), 1))
		for _, idx := range blankIdx {
			targets[idx] = new(big.Rat).Set(each)
		}
	}

	for _, t := range targets {
		sumRat.Add(sumRat, t)
	}
	if sumRat.Cmp(hundred) != 0 {
		warning = fmt.Sprintf("Target allocations sum to %s%% instead of 100%%.", DecimalFromRat(sumRat, 2).TrimString())
	} else if hasFormulaErr {
		warning = "One or more target formulas have errors; fix them to evaluate targets accurately."
	}
	return
}

// EvaluatePortfolio evaluates a portfolio's hierarchical targets, actuals, drift, over-earmark warnings,
// and exact tax-location account rebalancing recommendations (BUY/SELL/MOVE) at both Asset Class and Asset levels.
func (v *Vault) EvaluatePortfolio(portfolioID string, newCashDecimal string) (*PortfolioEvaluationView, error) {
	return v.EvaluatePortfolioAt(portfolioID, newCashDecimal, time.Now())
}

// EvaluatePortfolioAt evaluates a portfolio as of a specific timestamp (for deterministic built-in date variable testing).
func (v *Vault) EvaluatePortfolioAt(portfolioID string, newCashDecimal string, now time.Time) (*PortfolioEvaluationView, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	portfolioID = strings.TrimSpace(portfolioID)
	if portfolioID == "" {
		return nil, fmt.Errorf("portfolioId is required")
	}
	newCashDec := ZeroDecimal(2)
	if strings.TrimSpace(newCashDecimal) != "" {
		parsed, err := ParseDecimal(newCashDecimal)
		if err != nil {
			return nil, fmt.Errorf("invalid newCashDecimal %q: %w", newCashDecimal, err)
		}
		if parsed.IsNeg() {
			return nil, fmt.Errorf("newCashDecimal cannot be negative")
		}
		newCashDec = parsed
	}

	ctx := context.Background()
	q := sqlcdb.New(v.db)

	portRow, err := q.GetPortfolioByID(ctx, portfolioID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("portfolio %q not found", portfolioID)
		}
		return nil, err
	}
	port := Portfolio{
		ID:           portRow.ID,
		Name:         portRow.Name,
		BaseCurrency: portRow.BaseCurrency,
		SortOrder:    int(portRow.SortOrder),
		CreatedAt:    portRow.CreatedAt,
	}
	baseDP := CurrencyDecimalPlaces(port.BaseCurrency)

	varRows, err := q.ListPortfolioVariables(ctx, portfolioID)
	if err != nil {
		return nil, err
	}
	varsList := make([]PortfolioVariable, 0, len(varRows))
	varRats := make(map[string]*big.Rat, len(varRows))
	for _, vr := range varRows {
		d := MustDecimalFromDB(vr.ValueInt, int(vr.ValueScale))
		varsList = append(varsList, PortfolioVariable{
			ID:           vr.ID,
			PortfolioID:  vr.PortfolioID,
			Name:         vr.Name,
			ValueDecimal: d.TrimString(),
			SortOrder:    int(vr.SortOrder),
		})
		varRats[strings.ToLower(vr.Name)] = d.Rat()
	}

	builtInRats := BuiltInFormulaVariables(now)
	builtInStrs := make(map[string]string, len(builtInRats))
	for k, r := range builtInRats {
		builtInStrs[k] = DecimalFromRat(r, 0).String()
	}

	classRows, err := q.ListPortfolioAssetClasses(ctx, portfolioID)
	if err != nil {
		return nil, err
	}
	earmarkRows, err := q.ListPortfolioEarmarksByPortfolio(ctx, portfolioID)
	if err != nil {
		return nil, err
	}
	prioRows, err := q.ListPortfolioAccountPriorities(ctx, portfolioID)
	if err != nil {
		return nil, err
	}

	// Compute vault-global aggregated assets + live drift-protected earmark slices in portfolio's base currency.
	aggViews, resolvedByID, rawAggMap, fxCtx, err := computeAggregatedAssetsLocked(ctx, q, port.BaseCurrency)
	if err != nil {
		return nil, err
	}
	aggByCode := make(map[string]AggregatedAssetView, len(aggViews))
	for _, av := range aggViews {
		aggByCode[av.AssetCode] = av
	}

	// Group account priorities by (classID, assetCode).
	prioByClass := make(map[string][]PortfolioAccountPriority)
	prioByClassAsset := make(map[string][]PortfolioAccountPriority)
	for _, pr := range prioRows {
		p := PortfolioAccountPriority{
			ID:            pr.ID,
			PortfolioID:   pr.PortfolioID,
			AssetClassID:  pr.AssetClassID,
			AssetCode:     strings.ToUpper(strings.TrimSpace(pr.AssetCode)),
			AccountID:     pr.AccountID,
			AccountName:   pr.AccountName,
			BudgetID:      pr.BudgetID,
			BudgetName:    pr.BudgetName,
			PriorityOrder: int(pr.PriorityOrder),
		}
		if p.AssetCode == "" {
			prioByClass[p.AssetClassID] = append(prioByClass[p.AssetClassID], p)
		} else {
			prioByClassAsset[p.AssetClassID+"|"+p.AssetCode] = append(prioByClassAsset[p.AssetClassID+"|"+p.AssetCode], p)
		}
	}

	// Group portfolio earmarks by classID and sum total portfolio value.
	earmarksByClass := make(map[string][]sqlcdb.ListPortfolioEarmarksByPortfolioRow)
	totalPortfolioValRat := new(big.Rat)
	overWarnSet := make(map[string]bool)
	overWarnings := make([]string, 0)

	for _, er := range earmarkRows {
		earmarksByClass[er.AssetClassID] = append(earmarksByClass[er.AssetClassID], er)
		if det := resolvedByID[er.ID]; det != nil {
			totalPortfolioValRat.Add(totalPortfolioValRat, det.effValBaseRat)
			if det.overWarning != "" && !overWarnSet[det.overWarning] {
				overWarnSet[det.overWarning] = true
				overWarnings = append(overWarnings, det.overWarning)
			}
		}
	}

	projectedValRat := new(big.Rat).Add(totalPortfolioValRat, newCashDec.Rat())
	if projectedValRat.Sign() < 0 {
		projectedValRat = new(big.Rat)
	}

	// Level 1: Evaluate Asset Class target formulas.
	classFormulas := make([]string, len(classRows))
	for i, c := range classRows {
		classFormulas[i] = c.TargetFormula
	}
	classTargets, classAuto, classErrs, classSumRat, classSumWarn := resolveSiblingTargetsRat(classFormulas, varRats, now)

	hundred := big.NewRat(100, 1)
	evalClasses := make([]PortfolioClassEval, 0, len(classRows))
	classRecs := make([]RebalanceRecommendation, 0)
	assetRecs := make([]RebalanceRecommendation, 0)
	taxHints := make([]TaxLocationHint, 0)

	for i, c := range classRows {
		cEarmarks := earmarksByClass[c.ID]
		cTargetPctRat := classTargets[i]
		cActualValRat := new(big.Rat)
		for _, er := range cEarmarks {
			if det := resolvedByID[er.ID]; det != nil {
				cActualValRat.Add(cActualValRat, det.effValBaseRat)
			}
		}

		cActualPctRat := new(big.Rat)
		if totalPortfolioValRat.Sign() > 0 {
			cActualPctRat = new(big.Rat).Mul(new(big.Rat).Quo(cActualValRat, totalPortfolioValRat), hundred)
		}
		cTargetValRat := new(big.Rat).Mul(projectedValRat, new(big.Rat).Quo(cTargetPctRat, hundred))
		cDeltaValRat := new(big.Rat).Sub(cTargetValRat, cActualValRat)
		cDriftPctRat := new(big.Rat).Sub(cActualPctRat, cTargetPctRat)

		// Level 2: Evaluate per-asset within-class target formulas.
		assetFormulas := make([]string, len(cEarmarks))
		for j, er := range cEarmarks {
			assetFormulas[j] = er.WithinClassFormula
		}
		withinTargets, withinAuto, withinErrs, withinSumRat, withinWarn := resolveSiblingTargetsRat(assetFormulas, varRats, now)

		evalAssets := make([]PortfolioAssetEval, 0, len(cEarmarks))
		cPrios := prioByClass[c.ID]
		if cPrios == nil {
			cPrios = []PortfolioAccountPriority{}
		}

		// Class-level rebalancing recommendation.
		cDeltaDec := DecimalFromRat(cDeltaValRat, baseDP)
		if !cDeltaDec.IsZero() {
			if cDeltaDec.IsPos() {
				// BUY: direct to highest-priority account for this class.
				var accID, accName, budName string
				reason := fmt.Sprintf("Underweight %s by %s %s", c.Name, cDeltaDec.String(), port.BaseCurrency)
				if len(cPrios) > 0 {
					accID, accName, budName = cPrios[0].AccountID, cPrios[0].AccountName, cPrios[0].BudgetName
					reason = fmt.Sprintf("Buy %s in highest-priority account (%s)", c.Name, accName)
				}
				classRecs = append(classRecs, RebalanceRecommendation{
					Level:             "class",
					Action:            "BUY",
					AssetClassID:      c.ID,
					AssetClassName:    c.Name,
					AccountID:         accID,
					AccountName:       accName,
					BudgetName:        budName,
					AmountBaseDecimal: cDeltaDec.String(),
					Reason:            reason,
				})
			} else {
				// SELL: pick lowest-priority account holding any asset in this class (respecting per-asset overrides).
				sellAmt := cDeltaDec.Abs()
				sellAccID, sellAccName, sellBudName := pickLowestPriorityAccountForClass(c.ID, cEarmarks, aggByCode, cPrios, prioByClassAsset)
				reason := fmt.Sprintf("Overweight %s by %s %s", c.Name, sellAmt.String(), port.BaseCurrency)
				if sellAccName != "" {
					reason = fmt.Sprintf("Sell %s from lowest-priority account (%s)", c.Name, sellAccName)
				}
				classRecs = append(classRecs, RebalanceRecommendation{
					Level:             "class",
					Action:            "SELL",
					AssetClassID:      c.ID,
					AssetClassName:    c.Name,
					AccountID:         sellAccID,
					AccountName:       sellAccName,
					BudgetName:        sellBudName,
					AmountBaseDecimal: sellAmt.String(),
					Reason:            reason,
				})
			}
		}

		for j, er := range cEarmarks {
			code := strings.ToUpper(strings.TrimSpace(er.AssetCode))
			erAccID := strings.TrimSpace(er.AccountID)
			erAccName := strings.TrimSpace(er.AccountName)
			av := aggByCode[code]
			det := resolvedByID[er.ID]
			if erAccName == "" && det != nil {
				erAccName = det.accountName
			}

			effTargetPctRat := new(big.Rat).Quo(new(big.Rat).Mul(cTargetPctRat, withinTargets[j]), hundred)
			actualValRat := new(big.Rat)
			actualUnitsDec := ZeroDecimal(av.Precision)
			wasScaled := false
			overWarn := ""
			if det != nil {
				actualValRat = det.effValBaseRat
				actualUnitsDec = det.effUnitsDec
				wasScaled = det.wasScaled
				overWarn = det.overWarning
			}

			actualPctRat := new(big.Rat)
			if totalPortfolioValRat.Sign() > 0 {
				actualPctRat = new(big.Rat).Mul(new(big.Rat).Quo(actualValRat, totalPortfolioValRat), hundred)
			}
			targetValRat := new(big.Rat).Mul(projectedValRat, new(big.Rat).Quo(effTargetPctRat, hundred))
			deltaValRat := new(big.Rat).Sub(targetValRat, actualValRat)
			driftPctRat := new(big.Rat).Sub(actualPctRat, effTargetPctRat)

			// Resolve account priority list: per-asset override first, else class-level default.
			effPrios := prioByClassAsset[c.ID+"|"+code]
			if len(effPrios) == 0 {
				effPrios = cPrios
			}

			evalAssets = append(evalAssets, PortfolioAssetEval{
				EarmarkID:                   er.ID,
				AssetCode:                   code,
				AssetName:                   av.AssetName,
				AssetKind:                   av.AssetKind,
				QuoteCurrency:               av.QuoteCurrency,
				Precision:                   av.Precision,
				AccountID:                   erAccID,
				AccountName:                 erAccName,
				Mode:                        er.Mode,
				AmountDecimal:               MustDecimalFromDB(er.AmountInt, int(er.AmountScale)).TrimString(),
				CurrencyCode:                er.CurrencyCode,
				WithinClassFormula:          er.WithinClassFormula,
				IsAutoSplit:                 withinAuto[j],
				FormulaError:                withinErrs[j],
				WithinClassTargetPctDecimal: DecimalFromRat(withinTargets[j], 2).TrimString(),
				EffectiveTargetPctDecimal:   DecimalFromRat(effTargetPctRat, 2).TrimString(),
				ActualUnitsDecimal:          actualUnitsDec.TrimString(),
				ActualValueBaseDecimal:      DecimalFromRat(actualValRat, baseDP).String(),
				ActualPctDecimal:            DecimalFromRat(actualPctRat, 2).TrimString(),
				TargetValueBaseDecimal:      DecimalFromRat(targetValRat, baseDP).String(),
				DeltaValueBaseDecimal:       DecimalFromRat(deltaValRat, baseDP).String(),
				DriftPctDecimal:             DecimalFromRat(driftPctRat, 2).TrimString(),
				WasScaled:                   wasScaled,
				OverEarmarkWarning:          overWarn,
				AccountPriorities:           effPrios,
			})

			// Compute exact unit price in portfolio base currency directly from asset unit price * FX rate.
			unitPriceInBaseRat := new(big.Rat)
			if rawAgg := rawAggMap[code]; rawAgg != nil && rawAgg.unitPrice.IsPos() {
				unitPriceInBaseRat = new(big.Rat).Mul(rawAgg.unitPrice.Rat(), fxCtx.rate(rawAgg.quoteCurrency, port.BaseCurrency))
			}

			// Locate locked account breakdown if this earmark is account-scoped.
			var lockedAcc *AggregatedAssetAccountBreakdown
			if erAccID != "" {
				for idx := range av.Accounts {
					if av.Accounts[idx].AccountID == erAccID {
						lockedAcc = &av.Accounts[idx]
						break
					}
				}
			}

			// Asset-level BUY / SELL recommendations respecting account-locked earmarks and tax-location priorities.
			deltaDec := DecimalFromRat(deltaValRat, baseDP)
			if !deltaDec.IsZero() {
				if deltaDec.IsPos() {
					var accID, accName, budName string
					reason := fmt.Sprintf("Buy %s to reach %s%% target", code, DecimalFromRat(effTargetPctRat, 2).TrimString())
					if erAccID != "" {
						accID = erAccID
						accName = erAccName
						if lockedAcc != nil {
							accName = lockedAcc.AccountName
							budName = lockedAcc.BudgetName
						}
						if accName != "" {
							reason = fmt.Sprintf("Buy %s in earmarked account (%s)", code, accName)
						}
					} else if len(effPrios) > 0 {
						accID, accName, budName = effPrios[0].AccountID, effPrios[0].AccountName, effPrios[0].BudgetName
						reason = fmt.Sprintf("Buy %s in highest-priority account (%s)", code, accName)
					} else if len(av.Accounts) > 0 {
						// Prefer an account with positive unmarked pool balance before falling back to accounts[0].
						chosen := av.Accounts[0]
						for _, cand := range av.Accounts {
							if uVal, _ := ParseDecimal(cand.UnmarkedValueBaseDecimal); uVal.IsPos() {
								chosen = cand
								break
							}
						}
						accID, accName, budName = chosen.AccountID, chosen.AccountName, chosen.BudgetName
					}
					unitsStr := ""
					if unitPriceInBaseRat.Sign() > 0 {
						uRat := new(big.Rat).Quo(deltaValRat, unitPriceInBaseRat)
						unitsStr = DecimalFromRat(uRat, av.Precision).TrimString()
					}
					assetRecs = append(assetRecs, RebalanceRecommendation{
						Level:             "asset",
						Action:            "BUY",
						AssetClassID:      c.ID,
						AssetClassName:    c.Name,
						AssetCode:         code,
						AccountID:         accID,
						AccountName:       accName,
						BudgetName:        budName,
						AmountBaseDecimal: deltaDec.String(),
						UnitsDecimal:      unitsStr,
						Reason:            reason,
					})
				} else if erAccID != "" {
					// SELL on an account-scoped earmark draws directly from its earmarked account.
					sellAmt := deltaDec.Abs()
					accName := erAccName
					budName := ""
					if lockedAcc != nil {
						accName = lockedAcc.AccountName
						budName = lockedAcc.BudgetName
					}
					unitsStr := ""
					if unitPriceInBaseRat.Sign() > 0 {
						uRat := new(big.Rat).Quo(new(big.Rat).Neg(deltaValRat), unitPriceInBaseRat)
						unitsStr = DecimalFromRat(uRat, av.Precision).TrimString()
					}
					reason := fmt.Sprintf("Sell %s to reach %s%% target", code, DecimalFromRat(effTargetPctRat, 2).TrimString())
					if accName != "" {
						reason = fmt.Sprintf("Sell %s from earmarked account (%s)", code, accName)
					}
					assetRecs = append(assetRecs, RebalanceRecommendation{
						Level:             "asset",
						Action:            "SELL",
						AssetClassID:      c.ID,
						AssetClassName:    c.Name,
						AssetCode:         code,
						AccountID:         erAccID,
						AccountName:       accName,
						BudgetName:        budName,
						AmountBaseDecimal: sellAmt.String(),
						UnitsDecimal:      unitsStr,
						Reason:            reason,
					})
				} else {
					// SELL: draw from lowest-priority (or unprioritized) accounts holding this asset first.
					remSellRat := new(big.Rat).Neg(deltaValRat)
					sortedHolders := sortAssetHoldersLowestPriorityFirst(av.Accounts, effPrios)
					if len(sortedHolders) == 0 {
						assetRecs = append(assetRecs, RebalanceRecommendation{
							Level:             "asset",
							Action:            "SELL",
							AssetClassID:      c.ID,
							AssetClassName:    c.Name,
							AssetCode:         code,
							AmountBaseDecimal: deltaDec.Abs().String(),
							Reason:            fmt.Sprintf("Sell %s to reach %s%% target", code, DecimalFromRat(effTargetPctRat, 2).TrimString()),
						})
					} else {
						for _, h := range sortedHolders {
							if remSellRat.Sign() <= 0 {
								break
							}
							hValDec, _ := ParseDecimal(h.UnmarkedValueBaseDecimal)
							if !hValDec.IsPos() {
								continue
							}
							takeRat := new(big.Rat).Set(remSellRat)
							if hValDec.Rat().Cmp(takeRat) < 0 {
								takeRat = hValDec.Rat()
							}
							takeDec := DecimalFromRat(takeRat, baseDP)
							if takeDec.IsZero() {
								continue
							}
							unitsStr := ""
							if unitPriceInBaseRat.Sign() > 0 {
								uRat := new(big.Rat).Quo(takeRat, unitPriceInBaseRat)
								unitsStr = DecimalFromRat(uRat, av.Precision).TrimString()
							}
							assetRecs = append(assetRecs, RebalanceRecommendation{
								Level:             "asset",
								Action:            "SELL",
								AssetClassID:      c.ID,
								AssetClassName:    c.Name,
								AssetCode:         code,
								AccountID:         h.AccountID,
								AccountName:       h.AccountName,
								BudgetName:        h.BudgetName,
								AmountBaseDecimal: takeDec.String(),
								UnitsDecimal:      unitsStr,
								Reason:            fmt.Sprintf("Sell %s from lowest-priority account (%s)", code, h.AccountName),
							})
							remSellRat.Sub(remSellRat, takeRat)
						}
						if remSellRat.Sign() > 0 {
							remDec := DecimalFromRat(remSellRat, baseDP)
							if remDec.IsPos() {
								unitsStr := ""
								if unitPriceInBaseRat.Sign() > 0 {
									uRat := new(big.Rat).Quo(remSellRat, unitPriceInBaseRat)
									unitsStr = DecimalFromRat(uRat, av.Precision).TrimString()
								}
								assetRecs = append(assetRecs, RebalanceRecommendation{
									Level:             "asset",
									Action:            "SELL",
									AssetClassID:      c.ID,
									AssetClassName:    c.Name,
									AssetCode:         code,
									AmountBaseDecimal: remDec.String(),
									UnitsDecimal:      unitsStr,
									Reason:            fmt.Sprintf("Sell remaining %s to reach %s%% target", code, DecimalFromRat(effTargetPctRat, 2).TrimString()),
								})
							}
						}
					}
				}
			}

			// Tax-Location Hints & MOVE recommendations: surface actionable hints only for asset-level
			// (non-account-locked) earmarks held in a lower-priority / unprioritized account.
			if erAccID == "" && len(effPrios) > 0 && actualUnitsDec.IsPos() && actualValRat.Sign() > 0 {
				topPrio := effPrios[0]
				prioRank := make(map[string]int, len(effPrios))
				for idx, p := range effPrios {
					prioRank[p.AccountID] = idx
				}
				remEarmarkedRat := new(big.Rat).Set(actualValRat)
				for _, acc := range av.Accounts {
					if remEarmarkedRat.Sign() <= 0 {
						break
					}
					accVal, _ := ParseDecimal(acc.UnmarkedValueBaseDecimal)
					if !accVal.IsPos() {
						continue
					}
					rank, ok := prioRank[acc.AccountID]
					if !ok || rank > 0 {
						moveRat := accVal.Rat()
						if moveRat.Cmp(remEarmarkedRat) > 0 {
							moveRat = new(big.Rat).Set(remEarmarkedRat)
						}
						moveDec := DecimalFromRat(moveRat, baseDP)
						if !moveDec.IsPos() {
							continue
						}
						remEarmarkedRat.Sub(remEarmarkedRat, moveRat)
						taxHints = append(taxHints, TaxLocationHint{
							AssetClassID:         c.ID,
							AssetClassName:       c.Name,
							AssetCode:            code,
							CurrentAccountID:     acc.AccountID,
							CurrentAccountName:   acc.AccountName,
							PreferredAccountID:   topPrio.AccountID,
							PreferredAccountName: topPrio.AccountName,
							AmountBaseDecimal:    moveDec.String(),
							Message: fmt.Sprintf("%s (%s %s) is held in %s; consider prioritizing %s for tax-location efficiency.",
								code, moveDec.String(), port.BaseCurrency, acc.AccountName, topPrio.AccountName),
						})
						unitsStr := ""
						if unitPriceInBaseRat.Sign() > 0 {
							uRat := new(big.Rat).Quo(moveRat, unitPriceInBaseRat)
							unitsStr = DecimalFromRat(uRat, av.Precision).TrimString()
						}
						assetRecs = append(assetRecs, RebalanceRecommendation{
							Level:             "asset",
							Action:            "MOVE",
							AssetClassID:      c.ID,
							AssetClassName:    c.Name,
							AssetCode:         code,
							AccountID:         topPrio.AccountID,
							AccountName:       topPrio.AccountName,
							BudgetName:        topPrio.BudgetName,
							AmountBaseDecimal: moveDec.String(),
							UnitsDecimal:      unitsStr,
							Reason:            fmt.Sprintf("Move %s from %s to higher-priority account (%s)", code, acc.AccountName, topPrio.AccountName),
						})
					}
				}
			}
		}

		evalClasses = append(evalClasses, PortfolioClassEval{
			ID:                       c.ID,
			PortfolioID:              c.PortfolioID,
			Name:                     c.Name,
			Color:                    c.Color,
			AssetKind:                c.AssetKind,
			TargetFormula:            c.TargetFormula,
			IsAutoSplit:              classAuto[i],
			FormulaError:             classErrs[i],
			SortOrder:                int(c.SortOrder),
			TargetPctDecimal:         DecimalFromRat(cTargetPctRat, 2).TrimString(),
			ActualValueBaseDecimal:   DecimalFromRat(cActualValRat, baseDP).String(),
			ActualPctDecimal:         DecimalFromRat(cActualPctRat, 2).TrimString(),
			TargetValueBaseDecimal:   DecimalFromRat(cTargetValRat, baseDP).String(),
			DeltaValueBaseDecimal:    DecimalFromRat(cDeltaValRat, baseDP).String(),
			DriftPctDecimal:          DecimalFromRat(cDriftPctRat, 2).TrimString(),
			WithinClassTargetSum:     DecimalFromRat(withinSumRat, 2).TrimString(),
			WithinClassTargetWarning: withinWarn,
			Assets:                   evalAssets,
			AccountPriorities:        cPrios,
		})
	}

	return &PortfolioEvaluationView{
		Portfolio:             port,
		BaseCurrency:          port.BaseCurrency,
		BaseDecimalPlaces:     baseDP,
		TotalValueBaseDecimal: DecimalFromRat(totalPortfolioValRat, baseDP).String(),
		NewCashBaseDecimal:    newCashDec.Rescale(baseDP).String(),
		ProjectedValueBase:    DecimalFromRat(projectedValRat, baseDP).String(),
		TargetPctSumDecimal:   DecimalFromRat(classSumRat, 2).TrimString(),
		TargetSumWarning:      classSumWarn,
		OverEarmarkWarnings:   overWarnings,
		Variables:             varsList,
		BuiltInVariables:      builtInStrs,
		Classes:               evalClasses,
		ClassRecommendations:  classRecs,
		AssetRecommendations:  assetRecs,
		TaxLocationHints:      taxHints,
	}, nil
}

func sortAssetHoldersLowestPriorityFirst(accounts []AggregatedAssetAccountBreakdown, prios []PortfolioAccountPriority) []AggregatedAssetAccountBreakdown {
	prioRank := make(map[string]int, len(prios))
	for i, p := range prios {
		prioRank[p.AccountID] = i
	}
	out := make([]AggregatedAssetAccountBreakdown, len(accounts))
	copy(out, accounts)
	sort.SliceStable(out, func(i, j int) bool {
		ri, oki := prioRank[out[i].AccountID]
		rj, okj := prioRank[out[j].AccountID]
		// Unprioritized accounts come FIRST (lowest priority -> sell first).
		if !oki && okj {
			return true
		}
		if oki && !okj {
			return false
		}
		if oki && okj && ri != rj {
			return ri > rj // higher index = lower priority -> sell first
		}
		return out[i].AccountName < out[j].AccountName
	})
	return out
}

func pickLowestPriorityAccountForClass(classID string, earmarks []sqlcdb.ListPortfolioEarmarksByPortfolioRow, aggByCode map[string]AggregatedAssetView, classPrios []PortfolioAccountPriority, prioByClassAsset map[string][]PortfolioAccountPriority) (string, string, string) {
	type candidate struct {
		acc      AggregatedAssetAccountBreakdown
		hasPrio  bool
		prioRank int
	}
	var cands []candidate
	for _, er := range earmarks {
		code := strings.ToUpper(strings.TrimSpace(er.AssetCode))
		erAccID := strings.TrimSpace(er.AccountID)
		effPrios := prioByClassAsset[classID+"|"+code]
		if len(effPrios) == 0 {
			effPrios = classPrios
		}
		rankMap := make(map[string]int, len(effPrios))
		for idx, p := range effPrios {
			rankMap[p.AccountID] = idx
		}
		for _, a := range aggByCode[code].Accounts {
			if erAccID != "" {
				if a.AccountID != erAccID {
					continue
				}
				val, _ := ParseDecimal(a.ValueBaseDecimal)
				if !val.IsPos() {
					continue
				}
			} else {
				val, _ := ParseDecimal(a.UnmarkedValueBaseDecimal)
				if !val.IsPos() {
					continue
				}
			}
			r, ok := rankMap[a.AccountID]
			cands = append(cands, candidate{acc: a, hasPrio: ok, prioRank: r})
		}
	}
	if len(cands) == 0 {
		return "", "", ""
	}
	sort.SliceStable(cands, func(i, j int) bool {
		// Unprioritized accounts come FIRST (lowest priority -> sell first).
		if !cands[i].hasPrio && cands[j].hasPrio {
			return true
		}
		if cands[i].hasPrio && !cands[j].hasPrio {
			return false
		}
		if cands[i].hasPrio && cands[j].hasPrio && cands[i].prioRank != cands[j].prioRank {
			return cands[i].prioRank > cands[j].prioRank // higher index = lower priority -> sell first
		}
		return cands[i].acc.AccountName < cands[j].acc.AccountName
	})
	return cands[0].acc.AccountID, cands[0].acc.AccountName, cands[0].acc.BudgetName
}
