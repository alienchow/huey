/**
 * 04 Settings & Vault View (`vault_view.js`).
 * Active encrypted vault details, Base Currency selector (with direct link to Assets for FX),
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
import { showToast, openPromptModal, confirmDialog, getTrackedCurrencies } from './ui.js';
import { THEMES, getTheme, setTheme, getMascotSrc } from './theme.js';
import { createPayeesPanelController } from './payees_panel.js';

export function createVaultViewController() {
  let activeTab = 'general'; // 'general' | 'payees'
  let importingPath = null;
  let creatingBackup = false;
  let busyBackupId = null;
  let bulkDeletingBackups = false;
  let renamingVault = false;
  let renamingLedger = false;
  let backupLabelDraft = '';
  const selectedBackupIds = new Set();
  let lastBackupAnchorIdx = null;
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

    const validBackupIds = new Set(backups.map((b) => b.id));
    for (const id of [...selectedBackupIds]) {
      if (!validBackupIds.has(id)) selectedBackupIds.delete(id);
    }
    if (selectedBackupIds.size === 0) lastBackupAnchorIdx = null;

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
    const vaultBaseName = String(vaultInfo?.name || 'huey.huey.db').replace(/\.huey\.db$/i, '');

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

              <div class="vault-rename-section">
                <form id="vault-rename-form" class="vault-rename-group" novalidate>
                  <label class="field-label" for="vault-rename-input">RENAME VAULT FILE</label>
                  <div class="vault-rename-row">
                    <div class="vault-rename-input-wrap">
                      <input
                        id="vault-rename-input"
                        type="text"
                        class="input input-sm"
                        value="${escapeAttr(vaultBaseName)}"
                        maxlength="100"
                        placeholder="Vault name"
                        data-testid="vault-rename-input"
                        ${renamingVault ? 'disabled' : ''}
                      />
                      <span class="vault-rename-suffix mono-text">.huey.db</span>
                    </div>
                    <button
                      type="submit"
                      class="btn btn-secondary btn-sm"
                      id="vault-rename-btn"
                      data-testid="vault-rename-btn"
                      ${renamingVault ? 'disabled' : ''}
                    >${renamingVault ? 'Renaming…' : 'Rename'}</button>
                  </div>
                  <div class="inline-error hidden" id="vault-rename-error" data-testid="vault-rename-error"></div>
                </form>

                ${budget ? `
                  <form id="ledger-rename-form" class="vault-rename-group" novalidate>
                    <label class="field-label" for="ledger-rename-input">LEDGER NAME</label>
                    <div class="vault-rename-row">
                      <input
                        id="ledger-rename-input"
                        type="text"
                        class="input input-sm"
                        value="${escapeAttr(budget.name || '')}"
                        maxlength="100"
                        placeholder="Ledger name"
                        data-testid="ledger-rename-input"
                        ${renamingLedger ? 'disabled' : ''}
                      />
                      <button
                        type="submit"
                        class="btn btn-secondary btn-sm"
                        id="ledger-rename-btn"
                        data-testid="ledger-rename-btn"
                        ${renamingLedger ? 'disabled' : ''}
                      >${renamingLedger ? 'Saving…' : 'Rename'}</button>
                    </div>
                    <div class="inline-error hidden" id="ledger-rename-error" data-testid="ledger-rename-error"></div>
                  </form>
                ` : ''}
              </div>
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

          <!-- Card 3: Base Reporting Currency -->
          <section class="panel-card" data-testid="vault-fx-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Base Currency</h2>
              </div>
              <div class="panel-header-actions">
                ${budget
                  ? `<span class="currency-badge" data-testid="fx-card-base-badge">BASE · ${escapeHtml(baseCcy)}</span>`
                  : `<button type="button" class="btn btn-primary btn-sm" id="vault-init-budget-btn" data-testid="vault-init-budget-btn">Initialize Ledger</button>`}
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
                  <div class="field-hint">Used for Budget Envelopes, Net Worth, and Analytics rollups. Individual accounts retain their native currency.</div>
                  <div class="base-currency-assets-row">
                    <button type="button" class="btn btn-secondary btn-sm" id="settings-open-assets-btn" data-testid="settings-open-assets-btn">Manage Currencies &amp; FX in Assets →</button>
                  </div>
                </div>
              ` : `
                <div class="empty-inline-box">
                  <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
                  <div>
                    <div class="empty-inline-title">Ledger not initialized</div>
                    <div class="empty-inline-desc">Import a legacy budget or click <strong>Initialize Ledger</strong> to configure a base currency.</div>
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
            ${selectedBackupIds.size > 0 ? `
              <div class="tx-bulk-bar backups-bulk-bar" data-testid="backups-bulk-bar">
                <div class="tx-bulk-left">
                  <strong class="tabular-num" data-testid="backups-bulk-count">${selectedBackupIds.size} selected</strong>
                </div>
                <div class="tx-bulk-right">
                  <button
                    type="button"
                    class="btn btn-danger btn-sm"
                    id="backup-bulk-delete-btn"
                    data-testid="backup-bulk-delete-btn"
                    ${bulkDeletingBackups ? 'disabled' : ''}
                  >${bulkDeletingBackups ? 'Deleting…' : `Delete Selected (${selectedBackupIds.size})`}</button>
                  <button
                    type="button"
                    class="btn btn-ghost btn-sm"
                    id="backup-bulk-clear-btn"
                    data-testid="backup-bulk-clear-btn"
                    ${bulkDeletingBackups ? 'disabled' : ''}
                  >Clear</button>
                </div>
              </div>
            ` : ''}
            <table class="swiss-table backups-table" data-testid="backups-table">
              <thead>
                <tr>
                  <th class="col-select">
                    <input
                      type="checkbox"
                      id="backup-select-all"
                      class="tx-select-cb"
                      data-testid="backup-select-all"
                      aria-label="Select all snapshots"
                      ${backups.length > 0 && selectedBackupIds.size === backups.length ? 'checked' : ''}
                      ${backups.length === 0 ? 'disabled' : ''}
                    />
                  </th>
                  <th class="backup-col-time">CREATED</th>
                  <th class="backup-col-label">LABEL</th>
                  <th class="backup-col-type">TYPE</th>
                  <th class="col-num backup-col-size">SIZE</th>
                  <th class="backup-col-actions">ACTIONS</th>
                </tr>
              </thead>
              <tbody>
                ${backups.length > 0
                  ? backups.map((s, idx) => {
                      const isBusy = busyBackupId === s.id || bulkDeletingBackups;
                      const isSelected = selectedBackupIds.has(s.id);
                      const displayLabel = s.label || s.id;
                      return `
                        <tr class="backup-row ${isSelected ? 'tx-row-selected' : ''}" data-backup-id="${escapeAttr(s.id)}" data-testid="backup-row-${escapeAttr(s.id)}">
                          <td class="col-select">
                            <input
                              type="checkbox"
                              class="tx-select-cb"
                              data-backup-select="${escapeAttr(s.id)}"
                              data-backup-idx="${idx}"
                              data-testid="backup-select-${escapeAttr(s.id)}"
                              aria-label="Select snapshot ${escapeAttr(displayLabel)}"
                              ${isSelected ? 'checked' : ''}
                              ${bulkDeletingBackups ? 'disabled' : ''}
                            />
                          </td>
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
                              >${busyBackupId === s.id ? 'Working…' : 'Restore'}</button>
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
                  : `<tr><td colspan="6" class="table-empty-cell">No snapshots yet.</td></tr>`}
              </tbody>
            </table>
          </div>
        </section>
        `}
      </div>
    `;

    container.scrollTop = prevScrollTop;
    bindEvents(container, ctx, baseCcy, backups);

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

  function bindEvents(container, ctx, currentBaseCcy, backups = []) {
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

    container.querySelector('#settings-open-assets-btn')?.addEventListener('click', () => {
      ctx.onNavigateToAsset?.(null);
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
        showToast(`Base currency updated to ${nextBase}`, 'success');
        await ctx.onFXChanged();
      } catch (err) {
        showToast(err.message || 'Failed to update base currency', 'error');
        btn.disabled = false;
        btn.textContent = 'Update Base';
      }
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

    // Rename Vault File
    const vaultRenameForm = container.querySelector('#vault-rename-form');
    vaultRenameForm?.addEventListener('submit', async (e) => {
      e.preventDefault();
      if (renamingVault) return;
      const inp = container.querySelector('#vault-rename-input');
      const errEl = container.querySelector('#vault-rename-error');
      const nextName = (inp?.value || '').trim();
      if (!nextName) {
        if (errEl) {
          errEl.textContent = 'Vault name is required.';
          errEl.classList.remove('hidden');
        }
        return;
      }
      errEl?.classList.add('hidden');
      renamingVault = true;
      const btn = container.querySelector('#vault-rename-btn');
      if (btn) {
        btn.disabled = true;
        btn.textContent = 'Renaming…';
      }
      try {
        const updated = await api.renameVault(nextName);
        renamingVault = false;
        showToast(`Renamed vault to "${updated?.name || nextName}"`, 'success');
        if (typeof ctx.onVaultRenamed === 'function') {
          ctx.onVaultRenamed(updated);
        } else {
          render(container, { ...ctx, vaultInfo: updated || ctx.vaultInfo });
        }
      } catch (err) {
        renamingVault = false;
        if (btn) {
          btn.disabled = false;
          btn.textContent = 'Rename';
        }
        if (errEl) {
          errEl.textContent = err.message || 'Failed to rename vault';
          errEl.classList.remove('hidden');
        }
      }
    });

    // Rename Active Ledger / Budget
    const ledgerRenameForm = container.querySelector('#ledger-rename-form');
    ledgerRenameForm?.addEventListener('submit', async (e) => {
      e.preventDefault();
      if (renamingLedger || !ctx.budget?.id) return;
      const inp = container.querySelector('#ledger-rename-input');
      const errEl = container.querySelector('#ledger-rename-error');
      const nextName = (inp?.value || '').trim();
      if (!nextName) {
        if (errEl) {
          errEl.textContent = 'Ledger name is required.';
          errEl.classList.remove('hidden');
        }
        return;
      }
      errEl?.classList.add('hidden');
      renamingLedger = true;
      const btn = container.querySelector('#ledger-rename-btn');
      if (btn) {
        btn.disabled = true;
        btn.textContent = 'Saving…';
      }
      try {
        const updated = await api.renameBudget(ctx.budget.id, nextName);
        renamingLedger = false;
        showToast(`Renamed ledger to "${updated?.name || nextName}"`, 'success');
        await ctx.onDataMutated?.();
      } catch (err) {
        renamingLedger = false;
        if (btn) {
          btn.disabled = false;
          btn.textContent = 'Rename';
        }
        if (errEl) {
          errEl.textContent = err.message || 'Failed to rename ledger';
          errEl.classList.remove('hidden');
        }
      }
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

    // Backup Snapshots: Select All, Shift+Click Range Select, Bulk Delete
    const backupSelectAll = container.querySelector('#backup-select-all');
    if (backupSelectAll) {
      backupSelectAll.indeterminate = selectedBackupIds.size > 0 && selectedBackupIds.size < backups.length;
      backupSelectAll.addEventListener('change', () => {
        if (backupSelectAll.checked) {
          backups.forEach((b) => selectedBackupIds.add(b.id));
        } else {
          selectedBackupIds.clear();
        }
        lastBackupAnchorIdx = null;
        render(container, ctx);
      });
    }

    container.querySelectorAll('[data-backup-select]').forEach((cb) => {
      cb.addEventListener('click', (e) => {
        const id = cb.getAttribute('data-backup-select');
        const idx = Number.parseInt(cb.getAttribute('data-backup-idx'), 10);
        if (!id || Number.isNaN(idx)) return;
        const checked = cb.checked;
        if (e.shiftKey && lastBackupAnchorIdx !== null && lastBackupAnchorIdx >= 0 && lastBackupAnchorIdx < backups.length) {
          window.getSelection?.()?.removeAllRanges();
          const [lo, hi] = lastBackupAnchorIdx <= idx ? [lastBackupAnchorIdx, idx] : [idx, lastBackupAnchorIdx];
          for (let i = lo; i <= hi; i += 1) {
            if (checked) selectedBackupIds.add(backups[i].id);
            else selectedBackupIds.delete(backups[i].id);
          }
        } else if (checked) {
          selectedBackupIds.add(id);
        } else {
          selectedBackupIds.delete(id);
        }
        lastBackupAnchorIdx = idx;
        render(container, ctx);
      });
    });

    container.querySelector('#backup-bulk-clear-btn')?.addEventListener('click', () => {
      selectedBackupIds.clear();
      lastBackupAnchorIdx = null;
      render(container, ctx);
    });

    container.querySelector('#backup-bulk-delete-btn')?.addEventListener('click', async () => {
      const ids = backups.map((b) => b.id).filter((id) => selectedBackupIds.has(id));
      if (ids.length === 0 || bulkDeletingBackups) return;
      const ok = await confirmDialog({
        title: `Delete ${ids.length} Backup Snapshot${ids.length === 1 ? '' : 's'}?`,
        message: `Permanently delete ${ids.length} selected backup snapshot${ids.length === 1 ? '' : 's'}?`,
        confirmLabel: `Delete (${ids.length})`,
        danger: true,
      });
      if (!ok) return;
      bulkDeletingBackups = true;
      render(container, ctx);
      let deleted = 0;
      let failed = 0;
      for (const id of ids) {
        try {
          await api.deleteBackupSnapshot(id);
          deleted += 1;
          selectedBackupIds.delete(id);
        } catch {
          failed += 1;
        }
      }
      bulkDeletingBackups = false;
      lastBackupAnchorIdx = null;
      if (failed > 0) {
        showToast(`Deleted ${deleted} snapshot${deleted === 1 ? '' : 's'} (${failed} failed)`, 'info');
      } else {
        showToast(`Deleted ${deleted} snapshot${deleted === 1 ? '' : 's'}`, 'info');
      }
      render(container, ctx);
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
