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

function filterPayees(allNames, rawQuery) {
  const q = String(rawQuery || '').trim().toLowerCase();
  if (!q) return allNames.slice(0, 25);

  const prefix = [];
  const contains = [];
  for (const name of allNames) {
    const lower = name.toLowerCase();
    if (lower.startsWith(q)) {
      prefix.push(name);
    } else if (lower.includes(q)) {
      contains.push(name);
    }
    if (prefix.length + contains.length >= 40) break;
  }
  return [...prefix, ...contains].slice(0, 40);
}

/**
 * Attaches a theme-aware Payee autocomplete dropdown to an `<input>` element.
 */
export function attachPayeeAutocomplete(inputEl, payees, { onSelect } = {}) {
  if (!inputEl || inputEl.__hueyPayeeACAttached) return;
  inputEl.__hueyPayeeACAttached = true;
  inputEl.setAttribute('autocomplete', 'off');
  inputEl.setAttribute('role', 'combobox');
  inputEl.setAttribute('aria-autocomplete', 'list');
  inputEl.setAttribute('aria-expanded', 'false');

  const allNames = extractPayeeNames(payees);
  if (allNames.length === 0) return;

  let menuEl = null;
  let matches = [];
  let activeIdx = -1;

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

  const closeMenu = () => {
    if (!menuEl) return;
    const el = menuEl;
    menuEl = null;
    activeIdx = -1;
    inputEl.setAttribute('aria-expanded', 'false');
    window.removeEventListener('resize', positionMenu);
    document.removeEventListener('scroll', positionMenu, true);
    el.remove();
    if (activeMenuCleanup === closeMenu) {
      activeMenuCleanup = null;
    }
  };

  const selectValue = (val) => {
    inputEl.value = val;
    closeMenu();
    inputEl.dispatchEvent(new Event('input', { bubbles: true }));
    if (typeof onSelect === 'function') {
      onSelect(val);
    }
  };

  const renderMenu = () => {
    matches = filterPayees(allNames, inputEl.value);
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
      activeMenuCleanup = closeMenu;
    }

    menuEl.innerHTML = matches.map((name, idx) => `
      <button
        type="button"
        role="option"
        aria-selected="${idx === activeIdx ? 'true' : 'false'}"
        class="payee-ac-item ${idx === activeIdx ? 'active' : ''}"
        data-ac-idx="${idx}"
        data-testid="payee-ac-item-${idx}"
      >${escapeHtml(name)}</button>
    `).join('');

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
    activeIdx = -1;
    renderMenu();
  });

  inputEl.addEventListener('input', () => {
    activeIdx = -1;
    renderMenu();
  });

  inputEl.addEventListener('blur', () => {
    closeMenu();
  });

  inputEl.addEventListener('keydown', (e) => {
    if (!menuEl) {
      if (e.key === 'ArrowDown' && allNames.length > 0) {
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
    } else if (e.key === 'Enter' && activeIdx >= 0 && matches[activeIdx]) {
      e.preventDefault();
      e.stopPropagation();
      selectValue(matches[activeIdx]);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closeMenu();
    }
  });
}
