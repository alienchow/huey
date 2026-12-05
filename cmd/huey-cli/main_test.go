package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"huey/internal/vault"
)

func runCLI(t *testing.T, args []string, stdin string) (int, cliEnvelope, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := run(args, strings.NewReader(stdin), &out, &errBuf)
	raw := out.String()
	var env cliEnvelope
	_ = json.Unmarshal([]byte(raw), &env)
	return code, env, raw
}

func TestHueyCLIEndToEndAllCommands(t *testing.T) {
	tmpDir := t.TempDir()
	appDir := filepath.Join(tmpDir, "appdata")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUEY_DATA_DIR", appDir)
	t.Setenv("HUEY_PASSPHRASE", "cli-secret-2026")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	vp := filepath.Join(appDir, "personal.huey.db")
	v, err := vault.Create(vp, "cli-secret-2026")
	if err != nil {
		t.Fatal(err)
	}
	bud, err := v.CreateBudget("Unified SGD", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	_ = v.Close()

	// 0. Help & exit code checks
	if code, _, raw := runCLI(t, []string{"--help"}, ""); code != exitOK || !strings.Contains(raw, "huey-cli") {
		t.Fatalf("--help failed: code=%d raw=%q", code, raw)
	}
	if code, env, _ := runCLI(t, []string{"unknown-cmd"}, ""); code != exitUsage || env.OK {
		t.Fatalf("unknown cmd should return exit 2: code=%d env=%+v", code, env)
	}

	// 1. Auto-detect single vault in HUEY_DATA_DIR + --pretty + status
	code, env, raw := runCLI(t, []string{"--pretty", "status"}, "")
	if code != exitOK || !env.OK || !strings.Contains(raw, "\n  ") {
		t.Fatalf("status failed: code=%d env=%+v raw=%q", code, env, raw)
	}

	// 2. --passphrase-stdin works cleanly without env var
	t.Setenv("HUEY_PASSPHRASE", "")
	code, env, _ = runCLI(t, []string{"--vault", vp, "--passphrase-stdin", "accounts", "list"}, "cli-secret-2026\n")
	if code != exitOK || !env.OK {
		t.Fatalf("--passphrase-stdin accounts list failed: code=%d env=%+v", code, env)
	}
	t.Setenv("HUEY_PASSPHRASE", "cli-secret-2026")

	// Wrong passphrase returns exitRuntime (1)
	t.Setenv("HUEY_PASSPHRASE", "wrong-pass")
	if code, env, _ := runCLI(t, []string{"--vault", vp, "status"}, ""); code != exitRuntime || env.OK {
		t.Fatalf("wrong pass should exit 1: code=%d env=%+v", code, env)
	}
	t.Setenv("HUEY_PASSPHRASE", "cli-secret-2026")

	// 3. accounts create & update
	code, env, _ = runCLI(t, []string{"--vault", vp, "accounts", "create", "--name", "IBKR USD", "--type", "InvestmentAccount", "--currency", "USD", "--on-budget=false", "--starting-balance", "10000"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("accounts create failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "accounts", "create", "--name", "DBS SGD", "--type", "Checking", "--currency", "SGD", "--on-budget=true", "--starting-balance", "5000"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("accounts create SGD failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "accounts", "update", "--account", "DBS SGD", "--name", "DBS Multiplier"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("accounts update failed: code=%d env=%+v", code, env)
	}

	// 4. categories create, list, merge, hide
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "create", "--name", "CLI Group"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories create group failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "create", "--group", "CLI Group", "--name", "Coffee"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories create cat1 failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "create", "--group", "CLI Group", "--name", "Tea"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories create cat2 failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "merge", "--source", "Tea", "--target", "Coffee"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories merge failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "hide", "--category", "Coffee"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories hide failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "hide", "--category", "Coffee", "--unhide"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories unhide failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "create", "--name", "Target Group"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories create Target Group failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "move", "--category", "Coffee", "--master", "Target Group"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories move failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "categories", "hide", "--master", "CLI Group", "--hidden=true"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories hide --master failed: code=%d env=%+v", code, env)
	}

	// 5. transactions add, update, clear, set-fx, list (--uncategorized/--month), import-json, delete
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "add", "--account", "IBKR USD", "--date", "2026-12-01", "--amount", "-100.00", "--payee", "Broker Fee", "--category", "Coffee", "--memo", "wire fee"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions add failed: code=%d env=%+v", code, env)
	}
	rawTx, _ := json.Marshal(env.Data)
	var addedTx vault.Transaction
	_ = json.Unmarshal(rawTx, &addedTx)

	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "set-fx", "--id", addedTx.ID, "--rate", "1.32"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions set-fx failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "clear", "--id", addedTx.ID, "--status", "Cleared"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions clear failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "update", "--id", addedTx.ID, "--memo", "updated memo"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions update failed: code=%d env=%+v", code, env)
	}

	// import-json via stdin '-'
	batchJSON := `[
		{"account":"DBS Multiplier","date":"2026-12-02","amount":-25.50,"payee":"Grab","memo":"uncat ride"},
		{"account":"DBS Multiplier","date":"2026-12-03","amount":"-12.40","payee":"Kopi","category":"Coffee"}
	]`
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "import-json", "-"}, batchJSON)
	if code != exitOK || !env.OK {
		t.Fatalf("transactions import-json failed: code=%d env=%+v", code, env)
	}

	// list --uncategorized --month 2026-12
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "list", "--account", "DBS Multiplier", "--month", "2026-12", "--uncategorized", "--limit", "20"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions list --uncategorized failed: code=%d env=%+v", code, env)
	}
	rawList, _ := json.Marshal(env.Data)
	var txList vault.TransactionListResult
	_ = json.Unmarshal(rawList, &txList)
	if txList.TotalCount != 1 || txList.Transactions[0].PayeeName != "Grab" {
		t.Fatalf("expected 1 uncategorized tx 'Grab', got %+v", txList)
	}

	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "delete", "--id", addedTx.ID}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions delete failed: code=%d env=%+v", code, env)
	}

	// 6. budget set (--amount & --delta), budget show, budget zero-out (--dry-run & live)
	code, env, _ = runCLI(t, []string{"--vault", vp, "budget", "set", "--month", "2026-12", "--category", "Coffee", "--amount", "200.00"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("budget set --amount failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "budget", "set", "--month", "2026-12", "--category", "Coffee", "--delta", "50.25"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("budget set --delta failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "budget", "zero-out", "--month", "2026-12", "--dry-run"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("budget zero-out --dry-run failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "budget", "zero-out", "--month", "2026-12"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("budget zero-out failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "budget", "show", "--month", "2026-12"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("budget show failed: code=%d env=%+v", code, env)
	}
	rawMV, _ := json.Marshal(env.Data)
	var mv vault.BudgetMonthView
	_ = json.Unmarshal(rawMV, &mv)
	if mv.TotalBudgeted != 0 {
		t.Fatalf("expected TotalBudgeted == 0 after zero-out, got %d", mv.TotalBudgeted)
	}

	// 7. allocation set-holding (units × unit-price + sync-balance), set-targets (formula), show, delete-holding
	code, env, _ = runCLI(t, []string{
		"--vault", vp, "allocation", "set-holding",
		"--account", "IBKR USD", "--name", "Vanguard FTSE All-World", "--ticker", "VWRA",
		"--asset-class", "Global Equities", "--currency", "USD",
		"--units", "10900", "--unit-price", "142.50",
	}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("allocation set-holding failed: code=%d env=%+v", code, env)
	}
	rawH, _ := json.Marshal(env.Data)
	var holding vault.InvestmentHolding
	_ = json.Unmarshal(rawH, &holding)
	if holding.Units != 10900 || holding.UnitPriceMinor != 14250 || holding.ValueMinor != 155_325_000 {
		t.Fatalf("unexpected holding from CLI: %+v", holding)
	}

	code, env, _ = runCLI(t, []string{
		"--vault", vp, "allocation", "set-targets",
		"--age", "35", "--rule", "formula",
		"--formula", "Global Equities=110 - age",
		"--formula", "Real Estate / REITs=0",
		"--formula", "Alternatives=0",
	}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("allocation set-targets failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "allocation", "show", "--new-cash", "5000"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("allocation show failed: code=%d env=%+v", code, env)
	}
	rawAlloc, _ := json.Marshal(env.Data)
	var allocView vault.AssetAllocationView
	_ = json.Unmarshal(rawAlloc, &allocView)
	if allocView.TargetSumBps != 10000 || allocView.NewCashMinor != 500_000 {
		t.Fatalf("unexpected allocation view: targetSum=%d newCash=%d", allocView.TargetSumBps, allocView.NewCashMinor)
	}

	code, env, _ = runCLI(t, []string{"--vault", vp, "allocation", "delete-holding", "--id", holding.ID}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("allocation delete-holding failed: code=%d env=%+v", code, env)
	}

	// 8. fx set, list, refresh (with mock provider)
	code, env, _ = runCLI(t, []string{"--vault", vp, "fx", "set", "--currency", "USD", "--rate", "1.34"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("fx set failed: code=%d env=%+v", code, env)
	}
	fxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":"success","base_code":"SGD","rates":{"SGD":1,"USD":0.75,"CHF":0.66}}`))
	}))
	defer fxSrv.Close()
	t.Setenv(vault.EnvDisableLiveFX, "")
	t.Setenv(vault.EnvFXAPIURL, fxSrv.URL+"/latest/%s")
	code, env, _ = runCLI(t, []string{"--vault", vp, "fx", "refresh"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("fx refresh failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "fx", "list"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("fx list failed: code=%d env=%+v", code, env)
	}
	_ = bud
}

func TestConcurrentCLISubprocessAndDataVersion(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "concurrent.huey.db")
	pass := "concurrent-2026"

	// Build real huey-cli binary into tmpDir to prove genuine cross-process encrypted SQLite concurrency!
	cliBin := filepath.Join(tmpDir, "huey-cli")
	buildCmd := exec.Command("go", "build", "-o", cliBin, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build huey-cli failed: %v\n%s", err, string(out))
	}

	desktopVault, err := vault.Create(vp, pass)
	if err != nil {
		t.Fatal(err)
	}
	defer desktopVault.Close()

	bud, err := desktopVault.CreateBudget("Live Sync", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	accs, err := desktopVault.ListAccounts(bud.ID)
	if err != nil || len(accs) == 0 {
		t.Fatalf("ListAccounts: %v", err)
	}
	groups, err := desktopVault.ListCategoryGroups(bud.ID)
	if err != nil || len(groups) == 0 || len(groups[0].Categories) == 0 {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	catName := groups[0].Categories[0].Name

	ver0, err := desktopVault.DataVersion()
	if err != nil {
		t.Fatalf("DataVersion initial: %v", err)
	}

	runSubprocess := func(args ...string) {
		t.Helper()
		full := append([]string{"--vault", vp}, args...)
		cmd := exec.Command(cliBin, full...)
		cmd.Env = append(os.Environ(), "HUEY_PASSPHRASE="+pass, vault.EnvDisableLiveFX+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("huey-cli %v failed: %v\n%s", args, err, string(out))
		}
		var env cliEnvelope
		if jerr := json.Unmarshal(out, &env); jerr != nil || !env.OK {
			t.Fatalf("huey-cli %v non-ok JSON: %s", args, string(out))
		}
	}

	// 1. CLI subprocess writes transaction while desktopVault stays open!
	runSubprocess("transactions", "add", "--account", accs[0].Name, "--date", "2026-12-03", "--amount", "-88.50", "--payee", "CLI Merchant", "--category", catName)
	ver1, err := desktopVault.DataVersion()
	if err != nil {
		t.Fatal(err)
	}
	if ver1 <= ver0 {
		t.Fatalf("expected DataVersion to increment after CLI tx write: ver0=%d ver1=%d", ver0, ver1)
	}

	// 2. CLI subprocess updates monthly budget while desktopVault stays open!
	runSubprocess("budget", "set", "--month", "2026-12", "--category", catName, "--amount", "350.00")
	ver2, err := desktopVault.DataVersion()
	if err != nil {
		t.Fatal(err)
	}
	if ver2 <= ver1 {
		t.Fatalf("expected DataVersion to increment after CLI budget write: ver1=%d ver2=%d", ver1, ver2)
	}

	// 3. CLI subprocess adds holding with units & unit price while desktopVault stays open!
	runSubprocess("allocation", "set-holding", "--account", accs[0].Name, "--name", "Grab", "--ticker", "GRAB", "--asset-class", "Global Equities", "--currency", "USD", "--units", "2485", "--unit-price", "4.85")
	ver3, err := desktopVault.DataVersion()
	if err != nil {
		t.Fatal(err)
	}
	if ver3 <= ver2 {
		t.Fatalf("expected DataVersion to increment after CLI holding write: ver2=%d ver3=%d", ver2, ver3)
	}

	// 4. Desktop vault immediately reads all 3 CLI writes with zero SQLITE_BUSY!
	txRes, err := desktopVault.ListTransactions(bud.ID, accs[0].ID, "CLI Merchant", "", 10, 0)
	if err != nil || txRes.TotalCount != 1 || txRes.Transactions[0].Amount != -88_500 {
		t.Fatalf("desktopVault did not see CLI tx: res=%+v err=%v", txRes, err)
	}
	mv, err := desktopVault.GetBudgetMonth(bud.ID, "2026-12")
	if err != nil || mv.TotalBudgeted != 350_000 {
		t.Fatalf("desktopVault did not see CLI budget: TotalBudgeted=%d err=%v", mv.TotalBudgeted, err)
	}
	alloc, err := desktopVault.GetAssetAllocation(bud.ID, 0)
	if err != nil || len(alloc.Classes[0].Holdings) != 1 || alloc.Classes[0].Holdings[0].Units != 2485 {
		t.Fatalf("desktopVault did not see CLI holding: err=%v holdings=%+v", err, alloc.Classes[0].Holdings)
	}
}

func TestHueyCLIBeyond200TransactionsPaginationAndLookup(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "large-ledger.huey.db")
	pass := "large-ledger-2026"
	t.Setenv("HUEY_PASSPHRASE", pass)
	t.Setenv(vault.EnvDisableLiveFX, "1")

	v, err := vault.Create(vp, pass)
	if err != nil {
		t.Fatal(err)
	}
	bud, err := v.CreateBudget("Large Ledger", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(bud.ID, "Chase USD", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := v.ListCategoryGroups(bud.ID)
	if err != nil || len(groups) == 0 || len(groups[0].Categories) == 0 {
		t.Fatalf("ListCategoryGroups: %v", err)
	}
	catID := groups[0].Categories[0].ID

	// Seed oldest historical transaction (2025-01-10, uncategorized foreign USD tx) well beyond index 200.
	oldestTx, err := v.SaveTransaction(vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: usdAcc.ID, Date: "2025-01-10",
		Amount: -100_000, PayeeName: "Historical Vendor", Memo: "initial", Cleared: "Uncleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed a historical split transaction with one uncategorized leg beyond index 200.
	oldestSplit, err := v.SaveTransaction(vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: usdAcc.ID, Date: "2025-01-12",
		Amount: -50_000, PayeeName: "Historical Split", Cleared: "Uncleared",
		SubTransactions: []vault.SubTransaction{
			{CategoryID: catID, Amount: -30_000, Memo: "categorized leg"},
			{CategoryID: "", Amount: -20_000, Memo: "uncat leg"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed 260 newer transactions in 2026-12 so oldestTx & oldestSplit sit at index > 260!
	for i := 0; i < 260; i++ {
		if _, err := v.SaveTransaction(vault.SaveTransactionRequest{
			BudgetID: bud.ID, AccountID: usdAcc.ID, Date: "2026-12-03",
			Amount: -1_000, PayeeName: "Recent Coffee", CategoryID: catID, Cleared: "Cleared",
		}); err != nil {
			t.Fatalf("seed tx %d: %v", i, err)
		}
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. transactions list --month 2025-01 must find both historical txs beyond index 200!
	code, env, _ := runCLI(t, []string{"--vault", vp, "transactions", "list", "--month", "2025-01"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions list --month 2025-01 failed: code=%d env=%+v", code, env)
	}
	rawList, _ := json.Marshal(env.Data)
	var listRes vault.TransactionListResult
	_ = json.Unmarshal(rawList, &listRes)
	if listRes.TotalCount != 2 {
		t.Fatalf("list --month 2025-01 TotalCount = %d, want 2", listRes.TotalCount)
	}

	// 2. transactions list --uncategorized must find BOTH oldestTx AND oldestSplit (uncategorized split leg)!
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "list", "--uncategorized"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions list --uncategorized failed: code=%d env=%+v", code, env)
	}
	rawUncat, _ := json.Marshal(env.Data)
	var uncatRes vault.TransactionListResult
	_ = json.Unmarshal(rawUncat, &uncatRes)
	if uncatRes.TotalCount != 2 {
		t.Fatalf("list --uncategorized TotalCount = %d, want 2 (got %+v)", uncatRes.TotalCount, uncatRes.Transactions)
	}

	// 3. transactions update, set-fx, and clear --status on oldestTx (beyond index 200) must all succeed!
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "update", "--id", oldestTx.ID, "--memo", "updated-beyond-200"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions update beyond 200 failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "set-fx", "--id", oldestTx.ID, "--rate", "1.38"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions set-fx beyond 200 failed: code=%d env=%+v", code, env)
	}
	rawFX, _ := json.Marshal(env.Data)
	var fxTx vault.Transaction
	_ = json.Unmarshal(rawFX, &fxTx)
	if fxTx.Memo != "updated-beyond-200" || fxTx.BaseAmountMinor != -13800 {
		t.Fatalf("unexpected tx after update+set-fx beyond 200: %+v", fxTx)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "transactions", "clear", "--id", oldestSplit.ID, "--status", "Reconciled"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("transactions clear beyond 200 failed: code=%d env=%+v", code, env)
	}
}

func TestHueyCLIVaultCreateImportAndSetBase(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "fresh-ynab.huey.db")
	t.Setenv("HUEY_PASSPHRASE", "test-passphrase-123")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	// 1. vault create
	code, env, _ := runCLI(t, []string{"--vault", vp, "vault", "create"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("vault create failed: code=%d env=%+v", code, env)
	}

	// Unsupported import --type must return exitUsage (2)
	if code, env, _ := runCLI(t, []string{"--vault", vp, "import", "--type", "qif", "-f", "foo.qif"}, ""); code != exitUsage || env.OK {
		t.Fatalf("expected exit 2 for unsupported import type: code=%d env=%+v", code, env)
	}

	// 2. import --type ynab4 -f <bundle> (and test --files comma-separated dedupe/skip)
	chfBundle := filepath.Join("..", "..", "YNAB", "CHF~DEFA788F.ynab4")
	if _, err := os.Stat(chfBundle); err != nil {
		t.Skipf("skipping YNAB4 bundle test (%v)", err)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "import", "--type", "ynab4", "-f", chfBundle, "--name", "Unified"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("import --type ynab4 -f failed: code=%d env=%+v", code, env)
	}

	// Re-running import --type ynab4 --files <bundle> skips cleanly (no duplicate import)
	code, env, _ = runCLI(t, []string{"--vault", vp, "import", "--type", "ynab4", "--files", chfBundle}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("repeat import --files failed: code=%d env=%+v", code, env)
	}

	// 3. fx set-base --currency SGD
	code, env, _ = runCLI(t, []string{"--vault", vp, "fx", "set-base", "--currency", "SGD"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("fx set-base SGD failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "status"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("status after set-base failed: code=%d env=%+v", code, env)
	}
	raw, _ := json.Marshal(env.Data)
	if !strings.Contains(string(raw), `"currencyCode":"SGD"`) {
		t.Fatalf("expected SGD base currency in status, got %s", string(raw))
	}
}

func TestHueyCLIStarlarkParsersAndImport(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "starlark-cli.huey.db")
	t.Setenv("HUEY_PASSPHRASE", "star-pass-2026")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	code, env, _ := runCLI(t, []string{"--vault", vp, "vault", "create", "--budget-name", "Starlark", "--currency", "SGD", "--defaults"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("vault create failed: code=%d env=%+v", code, env)
	}

	starFile := filepath.Join(tmpDir, "bank.star")
	script := `def parse(content, meta):
    out = []
    for r in csv_parse_dicts(content):
        out.append({
            "date": parse_date(r["Date"]),
            "payee": r["Payee"],
            "amount": parse_amount(r["Amount"]),
            "memo": r["Memo"],
            "external_id": r["ID"],
        })
    return out
`
	if err := os.WriteFile(starFile, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	csvFile := filepath.Join(tmpDir, "export.csv")
	csvBody := "Date,Payee,Amount,Memo,ID\n2026-12-01,Toast Box,-5.40,Breakfast,TB1\n2026-12-02,NTUC,-42.10,Groceries,NT2\n"
	if err := os.WriteFile(csvFile, []byte(csvBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. parsers save & list (starter account created by --defaults is "Checking Account")
	code, env, _ = runCLI(t, []string{"--vault", vp, "accounts", "create", "--name", "DBS Main", "--currency", "SGD"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("accounts create failed: code=%d env=%+v", code, env)
	}
	code, env, _ = runCLI(t, []string{"--vault", vp, "parsers", "save", "--name", "DBS CSV", "--account", "DBS Main", "--file-types", "csv", "--script", starFile}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("parsers save failed: code=%d env=%+v", code, env)
	}
	rawP, _ := json.Marshal(env.Data)
	var savedP vault.ImportParser
	_ = json.Unmarshal(rawP, &savedP)

	code, env, _ = runCLI(t, []string{"--vault", vp, "parsers", "list"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("parsers list failed: code=%d env=%+v", code, env)
	}

	// 2. import --type starlark --dry-run
	code, env, _ = runCLI(t, []string{"--vault", vp, "import", "--type", "starlark", "--parser", "DBS CSV", "-f", csvFile, "--dry-run"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("import --type starlark --dry-run failed: code=%d env=%+v", code, env)
	}

	// 3. import --type starlark live (imports 2) + repeat with --skip-duplicates=true (skips 2!)
	code, env, _ = runCLI(t, []string{"--vault", vp, "import", "--type", "starlark", "--parser", "DBS CSV", "-f", csvFile, "--skip-duplicates=true"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("import --type starlark (1st) failed: code=%d env=%+v", code, env)
	}
	raw1, _ := json.Marshal(env.Data)
	if !strings.Contains(string(raw1), `"totalImported":2`) {
		t.Fatalf("expected totalImported:2, got %s", string(raw1))
	}

	code, env, _ = runCLI(t, []string{"--vault", vp, "import", "--type", "starlark", "--parser", starFile, "--account", "DBS Main", "-f", csvFile, "--skip-duplicates=true"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("import --type starlark (2nd, file path parser) failed: code=%d env=%+v", code, env)
	}
	raw2, _ := json.Marshal(env.Data)
	if !strings.Contains(string(raw2), `"totalImported":0`) || !strings.Contains(string(raw2), `"totalSkipped":2`) {
		t.Fatalf("expected 0 imported / 2 skipped on repeat, got %s", string(raw2))
	}

	// 4. parsers delete
	code, env, _ = runCLI(t, []string{"--vault", vp, "parsers", "delete", "--id", savedP.ID}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("parsers delete failed: code=%d env=%+v", code, env)
	}
}
