/**
 * Investment Asset Allocation & Rebalancing Planner (`allocation_view.js`).
 * Rendered inside the "Asset Allocation" tab of 03 Analytics.
 * Features:
 * - 4-cell Swiss KPI strip (Total Portfolio, Fixed vs Variable, Target Sum, Largest Drift)
 * - Hand-crafted Swiss SVG stacked portfolio allocation bar + Fixed/Variable breakdown + Current % vs Target %
 * - Flexible Formula-Based Target Allocation (`age` variable, min/max/clamp, equal remainder auto-split)
 *   + quick 1-click age presets (`110 − Age`, `100 − Age`, `120 − Age`, `Clear Formulas`)
 *   + Rebalance Action Plan (SELL / MOVE paired moves + INVEST CASH deployment)
 * - Investment Account Holdings Manager: multi-currency manual value OR Units × Unit Price auto-calculation
 *   OR "Sync 100% of Account Balance", with Ledger Balance vs Holdings Market Value per account.
 */

import { api } from './api.js';
import { formatScaledUnits, formatMinorToBase } from './assets_view.js';
import {
  escapeHtml,
  escapeAttr,
  formatMoney,
  parseMoneyToMilliunits,
  accountTypeLabel,
} from './format.js';
import { openModal, confirmDialog, showToast, CURRENCY_CODES, getTrackedCurrencies } from './ui.js';
import { getMascotSrc } from './theme.js';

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

const AGE_RULES = [
  { value: 'custom', label: 'Custom / Manual %', base: 0 },
  { value: 'formula', label: 'Formula (age + Auto-Split)', base: 0 },
  { value: '110-age', label: '110 − Age (Equities)', base: 110 },
  { value: '100-age', label: '100 − Age (Conservative)', base: 100 },
  { value: '120-age', label: '120 − Age (Growth)', base: 120 },
];

function minorToMilli(minor, decimalPlaces = 2) {
  const dp = typeof decimalPlaces === 'number' && decimalPlaces >= 0 ? decimalPlaces : 2;
  const scale = Math.pow(10, dp);
  return Math.round((Number(minor || 0) / scale) * 1000);
}

function formatMinor(minor, currencyCode, decimalPlaces = 2, opts = {}) {
  const dp = typeof decimalPlaces === 'number' && decimalPlaces >= 0 ? decimalPlaces : 2;
  const milli = minorToMilli(minor, dp);
  if (dp === 0) {
    const num = Math.round(Number(minor || 0));
    const neg = num < 0;
    const absStr = Math.abs(num).toLocaleString('en-US');
    const sign = neg ? '−' : (opts.showPlus && num > 0 ? '+' : '');
    if (opts.showCode === false) return `${sign}${absStr}`;
    return `${sign}${(currencyCode || 'JPY').toUpperCase()} ${absStr}`;
  }
  return formatMoney(milli, currencyCode, opts);
}

function currencyDP(ccy) {
  const code = (ccy || '').toUpperCase();
  if (code === 'JPY' || code === 'KRW' || code === 'VND') return 0;
  return 2;
}

function parseToMinor(raw, dp = 2) {
  const milli = parseMoneyToMilliunits(raw);
  if (milli === null) return null;
  const scale = Math.pow(10, dp);
  return Math.round((milli / 1000) * scale);
}

function minorToInputString(minor, dp = 2) {
  const n = Number(minor || 0);
  if (dp === 0) return String(Math.round(n));
  return (n / Math.pow(10, dp)).toFixed(dp);
}

function parseUnits(raw) {
  const cleaned = String(raw ?? '').replace(/[\s,]/g, '').trim();
  if (cleaned === '') return 0;
  if (!/^\d+(?:\.\d+)?$/.test(cleaned)) return null;
  const n = Number.parseFloat(cleaned);
  return Number.isFinite(n) && n >= 0 ? n : null;
}

function formatUnits(u) {
  const n = Number(u || 0);
  if (!Number.isFinite(n) || n <= 0) return '—';
  return n.toLocaleString('en-US', { maximumFractionDigits: 6 });
}

function unitsToInputString(u) {
  const n = Number(u || 0);
  if (!Number.isFinite(n) || n <= 0) return '';
  return String(Number(n.toFixed(6)));
}

const VALUATION_MODES = [
  { value: 'manual', label: 'Manual' },
  { value: 'live_ticker', label: 'Live Ticker' },
  { value: 'price_plugin', label: 'Price Plugin' },
  { value: 'account_balance', label: 'Account Balance' },
  { value: 'category_available', label: 'Budget Category Available' },
];

function holdingValuationMode(h) {
  const m = String(h?.valuationMode || '').trim().toLowerCase();
  if (m) return m;
  return h?.useAccountBalance ? 'account_balance' : 'manual';
}

function parsePriceToMicros(raw) {
  const cleaned = String(raw ?? '').replace(/[\s,]/g, '').trim();
  if (cleaned === '') return 0;
  if (!/^\d+(?:\.\d{1,6})?$/.test(cleaned)) return null;
  const n = Number.parseFloat(cleaned);
  if (!Number.isFinite(n) || n < 0) return null;
  return Math.round(n * 1_000_000);
}

function microsToInputString(micros, fallbackMinor = 0, dp = 2) {
  const m = Number(micros || 0);
  if (Number.isFinite(m) && m > 0) {
    const val = m / 1_000_000;
    const s = val.toFixed(6).replace(/0+$/, '');
    const parts = s.split('.');
    if (parts.length === 1) return `${parts[0]}.${'0'.repeat(Math.min(dp, 2))}`;
    const frac = parts[1].length < dp ? parts[1].padEnd(dp, '0') : parts[1];
    return dp === 0 && !parts[1] ? parts[0] : `${parts[0]}.${frac}`;
  }
  if (fallbackMinor > 0) return minorToInputString(fallbackMinor, dp);
  return '';
}

function formatUnitPrice(h, hCcy, hDP) {
  const micros = Number(h?.unitPriceMicros || 0);
  if (Number.isFinite(micros) && micros > 0) {
    const major = micros / 1_000_000;
    const minFrac = Math.max(0, Math.min(hDP, 2));
    const formatted = major.toLocaleString('en-US', {
      minimumFractionDigits: minFrac,
      maximumFractionDigits: 6,
    });
    return `${(hCcy || 'USD').toUpperCase()} ${formatted}`;
  }
  if (Number(h?.unitPriceMinor || 0) > 0) {
    return formatMinor(h.unitPriceMinor, hCcy, hDP);
  }
  return '—';
}

function formatShortTimestamp(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  return d.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function bpsToPctStr(bps) {
  const v = Number(bps || 0) / 100;
  return `${v.toFixed(1)}%`;
}

function bpsToSignedPctStr(bps) {
  const v = Number(bps || 0) / 100;
  if (Math.abs(v) < 0.05) return '0.0%';
  return `${v > 0 ? '+' : '−'}${Math.abs(v).toFixed(1)}%`;
}

const ALLOC_PALETTE_INDEX = new Map(
  CLASS_COLORS.map((hex, idx) => [hex.toLowerCase(), idx])
);

function safeHexColor(c) {
  const s = String(c || '').trim();
  return /^#[0-9A-Fa-f]{6}$/.test(s) ? s : '#52525B';
}

function themeChartColor(c) {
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

/**
 * Safe recursive-descent target formula evaluator (no dynamic code execution).
 * Matches backend `EvaluateTargetFormula(formula, age)`:
 * Supports `+ - * / ( )`, unary `+/-`, numbers, case-insensitive `age`,
 * and functions `min(a,b)`, `max(a,b)`, `clamp(x,lo,hi)`.
 * Returns `{ ok: true, bps }` clamped to `[0, 10000]` or `{ ok: false, error }`.
 */
function evaluateTargetFormulaJS(formula, age) {
  const src = String(formula || '').trim();
  if (!src) return { ok: true, bps: 0, empty: true };
  if (src.length > 256) return { ok: false, error: 'Formula too long' };

  const tokens = [];
  let i = 0;
  while (i < src.length) {
    const ch = src[i];
    if (/\s/.test(ch)) { i += 1; continue; }
    if ('+-*/(),'.includes(ch)) {
      tokens.push({ type: 'op', val: ch });
      i += 1;
      continue;
    }
    if (/[0-9.]/.test(ch)) {
      let start = i;
      let dots = 0;
      while (i < src.length && /[0-9.]/.test(src[i])) {
        if (src[i] === '.') dots += 1;
        i += 1;
      }
      const raw = src.slice(start, i);
      const num = Number(raw);
      if (dots > 1 || raw === '.' || !Number.isFinite(num)) {
        return { ok: false, error: `Invalid number "${raw}"` };
      }
      tokens.push({ type: 'num', val: num });
      continue;
    }
    if (/[A-Za-z_]/.test(ch)) {
      let start = i;
      while (i < src.length && /[A-Za-z0-9_]/.test(src[i])) i += 1;
      tokens.push({ type: 'ident', val: src.slice(start, i).toLowerCase() });
      continue;
    }
    return { ok: false, error: `Unexpected character "${ch}"` };
  }

  let pos = 0;
  let depth = 0;
  const peek = () => tokens[pos] || null;
  const consume = () => { const t = tokens[pos]; pos += 1; return t; };

  function parseExpr() {
    depth += 1;
    if (depth > 32) throw new Error('Expression nested too deeply');
    let left = parseTerm();
    while (peek() && peek().type === 'op' && (peek().val === '+' || peek().val === '-')) {
      const op = consume().val;
      const right = parseTerm();
      left = op === '+' ? left + right : left - right;
    }
    depth -= 1;
    return left;
  }

  function parseTerm() {
    let left = parseUnary();
    while (peek() && peek().type === 'op' && (peek().val === '*' || peek().val === '/')) {
      const op = consume().val;
      const right = parseUnary();
      if (op === '/') {
        if (Math.abs(right) < 1e-12) throw new Error('Division by zero');
        left /= right;
      } else {
        left *= right;
      }
    }
    return left;
  }

  function parseUnary() {
    if (peek() && peek().type === 'op' && (peek().val === '+' || peek().val === '-')) {
      const op = consume().val;
      const v = parseUnary();
      return op === '-' ? -v : v;
    }
    return parsePrimary();
  }

  function parsePrimary() {
    const t = peek();
    if (!t) throw new Error('Unexpected end of formula');
    if (t.type === 'num') {
      consume();
      return t.val;
    }
    if (t.type === 'op' && t.val === '(') {
      consume();
      const val = parseExpr();
      const close = consume();
      if (!close || close.type !== 'op' || close.val !== ')') {
        throw new Error('Missing closing ")"');
      }
      return val;
    }
    if (t.type === 'ident') {
      consume();
      if (t.val === 'age') {
        if (peek() && peek().type === 'op' && peek().val === '(') {
          throw new Error('"age" is a variable, not a function');
        }
        return Number.isFinite(Number(age)) ? Number(age) : 0;
      }
      if (t.val === 'min' || t.val === 'max' || t.val === 'clamp') {
        const open = consume();
        if (!open || open.type !== 'op' || open.val !== '(') {
          throw new Error(`Expected "(" after ${t.val}`);
        }
        const args = [];
        args.push(parseExpr());
        while (peek() && peek().type === 'op' && peek().val === ',') {
          consume();
          args.push(parseExpr());
        }
        const close = consume();
        if (!close || close.type !== 'op' || close.val !== ')') {
          throw new Error(`Missing ")" in ${t.val}()`);
        }
        if (t.val === 'min') {
          if (args.length !== 2) throw new Error('min() expects 2 arguments');
          return Math.min(args[0], args[1]);
        }
        if (t.val === 'max') {
          if (args.length !== 2) throw new Error('max() expects 2 arguments');
          return Math.max(args[0], args[1]);
        }
        if (args.length !== 3) throw new Error('clamp() expects 3 arguments');
        const lo = Math.min(args[1], args[2]);
        const hi = Math.max(args[1], args[2]);
        return Math.max(lo, Math.min(hi, args[0]));
      }
      throw new Error(`Unknown identifier "${t.val}"`);
    }
    throw new Error(`Unexpected token "${t.val}"`);
  }

  try {
    const val = parseExpr();
    if (pos < tokens.length) {
      return { ok: false, error: `Unexpected "${tokens[pos].val}"` };
    }
    if (!Number.isFinite(val)) {
      return { ok: false, error: 'Invalid numeric result' };
    }
    const clamped = Math.max(0, Math.min(100, val));
    return { ok: true, bps: Math.round(clamped * 100), empty: false };
  } catch (err) {
    return { ok: false, error: err.message || 'Invalid formula' };
  }
}

/**
 * Resolves live target bps per asset class from draft formulas + age (with equal remainder
 * auto-split across blank-formula classes) OR manual `draftTargets` when no formula is active.
 */
function resolveDraftTargets(classes, age, draftFormulas, draftTargets, ageRule) {
  const hasAnyFormula = ageRule === 'formula' || classes.some(
    (c) => String(draftFormulas?.get(c.id) || '').trim() !== ''
  );

  const resolved = new Map(); // id -> { bps, isAutoSplit, error }
  let sumBps = 0;
  let hasErrors = false;

  if (!hasAnyFormula) {
    for (const cls of classes) {
      const bps = Number(draftTargets?.get(cls.id) ?? cls.targetPctBps ?? 0);
      resolved.set(cls.id, { bps, isAutoSplit: false, error: '' });
      sumBps += bps;
    }
    return { hasAnyFormula: false, resolved, sumBps, hasErrors: false };
  }

  let sumFormulaBps = 0;
  const blankClasses = [];
  for (const cls of classes) {
    const f = String(draftFormulas?.get(cls.id) || '').trim();
    if (!f) {
      blankClasses.push(cls);
      continue;
    }
    const res = evaluateTargetFormulaJS(f, age);
    if (!res.ok) {
      hasErrors = true;
      resolved.set(cls.id, { bps: 0, isAutoSplit: false, error: res.error });
    } else {
      resolved.set(cls.id, { bps: res.bps, isAutoSplit: false, error: '' });
      sumFormulaBps += res.bps;
    }
  }

  const remaining = Math.max(0, 10000 - sumFormulaBps);
  if (blankClasses.length > 0) {
    const baseShare = Math.floor(remaining / blankClasses.length);
    const rem = remaining % blankClasses.length;
    blankClasses.forEach((cls, idx) => {
      const share = baseShare + (idx < rem ? 1 : 0);
      resolved.set(cls.id, { bps: share, isAutoSplit: true, error: '' });
    });
    sumBps = sumFormulaBps + remaining;
  } else {
    sumBps = sumFormulaBps;
  }

  return { hasAnyFormula: true, resolved, sumBps, hasErrors };
}

const MAX_NEW_CASH_MINOR = 100_000_000_000_000; // 1e14 minor units ($1T in cents), safely inside Number.MAX_SAFE_INTEGER

function roundHalfAwayFromZero(x) {
  return x < 0 ? -Math.round(-x) : Math.round(x);
}

/**
 * Exact client-side mirror of backend `computeTargetAndDeltas` + `computeGreedyRebalanceActions`
 * so typing into `#alloc-new-cash-input` updates projected totals, deltas, and rebalance actions
 * instantaneously (0ms, zero SQLite round-trips) with exact integer parity.
 */
function applyNewCashClientSide(baseData, newCashMinor) {
  const rawCash = Math.round(Number(newCashMinor || 0));
  const cash = Number.isFinite(rawCash) ? Math.max(0, Math.min(MAX_NEW_CASH_MINOR, rawCash)) : 0;
  const totalBaseMinor = Number(baseData.totalBaseMinor || 0);
  const projectedBaseMinor = totalBaseMinor + cash;
  const targetSumBps = Number(baseData.targetSumBps || 0);
  const classes = (baseData.classes || []).map((c) => ({ ...c }));

  if (classes.length > 0) {
    let sumTargets = 0;
    const candidates = [];
    for (let i = 0; i < classes.length; i += 1) {
      const bps = Number(classes[i].targetPctBps || 0);
      // Split quotient/remainder before multiplying by bps to avoid float64 intermediate overflow.
      const q = Math.trunc(projectedBaseMinor / 10000);
      const r = projectedBaseMinor - q * 10000;
      const exact = q * bps + (r * bps) / 10000;
      const rounded = roundHalfAwayFromZero(exact);
      classes[i].targetBaseMinor = rounded;
      sumTargets += rounded;
      if (bps > 0) {
        candidates.push({ idx: i, frac: exact - rounded, bps });
      }
    }

    if (targetSumBps === 10000 && candidates.length > 0 && sumTargets !== projectedBaseMinor) {
      let rem = projectedBaseMinor - sumTargets;
      const step = rem > 0 ? 1 : -1;
      rem = Math.min(Math.abs(rem), candidates.length * 2);
      candidates.sort((a, b) => {
        if (step > 0) {
          if (a.frac !== b.frac) return b.frac - a.frac;
        } else if (a.frac !== b.frac) {
          return a.frac - b.frac;
        }
        if (a.bps !== b.bps) return b.bps - a.bps;
        return a.idx - b.idx;
      });
      for (let k = 0; k < rem; k += 1) {
        const c = candidates[k % candidates.length];
        classes[c.idx].targetBaseMinor += step;
      }
    }

    for (let i = 0; i < classes.length; i += 1) {
      classes[i].deltaBaseMinor = classes[i].targetBaseMinor - Number(classes[i].currentBaseMinor || 0);
    }
  }

  const sellers = [];
  const buyers = [];
  for (const c of classes) {
    if (c.deltaBaseMinor < 0) {
      sellers.push({ id: c.id, name: c.name, sortOrder: Number(c.sortOrder || 0), rem: -c.deltaBaseMinor });
    } else if (c.deltaBaseMinor > 0) {
      buyers.push({ id: c.id, name: c.name, sortOrder: Number(c.sortOrder || 0), rem: c.deltaBaseMinor });
    }
  }
  const sortLegs = (xs) => {
    xs.sort((a, b) => {
      if (a.rem !== b.rem) return b.rem - a.rem;
      if (a.sortOrder !== b.sortOrder) return a.sortOrder - b.sortOrder;
      return a.id < b.id ? -1 : (a.id > b.id ? 1 : 0);
    });
  };
  sortLegs(sellers);
  sortLegs(buyers);

  const actions = [];
  let si = 0;
  let bi = 0;
  while (si < sellers.length && bi < buyers.length) {
    const take = Math.min(sellers[si].rem, buyers[bi].rem);
    if (take > 0) {
      actions.push({
        fromClassId: sellers[si].id,
        fromClassName: sellers[si].name,
        toClassId: buyers[bi].id,
        toClassName: buyers[bi].name,
        amountBaseMinor: take,
      });
      sellers[si].rem -= take;
      buyers[bi].rem -= take;
    }
    if (sellers[si].rem === 0) si += 1;
    if (buyers[bi].rem === 0) bi += 1;
  }

  let cashRem = cash;
  while (bi < buyers.length && cashRem > 0) {
    const take = Math.min(buyers[bi].rem, cashRem);
    if (take > 0) {
      actions.push({
        fromClassId: '__new_cash__',
        fromClassName: 'New Cash',
        toClassId: buyers[bi].id,
        toClassName: buyers[bi].name,
        amountBaseMinor: take,
      });
      buyers[bi].rem -= take;
      cashRem -= take;
    }
    if (buyers[bi].rem === 0) bi += 1;
  }

  return {
    ...baseData,
    newCashMinor: cash,
    projectedBaseMinor,
    classes,
    actions,
  };
}

export function createAllocationViewController() {
  let newCashInputStr = '';
  let showOnBudgetAccounts = false;
  let editingHoldingForm = null; // { accountId, holding: null | Holding, defaultMode?: string, draft?: object }
  let draftAge = null;
  let draftAgeRule = null;
  let draftTargets = null; // Map<classId, bps>
  let draftFormulas = null; // Map<classId, string>
  let priceFetchers = [];
  let categoryGroups = [];
  let refreshingPrices = false;
  let lastBudgetId = '';
  let lastLoadedData = null;
  let lastRenderCtx = null;
  let newCashDebounce = null;
  let localSeq = 0;

  async function render(container, ctx, { preserveDrafts = false } = {}) {
    lastRenderCtx = ctx;
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    const { budget } = ctx;
    if (!budget) return;

    if (lastBudgetId !== budget.id) {
      lastBudgetId = budget.id;
      lastLoadedData = null;
      newCashInputStr = '';
      editingHoldingForm = null;
      draftAge = null;
      draftAgeRule = null;
      draftTargets = null;
      draftFormulas = null;
      priceFetchers = [];
      categoryGroups = [];
    }

    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const baseDP = currencyDP(baseCcy);
    const parsedCash = newCashInputStr.trim() ? parseToMinor(newCashInputStr, baseDP) : 0;
    const newCashMinor = parsedCash !== null && parsedCash > 0 && parsedCash <= MAX_NEW_CASH_MINOR ? parsedCash : 0;

    const alreadyMounted = Boolean(container.querySelector('[data-testid="allocation-view"]'));
    if (!alreadyMounted) {
      container.innerHTML = `<div class="view-loading">Loading portfolio allocation…</div>`;
    }

    let data;
    try {
      const [allocData, fetchersList, groupsList] = await Promise.all([
        api.getAssetAllocation(budget.id, newCashMinor),
        api.listPriceFetchers(budget.id).catch(() => []),
        api.listCategoryGroups(budget.id).catch(() => []),
      ]);
      data = allocData;
      priceFetchers = Array.isArray(fetchersList) ? fetchersList : [];
      categoryGroups = Array.isArray(groupsList) ? groupsList : [];
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load asset allocation')}</div>`;
      return;
    }

    if (stale()) return;
    lastLoadedData = data;

    if (!preserveDrafts || draftTargets === null || draftFormulas === null) {
      draftAge = Number(data?.userAge || 0);
      draftAgeRule = data?.ageRule || 'custom';
      draftTargets = new Map();
      draftFormulas = new Map();
      for (const cls of data?.classes || []) {
        draftTargets.set(cls.id, Number(cls.targetPctBps || 0));
        draftFormulas.set(cls.id, String(cls.targetFormula || ''));
      }
    } else {
      for (const cls of data?.classes || []) {
        if (!draftTargets.has(cls.id)) {
          draftTargets.set(cls.id, Number(cls.targetPctBps || 0));
        }
        if (!draftFormulas.has(cls.id)) {
          draftFormulas.set(cls.id, String(cls.targetFormula || ''));
        }
      }
    }

    draw(container, data, ctx);
  }

  function draw(container, data, ctx) {
    const viewRoot = document.getElementById('view-root');
    const prevScrollTop = viewRoot ? viewRoot.scrollTop : 0;

    const baseCcy = (data.baseCurrency || ctx.budget?.currencyCode || 'USD').toUpperCase();
    const baseDP = typeof data.baseDecimalPlaces === 'number' ? data.baseDecimalPlaces : currencyDP(baseCcy);
    const classes = Array.isArray(data.classes) ? data.classes : [];
    const actions = Array.isArray(data.actions) ? data.actions : [];
    const accounts = Array.isArray(data.accounts) ? data.accounts : [];
    const totalHoldings = classes.reduce((n, c) => n + (Array.isArray(c.holdings) ? c.holdings.length : 0), 0);

    const draftEval = resolveDraftTargets(classes, draftAge || 0, draftFormulas, draftTargets, draftAgeRule);
    const draftSumBps = draftEval.sumBps;
    const targetSumOk = draftSumBps === 10000 && !draftEval.hasErrors;

    // Fixed vs Variable summary split
    let fixedBaseMinor = 0;
    let variableBaseMinor = 0;
    let fixedTargetBps = 0;
    let variableTargetBps = 0;
    for (const cls of classes) {
      const tBps = draftEval.resolved.get(cls.id)?.bps ?? Number(cls.targetPctBps || 0);
      if (normalizeAssetKind(cls.assetKind) === 'fixed') {
        fixedBaseMinor += Number(cls.currentBaseMinor || 0);
        fixedTargetBps += tBps;
      } else {
        variableBaseMinor += Number(cls.currentBaseMinor || 0);
        variableTargetBps += tBps;
      }
    }
    const totalBase = Number(data.totalBaseMinor || 0);
    const fixedPctBps = typeof data.fixedPctBps === 'number'
      ? data.fixedPctBps
      : (totalBase > 0 ? Math.round((fixedBaseMinor / totalBase) * 10000) : 0);
    const variablePctBps = typeof data.variablePctBps === 'number'
      ? data.variablePctBps
      : (totalBase > 0 ? Math.max(0, 10000 - fixedPctBps) : 0);
    if (typeof data.fixedBaseMinor === 'number') fixedBaseMinor = data.fixedBaseMinor;
    if (typeof data.variableBaseMinor === 'number') variableBaseMinor = data.variableBaseMinor;

    // Largest drift class
    let maxDriftClass = null;
    for (const cls of classes) {
      if (!maxDriftClass || Math.abs(cls.driftPctBps || 0) > Math.abs(maxDriftClass.driftPctBps || 0)) {
        maxDriftClass = cls;
      }
    }

    // Sort accounts: Off-Budget / Investment first, then On-Budget
    const offBudgetAccounts = accounts.filter((a) => !a.onBudget);
    const onBudgetAccounts = accounts.filter((a) => a.onBudget);
    const onBudgetWithHoldings = onBudgetAccounts.filter((a) => (a.holdings || []).length > 0);
    const visibleAccounts = [
      ...offBudgetAccounts,
      ...(showOnBudgetAccounts ? onBudgetAccounts : onBudgetWithHoldings),
    ];

    if (editingHoldingForm && !visibleAccounts.some((a) => a.id === editingHoldingForm.accountId)) {
      const target = accounts.find((a) => a.id === editingHoldingForm.accountId);
      if (target) visibleAccounts.push(target);
    }

    const ageRuleOpts = AGE_RULES.map(
      (r) => `<option value="${escapeAttr(r.value)}" ${draftAgeRule === r.value ? 'selected' : ''}>${escapeHtml(r.label)}</option>`
    ).join('');

    const targetRowsHtml = classes.map((cls) => {
      const color = themeChartColor(cls.color);
      const kind = normalizeAssetKind(cls.assetKind);
      const formulaVal = String(draftFormulas?.get(cls.id) ?? cls.targetFormula ?? '');
      const evalEntry = draftEval.resolved.get(cls.id) || { bps: Number(cls.targetPctBps || 0), isAutoSplit: false, error: '' };
      const errText = evalEntry.error || cls.formulaError || '';
      const draftPctStr = (evalEntry.bps / 100).toFixed(1);
      const driftBps = Number(cls.driftPctBps || 0);
      const deltaMinor = Number(cls.deltaBaseMinor || 0);
      const deltaTag = deltaMinor > 0
        ? `<span class="alloc-delta alloc-delta-buy tabular-num">BUY ${escapeHtml(formatMinor(deltaMinor, baseCcy, baseDP, { showPlus: true }))}</span>`
        : (deltaMinor < 0
            ? `<span class="alloc-delta alloc-delta-sell tabular-num">SELL ${escapeHtml(formatMinor(deltaMinor, baseCcy, baseDP))}</span>`
            : `<span class="alloc-delta alloc-delta-even">ON TARGET</span>`);

      return `
        <tr class="alloc-class-row" data-class-id="${escapeAttr(cls.id)}" data-testid="alloc-class-row-${escapeAttr(cls.id)}">
          <td class="alloc-col-name">
            <div class="alloc-class-name-cell">
              <div class="alloc-class-line-top">
                <span class="ccy-dot" style="background: ${color};" aria-hidden="true"></span>
                <span class="alloc-class-title" title="${escapeAttr(cls.name)}">${escapeHtml(cls.name)}</span>
              </div>
              <div class="alloc-class-line-meta">
                <span class="kind-badge kind-badge-${kind}" data-testid="alloc-class-kind-${escapeAttr(cls.id)}">${assetKindLabel(kind)}</span>
                <span class="mono-meta">(${(cls.holdings || []).length})</span>
                <div class="alloc-class-actions">
                  <button type="button" class="micro-icon-btn" data-edit-class="${escapeAttr(cls.id)}" data-testid="alloc-edit-class-${escapeAttr(cls.id)}">Edit</button>
                  <button type="button" class="micro-icon-btn micro-icon-danger" data-delete-class="${escapeAttr(cls.id)}" data-class-name="${escapeAttr(cls.name)}" data-testid="alloc-delete-class-${escapeAttr(cls.id)}">Del</button>
                </div>
              </div>
            </div>
          </td>
          <td class="col-num tabular-num">${escapeHtml(formatMinor(cls.currentBaseMinor, baseCcy, baseDP))}</td>
          <td class="col-num tabular-num">${escapeHtml(bpsToPctStr(cls.currentPctBps))}</td>
          <td class="alloc-col-formula">
            <div class="alloc-formula-wrap">
              <input
                type="text"
                class="input input-sm mono-text alloc-formula-input ${errText ? 'input-invalid' : ''}"
                placeholder="Auto-split"
                value="${escapeAttr(formulaVal)}"
                data-formula-input="${escapeAttr(cls.id)}"
                data-testid="alloc-formula-input-${escapeAttr(cls.id)}"
                aria-label="Target formula for ${escapeAttr(cls.name)}"
              />
              <div class="alloc-formula-err ${errText ? '' : 'hidden'}" data-formula-err="${escapeAttr(cls.id)}" data-testid="alloc-formula-err-${escapeAttr(cls.id)}">${escapeHtml(errText)}</div>
            </div>
          </td>
          <td class="col-num alloc-col-target">
            <div class="alloc-target-cell" data-target-cell="${escapeAttr(cls.id)}">
              <div class="alloc-target-input-wrap ${draftEval.hasAnyFormula ? 'hidden' : ''}" data-manual-wrap="${escapeAttr(cls.id)}">
                <input
                  type="text"
                  inputmode="decimal"
                  class="input input-sm mono-num alloc-target-input"
                  value="${escapeAttr(draftPctStr)}"
                  data-target-input="${escapeAttr(cls.id)}"
                  data-testid="alloc-target-input-${escapeAttr(cls.id)}"
                  aria-label="Target percent for ${escapeAttr(cls.name)}"
                />
                <span class="mono-meta">%</span>
              </div>
              <div class="alloc-target-eval tabular-num ${draftEval.hasAnyFormula ? '' : 'hidden'}" data-eval-wrap="${escapeAttr(cls.id)}" data-testid="alloc-target-eval-${escapeAttr(cls.id)}">
                ${evalEntry.isAutoSplit ? '<span class="alloc-auto-pill">Auto</span> ' : ''}${errText ? '<span class="text-red">ERR</span>' : escapeHtml(bpsToPctStr(evalEntry.bps))}
              </div>
            </div>
          </td>
          <td class="col-num tabular-num ${Math.abs(driftBps) >= 500 ? 'text-red' : (driftBps === 0 ? 'text-muted' : 'text-ink')}">
            ${escapeHtml(bpsToSignedPctStr(driftBps))}
          </td>
          <td class="col-num">${deltaTag}</td>
        </tr>
      `;
    }).join('');

    // Rebalance Action Plan (paired SELL/MOVE + __new_cash__ INVEST CASH)
    const buyDeltas = classes.filter((c) => (c.deltaBaseMinor || 0) > 0);
    const sellDeltas = classes.filter((c) => (c.deltaBaseMinor || 0) < 0);
    const trimmedCashStr = newCashInputStr.trim();
    const parsedCash = trimmedCashStr ? parseToMinor(trimmedCashStr, baseDP) : 0;
    const newCashInvalid = trimmedCashStr !== '' && (parsedCash === null || parsedCash < 0 || parsedCash > MAX_NEW_CASH_MINOR);
    const newCashMinor = !newCashInvalid && parsedCash > 0 ? parsedCash : 0;

    let planHtml = '';
    if (data.totalBaseMinor === 0 && newCashMinor === 0) {
      planHtml = `<div class="chart-empty">Add investment holdings below (or enter New Cash to Invest) to generate a rebalancing action plan.</div>`;
    } else if (actions.length === 0 && buyDeltas.length === 0 && sellDeltas.length === 0) {
      planHtml = `<div class="inline-success" data-testid="alloc-balanced-notice">Portfolio is on target — no rebalancing moves required.</div>`;
    } else {
      const actionRowsHtml = actions.map((act, idx) => {
        const fromId = act.fromClassId ?? act.fromClassID ?? '';
        const isNewCash = fromId === '__new_cash__';
        if (isNewCash) {
          return `
            <div class="rebal-action-row rebal-action-cash" data-testid="rebal-action-${idx}">
              <span class="hbar-index">${String(idx + 1).padStart(2, '0')}</span>
              <span class="swiss-pill swiss-pill-emerald">INVEST CASH</span>
              <span class="rebal-desc">
                Invest <strong class="tabular-num">${escapeHtml(formatMinor(act.amountBaseMinor, baseCcy, baseDP))}</strong>
                new cash into <strong>${escapeHtml(act.toClassName)}</strong>
              </span>
            </div>
          `;
        }
        return `
          <div class="rebal-action-row" data-testid="rebal-action-${idx}">
            <span class="hbar-index">${String(idx + 1).padStart(2, '0')}</span>
            <span class="swiss-pill swiss-pill-red">SELL / MOVE</span>
            <span class="rebal-desc">
              Move <strong class="tabular-num">${escapeHtml(formatMinor(act.amountBaseMinor, baseCcy, baseDP))}</strong>
              from <strong>${escapeHtml(act.fromClassName)}</strong> → <strong>${escapeHtml(act.toClassName)}</strong>
            </span>
          </div>
        `;
      }).join('');

      const pairedToSum = new Map();
      for (const act of actions) {
        const toId = act.toClassId ?? act.toClassID;
        pairedToSum.set(toId, (pairedToSum.get(toId) || 0) + (act.amountBaseMinor || 0));
      }
      const cashBuysHtml = newCashMinor > 0
        ? buyDeltas
            .map((cls) => ({
              cls,
              remBuy: (cls.deltaBaseMinor || 0) - (pairedToSum.get(cls.id) || 0),
            }))
            .filter((x) => x.remBuy > 0)
            .map((x, idx) => `
              <div class="rebal-action-row rebal-action-cash" data-testid="rebal-cash-buy-${idx}">
                <span class="hbar-index">${String(actions.length + idx + 1).padStart(2, '0')}</span>
                <span class="swiss-pill swiss-pill-emerald">INVEST CASH</span>
                <span class="rebal-desc">
                  Buy <strong class="tabular-num">${escapeHtml(formatMinor(x.remBuy, baseCcy, baseDP))}</strong>
                  of <strong>${escapeHtml(x.cls.name)}</strong> with new cash
                </span>
              </div>
            `).join('')
        : '';

      planHtml = `<div class="rebal-action-list">${actionRowsHtml}${cashBuysHtml}</div>`;
    }

    // Warnings banner (e.g. double-counting On-Budget account + Budget Category Cash)
    const warnings = Array.isArray(data.warnings) ? data.warnings : [];
    const warningsHtml = warnings.length > 0
      ? `
        <div class="alloc-warnings-banner" data-testid="alloc-warnings-banner" role="alert">
          <span class="swiss-pill swiss-pill-red">WARNING</span>
          <div class="alloc-warnings-list">
            ${warnings.map((w) => `<div>${escapeHtml(w)}</div>`).join('')}
          </div>
        </div>
      `
      : '';

    // Unlinked / Budget Category Cash Reserves Card
    const seenUnlinked = new Set();
    const unlinkedHoldings = [
      ...(Array.isArray(data.unlinkedHoldings) ? data.unlinkedHoldings : []),
      ...classes.flatMap((c) => (c.holdings || []).filter((h) => h.valuationMode === 'category_available')),
    ].filter((h) => {
      if (!h?.id || seenUnlinked.has(h.id)) return false;
      seenUnlinked.add(h.id);
      return true;
    });
    const unlinkedCardHtml = (unlinkedHoldings.length > 0 || (editingHoldingForm && editingHoldingForm.accountId === ''))
      ? renderUnlinkedCardHtml(unlinkedHoldings, classes, baseCcy, baseDP)
      : '';

    // Account Holdings Cards
    const accountCardsHtml = visibleAccounts.length > 0
      ? visibleAccounts.map((acc) => renderAccountCardHtml(acc, classes, baseCcy, baseDP)).join('')
      : `
        <div class="empty-inline-box">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
          <div>
            <div class="empty-inline-title">No Off-Budget / Investment accounts yet</div>
            <div class="empty-inline-desc">Add an Investment/Tracking account from the sidebar (e.g. IBKR, CPF OA, SRS), or toggle <strong>Show On-Budget Accounts</strong> to assign cash reserves.</div>
          </div>
        </div>
      `;

    container.innerHTML = `
      <div class="alloc-page" data-testid="allocation-view">
        ${warningsHtml}
        <!-- 4-Cell KPI Strip -->
        <section class="kpi-strip kpi-strip-4" data-testid="alloc-kpi-strip">
          <div class="kpi-cell kpi-cell-hero">
            <div class="kpi-label">TOTAL PORTFOLIO (${escapeHtml(baseCcy)})</div>
            <div class="kpi-value tabular-num" data-testid="alloc-total-portfolio">
              ${escapeHtml(formatMinor(data.totalBaseMinor, baseCcy, baseDP))}
            </div>
            <div class="kpi-sub"><span data-testid="alloc-class-count">${classes.length}</span> asset class${classes.length === 1 ? '' : 'es'} · ${totalHoldings} holding${totalHoldings === 1 ? '' : 's'}</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">FIXED VS VARIABLE</div>
            <div class="kpi-value tabular-num" data-testid="alloc-fixed-variable-split">
              ${escapeHtml(bpsToPctStr(fixedPctBps))} <span class="kpi-split-sep">/</span> ${escapeHtml(bpsToPctStr(variablePctBps))}
            </div>
            <div class="kpi-sub tabular-num">Fixed ${escapeHtml(formatMinor(fixedBaseMinor, baseCcy, baseDP))} · Var ${escapeHtml(formatMinor(variableBaseMinor, baseCcy, baseDP))}</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">TARGET ALLOCATION SUM</div>
            <div class="kpi-value tabular-num ${targetSumOk ? 'kpi-value-emerald' : 'kpi-value-red'}" data-testid="alloc-target-sum">
              ${escapeHtml(bpsToPctStr(draftSumBps))}
            </div>
            <div class="kpi-sub" id="alloc-target-sum-sub">${draftEval.hasErrors ? 'Fix invalid formula syntax' : (targetSumOk ? 'Exact 100.0% target' : 'Targets must sum to 100.0%')}</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">LARGEST DRIFT</div>
            <div class="kpi-value tabular-num ${maxDriftClass && Math.abs(maxDriftClass.driftPctBps || 0) >= 500 ? 'kpi-value-red' : 'kpi-value-ink'}" data-testid="alloc-largest-drift">
              ${maxDriftClass ? escapeHtml(bpsToSignedPctStr(maxDriftClass.driftPctBps)) : '0.0%'}
            </div>
            <div class="kpi-sub">${maxDriftClass ? escapeHtml(maxDriftClass.name) : '—'}</div>
          </div>
        </section>

        <!-- SVG Allocation Visual: Stacked Bar + Fixed/Variable Split + Current vs Target Comparison -->
        <section class="panel-card" data-testid="alloc-svg-card">
          <div class="panel-header">
            <div>
              <h2 class="panel-title">Portfolio Composition · Current vs Target</h2>
            </div>
            <div class="panel-header-actions">
              <span class="mono-meta">${escapeHtml(baseCcy)}</span>
            </div>
          </div>
          <div class="panel-body">
            ${buildAllocationVisualHtml(classes, data.totalBaseMinor, baseCcy, baseDP, {
              fixedBaseMinor,
              variableBaseMinor,
              fixedPctBps,
              variablePctBps,
              fixedTargetBps,
              variableTargetBps,
            })}
          </div>
        </section>

        <!-- Target & Formula-Based Rebalancing Planner -->
        <section class="panel-card" data-testid="alloc-planner-card">
          <div class="panel-header">
            <div>
              <h2 class="panel-title">Asset Classes, Targets &amp; Rebalancing</h2>
            </div>
            <button type="button" class="btn btn-secondary btn-sm" id="alloc-add-class-btn" data-open-add-class data-testid="alloc-add-class-btn">+ Add Asset Class</button>
          </div>
          <div class="panel-body alloc-planner-body">
            <div class="alloc-controls-bar">
              <div class="alloc-ctrl-field">
                <label class="field-label" for="alloc-age-input">VARIABLE · AGE</label>
                <div class="alloc-age-var-box">
                  <span class="alloc-var-prefix">age =</span>
                  <input
                    id="alloc-age-input"
                    type="number"
                    min="0"
                    max="120"
                    class="input input-sm mono-num alloc-age-input"
                    placeholder="35"
                    value="${draftAge > 0 ? escapeAttr(String(draftAge)) : ''}"
                    data-testid="alloc-age-input"
                  />
                </div>
              </div>
              <div class="alloc-ctrl-field">
                <label class="field-label" for="alloc-age-rule">MODE / RULE</label>
                <select id="alloc-age-rule" class="select select-sm alloc-rule-select" data-testid="alloc-age-rule">
                  ${ageRuleOpts}
                </select>
              </div>
              <div class="alloc-ctrl-field">
                <label class="field-label" for="alloc-new-cash-input">NEW CASH TO INVEST (${escapeHtml(baseCcy)})</label>
                <input
                  id="alloc-new-cash-input"
                  type="text"
                  inputmode="decimal"
                  class="input input-sm mono-num alloc-cash-input ${newCashInvalid ? 'input-invalid' : ''}"
                  placeholder="0.00"
                  value="${escapeAttr(newCashInputStr)}"
                  data-testid="alloc-new-cash-input"
                />
              </div>
              <div class="alloc-ctrl-spacer"></div>
              <button
                type="button"
                class="btn btn-primary btn-sm"
                id="alloc-save-targets-btn"
                data-testid="alloc-save-targets-btn"
              >Save Targets</button>
            </div>

            <div class="alloc-presets-bar">
              <span class="micro-label">QUICK FORMULAS</span>
              <div class="alloc-preset-btns">
                <button type="button" class="btn btn-ghost btn-xs mono-text" data-formula-preset="110-age" data-testid="alloc-preset-110">110 − Age</button>
                <button type="button" class="btn btn-ghost btn-xs mono-text" data-formula-preset="100-age" data-testid="alloc-preset-100">100 − Age</button>
                <button type="button" class="btn btn-ghost btn-xs mono-text" data-formula-preset="120-age" data-testid="alloc-preset-120">120 − Age</button>
                <button type="button" class="btn btn-ghost btn-xs" data-formula-preset="clear" data-testid="alloc-preset-clear">Clear Formulas</button>
              </div>
              <span class="micro-hint alloc-formula-hint">Use <code>age</code>, <code>+ − * /</code>, <code>min/max/clamp</code>, or <code>0</code> · Leave blank to auto-split remainder equally</span>
            </div>

            <div class="alloc-table-wrap">
              <table class="swiss-table alloc-targets-table" data-testid="alloc-targets-table">
                <thead>
                  <tr>
                    <th class="alloc-col-name">ASSET CLASS</th>
                    <th class="col-num">CURRENT (${escapeHtml(baseCcy)})</th>
                    <th class="col-num">CURRENT %</th>
                    <th class="alloc-col-formula">TARGET FORMULA</th>
                    <th class="col-num alloc-col-target">TARGET %</th>
                    <th class="col-num">DRIFT</th>
                    <th class="col-num">REBALANCE DELTA</th>
                  </tr>
                </thead>
                <tbody>
                  ${targetRowsHtml}
                </tbody>
              </table>
            </div>

            <div class="rebal-plan-box" data-testid="alloc-rebalance-plan">
              <div class="micro-label">RECOMMENDED REBALANCE ACTIONS</div>
              ${planHtml}
            </div>
          </div>
        </section>

        <!-- Investment Account Holdings Manager -->
        <section class="panel-card" data-testid="alloc-accounts-card">
          <div class="panel-header">
            <div>
              <h2 class="panel-title">Investment Accounts &amp; Holdings</h2>
            </div>
            <div class="panel-header-actions">
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                id="alloc-add-cat-cash-btn"
                data-testid="alloc-add-cat-cash-btn"
              >+ Budget Category Cash</button>
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                id="alloc-refresh-prices-btn"
                data-testid="alloc-refresh-prices-btn"
                ${refreshingPrices ? 'disabled' : ''}
              >${refreshingPrices ? 'Refreshing…' : '↻ Refresh Prices'}</button>
              ${onBudgetAccounts.length > 0 ? `
                <label class="checkbox-label alloc-toggle-onbudget">
                  <input type="checkbox" id="alloc-show-onbudget" ${showOnBudgetAccounts ? 'checked' : ''} data-testid="alloc-show-onbudget" />
                  <span>Show On-Budget Accounts (${onBudgetAccounts.length})</span>
                </label>
              ` : ''}
            </div>
          </div>
          <div class="panel-body alloc-accounts-grid">
            ${unlinkedCardHtml}
            ${accountCardsHtml}
          </div>
        </section>

        <!-- Position-Driven Allocation & Category Links (Schema v18) -->
        <section class="panel-card" data-testid="alloc-positions-card">
          <div class="panel-header">
            <h2 class="panel-title">Positions &amp; Category Links</h2>
            <span class="mono-meta">${(ctx.positions || []).filter((p) => !p.hidden && p.inAllocation).length} OF ${(ctx.positions || []).filter((p) => !p.hidden).length} IN ALLOCATION</span>
          </div>
          <div class="panel-body">
            <table class="swiss-table alloc-positions-table" data-testid="alloc-positions-table">
              <thead>
                <tr>
                  <th class="col-select">INCL</th>
                  <th>ACCOUNT</th>
                  <th>ASSET</th>
                  <th class="col-num">UNITS</th>
                  <th class="col-num">VALUE (${escapeHtml(baseCcy)})</th>
                  <th>ASSET CLASS</th>
                </tr>
              </thead>
              <tbody>
                ${(ctx.positions || []).filter((p) => !p.hidden).map((p) => {
                  const overrideId = p.assetClassOverrideId || '';
                  const inheritedCls = classes.find((c) => c.id === p.effectiveAssetClassId);
                  const defaultLabel = inheritedCls ? `${inheritedCls.name} (Default)` : 'Default';
                  return `
                    <tr data-testid="alloc-pos-row-${escapeAttr(p.id)}">
                      <td class="col-select">
                        <input
                          type="checkbox"
                          class="tx-select-cb"
                          data-pos-alloc-toggle="${escapeAttr(p.id)}"
                          data-testid="alloc-pos-toggle-${escapeAttr(p.id)}"
                          aria-label="Include ${escapeAttr(p.accountName)} ${escapeAttr(p.assetCode)} in allocation"
                          ${p.inAllocation ? 'checked' : ''}
                        />
                      </td>
                      <td>${escapeHtml(p.accountName)}</td>
                      <td>
                        <button type="button" class="link-btn mono-text" data-jump-asset="${escapeAttr(p.assetId)}" data-testid="alloc-pos-asset-${escapeAttr(p.assetCode)}">${escapeHtml(p.assetCode)}</button>
                      </td>
                      <td class="col-num tabular-num">${escapeHtml(formatScaledUnits(p.quantityScaled, p.precision))}</td>
                      <td class="col-num tabular-num">${escapeHtml(formatMinorToBase(p.marketValueBaseMinor, baseCcy))}</td>
                      <td>
                        <select class="select select-xs" data-pos-class-select="${escapeAttr(p.id)}" data-testid="alloc-pos-class-${escapeAttr(p.id)}" aria-label="Asset class for ${escapeAttr(p.assetCode)}">
                          <option value="">${escapeHtml(defaultLabel)}</option>
                          ${classes.map((c) => `<option value="${escapeAttr(c.id)}" ${overrideId === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`).join('')}
                        </select>
                      </td>
                    </tr>
                  `;
                }).join('') || '<tr><td colspan="6" class="table-empty-cell">No active positions.</td></tr>'}
              </tbody>
            </table>

            <div class="alloc-cat-links-bar" data-testid="alloc-cat-links-section">
              <div class="micro-label">LINK BUDGET CATEGORY TO ASSET CLASS</div>
              <div class="alloc-cat-link-controls">
                <select id="alloc-link-cat-select" class="select select-sm" data-testid="alloc-link-cat-select" aria-label="Budget category">
                  <option value="">— Select Budget Category —</option>
                  ${(ctx.categoryGroups || []).map((g) => `
                    <optgroup label="${escapeAttr(g.name)}">
                      ${(g.categories || []).filter((c) => !c.hidden).map((c) => `<option value="${escapeAttr(c.id)}">${escapeHtml(c.name)}</option>`).join('')}
                    </optgroup>
                  `).join('')}
                </select>
                <select id="alloc-link-class-select" class="select select-sm" data-testid="alloc-link-class-select" aria-label="Target asset class">
                  <option value="">— Select Asset Class —</option>
                  ${classes.map((c) => `<option value="${escapeAttr(c.id)}">${escapeHtml(c.name)}</option>`).join('')}
                </select>
                <button type="button" class="btn btn-primary btn-sm" id="alloc-link-cat-btn" data-testid="alloc-link-cat-btn">Link Category</button>
              </div>
              ${(() => {
                const linkedCats = classes
                  .flatMap((c) => (c.holdings || [])
                    .filter((h) => h.valuationMode === 'category_available' && h.categoryId)
                    .map((h) => ({ id: h.categoryId, name: h.categoryName || h.name, className: c.name })));
                if (linkedCats.length === 0) return '';
                return `
                  <div class="alloc-linked-cats-list" data-testid="alloc-linked-cats-list">
                    ${linkedCats.map((c) => `
                        <span class="alloc-linked-cat-pill" data-testid="alloc-linked-cat-${escapeAttr(c.id)}">
                          <span>${escapeHtml(c.name)} → <strong>${escapeHtml(c.className || 'Class')}</strong></span>
                          <button type="button" class="alloc-unlink-cat-btn" data-unlink-cat="${escapeAttr(c.id)}" data-testid="alloc-unlink-cat-${escapeAttr(c.id)}" aria-label="Unlink ${escapeAttr(c.name)}">×</button>
                        </span>
                    `).join('')}
                  </div>
                `;
              })()}
            </div>
          </div>
        </section>
      </div>
    `;

    if (viewRoot) {
      viewRoot.scrollTop = prevScrollTop;
    }

    bindEvents(container, data, ctx);
  }

  function renderHoldingRowHtml(h, accId, fallbackCcy, classes, baseCcy, baseDP) {
    const hCcy = (h.currencyCode || fallbackCcy).toUpperCase();
    const hDP = typeof h.decimalPlaces === 'number' ? h.decimalPlaces : currencyDP(hCcy);
    const hClassId = h.assetClassId ?? h.assetClassID;
    const cls = classes.find((c) => c.id === hClassId);
    const color = themeChartColor(cls?.color);
    const kind = normalizeAssetKind(cls?.assetKind ?? h.assetKind);
    const baseValMinor = typeof h.baseValueMinor === 'number' ? h.baseValueMinor : null;
    const mode = holdingValuationMode(h);
    const isVirtual = Boolean(h.virtual);
    const hasPrice = Number(h.unitPriceMicros || 0) > 0 || Number(h.unitPriceMinor || 0) > 0;
    const hasUnitsPricing = !isVirtual && mode !== 'account_balance' && mode !== 'category_available' && Number(h.units || 0) > 0 && hasPrice;
    const unitsStr = !isVirtual && mode !== 'account_balance' && mode !== 'category_available' && Number(h.units || 0) > 0 ? formatUnits(h.units) : '—';
    const unitPriceStr = hasUnitsPricing || (hasPrice && (mode === 'live_ticker' || mode === 'price_plugin')) ? formatUnitPrice(h, hCcy, hDP) : '—';
    const nativeStr = formatMinor(h.valueMinor, hCcy, hDP);
    const calcTitle = hasUnitsPricing ? `${unitsStr} × ${unitPriceStr} = ${nativeStr}` : '';

    let modeBadge = '';
    if (isVirtual || mode === 'ledger_remainder') {
      modeBadge = '<span class="swiss-tag">REMAINDER</span>';
    } else if (mode === 'account_balance') {
      modeBadge = '<span class="swiss-pill swiss-pill-emerald">SYNCED 100%</span>';
    } else if (mode === 'live_ticker') {
      modeBadge = '<span class="swiss-tag">LIVE</span>';
    } else if (mode === 'price_plugin') {
      modeBadge = '<span class="swiss-tag">PLUGIN</span>';
    } else if (mode === 'category_available') {
      modeBadge = '<span class="swiss-tag">CATEGORY</span>';
    }

    const canRefresh = !isVirtual && (mode === 'live_ticker' || mode === 'price_plugin');
    const metaSub = h.priceError
      ? `<div class="holding-price-error" data-testid="holding-price-error-${escapeAttr(h.id)}">${escapeHtml(h.priceError)}</div>`
      : (canRefresh && h.priceUpdatedAt
          ? `<div class="holding-price-meta mono-meta">Updated ${escapeHtml(formatShortTimestamp(h.priceUpdatedAt))}</div>`
          : (mode === 'category_available' && h.categoryName
              ? `<div class="holding-notes">Budget category: ${escapeHtml(h.categoryName)}</div>`
              : ''));

    return `
      <tr class="holding-row ${isVirtual ? 'holding-row-virtual' : ''}" data-holding-id="${escapeAttr(h.id)}" data-testid="holding-row-${escapeAttr(h.id)}">
        <td class="holding-col-name">
          <div class="holding-name-inner">
            ${h.ticker ? `<span class="holding-ticker">${escapeHtml(h.ticker)}</span>` : ''}
            <span class="holding-title">${escapeHtml(h.name)}</span>
            ${modeBadge}
          </div>
          ${metaSub}
          ${h.notes ? `<div class="holding-notes">${escapeHtml(h.notes)}</div>` : ''}
        </td>
        <td class="holding-col-class">
          <span class="holding-class-pill">
            <span class="ccy-dot ccy-dot-sm" style="background: ${color};"></span>
            ${escapeHtml(cls?.name || h.assetClassName || 'Unassigned')}
            <span class="kind-badge kind-badge-${kind}">${assetKindLabel(kind)}</span>
          </span>
        </td>
        <td class="col-num tabular-num holding-col-units ${unitsStr === '—' ? 'text-muted' : ''}" data-testid="holding-units-${escapeAttr(h.id)}">
          ${escapeHtml(unitsStr)}
        </td>
        <td class="col-num tabular-num holding-col-unit-price ${unitPriceStr === '—' ? 'text-muted' : ''}" data-testid="holding-unit-price-${escapeAttr(h.id)}">
          ${escapeHtml(unitPriceStr)}
        </td>
        <td class="col-num tabular-num holding-col-native" ${calcTitle ? `title="${escapeAttr(calcTitle)}"` : ''}>
          ${escapeHtml(nativeStr)}
        </td>
        <td class="col-num tabular-num holding-col-base text-muted">
          ${baseValMinor !== null ? escapeHtml(formatMinor(baseValMinor, baseCcy, baseDP)) : '—'}
        </td>
        <td class="holding-col-actions">
          ${isVirtual ? '<span class="text-muted">—</span>' : `
            <div class="tx-row-actions">
              ${canRefresh ? `<button type="button" class="micro-icon-btn" data-refresh-holding="${escapeAttr(h.id)}" data-testid="holding-refresh-${escapeAttr(h.id)}" title="Refresh price">↻</button>` : ''}
              <button type="button" class="micro-icon-btn" data-edit-holding="${escapeAttr(h.id)}" data-holding-account="${escapeAttr(accId)}" data-testid="holding-edit-${escapeAttr(h.id)}">Edit</button>
              <button type="button" class="micro-icon-btn micro-icon-danger" data-delete-holding="${escapeAttr(h.id)}" data-holding-name="${escapeAttr(h.name)}" data-testid="holding-delete-${escapeAttr(h.id)}">Del</button>
            </div>
          `}
        </td>
      </tr>
    `;
  }

  function renderUnlinkedCardHtml(unlinkedHoldings, classes, baseCcy, baseDP) {
    const isFormOpen = editingHoldingForm && editingHoldingForm.accountId === '';
    const rowsHtml = unlinkedHoldings.length > 0
      ? unlinkedHoldings.map((h) => renderHoldingRowHtml(h, '', baseCcy, classes, baseCcy, baseDP)).join('')
      : `<tr><td colspan="7" class="holding-empty-cell">Select a budget category below to map its Available balance as Cash &amp; Equivalents.</td></tr>`;
    const formHtml = isFormOpen
      ? renderHoldingInlineFormHtml(null, editingHoldingForm.holding, classes, baseCcy, baseDP, editingHoldingForm.draft, editingHoldingForm.defaultMode)
      : '';
    return `
      <div class="alloc-account-card alloc-unlinked-card" data-testid="alloc-unlinked-card">
        <div class="alloc-acc-header">
          <div class="alloc-acc-title-row">
            <span class="alloc-acc-name">Budget Category Cash Reserves</span>
            <span class="currency-badge">${escapeHtml(baseCcy)}</span>
            <span class="swiss-tag">CATEGORY</span>
          </div>
          <div class="alloc-acc-stats-row">
            <button type="button" class="btn btn-secondary btn-sm" data-add-cat-cash data-testid="alloc-unlinked-add-btn">+ Add Category Cash</button>
          </div>
        </div>
        ${formHtml}
        <table class="swiss-table holdings-table">
          <thead>
            <tr>
              <th class="holding-col-name">HOLDING / CATEGORY</th>
              <th class="holding-col-class">ASSET CLASS</th>
              <th class="col-num holding-col-units">UNITS</th>
              <th class="col-num holding-col-unit-price">UNIT PRICE</th>
              <th class="col-num holding-col-native">NATIVE VALUE</th>
              <th class="col-num holding-col-base">BASE (${escapeHtml(baseCcy)})</th>
              <th class="holding-col-actions">ACTIONS</th>
            </tr>
          </thead>
          <tbody>
            ${rowsHtml}
          </tbody>
        </table>
      </div>
    `;
  }

  function renderAccountCardHtml(acc, classes, baseCcy, baseDP) {
    const accCcy = (acc.currencyCode || baseCcy).toUpperCase();
    const accDP = typeof acc.decimalPlaces === 'number' ? acc.decimalPlaces : currencyDP(accCcy);
    const holdings = Array.isArray(acc.holdings) ? acc.holdings : [];
    const balMinor = Number(acc.balanceMinor || 0);
    const holdingsBaseSum = holdings.reduce((sum, h) => sum + Number(h.baseValueMinor || 0), 0);
    const marketValueBaseMinor = typeof acc.marketValueBaseMinor === 'number'
      ? acc.marketValueBaseMinor
      : (typeof acc.assignedBaseMinor === 'number' ? acc.assignedBaseMinor : holdingsBaseSum);
    const ledgerBaseMinor = typeof acc.balanceBaseMinor === 'number'
      ? acc.balanceBaseMinor
      : (accCcy === baseCcy ? balMinor : null);
    const marketDiffBaseMinor = ledgerBaseMinor !== null && holdings.length > 0
      ? marketValueBaseMinor - ledgerBaseMinor
      : null;
    const isFormOpen = editingHoldingForm && editingHoldingForm.accountId === acc.id;
    const allocMode = acc.allocationMode === 'ledger_remainder' ? 'ledger_remainder' : 'holdings_valued';

    const holdingsRowsHtml = holdings.length > 0
      ? holdings.map((h) => renderHoldingRowHtml(h, acc.id, accCcy, classes, baseCcy, baseDP)).join('')
      : `<tr><td colspan="7" class="holding-empty-cell">No holdings assigned yet — click <strong>+ Add Holding</strong> to map securities/cash or sync this account balance.</td></tr>`;

    const formHtml = isFormOpen ? renderHoldingInlineFormHtml(acc, editingHoldingForm.holding, classes, accCcy, accDP, editingHoldingForm.draft, editingHoldingForm.defaultMode) : '';

    return `
      <div class="alloc-account-card" data-testid="alloc-account-card-${escapeAttr(acc.id)}">
        <div class="alloc-acc-header">
          <div class="alloc-acc-title-row">
            <span class="alloc-acc-name">${escapeHtml(acc.name)}</span>
            <span class="currency-badge">${escapeHtml(accCcy)}</span>
            <span class="swiss-tag">${escapeHtml(accountTypeLabel(acc.accountType))}</span>
            <span class="swiss-tag ${acc.onBudget ? 'swiss-tag-emerald' : ''}">${acc.onBudget ? 'ON-BUDGET' : 'OFF-BUDGET'}</span>
            ${!acc.onBudget ? `
              <select
                class="select select-xs alloc-mode-select"
                data-account-mode="${escapeAttr(acc.id)}"
                data-testid="alloc-account-mode-${escapeAttr(acc.id)}"
                aria-label="Account valuation mode for ${escapeAttr(acc.name)}"
                title="Holdings-Valued: sidebar & Net Worth track Sum(Holdings). Ledger Remainder: unallocated ledger cash flows to Cash & Equivalents in Allocation only."
              >
                <option value="holdings_valued" ${allocMode === 'holdings_valued' ? 'selected' : ''}>Holdings-Valued</option>
                <option value="ledger_remainder" ${allocMode === 'ledger_remainder' ? 'selected' : ''}>Ledger Remainder → Cash</option>
              </select>
            ` : ''}
          </div>
          <div class="alloc-acc-stats-row">
            <span class="alloc-acc-stat" data-testid="alloc-acc-ledger-${escapeAttr(acc.id)}">
              <span class="micro-label">LEDGER BALANCE</span>
              <strong class="tabular-num">${escapeHtml(formatMinor(balMinor, accCcy, accDP))}</strong>
            </span>
            <span class="alloc-acc-stat" data-testid="alloc-acc-market-${escapeAttr(acc.id)}">
              <span class="micro-label">HOLDINGS MARKET VALUE</span>
              <strong class="tabular-num">${escapeHtml(formatMinor(marketValueBaseMinor, baseCcy, baseDP))}</strong>
            </span>
            ${marketDiffBaseMinor !== null ? `
              <span class="alloc-acc-stat" data-testid="alloc-acc-diff-${escapeAttr(acc.id)}">
                <span class="micro-label">VS LEDGER</span>
                <strong class="tabular-num ${marketDiffBaseMinor > 0 ? 'text-emerald' : (marketDiffBaseMinor < 0 ? 'text-red' : 'text-muted')}">
                  ${escapeHtml(formatMinor(marketDiffBaseMinor, baseCcy, baseDP, { showPlus: marketDiffBaseMinor > 0 }))}
                </strong>
              </span>
            ` : ''}
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              data-add-holding="${escapeAttr(acc.id)}"
              data-testid="alloc-add-holding-${escapeAttr(acc.id)}"
            >+ Add Holding</button>
          </div>
        </div>

        ${formHtml}

        <table class="swiss-table holdings-table">
          <thead>
            <tr>
              <th class="holding-col-name">HOLDING / TICKER</th>
              <th class="holding-col-class">ASSET CLASS</th>
              <th class="col-num holding-col-units">UNITS</th>
              <th class="col-num holding-col-unit-price">UNIT PRICE</th>
              <th class="col-num holding-col-native">NATIVE VALUE</th>
              <th class="col-num holding-col-base">BASE (${escapeHtml(baseCcy)})</th>
              <th class="holding-col-actions">ACTIONS</th>
            </tr>
          </thead>
          <tbody>
            ${holdingsRowsHtml}
          </tbody>
        </table>
      </div>
    `;
  }

  function renderHoldingInlineFormHtml(acc, holding, classes, accCcy, accDP, draft = null, defaultMode = 'manual') {
    const isEdit = Boolean(holding);
    const src = draft || holding;
    const mode = draft?.valuationMode || (holding ? holdingValuationMode(holding) : (defaultMode || 'manual'));
    const useSync = mode === 'account_balance';
    const isCatMode = mode === 'category_available';
    const isLiveMode = mode === 'live_ticker';
    const isPluginMode = mode === 'price_plugin';
    const isManualMode = mode === 'manual';

    const selCcy = (src?.currencyCode || accCcy).toUpperCase();
    const hDP = typeof src?.decimalPlaces === 'number' ? src.decimalPlaces : currencyDP(selCcy);
    const initUnits = draft
      ? String(draft.unitsRaw || '')
      : (holding && !useSync && !isCatMode && Number(holding.units || 0) > 0 ? unitsToInputString(holding.units) : '');
    const initUnitPrice = draft
      ? String(draft.unitPriceRaw || '')
      : (holding && !useSync && !isCatMode ? microsToInputString(holding.unitPriceMicros, holding.unitPriceMinor, hDP) : '');
    const hasAutoCalc = Boolean(isManualMode && initUnits && initUnitPrice);
    const valInit = draft
      ? String(draft.valueRaw || '')
      : (holding && isManualMode ? minorToInputString(holding.valueMinor, hDP) : '');

    const cashClass = (classes || []).find((c) => /cash/i.test(c.name));
    const selClassId = src?.assetClassId ?? src?.assetClassID ?? (isCatMode && cashClass ? cashClass.id : '');
    const classOpts = (classes || [])
      .map((c) => `<option value="${escapeAttr(c.id)}" ${selClassId === c.id ? 'selected' : ''}>${escapeHtml(c.name)} (${assetKindLabel(c.assetKind)})</option>`)
      .join('');

    const allCcys = getTrackedCurrencies(lastRenderCtx?.fxRates, selCcy);
    const ccyOpts = allCcys
      .map((c) => `<option value="${escapeAttr(c)}" ${selCcy === c ? 'selected' : ''}>${escapeHtml(c)}</option>`)
      .join('');

    const modeOptions = (acc ? VALUATION_MODES : VALUATION_MODES.filter((m) => m.value !== 'account_balance'))
      .map((m) => `<option value="${escapeAttr(m.value)}" ${mode === m.value ? 'selected' : ''}>${escapeHtml(m.label)}</option>`)
      .join('');

    const selPluginId = src?.pricePluginId || priceFetchers[0]?.id || '';
    const pluginOpts = priceFetchers.length > 0
      ? priceFetchers.map((p) => `<option value="${escapeAttr(p.id)}" ${selPluginId === p.id ? 'selected' : ''}>${escapeHtml(p.name)}</option>`).join('')
      : '<option value="">No price fetchers saved (create in Plugins)</option>';

    const selCatId = src?.categoryId || '';
    const catOpts = [
      '<option value="">Select budget category…</option>',
      ...(categoryGroups || []).flatMap((g) =>
        (g.categories || [])
          .filter((c) => !c.hidden)
          .map((c) => `<option value="${escapeAttr(c.id)}" ${selCatId === c.id ? 'selected' : ''}>${escapeHtml(g.name)} : ${escapeHtml(c.name)}</option>`)
      ),
    ].join('');

    return `
      <form class="holding-inline-form" id="holding-inline-form" data-testid="alloc-holding-form" novalidate>
        <div class="holding-form-head">
          <span class="micro-label">${isEdit ? 'EDIT HOLDING' : 'ADD HOLDING'} · ${escapeHtml(acc ? acc.name : 'Budget Category Cash')}</span>
          <div class="holding-mode-picker">
            <label class="field-label" for="holding-valuation-mode">VALUATION MODE</label>
            <select id="holding-valuation-mode" class="select select-xs" data-testid="holding-valuation-mode">
              ${modeOptions}
            </select>
          </div>
        </div>
        <div class="holding-form-grid">
          <div class="field">
            <label class="field-label" for="holding-name">HOLDING NAME</label>
            <input id="holding-name" type="text" class="input input-sm" placeholder="${isCatMode ? 'e.g. Emergency Fund Cash' : 'e.g. Vanguard FTSE All-World'}" value="${escapeAttr(src?.name || '')}" required data-testid="holding-name-input" />
          </div>
          <div class="field ${isCatMode || useSync ? 'hidden' : ''}" data-field-group="ticker">
            <label class="field-label" for="holding-ticker">TICKER ${isLiveMode ? '(REQUIRED)' : ''}</label>
            <input id="holding-ticker" type="text" class="input input-sm mono-text" placeholder="${isPluginMode ? 'e.g. 7503' : 'e.g. VWRA.L or AAPL'}" value="${escapeAttr(src?.ticker || '')}" data-testid="holding-ticker-input" />
          </div>
          <div class="field ${isPluginMode ? '' : 'hidden'}" data-field-group="plugin">
            <label class="field-label" for="holding-plugin">PRICE PLUGIN</label>
            <select id="holding-plugin" class="select select-sm" data-testid="holding-plugin-select">
              ${pluginOpts}
            </select>
          </div>
          <div class="field ${isPluginMode ? '' : 'hidden'}" data-field-group="params">
            <label class="field-label" for="holding-params">PARAMS (JSON)</label>
            <input id="holding-params" type="text" class="input input-sm mono-text" placeholder='{"fund_id":"7503"}' value="${escapeAttr(src?.priceParamsJson || '')}" data-testid="holding-params-input" />
          </div>
          <div class="field ${isCatMode ? '' : 'hidden'}" data-field-group="category">
            <label class="field-label" for="holding-category">BUDGET CATEGORY</label>
            <select id="holding-category" class="select select-sm" data-testid="holding-category-select">
              ${catOpts}
            </select>
          </div>
          <div class="field">
            <div class="field-label-row">
              <label class="field-label" for="holding-class">ASSET CLASS</label>
              <button type="button" class="field-label-action" id="holding-new-class-btn" data-testid="holding-new-class-btn">+ New Class</button>
            </div>
            <select id="holding-class" class="select select-sm" data-testid="holding-class-select">
              ${classOpts}
            </select>
          </div>
          <div class="field ${isCatMode ? 'hidden' : ''}" data-field-group="currency">
            <label class="field-label" for="holding-ccy">CURRENCY</label>
            <select id="holding-ccy" class="select select-sm mono-text" ${useSync ? 'disabled' : ''} data-testid="holding-currency-select">
              ${ccyOpts}
            </select>
          </div>
          <div class="field ${useSync || isCatMode ? 'hidden' : ''}" data-field-group="units">
            <label class="field-label" for="holding-units">UNITS ${isLiveMode || isPluginMode ? '(REQUIRED)' : '(OPT.)'}</label>
            <input id="holding-units" type="text" inputmode="decimal" class="input input-sm mono-num" placeholder="e.g. 10900" value="${escapeAttr(initUnits)}" ${useSync ? 'disabled' : ''} data-testid="holding-units-input" />
          </div>
          <div class="field ${isManualMode ? '' : 'hidden'}" data-field-group="unit-price">
            <label class="field-label" for="holding-unit-price">UNIT PRICE (UP TO 6DP)</label>
            <input id="holding-unit-price" type="text" inputmode="decimal" class="input input-sm mono-num" placeholder="0.0000" value="${escapeAttr(initUnitPrice)}" data-testid="holding-unit-price-input" />
          </div>
          <div class="field ${isManualMode ? '' : 'hidden'}" data-field-group="value">
            <label class="field-label" for="holding-value">TOTAL VALUE <span id="holding-auto-tag" class="alloc-auto-pill ${hasAutoCalc ? '' : 'hidden'}">AUTO</span></label>
            <input id="holding-value" type="text" inputmode="decimal" class="input input-sm mono-num" placeholder="0.00" value="${escapeAttr(valInit)}" ${hasAutoCalc ? 'readonly' : ''} data-testid="holding-value-input" />
          </div>
          <div class="field">
            <label class="field-label" for="holding-notes">NOTES</label>
            <input id="holding-notes" type="text" class="input input-sm" placeholder="Optional…" value="${escapeAttr(src?.notes || '')}" data-testid="holding-notes-input" />
          </div>
        </div>
        <div class="holding-calc-preview micro-hint tabular-num ${hasAutoCalc ? '' : 'hidden'}" id="holding-calc-preview" data-testid="holding-calc-preview"></div>
        <div class="inline-error hidden" id="holding-form-error" data-testid="holding-form-error"></div>
        <div class="holding-form-footer">
          <button type="button" class="btn btn-ghost btn-sm" id="holding-cancel-btn" data-testid="holding-cancel-btn">Cancel</button>
          <button type="submit" class="btn btn-primary btn-sm" id="holding-save-btn" data-testid="holding-save-btn">${isEdit ? 'Save Holding' : 'Add Holding'}</button>
        </div>
      </form>
    `;
  }

  function applyAgePresetToDrafts(classes, age, ruleValue) {
    const rule = AGE_RULES.find((r) => r.value === ruleValue);
    if (!rule || rule.base <= 0) return;

    const eqClass = classes.find((c) => /equit|stock/i.test(c.name))
      || classes.find((c) => normalizeAssetKind(c.assetKind) === 'variable')
      || classes[0];
    const bondClass = classes.find((c) => c !== eqClass && /bond|fixed|income/i.test(c.name))
      || classes.find((c) => c !== eqClass && normalizeAssetKind(c.assetKind) === 'fixed')
      || classes[1];
    if (!eqClass) return;

    // Populate clean formula expressions (Equities = "<base> - age", Bonds = Auto-split blank, others = "0")
    for (const c of classes) {
      draftFormulas.set(c.id, '0');
    }
    draftFormulas.set(eqClass.id, `${rule.base} - age`);
    if (bondClass) {
      draftFormulas.set(bondClass.id, '');
    } else {
      draftFormulas.set(eqClass.id, '100');
    }

    // Also sync numeric draftTargets for manual fallback consistency
    const evalRes = resolveDraftTargets(classes, age, draftFormulas, draftTargets, 'formula');
    for (const c of classes) {
      draftTargets.set(c.id, evalRes.resolved.get(c.id)?.bps ?? 0);
    }
  }

  function bindEvents(container, data, ctx) {
    const { budget } = ctx;
    const classes = Array.isArray(data.classes) ? data.classes : [];
    const accounts = Array.isArray(data.accounts) ? data.accounts : [];

    const ageInput = container.querySelector('#alloc-age-input');
    const ruleSelect = container.querySelector('#alloc-age-rule');

    const syncLiveTargetsUI = () => {
      const evalRes = resolveDraftTargets(classes, draftAge || 0, draftFormulas, draftTargets, draftAgeRule);

      const sumEl = container.querySelector('[data-testid="alloc-target-sum"]');
      if (sumEl) {
        sumEl.textContent = bpsToPctStr(evalRes.sumBps);
        const ok = evalRes.sumBps === 10000 && !evalRes.hasErrors;
        sumEl.classList.toggle('kpi-value-emerald', ok);
        sumEl.classList.toggle('kpi-value-red', !ok);
      }
      const subEl = container.querySelector('#alloc-target-sum-sub');
      if (subEl) {
        subEl.textContent = evalRes.hasErrors
          ? 'Fix invalid formula syntax'
          : (evalRes.sumBps === 10000 ? 'Exact 100.0% target' : 'Targets must sum to 100.0%');
      }

      // Sync each class row without tearing down focused inputs
      container.querySelectorAll('[data-formula-input]').forEach((inp) => {
        const cid = inp.getAttribute('data-formula-input');
        const entry = evalRes.resolved.get(cid);
        if (!entry) return;
        inp.classList.toggle('input-invalid', Boolean(entry.error));
      });
      container.querySelectorAll('[data-formula-err]').forEach((errBox) => {
        const cid = errBox.getAttribute('data-formula-err');
        const entry = evalRes.resolved.get(cid);
        const msg = entry?.error || '';
        errBox.textContent = msg;
        errBox.classList.toggle('hidden', !msg);
      });
      container.querySelectorAll('[data-manual-wrap]').forEach((wrap) => {
        wrap.classList.toggle('hidden', evalRes.hasAnyFormula);
      });
      container.querySelectorAll('[data-eval-wrap]').forEach((wrap) => {
        const cid = wrap.getAttribute('data-eval-wrap');
        const entry = evalRes.resolved.get(cid);
        wrap.classList.toggle('hidden', !evalRes.hasAnyFormula);
        if (entry) {
          if (entry.error) {
            wrap.innerHTML = `<span class="text-red">ERR</span>`;
          } else {
            wrap.innerHTML = `${entry.isAutoSplit ? '<span class="alloc-auto-pill">Auto</span> ' : ''}${escapeHtml(bpsToPctStr(entry.bps))}`;
          }
        }
      });
      container.querySelectorAll('[data-target-input]').forEach((inp) => {
        const cid = inp.getAttribute('data-target-input');
        if (!evalRes.hasAnyFormula && document.activeElement !== inp && cid && draftTargets.has(cid)) {
          inp.value = (Number(draftTargets.get(cid) || 0) / 100).toFixed(1);
          inp.classList.remove('input-invalid');
        }
      });
    };

    const syncFormulaInputsFromDrafts = () => {
      container.querySelectorAll('[data-formula-input]').forEach((inp) => {
        const cid = inp.getAttribute('data-formula-input');
        if (cid && draftFormulas.has(cid)) {
          inp.value = String(draftFormulas.get(cid) || '');
        }
      });
      syncLiveTargetsUI();
    };

    // Age variable input
    ageInput?.addEventListener('input', (e) => {
      const val = Number.parseInt(e.target.value || '0', 10);
      draftAge = Number.isFinite(val) && val >= 0 && val <= 120 ? val : 0;
      if (draftAgeRule && draftAgeRule !== 'custom' && draftAgeRule !== 'formula' && draftAge > 0) {
        // Re-evaluate formulas if already populated, else populate from rule
        const anyF = classes.some((c) => String(draftFormulas.get(c.id) || '').trim() !== '');
        if (!anyF) {
          applyAgePresetToDrafts(classes, draftAge, draftAgeRule);
          syncFormulaInputsFromDrafts();
          return;
        }
      }
      syncLiveTargetsUI();
    });

    // Mode / Rule dropdown
    ruleSelect?.addEventListener('change', (e) => {
      draftAgeRule = e.target.value;
      if (draftAgeRule === '110-age' || draftAgeRule === '100-age' || draftAgeRule === '120-age') {
        if (!draftAge || draftAge <= 0) {
          draftAge = 35;
          if (ageInput) ageInput.value = '35';
        }
        applyAgePresetToDrafts(classes, draftAge, draftAgeRule);
        syncFormulaInputsFromDrafts();
      } else if (draftAgeRule === 'custom') {
        // Snapshot current evaluated bps into manual targets & clear formulas
        const curEval = resolveDraftTargets(classes, draftAge || 0, draftFormulas, draftTargets, 'formula');
        for (const cls of classes) {
          draftTargets.set(cls.id, curEval.resolved.get(cls.id)?.bps ?? 0);
          draftFormulas.set(cls.id, '');
        }
        syncFormulaInputsFromDrafts();
      } else {
        syncLiveTargetsUI();
      }
    });

    // Quick 1-click formula preset buttons
    container.querySelectorAll('[data-formula-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const preset = btn.getAttribute('data-formula-preset');
        if (preset === 'clear') {
          const curEval = resolveDraftTargets(classes, draftAge || 0, draftFormulas, draftTargets, draftAgeRule);
          for (const cls of classes) {
            draftTargets.set(cls.id, curEval.resolved.get(cls.id)?.bps ?? 0);
            draftFormulas.set(cls.id, '');
          }
          draftAgeRule = 'custom';
          if (ruleSelect) ruleSelect.value = 'custom';
          syncFormulaInputsFromDrafts();
          return;
        }
        if (!draftAge || draftAge <= 0) {
          draftAge = 35;
          if (ageInput) ageInput.value = '35';
        }
        draftAgeRule = preset;
        if (ruleSelect) ruleSelect.value = preset;
        applyAgePresetToDrafts(classes, draftAge, preset);
        syncFormulaInputsFromDrafts();
      });
    });

    // Inline Target Formula inputs
    container.querySelectorAll('[data-formula-input]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const cid = inp.getAttribute('data-formula-input');
        draftFormulas.set(cid, e.target.value);
        const anyNonEmpty = classes.some((c) => String(draftFormulas.get(c.id) || '').trim() !== '');
        draftAgeRule = anyNonEmpty ? 'formula' : 'custom';
        if (ruleSelect) ruleSelect.value = draftAgeRule;
        syncLiveTargetsUI();
      });
    });

    // Inline manual Target % inputs (visible when all formulas are blank)
    container.querySelectorAll('[data-target-input]').forEach((inp) => {
      inp.addEventListener('input', (e) => {
        const id = inp.getAttribute('data-target-input');
        const raw = e.target.value.replace(/,/g, '.').trim();
        const num = raw === '' ? 0 : Number.parseFloat(raw);
        if (Number.isFinite(num) && num >= 0 && num <= 100) {
          inp.classList.remove('input-invalid');
          draftTargets.set(id, Math.round(num * 100));
          draftAgeRule = 'custom';
          if (ruleSelect) ruleSelect.value = 'custom';
          syncLiveTargetsUI();
        } else {
          inp.classList.add('input-invalid');
        }
      });
    });

    // New Cash to Invest (instant client-side rebalance refresh — zero SQLite round-trip)
    const cashInput = container.querySelector('#alloc-new-cash-input');
    cashInput?.addEventListener('input', (e) => {
      newCashInputStr = e.target.value;
      const selStart = e.target.selectionStart ?? newCashInputStr.length;
      const selEnd = e.target.selectionEnd ?? newCashInputStr.length;
      clearTimeout(newCashDebounce);
      if (!lastLoadedData || !container.isConnected || ctx.isStale?.()) return;
      const baseDP = Number.isInteger(lastLoadedData.baseDecimalPlaces)
        ? lastLoadedData.baseDecimalPlaces
        : currencyDP(lastLoadedData.baseCurrency || ctx.budget?.currencyCode || 'USD');
      const trimmed = newCashInputStr.trim();
      const parsedCash = trimmed ? parseToMinor(trimmed, baseDP) : 0;
      if (trimmed !== '' && (parsedCash === null || parsedCash < 0 || parsedCash > MAX_NEW_CASH_MINOR)) {
        cashInput.classList.add('input-invalid');
        return;
      }
      cashInput.classList.remove('input-invalid');
      const nextCashMinor = parsedCash > 0 ? parsedCash : 0;
      const nextData = applyNewCashClientSide(lastLoadedData, nextCashMinor);
      draw(container, nextData, ctx);
      const refreshed = container.querySelector('#alloc-new-cash-input');
      if (refreshed) {
        refreshed.focus();
        const clampedStart = Math.min(selStart, refreshed.value.length);
        const clampedEnd = Math.min(selEnd, refreshed.value.length);
        refreshed.setSelectionRange(clampedStart, clampedEnd);
      }
    });

    // Save Targets button
    container.querySelector('#alloc-save-targets-btn')?.addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const evalRes = resolveDraftTargets(classes, draftAge || 0, draftFormulas, draftTargets, draftAgeRule);
      if (evalRes.hasErrors) {
        showToast('Fix invalid target formula syntax before saving.', 'error');
        return;
      }

      const targetsObj = {};
      const formulasObj = {};
      for (const cls of classes) {
        const bps = evalRes.resolved.get(cls.id)?.bps ?? 0;
        if (bps < 0 || bps > 10000) {
          showToast('Target percentages must be between 0% and 100%.', 'error');
          return;
        }
        targetsObj[cls.id] = bps;
        formulasObj[cls.id] = String(draftFormulas.get(cls.id) || '').trim();
      }

      if (evalRes.sumBps !== 10000 && evalRes.sumBps !== 0) {
        showToast(`Target percentages sum to ${bpsToPctStr(evalRes.sumBps)} — adjust to 100.0% before saving.`, 'error');
        return;
      }

      const saveRule = evalRes.hasAnyFormula ? (draftAgeRule === 'custom' ? 'formula' : draftAgeRule) : 'custom';

      btn.disabled = true;
      btn.textContent = 'Saving…';
      try {
        await api.saveAllocationTargets(budget.id, draftAge || 0, saveRule || 'custom', targetsObj, formulasObj);
        showToast('Target allocation & formulas saved', 'success');
        await render(container, ctx, { preserveDrafts: false });
      } catch (err) {
        showToast(err.message || 'Failed to save target allocation', 'error');
        btn.disabled = false;
        btn.textContent = 'Save Targets';
      }
    });

    // Add / Edit / Delete Asset Class
    const usedColors = classes.map((c) => safeHexColor(c.color).toLowerCase());
    container.querySelectorAll('[data-open-add-class]').forEach((btn) => {
      btn.addEventListener('click', () => {
        openAssetClassModal({
          budgetId: budget.id,
          cls: null,
          nextSortOrder: (classes.length + 1) * 10,
          usedColors,
          onSaved: async () => {
            await render(container, ctx, { preserveDrafts: false });
          },
        });
      });
    });

    container.querySelectorAll('[data-edit-class]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('data-edit-class');
        const cls = classes.find((c) => c.id === id);
        if (!cls) return;
        openAssetClassModal({
          budgetId: budget.id,
          cls,
          nextSortOrder: cls.sortOrder || 10,
          onSaved: async () => {
            await render(container, ctx, { preserveDrafts: false });
          },
        });
      });
    });

    container.querySelectorAll('[data-delete-class]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const id = btn.getAttribute('data-delete-class');
        const name = btn.getAttribute('data-class-name') || 'this asset class';
        const ok = await confirmDialog({
          title: 'Delete Asset Class',
          message: `Remove "${name}"? Make sure no holdings are assigned to it first.`,
          confirmLabel: 'Delete',
          danger: true,
        });
        if (!ok) return;
        try {
          await api.deleteAssetClass(budget.id, id);
          showToast(`Deleted asset class "${name}"`, 'info');
          await render(container, ctx, { preserveDrafts: false });
        } catch (err) {
          showToast(err.message || 'Cannot delete asset class while holdings reference it', 'error');
        }
      });
    });

    // Toggle On-Budget Accounts visibility
    container.querySelector('#alloc-show-onbudget')?.addEventListener('change', (e) => {
      showOnBudgetAccounts = Boolean(e.target.checked);
      draw(container, data, ctx);
    });

    // Position-driven in_allocation toggle
    container.querySelectorAll('[data-pos-alloc-toggle]').forEach((cb) => {
      cb.addEventListener('change', async () => {
        const positionId = cb.getAttribute('data-pos-alloc-toggle');
        if (!positionId) return;
        cb.disabled = true;
        try {
          await api.updatePosition({ budgetId: budget.id, positionId, inAllocation: Boolean(cb.checked) });
          await ctx.onDataMutated?.();
        } catch (err) {
          showToast(err.message || 'Failed to update position allocation', 'error');
          cb.checked = !cb.checked;
          cb.disabled = false;
        }
      });
    });

    // Per-position asset class override
    container.querySelectorAll('[data-pos-class-select]').forEach((sel) => {
      sel.addEventListener('change', async () => {
        const positionId = sel.getAttribute('data-pos-class-select');
        if (!positionId) return;
        try {
          await api.updatePosition({ budgetId: budget.id, positionId, assetClassOverrideId: sel.value || '' });
          await ctx.onDataMutated?.();
        } catch (err) {
          showToast(err.message || 'Failed to update position asset class', 'error');
        }
      });
    });

    // Jump to Assets view to edit asset price/class
    container.querySelectorAll('[data-jump-asset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const assetId = btn.getAttribute('data-jump-asset');
        if (assetId) ctx.onNavigateToAsset?.(assetId);
      });
    });

    // Link Budget Category -> Asset Class
    container.querySelector('#alloc-link-cat-btn')?.addEventListener('click', async () => {
      const catId = container.querySelector('#alloc-link-cat-select')?.value || '';
      const clsId = container.querySelector('#alloc-link-class-select')?.value || '';
      if (!catId || !clsId) {
        showToast('Select both a budget category and an asset class', 'error');
        return;
      }
      try {
        await api.setCategoryAllocationAssetClass(budget.id, catId, clsId);
        showToast('Linked budget category to asset class', 'success');
        await ctx.onDataMutated?.();
      } catch (err) {
        showToast(err.message || 'Failed to link category', 'error');
      }
    });

    container.querySelectorAll('[data-unlink-cat]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const catId = btn.getAttribute('data-unlink-cat');
        if (!catId) return;
        try {
          await api.setCategoryAllocationAssetClass(budget.id, catId, '');
          showToast('Unlinked budget category', 'info');
          await ctx.onDataMutated?.();
        } catch (err) {
          showToast(err.message || 'Failed to unlink category', 'error');
        }
      });
    });

    // Refresh All Holding Prices
    container.querySelector('#alloc-refresh-prices-btn')?.addEventListener('click', async () => {
      if (refreshingPrices) return;
      refreshingPrices = true;
      draw(container, data, ctx);
      try {
        const res = await api.refreshHoldingPrices(budget.id, '');
        const msg = `Prices refreshed: ${res?.updated || 0} updated${res?.failed ? `, ${res.failed} failed` : ''}${res?.skipped ? `, ${res.skipped} skipped` : ''}`;
        showToast(msg, res?.failed ? 'info' : 'success');
        await ctx.onDataMutated?.({ refreshAccounts: true });
        await render(container, ctx, { preserveDrafts: true });
      } catch (err) {
        showToast(err.message || 'Failed to refresh prices', 'error');
      } finally {
        refreshingPrices = false;
      }
    });

    // Refresh Single Holding Price
    container.querySelectorAll('[data-refresh-holding]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const hId = btn.getAttribute('data-refresh-holding');
        if (!hId) return;
        btn.disabled = true;
        try {
          const res = await api.refreshHoldingPrices(budget.id, hId);
          const item = (res?.items || [])[0];
          if (item?.error) {
            showToast(item.error, 'error');
          } else {
            showToast(`Updated ${item?.name || 'holding'} price`, 'success');
          }
          await ctx.onDataMutated?.({ refreshAccounts: true });
          await render(container, ctx, { preserveDrafts: true });
        } catch (err) {
          showToast(err.message || 'Failed to refresh price', 'error');
        }
      });
    });

    // Per-Account Allocation Mode Toggle (Holdings-Valued vs Ledger Remainder -> Cash)
    container.querySelectorAll('[data-account-mode]').forEach((sel) => {
      sel.addEventListener('change', async () => {
        const accId = sel.getAttribute('data-account-mode');
        const mode = sel.value;
        sel.disabled = true;
        try {
          await api.setAccountAllocationMode(budget.id, accId, mode);
          showToast(
            mode === 'ledger_remainder'
              ? 'Account set to Ledger Remainder → Cash'
              : 'Account set to Holdings-Valued (Market Value)',
            'success'
          );
          await ctx.onDataMutated?.({ refreshAccounts: true });
          await render(container, ctx, { preserveDrafts: true });
        } catch (err) {
          showToast(err.message || 'Failed to update account mode', 'error');
          await render(container, ctx, { preserveDrafts: true });
        }
      });
    });

    // Add Budget Category Cash Holding
    const openAddCatCash = () => {
      editingHoldingForm = { accountId: '', holding: null, defaultMode: 'category_available' };
      draw(container, data, ctx);
      container.querySelector('#holding-name')?.focus();
    };
    container.querySelector('#alloc-add-cat-cash-btn')?.addEventListener('click', openAddCatCash);
    container.querySelectorAll('[data-add-cat-cash]').forEach((btn) => {
      btn.addEventListener('click', openAddCatCash);
    });

    // Add / Edit / Delete Holding
    container.querySelectorAll('[data-add-holding]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const accId = btn.getAttribute('data-add-holding');
        editingHoldingForm = { accountId: accId, holding: null, defaultMode: 'manual' };
        draw(container, data, ctx);
        container.querySelector('#holding-name')?.focus();
      });
    });

    container.querySelectorAll('[data-edit-holding]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const hId = btn.getAttribute('data-edit-holding');
        const accId = btn.getAttribute('data-holding-account') || '';
        const holding = accId
          ? (accounts.find((a) => a.id === accId)?.holdings || []).find((h) => h.id === hId)
          : (data.unlinkedHoldings || []).find((h) => h.id === hId);
        if (!holding) return;
        editingHoldingForm = { accountId: accId, holding };
        draw(container, data, ctx);
        container.querySelector('#holding-name')?.focus();
      });
    });

    container.querySelectorAll('[data-delete-holding]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const hId = btn.getAttribute('data-delete-holding');
        const name = btn.getAttribute('data-holding-name') || 'this holding';
        const ok = await confirmDialog({
          title: 'Delete Holding',
          message: `Remove "${name}" from your asset allocation? (Account transactions are untouched.)`,
          confirmLabel: 'Delete',
          danger: true,
        });
        if (!ok) return;
        try {
          await api.deleteInvestmentHolding(budget.id, hId);
          showToast(`Deleted holding "${name}"`, 'info');
          await ctx.onDataMutated?.({ refreshAccounts: true });
          await render(container, ctx, { preserveDrafts: true });
        } catch (err) {
          showToast(err.message || 'Failed to delete holding', 'error');
        }
      });
    });

    // Bind inline holding form when open
    const hForm = container.querySelector('#holding-inline-form');
    if (hForm && editingHoldingForm) {
      const acc = editingHoldingForm.accountId
        ? accounts.find((a) => a.id === editingHoldingForm.accountId)
        : null;
      const modeSel = hForm.querySelector('#holding-valuation-mode');
      const nameInp = hForm.querySelector('#holding-name');
      const tickerInp = hForm.querySelector('#holding-ticker');
      const pluginSel = hForm.querySelector('#holding-plugin');
      const paramsInp = hForm.querySelector('#holding-params');
      const catSel = hForm.querySelector('#holding-category');
      const classSel = hForm.querySelector('#holding-class');
      const ccySel = hForm.querySelector('#holding-ccy');
      const unitsInp = hForm.querySelector('#holding-units');
      const priceInp = hForm.querySelector('#holding-unit-price');
      const valInp = hForm.querySelector('#holding-value');
      const notesInp = hForm.querySelector('#holding-notes');
      const autoTag = hForm.querySelector('#holding-auto-tag');
      const calcPreview = hForm.querySelector('#holding-calc-preview');
      const errEl = hForm.querySelector('#holding-form-error');
      const saveBtn = hForm.querySelector('#holding-save-btn');

      const snapshotDraft = () => ({
        valuationMode: modeSel?.value || 'manual',
        name: nameInp?.value || '',
        ticker: tickerInp?.value || '',
        pricePluginId: pluginSel?.value || '',
        priceParamsJson: paramsInp?.value || '',
        categoryId: catSel?.value || '',
        assetClassId: classSel?.value || '',
        currencyCode: ccySel?.value || acc?.currencyCode || data.baseCurrency || 'USD',
        unitsRaw: unitsInp?.value || '',
        unitPriceRaw: priceInp?.value || '',
        valueRaw: valInp?.value || '',
        notes: notesInp?.value || '',
      });

      const updateUnitsPricingPreview = () => {
        const mode = modeSel?.value || 'manual';
        if (mode !== 'manual') {
          autoTag?.classList.add('hidden');
          calcPreview?.classList.add('hidden');
          return;
        }
        const ccy = ccySel?.value || acc?.currencyCode || data.baseCurrency || 'USD';
        const dp = currencyDP(ccy);
        const u = parseUnits(unitsInp?.value || '');
        const pRaw = (priceInp?.value || '').trim();
        const pMicros = pRaw ? parsePriceToMicros(pRaw) : 0;

        if (u !== null && u > 0 && pMicros !== null && pMicros > 0) {
          const scale = Math.pow(10, dp);
          const totalMinor = Math.round((u * pMicros * scale) / 1_000_000);
          if (valInp) {
            valInp.value = minorToInputString(totalMinor, dp);
            valInp.readOnly = true;
          }
          autoTag?.classList.remove('hidden');
          if (calcPreview) {
            calcPreview.textContent = `${formatUnits(u)} × ${formatUnitPrice({ unitPriceMicros: pMicros }, ccy, dp)} = ${formatMinor(totalMinor, ccy, dp)}`;
            calcPreview.classList.remove('hidden');
          }
        } else {
          if (valInp) valInp.readOnly = false;
          autoTag?.classList.add('hidden');
          calcPreview?.classList.add('hidden');
        }
      };

      updateUnitsPricingPreview();

      unitsInp?.addEventListener('input', updateUnitsPricingPreview);
      priceInp?.addEventListener('input', updateUnitsPricingPreview);
      ccySel?.addEventListener('change', updateUnitsPricingPreview);

      modeSel?.addEventListener('change', () => {
        const nextMode = modeSel.value;
        const nextDraft = snapshotDraft();
        nextDraft.valuationMode = nextMode;
        if (nextMode === 'category_available') {
          const cashCls = classes.find((c) => /cash/i.test(c.name));
          if (cashCls) nextDraft.assetClassId = cashCls.id;
        }
        editingHoldingForm.draft = nextDraft;
        draw(container, data, ctx);
      });

      catSel?.addEventListener('change', () => {
        if (!nameInp?.value.trim() && catSel.selectedIndex > 0) {
          const optText = catSel.options[catSel.selectedIndex]?.textContent || '';
          const parts = optText.split(':');
          nameInp.value = (parts[parts.length - 1] || optText).trim();
        }
      });

      hForm.querySelector('#holding-new-class-btn')?.addEventListener('click', () => {
        const snapshot = snapshotDraft();
        openAssetClassModal({
          budgetId: budget.id,
          cls: null,
          nextSortOrder: (classes.length + 1) * 10,
          usedColors,
          onSaved: async (savedCls) => {
            if (editingHoldingForm) {
              editingHoldingForm.draft = {
                ...snapshot,
                assetClassId: savedCls?.id || snapshot.assetClassId,
              };
            }
            await render(container, ctx, { preserveDrafts: false });
          },
        });
      });

      hForm.querySelector('#holding-cancel-btn')?.addEventListener('click', () => {
        editingHoldingForm = null;
        draw(container, data, ctx);
      });

      hForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const valuationMode = modeSel?.value || 'manual';
        const name = (nameInp?.value || '').trim();
        const ticker = (tickerInp?.value || '').trim().toUpperCase();
        const assetClassId = classSel?.value || '';
        const useAccountBalance = valuationMode === 'account_balance';
        const currencyCode = valuationMode === 'category_available'
          ? (data.baseCurrency || 'USD')
          : (useAccountBalance ? (acc?.currencyCode || data.baseCurrency) : (ccySel?.value || data.baseCurrency));
        const notes = (notesInp?.value || '').trim();
        const pricePluginId = valuationMode === 'price_plugin' ? (pluginSel?.value || '') : '';
        const priceParamsJson = valuationMode === 'price_plugin' ? ((paramsInp?.value || '').trim() || '{}') : '';
        const categoryId = valuationMode === 'category_available' ? (catSel?.value || '') : '';

        if (!name) {
          errEl.textContent = 'Holding name is required.';
          errEl.classList.remove('hidden');
          return;
        }
        if (!assetClassId) {
          errEl.textContent = 'Select an asset class.';
          errEl.classList.remove('hidden');
          return;
        }
        if (valuationMode === 'live_ticker' && !ticker) {
          errEl.textContent = 'Ticker is required for Live Ticker mode.';
          errEl.classList.remove('hidden');
          return;
        }
        if (valuationMode === 'price_plugin' && !pricePluginId) {
          errEl.textContent = 'Select a Price Fetcher plugin (create one in Plugins → Price Fetchers).';
          errEl.classList.remove('hidden');
          return;
        }
        if (valuationMode === 'category_available' && !categoryId) {
          errEl.textContent = 'Select a budget category.';
          errEl.classList.remove('hidden');
          return;
        }

        let valueMinor = 0;
        let units = 0;
        let unitPriceMinor = 0;
        let unitPriceMicros = 0;
        const dp = currencyDP(currencyCode);

        if (valuationMode === 'manual') {
          const uRaw = (unitsInp?.value || '').trim();
          const pRaw = (priceInp?.value || '').trim();

          if (uRaw || pRaw) {
            const parsedU = parseUnits(uRaw);
            const parsedMicros = pRaw ? parsePriceToMicros(pRaw) : null;
            if (parsedU === null || parsedU <= 0) {
              errEl.textContent = 'Enter valid positive Units (or clear Unit Price to enter manual Total Value).';
              errEl.classList.remove('hidden');
              return;
            }
            if (parsedMicros === null || parsedMicros <= 0) {
              errEl.textContent = 'Enter a positive Unit Price (up to 6 decimals) when Units are specified.';
              errEl.classList.remove('hidden');
              return;
            }
            units = parsedU;
            unitPriceMicros = parsedMicros;
            const scale = Math.pow(10, dp);
            unitPriceMinor = Math.round((parsedMicros * scale) / 1_000_000);
            valueMinor = Math.round((units * parsedMicros * scale) / 1_000_000);
          } else {
            const parsed = parseToMinor(valInp.value, dp);
            if (parsed === null || parsed < 0) {
              errEl.textContent = 'Enter a valid non-negative holding value (or specify Units & Unit Price).';
              errEl.classList.remove('hidden');
              return;
            }
            valueMinor = parsed;
          }
        } else if (valuationMode === 'live_ticker' || valuationMode === 'price_plugin') {
          const parsedU = parseUnits((unitsInp?.value || '').trim());
          if (parsedU === null || parsedU <= 0) {
            errEl.textContent = 'Enter valid positive Units for live/plugin pricing.';
            errEl.classList.remove('hidden');
            return;
          }
          units = parsedU;
          const prev = editingHoldingForm.holding;
          const sameSource = prev
            && holdingValuationMode(prev) === valuationMode
            && String(prev.currencyCode || '').toUpperCase() === String(currencyCode || '').toUpperCase()
            && String(prev.ticker || '').trim().toUpperCase() === ticker
            && (valuationMode !== 'price_plugin' || (
              String(prev.pricePluginId || '') === pricePluginId
              && String(prev.priceParamsJson || '').trim() === priceParamsJson
            ));
          if (sameSource) {
            unitPriceMicros = Number(prev.unitPriceMicros || 0);
            unitPriceMinor = Number(prev.unitPriceMinor || 0);
            valueMinor = Number(prev.valueMinor || 0);
          }
        }

        errEl.classList.add('hidden');
        saveBtn.disabled = true;
        saveBtn.textContent = 'Saving…';
        try {
          await api.saveInvestmentHolding({
            budgetId: budget.id,
            id: editingHoldingForm.holding?.id || '',
            accountId: valuationMode === 'category_available' ? '' : (editingHoldingForm.accountId || ''),
            name,
            ticker,
            assetClassId,
            currencyCode,
            valueMinor,
            units,
            unitPriceMinor,
            unitPriceMicros,
            valuationMode,
            pricePluginId,
            priceParamsJson,
            categoryId,
            notes,
            useAccountBalance,
          });
          editingHoldingForm = null;
          showToast(`Saved holding "${name}"`, 'success');
          await ctx.onDataMutated?.({ refreshAccounts: true });
          await render(container, ctx, { preserveDrafts: true });
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save holding';
          errEl.classList.remove('hidden');
          saveBtn.disabled = false;
          saveBtn.textContent = editingHoldingForm?.holding ? 'Save Holding' : 'Add Holding';
        }
      });
    }
  }

  return { render };
}

function buildAllocationVisualHtml(classes, totalBaseMinor, baseCcy, baseDP, kindSummary) {
  if (!classes || classes.length === 0) {
    return `<div class="chart-empty">No asset classes configured yet.</div>`;
  }

  const total = Number(totalBaseMinor || 0);
  const svgW = 1000;
  const barH = 30;

  let stackedCaptionHtml = '';
  let stackedSvg = '';
  let stackedLegendHtml = '';
  if (total > 0) {
    let curX = 0;
    const activeSegs = classes.filter((c) => (c.currentBaseMinor || 0) > 0);
    const barParts = [];
    activeSegs.forEach((c, idx) => {
      const w = (c.currentBaseMinor / total) * svgW;
      const x = curX;
      curX += w;
      const tip = `${c.name} (${assetKindLabel(c.assetKind)}): ${formatMinor(c.currentBaseMinor, baseCcy, baseDP)} (${bpsToPctStr(c.currentPctBps)} vs Target ${bpsToPctStr(c.targetPctBps)})`;
      barParts.push(
        `<rect x="${x.toFixed(1)}" y="0" width="${Math.max(1, w).toFixed(1)}" height="${barH}" fill="${themeChartColor(c.color)}"><title>${escapeHtml(tip)}</title></rect>`
      );
      if (idx > 0) {
        barParts.push(
          `<line x1="${x.toFixed(1)}" y1="0" x2="${x.toFixed(1)}" y2="${barH}" stroke="var(--surface)" stroke-width="1.5" vector-effect="non-scaling-stroke" />`
        );
      }
    });
    stackedSvg = `
      <svg class="swiss-svg-chart alloc-stacked-svg" viewBox="0 0 ${svgW} ${barH}" preserveAspectRatio="none" width="100%" height="${barH}" role="img" aria-label="Portfolio asset allocation stacked bar" data-testid="alloc-stacked-svg">
        <rect x="0" y="0" width="${svgW}" height="${barH}" fill="var(--alloc-bar-bg, var(--surface-subtle))" />
        ${barParts.join('')}
      </svg>
    `;
    const segPills = activeSegs
      .map((c) => `
        <span class="alloc-bar-legend-item">
          <span class="ccy-dot" style="background: ${themeChartColor(c.color)};"></span>
          <span>${escapeHtml(c.name)}</span>
          <strong class="tabular-num">${escapeHtml(bpsToPctStr(c.currentPctBps))}</strong>
        </span>
      `).join('');
    stackedLegendHtml = `<div class="alloc-bar-legend" data-testid="alloc-bar-legend">${segPills}</div>`;
  } else {
    // Show a vivid Target Allocation preview bar with crisp separators and legend when total === 0.
    const targetSegs = classes.filter((c) => (c.targetPctBps || 0) > 0);
    const targetSum = targetSegs.reduce((acc, c) => acc + Number(c.targetPctBps || 0), 0);
    let curX = 0;
    const previewParts = [];
    if (targetSum > 0) {
      targetSegs.forEach((c, idx) => {
        const w = (Number(c.targetPctBps || 0) / targetSum) * svgW;
        const x = curX;
        curX += w;
        const tip = `${c.name} target: ${bpsToPctStr(c.targetPctBps)}`;
        previewParts.push(
          `<rect x="${x.toFixed(1)}" y="0" width="${Math.max(1, w).toFixed(1)}" height="${barH}" fill="${themeChartColor(c.color)}" fill-opacity="0.82"><title>${escapeHtml(tip)}</title></rect>`
        );
        if (idx > 0) {
          previewParts.push(
            `<line x1="${x.toFixed(1)}" y1="0" x2="${x.toFixed(1)}" y2="${barH}" stroke="var(--surface)" stroke-width="2" vector-effect="non-scaling-stroke" />`
          );
        }
      });
    }
    stackedCaptionHtml = `<div class="alloc-stacked-empty-caption" data-testid="alloc-stacked-empty-label">Target Preview · Assign holdings below to track current composition</div>`;
    stackedSvg = `
      <svg class="swiss-svg-chart alloc-stacked-svg" viewBox="0 0 ${svgW} ${barH}" preserveAspectRatio="none" width="100%" height="${barH}" role="img" aria-label="Target portfolio allocation preview" data-testid="alloc-stacked-svg">
        <rect x="0" y="0" width="${svgW}" height="${barH}" fill="var(--alloc-bar-bg, var(--surface-subtle))" />
        ${previewParts.join('')}
      </svg>
    `;
    const legendSegs = targetSegs.length > 0 ? targetSegs : classes;
    const segPills = legendSegs
      .map((c) => `
        <span class="alloc-bar-legend-item">
          <span class="ccy-dot" style="background: ${themeChartColor(c.color)};"></span>
          <span>${escapeHtml(c.name)}</span>
          <strong class="tabular-num">${escapeHtml(bpsToPctStr(c.targetPctBps))}</strong>
        </span>
      `).join('');
    stackedLegendHtml = `<div class="alloc-bar-legend" data-testid="alloc-bar-legend">${segPills}</div>`;
  }

  const fixedCurPct = Math.max(0, Math.min(100, Number(kindSummary?.fixedPctBps || 0) / 100));
  const varCurPct = Math.max(0, Math.min(100, Number(kindSummary?.variablePctBps || 0) / 100));
  const fixedTgtPct = Math.max(0, Math.min(100, Number(kindSummary?.fixedTargetBps || 0) / 100));
  const varTgtPct = Math.max(0, Math.min(100, Number(kindSummary?.variableTargetBps || 0) / 100));

  const kindSplitHtml = `
    <div class="alloc-kind-split" data-testid="alloc-kind-summary">
      <div class="alloc-kind-card alloc-kind-fixed">
        <div class="alloc-kind-top">
          <span class="kind-badge kind-badge-fixed">FIXED</span>
          <span class="micro-hint">Principal / Rate (CPF, Bonds, T-Bills, Cash)</span>
        </div>
        <div class="alloc-kind-metrics tabular-num">
          <strong>${escapeHtml(formatMinor(kindSummary?.fixedBaseMinor || 0, baseCcy, baseDP))}</strong>
          <span class="alloc-kind-pct">${fixedCurPct.toFixed(1)}% <span class="text-muted">/ ${fixedTgtPct.toFixed(1)}% target</span></span>
        </div>
      </div>
      <div class="alloc-kind-card alloc-kind-variable">
        <div class="alloc-kind-top">
          <span class="kind-badge kind-badge-variable">VARIABLE</span>
          <span class="micro-hint">Market-Value (Equities, ETFs, REITs, Alts)</span>
        </div>
        <div class="alloc-kind-metrics tabular-num">
          <strong>${escapeHtml(formatMinor(kindSummary?.variableBaseMinor || 0, baseCcy, baseDP))}</strong>
          <span class="alloc-kind-pct">${varCurPct.toFixed(1)}% <span class="text-muted">/ ${varTgtPct.toFixed(1)}% target</span></span>
        </div>
      </div>
    </div>
  `;

  // Current % vs Target % comparison rows
  const compRows = classes.map((c) => {
    const curPct = Math.max(0, Math.min(100, Number(c.currentPctBps || 0) / 100));
    const tgtPct = Math.max(0, Math.min(100, Number(c.targetPctBps || 0) / 100));
    const color = themeChartColor(c.color);
    const kind = normalizeAssetKind(c.assetKind);
    return `
      <div class="alloc-comp-row" data-testid="alloc-comp-row-${escapeAttr(c.id)}">
        <div class="alloc-comp-label">
          <span class="ccy-dot" style="background: ${color};"></span>
          <span class="alloc-comp-name">${escapeHtml(c.name)}</span>
          <span class="kind-badge kind-badge-${kind}">${assetKindLabel(kind)}</span>
        </div>
        <div class="alloc-comp-bars">
          <div class="alloc-comp-track">
            <div class="alloc-comp-fill" style="width: ${curPct.toFixed(1)}%; background: ${color};"></div>
            ${tgtPct > 0 ? `<div class="alloc-target-marker" style="left: ${tgtPct.toFixed(1)}%;" title="Target: ${tgtPct.toFixed(1)}%"></div>` : ''}
          </div>
        </div>
        <div class="alloc-comp-vals tabular-num">
          <strong>${curPct.toFixed(1)}%</strong>
          <span class="text-muted">/ ${tgtPct.toFixed(1)}%</span>
        </div>
      </div>
    `;
  }).join('');

  return `
    <div class="alloc-visual-wrap">
      ${stackedCaptionHtml}
      <div class="alloc-stacked-frame">${stackedSvg}</div>
      ${stackedLegendHtml}
      ${kindSplitHtml}
      <div class="alloc-comp-legend">
        <span class="micro-hint">Solid bar = <strong>Current %</strong> · Vertical red marker = <strong>Target %</strong></span>
      </div>
      <div class="alloc-comp-list">${compRows}</div>
    </div>
  `;
}

function openAssetClassModal({ budgetId, cls, nextSortOrder, usedColors = [], onSaved }) {
  const isEdit = Boolean(cls);
  const usedSet = new Set((usedColors || []).map((c) => String(c || '').toLowerCase()));
  const firstUnusedColor = CLASS_COLORS.find((c) => !usedSet.has(c.toLowerCase()))
    || CLASS_COLORS[nextSortOrder % CLASS_COLORS.length];
  const initColor = safeHexColor(cls?.color || firstUnusedColor);
  const initPct = cls ? (Number(cls.targetPctBps || 0) / 100).toFixed(1) : '0.0';
  const initKind = normalizeAssetKind(cls?.assetKind);
  const initFormula = String(cls?.targetFormula || '');

  const swatchHtml = CLASS_COLORS.map(
    (c) => `<button type="button" class="color-swatch-btn ${c.toLowerCase() === initColor.toLowerCase() ? 'active' : ''}" data-pick-color="${c}" style="background: ${themeChartColor(c)};" aria-label="Color ${c}"></button>`
  ).join('');

  openModal({
    title: isEdit ? 'Edit Asset Class' : 'Add Asset Class',
    kicker: '',
    width: 'sm',
    testId: 'asset-class-modal',
    bodyHtml: `
      <form id="asset-class-form" class="swiss-form" novalidate>
        <div class="field">
          <label class="field-label" for="ac-name">ASSET CLASS NAME</label>
          <input id="ac-name" type="text" class="input" placeholder="e.g. Emerging Markets, T-Bills, REITs…" value="${escapeAttr(cls?.name || '')}" required data-testid="asset-class-name-input" />
        </div>
        <div class="field-row">
          <div class="field">
            <label class="field-label" for="ac-kind">ASSET KIND</label>
            <select id="ac-kind" class="select" data-testid="asset-class-kind-select">
              <option value="variable" ${initKind === 'variable' ? 'selected' : ''}>Variable (Market Value — Equities, ETFs, REITs)</option>
              <option value="fixed" ${initKind === 'fixed' ? 'selected' : ''}>Fixed (Principal / Rate — CPF, T-Bills, Cash)</option>
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="ac-target">TARGET ALLOCATION (%)</label>
            <input id="ac-target" type="text" inputmode="decimal" class="input mono-num" value="${escapeAttr(initPct)}" data-testid="asset-class-target-input" />
          </div>
        </div>
        <div class="field">
          <label class="field-label" for="ac-formula">TARGET FORMULA (OPTIONAL)</label>
          <input id="ac-formula" type="text" class="input mono-text" placeholder="e.g. 110 - age, 0, or leave blank for Auto-split" value="${escapeAttr(initFormula)}" data-testid="asset-class-formula-input" />
        </div>
        <div class="field">
          <span class="field-label">ACCENT COLOR</span>
          <div class="color-swatch-grid">${swatchHtml}</div>
          <input type="hidden" id="ac-color" value="${escapeAttr(initColor)}" />
        </div>
        <div class="inline-error hidden" id="ac-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="asset-class-form" class="btn btn-primary" data-testid="asset-class-submit-btn">${isEdit ? 'Save Changes' : 'Add Asset Class'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const colorInp = card.querySelector('#ac-color');
      card.querySelectorAll('[data-pick-color]').forEach((b) => {
        b.addEventListener('click', () => {
          const hex = b.getAttribute('data-pick-color');
          colorInp.value = hex;
          card.querySelectorAll('[data-pick-color]').forEach((x) => x.classList.toggle('active', x === b));
        });
      });

      const nameInput = card.querySelector('#ac-name');
      const kindSelect = card.querySelector('#ac-kind');
      const formulaInput = card.querySelector('#ac-formula');
      const errEl = card.querySelector('#ac-error');
      const submitBtn = card.querySelector('[data-testid="asset-class-submit-btn"]');
      nameInput?.focus();

      card.querySelector('#asset-class-form')?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = nameInput.value.trim();
        const assetKind = normalizeAssetKind(kindSelect?.value);
        const formula = (formulaInput?.value || '').trim();
        const pct = Number.parseFloat(card.querySelector('#ac-target').value.replace(/,/g, '.').trim() || '0');
        if (!name) {
          errEl.textContent = 'Asset class name is required.';
          errEl.classList.remove('hidden');
          return;
        }
        if (!Number.isFinite(pct) || pct < 0 || pct > 100) {
          errEl.textContent = 'Target % must be between 0 and 100.';
          errEl.classList.remove('hidden');
          return;
        }
        if (formula) {
          const check = evaluateTargetFormulaJS(formula, 35);
          if (!check.ok) {
            errEl.textContent = `Invalid formula: ${check.error}`;
            errEl.classList.remove('hidden');
            return;
          }
        }
        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        try {
          const saved = await api.saveAssetClass(
            budgetId,
            cls?.id || '',
            name,
            colorInp.value,
            Math.round(pct * 100),
            cls?.sortOrder ?? nextSortOrder,
            assetKind,
            formula
          );
          showToast(isEdit ? `Updated "${name}"` : `Added asset class "${name}"`, 'success');
          close();
          await onSaved(saved);
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save asset class';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
        }
      });
    },
  });
}
