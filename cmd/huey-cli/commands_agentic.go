package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"huey/internal/vault"
)

func splitCSVArg(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func readHookScript(scriptInline, scriptFile string, stdin io.Reader) (string, error) {
	if strings.TrimSpace(scriptFile) != "" {
		if strings.TrimSpace(scriptFile) == "-" {
			b, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
			if err != nil {
				return "", fmt.Errorf("read script from stdin: %w", err)
			}
			return string(b), nil
		}
		b, err := os.ReadFile(scriptFile)
		if err != nil {
			return "", fmt.Errorf("read script file: %w", err)
		}
		return string(b), nil
	}
	if strings.TrimSpace(scriptInline) == "" {
		return "", errUsage("requires --script or --script-file")
	}
	return scriptInline, nil
}

func cmdBudgetSetAutofill(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("budget set-autofill")
	catRef := fs.String("category", "", "Category ID or name (required)")
	mode := fs.String("mode", "", "Autofill mode: none, target, recurring, avg (required)")
	targetStr := fs.String("target", "", "Target/recurring decimal amount")
	avgMonths := fs.Int("avg-months", 3, "Average lookback months (for avg mode)")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	if strings.TrimSpace(*catRef) == "" || !flagProvided(fs, "mode") {
		return nil, errUsage("budget set-autofill requires --category and --mode")
	}
	catID, catName, err := resolveCategoryID(v, bud.ID, *catRef)
	if err != nil || catID == "" {
		if err != nil {
			return nil, err
		}
		return nil, errUsage("invalid category %q", *catRef)
	}
	normMode := strings.ToLower(strings.TrimSpace(*mode))
	if normMode == "none" {
		normMode = ""
	}
	var targetPtr *int64
	if flagProvided(fs, "target") && strings.TrimSpace(*targetStr) != "" {
		milli, err := parseDecimalToMilli(*targetStr)
		if err != nil {
			return nil, err
		}
		targetPtr = &milli
	}
	if err := v.SetCategoryAutofill(bud.ID, catID, normMode, targetPtr, *avgMonths); err != nil {
		return nil, err
	}
	return map[string]any{
		"categoryId":   catID,
		"categoryName": catName,
		"mode":         normMode,
		"targetMilli":  targetPtr,
		"avgMonths":    *avgMonths,
	}, nil
}

func cmdBudgetAuto(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("budget auto")
	month := fs.String("month", time.Now().Format("2006-01"), "YYYY-MM month")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	m := strings.TrimSpace(*month)
	return v.AutoBudgetMonth(bud.ID, m)
}

func cmdTxBulkUpdate(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("transactions bulk-update")
	idsRaw := fs.String("ids", "", "Comma-separated transaction IDs (required)")
	cleared := fs.String("cleared", "", "New cleared status: Uncleared|Cleared|Reconciled")
	catRef := fs.String("category", "", "Category ID or name (or 'none' to clear)")
	payee := fs.String("payee", "", "Payee name")
	memo := fs.String("memo", "", "Memo text")
	flagColor := fs.String("flag", "", "Flag color: Red|Orange|Yellow|Green|Blue|Purple|none")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	ids := splitCSVArg(*idsRaw)
	if len(ids) == 0 {
		return nil, errUsage("bulk-update requires --ids id1,id2")
	}
	var patch vault.BulkTransactionPatch
	if flagProvided(fs, "cleared") {
		c := strings.TrimSpace(*cleared)
		patch.Cleared = &c
	}
	if flagProvided(fs, "category") {
		raw := strings.TrimSpace(*catRef)
		if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "uncategorized") {
			empty := ""
			patch.CategoryID = &empty
		} else {
			cid, _, err := resolveCategoryID(v, bud.ID, raw)
			if err != nil {
				return nil, err
			}
			patch.CategoryID = &cid
		}
	}
	if flagProvided(fs, "payee") {
		p := strings.TrimSpace(*payee)
		patch.PayeeName = &p
	}
	if flagProvided(fs, "memo") {
		m := *memo
		patch.Memo = &m
	}
	if flagProvided(fs, "flag") {
		raw := strings.TrimSpace(*flagColor)
		if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "clear") {
			empty := ""
			patch.Flag = &empty
		} else {
			patch.Flag = &raw
		}
	}
	updated, err := v.BulkUpdateTransactions(bud.ID, ids, patch)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"updated": updated,
		"ids":     ids,
	}, nil
}

func cmdTxBulkDelete(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("transactions bulk-delete")
	idsRaw := fs.String("ids", "", "Comma-separated transaction IDs (required)")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	ids := splitCSVArg(*idsRaw)
	if len(ids) == 0 {
		return nil, errUsage("bulk-delete requires --ids id1,id2")
	}
	deleted, err := v.BulkDeleteTransactions(bud.ID, ids)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"deleted": deleted,
		"ids":     ids,
	}, nil
}

func cmdPayees(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("payee requires a subcommand: list, rename, merge, delete")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list", "ls":
		fs := newFlagSet("payee list")
		dups := fs.Bool("duplicates", false, "List deterministic exact-duplicate payee clusters")
		sim := fs.Bool("similar", false, "List deterministic similar payee clusters")
		threshold := fs.Float64("threshold", 0.76, "Bigram Dice similarity threshold for --similar (0 < threshold <= 1.0)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if *dups && *sim {
			return nil, errUsage("payee list accepts at most one of --duplicates or --similar")
		}
		if *dups {
			return v.FindDuplicatePayees(bud.ID)
		}
		if *sim {
			return v.FindSimilarPayees(bud.ID, *threshold)
		}
		return v.ListPayeesWithStats(bud.ID)

	case "duplicates":
		return v.FindDuplicatePayees(bud.ID)

	case "similar":
		fs := newFlagSet("payee similar")
		threshold := fs.Float64("threshold", 0.76, "Bigram Dice similarity threshold (0 < threshold <= 1.0)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		return v.FindSimilarPayees(bud.ID, *threshold)

	case "rename":
		fs := newFlagSet("payee rename")
		id := fs.String("id", "", "Payee ID (required)")
		name := fs.String("name", "", "New payee name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" || strings.TrimSpace(*name) == "" {
			return nil, errUsage("payee rename requires --id and --name")
		}
		if err := v.RenamePayee(bud.ID, *id, *name); err != nil {
			return nil, err
		}
		return map[string]any{"id": strings.TrimSpace(*id), "name": strings.TrimSpace(*name)}, nil

	case "merge":
		fs := newFlagSet("payee merge")
		sourcesRaw := fs.String("sources", "", "Comma-separated source payee IDs (required)")
		target := fs.String("target", "", "Target payee ID")
		targetName := fs.String("target-name", "", "Target payee name (reuses existing or creates new)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		sources := splitCSVArg(*sourcesRaw)
		hasTargetID := strings.TrimSpace(*target) != ""
		hasTargetName := strings.TrimSpace(*targetName) != ""
		if len(sources) == 0 || (hasTargetID == hasTargetName) {
			return nil, errUsage("payee merge requires --sources id1,id2 and exactly one of --target <id> or --target-name <name>")
		}
		if hasTargetName {
			reassigned, err := v.MergePayeesIntoName(bud.ID, sources, *targetName)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"reassignedTransactions": reassigned,
				"mergedSources":          sources,
				"targetName":             strings.TrimSpace(*targetName),
			}, nil
		}
		reassigned, err := v.MergePayees(bud.ID, sources, *target)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"reassignedTransactions": reassigned,
			"mergedSources":          sources,
			"targetPayeeId":          strings.TrimSpace(*target),
		}, nil

	case "delete":
		fs := newFlagSet("payee delete")
		id := fs.String("id", "", "Payee ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("payee delete requires --id")
		}
		if err := v.DeleteUnusedPayee(bud.ID, *id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": strings.TrimSpace(*id)}, nil

	default:
		return nil, errUsage("unknown payee subcommand %q (expected list, duplicates, similar, rename, merge, delete)", sub)
	}
}

func cmdHooks(v *vault.Vault, bud *vault.Budget, args []string, stdin io.Reader) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("hook requires a subcommand: list, save, toggle, delete, test")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list":
		return v.ListAutomationHooks(bud.ID)

	case "save":
		fs := newFlagSet("hook save")
		id := fs.String("id", "", "Existing hook ID to update (optional)")
		name := fs.String("name", "", "Hook name (required)")
		event := fs.String("event", vault.EventTransactionAdded, "Event type: on_transaction_added | on_transaction_updated | on_transaction_imported")
		scriptInline := fs.String("script", "", "Inline Starlark script")
		scriptFile := fs.String("script-file", "", "Path to Starlark script file (or '-' for stdin)")
		priority := fs.Int("priority", 100, "Execution priority (lower runs first)")
		enabled := fs.Bool("enabled", true, "Enable hook")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errUsage("hook save requires --name")
		}
		script, err := readHookScript(*scriptInline, *scriptFile, stdin)
		if err != nil {
			return nil, err
		}
		return v.SaveAutomationHook(bud.ID, *id, *name, *event, script, *enabled, *priority)

	case "toggle":
		fs := newFlagSet("hook toggle")
		id := fs.String("id", "", "Hook ID (required)")
		enabled := fs.Bool("enabled", true, "Enable or disable hook")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" || !flagProvided(fs, "enabled") {
			return nil, errUsage("hook toggle requires --id and --enabled=true|false")
		}
		if err := v.ToggleAutomationHook(bud.ID, *id, *enabled); err != nil {
			return nil, err
		}
		return map[string]any{"id": strings.TrimSpace(*id), "enabled": *enabled}, nil

	case "delete":
		fs := newFlagSet("hook delete")
		id := fs.String("id", "", "Hook ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("hook delete requires --id")
		}
		if err := v.DeleteAutomationHook(bud.ID, *id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": strings.TrimSpace(*id)}, nil

	case "export":
		fs := newFlagSet("hook export")
		ref := fs.String("id", "", "Hook ID or name (required)")
		outPath := fs.String("out", "", "Optional output .star file path")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		q := strings.TrimSpace(*ref)
		if q == "" {
			return nil, errUsage("hook export requires --id")
		}
		list, err := v.ListAutomationHooks(bud.ID)
		if err != nil {
			return nil, err
		}
		for _, h := range list {
			if h.ID == q || strings.EqualFold(h.Name, q) {
				return exportPluginScript("automation_hook", h.ID, h.Name, h.Script, *outPath)
			}
		}
		return nil, fmt.Errorf("automation hook %q not found", q)

	case "test":
		fs := newFlagSet("hook test")
		scriptInline := fs.String("script", "", "Inline Starlark script")
		scriptFile := fs.String("script-file", "", "Path to Starlark script file (or '-' for stdin)")
		payee := fs.String("payee", "", "Sample payee")
		account := fs.String("account", "", "Sample account name")
		category := fs.String("category", "", "Sample category name")
		amountStr := fs.String("amount", "0", "Sample decimal amount")
		memo := fs.String("memo", "", "Sample memo")
		date := fs.String("date", time.Now().Format("2006-01-02"), "Sample YYYY-MM-DD date")
		cleared := fs.String("cleared", "Uncleared", "Sample cleared status")
		event := fs.String("event", vault.EventTransactionAdded, "Sample event type (on_transaction_added | on_transaction_updated | on_transaction_imported)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		script, err := readHookScript(*scriptInline, *scriptFile, stdin)
		if err != nil {
			return nil, err
		}
		amt, err := strconv.ParseFloat(strings.TrimSpace(*amountStr), 64)
		if err != nil || math.IsNaN(amt) || math.IsInf(amt, 0) {
			return nil, errUsage("invalid --amount %q: must be a finite number", *amountStr)
		}
		return v.TestAutomationHook(bud.ID, script, vault.AutomationTxEvent{
			Event:    strings.TrimSpace(*event),
			Date:     strings.TrimSpace(*date),
			Payee:    *payee,
			Account:  *account,
			Category: *category,
			Memo:     *memo,
			Amount:   amt,
			Cleared:  *cleared,
		})

	default:
		return nil, errUsage("unknown hook subcommand %q (expected list, save, toggle, delete, test)", sub)
	}
}

func cmdReport(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	fs := newFlagSet("report")
	period := fs.String("period", "12m", "Period preset (6m, 12m, 24m, all) or custom range YYYY-MM..YYYY-MM")
	start := fs.String("start", "", "Optional start month YYYY-MM")
	end := fs.String("end", "", "Optional end month YYYY-MM")
	if err := parseFlags(fs, args); err != nil {
		return nil, err
	}
	if flagProvided(fs, "start") || flagProvided(fs, "end") {
		return v.GetReport(bud.ID, strings.TrimSpace(*start), strings.TrimSpace(*end))
	}
	return v.GetReport(bud.ID, strings.TrimSpace(*period), "")
}

// parseDecimalToMicros parses a decimal major-unit price with up to 6 fractional digits into 1e-6 units.
func parseDecimalToMicros(raw string) (int64, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if s == "" {
		return 0, errUsage("empty price")
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg, s = true, s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	whole, frac := s, ""
	if w, f, ok := strings.Cut(s, "."); ok {
		whole, frac = w, f
	}
	if whole == "" {
		whole = "0"
	}
	if len(frac) > 6 {
		return 0, errUsage("price %q has more than 6 decimal places", raw)
	}
	frac += strings.Repeat("0", 6-len(frac))
	for _, part := range []string{whole, frac} {
		for _, r := range part {
			if r < '0' || r > '9' {
				return 0, errUsage("invalid price %q", raw)
			}
		}
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w > vault.MaxMonetaryMilliunits/1_000_000 {
		return 0, errUsage("price %q out of range", raw)
	}
	f, _ := strconv.ParseInt(frac, 10, 64)
	out := w*1_000_000 + f
	if neg {
		out = -out
	}
	if out < 0 {
		return 0, errUsage("price must be non-negative")
	}
	return out, nil
}

func cmdPriceFetchers(v *vault.Vault, bud *vault.Budget, args []string, stdin io.Reader) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("price-fetchers requires a subcommand: list, save, delete, test")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]
	switch sub {
	case "list":
		return v.ListPriceFetchers(bud.ID)

	case "save":
		fs := newFlagSet("price-fetchers save")
		id := fs.String("id", "", "Existing price fetcher ID to update (optional)")
		name := fs.String("name", "", "Price fetcher name (required)")
		scriptInline := fs.String("script", "", "Inline Starlark script")
		scriptFile := fs.String("script-file", "", "Path to Starlark script file (or '-' for stdin)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errUsage("price-fetchers save requires --name")
		}
		script, err := readHookScript(*scriptInline, *scriptFile, stdin)
		if err != nil {
			return nil, err
		}
		return v.SavePriceFetcher(bud.ID, *id, *name, script)

	case "delete":
		fs := newFlagSet("price-fetchers delete")
		id := fs.String("id", "", "Price fetcher ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("price-fetchers delete requires --id")
		}
		if err := v.DeletePriceFetcher(bud.ID, *id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": strings.TrimSpace(*id)}, nil

	case "export":
		fs := newFlagSet("price-fetchers export")
		ref := fs.String("id", "", "Price fetcher ID or name (required)")
		outPath := fs.String("out", "", "Optional output .star file path")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		q := strings.TrimSpace(*ref)
		if q == "" {
			return nil, errUsage("price-fetchers export requires --id")
		}
		list, err := v.ListPriceFetchers(bud.ID)
		if err != nil {
			return nil, err
		}
		for _, pf := range list {
			if pf.ID == q || strings.EqualFold(pf.Name, q) {
				return exportPluginScript("price_fetcher", pf.ID, pf.Name, pf.Script, *outPath)
			}
		}
		return nil, fmt.Errorf("price fetcher %q not found", q)

	case "test":
		fs := newFlagSet("price-fetchers test")
		scriptInline := fs.String("script", "", "Inline Starlark script")
		scriptFile := fs.String("script-file", "", "Path to Starlark script file (or '-' for stdin)")
		ticker := fs.String("ticker", "", "Sample ticker")
		params := fs.String("params", "", "Sample params JSON object")
		currency := fs.String("currency", "", "Holding currency")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		script, err := readHookScript(*scriptInline, *scriptFile, stdin)
		if err != nil {
			return nil, err
		}
		return v.TestPriceFetcher(context.Background(), script, *ticker, *params, *currency)

	default:
		return nil, errUsage("unknown price-fetchers subcommand %q (expected list, save, delete, test)", sub)
	}
}

func cmdAllocationRefreshPrices(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("allocation refresh-prices")
	holding := fs.String("holding", "", "Refresh a single holding ID (default: all Live Ticker / Price Plugin holdings)")
	dryRun := fs.Bool("dry-run", false, "Fetch quotes without saving them")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	return v.RefreshHoldingPricesWith(context.Background(), bud.ID, strings.TrimSpace(*holding), vault.PriceRefreshDeps{DryRun: *dryRun})
}

func cmdBackup(v *vault.Vault, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("backup requires a subcommand: list | create | restore | delete")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list", "ls":
		if len(subArgs) > 0 {
			fs := newFlagSet("backup list")
			if err := parseFlags(fs, subArgs); err != nil {
				return nil, err
			}
		}
		return v.ListBackupSnapshots()

	case "create":
		fs := newFlagSet("backup create")
		label := fs.String("label", "", "Optional snapshot label")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		return v.CreateBackupSnapshot(strings.TrimSpace(*label), false)

	case "restore":
		fs := newFlagSet("backup restore")
		id := fs.String("id", "", "Snapshot ID to restore")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		sid := strings.TrimSpace(*id)
		if sid == "" {
			return nil, errUsage("backup restore requires --id")
		}
		if err := v.RestoreBackupSnapshot(sid); err != nil {
			return nil, err
		}
		return map[string]any{"restored": true, "id": sid}, nil

	case "delete", "rm":
		fs := newFlagSet("backup delete")
		id := fs.String("id", "", "Snapshot ID to delete")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		sid := strings.TrimSpace(*id)
		if sid == "" {
			return nil, errUsage("backup delete requires --id")
		}
		if err := v.DeleteBackupSnapshot(sid); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": sid}, nil

	default:
		return nil, errUsage("unknown backup subcommand %q (expected list, create, restore, delete)", sub)
	}
}

func cmdTxMatches(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	if len(subArgs) > 0 {
		fs := newFlagSet("transactions matches")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
	}
	return v.ListPendingImportMatches(bud.ID)
}

func cmdTxApproveMatch(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("transactions approve-match")
	id := fs.String("id", "", "Imported transaction ID with a pending match")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(*id)
	if tid == "" {
		return nil, errUsage("transactions approve-match requires --id")
	}
	return v.ApproveImportMatch(bud.ID, tid)
}

func cmdTxRejectMatch(v *vault.Vault, bud *vault.Budget, subArgs []string) (any, error) {
	fs := newFlagSet("transactions reject-match")
	id := fs.String("id", "", "Imported transaction ID with a pending match")
	if err := parseFlags(fs, subArgs); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(*id)
	if tid == "" {
		return nil, errUsage("transactions reject-match requires --id")
	}
	if err := v.RejectImportMatch(bud.ID, tid); err != nil {
		return nil, err
	}
	return map[string]any{"rejected": true, "id": tid}, nil
}

func exportPluginScript(kind, id, name, script, outPath string) (map[string]any, error) {
	trimmedOut := strings.TrimSpace(outPath)
	if trimmedOut != "" {
		if err := os.WriteFile(trimmedOut, []byte(script), 0o600); err != nil {
			return nil, fmt.Errorf("write %s: %w", trimmedOut, err)
		}
		return map[string]any{
			"type":     kind,
			"id":       id,
			"name":     name,
			"exported": true,
			"path":     trimmedOut,
			"bytes":    len(script),
		}, nil
	}
	return map[string]any{
		"type":   kind,
		"id":     id,
		"name":   name,
		"script": script,
	}, nil
}
