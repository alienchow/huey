package vault

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const importMatchScoreThreshold = 0.60

func hasCJKRune(s string) bool {
	for _, r := range s {
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0x3040 && r <= 0x30FF) || (r >= 0xAC00 && r <= 0xD7AF) {
			return true
		}
	}
	return false
}

// payeeMatchScore computes a [0, 1] fuzzy similarity score between two payee names
// for matching imported bank statement rows against existing ledger transactions
// (where account, date, and exact amount_minor already match).
// Uses payeeMatchScoreNormalized plus bestTokenPairScore for bank-wrapped merchant names.
func payeeMatchScore(a, b string) float64 {
	na := normalizePayeeCore(a)
	nb := normalizePayeeCore(b)
	if sc := payeeMatchScoreNormalized(na, nb); sc > 0 {
		return sc
	}
	// Best token-pair similarity across meaningful tokens (len >= 4 runes, excluding generic
	// payment/location/business noise words) so bank-wrapped merchant names like
	// "WEIXIN*Panduo platform Beijing CN" match "Pinduouo" / "Pinduoduo" on exact date+amount.
	if pairScore := bestTokenPairScore(na, nb); pairScore >= 0.58 {
		if pairScore < importMatchScoreThreshold {
			return importMatchScoreThreshold
		}
		return pairScore
	}
	return 0
}

// payeeMatchScoreNormalized scores two already-normalized payee core strings (from normalizePayeeCore).
func payeeMatchScoreNormalized(na, nb string) float64 {
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}

	shorter, longer := na, nb
	if utf8.RuneCountInString(shorter) > utf8.RuneCountInString(longer) {
		shorter, longer = longer, shorter
	}
	shorterRunes := utf8.RuneCountInString(shorter)
	if (shorterRunes >= 5 || (hasCJKRune(shorter) && shorterRunes >= 2)) && strings.Contains(longer, shorter) {
		return 0.90
	}
	// For short 3-4 rune ASCII names, require word-boundary / token-prefix containment so
	// "ing" does not falsely match "city parking" or "tea" match "steakhouse".
	if shorterRunes >= 3 && shorterRunes <= 4 {
		for _, tok := range strings.Fields(longer) {
			if strings.HasPrefix(tok, shorter) {
				return 0.85
			}
		}
	}

	// Token overlap on meaningful words (length >= 3 runes).
	toksA := meaningfulTokens(na)
	toksB := meaningfulTokens(nb)
	if len(toksA) > 0 && len(toksB) > 0 {
		setB := make(map[string]struct{}, len(toksB))
		for _, tok := range toksB {
			setB[tok] = struct{}{}
		}
		shared := 0
		hasLongShared := false
		for _, tok := range toksA {
			if _, ok := setB[tok]; ok {
				shared++
				if utf8.RuneCountInString(tok) >= 4 {
					hasLongShared = true
				}
			}
		}
		minLen := len(toksA)
		if len(toksB) < minLen {
			minLen = len(toksB)
		}
		if shared > 0 && hasLongShared && float64(shared)/float64(minLen) >= 0.5 {
			return 0.75
		}
	}

	// Bigram Dice similarity catches typos (e.g. "Corner Cofee" vs "Corner Coffee").
	bgA, totalA := runeBigrams(na)
	bgB, totalB := runeBigrams(nb)
	dice := bigramDice(na, nb, bgA, totalA, bgB, totalB)
	if dice >= 0.65 {
		return dice
	}
	return 0
}

var genericPayeeNoiseTokens = map[string]struct{}{
	"platform":  {},
	"payment":   {},
	"payments":  {},
	"singapore": {},
	"beijing":   {},
	"shanghai":  {},
	"china":     {},
	"online":    {},
	"transfer":  {},
	"debit":     {},
	"credit":    {},
	"card":      {},
	"purchase":  {},
	"merchant":  {},
	"services":  {},
	"service":   {},
	"global":    {},
	"limited":   {},
	"pte":       {},
	"ltd":       {},
	"inc":       {},
	"corp":      {},
	"city":      {},
	"store":     {},
	"shop":      {},
	"mart":      {},
	"market":    {},
	"bank":      {},
	"account":   {},
	"wallet":    {},
	"savings":   {},
	"checking":  {},
	"center":    {},
	"centre":    {},
	"group":     {},
	"company":   {},
	"express":   {},
}

func tokenPairCandidates(s string) []string {
	parts := strings.Fields(s)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if utf8.RuneCountInString(p) < 4 {
			continue
		}
		if _, noise := genericPayeeNoiseTokens[p]; noise {
			continue
		}
		out = append(out, p)
	}
	return out
}

func bestTokenPairScore(na, nb string) float64 {
	cA := tokenPairCandidates(na)
	cB := tokenPairCandidates(nb)
	if len(cA) == 0 || len(cB) == 0 {
		return 0
	}
	var best float64
	for _, ta := range cA {
		bgA, totalA := runeBigrams(ta)
		ra := []rune(ta)
		for _, tb := range cB {
			if ta == tb {
				return 1.0
			}
			rb := []rune(tb)
			maxLen := len(ra)
			minLen := len(rb)
			if len(rb) > maxLen {
				maxLen = len(rb)
				minLen = len(ra)
			}
			// Require minLen >= 5 for fuzzy (< 1.0) token-pair scores so 4-rune 1-edit pairs
			// like "uber" vs "user" never falsely match.
			if minLen < 5 {
				continue
			}
			bgB, totalB := runeBigrams(tb)
			d := bigramDice(ta, tb, bgA, totalA, bgB, totalB)
			if d > best {
				best = d
			}
			dist := runeLevenshtein(ra, rb)
			levSim := 1.0 - float64(dist)/float64(maxLen)
			if levSim > best {
				best = levSim
			}
			// Longer tokens (minLen >= 6) sharing the same initial rune (e.g. "panduo" vs "pinduoduo")
			// with normalized Levenshtein >= 0.55 indicate a spelling/romanization variant.
			if minLen >= 6 && ra[0] == rb[0] && levSim >= 0.55 && 0.62 > best {
				best = 0.62
			}
		}
	}
	return best
}

func runeLevenshtein(a, b []rune) int {
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func meaningfulTokens(s string) []string {
	parts := strings.Fields(s)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if utf8.RuneCountInString(p) < 3 {
			continue
		}
		if _, noise := genericPayeeNoiseTokens[p]; noise {
			continue
		}
		out = append(out, p)
	}
	return out
}

func runeBigrams(s string) (map[string]int, int) {
	rs := []rune(s)
	if len(rs) < 2 {
		return nil, 0
	}
	m := make(map[string]int, len(rs)-1)
	for i := 0; i < len(rs)-1; i++ {
		m[string(rs[i:i+2])]++
	}
	return m, len(rs) - 1
}

// isFuzzyPayeeMatch reports whether two payee names are similar enough to be linked
// as a pending import match when date and amount_minor are identical.
func isFuzzyPayeeMatch(a, b string) bool {
	return payeeMatchScore(a, b) >= importMatchScoreThreshold
}

// approveImportMatchTx merges importedTxID into its matched existing transaction inside an active SQL tx.
func approveImportMatchTx(tx *sql.Tx, budgetID, importedTxID string) (string, error) {
	var impAccID, impPayeeID, impMemo, impCleared, impExtID, impTransferTxID, matchedID string
	err := tx.QueryRow(`
		SELECT account_id, payee_id, memo, cleared, external_id, transfer_transaction_id, matched_tx_id
		FROM transactions
		WHERE id = ? AND budget_id = ?
	`, importedTxID, budgetID).Scan(&impAccID, &impPayeeID, &impMemo, &impCleared, &impExtID, &impTransferTxID, &matchedID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("imported transaction %q not found", importedTxID)
	}
	if err != nil {
		return "", err
	}
	if matchedID == "" {
		return "", fmt.Errorf("transaction %q has no pending import match", importedTxID)
	}
	if matchedID == importedTxID {
		return "", fmt.Errorf("invalid self-referential import match")
	}

	var tgtAccID, tgtPayeeID, tgtMemo, tgtCleared, tgtExtID string
	err = tx.QueryRow(`
		SELECT account_id, payee_id, memo, cleared, external_id
		FROM transactions
		WHERE id = ? AND budget_id = ?
	`, matchedID, budgetID).Scan(&tgtAccID, &tgtPayeeID, &tgtMemo, &tgtCleared, &tgtExtID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("matched target transaction %q not found", matchedID)
	}
	if err != nil {
		return "", err
	}
	if impAccID != tgtAccID {
		return "", fmt.Errorf("cannot merge transactions from different accounts")
	}

	// Collect any split-level transfer counter-legs on importedTxID before deleting it.
	subRows, err := tx.Query(`
		SELECT transfer_transaction_id FROM sub_transactions
		WHERE transaction_id = ? AND transfer_transaction_id != ''
	`, importedTxID)
	if err != nil {
		return "", err
	}
	defer subRows.Close()
	var subCounterIDs []string
	for subRows.Next() {
		var cid string
		if err := subRows.Scan(&cid); err != nil {
			subRows.Close()
			return "", err
		}
		subCounterIDs = append(subCounterIDs, cid)
	}
	if err := subRows.Err(); err != nil {
		subRows.Close()
		return "", err
	}
	subRows.Close()

	newPayeeID := tgtPayeeID
	if strings.TrimSpace(newPayeeID) == "" && strings.TrimSpace(impPayeeID) != "" {
		newPayeeID = impPayeeID
	}
	newMemo := tgtMemo
	if strings.TrimSpace(newMemo) == "" && strings.TrimSpace(impMemo) != "" {
		newMemo = impMemo
	}
	newExtID := tgtExtID
	if strings.TrimSpace(newExtID) == "" && strings.TrimSpace(impExtID) != "" {
		newExtID = impExtID
	}
	newCleared := tgtCleared
	if strings.EqualFold(tgtCleared, "Uncleared") && strings.EqualFold(impCleared, "Cleared") {
		newCleared = "Cleared"
	}

	if _, err := tx.Exec(`
		UPDATE transactions
		SET payee_id = ?, memo = ?, cleared = ?, external_id = ?
		WHERE id = ? AND budget_id = ?
	`, newPayeeID, newMemo, newCleared, newExtID, matchedID, budgetID); err != nil {
		return "", err
	}

	// Unlink any split sub_transaction referencing importedTxID as a counter-leg.
	if _, err := tx.Exec(`
		UPDATE sub_transactions
		SET transfer_account_id = '', transfer_position_id = '', transfer_transaction_id = ''
		WHERE transfer_transaction_id = ?
		  AND transaction_id IN (SELECT id FROM transactions WHERE budget_id = ?)
	`, importedTxID, budgetID); err != nil {
		return "", err
	}

	// Clear any other rows pointing to the imported duplicate, then remove the duplicate & any transfer peers.
	if _, err := tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, importedTxID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, importedTxID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, importedTxID, budgetID); err != nil {
		return "", err
	}
	if impTransferTxID != "" {
		_, _ = tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, impTransferTxID)
		_, _ = tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, impTransferTxID)
		_, _ = tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, impTransferTxID, budgetID)
	}
	for _, cid := range subCounterIDs {
		_, _ = tx.Exec(`UPDATE transactions SET matched_tx_id = '' WHERE budget_id = ? AND matched_tx_id = ?`, budgetID, cid)
		_, _ = tx.Exec(`DELETE FROM sub_transactions WHERE transaction_id = ?`, cid)
		if _, err := tx.Exec(`DELETE FROM transactions WHERE id = ? AND budget_id = ?`, cid, budgetID); err != nil {
			return "", err
		}
	}

	return matchedID, nil
}

// resolvePendingImportMatchIDsTx maps a list of selected transaction IDs (which may contain the
// imported side, the matched target side, both sides, or unrelated rows) into a deduplicated,
// deterministic slice of pending imported transaction IDs in budgetID.
func resolvePendingImportMatchIDsTx(tx *sql.Tx, budgetID string, txIDs []string) ([]string, error) {
	seen := make(map[string]struct{}, len(txIDs))
	out := make([]string, 0, len(txIDs))
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}

	checked := make(map[string]struct{}, len(txIDs))
	for _, raw := range txIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := checked[id]; ok {
			continue
		}
		checked[id] = struct{}{}

		var matchedID string
		err := tx.QueryRow(`SELECT matched_tx_id FROM transactions WHERE id = ? AND budget_id = ?`, id, budgetID).Scan(&matchedID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && matchedID != "" {
			add(id)
		}

		// Also accept selecting the matched target side of a pending pair.
		rows, err := tx.Query(`SELECT id FROM transactions WHERE budget_id = ? AND matched_tx_id = ? ORDER BY id ASC`, budgetID, id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var linked []string
		for rows.Next() {
			var impID string
			if err := rows.Scan(&impID); err != nil {
				rows.Close()
				return nil, err
			}
			linked = append(linked, impID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, impID := range linked {
			add(impID)
		}
	}
	return out, nil
}

// ApproveImportMatch atomically merges a pending imported transaction into its matched
// existing transaction, preserving the existing transaction's category, splits, payee, and memo
// (filling blank payee/memo/external_id from the imported row and promoting Uncleared -> Cleared
// if the imported row is Cleared), and deletes the imported duplicate.
func (v *Vault) ApproveImportMatch(budgetID, importedTxID string) (*Transaction, error) {
	budgetID = strings.TrimSpace(budgetID)
	importedTxID = strings.TrimSpace(importedTxID)
	if budgetID == "" || importedTxID == "" {
		return nil, fmt.Errorf("budgetId and importedTxId are required")
	}

	var targetID string
	err := func() error {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.db == nil {
			return ErrVaultLocked
		}

		tx, err := v.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()

		matchedID, err := approveImportMatchTx(tx, budgetID, importedTxID)
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		targetID = matchedID
		return nil
	}()
	if err != nil {
		return nil, err
	}
	return v.GetTransaction(budgetID, targetID)
}

// BulkApproveImportMatches atomically merges multiple pending imported transactions into their
// matched existing transactions in a single SQLite transaction. Accepts either the imported tx ID,
// its matched target tx ID, or both; returns the count of merged pairs.
func (v *Vault) BulkApproveImportMatches(budgetID string, importedTxIDs []string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return 0, fmt.Errorf("budgetId is required")
	}
	if len(importedTxIDs) == 0 {
		return 0, nil
	}

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	pendingIDs, err := resolvePendingImportMatchIDsTx(tx, budgetID, importedTxIDs)
	if err != nil {
		return 0, err
	}
	if len(pendingIDs) == 0 {
		return 0, nil
	}

	processed := 0
	for _, impID := range pendingIDs {
		// Re-check row still exists with a pending match (an earlier merge in this batch may
		// have already removed or unlinked it if it was a transfer peer).
		var matchedID string
		err := tx.QueryRow(`SELECT matched_tx_id FROM transactions WHERE id = ? AND budget_id = ?`, impID, budgetID).Scan(&matchedID)
		if err == sql.ErrNoRows || (err == nil && matchedID == "") {
			continue
		}
		if err != nil {
			return 0, err
		}
		if _, err := approveImportMatchTx(tx, budgetID, impID); err != nil {
			return 0, err
		}
		processed++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return processed, nil
}

// BulkRejectImportMatches atomically unlinks multiple pending import matches in a single SQLite
// transaction so all rows remain separate. Accepts either the imported tx ID, its matched target
// tx ID, or both; returns the count of unlinked pairs.
func (v *Vault) BulkRejectImportMatches(budgetID string, importedTxIDs []string) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	if budgetID == "" {
		return 0, fmt.Errorf("budgetId is required")
	}
	if len(importedTxIDs) == 0 {
		return 0, nil
	}

	tx, err := v.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	pendingIDs, err := resolvePendingImportMatchIDsTx(tx, budgetID, importedTxIDs)
	if err != nil {
		return 0, err
	}
	if len(pendingIDs) == 0 {
		return 0, nil
	}

	processed := 0
	for _, impID := range pendingIDs {
		res, err := tx.Exec(`
			UPDATE transactions SET matched_tx_id = ''
			WHERE id = ? AND budget_id = ? AND matched_tx_id != ''
		`, impID, budgetID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			processed += int(n)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return processed, nil
}

// RejectImportMatch unlinks a pending imported transaction from its matched existing transaction
// so both remain as separate transactions in the ledger.
func (v *Vault) RejectImportMatch(budgetID, importedTxID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	budgetID = strings.TrimSpace(budgetID)
	importedTxID = strings.TrimSpace(importedTxID)
	if budgetID == "" || importedTxID == "" {
		return fmt.Errorf("budgetId and importedTxId are required")
	}

	res, err := v.db.Exec(`
		UPDATE transactions SET matched_tx_id = ''
		WHERE id = ? AND budget_id = ?
	`, importedTxID, budgetID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("transaction %q not found", importedTxID)
	}
	return nil
}

// ListPendingImportMatches returns all transactions in a budget that currently have a pending import match.
func (v *Vault) ListPendingImportMatches(budgetID string) ([]Transaction, error) {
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
		SELECT
			t.id, t.budget_id, t.account_id, a.name, COALESCE(ast.quote_currency, ''),
			t.position_id, COALESCE(ast.id, ''), COALESCE(ast.code, ''), COALESCE(ast.kind, 'cash'), COALESCE(ast.precision, 2),
			t.date, t.amount_int, t.amount_scale, t.quantity_int, t.quantity_scale, t.unit_price_int, t.unit_price_scale,
			t.base_amount_int, t.base_amount_scale,
			t.payee_id, COALESCE(p.name, ''),
			t.category_id, COALESCE(c.name, ''), COALESCE(mc.name, ''),
			t.memo, t.cleared, t.flag, t.transfer_account_id, t.transfer_position_id, t.transfer_transaction_id,
			COALESCE(tast.quote_currency, ''), t.exchange_rate_int, t.exchange_rate_scale, t.fx_rate_int, t.fx_rate_scale,
			COALESCE(tt.amount_int, st_link.amount_int, '0'), COALESCE(tt.amount_scale, st_link.amount_scale, 2),
			t.matched_tx_id
		FROM transactions t
		JOIN accounts a ON a.id = t.account_id
		LEFT JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN payees p ON p.id = t.payee_id
		LEFT JOIN categories c ON c.id = t.category_id
		LEFT JOIN master_categories mc ON mc.id = c.master_category_id
		LEFT JOIN positions tpos ON tpos.id = t.transfer_position_id
		LEFT JOIN assets tast ON tast.id = tpos.asset_id
		LEFT JOIN transactions tt ON tt.id = t.transfer_transaction_id
		LEFT JOIN sub_transactions st_link ON st_link.id = t.transfer_transaction_id
		WHERE t.budget_id = ? AND t.matched_tx_id != ''
		ORDER BY t.date DESC, t.id ASC
	`, budgetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Transaction, 0)
	for rows.Next() {
		var t Transaction
		var amtInt, qtyInt, priceInt, baseInt, exInt, fxInt, trAmtInt string
		var qtyScale, priceScale, exScale, fxScale, trAmtScale int
		if err := rows.Scan(
			&t.ID, &t.BudgetID, &t.AccountID, &t.AccountName, &t.AccountCurrency,
			&t.PositionID, &t.AssetID, &t.AssetCode, &t.AssetKind, &t.AssetPrecision,
			&t.Date, &amtInt, &t.DecimalPlaces, &qtyInt, &qtyScale, &priceInt, &priceScale,
			&baseInt, &t.BaseDecimalPlaces,
			&t.PayeeID, &t.PayeeName,
			&t.CategoryID, &t.CategoryName, &t.MasterCatName,
			&t.Memo, &t.Cleared, &t.Flag, &t.TransferAccountID, &t.TransferPositionID, &t.TransferTxID,
			&t.TransferCurrency, &exInt, &exScale, &fxInt, &fxScale, &trAmtInt, &trAmtScale,
			&t.MatchedTxID,
		); err != nil {
			return nil, err
		}
		amtDec := MustDecimalFromDB(amtInt, t.DecimalPlaces)
		qtyDec := MustDecimalFromDB(qtyInt, qtyScale)
		priceDec := MustDecimalFromDB(priceInt, priceScale)
		baseDec := MustDecimalFromDB(baseInt, t.BaseDecimalPlaces)
		t.AmountMinor = amtDec.Int64AtScale(t.DecimalPlaces)
		t.Amount = MinorToMilli(t.AmountMinor, t.DecimalPlaces)
		t.AmountDecimal = amtDec.String()
		t.QuantityScaled = qtyDec.Int64AtScale(t.AssetPrecision)
		t.QuantityDecimal = qtyDec.TrimString()
		t.UnitPriceMicros = priceDec.Int64AtScale(6)
		t.UnitPriceDecimal = priceDec.TrimString()
		t.BaseAmountMinor = baseDec.Int64AtScale(t.BaseDecimalPlaces)
		t.BaseAmountDecimal = baseDec.String()
		t.ExchangeRate = MustDecimalFromDB(exInt, exScale).Float64()
		t.FXRate = MustDecimalFromDB(fxInt, fxScale).Float64()
		t.TransferAmount = MinorToMilli(MustDecimalFromDB(trAmtInt, trAmtScale).Int64AtScale(trAmtScale), trAmtScale)
		out = append(out, t)
	}
	return out, rows.Err()
}
