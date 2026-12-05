package vault

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGetReportCustomMonthRangesAndAvailableMonths(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "report-range.huey.db"), "rep-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Reports", "USD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	mc, _ := v.CreateMasterCategory(bud.ID, "Living")
	catFood, _ := v.CreateCategory(bud.ID, mc.ID, "Food")

	// Seed 4 months: 2026-01..2026-04
	for _, entry := range []struct {
		date   string
		amount int64
		catID  string
	}{
		{"2026-01-10", 1000_000, CatImmediateIncome},
		{"2026-01-15", -100_000, catFood.ID},
		{"2026-02-10", 2000_000, CatImmediateIncome},
		{"2026-02-15", -200_000, catFood.ID},
		{"2026-03-10", 3000_000, CatImmediateIncome},
		{"2026-03-15", -300_000, catFood.ID},
		{"2026-04-10", 4000_000, CatImmediateIncome},
		{"2026-04-15", -400_000, catFood.ID},
	} {
		if _, err := v.SaveTransaction(SaveTransactionRequest{
			BudgetID: bud.ID, AccountID: acc.ID, Date: entry.date,
			Amount: entry.amount, PayeeName: "P", CategoryID: entry.catID, Cleared: "Cleared",
		}); err != nil {
			t.Fatalf("SaveTransaction %s: %v", entry.date, err)
		}
	}

	// Custom inclusive range: 2026-02..2026-03 -> income 5000, expense 500
	rep, err := v.GetReport(bud.ID, "2026-02..2026-03", "")
	if err != nil {
		t.Fatalf("GetReport 2026-02..2026-03: %v", err)
	}
	if rep.StartMonth != "2026-02" || rep.EndMonth != "2026-03" {
		t.Fatalf("range = %s..%s, want 2026-02..2026-03", rep.StartMonth, rep.EndMonth)
	}
	if rep.TotalIncome != 5000_000 || rep.TotalExpense != 500_000 {
		t.Fatalf("income=%d expense=%d, want 5000000 / 500000", rep.TotalIncome, rep.TotalExpense)
	}
	if len(rep.AvailableMonths) != 4 || rep.AvailableMonths[0] != "2026-04" || rep.AvailableMonths[3] != "2026-01" {
		t.Fatalf("AvailableMonths = %v, want [2026-04 2026-03 2026-02 2026-01]", rep.AvailableMonths)
	}

	// Single-month range: 2026-02..2026-02
	rep1, err := v.GetReport(bud.ID, "2026-02..2026-02", "")
	if err != nil {
		t.Fatalf("GetReport single month: %v", err)
	}
	if rep1.TotalIncome != 2000_000 || rep1.TotalExpense != 200_000 {
		t.Fatalf("single month income=%d expense=%d, want 2000000 / 200000", rep1.TotalIncome, rep1.TotalExpense)
	}

	// Preset shorthands ("6m", "all")
	rep6m, err := v.GetReport(bud.ID, "6m", "")
	if err != nil || rep6m.EndMonth != "2026-04" || rep6m.StartMonth != "2025-11" {
		t.Fatalf("6m report: err=%v range=%s..%s", err, rep6m.StartMonth, rep6m.EndMonth)
	}
	repAll, err := v.GetReport(bud.ID, "all", "")
	if err != nil || repAll.StartMonth != "2026-01" || repAll.EndMonth != "2026-04" || repAll.TotalIncome != 10000_000 {
		t.Fatalf("all report: err=%v range=%s..%s inc=%d", err, repAll.StartMonth, repAll.EndMonth, repAll.TotalIncome)
	}

	// Invalid ranges must be rejected
	for _, bad := range []string{"2026-04..2026-01", "1800-01..2026-01", "bad..2026-01", "2026-01..2250-01"} {
		if _, err := v.GetReport(bud.ID, bad, ""); err == nil {
			t.Fatalf("expected error for invalid report range %q", bad)
		}
	}
}

func TestSuperchargedListTransactionsSearch(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "search.huey.db"), "search-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, _ := v.CreateBudget("Search", "USD", false)
	accChk, _ := v.CreateAccount(bud.ID, "Main Checking", "Checking", "USD", true, 0)
	accCard, _ := v.CreateAccount(bud.ID, "Travel Card", "CreditCard", "USD", true, 0)

	mcLiving, _ := v.CreateMasterCategory(bud.ID, "Everyday Living")
	mcTransport, _ := v.CreateMasterCategory(bud.ID, "Transport")
	catGroceries, _ := v.CreateCategory(bud.ID, mcLiving.ID, "Groceries")
	catDining, _ := v.CreateCategory(bud.ID, mcLiving.ID, "Dining")
	catRides, _ := v.CreateCategory(bud.ID, mcTransport.ID, "Rideshare")

	txs := []SaveTransactionRequest{
		{BudgetID: bud.ID, AccountID: accCard.ID, Date: "2026-01-12", Amount: -45_000, PayeeName: "Flor Patisserie", CategoryID: catDining.ID, Memo: "birthday cake", Cleared: "Cleared"},
		{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-02-05", Amount: -120_000, PayeeName: "Whole Foods", CategoryID: catGroceries.ID, Memo: "weekly groceries", Cleared: "Reconciled"},
		{BudgetID: bud.ID, AccountID: accCard.ID, Date: "2026-02-14", Amount: -25_000, PayeeName: "Uber", CategoryID: catRides.ID, Memo: "airport ride", Cleared: "Uncleared"},
		{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-03-01", Amount: 350_000, PayeeName: "Freelance Client", CategoryID: CatImmediateIncome, Memo: "", Cleared: "Cleared"},
		{BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-03-10", Amount: -60_000, PayeeName: "", CategoryID: "", Memo: "", Cleared: "Uncleared"},
	}
	for _, req := range txs {
		if _, err := v.SaveTransaction(req); err != nil {
			t.Fatalf("SaveTransaction %+v: %v", req, err)
		}
	}

	assertCount := func(query string, want int) *TransactionListResult {
		t.Helper()
		res, err := v.ListTransactions(bud.ID, "", query, "", 50, 0)
		if err != nil {
			t.Fatalf("ListTransactions(%q): %v", query, err)
		}
		if res.TotalCount != want || len(res.Transactions) != want {
			t.Fatalf("ListTransactions(%q): got %d (total %d), want %d", query, len(res.Transactions), res.TotalCount, want)
		}
		return res
	}

	// Timeframe operators
	assertCount("month:2026-02", 2)
	assertCount("from:2026-01 to:2026-02", 3)
	assertCount("date:2026-02-14", 1)
	assertCount("date:2026-03", 2)
	assertCount("date:>2026-02-10", 3)
	assertCount("date:<2026-02-10", 2)
	assertCount("date:2026-01-12..2026-02-14", 3)

	// Column filters + quotes + blank + negation + master category group match
	rFlor := assertCount(`payee:"Flor Patisserie"`, 1)
	if rFlor.Transactions[0].PayeeName != "Flor Patisserie" {
		t.Fatalf("unexpected payee: %+v", rFlor.Transactions[0])
	}
	assertCount("-payee:Uber", 4)
	assertCount("payee:none", 1)
	assertCount("payee:<blank>", 1)
	assertCount("category:Groceries", 1)
	assertCount(`category:"Everyday Living"`, 2) // matches master category group!
	assertCount("category:none", 1)
	assertCount("-category:Rideshare", 4)
	assertCount("memo:birthday", 1)
	assertCount("memo:none", 2)
	assertCount("account:Travel", 2)
	assertCount("-account:Travel", 3)
	assertCount("status:cleared", 2)
	assertCount("status:reconciled", 1)
	assertCount("-status:uncleared", 3)

	// Amount operators (outflow, inflow, amount)
	assertCount("outflow:45", 1)
	assertCount("outflow:>50", 2)     // 120, 60
	assertCount("outflow:>=60", 2)    // 120, 60
	assertCount("outflow:<50", 2)     // 45, 25
	assertCount("outflow:20..50", 2)  // 45, 25
	assertCount("inflow:100..500", 1) // 350
	assertCount("inflow:>400", 0)
	assertCount("amount:>100", 2)  // -120, +350
	assertCount("-outflow:>50", 3) // excludes 120 and 60

	// Fuzzy free-text search: ordered subsequence ("flr pat") & typo tolerance ("grocries")
	rFuzzy1 := assertCount("flr pat", 1)
	if rFuzzy1.Transactions[0].PayeeName != "Flor Patisserie" {
		t.Fatalf("fuzzy 'flr pat' got %q, want Flor Patisserie", rFuzzy1.Transactions[0].PayeeName)
	}
	rFuzzy2 := assertCount("grocries", 1)
	if rFuzzy2.Transactions[0].PayeeName != "Whole Foods" {
		t.Fatalf("fuzzy 'grocries' got %q, want Whole Foods", rFuzzy2.Transactions[0].PayeeName)
	}
	// Combined structured filter + fuzzy text
	assertCount("from:2026-01 to:2026-01 flr pat", 1)
	assertCount("from:2026-02 to:2026-03 flr pat", 0)

	// SQL injection safety
	assertCount(`payee:"'; DROP TABLE transactions; --"`, 0)
	assertCount("", 5) // table completely intact
}

func TestSearchEdgeCasesQuotesTransfersIncomeAliases(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "search-edge.huey.db"), "search-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("SearchEdge", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	accChk, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount checking: %v", err)
	}
	accSav, err := v.CreateAccount(bud.ID, "Savings", "Savings", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount savings: %v", err)
	}
	mc, err := v.CreateMasterCategory(bud.ID, "Everyday")
	if err != nil {
		t.Fatalf("CreateMasterCategory: %v", err)
	}
	catGroc, err := v.CreateCategory(bud.ID, mc.ID, "Groceries")
	if err != nil {
		t.Fatalf("CreateCategory: %v", err)
	}

	// 1. Quoted payee containing escaped double-quotes and backslashes
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-01-10", Amount: -15_000,
		PayeeName: `Foo "Bar" \ Cafe`, CategoryID: catGroc.ID, Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("save quoted payee tx: %v", err)
	}

	// 2. Same-budget transfer (category_id == "" and transfer_account_id != "") -> must NOT match category:none
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, TransferAccountID: accSav.ID, Date: "2026-01-15", Amount: -100_000,
		Cleared: "Reconciled",
	}); err != nil {
		t.Fatalf("save transfer tx: %v", err)
	}

	// 3. Uncategorized top-level transaction -> must match category:none
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-02-05", Amount: -20_000,
		PayeeName: "Mystery Shop", CategoryID: "", Cleared: "Uncleared",
	}); err != nil {
		t.Fatalf("save uncategorized tx: %v", err)
	}

	// 4. Split transaction with one uncategorized non-transfer sub-transaction -> must match category:none
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-02-10", Amount: -40_000,
		PayeeName: "Split Store", CategoryID: CatSplit, Cleared: "Uncleared",
		SubTransactions: []SubTransaction{
			{CategoryID: catGroc.ID, Amount: -25_000, Memo: "Food"},
			{CategoryID: "", Amount: -15_000, Memo: "Uncat line"},
		},
	}); err != nil {
		t.Fatalf("save split uncat tx: %v", err)
	}

	// 5. Synthetic income transactions (Immediate + Deferred)
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accChk.ID, Date: "2026-03-01", Amount: 2000_000,
		PayeeName: "Employer", CategoryID: CatImmediateIncome, Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("save immediate income tx: %v", err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accSav.ID, Date: "2026-03-15", Amount: 500_000,
		PayeeName: "Bonus", CategoryID: CatDeferredIncome, Cleared: "Reconciled",
	}); err != nil {
		t.Fatalf("save deferred income tx: %v", err)
	}

	assertCount := func(q string, want int) *TransactionListResult {
		t.Helper()
		res, err := v.ListTransactions(bud.ID, "", q, "", 100, 0)
		if err != nil {
			t.Fatalf("ListTransactions(%q) err: %v", q, err)
		}
		if res.TotalCount != want {
			t.Fatalf("ListTransactions(%q) TotalCount=%d, want %d", q, res.TotalCount, want)
		}
		return res
	}

	// Escaped quotes & backslashes in quoted token
	resQuote := assertCount(`payee:"Foo \"Bar\" \\ Cafe"`, 1)
	if resQuote.Transactions[0].PayeeName != `Foo "Bar" \ Cafe` {
		t.Fatalf("escaped quote match got %q", resQuote.Transactions[0].PayeeName)
	}

	// category:none excludes both transfer legs and matches top-level uncategorized + split with uncategorized sub-tx
	assertCount("category:none", 2)
	assertCount("cat:none", 2)

	// category:Income matches both synthetic income categories; specific phrases narrow it down
	assertCount("category:Income", 2)
	assertCount(`cat:"Available This Month"`, 1)
	assertCount(`cat:"Next Month"`, 1)

	// Aliases: cat:, acct:, month: range/operators, status: c/u/open/r
	assertCount("cat:Groceries", 2) // Foo Bar Cafe + Split Store
	assertCount("acct:Savings", 2)  // Transfer leg + Bonus
	assertCount("month:2026-01..2026-02", 5)
	assertCount("month:>=2026-03", 2)
	assertCount("month:<2026-02", 3) // Foo Bar Cafe + 2 transfer legs
	assertCount("status:c", 2)
	assertCount("status:u", 3) // Mystery Shop + Split Store + counterparty transfer leg
	assertCount("status:open", 3)
	assertCount("status:r", 2) // Initiating transfer leg + Bonus
}

// FuzzSearchQueryParser verifies that arbitrary search strings never panic, always produce
// properly parameterized SQL (matching '?' placeholder count == len(sqlArgs)), and execute
// safely against SQLite without SQL syntax errors or SQL injection.
func FuzzSearchQueryParser(f *testing.F) {
	seeds := []string{
		"",
		`payee:"Flor Patisserie" outflow:>20 -status:r`,
		`payee:"Foo \"Bar\" \\ Cafe" cat:none`,
		`date:2026-01-01..2026-12-31 amount:10..500`,
		`payee:"'; DROP TABLE transactions; --" OR 1=1`,
		`-month:>=2026-01 from:bad to:9999-99-99`,
		`"unclosed quote \`,
		`:::::: ----- """'''''`,
		"flr pat grocries \x00 \xff",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	dir := f.TempDir()
	v, err := Create(filepath.Join(dir, "fuzz-search.huey.db"), "fuzz-pass-1234")
	if err != nil {
		f.Fatalf("Create: %v", err)
	}
	f.Cleanup(func() { _ = v.Close() })
	bud, _ := v.CreateBudget("FuzzSearch", "USD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	_, _ = v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, Date: "2026-04-01", Amount: -25_000,
		PayeeName: "Flor Patisserie", Memo: "cake", Cleared: "Cleared",
	})

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 2048 {
			raw = raw[:2048]
		}
		toks := tokenizeSearchQuery(raw)
		if len(toks) > len(raw)+1 {
			t.Fatalf("token count %d exceeded input length %d", len(toks), len(raw))
		}
		parsed := parseTransactionSearch(raw)
		placeholders := 0
		for _, c := range parsed.sqlClauses {
			placeholders += strings.Count(c, "?")
		}
		if placeholders != len(parsed.sqlArgs) {
			t.Fatalf("SQL placeholder mismatch for %q: %d '?' vs %d args", raw, placeholders, len(parsed.sqlArgs))
		}
		for _, term := range parsed.bareTerms {
			clause, args := bareTermSQLClause(term)
			if strings.Count(clause, "?") != len(args) {
				t.Fatalf("bareTermSQLClause placeholder mismatch for %q", term)
			}
		}
		_ = fuzzyMatchAllTerms("Flor Patisserie cake Groceries Checking 2026-04-01", parsed.bareTerms)

		// Execute end-to-end against SQLite: must never error or mutate table.
		res, err := v.ListTransactions(bud.ID, "", raw, "", 20, 0)
		if err != nil {
			t.Fatalf("ListTransactions(%q) returned SQL error: %v", raw, err)
		}
		if res.TotalCount < 0 || res.TotalCount > 1 {
			t.Fatalf("unexpected TotalCount=%d for 1-row vault on query %q", res.TotalCount, raw)
		}
	})
}
