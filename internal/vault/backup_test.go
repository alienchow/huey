package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestBackupSnapshotCreateListDelete(t *testing.T) {
	dir := t.TempDir()
	vPath := filepath.Join(dir, "personal.huey.db")
	pass := "secret-pass-1234"
	v, err := Create(vPath, pass)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	list0, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots empty: %v", err)
	}
	if len(list0) != 0 {
		t.Fatalf("expected 0 snapshots initially, got %d", len(list0))
	}

	s1, err := v.CreateBackupSnapshot("Before Q4 Cleanup", false)
	if err != nil {
		t.Fatalf("CreateBackupSnapshot s1: %v", err)
	}
	if s1.Auto || s1.Label != "Before Q4 Cleanup" || s1.SizeBytes < 4096 || s1.ID == "" {
		t.Fatalf("unexpected s1: %+v", s1)
	}

	bdir, err := v.BackupDir()
	if err != nil {
		t.Fatalf("BackupDir: %v", err)
	}
	dbFile, saltFile, metaFile, err := snapshotPaths(bdir, s1.ID)
	if err != nil {
		t.Fatalf("snapshotPaths: %v", err)
	}
	for _, f := range []string{dbFile, saltFile, metaFile} {
		st, err := os.Stat(f)
		if err != nil {
			t.Fatalf("expected snapshot artifact %s: %v", f, err)
		}
		if st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("expected 0600 perms on %s, got %o", f, st.Mode().Perm())
		}
	}
	metaRaw, err := os.ReadFile(metaFile)
	if err != nil {
		t.Fatalf("read meta: %v", err)
	}
	if strings.Contains(string(metaRaw), pass) {
		t.Fatalf("passphrase leaked into snapshot metadata")
	}

	s2, err := v.CreateBackupSnapshot("Second Check", false)
	if err != nil {
		t.Fatalf("CreateBackupSnapshot s2: %v", err)
	}
	if s2.ID == s1.ID {
		t.Fatalf("expected distinct snapshot IDs, got duplicate %q", s2.ID)
	}

	list, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots: %v", err)
	}
	if len(list) != 2 || list[0].ID != s2.ID || list[1].ID != s1.ID {
		t.Fatalf("expected newest-first [%s, %s], got %+v", s2.ID, s1.ID, list)
	}

	if err := v.DeleteBackupSnapshot(s1.ID); err != nil {
		t.Fatalf("DeleteBackupSnapshot: %v", err)
	}
	for _, f := range []string{dbFile, saltFile, metaFile} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted", f)
		}
	}
	if err := v.DeleteBackupSnapshot(s1.ID); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("expected ErrSnapshotNotFound on second delete, got %v", err)
	}
}

func TestBackupSnapshotAutoBeforeSetBaseCurrencyAndRestore(t *testing.T) {
	dir := t.TempDir()
	vPath := filepath.Join(dir, "fx-restore.huey.db")
	v, err := Create(vPath, "restore-pass-99")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Unified", "SGD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Checking", "checking", "SGD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  bud.ID,
		AccountID: acc.ID,
		Date:      "2026-01-15",
		PayeeName: "Salary",
		Amount:    500000,
		Cleared:   "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction: %v", err)
	}

	// Switching base currency must automatically create a pre-base-currency-USD snapshot.
	updatedBud, err := v.SetBaseCurrency("USD")
	if err != nil {
		t.Fatalf("SetBaseCurrency(USD): %v", err)
	}
	if updatedBud.CurrencyCode != "USD" {
		t.Fatalf("expected USD base currency, got %s", updatedBud.CurrencyCode)
	}

	// Add a post-switch mutation that should vanish after restoring the pre-switch snapshot.
	if _, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  bud.ID,
		AccountID: acc.ID,
		Date:      "2026-01-16",
		PayeeName: "PostSwitchCoffee",
		Amount:    -500,
		Cleared:   "Cleared",
	}); err != nil {
		t.Fatalf("SaveTransaction post-switch: %v", err)
	}

	snaps, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots: %v", err)
	}
	var preSwitch *BackupSnapshot
	for i := range snaps {
		if snaps[i].Auto && strings.Contains(snaps[i].Label, "pre-base-currency-USD") {
			preSwitch = &snaps[i]
			break
		}
	}
	if preSwitch == nil {
		t.Fatalf("expected auto pre-base-currency-USD snapshot, got %+v", snaps)
	}

	// Restore to pre-switch state.
	if err := v.RestoreBackupSnapshot(preSwitch.ID); err != nil {
		t.Fatalf("RestoreBackupSnapshot: %v", err)
	}

	budgets, err := v.ListBudgets()
	if err != nil || len(budgets) != 1 {
		t.Fatalf("ListBudgets after restore: %v %+v", err, budgets)
	}
	if budgets[0].CurrencyCode != "SGD" {
		t.Fatalf("expected restored base currency SGD, got %s", budgets[0].CurrencyCode)
	}
	txs, err := v.ListTransactions(bud.ID, acc.ID, "", "", 50, 0)
	if err != nil {
		t.Fatalf("ListTransactions after restore: %v", err)
	}
	if len(txs.Transactions) != 1 || txs.Transactions[0].PayeeName != "Salary" {
		t.Fatalf("expected only original Salary tx after restore, got %+v", txs.Transactions)
	}

	// Verify a pre-restore safety snapshot was created and can restore us forward to USD.
	snapsAfter, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots after restore: %v", err)
	}
	var preRestore *BackupSnapshot
	for i := range snapsAfter {
		if snapsAfter[i].Auto && snapsAfter[i].Label == "pre-restore" {
			preRestore = &snapsAfter[i]
			break
		}
	}
	if preRestore == nil {
		t.Fatalf("expected pre-restore auto snapshot, got %+v", snapsAfter)
	}

	if err := v.RestoreBackupSnapshot(preRestore.ID); err != nil {
		t.Fatalf("RestoreBackupSnapshot(pre-restore): %v", err)
	}
	budgets2, err := v.ListBudgets()
	if err != nil || len(budgets2) != 1 || budgets2[0].CurrencyCode != "USD" {
		t.Fatalf("expected USD after restoring pre-restore, got %v %+v", err, budgets2)
	}
	txs2, err := v.ListTransactions(bud.ID, acc.ID, "", "", 50, 0)
	if err != nil || len(txs2.Transactions) != 2 {
		t.Fatalf("expected 2 txs after restoring pre-restore, got %v len=%d", err, len(txs2.Transactions))
	}
}

func TestBackupSnapshotAutoRetentionCap(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "cap.huey.db"), "cap-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	m1, err := v.CreateBackupSnapshot("Manual Keep 1", false)
	if err != nil {
		t.Fatalf("Create manual 1: %v", err)
	}
	m2, err := v.CreateBackupSnapshot("Manual Keep 2", false)
	if err != nil {
		t.Fatalf("Create manual 2: %v", err)
	}
	for i := 0; i < MaxAutoSnapshots+5; i++ {
		if _, err := v.CreateBackupSnapshot("auto-op", true); err != nil {
			t.Fatalf("Create auto %d: %v", i, err)
		}
	}

	snaps, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots: %v", err)
	}
	autoCount := 0
	foundM1, foundM2 := false, false
	for _, s := range snaps {
		if s.Auto {
			autoCount++
		}
		if s.ID == m1.ID {
			foundM1 = true
		}
		if s.ID == m2.ID {
			foundM2 = true
		}
	}
	if autoCount != MaxAutoSnapshots {
		t.Fatalf("expected %d auto snapshots after pruning, got %d", MaxAutoSnapshots, autoCount)
	}
	if !foundM1 || !foundM2 {
		t.Fatalf("manual snapshots must never be auto-pruned: foundM1=%v foundM2=%v", foundM1, foundM2)
	}
}

func TestBackupSnapshotPreOpHooksAndRekeyRollback(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "hooks.huey.db"), "old-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	acc, err := v.CreateAccount(bud.ID, "Cash", "cash", "USD", true, 0)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}
	tx1, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  bud.ID,
		AccountID: acc.ID,
		Date:      "2026-02-01",
		PayeeName: "Cafe A",
		Amount:    -1000,
		Cleared:   "Cleared",
	})
	if err != nil {
		t.Fatalf("tx1: %v", err)
	}
	tx2, err := v.SaveTransaction(SaveTransactionRequest{
		BudgetID:  bud.ID,
		AccountID: acc.ID,
		Date:      "2026-02-02",
		PayeeName: "Cafe B",
		Amount:    -2000,
		Cleared:   "Cleared",
	})
	if err != nil {
		t.Fatalf("tx2: %v", err)
	}

	// MergePayeesIntoName -> pre-payee-merge
	if _, err := v.MergePayeesIntoName(bud.ID, []string{tx1.PayeeID, tx2.PayeeID}, "Cafe Unified"); err != nil {
		t.Fatalf("MergePayeesIntoName: %v", err)
	}
	// BulkDeleteTransactions -> pre-bulk-delete
	if _, err := v.BulkDeleteTransactions(bud.ID, []string{tx1.ID}); err != nil {
		t.Fatalf("BulkDeleteTransactions: %v", err)
	}
	// ChangePassword -> pre-rekey
	if err := v.ChangePassword("old-pass-1234", "new-pass-5678"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}

	snaps, err := v.ListBackupSnapshots()
	if err != nil {
		t.Fatalf("ListBackupSnapshots: %v", err)
	}
	labels := make(map[string]string)
	for _, s := range snaps {
		labels[s.Label] = s.ID
	}
	for _, want := range []string{"pre-payee-merge", "pre-bulk-delete", "pre-rekey"} {
		if labels[want] == "" {
			t.Fatalf("expected auto snapshot %q in %+v", want, snaps)
		}
	}

	// Restoring a snapshot encrypted under the old password must fail safely while keeping the live vault open & healthy.
	if err := v.RestoreBackupSnapshot(labels["pre-rekey"]); err == nil {
		t.Fatalf("expected error restoring pre-rekey snapshot with new session passphrase")
	}
	if budgets, err := v.ListBudgets(); err != nil || len(budgets) != 1 {
		t.Fatalf("live vault must remain usable after failed restore: %v %+v", err, budgets)
	}
}

func TestBackupSnapshotPathTraversalRejected(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "sec.huey.db"), "sec-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	badIDs := []string{
		"",
		"..",
		"../secret",
		"foo/bar",
		`foo\bar`,
		".hidden",
		"-leading-dash",
		"abc..def",
		"bad space",
		strings.Repeat("a", 200),
	}
	for _, id := range badIDs {
		if err := v.RestoreBackupSnapshot(id); !errors.Is(err, ErrInvalidSnapshotID) {
			t.Fatalf("RestoreBackupSnapshot(%q) = %v, want ErrInvalidSnapshotID", id, err)
		}
		if err := v.DeleteBackupSnapshot(id); !errors.Is(err, ErrInvalidSnapshotID) {
			t.Fatalf("DeleteBackupSnapshot(%q) = %v, want ErrInvalidSnapshotID", id, err)
		}
	}
}

func TestBackupSnapshotConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "race.huey.db"), "race-pass-1234")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer v.Close()

	if _, err := v.CreateBudget("Race", "USD", false); err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				if _, err := v.CreateBackupSnapshot("concurrent", true); err != nil {
					t.Errorf("CreateBackupSnapshot: %v", err)
				}
				if _, err := v.ListBackupSnapshots(); err != nil {
					t.Errorf("ListBackupSnapshots: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestBackupSnapshotCrossProcessReloadIfReplaced(t *testing.T) {
	dir := t.TempDir()
	vPath := filepath.Join(dir, "crossproc.huey.db")
	pass := "cross-proc-pass-123"

	vApp, err := Create(vPath, pass)
	if err != nil {
		t.Fatalf("Create vApp: %v", err)
	}
	defer vApp.Close()

	bud, err := vApp.CreateBudget("Unified", "SGD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	snap, err := vApp.CreateBackupSnapshot("SGD baseline", false)
	if err != nil {
		t.Fatalf("CreateBackupSnapshot: %v", err)
	}

	// Simulate a second process (huey-cli) opening the same vault, mutating it, and restoring the snapshot.
	vCLI, err := Open(vPath, pass)
	if err != nil {
		t.Fatalf("Open vCLI: %v", err)
	}
	defer vCLI.Close()

	if _, err := vCLI.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("vCLI SetBaseCurrency(USD): %v", err)
	}
	if err := vCLI.RestoreBackupSnapshot(snap.ID); err != nil {
		t.Fatalf("vCLI RestoreBackupSnapshot: %v", err)
	}

	// vApp must detect the replaced inode and transparently reload onto the new file.
	replaced, err := vApp.ReloadIfReplaced()
	if err != nil {
		t.Fatalf("vApp ReloadIfReplaced: %v", err)
	}
	if !replaced {
		t.Fatalf("expected ReloadIfReplaced() == true after cross-process restore")
	}

	// Second call is a no-op fast path.
	replaced2, err := vApp.ReloadIfReplaced()
	if err != nil || replaced2 {
		t.Fatalf("expected second ReloadIfReplaced() == (false, nil), got (%v, %v)", replaced2, err)
	}

	budgets, err := vApp.ListBudgets()
	if err != nil || len(budgets) != 1 || budgets[0].CurrencyCode != "SGD" {
		t.Fatalf("expected vApp to see restored SGD base currency, got %v %+v", err, budgets)
	}

	// Subsequent write from vApp must land on the live on-disk file, NOT an unlinked ghost inode.
	if _, err := vApp.CreateAccount(bud.ID, "PostReloadAcc", "checking", "SGD", true, 0); err != nil {
		t.Fatalf("vApp CreateAccount after reload: %v", err)
	}

	vVerify, err := Open(vPath, pass)
	if err != nil {
		t.Fatalf("Open vVerify: %v", err)
	}
	defer vVerify.Close()
	accs, err := vVerify.ListAccounts(bud.ID)
	if err != nil {
		t.Fatalf("vVerify ListAccounts: %v", err)
	}
	found := false
	for _, a := range accs {
		if a.Name == "PostReloadAcc" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("PostReloadAcc was lost (wrote to ghost inode?): %+v", accs)
	}
}

func TestBackupSnapshotLegacySaltlessVault(t *testing.T) {
	dir := t.TempDir()
	vPath := filepath.Join(dir, "legacy-saltless.huey.db")
	pass := "legacy-pass-1234"

	// Create a genuine legacy saltless vault (encrypted with kdfSaltDomain, no .salt sidecar).
	legacyKey := DeriveKey(pass, nil)
	db, err := openEncryptedDB(vPath, legacyKey)
	if err != nil {
		t.Fatalf("openEncryptedDB legacy: %v", err)
	}
	tmpV := &Vault{db: db, path: vPath, key: legacyKey, salt: []byte(kdfSaltDomain)}
	if err := tmpV.initSchema(); err != nil {
		_ = db.Close()
		t.Fatalf("initSchema legacy: %v", err)
	}
	_ = db.Close()
	zeroBytes(legacyKey)

	if _, err := os.Stat(saltFilePath(vPath)); !os.IsNotExist(err) {
		t.Fatalf("expected no .salt sidecar for legacy vault")
	}

	v, err := Open(vPath, pass)
	if err != nil {
		t.Fatalf("Open legacy saltless vault: %v", err)
	}
	defer v.Close()

	if _, err := v.CreateBudget("Legacy", "SGD", false); err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	snap, err := v.CreateBackupSnapshot("Legacy SGD", false)
	if err != nil {
		t.Fatalf("CreateBackupSnapshot on saltless vault: %v", err)
	}
	if _, err := v.SetBaseCurrency("USD"); err != nil {
		t.Fatalf("SetBaseCurrency(USD): %v", err)
	}
	if err := v.RestoreBackupSnapshot(snap.ID); err != nil {
		t.Fatalf("RestoreBackupSnapshot on saltless vault: %v", err)
	}
	budgets, err := v.ListBudgets()
	if err != nil || len(budgets) != 1 || budgets[0].CurrencyCode != "SGD" {
		t.Fatalf("expected restored SGD on saltless vault, got %v %+v", err, budgets)
	}
	if _, err := os.Stat(saltFilePath(vPath)); !os.IsNotExist(err) {
		t.Fatalf("expected restored saltless vault to remain saltless")
	}
}
