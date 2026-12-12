/**
 * Starlark Price Fetchers Panel (`price_fetchers_panel.js`).
 * Mounted inside the Plugins view (`parsers_view.js`) under the "Price Fetchers" tab.
 * Features:
 *   - Saved Price Fetcher list with themed Huey Snowfox empty state
 *   - Starter templates (JSON API Price, HTML Page Regex & Static / Manual Price)
 *   - Starlark script editor + live "Test Fetch" runner (ticker, currency, params JSON -> price/currency)
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr } from './format.js';
import { confirmDialog, showToast, downloadStarlarkScript, bindPluginListOrderControls } from './ui.js';
import { getMascotSrc } from './theme.js';
import { mountStarlarkEditor } from './starlark_editor.js';

const FETCHER_TEMPLATES = {
  jsonApi: {
    name: 'JSON API Price',
    script: `# Fetch price from an HTTPS JSON endpoint
def fetch(ticker, params, currency):
    base_url = params.get("url") or "https://api.example.com/price"
    url = base_url + "?symbol=" + url_encode(ticker)
    body = http_get(url, {"Accept": "application/json"})
    data = json_parse(body)
    return {
        "price": float(data["price"]),
        "currency": data.get("currency") or currency or "USD",
    }
`,
    sample: {
      ticker: 'VTI',
      currency: 'USD',
      params: '{"url": "https://api.example.com/price"}',
    },
  },
  htmlRegex: {
    name: 'HTML Page Regex',
    script: `# Extract a fund NAV or stock quote from an HTML page via regex
def fetch(ticker, params, currency):
    url = params.get("url") or ("https://example.com/quotes/" + url_encode(ticker))
    body = http_get(url, {"Accept": "text/html"})
    m = re_search(r'"price"\\s*:\\s*([0-9]+\\.[0-9]+)', body)
    if not m:
        fail("Price not found in response")
    return {
        "price": parse_amount(m[0]),
        "currency": currency or "USD",
    }
`,
    sample: {
      ticker: 'AAPL',
      currency: 'USD',
      params: '{"url": "https://example.com/quotes/AAPL"}',
    },
  },
  staticPrice: {
    name: 'Static / Manual Price',
    script: `# Return a fixed unit price configured in params (no network call)
def fetch(ticker, params, currency):
    return {
        "price": parse_amount(str(params.get("price") or "100.00")),
        "currency": currency or "USD",
    }
`,
    sample: {
      ticker: 'FUND-A',
      currency: 'USD',
      params: '{"price": "100.00"}',
    },
  },
};

function formatPricePreview(price) {
  const n = Number(price);
  if (!Number.isFinite(n)) return '—';
  return n.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 6 });
}

export function createPriceFetchersPanelController() {
  let fetchers = [];
  let selectedId = '';
  let sortDir = 'asc';
  let lastBudgetId = '';
  let draft = {
    name: FETCHER_TEMPLATES.jsonApi.name,
    script: FETCHER_TEMPLATES.jsonApi.script,
  };
  let sample = { ...FETCHER_TEMPLATES.jsonApi.sample };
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
    const hit = fetchers.find((f) => f.id === selectedId);
    if (hit) {
      draft = {
        name: hit.name || '',
        script: hit.script || '',
      };
    } else {
      draft = {
        name: '',
        script: FETCHER_TEMPLATES.jsonApi.script,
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
      selectedId = '';
      testResult = null;
      testError = '';
    }

    try {
      const list = await api.listPriceFetchers(budget.id);
      if (stale()) return;
      fetchers = Array.isArray(list) ? list : [];
    } catch (err) {
      if (stale()) return;
      container.innerHTML = `<div class="inline-error">${escapeHtml(err.message || 'Failed to load price fetchers')}</div>`;
      return;
    }

    if (keepSelection && selectedId && !fetchers.some((f) => f.id === selectedId)) {
      selectedId = fetchers[0]?.id || '';
    }
    if (keepSelection && !selectedId && fetchers.length > 0 && !draft.name) {
      selectedId = fetchers[0].id;
    }
    if (selectedId) {
      loadDraftFromSelection();
    }

    draw(container, ctx);
  }

  function draw(container, ctx) {
    destroyCodeEditor();
    const scrollRoot = container.closest('.view-root');
    const prevScrollTop = scrollRoot?.scrollTop || 0;
    const { budget } = ctx;

    const listHtml = fetchers.length > 0
      ? fetchers.map((f) => {
          const isActive = f.id === selectedId;
          return `
            <div class="hook-list-row ${isActive ? 'active' : ''}" data-pf-select="${escapeAttr(f.id)}" data-testid="pf-list-item-${escapeAttr(f.id)}">
              <div class="hook-list-main">
                <div class="hook-list-top">
                  <span class="hook-list-name"><span class="plugin-drag-grip" aria-hidden="true">⋮⋮</span>${escapeHtml(f.name)}</span>
                  <span class="swiss-tag">HTTPS</span>
                </div>
                <div class="hook-list-meta mono-meta">Price plugin</div>
              </div>
            </div>
          `;
        }).join('')
      : `
        <div class="parser-list-empty" data-testid="price-fetchers-list-empty">
          <img src="${escapeAttr(getMascotSrc())}" alt="Huey" class="empty-mascot-sm" data-huey-mascot />
          <div class="parser-empty-title">No price fetchers yet</div>
          <div class="parser-empty-desc">Pick a starter template on the right or write a <code>fetch(ticker, params, currency)</code> script.</div>
        </div>
      `;

    let testPreviewHtml = '';
    if (testError) {
      testPreviewHtml = `<div class="inline-error" data-testid="pf-test-error">${escapeHtml(testError)}</div>`;
    } else if (testResult) {
      if (!testResult.ok || testResult.error) {
        testPreviewHtml = `<div class="inline-error" data-testid="pf-test-error">${escapeHtml(testResult.error || 'Fetch failed')}</div>`;
      } else {
        testPreviewHtml = `
          <div class="hook-test-matched" data-testid="pf-test-result">
            <div class="hook-test-matched-head">
              <span class="swiss-pill swiss-pill-emerald">QUOTE OK</span>
              <span class="micro-hint">Unit price returned</span>
            </div>
            <div class="hook-diff-list">
              <div class="hook-diff-row">
                <span class="micro-label">PRICE</span>
                <strong class="hook-diff-after tabular-num">${escapeHtml(formatPricePreview(testResult.price))}</strong>
                <span class="swiss-tag mono-text">${escapeHtml((testResult.currency || sample.currency || 'USD').toUpperCase())}</span>
              </div>
            </div>
          </div>
        `;
      }
    }

    container.innerHTML = `
      <div class="parsers-layout" data-testid="price-fetchers-view">
        <!-- Left Rail: Saved Fetchers + Reference -->
        <aside class="parsers-sidebar">
          <section class="panel-card" data-testid="price-fetchers-list-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Price Fetchers (${fetchers.length})</h2>
              </div>
              <div class="plugin-list-header-actions">
                <button
                  type="button"
                  class="btn btn-ghost btn-xs"
                  id="pf-sort-btn"
                  data-testid="pf-sort-btn"
                  title="Sort price fetchers alphabetically (A–Z / Z–A)"
                  ${fetchers.length < 2 ? 'disabled' : ''}
                >${sortDir === 'asc' ? 'A–Z' : 'Z–A'}</button>
                <button type="button" class="btn btn-primary btn-xs" id="pf-new-btn" data-testid="pf-new-btn">+ New</button>
              </div>
            </div>
            <div class="parsers-list-body">
              ${listHtml}
            </div>
          </section>

          <section class="panel-card parser-ref-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Fetcher Reference</h2>
              </div>
            </div>
            <div class="panel-body hook-ref-body">
              <p class="micro-hint">Define <code>def fetch(ticker, params, currency):</code> and return a float or <code>{"price": 123.45, "currency": "USD"}</code>.</p>
              <p class="micro-hint"><strong>Built-ins:</strong> <code>http_get(url, headers={}) → body</code>, <code>url_encode(s)</code>, <code>json_parse(s)</code>, <code>html_text(s)</code>, <code>html_tables(s)</code>, <code>parse_amount(s)</code>, <code>re_search(pat, s) → [group1, …]</code>, <code>regex_findall</code></p>
              <p class="micro-hint">HTTPS only · max 3 requests · 1 MiB response · 5s timeout. Only ticker, params, and currency are passed.</p>
            </div>
          </section>
        </aside>

        <!-- Right Column: Editor + Live Test Fetch Runner -->
        <div class="parsers-main">
          <section class="panel-card" data-testid="pf-editor-card">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">${escapeHtml(draft.name || (selectedId ? 'Untitled Fetcher' : 'New Price Fetcher'))}</h2>
              </div>
              <div class="parser-tpl-bar">
                <span class="micro-label">TEMPLATES</span>
                <button type="button" class="btn btn-ghost btn-xs" data-pf-template="jsonApi" data-testid="pf-template-json">JSON API Price</button>
                <button type="button" class="btn btn-ghost btn-xs" data-pf-template="htmlRegex" data-testid="pf-template-html">HTML Page Regex</button>
                <button type="button" class="btn btn-ghost btn-xs" data-pf-template="staticPrice" data-testid="pf-template-static">Static / Manual Price</button>
              </div>
            </div>
            <div class="panel-body hook-editor-body">
              <div class="field">
                <label class="field-label" for="pf-name-input">FETCHER NAME</label>
                <input id="pf-name-input" type="text" class="input input-sm" placeholder="e.g. JSON API Price" value="${escapeAttr(draft.name)}" data-testid="pf-name-input" />
              </div>

              <div class="field">
                <label class="field-label" for="pf-script-input">STARLARK SCRIPT</label>
                <textarea id="pf-script-input" class="code-textarea" rows="12" spellcheck="false" data-testid="pf-script-input">${escapeHtml(draft.script)}</textarea>
              </div>

              <div class="inline-error hidden" id="pf-editor-error" data-testid="pf-editor-error"></div>

              <div class="parser-editor-footer">
                <div>
                  ${selectedId ? `<button type="button" class="btn btn-danger-outline btn-sm" id="pf-delete-btn" data-testid="pf-delete-btn">Delete Fetcher</button>` : ''}
                </div>
                <div class="parser-editor-footer-actions">
                  <button type="button" class="btn btn-ghost btn-sm" id="pf-export-btn" data-testid="pf-export-btn">Export .star</button>
                  <button type="button" class="btn btn-primary btn-sm" id="pf-save-btn" data-testid="pf-save-btn">
                    ${selectedId ? 'Save Changes' : 'Save Fetcher'}
                  </button>
                </div>
              </div>
            </div>
          </section>

          <!-- Test Fetch Runner -->
          <section class="panel-card" data-testid="pf-test-panel">
            <div class="panel-header">
              <div>
                <h2 class="panel-title">Test Fetch</h2>
              </div>
              <button type="button" class="btn btn-secondary btn-sm" id="pf-test-btn" data-testid="pf-test-btn">▶ Test Fetch</button>
            </div>
            <div class="panel-body hook-test-body">
              <div class="pf-sample-grid">
                <div class="field">
                  <label class="field-label" for="pf-test-ticker">TICKER</label>
                  <input id="pf-test-ticker" type="text" class="input input-sm mono-text" value="${escapeAttr(sample.ticker)}" data-testid="pf-test-ticker" />
                </div>
                <div class="field">
                  <label class="field-label" for="pf-test-currency">CURRENCY</label>
                  <input id="pf-test-currency" type="text" class="input input-sm mono-text" value="${escapeAttr(sample.currency)}" data-testid="pf-test-currency" />
                </div>
                <div class="field">
                  <label class="field-label" for="pf-test-params">PARAMS (JSON)</label>
                  <input id="pf-test-params" type="text" class="input input-sm mono-text" placeholder="{}" value="${escapeAttr(sample.params)}" data-testid="pf-test-params" />
                </div>
              </div>
              ${testPreviewHtml}
            </div>
          </section>
        </div>
      </div>
    `;

    // Bind list selection
    container.querySelectorAll('[data-pf-select]').forEach((row) => {
      row.addEventListener('click', () => {
        const id = row.getAttribute('data-pf-select');
        if (!id || id === selectedId) return;
        selectedId = id;
        testResult = null;
        testError = '';
        loadDraftFromSelection();
        draw(container, ctx);
      });
    });

    // Shared Drag-and-Drop Reorder & A–Z / Z–A Sort (#417)
    bindPluginListOrderControls({
      container,
      listSelector: '.parsers-list-body',
      itemAttr: 'data-pf-select',
      sortBtnSelector: '#pf-sort-btn',
      sortDir,
      onSort: async (nextDir) => {
        try {
          await api.sortPlugins(budget.id, 'price_fetcher', nextDir);
          sortDir = nextDir;
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to sort price fetchers', 'error');
        }
      },
      onReorder: async (pluginId, targetIndex) => {
        try {
          await api.reorderPlugin(budget.id, 'price_fetcher', pluginId, targetIndex);
          await render(container, ctx, { keepSelection: true });
        } catch (err) {
          showToast(err.message || 'Failed to reorder price fetcher', 'error');
        }
      },
    });

    // New fetcher
    container.querySelector('#pf-new-btn')?.addEventListener('click', () => {
      selectedId = '';
      draft = {
        name: '',
        script: FETCHER_TEMPLATES.jsonApi.script,
      };
      testResult = null;
      testError = '';
      draw(container, ctx);
      container.querySelector('#pf-name-input')?.focus();
    });

    // Starter templates
    container.querySelectorAll('[data-pf-template]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const key = btn.getAttribute('data-pf-template');
        const tpl = FETCHER_TEMPLATES[key];
        if (!tpl) return;
        draft = {
          name: selectedId ? draft.name : tpl.name,
          script: tpl.script,
        };
        sample = { ...tpl.sample };
        testResult = null;
        testError = '';
        draw(container, ctx);
        showToast(`Loaded template: ${tpl.name}`, 'info');
      });
    });

    // Sync inputs
    const nameInput = container.querySelector('#pf-name-input');
    const scriptInput = container.querySelector('#pf-script-input');
    const errEl = container.querySelector('#pf-editor-error');

    nameInput?.addEventListener('input', () => {
      draft.name = nameInput.value;
    });
    scriptInput?.addEventListener('input', () => {
      draft.script = scriptInput.value;
    });
    if (scriptInput) {
      codeEditor = mountStarlarkEditor(scriptInput, { minHeight: 220 });
    }

    container.querySelector('#pf-export-btn')?.addEventListener('click', () => {
      downloadStarlarkScript(nameInput?.value || draft.name, scriptInput?.value || draft.script, 'price_fetcher');
    });

    // Save fetcher
    container.querySelector('#pf-save-btn')?.addEventListener('click', async () => {
      const name = (nameInput?.value || '').trim();
      const script = scriptInput?.value || '';
      if (!name) {
        if (errEl) {
          errEl.textContent = 'Fetcher name is required.';
          errEl.classList.remove('hidden');
        }
        return;
      }
      if (!script.trim()) {
        if (errEl) {
          errEl.textContent = 'Starlark script is required.';
          errEl.classList.remove('hidden');
        }
        return;
      }
      errEl?.classList.add('hidden');
      try {
        const saved = await api.savePriceFetcher(budget.id, selectedId, name, script);
        selectedId = saved?.id || selectedId;
        showToast(`Saved price fetcher "${name}"`, 'success');
        await render(container, ctx, { keepSelection: true });
      } catch (err) {
        if (errEl) {
          errEl.textContent = err.message || 'Failed to save price fetcher';
          errEl.classList.remove('hidden');
        }
      }
    });

    // Delete fetcher
    container.querySelector('#pf-delete-btn')?.addEventListener('click', async () => {
      if (!selectedId) return;
      const ok = await confirmDialog({
        title: 'Delete Price Fetcher',
        message: `Delete price fetcher "${draft.name || 'this fetcher'}"?`,
        confirmLabel: 'Delete',
        danger: true,
      });
      if (!ok) return;
      try {
        await api.deletePriceFetcher(budget.id, selectedId);
        selectedId = '';
        testResult = null;
        testError = '';
        showToast('Price fetcher deleted', 'info');
        await render(container, ctx, { keepSelection: false });
      } catch (err) {
        showToast(err.message || 'Failed to delete price fetcher', 'error');
      }
    });

    // Test Fetch inputs
    const tTicker = container.querySelector('#pf-test-ticker');
    const tCcy = container.querySelector('#pf-test-currency');
    const tParams = container.querySelector('#pf-test-params');
    const syncSample = () => {
      sample = {
        ticker: tTicker?.value || '',
        currency: tCcy?.value || '',
        params: tParams?.value || '',
      };
    };
    [tTicker, tCcy, tParams].forEach((el) => el?.addEventListener('input', syncSample));

    container.querySelector('#pf-test-btn')?.addEventListener('click', async () => {
      syncSample();
      const script = scriptInput?.value || '';
      const testBtn = container.querySelector('#pf-test-btn');
      if (testBtn) {
        testBtn.disabled = true;
        testBtn.textContent = 'Fetching…';
      }
      testError = '';
      testResult = null;
      try {
        const res = await api.testPriceFetcher(
          script,
          sample.ticker.trim(),
          sample.params.trim() || '{}',
          sample.currency.trim().toUpperCase()
        );
        testResult = res;
      } catch (err) {
        testError = err.message || 'Test fetch failed';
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
