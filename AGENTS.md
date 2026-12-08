# Engineering, Design & Testing Guide (`AGENTS.md`)

Standards and operating procedures for autonomous coding agents and human contributors working on Huey Finance.

---

## Orchestrated Multi-Role Delivery Loop

Complex changes are executed through a **disjoint-ownership worker pool** with independent adversarial review, live QA, and visual design verification before final packaging.

```mermaid
flowchart LR
    COORD["Coordinator<br/>Scoping & Spec"] --> BE["Backend Worker<br/>Go · SQLite · CLI<br/>(internal/**, cmd/**, app.go, main.go)"]
    COORD --> FE["Frontend Worker<br/>UI · CSS · E2E<br/>(frontend/**, tests/e2e/**)"]

    BE -->|RPC Contract + go test -race| REV["Adversarial Code Reviewer<br/>Correctness · Security · Perf<br/>Query Plans · Concurrency"]
    FE -->|UI Diff + Playwright E2E| REV

    REV -->|Changes Requested| BE
    REV -->|Changes Requested| FE

    REV -->|Approved| QA["QA Engineer<br/>Live Playwright UAT<br/>Regression & Chaos"]
    REV -->|Approved| DES["Principal UI Designer<br/>4-Theme Visual Audit<br/>Density · Contrast · Layout"]

    QA -->|Bugs| BE
    QA -->|Bugs| FE
    DES -->|Visual Fixes| FE

    QA -->|Passed| BUILD["Build & Launch<br/>task build · Relaunch App"]
    DES -->|Signed Off| BUILD
```

### Ownership Rules

- **Strict file isolation**: Never allow two concurrent workers to edit the same file. Backend owns `internal/**`, `cmd/**`, `app.go`, `main.go`, `Taskfile.yml`, and Wails binding generation; Frontend owns `frontend/dist/**` and `tests/e2e/**`.
- **Reviewer & Designer are read-only**: They inspect diffs, run tests, capture screenshots, and report defects; authors apply fixes.
- **RPC contract first**: Backend publishes exact method signatures, JSON field names, and regenerated bindings before Frontend wires new calls.

---

## Engineering & Performance Standards

Prioritize **high-impact** performance and architectural clarity. Ignore micro-optimizations that add complexity without measurable user-facing gain.

- **SQLite Query Plans**:
  - Eliminate `O(N * M)` correlated subqueries on tables that scale with history (`transactions`, `sub_transactions`, `payees`).
  - Add covering indexes for hot aggregations and verify them in unit tests with `EXPLAIN QUERY PLAN` (asserting `USING COVERING INDEX` and zero unexpected temp B-trees).
  - Batch bulk writes and post-import mutations inside a single `BEGIN ... COMMIT` transaction (avoid per-row Adiantum fsyncs).
- **Concurrency with Go Goroutines**:
  - Use bounded `runtime.NumCPU()` worker pools for CPU-bound or batch workloads (e.g., Starlark hook evaluation on imported statements, large-dataset prefix-bucket similarity matching) **outside** `v.mu`.
  - Precompile reusable artifacts once (`starlark.FileProgram`, `sync.Map` regex caches) and commit results deterministically.
  - Every concurrent code path **must** pass `go test -race ./...`.
- **Large-Dataset UI Rendering**:
  - Real vaults contain 2,000–5,000+ payees and 30,000+ transactions. Never render unbounded `<tr>` or `<option>` lists synchronously into `innerHTML`.
  - Window large tables (e.g., 100 rows default + `Show more` / `Show all`), precompute derived maps once per fetch, and debounce search inputs (`120–180ms`) without stealing focus on blur.
- **Security & Sandbox Hygiene**:
  - All SQL queries must be strictly parameterized (`?` placeholders); verify placeholder count == arg count.
  - Guard reserved namespaces (e.g., case-insensitive `Transfer :`) across rename, bulk update, merge, and automation paths.
  - Reject `NaN`/`Inf` floats at all RPC and CLI boundaries.
  - Sandbox Starlark scripts with `SetMaxExecutionSteps`, wall-clock `Cancel` timers, disabled `load()`, linear-time Go RE2 regexes, and structural infinite-loop prevention (`fromHook` / `maxHookDepth`, `visited` set, direct SQL patch).
  - **Outbound Starlark HTTP (`http_get`)**: Pass **only** `(ticker, params, currency)` (never balances, units, or account names). Enforce HTTPS-only, `ip.Unmap()` blocking loopback/private/link-local/CGNAT (`100.64.0.0/10`)/NAT64 (`64:ff9b::/96`), max 3 redirects (stripping `Authorization`/`Cookie` cross-origin), `1 MiB` response cap, shared `5s` `context.WithTimeout` wired to both `http.NewRequestWithContext` and `thread.Cancel`, and query-string redaction in error logs.
  - **Dynamic Vault Rekeying**: Never hardcode table lists in `ChangePassword`; query `sqlite_master` dynamically so newly migrated tables (`automation_hooks`, `price_fetchers`) are never silently dropped on rekey.
- **FX & Portfolio Accounting Invariants**:
  - **Canonical FX Anchors**: Never destructively re-base `fx_rates`, `monthly_budgets`, `categories.target_amount_minor`, or `transactions.fx_rate` in place. Derive 1-hop from canonical anchors so repeated base-currency round-trips (`SGD → USD → CHF → JPY → SGD`) recover bit-for-bit with zero float64 drift; verify with 100+ hop chaos tests.
  - **Real-Time Valuation & Register Purity**: Keep `Account.Balance` strictly on ledger (`Cleared + Uncleared`) and expose live market value additively (`MarketValueMinor` / `MarketValueInBase`) for open off-budget accounts only (never overriding `OnBudget` accounts). Never derive uninvested cash as `LedgerBalance - Sum(HoldingsMV)` (cancellation/ratchet trap). Store sub-cent fund NAVs in `unit_price_micros` (`1e-6`).

---

## Agentic CLI Parity (`cmd/huey-cli`)

Every non-visual capability (budgeting, autofill, power search, bulk ops, payee management, duplicate/similar clustering, automation hooks, parsers, analytics reports, allocation, FX) **must** be exposed via `cmd/huey-cli`:

- Non-interactive flags (`--vault`, `--passphrase-env`, `--budget`, etc.) and clean JSON envelopes (`{"ok":true,"data":...}` / `{"ok":false,"error":"..."}`).
- Documented exit codes: `0` (OK), `1` (runtime error), `2` (usage/flag error).
- Pure-Go (`CGO_ENABLED=0`) so `task build:cli:all` cross-compiles cleanly for macOS, Windows, and Linux.
- Keep `huey-cli --help` and per-command `--help` in sync with all subcommands and aliases.

---

## Testing Rigour

Every test must assert a **real correctness, accounting, security, or performance invariant** — no superficial smoke tests or redundant fluff.

1. **Unit & Race Tests (`go test -race ./...`)**:
   - Accounting identities (e.g., `ToBeBudgeted + TotalAvailable == OnBudgetCash`, exact integer minor units).
   - Edge cases: transfers, split sub-transactions, duplicate-payee twins, Unicode/CJK runes, escaped quotes, infinite-loop prevention.
   - Scale & query-plan tests on realistic sizes (e.g., 3k payees / 30k tx `< 50ms`, 500 imported rows × 2 regex hooks `< 100ms`).
2. **Go Fuzz Tests (`go test -fuzz=...`)**:
   - Fuzz parsers, search query compilers, Starlark sandboxes, normalization/clustering engines, and CLI flag dispatchers.
   - Assert structural invariants: idempotence, symmetry, bounds, `?` placeholder parity, zero transfer leakage, exact determinism (`reflect.DeepEqual`), valid JSON envelopes.
   - **Performance rule for fuzzers**: Hoist expensive one-time setup (like 64 MiB Argon2id `vault.Open`) **outside** `f.Fuzz` so fuzzers run at `10k+ execs/sec`.
3. **Chaos & Concurrency Tests**:
   - Malformed JSON, invalid dates/amounts/`NaN`/`Inf`, wrong passphrases, SQLi/XSS payloads, and concurrent multi-goroutine reads/writes against the same encrypted vault under `-race`, verifying literal data survival and post-chaos vault integrity.
4. **Playwright E2E (`pnpm exec playwright test`)**:
   - Cover user-visible flows end-to-end against the live HTTP UAT bridge with zero console/page errors.

---

## UI/UX, Theme & Copy Standards

- **Accounting-Style Data Density**:
  - Uniform `26px` table headers (`10px` uppercase), `~30–32px` standard register/budget/payee rows, tabular numerals (`font-variant-numeric: tabular-nums`), right-aligned currency columns.
  - **2-Tier Optically Centered Badges**:
    - Tier A (inline row micro-tags): `8.5px`, `line-height: 1`, `padding: 2.5px 5px 2px`, natural `13–14px` height, `display: inline-flex; align-items: center; justify-content: center;`.
    - Tier B (header/status pills): uniform `20px` height (`9.5px`, `line-height: 1`).
  - Use `inline-block` (never `inline-flex`) on pills requiring `text-overflow: ellipsis`.
- **WKWebView-Safe Controls (Zero Native OS Pickers)**:
  - **NEVER** use native `<input type="date">`, `<input type="month">`, `<input type="time">`, `<input type="datetime-local">`, `<input type="color">`, `<datalist>`, native `<select>` popups, or raw visible `<input type="file">` controls (which render unstyled, OS-locale-corrupted, or broken in macOS WKWebView). All `<select>` elements are upgraded via `custom_select.js` and all date inputs via `custom_date.js` (strict RFC3339 `YYYY-MM-DD` — never `MM/DD/YYYY` or OS-locale formats). Every custom popover/dropdown must be fixed-positioned, viewport-safe, keyboard-navigable, track scroll/resize, and clean up on modal close or view switch.
- **Theme & Cross-Page Consistency Protocol**:
  - **Token-First Styling**: Style every component with semantic CSS tokens (`--bg`, `--surface`, `--border`, `--text`, `--text-muted`, `--accent`, `--radius`, `--radius-md`, `--radius-badge`, `--shadow`) so all 4 themes (`Zürich`/`swiss`, `Nostalgia`/`classic`, `Midnight`/`midnight`, `Forest`/`forest`) inherit updates automatically. Add `html[data-theme="..."]` overrides only for genuine structural differences (radii, typography, borders, shadows, light vs. dark subheaders) and maintain accessible contrast (`>= 4.5:1` body, `> 7:1` dark-mode alerts).
  - **Mandatory Control Checklist** (verify every primitive whenever adding/updating a theme or view so nothing is missed):
    1. Text inputs, textareas & search fields (rest, `:focus`, placeholder, disabled)
    2. Dropdowns (`custom_select.js`: `.huey-select-trigger`, `.huey-select-popover`, `.huey-select-search`, `.huey-select-option`)
    3. Autocomplete & date popovers (`payee_autocomplete.js`, `timeframe_picker.js`)
    4. Buttons (primary, ghost, danger, `btn-xs`/`btn-sm`, hover/active/disabled)
    5. Tables (headers, rows, hover/selected/matched frames, Tier A/B badges)
    6. Modals, drawers, empty states & status/error banners
  - **Sibling Subpage Structural Parity**: Sibling subpages (e.g., all Plugins types, Settings panels, Analytics tabs) **must** reuse the same layout shell, action-button placement (e.g., `+ New` in the left list header), switcher control (`#plugins-type-select`), and toolbar/template bar classes (`.parser-tpl-bar`) — never invent per-tab CSS or placement variants.
  - **4-Theme Visual Gate**: Visually verify every theme or UI change across all 4 themes in both resting and interactive states (open dropdowns, hover states, modals) before sign-off.
- **Zero Filler Copy**:
  - Never include marketing blurbs, self-explanatory subtitles, implementation jargon (`Adiantum`, `Argon2id`, `SQLite`, `Local-First`, `Zero Telemetry`), or numbered section prefixes (`01 ·`, `02 ·`). Keep only concise functional labels, real data, and actionable errors.
- **Mascot Consistency**: Never change the round Snowfox mascot's face, look, or proportions (`frontend/dist/assets/huey_swiss.png` is the canonical character model). You may accessorize him, depict him in different poses per theme/page, or animate his eyes to follow the cursor/focused inputs — always edit from the canonical character, never redesign him from scratch.
- **Brand & Trademark Hygiene**: Never mention third-party brand names in UI copy, theme names, CLI help, or docs (use `Nostalgia`, `Legacy Budget Import`, `Legacy Debt`).
- **CLI Screenshot Previews**: When asked to show a screenshot preview in a terminal/CLI session, open the PNG files directly in macOS Preview (`open -a Preview ...`) rather than only writing a Markdown link.
