/**
 * 02 Accounts & Register View (`accounts_view.js`).
 * Multi-currency ledger register across All Accounts (Base Currency KPI rollup,
 * native currency per row) or a specific account (native currency + Base approx),
 * with Point-in-Time FX on cross-currency transfers, clickable Cleared chips (U/C/R),
 * split transaction expansion, and pagination.
 */

import { api } from './api.js';
import {
  escapeHtml,
  escapeAttr,
  formatMoney,
  formatMonthLabel,
  formatCount,
  todayISO,
  currentYearMonth,
  milliunitsToDecimalInput,
  parseMoneyToMilliunits,
  accountTypeLabel,
  isNegativeCents,
  snapZeroCents,
} from './format.js';
import { openModal, confirmDialog, showToast, openAccountModal } from './ui.js';
import { renderScheduledPanelHtml, bindScheduledPanelEvents } from './scheduled_ui.js';
import {
  isValidYM,
  renderTimeframeTriggerHtml,
  openTimeframePopover,
  closeActiveTimeframePopover,
} from './timeframe_picker.js';
import {
  formatChipToken,
  formatChipDisplay,
  buildSearchSuggestions,
  renderSearchDropdownHtml,
} from './tx_search.js';
import {
  attachPayeeAutocomplete,
  closeActivePayeeAutocomplete,
} from './payee_autocomplete.js';

const CAT_IMMEDIATE_INCOME = 'Category/__ImmediateIncome__';
const CAT_DEFERRED_INCOME = 'Category/__DeferredIncome__';
const PAGE_SIZE = 200;
const RECONCILED_LOCK_SVG = `<svg class="clr-lock-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="16" height="11" x="4" y="11" rx="2" ry="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></svg>`;

function getRateToBase(fxRates, ccy, baseCcy) {
  const code = (ccy || baseCcy || 'USD').toUpperCase();
  const base = (baseCcy || 'USD').toUpperCase();
  if (code === base) return 1;
  const hit = (fxRates || []).find((r) => (r.currencyCode || '').toUpperCase() === code);
  if (hit && Number.isFinite(hit.rateToBase) && hit.rateToBase > 0) {
    return hit.rateToBase;
  }
  return 1;
}

function getCrossRate(fxRates, srcCcy, dstCcy, baseCcy) {
  const src = (srcCcy || baseCcy || 'USD').toUpperCase();
  const dst = (dstCcy || baseCcy || 'USD').toUpperCase();
  if (src === dst) return 1;
  const rSrc = getRateToBase(fxRates, src, baseCcy);
  const rDst = getRateToBase(fxRates, dst, baseCcy);
  if (rDst <= 0) return 1;
  return rSrc / rDst;
}

function formatFxRate(rate) {
  const n = Number(rate);
  if (!Number.isFinite(n) || n <= 0) return '1.0000';
  if (n >= 100) return n.toFixed(2);
  if (n >= 10) return n.toFixed(4);
  return Number(n.toFixed(6)).toString();
}

function parsePositiveRate(raw) {
  const cleaned = String(raw || '').replace(/,/g, '.').trim();
  if (!/^\d+(\.\d+)?$/.test(cleaned)) return null;
  const n = Number.parseFloat(cleaned);
  return Number.isFinite(n) && n > 0 && n <= 1e9 ? n : null;
}

function buildCategorySelectOptions(categoryGroups, selectedId = '') {
  let html = `<option value="">— Select Category —</option>`;
  html += `<optgroup label="Income">
    <option value="${CAT_IMMEDIATE_INCOME}" ${selectedId === CAT_IMMEDIATE_INCOME ? 'selected' : ''}>Income: Available This Month</option>
    <option value="${CAT_DEFERRED_INCOME}" ${selectedId === CAT_DEFERRED_INCOME ? 'selected' : ''}>Income: Available Next Month</option>
  </optgroup>`;
  for (const g of categoryGroups || []) {
    const cats = (g.categories || []).filter((c) => !c.hidden || c.id === selectedId);
    if (cats.length === 0) continue;
    html += `<optgroup label="${escapeAttr(g.name)}">`;
    for (const c of cats) {
      html += `<option value="${escapeAttr(c.id)}" ${selectedId === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`;
    }
    html += `</optgroup>`;
  }
  return html;
}

function buildSplitKindSelectOptions(accounts, srcAccId, selectedTransferId, baseCcy) {
  const otherAccs = (accounts || []).filter((a) => a.id !== srcAccId && !a.hidden);
  const selectedHidden = selectedTransferId
    ? (accounts || []).find((a) => a.id === selectedTransferId && a.hidden)
    : null;
  const list = selectedHidden ? [...otherAccs, selectedHidden] : otherAccs;

  let html = `<option value="category" ${!selectedTransferId ? 'selected' : ''}>Category / Item</option>`;
  if (list.length > 0) {
    html += `<optgroup label="Transfer Counterparty">`;
    for (const a of list) {
      const ccy = (a.currencyCode || baseCcy || 'USD').toUpperCase();
      html += `<option value="transfer:${escapeAttr(a.id)}" ${selectedTransferId === a.id ? 'selected' : ''}>⇄ Transfer: ${escapeHtml(a.name)} (${escapeHtml(ccy)})</option>`;
    }
    html += `</optgroup>`;
  }
  return html;
}

function createBlankSplitLine(categoryId = '', amountStr = '', memo = '') {
  return {
    id: '',
    categoryId,
    payeeName: '',
    transferAccountId: '',
    memo,
    amountStr,
    fxRateStr: '',
    fxTargetStr: '',
    fxPairKey: '',
  };
}

function hydrateInlineSplitLines(tx, accounts, fxRates, baseCcy) {
  const srcAcc = (accounts || []).find((a) => a.id === tx.accountId) || null;
  const srcCcy = (tx.accountCurrency || srcAcc?.currencyCode || baseCcy || 'USD').toUpperCase();
  const signMult = tx.amount < 0 ? -1 : 1;

  if (Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0) {
    return tx.subTransactions.map((st) => {
      const lineSignedAmt = st.amount || 0;
      const transferAccId = st.transferAccountId || '';
      const dst = transferAccId ? (accounts || []).find((a) => a.id === transferAccId) : null;
      const dstCcy = (st.transferCurrency || dst?.currencyCode || srcCcy).toUpperCase();
      let fxRateStr = '';
      let fxTargetStr = '';
      if (transferAccId && dstCcy !== srcCcy) {
        const derivedRate = (st.transferAmount && lineSignedAmt)
          ? Math.abs(st.transferAmount) / Math.abs(lineSignedAmt)
          : (st.exchangeRate > 0 ? st.exchangeRate : getCrossRate(fxRates, srcCcy, dstCcy, baseCcy));
        fxRateStr = formatFxRate(derivedRate);
        fxTargetStr = st.transferAmount
          ? milliunitsToDecimalInput(Math.abs(st.transferAmount))
          : milliunitsToDecimalInput(Math.round(Math.abs(lineSignedAmt) * derivedRate));
      }
      return {
        id: st.id || '',
        categoryId: st.categoryId || '',
        payeeName: st.payeeName || '',
        transferAccountId: transferAccId,
        memo: st.memo || '',
        amountStr: milliunitsToDecimalInput(lineSignedAmt * signMult),
        fxRateStr,
        fxTargetStr,
        fxPairKey: transferAccId ? `${srcCcy}->${dstCcy}` : '',
      };
    });
  }

  // Seed single-category transaction with Line 1 = current category + amount, Line 2 = blank ready for split
  const initCat = tx.categoryId && tx.categoryId !== 'Category/__Split__' ? tx.categoryId : '';
  return [
    createBlankSplitLine(initCat, milliunitsToDecimalInput(Math.abs(tx.amount || 0)), tx.memo || ''),
    createBlankSplitLine('', '', ''),
  ];
}

export function createAccountsViewController() {
  let searchQuery = '';
  let searchChips = [];
  let nextChipSeq = 1;
  let searchDropdownOpen = false;
  let searchDropdownActiveIdx = -1;
  let categoryFilter = '';
  let timeframe = { mode: 'all', from: '', through: '', preset: 'all' };
  let availableMonths = [];
  let loadedTransactions = [];
  let scheduledTransactions = [];
  let scheduledOpen = false;
  let quickAdd = null;
  let totalCount = 0;
  let totalInflow = 0;
  let totalOutflow = 0;
  let listCurrencyCode = '';
  let lastBudgetId = '';
  let lastAccountId = '';
  const expandedSplits = new Set();
  const selectedTxIds = new Set();
  let lastCheckedTxId = null;
  let inlineDrawerTxId = null;
  const inlineDrafts = new Map();
  let searchDebounce = null;
  let localSeq = 0;

  function createQuickAddState(mode, ctx, activeAccount) {
    const accounts = ctx.accounts || [];
    const baseCcy = (ctx.budget?.currencyCode || 'USD').toUpperCase();
    const firstActive = accounts.find((a) => !a.hidden) || accounts[0] || null;
    const srcId = activeAccount?.id || firstActive?.id || '';
    const dstAcc = accounts.find((a) => a.id !== srcId && !a.hidden) || accounts.find((a) => a.id !== srcId) || null;
    const srcAcc = accounts.find((a) => a.id === srcId) || null;
    const srcCcy = (srcAcc?.currencyCode || baseCcy).toUpperCase();
    const dstCcy = (dstAcc?.currencyCode || srcCcy).toUpperCase();
    let fxRateStr = '';
    if (mode === 'transfer' && dstAcc && dstCcy !== srcCcy) {
      fxRateStr = formatFxRate(getCrossRate(ctx.fxRates, srcCcy, dstCcy, baseCcy));
    }
    return {
      mode, // 'tx' | 'transfer'
      date: todayISO(),
      accountId: srcId,
      payeeName: '',
      transferAccountId: mode === 'transfer' ? (dstAcc?.id || '') : '',
      categoryId: '',
      memo: '',
      outflowStr: '',
      inflowStr: '',
      cleared: 'Uncleared',
      fxRateStr,
      fxTargetStr: '',
      fxPairKey: mode === 'transfer' && dstAcc ? `${srcCcy}->${dstCcy}` : '',
      splitEnabled: false,
      splitLines: [createBlankSplitLine('', '', ''), createBlankSplitLine('', '', '')],
    };
  }

  async function render(container, ctx, { preserveFilters = true, resetPagination = true } = {}) {
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());
    clearTimeout(searchDebounce);

    const { budget, selectedAccountId, accounts } = ctx;

    if (!budget) {
      container.innerHTML = `
        <div class="empty-state-panel" data-testid="accounts-empty-state">
          <img src="assets/huey-mascot.png" alt="Huey mascot" class="empty-mascot" />
          <h2 class="empty-title">No Budget Yet</h2>
          <p class="empty-desc">Create a budget or import a legacy budget file to view accounts and transactions.</p>
          <div class="empty-actions">
            <button type="button" class="btn btn-primary" data-action="new-budget">New Budget</button>
            <button type="button" class="btn btn-secondary" data-action="open-ynab">Import Legacy Budget…</button>
          </div>
        </div>
      `;
      container.querySelector('[data-action="new-budget"]')?.addEventListener('click', ctx.onRequestNewBudget);
      container.querySelector('[data-action="open-ynab"]')?.addEventListener('click', ctx.onRequestYNABModal);
      return;
    }

    const accountChanged = lastAccountId !== (selectedAccountId || '') || lastBudgetId !== budget.id;
    if (!preserveFilters || lastBudgetId !== budget.id) {
      closeActiveTimeframePopover();
      searchQuery = '';
      searchChips = [];
      searchDropdownOpen = false;
      searchDropdownActiveIdx = -1;
      categoryFilter = '';
      timeframe = { mode: 'all', from: '', through: '', preset: 'all' };
      expandedSplits.clear();
      selectedTxIds.clear();
      lastCheckedTxId = null;
      inlineDrawerTxId = null;
      inlineDrafts.clear();
      quickAdd = null;
    }
    const pendingFilter = typeof ctx.consumePendingRegisterFilter === 'function'
      ? ctx.consumePendingRegisterFilter()
      : null;
    if (pendingFilter) {
      closeActiveTimeframePopover();
      searchQuery = pendingFilter.search || '';
      searchChips = [];
      searchDropdownOpen = false;
      searchDropdownActiveIdx = -1;
      categoryFilter = pendingFilter.categoryId || '';
      timeframe = isValidYM(pendingFilter.month)
        ? { mode: 'range', from: pendingFilter.month, through: pendingFilter.month, preset: 'custom' }
        : { mode: 'all', from: '', through: '', preset: 'all' };
      expandedSplits.clear();
      selectedTxIds.clear();
      lastCheckedTxId = null;
      inlineDrawerTxId = null;
      inlineDrafts.clear();
      quickAdd = null;
    }
    if (lastAccountId !== (selectedAccountId || '')) {
      expandedSplits.clear();
      selectedTxIds.clear();
      lastCheckedTxId = null;
      inlineDrawerTxId = null;
      inlineDrafts.clear();
      quickAdd = null;
    }
    lastBudgetId = budget.id;
    lastAccountId = selectedAccountId || '';

    const activeAccount = selectedAccountId
      ? (accounts || []).find((a) => a.id === selectedAccountId) || null
      : null;

    const tfToken = timeframe.mode === 'range' && isValidYM(timeframe.from) && isValidYM(timeframe.through)
      ? (timeframe.from === timeframe.through
          ? `month:${timeframe.from}`
          : `from:${timeframe.from} to:${timeframe.through}`)
      : '';
    const effectiveSearch = [
      tfToken,
      ...searchChips.map(formatChipToken),
      searchQuery.trim(),
    ].filter(Boolean).join(' ');

    const offset = resetPagination ? 0 : loadedTransactions.length;
    try {
      const [res, schedRes] = await Promise.all([
        api.listTransactions(
          budget.id,
          selectedAccountId || '',
          effectiveSearch,
          categoryFilter,
          PAGE_SIZE,
          offset
        ),
        api.listScheduledTransactions(budget.id, selectedAccountId || '').catch(() => []),
      ]);
      if (stale()) return;
      const rows = Array.isArray(res?.transactions) ? res.transactions : [];
      if (resetPagination) {
        loadedTransactions = rows;
      } else {
        loadedTransactions = [...loadedTransactions, ...rows];
      }
      const loadedSet = new Set(loadedTransactions.map((r) => r.id));
      for (const id of [...selectedTxIds]) {
        if (!loadedSet.has(id)) selectedTxIds.delete(id);
      }
      scheduledTransactions = Array.isArray(schedRes) ? schedRes : [];
      totalCount = Number(res?.totalCount || 0);
      totalInflow = Number(res?.totalInflow || 0);
      totalOutflow = Number(res?.totalOutflow || 0);
      listCurrencyCode = res?.currencyCode || activeAccount?.currencyCode || budget.currencyCode || 'USD';
      availableMonths = Array.isArray(res?.availableMonths) ? res.availableMonths : [];
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load transactions')}</div>`;
      return;
    }

    if (stale()) return;
    if (accountChanged) {
      container.scrollTop = 0;
    }
    draw(container, ctx, activeAccount);
  }

  function draw(container, ctx, activeAccount) {
    closeActiveTimeframePopover();
    closeActivePayeeAutocomplete();
    const prevScrollTop = container.scrollTop;
    const prevSchedScrollTop = container.querySelector('.scheduled-table-wrap')?.scrollTop || 0;
    const { budget, accounts, categoryGroups, fxRates } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const displayCcy = (activeAccount ? (activeAccount.currencyCode || baseCcy) : baseCcy).toUpperCase();
    const totalsCcy = (listCurrencyCode || displayCcy).toUpperCase();

    let balance = 0;
    let cleared = 0;
    let uncleared = 0;
    if (activeAccount) {
      balance = activeAccount.balance || 0;
      cleared = activeAccount.clearedBalance || 0;
      uncleared = activeAccount.unclearedBalance || 0;
    } else {
      for (const a of accounts || []) {
        const rate = getRateToBase(fxRates, a.currencyCode || baseCcy, baseCcy);
        const balBase = typeof a.balanceInBase === 'number'
          ? a.balanceInBase
          : Math.round((a.balance || 0) * rate);
        const clrBase = Math.round((a.clearedBalance || 0) * rate);
        balance += balBase;
        cleared += clrBase;
        uncleared += (balBase - clrBase);
      }
    }

    const catOptions = buildCategoryFilterOptions(categoryGroups || [], categoryFilter);
    const hasSearch = Boolean(searchQuery.trim() || searchChips.length > 0);
    const hasFilters = Boolean(hasSearch || categoryFilter || timeframe.mode === 'range');
    const showResetAll = Boolean(categoryFilter || timeframe.mode === 'range');
    const chipsHtml = searchChips.map((chip, idx) => {
      const disp = formatChipDisplay(chip);
      return `
        <span class="tx-search-chip ${chip.negated ? 'tx-search-chip-neg' : ''}" data-testid="tx-search-chip-${idx}" data-chip-field="${escapeAttr(chip.field)}">
          <span class="tx-chip-field">${escapeHtml(disp.prefix)}</span>
          <span class="tx-chip-val">${escapeHtml(disp.value)}</span>
          <button type="button" class="tx-chip-remove" data-remove-chip="${chip.id}" data-testid="tx-search-chip-remove-${idx}" aria-label="Remove filter">×</button>
        </span>
      `;
    }).join('');

    const quickAddHtml = quickAdd ? renderQuickAddRows(quickAdd, !activeAccount, baseCcy, ctx) : '';

    const rowsHtml = loadedTransactions.length > 0
      ? loadedTransactions.map((tx) => renderTxRow(tx, displayCcy, !activeAccount, baseCcy, ctx)).join('')
      : (quickAdd ? '' : `
        <tr>
          <td colspan="${activeAccount ? 7 : 8}" class="table-empty-cell" data-testid="register-empty-row">
            ${hasFilters
              ? 'No transactions match the current filters.'
              : 'No transactions in this ledger yet. Click <strong>+ Add a new transaction</strong> below to record one.'}
          </td>
        </tr>
      `);

    const hasMore = loadedTransactions.length < totalCount;
    const showBaseApprox = Boolean(activeAccount && displayCcy !== baseCcy && typeof activeAccount.balanceInBase === 'number');
    const scheduledPanelHtml = scheduledOpen
      ? renderScheduledPanelHtml({
          scheduledList: scheduledTransactions,
          showAccountCol: !activeAccount,
          baseCcy,
          accounts: accounts || [],
        })
      : '';

    container.innerHTML = `
      <div class="view-page register-page" data-testid="accounts-view">
        <header class="view-header">
          <div class="view-header-left">
            <div class="view-title-row">
              <h1 class="view-title" data-testid="register-account-title">
                ${escapeHtml(activeAccount ? activeAccount.name : 'All Accounts')}
              </h1>
              ${activeAccount ? `
                <span class="currency-badge" data-testid="register-account-currency">${escapeHtml(displayCcy)}</span>
                <span class="swiss-tag">${escapeHtml(accountTypeLabel(activeAccount.accountType))}</span>
                <span class="swiss-tag ${activeAccount.onBudget ? 'swiss-tag-emerald' : ''}">
                  ${activeAccount.onBudget ? 'ON-BUDGET' : 'TRACKING'}
                </span>
                ${activeAccount.hasMarketValue ? `<span class="swiss-pill swiss-pill-emerald tabular-num" data-testid="register-market-value-badge" title="Live holdings market value (Register KPIs below remain pure ledger Cleared + Uncleared)">MV · ${escapeHtml(formatMoney(activeAccount.marketValue, displayCcy))}</span>` : ''}
                ${activeAccount.hidden ? '<span class="swiss-tag">CLOSED</span>' : ''}
              ` : `
                <span class="currency-badge-outline">BASE · ${escapeHtml(baseCcy)}</span>
                <span class="swiss-tag">${(accounts || []).length} ACCOUNTS</span>
              `}
            </div>
          </div>

          <div class="view-header-actions">
            ${activeAccount ? `
              <button type="button" class="btn btn-secondary btn-sm" id="edit-active-account-btn" data-testid="edit-account-btn">Edit Account</button>
              <button type="button" class="btn btn-ghost btn-sm text-red" id="delete-active-account-btn" data-testid="delete-account-btn">Delete</button>
            ` : ''}
          </div>
        </header>

        <!-- Summary Strip -->
        <section class="kpi-strip kpi-strip-4" data-testid="accounts-kpi-strip">
          <div class="kpi-cell kpi-cell-hero">
            <div class="kpi-label">${activeAccount ? `WORKING BALANCE (${escapeHtml(displayCcy)})` : `COMBINED BALANCE (${escapeHtml(baseCcy)})`}</div>
            <div class="kpi-value tabular-num ${isNegativeCents(balance) ? 'kpi-value-red' : 'kpi-value-ink'}" data-testid="register-balance">
              ${escapeHtml(formatMoney(balance, displayCcy))}
            </div>
            <div class="kpi-sub">
              ${showBaseApprox
                ? `≈ ${escapeHtml(formatMoney(activeAccount.balanceInBase, baseCcy))} in Base`
                : (activeAccount ? 'Cleared + Uncleared' : `Rolled up in ${escapeHtml(baseCcy)} via FX rates`)}
            </div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">CLEARED BALANCE</div>
            <div class="kpi-value tabular-num" data-testid="register-cleared-balance">
              ${escapeHtml(formatMoney(cleared, displayCcy))}
            </div>
            <div class="kpi-sub">Confirmed with bank</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">UNCLEARED</div>
            <div class="kpi-value tabular-num ${snapZeroCents(uncleared) !== 0 ? 'text-amber' : 'text-muted'}" data-testid="register-uncleared-balance">
              ${escapeHtml(formatMoney(uncleared, displayCcy))}
            </div>
            <div class="kpi-sub">Pending entries</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">MATCHING TRANSACTIONS</div>
            <div class="kpi-value tabular-num" data-testid="register-tx-count">${formatCount(totalCount)}</div>
            <div class="kpi-sub tabular-num">
              In ${escapeHtml(formatMoney(totalInflow, totalsCcy, { showCode: false }))} · Out ${escapeHtml(formatMoney(totalOutflow, totalsCcy, { showCode: false }))} (${escapeHtml(totalsCcy)})
            </div>
          </div>
        </section>

        <!-- Filter Bar -->
        <div class="filter-bar" data-testid="register-filter-bar">
          <div class="filter-search-wrap">
            <div class="tx-search-box" id="tx-search-box" data-testid="tx-search-box">
              ${chipsHtml}
              <input
                type="text"
                id="tx-search-input"
                class="tx-search-input"
                placeholder="${searchChips.length > 0 ? 'Add filter or search…' : 'Search payee, category, outflow:>50, -payee:…'}"
                value="${escapeAttr(searchQuery)}"
                autocomplete="off"
                spellcheck="false"
                data-testid="tx-search-input"
              />
              ${hasSearch ? `
                <button type="button" class="tx-search-clear-btn" id="tx-search-clear-btn" data-testid="tx-search-clear-btn" title="Clear search" aria-label="Clear search">×</button>
              ` : ''}
            </div>
            <div class="tx-search-dropdown ${searchDropdownOpen ? '' : 'hidden'}" id="tx-search-dropdown" data-testid="tx-search-dropdown" role="listbox"></div>
          </div>
          <select id="tx-category-filter" class="select select-sm filter-cat-select" data-testid="tx-category-filter" aria-label="Filter by category">
            ${catOptions}
          </select>
          ${renderTimeframeTriggerHtml({
            tf: timeframe,
            id: 'tx-timeframe-trigger',
            testId: 'tx-timeframe-trigger',
            className: 'filter-tf-trigger',
            ariaLabel: 'Filter by timeframe',
          })}
          ${!activeAccount && (accounts || []).length > 0 ? `
            <select id="tx-account-jump" class="select select-sm filter-acc-select" data-testid="tx-account-select" aria-label="Select account">
              <option value="">All Accounts</option>
              ${(accounts || []).map((a) => `<option value="${escapeAttr(a.id)}">${escapeHtml(a.name)} (${escapeHtml(a.currencyCode || baseCcy)})</option>`).join('')}
            </select>
          ` : `
            <button type="button" class="btn btn-secondary btn-sm" id="show-all-accounts-btn" data-testid="show-all-accounts-btn">View All Accounts</button>
          `}
          ${showResetAll ? `
            <button type="button" class="btn btn-ghost btn-sm" id="clear-filters-btn" data-testid="clear-filters-btn">Reset all</button>
          ` : ''}
        </div>

        <!-- Contextual Bulk Action Bar (shown when 1+ rows are selected) -->
        ${selectedTxIds.size > 0 ? `
          <div class="tx-bulk-bar" data-testid="tx-bulk-bar">
            <div class="tx-bulk-left">
              <strong class="tabular-num" data-testid="tx-bulk-count">${selectedTxIds.size} selected</strong>
              <select id="bulk-cleared-select" class="select select-sm tx-bulk-select" data-testid="bulk-cleared-select" aria-label="Set Cleared status for selected transactions">
                <option value="">Set Cleared</option>
                <option value="Cleared">Cleared (C)</option>
                <option value="Uncleared">Uncleared (U)</option>
                <option value="Reconciled">Reconciled (Lock)</option>
              </select>
              <select id="bulk-category-select" class="select select-sm tx-bulk-select" data-testid="bulk-category-select" aria-label="Set Category for selected transactions">
                <option value="">Set Category</option>
                <option value="__clear__">— Clear Category —</option>
                ${buildCategorySelectOptions(categoryGroups || [], '').replace('<option value="">— Select Category —</option>', '')}
              </select>
              <button type="button" class="btn btn-secondary btn-sm" id="bulk-payee-btn" data-testid="bulk-payee-btn">Set Payee</button>
            </div>
            <div class="tx-bulk-right">
              <button type="button" class="btn btn-danger-outline btn-sm" id="bulk-delete-btn" data-testid="bulk-delete-btn">Delete Selected</button>
              <button type="button" class="btn btn-ghost btn-sm" id="bulk-clear-btn" data-testid="bulk-clear-btn">Clear Selection</button>
            </div>
          </div>
        ` : ''}

        <!-- Register Table -->
        <div class="panel-card table-card">
          <table class="swiss-table register-table" data-testid="register-table">
            <thead>
              <tr>
                <th class="col-select">
                  <input
                    type="checkbox"
                    id="tx-select-all"
                    class="tx-select-cb"
                    data-testid="tx-select-all"
                    aria-label="Select all loaded transactions"
                    ${loadedTransactions.length > 0 && selectedTxIds.size === loadedTransactions.length ? 'checked' : ''}
                  />
                </th>
                <th class="col-date">DATE</th>
                ${!activeAccount ? '<th class="col-account">ACCOUNT</th>' : ''}
                <th class="col-payee">PAYEE</th>
                <th class="col-category">CATEGORY</th>
                <th class="col-memo">MEMO</th>
                <th class="col-num col-amount">${activeAccount ? `AMOUNT (${escapeHtml(displayCcy)})` : 'AMOUNT (NATIVE)'}</th>
                <th class="col-cleared">CLR</th>
              </tr>
            </thead>
            <tbody data-testid="register-tbody">
              ${quickAddHtml}
              ${rowsHtml}
            </tbody>
          </table>

          <div class="table-footer-bar">
            <span class="micro-hint tabular-num">
              Showing ${formatCount(loadedTransactions.length)} of ${formatCount(totalCount)} transaction${totalCount === 1 ? '' : 's'}
            </span>
            ${hasMore ? `
              <button type="button" class="btn btn-secondary btn-sm" id="load-more-tx-btn" data-testid="load-more-tx-btn">
                Load More (${formatCount(Math.min(PAGE_SIZE, totalCount - loadedTransactions.length))})
              </button>
            ` : ''}
          </div>
        </div>

        <!-- Collapsible Scheduled Transactions Panel (above Bottom Bar) -->
        ${scheduledPanelHtml}

        <!-- Legacy-Style Register Bottom Bar -->
        <footer class="register-bottom-bar" data-testid="register-bottom-bar">
          <div class="register-bottom-actions">
            <button
              type="button"
              class="btn btn-primary btn-sm"
              id="add-tx-inline-btn"
              data-testid="add-tx-inline-btn"
              ${(accounts || []).length === 0 ? 'disabled title="Add an account first"' : ''}
            >+ Add a new transaction</button>
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              id="add-transfer-inline-btn"
              data-testid="add-transfer-inline-btn"
              ${(accounts || []).length < 2 ? 'disabled title="Add at least 2 accounts to transfer"' : ''}
            >⇄ Make a transfer</button>
            <button
              type="button"
              class="btn ${scheduledOpen ? 'btn-obsidian-outline active' : 'btn-secondary'} btn-sm"
              id="scheduled-tx-toggle-btn"
              data-testid="scheduled-tx-toggle-btn"
              aria-expanded="${scheduledOpen}"
            >${scheduledOpen ? '▾' : '▸'} Scheduled Transactions (${scheduledTransactions.length})</button>
          </div>

          <div class="register-balance-eq tabular-num" data-testid="bottom-balance-equation">
            <span class="eq-term">
              <span class="eq-label">CLEARED</span>
              <span class="eq-val">${escapeHtml(formatMoney(cleared, displayCcy))}</span>
            </span>
            <span class="eq-op">+</span>
            <span class="eq-term">
              <span class="eq-label">UNCLEARED</span>
              <span class="eq-val ${snapZeroCents(uncleared) !== 0 ? 'text-amber' : 'text-muted'}">${escapeHtml(formatMoney(uncleared, displayCcy))}</span>
            </span>
            <span class="eq-op">=</span>
            <span class="eq-term eq-term-total">
              <span class="eq-label">WORKING</span>
              <span class="eq-val ${isNegativeCents(balance) ? 'text-red' : ''}">${escapeHtml(formatMoney(balance, displayCcy))}</span>
            </span>
          </div>
        </footer>
      </div>
    `;

    // True SPA scroll preservation across in-register edits, toggles & drawer expansions
    container.scrollTop = prevScrollTop;
    const schedWrap = container.querySelector('.scheduled-table-wrap');
    if (schedWrap && prevSchedScrollTop > 0) {
      schedWrap.scrollTop = prevSchedScrollTop;
    }

    bindEvents(container, ctx, activeAccount);
  }

  function renderQuickAddRows(qa, showAccountCol, baseCcy, ctx) {
    const accountsList = ctx.accounts || [];
    const categoryGroups = ctx.categoryGroups || [];
    const payees = ctx.payees || [];
    const colSpan = showAccountCol ? 8 : 7;

    const srcAcc = accountsList.find((a) => a.id === qa.accountId) || accountsList[0] || null;
    const srcCcy = (srcAcc?.currencyCode || baseCcy).toUpperCase();
    const isTransfer = qa.mode === 'transfer';
    const dstAcc = isTransfer ? accountsList.find((a) => a.id === qa.transferAccountId) : null;
    const dstCcy = (dstAcc?.currencyCode || srcCcy).toUpperCase();
    const isCrossCcy = isTransfer && Boolean(srcAcc) && Boolean(dstAcc) && srcAcc.id !== dstAcc.id && srcCcy !== dstCcy;
    const transferNeedsCat = isTransfer && Boolean(srcAcc) && Boolean(dstAcc) && Boolean(srcAcc.onBudget) !== Boolean(dstAcc.onBudget);

    const activeAccounts = accountsList.filter((a) => !a.hidden || a.id === qa.accountId);
    const accOpts = activeAccounts
      .map((a) => `<option value="${escapeAttr(a.id)}" ${qa.accountId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml((a.currencyCode || baseCcy).toUpperCase())})</option>`)
      .join('');

    const transferOpts = accountsList
      .filter((a) => a.id !== qa.accountId && (!a.hidden || a.id === qa.transferAccountId))
      .map((a) => `<option value="${escapeAttr(a.id)}" ${qa.transferAccountId === a.id ? 'selected' : ''}>⇄ ${escapeHtml(a.name)} (${escapeHtml((a.currencyCode || baseCcy).toUpperCase())})</option>`)
      .join('');

    const payeeDatalist = payees
      .filter((p) => !p.targetAccountId && p.name)
      .slice(0, 250)
      .map((p) => `<option value="${escapeAttr(p.name)}"></option>`)
      .join('');

    const clearedContent = qa.cleared === 'Reconciled' ? RECONCILED_LOCK_SVG : (qa.cleared === 'Cleared' ? 'C' : 'U');
    const clearedClass = qa.cleared === 'Reconciled'
      ? 'clr-reconciled'
      : (qa.cleared === 'Cleared' ? 'clr-cleared' : 'clr-uncleared');

    let catCellHtml = '';
    if (qa.splitEnabled && !isTransfer) {
      catCellHtml = `<span class="swiss-pill swiss-pill-red">Split (${qa.splitLines.length})</span>`;
    } else if (isTransfer && !transferNeedsCat) {
      catCellHtml = `<span class="cat-badge cat-badge-transfer">Transfer</span>`;
    } else {
      catCellHtml = `
        <select class="select select-sm qa-input" id="qa-category-select" data-testid="qa-category-select" aria-label="Category">
          ${buildCategorySelectOptions(categoryGroups, qa.categoryId)}
        </select>
      `;
    }

    // Inline split breakdown panel inside Quick Add (when user clicks + Split)
    let splitPanelHtml = '';
    if (qa.splitEnabled && !isTransfer) {
      const inflowM = parseMoneyToMilliunits(qa.inflowStr);
      const outflowM = parseMoneyToMilliunits(qa.outflowStr);
      const parentAbs = inflowM && Math.abs(inflowM) > 0
        ? Math.abs(inflowM)
        : (outflowM && Math.abs(outflowM) > 0 ? Math.abs(outflowM) : 0);
      let alloc = 0;
      for (const ln of qa.splitLines) {
        const v = parseMoneyToMilliunits(ln.amountStr);
        if (v !== null) alloc += v;
      }
      const rem = parentAbs - alloc;
      const remClass = rem === 0 && alloc > 0 ? 'text-emerald' : (rem !== 0 ? 'text-red' : 'text-muted');

      const splitLinesHtml = qa.splitLines.map((line, idx) => {
        const isSubTx = Boolean(line.transferAccountId);
        const subDst = isSubTx ? accountsList.find((a) => a.id === line.transferAccountId) : null;
        const subDstCcy = (subDst?.currencyCode || srcCcy).toUpperCase();
        const isSubCross = isSubTx && Boolean(subDst) && subDstCcy !== srcCcy;
        const needsCat = !isSubTx || (srcAcc && subDst && Boolean(srcAcc.onBudget) !== Boolean(subDst.onBudget));

        return `
          <div class="split-line-card" data-qa-split-row="${idx}" data-testid="qa-split-row-${idx}">
            <div class="split-line-top">
              <span class="split-line-idx">${String(idx + 1).padStart(2, '0')}</span>
              <select class="select select-sm" data-qa-split-kind="${idx}" data-testid="qa-split-kind-${idx}">
                ${buildSplitKindSelectOptions(accountsList, qa.accountId, line.transferAccountId, baseCcy)}
              </select>
              ${needsCat ? `
                <select class="select select-sm" data-qa-split-cat="${idx}" data-testid="qa-split-cat-${idx}">
                  ${buildCategorySelectOptions(categoryGroups, line.categoryId)}
                </select>
              ` : `<div class="split-transfer-pill">Same-Budget Transfer</div>`}
              <input
                type="text"
                inputmode="decimal"
                class="input input-sm mono-num split-amt-input"
                placeholder="0.00"
                value="${escapeAttr(line.amountStr)}"
                data-qa-split-amt="${idx}"
                data-testid="qa-split-amount-${idx}"
              />
              <button
                type="button"
                class="micro-icon-btn micro-icon-danger split-del-btn"
                data-qa-split-remove="${idx}"
                data-testid="qa-split-remove-${idx}"
                ${qa.splitLines.length <= 2 ? 'disabled' : ''}
              >×</button>
            </div>
            <div class="split-line-sub">
              ${isSubTx ? `
                <input type="text" class="input input-sm" placeholder="Transfer memo…" value="${escapeAttr(line.memo)}" data-qa-split-memo="${idx}" data-testid="qa-split-memo-${idx}" />
              ` : `
                <input type="text" class="input input-sm" placeholder="Sub-payee (optional, e.g. Wise)…" value="${escapeAttr(line.payeeName || '')}" data-qa-split-payee="${idx}" data-testid="qa-split-payee-${idx}" />
                <input type="text" class="input input-sm" placeholder="Item note…" value="${escapeAttr(line.memo)}" data-qa-split-memo="${idx}" data-testid="qa-split-memo-${idx}" />
              `}
            </div>
            ${isSubCross ? `
              <div class="split-fx-bar" data-testid="qa-split-fx-${idx}">
                <span class="split-fx-label">FX 1 ${escapeHtml(srcCcy)} =</span>
                <input type="text" inputmode="decimal" class="input input-sm mono-num split-fx-input" placeholder="1.0000" value="${escapeAttr(line.fxRateStr)}" data-qa-split-fx-rate="${idx}" data-testid="qa-split-fx-rate-${idx}" />
                <span class="split-fx-label">${escapeHtml(subDstCcy)} → Target</span>
                <input type="text" inputmode="decimal" class="input input-sm mono-num split-fx-input" placeholder="0.00" value="${escapeAttr(line.fxTargetStr)}" data-qa-split-fx-target="${idx}" data-testid="qa-split-fx-target-${idx}" />
                <span class="split-fx-label">${escapeHtml(subDstCcy)}</span>
              </div>
            ` : ''}
          </div>
        `;
      }).join('');

      splitPanelHtml = `
        <div class="qa-split-wrap" data-testid="qa-split-panel">
          <div class="inline-drawer-header">
            <span class="micro-label">RECEIPT &amp; SPLIT BREAKDOWN (${escapeHtml(srcCcy)})</span>
            <div class="inline-drawer-metrics">
              <span class="inline-metric"><span class="micro-label">TOTAL</span> <strong class="tabular-num" data-testid="qa-split-total">${escapeHtml(formatMoney(parentAbs, srcCcy))}</strong></span>
              <span class="inline-metric"><span class="micro-label">ALLOCATED</span> <strong class="tabular-num" data-testid="qa-split-allocated">${escapeHtml(formatMoney(alloc, srcCcy))}</strong></span>
              <span class="inline-metric"><span class="micro-label">REMAINING</span> <strong class="tabular-num ${remClass}" data-testid="qa-split-remaining">${escapeHtml(formatMoney(rem, srcCcy))}</strong></span>
            </div>
          </div>
          <div class="inline-drawer-lines">${splitLinesHtml}</div>
          <div class="qa-split-actions">
            <button type="button" class="btn btn-secondary btn-sm" id="qa-split-add-line" data-testid="qa-split-add-line">+ Add Line</button>
            <button type="button" class="btn btn-ghost btn-sm" id="qa-split-autosum" data-testid="qa-split-autosum">Auto-Sum to Outflow</button>
          </div>
        </div>
      `;
    }

    const fxStripHtml = isCrossCcy ? `
      <div class="qa-fx-strip" data-testid="qa-fx-panel">
        <span class="split-fx-label">POINT-IN-TIME FX · 1 ${escapeHtml(srcCcy)} =</span>
        <input type="text" inputmode="decimal" class="input input-sm mono-num split-fx-input" id="qa-fx-rate-input" value="${escapeAttr(qa.fxRateStr)}" placeholder="1.0000" data-testid="qa-fx-rate-input" />
        <span class="split-fx-label">${escapeHtml(dstCcy)} → Resolved Target</span>
        <input type="text" inputmode="decimal" class="input input-sm mono-num split-fx-input" id="qa-fx-target-input" value="${escapeAttr(qa.fxTargetStr)}" placeholder="0.00" data-testid="qa-fx-target-input" />
        <span class="split-fx-label">${escapeHtml(dstCcy)}</span>
        <button type="button" class="link-btn" id="qa-fx-reset-btn" data-testid="qa-fx-reset-btn">Default Rate</button>
      </div>
    ` : '';

    return `
      <tr class="tx-quick-add-row" data-testid="tx-quick-add-row">
        <td class="col-select"></td>
        <td class="col-date">
          <input type="date" class="input input-sm mono-text qa-input" id="qa-date-input" value="${escapeAttr(qa.date)}" data-testid="qa-date-input" aria-label="Transaction date" />
        </td>
        ${showAccountCol ? `
          <td class="col-account">
            <select class="select select-sm qa-input" id="qa-account-select" data-testid="qa-account-select" aria-label="Account">
              ${accOpts}
            </select>
          </td>
        ` : ''}
        <td class="col-payee">
          ${isTransfer ? `
            <select class="select select-sm qa-input" id="qa-transfer-account-select" data-testid="qa-transfer-account-select" aria-label="Transfer counterparty account">
              ${transferOpts}
            </select>
          ` : `
            <input type="text" class="input input-sm qa-input" id="qa-payee-input" placeholder="Payee…" value="${escapeAttr(qa.payeeName)}" data-testid="qa-payee-input" aria-label="Payee" />
          `}
        </td>
        <td class="col-category">${catCellHtml}</td>
        <td class="col-memo">
          <input type="text" class="input input-sm qa-input" id="qa-memo-input" placeholder="Memo…" value="${escapeAttr(qa.memo)}" data-testid="qa-memo-input" aria-label="Memo" />
        </td>
        <td class="col-num col-amount qa-amount-cell">
          <div class="qa-dual-amounts">
            <input type="text" inputmode="decimal" class="input input-sm mono-num qa-amt-input" id="qa-outflow-input" placeholder="Outflow" value="${escapeAttr(qa.outflowStr)}" data-testid="qa-outflow-input" aria-label="Outflow (${escapeAttr(srcCcy)})" title="Outflow (${escapeAttr(srcCcy)})" />
            <input type="text" inputmode="decimal" class="input input-sm mono-num qa-amt-input qa-inflow-input" id="qa-inflow-input" placeholder="Inflow" value="${escapeAttr(qa.inflowStr)}" data-testid="qa-inflow-input" aria-label="Inflow (${escapeAttr(srcCcy)})" title="Inflow (${escapeAttr(srcCcy)})" />
          </div>
        </td>
        <td class="col-cleared">
          <button type="button" class="cleared-chip ${clearedClass}" id="qa-cleared-btn" data-testid="qa-cleared-btn" title="${qa.cleared === 'Reconciled' ? 'Reconciled' : `Status: ${escapeAttr(qa.cleared)} (click to cycle)`}" aria-label="${escapeAttr(qa.cleared)}">${clearedContent}</button>
        </td>
      </tr>
      <tr class="tx-quick-add-bar" data-testid="tx-quick-add-bar">
        <td colspan="${colSpan}">
          <div class="qa-subbar-inner">
            ${fxStripHtml}
            ${splitPanelHtml}
            <div class="qa-subbar-controls">
              <div class="qa-subbar-left">
                <span class="swiss-tag">${isTransfer ? `TRANSFER · ${escapeHtml(srcCcy)}${isCrossCcy ? ` → ${escapeHtml(dstCcy)}` : ''}` : `NEW ENTRY · ${escapeHtml(srcCcy)}`}</span>
                ${!isTransfer ? `
                  <button type="button" class="link-btn split-toggle-link" id="qa-split-toggle" data-testid="qa-split-toggle">
                    ${qa.splitEnabled ? 'Remove Split' : '+ Split Transaction'}
                  </button>
                ` : ''}
                <span class="micro-hint">Enter to save · Esc to cancel</span>
              </div>
              <div class="qa-subbar-right">
                <span class="qa-inline-err hidden" id="qa-error" data-testid="qa-error"></span>
                <button type="button" class="btn btn-ghost btn-sm" id="qa-cancel-btn" data-testid="qa-cancel-btn" title="Cancel (Esc)">Cancel</button>
                <button type="button" class="btn btn-secondary btn-sm" id="qa-save-another-btn" data-testid="qa-save-another-btn">Save &amp; Another</button>
                <button type="button" class="btn btn-primary btn-sm" id="qa-save-btn" data-testid="qa-save-btn">Save</button>
              </div>
            </div>
          </div>
        </td>
      </tr>
    `;
  }

  function renderTxRow(tx, displayCcy, showAccountCol, baseCcy, ctx) {
    const accountsList = ctx.accounts || [];
    const rowCcy = (tx.accountCurrency || displayCcy || baseCcy).toUpperCase();
    const isOutflow = tx.amount < 0;
    const isInflow = tx.amount > 0;
    const amtClass = isInflow ? 'text-emerald' : (isOutflow ? 'text-ink' : 'text-muted');
    const clearedState = tx.cleared || 'Uncleared';
    const clearedContent = clearedState === 'Reconciled' ? RECONCILED_LOCK_SVG : (clearedState === 'Cleared' ? 'C' : 'U');
    const clearedClass = clearedState === 'Reconciled'
      ? 'clr-reconciled'
      : (clearedState === 'Cleared' ? 'clr-cleared' : 'clr-uncleared');

    const hasSplits = Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0;
    const isSplitExpanded = hasSplits && expandedSplits.has(tx.id);
    const isDrawerOpen = inlineDrawerTxId === tx.id;
    const isTransfer = Boolean(tx.transferAccountId);
    const isCrossCcyTransfer = isTransfer && tx.transferCurrency && tx.transferCurrency.toUpperCase() !== rowCcy;

    const legRate = (isCrossCcyTransfer && tx.transferAmount && tx.amount)
      ? Math.abs(tx.transferAmount) / Math.abs(tx.amount)
      : (tx.exchangeRate || 1);

    const fxTag = isCrossCcyTransfer
      ? `<span class="fx-badge-inline" title="Point-in-time FX: 1 ${escapeAttr(rowCcy)} = ${escapeAttr(formatFxRate(legRate))} ${escapeAttr(tx.transferCurrency)} (Counterpart: ${escapeAttr(formatMoney(tx.transferAmount || 0, tx.transferCurrency))})">FX ${escapeHtml(formatFxRate(legRate))}</span>`
      : '';

    const catDisplay = hasSplits
      ? `<button type="button" class="split-toggle-btn" data-toggle-split="${escapeAttr(tx.id)}">
           ${isSplitExpanded ? '▾' : '▸'} Split (${tx.subTransactions.length})
         </button>`
      : (tx.categoryName
          ? `<span class="cat-badge">${escapeHtml(tx.categoryName)}</span>`
          : (isTransfer ? `<span class="cat-badge cat-badge-transfer">Transfer</span>${fxTag}` : '<span class="text-muted">—</span>'));

    const amountFormatted = formatMoney(tx.amount, rowCcy, { showCode: showAccountCol, showPlus: isInflow });
    const colSpan = showAccountCol ? 8 : 7;

    const isSelected = selectedTxIds.has(tx.id);
    const mainRow = `
      <tr class="tx-row tx-row-clickable ${isDrawerOpen ? 'tx-row-expanded' : ''} ${isSelected ? 'tx-row-selected' : ''}" data-tx-id="${escapeAttr(tx.id)}" data-testid="tx-row-${escapeAttr(tx.id)}" title="${isTransfer ? 'Click to inspect transfer details' : 'Click row to break down or edit sub-transactions inline'}">
        <td class="col-select">
          <input
            type="checkbox"
            class="tx-select-cb"
            data-select-tx="${escapeAttr(tx.id)}"
            data-testid="tx-select-${escapeAttr(tx.id)}"
            aria-label="Select transaction"
            ${isSelected ? 'checked' : ''}
          />
        </td>
        <td class="col-date mono-text tabular-num">${escapeHtml(tx.date)}</td>
        ${showAccountCol ? `<td class="col-account" title="${escapeAttr(tx.accountName || '')}">${escapeHtml(tx.accountName || '')}</td>` : ''}
        <td class="col-payee">
          <div class="payee-cell">
            ${isTransfer ? '<span class="transfer-arrow" title="Transfer">⇄</span>' : ''}
            <span>${escapeHtml(tx.payeeName || '—')}</span>
            ${tx.categoryName && isCrossCcyTransfer ? fxTag : ''}
          </div>
        </td>
        <td class="col-category">${catDisplay}</td>
        <td class="col-memo" title="${escapeAttr(tx.memo || '')}">${escapeHtml(tx.memo || '')}</td>
        <td class="col-num col-amount tabular-num ${amtClass}">
          ${escapeHtml(amountFormatted)}
        </td>
        <td class="col-cleared">
          <button
            type="button"
            class="cleared-chip ${clearedClass}"
            data-toggle-cleared="${escapeAttr(tx.id)}"
            data-cleared-state="${escapeAttr(clearedState)}"
            data-testid="tx-cleared-${escapeAttr(tx.id)}"
            title="${clearedState === 'Reconciled' ? 'Reconciled' : `Status: ${escapeAttr(clearedState)}. Click to cycle U → C → Reconciled.`}"
            aria-label="${escapeAttr(clearedState)}"
          >${clearedContent}</button>
        </td>
      </tr>
    `;

    let extraRows = '';

    // Aligned tabular split breakdown rows (when Split badge is toggled open)
    if (isSplitExpanded && !isDrawerOpen) {
      extraRows += tx.subTransactions.map((st) => {
        const isSubTransfer = Boolean(st.transferAccountId);
        const targetAcc = isSubTransfer ? accountsList.find((a) => a.id === st.transferAccountId) : null;
        const targetCcy = (st.transferCurrency || targetAcc?.currencyCode || '').toUpperCase();
        const isSubCrossCcy = isSubTransfer && targetCcy && targetCcy !== rowCcy;
        const subRate = (isSubCrossCcy && st.transferAmount && st.amount)
          ? Math.abs(st.transferAmount) / Math.abs(st.amount)
          : (st.exchangeRate || 1);

        const subPayeeLabel = isSubTransfer
          ? `⇄ Transfer : ${targetAcc?.name || st.payeeName || 'Account'}`
          : (st.payeeName ? `↳ ${st.payeeName}` : '↳ Split Line');

        const subFxTag = isSubCrossCcy
          ? `<span class="fx-badge-inline" title="Point-in-time FX: 1 ${escapeAttr(rowCcy)} = ${escapeAttr(formatFxRate(subRate))} ${escapeAttr(targetCcy)} (${escapeAttr(formatMoney(st.transferAmount || 0, targetCcy))})">FX ${escapeHtml(formatFxRate(subRate))} → ${escapeHtml(formatMoney(st.transferAmount || 0, targetCcy))}</span>`
          : '';

        const subCatHtml = st.categoryName
          ? `<span class="cat-badge">${escapeHtml(st.categoryName)}</span>`
          : (isSubTransfer ? `<span class="cat-badge cat-badge-transfer">Transfer</span>` : '<span class="text-muted">—</span>');

        return `
          <tr class="tx-split-subrow" data-testid="tx-split-subrow-${escapeAttr(st.id || '')}">
            <td class="col-select"></td>
            <td class="col-date"></td>
            ${showAccountCol ? '<td></td>' : ''}
            <td class="split-indent">
              <span>${escapeHtml(subPayeeLabel)}</span>
              ${subFxTag}
            </td>
            <td>${subCatHtml}</td>
            <td class="col-memo">${escapeHtml(st.memo || '')}</td>
            <td class="col-num tabular-num ${st.amount > 0 ? 'text-emerald' : 'text-ink'}">
              ${escapeHtml(formatMoney(st.amount, rowCcy, { showCode: showAccountCol }))}
            </td>
            <td></td>
          </tr>
        `;
      }).join('');
    }

    // Inline expandable quick-add sub-transactions drawer (opened by clicking the transaction row)
    if (isDrawerOpen) {
      extraRows += renderInlineDrawerRow(tx, rowCcy, colSpan, baseCcy, ctx);
    }

    return mainRow + extraRows;
  }

  function renderFrozenFXBarHtml(tx, rowCcy, baseCcy, fxRates) {
    if (!rowCcy || !baseCcy || rowCcy === baseCcy) return '';

    const hasBaseMinor = typeof tx.baseAmountMinor === 'number' && typeof tx.baseDecimalPlaces === 'number' && tx.baseDecimalPlaces >= 0;
    const baseEquivMilli = hasBaseMinor
      ? Math.round((tx.baseAmountMinor / Math.pow(10, tx.baseDecimalPlaces)) * 1000)
      : Math.round((tx.amount || 0) * ((tx.fxRate > 0 ? tx.fxRate : getRateToBase(fxRates, rowCcy, baseCcy))));

    let initRate = typeof tx.fxRate === 'number' && tx.fxRate > 0 ? tx.fxRate : 0;
    if (!initRate && tx.amount && baseEquivMilli) {
      initRate = Math.abs(baseEquivMilli / tx.amount);
    }
    if (!initRate) {
      initRate = getRateToBase(fxRates, rowCcy, baseCcy);
    }

    return `
      <div class="tx-fx-override-bar" data-testid="tx-fx-override">
        <div class="tx-fx-override-left">
          <span class="swiss-tag">FROZEN FX</span>
          <span class="tx-fx-override-eq mono-text">1 ${escapeHtml(rowCcy)} =</span>
          <input
            type="text"
            inputmode="decimal"
            class="input input-sm mono-num tx-fx-override-input"
            value="${escapeAttr(formatFxRate(initRate))}"
            data-fx-override-input
            data-testid="tx-fx-override-input"
            aria-label="Frozen exchange rate from ${escapeAttr(rowCcy)} to ${escapeAttr(baseCcy)}"
          />
          <span class="tx-fx-override-eq mono-text">${escapeHtml(baseCcy)}</span>
          <span class="tx-fx-override-equiv tabular-num" data-fx-override-equiv data-testid="tx-fx-override-equiv">
            (= ${escapeHtml(formatMoney(baseEquivMilli, baseCcy, { showPlus: baseEquivMilli > 0 }))})
          </span>
        </div>
        <div class="tx-fx-override-right">
          <span class="tx-fx-override-err hidden" data-fx-override-err data-testid="tx-fx-override-error"></span>
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            data-fx-override-save="${escapeAttr(tx.id)}"
            data-testid="tx-fx-override-save"
          >Update FX</button>
        </div>
      </div>
    `;
  }

  function renderInlineDrawerRow(tx, rowCcy, colSpan, baseCcy, ctx) {
    const accountsList = ctx.accounts || [];
    const categoryGroups = ctx.categoryGroups || [];
    const payees = ctx.payees || [];
    const isTransfer = Boolean(tx.transferAccountId);
    const frozenFXHtml = renderFrozenFXBarHtml(tx, rowCcy, baseCcy, ctx.fxRates);

    const trashIconSvg = `<svg class="tx-trash-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/><line x1="10" x2="10" y1="11" y2="17"/><line x1="14" x2="14" y1="11" y2="17"/></svg>`;
    const deleteBtnHtml = `<button type="button" class="btn btn-danger-outline btn-sm tx-drawer-delete-btn" data-delete-tx="${escapeAttr(tx.id)}" data-testid="tx-delete-${escapeAttr(tx.id)}" title="Delete transaction" aria-label="Delete transaction">${trashIconSvg}</button>`;

    if (isTransfer) {
      const targetAcc = accountsList.find((a) => a.id === tx.transferAccountId);
      const targetCcy = (tx.transferCurrency || targetAcc?.currencyCode || rowCcy).toUpperCase();
      const rate = (tx.transferAmount && tx.amount) ? Math.abs(tx.transferAmount) / Math.abs(tx.amount) : (tx.exchangeRate || 1);
      return `
        <tr class="tx-inline-drawer-row" data-testid="tx-inline-drawer-${escapeAttr(tx.id)}">
          <td colspan="${colSpan}">
            <div class="inline-drawer-box inline-drawer-transfer-wrap">
              <div class="inline-drawer-transfer-top">
                <div class="inline-drawer-transfer-info">
                  <span class="swiss-pill swiss-pill-red">TRANSFER</span>
                  <span>Counterparty: <strong>${escapeHtml(targetAcc?.name || tx.payeeName || 'Account')}</strong> (${escapeHtml(targetCcy)})</span>
                  ${targetCcy !== rowCcy ? `<span class="mono-text">· 1 ${escapeHtml(rowCcy)} = ${escapeHtml(formatFxRate(rate))} ${escapeHtml(targetCcy)} (${escapeHtml(formatMoney(tx.transferAmount || 0, targetCcy))})</span>` : ''}
                </div>
                <div class="inline-drawer-actions">
                  ${deleteBtnHtml}
                  <button type="button" class="btn btn-secondary btn-sm" data-inline-open-modal="${escapeAttr(tx.id)}" data-testid="tx-edit-${escapeAttr(tx.id)}">Edit Details</button>
                  <button type="button" class="btn btn-ghost btn-sm" data-inline-cancel>Close</button>
                </div>
              </div>
              ${frozenFXHtml}
            </div>
          </td>
        </tr>
      `;
    }

    const lines = inlineDrafts.get(tx.id) || [];
    const srcAcc = accountsList.find((a) => a.id === tx.accountId) || null;
    const parentAbs = Math.abs(tx.amount || 0);
    let allocated = 0;
    for (const ln of lines) {
      const v = parseMoneyToMilliunits(ln.amountStr);
      if (v !== null) allocated += v;
    }
    const remaining = parentAbs - allocated;
    const remClass = remaining === 0 && allocated > 0
      ? 'text-emerald'
      : (remaining !== 0 ? 'text-red' : 'text-muted');

    const payeeDatalistOpts = payees
      .filter((p) => !p.targetAccountId && p.name)
      .slice(0, 200)
      .map((p) => `<option value="${escapeAttr(p.name)}"></option>`)
      .join('');

    const linesHtml = lines.map((line, idx) => {
      const isSubTransfer = Boolean(line.transferAccountId);
      const dst = isSubTransfer ? accountsList.find((a) => a.id === line.transferAccountId) : null;
      const dstCcy = (dst?.currencyCode || rowCcy).toUpperCase();
      const isSubCrossCcy = isSubTransfer && Boolean(dst) && dstCcy !== rowCcy;
      const lineNeedsCat = !isSubTransfer || (srcAcc && dst && Boolean(srcAcc.onBudget) !== Boolean(dst.onBudget));

      return `
        <div class="split-line-card" data-inline-row="${idx}" data-testid="inline-split-row-${idx}">
          <div class="split-line-top">
            <span class="split-line-idx">${String(idx + 1).padStart(2, '0')}</span>
            <select class="select select-sm" data-inline-kind="${idx}" data-testid="inline-split-kind-${idx}" aria-label="Inline split ${idx + 1} type">
              ${buildSplitKindSelectOptions(accountsList, tx.accountId, line.transferAccountId, baseCcy)}
            </select>
            ${lineNeedsCat ? `
              <select class="select select-sm" data-inline-cat="${idx}" data-testid="inline-split-cat-${idx}" aria-label="Inline split ${idx + 1} category">
                ${buildCategorySelectOptions(categoryGroups, line.categoryId)}
              </select>
            ` : `
              <div class="split-transfer-pill">Same-Budget Transfer</div>
            `}
            <input
              type="text"
              inputmode="decimal"
              class="input input-sm mono-num split-amt-input"
              placeholder="0.00"
              value="${escapeAttr(line.amountStr)}"
              data-inline-amt="${idx}"
              data-testid="inline-split-amount-${idx}"
            />
            <button
              type="button"
              class="micro-icon-btn micro-icon-danger split-del-btn"
              data-inline-remove="${idx}"
              data-testid="inline-split-remove-${idx}"
              aria-label="Remove sub-transaction"
              ${lines.length <= 2 ? 'disabled title="At least 2 sub-transactions required"' : ''}
            >×</button>
          </div>
          <div class="split-line-sub">
            ${isSubTransfer ? `
              <input
                type="text"
                class="input input-sm"
                placeholder="Transfer memo (optional)…"
                value="${escapeAttr(line.memo)}"
                data-inline-memo="${idx}"
                data-testid="inline-split-memo-${idx}"
              />
            ` : `
              <input
                type="text"
                class="input input-sm"
                placeholder="Sub-payee (optional, e.g. Wise)…"
                value="${escapeAttr(line.payeeName || '')}"
                data-inline-payee="${idx}"
                data-testid="inline-split-payee-${idx}"
              />
              <input
                type="text"
                class="input input-sm"
                placeholder="Item memo…"
                value="${escapeAttr(line.memo)}"
                data-inline-memo="${idx}"
                data-testid="inline-split-memo-${idx}"
              />
            `}
          </div>
          ${isSubCrossCcy ? `
            <div class="split-fx-bar" data-testid="inline-split-fx-${idx}">
              <span class="split-fx-label">FX 1 ${escapeHtml(rowCcy)} =</span>
              <input
                type="text"
                inputmode="decimal"
                class="input input-sm mono-num split-fx-input"
                placeholder="1.0000"
                value="${escapeAttr(line.fxRateStr)}"
                data-inline-fx-rate="${idx}"
                data-testid="inline-split-fx-rate-${idx}"
              />
              <span class="split-fx-label">${escapeHtml(dstCcy)} → Target</span>
              <input
                type="text"
                inputmode="decimal"
                class="input input-sm mono-num split-fx-input"
                placeholder="0.00"
                value="${escapeAttr(line.fxTargetStr)}"
                data-inline-fx-target="${idx}"
                data-testid="inline-split-fx-target-${idx}"
              />
              <span class="split-fx-label">${escapeHtml(dstCcy)}</span>
            </div>
          ` : ''}
        </div>
      `;
    }).join('');

    return `
      <tr class="tx-inline-drawer-row" data-testid="tx-inline-drawer-${escapeAttr(tx.id)}">
        <td colspan="${colSpan}">
          <div class="inline-drawer-box" data-testid="tx-inline-split-editor">
            <div class="inline-drawer-header">
              <div class="inline-drawer-title-group">
                <span class="micro-label">INLINE SUB-TRANSACTIONS · ${escapeHtml(rowCcy)}</span>
                <span class="inline-drawer-sub">${escapeHtml(tx.payeeName || 'Transaction')} (${tx.amount < 0 ? 'Outflow' : 'Inflow'})</span>
              </div>
              <div class="inline-drawer-metrics">
                <span class="inline-metric"><span class="micro-label">TOTAL</span> <strong class="tabular-num" data-testid="inline-split-total">${escapeHtml(formatMoney(parentAbs, rowCcy))}</strong></span>
                <span class="inline-metric"><span class="micro-label">ALLOCATED</span> <strong class="tabular-num" data-testid="inline-split-allocated">${escapeHtml(formatMoney(allocated, rowCcy))}</strong></span>
                <span class="inline-metric"><span class="micro-label">REMAINING</span> <strong class="tabular-num ${remClass}" data-testid="inline-split-remaining">${escapeHtml(formatMoney(remaining, rowCcy))}</strong></span>
              </div>
            </div>

            <div class="inline-drawer-lines">${linesHtml}</div>

            ${frozenFXHtml}

            <div class="inline-error hidden" id="inline-split-error" data-testid="inline-split-error"></div>

            <div class="inline-drawer-footer">
              <div class="inline-drawer-footer-left">
                <button type="button" class="btn btn-secondary btn-sm" data-inline-add-line data-testid="inline-split-add-line">+ Add Line</button>
                <button type="button" class="btn btn-ghost btn-sm ${remaining === 0 ? 'hidden' : ''}" data-inline-fill-rem data-testid="inline-split-fill-rem">Fill Remainder (${escapeHtml(formatMoney(remaining, rowCcy, { showCode: false }))})</button>
              </div>
              <div class="inline-drawer-actions">
                ${deleteBtnHtml}
                <button type="button" class="btn btn-secondary btn-sm" data-inline-open-modal="${escapeAttr(tx.id)}" data-testid="tx-edit-${escapeAttr(tx.id)}">Edit Details</button>
                <button type="button" class="btn btn-ghost btn-sm" data-inline-cancel data-testid="inline-split-cancel">Cancel</button>
                <button type="button" class="btn btn-primary btn-sm" data-inline-save="${escapeAttr(tx.id)}" data-testid="inline-split-save">Save Split</button>
              </div>
            </div>
          </div>
        </td>
      </tr>
    `;
  }

  function bindEvents(container, ctx, activeAccount) {
    const { budget, accounts, categoryGroups, payees, fxRates, onSelectAccount, onDataMutated } = ctx;

    const searchBox = container.querySelector('#tx-search-box');
    const searchInput = container.querySelector('#tx-search-input');
    const searchDropdown = container.querySelector('#tx-search-dropdown');

    let currentSuggestions = [];

    const renderDropdown = () => {
      if (!searchDropdown) return;
      if (!searchDropdownOpen) {
        searchDropdown.classList.add('hidden');
        return;
      }
      currentSuggestions = buildSearchSuggestions(searchQuery, {
        payees,
        categoryGroups,
        accounts,
      });
      if (searchQuery.trim() && currentSuggestions.length === 0) {
        searchDropdown.classList.add('hidden');
        return;
      }
      if (searchDropdownActiveIdx >= currentSuggestions.length) {
        searchDropdownActiveIdx = currentSuggestions.length - 1;
      }
      searchDropdown.innerHTML = renderSearchDropdownHtml(currentSuggestions, searchDropdownActiveIdx);
      searchDropdown.classList.remove('hidden');

      searchDropdown.querySelectorAll('[data-dd-idx]').forEach((btn) => {
        btn.addEventListener('mousedown', (ev) => {
          ev.preventDefault();
          const idx = Number.parseInt(btn.getAttribute('data-dd-idx'), 10);
          if (Number.isFinite(idx) && currentSuggestions[idx]) {
            applySuggestion(currentSuggestions[idx]);
          }
        });
      });
    };

    const triggerSearchRender = (keepDropdownOpen = false) => {
      clearTimeout(searchDebounce);
      render(container, ctx, { preserveFilters: true, resetPagination: true }).then(() => {
        if (ctx.isStale?.()) return;
        const refreshed = container.querySelector('#tx-search-input');
        if (refreshed) {
          refreshed.focus();
          refreshed.setSelectionRange(refreshed.value.length, refreshed.value.length);
        }
        if (!keepDropdownOpen) {
          searchDropdownOpen = false;
          container.querySelector('#tx-search-dropdown')?.classList.add('hidden');
        }
      });
    };

    const applySuggestion = (item) => {
      if (!item) return;
      if (item.kind === 'template') {
        searchQuery = item.template || '';
        searchDropdownOpen = true;
        searchDropdownActiveIdx = -1;
        if (searchInput) {
          searchInput.value = searchQuery;
          searchInput.focus();
          searchInput.setSelectionRange(searchInput.value.length, searchInput.value.length);
        }
        renderDropdown();
        return;
      }
      if (item.kind === 'chip' && item.chip) {
        const dup = searchChips.some(
          (c) => c.field === item.chip.field && c.value === item.chip.value && Boolean(c.negated) === Boolean(item.chip.negated)
        );
        if (!dup) {
          searchChips.push({
            id: nextChipSeq++,
            field: item.chip.field,
            value: item.chip.value,
            displayValue: item.chip.displayValue || '',
            negated: Boolean(item.chip.negated),
          });
        }
        searchQuery = '';
        searchDropdownOpen = false;
        searchDropdownActiveIdx = -1;
        triggerSearchRender(false);
      }
    };

    if (searchDropdownOpen) {
      renderDropdown();
    }

    searchBox?.addEventListener('mousedown', (e) => {
      if (e.target === searchBox && searchInput) {
        e.preventDefault();
        searchInput.focus();
      }
    });

    searchInput?.addEventListener('focus', () => {
      searchDropdownOpen = true;
      searchDropdownActiveIdx = -1;
      renderDropdown();
    });

    searchInput?.addEventListener('blur', () => {
      searchDropdownOpen = false;
      searchDropdownActiveIdx = -1;
      searchDropdown?.classList.add('hidden');
    });

    searchInput?.addEventListener('input', (e) => {
      searchQuery = e.target.value;
      searchDropdownOpen = true;
      searchDropdownActiveIdx = -1;
      renderDropdown();
      clearTimeout(searchDebounce);
      searchDebounce = setTimeout(() => {
        if (ctx.isStale?.()) return;
        const wasFocused = document.activeElement?.id === 'tx-search-input';
        render(container, ctx, { preserveFilters: true, resetPagination: true }).then(() => {
          if (ctx.isStale?.() || !wasFocused) return;
          const refreshed = container.querySelector('#tx-search-input');
          if (refreshed) {
            refreshed.focus();
            refreshed.setSelectionRange(refreshed.value.length, refreshed.value.length);
          }
        });
      }, 180);
    });

    searchInput?.addEventListener('keydown', (e) => {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        if (!searchDropdownOpen) {
          searchDropdownOpen = true;
          searchDropdownActiveIdx = 0;
        } else if (currentSuggestions.length > 0) {
          searchDropdownActiveIdx = (searchDropdownActiveIdx + 1) % currentSuggestions.length;
        }
        renderDropdown();
        searchDropdown?.querySelector('.tx-search-dd-item.active')?.scrollIntoView({ block: 'nearest' });
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        if (searchDropdownOpen && currentSuggestions.length > 0) {
          searchDropdownActiveIdx = searchDropdownActiveIdx <= 0
            ? currentSuggestions.length - 1
            : searchDropdownActiveIdx - 1;
          renderDropdown();
          searchDropdown?.querySelector('.tx-search-dd-item.active')?.scrollIntoView({ block: 'nearest' });
        }
        return;
      }
      if (e.key === 'Enter') {
        e.preventDefault();
        if (searchDropdownOpen && searchDropdownActiveIdx >= 0 && currentSuggestions[searchDropdownActiveIdx]) {
          applySuggestion(currentSuggestions[searchDropdownActiveIdx]);
        } else {
          searchDropdownOpen = false;
          searchDropdown?.classList.add('hidden');
          triggerSearchRender(false);
        }
        return;
      }
      if (e.key === 'Escape') {
        if (searchDropdownOpen) {
          e.preventDefault();
          searchDropdownOpen = false;
          searchDropdownActiveIdx = -1;
          searchDropdown?.classList.add('hidden');
        }
        return;
      }
      if (e.key === 'Backspace' && searchInput.value === '' && searchChips.length > 0) {
        e.preventDefault();
        searchChips.pop();
        triggerSearchRender(false);
      }
    });

    container.querySelectorAll('[data-remove-chip]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const id = Number.parseInt(btn.getAttribute('data-remove-chip'), 10);
        searchChips = searchChips.filter((c) => c.id !== id);
        triggerSearchRender(false);
      });
    });

    container.querySelector('#tx-search-clear-btn')?.addEventListener('click', () => {
      searchQuery = '';
      searchChips = [];
      searchDropdownOpen = false;
      searchDropdownActiveIdx = -1;
      triggerSearchRender(false);
    });

    container.querySelector('#tx-category-filter')?.addEventListener('change', (e) => {
      categoryFilter = e.target.value;
      render(container, ctx, { preserveFilters: true, resetPagination: true });
    });

    const tfTrigger = container.querySelector('#tx-timeframe-trigger');
    tfTrigger?.addEventListener('click', () => {
      clearTimeout(searchDebounce);
      const anchor = availableMonths[0] || budget.latestMonth || currentYearMonth();
      openTimeframePopover({
        triggerEl: tfTrigger,
        tf: timeframe,
        anchorMonth: anchor,
        availableMonths,
        align: 'right',
        testIdPrefix: 'tx-tf',
        onApply: (nextTf) => {
          timeframe = nextTf;
          render(container, ctx, { preserveFilters: true, resetPagination: true });
        },
      });
    });

    container.querySelector('#tx-account-jump')?.addEventListener('change', (e) => {
      onSelectAccount(e.target.value || null);
    });
    container.querySelector('#show-all-accounts-btn')?.addEventListener('click', () => {
      onSelectAccount(null);
    });

    container.querySelector('#clear-filters-btn')?.addEventListener('click', () => {
      closeActiveTimeframePopover();
      searchQuery = '';
      searchChips = [];
      searchDropdownOpen = false;
      searchDropdownActiveIdx = -1;
      categoryFilter = '';
      timeframe = { mode: 'all', from: '', through: '', preset: 'all' };
      render(container, ctx, { preserveFilters: true, resetPagination: true });
    });

    container.querySelector('#load-more-tx-btn')?.addEventListener('click', () => {
      render(container, ctx, { preserveFilters: true, resetPagination: false });
    });

    // Legacy-Style Register Bottom Bar buttons
    container.querySelector('#add-tx-inline-btn')?.addEventListener('click', () => {
      inlineDrawerTxId = null;
      quickAdd = createQuickAddState('tx', ctx, activeAccount);
      draw(container, ctx, activeAccount);
      container.querySelector('#qa-payee-input')?.focus();
    });

    container.querySelector('#add-transfer-inline-btn')?.addEventListener('click', () => {
      inlineDrawerTxId = null;
      quickAdd = createQuickAddState('transfer', ctx, activeAccount);
      draw(container, ctx, activeAccount);
      container.querySelector('#qa-outflow-input')?.focus();
    });

    container.querySelector('#scheduled-tx-toggle-btn')?.addEventListener('click', () => {
      scheduledOpen = !scheduledOpen;
      draw(container, ctx, activeAccount);
    });

    // Bind Scheduled Transactions panel events when open
    if (scheduledOpen) {
      bindScheduledPanelEvents(container, {
        budget,
        accounts,
        categoryGroups,
        payees,
        scheduledList: scheduledTransactions,
        activeAccount,
        buildCategoryOptions: buildCategorySelectOptions,
        onMutated: onDataMutated,
      });
    }

    // Bind In-Row Quick Add events when active
    if (quickAdd) {
      bindQuickAddEvents(container, ctx, activeAccount);
    }

    container.querySelector('#edit-active-account-btn')?.addEventListener('click', () => {
      if (!activeAccount) return;
      openAccountModal({
        account: activeAccount,
        currencyCode: activeAccount.currencyCode || budget.currencyCode,
        onSave: async (payload) => {
          await api.updateAccount(
            budget.id,
            activeAccount.id,
            payload.name,
            payload.accountType,
            payload.currencyCode,
            payload.onBudget,
            payload.hidden
          );
          showToast(`Updated account "${payload.name}" (${payload.currencyCode})`, 'success');
          await onDataMutated();
        },
      });
    });

    container.querySelector('#delete-active-account-btn')?.addEventListener('click', async () => {
      if (!activeAccount) return;
      const ok = await confirmDialog({
        title: 'Delete Account',
        message: `Permanently delete "${activeAccount.name}" and all of its transactions? This cannot be undone.`,
        confirmLabel: 'Delete Account',
        danger: true,
      });
      if (!ok) return;
      try {
        await api.deleteAccount(budget.id, activeAccount.id);
        showToast(`Deleted account "${activeAccount.name}"`, 'info');
        onSelectAccount(null);
        await onDataMutated();
      } catch (err) {
        showToast(err.message || 'Failed to delete account', 'error');
      }
    });

    container.querySelectorAll('[data-toggle-split]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const id = btn.getAttribute('data-toggle-split');
        if (inlineDrawerTxId === id) {
          inlineDrawerTxId = null;
        }
        if (expandedSplits.has(id)) expandedSplits.delete(id);
        else expandedSplits.add(id);
        draw(container, ctx, activeAccount);
      });
    });

    // Multi-select checkboxes (select-all + Shift+Click range select) & Bulk Action Bar
    const selectAllCb = container.querySelector('#tx-select-all');
    if (selectAllCb) {
      selectAllCb.indeterminate = selectedTxIds.size > 0 && selectedTxIds.size < loadedTransactions.length;
      selectAllCb.addEventListener('change', () => {
        if (selectAllCb.checked) {
          loadedTransactions.forEach((tx) => selectedTxIds.add(tx.id));
        } else {
          selectedTxIds.clear();
        }
        lastCheckedTxId = null;
        draw(container, ctx, activeAccount);
      });
    }

    container.querySelectorAll('[data-select-tx]').forEach((cb) => {
      cb.addEventListener('click', (e) => {
        e.stopPropagation();
        const txId = cb.getAttribute('data-select-tx');
        if (!txId) return;
        const checked = Boolean(cb.checked);
        if (e.shiftKey && lastCheckedTxId) {
          const ids = loadedTransactions.map((t) => t.id);
          const a = ids.indexOf(lastCheckedTxId);
          const b = ids.indexOf(txId);
          if (a >= 0 && b >= 0) {
            const [lo, hi] = a < b ? [a, b] : [b, a];
            for (let i = lo; i <= hi; i += 1) {
              if (checked) selectedTxIds.add(ids[i]);
              else selectedTxIds.delete(ids[i]);
            }
          }
        } else if (checked) {
          selectedTxIds.add(txId);
        } else {
          selectedTxIds.delete(txId);
        }
        lastCheckedTxId = txId;
        draw(container, ctx, activeAccount);
      });
    });

    container.querySelector('#bulk-clear-btn')?.addEventListener('click', () => {
      selectedTxIds.clear();
      lastCheckedTxId = null;
      draw(container, ctx, activeAccount);
    });

    container.querySelector('#bulk-cleared-select')?.addEventListener('change', async (e) => {
      const val = e.target.value;
      if (!val || selectedTxIds.size === 0) return;
      const ids = [...selectedTxIds];
      try {
        const updated = await api.bulkUpdateTransactions(budget.id, ids, { cleared: val });
        selectedTxIds.clear();
        lastCheckedTxId = null;
        showToast(`Updated ${updated} transaction${updated === 1 ? '' : 's'} to ${val}`, 'success');
        await onDataMutated();
      } catch (err) {
        showToast(err.message || 'Bulk status update failed', 'error');
        e.target.value = '';
      }
    });

    container.querySelector('#bulk-category-select')?.addEventListener('change', async (e) => {
      const val = e.target.value;
      if (!val || selectedTxIds.size === 0) return;
      const ids = [...selectedTxIds];
      const categoryId = val === '__clear__' ? '' : val;
      try {
        const updated = await api.bulkUpdateTransactions(budget.id, ids, { categoryId });
        selectedTxIds.clear();
        lastCheckedTxId = null;
        showToast(`Updated category on ${updated} transaction${updated === 1 ? '' : 's'}`, 'success');
        await onDataMutated();
      } catch (err) {
        showToast(err.message || 'Bulk category update failed', 'error');
        e.target.value = '';
      }
    });

    container.querySelector('#bulk-payee-btn')?.addEventListener('click', () => {
      if (selectedTxIds.size === 0) return;
      const ids = [...selectedTxIds];
      openModal({
        title: `Set Payee (${ids.length} Selected)`,
        kicker: 'BULK EDIT',
        width: 'sm',
        testId: 'bulk-payee-modal',
        bodyHtml: `
          <form id="bulk-payee-form" class="swiss-form" novalidate>
            <div class="field">
              <label class="field-label" for="bulk-payee-input">PAYEE NAME</label>
              <input id="bulk-payee-input" type="text" class="input" placeholder="Select or type payee name…" data-testid="bulk-payee-input" />
              <div class="field-hint">Transfers are automatically skipped. Leave blank to clear payee.</div>
            </div>
            <div class="inline-error hidden" id="bulk-payee-error"></div>
          </form>
        `,
        footerHtml: `
          <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
          <button type="submit" form="bulk-payee-form" class="btn btn-primary" data-testid="bulk-payee-submit">Apply Payee</button>
        `,
        onMount: (card, close) => {
          card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
          const inp = card.querySelector('#bulk-payee-input');
          attachPayeeAutocomplete(inp, payees);
          inp?.focus();
          card.querySelector('#bulk-payee-form')?.addEventListener('submit', async (ev) => {
            ev.preventDefault();
            const submitBtn = card.querySelector('[data-testid="bulk-payee-submit"]');
            const errEl = card.querySelector('#bulk-payee-error');
            submitBtn.disabled = true;
            try {
              const updated = await api.bulkUpdateTransactions(budget.id, ids, { payeeName: inp.value.trim() });
              selectedTxIds.clear();
              lastCheckedTxId = null;
              close();
              showToast(`Updated payee on ${updated} transaction${updated === 1 ? '' : 's'}`, 'success');
              await onDataMutated();
            } catch (err) {
              errEl.textContent = err.message || 'Bulk payee update failed';
              errEl.classList.remove('hidden');
              submitBtn.disabled = false;
            }
          });
        },
      });
    });

    container.querySelector('#bulk-delete-btn')?.addEventListener('click', async () => {
      if (selectedTxIds.size === 0) return;
      const ids = [...selectedTxIds];
      const ok = await confirmDialog({
        title: `Delete ${ids.length} Transaction${ids.length === 1 ? '' : 's'}`,
        message: `Permanently delete ${ids.length} selected transaction${ids.length === 1 ? '' : 's'} (including any split lines and linked transfer peers)?`,
        confirmLabel: 'Delete Selected',
        danger: true,
      });
      if (!ok) return;
      try {
        const deleted = await api.bulkDeleteTransactions(budget.id, ids);
        selectedTxIds.clear();
        lastCheckedTxId = null;
        showToast(`Deleted ${deleted} transaction${deleted === 1 ? '' : 's'}`, 'info');
        await onDataMutated();
      } catch (err) {
        showToast(err.message || 'Bulk delete failed', 'error');
      }
    });

    // Click anywhere on a transaction row (outside buttons/controls) to toggle inline sub-transaction drawer
    container.querySelectorAll('tr.tx-row-clickable').forEach((row) => {
      row.addEventListener('click', (e) => {
        if (e.target.closest('button, a, input, select, label, .col-select')) return;
        const txId = row.getAttribute('data-tx-id');
        if (!txId) return;
        const tx = loadedTransactions.find((t) => t.id === txId);
        if (!tx) return;

        if (inlineDrawerTxId === txId) {
          inlineDrawerTxId = null;
        } else {
          inlineDrawerTxId = txId;
          if (!tx.transferAccountId) {
            inlineDrafts.set(txId, hydrateInlineSplitLines(tx, accounts, fxRates, budget.currencyCode));
          }
        }
        draw(container, ctx, activeAccount);
      });
    });

    // Bind inline sub-transaction drawer events when a drawer is open
    if (inlineDrawerTxId) {
      const openTx = loadedTransactions.find((t) => t.id === inlineDrawerTxId);
      const drawer = container.querySelector('tr.tx-inline-drawer-row');
      if (openTx && drawer) {
        bindInlineDrawerEvents(drawer, openTx, container, ctx, activeAccount);
      }
    }

    container.querySelectorAll('[data-toggle-cleared]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const txId = btn.getAttribute('data-toggle-cleared');
        btn.disabled = true;
        try {
          const nextState = await api.toggleCleared(budget.id, txId);
          const tx = loadedTransactions.find((t) => t.id === txId);
          if (tx) tx.cleared = nextState;
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to toggle cleared status', 'error');
          btn.disabled = false;
        }
      });
    });

    container.querySelectorAll('[data-edit-tx]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const txId = btn.getAttribute('data-edit-tx');
        const tx = loadedTransactions.find((t) => t.id === txId);
        if (!tx) return;
        openTransactionModal({
          tx,
          budget,
          accounts,
          categoryGroups,
          payees,
          fxRates,
          defaultAccountId: tx.accountId,
          onSaved: async () => {
            await onDataMutated();
          },
        });
      });
    });

    container.querySelectorAll('[data-delete-tx]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const txId = btn.getAttribute('data-delete-tx');
        const tx = loadedTransactions.find((t) => t.id === txId);
        const label = tx?.payeeName ? `"${tx.payeeName}"` : 'this transaction';
        const ok = await confirmDialog({
          title: 'Delete Transaction',
          message: `Remove ${label} from the register? Linked transfers will also be removed.`,
          confirmLabel: 'Delete',
          danger: true,
          testId: 'delete-tx-confirm-modal',
        });
        if (!ok) return;
        try {
          await api.deleteTransaction(budget.id, txId);
          showToast('Transaction deleted', 'info');
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to delete transaction', 'error');
        }
      });
    });
  }

  function bindQuickAddEvents(container, ctx, activeAccount) {
    const qa = quickAdd;
    if (!qa) return;
    const { budget, accounts, fxRates, onDataMutated } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const accById = (id) => (accounts || []).find((a) => a.id === id) || null;
    const accCcy = (a) => (a?.currencyCode || baseCcy).toUpperCase();

    const currentPair = () => {
      const src = accById(qa.accountId);
      const dst = qa.mode === 'transfer' ? accById(qa.transferAccountId) : null;
      return { src, dst, srcCcy: accCcy(src), dstCcy: dst ? accCcy(dst) : accCcy(src) };
    };

    const qaAmountAbsMilli = () => {
      const inf = parseMoneyToMilliunits(qa.inflowStr);
      const outf = parseMoneyToMilliunits(qa.outflowStr);
      if (inf !== null && Math.abs(inf) > 0) return Math.abs(inf);
      if (outf !== null && Math.abs(outf) > 0) return Math.abs(outf);
      return 0;
    };

    const recalcQaFxTarget = () => {
      if (qa.mode !== 'transfer') return;
      const absM = qaAmountAbsMilli();
      const rate = parsePositiveRate(qa.fxRateStr);
      if (absM > 0 && rate !== null) {
        qa.fxTargetStr = milliunitsToDecimalInput(Math.round(absM * rate));
        const inp = container.querySelector('#qa-fx-target-input');
        if (inp) inp.value = qa.fxTargetStr;
      }
    };

    const recalcQaFxRate = () => {
      if (qa.mode !== 'transfer') return;
      const absM = qaAmountAbsMilli();
      const tgtM = parseMoneyToMilliunits(qa.fxTargetStr);
      if (absM > 0 && tgtM !== null && Math.abs(tgtM) > 0) {
        qa.fxRateStr = formatFxRate(Math.abs(tgtM) / absM);
        const inp = container.querySelector('#qa-fx-rate-input');
        if (inp) inp.value = qa.fxRateStr;
      }
    };

    const updateQaSplitSummary = () => {
      if (!qa.splitEnabled) return;
      const { srcCcy } = currentPair();
      const parentAbs = qaAmountAbsMilli();
      let alloc = 0;
      for (const ln of qa.splitLines) {
        const v = parseMoneyToMilliunits(ln.amountStr);
        if (v !== null) alloc += v;
      }
      const rem = parentAbs - alloc;
      const totEl = container.querySelector('[data-testid="qa-split-total"]');
      const allocEl = container.querySelector('[data-testid="qa-split-allocated"]');
      const remEl = container.querySelector('[data-testid="qa-split-remaining"]');
      if (totEl) totEl.textContent = formatMoney(parentAbs, srcCcy);
      if (allocEl) allocEl.textContent = formatMoney(alloc, srcCcy);
      if (remEl) {
        remEl.textContent = formatMoney(rem, srcCcy);
        remEl.classList.remove('text-emerald', 'text-red', 'text-muted');
        if (rem === 0 && alloc > 0) remEl.classList.add('text-emerald');
        else if (rem !== 0) remEl.classList.add('text-red');
        else remEl.classList.add('text-muted');
      }
    };

    const syncPairFX = (forceDefault = false) => {
      const { src, dst, srcCcy, dstCcy } = currentPair();
      if (qa.mode === 'transfer' && src && dst && src.id !== dst.id && srcCcy !== dstCcy) {
        const key = `${srcCcy}->${dstCcy}`;
        if (forceDefault || qa.fxPairKey !== key) {
          qa.fxPairKey = key;
          const defRate = getCrossRate(fxRates, srcCcy, dstCcy, baseCcy);
          qa.fxRateStr = formatFxRate(defRate);
          const absM = qaAmountAbsMilli();
          qa.fxTargetStr = absM > 0 ? milliunitsToDecimalInput(Math.round(absM * defRate)) : '';
        }
      } else {
        qa.fxPairKey = '';
        qa.fxRateStr = '';
        qa.fxTargetStr = '';
      }
    };

    container.querySelector('#qa-date-input')?.addEventListener('change', (e) => {
      qa.date = e.target.value;
    });

    container.querySelector('#qa-account-select')?.addEventListener('change', (e) => {
      qa.accountId = e.target.value;
      if (qa.mode === 'transfer' && qa.transferAccountId === qa.accountId) {
        const alt = (accounts || []).find((a) => a.id !== qa.accountId && !a.hidden);
        qa.transferAccountId = alt?.id || '';
      }
      // Clear stale self-transfer or re-seed FX on any inline quick-add split lines
      const { srcCcy } = currentPair();
      for (const ln of qa.splitLines) {
        if (ln.transferAccountId && ln.transferAccountId === qa.accountId) {
          ln.transferAccountId = '';
          ln.fxRateStr = '';
          ln.fxTargetStr = '';
          ln.fxPairKey = '';
        } else if (ln.transferAccountId) {
          const subDst = accById(ln.transferAccountId);
          const subDstCcy = accCcy(subDst);
          const pk = `${srcCcy}->${subDstCcy}`;
          if (subDstCcy !== srcCcy && ln.fxPairKey !== pk) {
            const defRate = getCrossRate(fxRates, srcCcy, subDstCcy, baseCcy);
            ln.fxPairKey = pk;
            ln.fxRateStr = formatFxRate(defRate);
            const m = parseMoneyToMilliunits(ln.amountStr);
            ln.fxTargetStr = m && Math.abs(m) > 0 ? milliunitsToDecimalInput(Math.round(Math.abs(m) * defRate)) : '';
          } else if (subDstCcy === srcCcy) {
            ln.fxPairKey = pk;
            ln.fxRateStr = '';
            ln.fxTargetStr = '';
          }
        }
      }
      syncPairFX(false);
      draw(container, ctx, activeAccount);
    });

    container.querySelector('#qa-transfer-account-select')?.addEventListener('change', (e) => {
      qa.transferAccountId = e.target.value;
      syncPairFX(false);
      draw(container, ctx, activeAccount);
    });

    const qaPayeeInput = container.querySelector('#qa-payee-input');
    attachPayeeAutocomplete(qaPayeeInput, ctx.payees);
    qaPayeeInput?.addEventListener('input', (e) => {
      qa.payeeName = e.target.value;
    });

    container.querySelector('#qa-category-select')?.addEventListener('change', (e) => {
      qa.categoryId = e.target.value;
    });

    container.querySelector('#qa-memo-input')?.addEventListener('input', (e) => {
      qa.memo = e.target.value;
    });

    container.querySelector('#qa-outflow-input')?.addEventListener('input', (e) => {
      qa.outflowStr = e.target.value;
      if (qa.outflowStr.trim()) {
        qa.inflowStr = '';
        const infInp = container.querySelector('#qa-inflow-input');
        if (infInp) infInp.value = '';
      }
      recalcQaFxTarget();
      updateQaSplitSummary();
    });

    container.querySelector('#qa-inflow-input')?.addEventListener('input', (e) => {
      qa.inflowStr = e.target.value;
      if (qa.inflowStr.trim()) {
        qa.outflowStr = '';
        const outInp = container.querySelector('#qa-outflow-input');
        if (outInp) outInp.value = '';
      }
      recalcQaFxTarget();
      updateQaSplitSummary();
    });

    container.querySelector('#qa-cleared-btn')?.addEventListener('click', () => {
      qa.cleared = qa.cleared === 'Uncleared' ? 'Cleared' : (qa.cleared === 'Cleared' ? 'Reconciled' : 'Uncleared');
      draw(container, ctx, activeAccount);
    });

    container.querySelector('#qa-fx-rate-input')?.addEventListener('input', (e) => {
      qa.fxRateStr = e.target.value;
      recalcQaFxTarget();
    });

    container.querySelector('#qa-fx-target-input')?.addEventListener('input', (e) => {
      qa.fxTargetStr = e.target.value;
      recalcQaFxRate();
    });

    container.querySelector('#qa-fx-reset-btn')?.addEventListener('click', () => {
      syncPairFX(true);
      draw(container, ctx, activeAccount);
    });

    container.querySelector('#qa-split-toggle')?.addEventListener('click', () => {
      qa.splitEnabled = !qa.splitEnabled;
      if (qa.splitEnabled && qa.splitLines.length < 2) {
        qa.splitLines = [createBlankSplitLine(qa.categoryId || '', '', ''), createBlankSplitLine('', '', '')];
      }
      draw(container, ctx, activeAccount);
    });

    // Quick-Add Split Lines handlers
    const recalcQaSplitTarget = (idx) => {
      const ln = qa.splitLines[idx];
      if (!ln || !ln.transferAccountId) return;
      const srcM = parseMoneyToMilliunits(ln.amountStr);
      const rate = parsePositiveRate(ln.fxRateStr);
      if (srcM !== null && Math.abs(srcM) > 0 && rate !== null) {
        ln.fxTargetStr = milliunitsToDecimalInput(Math.round(Math.abs(srcM) * rate));
        const inp = container.querySelector(`[data-qa-split-fx-target="${idx}"]`);
        if (inp) inp.value = ln.fxTargetStr;
      }
    };
    const recalcQaSplitRate = (idx) => {
      const ln = qa.splitLines[idx];
      if (!ln || !ln.transferAccountId) return;
      const srcM = parseMoneyToMilliunits(ln.amountStr);
      const tgtM = parseMoneyToMilliunits(ln.fxTargetStr);
      if (srcM !== null && Math.abs(srcM) > 0 && tgtM !== null && Math.abs(tgtM) > 0) {
        ln.fxRateStr = formatFxRate(Math.abs(tgtM) / Math.abs(srcM));
        const inp = container.querySelector(`[data-qa-split-fx-rate="${idx}"]`);
        if (inp) inp.value = ln.fxRateStr;
      }
    };

    container.querySelectorAll('[data-qa-split-kind]').forEach((sel) => {
      sel.addEventListener('change', (e) => {
        const i = Number(sel.getAttribute('data-qa-split-kind'));
        const ln = qa.splitLines[i];
        if (!ln) return;
        const val = e.target.value;
        const { srcCcy } = currentPair();
        if (val.startsWith('transfer:')) {
          ln.transferAccountId = val.slice('transfer:'.length);
          ln.payeeName = '';
          const dst = accById(ln.transferAccountId);
          const dstCcy = accCcy(dst);
          ln.fxPairKey = `${srcCcy}->${dstCcy}`;
          if (dstCcy !== srcCcy) {
            const defRate = getCrossRate(fxRates, srcCcy, dstCcy, baseCcy);
            ln.fxRateStr = formatFxRate(defRate);
            const m = parseMoneyToMilliunits(ln.amountStr);
            ln.fxTargetStr = m && Math.abs(m) > 0 ? milliunitsToDecimalInput(Math.round(Math.abs(m) * defRate)) : '';
          } else {
            ln.fxRateStr = '';
            ln.fxTargetStr = '';
          }
        } else {
          ln.transferAccountId = '';
          ln.fxRateStr = '';
          ln.fxTargetStr = '';
          ln.fxPairKey = '';
        }
        draw(container, ctx, activeAccount);
      });
    });

    container.querySelectorAll('[data-qa-split-cat]').forEach((sel) => {
      sel.addEventListener('change', (e) => {
        const i = Number(sel.getAttribute('data-qa-split-cat'));
        if (qa.splitLines[i]) qa.splitLines[i].categoryId = e.target.value;
      });
    });
    container.querySelectorAll('[data-qa-split-payee]').forEach((inp) => {
      attachPayeeAutocomplete(inp, ctx.payees);
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-qa-split-payee'));
        if (qa.splitLines[i]) qa.splitLines[i].payeeName = e.target.value;
      });
    });
    container.querySelectorAll('[data-qa-split-memo]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-qa-split-memo'));
        if (qa.splitLines[i]) qa.splitLines[i].memo = e.target.value;
      });
    });
    container.querySelectorAll('[data-qa-split-amt]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-qa-split-amt'));
        if (qa.splitLines[i]) {
          qa.splitLines[i].amountStr = e.target.value;
          recalcQaSplitTarget(i);
        }
        updateQaSplitSummary();
      });
    });
    container.querySelectorAll('[data-qa-split-fx-rate]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-qa-split-fx-rate'));
        if (qa.splitLines[i]) {
          qa.splitLines[i].fxRateStr = e.target.value;
          recalcQaSplitTarget(i);
        }
      });
    });
    container.querySelectorAll('[data-qa-split-fx-target]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-qa-split-fx-target'));
        if (qa.splitLines[i]) {
          qa.splitLines[i].fxTargetStr = e.target.value;
          recalcQaSplitRate(i);
        }
      });
    });
    container.querySelectorAll('[data-qa-split-remove]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const i = Number(btn.getAttribute('data-qa-split-remove'));
        if (qa.splitLines.length <= 2) return;
        qa.splitLines.splice(i, 1);
        draw(container, ctx, activeAccount);
      });
    });
    container.querySelector('#qa-split-add-line')?.addEventListener('click', () => {
      qa.splitLines.push(createBlankSplitLine('', '', ''));
      draw(container, ctx, activeAccount);
    });
    container.querySelector('#qa-split-autosum')?.addEventListener('click', () => {
      let sum = 0;
      for (const ln of qa.splitLines) {
        const v = parseMoneyToMilliunits(ln.amountStr);
        if (v !== null) sum += v;
      }
      if (sum !== 0) {
        qa.outflowStr = milliunitsToDecimalInput(Math.abs(sum));
        qa.inflowStr = '';
        const outInp = container.querySelector('#qa-outflow-input');
        const infInp = container.querySelector('#qa-inflow-input');
        if (outInp) outInp.value = qa.outflowStr;
        if (infInp) infInp.value = '';
        updateQaSplitSummary();
      }
    });

    const cancelQuickAdd = () => {
      quickAdd = null;
      draw(container, ctx, activeAccount);
    };

    const submitQuickAdd = async ({ keepOpen = false } = {}) => {
      const errEl = container.querySelector('#qa-error');
      const saveBtn = container.querySelector('#qa-save-btn');
      const showErr = (msg) => {
        if (errEl) {
          errEl.textContent = msg;
          errEl.classList.remove('hidden');
        }
      };
      errEl?.classList.add('hidden');

      const { src, dst, srcCcy, dstCcy } = currentPair();
      if (!qa.accountId || !src) {
        showErr('Select an account.');
        return;
      }

      const isTransfer = qa.mode === 'transfer';
      const hasInflow = qa.inflowStr.trim() !== '';
      const hasOutflow = qa.outflowStr.trim() !== '';
      const rawInflow = hasInflow ? parseMoneyToMilliunits(qa.inflowStr) : null;
      const rawOutflow = hasOutflow ? parseMoneyToMilliunits(qa.outflowStr) : null;

      let isInflow = hasInflow && !hasOutflow;
      let absMilli = isInflow ? (rawInflow !== null ? Math.abs(rawInflow) : null) : (rawOutflow !== null ? Math.abs(rawOutflow) : null);

      let subTransactions = [];
      let categoryId = qa.categoryId || '';

      if (qa.splitEnabled && !isTransfer) {
        if (qa.splitLines.length < 2) {
          showErr('Split requires at least 2 lines.');
          return;
        }
        const signMult = isInflow ? 1 : -1;
        let lineSum = 0;
        for (let i = 0; i < qa.splitLines.length; i++) {
          const ln = qa.splitLines[i];
          const lbl = `Line ${String(i + 1).padStart(2, '0')}`;
          const m = parseMoneyToMilliunits(ln.amountStr);
          if (m === null || m === 0) {
            showErr(`${lbl}: enter non-zero amount.`);
            return;
          }
          const signedLine = m * signMult;
          if (ln.transferAccountId) {
            if (ln.transferAccountId === qa.accountId) {
              showErr(`${lbl}: target account must differ from source.`);
              return;
            }
            const subDst = accById(ln.transferAccountId);
            const subDstCcy = accCcy(subDst);
            const sameBudget = src && subDst && Boolean(src.onBudget) === Boolean(subDst.onBudget);
            let subRate = 1;
            let subTgt = -signedLine;
            if (subDstCcy !== srcCcy) {
              const pr = parsePositiveRate(ln.fxRateStr);
              const pt = parseMoneyToMilliunits(ln.fxTargetStr);
              if (pr === null || pt === null || Math.abs(pt) === 0) {
                showErr(`${lbl}: enter valid FX rate & ${subDstCcy} target.`);
                return;
              }
              subRate = pr;
              subTgt = signedLine < 0 ? Math.abs(pt) : -Math.abs(pt);
            }
            lineSum += m;
            subTransactions.push({
              id: '',
              categoryId: sameBudget ? '' : (ln.categoryId || ''),
              amount: signedLine,
              memo: (ln.memo || '').trim(),
              payeeName: '',
              transferAccountId: ln.transferAccountId,
              exchangeRate: subRate,
              transferAmount: subTgt,
            });
          } else {
            if (!ln.categoryId) {
              showErr(`${lbl}: select a category.`);
              return;
            }
            lineSum += m;
            subTransactions.push({
              id: '',
              categoryId: ln.categoryId,
              amount: signedLine,
              memo: (ln.memo || '').trim(),
              payeeName: (ln.payeeName || '').trim(),
              transferAccountId: '',
              exchangeRate: 1,
              transferAmount: 0,
            });
          }
        }
        if (!hasInflow && !hasOutflow && lineSum !== 0) {
          absMilli = Math.abs(lineSum);
          isInflow = false;
        }
        if (!absMilli || absMilli === 0) {
          showErr('Enter Outflow/Inflow amount.');
          return;
        }
        const expectedSigned = isInflow ? absMilli : -absMilli;
        const actualSigned = subTransactions.reduce((acc, s) => acc + s.amount, 0);
        if (actualSigned !== expectedSigned) {
          showErr(`Split sum (${formatMoney(actualSigned, srcCcy)}) must equal total (${formatMoney(expectedSigned, srcCcy)}).`);
          return;
        }
        categoryId = 'Category/__Split__';
      } else if (!absMilli || absMilli === 0) {
        showErr('Enter an Outflow or Inflow amount.');
        return;
      }

      const signedAmount = isInflow ? absMilli : -absMilli;
      let exchangeRate = 1;
      let transferAmount = 0;

      if (isTransfer) {
        if (!qa.transferAccountId || qa.transferAccountId === qa.accountId) {
          showErr('Select a different counterparty account.');
          return;
        }
        const sameBudget = src && dst && Boolean(src.onBudget) === Boolean(dst.onBudget);
        if (sameBudget) categoryId = '';
        if (dstCcy !== srcCcy) {
          const pr = parsePositiveRate(qa.fxRateStr);
          const pt = parseMoneyToMilliunits(qa.fxTargetStr);
          if (pr === null || pt === null || Math.abs(pt) === 0) {
            showErr(`Enter valid positive FX rate & resolved ${dstCcy} amount.`);
            return;
          }
          exchangeRate = pr;
          transferAmount = signedAmount < 0 ? Math.abs(pt) : -Math.abs(pt);
        }
      }

      if (saveBtn) {
        saveBtn.disabled = true;
        saveBtn.textContent = '…';
      }
      try {
        await api.saveTransaction({
          id: '',
          budgetId: budget.id,
          accountId: qa.accountId,
          date: qa.date || todayISO(),
          amount: signedAmount,
          payeeName: isTransfer ? '' : qa.payeeName.trim(),
          categoryId,
          memo: qa.memo.trim(),
          cleared: qa.cleared || 'Uncleared',
          flag: '',
          transferAccountId: isTransfer ? qa.transferAccountId : '',
          exchangeRate,
          transferAmount,
          subTransactions: qa.splitEnabled ? subTransactions : [],
        });
        showToast(isTransfer ? 'Transfer recorded' : 'Transaction recorded', 'success');
        if (keepOpen) {
          quickAdd = createQuickAddState(qa.mode, ctx, activeAccount);
          quickAdd.date = qa.date;
          quickAdd.accountId = qa.accountId;
        } else {
          quickAdd = null;
        }
        await onDataMutated();
      } catch (err) {
        showErr(err.message || 'Failed to save transaction');
        if (saveBtn) {
          saveBtn.disabled = false;
          saveBtn.textContent = 'Save';
        }
      }
    };

    container.querySelector('#qa-cancel-btn')?.addEventListener('click', cancelQuickAdd);
    container.querySelector('#qa-save-btn')?.addEventListener('click', () => submitQuickAdd({ keepOpen: false }));
    container.querySelector('#qa-save-another-btn')?.addEventListener('click', () => submitQuickAdd({ keepOpen: true }));

    // Enter to save, Escape to cancel on quick-add row inputs
    const qaRows = container.querySelectorAll('tr.tx-quick-add-row, tr.tx-quick-add-bar');
    qaRows.forEach((tr) => {
      tr.addEventListener('keydown', (e) => {
        if (e.key === 'Escape') {
          e.preventDefault();
          cancelQuickAdd();
        } else if (e.key === 'Enter' && e.target.tagName === 'INPUT') {
          e.preventDefault();
          submitQuickAdd({ keepOpen: false });
        }
      });
    });
  }

  function bindInlineDrawerEvents(drawer, tx, container, ctx, activeAccount) {
    const { budget, accounts, categoryGroups, payees, fxRates, onDataMutated } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const srcAcc = (accounts || []).find((a) => a.id === tx.accountId) || null;
    const rowCcy = (tx.accountCurrency || srcAcc?.currencyCode || baseCcy).toUpperCase();
    const lines = inlineDrafts.get(tx.id) || [];

    drawer.querySelector('[data-inline-cancel]')?.addEventListener('click', () => {
      inlineDrawerTxId = null;
      inlineDrafts.delete(tx.id);
      draw(container, ctx, activeAccount);
    });

    drawer.querySelector('[data-inline-open-modal]')?.addEventListener('click', () => {
      inlineDrawerTxId = null;
      openTransactionModal({
        tx,
        budget,
        accounts,
        categoryGroups,
        payees,
        fxRates,
        defaultAccountId: tx.accountId,
        onSaved: async () => {
          await onDataMutated();
        },
      });
    });

    // Subtle Frozen FX Override bar (shown only on foreign-currency transactions)
    const fxOverrideInput = drawer.querySelector('[data-fx-override-input]');
    const fxOverrideEquiv = drawer.querySelector('[data-fx-override-equiv]');
    const fxOverrideErr = drawer.querySelector('[data-fx-override-err]');
    const fxOverrideSaveBtn = drawer.querySelector('[data-fx-override-save]');

    if (fxOverrideInput && fxOverrideSaveBtn) {
      const baseDP = (typeof tx.baseDecimalPlaces === 'number' && tx.baseDecimalPlaces >= 0)
        ? tx.baseDecimalPlaces
        : (baseCcy === 'JPY' ? 0 : 2);
      const baseScale = Math.pow(10, baseDP);

      const updateFxPreview = () => {
        const rate = parsePositiveRate(fxOverrideInput.value);
        if (rate === null) {
          fxOverrideInput.classList.add('input-invalid');
          if (fxOverrideEquiv) {
            fxOverrideEquiv.textContent = '(invalid rate > 0)';
            fxOverrideEquiv.classList.add('text-red');
          }
          return;
        }
        fxOverrideInput.classList.remove('input-invalid');
        fxOverrideErr?.classList.add('hidden');
        const baseMinor = Math.round(((tx.amount || 0) / 1000) * rate * baseScale);
        const baseMilli = snapZeroCents(Math.round((baseMinor / baseScale) * 1000));
        if (fxOverrideEquiv) {
          fxOverrideEquiv.classList.remove('text-red');
          fxOverrideEquiv.textContent = `(= ${formatMoney(baseMilli, baseCcy, { showPlus: baseMilli > 0 })})`;
        }
      };

      const saveFxOverride = async () => {
        const rate = parsePositiveRate(fxOverrideInput.value);
        if (rate === null) {
          fxOverrideInput.classList.add('input-invalid');
          if (fxOverrideErr) {
            fxOverrideErr.textContent = 'Enter a valid positive FX rate (> 0).';
            fxOverrideErr.classList.remove('hidden');
          }
          fxOverrideInput.focus();
          return;
        }
        fxOverrideErr?.classList.add('hidden');
        fxOverrideSaveBtn.disabled = true;
        fxOverrideSaveBtn.textContent = 'Saving…';
        try {
          await api.updateTransactionFXRate(tx.id, rate);
          showToast(`Frozen FX updated: 1 ${rowCcy} = ${formatFxRate(rate)} ${baseCcy}`, 'success');
          await onDataMutated();
        } catch (err) {
          if (fxOverrideErr) {
            fxOverrideErr.textContent = err.message || 'Failed to update frozen FX rate';
            fxOverrideErr.classList.remove('hidden');
          }
          fxOverrideSaveBtn.disabled = false;
          fxOverrideSaveBtn.textContent = 'Update FX';
        }
      };

      fxOverrideInput.addEventListener('input', updateFxPreview);
      fxOverrideInput.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          e.stopPropagation();
          saveFxOverride();
        }
      });
      fxOverrideSaveBtn.addEventListener('click', saveFxOverride);
    }

    const updateInlineMetrics = () => {
      const parentAbs = Math.abs(tx.amount || 0);
      let allocated = 0;
      for (const ln of lines) {
        const v = parseMoneyToMilliunits(ln.amountStr);
        if (v !== null) allocated += v;
      }
      const remaining = parentAbs - allocated;
      const allocEl = drawer.querySelector('[data-testid="inline-split-allocated"]');
      const remEl = drawer.querySelector('[data-testid="inline-split-remaining"]');
      const fillBtn = drawer.querySelector('[data-inline-fill-rem]');
      if (allocEl) allocEl.textContent = formatMoney(allocated, rowCcy);
      if (remEl) {
        remEl.textContent = formatMoney(remaining, rowCcy);
        remEl.classList.remove('text-emerald', 'text-red', 'text-muted');
        if (remaining === 0 && allocated > 0) remEl.classList.add('text-emerald');
        else if (remaining !== 0) remEl.classList.add('text-red');
        else remEl.classList.add('text-muted');
      }
      if (fillBtn) {
        fillBtn.classList.toggle('hidden', remaining === 0);
        if (remaining !== 0) {
          fillBtn.textContent = `Fill Remainder (${formatMoney(remaining, rowCcy, { showCode: false })})`;
        }
      }
    };

    const recalcInlineTarget = (idx) => {
      const ln = lines[idx];
      if (!ln || !ln.transferAccountId) return;
      const srcMilli = parseMoneyToMilliunits(ln.amountStr);
      const rate = parsePositiveRate(ln.fxRateStr);
      if (srcMilli !== null && Math.abs(srcMilli) > 0 && rate !== null) {
        ln.fxTargetStr = milliunitsToDecimalInput(Math.round(Math.abs(srcMilli) * rate));
        const tgtInp = drawer.querySelector(`[data-inline-fx-target="${idx}"]`);
        if (tgtInp) tgtInp.value = ln.fxTargetStr;
      }
    };

    const recalcInlineRate = (idx) => {
      const ln = lines[idx];
      if (!ln || !ln.transferAccountId) return;
      const srcMilli = parseMoneyToMilliunits(ln.amountStr);
      const tgtMilli = parseMoneyToMilliunits(ln.fxTargetStr);
      if (srcMilli !== null && Math.abs(srcMilli) > 0 && tgtMilli !== null && Math.abs(tgtMilli) > 0) {
        ln.fxRateStr = formatFxRate(Math.abs(tgtMilli) / Math.abs(srcMilli));
        const rateInp = drawer.querySelector(`[data-inline-fx-rate="${idx}"]`);
        if (rateInp) rateInp.value = ln.fxRateStr;
      }
    };

    drawer.querySelectorAll('[data-inline-kind]').forEach((sel) => {
      sel.addEventListener('change', (e) => {
        const i = Number(sel.getAttribute('data-inline-kind'));
        const ln = lines[i];
        if (!ln) return;
        const val = e.target.value;
        if (val.startsWith('transfer:')) {
          ln.transferAccountId = val.slice('transfer:'.length);
          ln.payeeName = '';
          const dst = (accounts || []).find((a) => a.id === ln.transferAccountId);
          const dstCcy = (dst?.currencyCode || rowCcy).toUpperCase();
          ln.fxPairKey = `${rowCcy}->${dstCcy}`;
          if (dstCcy !== rowCcy) {
            const defRate = getCrossRate(fxRates, rowCcy, dstCcy, baseCcy);
            ln.fxRateStr = formatFxRate(defRate);
            const amtMilli = parseMoneyToMilliunits(ln.amountStr);
            ln.fxTargetStr = amtMilli && Math.abs(amtMilli) > 0
              ? milliunitsToDecimalInput(Math.round(Math.abs(amtMilli) * defRate))
              : '';
          } else {
            ln.fxRateStr = '';
            ln.fxTargetStr = '';
          }
        } else {
          ln.transferAccountId = '';
          ln.fxRateStr = '';
          ln.fxTargetStr = '';
          ln.fxPairKey = '';
        }
        draw(container, ctx, activeAccount);
      });
    });

    drawer.querySelectorAll('[data-inline-cat]').forEach((sel) => {
      sel.addEventListener('change', (e) => {
        const i = Number(sel.getAttribute('data-inline-cat'));
        if (lines[i]) lines[i].categoryId = e.target.value;
      });
    });

    drawer.querySelectorAll('[data-inline-payee]').forEach((inp) => {
      attachPayeeAutocomplete(inp, ctx.payees);
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-inline-payee'));
        if (lines[i]) lines[i].payeeName = e.target.value;
      });
    });

    drawer.querySelectorAll('[data-inline-memo]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-inline-memo'));
        if (lines[i]) lines[i].memo = e.target.value;
      });
    });

    drawer.querySelectorAll('[data-inline-amt]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-inline-amt'));
        if (lines[i]) {
          lines[i].amountStr = e.target.value;
          recalcInlineTarget(i);
        }
        updateInlineMetrics();
      });
    });

    drawer.querySelectorAll('[data-inline-fx-rate]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-inline-fx-rate'));
        if (lines[i]) {
          lines[i].fxRateStr = e.target.value;
          recalcInlineTarget(i);
        }
      });
    });

    drawer.querySelectorAll('[data-inline-fx-target]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const i = Number(inp.getAttribute('data-inline-fx-target'));
        if (lines[i]) {
          lines[i].fxTargetStr = e.target.value;
          recalcInlineRate(i);
        }
      });
    });

    drawer.querySelectorAll('[data-inline-remove]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const i = Number(btn.getAttribute('data-inline-remove'));
        if (lines.length <= 2) return;
        lines.splice(i, 1);
        draw(container, ctx, activeAccount);
      });
    });

    drawer.querySelector('[data-inline-add-line]')?.addEventListener('click', () => {
      lines.push(createBlankSplitLine('', '', ''));
      draw(container, ctx, activeAccount);
    });

    drawer.querySelector('[data-inline-fill-rem]')?.addEventListener('click', () => {
      const parentAbs = Math.abs(tx.amount || 0);
      let allocated = 0;
      for (const ln of lines) {
        const v = parseMoneyToMilliunits(ln.amountStr);
        if (v !== null) allocated += v;
      }
      const rem = parentAbs - allocated;
      if (rem === 0) return;
      const blankIdx = lines.findIndex((ln) => !ln.amountStr || parseMoneyToMilliunits(ln.amountStr) === 0);
      if (blankIdx >= 0) {
        lines[blankIdx].amountStr = milliunitsToDecimalInput(rem);
        recalcInlineTarget(blankIdx);
      } else {
        lines.push(createBlankSplitLine('', milliunitsToDecimalInput(rem), ''));
      }
      draw(container, ctx, activeAccount);
    });

    drawer.querySelector('[data-inline-save]')?.addEventListener('click', async (e) => {
      const saveBtn = e.currentTarget;
      const errEl = drawer.querySelector('#inline-split-error');
      errEl?.classList.add('hidden');

      if (lines.length < 2) {
        if (errEl) {
          errEl.textContent = 'A split transaction must have at least 2 sub-transactions.';
          errEl.classList.remove('hidden');
        }
        return;
      }

      const signMult = tx.amount < 0 ? -1 : 1;
      const subTransactions = [];
      for (let i = 0; i < lines.length; i++) {
        const ln = lines[i];
        const lnLabel = `Line ${String(i + 1).padStart(2, '0')}`;
        const lnAmt = parseMoneyToMilliunits(ln.amountStr);
        if (lnAmt === null || lnAmt === 0) {
          if (errEl) {
            errEl.textContent = `${lnLabel}: enter a valid non-zero amount.`;
            errEl.classList.remove('hidden');
          }
          return;
        }
        const signedLineAmt = lnAmt * signMult;
        if (ln.transferAccountId) {
          if (ln.transferAccountId === tx.accountId) {
            if (errEl) {
              errEl.textContent = `${lnLabel}: transfer target must differ from source account.`;
              errEl.classList.remove('hidden');
            }
            return;
          }
          const dstAcc = (accounts || []).find((a) => a.id === ln.transferAccountId);
          const dstCcy = (dstAcc?.currencyCode || rowCcy).toUpperCase();
          const sameBudget = srcAcc && dstAcc && Boolean(srcAcc.onBudget) === Boolean(dstAcc.onBudget);
          let subRate = 1;
          let subTargetAmt = -signedLineAmt;
          if (dstCcy !== rowCcy) {
            const pr = parsePositiveRate(ln.fxRateStr);
            const pt = parseMoneyToMilliunits(ln.fxTargetStr);
            if (pr === null || pt === null || Math.abs(pt) === 0) {
              if (errEl) {
                errEl.textContent = `${lnLabel}: enter valid positive FX rate & target ${dstCcy} amount.`;
                errEl.classList.remove('hidden');
              }
              return;
            }
            subRate = pr;
            subTargetAmt = signedLineAmt < 0 ? Math.abs(pt) : -Math.abs(pt);
          }
          subTransactions.push({
            id: ln.id || '',
            categoryId: sameBudget ? '' : (ln.categoryId || ''),
            amount: signedLineAmt,
            memo: (ln.memo || '').trim(),
            payeeName: '',
            transferAccountId: ln.transferAccountId,
            exchangeRate: subRate,
            transferAmount: subTargetAmt,
          });
        } else {
          if (!ln.categoryId) {
            if (errEl) {
              errEl.textContent = `${lnLabel}: select a category.`;
              errEl.classList.remove('hidden');
            }
            return;
          }
          subTransactions.push({
            id: ln.id || '',
            categoryId: ln.categoryId,
            amount: signedLineAmt,
            memo: (ln.memo || '').trim(),
            payeeName: (ln.payeeName || '').trim(),
            transferAccountId: '',
            exchangeRate: 1,
            transferAmount: 0,
          });
        }
      }

      const actualSum = subTransactions.reduce((acc, s) => acc + s.amount, 0);
      if (actualSum !== tx.amount) {
        if (errEl) {
          errEl.textContent = `Sub-transactions sum (${formatMoney(actualSum, rowCcy)}) must equal transaction total (${formatMoney(tx.amount, rowCcy)}).`;
          errEl.classList.remove('hidden');
        }
        return;
      }

      saveBtn.disabled = true;
      saveBtn.textContent = 'Saving…';
      try {
        await api.saveTransaction({
          id: tx.id,
          budgetId: budget.id,
          accountId: tx.accountId,
          date: tx.date,
          amount: tx.amount,
          payeeName: tx.payeeName || '',
          categoryId: 'Category/__Split__',
          memo: tx.memo || '',
          cleared: tx.cleared || 'Uncleared',
          flag: tx.flag || '',
          transferAccountId: '',
          exchangeRate: 1,
          transferAmount: 0,
          subTransactions,
        });
        inlineDrawerTxId = null;
        inlineDrafts.delete(tx.id);
        expandedSplits.add(tx.id);
        showToast(`Saved ${subTransactions.length}-line split breakdown`, 'success');
        await onDataMutated();
      } catch (err) {
        if (errEl) {
          errEl.textContent = err.message || 'Failed to save split breakdown';
          errEl.classList.remove('hidden');
        }
        saveBtn.disabled = false;
        saveBtn.textContent = 'Save Split';
      }
    });
  }

  return { render };
}

function buildCategoryFilterOptions(groups, selectedId) {
  let html = `<option value="">All Categories</option>`;
  html += `<option value="${CAT_IMMEDIATE_INCOME}" ${selectedId === CAT_IMMEDIATE_INCOME ? 'selected' : ''}>Income: Available This Month</option>`;
  html += `<option value="${CAT_DEFERRED_INCOME}" ${selectedId === CAT_DEFERRED_INCOME ? 'selected' : ''}>Income: Available Next Month</option>`;

  for (const g of groups) {
    if (!g.categories || g.categories.length === 0) continue;
    const opts = g.categories
      .map((c) => `<option value="${escapeAttr(c.id)}" ${selectedId === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`)
      .join('');
    html += `<optgroup label="${escapeAttr(g.name)}">${opts}</optgroup>`;
  }
  return html;
}

function openTransactionModal({ tx, budget, accounts, categoryGroups, payees, fxRates, defaultAccountId, onSaved }) {
  const isEdit = Boolean(tx);
  const baseCcy = (budget.currencyCode || 'USD').toUpperCase();

  let initialType = 'outflow';
  let initialTransferDir = 'outflow';
  if (tx) {
    if (tx.transferAccountId) {
      initialType = 'transfer';
      initialTransferDir = tx.amount > 0 ? 'inflow' : 'outflow';
    } else if (tx.amount > 0) {
      initialType = 'inflow';
    } else {
      initialType = 'outflow';
    }
  }

  const absMilli = tx ? Math.abs(tx.amount) : 0;
  const amountInit = tx ? milliunitsToDecimalInput(absMilli) : '';

  const isSplitTx = Boolean(tx && Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0);
  const srcAccId = tx?.accountId || defaultAccountId || accounts?.[0]?.id || '';
  const defaultTransferTarget = tx?.transferAccountId || (accounts || []).find((a) => a.id !== srcAccId)?.id || '';

  const accById = (id) => (accounts || []).find((a) => a.id === id) || null;
  const accCcy = (acc) => (acc?.currencyCode || baseCcy).toUpperCase();
  const initialSrcCcy = accCcy(accById(srcAccId));

  const accOptions = (accounts || [])
    .map((a) => `<option value="${escapeAttr(a.id)}" ${srcAccId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml(accCcy(a))})</option>`)
    .join('');

  const transferOptions = (accounts || [])
    .map((a) => `<option value="${escapeAttr(a.id)}" ${defaultTransferTarget === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml(accCcy(a))})</option>`)
    .join('');

  function buildCategorySelectOptions(selectedId = '') {
    let html = `<option value="">— Select Category —</option>`;
    html += `<optgroup label="Income">
      <option value="${CAT_IMMEDIATE_INCOME}" ${selectedId === CAT_IMMEDIATE_INCOME ? 'selected' : ''}>Income: Available This Month</option>
      <option value="${CAT_DEFERRED_INCOME}" ${selectedId === CAT_DEFERRED_INCOME ? 'selected' : ''}>Income: Available Next Month</option>
    </optgroup>`;
    for (const g of categoryGroups || []) {
      const cats = (g.categories || []).filter((c) => !c.hidden || c.id === selectedId);
      if (cats.length === 0) continue;
      html += `<optgroup label="${escapeAttr(g.name)}">`;
      for (const c of cats) {
        html += `<option value="${escapeAttr(c.id)}" ${selectedId === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`;
      }
      html += `</optgroup>`;
    }
    return html;
  }

  const catOptions = buildCategorySelectOptions(tx?.categoryId || '');

  const payeeOptions = (payees || [])
    .filter((p) => !p.targetAccountId && p.name)
    .slice(0, 300)
    .map((p) => `<option value="${escapeAttr(p.name)}"></option>`)
    .join('');

  openModal({
    title: isEdit ? 'Edit Transaction' : 'New Transaction',
    kicker: '',
    width: 'lg',
    testId: 'transaction-modal',
    bodyHtml: `
      <form id="tx-form" class="swiss-form" novalidate>
        <!-- Type Segmented Control -->
        <div class="field">
          <span class="field-label">TRANSACTION TYPE</span>
          <div class="segmented-control" data-testid="tx-type-control">
            <button type="button" class="seg-btn ${initialType === 'outflow' ? 'active' : ''}" data-tx-type="outflow" data-testid="tx-type-outflow">Outflow</button>
            <button type="button" class="seg-btn ${initialType === 'inflow' ? 'active' : ''}" data-tx-type="inflow" data-testid="tx-type-inflow">Inflow</button>
            <button type="button" class="seg-btn ${initialType === 'transfer' ? 'active' : ''}" data-tx-type="transfer" data-testid="tx-type-transfer" ${(accounts || []).length < 2 ? 'disabled' : ''}>Transfer</button>
          </div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="tx-date">DATE</label>
            <input id="tx-date" type="date" class="input mono-text" value="${escapeAttr(tx?.date || todayISO())}" required data-testid="tx-date-input" />
          </div>
          <div class="field">
            <label class="field-label" for="tx-account">ACCOUNT</label>
            <select id="tx-account" class="select" required data-testid="tx-account-input">
              ${accOptions}
            </select>
          </div>
        </div>

        <div class="field" id="tx-payee-field">
          <label class="field-label" for="tx-payee">PAYEE</label>
          <input id="tx-payee" type="text" class="input" placeholder="e.g. Migros, SBB, Employer…" value="${escapeAttr(tx?.payeeName || '')}" data-testid="tx-payee-input" />
        </div>

        <div class="field-row ${initialType === 'transfer' ? '' : 'hidden'}" id="tx-transfer-field">
          <div class="field">
            <label class="field-label" for="tx-transfer-account">COUNTERPARTY ACCOUNT</label>
            <select id="tx-transfer-account" class="select" data-testid="tx-transfer-account-select">
              ${transferOptions}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="tx-transfer-dir">TRANSFER DIRECTION</label>
            <select id="tx-transfer-dir" class="select" data-testid="tx-transfer-dir-select">
              <option value="outflow" ${initialTransferDir === 'outflow' ? 'selected' : ''}>Outflow (→ To Counterparty)</option>
              <option value="inflow" ${initialTransferDir === 'inflow' ? 'selected' : ''}>Inflow (← From Counterparty)</option>
            </select>
          </div>
        </div>

        <!-- Point-in-Time Cross-Currency FX Panel (shown only when transfer src & dst currencies differ) -->
        <div class="fx-transfer-panel hidden" id="tx-fx-panel" data-testid="tx-fx-panel">
          <div class="fx-transfer-header">
            <span class="micro-label" id="tx-fx-title">EXCHANGE RATE</span>
            <button type="button" class="link-btn" id="tx-fx-reset-btn" data-testid="tx-fx-reset-btn">Use Default Rate</button>
          </div>
          <div class="field-row">
            <div class="field">
              <label class="field-label" for="tx-fx-rate" id="tx-fx-rate-label">EXCHANGE RATE</label>
              <input id="tx-fx-rate" type="text" inputmode="decimal" class="input mono-num" placeholder="1.0000" data-testid="tx-fx-rate-input" />
            </div>
            <div class="field">
              <label class="field-label" for="tx-fx-target-amount" id="tx-fx-target-label">RESOLVED TARGET AMOUNT</label>
              <input id="tx-fx-target-amount" type="text" inputmode="decimal" class="input mono-num" placeholder="0.00" data-testid="tx-fx-target-amount-input" />
            </div>
          </div>
          <div class="field-hint" id="tx-fx-hint">Edit either Exchange Rate or Resolved Target Amount — both stay synchronized.</div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="tx-amount" id="tx-amount-label">AMOUNT (${escapeHtml(initialSrcCcy)})</label>
            <input id="tx-amount" type="text" inputmode="decimal" class="input mono-num" placeholder="0.00" value="${escapeAttr(amountInit)}" required data-testid="tx-amount-input" />
          </div>
          <div class="field">
            <label class="field-label" for="tx-cleared">CLEARED STATUS</label>
            <select id="tx-cleared" class="select" data-testid="tx-cleared-select">
              <option value="Uncleared" ${(!tx || tx.cleared === 'Uncleared') ? 'selected' : ''}>Uncleared (U)</option>
              <option value="Cleared" ${tx?.cleared === 'Cleared' ? 'selected' : ''}>Cleared (C)</option>
              <option value="Reconciled" ${tx?.cleared === 'Reconciled' ? 'selected' : ''}>Reconciled (R)</option>
            </select>
          </div>
        </div>

        <!-- Category OR Receipt Split Editor -->
        <div class="field ${initialType === 'transfer' ? 'hidden' : ''}" id="tx-category-field">
          <div class="field-label-row">
            <label class="field-label" for="tx-category">CATEGORY</label>
            <button
              type="button"
              class="link-btn split-toggle-link ${initialType === 'transfer' ? 'hidden' : ''}"
              id="tx-split-toggle"
              data-testid="tx-split-toggle"
            >${isSplitTx ? 'Remove Split' : '+ Split Transaction'}</button>
          </div>

          <select id="tx-category" class="select ${isSplitTx ? 'hidden' : ''}" data-testid="tx-category-input">
            ${catOptions}
          </select>

          <div class="split-editor-panel ${isSplitTx ? '' : 'hidden'}" id="tx-split-panel" data-testid="tx-split-panel">
            <div class="split-editor-head">
              <span class="micro-label" id="tx-split-title">RECEIPT BREAKDOWN (${escapeHtml(initialSrcCcy)})</span>
              <div class="split-editor-head-actions">
                <button type="button" class="micro-link-btn" id="tx-split-autosum" data-testid="tx-split-autosum">Auto-Sum Total</button>
                <button type="button" class="btn btn-secondary btn-sm" id="tx-split-add-line" data-testid="tx-split-add-line">+ Add Line</button>
              </div>
            </div>

            <div class="split-lines-wrap" id="tx-split-lines" data-testid="tx-split-lines"></div>

            <div class="split-summary-bar" data-testid="tx-split-summary">
              <div class="split-summary-cell">
                <span class="micro-label">TOTAL RECEIPT</span>
                <span class="split-summary-val tabular-num" id="tx-split-total" data-testid="tx-split-total">0.00</span>
              </div>
              <div class="split-summary-cell">
                <span class="micro-label">ALLOCATED SUM</span>
                <span class="split-summary-val tabular-num" id="tx-split-allocated" data-testid="tx-split-allocated">0.00</span>
              </div>
              <div class="split-summary-cell">
                <span class="micro-label">REMAINING</span>
                <span class="split-summary-val tabular-num" id="tx-split-remaining" data-testid="tx-split-remaining">0.00</span>
              </div>
            </div>
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="tx-memo">MEMO</label>
          <input id="tx-memo" type="text" class="input" placeholder="Optional note…" value="${escapeAttr(tx?.memo || '')}" data-testid="tx-memo-input" />
        </div>

        <div class="inline-error hidden" id="tx-modal-error" data-testid="tx-modal-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="tx-form" class="btn btn-primary" data-testid="tx-submit-btn">${isEdit ? 'Save Changes' : 'Save Transaction'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);

      let txType = initialType;
      let splitEnabled = isSplitTx && initialType !== 'transfer';
      let lastPairKey = '';

      // Initialize split lines (preserve existing splits, sub-payees & transfer/FX legs when editing)
      const initSignMult = tx && tx.amount < 0 ? -1 : 1;
      let splitLines = isSplitTx
        ? tx.subTransactions.map((st) => {
            const lineSignedAmt = st.amount || 0;
            const transferAccId = st.transferAccountId || '';
            let fxRateStr = '';
            let fxTargetStr = '';
            if (transferAccId) {
              const dst = accById(transferAccId);
              const dstCcy = accCcy(dst);
              if (dstCcy !== initialSrcCcy) {
                const derivedRate = (st.transferAmount && lineSignedAmt)
                  ? Math.abs(st.transferAmount) / Math.abs(lineSignedAmt)
                  : (st.exchangeRate > 0 ? st.exchangeRate : getCrossRate(fxRates, initialSrcCcy, dstCcy, baseCcy));
                fxRateStr = formatFxRate(derivedRate);
                fxTargetStr = st.transferAmount
                  ? milliunitsToDecimalInput(Math.abs(st.transferAmount))
                  : milliunitsToDecimalInput(Math.round(Math.abs(lineSignedAmt) * derivedRate));
              }
            }
            return {
              id: st.id || '',
              categoryId: st.categoryId || '',
              payeeName: st.payeeName || '',
              transferAccountId: transferAccId,
              memo: st.memo || '',
              amountStr: milliunitsToDecimalInput(lineSignedAmt * initSignMult),
              fxRateStr,
              fxTargetStr,
              fxPairKey: transferAccId ? `${initialSrcCcy}->${accCcy(accById(transferAccId))}` : '',
            };
          })
        : [];

      const payeeField = card.querySelector('#tx-payee-field');
      const transferField = card.querySelector('#tx-transfer-field');
      const categoryField = card.querySelector('#tx-category-field');
      const categorySelect = card.querySelector('#tx-category');
      const splitToggleBtn = card.querySelector('#tx-split-toggle');
      const splitPanel = card.querySelector('#tx-split-panel');
      const splitTitle = card.querySelector('#tx-split-title');
      const splitLinesWrap = card.querySelector('#tx-split-lines');
      const splitTotalEl = card.querySelector('#tx-split-total');
      const splitAllocatedEl = card.querySelector('#tx-split-allocated');
      const splitRemainingEl = card.querySelector('#tx-split-remaining');
      const fxPanel = card.querySelector('#tx-fx-panel');
      const fxTitle = card.querySelector('#tx-fx-title');
      const fxRateLabel = card.querySelector('#tx-fx-rate-label');
      const fxTargetLabel = card.querySelector('#tx-fx-target-label');
      const fxRateInput = card.querySelector('#tx-fx-rate');
      const fxTargetInput = card.querySelector('#tx-fx-target-amount');
      const amountLabel = card.querySelector('#tx-amount-label');
      const amountInput = card.querySelector('#tx-amount');
      const accountSelect = card.querySelector('#tx-account');
      const transferAccountSelect = card.querySelector('#tx-transfer-account');
      const transferDirSelect = card.querySelector('#tx-transfer-dir');
      const errEl = card.querySelector('#tx-modal-error');
      const submitBtn = card.querySelector('[data-testid="tx-submit-btn"]');

      function currentPair() {
        const src = accById(accountSelect?.value);
        const dst = accById(transferAccountSelect?.value);
        return { src, dst, srcCcy: accCcy(src), dstCcy: accCcy(dst) };
      }

      function isCrossCurrencyTransfer() {
        if (txType !== 'transfer') return false;
        const { src, dst, srcCcy, dstCcy } = currentPair();
        return Boolean(src && dst && src.id !== dst.id && srcCcy !== dstCcy);
      }

      function needsCategoryForTransfer() {
        const { src, dst } = currentPair();
        if (!src || !dst) return false;
        return Boolean(src.onBudget) !== Boolean(dst.onBudget);
      }

      function parsePositiveRate(raw) {
        const cleaned = String(raw || '').replace(/,/g, '.').trim();
        if (!/^\d+(\.\d+)?$/.test(cleaned)) return null;
        const n = Number.parseFloat(cleaned);
        return Number.isFinite(n) && n > 0 && n <= 1e9 ? n : null;
      }

      function recalcTargetFromRate() {
        const srcMilli = parseMoneyToMilliunits(amountInput?.value);
        const rate = parsePositiveRate(fxRateInput?.value);
        if (srcMilli !== null && Math.abs(srcMilli) > 0 && rate !== null) {
          const targetMilli = Math.round(Math.abs(srcMilli) * rate);
          fxTargetInput.value = milliunitsToDecimalInput(targetMilli);
        }
      }

      function recalcRateFromTarget() {
        const srcMilli = parseMoneyToMilliunits(amountInput?.value);
        const tgtMilli = parseMoneyToMilliunits(fxTargetInput?.value);
        if (srcMilli !== null && Math.abs(srcMilli) > 0 && tgtMilli !== null && Math.abs(tgtMilli) > 0) {
          const derivedRate = Math.abs(tgtMilli) / Math.abs(srcMilli);
          fxRateInput.value = formatFxRate(derivedRate);
        }
      }

      function seedFXFields(forceDefault = false) {
        const { srcCcy, dstCcy } = currentPair();
        const pairKey = `${srcCcy}->${dstCcy}`;
        fxTitle.textContent = `POINT-IN-TIME FX · ${srcCcy} → ${dstCcy}`;
        fxRateLabel.textContent = `EXCHANGE RATE (1 ${srcCcy} = ${dstCcy})`;
        fxTargetLabel.textContent = `RESOLVED TARGET (${dstCcy})`;

        if (!forceDefault && pairKey === lastPairKey) return;
        lastPairKey = pairKey;

        const matchesOriginalTx = !forceDefault && isEdit && tx.transferAccountId &&
          (tx.accountCurrency || '').toUpperCase() === srcCcy &&
          (tx.transferCurrency || '').toUpperCase() === dstCcy;

        if (matchesOriginalTx && tx.transferAmount && Math.abs(tx.transferAmount) > 0 && Math.abs(tx.amount) > 0) {
          const derived = Math.abs(tx.transferAmount) / Math.abs(tx.amount);
          fxRateInput.value = formatFxRate(derived);
          fxTargetInput.value = milliunitsToDecimalInput(Math.abs(tx.transferAmount));
        } else if (matchesOriginalTx && tx.exchangeRate > 0) {
          fxRateInput.value = formatFxRate(tx.exchangeRate);
          recalcTargetFromRate();
        } else {
          const defRate = getCrossRate(fxRates, srcCcy, dstCcy, baseCcy);
          fxRateInput.value = formatFxRate(defRate);
          recalcTargetFromRate();
        }
      }

      function updateSplitSummary() {
        if (!splitEnabled) return;
        const { srcCcy } = currentPair();
        const rawParent = amountInput?.value?.trim() || '';
        const parentParsed = rawParent ? parseMoneyToMilliunits(rawParent) : 0;
        const parentTotal = parentParsed !== null ? Math.abs(parentParsed) : 0;

        let allocated = 0;
        for (const line of splitLines) {
          const v = parseMoneyToMilliunits(line.amountStr);
          if (v !== null) allocated += v;
        }
        const remaining = parentTotal - allocated;

        splitTotalEl.textContent = formatMoney(parentTotal, srcCcy);
        splitAllocatedEl.textContent = formatMoney(allocated, srcCcy);
        splitRemainingEl.textContent = formatMoney(remaining, srcCcy);

        splitRemainingEl.classList.remove('text-emerald', 'text-red', 'text-muted');
        if (remaining === 0 && allocated > 0) {
          splitRemainingEl.classList.add('text-emerald');
        } else if (remaining !== 0) {
          splitRemainingEl.classList.add('text-red');
        } else {
          splitRemainingEl.classList.add('text-muted');
        }
      }

      function blankSplitLine(categoryId = '') {
        return {
          id: '',
          categoryId,
          payeeName: '',
          transferAccountId: '',
          memo: '',
          amountStr: '',
          fxRateStr: '',
          fxTargetStr: '',
          fxPairKey: '',
        };
      }

      function buildSplitKindOptions(selectedTransferId) {
        const srcId = accountSelect?.value || '';
        const otherAccs = (accounts || []).filter((a) => a.id !== srcId);
        let html = `<option value="category" ${!selectedTransferId ? 'selected' : ''}>Category / Item</option>`;
        if (otherAccs.length > 0) {
          html += `<optgroup label="Transfer Counterparty">`;
          for (const a of otherAccs) {
            html += `<option value="transfer:${escapeAttr(a.id)}" ${selectedTransferId === a.id ? 'selected' : ''}>⇄ Transfer: ${escapeHtml(a.name)} (${escapeHtml(accCcy(a))})</option>`;
          }
          html += `</optgroup>`;
        }
        return html;
      }

      function recalcSplitLineTarget(idx) {
        const ln = splitLines[idx];
        if (!ln || !ln.transferAccountId) return;
        const srcMilli = parseMoneyToMilliunits(ln.amountStr);
        const rate = parsePositiveRate(ln.fxRateStr);
        if (srcMilli !== null && Math.abs(srcMilli) > 0 && rate !== null) {
          ln.fxTargetStr = milliunitsToDecimalInput(Math.round(Math.abs(srcMilli) * rate));
          const targetInp = splitLinesWrap?.querySelector(`[data-split-fx-target="${idx}"]`);
          if (targetInp) targetInp.value = ln.fxTargetStr;
        }
      }

      function recalcSplitLineRate(idx) {
        const ln = splitLines[idx];
        if (!ln || !ln.transferAccountId) return;
        const srcMilli = parseMoneyToMilliunits(ln.amountStr);
        const tgtMilli = parseMoneyToMilliunits(ln.fxTargetStr);
        if (srcMilli !== null && Math.abs(srcMilli) > 0 && tgtMilli !== null && Math.abs(tgtMilli) > 0) {
          ln.fxRateStr = formatFxRate(Math.abs(tgtMilli) / Math.abs(srcMilli));
          const rateInp = splitLinesWrap?.querySelector(`[data-split-fx-rate="${idx}"]`);
          if (rateInp) rateInp.value = ln.fxRateStr;
        }
      }

      function renderSplitLines() {
        if (!splitLinesWrap) return;
        const { src, srcCcy } = currentPair();
        if (splitTitle) splitTitle.textContent = `RECEIPT & SPLIT BREAKDOWN (${srcCcy})`;

        // Clear any stale self-transfer or re-seed FX if parent account currency changed
        for (const ln of splitLines) {
          if (ln.transferAccountId && ln.transferAccountId === src?.id) {
            ln.transferAccountId = '';
            ln.fxRateStr = '';
            ln.fxTargetStr = '';
            ln.fxPairKey = '';
          } else if (ln.transferAccountId) {
            const dst = accById(ln.transferAccountId);
            const dstCcy = accCcy(dst);
            const pairKey = `${srcCcy}->${dstCcy}`;
            if (dstCcy !== srcCcy && ln.fxPairKey !== pairKey) {
              const defRate = getCrossRate(fxRates, srcCcy, dstCcy, baseCcy);
              ln.fxPairKey = pairKey;
              ln.fxRateStr = formatFxRate(defRate);
              const amtMilli = parseMoneyToMilliunits(ln.amountStr);
              ln.fxTargetStr = amtMilli && Math.abs(amtMilli) > 0
                ? milliunitsToDecimalInput(Math.round(Math.abs(amtMilli) * defRate))
                : '';
            } else if (dstCcy === srcCcy) {
              ln.fxPairKey = pairKey;
              ln.fxRateStr = '';
              ln.fxTargetStr = '';
            }
          }
        }

        splitLinesWrap.innerHTML = splitLines.map((line, idx) => {
          const isSubTransfer = Boolean(line.transferAccountId);
          const dst = isSubTransfer ? accById(line.transferAccountId) : null;
          const dstCcy = dst ? accCcy(dst) : srcCcy;
          const isSubCrossCcy = isSubTransfer && Boolean(dst) && dstCcy !== srcCcy;
          const lineNeedsCat = !isSubTransfer || (src && dst && Boolean(src.onBudget) !== Boolean(dst.onBudget));

          return `
            <div class="split-line-card" data-split-row="${idx}" data-testid="tx-split-row-${idx}">
              <div class="split-line-top">
                <span class="split-line-idx">${String(idx + 1).padStart(2, '0')}</span>
                <select class="select select-sm split-kind-select" data-split-kind="${idx}" data-testid="tx-split-kind-${idx}" aria-label="Split line ${idx + 1} type">
                  ${buildSplitKindOptions(line.transferAccountId)}
                </select>
                ${lineNeedsCat ? `
                  <select class="select select-sm split-cat-select" data-split-cat="${idx}" data-testid="tx-split-cat-${idx}" aria-label="Split line ${idx + 1} category">
                    ${buildCategorySelectOptions(line.categoryId)}
                  </select>
                ` : `
                  <div class="split-transfer-pill" data-testid="tx-split-same-budget-${idx}">Same-Budget Transfer</div>
                `}
                <input
                  type="text"
                  inputmode="decimal"
                  class="input input-sm mono-num split-amt-input"
                  placeholder="0.00"
                  value="${escapeAttr(line.amountStr)}"
                  data-split-amt="${idx}"
                  data-testid="tx-split-amount-${idx}"
                  title="Use negative for opposite-sign line (e.g. -20.00 fee on an inflow)"
                />
                <button
                  type="button"
                  class="micro-icon-btn micro-icon-danger split-del-btn"
                  data-split-remove="${idx}"
                  data-testid="tx-split-remove-${idx}"
                  aria-label="Remove split line"
                  ${splitLines.length <= 2 ? 'disabled title="At least 2 split lines required"' : ''}
                >×</button>
              </div>

              <div class="split-line-sub">
                ${isSubTransfer ? `
                  <input
                    type="text"
                    class="input input-sm split-memo-input"
                    placeholder="Transfer memo (optional)…"
                    value="${escapeAttr(line.memo)}"
                    data-split-memo="${idx}"
                    data-testid="tx-split-memo-${idx}"
                  />
                ` : `
                  <input
                    type="text"
                    class="input input-sm split-payee-input"
                    placeholder="Sub-payee (optional, e.g. Wise)…"
                    value="${escapeAttr(line.payeeName || '')}"
                    data-split-payee="${idx}"
                    data-testid="tx-split-payee-${idx}"
                  />
                  <input
                    type="text"
                    class="input input-sm split-memo-input"
                    placeholder="Item note…"
                    value="${escapeAttr(line.memo)}"
                    data-split-memo="${idx}"
                    data-testid="tx-split-memo-${idx}"
                  />
                `}
              </div>

              ${isSubCrossCcy ? `
                <div class="split-fx-bar" data-testid="tx-split-fx-${idx}">
                  <span class="split-fx-label">FX 1 ${escapeHtml(srcCcy)} =</span>
                  <input
                    type="text"
                    inputmode="decimal"
                    class="input input-sm mono-num split-fx-input"
                    placeholder="1.0000"
                    value="${escapeAttr(line.fxRateStr)}"
                    data-split-fx-rate="${idx}"
                    data-testid="tx-split-fx-rate-${idx}"
                    aria-label="Split line ${idx + 1} exchange rate"
                  />
                  <span class="split-fx-label">${escapeHtml(dstCcy)} → Target</span>
                  <input
                    type="text"
                    inputmode="decimal"
                    class="input input-sm mono-num split-fx-input"
                    placeholder="0.00"
                    value="${escapeAttr(line.fxTargetStr)}"
                    data-split-fx-target="${idx}"
                    data-testid="tx-split-fx-target-${idx}"
                    aria-label="Split line ${idx + 1} resolved target amount"
                  />
                  <span class="split-fx-label">${escapeHtml(dstCcy)}</span>
                </div>
              ` : ''}
            </div>
          `;
        }).join('');

        splitLinesWrap.querySelectorAll('[data-split-kind]').forEach((sel) => {
          sel.addEventListener('change', (e) => {
            const i = Number(sel.getAttribute('data-split-kind'));
            const val = e.target.value;
            const ln = splitLines[i];
            if (!ln) return;
            if (val.startsWith('transfer:')) {
              ln.transferAccountId = val.slice('transfer:'.length);
              ln.payeeName = '';
              const dst = accById(ln.transferAccountId);
              const dstCcy = accCcy(dst);
              ln.fxPairKey = `${srcCcy}->${dstCcy}`;
              if (dstCcy !== srcCcy) {
                const defRate = getCrossRate(fxRates, srcCcy, dstCcy, baseCcy);
                ln.fxRateStr = formatFxRate(defRate);
                const amtMilli = parseMoneyToMilliunits(ln.amountStr);
                ln.fxTargetStr = amtMilli && Math.abs(amtMilli) > 0
                  ? milliunitsToDecimalInput(Math.round(Math.abs(amtMilli) * defRate))
                  : '';
              } else {
                ln.fxRateStr = '';
                ln.fxTargetStr = '';
              }
            } else {
              ln.transferAccountId = '';
              ln.fxRateStr = '';
              ln.fxTargetStr = '';
              ln.fxPairKey = '';
            }
            renderSplitLines();
          });
        });

        splitLinesWrap.querySelectorAll('[data-split-cat]').forEach((sel) => {
          sel.addEventListener('change', (e) => {
            const i = Number(sel.getAttribute('data-split-cat'));
            if (splitLines[i]) splitLines[i].categoryId = e.target.value;
          });
        });
        splitLinesWrap.querySelectorAll('[data-split-payee]').forEach((inp) => {
          attachPayeeAutocomplete(inp, payees);
          inp.addEventListener('input', (e) => {
            const i = Number(inp.getAttribute('data-split-payee'));
            if (splitLines[i]) splitLines[i].payeeName = e.target.value;
          });
        });
        splitLinesWrap.querySelectorAll('[data-split-memo]').forEach((inp) => {
          inp.addEventListener('input', (e) => {
            const i = Number(inp.getAttribute('data-split-memo'));
            if (splitLines[i]) splitLines[i].memo = e.target.value;
          });
        });
        splitLinesWrap.querySelectorAll('[data-split-amt]').forEach((inp) => {
          inp.addEventListener('input', (e) => {
            const i = Number(inp.getAttribute('data-split-amt'));
            if (splitLines[i]) {
              splitLines[i].amountStr = e.target.value;
              recalcSplitLineTarget(i);
            }
            updateSplitSummary();
          });
        });
        splitLinesWrap.querySelectorAll('[data-split-fx-rate]').forEach((inp) => {
          inp.addEventListener('input', (e) => {
            const i = Number(inp.getAttribute('data-split-fx-rate'));
            if (splitLines[i]) {
              splitLines[i].fxRateStr = e.target.value;
              recalcSplitLineTarget(i);
            }
          });
        });
        splitLinesWrap.querySelectorAll('[data-split-fx-target]').forEach((inp) => {
          inp.addEventListener('input', (e) => {
            const i = Number(inp.getAttribute('data-split-fx-target'));
            if (splitLines[i]) {
              splitLines[i].fxTargetStr = e.target.value;
              recalcSplitLineRate(i);
            }
          });
        });
        splitLinesWrap.querySelectorAll('[data-split-remove]').forEach((btn) => {
          btn.addEventListener('click', () => {
            const i = Number(btn.getAttribute('data-split-remove'));
            if (splitLines.length <= 2) return;
            splitLines.splice(i, 1);
            renderSplitLines();
            updateSplitSummary();
          });
        });

        updateSplitSummary();
      }

      function syncTypeUI() {
        const { srcCcy } = currentPair();
        if (amountLabel) amountLabel.textContent = `AMOUNT (${srcCcy})`;
        if (splitTitle) splitTitle.textContent = `RECEIPT & SPLIT BREAKDOWN (${srcCcy})`;

        card.querySelectorAll('[data-tx-type]').forEach((b) => {
          b.classList.toggle('active', b.getAttribute('data-tx-type') === txType);
        });
        const isTransfer = txType === 'transfer';
        if (isTransfer && splitEnabled) {
          splitEnabled = false;
        }
        const hideCategory = isTransfer && !needsCategoryForTransfer();
        const showFX = isCrossCurrencyTransfer();

        payeeField.classList.toggle('hidden', isTransfer);
        transferField.classList.toggle('hidden', !isTransfer);
        categoryField.classList.toggle('hidden', hideCategory);
        fxPanel.classList.toggle('hidden', !showFX);

        splitToggleBtn.classList.toggle('hidden', isTransfer);
        splitToggleBtn.textContent = splitEnabled ? 'Remove Split' : '+ Split Transaction';
        categorySelect.classList.toggle('hidden', splitEnabled);
        splitPanel.classList.toggle('hidden', !splitEnabled);

        if (showFX) {
          seedFXFields(false);
        }
        if (splitEnabled) {
          if (splitLines.length < 2) {
            splitLines = [blankSplitLine(categorySelect?.value || ''), blankSplitLine('')];
          }
          renderSplitLines();
        }
      }
      syncTypeUI();

      splitToggleBtn?.addEventListener('click', () => {
        splitEnabled = !splitEnabled;
        if (splitEnabled && splitLines.length < 2) {
          splitLines = [blankSplitLine(categorySelect?.value || ''), blankSplitLine('')];
        } else if (!splitEnabled && !categorySelect.value && splitLines[0]?.categoryId) {
          categorySelect.value = splitLines[0].categoryId;
        }
        syncTypeUI();
      });

      card.querySelector('#tx-split-add-line')?.addEventListener('click', () => {
        splitLines.push(blankSplitLine(''));
        renderSplitLines();
      });

      card.querySelector('#tx-split-autosum')?.addEventListener('click', () => {
        let sum = 0;
        for (const line of splitLines) {
          const v = parseMoneyToMilliunits(line.amountStr);
          if (v !== null) sum += v;
        }
        if (sum !== 0) {
          amountInput.value = milliunitsToDecimalInput(Math.abs(sum));
          updateSplitSummary();
        }
      });

      accountSelect?.addEventListener('change', syncTypeUI);
      transferAccountSelect?.addEventListener('change', syncTypeUI);

      amountInput?.addEventListener('input', () => {
        if (isCrossCurrencyTransfer()) recalcTargetFromRate();
        if (splitEnabled) updateSplitSummary();
      });
      fxRateInput?.addEventListener('input', () => {
        if (isCrossCurrencyTransfer()) recalcTargetFromRate();
      });
      fxTargetInput?.addEventListener('input', () => {
        if (isCrossCurrencyTransfer()) recalcRateFromTarget();
      });
      card.querySelector('#tx-fx-reset-btn')?.addEventListener('click', () => {
        seedFXFields(true);
      });

      card.querySelectorAll('[data-tx-type]').forEach((btn) => {
        btn.addEventListener('click', () => {
          txType = btn.getAttribute('data-tx-type');
          syncTypeUI();
        });
      });

      const txPayeeInput = card.querySelector('#tx-payee');
      attachPayeeAutocomplete(txPayeeInput, payees);
      txPayeeInput?.focus();

      card.querySelector('#tx-form')?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const date = card.querySelector('#tx-date').value;
        const accountId = accountSelect.value;
        const payeeName = card.querySelector('#tx-payee').value.trim();
        const transferAccountId = txType === 'transfer' ? transferAccountSelect.value : '';
        const transferNeedsCat = txType === 'transfer' && needsCategoryForTransfer();
        const rawAmt = amountInput.value.trim();
        const cleared = card.querySelector('#tx-cleared').value;
        const memo = card.querySelector('#tx-memo').value.trim();

        const signMult = txType === 'inflow' ? 1 : -1;
        let subTransactions = [];
        let categoryId = (txType === 'transfer' && !transferNeedsCat) ? '' : (categorySelect?.value || '');
        let parsed = rawAmt ? parseMoneyToMilliunits(rawAmt) : null;

        if (splitEnabled) {
          if (splitLines.length < 2) {
            errEl.textContent = 'A split transaction must have at least 2 lines.';
            errEl.classList.remove('hidden');
            return;
          }
          const srcAcc = accById(accountId);
          const srcCcy = accCcy(srcAcc);
          let lineSum = 0;
          for (let i = 0; i < splitLines.length; i++) {
            const ln = splitLines[i];
            const lnLabel = `Split line ${String(i + 1).padStart(2, '0')}`;
            const lnAmt = parseMoneyToMilliunits(ln.amountStr);
            if (lnAmt === null || lnAmt === 0) {
              errEl.textContent = `${lnLabel}: enter a valid non-zero amount.`;
              errEl.classList.remove('hidden');
              return;
            }
            const signedLineAmt = lnAmt * signMult;
            const isSubTransfer = Boolean(ln.transferAccountId);

            if (isSubTransfer) {
              if (ln.transferAccountId === accountId) {
                errEl.textContent = `${lnLabel}: transfer target account must differ from source account.`;
                errEl.classList.remove('hidden');
                return;
              }
              const dstAcc = accById(ln.transferAccountId);
              const dstCcy = accCcy(dstAcc);
              const sameBudget = srcAcc && dstAcc && Boolean(srcAcc.onBudget) === Boolean(dstAcc.onBudget);
              let subExchangeRate = 1;
              let subTransferAmount = -signedLineAmt;

              if (dstCcy !== srcCcy) {
                const parsedSubRate = parsePositiveRate(ln.fxRateStr);
                const parsedSubTarget = parseMoneyToMilliunits(ln.fxTargetStr);
                if (parsedSubRate === null) {
                  errEl.textContent = `${lnLabel}: enter a valid positive FX rate (${srcCcy} → ${dstCcy}).`;
                  errEl.classList.remove('hidden');
                  return;
                }
                if (parsedSubTarget === null || Math.abs(parsedSubTarget) === 0) {
                  errEl.textContent = `${lnLabel}: enter a valid non-zero resolved ${dstCcy} amount.`;
                  errEl.classList.remove('hidden');
                  return;
                }
                subExchangeRate = parsedSubRate;
                subTransferAmount = signedLineAmt < 0 ? Math.abs(parsedSubTarget) : -Math.abs(parsedSubTarget);
              }

              lineSum += lnAmt;
              subTransactions.push({
                id: ln.id || '',
                categoryId: sameBudget ? '' : (ln.categoryId || ''),
                amount: signedLineAmt,
                memo: (ln.memo || '').trim(),
                payeeName: '',
                transferAccountId: ln.transferAccountId,
                exchangeRate: subExchangeRate,
                transferAmount: subTransferAmount,
              });
            } else {
              if (!ln.categoryId) {
                errEl.textContent = `${lnLabel}: please select a category.`;
                errEl.classList.remove('hidden');
                return;
              }
              lineSum += lnAmt;
              subTransactions.push({
                id: ln.id || '',
                categoryId: ln.categoryId,
                amount: signedLineAmt,
                memo: (ln.memo || '').trim(),
                payeeName: (ln.payeeName || '').trim(),
                transferAccountId: '',
                exchangeRate: 1,
                transferAmount: 0,
              });
            }
          }

          // If user left parent total blank while entering receipt items, auto-set total from split sum
          if (rawAmt === '' && lineSum !== 0) {
            parsed = Math.abs(lineSum);
            amountInput.value = milliunitsToDecimalInput(parsed);
          }

          if (parsed === null || parsed === 0) {
            errEl.textContent = 'Enter a non-zero total receipt amount (or click Auto-Sum Total).';
            errEl.classList.remove('hidden');
            return;
          }

          const expectedSigned = Math.abs(parsed) * signMult;
          const actualSigned = subTransactions.reduce((acc, s) => acc + s.amount, 0);
          if (actualSigned !== expectedSigned) {
            errEl.textContent = `Split lines sum (${formatMoney(actualSigned, srcCcy)}) must equal transaction total (${formatMoney(expectedSigned, srcCcy)}).`;
            errEl.classList.remove('hidden');
            return;
          }
          categoryId = 'Category/__Split__';
        } else if (parsed === null || parsed === 0) {
          errEl.textContent = 'Enter a non-zero monetary amount (e.g. 42.50).';
          errEl.classList.remove('hidden');
          return;
        }

        if (txType === 'transfer' && transferAccountId === accountId) {
          errEl.textContent = 'Transfer target account must differ from source account.';
          errEl.classList.remove('hidden');
          return;
        }

        const absVal = Math.abs(parsed);
        const transferDir = transferDirSelect?.value || 'outflow';
        const signedAmount = (txType === 'inflow' || (txType === 'transfer' && transferDir === 'inflow'))
          ? absVal
          : -absVal;

        let exchangeRate = 1;
        let transferAmount = 0;

        if (isCrossCurrencyTransfer()) {
          const parsedRate = parsePositiveRate(fxRateInput?.value);
          const parsedTarget = parseMoneyToMilliunits(fxTargetInput?.value);
          if (parsedRate === null) {
            errEl.textContent = 'Enter a valid positive point-in-time exchange rate.';
            errEl.classList.remove('hidden');
            fxRateInput?.focus();
            return;
          }
          if (parsedTarget === null || Math.abs(parsedTarget) === 0) {
            errEl.textContent = 'Enter a valid non-zero resolved target amount.';
            errEl.classList.remove('hidden');
            fxTargetInput?.focus();
            return;
          }
          exchangeRate = parsedRate;
          // Target leg always has the opposite sign to source leg
          transferAmount = signedAmount < 0 ? Math.abs(parsedTarget) : -Math.abs(parsedTarget);
        }

        const payload = {
          id: tx?.id || '',
          budgetId: budget.id,
          accountId,
          date,
          amount: signedAmount,
          payeeName: txType === 'transfer' ? '' : payeeName,
          categoryId,
          memo,
          cleared,
          flag: tx?.flag || '',
          transferAccountId: splitEnabled ? '' : transferAccountId,
          exchangeRate,
          transferAmount,
          subTransactions: splitEnabled ? subTransactions : [],
        };

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Saving…';
        try {
          await api.saveTransaction(payload);
          showToast(isEdit ? 'Transaction updated' : 'Transaction recorded', 'success');
          close();
          await onSaved();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save transaction';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = isEdit ? 'Save Changes' : 'Save Transaction';
        }
      });
    },
  });
}
