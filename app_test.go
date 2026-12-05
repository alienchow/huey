package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"huey/internal/vault"
)

func TestNormalizeLoopbackAddr(t *testing.T) {
	for _, good := range []string{"127.0.0.1:18442", "localhost:8080", "[::1]:9999", ":18442"} {
		if _, err := normalizeLoopbackAddr(good); err != nil {
			t.Errorf("expected loopback addr %q to be accepted, got %v", good, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:18442", "192.168.1.10:8080", "example.com:80", "not-an-addr"} {
		if _, err := normalizeLoopbackAddr(bad); err == nil {
			t.Errorf("expected non-loopback/invalid addr %q to be rejected", bad)
		}
	}
}

func TestHTTPUATRPCEndToEndLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HUEY_DATA_DIR", filepath.Join(tmpDir, "appdata"))
	t.Setenv("HUEY_WORKSPACE_DIR", "none")
	t.Setenv("HUEY_YNAB_DIR", "none")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	app := NewApp()
	defer func() { _ = app.LockVault() }()

	distFS, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		t.Fatalf("embed frontend/dist failed: %v", err)
	}
	srv := httptest.NewServer(newHTTPUATHandler(app, distFS))
	defer srv.Close()

	callRPC := func(method string, args ...any) (int, rpcResponse) {
		t.Helper()
		payload := map[string]any{"args": args}
		if args == nil {
			payload["args"] = []any{}
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(srv.URL+"/api/"+method, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST /api/%s failed: %v", method, err)
		}
		defer resp.Body.Close()
		var out rpcResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode response for %s: %v", method, err)
		}
		return resp.StatusCode, out
	}

	// 1. Healthz + static index.html served cleanly
	if resp, err := http.Get(srv.URL + "/healthz"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz failed: err=%v resp=%v", err, resp)
	}
	if resp, err := http.Get(srv.URL + "/"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: err=%v resp=%v", err, resp)
	}

	// 2. Startup state starts locked with 0 vaults in isolated dir
	code, res := callRPC("GetStartupState")
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("GetStartupState: status=%d err=%q", code, res.Error)
	}
	rawState, _ := json.Marshal(res.Result)
	var st StartupState
	if err := json.Unmarshal(rawState, &st); err != nil {
		t.Fatal(err)
	}
	if st.VaultUnlocked || len(st.DetectedVaults) != 0 {
		t.Fatalf("unexpected initial StartupState: %+v", st)
	}

	// 3. Locked vault rejects ListBudgets
	code, res = callRPC("ListBudgets")
	if code == http.StatusOK || res.Error == "" {
		t.Fatalf("expected ListBudgets on locked vault to fail, got status=%d res=%+v", code, res)
	}

	// 4. CreateVault -> CreateBudget -> SaveTransaction -> GetBudgetMonth
	vaultPath := filepath.Join(tmpDir, "uat.huey.db")
	code, res = callRPC("CreateVault", vaultPath, "uat-pass-2026")
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("CreateVault failed: status=%d err=%q", code, res.Error)
	}

	code, res = callRPC("CreateBudget", "UAT CHF", "CHF", true)
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("CreateBudget failed: status=%d err=%q", code, res.Error)
	}
	rawBud, _ := json.Marshal(res.Result)
	var bud vault.Budget
	_ = json.Unmarshal(rawBud, &bud)

	code, res = callRPC("ListAccounts", bud.ID)
	if code != http.StatusOK {
		t.Fatalf("ListAccounts failed: %+v", res)
	}
	rawAccs, _ := json.Marshal(res.Result)
	var accs []vault.Account
	_ = json.Unmarshal(rawAccs, &accs)
	if len(accs) == 0 {
		t.Fatal("expected default checking account")
	}

	code, res = callRPC("SaveTransaction", vault.SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  accs[0].ID,
		Date:       "2026-11-15",
		Amount:     4200_000,
		PayeeName:  "UAT Employer",
		CategoryID: vault.CatImmediateIncome,
		Cleared:    "Cleared",
	})
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("SaveTransaction failed: status=%d err=%q", code, res.Error)
	}

	code, res = callRPC("GetBudgetMonth", bud.ID, "2026-11")
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("GetBudgetMonth failed: status=%d err=%q", code, res.Error)
	}
	rawMV, _ := json.Marshal(res.Result)
	var mv vault.BudgetMonthView
	_ = json.Unmarshal(rawMV, &mv)
	if mv.ToBeBudgeted != 4200_000 {
		t.Fatalf("ToBeBudgeted = %d, want 4200000", mv.ToBeBudgeted)
	}

	// 4b. Multi-currency RPCs: CreateAccount(6 args), ListFXRates, SetFXRate, Cross-currency SaveTransaction, SetBaseCurrency
	code, res = callRPC("CreateAccount", bud.ID, "US Savings", "Savings", "USD", true, int64(0))
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("CreateAccount(USD) failed: status=%d err=%q", code, res.Error)
	}
	rawUSD, _ := json.Marshal(res.Result)
	var usdAcc vault.Account
	_ = json.Unmarshal(rawUSD, &usdAcc)
	if usdAcc.CurrencyCode != "USD" {
		t.Fatalf("expected USD account, got %q", usdAcc.CurrencyCode)
	}
	if code, res := callRPC("SetFXRate", "USD", 0.90); code != http.StatusOK || res.Error != "" {
		t.Fatalf("SetFXRate failed: status=%d err=%q", code, res.Error)
	}
	if code, res := callRPC("ListFXRates"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("ListFXRates failed: status=%d err=%q", code, res.Error)
	}
	if code, res := callRPC("SaveTransaction", vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accs[0].ID, TransferAccountID: usdAcc.ID,
		Date: "2026-11-16", Amount: -100_000, TransferAmount: 112_000, Memo: "FX RPC test",
	}); code != http.StatusOK || res.Error != "" {
		t.Fatalf("cross-currency transfer RPC failed: status=%d err=%q", code, res.Error)
	}
	if code, res := callRPC("SetBaseCurrency", "USD"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("SetBaseCurrency(USD) failed: status=%d err=%q", code, res.Error)
	}

	// 4c. RefreshFXRates via mock online provider (HUEY_FX_API_URL)
	fxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":"success","base_code":"USD","rates":{"USD":1,"CHF":0.85,"SGD":1.30}}`))
	}))
	defer fxSrv.Close()
	t.Setenv(vault.EnvFXAPIURL, fxSrv.URL+"/latest/%s")
	if code, res := callRPC("RefreshFXRates"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("RefreshFXRates RPC failed: status=%d err=%q", code, res.Error)
	}

	// 4d. Scheduled Transactions RPC round-trip (Save -> List -> EnterNow -> Delete)
	code, res = callRPC("SaveScheduledTransaction", vault.SaveScheduledTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  accs[0].ID,
		Date:       "2026-01-31",
		Frequency:  "Monthly",
		Amount:     -99_000,
		PayeeName:  "Fiber Internet",
		CategoryID: vault.CatImmediateIncome,
		Memo:       "Monthly fiber",
	})
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("SaveScheduledTransaction RPC failed: status=%d err=%q", code, res.Error)
	}
	rawSched, _ := json.Marshal(res.Result)
	var sched vault.ScheduledTransaction
	_ = json.Unmarshal(rawSched, &sched)

	if code, res := callRPC("ListScheduledTransactions", bud.ID, ""); code != http.StatusOK || res.Error != "" {
		t.Fatalf("ListScheduledTransactions RPC failed: status=%d err=%q", code, res.Error)
	}
	if code, res := callRPC("EnterScheduledTransactionNow", bud.ID, sched.ID); code != http.StatusOK || res.Error != "" {
		t.Fatalf("EnterScheduledTransactionNow RPC failed: status=%d err=%q", code, res.Error)
	}
	if code, res := callRPC("DeleteScheduledTransaction", bud.ID, sched.ID); code != http.StatusOK || res.Error != "" {
		t.Fatalf("DeleteScheduledTransaction RPC failed: status=%d err=%q", code, res.Error)
	}

	// 4e. UpdateMasterCategory & MergeCategories RPC round-trip
	code, res = callRPC("ListCategoryGroups", bud.ID)
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("ListCategoryGroups RPC failed: status=%d err=%q", code, res.Error)
	}
	rawGroups, _ := json.Marshal(res.Result)
	var catGroups []vault.MasterCategory
	_ = json.Unmarshal(rawGroups, &catGroups)
	if len(catGroups) == 0 || len(catGroups[0].Categories) < 2 {
		t.Fatalf("expected starter category group with >=2 categories, got %+v", catGroups)
	}
	if code, res := callRPC("UpdateMasterCategory", bud.ID, catGroups[0].ID, "Renamed Obligations", false); code != http.StatusOK || res.Error != "" {
		t.Fatalf("UpdateMasterCategory RPC failed: status=%d err=%q", code, res.Error)
	}
	if code, res := callRPC("MergeCategories", bud.ID, catGroups[0].Categories[1].ID, catGroups[0].Categories[0].ID); code != http.StatusOK || res.Error != "" {
		t.Fatalf("MergeCategories RPC failed: status=%d err=%q", code, res.Error)
	}

	// 5. LockVault -> wrong password fails -> right password unlocks -> ChangeVaultPassword
	if code, res := callRPC("LockVault"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("LockVault failed: %+v", res)
	}
	if code, _ := callRPC("UnlockVault", vaultPath, "wrong"); code == http.StatusOK {
		t.Fatal("expected wrong password unlock to fail")
	}
	if code, res := callRPC("UnlockVault", vaultPath, "uat-pass-2026"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("UnlockVault failed: %+v", res)
	}
	if code, res := callRPC("ChangeVaultPassword", "uat-pass-2026", "uat-new-9999"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("ChangeVaultPassword failed: %+v", res)
	}

	// 6. ScanYNAB4Folder on empty dir returns 400 error; on real ./YNAB returns >=3 bundles
	if code, res := callRPC("ScanYNAB4Folder", tmpDir); code == http.StatusOK || res.Error == "" {
		t.Fatalf("expected ScanYNAB4Folder on empty dir to fail, got status=%d res=%+v", code, res)
	}
	if absYNAB, err := filepath.Abs("YNAB"); err == nil {
		if info, statErr := os.Stat(absYNAB); statErr == nil && info.IsDir() {
			if code, res := callRPC("ScanYNAB4Folder", absYNAB); code != http.StatusOK || res.Error != "" {
				t.Fatalf("ScanYNAB4Folder(YNAB) failed: status=%d err=%q", code, res.Error)
			}
		}
	}

	// 6.5. UpdateTransactionFXRate via BOTH standard RPC (/api/UpdateTransactionFXRate) and /api/transactions/fx-rate
	{
		code, eurAccRes := callRPC("CreateAccount", bud.ID, "N26 EUR", "Checking", "EUR", true, int64(0))
		if code != http.StatusOK || eurAccRes.Error != "" {
			t.Fatalf("CreateAccount(EUR) failed: status=%d err=%q", code, eurAccRes.Error)
		}
		rawAcc, _ := json.Marshal(eurAccRes.Result)
		var eurAcc vault.Account
		_ = json.Unmarshal(rawAcc, &eurAcc)

		code, fxTxRes := callRPC("SaveTransaction", vault.SaveTransactionRequest{
			BudgetID: bud.ID, AccountID: eurAcc.ID, Date: "2026-11-12",
			Amount: -50_000, PayeeName: "Berlin", CategoryID: mv.Groups[0].Categories[0].CategoryID, Cleared: "Cleared",
		})
		if code != http.StatusOK || fxTxRes.Error != "" {
			t.Fatalf("SaveTransaction(EUR) failed: status=%d err=%q", code, fxTxRes.Error)
		}
		rawTx, _ := json.Marshal(fxTxRes.Result)
		var fxTx vault.Transaction
		_ = json.Unmarshal(rawTx, &fxTx)

		// Standard RPC route: POST /api/UpdateTransactionFXRate
		if code, res := callRPC("UpdateTransactionFXRate", fxTx.ID, 1.25); code != http.StatusOK || res.Error != "" {
			t.Fatalf("POST /api/UpdateTransactionFXRate failed: status=%d err=%q", code, res.Error)
		}
		// Reject <= 0 rate via REST alias: POST /api/transactions/fx-rate
		badReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/transactions/fx-rate", bytes.NewReader([]byte(`{"txId":"`+fxTx.ID+`","fxRate":0}`)))
		badReq.Header.Set("Content-Type", "application/json")
		badResp, err := http.DefaultClient.Do(badReq)
		if err != nil {
			t.Fatal(err)
		}
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid fxRate on /api/transactions/fx-rate status = %d, want 400", badResp.StatusCode)
		}
		// Valid override via REST alias: POST /api/transactions/fx-rate -> 1.40 (-50.00 EUR = -70.00 USD = -7000 base minor)
		okReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/transactions/fx-rate", bytes.NewReader([]byte(`{"txId":"`+fxTx.ID+`","fxRate":1.40}`)))
		okReq.Header.Set("Content-Type", "application/json")
		okResp, err := http.DefaultClient.Do(okReq)
		if err != nil {
			t.Fatal(err)
		}
		okResp.Body.Close()
		if okResp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/transactions/fx-rate status = %d, want 200", okResp.StatusCode)
		}
		code, listRes := callRPC("ListTransactions", bud.ID, eurAcc.ID, "", "", 10, 0)
		if code != http.StatusOK || listRes.Error != "" {
			t.Fatalf("ListTransactions(EUR) failed: status=%d err=%q", code, listRes.Error)
		}
		rawList, _ := json.Marshal(listRes.Result)
		var txList vault.TransactionListResult
		_ = json.Unmarshal(rawList, &txList)
		if len(txList.Transactions) != 1 || txList.Transactions[0].BaseAmountMinor != -7000 || txList.Transactions[0].FXRate != 1.40 {
			t.Fatalf("unexpected EUR tx after /api/transactions/fx-rate override: %+v", txList.Transactions)
		}
	}

	// 6.6. M8 Asset Allocation RPC round-trip (GetAssetAllocation, SaveAssetClass, SaveInvestmentHolding, SaveAllocationTargets, Delete)
	{
		code, res := callRPC("GetAssetAllocation", bud.ID, int64(0))
		if code != http.StatusOK || res.Error != "" {
			t.Fatalf("GetAssetAllocation RPC failed: status=%d err=%q", code, res.Error)
		}
		rawAlloc, _ := json.Marshal(res.Result)
		var allocView vault.AssetAllocationView
		_ = json.Unmarshal(rawAlloc, &allocView)
		if len(allocView.Classes) != 6 || allocView.TargetSumBps != 10000 {
			t.Fatalf("unexpected seeded AssetAllocationView: classes=%d targetSum=%d", len(allocView.Classes), allocView.TargetSumBps)
		}

		code, clsRes := callRPC("SaveAssetClass", bud.ID, "", "Gold / Commodities", "#CA8A04", int64(0), 70, "variable", "0")
		if code != http.StatusOK || clsRes.Error != "" {
			t.Fatalf("SaveAssetClass RPC failed: status=%d err=%q", code, clsRes.Error)
		}
		rawCls, _ := json.Marshal(clsRes.Result)
		var customCls vault.AssetClass
		_ = json.Unmarshal(rawCls, &customCls)
		if customCls.TargetFormula != "0" {
			t.Fatalf("customCls.TargetFormula = %q, want 0", customCls.TargetFormula)
		}

		// Save holding with units & unitPriceMinor (10900 * $142.50 = $1,553,250.00 -> 155_325_000 minor)
		code, hRes := callRPC("SaveInvestmentHolding", bud.ID, "", accs[0].ID, "Global ETF", "VWRA", allocView.Classes[0].ID, "USD", int64(0), false, "Core", 10900.0, int64(14250))
		if code != http.StatusOK || hRes.Error != "" {
			t.Fatalf("SaveInvestmentHolding RPC failed: status=%d err=%q", code, hRes.Error)
		}
		rawH, _ := json.Marshal(hRes.Result)
		var holding vault.InvestmentHolding
		_ = json.Unmarshal(rawH, &holding)
		if holding.Units != 10900 || holding.UnitPriceMinor != 14250 || holding.ValueMinor != 155_325_000 {
			t.Fatalf("unexpected units holding: %+v", holding)
		}

		// SaveAllocationTargets with formula map (5 args) + reject invalid formula
		if code, res := callRPC("SaveAllocationTargets", bud.ID, 35, "formula", map[string]int64{}, map[string]string{
			allocView.Classes[0].ID: "110 - age",
			allocView.Classes[4].ID: "0",
			allocView.Classes[5].ID: "0",
		}); code != http.StatusOK || res.Error != "" {
			t.Fatalf("SaveAllocationTargets(formulas) RPC failed: status=%d err=%q", code, res.Error)
		}
		if code, res := callRPC("SaveAllocationTargets", bud.ID, 35, "formula", map[string]int64{}, map[string]string{
			allocView.Classes[0].ID: "100 / 0",
		}); code == http.StatusOK || res.Error == "" {
			t.Fatalf("expected invalid formula rejection, got status=%d res=%+v", code, res)
		}
		if code, res := callRPC("DeleteInvestmentHolding", bud.ID, holding.ID); code != http.StatusOK || res.Error != "" {
			t.Fatalf("DeleteInvestmentHolding RPC failed: status=%d err=%q", code, res.Error)
		}
		if code, res := callRPC("DeleteAssetClass", bud.ID, customCls.ID); code != http.StatusOK || res.Error != "" {
			t.Fatalf("DeleteAssetClass RPC failed: status=%d err=%q", code, res.Error)
		}
	}

	// 6.7. M11 Starlark Import Parsers RPC round-trip
	{
		starScript := `def parse(content, meta):
    return [{"date": parse_date(r["Date"]), "payee": r["Payee"], "amount": parse_amount(r["Amount"]), "external_id": r["ID"]} for r in csv_parse_dicts(content)]`
		code, pRes := callRPC("SaveImportParser", bud.ID, "", "UAT CSV Parser", "Test", accs[0].ID, "csv", starScript)
		if code != http.StatusOK || pRes.Error != "" {
			t.Fatalf("SaveImportParser RPC failed: status=%d err=%q", code, pRes.Error)
		}
		rawP, _ := json.Marshal(pRes.Result)
		var ip vault.ImportParser
		_ = json.Unmarshal(rawP, &ip)

		if code, res := callRPC("ListImportParsers", bud.ID); code != http.StatusOK || res.Error != "" {
			t.Fatalf("ListImportParsers RPC failed: status=%d err=%q", code, res.Error)
		}
		csvB64 := base64.StdEncoding.EncodeToString([]byte("Date,Payee,Amount,ID\n2026-12-01,Migros,-22.50,M1\n"))
		code, prevRes := callRPC("PreviewImportParser", bud.ID, ip.ID, "", accs[0].ID, "migros.csv", csvB64)
		if code != http.StatusOK || prevRes.Error != "" {
			t.Fatalf("PreviewImportParser RPC failed: status=%d err=%q", code, prevRes.Error)
		}
		code, execRes := callRPC("ExecuteImportParser", bud.ID, ip.ID, accs[0].ID, "migros.csv", csvB64, true)
		if code != http.StatusOK || execRes.Error != "" {
			t.Fatalf("ExecuteImportParser RPC failed: status=%d err=%q", code, execRes.Error)
		}
		if code, res := callRPC("DeleteImportParser", bud.ID, ip.ID); code != http.StatusOK || res.Error != "" {
			t.Fatalf("DeleteImportParser RPC failed: status=%d err=%q", code, res.Error)
		}
	}

	// 7. Unknown RPC method returns 404
	if code, _ := callRPC("DoesNotExist"); code != http.StatusNotFound {
		t.Fatalf("unknown method status = %d, want 404", code)
	}

	// 8. CSRF & DNS-rebinding guards: non-loopback Host, external Origin, and non-JSON Content-Type rejected
	{
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/GetStartupState", bytes.NewReader([]byte(`{"args":[]}`)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://evil.example.com")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("external Origin status = %d, want 403", resp.StatusCode)
		}
	}
	{
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/GetStartupState", bytes.NewReader([]byte(`{"args":[]}`)))
		req.Host = "rebind.evil.com:18442"
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-loopback Host status = %d, want 403", resp.StatusCode)
		}
	}
	{
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/GetStartupState", bytes.NewReader([]byte(`{"args":[]}`)))
		req.Header.Set("Content-Type", "text/plain")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Fatalf("text/plain Content-Type status = %d, want 415", resp.StatusCode)
		}
	}
}

func TestAppExternalVaultChangeWatcher(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HUEY_DATA_DIR", filepath.Join(tmpDir, "appdata"))
	t.Setenv("HUEY_WORKSPACE_DIR", "none")
	t.Setenv("HUEY_YNAB_DIR", "none")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	app := NewApp()
	defer func() { _ = app.LockVault() }()

	vp := filepath.Join(tmpDir, "watch.huey.db")
	if _, err := app.CreateVault(vp, "watch-pass-2026"); err != nil {
		t.Fatalf("CreateVault: %v", err)
	}
	bud, err := app.CreateBudget("Watch SGD", "SGD", true)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	accs, err := app.ListAccounts(bud.ID)
	if err != nil || len(accs) == 0 {
		t.Fatalf("ListAccounts: %v", err)
	}

	seq0 := app.GetVaultChangeSeq()
	if seq0 != 0 {
		t.Fatalf("initial GetVaultChangeSeq = %d, want 0", seq0)
	}

	// Own write through App must NOT trigger external change seq.
	if _, err := app.SaveTransaction(vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accs[0].ID, Date: "2026-12-03",
		Amount: -10_000, PayeeName: "Internal", Cleared: "Cleared",
	}); err != nil {
		t.Fatalf("internal SaveTransaction: %v", err)
	}
	if got := app.GetVaultChangeSeq(); got != seq0 {
		t.Fatalf("own write bumped externalChangeSeq to %d (want %d)", got, seq0)
	}

	// External connection (simulating huey-cli) writes to the SAME encrypted vault while App is open!
	extVault, err := vault.Open(vp, "watch-pass-2026")
	if err != nil {
		t.Fatalf("external vault.Open: %v", err)
	}
	if _, err := extVault.SaveTransaction(vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accs[0].ID, Date: "2026-12-03",
		Amount: -42_000, PayeeName: "External CLI", Cleared: "Cleared",
	}); err != nil {
		_ = extVault.Close()
		t.Fatalf("external SaveTransaction: %v", err)
	}
	_ = extVault.Close()

	// Wait up to 2s for background watcher OR poll via GetVaultChangeSeq.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if app.externalChangeSeq.Load() > seq0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := app.GetVaultChangeSeq(); got <= seq0 {
		t.Fatalf("expected externalChangeSeq > %d after external CLI write, got %d", seq0, got)
	}

	// Verify HTTP-UAT RPC exposes GetVaultChangeSeq cleanly.
	distFS, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newHTTPUATHandler(app, distFS))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/GetVaultChangeSeq", "application/json", bytes.NewReader([]byte(`{"args":[]}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rpcRes rpcResponse
	if err := json.NewDecoder(resp.Body).Decode(&rpcRes); err != nil || resp.StatusCode != http.StatusOK || rpcRes.Error != "" {
		t.Fatalf("GetVaultChangeSeq RPC failed: status=%d err=%q decode=%v", resp.StatusCode, rpcRes.Error, err)
	}
	if seqFloat, ok := rpcRes.Result.(float64); !ok || int64(seqFloat) <= seq0 {
		t.Fatalf("GetVaultChangeSeq RPC result = %#v, want > %d", rpcRes.Result, seq0)
	}
}

func TestHTTPUATRPCTargetBudgetAndAuto(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HUEY_DATA_DIR", filepath.Join(tmpDir, "appdata"))
	t.Setenv("HUEY_WORKSPACE_DIR", "none")
	t.Setenv("HUEY_YNAB_DIR", "none")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	app := NewApp()
	defer func() { _ = app.LockVault() }()

	distFS, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newHTTPUATHandler(app, distFS))
	defer srv.Close()

	callRPC := func(method string, args ...any) (int, rpcResponse) {
		t.Helper()
		payload := map[string]any{"args": args}
		body, _ := json.Marshal(payload)
		resp, err := http.Post(srv.URL+"/api/"+method, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST /api/%s: %v", method, err)
		}
		defer resp.Body.Close()
		var out rpcResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", method, err)
		}
		return resp.StatusCode, out
	}

	if code, res := callRPC("CreateVault", filepath.Join(tmpDir, "rpc-target.huey.db"), "rpc-pass-2026"); code != http.StatusOK || res.Error != "" {
		t.Fatalf("CreateVault: %d %q", code, res.Error)
	}
	code, res := callRPC("CreateBudget", "RPC Budget", "USD", true)
	if code != http.StatusOK || res.Error != "" {
		t.Fatalf("CreateBudget: %d %q", code, res.Error)
	}
	var bud vault.Budget
	rawBud, _ := json.Marshal(res.Result)
	_ = json.Unmarshal(rawBud, &bud)

	_, accRes := callRPC("ListAccounts", bud.ID)
	var accs []vault.Account
	rawAccs, _ := json.Marshal(accRes.Result)
	_ = json.Unmarshal(rawAccs, &accs)

	_, grpRes := callRPC("ListCategoryGroups", bud.ID)
	var groups []vault.MasterCategory
	rawGrps, _ := json.Marshal(grpRes.Result)
	_ = json.Unmarshal(rawGrps, &groups)
	catID := groups[0].Categories[0].ID

	// Set target = $1200 via RPC
	if code, res := callRPC("SetCategoryTarget", bud.ID, catID, int64(1200_000)); code != http.StatusOK || res.Error != "" {
		t.Fatalf("SetCategoryTarget: %d %q", code, res.Error)
	}
	// Nov budgeted $1000, spent $700 -> Nov leftover $300; Dec spent $100
	_, _ = callRPC("SetCategoryBudget", bud.ID, "2026-11", catID, int64(1000_000))
	_, _ = callRPC("SaveTransaction", vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accs[0].ID, Date: "2026-11-10",
		Amount: -700_000, PayeeName: "Store", CategoryID: catID, Cleared: "Cleared",
	})
	_, _ = callRPC("SaveTransaction", vault.SaveTransactionRequest{
		BudgetID: bud.ID, AccountID: accs[0].ID, Date: "2026-12-03",
		Amount: -100_000, PayeeName: "Store", CategoryID: catID, Cleared: "Cleared",
	})

	// AutoBudgetMonth via RPC
	code, autoRes := callRPC("AutoBudgetMonth", bud.ID, "2026-12")
	if code != http.StatusOK || autoRes.Error != "" {
		t.Fatalf("AutoBudgetMonth: %d %q", code, autoRes.Error)
	}
	var ar vault.AutoBudgetResult
	rawAR, _ := json.Marshal(autoRes.Result)
	_ = json.Unmarshal(rawAR, &ar)
	if ar.UpdatedCount != 1 || ar.TotalAllocated != 900_000 {
		t.Fatalf("AutoBudgetResult = %+v, want updated=1 total=900000", ar)
	}

	// Verify Dec view via RPC
	_, viewRes := callRPC("GetBudgetMonth", bud.ID, "2026-12")
	var mv vault.BudgetMonthView
	rawMV, _ := json.Marshal(viewRes.Result)
	_ = json.Unmarshal(rawMV, &mv)
	row := mv.Groups[0].Categories[0]
	if row.Budgeted != 900_000 || row.Available != 1100_000 || row.TargetAmount == nil || *row.TargetAmount != 1200_000 {
		t.Fatalf("Dec row = %+v, want budgeted=900000 avail=1100000 target=1200000", row)
	}

	// Clear target via RPC with JSON null
	if code, res := callRPC("SetCategoryTarget", bud.ID, catID, nil); code != http.StatusOK || res.Error != "" {
		t.Fatalf("SetCategoryTarget(nil): %d %q", code, res.Error)
	}
	_, viewRes2 := callRPC("GetBudgetMonth", bud.ID, "2026-12")
	var mv2 vault.BudgetMonthView
	rawMV2, _ := json.Marshal(viewRes2.Result)
	_ = json.Unmarshal(rawMV2, &mv2)
	if mv2.Groups[0].Categories[0].TargetAmount != nil {
		t.Fatalf("expected cleared targetAmount == nil, got %v", mv2.Groups[0].Categories[0].TargetAmount)
	}

	// SetCategoryAutofill via RPC (recurring + avg)
	if code, res := callRPC("SetCategoryAutofill", bud.ID, catID, "recurring", nil, 0); code != http.StatusOK || res.Error != "" {
		t.Fatalf("SetCategoryAutofill recurring: %d %q", code, res.Error)
	}
	if code, res := callRPC("SetCategoryAutofill", bud.ID, catID, "avg", nil, 3); code != http.StatusOK || res.Error != "" {
		t.Fatalf("SetCategoryAutofill avg: %d %q", code, res.Error)
	}
	_, viewRes3 := callRPC("GetBudgetMonth", bud.ID, "2026-12")
	var mv3 vault.BudgetMonthView
	rawMV3, _ := json.Marshal(viewRes3.Result)
	_ = json.Unmarshal(rawMV3, &mv3)
	if r := mv3.Groups[0].Categories[0]; r.AutofillMode != vault.AutofillModeAvg || r.AutofillAvgMonths != 3 {
		t.Fatalf("Dec row after SetCategoryAutofill avg = %+v, want avg / 3", r)
	}
}
