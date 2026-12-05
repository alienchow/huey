package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestAppConfigEnvIsolationAndRoundTrip(t *testing.T) {
	isoDir := filepath.Join(t.TempDir(), "isolated-huey")
	t.Setenv(EnvDataDir, isoDir)

	dir, err := AppDataDir()
	if err != nil {
		t.Fatalf("AppDataDir failed: %v", err)
	}
	if dir != isoDir {
		t.Fatalf("AppDataDir = %q, want %q", dir, isoDir)
	}

	defVault, err := DefaultVaultPath()
	if err != nil {
		t.Fatalf("DefaultVaultPath failed: %v", err)
	}
	if filepath.Dir(defVault) != isoDir {
		t.Fatalf("DefaultVaultPath = %q, want under %q", defVault, isoDir)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load empty config failed: %v", err)
	}
	for i := 0; i < 12; i++ {
		cfg.RecordVault(filepath.Join(isoDir, fmt.Sprintf("v-%d.huey.db", i)))
	}
	// Duplicate most recent path should deduplicate and stay at index 0.
	dup := filepath.Join(isoDir, "v-5.huey.db")
	cfg.RecordVault(dup)
	if cfg.LastVaultPath != dup || cfg.RecentVaultPaths[0] != dup {
		t.Fatalf("RecordVault did not move %q to front: %+v", dup, cfg.RecentVaultPaths)
	}
	if len(cfg.RecentVaultPaths) != 8 {
		t.Fatalf("RecentVaultPaths len = %d, want 8", len(cfg.RecentVaultPaths))
	}

	if err := cfg.Save(); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	st, err := os.Stat(filepath.Join(isoDir, "config.json"))
	if err != nil {
		t.Fatalf("stat config.json: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.json perms = %o, want 0600", perm)
	}

	reloaded, err := Load()
	if err != nil {
		t.Fatalf("Load after Save failed: %v", err)
	}
	if reloaded.LastVaultPath != dup || len(reloaded.RecentVaultPaths) != 8 {
		t.Fatalf("reloaded config mismatch: %+v", reloaded)
	}
}
