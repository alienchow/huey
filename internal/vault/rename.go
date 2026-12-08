package vault

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxVaultNameLen  = 100
	maxBudgetNameLen = 100
)

var (
	ErrInvalidVaultName  = errors.New("invalid vault name")
	ErrInvalidBudgetName = errors.New("invalid budget name")
)

func isWindowsReservedName(name string) bool {
	stem := name
	if idx := strings.IndexByte(stem, '.'); idx >= 0 {
		stem = stem[:idx]
	}
	upper := strings.ToUpper(strings.TrimSpace(stem))
	switch upper {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func sanitizeVaultBaseName(newName string) (string, error) {
	trimmed := strings.TrimSpace(newName)
	if len(trimmed) >= len(VaultExtension) && strings.EqualFold(trimmed[len(trimmed)-len(VaultExtension):], VaultExtension) {
		trimmed = strings.TrimSpace(trimmed[:len(trimmed)-len(VaultExtension)])
	}
	if trimmed == "" {
		return "", fmt.Errorf("%w: vault name cannot be empty", ErrInvalidVaultName)
	}
	if utf8.RuneCountInString(trimmed) > maxVaultNameLen {
		return "", fmt.Errorf("%w: vault name must be %d characters or fewer", ErrInvalidVaultName, maxVaultNameLen)
	}
	if trimmed == "." || trimmed == ".." || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%w: vault name cannot contain '..'", ErrInvalidVaultName)
	}
	if strings.HasSuffix(trimmed, ".") {
		return "", fmt.Errorf("%w: vault name cannot end with '.'", ErrInvalidVaultName)
	}
	if strings.ContainsAny(trimmed, `/\`) {
		return "", fmt.Errorf("%w: vault name cannot contain path separators", ErrInvalidVaultName)
	}
	if strings.ContainsAny(trimmed, `:*?"<>|`) {
		return "", fmt.Errorf("%w: vault name contains illegal filename characters", ErrInvalidVaultName)
	}
	for _, r := range trimmed {
		if r == 0 || unicode.IsControl(r) {
			return "", fmt.Errorf("%w: vault name contains invalid control characters", ErrInvalidVaultName)
		}
	}
	if isWindowsReservedName(trimmed) {
		return "", fmt.Errorf("%w: vault name %q is a reserved system name", ErrInvalidVaultName, trimmed)
	}
	return trimmed, nil
}

func randomTempSuffix() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func renamePathWithCaseSupport(oldPath, newPath string, caseOnly bool) error {
	if !caseOnly {
		return os.Rename(oldPath, newPath)
	}
	tmpPath := filepath.Join(filepath.Dir(oldPath), ".huey-rename-"+randomTempSuffix()+".tmp")
	if err := os.Rename(oldPath, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, newPath); err != nil {
		_ = os.Rename(tmpPath, oldPath)
		return err
	}
	return nil
}

func (v *Vault) infoLocked() VaultInfo {
	info := VaultInfo{
		Path:          v.path,
		Name:          filepath.Base(v.path),
		SchemaVersion: SchemaVersion,
		Cipher:        CipherLabel,
	}
	if st, err := os.Stat(v.path); err == nil {
		info.SizeBytes = st.Size()
	}
	if v.db != nil {
		_ = v.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&info.SchemaVersion)
		_ = v.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'created_at'`).Scan(&info.CreatedAt)
		_ = v.db.QueryRow(`SELECT COUNT(*) FROM budgets`).Scan(&info.BudgetCount)
	}
	return info
}

// Rename safely renames the open encrypted .huey.db vault file, its .salt sidecar,
// and its point-in-time encrypted backups directory on disk, then reopens SQLite
// and verifies integrity. On any failure, all file renames are rolled back.
func (v *Vault) Rename(newName string) (VaultInfo, error) {
	cleanBase, err := sanitizeVaultBaseName(newName)
	if err != nil {
		return VaultInfo{}, err
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil || v.path == "" || len(v.key) != argonKeyLen {
		return VaultInfo{}, ErrVaultLocked
	}

	v.backupMu.Lock()
	defer v.backupMu.Unlock()

	oldPath := v.path
	newPath := filepath.Join(filepath.Dir(oldPath), cleanBase+VaultExtension)
	if newPath == oldPath {
		return v.infoLocked(), nil
	}

	oldStat, err := os.Stat(oldPath)
	if err != nil {
		return VaultInfo{}, fmt.Errorf("stat current vault: %w", err)
	}

	caseOnly := false
	if newStat, err := os.Stat(newPath); err == nil {
		if !os.SameFile(oldStat, newStat) {
			return VaultInfo{}, ErrVaultAlreadyExists
		}
		caseOnly = true
	} else if !os.IsNotExist(err) {
		return VaultInfo{}, fmt.Errorf("check target vault path: %w", err)
	}

	oldSaltPath := saltFilePath(oldPath)
	newSaltPath := saltFilePath(newPath)
	oldSaltStat, oldSaltErr := os.Stat(oldSaltPath)
	hasSalt := oldSaltErr == nil && !oldSaltStat.IsDir()
	if oldSaltErr != nil && !os.IsNotExist(oldSaltErr) {
		return VaultInfo{}, fmt.Errorf("stat current vault salt: %w", oldSaltErr)
	}

	if newSaltStat, err := os.Stat(newSaltPath); err == nil {
		if !hasSalt || !os.SameFile(oldSaltStat, newSaltStat) {
			return VaultInfo{}, ErrVaultAlreadyExists
		}
	} else if !os.IsNotExist(err) {
		return VaultInfo{}, fmt.Errorf("check target vault salt path: %w", err)
	}

	reopenOld := func() {
		if db, rerr := openEncryptedDB(oldPath, v.key); rerr == nil {
			v.db = db
			v.path = oldPath
			v.diskInfo, _ = os.Stat(oldPath)
		}
	}

	// Step a: Close SQLite cleanly so all file handles/journals are flushed and released.
	if err := v.db.Close(); err != nil {
		reopenOld()
		return VaultInfo{}, fmt.Errorf("close vault before rename: %w", err)
	}
	v.db = nil

	// Step b: Rename the vault file (and its .salt sidecar if present).
	if err := renamePathWithCaseSupport(oldPath, newPath, caseOnly); err != nil {
		reopenOld()
		return VaultInfo{}, fmt.Errorf("rename vault file: %w", err)
	}

	movedSalt := false
	if hasSalt {
		if err := renamePathWithCaseSupport(oldSaltPath, newSaltPath, caseOnly); err != nil {
			_ = renamePathWithCaseSupport(newPath, oldPath, caseOnly)
			reopenOld()
			return VaultInfo{}, fmt.Errorf("rename vault salt file: %w", err)
		}
		movedSalt = true
	}

	// Step c: Rename the backup directory if it exists and the target does not collide.
	oldBackupDir := backupDirForVault(oldPath)
	newBackupDir := backupDirForVault(newPath)
	movedBackup := false
	backupCaseOnly := false
	if oldBackupDir != newBackupDir {
		if oldBStat, berr := os.Stat(oldBackupDir); berr == nil && oldBStat.IsDir() {
			newBStat, nberr := os.Stat(newBackupDir)
			switch {
			case os.IsNotExist(nberr):
				if err := os.Rename(oldBackupDir, newBackupDir); err != nil {
					if movedSalt {
						_ = renamePathWithCaseSupport(newSaltPath, oldSaltPath, caseOnly)
					}
					_ = renamePathWithCaseSupport(newPath, oldPath, caseOnly)
					reopenOld()
					return VaultInfo{}, fmt.Errorf("rename vault backups directory: %w", err)
				}
				movedBackup = true
			case nberr == nil && os.SameFile(oldBStat, newBStat):
				backupCaseOnly = true
				if err := renamePathWithCaseSupport(oldBackupDir, newBackupDir, true); err != nil {
					if movedSalt {
						_ = renamePathWithCaseSupport(newSaltPath, oldSaltPath, caseOnly)
					}
					_ = renamePathWithCaseSupport(newPath, oldPath, caseOnly)
					reopenOld()
					return VaultInfo{}, fmt.Errorf("rename vault backups directory: %w", err)
				}
				movedBackup = true
			}
		}
	}

	rollbackAll := func() {
		if movedBackup {
			_ = renamePathWithCaseSupport(newBackupDir, oldBackupDir, backupCaseOnly)
		}
		if movedSalt {
			_ = renamePathWithCaseSupport(newSaltPath, oldSaltPath, caseOnly)
		}
		_ = renamePathWithCaseSupport(newPath, oldPath, caseOnly)
		reopenOld()
	}

	// Step d: Reopen SQLite at newPath with the existing session key and verify integrity.
	newDB, err := openEncryptedDB(newPath, v.key)
	if err != nil {
		rollbackAll()
		return VaultInfo{}, fmt.Errorf("reopen renamed vault: %w", err)
	}
	var integrity string
	if err := newDB.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		_ = newDB.Close()
		rollbackAll()
		if err != nil {
			return VaultInfo{}, fmt.Errorf("verify renamed vault integrity: %w", err)
		}
		return VaultInfo{}, fmt.Errorf("renamed vault integrity check failed: %s", integrity)
	}
	var appID string
	if err := newDB.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&appID); err != nil || appID != MetaAppID {
		_ = newDB.Close()
		rollbackAll()
		return VaultInfo{}, ErrInvalidPasswordOrVault
	}

	// Step e: Commit in-memory state and return updated VaultInfo.
	v.db = newDB
	v.path = newPath
	v.diskInfo, _ = os.Stat(newPath)
	return v.infoLocked(), nil
}

// RenameBudget updates the display name of a budget inside the open vault.
func (v *Vault) RenameBudget(budgetID, newName string) (Budget, error) {
	id := strings.TrimSpace(budgetID)
	if id == "" {
		return Budget{}, fmt.Errorf("budget ID is required")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return Budget{}, fmt.Errorf("%w: budget name cannot be empty", ErrInvalidBudgetName)
	}
	if utf8.RuneCountInString(name) > maxBudgetNameLen {
		return Budget{}, fmt.Errorf("%w: budget name must be %d characters or fewer", ErrInvalidBudgetName, maxBudgetNameLen)
	}
	for _, r := range name {
		if r == 0 || unicode.IsControl(r) {
			return Budget{}, fmt.Errorf("%w: budget name contains invalid control characters", ErrInvalidBudgetName)
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return Budget{}, ErrVaultLocked
	}

	res, err := v.db.Exec(`UPDATE budgets SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return Budget{}, fmt.Errorf("rename budget: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Budget{}, fmt.Errorf("rename budget rows affected: %w", err)
	}
	if affected == 0 {
		return Budget{}, fmt.Errorf("budget not found: %s", id)
	}

	var b Budget
	err = v.db.QueryRow(`
		SELECT
			b.id, b.name, b.currency_code, b.currency_locale, b.date_locale,
			b.source_type, b.source_path, b.created_at,
			COALESCE((SELECT MAX(substr(t.date, 1, 7)) FROM transactions t WHERE t.budget_id = b.id AND length(t.date) >= 7), ''),
			(SELECT COUNT(*) FROM transactions t WHERE t.budget_id = b.id),
			(SELECT COUNT(*) FROM accounts a WHERE a.budget_id = b.id)
		FROM budgets b
		WHERE b.id = ?
	`, id).Scan(
		&b.ID, &b.Name, &b.CurrencyCode, &b.CurrencyLocale, &b.DateLocale,
		&b.SourceType, &b.SourcePath, &b.CreatedAt,
		&b.LatestMonth, &b.TransactionCount, &b.AccountCount,
	)
	if err != nil {
		return Budget{}, fmt.Errorf("load renamed budget: %w", err)
	}
	if b.LatestMonth == "" {
		b.LatestMonth = time.Now().Format("2006-01")
	}
	return b, nil
}
