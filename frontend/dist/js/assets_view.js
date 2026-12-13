/**
 * Assets View (`assets_view.js`) — Unified Cash Currencies & FX + Securities / Funds / Bonds.
 * Displays cross-account rollups, 1-click Refresh All Prices & FX, New/Edit Asset modal,
 * and Asset Detail modal with holdings breakdown, manual price entry, and price history.
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr, formatMoney, formatCount, currencyDecimalPlaces } from './format.js';
export { currencyDecimalPlaces };
import { openModal, confirmDialog, showToast, getTrackedCurrencies } from './ui.js';
import { createAllocationViewController, themeChartColor } from './allocation_view.js';

const STORAGE_KEY_ASSETS_TAB = 'huey_assets_active_tab';

function loadSavedAssetsTab() {
  try {
    const v = localStorage.getItem(STORAGE_KEY_ASSETS_TAB);
    if (v === 'assets' || v === 'allocation') return v;
  } catch {
    // ignore storage errors
  }
  return 'assets';
}

function saveAssetsTab(tab) {
  try {
    localStorage.setItem(STORAGE_KEY_ASSETS_TAB, tab);
  } catch {
    // ignore storage errors
  }
}

export function formatScaledUnits(scaled, precision = 2) {
  const p = Math.max(0, Math.min(8, Number(precision ?? 2)));
  const scale = Math.pow(10, p);
  const val = Number(scaled || 0) / scale;
  if (!Number.isFinite(val)) return '0';
  const minFrac = p <= 2 ? p : 0;
  const maxFrac = p;
  return val.toLocaleString('en-US', {
    minimumFractionDigits: minFrac,
    maximumFractionDigits: maxFrac,
  });
}

export function formatPriceMicros(micros, quoteCcy = '') {
  const val = Number(micros || 0) / 1e6;
  if (!Number.isFinite(val) || val === 0) return '—';
  const frac = val < 1 ? 6 : (val < 10 ? 4 : 2);
  const formatted = val.toLocaleString('en-US', {
    minimumFractionDigits: Math.min(2, frac),
    maximumFractionDigits: frac,
  });
  return quoteCcy ? `${quoteCcy.toUpperCase()} ${formatted}` : formatted;
}

export function minorToMilliunits(minor, dp = 2) {
  const d = Math.max(0, Math.min(8, Number(dp ?? 2)));
  return Math.round(Number(minor || 0) * Math.pow(10, 3 - d));
}

export function formatMinorToBase(minor, baseCcy = 'USD', dp = null) {
  const ccy = String(baseCcy || 'USD').toUpperCase();
  const d = dp !== null && dp !== undefined ? Number(dp) : currencyDecimalPlaces(ccy);
  const scale = Math.pow(10, d);
  const raw = Number(minor || 0) / scale;
  const num = !Number.isFinite(raw) || Math.abs(raw) < 0.5 / scale ? 0 : raw;
  const sign = num < 0 ? '−' : '';
  const formatted = Math.abs(num).toLocaleString('en-US', {
    minimumFractionDigits: d,
    maximumFractionDigits: d,
  });
  return `${sign}${ccy} ${formatted}`;
}

function getCashFXRateToBase(code, baseCcy, fxRates) {
  const c = String(code || '').toUpperCase();
  const b = String(baseCcy || 'USD').toUpperCase();
  if (!c || c === b) return 1;
  const row = (fxRates || []).find((r) => String(r.currencyCode || '').toUpperCase() === c);
  if (row && Number(row.rateToBase) > 0) return Number(row.rateToBase);
  return 0;
}

function todayISO() {
  const d = new Date();
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

/**
 * Reusable New / Edit Asset modal (used by Assets View, Account "+ Add Asset", and Allocation).
 */
const ASSET_TYPE_SWATCHES = [
  '#2563EB', '#059669', '#D97706', '#7C3AED',
  '#DC2626', '#0891B2', '#4F46E5', '#52525B',
];

export function openAssetTypeModal({ budget, assetClass = null, sortOrder = 0, onSaved }) {
  const isEdit = Boolean(assetClass);
  let selectedColor = assetClass?.color || ASSET_TYPE_SWATCHES[sortOrder % ASSET_TYPE_SWATCHES.length];
  const initKind = assetClass?.assetKind === 'fixed' ? 'fixed' : 'variable';

  openModal({
    title: isEdit ? `Edit Asset Type · ${assetClass.name}` : 'New Asset Type',
    kicker: '',
    width: 'sm',
    testId: 'asset-type-modal',
    bodyHtml: `
      <form id="asset-type-form" class="swiss-form" novalidate>
        <div class="field">
          <label class="field-label" for="at-name">TYPE NAME</label>
          <input id="at-name" type="text" class="input" placeholder="e.g. Equity, Real Estate, Crypto" value="${escapeAttr(assetClass?.name || '')}" required data-testid="asset-type-name-input" />
        </div>
        <div class="field">
          <label class="field-label">COLOR</label>
          <div class="asset-type-swatches" id="at-swatches">
            ${ASSET_TYPE_SWATCHES.map((hex) => `
              <button
                type="button"
                class="asset-type-swatch ${hex.toLowerCase() === selectedColor.toLowerCase() ? 'is-selected' : ''}"
                data-swatch-color="${escapeAttr(hex)}"
                style="background: ${themeChartColor(hex)};"
                aria-label="Color ${escapeAttr(hex)}"
              ></button>
            `).join('')}
          </div>
        </div>
        <div class="field">
          <label class="field-label" for="at-kind">ALLOCATION BEHAVIOR</label>
          <select id="at-kind" class="select" data-testid="asset-type-kind-select">
            <option value="variable" ${initKind === 'variable' ? 'selected' : ''}>Variable (Target %)</option>
            <option value="fixed" ${initKind === 'fixed' ? 'selected' : ''}>Fixed / Cash-Like</option>
          </select>
        </div>
        <div class="inline-error hidden" id="at-error" data-testid="asset-type-error"></div>
      </form>
    `,
    footerHtml: `
      ${isEdit ? `<button type="button" class="btn btn-danger-ghost btn-sm" id="at-delete-btn" data-testid="asset-type-delete-btn" style="margin-right: auto;">Delete</button>` : ''}
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="asset-type-form" class="btn btn-primary" data-testid="asset-type-save-btn">${isEdit ? 'Save Type' : 'Create Type'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#asset-type-form');
      const nameInp = card.querySelector('#at-name');
      const kindSel = card.querySelector('#at-kind');
      const errEl = card.querySelector('#at-error');
      const saveBtn = card.querySelector('[data-testid="asset-type-save-btn"]');

      card.querySelectorAll('[data-swatch-color]').forEach((btn) => {
        btn.addEventListener('click', () => {
          selectedColor = btn.getAttribute('data-swatch-color') || selectedColor;
          card.querySelectorAll('[data-swatch-color]').forEach((b) => b.classList.toggle('is-selected', b === btn));
        });
      });

      card.querySelector('#at-delete-btn')?.addEventListener('click', async () => {
        const ok = await confirmDialog({
          title: `Delete "${assetClass.name}"?`,
          message: 'Assets assigned to this type will become Unclassified. Transactions and balances are preserved.',
          confirmLabel: 'Delete Type',
          danger: true,
        });
        if (!ok) return;
        try {
          await api.deleteAssetClass(budget.id, assetClass.id);
          showToast(`Deleted asset type ${assetClass.name}`, 'info');
          close();
          if (typeof onSaved === 'function') await onSaved(null);
        } catch (err) {
          showToast(err.message || 'Failed to delete asset type', 'error');
        }
      });

      nameInp?.focus();
      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = nameInp.value.trim();
        if (!name) {
          errEl.textContent = 'Asset type name is required.';
          errEl.classList.remove('hidden');
          return;
        }
        errEl.classList.add('hidden');
        saveBtn.disabled = true;
        try {
          const saved = await api.saveAssetClass(
            budget.id,
            assetClass?.id || '',
            name,
            selectedColor,
            assetClass?.targetPctBps || 0,
            assetClass?.sortOrder ?? sortOrder,
            kindSel?.value || 'variable',
            assetClass?.targetFormula || ''
          );
          showToast(isEdit ? `Updated asset type ${saved.name}` : `Created asset type ${saved.name}`, 'success');
          close();
          if (typeof onSaved === 'function') await onSaved(saved);
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save asset type.';
          errEl.classList.remove('hidden');
          saveBtn.disabled = false;
        }
      });
    },
  });
}

export function openAssetEditorModal({
  budget,
  asset = null,
  defaultKind = 'security',
  defaultAssetClassId = '',
  assetClasses = [],
  priceFetchers = [],
  fxRates = [],
  onSaved,
}) {
  const isEdit = Boolean(asset);
  const baseCcy = (budget?.currencyCode || 'USD').toUpperCase();
  const kind = asset?.kind || defaultKind;
  const quoteCcy = (asset?.quoteCurrency || baseCcy).toUpperCase();
  const currencies = getTrackedCurrencies(fxRates, quoteCcy);
  const valMode = asset?.valuationMode || 'manual';
  const unitPriceVal = asset?.unitPriceMicros ? String(Number(asset.unitPriceMicros) / 1e6) : '';
  const precisionVal = asset?.precision ?? (kind === 'cash' ? 2 : 4);
  const initialClassId = asset?.assetClassId ?? defaultAssetClassId ?? '';

  const classOpts = [
    '<option value="">— Unclassified —</option>',
    ...(assetClasses || []).map(
      (c) => `<option value="${escapeAttr(c.id)}" ${initialClassId === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`
    ),
  ].join('');

  const fetcherOpts = [
    '<option value="">— Select Price Fetcher —</option>',
    ...(priceFetchers || []).map(
      (f) => `<option value="${escapeAttr(f.id)}" ${asset?.pricePluginId === f.id ? 'selected' : ''}>${escapeHtml(f.name)}</option>`
    ),
  ].join('');

  openModal({
    title: isEdit ? `Edit Asset · ${asset.code}` : 'New Asset',
    kicker: '',
    width: 'md',
    testId: 'asset-editor-modal',
    bodyHtml: `
      <form id="asset-editor-form" class="swiss-form" novalidate>
        ${isEdit ? `
          <input type="hidden" id="asset-kind" value="${escapeAttr(kind)}" />
          <div class="field">
            <label class="field-label" for="asset-code">SYMBOL / CODE</label>
            <input id="asset-code" type="text" class="input mono-text" placeholder="e.g. VWRA, 7553, USD" value="${escapeAttr(asset?.code || '')}" required data-testid="asset-code-input" />
          </div>
        ` : `
          <div class="field-row">
            <div class="field">
              <label class="field-label" for="asset-code">SYMBOL / CODE</label>
              <input id="asset-code" type="text" class="input mono-text" placeholder="e.g. VWRA, 7553, USD" value="${escapeAttr(asset?.code || '')}" required data-testid="asset-code-input" />
            </div>
            <div class="field">
              <label class="field-label" for="asset-kind">PRICING</label>
              <select id="asset-kind" class="select" data-testid="asset-kind-select">
                <option value="security" ${kind === 'security' ? 'selected' : ''}>Unit / Priced Asset</option>
                <option value="cash" ${kind === 'cash' ? 'selected' : ''}>FX Currency (Cash)</option>
              </select>
            </div>
          </div>
        `}

        <div class="field-row">
          <div class="field">
            <label class="field-label" for="asset-name">NAME</label>
            <input id="asset-name" type="text" class="input" placeholder="e.g. Vanguard FTSE All-World UCITS ETF" value="${escapeAttr(asset?.name || '')}" required data-testid="asset-name-input" />
          </div>
          <div class="field" id="asset-type-field">
            <div class="field-label-row">
              <label class="field-label" for="asset-class">ASSET TYPE</label>
              <button type="button" class="micro-link-btn" id="asset-inline-new-type-btn" data-testid="asset-inline-new-type-btn">+ New</button>
            </div>
            <select id="asset-class" class="select" data-testid="asset-class-select">
              ${classOpts}
            </select>
            <div class="asset-inline-type-row hidden" id="asset-inline-type-row">
              <input id="asset-inline-type-name" type="text" class="input input-sm" placeholder="New type name…" data-testid="asset-inline-type-name" />
              <button type="button" class="btn btn-primary btn-xs" id="asset-inline-type-save" data-testid="asset-inline-type-save">Add</button>
              <button type="button" class="btn btn-secondary btn-xs" id="asset-inline-type-cancel">×</button>
            </div>
          </div>
        </div>

        <div class="field-row">
          <div class="field" id="asset-quote-ccy-field">
            <label class="field-label" for="asset-quote-ccy">QUOTE CURRENCY</label>
            <select id="asset-quote-ccy" class="select mono-text" data-testid="asset-quote-ccy-select">
              ${currencies.map((c) => `<option value="${escapeAttr(c)}" ${quoteCcy === c ? 'selected' : ''}>${escapeHtml(c)}</option>`).join('')}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="asset-precision">DECIMAL PRECISION</label>
            <input id="asset-precision" type="number" min="0" max="8" class="input mono-num" value="${escapeAttr(String(precisionVal))}" data-testid="asset-precision-input" />
          </div>
        </div>

        <div class="field-row" id="asset-sec-fields">
          <div class="field">
            <label class="field-label" for="asset-val-mode">VALUATION MODE</label>
            <select id="asset-val-mode" class="select" data-testid="asset-val-mode-select">
              <option value="manual" ${valMode === 'manual' ? 'selected' : ''}>Manual Price</option>
              <option value="live_ticker" ${valMode === 'live_ticker' ? 'selected' : ''}>Live Ticker Quote</option>
              <option value="price_plugin" ${valMode === 'price_plugin' ? 'selected' : ''}>Price Fetcher Plugin</option>
            </select>
          </div>
          <div class="field" id="asset-ticker-field">
            <label class="field-label" for="asset-ticker">LIVE FEED TICKER</label>
            <input id="asset-ticker" type="text" class="input mono-text" placeholder="e.g. VWRA.L, VT, BTC-USD" value="${escapeAttr(asset?.ticker || '')}" data-testid="asset-ticker-input" />
          </div>
        </div>

        <div class="field" id="asset-price-row">
          <label class="field-label" for="asset-unit-price" id="asset-unit-price-label">UNIT PRICE (${escapeHtml(quoteCcy)})</label>
          <input id="asset-unit-price" type="text" inputmode="decimal" class="input mono-num" placeholder="e.g. 125.40" value="${escapeAttr(unitPriceVal)}" data-testid="asset-unit-price-input" />
        </div>

        <div class="field">
          <label class="field-label" for="asset-notes">NOTES</label>
          <input id="asset-notes" type="text" class="input" placeholder="Optional note…" value="${escapeAttr(asset?.notes || '')}" data-testid="asset-notes-input" />
        </div>

        <div class="field-row hidden" id="asset-plugin-row">
          <div class="field">
            <label class="field-label" for="asset-plugin">PRICE FETCHER PLUGIN</label>
            <select id="asset-plugin" class="select" data-testid="asset-plugin-select">
              ${fetcherOpts}
            </select>
          </div>
          <div class="field">
            <label class="field-label" for="asset-plugin-params">PLUGIN PARAMS (JSON)</label>
            <input id="asset-plugin-params" type="text" class="input mono-text" placeholder='{"isin":"..."}' value="${escapeAttr(asset?.priceParamsJson || '')}" data-testid="asset-plugin-params-input" />
          </div>
        </div>

        <div class="inline-error hidden" id="asset-editor-error" data-testid="asset-editor-error"></div>
      </form>
    `,
    footerHtml: `
      <button type="button" class="btn btn-secondary" data-modal-cancel>Cancel</button>
      <button type="submit" form="asset-editor-form" class="btn btn-primary" data-testid="asset-save-btn">${isEdit ? 'Save Changes' : 'Create Asset'}</button>
    `,
    onMount: (card, close) => {
      card.querySelector('[data-modal-cancel]')?.addEventListener('click', close);
      const form = card.querySelector('#asset-editor-form');
      const codeInp = card.querySelector('#asset-code');
      const kindSel = card.querySelector('#asset-kind');
      const nameInp = card.querySelector('#asset-name');
      const quoteSel = card.querySelector('#asset-quote-ccy');
      const precInp = card.querySelector('#asset-precision');
      const classSel = card.querySelector('#asset-class');
      const typeField = card.querySelector('#asset-type-field');
      const inlineNewBtn = card.querySelector('#asset-inline-new-type-btn');
      const inlineRow = card.querySelector('#asset-inline-type-row');
      const inlineInp = card.querySelector('#asset-inline-type-name');
      const inlineSaveBtn = card.querySelector('#asset-inline-type-save');
      const inlineCancelBtn = card.querySelector('#asset-inline-type-cancel');
      const valModeSel = card.querySelector('#asset-val-mode');
      const priceInp = card.querySelector('#asset-unit-price');
      const tickerInp = card.querySelector('#asset-ticker');
      const pluginSel = card.querySelector('#asset-plugin');
      const paramsInp = card.querySelector('#asset-plugin-params');
      const notesInp = card.querySelector('#asset-notes');
      const quoteField = card.querySelector('#asset-quote-ccy-field');
      const priceLabel = card.querySelector('#asset-unit-price-label');
      const tickerField = card.querySelector('#asset-ticker-field');
      const secFields = card.querySelector('#asset-sec-fields');
      const priceRow = card.querySelector('#asset-price-row');
      const pluginRow = card.querySelector('#asset-plugin-row');
      const errEl = card.querySelector('#asset-editor-error');
      const submitBtn = card.querySelector('[data-testid="asset-save-btn"]');

      const syncVisibility = () => {
        const isCash = kindSel.value === 'cash';
        quoteField?.classList.toggle('hidden', isCash);
        secFields?.classList.toggle('hidden', isCash);
        tickerField?.classList.toggle('hidden', isCash || valModeSel.value === 'manual');
        priceRow?.classList.toggle('hidden', isCash);
        pluginRow?.classList.toggle('hidden', isCash || valModeSel.value !== 'price_plugin');
      };
      syncVisibility();

      quoteSel?.addEventListener('change', () => {
        const nextCcy = String(quoteSel.value || baseCcy).trim().toUpperCase();
        if (priceLabel) priceLabel.textContent = `UNIT PRICE (${nextCcy})`;
      });

      inlineNewBtn?.addEventListener('click', () => {
        inlineRow?.classList.toggle('hidden');
        if (!inlineRow?.classList.contains('hidden')) {
          inlineInp?.focus();
        }
      });
      inlineCancelBtn?.addEventListener('click', () => {
        inlineRow?.classList.add('hidden');
        if (inlineInp) inlineInp.value = '';
      });
      inlineSaveBtn?.addEventListener('click', async () => {
        const typeName = inlineInp?.value.trim() || '';
        if (!typeName) {
          inlineInp?.focus();
          return;
        }
        inlineSaveBtn.disabled = true;
        try {
          const color = ASSET_TYPE_SWATCHES[(assetClasses?.length || 0) % ASSET_TYPE_SWATCHES.length];
          const created = await api.saveAssetClass(budget.id, '', typeName, color, 0, assetClasses?.length || 0, 'variable', '');
          if (Array.isArray(assetClasses)) assetClasses.push(created);
          const opt = document.createElement('option');
          opt.value = created.id;
          opt.textContent = created.name;
          classSel.appendChild(opt);
          classSel.value = created.id;
          classSel.dispatchEvent(new Event('change', { bubbles: true }));
          inlineRow?.classList.add('hidden');
          if (inlineInp) inlineInp.value = '';
          showToast(`Created asset type ${created.name}`, 'success');
        } catch (err) {
          errEl.textContent = err.message || 'Failed to create asset type.';
          errEl.classList.remove('hidden');
        } finally {
          inlineSaveBtn.disabled = false;
        }
      });

      kindSel?.addEventListener('change', () => {
        if (!isEdit) {
          precInp.value = kindSel.value === 'cash' ? '2' : '4';
          if (kindSel.value === 'cash' && !classSel.value) {
            const cashCls = (assetClasses || []).find((c) => {
              const nm = String(c.name || '').trim().toLowerCase();
              return nm === 'cash' || nm.includes('cash');
            });
            if (cashCls) {
              classSel.value = cashCls.id;
              classSel.dispatchEvent(new Event('change', { bubbles: true }));
            }
          }
        }
        syncVisibility();
      });
      valModeSel?.addEventListener('change', syncVisibility);
      codeInp?.focus();

      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const code = codeInp.value.trim().toUpperCase();
        const name = nameInp.value.trim() || code;
        const k = kindSel.value;
        const qCcy = k === 'cash' ? code : quoteSel.value.trim().toUpperCase();
        const precision = Math.max(0, Math.min(8, Number.parseInt(precInp.value || '2', 10) || 0));

        if (!code) {
          errEl.textContent = 'Asset code is required.';
          errEl.classList.remove('hidden');
          return;
        }

        let unitPriceMicros = 0;
        if (k === 'security') {
          const rawPrice = priceInp.value.trim();
          if (rawPrice !== '') {
            const pNum = Number.parseFloat(rawPrice.replace(/,/g, ''));
            if (!Number.isFinite(pNum) || pNum < 0) {
              errEl.textContent = 'Enter a valid non-negative unit price.';
              errEl.classList.remove('hidden');
              return;
            }
            unitPriceMicros = Math.round(pNum * 1e6);
          }
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Saving…';
        try {
          const saved = await api.saveAsset({
            id: asset?.id || '',
            budgetId: budget.id,
            code,
            name,
            kind: k,
            quoteCurrency: qCcy,
            precision,
            assetClassId: classSel.value || '',
            ticker: k === 'security' ? tickerInp.value.trim() : '',
            valuationMode: k === 'security' ? valModeSel.value : 'manual',
            unitPriceMicros,
            pricePluginId: k === 'security' && valModeSel.value === 'price_plugin' ? (pluginSel.value || '') : '',
            priceParamsJson: k === 'security' && valModeSel.value === 'price_plugin' ? paramsInp.value.trim() : '',
            notes: notesInp.value.trim(),
          });
          showToast(isEdit ? `Updated asset ${saved.code}` : `Created asset ${saved.code}`, 'success');
          close();
          if (typeof onSaved === 'function') await onSaved(saved);
        } catch (err) {
          errEl.textContent = err.message || 'Failed to save asset.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = isEdit ? 'Save Changes' : 'Create Asset';
        }
      });
    },
  });
}

export function createAssetsViewController() {
  let activeTab = loadSavedAssetsTab(); // 'assets' | 'allocation'
  let assets = [];
  let positions = [];
  let assetClasses = [];
  let priceFetchers = [];
  let fxRates = [];
  let searchQuery = '';
  let typeFilter = 'all'; // 'all' | 'cash' | 'unclassified' | <assetClassId>
  let refreshing = false;
  let localSeq = 0;
  let latestCtx = null;
  const allocationView = createAllocationViewController();

  function buildTabBarHtml() {
    return `
      <div class="reports-tabs" role="tablist" aria-label="Assets sections" data-testid="assets-tab-bar">
        <button
          type="button"
          role="tab"
          aria-selected="${activeTab === 'assets' ? 'true' : 'false'}"
          class="reports-tab-btn ${activeTab === 'assets' ? 'active' : ''}"
          data-assets-tab="assets"
          data-testid="assets-tab-assets"
        >Assets</button>
        <button
          type="button"
          role="tab"
          aria-selected="${activeTab === 'allocation' ? 'true' : 'false'}"
          class="reports-tab-btn ${activeTab === 'allocation' ? 'active' : ''}"
          data-assets-tab="allocation"
          data-testid="assets-tab-allocation"
        >Asset Allocation</button>
      </div>
    `;
  }

  function bindTabClicks(container, ctx) {
    container.querySelectorAll('[data-assets-tab]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const next = btn.getAttribute('data-assets-tab');
        if (!next || next === activeTab) return;
        activeTab = next;
        saveAssetsTab(activeTab);
        container.scrollTop = 0;
        render(container, { ...(latestCtx || ctx), focusAssetId: null });
      });
    });
  }

  async function render(container, ctx) {
    latestCtx = ctx;
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    const { budget } = ctx;
    if (!budget) {
      container.innerHTML = `<div class="view-page"><div class="panel-card"><div class="panel-body"><div class="chart-empty">Create a budget first to manage assets.</div></div></div></div>`;
      return;
    }

    const pendingFocusAssetId = ctx.focusAssetId || null;
    const forceAssetsTab = Boolean(ctx.consumeForceAssetsTab?.());
    if (pendingFocusAssetId || forceAssetsTab) {
      activeTab = 'assets';
      saveAssetsTab('assets');
    }
    if (pendingFocusAssetId) {
      ctx.clearFocusAsset?.();
      ctx.focusAssetId = null;
      if (latestCtx) latestCtx.focusAssetId = null;
    }

    if (activeTab === 'allocation') {
      const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
      const existingSlot = container.querySelector('#assets-allocation-slot');
      if (!existingSlot) {
        container.innerHTML = `
          <div class="view-page assets-page" data-testid="assets-view">
            <header class="view-header">
              <div class="view-header-left">
                <h1 class="view-title">Assets</h1>
                <span class="swiss-tag mono-text" id="assets-alloc-base-tag">BASE · ${escapeHtml(baseCcy)}</span>
              </div>
              <div class="view-header-actions reports-header-actions">
                ${buildTabBarHtml()}
              </div>
            </header>
            <div id="assets-allocation-slot" data-testid="assets-allocation-slot"></div>
          </div>
        `;
        bindTabClicks(container, ctx);
      }
      const slot = container.querySelector('#assets-allocation-slot');
      if (slot) {
        await allocationView.render(slot, {
          ...ctx,
          isStale: () => stale() || activeTab !== 'allocation',
        });
      }
      return;
    }

    if (assets.length === 0) {
      container.innerHTML = `<div class="view-page"><div class="view-loading">Loading assets…</div></div>`;
    }

    try {
      const [assetList, posList, allocReport, fetchers, freshFX] = await Promise.all([
        api.getAssets(budget.id),
        api.getPositions(budget.id),
        api.getAssetAllocation(budget.id, 0).catch(() => null),
        api.listPriceFetchers(budget.id).catch(() => []),
        api.listFXRates().catch(() => ctx.fxRates || []),
      ]);
      if (stale() || activeTab !== 'assets') return;
      assets = Array.isArray(assetList) ? assetList : [];
      positions = Array.isArray(posList) ? posList : [];
      assetClasses = Array.isArray(allocReport?.classes) ? allocReport.classes : [];
      priceFetchers = Array.isArray(fetchers) ? fetchers : [];
      fxRates = Array.isArray(freshFX) ? freshFX : (Array.isArray(ctx.fxRates) ? ctx.fxRates : []);
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="view-page"><div class="inline-error">${escapeHtml(err.message || 'Failed to load assets')}</div></div>`;
      return;
    }

    draw(container, ctx);

    // If caller requested opening a specific asset detail immediately (e.g. jump from Allocation)
    if (pendingFocusAssetId) {
      const target = assets.find((a) => a.id === pendingFocusAssetId);
      if (target) {
        openAssetDetailModal(target, container, ctx);
      }
    }
  }

  async function openAssetDetailModal(asset, container, ctx) {
    const { budget, onDataMutated, onNavigatePosition } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const assetPositions = positions.filter((p) => p.assetId === asset.id);
    let history = [];
    try {
      const list = await api.getAssetPriceHistory(budget.id, asset.id, 60);
      history = Array.isArray(list) ? list : [];
    } catch {
      history = [];
    }

    const posRowsHtml = assetPositions.length > 0
      ? assetPositions.map((p) => `
          <tr class="asset-detail-pos-row" data-jump-pos="${escapeAttr(p.id)}" data-testid="asset-detail-pos-${escapeAttr(p.id)}">
            <td><strong>${escapeHtml(p.accountName)}</strong></td>
            <td class="col-num tabular-num">${escapeHtml(formatScaledUnits(p.quantityScaled, p.precision))} ${escapeHtml(p.assetCode)}</td>
            <td class="col-num tabular-num">${escapeHtml(formatMinorToBase(p.marketValueBaseMinor, baseCcy))}</td>
            <td>
              ${p.onBudget ? '<span class="swiss-tag">Budgeted</span>' : '<span class="swiss-tag">Off-Budget</span>'}
              ${p.inAllocation ? '<span class="swiss-tag">In Allocation</span>' : ''}
            </td>
          </tr>
        `).join('')
      : `<tr><td colspan="4" class="table-empty-cell">No positions hold ${escapeHtml(asset.code)} yet.</td></tr>`;

    const historyRowsHtml = history.length > 0
      ? history.map((h) => `
          <tr>
            <td class="mono-text tabular-num">${escapeHtml(h.date)}</td>
            <td class="col-num tabular-num">${asset.kind === 'cash'
              ? escapeHtml(Number(h.rate || 0).toFixed(4))
              : escapeHtml(formatPriceMicros(h.priceMicros, h.quoteCurrency || asset.quoteCurrency))}</td>
            <td><span class="swiss-tag">${escapeHtml(h.source || 'manual')}</span></td>
          </tr>
        `).join('')
      : `<tr><td colspan="3" class="table-empty-cell">No price history snapshots yet.</td></tr>`;

    const isBaseCashAsset = asset.kind === 'cash' && String(asset.code || '').trim().toUpperCase() === baseCcy;
    const detailTitle = String(asset.name || '').trim().toUpperCase() === String(asset.code || '').trim().toUpperCase()
      ? asset.code
      : `${asset.code} · ${asset.name}`;

    openModal({
      title: detailTitle,
      kicker: asset.kind === 'cash' ? 'CASH CURRENCY' : (asset.assetClassName || 'SECURITY'),
      width: 'lg',
      testId: 'asset-detail-modal',
      bodyHtml: `
        <div class="asset-detail-summary">
          <div class="asset-detail-stat">
            <span class="micro-label">TOTAL HOLDINGS</span>
            <strong class="tabular-num">${escapeHtml(formatScaledUnits(asset.totalQuantityScaled, asset.precision))} ${escapeHtml(asset.code)}</strong>
          </div>
          <div class="asset-detail-stat">
            <span class="micro-label">LATEST ${asset.kind === 'cash' ? 'FX RATE' : 'PRICE'}</span>
            <strong class="tabular-num">${asset.kind === 'cash'
              ? (() => {
                  const r = getCashFXRateToBase(asset.code, baseCcy, fxRates);
                  return escapeHtml(r > 0 ? `${baseCcy} ${r.toFixed(4)}` : '—');
                })()
              : escapeHtml(formatPriceMicros(asset.unitPriceMicros, asset.quoteCurrency))}</strong>
          </div>
          <div class="asset-detail-stat">
            <span class="micro-label">MARKET VALUE (${escapeHtml(baseCcy)})</span>
            <strong class="tabular-num">${escapeHtml(formatMinorToBase(asset.totalMarketBaseMinor, baseCcy))}</strong>
          </div>
        </div>

        ${asset.priceError ? `<div class="inline-error">${escapeHtml(asset.priceError)}</div>` : ''}

        <div class="asset-detail-section">
          <div class="asset-detail-section-hdr">
            <h3 class="panel-title">Positions (${assetPositions.length})</h3>
          </div>
          <table class="swiss-table">
            <thead>
              <tr>
                <th>ACCOUNT</th>
                <th class="col-num">UNITS</th>
                <th class="col-num">VALUE (${escapeHtml(baseCcy)})</th>
                <th>SCOPE</th>
              </tr>
            </thead>
            <tbody>${posRowsHtml}</tbody>
          </table>
        </div>

        ${isBaseCashAsset ? '' : `
          <div class="asset-detail-section">
            <div class="asset-detail-section-hdr">
              <h3 class="panel-title">Manual Price Snapshot</h3>
            </div>
            <form id="asset-manual-price-form" class="asset-manual-price-row" novalidate>
              <input type="date" id="ap-date" class="input input-sm mono-text" value="${todayISO()}" data-testid="asset-price-date-input" />
              <input type="text" inputmode="decimal" id="ap-val" class="input input-sm mono-num" placeholder="${escapeAttr(asset.kind === 'cash' ? `1 ${asset.code} in ${baseCcy}` : `Price (${asset.quoteCurrency})`)}" data-testid="asset-price-val-input" />
              <button type="submit" class="btn btn-primary btn-sm" data-testid="asset-price-save-btn">Record Price</button>
            </form>
            <div class="inline-error hidden" id="ap-error"></div>
          </div>

          <div class="asset-detail-section">
            <div class="asset-detail-section-hdr">
              <h3 class="panel-title">Price History</h3>
            </div>
            <div class="asset-history-scroll">
              <table class="swiss-table" data-testid="asset-price-history-table">
                <thead>
                  <tr>
                    <th>DATE</th>
                    <th class="col-num">${asset.kind === 'cash' ? `RATE (${escapeHtml(baseCcy)})` : `PRICE (${escapeHtml(asset.quoteCurrency)})`}</th>
                    <th>SOURCE</th>
                  </tr>
                </thead>
                <tbody>${historyRowsHtml}</tbody>
              </table>
            </div>
          </div>
        `}
      `,
      footerHtml: `
        <button type="button" class="btn btn-danger-outline btn-sm" id="asset-detail-delete-btn" data-testid="asset-detail-delete-btn" ${asset.positionCount > 0 ? 'disabled title="Delete or empty all positions using this asset first"' : ''}>Delete Asset</button>
        <div class="asset-detail-footer-right">
          <button type="button" class="btn btn-secondary btn-sm" id="asset-detail-edit-btn" data-testid="asset-detail-edit-btn">Edit Settings</button>
          <button type="button" class="btn btn-primary btn-sm" data-modal-close data-testid="asset-detail-done-btn">Done</button>
        </div>
      `,
      onMount: (card, close) => {

        card.querySelectorAll('[data-jump-pos]').forEach((row) => {
          row.addEventListener('click', () => {
            const posId = row.getAttribute('data-jump-pos');
            if (posId && typeof onNavigatePosition === 'function') {
              close();
              onNavigatePosition(posId);
            }
          });
        });

        card.querySelector('#asset-detail-edit-btn')?.addEventListener('click', () => {
          close();
          openAssetEditorModal({
            budget,
            asset,
            assetClasses,
            priceFetchers,
            fxRates,
            onSaved: async () => {
              await onDataMutated();
            },
          });
        });

        card.querySelector('#asset-detail-delete-btn')?.addEventListener('click', async () => {
          const ok = await confirmDialog({
            title: 'Delete Asset',
            message: `Delete unused asset "${asset.code} · ${asset.name}"?`,
            confirmLabel: 'Delete Asset',
            danger: true,
          });
          if (!ok) return;
          try {
            await api.deleteAsset(budget.id, asset.id);
            showToast(`Deleted asset ${asset.code}`, 'info');
            close();
            await onDataMutated();
          } catch (err) {
            showToast(err.message || 'Failed to delete asset', 'error');
          }
        });

        card.querySelector('#asset-manual-price-form')?.addEventListener('submit', async (e) => {
          e.preventDefault();
          const dateVal = card.querySelector('#ap-date')?.value?.trim() || todayISO();
          const rawVal = card.querySelector('#ap-val')?.value?.trim() || '';
          const errEl = card.querySelector('#ap-error');
          const num = Number.parseFloat(rawVal.replace(/,/g, ''));
          if (!Number.isFinite(num) || num <= 0) {
            if (errEl) {
              errEl.textContent = 'Enter a valid positive price/rate.';
              errEl.classList.remove('hidden');
            }
            return;
          }
          if (errEl) errEl.classList.add('hidden');
          try {
            const isCash = asset.kind === 'cash';
            const priceMicros = isCash ? 1000000 : Math.round(num * 1e6);
            const rate = isCash ? num : 0;
            const quoteCcy = isCash ? baseCcy : (asset.quoteCurrency || baseCcy);
            await api.upsertAssetPrice(budget.id, asset.id, dateVal, priceMicros, rate, quoteCcy);
            if (isCash && asset.code.toUpperCase() !== baseCcy && dateVal >= todayISO()) {
              await api.setFXRate(asset.code, num).catch(() => {});
            }
            showToast(`Recorded ${asset.code} price for ${dateVal}`, 'success');
            close();
            await onDataMutated();
          } catch (err) {
            if (errEl) {
              errEl.textContent = err.message || 'Failed to record price';
              errEl.classList.remove('hidden');
            }
          }
        });
      },
    });
  }

  function draw(container, ctx) {
    const { budget, onDataMutated } = ctx;
    const baseCcy = (budget.currencyCode || 'USD').toUpperCase();
    const q = searchQuery.trim().toLowerCase();

    const filtered = assets.filter((a) => {
      if (typeFilter === 'unclassified' && Boolean(a.assetClassId)) return false;
      if (typeFilter !== 'all' && typeFilter !== 'unclassified') {
        if (a.assetClassId !== typeFilter) return false;
      }
      if (q) {
        const hay = `${a.code} ${a.name} ${a.ticker || ''} ${a.assetClassName || ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    // Group ALL assets (cash & securities) uniformly by assetClassId (falling back to Unclassified)
    const assetsByClassId = new Map();
    const unclassifiedAssets = [];
    for (const a of filtered) {
      if (a.assetClassId) {
        if (!assetsByClassId.has(a.assetClassId)) assetsByClassId.set(a.assetClassId, []);
        assetsByClassId.get(a.assetClassId).push(a);
      } else {
        unclassifiedAssets.push(a);
      }
    }

    const totalCashCount = assets.filter((a) => a.kind === 'cash').length;
    const totalMarketBaseMinor = assets.reduce((sum, a) => sum + Number(a.totalMarketBaseMinor || 0), 0);
    const errorCount = assets.filter((a) => Boolean(a.priceError)).length;
    const hasUnclassified = assets.some((a) => !a.assetClassId);

    // Ensure active typeFilter still exists
    if (
      typeFilter !== 'all' &&
      typeFilter !== 'unclassified' &&
      !assetClasses.some((c) => c.id === typeFilter)
    ) {
      typeFilter = 'all';
    }

    const renderAssetRow = (a) => {
      const isCash = a.kind === 'cash';
      const cashRate = isCash ? getCashFXRateToBase(a.code, baseCcy, fxRates) : 0;
      const priceCell = isCash
        ? (a.code === baseCcy ? '1.0000' : (cashRate > 0 ? `${baseCcy} ${cashRate.toFixed(4)}` : '—'))
        : formatPriceMicros(a.unitPriceMicros, a.quoteCurrency);
      const sourceLabel = isCash
        ? 'FX'
        : (a.valuationMode === 'live_ticker' ? (a.ticker || 'Live') : (a.valuationMode === 'price_plugin' ? 'Plugin' : 'Manual'));

      return `
        <tr class="asset-catalog-row" data-asset-id="${escapeAttr(a.id)}" data-testid="asset-row-${escapeAttr(a.code)}">
          <td class="mono-text">
            <strong>${escapeHtml(a.code)}</strong>
            ${a.priceError ? `<span class="swiss-pill swiss-pill-red" title="${escapeAttr(a.priceError)}">ERR</span>` : ''}
          </td>
          <td>${escapeHtml(a.name)}</td>
          <td class="col-num tabular-num">${formatCount(a.positionCount || 0)}</td>
          <td class="col-num tabular-num">${escapeHtml(formatScaledUnits(a.totalQuantityScaled, a.precision))}</td>
          <td class="col-num tabular-num">${escapeHtml(priceCell)}</td>
          <td class="col-num tabular-num"><strong>${escapeHtml(formatMinorToBase(a.totalMarketBaseMinor, baseCcy))}</strong></td>
          <td><span class="swiss-tag">${escapeHtml(sourceLabel)}</span></td>
          <td class="col-actions">
            <button type="button" class="micro-icon-btn" data-edit-asset="${escapeAttr(a.id)}" data-testid="asset-edit-${escapeAttr(a.code)}">Edit</button>
          </td>
        </tr>
      `;
    };

    const renderGroupCard = (title, list, testId, assetClass = null) => {
      const emptyRowHtml = `
        <tr class="asset-empty-type-row">
          <td colspan="8">
            <div class="asset-empty-type-inner">
              <span>No assets in ${escapeHtml(title)} yet.</span>
              ${assetClass ? `<button type="button" class="micro-link-btn" data-add-asset-in-type="${escapeAttr(assetClass.id)}" data-testid="assets-empty-add-${escapeAttr(assetClass.id)}">+ Add Asset</button>` : ''}
            </div>
          </td>
        </tr>
      `;
      return `
        <section class="panel-card table-card" data-testid="${escapeAttr(testId)}">
          <div class="panel-header">
            <h2 class="panel-title asset-group-title">
              ${assetClass?.color ? `<span class="asset-type-dot" style="background: ${themeChartColor(assetClass.color)};" aria-hidden="true"></span>` : ''}
              ${escapeHtml(title)}
            </h2>
            <div class="asset-group-hdr-actions">
              <span class="mono-meta">${list.length} ASSET${list.length === 1 ? '' : 'S'}</span>
              ${assetClass ? `
                <button type="button" class="micro-icon-btn" data-add-asset-in-type="${escapeAttr(assetClass.id)}" data-testid="asset-type-add-${escapeAttr(assetClass.id)}" title="Add asset to ${escapeAttr(title)}">+ Add</button>
                <button type="button" class="micro-icon-btn" data-edit-asset-type="${escapeAttr(assetClass.id)}" data-testid="asset-type-edit-${escapeAttr(assetClass.id)}" title="Edit ${escapeAttr(title)}">Edit</button>
              ` : ''}
            </div>
          </div>
          <table class="swiss-table assets-table">
            <colgroup>
              <col style="width: 12%;" />
              <col style="width: 26%;" />
              <col style="width: 9%;" />
              <col style="width: 13%;" />
              <col style="width: 13%;" />
              <col style="width: 15%;" />
              <col style="width: 8%;" />
              <col style="width: 68px;" />
            </colgroup>
            <thead>
              <tr>
                <th>CODE</th>
                <th>NAME</th>
                <th class="col-num">POSITIONS</th>
                <th class="col-num">TOTAL UNITS</th>
                <th class="col-num">PRICE / FX</th>
                <th class="col-num">VALUE (${escapeHtml(baseCcy)})</th>
                <th>SOURCE</th>
                <th class="col-actions">ACTIONS</th>
              </tr>
            </thead>
            <tbody>
              ${list.length > 0 ? list.map(renderAssetRow).join('') : emptyRowHtml}
            </tbody>
          </table>
        </section>
      `;
    };

    let groupsHtml = '';
    const orderedClasses = [...assetClasses].sort(
      (a, b) => (a.sortOrder || 0) - (b.sortOrder || 0) || (a.name || '').localeCompare(b.name || '')
    );
    for (const cls of orderedClasses) {
      if (typeFilter !== 'all' && typeFilter !== cls.id) continue;
      const list = assetsByClassId.get(cls.id) || [];
      if (q && list.length === 0 && !cls.name.toLowerCase().includes(q)) continue;
      const slug = cls.name.toLowerCase().replace(/[^a-z0-9]+/g, '-');
      groupsHtml += renderGroupCard(cls.name, list, `assets-group-${slug}`, cls);
    }
    if ((typeFilter === 'all' || typeFilter === 'unclassified') && unclassifiedAssets.length > 0) {
      groupsHtml += renderGroupCard('Unclassified', unclassifiedAssets, 'assets-group-unclassified');
    }
    if (!groupsHtml) {
      groupsHtml = `<div class="panel-card"><div class="panel-body"><div class="chart-empty">No assets match the current filter.</div></div></div>`;
    }

    const typeFilterOpts = [
      `<option value="all" ${typeFilter === 'all' ? 'selected' : ''}>All Asset Types</option>`,
      ...orderedClasses.map(
        (c) => `<option value="${escapeAttr(c.id)}" ${typeFilter === c.id ? 'selected' : ''}>${escapeHtml(c.name)}</option>`
      ),
      hasUnclassified ? `<option value="unclassified" ${typeFilter === 'unclassified' ? 'selected' : ''}>Unclassified</option>` : '',
    ].filter(Boolean).join('');

    container.innerHTML = `
      <div class="view-page assets-page" data-testid="assets-view">
        <header class="view-header">
          <div class="view-header-left">
            <h1 class="view-title">Assets</h1>
            <span class="swiss-tag mono-text">BASE · ${escapeHtml(baseCcy)}</span>
          </div>
          <div class="view-header-actions reports-header-actions">
            <button type="button" class="btn btn-secondary btn-sm" id="assets-refresh-all-btn" data-testid="assets-refresh-all-btn" ${refreshing ? 'disabled' : ''}>
              ${refreshing ? 'Refreshing…' : 'Refresh All Prices & FX'}
            </button>
            <button type="button" class="btn btn-secondary btn-sm" id="assets-new-type-btn" data-testid="assets-new-type-btn">+ Asset Type</button>
            <button type="button" class="btn btn-primary btn-sm" id="assets-new-btn" data-testid="assets-new-btn">+ New Asset</button>
            ${buildTabBarHtml()}
          </div>
        </header>

        <section class="kpi-strip kpi-strip-3">
          <div class="kpi-cell kpi-cell-hero">
            <div class="kpi-label">TOTAL MARKET VALUE (${escapeHtml(baseCcy)})</div>
            <div class="kpi-value tabular-num" data-testid="assets-total-value">${escapeHtml(formatMinorToBase(totalMarketBaseMinor, baseCcy))}</div>
            <div class="kpi-sub">Across all active positions</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">TRACKED ASSETS</div>
            <div class="kpi-value tabular-num">${formatCount(assets.length)}</div>
            <div class="kpi-sub">${totalCashCount} Cash · ${orderedClasses.length} Custom Type${orderedClasses.length === 1 ? '' : 's'}</div>
          </div>
          <div class="kpi-cell">
            <div class="kpi-label">PRICE FEED STATUS</div>
            <div class="kpi-value tabular-num ${errorCount > 0 ? 'kpi-value-red' : ''}">${errorCount > 0 ? `${errorCount} Error${errorCount === 1 ? '' : 's'}` : 'Healthy'}</div>
            <div class="kpi-sub">Live FX & security snapshots</div>
          </div>
        </section>

        <div class="assets-toolbar">
          <input type="search" id="assets-search-input" class="input input-sm" placeholder="Search code, name, ticker…" value="${escapeAttr(searchQuery)}" data-testid="assets-search-input" />
          <select id="assets-type-filter" class="select select-sm assets-type-filter" data-testid="assets-type-filter" aria-label="Filter by asset type">
            ${typeFilterOpts}
          </select>
        </div>

        ${groupsHtml}
      </div>
    `;

    bindTabClicks(container, ctx);

    const searchInp = container.querySelector('#assets-search-input');
    searchInp?.addEventListener('input', (e) => {
      searchQuery = e.target.value;
      const pos = e.target.selectionStart;
      draw(container, ctx);
      const next = container.querySelector('#assets-search-input');
      if (next) {
        next.focus();
        next.setSelectionRange(pos, pos);
      }
    });

    container.querySelector('#assets-type-filter')?.addEventListener('change', (e) => {
      typeFilter = e.target.value || 'all';
      draw(container, ctx);
    });

    container.querySelector('#assets-new-type-btn')?.addEventListener('click', () => {
      openAssetTypeModal({
        budget,
        assetClass: null,
        sortOrder: assetClasses.length,
        onSaved: async () => {
          await onDataMutated();
        },
      });
    });

    container.querySelectorAll('[data-edit-asset-type]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const id = btn.getAttribute('data-edit-asset-type');
        const cls = assetClasses.find((c) => c.id === id);
        if (!cls) return;
        openAssetTypeModal({
          budget,
          assetClass: cls,
          sortOrder: cls.sortOrder || 0,
          onSaved: async () => {
            await onDataMutated();
          },
        });
      });
    });

    container.querySelectorAll('[data-add-asset-in-type]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const clsId = btn.getAttribute('data-add-asset-in-type') || '';
        const cls = assetClasses.find((c) => c.id === clsId);
        const isCashClass = String(cls?.name || '').trim().toLowerCase() === 'cash';
        openAssetEditorModal({
          budget,
          asset: null,
          defaultKind: isCashClass ? 'cash' : 'security',
          defaultAssetClassId: clsId,
          assetClasses,
          priceFetchers,
          fxRates,
          onSaved: async () => {
            await onDataMutated();
          },
        });
      });
    });

    container.querySelector('#assets-new-btn')?.addEventListener('click', () => {
      const preselectedClassId =
        typeFilter !== 'all' && typeFilter !== 'unclassified' ? typeFilter : '';
      const cls = preselectedClassId ? assetClasses.find((c) => c.id === preselectedClassId) : null;
      const isCashClass = String(cls?.name || '').trim().toLowerCase() === 'cash';
      openAssetEditorModal({
        budget,
        asset: null,
        defaultKind: isCashClass ? 'cash' : 'security',
        defaultAssetClassId: preselectedClassId,
        assetClasses,
        priceFetchers,
        fxRates,
        onSaved: async () => {
          await onDataMutated();
        },
      });
    });

    container.querySelector('#assets-refresh-all-btn')?.addEventListener('click', async () => {
      if (refreshing) return;
      refreshing = true;
      const refreshSeq = localSeq;
      draw(container, ctx);
      try {
        const res = await api.refreshAllPricesAndFX(budget.id);
        const updated = Number(res?.updated || 0);
        const errs = Number(res?.failed || 0);
        showToast(
          errs > 0
            ? `Refreshed ${updated} price${updated === 1 ? '' : 's'} (${errs} error${errs === 1 ? '' : 's'})`
            : `Refreshed ${updated} price${updated === 1 ? '' : 's'} & FX rates`,
          errs > 0 ? 'info' : 'success'
        );
        refreshing = false;
        await onDataMutated();
      } catch (err) {
        refreshing = false;
        showToast(err.message || 'Refresh failed', 'error');
        if (!ctx.isStale?.() && activeTab === 'assets' && refreshSeq === localSeq) {
          draw(container, ctx);
        }
      }
    });

    container.querySelectorAll('[data-edit-asset]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        const id = btn.getAttribute('data-edit-asset');
        const asset = assets.find((a) => a.id === id);
        if (!asset) return;
        openAssetEditorModal({
          budget,
          asset,
          assetClasses,
          priceFetchers,
          fxRates,
          onSaved: async () => {
            await onDataMutated();
          },
        });
      });
    });

    container.querySelectorAll('tr.asset-catalog-row[data-asset-id]').forEach((row) => {
      row.addEventListener('click', (e) => {
        if (e.target.closest('button')) return;
        const id = row.getAttribute('data-asset-id');
        const asset = assets.find((a) => a.id === id);
        if (asset) openAssetDetailModal(asset, container, ctx);
      });
    });
  }

  return { render };
}
