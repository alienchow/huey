/**
 * Scheduled Transactions Panel & Modal (`scheduled_ui.js`).
 * Renders the collapsible classic-style Scheduled Transactions drawer above the
 * register bottom bar, plus the Add/Edit Scheduled Transaction modal.
 */

import { api } from './api.js';
import {
  escapeHtml,
  escapeAttr,
  formatMoney,
  todayISO,
  milliunitsToDecimalInput,
  parseMoneyToMilliunits,
} from './format.js';
import { openModal, confirmDialog, showToast } from './ui.js';
import { attachPayeeAutocomplete } from './payee_autocomplete.js';

export const SCHEDULED_FREQUENCIES = [
  { value: 'Once', label: 'Once' },
  { value: 'Weekly', label: 'Weekly' },
  { value: 'EveryOtherWeek', label: 'Every Other Week' },
  { value: 'TwiceAMonth', label: 'Twice a Month' },
  { value: 'Monthly', label: 'Monthly' },
  { value: 'EveryOtherMonth', label: 'Every Other Month' },
  { value: 'Quarterly', label: 'Quarterly' },
  { value: 'TwiceAYear', label: 'Twice a Year' },
  { value: 'Yearly', label: 'Yearly' },
];

export function frequencyLabel(freq) {
  const hit = SCHEDULED_FREQUENCIES.find((f) => f.value === freq);
  return hit ? hit.label : (freq || 'Monthly');
}

export function renderScheduledPanelHtml({ scheduledList, showAccountCol, baseCcy, accounts }) {
  const list = Array.isArray(scheduledList) ? scheduledList : [];

  const rowsHtml = list.length > 0
    ? list.map((item) => {
        const ccy = (item.accountCurrency || baseCcy || 'USD').toUpperCase();
        const isInflow = item.amount > 0;
        const amtClass = isInflow ? 'text-emerald' : 'text-ink';
        return `
          <tr class="sched-row" data-sched-id="${escapeAttr(item.id)}" data-testid="sched-row-${escapeAttr(item.id)}">
            <td class="col-date mono-text tabular-num">${escapeHtml(item.date)}</td>
            <td class="sched-col-freq"><span class="swiss-tag">${escapeHtml(frequencyLabel(item.frequency))}</span></td>
            ${showAccountCol ? `<td class="col-account" title="${escapeAttr(item.accountName || '')}">${escapeHtml(item.accountName || '')}</td>` : ''}
            <td class="col-payee">${escapeHtml(item.payeeName || '—')}</td>
            <td class="col-category">
              ${item.categoryName
                ? `<span class="cat-badge">${escapeHtml(item.categoryName)}</span>`
                : '<span class="text-muted">—</span>'}
            </td>
            <td class="col-memo" title="${escapeAttr(item.memo || '')}">${escapeHtml(item.memo || '')}</td>
            <td class="col-num col-amount tabular-num ${amtClass}">
              ${escapeHtml(formatMoney(item.amount, ccy, { showCode: showAccountCol, showPlus: isInflow }))}
            </td>
            <td class="sched-col-actions">
              <div class="tx-row-actions">
                <button type="button" class="btn btn-primary btn-xs" data-sched-enter="${escapeAttr(item.id)}" data-testid="sched-enter-${escapeAttr(item.id)}" title="Enter into register now and advance next date">Enter Now</button>
                <button type="button" class="micro-icon-btn" data-sched-edit="${escapeAttr(item.id)}" data-testid="sched-edit-${escapeAttr(item.id)}">Edit</button>
                <button type="button" class="micro-icon-btn micro-icon-danger" data-sched-delete="${escapeAttr(item.id)}" data-testid="sched-delete-${escapeAttr(item.id)}">Del</button>
              </div>
            </td>
          </tr>
        `;
      }).join('')
    : `
      <tr>
        <td colspan="${showAccountCol ? 8 : 7}" class="table-empty-cell" data-testid="scheduled-empty-row">
          No upcoming scheduled transactions${showAccountCol ? '' : ' for this account'}. Click <strong>+ Add Scheduled</strong> to create one.
        </td>
      </tr>
    `;

  return `
    <section class="panel-card scheduled-panel" data-testid="scheduled-tx-panel">
      <div class="scheduled-panel-header">
        <div class="scheduled-panel-title-group">
          <span class="micro-label">SCHEDULED</span>
          <span class="scheduled-panel-title">Scheduled Transactions (${list.length})</span>
        </div>
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          id="add-scheduled-btn"
          data-testid="add-scheduled-btn"
          ${(accounts || []).length === 0 ? 'disabled' : ''}
        >+ Add Scheduled</button>
      </div>
      <div class="scheduled-table-wrap">
        <table class="swiss-table scheduled-table" data-testid="scheduled-table">
          <thead>
            <tr>
              <th class="col-date">NEXT DATE</th>
              <th class="sched-col-freq">FREQUENCY</th>
              ${showAccountCol ? '<th class="col-account">ACCOUNT</th>' : ''}
              <th class="col-payee">PAYEE</th>
              <th class="col-category">CATEGORY</th>
              <th class="col-memo">MEMO</th>
              <th class="col-num col-amount">AMOUNT</th>
              <th class="sched-col-actions">ACTIONS</th>
            </tr>
          </thead>
          <tbody>
            ${rowsHtml}
          </tbody>
        </table>
      </div>
    </section>
  `;
}

export function bindScheduledPanelEvents(container, {
  budget,
  accounts,
  categoryGroups,
  payees,
  scheduledList,
  activeAccount,
  buildCategoryOptions,
  onMutated,
}) {
  container.querySelector('#add-scheduled-btn')?.addEventListener('click', () => {
    openScheduledModal({
      item: null,
      budget,
      accounts,
      categoryGroups,
      payees,
      defaultAccountId: activeAccount?.id || accounts?.[0]?.id || '',
      buildCategoryOptions,
      onSaved: onMutated,
    });
  });

  container.querySelectorAll('[data-sched-enter]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const id = btn.getAttribute('data-sched-enter');
      if (!id) return;
      btn.disabled = true;
      btn.textContent = 'Entering…';
      try {
        await api.enterScheduledTransactionNow(budget.id, id);
        showToast('Entered scheduled transaction into register', 'success');
        await onMutated();
      } catch (err) {
        showToast(err.message || 'Failed to enter scheduled transaction', 'error');
        btn.disabled = false;
        btn.textContent = 'Enter Now';
      }
    });
  });

  container.querySelectorAll('[data-sched-edit]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const id = btn.getAttribute('data-sched-edit');
      const item = (scheduledList || []).find((x) => x.id === id);
      if (!item) return;
      openScheduledModal({
        item,
        budget,
        accounts,
        categoryGroups,
        payees,
        defaultAccountId: item.accountId,
        buildCategoryOptions,
        onSaved: onMutated,
      });
    });
  });

  container.querySelectorAll('[data-sched-delete]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const id = btn.getAttribute('data-sched-delete');
      const item = (scheduledList || []).find((x) => x.id === id);
      const label = item?.payeeName ? `"${item.payeeName}"` : 'this scheduled transaction';
      const ok = await confirmDialog({
        title: 'Delete Scheduled Transaction',
        message: `Remove ${label} from your upcoming schedule?`,
        confirmLabel: 'Delete',
        danger: true,
        testId: 'delete-sched-confirm-modal',
      });
      if (!ok) return;
      try {
        await api.deleteScheduledTransaction(budget.id, id);
        showToast('Scheduled transaction deleted', 'info');
        await onMutated();
      } catch (err) {
        showToast(err.message || 'Failed to delete scheduled transaction', 'error');
      }
    });
  });
}

export function openScheduledModal({
  item,
  budget,
  accounts,
  categoryGroups,
  payees,
  defaultAccountId,
  buildCategoryOptions,
  onSaved,
}) {
  const isEdit = Boolean(item);
  const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
  const initialType = item && item.amount > 0 ? 'inflow' : 'outflow';
  const srcAccId = item?.accountId || defaultAccountId || accounts?.[0]?.id || '';
  const accById = (id) => (accounts || []).find((a) => a.id === id) || null;
  const accCcy = (acc) => (acc?.currencyCode || baseCcy).toUpperCase();
  const initialCcy = accCcy(accById(srcAccId));

  const accOptions = (accounts || [])
    .filter((a) => !a.hidden || a.id === srcAccId)
    .map((a) => `<option value="${escapeAttr(a.id)}" ${srcAccId === a.id ? 'selected' : ''}>${escapeHtml(a.name)} (${escapeHtml(accCcy(a))})</option>`)
    .join('');

  const freqOptions = SCHEDULED_FREQUENCIES.map(
    (f) => `<option value="${escapeAttr(f.value)}" ${(item?.frequency || 'Monthly') === f.value ? 'selected' : ''}>${escapeHtml(f.label)}</option>`
  ).join('');

  const payeeOpts = (payees || [])
    .filter((p) => !p.targetAccountId && p.name)
    .slice(0, 250)
    .map((p) => `<option value="${escapeAttr(p.name)}"></option>`)
    .join('');

  openModal({
    title: isEdit ? 'Edit Scheduled Transaction' : 'New Scheduled Transaction',
    kicker: 'RECURRING & UPCOMING LEDGER',
    width: 'md',
    testId: 'scheduled-modal',
    bodyHtml: `
      <form id="sched-form" class="swiss-form" novalidate>
        <div class="field">
          <span class="field-label">TYPE</span>
          <div class="segmented-control">
            <button type="button" class="seg-btn ${initialType === 'outflow' ? 'active' : ''}" data-sched-type="outflow" data-testid="sched-type-outflow">Outflow</button>
            <button type="button" class="seg-btn ${initialType === 'inflow' ? 'active' : ''}" data-sched-type="inflow" data-testid="sched-type-inflow">Inflow</button>
          </div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="sched-date">NEXT DATE</label>
            <input id="sched-date" type="date" class="input mono-text" value="${escapeAttr(item?.date || todayISO())}" required data-testid="sched-date-input" />
          </div>
          <div class="field">
            <label class="field-label" for="sched-freq">FREQUENCY</label>
            <select id="sched-freq" class="select" data-testid="sched-frequency-select">
              ${freqOptions}
            </select>
          </div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="sched-account">ACCOUNT</label>
            <select id="sched-account" class="select" data-testid="sched-account-select">
              ${accOptions}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="sched-amount" id="sched-amount-label">AMOUNT (${escapeHtml(initialCcy)})</label>
            <input id="sched-amount" type="text" inputmode="decimal" class="input mono-num" placeholder="0.00" value="${escapeAttr(item ? milliunitsToDecimalInput(Math.abs(item.amount)) : '')}" required data-testid="sched-amount-input" />
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="sched-payee">PAYEE</label>
          <input id="sched-payee" type="text" class="input" placeholder="e.g. Landlord, Internet, Salary…" value="${escapeAttr(item?.payeeName || '')}" data-testid="sched-payee-input" />
        </div>

        <div class="field">
          <label class="field-label" for="sched-category">CATEGORY</label>
          <select id="sched-category" class="select" data-testid="sched-category-select">
            ${buildCategoryOptions(categoryGroups, item?.categoryId || '')}
          </select>
        </div>

        <div class="field">
          <label class="field-label" for="sched-memo">MEMO</label>
          <input id="sched-memo" type="text" class="input" placeholder="Optional note…" value="${escapeAttr(item?.memo || '')}" data-testid="sched-memo-input" />
        </div>

        <div class="inline-error hidden" id="sched-error" data-testid="sched-modal-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="sched-form" class="btn btn-primary" data-testid="sched-submit-btn">${isEdit ? 'Save Changes' : 'Save Scheduled'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      attachPayeeAutocomplete(card.querySelector('#sched-payee'), payees);
      let sType = initialType;
      const accSelect = card.querySelector('#sched-account');
      const amtLabel = card.querySelector('#sched-amount-label');
      const errEl = card.querySelector('#sched-error');
      const submitBtn = card.querySelector('[data-testid="sched-submit-btn"]');

      card.querySelectorAll('[data-sched-type]').forEach((btn) => {
        btn.addEventListener('click', () => {
          sType = btn.getAttribute('data-sched-type');
          card.querySelectorAll('[data-sched-type]').forEach((b) => {
            b.classList.toggle('active', b.getAttribute('data-sched-type') === sType);
          });
        });
      });

      accSelect?.addEventListener('change', () => {
        const c = accCcy(accById(accSelect.value));
        if (amtLabel) amtLabel.textContent = `AMOUNT (${c})`;
      });

      card.querySelector('#sched-payee')?.focus();

      card.querySelector('#sched-form')?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const date = card.querySelector('#sched-date').value;
        const frequency = card.querySelector('#sched-freq').value;
        const accountId = accSelect.value;
        const payeeName = card.querySelector('#sched-payee').value.trim();
        const categoryId = card.querySelector('#sched-category').value;
        const memo = card.querySelector('#sched-memo').value.trim();
        const parsed = parseMoneyToMilliunits(card.querySelector('#sched-amount').value);

        if (parsed === null || parsed === 0) {
          errEl.textContent = 'Enter a non-zero monetary amount.';
          errEl.classList.remove('hidden');
          return;
        }

        const signedAmount = sType === 'inflow' ? Math.abs(parsed) : -Math.abs(parsed);
        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Saving…';
        try {
          await api.saveScheduledTransaction({
            id: item?.id || '',
            budgetId: budget.id,
            accountId,
            date,
            frequency,
            amount: signedAmount,
            payeeName,
            categoryId,
            memo,
          });
          showToast(isEdit ? 'Scheduled transaction updated' : 'Scheduled transaction added', 'success');
          close();
          await onSaved();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save scheduled transaction';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = isEdit ? 'Save Changes' : 'Save Scheduled';
        }
      });
    },
  });
}
