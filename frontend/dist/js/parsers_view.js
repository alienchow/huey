/**
 * 05 Import Parser Plugins View (`parsers_view.js`).
 * Sandboxed Starlark Import Parser Studio & Live Test / Import Workbench
 * supporting CSV, HTML tables, and PDF bank statements.
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr, formatMoney } from './format.js';
import { confirmDialog, showToast, downloadStarlarkScript, bindPluginListOrderControls } from './ui.js';
import { createAutomationsPanelController } from './automations_panel.js';
import { createPriceFetchersPanelController } from './price_fetchers_panel.js';
import { formatScaledUnits } from './assets_view.js';
import { getMascotSrc } from './theme.js';
import { mountStarlarkEditor } from './starlark_editor.js';

const STARTER_TEMPLATES = {
  csv: {
    name: 'Generic Bank CSV',
    description: 'Parses standard bank CSV exports with Date, Payee/Description, Memo, and Amount columns.',
    fileTypes: 'csv,txt',
    sampleFilename: 'bank-export.csv',
    script: `def parse(content, meta):
    rows = csv_parse_dicts(content)
    txs = []
    for r in rows:
        date_raw = r.get("Date") or r.get("date") or ""
        date = parse_date(date_raw, "2006-01-02") or parse_date(date_raw, "02/01/2006")
        if not date:
            continue
        amt = parse_amount(r.get("Amount") or r.get("amount") or "0")
        payee = (r.get("Payee") or r.get("Description") or r.get("Merchant") or "").strip()
        memo = (r.get("Memo") or r.get("Notes") or r.get("Reference") or "").strip()
        category = (r.get("Category") or "").strip()
        ext_id = (r.get("ID") or r.get("Reference") or "").strip()
        txs.append({
            "date": date,
            "amount": amt,
            "payee": payee,
            "memo": memo,
            "category": category,
            "cleared": "Cleared",
            "external_id": ext_id,
        })
    return txs
`,
  },
  xls: {
    name: 'Excel Statement (.xls)',
    description: 'Parses binary .xls spreadsheets (auto-extracted to CSV) with Date, Description, Withdrawal/Deposit, or Amount columns.',
    fileTypes: 'xls,csv',
    sampleFilename: 'statement.xls',
    script: `def parse(content, meta):
    # Binary .xls files are auto-extracted to CSV text (meta["is_xls"] == True).
    rows = csv_parse_dicts(content)
    txs = []
    for r in rows:
        date_raw = r.get("Date") or r.get("Transaction Date") or ""
        date = parse_date(date_raw, "2006-01-02") or parse_date(date_raw, "02 Jan 2006") or parse_date(date_raw, "02/01/2006")
        if not date:
            continue
        withdrawal = parse_amount(r.get("Withdrawal") or "0")
        deposit = parse_amount(r.get("Deposit") or "0")
        amt = deposit - withdrawal if (withdrawal or deposit) else parse_amount(r.get("Amount") or "0")
        payee = (r.get("Description") or r.get("Transaction Description") or r.get("Payee") or "").strip()
        txs.append({
            "date": date,
            "amount": amt,
            "payee": payee,
            "cleared": "Cleared",
        })
    return txs
`,
  },
  html: {
    name: 'HTML Bank Table',
    description: 'Extracts statement rows from HTML <table> elements (e.g. saved online banking pages).',
    fileTypes: 'html,htm',
    sampleFilename: 'statement.html',
    script: `def parse(content, meta):
    rows = html_tables(content)
    txs = []
    for row in rows:
        if len(row) < 3:
            continue
        date = parse_date(row[0], "2006-01-02") or parse_date(row[0], "02/01/2006") or parse_date(row[0], "02 Jan 2006")
        if not date:
            continue
        payee = row[1].strip()
        amt = parse_amount(row[-1])
        memo = row[2].strip() if len(row) > 3 else ""
        txs.append({
            "date": date,
            "amount": amt,
            "payee": payee,
            "memo": memo,
            "cleared": "Cleared",
        })
    return txs
`,
  },
  pdf: {
    name: 'PDF Statement Regex',
    description: 'Parses auto-extracted text from PDF credit card or bank statements via regex.',
    fileTypes: 'pdf,txt',
    sampleFilename: 'statement.pdf',
    script: `def parse(content, meta):
    # For .pdf uploads, Huey automatically extracts text into \`content\` (meta["is_pdf"] == True).
    txs = []
    # Example line format: 2026-11-15  GROCERY MARKET  -48.20
    matches = regex_findall(r"(\\d{4}-\\d{2}-\\d{2})\\s+(.+?)\\s+([-+]?\\d[\\d,]*\\.\\d{2})", content)
    for m in matches:
        date = parse_date(m[0], "2006-01-02")
        if not date:
            continue
        txs.append({
            "date": date,
            "payee": m[1].strip(),
            "amount": parse_amount(m[2]),
            "memo": "PDF import · " + meta.get("filename", ""),
            "cleared": "Cleared",
        })
    return txs
`,
  },
  txt: {
    name: 'Raw Text Line-by-Line',
    description: 'Parses plain-text or custom pipe/tab-delimited statements line by line.',
    fileTypes: 'txt',
    sampleFilename: 'statement.txt',
    script: `def parse(content, meta):
    # Example lines:
    # 2026-12-01 | Harbor Coffee | -6.50 | Morning latte
    # 2026-12-02 | City Market | -48.20 | Weekly groceries
    txs = []
    for raw in content.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        parts = [p.strip() for p in line.split("|")]
        if len(parts) < 3:
            continue
        date = parse_date(parts[0], "2006-01-02")
        if not date:
            continue
        txs.append({
            "date": date,
            "payee": parts[1],
            "amount": parse_amount(parts[2]),
            "memo": parts[3] if len(parts) > 3 else "",
            "cleared": "Cleared",
        })
    return txs
`,
  },
};

const FILE_TYPE_PRESETS = [
  { value: 'csv', label: 'CSV (.csv)' },
  { value: 'xls', label: 'Excel (.xls)' },
  { value: 'html,htm', label: 'HTML Table (.html, .htm)' },
  { value: 'pdf', label: 'PDF Statement (.pdf)' },
  { value: 'json', label: 'JSON (.json)' },
  { value: 'txt', label: 'Raw Text / Line-by-Line (.txt)' },
  { value: 'csv,xls,html,htm,pdf,json,txt', label: 'Any Supported Format' },
];

function buildFileTypeSelectOptions(currentVal) {
  const cur = String(currentVal || '').trim();
  const hasCur = !cur || FILE_TYPE_PRESETS.some((p) => p.value === cur);
  const items = hasCur
    ? FILE_TYPE_PRESETS
    : [{ value: cur, label: `Custom (${cur})` }, ...FILE_TYPE_PRESETS];
  return items
    .map((opt) => `<option value="${escapeAttr(opt.value)}" ${opt.value === cur ? 'selected' : ''}>${escapeHtml(opt.label)}</option>`)
    .join('');
}

function bytesToBase64(uint8) {
  let bin = '';
  const chunk = 0x8000;
  for (let i = 0; i < uint8.length; i += chunk) {
    bin += String.fromCharCode(...uint8.subarray(i, i + chunk));
  }
  return btoa(bin);
}

function utf8ToBase64(str) {
  return bytesToBase64(new TextEncoder().encode(String(str || '')));
}

function formatByteSize(bytes) {
  const n = Number(bytes || 0);
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

function formatPreviewAmount(tx, fallbackCcy) {
  if (tx.assetKind === 'security') {
    const qty = Number(tx.quantityScaled || 0);
    const prec = typeof tx.decimalPlaces === 'number' ? tx.decimalPlaces : 4;
    const code = (tx.assetCode || tx.currencyCode || fallbackCcy || '').toUpperCase();
    return `${qty > 0 ? '+' : ''}${formatScaledUnits(qty, prec)}${code ? ` ${code}` : ''}`;
  }
  const ccy = (tx.currencyCode || fallbackCcy || 'USD').toUpperCase();
  if (typeof tx.amount === 'number' && !Number.isNaN(tx.amount)) {
    return formatMoney(tx.amount, ccy, { showPlus: tx.amount > 0 });
  }
  if (typeof tx.amountMinor === 'number') {
    const dp = typeof tx.decimalPlaces === 'number' ? tx.decimalPlaces : 2;
    const milli = Math.round((tx.amountMinor / Math.pow(10, dp)) * 1000);
    return formatMoney(milli, ccy, { showPlus: milli > 0 });
  }
  return '—';
}

export function createParsersViewController() {
  let activeTab = 'parsers'; // 'parsers' | 'automations' | 'price-fetchers'
  const automationsPanel = createAutomationsPanelController();
  const priceFetchersPanel = createPriceFetchersPanelController();
  let parsers = [];
  let selectedParserId = ''; // '' = creating new parser
  let sortDir = 'asc';
  let draft = {
    id: '',
    name: '',
    description: '',
    accountId: '',
    fileTypes: 'csv,html,pdf',
    script: STARTER_TEMPLATES.csv.script,
  };
  let workbench = {
    accountId: '',
    filename: 'sample.csv',
    rawText: '',
    uploadedFile: null, // { name, size, base64 }
    skipDuplicates: true,
    preview: null, // PreviewImportParser response
    previewError: '',
    previewing: false,
    importResult: null, // { importedCount, skippedCount, errors }
    showExtractedText: false,
    selectedRowIndexes: new Set(),
    lastSelectedRowIdx: null,
  };
  let lastBudgetId = '';
  let localSeq = 0;
  let previewSeq = 0;
  let codeEditor = null;

  function cancelPendingPreview() {
    previewSeq += 1;
    workbench.previewing = false;
  }

  function destroyCodeEditor() {
    if (codeEditor) {
      codeEditor.destroy();
      codeEditor = null;
    }
  }

  function loadDraftFromParser(p, accounts, positions = []) {
    if (p) {
      selectedParserId = p.id;
      const targetVal = p.positionId ? `pos:${p.positionId}` : (p.accountId || '');
      draft = {
        id: p.id,
        name: p.name || '',
        description: p.description || '',
        accountId: targetVal,
        fileTypes: p.fileTypes || 'csv,html,pdf',
        script: p.script || '',
      };
      if (p.positionId && (positions || []).some((pos) => pos.id === p.positionId && !pos.hidden)) {
        workbench.accountId = `pos:${p.positionId}`;
      } else if (p.accountId && accounts.some((a) => a.id === p.accountId && !a.hidden)) {
        workbench.accountId = p.accountId;
      }
    } else {
      selectedParserId = '';
      const defaultAcc = accounts.find((a) => !a.hidden)?.id || '';
      draft = {
        id: '',
        name: '',
        description: '',
        accountId: defaultAcc,
        fileTypes: 'csv,html,pdf',
        script: STARTER_TEMPLATES.csv.script,
      };
      if (!workbench.accountId && defaultAcc) {
        workbench.accountId = defaultAcc;
      }
    }
  }

  async function render(container, ctx, { keepSelection = true } = {}) {
    localSeq += 1;
    cancelPendingPreview();
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    const { budget } = ctx;
    const accounts = Array.isArray(ctx.accounts) ? ctx.accounts : [];
    const openAccounts = accounts.filter((a) => !a.hidden);

    if (!budget) {
      container.innerHTML = `
        <div class="empty-state-panel" data-testid="parsers-empty-budget">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey mascot" class="empty-mascot" data-huey-mascot />
          <h2 class="empty-title">No Budget Selected</h2>
          <p class="empty-desc">Create a budget or import a legacy budget file to add CSV, HTML, and PDF statement parsers.</p>
        </div>
      `;
      return;
    }

    const buildPluginTypeSelectHtml = () => `
      <select
        id="plugins-type-select"
        class="select select-sm plugins-type-select"
        data-testid="plugins-type-select"
        aria-label="Plugin type"
      >
        <option value="parsers" ${activeTab === 'parsers' ? 'selected' : ''}>Import Parsers</option>
        <option value="automations" ${activeTab === 'automations' ? 'selected' : ''}>Event Automations</option>
        <option value="price-fetchers" ${activeTab === 'price-fetchers' ? 'selected' : ''}>Price Fetchers</option>
      </select>
    `;

    if (activeTab === 'automations' || activeTab === 'price-fetchers') {
      destroyCodeEditor();
      automationsPanel.destroy?.();
      priceFetchersPanel.destroy?.();
      const isAuto = activeTab === 'automations';
      const slotId = isAuto ? 'plugins-automations-slot' : 'plugins-price-fetchers-slot';
      container.innerHTML = `
        <div class="view-page" data-testid="parsers-view">
          <header class="view-header">
            <div class="view-header-left">
              <div class="view-title-row">
                <h1 class="view-title">Plugins</h1>
              </div>
            </div>
            <div class="view-header-actions reports-header-actions">
              ${buildPluginTypeSelectHtml()}
            </div>
          </header>
          <div id="${slotId}" data-testid="${slotId}"></div>
        </div>
      `;
      container.querySelector('#plugins-type-select')?.addEventListener('change', (e) => {
        const next = e.target.value;
        if (!next || next === activeTab) return;
        activeTab = next;
        render(container, ctx);
      });
      const slot = container.querySelector(`#${slotId}`);
      if (slot) {
        if (isAuto) {
          await automationsPanel.render(slot, {
            ...ctx,
            isStale: () => stale() || activeTab !== 'automations',
          });
        } else {
          await priceFetchersPanel.render(slot, {
            ...ctx,
            isStale: () => stale() || activeTab !== 'price-fetchers',
          });
        }
      }
      return;
    }

    if (lastBudgetId !== budget.id) {
      lastBudgetId = budget.id;
      selectedParserId = '';
      workbench = {
        accountId: openAccounts[0]?.id || '',
        filename: 'sample.csv',
        rawText: '',
        uploadedFile: null,
        skipDuplicates: true,
        preview: null,
        previewError: '',
        previewing: false,
        importResult: null,
        showExtractedText: false,
        selectedRowIndexes: new Set(),
        lastSelectedRowIdx: null,
      };
    }

    const alreadyMounted = Boolean(container.querySelector('[data-testid="parsers-view"]'));
    if (!alreadyMounted) {
      container.innerHTML = `<div class="view-loading">Loading Starlark import plugins…</div>`;
    }

    let list;
    try {
      list = await api.listImportParsers(budget.id);
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load import parsers')}</div>`;
      return;
    }

    if (stale()) return;

    parsers = Array.isArray(list) ? list : [];

    const positions = Array.isArray(ctx.positions) ? ctx.positions : [];
    if (!keepSelection) {
      if (parsers.length > 0) {
        loadDraftFromParser(parsers[0], accounts, positions);
      } else {
        loadDraftFromParser(null, accounts, positions);
      }
    } else if (selectedParserId) {
      const found = parsers.find((p) => p.id === selectedParserId);
      if (found) {
        // Keep current unsaved draft edits if user is editing the same parser
        if (draft.id !== found.id) {
          loadDraftFromParser(found, accounts, positions);
        }
      } else if (parsers.length > 0) {
        loadDraftFromParser(parsers[0], accounts, positions);
      } else {
        loadDraftFromParser(null, accounts, positions);
      }
    } else if (!alreadyMounted && parsers.length > 0) {
      loadDraftFromParser(parsers[0], accounts, positions);
    } else if (!workbench.accountId && openAccounts[0]) {
      workbench.accountId = openAccounts[0].id;
    }

    draw(container, ctx);
  }

  function getWorkbenchCurrency(ctx) {
    const accounts = Array.isArray(ctx.accounts) ? ctx.accounts : [];
    const openAccounts = accounts.filter((a) => !a.hidden);
    const positions = Array.isArray(ctx.positions) ? ctx.positions : [];
    const openPositions = positions.filter((p) => !p.hidden);
    const baseCcy = (ctx.budget?.currencyCode || 'USD').toUpperCase();
    const wbPos = String(workbench.accountId || '').startsWith('pos:')
      ? openPositions.find((p) => p.id === workbench.accountId.slice(4)) || null
      : null;
    const wbAccount = wbPos
      ? (openAccounts.find((a) => a.id === wbPos.accountId) || openAccounts[0])
      : (openAccounts.find((a) => a.id === workbench.accountId) || openAccounts[0]);
    return (wbPos
      ? (wbPos.assetKind === 'cash' ? wbPos.assetCode : (wbPos.quoteCurrency || baseCcy))
      : (wbAccount?.currencyCode || baseCcy)).toUpperCase();
  }

  function buildParserListHtml(ctx) {
    const accounts = Array.isArray(ctx.accounts) ? ctx.accounts : [];
    const positions = Array.isArray(ctx.positions) ? ctx.positions : [];
    return parsers.length > 0
      ? parsers.map((p) => {
          const isActive = p.id === selectedParserId;
          const types = String(p.fileTypes || 'csv')
            .split(',')
            .map((t) => t.trim().toUpperCase())
            .filter(Boolean)
            .slice(0, 4);
          const accName = p.accountName || accounts.find((a) => a.id === p.accountId)?.name || '';
          const targetPos = p.positionId ? positions.find((x) => x.id === p.positionId) : null;
          const defaultTargetLabel = accName
            ? (targetPos ? `${accName} · ${targetPos.assetCode}` : accName)
            : '';
          return `
            <button
              type="button"
              class="parser-list-item ${isActive ? 'active' : ''}"
              data-select-parser="${escapeAttr(p.id)}"
              data-testid="parser-item-${escapeAttr(p.id)}"
            >
              <div class="parser-item-top">
                <span class="parser-item-name"><span class="plugin-drag-grip" aria-hidden="true">⋮⋮</span>${escapeHtml(p.name)}</span>
                <span class="parser-item-badges">
                  ${types.map((t) => `<span class="parser-ext-badge">${escapeHtml(t)}</span>`).join('')}
                </span>
              </div>
              ${defaultTargetLabel ? `<div class="parser-item-meta">Default: ${escapeHtml(defaultTargetLabel)}</div>` : ''}
              ${p.description ? `<div class="parser-item-desc">${escapeHtml(p.description)}</div>` : ''}
            </button>
          `;
        }).join('')
      : `
        <div class="parser-list-empty" data-testid="parsers-list-empty">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
          <div class="parser-empty-title">No saved parsers yet</div>
          <div class="parser-empty-desc">Pick a starter template on the right or write a Starlark <code>parse(content, meta)</code> script.</div>
        </div>
      `;
  }

  function renderWorkbenchInputSlotHtml() {
    if (workbench.uploadedFile) {
      return `
        <div class="parser-uploaded-pill" data-testid="parser-uploaded-file-info">
          <span class="swiss-pill swiss-pill-emerald">FILE LOADED</span>
          <strong class="mono-text">${escapeHtml(workbench.uploadedFile.name)}</strong>
          <span class="mono-meta">${escapeHtml(formatByteSize(workbench.uploadedFile.size))} · Base64 ready</span>
        </div>
      `;
    }
    return `
      <div class="field">
        <label class="field-label" for="workbench-raw-text">OR PASTE RAW SAMPLE TEXT (CSV / HTML / JSON / TEXT)</label>
        <textarea
          id="workbench-raw-text"
          class="parser-raw-textarea mono-text"
          rows="5"
          placeholder="Paste sample CSV rows, HTML table snippet, or statement text here to dry-run your parser…"
          data-testid="parser-raw-input"
        >${escapeHtml(workbench.rawText)}</textarea>
      </div>
    `;
  }

  function renderWorkbenchStatusHtml() {
    const errHtml = workbench.previewError
      ? `<div class="inline-error" data-testid="parser-preview-errors">${escapeHtml(workbench.previewError)}</div>`
      : '';
    const impHtml = workbench.importResult
      ? `
        <div class="inline-success" data-testid="parser-import-result">
          Imported <strong>${Number(workbench.importResult.importedCount || 0)}</strong> transaction${workbench.importResult.importedCount === 1 ? '' : 's'}
          ${Number(workbench.importResult.skippedCount || 0) > 0 ? ` · Skipped <strong>${Number(workbench.importResult.skippedCount)}</strong> row${workbench.importResult.skippedCount === 1 ? '' : 's'}` : ''}.
        </div>
      `
      : '';
    return errHtml + impHtml;
  }

  function draw(container, ctx) {
    cancelPendingPreview();
    destroyCodeEditor();
    automationsPanel.destroy?.();
    priceFetchersPanel.destroy?.();
    const prevScrollTop = container.scrollTop;
    const accounts = Array.isArray(ctx.accounts) ? ctx.accounts : [];
    const openAccounts = accounts.filter((a) => !a.hidden);
    const positions = Array.isArray(ctx.positions) ? ctx.positions : [];
    const openPositions = positions.filter((p) => !p.hidden);
    const baseCcy = (ctx.budget?.currencyCode || 'USD').toUpperCase();

    const accountOptionsHtml = (selectedId, includeBlank = false) => {
      const blank = includeBlank ? `<option value="" ${!selectedId ? 'selected' : ''}>No default account</option>` : '';
      const opts = openAccounts.map((a) => {
        const ccy = (a.currencyCode || baseCcy).toUpperCase();
        const accPositions = openPositions
          .filter((pos) => pos.accountId === a.id)
          .sort((x, y) => {
            if (x.assetKind !== y.assetKind) return x.assetKind === 'cash' ? -1 : 1;
            return String(x.assetCode || '').localeCompare(String(y.assetCode || ''));
          });
        if (accPositions.length <= 1) {
          return `<option value="${escapeAttr(a.id)}" ${selectedId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml(ccy)})</option>`;
        }
        const posOpts = accPositions.map((pos) => {
          const val = `pos:${pos.id}`;
          const kindLabel = pos.assetKind === 'cash' ? 'Cash' : 'Security';
          return `<option value="${escapeAttr(val)}" ${selectedId === val ? 'selected' : ''}>${escapeHtml(a.name)} · ${escapeHtml(pos.assetCode)} (${kindLabel})</option>`;
        }).join('');
        return posOpts + `<option value="${escapeAttr(a.id)}" ${selectedId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (All / Multi-Asset)</option>`;
      }).join('');
      return blank + opts;
    };

    const parserListHtml = buildParserListHtml(ctx);
    const wbCcy = getWorkbenchCurrency(ctx);
    const previewTxs = Array.isArray(workbench.preview?.transactions) ? workbench.preview.transactions : [];
    const previewValidCount = typeof workbench.preview?.validCount === 'number'
      ? workbench.preview.validCount
      : previewTxs.filter((t) => !t.error).length;
    const selectedCount = workbench.selectedRowIndexes.size;
    const canImport = Boolean(workbench.preview && previewValidCount > 0 && !workbench.previewing);
    const importBtnLabel = !workbench.preview
      ? 'Import Transactions'
      : (selectedCount > 0 ? `Import Selected (${selectedCount})` : `Import All (${previewValidCount})`);

    container.innerHTML = `
      <div class="view-page" data-testid="parsers-view">
        <header class="view-header">
          <div class="view-header-left">
            <div class="view-title-row">
              <h1 class="view-title">Plugins</h1>
              <span class="swiss-tag mono-text">CSV · XLS · HTML · PDF</span>
            </div>
          </div>
          <div class="view-header-actions reports-header-actions">
            <select
              id="plugins-type-select"
              class="select select-sm plugins-type-select"
              data-testid="plugins-type-select"
              aria-label="Plugin type"
            >
              <option value="parsers" selected>Import Parsers</option>
              <option value="automations">Event Automations</option>
              <option value="price-fetchers">Price Fetchers</option>
            </select>
          </div>
        </header>

        <div class="parsers-layout">
          <!-- Left Rail: Saved Parsers + Starlark Sandbox Quick Reference -->
          <aside class="parsers-sidebar">
            <section class="panel-card" data-testid="parsers-list-card">
              <div class="panel-header">
                <div>
                  <h2 class="panel-title">Parsers (${parsers.length})</h2>
                </div>
                <div class="plugin-list-header-actions">
                  <button
                    type="button"
                    class="btn btn-ghost btn-xs"
                    id="parser-sort-btn"
                    data-testid="parser-sort-btn"
                    title="Sort parsers alphabetically (A–Z / Z–A)"
                    ${parsers.length < 2 ? 'disabled' : ''}
                  >${sortDir === 'asc' ? 'A–Z' : 'Z–A'}</button>
                  <button type="button" class="btn btn-primary btn-xs" id="parser-new-btn" data-testid="parser-new-btn">+ New</button>
                </div>
              </div>
              <div class="parsers-list-body">
                ${parserListHtml}
              </div>
            </section>

            <section class="panel-card parser-ref-card">
              <div class="panel-header">
                <div>
                  <h2 class="panel-title">Built-ins</h2>
                </div>
              </div>
              <div class="panel-body parser-ref-body">
                <div class="parser-ref-sig"><code>def parse(content, meta):</code></div>
                <div class="parser-ref-desc">Returns list of dicts: <code>{date, amount, payee?, memo?, category?, cleared?, external_id?}</code></div>
                <ul class="parser-ref-list">
                  <li><code>csv_parse(s, delim)</code> · <code>csv_parse_dicts(s)</code></li>
                  <li><code>html_tables(s)</code> · <code>html_text(s)</code></li>
                  <li><code>pdf_text(s)</code> · <code>json_parse(s)</code></li>
                  <li><code>regex_find</code> · <code>regex_findall</code> · <code>regex_sub</code></li>
                  <li><code>parse_date(s, layout)</code> · <code>parse_amount(s)</code></li>
                </ul>
                <div class="micro-hint">Limit: 5M steps · 5s timeout · <code>meta</code> includes <code>filename</code>, <code>ext</code>, <code>is_pdf</code>, <code>is_xls</code>, <code>account_currency</code>.</div>
              </div>
            </section>
          </aside>

          <!-- Right Workspace: Editor + Live Test & Import Workbench -->
          <div class="parsers-main">
            <!-- Panel 01: Parser Editor -->
            <section class="panel-card" data-testid="parser-editor-panel">
              <div class="panel-header">
                <div>
                  <h2 class="panel-title">${selectedParserId ? escapeHtml(draft.name || 'Untitled Parser') : 'New Parser'}</h2>
                </div>
                <div class="parser-tpl-bar">
                  <span class="micro-label">TEMPLATES</span>
                  <button type="button" class="btn btn-ghost btn-xs" data-load-template="csv" data-testid="parser-tpl-csv">Generic CSV</button>
                  <button type="button" class="btn btn-ghost btn-xs" data-load-template="xls" data-testid="parser-tpl-xls">Excel (.xls)</button>
                  <button type="button" class="btn btn-ghost btn-xs" data-load-template="html" data-testid="parser-tpl-html">HTML Table</button>
                  <button type="button" class="btn btn-ghost btn-xs" data-load-template="pdf" data-testid="parser-tpl-pdf">PDF Regex</button>
                  <button type="button" class="btn btn-ghost btn-xs" data-load-template="txt" data-testid="parser-tpl-txt">Raw Text</button>
                </div>
              </div>
              <div class="panel-body parser-editor-body">
                <div class="parser-meta-grid">
                  <div class="field">
                    <label class="field-label" for="parser-name">PARSER NAME</label>
                    <input id="parser-name" type="text" class="input input-sm" placeholder="e.g. Checking Statement CSV" value="${escapeAttr(draft.name)}" data-testid="parser-name-input" />
                  </div>
                  <div class="field">
                    <label class="field-label" for="parser-account">DEFAULT ACCOUNT</label>
                    <select id="parser-account" class="select select-sm" data-testid="parser-account-select">
                      ${accountOptionsHtml(draft.accountId, true)}
                    </select>
                  </div>
                  <div class="field">
                    <label class="field-label" for="parser-file-types">FILE TYPES</label>
                    <select id="parser-file-types" class="select select-sm" data-testid="parser-filetypes-input">
                      ${buildFileTypeSelectOptions(draft.fileTypes)}
                    </select>
                  </div>
                </div>
                <div class="field">
                  <label class="field-label" for="parser-desc">DESCRIPTION (OPTIONAL)</label>
                  <input id="parser-desc" type="text" class="input input-sm" placeholder="Short note on statement format or bank portal export steps…" value="${escapeAttr(draft.description)}" data-testid="parser-desc-input" />
                </div>
                <div class="field">
                  <div class="parser-code-label-row">
                    <label class="field-label" for="parser-script">STARLARK SCRIPT</label>
                    <span class="micro-hint">Tab inserts 4 spaces · Test unsaved changes directly in Workbench below</span>
                  </div>
                  <textarea
                    id="parser-script"
                    class="code-textarea"
                    rows="14"
                    spellcheck="false"
                    data-testid="parser-script-input"
                  >${escapeHtml(draft.script)}</textarea>
                </div>
                <div class="inline-error hidden" id="parser-editor-error" data-testid="parser-editor-error"></div>
                <div class="parser-editor-footer">
                  <div>
                    ${selectedParserId ? `<button type="button" class="btn btn-danger-outline btn-sm" id="parser-delete-btn" data-testid="parser-delete-btn">Delete Parser</button>` : ''}
                  </div>
                  <div class="parser-editor-footer-actions">
                    <button type="button" class="btn btn-ghost btn-sm" id="parser-export-btn" data-testid="parser-export-btn">Export .star</button>
                    <button type="button" class="btn btn-primary btn-sm" id="parser-save-btn" data-testid="parser-save-btn">
                      ${selectedParserId ? 'Save Changes' : 'Save Parser'}
                    </button>
                  </div>
                </div>
              </div>
            </section>

            <!-- Panel 02: Live Test & Import Workbench -->
            <section class="panel-card" data-testid="parser-workbench-panel">
              <div class="panel-header">
                <div>
                  <h2 class="panel-title">Test &amp; Import</h2>
                </div>
                <span class="mono-meta" id="workbench-ccy-badge">${escapeHtml(wbCcy)}</span>
              </div>
              <div class="panel-body parser-workbench-body">
                <div class="parser-wb-controls">
                  <div class="field">
                    <label class="field-label" for="workbench-account">IMPORT INTO ACCOUNT</label>
                    <select id="workbench-account" class="select select-sm" data-testid="workbench-account-select">
                      ${accountOptionsHtml(workbench.accountId, false)}
                    </select>
                  </div>
                  <div class="field">
                    <label class="field-label" for="workbench-file">UPLOAD STATEMENT FILE</label>
                    <div class="parser-file-row">
                      <label for="workbench-file" class="input input-sm parser-file-picker">
                        <span class="parser-file-btn">Choose File</span>
                        <span class="parser-file-name">${escapeHtml(workbench.uploadedFile ? workbench.uploadedFile.name : 'No file selected')}</span>
                      </label>
                      <input
                        id="workbench-file"
                        type="file"
                        accept=".csv,.xls,.html,.htm,.pdf,.txt,.json"
                        class="hidden"
                        data-testid="parser-file-input"
                      />
                      <span id="workbench-clear-file-slot">${workbench.uploadedFile ? `<button type="button" class="btn btn-ghost btn-xs" id="workbench-clear-file-btn" data-testid="parser-clear-file-btn">Clear</button>` : ''}</span>
                    </div>
                  </div>
                  <div class="field">
                    <label class="field-label" for="workbench-filename">FILENAME (FOR META)</label>
                    <input
                      id="workbench-filename"
                      type="text"
                      class="input input-sm mono-text"
                      value="${escapeAttr(workbench.uploadedFile ? workbench.uploadedFile.name : workbench.filename)}"
                      ${workbench.uploadedFile ? 'readonly' : ''}
                      data-testid="parser-filename-input"
                    />
                  </div>
                </div>

                <div id="workbench-input-slot">
                  ${renderWorkbenchInputSlotHtml()}
                </div>

                <div class="parser-wb-actions">
                  <button type="button" class="btn btn-secondary btn-sm" id="parser-preview-btn" data-testid="parser-preview-btn" ${workbench.previewing ? 'disabled' : ''}>
                    ${workbench.previewing ? 'Running…' : 'Preview Parse'}
                  </button>
                  <label class="checkbox-label">
                    <input type="checkbox" id="workbench-skip-dups" ${workbench.skipDuplicates ? 'checked' : ''} data-testid="parser-skip-dups" />
                    <span>Skip duplicates</span>
                  </label>
                  <div class="alloc-ctrl-spacer"></div>
                  <button type="button" class="micro-link-btn ${selectedCount > 0 ? '' : 'hidden'}" id="parser-clear-selection-btn" data-testid="parser-clear-selection-btn">Clear selection</button>
                  <button
                    type="button"
                    class="btn btn-primary btn-sm"
                    id="parser-import-btn"
                    data-testid="parser-import-btn"
                    ${canImport ? '' : 'disabled'}
                    title="${canImport ? 'Commit parsed transactions to the selected account' : 'Run Preview Parse first to review transactions before importing'}"
                  >${escapeHtml(importBtnLabel)}</button>
                </div>

                <div id="workbench-status-slot">${renderWorkbenchStatusHtml()}</div>

                <div id="workbench-preview-slot" class="parser-preview-slot">${renderPreviewResultsHtml(workbench.preview, wbCcy)}</div>
              </div>
            </section>
          </div>
        </div>
      </div>
    `;

    bindEvents(container, ctx);
    container.scrollTop = prevScrollTop;
    if (prevScrollTop > 0) {
      requestAnimationFrame(() => {
        if (container.isConnected) {
          container.scrollTop = prevScrollTop;
        }
      });
    }
  }

  function renderPreviewResultsHtml(preview, fallbackCcy) {
    if (!preview) return '';
    const txs = Array.isArray(preview.transactions) ? preview.transactions : [];
    const errs = Array.isArray(preview.errors) ? preview.errors : [];
    const dupCount = Number(preview.duplicateCount || 0);
    const validCount = typeof preview.validCount === 'number'
      ? preview.validCount
      : txs.filter((t) => !t.error).length;
    const ccy = (preview.currencyCode || fallbackCcy || 'USD').toUpperCase();

    const errsHtml = errs.length > 0
      ? `
        <div class="inline-error parser-err-list" data-testid="parser-preview-errors">
          ${errs.map((e) => `<div>${escapeHtml(e)}</div>`).join('')}
        </div>
      `
      : '';

    const selectableIndexes = txs
      .map((tx, idx) => (tx.error ? null : (typeof tx.rowIndex === 'number' ? tx.rowIndex : idx + 1)))
      .filter((v) => v !== null);
    const allSelected = selectableIndexes.length > 0
      && selectableIndexes.every((ri) => workbench.selectedRowIndexes.has(ri));

    const rowsHtml = txs.length > 0
      ? txs.map((tx, idx) => {
          const rowIndex = typeof tx.rowIndex === 'number' ? tx.rowIndex : idx + 1;
          const isSelected = !tx.error && workbench.selectedRowIndexes.has(rowIndex);
          const payee = tx.payeeName ?? tx.payee ?? '';
          const cat = tx.categoryName ?? tx.category ?? '';
          const amtNum = typeof tx.amount === 'number' ? tx.amount : (tx.amountMinor || 0);
          let statusBadge = '<span class="swiss-pill swiss-pill-emerald">NEW</span>';
          if (tx.error) {
            statusBadge = `<span class="swiss-pill swiss-pill-red" title="${escapeAttr(tx.error)}">ERR</span>`;
          } else if (tx.isDuplicate) {
            statusBadge = '<span class="swiss-pill parser-dup-pill" data-testid="parser-dup-badge">DUP</span>';
          }
          return `
            <tr
              class="parser-preview-row ${tx.isDuplicate ? 'is-dup' : ''} ${tx.error ? 'is-err' : 'is-selectable'} ${isSelected ? 'tx-row-selected' : ''}"
              data-preview-pos="${idx}"
              data-preview-row-index="${rowIndex}"
              data-testid="parser-preview-row-${idx}"
            >
              <td class="col-select">
                <input
                  type="checkbox"
                  class="tx-select-cb"
                  data-preview-select="${rowIndex}"
                  data-preview-pos="${idx}"
                  data-testid="parser-preview-select-${idx}"
                  aria-label="Select preview row ${rowIndex}"
                  ${isSelected ? 'checked' : ''}
                  ${tx.error ? 'disabled' : ''}
                />
              </td>
              <td class="mono-text">${escapeHtml(tx.date || '—')}</td>
              <td><strong>${escapeHtml(payee || '—')}</strong></td>
              <td class="text-secondary">${escapeHtml(tx.memo || '')}${tx.error ? `<div class="text-red mono-meta">${escapeHtml(tx.error)}</div>` : ''}</td>
              <td class="text-secondary">${escapeHtml(cat || 'Uncategorized')}</td>
              <td>${statusBadge}</td>
              <td class="col-num tabular-num ${(tx.assetKind === 'security' ? Number(tx.quantityScaled || 0) : amtNum) > 0 ? 'text-emerald' : ''}">${escapeHtml(formatPreviewAmount(tx, ccy))}</td>
            </tr>
          `;
        }).join('')
      : `<tr><td colspan="7" class="holding-empty-cell">Parser returned 0 transactions for this input.</td></tr>`;

    const extractedHtml = preview.extractedText
      ? `
        <div class="parser-extracted-box">
          <button type="button" class="micro-link-btn" id="parser-toggle-extracted">
            ${workbench.showExtractedText ? '▾ Hide Extracted Text' : '▸ Inspect Extracted Text'} (${preview.extractedText.length} chars)
          </button>
          ${workbench.showExtractedText ? `<pre class="parser-extracted-pre mono-text">${escapeHtml(preview.extractedText.slice(0, 8000))}</pre>` : ''}
        </div>
      `
      : '';

    return `
      <div class="parser-preview-wrap" data-testid="parser-preview-results">
        ${errsHtml}
        <div class="parser-preview-strip">
          <div class="parser-stat">
            <span class="micro-label">PARSED ROWS</span>
            <strong class="tabular-num" data-testid="parser-preview-count">${txs.length}</strong>
          </div>
          <div class="parser-stat">
            <span class="micro-label">VALID</span>
            <strong class="tabular-num text-emerald">${validCount}</strong>
          </div>
          <div class="parser-stat">
            <span class="micro-label">DUPLICATES</span>
            <strong class="tabular-num ${dupCount > 0 ? 'text-red' : 'text-muted'}" data-testid="parser-preview-dups">${dupCount}</strong>
          </div>
          <div class="parser-stat">
            <span class="micro-label">ERRORS</span>
            <strong class="tabular-num ${errs.length > 0 ? 'text-red' : 'text-muted'}">${errs.length}</strong>
          </div>
        </div>
        <div class="alloc-table-wrap">
          <table class="swiss-table parser-preview-table">
            <thead>
              <tr>
                <th class="col-select" style="width:32px">
                  <input
                    type="checkbox"
                    id="parser-select-all"
                    class="tx-select-cb"
                    data-testid="parser-select-all"
                    aria-label="Select all valid preview rows"
                    ${allSelected ? 'checked' : ''}
                    ${selectableIndexes.length === 0 ? 'disabled' : ''}
                  />
                </th>
                <th style="width:104px">DATE</th>
                <th>PAYEE</th>
                <th>MEMO</th>
                <th>CATEGORY</th>
                <th style="width:74px">STATUS</th>
                <th class="col-num" style="width:124px">AMOUNT (${escapeHtml(ccy)})</th>
              </tr>
            </thead>
            <tbody>
              ${rowsHtml}
            </tbody>
          </table>
        </div>
        ${extractedHtml}
      </div>
    `;
  }

  function readWorkbenchPayload() {
    if (workbench.uploadedFile) {
      return {
        filename: workbench.uploadedFile.name,
        contentBase64: workbench.uploadedFile.base64,
      };
    }
    if (!workbench.rawText.trim()) {
      return null;
    }
    return {
      filename: (workbench.filename || 'sample.csv').trim() || 'sample.csv',
      contentBase64: utf8ToBase64(workbench.rawText),
    };
  }

  function bindEvents(container, ctx) {
    const { budget } = ctx;
    const accounts = Array.isArray(ctx.accounts) ? ctx.accounts : [];

    container.querySelector('#plugins-type-select')?.addEventListener('change', (e) => {
      const next = e.target.value;
      if (!next || next === activeTab) return;
      activeTab = next;
      render(container, ctx);
    });

    // New Parser button
    container.querySelector('#parser-new-btn')?.addEventListener('click', () => {
      loadDraftFromParser(null, accounts, ctx.positions || []);
      workbench.preview = null;
      workbench.selectedRowIndexes.clear();
      workbench.lastSelectedRowIdx = null;
      workbench.previewError = '';
      workbench.importResult = null;
      draw(container, ctx);
      container.querySelector('#parser-name')?.focus();
    });

    // Shared Drag-and-Drop Reorder & A–Z / Z–A Sort (#417)
    bindPluginListOrderControls({
      container,
      listSelector: '.parsers-list-body',
      itemAttr: 'data-select-parser',
      sortBtnSelector: '#parser-sort-btn',
      sortDir,
      onSort: async (nextDir) => {
        try {
          await api.sortPlugins(budget.id, 'parser', nextDir);
          sortDir = nextDir;
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to sort parsers', 'error');
        }
      },
      onReorder: async (pluginId, targetIndex) => {
        try {
          await api.reorderPlugin(budget.id, 'parser', pluginId, targetIndex);
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to reorder parser', 'error');
        }
      },
    });

    const bindParserListSelection = () => {
      container.querySelectorAll('[data-select-parser]').forEach((btn) => {
        btn.addEventListener('click', () => {
          const pid = btn.getAttribute('data-select-parser');
          const found = parsers.find((p) => p.id === pid);
          if (!found) return;
          loadDraftFromParser(found, accounts, ctx.positions || []);
          workbench.preview = null;
          workbench.selectedRowIndexes.clear();
          workbench.lastSelectedRowIdx = null;
          workbench.previewError = '';
          workbench.importResult = null;
          draw(container, ctx);
        });
      });
    };

    // Select saved parser
    bindParserListSelection();

    // Starter Templates
    container.querySelectorAll('[data-load-template]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const key = btn.getAttribute('data-load-template');
        const tpl = STARTER_TEMPLATES[key];
        if (!tpl) return;
        if (!draft.name.trim()) draft.name = tpl.name;
        if (!draft.description.trim()) draft.description = tpl.description;
        draft.fileTypes = tpl.fileTypes;
        draft.script = tpl.script;
        if (!workbench.uploadedFile) {
          workbench.filename = tpl.sampleFilename;
        }
        workbench.preview = null;
        workbench.selectedRowIndexes.clear();
        workbench.lastSelectedRowIdx = null;
        workbench.previewError = '';
        draw(container, ctx);
        showToast(`Loaded "${tpl.name}" template`, 'info');
      });
    });

    // Live draft field syncing
    container.querySelector('#parser-name')?.addEventListener('input', (e) => {
      draft.name = e.target.value;
    });

    const syncWorkbenchCurrencyBadge = () => {
      const badge = container.querySelector('#workbench-ccy-badge');
      if (badge) badge.textContent = getWorkbenchCurrency(ctx);
    };

    const syncWorkbenchActions = () => {
      const previewTxs = Array.isArray(workbench.preview?.transactions) ? workbench.preview.transactions : [];
      const previewValidCount = typeof workbench.preview?.validCount === 'number'
        ? workbench.preview.validCount
        : previewTxs.filter((t) => !t.error).length;
      const selectedCount = workbench.selectedRowIndexes.size;
      const canImport = Boolean(workbench.preview && previewValidCount > 0 && !workbench.previewing);
      const importBtnLabel = !workbench.preview
        ? 'Import Transactions'
        : (selectedCount > 0 ? `Import Selected (${selectedCount})` : `Import All (${previewValidCount})`);

      const previewBtn = container.querySelector('#parser-preview-btn');
      if (previewBtn) {
        previewBtn.disabled = Boolean(workbench.previewing);
        previewBtn.textContent = workbench.previewing ? 'Running…' : 'Preview Parse';
      }

      const clearSelBtn = container.querySelector('#parser-clear-selection-btn');
      if (clearSelBtn) {
        clearSelBtn.classList.toggle('hidden', selectedCount === 0);
      }

      const impBtn = container.querySelector('#parser-import-btn');
      if (impBtn) {
        impBtn.disabled = !canImport;
        impBtn.textContent = importBtnLabel;
        impBtn.title = canImport
          ? 'Commit parsed transactions to the selected account'
          : 'Run Preview Parse first to review transactions before importing';
      }
    };

    const syncWorkbenchStatus = () => {
      const slot = container.querySelector('#workbench-status-slot');
      if (slot) {
        slot.innerHTML = renderWorkbenchStatusHtml();
      }
    };

    const getValidPreviewRowMap = () => {
      const previewList = Array.isArray(workbench.preview?.transactions) ? workbench.preview.transactions : [];
      const validPosToRowIndex = new Map();
      previewList.forEach((tx, pos) => {
        if (!tx.error) {
          validPosToRowIndex.set(pos, typeof tx.rowIndex === 'number' ? tx.rowIndex : pos + 1);
        }
      });
      return validPosToRowIndex;
    };

    const syncPreviewSelectionDom = () => {
      const validPosToRowIndex = getValidPreviewRowMap();
      const totalSelectable = validPosToRowIndex.size;
      const selectedCount = workbench.selectedRowIndexes.size;

      container.querySelectorAll('tr.parser-preview-row.is-selectable').forEach((row) => {
        const rowIndex = Number.parseInt(row.getAttribute('data-preview-row-index') || '', 10);
        const isSelected = Number.isFinite(rowIndex) && workbench.selectedRowIndexes.has(rowIndex);
        row.classList.toggle('tx-row-selected', isSelected);
        const cb = row.querySelector('.tx-select-cb');
        if (cb) cb.checked = isSelected;
      });

      const selectAllEl = container.querySelector('#parser-select-all');
      if (selectAllEl) {
        selectAllEl.checked = totalSelectable > 0 && selectedCount === totalSelectable;
        selectAllEl.indeterminate = selectedCount > 0 && selectedCount < totalSelectable;
      }

      syncWorkbenchActions();
    };

    const bindPreviewSlotEvents = () => {
      const previewSlot = container.querySelector('#workbench-preview-slot');
      if (!previewSlot) return;

      const validPosToRowIndex = getValidPreviewRowMap();
      const selectAllEl = previewSlot.querySelector('#parser-select-all');
      if (selectAllEl) {
        selectAllEl.indeterminate = workbench.selectedRowIndexes.size > 0
          && workbench.selectedRowIndexes.size < validPosToRowIndex.size;
        selectAllEl.addEventListener('change', (e) => {
          if (e.target.checked) {
            for (const ri of validPosToRowIndex.values()) {
              workbench.selectedRowIndexes.add(ri);
            }
          } else {
            workbench.selectedRowIndexes.clear();
          }
          workbench.lastSelectedRowIdx = null;
          syncPreviewSelectionDom();
        });
      }

      const togglePreviewRowSelection = (pos, rowIndex, { shiftKey }) => {
        if (!validPosToRowIndex.has(pos)) return;
        if (shiftKey && workbench.lastSelectedRowIdx !== null) {
          const lo = Math.min(workbench.lastSelectedRowIdx, pos);
          const hi = Math.max(workbench.lastSelectedRowIdx, pos);
          for (let i = lo; i <= hi; i++) {
            const ri = validPosToRowIndex.get(i);
            if (ri !== undefined) workbench.selectedRowIndexes.add(ri);
          }
        } else {
          if (workbench.selectedRowIndexes.has(rowIndex)) {
            workbench.selectedRowIndexes.delete(rowIndex);
          } else {
            workbench.selectedRowIndexes.add(rowIndex);
          }
          workbench.lastSelectedRowIdx = pos;
        }
        syncPreviewSelectionDom();
      };

      previewSlot.querySelectorAll('tr.parser-preview-row.is-selectable').forEach((row) => {
        row.addEventListener('mousedown', (e) => {
          if (e.shiftKey) e.preventDefault();
        });
        row.addEventListener('click', (e) => {
          const pos = Number.parseInt(row.getAttribute('data-preview-pos') || '', 10);
          const rowIndex = Number.parseInt(row.getAttribute('data-preview-row-index') || '', 10);
          if (!Number.isFinite(pos) || !Number.isFinite(rowIndex)) return;
          togglePreviewRowSelection(pos, rowIndex, { shiftKey: e.shiftKey });
        });
      });

      const toggleExtractedBtn = previewSlot.querySelector('#parser-toggle-extracted');
      if (toggleExtractedBtn) {
        toggleExtractedBtn.addEventListener('click', () => {
          workbench.showExtractedText = !workbench.showExtractedText;
          const extractedText = workbench.preview?.extractedText || '';
          const box = toggleExtractedBtn.closest('.parser-extracted-box');
          toggleExtractedBtn.textContent = `${workbench.showExtractedText ? '▾ Hide Extracted Text' : '▸ Inspect Extracted Text'} (${extractedText.length} chars)`;
          if (box) {
            const existingPre = box.querySelector('.parser-extracted-pre');
            if (workbench.showExtractedText) {
              if (!existingPre) {
                const pre = document.createElement('pre');
                pre.className = 'parser-extracted-pre mono-text';
                pre.textContent = extractedText.slice(0, 8000);
                box.appendChild(pre);
              }
            } else {
              existingPre?.remove();
            }
          }
        });
      }
    };

    const renderWorkbenchPreviewInPlace = () => {
      syncWorkbenchCurrencyBadge();
      syncWorkbenchStatus();
      const previewSlot = container.querySelector('#workbench-preview-slot');
      if (previewSlot) {
        previewSlot.classList.toggle('is-loading', Boolean(workbench.previewing));
        previewSlot.innerHTML = renderPreviewResultsHtml(workbench.preview, getWorkbenchCurrency(ctx));
      }
      bindPreviewSlotEvents();
      syncWorkbenchActions();
    };

    const invalidatePreviewInPlace = ({ clearStatus = false } = {}) => {
      const hadPending = Boolean(workbench.previewing);
      const hadPreview = Boolean(workbench.preview || workbench.selectedRowIndexes.size > 0);
      const hadStatus = Boolean(workbench.importResult || (clearStatus && workbench.previewError));
      cancelPendingPreview();
      if (!hadPending && !hadPreview && !hadStatus) return;
      workbench.preview = null;
      workbench.selectedRowIndexes.clear();
      workbench.lastSelectedRowIdx = null;
      workbench.importResult = null;
      if (clearStatus) {
        workbench.previewError = '';
      }
      const previewSlot = container.querySelector('#workbench-preview-slot');
      if (previewSlot) {
        previewSlot.classList.remove('is-loading');
        previewSlot.innerHTML = '';
      }
      syncWorkbenchStatus();
      syncWorkbenchActions();
    };

    const bindClearFileButton = () => {
      container.querySelector('#workbench-clear-file-btn')?.addEventListener('click', () => {
        cancelPendingPreview();
        workbench.uploadedFile = null;
        workbench.preview = null;
        workbench.selectedRowIndexes.clear();
        workbench.lastSelectedRowIdx = null;
        workbench.previewError = '';
        workbench.importResult = null;
        const fileInput = container.querySelector('#workbench-file');
        if (fileInput) fileInput.value = '';
        syncWorkbenchFileControls();
        renderWorkbenchPreviewInPlace();
      });
    };

    const bindRawTextInput = () => {
      container.querySelector('#workbench-raw-text')?.addEventListener('input', (e) => {
        workbench.rawText = e.target.value;
        invalidatePreviewInPlace();
      });
    };

    const syncWorkbenchFileControls = () => {
      const fileNameEl = container.querySelector('.parser-file-name');
      if (fileNameEl) {
        fileNameEl.textContent = workbench.uploadedFile ? workbench.uploadedFile.name : 'No file selected';
      }
      const clearSlot = container.querySelector('#workbench-clear-file-slot');
      if (clearSlot) {
        clearSlot.innerHTML = workbench.uploadedFile
          ? `<button type="button" class="btn btn-ghost btn-xs" id="workbench-clear-file-btn" data-testid="parser-clear-file-btn">Clear</button>`
          : '';
        bindClearFileButton();
      }
      const filenameInput = container.querySelector('#workbench-filename');
      if (filenameInput) {
        filenameInput.value = workbench.uploadedFile ? workbench.uploadedFile.name : workbench.filename;
        filenameInput.readOnly = Boolean(workbench.uploadedFile);
      }
      const inputSlot = container.querySelector('#workbench-input-slot');
      if (inputSlot) {
        inputSlot.innerHTML = renderWorkbenchInputSlotHtml();
        bindRawTextInput();
      }
    };

    const syncSavedParserListInPlace = async () => {
      try {
        const list = await api.listImportParsers(budget.id);
        parsers = Array.isArray(list) ? list : [];
      } catch {
        return;
      }
      if (!container.isConnected) return;
      const listCard = container.querySelector('[data-testid="parsers-list-card"]');
      const listTitle = listCard?.querySelector('.panel-title');
      if (listTitle) listTitle.textContent = `Parsers (${parsers.length})`;
      const sortBtn = container.querySelector('#parser-sort-btn');
      if (sortBtn) sortBtn.disabled = parsers.length < 2;
      const listBody = container.querySelector('.parsers-list-body');
      if (listBody) {
        // Replace .parsers-list-body with a fresh node so drag-reorder capture listeners never stack,
        // and omit sortBtnSelector because #parser-sort-btn already has its listener from bindEvents.
        const freshListBody = listBody.cloneNode(false);
        freshListBody.innerHTML = buildParserListHtml(ctx);
        listBody.replaceWith(freshListBody);
        bindParserListSelection();
        bindPluginListOrderControls({
          container,
          listSelector: '.parsers-list-body',
          itemAttr: 'data-select-parser',
          sortBtnSelector: null,
          sortDir,
          onReorder: async (pluginId, targetIndex) => {
            try {
              await api.reorderPlugin(budget.id, 'parser', pluginId, targetIndex);
              await render(container, ctx, { keepSelection: true });
            } catch (err) {
              showToast(err.message || 'Failed to reorder parser', 'error');
            }
          },
        });
      }
      const editorTitle = container.querySelector('[data-testid="parser-editor-panel"] .panel-title');
      if (editorTitle && selectedParserId) {
        editorTitle.textContent = draft.name || 'Untitled Parser';
      }
      const saveBtn = container.querySelector('#parser-save-btn');
      if (saveBtn) {
        saveBtn.textContent = selectedParserId ? 'Save Changes' : 'Save Parser';
      }
      const footerLeft = container.querySelector('.parser-editor-footer > div:first-child');
      if (footerLeft && selectedParserId && !footerLeft.querySelector('#parser-delete-btn')) {
        footerLeft.innerHTML = `<button type="button" class="btn btn-danger-outline btn-sm" id="parser-delete-btn" data-testid="parser-delete-btn">Delete Parser</button>`;
        bindDeleteParserButton();
      }
    };

    container.querySelector('#parser-account')?.addEventListener('change', (e) => {
      draft.accountId = e.target.value;
      if (draft.accountId) {
        workbench.accountId = draft.accountId;
        const wbAccSelect = container.querySelector('#workbench-account');
        if (wbAccSelect && wbAccSelect.value !== draft.accountId) {
          wbAccSelect.value = draft.accountId;
        }
        syncWorkbenchCurrencyBadge();
        invalidatePreviewInPlace({ clearStatus: true });
      }
    });
    container.querySelector('#parser-file-types')?.addEventListener('change', (e) => {
      draft.fileTypes = e.target.value;
    });
    container.querySelector('#parser-desc')?.addEventListener('input', (e) => {
      draft.description = e.target.value;
    });

    const runPreviewParse = async () => {
      const payload = readWorkbenchPayload();
      if (!payload) {
        workbench.previewError = 'Upload a statement file or paste sample text first.';
        syncWorkbenchStatus();
        syncWorkbenchActions();
        return;
      }
      if (!workbench.accountId) {
        workbench.previewError = 'Select a target account to preview import.';
        syncWorkbenchStatus();
        syncWorkbenchActions();
        return;
      }
      if (!draft.script.trim()) {
        workbench.previewError = 'Write a Starlark parse(content, meta) script first.';
        syncWorkbenchStatus();
        syncWorkbenchActions();
        return;
      }

      previewSeq += 1;
      const mySeq = previewSeq;
      workbench.previewError = '';
      workbench.importResult = null;
      workbench.selectedRowIndexes.clear();
      workbench.lastSelectedRowIdx = null;
      workbench.previewing = true;
      syncWorkbenchStatus();
      syncWorkbenchActions();
      const previewSlot = container.querySelector('#workbench-preview-slot');
      previewSlot?.classList.add('is-loading');

      try {
        const res = await api.previewImportParser(
          budget.id,
          selectedParserId || '',
          draft.script,
          workbench.accountId,
          payload.filename,
          payload.contentBase64
        );
        if (mySeq !== previewSeq || !container.isConnected) return;
        workbench.preview = res;
        workbench.previewError = '';
      } catch (err) {
        if (mySeq !== previewSeq || !container.isConnected) return;
        workbench.preview = null;
        workbench.previewError = err.message || 'Starlark preview failed';
      } finally {
        if (mySeq !== previewSeq || !container.isConnected) return;
        workbench.previewing = false;
        renderWorkbenchPreviewInPlace();
      }
    };

    const scriptEl = container.querySelector('#parser-script');
    scriptEl?.addEventListener('input', (e) => {
      draft.script = e.target.value;
      invalidatePreviewInPlace();
    });
    if (scriptEl) {
      codeEditor = mountStarlarkEditor(scriptEl, { minHeight: 240 });
    }

    container.querySelector('#parser-export-btn')?.addEventListener('click', () => {
      downloadStarlarkScript(draft.name, draft.script, 'import_parser');
    });

    // Save Parser
    const saveParserAction = async () => {
      const errEl = container.querySelector('#parser-editor-error');
      const name = draft.name.trim();
      const script = draft.script.trim();
      if (!name) {
        if (errEl) {
          errEl.textContent = 'Parser name is required.';
          errEl.classList.remove('hidden');
        }
        return null;
      }
      if (!script) {
        if (errEl) {
          errEl.textContent = 'Starlark script is required.';
          errEl.classList.remove('hidden');
        }
        return null;
      }
      errEl?.classList.add('hidden');
      const saved = await api.saveImportParser(
        budget.id,
        selectedParserId || '',
        name,
        draft.description.trim(),
        draft.accountId || '',
        draft.fileTypes.trim() || 'csv,html,pdf',
        draft.script
      );
      if (saved?.id) {
        selectedParserId = saved.id;
        draft.id = saved.id;
      }
      return saved;
    };

    container.querySelector('#parser-save-btn')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const errEl = container.querySelector('#parser-editor-error');
      btn.disabled = true;
      btn.textContent = 'Saving…';
      try {
        const saved = await saveParserAction();
        if (!saved) {
          btn.disabled = false;
          btn.textContent = selectedParserId ? 'Save Changes' : 'Save Parser';
          return;
        }
        showToast(`Saved Starlark parser "${saved.name}"`, 'success');
        await render(container, ctx, { keepSelection: true });
      } catch (err) {
        if (errEl) {
          errEl.textContent = err.message || 'Failed to save parser';
          errEl.classList.remove('hidden');
        }
        btn.disabled = false;
        btn.textContent = selectedParserId ? 'Save Changes' : 'Save Parser';
      }
    });

    // Delete Parser
    const bindDeleteParserButton = () => {
      container.querySelector('#parser-delete-btn')?.addEventListener('click', async () => {
        if (!selectedParserId) return;
        const ok = await confirmDialog({
          title: 'Delete Import Parser',
          message: `Delete "${draft.name || 'this parser'}"? Existing imported transactions will not be affected.`,
          confirmLabel: 'Delete',
          danger: true,
        });
        if (!ok) return;
        try {
          await api.deleteImportParser(budget.id, selectedParserId);
          showToast(`Deleted parser "${draft.name}"`, 'info');
          selectedParserId = '';
          workbench.preview = null;
          workbench.importResult = null;
          await render(container, ctx, { keepSelection: false });
        } catch (err) {
          showToast(err.message || 'Failed to delete parser', 'error');
        }
      });
    };
    bindDeleteParserButton();

    // Workbench controls
    container.querySelector('#workbench-account')?.addEventListener('change', (e) => {
      workbench.accountId = e.target.value;
      syncWorkbenchCurrencyBadge();
      invalidatePreviewInPlace({ clearStatus: true });
    });
    container.querySelector('#workbench-filename')?.addEventListener('input', (e) => {
      workbench.filename = e.target.value;
      invalidatePreviewInPlace();
    });
    bindRawTextInput();
    container.querySelector('#workbench-skip-dups')?.addEventListener('change', (e) => {
      workbench.skipDuplicates = Boolean(e.target.checked);
    });

    container.querySelector('#workbench-file')?.addEventListener('change', async (e) => {
      const file = e.target.files?.[0];
      e.target.value = '';
      if (!file) return;
      cancelPendingPreview();
      const myFileSeq = previewSeq;
      try {
        const buf = await file.arrayBuffer();
        if (myFileSeq !== previewSeq || !container.isConnected) return;
        const b64 = bytesToBase64(new Uint8Array(buf));
        workbench.uploadedFile = { name: file.name, size: file.size, base64: b64 };
        workbench.filename = file.name;
        workbench.preview = null;
        workbench.selectedRowIndexes.clear();
        workbench.lastSelectedRowIdx = null;
        workbench.previewError = '';
        workbench.importResult = null;
        syncWorkbenchFileControls();
        // Preview-first default: auto-run Preview immediately on statement file upload
        await runPreviewParse();
      } catch (err) {
        if (myFileSeq !== previewSeq || !container.isConnected) return;
        showToast(err.message || 'Failed to read selected file', 'error');
      }
    });

    bindClearFileButton();

    // Clear preview row selection
    container.querySelector('#parser-clear-selection-btn')?.addEventListener('click', () => {
      workbench.selectedRowIndexes.clear();
      workbench.lastSelectedRowIdx = null;
      syncPreviewSelectionDom();
    });

    // Bind initial preview table selection / extracted text toggle events
    bindPreviewSlotEvents();

    // Preview Parse (dry-run using current unsaved scriptOverride)
    container.querySelector('#parser-preview-btn')?.addEventListener('click', () => {
      runPreviewParse();
    });

    // Import Transactions (commits atomically via ExecuteImportParser)
    container.querySelector('#parser-import-btn')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const payload = readWorkbenchPayload();
      if (!payload) {
        workbench.previewError = 'Upload a statement file or paste sample text before importing.';
        syncWorkbenchStatus();
        syncWorkbenchActions();
        return;
      }
      if (!workbench.accountId) {
        workbench.previewError = 'Select a target account before importing.';
        syncWorkbenchStatus();
        syncWorkbenchActions();
        return;
      }

      btn.disabled = true;
      btn.textContent = 'Importing…';
      workbench.previewError = '';
      syncWorkbenchStatus();
      try {
        // Ensure parser is saved (and latest editor script is persisted) before executing import
        const savedObj = parsers.find((p) => p.id === selectedParserId);
        const isDirty = !selectedParserId
          || !savedObj
          || savedObj.script !== draft.script
          || savedObj.name !== draft.name.trim();
        if (isDirty) {
          const saved = await saveParserAction();
          if (!saved) {
            syncWorkbenchActions();
            return;
          }
          await syncSavedParserListInPlace();
        }

        const selectedArr = [...workbench.selectedRowIndexes];
        const res = await api.executeImportParserSelected(
          budget.id,
          selectedParserId,
          workbench.accountId,
          payload.filename,
          payload.contentBase64,
          workbench.skipDuplicates,
          selectedArr
        );
        cancelPendingPreview();
        workbench.importResult = res;
        workbench.preview = null;
        workbench.selectedRowIndexes.clear();
        workbench.lastSelectedRowIdx = null;
        renderWorkbenchPreviewInPlace();
        const impCount = Number(res?.importedCount || 0);
        const skipCount = Number(res?.skippedCount || 0);
        showToast(
          `Imported ${impCount} transaction${impCount === 1 ? '' : 's'}${skipCount > 0 ? ` (${skipCount} skipped)` : ''}`,
          'success'
        );
        await ctx.onDataMutated({ skipActiveView: true });
      } catch (err) {
        workbench.previewError = err.message || 'Failed to import transactions';
        syncWorkbenchStatus();
        syncWorkbenchActions();
      }
    });
  }

  function destroy() {
    cancelPendingPreview();
    destroyCodeEditor();
    automationsPanel.destroy?.();
    priceFetchersPanel.destroy?.();
  }

  return { render, destroy };
}
