package vault

import (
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
	Cleared       string `json:"cleared"`
	ExternalID    string `json:"externalId,omitempty"`
	IsDuplicate   bool   `json:"isDuplicate"`
	Error         string `json:"error,omitempty"`
}

// ImportPreviewResult is the dry-run payload returned by PreviewImportParser.
type ImportPreviewResult struct {
	Transactions   []ParsedTransactionPreview `json:"transactions"`
	Errors         []string                   `json:"errors"`
	DuplicateCount int                        `json:"duplicateCount"`
	ValidCount     int                        `json:"validCount"`
	CurrencyCode   string                     `json:"currencyCode"`
	ExtractedText  string                     `json:"extractedText,omitempty"`
}

// ImportExecuteResult summarizes an atomic Starlark import commit.
type ImportExecuteResult struct {
	ImportedCount int           `json:"importedCount"`
	SkippedCount  int           `json:"skippedCount"`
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
		       p.file_types, p.script, p.created_at, p.updated_at
		FROM import_parsers p
		LEFT JOIN accounts a ON a.id = p.account_id AND a.budget_id = p.budget_id
		WHERE p.budget_id = ?
		ORDER BY p.name ASC, p.created_at ASC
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
			&p.FileTypes, &p.Script, &p.CreatedAt, &p.UpdatedAt,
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
	if id == "" {
		id = uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO import_parsers (id, budget_id, name, description, account_id, file_types, script, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, budgetID, name, description, accountID, fileTypes, script, createdAt, now); err != nil {
			return nil, err
		}
	} else {
		if err := tx.QueryRow(`SELECT created_at FROM import_parsers WHERE id = ? AND budget_id = ?`, id, budgetID).Scan(&createdAt); err != nil {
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

type parserRunContext struct {
	script          string
	accountID       string
	accountName     string
	accountCurrency string
	baseCurrency    string
	catByID         map[string]string
	catByLowerName  map[string]string // lower(name) or lower(master : name) -> catID
	existingExtIDs  map[string]bool
	existingFPCount map[string]int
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
		script:          script,
		accountID:       accountID,
		accountCurrency: baseCur,
		baseCurrency:    baseCur,
		catByID:         make(map[string]string),
		catByLowerName:  make(map[string]string),
		existingExtIDs:  make(map[string]bool),
		existingFPCount: make(map[string]int),
	}

	if accountID != "" {
		if err := v.db.QueryRow(`SELECT name, currency_code FROM accounts WHERE id = ? AND budget_id = ?`, accountID, budgetID).Scan(&ctx.accountName, &ctx.accountCurrency); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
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

	// Load existing transactions on target account for duplicate detection.
	if accountID != "" {
		tRows, err := v.db.Query(`
			SELECT t.date, t.amount_minor, COALESCE(p.name, ''), t.memo, t.external_id
			FROM transactions t
			LEFT JOIN payees p ON p.id = t.payee_id
			WHERE t.budget_id = ? AND t.account_id = ?
		`, budgetID, accountID)
		if err != nil {
			return nil, err
		}
		for tRows.Next() {
			var dt, payee, memo, extID string
			var amtMinor int64
			if err := tRows.Scan(&dt, &amtMinor, &payee, &memo, &extID); err != nil {
				tRows.Close()
				return nil, err
			}
			if extID != "" {
				ctx.existingExtIDs[extID] = true
			}
			fp := dupFingerprint(dt, amtMinor, payee, memo)
			ctx.existingFPCount[fp]++
		}
		tRows.Close()
	}

	return ctx, nil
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

		isDup := false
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
		}

		item := ParsedTransactionPreview{
			RowIndex:      r.RowIndex,
			Date:          r.Date,
			Amount:        amtMilli,
			AmountMinor:   amtMinor,
			DecimalPlaces: dp,
			CurrencyCode:  ctx.accountCurrency,
			Payee:         r.Payee,
			PayeeName:     r.Payee,
			Memo:          r.Memo,
			Category:      catName,
			CategoryID:    catID,
			CategoryName:  catName,
			Cleared:       r.Cleared,
			ExternalID:    r.ExternalID,
			IsDuplicate:   isDup,
			Error:         r.Error,
		}
		if r.Error == "" {
			preview.ValidCount++
			if isDup {
				preview.DuplicateCount++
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
	return v.ExecuteImportParserWithScript(budgetID, parserID, "", accountID, filename, contentBase64, skipDuplicates)
}

// ExecuteImportParserWithScript runs either a saved parser or scriptOverride and commits valid transactions atomically.
func (v *Vault) ExecuteImportParserWithScript(budgetID, parserID, scriptOverride, accountID, filename, contentBase64 string, skipDuplicates bool) (*ImportExecuteResult, error) {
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
		if err := tx.QueryRow(`SELECT name, currency_code FROM accounts WHERE id = ? AND budget_id = ?`, ctx.accountID, budgetID).Scan(&accName, &accCur); err != nil {
			return nil, fmt.Errorf("account not found: %w", err)
		}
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
				payee_id, category_id, memo, cleared, flag, transfer_account_id, transfer_transaction_id, exchange_rate, fx_rate, external_id
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', 1.0, ?, ?)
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
			if row.Error != "" {
				res.SkippedCount++
				continue
			}
			if skipDuplicates && row.IsDuplicate {
				res.SkippedCount++
				continue
			}
			payeeID, err := ensurePayeeTx(tx, budgetID, row.PayeeName)
			if err != nil {
				return nil, err
			}
			txID := uuid.NewString()
			amtMinor := row.AmountMinor
			amtMilli := MinorToMilli(amtMinor, accDP)
			baseMinor := ConvertMinorWithRate(amtMinor, accDP, fxToBase, baseDP)
			if _, err := stmt.Exec(
				txID, budgetID, ctx.accountID, row.Date, amtMilli, amtMinor, accDP, baseMinor, baseDP,
				payeeID, row.CategoryID, row.Memo, row.Cleared, fxToBase, row.ExternalID,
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
				PayeeID:           payeeID,
				PayeeName:         row.PayeeName,
				CategoryID:        row.CategoryID,
				CategoryName:      row.CategoryName,
				Memo:              row.Memo,
				Cleared:           row.Cleared,
				ExchangeRate:      1.0,
				FXRate:            fxToBase,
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
