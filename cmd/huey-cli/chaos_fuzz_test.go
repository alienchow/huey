package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"huey/internal/vault"
)

// FuzzCLIFlagAndArgParsing verifies that arbitrary CLI command/flag/argument combinations never
// panic and always serialize to valid JSON envelopes. Opens the encrypted vault once before the
// fuzz loop (avoiding per-iteration 64 MiB Argon2id KDF overhead) so real subcommand flag parsers
// are fuzzed at thousands of execs/sec.
func FuzzCLIFlagAndArgParsing(f *testing.F) {
	f.Add("tx", "list", "--search", `payee:"'; DROP TABLE transactions;--"`, "")
	f.Add("payee", "ls", "--similar", "--threshold", "NaN")
	f.Add("hook", "test", "--script", "def handle(tx): while True: pass", "--amount=Inf")
	f.Add("budget", "set-autofill", "--category", "Groceries", "--mode=invalid")
	f.Add("report", "--period", "2026-12..2026-01", "", "")
	f.Add("unknown-cmd", "--bad-flag", "\x00", "", "")

	tmpDir := f.TempDir()
	appDir := filepath.Join(tmpDir, "appdata")
	_ = os.MkdirAll(appDir, 0o700)
	vp := filepath.Join(appDir, "fuzz-cli.huey.db")
	v, err := vault.Create(vp, "fuzz-cli-pass")
	if err != nil {
		f.Fatalf("vault.Create: %v", err)
	}
	bud, err := v.CreateBudget("FuzzCLI", "USD", false)
	if err != nil {
		f.Fatalf("CreateBudget: %v", err)
	}
	f.Cleanup(func() { _ = v.Close() })

	f.Fuzz(func(t *testing.T, cmd, sub, a1, a2, a3 string) {
		var subArgs []string
		for _, tok := range []string{sub, a1, a2, a3} {
			if tok != "" {
				if len(tok) > 256 {
					tok = tok[:256]
				}
				subArgs = append(subArgs, tok)
			}
		}
		if len(cmd) > 64 {
			cmd = cmd[:64]
		}
		// Keep fuzzing read-only/validation paths fast and avoid mutating vault state irreversibly.
		if strings.EqualFold(cmd, "vault") || strings.EqualFold(cmd, "import") {
			return
		}

		data, callErr := dispatchWithVault(v, bud, strings.ToLower(cmd), subArgs, strings.NewReader(""))
		var out bytes.Buffer
		if callErr != nil {
			writeEnvelope(&out, false, cliEnvelope{OK: false, Error: callErr.Error()})
		} else {
			writeEnvelope(&out, false, cliEnvelope{OK: true, Data: data})
		}
		var env cliEnvelope
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &env); err != nil {
			t.Fatalf("invalid JSON envelope for %q %v: %v\nraw=%q", cmd, subArgs, err, out.String())
		}
		if callErr != nil && (env.OK || env.Error == "") {
			t.Fatalf("error envelope must have ok=false and non-empty error, got %+v", env)
		}
	})
}

// TestCLIChaosMalformedAndConcurrent exercises malformed inputs (bad JSON, NaN/Inf, SQLi/XSS,
// wrong passphrase) and concurrent CLI invocations against the same encrypted vault under -race.
func TestCLIChaosMalformedAndConcurrent(t *testing.T) {
	tmpDir := t.TempDir()
	appDir := filepath.Join(tmpDir, "appdata")
	if err := os.MkdirAll(appDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUEY_DATA_DIR", appDir)
	t.Setenv("HUEY_PASSPHRASE", "chaos-pass-2026")
	t.Setenv(vault.EnvDisableLiveFX, "1")

	vp := filepath.Join(appDir, "chaos.huey.db")
	v, err := vault.Create(vp, "chaos-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	bud, _ := v.CreateBudget("Chaos", "SGD", false)
	acc, _ := v.CreateAccount(bud.ID, "Checking", "Checking", "SGD", true, 0)
	_ = v.Close()

	expectFailJSON := func(args []string, stdin string) {
		t.Helper()
		code, env, raw := runCLI(t, args, stdin)
		if code == exitOK || env.OK || env.Error == "" {
			t.Fatalf("expected failure for %v, got code=%d env=%+v raw=%q", args, code, env, raw)
		}
	}

	// 1. Malformed JSON, invalid dates/amounts/NaN/Inf, invalid thresholds, reserved Transfer rename
	expectFailJSON([]string{"tx", "import-json", "-"}, "{not valid json")
	expectFailJSON([]string{"tx", "add", "--account", acc.Name, "--date", "2026-99-99", "--amount", "-10"}, "")
	expectFailJSON([]string{"tx", "add", "--account", acc.Name, "--amount", "NaN"}, "")
	expectFailJSON([]string{"hook", "test", "--script", "def handle(tx): return None", "--amount", "NaN"}, "")
	expectFailJSON([]string{"hook", "test", "--script", "def handle(tx): return None", "--amount", "Inf"}, "")
	expectFailJSON([]string{"payee", "ls", "--duplicates", "--similar"}, "")
	expectFailJSON([]string{"payee", "ls", "--similar", "--threshold", "2.5"}, "")
	expectFailJSON([]string{"report", "--period", "2026-12..2026-01"}, "")

	// 2. Wrong passphrase must fail cleanly without corrupting vault
	t.Setenv("HUEY_WRONG_PASS", "definitely-wrong")
	expectFailJSON([]string{"--passphrase-env", "HUEY_WRONG_PASS", "status"}, "")

	// 3. SQLi & XSS payloads stored/queried safely as literal data
	sqliPayee := `Robert'); DROP TABLE transactions;-- <script>alert(1)</script>`
	code, env, raw := runCLI(t, []string{"tx", "add", "--account", acc.Name, "--date", "2026-04-01", "--amount", "-12.34", "--payee", sqliPayee}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("tx add SQLi payload failed: code=%d raw=%s", code, raw)
	}
	code, env, raw = runCLI(t, []string{"tx", "list", "--search", `payee:"DROP TABLE"`}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("tx list SQLi search failed: code=%d raw=%s", code, raw)
	}

	// 4. Concurrent CLI chaos: 8 goroutines reading and writing the same encrypted vault simultaneously
	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	errCh := make(chan string, workers)
	for w := 0; w < workers; w++ {
		workerID := w
		go func() {
			defer wg.Done()
			var c int
			var e cliEnvelope
			var r string
			switch workerID % 4 {
			case 0:
				c, e, r = runCLI(t, []string{"--vault", vp, "tx", "add", "--account", acc.Name, "--date", "2026-04-05", "--amount", "-5.00", "--payee", fmt.Sprintf("Worker-%d", workerID)}, "")
			case 1:
				c, e, r = runCLI(t, []string{"--vault", vp, "payee", "ls", "--similar"}, "")
			case 2:
				c, e, r = runCLI(t, []string{"--vault", vp, "tx", "list", "--search", "from:2026-01 to:2026-12"}, "")
			case 3:
				c, e, r = runCLI(t, []string{"--vault", vp, "report", "--period", "2026-01..2026-12"}, "")
			}
			// Under concurrent cross-connection writes, SQLite busy errors are acceptable if returned cleanly as JSON,
			// but panics or non-JSON corruption are strictly forbidden.
			if c != exitOK && (e.OK || e.Error == "") {
				errCh <- fmt.Sprintf("worker %d bad error envelope: code=%d raw=%q", workerID, c, r)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}

	// 5. Post-chaos vault integrity check: status OK AND literal SQLi payee row survived verbatim
	code, env, raw = runCLI(t, []string{"--vault", vp, "status"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("post-chaos vault status failed: code=%d raw=%s", code, raw)
	}
	code, env, raw = runCLI(t, []string{"--vault", vp, "tx", "list", "--limit", "100"}, "")
	if code != exitOK || !env.OK {
		t.Fatalf("post-chaos tx list failed: code=%d raw=%s", code, raw)
	}
	b, _ := json.Marshal(env.Data)
	var listRes struct {
		Transactions []vault.Transaction `json:"transactions"`
	}
	if err := json.Unmarshal(b, &listRes); err != nil {
		t.Fatalf("unmarshal post-chaos tx list: %v", err)
	}
	foundSQLi := false
	for _, tx := range listRes.Transactions {
		if tx.PayeeName == sqliPayee {
			foundSQLi = true
			break
		}
	}
	if !foundSQLi {
		t.Fatalf("literal SQLi payee row %q missing after concurrent chaos (got %d rows)", sqliPayee, len(listRes.Transactions))
	}
}
