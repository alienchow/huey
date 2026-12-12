/**
 * Event-Driven Starlark Automation Hooks Panel (`automations_panel.js`).
 * Mounted inside the Plugins view (`parsers_view.js`) under the "Event Automations" tab.
 * Features:
 *   - Hook list with enable/disable toggle, trigger event badge, and priority
 *   - Built-in starter templates: Regex Payee Cleanup, Auto-Categorize & Memo by Amount
 *   - Sandboxed Starlark editor + live "Test Rule" runner with Before -> After mutation preview
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr, todayISO, parseMoneyToMilliunits, formatMoney } from './format.js';
import { confirmDialog, showToast, downloadStarlarkScript, bindPluginListOrderControls } from './ui.js';
import { getMascotSrc } from './theme.js';
import { mountStarlarkEditor } from './starlark_editor.js';

const HOOK_TEMPLATES = {
  payeeCleanup: {
    name: 'Regex Payee Cleanup',
    eventType: 'on_transaction_added',
    priority: 10,
    script: `# Normalize messy terminal payee variants using RE2 regex
def handle(tx):
    if re_match(r"(?i)^coffee\\s+shop\\b", tx["payee"]):
        return {"payee": "Coffee Shop"}
    return None
`,
    sample: {
      payee: 'COFFEE SHOP #0421',
      account: 'Checking',
      category: '',
      amount: '-5.50',
      memo: 'Morning coffee',
    },
  },
  autoCategorize: {
    name: 'Auto-Categorize',
    eventType: 'on_transaction_added',
    priority: 20,
    script: `# Auto-categorize uncategorized grocery transactions
def handle(tx):
    if re_search(r"(?i)grocery\\s+mart", tx["payee"]) and not tx["category"]:
        return {"category": "Groceries", "memo": tx["memo"] or "Auto-categorized"}
    return None
`,
    sample: {
      payee: 'GROCERY MART DOWNTOWN',
      account: 'Checking',
      category: '',
      amount: '-48.90',
      memo: '',
    },
  },
  memoByAmount: {
    name: 'Memo by Amount',
    eventType: 'on_transaction_added',
    priority: 30,
    script: `# Flag large outflows (>= 500.00) with a review note in memo
def handle(tx):
    if tx["amount"] <= -500000 and not tx["memo"]:
        return {"memo": "Large expense — review"}
    return None
`,
    sample: {
      payee: 'ELECTRONICS STORE',
      account: 'Checking',
      category: '',
      amount: '-650.00',
      memo: '',
    },
  },
};

const EVENT_LABELS = {
  on_transaction_added: 'Transaction Added',
  on_transaction_updated: 'Transaction Updated',
  on_transaction_imported: 'Transaction Imported',
};

export function createAutomationsPanelController() {
  let hooks = [];
  let selectedHookId = '';
  let sortDir = 'asc';
  let lastBudgetId = '';
  let draft = {
    name: HOOK_TEMPLATES.payeeCleanup.name,
    eventType: 'on_transaction_added',
    priority: 10,
    enabled: true,
    script: HOOK_TEMPLATES.payeeCleanup.script,
  };
  let sample = { ...HOOK_TEMPLATES.payeeCleanup.sample };
  let testResult = null;
  let testError = '';
  let localSeq = 0;
  let codeEditor = null;

  function destroyCodeEditor() {
    if (codeEditor) {
      codeEditor.destroy();
      codeEditor = null;
    }
  }

  function loadDraftFromSelection() {
    const hit = hooks.find((h) => h.id === selectedHookId);
    if (hit) {
      draft = {
        name: hit.name || '',
        eventType: hit.eventType || 'on_transaction_added',
        priority: Number.isFinite(hit.priority) ? hit.priority : 100,
        enabled: hit.enabled !== false,
        script: hit.script || '',
      };
    } else {
      draft = {
        name: '',
        eventType: 'on_transaction_added',
        priority: 100,
        enabled: true,
        script: HOOK_TEMPLATES.payeeCleanup.script,
      };
    }
  }

  async function render(container, ctx, { keepSelection = true } = {}) {
    localSeq += 1;
    const mySeq = localSeq;
    const stale = () => mySeq !== localSeq || Boolean(ctx.isStale?.());

    const { budget } = ctx;
    if (!budget) return;

    if (lastBudgetId !== budget.id) {
      lastBudgetId = budget.id;
      selectedHookId = '';
      testResult = null;
      testError = '';
    }

    try {
      const list = await api.listAutomationHooks(budget.id);
      if (stale()) return;
      hooks = Array.isArray(list) ? list : [];
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load automation hooks')}</div>`;
      return;
    }

    if (keepSelection && selectedHookId && !hooks.some((h) => h.id === selectedHookId)) {
      selectedHookId = hooks[0]?.id || '';
    }
    if (keepSelection && !selectedHookId && hooks.length > 0 && !draft.name) {
      selectedHookId = hooks[0].id;
    }
    if (selectedHookId) {
      loadDraftFromSelection();
    }

    draw(container, ctx);
  }

  function draw(container, ctx) {
    destroyCodeEditor();
    const scrollRoot = container.closest('.view-root');
    const prevScrollTop = scrollRoot?.scrollTop || 0;
    const { budget } = ctx;
    const baseCcy = (budget?.currencyCode || 'USD').toUpperCase();

    const listHtml = hooks.length > 0
      ? hooks.map((h) => {
          const isActive = h.id === selectedHookId;
          const evShort = h.eventType === 'on_transaction_updated'
            ? 'UPDATED'
            : (h.eventType === 'on_transaction_imported' ? 'IMPORTED' : 'ADDED');
          return `
            <div class="hook-list-row ${isActive ? 'active' : ''}" data-hook-select="${escapeAttr(h.id)}" data-testid="hook-list-item-${escapeAttr(h.id)}">
              <div class="hook-list-main">
                <div class="hook-list-top">
                  <span class="hook-list-name"><span class="plugin-drag-grip" aria-hidden="true">⋮⋮</span>${escapeHtml(h.name)}</span>
                  <span class="swiss-tag">${evShort}</span>
                </div>
                <div class="hook-list-meta mono-meta">Priority ${Number(h.priority || 100)} · ${h.enabled ? 'Enabled' : 'Paused'}</div>
              </div>
              <label class="hook-toggle-wrap" title="${h.enabled ? 'Disable hook' : 'Enable hook'}">
                <input
                  type="checkbox"
                  class="hook-toggle-cb"
                  data-hook-toggle="${escapeAttr(h.id)}"
                  data-testid="hook-toggle-${escapeAttr(h.id)}"
                  ${h.enabled ? 'checked' : ''}
                  aria-label="Enable ${escapeAttr(h.name)}"
                />
              </label>
            </div>
          `;
        }).join('')
      : `
        <div class="parser-list-empty" data-testid="hooks-list-empty">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
          <div class="parser-empty-title">No automation hooks yet</div>
          <div class="parser-empty-desc">Pick a starter template on the right or write a Starlark <code>handle(tx)</code> script.</div>
        </div>
      `;

    let testPreviewHtml = '';
    if (testError) {
      testPreviewHtml = `<div class="inline-error" data-testid="hook-test-error">${escapeHtml(testError)}</div>`;
    } else if (testResult) {
      if (testResult.error) {
        testPreviewHtml = `<div class="inline-error" data-testid="hook-test-error">${escapeHtml(testResult.error)}</div>`;
      } else if (!testResult.matched) {
        testPreviewHtml = `<div class="hook-test-nomatch" data-testid="hook-test-result">No match — hook returned <code>None</code> (transaction unchanged).</div>`;
      } else {
        const changedKeys = Object.keys(testResult.changes || {});
        const diffRows = changedKeys.map((k) => {
          const beforeVal = testResult.before?.[k] ?? '—';
          const afterVal = testResult.after?.[k] ?? testResult.changes?.[k] ?? '—';
          return `
            <div class="hook-diff-row">
              <span class="micro-label">${escapeHtml(k.toUpperCase())}</span>
              <span class="hook-diff-before">${escapeHtml(String(beforeVal || '(empty)'))}</span>
              <span class="hook-diff-arrow">→</span>
              <strong class="hook-diff-after">${escapeHtml(String(afterVal || '(empty)'))}</strong>
            </div>
          `;
        }).join('');
        testPreviewHtml = `
          <div class="hook-test-matched" data-testid="hook-test-result">
            <div class="hook-test-matched-head">
              <span class="swiss-pill swiss-pill-emerald">MATCHED</span>
              <span class="micro-hint">${changedKeys.length} field${changedKeys.length === 1 ? '' : 's'} updated${testResult.resolvedCategoryName ? ` · Resolved category: ${escapeHtml(testResult.resolvedCategoryName)}` : ''}</span>
            </div>
            <div class="hook-diff-list">${diffRows}</div>
          </div>
        `;
      }
    }

    container.innerHTML = `
      <div class="parsers-layout" data-testid="automations-view">
        <!-- Left Rail: Saved Hooks + Starlark Reference -->
        <aside class="parsers-sidebar">
          <section class="panel-card" data-testid="hooks-list-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Automations (${hooks.length})</h2>
              </div>
              <div class="plugin-list-header-actions">
                <button
                  type="button"
                  class="btn btn-ghost btn-xs"
                  id="hook-sort-btn"
                  data-testid="hook-sort-btn"
                  title="Sort automations alphabetically (A–Z / Z–A)"
                  ${hooks.length < 2 ? 'disabled' : ''}
                >${sortDir === 'asc' ? 'A–Z' : 'Z–A'}</button>
                <button type="button" class="btn btn-primary btn-xs" id="hook-new-btn" data-testid="hook-new-btn">+ New</button>
              </div>
            </div>
            <div class="parsers-list-body">
              ${listHtml}
            </div>
          </section>

          <section class="panel-card parser-ref-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Hook Reference</h2>
              </div>
            </div>
            <div class="panel-body hook-ref-body">
              <p class="micro-hint">Define <code>def handle(tx):</code> and return <code>None</code> or a dict of fields to update: <code>{"payee", "category", "memo", "cleared"}</code>.</p>
              <p class="micro-hint"><strong>tx fields:</strong> <code>id</code>, <code>date</code>, <code>payee</code>, <code>account</code>, <code>category</code>, <code>memo</code>, <code>amount</code>, <code>cleared</code>, <code>is_transfer</code></p>
              <p class="micro-hint"><strong>Regex builtins:</strong> <code>re_match(pat, s)</code>, <code>re_search(pat, s)</code>, <code>re_sub(pat, repl, s)</code>, <code>re_findall(pat, s)</code></p>
              <p class="micro-hint">Loop-safe: hook mutations never re-trigger hooks.</p>
            </div>
          </section>
        </aside>

        <!-- Right Column: Hook Editor + Live Test Runner -->
        <div class="parsers-main">
          <section class="panel-card" data-testid="hook-editor-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">${escapeHtml(draft.name || (selectedHookId ? 'Untitled Hook' : 'New Hook'))}</h2>
              </div>
              <div class="parser-tpl-bar">
                <span class="micro-label">TEMPLATES</span>
                <button type="button" class="btn btn-ghost btn-xs" data-hook-template="payeeCleanup" data-testid="hook-template-payee">Regex Payee Cleanup</button>
                <button type="button" class="btn btn-ghost btn-xs" data-hook-template="autoCategorize" data-testid="hook-template-autocat">Auto-Categorize</button>
                <button type="button" class="btn btn-ghost btn-xs" data-hook-template="memoByAmount" data-testid="hook-template-memo">Memo by Amount</button>
              </div>
            </div>
            <div class="panel-body hook-editor-body">
              <div class="hook-meta-grid">
                <div class="field">
                  <label class="field-label" for="hook-name-input">HOOK NAME</label>
                  <input id="hook-name-input" type="text" class="input input-sm" placeholder="e.g. Regex Payee Cleanup" value="${escapeAttr(draft.name)}" data-testid="hook-name-input" />
                </div>
                <div class="field">
                  <label class="field-label" for="hook-event-select">TRIGGER EVENT</label>
                  <select id="hook-event-select" class="select select-sm" data-testid="hook-event-select">
                    <option value="on_transaction_added" ${draft.eventType === 'on_transaction_added' ? 'selected' : ''}>${EVENT_LABELS.on_transaction_added}</option>
                    <option value="on_transaction_updated" ${draft.eventType === 'on_transaction_updated' ? 'selected' : ''}>${EVENT_LABELS.on_transaction_updated}</option>
                    <option value="on_transaction_imported" ${draft.eventType === 'on_transaction_imported' ? 'selected' : ''}>${EVENT_LABELS.on_transaction_imported}</option>
                  </select>
                </div>
                <div class="field">
                  <label class="field-label" for="hook-priority-input">PRIORITY</label>
                  <input id="hook-priority-input" type="number" class="input input-sm mono-num" value="${escapeAttr(String(draft.priority))}" data-testid="hook-priority-input" />
                </div>
                <div class="field hook-enabled-field">
                  <label class="checkbox-label">
                    <input id="hook-enabled-cb" type="checkbox" ${draft.enabled ? 'checked' : ''} data-testid="hook-enabled-cb" />
                    <span>Enabled</span>
                  </label>
                </div>
              </div>

              <div class="field">
                <label class="field-label" for="hook-script-input">STARLARK SCRIPT</label>
                <textarea id="hook-script-input" class="code-textarea" rows="10" spellcheck="false" data-testid="hook-script-input">${escapeHtml(draft.script)}</textarea>
              </div>

              <div class="inline-error hidden" id="hook-editor-error" data-testid="hook-editor-error"></div>

              <div class="parser-editor-footer">
                <div>
                  ${selectedHookId ? `<button type="button" class="btn btn-danger-outline btn-sm" id="hook-delete-btn" data-testid="hook-delete-btn">Delete Hook</button>` : ''}
                </div>
                <div class="parser-editor-footer-actions">
                  <button type="button" class="btn btn-ghost btn-sm" id="hook-export-btn" data-testid="hook-export-btn">Export .star</button>
                  <button type="button" class="btn btn-primary btn-sm" id="hook-save-btn" data-testid="hook-save-btn">
                    ${selectedHookId ? 'Save Changes' : 'Save Hook'}
                  </button>
                </div>
              </div>
            </div>
          </section>

          <!-- Test Rule Runner -->
          <section class="panel-card" data-testid="hook-test-panel">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Test Rule</h2>
              </div>
              <button type="button" class="btn btn-secondary btn-sm" id="hook-test-btn" data-testid="hook-test-btn">▶ Test Rule</button>
            </div>
            <div class="panel-body hook-test-body">
              <div class="hook-sample-grid">
                <div class="field">
                  <label class="field-label" for="hook-test-payee">SAMPLE PAYEE</label>
                  <input id="hook-test-payee" type="text" class="input input-sm" value="${escapeAttr(sample.payee)}" data-testid="hook-test-payee" />
                </div>
                <div class="field">
                  <label class="field-label" for="hook-test-account">ACCOUNT</label>
                  <input id="hook-test-account" type="text" class="input input-sm" value="${escapeAttr(sample.account)}" data-testid="hook-test-account" />
                </div>
                <div class="field">
                  <label class="field-label" for="hook-test-category">CATEGORY</label>
                  <input id="hook-test-category" type="text" class="input input-sm" placeholder="(blank)" value="${escapeAttr(sample.category)}" data-testid="hook-test-category" />
                </div>
                <div class="field">
                  <label class="field-label" for="hook-test-amount">AMOUNT (${escapeHtml(baseCcy)})</label>
                  <input id="hook-test-amount" type="text" inputmode="decimal" class="input input-sm mono-num" value="${escapeAttr(sample.amount)}" data-testid="hook-test-amount" />
                </div>
                <div class="field">
                  <label class="field-label" for="hook-test-memo">MEMO</label>
                  <input id="hook-test-memo" type="text" class="input input-sm" value="${escapeAttr(sample.memo)}" data-testid="hook-test-memo" />
                </div>
              </div>
              ${testPreviewHtml}
            </div>
          </section>
        </div>
      </div>
    `;

    // Bind events
    container.querySelectorAll('[data-hook-select]').forEach((row) => {
      row.addEventListener('click', (e) => {
        if (e.target.closest('input, label')) return;
        const id = row.getAttribute('data-hook-select');
        if (!id || id === selectedHookId) return;
        selectedHookId = id;
        testResult = null;
        testError = '';
        loadDraftFromSelection();
        draw(container, ctx);
      });
    });

    container.querySelectorAll('[data-hook-toggle]').forEach((cb) => {
      cb.addEventListener('change', async () => {
        const id = cb.getAttribute('data-hook-toggle');
        if (!id) return;
        try {
          await api.toggleAutomationHook(budget.id, id, Boolean(cb.checked));
          showToast(cb.checked ? 'Automation hook enabled' : 'Automation hook paused', 'info');
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to toggle hook', 'error');
          cb.checked = !cb.checked;
        }
      });
    });

    // Shared Drag-and-Drop Reorder & A–Z / Z–A Sort (#417)
    bindPluginListOrderControls({
      container,
      listSelector: '.parsers-list-body',
      itemAttr: 'data-hook-select',
      sortBtnSelector: '#hook-sort-btn',
      sortDir,
      onSort: async (nextDir) => {
        try {
          await api.sortPlugins(budget.id, 'hook', nextDir);
          sortDir = nextDir;
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to sort automations', 'error');
        }
      },
      onReorder: async (pluginId, targetIndex) => {
        try {
          await api.reorderPlugin(budget.id, 'hook', pluginId, targetIndex);
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to reorder automation', 'error');
        }
      },
    });

    container.querySelector('#hook-new-btn')?.addEventListener('click', () => {
      selectedHookId = '';
      draft = {
        name: '',
        eventType: 'on_transaction_added',
        priority: 100,
        enabled: true,
        script: HOOK_TEMPLATES.payeeCleanup.script,
      };
      testResult = null;
      testError = '';
      draw(container, ctx);
      container.querySelector('#hook-name-input')?.focus();
    });

    container.querySelectorAll('[data-hook-template]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const key = btn.getAttribute('data-hook-template');
        const tpl = HOOK_TEMPLATES[key];
        if (!tpl) return;
        if (!selectedHookId || !draft.name) draft.name = tpl.name;
        draft.eventType = tpl.eventType;
        draft.priority = tpl.priority;
        draft.script = tpl.script;
        sample = { ...tpl.sample };
        testResult = null;
        testError = '';
        draw(container, ctx);
      });
    });

    container.querySelector('#hook-name-input')?.addEventListener('input', (e) => { draft.name = e.target.value; });
    container.querySelector('#hook-event-select')?.addEventListener('change', (e) => { draft.eventType = e.target.value; });
    container.querySelector('#hook-priority-input')?.addEventListener('input', (e) => { draft.priority = Number.parseInt(e.target.value, 10) || 100; });
    container.querySelector('#hook-enabled-cb')?.addEventListener('change', (e) => { draft.enabled = Boolean(e.target.checked); });
    const hookScriptEl = container.querySelector('#hook-script-input');
    hookScriptEl?.addEventListener('input', (e) => { draft.script = e.target.value; });
    if (hookScriptEl) {
      codeEditor = mountStarlarkEditor(hookScriptEl, { minHeight: 210 });
    }

    container.querySelector('#hook-test-payee')?.addEventListener('input', (e) => { sample.payee = e.target.value; });
    container.querySelector('#hook-test-account')?.addEventListener('input', (e) => { sample.account = e.target.value; });
    container.querySelector('#hook-test-category')?.addEventListener('input', (e) => { sample.category = e.target.value; });
    container.querySelector('#hook-test-amount')?.addEventListener('input', (e) => { sample.amount = e.target.value; });
    container.querySelector('#hook-test-memo')?.addEventListener('input', (e) => { sample.memo = e.target.value; });

    container.querySelector('#hook-export-btn')?.addEventListener('click', () => {
      downloadStarlarkScript(draft.name, draft.script, 'automation_hook');
    });

    container.querySelector('#hook-save-btn')?.addEventListener('click', async () => {
      const errEl = container.querySelector('#hook-editor-error');
      const saveBtn = container.querySelector('#hook-save-btn');
      const name = (draft.name || '').trim();
      const script = (draft.script || '').trim();
      if (!name) {
        errEl.textContent = 'Hook name is required.';
        errEl.classList.remove('hidden');
        return;
      }
      if (!script) {
        errEl.textContent = 'Starlark script is required.';
        errEl.classList.remove('hidden');
        return;
      }
      errEl.classList.add('hidden');
      saveBtn.disabled = true;
      saveBtn.textContent = 'Saving…';
      try {
        const saved = await api.saveAutomationHook(
          budget.id,
          selectedHookId || '',
          name,
          draft.eventType || 'on_transaction_added',
          draft.script,
          Boolean(draft.enabled),
          Number.isFinite(draft.priority) ? draft.priority : 100
        );
        selectedHookId = saved?.id || selectedHookId;
        showToast(`Saved automation hook "${name}"`, 'success');
        await render(container, ctx, { keepSelection: true });
      } catch (err) {
        errEl.textContent = err.message || 'Failed to save automation hook';
        errEl.classList.remove('hidden');
        saveBtn.disabled = false;
        saveBtn.textContent = selectedHookId ? 'Save Changes' : 'Save Hook';
      }
    });

    container.querySelector('#hook-delete-btn')?.addEventListener('click', async () => {
      if (!selectedHookId) return;
      const ok = await confirmDialog({
        title: 'Delete Automation Hook',
        message: `Delete "${draft.name || 'this automation hook'}"?`,
        confirmLabel: 'Delete',
        danger: true,
      });
      if (!ok) return;
      try {
        await api.deleteAutomationHook(budget.id, selectedHookId);
        selectedHookId = '';
        testResult = null;
        testError = '';
        showToast('Deleted automation hook', 'info');
        await render(container, ctx, { keepSelection: false });
      } catch (err) {
        showToast(err.message || 'Failed to delete automation hook', 'error');
      }
    });

    container.querySelector('#hook-test-btn')?.addEventListener('click', async () => {
      const btn = container.querySelector('#hook-test-btn');
      const rawAmt = String(sample.amount || '').trim();
      const amtMilli = rawAmt === '' ? 0 : parseMoneyToMilliunits(rawAmt);
      if (amtMilli === null) {
        testResult = null;
        testError = 'Enter a valid numeric sample amount (e.g. -8.50).';
        draw(container, ctx);
        return;
      }
      btn.disabled = true;
      btn.textContent = 'Running…';
      testError = '';
      try {
        const res = await api.testAutomationHook(budget.id, draft.script, {
          event: draft.eventType || 'on_transaction_added',
          date: todayISO(),
          payee: sample.payee || '',
          account: sample.account || '',
          category: sample.category || '',
          memo: sample.memo || '',
          amount: amtMilli / 1000,
          cleared: 'Uncleared',
          isTransfer: false,
        });
        testResult = res;
      } catch (err) {
        testResult = null;
        testError = err.message || 'Test execution failed';
      }
      draw(container, ctx);
    });

    if (scrollRoot && prevScrollTop > 0) {
      scrollRoot.scrollTop = prevScrollTop;
      requestAnimationFrame(() => {
        if (scrollRoot.isConnected) {
          scrollRoot.scrollTop = prevScrollTop;
        }
      });
    }
  }

  return { render, destroy: destroyCodeEditor };
}
