import { test, expect } from '@playwright/test';
import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import net from 'node:net';

const REPO_ROOT = path.resolve(import.meta.dirname, '..', '..');

function findFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const { port } = srv.address();
      srv.close(() => resolve(port));
    });
  });
}

async function waitForHealthz(baseUrl, timeoutMs = 20_000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseUrl}/healthz`);
      if (res.ok) return;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error(`Timed out waiting for ${baseUrl}/healthz`);
}

async function rpc(baseUrl, method, ...args) {
  const res = await fetch(`${baseUrl}/api/${method}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ args }),
  });
  const payload = await res.json();
  if (!res.ok || payload.error) {
    throw new Error(`RPC ${method} failed: ${payload.error || res.status}`);
  }
  return payload.result;
}

test.describe('Import Parser Workbench Partial Update & Scroll Preservation', () => {
  let tmpDir;
  let binPath;
  let serverProc;
  let baseUrl;

  test.beforeAll(async () => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'huey-parser-scroll-e2e-'));
    binPath = path.join(tmpDir, 'huey-uat-bin');
    execFileSync('go', ['build', '-o', binPath, '.'], { cwd: REPO_ROOT, stdio: 'pipe' });

    const port = await findFreePort();
    baseUrl = `http://127.0.0.1:${port}`;
    serverProc = spawn(binPath, ['--http-uat', `127.0.0.1:${port}`], {
      cwd: REPO_ROOT,
      env: {
        ...process.env,
        HUEY_DATA_DIR: path.join(tmpDir, 'appdata'),
        HUEY_WORKSPACE_DIR: 'none',
        HUEY_YNAB_DIR: 'none',
        HUEY_DISABLE_LIVE_FX: '1',
      },
      stdio: 'pipe',
    });
    await waitForHealthz(baseUrl);
    const vaultPath = path.join(tmpDir, 'parser-scroll.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
  });

  test.afterAll(async () => {
    if (serverProc && !serverProc.killed) {
      serverProc.kill('SIGTERM');
    }
    if (tmpDir) {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });

  test('file upload, Preview Parse, row selection, and Import Transactions update workbench in place without scroll jump', async ({ page }) => {
    const consoleErrors = [];
    const pageErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => {
      pageErrors.push(String(err));
    });

    const budget = await rpc(baseUrl, 'CreateBudget', 'Parser Scroll Budget', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    expect(accounts.length).toBeGreaterThan(0);
    const accId = accounts[0].id;

    await page.goto(baseUrl);
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // Navigate to Plugins > Import Parsers
    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('parsers-view')).toBeVisible();

    // Load CSV starter template and save parser so we start from a settled state
    await page.getByTestId('parser-tpl-csv').click();
    await page.getByTestId('parser-name-input').fill('Scroll Regression CSV');
    await page.getByTestId('parser-account-select').selectOption(accId);
    await page.getByTestId('parser-save-btn').click();
    await expect(page.locator('[data-testid^="parser-item-"]')).toHaveCount(1);

    // Scroll #view-root down to the Test & Import workbench
    const scrolledTop = await page.evaluate(() => {
      const root = document.getElementById('view-root');
      root.scrollTop = root.scrollHeight;
      return root.scrollTop;
    });
    expect(scrolledTop).toBeGreaterThan(100);

    // Capture live DOM references to the editor panel and CodeMirror pad
    await page.evaluate(() => {
      window.__editorPanelRef = document.querySelector('[data-testid="parser-editor-panel"]');
      window.__cmPadRef = document.querySelector('[data-testid="starlark-coding-pad"]');
    });

    const assertEditorPreservedAndScrolled = async (stepLabel) => {
      const state = await page.evaluate(() => {
        const root = document.getElementById('view-root');
        const curPanel = document.querySelector('[data-testid="parser-editor-panel"]');
        const curPad = document.querySelector('[data-testid="starlark-coding-pad"]');
        return {
          scrollTop: root ? root.scrollTop : 0,
          samePanel: Boolean(window.__editorPanelRef && curPanel === window.__editorPanelRef),
          samePad: Boolean(window.__cmPadRef && curPad === window.__cmPadRef),
        };
      });
      expect(state.samePanel, `${stepLabel}: editor panel DOM node should not be replaced`).toBe(true);
      expect(state.samePad, `${stepLabel}: CodeMirror pad DOM node should not be replaced`).toBe(true);
      expect(state.scrollTop, `${stepLabel}: scrollTop must not jump back to 0`).toBeGreaterThan(100);
      return state.scrollTop;
    };

    // 1. Upload statement CSV file (auto-triggers Preview Parse)
    const sampleCsv = [
      'Date,Payee,Memo,Amount,ID',
      '2026-12-01,Harbor Coffee,Morning latte,-6.50,EXT-SCROLL-1',
      '2026-12-02,City Market,Weekly groceries,-48.20,EXT-SCROLL-2',
      '2026-12-03,Acme Payroll,Monthly salary,2500.00,EXT-SCROLL-3',
    ].join('\n');

    await page.getByTestId('parser-file-input').setInputFiles({
      name: 'statement-dec.csv',
      mimeType: 'text/csv',
      buffer: Buffer.from(sampleCsv, 'utf8'),
    });

    await expect(page.getByTestId('parser-uploaded-file-info')).toBeVisible();
    await expect(page.getByTestId('parser-preview-results')).toBeVisible();
    await expect(page.getByTestId('parser-preview-count')).toHaveText('3');
    await assertEditorPreservedAndScrolled('after file upload');

    // Scroll further down to view the preview table clearly
    await page.evaluate(() => {
      const root = document.getElementById('view-root');
      root.scrollTop = root.scrollHeight;
    });

    // 2. Click "Preview Parse" button manually
    await page.getByTestId('parser-preview-btn').click();
    await expect(page.getByTestId('parser-preview-results')).toBeVisible();
    await expect(page.getByTestId('parser-preview-count')).toHaveText('3');
    await assertEditorPreservedAndScrolled('after Preview Parse click');

    // 3. Toggle preview row selection (single click, select-all, clear, shift-click)
    await page.getByTestId('parser-preview-row-0').click();
    await expect(page.getByTestId('parser-import-btn')).toHaveText('Import Selected (1)');
    await expect(page.getByTestId('parser-clear-selection-btn')).toBeVisible();
    await assertEditorPreservedAndScrolled('after single row selection');

    await page.getByTestId('parser-select-all').click();
    await expect(page.getByTestId('parser-import-btn')).toHaveText('Import Selected (3)');
    await assertEditorPreservedAndScrolled('after select-all');

    await page.getByTestId('parser-clear-selection-btn').click();
    await expect(page.getByTestId('parser-import-btn')).toHaveText('Import All (3)');
    await expect(page.getByTestId('parser-clear-selection-btn')).toBeHidden();
    await assertEditorPreservedAndScrolled('after clear selection');

    await page.getByTestId('parser-preview-row-0').click();
    await page.getByTestId('parser-preview-row-1').click({ modifiers: ['Shift'] });
    await expect(page.getByTestId('parser-import-btn')).toHaveText('Import Selected (2)');
    await assertEditorPreservedAndScrolled('after shift-click range selection');

    // 4. Import Selected (2) transactions
    const sidebarAccBefore = await page.getByTestId(`sidebar-account-${accId}`).innerText();
    await page.getByTestId('parser-import-btn').click();
    await expect(page.getByTestId('parser-import-result')).toContainText(/Imported\s+2\s+transactions/i);
    await expect(page.locator('.parser-preview-wrap')).toHaveCount(0);
    await assertEditorPreservedAndScrolled('after Import Transactions');

    // Verify sidebar balance refreshed in place via onDataMutated({ skipActiveView: true })
    await expect(async () => {
      const sidebarAccAfter = await page.getByTestId(`sidebar-account-${accId}`).innerText();
      expect(sidebarAccAfter).not.toBe(sidebarAccBefore);
    }).toPass();

    // 5. Clear uploaded file in place
    await page.getByTestId('parser-clear-file-btn').click();
    await expect(page.getByTestId('parser-raw-input')).toBeVisible();
    await assertEditorPreservedAndScrolled('after clear file');

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});
