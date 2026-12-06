/**
 * Universal WKWebView-Safe RFC3339 Custom Date Picker (`custom_date.js`).
 * Progressively enhances all `<input type="date">` elements across the app via
 * MutationObserver into strict `YYYY-MM-DD` text inputs paired with a compact,
 * viewport-clamped, theme-native calendar popover.
 */

const CALENDAR_SVG = `<svg class="huey-date-icon" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="3" width="12" height="11" rx="1.5"/><path d="M5 1.5v3M11 1.5v3M2 6.5h12"/></svg>`;
const ISO_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const WEEKDAYS = ['Mo', 'Tu', 'We', 'Th', 'Fr', 'Sa', 'Su'];

const upgradedMap = new WeakMap(); // HTMLInputElement -> { wrap, trigger, lastValid }

let activeState = null; // { inputEl, wrap, popover, viewYear, viewMonth, cleanup }
let globalObserver = null;

export function parseISODate(str) {
  const m = ISO_DATE_RE.exec(String(str || '').trim());
  if (!m) return null;
  const y = Number(m[1]);
  const mo = Number(m[2]);
  const d = Number(m[3]);
  if (mo < 1 || mo > 12 || d < 1 || d > 31) return null;
  const dt = new Date(Date.UTC(y, mo - 1, d));
  if (dt.getUTCFullYear() !== y || dt.getUTCMonth() !== mo - 1 || dt.getUTCDate() !== d) {
    return null;
  }
  return { y, m: mo, d };
}

export function formatISODate(y, m, d) {
  return `${String(y).padStart(4, '0')}-${String(m).padStart(2, '0')}-${String(d).padStart(2, '0')}`;
}

function todayISODate() {
  const now = new Date();
  return formatISODate(now.getFullYear(), now.getMonth() + 1, now.getDate());
}

function shiftISODate(str, deltaDays) {
  const parsed = parseISODate(str) || parseISODate(todayISODate());
  const dt = new Date(Date.UTC(parsed.y, parsed.m - 1, parsed.d + deltaDays));
  return formatISODate(dt.getUTCFullYear(), dt.getUTCMonth() + 1, dt.getUTCDate());
}

export function closeActiveCustomDate() {
  if (!activeState) return;
  const { inputEl, popover, cleanup } = activeState;
  activeState = null;
  cleanup?.();
  popover?.remove();
  if (inputEl) {
    inputEl.setAttribute('aria-expanded', 'false');
    inputEl.classList.remove('is-open');
  }
}

function positionPopover(anchor, popover) {
  const rect = anchor.getBoundingClientRect();
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const popRect = popover.getBoundingClientRect();
  const popW = popRect.width || 244;
  const popH = popRect.height || 268;

  const spaceBelow = vh - rect.bottom - 8;
  const spaceAbove = rect.top - 8;
  const openAbove = spaceBelow < popH && spaceAbove > spaceBelow;

  let top = openAbove ? Math.max(8, rect.top - popH - 4) : Math.min(vh - popH - 8, rect.bottom + 4);
  if (top < 8) top = 8;

  let left = rect.left;
  if (left + popW > vw - 8) {
    left = Math.max(8, vw - popW - 8);
  }

  popover.style.top = `${Math.round(top)}px`;
  popover.style.left = `${Math.round(left)}px`;
  popover.classList.toggle('is-flipped', openAbove);
}

function renderCalendarPopover(stateObj) {
  const { inputEl, popover, viewYear, viewMonth } = stateObj;
  const selectedIso = parseISODate(inputEl.value) ? inputEl.value.trim() : '';
  const todayIso = todayISODate();
  const monthLabel = `${String(viewYear).padStart(4, '0')}-${String(viewMonth).padStart(2, '0')}`;

  // Monday-first grid: JS getUTCDay() returns 0=Sun..6=Sat -> convert to 0=Mon..6=Sun
  const firstDow = (new Date(Date.UTC(viewYear, viewMonth - 1, 1)).getUTCDay() + 6) % 7;
  const startUtc = Date.UTC(viewYear, viewMonth - 1, 1 - firstDow);

  let daysHtml = '';
  for (let i = 0; i < 42; i += 1) {
    const dt = new Date(startUtc + i * 86400000);
    const y = dt.getUTCFullYear();
    const m = dt.getUTCMonth() + 1;
    const d = dt.getUTCDate();
    const iso = formatISODate(y, m, d);
    const isOther = m !== viewMonth;
    const isToday = iso === todayIso;
    const isSelected = iso === selectedIso;
    const cls = [
      'huey-date-day',
      isOther ? 'is-other-month' : '',
      isToday ? 'is-today' : '',
      isSelected ? 'is-selected' : '',
    ].filter(Boolean).join(' ');
    daysHtml += `<button type="button" class="${cls}" data-cal-date="${iso}" data-testid="huey-date-day-${iso}" tabindex="-1">${d}</button>`;
  }

  popover.innerHTML = `
    <div class="huey-date-header">
      <button type="button" class="huey-date-nav-btn" data-cal-nav="-1" aria-label="Previous month" tabindex="-1">◀</button>
      <span class="huey-date-month-label tabular-num">${monthLabel}</span>
      <button type="button" class="huey-date-nav-btn" data-cal-nav="1" aria-label="Next month" tabindex="-1">▶</button>
    </div>
    <div class="huey-date-weekdays" aria-hidden="true">
      ${WEEKDAYS.map((w) => `<span class="huey-date-weekday">${w}</span>`).join('')}
    </div>
    <div class="huey-date-grid">
      ${daysHtml}
    </div>
    <div class="huey-date-footer">
      <button type="button" class="huey-date-today-btn" data-cal-today="1" data-testid="huey-date-today-btn" tabindex="-1">Today</button>
      <span class="huey-date-fmt-hint tabular-num">YYYY-MM-DD</span>
    </div>
  `;
}

function applyDateValue(inputEl, isoDate) {
  const entry = upgradedMap.get(inputEl);
  inputEl.value = isoDate;
  inputEl.classList.remove('is-invalid');
  inputEl.setCustomValidity('');
  if (entry) entry.lastValid = isoDate;
  inputEl.dispatchEvent(new Event('input', { bubbles: true }));
  inputEl.dispatchEvent(new Event('change', { bubbles: true }));
}

function openCustomDate(inputEl) {
  const entry = upgradedMap.get(inputEl);
  if (!entry || inputEl.disabled || inputEl.readOnly) return;
  if (activeState && activeState.inputEl === inputEl) {
    positionPopover(entry.wrap, activeState.popover);
    return;
  }
  closeActiveCustomDate();

  const parsed = parseISODate(inputEl.value) || parseISODate(todayISODate());
  const popover = document.createElement('div');
  popover.className = 'huey-date-popover';
  popover.setAttribute('role', 'dialog');
  popover.setAttribute('aria-label', 'Choose date');
  const origTestId = inputEl.getAttribute('data-testid');
  if (origTestId) {
    popover.setAttribute('data-testid', `${origTestId}-popover`);
  }

  document.body.appendChild(popover);
  inputEl.setAttribute('aria-expanded', 'true');
  inputEl.classList.add('is-open');

  const stateObj = {
    inputEl,
    wrap: entry.wrap,
    popover,
    viewYear: parsed.y,
    viewMonth: parsed.m,
    cleanup: null,
  };
  activeState = stateObj;

  renderCalendarPopover(stateObj);
  positionPopover(entry.wrap, popover);

  // Prevent mousedown inside popover from stealing focus/blurring the input
  popover.addEventListener('mousedown', (e) => {
    e.preventDefault();
  });

  popover.addEventListener('click', (e) => {
    const navBtn = e.target.closest('[data-cal-nav]');
    if (navBtn) {
      const delta = Number(navBtn.getAttribute('data-cal-nav') || 0);
      const dt = new Date(Date.UTC(stateObj.viewYear, stateObj.viewMonth - 1 + delta, 1));
      stateObj.viewYear = dt.getUTCFullYear();
      stateObj.viewMonth = dt.getUTCMonth() + 1;
      renderCalendarPopover(stateObj);
      positionPopover(entry.wrap, popover);
      return;
    }

    const todayBtn = e.target.closest('[data-cal-today]');
    if (todayBtn) {
      applyDateValue(inputEl, todayISODate());
      closeActiveCustomDate();
      return;
    }

    const dayBtn = e.target.closest('[data-cal-date]');
    if (dayBtn) {
      const iso = dayBtn.getAttribute('data-cal-date');
      if (iso && parseISODate(iso)) {
        applyDateValue(inputEl, iso);
      }
      closeActiveCustomDate();
    }
  });

  const onOutsideMouseDown = (e) => {
    if (!activeState) return;
    if (popover.contains(e.target) || entry.wrap.contains(e.target)) return;
    closeActiveCustomDate();
  };

  const onReposition = () => {
    if (!activeState) return;
    if (!inputEl.isConnected) {
      closeActiveCustomDate();
      return;
    }
    positionPopover(entry.wrap, popover);
  };

  document.addEventListener('mousedown', onOutsideMouseDown, true);
  window.addEventListener('resize', onReposition);
  window.addEventListener('scroll', onReposition, true);

  stateObj.cleanup = () => {
    document.removeEventListener('mousedown', onOutsideMouseDown, true);
    window.removeEventListener('resize', onReposition);
    window.removeEventListener('scroll', onReposition, true);
  };
}

function validateDateInput(inputEl) {
  const val = String(inputEl.value || '').trim();
  if (!val) {
    inputEl.classList.remove('is-invalid');
    inputEl.setCustomValidity('');
    return;
  }
  if (parseISODate(val)) {
    inputEl.classList.remove('is-invalid');
    inputEl.setCustomValidity('');
    const entry = upgradedMap.get(inputEl);
    if (entry) entry.lastValid = val;
  } else {
    inputEl.classList.add('is-invalid');
    inputEl.setCustomValidity('Use YYYY-MM-DD format');
  }
}

export function upgradeDateInput(inputEl) {
  if (!inputEl || inputEl.tagName !== 'INPUT') return;
  if (upgradedMap.has(inputEl) || inputEl.dataset.hueyDate === '1') return;
  if (inputEl.getAttribute('type') !== 'date' && inputEl.type !== 'date') return;

  const initialVal = String(inputEl.value || inputEl.getAttribute('value') || '').trim();
  const origTestId = inputEl.getAttribute('data-testid');

  // Convert in-place to strict RFC3339 text input (preserves id, name, class, testid, listeners)
  inputEl.type = 'text';
  inputEl.dataset.hueyDate = '1';
  inputEl.placeholder = 'YYYY-MM-DD';
  inputEl.maxLength = 10;
  inputEl.autocomplete = 'off';
  inputEl.spellcheck = false;
  inputEl.setAttribute('inputmode', 'numeric');
  inputEl.setAttribute('aria-haspopup', 'dialog');
  inputEl.setAttribute('aria-expanded', 'false');
  inputEl.classList.add('huey-date-input');
  if (initialVal) {
    inputEl.value = initialVal;
  }

  const wrap = document.createElement('div');
  wrap.className = 'huey-date-wrap';
  if (
    inputEl.classList.contains('input-sm') ||
    inputEl.classList.contains('qa-input') ||
    inputEl.classList.contains('ie-input')
  ) {
    wrap.classList.add('is-sm');
  }

  const trigger = document.createElement('button');
  trigger.type = 'button';
  trigger.className = 'huey-date-trigger';
  trigger.tabIndex = -1;
  trigger.setAttribute('aria-label', 'Open calendar');
  if (origTestId) {
    trigger.setAttribute('data-testid', `${origTestId}-cal-btn`);
  }
  trigger.innerHTML = CALENDAR_SVG;

  const parent = inputEl.parentNode;
  if (parent) {
    parent.insertBefore(wrap, inputEl);
    wrap.appendChild(inputEl);
    wrap.appendChild(trigger);
  }

  const entry = {
    wrap,
    trigger,
    lastValid: parseISODate(initialVal) ? initialVal : '',
  };
  upgradedMap.set(inputEl, entry);

  trigger.addEventListener('mousedown', (e) => {
    e.preventDefault();
  });

  trigger.addEventListener('click', (e) => {
    e.preventDefault();
    e.stopPropagation();
    if (inputEl.disabled || inputEl.readOnly) return;
    if (activeState && activeState.inputEl === inputEl) {
      closeActiveCustomDate();
    } else {
      inputEl.focus();
      openCustomDate(inputEl);
    }
  });

  inputEl.addEventListener('focus', () => {
    openCustomDate(inputEl);
  });

  inputEl.addEventListener('click', () => {
    openCustomDate(inputEl);
  });

  inputEl.addEventListener('input', () => {
    const val = String(inputEl.value || '').trim();
    const parsed = parseISODate(val);
    if (parsed) {
      inputEl.classList.remove('is-invalid');
      inputEl.setCustomValidity('');
      entry.lastValid = val;
      if (activeState && activeState.inputEl === inputEl) {
        activeState.viewYear = parsed.y;
        activeState.viewMonth = parsed.m;
        renderCalendarPopover(activeState);
      }
    } else if (!val) {
      inputEl.classList.remove('is-invalid');
      inputEl.setCustomValidity('');
    }
  });

  inputEl.addEventListener('blur', () => {
    validateDateInput(inputEl);
    if (activeState && activeState.inputEl === inputEl) {
      closeActiveCustomDate();
    }
  });

  inputEl.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      e.preventDefault();
      const delta = e.key === 'ArrowUp' ? 1 : -1;
      const nextIso = shiftISODate(inputEl.value, delta);
      applyDateValue(inputEl, nextIso);
      if (activeState && activeState.inputEl === inputEl) {
        const parsed = parseISODate(nextIso);
        if (parsed) {
          activeState.viewYear = parsed.y;
          activeState.viewMonth = parsed.m;
          renderCalendarPopover(activeState);
        }
      }
      return;
    }
    if (e.key === 'Escape' && activeState && activeState.inputEl === inputEl) {
      e.preventDefault();
      e.stopPropagation();
      closeActiveCustomDate();
      return;
    }
    if (e.key === 'Enter' && activeState && activeState.inputEl === inputEl) {
      closeActiveCustomDate();
    }
  });
}

function scanAndUpgrade(root) {
  if (!root) return;
  if (root.nodeType === 1 && root.tagName === 'INPUT' && root.getAttribute('type') === 'date') {
    upgradeDateInput(root);
    return;
  }
  if (typeof root.querySelectorAll !== 'function') return;
  const inputs = root.querySelectorAll('input[type="date"]');
  for (const el of inputs) {
    upgradeDateInput(el);
  }
}

export function initCustomDates() {
  if (globalObserver) return;
  scanAndUpgrade(document.body || document.documentElement);

  globalObserver = new MutationObserver((mutations) => {
    if (activeState && !activeState.inputEl.isConnected) {
      closeActiveCustomDate();
    }
    for (const m of mutations) {
      for (const node of m.addedNodes) {
        if (node.nodeType === 1) {
          scanAndUpgrade(node);
        }
      }
    }
  });

  globalObserver.observe(document.body || document.documentElement, {
    childList: true,
    subtree: true,
  });
}
