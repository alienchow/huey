/**
 * Reusable Theme-Aware Payee Autocomplete Dropdown (`payee_autocomplete.js`).
 * Replaces native `<datalist>` (which renders as an unstyled macOS WKWebView menu)
 * across Quick Add, Transaction Edit modal, Inline Split drawers, Scheduled modal,
 * and Bulk Set Payee.
 */

import { escapeHtml } from './format.js';

let activeMenuCleanup = null;

export function closeActivePayeeAutocomplete() {
  if (typeof activeMenuCleanup === 'function') {
    const fn = activeMenuCleanup;
    activeMenuCleanup = null;
    fn();
  }
}

function extractPayeeNames(payees) {
  const seen = new Set();
  const names = [];
  for (const p of payees || []) {
    const raw = typeof p === 'string' ? p : (p?.targetAccountId ? '' : p?.name);
    const name = String(raw || '').trim();
    if (!name) continue;
    const key = name.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    names.push(name);
  }
  names.sort((a, b) => a.localeCompare(b, undefined, { sensitivity: 'base' }));
  return names;
}

const TRANSFER_RE = /^Transfer\s*:\s*/i;

function filterPayees(allNames, rawQuery) {
  const q = String(rawQuery || '').trim().toLowerCase();
  const transfers = [];
  const regulars = [];
  for (const name of allNames) {
    if (TRANSFER_RE.test(name)) transfers.push(name);
    else regulars.push(name);
  }

  if (!q) {
    return [...transfers.slice(0, 12), ...regulars.slice(0, 25)].slice(0, 30);
  }

  const transferPrefix = [];
  const transferContains = [];
  for (const name of transfers) {
    const lower = name.toLowerCase();
    const accountPart = name.replace(TRANSFER_RE, '').toLowerCase();
    if (lower.startsWith(q) || accountPart.startsWith(q)) {
      transferPrefix.push(name);
    } else if (lower.includes(q)) {
      transferContains.push(name);
    }
  }

  const regPrefix = [];
  const regContains = [];
  const budget = Math.max(0, 40 - transferPrefix.length - transferContains.length);
  for (const name of regulars) {
    if (regPrefix.length + regContains.length >= budget) break;
    const lower = name.toLowerCase();
    if (lower.startsWith(q)) {
      regPrefix.push(name);
    } else if (lower.includes(q)) {
      regContains.push(name);
    }
  }
  return [...transferPrefix, ...transferContains, ...regPrefix, ...regContains].slice(0, 40);
}

/**
 * Attaches a theme-aware Payee autocomplete dropdown to an `<input>` element.
 * `payees` may be an array OR a zero-arg getter function `() => [...]` for dynamic lists.
 */
export function attachPayeeAutocomplete(inputEl, payees, { onSelect } = {}) {
  if (!inputEl || inputEl.__hueyPayeeACAttached) return;
  inputEl.__hueyPayeeACAttached = true;
  inputEl.setAttribute('autocomplete', 'off');
  inputEl.setAttribute('role', 'combobox');
  inputEl.setAttribute('aria-autocomplete', 'list');
  inputEl.setAttribute('aria-expanded', 'false');

  const getAllNames = () => extractPayeeNames(typeof payees === 'function' ? payees() : payees);
  if (typeof payees !== 'function' && getAllNames().length === 0) return;

  // Wrap input in zero-layout-shift container for confirmed-selection tag pill
  let wrapEl = null;
  let tagSlot = null;
  if (inputEl.parentNode) {
    wrapEl = document.createElement('div');
    wrapEl.className = 'payee-ac-tag-wrap';
    if (inputEl.classList.contains('payee-merge-target-input')) {
      wrapEl.classList.add('payee-ac-tag-wrap-inline');
    }
    inputEl.parentNode.insertBefore(wrapEl, inputEl);
    wrapEl.appendChild(inputEl);

    tagSlot = document.createElement('div');
    tagSlot.className = 'payee-ac-tag-slot';
    tagSlot.tabIndex = -1;
    tagSlot.setAttribute('data-testid', 'payee-ac-tag-slot');
    wrapEl.appendChild(tagSlot);
  }

  let menuEl = null;
  let matches = [];
  let activeIdx = -1;
  let confirmedValue = null;
  let suppressNextInputMenu = false;
  let suppressNextFocusMenu = false;

  const clearConfirmedTag = () => {
    confirmedValue = null;
    inputEl.tabIndex = 0;
    if (wrapEl) wrapEl.classList.remove('is-confirmed');
    if (tagSlot) {
      tagSlot.tabIndex = -1;
      tagSlot.innerHTML = '';
    }
  };

  const showConfirmedTag = (val) => {
    const clean = String(val || '').trim();
    if (!clean || !wrapEl || !tagSlot) {
      clearConfirmedTag();
      return;
    }
    confirmedValue = clean;
    inputEl.tabIndex = -1;
    tagSlot.tabIndex = 0;
    const isTransfer = TRANSFER_RE.test(clean);
    tagSlot.innerHTML = `
      <span class="payee-ac-tag ${isTransfer ? 'payee-ac-tag-transfer' : ''}" data-testid="payee-ac-tag">
        ${isTransfer ? '<span class="payee-ac-transfer-icon" aria-hidden="true">⇄</span>' : ''}
        <span class="payee-ac-tag-text" title="${escapeHtml(clean)}">${escapeHtml(clean)}</span>
        <button type="button" class="payee-ac-tag-clear" data-testid="payee-ac-tag-clear" aria-label="Clear payee" tabindex="-1">×</button>
      </span>
    `;
    wrapEl.classList.add('is-confirmed');
  };

  if (tagSlot) {
    tagSlot.addEventListener('mousedown', (e) => {
      if (e.target.closest('.payee-ac-tag-clear')) {
        e.preventDefault();
        e.stopPropagation();
        clearConfirmedTag();
        inputEl.value = '';
        suppressNextInputMenu = true;
        inputEl.dispatchEvent(new Event('input', { bubbles: true }));
        suppressNextInputMenu = false;
        if (typeof onSelect === 'function') {
          onSelect('', { via: 'clear' });
        }
        suppressNextFocusMenu = true;
        inputEl.focus();
        return;
      }
      e.preventDefault();
      clearConfirmedTag();
      suppressNextFocusMenu = true;
      inputEl.focus();
      inputEl.select();
    });

    tagSlot.addEventListener('keydown', (e) => {
      if (e.key === 'Backspace' || e.key === 'Delete') {
        e.preventDefault();
        clearConfirmedTag();
        inputEl.value = '';
        suppressNextInputMenu = true;
        inputEl.dispatchEvent(new Event('input', { bubbles: true }));
        suppressNextInputMenu = false;
        if (typeof onSelect === 'function') {
          onSelect('', { via: 'clear' });
        }
        suppressNextFocusMenu = true;
        inputEl.focus();
      } else if (e.key === 'Enter') {
        e.preventDefault();
        inputEl.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
      } else if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault();
        clearConfirmedTag();
        inputEl.value = e.key;
        suppressNextFocusMenu = true;
        inputEl.focus();
        inputEl.setSelectionRange?.(1, 1);
        inputEl.dispatchEvent(new Event('input', { bubbles: true }));
      }
    });
  }

  const positionMenu = () => {
    if (!menuEl) return;
    if (!inputEl.isConnected) {
      closeMenu();
      return;
    }
    const rect = inputEl.getBoundingClientRect();
    const width = Math.max(220, Math.round(rect.width));
    const maxH = 224;
    const pad = 8;

    let left = rect.left;
    if (left + width > window.innerWidth - pad) {
      left = Math.max(pad, window.innerWidth - width - pad);
    }
    let top = rect.bottom + 4;
    const estH = Math.min(maxH, menuEl.scrollHeight || maxH);
    if (top + estH > window.innerHeight - pad && rect.top - estH - 4 >= pad) {
      top = rect.top - estH - 4;
    }

    menuEl.style.left = `${Math.round(left)}px`;
    menuEl.style.top = `${Math.round(top)}px`;
    menuEl.style.width = `${width}px`;
  };

  const onDocMousedown = (e) => {
    if (!menuEl) return;
    if (inputEl.contains(e.target) || menuEl.contains(e.target)) return;
    closeMenu();
  };

  const closeMenu = () => {
    if (!menuEl) return;
    const el = menuEl;
    menuEl = null;
    activeIdx = -1;
    inputEl.setAttribute('aria-expanded', 'false');
    window.removeEventListener('resize', positionMenu);
    document.removeEventListener('scroll', positionMenu, true);
    document.removeEventListener('mousedown', onDocMousedown, true);
    el.remove();
    if (activeMenuCleanup === closeMenu) {
      activeMenuCleanup = null;
    }
  };

  const selectValue = (val, via = 'click') => {
    inputEl.value = val;
    closeMenu();
    showConfirmedTag(val);
    suppressNextInputMenu = true;
    inputEl.dispatchEvent(new Event('input', { bubbles: true }));
    suppressNextInputMenu = false;
    if (typeof onSelect === 'function') {
      onSelect(val, { via });
    }
    inputEl.dispatchEvent(new CustomEvent('huey-payee-commit', { bubbles: true, detail: { value: val, via } }));
    if (tagSlot && confirmedValue !== null && document.activeElement === inputEl) {
      tagSlot.focus({ preventScroll: true });
    }
  };

  const renderMenu = () => {
    matches = filterPayees(getAllNames(), inputEl.value);
    if (matches.length === 0) {
      closeMenu();
      return;
    }
    if (activeIdx >= matches.length) activeIdx = matches.length - 1;

    if (!menuEl) {
      closeActivePayeeAutocomplete();
      menuEl = document.createElement('div');
      menuEl.className = 'payee-ac-menu';
      menuEl.setAttribute('role', 'listbox');
      menuEl.setAttribute('data-testid', 'payee-autocomplete-menu');
      document.body.appendChild(menuEl);
      inputEl.setAttribute('aria-expanded', 'true');
      window.addEventListener('resize', positionMenu);
      document.addEventListener('scroll', positionMenu, true);
      document.addEventListener('mousedown', onDocMousedown, true);
      activeMenuCleanup = closeMenu;
    }

    menuEl.innerHTML = matches.map((name, idx) => {
      const isTransfer = TRANSFER_RE.test(name);
      return `
        <button
          type="button"
          role="option"
          aria-selected="${idx === activeIdx ? 'true' : 'false'}"
          class="payee-ac-item ${isTransfer ? 'payee-ac-item-transfer' : ''} ${idx === activeIdx ? 'active' : ''}"
          data-ac-idx="${idx}"
          data-testid="payee-ac-item-${idx}"
        >${isTransfer ? '<span class="payee-ac-transfer-icon" aria-hidden="true">⇄</span>' : ''}<span>${escapeHtml(name)}</span></button>
      `;
    }).join('');

    menuEl.querySelectorAll('[data-ac-idx]').forEach((btn) => {
      btn.addEventListener('mousedown', (ev) => {
        ev.preventDefault();
        const idx = Number.parseInt(btn.getAttribute('data-ac-idx'), 10);
        if (Number.isFinite(idx) && matches[idx]) {
          selectValue(matches[idx]);
        }
      });
    });

    positionMenu();
    menuEl.querySelector('.payee-ac-item.active')?.scrollIntoView({ block: 'nearest' });
  };

  inputEl.addEventListener('focus', () => {
    if (confirmedValue !== null) return;
    if (suppressNextFocusMenu) {
      suppressNextFocusMenu = false;
      return;
    }
    activeIdx = -1;
    renderMenu();
  });

  inputEl.addEventListener('input', () => {
    if (suppressNextInputMenu) return;
    if (confirmedValue !== null) clearConfirmedTag();
    activeIdx = -1;
    renderMenu();
  });

  inputEl.addEventListener('blur', () => {
    closeMenu();
  });

  inputEl.addEventListener('keydown', (e) => {
    if (!menuEl) {
      if (e.key === 'ArrowDown' && getAllNames().length > 0) {
        e.preventDefault();
        activeIdx = 0;
        renderMenu();
      }
      return;
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      activeIdx = matches.length > 0 ? (activeIdx + 1) % matches.length : -1;
      renderMenu();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (matches.length > 0) {
        activeIdx = activeIdx <= 0 ? matches.length - 1 : activeIdx - 1;
        renderMenu();
      }
    } else if (e.key === 'Enter') {
      if (activeIdx >= 0 && matches[activeIdx]) {
        e.preventDefault();
        e.stopPropagation();
        selectValue(matches[activeIdx], 'enter');
      } else {
        closeMenu();
      }
    } else if (e.key === 'Tab') {
      if (activeIdx >= 0 && matches[activeIdx]) {
        selectValue(matches[activeIdx]);
      } else {
        closeMenu();
      }
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closeMenu();
    }
  });
}
