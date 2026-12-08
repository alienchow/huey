package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestVaultRenameMovesFilesSaltAndBackups(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "household.huey.db")
	pass := "rename-pass-2026"

	v, err := Create(origPath, pass)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	bud, err := v.CreateBudget("Main Ledger", "SGD", true)
	if err != nil {
		_ = v.Close()
		t.Fatalf("CreateBudget failed: %v", err)
	}
	snap, err := v.CreateBackupSnapshot("before-rename", false)
	if err != nil {
		_ = v.Close()
		t.Fatalf("CreateBackupSnapshot failed: %v", err)
	}

	oldBackupDir := backupDirForVault(origPath)
	if _, err := os.Stat(oldBackupDir); err != nil {
		_ = v.Close()
		t.Fatalf("expected backup dir at %s: %v", oldBackupDir, err)
	}

	// Rename with whitespace and uppercase .HUEY.DB suffix — should strip cleanly.
	info, err := v.Rename("  family-2026.HUEY.DB  ")
	if err != nil {
		_ = v.Close()
		t.Fatalf("Rename failed: %v", err)
	}

	wantPath := filepath.Join(dir, "family-2026.huey.db")
	if info.Path != wantPath {
		t.Fatalf("info.Path = %q, want %q", info.Path, wantPath)
	}
	if info.Name != "family-2026.huey.db" {
		t.Fatalf("info.Name = %q, want %q", info.Name, "family-2026.huey.db")
	}
	if info.BudgetCount != 1 {
		t.Fatalf("info.BudgetCount = %d, want 1", info.BudgetCount)
	}
	if v.Path() != wantPath {
		t.Fatalf("v.Path() = %q, want %q", v.Path(), wantPath)
	}

	// Old files must be gone; new files must exist.
	if _, err := os.Stat(origPath); !os.IsNotExist(err) {
		t.Fatalf("expected old vault file to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(saltFilePath(origPath)); !os.IsNotExist(err) {
		t.Fatalf("expected old salt file to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected new vault file to exist: %v", err)
	}
	if _, err := os.Stat(saltFilePath(wantPath)); err != nil {
		t.Fatalf("expected new salt file to exist: %v", err)
	}

	// Backup directory and snapshot must have moved seamlessly.
	newBackupDir := backupDirForVault(wantPath)
	if _, err := os.Stat(oldBackupDir); !os.IsNotExist(err) {
		t.Fatalf("expected old backup dir to be moved, stat err=%v", err)
	}
	if _, err := os.Stat(newBackupDir); err != nil {
		t.Fatalf("expected new backup dir at %s: %v", newBackupDir, err)
	}
	snaps, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackups after rename failed: %v", err)
	}
	if len(snaps) != 1 || snaps[0].ID != snap.ID {
		t.Fatalf("expected snapshot %q after rename, got %+v", snap.ID, snaps)
	}

	// No-op rename to the same name should succeed cleanly.
	noopInfo, err := v.Rename("family-2026")
	if err != nil {
		t.Fatalf("no-op Rename failed: %v", err)
	}
	if noopInfo.Path != wantPath {
		t.Fatalf("no-op info.Path = %q, want %q", noopInfo.Path, wantPath)
	}

	// Close and reopen from disk using the original passphrase to verify salt + encryption integrity.
	if err := v.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	reopened, err := Open(wantPath, pass)
	if err != nil {
		t.Fatalf("Open renamed vault failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	budgets, err := reopened.ListBudgets()
	if err != nil || len(budgets) != 1 || budgets[0].ID != bud.ID || budgets[0].Name != "Main Ledger" {
		t.Fatalf("budgets after reopen = %+v, err=%v", budgets, err)
	}
}

func TestVaultRenameCaseOnly(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "alpha.huey.db")
	pass := "case-rename-2026"

	v, err := Create(origPath, pass)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if _, err := v.CreateBackupSnapshot("snap1", false); err != nil {
		_ = v.Close()
		t.Fatalf("CreateBackupSnapshot failed: %v", err)
	}

	info, err := v.Rename("Alpha")
	if err != nil {
		_ = v.Close()
		t.Fatalf("case-only Rename failed: %v", err)
	}
	wantPath := filepath.Join(dir, "Alpha.huey.db")
	if info.Path != wantPath || info.Name != "Alpha.huey.db" {
		t.Fatalf("got info=%+v, want path %q", info, wantPath)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	reopened, err := Open(wantPath, pass)
	if err != nil {
		t.Fatalf("Open after case-only rename failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	snaps, err := reopened.ListBackupSnapshots()
	if err != nil || len(snaps) != 1 {
		t.Fatalf("expected 1 backup after case-only rename, got %+v err=%v", snaps, err)
	}
}

func TestVaultRenameValidationAndCollision(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "one.huey.db")
	p2 := filepath.Join(dir, "two.huey.db")

	v1, err := Create(p1, "pass-one-2026")
	if err != nil {
		t.Fatalf("Create v1 failed: %v", err)
	}
	defer func() { _ = v1.Close() }()

	v2, err := Create(p2, "pass-two-2026")
	if err != nil {
		t.Fatalf("Create v2 failed: %v", err)
	}
	_ = v2.Close()

	badNames := []string{
		"",
		"   ",
		".huey.db",
		"../evil",
		"sub/vault",
		`sub\vault`,
		"..",
		".",
		"foo..bar",
		"foo.",
		"bad:name",
		"bad*name",
		"bad?name",
		`bad"name`,
		"bad<name",
		"bad>name",
		"bad|name",
		"CON",
		"con",
		"CON.foo",
		"PRN",
		"AUX",
		"NUL",
		"nul.vault",
		"COM1",
		"lpt9",
		"bad\x00name",
		"bad\nname",
		"bad\tname",
		strings.Repeat("a", 101),
	}
	for _, bad := range badNames {
		if _, err := v1.Rename(bad); err == nil {
			t.Errorf("Rename(%q) succeeded, expected rejection", bad)
		} else if !errors.Is(err, ErrInvalidVaultName) {
			t.Errorf("Rename(%q) err = %v, want ErrInvalidVaultName", bad, err)
		}
	}

	// Collision with existing vault file must be rejected without clobbering either vault.
	if _, err := v1.Rename("two"); !errors.Is(err, ErrVaultAlreadyExists) {
		t.Fatalf("Rename to existing vault err = %v, want ErrVaultAlreadyExists", err)
	}
	if v1.Path() != p1 {
		t.Fatalf("v1.Path() mutated after rejected collision: %q", v1.Path())
	}

	// Collision with an orphan .salt file at target path must also be rejected.
	orphanSalt := saltFilePath(filepath.Join(dir, "orphan.huey.db"))
	if err := os.WriteFile(orphanSalt, []byte("deadbeef"), 0o600); err != nil {
		t.Fatalf("write orphan salt: %v", err)
	}
	if _, err := v1.Rename("orphan"); !errors.Is(err, ErrVaultAlreadyExists) {
		t.Fatalf("Rename to orphan salt err = %v, want ErrVaultAlreadyExists", err)
	}

	// Verify v1 is still healthy and usable.
	if info, err := v1.Info(); err != nil || info.Path != p1 {
		t.Fatalf("v1.Info() after rejected renames failed: info=%+v err=%v", info, err)
	}
}

func TestRenameBudgetAndValidation(t *testing.T) {
	dir := t.TempDir()
	vp := filepath.Join(dir, "ledger.huey.db")
	pass := "budget-rename-2026"

	v, err := Create(vp, pass)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	bud, err := v.CreateBudget("Old Ledger", "USD", true)
	if err != nil {
		_ = v.Close()
		t.Fatalf("CreateBudget failed: %v", err)
	}

	// Invalid inputs
	for _, bad := range []string{"", "   ", "bad\x00name", "bad\nname", strings.Repeat("x", 101)} {
		if _, err := v.RenameBudget(bud.ID, bad); !errors.Is(err, ErrInvalidBudgetName) {
			t.Errorf("RenameBudget(%q) err = %v, want ErrInvalidBudgetName", bad, err)
		}
	}
	if _, err := v.RenameBudget("nonexistent-id", "Valid Name"); err == nil {
		t.Fatalf("RenameBudget on nonexistent ID should fail")
	}

	updated, err := v.RenameBudget(bud.ID, "  Family Office 2026  ")
	if err != nil {
		_ = v.Close()
		t.Fatalf("RenameBudget failed: %v", err)
	}
	if updated.ID != bud.ID || updated.Name != "Family Office 2026" {
		t.Fatalf("updated budget = %+v, want ID=%q Name=%q", updated, bud.ID, "Family Office 2026")
	}
	if updated.AccountCount != bud.AccountCount {
		t.Fatalf("AccountCount = %d, want %d", updated.AccountCount, bud.AccountCount)
	}

	// Verify persistence across reopen.
	_ = v.Close()
	reopened, err := Open(vp, pass)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	list, err := reopened.ListBudgets()
	if err != nil || len(list) != 1 || list[0].Name != "Family Office 2026" {
		t.Fatalf("ListBudgets after reopen = %+v, err=%v", list, err)
	}
}

func TestVaultRenameConcurrentRaceSafety(t *testing.T) {
	dir := t.TempDir()
	vp := filepath.Join(dir, "race-start.huey.db")
	v, err := Create(vp, "race-pass-2026")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = v.Close() }()

	bud, err := v.CreateBudget("Race Ledger", "CHF", true)
	if err != nil {
		t.Fatalf("CreateBudget failed: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = v.Info()
					_, _ = v.ListBudgets()
					_, _ = v.ListBackupSnapshots()
				}
			}
		}()
	}

	if _, err := v.Rename("race-mid"); err != nil {
		close(stop)
		wg.Wait()
		t.Fatalf("Rename race-mid failed: %v", err)
	}
	if _, err := v.RenameBudget(bud.ID, "Race Ledger Renamed"); err != nil {
		close(stop)
		wg.Wait()
		t.Fatalf("RenameBudget failed: %v", err)
	}
	if _, err := v.Rename("race-final"); err != nil {
		close(stop)
		wg.Wait()
		t.Fatalf("Rename race-final failed: %v", err)
	}

	close(stop)
	wg.Wait()

	info, err := v.Info()
	if err != nil || info.Name != "race-final.huey.db" {
		t.Fatalf("final Info = %+v, err=%v", info, err)
	}
	list, err := v.ListBudgets()
	if err != nil || len(list) != 1 || list[0].Name != "Race Ledger Renamed" {
		t.Fatalf("final ListBudgets = %+v, err=%v", list, err)
	}
}
