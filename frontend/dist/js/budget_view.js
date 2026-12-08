/**
 * 01 Budget View (`budget_view.js`).
 * legacy-style 3-Month Side-by-Side Zero-Based Envelope Budget Grid:
 * - Top Year + 12-Month Ribbon (`< 2026 | Jan .. Dec >`) highlighting the 3-month window
 * - 3 side-by-side months with compact Swiss summary headers (Prev carry, Overspent, Income,
 *   Budgeted, = Available to Budget) and aligned Budgeted | Outflows | Balance sub-columns
 * - True in-place click-to-edit (ZERO popups!) for Budgeted amounts (with Enter/Blur/Esc/Tab)
 *   and Master Category / Category names
 * - Inline Archive/Hide -> collapsed-by-default Hidden Categories (N) drawer with Unhide,
 *   and inline Merge Category picker
 */

import { api } from './api.js';
import {
  escapeHtml,
  escapeAttr,
  formatMoney,
  formatMonthLabel,
  shiftMonth,
  milliunitsToDecimalInput,
  evaluateBudgetExpression,
  snapZeroCents,
  isNegativeCents,
  isPositiveCents,
} from './format.js';
import { showToast, openPromptModal, openModal } from './ui.js';
import { getMascotSrc } from './theme.js';
import { triggerHueyHop } from './huey_anim.js';

const MONTHS_SHORT = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const STORAGE_KEY_CAT_WIDTH = 'huey_budget_cat_width';
const STORAGE_KEY_SHOW_AUTOFILL = 'huey_show_autofill_badges';
const MIN_CAT_WIDTH = 180;
const MAX_CAT_WIDTH = 480;
const DEFAULT_CAT_WIDTH = 268;

function loadShowAutofillBadges() {
  try {
    return localStorage.getItem(STORAGE_KEY_SHOW_AUTOFILL) === 'true';
  } catch {
    return false;
  }
}

function saveShowAutofillBadges(show) {
  try {
    localStorage.setItem(STORAGE_KEY_SHOW_AUTOFILL, show ? 'true' : 'false');
  } catch {
    // ignore
  }
}

function loadSavedCatWidth() {
  try {
    const raw = Number.parseInt(localStorage.getItem(STORAGE_KEY_CAT_WIDTH) || '', 10);
    if (Number.isFinite(raw) && raw >= MIN_CAT_WIDTH && raw <= MAX_CAT_WIDTH) {
      return raw;
    }
  } catch {
    // ignore storage errors
  }
  return DEFAULT_CAT_WIDTH;
}

function saveCatWidth(px) {
  try {
    localStorage.setItem(STORAGE_KEY_CAT_WIDTH, String(px));
  } catch {
    // ignore
  }
}

function monthShortName(ym) {
  if (!ym || ym.length !== 7) return ym || '';
  const idx = Number.parseInt(ym.slice(5, 7), 10) - 1;
  return MONTHS_SHORT[idx] || ym;
}

function computeVisibleMonthCount(container, catWidth = DEFAULT_CAT_WIDTH) {
  const width = (container && container.clientWidth > 0)
    ? container.clientWidth
    : Math.max(640, (typeof window !== 'undefined' ? window.innerWidth : 1440) - 316);
  // Category column (catWidth) + ~285px per month -> 3 months at 1440px, 4-6 on wide monitors, 1-2 on narrow
  return Math.max(1, Math.min(6, Math.floor((width - catWidth) / 285)));
}

function snapToMinorMilliunits(milliunits, decimalPlaces = 2) {
  const dp = Number.isInteger(decimalPlaces) && decimalPlaces >= 0 && decimalPlaces <= 3 ? decimalPlaces : 2;
  const step = 10 ** (3 - dp);
  const ratio = milliunits / step;
  const floor = Math.floor(ratio);
  const diff = ratio - floor;
  let rounded;
  if (Math.abs(diff - 0.5) < 1e-9) {
    rounded = floor % 2 === 0 ? floor : floor + 1;
  } else {
    rounded = Math.round(ratio);
  }
  const snapped = rounded * step;
  return Math.abs(snapped) < step / 2 ? 0 : snapped;
}

export function createBudgetViewController() {
  const collapsedGroups = new Set();
  let hiddenSectionExpanded = false;
  let activeMergeCatId = null;
  let pendingFocusKey = null; // `${month}:${categoryId}` for smooth Tab navigation across Budgeted cells
  let activeInlineCommit = null; // in-flight inline target/budget save promise so Auto awaits it
  let catColWidth = loadSavedCatWidth();
  let showAutofillBadges = loadShowAutofillBadges();
  let dragState = null; // { type: 'category'|'master', id, masterId, index }
  let currentMonthCount = 3;
  let lastRenderContainer = null;
  let lastRenderCtx = null;
  let resizeObserver = null;
  let resizeDebounce = null;
  let localSeq = 0;
  let popoverSeq = 0;
  let activePopoverEl = null;
  let activePopoverCleanup = null;
  let activeCalcEl = null;
  let activeCalcCleanup = null;
  const lastFocalTbbByMonth = new Map();

  function closeCalcTooltip() {
    if (activeCalcCleanup) {
      activeCalcCleanup();
      activeCalcCleanup = null;
    }
    if (activeCalcEl) {
      activeCalcEl.remove();
      activeCalcEl = null;
    }
  }

  function closeOutflowPopover() {
    popoverSeq += 1;
    if (activePopoverCleanup) {
      activePopoverCleanup();
      activePopoverCleanup = null;
    }
    if (activePopoverEl) {
      activePopoverEl.remove();
      activePopoverEl = null;
    }
  }

  function ensureResizeObserver(container) {
    if (typeof ResizeObserver === 'undefined' || !container) return;
    if (resizeObserver && lastRenderContainer === container) return;
    if (resizeObserver) {
      resizeObserver.disconnect();
      resizeObserver = null;
    }
    resizeObserver = new ResizeObserver(() => {
      clearTimeout(resizeDebounce);
      resizeDebounce = setTimeout(() => {
        if (!lastRenderContainer || !lastRenderCtx || lastRenderCtx.isStale?.()) return;
        // Avoid interrupting an active inline edit or active column drag
        if (document.body.classList.contains('is-resizing-col')) return;
        if (lastRenderContainer.querySelector('input.inline-budget-input, input.inline-name-input, input.inline-target-input')) return;
        const nextCount = computeVisibleMonthCount(lastRenderContainer, catColWidth);
        if (nextCount !== currentMonthCount) {
          render(lastRenderContainer, lastRenderCtx);
        }
      }, 140);
    });
    resizeObserver.observe(container);
  }

  async function render(container, ctx) {
    closeOutflowPopover();
    closeCalcTooltip();
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    lastRenderContainer = container;
    lastRenderCtx = ctx;
    ensureResizeObserver(container);

    const { budget, month } = ctx;
    if (!budget) {
      container.innerHTML = `
        <div class="empty-state-panel" data-testid="budget-empty-state">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey mascot" class="empty-mascot" data-huey-mascot />
          <h2 class="empty-title">No Budget Yet</h2>
          <p class="empty-desc">Create a budget or import a legacy budget file to get started.</p>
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

    currentMonthCount = computeVisibleMonthCount(container, catColWidth);
    // Legacy budget layout: leftmost column is active/focal month, followed by subsequent months to the right
    const visibleMonths = Array.from(
      { length: currentMonthCount },
      (_, i) => shiftMonth(month, i)
    );

    // True SPA: only show loading placeholder on cold mount (never flash/wipe already-rendered grid)
    const alreadyMounted = Boolean(container.querySelector('[data-testid="budget-view"]'));
    if (!alreadyMounted) {
      const rangeDesc = visibleMonths.length > 1
        ? `${formatMonthLabel(visibleMonths[0])} – ${formatMonthLabel(visibleMonths[visibleMonths.length - 1])}`
        : formatMonthLabel(visibleMonths[0], true);
      container.innerHTML = `<div class="view-loading">Loading ${escapeHtml(rangeDesc)}…</div>`;
    }

    let monthViews;
    try {
      monthViews = await Promise.all(visibleMonths.map((m) => api.getBudgetMonth(budget.id, m)));
    } catch (err) {
      if (stale()) return;
      if (!alreadyMounted) {
        container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load budget months')}</div>`;
      } else {
        showToast(err.message || 'Failed to refresh budget months', 'error');
      }
      return;
    }

    if (stale()) return;
    draw(container, monthViews, ctx);
  }

  function draw(container, monthViews, ctx) {
    closeOutflowPopover();
    closeCalcTooltip();
    const prevScrollTop = container.scrollTop;
    const prevGridScrollLeft = container.querySelector('.budget-grid-scroll')?.scrollLeft || 0;

    const { budget } = ctx;
    const focalIdx = 0; // Leftmost column is the active/focal month (classic style)
    const focal = monthViews[focalIdx];
    const totalColSpan = 1 + monthViews.length * 3;
    const cc = focal.currencyCode || budget.currencyCode || 'USD';
    const visibleMonths = monthViews.map((d) => d.month);
    const activeYear = Number.parseInt(focal.month.slice(0, 4), 10) || new Date().getFullYear();

    const latestMonth = budget.latestMonth ||
      (focal.availableMonths?.length ? focal.availableMonths[focal.availableMonths.length - 1] : focal.month);

    // Index group & category rows per visible month for O(1) lookup
    const groupByMonth = monthViews.map((mv) => {
      const mMap = new Map();
      for (const g of mv.groups || []) mMap.set(g.masterCategoryId, g);
      return mMap;
    });
    const catByMonth = monthViews.map((mv) => {
      const cMap = new Map();
      for (const g of mv.groups || []) {
        for (const c of g.categories || []) cMap.set(c.categoryId, c);
      }
      return cMap;
    });

    const allGroups = focal.groups || [];
    const activeGroups = allGroups.filter((g) => !g.hidden);
    const hiddenMasterGroups = allGroups.filter((g) => g.hidden);

    // Collect hidden subcategories from visible groups + all categories inside hidden master groups
    const hiddenSubItems = [];
    for (const g of activeGroups) {
      for (const c of g.categories || []) {
        if (c.hidden) hiddenSubItems.push({ cat: c, groupName: g.name });
      }
    }
    const hiddenTotalCount = hiddenSubItems.length + hiddenMasterGroups.length;

    // Flat list of active categories for Merge target picker
    const mergeableTargets = activeGroups.map((g) => ({
      groupName: g.name,
      cats: (g.categories || []).filter((c) => !c.hidden),
    })).filter((g) => g.cats.length > 0);

    // Build Year + 12-Month Ribbon
    const ribbonMonthsHtml = MONTHS_SHORT.map((label, idx) => {
      const mm = String(idx + 1).padStart(2, '0');
      const ym = `${activeYear}-${mm}`;
      const inWindow = visibleMonths.includes(ym);
      const isFocal = ym === focal.month;
      return `
        <button
          type="button"
          class="ribbon-month-btn ${inWindow ? 'ribbon-month-window' : ''} ${isFocal ? 'ribbon-month-active' : ''}"
          data-ribbon-month="${escapeAttr(ym)}"
          data-testid="ribbon-month-${mm}"
        >${label}</button>
      `;
    }).join('');

    // Build Multi-Month Compact Swiss Summary Headers
    const focalMv = monthViews[focalIdx];
    if (focalMv) {
      const focalKey = `${budget.id}:${focalMv.month}`;
      const focalTbb = snapZeroCents(focalMv.toBeBudgeted);
      const prevFocalTbb = lastFocalTbbByMonth.get(focalKey);
      if (prevFocalTbb !== undefined && prevFocalTbb !== 0 && focalTbb === 0) {
        triggerHueyHop();
      }
      lastFocalTbbByMonth.set(focalKey, focalTbb);
    }

    const monthSummaryColsHtml = monthViews.map((mv, mi) => {
      const isFocal = mi === focalIdx;
      const monName = monthShortName(mv.month);
      const prevMonName = monthShortName(shiftMonth(mv.month, -1));
      const carryFromPrev = snapZeroCents(mv.toBeBudgeted - mv.overspentLastMonth - mv.incomeThisMonth + mv.totalBudgeted);
      const overspentPrev = snapZeroCents(mv.overspentLastMonth);
      const incomeMon = snapZeroCents(mv.incomeThisMonth);
      const tbb = snapZeroCents(mv.toBeBudgeted);
      const tbbClass = tbb > 0
        ? 'text-emerald'
        : (tbb < 0 ? 'text-red' : 'text-ink');

      return `
        <th colspan="3" class="m3-month-header-cell ${isFocal ? 'm3-month-focal' : ''}" data-testid="month-header-${escapeAttr(mv.month)}">
          <div class="m3-summary-card">
            <div class="m3-summary-title-row">
              <span class="m3-month-name">${escapeHtml(formatMonthLabel(mv.month).toUpperCase())}</span>
              <div class="m3-title-actions">
                ${isFocal ? '<span class="swiss-pill swiss-pill-red">ACTIVE</span>' : ''}
                <button
                  type="button"
                  class="btn btn-secondary btn-xs m3-auto-btn"
                  data-auto-budget-month="${escapeAttr(mv.month)}"
                  data-testid="auto-budget-btn-${escapeAttr(mv.month)}"
                  title="Auto-allocate ${escapeAttr(formatMonthLabel(mv.month))} from monthly category targets (target − previous month leftover)"
                >Auto</button>
              </div>
            </div>
            <div class="m3-summary-lines">
              <div class="m3-sline">
                <span class="m3-slabel">${carryFromPrev < 0 ? `Overbudgeted in ${escapeHtml(prevMonName)}` : `Not Budgeted in ${escapeHtml(prevMonName)}`}</span>
                <span class="m3-sval tabular-num ${carryFromPrev < 0 ? 'text-red' : ''}">${escapeHtml(formatMoney(carryFromPrev, cc, { showCode: false }))}</span>
              </div>
              <div class="m3-sline">
                <span class="m3-slabel">Overspent in ${escapeHtml(prevMonName)}</span>
                <span class="m3-sval tabular-num ${overspentPrev < 0 ? 'text-red' : 'text-muted'}">${escapeHtml(formatMoney(overspentPrev, cc, { showCode: false }))}</span>
              </div>
              <div class="m3-sline">
                <span class="m3-slabel">Income for ${escapeHtml(monName)}</span>
                <span class="m3-sval tabular-num ${incomeMon > 0 ? 'text-emerald' : 'text-muted'}">${escapeHtml(formatMoney(incomeMon, cc, { showCode: false, showPlus: incomeMon > 0 }))}</span>
              </div>
              <div class="m3-sline">
                <span class="m3-slabel">Budgeted in ${escapeHtml(monName)}</span>
                <span class="m3-sval tabular-num" ${isFocal ? 'data-testid="kpi-budgeted"' : ''}>${escapeHtml(formatMoney(mv.totalBudgeted, cc, { showCode: false }))}</span>
              </div>
            </div>
            <div class="m3-summary-total">
              <span class="m3-tbb-label">= Available to Budget</span>
              <span class="m3-tbb-val tabular-num ${tbbClass}" ${isFocal ? 'data-testid="kpi-tbb"' : ''} data-month-tbb="${escapeAttr(mv.month)}">
                ${escapeHtml(formatMoney(tbb, cc))}
              </span>
            </div>
          </div>
        </th>
      `;
    }).join('');

    const subColHeadersHtml = monthViews.map((mv, mi) => `
      <th class="col-num m3-sub-th m3-month-start ${mi === focalIdx ? 'm3-month-focal' : ''}">BUDGETED</th>
      <th class="col-num m3-sub-th ${mi === focalIdx ? 'm3-month-focal' : ''}">OUTFLOWS</th>
      <th class="col-num m3-sub-th ${mi === focalIdx ? 'm3-month-focal' : ''}">BALANCE</th>
    `).join('');

    const renderCategoryMonthCells = (catId, catName, isHiddenRow = false) => {
      return monthViews.map((mv, mi) => {
        const c = catByMonth[mi].get(catId) || { budgeted: 0, activity: 0, available: 0, overspendingHandling: '' };
        const availSnapped = snapZeroCents(c.available);
        const actSnapped = snapZeroCents(c.activity);
        const availClass = availSnapped > 0
          ? 'avail-positive'
          : (availSnapped < 0 ? 'avail-negative' : 'avail-zero');
        const isConfined = c.overspendingHandling === 'Confined';
        const isFocal = mi === focalIdx;
        const cellKey = `${mv.month}:${catId}`;
        const actClass = actSnapped < 0 ? 'text-ink' : (actSnapped > 0 ? 'text-emerald' : 'text-muted');
        const actFormatted = formatMoney(actSnapped, cc, { showCode: false });

        return `
          <td class="col-num m3-td m3-month-start ${isFocal ? 'm3-month-focal' : ''}">
            ${isHiddenRow ? `
              <span class="tabular-num text-muted">${escapeHtml(formatMoney(c.budgeted, cc, { showCode: false }))}</span>
            ` : `
              <button
                type="button"
                class="budgeted-cell-btn m3-budget-btn tabular-num"
                data-edit-budget="${escapeAttr(catId)}"
                data-edit-month="${escapeAttr(mv.month)}"
                data-budget-val="${c.budgeted}"
                data-cell-key="${escapeAttr(cellKey)}"
                data-testid="${isFocal ? `budgeted-cell-${escapeAttr(catId)}` : `budgeted-cell-${escapeAttr(mv.month)}-${escapeAttr(catId)}`}"
                title="Click to edit ${escapeAttr(formatMonthLabel(mv.month))} budgeted amount"
              >${escapeHtml(formatMoney(c.budgeted, cc, { showCode: false }))}</button>
            `}
          </td>
          <td class="col-num m3-td tabular-num ${actClass}">
            ${actSnapped !== 0 ? `
              <button
                type="button"
                class="outflow-cell-btn tabular-num ${actClass}"
                data-outflow-cell="1"
                data-outflow-cat="${escapeAttr(catId)}"
                data-outflow-name="${escapeAttr(catName)}"
                data-outflow-month="${escapeAttr(mv.month)}"
                data-outflow-total="${actSnapped}"
                data-testid="${isFocal ? `outflow-cell-${escapeAttr(catId)}` : `outflow-cell-${escapeAttr(mv.month)}-${escapeAttr(catId)}`}"
                title="Click to inspect ${escapeAttr(formatMonthLabel(mv.month))} expenses for ${escapeAttr(catName)}"
              >${escapeHtml(actFormatted)}</button>
            ` : escapeHtml(actFormatted)}
          </td>
          <td class="col-num m3-td m3-td-bal ${isFocal ? 'm3-month-focal' : ''}">
            <div class="avail-cell-inner">
              ${!isHiddenRow && isNegativeCents(availSnapped) ? `
                <button
                  type="button"
                  class="red-arrow-btn m3-red-arrow ${isConfined ? 'red-arrow-active' : ''}"
                  data-toggle-overspend="${escapeAttr(catId)}"
                  data-overspend-month="${escapeAttr(mv.month)}"
                  data-current-handling="${escapeAttr(c.overspendingHandling || '')}"
                  data-testid="${isFocal ? `red-arrow-${escapeAttr(catId)}` : `red-arrow-${escapeAttr(mv.month)}-${escapeAttr(catId)}`}"
                  title="${isConfined ? 'Red Arrow ON: Overspending carries over in this category.' : 'Enable Red Arrow (carry overspending inside category).'}"
                >→</button>
              ` : ''}
              <span
                class="avail-pill m3-avail-pill ${availClass} tabular-num"
                data-testid="${isFocal ? `available-cell-${escapeAttr(catId)}` : `available-cell-${escapeAttr(mv.month)}-${escapeAttr(catId)}`}"
              >${escapeHtml(formatMoney(availSnapped, cc, { showCode: false }))}</span>
            </div>
          </td>
        `;
      }).join('');
    };

    const renderMergeRowHtml = (cat) => {
      const targetOpts = mergeableTargets.map((grp) => {
        const opts = grp.cats
          .filter((t) => t.categoryId !== cat.categoryId)
          .map((t) => `<option value="${escapeAttr(t.categoryId)}">${escapeHtml(t.name)}</option>`)
          .join('');
        return opts ? `<optgroup label="${escapeAttr(grp.groupName)}">${opts}</optgroup>` : '';
      }).join('');

      return `
        <tr class="inline-merge-row" data-testid="inline-merge-row-${escapeAttr(cat.categoryId)}">
          <td colspan="${totalColSpan}">
            <div class="inline-merge-bar">
              <span class="swiss-pill swiss-pill-red">MERGE CATEGORY</span>
              <span class="inline-merge-copy">Move all transactions, splits, scheduled items &amp; budgets from <strong>${escapeHtml(cat.name)}</strong> into:</span>
              <select class="select select-sm inline-merge-select" id="inline-merge-target" data-testid="inline-merge-target-select">
                <option value="">— Select Target Category —</option>
                ${targetOpts}
              </select>
              <button type="button" class="btn btn-danger btn-sm" data-confirm-merge="${escapeAttr(cat.categoryId)}" data-testid="inline-merge-confirm">Merge &amp; Delete Source</button>
              <button type="button" class="btn btn-ghost btn-sm" data-cancel-merge data-testid="inline-merge-cancel">Cancel</button>
            </div>
          </td>
        </tr>
      `;
    };

    const groupsHtml = activeGroups.length > 0
      ? activeGroups.map((g, gi) => {
          const isCollapsed = collapsedGroups.has(g.masterCategoryId);
          const visibleCats = (g.categories || []).filter((c) => !c.hidden);

          const masterTotalsCells = monthViews.map((mv, mi) => {
            const mg = groupByMonth[mi].get(g.masterCategoryId) || { budgeted: 0, activity: 0, available: 0 };
            const isFocal = mi === focalIdx;
            return `
              <td class="col-num m3-td m3-month-start tabular-num master-total ${isFocal ? 'm3-month-focal' : ''}">${escapeHtml(formatMoney(mg.budgeted, cc, { showCode: false }))}</td>
              <td class="col-num m3-td tabular-num master-total ${isFocal ? 'm3-month-focal' : ''}">${escapeHtml(formatMoney(mg.activity, cc, { showCode: false }))}</td>
              <td class="col-num m3-td tabular-num master-total ${isFocal ? 'm3-month-focal' : ''}">${escapeHtml(formatMoney(mg.available, cc, { showCode: false }))}</td>
            `;
          }).join('');

          const rowsHtml = isCollapsed ? '' : visibleCats.map((c, ci) => {
            const isMerging = activeMergeCatId === c.categoryId;
            const afMode = c.autofillMode || (c.targetAmount !== null && c.targetAmount !== undefined ? 'target' : '');
            let badgeLabel = '';
            let badgeTitle = '';
            if (afMode === 'target' && c.targetAmount !== null && c.targetAmount !== undefined) {
              const targetFmt = formatMoney(c.targetAmount, cc, { showCode: false });
              badgeLabel = `◎ ${targetFmt}`;
              badgeTitle = `Autofill: Target ${targetFmt} — click to configure`;
            } else if (afMode === 'recurring') {
              badgeLabel = '↻ Recurring';
              badgeTitle = "Autofill: Recurring (copy previous month's budgeted) — click to configure";
            } else if (afMode === 'avg' && c.autofillAvgMonths >= 1) {
              badgeLabel = `≈ Avg ${c.autofillAvgMonths}m`;
              badgeTitle = `Autofill: ${c.autofillAvgMonths}-month average outflow — click to configure`;
            }
            const hasAutofill = badgeLabel !== '';
            return `
              <tr
                class="cat-row"
                data-category-id="${escapeAttr(c.categoryId)}"
                data-master-id="${escapeAttr(g.masterCategoryId)}"
                data-cat-index="${ci}"
                data-testid="category-row-${escapeAttr(c.categoryId)}"
              >
                <td class="col-name m3-col-cat">
                  <div class="cat-name-cell m3-cat-cell">
                    <span class="drag-grip" aria-hidden="true" title="Drag to reorder or move">⋮⋮</span>
                    <button
                      type="button"
                      class="inline-name-btn cat-name-text"
                      data-inline-rename-cat="${escapeAttr(c.categoryId)}"
                      data-cat-name="${escapeAttr(c.name)}"
                      data-testid="cat-name-${escapeAttr(c.categoryId)}"
                      title="Click to rename category in place"
                    >${escapeHtml(c.name)}</button>
                    ${c.isSavings ? `
                      <button
                        type="button"
                        class="cat-savings-badge"
                        data-toggle-savings-cat="${escapeAttr(c.categoryId)}"
                        data-cat-name="${escapeAttr(c.name)}"
                        data-is-savings="1"
                        data-testid="cat-savings-badge-${escapeAttr(c.categoryId)}"
                        title="Counted as Savings (excluded from Expenses in Analytics). Click to unmark."
                      >SAVINGS</button>
                    ` : ''}
                    ${hasAutofill ? `
                      <button
                        type="button"
                        class="cat-target-badge tabular-num"
                        data-open-autofill="${escapeAttr(c.categoryId)}"
                        data-cat-name="${escapeAttr(c.name)}"
                        data-af-mode="${escapeAttr(afMode)}"
                        data-target-val="${c.targetAmount !== null && c.targetAmount !== undefined ? escapeAttr(c.targetAmount) : ''}"
                        data-avg-months="${escapeAttr(c.autofillAvgMonths || 0)}"
                        data-testid="cat-autofill-${escapeAttr(c.categoryId)}"
                        title="${escapeAttr(badgeTitle)}"
                      >${escapeHtml(badgeLabel)}</button>
                    ` : ''}
                    <div class="row-hover-actions">
                      ${!hasAutofill ? `
                        <button
                          type="button"
                          class="micro-icon-btn"
                          data-open-autofill="${escapeAttr(c.categoryId)}"
                          data-cat-name="${escapeAttr(c.name)}"
                          data-af-mode=""
                          data-target-val=""
                          data-avg-months="0"
                          data-testid="cat-autofill-${escapeAttr(c.categoryId)}"
                          title="Configure monthly autofill (Target / Recurring / Avg)"
                        >+ Auto</button>
                      ` : ''}
                      ${!c.isSavings ? `
                        <button
                          type="button"
                          class="micro-icon-btn"
                          data-toggle-savings-cat="${escapeAttr(c.categoryId)}"
                          data-cat-name="${escapeAttr(c.name)}"
                          data-is-savings="0"
                          data-testid="cat-savings-toggle-${escapeAttr(c.categoryId)}"
                          title="Mark as Savings / Investing (excluded from Expenses in Analytics)"
                        >Savings</button>
                      ` : ''}
                      <button
                        type="button"
                        class="micro-icon-btn"
                        data-open-merge-cat="${escapeAttr(c.categoryId)}"
                        data-testid="merge-cat-${escapeAttr(c.categoryId)}"
                        title="Merge into another category"
                      >Merge</button>
                      <button
                        type="button"
                        class="micro-icon-btn"
                        data-archive-cat="${escapeAttr(c.categoryId)}"
                        data-cat-name="${escapeAttr(c.name)}"
                        data-testid="archive-cat-${escapeAttr(c.categoryId)}"
                        title="Hide / archive category"
                      >Hide</button>
                    </div>
                  </div>
                </td>
                ${renderCategoryMonthCells(c.categoryId, c.name, false)}
              </tr>
              ${isMerging ? renderMergeRowHtml(c) : ''}
            `;
          }).join('');

          return `
            <tbody class="master-group" data-group-id="${escapeAttr(g.masterCategoryId)}" data-testid="master-group-${escapeAttr(g.masterCategoryId)}">
              <tr
                class="master-row"
                data-master-id="${escapeAttr(g.masterCategoryId)}"
                data-master-index="${gi}"
                data-visible-cat-count="${visibleCats.length}"
                data-testid="master-row-${escapeAttr(g.masterCategoryId)}"
              >
                <td class="col-name m3-col-cat">
                  <div class="master-name-cell">
                    <span class="drag-grip drag-grip-master" aria-hidden="true" title="Drag to reorder group">⋮⋮</span>
                    <button
                      type="button"
                      class="collapse-toggle"
                      data-toggle-group="${escapeAttr(g.masterCategoryId)}"
                      aria-expanded="${!isCollapsed}"
                    >${isCollapsed ? '▸' : '▾'}</button>
                    <button
                      type="button"
                      class="inline-name-btn master-name-text"
                      data-inline-rename-master="${escapeAttr(g.masterCategoryId)}"
                      data-master-name="${escapeAttr(g.name)}"
                      data-testid="master-name-${escapeAttr(g.masterCategoryId)}"
                      title="Click to rename group in place"
                    >${escapeHtml(g.name)}</button>
                    <div class="master-hover-actions">
                      <button
                        type="button"
                        class="micro-icon-btn"
                        data-add-cat-to="${escapeAttr(g.masterCategoryId)}"
                        data-group-name="${escapeAttr(g.name)}"
                        data-testid="add-category-in-${escapeAttr(g.masterCategoryId)}"
                        title="Add category to ${escapeAttr(g.name)}"
                      >+ Cat</button>
                      <button
                        type="button"
                        class="micro-icon-btn"
                        data-archive-master="${escapeAttr(g.masterCategoryId)}"
                        data-master-name="${escapeAttr(g.name)}"
                        data-testid="archive-master-${escapeAttr(g.masterCategoryId)}"
                        title="Hide / archive category group"
                      >Hide</button>
                    </div>
                  </div>
                </td>
                ${masterTotalsCells}
              </tr>
              ${rowsHtml}
            </tbody>
          `;
        }).join('')
      : `
        <tbody>
          <tr>
            <td colspan="${totalColSpan}" class="table-empty-cell">
              No active category groups. Click <strong>+ Add Group</strong> to start organizing your envelopes.
            </td>
          </tr>
        </tbody>
      `;

    // Collapsed-by-default Hidden Categories (N) drawer at bottom of budget grid
    const hiddenSectionHtml = hiddenTotalCount > 0 ? `
      <tbody class="hidden-cats-group" data-testid="hidden-categories-section">
        <tr class="hidden-cats-header-row">
          <td colspan="${totalColSpan}">
            <button
              type="button"
              class="hidden-cats-toggle-btn"
              id="hidden-categories-toggle"
              data-testid="hidden-categories-toggle"
              aria-expanded="${hiddenSectionExpanded}"
            >
              <span>${hiddenSectionExpanded ? '▾' : '▸'}</span>
              <span class="micro-label">HIDDEN CATEGORIES (${hiddenTotalCount})</span>
            </button>
          </td>
        </tr>
        ${hiddenSectionExpanded ? [
          ...hiddenMasterGroups.map((mg) => `
            <tr class="cat-row row-hidden" data-testid="hidden-master-row-${escapeAttr(mg.masterCategoryId)}">
              <td class="col-name m3-col-cat">
                <div class="cat-name-cell m3-cat-cell">
                  <span class="swiss-tag">GROUP</span>
                  <span class="cat-name-text">${escapeHtml(mg.name)}</span>
                  <div class="row-always-actions">
                    <button
                      type="button"
                      class="micro-icon-btn"
                      data-unhide-master="${escapeAttr(mg.masterCategoryId)}"
                      data-master-name="${escapeAttr(mg.name)}"
                      data-testid="unhide-master-${escapeAttr(mg.masterCategoryId)}"
                    >Unhide</button>
                  </div>
                </div>
              </td>
              ${monthViews.map((mv, mi) => {
                const mData = groupByMonth[mi].get(mg.masterCategoryId) || { budgeted: 0, activity: 0, available: 0 };
                return `
                  <td class="col-num m3-td m3-month-start tabular-num text-muted">${escapeHtml(formatMoney(mData.budgeted, cc, { showCode: false }))}</td>
                  <td class="col-num m3-td tabular-num text-muted">${escapeHtml(formatMoney(mData.activity, cc, { showCode: false }))}</td>
                  <td class="col-num m3-td tabular-num text-muted">${escapeHtml(formatMoney(mData.available, cc, { showCode: false }))}</td>
                `;
              }).join('')}
            </tr>
          `),
          ...hiddenSubItems.map(({ cat, groupName }) => `
            <tr class="cat-row row-hidden" data-testid="hidden-cat-row-${escapeAttr(cat.categoryId)}">
              <td class="col-name m3-col-cat">
                <div class="cat-name-cell m3-cat-cell">
                  <span class="cat-name-text" title="${escapeAttr(groupName)}">${escapeHtml(cat.name)}</span>
                  <span class="hidden-parent-hint">${escapeHtml(groupName)}</span>
                  <div class="row-always-actions">
                    <button
                      type="button"
                      class="micro-icon-btn"
                      data-unhide-cat="${escapeAttr(cat.categoryId)}"
                      data-cat-name="${escapeAttr(cat.name)}"
                      data-testid="unhide-cat-${escapeAttr(cat.categoryId)}"
                    >Unhide</button>
                  </div>
                </div>
              </td>
              ${renderCategoryMonthCells(cat.categoryId, cat.name, true)}
            </tr>
          `),
        ].join('') : ''}
      </tbody>
    ` : '';

    container.innerHTML = `
      <div class="view-page m3-budget-page" style="--budget-cat-width: ${catColWidth}px;" data-testid="budget-view">
        <!-- Top Year + 12-Month Ribbon Header -->
        <header class="m3-topbar">
          <div class="m3-ribbon" data-testid="month-ribbon">
            <button type="button" class="btn btn-secondary btn-sm icon-square-btn" id="month-prev-btn" data-testid="month-prev-btn" aria-label="Previous month" title="Shift window back 1 month">‹</button>
            <div class="m3-year-group">
              <button type="button" class="m3-year-step" id="year-prev-btn" data-testid="year-prev-btn" title="Previous year">«</button>
              <span class="m3-year-label tabular-num" data-testid="ribbon-year">${activeYear}</span>
              <button type="button" class="m3-year-step" id="year-next-btn" data-testid="year-next-btn" title="Next year">»</button>
            </div>
            <div class="m3-ribbon-months" data-testid="ribbon-months">
              ${ribbonMonthsHtml}
            </div>
            <button type="button" class="btn btn-secondary btn-sm icon-square-btn" id="month-next-btn" data-testid="month-next-btn" aria-label="Next month" title="Shift window forward 1 month">›</button>
            <button
              type="button"
              class="btn btn-ghost btn-sm"
              id="month-latest-btn"
              data-testid="month-latest-btn"
              title="Jump to latest activity month (${escapeAttr(formatMonthLabel(latestMonth))})"
            >Latest</button>
          </div>

          <div class="view-header-actions">
            <span class="currency-badge-outline" data-testid="budget-base-currency">BASE · ${escapeHtml(cc)}</span>
            <button type="button" class="btn btn-secondary btn-sm" id="add-group-btn" data-testid="add-group-btn">+ Add Group</button>
            <button type="button" class="btn btn-primary btn-sm" id="add-category-btn" data-testid="add-category-btn">+ Add Category</button>
          </div>
        </header>

        <!-- Multi-Month Side-by-Side Swiss Budget Grid (dynamic 1..6 months, leftmost = Active) -->
        <div class="panel-card table-card budget-grid-frame">
          <div
            class="cat-col-resizer-rail"
            data-cat-resizer
            data-testid="budget-cat-resizer"
            title="Drag anywhere along column divider to resize Categories (double-click to reset)"
          ></div>
          <div class="budget-grid-scroll">
            <table class="swiss-table m3-budget-table ${showAutofillBadges ? '' : 'autofill-badges-hidden'}" style="min-width: ${catColWidth + monthViews.length * 268}px;" data-visible-months="${monthViews.length}" data-testid="budget-table">
              <thead>
                <tr class="m3-summary-header-row">
                  <th class="col-name m3-col-cat m3-corner-th">
                    <div class="m3-corner-inner">
                      <div style="display:flex;align-items:baseline;justify-content:space-between;gap:8px;width:100%;">
                        <span class="m3-corner-title">Categories</span>
                        <button type="button" class="link-btn" id="toggle-collapse-all-btn" style="font-size:11px;white-space:nowrap;">
                          ${collapsedGroups.size > 0 ? 'Expand All Groups' : 'Collapse All Groups'}
                        </button>
                      </div>
                      <span class="micro-hint tabular-num" data-testid="kpi-activity" style="display:none">${escapeHtml(formatMoney(focal.totalActivity, cc))}</span>
                      <span class="micro-hint tabular-num" data-testid="kpi-available" style="display:none">${escapeHtml(formatMoney(focal.totalAvailable, cc))}</span>
                    </div>
                  </th>
                  ${monthSummaryColsHtml}
                </tr>
                <tr class="m3-subcol-header-row">
                  <th class="col-name m3-col-cat m3-cat-sub-th">
                    <div class="m3-cat-th-inner">
                      <span>CATEGORY</span>
                      <button
                        type="button"
                        class="cat-af-toggle-btn ${showAutofillBadges ? 'active' : ''}"
                        id="toggle-autofill-badges-btn"
                        data-testid="toggle-autofill-badges-btn"
                        aria-pressed="${showAutofillBadges ? 'true' : 'false'}"
                        title="${showAutofillBadges ? 'Hide autofill badges' : 'Show autofill badges'}"
                      >◎ Auto</button>
                    </div>
                  </th>
                  ${subColHeadersHtml}
                </tr>
              </thead>
              ${groupsHtml}
              ${hiddenSectionHtml}
            </table>
          </div>
        </div>
      </div>
    `;

    // True SPA scroll preservation: restore exact vertical & horizontal scroll positions
    container.scrollTop = prevScrollTop;
    const gridScroll = container.querySelector('.budget-grid-scroll');
    if (gridScroll && prevGridScrollLeft > 0) {
      gridScroll.scrollLeft = prevGridScrollLeft;
    }

    bindEvents(container, monthViews, ctx, latestMonth, activeYear);

    // If user tabbed from a Budgeted cell into an adjacent cell, auto-open it after re-render
    if (pendingFocusKey) {
      const key = pendingFocusKey;
      pendingFocusKey = null;
      const targetBtn = Array.from(container.querySelectorAll('[data-cell-key]'))
        .find((el) => el.getAttribute('data-cell-key') === key);
      if (targetBtn) {
        targetBtn.click();
      }
    }
  }

  function bindEvents(container, monthViews, ctx, latestMonth, activeYear) {
    const { budget, onChangeMonth, onDataMutated } = ctx;
    const focal = monthViews[0]; // leftmost = active/focal month

    // Draggable Category Column Resizer (180px - 480px, persisted via localStorage + CSS var)
    container.querySelectorAll('[data-cat-resizer]').forEach((handle) => {
      handle.addEventListener('dblclick', (e) => {
        e.preventDefault();
        e.stopPropagation();
        catColWidth = DEFAULT_CAT_WIDTH;
        saveCatWidth(catColWidth);
        const page = container.querySelector('.m3-budget-page');
        const table = container.querySelector('.m3-budget-table');
        if (page) page.style.setProperty('--budget-cat-width', `${catColWidth}px`);
        if (table) table.style.minWidth = `${catColWidth + monthViews.length * 268}px`;
        const nextCount = computeVisibleMonthCount(container, catColWidth);
        if (nextCount !== currentMonthCount) render(container, ctx);
      });

      handle.addEventListener('mousedown', (e) => {
        e.preventDefault();
        e.stopPropagation();
        const startX = e.clientX;
        const startW = catColWidth;
        const page = container.querySelector('.m3-budget-page');
        const table = container.querySelector('.m3-budget-table');
        document.body.classList.add('is-resizing-col');
        handle.classList.add('active');

        const onMove = (ev) => {
          const nextW = Math.max(MIN_CAT_WIDTH, Math.min(MAX_CAT_WIDTH, Math.round(startW + (ev.clientX - startX))));
          if (nextW === catColWidth) return;
          catColWidth = nextW;
          if (page) page.style.setProperty('--budget-cat-width', `${catColWidth}px`);
          if (table) table.style.minWidth = `${catColWidth + monthViews.length * 268}px`;
        };

        const onUp = () => {
          document.removeEventListener('mousemove', onMove);
          document.removeEventListener('mouseup', onUp);
          document.body.classList.remove('is-resizing-col');
          handle.classList.remove('active');
          saveCatWidth(catColWidth);
          const nextCount = computeVisibleMonthCount(container, catColWidth);
          if (nextCount !== currentMonthCount && !ctx.isStale?.()) {
            render(container, ctx);
          }
        };

        document.addEventListener('mousemove', onMove);
        document.addEventListener('mouseup', onUp);
      });
    });

    // Ribbon navigation
    container.querySelector('#month-prev-btn')?.addEventListener('click', () => {
      onChangeMonth(shiftMonth(focal.month, -1));
    });
    container.querySelector('#month-next-btn')?.addEventListener('click', () => {
      onChangeMonth(shiftMonth(focal.month, 1));
    });
    container.querySelector('#year-prev-btn')?.addEventListener('click', () => {
      onChangeMonth(shiftMonth(focal.month, -12));
    });
    container.querySelector('#year-next-btn')?.addEventListener('click', () => {
      onChangeMonth(shiftMonth(focal.month, 12));
    });
    container.querySelector('#month-latest-btn')?.addEventListener('click', () => {
      onChangeMonth(latestMonth);
    });
    container.querySelectorAll('[data-ribbon-month]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const ym = btn.getAttribute('data-ribbon-month');
        if (ym) onChangeMonth(ym);
      });
    });

    // Collapse toggles
    container.querySelectorAll('[data-toggle-group]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('data-toggle-group');
        if (collapsedGroups.has(id)) collapsedGroups.delete(id);
        else collapsedGroups.add(id);
        draw(container, monthViews, ctx);
      });
    });

    container.querySelector('#toggle-collapse-all-btn')?.addEventListener('click', () => {
      if (collapsedGroups.size > 0) {
        collapsedGroups.clear();
      } else {
        (focal.groups || []).filter((g) => !g.hidden).forEach((g) => collapsedGroups.add(g.masterCategoryId));
      }
      draw(container, monthViews, ctx);
    });

    container.querySelector('#hidden-categories-toggle')?.addEventListener('click', () => {
      hiddenSectionExpanded = !hiddenSectionExpanded;
      draw(container, monthViews, ctx);
    });

    // Add Master Category Group
    container.querySelector('#add-group-btn')?.addEventListener('click', () => {
      openPromptModal({
        title: 'Add Category Group',
        kicker: 'MASTER CATEGORY',
        label: 'GROUP NAME',
        placeholder: 'e.g. Fixed Obligations',
        submitLabel: 'Add Group',
        testId: 'add-group-modal',
        onSubmit: async (name) => {
          await api.createMasterCategory(budget.id, name);
          showToast(`Created group "${name}"`, 'success');
          await onDataMutated();
        },
      });
    });

    // Add Category (top button)
    container.querySelector('#add-category-btn')?.addEventListener('click', () => {
      const groups = (focal.groups || []).filter((g) => !g.hidden);
      if (groups.length === 0) {
        showToast('Create a Category Group first.', 'info');
        return;
      }
      openAddCategoryWithGroupPicker(budget.id, groups, onDataMutated);
    });

    // Quick add category inside a specific master group
    container.querySelectorAll('[data-add-cat-to]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const groupId = btn.getAttribute('data-add-cat-to');
        const groupName = btn.getAttribute('data-group-name') || 'Group';
        openPromptModal({
          title: `Add Category to ${groupName}`,
          kicker: 'NEW ENVELOPE',
          label: 'CATEGORY NAME',
          placeholder: 'e.g. Groceries',
          submitLabel: 'Add Category',
          testId: 'add-category-modal',
          onSubmit: async (name) => {
            await api.createCategory(budget.id, groupId, name);
            showToast(`Added category "${name}"`, 'success');
            await onDataMutated();
          },
        });
      });
    });

    // In-place click-to-edit Master Category Name (ZERO popups!)
    container.querySelectorAll('[data-inline-rename-master]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const mcId = btn.getAttribute('data-inline-rename-master');
        const oldName = btn.getAttribute('data-master-name') || '';
        startInlineNameEdit({
          btn,
          oldName,
          testId: `master-name-input-${mcId}`,
          onCommit: async (newName) => {
            await api.updateMasterCategory(budget.id, mcId, newName, false);
            showToast(`Renamed group to "${newName}"`, 'success');
            await onDataMutated();
          },
          onCancel: () => {
            if (!ctx.isStale?.()) draw(container, monthViews, ctx);
          },
        });
      });
    });

    // In-place click-to-edit Category Name (ZERO popups!)
    container.querySelectorAll('[data-inline-rename-cat]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const catId = btn.getAttribute('data-inline-rename-cat');
        const oldName = btn.getAttribute('data-cat-name') || '';
        startInlineNameEdit({
          btn,
          oldName,
          testId: `cat-name-input-${catId}`,
          onCommit: async (newName) => {
            await api.updateCategory(budget.id, catId, newName, false);
            showToast(`Renamed category to "${newName}"`, 'success');
            await onDataMutated();
          },
          onCancel: () => {
            if (!ctx.isStale?.()) draw(container, monthViews, ctx);
          },
        });
      });
    });

    // Archive / Hide Category
    container.querySelectorAll('[data-archive-cat]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const catId = btn.getAttribute('data-archive-cat');
        const catName = btn.getAttribute('data-cat-name') || '';
        try {
          await api.updateCategory(budget.id, catId, catName, true);
          if (activeMergeCatId === catId) activeMergeCatId = null;
          showToast(`Hidden "${catName}" (expand Hidden Categories to restore)`, 'info');
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to hide category', 'error');
        }
      });
    });

    // Toggle Category Savings / Investing flag (excluded from Expenses in Analytics)
    container.querySelectorAll('[data-toggle-savings-cat]').forEach((btn) => {
      btn.addEventListener('click', async (e) => {
        e.stopPropagation();
        const catId = btn.getAttribute('data-toggle-savings-cat');
        const catName = btn.getAttribute('data-cat-name') || 'Category';
        const nextVal = btn.getAttribute('data-is-savings') !== '1';
        btn.disabled = true;
        try {
          await api.setCategorySavings(budget.id, catId, nextVal);
          showToast(
            nextVal
              ? `Marked "${catName}" as Savings (excluded from Analytics expenses)`
              : `Removed Savings flag from "${catName}"`,
            nextVal ? 'success' : 'info'
          );
          await onDataMutated();
        } catch (err) {
          btn.disabled = false;
          showToast(err.message || 'Failed to update Savings flag', 'error');
        }
      });
    });

    // Archive / Hide Master Category Group
    container.querySelectorAll('[data-archive-master]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const mcId = btn.getAttribute('data-archive-master');
        const name = btn.getAttribute('data-master-name') || '';
        try {
          await api.updateMasterCategory(budget.id, mcId, name, true);
          showToast(`Hidden group "${name}"`, 'info');
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to hide group', 'error');
        }
      });
    });

    // Unhide Category
    container.querySelectorAll('[data-unhide-cat]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const catId = btn.getAttribute('data-unhide-cat');
        const name = btn.getAttribute('data-cat-name') || '';
        try {
          await api.updateCategory(budget.id, catId, name, false);
          showToast(`Restored category "${name}"`, 'success');
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to restore category', 'error');
        }
      });
    });

    // Unhide Master Category Group
    container.querySelectorAll('[data-unhide-master]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const mcId = btn.getAttribute('data-unhide-master');
        const name = btn.getAttribute('data-master-name') || '';
        try {
          await api.updateMasterCategory(budget.id, mcId, name, false);
          showToast(`Restored group "${name}"`, 'success');
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to restore group', 'error');
        }
      });
    });

    // Inline Merge Category picker
    container.querySelectorAll('[data-open-merge-cat]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const catId = btn.getAttribute('data-open-merge-cat');
        activeMergeCatId = activeMergeCatId === catId ? null : catId;
        draw(container, monthViews, ctx);
      });
    });

    container.querySelector('[data-cancel-merge]')?.addEventListener('click', () => {
      activeMergeCatId = null;
      draw(container, monthViews, ctx);
    });

    container.querySelector('[data-confirm-merge]')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const sourceId = btn.getAttribute('data-confirm-merge');
      const targetId = container.querySelector('#inline-merge-target')?.value || '';
      if (!targetId) {
        showToast('Select a target category to merge into.', 'error');
        return;
      }
      btn.disabled = true;
      btn.textContent = 'Merging…';
      try {
        await api.mergeCategories(budget.id, sourceId, targetId);
        activeMergeCatId = null;
        showToast('Category merged successfully', 'success');
        await onDataMutated();
      } catch (err) {
        showToast(err.message || 'Failed to merge category', 'error');
        btn.disabled = false;
        btn.textContent = 'Merge & Delete Source';
      }
    });

    // Auto-budget month from optional category monthly targets
    container.querySelectorAll('[data-auto-budget-month]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const targetMonth = btn.getAttribute('data-auto-budget-month');
        if (!targetMonth) return;
        const cc = focal.currencyCode || budget.currencyCode || 'USD';
        btn.disabled = true;
        btn.textContent = 'Auto…';
        try {
          // If the user clicked Auto directly from an open inline target/budget input,
          // wait for the blur-triggered save to commit first so Auto sees the latest value.
          if (activeInlineCommit) {
            try {
              await activeInlineCommit;
            } catch {
              // Error already surfaced by the inline commit handler.
            }
          }
          const res = await api.autoBudgetMonth(budget.id, targetMonth);
          if (!res || res.updatedCount === 0) {
            showToast('No active categories have autofill configured', 'info');
            btn.disabled = false;
            btn.textContent = 'Auto';
            return;
          }
          const catLabel = res.updatedCount === 1 ? 'category' : 'categories';
          showToast(
            `Auto-budgeted ${res.updatedCount} ${catLabel} for ${formatMonthLabel(targetMonth)} (${formatMoney(res.totalAllocated, cc)})`,
            'success'
          );
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to auto-budget month', 'error');
          btn.disabled = false;
          btn.textContent = 'Auto';
        }
      });
    });

    // Open Autofill Mode modal dialog (None / Target / Recurring / Avg) per Category
    container.querySelectorAll('[data-open-autofill]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const catId = btn.getAttribute('data-open-autofill');
        const catName = btn.getAttribute('data-cat-name') || 'Category';
        const mode = btn.getAttribute('data-af-mode') || '';
        const rawVal = btn.getAttribute('data-target-val');
        const currentTarget = rawVal !== null && rawVal !== '' ? Number(rawVal) : null;
        const avgMonths = Number.parseInt(btn.getAttribute('data-avg-months') || '0', 10) || 0;
        const cc = focal.currencyCode || budget.currencyCode || 'USD';
        const dp = Number.isInteger(focal.decimalPlaces) ? focal.decimalPlaces : 2;
        openAutofillModal({
          budgetId: budget.id,
          catId,
          catName,
          currentMode: mode,
          currentTarget,
          currentAvgMonths: avgMonths,
          currencyCode: cc,
          decimalPlaces: dp,
          onSaved: onDataMutated,
        });
      });
    });

    // In-place click-to-edit Budgeted cell across all 3 visible months
    container.querySelectorAll('[data-edit-budget]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const catId = btn.getAttribute('data-edit-budget');
        const editMonth = btn.getAttribute('data-edit-month');
        const currentVal = Number(btn.getAttribute('data-budget-val') || 0);
        startInlineBudgetEdit(btn, editMonth, catId, currentVal, monthViews, ctx, container);
      });
    });

    // Clickable non-zero Outflows cells -> floating Swiss expense breakdown popover
    container.querySelectorAll('[data-outflow-cell]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const catId = btn.getAttribute('data-outflow-cat');
        const catName = btn.getAttribute('data-outflow-name') || 'Category';
        const targetMonth = btn.getAttribute('data-outflow-month');
        const totalActivity = Number(btn.getAttribute('data-outflow-total') || 0);
        openOutflowPopover({
          anchorEl: btn,
          catId,
          catName,
          targetMonth,
          totalActivity,
          currencyCode: focal.currencyCode || budget.currencyCode || 'USD',
          ctx,
        });
      });
    });

    // Red-arrow overspending carryover toggle (across all visible months)
    container.querySelectorAll('[data-toggle-overspend]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const catId = btn.getAttribute('data-toggle-overspend');
        const targetMonth = btn.getAttribute('data-overspend-month');
        const cur = btn.getAttribute('data-current-handling') || '';
        const next = cur === 'Confined' ? '' : 'Confined';
        try {
          await api.setOverspendingHandling(budget.id, targetMonth, catId, next);
          showToast(
            next === 'Confined'
              ? 'Red Arrow enabled: overspending carries over inside this category'
              : 'Red Arrow cleared: overspending deducts from next month To Be Budgeted',
            'info'
          );
          await onDataMutated();
        } catch (err) {
          showToast(err.message || 'Failed to update overspending handling', 'error');
        }
      });
    });

    // Autofill status badge visibility toggle in CATEGORY column header
    container.querySelector('#toggle-autofill-badges-btn')?.addEventListener('click', () => {
      showAutofillBadges = !showAutofillBadges;
      saveShowAutofillBadges(showAutofillBadges);
      draw(container, monthViews, ctx);
    });

    // Drag-and-drop category reordering, cross-master moves, and master group reordering (Pointer Events — WKWebView-safe)
    const clearDropIndicators = () => {
      document.body.classList.remove('huey-dragging-row');
      container.querySelectorAll('.drop-indicator-top, .drop-indicator-bottom, .drop-target-master, .is-dragging').forEach((el) => {
        el.classList.remove('drop-indicator-top', 'drop-indicator-bottom', 'drop-target-master', 'is-dragging');
      });
    };

    const isInteractiveDragOrigin = (target) => {
      const el = target?.nodeType === 1 ? target : target?.parentElement;
      if (!el || typeof el.closest !== 'function') return false;
      return Boolean(
        el.closest('input, textarea, select, .huey-select-wrap, .budgeted-cell-btn, .outflow-cell-btn, .row-hover-actions, .master-hover-actions, .cat-target-badge, .cat-savings-badge, .red-arrow-btn, .collapse-toggle')
      );
    };

    const getDropPos = (row, clientY) => {
      const rect = row.getBoundingClientRect();
      return clientY < rect.top + rect.height / 2 ? 'before' : 'after';
    };

    const startPointerDrag = (e, meta) => {
      if (e.button !== 0 || isInteractiveDragOrigin(e.target)) return;
      const pending = {
        ...meta,
        startX: e.clientX,
        startY: e.clientY,
        active: false,
        target: null,
      };
      dragState = pending;

      const suppressClickOnce = (clickEvt) => {
        clickEvt.preventDefault();
        clickEvt.stopPropagation();
        window.removeEventListener('click', suppressClickOnce, true);
      };

      const cleanup = () => {
        window.removeEventListener('pointermove', onMove, true);
        window.removeEventListener('pointerup', onUp, true);
        window.removeEventListener('pointercancel', onCancel, true);
        window.removeEventListener('keydown', onKeyDown, true);
        dragState = null;
        clearDropIndicators();
      };

      const onMove = (moveEvt) => {
        if (!pending.active) {
          if (Math.hypot(moveEvt.clientX - pending.startX, moveEvt.clientY - pending.startY) < 5) {
            return;
          }
          pending.active = true;
          pending.row.classList.add('is-dragging');
          document.body.classList.add('huey-dragging-row');
        }
        moveEvt.preventDefault();

        const rawHit = document.elementFromPoint(moveEvt.clientX, moveEvt.clientY);
        const hitRow = rawHit && typeof rawHit.closest === 'function'
          ? rawHit.closest('tr.cat-row, tr.master-row')
          : null;

        container.querySelectorAll('.drop-indicator-top, .drop-indicator-bottom, .drop-target-master').forEach((el) => {
          if (el !== hitRow) el.classList.remove('drop-indicator-top', 'drop-indicator-bottom', 'drop-target-master');
        });

        if (!hitRow || !container.contains(hitRow)) {
          pending.target = null;
          return;
        }

        if (pending.type === 'category') {
          if (hitRow.classList.contains('cat-row')) {
            const targetId = hitRow.getAttribute('data-category-id') || '';
            const targetMasterId = hitRow.getAttribute('data-master-id') || '';
            const targetIndex = Number.parseInt(hitRow.getAttribute('data-cat-index') || '0', 10);
            if (!targetId || !targetMasterId || targetId === pending.id) {
              hitRow.classList.remove('drop-indicator-top', 'drop-indicator-bottom');
              pending.target = null;
              return;
            }
            const pos = getDropPos(hitRow, moveEvt.clientY);
            hitRow.classList.toggle('drop-indicator-top', pos === 'before');
            hitRow.classList.toggle('drop-indicator-bottom', pos === 'after');
            pending.target = { kind: 'cat', targetId, targetMasterId, targetIndex, pos };
            return;
          }
          if (hitRow.classList.contains('master-row')) {
            const targetMasterId = hitRow.getAttribute('data-master-id') || '';
            const visibleCount = Number.parseInt(hitRow.getAttribute('data-visible-cat-count') || '0', 10);
            if (!targetMasterId) {
              pending.target = null;
              return;
            }
            hitRow.classList.add('drop-target-master');
            pending.target = { kind: 'master-header', targetMasterId, visibleCount };
            return;
          }
        } else if (pending.type === 'master' && hitRow.classList.contains('master-row')) {
          const targetMasterId = hitRow.getAttribute('data-master-id') || '';
          const targetMasterIndex = Number.parseInt(hitRow.getAttribute('data-master-index') || '0', 10);
          if (!targetMasterId || targetMasterId === pending.id) {
            hitRow.classList.remove('drop-indicator-top', 'drop-indicator-bottom');
            pending.target = null;
            return;
          }
          const pos = getDropPos(hitRow, moveEvt.clientY);
          hitRow.classList.toggle('drop-indicator-top', pos === 'before');
          hitRow.classList.toggle('drop-indicator-bottom', pos === 'after');
          pending.target = { kind: 'master', targetMasterId, targetMasterIndex, pos };
          return;
        }

        pending.target = null;
      };

      const onUp = async () => {
        const wasActive = pending.active;
        const dropTarget = pending.target;
        cleanup();

        if (!wasActive) return;

        // Suppress the post-drag click so releasing on an inline-name button never opens rename
        window.addEventListener('click', suppressClickOnce, true);
        setTimeout(() => window.removeEventListener('click', suppressClickOnce, true), 50);

        if (!dropTarget) return;

        if (pending.type === 'category' && dropTarget.kind === 'cat') {
          let nextIndex = dropTarget.pos === 'before' ? dropTarget.targetIndex : dropTarget.targetIndex + 1;
          if (pending.masterId === dropTarget.targetMasterId && pending.index < nextIndex) {
            nextIndex -= 1;
          }
          if (pending.masterId === dropTarget.targetMasterId && nextIndex === pending.index) return;
          try {
            await api.moveCategory(budget.id, pending.id, dropTarget.targetMasterId, nextIndex);
            await onDataMutated();
          } catch (err) {
            showToast(err.message || 'Failed to move category', 'error');
          }
        } else if (pending.type === 'category' && dropTarget.kind === 'master-header') {
          let nextIndex = dropTarget.visibleCount;
          if (pending.masterId === dropTarget.targetMasterId) {
            nextIndex = Math.max(0, dropTarget.visibleCount - 1);
            if (nextIndex === pending.index) return;
          }
          try {
            await api.moveCategory(budget.id, pending.id, dropTarget.targetMasterId, nextIndex);
            await onDataMutated();
          } catch (err) {
            showToast(err.message || 'Failed to move category', 'error');
          }
        } else if (pending.type === 'master' && dropTarget.kind === 'master') {
          let nextIndex = dropTarget.pos === 'before' ? dropTarget.targetMasterIndex : dropTarget.targetMasterIndex + 1;
          if (pending.index < nextIndex) {
            nextIndex -= 1;
          }
          if (nextIndex === pending.index) return;
          try {
            await api.reorderMasterCategory(budget.id, pending.id, nextIndex);
            await onDataMutated();
          } catch (err) {
            showToast(err.message || 'Failed to reorder group', 'error');
          }
        }
      };

      const onCancel = () => cleanup();
      const onKeyDown = (keyEvt) => {
        if (keyEvt.key === 'Escape') {
          keyEvt.preventDefault();
          cleanup();
        }
      };

      window.addEventListener('pointermove', onMove, true);
      window.addEventListener('pointerup', onUp, true);
      window.addEventListener('pointercancel', onCancel, true);
      window.addEventListener('keydown', onKeyDown, true);
    };

    container.querySelectorAll('tr.cat-row').forEach((row) => {
      row.addEventListener('pointerdown', (e) => {
        const id = row.getAttribute('data-category-id') || '';
        const masterId = row.getAttribute('data-master-id') || '';
        const index = Number.parseInt(row.getAttribute('data-cat-index') || '0', 10);
        if (!id || !masterId) return;
        startPointerDrag(e, { type: 'category', id, masterId, index, row });
      });
    });

    container.querySelectorAll('tr.master-row').forEach((row) => {
      row.addEventListener('pointerdown', (e) => {
        const id = row.getAttribute('data-master-id') || '';
        const index = Number.parseInt(row.getAttribute('data-master-index') || '0', 10);
        if (!id) return;
        startPointerDrag(e, { type: 'master', id, masterId: id, index, row });
      });
    });
  }

  async function openOutflowPopover({ anchorEl, catId, catName, targetMonth, totalActivity, currencyCode, ctx }) {
    closeOutflowPopover();
    const myPopSeq = popoverSeq;
    const isCancelled = () => myPopSeq !== popoverSeq || Boolean(ctx.isStale?.());

    const pop = document.createElement('div');
    pop.className = 'outflow-popover';
    pop.setAttribute('role', 'dialog');
    pop.setAttribute('aria-label', `${catName} outflows for ${formatMonthLabel(targetMonth)}`);
    pop.setAttribute('data-testid', 'outflow-detail-popover');
    pop.innerHTML = `
      <div class="outflow-pop-header">
        <div class="outflow-pop-title-group">
          <span class="micro-label">${escapeHtml(formatMonthLabel(targetMonth, true).toUpperCase())} · OUTFLOW BREAKDOWN</span>
          <div class="outflow-pop-title">${escapeHtml(catName)}</div>
        </div>
        <div class="outflow-pop-header-right">
          <span class="outflow-pop-total tabular-num ${totalActivity < 0 ? 'text-ink' : 'text-emerald'}" data-testid="outflow-popover-total">
            ${escapeHtml(formatMoney(totalActivity, currencyCode))}
          </span>
          <button type="button" class="icon-btn" data-outflow-pop-close data-testid="outflow-popover-close" aria-label="Close">×</button>
        </div>
      </div>
      <div class="outflow-pop-body">
        <div class="outflow-pop-loading">Loading contributing transactions…</div>
      </div>
    `;

    document.body.appendChild(pop);
    activePopoverEl = pop;

    const positionPopover = () => {
      const rect = anchorEl.getBoundingClientRect();
      const popW = Math.min(580, window.innerWidth - 32);
      pop.style.width = `${popW}px`;
      const popH = pop.offsetHeight || 220;

      let left = rect.right - popW;
      if (left < 16) left = Math.min(rect.left, window.innerWidth - popW - 16);
      left = Math.max(16, Math.min(left, window.innerWidth - popW - 16));

      let top = rect.bottom + 6;
      if (top + popH > window.innerHeight - 16 && rect.top - popH - 6 >= 16) {
        top = rect.top - popH - 6;
      }
      top = Math.max(16, Math.min(top, window.innerHeight - Math.min(popH, window.innerHeight - 32) - 16));

      pop.style.left = `${left.toFixed(0)}px`;
      pop.style.top = `${top.toFixed(0)}px`;
    };

    positionPopover();

    const onKeyDown = (e) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        closeOutflowPopover();
      }
    };
    const onDocMouseDown = (e) => {
      if (!pop.contains(e.target) && !anchorEl.contains(e.target)) {
        closeOutflowPopover();
      }
    };
    const onResizeOrScroll = () => {
      if (!anchorEl.isConnected) {
        closeOutflowPopover();
      } else {
        positionPopover();
      }
    };

    document.addEventListener('keydown', onKeyDown, true);
    document.addEventListener('mousedown', onDocMouseDown);
    window.addEventListener('resize', onResizeOrScroll);

    activePopoverCleanup = () => {
      document.removeEventListener('keydown', onKeyDown, true);
      document.removeEventListener('mousedown', onDocMouseDown);
      window.removeEventListener('resize', onResizeOrScroll);
    };

    pop.querySelector('[data-outflow-pop-close]')?.addEventListener('click', closeOutflowPopover);

    let res;
    try {
      res = await api.listTransactions(ctx.budget.id, '', `month:${targetMonth}`, catId, 200, 0);
    } catch (err) {
      if (isCancelled()) return;
      const body = pop.querySelector('.outflow-pop-body');
      if (body) {
        body.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load expenses')}</div>`;
      }
      positionPopover();
      return;
    }

    if (isCancelled()) return;

    const onBudgetIds = new Set((ctx.accounts || []).filter((a) => a.onBudget).map((a) => a.id));
    const txs = Array.isArray(res?.transactions) ? res.transactions : [];
    const entries = [];

    for (const tx of txs) {
      if (!tx.date || !tx.date.startsWith(targetMonth)) continue;
      if (onBudgetIds.size > 0 && !onBudgetIds.has(tx.accountId)) continue;

      const ccy = (tx.accountCurrency || currencyCode).toUpperCase();
      if (Array.isArray(tx.subTransactions) && tx.subTransactions.length > 0) {
        for (const st of tx.subTransactions) {
          if (st.categoryId !== catId) continue;
          entries.push({
            date: tx.date,
            accountId: tx.accountId,
            accountName: tx.accountName || '',
            currency: ccy,
            payee: st.payeeName || tx.payeeName || '—',
            memo: st.memo || tx.memo || '',
            amount: st.amount,
            isSplit: true,
          });
        }
      } else if (tx.categoryId === catId) {
        entries.push({
          date: tx.date,
          accountId: tx.accountId,
          accountName: tx.accountName || '',
          currency: ccy,
          payee: tx.payeeName || '—',
          memo: tx.memo || '',
          amount: tx.amount,
          isSplit: false,
        });
      }
    }

    entries.sort((a, b) => (b.date || '').localeCompare(a.date || ''));

    const body = pop.querySelector('.outflow-pop-body');
    if (!body) return;

    if (entries.length === 0) {
      body.innerHTML = `<div class="outflow-pop-empty">No on-budget transactions found for ${escapeHtml(formatMonthLabel(targetMonth))}.</div>`;
    } else {
      const rowsHtml = entries.map((en, idx) => `
        <tr class="outflow-pop-row" data-jump-account="${escapeAttr(en.accountId)}" data-testid="outflow-popover-row-${idx}" title="Click to open ${escapeAttr(en.accountName)} register">
          <td class="mono-text tabular-num op-col-date">${escapeHtml(en.date)}</td>
          <td class="op-col-acc">
            <div class="op-acc-cell">
              <span class="op-acc-name" title="${escapeAttr(en.accountName)}">${escapeHtml(en.accountName)}</span>
              <span class="sidebar-ccy-tag">${escapeHtml(en.currency)}</span>
            </div>
          </td>
          <td class="op-col-payee">
            ${escapeHtml(en.payee)}
            ${en.isSplit ? '<span class="swiss-tag">SPLIT</span>' : ''}
          </td>
          <td class="op-col-memo" title="${escapeAttr(en.memo)}">${escapeHtml(en.memo)}</td>
          <td class="col-num tabular-num op-col-amt ${en.amount > 0 ? 'text-emerald' : 'text-ink'}">
            ${escapeHtml(formatMoney(en.amount, en.currency, { showCode: false, showPlus: en.amount > 0 }))}
          </td>
        </tr>
      `).join('');

      body.innerHTML = `
        <div class="outflow-pop-table-wrap">
          <table class="swiss-table outflow-pop-table">
            <thead>
              <tr>
                <th class="op-col-date">DATE</th>
                <th class="op-col-acc">ACCOUNT</th>
                <th class="op-col-payee">PAYEE</th>
                <th class="op-col-memo">MEMO</th>
                <th class="col-num op-col-amt">AMOUNT</th>
              </tr>
            </thead>
            <tbody>${rowsHtml}</tbody>
          </table>
        </div>
        <div class="outflow-pop-footer">
          <span class="micro-hint tabular-num">${entries.length} contributing ${entries.length === 1 ? 'entry' : 'entries'} · Click any row to open register</span>
          <button type="button" class="link-btn" data-jump-account="" data-testid="outflow-popover-open-register">Open in Register →</button>
        </div>
      `;

      body.querySelectorAll('[data-jump-account]').forEach((el) => {
        el.addEventListener('click', () => {
          const accId = el.getAttribute('data-jump-account') || null;
          closeOutflowPopover();
          if (typeof ctx.onJumpToAccount === 'function') {
            ctx.onJumpToAccount(accId, { categoryId: catId, month: targetMonth });
          }
        });
      });
    }

    positionPopover();
  }

  function startInlineNameEdit({ btn, oldName, testId, onCommit, onCancel }) {
    const parent = btn.parentElement;
    if (!parent || parent.querySelector('input.inline-name-input')) return;

    const input = document.createElement('input');
    input.type = 'text';
    input.className = 'inline-name-input';
    input.value = oldName;
    input.setAttribute('data-testid', testId);
    input.setAttribute('aria-label', 'Edit name');

    btn.replaceWith(input);
    input.focus();
    input.select();

    let finished = false;
    const cancel = () => {
      if (finished) return;
      finished = true;
      onCancel();
    };

    const commit = async ({ fromBlur = false } = {}) => {
      if (finished) return;
      const trimmed = input.value.trim();
      if (!trimmed) {
        if (fromBlur) {
          showToast('Name cannot be empty — reverted', 'error');
          cancel();
          return;
        }
        input.classList.add('input-invalid');
        showToast('Name cannot be empty', 'error');
        input.focus();
        return;
      }
      finished = true;
      if (trimmed === oldName) {
        onCancel();
        return;
      }
      input.disabled = true;
      try {
        await onCommit(trimmed);
      } catch (err) {
        showToast(err.message || 'Rename failed', 'error');
        onCancel();
      }
    };

    input.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        commit({ fromBlur: false });
      } else if (e.key === 'Escape') {
        e.preventDefault();
        cancel();
      }
    });

    input.addEventListener('blur', () => {
      if (!finished) commit({ fromBlur: true });
    });
  }

  function startInlineBudgetEdit(btn, editMonth, catId, currentMilliunits, monthViews, ctx, container) {
    const td = btn.parentElement;
    if (!td || td.querySelector('input')) return;

    closeOutflowPopover();
    closeCalcTooltip();

    // Collect ordered keys for smooth Tab / Shift+Tab cell stepping
    const allKeys = Array.from(container.querySelectorAll('[data-cell-key]'))
      .map((el) => el.getAttribute('data-cell-key'));
    const curKey = `${editMonth}:${catId}`;
    const curIdx = allKeys.indexOf(curKey);
    const isFocal = editMonth === monthViews[0].month;
    const cc = monthViews[0]?.currencyCode || ctx.budget?.currencyCode || 'USD';
    const curSnapped = snapZeroCents(currentMilliunits);
    const initialInputStr = milliunitsToDecimalInput(curSnapped);

    const input = document.createElement('input');
    input.type = 'text';
    input.inputMode = 'decimal';
    input.className = 'inline-budget-input m3-budget-input tabular-num';
    input.value = initialInputStr;
    input.setAttribute('data-testid', isFocal ? `budgeted-input-${catId}` : `budgeted-input-${editMonth}-${catId}`);
    input.setAttribute('aria-label', 'Edit budgeted amount');

    td.innerHTML = '';
    td.appendChild(input);
    input.focus();
    input.select();

    // Mount floating Swiss Mini-Calculator Tooltip anchored to the active input
    const calcTip = document.createElement('div');
    calcTip.className = 'budget-calc-tooltip';
    calcTip.setAttribute('role', 'status');
    calcTip.setAttribute('data-testid', 'budget-calc-tooltip');
    calcTip.innerHTML = `
      <div class="calc-tip-top">
        <span class="micro-label">MINI CALCULATOR</span>
        <span class="calc-tip-cur tabular-num">Current: ${escapeHtml(formatMoney(curSnapped, cc, { showCode: false }))}</span>
      </div>
      <div class="calc-tip-preview tabular-num" data-testid="budget-calc-preview"></div>
      <div class="calc-tip-ops">
        <button type="button" class="calc-op-btn" data-calc-op="+" data-testid="calc-op-add" title="Add relative (+amount)">+</button>
        <button type="button" class="calc-op-btn" data-calc-op="-" data-testid="calc-op-sub" title="Subtract relative (-amount)">−</button>
        <button type="button" class="calc-op-btn" data-calc-op="*" data-testid="calc-op-mul" title="Multiply (*factor)">×</button>
        <button type="button" class="calc-op-btn" data-calc-op="/" data-testid="calc-op-div" title="Divide (/divisor)">÷</button>
        <button type="button" class="calc-op-btn calc-op-eq" data-calc-op="=" data-testid="calc-op-eq" title="Set exact value (e.g. =-50)">=</button>
      </div>
      <div class="calc-tip-hint">+0.75, -0.21, *2, =-50 · <kbd>Enter</kbd> saves</div>
    `;
    document.body.appendChild(calcTip);
    activeCalcEl = calcTip;

    const previewEl = calcTip.querySelector('[data-testid="budget-calc-preview"]');

    const positionCalcTooltip = () => {
      if (!input.isConnected || !calcTip.isConnected) return;
      const rect = input.getBoundingClientRect();
      const tipW = calcTip.offsetWidth || 244;
      const tipH = calcTip.offsetHeight || 110;

      let left = rect.right - tipW;
      if (left < 12) left = Math.max(12, rect.left);
      left = Math.max(12, Math.min(left, window.innerWidth - tipW - 12));

      let top = rect.bottom + 6;
      if (top + tipH > window.innerHeight - 12 && rect.top - tipH - 6 >= 12) {
        top = rect.top - tipH - 6;
      }
      top = Math.max(12, Math.min(top, window.innerHeight - tipH - 12));

      calcTip.style.left = `${left.toFixed(0)}px`;
      calcTip.style.top = `${top.toFixed(0)}px`;
    };

    const updateCalcPreview = () => {
      const res = evaluateBudgetExpression(input.value, curSnapped);
      if (!previewEl) return;
      if (!res.ok) {
        input.classList.add('input-invalid');
        previewEl.className = 'calc-tip-preview calc-tip-invalid tabular-num';
        previewEl.textContent = res.error || 'Invalid expression';
      } else {
        input.classList.remove('input-invalid');
        previewEl.className = 'calc-tip-preview tabular-num';
        const resFmt = formatMoney(res.milliunits, cc, { showCode: false });
        if (res.isRelative || res.isExpr) {
          previewEl.innerHTML = `<span class="calc-expr-lhs">${escapeHtml(res.displayExpr)} =</span> <strong class="calc-expr-res">${escapeHtml(resFmt)}</strong>`;
        } else {
          previewEl.innerHTML = `<span class="calc-expr-lhs">Set to</span> <strong class="calc-expr-res">${escapeHtml(resFmt)}</strong>`;
        }
      }
      positionCalcTooltip();
    };

    // Clickable operator helper buttons use mousedown preventDefault so input never blurs
    calcTip.querySelectorAll('[data-calc-op]').forEach((opBtn) => {
      opBtn.addEventListener('mousedown', (e) => {
        e.preventDefault();
        const op = opBtn.getAttribute('data-calc-op');
        if (!op) return;
        const start = input.selectionStart ?? input.value.length;
        const end = input.selectionEnd ?? input.value.length;
        const allSelected = start === 0 && end === input.value.length && input.value.length > 0;

        if (allSelected) {
          // User just clicked into cell and immediately clicked +, -, *, /, or =
          input.value = op;
          input.setSelectionRange(1, 1);
        } else if (op === '=') {
          if (!input.value.startsWith('=')) {
            input.value = `=${input.value}`;
          }
          input.setSelectionRange(input.value.length, input.value.length);
        } else {
          input.value = `${input.value.slice(0, start)}${op}${input.value.slice(end)}`;
          const caret = start + op.length;
          input.setSelectionRange(caret, caret);
        }
        input.focus();
        updateCalcPreview();
      });
    });

    const onCalcReposition = () => positionCalcTooltip();
    window.addEventListener('resize', onCalcReposition);
    container.addEventListener('scroll', onCalcReposition, true);
    activeCalcCleanup = () => {
      window.removeEventListener('resize', onCalcReposition);
      container.removeEventListener('scroll', onCalcReposition, true);
    };

    updateCalcPreview();
    input.addEventListener('input', updateCalcPreview);

    let finished = false;

    const cancel = () => {
      if (finished) return;
      finished = true;
      closeCalcTooltip();
      if (!ctx.isStale?.()) {
        draw(container, monthViews, ctx);
      }
    };

    const commit = async ({ fromBlur = false, nextKey = null } = {}) => {
      if (finished) return;
      const evalRes = evaluateBudgetExpression(input.value, curSnapped);
      if (!evalRes.ok) {
        if (fromBlur) {
          showToast(`${evalRes.error || 'Invalid expression'} — edit reverted`, 'error');
          cancel();
          return;
        }
        input.classList.add('input-invalid');
        updateCalcPreview();
        showToast(evalRes.error || 'Enter a valid amount or expression (e.g. +0.75, *2)', 'error');
        input.focus();
        return;
      }
      finished = true;
      closeCalcTooltip();
      if (nextKey) pendingFocusKey = nextKey;

      if (evalRes.milliunits === curSnapped) {
        if (!ctx.isStale?.()) draw(container, monthViews, ctx);
        return;
      }
      input.disabled = true;
      const savePromise = (async () => {
        try {
          await api.setCategoryBudget(ctx.budget.id, editMonth, catId, evalRes.milliunits);
          await ctx.onDataMutated();
        } catch (err) {
          pendingFocusKey = null;
          showToast(err.message || 'Failed to update category budget', 'error');
          if (!ctx.isStale?.()) draw(container, monthViews, ctx);
        } finally {
          if (activeInlineCommit === savePromise) {
            activeInlineCommit = null;
          }
        }
      })();
      activeInlineCommit = savePromise;
      await savePromise;
    };

    input.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        commit({ fromBlur: false });
      } else if (e.key === 'Escape') {
        e.preventDefault();
        cancel();
      } else if (e.key === 'Tab') {
        e.preventDefault();
        const delta = e.shiftKey ? -1 : 1;
        const targetIdx = curIdx + delta;
        const nextKey = targetIdx >= 0 && targetIdx < allKeys.length ? allKeys[targetIdx] : null;
        commit({ fromBlur: false, nextKey });
      }
    });

    input.addEventListener('blur', () => {
      if (!finished) {
        commit({ fromBlur: true });
      }
    });
  }

  return { render };
}

function openAutofillModal({
  budgetId,
  catId,
  catName,
  currentMode,
  currentTarget,
  currentAvgMonths,
  currencyCode,
  decimalPlaces,
  onSaved,
}) {
  const initMode = currentMode || '';
  const initTargetStr = currentTarget !== null && currentTarget !== undefined
    ? milliunitsToDecimalInput(currentTarget)
    : '';
  const initAvgStr = String(currentAvgMonths >= 1 ? currentAvgMonths : 3);

  const modes = [
    {
      id: '',
      testId: 'autofill-mode-none',
      title: 'None (Manual)',
      desc: 'Clicking Auto leaves this category untouched.',
    },
    {
      id: 'target',
      testId: 'autofill-mode-target',
      title: 'Target — Fixed Monthly Amount',
      desc: 'Match a fixed target balance (allocated = target − previous leftover).',
    },
    {
      id: 'recurring',
      testId: 'autofill-mode-recurring',
      title: 'Recurring — Copy Previous Month',
      desc: "Fill this month's Budgeted with the previous month's Budgeted amount.",
    },
    {
      id: 'avg',
      testId: 'autofill-mode-avg',
      title: 'Avg — Trailing Outflow Average',
      desc: 'Match the average monthly outflow over the preceding N calendar months (allocated = avg − previous leftover).',
    },
  ];

  const modesHtml = modes.map((m) => `
    <label class="autofill-mode-option ${initMode === m.id ? 'selected' : ''}" data-testid="${escapeAttr(m.testId)}">
      <input type="radio" name="autofill-mode" value="${escapeAttr(m.id)}" ${initMode === m.id ? 'checked' : ''} />
      <span class="autofill-mode-copy">
        <span class="autofill-mode-title">${escapeHtml(m.title)}</span>
        <span class="autofill-mode-desc">${escapeHtml(m.desc)}</span>
      </span>
    </label>
  `).join('');

  openModal({
    title: catName,
    kicker: '',
    width: 'sm',
    testId: 'autofill-modal',
    bodyHtml: `
      <form id="autofill-config-form" class="swiss-form" novalidate>
        <div class="autofill-mode-list">
          ${modesHtml}
        </div>
        <div class="autofill-param-panel ${initMode === 'target' ? '' : 'hidden'}" id="af-target-panel">
          <div class="field">
            <label class="field-label" for="af-target-input">TARGET AMOUNT (${escapeHtml(currencyCode)})</label>
            <input
              id="af-target-input"
              type="text"
              inputmode="decimal"
              class="input tabular-num"
              placeholder="e.g. 1200.00"
              value="${escapeAttr(initTargetStr)}"
              data-testid="autofill-target-input"
            />
          </div>
        </div>
        <div class="autofill-param-panel ${initMode === 'avg' ? '' : 'hidden'}" id="af-avg-panel">
          <div class="field">
            <label class="field-label" for="af-avg-months-input">LOOKBACK MONTHS (N)</label>
            <input
              id="af-avg-months-input"
              type="number"
              min="1"
              max="120"
              step="1"
              class="input tabular-num"
              placeholder="e.g. 3"
              value="${escapeAttr(initAvgStr)}"
              data-testid="autofill-avg-months-input"
            />
          </div>
        </div>
        <div class="inline-error hidden" id="af-error" data-testid="autofill-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel data-testid="autofill-cancel-btn">Cancel</button>
      <button type="submit" form="autofill-config-form" class="btn btn-primary" data-testid="autofill-save-btn">Save Autofill</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#autofill-config-form');
      const targetPanel = card.querySelector('#af-target-panel');
      const avgPanel = card.querySelector('#af-avg-panel');
      const targetInput = card.querySelector('#af-target-input');
      const avgInput = card.querySelector('#af-avg-months-input');
      const errEl = card.querySelector('#af-error');
      const saveBtn = card.querySelector('[data-testid="autofill-save-btn"]');

      const getSelectedMode = () => {
        const checked = card.querySelector('input[name="autofill-mode"]:checked');
        return checked ? checked.value : '';
      };

      const syncPanels = () => {
        const mode = getSelectedMode();
        card.querySelectorAll('.autofill-mode-option').forEach((lbl) => {
          const r = lbl.querySelector('input[type="radio"]');
          lbl.classList.toggle('selected', Boolean(r && r.checked));
        });
        targetPanel?.classList.toggle('hidden', mode !== 'target');
        avgPanel?.classList.toggle('hidden', mode !== 'avg');
        errEl?.classList.add('hidden');
        if (mode === 'target') {
          targetInput?.focus();
          targetInput?.select();
        } else if (mode === 'avg') {
          avgInput?.focus();
          avgInput?.select();
        }
      };

      card.querySelectorAll('input[name="autofill-mode"]').forEach((radio) => {
        radio.addEventListener('change', syncPanels);
      });

      if (initMode === 'target') {
        targetInput?.focus();
        targetInput?.select();
      } else if (initMode === 'avg') {
        avgInput?.focus();
        avgInput?.select();
      }

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const mode = getSelectedMode();
        let targetMilli = null;
        let avgMonths = 0;

        if (mode === 'target') {
          const raw = (targetInput?.value || '').trim();
          if (!raw) {
            errEl.textContent = 'Enter a target amount (or select None to disable autofill).';
            errEl.classList.remove('hidden');
            targetInput?.focus();
            return;
          }
          const evalRes = evaluateBudgetExpression(raw, currentTarget ?? 0);
          if (!evalRes.ok || evalRes.milliunits < 0) {
            errEl.textContent = 'Enter a valid non-negative target amount.';
            errEl.classList.remove('hidden');
            targetInput?.focus();
            return;
          }
          targetMilli = snapToMinorMilliunits(evalRes.milliunits, decimalPlaces);
        } else if (mode === 'avg') {
          const raw = (avgInput?.value || '').trim();
          if (!/^\d+$/.test(raw)) {
            errEl.textContent = 'Enter a whole number of months between 1 and 120.';
            errEl.classList.remove('hidden');
            avgInput?.focus();
            return;
          }
          avgMonths = Number.parseInt(raw, 10);
          if (!Number.isFinite(avgMonths) || avgMonths < 1 || avgMonths > 120) {
            errEl.textContent = 'Lookback months must be between 1 and 120.';
            errEl.classList.remove('hidden');
            avgInput?.focus();
            return;
          }
        }

        errEl.classList.add('hidden');
        saveBtn.disabled = true;
        saveBtn.textContent = 'Saving…';
        try {
          await api.setCategoryAutofill(budgetId, catId, mode, targetMilli, avgMonths);
          if (mode === '') {
            showToast(`Disabled autofill for "${catName}"`, 'info');
          } else if (mode === 'target') {
            showToast(`Set Target autofill for "${catName}" to ${formatMoney(targetMilli, currencyCode)}`, 'success');
          } else if (mode === 'recurring') {
            showToast(`Set Recurring autofill for "${catName}"`, 'success');
          } else if (mode === 'avg') {
            showToast(`Set ${avgMonths}-month Avg autofill for "${catName}"`, 'success');
          }
          close();
          await onSaved();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save autofill settings';
          errEl.classList.remove('hidden');
          saveBtn.disabled = false;
          saveBtn.textContent = 'Save Autofill';
        }
      });
    },
  });
}

function openAddCategoryWithGroupPicker(budgetId, groups, onDataMutated) {
  const opts = groups
    .map((g) => `<option value="${escapeAttr(g.masterCategoryId)}">${escapeHtml(g.name)}</option>`)
    .join('');

  openModal({
    title: 'Add Category',
    kicker: 'NEW BUDGET ENVELOPE',
    width: 'sm',
    testId: 'add-category-picker-modal',
    bodyHtml: `
      <form id="add-cat-picker-form" class="swiss-form" novalidate>
        <div class="field">
          <label class="field-label" for="acp-group">CATEGORY GROUP</label>
          <select id="acp-group" class="select" data-testid="add-category-group-select">
            ${opts}
          </select>
        </div>
        <div class="field">
          <label class="field-label" for="acp-name">CATEGORY NAME</label>
          <input id="acp-name" type="text" class="input" placeholder="e.g. Transit Pass" required data-testid="add-category-name-input" />
        </div>
        <div class="inline-error hidden" id="acp-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="add-cat-picker-form" class="btn btn-primary" data-testid="add-category-submit-btn">Add Category</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#add-cat-picker-form');
      const nameInput = card.querySelector('#acp-name');
      const errEl = card.querySelector('#acp-error');
      const btn = card.querySelector('[data-testid="add-category-submit-btn"]');
      nameInput?.focus();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const groupId = card.querySelector('#acp-group').value;
        const name = nameInput.value.trim();
        if (!name) {
          errEl.textContent = 'Category name is required.';
          errEl.classList.remove('hidden');
          return;
        }
        errEl.classList.add('hidden');
        btn.disabled = true;
        try {
          await api.createCategory(budgetId, groupId, name);
          showToast(`Added category "${name}"`, 'success');
          close();
          await onDataMutated();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to add category';
          errEl.classList.remove('hidden');
          btn.disabled = false;
        }
      });
    },
  });
}
