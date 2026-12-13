package vault

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type parsedSearchToken struct {
	negated bool
	key     string // lowercase key (e.g. "payee", "category", "outflow", "from", "to", "month", "date", "status", "memo", "account"), or "" for bare text
	val     string
}

type parsedTxSearch struct {
	sqlClauses []string
	sqlArgs    []any
	bareTerms  []string
}

// readQuotedString reads a single- or double-quoted string starting at s[start],
// supporting \" / \' and \\ escapes, and returns the unescaped content plus the index after the closing quote.
func readQuotedString(s string, start int) (string, int) {
	q := s[start]
	i := start + 1
	n := len(s)
	var b strings.Builder
	for i < n {
		if s[i] == '\\' && i+1 < n && (s[i+1] == q || s[i+1] == '\\') {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		if s[i] == q {
			i++
			break
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), i
}

// tokenizeSearchQuery splits a search string into structured key:value tokens (supporting optional leading '-' negation
// and quoted values like payee:"Flor Patisserie" or payee:"Foo \"Bar\"") and bare free-text terms.
func tokenizeSearchQuery(raw string) []parsedSearchToken {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var out []parsedSearchToken
	i := 0
	n := len(s)
	for i < n {
		for i < n && unicode.IsSpace(rune(s[i])) {
			i++
		}
		if i >= n {
			break
		}

		// Quoted bare phrase: "Flor Patisserie"
		if s[i] == '"' || s[i] == '\'' {
			phrase, next := readQuotedString(s, i)
			i = next
			if phrase = strings.TrimSpace(phrase); phrase != "" {
				out = append(out, parsedSearchToken{val: phrase})
			}
			continue
		}

		// Scan up to next whitespace or colon
		start := i
		colonIdx := -1
		hasQuotedVal := false
		quotedVal := ""
		for i < n && !unicode.IsSpace(rune(s[i])) {
			if s[i] == ':' && colonIdx == -1 {
				colonIdx = i
				i++
				// If immediately followed by a quote, consume until matching unescaped quote
				if i < n && (s[i] == '"' || s[i] == '\'') {
					quotedVal, i = readQuotedString(s, i)
					hasQuotedVal = true
					break
				}
				continue
			}
			i++
		}

		rawTok := s[start:i]
		if colonIdx > start {
			keyPart := s[start:colonIdx]
			valPart := s[colonIdx+1 : i]
			if hasQuotedVal {
				valPart = quotedVal
			}
			neg := false
			if strings.HasPrefix(keyPart, "-") && len(keyPart) > 1 {
				neg = true
				keyPart = keyPart[1:]
			}
			keyLower := strings.ToLower(strings.TrimSpace(keyPart))
			valPart = strings.TrimSpace(valPart)
			if isSupportedSearchKey(keyLower) && valPart != "" {
				out = append(out, parsedSearchToken{negated: neg, key: keyLower, val: valPart})
				continue
			}
		}

		if trimmed := strings.TrimSpace(rawTok); trimmed != "" {
			out = append(out, parsedSearchToken{val: trimmed})
		}
	}
	return out
}

func isSupportedSearchKey(k string) bool {
	switch k {
	case "month", "from", "to", "date", "payee", "category", "cat", "memo", "account", "acct", "status", "flag", "outflow", "inflow", "amount", "is":
		return true
	default:
		return false
	}
}

func isBlankKeyword(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none", "<blank>", "blank", "empty", "uncategorized":
		return true
	default:
		return false
	}
}

func validateDateYMD(d string) bool {
	if len(d) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return false
	}
	y := t.Year()
	return y >= minBudgetYear && y <= maxBudgetYear
}

func parseMajorToMilli(raw string) (int64, bool) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.ReplaceAll(cleaned, ",", "")
	cleaned = strings.TrimLeft(cleaned, "$€£¥")
	if cleaned == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e12 {
		return 0, false
	}
	return int64(math.Round(f * 1000.0)), true
}

func buildAmountFilterSQL(colExpr, prefixCond, val string) (string, []any, bool) {
	v := strings.TrimSpace(val)
	if v == "" {
		return "", nil, false
	}
	// Range: min..max
	if idx := strings.Index(v, ".."); idx >= 0 {
		loStr := strings.TrimSpace(v[:idx])
		hiStr := strings.TrimSpace(v[idx+2:])
		var clauses []string
		var args []any
		if prefixCond != "" {
			clauses = append(clauses, prefixCond)
		}
		if loStr != "" {
			lo, ok := parseMajorToMilli(loStr)
			if !ok {
				return "", nil, false
			}
			clauses = append(clauses, fmt.Sprintf("%s >= ?", colExpr))
			args = append(args, lo)
		}
		if hiStr != "" {
			hi, ok := parseMajorToMilli(hiStr)
			if !ok {
				return "", nil, false
			}
			clauses = append(clauses, fmt.Sprintf("%s <= ?", colExpr))
			args = append(args, hi)
		}
		if len(args) == 0 {
			return "", nil, false
		}
		return "(" + strings.Join(clauses, " AND ") + ")", args, true
	}

	op := "="
	numStr := v
	switch {
	case strings.HasPrefix(v, ">="):
		op = ">="
		numStr = v[2:]
	case strings.HasPrefix(v, "<="):
		op = "<="
		numStr = v[2:]
	case strings.HasPrefix(v, ">"):
		op = ">"
		numStr = v[1:]
	case strings.HasPrefix(v, "<"):
		op = "<"
		numStr = v[1:]
	}
	milli, ok := parseMajorToMilli(numStr)
	if !ok {
		return "", nil, false
	}
	if prefixCond != "" {
		return fmt.Sprintf("(%s AND %s %s ?)", prefixCond, colExpr, op), []any{milli}, true
	}
	return fmt.Sprintf("(%s %s ?)", colExpr, op), []any{milli}, true
}

func buildDateFilterSQL(val string) (string, []any, bool) {
	v := strings.TrimSpace(val)
	if v == "" {
		return "", nil, false
	}
	if idx := strings.Index(v, ".."); idx >= 0 {
		lo := strings.TrimSpace(v[:idx])
		hi := strings.TrimSpace(v[idx+2:])
		if validateDateYMD(lo) && validateDateYMD(hi) {
			return "(t.date >= ? AND t.date <= ?)", []any{lo, hi}, true
		}
		if validateMonthYM(lo) == nil && validateMonthYM(hi) == nil {
			return "(substr(t.date, 1, 7) >= ? AND substr(t.date, 1, 7) <= ?)", []any{lo, hi}, true
		}
		return "", nil, false
	}

	op := "="
	dateStr := v
	switch {
	case strings.HasPrefix(v, ">="):
		op = ">="
		dateStr = v[2:]
	case strings.HasPrefix(v, "<="):
		op = "<="
		dateStr = v[2:]
	case strings.HasPrefix(v, ">"):
		op = ">"
		dateStr = v[1:]
	case strings.HasPrefix(v, "<"):
		op = "<"
		dateStr = v[1:]
	}
	dateStr = strings.TrimSpace(dateStr)
	if validateDateYMD(dateStr) {
		return fmt.Sprintf("(t.date %s ?)", op), []any{dateStr}, true
	}
	if validateMonthYM(dateStr) == nil {
		return fmt.Sprintf("(substr(t.date, 1, 7) %s ?)", op), []any{dateStr}, true
	}
	return "", nil, false
}

// parseTransactionSearch parses a supercharged search string into parameterized SQL predicates
// (for structured timeframe/column/amount filters) plus bare free-text terms.
func parseTransactionSearch(raw string) parsedTxSearch {
	tokens := tokenizeSearchQuery(raw)
	var out parsedTxSearch

	addClause := func(negated bool, sqlExpr string, args ...any) {
		if negated {
			out.sqlClauses = append(out.sqlClauses, "NOT ("+sqlExpr+")")
		} else {
			out.sqlClauses = append(out.sqlClauses, sqlExpr)
		}
		out.sqlArgs = append(out.sqlArgs, args...)
	}

	for _, tok := range tokens {
		if tok.key == "" {
			out.bareTerms = append(out.bareTerms, tok.val)
			continue
		}
		switch tok.key {
		case "month":
			if sqlExpr, args, ok := buildDateFilterSQL(tok.val); ok {
				addClause(tok.negated, sqlExpr, args...)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "from":
			if validateMonthYM(tok.val) == nil {
				addClause(tok.negated, "substr(t.date, 1, 7) >= ?", tok.val)
			} else if validateDateYMD(tok.val) {
				addClause(tok.negated, "t.date >= ?", tok.val)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "to":
			if validateMonthYM(tok.val) == nil {
				addClause(tok.negated, "substr(t.date, 1, 7) <= ?", tok.val)
			} else if validateDateYMD(tok.val) {
				addClause(tok.negated, "t.date <= ?", tok.val)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "date":
			if sqlExpr, args, ok := buildDateFilterSQL(tok.val); ok {
				addClause(tok.negated, sqlExpr, args...)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "payee":
			if isBlankKeyword(tok.val) {
				addClause(tok.negated, "(COALESCE(p.name, '') = '' AND NOT EXISTS (SELECT 1 FROM sub_transactions st LEFT JOIN payees sp ON sp.id = st.payee_id WHERE st.transaction_id = t.id AND COALESCE(sp.name, '') != ''))")
			} else {
				like := escapeLikePattern(tok.val)
				addClause(tok.negated, `(lower(COALESCE(p.name, '')) LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM sub_transactions st LEFT JOIN payees sp ON sp.id = st.payee_id WHERE st.transaction_id = t.id AND lower(COALESCE(sp.name, '')) LIKE ? ESCAPE '\'))`, like, like)
			}
		case "category", "cat":
			if isBlankKeyword(tok.val) {
				addClause(tok.negated, "((t.category_id = '' AND t.transfer_account_id = '') OR (t.category_id = '"+CatSplit+"' AND EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND st.category_id = '' AND st.transfer_account_id = '')))")
			} else {
				like := escapeLikePattern(tok.val)
				addClause(tok.negated, `(lower(CASE t.category_id WHEN '`+CatImmediateIncome+`' THEN 'income: available this month' WHEN '`+CatDeferredIncome+`' THEN 'income: available next month' ELSE COALESCE(c.name, '') END) LIKE ? ESCAPE '\' OR lower(COALESCE(mc.name, '')) LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM sub_transactions st LEFT JOIN categories sc ON sc.id = st.category_id LEFT JOIN master_categories smc ON smc.id = sc.master_category_id WHERE st.transaction_id = t.id AND (lower(CASE st.category_id WHEN '`+CatImmediateIncome+`' THEN 'income: available this month' WHEN '`+CatDeferredIncome+`' THEN 'income: available next month' ELSE COALESCE(sc.name, '') END) LIKE ? ESCAPE '\' OR lower(COALESCE(smc.name, '')) LIKE ? ESCAPE '\')))`, like, like, like, like)
			}
		case "memo":
			if isBlankKeyword(tok.val) {
				addClause(tok.negated, "(t.memo = '' AND NOT EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND st.memo != ''))")
			} else {
				like := escapeLikePattern(tok.val)
				addClause(tok.negated, `(lower(t.memo) LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND lower(st.memo) LIKE ? ESCAPE '\'))`, like, like)
			}
		case "account", "acct":
			if isBlankKeyword(tok.val) {
				addClause(tok.negated, "COALESCE(a.name, '') = ''")
			} else {
				like := escapeLikePattern(tok.val)
				addClause(tok.negated, `lower(COALESCE(a.name, '')) LIKE ? ESCAPE '\'`, like)
			}
		case "status":
			st := strings.ToLower(strings.TrimSpace(tok.val))
			switch st {
			case "cleared", "c":
				addClause(tok.negated, "lower(t.cleared) = ?", "cleared")
			case "uncleared", "u", "open":
				addClause(tok.negated, "lower(t.cleared) = ?", "uncleared")
			case "reconciled", "r":
				addClause(tok.negated, "lower(t.cleared) = ?", "reconciled")
			default:
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "flag":
			fv := strings.ToLower(strings.TrimSpace(tok.val))
			switch fv {
			case "none", "blank", "empty", "unflagged":
				addClause(tok.negated, "(t.flag = '' AND NOT EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND st.flag != ''))")
			case "any", "flagged", "*":
				addClause(tok.negated, "(t.flag != '' OR EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND st.flag != ''))")
			case "red", "orange", "yellow", "green", "blue", "purple":
				addClause(tok.negated, "(lower(t.flag) = ? OR EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id AND lower(st.flag) = ?))", fv, fv)
			default:
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "is":
			switch strings.ToLower(strings.TrimSpace(tok.val)) {
			case "needscategory", "uncategorized":
				addClause(tok.negated, "(COALESCE(pos.on_budget, 0) = 1 AND t.category_id = '' AND NOT EXISTS (SELECT 1 FROM sub_transactions st WHERE st.transaction_id = t.id) AND ((t.transfer_position_id = '' AND t.transfer_account_id = '' AND t.transfer_transaction_id = '' AND NOT EXISTS (SELECT 1 FROM assets ast2 WHERE ast2.id = pos.asset_id AND ast2.kind = 'security')) OR EXISTS (SELECT 1 FROM positions tpos2 WHERE tpos2.id = t.transfer_position_id AND tpos2.on_budget = 0)))")
			default:
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "outflow":
			if sqlExpr, args, ok := buildAmountFilterSQL("(-("+txAmountMilliSQLExpr+"))", "("+txAmountMilliSQLExpr+") < 0", tok.val); ok {
				addClause(tok.negated, sqlExpr, args...)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "inflow":
			if sqlExpr, args, ok := buildAmountFilterSQL("("+txAmountMilliSQLExpr+")", "("+txAmountMilliSQLExpr+") > 0", tok.val); ok {
				addClause(tok.negated, sqlExpr, args...)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		case "amount":
			// If explicitly negative (e.g. amount:-50), match signed amount; otherwise match magnitude ABS(amount).
			if strings.HasPrefix(tok.val, "-") && !strings.Contains(tok.val, "..") {
				if sqlExpr, args, ok := buildAmountFilterSQL("("+txAmountMilliSQLExpr+")", "", tok.val); ok {
					addClause(tok.negated, sqlExpr, args...)
				} else {
					out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
				}
			} else if sqlExpr, args, ok := buildAmountFilterSQL("ABS("+txAmountMilliSQLExpr+")", "", tok.val); ok {
				addClause(tok.negated, sqlExpr, args...)
			} else {
				out.bareTerms = append(out.bareTerms, tok.key+":"+tok.val)
			}
		}
	}
	return out
}

const txAmountMilliSQLExpr = `CAST(t.amount_int AS REAL) * CASE t.amount_scale WHEN 0 THEN 1000.0 WHEN 1 THEN 100.0 WHEN 2 THEN 10.0 WHEN 3 THEN 1.0 WHEN 4 THEN 0.1 WHEN 5 THEN 0.01 WHEN 6 THEN 0.001 WHEN 7 THEN 0.0001 WHEN 8 THEN 0.00001 WHEN 9 THEN 1e-6 WHEN 10 THEN 1e-7 WHEN 11 THEN 1e-8 WHEN 12 THEN 1e-9 WHEN 13 THEN 1e-10 WHEN 14 THEN 1e-11 WHEN 15 THEN 1e-12 WHEN 16 THEN 1e-13 WHEN 17 THEN 1e-14 WHEN 18 THEN 1e-15 WHEN 19 THEN 1e-16 WHEN 20 THEN 1e-17 WHEN 21 THEN 1e-18 WHEN 22 THEN 1e-19 WHEN 23 THEN 1e-20 WHEN 24 THEN 1e-21 ELSE 0.0 END`

func bareTermSQLClause(term string) (string, []any) {
	like := escapeLikePattern(term)
	clause := `(
		lower(COALESCE(p.name, '')) LIKE ? ESCAPE '\'
		OR lower(t.memo) LIKE ? ESCAPE '\'
		OR lower(CASE t.category_id WHEN '` + CatImmediateIncome + `' THEN 'income: available this month' WHEN '` + CatDeferredIncome + `' THEN 'income: available next month' ELSE COALESCE(c.name, '') END) LIKE ? ESCAPE '\'
		OR lower(COALESCE(mc.name, '')) LIKE ? ESCAPE '\'
		OR lower(a.name) LIKE ? ESCAPE '\'
		OR t.date LIKE ? ESCAPE '\'
		OR printf('%.2f', abs(` + txAmountMilliSQLExpr + `) / 1000.0) LIKE ? ESCAPE '\'
		OR EXISTS (
			SELECT 1 FROM sub_transactions st
			LEFT JOIN categories sc ON sc.id = st.category_id
			LEFT JOIN master_categories smc ON smc.id = sc.master_category_id
			LEFT JOIN payees sp ON sp.id = st.payee_id
			WHERE st.transaction_id = t.id
			  AND (
				lower(st.memo) LIKE ? ESCAPE '\'
				OR lower(CASE st.category_id WHEN '` + CatImmediateIncome + `' THEN 'income: available this month' WHEN '` + CatDeferredIncome + `' THEN 'income: available next month' ELSE COALESCE(sc.name, '') END) LIKE ? ESCAPE '\'
				OR lower(COALESCE(smc.name, '')) LIKE ? ESCAPE '\'
				OR lower(COALESCE(sp.name, '')) LIKE ? ESCAPE '\'
			  )
		)
	)`
	return clause, []any{like, like, like, like, like, like, like, like, like, like, like}
}

// fuzzyMatchAllTerms returns true if every bare search term matches the candidate haystack
// via substring, ordered word subsequence (e.g. "flr" -> "flor"), or bounded Levenshtein typo distance
// (e.g. "grocries" -> "groceries").
func fuzzyMatchAllTerms(haystack string, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	lowerHay := strings.ToLower(haystack)
	words := splitSearchWords(lowerHay)
	for _, rawTerm := range terms {
		term := strings.ToLower(strings.TrimSpace(rawTerm))
		if term == "" {
			continue
		}
		if strings.Contains(lowerHay, term) {
			continue
		}
		if !fuzzyMatchTermWords(term, words) {
			return false
		}
	}
	return true
}

func splitSearchWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func fuzzyMatchTermWords(term string, words []string) bool {
	termRunes := []rune(term)
	tLen := len(termRunes)
	if tLen == 0 {
		return true
	}
	maxDist := 0
	if tLen >= 6 {
		maxDist = 2
	} else if tLen >= 3 {
		maxDist = 1
	}

	for _, w := range words {
		wRunes := []rune(w)
		if tLen >= 2 && isRuneSubsequence(termRunes, wRunes) {
			return true
		}
		if maxDist > 0 {
			diff := len(wRunes) - tLen
			if diff < 0 {
				diff = -diff
			}
			if diff <= maxDist && levenshteinBounded(termRunes, wRunes, maxDist) <= maxDist {
				return true
			}
		}
	}
	return false
}

func isRuneSubsequence(needle, hay []rune) bool {
	if len(needle) == 0 || len(needle) > len(hay) {
		return false
	}
	// Require first rune to match the start of the word to avoid noisy mid-word false positives.
	if needle[0] != hay[0] {
		return false
	}
	ni := 0
	for hi := 0; hi < len(hay) && ni < len(needle); hi++ {
		if hay[hi] == needle[ni] {
			ni++
		}
	}
	return ni == len(needle)
}

func levenshteinBounded(a, b []rune, limit int) int {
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
		rowMin := curr[0]
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			v := del
			if ins < v {
				v = ins
			}
			if sub < v {
				v = sub
			}
			curr[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > limit {
			return limit + 1
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}
