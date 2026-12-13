package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
	"golang.org/x/crypto/argon2"

	"huey/internal/config"
)

const (
	VaultExtension    = ".huey.db"
	SaltExtension     = ".salt"
	EnvWorkspaceDir   = "HUEY_WORKSPACE_DIR"
	MetaAppID         = "huey-finance"
	SchemaVersion     = "21"
	CipherLabel       = "Adiantum (XChaCha12-AES-NH-Poly1305) · Argon2id"
	kdfSaltDomain     = "huey-finance-vault-v1"
	saltSizeBytes     = 32
	argonTime         = 3
	argonMemoryKiB    = 64 * 1024 // 64 MiB
	argonThreads      = 4
	argonKeyLen       = 32
	sqliteMagicHead   = "SQLite format 3\x00"
	minPasswordLength = 4
)

var (
	ErrVaultLocked            = errors.New("vault is locked")
	ErrInvalidPasswordOrVault = errors.New("invalid password or incompatible vault file")
	ErrPlaintextSQLite        = errors.New("file is an unencrypted SQLite database; Huey Finance requires encryption at rest")
	ErrVaultAlreadyExists     = errors.New("a vault file already exists at that path")
	ErrWeakPassword           = errors.New("password must be at least 4 characters")
	ErrInvalidHexKey          = errors.New("invalid encryption key format")
)

// Vault manages an open encrypted SQLite connection.
type Vault struct {
	priceRefreshing atomic.Bool
	mu              sync.RWMutex
	backupMu        sync.Mutex
	db              *sql.DB
	path            string
	key             []byte
	salt            []byte
	passphrase      []byte
	diskInfo        os.FileInfo
}

// DeriveKey derives a 32-byte encryption key using Argon2id (64 MiB, 3 iterations, 4 threads).
// If salt is empty, the default domain salt is used.
func DeriveKey(password string, salt []byte) []byte {
	s := salt
	if len(s) == 0 {
		s = []byte(kdfSaltDomain)
	}
	return argon2.IDKey([]byte(password), s, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
}

// DeriveHexKey derives a 64-char hex-encoded 32-byte encryption key using the default domain salt.
func DeriveHexKey(password string) string {
	key := DeriveKey(password, nil)
	defer zeroBytes(key)
	return hex.EncodeToString(key)
}

func zeroBytes(b []byte) {
	clear(b)
}

func generateSalt() ([]byte, error) {
	salt := make([]byte, saltSizeBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generate random salt: %w", err)
	}
	return salt, nil
}

func saltFilePath(vaultPath string) string {
	return vaultPath + SaltExtension
}

func writeSaltFile(path string, salt []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".huey-salt-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.WriteString(hex.EncodeToString(salt)); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readSaltFile reads a 32-byte per-vault random salt from `<vaultPath>.salt`.
// Returns (nil, false, nil) if no sidecar salt file exists (backward compatibility with legacy vaults).
func readSaltFile(vaultPath string) ([]byte, bool, error) {
	data, err := os.ReadFile(saltFilePath(vaultPath))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	trimmed := strings.TrimSpace(string(data))
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != saltSizeBytes {
		return nil, true, fmt.Errorf("corrupt vault salt file")
	}
	return raw, true, nil
}

func validatePassword(password string) error {
	if strings.TrimSpace(password) == "" || utf8.RuneCountInString(password) < minPasswordLength {
		return ErrWeakPassword
	}
	return nil
}

func validateHexKey(hexKey string) error {
	if len(hexKey) != argonKeyLen*2 {
		return ErrInvalidHexKey
	}
	for i := 0; i < len(hexKey); i++ {
		c := hexKey[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return ErrInvalidHexKey
		}
	}
	return nil
}

func buildEncryptedDSN(filePath string) string {
	clean := filepath.ToSlash(filepath.Clean(filePath))
	u := &url.URL{
		Scheme:   "file",
		Path:     clean,
		RawQuery: "vfs=adiantum&_txlock=immediate",
	}
	return u.String()
}

func openEncryptedDB(filePath string, key []byte) (*sql.DB, error) {
	if len(key) != argonKeyLen {
		return nil, ErrInvalidHexKey
	}
	hexKey := hex.EncodeToString(key)
	if err := validateHexKey(hexKey); err != nil {
		return nil, err
	}
	dsn := buildEncryptedDSN(filePath)
	initConn := func(c *sqlite3.Conn) error {
		if err := c.Exec(fmt.Sprintf("PRAGMA hexkey='%s'", hexKey)); err != nil {
			return err
		}
		// Set busy_timeout BEFORE any PRAGMA that may inspect/lock the database header.
		if err := c.Exec("PRAGMA busy_timeout = 5000"); err != nil {
			return err
		}
		if err := c.Exec("PRAGMA foreign_keys = ON"); err != nil {
			return err
		}
		if err := c.Exec("PRAGMA journal_mode = DELETE"); err != nil {
			return err
		}
		if err := c.Exec("PRAGMA synchronous = FULL"); err != nil {
			return err
		}
		if err := c.Exec("PRAGMA temp_store = MEMORY"); err != nil {
			return err
		}
		if err := c.Exec("PRAGMA cache_size = -16384"); err != nil {
			return err
		}
		return nil
	}
	db, err := driver.Open(dsn, initConn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

func expandVaultPath(filePath string) string {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	return filepath.Clean(p)
}

// InspectCandidate checks whether a file on disk looks like a compatible encrypted Huey vault.
func InspectCandidate(filePath, source string) (DetectedVault, bool) {
	clean := expandVaultPath(filePath)
	if clean == "" {
		return DetectedVault{}, false
	}
	st, err := os.Stat(clean)
	if err != nil || st.IsDir() {
		return DetectedVault{}, false
	}

	dv := DetectedVault{
		Path:       clean,
		Name:       filepath.Base(clean),
		SizeBytes:  st.Size(),
		ModifiedAt: st.ModTime().UTC().Format(time.RFC3339),
		Source:     source,
	}

	if st.Size() < 4096 {
		dv.Encrypted = false
		dv.Compatible = false
		dv.Note = "File is too small to be a valid SQLite vault"
		return dv, false
	}

	f, err := os.Open(clean)
	if err != nil {
		return DetectedVault{}, false
	}
	defer func() { _ = f.Close() }()

	header := make([]byte, 16)
	n, _ := f.Read(header)
	if n == 16 && bytes.Equal(header, []byte(sqliteMagicHead)) {
		dv.Encrypted = false
		dv.Compatible = false
		dv.Note = "Unencrypted SQLite file (not encrypted at rest)"
		return dv, true
	}

	dv.Encrypted = true
	dv.Compatible = st.Size()%4096 == 0
	if !dv.Compatible {
		dv.Note = "Unrecognized file alignment"
	}
	return dv, true
}

// DetectVaults scans recent config paths, app data directory, and workspace directories for compatible encrypted vaults.
// Supports HUEY_DATA_DIR and HUEY_WORKSPACE_DIR environment overrides for isolated testing.
func DetectVaults(extraDirs ...string) []DetectedVault {
	seen := make(map[string]struct{})
	results := make([]DetectedVault, 0)

	addFile := func(p, source string) {
		clean := filepath.Clean(p)
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
		if _, ok := seen[clean]; ok {
			return
		}
		dv, ok := InspectCandidate(clean, source)
		if !ok || !dv.Compatible || !dv.Encrypted {
			return
		}
		seen[clean] = struct{}{}
		results = append(results, dv)
	}

	if cfg, err := config.Load(); err == nil && cfg != nil {
		if cfg.LastVaultPath != "" {
			addFile(cfg.LastVaultPath, "recent")
		}
		for _, p := range cfg.RecentVaultPaths {
			if p != "" {
				addFile(p, "recent")
			}
		}
	}

	scanDir := func(dir, source string) {
		if dir == "" {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			lower := strings.ToLower(e.Name())
			if strings.HasSuffix(lower, VaultExtension) || strings.HasSuffix(lower, ".hueydb") {
				addFile(filepath.Join(dir, e.Name()), source)
			}
		}
	}

	if appDir, err := config.AppDataDir(); err == nil {
		scanDir(appDir, "app_data")
	}

	wsEnv := strings.TrimSpace(os.Getenv(EnvWorkspaceDir))
	switch {
	case wsEnv != "" && wsEnv != "none" && wsEnv != "-":
		scanDir(wsEnv, "workspace")
	case wsEnv == "" && strings.TrimSpace(os.Getenv(config.EnvDataDir)) == "":
		if cwd, err := os.Getwd(); err == nil {
			scanDir(cwd, "workspace")
		}
	}

	for _, d := range extraDirs {
		scanDir(d, "custom")
	}

	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Source == "recent" && results[j].Source != "recent" {
			return true
		}
		if results[j].Source == "recent" && results[i].Source != "recent" {
			return false
		}
		return results[i].ModifiedAt > results[j].ModifiedAt
	})

	return results
}

// Create initializes a brand-new encrypted SQLite vault at filePath protected by password
// with a unique 256-bit random salt.
func Create(filePath, password string) (*Vault, error) {
	if err := validatePassword(password); err != nil {
		return nil, err
	}
	clean := expandVaultPath(filePath)
	if clean == "" || clean == "." {
		return nil, fmt.Errorf("vault file path is required")
	}
	if !strings.HasSuffix(strings.ToLower(clean), ".db") && !strings.HasSuffix(strings.ToLower(clean), ".hueydb") {
		clean += VaultExtension
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o700); err != nil {
		return nil, fmt.Errorf("create vault directory: %w", err)
	}

	// Atomically pre-create with O_EXCL and 0600 permissions to prevent TOCTOU races and umask exposure.
	preFile, err := os.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, ErrVaultAlreadyExists
		}
		return nil, fmt.Errorf("create vault file: %w", err)
	}
	if err := preFile.Close(); err != nil {
		_ = os.Remove(clean)
		return nil, fmt.Errorf("close pre-created vault file: %w", err)
	}

	salt, err := generateSalt()
	if err != nil {
		_ = os.Remove(clean)
		return nil, err
	}
	key := DeriveKey(password, salt)

	db, err := openEncryptedDB(clean, key)
	if err != nil {
		zeroBytes(key)
		zeroBytes(salt)
		_ = os.Remove(clean)
		return nil, fmt.Errorf("open new encrypted vault: %w", err)
	}

	v := &Vault{db: db, path: clean, key: key, salt: salt, passphrase: []byte(password)}
	if err := v.initSchema(); err != nil {
		_ = db.Close()
		zeroBytes(key)
		zeroBytes(salt)
		zeroBytes(v.passphrase)
		_ = os.Remove(clean)
		return nil, fmt.Errorf("initialize vault schema: %w", err)
	}
	if err := os.Chmod(clean, 0o600); err != nil {
		_ = db.Close()
		zeroBytes(key)
		zeroBytes(salt)
		zeroBytes(v.passphrase)
		_ = os.Remove(clean)
		return nil, fmt.Errorf("chmod vault file: %w", err)
	}
	if err := writeSaltFile(saltFilePath(clean), salt); err != nil {
		_ = db.Close()
		zeroBytes(key)
		zeroBytes(salt)
		zeroBytes(v.passphrase)
		_ = os.Remove(clean)
		return nil, fmt.Errorf("write vault salt: %w", err)
	}
	v.diskInfo, _ = os.Stat(clean)
	return v, nil
}

// Open decrypts and verifies an existing Huey Finance SQLite vault.
func Open(filePath, password string) (*Vault, error) {
	if password == "" {
		return nil, ErrInvalidPasswordOrVault
	}
	clean := expandVaultPath(filePath)
	st, err := os.Stat(clean)
	if err != nil || st.IsDir() {
		return nil, fmt.Errorf("vault file not found: %s", clean)
	}
	if st.Size() < 4096 || st.Size()%4096 != 0 {
		return nil, ErrInvalidPasswordOrVault
	}

	// Refuse unencrypted plain SQLite databases.
	if f, ferr := os.Open(clean); ferr == nil {
		head := make([]byte, 16)
		n, _ := f.Read(head)
		_ = f.Close()
		if n == 16 && bytes.Equal(head, []byte(sqliteMagicHead)) {
			return nil, ErrPlaintextSQLite
		}
	} else {
		return nil, fmt.Errorf("open vault file: %w", ferr)
	}

	salt, hasSaltFile, err := readSaltFile(clean)
	if err != nil {
		return nil, ErrInvalidPasswordOrVault
	}
	if !hasSaltFile {
		salt = []byte(kdfSaltDomain)
	}

	key := DeriveKey(password, salt)
	db, err := openEncryptedDB(clean, key)
	if err != nil {
		zeroBytes(key)
		return nil, ErrInvalidPasswordOrVault
	}

	var appID string
	if err := db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&appID); err != nil || appID != MetaAppID {
		_ = db.Close()
		zeroBytes(key)
		return nil, ErrInvalidPasswordOrVault
	}

	var check string
	if err := db.QueryRow(`PRAGMA quick_check`).Scan(&check); err != nil || check != "ok" {
		_ = db.Close()
		zeroBytes(key)
		return nil, ErrInvalidPasswordOrVault
	}

	v := &Vault{db: db, path: clean, key: key, salt: append([]byte(nil), salt...), passphrase: []byte(password), diskInfo: st}
	if err := v.ensureSchemaMigrations(); err != nil {
		_ = db.Close()
		zeroBytes(v.key)
		zeroBytes(v.salt)
		zeroBytes(v.passphrase)
		return nil, err
	}
	return v, nil
}

// Close closes the underlying SQLite connection and scrubs key material in memory.
func (v *Vault) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	zeroBytes(v.key)
	v.key = nil
	zeroBytes(v.salt)
	v.salt = nil
	zeroBytes(v.passphrase)
	v.passphrase = nil
	v.diskInfo = nil
	if v.db != nil {
		err := v.db.Close()
		v.db = nil
		return err
	}
	return nil
}

// ReloadIfReplaced checks whether the vault file at v.path was atomically replaced on disk
// by another process (e.g. huey-cli backup restore or rekey). If the inode changed, it closes
// the stale handle pointing at the unlinked inode and reopens the new file transparently.
func (v *Vault) ReloadIfReplaced() (bool, error) {
	v.mu.RLock()
	if v.db == nil || v.path == "" || v.diskInfo == nil {
		v.mu.RUnlock()
		return false, nil
	}
	p := v.path
	prevInfo := v.diskInfo
	v.mu.RUnlock()

	st, err := os.Stat(p)
	if err != nil || os.SameFile(prevInfo, st) {
		return false, nil
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil || v.path == "" || v.diskInfo == nil {
		return false, nil
	}
	st, err = os.Stat(v.path)
	if err != nil || os.SameFile(v.diskInfo, st) {
		return false, nil
	}

	newSalt, hasSalt, err := readSaltFile(v.path)
	if err != nil {
		return false, err
	}
	if !hasSalt {
		newSalt = []byte(kdfSaltDomain)
	}

	var newKey []byte
	if bytes.Equal(newSalt, v.salt) && len(v.key) == argonKeyLen {
		newKey = append([]byte(nil), v.key...)
	} else {
		if len(v.passphrase) == 0 {
			return false, ErrInvalidPasswordOrVault
		}
		newKey = DeriveKey(string(v.passphrase), newSalt)
	}

	reopened, err := openEncryptedDB(v.path, newKey)
	if err != nil {
		zeroBytes(newKey)
		return false, err
	}
	var appID string
	if err := reopened.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&appID); err != nil || appID != MetaAppID {
		_ = reopened.Close()
		zeroBytes(newKey)
		return false, ErrInvalidPasswordOrVault
	}

	oldDB := v.db
	oldKey := v.key
	oldSalt := v.salt
	oldInfo := v.diskInfo

	v.db = reopened
	v.key = newKey
	v.salt = append([]byte(nil), newSalt...)
	v.diskInfo = st
	if err := v.ensureSchemaMigrations(); err != nil {
		_ = reopened.Close()
		zeroBytes(newKey)
		v.db = oldDB
		v.key = oldKey
		v.salt = oldSalt
		v.diskInfo = oldInfo
		return false, err
	}
	if oldDB != nil {
		_ = oldDB.Close()
	}
	zeroBytes(oldKey)
	zeroBytes(oldSalt)
	return true, nil
}

// Path returns the vault file path.
func (v *Vault) Path() string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.path
}

// DB exposes the underlying *sql.DB for internal packages.
func (v *Vault) DB() *sql.DB {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.db
}

// WithTx executes fn inside a write-locked SQLite transaction on the open vault.
func (v *Vault) WithTx(fn func(tx *sql.Tx) error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// DataVersion returns SQLite's PRAGMA data_version, which increments whenever
// another database connection or process (e.g. huey-cli) commits a write to this vault.
func (v *Vault) DataVersion() (int64, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return 0, ErrVaultLocked
	}
	var ver int64
	if err := v.db.QueryRow(`PRAGMA data_version`).Scan(&ver); err != nil {
		return 0, err
	}
	return ver, nil
}

// Info returns metadata about the open encrypted vault.
func (v *Vault) Info() (*VaultInfo, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	info := &VaultInfo{
		Path:          v.path,
		Name:          filepath.Base(v.path),
		SchemaVersion: SchemaVersion,
		Cipher:        CipherLabel,
	}
	if st, err := os.Stat(v.path); err == nil {
		info.SizeBytes = st.Size()
	}
	_ = v.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&info.SchemaVersion)
	_ = v.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'created_at'`).Scan(&info.CreatedAt)
	_ = v.db.QueryRow(`SELECT COUNT(*) FROM budgets`).Scan(&info.BudgetCount)
	return info, nil
}

// ChangePassword re-encrypts the vault with a new password and fresh random salt
// using an atomic, rollback-safe copy-verify-swap procedure.
func (v *Vault) ChangePassword(currentPassword, newPassword string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}

	curKey := DeriveKey(currentPassword, v.salt)
	match := subtle.ConstantTimeCompare(curKey, v.key) == 1
	zeroBytes(curKey)
	if !match {
		return ErrInvalidPasswordOrVault
	}

	// Safety snapshot before rekeying.
	_, _ = v.createBackupSnapshotLocked("pre-rekey", true)

	newSalt, err := generateSalt()
	if err != nil {
		return err
	}
	newKey := DeriveKey(newPassword, newSalt)

	dir := filepath.Dir(v.path)
	tmpFile, err := os.CreateTemp(dir, ".huey-rekey-*.tmp")
	if err != nil {
		zeroBytes(newKey)
		zeroBytes(newSalt)
		return fmt.Errorf("allocate rekey target: %w", err)
	}
	tmpPath := tmpFile.Name()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		zeroBytes(newKey)
		zeroBytes(newSalt)
		return fmt.Errorf("chmod rekey target: %w", err)
	}
	_ = tmpFile.Close()

	tmpSaltPath := tmpPath + SaltExtension
	cleanupTmp := func(db *sql.DB) {
		if db != nil {
			_ = db.Close()
		}
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpSaltPath)
		zeroBytes(newKey)
		zeroBytes(newSalt)
	}

	newDB, err := openEncryptedDB(tmpPath, newKey)
	if err != nil {
		cleanupTmp(nil)
		return fmt.Errorf("open rekey target: %w", err)
	}

	if err := execSchema(newDB); err != nil {
		cleanupTmp(newDB)
		return fmt.Errorf("init rekey schema: %w", err)
	}
	if err := execPostMigrationIndexes(newDB); err != nil {
		cleanupTmp(newDB)
		return fmt.Errorf("init rekey indexes: %w", err)
	}

	// Dynamically copy every user table (excluding sqlite_* internals) so newly added tables
	// (automation_hooks, price_fetchers, ...) are never silently dropped during a rekey.
	ctx := context.Background()
	srcTx, err := v.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		cleanupTmp(newDB)
		return err
	}
	var tables []string
	tblRows, err := srcTx.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name ASC`)
	if err != nil {
		_ = srcTx.Rollback()
		cleanupTmp(newDB)
		return err
	}
	defer tblRows.Close()
	for tblRows.Next() {
		var name string
		if err := tblRows.Scan(&name); err != nil {
			tblRows.Close()
			_ = srcTx.Rollback()
			cleanupTmp(newDB)
			return err
		}
		tables = append(tables, name)
	}
	if err := tblRows.Err(); err != nil {
		tblRows.Close()
		_ = srcTx.Rollback()
		cleanupTmp(newDB)
		return err
	}
	tblRows.Close()
	if _, err := newDB.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		_ = srcTx.Rollback()
		cleanupTmp(newDB)
		return err
	}
	dstTx, err := newDB.BeginTx(ctx, nil)
	if err != nil {
		_ = srcTx.Rollback()
		cleanupTmp(newDB)
		return err
	}

	for _, tbl := range tables {
		if err := copyTable(srcTx, dstTx, tbl); err != nil {
			_ = srcTx.Rollback()
			_ = dstTx.Rollback()
			cleanupTmp(newDB)
			return fmt.Errorf("copy table %s: %w", tbl, err)
		}
	}
	_ = srcTx.Rollback()

	if err := dstTx.Commit(); err != nil {
		cleanupTmp(newDB)
		return err
	}
	if _, err := newDB.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		cleanupTmp(newDB)
		return err
	}
	var integrity string
	if err := newDB.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		cleanupTmp(newDB)
		return fmt.Errorf("rekey integrity check failed: %w", err)
	} else if integrity != "ok" {
		cleanupTmp(newDB)
		return fmt.Errorf("rekey integrity check failed: %s", integrity)
	}
	if err := newDB.Close(); err != nil {
		cleanupTmp(nil)
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		cleanupTmp(nil)
		return err
	}
	if err := writeSaltFile(tmpSaltPath, newSalt); err != nil {
		cleanupTmp(nil)
		return fmt.Errorf("write new salt: %w", err)
	}

	// Verify the freshly written rekeyed file decrypts cleanly before touching original.
	verifyDB, err := openEncryptedDB(tmpPath, newKey)
	if err != nil {
		cleanupTmp(nil)
		return fmt.Errorf("verify rekeyed vault open: %w", err)
	}
	var appID string
	verifyErr := verifyDB.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'app'`).Scan(&appID)
	_ = verifyDB.Close()
	if verifyErr != nil {
		cleanupTmp(nil)
		return fmt.Errorf("verify rekeyed vault metadata failed: %w", verifyErr)
	}
	if appID != MetaAppID {
		cleanupTmp(nil)
		return fmt.Errorf("verify rekeyed vault metadata failed: unexpected app id %q", appID)
	}

	// Close current handle and perform rollback-safe swap.
	if err := v.db.Close(); err != nil {
		cleanupTmp(nil)
		return err
	}
	v.db = nil

	saltPath := saltFilePath(v.path)
	bakPath := v.path + ".rekey.bak"
	bakSaltPath := saltPath + ".rekey.bak"
	_ = os.Remove(bakPath)
	_ = os.Remove(bakSaltPath)

	hadOldSalt := false
	if _, err := os.Stat(saltPath); err == nil {
		hadOldSalt = true
	}

	restoreOriginal := func(cause error) error {
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpSaltPath)
		if _, err := os.Stat(bakPath); err == nil {
			_ = os.Rename(bakPath, v.path)
		}
		if hadOldSalt {
			if _, err := os.Stat(bakSaltPath); err == nil {
				_ = os.Rename(bakSaltPath, saltPath)
			}
		} else {
			_ = os.Remove(saltPath)
		}
		zeroBytes(newKey)
		zeroBytes(newSalt)
		if oldDB, rerr := openEncryptedDB(v.path, v.key); rerr == nil {
			v.db = oldDB
		}
		return cause
	}

	if err := os.Rename(v.path, bakPath); err != nil {
		return restoreOriginal(fmt.Errorf("backup original vault: %w", err))
	}
	if hadOldSalt {
		if err := os.Rename(saltPath, bakSaltPath); err != nil {
			return restoreOriginal(fmt.Errorf("backup original salt: %w", err))
		}
	}
	if err := os.Rename(tmpPath, v.path); err != nil {
		return restoreOriginal(fmt.Errorf("swap rekeyed vault: %w", err))
	}
	if err := os.Rename(tmpSaltPath, saltPath); err != nil {
		return restoreOriginal(fmt.Errorf("swap rekeyed salt: %w", err))
	}

	reopened, err := openEncryptedDB(v.path, newKey)
	if err != nil {
		return restoreOriginal(fmt.Errorf("reopen rekeyed vault: %w", err))
	}

	_ = os.Remove(bakPath)
	_ = os.Remove(bakSaltPath)
	zeroBytes(v.key)
	zeroBytes(v.salt)
	zeroBytes(v.passphrase)
	v.db = reopened
	v.key = newKey
	v.salt = newSalt
	v.passphrase = []byte(newPassword)
	v.diskInfo, _ = os.Stat(v.path)
	return nil
}

func copyTable(src *sql.Tx, dst *sql.Tx, table string) error {
	rows, err := src.Query(fmt.Sprintf(`SELECT * FROM "%s"`, table))
	if err != nil {
		return err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return nil
	}

	quotedCols := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
		placeholders[i] = "?"
	}
	//nolint:gosec // quoted sqlite_master table/columns and parameterized placeholders only
	insertSQL := fmt.Sprintf(`INSERT OR REPLACE INTO "%s" (%s) VALUES (%s)`,
		table, strings.Join(quotedCols, ","), strings.Join(placeholders, ","))
	stmt, err := dst.Prepare(insertSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()

	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}

	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		if _, err := stmt.Exec(vals...); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (v *Vault) initSchema() error {
	if err := execSchema(v.db); err != nil {
		return err
	}
	if err := execPostMigrationIndexes(v.db); err != nil {
		return err
	}
	if err := seedDefaultFXRatesDB(v.db, "USD"); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	meta := map[string]string{
		"app":            MetaAppID,
		"schema_version": SchemaVersion,
		"cipher":         CipherLabel,
		"created_at":     now,
	}
	for k, val := range meta {
		if _, err := v.db.Exec(`INSERT OR REPLACE INTO _huey_meta (key, value) VALUES (?, ?)`, k, val); err != nil {
			return err
		}
	}
	return nil
}

func (v *Vault) ensureSchemaMigrations() error {
	// Fast read-only path: when an already-migrated Schema v20 vault is opened (e.g. by huey-cli),
	// avoid issuing DDL writes so read commands never contend for SQLite write locks.
	var currentSchema string
	_ = v.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&currentSchema)
	if currentSchema == SchemaVersion {
		hasTxAmtInt, err0 := columnExists(v.db, "transactions", "amount_int")
		hasFXRateInt, err1 := columnExists(v.db, "fx_rates", "rate_int")
		hasPortfolios, err2 := tableExists(v.db, "portfolios")
		hasEarmarks, err3 := tableExists(v.db, "portfolio_earmarks")
		hasPriorities, err4 := tableExists(v.db, "portfolio_account_priorities")
		hasPosIdx, err5 := indexHasColumn(v.db, "idx_tx_budget_pos_qty", "quantity_int")
		hasPosDateIdx, err6 := indexHasColumn(v.db, "idx_tx_pos_date_qty", "quantity_int")
		hasAccAmtIdx, err7 := indexExists(v.db, "idx_tx_budget_account_amt")
		hasCatIsSavings, err8 := columnExists(v.db, "categories", "is_savings")
		hasPosGlobalIdx, err9 := indexHasColumn(v.db, "idx_tx_pos_qty_global", "quantity_int")
		hasEarmarkAccID, err10 := columnExists(v.db, "portfolio_earmarks", "account_id")
		hasEarmarkAccIdx, err11 := indexExists(v.db, "idx_portfolio_earmarks_account")
		if err0 == nil && err1 == nil && err2 == nil && err3 == nil && err4 == nil && err5 == nil && err6 == nil && err7 == nil && err8 == nil && err9 == nil && err10 == nil && err11 == nil &&
			hasTxAmtInt && hasFXRateInt && hasPortfolios && hasEarmarks && hasPriorities && hasPosIdx && hasPosDateIdx && hasAccAmtIdx && hasCatIsSavings && hasPosGlobalIdx && hasEarmarkAccID && hasEarmarkAccIdx {
			return nil
		}
	}

	// Pre-migration encrypted auto-backup before upgrading any pre-v21 vault; abort (vault untouched) if it fails.
	if currentSchema != "" && currentSchema != SchemaVersion && v.path != "" {
		if _, err := v.createBackupSnapshotLocked("pre-v"+SchemaVersion, false); err != nil {
			return fmt.Errorf("pre-migration backup failed; vault left untouched: %w", err)
		}
	}

	// Fast upgrade path for v20 vaults directly to v21.
	if currentSchema == "20" {
		return MigrateV20ToV21(v.db)
	}
	// Fast upgrade path for v18 and v19 vaults directly to v20 -> v21 without touching pre-v18 legacy DDL.
	if currentSchema == "18" || currentSchema == "19" {
		if err := ensureColumnExists(v.db, "categories", "is_savings", "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
		if err := v.migrateToSchemaV20(currentSchema); err != nil {
			return err
		}
		return MigrateV20ToV21(v.db)
	}
	if currentSchema == SchemaVersion {
		if err := execSchema(v.db); err != nil {
			return err
		}
		if err := ensureColumnExists(v.db, "categories", "is_savings", "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
		return execPostMigrationIndexes(v.db)
	}

	// Pre-v18 legacy vault upgrade path: upgrade through v18 first, then v18 -> v19 -> v20.
	if err := execSchemaV18(v.db); err != nil {
		return err
	}
	// Migrate v1/v2/v3 vaults seamlessly by adding multi-currency, split-transfer, and frozen fx_rate columns if absent.
	var existingPositions int
	_ = v.db.QueryRow(`SELECT COUNT(*) FROM positions`).Scan(&existingPositions)
	if currentSchema != SchemaVersion && existingPositions == 0 {
		if err := ensureColumnExists(v.db, "accounts", "currency_code", "TEXT NOT NULL DEFAULT 'USD'"); err != nil {
			return err
		}
	}
	if err := ensureColumnExists(v.db, "transactions", "exchange_rate", "REAL NOT NULL DEFAULT 1.0"); err != nil {
		return err
	}
	hadFXRate, err := columnExists(v.db, "transactions", "fx_rate")
	if err != nil {
		return err
	}
	if !hadFXRate {
		if _, err := v.db.Exec(`ALTER TABLE "transactions" ADD COLUMN "fx_rate" REAL NOT NULL DEFAULT 1.0`); err != nil {
			return err
		}
		// Backfill existing transactions with their account/position currency's current rate_to_base.
		hasAccCur, _ := columnExists(v.db, "accounts", "currency_code")
		hasFXRateReal, _ := columnExists(v.db, "fx_rates", "rate_to_base")
		if hasFXRateReal {
			var backfillSQL string
			if hasAccCur {
				backfillSQL = `
			UPDATE transactions
			SET fx_rate = COALESCE(
				(SELECT CASE
					WHEN upper(a.currency_code) = upper(b.currency_code) THEN 1.0
					ELSE COALESCE(f.rate_to_base, 1.0)
				 END
				 FROM accounts a
				 JOIN budgets b ON b.id = transactions.budget_id
				 LEFT JOIN fx_rates f ON upper(f.currency_code) = upper(a.currency_code)
				 WHERE a.id = transactions.account_id),
				1.0
			)`
			} else {
				backfillSQL = `
			UPDATE transactions
			SET fx_rate = COALESCE(
				(SELECT CASE
					WHEN upper(COALESCE(ast.quote_currency, b.currency_code)) = upper(b.currency_code) THEN 1.0
					ELSE COALESCE(f.rate_to_base, 1.0)
				 END
				 FROM positions pos
				 JOIN assets ast ON ast.id = pos.asset_id
				 JOIN budgets b ON b.id = transactions.budget_id
				 LEFT JOIN fx_rates f ON upper(f.currency_code) = upper(ast.quote_currency)
				 WHERE pos.id = transactions.position_id),
				1.0
			)`
			}
			if _, err := v.db.Exec(backfillSQL); err != nil {
				return err
			}
		}
	}
	if err := ensureColumnExists(v.db, "sub_transactions", "payee_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumnExists(v.db, "sub_transactions", "transfer_account_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumnExists(v.db, "sub_transactions", "transfer_transaction_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumnExists(v.db, "sub_transactions", "exchange_rate", "REAL NOT NULL DEFAULT 1.0"); err != nil {
		return err
	}
	if err := ensureColumnExists(v.db, "sub_transactions", "transfer_amount", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	var fxCount int
	if err := v.db.QueryRow(`SELECT COUNT(*) FROM fx_rates`).Scan(&fxCount); err == nil && fxCount == 0 {
		baseCurrency := "USD"
		_ = v.db.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&baseCurrency)
		if err := seedDefaultFXRatesDB(v.db, baseCurrency); err != nil {
			return err
		}
	}
	// Schema v5: exact integer minor units + explicit decimal_places + frozen base-currency minor units
	// on transactions, sub_transactions, and monthly_budgets (zero floating-point storage / sub-cent drift).
	_ = v.db.QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&currentSchema)

	hadTxBaseMinor, err := columnExists(v.db, "transactions", "base_amount_minor")
	if err != nil {
		return err
	}
	for _, col := range []struct {
		table, name, def string
	}{
		{"transactions", "amount_minor", "INTEGER NOT NULL DEFAULT 0"},
		{"transactions", "decimal_places", "INTEGER NOT NULL DEFAULT 2"},
		{"transactions", "base_amount_minor", "INTEGER NOT NULL DEFAULT 0"},
		{"transactions", "base_decimal_places", "INTEGER NOT NULL DEFAULT 2"},
		{"sub_transactions", "amount_minor", "INTEGER NOT NULL DEFAULT 0"},
		{"sub_transactions", "decimal_places", "INTEGER NOT NULL DEFAULT 2"},
		{"sub_transactions", "base_amount_minor", "INTEGER NOT NULL DEFAULT 0"},
		{"sub_transactions", "base_decimal_places", "INTEGER NOT NULL DEFAULT 2"},
		{"monthly_budgets", "budgeted_minor", "INTEGER NOT NULL DEFAULT 0"},
		{"monthly_budgets", "decimal_places", "INTEGER NOT NULL DEFAULT 2"},
	} {
		if err := ensureColumnExists(v.db, col.table, col.name, col.def); err != nil {
			return err
		}
	}

	var nonCentMB int
	hasMBBudgeted, _ := columnExists(v.db, "monthly_budgets", "budgeted")
	if hasMBBudgeted {
		_ = v.db.QueryRow(`SELECT COUNT(*) FROM monthly_budgets WHERE (budgeted % 10) != 0 OR (budgeted != 0 AND budgeted_minor = 0)`).Scan(&nonCentMB)
	}

	if !hadFXRate || !hadTxBaseMinor || (currentSchema != "5" && currentSchema != "6" && currentSchema != "7" && currentSchema != "8" && currentSchema != "9" && currentSchema != "10" && currentSchema != "11" && currentSchema != "12" && currentSchema != "13" && currentSchema != "14" && currentSchema != "15" && currentSchema != "16" && currentSchema != "17" && currentSchema != SchemaVersion) || nonCentMB > 0 {
		if err := v.migrateToExactMinorUnits(); err != nil {
			return err
		}
	}

	// Schema v6..v17: Investment Asset Allocation + Starlark import_parsers + autofill modes + automation_hooks + flags.
	if err := v.migrateToSchemaV14(currentSchema); err != nil {
		return err
	}
	// Schema v18: Multi-Asset Unified Ledger (assets, positions, asset_prices, position-based transactions) + lossless migration.
	if err := v.migrateToSchemaV18(currentSchema); err != nil {
		return err
	}
	// Schema v18 -> v19 (interim) -> v20 (clean) -> v21 (account-scoped earmarks).
	if err := v.migrateToSchemaV20("18"); err != nil {
		return err
	}
	if err := MigrateV20ToV21(v.db); err != nil {
		return err
	}
	return nil
}

// migrateToSchemaV14 atomically ensures Schema v6..v17 tables and columns exist and backfills v9 targets.
func (v *Vault) migrateToSchemaV14(currentSchema string) error {
	if currentSchema != SchemaVersion {
		tx, err := v.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(allocationSchemaDDL + multiAssetSchemaDDL + importParsersSchemaDDL + automationHooksSchemaDDL + priceFetchersSchemaDDL); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	for _, col := range []struct {
		table, name, def string
	}{
		{"asset_classes", "asset_kind", "TEXT NOT NULL DEFAULT 'variable'"},
		{"asset_classes", "target_formula", "TEXT NOT NULL DEFAULT ''"},
		{"transactions", "external_id", "TEXT NOT NULL DEFAULT ''"},
		{"transactions", "matched_tx_id", "TEXT NOT NULL DEFAULT ''"},
		{"transactions", "position_id", "TEXT NOT NULL DEFAULT ''"},
		{"transactions", "quantity_scaled", "INTEGER NOT NULL DEFAULT 0"},
		{"transactions", "unit_price_micros", "INTEGER NOT NULL DEFAULT 0"},
		{"transactions", "transfer_position_id", "TEXT NOT NULL DEFAULT ''"},
		{"sub_transactions", "transfer_position_id", "TEXT NOT NULL DEFAULT ''"},
		{"payees", "target_position_id", "TEXT NOT NULL DEFAULT ''"},
		{"scheduled_transactions", "position_id", "TEXT NOT NULL DEFAULT ''"},
		{"import_parsers", "position_id", "TEXT NOT NULL DEFAULT ''"},
		{"categories", "target_amount_minor", "INTEGER DEFAULT NULL"},
		{"categories", "autofill_mode", "TEXT NOT NULL DEFAULT ''"},
		{"categories", "autofill_avg_months", "INTEGER NOT NULL DEFAULT 0"},
		{"categories", "allocation_asset_class_id", "TEXT NOT NULL DEFAULT ''"},
		{"categories", "is_savings", "INTEGER NOT NULL DEFAULT 0"},
		{"import_parsers", "sort_order", "INTEGER NOT NULL DEFAULT 0"},
		{"automation_hooks", "sort_order", "INTEGER NOT NULL DEFAULT 0"},
		{"price_fetchers", "sort_order", "INTEGER NOT NULL DEFAULT 0"},
		{"transactions", "flag", "TEXT NOT NULL DEFAULT ''"},
		{"sub_transactions", "flag", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumnExists(v.db, col.table, col.name, col.def); err != nil {
			return err
		}
	}
	// Ensure legacy investment_holdings columns exist ONLY if that table is still present (pre-v18 vaults).
	if hasHoldingsTable, _ := tableExists(v.db, "investment_holdings"); hasHoldingsTable {
		for _, col := range []struct {
			table, name, def string
		}{
			{"investment_holdings", "units", "REAL NOT NULL DEFAULT 0"},
			{"investment_holdings", "unit_price_minor", "INTEGER NOT NULL DEFAULT 0"},
			{"investment_holdings", "valuation_mode", "TEXT NOT NULL DEFAULT ''"},
			{"investment_holdings", "unit_price_micros", "INTEGER NOT NULL DEFAULT 0"},
			{"investment_holdings", "price_plugin_id", "TEXT NOT NULL DEFAULT ''"},
			{"investment_holdings", "price_params_json", "TEXT NOT NULL DEFAULT ''"},
			{"investment_holdings", "category_id", "TEXT NOT NULL DEFAULT ''"},
			{"investment_holdings", "price_updated_at", "TEXT NOT NULL DEFAULT ''"},
			{"investment_holdings", "price_error", "TEXT NOT NULL DEFAULT ''"},
		} {
			if err := ensureColumnExists(v.db, col.table, col.name, col.def); err != nil {
				return err
			}
		}
		if _, err := v.db.Exec(`
			UPDATE investment_holdings
			SET valuation_mode = CASE WHEN use_account_balance = 1 THEN 'account_balance' ELSE 'manual' END
			WHERE valuation_mode = ''
		`); err != nil {
			return err
		}
		if _, err := v.db.Exec(`
			UPDATE investment_holdings
			SET unit_price_micros = CASE decimal_places
				WHEN 0 THEN unit_price_minor * 1000000
				WHEN 1 THEN unit_price_minor * 100000
				WHEN 3 THEN unit_price_minor * 1000
				ELSE unit_price_minor * 10000 END
			WHERE unit_price_micros = 0 AND unit_price_minor != 0
		`); err != nil {
			return err
		}
	}
	// Backfill v9 vaults: any category with a target_amount_minor set gets autofill_mode = 'target'.
	if _, err := v.db.Exec(`
		UPDATE categories
		SET autofill_mode = 'target'
		WHERE target_amount_minor IS NOT NULL AND autofill_mode = ''
	`); err != nil {
		return err
	}
	return nil
}

// migrateToExactMinorUnits atomically backfills and heals transactions, sub_transactions, and monthly_budgets
// to exact integer minor units + frozen base_amount_minor with explicit decimal_places.
func (v *Vault) migrateToExactMinorUnits() error {
	// Schema probes must run BEFORE Begin: the pool holds a single connection, so querying v.db while tx is open deadlocks.
	hasAccCur, _ := columnExists(v.db, "accounts", "currency_code")
	hasMBBudgeted, _ := columnExists(v.db, "monthly_budgets", "budgeted")
	hasTxAmount, _ := columnExists(v.db, "transactions", "amount")
	hasSubAmount, _ := columnExists(v.db, "sub_transactions", "amount")
	if !hasMBBudgeted && !hasTxAmount && !hasSubAmount {
		return nil
	}
	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// 1. Heal & backfill monthly_budgets.
	if hasMBBudgeted {
		mbRows, err := tx.Query(`
		SELECT mb.budget_id, mb.month, mb.category_id, mb.budgeted, COALESCE(b.currency_code, 'USD')
		FROM monthly_budgets mb
		LEFT JOIN budgets b ON b.id = mb.budget_id
	`)
		if err != nil {
			return err
		}
		defer mbRows.Close()
		type mbFix struct {
			budgetID string
			month    string
			catID    string
			minor    int64
			dp       int
			milli    int64
		}
		var mbFixes []mbFix
		for mbRows.Next() {
			var budgetID, month, catID, baseCur string
			var budMilli int64
			if err := mbRows.Scan(&budgetID, &month, &catID, &budMilli, &baseCur); err != nil {
				mbRows.Close()
				return err
			}
			dp := CurrencyDecimalPlaces(baseCur)
			minor := MilliToMinor(budMilli, dp)
			mbFixes = append(mbFixes, mbFix{
				budgetID: budgetID,
				month:    month,
				catID:    catID,
				minor:    minor,
				dp:       dp,
				milli:    MinorToMilli(minor, dp),
			})
		}
		if err := mbRows.Err(); err != nil {
			mbRows.Close()
			return err
		}
		mbRows.Close()

		if len(mbFixes) > 0 {
			stmt, err := tx.Prepare(`
			UPDATE monthly_budgets
			SET budgeted_minor = ?, decimal_places = ?, budgeted = ?
			WHERE budget_id = ? AND month = ? AND category_id = ?
		`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, f := range mbFixes {
				if _, err := stmt.Exec(f.minor, f.dp, f.milli, f.budgetID, f.month, f.catID); err != nil {
					stmt.Close()
					return err
				}
			}
			stmt.Close()
		}
	}

	// 2. Backfill transactions with exact native minor units and frozen base minor units.
	type txFix struct {
		id        string
		amtMinor  int64
		dp        int
		baseMinor int64
		baseDP    int
		fxRate    float64
	}
	txMap := make(map[string]txFix)
	if hasTxAmount {
		txSelectSQL := `
		SELECT t.id, t.amount, t.fx_rate, COALESCE(ast.quote_currency, b.currency_code, 'USD'), COALESCE(b.currency_code, 'USD')
		FROM transactions t
		LEFT JOIN positions pos ON pos.id = t.position_id
		LEFT JOIN assets ast ON ast.id = pos.asset_id
		LEFT JOIN budgets b ON b.id = t.budget_id
	`
		if hasAccCur {
			txSelectSQL = `
		SELECT t.id, t.amount, t.fx_rate, COALESCE(a.currency_code, b.currency_code, 'USD'), COALESCE(b.currency_code, 'USD')
		FROM transactions t
		LEFT JOIN accounts a ON a.id = t.account_id
		LEFT JOIN budgets b ON b.id = t.budget_id
	`
		}
		txRows, err := tx.Query(txSelectSQL)
		if err != nil {
			return err
		}
		defer txRows.Close()
		var txFixes []txFix
		for txRows.Next() {
			var id, accCur, baseCur string
			var amtMilli int64
			var fxRate float64
			if err := txRows.Scan(&id, &amtMilli, &fxRate, &accCur, &baseCur); err != nil {
				txRows.Close()
				return err
			}
			if ValidateFXRate(fxRate) != nil {
				fxRate = 1.0
			}
			dp := CurrencyDecimalPlaces(accCur)
			baseDP := CurrencyDecimalPlaces(baseCur)
			amtMinor := MilliToMinor(amtMilli, dp)
			baseMinor := ConvertMinorWithRate(amtMinor, dp, fxRate, baseDP)
			f := txFix{
				id:        id,
				amtMinor:  amtMinor,
				dp:        dp,
				baseMinor: baseMinor,
				baseDP:    baseDP,
				fxRate:    fxRate,
			}
			txFixes = append(txFixes, f)
			txMap[id] = f
		}
		if err := txRows.Err(); err != nil {
			txRows.Close()
			return err
		}
		txRows.Close()

		if len(txFixes) > 0 {
			stmt, err := tx.Prepare(`
			UPDATE transactions
			SET amount = ?, amount_minor = ?, decimal_places = ?, base_amount_minor = ?, base_decimal_places = ?
			WHERE id = ?
		`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for _, f := range txFixes {
				if _, err := stmt.Exec(MinorToMilli(f.amtMinor, f.dp), f.amtMinor, f.dp, f.baseMinor, f.baseDP, f.id); err != nil {
					stmt.Close()
					return err
				}
			}
			stmt.Close()
		}
	}

	// 3. Backfill sub_transactions grouped by parent transaction so split sums match parent identically.
	if !hasSubAmount {
		return tx.Commit()
	}
	type subRaw struct {
		id       string
		amtMilli int64
	}
	subsByParent := make(map[string][]subRaw)
	sRows, err := tx.Query(`SELECT id, transaction_id, amount FROM sub_transactions ORDER BY rowid ASC`)
	if err != nil {
		return err
	}
	defer sRows.Close()
	for sRows.Next() {
		var sid, pid string
		var amtMilli int64
		if err := sRows.Scan(&sid, &pid, &amtMilli); err != nil {
			sRows.Close()
			return err
		}
		subsByParent[pid] = append(subsByParent[pid], subRaw{id: sid, amtMilli: amtMilli})
	}
	if err := sRows.Err(); err != nil {
		sRows.Close()
		return err
	}
	sRows.Close()

	if len(subsByParent) > 0 {
		stmt, err := tx.Prepare(`
			UPDATE sub_transactions
			SET amount = ?, amount_minor = ?, decimal_places = ?, base_amount_minor = ?, base_decimal_places = ?
			WHERE id = ?
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for pid, subs := range subsByParent {
			parent, ok := txMap[pid]
			if !ok {
				continue
			}
			rawMillis := make([]int64, len(subs))
			for i, s := range subs {
				rawMillis[i] = s.amtMilli
			}
			subMinors := ConvertSplitMilliToMinor(parent.amtMinor, rawMillis, parent.dp)
			subBaseMinors := ConvertSplitMinorWithRate(parent.amtMinor, subMinors, parent.dp, parent.fxRate, parent.baseDP)
			for i, s := range subs {
				if _, err := stmt.Exec(MinorToMilli(subMinors[i], parent.dp), subMinors[i], parent.dp, subBaseMinors[i], parent.baseDP, s.id); err != nil {
					stmt.Close()
					return err
				}
			}
		}
		stmt.Close()
	}

	return tx.Commit()
}

func indexExists(db *sql.DB, indexName string) (bool, error) {
	var found int
	err := db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = 'index' AND name = ?`, indexName).Scan(&found)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return found == 1, nil
}

func indexHasColumn(db *sql.DB, indexName, columnName string) (bool, error) {
	exists, err := indexExists(db, indexName)
	if err != nil || !exists {
		return false, err
	}
	rows, err := db.Query(fmt.Sprintf(`PRAGMA index_info("%s")`, indexName))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var seqno, cid int
		var name sql.NullString
		if err := rows.Scan(&seqno, &cid, &name); err != nil {
			return false, err
		}
		if name.Valid && strings.EqualFold(name.String, columnName) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func columnExists(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func ensureColumnExists(db *sql.DB, table, column, def string) error {
	exists, err := columnExists(db, table, column)
	if err != nil || exists {
		return err
	}
	_, err = db.Exec(fmt.Sprintf(`ALTER TABLE "%s" ADD COLUMN "%s" %s`, table, column, def))
	return err
}

func execSchema(db *sql.DB) error {
	const ddl = `
CREATE TABLE IF NOT EXISTS _huey_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS budgets (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	currency_code TEXT NOT NULL DEFAULT 'USD',
	currency_locale TEXT NOT NULL DEFAULT 'en_US',
	date_locale TEXT NOT NULL DEFAULT 'en_US',
	source_type TEXT NOT NULL DEFAULT 'native',
	source_path TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS fx_rates (
	currency_code TEXT PRIMARY KEY,
	rate_int TEXT NOT NULL DEFAULT '1',
	rate_scale INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS imported_ynab_sources (
	source_path TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL DEFAULT '',
	currency_code TEXT NOT NULL DEFAULT 'USD',
	imported_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	account_type TEXT NOT NULL DEFAULT 'Checking',
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_accounts_budget ON accounts(budget_id);

CREATE TABLE IF NOT EXISTS master_categories (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_master_cats_budget ON master_categories(budget_id);

CREATE TABLE IF NOT EXISTS categories (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	master_category_id TEXT NOT NULL REFERENCES master_categories(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT '',
	target_amount_int TEXT DEFAULT NULL,
	target_amount_scale INTEGER DEFAULT NULL,
	autofill_mode TEXT NOT NULL DEFAULT '',
	autofill_avg_months INTEGER NOT NULL DEFAULT 0,
	is_savings INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_cats_budget ON categories(budget_id);

CREATE TABLE IF NOT EXISTS payees (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	target_account_id TEXT NOT NULL DEFAULT '',
	target_position_id TEXT NOT NULL DEFAULT '',
	auto_fill_category_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_payees_budget ON payees(budget_id);

CREATE TABLE IF NOT EXISTS monthly_budgets (
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	month TEXT NOT NULL,
	category_id TEXT NOT NULL,
	budgeted_int TEXT NOT NULL DEFAULT '0',
	budgeted_scale INTEGER NOT NULL DEFAULT 2,
	overspending_handling TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (budget_id, month, category_id)
);
CREATE INDEX IF NOT EXISTS idx_monthly_budgets_lookup ON monthly_budgets(budget_id, month);

CREATE TABLE IF NOT EXISTS transactions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	position_id TEXT NOT NULL DEFAULT '',
	date TEXT NOT NULL,
	amount_int TEXT NOT NULL DEFAULT '0',
	amount_scale INTEGER NOT NULL DEFAULT 2,
	quantity_int TEXT NOT NULL DEFAULT '0',
	quantity_scale INTEGER NOT NULL DEFAULT 2,
	unit_price_int TEXT NOT NULL DEFAULT '0',
	unit_price_scale INTEGER NOT NULL DEFAULT 6,
	base_amount_int TEXT NOT NULL DEFAULT '0',
	base_amount_scale INTEGER NOT NULL DEFAULT 2,
	payee_id TEXT NOT NULL DEFAULT '',
	category_id TEXT NOT NULL DEFAULT '',
	memo TEXT NOT NULL DEFAULT '',
	cleared TEXT NOT NULL DEFAULT 'Uncleared',
	flag TEXT NOT NULL DEFAULT '',
	transfer_account_id TEXT NOT NULL DEFAULT '',
	transfer_position_id TEXT NOT NULL DEFAULT '',
	transfer_transaction_id TEXT NOT NULL DEFAULT '',
	exchange_rate_int TEXT NOT NULL DEFAULT '1',
	exchange_rate_scale INTEGER NOT NULL DEFAULT 0,
	fx_rate_int TEXT NOT NULL DEFAULT '1',
	fx_rate_scale INTEGER NOT NULL DEFAULT 0,
	external_id TEXT NOT NULL DEFAULT '',
	matched_tx_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tx_budget_date ON transactions(budget_id, date DESC);
CREATE INDEX IF NOT EXISTS idx_tx_account_date ON transactions(account_id, date DESC);
CREATE INDEX IF NOT EXISTS idx_tx_category ON transactions(budget_id, category_id);

CREATE TABLE IF NOT EXISTS sub_transactions (
	id TEXT PRIMARY KEY,
	transaction_id TEXT NOT NULL REFERENCES transactions(id) ON DELETE CASCADE,
	category_id TEXT NOT NULL DEFAULT '',
	amount_int TEXT NOT NULL DEFAULT '0',
	amount_scale INTEGER NOT NULL DEFAULT 2,
	base_amount_int TEXT NOT NULL DEFAULT '0',
	base_amount_scale INTEGER NOT NULL DEFAULT 2,
	memo TEXT NOT NULL DEFAULT '',
	flag TEXT NOT NULL DEFAULT '',
	payee_id TEXT NOT NULL DEFAULT '',
	transfer_account_id TEXT NOT NULL DEFAULT '',
	transfer_position_id TEXT NOT NULL DEFAULT '',
	transfer_transaction_id TEXT NOT NULL DEFAULT '',
	exchange_rate_int TEXT NOT NULL DEFAULT '1',
	exchange_rate_scale INTEGER NOT NULL DEFAULT 0,
	transfer_amount_int TEXT NOT NULL DEFAULT '0',
	transfer_amount_scale INTEGER NOT NULL DEFAULT 3
);
CREATE INDEX IF NOT EXISTS idx_subtx_tx ON sub_transactions(transaction_id);

CREATE TABLE IF NOT EXISTS scheduled_transactions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL,
	position_id TEXT NOT NULL DEFAULT '',
	date TEXT NOT NULL,
	frequency TEXT NOT NULL DEFAULT '',
	amount_int TEXT NOT NULL DEFAULT '0',
	amount_scale INTEGER NOT NULL DEFAULT 3,
	payee_id TEXT NOT NULL DEFAULT '',
	category_id TEXT NOT NULL DEFAULT '',
	memo TEXT NOT NULL DEFAULT ''
);
` + allocationSchemaV20DDL + multiPortfolioSchemaDDL + multiAssetSchemaV20DDL + importParsersSchemaDDL + automationHooksSchemaDDL + priceFetchersSchemaDDL
	_, err := db.Exec(ddl)
	return err
}

// execSchemaV18 creates the legacy Schema v18 tables when upgrading pre-v18 vaults through v18 -> v19 -> v20.
func execSchemaV18(db *sql.DB) error {
	const ddl = `
CREATE TABLE IF NOT EXISTS _huey_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS budgets (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	currency_code TEXT NOT NULL DEFAULT 'USD',
	currency_locale TEXT NOT NULL DEFAULT 'en_US',
	date_locale TEXT NOT NULL DEFAULT 'en_US',
	source_type TEXT NOT NULL DEFAULT 'native',
	source_path TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS fx_rates (
	currency_code TEXT PRIMARY KEY,
	rate_to_base REAL NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS imported_ynab_sources (
	source_path TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL DEFAULT '',
	currency_code TEXT NOT NULL DEFAULT 'USD',
	imported_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	account_type TEXT NOT NULL DEFAULT 'Checking',
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_accounts_budget ON accounts(budget_id);

CREATE TABLE IF NOT EXISTS master_categories (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_master_cats_budget ON master_categories(budget_id);

CREATE TABLE IF NOT EXISTS categories (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	master_category_id TEXT NOT NULL REFERENCES master_categories(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT '',
	target_amount_minor INTEGER DEFAULT NULL,
	autofill_mode TEXT NOT NULL DEFAULT '',
	autofill_avg_months INTEGER NOT NULL DEFAULT 0,
	allocation_asset_class_id TEXT NOT NULL DEFAULT '',
	is_savings INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_cats_budget ON categories(budget_id);

CREATE TABLE IF NOT EXISTS payees (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	target_account_id TEXT NOT NULL DEFAULT '',
	target_position_id TEXT NOT NULL DEFAULT '',
	auto_fill_category_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_payees_budget ON payees(budget_id);

CREATE TABLE IF NOT EXISTS monthly_budgets (
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	month TEXT NOT NULL,
	category_id TEXT NOT NULL,
	budgeted INTEGER NOT NULL DEFAULT 0,
	budgeted_minor INTEGER NOT NULL DEFAULT 0,
	decimal_places INTEGER NOT NULL DEFAULT 2,
	overspending_handling TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (budget_id, month, category_id)
);
CREATE INDEX IF NOT EXISTS idx_monthly_budgets_lookup ON monthly_budgets(budget_id, month);

CREATE TABLE IF NOT EXISTS transactions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	position_id TEXT NOT NULL DEFAULT '',
	date TEXT NOT NULL,
	amount INTEGER NOT NULL DEFAULT 0,
	amount_minor INTEGER NOT NULL DEFAULT 0,
	decimal_places INTEGER NOT NULL DEFAULT 2,
	quantity_scaled INTEGER NOT NULL DEFAULT 0,
	unit_price_micros INTEGER NOT NULL DEFAULT 0,
	base_amount_minor INTEGER NOT NULL DEFAULT 0,
	base_decimal_places INTEGER NOT NULL DEFAULT 2,
	payee_id TEXT NOT NULL DEFAULT '',
	category_id TEXT NOT NULL DEFAULT '',
	memo TEXT NOT NULL DEFAULT '',
	cleared TEXT NOT NULL DEFAULT 'Uncleared',
	flag TEXT NOT NULL DEFAULT '',
	transfer_account_id TEXT NOT NULL DEFAULT '',
	transfer_position_id TEXT NOT NULL DEFAULT '',
	transfer_transaction_id TEXT NOT NULL DEFAULT '',
	exchange_rate REAL NOT NULL DEFAULT 1.0,
	fx_rate REAL NOT NULL DEFAULT 1.0,
	external_id TEXT NOT NULL DEFAULT '',
	matched_tx_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tx_budget_date ON transactions(budget_id, date DESC);
CREATE INDEX IF NOT EXISTS idx_tx_account_date ON transactions(account_id, date DESC);
CREATE INDEX IF NOT EXISTS idx_tx_category ON transactions(budget_id, category_id);

CREATE TABLE IF NOT EXISTS sub_transactions (
	id TEXT PRIMARY KEY,
	transaction_id TEXT NOT NULL REFERENCES transactions(id) ON DELETE CASCADE,
	category_id TEXT NOT NULL DEFAULT '',
	amount INTEGER NOT NULL DEFAULT 0,
	amount_minor INTEGER NOT NULL DEFAULT 0,
	decimal_places INTEGER NOT NULL DEFAULT 2,
	base_amount_minor INTEGER NOT NULL DEFAULT 0,
	base_decimal_places INTEGER NOT NULL DEFAULT 2,
	memo TEXT NOT NULL DEFAULT '',
	flag TEXT NOT NULL DEFAULT '',
	payee_id TEXT NOT NULL DEFAULT '',
	transfer_account_id TEXT NOT NULL DEFAULT '',
	transfer_position_id TEXT NOT NULL DEFAULT '',
	transfer_transaction_id TEXT NOT NULL DEFAULT '',
	exchange_rate REAL NOT NULL DEFAULT 1.0,
	transfer_amount INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_subtx_tx ON sub_transactions(transaction_id);

CREATE TABLE IF NOT EXISTS scheduled_transactions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL,
	position_id TEXT NOT NULL DEFAULT '',
	date TEXT NOT NULL,
	frequency TEXT NOT NULL DEFAULT '',
	amount INTEGER NOT NULL DEFAULT 0,
	payee_id TEXT NOT NULL DEFAULT '',
	category_id TEXT NOT NULL DEFAULT '',
	memo TEXT NOT NULL DEFAULT ''
);
` + allocationSchemaDDL + multiAssetSchemaDDL + importParsersSchemaDDL + automationHooksSchemaDDL + priceFetchersSchemaDDL
	_, err := db.Exec(ddl)
	return err
}

const priceFetchersSchemaDDL = `
CREATE TABLE IF NOT EXISTS price_fetchers (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	script TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_price_fetchers_budget ON price_fetchers(budget_id);
`

const automationHooksSchemaDDL = `
CREATE TABLE IF NOT EXISTS automation_hooks (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	event_type TEXT NOT NULL DEFAULT 'on_transaction_added',
	script TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	priority INTEGER NOT NULL DEFAULT 100,
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_automation_hooks_budget_event ON automation_hooks(budget_id, event_type, enabled, priority);
`

const importParsersSchemaDDL = `
CREATE TABLE IF NOT EXISTS import_parsers (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	account_id TEXT NOT NULL DEFAULT '',
	position_id TEXT NOT NULL DEFAULT '',
	file_types TEXT NOT NULL DEFAULT 'csv,html,pdf',
	script TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_import_parsers_budget ON import_parsers(budget_id);
`

const multiAssetSchemaV20DDL = `
CREATE TABLE IF NOT EXISTS assets (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	code TEXT NOT NULL,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'cash',
	quote_currency TEXT NOT NULL DEFAULT '',
	precision INTEGER NOT NULL DEFAULT 2,
	asset_class_id TEXT NOT NULL DEFAULT '',
	ticker TEXT NOT NULL DEFAULT '',
	valuation_mode TEXT NOT NULL DEFAULT 'manual',
	unit_price_int TEXT NOT NULL DEFAULT '0',
	unit_price_scale INTEGER NOT NULL DEFAULT 6,
	price_plugin_id TEXT NOT NULL DEFAULT '',
	price_params_json TEXT NOT NULL DEFAULT '',
	price_updated_at TEXT NOT NULL DEFAULT '',
	price_error TEXT NOT NULL DEFAULT '',
	notes TEXT NOT NULL DEFAULT '',
	UNIQUE(budget_id, code)
);
CREATE INDEX IF NOT EXISTS idx_assets_budget_kind ON assets(budget_id, kind);

CREATE TABLE IF NOT EXISTS positions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	on_budget INTEGER NOT NULL DEFAULT 0,
	hidden INTEGER NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT '',
	UNIQUE(account_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_positions_budget_account ON positions(budget_id, account_id);
CREATE INDEX IF NOT EXISTS idx_positions_budget_asset ON positions(budget_id, asset_id);
CREATE INDEX IF NOT EXISTS idx_positions_budget_onbudget ON positions(budget_id, on_budget);

CREATE TABLE IF NOT EXISTS asset_prices (
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	date TEXT NOT NULL,
	price_int TEXT NOT NULL DEFAULT '0',
	price_scale INTEGER NOT NULL DEFAULT 6,
	rate_int TEXT NOT NULL DEFAULT '0',
	rate_scale INTEGER NOT NULL DEFAULT 0,
	quote_currency TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'manual',
	updated_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (asset_id, date)
);
CREATE INDEX IF NOT EXISTS idx_asset_prices_asset_date ON asset_prices(asset_id, date DESC);
`

const allocationSchemaV20DDL = `
CREATE TABLE IF NOT EXISTS asset_classes (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '#18181B',
	asset_kind TEXT NOT NULL DEFAULT 'variable',
	target_pct_bps INTEGER NOT NULL DEFAULT 0,
	target_formula TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_asset_classes_budget ON asset_classes(budget_id);
`

const multiAssetSchemaDDL = `
CREATE TABLE IF NOT EXISTS assets (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	code TEXT NOT NULL,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'cash',
	quote_currency TEXT NOT NULL DEFAULT '',
	precision INTEGER NOT NULL DEFAULT 2,
	asset_class_id TEXT NOT NULL DEFAULT '',
	ticker TEXT NOT NULL DEFAULT '',
	valuation_mode TEXT NOT NULL DEFAULT 'manual',
	unit_price_micros INTEGER NOT NULL DEFAULT 0,
	price_plugin_id TEXT NOT NULL DEFAULT '',
	price_params_json TEXT NOT NULL DEFAULT '',
	price_updated_at TEXT NOT NULL DEFAULT '',
	price_error TEXT NOT NULL DEFAULT '',
	notes TEXT NOT NULL DEFAULT '',
	UNIQUE(budget_id, code)
);
CREATE INDEX IF NOT EXISTS idx_assets_budget_kind ON assets(budget_id, kind);

CREATE TABLE IF NOT EXISTS positions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	on_budget INTEGER NOT NULL DEFAULT 0,
	in_allocation INTEGER NOT NULL DEFAULT 1,
	asset_class_override_id TEXT NOT NULL DEFAULT '',
	hidden INTEGER NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT '',
	UNIQUE(account_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_positions_budget_account ON positions(budget_id, account_id);
CREATE INDEX IF NOT EXISTS idx_positions_budget_asset ON positions(budget_id, asset_id);
CREATE INDEX IF NOT EXISTS idx_positions_budget_onbudget ON positions(budget_id, on_budget);

CREATE TABLE IF NOT EXISTS asset_prices (
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	date TEXT NOT NULL,
	price_micros INTEGER NOT NULL DEFAULT 0,
	rate REAL NOT NULL DEFAULT 0,
	quote_currency TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'manual',
	updated_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (asset_id, date)
);
CREATE INDEX IF NOT EXISTS idx_asset_prices_asset_date ON asset_prices(asset_id, date DESC);
`

const allocationSchemaDDL = `
CREATE TABLE IF NOT EXISTS asset_classes (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '#18181B',
	asset_kind TEXT NOT NULL DEFAULT 'variable',
	target_pct_bps INTEGER NOT NULL DEFAULT 0,
	target_formula TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_asset_classes_budget ON asset_classes(budget_id);

CREATE TABLE IF NOT EXISTS allocation_settings (
	budget_id TEXT PRIMARY KEY REFERENCES budgets(id) ON DELETE CASCADE,
	user_age INTEGER NOT NULL DEFAULT 0,
	age_rule TEXT NOT NULL DEFAULT 'custom'
);
`

func tableExists(db *sql.DB, tableName string) (bool, error) {
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, tableName).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return name != "", nil
}

// execPostMigrationIndexes creates covering indexes for Schema v20.
func execPostMigrationIndexes(db *sql.DB) error {
	// Drop any legacy v18 covering indexes if they still exist with old column sets.
	for _, oldIdx := range []string{"idx_tx_budget_account_minor"} {
		_, _ = db.Exec(`DROP INDEX IF EXISTS ` + oldIdx)
	}
	if hasQtyInt, err := indexHasColumn(db, "idx_tx_budget_pos_qty", "quantity_int"); err == nil && !hasQtyInt {
		if _, err := db.Exec(`DROP INDEX IF EXISTS idx_tx_budget_pos_qty`); err != nil {
			return err
		}
	}
	if hasDateQtyInt, err := indexHasColumn(db, "idx_tx_pos_date_qty", "quantity_int"); err == nil && !hasDateQtyInt {
		if _, err := db.Exec(`DROP INDEX IF EXISTS idx_tx_pos_date_qty`); err != nil {
			return err
		}
	}
	for _, idxDDL := range []string{
		`CREATE INDEX IF NOT EXISTS idx_tx_budget_account_amt ON transactions(budget_id, account_id, amount_int, amount_scale)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_budget_payee_date ON transactions(budget_id, payee_id, date)`,
		`CREATE INDEX IF NOT EXISTS idx_subtx_payee_tx ON sub_transactions(payee_id, transaction_id)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_budget_matched ON transactions(budget_id, matched_tx_id) WHERE matched_tx_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_tx_budget_pos_qty ON transactions(budget_id, position_id, cleared, quantity_int, quantity_scale, base_amount_int, base_amount_scale)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_budget_pos_date ON transactions(budget_id, position_id, date DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_pos_date_qty ON transactions(budget_id, position_id, date, cleared, quantity_int, quantity_scale, base_amount_int, base_amount_scale)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_pos_qty_global ON transactions(position_id, quantity_int, quantity_scale)`,
	} {
		if _, err := db.Exec(idxDDL); err != nil {
			return err
		}
	}
	if hasAccCol, err := columnExists(db, "portfolio_earmarks", "account_id"); err == nil && hasAccCol {
		if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_account ON portfolio_earmarks(account_id, asset_code)`); err != nil {
			return err
		}
	}
	return nil
}
