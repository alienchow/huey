# Huey Finance

Encrypted, local-first desktop personal finance, envelope budgeting, and investment rebalancing application built with **Go**, **Wails v2**, **SQLite (Adiantum VFS)**, **Starlark**, and **vanilla ES modules**.

---

## Architecture

```mermaid
flowchart LR
    subgraph Clients["Clients"]
        UI["Wails v2 Desktop App<br/>(WKWebView / WebView2 / WebKitGTK)<br/>Vanilla ES Modules + 4-Theme CSS"]
        CLI["huey-cli<br/>(CGO_ENABLED=0 Agentic CLI)<br/>JSON Envelopes"]
    end

    subgraph Core["Go Core"]
        APP["app.go + main.go<br/>Wails Bindings & HTTP UAT RPC"]
        VAULT["internal/vault<br/>Envelope Engine · Power Search<br/>Bulk Ops · Payee Clustering<br/>Analytics · Asset Allocation"]
        PARSER["internal/parser<br/>Sandboxed Starlark Runtime<br/>Import Parsers & Event Hooks"]
        LEGACY["internal/ynab4<br/>Legacy Budget Importer"]
    end

    subgraph Storage["Encrypted Persistence"]
        DB[("*.huey.db<br/>SQLite via ncruces/go-sqlite3<br/>Adiantum Full-Disk Cipher<br/>Argon2id 64 MiB KDF")]
    end

    UI -->|Wails IPC / HTTP RPC| APP
    APP --> VAULT
    CLI --> VAULT
    VAULT --> PARSER
    VAULT --> LEGACY
    VAULT --> DB
```

---

## Core Subsystems

### 1. Storage & Encryption (`internal/vault/vault.go`)
- **Pure-Go SQLite**: `github.com/ncruces/go-sqlite3` (WASM SQLite, zero CGo).
- **Encryption at Rest**: Adiantum (`XChaCha12-AES-NH-Poly1305`) VFS with per-vault 32-byte random salt (`.salt`) and **Argon2id** (`64 MiB`, 3 iterations, 4 threads).
- **Schema v13**: Exact integer minor units (`amount_minor`, `base_amount_minor`, `decimal_places`) + frozen point-in-time FX rates; `PRAGMA cache_size = -16384` (16 MiB).
- **Covering Indexes** (verified via `EXPLAIN QUERY PLAN`):
  - `idx_tx_budget_account_minor (budget_id, account_id, amount_minor)` — O(1) account balances.
  - `idx_tx_budget_payee_date (budget_id, payee_id, date)` — single-pass payee stats (`~7ms` for 3k payees / 30k tx).
  - `idx_subtx_payee_tx (payee_id, transaction_id)` — split sub-payee stats with zero temp B-tree.
  - `idx_automation_hooks_budget_event (budget_id, event_type, enabled, priority)` — event hook dispatch.

### 2. Envelope Budget Engine (`internal/vault/queries.go`)
- Multi-month zero-based envelope rollover simulation (`Available = PrevRollover + Budgeted + Activity`), supporting both standard and overspending-confined categories.
- **Category Autofill Modes**:
  - `target`: match target balance (`allocated = target - prev_leftover`, pulling excess back to *To Be Budgeted* when overfunded; unaffected by current-month spending).
  - `recurring`: repeat previous month (`allocated = prev_month_budgeted`).
  - `avg`: match trailing `N`-month average outflow (`1..120` months; `allocated = avg_outflow(N) - prev_leftover`).
- Outflow inspection popover links directly into the register scoped to category + month (`a.on_budget = 1` parity).

### 3. Transactions, Power Search, Bulk Ops & Payees (`internal/vault/search.go`, `bulk_payees.go`)
- **Two-Stage Power Search**:
  - Stage 1: Parameterized SQL for structured tokens (`month:`, `from:`, `to:`, `date:`, `payee:`, `category:`/`cat:`, `memo:`, `account:`/`acct:`, `status:c|u|open|r`, `outflow:`, `inflow:`, `amount:`, `-` negation, escaped quotes, `none`/`<blank>` excluding transfers, synthetic income categories) + `LIKE` for bare terms.
  - Stage 2: In-memory fuzzy fallback (start-anchored ordered word subsequence + bounded Levenshtein) triggered only when Stage 1 yields 0 rows with bare terms, preserving exact totals and pagination.
- **Atomic Bulk Operations**: `BulkUpdateTransactions` (preserves transfer links and split categories) and `BulkDeleteTransactions` (cascades splits and linked transfer peers).
- **Deterministic Payee Clustering**:
  - `FindDuplicatePayees`: case-insensitive exact duplicates (excluding `Transfer :` namespace).
  - `FindSimilarPayees`: Unicode/CJK-safe normalization, uncapped O(N) exact-core union, rune-prefix bucketing, bigram Dice union-find (`NumCPU` goroutine fan-out when `>= 64` buckets), and deterministic tie-breaking.
  - `MergePayeesIntoName`: merges into an existing namesake (preferring an unselected twin) or creates a new payee atomically across `transactions`, `sub_transactions`, and `scheduled_transactions`.

### 4. Sandboxed Starlark Plugins & Event Automations (`internal/parser/automation.go`, `internal/vault/automation.go`)
- **Import Parsers**: `def parse(content, meta):` for CSV, HTML, PDF (pure-Go extraction), JSON, and plain text; dry-run preview + atomic deduplicated commit.
- **Event Automation Hooks**: `on_transaction_added` and `on_transaction_updated` hooks (`def handle(tx):`) returning `None` or `{payee, category, memo, cleared}`.
  - Precompiled once via `starlark.FileProgram`; `sync.Map` regex cache (Go RE2, linear-time, immune to ReDoS); `500k` step limit and `1s` timeout.
  - **Concurrent Batch Engine**: Statement imports fan out across a `runtime.NumCPU()` goroutine pool outside `v.mu`, committing all patches in 1 atomic SQLite transaction (`~36ms` for 500 rows × 2 regex hooks).
  - **Triple Infinite-Loop Prevention**: `fromHook` / `maxHookDepth = 1` guard, per-event `visited` hook ID set, and direct SQL patching that never re-emits events.

### 5. Analytics & Asset Allocation (`internal/vault/queries.go`, `allocation.go`)
- **Cash Flow & Net Worth**: Preset (`6m`, `12m`, `24m`, `all`) and custom `YYYY-MM..YYYY-MM` inclusive ranges via `GetReportContext` with cancellation support and `AvailableMonths`.
- **Asset Allocation & Rebalancing**: Read-only `RLock` fast path, Fixed vs. Variable asset classes, age/formula target rules, full-bleed SVG composition bar with target preview, and 0ms client-side New Cash rebalance calculation.

### 6. Frontend & 4-Theme Architecture (`frontend/dist/`)
- Zero-bundler vanilla ES modules + CSS custom properties (`data-theme` applied synchronously before first paint via `localStorage`).
- **4 Structurally Distinct Themes** (each with a matching dressed Snowfox mascot):

| Theme | ID | Aesthetic & Typography | Radii (`card / btn / badge`) |
|---|---|---|---|
| **Zürich** | `swiss` | Flat Swiss modernist, zero shadows, `1px` hairlines, IBM Plex Sans + Mono | `2px / 2px / 2px` |
| **Nostalgia** | `classic` | Classic desktop chrome, cerulean sidebar, charcoal headers, Lucida Grande | `8px / 6px / 3px` |
| **Midnight** | `midnight` | High-contrast dark mode, translucent borders, elevated surfaces, luminous focus | `10px / 8px / 4px` |
| **Forest** | `forest` | Warm ivory ledger, pine borders, serif headings (`Iowan Old Style` / `Georgia`) | `10px / 6px / 4px` |

- WKWebView-safe controls throughout: custom shared Timeframe Picker popover (replaces `<input type="month">`), custom theme-aware Payee Autocomplete (replaces native `<datalist>`), 100-row windowed Payee Manager pagination, and 2-tier optically centered badges.

---

## Agentic CLI (`cmd/huey-cli`)

Non-interactive, deterministic JSON envelope output (`{"ok":true,"data":...}` / `{"ok":false,"error":"..."}`).

| Command | Subcommands & Key Flags |
|---|---|
| `vault` | `create [--path] [--budget-name] [--currency] [--defaults]` |
| `status` | `[--month YYYY-MM]` |
| `accounts` | `list` · `create` · `update` |
| `budget` | `show` · `set` · `set-autofill --category --mode none\|target\|recurring\|avg [--target] [--avg-months]` · `auto --month YYYY-MM` · `zero-out` |
| `tx` (`transactions`) | `list [--search "..."]` · `add` · `update` · `delete` · `bulk-update --ids` · `bulk-delete --ids` · `clear` · `set-fx` · `import-json` |
| `payee` (`payees`) | `ls\|list [--duplicates \| --similar [--threshold 0.76]]` · `duplicates` · `similar` · `rename` · `merge --sources (--target \| --target-name)` · `delete` |
| `categories` | `list` · `create` · `merge` · `move` · `hide` |
| `hook` (`hooks`) | `list` · `save --name --event (--script \| --script-file)` · `toggle` · `delete` · `test` |
| `parsers` | `list` · `save` · `delete` |
| `import` | `--type legacy\|starlark` |
| `report` | `[--period 6m\|12m\|24m\|all\|YYYY-MM..YYYY-MM]` |
| `allocation` | `show` · `set-holding` · `delete-holding` · `set-targets` |
| `fx` | `list` · `refresh` · `set` · `set-base` |

---

## Cross-Platform Builds (`Taskfile.yml`)

Requires [go-task](https://taskfile.dev), Go 1.24+, and Wails v2.

| Task | Output | Notes |
|---|---|---|
| `task build` | Desktop app + `build/bin/huey-cli` | Current host OS/arch |
| `task build:macos` | `build/bin/Huey Finance.app` | Uses `ARCH` (default host) |
| `task build:macos:universal` | Universal `.app` (`arm64` + `amd64`) | macOS host |
| `task build:windows` | `HueyFinance-windows-{amd64,arm64}.exe` | Cross-compiles from macOS/Linux |
| `task build:linux` | `HueyFinance-linux-<arch>` (`build:linux:amd64` / `arm64`) | Requires Linux host / CGO + `libgtk-3-dev` & `libwebkit2gtk` |
| `task build:cli:all` | 6 `huey-cli` binaries (macOS, Windows, Linux) | `CGO_ENABLED=0`, cross-compiles from any OS |
| `task dev` | Wails live-reload dev server | — |
| `task bindings` | Regenerates Wails JS/TS bindings | — |
| `task test` | `go test -race ./...` | All 6 Go packages |
| `task test:e2e` | `pnpm exec playwright test` | Full Playwright UAT & feature specs |

---

## Testing Matrix

| Layer | Command | Scope |
|---|---|---|
| **Unit & Race** | `go test -race ./...` | Vault accounting, FX, rollover, autofill, search, bulk ops, payee clustering, Starlark sandbox, CLI |
| **Fuzz** | `go test -fuzz=<Target> -fuzztime=3s <pkg>` | `FuzzSearchQueryParser`, `FuzzSimilarPayeesNormalization`, `FuzzAutomationHookRuntime`, `FuzzCLIFlagAndArgParsing`, `FuzzVaultPasswordValidationAndHelpers`, `FuzzBudgetMathAccountingIdentity`, `FuzzLegacyVectorClock`, `FuzzLegacyParseJSON` |
| **Chaos & Concurrency** | `go test -race ./internal/vault ./cmd/huey-cli` | Malformed inputs, SQLi/XSS survival, wrong passphrases, 8-way concurrent CLI reads/writes |
| **Playwright E2E** | `pnpm exec playwright test` | Full desktop UI flows, 4 themes, Timeframe picker, Power Search, Bulk Ops, Payee Manager, Automations |
