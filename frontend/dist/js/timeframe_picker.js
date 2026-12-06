/**
 * Shared Shared Timeframe Picker Popover (`timeframe_picker.js`).
 * Used in both Analytics (`reports_view.js`) and Transactions (`accounts_view.js`).
 * WKWebView-safe: uses standard `<select>` dropdowns for From / Through Month & Year.
 */

import { escapeHtml, escapeAttr, formatMonthLabel, shiftMonth, currentYearMonth } from './format.js';
import { closeActiveCustomSelect } from './custom_select.js';
import { closeActiveCustomDate } from './custom_date.js';

const MONTH_OPTIONS = [
  { val: '01', label: 'Jan' },
  { val: '02', label: 'Feb' },
  { val: '03', label: 'Mar' },
  { val: '04', label: 'Apr' },
  { val: '05', label: 'May' },
  { val: '06', label: 'Jun' },
  { val: '07', label: 'Jul' },
  { val: '08', label: 'Aug' },
  { val: '09', label: 'Sep' },
  { val: '10', label: 'Oct' },
  { val: '11', label: 'Nov' },
  { val: '12', label: 'Dec' },
];

export const TIMEFRAME_PRESETS = [
  { id: 'this_month', label: 'This Month' },
  { id: 'last_3m', label: 'Latest 3 Months' },
  { id: 'last_6m', label: 'Latest 6 Months' },
  { id: 'last_12m', label: 'Latest 12 Months' },
  { id: 'this_year', label: 'This Year' },
  { id: 'last_year', label: 'Last Year' },
  { id: 'all', label: 'All Dates' },
];

export function isValidYM(ym) {
  return typeof ym === 'string' && /^\d{4}-(0[1-9]|1[0-2])$/.test(ym);
}

export function normalizeAnchorMonth(anchorMonth) {
  return isValidYM(anchorMonth) ? anchorMonth : currentYearMonth();
}

export function resolveTimeframePreset(presetId, anchorMonth) {
  const anchor = normalizeAnchorMonth(anchorMonth);
  const anchorYear = Number.parseInt(anchor.slice(0, 4), 10);

  switch (presetId) {
    case 'this_month':
      return { mode: 'range', from: anchor, through: anchor, preset: 'this_month' };
    case 'last_3m':
      return { mode: 'range', from: shiftMonth(anchor, -2), through: anchor, preset: 'last_3m' };
    case 'last_6m':
      return { mode: 'range', from: shiftMonth(anchor, -5), through: anchor, preset: 'last_6m' };
    case 'last_12m':
      return { mode: 'range', from: shiftMonth(anchor, -11), through: anchor, preset: 'last_12m' };
    case 'this_year':
      return { mode: 'range', from: `${anchorYear}-01`, through: `${anchorYear}-12`, preset: 'this_year' };
    case 'last_year':
      return { mode: 'range', from: `${anchorYear - 1}-01`, through: `${anchorYear - 1}-12`, preset: 'last_year' };
    case 'all':
    default:
      return { mode: 'all', from: '', through: '', preset: 'all' };
  }
}

export function formatTimeframeLabel(tf) {
  if (!tf || tf.mode === 'all' || (!isValidYM(tf.from) && !isValidYM(tf.through))) {
    return 'All Dates';
  }
  const from = isValidYM(tf.from) ? tf.from : tf.through;
  const through = isValidYM(tf.through) ? tf.through : tf.from;
  if (from === through) {
    return formatMonthLabel(from);
  }
  return `${formatMonthLabel(from)} – ${formatMonthLabel(through)}`;
}

export function renderTimeframeTriggerHtml({
  tf,
  id = '',
  testId = 'timeframe-trigger',
  className = '',
  ariaLabel = 'Select timeframe',
}) {
  const label = formatTimeframeLabel(tf);
  const mode = tf?.mode === 'range' && (isValidYM(tf.from) || isValidYM(tf.through)) ? 'range' : 'all';
  const from = mode === 'range' ? (tf.from || '') : '';
  const through = mode === 'range' ? (tf.through || '') : '';
  return `
    <button
      type="button"
      ${id ? `id="${escapeAttr(id)}"` : ''}
      class="tf-trigger-btn ${mode === 'range' ? 'tf-trigger-active' : ''} ${escapeAttr(className)}"
      data-testid="${escapeAttr(testId)}"
      data-mode="${escapeAttr(mode)}"
      data-from="${escapeAttr(from)}"
      data-through="${escapeAttr(through)}"
      aria-haspopup="dialog"
      aria-expanded="false"
      aria-label="${escapeAttr(ariaLabel)}"
    >
      <span class="tf-trigger-label">${escapeHtml(label)}</span>
      <span class="tf-trigger-caret" aria-hidden="true">▾</span>
    </button>
  `;
}

let activePopoverCleanup = null;

export function closeActiveTimeframePopover() {
  closeActiveCustomSelect();
  closeActiveCustomDate();
  if (typeof activePopoverCleanup === 'function') {
    const fn = activePopoverCleanup;
    activePopoverCleanup = null;
    fn();
  }
}

function collectYears(availableMonths, anchorMonth, draftFrom, draftThrough) {
  const anchorYear = Number.parseInt(normalizeAnchorMonth(anchorMonth).slice(0, 4), 10);
  let minY = anchorYear - 5;
  let maxY = anchorYear + 1;

  const inspect = (ym) => {
    if (!isValidYM(ym)) return;
    const y = Number.parseInt(ym.slice(0, 4), 10);
    if (y >= 1900 && y <= 2200) {
      if (y < minY) minY = y;
      if (y > maxY) maxY = y;
    }
  };

  (availableMonths || []).forEach(inspect);
  inspect(draftFrom);
  inspect(draftThrough);

  const years = [];
  for (let y = maxY; y >= minY; y -= 1) {
    years.push(String(y));
  }
  return years;
}

/**
 * Opens the classic-style Timeframe Picker Popover anchored to `triggerEl`.
 */
export function openTimeframePopover({
  triggerEl,
  tf,
  anchorMonth,
  availableMonths = [],
  align = 'right',
  testIdPrefix = 'timeframe',
  onApply,
}) {
  if (!triggerEl) return;

  // Toggle off if clicking the same trigger while already open
  const existingForTrigger = document.querySelector(`.tf-popover[data-anchor-id="${CSS.escape(triggerEl.id || testIdPrefix)}"]`);
  if (existingForTrigger) {
    closeActiveTimeframePopover();
    return;
  }

  closeActiveTimeframePopover();

  const anchor = normalizeAnchorMonth(anchorMonth);
  const initMode = tf?.mode === 'range' && isValidYM(tf.from) && isValidYM(tf.through) ? 'range' : 'all';
  const defaultRange = resolveTimeframePreset('last_12m', anchor);

  let draft = {
    mode: initMode,
    from: initMode === 'range' ? tf.from : defaultRange.from,
    through: initMode === 'range' ? tf.through : defaultRange.through,
    preset: tf?.preset || (initMode === 'all' ? 'all' : 'custom'),
  };

  const popover = document.createElement('div');
  popover.className = 'tf-popover';
  popover.setAttribute('role', 'dialog');
  popover.setAttribute('aria-label', 'Select timeframe');
  popover.setAttribute('data-testid', `${testIdPrefix}-popover`);
  popover.setAttribute('data-anchor-id', triggerEl.id || testIdPrefix);

  const renderInner = () => {
    const years = collectYears(availableMonths, anchor, draft.from, draft.through);
    const [fromY, fromM] = (isValidYM(draft.from) ? draft.from : anchor).split('-');
    const [thruY, thruM] = (isValidYM(draft.through) ? draft.through : anchor).split('-');
    const isAll = draft.mode === 'all';

    const presetBtns = TIMEFRAME_PRESETS.map((p) => `
      <button
        type="button"
        class="tf-preset-btn ${p.id === 'all' ? 'tf-preset-full' : ''} ${draft.preset === p.id ? 'active' : ''}"
        data-tf-preset="${escapeAttr(p.id)}"
        data-testid="${escapeAttr(testIdPrefix)}-preset-${escapeAttr(p.id)}"
      >${escapeHtml(p.label)}</button>
    `).join('');

    const monthOpts = (sel) => MONTH_OPTIONS.map(
      (m) => `<option value="${m.val}" ${m.val === sel ? 'selected' : ''}>${m.label}</option>`
    ).join('');

    const yearOpts = (sel) => years.map(
      (y) => `<option value="${y}" ${y === sel ? 'selected' : ''}>${y}</option>`
    ).join('');

    popover.innerHTML = `
      <div class="tf-popover-section">
        <div class="micro-label">QUICK PRESETS</div>
        <div class="tf-presets-grid">${presetBtns}</div>
      </div>
      <div class="tf-popover-section tf-custom-section ${isAll ? 'tf-custom-dim' : ''}">
        <div class="micro-label">CUSTOM RANGE</div>
        <div class="tf-custom-row">
          <label class="tf-row-label" for="${escapeAttr(testIdPrefix)}-from-month">From</label>
          <div class="tf-select-pair">
            <select id="${escapeAttr(testIdPrefix)}-from-month" class="select select-sm tf-month-sel" data-testid="${escapeAttr(testIdPrefix)}-from-month" aria-label="From month">
              ${monthOpts(fromM)}
            </select>
            <select id="${escapeAttr(testIdPrefix)}-from-year" class="select select-sm tf-year-sel" data-testid="${escapeAttr(testIdPrefix)}-from-year" aria-label="From year">
              ${yearOpts(fromY)}
            </select>
          </div>
        </div>
        <div class="tf-custom-row">
          <label class="tf-row-label" for="${escapeAttr(testIdPrefix)}-through-month">Through</label>
          <div class="tf-select-pair">
            <select id="${escapeAttr(testIdPrefix)}-through-month" class="select select-sm tf-month-sel" data-testid="${escapeAttr(testIdPrefix)}-through-month" aria-label="Through month">
              ${monthOpts(thruM)}
            </select>
            <select id="${escapeAttr(testIdPrefix)}-through-year" class="select select-sm tf-year-sel" data-testid="${escapeAttr(testIdPrefix)}-through-year" aria-label="Through year">
              ${yearOpts(thruY)}
            </select>
          </div>
        </div>
      </div>
      <div class="tf-popover-footer">
        <span class="tf-preview-text mono-meta">${escapeHtml(formatTimeframeLabel(draft))}</span>
        <div class="tf-footer-btns">
          <button type="button" class="btn btn-ghost btn-sm" data-tf-cancel data-testid="${escapeAttr(testIdPrefix)}-cancel">Cancel</button>
          <button type="button" class="btn btn-primary btn-sm" data-tf-done data-testid="${escapeAttr(testIdPrefix)}-done">Done</button>
        </div>
      </div>
    `;

    // Bind preset clicks
    popover.querySelectorAll('[data-tf-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const presetId = btn.getAttribute('data-tf-preset');
        const resolved = resolveTimeframePreset(presetId, anchor);
        if (resolved.mode === 'all') {
          draft = {
            ...draft,
            mode: 'all',
            preset: 'all',
          };
        } else {
          draft = resolved;
        }
        renderInner();
      });
    });

    const fromMSel = popover.querySelector(`#${CSS.escape(testIdPrefix)}-from-month`);
    const fromYSel = popover.querySelector(`#${CSS.escape(testIdPrefix)}-from-year`);
    const thruMSel = popover.querySelector(`#${CSS.escape(testIdPrefix)}-through-month`);
    const thruYSel = popover.querySelector(`#${CSS.escape(testIdPrefix)}-through-year`);

    const onFromChange = () => {
      const nextFrom = `${fromYSel.value}-${fromMSel.value}`;
      let nextThru = isValidYM(draft.through) ? draft.through : nextFrom;
      if (nextFrom > nextThru) nextThru = nextFrom;
      draft = { mode: 'range', from: nextFrom, through: nextThru, preset: 'custom' };
      renderInner();
    };

    const onThruChange = () => {
      const nextThru = `${thruYSel.value}-${thruMSel.value}`;
      let nextFrom = isValidYM(draft.from) ? draft.from : nextThru;
      if (nextThru < nextFrom) nextFrom = nextThru;
      draft = { mode: 'range', from: nextFrom, through: nextThru, preset: 'custom' };
      renderInner();
    };

    fromMSel?.addEventListener('change', onFromChange);
    fromYSel?.addEventListener('change', onFromChange);
    thruMSel?.addEventListener('change', onThruChange);
    thruYSel?.addEventListener('change', onThruChange);

    popover.querySelector('[data-tf-cancel]')?.addEventListener('click', () => {
      closeActiveTimeframePopover();
    });

    popover.querySelector('[data-tf-done]')?.addEventListener('click', () => {
      const result = draft.mode === 'all'
        ? { mode: 'all', from: '', through: '', preset: 'all' }
        : { mode: 'range', from: draft.from, through: draft.through, preset: draft.preset };
      closeActiveTimeframePopover();
      onApply?.(result);
    });
  };

  renderInner();
  document.body.appendChild(popover);
  triggerEl.setAttribute('aria-expanded', 'true');

  // Position fixed relative to viewport so overflow:hidden parents never clip it
  const positionPopover = () => {
    if (!triggerEl.isConnected) {
      closeActiveTimeframePopover();
      return;
    }
    const rect = triggerEl.getBoundingClientRect();
    const popW = popover.offsetWidth || 320;
    const popH = popover.offsetHeight || 280;
    const pad = 8;

    let left = align === 'left' ? rect.left : rect.right - popW;
    if (left + popW > window.innerWidth - pad) {
      left = window.innerWidth - popW - pad;
    }
    if (left < pad) left = pad;

    let top = rect.bottom + 6;
    if (top + popH > window.innerHeight - pad && rect.top - popH - 6 >= pad) {
      top = rect.top - popH - 6;
    }

    popover.style.left = `${Math.round(left)}px`;
    popover.style.top = `${Math.round(top)}px`;
  };
  positionPopover();

  const onOutsideClick = (e) => {
    if (popover.contains(e.target) || triggerEl.contains(e.target)) return;
    if (e.target && typeof e.target.closest === 'function' && e.target.closest('.huey-select-popover')) return;
    closeActiveTimeframePopover();
  };
  const onKeyDown = (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      closeActiveTimeframePopover();
      triggerEl.focus();
    }
  };
  const onResize = () => positionPopover();

  // Defer click listener by 1 tick so the opening click doesn't immediately close it
  const timerId = setTimeout(() => {
    document.addEventListener('mousedown', onOutsideClick);
  }, 0);
  document.addEventListener('keydown', onKeyDown);
  window.addEventListener('resize', onResize);
  document.addEventListener('scroll', onResize, true);

  activePopoverCleanup = () => {
    clearTimeout(timerId);
    document.removeEventListener('mousedown', onOutsideClick);
    document.removeEventListener('keydown', onKeyDown);
    window.removeEventListener('resize', onResize);
    document.removeEventListener('scroll', onResize, true);
    triggerEl.setAttribute('aria-expanded', 'false');
    popover.remove();
  };
}
