/**
 * Multi-Portfolio Asset Allocation & Tax-Location Rebalancing View (`allocation_view.js`).
 * Vault-global portfolios aggregating assets across all budgets & accounts with:
 * - Portfolio switcher (+ New / Edit / Delete, per-portfolio base currency)
 * - Portfolio Variables editor ({var} + built-ins {current_year}, {current_month}, {current_day})
 * - Hierarchical Asset Class & Within-Class Asset target % formulas (exact rational backend)
 * - Tax-Location Account Priority editor (per-Class + optional per-Asset override)
 * - Class-level & Asset-level Rebalancing Action Plan + Tax-Location Hints + New Cash deployment
 * - Aggregated Assets across all accounts/budgets with up to 24 crypto decimals, expandable
 *   per-account breakdown, earmark breakdown across portfolios, and unmarked balance tracking
 */

import { api } from './api.js';
import {
  escapeHtml,
  escapeAttr,
  currencyDecimalPlaces,
} from './format.js';
import { openModal, confirmDialog, showToast, getTrackedCurrencies } from './ui.js';
import { getMascotSrc } from './theme.js';

const STORAGE_KEY_ACTIVE_PORTFOLIO = 'huey_active_portfolio_id';
const WINDOW_STEP = 100;

const CLASS_COLORS = [
  '#18181B', // Obsidian
  '#2563EB', // Cobalt
  '#059669', // Emerald
  '#D97706', // Amber
  '#7C3AED', // Violet
  '#DC2626', // Swiss Red
  '#0891B2', // Cyan
  '#DB2777', // Magenta
  '#4F46E5', // Indigo
  '#52525B', // Slate
];

const ALLOC_PALETTE_INDEX = new Map(
  CLASS_COLORS.map((hex, idx) => [hex.toLowerCase(), idx])
);

function safeHexColor(c) {
  const s = String(c || '').trim();
  return /^#[0-9A-Fa-f]{6}$/.test(s) ? s : '#52525B';
}

export function themeChartColor(c) {
  const hex = safeHexColor(c);
  const idx = ALLOC_PALETTE_INDEX.get(hex.toLowerCase());
  if (idx !== undefined) {
    return `var(--alloc-palette-${idx}, ${hex})`;
  }
  return hex;
}

function normalizeAssetKind(k) {
  return String(k || '').toLowerCase() === 'fixed' ? 'fixed' : 'variable';
}

function assetKindLabel(k) {
  return normalizeAssetKind(k) === 'fixed' ? 'FIXED' : 'VARIABLE';
}

function loadSavedPortfolioId() {
  try {
    return (localStorage.getItem(STORAGE_KEY_ACTIVE_PORTFOLIO) || '').trim();
  } catch {
    return '';
  }
}

function savePortfolioId(id) {
  try {
    if (id) localStorage.setItem(STORAGE_KEY_ACTIVE_PORTFOLIO, id);
    else localStorage.removeItem(STORAGE_KEY_ACTIVE_PORTFOLIO);
  } catch {
    // ignore storage errors
  }
}

/**
 * Exact string-based decimal parser & formatter (preserves up to 24 decimals without float64 loss).
 */
function parseDecimalParts(raw) {
  const s = String(raw ?? '').trim().replace(/[−–—]/g, '-');
  if (!s) return { neg: false, intPart: '0', fracPart: '', isZero: true };
  // Expand scientific notation safely if ever encountered (e.g. "1.25e-7" or "1e+21")
  const sci = s.match(/^([+-]?)(\d+)(?:\.(\d*))?[eE]([+-]?\d+)$/);
  let normalized = s;
  if (sci) {
    const sign = sci[1] === '-' ? '-' : '';
    const digits = (sci[2] || '0') + (sci[3] || '');
    const exp = Number.parseInt(sci[4], 10);
    const shift = (sci[2] || '').length + exp;
    if (shift <= 0) {
      normalized = `${sign}0.${'0'.repeat(-shift)}${digits}`;
    } else if (shift >= digits.length) {
      normalized = `${sign}${digits}${'0'.repeat(shift - digits.length)}`;
    } else {
      normalized = `${sign}${digits.slice(0, shift)}.${digits.slice(shift)}`;
    }
  }
  const neg = normalized.startsWith('-');
  const unsigned = neg || normalized.startsWith('+') ? normalized.slice(1) : normalized;
  const parts = unsigned.split('.');
  const cleanInt = (parts[0] || '0').replace(/[^0-9]/g, '').replace(/^0+(?=\d)/, '') || '0';
  const fracPart = (parts[1] || '').replace(/[^0-9]/g, '');
  const isZero = /^0+$/.test(cleanInt) && (fracPart === '' || /^0+$/.test(fracPart));
  return { neg: neg && !isZero, intPart: cleanInt, fracPart, isZero };
}

function addThousandsCommas(intStr) {
  return intStr.replace(/\B(?=(\d{3})+(?!\d))/g, ',');
}

function roundDecimalString(raw, dp) {
  const { neg, intPart, fracPart, isZero } = parseDecimalParts(raw);
  if (isZero) {
    return { neg: false, intPart: '0', fracPart: dp > 0 ? '0'.repeat(dp) : '', isZero: true };
  }
  if (dp <= 0) {
    const roundUp = fracPart.length > 0 && Number(fracPart[0]) >= 5;
    let bi = BigInt(intPart);
    if (roundUp) bi += 1n;
    const outInt = bi.toString();
    return { neg: neg && outInt !== '0', intPart: outInt, fracPart: '', isZero: outInt === '0' };
  }
  if (fracPart.length <= dp) {
    return { neg, intPart, fracPart: fracPart.padEnd(dp, '0'), isZero: false };
  }
  const keep = fracPart.slice(0, dp);
  const nextDigit = Number(fracPart[dp] || '0');
  let combined = BigInt(intPart + keep);
  if (nextDigit >= 5) combined += 1n;
  const str = combined.toString().padStart(dp + 1, '0');
  const outInt = str.slice(0, str.length - dp) || '0';
  const outFrac = str.slice(str.length - dp);
  const zeroAfter = /^0+$/.test(outInt) && /^0+$/.test(outFrac);
  return { neg: neg && !zeroAfter, intPart: outInt, fracPart: outFrac, isZero: zeroAfter };
}

function formatDecimalMoney(raw, currencyCode, dp = 2, opts = {}) {
  const { showPlus = false, showCode = true } = opts;
  const r = roundDecimalString(raw, dp);
  const sign = r.neg ? '−' : (showPlus && !r.isZero ? '+' : '');
  const numStr = r.fracPart ? `${addThousandsCommas(r.intPart)}.${r.fracPart}` : addThousandsCommas(r.intPart);
  if (!showCode) return `${sign}${numStr}`;
  const ccy = String(currencyCode || 'USD').toUpperCase();
  return `${sign}${ccy} ${numStr}`;
}

function formatDecimalPct(raw, opts = {}) {
  const { showPlus = false, dp = 1 } = opts;
  const r = roundDecimalString(raw, dp);
  const sign = r.neg ? '−' : (showPlus && !r.isZero ? '+' : '');
  const numStr = r.fracPart ? `${addThousandsCommas(r.intPart)}.${r.fracPart}` : addThousandsCommas(r.intPart);
  return `${sign}${numStr}%`;
}

function formatCryptoUnits(raw, maxDp = 24) {
  const { neg, intPart, fracPart, isZero } = parseDecimalParts(raw);
  if (isZero) return '0';
  const capped = fracPart.slice(0, maxDp).replace(/0+$/, '');
  const sign = neg ? '−' : '';
  return capped ? `${sign}${addThousandsCommas(intPart)}.${capped}` : `${sign}${addThousandsCommas(intPart)}`;
}

function isCashAssetKind(kind) {
  return String(kind || '').toLowerCase() === 'cash';
}

function formatAssetQuantity(raw, assetKind, assetCode) {
  if (isCashAssetKind(assetKind)) {
    return formatDecimalMoney(raw, assetCode, currencyDecimalPlaces(assetCode), { showCode: false });
  }
  return formatCryptoUnits(raw, 24);
}

function formatUnitPriceDecimal(raw, quoteCurrency) {
  const { isZero, intPart, fracPart } = parseDecimalParts(raw);
  if (isZero) return '—';
  const ccy = String(quoteCurrency || 'USD').toUpperCase();
  const dp = currencyDecimalPlaces(ccy);
  let trimmed = fracPart.slice(0, 24).replace(/0+$/, '');
  if (trimmed.length < dp) trimmed = trimmed.padEnd(dp, '0');
  const numStr = trimmed ? `${addThousandsCommas(intPart)}.${trimmed}` : addThousandsCommas(intPart);
  return `${ccy} ${numStr}`;
}

function decimalSign(raw) {
  const { neg, isZero } = parseDecimalParts(raw);
  if (isZero) return 0;
  return neg ? -1 : 1;
}

function decimalToNum(raw) {
  const n = Number(String(raw ?? '').trim());
  return Number.isFinite(n) ? n : 0;
}

function isValidUnsignedDecimalInput(raw, maxDecimals = 24) {
  const s = String(raw ?? '').trim().replace(/,/g, '');
  if (!s) return false;
  const m = s.match(/^(\d+)(?:\.(\d+))?$/);
  if (!m) return false;
  if (m[2] && m[2].length > maxDecimals) return false;
  return true;
}

function decimalToPlainString(raw) {
  const { neg, intPart, fracPart, isZero } = parseDecimalParts(raw);
  if (isZero) return '0';
  const trimmed = fracPart.replace(/0+$/, '');
  const sign = neg ? '-' : '';
  return trimmed ? `${sign}${intPart}.${trimmed}` : `${sign}${intPart}`;
}

function toScaledBigInt(raw, scale) {
  const { neg, intPart, fracPart, isZero } = parseDecimalParts(raw);
  if (isZero) return 0n;
  const padded = fracPart.padEnd(scale, '0').slice(0, scale);
  const mag = BigInt(intPart + padded);
  return neg ? -mag : mag;
}

function addDecimalsExact(a, b) {
  const pa = parseDecimalParts(a);
  const pb = parseDecimalParts(b);
  const scale = Math.max(pa.fracPart.length, pb.fracPart.length);
  const sum = toScaledBigInt(a, scale) + toScaledBigInt(b, scale);
  if (sum === 0n) return '0';
  const neg = sum < 0n;
  const absStr = (neg ? -sum : sum).toString().padStart(scale + 1, '0');
  const intPart = scale > 0 ? absStr.slice(0, absStr.length - scale) : absStr;
  const fracPart = scale > 0 ? absStr.slice(absStr.length - scale).replace(/0+$/, '') : '';
  const sign = neg ? '-' : '';
  return fracPart ? `${sign}${intPart}.${fracPart}` : `${sign}${intPart}`;
}

function cmpDecimalsExact(a, b) {
  const pa = parseDecimalParts(a);
  const pb = parseDecimalParts(b);
  const scale = Math.max(pa.fracPart.length, pb.fracPart.length);
  const ba = toScaledBigInt(a, scale);
  const bb = toScaledBigInt(b, scale);
  return ba < bb ? -1 : (ba > bb ? 1 : 0);
}

function subDecimalsExact(a, b) {
  const pb = parseDecimalParts(b);
  const negB = pb.isZero ? '0' : (pb.neg ? decimalToPlainString(b).slice(1) : `-${decimalToPlainString(b)}`);
  return addDecimalsExact(a, negB);
}

function maxDecimalsExact(a, b) {
  return cmpDecimalsExact(a, b) >= 0 ? decimalToPlainString(a) : decimalToPlainString(b);
}

function minDecimalsExact(a, b) {
  return cmpDecimalsExact(a, b) <= 0 ? decimalToPlainString(a) : decimalToPlainString(b);
}

function mulDecimalsExact(a, b) {
  const pa = parseDecimalParts(a);
  const pb = parseDecimalParts(b);
  if (pa.isZero || pb.isZero) return '0';
  const scale = pa.fracPart.length + pb.fracPart.length;
  const ba = BigInt(pa.intPart + pa.fracPart);
  const bb = BigInt(pb.intPart + pb.fracPart);
  const prod = ba * bb;
  const neg = pa.neg !== pb.neg;
  const str = prod.toString().padStart(scale + 1, '0');
  const intPart = scale > 0 ? str.slice(0, str.length - scale) : str;
  const fracPart = scale > 0 ? str.slice(str.length - scale).replace(/0+$/, '') : '';
  const sign = neg ? '-' : '';
  return fracPart ? `${sign}${intPart}.${fracPart}` : `${sign}${intPart}`;
}

function divCeilDecimalsExact(num, denom, dp = 24) {
  if (decimalSign(denom) <= 0 || decimalSign(num) <= 0) return '0';
  const pn = parseDecimalParts(num);
  const pd = parseDecimalParts(denom);
  const scale = Math.max(pn.fracPart.length, pd.fracPart.length);
  const bn = toScaledBigInt(num, scale);
  const bd = toScaledBigInt(denom, scale);
  if (bd <= 0n || bn <= 0n) return '0';
  const factor = 10n ** BigInt(dp);
  const scaled = (bn * factor + bd - 1n) / bd;
  if (scaled === 0n) return '0';
  const str = scaled.toString().padStart(dp + 1, '0');
  const intPart = dp > 0 ? str.slice(0, str.length - dp) : str;
  const fracPart = dp > 0 ? str.slice(str.length - dp).replace(/0+$/, '') : '';
  return fracPart ? `${intPart}.${fracPart}` : intPart;
}

function pctOfDecimalsExact(num, denom, dp = 2) {
  if (decimalSign(denom) <= 0 || decimalSign(num) <= 0) return '0';
  const pn = parseDecimalParts(num);
  const pd = parseDecimalParts(denom);
  const scale = Math.max(pn.fracPart.length, pd.fracPart.length);
  const bn = toScaledBigInt(num, scale);
  const bd = toScaledBigInt(denom, scale);
  if (bd <= 0n || bn <= 0n) return '0';
  const factor = 100n * (10n ** BigInt(dp));
  const scaledPct = (bn * factor) / bd;
  const maxScaled = 100n * (10n ** BigInt(dp));
  const clamped = scaledPct > maxScaled ? maxScaled : scaledPct;
  if (clamped === 0n) return '0';
  const str = clamped.toString().padStart(dp + 1, '0');
  const intPart = dp > 0 ? str.slice(0, str.length - dp) : str;
  const fracPart = dp > 0 ? str.slice(str.length - dp).replace(/0+$/, '') : '';
  return fracPart ? `${intPart}.${fracPart}` : intPart;
}

function formatEarmarkRuleLabel(mode, amountDecimal, currencyCode) {
  if (mode === 'percent') {
    const trimmed = formatCryptoUnits(amountDecimal, 4);
    return `${trimmed}%`;
  }
  if (mode === 'fixed_units') {
    return `${formatCryptoUnits(amountDecimal, 24)} units`;
  }
  if (mode === 'fixed_value') {
    const ccy = String(currencyCode || 'USD').toUpperCase();
    return formatDecimalMoney(amountDecimal, ccy, currencyDecimalPlaces(ccy));
  }
  return String(amountDecimal || '');
}

export function createAllocationViewController() {
  let portfolios = [];
  let activePortfolioId = loadSavedPortfolioId();
  let evalData = null;
  let aggregatedAssets = [];
  let globalAccounts = [];
  const newCashByPortfolioId = new Map();
  let assetSearchQuery = '';
  let assetWindowLimit = WINDOW_STEP;
  let expandedAssets = new Set(); // Set<assetCode>
  let refreshingPrices = false;
  let newCashDebounce = null;
  let searchDebounce = null;
  let localSeq = 0;
  let lastRenderCtx = null;

  function getNewCashStr() {
    return newCashByPortfolioId.get(activePortfolioId) || '';
  }

  function setNewCashStr(val) {
    if (!activePortfolioId) return;
    newCashByPortfolioId.set(activePortfolioId, val);
  }

  async function render(container, ctx) {
    lastRenderCtx = ctx;
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    const { budget } = ctx;
    if (!budget) return;

    const alreadyMounted = Boolean(container.querySelector('[data-testid="allocation-view"]'));
    if (!alreadyMounted) {
      container.innerHTML = `<div class="view-loading">Loading portfolio allocation…</div>`;
    }

    try {
      const [portList, accList] = await Promise.all([
        api.listPortfolios(),
        api.listAllAccountsGlobal().catch(() => []),
      ]);
      if (stale()) return;

      portfolios = Array.isArray(portList) ? portList : [];
      globalAccounts = Array.isArray(accList) ? accList : [];

      if (portfolios.length === 0) {
        activePortfolioId = '';
        savePortfolioId('');
        evalData = null;
        const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
        aggregatedAssets = await api.getAggregatedAssets(baseCcy).catch(() => []);
        if (stale()) return;
        draw(container, ctx);
        return;
      }

      if (!activePortfolioId || !portfolios.some((p) => p.id === activePortfolioId)) {
        activePortfolioId = portfolios[0].id;
        savePortfolioId(activePortfolioId);
      }

      const activePortfolio = portfolios.find((p) => p.id === activePortfolioId) || portfolios[0];
      const cashTrimmed = getNewCashStr().trim().replace(/,/g, '');
      const cashParam = isValidUnsignedDecimalInput(cashTrimmed, 8) ? cashTrimmed : '0';

      const [ev, agg] = await Promise.all([
        api.evaluatePortfolio(activePortfolio.id, cashParam),
        api.getAggregatedAssets(activePortfolio.baseCurrency || budget.currencyCode || 'USD'),
      ]);
      if (stale()) return;

      evalData = ev;
      aggregatedAssets = Array.isArray(agg) ? agg : [];
      draw(container, ctx);
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error" data-testid="alloc-load-error">${escapeHtml(err.message || 'Failed to load asset allocation')}</div>`;
    }
  }

  async function refreshEvaluationOnly(container, ctx) {
    if (ctx.isStale?.() || !container.isConnected) return;
    if (!activePortfolioId) return;
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());
    const cashTrimmed = getNewCashStr().trim().replace(/,/g, '');
    const cashParam = isValidUnsignedDecimalInput(cashTrimmed, 8) ? cashTrimmed : '0';
    try {
      const ev = await api.evaluatePortfolio(activePortfolioId, cashParam);
      if (stale()) return;
      const activeEl = document.activeElement;
      const restoreCashFocus = activeEl && activeEl.id === 'alloc-new-cash-input';
      const selStart = restoreCashFocus ? activeEl.selectionStart : null;
      const selEnd = restoreCashFocus ? activeEl.selectionEnd : null;
      evalData = ev;
      draw(container, ctx);
      if (restoreCashFocus) {
        const nextInp = container.querySelector('#alloc-new-cash-input');
        if (nextInp) {
          nextInp.focus();
          if (typeof selStart === 'number' && typeof selEnd === 'number') {
            nextInp.setSelectionRange(selStart, selEnd);
          }
        }
      }
    } catch (err) {
      if (!stale()) showToast(err.message || 'Failed to evaluate portfolio', 'error');
    }
  }

  function draw(container, ctx) {
    const viewRoot = document.getElementById('view-root');
    const prevScrollTop = viewRoot ? viewRoot.scrollTop : 0;

    // Update header base currency tag if present in assets_view.js
    const activePortfolio = portfolios.find((p) => p.id === activePortfolioId) || null;
    const baseCcy = (evalData?.baseCurrency || activePortfolio?.baseCurrency || ctx.budget?.currencyCode || 'USD').toUpperCase();
    const baseDP = typeof evalData?.baseDecimalPlaces === 'number'
      ? evalData.baseDecimalPlaces
      : currencyDecimalPlaces(baseCcy);

    const baseTag = document.getElementById('assets-alloc-base-tag');
    if (baseTag) baseTag.textContent = `BASE · ${baseCcy}`;

    // Portfolio Switcher Bar
    const switcherBarHtml = renderPortfolioSwitcherBar(activePortfolio);

    if (!activePortfolio || !evalData) {
      container.innerHTML = `
        <div class="alloc-page" data-testid="allocation-view">
          ${switcherBarHtml}
          <section class="panel-card" data-testid="alloc-empty-portfolio">
            <div class="panel-body">
              <div class="empty-inline-box">
                <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
                <div>
                  <div class="empty-inline-title">No Portfolios Yet</div>
                  <div class="empty-inline-desc">Create a portfolio to define target asset classes, variables, and earmark holdings across all accounts.</div>
                  <div style="margin-top: 10px;">
                    <button type="button" class="btn btn-primary btn-sm" id="alloc-empty-create-btn" data-testid="alloc-new-portfolio-btn">+ New Portfolio</button>
                  </div>
                </div>
              </div>
            </div>
          </section>
          ${renderAggregatedAssetsSection(baseCcy, baseDP, null)}
        </div>
      `;
      if (viewRoot) viewRoot.scrollTop = prevScrollTop;
      bindEvents(container, ctx);
      return;
    }

    const classes = Array.isArray(evalData.classes) ? evalData.classes : [];
    const totalAssetsCount = classes.reduce((acc, c) => acc + (Array.isArray(c.assets) ? c.assets.length : 0), 0);

    // Warnings
    const overWarnings = [
      ...(Array.isArray(evalData.overEarmarkWarnings) ? evalData.overEarmarkWarnings : []),
      ...aggregatedAssets
        .filter((a) => a.overEarmarked && a.overEarmarkWarning)
        .map((a) => a.overEarmarkWarning),
      ...aggregatedAssets.flatMap((a) =>
        (Array.isArray(a.accounts) ? a.accounts : [])
          .filter((acc) => acc.overEarmarked && acc.overEarmarkWarning)
          .map((acc) => acc.overEarmarkWarning)
      ),
    ].filter((v, idx, arr) => v && arr.indexOf(v) === idx);

    const overBannerHtml = overWarnings.length > 0
      ? `
        <div class="alloc-warnings-banner" data-testid="alloc-over-earmark-banner" role="alert">
          <span class="swiss-pill swiss-pill-red">OVER-EARMARKED</span>
          <div class="alloc-warnings-list">
            ${overWarnings.map((w) => `<div>${escapeHtml(w)}</div>`).join('')}
          </div>
        </div>
      `
      : '';

    const targetSumWarning = String(evalData.targetSumWarning || '').trim();
    const targetSumNum = decimalToNum(evalData.targetPctSumDecimal);
    const hasFormulaErrors = classes.some((c) => c.formulaError || (c.assets || []).some((a) => a.formulaError));
    const targetSumOk = Math.abs(targetSumNum - 100) < 0.0001 && !targetSumWarning && !hasFormulaErrors;

    const targetWarningBannerHtml = targetSumWarning
      ? `
        <div class="alloc-warnings-banner alloc-warnings-amber" data-testid="alloc-target-warning-banner" role="alert">
          <span class="swiss-pill swiss-pill-amber">TARGET SUM</span>
          <div class="alloc-warnings-list"><div>${escapeHtml(targetSumWarning)}</div></div>
        </div>
      `
      : '';

    // Fixed vs Variable split (exact BigInt string sums for values)
    let fixedValDecimal = '0';
    let varValDecimal = '0';
    let fixedTargetPct = 0;
    let varTargetPct = 0;
    for (const cls of classes) {
      const tp = decimalToNum(cls.targetPctDecimal);
      if (normalizeAssetKind(cls.assetKind) === 'fixed') {
        fixedValDecimal = addDecimalsExact(fixedValDecimal, cls.actualValueBaseDecimal || '0');
        fixedTargetPct += tp;
      } else {
        varValDecimal = addDecimalsExact(varValDecimal, cls.actualValueBaseDecimal || '0');
        varTargetPct += tp;
      }
    }
    const totalNum = decimalToNum(evalData.totalValueBaseDecimal);
    const fixedNum = decimalToNum(fixedValDecimal);
    const fixedPct = totalNum > 0 ? (fixedNum / totalNum) * 100 : 0;
    const varPct = totalNum > 0 ? Math.max(0, 100 - fixedPct) : 0;

    // Largest drift class
    let maxDriftClass = null;
    for (const cls of classes) {
      if (!maxDriftClass || Math.abs(decimalToNum(cls.driftPctDecimal)) > Math.abs(decimalToNum(maxDriftClass.driftPctDecimal))) {
        maxDriftClass = cls;
      }
    }
    const maxDriftVal = maxDriftClass ? decimalToNum(maxDriftClass.driftPctDecimal) : 0;

    container.innerHTML = `
      <div class="alloc-page" data-testid="allocation-view">
        ${switcherBarHtml}
        ${overBannerHtml}
        ${targetWarningBannerHtml}

        <!-- 4-Cell KPI Strip -->
        <section class="kpi-strip kpi-strip-4" data-testid="alloc-kpi-strip">
          <div class="kpi-cell kpi-cell-hero">
            <div class="kpi-label">TOTAL PORTFOLIO (${escapeHtml(baseCcy)})</div>
            <div class="kpi-value tabular-num" data-testid="alloc-total-portfolio">
              ${escapeHtml(formatDecimalMoney(evalData.totalValueBaseDecimal, baseCcy, baseDP))}
            </div>
            <div class="kpi-sub">
              <span data-testid="alloc-class-count">${classes.length}</span> class${classes.length === 1 ? '' : 'es'} · ${totalAssetsCount} earmarked asset${totalAssetsCount === 1 ? '' : 's'}
            </div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">FIXED VS VARIABLE</div>
            <div class="kpi-value tabular-num" data-testid="alloc-fixed-variable-split">
              ${escapeHtml(fixedPct.toFixed(1))}% <span class="kpi-split-sep">/</span> ${escapeHtml(varPct.toFixed(1))}%
            </div>
            <div class="kpi-sub tabular-num">
              Fixed ${escapeHtml(formatDecimalMoney(fixedValDecimal, baseCcy, baseDP))} · Var ${escapeHtml(formatDecimalMoney(varValDecimal, baseCcy, baseDP))}
            </div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">TARGET ALLOCATION SUM</div>
            <div class="kpi-value tabular-num ${targetSumOk ? 'kpi-value-emerald' : 'kpi-value-red'}" data-testid="alloc-target-sum">
              ${escapeHtml(formatDecimalPct(evalData.targetPctSumDecimal, { dp: 1 }))}
            </div>
            <div class="kpi-sub" id="alloc-target-sum-sub">
              ${hasFormulaErrors ? 'Fix formula syntax errors' : (targetSumOk ? 'Exact 100.0% target' : 'Targets must sum to 100.0%')}
            </div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">LARGEST DRIFT</div>
            <div class="kpi-value tabular-num ${Math.abs(maxDriftVal) >= 5 ? 'kpi-value-red' : 'kpi-value-ink'}" data-testid="alloc-largest-drift">
              ${maxDriftClass ? escapeHtml(formatDecimalPct(maxDriftClass.driftPctDecimal, { showPlus: true, dp: 1 })) : '0.0%'}
            </div>
            <div class="kpi-sub">${maxDriftClass ? escapeHtml(maxDriftClass.name) : '—'}</div>
          </div>
        </section>

        <!-- Portfolio Composition SVG Visual -->
        <section class="panel-card" data-testid="alloc-svg-card">
          <div class="panel-header">
            <h2 class="panel-title">Portfolio Composition · Current vs Target</h2>
            <div class="panel-header-actions">
              <span class="mono-meta">${escapeHtml(baseCcy)}</span>
            </div>
          </div>
          <div class="panel-body">
            ${buildAllocationVisualHtml(classes, totalNum, baseCcy, baseDP, {
              fixedValDecimal,
              varValDecimal,
              fixedPct,
              varPct,
              fixedTargetPct,
              varTargetPct,
            })}
          </div>
        </section>

        <!-- Hierarchical Asset Classes, Variables, Formulas & Tax-Location Rebalancing -->
        <section class="panel-card" data-testid="alloc-planner-card">
          <div class="panel-header">
            <h2 class="panel-title">Targets, Variables &amp; Rebalancing</h2>
            <div class="panel-header-actions">
              <button type="button" class="btn btn-secondary btn-sm" id="alloc-add-class-btn" data-testid="alloc-add-class-btn">+ Add Asset Class</button>
            </div>
          </div>
          <div class="panel-body alloc-planner-body">
            ${renderVariablesAndCashBar(baseCcy, baseDP)}
            ${renderHierarchicalTargetsTable(classes, baseCcy, baseDP)}
            ${renderRebalancePlanSection(baseCcy, baseDP)}
          </div>
        </section>

        <!-- Aggregated Vault Assets Across All Accounts & Budgets -->
        ${renderAggregatedAssetsSection(baseCcy, baseDP, activePortfolio)}
      </div>
    `;

    if (viewRoot) viewRoot.scrollTop = prevScrollTop;
    bindEvents(container, ctx);
  }

  function renderPortfolioSwitcherBar(activePortfolio) {
    const opts = portfolios.map((p) =>
      `<option value="${escapeAttr(p.id)}" ${p.id === activePortfolioId ? 'selected' : ''}>${escapeHtml(p.name)} (${escapeHtml((p.baseCurrency || 'USD').toUpperCase())})</option>`
    ).join('');

    return `
      <div class="alloc-portfolio-bar" data-testid="alloc-portfolio-bar">
        <div class="alloc-portfolio-switcher">
          <label class="field-label" for="alloc-portfolio-select">PORTFOLIO</label>
          <select id="alloc-portfolio-select" class="select select-sm alloc-portfolio-select" data-testid="alloc-portfolio-select" ${portfolios.length === 0 ? 'disabled' : ''}>
            ${portfolios.length > 0 ? opts : '<option value="">No portfolios</option>'}
          </select>
        </div>
        <div class="alloc-portfolio-actions">
          ${activePortfolio ? `
            <button type="button" class="btn btn-primary btn-sm" id="alloc-new-portfolio-btn" data-testid="alloc-new-portfolio-btn">+ New Portfolio</button>
            <button type="button" class="btn btn-secondary btn-sm" id="alloc-edit-portfolio-btn" data-testid="alloc-edit-portfolio-btn">Edit</button>
            <button type="button" class="btn btn-ghost btn-sm text-red" id="alloc-delete-portfolio-btn" data-testid="alloc-delete-portfolio-btn">Delete</button>
          ` : ''}
        </div>
        <div class="alloc-ctrl-spacer"></div>
        <div class="alloc-portfolio-right">
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            id="alloc-refresh-prices-btn"
            data-testid="alloc-refresh-prices-btn"
            ${refreshingPrices ? 'disabled' : ''}
          >${refreshingPrices ? 'Refreshing…' : '↻ Refresh Prices'}</button>
        </div>
      </div>
    `;
  }

  function renderVariablesAndCashBar(baseCcy, baseDP) {
    const vars = Array.isArray(evalData?.variables) ? evalData.variables : [];
    const builtIns = evalData?.builtInVariables || {};
    const builtInKeys = ['current_year', 'current_month', 'current_day'];

    const builtInChipsHtml = builtInKeys.map((k) => {
      const val = builtIns[k] ?? '';
      return `
        <span class="alloc-var-chip alloc-var-chip-builtin" data-testid="alloc-builtin-var-${escapeAttr(k)}" title="Built-in dynamic variable">
          <code>{${escapeHtml(k)}}</code>
          <span class="alloc-var-eq">=</span>
          <span class="tabular-num">${escapeHtml(val)}</span>
        </span>
      `;
    }).join('');

    const userVarChipsHtml = vars.map((v) => `
      <span class="alloc-var-chip" data-testid="alloc-var-chip-${escapeAttr(v.name)}">
        <code>{${escapeHtml(v.name)}}</code>
        <span class="alloc-var-eq">=</span>
        <strong class="tabular-num">${escapeHtml(decimalToPlainString(v.valueDecimal))}</strong>
        <button type="button" class="alloc-var-btn" data-edit-var="${escapeAttr(v.id)}" data-testid="alloc-edit-var-${escapeAttr(v.name)}" title="Edit variable">Edit</button>
        <button type="button" class="alloc-var-btn alloc-var-btn-del" data-delete-var="${escapeAttr(v.id)}" data-var-name="${escapeAttr(v.name)}" data-testid="alloc-delete-var-${escapeAttr(v.name)}" aria-label="Delete ${escapeAttr(v.name)}">×</button>
      </span>
    `).join('');

    const curNewCashStr = getNewCashStr();
    const trimmedCash = curNewCashStr.trim();
    const cashInvalid = trimmedCash !== '' && !isValidUnsignedDecimalInput(trimmedCash, 8);

    return `
      <div class="alloc-controls-bar alloc-vars-cash-bar" data-testid="alloc-variables-panel">
        <div class="alloc-vars-section">
          <div class="alloc-vars-header">
            <span class="micro-label">PORTFOLIO VARIABLES</span>
            <button type="button" class="btn btn-secondary btn-xs" id="alloc-add-var-btn" data-testid="alloc-add-var-btn">+ Add Variable</button>
            <span class="micro-hint alloc-formula-hint">Syntax: <code>{var}</code>, <code>+ − * / ^</code>, <code>min/max/clamp/abs/round/floor/ceil</code> · Blank = auto-split</span>
          </div>
          <div class="alloc-var-chips" data-testid="alloc-var-chips">
            ${userVarChipsHtml}
            ${builtInChipsHtml}
          </div>
        </div>
        <div class="alloc-cash-box">
          <label class="field-label" for="alloc-new-cash-input">NEW CASH (${escapeHtml(baseCcy)})</label>
          <input
            id="alloc-new-cash-input"
            type="text"
            inputmode="decimal"
            class="input input-sm mono-num alloc-cash-input ${cashInvalid ? 'input-invalid' : ''}"
            placeholder="${baseDP === 0 ? '0' : '0.00'}"
            value="${escapeAttr(curNewCashStr)}"
            data-testid="alloc-new-cash-input"
          />
        </div>
      </div>
    `;
  }

  function renderHierarchicalTargetsTable(classes, baseCcy, baseDP) {
    if (classes.length === 0) {
      return `
        <div class="chart-empty" data-testid="alloc-no-classes">
          No asset classes configured for this portfolio yet. Click <strong>+ Add Asset Class</strong> to get started.
        </div>
      `;
    }

    const rowsHtml = classes.map((cls) => {
      const color = themeChartColor(cls.color);
      const kind = normalizeAssetKind(cls.assetKind);
      const assets = Array.isArray(cls.assets) ? cls.assets : [];
      const priorities = Array.isArray(cls.accountPriorities) ? cls.accountPriorities : [];
      const classLevelPriorities = priorities.filter((p) => !p.assetCode);
      const driftNum = decimalToNum(cls.driftPctDecimal);
      const deltaSign = decimalSign(cls.deltaValueBaseDecimal);

      const deltaTag = deltaSign > 0
        ? `<span class="alloc-delta alloc-delta-buy tabular-num">BUY ${escapeHtml(formatDecimalMoney(cls.deltaValueBaseDecimal, baseCcy, baseDP, { showPlus: true }))}</span>`
        : (deltaSign < 0
            ? `<span class="alloc-delta alloc-delta-sell tabular-num">SELL ${escapeHtml(formatDecimalMoney(cls.deltaValueBaseDecimal, baseCcy, baseDP))}</span>`
            : `<span class="alloc-delta alloc-delta-even">ON TARGET</span>`);

      const prioritySummary = classLevelPriorities.length > 0
        ? `<div class="alloc-priority-strip" data-testid="alloc-class-priority-${escapeAttr(cls.id)}">
            <span class="micro-label">TAX PRIORITY:</span>
            ${classLevelPriorities.map((p, i) => `<span class="alloc-prio-pill">${i + 1}. ${escapeHtml(p.accountName)}</span>`).join('<span class="alloc-prio-arrow">→</span>')}
          </div>`
        : '';

      const classRow = `
        <tr class="alloc-class-row" data-class-id="${escapeAttr(cls.id)}" data-testid="alloc-class-row-${escapeAttr(cls.id)}">
          <td class="alloc-col-name">
            <div class="alloc-class-name-cell">
              <div class="alloc-class-line-top">
                <span class="ccy-dot" style="background: ${color};" aria-hidden="true"></span>
                <span class="alloc-class-title" title="${escapeAttr(cls.name)}">${escapeHtml(cls.name)}</span>
              </div>
              <div class="alloc-class-line-meta">
                <span class="kind-badge kind-badge-${kind}" data-testid="alloc-class-kind-${escapeAttr(cls.id)}">${assetKindLabel(kind)}</span>
                <span class="mono-meta">(${assets.length})</span>
                <div class="alloc-class-actions">
                  <button type="button" class="micro-icon-btn" data-edit-priority-class="${escapeAttr(cls.id)}" data-testid="alloc-priority-class-${escapeAttr(cls.id)}">Priority</button>
                  <button type="button" class="micro-icon-btn" data-edit-class="${escapeAttr(cls.id)}" data-testid="alloc-edit-class-${escapeAttr(cls.id)}">Edit</button>
                  <button type="button" class="micro-icon-btn micro-icon-danger" data-delete-class="${escapeAttr(cls.id)}" data-class-name="${escapeAttr(cls.name)}" data-testid="alloc-delete-class-${escapeAttr(cls.id)}">Del</button>
                </div>
              </div>
              ${prioritySummary}
              ${cls.withinClassTargetWarning ? `<div class="alloc-formula-err" data-testid="alloc-class-subwarn-${escapeAttr(cls.id)}">${escapeHtml(cls.withinClassTargetWarning)}</div>` : ''}
            </div>
          </td>
          <td class="col-num tabular-num">${escapeHtml(formatDecimalMoney(cls.actualValueBaseDecimal, baseCcy, baseDP))}</td>
          <td class="col-num tabular-num">${escapeHtml(formatDecimalPct(cls.actualPctDecimal, { dp: 1 }))}</td>
          <td class="alloc-col-formula">
            <div class="alloc-formula-wrap">
              <input
                type="text"
                class="input input-sm mono-text alloc-formula-input ${cls.formulaError ? 'input-invalid' : ''}"
                placeholder="Auto-split"
                value="${escapeAttr(cls.targetFormula || '')}"
                data-class-formula-input="${escapeAttr(cls.id)}"
                data-orig-value="${escapeAttr(cls.targetFormula || '')}"
                data-testid="alloc-class-formula-${escapeAttr(cls.id)}"
                aria-label="Target formula for ${escapeAttr(cls.name)}"
              />
              ${cls.formulaError ? `<div class="alloc-formula-err" data-testid="alloc-class-formula-err-${escapeAttr(cls.id)}">${escapeHtml(cls.formulaError)}</div>` : ''}
            </div>
          </td>
          <td class="col-num alloc-col-target">
            <div class="alloc-target-eval tabular-num" data-testid="alloc-class-target-${escapeAttr(cls.id)}">
              ${cls.isAutoSplit ? '<span class="alloc-auto-pill">Auto</span> ' : ''}${cls.formulaError ? '<span class="text-red">ERR</span>' : escapeHtml(formatDecimalPct(cls.targetPctDecimal, { dp: 1 }))}
            </div>
          </td>
          <td class="col-num tabular-num ${Math.abs(driftNum) >= 5 ? 'text-red' : (Math.abs(driftNum) < 0.05 ? 'text-muted' : 'text-ink')}">
            ${escapeHtml(formatDecimalPct(cls.driftPctDecimal, { showPlus: true, dp: 1 }))}
          </td>
          <td class="col-num">${deltaTag}</td>
        </tr>
      `;

      const assetRows = assets.map((a) => {
        const aDriftNum = decimalToNum(a.driftPctDecimal);
        const aDeltaSign = decimalSign(a.deltaValueBaseDecimal);
        const aDeltaTag = aDeltaSign > 0
          ? `<span class="alloc-delta alloc-delta-buy tabular-num">BUY ${escapeHtml(formatDecimalMoney(a.deltaValueBaseDecimal, baseCcy, baseDP, { showPlus: true }))}</span>`
          : (aDeltaSign < 0
              ? `<span class="alloc-delta alloc-delta-sell tabular-num">SELL ${escapeHtml(formatDecimalMoney(a.deltaValueBaseDecimal, baseCcy, baseDP))}</span>`
              : `<span class="alloc-delta alloc-delta-even">ON TARGET</span>`);

        const assetOverrides = (Array.isArray(a.accountPriorities) && a.accountPriorities.length > 0
          ? a.accountPriorities
          : priorities
        ).filter((p) => p.assetCode && p.assetCode.toUpperCase() === (a.assetCode || '').toUpperCase());
        const ruleLabel = formatEarmarkRuleLabel(a.mode, a.amountDecimal, a.currencyCode);
        const scopedAccountName = a.accountId
          ? (a.accountName || globalAccounts.find((g) => g.id === a.accountId)?.name || a.accountId)
          : '';

        const showSubName = Boolean(a.assetName) && String(a.assetName).trim().toUpperCase() !== String(a.assetCode || '').trim().toUpperCase();
        const aggMatch = aggregatedAssets.find((x) => (x.assetCode || '').toUpperCase() === (a.assetCode || '').toUpperCase());
        const childIsCash = isCashAssetKind(a.assetKind || aggMatch?.assetKind);
        const childQtyStr = formatAssetQuantity(a.actualUnitsDecimal, childIsCash ? 'cash' : 'security', a.assetCode);
        const childQtyFull = childIsCash ? `${a.assetCode} ${childQtyStr}` : `${childQtyStr} units`;

        return `
          <tr class="alloc-asset-child-row" data-earmark-id="${escapeAttr(a.earmarkId)}" data-testid="alloc-asset-row-${escapeAttr(a.earmarkId)}">
            <td class="alloc-col-name alloc-asset-child-name">
              <div class="alloc-asset-child-inner">
                <div class="alloc-asset-child-top">
                  <span class="alloc-tree-branch" aria-hidden="true">└</span>
                  <span class="holding-ticker">${escapeHtml(a.assetCode)}</span>
                  ${scopedAccountName ? `<span class="alloc-scope-sep" aria-hidden="true">·</span><span class="swiss-tag alloc-account-scope-tag" data-testid="alloc-asset-account-badge-${escapeAttr(a.earmarkId)}" title="Account-scoped earmark">${escapeHtml(scopedAccountName)}</span>` : ''}
                  ${showSubName ? `<span class="alloc-asset-subname" title="${escapeAttr(a.assetName)}">${escapeHtml(a.assetName)}</span>` : ''}
                  <span class="swiss-tag">${escapeHtml(ruleLabel)}</span>
                  ${a.wasScaled ? `<span class="swiss-pill swiss-pill-red" title="${escapeAttr(a.overEarmarkWarning || 'Proportionally scaled')}">SCALED</span>` : ''}
                  ${assetOverrides.length > 0 ? `<span class="swiss-tag" title="Asset-level tax-location override">PRIO (${assetOverrides.length})</span>` : ''}
                </div>
                <div class="alloc-asset-child-meta">
                  <span class="mono-meta tabular-num"><span class="alloc-units-ellipsis" title="${escapeAttr(childQtyFull)}">${escapeHtml(childQtyFull)}</span></span>
                  <div class="alloc-class-actions">
                    <button type="button" class="micro-icon-btn" data-edit-priority-asset="${escapeAttr(cls.id)}|${escapeAttr(a.assetCode)}" data-testid="alloc-priority-asset-${escapeAttr(a.earmarkId)}">Priority</button>
                    <button type="button" class="micro-icon-btn" data-edit-earmark="${escapeAttr(a.earmarkId)}" data-testid="alloc-edit-earmark-${escapeAttr(a.earmarkId)}">Edit</button>
                    <button type="button" class="micro-icon-btn micro-icon-danger" data-delete-earmark="${escapeAttr(a.earmarkId)}" data-earmark-code="${escapeAttr(a.assetCode)}" data-testid="alloc-delete-earmark-${escapeAttr(a.earmarkId)}">Del</button>
                  </div>
                </div>
              </div>
            </td>
            <td class="col-num tabular-num text-muted">${escapeHtml(formatDecimalMoney(a.actualValueBaseDecimal, baseCcy, baseDP))}</td>
            <td class="col-num tabular-num text-muted">${escapeHtml(formatDecimalPct(a.actualPctDecimal, { dp: 1 }))}</td>
            <td class="alloc-col-formula">
              <div class="alloc-formula-wrap">
                <input
                  type="text"
                  class="input input-xs mono-text alloc-formula-input ${a.formulaError ? 'input-invalid' : ''}"
                  placeholder="Auto-split"
                  value="${escapeAttr(a.withinClassFormula || '')}"
                  data-earmark-formula-input="${escapeAttr(a.earmarkId)}"
                  data-orig-value="${escapeAttr(a.withinClassFormula || '')}"
                  data-testid="alloc-asset-formula-${escapeAttr(a.earmarkId)}"
                  aria-label="Within-class target formula for ${escapeAttr(a.assetCode)}"
                />
                ${a.formulaError ? `<div class="alloc-formula-err" data-testid="alloc-asset-formula-err-${escapeAttr(a.earmarkId)}">${escapeHtml(a.formulaError)}</div>` : ''}
              </div>
            </td>
            <td class="col-num alloc-col-target">
              <div class="alloc-target-eval tabular-num" data-testid="alloc-asset-target-${escapeAttr(a.earmarkId)}">
                ${a.isAutoSplit ? '<span class="alloc-auto-pill">Auto</span> ' : ''}${a.formulaError ? '<span class="text-red">ERR</span>' : escapeHtml(formatDecimalPct(a.withinClassTargetPctDecimal, { dp: 1 }))}
              </div>
              <div class="mono-meta tabular-num alloc-eff-pct" data-testid="alloc-asset-eff-target-${escapeAttr(a.earmarkId)}">
                eff. ${escapeHtml(formatDecimalPct(a.effectivePortfolioTargetPctDecimal, { dp: 1 }))}
              </div>
            </td>
            <td class="col-num tabular-num ${Math.abs(aDriftNum) >= 5 ? 'text-red' : 'text-muted'}">
              ${escapeHtml(formatDecimalPct(a.driftPctDecimal, { showPlus: true, dp: 1 }))}
            </td>
            <td class="col-num">${aDeltaTag}</td>
          </tr>
        `;
      }).join('');

      return classRow + assetRows;
    }).join('');

    return `
      <div class="alloc-table-wrap">
        <table class="swiss-table alloc-targets-table" data-testid="alloc-targets-table">
          <thead>
            <tr>
              <th class="alloc-col-name">ASSET CLASS / ASSET</th>
              <th class="col-num">CURRENT (${escapeHtml(baseCcy)})</th>
              <th class="col-num">CURRENT %</th>
              <th class="alloc-col-formula">FORMULA</th>
              <th class="col-num alloc-col-target">TARGET %</th>
              <th class="col-num">DRIFT</th>
              <th class="col-num">DELTA</th>
            </tr>
          </thead>
          <tbody>
            ${rowsHtml}
          </tbody>
        </table>
      </div>
    `;
  }

  function renderRebalancePlanSection(baseCcy, baseDP) {
    const classRecs = Array.isArray(evalData?.classRecommendations) ? evalData.classRecommendations : [];
    const assetRecs = Array.isArray(evalData?.assetRecommendations) ? evalData.assetRecommendations : [];
    const taxHints = Array.isArray(evalData?.taxLocationHints) ? evalData.taxLocationHints : [];
    const totalNum = decimalToNum(evalData?.totalValueBaseDecimal);
    const cashNum = decimalToNum(evalData?.newCashBaseDecimal);

    function renderRecRow(rec, idx, prefix, { isClassLevel = false } = {}) {
      const act = String(rec.action || '').toUpperCase();
      const pillClass = act === 'BUY'
        ? 'swiss-pill-emerald'
        : (act === 'SELL' ? 'swiss-pill-red' : 'swiss-pill-amber');
      const rowMod = act === 'BUY' ? 'rebal-action-cash' : '';
      const targetLabel = rec.assetCode
        ? `<span class="holding-ticker">${escapeHtml(rec.assetCode)}</span> <span>(${escapeHtml(rec.assetClassName)})</span>`
        : `<strong>${escapeHtml(rec.assetClassName)}</strong>`;
      const acctPrep = act === 'SELL' ? 'from' : (act === 'MOVE' ? 'to' : 'in');
      const accountLabel = (!isClassLevel && rec.accountName)
        ? ` ${acctPrep} <strong>${escapeHtml(rec.accountName)}</strong>${rec.budgetName ? ` <span class="mono-meta">(${escapeHtml(rec.budgetName)})</span>` : ''}`
        : '';
      const unitsPart = rec.unitsDecimal && decimalSign(rec.unitsDecimal) > 0
        ? ` <span class="mono-meta tabular-num">(≈ ${escapeHtml(formatCryptoUnits(rec.unitsDecimal, 24))} units)</span>`
        : '';

      return `
        <div class="rebal-action-row ${rowMod}" data-testid="${escapeAttr(prefix)}-${idx}">
          <span class="swiss-pill ${pillClass}">${escapeHtml(act)}</span>
          <span class="rebal-desc">
            <strong class="tabular-num">${escapeHtml(formatDecimalMoney(rec.amountBaseDecimal, baseCcy, baseDP))}</strong>${unitsPart}
            · ${targetLabel}${accountLabel}
          </span>
        </div>
      `;
    }

    let bodyHtml = '';
    if (totalNum === 0 && cashNum === 0) {
      bodyHtml = `<div class="chart-empty">Earmark assets below (or enter New Cash) to generate rebalancing recommendations.</div>`;
    } else if (classRecs.length === 0 && assetRecs.length === 0) {
      bodyHtml = `<div class="inline-success" data-testid="alloc-balanced-notice">Portfolio is on target — no rebalancing moves required.</div>`;
    } else {
      bodyHtml = `
        <div class="rebal-split-grid">
          <div class="rebal-group" data-testid="alloc-class-recommendations">
            <div class="micro-label">ASSET CLASS ACTIONS (${classRecs.length})</div>
            <div class="rebal-action-list">
              ${classRecs.length > 0
                ? classRecs.map((r, i) => renderRecRow(r, i, 'rebal-class-action', { isClassLevel: true })).join('')
                : '<div class="mono-meta">All asset classes on target.</div>'}
            </div>
          </div>
          <div class="rebal-group" data-testid="alloc-asset-recommendations">
            <div class="micro-label">ASSET-LEVEL ACTIONS (${assetRecs.length})</div>
            <div class="rebal-action-list">
              ${assetRecs.length > 0
                ? assetRecs.map((r, i) => renderRecRow(r, i, 'rebal-asset-action', { isClassLevel: false })).join('')
                : '<div class="mono-meta">All earmarked assets on target.</div>'}
            </div>
          </div>
        </div>
      `;
    }

    const hintsHtml = taxHints.length > 0
      ? `
        <div class="rebal-tax-hints" data-testid="alloc-tax-hints">
          <div class="micro-label">TAX-LOCATION HINTS (${taxHints.length})</div>
          <div class="rebal-action-list">
            ${taxHints.map((h, idx) => `
              <div class="rebal-action-row rebal-action-hint" data-testid="alloc-tax-hint-${idx}">
                <span class="swiss-pill swiss-pill-amber">TAX LOCATION</span>
                <span class="rebal-desc">
                  <span class="holding-ticker">${escapeHtml(h.assetCode)}</span>
                  <strong>${escapeHtml(h.currentAccountName)}</strong> → <strong>${escapeHtml(h.preferredAccountName)}</strong>
                  (<strong class="tabular-num">${escapeHtml(formatDecimalMoney(h.amountBaseDecimal, baseCcy, baseDP))}</strong>)
                </span>
              </div>
            `).join('')}
          </div>
        </div>
      `
      : '';

    return `
      <div class="rebal-plan-box" data-testid="alloc-rebalance-plan">
        <div class="rebal-plan-header">
          <span class="micro-label">REBALANCING ACTION PLAN</span>
          ${cashNum > 0 ? `<span class="mono-meta tabular-num">Includes ${escapeHtml(formatDecimalMoney(evalData.newCashBaseDecimal, baseCcy, baseDP))} new cash · Projected ${escapeHtml(formatDecimalMoney(evalData.projectedValueBaseDecimal, baseCcy, baseDP))}</span>` : ''}
        </div>
        ${bodyHtml}
        ${hintsHtml}
      </div>
    `;
  }

  function renderAggregatedAssetsSection(baseCcy, baseDP, activePortfolio) {
    const q = assetSearchQuery.trim().toLowerCase();
    const filtered = q
      ? aggregatedAssets.filter((a) =>
          (a.assetCode || '').toLowerCase().includes(q)
          || (a.assetName || '').toLowerCase().includes(q)
          || (a.accounts || []).some((acc) => (acc.accountName || '').toLowerCase().includes(q) || (acc.budgetName || '').toLowerCase().includes(q))
        )
      : aggregatedAssets;

    const visible = filtered.slice(0, assetWindowLimit);
    const hasMore = filtered.length > visible.length;

    const rowsHtml = visible.length > 0
      ? visible.map((a) => {
          const code = a.assetCode;
          const isExpanded = expandedAssets.has(code);
          const accounts = Array.isArray(a.accounts) ? a.accounts : [];
          const earmarks = Array.isArray(a.earmarks) ? a.earmarks : [];
          const unmarkedSign = decimalSign(a.unmarkedUnitsDecimal);
          const quoteCcy = (a.quoteCurrency || baseCcy).toUpperCase();
          const showQuoteSub = quoteCcy !== baseCcy;
          const aggIsCash = isCashAssetKind(a.assetKind);
          const showAggName = Boolean(a.assetName) && String(a.assetName).trim().toUpperCase() !== code.toUpperCase();
          const earmarkedAccIds = new Set(earmarks.map((e) => e.accountId).filter(Boolean));
          const visibleAccounts = accounts.filter(
            (acc) =>
              decimalSign(acc.unitsDecimal) !== 0 ||
              decimalSign(acc.earmarkedUnitsDecimal) !== 0 ||
              earmarkedAccIds.has(acc.accountId) ||
              Boolean(acc.overEarmarked)
          );
          const totalQtyStr = formatAssetQuantity(a.totalUnitsDecimal, a.assetKind, code);
          const unmarkedQtyStr = formatAssetQuantity(a.unmarkedUnitsDecimal, a.assetKind, code);
          const unmarkedQtyLabel = aggIsCash ? unmarkedQtyStr : `${unmarkedQtyStr} units`;

          const earmarkPillsHtml = earmarks.length > 0
            ? earmarks.map((e) => {
                const scopeLabel = e.accountId
                  ? (e.accountName || accounts.find((x) => x.accountId === e.accountId)?.accountName || e.accountId)
                  : '';
                const chipTitle = `${e.portfolioName} · ${e.assetClassName}${scopeLabel ? ` · ${scopeLabel}` : ' · All Accounts'} (${formatEarmarkRuleLabel(e.mode, e.amountDecimal, e.currencyCode)})`;
                const chipName = scopeLabel
                  ? `${e.portfolioName} · ${scopeLabel}`
                  : e.portfolioName;
                const chipPct = formatDecimalPct(e.effectivePctDecimal, { dp: 1 });
                return `
                  <span class="alloc-earmark-chip ${e.wasScaled ? 'alloc-earmark-chip-scaled' : ''}" title="${escapeAttr(chipTitle)}">
                    <span class="ccy-dot ccy-dot-sm" style="background: ${themeChartColor(e.assetClassColor)};"></span>
                    <span class="alloc-earmark-chip-text">${escapeHtml(chipName)}</span>
                    <span class="alloc-earmark-chip-pct">:${escapeHtml(chipPct)}</span>
                  </span>
                `;
              }).join('')
            : '<span class="mono-meta">None</span>';

          const aggEarmarkDisabled = !activePortfolio || unmarkedSign <= 0;
          const aggEarmarkTitle = !activePortfolio
            ? 'Create a portfolio first to earmark assets'
            : (unmarkedSign <= 0 ? '100% earmarked' : '');

          const mainRow = `
            <tr class="alloc-agg-row ${isExpanded ? 'is-expanded' : ''} ${a.overEarmarked ? 'is-over-earmarked' : ''}" data-agg-code="${escapeAttr(code)}" data-testid="alloc-agg-row-${escapeAttr(code)}">
              <td class="col-expand">
                <button
                  type="button"
                  class="alloc-expand-btn"
                  data-toggle-asset="${escapeAttr(code)}"
                  data-testid="alloc-expand-asset-${escapeAttr(code)}"
                  aria-expanded="${isExpanded ? 'true' : 'false'}"
                  aria-label="Toggle account breakdown for ${escapeAttr(code)}"
                >${isExpanded ? '▾' : '▸'}</button>
              </td>
              <td>
                <div class="alloc-agg-asset-cell">
                  <span class="holding-ticker">${escapeHtml(code)}</span>
                  ${showAggName ? `<span class="alloc-agg-asset-name">${escapeHtml(a.assetName)}</span>` : ''}
                  <span class="swiss-tag">${escapeHtml((a.assetKind || 'asset').toUpperCase())}</span>
                  ${a.overEarmarked ? '<span class="swiss-pill swiss-pill-red">OVER-EARMARKED</span>' : ''}
                </div>
                <div class="mono-meta">${visibleAccounts.length} account${visibleAccounts.length === 1 ? '' : 's'}</div>
              </td>
              <td class="col-num tabular-num mono-num" data-testid="alloc-agg-units-${escapeAttr(code)}">
                <span class="alloc-units-ellipsis" title="${escapeAttr(totalQtyStr)}">${escapeHtml(totalQtyStr)}</span>
              </td>
              <td class="col-num tabular-num alloc-col-price">
                ${escapeHtml(formatUnitPriceDecimal(a.unitPriceDecimal, quoteCcy))}
              </td>
              <td class="col-num tabular-num">
                <div>${escapeHtml(formatDecimalMoney(a.totalValueBaseDecimal, baseCcy, baseDP))}</div>
                ${showQuoteSub ? `<div class="mono-meta">${escapeHtml(formatDecimalMoney(a.totalValueQuoteDecimal, quoteCcy, currencyDecimalPlaces(quoteCcy)))}</div>` : ''}
              </td>
              <td>
                <div class="alloc-earmark-chips">${earmarkPillsHtml}</div>
                <div class="mono-meta tabular-num">${escapeHtml(formatDecimalPct(a.earmarkedPctDecimal, { dp: 1 }))} · ${escapeHtml(formatDecimalMoney(a.earmarkedValueBaseDecimal, baseCcy, baseDP))}</div>
              </td>
              <td class="col-num tabular-num" data-testid="alloc-agg-unmarked-${escapeAttr(code)}">
                <div class="${unmarkedSign > 0 ? 'text-ink' : 'text-muted'}">
                  <strong>${escapeHtml(formatDecimalPct(a.unmarkedPctDecimal, { dp: 1 }))}</strong>
                </div>
                <div class="mono-meta alloc-unmarked-sub">
                  <span class="alloc-units-ellipsis" title="${escapeAttr(unmarkedQtyLabel)}">${escapeHtml(unmarkedQtyLabel)}</span>
                  <span>${escapeHtml(formatDecimalMoney(a.unmarkedValueBaseDecimal, baseCcy, baseDP))}</span>
                </div>
              </td>
              <td class="col-actions">
                <button
                  type="button"
                  class="btn btn-secondary btn-xs"
                  data-earmark-asset="${escapeAttr(code)}"
                  data-testid="alloc-earmark-btn-${escapeAttr(code)}"
                  ${aggEarmarkDisabled ? 'disabled' : ''}
                  ${aggEarmarkTitle ? `title="${escapeAttr(aggEarmarkTitle)}"` : ''}
                >+ Earmark</button>
              </td>
            </tr>
          `;

          if (!isExpanded) return mainRow;

          const accRowsHtml = visibleAccounts.map((acc) => {
            const accUnmarkedSign = decimalSign(acc.unmarkedUnitsDecimal);
            const accUnitsStr = formatAssetQuantity(acc.unitsDecimal, a.assetKind, code);
            const accUnmarkedStr = formatAssetQuantity(acc.unmarkedUnitsDecimal || '0', a.assetKind, code);
            const accBtnDisabled = !activePortfolio || accUnmarkedSign <= 0;
            const accBtnTitle = !activePortfolio
              ? 'Create a portfolio first to earmark assets'
              : (accUnmarkedSign <= 0 ? '100% earmarked' : '');
            return `
              <tr class="${acc.overEarmarked ? 'is-over-earmarked' : ''}" data-testid="alloc-breakdown-acc-${escapeAttr(acc.accountId)}">
                <td>
                  <div class="alloc-acc-name-cell">
                    <strong>${escapeHtml(acc.accountName)}</strong>
                    ${acc.overEarmarked ? `<span class="swiss-pill swiss-pill-red" data-testid="alloc-acc-over-badge-${escapeAttr(acc.accountId)}" title="${escapeAttr(acc.overEarmarkWarning || 'Account over-earmarked')}">OVER-EARMARKED</span>` : ''}
                  </div>
                </td>
                <td>${escapeHtml(acc.budgetName)}</td>
                <td class="alloc-col-scope"><span class="swiss-tag alloc-scope-badge ${acc.onBudget ? 'swiss-tag-emerald' : ''}">${acc.onBudget ? 'ON-BUDGET' : 'OFF-BUDGET'}</span></td>
                <td class="col-num tabular-num mono-num"><span class="alloc-units-ellipsis" title="${escapeAttr(accUnitsStr)}">${escapeHtml(accUnitsStr)}</span></td>
                <td class="col-num tabular-num">
                  <div>${escapeHtml(formatDecimalMoney(acc.valueBaseDecimal, baseCcy, baseDP))}</div>
                  ${showQuoteSub ? `<div class="mono-meta">${escapeHtml(formatDecimalMoney(acc.valueQuoteDecimal, quoteCcy, currencyDecimalPlaces(quoteCcy)))}</div>` : ''}
                </td>
                <td class="col-num tabular-num" data-testid="alloc-breakdown-acc-earmarked-${escapeAttr(acc.accountId)}">
                  <div><strong>${escapeHtml(formatDecimalPct(acc.earmarkedPctDecimal || '0', { dp: 1 }))}</strong></div>
                  <div class="mono-meta">${escapeHtml(formatDecimalMoney(acc.earmarkedValueBaseDecimal || '0', baseCcy, baseDP))}</div>
                </td>
                <td class="col-num tabular-num" data-testid="alloc-breakdown-acc-unmarked-${escapeAttr(acc.accountId)}">
                  <div class="${accUnmarkedSign > 0 ? 'text-ink' : 'text-muted'}"><strong class="alloc-units-ellipsis" title="${escapeAttr(accUnmarkedStr)}">${escapeHtml(accUnmarkedStr)}</strong></div>
                  <div class="mono-meta">${escapeHtml(formatDecimalMoney(acc.unmarkedValueBaseDecimal || '0', baseCcy, baseDP))}</div>
                </td>
                <td class="col-actions">
                  <button
                    type="button"
                    class="btn btn-secondary btn-xs"
                    data-earmark-asset="${escapeAttr(code)}"
                    data-earmark-account="${escapeAttr(acc.accountId)}"
                    data-testid="alloc-earmark-acc-btn-${escapeAttr(code)}-${escapeAttr(acc.accountId)}"
                    ${accBtnDisabled ? 'disabled' : ''}
                    ${accBtnTitle ? `title="${escapeAttr(accBtnTitle)}"` : ''}
                  >+ Earmark</button>
                </td>
              </tr>
            `;
          }).join('');

          const earmarkRowsHtml = earmarks.length > 0
            ? `
              <div class="alloc-breakdown-earmarks">
                <div class="micro-label">ACTIVE EARMARKS ACROSS PORTFOLIOS (${earmarks.length})</div>
                <div class="alloc-table-wrap">
                  <table class="swiss-table alloc-sub-table">
                    <thead>
                      <tr>
                        <th>PORTFOLIO</th>
                        <th>ASSET CLASS</th>
                        <th>ACCOUNT SCOPE</th>
                        <th>RULE</th>
                        <th class="col-num">EFFECTIVE UNITS</th>
                        <th class="col-num">EFFECTIVE %</th>
                        <th class="col-num">VALUE (${escapeHtml(baseCcy)})</th>
                        <th class="col-actions">ACTIONS</th>
                      </tr>
                    </thead>
                    <tbody>
                      ${earmarks.map((e) => {
                        const scopeName = e.accountId
                          ? (e.accountName || accounts.find((x) => x.accountId === e.accountId)?.accountName || e.accountId)
                          : '';
                        return `
                          <tr data-testid="alloc-breakdown-earmark-row-${escapeAttr(e.earmarkId)}">
                            <td><strong>${escapeHtml(e.portfolioName)}</strong></td>
                            <td>
                              <span class="holding-class-pill">
                                <span class="ccy-dot ccy-dot-sm" style="background: ${themeChartColor(e.assetClassColor)};"></span>
                                ${escapeHtml(e.assetClassName)}
                              </span>
                            </td>
                            <td>
                              ${scopeName
                                ? `<span class="swiss-tag alloc-account-scope-tag" data-testid="alloc-breakdown-earmark-scope-${escapeAttr(e.earmarkId)}">${escapeHtml(code)} · ${escapeHtml(scopeName)}</span>`
                                : '<span class="mono-meta">All Accounts</span>'}
                            </td>
                            <td>
                              <span class="swiss-tag">${escapeHtml(formatEarmarkRuleLabel(e.mode, e.amountDecimal, e.currencyCode))}</span>
                              ${e.wasScaled ? '<span class="swiss-pill swiss-pill-red">SCALED</span>' : ''}
                            </td>
                            <td class="col-num tabular-num mono-num"><span class="alloc-units-ellipsis" title="${escapeAttr(formatAssetQuantity(e.effectiveUnitsDecimal, a.assetKind, code))}">${escapeHtml(formatAssetQuantity(e.effectiveUnitsDecimal, a.assetKind, code))}</span></td>
                            <td class="col-num tabular-num">${escapeHtml(formatDecimalPct(e.effectivePctDecimal, { dp: 2 }))}</td>
                            <td class="col-num tabular-num">${escapeHtml(formatDecimalMoney(e.effectiveValueBaseDecimal, baseCcy, baseDP))}</td>
                            <td class="col-actions">
                              <div class="tx-row-actions">
                                <button type="button" class="micro-icon-btn" data-edit-earmark-global="${escapeAttr(e.earmarkId)}|${escapeAttr(e.portfolioId)}|${escapeAttr(code)}" data-testid="alloc-breakdown-edit-earmark-${escapeAttr(e.earmarkId)}">Edit</button>
                                <button type="button" class="micro-icon-btn micro-icon-danger" data-delete-earmark-global="${escapeAttr(e.earmarkId)}|${escapeAttr(e.portfolioId)}|${escapeAttr(code)}" data-testid="alloc-breakdown-del-earmark-${escapeAttr(e.earmarkId)}">Del</button>
                              </div>
                            </td>
                          </tr>
                        `;
                      }).join('')}
                    </tbody>
                  </table>
                </div>
              </div>
            `
            : '';

          const breakdownRow = `
            <tr class="alloc-breakdown-row" data-testid="alloc-asset-breakdown-${escapeAttr(code)}">
              <td colspan="8">
                <div class="alloc-breakdown-panel">
                  <div class="micro-label">PER-ACCOUNT BREAKDOWN (${visibleAccounts.length})</div>
                  <div class="alloc-table-wrap">
                    <table class="swiss-table alloc-sub-table">
                      <thead>
                        <tr>
                          <th>ACCOUNT</th>
                          <th>BUDGET</th>
                          <th>SCOPE</th>
                          <th class="col-num">UNITS</th>
                          <th class="col-num">VALUE (${escapeHtml(baseCcy)})</th>
                          <th class="col-num">EARMARKED</th>
                          <th class="col-num">UNMARKED</th>
                          <th class="col-actions">ACTIONS</th>
                        </tr>
                      </thead>
                      <tbody>
                        ${accRowsHtml}
                      </tbody>
                    </table>
                  </div>
                  ${earmarkRowsHtml}
                </div>
              </td>
            </tr>
          `;

          return mainRow + breakdownRow;
        }).join('')
      : `<tr><td colspan="8" class="table-empty-cell">No aggregated assets found across vault accounts.</td></tr>`;

    return `
      <section class="panel-card" data-testid="alloc-aggregated-assets-card">
        <div class="panel-header">
          <div class="alloc-agg-header-left">
            <h2 class="panel-title">Aggregated Assets (All Accounts &amp; Budgets)</h2>
            <span class="mono-meta">${filtered.length} asset${filtered.length === 1 ? '' : 's'}</span>
          </div>
          <div class="panel-header-actions">
            <input
              type="search"
              id="alloc-asset-search"
              class="input input-sm alloc-asset-search"
              placeholder="Filter ticker, name, account…"
              value="${escapeAttr(assetSearchQuery)}"
              data-testid="alloc-asset-search"
              aria-label="Filter aggregated assets"
            />
          </div>
        </div>
        <div class="panel-body">
          <div class="alloc-table-wrap">
            <table class="swiss-table alloc-agg-table" data-testid="alloc-aggregated-table">
              <thead>
                <tr>
                  <th class="col-expand"></th>
                  <th>ASSET</th>
                  <th class="col-num">UNITS</th>
                  <th class="col-num">PRICE</th>
                  <th class="col-num">VALUE (${escapeHtml(baseCcy)})</th>
                  <th>EARMARKED</th>
                  <th class="col-num">UNMARKED</th>
                  <th class="col-actions">ACTIONS</th>
                </tr>
              </thead>
              <tbody>
                ${rowsHtml}
              </tbody>
            </table>
          </div>
          ${hasMore ? `
            <div class="alloc-window-footer">
              <span class="mono-meta">Showing ${visible.length} of ${filtered.length} assets</span>
              <div class="alloc-window-actions">
                <button type="button" class="btn btn-secondary btn-xs" id="alloc-show-more-assets">Show more</button>
                <button type="button" class="btn btn-ghost btn-xs" id="alloc-show-all-assets">Show all (${filtered.length})</button>
              </div>
            </div>
          ` : ''}
        </div>
      </section>
    `;
  }

  function bindEvents(container, ctx) {
    // Portfolio switcher
    const portfolioSelect = container.querySelector('#alloc-portfolio-select');
    portfolioSelect?.addEventListener('change', () => {
      const nextId = portfolioSelect.value;
      if (nextId && nextId !== activePortfolioId) {
        clearTimeout(newCashDebounce);
        activePortfolioId = nextId;
        savePortfolioId(nextId);
        render(container, ctx);
      }
    });

    // Portfolio CRUD
    container.querySelector('#alloc-new-portfolio-btn')?.addEventListener('click', () => {
      openPortfolioModal(null, container, ctx);
    });
    container.querySelector('#alloc-empty-create-btn')?.addEventListener('click', () => {
      openPortfolioModal(null, container, ctx);
    });
    container.querySelector('#alloc-edit-portfolio-btn')?.addEventListener('click', () => {
      const p = portfolios.find((x) => x.id === activePortfolioId);
      if (p) openPortfolioModal(p, container, ctx);
    });
    container.querySelector('#alloc-delete-portfolio-btn')?.addEventListener('click', async () => {
      const p = portfolios.find((x) => x.id === activePortfolioId);
      if (!p) return;
      const ok = await confirmDialog({
        title: 'Delete Portfolio',
        message: `Delete "${p.name}" and its asset classes, variables, and earmarks? Underlying accounts and transactions are untouched.`,
        confirmLabel: 'Delete Portfolio',
        danger: true,
      });
      if (!ok) return;
      try {
        await api.deletePortfolio(p.id);
        activePortfolioId = '';
        savePortfolioId('');
        showToast(`Deleted portfolio "${p.name}"`, 'success');
        await render(container, ctx);
      } catch (err) {
        showToast(err.message || 'Failed to delete portfolio', 'error');
      }
    });

    // Refresh Prices
    container.querySelector('#alloc-refresh-prices-btn')?.addEventListener('click', async () => {
      if (refreshingPrices) return;
      refreshingPrices = true;
      draw(container, ctx);
      try {
        await api.refreshAllPricesAndFX(ctx.budget.id);
        showToast('Prices & FX refreshed', 'success');
        await render(container, ctx);
      } catch (err) {
        showToast(err.message || 'Price refresh failed', 'error');
      } finally {
        refreshingPrices = false;
        if (container.isConnected) draw(container, ctx);
      }
    });

    // New Cash debounced re-evaluation
    const newCashInput = container.querySelector('#alloc-new-cash-input');
    newCashInput?.addEventListener('input', () => {
      setNewCashStr(newCashInput.value);
      const trimmed = newCashInput.value.trim();
      const valid = trimmed === '' || isValidUnsignedDecimalInput(trimmed, 8);
      newCashInput.classList.toggle('input-invalid', !valid);
      if (!valid) return;
      clearTimeout(newCashDebounce);
      newCashDebounce = setTimeout(() => {
        refreshEvaluationOnly(container, ctx);
      }, 220);
    });

    // Portfolio Variables
    container.querySelector('#alloc-add-var-btn')?.addEventListener('click', () => {
      openVariableModal(null, container, ctx);
    });
    container.querySelectorAll('[data-edit-var]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('data-edit-var');
        const v = (evalData?.variables || []).find((x) => x.id === id);
        if (v) openVariableModal(v, container, ctx);
      });
    });
    container.querySelectorAll('[data-delete-var]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const id = btn.getAttribute('data-delete-var');
        const name = btn.getAttribute('data-var-name');
        try {
          await api.deletePortfolioVariable(activePortfolioId, id);
          showToast(`Removed variable {${name}}`, 'success');
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Failed to delete variable', 'error');
        }
      });
    });

    // Asset Classes CRUD
    container.querySelector('#alloc-add-class-btn')?.addEventListener('click', () => {
      openAssetClassModal(null, container, ctx);
    });
    container.querySelectorAll('[data-edit-class]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('data-edit-class');
        const cls = (evalData?.classes || []).find((c) => c.id === id);
        if (cls) openAssetClassModal(cls, container, ctx);
      });
    });
    container.querySelectorAll('[data-delete-class]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const id = btn.getAttribute('data-delete-class');
        const name = btn.getAttribute('data-class-name');
        const ok = await confirmDialog({
          title: 'Delete Asset Class',
          message: `Delete "${name}" from this portfolio?`,
          confirmLabel: 'Delete',
          danger: true,
        });
        if (!ok) return;
        try {
          await api.deletePortfolioAssetClass(activePortfolioId, id);
          showToast(`Deleted "${name}"`, 'success');
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Failed to delete asset class', 'error');
        }
      });
    });

    // Inline Class Target Formula save on Enter or Blur
    container.querySelectorAll('[data-class-formula-input]').forEach((inp) => {
      const saveFormula = async () => {
        const clsId = inp.getAttribute('data-class-formula-input');
        const orig = inp.getAttribute('data-orig-value') ?? '';
        const next = inp.value.trim();
        if (next === orig) return;
        const cls = (evalData?.classes || []).find((c) => c.id === clsId);
        if (!cls) return;
        try {
          await api.savePortfolioAssetClass({
            id: cls.id,
            portfolioId: activePortfolioId,
            name: cls.name,
            color: cls.color,
            assetKind: cls.assetKind,
            targetFormula: next,
            sortOrder: cls.sortOrder,
          });
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Invalid formula', 'error');
        }
      };
      inp.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          inp.blur();
        }
      });
      inp.addEventListener('blur', saveFormula);
    });

    // Inline Earmark Within-Class Target Formula save on Enter or Blur
    container.querySelectorAll('[data-earmark-formula-input]').forEach((inp) => {
      const saveAssetFormula = async () => {
        const earmarkId = inp.getAttribute('data-earmark-formula-input');
        const orig = inp.getAttribute('data-orig-value') ?? '';
        const next = inp.value.trim();
        if (next === orig) return;
        let foundClass = null;
        let foundAsset = null;
        for (const cls of evalData?.classes || []) {
          const hit = (cls.assets || []).find((a) => a.earmarkId === earmarkId);
          if (hit) {
            foundClass = cls;
            foundAsset = hit;
            break;
          }
        }
        if (!foundClass || !foundAsset) return;
        try {
          await api.savePortfolioEarmark({
            id: foundAsset.earmarkId,
            portfolioId: activePortfolioId,
            assetClassId: foundClass.id,
            assetCode: foundAsset.assetCode,
            accountId: foundAsset.accountId || '',
            mode: foundAsset.mode,
            amountDecimal: foundAsset.amountDecimal,
            currencyCode: foundAsset.currencyCode,
            withinClassFormula: next,
          });
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Invalid formula', 'error');
        }
      };
      inp.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          inp.blur();
        }
      });
      inp.addEventListener('blur', saveAssetFormula);
    });

    // Tax-Location Account Priority buttons (Class-level & Asset-level override)
    container.querySelectorAll('[data-edit-priority-class]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const clsId = btn.getAttribute('data-edit-priority-class');
        const cls = (evalData?.classes || []).find((c) => c.id === clsId);
        if (cls) openPriorityModal(cls, '', container, ctx);
      });
    });
    container.querySelectorAll('[data-edit-priority-asset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const [clsId, assetCode] = (btn.getAttribute('data-edit-priority-asset') || '').split('|');
        const cls = (evalData?.classes || []).find((c) => c.id === clsId);
        if (cls && assetCode) openPriorityModal(cls, assetCode, container, ctx);
      });
    });

    // Earmark Edit / Delete from hierarchical table
    container.querySelectorAll('[data-edit-earmark]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const earmarkId = btn.getAttribute('data-edit-earmark');
        for (const cls of evalData?.classes || []) {
          const hit = (cls.assets || []).find((a) => a.earmarkId === earmarkId);
          if (hit) {
            const agg = aggregatedAssets.find((x) => x.assetCode === hit.assetCode) || null;
            openEarmarkModal({
              asset: agg,
              assetCode: hit.assetCode,
              existing: {
                id: hit.earmarkId,
                portfolioId: activePortfolioId,
                assetClassId: cls.id,
                assetCode: hit.assetCode,
                accountId: hit.accountId || '',
                accountName: hit.accountName || '',
                mode: hit.mode,
                amountDecimal: hit.amountDecimal,
                currencyCode: hit.currencyCode,
                withinClassFormula: hit.withinClassFormula,
              },
            }, container, ctx);
            return;
          }
        }
      });
    });
    container.querySelectorAll('[data-delete-earmark]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const earmarkId = btn.getAttribute('data-delete-earmark');
        const code = btn.getAttribute('data-earmark-code');
        try {
          await api.deletePortfolioEarmark(activePortfolioId, earmarkId);
          showToast(`Removed earmark for ${code}`, 'success');
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Failed to delete earmark', 'error');
        }
      });
    });

    // Aggregated Assets: search, windowing, expand/collapse, + Earmark, global earmark edit/del
    const searchInput = container.querySelector('#alloc-asset-search');
    searchInput?.addEventListener('input', () => {
      assetSearchQuery = searchInput.value;
      assetWindowLimit = WINDOW_STEP;
      clearTimeout(searchDebounce);
      searchDebounce = setTimeout(() => {
        if (ctx.isStale?.() || !container.isConnected) return;
        const selStart = searchInput.selectionStart;
        draw(container, ctx);
        const nextInp = container.querySelector('#alloc-asset-search');
        if (nextInp) {
          nextInp.focus();
          if (typeof selStart === 'number') nextInp.setSelectionRange(selStart, selStart);
        }
      }, 140);
    });

    container.querySelector('#alloc-show-more-assets')?.addEventListener('click', () => {
      assetWindowLimit += WINDOW_STEP;
      draw(container, ctx);
    });
    container.querySelector('#alloc-show-all-assets')?.addEventListener('click', () => {
      assetWindowLimit = aggregatedAssets.length + 1;
      draw(container, ctx);
    });

    container.querySelectorAll('[data-toggle-asset]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const code = btn.getAttribute('data-toggle-asset');
        if (expandedAssets.has(code)) expandedAssets.delete(code);
        else expandedAssets.add(code);
        draw(container, ctx);
      });
    });

    container.querySelectorAll('[data-earmark-asset]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const code = btn.getAttribute('data-earmark-asset');
        const initialAccountId = btn.getAttribute('data-earmark-account') || '';
        const agg = aggregatedAssets.find((x) => x.assetCode === code) || null;
        openEarmarkModal({ asset: agg, assetCode: code, existing: null, initialAccountId }, container, ctx);
      });
    });

    container.querySelectorAll('[data-edit-earmark-global]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const [earmarkId, portfolioId, code] = (btn.getAttribute('data-edit-earmark-global') || '').split('|');
        const agg = aggregatedAssets.find((x) => x.assetCode === code) || null;
        const slice = (agg?.earmarks || []).find((e) => e.earmarkId === earmarkId);
        if (!slice) return;
        openEarmarkModal({
          asset: agg,
          assetCode: code,
          existing: {
            id: slice.earmarkId,
            portfolioId: portfolioId || slice.portfolioId,
            assetClassId: slice.assetClassId,
            assetCode: code,
            accountId: slice.accountId || '',
            accountName: slice.accountName || '',
            mode: slice.mode,
            amountDecimal: slice.amountDecimal,
            currencyCode: slice.currencyCode,
            withinClassFormula: slice.withinClassFormula,
          },
        }, container, ctx);
      });
    });

    container.querySelectorAll('[data-delete-earmark-global]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const [earmarkId, portfolioId, code] = (btn.getAttribute('data-delete-earmark-global') || '').split('|');
        try {
          await api.deletePortfolioEarmark(portfolioId, earmarkId);
          showToast(`Removed earmark for ${code}`, 'success');
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Failed to delete earmark', 'error');
        }
      });
    });
  }

  // ── Modals ──────────────────────────────────────────────────────────────────

  function openPortfolioModal(existing, container, ctx) {
    const isEdit = Boolean(existing);
    const defaultCcy = (existing?.baseCurrency || ctx.budget?.currencyCode || 'USD').toUpperCase();
    const currencies = getTrackedCurrencies(lastRenderCtx?.fxRates, defaultCcy);

    openModal({
      title: isEdit ? 'Edit Portfolio' : 'New Portfolio',
      width: 'sm',
      testId: 'alloc-portfolio-modal',
      bodyHtml: `
        <form id="alloc-portfolio-form" class="modal-form" novalidate>
          <div class="field">
            <label class="field-label" for="portfolio-name-input">PORTFOLIO NAME</label>
            <input id="portfolio-name-input" type="text" class="input" placeholder="e.g. Retirement, Kids Education" value="${escapeAttr(existing?.name || '')}" required data-testid="portfolio-name-input" />
          </div>
          <div class="field">
            <label class="field-label" for="portfolio-currency-select">BASE CURRENCY</label>
            <select id="portfolio-currency-select" class="select mono-text" data-testid="portfolio-currency-select">
              ${currencies.map((c) => `<option value="${escapeAttr(c)}" ${c === defaultCcy ? 'selected' : ''}>${escapeHtml(c)}</option>`).join('')}
            </select>
          </div>
          <div class="inline-error hidden" id="portfolio-form-error" data-testid="portfolio-form-error"></div>
        </form>
      `,
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-modal-cancel data-testid="portfolio-cancel-btn">Cancel</button>
        <button type="submit" form="alloc-portfolio-form" class="btn btn-primary" data-testid="portfolio-save-btn">${isEdit ? 'Save Portfolio' : 'Create Portfolio'}</button>
      `,
      onMount: (modalEl, close) => {
        const form = modalEl.querySelector('#alloc-portfolio-form');
        const nameInput = modalEl.querySelector('#portfolio-name-input');
        const ccySelect = modalEl.querySelector('#portfolio-currency-select');
        const errEl = modalEl.querySelector('#portfolio-form-error');
        nameInput?.focus();

        form?.addEventListener('submit', async (e) => {
          e.preventDefault();
          const name = (nameInput?.value || '').trim();
          const baseCurrency = (ccySelect?.value || defaultCcy).toUpperCase();
          if (!name) {
            errEl.textContent = 'Portfolio name is required';
            errEl.classList.remove('hidden');
            return;
          }
          try {
            const saved = await api.savePortfolio({
              id: existing?.id || '',
              name,
              baseCurrency,
            });
            if (saved?.id) {
              activePortfolioId = saved.id;
              savePortfolioId(saved.id);
            }
            close();
            showToast(isEdit ? 'Portfolio updated' : `Created "${name}"`, 'success');
            await render(container, ctx);
          } catch (err) {
            errEl.textContent = err.message || 'Failed to save portfolio';
            errEl.classList.remove('hidden');
          }
        });
      },
    });
  }

  function openVariableModal(existing, container, ctx) {
    const isEdit = Boolean(existing);
    openModal({
      title: isEdit ? 'Edit Variable' : 'Add Portfolio Variable',
      width: 'sm',
      testId: 'alloc-variable-modal',
      bodyHtml: `
        <form id="alloc-variable-form" class="modal-form" novalidate>
          <div class="field">
            <label class="field-label" for="var-name-input">VARIABLE NAME</label>
            <input id="var-name-input" type="text" class="input mono-text" placeholder="e.g. age, university, retire_year" value="${escapeAttr(existing?.name || '')}" required data-testid="var-name-input" />
          </div>
          <div class="field">
            <label class="field-label" for="var-value-input">VALUE</label>
            <input id="var-value-input" type="text" inputmode="decimal" class="input mono-num" placeholder="e.g. 40 or 2040" value="${escapeAttr(existing ? decimalToPlainString(existing.valueDecimal) : '')}" required data-testid="var-value-input" />
          </div>
          <div class="inline-error hidden" id="var-form-error" data-testid="var-form-error"></div>
        </form>
      `,
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-modal-cancel data-testid="var-cancel-btn">Cancel</button>
        <button type="submit" form="alloc-variable-form" class="btn btn-primary" data-testid="var-save-btn">${isEdit ? 'Save Variable' : 'Add Variable'}</button>
      `,
      onMount: (modalEl, close) => {
        const form = modalEl.querySelector('#alloc-variable-form');
        const nameInput = modalEl.querySelector('#var-name-input');
        const valInput = modalEl.querySelector('#var-value-input');
        const errEl = modalEl.querySelector('#var-form-error');
        (isEdit ? valInput : nameInput)?.focus();

        form?.addEventListener('submit', async (e) => {
          e.preventDefault();
          const name = (nameInput?.value || '').trim().replace(/^\{|\}$/g, '');
          const valueDecimal = (valInput?.value || '').trim().replace(/,/g, '');
          if (!name) {
            errEl.textContent = 'Variable name is required';
            errEl.classList.remove('hidden');
            return;
          }
          if (!/^-?\d+(?:\.\d{1,24})?$/.test(valueDecimal)) {
            errEl.textContent = 'Enter a valid decimal number';
            errEl.classList.remove('hidden');
            return;
          }
          try {
            await api.savePortfolioVariable({
              id: existing?.id || '',
              portfolioId: activePortfolioId,
              name,
              valueDecimal,
            });
            close();
            showToast(isEdit ? `Updated {${name}}` : `Added {${name}}`, 'success');
            await render(container, ctx);
          } catch (err) {
            errEl.textContent = err.message || 'Failed to save variable';
            errEl.classList.remove('hidden');
          }
        });
      },
    });
  }

  function openAssetClassModal(existing, container, ctx) {
    const isEdit = Boolean(existing);
    const initColor = safeHexColor(existing?.color || CLASS_COLORS[(evalData?.classes?.length || 0) % CLASS_COLORS.length]);
    const initKind = normalizeAssetKind(existing?.assetKind);

    openModal({
      title: isEdit ? 'Edit Asset Class' : 'Add Asset Class',
      width: 'sm',
      testId: 'alloc-class-modal',
      bodyHtml: `
        <form id="alloc-class-form" class="modal-form" novalidate>
          <div class="field">
            <label class="field-label" for="class-name-input">CLASS NAME</label>
            <input id="class-name-input" type="text" class="input" placeholder="e.g. Global Equities, Bonds, Cash" value="${escapeAttr(existing?.name || '')}" required data-testid="class-name-input" />
          </div>
          <div class="field">
            <label class="field-label" for="class-kind-select">ASSET KIND</label>
            <select id="class-kind-select" class="select" data-testid="class-kind-select">
              <option value="variable" ${initKind === 'variable' ? 'selected' : ''}>Variable (Equities / Growth / Crypto)</option>
              <option value="fixed" ${initKind === 'fixed' ? 'selected' : ''}>Fixed (Bonds / Cash / CPF)</option>
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="class-formula-input">TARGET % FORMULA (OPTIONAL · BLANK = AUTO-SPLIT)</label>
            <input id="class-formula-input" type="text" class="input mono-text" placeholder="e.g. 130 - {age}, 60, or blank" value="${escapeAttr(existing?.targetFormula || '')}" data-testid="class-formula-input" />
          </div>
          <div class="field">
            <label class="field-label">COLOR</label>
            <div class="color-swatch-row" id="class-color-swatches">
              ${CLASS_COLORS.map((hex) => `
                <button
                  type="button"
                  class="color-swatch-btn ${hex.toLowerCase() === initColor.toLowerCase() ? 'is-selected' : ''}"
                  data-color="${escapeAttr(hex)}"
                  style="background: ${themeChartColor(hex)};"
                  aria-label="Color ${escapeAttr(hex)}"
                ></button>
              `).join('')}
            </div>
          </div>
          <div class="inline-error hidden" id="class-form-error" data-testid="class-form-error"></div>
        </form>
      `,
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-modal-cancel data-testid="class-cancel-btn">Cancel</button>
        <button type="submit" form="alloc-class-form" class="btn btn-primary" data-testid="class-save-btn">${isEdit ? 'Save Class' : 'Add Class'}</button>
      `,
      onMount: (modalEl, close) => {
        let selectedColor = initColor;
        const form = modalEl.querySelector('#alloc-class-form');
        const nameInput = modalEl.querySelector('#class-name-input');
        const kindSelect = modalEl.querySelector('#class-kind-select');
        const formulaInput = modalEl.querySelector('#class-formula-input');
        const errEl = modalEl.querySelector('#class-form-error');
        nameInput?.focus();

        modalEl.querySelectorAll('.color-swatch-btn').forEach((btn) => {
          btn.addEventListener('click', () => {
            selectedColor = btn.getAttribute('data-color') || initColor;
            modalEl.querySelectorAll('.color-swatch-btn').forEach((b) => b.classList.toggle('is-selected', b === btn));
          });
        });

        form?.addEventListener('submit', async (e) => {
          e.preventDefault();
          const name = (nameInput?.value || '').trim();
          if (!name) {
            errEl.textContent = 'Asset class name is required';
            errEl.classList.remove('hidden');
            return;
          }
          try {
            await api.savePortfolioAssetClass({
              id: existing?.id || '',
              portfolioId: activePortfolioId,
              name,
              color: selectedColor,
              assetKind: kindSelect?.value || 'variable',
              targetFormula: (formulaInput?.value || '').trim(),
              sortOrder: existing ? existing.sortOrder : undefined,
            });
            close();
            showToast(isEdit ? 'Asset class updated' : `Added "${name}"`, 'success');
            await render(container, ctx);
          } catch (err) {
            errEl.textContent = err.message || 'Failed to save asset class';
            errEl.classList.remove('hidden');
          }
        });
      },
    });
  }

  async function openEarmarkModal({ asset, assetCode, existing, initialAccountId = '' }, container, ctx) {
    const isEdit = Boolean(existing);
    const targetPortfolioId = existing?.portfolioId || activePortfolioId;
    let portfolioClasses = targetPortfolioId === activePortfolioId
      ? (evalData?.classes || [])
      : await api.listPortfolioAssetClasses(targetPortfolioId).catch(() => []);

    const initMode = existing?.mode || 'percent';
    const initAccountId = existing ? (existing.accountId || '') : (initialAccountId || '');
    const initCcy = (existing?.currencyCode || asset?.quoteCurrency || evalData?.baseCurrency || 'USD').toUpperCase();
    const currencies = getTrackedCurrencies(lastRenderCtx?.fxRates, initCcy);

    const assetAccounts = Array.isArray(asset?.accounts) ? asset.accounts : [];
    const totalUnitsDecimal = decimalToPlainString(asset?.totalUnitsDecimal || '0');
    const existingSlice = isEdit
      ? (asset?.earmarks || []).find((e) => e.earmarkId === existing.id)
      : null;

    // Exact BigInt capacity calculation for either a specific account (Stage 1) or the remaining unmarked pool (Stage 2)
    function computeScopeCap(selectedAccountId) {
      const selAccId = String(selectedAccountId || '').trim();
      const acc = selAccId ? assetAccounts.find((a) => a.accountId === selAccId) : null;
      const allEarmarks = Array.isArray(asset?.earmarks) ? asset.earmarks : [];
      const otherEarmarks = allEarmarks.filter((e) => !(isEdit && e.earmarkId === existing.id));

      // Compute other Stage 1 total (excluding existing slice if it was Stage 1)
      let otherStage1Total = '0';
      for (const a of assetAccounts) {
        otherStage1Total = addDecimalsExact(otherStage1Total, a.earmarkedUnitsDecimal || '0');
      }
      if (isEdit && existingSlice && existingSlice.accountId) {
        otherStage1Total = maxDecimalsExact('0', subDecimalsExact(otherStage1Total, existingSlice.effectiveUnitsDecimal || '0'));
      }

      // Other Stage 2 earmarks (percent sum & fixed units sum)
      let otherStage2PctSum = '0';
      let otherStage2FixedUnits = '0';
      for (const e of otherEarmarks) {
        if ((e.accountId || '') !== '') continue;
        if (e.mode === 'percent') {
          otherStage2PctSum = addDecimalsExact(otherStage2PctSum, e.amountDecimal || '0');
        } else {
          otherStage2FixedUnits = addDecimalsExact(
            otherStage2FixedUnits,
            e.requestedUnitsDecimal || e.effectiveUnitsDecimal || '0'
          );
        }
      }

      let scopeTotalUnits = '0';
      let availUnits = '0';
      let otherPctSum = '0';
      let otherFixedUnits = '0';
      let scopeLabel = 'All Accounts (Unmarked Pool)';
      const hasStage2Fixed = decimalSign(otherStage2FixedUnits) > 0;
      let stage2Headroom = '0';

      if (selAccId) {
        scopeLabel = acc ? acc.accountName : (existing?.accountName || selAccId);
        scopeTotalUnits = decimalToPlainString(acc?.unitsDecimal || '0');
        for (const e of otherEarmarks) {
          if ((e.accountId || '') !== selAccId) continue;
          if (e.mode === 'percent') {
            otherPctSum = addDecimalsExact(otherPctSum, e.amountDecimal || '0');
          } else {
            otherFixedUnits = addDecimalsExact(
              otherFixedUnits,
              e.requestedUnitsDecimal || e.effectiveUnitsDecimal || '0'
            );
          }
        }
        const sameAccEdit = Boolean(isEdit && existingSlice && (existingSlice.accountId || '') === selAccId);
        const accAvailUnits = addDecimalsExact(
          acc?.unmarkedUnitsDecimal || '0',
          sameAccEdit ? (existingSlice.effectiveUnitsDecimal || '0') : '0'
        );

        // Also enforce Stage 2 fixed-earmark pool headroom so Stage 1 cannot starve existing Stage 2 fixed earmarks
        const poolRemBeforeThis = maxDecimalsExact('0', subDecimalsExact(totalUnitsDecimal, otherStage1Total));
        stage2Headroom = accAvailUnits;
        if (hasStage2Fixed) {
          const pctRem = subDecimalsExact('100', otherStage2PctSum);
          if (decimalSign(pctRem) <= 0) {
            stage2Headroom = '0';
          } else {
            const minPoolNeeded = divCeilDecimalsExact(
              mulDecimalsExact(otherStage2FixedUnits, '100'),
              pctRem,
              24
            );
            stage2Headroom = maxDecimalsExact('0', subDecimalsExact(poolRemBeforeThis, minPoolNeeded));
          }
        }
        availUnits = minDecimalsExact(accAvailUnits, stage2Headroom);
      } else {
        // Stage 2 pool = totalUnits - otherStage1Total; re-evaluate existing Stage 2 percent earmarks against this exact pool
        scopeTotalUnits = maxDecimalsExact('0', subDecimalsExact(totalUnitsDecimal, otherStage1Total));
        otherPctSum = otherStage2PctSum;
        otherFixedUnits = otherStage2FixedUnits;
        const otherStage2PctUnits = decimalSign(scopeTotalUnits) > 0 && decimalSign(otherStage2PctSum) > 0
          ? divCeilDecimalsExact(mulDecimalsExact(scopeTotalUnits, otherStage2PctSum), '100', 24)
          : '0';
        const otherStage2Claimed = addDecimalsExact(otherStage2FixedUnits, otherStage2PctUnits);
        availUnits = maxDecimalsExact('0', subDecimalsExact(scopeTotalUnits, otherStage2Claimed));
      }

      const pctRemainingFromPct = maxDecimalsExact('0', subDecimalsExact('100', otherPctSum));
      let availPct;
      if (decimalSign(scopeTotalUnits) <= 0) {
        availPct = pctRemainingFromPct;
      } else if (decimalSign(otherFixedUnits) <= 0 && (!selAccId || !hasStage2Fixed)) {
        // Pure percent earmarks with no fixed constraints: exact 100 - otherPctSum avoids odd-cent 2dp rounding (e.g. 50% + 50% = 100% on 649,089.51)
        availPct = pctRemainingFromPct;
      } else {
        availPct = minDecimalsExact(
          pctRemainingFromPct,
          pctOfDecimalsExact(availUnits, scopeTotalUnits, 2)
        );
      }

      return {
        selAccId,
        scopeLabel,
        scopeTotalUnits,
        availUnits,
        availPct,
        otherPctSum,
        otherFixedUnits,
        hasStage2Fixed,
        stage2Headroom,
      };
    }

    const modalIsCash = isCashAssetKind(asset?.assetKind);
    function renderCapSummaryInner(cap) {
      const scopeTag = cap.selAccId
        ? `<span class="alloc-earmark-summary-item"><span>ACCOUNT:</span> <strong>${escapeHtml(cap.scopeLabel)}</strong></span>`
        : `<span class="alloc-earmark-summary-item"><span>SCOPE:</span> <strong>All Accounts Pool</strong></span>`;
      const totalStr = formatAssetQuantity(cap.scopeTotalUnits, asset?.assetKind, assetCode);
      const availStr = formatAssetQuantity(cap.availUnits, asset?.assetKind, assetCode);
      const availLabel = modalIsCash ? `${availStr} ${assetCode}` : `${availStr} units`;
      return `
        ${scopeTag}
        <span class="alloc-earmark-summary-item"><span>TOTAL:</span> <strong>${escapeHtml(totalStr)} ${escapeHtml(assetCode)}</strong></span>
        <span class="alloc-earmark-summary-item"><span>AVAILABLE TO EARMARK:</span> <strong>${escapeHtml(formatDecimalPct(cap.availPct, { dp: 2 }))}</strong> <span>(${escapeHtml(availLabel)})</span></span>
      `;
    }

    const initCap = computeScopeCap(initAccountId);
    const poolCap = computeScopeCap('');
    const capSummaryHtml = asset
      ? `<div class="alloc-earmark-summary alloc-cap-hint tabular-num" id="earmark-cap-hint" data-testid="earmark-cap-hint">${renderCapSummaryInner(initCap)}</div>`
      : '';

    const modalEarmarkedAccIds = new Set(
      (Array.isArray(asset?.earmarks) ? asset.earmarks : []).map((e) => e.accountId).filter(Boolean)
    );
    const selectableAccounts = assetAccounts.filter(
      (acc) =>
        acc.accountId === initAccountId ||
        decimalSign(acc.unitsDecimal) !== 0 ||
        decimalSign(acc.earmarkedUnitsDecimal) !== 0 ||
        modalEarmarkedAccIds.has(acc.accountId) ||
        Boolean(acc.overEarmarked)
    );

    const poolAvailStr = formatAssetQuantity(poolCap.availUnits, asset?.assetKind, assetCode);
    const accountOptionsHtml = [
      `<option value="" ${initAccountId === '' ? 'selected' : ''}>All Accounts (Unmarked Pool) — ${escapeHtml(poolAvailStr)} avail.</option>`,
      ...selectableAccounts.map((acc) => {
        const accCap = computeScopeCap(acc.accountId);
        const availStr = formatAssetQuantity(accCap.availUnits, asset?.assetKind, assetCode);
        return `<option value="${escapeAttr(acc.accountId)}" ${acc.accountId === initAccountId ? 'selected' : ''}>${escapeHtml(acc.accountName)} (${escapeHtml(acc.budgetName)}) — ${escapeHtml(availStr)} avail.</option>`;
      }),
      ...(initAccountId && !selectableAccounts.some((acc) => acc.accountId === initAccountId)
        ? [`<option value="${escapeAttr(initAccountId)}" selected>${escapeHtml(existing?.accountName || initAccountId)}</option>`]
        : []),
    ].join('');

    openModal({
      title: isEdit ? `Edit Earmark · ${assetCode}` : `Earmark ${assetCode}`,
      width: 'md',
      testId: 'alloc-earmark-modal',
      bodyHtml: `
        <form id="alloc-earmark-form" class="modal-form" novalidate>
          ${capSummaryHtml}
          <div class="alloc-modal-grid">
            <div class="field alloc-field-full">
              <label class="field-label" for="earmark-account-select">ACCOUNT</label>
              <select id="earmark-account-select" class="select" data-testid="earmark-account-select">
                ${accountOptionsHtml}
              </select>
            </div>
            <div class="field">
              <label class="field-label" for="earmark-portfolio-select">PORTFOLIO</label>
              <select id="earmark-portfolio-select" class="select" ${isEdit ? 'disabled' : ''} data-testid="earmark-portfolio-select">
                ${portfolios.map((p) => `<option value="${escapeAttr(p.id)}" ${p.id === targetPortfolioId ? 'selected' : ''}>${escapeHtml(p.name)}</option>`).join('')}
              </select>
            </div>
            <div class="field">
              <label class="field-label" for="earmark-class-select">ASSET CLASS</label>
              <select id="earmark-class-select" class="select" data-testid="earmark-class-select">
                ${portfolioClasses.length > 0
                  ? portfolioClasses.map((c) => `<option value="${escapeAttr(c.id)}" ${c.id === existing?.assetClassId ? 'selected' : ''}>${escapeHtml(c.name)}</option>`).join('')
                  : '<option value="">No asset classes in portfolio</option>'}
              </select>
            </div>
            <div class="field">
              <label class="field-label" for="earmark-mode-select">EARMARK MODE</label>
              <select id="earmark-mode-select" class="select" data-testid="earmark-mode-select">
                <option value="percent" ${initMode === 'percent' ? 'selected' : ''}>Percent (%)</option>
                <option value="fixed_units" ${initMode === 'fixed_units' ? 'selected' : ''}>Fixed Units (up to 24 decimals)</option>
                <option value="fixed_value" ${initMode === 'fixed_value' ? 'selected' : ''}>Fixed Value</option>
              </select>
            </div>
            <div class="field">
              <label class="field-label" for="earmark-amount-input" id="earmark-amount-label">
                ${initMode === 'percent' ? 'PERCENT (%)' : (initMode === 'fixed_units' ? 'UNITS' : 'FIXED VALUE')}
              </label>
              <input
                id="earmark-amount-input"
                type="text"
                inputmode="decimal"
                class="input mono-num"
                placeholder="${initMode === 'percent' ? 'e.g. 50' : (initMode === 'fixed_units' ? 'e.g. 0.5' : 'e.g. 10000')}"
                value="${escapeAttr(existing ? decimalToPlainString(existing.amountDecimal) : (initMode === 'percent' && decimalSign(initCap.availPct) > 0 ? initCap.availPct : ''))}"
                required
                data-testid="earmark-amount-input"
              />
            </div>
            <div class="field ${initMode === 'fixed_value' ? '' : 'hidden'}" id="earmark-ccy-field">
              <label class="field-label" for="earmark-ccy-select">VALUE CURRENCY</label>
              <select id="earmark-ccy-select" class="select mono-text" data-testid="earmark-ccy-select">
                ${currencies.map((c) => `<option value="${escapeAttr(c)}" ${c === initCcy ? 'selected' : ''}>${escapeHtml(c)}</option>`).join('')}
              </select>
            </div>
            <div class="field ${initMode === 'fixed_value' ? '' : 'alloc-field-full'}" id="earmark-formula-field">
              <label class="field-label" for="earmark-formula-input">WITHIN-CLASS TARGET % FORMULA (OPT.)</label>
              <input
                id="earmark-formula-input"
                type="text"
                class="input mono-text"
                placeholder="Blank = Auto-split"
                value="${escapeAttr(existing?.withinClassFormula || '')}"
                data-testid="earmark-formula-input"
              />
            </div>
          </div>
          <div class="inline-error hidden" id="earmark-form-error" data-testid="earmark-form-error"></div>
        </form>
      `,
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-modal-cancel data-testid="earmark-cancel-btn">Cancel</button>
        <button type="submit" form="alloc-earmark-form" class="btn btn-primary" data-testid="earmark-save-btn">${isEdit ? 'Save Earmark' : 'Save Earmark'}</button>
      `,
      onMount: (modalEl, close) => {
        const form = modalEl.querySelector('#alloc-earmark-form');
        const capHintEl = modalEl.querySelector('#earmark-cap-hint');
        const accountSelect = modalEl.querySelector('#earmark-account-select');
        const portSelect = modalEl.querySelector('#earmark-portfolio-select');
        const classSelect = modalEl.querySelector('#earmark-class-select');
        const modeSelect = modalEl.querySelector('#earmark-mode-select');
        const amountLabel = modalEl.querySelector('#earmark-amount-label');
        const amountInput = modalEl.querySelector('#earmark-amount-input');
        const ccyField = modalEl.querySelector('#earmark-ccy-field');
        const formulaField = modalEl.querySelector('#earmark-formula-field');
        const ccySelect = modalEl.querySelector('#earmark-ccy-select');
        const formulaInput = modalEl.querySelector('#earmark-formula-input');
        const errEl = modalEl.querySelector('#earmark-form-error');
        let amountTouched = isEdit;
        let currentCap = initCap;
        amountInput?.focus();

        amountInput?.addEventListener('input', () => {
          amountTouched = true;
        });

        function refreshScopeCap({ updateDefaultAmount = false } = {}) {
          currentCap = computeScopeCap(accountSelect?.value || '');
          if (capHintEl) {
            capHintEl.innerHTML = renderCapSummaryInner(currentCap);
          }
          if (updateDefaultAmount && !amountTouched && modeSelect?.value === 'percent' && amountInput) {
            amountInput.value = decimalSign(currentCap.availPct) > 0 ? currentCap.availPct : '';
          }
          errEl.classList.add('hidden');
        }

        accountSelect?.addEventListener('change', () => {
          refreshScopeCap({ updateDefaultAmount: true });
        });

        portSelect?.addEventListener('change', async () => {
          const pid = portSelect.value;
          const list = await api.listPortfolioAssetClasses(pid).catch(() => []);
          portfolioClasses = Array.isArray(list) ? list : [];
          classSelect.innerHTML = portfolioClasses.length > 0
            ? portfolioClasses.map((c) => `<option value="${escapeAttr(c.id)}">${escapeHtml(c.name)}</option>`).join('')
            : '<option value="">No asset classes in portfolio</option>';
        });

        modeSelect?.addEventListener('change', () => {
          const m = modeSelect.value;
          amountLabel.textContent = m === 'percent' ? 'PERCENT (%)' : (m === 'fixed_units' ? 'UNITS' : 'FIXED VALUE');
          ccyField.classList.toggle('hidden', m !== 'fixed_value');
          formulaField?.classList.toggle('alloc-field-full', m !== 'fixed_value');
          refreshScopeCap({ updateDefaultAmount: false });
        });

        form?.addEventListener('submit', async (e) => {
          e.preventDefault();
          errEl.classList.add('hidden');
          const pid = portSelect?.value || targetPortfolioId;
          const cid = classSelect?.value || '';
          const selectedAccountId = accountSelect?.value || '';
          const mode = modeSelect?.value || 'percent';
          const amountDecimal = (amountInput?.value || '').trim().replace(/,/g, '');
          const cap = computeScopeCap(selectedAccountId);

          if (!cid) {
            errEl.textContent = 'Select an asset class first';
            errEl.classList.remove('hidden');
            return;
          }
          if (!isValidUnsignedDecimalInput(amountDecimal, 24) || decimalSign(amountDecimal) <= 0) {
            errEl.textContent = 'Amount must be a positive number (up to 24 decimals)';
            errEl.classList.remove('hidden');
            return;
          }
          if (mode === 'percent' && cmpDecimalsExact(amountDecimal, '100') > 0) {
            errEl.textContent = 'Percent cannot exceed 100%';
            errEl.classList.remove('hidden');
            return;
          }
          if (asset && mode === 'percent') {
            // Exact division-free BigInt cross-multiplication validation (zero 2dp floor false rejections)
            const totalPct = addDecimalsExact(amountDecimal, cap.otherPctSum);
            const pctOver100 = cmpDecimalsExact(totalPct, '100') > 0;
            let unitsOverCap = false;
            if (decimalSign(cap.scopeTotalUnits) > 0) {
              const scopeTimes100 = mulDecimalsExact(cap.scopeTotalUnits, '100');
              const totalClaimedTimes100 = addDecimalsExact(
                mulDecimalsExact(totalPct, cap.scopeTotalUnits),
                mulDecimalsExact(cap.otherFixedUnits, '100')
              );
              if (cmpDecimalsExact(totalClaimedTimes100, scopeTimes100) > 0) {
                unitsOverCap = true;
              } else if (cap.selAccId && cap.hasStage2Fixed) {
                // Stage 1 must also respect Stage 2 fixed-earmark pool headroom
                const reqTimes100 = mulDecimalsExact(amountDecimal, cap.scopeTotalUnits);
                const headroomTimes100 = mulDecimalsExact(cap.stage2Headroom, '100');
                if (cmpDecimalsExact(reqTimes100, headroomTimes100) > 0) {
                  unitsOverCap = true;
                }
              }
            }
            if (pctOver100 || unitsOverCap) {
              errEl.textContent = `Exceeds available unmarked balance (${formatDecimalPct(cap.availPct, { dp: 2 })} remaining)`;
              errEl.classList.remove('hidden');
              return;
            }
          }
          if (asset && mode === 'fixed_units' && decimalSign(cap.scopeTotalUnits) > 0 && cmpDecimalsExact(amountDecimal, cap.availUnits) > 0) {
            errEl.textContent = `Exceeds available unmarked units (${formatCryptoUnits(cap.availUnits, 24)} remaining)`;
            errEl.classList.remove('hidden');
            return;
          }

          try {
            await api.savePortfolioEarmark({
              id: existing?.id || '',
              portfolioId: pid,
              assetClassId: cid,
              assetCode,
              accountId: selectedAccountId,
              mode,
              amountDecimal,
              currencyCode: mode === 'fixed_value' ? (ccySelect?.value || initCcy) : '',
              withinClassFormula: (formulaInput?.value || '').trim(),
            });
            close();
            showToast(`Saved earmark for ${assetCode}`, 'success');
            await render(container, ctx);
          } catch (err) {
            errEl.textContent = err.message || 'Failed to save earmark';
            errEl.classList.remove('hidden');
          }
        });
      },
    });
  }

  function openPriorityModal(cls, assetCode, container, ctx) {
    const scopeCode = (assetCode || '').toUpperCase();
    const assetObj = scopeCode
      ? (cls.assets || []).find((a) => (a.assetCode || '').toUpperCase() === scopeCode)
      : null;
    const rawExisting = (scopeCode && Array.isArray(assetObj?.accountPriorities) && assetObj.accountPriorities.length > 0
      ? assetObj.accountPriorities
      : (cls.accountPriorities || [])
    ).filter((p) => (p.assetCode || '').toUpperCase() === scopeCode);
    const existing = [...rawExisting].sort((a, b) => a.priorityOrder - b.priorityOrder);

    let orderedIds = existing.map((p) => p.accountId);
    const accMap = new Map(globalAccounts.map((a) => [a.id, a]));

    openModal({
      title: scopeCode
        ? `Tax-Location Priority · ${scopeCode} (${cls.name})`
        : `Tax-Location Priority · ${cls.name}`,
      width: 'md',
      testId: 'alloc-priority-modal',
      bodyHtml: `
        <div class="modal-form">
          <div class="micro-hint">BUY directs purchases to #1 (highest priority) first. SELL draws from lowest-priority or unprioritized accounts first.</div>
          <div class="alloc-prio-list" id="alloc-prio-list" data-testid="alloc-prio-list"></div>
          <div class="alloc-prio-add-row">
            <select id="priority-add-account-select" class="select select-sm" data-testid="priority-add-account-select">
              <option value="">Select account to add…</option>
            </select>
            <button type="button" class="btn btn-secondary btn-sm" id="priority-add-btn" data-testid="priority-add-btn">+ Add</button>
          </div>
          <div class="inline-error hidden" id="priority-form-error" data-testid="priority-form-error"></div>
        </div>
      `,
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-modal-cancel data-testid="priority-cancel-btn">Cancel</button>
        <button type="button" class="btn btn-primary" id="priority-save-btn" data-testid="priority-save-btn">Save Priority</button>
      `,
      onMount: (modalEl, close) => {
        const listEl = modalEl.querySelector('#alloc-prio-list');
        const addSelect = modalEl.querySelector('#priority-add-account-select');
        const addBtn = modalEl.querySelector('#priority-add-btn');
        const saveBtn = modalEl.querySelector('#priority-save-btn');
        const errEl = modalEl.querySelector('#priority-form-error');

        function syncAvailableAccounts() {
          if (!addSelect) return;
          const remaining = globalAccounts.filter((a) => !orderedIds.includes(a.id));
          addSelect.innerHTML = [
            `<option value="">${remaining.length > 0 ? 'Select account to add…' : 'All accounts prioritized'}</option>`,
            ...remaining.map((a) => `<option value="${escapeAttr(a.id)}">${escapeHtml(a.name)} (${escapeHtml(a.budgetName)})</option>`),
          ].join('');
          addSelect.value = '';
          addSelect.disabled = remaining.length === 0;
          if (addBtn) addBtn.disabled = remaining.length === 0;
        }

        function renderList() {
          syncAvailableAccounts();
          if (orderedIds.length === 0) {
            listEl.innerHTML = `<div class="mono-meta" style="padding: 8px 0;">No preferred accounts configured yet.</div>`;
            return;
          }
          listEl.innerHTML = orderedIds.map((aid, idx) => {
            const acc = accMap.get(aid);
            const label = acc ? `${acc.name} (${acc.budgetName})` : aid;
            return `
              <div class="alloc-prio-item" data-testid="alloc-prio-item-${idx}">
                <span class="hbar-index">${idx + 1}</span>
                <span class="alloc-prio-item-name">${escapeHtml(label)}</span>
                <div class="tx-row-actions">
                  <button type="button" class="micro-icon-btn" data-prio-up="${idx}" ${idx === 0 ? 'disabled' : ''} aria-label="Move up">↑</button>
                  <button type="button" class="micro-icon-btn" data-prio-down="${idx}" ${idx === orderedIds.length - 1 ? 'disabled' : ''} aria-label="Move down">↓</button>
                  <button type="button" class="micro-icon-btn micro-icon-danger" data-prio-del="${idx}" aria-label="Remove">×</button>
                </div>
              </div>
            `;
          }).join('');

          listEl.querySelectorAll('[data-prio-up]').forEach((b) => {
            b.addEventListener('click', () => {
              const i = Number(b.getAttribute('data-prio-up'));
              if (i > 0) {
                [orderedIds[i - 1], orderedIds[i]] = [orderedIds[i], orderedIds[i - 1]];
                renderList();
              }
            });
          });
          listEl.querySelectorAll('[data-prio-down]').forEach((b) => {
            b.addEventListener('click', () => {
              const i = Number(b.getAttribute('data-prio-down'));
              if (i < orderedIds.length - 1) {
                [orderedIds[i + 1], orderedIds[i]] = [orderedIds[i], orderedIds[i + 1]];
                renderList();
              }
            });
          });
          listEl.querySelectorAll('[data-prio-del]').forEach((b) => {
            b.addEventListener('click', () => {
              const i = Number(b.getAttribute('data-prio-del'));
              orderedIds.splice(i, 1);
              renderList();
            });
          });
        }

        renderList();

        addBtn?.addEventListener('click', () => {
          const aid = addSelect?.value || '';
          if (!aid) return;
          if (orderedIds.includes(aid)) {
            errEl.textContent = 'Account is already in the priority list';
            errEl.classList.remove('hidden');
            return;
          }
          errEl.classList.add('hidden');
          orderedIds.push(aid);
          renderList();
        });

        saveBtn?.addEventListener('click', async () => {
          try {
            await api.setPortfolioAccountPriorities({
              portfolioId: activePortfolioId,
              assetClassId: cls.id,
              assetCode: scopeCode,
              accountIds: orderedIds,
            });
            close();
            showToast('Tax-location priorities saved', 'success');
            await render(container, ctx);
          } catch (err) {
            errEl.textContent = err.message || 'Failed to save priorities';
            errEl.classList.remove('hidden');
          }
        });
      },
    });
  }

  return { render };
}

function buildAllocationVisualHtml(classes, totalNum, baseCcy, baseDP, split) {
  const hasHoldings = totalNum > 0;
  const barClasses = classes.filter((c) => {
    const pct = hasHoldings ? decimalToNum(c.actualPctDecimal) : decimalToNum(c.targetPctDecimal);
    return pct > 0;
  });

  let xCursor = 0;
  const segmentsSvg = barClasses.map((cls) => {
    const pct = hasHoldings ? decimalToNum(cls.actualPctDecimal) : decimalToNum(cls.targetPctDecimal);
    const w = Math.max(0.5, pct);
    const seg = `<rect x="${xCursor.toFixed(2)}%" y="0" width="${w.toFixed(2)}%" height="30" fill="${themeChartColor(cls.color)}" opacity="${hasHoldings ? '1' : '0.45'}"><title>${escapeHtml(cls.name)}: ${pct.toFixed(1)}%</title></rect>`;
    xCursor += w;
    return seg;
  }).join('');

  const legendHtml = barClasses.map((cls) => {
    const pct = hasHoldings ? decimalToNum(cls.actualPctDecimal) : decimalToNum(cls.targetPctDecimal);
    return `
      <span class="alloc-bar-legend-item">
        <span class="ccy-dot ccy-dot-sm" style="background: ${themeChartColor(cls.color)};"></span>
        <span>${escapeHtml(cls.name)}</span>
        <strong class="tabular-num">${pct.toFixed(1)}%</strong>
      </span>
    `;
  }).join('');

  const compRowsHtml = classes.map((cls) => {
    const curPct = Math.max(0, Math.min(100, decimalToNum(cls.actualPctDecimal)));
    const tgtPct = Math.max(0, Math.min(100, decimalToNum(cls.targetPctDecimal)));
    return `
      <div class="alloc-comp-row">
        <div class="alloc-comp-label">
          <span class="ccy-dot ccy-dot-sm" style="background: ${themeChartColor(cls.color)};"></span>
          <span class="alloc-comp-name" title="${escapeAttr(cls.name)}">${escapeHtml(cls.name)}</span>
          <span class="kind-badge kind-badge-${normalizeAssetKind(cls.assetKind)}">${assetKindLabel(cls.assetKind)}</span>
        </div>
        <div class="alloc-comp-bars">
          <div class="alloc-comp-track">
            <div class="alloc-comp-fill" style="width: ${curPct.toFixed(2)}%; background: ${themeChartColor(cls.color)};"></div>
            <div class="alloc-target-marker" style="left: ${tgtPct.toFixed(2)}%;" title="Target ${tgtPct.toFixed(1)}%"></div>
          </div>
        </div>
        <div class="alloc-comp-vals tabular-num">
          <strong>${curPct.toFixed(1)}%</strong> <span class="text-muted">/ ${tgtPct.toFixed(1)}%</span>
        </div>
      </div>
    `;
  }).join('');

  return `
    <div class="alloc-visual-wrap">
      <div class="alloc-stacked-frame">
        <svg class="alloc-stacked-svg" data-testid="alloc-stacked-svg" viewBox="0 0 100 30" preserveAspectRatio="none" role="img" aria-label="Portfolio allocation bar">
          ${segmentsSvg || '<rect class="alloc-stacked-empty-rect" x="0" y="0" width="100%" height="30" fill="var(--border-light)" />'}
        </svg>
      </div>
      ${!hasHoldings ? '<div class="alloc-stacked-empty-caption" data-testid="alloc-stacked-empty-label"><span>Showing target weights (no earmarked holdings yet)</span></div>' : ''}
      <div class="alloc-bar-legend" data-testid="alloc-bar-legend">${legendHtml}</div>
      <div class="alloc-kind-split" data-testid="alloc-kind-summary">
        <div class="alloc-kind-card alloc-kind-fixed">
          <div class="alloc-kind-top">
            <span class="kind-badge kind-badge-fixed">FIXED</span>
            <span class="mono-meta">Target ${split.fixedTargetPct.toFixed(1)}%</span>
          </div>
          <div class="alloc-kind-metrics tabular-num">
            <strong>${escapeHtml(formatDecimalMoney(split.fixedValDecimal, baseCcy, baseDP))}</strong>
            <span class="alloc-kind-pct">${split.fixedPct.toFixed(1)}%</span>
          </div>
        </div>
        <div class="alloc-kind-card alloc-kind-variable">
          <div class="alloc-kind-top">
            <span class="kind-badge kind-badge-variable">VARIABLE</span>
            <span class="mono-meta">Target ${split.varTargetPct.toFixed(1)}%</span>
          </div>
          <div class="alloc-kind-metrics tabular-num">
            <strong>${escapeHtml(formatDecimalMoney(split.varValDecimal, baseCcy, baseDP))}</strong>
            <span class="alloc-kind-pct">${split.varPct.toFixed(1)}%</span>
          </div>
        </div>
      </div>
      ${classes.length > 0 ? `
        <div class="alloc-comp-legend">
          <span class="micro-label">CURRENT VS TARGET</span>
          <span class="mono-meta">Red marker = Target %</span>
        </div>
        <div class="alloc-comp-list">${compRowsHtml}</div>
      ` : ''}
    </div>
  `;
}
