/**
 * Multi-Asset Position Modals (`position_modals.js`)
 *   - openAddPositionModal: attach an existing or brand-new Asset to an Account
 *   - openTradeOrConvertModal: 2-leg Trade / FX Convert with optional brokerage fee
 *   - openReconcilePositionModal: per-position reconciliation (cash or security units)
 *   - openRevalueToMarketModal: post book-value adjustment to market for on-budget securities
 *   - openSecurityTxModal: add/edit a security transaction with 2-of-3 Units/Price/Value auto-calc
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr } from './format.js';
import { openModal, confirmDialog, showToast } from './ui.js';
import { formatScaledUnits, formatMinorToBase, openAssetEditorModal } from './assets_view.js';

function todayISO() {
  const d = new Date();
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

const STRICT_DECIMAL_RE = /^[+-]?(?:\d+\.?\d*|\.\d+)$/;

export function parseDecimalToScaled(raw, precision = 2) {
  const s = String(raw ?? '').trim().replace(/,/g, '');
  if (s === '' || !STRICT_DECIMAL_RE.test(s)) return null;
  const num = Number.parseFloat(s);
  if (!Number.isFinite(num)) return null;
  const scale = Math.pow(10, Math.max(0, Math.min(8, Number(precision ?? 2))));
  return Math.round(num * scale);
}

function buildModalCategoryOptions(categoryGroups = [], blankLabel = '— No Category —', includeIncome = false) {
  return [
    `<option value="">${escapeHtml(blankLabel)}</option>`,
    ...(includeIncome ? [
      '<optgroup label="Income">',
      '<option value="Category/__ImmediateIncome__">Income: Available This Month</option>',
      '<option value="Category/__DeferredIncome__">Income: Available Next Month</option>',
      '</optgroup>',
    ] : []),
    ...(categoryGroups || []).map((g) => `
      <optgroup label="${escapeAttr(g.name)}">
        ${(g.categories || []).filter((c) => !c.hidden).map((c) => `<option value="${escapeAttr(c.id)}">${escapeHtml(c.name)}</option>`).join('')}
      </optgroup>
    `),
  ].join('');
}

/**
 * Add an existing Asset (or create a new Asset inline) as a new Position under an Account.
 */
export function openAddPositionModal({
  budget,
  account,
  assets = [],
  existingPositions = [],
  assetClasses = [],
  priceFetchers = [],
  fxRates = [],
  onCreated,
}) {
  const heldAssetIds = new Set(existingPositions.filter((p) => p.accountId === account.id).map((p) => p.assetId));
  let catalog = [...(assets || [])];

  const renderAssetOptions = (selectedId = '') => {
    const available = catalog.filter((a) => !heldAssetIds.has(a.id));
    if (available.length === 0) {
      return '<option value="">— No unattached assets (click + New Asset) —</option>';
    }
    return [
      '<option value="">— Select Asset —</option>',
      ...available.map(
        (a) => `<option value="${escapeAttr(a.id)}" ${selectedId === a.id ? 'selected' : ''}>${escapeHtml(a.code)} · ${escapeHtml(a.name)} (${a.kind === 'cash' ? 'Cash' : escapeHtml(a.quoteCurrency)})</option>`
      ),
    ].join('');
  };

  openModal({
    title: `Add Asset to ${account.name}`,
    kicker: '',
    width: 'sm',
    testId: 'add-position-modal',
    bodyHtml: `
      <form id="add-pos-form" class="swiss-form" novalidate>
        <div class="field">
          <div class="field-label-row">
            <label class="field-label" for="add-pos-asset">ASSET</label>
            <button type="button" class="micro-link-btn" id="add-pos-new-asset-btn" data-testid="add-pos-new-asset-btn">+ New Asset</button>
          </div>
          <select id="add-pos-asset" class="select" data-testid="add-pos-asset-select">
            ${renderAssetOptions()}
          </select>
        </div>

        <div class="field-row">
          <div class="field checkbox-field">
            <label class="checkbox-label">
              <input type="checkbox" id="add-pos-onbudget" data-testid="add-pos-onbudget" ${account.onBudget ? 'checked' : ''} />
              <span>On-Budget</span>
            </label>
          </div>
          <div class="field checkbox-field">
            <label class="checkbox-label">
              <input type="checkbox" id="add-pos-inalloc" data-testid="add-pos-inalloc" ${!account.onBudget ? 'checked' : ''} />
              <span>Include in Allocation</span>
            </label>
          </div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="add-pos-qty">OPENING QUANTITY</label>
            <input type="text" inputmode="decimal" id="add-pos-qty" class="input mono-num" placeholder="0" value="0" data-testid="add-pos-qty-input" />
          </div>
          <div class="field" id="add-pos-price-field">
            <label class="field-label" for="add-pos-price">OPENING UNIT PRICE</label>
            <input type="text" inputmode="decimal" id="add-pos-price" class="input mono-num" placeholder="Optional" value="" data-testid="add-pos-price-input" />
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="add-pos-date">OPENING DATE</label>
          <input type="date" id="add-pos-date" class="input mono-text" value="${todayISO()}" data-testid="add-pos-date-input" />
        </div>

        <div class="inline-error hidden" id="add-pos-error" data-testid="add-pos-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="add-pos-form" class="btn btn-primary" data-testid="add-pos-submit-btn">Add Position</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#add-pos-form');
      const assetSel = card.querySelector('#add-pos-asset');
      const onBudgetCb = card.querySelector('#add-pos-onbudget');
      const inAllocCb = card.querySelector('#add-pos-inalloc');
      const qtyInp = card.querySelector('#add-pos-qty');
      const priceField = card.querySelector('#add-pos-price-field');
      const priceInp = card.querySelector('#add-pos-price');
      const dateInp = card.querySelector('#add-pos-date');
      const errEl = card.querySelector('#add-pos-error');
      const submitBtn = card.querySelector('[data-testid="add-pos-submit-btn"]');

      let priceDirty = false;
      priceInp?.addEventListener('input', () => {
        priceDirty = priceInp.value.trim() !== '';
      });

      const syncSelectedAsset = () => {
        const chosen = catalog.find((a) => a.id === assetSel.value);
        const isCash = chosen?.kind === 'cash';
        priceField?.classList.toggle('hidden', isCash);
        if (isCash && priceInp) {
          priceInp.value = '';
          priceDirty = false;
        }
        if (chosen && chosen.kind === 'security') {
          onBudgetCb.checked = false;
          inAllocCb.checked = true;
          if (!priceDirty && priceInp) {
            priceInp.value = chosen.unitPriceMicros ? String(Number(chosen.unitPriceMicros) / 1e6) : '';
          }
        }
      };
      syncSelectedAsset();
      assetSel?.addEventListener('change', syncSelectedAsset);

      card.querySelector('#add-pos-new-asset-btn')?.addEventListener('click', () => {
        openAssetEditorModal({
          budget,
          asset: null,
          defaultKind: 'security',
          assetClasses,
          priceFetchers,
          fxRates,
          onSaved: async (savedAsset) => {
            if (savedAsset) {
              catalog = [...catalog, savedAsset];
              // Reopen add-position modal with new asset pre-selected
              openAddPositionModal({
                budget,
                account,
                assets: catalog,
                existingPositions,
                assetClasses,
                priceFetchers,
                fxRates,
                onCreated,
              });
            }
          },
        });
      });

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const assetId = assetSel.value;
        if (!assetId) {
          errEl.textContent = 'Select an asset to attach.';
          errEl.classList.remove('hidden');
          return;
        }
        const chosen = catalog.find((a) => a.id === assetId);
        const precision = chosen?.precision ?? 2;
        const rawQty = qtyInp.value.trim();
        const qtyScaled = rawQty === '' ? 0 : parseDecimalToScaled(rawQty, precision);
        if (qtyScaled === null) {
          errEl.textContent = 'Enter a valid numeric opening quantity.';
          errEl.classList.remove('hidden');
          return;
        }
        let priceMicros = 0;
        const rawPrice = priceInp.value.trim();
        if (rawPrice !== '') {
          const p = Number.parseFloat(rawPrice.replace(/,/g, ''));
          if (!Number.isFinite(p) || p < 0) {
            errEl.textContent = 'Enter a valid non-negative unit price.';
            errEl.classList.remove('hidden');
            return;
          }
          priceMicros = Math.round(p * 1e6);
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Adding…';
        try {
          const created = await api.createPosition({
            budgetId: budget.id,
            accountId: account.id,
            assetId,
            onBudget: Boolean(onBudgetCb.checked),
            inAllocation: Boolean(inAllocCb.checked),
            openingQuantityScaled: qtyScaled,
            openingUnitPriceMicros: priceMicros,
            openingDate: dateInp.value || todayISO(),
          });
          showToast(`Added ${chosen?.code || 'position'} to ${account.name}`, 'success');
          close();
          if (typeof onCreated === 'function') await onCreated(created);
        } catch (err) {
          errEl.textContent = err.message || 'Failed to add position.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Add Position';
        }
      });
    },
  });
}

/**
 * Unified 2-leg Trade / FX Convert modal (`CreateTradeOrConvert`).
 */
export function openTradeOrConvertModal({
  budget,
  positions = [],
  categoryGroups = [],
  defaultFromPositionId = '',
  defaultToPositionId = '',
  onSaved,
}) {
  const openPositions = (positions || []).filter((p) => !p.hidden);
  const posOpts = (selId) => openPositions
    .map((p) => `<option value="${escapeAttr(p.id)}" ${p.id === selId ? 'selected' : ''}>${escapeHtml(p.accountName)} · ${escapeHtml(p.assetCode)} (${escapeHtml(formatScaledUnits(p.quantityScaled, p.precision))})</option>`)
    .join('');

  const catOpts = buildModalCategoryOptions(categoryGroups, '— No Fee Category —', false);
  const crossScopeCatOpts = buildModalCategoryOptions(categoryGroups, '— Select Budget Category —', true);

  const initFrom = defaultFromPositionId || openPositions[0]?.id || '';
  const initTo = defaultToPositionId || openPositions.find((p) => p.id !== initFrom)?.id || '';

  openModal({
    title: 'Trade / Convert',
    kicker: '',
    width: 'md',
    testId: 'trade-convert-modal',
    bodyHtml: `
      <form id="trade-convert-form" class="swiss-form" novalidate>
        <div class="field-row">
          <div class="field">
            <label class="field-label" for="tc-from-pos">SELL / FROM POSITION</label>
            <select id="tc-from-pos" class="select" data-testid="tc-from-pos">
              ${posOpts(initFrom)}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="tc-from-qty">FROM QUANTITY</label>
            <input type="text" inputmode="decimal" id="tc-from-qty" class="input mono-num" placeholder="e.g. 1250.00" required data-testid="tc-from-qty" />
          </div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="tc-to-pos">BUY / TO POSITION</label>
            <select id="tc-to-pos" class="select" data-testid="tc-to-pos">
              ${posOpts(initTo)}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="tc-to-qty">TO QUANTITY</label>
            <input type="text" inputmode="decimal" id="tc-to-qty" class="input mono-num" placeholder="e.g. 10.0000" required data-testid="tc-to-qty" />
          </div>
        </div>

        <div class="field hidden" id="tc-cross-cat-field">
          <label class="field-label" for="tc-category">BUDGET CATEGORY (ON-BUDGET ↔ OFF-BUDGET)</label>
          <select id="tc-category" class="select" data-testid="tc-category">
            ${crossScopeCatOpts}
          </select>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="tc-date">DATE</label>
            <input type="date" id="tc-date" class="input mono-text" value="${todayISO()}" data-testid="tc-date" />
          </div>
          <div class="field">
            <label class="field-label" for="tc-cleared">STATUS</label>
            <select id="tc-cleared" class="select" data-testid="tc-cleared">
              <option value="Cleared" selected>Cleared</option>
              <option value="Uncleared">Uncleared</option>
            </select>
          </div>
        </div>

        <div class="field-row" id="tc-fee-row">
          <div class="field">
            <label class="field-label" for="tc-fee-qty">BROKERAGE FEE (OPTIONAL)</label>
            <input type="text" inputmode="decimal" id="tc-fee-qty" class="input mono-num" placeholder="0.00" value="" data-testid="tc-fee-qty" />
          </div>
          <div class="field">
            <label class="field-label" for="tc-fee-cat">FEE CATEGORY</label>
            <select id="tc-fee-cat" class="select" data-testid="tc-fee-cat">
              ${catOpts}
            </select>
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="tc-memo">MEMO</label>
          <input type="text" id="tc-memo" class="input" placeholder="Optional trade or conversion note…" data-testid="tc-memo" />
        </div>

        <div class="inline-error hidden" id="tc-error" data-testid="tc-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="trade-convert-form" class="btn btn-primary" data-testid="tc-submit-btn">Record Trade / Convert</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#trade-convert-form');
      const fromSel = card.querySelector('#tc-from-pos');
      const fromQtyInp = card.querySelector('#tc-from-qty');
      const toSel = card.querySelector('#tc-to-pos');
      const toQtyInp = card.querySelector('#tc-to-qty');
      const crossCatField = card.querySelector('#tc-cross-cat-field');
      const crossCatSel = card.querySelector('#tc-category');
      const feeRow = card.querySelector('#tc-fee-row');
      const dateInp = card.querySelector('#tc-date');
      const clearedSel = card.querySelector('#tc-cleared');
      const feeQtyInp = card.querySelector('#tc-fee-qty');
      const feeCatSel = card.querySelector('#tc-fee-cat');
      const memoInp = card.querySelector('#tc-memo');
      const errEl = card.querySelector('#tc-error');
      const submitBtn = card.querySelector('[data-testid="tc-submit-btn"]');

      const syncTradeFields = () => {
        const fp = openPositions.find((p) => p.id === fromSel.value);
        const tp = openPositions.find((p) => p.id === toSel.value);
        const isCrossScope = Boolean(fp && tp && Boolean(fp.onBudget) !== Boolean(tp.onBudget));
        crossCatField?.classList.toggle('hidden', !isCrossScope);
        const canFee = Boolean(fp && fp.assetKind === 'cash');
        feeRow?.classList.toggle('hidden', !canFee);
        if (!canFee) {
          if (feeQtyInp) feeQtyInp.value = '';
          if (feeCatSel) feeCatSel.value = '';
        }
      };
      fromSel?.addEventListener('change', syncTradeFields);
      toSel?.addEventListener('change', syncTradeFields);
      syncTradeFields();
      fromQtyInp?.focus();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const fromId = fromSel.value;
        const toId = toSel.value;
        if (!fromId || !toId || fromId === toId) {
          errEl.textContent = 'Select two different positions for From and To.';
          errEl.classList.remove('hidden');
          return;
        }
        const fromPos = openPositions.find((p) => p.id === fromId);
        const toPos = openPositions.find((p) => p.id === toId);
        const fromScaled = parseDecimalToScaled(fromQtyInp.value, fromPos?.precision ?? 2);
        const toScaled = parseDecimalToScaled(toQtyInp.value, toPos?.precision ?? 2);
        if (!fromScaled || fromScaled <= 0 || !toScaled || toScaled <= 0) {
          errEl.textContent = 'Enter positive quantities for both From and To legs.';
          errEl.classList.remove('hidden');
          return;
        }
        let feeScaled = 0;
        const canFee = fromPos?.assetKind === 'cash';
        const rawFee = canFee ? feeQtyInp.value.trim() : '';
        if (rawFee !== '') {
          const parsedFee = parseDecimalToScaled(rawFee, fromPos?.precision ?? 2);
          if (parsedFee === null || parsedFee < 0) {
            errEl.textContent = 'Enter a valid non-negative brokerage fee.';
            errEl.classList.remove('hidden');
            return;
          }
          feeScaled = parsedFee;
        }
        const isCrossScope = Boolean(fromPos && toPos && Boolean(fromPos.onBudget) !== Boolean(toPos.onBudget));

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Recording…';
        try {
          await api.createTradeOrConvert({
            budgetId: budget.id,
            date: dateInp.value || todayISO(),
            fromPositionId: fromId,
            fromQuantityScaled: fromScaled,
            toPositionId: toId,
            toQuantityScaled: toScaled,
            feeQuantityScaled: feeScaled,
            feeCategoryId: canFee ? (feeCatSel.value || '') : '',
            categoryId: isCrossScope ? (crossCatSel?.value || '') : '',
            cleared: clearedSel.value || 'Cleared',
            memo: memoInp.value.trim(),
          });
          showToast(`Recorded ${fromPos?.assetCode} → ${toPos?.assetCode} trade`, 'success');
          close();
          if (typeof onSaved === 'function') await onSaved();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to record trade.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Record Trade / Convert';
        }
      });
    },
  });
}

/**
 * Per-position Reconcile modal (`ReconcilePosition`) for both cash and security share units.
 * When `positions` holds more than one open position, an ASSET TO RECONCILE selector switches the
 * target position (cleared balance, labels, adjustment category and submitted positionId update live).
 */
export function openReconcilePositionModal({ budget, position, positions = null, categoryGroups = [], onReconciled }) {
  const choices = Array.isArray(positions) && positions.length > 0 ? positions : [position];
  const hasChoices = choices.length > 1;
  let cur = choices.find((p) => p.id === position?.id) || choices[0];
  const catOpts = buildModalCategoryOptions(categoryGroups, '— No Category —', true);
  const unitsLabel = (p) => formatScaledUnits(Number(p.clearedQuantityScaled || 0), p.precision ?? 2);

  const assetSelectHtml = hasChoices ? `
    <div class="field">
      <label class="field-label" for="rec-pos-asset">ASSET TO RECONCILE</label>
      <select id="rec-pos-asset" class="select" data-testid="rec-pos-asset">
        ${choices.map((p) => `<option value="${escapeAttr(p.id)}" ${p.id === cur.id ? 'selected' : ''}>${escapeHtml(p.assetCode)} · ${escapeHtml(unitsLabel(p))}</option>`).join('')}
      </select>
    </div>
  ` : '';

  openModal({
    title: hasChoices ? `Reconcile · ${cur.accountName}` : `Reconcile · ${cur.accountName} (${cur.assetCode})`,
    kicker: '',
    width: 'sm',
    testId: 'reconcile-position-modal',
    bodyHtml: `
      <form id="rec-pos-form" class="swiss-form" novalidate>
        ${assetSelectHtml}
        <div class="reconcile-summary">
          <div class="reconcile-summary-row">
            <span id="rec-pos-cleared-label"></span>
            <strong class="tabular-num" id="rec-pos-cleared" data-testid="rec-pos-cleared"></strong>
          </div>
          <div class="reconcile-summary-row reconcile-summary-diff">
            <span>Difference</span>
            <strong class="tabular-num" id="rec-pos-diff" data-testid="rec-pos-diff"></strong>
          </div>
        </div>

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="rec-pos-stmt-date">STATEMENT DATE</label>
            <input type="date" id="rec-pos-stmt-date" class="input mono-text" value="${todayISO()}" data-testid="rec-pos-date" />
          </div>
          <div class="field">
            <label class="field-label" for="rec-pos-stmt-qty" id="rec-pos-qty-label"></label>
            <input type="text" inputmode="decimal" id="rec-pos-stmt-qty" class="input mono-num" value="" required data-testid="rec-pos-qty" />
          </div>
        </div>

        <div class="field hidden" id="rec-pos-adj-wrap">
          <div class="field" id="rec-pos-cat-wrap">
            <label class="field-label" for="rec-pos-cat">ADJUSTMENT CATEGORY</label>
            <select id="rec-pos-cat" class="select" data-testid="rec-pos-cat">
              ${catOpts}
            </select>
          </div>
          <label class="field-label" for="rec-pos-memo" style="margin-top:8px;">ADJUSTMENT MEMO</label>
          <input type="text" id="rec-pos-memo" class="input" placeholder="Reconciliation adjustment" value="Reconciliation adjustment" data-testid="rec-pos-memo" />
        </div>

        <div class="inline-error hidden" id="rec-pos-error" data-testid="rec-pos-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="rec-pos-form" class="btn btn-reconcile" data-testid="rec-pos-submit-btn">Reconcile</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#rec-pos-form');
      const assetSel = card.querySelector('#rec-pos-asset');
      const qtyInp = card.querySelector('#rec-pos-stmt-qty');
      const qtyLabel = card.querySelector('#rec-pos-qty-label');
      const dateInp = card.querySelector('#rec-pos-stmt-date');
      const diffEl = card.querySelector('#rec-pos-diff');
      const clearedEl = card.querySelector('#rec-pos-cleared');
      const clearedLabelEl = card.querySelector('#rec-pos-cleared-label');
      const adjWrap = card.querySelector('#rec-pos-adj-wrap');
      const catWrap = card.querySelector('#rec-pos-cat-wrap');
      const catSel = card.querySelector('#rec-pos-cat');
      const memoInp = card.querySelector('#rec-pos-memo');
      const errEl = card.querySelector('#rec-pos-error');
      const submitBtn = card.querySelector('[data-testid="rec-pos-submit-btn"]');

      const precisionOf = () => cur.precision ?? 2;
      const clearedOf = () => Number(cur.clearedQuantityScaled || 0);
      const isCashNow = () => cur.assetKind === 'cash';

      const updateDiff = () => {
        const target = parseDecimalToScaled(qtyInp.value, precisionOf());
        if (target === null) {
          diffEl.textContent = '—';
          adjWrap?.classList.add('hidden');
          return;
        }
        const delta = target - clearedOf();
        diffEl.textContent = `${delta > 0 ? '+' : ''}${formatScaledUnits(delta, precisionOf())} ${cur.assetCode}`;
        adjWrap?.classList.toggle('hidden', delta === 0);
      };

      const applyPosition = () => {
        const prec = precisionOf();
        clearedLabelEl.textContent = `Cleared ${isCashNow() ? 'Balance' : 'Units'}`;
        clearedEl.textContent = `${formatScaledUnits(clearedOf(), prec)} ${cur.assetCode}`;
        qtyLabel.textContent = `STATEMENT ${isCashNow() ? 'BALANCE' : 'UNITS'} (${cur.assetCode})`;
        qtyInp.value = String(clearedOf() / Math.pow(10, prec));
        catWrap?.classList.toggle('hidden', !cur.onBudget);
        updateDiff();
      };

      assetSel?.addEventListener('change', () => {
        const next = choices.find((p) => p.id === assetSel.value);
        if (!next) return;
        cur = next;
        errEl.classList.add('hidden');
        applyPosition();
        qtyInp.focus();
        qtyInp.select();
      });
      qtyInp?.addEventListener('input', updateDiff);
      applyPosition();
      (assetSel || qtyInp)?.focus();
      if (!assetSel) qtyInp?.select();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const targetScaled = parseDecimalToScaled(qtyInp.value, precisionOf());
        if (targetScaled === null) {
          errEl.textContent = 'Enter a valid numeric statement quantity.';
          errEl.classList.remove('hidden');
          return;
        }
        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Reconciling…';
        try {
          const res = await api.reconcilePosition({
            budgetId: budget.id,
            positionId: cur.id,
            statementQuantityScaled: targetScaled,
            statementDate: dateInp.value || todayISO(),
            categoryId: cur.onBudget ? (catSel?.value || '') : '',
            memo: memoInp?.value?.trim() || 'Reconciliation adjustment',
            createAdjustmentIfDiff: true,
          });
          const cnt = Number(res?.reconciledCount || 0);
          showToast(`Reconciled ${cur.assetCode} (${cnt} transaction${cnt === 1 ? '' : 's'} locked)`, 'success');
          close();
          if (typeof onReconciled === 'function') await onReconciled(res);
        } catch (err) {
          errEl.textContent = err.message || 'Reconciliation failed.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Reconcile';
        }
      });
    },
  });
}

/**
 * Edit Asset (position) modal: scope (on-budget / allocation), asset class override, note, hidden, and typed-confirm delete.
 */
export function openEditPositionModal({ budget, position, assetClasses = [], onSaved, onDeleted }) {
  const classOpts = [
    '<option value="">— Default —</option>',
    ...(assetClasses || []).map(
      (c) => `<option value="${escapeAttr(c.id)}" ${position.assetClassOverrideId === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`
    ),
  ].join('');

  openModal({
    title: `Edit Asset · ${position.accountName || ''} · ${position.assetCode || ''}`,
    kicker: '',
    width: 'sm',
    testId: 'edit-position-modal',
    bodyHtml: `
      <form id="edit-position-form" class="swiss-form" novalidate>
        <div class="field checkbox-field">
          <label class="checkbox-label">
            <input type="checkbox" id="ep-on-budget" data-testid="edit-pos-on-budget" ${position.onBudget ? 'checked' : ''} />
            <span>On-Budget</span>
          </label>
        </div>
        <div class="field checkbox-field">
          <label class="checkbox-label">
            <input type="checkbox" id="ep-in-alloc" data-testid="edit-pos-in-alloc" ${position.inAllocation ? 'checked' : ''} />
            <span>Include in Asset Allocation</span>
          </label>
        </div>
        <div class="field">
          <label class="field-label" for="ep-class-override">ASSET TYPE OVERRIDE</label>
          <select id="ep-class-override" class="select" data-testid="edit-pos-class">${classOpts}</select>
        </div>
        <div class="field">
          <label class="field-label" for="ep-note">NOTE</label>
          <input type="text" id="ep-note" class="input" value="${escapeAttr(position.note || '')}" data-testid="edit-pos-note" />
        </div>
        <div class="field checkbox-field">
          <label class="checkbox-label">
            <input type="checkbox" id="ep-hidden" data-testid="edit-pos-hidden" ${position.hidden ? 'checked' : ''} />
            <span>Hidden / Closed</span>
          </label>
        </div>
        <div class="inline-error hidden" id="ep-error" data-testid="edit-pos-error"></div>

        <div class="field ep-danger-zone">
          <button type="button" class="btn btn-danger-outline btn-sm" id="ep-delete-toggle" data-testid="edit-pos-delete-btn">Delete Asset</button>
          <div class="ep-delete-confirm hidden" id="ep-delete-confirm">
            <label class="field-label" for="ep-delete-input">TYPE ${escapeHtml(position.assetCode || '')} TO CONFIRM</label>
            <div class="ep-delete-row">
              <input type="text" id="ep-delete-input" class="input input-sm mono-text" autocomplete="off" data-testid="edit-pos-delete-input" />
              <button type="button" class="btn btn-danger btn-sm" id="ep-delete-confirm-btn" data-testid="edit-pos-delete-confirm-btn" disabled>Delete</button>
            </div>
          </div>
        </div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="edit-position-form" class="btn btn-primary" data-testid="edit-pos-save-btn">Save</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#edit-position-form');
      const errEl = card.querySelector('#ep-error');
      const saveBtn = card.querySelector('[data-testid="edit-pos-save-btn"]');
      const delToggle = card.querySelector('#ep-delete-toggle');
      const delBox = card.querySelector('#ep-delete-confirm');
      const delInput = card.querySelector('#ep-delete-input');
      const delBtn = card.querySelector('#ep-delete-confirm-btn');
      const wantCode = String(position.assetCode || '').trim().toLowerCase();

      delToggle?.addEventListener('click', () => {
        delBox?.classList.toggle('hidden');
        if (!delBox?.classList.contains('hidden')) delInput?.focus();
      });
      delInput?.addEventListener('input', () => {
        delBtn.disabled = delInput.value.trim().toLowerCase() !== wantCode;
      });
      delInput?.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          if (!delBtn.disabled) delBtn.click();
        }
      });
      delBtn?.addEventListener('click', async () => {
        delBtn.disabled = true;
        errEl.classList.add('hidden');
        try {
          await api.deletePosition(budget.id, position.id);
          showToast(`Deleted position ${position.assetCode}`, 'info');
          close();
          if (typeof onDeleted === 'function') await onDeleted();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to delete position.';
          errEl.classList.remove('hidden');
          delBtn.disabled = false;
        }
      });

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        errEl.classList.add('hidden');
        saveBtn.disabled = true;
        saveBtn.textContent = 'Saving…';
        try {
          await api.updatePosition({
            budgetId: budget.id,
            positionId: position.id,
            onBudget: card.querySelector('#ep-on-budget').checked,
            inAllocation: card.querySelector('#ep-in-alloc').checked,
            assetClassOverrideId: card.querySelector('#ep-class-override').value || '',
            note: card.querySelector('#ep-note').value.trim(),
            hidden: card.querySelector('#ep-hidden').checked,
          });
          showToast(`Updated position ${position.assetCode}`, 'success');
          close();
          if (typeof onSaved === 'function') await onSaved();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to update position.';
          errEl.classList.remove('hidden');
          saveBtn.disabled = false;
          saveBtn.textContent = 'Save';
        }
      });
    },
  });
}

/**
 * Revalue an on-budget non-cash position's book value to latest market value (`RevaluePositionToMarket`).
 */
export function openRevalueToMarketModal({ budget, position, onRevalued }) {
  const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
  const bookMinor = Number(position.bookValueBaseMinor || 0);
  const marketMinor = Number(position.marketValueBaseMinor || 0);
  const diffMinor = marketMinor - bookMinor;

  openModal({
    title: `Revalue to Market · ${position.assetCode}`,
    kicker: 'ON-BUDGET MARK-TO-MARKET',
    width: 'sm',
    testId: 'revalue-market-modal',
    bodyHtml: `
      <form id="revalue-form" class="swiss-form" novalidate>
        <div class="reconcile-summary">
          <div class="reconcile-summary-row">
            <span>Current Book Value</span>
            <strong class="tabular-num">${escapeHtml(formatMinorToBase(bookMinor, baseCcy))}</strong>
          </div>
          <div class="reconcile-summary-row">
            <span>Current Market Value</span>
            <strong class="tabular-num">${escapeHtml(formatMinorToBase(marketMinor, baseCcy))}</strong>
          </div>
          <div class="reconcile-summary-row reconcile-summary-diff">
            <span>Realized Book Adjustment</span>
            <strong class="tabular-num ${diffMinor < 0 ? 'text-red' : 'text-emerald'}" data-testid="revalue-diff">${diffMinor > 0 ? '+' : ''}${escapeHtml(formatMinorToBase(diffMinor, baseCcy))}</strong>
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="rev-date">DATE</label>
          <input type="date" id="rev-date" class="input mono-text" value="${todayISO()}" data-testid="revalue-date-input" />
        </div>
        <div class="field">
          <label class="field-label" for="rev-memo">MEMO</label>
          <input type="text" id="rev-memo" class="input" value="Mark-to-market revaluation" data-testid="revalue-memo-input" />
        </div>
        <div class="inline-error hidden" id="rev-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="revalue-form" class="btn btn-primary" data-testid="revalue-submit-btn">Post Revaluation</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#revalue-form');
      const dateInp = card.querySelector('#rev-date');
      const memoInp = card.querySelector('#rev-memo');
      const errEl = card.querySelector('#rev-error');
      const submitBtn = card.querySelector('[data-testid="revalue-submit-btn"]');

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Posting…';
        try {
          await api.revaluePositionToMarket(budget.id, position.id, dateInp.value || todayISO(), memoInp.value.trim());
          showToast(`Revalued ${position.assetCode} to market`, 'success');
          close();
          if (typeof onRevalued === 'function') await onRevalued();
        } catch (err) {
          errEl.textContent = err.message || 'Revaluation failed.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Post Revaluation';
        }
      });
    },
  });
}

/**
 * Add or Edit Security Transaction modal with 2-of-3 Units / Unit Price / Value auto-calculation.
 */
export function openSecurityTxModal({ budget, position, tx = null, onSaved }) {
  const isEdit = Boolean(tx?.id);
  const precision = tx?.assetPrecision ?? position?.precision ?? 4;
  const scale = Math.pow(10, precision);
  const assetCode = tx?.assetCode || position?.assetCode || 'SEC';
  const accountName = tx?.accountName || position?.accountName || '';
  const quoteCcy = (position?.quoteCurrency || budget.currencyCode || 'USD').toUpperCase();
  const isRevalRow = Boolean(isEdit && Number(tx.quantityScaled || 0) === 0 && Number(tx.baseAmountMinor || 0) !== 0);
  const isTransferRow = Boolean(isEdit && (tx.transferPositionId || tx.transferAccountId));

  const initUnitsStr = isEdit ? String(Number(tx.quantityScaled || 0) / scale) : '';
  const initPriceNum = isEdit
    ? (tx.unitPriceMicros ? Number(tx.unitPriceMicros) / 1e6 : 0)
    : (position?.unitPriceMicros ? Number(position.unitPriceMicros) / 1e6 : null);
  const initPriceStr = initPriceNum !== null && initPriceNum > 0 ? String(initPriceNum) : '';
  const initValStr = isEdit && !isRevalRow && initPriceNum
    ? ((Number(tx.quantityScaled || 0) / scale) * initPriceNum).toFixed(2)
    : '';

  openModal({
    title: isEdit ? `Edit ${assetCode} Transaction` : `Add ${assetCode} Transaction`,
    kicker: accountName ? `${accountName} · SECURITY LEDGER` : '',
    width: 'sm',
    testId: 'security-tx-modal',
    bodyHtml: `
      <form id="sec-tx-form" class="swiss-form" novalidate>
        <div class="field-row">
          <div class="field">
            <label class="field-label" for="stx-date">DATE</label>
            <input type="date" id="stx-date" class="input mono-text" value="${escapeAttr(tx?.date || todayISO())}" data-testid="stx-date" />
          </div>
          <div class="field">
            <label class="field-label" for="stx-cleared">STATUS</label>
            <select id="stx-cleared" class="select" data-testid="stx-cleared">
              <option value="Cleared" ${(tx?.cleared || 'Cleared') === 'Cleared' ? 'selected' : ''}>Cleared</option>
              <option value="Uncleared" ${tx?.cleared === 'Uncleared' ? 'selected' : ''}>Uncleared</option>
              ${tx?.cleared === 'Reconciled' ? '<option value="Reconciled" selected>Reconciled</option>' : ''}
            </select>
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="stx-payee">PAYEE / COUNTERPARTY</label>
          <input type="text" id="stx-payee" class="input" placeholder="e.g. Buy / Dividend / Broker" value="${escapeAttr(tx?.payeeName || '')}" ${isTransferRow ? 'disabled' : ''} data-testid="stx-payee" />
        </div>

        ${isRevalRow ? `
          <div class="reconcile-summary">
            <div class="reconcile-summary-row">
              <span>Mark-to-Market Adjustment</span>
              <strong class="tabular-num">${escapeHtml(formatMinorToBase(tx.baseAmountMinor, budget.currencyCode || 'USD'))}</strong>
            </div>
          </div>
        ` : `
          <div class="field-row field-row-3">
            <div class="field">
              <label class="field-label" for="stx-units">UNITS (${escapeHtml(assetCode)})</label>
              <input type="text" inputmode="decimal" id="stx-units" class="input mono-num" placeholder="e.g. 10 or -5" value="${escapeAttr(initUnitsStr)}" data-testid="stx-units" />
            </div>
            <div class="field">
              <label class="field-label" for="stx-price">UNIT PRICE (${escapeHtml(quoteCcy)})</label>
              <input type="text" inputmode="decimal" id="stx-price" class="input mono-num" placeholder="0.00" value="${escapeAttr(initPriceStr)}" data-testid="stx-price" />
            </div>
            <div class="field">
              <label class="field-label" for="stx-value">TOTAL VALUE (${escapeHtml(quoteCcy)})</label>
              <input type="text" inputmode="decimal" id="stx-value" class="input mono-num" placeholder="Auto" value="${escapeAttr(initValStr)}" data-testid="stx-value" />
            </div>
          </div>
        `}

        <div class="field">
          <label class="field-label" for="stx-memo">MEMO</label>
          <input type="text" id="stx-memo" class="input" placeholder="Optional note…" value="${escapeAttr(tx?.memo || '')}" data-testid="stx-memo" />
        </div>

        <div class="inline-error hidden" id="stx-error" data-testid="stx-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="sec-tx-form" class="btn btn-primary" data-testid="stx-submit-btn">${isEdit ? 'Save Changes' : 'Save Transaction'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#sec-tx-form');
      const dateInp = card.querySelector('#stx-date');
      const clearedSel = card.querySelector('#stx-cleared');
      const payeeInp = card.querySelector('#stx-payee');
      const unitsInp = card.querySelector('#stx-units');
      const priceInp = card.querySelector('#stx-price');
      const valueInp = card.querySelector('#stx-value');
      const memoInp = card.querySelector('#stx-memo');
      const errEl = card.querySelector('#stx-error');
      const submitBtn = card.querySelector('[data-testid="stx-submit-btn"]');

      const parseStrictF = (el) => {
        const s = (el?.value || '').trim().replace(/,/g, '');
        if (!s || !STRICT_DECIMAL_RE.test(s)) return null;
        const n = Number.parseFloat(s);
        return Number.isFinite(n) ? n : null;
      };

      const onUnitsOrPrice = () => {
        const u = parseStrictF(unitsInp);
        const p = parseStrictF(priceInp);
        if (u !== null && p !== null) {
          valueInp.value = (u * p).toFixed(2);
        }
      };
      const onValueChange = () => {
        const u = parseStrictF(unitsInp);
        const p = parseStrictF(priceInp);
        const v = parseStrictF(valueInp);
        if (v !== null && u !== null && u !== 0) {
          priceInp.value = Math.abs(v / u).toFixed(4);
        } else if (v !== null && p !== null && p > 0) {
          unitsInp.value = (v / p).toFixed(Math.min(precision, 6));
        }
      };

      unitsInp?.addEventListener('input', onUnitsOrPrice);
      priceInp?.addEventListener('input', onUnitsOrPrice);
      valueInp?.addEventListener('input', onValueChange);
      (isEdit ? memoInp : unitsInp)?.focus();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        let qtyScaled = tx?.quantityScaled ?? 0;
        let priceMicros = tx?.unitPriceMicros ?? 0;

        if (!isRevalRow) {
          qtyScaled = parseDecimalToScaled(unitsInp?.value, precision);
          if (qtyScaled === null) {
            errEl.textContent = 'Enter a valid numeric unit quantity.';
            errEl.classList.remove('hidden');
            return;
          }
          const rawPrice = (priceInp?.value || '').trim();
          if (rawPrice !== '') {
            const p = parseStrictF(priceInp);
            if (p === null || p < 0) {
              errEl.textContent = 'Enter a valid non-negative unit price.';
              errEl.classList.remove('hidden');
              return;
            }
            priceMicros = Math.round(p * 1e6);
          } else {
            priceMicros = 0;
          }
        }

        if (isEdit && tx?.cleared === 'Reconciled') {
          const ok = await confirmDialog({
            title: 'Modify Reconciled Transaction?',
            kicker: 'RECONCILED LOCK',
            message: 'This transaction has already been reconciled. Changing it may cause your cleared balance to diverge from your statement.',
            confirmLabel: 'Continue',
            cancelLabel: 'Cancel',
            danger: true,
          });
          if (!ok) return;
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Saving…';
        try {
          const payload = {
            id: tx?.id || '',
            budgetId: budget.id,
            accountId: tx?.accountId || position?.accountId || '',
            positionId: tx?.positionId || position?.id || '',
            date: dateInp.value || todayISO(),
            amount: 0,
            quantityScaled: qtyScaled,
            unitPriceMicros: priceMicros,
            payeeName: isTransferRow ? '' : (payeeInp?.value || '').trim(),
            categoryId: tx?.categoryId || '',
            memo: (memoInp?.value || '').trim(),
            cleared: clearedSel.value || 'Cleared',
            flag: tx?.flag || '',
            transferAccountId: tx?.transferAccountId || '',
            transferPositionId: tx?.transferPositionId || '',
          };
          await api.saveTransaction(payload);
          showToast(isEdit ? `Updated ${assetCode} transaction` : `Recorded ${assetCode} transaction`, 'success');
          close();
          if (typeof onSaved === 'function') await onSaved();
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save transaction.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = isEdit ? 'Save Changes' : 'Save Transaction';
        }
      });
    },
  });
}
