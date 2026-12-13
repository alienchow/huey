package main

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"huey/internal/vault"
)

func TestCLIPortfolioMultiPortfolioParity(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "cli_portfolio.huey.db")
	t.Setenv("HUEY_PASSPHRASE", "cli-pass-1234")

	// 1. Create vault + budget + account + 18-decimal ETH holding.
	v, err := vault.Create(vaultPath, "cli-pass-1234")
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("create budget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Cold Wallet", "InvestmentAccount", "USD", false, 0)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	eth, err := v.SaveAsset(vault.SaveAssetRequest{
		BudgetID: bud.ID, Code: "ETH", Name: "Ethereum", Kind: vault.AssetKindSecurity,
		QuoteCurrency: "USD", Precision: 18, UnitPriceDecimal: "2500",
	})
	if err != nil {
		t.Fatalf("save ETH: %v", err)
	}
	if _, err := v.CreatePosition(vault.CreatePositionRequest{
		BudgetID: bud.ID, AccountID: acc.ID, AssetID: eth.ID,
		OpeningUnitsDecimal: "2.000000000000000000", OpeningUnitPriceDecimal: "2500", OpeningDate: "2026-01-01",
	}); err != nil {
		t.Fatalf("create ETH pos: %v", err)
	}
	_ = v.Close()

	runOK := func(args ...string) map[string]any {
		t.Helper()
		full := append([]string{"--vault", vaultPath}, args...)
		code, env, raw := runCLI(t, full, "")
		if code != 0 || !env.OK {
			t.Fatalf("huey-cli %v failed (code=%d): raw=%s", args, code, raw)
		}
		b, _ := json.Marshal(env.Data)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}

	// Create portfolio, variable, class, earmark, priorities, evaluate.
	p := runOK("portfolio", "create", "--name", "Crypto Core", "--base-currency", "USD")
	pID := p["id"].(string)
	if pID == "" {
		t.Fatalf("expected portfolio id")
	}

	runOK("portfolio", "set-var", "--portfolio", "Crypto Core", "--name", "age", "--value", "30")
	runOK("portfolio", "save-class", "--portfolio", "Crypto Core", "--name", "Digital Assets", "--formula", "100")
	runOK("portfolio", "earmark", "--portfolio", "Crypto Core", "--class", "Digital Assets", "--asset", "ETH", "--mode", "percent", "--amount", "80")
	runOK("portfolio", "set-priorities", "--portfolio", "Crypto Core", "--class", "Digital Assets", "--accounts", acc.ID)

	// Exceeding 100% cap via CLI must exit with code 1 and ok=false.
	p2 := runOK("portfolio", "create", "--name", "Sidecar", "--base-currency", "USD")
	_ = p2
	runOK("portfolio", "save-class", "--portfolio", "Sidecar", "--name", "Alt", "--formula", "100")
	code, _, raw := runCLI(t, []string{"--vault", vaultPath, "portfolio", "earmark", "--portfolio", "Sidecar", "--class", "Alt", "--asset", "ETH", "--mode", "percent", "--amount", "30"}, "")
	if code != 1 {
		t.Fatalf("expected exit code 1 for >100%% cap violation, got %d (raw=%s)", code, raw)
	}

	eval := runOK("portfolio", "evaluate", "--portfolio", "Crypto Core", "--new-cash", "1000")
	if eval["totalValueBaseDecimal"] != "4000.00" || eval["projectedValueBaseDecimal"] != "5000.00" {
		t.Fatalf("unexpected CLI evaluate totals: %+v", eval)
	}

	// Verify 18dp crypto commands (>MaxInt64 wei) work end-to-end via CLI without int64 overflow.
	runOK("assets", "save", "--code", "SOLX", "--name", "MicroToken", "--kind", "security", "--precision", "18", "--unit-price", "3000.123456789012")
	posData := runOK("positions", "create", "--account", acc.ID, "--asset", "SOLX", "--opening-qty", "10.5", "--opening-price", "3000.123456789012")
	posID := posData["id"].(string)
	runOK("positions", "reconcile", "--position", posID, "--qty", "10.500000000000000001")

	// Verify account-scoped earmark via CLI (--account flag and `earmark save` alias) + liability rejection.
	vAcc, err := vault.Open(vaultPath, "cli-pass-1234")
	if err != nil {
		t.Fatalf("reopen vault for account-scoped CLI test: %v", err)
	}
	accProp, err := vAcc.CreateAccount(bud.ID, "HDB Value", "OtherAsset", "USD", false, 500_000_000)
	if err != nil {
		t.Fatalf("create HDB Value: %v", err)
	}
	accCard, err := vAcc.CreateAccount(bud.ID, "UOB Card", "CreditCard", "USD", false, -1_500_000)
	if err != nil {
		t.Fatalf("create UOB Card: %v", err)
	}
	_ = vAcc.Close()

	runOK("portfolio", "save-class", "--portfolio", "Sidecar", "--name", "Real Estate", "--formula", "0")
	emAcc := runOK("portfolio", "earmark", "save", "--portfolio", "Sidecar", "--class", "Real Estate", "--asset", "USD", "--account", accProp.ID, "--mode", "percent", "--amount", "100")
	if emAcc["accountId"] != accProp.ID || emAcc["accountName"] != "HDB Value" {
		t.Fatalf("expected accountId=%s accountName='HDB Value', got %+v", accProp.ID, emAcc)
	}
	codeCard, _, rawCard := runCLI(t, []string{"--vault", vaultPath, "portfolio", "earmark", "--portfolio", "Sidecar", "--class", "Real Estate", "--asset", "USD", "--account", accCard.ID, "--mode", "percent", "--amount", "100"}, "")
	if codeCard != 1 {
		t.Fatalf("expected exit code 1 when earmarking CreditCard via CLI, got %d (raw=%s)", codeCard, rawCard)
	}

	// Verify vault-global `portfolio` commands succeed on a 0-budget vault.
	emptyPath := filepath.Join(t.TempDir(), "empty_budgets.huey.db")
	ev, err := vault.Create(emptyPath, "cli-pass-1234")
	if err != nil {
		t.Fatalf("create empty vault: %v", err)
	}
	_ = ev.Close()
	c0, env0, raw0 := runCLI(t, []string{"--vault", emptyPath, "portfolio", "create", "--name", "Global Zero-Budget", "--base-currency", "USD"}, "")
	if c0 != 0 || !env0.OK {
		t.Fatalf("expected portfolio create on 0-budget vault to succeed, got code=%d raw=%s", c0, raw0)
	}
}
