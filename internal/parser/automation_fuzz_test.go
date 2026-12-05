package parser

import (
	"fmt"
	"testing"
	"time"
)

// FuzzAutomationHookRuntime fuzzes both arbitrary Starlark scripts and adversarial regex patterns
// against RunAutomationHook, verifying zero panics, bounded sandbox execution time, and valid
// normalized patch outputs.
func FuzzAutomationHookRuntime(f *testing.F) {
	f.Add(`def handle(tx):
    if re_match(r"(?i)7-11", tx["payee"]):
        return {"payee": "7/11", "cleared": "cleared"}
    return None`, "7-11 #0421", "snack", `(?i)(7-11|7\s*-\s*11)`)
	f.Add(`def handle(tx):
    while True:
        pass`, "Loop", "memo", `(((a+)+)+)+$`)
	f.Add(`load("os", "system")`, "Payee", "memo", `[invalid`)
	f.Add(`def handle(tx): return {"memo": re_sub(r"\d+", "X", tx["memo"])}`, "Shop", "order 12345", `\d+`)

	f.Fuzz(func(t *testing.T, script, payee, memo, pattern string) {
		if len(script) > 2048 {
			script = script[:2048]
		}
		if len(payee) > 512 {
			payee = payee[:512]
		}
		if len(memo) > 512 {
			memo = memo[:512]
		}
		if len(pattern) > 256 {
			pattern = pattern[:256]
		}

		opts := RunOptions{MaxSteps: 10_000, Timeout: 100 * time.Millisecond}
		input := AutomationTxInput{
			ID:      "tx-1",
			Date:    "2026-04-01",
			Payee:   payee,
			Account: "Checking",
			Memo:    memo,
			Amount:  -12.50,
			Cleared: "Uncleared",
		}

		start := time.Now()
		patch, _ := RunAutomationHook(script, input, opts)
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("RunAutomationHook exceeded sandbox bound: %v", elapsed)
		}
		if patch != nil && patch.Cleared != nil {
			switch *patch.Cleared {
			case "Uncleared", "Cleared", "Reconciled":
			default:
				t.Fatalf("invalid normalized cleared status returned: %q", *patch.Cleared)
			}
		}

		// Also exercise re_match / re_sub directly with fuzzed regex pattern.
		reScript := fmt.Sprintf("def handle(tx):\n    if re_match(%q, tx[\"payee\"]):\n        return {\"memo\": re_sub(%q, \"X\", tx[\"memo\"])}\n    return None\n", pattern, pattern)
		startRe := time.Now()
		_, _ = RunAutomationHook(reScript, input, opts)
		if elapsed := time.Since(startRe); elapsed > 2*time.Second {
			t.Fatalf("regex hook exceeded sandbox bound: %v", elapsed)
		}
	})
}
