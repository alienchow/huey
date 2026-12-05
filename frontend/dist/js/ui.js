/**
 * Shared Swiss UI primitives: Toast notifications, Modal manager, Confirm dialog,
 * New Budget modal, and Account modal.
 */

import { escapeHtml, escapeAttr, parseMoneyToMilliunits, milliunitsToDecimalInput } from './format.js';
import { closeActivePayeeAutocomplete } from './payee_autocomplete.js';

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
  const root = document.getElementById('modal-root');
  if (!root) return;
  root.classList.add('hidden');
  root.innerHTML = '';
  activeModalClose = null;
}

export function confirmDialog({ title, kicker = 'CONFIRM ACTION', message, confirmLabel = 'Confirm', danger = false, testId = 'confirm-modal' }) {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (val, close) => {
      if (settled) return;
      settled = true;
      close();
      resolve(val);
    };

    openModal({
      title,
      kicker,
      width: 'sm',
      testId,
      bodyHtml: `<p class="modal-copy">${escapeHtml(message)}</p>`,
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-confirm-cancel data-testid="confirm-cancel-btn">Cancel</button>
        <button type="button" class="btn ${danger ? 'btn-danger' : 'btn-primary'}" data-confirm-ok data-testid="confirm-ok-btn">${escapeHtml(confirmLabel)}</button>
      `,
      onMount: (card, close) => {
        card.querySelector('[data-confirm-cancel]')?.addEventListener('click', () => finish(false, close));
        card.querySelector('[data-confirm-ok]')?.addEventListener('click', () => finish(true, close));
      },
    });
  });
}

export const CURRENCY_CODES = ['CHF', 'SGD', 'USD', 'EUR', 'GBP', 'JPY', 'AUD', 'CAD', 'HKD', 'NZD', 'SEK', 'NOK'];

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
  { value: 'OtherAsset', label: 'Other Asset' },
  { value: 'OtherLiability', label: 'Other Liability' },
];

export function openAccountModal({ account = null, currencyCode = 'USD', onSave }) {
  const isEdit = Boolean(account);
  const activeCcy = (account?.currencyCode || currencyCode || 'USD').toUpperCase();
  const allCurrencies = CURRENCY_CODES.includes(activeCcy)
    ? CURRENCY_CODES
    : [activeCcy, ...CURRENCY_CODES];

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

export { milliunitsToDecimalInput };
