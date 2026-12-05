package ynab4

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"huey/internal/vault"
)

func TestVectorClockParsingAndComparison(t *testing.T) {
	a := ParseVectorClock("A-12169,B-2567,C-11")
	b := ParseVectorClock("A-12169,B-2567,C-11,D-57")
	c := ParseVectorClock("A-12170,B-2560,C-11")

	if !b.Dominates(a) {
		t.Fatal("expected b to dominate a")
	}
	if a.Dominates(b) {
		t.Fatal("a must not dominate b")
	}
	if a.Dominates(a) {
		t.Fatal("clock must not strictly dominate itself")
	}
	if c.Dominates(a) || a.Dominates(c) {
		t.Fatal("a and c are concurrent; neither should dominate the other")
	}
	if !c.HasNewerThan(a) {
		t.Fatal("c has A-12170 > A-12169, expected HasNewerThan=true")
	}
	if a.HasNewerThan(b) {
		t.Fatal("a has nothing newer than b")
	}
	if CompareVectorClocks(b, a) != 1 || CompareVectorClocks(a, b) != -1 {
		t.Fatal("CompareVectorClocks dominance mismatch")
	}

	// Malformed tokens safely ignored
	messy := ParseVectorClock("A-10,bad,B--5,C-notanumber,D-20,A-5")
	if messy["A"] != 10 || messy["D"] != 20 || len(messy) != 2 {
		t.Fatalf("unexpected messy vector clock parse: %+v", messy)
	}
}

func TestCurrencyInferenceAndBundleName(t *testing.T) {
	cases := []struct {
		iso, loc, bundle string
		want             string
	}{
		{"EUR", "de_CH", "CHF~1234.ynab4", "EUR"},
		{"", "de_CH", "Personal~1234.ynab4", "CHF"},
		{"", "zh_SG", "SGD~1C965156.ynab4", "SGD"},
		{"", "en_SG", "MyBudget~ABCD.ynab4", "SGD"},
		{"", "en_US", "USD~588D69C3.ynab4", "USD"},
		{"", "en-GB", "UK~1111.ynab4", "GBP"},
		{"", "", "CHF~DEFA788F.ynab4", "CHF"},
		{"", "", "My Unknown Budget~9999.ynab4", "USD"},
	}
	for _, tc := range cases {
		if got := InferCurrencyCode(tc.iso, tc.loc, tc.bundle); got != tc.want {
			t.Errorf("InferCurrencyCode(%q,%q,%q) = %q, want %q", tc.iso, tc.loc, tc.bundle, got, tc.want)
		}
	}
	if got := BundleDisplayName("/tmp/CHF~DEFA788F.ynab4"); got != "CHF" {
		t.Fatalf("BundleDisplayName = %q, want CHF", got)
	}
	if got := BundleDisplayName("/tmp/Family Budget~1234ABCD.ynab4"); got != "Family Budget" {
		t.Fatalf("BundleDisplayName = %q, want 'Family Budget'", got)
	}
}

func TestYDiffReplayCausalOrderingAndTombstones(t *testing.T) {
	yfull := []byte(`{
		"fileMetaData": {"currentKnowledge": "A-10,B-5", "budgetDataVersion": "4.2"},
		"budgetMetaData": {"entityId": "A2", "entityVersion": "A-1", "currencyLocale": "de_CH", "dateLocale": "de_CH", "currencyISOSymbol": null},
		"accounts": [
			{"entityId": "acc-1", "entityVersion": "A-2", "accountName": "UBS Checking", "accountType": "Checking", "onBudget": true, "sortableIndex": 1000},
			{"entityId": "acc-del", "entityVersion": "A-3", "accountName": "Old Account", "accountType": "Checking", "onBudget": true, "sortableIndex": 2000}
		],
		"masterCategories": [
			{"entityId": "mc-1", "entityVersion": "A-4", "name": "Living", "type": "OUTFLOW", "sortableIndex": 1000, "subCategories": [
				{"entityId": "cat-1", "entityVersion": "A-5", "masterCategoryId": "mc-1", "name": "Groceries", "sortableIndex": 1000},
				{"entityId": "cat-2", "entityVersion": "A-6", "masterCategoryId": "mc-1", "name": "Dining", "sortableIndex": 2000}
			]}
		],
		"payees": [
			{"entityId": "p-1", "entityVersion": "A-7", "name": "Migros"}
		],
		"monthlyBudgets": [
			{"entityId": "MB/2026-10", "entityVersion": "A-8", "month": "2026-10-01", "monthlySubCategoryBudgets": [
				{"entityId": "MCB/2026-10/cat-1", "entityVersion": "A-8", "parentMonthlyBudgetId": "MB/2026-10", "categoryId": "cat-1", "budgeted": 500.00}
			]}
		],
		"transactions": [
			{"entityId": "tx-1", "entityVersion": "A-9", "accountId": "acc-1", "date": "2026-10-05", "amount": -50.25, "payeeId": "p-1", "categoryId": "cat-1", "cleared": "Cleared"},
			{"entityId": "tx-del", "entityVersion": "A-10", "accountId": "acc-1", "date": "2026-10-06", "amount": -99.00, "payeeId": "p-1", "categoryId": "cat-1", "cleared": "Uncleared"}
		]
	}`)

	// Stale ydiff already included in A-10,B-5 (MUST be skipped even though it has an old amount!)
	staleDiff := []byte(`{
		"startVersion": "A-8,B-5",
		"endVersion": "A-9,B-5",
		"publishTime": "2026-10-05T10:00:00",
		"items": [
			{"entityType": "transaction", "entityId": "tx-1", "entityVersion": "A-9", "accountId": "acc-1", "date": "2026-10-05", "amount": -9999.00, "payeeId": "p-1", "categoryId": "cat-1", "cleared": "Uncleared"}
		]
	}`)

	// Newer diff #2 (delivered out of order before #1!): updates tx-1 to -75.50 at B-7, tombstones tx-del, adds split tx-split
	newerDiff2 := []byte(`{
		"startVersion": "A-11,B-6",
		"endVersion": "A-11,B-8",
		"publishTime": "2026-10-08T10:00:00",
		"items": [
			{"entityType": "transaction", "entityId": "tx-1", "entityVersion": "B-7", "accountId": "acc-1", "date": "2026-10-05", "amount": -75.50, "payeeId": "p-1", "categoryId": "cat-1", "cleared": "Reconciled"},
			{"entityType": "transaction", "entityId": "tx-del", "entityVersion": "B-8", "accountId": "acc-1", "isTombstone": true},
			{"entityType": "account", "entityId": "acc-del", "entityVersion": "B-8", "isTombstone": true},
			{"entityType": "transaction", "entityId": "tx-split", "entityVersion": "B-8", "accountId": "acc-1", "date": "2026-10-08", "amount": -100.00, "payeeId": "p-1", "categoryId": "Category/__Split__", "cleared": "Cleared"},
			{"entityType": "subTransaction", "entityId": "st-1", "entityVersion": "B-8", "parentTransactionId": "tx-split", "categoryId": "cat-1", "amount": -60.00, "memo": "food"},
			{"entityType": "subTransaction", "entityId": "st-2", "entityVersion": "B-8", "parentTransactionId": "tx-split", "categoryId": "cat-2", "amount": -40.00, "memo": "coffee"},
			{"entityType": "subTransaction", "entityId": "st-orphan", "entityVersion": "B-8", "parentTransactionId": "tx-nonexistent", "categoryId": "cat-1", "amount": -10.00}
		]
	}`)

	// Newer diff #1: updates tx-1 to -60.00 at A-11 (causally older than B-7!) and updates monthlyCategoryBudget to 650.00 Confined
	newerDiff1 := []byte(`{
		"startVersion": "A-10,B-5",
		"endVersion": "A-11,B-6",
		"publishTime": "2026-10-07T10:00:00",
		"items": [
			{"entityType": "transaction", "entityId": "tx-1", "entityVersion": "A-11", "accountId": "acc-1", "date": "2026-10-05", "amount": -60.00, "payeeId": "p-1", "categoryId": "cat-1", "cleared": "Cleared"},
			{"entityType": "monthlyCategoryBudget", "entityId": "MCB/2026-10/cat-1", "entityVersion": "A-11", "parentMonthlyBudgetId": "MB/2026-10", "categoryId": "cat-1", "budgeted": 650.00, "overspendingHandling": "Confined"}
		]
	}`)

	// Pass out of order: stale, diff2, diff1
	parsed, err := ParseYFullWithDiffsJSON(yfull, [][]byte{staleDiff, newerDiff2, newerDiff1}, "CHF~TEST.ynab4")
	if err != nil {
		t.Fatalf("ParseYFullWithDiffsJSON failed: %v", err)
	}
	if parsed.YDiffsReplayed != 2 {
		t.Fatalf("YDiffsReplayed = %d, want 2 (stale skipped)", parsed.YDiffsReplayed)
	}
	if len(parsed.Accounts) != 1 || parsed.Accounts[0].EntityID != "acc-1" {
		t.Fatalf("expected 1 active account after tombstone, got %+v", parsed.Accounts)
	}
	if len(parsed.Transactions) != 2 {
		t.Fatalf("expected 2 active transactions (tx-1 + tx-split), got %d: %+v", len(parsed.Transactions), parsed.Transactions)
	}
	txByID := make(map[string]Transaction)
	for _, tx := range parsed.Transactions {
		txByID[tx.EntityID] = tx
	}
	if txByID["tx-1"].Amount != -75_500 || txByID["tx-1"].Cleared != "Reconciled" {
		t.Fatalf("tx-1 did not converge to causal winner B-7: got %+v", txByID["tx-1"])
	}
	if len(txByID["tx-split"].SubTransactions) != 2 {
		t.Fatalf("tx-split expected 2 sub-transactions, got %+v", txByID["tx-split"].SubTransactions)
	}
	if len(parsed.MonthlyBudgets) != 1 || parsed.MonthlyBudgets[0].Budgeted != 650_000 || parsed.MonthlyBudgets[0].OverspendingHandling != "Confined" || parsed.MonthlyBudgets[0].Month != "2026-10" {
		t.Fatalf("unexpected monthly budgets after ydiff replay: %+v", parsed.MonthlyBudgets)
	}

	// Import into real encrypted vault and confirm zero FK errors (orphan subTx safely ignored)
	v, err := vault.Create(filepath.Join(t.TempDir(), "replay.huey.db"), "pass1234")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	bud, err := ImportParsed(v, parsed, "")
	if err != nil {
		t.Fatalf("ImportParsed failed: %v", err)
	}
	mv, err := v.GetBudgetMonth(bud.ID, "2026-10")
	if err != nil {
		t.Fatal(err)
	}
	if mv.TotalBudgeted != 650_000 {
		t.Fatalf("imported TotalBudgeted = %d, want 650000", mv.TotalBudgeted)
	}
	// Total activity = -75.50 (cat-1) + -60.00 (cat-1 split) + -40.00 (cat-2 split) = -175.50
	if mv.TotalActivity != -175_500 {
		t.Fatalf("imported TotalActivity = %d, want -175500", mv.TotalActivity)
	}
}

func TestChaosMalformedYNAB4Bundles(t *testing.T) {
	// 1. Missing Budget.ymeta
	emptyDir := filepath.Join(t.TempDir(), "Empty~1.ynab4")
	_ = os.MkdirAll(emptyDir, 0o700)
	if _, err := ParseBundle(emptyDir); !errors.Is(err, ErrMissingYMeta) {
		t.Fatalf("missing ymeta: want ErrMissingYMeta, got %v", err)
	}

	// 2. Path traversal in Budget.ymeta
	travDir := filepath.Join(t.TempDir(), "Trav~2.ynab4")
	_ = os.MkdirAll(travDir, 0o700)
	_ = os.WriteFile(filepath.Join(travDir, "Budget.ymeta"), []byte(`{"relativeDataFolderName":"../../etc"}`), 0o600)
	if _, err := ParseBundle(travDir); !errors.Is(err, ErrUnsafeBundle) {
		t.Fatalf("path traversal: want ErrUnsafeBundle, got %v", err)
	}

	// 3. Missing Budget.yfull
	noFullDir := filepath.Join(t.TempDir(), "NoFull~3.ynab4")
	_ = os.MkdirAll(filepath.Join(noFullDir, "data1", "devices"), 0o700)
	_ = os.WriteFile(filepath.Join(noFullDir, "Budget.ymeta"), []byte(`{"relativeDataFolderName":"data1"}`), 0o600)
	if _, err := ParseBundle(noFullDir); !errors.Is(err, ErrMissingYFull) {
		t.Fatalf("missing yfull: want ErrMissingYFull, got %v", err)
	}

	// 4. Corrupt Budget.yfull JSON
	badFullDir := filepath.Join(t.TempDir(), "BadFull~4.ynab4")
	devDir := filepath.Join(badFullDir, "data1", "DEV-UUID-1")
	_ = os.MkdirAll(devDir, 0o700)
	_ = os.WriteFile(filepath.Join(badFullDir, "Budget.ymeta"), []byte(`{"relativeDataFolderName":"data1"}`), 0o600)
	_ = os.WriteFile(filepath.Join(devDir, "Budget.yfull"), []byte(`{not valid json`), 0o600)
	if _, err := ParseBundle(badFullDir); !errors.Is(err, ErrCorruptYFull) {
		t.Fatalf("corrupt yfull: want ErrCorruptYFull, got %v", err)
	}

	// 5. Corrupt newer .ydiff JSON
	badDiffDir := filepath.Join(t.TempDir(), "BadDiff~5.ynab4")
	devDir2 := filepath.Join(badDiffDir, "data1", "DEV-UUID-1")
	_ = os.MkdirAll(devDir2, 0o700)
	_ = os.WriteFile(filepath.Join(badDiffDir, "Budget.ymeta"), []byte(`{"relativeDataFolderName":"data1"}`), 0o600)
	_ = os.WriteFile(filepath.Join(devDir2, "Budget.yfull"), []byte(`{"fileMetaData":{"currentKnowledge":"A-1"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(devDir2, "A-1_A-2.ydiff"), []byte(`{"items": [broken`), 0o600)
	if _, err := ParseBundle(badDiffDir); !errors.Is(err, ErrCorruptYDiff) {
		t.Fatalf("corrupt ydiff: want ErrCorruptYDiff, got %v", err)
	}
}

func TestIntegrationImportAllRealYNAB4Bundles(t *testing.T) {
	ynabDir := filepath.Join("..", "..", "YNAB")
	if st, err := os.Stat(ynabDir); err != nil || !st.IsDir() {
		t.Skip("./YNAB sample directory not present")
	}
	absYNAB, err := filepath.Abs(ynabDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(EnvYNABDir, absYNAB)
	detected := DetectBundles(nil)
	if len(detected) < 3 {
		t.Fatalf("expected >= 3 real YNAB4 bundles (CHF, SGD, USD), got %d: %+v", len(detected), detected)
	}

	// Verify ScanFolder on parent directory returns all 3 bundles, single bundle returns [1], tilde expansion works, and empty dir errors.
	scannedParent, err := ScanFolder(absYNAB, nil)
	if err != nil || len(scannedParent) != len(detected) {
		t.Fatalf("ScanFolder(parent) = %d err=%v, want %d", len(scannedParent), err, len(detected))
	}
	if home, herr := os.UserHomeDir(); herr == nil && strings.HasPrefix(absYNAB, home+string(os.PathSeparator)) {
		tildePath := "~" + strings.TrimPrefix(absYNAB, home)
		scannedTilde, terr := ScanFolder(tildePath, nil)
		if terr != nil || len(scannedTilde) != len(detected) {
			t.Fatalf("ScanFolder(%q) = %d err=%v, want %d", tildePath, len(scannedTilde), terr, len(detected))
		}
	}
	scannedSingle, err := ScanFolder(detected[0].Path, nil)
	if err != nil || len(scannedSingle) != 1 || scannedSingle[0].Path != detected[0].Path {
		t.Fatalf("ScanFolder(single) = %+v err=%v", scannedSingle, err)
	}
	if _, err := ScanFolder(t.TempDir(), nil); err == nil {
		t.Fatal("expected ScanFolder on empty dir to return error")
	}

	expectedCurrencies := map[string]bool{"CHF": false, "SGD": false, "USD": false}
	for _, d := range detected {
		if d.AccountCount <= 0 || d.CategoryCount <= 0 || d.TransactionCount <= 0 {
			t.Fatalf("detected bundle %s has zero counts: %+v", d.Name, d)
		}
		if d.AlreadyImported {
			t.Fatalf("bundle %s should not be marked AlreadyImported yet", d.Name)
		}
		if _, ok := expectedCurrencies[d.CurrencyCode]; ok {
			expectedCurrencies[d.CurrencyCode] = true
		}
	}
	for cc, seen := range expectedCurrencies {
		if !seen {
			t.Fatalf("expected real YNAB4 bundle with currency %s to be detected", cc)
		}
	}

	// Merge ALL 3 real YNAB4 budgets (CHF, SGD, USD) into ONE unified multi-currency budget inside one encrypted vault!
	tmpDir := t.TempDir()
	vaultPath := filepath.Join(tmpDir, "real-ynab-integration.huey.db")
	v, err := vault.Create(vaultPath, "zurich-integration-2026")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}

	var sensitiveSampleNames []string
	var totalExpectedAccounts, totalExpectedTxs int
	expectedAccByKey := make(map[string]int64) // currency|accountName -> expected native balance sum
	expectedCurrenciesImported := make(map[string]int)
	var unifiedBudget *vault.Budget

	for _, d := range detected {
		parsed, err := ParseBundle(d.Path)
		if err != nil {
			t.Fatalf("ParseBundle(%s) failed: %v", d.Name, err)
		}

		accNameByID := make(map[string]string, len(parsed.Accounts))
		for _, a := range parsed.Accounts {
			accNameByID[a.EntityID] = a.Name
			expectedCurrenciesImported[parsed.CurrencyCode]++
			if len(a.Name) >= 6 && len(sensitiveSampleNames) < 5 {
				sensitiveSampleNames = append(sensitiveSampleNames, a.Name)
			}
		}
		for _, tx := range parsed.Transactions {
			key := parsed.CurrencyCode + "|" + accNameByID[tx.AccountID]
			expectedAccByKey[key] += tx.Amount
		}
		totalExpectedAccounts += len(parsed.Accounts)
		totalExpectedTxs += len(parsed.Transactions)

		bud, err := ImportBundle(v, d.Path, "")
		if err != nil {
			t.Fatalf("ImportBundle(%s) failed: %v", d.Name, err)
		}
		if unifiedBudget != nil && bud.ID != unifiedBudget.ID {
			t.Fatalf("expected all YNAB4 bundles to merge into single unified budget (%s), got new budget %s", unifiedBudget.ID, bud.ID)
		}
		unifiedBudget = bud
	}

	if unifiedBudget == nil {
		t.Fatal("expected unified budget after imports")
	}
	if unifiedBudget.AccountCount != totalExpectedAccounts {
		t.Fatalf("unified AccountCount = %d, want %d", unifiedBudget.AccountCount, totalExpectedAccounts)
	}
	if unifiedBudget.TransactionCount != totalExpectedTxs {
		t.Fatalf("unified TransactionCount = %d, want %d", unifiedBudget.TransactionCount, totalExpectedTxs)
	}

	// Reconcile native account balances & currency tags across all merged CHF/SGD/USD accounts!
	accs, err := v.ListAccounts(unifiedBudget.ID)
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(accs) != totalExpectedAccounts {
		t.Fatalf("SQLite accounts = %d, want %d", len(accs), totalExpectedAccounts)
	}
	actualAccByKey := make(map[string]int64)
	actualCurrencyCounts := make(map[string]int)
	for _, a := range accs {
		actualAccByKey[a.CurrencyCode+"|"+a.Name] += a.Balance
		actualCurrencyCounts[a.CurrencyCode]++
	}
	for cc, wantN := range expectedCurrenciesImported {
		if actualCurrencyCounts[cc] != wantN {
			t.Fatalf("currency %s account count = %d, want %d", cc, actualCurrencyCounts[cc], wantN)
		}
	}
	for key, wantBal := range expectedAccByKey {
		if actualAccByKey[key] != wantBal {
			t.Fatalf("account %q native balance = %d, want %d", key, actualAccByKey[key], wantBal)
		}
	}

	// Verify GetBudgetMonth & GetReport on unified multi-currency budget
	mv, err := v.GetBudgetMonth(unifiedBudget.ID, unifiedBudget.LatestMonth)
	if err != nil {
		t.Fatalf("GetBudgetMonth(%s): %v", unifiedBudget.LatestMonth, err)
	}
	if len(mv.Groups) == 0 {
		t.Fatal("GetBudgetMonth returned 0 category groups")
	}
	rep, err := v.GetReport(unifiedBudget.ID, "all", "")
	if err != nil {
		t.Fatalf("GetReport(all): %v", err)
	}
	if rep.StartMonth > "2016-12" {
		t.Fatalf("GetReport(all) StartMonth = %q, expected historical 2015/2016 start", rep.StartMonth)
	}
	if len(rep.NetWorthTrends) < 100 {
		t.Fatalf("GetReport(all) NetWorthTrends len = %d, expected >= 100 months", len(rep.NetWorthTrends))
	}
	if lastNW := rep.NetWorthTrends[len(rep.NetWorthTrends)-1].NetWorth; lastNW != rep.NetWorth {
		t.Fatalf("GetReport(all) final NetWorthTrends=%d != rep.NetWorth=%d", lastNW, rep.NetWorth)
	}
	for _, item := range rep.CategorySpending {
		if item.Percentage < 0 || item.Percentage > 100 {
			t.Fatalf("CategorySpending %q out of range: %.1f%%", item.Name, item.Percentage)
		}
	}
	for _, item := range rep.TopPayees {
		if item.Percentage < 0 || item.Percentage > 100 {
			t.Fatalf("TopPayees %q out of range: %.1f%%", item.Name, item.Percentage)
		}
	}

	// Verify ListImportedYNABSources + DetectBundles flags ALL 3 bundles as AlreadyImported=true.
	importedPaths, err := v.ListImportedYNABSources()
	if err != nil {
		t.Fatal(err)
	}
	reDetected := DetectBundles(importedPaths)
	for _, d := range reDetected {
		if !d.AlreadyImported {
			t.Fatalf("bundle %s should be marked AlreadyImported=true after unified merge", d.Name)
		}
	}

	if err := v.Close(); err != nil {
		t.Fatalf("Close vault: %v", err)
	}

	// Disk encryption check: ZERO SQLite magic and ZERO plaintext account names on disk!
	rawDisk, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(rawDisk, []byte("SQLite format 3\x00")) {
		t.Fatal("vault file on disk starts with plaintext SQLite header!")
	}
	for _, needle := range sensitiveSampleNames {
		if bytes.Contains(rawDisk, []byte(needle)) {
			t.Fatalf("plaintext YNAB4 account name leaked to encrypted vault on disk!")
		}
	}

	// Re-open encrypted vault and confirm the unified multi-currency budget & all transactions survive.
	v2, err := vault.Open(vaultPath, "zurich-integration-2026")
	if err != nil {
		t.Fatalf("reopen vault failed: %v", err)
	}
	defer v2.Close()

	budgets, err := v2.ListBudgets()
	if err != nil {
		t.Fatal(err)
	}
	if len(budgets) != 1 {
		t.Fatalf("reopened unified budget count = %d, want 1", len(budgets))
	}
	if budgets[0].TransactionCount != totalExpectedTxs || budgets[0].AccountCount != totalExpectedAccounts {
		t.Fatalf("reopened unified budget counts = (%d txs, %d accs), want (%d, %d)",
			budgets[0].TransactionCount, budgets[0].AccountCount, totalExpectedTxs, totalExpectedAccounts)
	}
}

func TestM7RealYNAB4MultiCurrencyImportLiveFXAndMergeUSPortfolio(t *testing.T) {
	ynabDir := filepath.Join("..", "..", "YNAB")
	if st, err := os.Stat(ynabDir); err != nil || !st.IsDir() {
		t.Skip("./YNAB sample directory not present")
	}
	absYNAB, err := filepath.Abs(ynabDir)
	if err != nil {
		t.Fatal(err)
	}

	// Import in SGD -> USD -> CHF order (SGD Base Currency, matching user's exact setup in #77!)
	sgdPath := filepath.Join(absYNAB, "SGD~1C965156.ynab4")
	usdPath := filepath.Join(absYNAB, "USD~588D69C3.ynab4")
	chfPath := filepath.Join(absYNAB, "CHF~DEFA788F.ynab4")

	v, err := vault.Create(filepath.Join(t.TempDir(), "m7-real-ynab.huey.db"), "m7-zurich-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	var bud *vault.Budget
	for _, p := range []string{sgdPath, usdPath, chfPath} {
		bud, err = ImportBundle(v, p, "")
		if err != nil {
			t.Fatalf("ImportBundle(%s) failed: %v", filepath.Base(p), err)
		}
	}
	if bud.CurrencyCode != "SGD" {
		t.Fatalf("expected SGD Base Currency, got %q", bud.CurrencyCode)
	}

	// 1. Verify Nov 2026 TBB ≈ 0.00 SGD and Dec 2026 / Jan 2027 TBB ≈ +19,326.69 SGD (NOT -28,985 / -9,659!)
	mNov, err := v.GetBudgetMonth(bud.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	mDec, err := v.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	mJan, err := v.GetBudgetMonth(bud.ID, "2027-01")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Real YNAB4 merged TBBs: Nov=%.2f SGD, Dec=%.2f SGD, Jan=%.2f SGD",
		float64(mNov.ToBeBudgeted)/1000, float64(mDec.ToBeBudgeted)/1000, float64(mJan.ToBeBudgeted)/1000)
	// Allow <= 2.00 SGD cumulative 10-year 1-cent FX discretization variance across ~24k multi-currency txs.
	if mNov.ToBeBudgeted < -2_000 || mNov.ToBeBudgeted > 2_000 {
		t.Fatalf("Nov 2026 TBB = %.2f SGD, want ~0.00 SGD (within ±2.00)", float64(mNov.ToBeBudgeted)/1000)
	}
	if mJan.ToBeBudgeted < 19_324_000 || mJan.ToBeBudgeted > 19_330_000 {
		t.Fatalf("Jan 2027 TBB = %.2f SGD, want ~19326.69 SGD", float64(mJan.ToBeBudgeted)/1000)
	}
	// Verify zero sub-cent -0.00 dust on any category across Nov/Dec/Jan.
	for _, mv := range []*vault.BudgetMonthView{mNov, mDec, mJan} {
		for _, g := range mv.Groups {
			for _, c := range g.Categories {
				if c.Available > -5 && c.Available < 0 {
					t.Fatalf("found -0.00 dust on %s (%s): Available=%d", c.Name, mv.Month, c.Available)
				}
			}
		}
	}

	// 2. Live FX change MUST NOT shift historical Nov/Dec/Jan TBB by even 1 milliunit!
	if err := v.SetFXRate("USD", 1.22); err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("CHF", 1.65); err != nil {
		t.Fatal(err)
	}
	mNovAfterFX, err := v.GetBudgetMonth(bud.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	mJanAfterFX, err := v.GetBudgetMonth(bud.ID, "2027-01")
	if err != nil {
		t.Fatal(err)
	}
	if mNovAfterFX.ToBeBudgeted != mNov.ToBeBudgeted || mJanAfterFX.ToBeBudgeted != mJan.ToBeBudgeted {
		t.Fatalf("Live FX shifted real YNAB4 budgets! Nov: %d->%d, Jan: %d->%d",
			mNov.ToBeBudgeted, mNovAfterFX.ToBeBudgeted, mJan.ToBeBudgeted, mJanAfterFX.ToBeBudgeted)
	}
	if mJanAfterFX.NetWorth == mJan.NetWorth {
		t.Fatal("expected live NetWorth to update after dramatic USD/CHF FX shift")
	}

	// 3. Merge real USD "US Portfolio" into SGD "To Be Invested" -> TBB and combined Available MUST stay 100% IDENTICAL!
	var usPortfolioID, toBeInvestedID string
	var usAvailBefore, sgAvailBefore int64
	for _, g := range mJanAfterFX.Groups {
		for _, c := range g.Categories {
			if c.Name == "US Portfolio" {
				usPortfolioID = c.CategoryID
				usAvailBefore = c.Available
			}
			if c.Name == "To Be Invested" {
				toBeInvestedID = c.CategoryID
				sgAvailBefore = c.Available
			}
		}
	}
	if usPortfolioID == "" || toBeInvestedID == "" {
		t.Fatalf("could not locate US Portfolio (%q) and To Be Invested (%q)", usPortfolioID, toBeInvestedID)
	}

	if err := v.MergeCategories(bud.ID, usPortfolioID, toBeInvestedID); err != nil {
		t.Fatalf("MergeCategories(US Portfolio -> To Be Invested) failed: %v", err)
	}

	mNovAfterMerge, err := v.GetBudgetMonth(bud.ID, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	mJanAfterMerge, err := v.GetBudgetMonth(bud.ID, "2027-01")
	if err != nil {
		t.Fatal(err)
	}
	if mNovAfterMerge.ToBeBudgeted != mNovAfterFX.ToBeBudgeted {
		t.Fatalf("MergeCategories(US Portfolio -> To Be Invested) shifted Nov TBB: %d -> %d",
			mNovAfterFX.ToBeBudgeted, mNovAfterMerge.ToBeBudgeted)
	}
	if mJanAfterMerge.ToBeBudgeted != mJanAfterFX.ToBeBudgeted {
		t.Fatalf("MergeCategories(US Portfolio -> To Be Invested) shifted Jan TBB: %d -> %d",
			mJanAfterFX.ToBeBudgeted, mJanAfterMerge.ToBeBudgeted)
	}
	var sgAvailAfter int64
	for _, g := range mJanAfterMerge.Groups {
		for _, c := range g.Categories {
			if c.CategoryID == toBeInvestedID {
				sgAvailAfter = c.Available
			}
		}
	}
	if sgAvailAfter != usAvailBefore+sgAvailBefore {
		t.Fatalf("merged To Be Invested Available = %d, want %d (%d + %d)",
			sgAvailAfter, usAvailBefore+sgAvailBefore, usAvailBefore, sgAvailBefore)
	}
}

func FuzzLegacyVectorClock(f *testing.F) {
	f.Add("A-12169,B-2567,C-11", "A-12169,B-2567,C-11,D-57", "2019-12-01", "de_CH", "CHF~DEFA788F.ynab4")
	f.Add("", "A-0", "MB/2026-10", "zh_SG", "SGD~1C965156.ynab4")
	f.Add("A-9223372036854775807,B-9223372036854775807", "A--1,B-abc", "MCB/2024-03/abc", "en-GB", "test")

	f.Fuzz(func(t *testing.T, s1, s2, monthStr, locale, bundle string) {
		vc1 := ParseVectorClock(s1)
		vc2 := ParseVectorClock(s2)

		// Irreflexivity: a clock never strictly dominates itself.
		if vc1.Dominates(vc1) {
			t.Fatalf("clock %v dominates itself", vc1)
		}
		// Asymmetry: vc1 and vc2 cannot mutually dominate each other.
		if vc1.Dominates(vc2) && vc2.Dominates(vc1) {
			t.Fatalf("mutual dominance between %v and %v", vc1, vc2)
		}
		// Antisymmetry of CompareVectorClocks.
		c12 := CompareVectorClocks(vc1, vc2)
		c21 := CompareVectorClocks(vc2, vc1)
		if c12 != -c21 {
			t.Fatalf("CompareVectorClocks not antisymmetric: (%d, %d)", c12, c21)
		}
		_ = vc1.Total()
		_ = vc1.HasNewerThan(vc2)

		if ym := NormalizeMonth(monthStr); ym != "" && len(ym) != 7 {
			t.Fatalf("NormalizeMonth(%q) returned non-YYYY-MM %q", monthStr, ym)
		}
		cc := InferCurrencyCode("", locale, bundle)
		if len(cc) != 3 {
			t.Fatalf("InferCurrencyCode returned non-3-char code %q", cc)
		}
	})
}

func FuzzLegacyParseJSON(f *testing.F) {
	f.Add([]byte(`{"fileMetaData":{"currentKnowledge":"A-1"},"accounts":[{"entityId":"a1","accountName":"Chk","onBudget":true}],"transactions":[{"entityId":"t1","accountId":"a1","date":"2026-01-01","amount":-12.34}]}`),
		[]byte(`{"startVersion":"A-1","endVersion":"A-2","items":[{"entityType":"transaction","entityId":"t1","entityVersion":"A-2","accountId":"a1","date":"2026-01-01","amount":-56.78}]}`))
	f.Add([]byte(`{}`), []byte(`{}`))
	f.Add([]byte(`not-json`), []byte(`{"items":[null,123,"str"]}`))

	f.Fuzz(func(t *testing.T, yfullBytes, ydiffBytes []byte) {
		// Must never panic on arbitrary input.
		if pb, err := ParseYFullJSON(yfullBytes, "Fuzz~1.ynab4"); err == nil && pb != nil {
			if len(pb.CurrencyCode) != 3 {
				t.Fatalf("invalid currency code %q", pb.CurrencyCode)
			}
			for _, mb := range pb.MonthlyBudgets {
				if len(mb.Month) != 7 {
					t.Fatalf("invalid normalized month %q", mb.Month)
				}
			}
		}
		_, _ = ParseYFullWithDiffsJSON(yfullBytes, [][]byte{ydiffBytes}, "Fuzz~1.ynab4")
	})
}
