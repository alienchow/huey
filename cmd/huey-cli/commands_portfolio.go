package main

import (
	"fmt"
	"strings"

	"huey/internal/vault"
)

func resolvePortfolio(v *vault.Vault, ref string) (*vault.Portfolio, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return nil, errUsage("portfolio ID or name is required")
	}
	list, err := v.ListPortfolios()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == trimmed {
			return &list[i], nil
		}
	}
	var matches []vault.Portfolio
	for _, p := range list {
		if strings.EqualFold(strings.TrimSpace(p.Name), trimmed) {
			matches = append(matches, p)
		}
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	if len(matches) > 1 {
		return nil, errUsage("ambiguous portfolio name %q; specify exact portfolio ID", trimmed)
	}
	return nil, fmt.Errorf("portfolio %q not found", trimmed)
}

func resolvePortfolioClass(v *vault.Vault, portfolioID, ref string) (*vault.PortfolioAssetClass, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return nil, errUsage("asset class ID or name is required")
	}
	list, err := v.ListPortfolioAssetClasses(portfolioID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == trimmed {
			return &list[i], nil
		}
	}
	var matches []vault.PortfolioAssetClass
	for _, c := range list {
		if strings.EqualFold(strings.TrimSpace(c.Name), trimmed) {
			matches = append(matches, c)
		}
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	if len(matches) > 1 {
		return nil, errUsage("ambiguous asset class name %q; specify exact class ID", trimmed)
	}
	return nil, fmt.Errorf("asset class %q not found in portfolio", trimmed)
}

func cmdPortfolio(v *vault.Vault, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("portfolio requires a subcommand: list | create | update | delete | vars | set-var | delete-var | classes | save-class | delete-class | earmark | delete-earmark | priorities | set-priorities | assets | evaluate | rebalance")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list", "ls":
		return v.ListPortfolios()

	case "create":
		fs := newFlagSet("portfolio create")
		name := fs.String("name", "", "Portfolio name (required)")
		baseCur := fs.String("base-currency", "", "Base currency code (defaults to vault budget currency)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errUsage("--name is required")
		}
		return v.SavePortfolio(vault.SavePortfolioRequest{
			Name:         *name,
			BaseCurrency: *baseCur,
		})

	case "update":
		fs := newFlagSet("portfolio update")
		id := fs.String("id", "", "Portfolio ID or name (required)")
		name := fs.String("name", "", "New portfolio name")
		baseCur := fs.String("base-currency", "", "New base currency code")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *id)
		if err != nil {
			return nil, err
		}
		newName := strings.TrimSpace(*name)
		if newName == "" {
			newName = p.Name
		}
		newCur := strings.TrimSpace(*baseCur)
		if newCur == "" {
			newCur = p.BaseCurrency
		}
		return v.SavePortfolio(vault.SavePortfolioRequest{
			ID:           p.ID,
			Name:         newName,
			BaseCurrency: newCur,
		})

	case "delete", "rm":
		fs := newFlagSet("portfolio delete")
		id := fs.String("id", "", "Portfolio ID or name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *id)
		if err != nil {
			return nil, err
		}
		if err := v.DeletePortfolio(p.ID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": p.ID}, nil

	case "vars", "variables":
		fs := newFlagSet("portfolio vars")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		return v.ListPortfolioVariables(p.ID)

	case "set-var":
		fs := newFlagSet("portfolio set-var")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		id := fs.String("id", "", "Existing variable ID to update (optional)")
		name := fs.String("name", "", "Variable name (required)")
		val := fs.String("value", "", "Exact decimal value (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" || strings.TrimSpace(*val) == "" {
			return nil, errUsage("--name and --value are required")
		}
		return v.SavePortfolioVariable(vault.SavePortfolioVariableRequest{
			ID:           *id,
			PortfolioID:  p.ID,
			Name:         *name,
			ValueDecimal: *val,
		})

	case "delete-var":
		fs := newFlagSet("portfolio delete-var")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		id := fs.String("id", "", "Variable ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("--id is required")
		}
		if err := v.DeletePortfolioVariable(p.ID, *id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": *id}, nil

	case "classes":
		fs := newFlagSet("portfolio classes")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		return v.ListPortfolioAssetClasses(p.ID)

	case "save-class":
		fs := newFlagSet("portfolio save-class")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		id := fs.String("id", "", "Existing class ID to update (optional)")
		name := fs.String("name", "", "Asset class name (required)")
		color := fs.String("color", "#18181B", "Hex color")
		kind := fs.String("kind", "variable", "variable | fixed")
		formula := fs.String("formula", "", "Target percentage formula (blank = auto-split remainder)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errUsage("--name is required")
		}
		return v.SavePortfolioAssetClass(vault.SavePortfolioAssetClassRequest{
			ID:            *id,
			PortfolioID:   p.ID,
			Name:          *name,
			Color:         *color,
			AssetKind:     *kind,
			TargetFormula: *formula,
		})

	case "delete-class":
		fs := newFlagSet("portfolio delete-class")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		id := fs.String("id", "", "Asset class ID or name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		cls, err := resolvePortfolioClass(v, p.ID, *id)
		if err != nil {
			return nil, err
		}
		if err := v.DeletePortfolioAssetClass(p.ID, cls.ID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": cls.ID}, nil

	case "earmark":
		if len(subArgs) > 0 && strings.EqualFold(subArgs[0], "save") {
			subArgs = subArgs[1:]
		}
		fs := newFlagSet("portfolio earmark")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		id := fs.String("id", "", "Existing earmark ID to update (optional)")
		classRef := fs.String("class", "", "Asset class ID or name (required)")
		assetCode := fs.String("asset", "", "Canonical asset code, e.g. VWRA, ETH, USD (required)")
		accountID := fs.String("account", "", "Optional account ID to scope earmark to a specific account (omit for asset-level pool)")
		mode := fs.String("mode", "percent", "Earmark mode: percent | fixed_units | fixed_value")
		amount := fs.String("amount", "", "Exact decimal amount (required)")
		currency := fs.String("currency", "", "Currency code for fixed_value mode (optional)")
		formula := fs.String("formula", "", "Within-class target % formula (blank = auto-split remainder)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		cls, err := resolvePortfolioClass(v, p.ID, *classRef)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(*assetCode) == "" || strings.TrimSpace(*amount) == "" {
			return nil, errUsage("--asset and --amount are required")
		}
		return v.SavePortfolioEarmark(vault.SavePortfolioEarmarkRequest{
			ID:                 *id,
			PortfolioID:        p.ID,
			AssetClassID:       cls.ID,
			AssetCode:          *assetCode,
			AccountID:          *accountID,
			Mode:               *mode,
			AmountDecimal:      *amount,
			CurrencyCode:       *currency,
			WithinClassFormula: *formula,
		})

	case "delete-earmark":
		fs := newFlagSet("portfolio delete-earmark")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		id := fs.String("id", "", "Earmark ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("--id is required")
		}
		if err := v.DeletePortfolioEarmark(p.ID, *id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": *id}, nil

	case "priorities":
		fs := newFlagSet("portfolio priorities")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		return v.ListPortfolioAccountPriorities(p.ID)

	case "set-priorities":
		fs := newFlagSet("portfolio set-priorities")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		classRef := fs.String("class", "", "Asset class ID or name (required)")
		assetCode := fs.String("asset", "", "Optional asset code override (omit for class-level default)")
		accountsCSV := fs.String("accounts", "", "Comma-separated ordered account IDs (highest priority first)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		cls, err := resolvePortfolioClass(v, p.ID, *classRef)
		if err != nil {
			return nil, err
		}
		var accIDs []string
		for _, part := range strings.Split(*accountsCSV, ",") {
			if s := strings.TrimSpace(part); s != "" {
				accIDs = append(accIDs, s)
			}
		}
		return v.SetPortfolioAccountPriorities(vault.SetPortfolioAccountPrioritiesRequest{
			PortfolioID:  p.ID,
			AssetClassID: cls.ID,
			AssetCode:    *assetCode,
			AccountIDs:   accIDs,
		})

	case "assets", "unmarked":
		fs := newFlagSet("portfolio assets")
		baseCur := fs.String("base-currency", "", "Valuation base currency (optional)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		return v.GetAggregatedAssets(*baseCur)

	case "evaluate", "rebalance", "show":
		fs := newFlagSet("portfolio evaluate")
		portRef := fs.String("portfolio", "", "Portfolio ID or name (required)")
		newCash := fs.String("new-cash", "", "Optional new cash decimal amount in portfolio base currency to deploy")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		p, err := resolvePortfolio(v, *portRef)
		if err != nil {
			return nil, err
		}
		return v.EvaluatePortfolio(p.ID, *newCash)

	default:
		return nil, errUsage("unknown portfolio subcommand %q (run 'huey-cli portfolio --help')", sub)
	}
}
