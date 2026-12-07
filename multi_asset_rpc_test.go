package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"huey/internal/vault"
)

func callUATRPC(t *testing.T, handler http.Handler, method string, args ...any) rpcResponse {
	t.Helper()
	rawArgs := make([]json.RawMessage, len(args))
	for i, a := range args {
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatalf("marshal arg %d for %s: %v", i, method, err)
		}
		rawArgs[i] = b
	}
	body, err := json.Marshal(rpcRequest{Args: rawArgs})
	if err != nil {
		t.Fatalf("marshal rpcRequest: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18442/api/"+method, bytes.NewReader(body))
	req.Host = "127.0.0.1:18442"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var resp rpcResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response for %s (status=%d body=%s): %v", method, rec.Code, rec.Body.String(), err)
	}
	if rec.Code != http.StatusOK || resp.Error != "" {
		t.Fatalf("RPC %s failed (status=%d): %s", method, rec.Code, resp.Error)
	}
	return resp
}

func TestMultiAssetRPCsAndHTTPUATBridge(t *testing.T) {
	t.Setenv(vault.EnvDisableLiveFX, "1")
	app := NewApp()
	defer app.LockVault()

	vaultPath := filepath.Join(t.TempDir(), "uat-multi-asset.huey.db")
	if _, err := app.CreateVault(vaultPath, "phase2-pass-123"); err != nil {
		t.Fatalf("CreateVault: %v", err)
	}
	bud, err := app.CreateBudget("Main", "SGD", true)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	ibkr, err := app.CreateAccount(bud.ID, "IBKR", "InvestmentAccount", "USD", false, 5000000)
	if err != nil {
		t.Fatalf("CreateAccount IBKR: %v", err)
	}
	mmfAcc, err := app.CreateAccount(bud.ID, "CashFund", "Savings", "SGD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount CashFund: %v", err)
	}

	handler := newHTTPUATHandler(app, fstest.MapFS{})

	// 1. SaveAsset & GetAssets via HTTP UAT bridge
	saveResp := callUATRPC(t, handler, "SaveAsset", vault.SaveAssetRequest{
		BudgetID:        bud.ID,
		Code:            "VWRA",
		Name:            "Vanguard FTSE All-World",
		Kind:            vault.AssetKindSecurity,
		QuoteCurrency:   "USD",
		Precision:       6,
		ValuationMode:   vault.ValuationManual,
		UnitPriceMicros: 140_000_000,
	})
	vwraBytes, _ := json.Marshal(saveResp.Result)
	var vwra vault.Asset
	if err := json.Unmarshal(vwraBytes, &vwra); err != nil || vwra.ID == "" {
		t.Fatalf("decode VWRA asset: %+v err=%v", vwra, err)
	}

	mmfAsset, err := app.SaveAsset(vault.SaveAssetRequest{
		BudgetID:        bud.ID,
		Code:            "FULLERTON",
		Name:            "Fullerton SGD Cash",
		Kind:            vault.AssetKindSecurity,
		QuoteCurrency:   "SGD",
		Precision:       4,
		ValuationMode:   vault.ValuationManual,
		UnitPriceMicros: 1_100_000,
	})
	if err != nil {
		t.Fatalf("SaveAsset MMF: %v", err)
	}

	// UpsertAssetPrice + GetAssetPriceHistory with limit
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	callUATRPC(t, handler, "UpsertAssetPrice", bud.ID, vwra.ID, "2026-12-01", int64(135_000_000), 0.0, "USD")
	callUATRPC(t, handler, "UpsertAssetPrice", bud.ID, vwra.ID, tomorrow, int64(142_500_000), 0.0, "USD")
	histResp := callUATRPC(t, handler, "GetAssetPriceHistory", bud.ID, vwra.ID, 1)
	histBytes, _ := json.Marshal(histResp.Result)
	var hist []vault.AssetPrice
	if err := json.Unmarshal(histBytes, &hist); err != nil || len(hist) != 1 || hist[0].PriceMicros != 142_500_000 {
		t.Fatalf("expected 1 newest snapshot at 142.5, got %+v err=%v", hist, err)
	}

	// 2. Positions: CreatePosition, GetPositions, UpdatePosition
	vwraPosResp := callUATRPC(t, handler, "CreatePosition", vault.CreatePositionRequest{
		BudgetID:  bud.ID,
		AccountID: ibkr.ID,
		AssetID:   vwra.ID,
		OnBudget:  false,
	})
	vwraPosBytes, _ := json.Marshal(vwraPosResp.Result)
	var vwraPos vault.Position
	if err := json.Unmarshal(vwraPosBytes, &vwraPos); err != nil || vwraPos.ID == "" {
		t.Fatalf("CreatePosition VWRA: %+v err=%v", vwraPos, err)
	}

	positions, err := app.GetPositions(bud.ID)
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	var ibkrUSDPosID string
	for _, p := range positions {
		if p.AccountID == ibkr.ID && p.AssetCode == "USD" {
			ibkrUSDPosID = p.ID
		}
	}
	if ibkrUSDPosID == "" {
		t.Fatalf("expected IBKR USD cash position in %+v", positions)
	}

	noteVal := "Long-term global equity ETF"
	callUATRPC(t, handler, "UpdatePosition", vault.UpdatePositionRequest{
		BudgetID:   bud.ID,
		PositionID: vwraPos.ID,
		Note:       &noteVal,
	})

	// 3. CreateTradeOrConvert (with feeQuantityScaled alias)
	callUATRPC(t, handler, "CreateTradeOrConvert", vault.TradeOrConvertRequest{
		BudgetID:           bud.ID,
		Date:               "2026-12-05",
		FromPositionID:     ibkrUSDPosID,
		FromQuantityScaled: 142500,     // $1,425.00
		ToPositionID:       vwraPos.ID,
		ToQuantityScaled:   10_000_000, // 10.000000 shares
		FeeQuantityScaled:  250,        // $2.50 fee
		Cleared:            "Cleared",
		Memo:               "Buy 10 VWRA",
	})

	// 4. ListTransactionsFiltered by positionId, accountId, and assetId
	byPosResp := callUATRPC(t, handler, "ListTransactionsFiltered", vault.TransactionFilterRequest{
		BudgetID:   bud.ID,
		PositionID: vwraPos.ID,
	})
	byPosBytes, _ := json.Marshal(byPosResp.Result)
	var byPos vault.TransactionListResult
	if err := json.Unmarshal(byPosBytes, &byPos); err != nil || byPos.TotalCount != 1 {
		t.Fatalf("ListTransactionsFiltered by positionId: %+v err=%v", byPos, err)
	}
	if byPos.Transactions[0].AssetCode != "VWRA" || byPos.Transactions[0].QuantityScaled != 10_000_000 {
		t.Fatalf("expected VWRA 10_000_000, got %+v", byPos.Transactions[0])
	}

	byAsset, err := app.ListTransactionsFiltered(vault.TransactionFilterRequest{
		BudgetID: bud.ID,
		AssetID:  vwra.ID,
	})
	if err != nil || byAsset.TotalCount != 1 {
		t.Fatalf("ListTransactionsFiltered by assetId: %+v err=%v", byAsset, err)
	}

	// 5. ReconcilePosition (10 -> 10.5 VWRA)
	recResp := callUATRPC(t, handler, "ReconcilePosition", vault.ReconcilePositionRequest{
		BudgetID:              bud.ID,
		PositionID:            vwraPos.ID,
		StatementQtyScaled:    10_500_000,
		StatementDate:         "2026-12-06",
		Memo:                  "DRIP fractional shares",
		CreateAdjustmentIfDif: true,
	})
	recBytes, _ := json.Marshal(recResp.Result)
	var rec vault.ReconcilePositionResult
	if err := json.Unmarshal(recBytes, &rec); err != nil || rec.DeltaQtyScaled != 500_000 {
		t.Fatalf("ReconcilePosition: %+v err=%v", rec, err)
	}

	// 6. RevaluePositionToMarket with custom memo on an on_budget MMF position
	mmfPos, err := app.CreatePosition(vault.CreatePositionRequest{
		BudgetID:           bud.ID,
		AccountID:          mmfAcc.ID,
		AssetID:            mmfAsset.ID,
		OnBudget:           true,
		OpeningQtyScaled:   1000_0000, // 1000.0000 units @ 1.10 = S$1,100
		OpeningPriceMicros: 1_100_000,
		OpeningDate:        "2026-12-01",
	})
	if err != nil {
		t.Fatalf("CreatePosition MMF: %v", err)
	}
	if err := app.UpsertAssetPrice(bud.ID, mmfAsset.ID, tomorrow, 1_150_000, 0, "SGD"); err != nil {
		t.Fatalf("UpsertAssetPrice MMF: %v", err)
	}
	revResp := callUATRPC(t, handler, "RevaluePositionToMarket", bud.ID, mmfPos.ID, tomorrow, "Dec MMF yield")
	revBytes, _ := json.Marshal(revResp.Result)
	var revTx vault.Transaction
	if err := json.Unmarshal(revBytes, &revTx); err != nil || revTx.BaseAmountMinor != 5000 || revTx.Memo != "Dec MMF yield" {
		t.Fatalf("RevaluePositionToMarket: %+v err=%v", revTx, err)
	}

	// 7. SetCategoryAllocationAssetClass
	groups, err := app.ListCategoryGroups(bud.ID)
	if err != nil || len(groups) == 0 || len(groups[0].Categories) == 0 {
		t.Fatalf("ListCategoryGroups: %+v err=%v", groups, err)
	}
	allocView, err := app.GetAssetAllocation(bud.ID, 0)
	if err != nil || len(allocView.Classes) == 0 {
		t.Fatalf("GetAssetAllocation: %+v err=%v", allocView, err)
	}
	catID := groups[0].Categories[0].ID
	clsID := allocView.Classes[0].ID
	callUATRPC(t, handler, "SetCategoryAllocationAssetClass", bud.ID, catID, clsID)
	callUATRPC(t, handler, "SetCategoryAllocationAssetClass", bud.ID, catID, "")

	// 8. DeletePosition & DeleteAsset
	callUATRPC(t, handler, "DeletePosition", bud.ID, vwraPos.ID)
	callUATRPC(t, handler, "DeleteAsset", bud.ID, vwra.ID)
}
