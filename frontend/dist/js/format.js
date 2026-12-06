/**
 * Formatting, escaping, parsing, and security utilities for Huey Finance.
 * Zero XSS: every untrusted string MUST pass through escapeHtml() before innerHTML,
 * or be assigned via textContent.
 */

const HTML_ESCAPE_MAP = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#39;',
  '`': '&#96;',
};

export function escapeHtml(value) {
  if (value === null || value === undefined) return '';
  return String(value).replace(/[&<>"'`]/g, (ch) => HTML_ESCAPE_MAP[ch]);
}

export function escapeAttr(value) {
  return escapeHtml(value);
}

const ZERO_DP_CURRENCIES = new Set(['JPY', 'KRW', 'VND', 'CLP', 'ISK', 'PYG', 'RWF', 'UGX', 'XAF', 'XOF', 'XPF']);
const THREE_DP_CURRENCIES = new Set(['BHD', 'IQD', 'JOD', 'KWD', 'LYD', 'OMR', 'TND']);

/**
 * ISO 4217 minor-unit decimal places (1:1 parity with Go `vault.CurrencyDecimalPlaces`).
 */
export function currencyDecimalPlaces(code) {
  const c = String(code || 'USD').trim().toUpperCase();
  if (ZERO_DP_CURRENCIES.has(c)) return 0;
  if (THREE_DP_CURRENCIES.has(c)) return 3;
  return 2;
}

/**
 * Snap near-zero milliunit values (|milliunits| < 5, i.e. < $0.005) to exact 0
 * so we NEVER render "-0.00" or flag sub-cent floating/FX dust as overspent.
 */
export function snapZeroCents(milliunits) {
  const n = Number(milliunits || 0);
  if (!Number.isFinite(n) || Math.abs(n) < 5) return 0;
  return n;
}

export function isNegativeCents(milliunits) {
  return snapZeroCents(milliunits) < 0;
}

export function isPositiveCents(milliunits) {
  return snapZeroCents(milliunits) > 0;
}

/**
 * Format milliunits (1000 = 1.00) into a crisp Swiss-formatted currency string.
 * Normalizes |value| < 0.005 to 0 so "-0.00" is never rendered.
 * Examples:
 *   formatMoney(1250500, 'CHF') -> "CHF 1,250.50"
 *   formatMoney(-45000, 'USD')  -> "−USD 45.00"
 */
export function formatMoney(milliunits, currencyCode = 'USD', options = {}) {
  const { showCode = true, showPlus = false } = options;
  const raw = Number(milliunits || 0) / 1000;
  const num = (!Number.isFinite(raw) || Math.abs(raw) < 0.005) ? 0 : raw;
  const isNeg = num < 0;
  const abs = Math.abs(num);

  // Format with comma thousands and 2 decimals (clean Swiss tabular readability)
  const formatted = abs.toLocaleString('en-US', {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  });

  const sign = isNeg ? '−' : (showPlus && abs > 0 ? '+' : '');
  const code = (currencyCode || 'USD').toUpperCase();
  if (!showCode) {
    return `${sign}${formatted}`;
  }
  return `${sign}${code} ${formatted}`;
}

/**
 * Format milliunits as plain editable decimal string (e.g. 1250500 -> "1250.50").
 * Never produces "-0.00".
 */
export function milliunitsToDecimalInput(milliunits) {
  const raw = Number(milliunits || 0) / 1000;
  const num = (!Number.isFinite(raw) || Math.abs(raw) < 0.005) ? 0 : raw;
  return num.toFixed(2);
}

/**
 * Parse a user-entered monetary string (supports commas, spaces, Swiss apostrophes, optional minus)
 * into integer milliunits (1000 = 1.00). Returns null if invalid.
 */
export function parseMoneyToMilliunits(raw) {
  if (raw === null || raw === undefined) return null;
  let cleaned = String(raw).trim();
  if (cleaned === '') return 0;

  // Normalize unicode minus and strip currency letters/spaces/apostrophes
  cleaned = cleaned.replace(/[−–—]/g, '-');
  cleaned = cleaned.replace(/[A-Za-z$€£¥₹\s'’]/g, '');

  // Handle European comma decimal if single comma and no dot (e.g. "125,50")
  if (cleaned.includes(',') && !cleaned.includes('.')) {
    const parts = cleaned.split(',');
    if (parts.length === 2 && parts[1].length <= 2) {
      cleaned = `${parts[0]}.${parts[1]}`;
    } else {
      cleaned = cleaned.replace(/,/g, '');
    }
  } else {
    cleaned = cleaned.replace(/,/g, '');
  }

  if (!/^-?\d*(\.\d*)?$/.test(cleaned) || cleaned === '-' || cleaned === '.' || cleaned === '-.') {
    return null;
  }

  const parsed = Number.parseFloat(cleaned);
  if (!Number.isFinite(parsed) || Math.abs(parsed) > 1e12) return null;
  return Math.round(parsed * 1000);
}

/**
 * Safe recursive-descent arithmetic evaluator for Budgeted cell inline editing.
 * Zero eval() / new Function().
 *
 * Supported forms:
 * - Relative to current value `cur` when starting with +, -, *, / (e.g. "+0.75", "-0.21", "*2", "/2")
 * - Explicit absolute value/expression when starting with "=" (e.g. "=-50", "=100+25.50")
 * - Full expressions with +, -, *, / and parentheses (e.g. "100 + 25.50 - 10", "(50+20)/2")
 * - Plain numbers (e.g. "120.50")
 *
 * Final result is snapped to exact integer cents (`snapZeroCents`, never -0.00).
 */
export function evaluateBudgetExpression(rawInput, currentMilliunits = 0) {
  const curSnapped = snapZeroCents(currentMilliunits);
  const curNum = curSnapped / 1000;
  const curStr = milliunitsToDecimalInput(curSnapped);

  const trimmed = String(rawInput ?? '').trim();
  if (trimmed === '') {
    return { ok: true, milliunits: 0, isRelative: false, isExpr: false, isUnchanged: curSnapped === 0, displayExpr: '0.00' };
  }

  // If user didn't modify the pre-filled value (important for negative current values like "-50.00")
  if (trimmed === curStr) {
    return { ok: true, milliunits: curSnapped, isRelative: false, isExpr: false, isUnchanged: true, displayExpr: curStr };
  }

  // Normalize unicode math glyphs & whitespace
  let norm = trimmed
    .replace(/[−–—]/g, '-')
    .replace(/[×✕]/g, '*')
    .replace(/[÷]/g, '/')
    .replace(/[$€£¥₹'’_\s]/g, '');

  // Handle single European decimal comma when no dot is present and no other commas
  if (norm.includes(',') && !norm.includes('.')) {
    const commaParts = norm.split(',');
    if (commaParts.length === 2 && /^\d{1,2}$/.test(commaParts[1])) {
      norm = `${commaParts[0]}.${commaParts[1]}`;
    } else {
      norm = norm.replace(/,/g, '');
    }
  } else {
    norm = norm.replace(/,/g, '');
  }

  if (norm === '') {
    return { ok: true, milliunits: 0, isRelative: false, isExpr: false, isUnchanged: curSnapped === 0, displayExpr: '0.00' };
  }

  let isExplicitAbs = false;
  let isRelative = false;
  let exprToEval = norm;
  let displayPrefix = '';

  if (norm.startsWith('=')) {
    isExplicitAbs = true;
    exprToEval = norm.slice(1);
    if (!exprToEval) {
      return { ok: false, error: 'Incomplete expression' };
    }
  } else if (/^[+\-*/]/.test(norm)) {
    isRelative = true;
    const op = norm[0];
    const rhs = norm.slice(1);
    if (!rhs) {
      return { ok: false, error: 'Enter amount after operator' };
    }
    const opGlyph = op === '-' ? '−' : (op === '*' ? '×' : (op === '/' ? '÷' : '+'));
    displayPrefix = `${curStr} ${opGlyph} ${rhs.replace(/\*/g, '×').replace(/\//g, '÷')}`;
    exprToEval = `(${curNum})${op}${rhs}`;
  }

  // Tokenize strictly (digits, dot, +, -, *, /, parens only)
  const tokens = [];
  let i = 0;
  while (i < exprToEval.length) {
    const ch = exprToEval[i];
    if ((ch >= '0' && ch <= '9') || ch === '.') {
      const start = i;
      let dotCount = 0;
      while (i < exprToEval.length && ((exprToEval[i] >= '0' && exprToEval[i] <= '9') || exprToEval[i] === '.')) {
        if (exprToEval[i] === '.') dotCount += 1;
        i += 1;
      }
      const numStr = exprToEval.slice(start, i);
      if (dotCount > 1 || numStr === '.') {
        return { ok: false, error: 'Invalid number' };
      }
      const val = Number.parseFloat(numStr);
      if (!Number.isFinite(val)) {
        return { ok: false, error: 'Invalid number' };
      }
      tokens.push({ type: 'num', value: val });
    } else if (ch === '+' || ch === '-' || ch === '*' || ch === '/' || ch === '(' || ch === ')') {
      tokens.push({ type: 'op', value: ch });
      i += 1;
    } else {
      return { ok: false, error: 'Invalid expression' };
    }
  }

  if (tokens.length === 0) {
    return { ok: false, error: 'Invalid expression' };
  }

  // Recursive-descent parser with bounded recursion depth
  let pos = 0;
  let depth = 0;
  const MAX_DEPTH = 32;
  let divByZero = false;

  const peek = () => tokens[pos] || null;
  const consume = () => tokens[pos++];

  function parseExpr() {
    let left = parseTerm();
    if (left === null) return null;
    while (peek() && peek().type === 'op' && (peek().value === '+' || peek().value === '-')) {
      const op = consume().value;
      const right = parseTerm();
      if (right === null) return null;
      left = op === '+' ? left + right : left - right;
    }
    return left;
  }

  function parseTerm() {
    let left = parseUnary();
    if (left === null) return null;
    while (peek() && peek().type === 'op' && (peek().value === '*' || peek().value === '/')) {
      const op = consume().value;
      const right = parseUnary();
      if (right === null) return null;
      if (op === '/') {
        if (Math.abs(right) < 1e-12) {
          divByZero = true;
          return null;
        }
        left = left / right;
      } else {
        left = left * right;
      }
    }
    return left;
  }

  function parseUnary() {
    depth += 1;
    if (depth > MAX_DEPTH) {
      depth -= 1;
      return null;
    }
    let res = null;
    if (peek() && peek().type === 'op' && (peek().value === '+' || peek().value === '-')) {
      const op = consume().value;
      const val = parseUnary();
      res = val === null ? null : (op === '-' ? -val : val);
    } else {
      res = parsePrimary();
    }
    depth -= 1;
    return res;
  }

  function parsePrimary() {
    const tok = peek();
    if (!tok) return null;
    if (tok.type === 'num') {
      consume();
      return tok.value;
    }
    if (tok.type === 'op' && tok.value === '(') {
      consume();
      const inner = parseExpr();
      if (inner === null) return null;
      const close = peek();
      if (!close || close.type !== 'op' || close.value !== ')') return null;
      consume();
      return inner;
    }
    return null;
  }

  const result = parseExpr();
  if (divByZero) {
    return { ok: false, error: 'Division by zero' };
  }
  if (result === null || pos !== tokens.length || !Number.isFinite(result) || Math.abs(result) > 1e12) {
    return { ok: false, error: 'Invalid expression' };
  }

  const snappedCents = Math.round(result * 100);
  const milliunits = snapZeroCents(snappedCents * 10);
  const absBody = isExplicitAbs ? exprToEval : norm;
  const hasInnerOps = /[+\-*/()]/.test(absBody.replace(/^[+-]/, ''));
  const isExpr = isRelative || hasInnerOps;
  const prettyNorm = absBody
    .replace(/\*/g, ' × ')
    .replace(/\//g, ' ÷ ')
    .replace(/([\d)])\+/g, '$1 + ')
    .replace(/([\d)])-/g, '$1 − ');

  return {
    ok: true,
    milliunits,
    isRelative,
    isExplicitAbs,
    isExpr,
    isUnchanged: false,
    displayExpr: isRelative ? displayPrefix : prettyNorm,
  };
}

const MONTH_NAMES = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const MONTH_NAMES_FULL = [
  'January', 'February', 'March', 'April', 'May', 'June',
  'July', 'August', 'September', 'October', 'November', 'December',
];

export function formatMonthLabel(ym, full = false) {
  if (!ym || !/^\d{4}-\d{2}$/.test(ym)) return ym || '—';
  const [yearStr, monthStr] = ym.split('-');
  const idx = Number.parseInt(monthStr, 10) - 1;
  if (idx < 0 || idx > 11) return ym;
  const list = full ? MONTH_NAMES_FULL : MONTH_NAMES;
  return `${list[idx]} ${yearStr}`;
}

export function shiftMonth(ym, delta) {
  if (!ym || !/^\d{4}-\d{2}$/.test(ym)) {
    const now = new Date();
    return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}`;
  }
  const [y, m] = ym.split('-').map((n) => Number.parseInt(n, 10));
  const d = new Date(Date.UTC(y, m - 1 + delta, 1));
  return `${d.getUTCFullYear()}-${String(d.getUTCMonth() + 1).padStart(2, '0')}`;
}

export function currentYearMonth() {
  const now = new Date();
  return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}`;
}

export function todayISO() {
  const now = new Date();
  return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`;
}

export function formatBytes(bytes) {
  const n = Number(bytes || 0);
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(2)} MB`;
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

export function formatDateTime(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  const y = d.getFullYear();
  const m = MONTH_NAMES[d.getMonth()];
  const day = String(d.getDate()).padStart(2, '0');
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  return `${day} ${m} ${y} · ${hh}:${mm}`;
}

export function formatCount(n) {
  return Number(n || 0).toLocaleString('en-US');
}

/**
 * Evaluates password strength for the Swiss 4-bar meter.
 * Returns { score: 0..4, label: string, level: 'empty'|'weak'|'fair'|'good'|'strong' }
 */
export function evaluatePasswordStrength(pw) {
  const s = String(pw || '');
  if (!s.length) return { score: 0, label: 'Enter passphrase', level: 'empty' };
  if (s.length < 8) return { score: 1, label: 'Too short (min 8 chars)', level: 'weak' };

  let pts = 1;
  if (s.length >= 12) pts += 1;
  if (/[a-z]/.test(s) && /[A-Z]/.test(s)) pts += 1;
  if (/\d/.test(s)) pts += 0.5;
  if (/[^A-Za-z0-9]/.test(s)) pts += 0.5;
  if (s.length >= 18) pts += 1;

  const score = Math.min(4, Math.max(1, Math.round(pts)));
  const map = {
    1: { label: 'Weak', level: 'weak' },
    2: { label: 'Fair', level: 'fair' },
    3: { label: 'Strong', level: 'good' },
    4: { label: 'Vault-Grade', level: 'strong' },
  };
  return { score, ...map[score] };
}

export function accountTypeLabel(type) {
  const labels = {
    Checking: 'Checking',
    Savings: 'Savings',
    CreditCard: 'Credit Card',
    Cash: 'Cash',
    InvestmentAccount: 'Investment',
    RealEstate: 'Real Estate',
    OtherAsset: 'Asset',
    OtherLiability: 'Liability',
    MerchantAccount: 'Merchant',
    LineOfCredit: 'Line of Credit',
    Mortgage: 'Mortgage',
  };
  return labels[type] || type || 'Account';
}
