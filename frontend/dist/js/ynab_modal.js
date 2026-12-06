/**
 * Legacy Budget Detection Notification Banner & Guided Import Modal (`ynab_modal.js`).
 */

import { api, isWailsRuntime } from './api.js';
import { escapeHtml, escapeAttr, formatCount } from './format.js';
import { openModal, closeModal, showToast, openPromptModal } from './ui.js';
import { getMascotSrc } from './theme.js';

/**
 * Renders the top Swiss notification banner when un-imported legacy budgets are detected.
 */
export function renderYNABBanner(slot, { detectedYNAB, dismissed, onOpenModal, onDismiss }) {
  const list = Array.isArray(detectedYNAB) ? detectedYNAB : [];
  const pending = list.filter((y) => !y.alreadyImported);

  if (dismissed || pending.length === 0) {
    slot.innerHTML = '';
    slot.classList.add('empty');
    return;
  }

  slot.classList.remove('empty');
  const currencies = [...new Set(pending.map((y) => y.currencyCode || 'USD'))].join(' · ');

  slot.innerHTML = `
    <div class="ynab-banner" data-testid="ynab-detection-banner">
      <div class="ynab-banner-left">
        <span class="swiss-pill swiss-pill-red">LEGACY BUDGET DETECTED</span>
        <span class="ynab-banner-text">
          Found <strong>${pending.length}</strong> legacy budget${pending.length > 1 ? "s" : ""} (${escapeHtml(currencies)}) ready for encrypted import.
        </span>
      </div>
      <div class="ynab-banner-actions">
        <button type="button" class="btn btn-primary btn-sm" data-open-ynab-modal data-testid="ynab-banner-import-btn">
          Review &amp; Import
        </button>
        <button type="button" class="icon-btn btn-sm" data-dismiss-ynab-banner aria-label="Dismiss banner" data-testid="ynab-banner-dismiss-btn">×</button>
      </div>
    </div>
  `;

  slot.querySelector('[data-open-ynab-modal]')?.addEventListener('click', onOpenModal);
  slot.querySelector('[data-dismiss-ynab-banner]')?.addEventListener('click', onDismiss);
}

/**
 * Opens the guided Legacy budget Import Modal.
 */
export function openYNABImportModal({
  detectedYNAB = [],
  onImported,
  onStartBlank,
  onRefreshDetected,
  onMergeDetected,
}) {
  let items = Array.isArray(detectedYNAB) ? [...detectedYNAB] : [];
  let importingPath = null;

  function buildBodyHtml() {
    const cardsHtml = items.length > 0
      ? items.map((item, idx) => {
          const isImporting = importingPath === item.path;
          const dateRange = item.earliestDate && item.latestDate
            ? `${item.earliestDate} → ${item.latestDate}`
            : 'No dated transactions';
          return `
            <div class="ynab-item-card" data-testid="ynab-detected-item-${idx}" data-ynab-currency="${escapeAttr(item.currencyCode || '')}">
              <div class="ynab-item-main">
                <div class="ynab-item-title-row">
                  <span class="currency-badge">${escapeHtml(item.currencyCode || 'USD')}</span>
                  <span class="ynab-item-name">${escapeHtml(item.name || 'Legacy Budget')}</span>
                  ${item.alreadyImported ? '<span class="swiss-pill swiss-pill-emerald">IMPORTED</span>' : ''}
                </div>
                <div class="ynab-item-path mono-text" title="${escapeAttr(item.path)}">${escapeHtml(item.path)}</div>
                <div class="ynab-item-stats">
                  <span class="tabular-num"><strong>${formatCount(item.accountCount)}</strong> Accounts</span>
                  <span class="meta-sep">·</span>
                  <span class="tabular-num"><strong>${formatCount(item.categoryCount)}</strong> Categories</span>
                  <span class="meta-sep">·</span>
                  <span class="tabular-num"><strong>${formatCount(item.transactionCount)}</strong> Transactions</span>
                  <span class="meta-sep">·</span>
                  <span class="mono-text">${escapeHtml(dateRange)}</span>
                </div>
              </div>
              <div class="ynab-item-action">
                <button
                  type="button"
                  class="btn ${item.alreadyImported ? 'btn-secondary' : 'btn-primary'} btn-sm"
                  data-import-path="${escapeAttr(item.path)}"
                  data-testid="ynab-import-btn-${idx}"
                  ${isImporting || importingPath !== null ? 'disabled' : ''}
                >
                  ${isImporting ? 'Importing…' : (item.alreadyImported ? 'Re-Import' : 'Import Budget')}
                </button>
              </div>
            </div>
          `;
        }).join('')
      : `
        <div class="empty-inline-box">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
          <div>
            <div class="empty-inline-title">No legacy budgets detected</div>
            <div class="empty-inline-desc">Browse to any folder containing a legacy budget, or start a fresh native budget.</div>
          </div>
        </div>
      `;

    return `
      <div class="ynab-items-list" data-testid="ynab-modal-list">
        ${cardsHtml}
      </div>
      <div class="inline-error hidden" id="ynab-modal-error" data-testid="ynab-modal-error"></div>
    `;
  }

  function mountModal() {
    openModal({
      title: 'Import Legacy Budgets',
      kicker: '',
      width: 'lg',
      testId: 'ynab-import-modal',
      bodyHtml: buildBodyHtml(),
      footerHtml: `
        <button type="button" class="btn btn-secondary" data-ynab-browse data-testid="ynab-browse-btn">Browse Folder…</button>
        <div class="footer-spacer"></div>
        <button type="button" class="btn btn-secondary" data-ynab-blank data-testid="ynab-start-blank-btn">Start Blank Budget</button>
        <button type="button" class="btn btn-ghost" data-ynab-close data-testid="ynab-modal-close-btn">Close</button>
      `,
      onMount: (card, close) => {
        card.querySelector('[data-ynab-close]')?.addEventListener('click', close);

        card.querySelector('[data-ynab-blank]')?.addEventListener('click', () => {
          close();
          if (typeof onStartBlank === 'function') onStartBlank();
        });

        card.querySelector('[data-ynab-browse]')?.addEventListener('click', async () => {
          const errEl = card.querySelector('#ynab-modal-error');
          const inspectFolder = async (folder) => {
            if (!folder) return;
            const found = await api.scanYNAB4Folder(folder);
            const list = Array.isArray(found) ? found : [];
            if (list.length === 0) {
              throw new Error('No legacy budgets found in the selected folder.');
            }
            for (const preview of list) {
              if (!preview?.path) continue;
              const existingIdx = items.findIndex((x) => x.path === preview.path);
              if (existingIdx >= 0) items[existingIdx] = preview;
              else items.unshift(preview);
            }
            if (typeof onMergeDetected === 'function') {
              onMergeDetected(list);
            }
            showToast(`Found ${list.length} legacy budget${list.length > 1 ? "s" : ""}`, 'success');
            mountModal();
          };

          try {
            const folder = await api.browseYNABFolder();
            if (folder) {
              await inspectFolder(folder);
              return;
            }
            if (!isWailsRuntime()) {
              openPromptModal({
                title: 'Scan Legacy Budget Folder',
                kicker: 'LEGACY BUDGET PATH',
                label: 'FOLDER PATH',
                placeholder: '/path/to/legacy-budget-folder',
                submitLabel: 'Scan Folder',
                testId: 'manual-ynab-path-modal',
                onSubmit: async (manualFolder) => {
                  await inspectFolder(manualFolder);
                },
              });
            }
          } catch (err) {
            if (errEl) {
              errEl.textContent = err.message || 'Could not scan selected folder for legacy budgets';
              errEl.classList.remove('hidden');
            }
          }
        });

        card.querySelectorAll('[data-import-path]').forEach((btn) => {
          btn.addEventListener('click', async () => {
            const path = btn.getAttribute('data-import-path');
            const errEl = card.querySelector('#ynab-modal-error');
            if (!path || importingPath) return;

            importingPath = path;
            if (errEl) errEl.classList.add('hidden');
            mountModal();

            try {
              const importedBudget = await api.importYNAB4(path, '');
              importingPath = null;
              showToast(`Imported "${importedBudget.name}" (${importedBudget.currencyCode}) into encrypted vault`, 'success');
              if (typeof onRefreshDetected === 'function') {
                await onRefreshDetected();
              }
              closeModal();
              if (typeof onImported === 'function') {
                await onImported(importedBudget);
              }
            } catch (err) {
              importingPath = null;
              mountModal();
              const refreshedErr = document.querySelector('#ynab-modal-error');
              if (refreshedErr) {
                refreshedErr.textContent = err.message || 'Failed to import legacy budget';
                refreshedErr.classList.remove('hidden');
              }
              showToast(err.message || 'Legacy budget import failed', 'error');
            }
          });
        });
      },
    });
  }

  mountModal();
}
