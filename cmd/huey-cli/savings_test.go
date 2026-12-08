package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"huey/internal/vault"
)

func TestHueyCLICategoriesSetSavings(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HUEY_PASSPHRASE", "cli-savings-secret")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	vp := filepath.Join(tmpDir, "savings.huey.db")
	v, err := vault.Create(vp, "cli-savings-secret")
	if err != nil {
		t.Fatal(err)
	}
	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := v.CreateAccount(bud.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(bud.ID, "Investments")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := v.CreateCategory(bud.ID, mc.ID, "Index ETF")
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.SaveTransaction(vault.SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-01",
		Amount:     5_000_000,
		PayeeName:  "Employer",
		CategoryID: vault.CatImmediateIncome,
		Cleared:    "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.SaveTransaction(vault.SaveTransactionRequest{
		BudgetID:   bud.ID,
		AccountID:  acc.ID,
		Date:       "2026-03-05",
		Amount:     -1_000_000,
		PayeeName:  "Vanguard",
		CategoryID: cat.ID,
		Cleared:    "Cleared",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. categories --help lists set-savings
	if code, _, raw := runCLI(t, []string{"categories", "--help"}, ""); code != exitOK || !strings.Contains(raw, "set-savings") {
		t.Fatalf("categories --help missing set-savings: code=%d raw=%q", code, raw)
	}

	// 2. Missing --category returns exitUsage (2)
	if code, env, _ := runCLI(t, []string{"--vault", vp, "categories", "set-savings"}, ""); code != exitUsage || env.OK {
		t.Fatalf("missing --category should exit 2: code=%d env=%+v", code, env)
	}

	// 3. Mark category as savings by name (default --savings=true)
	code, env, raw := runCLI(t, []string{"--vault", vp, "categories", "set-savings", "--category", "Index ETF"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories set-savings failed: code=%d raw=%q", code, raw)
	}
	dataBytes, _ := json.Marshal(env.Data)
	var resp struct {
		CategoryID   string `json:"categoryId"`
		CategoryName string `json:"categoryName"`
		IsSavings    bool   `json:"isSavings"`
	}
	if err := json.Unmarshal(dataBytes, &resp); err != nil {
		t.Fatalf("unmarshal set-savings data: %v", err)
	}
	if resp.CategoryID != cat.ID || resp.CategoryName != "Investments : Index ETF" || !resp.IsSavings {
		t.Fatalf("unexpected set-savings response: %+v", resp)
	}

	// 4. Verify report excludes the $1,000 savings outflow
	code, env, raw = runCLI(t, []string{"--vault", vp, "report", "--start", "2026-03", "--end", "2026-03"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("report failed: code=%d raw=%q", code, raw)
	}
	repBytes, _ := json.Marshal(env.Data)
	var rep vault.ReportData
	if err := json.Unmarshal(repBytes, &rep); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if rep.TotalExpense != 0 || rep.NetSavings != 5_000_000 || rep.SavingsRate != 100.0 {
		t.Fatalf("expected 0 expense & 100%% savings rate, got expense=%d net=%d rate=%v", rep.TotalExpense, rep.NetSavings, rep.SavingsRate)
	}

	// 5. Unmark using alias `savings` and --savings=false by ID
	code, env, raw = runCLI(t, []string{"--vault", vp, "categories", "savings", "--category", cat.ID, "--savings=false"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("categories savings --savings=false failed: code=%d raw=%q", code, raw)
	}
	dataBytes, _ = json.Marshal(env.Data)
	if err := json.Unmarshal(dataBytes, &resp); err != nil {
		t.Fatalf("unmarshal unset-savings data: %v", err)
	}
	if resp.IsSavings {
		t.Fatalf("expected IsSavings=false after unmark")
	}

	// 6. Verify report immediately includes the $1,000 outflow again
	code, env, raw = runCLI(t, []string{"--vault", vp, "report", "--start", "2026-03", "--end", "2026-03"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("report after unmark failed: code=%d raw=%q", code, raw)
	}
	repBytes, _ = json.Marshal(env.Data)
	if err := json.Unmarshal(repBytes, &rep); err != nil {
		t.Fatalf("unmarshal report after unmark: %v", err)
	}
	if rep.TotalExpense != 1_000_000 || rep.NetSavings != 4_000_000 || rep.SavingsRate != 80.0 {
		t.Fatalf("expected 1M expense & 80%% savings rate after unmark, got expense=%d net=%d rate=%v", rep.TotalExpense, rep.NetSavings, rep.SavingsRate)
	}
}
