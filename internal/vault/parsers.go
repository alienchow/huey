package vault

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"huey/internal/parser"
)

// ImportParser represents a user-defined Starlark script stored in the encrypted vault.
type ImportParser struct {
	ID          string `json:"id"`
	BudgetID    string `json:"budgetId"`
	Name        string `json:"name"`
	Description string `json:"description"`
	AccountID   string `json:"accountId"`
	PositionID  string `json:"positionId,omitempty"`
	AccountName string `json:"accountName,omitempty"`
	FileTypes   string `json:"fileTypes"`
	Script      string `json:"script"`
	SortOrder   int    `json:"sortOrder"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// ParsedTransactionPreview represents one row returned by PreviewImportParser.
type ParsedTransactionPreview struct {
	RowIndex          int    `json:"rowIndex"`
	Date              string `json:"date"`
	Amount            int64  `json:"amount"`        // native account currency milliunits (1000 = 1.00)
	AmountMinor       int64  `json:"amountMinor"`   // exact native minor units
	DecimalPlaces     int    `json:"decimalPlaces"` // account currency decimal places
	CurrencyCode      string `json:"currencyCode"`
	PositionID        string `json:"positionId,omitempty"`
	AssetCode         string `json:"assetCode,omitempty"`
	AssetKind         string `json:"assetKind,omitempty"`
	QuantityScaled    int64  `json:"quantityScaled,omitempty"`
	UnitPriceMicros   int64  `json:"unitPriceMicros,omitempty"`
	Payee             string `json:"payee"`
	PayeeName         string `json:"payeeName"`
	Memo              string `json:"memo"`
	Category          string `json:"category"`
	CategoryID        string `json:"categoryId"`
	CategoryName      string `json:"categoryName"`
	Cleared           string `json:"cleared"`
	ExternalID        string `json:"externalId,omitempty"`
	TransferAccountID string `json:"transferAccountId,omitempty"`
	IsDuplicate       bool   `json:"isDuplicate"`
	MatchedTxID       string `json:"matchedTxId,omitempty"`
	MatchedPayee      string `json:"matchedPayee,omitempty"`
	Error             string `json:"error,omitempty"`
}

// ImportPreviewResult is the dry-run payload returned by PreviewImportParser.
type ImportPreviewResult struct {
	Transactions   []ParsedTransactionPreview `json:"transactions"`
	Errors         []string                   `json:"errors"`
	DuplicateCount int                        `json:"duplicateCount"`
	MatchCount     int                        `json:"matchCount"`
	ValidCount     int                        `json:"validCount"`
	CurrencyCode   string                     `json:"currencyCode"`
	ExtractedText  string                     `json:"extractedText,omitempty"`
}

// ImportExecuteResult summarizes an atomic Starlark import commit.
type ImportExecuteResult struct {
	ImportedCount int           `json:"importedCount"`
	SkippedCount  int           `json:"skippedCount"`
	MatchedCount  int           `json:"matchedCount"`
	Errors        []string      `json:"errors"`
	Transactions  []Transaction `json:"transactions"`
}

// ListImportParsers returns all Starlark import parsers for a budget.
func (v *Vault) ListImportParsers(budgetID string) ([]ImportParser, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}

	rows, err := v.db.Query(`
		SELECT p.id, p.budget_id, p.name, p.description, p.account_id, p.position_id, COALESCE(a.name, ''),
		       p.file_types, p.script, p.sort_order, p.created_at, p.updated_at
		FROM import_parsers p
		LEFT JOIN accounts a ON a.id = p.account_id AND a.budget_id = p.budget_id
		WHERE p.budget_id = ?
		ORDER BY p.sort_order ASC, lower(p.name) ASC, p.id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ImportParser, 0)
	for rows.Next() {
		var p ImportParser
		if err := rows.Scan(
			&p.ID, &p.BudgetID, &p.Name, &p.Description, &p.AccountID, &p.PositionID, &p.AccountName,
			&p.FileTypes, &p.Script, &p.SortOrder, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SaveImportParser validates and creates or updates a Starlark import parser.
func (v *Vault) SaveImportParser(budgetID, id, name, description, accountID, fileTypes, script string) (*ImportParser, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	accountID = strings.TrimSpace(accountID)
	fileTypes = strings.TrimSpace(fileTypes)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if name == "" {
		return nil, fmt.Errorf("parser name is required")
	}
	if fileTypes == "" {
		fileTypes = "csv,html,pdf"
	}
	if err := parser.ValidateScript(script); err != nil {
		return nil, err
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
	var accName, positionID string
	if posRef, ok := strings.CutPrefix(accountID, "pos:"); ok {
		positionID = strings.TrimSpace(posRef)
		if positionID == "" {
			return nil, fmt.Errorf("position not found")
		}
		if err := tx.QueryRow(`
			SELECT p.account_id, a.name
			FROM positions p JOIN accounts a ON a.id = p.account_id
			WHERE p.id = ? AND p.budget_id = ?
		`, positionID, budgetID).Scan(&accountID, &accName); err != nil {
			return nil, fmt.Errorf("position not found: %w", err)
		}
	} else if accountID != "" {
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&accName); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	createdAt := now
	var sortOrder int
	if id == "" {
		id = uuid.NewString()
		if err := tx.QueryRow(`SELECT COALESCE(MAX(sort_order), -1) + 1 FROM import_parsers WHERE budget_id = ?`, budgetID).Scan(&sortOrder); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`
			INSERT INTO import_parsers (id, budget_id, name, description, account_id, position_id, file_types, script, sort_order, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, budgetID, name, description, accountID, positionID, fileTypes, script, sortOrder, createdAt, now); err != nil {
			return nil, err
		}
	} else {
		if err := tx.QueryRow(`SELECT created_at, sort_order FROM import_parsers WHERE id = ? AND budget_id = ?`, id, budgetID).Scan(&createdAt, &sortOrder); err != nil {
			return nil, fmt.Errorf("import parser not found: %w", err)
		}
		if _, err := tx.Exec(`
			UPDATE import_parsers
			SET name = ?, description = ?, account_id = ?, position_id = ?, file_types = ?, script = ?, updated_at = ?
			WHERE id = ? AND budget_id = ?
		`, name, description, accountID, positionID, fileTypes, script, now, id, budgetID); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &ImportParser{
		ID:          id,
		BudgetID:    budgetID,
		Name:        name,
		Description: description,
		AccountID:   accountID,
		PositionID:  positionID,
		AccountName: accName,
		FileTypes:   fileTypes,
		Script:      script,
		SortOrder:   sortOrder,
		CreatedAt:   createdAt,
		UpdatedAt:   now,
	}, nil
}

// DeleteImportParser removes a saved Starlark import parser.
func (v *Vault) DeleteImportParser(budgetID, id string) error {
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
	res, err := v.db.Exec(`DELETE FROM import_parsers WHERE id = ? AND budget_id = ?`, id, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("import parser not found")
	}
	return nil
}

type existingMatchCandidate struct {
	id    string
	payee string
}

type dateAmtKey struct {
	date     string
	amtMinor int64
}

type payeeCatEntry struct {
	normPayee string
	catID     string
	catName   string
	date      string
}

type payeeCatHistory struct {
	exactByNorm map[string]payeeCatEntry
	unique      []payeeCatEntry
}

func (h *payeeCatHistory) lookup(normPayee string) (string, string, bool) {
	if h == nil || normPayee == "" {
		return "", "", false
	}
	if e, ok := h.exactByNorm[normPayee]; ok {
		return e.catID, e.catName, true
	}
	bestScore := 0.0
	var best payeeCatEntry
	for _, e := range h.unique {
		sc := payeeMatchScoreNormalized(normPayee, e.normPayee)
		if sc >= importMatchScoreThreshold && sc > bestScore {
			bestScore = sc
			best = e
		}
	}
	if best.catID != "" {
		return best.catID, best.catName, true
	}
	return "", "", false
}

type openAccountInfo struct {
	id       string
	name     string
	normName string
	onBudget bool
	currency string
}

type existingTransferLeg struct {
	id    string
	date  string
	payee string
}

type transferHistoryEntry struct {
	normMemo    string
	targetAccID string
}

type parserAssetInfo struct {
	id              string
	code            string
	kind            string
	quoteCurrency   string
	precision       int
	unitPriceMicros int64
}

type parserRunContext struct {
	script                    string
	accountID                 string
	accountName               string
	accountCurrency           string
	accountOnBudget           bool
	primaryPositionID         string
	baseCurrency              string
	catByID                   map[string]string
	catByLowerName            map[string]string // lower(name) or lower(master : name) -> catID
	existingExtIDs            map[string]bool
	existingFPCount           map[string]int
	existingByDateAmt         map[dateAmtKey][]existingMatchCandidate
	existingTransferLegsByAmt map[int64][]existingTransferLeg
	openAccounts              []openAccountInfo
	openAccountsByID          map[string]openAccountInfo
	openAccountsByLower       map[string]openAccountInfo
	acctTransferHistory       []transferHistoryEntry
	acctCatHistory            *payeeCatHistory
	budgetCatHistory          *payeeCatHistory
	assetsByUpperCode         map[string]parserAssetInfo
	accountPosByUpperCode     map[string]string // upper(asset.code) -> position_id in ctx.accountID
}

func dupFingerprint(date, assetCode string, qtyScaled int64, payee, memo string) string {
	a := strings.ToUpper(strings.TrimSpace(assetCode))
	p := strings.ToLower(strings.TrimSpace(payee))
	m := strings.ToLower(strings.TrimSpace(memo))
	key := p
	if key == "" {
		key = m
	}
	return fmt.Sprintf("%s|%s|%d|%s", date, a, qtyScaled, key)
}

func (v *Vault) loadParserRunContext(budgetID, parserID, scriptOverride, accountID string) (*parserRunContext, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	parserID = strings.TrimSpace(parserID)
	accountID = strings.TrimSpace(accountID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}

	var baseCur string
	if err := v.db.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCur); err != nil {
		return nil, fmt.Errorf("budget not found: %w", err)
	}
	if baseCur == "" {
		baseCur = "USD"
	}

	script := scriptOverride
	defaultAccID := ""
	defaultPosID := ""
	if parserID != "" {
		var savedScript, savedAccID, savedPosID string
		if err := v.db.QueryRow(`SELECT script, account_id, position_id FROM import_parsers WHERE id = ? AND budget_id = ?`, parserID, budgetID).Scan(&savedScript, &savedAccID, &savedPosID); err != nil {
			return nil, fmt.Errorf("import parser not found: %w", err)
		}
		if strings.TrimSpace(script) == "" {
			script = savedScript
		}
		defaultAccID = savedAccID
		defaultPosID = savedPosID
	}
	if strings.TrimSpace(script) == "" {
		return nil, fmt.Errorf("either parserId or scriptOverride is required")
	}
	explicitPosID := ""
	if posRef, ok := strings.CutPrefix(accountID, "pos:"); ok {
		explicitPosID = strings.TrimSpace(posRef)
		if explicitPosID == "" {
			return nil, fmt.Errorf("position not found")
		}
		var resolvedAccID string
		if err := v.db.QueryRow(`SELECT account_id FROM positions WHERE id = ? AND budget_id = ?`, explicitPosID, budgetID).Scan(&resolvedAccID); err != nil {
			return nil, fmt.Errorf("position not found: %w", err)
		}
		accountID = resolvedAccID
	} else if accountID == "" {
		accountID = defaultAccID
		explicitPosID = defaultPosID
	} else if defaultPosID != "" && accountID == defaultAccID {
		explicitPosID = defaultPosID
	}

	ctx := &parserRunContext{
		script:                    script,
		accountID:                 accountID,
		accountCurrency:           baseCur,
		accountOnBudget:           true,
		baseCurrency:              baseCur,
		catByID:                   make(map[string]string),
		catByLowerName:            make(map[string]string),
		existingExtIDs:            make(map[string]bool),
		existingFPCount:           make(map[string]int),
		existingByDateAmt:         make(map[dateAmtKey][]existingMatchCandidate),
		existingTransferLegsByAmt: make(map[int64][]existingTransferLeg),
		openAccountsByID:          make(map[string]openAccountInfo),
		openAccountsByLower:       make(map[string]openAccountInfo),
		assetsByUpperCode:         make(map[string]parserAssetInfo),
		accountPosByUpperCode:     make(map[string]string),
	}

	// Preload budget assets for multi-asset import routing.
	if astRows, astErr := v.db.Query(`
		SELECT id, code, kind, quote_currency, precision, unit_price_int, unit_price_scale
		FROM assets WHERE budget_id = ?
	`, budgetID); astErr == nil {
		defer astRows.Close()
		for astRows.Next() {
			var ai parserAssetInfo
			var pInt string
			var pScale int
			if astRows.Scan(&ai.id, &ai.code, &ai.kind, &ai.quoteCurrency, &ai.precision, &pInt, &pScale) == nil {
				ai.unitPriceMicros = MustDecimalFromDB(pInt, pScale).Int64AtScale(6)
				ctx.assetsByUpperCode[strings.ToUpper(strings.TrimSpace(ai.code))] = ai
			}
		}
		_ = astRows.Err()
		astRows.Close()
	}

	// Load open accounts in budget for transfer auto-detection.
	if aRows, aErr := v.db.Query(`
		SELECT a.id, a.name,
		       COALESCE((SELECT p.on_budget FROM positions p JOIN assets ast ON ast.id = p.asset_id WHERE p.account_id = a.id ORDER BY p.hidden ASC, CASE WHEN ast.kind='cash' THEN 0 ELSE 1 END, p.sortable_index ASC LIMIT 1), 1),
		       COALESCE((SELECT ast.quote_currency FROM positions p JOIN assets ast ON ast.id = p.asset_id WHERE p.account_id = a.id ORDER BY p.hidden ASC, CASE WHEN ast.kind='cash' THEN 0 ELSE 1 END, p.sortable_index ASC LIMIT 1), '')
		FROM accounts a
		WHERE a.budget_id = ? AND a.hidden = 0
		ORDER BY a.sortable_index ASC, a.name ASC
	`, budgetID); aErr == nil {
		defer aRows.Close()
		for aRows.Next() {
			var aid, aname, acur string
			var onBud int
			if aRows.Scan(&aid, &aname, &onBud, &acur) != nil {
				continue
			}
			if acur == "" {
				acur = baseCur
			}
			info := openAccountInfo{
				id:       aid,
				name:     aname,
				normName: normalizePayeeCore(aname),
				onBudget: onBud != 0,
				currency: acur,
			}
			ctx.openAccountsByID[aid] = info
			if aid != accountID {
				ctx.openAccounts = append(ctx.openAccounts, info)
				ctx.openAccountsByLower[strings.ToLower(strings.TrimSpace(aname))] = info
			}
		}
		_ = aRows.Err()
		aRows.Close()
	}

	if accountID != "" {
		if err := v.db.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&ctx.accountName); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
		if explicitPosID != "" {
			var aCode, aKind, qCur string
			var onBInt int
			if err := v.db.QueryRow(`
				SELECT ast.code, ast.kind, ast.quote_currency, p.on_budget
				FROM positions p JOIN assets ast ON ast.id = p.asset_id
				WHERE p.id = ? AND p.budget_id = ? AND p.account_id = ?
			`, explicitPosID, budgetID, accountID).Scan(&aCode, &aKind, &qCur, &onBInt); err == nil {
				ctx.primaryPositionID = explicitPosID
				ctx.accountOnBudget = onBInt != 0
				if aKind == AssetKindCash && aCode != "" {
					ctx.accountCurrency = aCode
				} else {
					ctx.accountCurrency = qCur
				}
			}
		}
		if ctx.primaryPositionID == "" {
			if pID, _, _, _, qCur, _, onBud, perr := resolveAccountPrimaryPositionTx(v.db, budgetID, accountID); perr == nil {
				ctx.primaryPositionID = pID
				ctx.accountOnBudget = onBud
				ctx.accountCurrency = qCur
			}
		}
		if ctx.accountCurrency == "" {
			ctx.accountCurrency = baseCur
		}
		if posRows, posErr := v.db.Query(`
			SELECT p.id, ast.code
			FROM positions p JOIN assets ast ON ast.id = p.asset_id
			WHERE p.budget_id = ? AND p.account_id = ?
		`, budgetID, accountID); posErr == nil {
			defer posRows.Close()
			for posRows.Next() {
				var pid, code string
				if posRows.Scan(&pid, &code) == nil {
					ctx.accountPosByUpperCode[strings.ToUpper(strings.TrimSpace(code))] = pid
				}
			}
			_ = posRows.Err()
			posRows.Close()
		}
	}

	// Load categories for optional name/ID resolution.
	cRows, err := v.db.Query(`
		SELECT c.id, c.name, COALESCE(mc.name, '')
		FROM categories c
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		WHERE c.budget_id = ?
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer cRows.Close()
	ambiguous := make(map[string]bool)
	for cRows.Next() {
		var cid, cname, mcname string
		if err := cRows.Scan(&cid, &cname, &mcname); err != nil {
			return nil, err
		}
		ctx.catByID[cid] = cname
		ln := strings.ToLower(strings.TrimSpace(cname))
		if _, exists := ctx.catByLowerName[ln]; exists {
			ambiguous[ln] = true
		} else {
			ctx.catByLowerName[ln] = cid
		}
		if mcname != "" {
			full := strings.ToLower(strings.TrimSpace(mcname) + " : " + strings.TrimSpace(cname))
			ctx.catByLowerName[full] = cid
		}
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}
	cRows.Close()
	for k := range ambiguous {
		delete(ctx.catByLowerName, k)
	}

	// Load existing transactions on target account for duplicate, transfer dedupe & fuzzy import match detection.
	if accountID != "" {
		tRows, err := v.db.Query(`
			SELECT t.id, t.position_id, t.date, t.amount_int, t.amount_scale, t.quantity_int, t.quantity_scale,
			       UPPER(COALESCE(ast.code, '')),
			       COALESCE(p.name, ''), t.memo, t.external_id, t.matched_tx_id, t.transfer_transaction_id
			FROM transactions t
			LEFT JOIN positions pos ON pos.id = t.position_id
			LEFT JOIN assets ast ON ast.id = pos.asset_id
			LEFT JOIN payees p ON p.id = t.payee_id
			WHERE t.budget_id = ? AND t.account_id = ?
			ORDER BY t.id ASC
		`, budgetID, accountID)
		if err != nil {
			return nil, err
		}
		defer tRows.Close()
		type rawCand struct {
			id, posID, dt, payee, extID, transferTxID string
			amtMinor                                  int64
		}
		var allRows []rawCand
		alreadyMatchedTargets := make(map[string]bool)
		for tRows.Next() {
			var id, posID, dt, amtInt, qtyInt, assetCode, payee, memo, extID, matchedTxID, transferTxID string
			var amtScale, qtyScale int
			if err := tRows.Scan(&id, &posID, &dt, &amtInt, &amtScale, &qtyInt, &qtyScale, &assetCode, &payee, &memo, &extID, &matchedTxID, &transferTxID); err != nil {
				tRows.Close()
				return nil, err
			}
			amtMinor := MustDecimalFromDB(amtInt, amtScale).Int64AtScale(amtScale)
			qtyScaled := MustDecimalFromDB(qtyInt, qtyScale).Int64AtScale(qtyScale)
			if extID != "" {
				ctx.existingExtIDs[extID] = true
			}
			if assetCode == "" {
				assetCode = strings.ToUpper(ctx.accountCurrency)
			}
			fp := dupFingerprint(dt, assetCode, qtyScaled, payee, memo)
			ctx.existingFPCount[fp]++
			if matchedTxID != "" {
				alreadyMatchedTargets[matchedTxID] = true
			} else {
				allRows = append(allRows, rawCand{id: id, posID: posID, dt: dt, payee: payee, extID: extID, transferTxID: transferTxID, amtMinor: amtMinor})
			}
		}
		if err := tRows.Err(); err != nil {
			tRows.Close()
			return nil, err
		}
		tRows.Close()
		for _, rc := range allRows {
			if alreadyMatchedTargets[rc.id] {
				continue
			}
			// Scope fuzzy & transfer dedupe matching to the account's primary position so secondary currencies/securities never collide.
			if ctx.primaryPositionID != "" && rc.posID != ctx.primaryPositionID {
				continue
			}
			k := dateAmtKey{date: rc.dt, amtMinor: rc.amtMinor}
			ctx.existingByDateAmt[k] = append(ctx.existingByDateAmt[k], existingMatchCandidate{id: rc.id, payee: rc.payee})
			// Unclaimed transfer legs without an external_id are eligible for ±2-day transfer dedupe matching.
			if rc.transferTxID != "" && rc.extID == "" {
				ctx.existingTransferLegsByAmt[rc.amtMinor] = append(ctx.existingTransferLegsByAmt[rc.amtMinor], existingTransferLeg{
					id:    rc.id,
					date:  rc.dt,
					payee: rc.payee,
				})
			}
		}
		ctx.acctTransferHistory = loadTransferHistoryDB(v.db, budgetID, accountID, ctx.openAccountsByID)
		ctx.acctCatHistory = loadPayeeCatHistoryDB(v.db, budgetID, accountID)
	}
	ctx.budgetCatHistory = loadPayeeCatHistoryDB(v.db, budgetID, "")

	return ctx, nil
}

func loadPayeeCatHistoryDB(q sqlQuerier, budgetID, accountID string) *payeeCatHistory {
	hist := &payeeCatHistory{
		exactByNorm: make(map[string]payeeCatEntry),
	}
	var (
		rows *sql.Rows
		err  error
	)
	if accountID != "" {
		rows, err = q.Query(`
			SELECT COALESCE(p.name, ''), t.category_id, COALESCE(c.name, ''), t.date
			FROM transactions t
			JOIN positions pos ON pos.id = t.position_id
			JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			WHERE t.budget_id = ? AND t.account_id = ? AND pos.on_budget = 1
			  AND t.category_id != '' AND t.category_id != ?
			  AND (t.category_id IN (?, ?) OR COALESCE(c.hidden, 0) = 0)
			  AND t.transfer_account_id = '' AND t.transfer_transaction_id = ''
			  AND p.target_account_id = ''
			ORDER BY t.date DESC, t.id DESC
			LIMIT 1000
		`, budgetID, accountID, CatSplit, CatImmediateIncome, CatDeferredIncome)
	} else {
		rows, err = q.Query(`
			SELECT COALESCE(p.name, ''), t.category_id, COALESCE(c.name, ''), t.date
			FROM transactions t
			JOIN positions pos ON pos.id = t.position_id
			JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			WHERE t.budget_id = ? AND pos.on_budget = 1
			  AND t.category_id != '' AND t.category_id != ?
			  AND (t.category_id IN (?, ?) OR COALESCE(c.hidden, 0) = 0)
			  AND t.transfer_account_id = '' AND t.transfer_transaction_id = ''
			  AND p.target_account_id = ''
			ORDER BY t.date DESC, t.id DESC
			LIMIT 1000
		`, budgetID, CatSplit, CatImmediateIncome, CatDeferredIncome)
	}
	if err != nil {
		return hist
	}
	defer rows.Close()
	for rows.Next() {
		var rawPayee, cid, cname, dt string
		if err := rows.Scan(&rawPayee, &cid, &cname, &dt); err != nil {
			continue
		}
		if isReservedTransferPayeeName(rawPayee) {
			continue
		}
		if cname == "" {
			switch cid {
			case CatImmediateIncome:
				cname = "Income: Available This Month"
			case CatDeferredIncome:
				cname = "Income: Available Next Month"
			default:
				continue
			}
		}
		norm := normalizePayeeCore(rawPayee)
		if norm == "" {
			continue
		}
		if _, seen := hist.exactByNorm[norm]; seen {
			continue
		}
		entry := payeeCatEntry{normPayee: norm, catID: cid, catName: cname, date: dt}
		hist.exactByNorm[norm] = entry
		hist.unique = append(hist.unique, entry)
	}
	_ = rows.Err()
	return hist
}

func inferCategoryByPayee(ctx *parserRunContext, rawPayee string) (string, string) {
	if ctx == nil || strings.TrimSpace(rawPayee) == "" || isReservedTransferPayeeName(rawPayee) {
		return "", ""
	}
	norm := normalizePayeeCore(rawPayee)
	if norm == "" {
		return "", ""
	}
	if cid, cname, ok := ctx.acctCatHistory.lookup(norm); ok {
		return cid, cname
	}
	if cid, cname, ok := ctx.budgetCatHistory.lookup(norm); ok {
		return cid, cname
	}
	return "", ""
}

func loadTransferHistoryDB(q sqlQuerier, budgetID, accountID string, openByID map[string]openAccountInfo) []transferHistoryEntry {
	rows, err := q.Query(`
		SELECT t.transfer_account_id, t.memo
		FROM transactions t
		WHERE t.budget_id = ? AND t.account_id = ?
		  AND t.transfer_account_id != '' AND t.memo != ''
		ORDER BY t.date DESC, t.id DESC
		LIMIT 500
	`, budgetID, accountID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var out []transferHistoryEntry
	for rows.Next() {
		var tgtID, memo string
		if rows.Scan(&tgtID, &memo) != nil {
			continue
		}
		if tgtID == accountID {
			continue
		}
		if _, ok := openByID[tgtID]; !ok {
			continue
		}
		nm := normalizePayeeCore(memo)
		if len(nm) < 4 || seen[nm] {
			continue
		}
		seen[nm] = true
		out = append(out, transferHistoryEntry{normMemo: nm, targetAccID: tgtID})
	}
	_ = rows.Err()
	return out
}

func hasTransferContextKeyword(s string) bool {
	lower := strings.ToLower(s)
	for _, kw := range []string{
		"transfer", "bill payment", "card payment", "credit card",
		"ibk-", "fast transfer", "fast payment", "fast cr", "fast dr", "inward fast", "outward fast",
		"paynow", "giro", "top up", "topup", "repayment", "payment to",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func dateDiffDays(a, b string) (int, bool) {
	ta, ea := time.Parse("2006-01-02", a)
	tb, eb := time.Parse("2006-01-02", b)
	if ea != nil || eb != nil {
		return 0, false
	}
	d := int(ta.Sub(tb).Hours() / 24)
	if d < 0 {
		d = -d
	}
	return d, true
}

func inferTransferTarget(ctx *parserRunContext, rawPayee, rawMemo string) *openAccountInfo {
	if ctx == nil || len(ctx.openAccounts) == 0 {
		return nil
	}
	trimmedPayee := strings.TrimSpace(rawPayee)
	// 1. Explicit "Transfer : <AccountName>" prefix.
	if isReservedTransferPayeeName(trimmedPayee) {
		if idx := strings.Index(trimmedPayee, ":"); idx >= 0 {
			targetName := strings.TrimSpace(trimmedPayee[idx+1:])
			if acc, ok := ctx.openAccountsByLower[strings.ToLower(targetName)]; ok {
				cp := acc
				return &cp
			}
			normTarget := normalizePayeeCore(targetName)
			if normTarget != "" {
				bestScore := 0.0
				var best *openAccountInfo
				for i := range ctx.openAccounts {
					sc := payeeMatchScoreNormalized(normTarget, ctx.openAccounts[i].normName)
					if sc >= 0.75 && sc > bestScore {
						bestScore = sc
						cp := ctx.openAccounts[i]
						best = &cp
					}
				}
				if best != nil {
					return best
				}
			}
		}
		return nil
	}

	normPayee := normalizePayeeCore(trimmedPayee)
	normMemo := normalizePayeeCore(rawMemo)

	// 2. Recent transfer memo history on the same account.
	if len(ctx.acctTransferHistory) > 0 && (normPayee != "" || normMemo != "") {
		bestScore := 0.0
		var bestTargetID string
		for _, h := range ctx.acctTransferHistory {
			if normPayee != "" {
				if sc := payeeMatchScoreNormalized(normPayee, h.normMemo); sc >= 0.70 && sc > bestScore {
					bestScore = sc
					bestTargetID = h.targetAccID
				}
			}
			if normMemo != "" {
				if sc := payeeMatchScoreNormalized(normMemo, h.normMemo); sc >= 0.70 && sc > bestScore {
					bestScore = sc
					bestTargetID = h.targetAccID
				}
			}
		}
		if bestTargetID != "" {
			if acc, ok := ctx.openAccountsByID[bestTargetID]; ok && acc.id != ctx.accountID {
				cp := acc
				return &cp
			}
		}
	}

	// 3. Transfer/payment context keyword + open account name fuzzy match.
	combined := strings.TrimSpace(trimmedPayee + " " + rawMemo)
	if hasTransferContextKeyword(combined) {
		normCombined := normalizePayeeCore(combined)
		if normCombined != "" {
			bestScore := 0.0
			var best *openAccountInfo
			for i := range ctx.openAccounts {
				acc := ctx.openAccounts[i]
				if len(acc.normName) < 3 {
					continue
				}
				sc := payeeMatchScoreNormalized(acc.normName, normCombined)
				if sc >= 0.80 && sc > bestScore {
					bestScore = sc
					cp := acc
					best = &cp
				}
			}
			if best != nil {
				return best
			}
		}
	}

	return nil
}

func resolveParsedCategory(ctx *parserRunContext, raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	switch {
	case trimmed == CatImmediateIncome || strings.EqualFold(trimmed, "immediate income") || strings.EqualFold(trimmed, "income: available this month"):
		return CatImmediateIncome, "Income: Available This Month"
	case trimmed == CatDeferredIncome || strings.EqualFold(trimmed, "deferred income") || strings.EqualFold(trimmed, "income: available next month"):
		return CatDeferredIncome, "Income: Available Next Month"
	}
	if name, ok := ctx.catByID[trimmed]; ok {
		return trimmed, name
	}
	if cid, ok := ctx.catByLowerName[strings.ToLower(trimmed)]; ok {
		return cid, ctx.catByID[cid]
	}
	return "", trimmed
}

func (v *Vault) evaluateImportParser(budgetID, parserID, scriptOverride, accountID, filename, contentBase64 string) (*ImportPreviewResult, *parserRunContext, error) {
	ctx, err := v.loadParserRunContext(budgetID, parserID, scriptOverride, accountID)
	if err != nil {
		return nil, nil, err
	}
	rawBytes, err := parser.DecodeContentBase64(contentBase64)
	if err != nil {
		return nil, nil, err
	}

	// Execute Starlark script completely outside DB locks!
	runRes, err := parser.RunStarlarkParser(ctx.script, rawBytes, parser.ParseMeta{
		Filename:        filename,
		AccountName:     ctx.accountName,
		AccountCurrency: ctx.accountCurrency,
	}, parser.RunOptions{})
	if err != nil {
		//nolint:nilerr // structured preview result carries parser error
		return &ImportPreviewResult{
			Transactions: make([]ParsedTransactionPreview, 0),
			Errors:       []string{err.Error()},
			CurrencyCode: ctx.accountCurrency,
		}, ctx, nil
	}

	dp := CurrencyDecimalPlaces(ctx.accountCurrency)
	scale := math.Pow10(dp)
	seenExtID := make(map[string]bool)
	consumedFP := make(map[string]int)
	claimedMatchIDs := make(map[string]bool)

	preview := &ImportPreviewResult{
		Transactions:  make([]ParsedTransactionPreview, 0, len(runRes.Rows)),
		Errors:        append([]string(nil), runRes.Errors...),
		CurrencyCode:  ctx.accountCurrency,
		ExtractedText: runRes.ExtractedText,
	}

	for _, r := range runRes.Rows {
		rowAssetCode := strings.ToUpper(strings.TrimSpace(r.AssetCode))
		rowDP := dp
		rowCurrency := ctx.accountCurrency
		rowAssetKind := AssetKindCash
		rowPosID := ctx.primaryPositionID
		var amtMinor, amtMilli, qtyScaled, unitPriceMicros int64
		unitPriceMicros = 1_000_000
		isMultiAssetRow := rowAssetCode != "" || r.Units != nil

		if !isMultiAssetRow {
			amtMinor = int64(math.Round(r.Amount * scale))
			amtMilli = MinorToMilli(amtMinor, dp)
			qtyScaled = amtMinor
		} else {
			if rowAssetCode == "" {
				rowAssetCode = ctx.accountCurrency
			}
			existingAsset, hasExistingAsset := ctx.assetsByUpperCode[rowAssetCode]
			if existingPosID, ok := ctx.accountPosByUpperCode[rowAssetCode]; ok {
				rowPosID = existingPosID
			} else {
				rowPosID = ""
			}
			isSecurity := r.Units != nil
			if !isSecurity && hasExistingAsset {
				isSecurity = existingAsset.kind == AssetKindSecurity
			} else if !isSecurity && !hasExistingAsset {
				// 3-letter ISO currency code without units -> cash; otherwise security (e.g. VWRA, IWDA).
				_, isoErr := NormalizeCurrencyCode(rowAssetCode)
				isSecurity = isoErr != nil
			}
			if isSecurity {
				rowAssetKind = AssetKindSecurity
				rowDP = 6
				if hasExistingAsset && existingAsset.precision >= 0 {
					rowDP = existingAsset.precision
				}
				rowScale := assetScaleFactor(rowDP)
				unitsVal := r.Amount
				if r.Units != nil {
					unitsVal = *r.Units
				}
				qtyScaled = int64(math.Round(unitsVal * rowScale))
				if r.UnitPrice != nil {
					unitPriceMicros = int64(math.Round(*r.UnitPrice * 1e6))
				} else if hasExistingAsset && existingAsset.unitPriceMicros > 0 {
					unitPriceMicros = existingAsset.unitPriceMicros
				} else if r.Units != nil && *r.Units != 0 && r.Amount != 0 {
					unitPriceMicros = int64(math.Round(math.Abs(r.Amount / *r.Units) * 1e6))
				} else {
					unitPriceMicros = 0
				}
				if hasExistingAsset && existingAsset.quoteCurrency != "" {
					rowCurrency = existingAsset.quoteCurrency
				}
				amtMinor = 0
				amtMilli = 0
			} else {
				rowAssetKind = AssetKindCash
				rowCurrency = rowAssetCode
				rowDP = CurrencyDecimalPlaces(rowAssetCode)
				rowScale := math.Pow10(rowDP)
				amtMinor = int64(math.Round(r.Amount * rowScale))
				amtMilli = MinorToMilli(amtMinor, rowDP)
				qtyScaled = amtMinor
				unitPriceMicros = 1_000_000
			}
		}

		catID, catName := resolveParsedCategory(ctx, r.Category)
		if r.Error == "" && catID == "" && strings.TrimSpace(r.Category) == "" && ctx.accountOnBudget && rowAssetKind == AssetKindCash {
			catID, catName = inferCategoryByPayee(ctx, r.Payee)
		}

		isDup := false
		matchedTxID := ""
		matchedPayee := ""
		transferAccID := ""
		effectivePayee := r.Payee
		if r.Error == "" && ctx.accountID != "" {
			if r.ExternalID != "" {
				if ctx.existingExtIDs[r.ExternalID] || seenExtID[r.ExternalID] {
					isDup = true
				} else {
					seenExtID[r.ExternalID] = true
				}
			} else {
				fpAsset := rowAssetCode
				if fpAsset == "" {
					fpAsset = ctx.accountCurrency
				}
				fp := dupFingerprint(r.Date, fpAsset, qtyScaled, r.Payee, r.Memo)
				if consumedFP[fp] < ctx.existingFPCount[fp] {
					isDup = true
					consumedFP[fp]++
				}
			}

			if !isDup && rowAssetKind == AssetKindCash && (!isMultiAssetRow || strings.EqualFold(rowCurrency, ctx.accountCurrency)) {
				// Step 1: Dedupe against an existing counter-transfer leg in this account (±2 days, exact amount_minor, no external_id yet).
				if legs := ctx.existingTransferLegsByAmt[amtMinor]; len(legs) > 0 {
					bestDelta := 999
					var bestLeg existingTransferLeg
					for _, leg := range legs {
						if claimedMatchIDs[leg.id] {
							continue
						}
						if delta, ok := dateDiffDays(r.Date, leg.date); ok && delta <= 2 && delta < bestDelta {
							bestDelta = delta
							bestLeg = leg
						}
					}
					if bestLeg.id != "" {
						matchedTxID = bestLeg.id
						matchedPayee = bestLeg.payee
						claimedMatchIDs[bestLeg.id] = true
					}
				}

				// Step 2: Fuzzy import match on exact (date, amount_minor) + similar payee.
				if matchedTxID == "" {
					cands := ctx.existingByDateAmt[dateAmtKey{date: r.Date, amtMinor: amtMinor}]
					bestScore := 0.0
					var bestCand existingMatchCandidate
					for _, c := range cands {
						if claimedMatchIDs[c.id] {
							continue
						}
						if sc := payeeMatchScore(c.payee, r.Payee); sc >= importMatchScoreThreshold && sc > bestScore {
							bestScore = sc
							bestCand = c
						}
					}
					if bestCand.id != "" {
						matchedTxID = bestCand.id
						matchedPayee = bestCand.payee
						claimedMatchIDs[bestCand.id] = true
					}
				}

				// Step 3: Auto-create transfer only when NOT already matched to an existing transfer/transaction.
				if matchedTxID == "" {
					if targetAcc := inferTransferTarget(ctx, r.Payee, r.Memo); targetAcc != nil {
						transferAccID = targetAcc.id
						effectivePayee = "Transfer : " + targetAcc.name
						// Same-scope transfers (On<->On or Off<->Off) never take a budget category;
						// cross-scope transfers (On<->Off) preserve an explicit category for the on-budget leg.
						if ctx.accountOnBudget == targetAcc.onBudget {
							catID = ""
							catName = ""
						}
					}
				}
			}
		}

		item := ParsedTransactionPreview{
			RowIndex:          r.RowIndex,
			Date:              r.Date,
			Amount:            amtMilli,
			AmountMinor:       amtMinor,
			DecimalPlaces:     rowDP,
			CurrencyCode:      rowCurrency,
			PositionID:        rowPosID,
			AssetCode:         rowAssetCode,
			AssetKind:         rowAssetKind,
			QuantityScaled:    qtyScaled,
			UnitPriceMicros:   unitPriceMicros,
			Payee:             effectivePayee,
			PayeeName:         effectivePayee,
			Memo:              r.Memo,
			Category:          catName,
			CategoryID:        catID,
			CategoryName:      catName,
			Cleared:           r.Cleared,
			ExternalID:        r.ExternalID,
			TransferAccountID: transferAccID,
			IsDuplicate:       isDup,
			MatchedTxID:       matchedTxID,
			MatchedPayee:      matchedPayee,
			Error:             r.Error,
		}
		if r.Error == "" {
			preview.ValidCount++
			if isDup {
				preview.DuplicateCount++
			}
			if matchedTxID != "" {
				preview.MatchCount++
			}
		}
		preview.Transactions = append(preview.Transactions, item)
	}

	return preview, ctx, nil
}

// PreviewImportParser executes a Starlark parser dry-run (zero DB writes) and returns parsed rows, errors, and duplicate counts.
func (v *Vault) PreviewImportParser(budgetID, parserID, scriptOverride, accountID, filename, contentBase64 string) (*ImportPreviewResult, error) {
	preview, _, err := v.evaluateImportParser(budgetID, parserID, scriptOverride, accountID, filename, contentBase64)
	if err != nil {
		return nil, err
	}
	return preview, nil
}

// ExecuteImportParser runs a saved Starlark parser and commits valid transactions atomically with exact minor units and frozen FX.
func (v *Vault) ExecuteImportParser(budgetID, parserID, accountID, filename, contentBase64 string, skipDuplicates bool) (*ImportExecuteResult, error) {
	return v.ExecuteImportParserRows(budgetID, parserID, "", accountID, filename, contentBase64, skipDuplicates, nil)
}

// ExecuteImportParserWithScript runs either a saved parser or scriptOverride and commits valid transactions atomically.
func (v *Vault) ExecuteImportParserWithScript(budgetID, parserID, scriptOverride, accountID, filename, contentBase64 string, skipDuplicates bool) (*ImportExecuteResult, error) {
	return v.ExecuteImportParserRows(budgetID, parserID, scriptOverride, accountID, filename, contentBase64, skipDuplicates, nil)
}

// ExecuteImportParserRows runs a Starlark parser and commits either all valid rows (when selectedRowIndexes is empty)
// or only the parsed rows whose RowIndex appears in selectedRowIndexes, atomically in one SQLite transaction.
func (v *Vault) ExecuteImportParserRows(budgetID, parserID, scriptOverride, accountID, filename, contentBase64 string, skipDuplicates bool, selectedRowIndexes []int) (*ImportExecuteResult, error) {
	preview, ctx, err := v.evaluateImportParser(budgetID, parserID, scriptOverride, accountID, filename, contentBase64)
	if err != nil {
		return nil, err
	}
	if ctx.accountID == "" {
		return nil, fmt.Errorf("target accountId is required to import transactions")
	}
	if len(preview.Transactions) == 0 && len(preview.Errors) > 0 {
		return nil, fmt.Errorf("parser failed: %s", preview.Errors[0])
	}

	var selectedSet map[int]bool
	if len(selectedRowIndexes) > 0 {
		selectedSet = make(map[int]bool, len(selectedRowIndexes))
		for _, idx := range selectedRowIndexes {
			selectedSet[idx] = true
		}
	}

	commitImported := func() (*ImportExecuteResult, error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.db == nil {
			return nil, ErrVaultLocked
		}

		tx, err := v.db.Begin()
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()

		var accName, accCur, baseCur string
		if err := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, ctx.accountID, budgetID).Scan(&accName); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
		var srcPosID, srcAssetID, srcAssetCode, srcAssetKind, qCur string
		var srcAssetPrec int
		var accOnBudget bool
		var perr error
		if ctx.primaryPositionID != "" {
			var onBInt int
			perr = tx.QueryRow(`
				SELECT p.id, a.id, a.code, a.kind, a.quote_currency, a.precision, p.on_budget
				FROM positions p JOIN assets a ON a.id = p.asset_id
				WHERE p.id = ? AND p.budget_id = ? AND p.account_id = ?
			`, ctx.primaryPositionID, budgetID, ctx.accountID).Scan(&srcPosID, &srcAssetID, &srcAssetCode, &srcAssetKind, &qCur, &srcAssetPrec, &onBInt)
			accOnBudget = onBInt != 0
		}
		if srcPosID == "" {
			srcPosID, srcAssetID, srcAssetCode, srcAssetKind, qCur, srcAssetPrec, accOnBudget, perr = resolveAccountPrimaryPositionTx(tx, budgetID, ctx.accountID)
		}
		if perr != nil {
			return nil, fmt.Errorf("account position not found: %w", perr)
		}
		if srcAssetKind == AssetKindCash && srcAssetCode != "" {
			accCur = srcAssetCode
		} else {
			accCur = qCur
		}
		_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCur)
		if baseCur == "" {
			baseCur = "USD"
		}
		if accCur == "" {
			accCur = baseCur
		}
		baseDP := CurrencyDecimalPlaces(baseCur)
		fxToBase := LookupRateToBaseTx(tx, accCur, baseCur)

		stmt, err := tx.Prepare(`
			INSERT INTO transactions (
				id, budget_id, account_id, position_id, date, amount_int, amount_scale,
				quantity_int, quantity_scale, unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return nil, err
		}
		defer stmt.Close()

		type resolvedImportPos struct {
			posID     string
			assetID   string
			code      string
			kind      string
			quoteCur  string
			precision int
			onBudget  bool
		}
		posCache := map[string]resolvedImportPos{
			strings.ToUpper(srcAssetCode): {
				posID: srcPosID, assetID: srcAssetID, code: srcAssetCode,
				kind: srcAssetKind, quoteCur: accCur, precision: srcAssetPrec, onBudget: accOnBudget,
			},
		}
		createdAnyPos := false
		ensureImportPosition := func(row ParsedTransactionPreview) (resolvedImportPos, error) {
			code := strings.ToUpper(strings.TrimSpace(row.AssetCode))
			if code == "" {
				return posCache[strings.ToUpper(srcAssetCode)], nil
			}
			if cached, ok := posCache[code]; ok {
				return cached, nil
			}
			// Look up or create asset in budget.
			var astID, astKind, astQuote string
			var astPrec int
			err := tx.QueryRow(`
				SELECT id, kind, quote_currency, precision
				FROM assets WHERE budget_id = ? AND upper(code) = ? LIMIT 1
			`, budgetID, code).Scan(&astID, &astKind, &astQuote, &astPrec)
			if err != nil {
				astID = uuid.NewString()
				astKind = row.AssetKind
				if astKind != AssetKindCash && astKind != AssetKindSecurity {
					astKind = AssetKindCash
				}
				now := time.Now().UTC().Format(time.RFC3339)
				if astKind == AssetKindCash {
					astQuote = code
					astPrec = CurrencyDecimalPlaces(code)
					cashClassID := findCashClassID(tx, budgetID)
					if _, ierr := tx.Exec(`
						INSERT INTO assets (
							id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
							ticker, valuation_mode, unit_price_int, unit_price_scale, price_plugin_id, price_params_json,
							price_updated_at, price_error, notes
						) VALUES (?, ?, ?, ?, 'cash', ?, ?, ?, '', 'manual', '1000000', 6, '', '', ?, '', '')
					`, astID, budgetID, code, code, astQuote, astPrec, cashClassID, now); ierr != nil {
						return resolvedImportPos{}, ierr
					}
					_ = EnsureFXRateTx(tx, code, baseCur)
				} else {
					astQuote = row.CurrencyCode
					if astQuote == "" {
						astQuote = accCur
					}
					astPrec = row.DecimalPlaces
					if astPrec <= 0 {
						astPrec = 6
					}
					if _, ierr := tx.Exec(`
						INSERT INTO assets (
							id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
							ticker, valuation_mode, unit_price_int, unit_price_scale, price_plugin_id, price_params_json,
							price_updated_at, price_error, notes
						) VALUES (?, ?, ?, ?, 'security', ?, ?, '', ?, 'manual', ?, 6, '', '', ?, '', '')
					`, astID, budgetID, code, code, astQuote, astPrec, code, DecimalFromInt64(row.UnitPriceMicros, 6).IntString(), now); ierr != nil {
						return resolvedImportPos{}, ierr
					}
				}
			}
			// Look up or create position in ctx.accountID for astID.
			var pID string
			var posOnBInt int
			if perr := tx.QueryRow(`SELECT id, on_budget FROM positions WHERE budget_id = ? AND account_id = ? AND asset_id = ? LIMIT 1`, budgetID, ctx.accountID, astID).Scan(&pID, &posOnBInt); perr != nil {
				pID = uuid.NewString()
				var sortIdx int64
				_ = tx.QueryRow(`SELECT COALESCE(MAX(sortable_index), -1) + 1 FROM positions WHERE account_id = ?`, ctx.accountID).Scan(&sortIdx)
				posOnBInt = 0
				if astKind == AssetKindCash && accOnBudget {
					posOnBInt = 1
				}
				if _, ierr := tx.Exec(`
					INSERT INTO positions (
						id, budget_id, account_id, asset_id, on_budget,
						hidden, sortable_index, note
					) VALUES (?, ?, ?, ?, ?, 0, ?, '')
				`, pID, budgetID, ctx.accountID, astID, posOnBInt, sortIdx); ierr != nil {
					return resolvedImportPos{}, ierr
				}
				createdAnyPos = true
			}
			resPos := resolvedImportPos{
				posID: pID, assetID: astID, code: code, kind: astKind, quoteCur: astQuote, precision: astPrec, onBudget: posOnBInt != 0,
			}
			posCache[code] = resPos
			return resPos, nil
		}

		res := &ImportExecuteResult{
			Errors:       append([]string(nil), preview.Errors...),
			Transactions: make([]Transaction, 0, len(preview.Transactions)),
		}

		for _, row := range preview.Transactions {
			if selectedSet != nil && !selectedSet[row.RowIndex] {
				res.SkippedCount++
				continue
			}
			if row.Error != "" {
				res.SkippedCount++
				continue
			}
			if skipDuplicates && row.IsDuplicate {
				res.SkippedCount++
				continue
			}
			matchedTxID := row.MatchedTxID
			if matchedTxID != "" {
				var exists int
				if qerr := tx.QueryRow(`SELECT 1 FROM transactions WHERE id = ? AND budget_id = ? AND account_id = ?`, matchedTxID, budgetID, ctx.accountID).Scan(&exists); qerr != nil {
					matchedTxID = ""
				}
			}

			rowPos, rperr := ensureImportPosition(row)
			if rperr != nil {
				return nil, rperr
			}
			rowQuoteCur := rowPos.quoteCur
			if rowQuoteCur == "" {
				rowQuoteCur = baseCur
			}
			rowQuoteDP := CurrencyDecimalPlaces(rowQuoteCur)
			rowFXToBase := fxToBase
			if !strings.EqualFold(rowQuoteCur, accCur) {
				rowFXToBase = LookupRateToBaseTx(tx, rowQuoteCur, baseCur)
			}

			var amtMinor, amtMilli, qtyScaled, unitPriceMicros, baseMinor int64
			var txDP int
			if rowPos.kind == AssetKindSecurity {
				qtyScaled = row.QuantityScaled
				unitPriceMicros = row.UnitPriceMicros
				txDP = rowPos.precision
				amtMinor = 0
				amtMilli = 0
				qMinor := positionMarketValueQuoteMinor(AssetKindSecurity, qtyScaled, rowPos.precision, unitPriceMicros, rowQuoteDP)
				baseMinor = ConvertMinorWithRate(qMinor, rowQuoteDP, rowFXToBase, baseDP)
			} else {
				txDP = rowQuoteDP
				amtMinor = row.AmountMinor
				amtMilli = MinorToMilli(amtMinor, txDP)
				qtyScaled = amtMinor
				unitPriceMicros = 1_000_000
				baseMinor = ConvertMinorWithRate(amtMinor, txDP, rowFXToBase, baseDP)
			}

			// Auto-create linked 2-leg transfer when TransferAccountID is set and not matched to an existing row.
			if row.TransferAccountID != "" && matchedTxID == "" && rowPos.kind == AssetKindCash {
				var tgtName string
				if terr := tx.QueryRow(`SELECT name FROM accounts WHERE id = ? AND budget_id = ?`, row.TransferAccountID, budgetID).Scan(&tgtName); terr == nil {
					tgtPosID, _, _, _, tgtCur, _, tgtOnBudget, tperr := resolveAccountPrimaryPositionTx(tx, budgetID, row.TransferAccountID)
					if tperr != nil {
						continue
					}
					if tgtCur == "" {
						tgtCur = baseCur
					}
					tgtDP := CurrencyDecimalPlaces(tgtCur)
					tgtFXToBase := LookupRateToBaseTx(tx, tgtCur, baseCur)

					var srcCatID, counterCatID string
					switch {
					case rowPos.onBudget && tgtOnBudget:
						srcCatID = ""
						counterCatID = ""
					case !rowPos.onBudget && !tgtOnBudget:
						srcCatID = ""
						counterCatID = ""
					case !rowPos.onBudget && tgtOnBudget:
						srcCatID = ""
						counterCatID = row.CategoryID
					default:
						srcCatID = row.CategoryID
						counterCatID = ""
					}

					counterAmtMilli, exchRate, counterExchRate, fxErr := resolveTransferFX(tx, baseCur, rowQuoteCur, tgtCur, amtMilli, 0, 0)
					if fxErr != nil {
						return nil, fxErr
					}
					counterMinor := MilliToMinor(counterAmtMilli, tgtDP)
					counterBaseMinor := ConvertMinorWithRate(counterMinor, tgtDP, tgtFXToBase, baseDP)

					srcPayeeName := smartTransferPayeeNameTx(tx, budgetID, row.TransferAccountID, tgtName, tgtCur)
					counterPayeeName := smartTransferPayeeNameTx(tx, budgetID, ctx.accountID, accName, rowPos.code)
					srcPayeeID, err := ensurePositionTransferPayeeTx(tx, budgetID, row.TransferAccountID, tgtPosID, srcPayeeName)
					if err != nil {
						return nil, err
					}
					counterPayeeID, err := ensurePositionTransferPayeeTx(tx, budgetID, ctx.accountID, rowPos.posID, counterPayeeName)
					if err != nil {
						return nil, err
					}
					txID := uuid.NewString()
					counterID := uuid.NewString()
					exInt, exScale := rateToDB(exchRate)
					rFXInt, rFXScale := rateToDB(rowFXToBase)
					if _, err := stmt.Exec(
						txID, budgetID, ctx.accountID, rowPos.posID, row.Date,
						DecimalFromInt64(amtMinor, txDP).IntString(), txDP,
						DecimalFromInt64(qtyScaled, rowPos.precision).IntString(), rowPos.precision,
						DecimalFromInt64(unitPriceMicros, 6).IntString(), 6,
						DecimalFromInt64(baseMinor, baseDP).IntString(), baseDP,
						srcPayeeID, srcCatID, row.Memo, row.Cleared, row.TransferAccountID, tgtPosID, counterID, exInt, exScale, rFXInt, rFXScale, row.ExternalID, "",
					); err != nil {
						return nil, err
					}
					// Counter-leg is inserted with empty external_id and Uncleared so importing the counter account's statement dedupes against it cleanly.
					cExInt, cExScale := rateToDB(counterExchRate)
					tFXInt, tFXScale := rateToDB(tgtFXToBase)
					if _, err := stmt.Exec(
						counterID, budgetID, row.TransferAccountID, tgtPosID, row.Date,
						DecimalFromInt64(counterMinor, tgtDP).IntString(), tgtDP,
						DecimalFromInt64(counterMinor, tgtDP).IntString(), tgtDP,
						"1000000", 6,
						DecimalFromInt64(counterBaseMinor, baseDP).IntString(), baseDP,
						counterPayeeID, counterCatID, row.Memo, "Uncleared", ctx.accountID, rowPos.posID, txID, cExInt, cExScale, tFXInt, tFXScale, "", "",
					); err != nil {
						return nil, err
					}
					res.ImportedCount++
					res.Transactions = append(res.Transactions, Transaction{
						ID:                 txID,
						BudgetID:           budgetID,
						AccountID:          ctx.accountID,
						PositionID:         rowPos.posID,
						AssetID:            rowPos.assetID,
						AssetCode:          rowPos.code,
						AssetKind:          rowPos.kind,
						AssetPrecision:     rowPos.precision,
						AccountName:        accName,
						AccountCurrency:    rowQuoteCur,
						Date:               row.Date,
						Amount:             amtMilli,
						AmountMinor:        amtMinor,
						DecimalPlaces:      txDP,
						QuantityScaled:     qtyScaled,
						UnitPriceMicros:    unitPriceMicros,
						BaseAmountMinor:    baseMinor,
						BaseDecimalPlaces:  baseDP,
						PayeeID:            srcPayeeID,
						PayeeName:          srcPayeeName,
						CategoryID:         srcCatID,
						CategoryName:       row.CategoryName,
						Memo:               row.Memo,
						Cleared:            row.Cleared,
						TransferAccountID:  row.TransferAccountID,
						TransferPositionID: tgtPosID,
						TransferTxID:       counterID,
						TransferCurrency:   tgtCur,
						ExchangeRate:       exchRate,
						FXRate:             rowFXToBase,
					})
					continue
				}
			}

			rowCatID := row.CategoryID
			rowCatName := row.CategoryName
			if !rowPos.onBudget {
				rowCatID = ""
				rowCatName = ""
			}
			if isReservedTransferPayeeName(row.PayeeName) {
				return nil, fmt.Errorf("payee name %q uses reserved 'Transfer :' prefix with no matching open account", row.PayeeName)
			}
			payeeID, err := ensurePayeeTx(tx, budgetID, row.PayeeName)
			if err != nil {
				return nil, err
			}
			txID := uuid.NewString()
			rFXInt, rFXScale := rateToDB(rowFXToBase)
			if _, err := stmt.Exec(
				txID, budgetID, ctx.accountID, rowPos.posID, row.Date,
				DecimalFromInt64(amtMinor, txDP).IntString(), txDP,
				DecimalFromInt64(qtyScaled, rowPos.precision).IntString(), rowPos.precision,
				DecimalFromInt64(unitPriceMicros, 6).IntString(), 6,
				DecimalFromInt64(baseMinor, baseDP).IntString(), baseDP,
				payeeID, rowCatID, row.Memo, row.Cleared, "", "", "", "1", 0, rFXInt, rFXScale, row.ExternalID, matchedTxID,
			); err != nil {
				return nil, err
			}
			res.ImportedCount++
			if matchedTxID != "" {
				res.MatchedCount++
			}
			res.Transactions = append(res.Transactions, Transaction{
				ID:                txID,
				BudgetID:          budgetID,
				AccountID:         ctx.accountID,
				PositionID:        rowPos.posID,
				AssetID:           rowPos.assetID,
				AssetCode:         rowPos.code,
				AssetKind:         rowPos.kind,
				AssetPrecision:    rowPos.precision,
				AccountName:       accName,
				AccountCurrency:   rowQuoteCur,
				Date:              row.Date,
				Amount:            amtMilli,
				AmountMinor:       amtMinor,
				DecimalPlaces:     txDP,
				QuantityScaled:    qtyScaled,
				UnitPriceMicros:   unitPriceMicros,
				BaseAmountMinor:   baseMinor,
				BaseDecimalPlaces: baseDP,
				PayeeID:           payeeID,
				PayeeName:         row.PayeeName,
				CategoryID:        rowCatID,
				CategoryName:      rowCatName,
				Memo:              row.Memo,
				Cleared:           row.Cleared,
				ExchangeRate:      1.0,
				FXRate:            rowFXToBase,
				MatchedTxID:       matchedTxID,
			})
		}

		if createdAnyPos {
			if err := syncAccountTransferPayeeNamesTx(tx, budgetID, ctx.accountID, accName); err != nil {
				return nil, err
			}
		}

		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return res, nil
	}

	res, err := commitImported()
	if err != nil {
		return nil, err
	}
	v.runAutomationHooksForBatch(EventTransactionImported, res.Transactions, nil)
	v.runAutomationHooksForBatch(EventTransactionAdded, res.Transactions, nil)
	return res, nil
}
