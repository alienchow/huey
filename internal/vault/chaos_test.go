package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestChaosTruncatedAndBitFlippedVault(t *testing.T) {
	tmpDir := t.TempDir()
	origPath := filepath.Join(tmpDir, "orig.huey.db")
	v, err := Create(origPath, "chaos-password-42")
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.CreateBudget("Chaos Budget", "CHF", true)
	if err != nil {
		t.Fatal(err)
	}
	accs, err := v.ListAccounts(b.ID)
	if err != nil || len(accs) == 0 {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		if _, err := v.SaveTransaction(SaveTransactionRequest{
			BudgetID: b.ID, AccountID: accs[0].ID, Date: "2026-11-10",
			Amount: -10_000 * int64(i+1), PayeeName: fmt.Sprintf("Merchant %d", i),
			Memo: "chaos payload for multiple SQLite pages",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	origBytes, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}
	origSalt, err := os.ReadFile(saltFilePath(origPath))
	if err != nil {
		t.Fatal(err)
	}

	copyWithSalt := func(name string, data []byte, salt []byte) string {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if salt != nil {
			if err := os.WriteFile(saltFilePath(p), salt, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	// 1. Truncated to 100 bytes
	p1 := copyWithSalt("trunc-100.huey.db", origBytes[:100], origSalt)
	if _, err := Open(p1, "chaos-password-42"); err == nil {
		t.Fatal("expected Open to fail on 100-byte truncated vault")
	}

	// 2. Truncated to non-page-aligned size (4095 bytes)
	p2 := copyWithSalt("trunc-4095.huey.db", origBytes[:4095], origSalt)
	if _, err := Open(p2, "chaos-password-42"); err == nil {
		t.Fatal("expected Open to fail on 4095-byte misaligned vault")
	}

	// 3. Truncated by dropping the last 4096-byte page (still 4096-aligned!)
	if len(origBytes) >= 8192 {
		p3 := copyWithSalt("trunc-page.huey.db", origBytes[:len(origBytes)-4096], origSalt)
		if vBad, err := Open(p3, "chaos-password-42"); err == nil {
			_ = vBad.Close()
			t.Fatal("expected Open (PRAGMA quick_check) to reject page-truncated vault")
		}
	}

	// 4. Bit-flip in page 0 (SQLite header page)
	flippedHead := append([]byte(nil), origBytes...)
	flippedHead[17] ^= 0xFF
	p4 := copyWithSalt("flip-head.huey.db", flippedHead, origSalt)
	if vBad, err := Open(p4, "chaos-password-42"); err == nil {
		_ = vBad.Close()
		t.Fatal("expected Open to reject header-bit-flipped vault")
	}

	// 5. Bit-flip in an interior B-tree page
	if len(origBytes) >= 8192 {
		flippedBody := append([]byte(nil), origBytes...)
		flippedBody[4096+64] ^= 0x55
		p5 := copyWithSalt("flip-body.huey.db", flippedBody, origSalt)
		if vBad, err := Open(p5, "chaos-password-42"); err == nil {
			_ = vBad.Close()
			t.Fatal("expected Open (PRAGMA quick_check) to reject body-bit-flipped vault")
		}
	}

	// 6. Corrupt salt file
	p6 := copyWithSalt("bad-salt.huey.db", origBytes, []byte("not-valid-hex!!!"))
	if vBad, err := Open(p6, "chaos-password-42"); err == nil {
		_ = vBad.Close()
		t.Fatal("expected Open to reject vault with corrupt salt file")
	}
}

func TestChaosConcurrentReadWriteContention(t *testing.T) {
	tmpDir := t.TempDir()
	v, err := Create(filepath.Join(tmpDir, "concurrent.huey.db"), "race-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	b, err := v.CreateBudget("Contention", "SGD", true)
	if err != nil {
		t.Fatal(err)
	}
	accs, err := v.ListAccounts(b.ID)
	if err != nil || len(accs) == 0 {
		t.Fatal(err)
	}
	groups, err := v.ListCategoryGroups(b.ID)
	if err != nil || len(groups) == 0 || len(groups[0].Categories) == 0 {
		t.Fatal(err)
	}
	catID := groups[0].Categories[0].ID

	const writers = 4
	const txPerWriter = 15
	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	// Writers concurrently inserting transactions and updating budgets
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < txPerWriter; i++ {
				if _, err := v.SaveTransaction(SaveTransactionRequest{
					BudgetID:   b.ID,
					AccountID:  accs[0].ID,
					Date:       "2026-11-15",
					Amount:     -1_000,
					PayeeName:  fmt.Sprintf("W%d-P%d", worker, i),
					CategoryID: catID,
					Cleared:    "Cleared",
				}); err != nil {
					errCh <- fmt.Errorf("writer %d tx %d: %w", worker, i, err)
					return
				}
				if err := v.SetCategoryBudget(b.ID, "2026-11", catID, int64((worker*100+i)*1000)); err != nil {
					errCh <- fmt.Errorf("writer %d setBudget %d: %w", worker, i, err)
					return
				}
			}
		}(w)
	}

	// Readers concurrently querying budgets, accounts, transactions, reports
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(reader int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := v.GetBudgetMonth(b.ID, "2026-11"); err != nil {
					errCh <- fmt.Errorf("reader %d GetBudgetMonth: %w", reader, err)
					return
				}
				if _, err := v.ListTransactions(b.ID, "", "", "", 50, 0); err != nil {
					errCh <- fmt.Errorf("reader %d ListTransactions: %w", reader, err)
					return
				}
				if _, err := v.ListAccounts(b.ID); err != nil {
					errCh <- fmt.Errorf("reader %d ListAccounts: %w", reader, err)
					return
				}
				if _, err := v.GetReport(b.ID, "2026-11", "2026-11"); err != nil {
					errCh <- fmt.Errorf("reader %d GetReport: %w", reader, err)
					return
				}
			}
		}(r)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Verify exact final state
	res, err := v.ListTransactions(b.ID, accs[0].ID, "", "", 500, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantCount := writers * txPerWriter
	if res.TotalCount != wantCount {
		t.Fatalf("final tx count = %d, want %d", res.TotalCount, wantCount)
	}
	finalAccs, err := v.ListAccounts(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantBal := int64(-wantCount * 1_000)
	if finalAccs[0].Balance != wantBal {
		t.Fatalf("final balance = %d, want %d", finalAccs[0].Balance, wantBal)
	}
}

func TestChaosAbruptCloseReopenAndFailedRekeyRecovery(t *testing.T) {
	tmpDir := t.TempDir()
	vaultDir := filepath.Join(tmpDir, "vaultdir")
	vaultPath := filepath.Join(vaultDir, "resilient.huey.db")

	v, err := Create(vaultPath, "initial-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.CreateBudget("Resilient", "USD", true)
	if err != nil {
		t.Fatal(err)
	}
	accs, _ := v.ListAccounts(b.ID)

	// Repeated write -> close -> reopen cycles
	for i := 0; i < 5; i++ {
		if _, err := v.SaveTransaction(SaveTransactionRequest{
			BudgetID: b.ID, AccountID: accs[0].ID, Date: "2026-11-01",
			Amount: 100_000, PayeeName: fmt.Sprintf("Cycle-%d", i), CategoryID: CatImmediateIncome,
		}); err != nil {
			t.Fatalf("cycle %d save: %v", i, err)
		}
		if err := v.Close(); err != nil {
			t.Fatalf("cycle %d close: %v", i, err)
		}
		v, err = Open(vaultPath, "initial-pass-1")
		if err != nil {
			t.Fatalf("cycle %d reopen: %v", i, err)
		}
	}
	defer func() { _ = v.Close() }()

	// 1. Failed rekey due to wrong current password must leave vault usable and intact.
	if err := v.ChangePassword("wrong-current", "new-pass-2"); !errors.Is(err, ErrInvalidPasswordOrVault) {
		t.Fatalf("wrong current password rekey: want ErrInvalidPasswordOrVault, got %v", err)
	}
	budgets, err := v.ListBudgets()
	if err != nil || len(budgets) != 1 || budgets[0].TransactionCount != 5 {
		t.Fatalf("vault damaged after wrong-password rekey: budgets=%+v err=%v", budgets, err)
	}

	// 2. Failed rekey due to unwritable directory must leave original vault open, intact, and clean.
	if os.Geteuid() != 0 {
		if err := os.Chmod(vaultDir, 0o500); err != nil {
			t.Fatal(err)
		}
		rekeyErr := v.ChangePassword("initial-pass-1", "new-pass-2")
		_ = os.Chmod(vaultDir, 0o700)
		if rekeyErr == nil {
			t.Fatal("expected ChangePassword to fail in read-only directory")
		}
		// Original open handle must still work (no zombie closed DB)!
		txs, err := v.ListTransactions(b.ID, "", "", "", 50, 0)
		if err != nil || txs.TotalCount != 5 {
			t.Fatalf("original vault unusable after failed rekey: count=%d err=%v", txs.TotalCount, err)
		}
	}

	// 3. Reopening with original password still works and all 5 transactions exist.
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v2, err := Open(vaultPath, "initial-pass-1")
	if err != nil {
		t.Fatalf("original password failed after failed rekey: %v", err)
	}
	defer v2.Close()
	txs, err := v2.ListTransactions(b.ID, "", "", "", 50, 0)
	if err != nil || txs.TotalCount != 5 {
		t.Fatalf("reopened vault after failed rekey: count=%d err=%v", txs.TotalCount, err)
	}
}
