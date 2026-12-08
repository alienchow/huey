package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"huey/internal/config"
	"huey/internal/vault"
)

func TestHueyCLIVaultAndBudgetRename(t *testing.T) {
	tmpDir := t.TempDir()
	appDir := filepath.Join(tmpDir, "appdata")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUEY_DATA_DIR", appDir)
	t.Setenv("HUEY_PASSPHRASE", "cli-rename-secret-2026")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	origPath := filepath.Join(appDir, "starter.huey.db")
	v, err := vault.Create(origPath, "cli-rename-secret-2026")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.CreateBudget("Initial Budget", "SGD", true); err != nil {
		_ = v.Close()
		t.Fatal(err)
	}
	if _, err := v.CreateBackupSnapshot("cli-snap", false); err != nil {
		_ = v.Close()
		t.Fatal(err)
	}
	_ = v.Close()

	// Record original vault in config so we can verify config.json is updated on CLI rename.
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.RecordVault(origPath)
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	// Help text includes rename for both vault and budget.
	if code, _, raw := runCLI(t, []string{"vault", "--help"}, ""); code != exitOK || !strings.Contains(raw, "vault rename") {
		t.Fatalf("vault --help missing rename: code=%d raw=%q", code, raw)
	}
	if code, _, raw := runCLI(t, []string{"budget", "--help"}, ""); code != exitOK || !strings.Contains(raw, "budget rename") {
		t.Fatalf("budget --help missing rename: code=%d raw=%q", code, raw)
	}

	// Missing --name returns exitUsage (2).
	if code, env, _ := runCLI(t, []string{"--vault", origPath, "vault", "rename"}, ""); code != exitUsage || env.OK {
		t.Fatalf("vault rename without --name should exit 2: code=%d env=%+v", code, env)
	}
	if code, env, _ := runCLI(t, []string{"--vault", origPath, "budget", "rename"}, ""); code != exitUsage || env.OK {
		t.Fatalf("budget rename without --name should exit 2: code=%d env=%+v", code, env)
	}

	// Rename budget via CLI.
	code, env, raw := runCLI(t, []string{"--vault", origPath, "budget", "rename", "--name", "Renamed Family Ledger"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("budget rename failed: code=%d raw=%s", code, raw)
	}
	budMap, ok := env.Data.(map[string]any)
	if !ok || budMap["name"] != "Renamed Family Ledger" {
		t.Fatalf("unexpected budget rename response: %+v", env.Data)
	}

	// Rename vault via CLI.
	code, env, raw = runCLI(t, []string{"--vault", origPath, "vault", "rename", "--name", "household-main"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("vault rename failed: code=%d raw=%s", code, raw)
	}
	wantPath := filepath.Join(appDir, "household-main.huey.db")
	infoMap, ok := env.Data.(map[string]any)
	if !ok || infoMap["path"] != wantPath || infoMap["name"] != "household-main.huey.db" {
		t.Fatalf("unexpected vault rename response: %+v", env.Data)
	}

	// Verify config.json updated LastVaultPath and RecentVaultPaths.
	afterCfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if afterCfg.LastVaultPath != wantPath {
		t.Fatalf("LastVaultPath = %q, want %q", afterCfg.LastVaultPath, wantPath)
	}
	for _, rp := range afterCfg.RecentVaultPaths {
		if rp == origPath {
			t.Fatalf("stale old vault path %q still in RecentVaultPaths: %+v", origPath, afterCfg.RecentVaultPaths)
		}
	}

	// Verify subsequent status and backup list work on the renamed vault.
	code, env, raw = runCLI(t, []string{"--vault", wantPath, "backup", "list"}, "")
	if code != exitOK || !env.OK || !strings.Contains(raw, "cli-snap") {
		t.Fatalf("backup list after vault rename failed: code=%d raw=%s", code, raw)
	}
}
