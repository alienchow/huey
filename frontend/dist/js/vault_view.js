/**
 * 04 Vault & FX View (`vault_view.js`).
 * Active encrypted vault details, Multi-Currency Base Currency & FX Rates panel,
 * Legacy Budget Detector & Multi-Currency Merger, and Security (Change Passphrase / Lock).
 */

import { api, isWailsRuntime } from './api.js';
import {
  escapeHtml,
  escapeAttr,
  formatBytes,
  formatCount,
  formatDateTime,
  evaluatePasswordStrength,
} from './format.js';
import { showToast, openPromptModal, confirmDialog, CURRENCY_CODES, getTrackedCurrencies } from './ui.js';
import { THEMES, getTheme, setTheme, getMascotSrc } from './theme.js';
import { createPayeesPanelController } from './payees_panel.js';

export function createVaultViewController() {
  let activeTab = 'general'; // 'general' | 'payees'
  let importingPath = null;
  let refreshingFX = false;
  let fxOfflineNotice = '';
  let creatingBackup = false;
  let busyBackupId = null;
  let backupLabelDraft = '';
  let localSeq = 0;
  const payeesPanel = createPayeesPanelController();

  async function render(container, ctx) {
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    let vaultInfo = ctx.vaultInfo;
    let fxRates = Array.isArray(ctx.fxRates) ? ctx.fxRates : [];
    let backups = [];
    try {
      const [freshInfo, freshFX, freshBackups] = await Promise.all([
        api.getVaultInfo().catch(() => vaultInfo),
        api.listFXRates().catch(() => fxRates),
        api.listBackupSnapshots().catch(() => []),
      ]);
      if (freshInfo) vaultInfo = freshInfo;
      if (Array.isArray(freshFX)) fxRates = freshFX;
      if (Array.isArray(freshBackups)) backups = freshBackups;
    } catch {
      // keep existing state if transient
    }

    if (stale()) return;

    const prevScrollTop = container.scrollTop;
    const budget = ctx.budget;
    const baseCcy = (budget?.currencyCode || 'USD').toUpperCase();
    const detectedYNAB = Array.isArray(ctx.detectedYNAB) ? ctx.detectedYNAB : [];
    const accounts = Array.isArray(ctx.accounts) ? ctx.accounts : [];

    const ynabListHtml = detectedYNAB.length > 0
      ? detectedYNAB.map((item, idx) => {
          const isBusy = importingPath === item.path;
          const dateRange = item.earliestDate && item.latestDate
            ? `${item.earliestDate} → ${item.latestDate}`
            : 'No transactions';
          return `
            <div class="ynab-item-card" data-testid="vault-ynab-item-${idx}">
              <div class="ynab-item-main">
                <div class="ynab-item-title-row">
                  <span class="currency-badge">${escapeHtml(item.currencyCode || 'USD')}</span>
                  <span class="ynab-item-name">${escapeHtml(item.name || 'Legacy Budget')}</span>
                  ${item.alreadyImported ? '<span class="swiss-pill swiss-pill-emerald">IMPORTED</span>' : ''}
                </div>
                <div class="ynab-item-path mono-text" title="${escapeAttr(item.path)}">${escapeHtml(item.path)}</div>
                <div class="ynab-item-stats">
                  <span class="tabular-num">${formatCount(item.accountCount)} accts</span>
                  <span class="meta-sep">·</span>
                  <span class="tabular-num">${formatCount(item.categoryCount)} cats</span>
                  <span class="meta-sep">·</span>
                  <span class="tabular-num">${formatCount(item.transactionCount)} txs</span>
                  <span class="meta-sep">·</span>
                  <span class="mono-text">${escapeHtml(dateRange)}</span>
                </div>
              </div>
              <div class="ynab-item-action">
                <button
                  type="button"
                  class="btn ${item.alreadyImported ? 'btn-secondary' : 'btn-primary'} btn-sm"
                  data-vault-import-ynab="${escapeAttr(item.path)}"
                  data-testid="vault-ynab-import-btn-${idx}"
                  ${importingPath !== null ? 'disabled' : ''}
                >${isBusy ? 'Merging…' : (item.alreadyImported ? 'Re-Import' : 'Import & Merge')}</button>
              </div>
            </div>
          `;
        }).join('')
      : `
        <div class="empty-inline-box">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
          <div>
            <div class="empty-inline-title">No legacy budgets detected in default paths</div>
            <div class="empty-inline-desc">Click <strong>Re-scan</strong> or <strong>Browse Folder…</strong> to select a legacy budget folder or a parent folder containing multiple budgets.</div>
          </div>
        </div>
      `;

    const allBaseOpts = getTrackedCurrencies(fxRates, baseCcy);
    const baseSelectOpts = allBaseOpts
      .map((c) => `<option value="${escapeAttr(c)}" ${c === baseCcy ? 'selected' : ''}>${escapeHtml(c)}</option>`)
      .join('');

    const sortedRates = [...fxRates].sort((a, b) => {
      if (a.currencyCode === baseCcy) return -1;
      if (b.currencyCode === baseCcy) return 1;
      return (a.currencyCode || '').localeCompare(b.currencyCode || '');
    });

    const latestFXUpdate = fxRates.reduce((latest, r) => {
      if (!r?.updatedAt) return latest;
      return !latest || String(r.updatedAt) > latest ? String(r.updatedAt) : latest;
    }, '');

    const fxRowsHtml = sortedRates.length > 0
      ? sortedRates.map((r) => {
          const code = (r.currencyCode || '').toUpperCase();
          const isBase = code === baseCcy;
          const rateVal = Number.isFinite(r.rateToBase) ? Number(r.rateToBase.toFixed(6)) : 1;
          return `
            <tr class="fx-rate-row ${isBase ? 'fx-rate-row-base' : ''}" data-testid="fx-rate-row-${escapeAttr(code)}">
              <td class="fx-col-ccy">
                <span class="currency-badge">${escapeHtml(code)}</span>
                ${isBase ? '<span class="swiss-pill swiss-pill-red">BASE</span>' : ''}
              </td>
              <td class="fx-col-eq mono-text">1 ${escapeHtml(code)} =</td>
              <td class="fx-col-input">
                ${isBase ? `
                  <span class="mono-num fx-base-fixed">1.0000 ${escapeHtml(baseCcy)}</span>
                ` : `
                  <div class="fx-input-group">
                    <input
                      type="text"
                      inputmode="decimal"
                      class="input input-sm mono-num fx-rate-input"
                      value="${escapeAttr(String(rateVal))}"
                      data-orig-val="${escapeAttr(String(rateVal))}"
                      data-fx-input="${escapeAttr(code)}"
                      data-testid="fx-rate-input-${escapeAttr(code)}"
                      aria-label="Exchange rate for ${escapeAttr(code)} to ${escapeAttr(baseCcy)}"
                    />
                    <span class="mono-meta">${escapeHtml(baseCcy)}</span>
                  </div>
                `}
              </td>
              <td class="fx-col-action">
                ${isBase ? '' : `
                  <div class="fx-action-group">
                    <button
                      type="button"
                      class="btn btn-secondary btn-sm fx-save-btn"
                      data-fx-save="${escapeAttr(code)}"
                      data-testid="fx-rate-save-${escapeAttr(code)}"
                      disabled
                    >Save</button>
                    <button
                      type="button"
                      class="micro-icon-btn micro-icon-danger fx-remove-btn"
                      data-fx-remove="${escapeAttr(code)}"
                      data-testid="fx-rate-remove-${escapeAttr(code)}"
                      title="Remove ${escapeAttr(code)}"
                      aria-label="Remove ${escapeAttr(code)}"
                    >×</button>
                  </div>
                `}
              </td>
            </tr>
          `;
        }).join('')
      : `<tr><td colspan="4" class="table-empty-cell">Initialize a unified budget to configure FX conversion rates.</td></tr>`;

    container.innerHTML = `
      <div class="view-page" data-testid="vault-view">
        <header class="view-header">
          <div class="view-header-left">
            <h1 class="view-title">Settings</h1>
          </div>
          <div class="view-header-actions reports-header-actions">
            <div class="reports-tabs" role="tablist" aria-label="Settings sections" data-testid="settings-tab-bar">
              <button
                type="button"
                role="tab"
                aria-selected="${activeTab === 'general' ? 'true' : 'false'}"
                class="reports-tab-btn ${activeTab === 'general' ? 'active' : ''}"
                data-settings-tab="general"
                data-testid="settings-tab-general"
              >General &amp; Vault</button>
              <button
                type="button"
                role="tab"
                aria-selected="${activeTab === 'payees' ? 'true' : 'false'}"
                class="reports-tab-btn ${activeTab === 'payees' ? 'active' : ''}"
                data-settings-tab="payees"
                data-testid="settings-tab-payees"
              >Payees</button>
            </div>
          </div>
        </header>

        ${activeTab === 'payees' ? `
          <div id="settings-payees-slot" data-testid="settings-payees-slot"></div>
        ` : `

        <!-- Appearance / Theme Switcher -->
        <section class="panel-card" data-testid="vault-appearance-card">
          <div class="panel-header">
            <div>
              <h2 class="panel-title">Appearance</h2>
            </div>
          </div>
          <div class="panel-body">
            <div class="theme-card-grid" role="group" aria-label="Select interface theme">
              ${THEMES.map((t) => {
                const isActive = getTheme() === t.id;
                return `
                  <button
                    type="button"
                    class="theme-card ${isActive ? 'active' : ''}"
                    data-theme-pick="${escapeAttr(t.id)}"
                    data-testid="theme-card-${escapeAttr(t.id)}"
                    aria-pressed="${isActive ? 'true' : 'false'}"
                  >
                    <div class="theme-card-top">
                      <img src="${escapeAttr(t.mascotSrc)}" alt="${escapeAttr(t.name)} Huey" class="theme-card-mascot" data-huey-anim data-testid="theme-card-mascot-${escapeAttr(t.id)}" />
                      <div class="theme-card-swatches" aria-hidden="true">
                        ${t.swatches.map((hex) => `<span class="theme-swatch" style="background: ${escapeAttr(hex)};"></span>`).join('')}
                      </div>
                    </div>
                    <div class="theme-card-meta">
                      <div class="theme-card-title-row">
                        <span class="theme-card-name">${escapeHtml(t.name)}</span>
                        <span class="swiss-pill theme-card-active-badge ${isActive ? '' : 'hidden'}">ACTIVE</span>
                      </div>
                      <span class="theme-card-sub">${escapeHtml(t.subtitle)}</span>
                    </div>
                  </button>
                `;
              }).join('')}
            </div>
          </div>
        </section>

        <div class="two-col-grid vault-grid">
          <!-- Card 1: Active Encrypted Vault Spec -->
          <section class="panel-card" data-testid="vault-spec-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Vault</h2>
              </div>
              <span class="cipher-badge">
                <span class="status-dot status-dot-emerald"></span>
                UNLOCKED
              </span>
            </div>
            <div class="panel-body">
              <dl class="spec-grid">
                <div class="spec-row">
                  <dt>VAULT FILE</dt>
                  <dd class="strong-dd" data-testid="vault-info-name">${escapeHtml(vaultInfo?.name || 'huey.huey.db')}</dd>
                </div>
                <div class="spec-row">
                  <dt>DISK PATH</dt>
                  <dd class="mono-text break-all" data-testid="vault-info-path">${escapeHtml(vaultInfo?.path || '—')}</dd>
                </div>
                <div class="spec-row">
                  <dt>CIPHER</dt>
                  <dd class="mono-text text-emerald" data-testid="vault-info-cipher">${escapeHtml(vaultInfo?.cipher || 'Adiantum + Argon2id')}</dd>
                </div>
                <div class="spec-row">
                  <dt>FILE SIZE</dt>
                  <dd class="tabular-num" data-testid="vault-info-size">${escapeHtml(formatBytes(vaultInfo?.sizeBytes || 0))}</dd>
                </div>
                <div class="spec-row">
                  <dt>SCHEMA</dt>
                  <dd class="mono-text" data-testid="vault-info-schema">v${escapeHtml(vaultInfo?.schemaVersion || '2')}</dd>
                </div>
                <div class="spec-row">
                  <dt>LEDGER</dt>
                  <dd class="tabular-num" data-testid="vault-info-budgets">
                    ${budget
                      ? `${escapeHtml(baseCcy)} Base · ${formatCount(accounts.length)} accounts · ${formatCount(budget.transactionCount)} txs`
                      : 'Not initialized'}
                  </dd>
                </div>
              </dl>
            </div>
          </section>

          <!-- Card 2: Security & Re-key Password -->
          <section class="panel-card" data-testid="vault-security-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Change Passphrase</h2>
              </div>
            </div>
            <div class="panel-body">
              <form id="change-password-form" class="swiss-form" novalidate>
                <div class="field">
                  <label class="field-label" for="cp-current">CURRENT PASSPHRASE</label>
                  <input id="cp-current" type="password" class="input" autocomplete="current-password" required data-testid="cp-current-input" />
                </div>
                <div class="field">
                  <label class="field-label" for="cp-new">NEW PASSPHRASE</label>
                  <input id="cp-new" type="password" class="input" autocomplete="new-password" placeholder="Minimum 8 characters…" required data-testid="cp-new-input" />
                  <div class="strength-meter" id="cp-strength-meter">
                    <div class="strength-bars">
                      <span class="strength-seg" data-seg="1"></span>
                      <span class="strength-seg" data-seg="2"></span>
                      <span class="strength-seg" data-seg="3"></span>
                      <span class="strength-seg" data-seg="4"></span>
                    </div>
                    <span class="strength-label" id="cp-strength-label">Enter new passphrase</span>
                  </div>
                </div>
                <div class="field">
                  <label class="field-label" for="cp-confirm">CONFIRM NEW PASSPHRASE</label>
                  <input id="cp-confirm" type="password" class="input" autocomplete="new-password" required data-testid="cp-confirm-input" />
                </div>
                <div class="inline-error hidden" id="cp-error" role="alert" data-testid="cp-error"></div>
                <div class="inline-success hidden" id="cp-success" data-testid="cp-success"></div>
                <div class="form-actions-row">
                  <button type="submit" class="btn btn-primary" id="cp-submit-btn" data-testid="cp-submit-btn">Update Passphrase</button>
                </div>
              </form>
            </div>
          </section>

          <!-- Card 3: Multi-Currency Base & FX Rates -->
          <section class="panel-card" data-testid="vault-fx-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">FX Rates</h2>
              </div>
              <div class="panel-header-actions">
                ${budget ? `
                  <button
                    type="button"
                    class="btn btn-secondary btn-sm"
                    id="fx-refresh-btn"
                    data-testid="fx-refresh-btn"
                    ${refreshingFX ? 'disabled' : ''}
                  >${refreshingFX ? 'Refreshing…' : 'Refresh Live Rates'}</button>
                  <span class="currency-badge" data-testid="fx-card-base-badge">BASE · ${escapeHtml(baseCcy)}</span>
                ` : `<button type="button" class="btn btn-primary btn-sm" id="vault-init-budget-btn" data-testid="vault-init-budget-btn">Initialize Ledger</button>`}
              </div>
            </div>
            <div class="panel-body">
              ${budget ? `
                <div class="base-currency-bar">
                  <div class="field base-currency-field">
                    <label class="field-label" for="base-currency-select">BASE REPORTING CURRENCY</label>
                    <div class="base-currency-row">
                      <select id="base-currency-select" class="select select-sm mono-text" data-testid="base-currency-select">
                        ${baseSelectOpts}
                      </select>
                      <button type="button" class="btn btn-primary btn-sm" id="base-currency-save-btn" data-testid="base-currency-save-btn">Update Base</button>
                    </div>
                  </div>
                  <div class="fx-status-strip" data-testid="fx-last-updated">
                    <span class="mono-meta">LAST UPDATED: ${escapeHtml(latestFXUpdate ? formatDateTime(latestFXUpdate) : 'CACHED DEFAULTS')}</span>
                    <span class="mono-meta">AUTO-REFRESH: HOURLY</span>
                  </div>
                  ${fxOfflineNotice ? `
                    <div class="fx-offline-notice" data-testid="fx-offline-notice">${escapeHtml(fxOfflineNotice)}</div>
                  ` : ''}
                  <div class="field-hint">Used for Budget Envelopes, Net Worth, and Analytics rollups. Individual accounts always retain their native currency.</div>
                </div>

                <div class="fx-table-wrap">
                  <table class="swiss-table fx-rates-table" data-testid="fx-rates-table">
                    <thead>
                      <tr>
                        <th class="fx-col-ccy">CURRENCY</th>
                        <th class="fx-col-eq">UNIT</th>
                        <th class="fx-col-input">RATE TO ${escapeHtml(baseCcy)}</th>
                        <th class="fx-col-action"></th>
                      </tr>
                    </thead>
                    <tbody>
                      ${fxRowsHtml}
                    </tbody>
                  </table>
                </div>

                <form id="fx-add-currency-form" class="fx-add-row" data-testid="fx-add-currency-form" novalidate>
                  <input
                    type="text"
                    id="fx-add-code"
                    class="input input-sm mono-text fx-add-code-input"
                    maxlength="3"
                    placeholder="CAD"
                    aria-label="Currency code"
                    data-testid="fx-add-code-input"
                  />
                  <input
                    type="text"
                    inputmode="decimal"
                    id="fx-add-rate"
                    class="input input-sm mono-num fx-add-rate-input"
                    placeholder="Rate to ${escapeAttr(baseCcy)} (opt.)"
                    aria-label="Initial exchange rate"
                    data-testid="fx-add-rate-input"
                  />
                  <button type="submit" class="btn btn-secondary btn-sm" id="fx-add-btn" data-testid="fx-add-btn">+ Add</button>
                </form>
              ` : `
                <div class="empty-inline-box">
                  <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
                  <div>
                    <div class="empty-inline-title">Unified Multi-Currency Ledger not initialized</div>
                    <div class="empty-inline-desc">Import a legacy budget or click <strong>Initialize Ledger</strong> to configure Base Currency &amp; FX rates.</div>
                  </div>
                </div>
              `}
            </div>
          </section>

          <!-- Card 4: Legacy Budget Detector & Multi-Currency Merger -->
          <section class="panel-card" data-testid="vault-ynab-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Legacy Budget Import</h2>
              </div>
              <div class="panel-header-actions">
                <button type="button" class="btn btn-secondary btn-sm" id="vault-rescan-ynab-btn" data-testid="vault-rescan-ynab-btn">Re-scan</button>
                <button type="button" class="btn btn-secondary btn-sm" id="vault-browse-ynab-btn" data-testid="vault-browse-ynab-btn">Browse Folder…</button>
              </div>
            </div>
            <div class="panel-body">
              <div class="ynab-items-list">${ynabListHtml}</div>
            </div>
          </section>
        </div>

        <!-- Card 5: Point-in-Time Vault Backup Snapshots -->
        <section class="panel-card vault-backups-card" data-testid="vault-backups-card">
          <div class="panel-header">
            <div>
              <h2 class="panel-title">Backups</h2>
            </div>
            <div class="panel-header-actions backups-create-row">
              <input
                type="text"
                id="backup-label-input"
                class="input input-sm backups-label-input"
                placeholder="Label (optional)"
                value="${escapeAttr(backupLabelDraft)}"
                data-testid="backup-label-input"
              />
              <button
                type="button"
                class="btn btn-primary btn-sm"
                id="backup-create-btn"
                data-testid="backup-create-btn"
                ${creatingBackup ? 'disabled' : ''}
              >${creatingBackup ? 'Creating…' : 'Create Snapshot'}</button>
            </div>
          </div>
          <div class="panel-body backups-table-wrap">
            <table class="swiss-table backups-table" data-testid="backups-table">
              <thead>
                <tr>
                  <th class="backup-col-time">CREATED</th>
                  <th class="backup-col-label">LABEL</th>
                  <th class="backup-col-type">TYPE</th>
                  <th class="col-num backup-col-size">SIZE</th>
                  <th class="backup-col-actions">ACTIONS</th>
                </tr>
              </thead>
              <tbody>
                ${backups.length > 0
                  ? backups.map((s) => {
                      const isBusy = busyBackupId === s.id;
                      const displayLabel = s.label || s.id;
                      return `
                        <tr class="backup-row" data-backup-id="${escapeAttr(s.id)}" data-testid="backup-row-${escapeAttr(s.id)}">
                          <td class="mono-text tabular-num backup-col-time">${escapeHtml(formatDateTime(s.createdAt))}</td>
                          <td class="backup-col-label">${escapeHtml(displayLabel)}</td>
                          <td class="backup-col-type">
                            <span class="swiss-tag ${s.auto ? '' : 'swiss-tag-emerald'}">${s.auto ? 'AUTO' : 'MANUAL'}</span>
                          </td>
                          <td class="col-num tabular-num text-muted backup-col-size">${escapeHtml(formatBytes(s.sizeBytes))}</td>
                          <td class="backup-col-actions">
                            <div class="tx-row-actions">
                              <button
                                type="button"
                                class="micro-icon-btn"
                                data-backup-restore="${escapeAttr(s.id)}"
                                data-backup-label="${escapeAttr(displayLabel)}"
                                data-testid="backup-restore-${escapeAttr(s.id)}"
                                ${isBusy ? 'disabled' : ''}
                              >${isBusy ? 'Working…' : 'Restore'}</button>
                              <button
                                type="button"
                                class="micro-icon-btn micro-icon-danger"
                                data-backup-delete="${escapeAttr(s.id)}"
                                data-backup-label="${escapeAttr(displayLabel)}"
                                data-testid="backup-delete-${escapeAttr(s.id)}"
                                ${isBusy ? 'disabled' : ''}
                              >Delete</button>
                            </div>
                          </td>
                        </tr>
                      `;
                    }).join('')
                  : `<tr><td colspan="5" class="table-empty-cell">No snapshots yet.</td></tr>`}
              </tbody>
            </table>
          </div>
        </section>
        `}
      </div>
    `;

    container.scrollTop = prevScrollTop;
    bindEvents(container, ctx, baseCcy);

    if (activeTab === 'payees') {
      const slot = container.querySelector('#settings-payees-slot');
      if (slot) {
        await payeesPanel.render(slot, {
          ...ctx,
          isStale: () => stale() || activeTab !== 'payees',
        });
      }
    }
  }

  function bindEvents(container, ctx, currentBaseCcy) {
    container.querySelector('#vault-init-budget-btn')?.addEventListener('click', ctx.onRequestNewBudget);

    container.querySelectorAll('[data-settings-tab]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const next = btn.getAttribute('data-settings-tab');
        if (!next || next === activeTab) return;
        activeTab = next;
        render(container, ctx);
      });
    });

    container.querySelectorAll('[data-theme-pick]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const next = btn.getAttribute('data-theme-pick');
        if (next) setTheme(next);
      });
    });

    // Refresh Live Online FX Rates (graceful offline cache fallback)
    container.querySelector('#fx-refresh-btn')?.addEventListener('click', async () => {
      if (refreshingFX) return;
      refreshingFX = true;
      fxOfflineNotice = '';
      render(container, ctx);
      try {
        await api.refreshFXRates();
        refreshingFX = false;
        fxOfflineNotice = '';
        showToast(`Live FX rates refreshed (${currentBaseCcy} base)`, 'success');
        await ctx.onFXChanged();
      } catch (err) {
        refreshingFX = false;
        fxOfflineNotice = `Offline or FX provider unavailable (${err.message || 'network error'}) — using last cached rates.`;
        showToast('Offline — keeping last cached FX rates', 'info');
        if (!ctx.isStale?.()) {
          render(container, ctx);
        }
      }
    });

    // Update Base Currency
    container.querySelector('#base-currency-save-btn')?.addEventListener('click', async () => {
      const sel = container.querySelector('#base-currency-select');
      const nextBase = sel?.value;
      if (!nextBase || nextBase === currentBaseCcy) {
        showToast(`Base currency is already ${currentBaseCcy}`, 'info');
        return;
      }
      const btn = container.querySelector('#base-currency-save-btn');
      btn.disabled = true;
      btn.textContent = 'Updating…';
      try {
        await api.setBaseCurrency(nextBase);
        fxOfflineNotice = '';
        showToast(`Base currency updated to ${nextBase} and FX rates normalized`, 'success');
        await ctx.onFXChanged();
      } catch (err) {
        showToast(err.message || 'Failed to update base currency', 'error');
        btn.disabled = false;
        btn.textContent = 'Update Base';
      }
    });

    // Enable FX row Save button only when the row's input value is modified
    container.querySelectorAll('[data-fx-input]').forEach((input) => {
      input.addEventListener('input', () => {
        input.classList.remove('input-invalid');
        const row = input.closest('tr');
        const saveBtn = row?.querySelector('[data-fx-save]');
        if (!saveBtn) return;
        const orig = (input.getAttribute('data-orig-val') || '').trim();
        const cur = input.value.trim();
        saveBtn.disabled = cur === '' || cur === orig;
      });
    });

    // Save individual FX rate
    container.querySelectorAll('[data-fx-save]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const ccy = btn.getAttribute('data-fx-save');
        const input = btn.closest('tr')?.querySelector('[data-fx-input]');
        const raw = input?.value?.replace(/,/g, '.').trim() || '';
        const rate = /^\d+(\.\d+)?$/.test(raw) ? Number.parseFloat(raw) : NaN;
        if (!Number.isFinite(rate) || rate <= 0 || rate > 1e9) {
          input?.classList.add('input-invalid');
          showToast(`Enter a valid positive FX rate for ${ccy}`, 'error');
          return;
        }
        input?.classList.remove('input-invalid');
        btn.disabled = true;
        btn.textContent = '…';
        try {
          await api.setFXRate(ccy, rate);
          showToast(`Updated FX rate: 1 ${ccy} = ${rate} ${currentBaseCcy}`, 'success');
          await ctx.onFXChanged();
        } catch (err) {
          showToast(err.message || `Failed to save FX rate for ${ccy}`, 'error');
          btn.disabled = false;
          btn.textContent = 'Save';
        }
      });
    });

    // Add tracked currency
    const fxAddForm = container.querySelector('#fx-add-currency-form');
    const fxAddCode = container.querySelector('#fx-add-code');
    const fxAddRate = container.querySelector('#fx-add-rate');
    const fxAddBtn = container.querySelector('#fx-add-btn');

    fxAddCode?.addEventListener('input', () => {
      fxAddCode.classList.remove('input-invalid');
      fxAddCode.value = fxAddCode.value.replace(/[^a-zA-Z]/g, '').toUpperCase().slice(0, 3);
    });
    fxAddRate?.addEventListener('input', () => fxAddRate.classList.remove('input-invalid'));

    fxAddForm?.addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!ctx.budget) return;
      const code = (fxAddCode?.value || '').trim().toUpperCase();
      if (!/^[A-Z]{3}$/.test(code)) {
        fxAddCode?.classList.add('input-invalid');
        showToast('Enter a 3-letter ISO currency code (e.g. CAD)', 'error');
        fxAddCode?.focus();
        return;
      }
      const rawRate = (fxAddRate?.value || '').replace(/,/g, '.').trim();
      let rate = 0;
      if (rawRate !== '') {
        rate = /^\d+(\.\d+)?$/.test(rawRate) ? Number.parseFloat(rawRate) : NaN;
        if (!Number.isFinite(rate) || rate <= 0 || rate > 1e9) {
          fxAddRate?.classList.add('input-invalid');
          showToast('Enter a valid positive rate or leave blank', 'error');
          fxAddRate?.focus();
          return;
        }
      }
      if (fxAddBtn) {
        fxAddBtn.disabled = true;
        fxAddBtn.textContent = 'Adding…';
      }
      try {
        await api.addCurrency(ctx.budget.id, code, rate);
        showToast(`Added currency ${code}`, 'success');
        await ctx.onFXChanged();
      } catch (err) {
        showToast(err.message || `Failed to add ${code}`, 'error');
        if (fxAddBtn) {
          fxAddBtn.disabled = false;
          fxAddBtn.textContent = '+ Add';
        }
      }
    });

    // Remove tracked currency
    container.querySelectorAll('[data-fx-remove]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        if (!ctx.budget) return;
        const code = btn.getAttribute('data-fx-remove');
        if (!code) return;
        btn.disabled = true;
        try {
          await api.removeCurrency(ctx.budget.id, code);
          showToast(`Removed currency ${code}`, 'info');
          await ctx.onFXChanged();
        } catch (err) {
          showToast(err.message || `Failed to remove ${code}`, 'error');
          btn.disabled = false;
        }
      });
    });

    // Re-scan legacy budget
    container.querySelector('#vault-rescan-ynab-btn')?.addEventListener('click', async () => {
      try {
        await ctx.onRefreshYNAB();
        showToast('Legacy budget folder scan complete', 'info');
        render(container, ctx);
      } catch (err) {
        showToast(err.message || 'Scan failed', 'error');
      }
    });

    // Browse legacy budget (single legacy budget bundle OR parent directory containing multiple legacy budget bundles)
    container.querySelector('#vault-browse-ynab-btn')?.addEventListener('click', async () => {
      const scanFolder = async (folder) => {
        if (!folder) return;
        const found = await api.scanYNAB4Folder(folder);
        const list = Array.isArray(found) ? found : [];
        if (list.length === 0) {
          throw new Error('No legacy budgets found in the selected folder.');
        }
        showToast(`Found ${list.length} legacy budget${list.length > 1 ? "s" : ""}`, 'success');
        ctx.onMergeYNAB(list);
      };

      try {
        const folder = await api.browseYNABFolder();
        if (folder) {
          await scanFolder(folder);
          return;
        }
        if (!isWailsRuntime()) {
          openPromptModal({
            title: 'Scan Legacy Budget Folder',
            kicker: '',
            label: 'FOLDER PATH',
            placeholder: '/path/to/legacy-budget-folder',
            submitLabel: 'Scan Folder',
            testId: 'vault-manual-ynab-modal',
            onSubmit: async (manualFolder) => {
              await scanFolder(manualFolder);
            },
          });
        }
      } catch (err) {
        showToast(err.message || 'Could not scan selected folder for legacy budgets', 'error');
      }
    });

    // Import & merge detected legacy budget
    container.querySelectorAll('[data-vault-import-ynab]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const path = btn.getAttribute('data-vault-import-ynab');
        if (!path || importingPath) return;
        importingPath = path;
        render(container, ctx);
        try {
          const imported = await api.importYNAB4(path, '');
          importingPath = null;
          showToast(`Merged legacy budget into unified ledger (${imported.currencyCode} base)`, 'success');
          await ctx.onImportedBudget(imported);
        } catch (err) {
          importingPath = null;
          showToast(err.message || 'Legacy budget import failed', 'error');
          render(container, ctx);
        }
      });
    });

    // Backup Snapshots: Create, Restore, Delete
    const backupLabelInp = container.querySelector('#backup-label-input');
    backupLabelInp?.addEventListener('input', () => {
      backupLabelDraft = backupLabelInp.value;
    });

    container.querySelector('#backup-create-btn')?.addEventListener('click', async () => {
      if (creatingBackup) return;
      creatingBackup = true;
      const label = (backupLabelInp?.value || '').trim();
      render(container, ctx);
      try {
        await api.createBackupSnapshot(label, false);
        backupLabelDraft = '';
        showToast('Backup snapshot created', 'success');
      } catch (err) {
        showToast(err.message || 'Failed to create snapshot', 'error');
      } finally {
        creatingBackup = false;
        render(container, ctx);
      }
    });

    container.querySelectorAll('[data-backup-restore]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const id = btn.getAttribute('data-backup-restore');
        const label = btn.getAttribute('data-backup-label') || id;
        if (!id || busyBackupId) return;
        const ok = await confirmDialog({
          title: 'Restore Snapshot',
          message: `Restore "${label}"? A safety snapshot of the current vault will be saved first.`,
          confirmLabel: 'Restore',
          danger: true,
        });
        if (!ok) return;
        busyBackupId = id;
        render(container, ctx);
        try {
          await api.restoreBackupSnapshot(id);
          busyBackupId = null;
          showToast(`Restored snapshot "${label}"`, 'success');
          if (typeof ctx.onFXChanged === 'function') {
            await ctx.onFXChanged();
          } else {
            await ctx.onDataMutated?.();
          }
        } catch (err) {
          busyBackupId = null;
          showToast(err.message || 'Failed to restore snapshot', 'error');
          render(container, ctx);
        }
      });
    });

    container.querySelectorAll('[data-backup-delete]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const id = btn.getAttribute('data-backup-delete');
        const label = btn.getAttribute('data-backup-label') || id;
        if (!id || busyBackupId) return;
        const ok = await confirmDialog({
          title: 'Delete Snapshot',
          message: `Permanently delete snapshot "${label}"?`,
          confirmLabel: 'Delete',
          danger: true,
        });
        if (!ok) return;
        busyBackupId = id;
        render(container, ctx);
        try {
          await api.deleteBackupSnapshot(id);
          busyBackupId = null;
          showToast('Snapshot deleted', 'info');
          render(container, ctx);
        } catch (err) {
          busyBackupId = null;
          showToast(err.message || 'Failed to delete snapshot', 'error');
          render(container, ctx);
        }
      });
    });

    // Change Vault Password form
    const cpForm = container.querySelector('#change-password-form');
    const cpNew = container.querySelector('#cp-new');
    const cpCur = container.querySelector('#cp-current');
    const cpConfirm = container.querySelector('#cp-confirm');
    const cpErr = container.querySelector('#cp-error');
    const cpOk = container.querySelector('#cp-success');
    const cpBtn = container.querySelector('#cp-submit-btn');

    cpNew?.addEventListener('input', () => {
      const res = evaluatePasswordStrength(cpNew.value);
      const meter = container.querySelector('#cp-strength-meter');
      const label = container.querySelector('#cp-strength-label');
      if (meter) {
        meter.setAttribute('data-level', res.level);
        meter.querySelectorAll('.strength-seg').forEach((seg) => {
          seg.classList.toggle('active', Number(seg.getAttribute('data-seg')) <= res.score);
        });
      }
      if (label) label.textContent = res.label;
    });

    cpForm?.addEventListener('submit', async (e) => {
      e.preventDefault();
      const cur = cpCur.value;
      const next = cpNew.value;
      const conf = cpConfirm.value;

      cpErr.classList.add('hidden');
      cpOk.classList.add('hidden');

      if (!cur) {
        cpErr.textContent = 'Enter your current master passphrase.';
        cpErr.classList.remove('hidden');
        return;
      }
      if (next.length < 8) {
        cpErr.textContent = 'New passphrase must be at least 8 characters.';
        cpErr.classList.remove('hidden');
        return;
      }
      if (next !== conf) {
        cpErr.textContent = 'New passphrases do not match.';
        cpErr.classList.remove('hidden');
        return;
      }

      cpBtn.disabled = true;
      cpBtn.textContent = 'Updating…';
      try {
        await api.changeVaultPassword(cur, next);
        cpCur.value = '';
        cpNew.value = '';
        cpConfirm.value = '';
        cpOk.textContent = 'Passphrase updated. Use your new passphrase on next unlock.';
        cpOk.classList.remove('hidden');
        showToast('Passphrase updated', 'success');
      } catch (err) {
        cpErr.textContent = err.message || 'Failed to change vault passphrase.';
        cpErr.classList.remove('hidden');
      } finally {
        cpBtn.disabled = false;
        cpBtn.textContent = 'Update Passphrase';
      }
    });
  }

  return { render };
}
