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
  currencyDecimalPlaces,
} from './format.js';
import { openModal, confirmDialog, showToast, openAccountModal } from './ui.js';
import { getMascotSrc } from './theme.js';
import { triggerHueyHop } from './huey_anim.js';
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
import { upgradeAllSelects } from './custom_select.js';
import {
  formatScaledUnits,
  formatPriceMicros,
  formatMinorToBase,
  minorToMilliunits,
} from './assets_view.js';
import {
  openAddPositionModal,
  openTradeOrConvertModal,
  openReconcilePositionModal,
  openRevalueToMarketModal,
  openEditPositionModal,
  openSecurityTxModal,
  parseDecimalToScaled,
} from './position_modals.js';

const CAT_IMMEDIATE_INCOME = 'Category/__ImmediateIncome__';
const CAT_DEFERRED_INCOME = 'Category/__DeferredIncome__';
const PAGE_SIZE = 200;
const RECONCILED_LOCK_SVG = `<svg class="clr-lock-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="16" height="11" x="4" y="11" rx="2" ry="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></svg>`;
const STORAGE_KEY_REGISTER_COL_WIDTHS = 'huey_register_col_widths';
const REGISTER_COL_MIN_WIDTHS = {
  date: 90,
  asset: 64,
  account: 100,
  payee: 100,
  category: 100,
  memo: 100,
  amount: 110,
};
const REGISTER_COL_MAX_WIDTH = 900;

function loadRegisterColWidths() {
  try {
    const raw = localStorage.getItem(STORAGE_KEY_REGISTER_COL_WIDTHS);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object') return {};
    const clean = {};
    for (const [k, minW] of Object.entries(REGISTER_COL_MIN_WIDTHS)) {
      const v = Number(parsed[k]);
      if (Number.isFinite(v) && v >= minW && v <= REGISTER_COL_MAX_WIDTH) {
        clean[k] = Math.round(v);
      }
    }
    return clean;
  } catch {
    return {};
  }
}

function saveRegisterColWidths(widths) {
  try {
    if (!widths || Object.keys(widths).length === 0) {
      localStorage.removeItem(STORAGE_KEY_REGISTER_COL_WIDTHS);
      return;
    }
    localStorage.setItem(STORAGE_KEY_REGISTER_COL_WIDTHS, JSON.stringify(widths));
  } catch {
    // ignore storage errors
  }
}

const CLEARED_SORT_RANK = { Uncleared: 0, Cleared: 1, Reconciled: 2 };

const TX_FLAG_OPTIONS = [
  { value: 'Red', label: 'Red', color: '#E11D48' },
  { value: 'Orange', label: 'Orange', color: '#EA580C' },
  { value: 'Yellow', label: 'Yellow', color: '#D97706' },
  { value: 'Green', label: 'Green', color: '#16A34A' },
  { value: 'Blue', label: 'Blue', color: '#2563EB' },
  { value: 'Purple', label: 'Purple', color: '#9333EA' },
];

const TX_FLAG_COLOR = Object.fromEntries(TX_FLAG_OPTIONS.map((f) => [f.value, f.color]));
const TX_FLAG_RANK = Object.fromEntries(TX_FLAG_OPTIONS.map((f, idx) => [f.value, idx + 1]));

function normalizeTxFlag(raw) {
  const s = String(raw || '').trim().toLowerCase();
  if (!s) return '';
  const hit = TX_FLAG_OPTIONS.find((f) => f.value.toLowerCase() === s);
  return hit ? hit.value : '';
}

function renderFlagIconSvg(flag, size = 14) {
  const norm = normalizeTxFlag(flag);
  const color = TX_FLAG_COLOR[norm] || '';
  if (norm && color) {
    return `<svg class="tx-flag-svg is-flagged" width="${size}" height="${size}" viewBox="0 0 16 16" aria-hidden="true"><path d="M3 2.5C3 2.22 3.22 2 3.5 2H13.2C13.6 2 13.84 2.45 13.6 2.78L11.2 6.2L13.6 9.62C13.84 9.95 13.6 10.4 13.2 10.4H4.5V14.2C4.5 14.48 4.28 14.7 4 14.7H3.5C3.22 14.7 3 14.48 3 14.2V2.5Z" fill="${color}"/></svg>`;
  }
  return `<svg class="tx-flag-svg" width="${size}" height="${size}" viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M3.5 14.2V2.5H12.8L10.6 6.1L12.8 9.7H3.5" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"/></svg>`;
}

function sortRegisterTransactions(txs, { key = 'date', dir = 'desc' } = {}) {
  const list = Array.isArray(txs) ? [...txs] : [];
  const mult = dir === 'asc' ? 1 : -1;
  const cmpStr = (a, b) => String(a || '').localeCompare(String(b || ''), undefined, { numeric: true, sensitivity: 'base' });

  list.sort((a, b) => {
    let diff = 0;
    if (key === 'flag') {
      const fA = TX_FLAG_RANK[normalizeTxFlag(a.flag)] ?? 99;
      const fB = TX_FLAG_RANK[normalizeTxFlag(b.flag)] ?? 99;
      diff = fA - fB;
    } else if (key === 'date') {
      diff = String(a.date || '').localeCompare(String(b.date || ''));
    } else if (key === 'account') {
      diff = cmpStr(a.accountName, b.accountName);
    } else if (key === 'asset') {
      diff = cmpStr(a.assetCode || a.accountCurrency, b.assetCode || b.accountCurrency);
    } else if (key === 'payee') {
      diff = cmpStr(a.payeeName, b.payeeName);
    } else if (key === 'category') {
      const catLabel = (t) => {
        if (Array.isArray(t.subTransactions) && t.subTransactions.length > 0) {
          return `Split (${t.subTransactions.length})`;
        }
        return t.categoryId ? (t.categoryName || '') : (t.transferAccountId ? 'Transfer' : '');
      };
      diff = cmpStr(catLabel(a), catLabel(b));
    } else if (key === 'memo') {
      diff = cmpStr(a.memo, b.memo);
    } else if (key === 'units') {
      diff = Number(a.quantityScaled || 0) - Number(b.quantityScaled || 0);
    } else if (key === 'unitPrice') {
      diff = Number(a.unitPriceMicros || 0) - Number(b.unitPriceMicros || 0);
    } else if (key === 'value') {
      const secVal = (t) => {
        if (Number(t.quantityScaled || 0) === 0 && Number(t.baseAmountMinor || 0) !== 0) {
          return Number(t.baseAmountMinor || 0);
        }
        const scale = Math.pow(10, t.assetPrecision ?? 4);
        return (Number(t.quantityScaled || 0) / scale) * (Number(t.unitPriceMicros || 0) / 1e6);
      };
      diff = secVal(a) - secVal(b);
    } else if (key === 'amount') {
      const amA = typeof a.amount === 'number' ? a.amount : (a.amountMinor || 0);
      const amB = typeof b.amount === 'number' ? b.amount : (b.amountMinor || 0);
      diff = amA - amB;
    } else if (key === 'cleared') {
      const rA = CLEARED_SORT_RANK[a.cleared || 'Uncleared'] ?? 0;
      const rB = CLEARED_SORT_RANK[b.cleared || 'Uncleared'] ?? 0;
      diff = rA - rB;
    }
    if (diff !== 0) return diff * mult;
    // Deterministic tie-break: date then id
    const dateTie = String(a.date || '').localeCompare(String(b.date || ''));
    if (dateTie !== 0) return dateTie * (key === 'date' ? mult : -1);
    return String(a.id || '').localeCompare(String(b.id || '')) * (key === 'date' ? mult : -1);
  });
  return list;
}

function registerColResizeHandleHtml(key, label) {
  return `<span class="col-resize-handle" data-col-resize="${escapeAttr(key)}" data-testid="col-resize-${escapeAttr(key)}" role="separator" aria-orientation="vertical" aria-label="Resize ${escapeAttr(label)} column (double-click to reset)" title="Drag to resize · Double-click to reset"></span>`;
}

function resolveTransferTargetFromPayee(payeeName, accountsList, sourceAccountId) {
  const m = String(payeeName || '').trim().match(/^Transfer\s*:\s*(.+)$/i);
  if (!m) return null;
  const want = m[1].trim().toLowerCase();
  if (!want) return null;
  return (accountsList || []).find(
    (a) => a.id !== sourceAccountId && String(a.name || '').trim().toLowerCase() === want
  ) || null;
}

function transferNeedsCategoryByScope(positionsList, srcPosId, srcAcc, targetPosId, targetAcc) {
  const posList = Array.isArray(positionsList) ? positionsList : [];
  const srcPos = srcPosId ? (posList.find((p) => p.id === srcPosId) || null) : null;
  const targetPos = targetPosId ? (posList.find((p) => p.id === targetPosId) || null) : null;
  if (!srcPos && !srcAcc) return false;
  if (!targetPos && !targetAcc) return false;
  const srcOnBudget = srcPos ? Boolean(srcPos.onBudget) : Boolean(srcAcc?.onBudget);
  const targetOnBudget = targetPos ? Boolean(targetPos.onBudget) : Boolean(targetAcc?.onBudget);
  return srcOnBudget !== targetOnBudget;
}

function buildInlinePayeeOptions(payees, accountsList, sourceAccountId) {
  const transferNames = (accountsList || [])
    .filter((a) => a.id !== sourceAccountId && !a.hidden && a.name)
    .map((a) => `Transfer : ${a.name}`);
  return [...(payees || []), ...transferNames];
}

function nextClearedState(current) {
  if (current === 'Uncleared') return 'Cleared';
  if (current === 'Cleared') return 'Reconciled';
  return 'Uncleared';
}

function milliToMinor(milli, dp = 2) {
  const factor = Math.pow(10, 3 - dp);
  return Math.round(milli / factor);
}

function minorToMilli(minor, dp = 2) {
  const factor = Math.pow(10, 3 - dp);
  return Math.round(minor * factor);
}

function confirmModifyReconciled() {
  return confirmDialog({
    title: 'Modify Reconciled Transaction?',
    message: 'This transaction is reconciled. Changing it out of Reconciled status will affect your reconciled account balance.',
    confirmLabel: 'Continue',
    cancelLabel: 'Cancel',
  });
}

async function promptBulkPayeeRenameIfNeeded(budgetId, oldTx, newPayeeName) {
  const oldPayeeId = oldTx?.payeeId || '';
  const oldName = String(oldTx?.payeeName || '').trim();
  const newName = String(newPayeeName || '').trim();
  if (!oldPayeeId || !oldName || !newName || oldName === newName) {
    return { shouldUpdateAll: false, otherCount: 0, oldPayeeId, oldName, newName };
  }
  if (oldTx?.transferAccountId || /^Transfer\s*:/i.test(oldName) || /^Transfer\s*:/i.test(newName)) {
    return { shouldUpdateAll: false, otherCount: 0, oldPayeeId, oldName, newName };
  }
  let otherCount = 0;
  try {
    const stats = await api.listPayeesWithStats(budgetId);
    const stat = (stats || []).find((p) => p.id === oldPayeeId);
    otherCount = Math.max(0, Number(stat?.txCount || 0) - 1);
  } catch {
    return { shouldUpdateAll: false, otherCount: 0, oldPayeeId, oldName, newName };
  }
  if (otherCount < 1) {
    return { shouldUpdateAll: false, otherCount: 0, oldPayeeId, oldName, newName };
  }
  const totalCount = otherCount + 1;
  const shouldUpdateAll = await confirmDialog({
    title: 'Update All Matching Payees?',
    kicker: 'BULK PAYEE UPDATE',
    message: `There ${otherCount === 1 ? 'is 1 other transaction' : `are ${otherCount} other transactions`} with payee "${oldName}". Update all of them to "${newName}"?`,
    confirmLabel: `Update All (${totalCount})`,
    cancelLabel: 'Only This Transaction',
    testId: 'bulk-payee-rename-modal',
  });
  return { shouldUpdateAll: Boolean(shouldUpdateAll), otherCount, totalCount, oldPayeeId, oldName, newName };
}

async function applyBulkPayeeRename(budgetId, decision) {
  if (!decision?.shouldUpdateAll) return;
  if (decision.oldName.toLowerCase() === decision.newName.toLowerCase()) {
    await api.renamePayee(budgetId, decision.oldPayeeId, decision.newName);
  }
  await api.mergePayeesIntoName(budgetId, [decision.oldPayeeId], decision.newName);
}

let activeContextMenuCleanup = null;

let activeAssetTagPopoverCleanup = null;

export function closeActiveAssetTagPopover() {
  if (typeof activeAssetTagPopoverCleanup === 'function') {
    const fn = activeAssetTagPopoverCleanup;
    activeAssetTagPopoverCleanup = null;
    fn();
  }
}

export function closeActiveTxContextMenu() {
  if (typeof activeContextMenuCleanup === 'function') {
    const fn = activeContextMenuCleanup;
    activeContextMenuCleanup = null;
    fn();
  }
}

function getRowEditableControls(row, selectors) {
  if (!row) return [];
  const controls = [];
  for (const sel of selectors) {
    const el = row.querySelector(sel);
    if (!el || el.disabled) continue;
    if (el.tagName === 'SELECT') {
      const trig = el.closest('.huey-select-wrap')?.querySelector('.huey-select-trigger');
      if (trig && !trig.disabled) {
        controls.push(trig);
      } else if (!el.disabled) {
        controls.push(el);
      }
    } else {
      const payeeWrap = el.closest?.('.payee-ac-tag-wrap.is-confirmed');
      const tagSlot = payeeWrap?.querySelector('.payee-ac-tag-slot');
      controls.push(tagSlot || el);
    }
  }
  return controls;
}

function focusRowControl(el) {
  if (!el || typeof el.focus !== 'function') return;
  el.focus();
  if (el.id === 'ie-amount' || el.id === 'qa-outflow-input' || el.id === 'qa-inflow-input') {
    el.select?.();
  }
}

function resolveRowControlTarget(target, controls) {
  if (!target) return -1;
  const direct = controls.indexOf(target);
  if (direct >= 0) return direct;
  const wrap = target.closest?.('.huey-select-wrap');
  if (wrap) {
    const trig = wrap.querySelector('.huey-select-trigger');
    if (trig) return controls.indexOf(trig);
  }
  const payeeWrap = target.closest?.('.payee-ac-tag-wrap');
  if (payeeWrap) {
    const slot = payeeWrap.querySelector('.payee-ac-tag-slot');
    if (slot && controls.includes(slot)) return controls.indexOf(slot);
    const inp = payeeWrap.querySelector('input');
    if (inp && controls.includes(inp)) return controls.indexOf(inp);
  }
  return -1;
}

function stepRowColumn(row, selectors, currentTarget, delta) {
  const controls = getRowEditableControls(row, selectors);
  const idx = resolveRowControlTarget(currentTarget, controls);
  if (idx < 0) return false;
  const nextIdx = idx + delta;
  if (nextIdx < 0 || nextIdx >= controls.length) return false;
  focusRowControl(controls[nextIdx]);
  return true;
}

function findLastCategoryForPayee(payeeName, accountId, loadedTxs, excludeTxId = '') {
  const want = String(payeeName || '').trim().toLowerCase();
  if (!want || /^Transfer\s*:/i.test(want)) return '';
  let bestCat = '';
  let bestDate = '';
  for (const t of loadedTxs || []) {
    if (!t || t.id === excludeTxId) continue;
    if (accountId && t.accountId !== accountId) continue;
    if (!t.categoryId || t.categoryId === 'Category/__Split__') continue;
    if (t.transferAccountId) continue;
    if (String(t.payeeName || '').trim().toLowerCase() !== want) continue;
    const d = String(t.date || '');
    if (!bestCat || d > bestDate) {
      bestCat = t.categoryId;
      bestDate = d;
    }
  }
  return bestCat;
}

function txNeedsCategory(tx, accountsList, positionsList = []) {
  if (!tx) return false;
  if (tx.categoryId) return false;
  if (Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0) return false;
  if (tx.assetKind === 'security' && !tx.transferPositionId && !tx.transferAccountId) return false;
  const srcPos = tx.positionId ? (positionsList || []).find((p) => p.id === tx.positionId) : null;
  const srcAcc = (accountsList || []).find((a) => a.id === tx.accountId);
  const srcOnBudget = srcPos ? Boolean(srcPos.onBudget) : (srcAcc ? Boolean(srcAcc.onBudget) : true);
  // Off-budget position legs never require a budget category.
  if (!srcOnBudget) return false;
  if (tx.transferPositionId || tx.transferAccountId) {
    const peerPos = tx.transferPositionId ? (positionsList || []).find((p) => p.id === tx.transferPositionId) : null;
    const peerAcc = tx.transferAccountId ? (accountsList || []).find((a) => a.id === tx.transferAccountId) : null;
    const peerOnBudget = peerPos ? Boolean(peerPos.onBudget) : (peerAcc ? Boolean(peerAcc.onBudget) : true);
    // On-Budget <-> On-Budget transfers do NOT need a category;
    // On-Budget <-> Off-Budget transfers DO need a category on the on-budget leg.
    return !peerOnBudget;
  }
  return srcOnBudget;
}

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
        flag: st.flag || '',
        categoryId: st.categoryId || '',
        payeeName: st.payeeName || '',
        transferAccountId: transferAccId,
        transferPositionId: st.transferPositionId || '',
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
  let needsCategoryFilter = false;
  let needsCategoryCount = 0;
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
  let inlineEdit = null;
  const inlineDrafts = new Map();
  let searchDebounce = null;
  let localSeq = 0;
  let colWidths = loadRegisterColWidths();
  let sortState = { key: 'date', dir: 'desc' };
  let lastResizeEndTs = 0;
  // Set by draw(): true when the register shows a dedicated ASSET column (combined multi-position / asset-group / All Accounts with securities).
  let registerShowAssetCol = false;
  // In-place edit state for a Security Register row (units / unit price / value / memo / cleared).
  let secInlineEdit = null;
  // Multi-select asset tag filter (multi-position accounts): 0 = All, 1 = scoped position (via sidebar nav), 2+ = rolled-up subset.
  let selectedPosIds = new Set();
  let posFilterAccountId = '';
  let multiPosLimit = PAGE_SIZE;
  let assetTagReopen = false;
  let assetTagPopEl = null;
  let assetTagPopCleanup = null;
  let latestCtx = null;
  const closeAssetTagPopover = () => {
    if (assetTagPopCleanup) {
      assetTagPopCleanup();
      assetTagPopCleanup = null;
    }
    if (assetTagPopEl) {
      assetTagPopEl.remove();
      assetTagPopEl = null;
    }
    if (activeAssetTagPopoverCleanup === closeAssetTagPopover) {
      activeAssetTagPopoverCleanup = null;
    }
  };
  const regColSpan = (showAccountCol) => 8 + (showAccountCol ? 1 : 0) + (registerShowAssetCol ? 1 : 0);
  const closeActiveContextMenu = closeActiveTxContextMenu;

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
    latestCtx = ctx;
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());
    clearTimeout(searchDebounce);

    const { budget, selectedAccountId, selectedPositionId, selectedAssetId, accounts, positions = [], assets = [] } = ctx;

    if (!budget) {
      container.innerHTML = `
        <div class="empty-state-panel" data-testid="accounts-empty-state">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey mascot" class="empty-mascot" data-huey-mascot />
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

    const scopeKey = `${selectedAccountId || ''}|${selectedPositionId || ''}|${selectedAssetId || ''}`;
    const accountChanged = lastAccountId !== scopeKey || lastBudgetId !== budget.id;
    if (!preserveFilters || lastBudgetId !== budget.id) {
      closeActiveTimeframePopover();
      searchQuery = '';
      searchChips = [];
      searchDropdownOpen = false;
      searchDropdownActiveIdx = -1;
      categoryFilter = '';
      needsCategoryFilter = false;
      timeframe = { mode: 'all', from: '', through: '', preset: 'all' };
      expandedSplits.clear();
      selectedTxIds.clear();
      lastCheckedTxId = null;
      inlineDrawerTxId = null;
      inlineEdit = null;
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
      needsCategoryFilter = false;
      timeframe = isValidYM(pendingFilter.month)
        ? { mode: 'range', from: pendingFilter.month, through: pendingFilter.month, preset: 'custom' }
        : { mode: 'all', from: '', through: '', preset: 'all' };
      expandedSplits.clear();
      selectedTxIds.clear();
      lastCheckedTxId = null;
      inlineDrawerTxId = null;
      inlineEdit = null;
      inlineDrafts.clear();
      quickAdd = null;
    }
    if (lastAccountId !== scopeKey) {
      needsCategoryFilter = false;
      secInlineEdit = null;
      expandedSplits.clear();
      selectedTxIds.clear();
      lastCheckedTxId = null;
      inlineDrawerTxId = null;
      inlineEdit = null;
      inlineDrafts.clear();
      quickAdd = null;
    }
    lastBudgetId = budget.id;
    lastAccountId = scopeKey;

    const activePosition = selectedPositionId
      ? positions.find((p) => p.id === selectedPositionId) || null
      : null;
    const activeAssetGroup = selectedAssetId
      ? assets.find((a) => a.id === selectedAssetId) || null
      : null;
    const effectiveAccountId = activePosition?.accountId || selectedAccountId || '';
    const activeAccount = effectiveAccountId
      ? (accounts || []).find((a) => a.id === effectiveAccountId) || null
      : null;

    // Asset tag filter scope: reset when account changes or when a single position / asset group is selected.
    const filterAccountPositions = effectiveAccountId
      ? positions.filter((p) => p.accountId === effectiveAccountId && !p.hidden)
      : [];
    if (posFilterAccountId !== effectiveAccountId || activePosition || activeAssetGroup) {
      selectedPosIds.clear();
      posFilterAccountId = effectiveAccountId;
    }
    if (selectedPosIds.size > 0) {
      const validIds = new Set(filterAccountPositions.map((p) => p.id));
      for (const id of [...selectedPosIds]) {
        if (!validIds.has(id)) selectedPosIds.delete(id);
      }
    }
    const multiPosIds = (!activePosition && !activeAssetGroup && activeAccount && filterAccountPositions.length > 1 && selectedPosIds.size >= 2)
      ? [...selectedPosIds]
      : null;

    const tfToken = timeframe.mode === 'range' && isValidYM(timeframe.from) && isValidYM(timeframe.through)
      ? (timeframe.from === timeframe.through
          ? `month:${timeframe.from}`
          : `from:${timeframe.from} to:${timeframe.through}`)
      : '';
    const effectiveSearch = [
      tfToken,
      needsCategoryFilter ? 'is:needscategory' : '',
      ...searchChips.map(formatChipToken),
      searchQuery.trim(),
    ].filter(Boolean).join(' ');

    const offset = resetPagination ? 0 : loadedTransactions.length;
    const filterReq = {
      budgetId: budget.id,
      accountId: activePosition || activeAssetGroup ? '' : (selectedAccountId || ''),
      positionId: activePosition?.id || '',
      assetId: activeAssetGroup?.id || '',
      search: effectiveSearch,
      categoryId: categoryFilter,
      limit: PAGE_SIZE,
      offset,
    };
    try {
      const fetchMultiPos = async () => {
        if (resetPagination) multiPosLimit = PAGE_SIZE;
        else multiPosLimit += PAGE_SIZE;
        const parts = await Promise.all(multiPosIds.map((pid) => api.listTransactionsFiltered({
          ...filterReq,
          accountId: '',
          assetId: '',
          positionId: pid,
          limit: multiPosLimit,
          offset: 0,
        })));
        const byId = new Map();
        let returned = 0;
        let sumTotal = 0;
        let inflow = 0;
        let outflow = 0;
        const months = new Set();
        for (const part of parts) {
          const list = Array.isArray(part?.transactions) ? part.transactions : [];
          returned += list.length;
          for (const t of list) byId.set(t.id, t);
          sumTotal += Number(part?.totalCount || 0);
          inflow += Number(part?.totalInflow || 0);
          outflow += Number(part?.totalOutflow || 0);
          for (const m of (Array.isArray(part?.availableMonths) ? part.availableMonths : [])) months.add(m);
        }
        const dupCount = returned - byId.size;
        const merged = [...byId.values()].sort((a, b) => String(b.date || '').localeCompare(String(a.date || '')));
        return {
          transactions: merged,
          totalCount: Math.max(merged.length, sumTotal - dupCount),
          totalInflow: inflow,
          totalOutflow: outflow,
          currencyCode: parts[0]?.currencyCode || '',
          availableMonths: [...months].sort().reverse(),
        };
      };
      const [res, schedRes, needsCatRes] = await Promise.all([
        multiPosIds ? fetchMultiPos() : api.listTransactionsFiltered(filterReq),
        api.listScheduledTransactions(budget.id, effectiveAccountId).catch(() => []),
        api.listTransactionsFiltered({
          budgetId: budget.id,
          accountId: filterReq.accountId,
          positionId: filterReq.positionId,
          assetId: filterReq.assetId,
          search: 'is:needscategory',
          categoryId: '',
          limit: 1,
          offset: 0,
        }).catch(() => null),
      ]);
      if (stale()) return;
      const rawRows = Array.isArray(res?.transactions) ? res.transactions : [];
      const rows = needsCategoryFilter
        ? rawRows.filter((r) => txNeedsCategory(r, accounts, ctx.positions || []))
        : rawRows;
      if (resetPagination || multiPosIds) {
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
      const loadedNeedsCatCount = loadedTransactions.filter((r) => txNeedsCategory(r, accounts, ctx.positions || [])).length;
      if (needsCatRes && typeof needsCatRes.totalCount === 'number' && needsCatRes.totalCount > 0) {
        needsCategoryCount = needsCatRes.totalCount;
      } else {
        needsCategoryCount = loadedNeedsCatCount;
      }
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
    closeAssetTagPopover();
    closeActiveContextMenu();
    const prevScrollTop = container.scrollTop;
    const prevSchedScrollTop = container.querySelector('.scheduled-table-wrap')?.scrollTop || 0;
    const { budget, accounts, categoryGroups, fxRates, positions = [], assets = [], selectedPositionId, selectedAssetId } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const activePosition = selectedPositionId
      ? positions.find((p) => p.id === selectedPositionId) || null
      : null;
    const activeAssetGroup = selectedAssetId
      ? assets.find((a) => a.id === selectedAssetId) || null
      : null;
    const accountPositions = activeAccount
      ? positions.filter((p) => p.accountId === activeAccount.id && !p.hidden)
      : [];
    const assetGroupPositions = activeAssetGroup
      ? positions.filter((p) => p.assetId === activeAssetGroup.id && !p.hidden)
      : [];
    const isMultiPosAccount = Boolean(activeAccount && accountPositions.length > 1);
    const isSecurityRegister = Boolean(activePosition && activePosition.assetKind === 'security');
    const showAssetBadgeCol = Boolean((isMultiPosAccount && !activePosition) || activeAssetGroup);

    // Multi-position rollup KPIs (All or 2+ selected assets): base-currency totals across the active positions.
    const rollupPositions = (isMultiPosAccount && !activePosition)
      ? (selectedPosIds.size >= 2 ? accountPositions.filter((p) => selectedPosIds.has(p.id)) : accountPositions)
      : [];
    const showRollupKpis = rollupPositions.length > 0;
    const sumBaseMinor = (list) => list.reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0);
    const rollupTotalMinor = sumBaseMinor(rollupPositions);
    const rollupCashMinor = sumBaseMinor(rollupPositions.filter((p) => p.assetKind === 'cash'));
    const rollupHoldingsMinor = sumBaseMinor(rollupPositions.filter((p) => p.assetKind === 'security'));
    const rollupScopeLabel = selectedPosIds.size >= 2 ? `${rollupPositions.length} of ${accountPositions.length} assets` : `All ${accountPositions.length} assets`;
    const displayCcy = (activePosition
      ? (activePosition.quoteCurrency || activePosition.assetCode || baseCcy)
      : (activeAccount ? (activeAccount.currencyCode || baseCcy) : baseCcy)).toUpperCase();
    const totalsCcy = (listCurrencyCode || displayCcy).toUpperCase();

    let balance = 0;
    let cleared = 0;
    let uncleared = 0;
    if (activePosition && activePosition.assetKind === 'cash') {
      const dp = activePosition.precision ?? 2;
      balance = minorToMilliunits(activePosition.quantityScaled || 0, dp);
      cleared = minorToMilliunits(activePosition.clearedQuantityScaled || 0, dp);
      uncleared = minorToMilliunits(activePosition.unclearedQuantityScaled || 0, dp);
    } else if (activeAccount) {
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

    const hasMultiPosTx = !activeAccount && !activeAssetGroup && loadedTransactions.some((t) => (
      t.assetKind === 'security'
      || positions.filter((p) => !p.hidden && p.accountId === t.accountId).length > 1
    ));
    const showAssetCol = Boolean(!activePosition && (isMultiPosAccount || activeAssetGroup || hasMultiPosTx));
    registerShowAssetCol = showAssetCol && !isSecurityRegister;

    const quickAddHtml = quickAdd ? renderQuickAddRows(quickAdd, !activeAccount, baseCcy, ctx) : '';
    const selectedMatchIds = selectedTxIds.size > 0
      ? [...new Set(
          loadedTransactions
            .filter((t) => Boolean(t.matchedTxId) && (selectedTxIds.has(t.id) || selectedTxIds.has(t.matchedTxId)))
            .map((t) => t.id)
        )]
      : [];

    const renderSecurityRegisterRows = (txs) => {
      if (!txs.length) {
        return `
          <tr>
            <td colspan="9" class="table-empty-cell" data-testid="register-empty-row">
              ${hasFilters
                ? 'No transactions match the current filters.'
                : `No ${escapeHtml(activePosition.assetCode)} transactions yet. Click <strong>+ Add a new transaction</strong> or <strong>Trade / Convert</strong>.`}
            </td>
          </tr>
        `;
      }
      const sorted = sortRegisterTransactions(txs, sortState);
      return sorted.map((tx) => {
        const isSelected = selectedTxIds.has(tx.id);
        const txFlagNorm = normalizeTxFlag(tx.flag);
        const clearedState = tx.cleared || 'Uncleared';
        const clearedClass = clearedState === 'Reconciled' ? 'clr-reconciled' : (clearedState === 'Cleared' ? 'clr-cleared' : 'clr-uncleared');
        const clearedContent = clearedState === 'Reconciled'
          ? '<svg class="clr-lock-svg" width="11" height="11" viewBox="0 0 16 16" fill="none" aria-hidden="true"><rect x="3" y="7" width="10" height="7" rx="1.5" stroke="currentColor" stroke-width="1.6"/><path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg>'
          : (clearedState === 'Cleared' ? 'C' : 'U');
        const prec = tx.assetPrecision ?? activePosition.precision ?? 4;
        const scale = Math.pow(10, prec);
        const qtyScaled = Number(tx.quantityScaled || 0);
        const unitsText = formatScaledUnits(qtyScaled, prec);
        const priceMicros = Number(tx.unitPriceMicros || 0);
        const priceText = priceMicros > 0 ? formatPriceMicros(priceMicros, displayCcy) : '—';
        let valText = '—';
        if (qtyScaled === 0 && Number(tx.baseAmountMinor || 0) !== 0) {
          valText = formatMinorToBase(tx.baseAmountMinor, baseCcy);
        } else if (qtyScaled !== 0 && priceMicros > 0) {
          const valFloat = (qtyScaled / scale) * (priceMicros / 1e6);
          valText = formatMoney(Math.round(valFloat * 1000), displayCcy);
        } else if (Number(tx.baseAmountMinor || 0) !== 0) {
          valText = formatMinorToBase(tx.baseAmountMinor, baseCcy);
        }
        const isTransfer = Boolean(tx.transferAccountId || tx.transferPositionId);
        if (secInlineEdit && secInlineEdit.txId === tx.id) {
          const se = secInlineEdit;
          const isRevalRow = qtyScaled === 0 && Number(tx.baseAmountMinor || 0) !== 0;
          const numDis = isRevalRow ? 'disabled' : '';
          const seCleared = se.cleared || 'Uncleared';
          const seClearedClass = seCleared === 'Reconciled' ? 'clr-reconciled' : (seCleared === 'Cleared' ? 'clr-cleared' : 'clr-uncleared');
          const seClearedContent = seCleared === 'Reconciled' ? RECONCILED_LOCK_SVG : (seCleared === 'Cleared' ? 'C' : 'U');
          return `
            <tr class="tx-row tx-row-editing tx-sec-row tx-sec-row-editing" data-tx-id="${escapeAttr(tx.id)}" data-testid="tx-row-${escapeAttr(tx.id)}">
              <td class="col-select">
                <input type="checkbox" class="tx-select-cb" data-select-tx="${escapeAttr(tx.id)}" data-testid="tx-select-${escapeAttr(tx.id)}" ${isSelected ? 'checked' : ''} />
              </td>
              <td class="col-flag">
                <button type="button" class="tx-flag-btn ${txFlagNorm ? 'is-flagged' : ''}" data-tx-flag="${escapeAttr(tx.id)}" data-flag="${escapeAttr(txFlagNorm)}" data-testid="tx-flag-${escapeAttr(tx.id)}">${renderFlagIconSvg(txFlagNorm)}</button>
              </td>
              <td class="col-date">
                <input type="date" class="input input-sm mono-text ie-input" data-sec-ie="date" data-testid="sec-ie-date" aria-label="Date" value="${escapeAttr(se.date)}" />
              </td>
              <td class="col-payee">
                <input type="text" class="input input-sm ie-input" data-sec-ie="payee" data-testid="sec-ie-payee" aria-label="Payee" value="${escapeAttr(se.payeeName)}" ${isTransfer ? 'disabled title="Linked transfer"' : ''} />
              </td>
              <td class="col-num">
                <input type="text" inputmode="decimal" class="input input-sm mono-num ie-input ie-amount-input" data-sec-ie="units" data-testid="sec-ie-units" aria-label="Units" value="${escapeAttr(se.unitsStr)}" ${numDis} />
              </td>
              <td class="col-num">
                <input type="text" inputmode="decimal" class="input input-sm mono-num ie-input ie-amount-input" data-sec-ie="price" data-testid="sec-ie-price" aria-label="Unit price" value="${escapeAttr(se.priceStr)}" ${numDis} />
              </td>
              <td class="col-num col-amount">
                <input type="text" inputmode="decimal" class="input input-sm mono-num ie-input ie-amount-input" data-sec-ie="value" data-testid="sec-ie-value" aria-label="Value" value="${escapeAttr(se.valueStr)}" ${numDis} />
              </td>
              <td class="col-memo">
                <input type="text" class="input input-sm ie-input" data-sec-ie="memo" data-testid="sec-ie-memo" aria-label="Memo" value="${escapeAttr(se.memo)}" />
              </td>
              <td class="col-cleared">
                <button type="button" class="cleared-chip ${seClearedClass}" data-sec-ie-cleared data-testid="sec-ie-cleared" aria-label="${escapeAttr(seCleared)}" title="Status: ${escapeAttr(seCleared)}. Click to cycle U → C → Reconciled.">${seClearedContent}</button>
              </td>
            </tr>
            <tr class="tx-inline-drawer-row tx-inline-edit-bar-row tx-sec-ie-actions" data-testid="tx-inline-drawer-${escapeAttr(tx.id)}">
              <td colspan="9">
                <div class="ie-action-bar-wrap">
                  <div class="ie-action-bar">
                    <div class="ie-action-bar-left">
                      <span class="inline-error ${se.error ? '' : 'hidden'}" id="sec-ie-error" data-testid="sec-ie-error">${escapeHtml(se.error || '')}</span>
                    </div>
                    <div class="ie-action-bar-right">
                      <button type="button" class="btn btn-primary btn-sm" data-sec-ie-save data-testid="sec-ie-save-btn" ${se.saving ? 'disabled' : ''}>${se.saving ? 'Saving…' : 'Save'}</button>
                      <button type="button" class="btn btn-ghost btn-sm" data-sec-ie-cancel data-testid="sec-ie-cancel-btn">Cancel</button>
                    </div>
                  </div>
                </div>
              </td>
            </tr>
          `;
        }
        return `
          <tr class="tx-row tx-row-clickable tx-sec-row ${isSelected ? 'tx-row-selected' : ''}" data-tx-id="${escapeAttr(tx.id)}" data-testid="tx-row-${escapeAttr(tx.id)}" title="Click to edit">
            <td class="col-select">
              <input type="checkbox" class="tx-select-cb" data-select-tx="${escapeAttr(tx.id)}" data-testid="tx-select-${escapeAttr(tx.id)}" ${isSelected ? 'checked' : ''} />
            </td>
            <td class="col-flag">
              <button type="button" class="tx-flag-btn ${txFlagNorm ? 'is-flagged' : ''}" data-tx-flag="${escapeAttr(tx.id)}" data-flag="${escapeAttr(txFlagNorm)}" data-testid="tx-flag-${escapeAttr(tx.id)}">${renderFlagIconSvg(txFlagNorm)}</button>
            </td>
            <td class="col-date mono-text tabular-num">${escapeHtml(tx.date)}</td>
            <td class="col-payee">
              <div class="payee-cell">
                ${isTransfer ? '<span class="transfer-arrow" title="Transfer"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4"><path d="M17 3l4 4-4 4"/><path d="M21 7H3"/><path d="M7 21l-4-4 4-4"/><path d="M3 17h18"/></svg></span>' : ''}
                <span class="payee-cell-text">${escapeHtml(tx.payeeName || '—')}</span>
              </div>
            </td>
            <td class="col-num tabular-num ${qtyScaled > 0 ? 'text-emerald' : (qtyScaled < 0 ? 'text-red' : 'text-muted')}" data-sec-col="units">${qtyScaled > 0 ? '+' : ''}${escapeHtml(unitsText)}</td>
            <td class="col-num tabular-num text-muted" data-sec-col="price">${escapeHtml(priceText)}</td>
            <td class="col-num col-amount tabular-num" data-testid="sec-tx-value-${escapeAttr(tx.id)}">${escapeHtml(valText)}</td>
            <td class="col-memo" title="${escapeAttr(tx.memo || '')}">${escapeHtml(tx.memo || '')}</td>
            <td class="col-cleared">
              <button type="button" class="cleared-chip ${clearedClass}" data-toggle-cleared="${escapeAttr(tx.id)}" data-cleared-state="${escapeAttr(clearedState)}" data-testid="tx-cleared-${escapeAttr(tx.id)}">${clearedContent}</button>
            </td>
          </tr>
        `;
      }).join('');
    };

    const rowsHtml = isSecurityRegister
      ? renderSecurityRegisterRows(loadedTransactions)
      : (loadedTransactions.length > 0
          ? buildOrderedRegisterRowsHtml(loadedTransactions, displayCcy, !activeAccount || Boolean(activeAssetGroup), baseCcy, ctx)
          : (quickAdd ? '' : `
            <tr>
              <td colspan="${regColSpan(!activeAccount || Boolean(activeAssetGroup))}" class="table-empty-cell" data-testid="register-empty-row">
                ${hasFilters
                  ? 'No transactions match the current filters.'
                  : 'No transactions in this ledger yet. Click <strong>+ Add a new transaction</strong> below to record one.'}
              </td>
            </tr>
          `));

    const positionPillsHtml = isMultiPosAccount ? (() => {
      const chipPositions = activePosition
        ? [activePosition]
        : accountPositions.filter((p) => selectedPosIds.has(p.id));
      return `
      <div class="asset-tag-filter" data-testid="asset-tag-filter">
        <div class="asset-tag-box" data-asset-tag-box>
          ${chipPositions.map((p) => `
            <span class="asset-tag-chip" data-testid="asset-tag-chip-${escapeAttr(p.assetCode)}">
              <span class="asset-tag-chip-code">${escapeHtml(p.assetCode)}</span>
              <button type="button" class="asset-tag-chip-x" data-asset-tag-remove="${escapeAttr(p.id)}" data-testid="asset-tag-remove-${escapeAttr(p.assetCode)}" aria-label="Remove ${escapeAttr(p.assetCode)}">×</button>
            </span>
          `).join('')}
          <input
            type="text"
            id="asset-tag-input"
            class="asset-tag-input"
            data-testid="asset-tag-input"
            autocomplete="off"
            spellcheck="false"
            aria-label="Filter by asset"
            placeholder="${chipPositions.length > 0 ? 'Add asset…' : `All assets (${accountPositions.length}) — type to filter…`}"
          />
        </div>
        ${chipPositions.length > 0 ? '<button type="button" class="btn btn-ghost btn-xs" id="asset-tag-clear" data-testid="asset-tag-clear">Clear</button>' : ''}
      </div>
    `;
    })() : (activeAssetGroup && assetGroupPositions.length > 0 ? `
      <div class="pos-filter-pills" data-testid="pos-filter-pills">
        <button type="button" class="pos-pill active" data-pos-pill="asset-all" data-testid="pos-pill-all">All ${escapeHtml(activeAssetGroup.code)} (${assetGroupPositions.length})</button>
        ${assetGroupPositions.map((p) => `
          <button type="button" class="pos-pill" data-pos-pill="${escapeAttr(p.id)}" data-testid="pos-pill-${escapeAttr(p.accountId)}">
            <span>${escapeHtml(p.accountName)}</span>
            <span class="pos-pill-bal tabular-num">${escapeHtml(formatScaledUnits(p.quantityScaled, p.precision))}</span>
          </button>
        `).join('')}
      </div>
    ` : '');

    const titleText = activePosition
      ? `${activePosition.accountName} · ${activePosition.assetCode}`
      : (activeAssetGroup
          ? `${activeAssetGroup.kind === 'cash' ? 'CASH · ' : ''}${activeAssetGroup.code} · ${activeAssetGroup.name}`
          : (activeAccount ? activeAccount.name : 'All Accounts'));

    const hasMore = loadedTransactions.length < totalCount;
    const showBaseApprox = Boolean(activeAccount && !isSecurityRegister && displayCcy !== baseCcy && typeof activeAccount.balanceInBase === 'number');
    const scheduledPanelHtml = scheduledOpen
      ? renderScheduledPanelHtml({
          scheduledList: scheduledTransactions,
          showAccountCol: !activeAccount,
          baseCcy,
          accounts: accounts || [],
        })
      : '';

    const kpiStripHtml = showRollupKpis ? `
      <section class="kpi-strip kpi-strip-4" data-testid="accounts-kpi-strip">
        <div class="kpi-cell kpi-cell-hero">
          <div class="kpi-label">TOTAL VALUE (${escapeHtml(baseCcy)})</div>
          <div class="kpi-value tabular-num ${rollupTotalMinor < 0 ? 'kpi-value-red' : 'kpi-value-ink'}" data-testid="register-balance">${escapeHtml(formatMinorToBase(rollupTotalMinor, baseCcy))}</div>
          <div class="kpi-sub">${escapeHtml(rollupScopeLabel)} · Market value</div>
        </div>
        <div class="kpi-cell">
          <div class="kpi-label">CASH (${escapeHtml(baseCcy)})</div>
          <div class="kpi-value tabular-num" data-testid="register-rollup-cash">${escapeHtml(formatMinorToBase(rollupCashMinor, baseCcy))}</div>
          <div class="kpi-sub">${formatCount(rollupPositions.filter((p) => p.assetKind === 'cash').length)} cash position${rollupPositions.filter((p) => p.assetKind === 'cash').length === 1 ? '' : 's'}</div>
        </div>
        <div class="kpi-cell">
          <div class="kpi-label">HOLDINGS (${escapeHtml(baseCcy)})</div>
          <div class="kpi-value tabular-num" data-testid="register-rollup-holdings">${escapeHtml(formatMinorToBase(rollupHoldingsMinor, baseCcy))}</div>
          <div class="kpi-sub">${formatCount(rollupPositions.filter((p) => p.assetKind === 'security').length)} holding${rollupPositions.filter((p) => p.assetKind === 'security').length === 1 ? '' : 's'}</div>
        </div>
        <div class="kpi-cell">
          <div class="kpi-label">MATCHING TRANSACTIONS</div>
          <div class="kpi-value tabular-num" data-testid="register-tx-count">${formatCount(totalCount)}</div>
          <div class="kpi-sub">${escapeHtml(rollupScopeLabel)}</div>
        </div>
      </section>
    ` : isSecurityRegister ? `
      <section class="kpi-strip kpi-strip-4" data-testid="accounts-kpi-strip">
        <div class="kpi-cell kpi-cell-hero">
          <div class="kpi-label">TOTAL UNITS (${escapeHtml(activePosition.assetCode)})</div>
          <div class="kpi-value tabular-num" data-testid="register-balance">${escapeHtml(formatScaledUnits(activePosition.quantityScaled, activePosition.precision))}</div>
          <div class="kpi-sub">Cleared ${escapeHtml(formatScaledUnits(activePosition.clearedQuantityScaled, activePosition.precision))} · Uncleared ${escapeHtml(formatScaledUnits(activePosition.unclearedQuantityScaled, activePosition.precision))}</div>
        </div>
        <div class="kpi-cell">
          <div class="kpi-label">UNIT PRICE (${escapeHtml(displayCcy)})</div>
          <div class="kpi-value tabular-num" data-testid="register-unit-price">${escapeHtml(formatPriceMicros(activePosition.unitPriceMicros, displayCcy))}</div>
          <div class="kpi-sub">${activePosition.onBudget ? 'On-Budget (Frozen Book)' : 'Off-Budget Tracking'}</div>
        </div>
        <div class="kpi-cell">
          <div class="kpi-label">MARKET VALUE (${escapeHtml(baseCcy)})</div>
          <div class="kpi-value tabular-num" data-testid="register-market-value">${escapeHtml(formatMinorToBase(activePosition.marketValueBaseMinor, baseCcy))}</div>
          <div class="kpi-sub">Live portfolio valuation</div>
        </div>
        <div class="kpi-cell">
          <div class="kpi-label">BOOK VALUE (${escapeHtml(baseCcy)})</div>
          <div class="kpi-value tabular-num" data-testid="register-book-value">${escapeHtml(formatMinorToBase(activePosition.bookValueBaseMinor, baseCcy))}</div>
          <div class="kpi-sub">${formatCount(totalCount)} transaction${totalCount === 1 ? '' : 's'}</div>
        </div>
      </section>
    ` : `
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
    `;

    container.innerHTML = `
      <div class="view-page register-page" data-testid="accounts-view">
        <header class="view-header">
          <div class="view-header-left">
            <div class="view-title-row">
              <h1 class="view-title" data-testid="register-account-title">
                ${escapeHtml(titleText)}
              </h1>
              ${activePosition ? `
                <span class="currency-badge" data-testid="register-account-currency">${escapeHtml(activePosition.assetCode)}</span>
                <span class="swiss-tag ${activePosition.onBudget ? 'swiss-tag-emerald' : ''}">${activePosition.onBudget ? 'ON-BUDGET' : 'OFF-BUDGET'}</span>
                ${activePosition.inAllocation ? '<span class="swiss-tag">IN ALLOCATION</span>' : ''}
              ` : (activeAccount ? `
                <span class="currency-badge" data-testid="register-account-currency">${escapeHtml(displayCcy)}</span>
                <span class="swiss-tag">${escapeHtml(accountTypeLabel(activeAccount.accountType))}</span>
                <span class="swiss-tag ${activeAccount.onBudget ? 'swiss-tag-emerald' : ''}">
                  ${activeAccount.onBudget ? 'ON-BUDGET' : 'TRACKING'}
                </span>
                ${activeAccount.hasMarketValue ? `<span class="swiss-pill swiss-pill-emerald tabular-num" data-testid="register-market-value-badge" title="Live holdings market value (Register KPIs below remain pure ledger Cleared + Uncleared)">MV · ${escapeHtml(formatMoney(activeAccount.marketValue, displayCcy))}</span>` : ''}
                ${activeAccount.hidden ? '<span class="swiss-tag">CLOSED</span>' : ''}
              ` : `
                <span class="currency-badge-outline">BASE · ${escapeHtml(baseCcy)}</span>
                <span class="swiss-tag">${activeAssetGroup ? `${assetGroupPositions.length} POSITIONS` : `${(accounts || []).length} ACCOUNTS`}</span>
              `)}
            </div>
          </div>

          <div class="view-header-actions">
            ${(needsCategoryCount > 0 || needsCategoryFilter) && !isSecurityRegister ? `
              <div class="tx-needs-cat-banner ${needsCategoryFilter ? 'is-active' : ''}" data-testid="needs-cat-banner">
                <span class="tx-needs-cat-icon" aria-hidden="true">ⓘ</span>
                <span class="tx-needs-cat-text">
                  <strong>${formatCount(needsCategoryCount)}</strong> transaction${needsCategoryCount === 1 ? '' : 's'} need${needsCategoryCount === 1 ? 's' : ''} a category
                </span>
                <button
                  type="button"
                  class="tx-needs-cat-toggle-btn"
                  id="needs-cat-filter-btn"
                  data-testid="needs-cat-filter-btn"
                  aria-pressed="${needsCategoryFilter ? 'true' : 'false'}"
                >${needsCategoryFilter ? 'Showing · Clear' : 'Show'}</button>
              </div>
            ` : ''}
            ${activeAccount ? `
              <button type="button" class="btn btn-secondary btn-sm" id="add-position-btn" data-testid="add-position-btn">+ Add Asset</button>
              ${positions.length >= 2 ? `<button type="button" class="btn btn-secondary btn-sm" id="trade-convert-btn" data-testid="trade-convert-btn">Trade / Convert</button>` : ''}
              ${activePosition && activePosition.onBudget && activePosition.assetKind !== 'cash' ? `<button type="button" class="btn btn-secondary btn-sm" id="revalue-market-btn" data-testid="revalue-market-btn">Revalue to Market</button>` : ''}
              <button type="button" class="btn btn-reconcile btn-sm" id="reconcile-active-account-btn" data-testid="reconcile-account-btn">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/><path d="m9 12 2 2 4-4"/></svg>
                <span>Reconcile</span>
              </button>
              <button type="button" class="btn btn-secondary btn-sm btn-icon-only" id="edit-active-account-btn" data-testid="edit-account-btn" title="${activePosition ? 'Edit Asset' : 'Edit Account'}" aria-label="${activePosition ? 'Edit Asset' : 'Edit Account'}">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 20h9"/><path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z"/></svg>
              </button>
            ` : ''}
          </div>
        </header>

        ${positionPillsHtml}

        <!-- Summary Strip -->
        ${kpiStripHtml}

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
              <button type="button" class="btn btn-secondary btn-sm" id="bulk-flag-btn" data-testid="bulk-flag-btn">Flag ▾</button>
              ${selectedMatchIds.length > 0 ? `
                <button type="button" class="btn btn-primary btn-xs" id="bulk-approve-matches-btn" data-testid="bulk-approve-matches-btn">Approve Merges (${selectedMatchIds.length})</button>
                <button type="button" class="btn btn-ghost btn-xs" id="bulk-reject-matches-btn" data-testid="bulk-reject-matches-btn">Keep Separate (${selectedMatchIds.length})</button>
              ` : ''}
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
              ${isSecurityRegister ? `
                <tr>
                  <th class="col-select">
                    <input type="checkbox" id="tx-select-all" class="tx-select-cb" data-testid="tx-select-all" aria-label="Select all loaded transactions" ${loadedTransactions.length > 0 && selectedTxIds.size === loadedTransactions.length ? 'checked' : ''} />
                  </th>
                  <th class="col-flag th-sortable ${sortState.key === 'flag' ? 'is-sorted' : ''}" data-sort-col="flag" data-testid="sort-col-flag" title="Sort by Flag">${renderFlagIconSvg('', 12)}<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'flag' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-date th-sortable ${sortState.key === 'date' ? 'is-sorted' : ''}" data-col-key="date" data-sort-col="date" data-testid="sort-col-date">DATE<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'date' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-payee th-sortable ${sortState.key === 'payee' ? 'is-sorted' : ''}" data-col-key="payee" data-sort-col="payee" data-testid="sort-col-payee">PAYEE<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'payee' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-num th-sortable ${sortState.key === 'units' ? 'is-sorted' : ''}" data-sort-col="units" data-testid="sort-col-units">UNITS (${escapeHtml(activePosition.assetCode)})<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'units' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-num th-sortable ${sortState.key === 'unitPrice' ? 'is-sorted' : ''}" data-sort-col="unitPrice" data-testid="sort-col-unitPrice">UNIT PRICE<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'unitPrice' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-num col-amount th-sortable ${sortState.key === 'value' ? 'is-sorted' : ''}" data-sort-col="value" data-testid="sort-col-value">VALUE (${escapeHtml(displayCcy)})<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'value' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-memo">MEMO</th>
                  <th class="col-cleared th-sortable ${sortState.key === 'cleared' ? 'is-sorted' : ''}" data-sort-col="cleared" data-testid="sort-col-cleared">CLR<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'cleared' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                </tr>
              ` : `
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
                  <th class="col-flag th-sortable ${sortState.key === 'flag' ? 'is-sorted' : ''}" data-sort-col="flag" data-testid="sort-col-flag" aria-sort="${sortState.key === 'flag' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}" title="Sort by Flag">${renderFlagIconSvg('', 12)}<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'flag' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                  <th class="col-date th-sortable ${sortState.key === 'date' ? 'is-sorted' : ''}" data-col-key="date" data-sort-col="date" data-testid="sort-col-date" aria-sort="${sortState.key === 'date' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.date ? ` style="width: ${colWidths.date}px;"` : ''}>DATE<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'date' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('date', 'Date')}</th>
                  ${registerShowAssetCol ? `<th class="col-asset th-sortable ${sortState.key === 'asset' ? 'is-sorted' : ''}" data-col-key="asset" data-sort-col="asset" data-testid="sort-col-asset" aria-sort="${sortState.key === 'asset' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.asset ? ` style="width: ${colWidths.asset}px;"` : ''}>ASSET<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'asset' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('asset', 'Asset')}</th>` : ''}
                  ${(!activeAccount || Boolean(activeAssetGroup)) ? `<th class="col-account th-sortable ${sortState.key === 'account' ? 'is-sorted' : ''}" data-col-key="account" data-sort-col="account" data-testid="sort-col-account" aria-sort="${sortState.key === 'account' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.account ? ` style="width: ${colWidths.account}px;"` : ''}>ACCOUNT<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'account' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('account', 'Account')}</th>` : ''}
                  <th class="col-payee th-sortable ${sortState.key === 'payee' ? 'is-sorted' : ''}" data-col-key="payee" data-sort-col="payee" data-testid="sort-col-payee" aria-sort="${sortState.key === 'payee' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.payee ? ` style="width: ${colWidths.payee}px;"` : ''}>PAYEE<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'payee' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('payee', 'Payee')}</th>
                  <th class="col-category th-sortable ${sortState.key === 'category' ? 'is-sorted' : ''}" data-col-key="category" data-sort-col="category" data-testid="sort-col-category" aria-sort="${sortState.key === 'category' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.category ? ` style="width: ${colWidths.category}px;"` : ''}>CATEGORY<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'category' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('category', 'Category')}</th>
                  <th class="col-memo th-sortable ${sortState.key === 'memo' ? 'is-sorted' : ''}" data-col-key="memo" data-sort-col="memo" data-testid="sort-col-memo" aria-sort="${sortState.key === 'memo' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.memo ? ` style="width: ${colWidths.memo}px;"` : ''}>MEMO<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'memo' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('memo', 'Memo')}</th>
                  <th class="col-num col-amount th-sortable ${sortState.key === 'amount' ? 'is-sorted' : ''}" data-col-key="amount" data-sort-col="amount" data-testid="sort-col-amount" aria-sort="${sortState.key === 'amount' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}"${colWidths.amount ? ` style="width: ${colWidths.amount}px;"` : ''}>${showAssetBadgeCol ? 'AMOUNT / UNITS' : (activeAccount && !activeAssetGroup ? `AMOUNT (${escapeHtml(displayCcy)})` : 'AMOUNT (NATIVE)')}<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'amount' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span>${registerColResizeHandleHtml('amount', 'Amount')}</th>
                  <th class="col-cleared th-sortable ${sortState.key === 'cleared' ? 'is-sorted' : ''}" data-sort-col="cleared" data-testid="sort-col-cleared" aria-sort="${sortState.key === 'cleared' ? (sortState.dir === 'asc' ? 'ascending' : 'descending') : 'none'}">CLR<span class="th-sort-ind" aria-hidden="true">${sortState.key === 'cleared' ? (sortState.dir === 'asc' ? '▲' : '▼') : ''}</span></th>
                </tr>
              `}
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

        <!-- Sticky Bottom Dock: Upward-Expanding Scheduled Drawer + Register Bottom Bar -->
        <div class="register-bottom-dock" data-testid="register-bottom-dock">
          ${scheduledPanelHtml}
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
            ${showRollupKpis ? `
              <span class="eq-term">
                <span class="eq-label">CASH</span>
                <span class="eq-val">${escapeHtml(formatMinorToBase(rollupCashMinor, baseCcy))}</span>
              </span>
              <span class="eq-op">+</span>
              <span class="eq-term">
                <span class="eq-label">HOLDINGS</span>
                <span class="eq-val">${escapeHtml(formatMinorToBase(rollupHoldingsMinor, baseCcy))}</span>
              </span>
              <span class="eq-op">=</span>
              <span class="eq-term eq-term-total">
                <span class="eq-label">TOTAL</span>
                <span class="eq-val ${rollupTotalMinor < 0 ? 'text-red' : ''}">${escapeHtml(formatMinorToBase(rollupTotalMinor, baseCcy))}</span>
              </span>
            ` : isSecurityRegister ? `
              <span class="eq-term">
                <span class="eq-label">CLEARED</span>
                <span class="eq-val">${escapeHtml(formatScaledUnits(activePosition.clearedQuantityScaled, activePosition.precision))}</span>
              </span>
              <span class="eq-op">+</span>
              <span class="eq-term">
                <span class="eq-label">UNCLEARED</span>
                <span class="eq-val ${Number(activePosition.unclearedQuantityScaled || 0) !== 0 ? 'text-amber' : 'text-muted'}">${escapeHtml(formatScaledUnits(activePosition.unclearedQuantityScaled, activePosition.precision))}</span>
              </span>
              <span class="eq-op">=</span>
              <span class="eq-term eq-term-total">
                <span class="eq-label">WORKING</span>
                <span class="eq-val">${escapeHtml(formatScaledUnits(activePosition.quantityScaled, activePosition.precision))} ${escapeHtml(activePosition.assetCode)}</span>
              </span>
            ` : `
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
            `}
          </div>
        </footer>
        </div>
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
    const colSpan = regColSpan(showAccountCol);

    const srcAcc = accountsList.find((a) => a.id === qa.accountId) || accountsList[0] || null;
    const qaActivePos = ctx.selectedPositionId
      ? (ctx.positions || []).find((p) => p.id === ctx.selectedPositionId) || null
      : null;
    const activeCashPosId = (qaActivePos && qaActivePos.assetKind === 'cash' && qa.accountId === qaActivePos.accountId)
      ? qaActivePos.id
      : '';
    const srcCcy = (srcAcc?.currencyCode || baseCcy).toUpperCase();
    const isTransfer = qa.mode === 'transfer';
    const dstAcc = isTransfer ? accountsList.find((a) => a.id === qa.transferAccountId) : null;
    const dstCcy = (dstAcc?.currencyCode || srcCcy).toUpperCase();
    const isCrossCcy = isTransfer && Boolean(srcAcc) && Boolean(dstAcc) && srcAcc.id !== dstAcc.id && srcCcy !== dstCcy;
    const transferNeedsCat = isTransfer && transferNeedsCategoryByScope(ctx.positions, activeCashPosId, srcAcc, '', dstAcc);

    const activeAccounts = accountsList.filter((a) => !a.hidden || a.id === qa.accountId);
    const accOpts = activeAccounts
      .map((a) => `<option value="${escapeAttr(a.id)}" ${qa.accountId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml((a.currencyCode || baseCcy).toUpperCase())})</option>`)
      .join('');

    const transferOpts = accountsList
      .filter((a) => a.id !== qa.accountId && (!a.hidden || a.id === qa.transferAccountId))
      .map((a) => `<option value="${escapeAttr(a.id)}" ${qa.transferAccountId === a.id ? 'selected' : ''}>⇄ ${escapeHtml(a.name)} (${escapeHtml((a.currencyCode || baseCcy).toUpperCase())})</option>`)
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
        <select class="select select-sm qa-input" id="qa-category-select" data-enter-advance="1" data-testid="qa-category-select" aria-label="Category">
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
        <td class="col-flag"></td>
        <td class="col-date">
          <input type="date" class="input input-sm mono-text qa-input" id="qa-date-input" value="${escapeAttr(qa.date)}" data-testid="qa-date-input" aria-label="Transaction date" />
        </td>
        ${registerShowAssetCol ? '<td class="col-asset"></td>' : ''}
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

  function renderMatchActionRowHtml(importedTx, showAccountCol) {
    const colSpan = regColSpan(showAccountCol);
    return `
      <tr class="tx-match-action-row tx-match-pair-bottom" data-match-imported-id="${escapeAttr(importedTx.id)}" data-testid="tx-match-actions-${escapeAttr(importedTx.id)}">
        <td colspan="${colSpan}">
          <div class="tx-match-action-inner">
            <div class="tx-match-action-left">
              <span class="swiss-tag tx-match-badge">IMPORT MATCH</span>
            </div>
            <div class="tx-match-action-btns">
              <button
                type="button"
                class="btn btn-secondary btn-xs"
                data-reject-match="${escapeAttr(importedTx.id)}"
                data-testid="tx-reject-match-${escapeAttr(importedTx.id)}"
              >Keep Separate</button>
              <button
                type="button"
                class="btn btn-primary btn-xs"
                data-approve-match="${escapeAttr(importedTx.id)}"
                data-testid="tx-approve-match-${escapeAttr(importedTx.id)}"
              >Approve Merge</button>
            </div>
          </div>
        </td>
      </tr>
    `;
  }

  function buildOrderedRegisterRowsHtml(txs, displayCcy, showAccountCol, baseCcy, ctx) {
    const sortedTxs = sortRegisterTransactions(txs, sortState);
    const byId = new Map();
    const matchesByTarget = new Map();
    for (const tx of sortedTxs) {
      byId.set(tx.id, tx);
    }
    for (const tx of sortedTxs) {
      const targetId = tx.matchedTxId || '';
      if (targetId && byId.has(targetId) && targetId !== tx.id) {
        if (!matchesByTarget.has(targetId)) matchesByTarget.set(targetId, []);
        matchesByTarget.get(targetId).push(tx);
      }
    }

    const emitted = new Set();
    const parts = [];

    const emitPairedGroup = (targetTx, candidates) => {
      emitted.add(targetTx.id);
      for (const c of candidates) emitted.add(c.id);
      parts.push(renderTxRow(targetTx, displayCcy, showAccountCol, baseCcy, ctx, {
        extraRowClass: 'tx-match-pair-top',
        matchRole: 'existing',
      }));
      for (const cand of candidates) {
        parts.push(renderTxRow(cand, displayCcy, showAccountCol, baseCcy, ctx, {
          extraRowClass: 'tx-match-pair-mid',
          matchRole: 'candidate',
        }));
        parts.push(renderMatchActionRowHtml(cand, showAccountCol));
      }
    };

    for (const tx of sortedTxs) {
      if (emitted.has(tx.id)) continue;
      const targetId = tx.matchedTxId || '';
      if (targetId && byId.has(targetId) && targetId !== tx.id) {
        const targetTx = byId.get(targetId);
        if (!emitted.has(targetTx.id)) {
          emitPairedGroup(targetTx, matchesByTarget.get(targetId) || [tx]);
          continue;
        }
      }
      if (matchesByTarget.has(tx.id)) {
        emitPairedGroup(tx, matchesByTarget.get(tx.id));
        continue;
      }
      if (targetId) {
        emitted.add(tx.id);
        parts.push(renderTxRow(tx, displayCcy, showAccountCol, baseCcy, ctx, {
          extraRowClass: 'tx-match-pair-top',
          matchRole: 'candidate',
        }));
        parts.push(renderMatchActionRowHtml(tx, showAccountCol));
        continue;
      }
      emitted.add(tx.id);
      parts.push(renderTxRow(tx, displayCcy, showAccountCol, baseCcy, ctx));
    }

    return parts.join('');
  }

  function renderTxRow(tx, displayCcy, showAccountCol, baseCcy, ctx, matchOpts = null) {
    const accountsList = ctx.accounts || [];
    const rowCcy = (tx.accountCurrency || displayCcy || baseCcy).toUpperCase();
    const effectiveSignVal = tx.assetKind === 'security'
      ? (Number(tx.quantityScaled || 0) || Number(tx.baseAmountMinor || 0))
      : Number(tx.amount || 0);
    const isOutflow = effectiveSignVal < 0;
    const isInflow = effectiveSignVal > 0;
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

    const needsCategory = txNeedsCategory(tx, accountsList, ctx.positions || []);
    const hasAssignedCategory = Boolean(tx.categoryId && tx.categoryName);
    const catDisplay = hasSplits
      ? `<button type="button" class="split-toggle-btn" data-toggle-split="${escapeAttr(tx.id)}">
           ${isSplitExpanded ? '▾' : '▸'} Split (${tx.subTransactions.length})
         </button>`
      : (hasAssignedCategory
          ? `<span class="cat-badge">${escapeHtml(tx.categoryName)}</span>`
          : (needsCategory
              ? `<button type="button" class="tx-needs-cat-pill" data-needs-cat-edit="${escapeAttr(tx.id)}" data-testid="tx-needs-cat-pill-${escapeAttr(tx.id)}" title="Click to assign a budget category inline"><span aria-hidden="true">ⓘ</span> This needs a category</button>${fxTag}`
              : (isTransfer
                  ? `${fxTag}`
                  : '<span class="text-muted">—</span>')));

    const txPosCount = (ctx.positions || []).filter((p) => !p.hidden && p.accountId === tx.accountId).length;
    const isCombinedMultiPosRow = !ctx.selectedPositionId && (txPosCount > 1 || Boolean(ctx.selectedAssetId));
    const txAssetCode = (tx.assetCode || rowCcy || '').toUpperCase();
    let amountFormatted = '';
    if (tx.assetKind === 'security') {
      const qtyScaled = Number(tx.quantityScaled || 0);
      if (qtyScaled === 0 && Number(tx.baseAmountMinor || 0) !== 0) {
        amountFormatted = formatMinorToBase(tx.baseAmountMinor, baseCcy);
      } else {
        const uStr = formatScaledUnits(qtyScaled, tx.assetPrecision ?? 4);
        amountFormatted = `${qtyScaled > 0 ? '+' : ''}${uStr} ${txAssetCode}`;
      }
    } else {
      amountFormatted = formatMoney(tx.amount, txAssetCode || rowCcy, {
        showCode: showAccountCol || isCombinedMultiPosRow,
        showPlus: isInflow,
      });
    }
    const colSpan = regColSpan(showAccountCol);

    const isSelected = selectedTxIds.has(tx.id);
    const extraRowClass = matchOpts?.extraRowClass || '';
    const isMatchCandidate = matchOpts?.matchRole === 'candidate';
    const isEditing = Boolean(inlineEdit && inlineEdit.txId === tx.id);

    if (isEditing) {
      const editSrcAcc = accountsList.find((a) => a.id === inlineEdit.accountId) || null;
      const editRowCcy = (editSrcAcc?.currencyCode || rowCcy || baseCcy).toUpperCase();
      const editRowHtml = renderInlineEditRow(tx, inlineEdit, showAccountCol, editRowCcy, baseCcy, ctx, matchOpts);
      let belowHtml = '';
      if (inlineEdit.splitOpen) {
        belowHtml = renderInlineDrawerRow(tx, editRowCcy, colSpan, baseCcy, ctx);
      } else {
        belowHtml = renderInlineEditActionBar(tx, inlineEdit, editRowCcy, colSpan, baseCcy, ctx);
      }
      if (matchOpts) {
        belowHtml = belowHtml.replace('class="tx-inline-drawer-row', 'class="tx-inline-drawer-row tx-match-pair-mid');
      }
      return editRowHtml + belowHtml;
    }

    const txFlagNorm = normalizeTxFlag(tx.flag);
    const mainRow = `
      <tr class="tx-row tx-row-clickable ${isDrawerOpen ? 'tx-row-expanded' : ''} ${isSelected ? 'tx-row-selected' : ''} ${extraRowClass}" data-tx-id="${escapeAttr(tx.id)}" data-testid="tx-row-${escapeAttr(tx.id)}" title="Click any cell to edit inline">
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
        <td class="col-flag">
          <button
            type="button"
            class="tx-flag-btn ${txFlagNorm ? 'is-flagged' : ''}"
            data-tx-flag="${escapeAttr(tx.id)}"
            data-flag="${escapeAttr(txFlagNorm)}"
            data-testid="tx-flag-${escapeAttr(tx.id)}"
            title="${txFlagNorm ? `Flag: ${escapeAttr(txFlagNorm)} (click to change)` : 'Add flag'}"
            aria-label="${txFlagNorm ? `Flag ${escapeAttr(txFlagNorm)}` : 'Set flag'}"
          >${renderFlagIconSvg(txFlagNorm)}</button>
        </td>
        <td class="col-date mono-text tabular-num">${escapeHtml(tx.date)}</td>
        ${registerShowAssetCol ? `<td class="col-asset">${txAssetCode ? `<span class="tx-asset-badge">${escapeHtml(txAssetCode)}</span>` : ''}</td>` : ''}
        ${showAccountCol ? `<td class="col-account" title="${escapeAttr(tx.accountName || '')}">${escapeHtml(tx.accountName || '')}</td>` : ''}
        <td class="col-payee">
          <div class="payee-cell">
            ${isTransfer ? '<span class="transfer-arrow" title="Transfer" aria-label="Transfer"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="M17 3l4 4-4 4"/><path d="M21 7H3"/><path d="M7 21l-4-4 4-4"/><path d="M3 17h18"/></svg></span>' : ''}
            <span class="payee-cell-text" title="${escapeAttr(tx.payeeName || '')}">${escapeHtml(tx.payeeName || '—')}</span>
            ${isMatchCandidate ? `<span class="swiss-tag tx-match-badge" data-testid="tx-match-badge-${escapeAttr(tx.id)}">IMPORT MATCH</span>` : ''}
            ${hasAssignedCategory && isCrossCcyTransfer ? fxTag : ''}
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

        const subFlagNorm = normalizeTxFlag(st.flag);
        return `
          <tr class="tx-split-subrow ${matchOpts ? 'tx-match-pair-mid' : ''}" data-testid="tx-split-subrow-${escapeAttr(st.id || '')}">
            <td class="col-select"></td>
            <td class="col-flag">
              ${st.id ? `
                <button
                  type="button"
                  class="tx-flag-btn tx-sub-flag-btn ${subFlagNorm ? 'is-flagged' : ''}"
                  data-sub-flag="${escapeAttr(st.id)}"
                  data-flag="${escapeAttr(subFlagNorm)}"
                  data-testid="sub-tx-flag-${escapeAttr(st.id)}"
                  title="${subFlagNorm ? `Sub-transaction flag: ${escapeAttr(subFlagNorm)} (click to change)` : 'Flag sub-transaction'}"
                  aria-label="${subFlagNorm ? `Sub-transaction flag ${escapeAttr(subFlagNorm)}` : 'Set sub-transaction flag'}"
                >${renderFlagIconSvg(subFlagNorm, 13)}</button>
              ` : ''}
            </td>
            <td class="col-date"></td>
            ${registerShowAssetCol ? '<td class="col-asset"></td>' : ''}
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
      const drawerHtml = renderInlineDrawerRow(tx, rowCcy, colSpan, baseCcy, ctx);
      extraRows += matchOpts
        ? drawerHtml.replace('class="tx-inline-drawer-row"', 'class="tx-inline-drawer-row tx-match-pair-mid"')
        : drawerHtml;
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

  function createInlineEditState(tx, focusCol, accountsList) {
    const targetAcc = tx.transferAccountId
      ? (accountsList || []).find((a) => a.id === tx.transferAccountId)
      : null;
    const hasTransfer = Boolean(tx.transferPositionId || tx.transferAccountId);
    const initPayee = hasTransfer
      ? (String(tx.payeeName || '').trim() || `Transfer : ${targetAcc?.name || ''}`)
      : (tx.payeeName || '');
    return {
      txId: tx.id,
      focusCol: focusCol || 'payee',
      date: tx.date || todayISO(),
      accountId: tx.accountId || '',
      payeeName: initPayee,
      initPayeeName: initPayee,
      categoryId: tx.categoryId || '',
      memo: tx.memo || '',
      amountStr: milliunitsToDecimalInput(tx.amount || 0),
      cleared: tx.cleared || 'Uncleared',
      splitOpen: false,
      saving: false,
      error: '',
    };
  }

  function renderInlineEditRow(tx, ie, showAccountCol, rowCcy, baseCcy, ctx, matchOpts) {
    const accountsList = ctx.accounts || [];
    const categoryGroups = ctx.categoryGroups || [];
    const isSelected = selectedTxIds.has(tx.id);
    const extraRowClass = matchOpts?.extraRowClass || '';
    const hasSplits = Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0;

    const positionsList = ctx.positions || [];
    const srcAcc = accountsList.find((a) => a.id === ie.accountId) || null;
    const keepPosId = (ie.accountId || tx.accountId) === tx.accountId ? (tx.positionId || '') : '';
    const payeeUnchanged = String(ie.payeeName || '').trim() === String(ie.initPayeeName || '').trim();
    const preserveTransfer = Boolean(tx.transferAccountId || tx.transferPositionId) && payeeUnchanged;
    const preserveSplit = hasSplits && payeeUnchanged && !preserveTransfer;
    const targetAcc = preserveTransfer
      ? (accountsList.find((a) => a.id === tx.transferAccountId) || null)
      : (preserveSplit ? null : resolveTransferTargetFromPayee(ie.payeeName, accountsList, ie.accountId));
    const targetPosId = preserveTransfer
      ? (tx.transferPositionId || '')
      : (targetAcc && targetAcc.id === tx.transferAccountId ? (tx.transferPositionId || '') : '');
    const transferNeedsCat = Boolean(preserveTransfer || targetAcc)
      && transferNeedsCategoryByScope(positionsList, keepPosId, srcAcc, targetPosId, targetAcc);
    const catDisabled = Boolean(preserveTransfer || targetAcc) && !transferNeedsCat;

    const activeAccounts = accountsList.filter((a) => !a.hidden || a.id === ie.accountId);
    const accOpts = activeAccounts
      .map((a) => `<option value="${escapeAttr(a.id)}" ${ie.accountId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml((a.currencyCode || baseCcy).toUpperCase())})</option>`)
      .join('');

    const clearedState = ie.cleared || 'Uncleared';
    const clearedContent = clearedState === 'Reconciled' ? RECONCILED_LOCK_SVG : (clearedState === 'Cleared' ? 'C' : 'U');
    const clearedClass = clearedState === 'Reconciled'
      ? 'clr-reconciled'
      : (clearedState === 'Cleared' ? 'clr-cleared' : 'clr-uncleared');

    const catCellHtml = (hasSplits && !targetAcc)
      ? `<button type="button" class="split-toggle-btn ie-split-pill" data-ie-toggle-split data-testid="ie-split-pill">${ie.splitOpen ? '▾' : '▸'} Split (${tx.subTransactions.length})</button>`
      : `<select class="select select-sm ie-input" id="ie-category" data-ie-field="category" data-enter-advance="1" data-testid="ie-category" aria-label="Category" ${catDisabled ? 'disabled data-cat-not-needed="1"' : ''}>
           ${catDisabled
             ? '<option value="" selected>Category not needed</option>'
             : buildCategorySelectOptions(categoryGroups, ie.categoryId)}
         </select>`;

    const ieFlagNorm = normalizeTxFlag(tx.flag);
    return `
      <tr class="tx-row tx-row-editing ${isSelected ? 'tx-row-selected' : ''} ${extraRowClass}" data-tx-id="${escapeAttr(tx.id)}" data-testid="tx-row-${escapeAttr(tx.id)}">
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
        <td class="col-flag">
          <button
            type="button"
            class="tx-flag-btn ${ieFlagNorm ? 'is-flagged' : ''}"
            data-tx-flag="${escapeAttr(tx.id)}"
            data-flag="${escapeAttr(ieFlagNorm)}"
            data-testid="tx-flag-${escapeAttr(tx.id)}"
            title="${ieFlagNorm ? `Flag: ${escapeAttr(ieFlagNorm)} (click to change)` : 'Add flag'}"
            aria-label="${ieFlagNorm ? `Flag ${escapeAttr(ieFlagNorm)}` : 'Set flag'}"
          >${renderFlagIconSvg(ieFlagNorm)}</button>
        </td>
        <td class="col-date">
          <input
            type="date"
            class="input input-sm mono-text ie-input"
            id="ie-date"
            data-ie-field="date"
            data-testid="ie-date"
            aria-label="Date"
            value="${escapeAttr(ie.date)}"
          />
        </td>
        ${registerShowAssetCol ? '<td class="col-asset"></td>' : ''}
        ${showAccountCol ? `
          <td class="col-account">
            <select class="select select-sm ie-input" id="ie-account" data-ie-field="account" data-enter-advance="1" data-testid="ie-account" aria-label="Account">
              ${accOpts}
            </select>
          </td>
        ` : ''}
        <td class="col-payee">
          <input
            type="text"
            class="input input-sm ie-input"
            id="ie-payee"
            data-ie-field="payee"
            data-testid="ie-payee"
            aria-label="Payee"
            placeholder="Payee or Transfer : Account"
            value="${escapeAttr(ie.payeeName)}"
          />
        </td>
        <td class="col-category">${catCellHtml}</td>
        <td class="col-memo">
          <input
            type="text"
            class="input input-sm ie-input"
            id="ie-memo"
            data-ie-field="memo"
            data-testid="ie-memo"
            aria-label="Memo"
            placeholder="Memo"
            value="${escapeAttr(ie.memo)}"
          />
        </td>
        <td class="col-num col-amount">
          <input
            type="text"
            inputmode="decimal"
            class="input input-sm mono-num ie-input ie-amount-input"
            id="ie-amount"
            data-ie-field="amount"
            data-testid="ie-amount"
            aria-label="Amount (${escapeAttr(rowCcy)})"
            placeholder="-0.00"
            value="${escapeAttr(ie.amountStr)}"
          />
        </td>
        <td class="col-cleared">
          <button
            type="button"
            class="cleared-chip ${clearedClass}"
            data-ie-toggle-cleared
            data-testid="ie-cleared"
            title="Status: ${escapeAttr(clearedState)}. Click to cycle U → C → Reconciled."
            aria-label="${escapeAttr(clearedState)}"
          >${clearedContent}</button>
        </td>
      </tr>
    `;
  }

  function renderInlineEditActionBar(tx, ie, rowCcy, colSpan, baseCcy, ctx) {
    const accountsList = ctx.accounts || [];
    const targetAcc = resolveTransferTargetFromPayee(ie.payeeName, accountsList, ie.accountId);
    const isTransfer = Boolean(targetAcc);
    const frozenFXHtml = renderFrozenFXBarHtml(tx, rowCcy, baseCcy, ctx.fxRates);
    const trashIconSvg = `<svg class="tx-trash-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/><line x1="10" x2="10" y1="11" y2="17"/><line x1="14" x2="14" y1="11" y2="17"/></svg>`;

    return `
      <tr class="tx-inline-drawer-row tx-inline-edit-bar-row" data-testid="tx-inline-drawer-${escapeAttr(tx.id)}">
        <td colspan="${colSpan}">
          <div class="ie-action-bar-wrap">
            <div class="ie-action-bar">
              <div class="ie-action-bar-left">
                <span class="inline-error ${ie.error ? '' : 'hidden'}" id="ie-error" data-testid="ie-error">${escapeHtml(ie.error || '')}</span>
                <span class="ie-transfer-hint ${isTransfer ? '' : 'hidden'}" data-testid="ie-transfer-hint">${isTransfer ? `<span class="swiss-pill swiss-pill-red">TRANSFER</span> ⇄ ${escapeHtml(targetAcc.name)} (${escapeHtml((targetAcc.currencyCode || baseCcy).toUpperCase())})` : ''}</span>
              </div>
              <div class="ie-action-bar-right">
                <button type="button" class="btn btn-primary btn-sm" data-ie-save data-testid="ie-save-btn" ${ie.saving ? 'disabled' : ''}>${ie.saving ? 'Saving…' : 'Save'}</button>
                <button type="button" class="btn btn-ghost btn-sm" data-ie-cancel data-testid="ie-cancel-btn">Cancel</button>
                <button type="button" class="btn btn-secondary btn-sm" data-ie-toggle-split data-testid="ie-split-btn" ${isTransfer ? 'disabled title="Transfers cannot be split"' : ''}>Split</button>
                <button type="button" class="btn btn-danger-outline btn-sm tx-drawer-delete-btn" data-delete-tx="${escapeAttr(tx.id)}" data-testid="tx-delete-${escapeAttr(tx.id)}" title="Delete transaction" aria-label="Delete transaction">${trashIconSvg}</button>
              </div>
            </div>
            ${frozenFXHtml}
          </div>
        </td>
      </tr>
    `;
  }

  function renderInlineDrawerRow(tx, rowCcy, colSpan, baseCcy, ctx) {
    const accountsList = ctx.accounts || [];
    const categoryGroups = ctx.categoryGroups || [];
    const payees = ctx.payees || [];
    const activeIe = (inlineEdit && inlineEdit.txId === tx.id) ? inlineEdit : null;
    const effAccountId = activeIe ? (activeIe.accountId || tx.accountId) : tx.accountId;
    const effParsedAmt = activeIe ? parseMoneyToMilliunits(activeIe.amountStr) : null;
    const effAmount = (effParsedAmt !== null) ? effParsedAmt : (tx.amount || 0);
    const effPayeeName = activeIe ? activeIe.payeeName : (tx.payeeName || '');
    const effTargetAcc = activeIe
      ? resolveTransferTargetFromPayee(activeIe.payeeName, accountsList, effAccountId)
      : (tx.transferAccountId ? accountsList.find((a) => a.id === tx.transferAccountId) : null);
    const isTransfer = Boolean(effTargetAcc);
    const frozenFXHtml = renderFrozenFXBarHtml(tx, rowCcy, baseCcy, ctx.fxRates);

    const trashIconSvg = `<svg class="tx-trash-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/><line x1="10" x2="10" y1="11" y2="17"/><line x1="14" x2="14" y1="11" y2="17"/></svg>`;
    const deleteBtnHtml = `<button type="button" class="btn btn-danger-outline btn-sm tx-drawer-delete-btn" data-delete-tx="${escapeAttr(tx.id)}" data-testid="tx-delete-${escapeAttr(tx.id)}" title="Delete transaction" aria-label="Delete transaction">${trashIconSvg}</button>`;

    if (isTransfer) {
      const targetAcc = effTargetAcc;
      const targetCcy = (tx.transferCurrency || targetAcc?.currencyCode || rowCcy).toUpperCase();
      const rate = (tx.transferAmount && effAmount) ? Math.abs(tx.transferAmount) / Math.abs(effAmount) : (tx.exchangeRate || 1);
      return `
        <tr class="tx-inline-drawer-row" data-testid="tx-inline-drawer-${escapeAttr(tx.id)}">
          <td colspan="${colSpan}">
            <div class="inline-drawer-box inline-drawer-transfer-wrap">
              <div class="inline-drawer-transfer-top">
                <div class="inline-drawer-transfer-info">
                  <span class="swiss-pill swiss-pill-red">TRANSFER</span>
                  <span>Counterparty: <strong>${escapeHtml(targetAcc?.name || effPayeeName || 'Account')}</strong> (${escapeHtml(targetCcy)})</span>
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
    const srcAcc = accountsList.find((a) => a.id === effAccountId) || null;
    const parentAbs = Math.abs(effAmount);
    let allocated = 0;
    for (const ln of lines) {
      const v = parseMoneyToMilliunits(ln.amountStr);
      if (v !== null) allocated += v;
    }
    const remaining = parentAbs - allocated;
    const remClass = remaining === 0 && allocated > 0
      ? 'text-emerald'
      : (remaining !== 0 ? 'text-red' : 'text-muted');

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
                placeholder="Sub-payee (optional)…"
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
                <span class="inline-drawer-sub">${escapeHtml(effPayeeName || 'Transaction')} (${effAmount < 0 ? 'Outflow' : 'Inflow'})</span>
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
                ${activeIe ? '' : `<button type="button" class="btn btn-secondary btn-sm" data-inline-open-modal="${escapeAttr(tx.id)}" data-testid="tx-edit-${escapeAttr(tx.id)}">Edit Details</button>`}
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
    const {
      budget,
      accounts,
      positions = [],
      assets = [],
      selectedPositionId,
      selectedAssetId,
      categoryGroups,
      payees,
      fxRates,
      onSelectAccount,
      onDataMutated,
    } = ctx;
    const activePosition = selectedPositionId
      ? positions.find((p) => p.id === selectedPositionId) || null
      : null;
    const activeAssetGroup = selectedAssetId
      ? assets.find((a) => a.id === selectedAssetId) || null
      : null;
    const accountPositions = activeAccount
      ? positions.filter((p) => p.accountId === activeAccount.id && !p.hidden)
      : [];
    const isSecurityRegister = Boolean(activePosition && activePosition.assetKind === 'security');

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
      render(container, latestCtx || ctx, { preserveFilters: true, resetPagination: true }).then(() => {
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
        render(container, latestCtx || ctx, { preserveFilters: true, resetPagination: true }).then(() => {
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
      render(container, latestCtx || ctx, { preserveFilters: true, resetPagination: true });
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
          render(container, latestCtx || ctx, { preserveFilters: true, resetPagination: true });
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
      needsCategoryFilter = false;
      timeframe = { mode: 'all', from: '', through: '', preset: 'all' };
      render(container, latestCtx || ctx, { preserveFilters: true, resetPagination: true });
    });

    container.querySelector('#load-more-tx-btn')?.addEventListener('click', () => {
      render(container, latestCtx || ctx, { preserveFilters: true, resetPagination: false });
    });

    // Legacy-Style Register Bottom Bar buttons
    container.querySelector('#add-tx-inline-btn')?.addEventListener('click', () => {
      if (isSecurityRegister && activePosition) {
        openSecurityTxModal({
          budget,
          position: activePosition,
          onSaved: async () => {
            await onDataMutated();
          },
        });
        return;
      }
      inlineEdit = null;
      inlineDrawerTxId = null;
      quickAdd = createQuickAddState('tx', ctx, activeAccount);
      draw(container, ctx, activeAccount);
      container.querySelector('#qa-payee-input')?.focus();
    });

    container.querySelector('#add-transfer-inline-btn')?.addEventListener('click', () => {
      inlineEdit = null;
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

    // Single contextual pen icon: Edit Asset when a position is active, otherwise Edit Account
    container.querySelector('#edit-active-account-btn')?.addEventListener('click', async () => {
      if (activePosition) {
        const allocRep = await api.getAssetAllocation(budget.id, 0).catch(() => null);
        openEditPositionModal({
          budget,
          position: activePosition,
          assetClasses: allocRep?.classes || [],
          onSaved: async () => {
            await onDataMutated();
          },
          onDeleted: async () => {
            ctx.onSelectAccount?.(activePosition.accountId);
            await onDataMutated();
          },
        });
        return;
      }
      if (!activeAccount) return;
      openAccountModal({
        account: activeAccount,
        currencyCode: activeAccount.currencyCode || budget.currencyCode,
        fxRates: ctx.fxRates,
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
        onDelete: async () => {
          await api.deleteAccount(budget.id, activeAccount.id);
          showToast(`Deleted account "${activeAccount.name}"`, 'info');
          onSelectAccount(null);
          await onDataMutated();
        },
      });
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

    const getVisibleTxOrderIds = () =>
      Array.from(container.querySelectorAll('tr.tx-row[data-tx-id]'))
        .map((r) => r.getAttribute('data-tx-id'))
        .filter(Boolean);

    container.querySelectorAll('[data-select-tx]').forEach((cb) => {
      cb.addEventListener('mousedown', (e) => {
        if (e.shiftKey) e.preventDefault();
      });
      cb.addEventListener('click', (e) => {
        e.stopPropagation();
        const txId = cb.getAttribute('data-select-tx');
        if (!txId) return;
        const checked = Boolean(cb.checked);
        if (e.shiftKey && lastCheckedTxId) {
          window.getSelection?.()?.removeAllRanges();
          const ids = getVisibleTxOrderIds();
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

    container.querySelectorAll('[data-pos-pill]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const val = btn.getAttribute('data-pos-pill');
        if (val === 'all' && activeAccount) {
          ctx.onSelectAccount?.(activeAccount.id);
        } else if (val === 'asset-all' && activeAssetGroup) {
          ctx.onSelectAssetGroup?.(activeAssetGroup.id);
        } else if (val) {
          ctx.onSelectPosition?.(val);
        }
      });
    });

    // Multi-select fuzzy-search asset tag filter (multi-position accounts)
    const tagInput = container.querySelector('#asset-tag-input');
    if (tagInput && activeAccount) {
      const tagBox = container.querySelector('[data-asset-tag-box]');
      let tagActiveIdx = 0;
      const currentIds = () => (activePosition ? [activePosition.id] : accountPositions.filter((p) => selectedPosIds.has(p.id)).map((p) => p.id));
      const applyIds = (ids, { keepOpen = false } = {}) => {
        const valid = ids.filter((id) => accountPositions.some((p) => p.id === id));
        closeAssetTagPopover();
        assetTagReopen = keepOpen;
        if (valid.length === 0) {
          selectedPosIds.clear();
          if (activePosition) ctx.onSelectAccount?.(activeAccount.id);
          else render(container, latestCtx || ctx, { preserveFilters: true });
        } else if (valid.length === 1) {
          selectedPosIds.clear();
          ctx.onSelectPosition?.(valid[0]);
        } else {
          selectedPosIds = new Set(valid);
          if (activePosition) ctx.onSelectAccount?.(activeAccount.id);
          else render(container, latestCtx || ctx, { preserveFilters: true });
        }
      };
      const fuzzyMatches = (hay, q) => {
        if (!q) return true;
        const h = String(hay || '').toLowerCase();
        if (h.includes(q)) return true;
        let i = 0;
        for (const ch of h) {
          if (ch === q[i]) i += 1;
          if (i === q.length) return true;
        }
        return false;
      };
      const matchesNow = () => {
        const q = tagInput.value.trim().toLowerCase();
        return accountPositions.filter((p) => fuzzyMatches(`${p.assetCode} ${p.assetName || ''}`, q));
      };
      const toggleId = (pid) => {
        const ids = currentIds();
        const next = ids.includes(pid) ? ids.filter((id) => id !== pid) : [...ids, pid];
        applyIds(next, { keepOpen: true });
      };
      const positionPopover = () => {
        if (!assetTagPopEl || !tagBox) return;
        const r = tagBox.getBoundingClientRect();
        const width = Math.min(Math.max(r.width, 300), window.innerWidth - 16);
        const left = Math.max(8, Math.min(r.left, window.innerWidth - width - 8));
        assetTagPopEl.style.width = `${width}px`;
        assetTagPopEl.style.left = `${left}px`;
        const popH = assetTagPopEl.offsetHeight;
        const spaceBelow = window.innerHeight - r.bottom - 8;
        const top = (spaceBelow < popH && r.top > popH + 8) ? (r.top - popH - 4) : (r.bottom + 4);
        assetTagPopEl.style.top = `${Math.max(8, top)}px`;
      };
      const renderPopover = () => {
        const matches = matchesNow();
        const selected = new Set(currentIds());
        if (tagActiveIdx >= matches.length) tagActiveIdx = Math.max(0, matches.length - 1);
        const optsHtml = matches.length === 0
          ? '<div class="huey-select-empty">No matching assets</div>'
          : matches.map((p, idx) => `
              <button type="button" class="huey-select-option ${selected.has(p.id) ? 'is-selected' : ''} ${idx === tagActiveIdx ? 'is-active' : ''}" data-asset-tag-opt="${escapeAttr(p.id)}" data-testid="asset-tag-option-${escapeAttr(p.assetCode)}">
                <span class="asset-tag-opt-label"><strong>${escapeHtml(p.assetCode)}</strong>${p.assetName && p.assetName !== p.assetCode ? ` <span class="asset-tag-opt-name">${escapeHtml(p.assetName)}</span>` : ''}</span>
                <span class="asset-tag-opt-bal tabular-num">${escapeHtml(formatScaledUnits(p.quantityScaled, p.precision))}</span>
              </button>
            `).join('');
        if (!assetTagPopEl) {
          assetTagPopEl = document.createElement('div');
          assetTagPopEl.className = 'huey-select-popover asset-tag-popover';
          assetTagPopEl.setAttribute('data-testid', 'asset-tag-popover');
          document.body.appendChild(assetTagPopEl);
          const onDocDown = (ev) => {
            if (assetTagPopEl && !assetTagPopEl.contains(ev.target) && !(tagBox && tagBox.contains(ev.target))) {
              closeAssetTagPopover();
            }
          };
          const onReflow = () => positionPopover();
          document.addEventListener('mousedown', onDocDown, true);
          window.addEventListener('resize', onReflow);
          window.addEventListener('scroll', onReflow, true);
          assetTagPopCleanup = () => {
            document.removeEventListener('mousedown', onDocDown, true);
            window.removeEventListener('resize', onReflow);
            window.removeEventListener('scroll', onReflow, true);
          };
          activeAssetTagPopoverCleanup = closeAssetTagPopover;
        }
        assetTagPopEl.innerHTML = `<div class="huey-select-options">${optsHtml}</div>`;
        assetTagPopEl.querySelectorAll('[data-asset-tag-opt]').forEach((btn) => {
          btn.addEventListener('mousedown', (ev) => ev.preventDefault());
          btn.addEventListener('click', () => toggleId(btn.getAttribute('data-asset-tag-opt')));
        });
        positionPopover();
      };

      tagBox?.addEventListener('click', (e) => {
        if (e.target.closest('[data-asset-tag-remove]')) return;
        tagInput.focus();
      });
      tagInput.addEventListener('focus', () => {
        tagActiveIdx = 0;
        renderPopover();
      });
      tagInput.addEventListener('input', () => {
        tagActiveIdx = 0;
        renderPopover();
      });
      tagInput.addEventListener('keydown', (e) => {
        if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
          e.preventDefault();
          const n = matchesNow().length;
          if (n === 0) return;
          tagActiveIdx = (tagActiveIdx + (e.key === 'ArrowDown' ? 1 : -1) + n) % n;
          renderPopover();
        } else if (e.key === 'Enter') {
          e.preventDefault();
          const m = matchesNow()[tagActiveIdx];
          if (m) toggleId(m.id);
        } else if (e.key === 'Backspace' && tagInput.value === '') {
          const ids = currentIds();
          if (ids.length > 0) {
            e.preventDefault();
            applyIds(ids.slice(0, -1), { keepOpen: true });
          }
        } else if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          closeAssetTagPopover();
          tagInput.blur();
        }
      });
      container.querySelectorAll('[data-asset-tag-remove]').forEach((btn) => {
        btn.addEventListener('click', (e) => {
          e.preventDefault();
          e.stopPropagation();
          const rid = btn.getAttribute('data-asset-tag-remove');
          applyIds(currentIds().filter((id) => id !== rid));
        });
      });
      container.querySelector('#asset-tag-clear')?.addEventListener('click', () => applyIds([]));

      if (assetTagReopen) {
        assetTagReopen = false;
        tagInput.focus();
      }
    }

    container.querySelector('#add-position-btn')?.addEventListener('click', async () => {
      if (!activeAccount) return;
      const [allocRep, fetchers] = await Promise.all([
        api.getAssetAllocation(budget.id, 0).catch(() => null),
        api.listPriceFetchers(budget.id).catch(() => []),
      ]);
      openAddPositionModal({
        budget,
        account: activeAccount,
        assets,
        existingPositions: positions,
        assetClasses: allocRep?.classes || [],
        priceFetchers: fetchers || [],
        fxRates,
        onCreated: async (pos) => {
          await onDataMutated();
          if (pos?.id) ctx.onSelectPosition?.(pos.id);
        },
      });
    });

    container.querySelector('#trade-convert-btn')?.addEventListener('click', () => {
      const defFrom = activePosition?.id || accountPositions.find((p) => p.assetKind === 'cash')?.id || accountPositions[0]?.id || '';
      const defTo = accountPositions.find((p) => p.id !== defFrom)?.id || '';
      openTradeOrConvertModal({
        budget,
        positions,
        categoryGroups,
        defaultFromPositionId: defFrom,
        defaultToPositionId: defTo,
        onSaved: async () => {
          triggerHueyHop();
          await onDataMutated();
        },
      });
    });

    container.querySelector('#revalue-market-btn')?.addEventListener('click', () => {
      if (!activePosition) return;
      openRevalueToMarketModal({
        budget,
        position: activePosition,
        onRevalued: async () => {
          triggerHueyHop();
          await onDataMutated();
        },
      });
    });

    container.querySelector('#reconcile-active-account-btn')?.addEventListener('click', () => {
      if (activePosition) {
        openReconcilePositionModal({
          budget,
          position: activePosition,
          categoryGroups,
          onReconciled: async () => {
            triggerHueyHop();
            await onDataMutated();
          },
        });
        return;
      }
      if (!activeAccount) return;
      // ReconcileAccount only works for accounts holding at most one position (including hidden ones);
      // otherwise route through ReconcilePosition with an ASSET TO RECONCILE selector over the open positions.
      const allAcctPositions = positions.filter((p) => p.accountId === activeAccount.id);
      if (allAcctPositions.length > 1) {
        const openAcctPositions = allAcctPositions.filter((p) => !p.hidden);
        const choices = openAcctPositions.length > 0 ? openAcctPositions : allAcctPositions;
        openReconcilePositionModal({
          budget,
          position: choices[0],
          positions: choices,
          categoryGroups,
          onReconciled: async () => {
            triggerHueyHop();
            await onDataMutated();
          },
        });
        return;
      }
      openReconcileAccountModal({
        budget,
        account: activeAccount,
        categoryGroups,
        loadedTxs: loadedTransactions,
        onReconciled: async () => {
          triggerHueyHop();
          await onDataMutated();
        },
      });
    });

    container.querySelector('#bulk-cleared-select')?.addEventListener('change', async (e) => {
      const val = e.target.value;
      if (!val || selectedTxIds.size === 0) return;
      const ids = [...selectedTxIds];
      if (val !== 'Reconciled') {
        const hasReconciled = ids.some((id) => {
          const t = loadedTransactions.find((x) => x.id === id);
          return t && t.cleared === 'Reconciled';
        });
        if (hasReconciled) {
          const ok = await confirmModifyReconciled();
          if (!ok) {
            e.target.value = '';
            return;
          }
        }
      }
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

    // Import Duplicate Match: Approve Merge & Keep Separate
    container.querySelectorAll('[data-approve-match]').forEach((btn) => {
      btn.addEventListener('click', async (e) => {
        e.stopPropagation();
        const importedId = btn.getAttribute('data-approve-match');
        if (!importedId) return;
        const row = btn.closest('tr');
        row?.querySelectorAll('button').forEach((b) => { b.disabled = true; });
        try {
          await api.approveImportMatch(budget.id, importedId);
          showToast('Import match merged', 'success');
          await onDataMutated();
          triggerHueyHop();
        } catch (err) {
          showToast(err.message || 'Failed to merge import match', 'error');
          row?.querySelectorAll('button').forEach((b) => { b.disabled = false; });
        }
      });
    });

    container.querySelectorAll('[data-reject-match]').forEach((btn) => {
      btn.addEventListener('click', async (e) => {
        e.stopPropagation();
        const importedId = btn.getAttribute('data-reject-match');
        if (!importedId) return;
        const row = btn.closest('tr');
        row?.querySelectorAll('button').forEach((b) => { b.disabled = true; });
        try {
          await api.rejectImportMatch(budget.id, importedId);
          showToast('Kept as separate transactions', 'info');
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to unlink import match', 'error');
          row?.querySelectorAll('button').forEach((b) => { b.disabled = false; });
        }
      });
    });

    container.querySelector('#bulk-approve-matches-btn')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const matchIds = [...new Set(
        loadedTransactions
          .filter((t) => Boolean(t.matchedTxId) && (selectedTxIds.has(t.id) || selectedTxIds.has(t.matchedTxId)))
          .map((t) => t.id)
      )];
      if (matchIds.length === 0) return;
      btn.disabled = true;
      try {
        const count = await api.bulkApproveImportMatches(budget.id, matchIds);
        selectedTxIds.clear();
        lastCheckedTxId = null;
        showToast(`Approved ${count} import merge${count === 1 ? '' : 's'}`, 'success');
        await onDataMutated();
        triggerHueyHop();
      } catch (err) {
        showToast(err.message || 'Bulk approve merges failed', 'error');
        btn.disabled = false;
      }
    });

    container.querySelector('#bulk-reject-matches-btn')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const matchIds = [...new Set(
        loadedTransactions
          .filter((t) => Boolean(t.matchedTxId) && (selectedTxIds.has(t.id) || selectedTxIds.has(t.matchedTxId)))
          .map((t) => t.id)
      )];
      if (matchIds.length === 0) return;
      btn.disabled = true;
      try {
        const count = await api.bulkRejectImportMatches(budget.id, matchIds);
        selectedTxIds.clear();
        lastCheckedTxId = null;
        showToast(`Kept ${count} pair${count === 1 ? '' : 's'} separate`, 'info');
        await onDataMutated();
      } catch (err) {
        showToast(err.message || 'Bulk keep separate failed', 'error');
        btn.disabled = false;
      }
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

    // Draggable / Resizable Ledger Columns (WKWebView-safe Pointer Events + dblclick reset)
    container.querySelectorAll('.register-table .col-resize-handle').forEach((handle) => {
      handle.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
      });

      handle.addEventListener('dblclick', (e) => {
        e.preventDefault();
        e.stopPropagation();
        lastResizeEndTs = Date.now();
        colWidths = {};
        saveRegisterColWidths(colWidths);
        container.querySelectorAll('.register-table thead th[data-col-key]').forEach((th) => {
          th.style.width = '';
        });
      });

      handle.addEventListener('pointerdown', (e) => {
        if (e.button !== 0) return;
        e.preventDefault();
        e.stopPropagation();
        const key = handle.getAttribute('data-col-resize');
        const th = handle.closest('th');
        const table = handle.closest('table');
        if (!key || !th || !table) return;

        const isMemo = key === 'memo';
        const memoTh = table.querySelector('thead th[data-col-key="memo"]');
        const amountTh = isMemo ? table.querySelector('thead th[data-col-key="amount"]') : null;
        const targetKey = (isMemo && amountTh) ? 'amount' : key;
        const targetTh = (isMemo && amountTh) ? amountTh : th;
        const minW = REGISTER_COL_MIN_WIDTHS[targetKey] || 90;
        const startX = e.clientX;
        const startWidth = Math.round(targetTh.getBoundingClientRect().width);
        const startMemoWidth = memoTh ? Math.round(memoTh.getBoundingClientRect().width) : 0;
        let latestWidth = startWidth;

        handle.classList.add('is-resizing');
        document.body.classList.add('is-resizing-col');
        const guideEl = document.createElement('div');
        guideEl.className = 'col-resize-guide';
        guideEl.setAttribute('data-testid', 'col-resize-guide');
        document.body.appendChild(guideEl);
        const updateGuide = () => {
          const tRect = table.getBoundingClientRect();
          const colRect = th.getBoundingClientRect();
          guideEl.style.left = `${Math.round(colRect.right - 1)}px`;
          guideEl.style.top = `${Math.round(tRect.top)}px`;
          guideEl.style.height = `${Math.max(0, Math.round(tRect.height))}px`;
        };
        updateGuide();
        try {
          handle.setPointerCapture(e.pointerId);
        } catch {
          // ignore if capture unsupported
        }

        const onPointerMove = (moveEv) => {
          const dx = moveEv.clientX - startX;
          if (isMemo && amountTh) {
            // Dragging memo's right border right (+dx) grows memo by shrinking amount (clamped >= 110px);
            // dragging left (-dx) shrinks memo (clamped >= 100px) by growing amount.
            const maxShrinkAmount = startWidth - REGISTER_COL_MIN_WIDTHS.amount;
            const maxGrowAmount = Math.max(0, startMemoWidth - REGISTER_COL_MIN_WIDTHS.memo);
            const clampedDx = Math.max(-maxGrowAmount, Math.min(maxShrinkAmount, dx));
            latestWidth = Math.max(minW, Math.min(REGISTER_COL_MAX_WIDTH, Math.round(startWidth - clampedDx)));
            targetTh.style.width = `${latestWidth}px`;
            // Keep memo fluid (`auto`) so the table always fills 100% of the viewport width.
            th.style.width = '';
          } else {
            // Cap positive widening so fluid MEMO never collapses below its 100px minimum.
            const maxGrow = memoTh ? Math.max(0, startMemoWidth - REGISTER_COL_MIN_WIDTHS.memo) : REGISTER_COL_MAX_WIDTH;
            const clampedDx = Math.min(maxGrow, dx);
            latestWidth = Math.max(minW, Math.min(REGISTER_COL_MAX_WIDTH, Math.round(startWidth + clampedDx)));
            targetTh.style.width = `${latestWidth}px`;
          }
          updateGuide();
        };

        const finish = (upEv) => {
          lastResizeEndTs = Date.now();
          guideEl.remove();
          handle.classList.remove('is-resizing');
          document.body.classList.remove('is-resizing-col');
          window.removeEventListener('pointermove', onPointerMove);
          window.removeEventListener('pointerup', finish);
          window.removeEventListener('pointercancel', finish);
          try {
            if (upEv && typeof handle.releasePointerCapture === 'function') {
              handle.releasePointerCapture(upEv.pointerId);
            }
          } catch {
            // ignore
          }
          if (latestWidth !== startWidth) {
            if (isMemo && amountTh) {
              delete colWidths.memo;
            }
            colWidths[targetKey] = latestWidth;
            saveRegisterColWidths(colWidths);
          }
        };

        window.addEventListener('pointermove', onPointerMove);
        window.addEventListener('pointerup', finish);
        window.addEventListener('pointercancel', finish);
      });
    });

    // Clickable Column Sorting (▲ / ▼) on all register columns (#418)
    container.querySelectorAll('.register-table thead th[data-sort-col]').forEach((th) => {
      th.addEventListener('click', (e) => {
        if (e.target.closest('.col-resize-handle')) return;
        if (Date.now() - lastResizeEndTs < 250) return;
        const key = th.getAttribute('data-sort-col');
        if (!key) return;
        if (sortState.key === key) {
          sortState = { key, dir: sortState.dir === 'asc' ? 'desc' : 'asc' };
        } else {
          sortState = { key, dir: key === 'date' || key === 'amount' ? 'desc' : 'asc' };
        }
        draw(container, ctx, activeAccount);
      });
    });

    // Direct in-place editing of Security Register rows (units / unit price / value / memo / cleared)
    const startSecInlineEdit = (tx, focusCol = 'units') => {
      closeActivePayeeAutocomplete();
      const prec = tx.assetPrecision ?? activePosition?.precision ?? 4;
      const scale = Math.pow(10, prec);
      const qty = Number(tx.quantityScaled || 0);
      const priceNum = tx.unitPriceMicros ? Number(tx.unitPriceMicros) / 1e6 : 0;
      const isReval = qty === 0 && Number(tx.baseAmountMinor || 0) !== 0;
      secInlineEdit = {
        txId: tx.id,
        focusCol,
        date: tx.date || todayISO(),
        payeeName: tx.payeeName || '',
        unitsStr: isReval ? '' : String(qty / scale),
        priceStr: priceNum > 0 ? String(priceNum) : '',
        valueStr: !isReval && priceNum > 0 ? ((qty / scale) * priceNum).toFixed(2) : '',
        memo: tx.memo || '',
        cleared: tx.cleared || 'Uncleared',
        saving: false,
        error: '',
      };
      inlineEdit = null;
      inlineDrawerTxId = null;
      draw(container, ctx, activeAccount);
    };

    // 1-Click "Needs a category" Quick-Filter Pill toggle (#359)
    container.querySelector('#needs-cat-filter-btn')?.addEventListener('click', () => {
      needsCategoryFilter = !needsCategoryFilter;
      render(container, latestCtx || ctx, { resetPagination: true });
    });

    // Clicking "ⓘ This needs a category" pill opens inline edit focused directly on CATEGORY
    container.querySelectorAll('[data-needs-cat-edit]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.preventDefault();
        e.stopPropagation();
        const txId = btn.getAttribute('data-needs-cat-edit');
        const tx = loadedTransactions.find((t) => t.id === txId);
        if (!tx) return;
        if (tx.assetKind === 'security') {
          const pos = positions.find((p) => p.id === tx.positionId) || activePosition;
          openSecurityTxModal({ budget, position: pos, tx, onSaved: onDataMutated });
          return;
        }
        inlineEdit = createInlineEditState(tx, 'category', accounts);
        inlineDrawerTxId = txId;
        draw(container, ctx, activeAccount);
      });
    });

    // Theme-Native Fixed-Positioned Flag Picker Popover (single, bulk, & sub-transaction)
    const openFlagPickerPopover = (anchorEl, { currentFlag = '', subtitle = '', onPick }) => {
      closeActiveContextMenu();
      const normCurrent = normalizeTxFlag(currentFlag);
      const pop = document.createElement('div');
      pop.className = 'tx-context-menu tx-flag-popover';
      pop.setAttribute('role', 'menu');
      pop.setAttribute('data-testid', 'tx-flag-popover');
      pop.innerHTML = `
        ${subtitle ? `<div class="tx-ctx-header">${escapeHtml(subtitle)}</div>` : ''}
        ${TX_FLAG_OPTIONS.map((f) => `
          <button type="button" class="tx-ctx-item tx-flag-opt ${normCurrent === f.value ? 'is-active' : ''}" role="menuitem" data-pick-flag="${escapeAttr(f.value)}" data-testid="flag-opt-${escapeAttr(f.value.toLowerCase())}">
            <span class="tx-flag-opt-left">
              <span class="tx-flag-swatch" style="background:${f.color};"></span>
              <span>${escapeHtml(f.label)}</span>
            </span>
            ${normCurrent === f.value ? '<span class="tx-flag-check" aria-hidden="true">✓</span>' : ''}
          </button>
        `).join('')}
        <div class="tx-ctx-sep"></div>
        <button type="button" class="tx-ctx-item tx-flag-opt" role="menuitem" data-pick-flag="" data-testid="flag-opt-none">
          <span class="tx-flag-opt-left">
            <span class="tx-flag-swatch tx-flag-swatch-none"></span>
            <span>Remove Flag</span>
          </span>
        </button>
      `;
      document.body.appendChild(pop);

      const pad = 8;
      const aRect = anchorEl.getBoundingClientRect();
      const pRect = pop.getBoundingClientRect();
      let left = aRect.left;
      if (left + pRect.width > window.innerWidth - pad) {
        left = Math.max(pad, window.innerWidth - pRect.width - pad);
      }
      let top = aRect.bottom + 4;
      if (top + pRect.height > window.innerHeight - pad && aRect.top - pRect.height - 4 >= pad) {
        top = aRect.top - pRect.height - 4;
      }
      pop.style.left = `${Math.round(left)}px`;
      pop.style.top = `${Math.round(top)}px`;

      const onOutside = (ev) => {
        if (pop.contains(ev.target) || anchorEl.contains(ev.target)) return;
        closeActiveContextMenu();
      };
      const onKey = (ev) => {
        if (ev.key === 'Escape') {
          ev.preventDefault();
          ev.stopPropagation();
          closeActiveContextMenu();
        }
      };
      const onScroll = (ev) => {
        if (pop.contains(ev.target)) return;
        closeActiveContextMenu();
      };
      const onResize = () => closeActiveContextMenu();

      activeContextMenuCleanup = () => {
        pop.remove();
        document.removeEventListener('mousedown', onOutside, true);
        document.removeEventListener('keydown', onKey, true);
        document.removeEventListener('scroll', onScroll, true);
        window.removeEventListener('resize', onResize);
      };

      document.addEventListener('mousedown', onOutside, true);
      document.addEventListener('keydown', onKey, true);
      document.addEventListener('scroll', onScroll, true);
      window.addEventListener('resize', onResize);

      pop.querySelectorAll('[data-pick-flag]').forEach((btn) => {
        btn.addEventListener('click', async (ev) => {
          ev.stopPropagation();
          const val = btn.getAttribute('data-pick-flag') || '';
          closeActiveContextMenu();
          if (typeof onPick === 'function') await onPick(val);
        });
      });
    };

    container.querySelector('#bulk-flag-btn')?.addEventListener('click', (e) => {
      e.stopPropagation();
      const ids = [...selectedTxIds];
      if (ids.length === 0) return;
      openFlagPickerPopover(e.currentTarget, {
        currentFlag: '',
        subtitle: `Flag ${ids.length} selected`,
        onPick: async (flagVal) => {
          try {
            const updated = await api.bulkUpdateTransactions(budget.id, ids, { flag: flagVal });
            selectedTxIds.clear();
            lastCheckedTxId = null;
            showToast(
              flagVal
                ? `Flagged ${updated} transaction${updated === 1 ? '' : 's'} as ${flagVal}`
                : `Removed flag from ${updated} transaction${updated === 1 ? '' : 's'}`,
              'success'
            );
            await onDataMutated();
          } catch (err) {
            showToast(err.message || 'Bulk flag update failed', 'error');
          }
        },
      });
    });

    container.querySelectorAll('[data-tx-flag]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const txId = btn.getAttribute('data-tx-flag');
        if (!txId) return;
        const currentFlag = btn.getAttribute('data-flag') || '';
        const isBulkTarget = selectedTxIds.size > 1 && selectedTxIds.has(txId);
        const ids = isBulkTarget ? [...selectedTxIds] : [txId];
        openFlagPickerPopover(btn, {
          currentFlag: isBulkTarget ? '' : currentFlag,
          subtitle: isBulkTarget ? `Flag ${ids.length} selected` : '',
          onPick: async (flagVal) => {
            try {
              if (isBulkTarget) {
                const updated = await api.bulkUpdateTransactions(budget.id, ids, { flag: flagVal });
                selectedTxIds.clear();
                lastCheckedTxId = null;
                showToast(
                  flagVal
                    ? `Flagged ${updated} transaction${updated === 1 ? '' : 's'} as ${flagVal}`
                    : `Removed flag from ${updated} transaction${updated === 1 ? '' : 's'}`,
                  'success'
                );
              } else {
                await api.setTransactionFlag(budget.id, txId, flagVal);
              }
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Failed to update flag', 'error');
            }
          },
        });
      });
    });

    container.querySelectorAll('[data-sub-flag]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const subId = btn.getAttribute('data-sub-flag');
        if (!subId) return;
        const currentFlag = btn.getAttribute('data-flag') || '';
        openFlagPickerPopover(btn, {
          currentFlag,
          subtitle: 'Sub-transaction flag',
          onPick: async (flagVal) => {
            try {
              await api.setSubTransactionFlag(budget.id, subId, flagVal);
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Failed to update sub-transaction flag', 'error');
            }
          },
        });
      });
    });

    // Theme-Native Right-Click Context Menu for Single & Bulk Transaction Actions (#433)
    const openTxContextMenu = (clientX, clientY) => {
      closeActiveContextMenu();
      const ids = [...selectedTxIds];
      if (ids.length === 0) return;

      const selectedTxs = ids
        .map((id) => loadedTransactions.find((t) => t.id === id))
        .filter(Boolean);
      if (selectedTxs.length === 0) return;

      const count = selectedTxs.length;
      const matchIds = [...new Set(
        loadedTransactions
          .filter((t) => Boolean(t.matchedTxId) && (selectedTxIds.has(t.id) || selectedTxIds.has(t.matchedTxId)))
          .map((t) => t.id)
      )];
      const hasReconciled = selectedTxs.some((t) => t.cleared === 'Reconciled');
      const anyNotCleared = selectedTxs.some((t) => t.cleared !== 'Cleared');
      const anyNotUncleared = selectedTxs.some((t) => t.cleared !== 'Uncleared');
      const openAccounts = (accounts || []).filter((a) => !a.hidden);
      const singleAccId = new Set(selectedTxs.map((t) => t.accountId)).size === 1 ? selectedTxs[0].accountId : '';
      const moveTargets = openAccounts.filter((a) => a.id !== singleAccId);

      // Build flat searchable category entries for Categorize As submenu
      const catEntries = [
        { id: '', label: '(No Category)', group: '' },
        { id: CAT_IMMEDIATE_INCOME, label: 'Income: Available This Month', group: 'Income' },
        { id: CAT_DEFERRED_INCOME, label: 'Income: Available Next Month', group: 'Income' },
      ];
      for (const g of categoryGroups || []) {
        for (const c of g.categories || []) {
          if (c.hidden) continue;
          catEntries.push({ id: c.id, label: c.name, group: g.name });
        }
      }

      const menu = document.createElement('div');
      menu.className = 'tx-context-menu';
      menu.setAttribute('role', 'menu');
      menu.setAttribute('data-testid', 'tx-context-menu');
      menu.innerHTML = `
        <div class="tx-ctx-header" data-testid="tx-ctx-header">${count} selected transaction${count === 1 ? '' : 's'}</div>
        ${anyNotCleared ? `<button type="button" class="tx-ctx-item" role="menuitem" data-ctx-action="mark-cleared" data-testid="tx-ctx-mark-cleared">Mark as Cleared</button>` : ''}
        ${anyNotUncleared ? `<button type="button" class="tx-ctx-item" role="menuitem" data-ctx-action="mark-uncleared" data-testid="tx-ctx-mark-uncleared">Mark as Uncleared</button>` : ''}
        ${matchIds.length > 0 ? `
          <div class="tx-ctx-sep"></div>
          <button type="button" class="tx-ctx-item" role="menuitem" data-ctx-action="approve-matches" data-testid="tx-ctx-approve-matches">Approve Merge (${matchIds.length})</button>
          <button type="button" class="tx-ctx-item" role="menuitem" data-ctx-action="reject-matches" data-testid="tx-ctx-reject-matches">Keep Separate (${matchIds.length})</button>
        ` : ''}
        <div class="tx-ctx-sep"></div>
        <button type="button" class="tx-ctx-item tx-ctx-item-sub" role="menuitem" aria-haspopup="menu" data-ctx-sub="flag" data-testid="tx-ctx-flag">
          <span>Flag</span><span class="tx-ctx-arrow" aria-hidden="true">▸</span>
        </button>
        <button type="button" class="tx-ctx-item tx-ctx-item-sub" role="menuitem" aria-haspopup="menu" data-ctx-sub="category" data-testid="tx-ctx-categorize">
          <span>Categorize As</span><span class="tx-ctx-arrow" aria-hidden="true">▸</span>
        </button>
        ${moveTargets.length > 0 ? `
          <button type="button" class="tx-ctx-item tx-ctx-item-sub" role="menuitem" aria-haspopup="menu" data-ctx-sub="account" data-testid="tx-ctx-move-account">
            <span>Move to Account</span><span class="tx-ctx-arrow" aria-hidden="true">▸</span>
          </button>
        ` : ''}
        ${count === 1 ? `
          <button type="button" class="tx-ctx-item" role="menuitem" data-ctx-action="edit-inline" data-testid="tx-ctx-edit-inline">Edit Inline</button>
        ` : ''}
        <div class="tx-ctx-sep"></div>
        <button type="button" class="tx-ctx-item tx-ctx-item-danger" role="menuitem" data-ctx-action="delete" data-testid="tx-ctx-delete">Delete</button>
      `;

      document.body.appendChild(menu);

      // Position viewport-safe (flip leftward/upward if near edges)
      const pad = 8;
      const mRect = menu.getBoundingClientRect();
      let left = clientX;
      let top = clientY;
      if (left + mRect.width > window.innerWidth - pad) {
        left = Math.max(pad, clientX - mRect.width);
      }
      if (top + mRect.height > window.innerHeight - pad) {
        top = Math.max(pad, window.innerHeight - mRect.height - pad);
      }
      menu.style.left = `${Math.round(left)}px`;
      menu.style.top = `${Math.round(top)}px`;

      let submenu = null;
      const closeSubmenu = () => {
        if (submenu) {
          submenu.remove();
          submenu = null;
        }
        menu.querySelectorAll('.tx-ctx-item-sub.is-open').forEach((b) => b.classList.remove('is-open'));
      };

      const positionSubmenu = (anchorBtn, subEl) => {
        const aRect = anchorBtn.getBoundingClientRect();
        const sRect = subEl.getBoundingClientRect();
        let sLeft = aRect.right + 4;
        if (sLeft + sRect.width > window.innerWidth - pad) {
          sLeft = Math.max(pad, aRect.left - sRect.width - 4);
        }
        let sTop = aRect.top - 4;
        if (sTop + sRect.height > window.innerHeight - pad) {
          sTop = Math.max(pad, window.innerHeight - sRect.height - pad);
        }
        subEl.style.left = `${Math.round(sLeft)}px`;
        subEl.style.top = `${Math.round(sTop)}px`;
      };

      const openFlagSubmenu = (anchorBtn) => {
        closeSubmenu();
        anchorBtn.classList.add('is-open');
        submenu = document.createElement('div');
        submenu.className = 'tx-context-menu tx-ctx-submenu tx-ctx-flag-submenu';
        submenu.setAttribute('role', 'menu');
        submenu.setAttribute('data-testid', 'tx-ctx-flag-submenu');
        submenu.innerHTML = `
          <div class="tx-ctx-sub-list">
            ${TX_FLAG_OPTIONS.map((f) => `
              <button type="button" class="tx-ctx-item tx-ctx-flag-opt" role="menuitem" data-ctx-pick-flag="${escapeAttr(f.value)}" data-testid="tx-ctx-flag-opt-${escapeAttr(f.value.toLowerCase())}">
                <span class="tx-flag-opt-left">
                  <span class="tx-flag-swatch" style="background:${f.color};"></span>
                  <span>${escapeHtml(f.label)}</span>
                </span>
              </button>
            `).join('')}
            <div class="tx-ctx-sep"></div>
            <button type="button" class="tx-ctx-item tx-ctx-flag-opt" role="menuitem" data-ctx-pick-flag="" data-testid="tx-ctx-flag-opt-none">
              <span class="tx-flag-opt-left">
                <span class="tx-flag-swatch tx-flag-swatch-none"></span>
                <span>Remove Flag</span>
              </span>
            </button>
          </div>
        `;
        document.body.appendChild(submenu);
        positionSubmenu(anchorBtn, submenu);

        submenu.querySelectorAll('[data-ctx-pick-flag]').forEach((btn) => {
          btn.addEventListener('click', async () => {
            const flagVal = btn.getAttribute('data-ctx-pick-flag') || '';
            closeActiveContextMenu();
            try {
              const updated = await api.bulkUpdateTransactions(budget.id, ids, { flag: flagVal });
              selectedTxIds.clear();
              lastCheckedTxId = null;
              showToast(
                flagVal
                  ? `Flagged ${updated} transaction${updated === 1 ? '' : 's'} as ${flagVal}`
                  : `Removed flag from ${updated} transaction${updated === 1 ? '' : 's'}`,
                'success'
              );
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Failed to update flag', 'error');
            }
          });
        });
      };

      const openCategorySubmenu = (anchorBtn) => {
        closeSubmenu();
        anchorBtn.classList.add('is-open');
        submenu = document.createElement('div');
        submenu.className = 'tx-context-menu tx-ctx-submenu';
        submenu.setAttribute('role', 'menu');
        submenu.setAttribute('data-testid', 'tx-ctx-category-submenu');
        submenu.innerHTML = `
          <div class="tx-ctx-search-wrap">
            <input type="text" class="input input-sm tx-ctx-search" placeholder="Filter categories…" data-testid="tx-ctx-cat-search" />
          </div>
          <div class="tx-ctx-sub-list" data-ctx-cat-list></div>
        `;
        document.body.appendChild(submenu);

        const listEl = submenu.querySelector('[data-ctx-cat-list]');
        const searchInp = submenu.querySelector('.tx-ctx-search');

        const renderCats = (q = '') => {
          const needle = q.trim().toLowerCase();
          const filtered = needle
            ? catEntries.filter((c) => c.label.toLowerCase().includes(needle) || c.group.toLowerCase().includes(needle))
            : catEntries;
          if (filtered.length === 0) {
            listEl.innerHTML = '<div class="tx-ctx-empty">No matching categories</div>';
            return;
          }
          let html = '';
          let lastGroup = null;
          for (const item of filtered.slice(0, 120)) {
            if (item.group && item.group !== lastGroup) {
              html += `<div class="tx-ctx-group-label">${escapeHtml(item.group)}</div>`;
              lastGroup = item.group;
            }
            html += `<button type="button" class="tx-ctx-item" role="menuitem" data-ctx-pick-cat="${escapeAttr(item.id)}" data-testid="tx-ctx-cat-opt-${escapeAttr(item.id || 'none')}">${escapeHtml(item.label)}</button>`;
          }
          listEl.innerHTML = html;
          listEl.querySelectorAll('[data-ctx-pick-cat]').forEach((btn) => {
            btn.addEventListener('click', async () => {
              const catId = btn.getAttribute('data-ctx-pick-cat') || '';
              closeActiveContextMenu();
              try {
                const updated = await api.bulkUpdateTransactions(budget.id, ids, { categoryId: catId });
                selectedTxIds.clear();
                lastCheckedTxId = null;
                showToast(`Categorized ${updated} transaction${updated === 1 ? '' : 's'}`, 'success');
                await onDataMutated();
              } catch (err) {
                showToast(err.message || 'Failed to categorize transactions', 'error');
              }
            });
          });
        };

        renderCats('');
        positionSubmenu(anchorBtn, submenu);
        searchInp?.addEventListener('input', (ev) => renderCats(ev.target.value));
        searchInp?.focus();
      };

      const openAccountSubmenu = (anchorBtn) => {
        closeSubmenu();
        anchorBtn.classList.add('is-open');
        submenu = document.createElement('div');
        submenu.className = 'tx-context-menu tx-ctx-submenu';
        submenu.setAttribute('role', 'menu');
        submenu.setAttribute('data-testid', 'tx-ctx-account-submenu');
        submenu.innerHTML = `
          <div class="tx-ctx-sub-list">
            ${moveTargets.map((a) => `
              <button type="button" class="tx-ctx-item" role="menuitem" data-ctx-pick-acc="${escapeAttr(a.id)}" data-testid="tx-ctx-acc-opt-${escapeAttr(a.id)}">
                ${escapeHtml(a.name)} <span class="mono-meta">(${escapeHtml((a.currencyCode || baseCcy).toUpperCase())})</span>
              </button>
            `).join('')}
          </div>
        `;
        document.body.appendChild(submenu);
        positionSubmenu(anchorBtn, submenu);

        submenu.querySelectorAll('[data-ctx-pick-acc]').forEach((btn) => {
          btn.addEventListener('click', async () => {
            const targetAccId = btn.getAttribute('data-ctx-pick-acc');
            if (!targetAccId) return;
            closeActiveContextMenu();
            if (hasReconciled) {
              const ok = await confirmModifyReconciled();
              if (!ok) return;
            }
            try {
              const moved = await api.bulkUpdateTransactions(budget.id, ids, { accountId: targetAccId });
              selectedTxIds.clear();
              lastCheckedTxId = null;
              const targetName = moveTargets.find((a) => a.id === targetAccId)?.name || 'account';
              showToast(`Moved ${moved} transaction${moved === 1 ? '' : 's'} to ${targetName}`, 'success');
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Failed to move transactions', 'error');
            }
          });
        });
      };

      const onOutsideMouseDown = (ev) => {
        if (menu.contains(ev.target) || (submenu && submenu.contains(ev.target))) return;
        closeActiveContextMenu();
      };
      const onKeyDown = (ev) => {
        if (ev.key === 'Escape') {
          ev.preventDefault();
          ev.stopPropagation();
          closeActiveContextMenu();
        }
      };
      const onScroll = (ev) => {
        if (menu.contains(ev.target) || (submenu && submenu.contains(ev.target))) return;
        closeActiveContextMenu();
      };
      const onResize = () => closeActiveContextMenu();

      activeContextMenuCleanup = () => {
        closeSubmenu();
        menu.remove();
        document.removeEventListener('mousedown', onOutsideMouseDown, true);
        document.removeEventListener('keydown', onKeyDown, true);
        document.removeEventListener('scroll', onScroll, true);
        window.removeEventListener('resize', onResize);
      };

      document.addEventListener('mousedown', onOutsideMouseDown, true);
      document.addEventListener('keydown', onKeyDown, true);
      document.addEventListener('scroll', onScroll, true);
      window.addEventListener('resize', onResize);

      const flagSubBtn = menu.querySelector('[data-ctx-sub="flag"]');
      const catSubBtn = menu.querySelector('[data-ctx-sub="category"]');
      const accSubBtn = menu.querySelector('[data-ctx-sub="account"]');
      flagSubBtn?.addEventListener('click', (ev) => openFlagSubmenu(ev.currentTarget));
      flagSubBtn?.addEventListener('mouseenter', (ev) => openFlagSubmenu(ev.currentTarget));
      catSubBtn?.addEventListener('click', (ev) => openCategorySubmenu(ev.currentTarget));
      catSubBtn?.addEventListener('mouseenter', (ev) => openCategorySubmenu(ev.currentTarget));
      accSubBtn?.addEventListener('click', (ev) => openAccountSubmenu(ev.currentTarget));
      accSubBtn?.addEventListener('mouseenter', (ev) => openAccountSubmenu(ev.currentTarget));
      menu.querySelectorAll('.tx-ctx-item:not([data-ctx-sub])').forEach((btn) => {
        btn.addEventListener('mouseenter', () => closeSubmenu());
      });

      menu.querySelectorAll('[data-ctx-action]').forEach((btn) => {
        btn.addEventListener('click', async () => {
          const action = btn.getAttribute('data-ctx-action');
          closeActiveContextMenu();
          if (action === 'mark-cleared' || action === 'mark-uncleared') {
            const nextStatus = action === 'mark-cleared' ? 'Cleared' : 'Uncleared';
            if (hasReconciled) {
              const ok = await confirmModifyReconciled();
              if (!ok) return;
            }
            try {
              const updated = await api.bulkUpdateTransactions(budget.id, ids, { cleared: nextStatus });
              selectedTxIds.clear();
              lastCheckedTxId = null;
              showToast(`Updated ${updated} transaction${updated === 1 ? '' : 's'} to ${nextStatus}`, 'success');
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Status update failed', 'error');
            }
          } else if (action === 'approve-matches') {
            try {
              const n = await api.bulkApproveImportMatches(budget.id, matchIds);
              selectedTxIds.clear();
              lastCheckedTxId = null;
              showToast(`Approved ${n} import merge${n === 1 ? '' : 's'}`, 'success');
              await onDataMutated();
              triggerHueyHop();
            } catch (err) {
              showToast(err.message || 'Approve merge failed', 'error');
            }
          } else if (action === 'reject-matches') {
            try {
              const n = await api.bulkRejectImportMatches(budget.id, matchIds);
              selectedTxIds.clear();
              lastCheckedTxId = null;
              showToast(`Kept ${n} pair${n === 1 ? '' : 's'} separate`, 'info');
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Keep separate failed', 'error');
            }
          } else if (action === 'edit-inline' && selectedTxs.length === 1) {
            const t = selectedTxs[0];
            if (t.assetKind === 'security') {
              if (isSecurityRegister) {
                startSecInlineEdit(t, 'units');
                return;
              }
              const pos = positions.find((p) => p.id === t.positionId) || activePosition;
              openSecurityTxModal({ budget, position: pos, tx: t, onSaved: onDataMutated });
              return;
            }
            inlineEdit = createInlineEditState(t, 'payee', accounts);
            inlineDrawerTxId = t.id;
            draw(container, ctx, activeAccount);
          } else if (action === 'delete') {
            const ok = await confirmDialog({
              title: `Delete ${ids.length} Transaction${ids.length === 1 ? '' : 's'}`,
              message: `Permanently delete ${ids.length} selected transaction${ids.length === 1 ? '' : 's'} (including any split lines and linked transfer peers)?`,
              confirmLabel: 'Delete',
              danger: true,
            });
            if (!ok) return;
            try {
              const deleted = await api.bulkDeleteTransactions(budget.id, ids);
              selectedTxIds.clear();
              lastCheckedTxId = null;
              inlineEdit = null;
              inlineDrawerTxId = null;
              showToast(`Deleted ${deleted} transaction${deleted === 1 ? '' : 's'}`, 'info');
              await onDataMutated();
            } catch (err) {
              showToast(err.message || 'Delete failed', 'error');
            }
          }
        });
      });
    };

    container.querySelectorAll('tr.tx-row[data-tx-id]').forEach((row) => {
      row.addEventListener('contextmenu', (e) => {
        const txId = row.getAttribute('data-tx-id');
        if (!txId) return;
        e.preventDefault();
        e.stopPropagation();
        if (!selectedTxIds.has(txId)) {
          selectedTxIds.clear();
          selectedTxIds.add(txId);
          lastCheckedTxId = txId;
          draw(container, ctx, activeAccount);
        }
        openTxContextMenu(e.clientX, e.clientY);
      });
    });

    // Click any cell on a transaction row (outside checkbox/CLR/buttons) to edit inline across all columns
    // Shift+Click selects all visible rows between the last selected row and this row; Cmd/Ctrl+Click toggles selection.
    container.querySelectorAll('tr.tx-row-clickable').forEach((row) => {
      row.addEventListener('mousedown', (e) => {
        if (e.shiftKey) e.preventDefault();
      });
      row.addEventListener('click', (e) => {
        if (e.target.closest('button, a, input, select, label, .col-select, .col-flag, .col-cleared')) return;
        const txId = row.getAttribute('data-tx-id');
        if (!txId) return;
        if (e.shiftKey) {
          e.preventDefault();
          window.getSelection?.()?.removeAllRanges();
          const ids = getVisibleTxOrderIds();
          if (lastCheckedTxId) {
            const a = ids.indexOf(lastCheckedTxId);
            const b = ids.indexOf(txId);
            if (a >= 0 && b >= 0) {
              const [lo, hi] = a < b ? [a, b] : [b, a];
              for (let i = lo; i <= hi; i += 1) selectedTxIds.add(ids[i]);
            } else {
              selectedTxIds.add(txId);
            }
          } else {
            selectedTxIds.add(txId);
          }
          lastCheckedTxId = txId;
          draw(container, ctx, activeAccount);
          return;
        }
        if (e.metaKey || e.ctrlKey) {
          e.preventDefault();
          if (selectedTxIds.has(txId)) selectedTxIds.delete(txId);
          else selectedTxIds.add(txId);
          lastCheckedTxId = txId;
          draw(container, ctx, activeAccount);
          return;
        }
        const tx = loadedTransactions.find((t) => t.id === txId);
        if (!tx) return;
        if (tx.assetKind === 'security') {
          if (isSecurityRegister) {
            const secTd = e.target.closest('td');
            let secFocus = 'units';
            if (secTd?.classList.contains('col-date')) secFocus = 'date';
            else if (secTd?.classList.contains('col-payee')) secFocus = 'payee';
            else if (secTd?.classList.contains('col-memo')) secFocus = 'memo';
            else if (secTd?.getAttribute('data-sec-col') === 'price') secFocus = 'price';
            else if (secTd?.classList.contains('col-amount')) secFocus = 'value';
            startSecInlineEdit(tx, secFocus);
            return;
          }
          const pos = positions.find((p) => p.id === tx.positionId) || activePosition;
          openSecurityTxModal({ budget, position: pos, tx, onSaved: onDataMutated });
          return;
        }

        const td = e.target.closest('td');
        let focusCol = 'payee';
        if (td?.classList.contains('col-date')) focusCol = 'date';
        else if (td?.classList.contains('col-account')) focusCol = 'account';
        else if (td?.classList.contains('col-payee')) focusCol = 'payee';
        else if (td?.classList.contains('col-category')) focusCol = 'category';
        else if (td?.classList.contains('col-memo')) focusCol = 'memo';
        else if (td?.classList.contains('col-amount')) focusCol = 'amount';

        inlineEdit = createInlineEditState(tx, focusCol, accounts);
        inlineDrawerTxId = txId;
        draw(container, ctx, activeAccount);
      });
    });

    // Bind inline full-row edit + drawer events when a row is being edited
    if (inlineEdit) {
      const openTx = loadedTransactions.find((t) => t.id === inlineEdit.txId);
      const editRow = container.querySelector('tr.tx-row-editing');
      const drawer = container.querySelector('tr.tx-inline-drawer-row');
      if (openTx && editRow) {
        bindInlineEditEvents(editRow, drawer, openTx, container, ctx, activeAccount);
      }
      if (openTx && drawer) {
        bindInlineDrawerEvents(drawer, openTx, container, ctx, activeAccount);
      }
    } else if (inlineDrawerTxId) {
      const openTx = loadedTransactions.find((t) => t.id === inlineDrawerTxId);
      const drawer = container.querySelector('tr.tx-inline-drawer-row');
      if (openTx && drawer) {
        bindInlineDrawerEvents(drawer, openTx, container, ctx, activeAccount);
      }
    }

    // Bind Security Register in-place row edit (units / unit price / value auto-calc, memo, cleared, Enter/Esc)
    if (secInlineEdit && isSecurityRegister && activePosition) {
      const se = secInlineEdit;
      const secTx = loadedTransactions.find((t) => t.id === se.txId);
      const secRow = container.querySelector('tr.tx-sec-row-editing');
      if (secTx && secRow) {
        const prec = secTx.assetPrecision ?? activePosition.precision ?? 4;
        const field = (k) => secRow.querySelector(`[data-sec-ie="${k}"]`);
        const unitsEl = field('units');
        const priceEl = field('price');
        const valueEl = field('value');
        const strictNum = (el) => {
          const s = (el?.value || '').trim().replace(/,/g, '');
          if (!s || !/^[+-]?(?:\d+\.?\d*|\.\d+)$/.test(s)) return null;
          const n = Number.parseFloat(s);
          return Number.isFinite(n) ? n : null;
        };
        const syncSecState = () => {
          se.date = field('date')?.value || se.date;
          se.payeeName = field('payee')?.value ?? se.payeeName;
          se.unitsStr = unitsEl?.value ?? se.unitsStr;
          se.priceStr = priceEl?.value ?? se.priceStr;
          se.valueStr = valueEl?.value ?? se.valueStr;
          se.memo = field('memo')?.value ?? se.memo;
        };
        const showSecErr = (msg) => {
          se.error = msg;
          const el = container.querySelector('#sec-ie-error');
          if (el) {
            el.textContent = msg;
            el.classList.toggle('hidden', !msg);
          }
        };
        unitsEl?.addEventListener('input', () => {
          const u = strictNum(unitsEl);
          const p = strictNum(priceEl);
          if (u !== null && p !== null) valueEl.value = (u * p).toFixed(2);
          syncSecState();
        });
        priceEl?.addEventListener('input', () => {
          const u = strictNum(unitsEl);
          const p = strictNum(priceEl);
          if (u !== null && p !== null) valueEl.value = (u * p).toFixed(2);
          syncSecState();
        });
        valueEl?.addEventListener('input', () => {
          const u = strictNum(unitsEl);
          const p = strictNum(priceEl);
          const v = strictNum(valueEl);
          if (v !== null && u !== null && u !== 0) priceEl.value = Math.abs(v / u).toFixed(4);
          else if (v !== null && p !== null && p > 0) unitsEl.value = (v / p).toFixed(Math.min(prec, 6));
          syncSecState();
        });
        ['date', 'payee', 'memo'].forEach((k) => field(k)?.addEventListener('input', syncSecState));

        const cancelSec = () => {
          secInlineEdit = null;
          draw(container, ctx, activeAccount);
        };
        const saveSec = async () => {
          if (se.saving) return;
          syncSecState();
          const isReval = Number(secTx.quantityScaled || 0) === 0 && Number(secTx.baseAmountMinor || 0) !== 0;
          const isTransferRow = Boolean(secTx.transferAccountId || secTx.transferPositionId);
          if (!/^\d{4}-\d{2}-\d{2}$/.test(String(se.date || '').trim())) {
            showSecErr('Enter a valid date (YYYY-MM-DD).');
            field('date')?.focus();
            return;
          }
          let qtyScaled = secTx.quantityScaled ?? 0;
          let priceMicros = secTx.unitPriceMicros ?? 0;
          if (!isReval) {
            qtyScaled = parseDecimalToScaled(se.unitsStr, prec);
            if (qtyScaled === null) {
              showSecErr('Enter a valid numeric unit quantity.');
              unitsEl?.focus();
              return;
            }
            const rawPrice = String(se.priceStr || '').trim();
            if (rawPrice === '') {
              priceMicros = 0;
            } else {
              const p = strictNum(priceEl);
              if (p === null || p < 0) {
                showSecErr('Enter a valid non-negative unit price.');
                priceEl?.focus();
                return;
              }
              priceMicros = Math.round(p * 1e6);
            }
          }
          if (secTx.cleared === 'Reconciled') {
            const ok = await confirmModifyReconciled();
            if (!ok) return;
          }
          se.saving = true;
          showSecErr('');
          const saveBtn = container.querySelector('[data-sec-ie-save]');
          if (saveBtn) {
            saveBtn.disabled = true;
            saveBtn.textContent = 'Saving…';
          }
          try {
            await api.saveTransaction({
              id: secTx.id,
              budgetId: budget.id,
              accountId: secTx.accountId || activePosition.accountId || '',
              positionId: secTx.positionId || activePosition.id || '',
              date: String(se.date).trim(),
              amount: 0,
              quantityScaled: qtyScaled,
              unitPriceMicros: priceMicros,
              payeeName: isTransferRow ? '' : String(se.payeeName || '').trim(),
              categoryId: secTx.categoryId || '',
              memo: String(se.memo || '').trim(),
              cleared: se.cleared || 'Uncleared',
              flag: secTx.flag || '',
              transferAccountId: secTx.transferAccountId || '',
              transferPositionId: secTx.transferPositionId || '',
            });
            secInlineEdit = null;
            showToast(`Updated ${activePosition.assetCode} transaction`, 'success');
            await onDataMutated();
          } catch (err) {
            se.saving = false;
            if (saveBtn) {
              saveBtn.disabled = false;
              saveBtn.textContent = 'Save';
            }
            showSecErr(err.message || 'Failed to save transaction.');
          }
        };

        container.querySelector('[data-sec-ie-save]')?.addEventListener('click', saveSec);
        container.querySelector('[data-sec-ie-cancel]')?.addEventListener('click', cancelSec);
        secRow.querySelector('[data-sec-ie-cleared]')?.addEventListener('click', async (e) => {
          e.preventDefault();
          e.stopPropagation();
          if (se.cleared === 'Reconciled') {
            const ok = await confirmModifyReconciled();
            if (!ok) return;
          }
          syncSecState();
          se.cleared = nextClearedState(se.cleared);
          draw(container, ctx, activeAccount);
        });
        secRow.addEventListener('keydown', (e) => {
          const hasOpenPopup = Boolean(document.querySelector('.huey-select-popover, .payee-ac-menu, .huey-date-popover'));
          if (e.key === 'Escape') {
            if (hasOpenPopup) return;
            e.preventDefault();
            e.stopPropagation();
            cancelSec();
          } else if (e.key === 'Enter') {
            if (hasOpenPopup) return;
            if (e.target.closest('button')) return;
            e.preventDefault();
            saveSec();
          }
        });
        const focusEl = field(se.focusCol) || unitsEl || field('memo');
        if (focusEl && !focusEl.disabled) {
          focusEl.focus();
          focusEl.select?.();
        }
        se.focusCol = 'units';
      }
    }

    container.querySelectorAll('[data-toggle-cleared]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const txId = btn.getAttribute('data-toggle-cleared');
        const curState = btn.getAttribute('data-cleared-state') || loadedTransactions.find((t) => t.id === txId)?.cleared;
        if (curState === 'Reconciled') {
          const ok = await confirmModifyReconciled();
          if (!ok) return;
        }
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
        if (tx.assetKind === 'security') {
          if (isSecurityRegister) {
            startSecInlineEdit(tx, 'units');
            return;
          }
          const pos = positions.find((p) => p.id === tx.positionId) || activePosition;
          openSecurityTxModal({ budget, position: pos, tx, onSaved: onDataMutated });
          return;
        }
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

    const applyQaPayeeCategoryAutoFill = () => {
      const qaCatSel = container.querySelector('#qa-category-select');
      if (!qaCatSel || qaCatSel.disabled || qa.categoryId) return;
      const suggested = findLastCategoryForPayee(qa.payeeName, qa.accountId, loadedTransactions);
      if (!suggested) return;
      if (Array.from(qaCatSel.options).some((o) => o.value === suggested)) {
        qa.categoryId = suggested;
        qaCatSel.value = suggested;
        qaCatSel.dispatchEvent(new Event('change', { bubbles: true }));
      }
    };

    const qaPayeeInput = container.querySelector('#qa-payee-input');
    attachPayeeAutocomplete(
      qaPayeeInput,
      buildInlinePayeeOptions(ctx.payees, ctx.accounts, qa.accountId),
      {
        onSelect: (val) => {
          const targetAcc = resolveTransferTargetFromPayee(val, ctx.accounts, qa.accountId);
          if (targetAcc) {
            qa.mode = 'transfer';
            qa.transferAccountId = targetAcc.id;
            qa.payeeName = '';
            syncPairFX(false);
            draw(container, ctx, activeAccount);
          } else {
            qa.payeeName = val;
            applyQaPayeeCategoryAutoFill();
          }
        },
      }
    );
    qaPayeeInput?.addEventListener('input', (e) => {
      qa.payeeName = e.target.value;
    });
    qaPayeeInput?.addEventListener('blur', applyQaPayeeCategoryAutoFill);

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
            const qaActivePos = ctx.selectedPositionId
              ? (ctx.positions || []).find((p) => p.id === ctx.selectedPositionId) || null
              : null;
            const activeCashPosId = (qaActivePos && qaActivePos.assetKind === 'cash' && qa.accountId === qaActivePos.accountId)
              ? qaActivePos.id
              : '';
            const sameBudget = !transferNeedsCategoryByScope(ctx.positions, activeCashPosId, src, '', subDst);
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

      // Fallback: if user typed "Transfer : <Account>" manually + Enter without clicking the menu
      let effectiveIsTransfer = isTransfer;
      let effectiveTransferAccountId = qa.transferAccountId;
      let effectiveDst = dst;
      let effectiveDstCcy = dstCcy;
      if (!effectiveIsTransfer && !qa.splitEnabled) {
        const manualTarget = resolveTransferTargetFromPayee(qa.payeeName, accounts, qa.accountId);
        if (manualTarget) {
          effectiveIsTransfer = true;
          effectiveTransferAccountId = manualTarget.id;
          effectiveDst = manualTarget;
          effectiveDstCcy = (manualTarget.currencyCode || srcCcy).toUpperCase();
        }
      }

      const qaActivePos = ctx.selectedPositionId
        ? (ctx.positions || []).find((p) => p.id === ctx.selectedPositionId) || null
        : null;
      const activeCashPosId = (qaActivePos && qaActivePos.assetKind === 'cash' && qa.accountId === qaActivePos.accountId)
        ? qaActivePos.id
        : '';

      if (effectiveIsTransfer) {
        if (!effectiveTransferAccountId || effectiveTransferAccountId === qa.accountId) {
          showErr('Select a different counterparty account.');
          return;
        }
        const sameBudget = !transferNeedsCategoryByScope(ctx.positions, activeCashPosId, src, '', effectiveDst);
        if (sameBudget) categoryId = '';
        if (effectiveDstCcy !== srcCcy) {
          const pr = isTransfer ? parsePositiveRate(qa.fxRateStr) : getCrossRate(fxRates, srcCcy, effectiveDstCcy, baseCcy);
          const pt = isTransfer ? parseMoneyToMilliunits(qa.fxTargetStr) : Math.round(Math.abs(signedAmount) * (pr || 1));
          if (pr === null || pt === null || Math.abs(pt) === 0) {
            showErr(`Enter valid positive FX rate & resolved ${effectiveDstCcy} amount.`);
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
          positionId: activeCashPosId,
          date: qa.date || todayISO(),
          amount: signedAmount,
          payeeName: effectiveIsTransfer ? '' : qa.payeeName.trim(),
          categoryId,
          memo: qa.memo.trim(),
          cleared: qa.cleared || 'Uncleared',
          flag: '',
          transferAccountId: effectiveIsTransfer ? effectiveTransferAccountId : '',
          exchangeRate,
          transferAmount,
          subTransactions: qa.splitEnabled ? subTransactions : [],
        });
        showToast(effectiveIsTransfer ? 'Transfer recorded' : 'Transaction recorded', 'success');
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

    // Keyboard-first column navigation on quick-add row:
    // Enter advances column-by-column and saves on the final amount column; Tab/Shift+Tab step cleanly.
    const QA_COL_SELECTORS = [
      '#qa-date-input',
      '#qa-account-select',
      '#qa-payee-input',
      '#qa-transfer-select',
      '#qa-category-select',
      '#qa-memo-input',
      '#qa-outflow-input',
      '#qa-inflow-input',
    ];
    const qaMainRow = container.querySelector('tr.tx-quick-add-row');
    if (qaMainRow) {
      qaMainRow.addEventListener('huey-payee-commit', (e) => {
        stepRowColumn(qaMainRow, QA_COL_SELECTORS, e.target, +1);
      });
      qaMainRow.addEventListener('huey-select-commit', (e) => {
        stepRowColumn(qaMainRow, QA_COL_SELECTORS, e.target, +1);
      });
      qaMainRow.addEventListener('huey-select-tab', (e) => {
        if (stepRowColumn(qaMainRow, QA_COL_SELECTORS, e.target, e.detail?.shiftKey ? -1 : +1)) {
          e.preventDefault();
        }
      });
    }

    const qaRows = container.querySelectorAll('tr.tx-quick-add-row, tr.tx-quick-add-bar');
    qaRows.forEach((tr) => {
      tr.addEventListener('keydown', (e) => {
        const hasOpenPopup = Boolean(document.querySelector('.huey-select-popover, .payee-ac-menu'));
        if (e.key === 'Escape') {
          if (hasOpenPopup) return;
          e.preventDefault();
          cancelQuickAdd();
        } else if (e.key === 'Tab' && tr === qaMainRow) {
          if (stepRowColumn(qaMainRow, QA_COL_SELECTORS, e.target, e.shiftKey ? -1 : +1)) {
            e.preventDefault();
          }
        } else if (e.key === 'Enter' && e.target.tagName === 'INPUT') {
          if (hasOpenPopup) return;
          e.preventDefault();
          const isAmountField = e.target.id === 'qa-outflow-input' || e.target.id === 'qa-inflow-input';
          if (isAmountField || !qaMainRow || !stepRowColumn(qaMainRow, QA_COL_SELECTORS, e.target, +1)) {
            submitQuickAdd({ keepOpen: false });
          }
        }
      });
    });
  }

  function bindInlineEditEvents(editRow, drawer, tx, container, ctx, activeAccount) {
    const { budget, accounts, payees, fxRates, onDataMutated } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const ie = inlineEdit;
    if (!ie) return;

    const dateInput = editRow.querySelector('#ie-date');
    const accSelect = editRow.querySelector('#ie-account');
    const payeeInput = editRow.querySelector('#ie-payee');
    const catSelect = editRow.querySelector('#ie-category');
    const memoInput = editRow.querySelector('#ie-memo');
    const amtInput = editRow.querySelector('#ie-amount');
    const clrBtn = editRow.querySelector('[data-ie-toggle-cleared]');

    const syncTransferUi = () => {
      const positionsList = ctx.positions || [];
      const srcAcc = (accounts || []).find((a) => a.id === ie.accountId) || null;
      const keepPosId = (ie.accountId || tx.accountId) === tx.accountId ? (tx.positionId || '') : '';
      const hasExistingSplits = Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0;
      const payeeUnchanged = String(ie.payeeName || '').trim() === String(ie.initPayeeName || '').trim();
      const preserveTransfer = Boolean(tx.transferAccountId || tx.transferPositionId) && payeeUnchanged;
      const preserveSplit = hasExistingSplits && payeeUnchanged && !preserveTransfer;
      const targetAcc = preserveTransfer
        ? ((accounts || []).find((a) => a.id === tx.transferAccountId) || null)
        : (preserveSplit ? null : resolveTransferTargetFromPayee(ie.payeeName, accounts, ie.accountId));
      const targetPosId = preserveTransfer
        ? (tx.transferPositionId || '')
        : (targetAcc && targetAcc.id === tx.transferAccountId ? (tx.transferPositionId || '') : '');
      const isTransfer = Boolean(preserveTransfer || targetAcc);
      const needsCat = !isTransfer || transferNeedsCategoryByScope(positionsList, keepPosId, srcAcc, targetPosId, targetAcc);
      const hasSplitPill = Boolean(editRow.querySelector('[data-ie-toggle-split]'));
      if (hasExistingSplits && Boolean(targetAcc) === hasSplitPill) {
        ie.focusCol = 'payee';
        draw(container, ctx, activeAccount);
        return;
      }
      if (catSelect) {
        catSelect.disabled = !needsCat;
        if (!needsCat) {
          catSelect.dataset.catNotNeeded = '1';
          catSelect.innerHTML = '<option value="" selected>Category not needed</option>';
          catSelect.value = '';
          ie.categoryId = '';
          catSelect.dispatchEvent(new Event('change', { bubbles: true }));
        } else if (catSelect.dataset.catNotNeeded === '1' || catSelect.options.length <= 1) {
          delete catSelect.dataset.catNotNeeded;
          catSelect.innerHTML = buildCategorySelectOptions(ctx.categoryGroups || [], ie.categoryId);
          catSelect.value = ie.categoryId || '';
          catSelect.dispatchEvent(new Event('change', { bubbles: true }));
        }
      }
      const splitBtn = drawer?.querySelector('[data-ie-toggle-split]');
      if (splitBtn) {
        splitBtn.disabled = Boolean(targetAcc);
      }
      const transferHint = drawer?.querySelector('[data-testid="ie-transfer-hint"]');
      if (transferHint) {
        if (targetAcc) {
          const dstCcy = (targetAcc.currencyCode || baseCcy).toUpperCase();
          transferHint.innerHTML = `<span class="swiss-pill swiss-pill-red">TRANSFER</span> ⇄ ${escapeHtml(targetAcc.name)} (${escapeHtml(dstCcy)})`;
          transferHint.classList.remove('hidden');
        } else {
          transferHint.innerHTML = '';
          transferHint.classList.add('hidden');
        }
      }
    };

    const applyInlinePayeeCategoryAutoFill = () => {
      if (!catSelect || catSelect.disabled || ie.categoryId) return;
      const suggested = findLastCategoryForPayee(ie.payeeName, ie.accountId, loadedTransactions, tx.id);
      if (!suggested) return;
      if (Array.from(catSelect.options).some((o) => o.value === suggested)) {
        ie.categoryId = suggested;
        catSelect.value = suggested;
        catSelect.dispatchEvent(new Event('change', { bubbles: true }));
      }
    };

    if (payeeInput) {
      attachPayeeAutocomplete(
        payeeInput,
        buildInlinePayeeOptions(payees, accounts, ie.accountId),
        {
          onSelect: (val) => {
            ie.payeeName = val;
            syncTransferUi();
            applyInlinePayeeCategoryAutoFill();
          },
        }
      );
      payeeInput.addEventListener('input', (e) => {
        ie.payeeName = e.target.value;
        syncTransferUi();
      });
      payeeInput.addEventListener('blur', applyInlinePayeeCategoryAutoFill);
    }

    dateInput?.addEventListener('input', (e) => { ie.date = e.target.value; });
    accSelect?.addEventListener('change', (e) => {
      ie.accountId = e.target.value;
      ie.focusCol = 'account';
      draw(container, ctx, activeAccount);
    });
    catSelect?.addEventListener('change', (e) => { ie.categoryId = e.target.value; });
    memoInput?.addEventListener('input', (e) => { ie.memo = e.target.value; });
    amtInput?.addEventListener('input', (e) => {
      ie.amountStr = e.target.value;
      if (ie.splitOpen && drawer) {
        const parsed = parseMoneyToMilliunits(ie.amountStr);
        if (parsed !== null) {
          const srcAcc = (accounts || []).find((a) => a.id === ie.accountId) || null;
          const rowCcy = (srcAcc?.currencyCode || tx.accountCurrency || baseCcy).toUpperCase();
          const lines = inlineDrafts.get(tx.id) || [];
          let alloc = 0;
          for (const ln of lines) {
            const v = parseMoneyToMilliunits(ln.amountStr);
            if (v !== null) alloc += v;
          }
          const parentAbs = Math.abs(parsed);
          const rem = parentAbs - alloc;
          const totalEl = drawer.querySelector('[data-testid="inline-split-total"]');
          const remEl = drawer.querySelector('[data-testid="inline-split-remaining"]');
          if (totalEl) totalEl.textContent = formatMoney(parentAbs, rowCcy);
          if (remEl) {
            remEl.textContent = formatMoney(rem, rowCcy);
            remEl.classList.remove('text-emerald', 'text-red', 'text-muted');
            remEl.classList.add(rem === 0 && alloc > 0 ? 'text-emerald' : (rem !== 0 ? 'text-red' : 'text-muted'));
          }
        }
      }
    });

    clrBtn?.addEventListener('click', async (e) => {
      e.preventDefault();
      e.stopPropagation();
      if (ie.cleared === 'Reconciled') {
        const ok = await confirmModifyReconciled();
        if (!ok) return;
      }
      ie.cleared = nextClearedState(ie.cleared);
      const st = ie.cleared;
      clrBtn.classList.remove('clr-uncleared', 'clr-cleared', 'clr-reconciled');
      clrBtn.classList.add(st === 'Reconciled' ? 'clr-reconciled' : (st === 'Cleared' ? 'clr-cleared' : 'clr-uncleared'));
      clrBtn.innerHTML = st === 'Reconciled' ? RECONCILED_LOCK_SVG : (st === 'Cleared' ? 'C' : 'U');
      clrBtn.setAttribute('aria-label', st);
      clrBtn.setAttribute('title', `Status: ${st}. Click to cycle U → C → Reconciled.`);
    });

    const cancelInlineEdit = () => {
      closeActivePayeeAutocomplete();
      inlineEdit = null;
      inlineDrawerTxId = null;
      inlineDrafts.delete(tx.id);
      draw(container, ctx, activeAccount);
    };

    const showInlineErr = (msg) => {
      ie.error = msg;
      const errEl = drawer?.querySelector('#ie-error');
      if (errEl) {
        errEl.textContent = msg;
        errEl.classList.remove('hidden');
      }
    };

    const saveInlineEdit = async () => {
      if (ie.saving) return;
      const dateVal = String(ie.date || '').trim();
      if (!/^\d{4}-\d{2}-\d{2}$/.test(dateVal)) {
        showInlineErr('Enter a valid date (YYYY-MM-DD).');
        dateInput?.focus();
        return;
      }
      const parsedAmount = parseMoneyToMilliunits(ie.amountStr);
      if (parsedAmount === null) {
        showInlineErr('Enter a valid numeric amount (e.g. -42.50 or 1200.00).');
        amtInput?.focus();
        return;
      }

      const positionsList = ctx.positions || [];
      const srcAcc = (accounts || []).find((a) => a.id === ie.accountId) || null;
      const keepPosId = (ie.accountId || tx.accountId) === tx.accountId ? (tx.positionId || '') : '';
      const hasOrigSplits = Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0;
      const existingTransfer = Boolean(tx.transferAccountId || tx.transferPositionId);
      const payeeUnchanged = String(ie.payeeName || '').trim() === String(ie.initPayeeName || '').trim();
      const canPreserveExistingTransfer = existingTransfer && payeeUnchanged && (
        (tx.transferPositionId && tx.transferPositionId !== keepPosId) ||
        (!tx.transferPositionId && tx.transferAccountId && tx.transferAccountId !== (ie.accountId || tx.accountId))
      );
      const preserveSplit = hasOrigSplits && payeeUnchanged && !canPreserveExistingTransfer;

      let targetAcc = canPreserveExistingTransfer
        ? ((accounts || []).find((a) => a.id === tx.transferAccountId) || null)
        : (preserveSplit ? null : resolveTransferTargetFromPayee(ie.payeeName, accounts, ie.accountId));
      const isTransfer = Boolean(canPreserveExistingTransfer || targetAcc);
      const resolvedTransferAccId = canPreserveExistingTransfer ? (tx.transferAccountId || '') : (targetAcc?.id || '');
      const resolvedTransferPosId = canPreserveExistingTransfer
        ? (tx.transferPositionId || '')
        : (isTransfer && targetAcc?.id === tx.transferAccountId ? (tx.transferPositionId || '') : '');
      const transferNeedsCat = isTransfer
        && transferNeedsCategoryByScope(positionsList, keepPosId, srcAcc, resolvedTransferPosId, targetAcc);

      let exchangeRate = canPreserveExistingTransfer && tx.exchangeRate > 0 ? tx.exchangeRate : 1;
      let transferAmount = canPreserveExistingTransfer && parsedAmount === tx.amount ? (tx.transferAmount || 0) : 0;
      if (isTransfer && srcAcc && targetAcc && !(canPreserveExistingTransfer && parsedAmount === tx.amount)) {
        const srcCcy = (srcAcc.currencyCode || baseCcy).toUpperCase();
        const dstCcy = (targetAcc.currencyCode || srcCcy).toUpperCase();
        if (srcCcy !== dstCcy) {
          exchangeRate = (tx.transferAccountId === targetAcc.id && tx.exchangeRate > 0)
            ? tx.exchangeRate
            : getCrossRate(fxRates, srcCcy, dstCcy, baseCcy);
          const resolvedAbs = Math.round(Math.abs(parsedAmount) * exchangeRate);
          transferAmount = parsedAmount < 0 ? resolvedAbs : -resolvedAbs;
        }
      }

      const hasExistingSplits = Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0 && !isTransfer;
      const payload = {
        id: tx.id,
        budgetId: budget.id,
        accountId: ie.accountId || tx.accountId,
        positionId: keepPosId,
        date: dateVal,
        amount: parsedAmount,
        payeeName: isTransfer ? '' : String(ie.payeeName || '').trim(),
        categoryId: hasExistingSplits ? '' : (isTransfer && !transferNeedsCat ? '' : (ie.categoryId || '')),
        memo: String(ie.memo || '').trim(),
        cleared: ie.cleared || 'Uncleared',
        flag: tx.flag || '',
        transferAccountId: resolvedTransferAccId,
        transferPositionId: resolvedTransferPosId,
        exchangeRate,
        transferAmount,
        subTransactions: hasExistingSplits ? tx.subTransactions : [],
      };

      ie.saving = true;
      ie.error = '';
      const saveBtn = drawer?.querySelector('[data-ie-save]');
      if (saveBtn) {
        saveBtn.disabled = true;
        saveBtn.textContent = 'Saving…';
      }
      try {
        closeActivePayeeAutocomplete();
        const bulkPayeeDecision = !isTransfer
          ? await promptBulkPayeeRenameIfNeeded(budget.id, tx, payload.payeeName)
          : { shouldUpdateAll: false };
        await api.saveTransaction(payload);
        if (bulkPayeeDecision.shouldUpdateAll) {
          await applyBulkPayeeRename(budget.id, bulkPayeeDecision);
        }
        inlineEdit = null;
        inlineDrawerTxId = null;
        inlineDrafts.delete(tx.id);
        showToast(
          bulkPayeeDecision.shouldUpdateAll
            ? `Updated all ${bulkPayeeDecision.totalCount} transactions to "${bulkPayeeDecision.newName}"`
            : 'Transaction updated',
          'success'
        );
        await onDataMutated();
      } catch (err) {
        ie.saving = false;
        showInlineErr(err.message || 'Failed to save transaction');
        if (saveBtn) {
          saveBtn.disabled = false;
          saveBtn.textContent = 'Save';
        }
      }
    };

    const toggleSplitPanel = () => {
      const targetAcc = resolveTransferTargetFromPayee(ie.payeeName, accounts, ie.accountId);
      if (targetAcc) return;
      ie.splitOpen = !ie.splitOpen;
      if (ie.splitOpen) {
        inlineDrafts.set(tx.id, hydrateInlineSplitLines(tx, accounts, fxRates, budget.currencyCode));
      }
      draw(container, ctx, activeAccount);
    };

    drawer?.querySelector('[data-ie-save]')?.addEventListener('click', saveInlineEdit);
    drawer?.querySelector('[data-ie-cancel]')?.addEventListener('click', cancelInlineEdit);
    drawer?.querySelector('[data-ie-toggle-split]')?.addEventListener('click', toggleSplitPanel);
    editRow.querySelector('[data-ie-toggle-split]')?.addEventListener('click', (e) => {
      e.preventDefault();
      e.stopPropagation();
      toggleSplitPanel();
    });

    const IE_COL_SELECTORS = [
      '#ie-date',
      '#ie-account',
      '#ie-payee',
      '#ie-category',
      '#ie-memo',
      '#ie-amount',
    ];

    editRow.addEventListener('huey-payee-commit', (e) => {
      applyInlinePayeeCategoryAutoFill();
      stepRowColumn(editRow, IE_COL_SELECTORS, e.target, +1);
    });
    editRow.addEventListener('huey-select-commit', (e) => {
      stepRowColumn(editRow, IE_COL_SELECTORS, e.target, +1);
    });
    editRow.addEventListener('huey-select-tab', (e) => {
      if (stepRowColumn(editRow, IE_COL_SELECTORS, e.target, e.detail?.shiftKey ? -1 : +1)) {
        e.preventDefault();
      }
    });

    const handleEditKeydown = (e) => {
      const hasOpenPopup = Boolean(document.querySelector('.huey-select-popover, .payee-ac-menu'));
      if (e.key === 'Escape') {
        if (hasOpenPopup) return;
        e.preventDefault();
        e.stopPropagation();
        cancelInlineEdit();
      } else if (e.key === 'Tab' && e.currentTarget === editRow) {
        if (stepRowColumn(editRow, IE_COL_SELECTORS, e.target, e.shiftKey ? -1 : +1)) {
          e.preventDefault();
        }
      } else if (e.key === 'Enter') {
        if (hasOpenPopup) return;
        if (e.target.closest('button') && !e.target.classList.contains('huey-select-trigger')) return;
        if (e.target.closest('[data-fx-override-input]') || e.target.closest('[data-testid="tx-inline-split-editor"]')) return;
        e.preventDefault();
        if (e.target.id === 'ie-amount') {
          if (ie.splitOpen) {
            drawer?.querySelector('[data-inline-save]')?.click();
          } else {
            saveInlineEdit();
          }
          return;
        }
        if (e.target.id === 'ie-payee') {
          applyInlinePayeeCategoryAutoFill();
        }
        closeActivePayeeAutocomplete();
        if (!stepRowColumn(editRow, IE_COL_SELECTORS, e.target, +1)) {
          if (ie.splitOpen) {
            drawer?.querySelector('[data-inline-save]')?.click();
          } else {
            saveInlineEdit();
          }
        }
      }
    };

    editRow.addEventListener('keydown', handleEditKeydown);
    drawer?.addEventListener('keydown', handleEditKeydown);

    // Upgrade custom selects synchronously before focusing so the trigger
    // exists immediately and no deferred rAF can steal focus from subsequent input.
    upgradeAllSelects(editRow);

    // Auto-focus the exact column the user clicked on entry
    if (ie.focusCol) {
      const col = ie.focusCol;
      ie.focusCol = '';
      if (editRow.isConnected) {
        if (col === 'date') dateInput?.focus();
        else if (col === 'account') {
          const trig = accSelect?.closest('.huey-select-wrap')?.querySelector('.huey-select-trigger');
          (trig || accSelect)?.focus();
        } else if (col === 'payee') payeeInput?.focus();
        else if (col === 'category') {
          const trig = catSelect?.closest('.huey-select-wrap')?.querySelector('.huey-select-trigger');
          (trig || catSelect || editRow.querySelector('[data-ie-toggle-split]'))?.focus();
        } else if (col === 'memo') memoInput?.focus();
        else if (col === 'amount') {
          amtInput?.focus();
          amtInput?.select?.();
        }
      }
    }
  }

  function bindInlineDrawerEvents(drawer, tx, container, ctx, activeAccount) {
    const { budget, accounts, categoryGroups, payees, fxRates, onDataMutated } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const srcAcc = (accounts || []).find((a) => a.id === tx.accountId) || null;
    const rowCcy = (tx.accountCurrency || srcAcc?.currencyCode || baseCcy).toUpperCase();
    const lines = inlineDrafts.get(tx.id) || [];

    drawer.querySelector('[data-inline-cancel]')?.addEventListener('click', () => {
      inlineEdit = null;
      inlineDrawerTxId = null;
      inlineDrafts.delete(tx.id);
      draw(container, ctx, activeAccount);
    });

    drawer.querySelector('[data-inline-open-modal]')?.addEventListener('click', () => {
      inlineEdit = null;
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

      const activeIe = (inlineEdit && inlineEdit.txId === tx.id) ? inlineEdit : null;
      const effAccountId = activeIe ? (activeIe.accountId || tx.accountId) : tx.accountId;
      const effDate = activeIe ? (String(activeIe.date || '').trim() || tx.date) : tx.date;
      const effParsedAmt = activeIe ? parseMoneyToMilliunits(activeIe.amountStr) : null;
      const effAmount = (effParsedAmt !== null) ? effParsedAmt : tx.amount;
      const effPayeeName = activeIe ? String(activeIe.payeeName || '').trim() : (tx.payeeName || '');
      const effMemo = activeIe ? String(activeIe.memo || '').trim() : (tx.memo || '');
      const effCleared = activeIe ? (activeIe.cleared || 'Uncleared') : (tx.cleared || 'Uncleared');

      const signMult = effAmount < 0 ? -1 : 1;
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
          const isSameAccMultiPos = Boolean(ln.transferPositionId && ln.transferPositionId !== (tx.positionId || ''));
          if (ln.transferAccountId === effAccountId && !isSameAccMultiPos) {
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
            flag: ln.flag || '',
            transferAccountId: ln.transferAccountId,
            transferPositionId: ln.transferPositionId || '',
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
            flag: ln.flag || '',
            transferAccountId: '',
            exchangeRate: 1,
            transferAmount: 0,
          });
        }
      }

      const actualSum = subTransactions.reduce((acc, s) => acc + s.amount, 0);
      if (actualSum !== effAmount) {
        if (errEl) {
          errEl.textContent = `Sub-transactions sum (${formatMoney(actualSum, rowCcy)}) must equal transaction total (${formatMoney(effAmount, rowCcy)}).`;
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
          accountId: effAccountId,
          positionId: effAccountId === tx.accountId ? (tx.positionId || '') : '',
          date: effDate,
          amount: effAmount,
          payeeName: effPayeeName,
          categoryId: 'Category/__Split__',
          memo: effMemo,
          cleared: effCleared,
          flag: tx.flag || '',
          transferAccountId: '',
          exchangeRate: 1,
          transferAmount: 0,
          subTransactions,
        });
        inlineEdit = null;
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
              flag: st.flag || '',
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
                    placeholder="Sub-payee (optional)…"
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
        const disableCategory = isTransfer && !needsCategoryForTransfer();
        const showFX = isCrossCurrencyTransfer();

        payeeField.classList.toggle('hidden', isTransfer);
        transferField.classList.toggle('hidden', !isTransfer);
        categoryField.classList.remove('hidden');
        if (categorySelect) {
          categorySelect.disabled = disableCategory;
          if (disableCategory) {
            categorySelect.dataset.catNotNeeded = '1';
            categorySelect.innerHTML = '<option value="" selected>Category not needed</option>';
            categorySelect.value = '';
            categorySelect.dispatchEvent(new Event('change', { bubbles: true }));
          } else if (categorySelect.dataset.catNotNeeded === '1') {
            delete categorySelect.dataset.catNotNeeded;
            categorySelect.innerHTML = buildCategorySelectOptions(categoryGroups, tx?.categoryId || '');
            categorySelect.dispatchEvent(new Event('change', { bubbles: true }));
          }
        }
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
      attachPayeeAutocomplete(
        txPayeeInput,
        () => buildInlinePayeeOptions(payees, accounts, accountSelect.value),
        {
          onSelect: (val) => {
            const targetAcc = resolveTransferTargetFromPayee(val, accounts, accountSelect.value);
            if (targetAcc && transferAccountSelect) {
              txType = 'transfer';
              transferAccountSelect.value = targetAcc.id;
              txPayeeInput.value = '';
              syncTypeUI();
            }
          },
        }
      );
      txPayeeInput?.focus();

      card.querySelector('#tx-form')?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const date = card.querySelector('#tx-date').value;
        const accountId = accountSelect.value;
        const payeeName = card.querySelector('#tx-payee').value.trim();
        const manualTransferTarget = (txType !== 'transfer' && !splitEnabled)
          ? resolveTransferTargetFromPayee(payeeName, accounts, accountId)
          : null;
        if (manualTransferTarget && transferAccountSelect) {
          txType = 'transfer';
          transferAccountSelect.value = manualTransferTarget.id;
        }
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
                flag: ln.flag || '',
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
                flag: ln.flag || '',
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

        if (tx?.cleared === 'Reconciled' && cleared !== 'Reconciled') {
          const ok = await confirmModifyReconciled();
          if (!ok) return;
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
          const bulkPayeeDecision = (isEdit && txType !== 'transfer')
            ? await promptBulkPayeeRenameIfNeeded(budget.id, tx, payload.payeeName)
            : { shouldUpdateAll: false };
          await api.saveTransaction(payload);
          if (bulkPayeeDecision.shouldUpdateAll) {
            await applyBulkPayeeRename(budget.id, bulkPayeeDecision);
          }
          showToast(
            bulkPayeeDecision.shouldUpdateAll
              ? `Updated all ${bulkPayeeDecision.totalCount} transactions to "${bulkPayeeDecision.newName}"`
              : (isEdit ? 'Transaction updated' : 'Transaction recorded'),
            'success'
          );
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

function formatMinorDecimal(minor, dp = 2) {
  const scale = Math.pow(10, dp);
  const val = (Number(minor) || 0) / scale;
  const fixed = val.toFixed(dp);
  return fixed === `-0.${'0'.repeat(dp)}` || fixed === '-0' ? (0).toFixed(dp) : fixed;
}

function parseMinorFromDecimal(raw, dp = 2) {
  const s = String(raw ?? '').trim();
  if (!s) return null;
  let cleaned = s.replace(/\s+/g, '');
  if (/^[+-]?\d+,\d{1,3}$/.test(cleaned)) {
    cleaned = cleaned.replace(',', '.');
  } else {
    cleaned = cleaned.replace(/,/g, '');
  }
  if (!/^[+-]?(\d+(\.\d*)?|\.\d+)$/.test(cleaned)) return null;
  const num = Number.parseFloat(cleaned);
  if (!Number.isFinite(num)) return null;
  return Math.round(num * Math.pow(10, dp));
}

function openReconcileAccountModal({ budget, account, categoryGroups, onReconciled }) {
  const ccy = (account.currencyCode || budget.currencyCode || 'USD').toUpperCase();
  const dp = currencyDecimalPlaces(ccy);
  const initDate = todayISO();
  const isOnBudget = Boolean(account.onBudget);

  let currentClearedMilli = account.clearedBalance || 0;
  let currentClearedMinor = milliToMinor(currentClearedMilli, dp);
  let fetchSeq = 0;
  const initClearedDec = formatMinorDecimal(currentClearedMinor, dp);

  openModal({
    title: `Reconcile ${account.name}`,
    width: 'md',
    testId: 'reconcile-modal',
    bodyHtml: `
      <form id="reconcile-form" class="swiss-form" novalidate>
        <div class="field-row">
          <div class="field">
            <label class="field-label" for="reconcile-date">STATEMENT DATE</label>
            <input
              id="reconcile-date"
              type="date"
              class="input mono-text"
              value="${escapeAttr(initDate)}"
              data-testid="reconcile-date-input"
              required
            />
          </div>
          <div class="field">
            <label class="field-label" for="reconcile-balance">STATEMENT BALANCE (${escapeHtml(ccy)})</label>
            <input
              id="reconcile-balance"
              type="text"
              inputmode="decimal"
              class="input mono-num"
              value="${escapeAttr(initClearedDec)}"
              placeholder="${escapeAttr((0).toFixed(dp))}"
              data-testid="reconcile-balance-input"
              required
            />
            <div class="reconcile-helper-row">
              <button
                type="button"
                class="micro-link-btn"
                id="reconcile-use-cleared-btn"
                data-testid="reconcile-use-cleared-btn"
              >Use cleared balance (${escapeHtml(formatMoney(currentClearedMilli, ccy))})</button>
            </div>
          </div>
        </div>

        <div class="reconcile-summary" data-testid="reconcile-summary">
          <div class="reconcile-summary-row">
            <span>Cleared + Reconciled (≤ Date)</span>
            <strong class="tabular-num" id="reconcile-sum-cleared" data-testid="reconcile-sum-cleared">${escapeHtml(formatMoney(currentClearedMilli, ccy))}</strong>
          </div>
          <div class="reconcile-summary-row">
            <span>Statement Balance</span>
            <strong class="tabular-num" id="reconcile-sum-stmt" data-testid="reconcile-sum-stmt">${escapeHtml(formatMoney(currentClearedMilli, ccy))}</strong>
          </div>
          <div class="reconcile-summary-row reconcile-summary-diff">
            <span>Difference</span>
            <strong class="tabular-num text-emerald" id="reconcile-sum-diff" data-testid="reconcile-sum-diff">${escapeHtml(formatMoney(0, ccy))}</strong>
          </div>
        </div>

        <div class="reconcile-adj-box hidden" id="reconcile-adj-box" data-testid="reconcile-adj-box">
          <div class="reconcile-adj-title">Reconciliation Balance Adjustment</div>
          ${isOnBudget ? `
            <div class="field">
              <label class="field-label" for="reconcile-category">CATEGORY (REQUIRED)</label>
              <select id="reconcile-category" class="select" data-testid="reconcile-category-select">
                ${buildCategorySelectOptions(categoryGroups || [], '')}
              </select>
            </div>
          ` : ''}
          <div class="field">
            <label class="field-label" for="reconcile-memo">MEMO</label>
            <input
              id="reconcile-memo"
              type="text"
              class="input"
              value="Entered automatically by Huey"
              placeholder="Entered automatically by Huey"
              data-testid="reconcile-memo-input"
            />
          </div>
        </div>

        <div class="inline-error hidden" id="reconcile-error" data-testid="reconcile-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-ghost" data-modal-cancel data-testid="reconcile-cancel-btn">Cancel</button>
      <button type="submit" form="reconcile-form" class="btn btn-primary" id="reconcile-submit-btn" data-testid="reconcile-submit-btn">Finish Reconciliation</button>
    `,
    onMount: (card, close) => {
      const dateInput = card.querySelector('#reconcile-date');
      const balInput = card.querySelector('#reconcile-balance');
      const useClearedBtn = card.querySelector('#reconcile-use-cleared-btn');
      const sumClearedEl = card.querySelector('#reconcile-sum-cleared');
      const sumStmtEl = card.querySelector('#reconcile-sum-stmt');
      const sumDiffEl = card.querySelector('#reconcile-sum-diff');
      const adjBox = card.querySelector('#reconcile-adj-box');
      const catSelect = card.querySelector('#reconcile-category');
      const memoInput = card.querySelector('#reconcile-memo');
      const errEl = card.querySelector('#reconcile-error');
      const submitBtn = card.querySelector('#reconcile-submit-btn');

      const syncSummary = () => {
        const clearedMinor = currentClearedMinor;
        const clearedMilli = minorToMilli(clearedMinor, dp);
        const stmtMinor = parseMinorFromDecimal(balInput?.value ?? '', dp);

        if (useClearedBtn) {
          useClearedBtn.textContent = `Use cleared balance (${formatMoney(clearedMilli, ccy)})`;
        }
        if (sumClearedEl) sumClearedEl.textContent = formatMoney(clearedMilli, ccy);

        if (stmtMinor === null) {
          if (sumStmtEl) sumStmtEl.textContent = '—';
          if (sumDiffEl) {
            sumDiffEl.textContent = '—';
            sumDiffEl.classList.remove('text-emerald', 'text-red');
          }
          adjBox?.classList.add('hidden');
          if (submitBtn) submitBtn.textContent = 'Finish Reconciliation';
          return { valid: false, clearedMinor, stmtMinor: 0, diffMinor: 0 };
        }

        const diffMinor = stmtMinor - clearedMinor;
        const stmtMilli = minorToMilli(stmtMinor, dp);
        const diffMilli = minorToMilli(diffMinor, dp);

        if (sumStmtEl) sumStmtEl.textContent = formatMoney(stmtMilli, ccy);
        if (sumDiffEl) {
          sumDiffEl.textContent = formatMoney(diffMilli, ccy, { showPlus: diffMinor > 0 });
          sumDiffEl.classList.remove('text-emerald', 'text-red');
          sumDiffEl.classList.add(diffMinor === 0 ? 'text-emerald' : 'text-red');
        }
        adjBox?.classList.toggle('hidden', diffMinor === 0);
        if (submitBtn) {
          submitBtn.textContent = diffMinor === 0 ? 'Finish Reconciliation' : 'Create Adjustment & Reconcile';
        }
        return { valid: true, clearedMinor, stmtMinor, diffMinor };
      };

      // Fetch exact Cleared+Reconciled sum (<= StatementDate) directly from SQLite (independent of pagination/filters).
      const refreshClearedAsOfDate = async (stmtDate) => {
        if (!/^\d{4}-\d{2}-\d{2}$/.test(stmtDate)) return;
        fetchSeq += 1;
        const mySeq = fetchSeq;
        try {
          const res = await api.listTransactions(
            budget.id,
            account.id,
            `to:${stmtDate} -status:uncleared`,
            '',
            1,
            0
          );
          if (mySeq !== fetchSeq || !card.isConnected) return;
          const totalMilli = Number(res?.totalInflow || 0) + Number(res?.totalOutflow || 0);
          const prevDec = formatMinorDecimal(currentClearedMinor, dp);
          currentClearedMilli = totalMilli;
          currentClearedMinor = milliToMinor(totalMilli, dp);
          // If the user hasn't edited the balance away from the previous cleared default, keep it synced.
          if (balInput && balInput.value.trim() === prevDec) {
            balInput.value = formatMinorDecimal(currentClearedMinor, dp);
          }
          syncSummary();
        } catch {
          // keep fallback balance on transient error
        }
      };

      dateInput?.addEventListener('change', () => {
        syncSummary();
        refreshClearedAsOfDate((dateInput.value || '').trim());
      });
      balInput?.addEventListener('input', () => {
        errEl?.classList.add('hidden');
        syncSummary();
      });
      useClearedBtn?.addEventListener('click', () => {
        if (balInput) balInput.value = formatMinorDecimal(currentClearedMinor, dp);
        errEl?.classList.add('hidden');
        syncSummary();
      });

      syncSummary();
      refreshClearedAsOfDate(initDate);
      balInput?.focus();
      balInput?.select?.();

      card.querySelector('#reconcile-form')?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const stmtDate = (dateInput?.value || '').trim();
        if (!/^\d{4}-\d{2}-\d{2}$/.test(stmtDate)) {
          errEl.textContent = 'Enter a valid statement date (YYYY-MM-DD).';
          errEl.classList.remove('hidden');
          dateInput?.focus();
          return;
        }
        const { valid, stmtMinor, diffMinor } = syncSummary();
        if (!valid) {
          errEl.textContent = 'Enter a valid numeric statement balance.';
          errEl.classList.remove('hidden');
          balInput?.focus();
          return;
        }
        const categoryId = isOnBudget && diffMinor !== 0 ? (catSelect?.value || '') : '';
        if (isOnBudget && diffMinor !== 0 && !categoryId) {
          errEl.textContent = 'Select a category for the Reconciliation Balance Adjustment.';
          errEl.classList.remove('hidden');
          return;
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Reconciling…';
        try {
          const res = await api.reconcileAccount({
            budgetId: budget.id,
            accountId: account.id,
            statementDate: stmtDate,
            statementBalanceMinor: stmtMinor,
            categoryId,
            memo: (memoInput?.value || '').trim() || 'Entered automatically by Huey',
            createAdjustment: diffMinor !== 0,
          });
          const cnt = Number(res?.reconciledCount || 0);
          const msg = res?.adjustmentMinor
            ? `Reconciled ${cnt} transaction${cnt === 1 ? '' : 's'} with balance adjustment`
            : `Reconciled ${cnt} transaction${cnt === 1 ? '' : 's'}`;
          showToast(msg, 'success');
          close();
          await onReconciled();
        } catch (err) {
          errEl.textContent = err.message || 'Reconciliation failed';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          syncSummary();
        }
      });
    },
  });
}
