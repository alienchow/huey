<div align="center">

<img src="docs/media/huey-mascot.gif" alt="Huey Finance" width="128" height="128" />

# Huey Finance

<p><strong>Encrypted, Local-First Personal Finance, Zero-Based Budgeting &amp; Multi-Asset Portfolio Suite</strong></p>

Your financial life in a single encrypted file — desktop precision meets full agentic CLI parity.

<br/>

![Huey Finance multi-month zero-based envelope budget grid in the Zürich theme](docs/media/03-budget-grid.png)

</div>

---

## Why Huey Finance

Most personal finance tools force a trade-off: cloud apps harvest your banking history, spreadsheets break on multi-currency investments, and legacy desktop tools lock your data out of automation. **Huey Finance** brings accounting-grade rigor, modern multi-asset portfolio tracking, and scriptable automation into one self-contained, encrypted desktop app and standalone CLI.

| Pillar | What You Get |
| --- | --- |
| **Encrypted Vault** | Full-disk encrypted SQLite via **Adiantum** (`XChaCha12-AES-NH-Poly1305`) with **Argon2id** (`64 MiB`, 3 iterations, 4 threads), per-vault 32-byte salts, atomic dynamic rekeying, and point-in-time encrypted backup snapshots. |
| **Zero-Based Envelope Budgeting** | Side-by-side multi-month grid (`ToBeBudgeted + TotalAvailable == OnBudgetCash` in exact integer minor units), floating inline mini-calculator, 1-click **Autofill** (`Target`, `Recurring`, `Trailing N-Month Avg`), red-arrow confined carryover, and outflow drill-down popovers. |
| **Multi-Currency Canonical FX** | Track accounts and securities in any ISO 4217 currency (`0`, `2`, or `3` decimal places). High-precision USD-anchored canonical FX lets you switch your base reporting currency repeatedly (`USD → SGD → CHF → JPY → USD`) with exact bit-for-bit precision. |
| **Unified Multi-Asset Ledger** | Manage cash accounts alongside ETFs, stocks, bonds, and funds in one brokerage register. Record atomic 2-leg **Trade / Convert** swaps with brokerage fees, sub-cent NAV precision (`1e-6`), live ticker quotes, and mark-to-market revaluation. |
| **Formula-Based Asset Allocation** | Define dynamic age-driven target formulas (`clamp(100 - age, 50, 75)`, `age - 18`, auto-split remainder), link budget reserve categories, and simulate fresh deposits with a **0ms client-side New Cash rebalancer**. |
| **Power Search & Atomic Bulk Ops** | Two-stage query engine combining parameterized structured tokens (`outflow:>100`, `flag:orange`, `-payee:...`, `category:none`, date ranges) with fuzzy Levenshtein/subsequence fallback, multi-select bulk bar, and right-click context menu. |
| **Deterministic Payee Clustering** | Clean up thousands of messy bank merchants in milliseconds with O(N) Unicode/CJK-safe normalization and bigram Dice clustering (`NumCPU` worker fan-out), reserved `Transfer :` protection, and atomic merge with auto-backup. |
| **Sandboxed Starlark Plugins** | Extend Huey safely with Python-like Starlark scripts (`load()` disabled, bounded steps & timeouts) authored in a built-in coding pad with syntax highlighting, line numbers, hybrid relative line numbers, Vim mode, and full-screen editing: **Import Parsers** (CSV, `.xls`, HTML, PDF, TXT + fuzzy match/merge), **Event Automations** (`on_transaction_imported`, `on_transaction_added`, `on_transaction_updated` with RE2 regex + triple loop protection), and **Privacy-Preserving Price Fetchers** (SSRF-hardened HTTPS scoped strictly to ticker, params, and currency). |
| **Full Agentic CLI Parity** | Every non-visual workflow is scriptable via `huey-cli` with deterministic JSON envelopes (`{"ok":true,"data":...}`). External CLI edits trigger real-time `LIVE SYNC` refreshes in the open desktop window. |

---

## 5-Theme Showcase

Huey Finance ships with **5 structurally distinct themes** — each with its own palette tokens, typography, border radii, and elevation model.

![Live switching across all 5 Huey Finance themes: Zürich, Nostalgia, Midnight, Forest, and Silicon Valley](docs/media/flow-09-theme-switcher.gif)

| Theme | Aesthetic & Typography | Radii (`card / btn / badge`) | Preview |
| --- | --- | --- | --- |
| **Zürich** *(default)* | Flat Swiss modernist grid, crisp `1px` hairlines, obsidian & off-white (`IBM Plex Sans` + `IBM Plex Mono`) | `4px / 2px / 2px` | ![Zürich theme](docs/media/03-budget-grid.png) |
| **Nostalgia** | Classic desktop chrome, beveled cerulean sidebar, soft sky-blue striping (`Lucida Grande` / `Trebuchet MS`) | `8px / 6px / 3px` | ![Nostalgia theme](docs/media/17-theme-nostalgia.png) |
| **Midnight** | Sleek high-contrast dark mode (`color-scheme: dark`), translucent borders, luminous blue & mint (`SF Pro`) | `10px / 8px / 4px` | ![Midnight theme](docs/media/15-theme-midnight.png) |
| **Forest** | Warm ivory ledger with deep pine sidebar and editorial serif headers (`Avenir Next` + `Iowan Old Style`) | `10px / 6px / 4px` | ![Forest theme](docs/media/16-theme-forest.png) |
| **Silicon Valley** | Sunlit California cream, sandstone cards, highway-blue accents (`Avenir` / `SF Pro Rounded`) | `12px / 10px / 6px` | ![Silicon Valley theme](docs/media/18-theme-silicon-valley.png) |

---

## Quick Start & Installation

### Prerequisites

- **Go 1.27+**
- **[go-task](https://taskfile.dev)** (`task`)
- **[Wails v2](https://wails.io)** (for building/running the native desktop app)

### Build & Run

```bash
# 1. Build both the native desktop app and huey-cli
task build

# 2. Or build only the standalone CLI (build/bin/huey-cli)
task build:cli

# 3. Cross-compile huey-cli for all 6 platforms (macOS, Windows, Linux × arm64/amd64)
task build:cli:all

# 4. Run the desktop app in live-reload development mode
task dev

# 5. Or launch the local-only headless HTTP UAT bridge (loopback-only)
go run . --http-uat 127.0.0.1:18442
```

### Cross-Platform Build Targets (`Taskfile.yml`)

| Target | Output | Notes |
| --- | --- | --- |
| `task build` | Desktop app + `build/bin/huey-cli` | Current host OS/arch |
| `task build:macos` | `build/bin/Huey Finance.app` | Uses `ARCH` (default host) |
| `task build:macos:universal` | Universal `.app` (`arm64` + `amd64`) | macOS host |
| `task build:windows` | `HueyFinance-windows-{amd64,arm64}.exe` | Cross-compiles from macOS/Linux |
| `task build:linux` | `HueyFinance-linux-<arch>` (`amd64` / `arm64`) | Linux host (`libgtk-3-dev`, `libwebkit2gtk`) |
| `task build:cli:all` | 6 `huey-cli` binaries (`darwin`/`windows`/`linux`) | Cross-compiles from any OS |
| `task bindings` | Regenerates Wails JS/TS bindings | Run after RPC signature changes |
| `task test` | `go test -race ./...` | Full Go unit, race & chaos suite |
| `task test:e2e` | `pnpm exec playwright test` | Live Playwright UAT E2E suite |

### Architecture

```mermaid
flowchart LR
    subgraph Clients["Clients"]
        UI["Wails v2 Desktop App (Vanilla ES Modules + 5 Themes)"]
        CLI["huey-cli (Standalone JSON CLI)"]
    end

    subgraph Core["Go Core (Schema v18)"]
        APP["app.go + main.go (Wails IPC, Live Watcher, HTTP UAT)"]
        VAULT["internal/vault (Budget, Unified Assets, FX, Search, Allocation, Backups)"]
        PARSER["internal/parser (Starlark Parsers, RE2 Hooks, SSRF-Safe Price Fetchers)"]
        LEGACY["Legacy Budget Importer (Vector-Clock Diff Replay)"]
    end

    subgraph Storage["Encrypted Persistence"]
        DB[("*.huey.db (Pure-Go SQLite + Adiantum VFS + Argon2id 64 MiB)")]
    end

    UI -->|Wails IPC / Loopback HTTP RPC| APP
    APP --> VAULT
    CLI --> VAULT
    VAULT --> PARSER
    VAULT --> LEGACY
    VAULT --> DB
```

---

## Table of Contents — End-to-End Walkthroughs

Every walkthrough below covers both the **Desktop UI** (with real screenshots and animated GIFs) and **Headless CLI Parity (`huey-cli`)** with verified commands and JSON responses.

1. [Vault Setup & Unlock](#1-vault-setup--unlock)
2. [Multi-Currency Accounts, Sidebar Hierarchy & Cross-Currency Transfers](#2-multi-currency-accounts-sidebar-hierarchy--cross-currency-transfers)
3. [Zero-Based Envelope Budgeting, Mini-Calculator, Autofill & Outflow Drill-Down](#3-zero-based-envelope-budgeting-mini-calculator-autofill--outflow-drill-down)
4. [Transactions, Quick Add, Receipt Splits, Reconciliation & Scheduled Transactions](#4-transactions-quick-add-receipt-splits-reconciliation--scheduled-transactions)
5. [Power Search, Fuzzy Fallback & Atomic Bulk Operations](#5-power-search-fuzzy-fallback--atomic-bulk-operations)
6. [Payee Manager — Duplicate & Similar Clustering & Atomic Merge](#6-payee-manager--duplicate--similar-clustering--atomic-merge)
7. [Statement Import Studio (Starlark Parsers & Fuzzy Match/Merge)](#7-statement-import-studio-starlark-parsers--fuzzy-matchmerge)
8. [Event-Driven Starlark Automation Hooks](#8-event-driven-starlark-automation-hooks)
9. [Unified Multi-Asset Portfolio, Trades & Sandboxed Price Fetchers](#9-unified-multi-asset-portfolio-trades--sandboxed-price-fetchers)
10. [Analytics — Cash Flow, Net Worth & Custom Timeframe Picker](#10-analytics--cash-flow-net-worth--custom-timeframe-picker)
11. [Asset Allocation, Age Formulas & Instant New-Cash Rebalancing](#11-asset-allocation-age-formulas--instant-new-cash-rebalancing)
12. [Multi-Currency & Canonical FX Rates](#12-multi-currency--canonical-fx-rates)
13. [Legacy Budget Import & Multi-Currency Merge](#13-legacy-budget-import--multi-currency-merge)
14. [Settings — 5 Themes, Point-in-Time Backups, Vault Rekey & Live Sync](#14-settings--5-themes-point-in-time-backups-vault-rekey--live-sync)

- [Keyboard Shortcuts & Pointer Gestures](#keyboard-shortcuts--pointer-gestures)
- [Full `huey-cli` Command Reference](#full-huey-cli-command-reference)
- [Testing Matrix](#testing-matrix)

---

## 1. Vault Setup & Unlock

Huey stores your entire financial history in a single encrypted `.huey.db` file paired with a 32-byte random `.salt` file (`0600`). On launch, the **Splash Screen** scans your recent paths, app data directory, and workspace for existing encrypted vaults.

### Desktop UI Walkthrough

1. **Create a New Vault**: Click **Create New Vault**, pick a destination path (e.g., `~/Documents/Huey/global-household.huey.db`), and enter a passphrase (minimum 4 characters). The 4-segment strength meter updates live as you type.
2. **Unlock an Existing Vault**: Select any card under **Detected Vaults** (or click **Open Other File…**), type your passphrase, optionally click **SHOW** to inspect it, and click **Unlock Vault**.

![Splash screen Create New Vault branch with 4-segment passphrase strength meter](docs/media/02-splash-create.png)

![Splash screen Unlock Vault branch showing detected encrypted vault and live storage scan](docs/media/01-splash-unlock.png)

### Headless CLI Walkthrough (`huey-cli`)

Create an encrypted vault and verify its status in one line (passphrases are supplied via `HUEY_PASSPHRASE`, `--passphrase-env`, or `--passphrase-stdin` so secrets never leak into shell history):

```bash
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  vault create --budget-name "Global Household 2026" --currency USD
```

<details>
<summary>Verified JSON output — <code>vault create</code></summary>

```json
{
  "ok": true,
  "data": {
    "budget": {
      "id": "122f9945-20dd-478b-91c1-36932d3efef6",
      "name": "Global Household 2026",
      "currencyCode": "USD",
      "sourceType": "native",
      "latestMonth": "2026-12",
      "transactionCount": 0,
      "accountCount": 0
    },
    "vault": {
      "path": "~/Documents/Huey/global-household.huey.db",
      "name": "global-household.huey.db",
      "sizeBytes": 294912,
      "schemaVersion": "18",
      "cipher": "Adiantum (XChaCha12-AES-NH-Poly1305) · Argon2id",
      "budgetCount": 1
    }
  }
}
```

</details>

---

## 2. Multi-Currency Accounts, Sidebar Hierarchy & Cross-Currency Transfers

Huey supports **8 account types** (`Checking`, `Savings`, `CreditCard`, `Cash`, `InvestmentAccount`, `RealEstate`, `OtherAsset`, `OtherLiability`, any of which can also be archived/closed) across any ISO 4217 currency, cleanly separated into **Budgeted (On-Budget)** and **Off-Budget (Tracking)** scopes.

### Desktop UI Walkthrough

1. **Create Accounts**: Click **+ Add** in the sidebar accounts header. Choose the account name, type, currency (`USD`, `SGD`, `EUR`, `CHF`, `JPY`, etc.), scope (**On-Budget** or **Tracking**), and starting balance.
2. **Navigate the Collapsible Sidebar**: Collapse the left rail with the toggle button for maximum table width, or switch the grouping dropdown between **By Account** (collapsible `Budgeted`, `Off-Budget`, `Closed` groups with inline multi-position expansion and `MV` market-value dots) and **By Asset** (rollups grouped by `USD`, `SGD`, `EUR`, `VWRA`, etc.).
3. **Record Cross-Currency Transfers**: Click **⇄ Make a transfer** in the register bottom bar (or type `Transfer : <Account>` in Payee Autocomplete). When source and destination currencies differ, Huey opens a synchronized **Point-in-Time FX** panel where editing either the **Exchange Rate** or **Target Amount** recalculates the other immediately.
   - **On-Budget ↔ On-Budget** transfers require no category and transfer `base_amount_minor` 1:1 so your envelope total stays exact.
   - **On-Budget ↔ Off-Budget** transfers prompt for a budget category so cash leaving or entering the budget is accounted for.

![In-row cross-currency transfer from USD Checking to Wise EUR with synchronized exchange rate and target EUR amount](docs/media/06-register-cross-currency-transfer.png)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Create an on-budget USD checking account
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  accounts create --name "Chase Sapphire Checking" --type Checking --currency USD \
  --on-budget=true --starting-balance 12450.00

# List all accounts with native & base-currency balances
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  accounts list

# Record an atomic USD → EUR transfer with exact point-in-time FX
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions add --account "Chase Sapphire Checking" --amount -1085.00 \
  --date 2026-12-05 --transfer-account "Wise EUR" --transfer-amount 1000.00 \
  --memo "Top up EUR for December Alps trip" --cleared Cleared --flag Purple
```

<details>
<summary>Verified JSON output — <code>accounts list</code> &amp; cross-currency transfer</summary>

```json
{
  "ok": true,
  "data": {
    "id": "feae69fc-eae6-4c3b-8c7c-c42bfa86d610",
    "accountName": "Chase Sapphire Checking",
    "accountCurrency": "USD",
    "date": "2026-12-05",
    "amountMinor": -108500,
    "baseAmountMinor": -108500,
    "payeeName": "Transfer : Wise EUR",
    "memo": "Top up EUR for December Alps trip",
    "cleared": "Cleared",
    "flag": "Purple",
    "transferCurrency": "EUR",
    "exchangeRate": 0.921659,
    "transferAmount": 1000000
  }
}
```

</details>

---

## 3. Zero-Based Envelope Budgeting, Mini-Calculator, Autofill & Outflow Drill-Down

Huey enforces the classic zero-based accounting identity in exact integer minor units:

```text
ToBeBudgeted + TotalAvailable == OnBudgetCash
```

### Desktop UI Walkthrough

1. **Multi-Month Side-by-Side Grid**: Navigate years and months via the top 12-month ribbon (or jump back with **Latest**). The grid responsively displays 1 to 6 months side-by-side (3 months at `1440×900`, leftmost = active focal month). Drag the vertical resizer rail to adjust the Category column width (double-click to reset).
2. **In-Place Mini-Calculator & Keyboard Stepping**: Click any **Budgeted** cell to open the floating **Mini-Calculator**. Type relative expressions (`+150`, `-25`, `*2`), absolute expressions (`=500`), or parenthesized math (`(120+30)/2`) with live preview, then press `Tab` / `Shift+Tab` to step across cells without touching the mouse.
3. **Category Autofill & 1-Click Auto**: Hover any category row (or toggle **◎ Auto** badges on) and click its autofill pill to choose:
   - **Target**: allocates `target - prev_carryover` (sweeping excess back to *To Be Budgeted* if overfunded).
   - **Recurring**: copies last month's budgeted amount.
   - **Avg (1–120 months)**: matches trailing `N`-month average outflow minus carryover.
   - Click **Auto** in any month header to fill every configured envelope in one click.
4. **Rollover, Red Arrow & Organization**: Positive balances roll forward automatically; overspent categories deduct from next month's *To Be Budgeted* unless toggled to **Confined (`→`)** carryover. Reorder categories within or across master groups via pointer drag-and-drop, click any name to rename in place, hide unused rows into the collapsed **HIDDEN CATEGORIES** drawer, or use the inline **Merge** bar to consolidate categories atomically.
5. **Outflow Breakdown Drill-Down**: Click any non-zero **Outflows** cell to open a popover listing every contributing on-budget transaction (including split lines), then click a row or **Open in Register →** to jump straight to the filtered register.

![Budget Mini-Calculator live expression (+150), 1-click Auto fill, and Outflow Breakdown popover jump to Register](docs/media/flow-01-budget-calc-autofill.gif)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Inspect master groups, categories, and configured autofill rules
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  categories list

# Configure a category's autofill mode (target | recurring | avg | none)
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  budget set-autofill --category "Groceries" --mode avg --avg-months 3

# Apply all autofill rules for a month in one command
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  budget auto --month 2027-01

# Inspect monthly envelope balances and carryover
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  budget show --month 2026-12
```

<details>
<summary>Verified JSON output — <code>budget auto</code> &amp; <code>budget show</code></summary>

```json
{
  "ok": true,
  "data": {
    "month": "2027-01",
    "updatedCount": 12,
    "skippedCount": 1,
    "totalAllocated": -6306320
  }
}
```

```json
{
  "ok": true,
  "data": {
    "month": "2026-12",
    "currencyCode": "USD",
    "toBeBudgeted": 70951200,
    "incomeThisMonth": 67844000,
    "totalBudgeted": 6150000,
    "totalActivity": -3341550,
    "totalAvailable": 12416640,
    "onBudgetCash": 83367840,
    "trackingBalance": 166816500,
    "netWorth": 250184340
  }
}
```

</details>

---

## 4. Transactions, Quick Add, Receipt Splits, Reconciliation & Scheduled Transactions

The **Accounts / Register** view gives you keyboard-first speed with dense accounting typography, sortable & resizable columns, and custom theme-matched date, timeframe, and dropdown controls.

### Desktop UI Walkthrough

1. **All Accounts & Single-Account Registers**: Click **Accounts** for a unified cross-currency view (Base-currency KPI strip + native per-row amounts), or pick any account in the sidebar. Click the **This needs a category** banner pill to isolate uncategorized outflows instantly.
2. **In-Row Quick Add & Inline Edit**: Click **+ Add a new transaction** in the sticky bottom dock. Step across `Date` (strict `YYYY-MM-DD` custom calendar) → `Payee` (theme-aware autocomplete with confirmed tag pill) → `Category` → `Memo` → `Outflow`/`Inflow` with `Tab` and `Enter`. Click any existing row to edit it directly inline.
3. **Receipt Splits & Independent Color Flags**: Choose **Split (Multiple Categories)** on any transaction to expand the inline split editor. Add lines with independent categories, payees, memos, transfer legs, and **6-color flags** (`Red`, `Orange`, `Yellow`, `Green`, `Blue`, `Purple`), or click **Auto-Sum Total**. Exact-remainder rounding ensures foreign-currency split lines always sum to the exact parent base amount.
4. **Cleared Status & Account Reconciliation**: Click any row's status chip (`U` → `C` → locked `R` padlock). To reconcile against a bank statement, click **Reconcile**, enter the statement date and balance (or click **Use cleared balance**), review the live difference, and lock all cleared transactions `<= StatementDate`. If a discrepancy exists, Huey can post a categorized **Reconciliation Balance Adjustment** atomically.
5. **Scheduled Transactions**: Click **Scheduled Transactions (N)** in the bottom dock to expand the upward drawer. Add recurring entries across **9 frequencies** (`Once`, `Weekly`, `Every Other Week`, `Twice a Month`, `Monthly`, `Every Other Month`, `Quarterly`, `Twice a Year`, `Yearly`) with clamped month-end advancement (e.g., Jan 31 → Feb 28/29). Due items auto-post on vault load, or click **Enter Now** to post early.

![All Accounts transaction register showing multi-currency rows, color flags, Cleared/Reconciled chips, and sticky bottom dock](docs/media/04-register-all-accounts.png)

![In-row Quick Add with Payee Autocomplete and inline Receipt Split expansion with independent sub-transaction color flags](docs/media/flow-02-register-quickadd-split.gif)

![Expanding the sticky Scheduled Transactions drawer (Enter Now) and locking an Account Reconciliation statement balance](docs/media/flow-04-reconcile-scheduled.gif)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Add a categorized outflow transaction
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions add --account "Amex Gold" --amount -164.90 --date 2026-12-06 \
  --payee "Patagonia Soho" --category "Shopping & Gear" \
  --memo "Winter fleece jacket" --cleared Uncleared --flag Orange

# Toggle cleared status
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions clear --id <txID> --status Cleared

# Reconcile an account against a statement balance
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  accounts reconcile --account "Chase Sapphire Checking" --balance 39630.50 \
  --date 2026-12-31
```

---

## 5. Power Search, Fuzzy Fallback & Atomic Bulk Operations

### Desktop UI Walkthrough

1. **Structured Filter Chips & Autocomplete**: Focus the register search bar to open grouped suggestions (**Amount Filters**, **Payees**, **Categories**, **Accounts**, **Status**, **Flags**, and **Operators**). Every token supports `-` negation and quoted values:
   - `outflow:>100`, `inflow:500..2000`, `amount:-50`
   - `payee:"Blue Bottle"`, `-payee:Uber`, `category:none`, `is:uncategorized`
   - `status:cleared`, `status:open`, `status:reconciled`, `flag:orange`, `flag:any`, `flag:none`
   - `month:2026-12`, `date:2026-10-01..2026-12-31`, `from:2026-06`, `to:2026-12`
2. **Fuzzy Fallback**: If a bare text search yields zero exact `LIKE` matches, Huey automatically falls back to in-memory ordered word-subsequence and bounded Levenshtein matching across payees, memos, categories, accounts, and split sub-transactions.
3. **Timeframe Picker**: Click the timeframe trigger next to search to filter by 7 presets (**This Month**, **Latest 3/6/12 Months**, **This Year**, **Last Year**, **All Dates**) or custom **From / Through** month & year ranges.
4. **Atomic Bulk Operations & Right-Click Context Menu**: Select rows with checkboxes, `Shift+Click` (range), or `Cmd/Ctrl+Click` (toggle). Use the **Contextual Bulk Bar** (`Set Cleared`, `Set Category`, `Set Payee`, `Flag ▾`, `Approve Merges`, `Delete Selected`) or **Right-Click** anywhere on the selection for a multi-row context menu with searchable Category and Move-to-Account submenus. Bulk deletes automatically take a `pre-bulk-delete` encrypted backup snapshot first.

![Power Search structured filter chips (outflow:>50), multi-row selection Contextual Bulk Bar, and right-click Context Menu](docs/media/flow-03-power-search-bulk.gif)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Power Search with structured operators
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions list --search "outflow:>100 flag:orange" --limit 10

# Atomic bulk update (preserves transfer links and split categories)
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions bulk-update --ids <id1>,<id2> --cleared Cleared --flag Green

# Atomic bulk delete (creates pre-bulk-delete backup snapshot automatically)
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions bulk-delete --ids <id1>,<id2>
```

<details>
<summary>Verified JSON output — <code>transactions list --search "outflow:>100 flag:orange"</code></summary>

```json
{
  "ok": true,
  "data": {
    "transactions": [
      {
        "id": "0134d84c-5314-44a8-b6fd-97b7b0298afc",
        "accountName": "Amex Gold",
        "date": "2026-12-06",
        "amountMinor": -16490,
        "payeeName": "Patagonia Soho",
        "categoryName": "Shopping & Gear",
        "memo": "Winter fleece jacket",
        "cleared": "Uncleared",
        "flag": "Orange"
      }
    ],
    "currencyCode": "USD",
    "totalCount": 1,
    "totalInflow": 0,
    "totalOutflow": -164900
  }
}
```

</details>

---

## 6. Payee Manager — Duplicate & Similar Clustering & Atomic Merge

Bank statements often scatter a single merchant across `Blue Bottle Coffee`, `BLUE BOTTLE COFFEE #104`, and `Blue Bottle Cafe`. Huey's Payee Manager cleans up 3,000+ payees in milliseconds using covering indexes and deterministic O(N) bigram Dice clustering.

### Desktop UI Walkthrough

1. Open **Settings → Payees**. The table renders in smooth 100-row windows (`Show more` / `Show all`) with a 120ms debounced search box.
2. Toggle **Duplicates Only** (case-insensitive exact twins) or **Similar** (normalized core + bigram Dice union-find stripping `#`/`*` terminal codes, punctuation, and numeric IDs). Reserved `Transfer :` payees are strictly protected.
3. Click any payee to **Rename** inline, delete unused payees (`0` references), or multi-select variants (`Shift+Click` / `Cmd+Click`), type or pick a canonical name in the **Merge Bar**, and click **Merge**. Huey takes an automatic `pre-payee-merge` backup snapshot and atomically updates `transactions`, `sub_transactions`, and `scheduled_transactions`.

![Payees Manager with O(N) bigram Dice Similar clustering detecting Blue Bottle Coffee variations ready for merge](docs/media/14-settings-payees-similar.png)

![Selecting similar Blue Bottle Coffee variants in Payee Manager and merging them into one clean canonical payee](docs/media/flow-08-payees-merge.gif)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Detect similar merchant clusters (default threshold 0.76)
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  payee similar --threshold 0.72

# Merge multiple variant payee IDs into one canonical name
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  payee merge --sources <id1>,<id2>,<id3> --target-name "Blue Bottle Coffee"
```

<details>
<summary>Verified JSON output — <code>payee similar --threshold 0.72</code></summary>

```json
{
  "ok": true,
  "data": [
    {
      "key": "blue bottle cafe",
      "recommendedName": "Blue Bottle Cafe",
      "totalTx": 9,
      "payees": [
        { "id": "a3202164-96e4-4e51-aa00-bdbae3125746", "name": "Blue Bottle Cafe", "txCount": 3, "lastDate": "2026-12-06" },
        { "id": "b7f63704-374c-4684-83dc-746001c8d4dd", "name": "Blue Bottle Coffee", "txCount": 3, "lastDate": "2026-12-04" },
        { "id": "287549ba-2a59-4fcf-8a21-04be1a7e83a0", "name": "BLUE BOTTLE COFFEE #104", "txCount": 3, "lastDate": "2026-12-05" }
      ]
    },
    {
      "key": "uber trip",
      "recommendedName": "Uber Trip",
      "totalTx": 6,
      "payees": [
        { "id": "9ba43009-94e8-4503-946a-4de168edd165", "name": "Uber Trip", "txCount": 3, "lastDate": "2026-10-12" },
        { "id": "b8c0c3a3-9951-4f13-9a9d-7ee36647fb09", "name": "UBER *TRIP 8842", "txCount": 3, "lastDate": "2026-11-12" }
      ]
    }
  ]
}
```

</details>

---

## 7. Statement Import Studio (Starlark Parsers & Fuzzy Match/Merge)

Write reusable, bank-specific statement parsers in **sandboxed Starlark** (`load()` disabled, `5,000,000` step cap, `5s` timeout) with built-in pure-Go **PDF text extraction** and **BIFF8 `.xls` conversion**.

### Desktop UI Walkthrough

1. Open **Plugins → Import Parsers**. Click **+ New** in the left rail (supports drag-and-drop reordering, `A–Z`/`Z–A` sort, and `.star` export) and pick one of **5 starter templates**: `Generic CSV`, `Excel .xls`, `HTML Table`, `PDF Regex`, or `Raw Text`.
2. Implement `def parse(content, meta):` using built-ins (`csv_parse`, `csv_parse_dicts`, `json_parse`, `html_text`, `html_tables`, `pdf_text`, `regex_find`, `regex_findall`, `regex_sub`, `parse_date`, `parse_amount`).
3. **Preview-First Workbench**: Upload a statement file (or paste raw text) and click **Preview Parse**. Every row is tagged `NEW`, `DUP` (exact `external_id` or `(date, amount, payee)` match), or `ERR`, and PDF uploads include an extracted-text inspector.
4. **Selective Import & Fuzzy Match/Merge**: Use `Shift+Click` to select specific rows and click **Import Selected (N)**. If an imported row matches an existing manual transaction on account, date, exact amount, and fuzzy payee similarity (`>= 0.60`), Huey pairs them in the register with `IMPORT MATCH` controls (**Approve Merge** or **Keep Separate**, individually or in bulk).

![Starlark Statement Import Studio showing CSV parser editor and Preview-First results table with NEW/DUP detection](docs/media/10-plugins-parsers.png)

![Starlark Import Parser studio: Preview Parse with duplicate detection, selective row import, and live import completion](docs/media/flow-07-plugins-import-match.gif)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Save a Starlark CSV parser bound to Chase Sapphire Checking
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  parsers save --name "Chase Checking CSV" \
  --description "Parses Chase Sapphire Checking CSV statements with external_id dedup" \
  --account "Chase Sapphire Checking" --file-types csv --script ./parsers/chase_csv.star

# Dry-run preview before committing, then import
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  import --type starlark --parser "Chase Checking CSV" \
  --account "Chase Sapphire Checking" -f ./statement.csv --dry-run

# Inspect and approve any fuzzy import matches
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db transactions matches
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db transactions approve-match --id <importedTxID>
```

<details>
<summary>Verified JSON output — <code>parsers save</code></summary>

```json
{
  "ok": true,
  "data": {
    "id": "18be125f-3ea9-4bb9-8fa2-4cb3d4bb369c",
    "name": "Chase Checking CSV",
    "accountName": "Chase Sapphire Checking",
    "fileTypes": "csv",
    "script": "def parse(content, meta):\n    rows = csv_parse_dicts(content)\n    out = []\n    for r in rows:\n        amt = parse_amount(r.get(\"Amount\", \"0\"))\n        dt = parse_date(r.get(\"Posting Date\", \"\"), \"%Y-%m-%d\")\n        out.append({\n            \"date\": dt,\n            \"amount\": amt,\n            \"payee\": r.get(\"Description\", \"\").strip(),\n            \"memo\": r.get(\"Memo\", \"\").strip(),\n            \"cleared\": \"Cleared\",\n            \"external_id\": r.get(\"Ref\", \"\"),\n        })\n    return out\n"
  }
}
```

</details>

---

## 8. Event-Driven Starlark Automation Hooks

Automatically normalize merchant strings, assign categories, add memos, or mark transactions cleared whenever rows are added or updated — running across a bounded `runtime.NumCPU()` worker pool on bulk imports with **linear-time Go RE2 regexes** and **triple infinite-loop prevention**.

### Desktop UI Walkthrough

1. Switch the Plugins dropdown to **Event Automations**. Click **+ New** and choose a starter template (`Regex Payee Cleanup`, `Auto-Categorize`, or `Memo by Amount`).
2. Select the trigger event (`on_transaction_imported` for bank statement imports only, `on_transaction_added`, or `on_transaction_updated`), priority order, and write `def handle(tx):` (with `tx["event"]` exposed to scripts) returning `None` or a patch dict `{payee, category, memo, cleared}`.
3. Author scripts in the built-in **Starlark / Python Coding Pad** (shared across Import Parsers, Event Automations, and Price Fetchers) with syntax highlighting, line numbers, toggleable **Relative Line Numbers (`Rel #`)**, **Vim Mode (`Vim`)** supporting motions, edits, `:q`, `:w`, `:wq`, `:x`, `:set rnu`, `:set nu`, and **Full-Screen Mode (`Expand`)**.
4. Click **▶ Test Rule** to run the hook in sandbox (`500k` step limit, `1s` timeout) against a sample transaction and inspect the exact **Before → After** diff before saving. Enable or pause hooks anytime via the left-rail checkboxes.

![Event-Driven Starlark Automation Hooks editor with live Test Rule Before to After regex normalization diff](docs/media/11-plugins-automations.png)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Register an on_transaction_added hook
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  hook save --name "Normalize Merchant & Auto-Categorize Coffee" \
  --event on_transaction_added --priority 10 --script-file ./hooks/clean_coffee.star

# Dry-run test the hook without touching the ledger
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  hook test --script-file ./hooks/clean_coffee.star \
  --payee "BLUE BOTTLE COFFEE #104" --amount -14.75 --account "Amex Gold"
```

<details>
<summary>Verified JSON output — <code>hook test</code></summary>

```json
{
  "ok": true,
  "data": {
    "matched": true,
    "before": {
      "payee": "BLUE BOTTLE COFFEE #104",
      "account": "Amex Gold",
      "category": "",
      "amount": -14.75
    },
    "after": {
      "payee": "Blue Bottle Coffee",
      "account": "Amex Gold",
      "category": "Dining & Coffee",
      "amount": -14.75
    },
    "changes": {
      "category": "Dining & Coffee",
      "payee": "Blue Bottle Coffee"
    },
    "resolvedCategoryName": "Dining & Coffee"
  }
}
```

</details>

---

## 9. Unified Multi-Asset Portfolio, Trades & Sandboxed Price Fetchers

Schema `v18` models **Accounts** as containers, **Assets** (`cash` or `security`) as a shared catalog with up to `8` decimal places of share precision and `1e-6` unit price precision (`unit_price_micros`), and **Positions** as the true ledger leaves.

### Desktop UI Walkthrough

1. **Assets Catalog**: Open **Assets** to see every tracked cash currency and security grouped by **Asset Type** (e.g., *Global Equities*, *Bonds / Fixed Income*, *Real Estate / REITs*, *Cash & Equivalents*). Click **+ New Asset** to configure a security's quote currency, share precision, and valuation mode (`Manual`, `Live Ticker`, or `Price Fetcher Plugin`). Click any asset row to open **Asset Detail** for its positions, manual price snapshots, and price history.
2. **Multi-Position Brokerage Registers**: In an investment account like `IBKR Global`, click **+ Add Asset** to attach securities (`VWRA`, `AGGU`, `SGOV`, `VNQ`) alongside cash (`USD`). Use the **Asset Tag Filter** bar to slice the register, inspect live **Cash / Holdings / Total** KPIs, or switch the sidebar to **By Asset** to view a ticker across every brokerage.
3. **2-Leg Trade / Convert & Revalue to Market**: Click **Trade / Convert** to execute an atomic 2-leg swap (e.g., `IBKR Global · USD → IBKR Global · VWRA`) with an optional **Brokerage Fee** split line; Huey automatically derives the implied execution price and records a `source='trade'` price snapshot. On-budget securities also support **Revalue to Market** to realize unrealized gains/losses into *To Be Budgeted*.
4. **Privacy-Preserving Starlark Price Fetchers**: Open **Plugins → Price Fetchers** to author custom `def fetch(ticker, params, currency):` scripts (JSON API, HTML regex, or static fund NAV). Scripts receive **only** `(ticker, params, currency)` — never your balances, share counts, or account names. Outbound `http_get` enforces HTTPS-only, blocks private/loopback/CGNAT/metadata IPs (immune to DNS rebinding), strips cross-origin credentials, caps responses at `1 MiB`, and enforces a shared `5s` timeout. Click **▶ Test Fetch** for a live `QUOTE OK` check, then **Refresh All Prices & FX** from the sidebar or Assets view.

![Unified Assets catalog displaying tracked cash FX currencies and priced securities grouped by Asset Type with market values](docs/media/07-assets-catalog.png)

![Multi-position brokerage register (IBKR Global) with Asset Tag Filter, Cash/Holdings/Total KPIs, and 2-leg VWRA trade](docs/media/05-register-multi-position.png)

![Switching Sidebar hierarchy between By Account and By Asset, then opening the 2-leg Trade / Convert brokerage swap modal](docs/media/flow-05-trade-convert.gif)

![Sandboxed Starlark Price Fetcher editor with privacy-preserving (ticker, params, currency) sandbox and live QUOTE OK test](docs/media/12-plugins-price-fetchers.png)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# List all cash currencies and priced securities
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db assets list

# Attach a security position to a brokerage account with opening cost basis
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  positions create --account "IBKR Global" --asset VWRA --on-budget=false \
  --in-allocation=true --asset-class "Global Equities" \
  --opening-qty 420 --opening-price 121.40 --opening-date 2026-06-05

# Execute an atomic 2-leg brokerage buy with a $2.50 brokerage fee
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  transactions trade --from-position "IBKR Global:USD" --from-qty 3370.00 \
  --to-position "IBKR Global:VWRA" --to-qty 25 \
  --fee 2.50 --fee-category "Brokerage Fees" \
  --date 2026-12-04 --cleared Cleared --memo "December global equity DCA buy"

# Save & dry-run test a Starlark Price Fetcher plugin
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  price-fetchers save --name "Custom Fund NAV Fetcher" --script-file ./price-fetchers/fund_nav.star

HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  price-fetchers test --script-file ./price-fetchers/fund_nav.star \
  --ticker GLOBAL-MMF --currency SGD
```

<details>
<summary>Verified JSON output — <code>transactions trade</code> &amp; <code>price-fetchers test</code></summary>

```json
{
  "ok": true,
  "data": {
    "fromTx": {
      "accountName": "IBKR Global",
      "assetCode": "USD",
      "date": "2026-12-04",
      "amountMinor": -337250,
      "payeeName": "Transfer : IBKR Global · VWRA",
      "categoryId": "Category/__Split__",
      "memo": "December global equity DCA buy"
    },
    "toTx": {
      "accountName": "IBKR Global",
      "assetCode": "VWRA",
      "date": "2026-12-04",
      "quantityScaled": 250000,
      "unitPriceMicros": 134800000,
      "baseAmountMinor": 337000,
      "payeeName": "Transfer : IBKR Global · USD"
    }
  }
}
```

```json
{
  "ok": true,
  "data": {
    "ok": true,
    "price": 1.4825,
    "currency": "SGD"
  }
}
```

</details>

---

## 10. Analytics — Cash Flow, Net Worth & Custom Timeframe Picker

### Desktop UI Walkthrough

1. Open **Analytics → Cash Flow & Net Worth**.
2. Use the shared **Timeframe Picker** to switch between presets (`All Dates` by default, `This Month`, `Latest 3/6/12 Months`, `This Year`, `Last Year`) or any custom inclusive `YYYY-MM..YYYY-MM` range — Huey remembers your last chosen timeframe across views and restarts.
3. Inspect the 4-cell KPI strip (**Total Income**, **Total Expense**, **Net Savings**, **Savings Rate**) and 4 hand-crafted SVG charts:
   - **Net Worth Over Time**: Hover anywhere along the curve for an interactive crosshair readout separating **Net Worth**, **On-Budget Cash**, and **Tracking / Investments** (valued using dated `asset_prices` and FX snapshots).
   - **Monthly Income vs Expense** grouped bar chart.
   - **Spending by Master Category** horizontal bars.
   - **Top Payees** (top 8 gross outflow payees, including split sub-payees).

![Analytics Cash Flow & Net Worth dashboard with KPI strip, Net Worth Over Time curve, Monthly Income vs Expense, Category Spending, and Top Payees](docs/media/08-analytics-cashflow.png)

### Headless CLI Walkthrough (`huey-cli`)

```bash
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  report --period 6m
```

<details>
<summary>Verified JSON output — <code>report --period 6m</code> (summary)</summary>

```json
{
  "ok": true,
  "data": {
    "currencyCode": "USD",
    "startMonth": "2026-07",
    "endMonth": "2026-12",
    "totalIncome": 114844000,
    "totalExpense": 34473050,
    "netSavings": 80370950,
    "savingsRate": 70,
    "onBudgetBalance": 83367860,
    "trackingBalance": 166816500,
    "netWorth": 250184360,
    "categorySpending": [
      { "name": "Housing & Fixed", "amount": 17361000, "percentage": 50.4 },
      { "name": "Long-Term Reserves", "amount": 11000000, "percentage": 31.9 },
      { "name": "Daily Living", "amount": 4567950, "percentage": 13.3 },
      { "name": "Lifestyle & Travel", "amount": 1501300, "percentage": 4.4 }
    ]
  }
}
```

</details>

---

## 11. Asset Allocation, Age Formulas & Instant New-Cash Rebalancing

### Desktop UI Walkthrough

1. Open **Analytics → Asset Allocation**. Review the **Portfolio Composition** stacked SVG bar (showing **Fixed vs. Variable** split, Current vs. Target markers, and palette colors harmonized with all 5 app themes).
2. **Formula-Based Target Rules**: Enter your **Age** and select a rule (`custom`, `formula`, `110-age`, `100-age`, `120-age`). Huey's safe recursive-descent formula parser supports `+`, `-`, `*`, `/`, `age`, `min(...)`, `max(...)`, and `clamp(x, lo, hi)`. Leave any class formula blank to auto-split remaining basis points (`100% - sum(formulas)`) evenly.
3. **Instant 0ms New-Cash Rebalancer**: Type an amount into **New Cash to Invest** (e.g., `5000`) or adjust your **Age** — the **Recommended Rebalance Actions** plan updates instantaneously client-side, showing exact `INVEST CASH` and `SELL / MOVE` amounts to eliminate drift.
4. **Holdings & Budget Reserve Links**: Link on-budget reserve categories (like *Emergency Fund*) to *Cash & Equivalents* so they count toward your total allocation, and toggle brokerage accounts between **Holdings-Valued** and **Ledger Remainder → Cash**.

![Asset Allocation & Formula-Based Rebalancing Planner showing KPI strip, Portfolio Composition bar (Fixed/Variable split & Current vs. Target markers), and age = 33 formula planner with +$5,000 New Cash input](docs/media/09-analytics-allocation.png)

![Instant 0ms client-side Asset Allocation rebalancing as New Cash to Invest and investor age change](docs/media/flow-06-allocation-rebalance.gif)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Configure age-driven formula targets
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  allocation set-targets --age 33 --rule formula \
  --formula "Global Equities=clamp(100 - age, 50, 75)" \
  --formula "Bonds / Fixed Income=age - 18" \
  --formula "Social Security / CPF=10" \
  --formula "Real Estate / REITs=8" \
  --formula "Cash & Equivalents=" \
  --formula Alternatives=0

# Compute portfolio drift and rebalance actions with +$5,000 fresh cash
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  allocation show --new-cash 5000
```

<details>
<summary>Verified JSON output — <code>allocation show --new-cash 5000</code> (rebalance actions)</summary>

```json
{
  "ok": true,
  "data": {
    "baseCurrency": "USD",
    "totalBaseMinor": 16731650,
    "newCashMinor": 500000,
    "projectedBaseMinor": 17231650,
    "userAge": 33,
    "ageRule": "formula",
    "actions": [
      { "fromClassName": "Cash & Equivalents", "toClassName": "Global Equities", "amountBaseMinor": 3864050 },
      { "fromClassName": "Social Security / CPF", "toClassName": "Global Equities", "amountBaseMinor": 1682555 },
      { "fromClassName": "Social Security / CPF", "toClassName": "Bonds / Fixed Income", "amountBaseMinor": 498080 },
      { "fromClassName": "New Cash", "toClassName": "Bonds / Fixed Income", "amountBaseMinor": 124668 },
      { "fromClassName": "New Cash", "toClassName": "Real Estate / REITs", "amountBaseMinor": 375332 }
    ]
  }
}
```

</details>

---

## 12. Multi-Currency & Canonical FX Rates

Huey seeds 8 default currencies (`USD`, `CHF`, `SGD`, `EUR`, `GBP`, `JPY`, `AUD`, `CAD`) and supports any 3-letter ISO 4217 currency with automatic decimal precision (`0 dp` for `JPY`/`KRW`/`VND`, `3 dp` for `BHD`/`KWD`/`OMR`, `2 dp` for standard currencies).

### Desktop UI Walkthrough

1. Click **FX Rates** in the sidebar (or open **Assets**) to view, add, or manually override exchange rates.
2. Live FX rates refresh automatically on unlock and every hour via a no-key failover chain (`open.er-api.com` → `frankfurter.app`, or a custom `HUEY_FX_API_URL`), gracefully preserving cached rates when offline.
3. Open **Settings → General & Vault → Base Currency** to switch your reporting currency at any time. Because Huey stores canonical USD-anchored FX metadata rather than mutating historical rates in place, repeated round-trips (`USD → SGD → CHF → JPY → USD`) recover bit-for-bit identically.

### Headless CLI Walkthrough (`huey-cli`)

```bash
# List tracked currencies and exchange rates
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db fx list

# Manually set a rate, refresh live rates, or switch base reporting currency
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db fx set --currency EUR --rate 1.085
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db fx refresh
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db fx set-base --currency SGD
```

<details>
<summary>Verified JSON output — <code>fx list</code></summary>

```json
{
  "ok": true,
  "data": [
    { "currencyCode": "USD", "rateToBase": 1, "updatedAt": "2026-12-07T01:10:17Z" },
    { "currencyCode": "AUD", "rateToBase": 0.65, "updatedAt": "2026-12-07T01:10:17Z" },
    { "currencyCode": "CAD", "rateToBase": 0.72, "updatedAt": "2026-12-07T01:10:17Z" }
  ]
}
```

</details>

---

## 13. Legacy Budget Import & Multi-Currency Merge

Migrating decades of envelope budgeting history takes seconds — including merging multiple single-currency legacy budgets (e.g., a `CHF` budget and an `SGD` budget) into one unified multi-currency Huey ledger.

### Desktop UI Walkthrough

1. When Huey detects unimported legacy budget folders on disk, a **Legacy Budget Detection Banner** appears at the top of the workspace (and in **Settings → General & Vault → Legacy Budget Import**).
2. Click **Review & Import** (or **Browse Folder…** to locate a bundle manually). Huey previews account, category, and transaction counts after replaying vector-clock diff logs with path-traversal protection.
3. Click **Import & Merge**. Huey maps Legacy Debt categories, reconciles foreign monthly budgets into your unified base currency, and tracks imported sources so re-imports are safe and transparent.

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Import and merge one or more legacy budget bundles into a unified ledger
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  import --type legacy -f ~/Documents/Budgets/CHF_Budget -f ~/Documents/Budgets/SGD_Budget \
  --base-currency USD --name "Unified Household"
```

---

## 14. Settings — 5 Themes, Point-in-Time Backups, Vault Rekey & Live Sync

### Desktop UI Walkthrough

1. **Appearance**: Open **Settings → General & Vault** and click any of the 5 theme cards (**Zürich**, **Nostalgia**, **Midnight**, **Forest**, **Silicon Valley**) for an instant CSS token swap (persisted across restarts).
2. **Rename Vault File & Ledger**: Inside the **Vault** card, rename the active `.huey.db` file on disk (atomically moving `.huey.db`, `.salt`, and its encrypted `backups/` folder while verifying `PRAGMA integrity_check` and updating recent vaults) or rename the **Ledger** title shown in the sidebar.
3. **Point-in-Time Encrypted Backups**: Enter a label (e.g., `Pre-Q4 Rebalance`) and click **Create Snapshot**. Each snapshot is a consistent, independently salted Adiantum copy stored alongside your vault. Destructive operations (`pre-rekey`, `pre-bulk-delete`, `pre-payee-merge`, `pre-restore`) automatically create safety snapshots (auto-pruned to 30; manual snapshots are never pruned). Click **Restore** to roll back atomically, or `Shift+Click` to bulk-delete old snapshots.
4. **Dynamic Atomic Vault Rekey (`Change Passphrase`)**: Enter your current and new passphrases. Huey verifies your current passphrase in constant time, creates a `pre-rekey` snapshot, dynamically enumerates every table from `sqlite_master` into a freshly encrypted file with a new 32-byte salt, runs `PRAGMA integrity_check`, and swaps atomically.
5. **Real-Time Live Sync**: Leave the desktop app open while running `huey-cli` scripts against the same `.huey.db` file. Huey's background watcher detects `PRAGMA data_version` and inode changes every `750ms`, pulses the sidebar `LIVE SYNC` badge, and refreshes the active view without interrupting open forms or modals.

![Settings & Vault view featuring Appearance (5 theme cards), Vault Spec, Change Passphrase, Base Currency, and Legacy Budget Import](docs/media/13-settings-general-backups.png)

### Headless CLI Walkthrough (`huey-cli`)

```bash
# Rename the active vault file (.huey.db + .salt + backups/) or ledger name
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  vault rename --name "family-finance"
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/family-finance.huey.db \
  budget rename --name "Family Household 2026"

# Create a labeled encrypted backup snapshot
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  backup create --label "Pre-Q4 Rebalance"

# List manual and automatic snapshots
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  backup list

# Restore a snapshot atomically (creates a pre-restore safety snapshot first)
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  backup restore --id <snapshotID>

# Inspect vault metadata, schema version, and live monthly summary
HUEY_PASSPHRASE='***' huey-cli --vault ~/Documents/Huey/global-household.huey.db \
  status --month 2026-12
```

<details>
<summary>Verified JSON output — <code>backup create</code> &amp; <code>status</code></summary>

```json
{
  "ok": true,
  "data": {
    "id": "20261207-011026-890_manual_pre-q4-rebalance",
    "label": "Pre-Q4 Rebalance",
    "auto": false,
    "createdAt": "2026-12-07T01:10:26.890715Z",
    "sizeBytes": 475136
  }
}
```

```json
{
  "ok": true,
  "data": {
    "accountCount": 7,
    "dataVersion": 1,
    "fxRateCount": 8,
    "monthSummary": {
      "currencyCode": "USD",
      "month": "2026-12",
      "netWorth": 250184340,
      "onBudgetCash": 83367840,
      "toBeBudgeted": 70951200,
      "totalBudgeted": 6150000,
      "totalActivity": -3341550,
      "totalAvailable": 12416640,
      "trackingBalance": 166816500
    },
    "vault": {
      "path": "~/Documents/Huey/global-household.huey.db",
      "schemaVersion": "18",
      "cipher": "Adiantum (XChaCha12-AES-NH-Poly1305) · Argon2id",
      "budgetCount": 1
    }
  }
}
```

</details>

---

## Keyboard Shortcuts & Pointer Gestures

| Context | Key / Gesture | Behavior |
| --- | --- | --- |
| **Global** | `Escape` | Closes topmost modal, confirm dialog, popover, autocomplete, context menu, or cancels inline edit. |
| **Budget Grid** | `Enter` / `Tab` / `Shift+Tab` | Evaluates mini-calculator expression (`+150`, `*2`, `=500`) and steps to next/previous cell. |
| **Budget Grid** | Pointer drag / Double-click resizer | Reorder categories & master groups; drag Category column width (`180–480px`), double-click to reset (`268px`). |
| **Register** | `Tab` / `Shift+Tab` / `Enter` | Keyboard-first Quick Add & inline row editing across columns. |
| **Register / Payees / Backups / Parser Preview** | `Shift+Click` · `Cmd/Ctrl+Click` | Range-select or toggle individual rows for bulk actions. |
| **Register** | `Right-Click` · Drag column edge | Multi-row context menu; resize persisted column widths (double-click resets). |
| **Power Search** | `↑` / `↓` / `Enter` / `Backspace` | Navigate grouped suggestions, commit filter chip, or remove last chip. |
| **Custom Select & Date** | `↑` / `↓` / `Enter` / type letters | Fuzzy-filter options or step date by ±1 day (`YYYY-MM-DD`). |
| **Starlark Editors** | `Tab` · `Expand` · `Vim` · `Rel #` | Inserts 4 spaces; toggles full-screen, Vim mode (`:q`, `:w`, `:wq`, `:x`, `:set rnu`, `:set nu`), and hybrid relative line numbers. |

---

## Full `huey-cli` Command Reference

**Usage**: `huey-cli [global flags] <command> [subcommand] [flags]`

- **Global Flags** *(before `<command>`)*: `--vault <path>`, `--passphrase-env <VAR>` (default `HUEY_PASSPHRASE`), `--passphrase-stdin`, `--budget <id|name>`, `--pretty`
- **JSON Envelope**: `{"ok":true,"data":...}` on success · `{"ok":false,"error":"..."}` on failure
- **Exit Codes**: `0` (OK) · `1` (runtime error) · `2` (usage / flag error)
- **Amounts**: Decimal major units (e.g., `-45.50`, `1200.00`). Position references accept `<id>`, `Account:Asset`, `Account · Asset`, or `Account/Asset`.

| Command | Aliases | Subcommands & Key Flags |
| --- | --- | --- |
| `vault` | — | `create [--path] [--budget-name] [--currency USD] [--defaults]` · `rename --name <new-name>` |
| `status` | — | `[--month YYYY-MM]` |
| `backup` | `backups` | `list\|ls` · `create [--label]` · `restore --id` · `delete\|rm --id` |
| `accounts` | — | `list` · `create --name [--type] [--currency] [--on-budget] [--starting-balance]` · `update --account` · `reconcile --account --balance [--date] [--category] [--no-adjustment]` |
| `assets` | `asset` | `list\|ls` · `save --code [--kind cash\|security] [--quote-currency] [--precision] [--mode manual\|live_ticker\|price_plugin] [--unit-price] [--ticker] [--plugin] [--params]` · `delete` · `refresh` · `prices` · `set-price` |
| `positions` | `position`, `pos` | `list\|ls` · `create --account --asset [--on-budget] [--in-allocation] [--opening-qty] [--opening-price]` · `update` · `delete` · `reconcile` · `revalue` |
| `transactions` | `tx` | `list [--account] [--position] [--asset] [--month] [--category] [--uncategorized] [--search] [--limit] [--offset]` · `add` · `update` · `trade --from-position --from-qty --to-position --to-qty [--fee] [--fee-category]` · `delete` · `bulk-update --ids` · `bulk-delete --ids` · `matches` · `approve-match` · `reject-match` · `clear` · `set-fx` · `import-json <file\|->` |
| `budget` | — | `show [--month]` · `rename --name <new-name>` · `set --category (--amount \| --delta)` · `set-autofill --category --mode none\|target\|recurring\|avg [--target] [--avg-months]` · `auto [--month]` · `zero-out [--mode budgeted\|available] [--dry-run]` |
| `categories` | — | `list` · `create --name [--group]` · `merge --source --target` · `move --category --master [--index]` · `reorder-master` · `hide [--hidden\|--unhide]` |
| `payee` | `payees` | `list\|ls [--duplicates \| --similar [--threshold 0.76]]` · `duplicates` · `similar` · `rename --id --name` · `merge --sources (--target \| --target-name)` · `delete --id` |
| `import` | — | `--type legacy (-f <path>...) [--base-currency] [--name] [--force]` · `--type starlark --parser <id\|name\|path.star> [--account] -f <file> [--dry-run] [--skip-duplicates=true]` |
| `parsers` | — | `list` · `save --name --script <file.star\|-> [--account] [--file-types]` · `delete --id` · `export --id [--out]` |
| `hook` | `hooks` | `list` · `save --name [--event on_transaction_added\|on_transaction_updated\|on_transaction_imported] (--script \| --script-file) [--priority]` · `toggle --id --enabled` · `delete --id` · `export` · `test [--event]` |
| `price-fetchers` | `price-fetcher` | `list` · `save --name (--script \| --script-file)` · `delete --id` · `export` · `test [--ticker] [--params] [--currency]` |
| `report` | `reports` | `[--period 6m\|12m\|24m\|all\|YYYY-MM..YYYY-MM] [--start YYYY-MM] [--end YYYY-MM]` |
| `allocation` | — | `show [--new-cash 0]` · `link-category` · `set-holding` · `set-account-mode` · `refresh-prices [--dry-run]` · `delete-holding` · `set-targets [--age] [--rule] [--target ...] [--formula ...]` |
| `fx` | — | `list` · `refresh` · `set --currency --rate` · `set-base --currency` · `add --currency [--rate]` · `remove\|rm\|delete --currency` |

### Environment Variables

| Variable | Purpose |
| --- | --- |
| `HUEY_DATA_DIR` | Overrides per-user config/data directory (default `<UserConfigDir>/HueyFinance`, mode `0700`). |
| `HUEY_WORKSPACE_DIR` | Overrides workspace directory scanned for vaults (`none` disables). |
| `HUEY_VAULT` | Default encrypted vault path for `huey-cli` when `--vault` is omitted. |
| `HUEY_PASSPHRASE` | Default env var read by `huey-cli` for vault passphrase. |
| `HUEY_DISABLE_LIVE_FX` | Set to `1` to disable background live FX fetching (offline deterministic mode). |
| `HUEY_FX_API_URL` | Custom JSON FX provider URL template (`%s` = base currency). |
| `HUEY_DISABLE_LIVE_PRICES` | Set to `1` to disable live ticker & price plugin network calls. |

---

## Testing Matrix

Every test suite enforces real accounting, security, concurrency, and query-plan invariants.

| Layer | Command | Verified Invariants |
| --- | --- | --- |
| **Unit & Race** | `go test -race ./...` | Exact integer accounting (`ToBeBudgeted + TotalAvailable == OnBudgetCash`), canonical FX 100-hop exact round-trips, covering index `EXPLAIN QUERY PLAN` assertions, rollover/autofill, multi-asset trades, Starlark sandboxes & SSRF blocking, CLI parity. |
| **Fuzzing** | `go test -fuzz=<Target> -fuzztime=3s <pkg>` | `FuzzSearchQueryParser`, `FuzzSimilarPayeesNormalization`, `FuzzAutomationHookRuntime`, `FuzzCLIFlagAndArgParsing`, `FuzzVaultPasswordValidationAndHelpers`, `FuzzBudgetMathAccountingIdentity`, `FuzzLegacyVectorClock`, `FuzzLegacyParseJSON`. |
| **Chaos & Concurrency** | `go test -race ./internal/vault ./cmd/huey-cli` | Malformed JSON, `NaN`/`Inf` rejection, SQLi/XSS literal survival, wrong passphrases, dynamic vault rekey, and multi-goroutine concurrent CLI reads/writes. |
| **Playwright E2E** | `pnpm exec playwright test` | Full desktop UI walkthroughs against `--http-uat` loopback bridge across all 5 themes. |
