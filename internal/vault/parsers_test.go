package vault

import (
	"encoding/base64"
	"path/filepath"
	"testing"
)

func TestM11StarlarkParsersSchemaV8PreviewExecuteDuplicatesAndRekey(t *testing.T) {
	tmpDir := t.TempDir()
	vp := filepath.Join(tmpDir, "m11-parsers.huey.db")
	v, err := Create(vp, "m11-pass-2026")
	if err != nil {
		t.Fatal(err)
	}

	b, err := v.CreateBudget("Unified SGD", "SGD", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetFXRate("USD", 1.32); err != nil {
		t.Fatal(err)
	}
	usdAcc, err := v.CreateAccount(b.ID, "Chase USD", "Checking", "USD", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Everyday")
	if err != nil {
		t.Fatal(err)
	}
	catFood, err := v.CreateCategory(b.ID, mc.ID, "Dining")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate Schema v7 vault -> reopen to verify atomic v7->v8 migration.
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS import_parsers`,
		`UPDATE _huey_meta SET value = '7' WHERE key = 'schema_version'`,
	} {
		if _, err := v.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v, err = Open(vp, "m11-pass-2026")
	if err != nil {
		t.Fatalf("reopen v7->v8: %v", err)
	}

	var ver string
	if err := v.DB().QueryRow(`SELECT value FROM _huey_meta WHERE key = 'schema_version'`).Scan(&ver); err != nil || ver != SchemaVersion {
		t.Fatalf("schema_version = %q (err=%v), want %q", ver, err, SchemaVersion)
	}

	// Reject invalid Starlark syntax on SaveImportParser.
	if _, err := v.SaveImportParser(b.ID, "", "Broken", "", usdAcc.ID, "csv", "def parse(:\n"); err == nil {
		t.Fatal("expected SaveImportParser to reject invalid syntax")
	}

	script := `
def parse(content, meta):
    out = []
    for r in csv_parse_dicts(content):
        out.append({
            "date": parse_date(r["Date"]),
            "payee": r["Payee"],
            "memo": r["Memo"],
            "amount": parse_amount(r["Amount"]),
            "category": r["Category"],
            "cleared": "Cleared",
            "external_id": r["ExtID"],
        })
    return out
`
	saved, err := v.SaveImportParser(b.ID, "", "Chase CSV", "Chase checking export", usdAcc.ID, "csv", script)
	if err != nil {
		t.Fatalf("SaveImportParser: %v", err)
	}
	list, err := v.ListImportParsers(b.ID)
	if err != nil || len(list) != 1 || list[0].ID != saved.ID {
		t.Fatalf("ListImportParsers: len=%d err=%v", len(list), err)
	}

	csvData := "Date,Payee,Memo,Amount,Category,ExtID\n2026-12-01,Chipotle,Lunch,-15.50,Dining,CH001\n2026-12-02,Blue Bottle,Coffee,-6.25,Dining,\n"
	b64 := base64.StdEncoding.EncodeToString([]byte(csvData))

	// 1. PreviewImportParser dry-run must write 0 rows and resolve category + amounts cleanly.
	prev, err := v.PreviewImportParser(b.ID, saved.ID, "", "", "chase.csv", b64)
	if err != nil {
		t.Fatalf("PreviewImportParser: %v", err)
	}
	if len(prev.Transactions) != 2 || prev.DuplicateCount != 0 || prev.ValidCount != 2 {
		t.Fatalf("unexpected preview: %+v", prev)
	}
	if prev.Transactions[0].CategoryID != catFood.ID || prev.Transactions[0].Amount != -15_500 || prev.Transactions[0].AmountMinor != -1550 {
		t.Fatalf("unexpected preview row[0]: %+v", prev.Transactions[0])
	}
	txBefore, err := v.ListTransactions(b.ID, usdAcc.ID, "", "", 10, 0)
	if err != nil || txBefore.TotalCount != 0 {
		t.Fatalf("PreviewImportParser must not write to DB: count=%d err=%v", txBefore.TotalCount, err)
	}

	// 2. PreviewImportParser with unsaved scriptOverride works without mutating saved parser.
	ovPrev, err := v.PreviewImportParser(b.ID, "", `def parse(c, m): return [{"date":"2026-12-03","amount":-9.99,"payee":"Override"}]`, usdAcc.ID, "test.txt", base64.StdEncoding.EncodeToString([]byte("x")))
	if err != nil || len(ovPrev.Transactions) != 1 || ovPrev.Transactions[0].Payee != "Override" {
		t.Fatalf("scriptOverride preview failed: prev=%+v err=%v", ovPrev, err)
	}

	// 3. ExecuteImportParser commits both USD transactions with frozen FX (1.32 -> -15.50 USD = -20.46 SGD = -2046 base minor).
	exec1, err := v.ExecuteImportParser(b.ID, saved.ID, "", "chase.csv", b64, true)
	if err != nil {
		t.Fatalf("ExecuteImportParser(1st): %v", err)
	}
	if exec1.ImportedCount != 2 || exec1.SkippedCount != 0 {
		t.Fatalf("exec1 = (imported=%d, skipped=%d), want (2, 0)", exec1.ImportedCount, exec1.SkippedCount)
	}
	if exec1.Transactions[0].BaseAmountMinor != -2046 {
		t.Fatalf("frozen BaseAmountMinor = %d, want -2046", exec1.Transactions[0].BaseAmountMinor)
	}

	// 4. Re-preview detects BOTH duplicates (row 0 via external_id CH001, row 1 via fallback fingerprint)!
	prev2, err := v.PreviewImportParser(b.ID, saved.ID, "", "", "chase.csv", b64)
	if err != nil || prev2.DuplicateCount != 2 {
		t.Fatalf("re-preview duplicateCount = %d (err=%v), want 2", prev2.DuplicateCount, err)
	}
	// Re-execute with skipDuplicates=true skips both cleanly.
	exec2, err := v.ExecuteImportParser(b.ID, saved.ID, "", "chase.csv", b64, true)
	if err != nil || exec2.ImportedCount != 0 || exec2.SkippedCount != 2 {
		t.Fatalf("re-execute skipDuplicates = (imp=%d, skip=%d, err=%v), want (0, 2)", exec2.ImportedCount, exec2.SkippedCount, err)
	}

	// 5. ChangePassword rekey must preserve import_parsers and transactions.external_id!
	if err := v.ChangePassword("m11-pass-2026", "m11-rekey-9999"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v2, err := Open(vp, "m11-rekey-9999")
	if err != nil {
		t.Fatalf("Open after rekey: %v", err)
	}
	defer v2.Close()

	listAfter, err := v2.ListImportParsers(b.ID)
	if err != nil || len(listAfter) != 1 || listAfter[0].Name != "Chase CSV" {
		t.Fatalf("import_parsers lost after rekey: %+v err=%v", listAfter, err)
	}
	prevAfterRekey, err := v2.PreviewImportParser(b.ID, saved.ID, "", "", "chase.csv", b64)
	if err != nil || prevAfterRekey.DuplicateCount != 2 {
		t.Fatalf("external_id dup check failed after rekey: dups=%d err=%v", prevAfterRekey.DuplicateCount, err)
	}
	if err := v2.DeleteImportParser(b.ID, saved.ID); err != nil {
		t.Fatalf("DeleteImportParser: %v", err)
	}
}
