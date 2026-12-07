package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIMultiAssetParity(t *testing.T) {
	t.Setenv("HUEY_DISABLE_LIVE_FX", "1")
	t.Setenv("HUEY_PASSPHRASE", "cli-ma-pass-123")
	vp := filepath.Join(t.TempDir(), "cli-ma.huey.db")

	runJSON := func(args ...string) map[string]any {
		t.Helper()
		full := append([]string{"--vault", vp}, args...)
		var out, errBuf bytes.Buffer
		code := run(full, strings.NewReader(""), &out, &errBuf)
		if code != exitOK {
			t.Fatalf("huey-cli %v failed (exit=%d): %s", args, code, out.String())
		}
		var env struct {
			OK    bool            `json:"ok"`
			Data  json.RawMessage `json:"data"`
			Error string          `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil || !env.OK {
			t.Fatalf("invalid envelope for %v: %s (err=%v)", args, out.String(), err)
		}
		var m map[string]any
		_ = json.Unmarshal(env.Data, &m)
		return m
	}

	// Verify --help includes new commands
	var helpOut bytes.Buffer
	if code := run([]string{"--help"}, strings.NewReader(""), &helpOut, &bytes.Buffer{}); code != exitOK {
		t.Fatalf("--help failed: %d", code)
	}
	for _, needle := range []string{"assets", "positions", "trade", "link-category"} {
		if !strings.Contains(helpOut.String(), needle) {
			t.Fatalf("--help missing %q:\n%s", needle, helpOut.String())
		}
	}

	// 1. Create vault + accounts
	runJSON("vault", "create", "--budget-name", "Main", "--currency", "SGD", "--defaults")
	runJSON("accounts", "create", "--name", "IBKR", "--type", "InvestmentAccount", "--currency", "USD", "--on-budget=false", "--starting-balance", "5000")
	runJSON("accounts", "create", "--name", "CashFund", "--type", "Savings", "--currency", "SGD", "--on-budget=true", "--starting-balance", "0")

	// 2. assets save | partial update --id | list | set-price | prices
	vwra := runJSON("assets", "save", "--code", "VWRA", "--name", "Vanguard All-World", "--kind", "security", "--quote-currency", "USD", "--precision", "6", "--ticker", "VWRA.L", "--mode", "live_ticker", "--notes", "Core global", "--unit-price", "140.00")
	vwraID := vwra["id"].(string)
	// Partial update by --id must preserve omitted fields (name, ticker, mode, notes, quoteCurrency, precision)!
	vwraUpd := runJSON("assets", "save", "--id", vwraID, "--unit-price", "141.00")
	if vwraUpd["name"] != "Vanguard All-World" || vwraUpd["ticker"] != "VWRA.L" || vwraUpd["valuationMode"] != "live_ticker" || vwraUpd["notes"] != "Core global" || int64(vwraUpd["unitPriceMicros"].(float64)) != 141_000_000 {
		t.Fatalf("partial assets save --id wiped omitted fields: %+v", vwraUpd)
	}
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	runJSON("assets", "set-price", "--asset", "VWRA", "--date", tomorrow, "--price", "142.50")

	var pricesOut bytes.Buffer
	if code := run([]string{"--vault", vp, "assets", "prices", "--asset", "VWRA", "--limit", "1"}, strings.NewReader(""), &pricesOut, &bytes.Buffer{}); code != exitOK {
		t.Fatalf("assets prices failed: %s", pricesOut.String())
	}
	if !strings.Contains(pricesOut.String(), "142500000") {
		t.Fatalf("expected 142500000 in assets prices: %s", pricesOut.String())
	}

	// 3. positions create | list | update
	vwraPos := runJSON("positions", "create", "--account", "IBKR", "--asset", "VWRA", "--on-budget=false", "--in-allocation=true")
	vwraPosID := vwraPos["id"].(string)
	runJSON("positions", "update", "--position", "IBKR:VWRA", "--note", "Core ETF")

	// 4. tx trade (IBKR:USD -> IBKR:VWRA with $2.50 fee)
	trade := runJSON("tx", "trade",
		"--from-position", "IBKR:USD", "--from-qty", "1425.00",
		"--to-position", "IBKR:VWRA", "--to-qty", "10",
		"--fee", "2.50", "--date", "2026-12-05", "--memo", "Buy 10 VWRA")
	if trade["fromTx"] == nil || trade["toTx"] == nil {
		t.Fatalf("expected fromTx and toTx: %+v", trade)
	}

	// 5. tx list --position & tx list --asset
	posList := runJSON("tx", "list", "--position", "IBKR:VWRA")
	if int(posList["totalCount"].(float64)) != 1 {
		t.Fatalf("expected 1 tx in IBKR:VWRA, got %+v", posList)
	}
	assetList := runJSON("tx", "list", "--asset", vwraID)
	if int(assetList["totalCount"].(float64)) != 1 {
		t.Fatalf("expected 1 tx for VWRA asset, got %+v", assetList)
	}

	// 6. tx add --position & tx update --position
	added := runJSON("tx", "add", "--position", "IBKR:VWRA", "--qty", "2.5", "--unit-price", "143.00", "--date", "2026-12-06", "--payee", "DRIP", "--cleared", "Cleared")
	addedID := added["id"].(string)
	runJSON("tx", "update", "--id", addedID, "--position", vwraPosID, "--memo", "Updated DRIP")

	// 7. positions reconcile (12.5 -> 13.0)
	rec := runJSON("positions", "reconcile", "--position", "IBKR:VWRA", "--qty", "13", "--date", "2026-12-06", "--memo", "Match broker")
	if int64(rec["deltaQuantityScaled"].(float64)) != 500_000 {
		t.Fatalf("expected delta 500_000, got %+v", rec)
	}

	// 8. positions revalue on an on-budget MMF
	runJSON("assets", "save", "--code", "MMF", "--name", "Cash Fund", "--kind", "security", "--quote-currency", "SGD", "--precision", "4", "--unit-price", "1.10")
	runJSON("positions", "create", "--account", "CashFund", "--asset", "MMF", "--on-budget=true", "--opening-qty", "1000", "--opening-price", "1.10", "--opening-date", "2026-12-01")
	runJSON("assets", "set-price", "--asset", "MMF", "--date", tomorrow, "--price", "1.15")
	rev := runJSON("positions", "revalue", "--position", "CashFund:MMF", "--date", tomorrow, "--memo", "Yield")
	if int64(rev["baseAmountMinor"].(float64)) != 5000 {
		t.Fatalf("expected revalue baseAmountMinor=5000, got %+v", rev)
	}

	// 9. allocation link-category
	linkRes := runJSON("allocation", "link-category", "--category", "Groceries", "--asset-class", "Cash & Equivalents")
	if linkRes["assetClassId"] == "" {
		t.Fatalf("expected linked assetClassId, got %+v", linkRes)
	}
	unlinkRes := runJSON("allocation", "link-category", "--category", "Groceries", "--asset-class", "none")
	if unlinkRes["assetClassId"] != "" {
		t.Fatalf("expected empty assetClassId after unlink, got %+v", unlinkRes)
	}

	// 10. positions delete & assets delete
	runJSON("positions", "delete", "--position", "IBKR:VWRA")
	runJSON("assets", "delete", "--asset", "VWRA")
}
