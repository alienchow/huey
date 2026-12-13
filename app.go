package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"huey/internal/config"
	"huey/internal/vault"
	"huey/internal/ynab4"
)

const AppVersion = "1.0.0"

// StartupState provides everything the Splash Screen and App Shell need on launch.
type StartupState struct {
	DetectedVaults   []vault.DetectedVault `json:"detectedVaults"`
	DefaultVaultPath string                `json:"defaultVaultPath"`
	DetectedYNAB     []ynab4.DetectedYNAB  `json:"detectedYNAB"`
	AppVersion       string                `json:"appVersion"`
	VaultUnlocked    bool                  `json:"vaultUnlocked"`
	VaultInfo        *vault.VaultInfo      `json:"vaultInfo,omitempty"`
}

// App is the Wails v2 backend controller bound to the desktop UI and HTTP UAT bridge.
type App struct {
	mu                sync.RWMutex
	ctx               context.Context
	vault             *vault.Vault
	cfg               *config.AppConfig
	extraYNABDirs     []string
	fxCancel          context.CancelFunc
	fxWG              sync.WaitGroup
	watchCancel       context.CancelFunc
	watchWG           sync.WaitGroup
	watchMu           sync.Mutex
	lastDataVer       int64
	externalChangeSeq atomic.Int64
	reportMu          sync.Mutex
	reportCancel      context.CancelFunc
	reportSeq         uint64
}

// NewApp creates a new App controller with loaded local preferences.
func NewApp() *App {
	cfg, _ := config.Load()
	if cfg == nil {
		cfg = &config.AppConfig{}
	}
	var extraDirs []string
	if len(cfg.ExtraYNABDirs) > 0 {
		extraDirs = append(extraDirs, cfg.ExtraYNABDirs...)
	}
	return &App{cfg: cfg, extraYNABDirs: extraDirs}
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
}

func (a *App) shutdown(_ context.Context) {
	_ = a.LockVault()
}

func (a *App) currentVault() (*vault.Vault, error) {
	a.mu.RLock()
	v := a.vault
	a.mu.RUnlock()
	if v == nil {
		return nil, vault.ErrVaultLocked
	}
	if replaced, err := v.ReloadIfReplaced(); err == nil && replaced {
		if ver, verr := v.DataVersion(); verr == nil {
			a.watchMu.Lock()
			a.lastDataVer = ver
			a.watchMu.Unlock()
		}
		a.emitExternalChange()
	}
	return v, nil
}

func (a *App) importedSourcePaths() []string {
	v, err := a.currentVault()
	if err != nil {
		return nil
	}
	paths, err := v.ListImportedYNABSources()
	if err != nil {
		return nil
	}
	return paths
}

func (a *App) extraYNABDirsCopy() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.extraYNABDirs) == 0 {
		return nil
	}
	out := make([]string, len(a.extraYNABDirs))
	copy(out, a.extraYNABDirs)
	return out
}

func (a *App) rememberYNABDir(dir string) {
	clean := filepath.Clean(dir)
	a.mu.Lock()
	defer a.mu.Unlock()
	found := false
	for _, existing := range a.extraYNABDirs {
		if existing == clean {
			found = true
			break
		}
	}
	if !found {
		a.extraYNABDirs = append(a.extraYNABDirs, clean)
	}
	if a.cfg == nil {
		a.cfg, _ = config.Load()
		if a.cfg == nil {
			a.cfg = &config.AppConfig{}
		}
	}
	a.cfg.RecordYNABDir(clean)
	_ = a.cfg.Save()
}

// GetStartupState returns detected vaults, default new-vault path, detected legacy budget bundles, and unlock status.
func (a *App) GetStartupState() StartupState {
	defPath, _ := config.DefaultVaultPath()
	state := StartupState{
		DetectedVaults:   vault.DetectVaults(),
		DefaultVaultPath: defPath,
		DetectedYNAB:     ynab4.DetectBundles(a.importedSourcePaths(), a.extraYNABDirsCopy()...),
		AppVersion:       AppVersion,
	}
	if v, err := a.currentVault(); err == nil {
		if info, ierr := v.Info(); ierr == nil {
			state.VaultUnlocked = true
			state.VaultInfo = info
		}
	}
	return state
}

// DetectVaults scans known directories for compatible encrypted Huey Finance vaults.
func (a *App) DetectVaults() []vault.DetectedVault {
	return vault.DetectVaults()
}

func (a *App) stopFXRefreshLoop() {
	a.mu.Lock()
	cancel := a.fxCancel
	a.fxCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.fxWG.Wait()
}

func (a *App) startFXRefreshLoop(v *vault.Vault) {
	a.stopFXRefreshLoop()
	if v == nil || strings.TrimSpace(os.Getenv(vault.EnvDisableLiveFX)) == "1" {
		return
	}
	loopCtx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.fxCancel = cancel
	a.fxWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.fxWG.Done()
		_, _ = v.RefreshLiveFXRates(loopCtx)

		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				_, _ = v.RefreshLiveFXRates(loopCtx)
			}
		}
	}()
}

func (a *App) stopVaultWatcher() {
	a.mu.Lock()
	cancel := a.watchCancel
	a.watchCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.watchWG.Wait()
	a.watchMu.Lock()
	a.lastDataVer = 0
	a.watchMu.Unlock()
}

func (a *App) emitExternalChange() {
	seq := a.externalChangeSeq.Add(1)
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx != nil {
		wailsRuntime.EventsEmit(ctx, "vault:external-change", seq)
	}
}

func (a *App) pollExternalVaultChange(v *vault.Vault) {
	if v == nil {
		return
	}
	if replaced, err := v.ReloadIfReplaced(); err == nil && replaced {
		if ver, verr := v.DataVersion(); verr == nil {
			a.watchMu.Lock()
			a.lastDataVer = ver
			a.watchMu.Unlock()
		}
		a.emitExternalChange()
		return
	}
	curVer, err := v.DataVersion()
	if err != nil {
		return
	}
	a.watchMu.Lock()
	prev := a.lastDataVer
	if curVer == prev {
		a.watchMu.Unlock()
		return
	}
	increased := prev > 0 && curVer > prev
	a.lastDataVer = curVer
	a.watchMu.Unlock()

	if increased {
		a.emitExternalChange()
	}
}

func (a *App) startVaultWatcher(v *vault.Vault) {
	a.stopVaultWatcher()
	if v == nil {
		return
	}
	if initVer, err := v.DataVersion(); err == nil {
		a.watchMu.Lock()
		a.lastDataVer = initVer
		a.watchMu.Unlock()
	}
	loopCtx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.watchCancel = cancel
	a.watchWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer a.watchWG.Done()
		ticker := time.NewTicker(750 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				a.pollExternalVaultChange(v)
			}
		}
	}()
}

// GetVaultChangeSeq returns the monotonically increasing sequence number of external vault writes
// detected via SQLite PRAGMA data_version (e.g., from huey-cli).
func (a *App) GetVaultChangeSeq() int64 {
	if v, err := a.currentVault(); err == nil {
		a.pollExternalVaultChange(v)
	}
	return a.externalChangeSeq.Load()
}

// CreateVault creates, encrypts, and unlocks a brand-new Huey Finance SQLite vault.
func (a *App) CreateVault(filePath, password string) (*vault.VaultInfo, error) {
	v, err := vault.Create(filePath, password)
	if err != nil {
		return nil, err
	}
	info, err := v.Info()
	if err != nil {
		_ = v.Close()
		return nil, err
	}

	a.stopVaultWatcher()
	a.stopFXRefreshLoop()
	a.mu.Lock()
	if a.vault != nil {
		_ = a.vault.Close()
	}
	a.vault = v
	if a.cfg == nil {
		a.cfg, _ = config.Load()
		if a.cfg == nil {
			a.cfg = &config.AppConfig{}
		}
	}
	a.cfg.RecordVault(v.Path())
	_ = a.cfg.Save()
	a.mu.Unlock()

	a.startFXRefreshLoop(v)
	a.startVaultWatcher(v)
	return info, nil
}

// UnlockVault decrypts and opens an existing Huey Finance SQLite vault.
func (a *App) UnlockVault(filePath, password string) (*vault.VaultInfo, error) {
	v, err := vault.Open(filePath, password)
	if err != nil {
		return nil, err
	}
	info, err := v.Info()
	if err != nil {
		_ = v.Close()
		return nil, err
	}

	a.stopVaultWatcher()
	a.stopFXRefreshLoop()
	a.mu.Lock()
	if a.vault != nil {
		_ = a.vault.Close()
	}
	a.vault = v
	if a.cfg == nil {
		a.cfg, _ = config.Load()
		if a.cfg == nil {
			a.cfg = &config.AppConfig{}
		}
	}
	a.cfg.RecordVault(v.Path())
	_ = a.cfg.Save()
	a.mu.Unlock()

	a.startFXRefreshLoop(v)
	a.startVaultWatcher(v)
	return info, nil
}

// LockVault stops background FX refresh and vault watcher, closes the open vault, and scrubs key material from memory.
func (a *App) LockVault() error {
	a.cancelInFlightReport()
	a.stopVaultWatcher()
	a.stopFXRefreshLoop()
	a.mu.Lock()
	v := a.vault
	a.vault = nil
	a.mu.Unlock()
	if v != nil {
		return v.Close()
	}
	return nil
}

// GetVaultInfo returns metadata for the currently unlocked vault.
func (a *App) GetVaultInfo() (*vault.VaultInfo, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.Info()
}

// ChangeVaultPassword atomically re-encrypts the open vault with a new password and fresh random salt.
func (a *App) ChangeVaultPassword(currentPassword, newPassword string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	if err := v.ChangePassword(currentPassword, newPassword); err != nil {
		return err
	}
	// Refresh watcher baseline immediately since ChangePassword swaps v.db (resetting PRAGMA data_version to 1).
	if ver, verr := v.DataVersion(); verr == nil {
		a.watchMu.Lock()
		a.lastDataVer = ver
		a.watchMu.Unlock()
	}
	return nil
}

// RenameVault safely renames the active encrypted .huey.db vault file, its .salt sidecar,
// and its backup directory on disk, updates recent-vault config, and refreshes the live watcher.
func (a *App) RenameVault(newName string) (*vault.VaultInfo, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	oldPath := v.Path()

	// Pause the live-sync watcher while the file handle is closed/reopened so it never observes a transient missing path.
	a.stopVaultWatcher()
	defer func() {
		a.mu.RLock()
		cur := a.vault
		a.mu.RUnlock()
		if cur == v {
			a.startVaultWatcher(v)
		}
	}()

	info, err := v.Rename(newName)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	if a.cfg == nil {
		a.cfg, _ = config.Load()
		if a.cfg == nil {
			a.cfg = &config.AppConfig{}
		}
	}
	a.cfg.ReplaceVaultPath(oldPath, info.Path)
	_ = a.cfg.Save()
	a.mu.Unlock()

	return &info, nil
}

// BrowseVaultFile opens a native file dialog to select an existing encrypted Huey vault.
func (a *App) BrowseVaultFile() (string, error) {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx == nil {
		return "", nil
	}
	defDir, _ := config.AppDataDir()
	return wailsRuntime.OpenFileDialog(ctx, wailsRuntime.OpenDialogOptions{
		Title:            "Select Encrypted Huey Vault",
		DefaultDirectory: defDir,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Huey Finance Vaults (*.huey.db, *.db)", Pattern: "*.db;*.hueydb"},
		},
	})
}

// BrowseNewVaultPath opens a native save dialog to choose a destination for a new encrypted vault.
func (a *App) BrowseNewVaultPath() (string, error) {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx == nil {
		return "", nil
	}
	defPath, _ := config.DefaultVaultPath()
	return wailsRuntime.SaveFileDialog(ctx, wailsRuntime.SaveDialogOptions{
		Title:            "Create New Encrypted Huey Vault",
		DefaultDirectory: filepath.Dir(defPath),
		DefaultFilename:  filepath.Base(defPath),
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Huey Finance Vault (*.huey.db)", Pattern: "*.huey.db"},
		},
	})
}

// BrowseYNABFolder opens a native directory picker to locate a legacy budget bundle or its parent folder.
func (a *App) BrowseYNABFolder() (string, error) {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx == nil {
		return "", nil
	}
	return wailsRuntime.OpenDirectoryDialog(ctx, wailsRuntime.OpenDialogOptions{
		Title: "Select Legacy Budget Folder",
	})
}

// DetectYNAB4 scans standard locations (plus any previously scanned folders) for classic .ynab4 bundles.
func (a *App) DetectYNAB4() []ynab4.DetectedYNAB {
	return ynab4.DetectBundles(a.importedSourcePaths(), a.extraYNABDirsCopy()...)
}

// ScanYNAB4Folder scans either a single .ynab4 bundle or a parent folder containing multiple *.ynab4 bundles.
func (a *App) ScanYNAB4Folder(path string) ([]ynab4.DetectedYNAB, error) {
	bundles, err := ynab4.ScanFolder(path, a.importedSourcePaths())
	if err != nil {
		return nil, err
	}
	a.rememberYNABDir(path)
	return bundles, nil
}

// PreviewYNAB4 inspects a specific .ynab4 bundle path and returns preview metadata.
func (a *App) PreviewYNAB4(path string) (*ynab4.DetectedYNAB, error) {
	return ynab4.PreviewBundle(path, a.importedSourcePaths())
}

// ImportYNAB4 parses and imports a classic .ynab4 bundle into the unlocked vault.
func (a *App) ImportYNAB4(path, customName string) (*vault.Budget, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return ynab4.ImportBundle(v, path, customName)
}

// ListBudgets returns all budgets inside the unlocked vault.
func (a *App) ListBudgets() ([]vault.Budget, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListBudgets()
}

// CreateBudget creates a new native budget inside the unlocked vault.
func (a *App) CreateBudget(name, currencyCode string, withDefaults bool) (*vault.Budget, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreateBudget(name, currencyCode, withDefaults)
}

// RenameBudget updates the display name of an existing budget inside the unlocked vault.
func (a *App) RenameBudget(budgetID, newName string) (*vault.Budget, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	bud, err := v.RenameBudget(budgetID, newName)
	if err != nil {
		return nil, err
	}
	return &bud, nil
}

// DeleteBudget removes a budget and all of its data from the unlocked vault.
func (a *App) DeleteBudget(budgetID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteBudget(budgetID)
}

// SetBaseCurrency updates the unified budget's Base Currency and re-normalizes FX rates.
func (a *App) SetBaseCurrency(currencyCode string) (*vault.Budget, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SetBaseCurrency(currencyCode)
}

// ListFXRates returns all currency exchange rates relative to the vault's Base Currency.
func (a *App) ListFXRates() ([]vault.FXRate, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListFXRates()
}

// SetFXRate sets the exchange rate (1 currencyCode = rateToBase Base Currency).
func (a *App) SetFXRate(currencyCode string, rateToBase float64) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetFXRate(currencyCode, rateToBase)
}

// RefreshFXRates fetches live online FX rates, caches them in the encrypted vault, and returns the updated list.
func (a *App) RefreshFXRates() ([]vault.FXRate, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.RefreshLiveFXRates(context.Background())
}

// GetBudgetMonth computes the zero-based monthly budget view for a given YYYY-MM month.
func (a *App) GetBudgetMonth(budgetID, month string) (*vault.BudgetMonthView, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.GetBudgetMonth(budgetID, month)
}

// SetCategoryBudget updates the budgeted milliunits for a category in a YYYY-MM month.
func (a *App) SetCategoryBudget(budgetID, month, categoryID string, budgeted int64) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetCategoryBudget(budgetID, month, categoryID, budgeted)
}

// SetOverspendingHandling toggles "Confined" (red arrow) vs default carryover for a category/month.
func (a *App) SetOverspendingHandling(budgetID, month, categoryID, handling string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetOverspendingHandling(budgetID, month, categoryID, handling)
}

// SetCategoryTarget sets or clears (when target == nil) the optional fixed monthly target amount on a category.
func (a *App) SetCategoryTarget(budgetID, categoryID string, target *int64) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetCategoryTarget(budgetID, categoryID, target)
}

// SetCategoryAutofill configures a category's monthly autofill mode ("", "target", "recurring", "avg")
// and its mode-specific parameter (target milliunits for "target", lookback avgMonths for "avg").
func (a *App) SetCategoryAutofill(budgetID, categoryID, mode string, target *int64, avgMonths int) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetCategoryAutofill(budgetID, categoryID, mode, target, avgMonths)
}

// SetCategorySavings marks or unmarks a category as Savings / Investing (excluded from Expenses in Analytics).
func (a *App) SetCategorySavings(budgetID, categoryID string, isSavings bool) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetCategorySavings(budgetID, categoryID, isSavings)
}

// AutoBudgetMonth calculates and sets budgeted allocations for a YYYY-MM month from category targets.
func (a *App) AutoBudgetMonth(budgetID, month string) (*vault.AutoBudgetResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.AutoBudgetMonth(budgetID, month)
}

// ListAccounts lists all accounts and balances for a budget.
func (a *App) ListAccounts(budgetID string) ([]vault.Account, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListAccounts(budgetID)
}

// CreateAccount adds a new account (with native currencyCode) and optional starting balance to the unified budget.
func (a *App) CreateAccount(budgetID, name, accountType, currencyCode string, onBudget bool, startingBalance int64) (*vault.Account, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreateAccount(budgetID, name, accountType, currencyCode, onBudget, startingBalance)
}

// UpdateAccount updates an account's name, type, currencyCode, budget status, and hidden flag.
func (a *App) UpdateAccount(budgetID, accountID, name, accountType, currencyCode string, onBudget, hidden bool) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.UpdateAccount(budgetID, accountID, name, accountType, currencyCode, onBudget, hidden)
}

// DeleteAccount deletes an account and unlinks any paired transfer transactions.
func (a *App) DeleteAccount(budgetID, accountID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteAccount(budgetID, accountID)
}

// ListCategoryGroups returns master categories and nested subcategories for a budget.
func (a *App) ListCategoryGroups(budgetID string) ([]vault.MasterCategory, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListCategoryGroups(budgetID)
}

// CreateMasterCategory adds a new category group to a budget.
func (a *App) CreateMasterCategory(budgetID, name string) (*vault.MasterCategory, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreateMasterCategory(budgetID, name)
}

// UpdateMasterCategory renames or hides/unhides a master category group.
func (a *App) UpdateMasterCategory(budgetID, masterCategoryID, name string, hidden bool) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.UpdateMasterCategory(budgetID, masterCategoryID, name, hidden)
}

// CreateCategory adds a new subcategory under a master category.
func (a *App) CreateCategory(budgetID, masterCategoryID, name string) (*vault.Category, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreateCategory(budgetID, masterCategoryID, name)
}

// UpdateCategory renames or hides/unhides a category.
func (a *App) UpdateCategory(budgetID, categoryID, name string, hidden bool) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.UpdateCategory(budgetID, categoryID, name, hidden)
}

// DeleteCategory removes a category and cleans up its references.
func (a *App) DeleteCategory(budgetID, categoryID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteCategory(budgetID, categoryID)
}

// MergeCategories merges sourceCategoryID into targetCategoryID atomically.
func (a *App) MergeCategories(budgetID, sourceCategoryID, targetCategoryID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.MergeCategories(budgetID, sourceCategoryID, targetCategoryID)
}

// ListPayees returns all payees for a budget.
func (a *App) ListPayees(budgetID string) ([]vault.Payee, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPayees(budgetID)
}

// ListTransactions queries transactions with optional account, search, and category filters.
func (a *App) ListTransactions(budgetID, accountID, search, categoryID string, limit, offset int) (*vault.TransactionListResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListTransactions(budgetID, accountID, search, categoryID, limit, offset)
}

// SaveTransaction creates or updates a transaction (including splits and paired transfers).
func (a *App) SaveTransaction(req vault.SaveTransactionRequest) (*vault.Transaction, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveTransaction(req)
}

// ToggleCleared cycles a transaction between Uncleared, Cleared, and Reconciled.
func (a *App) ToggleCleared(budgetID, txID string) (string, error) {
	v, err := a.currentVault()
	if err != nil {
		return "", err
	}
	return v.ToggleCleared(budgetID, txID)
}

// UpdateTransactionFXRate overrides a transaction's frozen point-in-time FX rate and recomputes frozen base minor units.
func (a *App) UpdateTransactionFXRate(txID string, fxRate float64) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.UpdateTransactionFXRate(txID, fxRate)
}

// DeleteTransaction deletes a transaction and its linked transfer counterparty if any.
func (a *App) DeleteTransaction(budgetID, txID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteTransaction(budgetID, txID)
}

// ListScheduledTransactions lists upcoming scheduled transactions ordered by date ASC.
func (a *App) ListScheduledTransactions(budgetID, accountID string) ([]vault.ScheduledTransaction, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListScheduledTransactions(budgetID, accountID)
}

// SaveScheduledTransaction creates or updates a scheduled transaction.
func (a *App) SaveScheduledTransaction(req vault.SaveScheduledTransactionRequest) (*vault.ScheduledTransaction, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveScheduledTransaction(req)
}

// DeleteScheduledTransaction removes a scheduled transaction.
func (a *App) DeleteScheduledTransaction(budgetID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteScheduledTransaction(budgetID, id)
}

// EnterScheduledTransactionNow posts the scheduled transaction into the ledger and advances/removes it.
func (a *App) EnterScheduledTransactionNow(budgetID, id string) (*vault.Transaction, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.EnterScheduledTransactionNow(budgetID, id)
}

// ProcessDueScheduledTransactions atomically posts all due occurrences (date <= asOfDate)
// of scheduled transactions in budgetID and returns the count of newly posted transactions.
func (a *App) ProcessDueScheduledTransactions(budgetID, asOfDate string) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.ProcessDueScheduledTransactions(budgetID, asOfDate)
}

func (a *App) cancelInFlightReport() {
	a.reportMu.Lock()
	cancel := a.reportCancel
	a.reportCancel = nil
	a.reportMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// GetReport computes analytics and trends for a YYYY-MM month range, cancelling any superseded report scan.
func (a *App) GetReport(budgetID, startMonth, endMonth string) (*vault.ReportData, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	reportCtx, cancel := context.WithCancel(context.Background())
	a.reportMu.Lock()
	prev := a.reportCancel
	a.reportSeq++
	mySeq := a.reportSeq
	a.reportCancel = cancel
	a.reportMu.Unlock()
	if prev != nil {
		prev()
	}
	defer func() {
		a.reportMu.Lock()
		if a.reportSeq == mySeq {
			a.reportCancel = nil
		}
		a.reportMu.Unlock()
		cancel()
	}()
	return v.GetReportContext(reportCtx, budgetID, startMonth, endMonth)
}

// GetAssetAllocation computes the multi-currency investment asset allocation and rebalancing plan.
func (a *App) GetAssetAllocation(budgetID string, newCashMinor int64) (*vault.AssetAllocationView, error) {
	// Abort any superseded Analytics report scan immediately so Asset Allocation never waits behind it.
	a.cancelInFlightReport()
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.GetAssetAllocation(budgetID, newCashMinor)
}

// SaveAssetClass creates or updates an investment asset class (fixed or variable) with optional target formula.
func (a *App) SaveAssetClass(budgetID, id, name, color string, targetPctBps int64, sortOrder int, assetKind, targetFormula string) (*vault.AssetClass, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveAssetClass(budgetID, id, name, color, targetPctBps, sortOrder, assetKind, targetFormula)
}

// DeleteAssetClass removes an asset class that has no assigned holdings.
func (a *App) DeleteAssetClass(budgetID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteAssetClass(budgetID, id)
}

// SaveInvestmentHolding creates or updates an investment holding (mutually exclusive valuation mode) from a single request struct.
func (a *App) SaveInvestmentHolding(req vault.SaveInvestmentHoldingRequest) (*vault.InvestmentHolding, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveInvestmentHoldingReq(req)
}

// RefreshHoldingPrices refreshes Live Ticker and Price Plugin holdings (all, or one holdingID).
func (a *App) RefreshHoldingPrices(budgetID, holdingID string) (*vault.PriceRefreshResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.RefreshHoldingPrices(a.ctxOrBackground(), budgetID, holdingID)
}

// ListPriceFetchers lists Starlark price fetcher plugins.
func (a *App) ListPriceFetchers(budgetID string) ([]vault.PriceFetcher, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPriceFetchers(budgetID)
}

// SavePriceFetcher creates or updates a Starlark price fetcher plugin.
func (a *App) SavePriceFetcher(budgetID, id, name, script string) (*vault.PriceFetcher, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SavePriceFetcher(budgetID, id, name, script)
}

// DeletePriceFetcher deletes a price fetcher plugin (refused while holdings use it).
func (a *App) DeletePriceFetcher(budgetID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeletePriceFetcher(budgetID, id)
}

// TestPriceFetcher dry-runs a price fetcher script against a ticker/params (no vault writes).
func (a *App) TestPriceFetcher(script, ticker, paramsJSON, currency string) (*vault.PriceFetchTestResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.TestPriceFetcher(a.ctxOrBackground(), script, ticker, paramsJSON, currency)
}

// SetAccountAllocationMode sets an account's allocation mode: holdings_valued | ledger_remainder.
func (a *App) SetAccountAllocationMode(budgetID, accountID, mode string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetAccountAllocationMode(budgetID, accountID, mode)
}

func (a *App) ctxOrBackground() context.Context {
	return context.Background()
}

// DeleteInvestmentHolding deletes an investment holding.
func (a *App) DeleteInvestmentHolding(budgetID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteInvestmentHolding(budgetID, id)
}

// SaveAllocationTargets persists user age, allocation rule, target basis points, and optional target formulas per asset class.
func (a *App) SaveAllocationTargets(budgetID string, userAge int, ageRule string, targets map[string]int64, formulas map[string]string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SaveAllocationTargets(budgetID, userAge, ageRule, targets, formulas)
}

// ListImportParsers lists all saved Starlark import parser plugins for a budget.
func (a *App) ListImportParsers(budgetID string) ([]vault.ImportParser, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListImportParsers(budgetID)
}

// SaveImportParser validates and saves a Starlark import parser plugin.
func (a *App) SaveImportParser(budgetID, id, name, description, accountID, fileTypes, script string) (*vault.ImportParser, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveImportParser(budgetID, id, name, description, accountID, fileTypes, script)
}

// DeleteImportParser deletes a saved Starlark import parser plugin.
func (a *App) DeleteImportParser(budgetID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteImportParser(budgetID, id)
}

// ReorderPlugin moves a plugin (parser, hook, or price_fetcher) to targetIndex (0-based, post-removal)
// within its budget and persists normalized sort_order atomically.
func (a *App) ReorderPlugin(budgetID, pluginType, pluginID string, targetIndex int) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.ReorderPlugin(budgetID, pluginType, pluginID, targetIndex)
}

// SortPlugins sorts all plugins of pluginType (parser, hook, or price_fetcher) in budgetID
// alphabetically ("asc" for A-Z, "desc" for Z-A) and persists normalized sort_order atomically.
func (a *App) SortPlugins(budgetID, pluginType, direction string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SortPlugins(budgetID, pluginType, direction)
}

// PreviewImportParser executes a Starlark parser dry-run (zero DB writes) against base64-encoded content.
func (a *App) PreviewImportParser(budgetID, parserID, scriptOverride, accountID, filename, contentBase64 string) (*vault.ImportPreviewResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.PreviewImportParser(budgetID, parserID, scriptOverride, accountID, filename, contentBase64)
}

// ExecuteImportParser executes a saved Starlark parser and commits valid transactions atomically.
func (a *App) ExecuteImportParser(budgetID, parserID, accountID, filename, contentBase64 string, skipDuplicates bool) (*vault.ImportExecuteResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ExecuteImportParser(budgetID, parserID, accountID, filename, contentBase64, skipDuplicates)
}

// ExecuteImportParserSelected executes a saved Starlark parser and commits either all valid rows
// (when selectedRowIndexes is empty) or only the selected row indexes atomically.
func (a *App) ExecuteImportParserSelected(budgetID, parserID, accountID, filename, contentBase64 string, skipDuplicates bool, selectedRowIndexes []int) (*vault.ImportExecuteResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ExecuteImportParserRows(budgetID, parserID, "", accountID, filename, contentBase64, skipDuplicates, selectedRowIndexes)
}

// BulkUpdateTransactions atomically updates cleared, category, payee, and/or memo across multiple transactions.
func (a *App) BulkUpdateTransactions(budgetID string, txIDs []string, patch vault.BulkTransactionPatch) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.BulkUpdateTransactions(budgetID, txIDs, patch)
}

// BulkDeleteTransactions atomically deletes multiple transactions, their splits, and linked transfer peers.
func (a *App) BulkDeleteTransactions(budgetID string, txIDs []string) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.BulkDeleteTransactions(budgetID, txIDs)
}

// SetTransactionFlag sets or clears the color flag ("", Red, Orange, Yellow, Green, Blue, Purple) on a single transaction.
func (a *App) SetTransactionFlag(budgetID, txID, flag string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetTransactionFlag(budgetID, txID, flag)
}

// SetSubTransactionFlag sets or clears the independent color flag on a single split sub-transaction.
func (a *App) SetSubTransactionFlag(budgetID, subTxID, flag string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetSubTransactionFlag(budgetID, subTxID, flag)
}

// ListPayeesWithStats returns all payees in a budget with txCount and lastDate.
func (a *App) ListPayeesWithStats(budgetID string) ([]vault.PayeeStats, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPayeesWithStats(budgetID)
}

// RenamePayee renames a non-transfer payee in a budget.
func (a *App) RenamePayee(budgetID, payeeID, newName string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.RenamePayee(budgetID, payeeID, newName)
}

// MergePayees atomically merges sourcePayeeIDs into targetPayeeID and deletes the merged sources.
func (a *App) MergePayees(budgetID string, sourcePayeeIDs []string, targetPayeeID string) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.MergePayees(budgetID, sourcePayeeIDs, targetPayeeID)
}

// MergePayeesIntoName atomically merges sourcePayeeIDs into an existing or newly-created payee named targetName.
func (a *App) MergePayeesIntoName(budgetID string, sourcePayeeIDs []string, targetName string) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.MergePayeesIntoName(budgetID, sourcePayeeIDs, targetName)
}

// DeleteUnusedPayee deletes a non-transfer payee with zero transactions.
func (a *App) DeleteUnusedPayee(budgetID, payeeID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteUnusedPayee(budgetID, payeeID)
}

// FindDuplicatePayees returns deterministic case-insensitive exact-duplicate payee clusters.
func (a *App) FindDuplicatePayees(budgetID string) ([]vault.PayeeCluster, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.FindDuplicatePayees(budgetID)
}

// FindSimilarPayees returns deterministic bucketed normalized-core + bigram Dice payee clusters.
func (a *App) FindSimilarPayees(budgetID string, threshold float64) ([]vault.PayeeCluster, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.FindSimilarPayees(budgetID, threshold)
}

// ListAutomationHooks lists all Starlark event automation hooks for a budget.
func (a *App) ListAutomationHooks(budgetID string) ([]vault.AutomationHook, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListAutomationHooks(budgetID)
}

// SaveAutomationHook validates and creates or updates a Starlark automation hook.
func (a *App) SaveAutomationHook(budgetID, id, name, eventType, script string, enabled bool, priority int) (*vault.AutomationHook, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveAutomationHook(budgetID, id, name, eventType, script, enabled, priority)
}

// DeleteAutomationHook deletes a Starlark automation hook.
func (a *App) DeleteAutomationHook(budgetID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteAutomationHook(budgetID, id)
}

// ToggleAutomationHook enables or disables a Starlark automation hook.
func (a *App) ToggleAutomationHook(budgetID, id string, enabled bool) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.ToggleAutomationHook(budgetID, id, enabled)
}

// TestAutomationHook runs a dry-run of a Starlark automation hook script against a sample transaction.
func (a *App) TestAutomationHook(budgetID, script string, sampleTx vault.AutomationTxEvent) (*vault.AutomationTestResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.TestAutomationHook(budgetID, script, sampleTx)
}

// CreateBackupSnapshot atomically creates an encrypted point-in-time backup snapshot of the open vault.
func (a *App) CreateBackupSnapshot(label string, auto bool) (*vault.BackupSnapshot, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreateBackupSnapshot(label, auto)
}

// ListBackupSnapshots lists all encrypted backup snapshots for the open vault, sorted newest-first.
func (a *App) ListBackupSnapshots() ([]vault.BackupSnapshot, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListBackupSnapshots()
}

// RestoreBackupSnapshot atomically restores the open vault to the specified snapshot ID.
func (a *App) RestoreBackupSnapshot(snapshotID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	if err := v.RestoreBackupSnapshot(snapshotID); err != nil {
		return err
	}
	// Refresh watcher baseline immediately since RestoreBackupSnapshot swaps v.db (resetting PRAGMA data_version).
	if ver, verr := v.DataVersion(); verr == nil {
		a.watchMu.Lock()
		a.lastDataVer = ver
		a.watchMu.Unlock()
	}
	return nil
}

// DeleteBackupSnapshot deletes an encrypted backup snapshot by ID.
func (a *App) DeleteBackupSnapshot(snapshotID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteBackupSnapshot(snapshotID)
}

// MoveCategory atomically reorders a category within its master category or moves it to another master category.
func (a *App) MoveCategory(budgetID, categoryID, targetMasterCategoryID string, targetIndex int) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.MoveCategory(budgetID, categoryID, targetMasterCategoryID, targetIndex)
}

// ReorderMasterCategory atomically reorders a master category group within a budget.
func (a *App) ReorderMasterCategory(budgetID, masterCategoryID string, targetIndex int) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.ReorderMasterCategory(budgetID, masterCategoryID, targetIndex)
}

// ApproveImportMatch merges a pending imported transaction into its matched existing transaction and deletes the duplicate.
func (a *App) ApproveImportMatch(budgetID, importedTxID string) (*vault.Transaction, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ApproveImportMatch(budgetID, importedTxID)
}

// RejectImportMatch unlinks a pending imported transaction from its matched existing transaction so both remain separate.
func (a *App) RejectImportMatch(budgetID, importedTxID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.RejectImportMatch(budgetID, importedTxID)
}

// BulkApproveImportMatches atomically merges multiple pending imported transactions into their matched
// existing transactions (accepting either side of each pair) and returns the count merged.
func (a *App) BulkApproveImportMatches(budgetID string, importedTxIDs []string) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.BulkApproveImportMatches(budgetID, importedTxIDs)
}

// BulkRejectImportMatches atomically unlinks multiple pending import matches (accepting either side
// of each pair) so all transactions remain separate, returning the count unlinked.
func (a *App) BulkRejectImportMatches(budgetID string, importedTxIDs []string) (int, error) {
	v, err := a.currentVault()
	if err != nil {
		return 0, err
	}
	return v.BulkRejectImportMatches(budgetID, importedTxIDs)
}

// AddCurrency adds a tracked ISO 4217 currency to fx_rates (rate == 0 defaults to 1.0 or keeps existing rate).
func (a *App) AddCurrency(budgetID, code string, rate float64) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.AddCurrency(budgetID, code, rate)
}

// RemoveCurrency removes an unused non-base currency from fx_rates.
func (a *App) RemoveCurrency(budgetID, code string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.RemoveCurrency(budgetID, code)
}

// ReconcileAccount locks Cleared transactions on or before StatementDate as Reconciled,
// optionally posting a Reconciled balance adjustment transaction when there is a deviation.
func (a *App) ReconcileAccount(req vault.ReconcileAccountRequest) (*vault.ReconcileAccountResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ReconcileAccount(req)
}

// --- Multi-Asset Unified Ledger (Schema v18) ---

// GetAssets returns all cash and security assets in budgetID with cross-account unit and market-value rollups.
func (a *App) GetAssets(budgetID string) ([]vault.Asset, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.GetAssets(budgetID)
}

// SaveAsset creates or updates a cash or security Asset in the budget's shared catalog.
func (a *App) SaveAsset(req vault.SaveAssetRequest) (*vault.Asset, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SaveAsset(req)
}

// DeleteAsset deletes an asset from the catalog (refusing when positions still hold it).
func (a *App) DeleteAsset(budgetID, assetID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeleteAsset(budgetID, assetID)
}

// RefreshAllPricesAndFX refreshes live FX rates (preserving canonical anchors) and all live/plugin
// security assets in budgetID, recording daily asset_prices snapshots.
func (a *App) RefreshAllPricesAndFX(budgetID string) (*vault.PriceRefreshResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.RefreshAllPricesAndFX(a.ctxOrBackground(), budgetID)
}

// GetAssetPriceHistory returns dated price/FX snapshots for assetID ordered newest first,
// optionally capped to limit rows when limit > 0.
func (a *App) GetAssetPriceHistory(budgetID, assetID string, limit int) ([]vault.AssetPrice, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.GetAssetPriceHistoryLimit(budgetID, assetID, limit)
}

// UpsertAssetPrice records a manual dated price/FX snapshot for an asset and updates its live price if newest.
func (a *App) UpsertAssetPrice(budgetID, assetID, date string, priceMicros int64, rate float64, quoteCurrency string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.UpsertAssetPrice(budgetID, assetID, date, priceMicros, rate, quoteCurrency, "manual")
}

// GetPositions returns all positions in budgetID with exact integer balances, book value, and live market value.
func (a *App) GetPositions(budgetID string) ([]vault.Position, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.GetPositions(budgetID)
}

// CreatePosition creates a new (account, asset) position with an optional opening balance/units transaction.
func (a *App) CreatePosition(req vault.CreatePositionRequest) (*vault.Position, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreatePosition(req)
}

// UpdatePosition modifies a position's budget/allocation/visibility flags.
func (a *App) UpdatePosition(req vault.UpdatePositionRequest) (*vault.Position, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.UpdatePosition(req)
}

// DeletePosition removes a position and its transactions atomically, unlinking any paired transfer legs.
func (a *App) DeletePosition(budgetID, positionID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeletePosition(budgetID, positionID)
}

// ReconcilePosition reconciles a cash or security position (optionally posting an adjustment transaction).
func (a *App) ReconcilePosition(req vault.ReconcilePositionRequest) (*vault.ReconcilePositionResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ReconcilePosition(req)
}

// RevaluePositionToMarket posts a quantity_scaled=0 realization transaction for an on_budget non-cash position.
func (a *App) RevaluePositionToMarket(budgetID, positionID, date, memo string) (*vault.Transaction, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.RevaluePositionToMarketWithMemo(budgetID, positionID, date, memo)
}

// CreateTradeOrConvert atomically creates a unified 2-leg Transfer, FX Conversion, or Buy/Sell Trade
// with an optional brokerage fee split line on the cash leg.
func (a *App) CreateTradeOrConvert(req vault.TradeOrConvertRequest) (*vault.TradeOrConvertResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.CreateTradeOrConvert(req)
}

// ListTransactionsFiltered queries transactions with optional positionId, accountId, assetId, search, and category filters.
func (a *App) ListTransactionsFiltered(req vault.TransactionFilterRequest) (*vault.TransactionListResult, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListTransactionsFiltered(req)
}

// SetCategoryAllocationAssetClass links (or unlinks when assetClassID == "") an on-budget category to an AssetClass.
func (a *App) SetCategoryAllocationAssetClass(budgetID, categoryID, assetClassID string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.SetCategoryAllocationAssetClass(budgetID, categoryID, assetClassID)
}

// -----------------------------------------------------------------------------
// Schema v20 Multi-Portfolio Asset Allocation & Tax-Location Rebalancing RPCs
// -----------------------------------------------------------------------------

// ListPortfolios returns all vault-global portfolios.
func (a *App) ListPortfolios() ([]vault.Portfolio, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPortfolios()
}

// SavePortfolio creates or updates a vault-global portfolio.
func (a *App) SavePortfolio(req vault.SavePortfolioRequest) (*vault.Portfolio, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SavePortfolio(req)
}

// DeletePortfolio deletes a vault-global portfolio and its child definitions.
func (a *App) DeletePortfolio(id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeletePortfolio(id)
}

// ListPortfolioVariables returns user-defined variables for a portfolio.
func (a *App) ListPortfolioVariables(portfolioID string) ([]vault.PortfolioVariable, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPortfolioVariables(portfolioID)
}

// SavePortfolioVariable creates or updates a variable for a portfolio.
func (a *App) SavePortfolioVariable(req vault.SavePortfolioVariableRequest) (*vault.PortfolioVariable, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SavePortfolioVariable(req)
}

// DeletePortfolioVariable removes a variable from a portfolio.
func (a *App) DeletePortfolioVariable(portfolioID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeletePortfolioVariable(portfolioID, id)
}

// ListPortfolioAssetClasses returns all asset classes in a portfolio.
func (a *App) ListPortfolioAssetClasses(portfolioID string) ([]vault.PortfolioAssetClass, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPortfolioAssetClasses(portfolioID)
}

// SavePortfolioAssetClass creates or updates an asset class in a portfolio.
func (a *App) SavePortfolioAssetClass(req vault.SavePortfolioAssetClassRequest) (*vault.PortfolioAssetClass, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SavePortfolioAssetClass(req)
}

// DeletePortfolioAssetClass removes an asset class from a portfolio when it has no earmarks.
func (a *App) DeletePortfolioAssetClass(portfolioID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeletePortfolioAssetClass(portfolioID, id)
}

// SavePortfolioEarmark creates or updates an asset-level earmark (strictly capped <= 100% across all portfolios).
func (a *App) SavePortfolioEarmark(req vault.SavePortfolioEarmarkRequest) (*vault.PortfolioEarmark, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SavePortfolioEarmark(req)
}

// DeletePortfolioEarmark removes an asset-level earmark from a portfolio.
func (a *App) DeletePortfolioEarmark(portfolioID, id string) error {
	v, err := a.currentVault()
	if err != nil {
		return err
	}
	return v.DeletePortfolioEarmark(portfolioID, id)
}

// ListPortfolioAccountPriorities returns all tax-location account priorities for a portfolio.
func (a *App) ListPortfolioAccountPriorities(portfolioID string) ([]vault.PortfolioAccountPriority, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListPortfolioAccountPriorities(portfolioID)
}

// SetPortfolioAccountPriorities replaces the ordered account priority list for a (portfolio, assetClass, optional assetCode) scope.
func (a *App) SetPortfolioAccountPriorities(req vault.SetPortfolioAccountPrioritiesRequest) ([]vault.PortfolioAccountPriority, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.SetPortfolioAccountPriorities(req)
}

// GetAggregatedAssets returns vault-global assets aggregated across all budgets & accounts with earmark and unmarked breakdowns.
func (a *App) GetAggregatedAssets(baseCurrency string) ([]vault.AggregatedAssetView, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.GetAggregatedAssets(baseCurrency)
}

// EvaluatePortfolio evaluates hierarchical targets, live drift protection, and tax-location rebalancing recommendations.
func (a *App) EvaluatePortfolio(portfolioID, newCashDecimal string) (*vault.PortfolioEvaluationView, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.EvaluatePortfolio(portfolioID, newCashDecimal)
}

// ListAllAccountsGlobal returns all open accounts across all budgets in the vault.
func (a *App) ListAllAccountsGlobal() ([]vault.GlobalAccountInfo, error) {
	v, err := a.currentVault()
	if err != nil {
		return nil, err
	}
	return v.ListAllAccountsGlobal()
}

// ExportStarlarkFile opens a native OS Save dialog to save a Starlark (.star) plugin script.
// Returns the saved file path, or "" if cancelled or running in headless HTTP UAT mode.
func (a *App) ExportStarlarkFile(defaultFilename, content string) (string, error) {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx == nil {
		return "", nil
	}
	name := strings.TrimSpace(filepath.Base(defaultFilename))
	if name == "" || name == "." || name == "/" {
		name = "plugin.star"
	}
	if !strings.HasSuffix(strings.ToLower(name), ".star") {
		name += ".star"
	}
	target, err := wailsRuntime.SaveFileDialog(ctx, wailsRuntime.SaveDialogOptions{
		Title:           "Export Starlark Plugin",
		DefaultFilename: name,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Starlark Plugin (*.star)", Pattern: "*.star"},
		},
	})
	if err != nil || strings.TrimSpace(target) == "" {
		return "", err
	}
	data := content
	if data != "" && !strings.HasSuffix(data, "\n") {
		data += "\n"
	}
	if err := os.WriteFile(target, []byte(data), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", target, err)
	}
	return target, nil
}

func errInvalidArgs(method string, want, got int) error {
	return fmt.Errorf("%s expects %d argument(s), got %d", method, want, got)
}
