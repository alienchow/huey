/**
 * Shared Swiss UI primitives: Toast notifications, Modal manager, Confirm dialog,
 * New Budget modal, and Account modal.
 */

import { escapeHtml, escapeAttr, parseMoneyToMilliunits, milliunitsToDecimalInput } from './format.js';
import { closeActivePayeeAutocomplete } from './payee_autocomplete.js';
import { closeActiveCustomSelect } from './custom_select.js';
import { closeActiveCustomDate } from './custom_date.js';

let activeModalClose = null;
let keydownBound = false;

const MAX_VISIBLE_TOASTS = 3;

export function showToast(message, type = 'info', durationMs = 3600) {
  const root = document.getElementById('toast-root');
  if (!root) return;

  // Cap visible toast stack to MAX_VISIBLE_TOASTS by evicting oldest entries immediately
  while (root.children.length >= MAX_VISIBLE_TOASTS) {
    root.firstElementChild?.remove();
  }

  const toast = document.createElement('div');
  toast.className = `toast toast-${type}`;
  toast.setAttribute('data-testid', `toast-${type}`);

  const dot = document.createElement('span');
  dot.className = 'toast-dot';

  const text = document.createElement('span');
  text.className = 'toast-text';
  text.textContent = String(message || '');

  const closeBtn = document.createElement('button');
  closeBtn.type = 'button';
  closeBtn.className = 'toast-close';
  closeBtn.setAttribute('aria-label', 'Dismiss');
  closeBtn.textContent = '×';

  let timerId = null;
  const remove = () => {
    if (timerId !== null) {
      clearTimeout(timerId);
      timerId = null;
    }
    toast.classList.add('toast-out');
    setTimeout(() => toast.remove(), 180);
  };
  closeBtn.addEventListener('click', remove);

  toast.appendChild(dot);
  toast.appendChild(text);
  toast.appendChild(closeBtn);
  root.appendChild(toast);

  if (durationMs > 0) {
    timerId = setTimeout(remove, durationMs);
  }
}

/**
 * Opens a modal inside #modal-root.
 * @param {Object} opts
 * @param {string} opts.title
 * @param {string} [opts.kicker]
 * @param {string} opts.bodyHtml - MUST be pre-escaped!
 * @param {string} [opts.footerHtml] - MUST be pre-escaped!
 * @param {string} [opts.width] - 'sm' | 'md' | 'lg'
 * @param {string} [opts.testId]
 * @param {boolean} [opts.dismissible]
 * @param {Function} [opts.onMount] - (modalEl, close) => void
 */
export function openModal(opts) {
  const root = document.getElementById('modal-root');
  if (!root) return;

  const {
    title = '',
    kicker = '',
    bodyHtml = '',
    footerHtml = '',
    width = 'md',
    testId = 'modal-dialog',
    dismissible = true,
    onMount = null,
  } = opts;

  let card = null;
  const close = () => {
    if (card && !card.isConnected) return;
    closeActivePayeeAutocomplete();
    closeActiveCustomSelect();
    closeActiveCustomDate();
    root.classList.add('hidden');
    root.innerHTML = '';
    activeModalClose = null;
  };

  activeModalClose = dismissible ? close : null;

  root.innerHTML = `
    <div class="modal-backdrop" data-modal-backdrop></div>
    <div class="modal-card modal-${escapeAttr(width)}" data-testid="${escapeAttr(testId)}">
      <div class="modal-header">
        <div class="modal-title-group">
          ${kicker ? `<div class="micro-label">${escapeHtml(kicker)}</div>` : ''}
          <h2 class="modal-title">${escapeHtml(title)}</h2>
        </div>
        ${dismissible ? `<button type="button" class="icon-btn modal-close-btn" data-modal-close aria-label="Close">×</button>` : ''}
      </div>
      <div class="modal-body">${bodyHtml}</div>
      ${footerHtml ? `<div class="modal-footer">${footerHtml}</div>` : ''}
    </div>
  `;

  root.classList.remove('hidden');

  if (dismissible) {
    const backdrop = root.querySelector('[data-modal-backdrop]');
    const closeBtn = root.querySelector('[data-modal-close]');
    if (backdrop) backdrop.addEventListener('click', close);
    if (closeBtn) closeBtn.addEventListener('click', close);
    root.querySelectorAll('[data-modal-cancel]').forEach((btn) => {
      btn.addEventListener('click', close);
    });
  }

  if (!keydownBound) {
    keydownBound = true;
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && activeModalClose) {
        activeModalClose();
      }
    });
  }

  card = root.querySelector('.modal-card');
  if (typeof onMount === 'function' && card) {
    onMount(card, close);
  }

  return close;
}

export function closeModal() {
  closeActivePayeeAutocomplete();
  closeActiveCustomSelect();
  closeActiveCustomDate();
  const root = document.getElementById('modal-root');
  if (!root) return;
  root.classList.add('hidden');
  root.innerHTML = '';
  activeModalClose = null;
}

export function confirmDialog({ title, kicker = 'CONFIRM ACTION', message, confirmLabel = 'Confirm', cancelLabel = 'Cancel', danger = false, testId = 'confirm-modal' }) {
  return new Promise((resolve) => {
    let settled = false;
    const root = document.getElementById('modal-root');
    const hasExistingModal = Boolean(root && !root.classList.contains('hidden') && root.querySelector('.modal-card'));

    const overlay = document.createElement('div');
    overlay.className = hasExistingModal ? 'modal-root modal-root-stacked' : 'modal-root';
    overlay.innerHTML = `
      <div class="modal-backdrop" data-confirm-backdrop></div>
      <div class="modal-card modal-sm" data-testid="${escapeAttr(testId)}">
        <div class="modal-header">
          <div class="modal-title-group">
            ${kicker ? `<div class="micro-label">${escapeHtml(kicker)}</div>` : ''}
            <h2 class="modal-title">${escapeHtml(title)}</h2>
          </div>
          <button type="button" class="icon-btn modal-close-btn" data-confirm-close aria-label="Close">×</button>
        </div>
        <div class="modal-body"><p class="modal-copy">${escapeHtml(message)}</p></div>
        <div class="modal-footer">
          <button type="button" class="btn btn-secondary" data-confirm-cancel data-testid="confirm-cancel-btn">${escapeHtml(cancelLabel)}</button>
          <button type="button" class="btn ${danger ? 'btn-danger' : 'btn-primary'}" data-confirm-ok data-testid="confirm-ok-btn">${escapeHtml(confirmLabel)}</button>
        </div>
      </div>
    `;

    const prevModalClose = activeModalClose;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      document.removeEventListener('keydown', onEsc, true);
      overlay.remove();
      if (activeModalClose === cancelFn) {
        activeModalClose = prevModalClose;
      }
      resolve(val);
    };
    const cancelFn = () => finish(false);
    const onEsc = (e) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        finish(false);
      }
    };

    activeModalClose = cancelFn;
    document.body.appendChild(overlay);
    document.addEventListener('keydown', onEsc, true);

    overlay.querySelector('[data-confirm-backdrop]')?.addEventListener('click', () => finish(false));
    overlay.querySelector('[data-confirm-close]')?.addEventListener('click', () => finish(false));
    overlay.querySelector('[data-confirm-cancel]')?.addEventListener('click', () => finish(false));
    overlay.querySelector('[data-confirm-ok]')?.addEventListener('click', () => finish(true));
  });
}

export const CURRENCY_CODES = ['CHF', 'SGD', 'USD', 'EUR', 'GBP', 'JPY', 'AUD', 'CAD', 'HKD', 'NZD', 'SEK', 'NOK'];

export function getTrackedCurrencies(fxRates, ensureCode = '') {
  const seen = new Set();
  const list = [];
  const add = (c) => {
    const up = String(c || '').trim().toUpperCase();
    if (!up || seen.has(up)) return;
    seen.add(up);
    list.push(up);
  };
  if (ensureCode) add(ensureCode);
  if (Array.isArray(fxRates) && fxRates.length > 0) {
    const sorted = [...fxRates]
      .map((r) => String(r?.currencyCode || '').trim().toUpperCase())
      .filter(Boolean)
      .sort((a, b) => a.localeCompare(b));
    for (const c of sorted) add(c);
  } else {
    for (const c of CURRENCY_CODES) add(c);
  }
  return list;
}

export function openNewBudgetModal({ onCreate }) {
  const currencyOptions = CURRENCY_CODES.map((c) => `<option value="${c}">${c}</option>`).join('');

  openModal({
    title: 'New Budget',
    kicker: '',
    width: 'sm',
    testId: 'new-budget-modal',
    bodyHtml: `
      <form id="new-budget-form" class="swiss-form" novalidate>
        <div class="field">
          <label class="field-label" for="nb-name">BUDGET NAME</label>
          <input id="nb-name" name="name" type="text" class="input" placeholder="e.g. Huey Personal Ledger" value="Huey Ledger" required data-testid="new-budget-name-input" />
        </div>
        <div class="field">
          <label class="field-label" for="nb-currency">BASE REPORTING CURRENCY</label>
          <select id="nb-currency" name="currency" class="select" data-testid="new-budget-currency-select">
            ${currencyOptions}
          </select>
          <div class="field-hint">Individual accounts can hold any currency (CHF, SGD, USD, EUR…). Envelope totals roll up into this Base Currency.</div>
        </div>
        <div class="field checkbox-field">
          <label class="checkbox-label">
            <input id="nb-defaults" name="withDefaults" type="checkbox" checked data-testid="new-budget-defaults-checkbox" />
            <span>Include starter categories &amp; Checking account</span>
          </label>
        </div>
        <div class="inline-error hidden" id="nb-error" data-testid="new-budget-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="new-budget-form" class="btn btn-primary" data-testid="new-budget-submit-btn">Initialize Budget</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#new-budget-form');
      const nameInput = card.querySelector('#nb-name');
      const errEl = card.querySelector('#nb-error');
      const submitBtn = card.querySelector('[data-testid="new-budget-submit-btn"]');
      nameInput?.focus();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = nameInput.value.trim();
        const currency = card.querySelector('#nb-currency').value;
        const withDefaults = card.querySelector('#nb-defaults').checked;
        if (!name) {
          errEl.textContent = 'Please enter a budget name.';
          errEl.classList.remove('hidden');
          return;
        }
        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Creating…';
        try {
          await onCreate({ name, currencyCode: currency, withDefaults });
          close();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to create budget';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Create Budget';
        }
      });
    },
  });
}

const ACCOUNT_TYPES = [
  { value: 'Checking', label: 'Checking' },
  { value: 'Savings', label: 'Savings' },
  { value: 'CreditCard', label: 'Credit Card' },
  { value: 'Cash', label: 'Cash' },
  { value: 'InvestmentAccount', label: 'Investment Account' },
  { value: 'RealEstate', label: 'Real Estate' },
  { value: 'OtherAsset', label: 'Other Asset' },
  { value: 'OtherLiability', label: 'Other Liability' },
];

export function openAccountModal({ account = null, currencyCode = 'USD', fxRates = null, onSave, onDelete = null }) {
  const isEdit = Boolean(account);
  const activeCcy = (account?.currencyCode || currencyCode || 'USD').toUpperCase();
  const allCurrencies = getTrackedCurrencies(fxRates, activeCcy);

  const typeOpts = ACCOUNT_TYPES.map(
    (t) => `<option value="${t.value}" ${account?.accountType === t.value ? 'selected' : ''}>${t.label}</option>`
  ).join('');

  const ccyOpts = allCurrencies
    .map((c) => `<option value="${escapeAttr(c)}" ${activeCcy === c ? 'selected' : ''}>${escapeHtml(c)}</option>`)
    .join('');

  openModal({
    title: isEdit ? 'Edit Account' : 'Add Account',
    kicker: '',
    width: 'sm',
    testId: 'account-modal',
    bodyHtml: `
      <form id="account-form" class="swiss-form" novalidate>
        <div class="field">
          <label class="field-label" for="acc-name">ACCOUNT NAME</label>
          <input id="acc-name" type="text" class="input" placeholder="e.g. UBS Checking (CHF)" value="${escapeAttr(account?.name || '')}" required data-testid="account-name-input" />
        </div>
        <div class="field-row">
          <div class="field">
            <label class="field-label" for="acc-type">TYPE</label>
            <select id="acc-type" class="select" data-testid="account-type-select">
              ${typeOpts}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="acc-currency">ACCOUNT CURRENCY</label>
            <select id="acc-currency" class="select mono-text" data-testid="account-currency-select">
              ${ccyOpts}
            </select>
          </div>
        </div>
        <div class="field">
          <label class="field-label" for="acc-scope">BUDGET SCOPE</label>
          <select id="acc-scope" class="select" data-testid="account-scope-select">
            <option value="on" ${!account || account.onBudget ? 'selected' : ''}>On-Budget (Included in Envelopes)</option>
            <option value="off" ${account && !account.onBudget ? 'selected' : ''}>Tracking (Off-Budget Asset / Liability)</option>
          </select>
        </div>
        ${!isEdit ? `
          <div class="field">
            <label class="field-label" for="acc-balance" id="acc-balance-label">STARTING BALANCE (${escapeHtml(activeCcy)})</label>
            <input id="acc-balance" type="text" inputmode="decimal" class="input mono-num" placeholder="0.00" value="0.00" data-testid="account-balance-input" />
            <div class="field-hint">Use negative for credit card or liability balances (e.g. -450.00).</div>
          </div>
        ` : `
          <div class="field checkbox-field">
            <label class="checkbox-label">
              <input id="acc-hidden" type="checkbox" ${account.hidden ? 'checked' : ''} data-testid="account-hidden-checkbox" />
              <span>Archive / Hide account from active sidebar</span>
            </label>
          </div>
          ${typeof onDelete === 'function' ? `
            <div class="account-danger-zone">
              <button type="button" class="btn btn-danger-outline btn-sm account-delete-trigger" id="acc-delete-expand-btn" data-testid="delete-account-expand-btn">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/><line x1="10" y1="11" x2="10" y2="17"/><line x1="14" y1="11" x2="14" y2="17"/></svg>
                <span>Delete Account</span>
              </button>
              <div class="account-delete-confirm hidden" id="acc-delete-confirm-panel" data-testid="account-delete-confirm-panel">
                <p class="account-delete-warn">Permanently delete <strong>${escapeHtml(account.name)}</strong> and all of its transactions. Type <code>${escapeHtml(account.name)}</code> to confirm:</p>
                <div class="account-delete-confirm-row">
                  <input type="text" class="input input-sm" id="acc-delete-confirm-input" data-testid="delete-account-confirm-input" placeholder="${escapeAttr(account.name)}" autocomplete="off" />
                  <button type="button" class="btn btn-danger btn-sm" id="acc-delete-confirm-btn" data-testid="confirm-delete-account-btn" disabled>Confirm Delete</button>
                </div>
              </div>
            </div>
          ` : ''}
        `}
        <div class="inline-error hidden" id="acc-error" data-testid="account-modal-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="account-form" class="btn btn-primary" data-testid="account-submit-btn">${isEdit ? 'Save Changes' : 'Create Account'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#account-form');
      const nameInput = card.querySelector('#acc-name');
      const ccySelect = card.querySelector('#acc-currency');
      const balLabel = card.querySelector('#acc-balance-label');
      const errEl = card.querySelector('#acc-error');
      const submitBtn = card.querySelector('[data-testid="account-submit-btn"]');
      nameInput?.focus();

      ccySelect?.addEventListener('change', () => {
        if (balLabel) balLabel.textContent = `STARTING BALANCE (${ccySelect.value})`;
      });

      if (isEdit && typeof onDelete === 'function') {
        const expandBtn = card.querySelector('#acc-delete-expand-btn');
        const confirmPanel = card.querySelector('#acc-delete-confirm-panel');
        const confirmInput = card.querySelector('#acc-delete-confirm-input');
        const confirmBtn = card.querySelector('#acc-delete-confirm-btn');

        expandBtn?.addEventListener('click', () => {
          const opening = confirmPanel?.classList.contains('hidden');
          confirmPanel?.classList.toggle('hidden');
          if (opening) {
            confirmInput?.focus();
          }
        });

        confirmInput?.addEventListener('input', () => {
          if (confirmBtn) {
            confirmBtn.disabled = confirmInput.value !== account.name;
          }
        });

        confirmBtn?.addEventListener('click', async () => {
          if (confirmInput?.value !== account.name) return;
          confirmBtn.disabled = true;
          confirmBtn.textContent = 'Deleting…';
          errEl.classList.add('hidden');
          try {
            await onDelete();
            close();
          } catch (err) {
            errEl.textContent = err.message || 'Failed to delete account.';
            errEl.classList.remove('hidden');
            confirmBtn.disabled = false;
            confirmBtn.textContent = 'Confirm Delete';
          }
        });
      }

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = nameInput.value.trim();
        const accountType = card.querySelector('#acc-type').value;
        const selectedCurrency = ccySelect.value;
        const onBudget = card.querySelector('#acc-scope').value === 'on';
        if (!name) {
          errEl.textContent = 'Account name is required.';
          errEl.classList.remove('hidden');
          return;
        }

        let startingBalance = 0;
        let hidden = false;
        if (!isEdit) {
          const parsed = parseMoneyToMilliunits(card.querySelector('#acc-balance').value);
          if (parsed === null) {
            errEl.textContent = 'Enter a valid numeric balance (e.g. 1250.00).';
            errEl.classList.remove('hidden');
            return;
          }
          startingBalance = parsed;
        } else {
          hidden = Boolean(card.querySelector('#acc-hidden')?.checked);
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = isEdit ? 'Saving…' : 'Creating…';
        try {
          await onSave({
            id: account?.id,
            name,
            accountType,
            currencyCode: selectedCurrency,
            onBudget,
            startingBalance,
            hidden,
          });
          close();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save account';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = isEdit ? 'Save Changes' : 'Create Account';
        }
      });
    },
  });
}

export function openPromptModal({ title, kicker, label, placeholder = '', initialValue = '', submitLabel = 'Create', testId = 'prompt-modal', onSubmit }) {
  openModal({
    title,
    kicker,
    width: 'sm',
    testId,
    bodyHtml: `
      <form id="prompt-form" class="swiss-form" novalidate>
        <div class="field">
          <label class="field-label" for="prompt-input">${escapeHtml(label)}</label>
          <input id="prompt-input" type="text" class="input" placeholder="${escapeAttr(placeholder)}" value="${escapeAttr(initialValue)}" required data-testid="${escapeAttr(testId)}-input" />
        </div>
        <div class="inline-error hidden" id="prompt-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="prompt-form" class="btn btn-primary" data-prompt-submit data-testid="${escapeAttr(testId)}-submit">${escapeHtml(submitLabel)}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#prompt-form');
      const input = card.querySelector('#prompt-input');
      const errEl = card.querySelector('#prompt-error');
      const btn = card.querySelector('[data-prompt-submit]');
      input?.focus();
      input?.select();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const val = input.value.trim();
        if (!val) {
          errEl.textContent = 'Value cannot be empty.';
          errEl.classList.remove('hidden');
          return;
        }
        errEl.classList.add('hidden');
        btn.disabled = true;
        try {
          await onSubmit(val);
          close();
        } catch (err) {
          errEl.textContent = err.message || 'Action failed';
          errEl.classList.remove('hidden');
          btn.disabled = false;
        }
      });
    },
  });
}

export async function downloadStarlarkScript(name, script, fallbackName = 'plugin') {
  const content = String(script || '');
  if (!content.trim()) {
    showToast('Script is empty — nothing to export', 'error');
    return false;
  }
  const slug = String(name || fallbackName)
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, '_')
    .replace(/^_+|_+$/g, '') || fallbackName;
  const filename = `${slug}.star`;
  const payload = content.endsWith('\n') ? content : `${content}\n`;

  // Desktop Wails WKWebView: use native macOS Save File dialog so the file is actually written to disk.
  const nativeExport = typeof window !== 'undefined' ? window?.go?.main?.App?.ExportStarlarkFile : null;
  if (typeof nativeExport === 'function') {
    try {
      const savedPath = await nativeExport(filename, payload);
      if (savedPath) {
        const base = String(savedPath).split(/[\\/]/).pop() || filename;
        showToast(`Exported ${base}`, 'success');
        return true;
      }
      // User cancelled native save dialog: stay silent.
      return false;
    } catch (err) {
      showToast(err?.message || 'Failed to export script', 'error');
      return false;
    }
  }

  // Browser / HTTP UAT fallback: Blob download.
  const blob = new Blob([payload], {
    type: 'text/plain;charset=utf-8',
  });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  showToast(`Exported ${filename}`, 'success');
  return true;
}

/**
 * Shared WKWebView-safe Pointer-Event Drag-and-Drop + A-Z / Z-A Sort controller
 * reused identically across all 3 plugin types (Import Parsers, Event Automations, Price Fetchers).
 */
export function bindPluginListOrderControls({
  container,
  listSelector = '.parsers-list-body',
  itemAttr,
  sortBtnSelector,
  sortDir = 'asc',
  onSort,
  onReorder,
}) {
  if (!container || !itemAttr) return;

  const sortBtn = sortBtnSelector ? container.querySelector(sortBtnSelector) : null;
  if (sortBtn && typeof onSort === 'function') {
    sortBtn.addEventListener('click', async () => {
      const nextDir = sortDir === 'asc' ? 'desc' : 'asc';
      sortBtn.disabled = true;
      try {
        await onSort(nextDir);
      } finally {
        sortBtn.disabled = false;
      }
    });
  }

  const listEl = container.querySelector(listSelector);
  if (!listEl || typeof onReorder !== 'function') return;

  const items = Array.from(listEl.querySelectorAll(`[${itemAttr}]`));
  if (items.length < 2) return;

  let suppressClickUntil = 0;
  listEl.addEventListener('click', (e) => {
    if (Date.now() < suppressClickUntil) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, true);

  items.forEach((item, sourceIdx) => {
    const sourceId = item.getAttribute(itemAttr);
    if (!sourceId) return;

    item.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      if (e.target.closest('input, select, textarea, a, label')) return;

      const startX = e.clientX;
      const startY = e.clientY;
      let dragging = false;
      let targetIdx = sourceIdx;
      let activeDropEl = null;

      const clearDropMarkers = () => {
        if (activeDropEl) {
          activeDropEl.classList.remove('drop-above', 'drop-below');
          activeDropEl = null;
        }
      };

      const cleanup = () => {
        clearDropMarkers();
        item.classList.remove('is-dragging');
        document.body.classList.remove('is-dragging-row');
        window.removeEventListener('pointermove', onMove);
        window.removeEventListener('pointerup', onUp);
        window.removeEventListener('pointercancel', onCancel);
        window.removeEventListener('keydown', onKeyDown, true);
      };

      const onKeyDown = (ke) => {
        if (ke.key === 'Escape' && dragging) {
          ke.preventDefault();
          ke.stopPropagation();
          dragging = false;
          suppressClickUntil = Date.now() + 250;
          cleanup();
        }
      };

      const onMove = (me) => {
        if (!dragging) {
          if (Math.hypot(me.clientX - startX, me.clientY - startY) < 5) return;
          dragging = true;
          item.classList.add('is-dragging');
          document.body.classList.add('is-dragging-row');
        }
        me.preventDefault();
        const hit = document.elementFromPoint(me.clientX, me.clientY)?.closest(`[${itemAttr}]`);
        if (!hit || !listEl.contains(hit)) {
          clearDropMarkers();
          return;
        }
        const hitIdx = items.indexOf(hit);
        if (hitIdx < 0) return;

        const rect = hit.getBoundingClientRect();
        const after = me.clientY >= rect.top + rect.height / 2;
        clearDropMarkers();
        if (hit !== item) {
          hit.classList.add(after ? 'drop-below' : 'drop-above');
          activeDropEl = hit;
        }
        // Compute post-removal target index cleanly
        const rawInsert = after ? hitIdx + 1 : hitIdx;
        targetIdx = rawInsert > sourceIdx ? rawInsert - 1 : rawInsert;
        targetIdx = Math.max(0, Math.min(items.length - 1, targetIdx));
      };

      const onCancel = () => {
        if (dragging) suppressClickUntil = Date.now() + 250;
        dragging = false;
        cleanup();
      };

      const onUp = async () => {
        const wasDragging = dragging;
        const finalIdx = targetIdx;
        dragging = false;
        cleanup();
        if (!wasDragging) return;
        suppressClickUntil = Date.now() + 250;
        if (finalIdx !== sourceIdx) {
          await onReorder(sourceId, finalIdx);
        }
      };

      window.addEventListener('pointermove', onMove, { passive: false });
      window.addEventListener('pointerup', onUp);
      window.addEventListener('pointercancel', onCancel);
      window.addEventListener('keydown', onKeyDown, true);
    });
  });
}

export { milliunitsToDecimalInput };
