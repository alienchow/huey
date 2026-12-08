package vault

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"huey/internal/parser"
)

const (
	maxHookDepth     = 1
	maxHooksPerEvent = 32
)

// hookExecContext prevents infinite loops or recursive hook cascades.
type hookExecContext struct {
	fromHook bool
	depth    int
	visited  map[string]bool
}

func validateAutomationEventType(ev string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(ev))
	switch norm {
	case EventTransactionAdded, EventTransactionUpdated, EventTransactionImported:
		return norm, nil
	default:
		return "", fmt.Errorf("invalid eventType %q (expected %q, %q, or %q)", ev, EventTransactionAdded, EventTransactionUpdated, EventTransactionImported)
	}
}

// ListAutomationHooks returns all automation hooks for a budget ordered by sort_order then name.
func (v *Vault) ListAutomationHooks(budgetID string) ([]AutomationHook, error) {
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
		SELECT id, budget_id, name, event_type, script, enabled, priority, sort_order, created_at, updated_at
		FROM automation_hooks
		WHERE budget_id = ?
		ORDER BY sort_order ASC, lower(name) ASC, id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AutomationHook, 0)
	for rows.Next() {
		var h AutomationHook
		var enabledInt int
		if err := rows.Scan(&h.ID, &h.BudgetID, &h.Name, &h.EventType, &h.Script, &enabledInt, &h.Priority, &h.SortOrder, &h.CreatedAt, &h.UpdatedAt); err != nil {
			return nil, err
		}
		h.Enabled = enabledInt != 0
		out = append(out, h)
	}
	return out, rows.Err()
}

// SaveAutomationHook validates and creates or updates a Starlark automation hook.
func (v *Vault) SaveAutomationHook(budgetID, id, name, eventType, script string, enabled bool, priority int) (*AutomationHook, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if name == "" {
		return nil, fmt.Errorf("hook name is required")
	}
	ev, err := validateAutomationEventType(eventType)
	if err != nil {
		return nil, err
	}
	if err := parser.ValidateAutomationScript(script); err != nil {
		return nil, err
	}
	if priority == 0 {
		priority = 100
	}

	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)

	if id == "" {
		id = uuid.NewString()
		var sortOrder int
		if err := v.db.QueryRow(`SELECT COALESCE(MAX(sort_order), -1) + 1 FROM automation_hooks WHERE budget_id = ?`, budgetID).Scan(&sortOrder); err != nil {
			return nil, err
		}
		if _, err := v.db.Exec(`
			INSERT INTO automation_hooks (id, budget_id, name, event_type, script, enabled, priority, sort_order, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, budgetID, name, ev, script, enabledInt, priority, sortOrder, now, now); err != nil {
			return nil, err
		}
		return &AutomationHook{
			ID:        id,
			BudgetID:  budgetID,
			Name:      name,
			EventType: ev,
			Script:    script,
			Enabled:   enabled,
			Priority:  priority,
			SortOrder: sortOrder,
			CreatedAt: now,
			UpdatedAt: now,
		}, nil
	}

	var createdAt string
	var sortOrder int
	err = v.db.QueryRow(`SELECT created_at, sort_order FROM automation_hooks WHERE id = ? AND budget_id = ?`, id, budgetID).Scan(&createdAt, &sortOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("automation hook not found")
	}
	if err != nil {
		return nil, err
	}

	if _, err := v.db.Exec(`
		UPDATE automation_hooks
		SET name = ?, event_type = ?, script = ?, enabled = ?, priority = ?, updated_at = ?
		WHERE id = ? AND budget_id = ?
	`, name, ev, script, enabledInt, priority, now, id, budgetID); err != nil {
		return nil, err
	}
	return &AutomationHook{
		ID:        id,
		BudgetID:  budgetID,
		Name:      name,
		EventType: ev,
		Script:    script,
		Enabled:   enabled,
		Priority:  priority,
		SortOrder: sortOrder,
		CreatedAt: createdAt,
		UpdatedAt: now,
	}, nil
}

// DeleteAutomationHook removes an automation hook from a budget.
func (v *Vault) DeleteAutomationHook(budgetID, id string) error {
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
	res, err := v.db.Exec(`DELETE FROM automation_hooks WHERE id = ? AND budget_id = ?`, id, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("automation hook not found")
	}
	return nil
}

// ToggleAutomationHook enables or disables an automation hook.
func (v *Vault) ToggleAutomationHook(budgetID, id string, enabled bool) error {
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
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := v.db.Exec(`UPDATE automation_hooks SET enabled = ?, updated_at = ? WHERE id = ? AND budget_id = ?`, enabledInt, now, id, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("automation hook not found")
	}
	return nil
}

// resolveCategoryByNameOrID resolves a category reference (exact ID, synthetic income name,
// "Master: Category", or case-insensitive category name) within a budget.
func (v *Vault) resolveCategoryByNameOrID(budgetID, ref string) (string, string) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", ""
	}
	switch {
	case trimmed == CatImmediateIncome || strings.EqualFold(trimmed, "immediate income") || strings.EqualFold(trimmed, "income: available this month"):
		return CatImmediateIncome, "Income: Available This Month"
	case trimmed == CatDeferredIncome || strings.EqualFold(trimmed, "deferred income") || strings.EqualFold(trimmed, "income: available next month"):
		return CatDeferredIncome, "Income: Available Next Month"
	}

	var id, name string
	if err := v.db.QueryRow(`SELECT id, name FROM categories WHERE budget_id = ? AND id = ? LIMIT 1`, budgetID, trimmed).Scan(&id, &name); err == nil && id != "" {
		return id, name
	}
	if err := v.db.QueryRow(`SELECT id, name FROM categories WHERE budget_id = ? AND lower(name) = lower(?) LIMIT 1`, budgetID, trimmed).Scan(&id, &name); err == nil && id != "" {
		return id, name
	}
	// Support "MasterCategory: Category" or "MasterCategory / Category"
	for _, sep := range []string{":", "/"} {
		if idx := strings.LastIndex(trimmed, sep); idx > 0 {
			masterPart := strings.TrimSpace(trimmed[:idx])
			catPart := strings.TrimSpace(trimmed[idx+1:])
			if masterPart != "" && catPart != "" {
				if err := v.db.QueryRow(`
					SELECT c.id, c.name
					FROM categories c
					JOIN master_categories mc ON mc.id = c.master_category_id
					WHERE c.budget_id = ? AND lower(mc.name) = lower(?) AND lower(c.name) = lower(?)
					LIMIT 1
				`, budgetID, masterPart, catPart).Scan(&id, &name); err == nil && id != "" {
					return id, name
				}
			}
		}
	}
	return "", ""
}

// TestAutomationHook runs a dry-run of a Starlark automation script against a sample transaction
// without modifying the vault database.
func (v *Vault) TestAutomationHook(budgetID, script string, sampleTx AutomationTxEvent) (*AutomationTestResult, error) {
	if math.IsNaN(sampleTx.Amount) || math.IsInf(sampleTx.Amount, 0) {
		return nil, fmt.Errorf("invalid sample amount: must be a finite number")
	}
	if strings.TrimSpace(sampleTx.Cleared) == "" {
		sampleTx.Cleared = "Uncleared"
	}
	if strings.TrimSpace(sampleTx.Date) == "" {
		sampleTx.Date = time.Now().Format("2006-01-02")
	}

	res := &AutomationTestResult{
		Before:  sampleTx,
		After:   sampleTx,
		Changes: make(map[string]string),
	}

	patch, err := parser.RunAutomationHook(script, parser.AutomationTxInput{
		ID:              sampleTx.ID,
		Event:           sampleTx.Event,
		Date:            sampleTx.Date,
		Payee:           sampleTx.Payee,
		Account:         sampleTx.Account,
		Category:        sampleTx.Category,
		Memo:            sampleTx.Memo,
		Amount:          sampleTx.Amount,
		Cleared:         sampleTx.Cleared,
		IsTransfer:      sampleTx.IsTransfer,
		PositionID:      sampleTx.PositionID,
		AssetCode:       sampleTx.AssetCode,
		AssetKind:       sampleTx.AssetKind,
		QuantityScaled:  sampleTx.QuantityScaled,
		UnitPriceMicros: sampleTx.UnitPriceMicros,
	}, parser.RunOptions{})
	if err != nil {
		res.Error = err.Error()
		return res, nil //nolint:nilerr // structured RPC result carries script error
	}
	if patch == nil || patch.IsEmpty() {
		return res, nil
	}

	if patch.Payee != nil && *patch.Payee != sampleTx.Payee && !sampleTx.IsTransfer && !isReservedTransferPayeeName(*patch.Payee) {
		res.After.Payee = *patch.Payee
		res.Changes["payee"] = *patch.Payee
	}
	if patch.Category != nil && !sampleTx.IsTransfer {
		catRef := *patch.Category
		if catRef != sampleTx.Category {
			res.After.Category = catRef
			res.Changes["category"] = catRef
		}
		if budgetID != "" && catRef != "" {
			v.mu.RLock()
			if v.db != nil {
				cid, cname := v.resolveCategoryByNameOrID(budgetID, catRef)
				res.ResolvedCatID = cid
				res.ResolvedCatName = cname
				if cname != "" {
					res.After.Category = cname
				}
			}
			v.mu.RUnlock()
		}
	}
	if patch.Memo != nil && *patch.Memo != sampleTx.Memo {
		res.After.Memo = *patch.Memo
		res.Changes["memo"] = *patch.Memo
	}
	if patch.Cleared != nil && *patch.Cleared != sampleTx.Cleared {
		res.After.Cleared = *patch.Cleared
		res.Changes["cleared"] = *patch.Cleared
	}
	res.Matched = len(res.Changes) > 0
	return res, nil
}

// runAutomationHooksForTx executes all enabled hooks for eventType against a saved transaction.
// Infinite loop prevention:
//   - Rejects any call where hctx.fromHook is true or hctx.depth >= maxHookDepth.
//   - Tracks visited hook IDs so no hook can execute twice for the same event.
//   - Applies resulting mutations directly via SQL without calling SaveTransaction or re-emitting events.
//   - Runs Starlark with step and timeout limits outside the vault mutex.
func (v *Vault) runAutomationHooksForTx(eventType string, saved *Transaction, hctx *hookExecContext) {
	if saved == nil || saved.BudgetID == "" || saved.ID == "" {
		return
	}
	if hctx != nil && (hctx.fromHook || hctx.depth >= maxHookDepth) {
		return
	}

	// 1. Load enabled hooks + resolve category name under RLock.
	v.mu.RLock()
	if v.db == nil {
		v.mu.RUnlock()
		return
	}
	rows, err := v.db.Query(`
		SELECT id, name, script, priority
		FROM automation_hooks
		WHERE budget_id = ? AND event_type = ? AND enabled = 1
		ORDER BY priority ASC, sort_order ASC, id ASC
		LIMIT ?
	`, saved.BudgetID, eventType, maxHooksPerEvent)
	if err != nil {
		v.mu.RUnlock()
		return
	}
	defer rows.Close()
	type hookEntry struct {
		id     string
		name   string
		script string
	}
	var hooks []hookEntry
	for rows.Next() {
		var h hookEntry
		var prio int
		if scanErr := rows.Scan(&h.id, &h.name, &h.script, &prio); scanErr == nil {
			hooks = append(hooks, h)
		}
	}
	if rows.Err() != nil {
		rows.Close()
		v.mu.RUnlock()
		return
	}
	rows.Close()
	if len(hooks) == 0 {
		v.mu.RUnlock()
		return
	}

	catName := saved.CategoryName
	if catName == "" && saved.CategoryID != "" {
		switch saved.CategoryID {
		case CatImmediateIncome:
			catName = "Income: Available This Month"
		case CatDeferredIncome:
			catName = "Income: Available Next Month"
		case CatSplit:
			catName = "Split (Multiple Categories)"
		default:
			_ = v.db.QueryRow(`SELECT name FROM categories WHERE id = ? AND budget_id = ?`, saved.CategoryID, saved.BudgetID).Scan(&catName)
		}
	}
	v.mu.RUnlock()

	// 2. Execute hooks sequentially outside the vault lock with visited-set guard.
	visited := make(map[string]bool, len(hooks))
	if hctx != nil {
		for k, ok := range hctx.visited {
			if ok {
				visited[k] = true
			}
		}
	}

	isTransfer := saved.TransferAccountID != "" || saved.TransferPositionID != ""
	current := parser.AutomationTxInput{
		ID:              saved.ID,
		Event:           eventType,
		Date:            saved.Date,
		Payee:           saved.PayeeName,
		Account:         saved.AccountName,
		Category:        catName,
		Memo:            saved.Memo,
		Amount:          float64(saved.Amount) / 1000.0,
		Cleared:         saved.Cleared,
		IsTransfer:      isTransfer,
		PositionID:      saved.PositionID,
		AssetCode:       saved.AssetCode,
		AssetKind:       saved.AssetKind,
		QuantityScaled:  saved.QuantityScaled,
		UnitPriceMicros: saved.UnitPriceMicros,
	}

	var combined parser.AutomationPatch
	for _, h := range hooks {
		if visited[h.id] {
			continue
		}
		visited[h.id] = true

		patch, runErr := parser.RunAutomationHook(h.script, current, parser.RunOptions{})
		if runErr != nil || patch == nil || patch.IsEmpty() {
			continue
		}
		if patch.Payee != nil && !isTransfer {
			val := *patch.Payee
			current.Payee = val
			combined.Payee = &val
		}
		if patch.Category != nil && !isTransfer && saved.CategoryID != CatSplit {
			val := *patch.Category
			current.Category = val
			combined.Category = &val
		}
		if patch.Memo != nil {
			val := *patch.Memo
			current.Memo = val
			combined.Memo = &val
		}
		if patch.Cleared != nil {
			val := *patch.Cleared
			current.Cleared = val
			combined.Cleared = &val
		}
	}

	if combined.IsEmpty() {
		return
	}

	// 3. Apply combined mutations directly in SQL with fromHook=true (never re-emits events).
	v.applyAutomationPatchDirect(saved, &combined)
}

func (v *Vault) applyAutomationPatchDirect(saved *Transaction, patch *parser.AutomationPatch) {
	if saved == nil || patch == nil || patch.IsEmpty() {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return
	}

	tx, err := v.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()

	var setCols []string
	var args []any

	newPayeeID := saved.PayeeID
	newPayeeName := saved.PayeeName
	if patch.Payee != nil && saved.TransferAccountID == "" && saved.TransferPositionID == "" && !isReservedTransferPayeeName(*patch.Payee) {
		trimmed := strings.TrimSpace(*patch.Payee)
		if trimmed == "" {
			newPayeeID = ""
			newPayeeName = ""
		} else {
			pid, err := ensurePayeeTx(tx, saved.BudgetID, trimmed)
			if err == nil {
				newPayeeID = pid
				newPayeeName = trimmed
			}
		}
		setCols = append(setCols, "payee_id = ?")
		args = append(args, newPayeeID)
	}

	newCatID := saved.CategoryID
	newCatName := saved.CategoryName
	if patch.Category != nil && saved.TransferAccountID == "" && saved.TransferPositionID == "" && saved.CategoryID != CatSplit {
		posOnBudget := false
		if saved.PositionID != "" {
			var ob int
			if tx.QueryRow(`SELECT on_budget FROM positions WHERE id = ? AND budget_id = ?`, saved.PositionID, saved.BudgetID).Scan(&ob) == nil {
				posOnBudget = ob != 0
			}
		} else if saved.AccountID != "" {
			if _, _, _, _, _, _, ob, perr := resolveAccountPrimaryPositionTx(tx, saved.BudgetID, saved.AccountID); perr == nil {
				posOnBudget = ob
			}
		}
		catRef := strings.TrimSpace(*patch.Category)
		if catRef == "" || !posOnBudget {
			if saved.CategoryID != "" || catRef == "" {
				newCatID = ""
				newCatName = ""
				setCols = append(setCols, "category_id = ?")
				args = append(args, "")
			}
		} else if cid, cname := v.resolveCategoryByNameOrIDTx(tx, saved.BudgetID, catRef); cid != "" {
			newCatID = cid
			newCatName = cname
			setCols = append(setCols, "category_id = ?")
			args = append(args, cid)
		}
	}

	newMemo := saved.Memo
	if patch.Memo != nil {
		newMemo = *patch.Memo
		setCols = append(setCols, "memo = ?")
		args = append(args, newMemo)
	}

	newCleared := saved.Cleared
	if patch.Cleared != nil {
		newCleared = *patch.Cleared
		setCols = append(setCols, "cleared = ?")
		args = append(args, newCleared)
	}

	if len(setCols) == 0 {
		return
	}

	args = append(args, saved.ID, saved.BudgetID)
	if _, err := tx.Exec(`UPDATE transactions SET `+strings.Join(setCols, ", ")+` WHERE id = ? AND budget_id = ?`, args...); err != nil { //nolint:gosec // parameterized placeholders only
		return
	}
	if err := tx.Commit(); err != nil {
		return
	}

	saved.PayeeID = newPayeeID
	saved.PayeeName = newPayeeName
	saved.CategoryID = newCatID
	saved.CategoryName = newCatName
	saved.Memo = newMemo
	saved.Cleared = newCleared
}

// runAutomationHooksForBatch executes all enabled hooks for eventType across a batch of transactions:
//   - Loads enabled hooks ONCE under RLock (zero overhead if none enabled).
//   - Precompiles each hook script ONCE into a reusable *parser.CompiledAutomationHook.
//   - Fans out evaluation across a bounded runtime.NumCPU() goroutine worker pool outside v.mu.
//   - Applies all resulting mutations in ONE atomic SQLite transaction with cached payee/category lookups.
func (v *Vault) runAutomationHooksForBatch(eventType string, txs []Transaction, hctx *hookExecContext) {
	if len(txs) == 0 {
		return
	}
	if hctx != nil && (hctx.fromHook || hctx.depth >= maxHookDepth) {
		return
	}
	budgetID := txs[0].BudgetID
	if budgetID == "" {
		return
	}

	// 1. Load enabled hooks + category name lookup once under RLock.
	v.mu.RLock()
	if v.db == nil {
		v.mu.RUnlock()
		return
	}
	rows, err := v.db.Query(`
		SELECT id, script
		FROM automation_hooks
		WHERE budget_id = ? AND event_type = ? AND enabled = 1
		ORDER BY priority ASC, sort_order ASC, id ASC
		LIMIT ?
	`, budgetID, eventType, maxHooksPerEvent)
	if err != nil {
		v.mu.RUnlock()
		return
	}
	defer rows.Close()
	type rawHook struct {
		id     string
		script string
	}
	var rawHooks []rawHook
	for rows.Next() {
		var h rawHook
		if scanErr := rows.Scan(&h.id, &h.script); scanErr == nil {
			rawHooks = append(rawHooks, h)
		}
	}
	if rows.Err() != nil {
		rows.Close()
		v.mu.RUnlock()
		return
	}
	rows.Close()
	if len(rawHooks) == 0 {
		v.mu.RUnlock()
		return
	}

	// Preload category ID -> Name map if any transaction lacks CategoryName.
	catNames := make(map[string]string)
	needCatMap := false
	for i := range txs {
		if txs[i].CategoryID != "" && txs[i].CategoryName == "" {
			needCatMap = true
			break
		}
	}
	if needCatMap {
		if cRows, cErr := v.db.Query(`SELECT id, name FROM categories WHERE budget_id = ?`, budgetID); cErr == nil {
			defer cRows.Close()
			for cRows.Next() {
				var cid, cname string
				if cRows.Scan(&cid, &cname) == nil {
					catNames[cid] = cname
				}
			}
			_ = cRows.Err()
			cRows.Close()
		}
	}
	v.mu.RUnlock()

	// 2. Precompile each enabled hook ONCE (outside v.mu).
	type compiledHook struct {
		id   string
		prog *parser.CompiledAutomationHook
	}
	hooks := make([]compiledHook, 0, len(rawHooks))
	for _, rh := range rawHooks {
		if hctx != nil && hctx.visited[rh.id] {
			continue
		}
		prog, cErr := parser.CompileAutomationHook(rh.script)
		if cErr != nil {
			continue
		}
		hooks = append(hooks, compiledHook{id: rh.id, prog: prog})
	}
	if len(hooks) == 0 {
		return
	}

	// 3. Evaluate all transactions concurrently across a bounded NumCPU worker pool.
	patches := make([]*parser.AutomationPatch, len(txs))
	evalOne := func(i int) {
		saved := &txs[i]
		if saved.ID == "" {
			return
		}
		catName := saved.CategoryName
		if catName == "" && saved.CategoryID != "" {
			switch saved.CategoryID {
			case CatImmediateIncome:
				catName = "Income: Available This Month"
			case CatDeferredIncome:
				catName = "Income: Available Next Month"
			case CatSplit:
				catName = "Split (Multiple Categories)"
			default:
				catName = catNames[saved.CategoryID]
			}
		}
		isTransfer := saved.TransferAccountID != "" || saved.TransferPositionID != ""
		current := parser.AutomationTxInput{
			ID:              saved.ID,
			Event:           eventType,
			Date:            saved.Date,
			Payee:           saved.PayeeName,
			Account:         saved.AccountName,
			Category:        catName,
			Memo:            saved.Memo,
			Amount:          float64(saved.Amount) / 1000.0,
			Cleared:         saved.Cleared,
			IsTransfer:      isTransfer,
			PositionID:      saved.PositionID,
			AssetCode:       saved.AssetCode,
			AssetKind:       saved.AssetKind,
			QuantityScaled:  saved.QuantityScaled,
			UnitPriceMicros: saved.UnitPriceMicros,
		}
		visited := make(map[string]bool, len(hooks))
		var combined parser.AutomationPatch
		for _, h := range hooks {
			if visited[h.id] {
				continue
			}
			visited[h.id] = true
			patch, runErr := h.prog.Run(current, parser.RunOptions{})
			if runErr != nil || patch == nil || patch.IsEmpty() {
				continue
			}
			if patch.Payee != nil && !isTransfer {
				val := *patch.Payee
				current.Payee = val
				combined.Payee = &val
			}
			if patch.Category != nil && !isTransfer && saved.CategoryID != CatSplit {
				val := *patch.Category
				current.Category = val
				combined.Category = &val
			}
			if patch.Memo != nil {
				val := *patch.Memo
				current.Memo = val
				combined.Memo = &val
			}
			if patch.Cleared != nil {
				val := *patch.Cleared
				current.Cleared = val
				combined.Cleared = &val
			}
		}
		if !combined.IsEmpty() {
			p := combined
			patches[i] = &p
		}
	}

	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	if len(txs) <= 2 || workers == 1 {
		for i := range txs {
			evalOne(i)
		}
	} else {
		if workers > len(txs) {
			workers = len(txs)
		}
		jobs := make(chan int, len(txs))
		for i := range txs {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					evalOne(idx)
				}
			}()
		}
		wg.Wait()
	}

	// 4. Apply all non-empty patches in ONE atomic SQLite transaction (fromHook=true, never re-emits events).
	v.applyAutomationPatchesBatch(budgetID, txs, patches)
}

func (v *Vault) applyAutomationPatchesBatch(budgetID string, txs []Transaction, patches []*parser.AutomationPatch) {
	hasAny := false
	for _, p := range patches {
		if p != nil && !p.IsEmpty() {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return
	}

	tx, err := v.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()

	type catResolved struct {
		id   string
		name string
	}
	payeeCache := make(map[string]string)
	catCache := make(map[string]catResolved)

	type appliedState struct {
		idx       int
		payeeID   string
		payeeName string
		catID     string
		catName   string
		memo      string
		cleared   string
	}
	applied := make([]appliedState, 0)

	for i, patch := range patches {
		if patch == nil || patch.IsEmpty() {
			continue
		}
		saved := &txs[i]
		var setCols []string
		var args []any

		newPayeeID := saved.PayeeID
		newPayeeName := saved.PayeeName
		if patch.Payee != nil && saved.TransferAccountID == "" && saved.TransferPositionID == "" && !isReservedTransferPayeeName(*patch.Payee) {
			trimmed := strings.TrimSpace(*patch.Payee)
			if trimmed == "" {
				newPayeeID = ""
				newPayeeName = ""
			} else {
				key := strings.ToLower(trimmed)
				if cachedID, ok := payeeCache[key]; ok {
					newPayeeID = cachedID
					newPayeeName = trimmed
				} else if pid, err := ensurePayeeTx(tx, budgetID, trimmed); err == nil {
					payeeCache[key] = pid
					newPayeeID = pid
					newPayeeName = trimmed
				}
			}
			setCols = append(setCols, "payee_id = ?")
			args = append(args, newPayeeID)
		}

		newCatID := saved.CategoryID
		newCatName := saved.CategoryName
		if patch.Category != nil && saved.TransferAccountID == "" && saved.TransferPositionID == "" && saved.CategoryID != CatSplit {
			posOnBudget := false
			if saved.PositionID != "" {
				var ob int
				if tx.QueryRow(`SELECT on_budget FROM positions WHERE id = ? AND budget_id = ?`, saved.PositionID, budgetID).Scan(&ob) == nil {
					posOnBudget = ob != 0
				}
			} else if saved.AccountID != "" {
				if _, _, _, _, _, _, ob, perr := resolveAccountPrimaryPositionTx(tx, budgetID, saved.AccountID); perr == nil {
					posOnBudget = ob
				}
			}
			catRef := strings.TrimSpace(*patch.Category)
			if catRef == "" || !posOnBudget {
				if saved.CategoryID != "" || catRef == "" {
					newCatID = ""
					newCatName = ""
					setCols = append(setCols, "category_id = ?")
					args = append(args, "")
				}
			} else {
				ckey := strings.ToLower(catRef)
				cr, ok := catCache[ckey]
				if !ok {
					cid, cname := v.resolveCategoryByNameOrIDTx(tx, budgetID, catRef)
					cr = catResolved{id: cid, name: cname}
					catCache[ckey] = cr
				}
				if cr.id != "" {
					newCatID = cr.id
					newCatName = cr.name
					setCols = append(setCols, "category_id = ?")
					args = append(args, cr.id)
				}
			}
		}

		newMemo := saved.Memo
		if patch.Memo != nil {
			newMemo = *patch.Memo
			setCols = append(setCols, "memo = ?")
			args = append(args, newMemo)
		}

		newCleared := saved.Cleared
		if patch.Cleared != nil {
			newCleared = *patch.Cleared
			setCols = append(setCols, "cleared = ?")
			args = append(args, newCleared)
		}

		if len(setCols) == 0 {
			continue
		}
		args = append(args, saved.ID, budgetID)
		if _, err := tx.Exec(`UPDATE transactions SET `+strings.Join(setCols, ", ")+` WHERE id = ? AND budget_id = ?`, args...); err != nil { //nolint:gosec // parameterized placeholders only
			return
		}
		applied = append(applied, appliedState{
			idx:       i,
			payeeID:   newPayeeID,
			payeeName: newPayeeName,
			catID:     newCatID,
			catName:   newCatName,
			memo:      newMemo,
			cleared:   newCleared,
		})
	}

	if err := tx.Commit(); err != nil {
		return
	}
	for _, a := range applied {
		txs[a.idx].PayeeID = a.payeeID
		txs[a.idx].PayeeName = a.payeeName
		txs[a.idx].CategoryID = a.catID
		txs[a.idx].CategoryName = a.catName
		txs[a.idx].Memo = a.memo
		txs[a.idx].Cleared = a.cleared
	}
}

func (v *Vault) resolveCategoryByNameOrIDTx(tx *sql.Tx, budgetID, ref string) (string, string) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", ""
	}
	switch {
	case trimmed == CatImmediateIncome || strings.EqualFold(trimmed, "immediate income") || strings.EqualFold(trimmed, "income: available this month"):
		return CatImmediateIncome, "Income: Available This Month"
	case trimmed == CatDeferredIncome || strings.EqualFold(trimmed, "deferred income") || strings.EqualFold(trimmed, "income: available next month"):
		return CatDeferredIncome, "Income: Available Next Month"
	}

	var id, name string
	if err := tx.QueryRow(`SELECT id, name FROM categories WHERE budget_id = ? AND id = ? LIMIT 1`, budgetID, trimmed).Scan(&id, &name); err == nil && id != "" {
		return id, name
	}
	if err := tx.QueryRow(`SELECT id, name FROM categories WHERE budget_id = ? AND lower(name) = lower(?) LIMIT 1`, budgetID, trimmed).Scan(&id, &name); err == nil && id != "" {
		return id, name
	}
	for _, sep := range []string{":", "/"} {
		if idx := strings.LastIndex(trimmed, sep); idx > 0 {
			masterPart := strings.TrimSpace(trimmed[:idx])
			catPart := strings.TrimSpace(trimmed[idx+1:])
			if masterPart != "" && catPart != "" {
				if err := tx.QueryRow(`
					SELECT c.id, c.name
					FROM categories c
					JOIN master_categories mc ON mc.id = c.master_category_id
					WHERE c.budget_id = ? AND lower(mc.name) = lower(?) AND lower(c.name) = lower(?)
					LIMIT 1
				`, budgetID, masterPart, catPart).Scan(&id, &name); err == nil && id != "" {
					return id, name
				}
			}
		}
	}
	return "", ""
}
