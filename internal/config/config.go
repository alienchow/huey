package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// EnvDataDir overrides the default per-user Huey Finance application data directory.
// Used for isolated testing and UAT runs so user data is never touched.
const EnvDataDir = "HUEY_DATA_DIR"

// AppConfig stores non-sensitive application preferences such as recent vault locations.
type AppConfig struct {
	LastVaultPath    string   `json:"lastVaultPath"`
	RecentVaultPaths []string `json:"recentVaultPaths"`
	ExtraYNABDirs    []string `json:"extraYnabDirs,omitempty"`
	LastBudgetID     string   `json:"lastBudgetId"`
	DismissedYNAB    bool     `json:"dismissedYnabPrompt"`
}

// AppDataDir returns the per-user data directory for Huey Finance, or HUEY_DATA_DIR if set.
func AppDataDir() (string, error) {
	if custom := strings.TrimSpace(os.Getenv(EnvDataDir)); custom != "" {
		dir := filepath.Clean(custom)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		return dir, nil
	}

	base, err := os.UserConfigDir()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return ".", herr
		}
		base = filepath.Join(home, ".config")
	}
	dir := filepath.Join(base, "HueyFinance")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// DefaultVaultPath returns the default encrypted vault path for new vaults.
func DefaultVaultPath() (string, error) {
	dir, err := AppDataDir()
	if err != nil {
		return "huey-finance.huey.db", err
	}
	return filepath.Join(dir, "huey-finance.huey.db"), nil
}

func configFilePath() (string, error) {
	dir, err := AppDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Load reads AppConfig from disk, returning an empty default if not yet created.
func Load() (*AppConfig, error) {
	p, err := configFilePath()
	if err != nil {
		return &AppConfig{}, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &AppConfig{}, nil
		}
		return &AppConfig{}, err
	}
	var cfg AppConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return &AppConfig{}, nil //nolint:nilerr // intentional fallback on corrupt config
	}
	return &cfg, nil
}

// Save writes AppConfig atomically to disk with 0600 permissions.
func (c *AppConfig) Save() error {
	p, err := configFilePath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "config.json.*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpName)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// RecordVault remembers a vault path as the most recently opened vault.
func (c *AppConfig) RecordVault(vaultPath string) {
	clean := filepath.Clean(vaultPath)
	c.LastVaultPath = clean
	c.RecentVaultPaths = slices.DeleteFunc(c.RecentVaultPaths, func(s string) bool {
		return filepath.Clean(s) == clean
	})
	c.RecentVaultPaths = append([]string{clean}, c.RecentVaultPaths...)
	if len(c.RecentVaultPaths) > 8 {
		c.RecentVaultPaths = c.RecentVaultPaths[:8]
	}
}

// ReplaceVaultPath replaces oldPath with newPath in LastVaultPath and RecentVaultPaths,
// preserving order and removing any stale references to oldPath.
func (c *AppConfig) ReplaceVaultPath(oldPath, newPath string) {
	oldClean := filepath.Clean(oldPath)
	newClean := filepath.Clean(newPath)
	if c.LastVaultPath == "" || filepath.Clean(c.LastVaultPath) == oldClean {
		c.LastVaultPath = newClean
	}
	out := make([]string, 0, len(c.RecentVaultPaths)+1)
	seen := make(map[string]bool, len(c.RecentVaultPaths)+1)
	replaced := false
	for _, p := range c.RecentVaultPaths {
		cp := filepath.Clean(p)
		if cp == oldClean {
			cp = newClean
			replaced = true
		}
		if !seen[cp] {
			seen[cp] = true
			out = append(out, cp)
		}
	}
	if !replaced && !seen[newClean] {
		out = append([]string{newClean}, out...)
	}
	if len(out) > 8 {
		out = out[:8]
	}
	c.RecentVaultPaths = out
}

// RecordYNABDir remembers a user-selected YNAB4 directory across restarts.
func (c *AppConfig) RecordYNABDir(dir string) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return
	}
	c.ExtraYNABDirs = slices.DeleteFunc(c.ExtraYNABDirs, func(s string) bool {
		return filepath.Clean(s) == clean
	})
	c.ExtraYNABDirs = append([]string{clean}, c.ExtraYNABDirs...)
	if len(c.ExtraYNABDirs) > 8 {
		c.ExtraYNABDirs = c.ExtraYNABDirs[:8]
	}
}
