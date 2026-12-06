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
	AccountName string `json:"accountName,omitempty"`
	FileTypes   string `json:"fileTypes"`
	Script      string `json:"script"`
	SortOrder   int    `json:"sortOrder"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// ParsedTransactionPreview represents one row returned by PreviewImportParser.
type ParsedTransactionPreview struct {
	RowIndex      int    `json:"rowIndex"`
	Date          string `json:"date"`
	Amount        int64  `json:"amount"`        // native account currency milliunits (1000 = 1.00)
	AmountMinor   int64  `json:"amountMinor"`   // exact native minor units
	DecimalPlaces int    `json:"decimalPlaces"` // account currency decimal places
	CurrencyCode  string `json:"currencyCode"`
	Payee         string `json:"payee"`
	PayeeName     string `json:"payeeName"`
	Memo          string `json:"memo"`
	Category      string `json:"category"`
	CategoryID    string `json:"categoryId"`
	CategoryName  string `json:"categoryName"`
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
		SELECT p.id, p.budget_id, p.name, p.description, p.account_id, COALESCE(a.name, ''),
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
			&p.ID, &p.BudgetID, &p.Name, &p.Description, &p.AccountID, &p.AccountName,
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
	var accName string
	if accountID != "" {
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
			INSERT INTO import_parsers (id, budget_id, name, description, account_id, file_types, script, sort_order, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, budgetID, name, description, accountID, fileTypes, script, sortOrder, createdAt, now); err != nil {
			return nil, err
		}
	} else {
		if err := tx.QueryRow(`SELECT created_at, sort_order FROM import_parsers WHERE id = ? AND budget_id = ?`, id, budgetID).Scan(&createdAt, &sortOrder); err != nil {
			return nil, fmt.Errorf("import parser not found: %w", err)
		}
		if _, err := tx.Exec(`
			UPDATE import_parsers
			SET name = ?, description = ?, account_id = ?, file_types = ?, script = ?, updated_at = ?
			WHERE id = ? AND budget_id = ?
		`, name, description, accountID, fileTypes, script, now, id, budgetID); err != nil {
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

type parserRunContext struct {
	script                    string
	accountID                 string
	accountName               string
	accountCurrency           string
	accountOnBudget           bool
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
}

func dupFingerprint(date string, amtMinor int64, payee, memo string) string {
	p := strings.ToLower(strings.TrimSpace(payee))
	m := strings.ToLower(strings.TrimSpace(memo))
	key := p
	if key == "" {
		key = m
	}
	return fmt.Sprintf("%s|%d|%s", date, amtMinor, key)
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
	if parserID != "" {
		var savedScript, savedAccID string
		if err := v.db.QueryRow(`SELECT script, account_id FROM import_parsers WHERE id = ? AND budget_id = ?`, parserID, budgetID).Scan(&savedScript, &savedAccID); err != nil {
			return nil, fmt.Errorf("import parser not found: %w", err)
		}
		if strings.TrimSpace(script) == "" {
			script = savedScript
		}
		defaultAccID = savedAccID
	}
	if strings.TrimSpace(script) == "" {
		return nil, fmt.Errorf("either parserId or scriptOverride is required")
	}
	if accountID == "" {
		accountID = defaultAccID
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
	}

	// Load open accounts in budget for transfer auto-detection.
	if aRows, aErr := v.db.Query(`
		SELECT id, name, on_budget, currency_code
		FROM accounts
		WHERE budget_id = ? AND hidden = 0
		ORDER BY sortable_index ASC, name ASC
	`, budgetID); aErr == nil {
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
		aRows.Close()
	}

	if accountID != "" {
		var onBud int
		if err := v.db.QueryRow(`SELECT name, currency_code, on_budget FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&ctx.accountName, &ctx.accountCurrency, &onBud); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
		ctx.accountOnBudget = onBud != 0
		if ctx.accountCurrency == "" {
			ctx.accountCurrency = baseCur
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
	ambiguous := make(map[string]bool)
	for cRows.Next() {
		var cid, cname, mcname string
		if err := cRows.Scan(&cid, &cname, &mcname); err != nil {
			cRows.Close()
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
	cRows.Close()
	for k := range ambiguous {
		delete(ctx.catByLowerName, k)
	}

	// Load existing transactions on target account for duplicate, transfer dedupe & fuzzy import match detection.
	if accountID != "" {
		tRows, err := v.db.Query(`
			SELECT t.id, t.date, t.amount_minor, COALESCE(p.name, ''), t.memo, t.external_id, t.matched_tx_id, t.transfer_transaction_id
			FROM transactions t
			LEFT JOIN payees p ON p.id = t.payee_id
			WHERE t.budget_id = ? AND t.account_id = ?
			ORDER BY t.id ASC
		`, budgetID, accountID)
		if err != nil {
			return nil, err
		}
		type rawCand struct {
			id, dt, payee, extID, transferTxID string
			amtMinor                           int64
		}
		var allRows []rawCand
		alreadyMatchedTargets := make(map[string]bool)
		for tRows.Next() {
			var id, dt, payee, memo, extID, matchedTxID, transferTxID string
			var amtMinor int64
			if err := tRows.Scan(&id, &dt, &amtMinor, &payee, &memo, &extID, &matchedTxID, &transferTxID); err != nil {
				tRows.Close()
				return nil, err
			}
			if extID != "" {
				ctx.existingExtIDs[extID] = true
			}
			fp := dupFingerprint(dt, amtMinor, payee, memo)
			ctx.existingFPCount[fp]++
			if matchedTxID != "" {
				alreadyMatchedTargets[matchedTxID] = true
			} else {
				allRows = append(allRows, rawCand{id: id, dt: dt, payee: payee, extID: extID, transferTxID: transferTxID, amtMinor: amtMinor})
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
			JOIN accounts a ON a.id = t.account_id
			JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			WHERE t.budget_id = ? AND t.account_id = ? AND a.on_budget = 1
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
			JOIN accounts a ON a.id = t.account_id
			JOIN payees p ON p.id = t.payee_id
			LEFT JOIN categories c ON c.id = t.category_id
			WHERE t.budget_id = ? AND a.on_budget = 1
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
		amtMinor := int64(math.Round(r.Amount * scale))
		amtMilli := MinorToMilli(amtMinor, dp)
		catID, catName := resolveParsedCategory(ctx, r.Category)
		if r.Error == "" && catID == "" && strings.TrimSpace(r.Category) == "" && ctx.accountOnBudget {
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
				fp := dupFingerprint(r.Date, amtMinor, r.Payee, r.Memo)
				if consumedFP[fp] < ctx.existingFPCount[fp] {
					isDup = true
					consumedFP[fp]++
				}
			}

			if !isDup {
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
			DecimalPlaces:     dp,
			CurrencyCode:      ctx.accountCurrency,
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
		var accOnBudInt int
		if err := tx.QueryRow(`SELECT name, currency_code, on_budget FROM accounts WHERE id = ? AND budget_id = ?`, ctx.accountID, budgetID).Scan(&accName, &accCur, &accOnBudInt); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
		accOnBudget := accOnBudInt != 0
		_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCur)
		if baseCur == "" {
			baseCur = "USD"
		}
		if accCur == "" {
			accCur = baseCur
		}
		accDP := CurrencyDecimalPlaces(accCur)
		baseDP := CurrencyDecimalPlaces(baseCur)
		fxToBase := LookupRateToBaseTx(tx, accCur, baseCur)

		stmt, err := tx.Prepare(`
			INSERT INTO transactions (
				id, budget_id, account_id, date, amount, amount_minor, decimal_places, base_amount_minor, base_decimal_places,
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate, external_id, matched_tx_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return nil, err
		}
		defer stmt.Close()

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

			amtMinor := row.AmountMinor
			amtMilli := MinorToMilli(amtMinor, accDP)
			baseMinor := ConvertMinorWithRate(amtMinor, accDP, fxToBase, baseDP)

			// Auto-create linked 2-leg transfer when TransferAccountID is set and not matched to an existing row.
			if row.TransferAccountID != "" && matchedTxID == "" {
				var tgtName, tgtCur string
				var tgtOnBudInt int
				if terr := tx.QueryRow(`SELECT name, currency_code, on_budget FROM accounts WHERE id = ? AND budget_id = ?`, row.TransferAccountID, budgetID).Scan(&tgtName, &tgtCur, &tgtOnBudInt); terr == nil {
					tgtOnBudget := tgtOnBudInt != 0
					if tgtCur == "" {
						tgtCur = baseCur
					}
					tgtDP := CurrencyDecimalPlaces(tgtCur)
					tgtFXToBase := LookupRateToBaseTx(tx, tgtCur, baseCur)

					srcCatID := row.CategoryID
					counterCatID := ""
					switch {
					case accOnBudget && tgtOnBudget:
						srcCatID = ""
						counterCatID = ""
					case !accOnBudget && !tgtOnBudget:
						srcCatID = ""
						counterCatID = ""
					case !accOnBudget && tgtOnBudget:
						srcCatID = ""
						counterCatID = row.CategoryID
					default:
						srcCatID = row.CategoryID
						counterCatID = ""
					}

					counterAmtMilli, exchRate, counterExchRate, fxErr := resolveTransferFX(tx, baseCur, accCur, tgtCur, amtMilli, 0, 0)
					if fxErr != nil {
						return nil, fxErr
					}
					counterMinor := MilliToMinor(counterAmtMilli, tgtDP)
					counterAmtMilli = MinorToMilli(counterMinor, tgtDP)
					counterBaseMinor := ConvertMinorWithRate(counterMinor, tgtDP, tgtFXToBase, baseDP)

					srcPayeeName := "Transfer : " + tgtName
					counterPayeeName := "Transfer : " + accName
					srcPayeeID, err := ensurePayeeTx(tx, budgetID, srcPayeeName)
					if err != nil {
						return nil, err
					}
					counterPayeeID, err := ensurePayeeTx(tx, budgetID, counterPayeeName)
					if err != nil {
						return nil, err
					}
					txID := uuid.NewString()
					counterID := uuid.NewString()
					if _, err := stmt.Exec(
						txID, budgetID, ctx.accountID, row.Date, amtMilli, amtMinor, accDP, baseMinor, baseDP,
						srcPayeeID, srcCatID, row.Memo, row.Cleared, row.TransferAccountID, counterID, exchRate, fxToBase, row.ExternalID, "",
					); err != nil {
						return nil, err
					}
					// Counter-leg is inserted with empty external_id and Uncleared so importing the counter account's statement dedupes against it cleanly.
					if _, err := stmt.Exec(
						counterID, budgetID, row.TransferAccountID, row.Date, counterAmtMilli, counterMinor, tgtDP, counterBaseMinor, baseDP,
						counterPayeeID, counterCatID, row.Memo, "Uncleared", ctx.accountID, txID, counterExchRate, tgtFXToBase, "", "",
					); err != nil {
						return nil, err
					}
					res.ImportedCount++
					res.Transactions = append(res.Transactions, Transaction{
						ID:                txID,
						BudgetID:          budgetID,
						AccountID:         ctx.accountID,
						AccountName:       accName,
						AccountCurrency:   accCur,
						Date:              row.Date,
						Amount:            amtMilli,
						AmountMinor:       amtMinor,
						DecimalPlaces:     accDP,
						BaseAmountMinor:   baseMinor,
						BaseDecimalPlaces: baseDP,
						PayeeID:           srcPayeeID,
						PayeeName:         srcPayeeName,
						CategoryID:        srcCatID,
						CategoryName:      row.CategoryName,
						Memo:              row.Memo,
						Cleared:           row.Cleared,
						TransferAccountID: row.TransferAccountID,
						TransferTxID:      counterID,
						TransferCurrency:  tgtCur,
						ExchangeRate:      exchRate,
						FXRate:            fxToBase,
					})
					continue
				}
			}

			payeeID, err := ensurePayeeTx(tx, budgetID, row.PayeeName)
			if err != nil {
				return nil, err
			}
			txID := uuid.NewString()
			if _, err := stmt.Exec(
				txID, budgetID, ctx.accountID, row.Date, amtMilli, amtMinor, accDP, baseMinor, baseDP,
				payeeID, row.CategoryID, row.Memo, row.Cleared, "", "", 1.0, fxToBase, row.ExternalID, matchedTxID,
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
				AccountName:       accName,
				AccountCurrency:   accCur,
				Date:              row.Date,
				Amount:            amtMilli,
				AmountMinor:       amtMinor,
				DecimalPlaces:     accDP,
				BaseAmountMinor:   baseMinor,
				BaseDecimalPlaces: baseDP,
				PayeeID:           payeeID,
				PayeeName:         row.PayeeName,
				CategoryID:        row.CategoryID,
				CategoryName:      row.CategoryName,
				Memo:              row.Memo,
				Cleared:           row.Cleared,
				ExchangeRate:      1.0,
				FXRate:            fxToBase,
				MatchedTxID:       matchedTxID,
			})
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
	v.runAutomationHooksForBatch(EventTransactionAdded, res.Transactions, nil)
	return res, nil
}
