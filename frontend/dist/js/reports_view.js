/**
 * 03 Analytics View (`reports_view.js`).
 * Period selector (6M, 12M, 24M, All Time), Swiss KPI summary, and hand-crafted crisp
 * `<svg>` charts:
 *   - CHART 01: Net Worth Over Time (Swiss line + area chart with On-Budget Cash trace)
 *   - CHART 02: Monthly Income vs Expense grouped bar chart (full multi-year All-Time support)
 *   - CHART 03: Spending by Master Category horizontal bars
 *   - CHART 04: Top Payees breakdown
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr, formatMoney, formatMonthLabel, currentYearMonth } from './format.js';
import { getMascotSrc } from './theme.js';
import { createAllocationViewController } from './allocation_view.js';
import {
  isValidYM,
  resolveTimeframePreset,
  renderTimeframeTriggerHtml,
  openTimeframePopover,
  closeActiveTimeframePopover,
} from './timeframe_picker.js';

const STORAGE_KEY_REPORTS_TAB = 'huey_reports_active_tab';
const STORAGE_KEY_REPORTS_PERIOD = 'huey_reports_period';
const SAVED_PRESET_IDS = new Set([
  'all',
  'this_month',
  'last_3m',
  'last_6m',
  'last_12m',
  'this_year',
  'last_year',
]);

function loadSavedReportsPeriod(anchorMonth) {
  try {
    const raw = (localStorage.getItem(STORAGE_KEY_REPORTS_PERIOD) || '').trim();
    if (!raw || raw === 'all') {
      return resolveTimeframePreset('all', anchorMonth);
    }
    if (SAVED_PRESET_IDS.has(raw)) {
      return resolveTimeframePreset(raw, anchorMonth);
    }
    if (raw === '6m') return resolveTimeframePreset('last_6m', anchorMonth);
    if (raw === '12m') return resolveTimeframePreset('last_12m', anchorMonth);
    const rangeMatch = raw.match(/^(\d{4}-\d{2})\.\.(\d{4}-\d{2})$/);
    if (rangeMatch && isValidYM(rangeMatch[1]) && isValidYM(rangeMatch[2])) {
      const from = rangeMatch[1] <= rangeMatch[2] ? rangeMatch[1] : rangeMatch[2];
      const through = rangeMatch[1] <= rangeMatch[2] ? rangeMatch[2] : rangeMatch[1];
      return { mode: 'range', from, through, preset: 'custom' };
    }
  } catch {
    // ignore storage errors
  }
  return resolveTimeframePreset('all', anchorMonth);
}

function saveReportsPeriod(tf) {
  try {
    if (!tf || tf.mode === 'all' || tf.preset === 'all') {
      localStorage.setItem(STORAGE_KEY_REPORTS_PERIOD, 'all');
      return;
    }
    if (tf.preset && SAVED_PRESET_IDS.has(tf.preset)) {
      localStorage.setItem(STORAGE_KEY_REPORTS_PERIOD, tf.preset);
      return;
    }
    if (isValidYM(tf.from) && isValidYM(tf.through)) {
      localStorage.setItem(STORAGE_KEY_REPORTS_PERIOD, `${tf.from}..${tf.through}`);
      return;
    }
    localStorage.setItem(STORAGE_KEY_REPORTS_PERIOD, 'all');
  } catch {
    // ignore storage errors
  }
}

function loadSavedReportsTab() {
  try {
    const v = localStorage.getItem(STORAGE_KEY_REPORTS_TAB);
    if (v === 'cashflow' || v === 'allocation') return v;
  } catch {
    // ignore storage errors
  }
  return 'cashflow';
}

function saveReportsTab(tab) {
  try {
    localStorage.setItem(STORAGE_KEY_REPORTS_TAB, tab);
  } catch {
    // ignore storage errors
  }
}

export function createReportsViewController() {
  let activeTab = loadSavedReportsTab(); // 'cashflow' | 'allocation'
  let timeframe = null; // initialized on first render from saved preference or All Dates default
  let lastBudgetId = '';
  let availableMonths = [];
  let localSeq = 0;
  const allocationView = createAllocationViewController();

  function getAnchorMonth(budget) {
    return budget?.latestMonth || availableMonths[0] || currentYearMonth();
  }

  function ensureTimeframe(budget) {
    if (!timeframe || lastBudgetId !== (budget?.id || '')) {
      lastBudgetId = budget?.id || '';
      availableMonths = [];
      timeframe = loadSavedReportsPeriod(getAnchorMonth(budget));
    }
    return timeframe;
  }

  function buildTabBarHtml() {
    return `
      <div class="reports-tabs" role="tablist" aria-label="Analytics sections" data-testid="reports-tab-bar">
        <button
          type="button"
          role="tab"
          aria-selected="${activeTab === 'cashflow' ? 'true' : 'false'}"
          class="reports-tab-btn ${activeTab === 'cashflow' ? 'active' : ''}"
          data-reports-tab="cashflow"
          data-testid="reports-tab-cashflow"
        >Cash Flow &amp; Net Worth</button>
        <button
          type="button"
          role="tab"
          aria-selected="${activeTab === 'allocation' ? 'true' : 'false'}"
          class="reports-tab-btn ${activeTab === 'allocation' ? 'active' : ''}"
          data-reports-tab="allocation"
          data-testid="reports-tab-allocation"
        >Asset Allocation</button>
      </div>
    `;
  }

  let latestCtx = null;

  function bindTabClicks(container, ctx) {
    container.querySelectorAll('[data-reports-tab]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const next = btn.getAttribute('data-reports-tab');
        if (!next || next === activeTab) return;
        closeActiveTimeframePopover();
        activeTab = next;
        saveReportsTab(activeTab);
        container.scrollTop = 0;
        render(container, latestCtx || ctx);
      });
    });
  }

  function bindTimeframeTrigger(container, ctx) {
    const triggerEl = container.querySelector('#reports-timeframe-trigger');
    triggerEl?.addEventListener('click', () => {
      const activeCtx = latestCtx || ctx;
      const tf = ensureTimeframe(activeCtx.budget);
      openTimeframePopover({
        triggerEl,
        tf,
        anchorMonth: getAnchorMonth(activeCtx.budget),
        availableMonths,
        align: 'right',
        testIdPrefix: 'reports-tf',
        onApply: (nextTf) => {
          timeframe = nextTf;
          saveReportsPeriod(nextTf);
          render(container, latestCtx || activeCtx);
        },
      });
    });
  }

  async function render(container, ctx) {
    latestCtx = ctx;
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    const { budget } = ctx;
    if (!budget) {
      closeActiveTimeframePopover();
      container.innerHTML = `
        <div class="empty-state-panel" data-testid="reports-empty-state">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey mascot" class="empty-mascot" data-huey-mascot />
          <h2 class="empty-title">No Budget Selected</h2>
          <p class="empty-desc">Create a budget or import a legacy budget file to view analytics.</p>
        </div>
      `;
      return;
    }

    const tf = ensureTimeframe(budget);

    if (activeTab === 'allocation') {
      const existingSlot = container.querySelector('#reports-allocation-slot');
      if (!existingSlot) {
        container.innerHTML = `
          <div class="view-page" data-testid="reports-view">
            <header class="view-header">
              <div class="view-header-left">
                <div class="view-title-row">
                  <h1 class="view-title">Analytics</h1>
                  <span class="swiss-tag mono-text" id="reports-alloc-base-tag">${escapeHtml((budget.currencyCode || 'USD').toUpperCase())} BASE</span>
                </div>
              </div>
              <div class="view-header-actions reports-header-actions">
                ${buildTabBarHtml()}
              </div>
            </header>
            <div id="reports-allocation-slot" data-testid="reports-allocation-slot"></div>
          </div>
        `;
        bindTabClicks(container, ctx);
      } else {
        const baseTag = container.querySelector('#reports-alloc-base-tag');
        if (baseTag) baseTag.textContent = `${(budget.currencyCode || 'USD').toUpperCase()} BASE`;
      }
      const slot = container.querySelector('#reports-allocation-slot');
      if (slot) {
        await allocationView.render(slot, {
          ...ctx,
          isStale: () => stale() || activeTab !== 'allocation',
        });
      }
      return;
    }

    // True SPA: render the Analytics header + tab bar immediately on cold mount so the user can
    // switch to Asset Allocation (or change timeframe) at t = 0ms and cancel any in-flight GetReport.
    const alreadyMounted = Boolean(container.querySelector('[data-testid="reports-kpi-strip"]'));
    if (!alreadyMounted) {
      container.innerHTML = `
        <div class="view-page" data-testid="reports-view">
          <header class="view-header">
            <div class="view-header-left">
              <div class="view-title-row">
                <h1 class="view-title">Analytics</h1>
                <span class="swiss-tag mono-text">${escapeHtml((budget.currencyCode || 'USD').toUpperCase())} BASE</span>
              </div>
            </div>
            <div class="view-header-actions reports-header-actions">
              ${renderTimeframeTriggerHtml({
                tf,
                id: 'reports-timeframe-trigger',
                testId: 'reports-timeframe-trigger',
                ariaLabel: 'Select analytics timeframe',
              })}
              ${buildTabBarHtml()}
            </div>
          </header>
          <div class="view-loading">Computing analytics…</div>
        </div>
      `;
      bindTabClicks(container, ctx);
      bindTimeframeTrigger(container, ctx);
    }

    const startMonth = tf.mode === 'all' ? 'all' : (tf.from || '');
    const endMonth = tf.mode === 'all' ? '' : (tf.through || '');

    let report;
    try {
      report = await api.getReport(budget.id, startMonth, endMonth);
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load analytics report')}</div>`;
      return;
    }

    if (stale() || activeTab !== 'cashflow') return;

    const trends = Array.isArray(report?.monthlyTrends) ? report.monthlyTrends : [];
    const netWorthTrends = Array.isArray(report?.netWorthTrends) ? report.netWorthTrends : [];
    if (Array.isArray(report?.availableMonths) && report.availableMonths.length > 0) {
      availableMonths = report.availableMonths;
    } else if (trends.length > 0) {
      availableMonths = trends.map((t) => t.month).filter(Boolean).sort((a, b) => b.localeCompare(a));
    }

    draw(container, report, trends, netWorthTrends, ctx);
  }

  function draw(container, report, trends, netWorthTrends, ctx) {
    const prevScrollTop = container.scrollTop;
    const cc = report.currencyCode || ctx.budget.currencyCode || 'USD';
    const rangeStart = report.startMonth || trends[0]?.month || netWorthTrends[0]?.month || '';
    const rangeEnd = report.endMonth || trends[trends.length - 1]?.month || netWorthTrends[netWorthTrends.length - 1]?.month || '';
    const rangeLabel = rangeStart && rangeEnd
      ? `${formatMonthLabel(rangeStart)} — ${formatMonthLabel(rangeEnd)}`
      : '—';

    const savingsClass = report.netSavings >= 0 ? 'kpi-value-emerald' : 'kpi-value-red';
    const rateStr = `${Number(report.savingsRate || 0).toFixed(1)}%`;

    let nwDeltaHtml = '';
    if (netWorthTrends.length >= 2) {
      const firstNW = netWorthTrends[0].netWorth || 0;
      const lastNW = netWorthTrends[netWorthTrends.length - 1].netWorth || 0;
      const delta = lastNW - firstNW;
      const deltaClass = delta >= 0 ? 'swiss-tag-emerald' : 'swiss-tag-red';
      nwDeltaHtml = `<span class="swiss-tag tabular-num ${deltaClass}" data-testid="net-worth-delta">${escapeHtml(formatMoney(delta, cc, { showPlus: delta > 0 }))} period Δ</span>`;
    }

    container.innerHTML = `
      <div class="view-page" data-testid="reports-view">
        <header class="view-header">
          <div class="view-header-left">
            <div class="view-title-row">
              <h1 class="view-title">Analytics</h1>
              <span class="swiss-tag mono-text" data-testid="reports-base-tag">${escapeHtml(cc.toUpperCase())} BASE</span>
            </div>
          </div>

          <div class="view-header-actions reports-header-actions">
            ${renderTimeframeTriggerHtml({
              tf: ensureTimeframe(ctx.budget),
              id: 'reports-timeframe-trigger',
              testId: 'reports-timeframe-trigger',
              ariaLabel: 'Select analytics timeframe',
            })}
            ${buildTabBarHtml()}
          </div>
        </header>

        <!-- 4-Cell KPI Strip -->
        <section class="kpi-strip kpi-strip-4" data-testid="reports-kpi-strip">
          <div class="kpi-cell">
            <div class="kpi-label">TOTAL INCOME</div>
            <div class="kpi-value tabular-num kpi-value-emerald" data-testid="report-total-income">
              ${escapeHtml(formatMoney(report.totalIncome, cc))}
            </div>
            <div class="kpi-sub">On-budget inflows</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">TOTAL EXPENSE</div>
            <div class="kpi-value tabular-num" data-testid="report-total-expense">
              ${escapeHtml(formatMoney(report.totalExpense, cc))}
            </div>
            <div class="kpi-sub">Categorized outflows</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">NET SAVINGS</div>
            <div class="kpi-value tabular-num ${savingsClass}" data-testid="report-net-savings">
              ${escapeHtml(formatMoney(report.netSavings, cc, { showPlus: report.netSavings > 0 }))}
            </div>
            <div class="kpi-sub">Income minus expenses</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">SAVINGS RATE</div>
            <div class="kpi-value tabular-num ${report.savingsRate >= 0 ? 'kpi-value-emerald' : 'kpi-value-red'}" data-testid="report-savings-rate">
              ${escapeHtml(rateStr)}
            </div>
            <div class="kpi-sub">Net Worth ${escapeHtml(formatMoney(report.netWorth, cc))}</div>
          </div>
        </section>

        <!-- Chart 01: Net Worth Over Time -->
        <section class="panel-card chart-card" data-testid="net-worth-chart-card">
          <div class="panel-header">
            <div>
              <div class="micro-label">${netWorthTrends.length} MONTHS</div>
              <h2 class="panel-title">Net Worth Over Time</h2>
            </div>
            <div class="chart-legend">
              ${nwDeltaHtml}
              <span class="legend-item"><span class="legend-swatch swatch-obsidian"></span>Net Worth</span>
              <span class="legend-item"><span class="legend-swatch swatch-emerald"></span>On-Budget Cash</span>
            </div>
          </div>
          <div class="svg-chart-wrap nw-chart-wrap" data-testid="net-worth-svg-wrap">
            ${buildNetWorthLineChartSVG(netWorthTrends, cc)}
            <div class="nw-tooltip hidden" id="nw-tooltip" data-testid="net-worth-hover-readout"></div>
          </div>
        </section>

        <!-- Chart 02: Monthly Income vs Expense -->
        <section class="panel-card chart-card" data-testid="income-expense-chart-card">
          <div class="panel-header">
            <div>
              <div class="micro-label">${trends.length} MONTHS</div>
              <h2 class="panel-title">Monthly Income vs Expense</h2>
            </div>
            <div class="chart-legend">
              <span class="legend-item"><span class="legend-swatch swatch-emerald"></span>Income</span>
              <span class="legend-item"><span class="legend-swatch swatch-obsidian"></span>Expense</span>
            </div>
          </div>
          <div class="svg-chart-wrap" data-testid="income-expense-svg-wrap">
            ${buildMonthlyBarChartSVG(trends, cc)}
          </div>
        </section>

        <!-- Bottom 2-column grid: Category Spending + Top Payees -->
        <div class="two-col-grid">
          <section class="panel-card" data-testid="category-spending-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Spending by Master Category</h2>
              </div>
              <span class="mono-meta">${(report.categorySpending || []).length} GROUPS</span>
            </div>
            <div class="panel-body">
              ${buildHorizontalBarsHtml(report.categorySpending || [], cc, 'category')}
            </div>
          </section>

          <section class="panel-card" data-testid="top-payees-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Top Payees</h2>
              </div>
              <span class="mono-meta">TOP ${(report.topPayees || []).length}</span>
            </div>
            <div class="panel-body">
              ${buildHorizontalBarsHtml(report.topPayees || [], cc, 'payee')}
            </div>
          </section>
        </div>
      </div>
    `;

    container.scrollTop = prevScrollTop;

    bindTabClicks(container, ctx);
    bindTimeframeTrigger(container, ctx);
    bindNetWorthCrosshair(container, netWorthTrends, cc);
  }

  return { render };
}

function bindNetWorthCrosshair(container, points, cc) {
  if (!points || points.length === 0) return;
  const wrap = container.querySelector('.nw-chart-wrap');
  const svg = wrap?.querySelector('[data-testid="net-worth-svg"]');
  const crosshair = svg?.querySelector('#nw-crosshair');
  const chLine = svg?.querySelector('#nw-ch-line');
  const chNwDot = svg?.querySelector('#nw-ch-nw-dot');
  const chObDot = svg?.querySelector('#nw-ch-ob-dot');
  const tooltip = wrap?.querySelector('#nw-tooltip');
  if (!wrap || !svg || !crosshair || !chLine || !chNwDot || !chObDot || !tooltip) return;

  const width = Number(svg.getAttribute('data-vb-w')) || 980;
  const padLeft = Number(svg.getAttribute('data-pad-left')) || 78;
  const padRight = Number(svg.getAttribute('data-pad-right')) || 22;
  const padTop = Number(svg.getAttribute('data-pad-top')) || 20;
  const plotW = width - padLeft - padRight;
  const plotH = Number(svg.getAttribute('data-plot-h')) || 194;
  const yMin = Number(svg.getAttribute('data-y-min')) || 0;
  const ySpan = Math.max(1000, Number(svg.getAttribute('data-y-span')) || 1000);

  const yOf = (val) => padTop + plotH - ((val - yMin) / ySpan) * plotH;
  const xOf = (idx) => points.length === 1
    ? padLeft + plotW / 2
    : padLeft + (idx / (points.length - 1)) * plotW;

  const updateAtClientPos = (clientX) => {
    const svgRect = svg.getBoundingClientRect();
    const wrapRect = wrap.getBoundingClientRect();
    if (svgRect.width <= 0) return;

    const svgX = ((clientX - svgRect.left) / svgRect.width) * width;
    const clampedX = Math.max(padLeft, Math.min(width - padRight, svgX));
    const frac = points.length === 1 ? 0 : (clampedX - padLeft) / plotW;
    const idx = Math.max(0, Math.min(points.length - 1, Math.round(frac * (points.length - 1))));
    const pt = points[idx];
    if (!pt) return;

    const cx = xOf(idx);
    const nwY = yOf(pt.netWorth || 0);
    const obY = yOf(pt.onBudget || 0);

    chLine.setAttribute('x1', cx.toFixed(1));
    chLine.setAttribute('x2', cx.toFixed(1));
    chNwDot.setAttribute('cx', cx.toFixed(1));
    chNwDot.setAttribute('cy', nwY.toFixed(1));
    chObDot.setAttribute('cx', cx.toFixed(1));
    chObDot.setAttribute('cy', obY.toFixed(1));
    crosshair.classList.remove('hidden');

    tooltip.innerHTML = `
      <div class="nw-tip-month">${escapeHtml(formatMonthLabel(pt.month, true))}</div>
      <div class="nw-tip-row">
        <span class="nw-tip-label"><span class="legend-swatch swatch-obsidian"></span>Net Worth</span>
        <strong class="tabular-num">${escapeHtml(formatMoney(pt.netWorth || 0, cc))}</strong>
      </div>
      <div class="nw-tip-row">
        <span class="nw-tip-label"><span class="legend-swatch swatch-emerald"></span>On-Budget</span>
        <span class="tabular-num text-emerald">${escapeHtml(formatMoney(pt.onBudget || 0, cc))}</span>
      </div>
      <div class="nw-tip-row">
        <span class="nw-tip-label"><span class="legend-swatch swatch-slate"></span>Tracking</span>
        <span class="tabular-num text-muted">${escapeHtml(formatMoney(pt.tracking || 0, cc))}</span>
      </div>
    `;
    tooltip.classList.remove('hidden');

    // Convert snapped SVG x to wrapper pixel coordinate & auto-flip near right edge
    const pixelX = (svgRect.left - wrapRect.left) + (cx / width) * svgRect.width;
    const tipW = tooltip.offsetWidth || 210;
    const flipLeft = pixelX + 14 + tipW > wrapRect.width - 10;
    const leftPos = flipLeft
      ? Math.max(8, pixelX - tipW - 14)
      : Math.min(wrapRect.width - tipW - 8, pixelX + 14);

    tooltip.style.left = `${leftPos.toFixed(0)}px`;
    tooltip.style.top = '14px';
  };

  svg.addEventListener('mousemove', (e) => {
    updateAtClientPos(e.clientX);
  });

  svg.addEventListener('mouseleave', () => {
    crosshair.classList.add('hidden');
    tooltip.classList.add('hidden');
  });
}

/**
 * Shared smart X-axis tick planner for both 6M/12M/24M and 120+ month multi-year All-Time ranges.
 * Guarantees zero label collisions via horizontal pixel spacing (`minGap`).
 */
function buildSmartXTicks(months, getX, yPos) {
  const n = months.length;
  if (n === 0) return '';

  const useYearTicks = n > 30;
  const minGap = useYearTicks ? 52 : 58;
  const lastX = getX(n - 1);
  let lastRenderedX = -Infinity;
  let out = '';

  const renderTick = (x, label) => {
    lastRenderedX = x;
    out += `<text x="${x.toFixed(1)}" y="${yPos}" text-anchor="middle" fill="var(--ink-muted)" font-family="IBM Plex Mono, monospace" font-size="10">${escapeHtml(label)}</text>`;
  };

  if (useYearTicks) {
    let seenYear = '';
    for (let i = 0; i < n; i++) {
      const m = months[i] || '';
      const yr = m.slice(0, 4);
      const x = getX(i);
      const isNewYear = yr && yr !== seenYear;
      if (isNewYear) {
        seenYear = yr;
        if (x - lastRenderedX >= minGap && (i === n - 1 || lastX - x >= minGap)) {
          renderTick(x, yr);
        }
      }
    }
    // Always show final point year/month if sufficiently spaced from previous tick
    const lastM = months[n - 1] || '';
    if (lastX - lastRenderedX >= minGap) {
      renderTick(lastX, shortMonthTick(lastM));
    }
  } else {
    for (let i = 0; i < n; i++) {
      const x = getX(i);
      const isLast = i === n - 1;
      const fitsSpacing = (x - lastRenderedX >= minGap) && (lastX - x >= minGap);
      if (isLast || fitsSpacing) {
        renderTick(x, shortMonthTick(months[i] || ''));
      }
    }
  }

  return out;
}

function buildNetWorthLineChartSVG(points, cc) {
  if (!points || points.length === 0) {
    return `<div class="chart-empty">No net worth history available for this period.</div>`;
  }

  const hasNonZero = points.some((p) => (p.netWorth || 0) !== 0 || (p.onBudget || 0) !== 0);
  if (!hasNonZero) {
    return `<div class="chart-empty">No recorded account balances in the selected period.</div>`;
  }

  const width = 980;
  const height = 250;
  const padLeft = 78;
  const padRight = 22;
  const padTop = 20;
  const padBottom = 36;
  const plotW = width - padLeft - padRight;
  const plotH = height - padTop - padBottom;

  let rawMin = 0;
  let rawMax = 0;
  for (const p of points) {
    rawMin = Math.min(rawMin, p.netWorth || 0, p.onBudget || 0);
    rawMax = Math.max(rawMax, p.netWorth || 0, p.onBudget || 0);
  }
  const yMax = rawMax > 0 ? niceCeiling(rawMax) : 0;
  const yMin = rawMin < 0 ? -niceCeiling(Math.abs(rawMin)) : 0;
  const span = Math.max(1000, yMax - yMin);

  const yOf = (val) => padTop + plotH - ((val - yMin) / span) * plotH;
  const xOf = (idx) => points.length === 1
    ? padLeft + plotW / 2
    : padLeft + (idx / (points.length - 1)) * plotW;

  const ticks = 4;
  let gridLines = '';
  for (let i = 0; i <= ticks; i++) {
    const val = yMin + (span / ticks) * i;
    const y = yOf(val);
    const isZero = Math.abs(val) < 1;
    gridLines += `
      <line x1="${padLeft}" y1="${y.toFixed(1)}" x2="${width - padRight}" y2="${y.toFixed(1)}" stroke="${isZero ? 'var(--ink-secondary)' : 'var(--border-light)'}" stroke-width="1" />
      <text x="${padLeft - 10}" y="${(y + 4).toFixed(1)}" text-anchor="end" fill="var(--ink-muted)" font-family="IBM Plex Mono, monospace" font-size="10">${escapeHtml(formatCompactAxis(val))}</text>
    `;
  }

  // Explicit zero baseline if range crosses negative <-> positive
  const zeroY = yOf(0);
  if (yMin < 0 && yMax > 0) {
    gridLines += `<line x1="${padLeft}" y1="${zeroY.toFixed(1)}" x2="${width - padRight}" y2="${zeroY.toFixed(1)}" stroke="var(--ink-secondary)" stroke-width="1" stroke-dasharray="3,2" />`;
  }

  const nwCoords = points.map((p, i) => [xOf(i), yOf(p.netWorth || 0)]);
  const obCoords = points.map((p, i) => [xOf(i), yOf(p.onBudget || 0)]);

  const nwPath = nwCoords.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ');
  const obPath = obCoords.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ');

  const areaBaseY = Math.min(padTop + plotH, Math.max(padTop, zeroY));
  const nwAreaPath = nwCoords.length > 1
    ? `${nwPath} L${nwCoords[nwCoords.length - 1][0].toFixed(1)},${areaBaseY.toFixed(1)} L${nwCoords[0][0].toFixed(1)},${areaBaseY.toFixed(1)} Z`
    : '';

  const showDots = points.length <= 24;
  let staticDots = '';
  points.forEach((pt, idx) => {
    const [x, y] = nwCoords[idx];
    if (showDots || idx === points.length - 1) {
      staticDots += `<circle cx="${x.toFixed(1)}" cy="${y.toFixed(1)}" r="${idx === points.length - 1 ? 3.5 : 2.5}" fill="var(--obsidian)" stroke="var(--surface)" stroke-width="1" />`;
    }
  });

  const xTicks = buildSmartXTicks(points.map((p) => p.month), xOf, height - 12);

  return `
    <svg
      class="swiss-svg-chart nw-interactive-svg"
      viewBox="0 0 ${width} ${height}"
      width="100%"
      height="${height}"
      role="img"
      aria-label="Net Worth Over Time line chart"
      data-testid="net-worth-svg"
      data-vb-w="${width}"
      data-pad-left="${padLeft}"
      data-pad-right="${padRight}"
      data-pad-top="${padTop}"
      data-plot-h="${plotH}"
      data-y-min="${yMin}"
      data-y-span="${span}"
    >
      ${gridLines}
      ${nwAreaPath ? `<path d="${nwAreaPath}" fill="var(--ink)" fill-opacity="0.07" />` : ''}
      <path d="${obPath}" fill="none" stroke="var(--emerald)" stroke-width="1.5" stroke-dasharray="4,3" />
      <path d="${nwPath}" fill="none" stroke="var(--obsidian)" stroke-width="2" />
      ${staticDots}
      <g class="nw-crosshair hidden" id="nw-crosshair" pointer-events="none">
        <line id="nw-ch-line" x1="${padLeft}" y1="${padTop}" x2="${padLeft}" y2="${padTop + plotH}" stroke="var(--accent-red)" stroke-width="1" stroke-dasharray="3,2" />
        <circle id="nw-ch-ob-dot" cx="${padLeft}" cy="${padTop}" r="3.5" fill="var(--emerald)" stroke="var(--surface)" stroke-width="1.5" />
        <circle id="nw-ch-nw-dot" cx="${padLeft}" cy="${padTop}" r="4.5" fill="var(--obsidian)" stroke="var(--accent-red)" stroke-width="2" />
      </g>
      <rect x="${padLeft}" y="${padTop}" width="${plotW}" height="${plotH}" fill="transparent" />
      ${xTicks}
    </svg>
  `;
}

function buildMonthlyBarChartSVG(trends, cc) {
  if (!trends || trends.length === 0) {
    return `<div class="chart-empty">No monthly data available for this period.</div>`;
  }

  const maxVal = trends.reduce((acc, p) => Math.max(acc, p.income || 0, p.expense || 0), 0);
  if (maxVal === 0) {
    return `<div class="chart-empty">No recorded income or expenses in the selected period.</div>`;
  }

  const width = 980;
  const height = 270;
  const padLeft = 78;
  const padRight = 20;
  const padTop = 20;
  const padBottom = 38;
  const plotW = width - padLeft - padRight;
  const plotH = height - padTop - padBottom;

  const yMax = niceCeiling(maxVal);
  const ticks = 4;

  let gridLines = '';
  for (let i = 0; i <= ticks; i++) {
    const val = (yMax / ticks) * i;
    const y = padTop + plotH - (val / yMax) * plotH;
    const label = formatCompactAxis(val);
    gridLines += `
      <line x1="${padLeft}" y1="${y.toFixed(1)}" x2="${width - padRight}" y2="${y.toFixed(1)}" stroke="${i === 0 ? 'var(--ink-secondary)' : 'var(--border-light)'}" stroke-width="1" />
      <text x="${padLeft - 10}" y="${(y + 4).toFixed(1)}" text-anchor="end" fill="var(--ink-muted)" font-family="IBM Plex Mono, monospace" font-size="10">${escapeHtml(label)}</text>
    `;
  }

  const slotW = plotW / trends.length;
  const barGroupW = Math.min(44, slotW * 0.78);
  const barGap = slotW < 10 ? 0.5 : Math.max(1, Math.min(4, barGroupW * 0.1));
  const barW = Math.max(1.5, (barGroupW - barGap) / 2);

  const cxOf = (idx) => padLeft + idx * slotW + slotW / 2;

  let bars = '';
  trends.forEach((pt, idx) => {
    const cx = cxOf(idx);
    const incH = Math.max(0, ((pt.income || 0) / yMax) * plotH);
    const expH = Math.max(0, ((pt.expense || 0) / yMax) * plotH);
    const xInc = cx - barW - barGap / 2;
    const xExp = cx + barGap / 2;
    const yInc = padTop + plotH - incH;
    const yExp = padTop + plotH - expH;

    const tip = `${formatMonthLabel(pt.month)} · Income ${formatMoney(pt.income, cc)} · Expense ${formatMoney(pt.expense, cc)}`;

    bars += `
      <g class="chart-bar-group">
        <title>${escapeHtml(tip)}</title>
        <rect x="${xInc.toFixed(1)}" y="${yInc.toFixed(1)}" width="${barW.toFixed(1)}" height="${Math.max(incH, pt.income > 0 ? 2 : 0).toFixed(1)}" fill="var(--emerald)" rx="${barW >= 4 ? 1 : 0}" />
        <rect x="${xExp.toFixed(1)}" y="${yExp.toFixed(1)}" width="${barW.toFixed(1)}" height="${Math.max(expH, pt.expense > 0 ? 2 : 0).toFixed(1)}" fill="var(--obsidian)" rx="${barW >= 4 ? 1 : 0}" />
      </g>
    `;
  });

  const xTicks = buildSmartXTicks(trends.map((p) => p.month), cxOf, height - 14);

  return `
    <svg class="swiss-svg-chart" viewBox="0 0 ${width} ${height}" width="100%" height="${height}" role="img" aria-label="Monthly Income vs Expense bar chart" data-testid="income-expense-svg">
      ${gridLines}
      ${bars}
      ${xTicks}
    </svg>
  `;
}

function buildHorizontalBarsHtml(items, cc, kind) {
  if (!items || items.length === 0) {
    return `<div class="chart-empty">No spending recorded in this period.</div>`;
  }

  const maxAmt = items.reduce((m, it) => Math.max(m, it.amount || 0), 0) || 1;
  const palette = kind === 'category'
    ? ['var(--accent-red)', 'var(--obsidian)', 'var(--emerald)', 'var(--ink-secondary)', 'var(--ink-muted)', 'var(--border-strong)']
    : ['var(--obsidian)', 'var(--ink-secondary)', 'var(--emerald)', 'var(--ink-muted)'];

  return `
    <div class="hbar-list" data-testid="${kind}-bars-list">
      ${items.map((item, idx) => {
        const pctWidth = Math.max(2, Math.round((item.amount / maxAmt) * 100));
        const color = palette[idx % palette.length];
        return `
          <div class="hbar-row" data-testid="${kind}-bar-row-${idx}">
            <div class="hbar-meta">
              <span class="hbar-name">
                <span class="hbar-index">${String(idx + 1).padStart(2, '0')}</span>
                ${escapeHtml(item.name)}
              </span>
              <span class="hbar-numbers tabular-num">
                <strong>${escapeHtml(formatMoney(item.amount, cc))}</strong>
                <span class="hbar-pct">${Number(item.percentage || 0).toFixed(1)}%</span>
              </span>
            </div>
            <div class="hbar-track">
              <div class="hbar-fill" style="width: ${pctWidth}%; background: ${color};"></div>
            </div>
          </div>
        `;
      }).join('')}
    </div>
  `;
}

function niceCeiling(milliunits) {
  const units = Math.abs(milliunits) / 1000;
  if (units <= 10) return 10000;
  const mag = Math.pow(10, Math.floor(Math.log10(units)));
  const norm = units / mag;
  let step = 1;
  if (norm <= 1.5) step = 1.5;
  else if (norm <= 2) step = 2;
  else if (norm <= 3) step = 3;
  else if (norm <= 5) step = 5;
  else if (norm <= 8) step = 8;
  else step = 10;
  return Math.ceil(step * mag) * 1000;
}

function formatCompactAxis(milliunits) {
  const neg = milliunits < -0.5;
  const v = Math.abs(milliunits) / 1000;
  if (v < 0.5) return '0';
  const sign = neg ? '−' : '';
  if (v >= 1_000_000) return `${sign}${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 1_000) return `${sign}${(v / 1_000).toFixed(v >= 10_000 ? 0 : 1)}k`;
  return `${sign}${v.toFixed(0)}`;
}

function shortMonthTick(ym) {
  if (!ym || ym.length !== 7) return ym || '';
  const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const [y, m] = ym.split('-');
  const idx = Number.parseInt(m, 10) - 1;
  return `${months[idx] || m} '${y.slice(2)}`;
}
