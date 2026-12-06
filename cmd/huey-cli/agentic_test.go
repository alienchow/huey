package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"huey/internal/vault"
)

func TestHueyCLIAgenticCommands(t *testing.T) {
	tmpDir := t.TempDir()
	appDir := filepath.Join(tmpDir, "appdata")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUEY_DATA_DIR", appDir)
	t.Setenv("HUEY_PASSPHRASE", "agentic-pass-2026")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	vp := filepath.Join(appDir, "agentic.huey.db")
	v, err := vault.Create(vp, "agentic-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	bud, err := v.CreateBudget("Agentic", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(bud.ID, "Citi Rewards", "CreditCard", "SGD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, _ := v.CreateMasterCategory(bud.ID, "Everyday")
	catGroc, _ := v.CreateCategory(bud.ID, mc.ID, "Groceries")
	catConv, _ := v.CreateCategory(bud.ID, mc.ID, "Convenience")
	_ = v.Close()

	mustOK := func(args ...string) []byte {
		t.Helper()
		code, env, raw := runCLI(t, args, "")
		if code != exitOK || !env.OK {
			t.Fatalf("CLI %v failed: code=%d raw=%s", args, code, raw)
		}
		b, _ := json.Marshal(env.Data)
		return b
	}

	// 1. Budget Autofill: set-autofill + auto
	mustOK("budget", "set-autofill", "--category", "Groceries", "--mode", "target", "--target", "500")
	autoBytes := mustOK("budget", "auto", "--month", "2026-04")
	var autoRes vault.AutoBudgetResult
	if err := json.Unmarshal(autoBytes, &autoRes); err != nil || autoRes.UpdatedCount != 1 {
		t.Fatalf("budget auto unexpected: %s", string(autoBytes))
	}

	// 2. Event Automation Hooks: test, save, list, fire on tx add, toggle, delete
	script711 := `def handle(tx):
    if re_match(r"(?i)(7-11|SEVEN ELEVENT)", tx["payee"]):
        return {"payee": "7/11", "category": "Convenience"}
    return None
`
	testBytes := mustOK("hook", "test", "--script", script711, "--payee", "POS SEVEN ELEVENT", "--account", "Citi Rewards", "--amount", "-5.50")
	var testRes vault.AutomationTestResult
	if err := json.Unmarshal(testBytes, &testRes); err != nil || !testRes.Matched || testRes.After.Payee != "7/11" || testRes.ResolvedCatID != catConv.ID {
		t.Fatalf("hook test unexpected: %s", string(testBytes))
	}

	saveHookBytes := mustOK("hook", "save", "--name", "7/11 Rule", "--event", "on_transaction_added", "--script", script711, "--priority", "10", "--enabled=true")
	var savedHook vault.AutomationHook
	if err := json.Unmarshal(saveHookBytes, &savedHook); err != nil || savedHook.ID == "" {
		t.Fatalf("hook save unexpected: %s", string(saveHookBytes))
	}
	mustOK("hook", "list")

	// Add 2 transactions via tx alias; first triggers 7/11 hook!
	tx1Bytes := mustOK("tx", "add", "--account", acc.Name, "--date", "2026-03-10", "--amount", "-8.00", "--payee", "7-11 ORCHARD")
	var tx1 vault.Transaction
	_ = json.Unmarshal(tx1Bytes, &tx1)
	if tx1.PayeeName != "7/11" || tx1.CategoryID != catConv.ID {
		t.Fatalf("expected hook to rewrite tx1 via CLI, got %+v", tx1)
	}

	tx2Bytes := mustOK("tx", "add", "--account", acc.Name, "--date", "2026-04-12", "--amount", "-45.00", "--payee", "FairPrice", "--category", catGroc.Name)
	var tx2 vault.Transaction
	_ = json.Unmarshal(tx2Bytes, &tx2)

	// 3. Power Search + Bulk Update + Bulk Delete
	listBytes := mustOK("tx", "list", "--search", "payee:7/11")
	var listRes struct {
		TotalCount int `json:"totalCount"`
	}
	_ = json.Unmarshal(listBytes, &listRes)
	if listRes.TotalCount != 1 {
		t.Fatalf("tx list --search expected 1, got %s", string(listBytes))
	}

	mustOK("tx", "bulk-update", "--ids", tx1.ID+","+tx2.ID, "--cleared", "Cleared", "--memo", "cli-bulk")

	// 4. Payee Manager: list, duplicates, similar, rename, merge, delete
	payeesBytes := mustOK("payee", "list")
	var payees []vault.PayeeStats
	if err := json.Unmarshal(payeesBytes, &payees); err != nil || len(payees) < 2 {
		t.Fatalf("payee list unexpected: %s", string(payeesBytes))
	}
	mustOK("payee", "ls")
	mustOK("payee", "ls", "--duplicates")
	mustOK("payee", "ls", "--similar", "--threshold", "0.76")
	mustOK("payee", "duplicates")
	mustOK("payee", "similar", "--threshold", "0.76")
	mustOK("payee", "rename", "--id", tx1.PayeeID, "--name", "7-Eleven SG")
	mustOK("payee", "merge", "--sources", tx2.PayeeID, "--target", tx1.PayeeID)

	// Add & delete tx to test payee delete on 0-tx payee
	txGhostBytes := mustOK("tx", "add", "--account", acc.Name, "--date", "2026-04-15", "--amount", "-1.00", "--payee", "TempPayee")
	var txGhost vault.Transaction
	_ = json.Unmarshal(txGhostBytes, &txGhost)
	mustOK("tx", "bulk-delete", "--ids", txGhost.ID)
	mustOK("payee", "delete", "--id", txGhost.PayeeID)

	// 5. Analytics Report custom range
	repBytes := mustOK("report", "--period", "2026-03..2026-04")
	var rep vault.ReportData
	if err := json.Unmarshal(repBytes, &rep); err != nil || rep.StartMonth != "2026-03" || rep.EndMonth != "2026-04" {
		t.Fatalf("report custom range unexpected: %s", string(repBytes))
	}

	// Toggle & delete hook
	mustOK("hook", "toggle", "--id", savedHook.ID, "--enabled=false")
	mustOK("hook", "delete", "--id", savedHook.ID)

	// 6. Price Fetchers + Portfolio Valuation Modes + Refresh Prices CLI parity
	pfScript := `def fetch(ticker, params, currency):
    return {"price": 14.2837, "currency": "SGD"}
`
	pfTestBytes := mustOK("price-fetchers", "test", "--script", pfScript, "--ticker", "FUND7503", "--currency", "SGD")
	var pfTestRes vault.PriceFetchTestResult
	if err := json.Unmarshal(pfTestBytes, &pfTestRes); err != nil || !pfTestRes.OK || pfTestRes.Price != 14.2837 {
		t.Fatalf("price-fetchers test unexpected: %s", string(pfTestBytes))
	}
	pfSaveBytes := mustOK("price-fetchers", "save", "--name", "Fund7503", "--script", pfScript)
	var pfSaved vault.PriceFetcher
	if err := json.Unmarshal(pfSaveBytes, &pfSaved); err != nil || pfSaved.ID == "" {
		t.Fatalf("price-fetchers save unexpected: %s", string(pfSaveBytes))
	}
	mustOK("price-fetchers", "list")
	// Initialize default asset classes via allocation show, then create a price_plugin holding + refresh-prices --dry-run
	mustOK("allocation", "show")
	hBytes := mustOK("allocation", "set-holding", "--account", acc.Name, "--name", "Inst Fund", "--asset-class", "Global Equities", "--mode", "price_plugin", "--plugin", pfSaved.Name, "--units", "100", "--currency", "SGD")
	var hSaved vault.InvestmentHolding
	if err := json.Unmarshal(hBytes, &hSaved); err != nil || hSaved.ID == "" || hSaved.ValuationMode != vault.ValuationPricePlugin {
		t.Fatalf("allocation set-holding price_plugin unexpected: %s", string(hBytes))
	}
	mustOK("allocation", "set-account-mode", "--account", acc.Name, "--mode", "ledger_remainder")
	refBytes := mustOK("allocation", "refresh-prices", "--holding", hSaved.ID, "--dry-run")
	var refRes vault.PriceRefreshResult
	if err := json.Unmarshal(refBytes, &refRes); err != nil || !refRes.DryRun || refRes.Updated != 1 {
		t.Fatalf("allocation refresh-prices --dry-run unexpected: %s", string(refBytes))
	}
	mustOK("allocation", "delete-holding", "--id", hSaved.ID)
	mustOK("price-fetchers", "delete", "--id", pfSaved.ID)

	// 7. Backup Snapshots CLI parity: create, list, mutate, restore, verify revert, delete
	snapBytes := mustOK("backup", "create", "--label", "CLI checkpoint")
	var snap vault.BackupSnapshot
	if err := json.Unmarshal(snapBytes, &snap); err != nil || snap.ID == "" || snap.Auto || snap.Label != "CLI checkpoint" {
		t.Fatalf("backup create unexpected: %s", string(snapBytes))
	}
	snapListBytes := mustOK("backup", "ls")
	var snapList []vault.BackupSnapshot
	if err := json.Unmarshal(snapListBytes, &snapList); err != nil || len(snapList) == 0 {
		t.Fatalf("backup ls unexpected: %s", string(snapListBytes))
	}
	mustOK("fx", "set-base", "--currency", "USD")
	mustOK("backup", "restore", "--id", snap.ID)
	statusBytes := mustOK("status")
	if !strings.Contains(string(statusBytes), `"currencyCode":"SGD"`) {
		t.Fatalf("expected base currency SGD after backup restore, got: %s", string(statusBytes))
	}
	mustOK("backup", "delete", "--id", snap.ID)

	// 8. Category reorder & cross-master move CLI parity
	mustOK("categories", "create", "--name", "CLI Cat A", "--group", "Everyday")
	mustOK("categories", "create", "--name", "CLI Cat B", "--group", "Everyday")
	mustOK("categories", "move", "--category", "CLI Cat B", "--master", "Everyday", "--index", "0")
	mustOK("categories", "reorder-master", "--master", "Everyday", "--index", "0")

	// 9. Import match CLI parity (tx matches)
	mustOK("tx", "matches")

	// 10. Tracked currencies CLI parity (fx add / fx remove)
	mustOK("fx", "add", "--currency", "CAD", "--rate", "0.97")
	mustOK("fx", "remove", "--currency", "CAD")

	// 11. Account Reconciliation CLI parity
	recBytes := mustOK("accounts", "reconcile", "--account", acc.Name, "--balance", "50.00", "--date", "2026-12-05", "--category", "Groceries")
	var recRes vault.ReconcileAccountResult
	if err := json.Unmarshal(recBytes, &recRes); err != nil || recRes.StatementBalanceMinor != 5000 {
		t.Fatalf("accounts reconcile unexpected: %s", string(recBytes))
	}

	// 12. Plugin export (.star) CLI parity across parsers, hooks, and price-fetchers
	expHook := mustOK("hook", "save", "--name", "ExportHook", "--event", "on_transaction_added", "--script", "def on_event(tx, ctx):\n    return {}\n")
	var eh vault.AutomationHook
	_ = json.Unmarshal(expHook, &eh)
	outStar := filepath.Join(tmpDir, "exported_hook.star")
	mustOK("hook", "export", "--id", "ExportHook", "--out", outStar)
	if raw, err := os.ReadFile(outStar); err != nil || !strings.Contains(string(raw), "def on_event") {
		t.Fatalf("hook export file unexpected: err=%v raw=%q", err, string(raw))
	}
	mustOK("hook", "delete", "--id", eh.ID)
}
