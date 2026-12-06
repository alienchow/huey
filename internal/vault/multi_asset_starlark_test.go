package vault

import (
	"encoding/base64"
	"path/filepath"
	"testing"
)

func TestMultiAssetStarlarkParserAndAutomationHooks(t *testing.T) {
	v, err := Create(filepath.Join(t.TempDir(), "starlark-ma.huey.db"), "test-pass-123")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "SGD", true)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	ibkr, err := v.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "SGD", false, 0)
	if err != nil {
		t.Fatalf("CreateAccount IBKR: %v", err)
	}
	ocbc, err := v.CreateAccount(bud.ID, "OCBC Joint", "Checking", "SGD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount OCBC: %v", err)
	}

	// Register an automation hook that inspects multi-asset tx fields!
	hookScript := `
def handle(tx):
    if tx["asset_kind"] == "security" and tx["asset_code"] == "VWRA" and tx["quantity_scaled"] > 0:
        return {"memo": "ETF:" + tx["asset_code"] + " pos=" + tx["position_id"][:4] + " px=" + str(tx["unit_price_micros"])}
    if tx["asset_kind"] == "cash" and tx["asset_code"] == "USD":
        return {"memo": "FX-CASH-USD"}
    return None
`
	if _, err := v.SaveAutomationHook(bud.ID, "", "Tag Multi-Asset", EventTransactionAdded, hookScript, true, 10); err != nil {
		t.Fatalf("SaveAutomationHook: %v", err)
	}

	// Dry-run TestAutomationHook with multi-asset fields
	testRes, err := v.TestAutomationHook(bud.ID, hookScript, AutomationTxEvent{
		ID:              "tx-1",
		Date:            "2026-12-05",
		Payee:           "IBKR",
		Account:         "IBKR",
		PositionID:      "abcd-pos-1",
		AssetCode:       "VWRA",
		AssetKind:       AssetKindSecurity,
		QuantityScaled:  5_000_000,
		UnitPriceMicros: 141_250_000,
	})
	if err != nil || !testRes.Matched || testRes.After.Memo != "ETF:VWRA pos=abcd px=141250000" {
		t.Fatalf("TestAutomationHook multi-asset mismatch: %+v err=%v", testRes, err)
	}

	// Multi-asset Starlark import parser (e.g. IBKR CSV emitting cash USD + security VWRA + cash SGD)
	maScript := `
def parse(content, meta):
    rows = []
    for r in csv_parse_dicts(content):
        row = {
            "date": r["Date"],
            "payee": r["Payee"],
            "memo": r["Memo"],
            "asset": r["Asset"],
            "cleared": "Cleared",
            "external_id": r["ExtID"],
        }
        if r["Units"] != "":
            row["units"] = parse_amount(r["Units"])
            row["unit_price"] = parse_amount(r["Price"])
        else:
            row["amount"] = parse_amount(r["Amount"])
        rows.append(row)
    return rows
`
	csvData := "Date,Payee,Memo,Asset,Amount,Units,Price,ExtID\n" +
		"2026-12-01,IBKR Deposit,SGD deposit,SGD,2000.00,,,ext-sgd-1\n" +
		"2026-12-02,FX Credit,USD cash,USD,1500.00,,,ext-usd-1\n" +
		"2026-12-03,Buy VWRA,ETFs,VWRA,,10.5,140.25,ext-vwra-1\n"
	b64 := base64.StdEncoding.EncodeToString([]byte(csvData))

	// Preview first (zero DB writes)
	prev, err := v.PreviewImportParser(bud.ID, "", maScript, ibkr.ID, "ibkr.csv", b64)
	if err != nil {
		t.Fatalf("PreviewImportParser: %v", err)
	}
	if prev.ValidCount != 3 || len(prev.Transactions) != 3 {
		t.Fatalf("expected 3 valid rows, got %+v", prev)
	}
	if prev.Transactions[1].AssetCode != "USD" || prev.Transactions[1].AssetKind != AssetKindCash || prev.Transactions[1].AmountMinor != 150000 {
		t.Fatalf("unexpected USD row preview: %+v", prev.Transactions[1])
	}
	if prev.Transactions[2].AssetCode != "VWRA" || prev.Transactions[2].AssetKind != AssetKindSecurity || prev.Transactions[2].QuantityScaled != 10_500_000 || prev.Transactions[2].UnitPriceMicros != 140_250_000 {
		t.Fatalf("unexpected VWRA row preview: %+v", prev.Transactions[2])
	}

	// Execute import -> should auto-create USD cash position & VWRA security position under IBKR, and run automation hooks!
	execRes, err := v.ExecuteImportParserWithScript(bud.ID, "", maScript, ibkr.ID, "ibkr.csv", b64, true)
	if err != nil {
		t.Fatalf("ExecuteImportParserWithScript: %v", err)
	}
	if execRes.ImportedCount != 3 {
		t.Fatalf("expected 3 imported, got %+v", execRes)
	}

	positions, err := v.GetPositions(bud.ID)
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	posByCode := map[string]Position{}
	for _, p := range positions {
		if p.AccountID == ibkr.ID {
			posByCode[p.AssetCode] = p
		}
	}
	if posByCode["SGD"].QuantityScaled != 200000 {
		t.Fatalf("expected IBKR SGD=200000, got %+v", posByCode["SGD"])
	}
	if posByCode["USD"].QuantityScaled != 150000 {
		t.Fatalf("expected IBKR USD=150000, got %+v", posByCode["USD"])
	}
	if posByCode["VWRA"].QuantityScaled != 10_500_000 || posByCode["VWRA"].AssetKind != AssetKindSecurity {
		t.Fatalf("expected IBKR VWRA=10_500_000 security, got %+v", posByCode["VWRA"])
	}

	// Verify automation hook ran on the imported multi-asset rows!
	vwraTxs, err := v.ListTransactionsFiltered(TransactionFilterRequest{BudgetID: bud.ID, PositionID: posByCode["VWRA"].ID})
	if err != nil || len(vwraTxs.Transactions) != 1 {
		t.Fatalf("ListTransactionsFiltered VWRA: %+v err=%v", vwraTxs, err)
	}
	if wantPrefix := "ETF:VWRA pos=" + posByCode["VWRA"].ID[:4] + " px=140250000"; vwraTxs.Transactions[0].Memo != wantPrefix {
		t.Fatalf("expected hook memo %q, got %q", wantPrefix, vwraTxs.Transactions[0].Memo)
	}
	usdTxs, err := v.ListTransactionsFiltered(TransactionFilterRequest{BudgetID: bud.ID, PositionID: posByCode["USD"].ID})
	if err != nil || len(usdTxs.Transactions) != 1 || usdTxs.Transactions[0].Memo != "FX-CASH-USD" {
		t.Fatalf("expected hook memo FX-CASH-USD on USD row, got %+v err=%v", usdTxs, err)
	}

	// Verify legacy single-currency bank parser (no asset/units keys) still works 100% unchanged on OCBC Joint!
	bankScript := `
def parse(content, meta):
    return [{"date": "2026-12-04", "amount": -18.50, "payee": "FairPrice", "memo": "Groceries", "cleared": "Cleared"}]
`
	bankRes, err := v.ExecuteImportParserWithScript(bud.ID, "", bankScript, ocbc.ID, "ocbc.csv", base64.StdEncoding.EncodeToString([]byte("ignored")), true)
	if err != nil || bankRes.ImportedCount != 1 {
		t.Fatalf("legacy bank parser failed: %+v err=%v", bankRes, err)
	}
	ocbcTxs, err := v.ListTransactions(bud.ID, ocbc.ID, "", "", 50, 0)
	if err != nil || len(ocbcTxs.Transactions) != 1 || ocbcTxs.Transactions[0].AmountMinor != -1850 || ocbcTxs.Transactions[0].AssetCode != "SGD" {
		t.Fatalf("unexpected OCBC bank tx: %+v err=%v", ocbcTxs, err)
	}

	// --- Regression Tests for #503 P1: Security dedupe w/o external_id, cross-currency non-collision, off-budget category guard ---
	noExtScript := `
def parse(content, meta):
    rows = []
    for r in csv_parse_dicts(content):
        row = {"date": r["Date"], "payee": r["Payee"], "memo": r["Memo"], "asset": r["Asset"], "category": r["Category"], "cleared": "Cleared"}
        if r["Units"] != "":
            row["units"] = parse_amount(r["Units"])
            row["unit_price"] = parse_amount(r["Price"])
        else:
            row["amount"] = parse_amount(r["Amount"])
        rows.append(row)
    return rows
`
	// 1. Add a hook that tries to set Category="Groceries" on all added txs — must NOT leak onto off-budget IBKR positions!
	catHook := `
def handle(tx):
    if tx["account"] == "IBKR":
        return {"category": "Groceries"}
    return None
`
	if _, err := v.SaveAutomationHook(bud.ID, "", "Try Cat On OffBudget", EventTransactionAdded, catHook, true, 5); err != nil {
		t.Fatalf("SaveAutomationHook catHook: %v", err)
	}

	// Import 100.00 USD + 5.00 IWDA (no external_id, with explicit category "Groceries")
	batch1 := "Date,Payee,Memo,Asset,Amount,Units,Price,Category\n" +
		"2026-12-05,Wise Topup,Topup,USD,100.00,,,Groceries\n" +
		"2026-12-05,Buy IWDA,ETF,IWDA,,5.0,105.00,Groceries\n"
	b1 := base64.StdEncoding.EncodeToString([]byte(batch1))
	r1, err := v.ExecuteImportParserWithScript(bud.ID, "", noExtScript, ibkr.ID, "b1.csv", b1, true)
	if err != nil || r1.ImportedCount != 2 {
		t.Fatalf("batch1 import failed: %+v err=%v", r1, err)
	}
	// Verify off-budget rows have empty CategoryID (both from parser and from automation hook)
	for _, tx := range r1.Transactions {
		if tx.CategoryID != "" {
			t.Fatalf("off-budget imported tx leaked category_id %q: %+v", tx.CategoryID, tx)
		}
	}

	// Re-importing the exact same CSV without external_id must dedupe BOTH USD and IWDA security rows!
	r1Dup, err := v.ExecuteImportParserWithScript(bud.ID, "", noExtScript, ibkr.ID, "b1.csv", b1, true)
	if err != nil || r1Dup.ImportedCount != 0 || r1Dup.SkippedCount != 2 {
		t.Fatalf("expected 0 imported / 2 skipped on re-import without external_id, got %+v err=%v", r1Dup, err)
	}

	// Importing 100.00 EUR with the SAME date/payee/memo as 100.00 USD must NOT collide!
	batchEUR := "Date,Payee,Memo,Asset,Amount,Units,Price,Category\n" +
		"2026-12-05,Wise Topup,Topup,EUR,100.00,,,\n"
	rEUR, err := v.ExecuteImportParserWithScript(bud.ID, "", noExtScript, ibkr.ID, "eur.csv", base64.StdEncoding.EncodeToString([]byte(batchEUR)), true)
	if err != nil || rEUR.ImportedCount != 1 {
		t.Fatalf("expected 100.00 EUR not to collide with 100.00 USD, got %+v err=%v", rEUR, err)
	}

	// Single SaveTransaction on off-budget IBKR position also must NOT get category from hook!
	savedOff, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID: bud.ID, PositionID: posByCode["USD"].ID, Date: "2026-12-06", Amount: 50000, PayeeName: "Dividend",
	})
	if err != nil {
		t.Fatalf("SaveTransaction off-budget: %v", err)
	}
	if savedOff.CategoryID != "" {
		t.Fatalf("automation hook leaked category_id %q onto off-budget SaveTransaction", savedOff.CategoryID)
	}

	// --- #624: Explicit positionID ("pos:<id>") targeting & open-over-hidden primary position resolution ---
	kraken, err := v.CreateAccount(bud.ID, "Kraken", "InvestmentAccount", "CHF", false, 0)
	if err != nil {
		t.Fatalf("CreateAccount Kraken: %v", err)
	}
	usdAsset, err := v.SaveAsset(SaveAssetRequest{BudgetID: bud.ID, Code: "USD", Name: "USD", Kind: AssetKindCash})
	if err != nil {
		// USD cash asset already exists in budget; look it up.
		allAst, _ := v.GetAssets(bud.ID)
		for i := range allAst {
			if allAst[i].Kind == AssetKindCash && allAst[i].Code == "USD" {
				usdAsset = &allAst[i]
				break
			}
		}
	}
	krakenUSDPos, err := v.CreatePosition(CreatePositionRequest{
		BudgetID: bud.ID, AccountID: kraken.ID, AssetID: usdAsset.ID, OnBudget: false,
	})
	if err != nil {
		t.Fatalf("CreatePosition Kraken USD: %v", err)
	}
	// Hide Kraken's initial CHF position so USD is the only open cash position.
	allPos, _ := v.GetPositions(bud.ID)
	for _, p := range allPos {
		if p.AccountID == kraken.ID && p.AssetCode == "CHF" {
			hid := true
			if _, err := v.UpdatePosition(UpdatePositionRequest{BudgetID: bud.ID, PositionID: p.ID, Hidden: &hid}); err != nil {
				t.Fatalf("hide Kraken CHF: %v", err)
			}
		}
	}
	krakenScript := `
def parse(content, meta):
    return [{"date": "2026-12-06", "amount": 250.75, "payee": "Kraken Deposit", "memo": "USD wire", "cleared": "Cleared"}]
`
	savedParser, err := v.SaveImportParser(bud.ID, "", "Kraken USD CSV", "", "pos:"+krakenUSDPos.ID, "csv", krakenScript)
	if err != nil {
		t.Fatalf("SaveImportParser with pos: prefix: %v", err)
	}
	if savedParser.AccountID != kraken.ID || savedParser.PositionID != krakenUSDPos.ID {
		t.Fatalf("expected savedParser accountId=%s positionId=%s, got %+v", kraken.ID, krakenUSDPos.ID, savedParser)
	}
	kRes, err := v.ExecuteImportParser(bud.ID, savedParser.ID, "pos:"+krakenUSDPos.ID, "kraken.csv", base64.StdEncoding.EncodeToString([]byte("x")), true)
	if err != nil || kRes.ImportedCount != 1 {
		t.Fatalf("ExecuteImportParser pos:<id> failed: %+v err=%v", kRes, err)
	}
	if kRes.Transactions[0].PositionID != krakenUSDPos.ID || kRes.Transactions[0].AccountCurrency != "USD" || kRes.Transactions[0].AmountMinor != 25075 {
		t.Fatalf("expected Kraken USD tx (pos=%s, USD, 25075), got %+v", krakenUSDPos.ID, kRes.Transactions[0])
	}
}
