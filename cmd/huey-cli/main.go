package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"huey/internal/config"
	"huey/internal/vault"
	"huey/internal/ynab4"
)

const (
	exitOK      = 0
	exitRuntime = 1
	exitUsage   = 2
)

type cliEnvelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

type globalOpts struct {
	vaultPath       string
	passphraseEnv   string
	passphraseStdin bool
	budgetRef       string
	pretty          bool
}

type usageError struct {
	msg string
}

func (e usageError) Error() string { return e.msg }

func errUsage(format string, args ...any) error {
	return usageError{msg: fmt.Sprintf(format, args...)}
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	*s = append(*s, val)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts := globalOpts{
		passphraseEnv: "HUEY_PASSPHRASE",
	}

	fs := flag.NewFlagSet("huey-cli", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.vaultPath, "vault", "", "Path to encrypted .huey.db vault (default: HUEY_VAULT or auto-detect single vault)")
	fs.StringVar(&opts.passphraseEnv, "passphrase-env", "HUEY_PASSPHRASE", "Environment variable containing vault passphrase")
	fs.BoolVar(&opts.passphraseStdin, "passphrase-stdin", false, "Read vault passphrase from stdin")
	fs.StringVar(&opts.budgetRef, "budget", "", "Budget ID or name (default: first unified budget)")
	fs.BoolVar(&opts.pretty, "pretty", false, "Pretty-print JSON output")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printRootUsage(stdout)
			return exitOK
		}
		writeError(stdout, opts.pretty, err.Error())
		return exitUsage
	}

	rest := fs.Args()
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" || rest[0] == "--help" {
		printRootUsage(stdout)
		return exitOK
	}

	cmd := strings.ToLower(rest[0])
	subArgs := rest[1:]

	// Handle per-command --help before opening the encrypted vault.
	if isHelpRequested(subArgs) {
		printCommandUsage(stdout, cmd, subArgs)
		return exitOK
	}

	data, err := dispatch(opts, cmd, subArgs, stdin)
	if err != nil {
		var uerr usageError
		writeError(stdout, opts.pretty, err.Error())
		if errors.As(err, &uerr) {
			return exitUsage
		}
		return exitRuntime
	}
	writeOK(stdout, opts.pretty, data)
	return exitOK
}

func isHelpRequested(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return args[0] == "help"
}

func writeOK(w io.Writer, pretty bool, data any) {
	writeEnvelope(w, pretty, cliEnvelope{OK: true, Data: data})
}

func writeError(w io.Writer, pretty bool, msg string) {
	writeEnvelope(w, pretty, cliEnvelope{OK: false, Error: msg})
}

func writeEnvelope(w io.Writer, pretty bool, env cliEnvelope) {
	var raw []byte
	var err error
	if pretty {
		raw, err = json.MarshalIndent(env, "", "  ")
	} else {
		raw, err = json.Marshal(env)
	}
	if err != nil {
		_, _ = fmt.Fprintf(w, "{\"ok\":false,\"error\":%q}\n", err.Error())
		return
	}
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte("\n"))
}

func printRootUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `huey-cli — Agentic CLI for encrypted Huey Finance vaults

Usage:
  huey-cli [global flags] <command> [subcommand] [flags]

Global Flags:
  --vault <path>            Encrypted .huey.db path (or HUEY_VAULT env, or auto-detect single vault)
  --passphrase-env <VAR>    Env var holding vault passphrase (default: HUEY_PASSPHRASE)
  --passphrase-stdin        Read vault passphrase from stdin
  --budget <id|name>        Target budget ID or name (default: unified budget)
  --pretty                  Pretty-print JSON output (default: compact JSON)

Commands:
  vault                     create | rename
  backup (backups)          list | create | restore | delete (point-in-time encrypted snapshots)
  import                    Import financial data (--type legacy|starlark --files a,b | -f a -f b)
  parsers                   list | save | delete | export (Starlark import parser plugins)
  hook (hooks)              list | save | toggle | delete | test | export (Starlark event automations)
  price-fetchers            list | save | delete | test | export (Starlark price plugins for holdings)
  status                    Vault info, active budget, account count, latest month summary
  accounts                  list | create | update | reconcile
  assets                    list | save | delete | refresh | prices | set-price
  positions                 list | create | update | delete | reconcile | revalue
  transactions (tx)         list | add | update | delete | trade | bulk-update | bulk-delete | matches | approve-match | reject-match | clear | set-fx | import-json
  payee (payees)            list | duplicates | similar | rename | merge | delete
  categories                list | create | merge | move | reorder-master | hide | set-savings
  budget                    show | set | set-autofill | auto | zero-out | rename
  report (reports)          Analytics report (--period 6m|12m|24m|all|YYYY-MM..YYYY-MM)
  allocation                show | set-holding | delete-holding | set-targets | refresh-prices
  portfolio (portfolios)    list | create | update | delete | vars | set-var | delete-var | classes | save-class | delete-class | earmark | delete-earmark | priorities | set-priorities | assets | evaluate | rebalance
  fx                        list | refresh | set | set-base | add | remove

All amounts use decimal major units (e.g. -45.50, 1200.00, 142.50).
Run "huey-cli <command> --help" for detailed subcommand flags.
`)
}

func printCommandUsage(w io.Writer, cmd string, subArgs []string) {
	switch cmd {
	case "vault":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli [--vault <path>] vault create [--path <path>] [--budget-name <name>] [--currency <CCY>] [--defaults]
  huey-cli [--vault <path>] vault rename --name <new-name>
`)
	case "import":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli [--vault <path>] import --type legacy (--files <p1,p2,...> | -f <path> [-f <path>...]) [--base-currency <CCY>] [--name <customName>] [--force]
  huey-cli [--vault <path>] import --type starlark --parser <id|name|path.star> [--account <id|name>] (-f <file> | --files <f1,f2>) [--dry-run] [--skip-duplicates=true]

Supported types:
  legacy    Legacy budget bundle(s) (.ynab4) or a parent folder containing them
  starlark  Sandboxed Starlark parser plugin (CSV, HTML, PDF, JSON, text)
`)
	case "parsers":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli parsers list
  huey-cli parsers save [--id <id>] --name <name> --script <file.star|-> [--description <text>] [--account <id|name>] [--file-types csv,html,pdf]
  huey-cli parsers delete --id <parserID>
`)
	case "status":
		_, _ = fmt.Fprintln(w, "Usage: huey-cli [global flags] status [--month YYYY-MM]")
	case "accounts":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli accounts list
  huey-cli accounts create --name <name> [--type Checking] [--currency <CCY>] [--on-budget=true] [--starting-balance 0]
  huey-cli accounts update --account <id|name> [--name ...] [--type ...] [--currency ...] [--on-budget=true|false] [--hidden=true|false]
  huey-cli accounts reconcile --account <id|name> --balance <decimal> [--date YYYY-MM-DD] [--category <id|name>] [--memo <text>] [--no-adjustment]
`)
	case "assets", "asset":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli assets list
  huey-cli assets save [--id <id>] --code <CODE> [--name <name>] [--kind cash|security] [--quote-currency <CCY>] [--precision 6] [--asset-class <id|name>] [--ticker <sym>] [--mode manual|live_ticker|price_plugin] [--unit-price <decimal>] [--plugin <id|name>] [--params <json>] [--notes <text>]
  huey-cli assets delete --asset <id|code>
  huey-cli assets refresh
  huey-cli assets prices --asset <id|code> [--limit <n>]
  huey-cli assets set-price --asset <id|code> [--date YYYY-MM-DD] [--price <decimal>] [--rate <float>] [--quote-currency <CCY>]
`)
	case "positions", "position", "pos":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli positions list
  huey-cli positions create --account <id|name> --asset <id|code> [--on-budget=true|false] [--in-allocation=true|false] [--asset-class <id|name>] [--note <text>] [--opening-qty <decimal>] [--opening-price <decimal>] [--opening-date YYYY-MM-DD]
  huey-cli positions update --position <id|account:asset> [--on-budget=true|false] [--in-allocation=true|false] [--asset-class <id|name|none>] [--hidden=true|false] [--sortable-index <n>] [--note <text>]
  huey-cli positions delete --position <id|account:asset>
  huey-cli positions reconcile --position <id|account:asset> --qty <decimal> [--date YYYY-MM-DD] [--category <id|name>] [--memo <text>] [--no-adjustment]
  huey-cli positions revalue --position <id|account:asset> [--date YYYY-MM-DD] [--memo <text>]
`)
	case "transactions", "tx":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli transactions list [--account <id|name>] [--position <id|account:asset>] [--asset <id|code>] [--month YYYY-MM] [--category <id|name>] [--uncategorized] [--search <q>] [--limit 100] [--offset 0]
  huey-cli transactions add (--account <id|name> | --position <id|account:asset>) (--amount <decimal> | --qty <decimal>) [--unit-price <decimal>] [--date YYYY-MM-DD] [--payee <name>] [--category <id|name>] [--memo <text>] [--cleared Uncleared|Cleared|Reconciled] [--flag <color>] [--transfer-account <id|name>] [--transfer-position <id|account:asset>] [--transfer-amount <decimal>] [--exchange-rate <float>]
  huey-cli transactions update --id <txID> [--account ...] [--position ...] [--date ...] [--amount ...] [--qty ...] [--unit-price ...] [--payee ...] [--category ...] [--memo ...] [--cleared ...] [--flag ...] [--transfer-account ...] [--transfer-position ...] [--transfer-amount ...] [--exchange-rate ...]
  huey-cli transactions trade --from-position <id|account:asset> --from-qty <decimal> --to-position <id|account:asset> --to-qty <decimal> [--fee <decimal>] [--fee-category <id|name>] [--category <id|name>] [--date YYYY-MM-DD] [--cleared Uncleared|Cleared|Reconciled] [--memo <text>]
  huey-cli transactions delete --id <txID>
  huey-cli transactions bulk-update --ids <id1,id2> [--cleared Uncleared|Cleared|Reconciled] [--category <id|name|none>] [--payee <name>] [--memo <text>] [--flag Red|Orange|Yellow|Green|Blue|Purple|none]
  huey-cli transactions bulk-delete --ids <id1,id2>
  huey-cli transactions matches
  huey-cli transactions approve-match --id <importedTxID>
  huey-cli transactions reject-match --id <importedTxID>
  huey-cli transactions clear --id <txID> [--status Uncleared|Cleared|Reconciled]
  huey-cli transactions set-fx --id <txID> --rate <float>
  huey-cli transactions import-json <file|->
`)
	case "payee", "payees":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli payee ls [--duplicates | --similar [--threshold 0.76]]
  huey-cli payee list [--duplicates | --similar [--threshold 0.76]]
  huey-cli payee duplicates
  huey-cli payee similar [--threshold 0.76]
  huey-cli payee rename --id <payeeID> --name <newName>
  huey-cli payee merge --sources <id1,id2> (--target <targetID> | --target-name <name>)
  huey-cli payee delete --id <payeeID>
`)
	case "hook", "hooks":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli hook list
  huey-cli hook save [--id <id>] --name <name> [--event on_transaction_added|on_transaction_updated|on_transaction_imported] (--script <starlark> | --script-file <path|->) [--priority 100] [--enabled=true]
  huey-cli hook toggle --id <hookID> --enabled=true|false
  huey-cli hook delete --id <hookID>
  huey-cli hook export --id <id|name> [--out <path>]
  huey-cli hook test (--script <starlark> | --script-file <path|->) [--payee <name>] [--account <name>] [--category <name>] [--amount <decimal>] [--memo <text>]
`)
	case "price-fetchers", "price-fetcher":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli price-fetchers list
  huey-cli price-fetchers save [--id <id>] --name <name> (--script <starlark> | --script-file <path|->)
  huey-cli price-fetchers delete --id <id>
  huey-cli price-fetchers export --id <id|name> [--out <path>]
  huey-cli price-fetchers test (--script <starlark> | --script-file <path|->) [--ticker <sym>] [--params <json>] [--currency <CCY>]
`)
	case "backup", "backups":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli backup ls|list
  huey-cli backup create [--label <text>]
  huey-cli backup restore --id <snapshotID>
  huey-cli backup delete --id <snapshotID>
`)
	case "report", "reports":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli report [--period 6m|12m|24m|all|YYYY-MM..YYYY-MM] [--start YYYY-MM] [--end YYYY-MM]
`)
	case "categories":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli categories list
  huey-cli categories create --name <name> [--group <masterId|masterName>]
  huey-cli categories merge --source <id|name> --target <id|name>
  huey-cli categories move --category <id|name> --master <masterId|masterName> [--index <n>]
  huey-cli categories reorder-master --master <masterId|masterName> --index <n>
  huey-cli categories hide (--category <id|name> | --id <id> | --master <masterId|masterName>) [--hidden=true|false] [--unhide]
  huey-cli categories set-savings --category <id|name> [--savings=true|false]   (alias: savings)
`)
	case "budget":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli budget show [--month YYYY-MM]
  huey-cli budget set --month YYYY-MM --category <id|name> (--amount <decimal> | --delta <decimal>)
  huey-cli budget set-autofill --category <id|name> --mode none|target|recurring|avg [--target <decimal>] [--avg-months 3]
  huey-cli budget auto --month YYYY-MM
  huey-cli budget zero-out --month YYYY-MM [--mode budgeted|available] [--dry-run]
  huey-cli budget rename --name <new-name>
`)
	case "allocation":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli allocation show [--new-cash <decimal>]
  huey-cli allocation set-holding [--id <id>] [--account <id|name>] --name <name> [--ticker <sym>] --asset-class <id|name> [--currency <CCY>] [--units <float>] [--unit-price <decimal, up to 6dp>] [--value <decimal>] [--mode manual|live_ticker|price_plugin|account_balance] [--plugin <id|name>] [--params <json>] [--sync-balance] [--notes <text>]
  huey-cli allocation refresh-prices [--holding <id>] [--dry-run]
  huey-cli allocation delete-holding --id <holdingID>
  huey-cli allocation set-targets [--age <int>] [--rule custom|formula] [--target <class=pct>]... [--formula <class=expr>]...
`)
	case "portfolio", "portfolios":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli portfolio list
  huey-cli portfolio create --name <name> [--base-currency <CCY>]
  huey-cli portfolio update --id <id|name> [--name <name>] [--base-currency <CCY>]
  huey-cli portfolio delete --id <id|name>
  huey-cli portfolio vars --portfolio <id|name>
  huey-cli portfolio set-var --portfolio <id|name> [--id <id>] --name <var> --value <decimal>
  huey-cli portfolio delete-var --portfolio <id|name> --id <id>
  huey-cli portfolio classes --portfolio <id|name>
  huey-cli portfolio save-class --portfolio <id|name> [--id <id>] --name <name> [--color <hex>] [--kind variable|fixed] [--formula <expr>]
  huey-cli portfolio delete-class --portfolio <id|name> --id <id>
  huey-cli portfolio earmark [save] --portfolio <id|name> [--id <id>] --class <id|name> --asset <CODE> [--account <accountID>] --mode percent|fixed_units|fixed_value --amount <decimal> [--currency <CCY>] [--formula <expr>]
  huey-cli portfolio delete-earmark --portfolio <id|name> --id <id>
  huey-cli portfolio priorities --portfolio <id|name>
  huey-cli portfolio set-priorities --portfolio <id|name> --class <id|name> [--asset <CODE>] --accounts <id1,id2,...>
  huey-cli portfolio assets [--base-currency <CCY>]
  huey-cli portfolio evaluate|rebalance --portfolio <id|name> [--new-cash <decimal>]
`)
	case "fx":
		_, _ = fmt.Fprint(w, `Usage:
  huey-cli fx list
  huey-cli fx refresh
  huey-cli fx set --currency <CODE> --rate <float>
  huey-cli fx set-base --currency <CODE>
  huey-cli fx add --currency <CODE> [--rate <float>]
  huey-cli fx remove --currency <CODE>
`)
	default:
		printRootUsage(w)
	}
	_ = subArgs
}

func resolveVaultPath(explicit string) (string, error) {
	p := strings.TrimSpace(explicit)
	if p == "" {
		p = strings.TrimSpace(os.Getenv("HUEY_VAULT"))
	}
	if p != "" {
		return p, nil
	}
	appDir, err := config.AppDataDir()
	if err != nil {
		return "", errUsage("cannot resolve default HueyFinance data dir: %v (pass --vault)", err)
	}
	entries, err := os.ReadDir(appDir)
	if err != nil {
		return "", errUsage("no vault specified (pass --vault or set HUEY_VAULT); could not read %s", appDir)
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), vault.VaultExtension) {
			found = append(found, filepath.Join(appDir, e.Name()))
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		return "", errUsage("no .huey.db vault found in %s (pass --vault or set HUEY_VAULT)", appDir)
	}
	if len(found) > 1 {
		return "", errUsage("multiple vaults found in %s (%s); pass --vault <path> or set HUEY_VAULT", appDir, strings.Join(found, ", "))
	}
	return found[0], nil
}

func resolvePassphrase(opts globalOpts, stdin io.Reader) (string, error) {
	if opts.passphraseStdin {
		raw, err := io.ReadAll(io.LimitReader(stdin, 4096))
		if err != nil {
			return "", fmt.Errorf("read passphrase from stdin: %w", err)
		}
		pass := strings.TrimRight(string(raw), "\r\n")
		if pass == "" {
			return "", errUsage("empty passphrase read from stdin")
		}
		return pass, nil
	}
	envName := strings.TrimSpace(opts.passphraseEnv)
	if envName == "" {
		envName = "HUEY_PASSPHRASE"
	}
	pass := os.Getenv(envName)
	if pass == "" {
		return "", errUsage("vault passphrase required: set %s or pass --passphrase-stdin", envName)
	}
	return pass, nil
}

func openVaultAndBudget(opts globalOpts, stdin io.Reader, stdinUsedByCmd bool) (*vault.Vault, *vault.Budget, error) {
	if opts.passphraseStdin && stdinUsedByCmd {
		return nil, nil, errUsage("cannot combine --passphrase-stdin with reading payload from stdin ('-'); use --passphrase-env")
	}
	vp, err := resolveVaultPath(opts.vaultPath)
	if err != nil {
		return nil, nil, err
	}
	pass, err := resolvePassphrase(opts, stdin)
	if err != nil {
		return nil, nil, err
	}
	v, err := vault.Open(vp, pass)
	if err != nil {
		return nil, nil, err
	}
	budgets, err := v.ListBudgets()
	if err != nil {
		_ = v.Close()
		return nil, nil, err
	}
	if len(budgets) == 0 {
		_ = v.Close()
		return nil, nil, fmt.Errorf("vault contains no budgets")
	}
	if strings.TrimSpace(opts.budgetRef) == "" {
		return v, &budgets[0], nil
	}
	ref := strings.TrimSpace(opts.budgetRef)
	for i := range budgets {
		if budgets[i].ID == ref || strings.EqualFold(budgets[i].Name, ref) {
			return v, &budgets[i], nil
		}
	}
	_ = v.Close()
	return nil, nil, fmt.Errorf("budget %q not found", ref)
}

func dispatch(opts globalOpts, cmd string, args []string, stdin io.Reader) (any, error) {
	// Commands that create a vault or operate on an empty (0-budget) vault.
	switch cmd {
	case "vault":
		return cmdVault(opts, args, stdin)
	case "import":
		return cmdImport(opts, args, stdin)
	case "portfolio", "portfolios", "backup", "backups":
		vp, err := resolveVaultPath(opts.vaultPath)
		if err != nil {
			return nil, err
		}
		pass, err := resolvePassphrase(opts, stdin)
		if err != nil {
			return nil, err
		}
		v, err := vault.Open(vp, pass)
		if err != nil {
			return nil, err
		}
		defer func() { _ = v.Close() }()
		if cmd == "backup" || cmd == "backups" {
			return cmdBackup(v, args)
		}
		return cmdPortfolio(v, args)
	}

	stdinUsed := ((cmd == "transactions" || cmd == "tx") && len(args) >= 2 && strings.ToLower(args[0]) == "import-json" && args[1] == "-") ||
		(cmd == "parsers" && len(args) >= 2 && strings.ToLower(args[0]) == "save" && containsStdinScriptFlag(args[1:])) ||
		(((cmd == "hook" || cmd == "hooks") || (cmd == "price-fetchers" || cmd == "price-fetcher")) && len(args) >= 2 && (strings.ToLower(args[0]) == "save" || strings.ToLower(args[0]) == "test") && containsStdinScriptFlag(args[1:]))
	v, bud, err := openVaultAndBudget(opts, stdin, stdinUsed)
	if err != nil {
		return nil, err
	}
	defer func() { _ = v.Close() }()

	return dispatchWithVault(v, bud, cmd, args, stdin)
}

func dispatchWithVault(v *vault.Vault, bud *vault.Budget, cmd string, args []string, stdin io.Reader) (any, error) {
	switch cmd {
	case "status":
		return cmdStatus(v, bud, args)
	case "accounts":
		return cmdAccounts(v, bud, args)
	case "assets", "asset":
		return cmdAssets(v, bud, args)
	case "positions", "position", "pos":
		return cmdPositions(v, bud, args)
	case "transactions", "tx":
		return cmdTransactions(v, bud, args, stdin)
	case "payee", "payees":
		return cmdPayees(v, bud, args)
	case "hook", "hooks":
		return cmdHooks(v, bud, args, stdin)
	case "price-fetchers", "price-fetcher":
		return cmdPriceFetchers(v, bud, args, stdin)
	case "backup", "backups":
		return cmdBackup(v, args)
	case "report", "reports":
		return cmdReport(v, bud, args)
	case "categories":
		return cmdCategories(v, bud, args)
	case "budget":
		return cmdBudget(v, bud, args)
	case "allocation":
		return cmdAllocation(v, bud, args)
	case "portfolio", "portfolios":
		return cmdPortfolio(v, args)
	case "parsers":
		return cmdParsers(v, bud, args, stdin)
	case "fx":
		return cmdFX(v, bud, args)
	default:
		return nil, errUsage("unknown command %q (run 'huey-cli --help')", cmd)
	}
}

func containsStdinScriptFlag(args []string) bool {
	for i := 0; i < len(args); i++ {
		if args[i] == "--script=-" || args[i] == "-script=-" || args[i] == "--script-file=-" || args[i] == "-script-file=-" {
			return true
		}
		if (args[i] == "--script" || args[i] == "-script" || args[i] == "--script-file" || args[i] == "-script-file") && i+1 < len(args) && args[i+1] == "-" {
			return true
		}
	}
	return false
}

func cmdVault(opts globalOpts, args []string, stdin io.Reader) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("vault requires a subcommand: create | rename")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]
	switch sub {
	case "create":
		fs := newFlagSet("vault create")
		pathFlag := fs.String("path", "", "Destination path for new encrypted .huey.db vault (defaults to --vault or HUEY_VAULT)")
		budName := fs.String("budget-name", "", "Optional initial budget name (omit to create an empty vault ready for import)")
		ccy := fs.String("currency", "USD", "Initial budget base currency (used when --budget-name is set)")
		withDefs := fs.Bool("defaults", false, "Seed starter categories/account when --budget-name is set")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		targetPath := strings.TrimSpace(*pathFlag)
		if targetPath == "" {
			targetPath = strings.TrimSpace(opts.vaultPath)
		}
		if targetPath == "" {
			targetPath = strings.TrimSpace(os.Getenv("HUEY_VAULT"))
		}
		if targetPath == "" {
			return nil, errUsage("vault create requires --vault <path> or --path <path>")
		}
		pass, err := resolvePassphrase(opts, stdin)
		if err != nil {
			return nil, err
		}
		v, err := vault.Create(targetPath, pass)
		if err != nil {
			return nil, err
		}
		defer func() { _ = v.Close() }()
		var createdBud *vault.Budget
		if strings.TrimSpace(*budName) != "" {
			createdBud, err = v.CreateBudget(*budName, *ccy, *withDefs)
			if err != nil {
				return nil, err
			}
		}
		info, err := v.Info()
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"vault":  info,
			"budget": createdBud,
		}, nil
	case "rename":
		fs := newFlagSet("vault rename")
		newName := fs.String("name", "", "New vault name (required; .huey.db suffix optional)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*newName) == "" {
			return nil, errUsage("vault rename requires --name <new-name>")
		}
		vaultPath, err := resolveVaultPath(opts.vaultPath)
		if err != nil {
			return nil, err
		}
		pass, err := resolvePassphrase(opts, stdin)
		if err != nil {
			return nil, err
		}
		v, err := vault.Open(vaultPath, pass)
		if err != nil {
			return nil, err
		}
		defer func() { _ = v.Close() }()
		oldPath := v.Path()
		info, err := v.Rename(*newName)
		if err != nil {
			return nil, err
		}
		if cfg, cerr := config.Load(); cerr == nil && cfg != nil {
			cfg.ReplaceVaultPath(oldPath, info.Path)
			_ = cfg.Save()
		}
		return info, nil
	default:
		return nil, errUsage("unknown vault subcommand %q (expected: create | rename)", sub)
	}
}

func cmdImport(opts globalOpts, args []string, stdin io.Reader) (any, error) {
	fs := newFlagSet("import")
	importType := fs.String("type", "", "Import format type (required; supported: legacy, starlark)")
	filesCSV := fs.String("files", "", "Comma-separated list of file/bundle/folder paths")
	var fileFlags stringSliceFlag
	fs.Var(&fileFlags, "f", "Repeatable input file/bundle/folder path (also accepts --f)")
	baseCcy := fs.String("base-currency", "", "Preferred base currency bundle to import first (legacy)")
	customName := fs.String("name", "", "Optional unified budget name (legacy)")
	force := fs.Bool("force", false, "Re-import sources even if already imported (legacy)")
	parserRef := fs.String("parser", "", "Saved parser ID/name or local .star file path (starlark)")
	accountRef := fs.String("account", "", "Target account ID or name (starlark)")
	dryRun := fs.Bool("dry-run", false, "Preview parsed transactions without writing to the vault (starlark)")
	skipDups := fs.Bool("skip-duplicates", true, "Skip duplicate transactions during import (starlark)")

	if err := parseFlags(fs, args); err != nil {
		return nil, err
	}

	normType := strings.ToLower(strings.TrimSpace(*importType))
	if normType == "" {
		return nil, errUsage("import requires --type (supported: legacy, starlark)")
	}

	// Collect unique input paths from --files (comma-separated), repeatable -f/--f, and any trailing positional args.
	var inputs []string
	seenInput := make(map[string]bool)
	addInput := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seenInput[clean] {
			seenInput[clean] = true
			inputs = append(inputs, p)
		}
	}
	if strings.TrimSpace(*filesCSV) != "" {
		for _, part := range strings.Split(*filesCSV, ",") {
			addInput(part)
		}
	}
	for _, f := range fileFlags {
		addInput(f)
	}
	for _, pos := range fs.Args() {
		addInput(pos)
	}
	if len(inputs) == 0 {
		return nil, errUsage("import requires at least one path via --files <a,b> or -f <path>")
	}

	switch normType {
	case "legacy", "ynab4": // "ynab4" kept as a hidden backward-compatible alias
		return runImportYNAB4(opts, inputs, *baseCcy, *customName, *force, stdin)
	case "starlark":
		return runImportStarlark(opts, inputs, *parserRef, *accountRef, *dryRun, *skipDups, stdin)
	default:
		return nil, errUsage("unsupported import --type %q (supported: legacy, starlark)", *importType)
	}
}

func runImportStarlark(opts globalOpts, inputs []string, parserRef, accountRef string, dryRun, skipDups bool, stdin io.Reader) (any, error) {
	pRef := strings.TrimSpace(parserRef)
	if pRef == "" {
		return nil, errUsage("import --type starlark requires --parser <id|name|path.star>")
	}
	v, bud, err := openVaultAndBudget(opts, stdin, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = v.Close() }()

	// Resolve parser: check local file path first if it exists on disk, else look up saved parser by ID or name.
	var parserID, scriptOverride, defaultAccID string
	if st, statErr := os.Stat(pRef); statErr == nil && !st.IsDir() {
		rawScript, rerr := os.ReadFile(pRef)
		if rerr != nil {
			return nil, fmt.Errorf("read parser script %q: %w", pRef, rerr)
		}
		scriptOverride = string(rawScript)
	} else {
		parsers, lerr := v.ListImportParsers(bud.ID)
		if lerr != nil {
			return nil, lerr
		}
		var matches []vault.ImportParser
		for _, p := range parsers {
			if p.ID == pRef {
				matches = []vault.ImportParser{p}
				break
			}
			if strings.EqualFold(strings.TrimSpace(p.Name), pRef) {
				matches = append(matches, p)
			}
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("import parser %q not found (not a saved parser ID/name or readable .star file)", pRef)
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("ambiguous parser name %q; use parser ID", pRef)
		}
		parserID = matches[0].ID
		defaultAccID = matches[0].AccountID
	}

	targetAccID := defaultAccID
	if strings.TrimSpace(accountRef) != "" {
		acc, err := resolveAccount(v, bud.ID, accountRef)
		if err != nil {
			return nil, err
		}
		targetAccID = acc.ID
	}
	if !dryRun && targetAccID == "" {
		return nil, errUsage("import --type starlark requires --account <id|name> (or a parser with a default account)")
	}

	type fileOutcome struct {
		File    string                     `json:"file"`
		DryRun  bool                       `json:"dryRun"`
		Preview *vault.ImportPreviewResult `json:"preview,omitempty"`
		Result  *vault.ImportExecuteResult `json:"result,omitempty"`
	}
	outcomes := make([]fileOutcome, 0, len(inputs))
	totalImported := 0
	totalSkipped := 0
	totalDuplicates := 0

	for _, filePath := range inputs {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read input file %q: %w", filePath, err)
		}
		b64 := base64.StdEncoding.EncodeToString(raw)
		fname := filepath.Base(filePath)
		if dryRun {
			prev, err := v.PreviewImportParser(bud.ID, parserID, scriptOverride, targetAccID, fname, b64)
			if err != nil {
				return nil, fmt.Errorf("preview %q: %w", filePath, err)
			}
			totalDuplicates += prev.DuplicateCount
			outcomes = append(outcomes, fileOutcome{File: filePath, DryRun: true, Preview: prev})
		} else {
			execRes, err := v.ExecuteImportParserWithScript(bud.ID, parserID, scriptOverride, targetAccID, fname, b64, skipDups)
			if err != nil {
				return nil, fmt.Errorf("execute %q: %w", filePath, err)
			}
			totalImported += execRes.ImportedCount
			totalSkipped += execRes.SkippedCount
			outcomes = append(outcomes, fileOutcome{File: filePath, DryRun: false, Result: execRes})
		}
	}

	return map[string]any{
		"type":            "starlark",
		"dryRun":          dryRun,
		"skipDuplicates":  skipDups,
		"totalImported":   totalImported,
		"totalSkipped":    totalSkipped,
		"totalDuplicates": totalDuplicates,
		"files":           outcomes,
	}, nil
}

func cmdParsers(v *vault.Vault, bud *vault.Budget, args []string, stdin io.Reader) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("parsers requires a subcommand: list | save | delete")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list":
		return v.ListImportParsers(bud.ID)

	case "save":
		fs := newFlagSet("parsers save")
		id := fs.String("id", "", "Existing parser ID to update (omit to create)")
		name := fs.String("name", "", "Parser display name (required)")
		desc := fs.String("description", "", "Optional parser description")
		accRef := fs.String("account", "", "Optional default account ID or name")
		ftypes := fs.String("file-types", "csv,html,pdf", "Supported file extensions (e.g. csv,html,pdf)")
		scriptPath := fs.String("script", "", "Path to .star script file or '-' for stdin (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" || strings.TrimSpace(*scriptPath) == "" {
			return nil, errUsage("parsers save requires --name and --script <file.star|->")
		}
		var rawScript []byte
		var err error
		if strings.TrimSpace(*scriptPath) == "-" {
			rawScript, err = io.ReadAll(io.LimitReader(stdin, 2*1024*1024))
		} else {
			rawScript, err = os.ReadFile(strings.TrimSpace(*scriptPath))
		}
		if err != nil {
			return nil, fmt.Errorf("read script %q: %w", *scriptPath, err)
		}
		accID := ""
		if strings.TrimSpace(*accRef) != "" {
			acc, err := resolveAccount(v, bud.ID, *accRef)
			if err != nil {
				return nil, err
			}
			accID = acc.ID
		}
		return v.SaveImportParser(bud.ID, *id, *name, *desc, accID, *ftypes, string(rawScript))

	case "delete":
		fs := newFlagSet("parsers delete")
		id := fs.String("id", "", "Parser ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("parsers delete requires --id")
		}
		if err := v.DeleteImportParser(bud.ID, strings.TrimSpace(*id)); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": strings.TrimSpace(*id)}, nil

	case "export":
		fs := newFlagSet("parsers export")
		ref := fs.String("id", "", "Parser ID or name (required)")
		outPath := fs.String("out", "", "Optional output .star file path")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		q := strings.TrimSpace(*ref)
		if q == "" {
			return nil, errUsage("parsers export requires --id")
		}
		list, err := v.ListImportParsers(bud.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			if p.ID == q || strings.EqualFold(p.Name, q) {
				return exportPluginScript("import_parser", p.ID, p.Name, p.Script, *outPath)
			}
		}
		return nil, fmt.Errorf("import parser %q not found", q)

	default:
		return nil, errUsage("unknown parsers subcommand %q (expected: list | save | delete | export)", sub)
	}
}

func runImportYNAB4(opts globalOpts, inputs []string, baseCcy, customName string, force bool, stdin io.Reader) (any, error) {
	vp, err := resolveVaultPath(opts.vaultPath)
	if err != nil {
		return nil, err
	}
	pass, err := resolvePassphrase(opts, stdin)
	if err != nil {
		return nil, err
	}
	v, err := vault.Open(vp, pass)
	if err != nil {
		return nil, err
	}
	defer func() { _ = v.Close() }()

	importedPaths, _ := v.ListImportedYNABSources()
	var bundles []ynab4.DetectedYNAB
	seenBundle := make(map[string]bool)
	for _, target := range inputs {
		scanned, err := ynab4.ScanFolder(target, importedPaths)
		if err != nil {
			return nil, fmt.Errorf("scan %q: %w", target, err)
		}
		for _, b := range scanned {
			if !seenBundle[b.Path] {
				seenBundle[b.Path] = true
				bundles = append(bundles, b)
			}
		}
	}
	if len(bundles) == 0 {
		return nil, fmt.Errorf("no legacy budget bundles found in %v", inputs)
	}

	// Deterministic ordering: preferred --base-currency bundle first (so native currency imports at 1.0),
	// then alphabetical by name/path.
	prefBase := strings.ToUpper(strings.TrimSpace(baseCcy))
	sort.SliceStable(bundles, func(i, j int) bool {
		if prefBase != "" {
			iMatch := strings.EqualFold(bundles[i].CurrencyCode, prefBase)
			jMatch := strings.EqualFold(bundles[j].CurrencyCode, prefBase)
			if iMatch != jMatch {
				return iMatch
			}
		}
		if bundles[i].Name != bundles[j].Name {
			return bundles[i].Name < bundles[j].Name
		}
		return bundles[i].Path < bundles[j].Path
	})

	type importedEntry struct {
		Name         string `json:"name"`
		CurrencyCode string `json:"currencyCode"`
		Path         string `json:"path"`
		Skipped      bool   `json:"skipped,omitempty"`
	}
	results := make([]importedEntry, 0, len(bundles))
	var finalBudget *vault.Budget
	for _, b := range bundles {
		if b.AlreadyImported && !force {
			results = append(results, importedEntry{
				Name:         b.Name,
				CurrencyCode: b.CurrencyCode,
				Path:         b.Path,
				Skipped:      true,
			})
			continue
		}
		bud, err := ynab4.ImportBundle(v, b.Path, customName)
		if err != nil {
			return nil, fmt.Errorf("import %s (%s): %w", b.Name, b.Path, err)
		}
		finalBudget = bud
		results = append(results, importedEntry{
			Name:         b.Name,
			CurrencyCode: b.CurrencyCode,
			Path:         b.Path,
		})
	}
	if prefBase != "" && finalBudget != nil && !strings.EqualFold(finalBudget.CurrencyCode, prefBase) {
		finalBudget, err = v.SetBaseCurrency(prefBase)
		if err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"type":     "legacy",
		"imported": results,
		"budget":   finalBudget,
	}, nil
}

// --- Parsing & Entity Resolution Helpers ---

func parseDecimalToMilli(s string) (int64, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if trimmed == "" {
		return 0, errUsage("empty decimal amount")
	}
	f, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, errUsage("invalid amount %q", s)
	}
	return int64(math.Round(f * 1000.0)), nil
}

func parseDecimalToMinor(s string, dp int) (int64, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if trimmed == "" {
		return 0, errUsage("empty decimal value")
	}
	f, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, errUsage("invalid decimal value %q", s)
	}
	scale := math.Pow10(dp)
	return int64(math.Round(f * scale)), nil
}

func resolveAccount(v *vault.Vault, budgetID, ref string) (*vault.Account, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errUsage("account reference is required")
	}
	accs, err := v.ListAccounts(budgetID)
	if err != nil {
		return nil, err
	}
	for i := range accs {
		if accs[i].ID == ref {
			return &accs[i], nil
		}
	}
	var matches []vault.Account
	for _, a := range accs {
		if strings.EqualFold(strings.TrimSpace(a.Name), ref) {
			matches = append(matches, a)
		}
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("ambiguous account name %q (%d matches); use account ID", ref, len(matches))
	}
	return nil, fmt.Errorf("account %q not found", ref)
}

func resolveCategoryID(v *vault.Vault, budgetID, ref string) (string, string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, "uncategorized") {
		return "", "", nil
	}
	switch ref {
	case vault.CatImmediateIncome, "Immediate Income", "Income: Available This Month":
		return vault.CatImmediateIncome, "Income: Available This Month", nil
	case vault.CatDeferredIncome, "Deferred Income", "Income: Available Next Month":
		return vault.CatDeferredIncome, "Income: Available Next Month", nil
	}
	if strings.EqualFold(ref, "immediate income") || strings.EqualFold(ref, "income: available this month") {
		return vault.CatImmediateIncome, "Income: Available This Month", nil
	}
	if strings.EqualFold(ref, "deferred income") || strings.EqualFold(ref, "income: available next month") {
		return vault.CatDeferredIncome, "Income: Available Next Month", nil
	}

	groups, err := v.ListCategoryGroups(budgetID)
	if err != nil {
		return "", "", err
	}
	for _, g := range groups {
		for _, c := range g.Categories {
			if c.ID == ref {
				return c.ID, c.Name, nil
			}
		}
	}
	type catHit struct {
		id    string
		label string
	}
	var matches []catHit
	for _, g := range groups {
		for _, c := range g.Categories {
			fullColon := g.Name + " : " + c.Name
			fullSlash := g.Name + "/" + c.Name
			if strings.EqualFold(c.Name, ref) || strings.EqualFold(fullColon, ref) || strings.EqualFold(fullSlash, ref) {
				matches = append(matches, catHit{id: c.ID, label: fullColon})
			}
		}
	}
	if len(matches) == 1 {
		return matches[0].id, matches[0].label, nil
	}
	if len(matches) > 1 {
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = fmt.Sprintf("%s (%s)", m.label, m.id)
		}
		return "", "", fmt.Errorf("ambiguous category %q: matches %s; specify 'Group : Category' or category ID", ref, strings.Join(names, ", "))
	}
	return "", "", fmt.Errorf("category %q not found", ref)
}

func resolveMasterCategory(v *vault.Vault, budgetID, ref string) (*vault.MasterCategory, error) {
	ref = strings.TrimSpace(ref)
	groups, err := v.ListCategoryGroups(budgetID)
	if err != nil {
		return nil, err
	}
	for i := range groups {
		if groups[i].ID == ref {
			return &groups[i], nil
		}
	}
	var matches []vault.MasterCategory
	for _, g := range groups {
		if strings.EqualFold(strings.TrimSpace(g.Name), ref) {
			matches = append(matches, g)
		}
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("ambiguous category group %q; use ID", ref)
	}
	return nil, fmt.Errorf("category group %q not found", ref)
}

func resolveAssetClass(view *vault.AssetAllocationView, ref string) (*vault.AssetClassSummary, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errUsage("asset class reference is required")
	}
	for i := range view.Classes {
		if view.Classes[i].ID == ref {
			return &view.Classes[i], nil
		}
	}
	var matches []*vault.AssetClassSummary
	for i := range view.Classes {
		if strings.EqualFold(strings.TrimSpace(view.Classes[i].Name), ref) {
			matches = append(matches, &view.Classes[i])
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("ambiguous asset class %q; use ID", ref)
	}
	return nil, fmt.Errorf("asset class %q not found", ref)
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return errUsage("%v", err)
	}
	return nil
}

func flagProvided(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

// --- Command Handlers ---

func cmdStatus(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	fs := newFlagSet("status")
	month := fs.String("month", "", "YYYY-MM month for budget summary (default: budget latestMonth)")
	if err := parseFlags(fs, args); err != nil {
		return nil, err
	}
	info, err := v.Info()
	if err != nil {
		return nil, err
	}
	dataVer, err := v.DataVersion()
	if err != nil {
		return nil, err
	}
	accs, err := v.ListAccounts(bud.ID)
	if err != nil {
		return nil, err
	}
	rates, err := v.ListFXRates()
	if err != nil {
		return nil, err
	}
	m := strings.TrimSpace(*month)
	if m == "" {
		m = bud.LatestMonth
	}
	if m == "" {
		m = time.Now().Format("2006-01")
	}
	mv, err := v.GetBudgetMonth(bud.ID, m)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"vault":        info,
		"dataVersion":  dataVer,
		"budget":       bud,
		"accountCount": len(accs),
		"fxRateCount":  len(rates),
		"monthSummary": map[string]any{
			"month":           mv.Month,
			"currencyCode":    mv.CurrencyCode,
			"toBeBudgeted":    mv.ToBeBudgeted,
			"totalBudgeted":   mv.TotalBudgeted,
			"totalActivity":   mv.TotalActivity,
			"totalAvailable":  mv.TotalAvailable,
			"onBudgetCash":    mv.OnBudgetCash,
			"trackingBalance": mv.TrackingBalance,
			"netWorth":        mv.NetWorth,
		},
	}, nil
}

func cmdAccounts(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("accounts requires a subcommand: list | create | update")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list":
		return v.ListAccounts(bud.ID)

	case "create":
		fs := newFlagSet("accounts create")
		name := fs.String("name", "", "Account name (required)")
		accType := fs.String("type", "Checking", "Account type (Checking, Savings, CreditCard, Cash, InvestmentAccount, OtherAsset, OtherLiability)")
		ccy := fs.String("currency", bud.CurrencyCode, "Currency code")
		onBudget := fs.Bool("on-budget", true, "On-budget account")
		startBal := fs.String("starting-balance", "0", "Starting balance in native decimal units")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errUsage("accounts create requires --name")
		}
		balMilli, err := parseDecimalToMilli(*startBal)
		if err != nil {
			return nil, err
		}
		return v.CreateAccount(bud.ID, *name, *accType, *ccy, *onBudget, balMilli)

	case "update":
		fs := newFlagSet("accounts update")
		accRef := fs.String("account", "", "Account ID or name (required)")
		name := fs.String("name", "", "New account name")
		accType := fs.String("type", "", "New account type")
		ccy := fs.String("currency", "", "New currency code")
		onBudget := fs.Bool("on-budget", false, "Set on-budget status")
		hidden := fs.Bool("hidden", false, "Set hidden/closed status")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		acc, err := resolveAccount(v, bud.ID, *accRef)
		if err != nil {
			return nil, err
		}
		newName := acc.Name
		if flagProvided(fs, "name") {
			newName = *name
		}
		newType := acc.AccountType
		if flagProvided(fs, "type") {
			newType = *accType
		}
		newCcy := acc.CurrencyCode
		if flagProvided(fs, "currency") {
			newCcy = *ccy
		}
		newOnBud := acc.OnBudget
		if flagProvided(fs, "on-budget") {
			newOnBud = *onBudget
		}
		newHidden := acc.Hidden
		if flagProvided(fs, "hidden") {
			newHidden = *hidden
		}
		if err := v.UpdateAccount(bud.ID, acc.ID, newName, newType, newCcy, newOnBud, newHidden); err != nil {
			return nil, err
		}
		return resolveAccount(v, bud.ID, acc.ID)

	case "reconcile":
		fs := newFlagSet("accounts reconcile")
		accRef := fs.String("account", "", "Account ID or name (required)")
		balStr := fs.String("balance", "", "Target statement balance in account currency (required)")
		stmtDate := fs.String("date", "", "Statement date YYYY-MM-DD (default: today UTC)")
		catRef := fs.String("category", "", "Category ID or name for balance adjustment (required on on-budget accounts when balance differs)")
		memo := fs.String("memo", "", "Optional adjustment memo")
		noAdj := fs.Bool("no-adjustment", false, "Fail instead of creating a Reconciliation Balance Adjustment when balance differs")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*accRef) == "" || strings.TrimSpace(*balStr) == "" {
			return nil, errUsage("accounts reconcile requires --account and --balance")
		}
		acc, err := resolveAccount(v, bud.ID, *accRef)
		if err != nil {
			return nil, err
		}
		balFloat, err := strconv.ParseFloat(strings.TrimSpace(*balStr), 64)
		if err != nil || math.IsNaN(balFloat) || math.IsInf(balFloat, 0) || math.Abs(balFloat) > 1e12 {
			return nil, errUsage("invalid --balance %q", *balStr)
		}
		dp := vault.CurrencyDecimalPlaces(acc.CurrencyCode)
		balMinor := int64(math.Round(balFloat * math.Pow10(dp)))
		catID := ""
		if strings.TrimSpace(*catRef) != "" {
			cid, _, err := resolveCategoryID(v, bud.ID, *catRef)
			if err != nil {
				return nil, err
			}
			catID = cid
		}
		return v.ReconcileAccount(vault.ReconcileAccountRequest{
			BudgetID:              bud.ID,
			AccountID:             acc.ID,
			StatementDate:         strings.TrimSpace(*stmtDate),
			StatementBalanceMinor: balMinor,
			CategoryID:            catID,
			Memo:                  strings.TrimSpace(*memo),
			CreateAdjustment:      !*noAdj,
		})

	default:
		return nil, errUsage("unknown accounts subcommand %q (expected: list | create | update | reconcile)", sub)
	}
}

func cmdTransactions(v *vault.Vault, bud *vault.Budget, args []string, stdin io.Reader) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("transactions requires a subcommand: list | add | update | delete | clear | set-fx | import-json")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list":
		fs := newFlagSet("transactions list")
		accRef := fs.String("account", "", "Filter by account ID or name")
		posRef := fs.String("position", "", "Filter by position ID or 'Account:Asset'")
		assetRef := fs.String("asset", "", "Filter by asset ID or code")
		month := fs.String("month", "", "Filter by YYYY-MM month")
		catRef := fs.String("category", "", "Filter by category ID or name")
		uncat := fs.Bool("uncategorized", false, "Only show uncategorized non-transfer transactions")
		search := fs.String("search", "", "Search payee/memo/category/account")
		limit := fs.Int("limit", 100, "Max results")
		offset := fs.Int("offset", 0, "Offset")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		accountID := ""
		if strings.TrimSpace(*accRef) != "" {
			acc, err := resolveAccount(v, bud.ID, *accRef)
			if err != nil {
				return nil, err
			}
			accountID = acc.ID
		}
		positionID := ""
		if strings.TrimSpace(*posRef) != "" {
			pos, err := resolvePosition(v, bud.ID, *posRef)
			if err != nil {
				return nil, err
			}
			positionID = pos.ID
		}
		assetID := ""
		if strings.TrimSpace(*assetRef) != "" {
			ast, err := resolveAsset(v, bud.ID, *assetRef)
			if err != nil {
				return nil, err
			}
			assetID = ast.ID
		}
		categoryID := ""
		if strings.TrimSpace(*catRef) != "" {
			cid, _, err := resolveCategoryID(v, bud.ID, *catRef)
			if err != nil {
				return nil, err
			}
			categoryID = cid
		}
		monthFilter := strings.TrimSpace(*month)
		if monthFilter != "" && len(monthFilter) != 7 {
			return nil, errUsage("invalid --month %q: expected YYYY-MM", monthFilter)
		}
		if monthFilter == "" && !*uncat && *limit <= 500 {
			return v.ListTransactionsFiltered(vault.TransactionFilterRequest{
				BudgetID:   bud.ID,
				AccountID:  accountID,
				PositionID: positionID,
				AssetID:    assetID,
				Search:     *search,
				CategoryID: categoryID,
				Limit:      *limit,
				Offset:     *offset,
			})
		}
		// Paginate in chunks of 500 so ledgers with >200 transactions are scanned completely
		// (ListTransactions clamps single-page limit > 500 to 200).
		const pageSize = 500
		filtered := make([]vault.Transaction, 0)
		var totalInflow, totalOutflow int64
		summaryCurrency := bud.CurrencyCode
		baseDP := vault.CurrencyDecimalPlaces(bud.CurrencyCode)

		for scanOffset := 0; ; {
			page, err := v.ListTransactionsFiltered(vault.TransactionFilterRequest{
				BudgetID:   bud.ID,
				AccountID:  accountID,
				PositionID: positionID,
				AssetID:    assetID,
				Search:     *search,
				CategoryID: categoryID,
				Limit:      pageSize,
				Offset:     scanOffset,
			})
			if err != nil {
				return nil, err
			}
			if scanOffset == 0 && page.CurrencyCode != "" {
				summaryCurrency = page.CurrencyCode
			}
			if len(page.Transactions) == 0 {
				break
			}
			for _, tx := range page.Transactions {
				if monthFilter != "" && !strings.HasPrefix(tx.Date, monthFilter) {
					continue
				}
				if *uncat && !isUncategorizedTx(tx) {
					continue
				}
				filtered = append(filtered, tx)
				val := tx.Amount
				if accountID == "" && positionID == "" {
					val = vault.MinorToMilli(tx.BaseAmountMinor, baseDP)
				}
				if val > 0 {
					totalInflow += val
				} else if val < 0 {
					totalOutflow += val
				}
			}
			scanOffset += len(page.Transactions)
			if scanOffset >= page.TotalCount {
				break
			}
		}
		totalCount := len(filtered)
		start := *offset
		if start < 0 {
			start = 0
		}
		if start > totalCount {
			start = totalCount
		}
		end := totalCount
		if *limit > 0 && start+*limit < end {
			end = start + *limit
		}
		return &vault.TransactionListResult{
			Transactions: filtered[start:end],
			CurrencyCode: summaryCurrency,
			TotalCount:   totalCount,
			TotalInflow:  totalInflow,
			TotalOutflow: totalOutflow,
		}, nil

	case "add":
		fs := newFlagSet("transactions add")
		accRef := fs.String("account", "", "Account ID or name")
		posRef := fs.String("position", "", "Position ID or 'Account:Asset'")
		date := fs.String("date", time.Now().Format("2006-01-02"), "YYYY-MM-DD date")
		amtStr := fs.String("amount", "", "Signed decimal amount (negative=outflow, positive=inflow)")
		qtyStr := fs.String("qty", "", "Signed decimal quantity/units (for security or explicit position quantity)")
		unitPriceStr := fs.String("unit-price", "", "Unit price in quote currency decimal units (for security tx)")
		payee := fs.String("payee", "", "Payee name")
		catRef := fs.String("category", "", "Category ID or name")
		memo := fs.String("memo", "", "Memo")
		cleared := fs.String("cleared", "Uncleared", "Cleared status (Uncleared, Cleared, Reconciled)")
		flagColor := fs.String("flag", "", "Flag color")
		transferAccRef := fs.String("transfer-account", "", "Target transfer account ID or name")
		transferPosRef := fs.String("transfer-position", "", "Target transfer position ID or 'Account:Asset'")
		transferAmtStr := fs.String("transfer-amount", "", "Signed target transfer decimal amount")
		exRate := fs.Float64("exchange-rate", 0, "Cross-currency transfer exchange rate")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if (strings.TrimSpace(*accRef) == "" && strings.TrimSpace(*posRef) == "") ||
			(strings.TrimSpace(*amtStr) == "" && strings.TrimSpace(*qtyStr) == "") {
			return nil, errUsage("transactions add requires (--account or --position) and (--amount or --qty)")
		}
		var accountID, positionID string
		var posPrec int
		if strings.TrimSpace(*posRef) != "" {
			pos, err := resolvePosition(v, bud.ID, *posRef)
			if err != nil {
				return nil, err
			}
			positionID = pos.ID
			accountID = pos.AccountID
			posPrec = pos.Precision
		} else {
			acc, err := resolveAccount(v, bud.ID, *accRef)
			if err != nil {
				return nil, err
			}
			accountID = acc.ID
			posPrec = acc.DecimalPlaces
		}
		var amtMilli int64
		if strings.TrimSpace(*amtStr) != "" {
			var err error
			amtMilli, err = parseDecimalToMilli(*amtStr)
			if err != nil {
				return nil, err
			}
		}
		var qtyScaledPtr *int64
		if strings.TrimSpace(*qtyStr) != "" {
			q, err := parseDecimalToMinor(*qtyStr, posPrec)
			if err != nil {
				return nil, err
			}
			qtyScaledPtr = &q
		}
		var unitPriceMicros int64
		if strings.TrimSpace(*unitPriceStr) != "" {
			m, err := parseDecimalToMicros(*unitPriceStr)
			if err != nil {
				return nil, err
			}
			unitPriceMicros = m
		}
		catID := ""
		if strings.TrimSpace(*catRef) != "" {
			var err error
			catID, _, err = resolveCategoryID(v, bud.ID, *catRef)
			if err != nil {
				return nil, err
			}
		}
		transferAccID := ""
		if strings.TrimSpace(*transferAccRef) != "" {
			tAcc, err := resolveAccount(v, bud.ID, *transferAccRef)
			if err != nil {
				return nil, err
			}
			transferAccID = tAcc.ID
		}
		transferPosID := ""
		if strings.TrimSpace(*transferPosRef) != "" {
			tPos, err := resolvePosition(v, bud.ID, *transferPosRef)
			if err != nil {
				return nil, err
			}
			transferPosID = tPos.ID
			transferAccID = tPos.AccountID
		}
		var transferAmtMilli int64
		if strings.TrimSpace(*transferAmtStr) != "" {
			var err error
			transferAmtMilli, err = parseDecimalToMilli(*transferAmtStr)
			if err != nil {
				return nil, err
			}
		}
		return v.SaveTransaction(vault.SaveTransactionRequest{
			BudgetID:           bud.ID,
			AccountID:          accountID,
			PositionID:         positionID,
			Date:               strings.TrimSpace(*date),
			Amount:             amtMilli,
			QuantityScaled:     qtyScaledPtr,
			UnitPriceMicros:    unitPriceMicros,
			PayeeName:          strings.TrimSpace(*payee),
			CategoryID:         catID,
			Memo:               strings.TrimSpace(*memo),
			Cleared:            strings.TrimSpace(*cleared),
			Flag:               strings.TrimSpace(*flagColor),
			TransferAccountID:  transferAccID,
			TransferPositionID: transferPosID,
			TransferAmount:     transferAmtMilli,
			ExchangeRate:       *exRate,
		})

	case "update":
		fs := newFlagSet("transactions update")
		txID := fs.String("id", "", "Transaction ID (required)")
		accRef := fs.String("account", "", "Account ID or name")
		posRef := fs.String("position", "", "Position ID or 'Account:Asset'")
		date := fs.String("date", "", "YYYY-MM-DD date")
		amtStr := fs.String("amount", "", "Signed decimal amount")
		qtyStr := fs.String("qty", "", "Signed decimal quantity/units")
		unitPriceStr := fs.String("unit-price", "", "Unit price in quote currency decimal units")
		payee := fs.String("payee", "", "Payee name")
		catRef := fs.String("category", "", "Category ID or name")
		memo := fs.String("memo", "", "Memo")
		cleared := fs.String("cleared", "", "Cleared status")
		flagColor := fs.String("flag", "", "Flag color")
		transferAccRef := fs.String("transfer-account", "", "Target transfer account ID or name")
		transferPosRef := fs.String("transfer-position", "", "Target transfer position ID or 'Account:Asset'")
		transferAmtStr := fs.String("transfer-amount", "", "Signed target transfer decimal amount")
		exRate := fs.Float64("exchange-rate", 0, "Cross-currency transfer exchange rate")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*txID) == "" {
			return nil, errUsage("transactions update requires --id")
		}
		existing, err := findTransactionByID(v, bud.ID, strings.TrimSpace(*txID))
		if err != nil {
			return nil, err
		}
		req := vault.SaveTransactionRequest{
			ID:                 existing.ID,
			BudgetID:           bud.ID,
			AccountID:          existing.AccountID,
			PositionID:         existing.PositionID,
			Date:               existing.Date,
			Amount:             existing.Amount,
			UnitPriceMicros:    existing.UnitPriceMicros,
			PayeeName:          existing.PayeeName,
			CategoryID:         existing.CategoryID,
			Memo:               existing.Memo,
			Cleared:            existing.Cleared,
			Flag:               existing.Flag,
			TransferAccountID:  existing.TransferAccountID,
			TransferPositionID: existing.TransferPositionID,
			ExchangeRate:       existing.ExchangeRate,
			TransferAmount:     existing.TransferAmount,
			SubTransactions:    existing.SubTransactions,
		}
		posPrec := existing.AssetPrecision
		if existing.AssetKind == vault.AssetKindSecurity {
			q := existing.QuantityScaled
			req.QuantityScaled = &q
		}
		if flagProvided(fs, "account") {
			acc, err := resolveAccount(v, bud.ID, *accRef)
			if err != nil {
				return nil, err
			}
			req.AccountID = acc.ID
			req.PositionID = ""
		}
		if flagProvided(fs, "position") {
			pos, err := resolvePosition(v, bud.ID, *posRef)
			if err != nil {
				return nil, err
			}
			req.PositionID = pos.ID
			req.AccountID = pos.AccountID
			posPrec = pos.Precision
		}
		if flagProvided(fs, "date") {
			req.Date = strings.TrimSpace(*date)
		}
		if flagProvided(fs, "amount") {
			amt, err := parseDecimalToMilli(*amtStr)
			if err != nil {
				return nil, err
			}
			req.Amount = amt
		}
		if flagProvided(fs, "qty") {
			q, err := parseDecimalToMinor(*qtyStr, posPrec)
			if err != nil {
				return nil, err
			}
			req.QuantityScaled = &q
		}
		if flagProvided(fs, "unit-price") {
			m, err := parseDecimalToMicros(*unitPriceStr)
			if err != nil {
				return nil, err
			}
			req.UnitPriceMicros = m
		}
		if flagProvided(fs, "payee") {
			req.PayeeName = strings.TrimSpace(*payee)
		}
		if flagProvided(fs, "category") {
			cid, _, err := resolveCategoryID(v, bud.ID, *catRef)
			if err != nil {
				return nil, err
			}
			req.CategoryID = cid
		}
		if flagProvided(fs, "memo") {
			req.Memo = strings.TrimSpace(*memo)
		}
		if flagProvided(fs, "cleared") {
			req.Cleared = strings.TrimSpace(*cleared)
		}
		if flagProvided(fs, "flag") {
			req.Flag = strings.TrimSpace(*flagColor)
		}
		if flagProvided(fs, "transfer-account") {
			if strings.TrimSpace(*transferAccRef) == "" {
				req.TransferAccountID = ""
				req.TransferPositionID = ""
			} else {
				tAcc, err := resolveAccount(v, bud.ID, *transferAccRef)
				if err != nil {
					return nil, err
				}
				req.TransferAccountID = tAcc.ID
				req.TransferPositionID = ""
			}
		}
		if flagProvided(fs, "transfer-position") {
			if strings.TrimSpace(*transferPosRef) == "" {
				req.TransferPositionID = ""
				req.TransferAccountID = ""
			} else {
				tPos, err := resolvePosition(v, bud.ID, *transferPosRef)
				if err != nil {
					return nil, err
				}
				req.TransferPositionID = tPos.ID
				req.TransferAccountID = tPos.AccountID
			}
		}
		if flagProvided(fs, "transfer-amount") {
			tAmt, err := parseDecimalToMilli(*transferAmtStr)
			if err != nil {
				return nil, err
			}
			req.TransferAmount = tAmt
		}
		if flagProvided(fs, "exchange-rate") {
			req.ExchangeRate = *exRate
		}
		return v.SaveTransaction(req)

	case "trade":
		return cmdTxTrade(v, bud, subArgs)

	case "delete":
		fs := newFlagSet("transactions delete")
		txID := fs.String("id", "", "Transaction ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*txID) == "" {
			return nil, errUsage("transactions delete requires --id")
		}
		if err := v.DeleteTransaction(bud.ID, strings.TrimSpace(*txID)); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": strings.TrimSpace(*txID)}, nil

	case "clear":
		fs := newFlagSet("transactions clear")
		txID := fs.String("id", "", "Transaction ID (required)")
		status := fs.String("status", "", "Explicit status (Uncleared|Cleared|Reconciled); omit to toggle")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		id := strings.TrimSpace(*txID)
		if id == "" {
			return nil, errUsage("transactions clear requires --id")
		}
		want := strings.TrimSpace(*status)
		if want == "" {
			next, err := v.ToggleCleared(bud.ID, id)
			if err != nil {
				return nil, err
			}
			return map[string]any{"id": id, "cleared": next}, nil
		}
		if want != "Uncleared" && want != "Cleared" && want != "Reconciled" {
			return nil, errUsage("invalid --status %q: expected Uncleared, Cleared, or Reconciled", want)
		}
		existing, err := findTransactionByID(v, bud.ID, id)
		if err != nil {
			return nil, err
		}
		cur := existing.Cleared
		for i := 0; i < 3 && cur != want; i++ {
			cur, err = v.ToggleCleared(bud.ID, id)
			if err != nil {
				return nil, err
			}
		}
		return map[string]any{"id": id, "cleared": cur}, nil

	case "set-fx":
		fs := newFlagSet("transactions set-fx")
		txID := fs.String("id", "", "Transaction ID (required)")
		rate := fs.Float64("rate", 0, "Frozen FX rate (1 accountCurrency = rate baseCurrency) (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*txID) == "" || !flagProvided(fs, "rate") {
			return nil, errUsage("transactions set-fx requires --id and --rate")
		}
		if err := v.UpdateTransactionFXRate(strings.TrimSpace(*txID), *rate); err != nil {
			return nil, err
		}
		return findTransactionByID(v, bud.ID, strings.TrimSpace(*txID))

	case "bulk-update":
		return cmdTxBulkUpdate(v, bud, subArgs)

	case "bulk-delete":
		return cmdTxBulkDelete(v, bud, subArgs)

	case "matches":
		return cmdTxMatches(v, bud, subArgs)

	case "approve-match":
		return cmdTxApproveMatch(v, bud, subArgs)

	case "reject-match":
		return cmdTxRejectMatch(v, bud, subArgs)

	case "import-json":
		if len(subArgs) < 1 {
			return nil, errUsage("transactions import-json requires <file|->")
		}
		src := subArgs[0]
		var raw []byte
		var err error
		if src == "-" {
			raw, err = io.ReadAll(io.LimitReader(stdin, 32*1024*1024))
		} else {
			raw, err = os.ReadFile(src)
		}
		if err != nil {
			return nil, fmt.Errorf("read import-json %q: %w", src, err)
		}
		return importTransactionsJSON(v, bud, raw)

	default:
		return nil, errUsage("unknown transactions subcommand %q", sub)
	}
}

type importTxItem struct {
	Account         string          `json:"account"`
	AccountID       string          `json:"accountId"`
	Date            string          `json:"date"`
	Amount          json.RawMessage `json:"amount"`
	Payee           string          `json:"payee"`
	PayeeName       string          `json:"payeeName"`
	Category        string          `json:"category"`
	CategoryID      string          `json:"categoryId"`
	Memo            string          `json:"memo"`
	Cleared         string          `json:"cleared"`
	Flag            string          `json:"flag"`
	TransferAccount string          `json:"transferAccount"`
	TransferAmount  json.RawMessage `json:"transferAmount"`
	ExchangeRate    float64         `json:"exchangeRate"`
}

func parseJSONDecimalToMilli(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, nil
	}
	var asStr string
	if json.Unmarshal(raw, &asStr) == nil {
		return parseDecimalToMilli(asStr)
	}
	var asNum float64
	if err := json.Unmarshal(raw, &asNum); err != nil || math.IsNaN(asNum) || math.IsInf(asNum, 0) {
		return 0, errUsage("invalid JSON amount %s", s)
	}
	return int64(math.Round(asNum * 1000.0)), nil
}

func importTransactionsJSON(v *vault.Vault, bud *vault.Budget, raw []byte) (any, error) {
	var items []importTxItem
	if err := json.Unmarshal(raw, &items); err != nil {
		var wrapper struct {
			Transactions []importTxItem `json:"transactions"`
		}
		if err2 := json.Unmarshal(raw, &wrapper); err2 != nil || len(wrapper.Transactions) == 0 {
			return nil, errUsage("invalid JSON payload (expected array of transaction objects): %v", err)
		}
		items = wrapper.Transactions
	}
	saved := make([]*vault.Transaction, 0, len(items))
	for i, it := range items {
		accRef := strings.TrimSpace(it.Account)
		if accRef == "" {
			accRef = strings.TrimSpace(it.AccountID)
		}
		acc, err := resolveAccount(v, bud.ID, accRef)
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		amtMilli, err := parseJSONDecimalToMilli(it.Amount)
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		catRef := strings.TrimSpace(it.Category)
		if catRef == "" {
			catRef = strings.TrimSpace(it.CategoryID)
		}
		catID := ""
		if catRef != "" {
			catID, _, err = resolveCategoryID(v, bud.ID, catRef)
			if err != nil {
				return nil, fmt.Errorf("item[%d]: %w", i, err)
			}
		}
		transferAccID := ""
		if strings.TrimSpace(it.TransferAccount) != "" {
			tAcc, err := resolveAccount(v, bud.ID, it.TransferAccount)
			if err != nil {
				return nil, fmt.Errorf("item[%d]: %w", i, err)
			}
			transferAccID = tAcc.ID
		}
		tAmtMilli, err := parseJSONDecimalToMilli(it.TransferAmount)
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		payeeName := strings.TrimSpace(it.Payee)
		if payeeName == "" {
			payeeName = strings.TrimSpace(it.PayeeName)
		}
		tx, err := v.SaveTransaction(vault.SaveTransactionRequest{
			BudgetID:          bud.ID,
			AccountID:         acc.ID,
			Date:              strings.TrimSpace(it.Date),
			Amount:            amtMilli,
			PayeeName:         payeeName,
			CategoryID:        catID,
			Memo:              strings.TrimSpace(it.Memo),
			Cleared:           strings.TrimSpace(it.Cleared),
			Flag:              strings.TrimSpace(it.Flag),
			TransferAccountID: transferAccID,
			TransferAmount:    tAmtMilli,
			ExchangeRate:      it.ExchangeRate,
		})
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		saved = append(saved, tx)
	}
	return map[string]any{
		"imported":     len(saved),
		"transactions": saved,
	}, nil
}

func isUncategorizedTx(tx vault.Transaction) bool {
	if tx.CategoryID == "" && tx.TransferAccountID == "" {
		return true
	}
	if tx.CategoryID == vault.CatSplit {
		for _, st := range tx.SubTransactions {
			if st.CategoryID == "" && st.TransferAccountID == "" {
				return true
			}
		}
	}
	return false
}

func findTransactionByID(v *vault.Vault, budgetID, txID string) (*vault.Transaction, error) {
	return v.GetTransaction(budgetID, txID)
}

func cmdCategories(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("categories requires a subcommand: list | create | merge | move | reorder-master | hide | set-savings")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list":
		return v.ListCategoryGroups(bud.ID)

	case "create":
		fs := newFlagSet("categories create")
		name := fs.String("name", "", "Category or group name (required)")
		groupRef := fs.String("group", "", "Master category ID or name (omit to create a new master category group)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*name) == "" {
			return nil, errUsage("categories create requires --name")
		}
		if strings.TrimSpace(*groupRef) == "" {
			return v.CreateMasterCategory(bud.ID, *name)
		}
		mc, err := resolveMasterCategory(v, bud.ID, *groupRef)
		if err != nil {
			return nil, err
		}
		return v.CreateCategory(bud.ID, mc.ID, *name)

	case "merge":
		fs := newFlagSet("categories merge")
		srcRef := fs.String("source", "", "Source category ID or name (required)")
		dstRef := fs.String("target", "", "Target category ID or name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		srcID, srcName, err := resolveCategoryID(v, bud.ID, *srcRef)
		if err != nil || srcID == "" {
			if err != nil {
				return nil, err
			}
			return nil, errUsage("categories merge requires valid --source")
		}
		dstID, dstName, err := resolveCategoryID(v, bud.ID, *dstRef)
		if err != nil || dstID == "" {
			if err != nil {
				return nil, err
			}
			return nil, errUsage("categories merge requires valid --target")
		}
		if err := v.MergeCategories(bud.ID, srcID, dstID); err != nil {
			return nil, err
		}
		return map[string]any{"mergedSourceId": srcID, "mergedSourceName": srcName, "targetId": dstID, "targetName": dstName}, nil

	case "move":
		fs := newFlagSet("categories move")
		catRef := fs.String("category", "", "Category ID or name (required)")
		idRef := fs.String("id", "", "Alias for --category")
		masterRef := fs.String("master", "", "Target master category ID or name (required)")
		groupRef := fs.String("group", "", "Alias for --master")
		indexFlag := fs.Int("index", -1, "Optional 0-based target index within the master category (default: append to end)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		cRef := strings.TrimSpace(*catRef)
		if cRef == "" {
			cRef = strings.TrimSpace(*idRef)
		}
		mRef := strings.TrimSpace(*masterRef)
		if mRef == "" {
			mRef = strings.TrimSpace(*groupRef)
		}
		catID, catLabel, err := resolveCategoryID(v, bud.ID, cRef)
		if err != nil || catID == "" {
			if err != nil {
				return nil, err
			}
			return nil, errUsage("categories move requires valid --category")
		}
		mc, err := resolveMasterCategory(v, bud.ID, mRef)
		if err != nil {
			return nil, err
		}
		targetIdx := *indexFlag
		if targetIdx < 0 {
			targetIdx = math.MaxInt32
		}
		if err := v.MoveCategory(bud.ID, catID, mc.ID, targetIdx); err != nil {
			return nil, err
		}
		return map[string]any{
			"categoryId":           catID,
			"categoryName":         catLabel,
			"targetMasterId":       mc.ID,
			"targetMasterCategory": mc.Name,
			"targetIndex":          *indexFlag,
		}, nil

	case "reorder-master":
		fs := newFlagSet("categories reorder-master")
		masterRef := fs.String("master", "", "Master category ID or name (required)")
		groupRef := fs.String("group", "", "Alias for --master")
		indexFlag := fs.Int("index", -1, "0-based target index (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		mRef := strings.TrimSpace(*masterRef)
		if mRef == "" {
			mRef = strings.TrimSpace(*groupRef)
		}
		if mRef == "" || *indexFlag < 0 {
			return nil, errUsage("categories reorder-master requires --master and --index >= 0")
		}
		mc, err := resolveMasterCategory(v, bud.ID, mRef)
		if err != nil {
			return nil, err
		}
		if err := v.ReorderMasterCategory(bud.ID, mc.ID, *indexFlag); err != nil {
			return nil, err
		}
		return map[string]any{
			"masterId":    mc.ID,
			"masterName":  mc.Name,
			"targetIndex": *indexFlag,
		}, nil

	case "hide":
		fs := newFlagSet("categories hide")
		catRef := fs.String("category", "", "Category ID or name")
		idRef := fs.String("id", "", "Alias for --category")
		masterRef := fs.String("master", "", "Master category ID or name (hide/unhide an entire group)")
		hiddenFlag := fs.Bool("hidden", true, "Set hidden state (true|false)")
		unhide := fs.Bool("unhide", false, "Unhide instead of hiding")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		hidden := *hiddenFlag
		if *unhide {
			hidden = false
		}
		if strings.TrimSpace(*masterRef) != "" {
			mc, err := resolveMasterCategory(v, bud.ID, *masterRef)
			if err != nil {
				return nil, err
			}
			if err := v.UpdateMasterCategory(bud.ID, mc.ID, mc.Name, hidden); err != nil {
				return nil, err
			}
			return map[string]any{"masterCategoryId": mc.ID, "name": mc.Name, "hidden": hidden}, nil
		}
		ref := strings.TrimSpace(*catRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		catID, _, err := resolveCategoryID(v, bud.ID, ref)
		if err != nil || catID == "" {
			if err != nil {
				return nil, err
			}
			return nil, errUsage("categories hide requires valid --category, --id, or --master")
		}
		groups, err := v.ListCategoryGroups(bud.ID)
		if err != nil {
			return nil, err
		}
		var curName string
		for _, g := range groups {
			for _, c := range g.Categories {
				if c.ID == catID {
					curName = c.Name
				}
			}
		}
		if curName == "" {
			return nil, fmt.Errorf("category %q not found", catID)
		}
		if err := v.UpdateCategory(bud.ID, catID, curName, hidden); err != nil {
			return nil, err
		}
		return map[string]any{"id": catID, "name": curName, "hidden": hidden}, nil

	case "set-savings", "savings":
		fs := newFlagSet("categories set-savings")
		catRef := fs.String("category", "", "Category ID or name (required)")
		idRef := fs.String("id", "", "Alias for --category")
		savingsFlag := fs.Bool("savings", true, "Mark category as Savings / Investing (excluded from Expenses in Analytics)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(*catRef)
		if ref == "" {
			ref = strings.TrimSpace(*idRef)
		}
		catID, catLabel, err := resolveCategoryID(v, bud.ID, ref)
		if err != nil || catID == "" {
			if err != nil {
				return nil, err
			}
			return nil, errUsage("categories set-savings requires valid --category")
		}
		if err := v.SetCategorySavings(bud.ID, catID, *savingsFlag); err != nil {
			return nil, err
		}
		return map[string]any{
			"categoryId":   catID,
			"categoryName": catLabel,
			"isSavings":    *savingsFlag,
		}, nil

	default:
		return nil, errUsage("unknown categories subcommand %q", sub)
	}
}

func cmdBudget(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("budget requires a subcommand: show | set | zero-out")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "show":
		fs := newFlagSet("budget show")
		month := fs.String("month", time.Now().Format("2006-01"), "YYYY-MM month")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		return v.GetBudgetMonth(bud.ID, strings.TrimSpace(*month))

	case "set":
		fs := newFlagSet("budget set")
		month := fs.String("month", time.Now().Format("2006-01"), "YYYY-MM month")
		catRef := fs.String("category", "", "Category ID or name (required)")
		amtStr := fs.String("amount", "", "Exact budgeted decimal amount")
		deltaStr := fs.String("delta", "", "Relative budgeted decimal delta")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		hasAmt := flagProvided(fs, "amount")
		hasDelta := flagProvided(fs, "delta")
		if strings.TrimSpace(*catRef) == "" || (hasAmt == hasDelta) {
			return nil, errUsage("budget set requires --category and exactly one of --amount or --delta")
		}
		catID, _, err := resolveCategoryID(v, bud.ID, *catRef)
		if err != nil || catID == "" {
			if err != nil {
				return nil, err
			}
			return nil, errUsage("budget set requires a valid budget category")
		}
		m := strings.TrimSpace(*month)
		var targetMilli int64
		if hasAmt {
			targetMilli, err = parseDecimalToMilli(*amtStr)
			if err != nil {
				return nil, err
			}
		} else {
			deltaMilli, err := parseDecimalToMilli(*deltaStr)
			if err != nil {
				return nil, err
			}
			mv, err := v.GetBudgetMonth(bud.ID, m)
			if err != nil {
				return nil, err
			}
			var curBud int64
			for _, g := range mv.Groups {
				for _, c := range g.Categories {
					if c.CategoryID == catID {
						curBud = c.Budgeted
					}
				}
			}
			targetMilli = curBud + deltaMilli
		}
		if err := v.SetCategoryBudget(bud.ID, m, catID, targetMilli); err != nil {
			return nil, err
		}
		mv, err := v.GetBudgetMonth(bud.ID, m)
		if err != nil {
			return nil, err
		}
		var updated *vault.CategoryBudgetRow
		for _, g := range mv.Groups {
			for i := range g.Categories {
				if g.Categories[i].CategoryID == catID {
					row := g.Categories[i]
					updated = &row
				}
			}
		}
		return map[string]any{
			"month":        m,
			"currencyCode": mv.CurrencyCode,
			"category":     updated,
			"toBeBudgeted": mv.ToBeBudgeted,
		}, nil

	case "zero-out":
		fs := newFlagSet("budget zero-out")
		month := fs.String("month", time.Now().Format("2006-01"), "YYYY-MM month")
		mode := fs.String("mode", "budgeted", "Zero mode: budgeted (set budgeted=0) or available (adjust budgeted so available=0)")
		dryRun := fs.Bool("dry-run", false, "Preview changes without modifying the vault")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		m := strings.TrimSpace(*month)
		normMode := strings.ToLower(strings.TrimSpace(*mode))
		if normMode != "budgeted" && normMode != "available" {
			return nil, errUsage("invalid --mode %q: expected budgeted or available", *mode)
		}
		mv, err := v.GetBudgetMonth(bud.ID, m)
		if err != nil {
			return nil, err
		}
		type zeroChange struct {
			CategoryID   string `json:"categoryId"`
			CategoryName string `json:"categoryName"`
			OldBudgeted  int64  `json:"oldBudgeted"`
			NewBudgeted  int64  `json:"newBudgeted"`
			OldAvailable int64  `json:"oldAvailable"`
		}
		changes := make([]zeroChange, 0)
		for _, g := range mv.Groups {
			for _, c := range g.Categories {
				var newBud int64
				if normMode == "budgeted" {
					if c.Budgeted == 0 {
						continue
					}
					newBud = 0
				} else {
					if c.Available == 0 {
						continue
					}
					newBud = c.Budgeted - c.Available
				}
				changes = append(changes, zeroChange{
					CategoryID:   c.CategoryID,
					CategoryName: c.Name,
					OldBudgeted:  c.Budgeted,
					NewBudgeted:  newBud,
					OldAvailable: c.Available,
				})
				if !*dryRun {
					if err := v.SetCategoryBudget(bud.ID, m, c.CategoryID, newBud); err != nil {
						return nil, err
					}
				}
			}
		}
		afterTBB := mv.ToBeBudgeted
		if !*dryRun && len(changes) > 0 {
			if afterMV, err := v.GetBudgetMonth(bud.ID, m); err == nil {
				afterTBB = afterMV.ToBeBudgeted
			}
		}
		return map[string]any{
			"month":            m,
			"mode":             normMode,
			"dryRun":           *dryRun,
			"changedCount":     len(changes),
			"changes":          changes,
			"toBeBudgetedPre":  mv.ToBeBudgeted,
			"toBeBudgetedPost": afterTBB,
		}, nil

	case "set-autofill":
		return cmdBudgetSetAutofill(v, bud, subArgs)

	case "auto":
		return cmdBudgetAuto(v, bud, subArgs)

	case "rename":
		fs := newFlagSet("budget rename")
		newName := fs.String("name", "", "New budget name (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*newName) == "" {
			return nil, errUsage("budget rename requires --name <new-name>")
		}
		return v.RenameBudget(bud.ID, *newName)

	default:
		return nil, errUsage("unknown budget subcommand %q", sub)
	}
}

func cmdAllocation(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("allocation requires a subcommand: show | set-holding | delete-holding | set-targets")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "show":
		fs := newFlagSet("allocation show")
		newCashStr := fs.String("new-cash", "0", "Optional new cash to invest in base currency decimal units")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		baseDP := vault.CurrencyDecimalPlaces(bud.CurrencyCode)
		newCashMinor, err := parseDecimalToMinor(*newCashStr, baseDP)
		if err != nil {
			return nil, err
		}
		return v.GetAssetAllocation(bud.ID, newCashMinor)

	case "link-category":
		return cmdAllocationLinkCategory(v, bud, subArgs)

	case "set-holding":
		fs := newFlagSet("allocation set-holding")
		id := fs.String("id", "", "Existing holding ID to update (omit to create)")
		accRef := fs.String("account", "", "Account ID or name")
		name := fs.String("name", "", "Holding name")
		ticker := fs.String("ticker", "", "Ticker symbol")
		clsRef := fs.String("asset-class", "", "Asset class ID or name")
		ccy := fs.String("currency", "", "Holding currency code")
		units := fs.Float64("units", 0, "Units / share count")
		unitPriceStr := fs.String("unit-price", "", "Price per unit in holding currency decimal units")
		valStr := fs.String("value", "", "Manual total value in holding currency decimal units")
		syncBal := fs.Bool("sync-balance", false, "Sync 100% of linked account live balance (alias of --mode account_balance)")
		notes := fs.String("notes", "", "Notes")
		modeFlag := fs.String("mode", "", "Valuation mode: manual | live_ticker | price_plugin | account_balance | category_available")
		pluginRef := fs.String("plugin", "", "Price fetcher ID or name (price_plugin mode)")
		paramsJSON := fs.String("params", "", "Price fetcher params as a JSON object (price_plugin mode)")
		catRef := fs.String("category", "", "Budget category ID or name (category_available mode)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}

		view, err := v.GetAssetAllocation(bud.ID, 0)
		if err != nil {
			return nil, err
		}

		// If updating by ID, seed defaults from existing holding so partial updates (e.g. only --units/--unit-price) work cleanly.
		var (
			effAccID    string
			effName     string
			effTicker   string
			effClsID    string
			effCcy      string
			effValMinor int64
			effUnits    float64
			effMicros   int64
			effSyncBal  bool
			effNotes    string
			effMode     string
			effPlugin   string
			effParams   string
			effCategory string
		)
		editID := strings.TrimSpace(*id)
		if editID != "" {
			var found *vault.InvestmentHolding
			for _, c := range view.Classes {
				for i := range c.Holdings {
					if c.Holdings[i].ID == editID {
						h := c.Holdings[i]
						found = &h
						break
					}
				}
			}
			if found == nil {
				return nil, fmt.Errorf("holding %q not found", editID)
			}
			effAccID = found.AccountID
			effName = found.Name
			effTicker = found.Ticker
			effClsID = found.AssetClassID
			effCcy = found.CurrencyCode
			effValMinor = found.ValueMinor
			effUnits = found.Units
			effMicros = found.UnitPriceMicros
			effSyncBal = found.UseAccountBalance
			effNotes = found.Notes
			effMode = found.ValuationMode
			effPlugin = found.PricePluginID
			effParams = found.PriceParamsJSON
			effCategory = found.CategoryID
		}

		if flagProvided(fs, "account") {
			if strings.TrimSpace(*accRef) == "" {
				effAccID = ""
			} else {
				acc, err := resolveAccount(v, bud.ID, *accRef)
				if err != nil {
					return nil, err
				}
				effAccID = acc.ID
				if !flagProvided(fs, "currency") && effCcy == "" {
					effCcy = acc.CurrencyCode
				}
			}
		}
		if flagProvided(fs, "name") {
			effName = strings.TrimSpace(*name)
		}
		if flagProvided(fs, "ticker") {
			effTicker = strings.TrimSpace(*ticker)
		}
		if flagProvided(fs, "asset-class") {
			cls, err := resolveAssetClass(view, *clsRef)
			if err != nil {
				return nil, err
			}
			effClsID = cls.ID
		}
		if flagProvided(fs, "currency") {
			effCcy = strings.TrimSpace(*ccy)
		}
		if effCcy == "" {
			effCcy = bud.CurrencyCode
		}
		ccyDP := vault.CurrencyDecimalPlaces(effCcy)
		if flagProvided(fs, "units") {
			effUnits = *units
		}
		if flagProvided(fs, "unit-price") {
			up, err := parseDecimalToMicros(*unitPriceStr)
			if err != nil {
				return nil, err
			}
			effMicros = up
		}
		if flagProvided(fs, "value") {
			vm, err := parseDecimalToMinor(*valStr, ccyDP)
			if err != nil {
				return nil, err
			}
			effValMinor = vm
		}
		if flagProvided(fs, "sync-balance") {
			effSyncBal = *syncBal
		}
		if flagProvided(fs, "notes") {
			effNotes = strings.TrimSpace(*notes)
		}

		if flagProvided(fs, "mode") {
			effMode = strings.TrimSpace(*modeFlag)
		}
		if flagProvided(fs, "params") {
			effParams = strings.TrimSpace(*paramsJSON)
		}
		if flagProvided(fs, "plugin") {
			if strings.TrimSpace(*pluginRef) == "" {
				effPlugin = ""
			} else {
				fetchers, err := v.ListPriceFetchers(bud.ID)
				if err != nil {
					return nil, err
				}
				effPlugin = ""
				for _, f := range fetchers {
					if f.ID == strings.TrimSpace(*pluginRef) || strings.EqualFold(f.Name, strings.TrimSpace(*pluginRef)) {
						effPlugin = f.ID
						break
					}
				}
				if effPlugin == "" {
					return nil, fmt.Errorf("price fetcher %q not found", *pluginRef)
				}
			}
		}
		if flagProvided(fs, "category") {
			if strings.TrimSpace(*catRef) == "" {
				effCategory = ""
			} else {
				cid, _, err := resolveCategoryID(v, bud.ID, *catRef)
				if err != nil {
					return nil, err
				}
				effCategory = cid
			}
		}
		if effName == "" || effClsID == "" {
			return nil, errUsage("allocation set-holding requires --name and --asset-class")
		}
		if effMode == "" && effSyncBal {
			effMode = vault.ValuationAccountBalance
		}
		return v.SaveInvestmentHoldingReq(vault.SaveInvestmentHoldingRequest{
			BudgetID: bud.ID, ID: editID, AccountID: effAccID, Name: effName, Ticker: effTicker,
			AssetClassID: effClsID, CurrencyCode: effCcy, ValueMinor: effValMinor, Units: effUnits,
			UnitPriceMicros: effMicros, ValuationMode: effMode, PricePluginID: effPlugin,
			PriceParamsJSON: effParams, CategoryID: effCategory, Notes: effNotes,
			UseAccountBalance: effSyncBal,
		})

	case "refresh-prices":
		return cmdAllocationRefreshPrices(v, bud, subArgs)

	case "set-account-mode":
		fs := newFlagSet("allocation set-account-mode")
		accRef := fs.String("account", "", "Account ID or name (required)")
		mode := fs.String("mode", "", "holdings_valued | ledger_remainder (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*accRef) == "" || strings.TrimSpace(*mode) == "" {
			return nil, errUsage("allocation set-account-mode requires --account and --mode")
		}
		acc, err := resolveAccount(v, bud.ID, *accRef)
		if err != nil {
			return nil, err
		}
		if err := v.SetAccountAllocationMode(bud.ID, acc.ID, *mode); err != nil {
			return nil, err
		}
		return map[string]any{"accountId": acc.ID, "allocationMode": strings.ToLower(strings.TrimSpace(*mode))}, nil

	case "delete-holding":
		fs := newFlagSet("allocation delete-holding")
		id := fs.String("id", "", "Holding ID (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*id) == "" {
			return nil, errUsage("allocation delete-holding requires --id")
		}
		if err := v.DeleteInvestmentHolding(bud.ID, strings.TrimSpace(*id)); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": strings.TrimSpace(*id)}, nil

	case "set-targets":
		fs := newFlagSet("allocation set-targets")
		age := fs.Int("age", 0, "User age")
		rule := fs.String("rule", "", "Age rule: custom | formula | 110-age | 100-age | 120-age")
		var targetPairs stringSliceFlag
		var formulaPairs stringSliceFlag
		fs.Var(&targetPairs, "target", "Repeatable '<classId|name>=<pct>' (e.g. 'Global Equities=70')")
		fs.Var(&formulaPairs, "formula", "Repeatable '<classId|name>=<expr>' (e.g. 'Global Equities=110 - age', blank to auto-split)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}

		view, err := v.GetAssetAllocation(bud.ID, 0)
		if err != nil {
			return nil, err
		}
		effAge := view.UserAge
		if flagProvided(fs, "age") {
			effAge = *age
		}
		effRule := view.AgeRule
		if flagProvided(fs, "rule") {
			effRule = strings.TrimSpace(*rule)
		}

		targets := make(map[string]int64)
		for _, pair := range targetPairs {
			k, val, ok := strings.Cut(pair, "=")
			if !ok {
				return nil, errUsage("invalid --target %q: expected '<class>=<pct>'", pair)
			}
			cls, err := resolveAssetClass(view, k)
			if err != nil {
				return nil, err
			}
			pct, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
			if err != nil || math.IsNaN(pct) || math.IsInf(pct, 0) {
				return nil, errUsage("invalid percentage %q in --target", val)
			}
			targets[cls.ID] = int64(math.Round(pct * 100.0))
		}

		formulas := make(map[string]string)
		for _, pair := range formulaPairs {
			k, expr, ok := strings.Cut(pair, "=")
			if !ok {
				return nil, errUsage("invalid --formula %q: expected '<class>=<expr>'", pair)
			}
			cls, err := resolveAssetClass(view, k)
			if err != nil {
				return nil, err
			}
			formulas[cls.ID] = strings.TrimSpace(expr)
		}

		if err := v.SaveAllocationTargets(bud.ID, effAge, effRule, targets, formulas); err != nil {
			return nil, err
		}
		return v.GetAssetAllocation(bud.ID, 0)

	default:
		return nil, errUsage("unknown allocation subcommand %q", sub)
	}
}

func cmdFX(v *vault.Vault, bud *vault.Budget, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errUsage("fx requires a subcommand: list | refresh | set | set-base | add | remove")
	}
	sub := strings.ToLower(args[0])
	subArgs := args[1:]

	switch sub {
	case "list":
		return v.ListFXRates()

	case "refresh":
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return v.RefreshLiveFXRates(ctx)

	case "set":
		fs := newFlagSet("fx set")
		ccy := fs.String("currency", "", "ISO 4217 currency code (required)")
		rate := fs.Float64("rate", 0, "Rate to base currency (1 currency = rate base) (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*ccy) == "" || !flagProvided(fs, "rate") {
			return nil, errUsage("fx set requires --currency and --rate")
		}
		if err := v.SetFXRate(*ccy, *rate); err != nil {
			return nil, err
		}
		return v.ListFXRates()

	case "set-base":
		fs := newFlagSet("fx set-base")
		ccy := fs.String("currency", "", "New Base Currency ISO 4217 code (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*ccy) == "" {
			return nil, errUsage("fx set-base requires --currency")
		}
		updatedBud, err := v.SetBaseCurrency(*ccy)
		if err != nil {
			return nil, err
		}
		rates, err := v.ListFXRates()
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"budget":  updatedBud,
			"fxRates": rates,
		}, nil

	case "add":
		fs := newFlagSet("fx add")
		ccy := fs.String("currency", "", "ISO 4217 3-letter currency code (required)")
		rate := fs.Float64("rate", 0, "Optional rate to base currency (default: 1.0)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*ccy) == "" {
			return nil, errUsage("fx add requires --currency")
		}
		if err := v.AddCurrency(bud.ID, *ccy, *rate); err != nil {
			return nil, err
		}
		return v.ListFXRates()

	case "remove", "rm", "delete":
		fs := newFlagSet("fx remove")
		ccy := fs.String("currency", "", "ISO 4217 3-letter currency code (required)")
		if err := parseFlags(fs, subArgs); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*ccy) == "" {
			return nil, errUsage("fx remove requires --currency")
		}
		if err := v.RemoveCurrency(bud.ID, *ccy); err != nil {
			return nil, err
		}
		return v.ListFXRates()

	default:
		return nil, errUsage("unknown fx subcommand %q (expected: list | refresh | set | set-base | add | remove)", sub)
	}
}
