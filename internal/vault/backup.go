package vault

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	MaxAutoSnapshots   = 30
	snapshotMetaSuffix = ".meta.json"
)

var (
	ErrInvalidSnapshotID = errors.New("invalid snapshot ID")
	ErrSnapshotNotFound  = errors.New("backup snapshot not found")
)

// BackupSnapshot describes a point-in-time encrypted snapshot of a vault.
type BackupSnapshot struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Auto      bool   `json:"auto"`
	CreatedAt string `json:"createdAt"`
	SizeBytes int64  `json:"sizeBytes"`
}

func vaultBaseName(vaultPath string) string {
	base := filepath.Base(vaultPath)
	lower := strings.ToLower(base)
	switch {
	case strings.HasSuffix(lower, VaultExtension):
		base = base[:len(base)-len(VaultExtension)]
	case strings.HasSuffix(lower, ".hueydb"):
		base = base[:len(base)-len(".hueydb")]
	case strings.HasSuffix(lower, ".db"):
		base = base[:len(base)-len(".db")]
	}
	base = strings.TrimSpace(base)
	var b strings.Builder
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.Trim(b.String(), "._-")
	if cleaned == "" {
		return "vault"
	}
	return cleaned
}

func backupDirForVault(vaultPath string) string {
	return filepath.Join(filepath.Dir(vaultPath), "backups", vaultBaseName(vaultPath))
}

// BackupDir returns the directory where point-in-time encrypted snapshots for this vault are stored.
func (v *Vault) BackupDir() (string, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil || v.path == "" {
		return "", ErrVaultLocked
	}
	return backupDirForVault(v.path), nil
}

func validateSnapshotID(id string) error {
	if id == "" || len(id) > 128 {
		return ErrInvalidSnapshotID
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) {
		return ErrInvalidSnapshotID
	}
	if id[0] == '.' || id[0] == '-' {
		return ErrInvalidSnapshotID
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return ErrInvalidSnapshotID
		}
	}
	return nil
}

func sanitizeSnapshotSlug(label string) string {
	lower := strings.ToLower(strings.TrimSpace(label))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "snapshot"
	}
	return slug
}

func snapshotPaths(dir, id string) (dbPath, saltPath, metaPath string, err error) {
	if err := validateSnapshotID(id); err != nil {
		return "", "", "", err
	}
	cleanDir := filepath.Clean(dir)
	dbPath = filepath.Join(cleanDir, id+VaultExtension)
	saltPath = saltFilePath(dbPath)
	metaPath = filepath.Join(cleanDir, id+snapshotMetaSuffix)
	if filepath.Dir(dbPath) != cleanDir || filepath.Dir(saltPath) != cleanDir || filepath.Dir(metaPath) != cleanDir {
		return "", "", "", ErrInvalidSnapshotID
	}
	return dbPath, saltPath, metaPath, nil
}

func copyFileAtomic(srcPath, dstPath string, perm os.FileMode) (int64, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = src.Close() }()

	dir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dir, ".huey-snap-*.tmp")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return 0, err
	}
	n, err := io.Copy(tmp, src)
	if err != nil {
		cleanup()
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return n, nil
}

func writeFileAtomic(dstPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dir, ".huey-meta-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// CreateBackupSnapshot atomically creates an encrypted point-in-time backup snapshot of the open vault.
func (v *Vault) CreateBackupSnapshot(label string, auto bool) (*BackupSnapshot, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.createBackupSnapshotLocked(label, auto)
}

// createBackupSnapshotLocked creates a snapshot when the caller already holds v.mu (RLock or Lock).
func (v *Vault) createBackupSnapshotLocked(label string, auto bool) (*BackupSnapshot, error) {
	v.backupMu.Lock()
	defer v.backupMu.Unlock()
	return v.createBackupSnapshotWithBackupLock(label, auto)
}

// createBackupSnapshotWithBackupLock creates a snapshot when the caller already holds both v.mu and v.backupMu.
func (v *Vault) createBackupSnapshotWithBackupLock(label string, auto bool) (*BackupSnapshot, error) {
	if v.db == nil || v.path == "" {
		return nil, ErrVaultLocked
	}
	// Hold a read-only SQLite transaction touching Page 1 (_huey_meta) across copyFileAtomic so
	// concurrent cross-process writers (e.g. huey-cli / Huey Finance.app) cannot commit dirty pages
	// mid-copy under journal_mode=DELETE.
	snapTx, err := v.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read lock for snapshot: %w", err)
	}
	var appID string
	if err := snapTx.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&appID); err != nil {
		_ = snapTx.Rollback()
		return nil, fmt.Errorf("verify vault before snapshot: %w", err)
	}

	dir := backupDirForVault(v.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		_ = snapTx.Rollback()
		return nil, fmt.Errorf("create backup directory: %w", err)
	}

	now := time.Now().UTC()
	ts := strings.ReplaceAll(now.Format("20060102-150405.000"), ".", "-")
	kind := "manual"
	if auto {
		kind = "auto"
	}
	trimmedLabel := strings.TrimSpace(label)
	slug := sanitizeSnapshotSlug(trimmedLabel)
	if trimmedLabel == "" {
		if auto {
			trimmedLabel = "Auto snapshot"
		} else {
			trimmedLabel = "Manual snapshot"
		}
	}

	baseID := fmt.Sprintf("%s_%s_%s", ts, kind, slug)
	id := baseID
	for suffix := 1; suffix < 1000; suffix++ {
		dbCandidate := filepath.Join(dir, id+VaultExtension)
		if _, err := os.Stat(dbCandidate); os.IsNotExist(err) {
			break
		}
		id = fmt.Sprintf("%s-%d", baseID, suffix)
	}

	dstDB, dstSalt, dstMeta, err := snapshotPaths(dir, id)
	if err != nil {
		_ = snapTx.Rollback()
		return nil, err
	}

	sizeBytes, err := copyFileAtomic(v.path, dstDB, 0o600)
	_ = snapTx.Rollback()
	if err != nil {
		return nil, fmt.Errorf("copy vault snapshot: %w", err)
	}

	srcSalt := saltFilePath(v.path)
	if _, statErr := os.Stat(srcSalt); statErr == nil {
		if _, err := copyFileAtomic(srcSalt, dstSalt, 0o600); err != nil {
			_ = os.Remove(dstDB)
			return nil, fmt.Errorf("copy vault salt: %w", err)
		}
	} else if len(v.salt) == saltSizeBytes {
		if err := writeSaltFile(dstSalt, v.salt); err != nil {
			_ = os.Remove(dstDB)
			return nil, fmt.Errorf("write snapshot salt: %w", err)
		}
	}

	snap := &BackupSnapshot{
		ID:        id,
		Label:     trimmedLabel,
		Auto:      auto,
		CreatedAt: now.Format(time.RFC3339Nano),
		SizeBytes: sizeBytes,
	}
	metaBytes, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		_ = os.Remove(dstDB)
		_ = os.Remove(dstSalt)
		return nil, err
	}
	if err := writeFileAtomic(dstMeta, metaBytes, 0o600); err != nil {
		_ = os.Remove(dstDB)
		_ = os.Remove(dstSalt)
		return nil, fmt.Errorf("write snapshot metadata: %w", err)
	}

	if auto {
		pruneAutoSnapshotsInDir(dir, MaxAutoSnapshots)
	}

	return snap, nil
}

func listSnapshotsInDir(dir string) ([]BackupSnapshot, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []BackupSnapshot{}, nil
		}
		return nil, err
	}

	out := make([]BackupSnapshot, 0)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, VaultExtension) {
			continue
		}
		id := strings.TrimSuffix(name, VaultExtension)
		if validateSnapshotID(id) != nil {
			continue
		}
		dbPath, _, metaPath, err := snapshotPaths(dir, id)
		if err != nil {
			continue
		}
		st, err := os.Stat(dbPath)
		if err != nil || st.IsDir() {
			continue
		}

		var snap BackupSnapshot
		if raw, merr := os.ReadFile(metaPath); merr == nil {
			_ = json.Unmarshal(raw, &snap)
		}
		snap.ID = id
		if snap.SizeBytes <= 0 {
			snap.SizeBytes = st.Size()
		}
		if snap.CreatedAt == "" {
			snap.CreatedAt = st.ModTime().UTC().Format(time.RFC3339Nano)
		}
		if snap.Label == "" {
			if strings.Contains(id, "_auto_") {
				snap.Auto = true
				snap.Label = "Auto snapshot"
			} else {
				snap.Label = "Manual snapshot"
			}
		}
		out = append(out, snap)
	}

	sort.SliceStable(out, func(i, j int) bool {
		ti, ei := time.Parse(time.RFC3339Nano, out[i].CreatedAt)
		tj, ej := time.Parse(time.RFC3339Nano, out[j].CreatedAt)
		if ei == nil && ej == nil && !ti.Equal(tj) {
			return ti.After(tj)
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})

	return out, nil
}

func pruneAutoSnapshotsInDir(dir string, keep int) {
	if keep <= 0 {
		return
	}
	all, err := listSnapshotsInDir(dir)
	if err != nil {
		return
	}
	autoCount := 0
	for _, s := range all {
		if !s.Auto {
			continue
		}
		autoCount++
		if autoCount > keep {
			dbPath, saltPath, metaPath, err := snapshotPaths(dir, s.ID)
			if err != nil {
				continue
			}
			_ = os.Remove(dbPath)
			_ = os.Remove(saltPath)
			_ = os.Remove(metaPath)
		}
	}
}

// ListBackupSnapshots returns all encrypted snapshots for this vault, sorted newest-first.
func (v *Vault) ListBackupSnapshots() ([]BackupSnapshot, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil || v.path == "" {
		return nil, ErrVaultLocked
	}
	v.backupMu.Lock()
	defer v.backupMu.Unlock()
	return listSnapshotsInDir(backupDirForVault(v.path))
}

// DeleteBackupSnapshot removes a snapshot's encrypted DB, salt, and metadata files.
func (v *Vault) DeleteBackupSnapshot(snapshotID string) error {
	if err := validateSnapshotID(snapshotID); err != nil {
		return err
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil || v.path == "" {
		return ErrVaultLocked
	}
	v.backupMu.Lock()
	defer v.backupMu.Unlock()

	dir := backupDirForVault(v.path)
	dbPath, saltPath, metaPath, err := snapshotPaths(dir, snapshotID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			return ErrSnapshotNotFound
		}
		return err
	}
	if err := os.Remove(dbPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(saltPath)
	_ = os.Remove(metaPath)
	return nil
}

// RestoreBackupSnapshot atomically restores the vault to the specified snapshot:
//  1. Verifies the target snapshot and its .salt exist and decrypt cleanly with the current session passphrase.
//  2. Takes an automatic pre-restore safety snapshot of the current vault state.
//  3. Closes the active DB, atomically swaps .huey.db + .salt, reopens, and runs schema migrations.
//     If reopening fails, automatically rolls back to the pre-swap files.
func (v *Vault) RestoreBackupSnapshot(snapshotID string) error {
	if err := validateSnapshotID(snapshotID); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil || v.path == "" {
		return ErrVaultLocked
	}
	v.backupMu.Lock()
	defer v.backupMu.Unlock()

	dir := backupDirForVault(v.path)
	snapDBPath, snapSaltPath, _, err := snapshotPaths(dir, snapshotID)
	if err != nil {
		return err
	}

	st, err := os.Stat(snapDBPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrSnapshotNotFound
		}
		return err
	}
	if st.IsDir() || st.Size() < 4096 || st.Size()%4096 != 0 {
		return fmt.Errorf("backup snapshot is corrupted or invalid")
	}

	// Refuse unencrypted SQLite snapshots.
	if f, ferr := os.Open(snapDBPath); ferr == nil {
		head := make([]byte, 16)
		n, _ := f.Read(head)
		_ = f.Close()
		if n == 16 && bytes.Equal(head, []byte(sqliteMagicHead)) {
			return ErrPlaintextSQLite
		}
	} else {
		return fmt.Errorf("read backup snapshot: %w", ferr)
	}

	snapSalt, hasSalt, err := readSaltFile(snapDBPath)
	if err != nil {
		return fmt.Errorf("backup snapshot has corrupt .salt file: %w", err)
	}
	if !hasSalt {
		// Mirror Open(): legacy vaults without a .salt sidecar use the default domain salt.
		snapSalt = []byte(kdfSaltDomain)
	}

	// Derive unlock key: fast-path when snapshot shares current salt, otherwise derive from session passphrase.
	var restoreKey []byte
	if bytes.Equal(snapSalt, v.salt) && len(v.key) == argonKeyLen {
		restoreKey = append([]byte(nil), v.key...)
	} else {
		if len(v.passphrase) == 0 {
			return fmt.Errorf("cannot derive key for snapshot with different salt")
		}
		restoreKey = DeriveKey(string(v.passphrase), snapSalt)
	}

	// Stage copies in the live vault's directory so final swap uses same-directory atomic os.Rename.
	liveDir := filepath.Dir(v.path)
	tmpFile, err := os.CreateTemp(liveDir, ".huey-restore-*.tmp")
	if err != nil {
		zeroBytes(restoreKey)
		return fmt.Errorf("allocate restore staging file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	tmpSaltPath := tmpPath + SaltExtension
	cleanupStaged := func() {
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpSaltPath)
		zeroBytes(restoreKey)
	}

	if _, err := copyFileAtomic(snapDBPath, tmpPath, 0o600); err != nil {
		cleanupStaged()
		return fmt.Errorf("stage snapshot vault: %w", err)
	}
	if hasSalt {
		if _, err := copyFileAtomic(snapSaltPath, tmpSaltPath, 0o600); err != nil {
			cleanupStaged()
			return fmt.Errorf("stage snapshot salt: %w", err)
		}
	}

	// Pre-verify staged snapshot decrypts cleanly before touching the live vault.
	verifyDB, err := openEncryptedDB(tmpPath, restoreKey)
	if err != nil {
		cleanupStaged()
		return fmt.Errorf("snapshot cannot be unlocked with current passphrase: %w", ErrInvalidPasswordOrVault)
	}
	var appID, qcheck string
	verr1 := verifyDB.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&appID)
	verr2 := verifyDB.QueryRow(`PRAGMA quick_check`).Scan(&qcheck)
	_ = verifyDB.Close()
	if verr1 != nil || appID != MetaAppID || verr2 != nil || qcheck != "ok" {
		cleanupStaged()
		return fmt.Errorf("snapshot failed verification with current passphrase: %w", ErrInvalidPasswordOrVault)
	}

	// Take automatic pre-restore safety snapshot before swapping live files.
	if _, err := v.createBackupSnapshotWithBackupLock("pre-restore", true); err != nil {
		cleanupStaged()
		return fmt.Errorf("create pre-restore safety snapshot: %w", err)
	}

	// Close current handle and perform rollback-safe atomic swap.
	if err := v.db.Close(); err != nil {
		cleanupStaged()
		return err
	}
	v.db = nil

	liveSaltPath := saltFilePath(v.path)
	bakPath := v.path + ".restore.bak"
	bakSaltPath := liveSaltPath + ".restore.bak"
	_ = os.Remove(bakPath)
	_ = os.Remove(bakSaltPath)

	hadLiveSalt := false
	if _, err := os.Stat(liveSaltPath); err == nil {
		hadLiveSalt = true
	}

	restoreOriginal := func(cause error) error {
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpSaltPath)
		if _, err := os.Stat(bakPath); err == nil {
			_ = os.Rename(bakPath, v.path)
		}
		if hadLiveSalt {
			if _, err := os.Stat(bakSaltPath); err == nil {
				_ = os.Rename(bakSaltPath, liveSaltPath)
			}
		} else {
			_ = os.Remove(liveSaltPath)
		}
		zeroBytes(restoreKey)
		if oldDB, rerr := openEncryptedDB(v.path, v.key); rerr == nil {
			v.db = oldDB
			v.diskInfo, _ = os.Stat(v.path)
		}
		return cause
	}

	if err := os.Rename(v.path, bakPath); err != nil {
		return restoreOriginal(fmt.Errorf("backup live vault before restore: %w", err))
	}
	if hadLiveSalt {
		if err := os.Rename(liveSaltPath, bakSaltPath); err != nil {
			return restoreOriginal(fmt.Errorf("backup live salt before restore: %w", err))
		}
	}
	if err := os.Rename(tmpPath, v.path); err != nil {
		return restoreOriginal(fmt.Errorf("swap restored vault: %w", err))
	}
	if hasSalt {
		if err := os.Rename(tmpSaltPath, liveSaltPath); err != nil {
			return restoreOriginal(fmt.Errorf("swap restored salt: %w", err))
		}
	} else {
		_ = os.Remove(liveSaltPath)
	}

	reopened, err := openEncryptedDB(v.path, restoreKey)
	if err != nil {
		return restoreOriginal(fmt.Errorf("reopen restored vault: %w", err))
	}
	var reopenedApp string
	if err := reopened.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&reopenedApp); err != nil || reopenedApp != MetaAppID {
		_ = reopened.Close()
		return restoreOriginal(fmt.Errorf("verify restored vault metadata: %w", ErrInvalidPasswordOrVault))
	}

	// Run schema migrations before removing .restore.bak so any migration error rolls back cleanly.
	v.db = reopened
	if err := v.ensureSchemaMigrations(); err != nil {
		_ = reopened.Close()
		v.db = nil
		return restoreOriginal(fmt.Errorf("migrate restored snapshot: %w", err))
	}

	_ = os.Remove(bakPath)
	_ = os.Remove(bakSaltPath)
	zeroBytes(v.key)
	zeroBytes(v.salt)
	v.key = restoreKey
	v.salt = append([]byte(nil), snapSalt...)
	v.diskInfo, _ = os.Stat(v.path)
	return nil
}
