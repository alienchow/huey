/**
 * Payee Manager Panel (`payees_panel.js`) — mounted inside Settings (`vault_view.js`).
 * Optimized for large vaults (5,000+ payees):
 *   - Immediate loading state on mount
 *   - Precomputed duplicate-name map & O(N) bucketed similarity clustering (once per data load)
 *   - 120ms debounced search input
 *   - Windowed pagination (100 rows per page + Show More / Show All)
 *   - Free-text Merge Target input with custom theme-aware Payee Autocomplete (merge into existing OR new payee)
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr, formatCount } from './format.js';
import { confirmDialog, showToast } from './ui.js';
import { attachPayeeAutocomplete, closeActivePayeeAutocomplete } from './payee_autocomplete.js';

const PAYEE_PAGE_SIZE = 100;

function normalizePayeeCore(name) {
  let s = String(name || '')
    .toLowerCase()
    .replace(/#[a-z0-9-]+/g, ' ')
    .replace(/\*[a-z0-9-]+/g, ' ');
  if (/[a-z]{2,}/.test(s)) {
    s = s.replace(/\b\d{3,}\b/g, ' ');
  }
  return s
    .replace(/[^a-z0-9\s]/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
}

function buildBigrams(s) {
  const counts = new Map();
  let total = 0;
  for (let i = 0; i < s.length - 1; i += 1) {
    const bg = s.slice(i, i + 2);
    counts.set(bg, (counts.get(bg) || 0) + 1);
    total += 1;
  }
  return { counts, total };
}

function diceSimilarity(bgA, bgB) {
  if (bgA.total === 0 || bgB.total === 0) return 0;
  let overlap = 0;
  const [small, large] = bgA.counts.size <= bgB.counts.size ? [bgA.counts, bgB.counts] : [bgB.counts, bgA.counts];
  for (const [k, cA] of small.entries()) {
    const cB = large.get(k);
    if (cB) overlap += Math.min(cA, cB);
  }
  return (2 * overlap) / (bgA.total + bgB.total);
}

/**
 * Fast O(N) bucketed similarity clustering using normalized cores + bigram Dice (>= 0.72).
 * Returns Map<payeeId, clusterSortKey> for all payees belonging to a cluster of size >= 2.
 */
function computeSimilarClusters(payees) {
  const n = payees.length;
  if (n < 2) return new Map();

  const parent = new Int32Array(n);
  for (let i = 0; i < n; i += 1) parent[i] = i;
  const find = (x) => {
    let r = x;
    while (parent[r] !== r) r = parent[r];
    let c = x;
    while (parent[c] !== r) {
      const next = parent[c];
      parent[c] = r;
      c = next;
    }
    return r;
  };
  const union = (a, b) => {
    const ra = find(a);
    const rb = find(b);
    if (ra !== rb) parent[rb] = ra;
  };

  const cores = new Array(n);
  const bigrams = new Array(n);
  const coreBuckets = new Map();
  const prefixBuckets = new Map();

  for (let i = 0; i < n; i += 1) {
    const core = normalizePayeeCore(payees[i].name);
    cores[i] = core;
    if (core.length < 2) continue;

    if (!coreBuckets.has(core)) coreBuckets.set(core, []);
    coreBuckets.get(core).push(i);

    const firstToken = core.split(' ')[0];
    const pKey = firstToken.length >= 3 ? firstToken.slice(0, 4) : core.slice(0, 3);
    if (pKey.length >= 2) {
      if (!prefixBuckets.has(pKey)) prefixBuckets.set(pKey, []);
      prefixBuckets.get(pKey).push(i);
    }
  }

  // Exact normalized-core matches (e.g. "7-11" & "7-11 #0421", "Grab *1234" & "Grab *5678")
  for (const idxs of coreBuckets.values()) {
    if (idxs.length < 2) continue;
    for (let k = 1; k < idxs.length; k += 1) {
      union(idxs[0], idxs[k]);
    }
  }

  // Bigram Dice >= 0.72 within each prefix bucket (capped at 60 items/bucket for strict O(N))
  for (const idxs of prefixBuckets.values()) {
    if (idxs.length < 2) continue;
    const limit = Math.min(idxs.length, 60);
    for (let a = 0; a < limit; a += 1) {
      const ia = idxs[a];
      if (!bigrams[ia]) bigrams[ia] = buildBigrams(cores[ia]);
      for (let b = a + 1; b < limit; b += 1) {
        const ib = idxs[b];
        if (find(ia) === find(ib)) continue;
        if (Math.abs(cores[ia].length - cores[ib].length) > Math.max(4, Math.floor(cores[ia].length * 0.4))) continue;
        if (!bigrams[ib]) bigrams[ib] = buildBigrams(cores[ib]);
        if (diceSimilarity(bigrams[ia], bigrams[ib]) >= 0.72) {
          union(ia, ib);
        }
      }
    }
  }

  const groups = new Map();
  for (let i = 0; i < n; i += 1) {
    if (cores[i].length < 2) continue;
    const r = find(i);
    if (!groups.has(r)) groups.set(r, []);
    groups.get(r).push(i);
  }

  const clusterKeyById = new Map();
  for (const idxs of groups.values()) {
    if (idxs.length < 2) continue;
    // Canonical sort key = shortest normalized core in cluster + root index
    let label = cores[idxs[0]];
    for (const idx of idxs) {
      if (cores[idx].length < label.length || (cores[idx].length === label.length && cores[idx] < label)) {
        label = cores[idx];
      }
    }
    const key = `${label}\u0000${idxs[0]}`;
    for (const idx of idxs) {
      clusterKeyById.set(payees[idx].id, key);
    }
  }
  return clusterKeyById;
}

export function createPayeesPanelController() {
  let editablePayees = [];
  let nameCounts = new Map();
  let duplicateRowCount = 0;
  let similarClusterMap = new Map();
  let similarRowCount = 0;
  let loadedBudgetId = '';

  let searchTerm = '';
  let duplicatesOnly = false;
  let similarOnly = false;
  let visibleLimit = PAYEE_PAGE_SIZE;
  const selectedIds = new Set();
  let lastCheckedPayeeId = null;
  let mergeTargetName = '';
  let renamingId = null;
  let renamingDraft = '';
  let searchDebounce = null;
  let localSeq = 0;

  function recomputeStats(rows) {
    editablePayees = (Array.isArray(rows) ? rows : []).filter((p) => !p.isTransfer);
    nameCounts = new Map();
    for (const p of editablePayees) {
      const key = String(p.name || '').trim().toLowerCase();
      if (!key) continue;
      nameCounts.set(key, (nameCounts.get(key) || 0) + 1);
    }
    duplicateRowCount = 0;
    for (const p of editablePayees) {
      const key = String(p.name || '').trim().toLowerCase();
      if ((nameCounts.get(key) || 0) > 1) duplicateRowCount += 1;
    }
    similarClusterMap = computeSimilarClusters(editablePayees);
    similarRowCount = similarClusterMap.size;
  }

  async function render(container, ctx) {
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());
    clearTimeout(searchDebounce);

    const { budget } = ctx;
    if (!budget) {
      container.innerHTML = `<div class="panel-card"><div class="panel-body"><div class="chart-empty">Initialize a ledger first to manage payees.</div></div></div>`;
      return;
    }

    const budgetChanged = loadedBudgetId !== budget.id;
    if (budgetChanged) {
      loadedBudgetId = budget.id;
      editablePayees = [];
      selectedIds.clear();
      lastCheckedPayeeId = null;
      mergeTargetName = '';
      searchTerm = '';
      duplicatesOnly = false;
      similarOnly = false;
      visibleLimit = PAYEE_PAGE_SIZE;
      renamingId = null;
      renamingDraft = '';
    }

    // Render immediate lightweight loading state on cold mount so tab switch never stalls
    if (editablePayees.length === 0) {
      container.innerHTML = `
        <section class="panel-card" data-testid="payees-manager">
          <div class="panel-header">
            <div>
              <h2 class="panel-title">Manage Payees</h2>
            </div>
            <span class="mono-meta">LOADING…</span>
          </div>
          <div class="panel-body">
            <div class="view-loading">Loading payees…</div>
          </div>
        </section>
      `;
    }

    try {
      const rows = await api.listPayeesWithStats(budget.id);
      if (stale()) return;
      recomputeStats(rows);
      const validIds = new Set(editablePayees.map((p) => p.id));
      for (const id of [...selectedIds]) {
        if (!validIds.has(id)) selectedIds.delete(id);
      }
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load payees')}</div>`;
      return;
    }

    draw(container, ctx);
  }

  function draw(container, ctx) {
    closeActivePayeeAutocomplete();
    const { budget, onDataMutated } = ctx;
    const q = searchTerm.trim().toLowerCase();

    let filtered = editablePayees.filter((p) => {
      const key = String(p.name || '').trim().toLowerCase();
      const isDup = (nameCounts.get(key) || 0) > 1;
      const isSim = similarClusterMap.has(p.id);
      if (duplicatesOnly && !isDup) return false;
      if (similarOnly && !isSim) return false;
      if (q && !key.includes(q)) return false;
      return true;
    });

    // When Similar filter is active, sort grouped by similarity cluster so related payees appear side by side
    if (similarOnly) {
      filtered = [...filtered].sort((a, b) => {
        const ka = similarClusterMap.get(a.id) || '';
        const kb = similarClusterMap.get(b.id) || '';
        if (ka !== kb) return ka.localeCompare(kb);
        return String(a.name || '').localeCompare(String(b.name || ''), undefined, { sensitivity: 'base' });
      });
    }

    const visibleRows = filtered.slice(0, visibleLimit);
    const remainingCount = Math.max(0, filtered.length - visibleRows.length);

    const rowsHtml = visibleRows.length > 0
      ? visibleRows.map((p) => {
          const key = String(p.name || '').trim().toLowerCase();
          const isDup = (nameCounts.get(key) || 0) > 1;
          const isSim = !isDup && similarClusterMap.has(p.id);
          const isSel = selectedIds.has(p.id);
          const isRenaming = renamingId === p.id;
          return `
            <tr class="payee-mgr-row ${isSel ? 'tx-row-selected' : ''}" data-payee-id="${escapeAttr(p.id)}" data-testid="payee-row-${escapeAttr(p.id)}">
              <td class="col-select">
                <input
                  type="checkbox"
                  class="tx-select-cb"
                  data-select-payee="${escapeAttr(p.id)}"
                  data-testid="payee-select-${escapeAttr(p.id)}"
                  aria-label="Select payee ${escapeAttr(p.name)}"
                  ${isSel ? 'checked' : ''}
                />
              </td>
              <td class="payee-col-name">
                ${isRenaming ? `
                  <div class="payee-rename-inline">
                    <input
                      type="text"
                      class="input input-sm"
                      id="payee-rename-input"
                      value="${escapeAttr(renamingDraft)}"
                      data-testid="payee-rename-input-${escapeAttr(p.id)}"
                      aria-label="New payee name"
                    />
                    <button type="button" class="btn btn-primary btn-xs" data-save-rename="${escapeAttr(p.id)}" data-testid="payee-rename-save-${escapeAttr(p.id)}">Save</button>
                    <button type="button" class="btn btn-ghost btn-xs" data-cancel-rename>Cancel</button>
                  </div>
                ` : `
                  <div class="payee-name-cell">
                    <span class="payee-name-text">${escapeHtml(p.name)}</span>
                    ${isDup ? '<span class="swiss-pill swiss-pill-red" data-testid="payee-dup-badge">DUPLICATE</span>' : ''}
                    ${isSim ? '<span class="swiss-tag" data-testid="payee-similar-badge">SIMILAR</span>' : ''}
                  </div>
                `}
              </td>
              <td class="col-num tabular-num payee-col-count">${formatCount(p.txCount)}</td>
              <td class="mono-text tabular-num text-muted">${escapeHtml(p.lastDate || '—')}</td>
              <td class="payee-col-actions">
                <div class="tx-row-actions">
                  ${!isRenaming ? `<button type="button" class="micro-icon-btn" data-rename-payee="${escapeAttr(p.id)}" data-testid="payee-rename-${escapeAttr(p.id)}">Rename</button>` : ''}
                  ${p.txCount === 0 ? `<button type="button" class="micro-icon-btn micro-icon-danger" data-delete-payee="${escapeAttr(p.id)}" data-payee-name="${escapeAttr(p.name)}" data-testid="payee-delete-${escapeAttr(p.id)}">Delete</button>` : ''}
                </div>
              </td>
            </tr>
          `;
        }).join('')
      : `<tr><td colspan="5" class="table-empty-cell">${q || duplicatesOnly || similarOnly ? 'No payees match the current filter.' : 'No payees recorded yet.'}</td></tr>`;

    container.innerHTML = `
      <section class="panel-card" data-testid="payees-manager">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">Manage Payees</h2>
          </div>
          <span class="mono-meta" data-testid="payees-stats-meta">
            ${formatCount(editablePayees.length)} PAYEE${editablePayees.length === 1 ? '' : 'S'}${duplicateRowCount > 0 ? ` · ${duplicateRowCount} DUPLICATE${duplicateRowCount === 1 ? '' : 'S'}` : ''}${similarRowCount > 0 ? ` · ${similarRowCount} SIMILAR` : ''}
          </span>
        </div>
        <div class="panel-body payees-panel-body">
          <div class="payees-toolbar">
            <input
              type="search"
              id="payees-search-input"
              class="input input-sm payees-search-input"
              placeholder="Search payees…"
              value="${escapeAttr(searchTerm)}"
              data-testid="payees-search-input"
            />
            <label class="checkbox-label">
              <input type="checkbox" id="payees-dup-only" ${duplicatesOnly ? 'checked' : ''} data-testid="payees-dup-only" />
              <span>Duplicates Only${duplicateRowCount > 0 ? ` (${duplicateRowCount})` : ''}</span>
            </label>
            <label class="checkbox-label">
              <input type="checkbox" id="payees-similar-only" ${similarOnly ? 'checked' : ''} data-testid="payees-similar-only" />
              <span>Similar${similarRowCount > 0 ? ` (${similarRowCount})` : ''}</span>
            </label>
          </div>

          ${selectedIds.size > 0 ? `
            <div class="tx-bulk-bar" data-testid="payee-merge-bar">
              <div class="tx-bulk-left">
                <strong class="tabular-num">${selectedIds.size} selected</strong>
                <input
                  type="text"
                  id="payee-merge-target-input"
                  class="input input-sm payee-merge-target-input"
                  placeholder="Merge into existing or new payee…"
                  value="${escapeAttr(mergeTargetName)}"
                  data-testid="payee-merge-target-input"
                  aria-label="Merge selected payees into"
                />
                <button type="button" class="btn btn-primary btn-sm" id="payee-merge-submit" data-testid="payee-merge-submit-btn">Merge Selected</button>
              </div>
              <div class="tx-bulk-right">
                <button type="button" class="btn btn-ghost btn-sm" id="payee-merge-clear">Clear</button>
              </div>
            </div>
          ` : ''}

          <div class="payees-table-wrap">
            <table class="swiss-table payees-table" data-testid="payees-table">
              <thead>
                <tr>
                  <th class="col-select">
                    <input
                      type="checkbox"
                      class="tx-select-cb"
                      id="payees-select-all"
                      data-testid="payees-select-all"
                      aria-label="Select all visible payees"
                      ${visibleRows.length > 0 && visibleRows.every((p) => selectedIds.has(p.id)) ? 'checked' : ''}
                    />
                  </th>
                  <th>PAYEE NAME</th>
                  <th class="col-num payee-col-count">TRANSACTIONS</th>
                  <th>LAST USED</th>
                  <th class="payee-col-actions">ACTIONS</th>
                </tr>
              </thead>
              <tbody>${rowsHtml}</tbody>
            </table>

            <div class="table-footer-bar" data-testid="payees-pagination-bar">
              <span class="micro-hint tabular-num">
                Showing ${formatCount(visibleRows.length)} of ${formatCount(filtered.length)} payee${filtered.length === 1 ? '' : 's'}
              </span>
              ${remainingCount > 0 ? `
                <div class="payees-page-actions">
                  <button type="button" class="btn btn-secondary btn-sm" id="payees-show-more-btn" data-testid="payees-show-more-btn">
                    Show more (remaining ${formatCount(remainingCount)})
                  </button>
                  <button type="button" class="btn btn-ghost btn-sm" id="payees-show-all-btn" data-testid="payees-show-all-btn">
                    Show all
                  </button>
                </div>
              ` : ''}
            </div>
          </div>
        </div>
      </section>
    `;

    // Debounced search (120ms) — resets visibleLimit to PAYEE_PAGE_SIZE
    const searchInp = container.querySelector('#payees-search-input');
    searchInp?.addEventListener('input', (e) => {
      searchTerm = e.target.value;
      visibleLimit = PAYEE_PAGE_SIZE;
      clearTimeout(searchDebounce);
      searchDebounce = setTimeout(() => {
        if (ctx.isStale?.()) return;
        const wasFocused = document.activeElement?.id === 'payees-search-input';
        draw(container, ctx);
        if (wasFocused) {
          const nextInp = container.querySelector('#payees-search-input');
          if (nextInp) {
            nextInp.focus();
            nextInp.setSelectionRange(nextInp.value.length, nextInp.value.length);
          }
        }
      }, 120);
    });

    container.querySelector('#payees-dup-only')?.addEventListener('change', (e) => {
      duplicatesOnly = Boolean(e.target.checked);
      visibleLimit = PAYEE_PAGE_SIZE;
      draw(container, ctx);
    });

    container.querySelector('#payees-similar-only')?.addEventListener('change', (e) => {
      similarOnly = Boolean(e.target.checked);
      visibleLimit = PAYEE_PAGE_SIZE;
      draw(container, ctx);
    });

    container.querySelector('#payees-show-more-btn')?.addEventListener('click', () => {
      visibleLimit += PAYEE_PAGE_SIZE;
      draw(container, ctx);
    });

    container.querySelector('#payees-show-all-btn')?.addEventListener('click', () => {
      visibleLimit = filtered.length;
      draw(container, ctx);
    });

    const getVisiblePayeeOrderIds = () =>
      Array.from(container.querySelectorAll('tr.payee-mgr-row[data-payee-id]'))
        .map((r) => r.getAttribute('data-payee-id'))
        .filter(Boolean);

    const selectAllCb = container.querySelector('#payees-select-all');
    if (selectAllCb) {
      const visIds = getVisiblePayeeOrderIds();
      const visSelCount = visIds.filter((id) => selectedIds.has(id)).length;
      selectAllCb.indeterminate = visSelCount > 0 && visSelCount < visIds.length;
      selectAllCb.addEventListener('change', () => {
        if (selectAllCb.checked) {
          for (const id of visIds) selectedIds.add(id);
        } else {
          for (const id of visIds) selectedIds.delete(id);
        }
        lastCheckedPayeeId = null;
        draw(container, ctx);
      });
    }

    container.querySelectorAll('[data-select-payee]').forEach((cb) => {
      cb.addEventListener('mousedown', (e) => {
        if (e.shiftKey) e.preventDefault();
      });
      cb.addEventListener('click', (e) => {
        e.stopPropagation();
        const id = cb.getAttribute('data-select-payee');
        if (!id) return;
        const checked = Boolean(cb.checked);
        if (e.shiftKey && lastCheckedPayeeId) {
          window.getSelection?.()?.removeAllRanges();
          const ids = getVisiblePayeeOrderIds();
          const a = ids.indexOf(lastCheckedPayeeId);
          const b = ids.indexOf(id);
          if (a >= 0 && b >= 0) {
            const [lo, hi] = a < b ? [a, b] : [b, a];
            for (let i = lo; i <= hi; i += 1) {
              if (checked) selectedIds.add(ids[i]);
              else selectedIds.delete(ids[i]);
            }
          } else if (checked) {
            selectedIds.add(id);
          } else {
            selectedIds.delete(id);
          }
        } else if (checked) {
          selectedIds.add(id);
        } else {
          selectedIds.delete(id);
        }
        lastCheckedPayeeId = id;
        draw(container, ctx);
      });
    });

    container.querySelectorAll('tr.payee-mgr-row[data-payee-id]').forEach((row) => {
      row.addEventListener('mousedown', (e) => {
        if (e.shiftKey) e.preventDefault();
      });
      row.addEventListener('click', (e) => {
        if (e.target.closest('button, a, input, select, label, .col-select')) return;
        const id = row.getAttribute('data-payee-id');
        if (!id) return;
        if (e.shiftKey) {
          e.preventDefault();
          window.getSelection?.()?.removeAllRanges();
          const ids = getVisiblePayeeOrderIds();
          if (lastCheckedPayeeId) {
            const a = ids.indexOf(lastCheckedPayeeId);
            const b = ids.indexOf(id);
            if (a >= 0 && b >= 0) {
              const [lo, hi] = a < b ? [a, b] : [b, a];
              for (let i = lo; i <= hi; i += 1) selectedIds.add(ids[i]);
            } else {
              selectedIds.add(id);
            }
          } else {
            selectedIds.add(id);
          }
          lastCheckedPayeeId = id;
          draw(container, ctx);
          return;
        }
        if (e.metaKey || e.ctrlKey) {
          e.preventDefault();
          if (selectedIds.has(id)) selectedIds.delete(id);
          else selectedIds.add(id);
          lastCheckedPayeeId = id;
          draw(container, ctx);
        }
      });
    });

    const mergeInp = container.querySelector('#payee-merge-target-input');
    if (mergeInp) {
      attachPayeeAutocomplete(mergeInp, editablePayees, {
        onSelect: (val) => { mergeTargetName = val; },
      });
      mergeInp.addEventListener('input', (e) => {
        mergeTargetName = e.target.value;
      });
      mergeInp.addEventListener('keydown', (e) => {
        if (e.key === 'Enter' && !e.defaultPrevented) {
          e.preventDefault();
          container.querySelector('#payee-merge-submit')?.click();
        }
      });
    }

    container.querySelector('#payee-merge-clear')?.addEventListener('click', () => {
      selectedIds.clear();
      lastCheckedPayeeId = null;
      mergeTargetName = '';
      draw(container, ctx);
    });

    container.querySelector('#payee-merge-submit')?.addEventListener('click', async () => {
      const targetName = (container.querySelector('#payee-merge-target-input')?.value || mergeTargetName || '').trim();
      if (!targetName) {
        showToast('Enter or pick a target payee name to merge into', 'error');
        return;
      }
      const existing = editablePayees.find((p) => String(p.name || '').trim().toLowerCase() === targetName.toLowerCase());
      const sources = [...selectedIds];
      const ok = await confirmDialog({
        title: 'Merge Payees',
        message: existing
          ? `Reassign all transactions from ${sources.length} selected payee${sources.length === 1 ? '' : 's'} into "${existing.name}" and delete the merged payees?`
          : `Create new payee "${targetName}", reassign all transactions from ${sources.length} selected payee${sources.length === 1 ? '' : 's'} into it, and delete the merged payees?`,
        confirmLabel: 'Merge Payees',
      });
      if (!ok) return;
      try {
        const moved = await api.mergePayeesIntoName(budget.id, sources, targetName);
        selectedIds.clear();
        lastCheckedPayeeId = null;
        mergeTargetName = '';
        showToast(`Merged ${sources.length} payee${sources.length === 1 ? '' : 's'} into "${targetName}" (${moved} tx${moved === 1 ? '' : 's'} reassigned)`, 'success');
        if (typeof onDataMutated === 'function') await onDataMutated();
        await render(container, ctx);
      } catch (err) {
        showToast(err.message || 'Failed to merge payees', 'error');
      }
    });

    container.querySelectorAll('[data-rename-payee]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.getAttribute('data-rename-payee');
        const p = editablePayees.find((x) => x.id === id);
        if (!p) return;
        renamingId = id;
        renamingDraft = p.name;
        draw(container, ctx);
        const inp = container.querySelector('#payee-rename-input');
        inp?.focus();
        inp?.select();
      });
    });

    const commitRename = async (id) => {
      const inp = container.querySelector('#payee-rename-input');
      const nextName = (inp?.value || '').trim();
      if (!nextName) {
        showToast('Payee name cannot be empty', 'error');
        return;
      }
      try {
        await api.renamePayee(budget.id, id, nextName);
        renamingId = null;
        renamingDraft = '';
        showToast(`Renamed payee to "${nextName}"`, 'success');
        if (typeof onDataMutated === 'function') await onDataMutated();
        await render(container, ctx);
      } catch (err) {
        showToast(err.message || 'Failed to rename payee', 'error');
      }
    };

    container.querySelector('[data-save-rename]')?.addEventListener('click', (e) => {
      commitRename(e.currentTarget.getAttribute('data-save-rename'));
    });

    container.querySelector('#payee-rename-input')?.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        if (renamingId) commitRename(renamingId);
      } else if (e.key === 'Escape') {
        e.preventDefault();
        renamingId = null;
        renamingDraft = '';
        draw(container, ctx);
      }
    });

    container.querySelector('[data-cancel-rename]')?.addEventListener('click', () => {
      renamingId = null;
      renamingDraft = '';
      draw(container, ctx);
    });

    container.querySelectorAll('[data-delete-payee]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const id = btn.getAttribute('data-delete-payee');
        const name = btn.getAttribute('data-payee-name') || 'this payee';
        const ok = await confirmDialog({
          title: 'Delete Unused Payee',
          message: `Delete unused payee "${name}"?`,
          confirmLabel: 'Delete',
          danger: true,
        });
        if (!ok) return;
        try {
          await api.deleteUnusedPayee(budget.id, id);
          selectedIds.delete(id);
          showToast(`Deleted payee "${name}"`, 'info');
          if (typeof onDataMutated === 'function') await onDataMutated();
          await render(container, ctx);
        } catch (err) {
          showToast(err.message || 'Failed to delete payee', 'error');
        }
      });
    });
  }

  return { render };
}
