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

test.describe('Autofill Modes (Target / Recurring / Avg) & Open-in-Register E2E', () => {
  let tmpDir;
  let binPath;
  let serverProc;
  let baseUrl;

  test.beforeAll(async () => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'huey-target-e2e-'));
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
    const vaultPath = path.join(tmpDir, 'target-e2e.huey.db');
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

  test('configure Target / Recurring / Avg via modal, click Auto, and verify Open in Register', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Autofill E2E', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const accId = accounts[0].id;
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);

    const findCat = (name) => {
      for (const g of groups) {
        for (const c of g.categories) {
          if (c.name === name) return c;
        }
      }
      throw new Error(`Category ${name} not found`);
    };

    const rent = findCat('Housing / Rent');
    const utilities = findCat('Utilities & Internet');
    const groceries = findCat('Groceries');
    const dining = findCat('Dining & Coffee');
    const household = findCat('Household Goods');

    const saveTx = (date, amount, payeeName, categoryId) =>
      rpc(baseUrl, 'SaveTransaction', {
        budgetId: budget.id,
        accountId: accId,
        date,
        amount,
        payeeName,
        categoryId,
        memo: '',
        cleared: 'Cleared',
        flag: '',
      });

    // Seed checking income
    await saveTx('2026-09-01', 15000_000, 'Paycheck', 'Category/__ImmediateIncome__');

    // 1. Target mode test data (Groceries & Dining & Coffee):
    //    Nov budgeted $1000, Nov spent $700 => Nov leftover $300.
    //    Dining also has Dec spent $100 BEFORE Auto.
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-11', groceries.id, 1000_000);
    await saveTx('2026-11-10', -700_000, 'Supermarket', groceries.id);
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-11', dining.id, 1000_000);
    await saveTx('2026-11-12', -700_000, 'Bistro', dining.id);
    await saveTx('2026-12-03', -100_000, 'Coffee Shop', dining.id);

    // 2. Recurring mode test data (Housing / Rent):
    //    Nov budgeted $2000 => Dec Auto copies $2000.
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-11', rent.id, 2000_000);
    await saveTx('2026-11-02', -2000_000, 'Landlord', rent.id);

    // 3. Avg mode (N=3) test data (Utilities & Internet):
    //    Sep spent $300, Oct spent $600, Nov spent $900 => avg outflow = $600.
    //    Budgeted $2000 across Sep-Nov => Nov leftover = $200.
    //    Dec spent $50 BEFORE Auto => Dec Auto allocates $400 (600 - 200), net balance = $550.
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-09', utilities.id, 500_000);
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-10', utilities.id, 600_000);
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-11', utilities.id, 900_000);
    await saveTx('2026-09-10', -300_000, 'Power Co', utilities.id);
    await saveTx('2026-10-10', -600_000, 'Power Co', utilities.id);
    await saveTx('2026-11-10', -900_000, 'Power Co', utilities.id);
    await saveTx('2026-12-02', -50_000, 'Power Co', utilities.id);

    // 4. Untouched manual category (Household Goods): manual Dec $500
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, '2026-12', household.id, 500_000);

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('budget-view')).toBeVisible();

    // Navigate focal month to Nov 2026 so Nov 2026, Dec 2026, Jan 2027 are visible side-by-side.
    await page.getByTestId('ribbon-month-11').click();
    await expect(page.getByTestId('month-header-2026-11')).toBeVisible();
    await expect(page.getByTestId('month-header-2026-12')).toBeVisible();
    await expect(page.getByTestId('month-header-2027-01')).toBeVisible();

    // Configure Groceries -> Target = 1200 via modal (also verify invalid target inputs are rejected)
    await page.getByTestId(`category-row-${groceries.id}`).hover();
    await page.getByTestId(`cat-autofill-${groceries.id}`).click();
    await expect(page.getByTestId('autofill-modal')).toBeVisible();
    await page.getByTestId('autofill-mode-target').click();
    const targetInput = page.getByTestId('autofill-target-input');
    for (const bad of ['abc123', '1e5', '-50']) {
      await targetInput.fill(bad);
      await page.getByTestId('autofill-save-btn').click();
      await expect(page.getByTestId('autofill-error')).toBeVisible();
    }
    await targetInput.fill('1200');
    await page.getByTestId('autofill-save-btn').click();
    await expect(page.getByTestId('autofill-modal')).toHaveCount(0);

    // Autofill badges default to OFF (hidden at rest, revealed on row hover)
    const afToggle = page.getByTestId('toggle-autofill-badges-btn');
    await expect(afToggle).toHaveAttribute('aria-pressed', 'false');
    await page.mouse.move(0, 0);
    await expect(page.getByTestId(`cat-autofill-${groceries.id}`)).toBeHidden();
    await page.getByTestId(`category-row-${groceries.id}`).hover();
    await expect(page.getByTestId(`cat-autofill-${groceries.id}`)).toBeVisible();
    await expect(page.getByTestId(`cat-autofill-${groceries.id}`)).toContainText('1,200.00');

    // Toggle autofill badges ON -> always visible at rest & persists across reload
    await afToggle.click();
    await expect(afToggle).toHaveAttribute('aria-pressed', 'true');
    await page.mouse.move(0, 0);
    await expect(page.getByTestId(`cat-autofill-${groceries.id}`)).toBeVisible();

    // Configure Dining & Coffee -> Target = 1200 via modal
    await page.getByTestId(`category-row-${dining.id}`).hover();
    await page.getByTestId(`cat-autofill-${dining.id}`).click();
    await page.getByTestId('autofill-mode-target').click();
    await page.getByTestId('autofill-target-input').fill('1200');
    await page.getByTestId('autofill-save-btn').click();
    await expect(page.getByTestId(`cat-autofill-${dining.id}`)).toContainText('1,200.00');

    // Configure Housing / Rent -> Recurring via modal
    await page.getByTestId(`category-row-${rent.id}`).hover();
    await page.getByTestId(`cat-autofill-${rent.id}`).click();
    await page.getByTestId('autofill-mode-recurring').click();
    await page.getByTestId('autofill-save-btn').click();
    await expect(page.getByTestId(`cat-autofill-${rent.id}`)).toContainText('Recurring');

    // Configure Utilities & Internet -> Avg (3 months) via modal (also test invalid N rejected)
    await page.getByTestId(`category-row-${utilities.id}`).hover();
    await page.getByTestId(`cat-autofill-${utilities.id}`).click();
    await page.getByTestId('autofill-mode-avg').click();
    const avgInput = page.getByTestId('autofill-avg-months-input');
    await avgInput.fill('0');
    await page.getByTestId('autofill-save-btn').click();
    await expect(page.getByTestId('autofill-error')).toBeVisible();
    await avgInput.fill('3');
    await page.getByTestId('autofill-save-btn').click();
    await expect(page.getByTestId(`cat-autofill-${utilities.id}`)).toContainText('Avg 3m');

    // Click Auto on Dec 2026 column
    await page.getByTestId('auto-budget-btn-2026-12').click();

    // Verify all 4 modes on Dec 2026:
    await expect(page.getByTestId(`budgeted-cell-2026-12-${groceries.id}`)).toHaveText('900.00');
    await expect(page.getByTestId(`available-cell-2026-12-${groceries.id}`)).toHaveText('1,200.00');

    await expect(page.getByTestId(`budgeted-cell-2026-12-${dining.id}`)).toHaveText('900.00');
    await expect(page.getByTestId(`available-cell-2026-12-${dining.id}`)).toHaveText('1,100.00');

    await expect(page.getByTestId(`budgeted-cell-2026-12-${rent.id}`)).toHaveText('2,000.00');

    await expect(page.getByTestId(`budgeted-cell-2026-12-${utilities.id}`)).toHaveText('400.00');
    await expect(page.getByTestId(`available-cell-2026-12-${utilities.id}`)).toHaveText('550.00');

    // Untouched manual category
    await expect(page.getByTestId(`budgeted-cell-2026-12-${household.id}`)).toHaveText('500.00');

    // Click Auto on Jan 2027 column:
    await page.getByTestId('auto-budget-btn-2027-01').click();
    await expect(page.getByTestId(`budgeted-cell-2027-01-${groceries.id}`)).toHaveText('0.00');
    await expect(page.getByTestId(`budgeted-cell-2027-01-${dining.id}`)).toHaveText('100.00');
    await expect(page.getByTestId(`available-cell-2027-01-${dining.id}`)).toHaveText('1,200.00');
    await expect(page.getByTestId(`budgeted-cell-2027-01-${rent.id}`)).toHaveText('2,000.00');

    // Disable Groceries autofill via modal (None)
    await page.getByTestId(`cat-autofill-${groceries.id}`).click();
    await page.getByTestId('autofill-mode-none').click();
    await page.getByTestId('autofill-save-btn').click();
    await expect(page.getByTestId(`cat-autofill-${groceries.id}`)).toHaveText('+ Auto');

    // Outflow popover -> "Open in Register →" must open All Transactions with category + month <select> filters set
    await page.getByTestId(`outflow-cell-2026-12-${dining.id}`).click();
    await expect(page.getByTestId('outflow-detail-popover')).toBeVisible();
    await page.getByTestId('outflow-popover-open-register').click();

    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await expect(page.getByTestId('nav-accounts')).toHaveClass(/active/);
    await expect(page.getByTestId('tx-account-select')).toBeVisible();
    await expect(page.getByTestId('tx-category-filter')).toHaveValue(dining.id);
    await expect(page.getByTestId('tx-timeframe-trigger')).toHaveAttribute('data-from', '2026-12');
    await expect(page.getByTestId('tx-timeframe-trigger')).toHaveAttribute('data-through', '2026-12');
    await expect(page.getByTestId('tx-timeframe-trigger')).toContainText('Dec 2026');

    const txRows = page.locator('[data-testid^="tx-row-"]');
    await expect(txRows).toHaveCount(1);
    await expect(txRows.first()).toContainText('Coffee Shop');
    await expect(txRows.first()).toContainText('2026-12-03');

    // Collapsible left sidebar + vector icons: collapse -> navigate via rail -> persist across reload -> expand -> persist
    const sidebar = page.getByTestId('sidebar');
    const toggleBtn = page.getByTestId('sidebar-toggle-btn');
    await expect(sidebar).toHaveAttribute('data-collapsed', 'false');
    await expect(toggleBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(page.getByTestId('nav-budget').locator('svg')).toHaveCount(1);
    await expect(page.getByTestId('nav-budget')).not.toContainText('01');
    await expect(toggleBtn.locator('svg')).toHaveCount(1);
    const expandedBox = await sidebar.boundingBox();
    expect(expandedBox.width).toBeGreaterThanOrEqual(240);

    // Verify numeric max-height on collapsible sidebar sections so CSS transitions glide instead of snapping on frame 1
    const expandedMaxHeights = await page.evaluate(() => ({
      baseBox: getComputedStyle(document.querySelector('.sidebar-base-box')).maxHeight,
      networthBox: getComputedStyle(document.querySelector('.networth-box')).maxHeight,
    }));
    expect(expandedMaxHeights.baseBox).not.toBe('none');
    expect(expandedMaxHeights.networthBox).not.toBe('none');

    // Mark the nav-budget DOM node to prove toggle animates in-place without recreating sidebar DOM
    await page.evaluate(() => {
      document.querySelector('[data-testid="nav-budget"]').__hueyPersistentNode = true;
    });

    await toggleBtn.click();
    await expect(sidebar).toHaveAttribute('data-collapsed', 'true');
    await expect(toggleBtn).toHaveAttribute('aria-expanded', 'false');
    expect(await page.evaluate(() => Boolean(document.querySelector('[data-testid="nav-budget"]')?.__hueyPersistentNode))).toBe(true);
    await expect(page.getByTestId('nav-budget').locator('svg')).toHaveCount(1);
    await expect(page.getByTestId('sidebar-lock-btn').locator('svg')).toHaveCount(1);
    await expect(async () => {
      const collapsedBox = await sidebar.boundingBox();
      expect(collapsedBox.width).toBeLessThanOrEqual(50);
    }).toPass();

    // Navigate across views while collapsed
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-view')).toBeVisible();
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();

    // Collapsed preference persists across reload
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('sidebar')).toHaveAttribute('data-collapsed', 'true');
    await expect(page.getByTestId('sidebar-toggle-btn')).toHaveAttribute('aria-expanded', 'false');

    // Expand back and verify persistence across reload
    await page.getByTestId('sidebar-toggle-btn').click();
    await expect(page.getByTestId('sidebar')).toHaveAttribute('data-collapsed', 'false');
    await expect(page.getByTestId('sidebar-toggle-btn')).toHaveAttribute('aria-expanded', 'true');
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('sidebar')).toHaveAttribute('data-collapsed', 'false');

    // Verify Lock Vault works from the collapsed rail
    await page.getByTestId('sidebar-toggle-btn').click();
    await expect(page.getByTestId('sidebar')).toHaveAttribute('data-collapsed', 'true');
    await page.getByTestId('sidebar-lock-btn').click();
    await expect(page.getByTestId('splash-screen')).toBeVisible();
  });

  test('Asset Allocation remembers active tab and updates New Cash client-side with zero RPCs', async ({ page }) => {
    const vaultPath = path.join(tmpDir, 'alloc-perf-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Alloc Perf E2E', 'USD', true);
    const acc = await rpc(baseUrl, 'CreateAccount', budget.id, 'Brokerage', 'InvestmentAccount', 'USD', false, 0);
    const initAlloc = await rpc(baseUrl, 'GetAssetAllocation', budget.id, 0);
    const eqClass = initAlloc.classes.find((c) => c.name === 'Global Equities');

    // First verify empty-portfolio (total === 0) Target Preview bar, caption, legend, and "+ New Class" in holding form
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-tab-allocation')).toBeVisible();
    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();

    await expect(page.getByTestId('alloc-stacked-svg')).toHaveAttribute('preserveAspectRatio', 'none');
    await expect(page.getByTestId('alloc-stacked-empty-label')).toBeVisible();
    await expect(page.getByTestId('alloc-bar-legend')).toBeVisible();
    await expect(page.getByTestId('alloc-bar-legend')).toContainText('Global Equities');

    // Verify "+ New Class" button inside inline holding form
    await page.getByTestId(`alloc-add-holding-${acc.id}`).click();
    await expect(page.getByTestId('holding-new-class-btn')).toBeVisible();
    await page.getByTestId('holding-cancel-btn').click();

    // Seed holding and reload into Asset Allocation (remembered tab)
    await rpc(baseUrl, 'SaveInvestmentHolding', budget.id, '', acc.id, 'VT ETF', 'VT', eqClass.id, 'USD', 10000_00, false, '', 0, 0);
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('allocation-view')).toBeVisible();

    // Verify full-bleed composition bar + legend + top-level "+ Add Asset Class" button
    await expect(page.getByTestId('alloc-stacked-svg')).toHaveAttribute('preserveAspectRatio', 'none');
    await expect(page.getByTestId('alloc-bar-legend')).toContainText('Global Equities');

    // Create, edit, and delete a custom asset class via Card 02 "+ Add Asset Class" button
    await page.getByTestId('alloc-add-class-btn').click();
    await expect(page.getByTestId('asset-class-modal')).toBeVisible();
    await page.getByTestId('asset-class-name-input').fill('Custom Gold');
    await page.getByTestId('asset-class-target-input').fill('5');
    await page.getByTestId('asset-class-submit-btn').click();
    await expect(page.getByTestId('asset-class-modal')).toHaveCount(0);
    const customRow = page.locator('.alloc-class-row', { hasText: 'Custom Gold' });
    await expect(customRow).toBeVisible();
    // Edit & Delete buttons must be visible at rest (no hover required) with "Del" label
    await expect(customRow.locator('[data-edit-class]')).toBeVisible();
    await expect(customRow.locator('[data-delete-class]')).toBeVisible();
    await expect(customRow.locator('[data-delete-class]')).toHaveText('Del');
    await customRow.locator('[data-delete-class]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(customRow).toHaveCount(0);

    // Count GetAssetAllocation RPCs while typing into New Cash input -> must be 0!
    let allocRpcCount = 0;
    page.on('request', (req) => {
      if (req.url().includes('/api/GetAssetAllocation')) allocRpcCount += 1;
    });

    const cashInput = page.locator('#alloc-new-cash-input');
    await expect(cashInput).toBeVisible();
    await cashInput.fill('99999999999999999999');
    await expect(cashInput).toHaveClass(/input-invalid/);
    await cashInput.fill('2000');
    await expect(cashInput).not.toHaveClass(/input-invalid/);
    await expect(page.getByTestId('allocation-view')).toContainText('INVEST CASH');
    expect(allocRpcCount).toBe(0);

    // Reload: Analytics must remember the Asset Allocation tab directly (zero GetReport RPC!)
    let reportRpcAfterReload = 0;
    page.on('request', (req) => {
      if (req.url().includes('/api/GetReport')) reportRpcAfterReload += 1;
    });
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('allocation-view')).toBeVisible();
    expect(reportRpcAfterReload).toBe(0);
  });

  test('Analytics anchored toggle, Timeframe Picker, and Supercharged Transactions Search', async ({ page }) => {
    const vaultPath = path.join(tmpDir, 'power-search-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Power Search E2E', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const accId = accounts[0].id;
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);

    const findCat = (name) => {
      for (const g of groups) {
        for (const c of g.categories) {
          if (c.name === name) return c;
        }
      }
      throw new Error(`Category ${name} not found`);
    };

    const groceries = findCat('Groceries');
    const dining = findCat('Dining & Coffee');

    const saveTx = (date, amount, payeeName, categoryId, memo = '') =>
      rpc(baseUrl, 'SaveTransaction', {
        budgetId: budget.id,
        accountId: accId,
        date,
        amount,
        payeeName,
        categoryId,
        memo,
        cleared: 'Cleared',
        flag: '',
      });

    await saveTx('2026-01-15', 5000_000, 'Acme Payroll', 'Category/__ImmediateIncome__', 'Jan salary');
    await saveTx('2026-02-10', -120_000, 'Flor Patisserie', dining.id, 'Birthday cake');
    await saveTx('2026-03-05', -45_000, 'Uber Rides', dining.id, 'Airport trip');
    await saveTx('2026-06-20', -280_000, 'Whole Foods Market', groceries.id, 'Weekly haul');

    const analyticsErrors = [];
    page.on('pageerror', (err) => analyticsErrors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') analyticsErrors.push(msg.text());
    });

    await page.goto(baseUrl, { waitUntil: 'networkidle' });

    // 1. Analytics: defaults to All Dates, anchored far-right toggle never jumps horizontally when switching tabs
    await page.evaluate(() => localStorage.removeItem('huey_reports_period'));
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-kpi-strip')).toBeVisible();
    await expect(page.getByTestId('reports-timeframe-trigger')).toBeVisible();
    await expect(page.getByTestId('reports-timeframe-trigger')).toContainText('All Dates');
    const tabBar = page.getByTestId('reports-tab-bar');
    const cashflowTabBox = await tabBar.boundingBox();
    const tfBox = await page.getByTestId('reports-timeframe-trigger').boundingBox();
    expect(tfBox.x).toBeLessThan(cashflowTabBox.x);

    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();
    await expect(page.getByTestId('reports-timeframe-trigger')).toHaveCount(0);
    const allocTabBox = await tabBar.boundingBox();
    expect(Math.abs(allocTabBox.x - cashflowTabBox.x)).toBeLessThanOrEqual(1.5);

    // Switch back to Cash Flow & verify preset (Latest 6 Months) persists across view switch & reload
    await page.getByTestId('reports-tab-cashflow').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toBeVisible();
    await page.getByTestId('reports-timeframe-trigger').click();
    await expect(page.getByTestId('reports-tf-popover')).toBeVisible();
    await page.getByTestId('reports-tf-preset-last_6m').click();
    await page.getByTestId('reports-tf-done').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toContainText('Jan 2026 – Jun 2026');
    expect(await page.evaluate(() => localStorage.getItem('huey_reports_period'))).toBe('last_6m');

    // View switch (Budget -> Analytics) preserves chosen interval
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toContainText('Jan 2026 – Jun 2026');

    // Test Timeframe Picker custom range (Feb 2026 – Mar 2026) + persistence across view switch & full page reload
    await page.getByTestId('reports-timeframe-trigger').click();
    await expect(page.getByTestId('reports-tf-popover')).toBeVisible();
    await page.getByTestId('reports-tf-from-month').selectOption('02');
    await page.getByTestId('reports-tf-from-year').selectOption('2026');
    await page.getByTestId('reports-tf-through-month').selectOption('03');
    await page.getByTestId('reports-tf-through-year').selectOption('2026');
    await page.getByTestId('reports-tf-done').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toContainText('Feb 2026 – Mar 2026');
    await expect(page.getByTestId('reports-base-tag')).toContainText('USD BASE');

    // Reload and verify chosen Analytics timeframe persisted via huey_reports_period
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toContainText('Feb 2026 – Mar 2026');
    expect(analyticsErrors).toEqual([]);
    await page.evaluate(() => localStorage.removeItem('huey_reports_period'));

    // 2. Transactions: Timeframe Picker + Supercharged Search autocomplete, chips, negation & fuzzy search
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    const txRows = page.locator('[data-testid^="tx-row-"]');
    await expect(txRows).toHaveCount(4);

    // Timeframe Picker custom range: Feb 2026 – Mar 2026 -> only Flor Patisserie & Uber Rides
    await page.getByTestId('tx-timeframe-trigger').click();
    await expect(page.getByTestId('tx-tf-popover')).toBeVisible();
    await page.getByTestId('tx-tf-from-month').selectOption('02');
    await page.getByTestId('tx-tf-from-year').selectOption('2026');
    await page.getByTestId('tx-tf-through-month').selectOption('03');
    await page.getByTestId('tx-tf-through-year').selectOption('2026');
    await page.getByTestId('tx-tf-done').click();
    await expect(page.getByTestId('tx-timeframe-trigger')).toContainText('Feb 2026 – Mar 2026');
    await expect(txRows).toHaveCount(2);

    // Reset timeframe to All Dates
    await page.getByTestId('tx-timeframe-trigger').click();
    await page.getByTestId('tx-tf-preset-all').click();
    await page.getByTestId('tx-tf-done').click();
    await expect(page.getByTestId('tx-timeframe-trigger')).toContainText('All Dates');
    await expect(txRows).toHaveCount(4);

    // Search autocomplete dropdown + Payee chip via keyboard (ArrowDown + Enter)
    const searchInput = page.getByTestId('tx-search-input');
    await searchInput.click();
    await expect(page.getByTestId('tx-search-dropdown')).toBeVisible();
    await searchInput.fill('Flor');
    await expect(page.getByTestId('tx-search-dropdown')).toContainText('Payee: Flor Patisserie');
    await searchInput.press('ArrowDown');
    await searchInput.press('Enter');
    await expect(page.getByTestId('tx-search-chip-0')).toContainText('Flor Patisserie');
    await expect(txRows).toHaveCount(1);
    await expect(txRows.first()).toContainText('Flor Patisserie');

    // Clear search button
    await page.getByTestId('tx-search-clear-btn').click();
    await expect(page.getByTestId('tx-search-chip-0')).toHaveCount(0);
    await expect(txRows).toHaveCount(4);

    // Outflow operator chip (outflow:>100 -> Flor Patisserie $120 & Whole Foods Market $280)
    await searchInput.click();
    await searchInput.fill('outflow:>100');
    await searchInput.press('ArrowDown');
    await searchInput.press('Enter');
    await expect(page.getByTestId('tx-search-chip-0')).toContainText('Outflow:');
    await expect(txRows).toHaveCount(2);

    // Negation alongside chip (-payee:Flor -> only Whole Foods Market)
    await searchInput.fill('-payee:Flor');
    await searchInput.press('Enter');
    await expect(txRows).toHaveCount(1);
    await expect(txRows.first()).toContainText('Whole Foods Market');

    // Clear and test fuzzy free-text search ("flr pat" -> Flor Patisserie)
    await page.getByTestId('tx-search-clear-btn').click();
    await expect(txRows).toHaveCount(4);
    await searchInput.fill('flr pat');
    await searchInput.press('Enter');
    await expect(txRows).toHaveCount(1);
    await expect(txRows.first()).toContainText('Flor Patisserie');
  });

  test('Theme System switches between Zürich, Nostalgia, Midnight, and Forest via Settings and persists across reload', async ({ page }) => {
    const vaultPath = path.join(tmpDir, 'theme-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    await rpc(baseUrl, 'CreateBudget', 'Theme E2E', 'USD', true);

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'swiss');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_swiss.png');
    // Sidebar theme switcher must be removed; Settings sprocket button lives in sidebar footer
    await expect(page.getByTestId('sidebar-theme-switcher')).toHaveCount(0);
    await expect(page.locator('.sidebar-footer [data-testid="nav-vault"]')).toBeVisible();

    // Open Settings via sidebar footer sprocket icon button
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-appearance-card')).toBeVisible();
    await expect(page.getByTestId('vault-view').locator('.view-title')).toHaveText('Settings');
    await expect(page.getByTestId('theme-card-swiss')).toContainText('Zürich');

    // Switch through Classic -> Midnight -> Forest -> Zürich via Settings Appearance cards
    await page.getByTestId('theme-card-classic').click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'classic');
    await expect(page.getByTestId('theme-card-classic')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_classic.png');

    await page.getByTestId('theme-card-midnight').click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'midnight');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_midnight.png');
    const darkBg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
    expect(darkBg).toBe('rgb(14, 17, 22)');

    // Persist Midnight across reload (zero-flash head boot script + matching mascot)
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'midnight');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_midnight.png');

    await expect(page.getByTestId('theme-card-mascot-forest')).toHaveAttribute('src', 'assets/huey_forest.png');
    await page.getByTestId('theme-card-forest').click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'forest');
    await expect(page.getByTestId('theme-card-forest')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_forest.png');

    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'forest');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_forest.png');

    await expect(page.getByTestId('theme-card-mascot-silicon_valley')).toHaveAttribute('src', 'assets/huey_silicon_valley.png');
    await page.getByTestId('theme-card-silicon_valley').click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'silicon_valley');
    await expect(page.getByTestId('theme-card-silicon_valley')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_silicon_valley.png');
    const svBg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
    expect(svBg).toBe('rgb(250, 247, 242)');

    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'silicon_valley');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_silicon_valley.png');

    await page.getByTestId('theme-card-swiss').click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'swiss');
    await expect(page.getByTestId('sidebar-mascot')).toHaveAttribute('src', 'assets/huey_swiss.png');
  });

  test('Bulk Transactions, Custom Payee Autocomplete, Payee Manager, and Starlark Event Automations', async ({ page }) => {
    const vaultPath = path.join(tmpDir, 'power-ops-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Power Ops E2E', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const accId = accounts[0].id;
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);

    const findCat = (name) => {
      for (const g of groups) {
        for (const c of g.categories) {
          if (c.name === name) return c;
        }
      }
      throw new Error(`Category ${name} not found`);
    };

    const groceries = findCat('Groceries');
    const dining = findCat('Dining & Coffee');

    const tx1 = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id, accountId: accId, date: '2026-04-01', amount: -25_000,
      payeeName: 'Corner Mart', categoryId: dining.id, memo: 'snack', cleared: 'Uncleared', flag: '',
    });
    const tx2 = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id, accountId: accId, date: '2026-04-02', amount: -40_000,
      payeeName: 'Corner Mart Inc', categoryId: dining.id, memo: 'drinks', cleared: 'Uncleared', flag: '',
    });
    const tx3 = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id, accountId: accId, date: '2026-04-03', amount: -15_000,
      payeeName: 'Temp Delete Me', categoryId: dining.id, memo: 'temp', cleared: 'Uncleared', flag: '',
    });

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();

    // 1. Custom theme-aware Payee Autocomplete in Quick Add (no native datalist)
    await page.getByTestId('add-tx-inline-btn').click();
    const qaPayee = page.getByTestId('qa-payee-input');
    await qaPayee.click();
    await expect(page.getByTestId('payee-autocomplete-menu')).toBeVisible();
    await qaPayee.fill('Corner');
    await expect(page.getByTestId('payee-autocomplete-menu')).toContainText('Corner Mart');
    await page.getByTestId('qa-cancel-btn').click();

    // 2. Multi-Select Bulk Update (Set Cleared + Set Category) & Bulk Delete
    await page.getByTestId(`tx-select-${tx1.id}`).click();
    await page.getByTestId(`tx-select-${tx2.id}`).click();
    await expect(page.getByTestId('tx-bulk-bar')).toBeVisible();
    await expect(page.getByTestId('tx-bulk-count')).toHaveText('2 selected');

    await page.getByTestId('bulk-cleared-select').selectOption('Cleared');
    await expect(page.getByTestId(`tx-cleared-${tx1.id}`)).toHaveAttribute('data-cleared-state', 'Cleared');
    await expect(page.getByTestId(`tx-cleared-${tx2.id}`)).toHaveAttribute('data-cleared-state', 'Cleared');

    await page.getByTestId(`tx-select-${tx1.id}`).click();
    await page.getByTestId(`tx-select-${tx2.id}`).click();
    await page.getByTestId('bulk-category-select').selectOption(groceries.id);
    await expect(page.getByTestId(`tx-row-${tx1.id}`)).toContainText('Groceries');
    await expect(page.getByTestId(`tx-row-${tx2.id}`)).toContainText('Groceries');

    // Bulk Delete tx3
    await page.getByTestId(`tx-select-${tx3.id}`).click();
    await page.getByTestId('bulk-delete-btn').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId(`tx-row-${tx3.id}`)).toHaveCount(0);

    // 3. Settings -> Payees Manager: Similar filter, Rename & Merge into brand-new free-text payee name
    await page.getByTestId('nav-vault').click();
    await page.getByTestId('settings-tab-payees').click();
    await expect(page.getByTestId('payees-manager')).toBeVisible();

    const payeesStats = await rpc(baseUrl, 'ListPayeesWithStats', budget.id);
    const cm1 = payeesStats.find((p) => p.name === 'Corner Mart');
    const cm2 = payeesStats.find((p) => p.name === 'Corner Mart Inc');

    // Toggle "Similar" filter -> Corner Mart & Corner Mart Inc must cluster together with SIMILAR badge
    await page.getByTestId('payees-similar-only').check();
    await expect(page.getByTestId(`payee-row-${cm1.id}`)).toBeVisible();
    await expect(page.getByTestId(`payee-row-${cm2.id}`)).toBeVisible();
    await expect(page.getByTestId(`payee-row-${cm1.id}`).getByTestId('payee-similar-badge')).toBeVisible();
    await page.getByTestId('payees-similar-only').uncheck();

    // Inline Rename Corner Mart -> Corner Market
    await page.getByTestId(`payee-rename-${cm1.id}`).click();
    await page.getByTestId(`payee-rename-input-${cm1.id}`).fill('Corner Market');
    await page.getByTestId(`payee-rename-save-${cm1.id}`).click();
    await expect(page.getByTestId(`payee-row-${cm1.id}`)).toContainText('Corner Market');

    // Verify Shift+Click range selection on Payees table in visible DOM order
    const allPayeeRows = page.locator('[data-testid="payees-table"] tbody tr.payee-mgr-row');
    const payeeRowCount = await allPayeeRows.count();
    if (payeeRowCount >= 3) {
      await allPayeeRows.nth(0).locator('input[data-select-payee]').click();
      await allPayeeRows.nth(2).click({ modifiers: ['Shift'] });
      await expect(page.getByTestId('payee-merge-bar')).toContainText('3 selected');
      await page.locator('#payee-merge-clear').click();
      await expect(page.getByTestId('payee-merge-bar')).toHaveCount(0);
    }

    // Multi-select both Corner Market & Corner Mart Inc -> verify Payee Autocomplete confirmed-selection tag pill, then Merge into "Unified Corner"
    await page.getByTestId(`payee-select-${cm1.id}`).click();
    await page.getByTestId(`payee-select-${cm2.id}`).click();
    await expect(page.getByTestId('payee-merge-bar')).toBeVisible();
    await page.getByTestId('payee-merge-target-input').click();
    await expect(page.getByTestId('payee-autocomplete-menu')).toBeVisible();
    await page.getByTestId('payee-ac-item-0').click();
    await expect(page.getByTestId('payee-autocomplete-menu')).toHaveCount(0);
    await expect(page.getByTestId('payee-ac-tag')).toBeVisible();
    await page.getByTestId('payee-ac-tag-clear').click();
    await expect(page.getByTestId('payee-ac-tag')).toHaveCount(0);
    await page.getByTestId('payee-merge-target-input').fill('Unified Corner');
    await page.getByTestId('payee-merge-submit-btn').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId(`payee-row-${cm1.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`payee-row-${cm2.id}`)).toHaveCount(0);
    await expect(page.getByTestId('payees-table')).toContainText('Unified Corner');

    // 4. Plugins -> Event Automations: Test Regex Payee Cleanup Template, Save Hook, and Verify Live Trigger
    await page.getByTestId('nav-parsers').click();
    await page.getByTestId('plugins-type-select').selectOption('automations');
    await expect(page.getByTestId('automations-view')).toBeVisible();

    await page.getByTestId('hook-template-payee').click();
    await page.getByTestId('hook-test-btn').click();
    await expect(page.getByTestId('hook-test-result')).toContainText('MATCHED');
    await expect(page.getByTestId('hook-test-result')).toContainText('Coffee Shop');

    await page.getByTestId('hook-save-btn').click();
    await expect(page.getByTestId('hooks-list-card')).toContainText('Regex Payee Cleanup');

    // Fire hook live by creating a transaction with payee "COFFEE SHOP #99"
    await page.getByTestId('nav-accounts').click();
    await page.getByTestId('add-tx-inline-btn').click();
    await page.getByTestId('qa-payee-input').fill('COFFEE SHOP #99');
    await page.getByTestId('qa-outflow-input').fill('9.99');
    await page.getByTestId('qa-save-btn').click();
    await expect(page.getByTestId('register-tbody')).toContainText('Coffee Shop');
  });

  test('Price Fetchers CRUD + Test Fetch, Holding Valuation Modes, Budget Category Cash & Real-Time Net Worth', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Portfolio Demo', 'USD', true);
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);
    const groceries = groups.flatMap((g) => g.categories || []).find((c) => /Groceries/i.test(c.name))
      || groups[0].categories[0];

    // Fund on-budget Checking + budget $500 into Groceries for Budget Category Cash test
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const checking = accounts[0];
    const now = new Date();
    const ym = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}`;
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: `${ym}-01`,
      payeeName: 'Employer',
      categoryId: '',
      memo: 'Seed cash',
      amount: 2000000, // $2,000.00
      cleared: 'Cleared',
    });
    await rpc(baseUrl, 'SetCategoryBudget', budget.id, ym, groceries.id, 500000); // $500.00

    // Create off-budget Investment Account with $10,000.00 ledger balance
    const brokerage = await rpc(
      baseUrl,
      'CreateAccount',
      budget.id,
      'Index Brokerage',
      'InvestmentAccount',
      'USD',
      false,
      10000000 // $10,000.00
    );

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // 1. Plugins -> Price Fetchers via universal custom dropdown (compact <= 5-option popover omits search box)
    await page.getByTestId('nav-parsers').click();
    await page.getByTestId('plugins-type-select-trigger').click();
    await expect(page.getByTestId('plugins-type-select-popover')).toBeVisible();
    await expect(page.getByTestId('plugins-type-select-search')).toHaveCount(0);
    await page.getByTestId('plugins-type-select-popover').locator('.huey-select-option', { hasText: 'Price Fetchers' }).click();
    await expect(page.getByTestId('plugins-type-select-popover')).toHaveCount(0);
    await expect(page.getByTestId('price-fetchers-view')).toBeVisible();
    await expect(page.getByTestId('price-fetchers-list-empty')).toBeVisible();

    await page.getByTestId('pf-template-json').click();
    await expect(page.getByTestId('pf-name-input')).toHaveValue('JSON API Price');
    // Use deterministic offline Starlark script so test never depends on external internet
    await page.getByTestId('pf-script-input').fill(
      'def fetch(ticker, params, currency):\n    m = re_search(r\'"navPrice"\\s*:\\s*([0-9]+\\.[0-9]+)\', \'{"navPrice": 123.4567}\')\n    return {"price": parse_amount(m[0]), "currency": currency or "USD"}\n'
    );
    await page.getByTestId('pf-test-btn').click();
    await expect(page.getByTestId('pf-test-result')).toContainText('QUOTE OK');
    await expect(page.getByTestId('pf-test-result')).toContainText('123.4567');

    await page.getByTestId('pf-save-btn').click();
    await expect(page.getByTestId('price-fetchers-list-card')).toContainText('JSON API Price');

    // 2. Asset Allocation: Price Plugin holding + Refresh Prices -> Real-Time Net Worth & Sidebar MV
    await page.getByTestId('nav-reports').click();
    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();

    await page.getByTestId(`alloc-add-holding-${brokerage.id}`).click();
    await expect(page.getByTestId('alloc-holding-form')).toBeVisible();
    await page.getByTestId('holding-valuation-mode').selectOption('price_plugin');
    await page.getByTestId('holding-name-input').fill('Index Fund A');
    await page.getByTestId('holding-ticker-input').fill('VTI');
    await page.getByTestId('holding-units-input').fill('100');
    await page.getByTestId('holding-save-btn').click();
    await expect(page.getByTestId('alloc-holding-form')).toHaveCount(0);
    await expect(page.getByTestId('allocation-view')).toContainText('Index Fund A');

    // Refresh Prices -> 100 * 123.4567 = $12,345.67
    await page.getByTestId('alloc-refresh-prices-btn').click();
    await expect(page.getByTestId(`alloc-account-card-${brokerage.id}`)).toContainText('123.4567');
    await expect(page.getByTestId(`alloc-account-card-${brokerage.id}`)).toContainText('12,345.67');

    // Sidebar displays Market Value (MV) for multi-position off-budget account ($10,000 cash + $12,345.67 VTI = $22,345.67)
    const sidebarAcc = page.getByTestId(`sidebar-account-${brokerage.id}`);
    await expect(sidebarAcc).toContainText('MV');
    await expect(sidebarAcc).toContainText('22,345.67');

    // Register keeps ledger balance pure while showing additive MV badge
    await sidebarAcc.click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await expect(page.getByTestId('register-market-value-badge')).toContainText('22,345.67');

    // 3. Back to Asset Allocation: Budget Category -> Cash Reserves + Per-Account Mode Toggle
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();
    await page.getByTestId('alloc-add-cat-cash-btn').click();
    await expect(page.getByTestId('alloc-holding-form')).toBeVisible();
    await page.getByTestId('holding-category-select').selectOption(groceries.id);
    await page.getByTestId('holding-save-btn').click();
    await expect(page.getByTestId('alloc-holding-form')).toHaveCount(0);
    await expect(page.getByTestId('alloc-unlinked-card')).toBeVisible();
    await expect(page.getByTestId('alloc-unlinked-card')).toContainText('500.00');

    // Toggle account mode to Ledger Remainder -> Cash
    await page.getByTestId(`alloc-account-mode-${brokerage.id}`).selectOption('ledger_remainder');
    await expect(page.getByTestId(`alloc-account-mode-${brokerage.id}`)).toHaveValue('ledger_remainder');
  });

  test('Settings Backups card creates snapshot, mutates state, restores snapshot, and verifies state reverted', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Backup Test Ledger', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const checking = accounts[0];
    const now = new Date();
    const ym = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}`;

    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: `${ym}-01`,
      payeeName: 'Initial Paycheck',
      categoryId: '',
      memo: 'Before snapshot',
      amount: 1000000, // $1,000.00
      cleared: 'Cleared',
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // 1. Settings -> General & Vault -> Backups card: create labeled manual snapshot
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-backups-card')).toBeVisible();
    await page.getByTestId('backup-label-input').fill('Before Big Spend');
    await page.getByTestId('backup-create-btn').click();
    await expect(page.getByTestId('backups-table')).toContainText('Before Big Spend');
    await expect(page.getByTestId('backups-table')).toContainText('MANUAL');

    const snapshots = await rpc(baseUrl, 'ListBackupSnapshots');
    const targetSnap = snapshots.find((s) => s.label === 'Before Big Spend');
    expect(targetSnap).toBeTruthy();

    // 2. Mutate vault state: add a -$400 expense transaction
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: `${ym}-05`,
      payeeName: 'Accidental Purchase',
      categoryId: '',
      memo: 'Should be reverted',
      amount: -400000, // -$400.00
      cleared: 'Cleared',
    });

    // Verify mutation visible in Register
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('register-tbody')).toContainText('Accidental Purchase');

    // 3. Restore snapshot from Settings -> Backups card
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId(`backup-row-${targetSnap.id}`)).toBeVisible();
    await page.getByTestId(`backup-restore-${targetSnap.id}`).click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('toast-root')).toContainText(/Restored/i);
    // Automatic pre-restore safety snapshot should also appear
    await expect(page.getByTestId('backups-table')).toContainText('AUTO');

    // 4. Verify state reverted cleanly: Accidental Purchase is gone, Initial Paycheck remains
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('register-tbody')).toContainText('Initial Paycheck');
    await expect(page.getByTestId('register-tbody')).not.toContainText('Accidental Purchase');

    // 5. Multi-select Shift+Click range selection + Bulk Delete on Backups table
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-backups-card')).toBeVisible();
    for (const lbl of ['Bulk Snap 1', 'Bulk Snap 2', 'Bulk Snap 3']) {
      await page.getByTestId('backup-label-input').fill(lbl);
      await page.getByTestId('backup-create-btn').click();
      await expect(page.getByTestId('backups-table')).toContainText(lbl);
    }
    const allSnaps = await rpc(baseUrl, 'ListBackupSnapshots');
    const bulk1 = allSnaps.find((s) => s.label === 'Bulk Snap 1');
    const bulk2 = allSnaps.find((s) => s.label === 'Bulk Snap 2');
    const bulk3 = allSnaps.find((s) => s.label === 'Bulk Snap 3');
    expect(bulk1 && bulk2 && bulk3).toBeTruthy();

    await page.getByTestId(`backup-select-${bulk3.id}`).click();
    await page.getByTestId(`backup-select-${bulk1.id}`).click({ modifiers: ['Shift'] });
    await expect(page.getByTestId(`backup-select-${bulk2.id}`)).toBeChecked();
    await expect(page.getByTestId('backup-bulk-delete-btn')).toHaveText('Delete Selected (3)');
    await page.getByTestId('backup-bulk-delete-btn').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId(`backup-row-${bulk1.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`backup-row-${bulk2.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`backup-row-${bulk3.id}`)).toHaveCount(0);
    await expect(page.getByTestId('backup-bulk-delete-btn')).toHaveCount(0);
  });

  test('Budget DnD reorders categories within master, moves across masters, reorders masters, and persists across reload', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'DnD Budget', 'USD', false);
    const mcA = await rpc(baseUrl, 'CreateMasterCategory', budget.id, 'Group Alpha');
    const mcB = await rpc(baseUrl, 'CreateMasterCategory', budget.id, 'Group Beta');
    const c1 = await rpc(baseUrl, 'CreateCategory', budget.id, mcA.id, 'Cat One');
    const c2 = await rpc(baseUrl, 'CreateCategory', budget.id, mcA.id, 'Cat Two');
    const c3 = await rpc(baseUrl, 'CreateCategory', budget.id, mcA.id, 'Cat Three');
    const b1 = await rpc(baseUrl, 'CreateCategory', budget.id, mcB.id, 'Beta One');

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('budget-view')).toBeVisible();

    // Helper: real pointer drag-and-drop between two rows (starting on the category/group name button)
    const dndRows = async (srcTestId, dstTestId, position = 'bottom') => {
      const srcEl = page.getByTestId(srcTestId).locator('.inline-name-btn').first();
      const dstEl = page.getByTestId(dstTestId);
      const srcBox = await srcEl.boundingBox();
      const dstBox = await dstEl.boundingBox();
      if (!srcBox || !dstBox) throw new Error(`Missing DnD bounding box: ${srcTestId} -> ${dstTestId}`);
      const targetY = position === 'top' ? dstBox.y + 3 : dstBox.y + dstBox.height - 3;
      await page.mouse.move(srcBox.x + srcBox.width / 2, srcBox.y + srcBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(dstBox.x + 60, targetY, { steps: 10 });
      await page.mouse.up();
      // Verify releasing after a drag never opens inline rename
      await expect(page.locator('input.inline-name-input')).toHaveCount(0);
    };

    // 1. Intra-master reorder: drag Cat One below Cat Three -> [Cat Two, Cat Three, Cat One]
    await dndRows(`category-row-${c1.id}`, `category-row-${c3.id}`, 'bottom');
    await expect(async () => {
      const ids = await page.locator(`[data-testid="master-group-${mcA.id}"] tr.cat-row`).evaluateAll(
        (rows) => rows.map((r) => r.getAttribute('data-category-id'))
      );
      expect(ids).toEqual([c2.id, c3.id, c1.id]);
    }).toPass();

    // 2. Cross-master move: drag Cat Two onto Group Beta header -> Group Beta has [Beta One, Cat Two]
    await dndRows(`category-row-${c2.id}`, `master-row-${mcB.id}`, 'bottom');
    await expect(async () => {
      const idsB = await page.locator(`[data-testid="master-group-${mcB.id}"] tr.cat-row`).evaluateAll(
        (rows) => rows.map((r) => r.getAttribute('data-category-id'))
      );
      expect(idsB).toEqual([b1.id, c2.id]);
    }).toPass();

    // 3. Master group reorder: drag Group Beta above Group Alpha -> [Group Beta, Group Alpha]
    await dndRows(`master-row-${mcB.id}`, `master-row-${mcA.id}`, 'top');
    await expect(async () => {
      const mIds = await page.locator('tbody.master-group').evaluateAll(
        (tbodies) => tbodies.map((t) => t.getAttribute('data-group-id'))
      );
      expect(mIds).toEqual([mcB.id, mcA.id]);
    }).toPass();

    // 4. Autofill toggle persistence + DnD order persistence across full page reload
    const afToggle = page.getByTestId('toggle-autofill-badges-btn');
    await expect(afToggle).toHaveAttribute('aria-pressed', 'false');
    await afToggle.click();
    await expect(afToggle).toHaveAttribute('aria-pressed', 'true');

    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await expect(page.getByTestId('toggle-autofill-badges-btn')).toHaveAttribute('aria-pressed', 'true');

    const persistedMasters = await page.locator('tbody.master-group').evaluateAll(
      (tbodies) => tbodies.map((t) => t.getAttribute('data-group-id'))
    );
    expect(persistedMasters).toEqual([mcB.id, mcA.id]);
    const persistedBetaCats = await page.locator(`[data-testid="master-group-${mcB.id}"] tr.cat-row`).evaluateAll(
      (rows) => rows.map((r) => r.getAttribute('data-category-id'))
    );
    expect(persistedBetaCats).toEqual([b1.id, c2.id]);
  });

  test('Import Duplicate Match & Merge pairs fuzzy matches in register and supports Keep Separate + Approve Merge', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Import Match Ledger', 'USD', true);
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);
    const groceries = groups.flatMap((g) => g.categories || []).find((c) => /Groceries/i.test(c.name))
      || groups[0].categories[0];
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const checking = accounts[0];

    // Seed two existing categorized Uncleared transactions
    const txKeep = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-01',
      payeeName: 'Corner Coffee',
      categoryId: groceries.id,
      memo: 'Morning latte',
      amount: -6500, // -$6.50
      cleared: 'Uncleared',
    });
    const txMerge = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-02',
      payeeName: 'Fresh Mart',
      categoryId: groceries.id,
      memo: 'Weekly groceries',
      amount: -42500, // -$42.50
      cleared: 'Uncleared',
    });

    // Save a simple CSV import parser
    const parser = await rpc(
      baseUrl,
      'SaveImportParser',
      budget.id,
      '',
      'Simple CSV',
      '',
      checking.id,
      'csv',
      [
        'def parse(content, meta):',
        '    rows = csv_parse_dicts(content)',
        '    out = []',
        '    for r in rows:',
        '        out.append({"date": r["Date"], "payee": r["Payee"], "amount": parse_amount(r["Amount"]), "cleared": "Cleared", "external_id": r["ID"]})',
        '    return out',
      ].join('\n')
    );

    // Import 2 rows with matching date + exact amount + fuzzy payee
    const csv = [
      'Date,Payee,Amount,ID',
      '2026-12-01,CORNER COFFEE ROASTERS #102,-6.50,ext-cc-1',
      '2026-12-02,FRESH MART SUPERMARKET,-42.50,ext-fm-2',
    ].join('\n');
    const b64 = Buffer.from(csv, 'utf8').toString('base64');
    await rpc(baseUrl, 'ExecuteImportParser', budget.id, parser.id, checking.id, 'stmt.csv', b64, true);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByTestId(`sidebar-account-${checking.id}`).click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();

    // Locate both imported match candidates
    const txsRes = await rpc(baseUrl, 'ListTransactions', budget.id, checking.id, '', '', 50, 0);
    const candKeep = txsRes.transactions.find((t) => t.matchedTxId === txKeep.id);
    const candMerge = txsRes.transactions.find((t) => t.matchedTxId === txMerge.id);
    expect(candKeep).toBeTruthy();
    expect(candMerge).toBeTruthy();

    // Verify paired indicator classes, Import Match badge, and action buttons render
    await expect(page.getByTestId(`tx-row-${txMerge.id}`)).toHaveClass(/tx-match-pair-top/);
    await expect(page.getByTestId(`tx-row-${candMerge.id}`)).toHaveClass(/tx-match-pair-mid/);
    await expect(page.getByTestId(`tx-match-badge-${candMerge.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-match-actions-${candMerge.id}`)).toBeVisible();

    // 1. Keep Separate on Corner Coffee pair -> both rows stay, action bar disappears
    await page.getByTestId(`tx-reject-match-${candKeep.id}`).click();
    await expect(page.getByTestId(`tx-match-actions-${candKeep.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${txKeep.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-row-${candKeep.id}`)).toBeVisible();

    // 2. Approve Merge on Fresh Mart pair -> candidate disappears, existing row keeps Groceries + becomes Cleared
    await page.getByTestId(`tx-approve-match-${candMerge.id}`).click();
    await expect(page.getByTestId(`tx-match-actions-${candMerge.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${candMerge.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${txMerge.id}`)).toContainText('Groceries');
    await expect(page.getByTestId(`tx-cleared-${txMerge.id}`)).toHaveAttribute('data-cleared-state', 'Cleared');

    // Verify universal custom dropdown on category filter:
    // (a) prefix match ("rent") outranks earlier DOM subsequence match ("Current Events") on Enter
    await rpc(baseUrl, 'CreateCategory', budget.id, groups[0].id, 'Current Events');
    await rpc(baseUrl, 'CreateCategory', budget.id, groups[0].id, 'Rent');
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId(`sidebar-account-${checking.id}`).click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();

    await page.getByTestId('tx-category-filter-trigger').click();
    await expect(page.getByTestId('tx-category-filter-popover')).toBeVisible();
    await page.getByTestId('tx-category-filter-search').fill('rent');
    await page.getByTestId('tx-category-filter-search').press('Enter');
    await expect(page.getByTestId('tx-category-filter-trigger')).toContainText('Rent');
    await page.getByTestId('clear-filters-btn').click();

    // (b) Custom select inside Timeframe Popover keeps Timeframe Popover open after selection
    await page.getByTestId('tx-timeframe-trigger').click();
    await expect(page.getByTestId('tx-tf-popover')).toBeVisible();
    await page.getByTestId('tx-tf-from-month-trigger').click();
    await expect(page.getByTestId('tx-tf-from-month-popover')).toBeVisible();
    await page.getByTestId('tx-tf-from-month-search').fill('Mar');
    await page.getByTestId('tx-tf-from-month-popover').locator('.huey-select-option', { hasText: 'Mar' }).click();
    await expect(page.getByTestId('tx-tf-popover')).toBeVisible();
    await expect(page.getByTestId('tx-tf-from-month-trigger')).toContainText('Mar');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('tx-tf-popover')).toHaveCount(0);

    // (c) Pressing Escape inside an open custom select inside a Modal closes ONLY the select popover
    await page.getByTestId('sidebar-add-account-btn').click();
    await expect(page.getByTestId('account-modal')).toBeVisible();
    await page.getByTestId('account-type-select-trigger').click();
    await expect(page.getByTestId('account-type-select-popover')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('account-type-select-popover')).toHaveCount(0);
    await expect(page.getByTestId('account-modal')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('account-modal')).toHaveCount(0);

    // Verify working balance reflects kept Corner Coffee pair (-$13.00) + merged Fresh Mart (-$42.50) = -$55.50
    await expect(page.getByTestId('register-balance')).toContainText('55.50');

    // 3. Bulk Approve Merges (N) in Register Bulk Action Bar (#430)
    const txBulkA = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-06',
      payeeName: 'Pinduouo',
      categoryId: groceries.id,
      memo: 'Order A',
      amount: -19500,
      cleared: 'Uncleared',
    });
    const txBulkB = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-07',
      payeeName: 'Mercato',
      categoryId: groceries.id,
      memo: 'Order B',
      amount: -24000,
      cleared: 'Uncleared',
    });
    const bulkCsv = [
      'Date,Payee,Amount,ID',
      '2026-12-06,WEIXIN*Panduo platform Beijing CN,-19.50,bulk-ext-a',
      '2026-12-07,PAY*Mercato Online City,-24.00,bulk-ext-b',
    ].join('\n');
    await rpc(
      baseUrl,
      'ExecuteImportParser',
      budget.id,
      parser.id,
      checking.id,
      'bulk_match.csv',
      Buffer.from(bulkCsv, 'utf8').toString('base64'),
      true
    );

    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId(`sidebar-account-${checking.id}`).click();
    const afterBulkList = await rpc(baseUrl, 'ListTransactions', budget.id, checking.id, '', '', 50, 0);
    const candA = afterBulkList.transactions.find((t) => t.matchedTxId === txBulkA.id);
    const candB = afterBulkList.transactions.find((t) => t.matchedTxId === txBulkB.id);
    expect(candA).toBeTruthy();
    expect(candB).toBeTruthy();

    // Multi-select both pending pairs via checkboxes (testing selecting target row for A and candidate row for B)
    await page.getByTestId(`tx-select-${txBulkA.id}`).check();
    await page.getByTestId(`tx-select-${candB.id}`).check();
    await expect(page.getByTestId('bulk-approve-matches-btn')).toHaveText('Approve Merges (2)');
    await expect(page.getByTestId('bulk-reject-matches-btn')).toHaveText('Keep Separate (2)');

    await page.getByTestId('bulk-approve-matches-btn').click();
    await expect(page.getByTestId(`tx-row-${candA.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${candB.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`tx-cleared-${txBulkA.id}`)).toHaveAttribute('data-cleared-state', 'Cleared');
    await expect(page.getByTestId(`tx-cleared-${txBulkB.id}`)).toHaveAttribute('data-cleared-state', 'Cleared');

    // 4. Right-Click Context Menu on multi-selected rows (#433): preserve multi-selection & bulk categorize
    await page.getByTestId(`tx-select-${txBulkA.id}`).check();
    await page.getByTestId(`tx-select-${txBulkB.id}`).check();
    await page.getByTestId(`tx-row-${txBulkA.id}`).click({ button: 'right' });
    await expect(page.getByTestId('tx-context-menu')).toBeVisible();
    await expect(page.getByTestId('tx-ctx-header')).toHaveText('2 selected transactions');

    await page.getByTestId('tx-ctx-categorize').click();
    await expect(page.getByTestId('tx-ctx-category-submenu')).toBeVisible();
    const subItems = page.locator('[data-testid="tx-ctx-category-submenu"] .tx-ctx-sub-list .tx-ctx-item');
    const subItemCount = await subItems.count();
    expect(subItemCount).toBeGreaterThan(0);
    for (let i = 0; i < Math.min(subItemCount, 6); i += 1) {
      const item = subItems.nth(i);
      const box = await item.boundingBox();
      expect(box).not.toBeNull();
      expect(box.height).toBeGreaterThanOrEqual(24);
      const flexShrink = await item.evaluate((el) => getComputedStyle(el).flexShrink);
      expect(flexShrink).toBe('0');
    }
    await page.getByTestId('tx-ctx-cat-search').fill('Rent');
    await page.getByTestId('tx-ctx-category-submenu').getByText('Rent', { exact: true }).click();
    await expect(page.getByTestId('tx-context-menu')).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${txBulkA.id}`)).toContainText('Rent');
    await expect(page.getByTestId(`tx-row-${txBulkB.id}`)).toContainText('Rent');
  });

  test('Assets Currencies & FX adds a tracked currency, shows it in Settings Base Currency, persists across reload, and deletes cleanly', async ({ page }) => {
    await rpc(baseUrl, 'CreateBudget', 'FX Currencies Ledger', 'USD', true);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // Settings has Base Currency + link directly to Assets (no duplicate FX table)
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-fx-card')).toBeVisible();
    await expect(page.getByTestId('fx-rates-table')).toHaveCount(0);
    await page.getByTestId('settings-open-assets-btn').click();
    await expect(page.getByTestId('assets-view')).toBeVisible();

    // 1. Add a new cash currency (THB) in Assets and record manual FX rate 0.0295
    await page.getByTestId('assets-new-btn').click();
    await expect(page.getByTestId('asset-editor-modal')).toBeVisible();
    await page.getByTestId('asset-code-input').fill('THB');
    await page.getByTestId('asset-kind-select').selectOption('cash');
    await page.getByTestId('asset-name-input').fill('Thai Baht');
    await page.getByTestId('asset-save-btn').click();
    await expect(page.getByTestId('asset-row-THB')).toBeVisible();

    await page.getByTestId('asset-row-THB').click();
    await expect(page.getByTestId('asset-detail-modal')).toBeVisible();
    await page.getByTestId('asset-price-val-input').fill('0.0295');
    await page.getByTestId('asset-price-save-btn').click();
    await expect(page.getByTestId('asset-row-THB')).toContainText('USD 0.0295');

    // 2. Verify THB appears in Settings Base Currency dropdown and persists across reload
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('base-currency-select').locator('option[value="THB"]')).toHaveCount(1);
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-assets').click();
    await expect(page.getByTestId('asset-row-THB')).toContainText('USD 0.0295');

    // 3. Delete unused THB cash asset cleanly
    await page.getByTestId('asset-row-THB').click();
    await expect(page.getByTestId('asset-detail-modal')).toBeVisible();
    await page.getByTestId('asset-detail-delete-btn').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('asset-row-THB')).toHaveCount(0);
  });

  test('Little Huey Mascot Animations: eye overlay, pointer tracking, password privacy, and celebration hop', async ({ page }) => {
    await rpc(baseUrl, 'CreateBudget', 'Huey Anim Ledger', 'USD', true);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // 1. Sidebar mascot is wrapped with exact-aligned SVG eye overlay
    const sidebarWrap = page.locator('.huey-mascot-wrap.huey-variant-sidebar');
    await expect(sidebarWrap).toBeVisible();
    await expect(sidebarWrap.locator('svg.huey-eye-overlay')).toHaveCount(1);
    await expect(sidebarWrap.locator('.huey-eye-cover')).toHaveCount(2);
    await expect(sidebarWrap.locator('.huey-eye-pupil')).toHaveCount(2);
    await expect(sidebarWrap.locator('.huey-eyes-closed path')).toHaveCount(2);

    // 2. Pointer movement updates pupil CSS vars smoothly within natural clamped radius
    await page.mouse.move(1100, 650);
    await expect(async () => {
      const vars = await sidebarWrap.evaluate((el) => ({
        x: parseFloat(el.style.getPropertyValue('--huey-eye-x') || '0'),
        y: parseFloat(el.style.getPropertyValue('--huey-eye-y') || '0'),
      }));
      expect(vars.x).toBeGreaterThan(0.2);
      expect(vars.y).toBeGreaterThan(0.1);
      expect(Math.hypot(vars.x, vars.y)).toBeLessThanOrEqual(2.15);
    }).toPass();

    // 2b. Clicking Huey triggers gentle double head-pat + happy closed arcs + unclipped floating heart
    await sidebarWrap.click();
    await expect(sidebarWrap).toHaveClass(/huey-pat/);
    await expect(sidebarWrap).toHaveClass(/huey-pat-happy/);
    const heart = page.locator('.huey-pat-heart').first();
    await expect(heart).toBeVisible();
    const heartBox = await heart.boundingBox();
    expect(heartBox).not.toBeNull();
    expect(heartBox.y).toBeGreaterThanOrEqual(0);
    await expect(sidebarWrap).not.toHaveClass(/huey-pat/, { timeout: 2000 });

    // 3. Settings password input activates privacy mode on Sidebar AND all 5 Theme Card Hueys; blur deactivates it
    await page.getByTestId('nav-vault').click();
    const themeCardWraps = page.locator('.huey-mascot-wrap.huey-variant-theme-card');
    await expect(themeCardWraps).toHaveCount(5);
    await expect(themeCardWraps.locator('svg.huey-eye-overlay')).toHaveCount(5);
    const curPw = page.locator('input[type="password"]').first();
    await expect(curPw).toBeVisible();
    await curPw.focus();
    await expect(sidebarWrap).toHaveClass(/huey-privacy/);
    await expect(themeCardWraps.first()).toHaveClass(/huey-privacy/);
    await curPw.blur();
    await expect(sidebarWrap).not.toHaveClass(/huey-privacy/);
    await expect(themeCardWraps.first()).not.toHaveClass(/huey-privacy/);

    // 4. Micro-celebration hop triggers .huey-hop and cleans up automatically
    await page.evaluate(() => window.triggerHueyHop());
    await expect(sidebarWrap).toHaveClass(/huey-hop/);
    await expect(sidebarWrap).not.toHaveClass(/huey-hop/, { timeout: 2000 });

    // 5. Splash screen mascot has idle breathing + privacy reaction with SHOW/HIDE toggle
    await page.getByTestId('sidebar-lock-btn').click();
    const splashWrap = page.locator('.huey-mascot-wrap.huey-variant-splash');
    await expect(splashWrap).toBeVisible();
    await expect(splashWrap).toHaveClass(/huey-mascot-breathe/);
    await expect(splashWrap.locator('svg.huey-eye-overlay')).toHaveCount(1);

    const splashPw = page.locator('#splash-root .password-input-wrap input').first();
    await expect(splashPw).toBeVisible();
    await splashPw.focus();
    await expect(splashWrap).toHaveClass(/huey-privacy/);

    // Toggling SHOW opens Huey's eyes; toggling HIDE closes them again
    const showBtn = splashPw.locator('xpath=following-sibling::button[contains(@class, "pw-toggle-btn")]');
    await expect(showBtn).toBeVisible();
    await showBtn.click();
    await splashPw.focus();
    await expect(splashWrap).not.toHaveClass(/huey-privacy/);
    await showBtn.click();
    await splashPw.focus();
    await expect(splashWrap).toHaveClass(/huey-privacy/);
  });

  test('Account Register utilizes full viewport width, resizable persisted columns, inline full-row editing, and payee autocomplete outside-click dismissal', async ({ page }) => {
    // Re-unlock vault via Splash after previous test locked it
    await page.setViewportSize({ width: 1600, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    const splashPw = page.locator('#splash-root .password-input-wrap input').first();
    if (await splashPw.isVisible()) {
      await splashPw.fill('e2e-pass-2026');
      await page.getByTestId('unlock-vault-btn').click();
    }
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // Seed a clean budget + transaction for inline full-row editing checks
    const budget = await rpc(baseUrl, 'CreateBudget', 'Inline Edit Ledger', 'USD', true);
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);
    const groceries = groups.flatMap((g) => g.categories || []).find((c) => /Groceries/i.test(c.name))
      || groups[0].categories[0];
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const checking = accounts[0];
    const tx = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-02',
      payeeName: 'Harbor Coffee',
      categoryId: groceries.id,
      memo: 'Initial memo',
      amount: -8500,
      cleared: 'Uncleared',
    });

    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('register-table')).toBeVisible();

    // 1. Verify full-width utilization (exceeds old 1240px cap at 1600px viewport)
    const pageBox = await page.getByTestId('accounts-view').boundingBox();
    expect(pageBox).not.toBeNull();
    expect(pageBox.width).toBeGreaterThan(1240);

    // 2. Drag Payee column resize handle +90px and verify width increases & persists across reload
    const payeeTh = page.locator('.register-table thead th[data-col-key="payee"]');
    const payeeHandle = page.getByTestId('col-resize-payee');
    await expect(payeeHandle).toBeVisible();

    const beforeBox = await payeeTh.boundingBox();
    const handleBox = await payeeHandle.boundingBox();
    expect(beforeBox).not.toBeNull();
    expect(handleBox).not.toBeNull();

    await page.mouse.move(handleBox.x + handleBox.width / 2, handleBox.y + handleBox.height / 2);
    await page.mouse.down();
    await page.mouse.move(handleBox.x + handleBox.width / 2 + 90, handleBox.y + handleBox.height / 2, { steps: 8 });

    // Full-height guideline is visible (real painted background, table-height) strictly while dragging
    const guide = page.getByTestId('col-resize-guide');
    await expect(guide).toBeVisible();
    const guideInfo = await guide.evaluate((el) => {
      const cs = getComputedStyle(el);
      const tbl = document.querySelector('.register-table').getBoundingClientRect();
      return { bg: cs.backgroundColor, h: el.getBoundingClientRect().height, tableH: tbl.height };
    });
    expect(guideInfo.bg).not.toBe('rgba(0, 0, 0, 0)');
    expect(Math.abs(guideInfo.h - guideInfo.tableH)).toBeLessThanOrEqual(2);

    await page.mouse.up();
    await expect(page.getByTestId('col-resize-guide')).toHaveCount(0);

    const afterBox = await payeeTh.boundingBox();
    expect(afterBox.width).toBeGreaterThan(beforeBox.width + 60);

    const savedBeforeReload = await page.evaluate(() => localStorage.getItem('huey_register_col_widths'));
    expect(savedBeforeReload).toContain('"payee":');

    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('register-table')).toBeVisible();
    await expect(async () => {
      const reloadedBox = await page.locator('.register-table thead th[data-col-key="payee"]').boundingBox();
      expect(reloadedBox).not.toBeNull();
      expect(Math.abs(reloadedBox.width - afterBox.width)).toBeLessThanOrEqual(4);
    }).toPass();

    // 3. Double-click resize handle resets all custom widths
    await page.getByTestId('col-resize-payee').dblclick();
    const savedAfterReset = await page.evaluate(() => localStorage.getItem('huey_register_col_widths'));
    expect(savedAfterReset).toBeNull();
    const resetBox = await page.locator('.register-table thead th[data-col-key="payee"]').boundingBox();
    expect(Math.abs(resetBox.width - beforeBox.width)).toBeLessThanOrEqual(4);

    // 4. Direct Inline Full-Row Editing + Payee Autocomplete outside-click dismissal
    const row = page.getByTestId(`tx-row-${tx.id}`);
    await expect(row).toBeVisible();
    await row.locator('td.col-payee').click();
    const payeeInput = page.getByTestId('ie-payee');
    await expect(payeeInput).toBeFocused();
    await expect(page.getByTestId('payee-autocomplete-menu')).toBeVisible();

    // Clicking outside payee input & menu dismisses .payee-ac-menu immediately
    await page.getByTestId('accounts-view').click({ position: { x: 20, y: 12 } });
    await expect(page.getByTestId('payee-autocomplete-menu')).toHaveCount(0);

    // Edit memo & amount inline, press Enter to save
    await page.getByTestId('ie-memo').fill('Inline edited memo');
    await page.getByTestId('ie-amount').fill('-14.25');
    await page.getByTestId('ie-amount').press('Enter');

    await expect(page.getByTestId('ie-save-btn')).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toContainText('Inline edited memo');
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toContainText('14.25');

    // Click memo cell -> auto-focuses #ie-memo -> Escape cancels cleanly
    await page.getByTestId(`tx-row-${tx.id}`).locator('td.col-memo').click();
    await expect(page.getByTestId('ie-memo')).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('ie-memo')).toHaveCount(0);

    // 5. "This needs a category" pill + 1-click quick-filter toggle + click-pill-to-assign inline
    const txUncat = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-03',
      payeeName: 'Mystery Corner Store',
      categoryId: '',
      memo: 'Needs cat check',
      amount: -21000,
      cleared: 'Uncleared',
    });

    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId(`tx-needs-cat-pill-${txUncat.id}`)).toBeVisible();
    await expect(page.getByTestId('needs-cat-banner')).toContainText('1 transaction needs a category');

    // Toggle quick-filter [Show] -> only uncategorized row shown; toggle again -> both shown
    await page.getByTestId('needs-cat-filter-btn').click();
    await expect(page.getByTestId('needs-cat-filter-btn')).toContainText('Showing · Clear');
    await expect(page.getByTestId(`tx-row-${txUncat.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toHaveCount(0);
    await page.getByTestId('needs-cat-filter-btn').click();
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toBeVisible();

    // Click "This needs a category" pill -> opens inline edit focused on CATEGORY -> assign & save
    await page.getByTestId(`tx-needs-cat-pill-${txUncat.id}`).click();
    await expect(page.getByTestId('ie-category-trigger')).toBeFocused();
    await page.getByTestId('ie-category').selectOption(groceries.id);
    await page.getByTestId('ie-save-btn').click();
    await expect(page.getByTestId(`tx-needs-cat-pill-${txUncat.id}`)).toHaveCount(0);
    await expect(page.getByTestId('needs-cat-banner')).toHaveCount(0);

    // 6. Transfer Payee Autocomplete + On-Budget<->On-Budget vs On-Budget<->Off-Budget Category Rules (#372)
    await rpc(baseUrl, 'CreateAccount', budget.id, 'Savings Vault', 'Savings', 'USD', true, 0);
    await rpc(baseUrl, 'CreateAccount', budget.id, 'Brokerage Tracking', 'InvestmentAccount', 'USD', false, 0);
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId(`sidebar-account-${checking.id}`).click();
    await expect(page.getByTestId(`tx-row-${txUncat.id}`)).toBeVisible();

    // (a) Typing account name in inline PAYEE filters "Transfer : Savings Vault" with ⇄
    await page.getByTestId(`tx-row-${txUncat.id}`).locator('td.col-payee').click();
    await page.getByTestId('ie-payee').fill('savings');
    const transferOpt = page.getByTestId('payee-autocomplete-menu').getByText('Transfer : Savings Vault');
    await expect(transferOpt).toBeVisible();
    await transferOpt.dispatchEvent('mousedown');

    // (b) On-Budget <-> On-Budget transfer disables CATEGORY and never shows "This needs a category"
    await expect(page.getByTestId('ie-category')).toBeDisabled();
    await page.getByTestId('ie-save-btn').click();
    await expect(page.getByTestId(`tx-row-${txUncat.id}`)).toContainText('Savings Vault');
    await expect(page.getByTestId(`tx-needs-cat-pill-${txUncat.id}`)).toHaveCount(0);
    await expect(page.getByTestId('needs-cat-banner')).toHaveCount(0);

    // (c) On-Budget <-> Off-Budget transfer keeps CATEGORY enabled, restores category options, and shows "This needs a category" when uncategorized
    await page.getByTestId(`tx-row-${txUncat.id}`).locator('td.col-payee').click();
    await page.getByTestId('ie-payee').fill('brokerage');
    const offTransferOpt = page.getByTestId('payee-autocomplete-menu').getByText('Transfer : Brokerage Tracking');
    await expect(offTransferOpt).toBeVisible();
    await offTransferOpt.dispatchEvent('mousedown');
    await expect(page.getByTestId('ie-category')).toBeEnabled();
    await page.getByTestId('ie-category-trigger').click();
    await expect(page.getByTestId('ie-category-popover')).toContainText('Groceries');
    await page.keyboard.press('Escape');
    await page.getByTestId('ie-save-btn').click();
    await expect(page.getByTestId(`tx-needs-cat-pill-${txUncat.id}`)).toBeVisible();
    await expect(page.getByTestId('needs-cat-banner')).toContainText('1 transaction needs a category');

    // 7. Keyboard-first Enter column stepping & Tab/Shift+Tab navigation (#385)
    // (a) Brand-new Payee + Enter -> CATEGORY -> Enter -> MEMO -> Enter -> AMOUNT -> Enter saves!
    await page.getByTestId(`tx-row-${tx.id}`).locator('td.col-payee').click();
    await expect(page.getByTestId('ie-payee')).toBeFocused();
    await page.getByTestId('ie-payee').fill('Fresh Bakery');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('payee-autocomplete-menu')).toHaveCount(0);
    await expect(page.getByTestId('ie-category-trigger')).toBeFocused();

    await page.keyboard.press('Enter');
    await expect(page.getByTestId('ie-memo')).toBeFocused();
    await page.getByTestId('ie-memo').fill('Sourdough loaf');

    await page.keyboard.press('Enter');
    await expect(page.getByTestId('ie-amount')).toBeFocused();
    await page.getByTestId('ie-amount').fill('-9.50');

    // Shift+Tab back to MEMO -> CATEGORY -> PAYEE, then Tab forward back to AMOUNT and Enter to save
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByTestId('ie-memo')).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByTestId('ie-category-trigger')).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByTestId('ie-payee')).toBeFocused();

    await page.keyboard.press('Tab');
    await expect(page.getByTestId('ie-category-trigger')).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('ie-memo')).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('ie-amount')).toBeFocused();

    await page.keyboard.press('Enter');
    await expect(page.getByTestId('ie-save-btn')).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toContainText('Fresh Bakery');
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toContainText('Sourdough loaf');
    await expect(page.getByTestId(`tx-row-${tx.id}`)).toContainText('9.50');

    // (b) Skipping disabled CATEGORY on On-Budget <-> On-Budget transfer via Tab / Shift+Tab
    await page.getByTestId(`tx-row-${tx.id}`).locator('td.col-payee').click();
    await page.getByTestId('ie-payee').fill('savings');
    await page.getByTestId('payee-autocomplete-menu').getByText('Transfer : Savings Vault').dispatchEvent('mousedown');
    await expect(page.getByTestId('ie-category')).toBeDisabled();
    const iePayeeTagSlot = page.getByTestId(`tx-row-${tx.id}`).getByTestId('payee-ac-tag-slot');
    await iePayeeTagSlot.focus();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('ie-memo')).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(iePayeeTagSlot).toBeFocused();
    await page.keyboard.press('Escape');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('ie-save-btn')).toHaveCount(0);

    // (c) Auto-fill CATEGORY from most recent same-account transaction when selecting an existing Payee (#386)
    await page.getByTestId(`tx-needs-cat-pill-${txUncat.id}`).click();
    await page.getByTestId('ie-payee').focus();
    await page.getByTestId('ie-payee').fill('Fresh Bakery');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('ie-category-trigger')).toBeFocused();
    await expect(page.getByTestId('ie-category')).toHaveValue(groceries.id);
    await page.keyboard.press('Escape');
  });

  test('Account Reconciliation locks Cleared rows, creates Balance Adjustment with category on deviation, and guards Reconciled padlock unlock', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Reconcile E2E Ledger', 'USD', true);
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);
    const groceries = groups.flatMap((g) => g.categories || []).find((c) => /Groceries/i.test(c.name))
      || groups[0].categories[0];
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const checking = accounts[0];

    const txCleared = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-01',
      payeeName: 'City Grocer',
      categoryId: groceries.id,
      memo: 'Weekly shop',
      amount: -50000, // -$50.00
      cleared: 'Cleared',
    });
    const txUncleared = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-12-02',
      payeeName: 'Pending Cafe',
      categoryId: groceries.id,
      memo: 'Still pending',
      amount: -10000, // -$10.00
      cleared: 'Uncleared',
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await page.getByTestId(`sidebar-account-${checking.id}`).click();
    await expect(page.getByTestId('reconcile-account-btn')).toBeVisible();

    // 1. Exact-match reconciliation: locks Cleared tx to Reconciled, leaves Uncleared untouched
    await page.getByTestId('reconcile-account-btn').click();
    await expect(page.getByTestId('reconcile-modal')).toBeVisible();
    await expect(page.getByTestId('reconcile-submit-btn')).toHaveText('Finish Reconciliation');
    await expect(page.getByTestId('reconcile-adj-box')).toBeHidden();
    await page.getByTestId('reconcile-submit-btn').click();
    await expect(page.getByTestId('reconcile-modal')).toHaveCount(0);

    await expect(page.getByTestId(`tx-cleared-${txCleared.id}`)).toHaveAttribute('data-cleared-state', 'Reconciled');
    await expect(page.getByTestId(`tx-cleared-${txUncleared.id}`)).toHaveAttribute('data-cleared-state', 'Uncleared');

    // 2. Padlock unlock confirmation guard (#392): Cancel keeps Reconciled, Continue unlocks
    await page.getByTestId(`tx-cleared-${txCleared.id}`).click();
    await expect(page.getByTestId('confirm-modal')).toContainText('Modify Reconciled Transaction?');
    await page.getByTestId('confirm-cancel-btn').click();
    await expect(page.getByTestId(`tx-cleared-${txCleared.id}`)).toHaveAttribute('data-cleared-state', 'Reconciled');

    // 3. Deviation reconciliation: statement balance -$45.00 (+$5.00 adjustment) creates Reconciliation Balance Adjustment
    await page.getByTestId('reconcile-account-btn').click();
    await expect(page.getByTestId('reconcile-modal')).toBeVisible();
    await page.getByTestId('reconcile-balance-input').fill('-45.00');
    await expect(page.getByTestId('reconcile-adj-box')).toBeVisible();
    await expect(page.getByTestId('reconcile-submit-btn')).toHaveText('Create Adjustment & Reconcile');
    await page.getByTestId('reconcile-category-select').selectOption(groceries.id);
    await page.getByTestId('reconcile-submit-btn').click();
    await expect(page.getByTestId('reconcile-modal')).toHaveCount(0);

    // Verify Reconciliation Balance Adjustment row exists, is Reconciled, and cleared balance updated to -$45.00
    await expect(page.getByTestId('register-tbody')).toContainText('Reconciliation Balance Adjustment');
    await expect(page.getByTestId('register-cleared-balance')).toContainText('45.00');
  });

  test('Preview-First Statement Import disables Import before preview and supports Shift+Click selective row import', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Selective Import Ledger', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    const checking = accounts[0];

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('parsers-view')).toBeVisible();

    // 1. Import button must be disabled before preview
    await expect(page.getByTestId('parser-import-btn')).toBeDisabled();

    // Load Generic CSV template & fill name + 5 sample rows
    await page.getByTestId('parser-tpl-csv').click();
    await page.getByTestId('parser-name-input').fill('Selective CSV Parser');
    const csvSample = [
      'Date,Description,Amount,Memo',
      '2026-12-01,Alpha Bakery,-11.00,Row 1',
      '2026-12-02,Beta Grocer,-22.00,Row 2',
      '2026-12-03,Gamma Books,-33.00,Row 3',
      '2026-12-04,Delta Transit,-44.00,Row 4',
      '2026-12-05,Epsilon Hardware,-55.00,Row 5',
    ].join('\n');
    await page.getByTestId('parser-raw-input').fill(csvSample);

    // Still disabled before Preview Parse
    await expect(page.getByTestId('parser-import-btn')).toBeDisabled();

    // 2. Run Preview Parse -> 5 rows populate, no '#' serial header, & button reads "Import All (5)"
    await page.getByTestId('parser-preview-btn').click();
    await expect(page.getByTestId('parser-preview-count')).toHaveText('5');
    const previewHeaders = await page.locator('.parser-preview-table thead th').allInnerTexts();
    expect(previewHeaders.map((h) => h.trim())).not.toContain('#');
    await expect(page.getByTestId('parser-import-btn')).toBeEnabled();
    await expect(page.getByTestId('parser-import-btn')).toHaveText('Import All (5)');

    // 3. Click row 0, then Shift+Click row 2 -> selects range [0, 1, 2] -> "Import Selected (3)"
    await page.getByTestId('parser-preview-row-0').click();
    await page.getByTestId('parser-preview-row-2').click({ modifiers: ['Shift'] });
    await expect(page.getByTestId('parser-import-btn')).toHaveText('Import Selected (3)');
    await expect(page.getByTestId('parser-clear-selection-btn')).toBeVisible();

    // 4. Click Import Selected (3) -> imports ONLY those 3 rows & clears preview immediately
    await page.getByTestId('parser-import-btn').click();
    await expect(page.getByTestId('parser-import-result')).toContainText('Imported 3 transactions');
    await expect(page.locator('.parser-preview-wrap')).toHaveCount(0);

    // Verify Account Register contains Alpha, Beta, Gamma and NOT Delta or Epsilon
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('register-tbody')).toContainText('Alpha Bakery');
    await expect(page.getByTestId('register-tbody')).toContainText('Beta Grocer');
    await expect(page.getByTestId('register-tbody')).toContainText('Gamma Books');
    await expect(page.getByTestId('register-tbody')).not.toContainText('Delta Transit');
    await expect(page.getByTestId('register-tbody')).not.toContainText('Epsilon Hardware');

    // 5. Account Register Clickable Column Sorting (▲ / ▼) (#418)
    await page.getByTestId('sort-col-payee').click();
    await expect(page.getByTestId('sort-col-payee')).toHaveAttribute('aria-sort', 'ascending');
    const payeesAsc = await page.locator('.register-table tbody tr.tx-row .payee-cell-text').allInnerTexts();
    expect(payeesAsc.indexOf('Alpha Bakery')).toBeGreaterThanOrEqual(0);
    expect(payeesAsc.indexOf('Alpha Bakery')).toBeLessThan(payeesAsc.indexOf('Beta Grocer'));
    expect(payeesAsc.indexOf('Beta Grocer')).toBeLessThan(payeesAsc.indexOf('Gamma Books'));

    await page.getByTestId('sort-col-payee').click();
    await expect(page.getByTestId('sort-col-payee')).toHaveAttribute('aria-sort', 'descending');
    const payeesDesc = await page.locator('.register-table tbody tr.tx-row .payee-cell-text').allInnerTexts();
    expect(payeesDesc.indexOf('Gamma Books')).toBeGreaterThanOrEqual(0);
    expect(payeesDesc.indexOf('Gamma Books')).toBeLessThan(payeesDesc.indexOf('Beta Grocer'));
    expect(payeesDesc.indexOf('Beta Grocer')).toBeLessThan(payeesDesc.indexOf('Alpha Bakery'));

    // 6. Plugin Drag-and-Drop Reorder & A–Z / Z–A Sort Persistence (#417)
    const allBudgets = await rpc(baseUrl, 'ListBudgets');
    const activeBudgetId = allBudgets[0].id;
    const sampleScript = 'def parse(c, m):\n    return []\n';
    await rpc(baseUrl, 'SaveImportParser', activeBudgetId, '', 'Alpha Parser', '', '', 'csv', sampleScript);
    await rpc(baseUrl, 'SaveImportParser', activeBudgetId, '', 'Zebra Parser', '', '', 'csv', sampleScript);
    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('parser-sort-btn')).toBeEnabled();

    // Sort Z–A (first click toggles asc -> desc) and verify order persists across reload
    await page.getByTestId('parser-sort-btn').click();
    await expect(async () => {
      const names = await page.locator('.parsers-list-body .parser-item-name').allInnerTexts();
      const cleaned = names.map((s) => s.replace(/^⋮⋮/, '').trim());
      expect(cleaned[0]).toBe('Zebra Parser');
      expect(cleaned[cleaned.length - 1]).toBe('Alpha Parser');
    }).toPass();

    // Drag first item ("Zebra Parser") below last item ("Alpha Parser")
    const items = page.locator('.parsers-list-body [data-select-parser]');
    const itemCount = await items.count();
    const srcBox = await items.nth(0).boundingBox();
    const dstBox = await items.nth(itemCount - 1).boundingBox();
    await page.mouse.move(srcBox.x + 40, srcBox.y + srcBox.height / 2);
    await page.mouse.down();
    await page.mouse.move(dstBox.x + 40, dstBox.y + dstBox.height - 4, { steps: 10 });
    await page.mouse.up();

    await expect(async () => {
      const names = await page.locator('.parsers-list-body .parser-item-name').allInnerTexts();
      const cleaned = names.map((s) => s.replace(/^⋮⋮/, '').trim());
      expect(cleaned[cleaned.length - 1]).toBe('Zebra Parser');
    }).toPass();

    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-parsers').click();
    await expect(async () => {
      const names = await page.locator('.parsers-list-body .parser-item-name').allInnerTexts();
      const cleaned = names.map((s) => s.replace(/^⋮⋮/, '').trim());
      expect(cleaned[cleaned.length - 1]).toBe('Zebra Parser');
    }).toPass();
  });

  test('Transaction & Sub-Transaction Color Flags: single flag, bulk flag, independent sub-tx flag, and flag: search', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Flags Ledger', 'USD', true);
    const acc = await rpc(baseUrl, 'CreateAccount', budget.id, 'Checking', 'Checking', 'USD', true, 0);
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);
    const allCats = groups.flatMap((g) => g.categories || []);
    const catA = allCats[0];
    const catB = allCats[1] || allCats[0];

    const txA = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: '2026-06-05',
      amount: -25000,
      payeeName: 'Coffee Roasters',
      categoryId: catA.id,
      memo: 'Morning latte',
      cleared: 'Cleared',
    });
    const txB = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: '2026-06-04',
      amount: -40000,
      payeeName: 'City Transit',
      categoryId: catB.id,
      memo: 'Monthly pass',
      cleared: 'Uncleared',
    });
    const txSplit = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: '2026-06-03',
      amount: -100000,
      payeeName: 'Department Store',
      categoryId: 'Category/__Split__',
      memo: 'Mixed basket',
      cleared: 'Cleared',
      subTransactions: [
        { categoryId: catA.id, amount: -60000, memo: 'Groceries part' },
        { categoryId: catB.id, amount: -40000, memo: 'Household part' },
      ],
    });
    const sub1 = txSplit.subTransactions[0];
    const sub2 = txSplit.subTransactions[1];

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId(`tx-row-${txA.id}`)).toBeVisible();

    // 1. Single-row flag click opens Flag Picker Popover (does NOT open inline edit) and sets Red
    await page.getByTestId(`tx-flag-${txA.id}`).click();
    await expect(page.getByTestId('tx-flag-popover')).toBeVisible();
    await expect(page.getByTestId('ie-payee')).toHaveCount(0);
    await page.getByTestId('flag-opt-red').click();
    await expect(page.getByTestId(`tx-flag-${txA.id}`)).toHaveAttribute('data-flag', 'Red');
    await expect(page.getByTestId(`tx-flag-${txB.id}`)).toHaveAttribute('data-flag', '');

    // 2. Multi-select bulk flag change via Bulk Bar sets both txA & txB to Blue
    await page.getByTestId(`tx-select-${txA.id}`).check();
    await page.getByTestId(`tx-select-${txB.id}`).check();
    await page.getByTestId('bulk-flag-btn').click();
    await expect(page.getByTestId('tx-flag-popover')).toBeVisible();
    await page.getByTestId('flag-opt-blue').click();
    await expect(page.getByTestId(`tx-flag-${txA.id}`)).toHaveAttribute('data-flag', 'Blue');
    await expect(page.getByTestId(`tx-flag-${txB.id}`)).toHaveAttribute('data-flag', 'Blue');

    // 3. Independent sub-transaction flag: expand split row, flag sub1 Green -> parent & sub2 remain unflagged
    await page.locator(`[data-toggle-split="${txSplit.id}"]`).click();
    await expect(page.getByTestId(`sub-tx-flag-${sub1.id}`)).toBeVisible();
    await page.getByTestId(`sub-tx-flag-${sub1.id}`).click();
    await expect(page.getByTestId('tx-flag-popover')).toBeVisible();
    await page.getByTestId('flag-opt-green').click();
    await expect(page.getByTestId(`sub-tx-flag-${sub1.id}`)).toHaveAttribute('data-flag', 'Green');
    await expect(page.getByTestId(`sub-tx-flag-${sub2.id}`)).toHaveAttribute('data-flag', '');
    await expect(page.getByTestId(`tx-flag-${txSplit.id}`)).toHaveAttribute('data-flag', '');

    // 4. Search filter flag:green matches txSplit (via sub-tx flag) and hides txA/txB
    await page.getByTestId('tx-search-input').fill('flag:green');
    await page.getByTestId('tx-search-input').press('Enter');
    await expect(page.getByTestId(`tx-row-${txSplit.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-row-${txA.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${txB.id}`)).toHaveCount(0);

    // Clear search and test flag:blue -> shows txA & txB, hides txSplit
    await page.getByTestId('tx-search-clear-btn').click();
    await page.getByTestId('tx-search-input').fill('flag:blue');
    await page.getByTestId('tx-search-input').press('Enter');
    await expect(page.getByTestId(`tx-row-${txA.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-row-${txB.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-row-${txSplit.id}`)).toHaveCount(0);

    // 5. Prompt to Rename/Merge All Matching Payees when editing a transaction's Payee (#462)
    await page.getByTestId('tx-search-clear-btn').click();
    const txDup1 = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: '2026-06-06',
      amount: -12000,
      payeeName: 'OLD MART #99',
      categoryId: catA.id,
      cleared: 'Cleared',
    });
    const txDup2 = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: '2026-06-07',
      amount: -15000,
      payeeName: 'OLD MART #99',
      categoryId: catA.id,
      cleared: 'Cleared',
    });
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId(`tx-row-${txDup1.id}`)).toBeVisible();
    await expect(page.getByTestId(`tx-row-${txDup2.id}`)).toBeVisible();

    // Edit txDup1 inline and change Payee -> "Fresh Mart" -> modal prompts to update both
    await page.getByTestId(`tx-row-${txDup1.id}`).locator('td.col-payee').click();
    await expect(page.getByTestId('ie-payee')).toBeVisible();
    await page.getByTestId('ie-payee').fill('Fresh Mart');
    await page.getByTestId('ie-save-btn').click();

    await expect(page.getByTestId('bulk-payee-rename-modal')).toBeVisible();
    await expect(page.getByTestId('bulk-payee-rename-modal')).toContainText('1 other transaction');
    await expect(page.getByTestId('confirm-ok-btn')).toHaveText('Update All (2)');
    await expect(page.getByTestId('confirm-cancel-btn')).toHaveText('Only This Transaction');
    await page.getByTestId('confirm-ok-btn').click();

    await expect(page.getByTestId('bulk-payee-rename-modal')).toHaveCount(0);
    await expect(page.getByTestId(`tx-row-${txDup1.id}`)).toContainText('Fresh Mart');
    await expect(page.getByTestId(`tx-row-${txDup2.id}`)).toContainText('Fresh Mart');

    // 6. Budget-to-Budget Transfer row: blank CATEGORY cell + visible .transfer-arrow svg (#464)
    const accSav = await rpc(baseUrl, 'CreateAccount', budget.id, 'Savings', 'Savings', 'USD', true, 0);
    const txXfer = await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: '2026-06-08',
      amount: -50000,
      transferAccountId: accSav.id,
      cleared: 'Cleared',
    });
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    const xferRow = page.getByTestId(`tx-row-${txXfer.id}`);
    await expect(xferRow).toBeVisible();
    await expect(xferRow.locator('.transfer-arrow svg')).toBeVisible();
    await expect(xferRow.locator('td.col-category')).toHaveText('');

    // 7. Scheduled Transactions drawer expands upward cleanly inside the visible viewport (#463)
    await page.getByTestId('scheduled-tx-toggle-btn').click();
    const schedPanel = page.getByTestId('scheduled-tx-panel');
    await expect(schedPanel).toBeVisible();
    const schedBox = await schedPanel.boundingBox();
    const vp = page.viewportSize();
    expect(schedBox).not.toBeNull();
    expect(schedBox.y).toBeGreaterThanOrEqual(0);
    expect(schedBox.y + schedBox.height).toBeLessThanOrEqual(vp.height);

    // 8. Auto-post due scheduled transactions on vault load / reload (#470)
    const yest = new Date();
    yest.setDate(yest.getDate() - 1);
    const yesterdayISO = `${yest.getFullYear()}-${String(yest.getMonth() + 1).padStart(2, '0')}-${String(yest.getDate()).padStart(2, '0')}`;
    const savedSched = await rpc(baseUrl, 'SaveScheduledTransaction', {
      budgetId: budget.id,
      accountId: acc.id,
      date: yesterdayISO,
      frequency: 'Monthly',
      amount: -33000,
      payeeName: 'Auto Cloud Hosting',
      categoryId: catA.id,
      memo: 'Auto-posted recurring bill',
    });
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('register-tbody')).toContainText('Auto Cloud Hosting');
    const updatedScheds = await rpc(baseUrl, 'ListScheduledTransactions', budget.id, '');
    const advanced = updatedScheds.find((s) => s.id === savedSched.id);
    expect(advanced).toBeTruthy();
    expect(advanced.date > yesterdayISO).toBe(true);
  });

  test('Multi-Asset Unified Ledger (Phase 3): Assets view, 3-mode Sidebar, Add Position, Trade/Convert, Security Reconcile, Revalue to Market & Allocation Links', async ({ page }) => {
    const budget = await rpc(baseUrl, 'CreateBudget', 'Multi-Asset Portfolio', 'USD', true);
    const ibkr = await rpc(baseUrl, 'CreateAccount', budget.id, 'IBKR', 'InvestmentAccount', 'USD', false, 5000_000);
    const groups = await rpc(baseUrl, 'ListCategoryGroups', budget.id);
    const firstCat = groups.flatMap((g) => g.categories || [])[0];
    const eqClass = await rpc(baseUrl, 'SaveAssetClass', budget.id, '', 'Global Equities', '#2563EB', 8000, 0, 'variable', '');

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // 1. Assets View: verify horizontal 3-col .kpi-strip-3 layout & create new Security asset VWRA
    await page.getByTestId('nav-assets').click();
    await expect(page.getByTestId('assets-view')).toBeVisible();
    const kpiCells = page.locator('.assets-page .kpi-strip-3 .kpi-cell');
    const b0 = await kpiCells.nth(0).boundingBox();
    const b1 = await kpiCells.nth(1).boundingBox();
    const b2 = await kpiCells.nth(2).boundingBox();
    expect(Math.abs(b0.y - b1.y)).toBeLessThan(4);
    expect(Math.abs(b1.y - b2.y)).toBeLessThan(4);
    await page.getByTestId('assets-new-btn').click();
    await expect(page.getByTestId('asset-editor-modal')).toBeVisible();
    await page.getByTestId('asset-code-input').fill('VWRA');
    await page.getByTestId('asset-name-input').fill('Vanguard FTSE All-World ETF');
    await page.getByTestId('asset-precision-input').fill('4');
    await page.getByTestId('asset-class-select').selectOption(eqClass.id);
    await page.getByTestId('asset-unit-price-input').fill('125.00');
    await page.getByTestId('asset-save-btn').click();
    await expect(page.getByTestId('asset-row-VWRA')).toBeVisible();

    const assetsList = await rpc(baseUrl, 'GetAssets', budget.id);
    const vwraAsset = assetsList.find((a) => a.code === 'VWRA');
    expect(vwraAsset).toBeTruthy();

    // 2. Add VWRA position to IBKR (onBudget=true so we can test Revalue to Market!)
    await page.getByTestId(`sidebar-account-${ibkr.id}`).click();
    await expect(page.getByTestId('add-position-btn')).toBeVisible();
    await page.getByTestId('add-position-btn').click();
    await expect(page.getByTestId('add-position-modal')).toBeVisible();
    await page.getByTestId('add-pos-asset-select').selectOption(vwraAsset.id);
    await page.getByTestId('add-pos-onbudget').check();
    await page.getByTestId('add-pos-inalloc').check();
    await page.getByTestId('add-pos-qty-input').fill('0');
    await page.getByTestId('add-pos-submit-btn').click();
    await expect(page.getByTestId('asset-tag-filter')).toBeVisible();
    const pickAsset = async (code) => {
      // Idempotent: selecting an already-scoped asset (single chip) must not toggle it off.
      if (await page.getByTestId(`asset-tag-chip-${code}`).count() > 0) return;
      await page.getByTestId('asset-tag-input').click();
      await page.getByTestId(`asset-tag-option-${code}`).click();
      // The view re-renders and reopens the popover with focus once the chip lands; then dismiss it.
      await expect(page.getByTestId(`asset-tag-chip-${code}`)).toBeVisible();
      await expect(page.getByTestId('asset-tag-popover')).toBeVisible();
      await page.keyboard.press('Escape');
      await expect(page.getByTestId('asset-tag-popover')).toHaveCount(0);
    };
    await page.getByTestId('asset-tag-input').click();
    await expect(page.getByTestId('asset-tag-option-VWRA')).toBeVisible();
    await expect(page.getByTestId('asset-tag-option-USD')).toBeVisible();
    await page.keyboard.press('Escape');

    const positionsList = await rpc(baseUrl, 'GetPositions', budget.id);
    const usdPos = positionsList.find((p) => p.accountId === ibkr.id && p.assetCode === 'USD');
    const vwraPos = positionsList.find((p) => p.accountId === ibkr.id && p.assetCode === 'VWRA');
    expect(usdPos).toBeTruthy();
    expect(vwraPos).toBeTruthy();

    // 3. Sidebar 2-Mode Grouping via compact header dropdown: By Account (default) & By Asset, both scoped under Budgeted / Off-Budget + Sidebar Price Sync
    const groupOpts = await page.getByTestId('sidebar-group-select').locator('option').evaluateAll((opts) => opts.map((o) => o.value));
    expect(groupOpts).toEqual(['account', 'asset']);

    await page.getByTestId('sidebar-group-select').selectOption('account');
    await expect(page.getByTestId('sidebar-mode-account-list')).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-budget')).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-offbudget')).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-section-budget').getByTestId(`sidebar-position-${vwraPos.id}`)).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-section-offbudget').getByTestId(`sidebar-position-${usdPos.id}`)).toBeVisible();

    await page.getByTestId('sidebar-group-select').selectOption('asset');
    await expect(page.getByTestId('sidebar-mode-asset-list')).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-budget')).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-offbudget')).toBeVisible();
    await expect(page.getByTestId('sidebar-asset-group-budget-VWRA')).toBeVisible();
    await expect(page.getByTestId('sidebar-asset-group-offbudget-USD')).toBeVisible();

    await expect(page.getByTestId('sidebar-refresh-prices-btn')).toBeVisible();
    await page.getByTestId('sidebar-group-select').selectOption('account');

    // 4. Execute 2-leg Trade / Convert (IBKR · USD 1250 -> IBKR · VWRA 10 units) + RFC3339 Custom Date Picker check
    await page.getByTestId('trade-convert-btn').click();
    await expect(page.getByTestId('trade-convert-modal')).toBeVisible();
    expect(await page.evaluate(() => document.querySelectorAll('input[type="date"]').length)).toBe(0);
    const tcDateVal = await page.getByTestId('tc-date').inputValue();
    expect(tcDateVal).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    // Open calendar popover and click day 15 of displayed month -> sets strict YYYY-MM-15
    await page.getByTestId('tc-date').click();
    await expect(page.getByTestId('tc-date-popover')).toBeVisible();
    const targetDay15 = `${tcDateVal.slice(0, 7)}-15`;
    await page.getByTestId(`huey-date-day-${targetDay15}`).click();
    await expect(page.getByTestId('tc-date-popover')).toHaveCount(0);
    await expect(page.getByTestId('tc-date')).toHaveValue(targetDay15);
    await page.getByTestId('tc-date').fill(tcDateVal);
    await page.getByTestId('tc-from-pos').selectOption(usdPos.id);
    await page.getByTestId('tc-from-qty').fill('1250');
    await page.getByTestId('tc-to-pos').selectOption(vwraPos.id);
    await page.getByTestId('tc-to-qty').fill('10');
    await page.getByTestId('tc-memo').fill('Buy 10 VWRA');
    await page.getByTestId('tc-submit-btn').click();
    await expect(page.getByTestId('trade-convert-modal')).toHaveCount(0);

    // Navigate to VWRA position register and verify 10 units + non-zero VALUE + unit equation in bottom bar
    await pickAsset('VWRA');
    await expect(page.getByTestId('register-balance')).toContainText('10');
    await expect(page.getByTestId('register-tbody')).toContainText('1,250.00');
    await expect(page.getByTestId('bottom-balance-equation')).toContainText('VWRA');
    await expect(page.getByTestId('asset-tag-chip-VWRA')).toBeVisible();

    // Combined register shows .tx-asset-badge on both cash & security rows
    await page.getByTestId('asset-tag-clear').click();
    await expect(page.getByTestId('asset-tag-chip-VWRA')).toHaveCount(0);
    await expect(page.getByTestId('asset-tag-input')).toHaveAttribute('placeholder', /All assets \(2\)/);

    // All KPI rolls up non-zero base-currency market value across the account's positions (not the primary cash position's 0.00)
    const ibkrPositionsNow = (await rpc(baseUrl, 'GetPositions', budget.id)).filter((p) => p.accountId === ibkr.id);
    const ibkrTotalMinor = ibkrPositionsNow.reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0);
    const ibkrCashMinor = ibkrPositionsNow.filter((p) => p.assetKind === 'cash').reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0);
    const ibkrHoldingsMinor = ibkrPositionsNow.filter((p) => p.assetKind === 'security').reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0);
    expect(ibkrHoldingsMinor).toBeGreaterThan(0);
    const numOf = (t) => Number(String(t).replace(/[^0-9.]/g, ''));
    const allTotal = numOf(await page.getByTestId('register-balance').innerText());
    expect(allTotal).toBeGreaterThan(0);
    expect(Math.abs(allTotal - ibkrTotalMinor / 100)).toBeLessThan(0.011);
    expect(Math.abs(numOf(await page.getByTestId('register-rollup-cash').innerText()) - ibkrCashMinor / 100)).toBeLessThan(0.011);
    expect(Math.abs(numOf(await page.getByTestId('register-rollup-holdings').innerText()) - ibkrHoldingsMinor / 100)).toBeLessThan(0.011);
    await expect(page.getByTestId('bottom-balance-equation')).toContainText('HOLDINGS');

    // 2 chips (USD + VWRA) = rolled-up subset on the account scope; removing one chip scopes to the other position
    await page.getByTestId('asset-tag-input').click();
    await page.getByTestId('asset-tag-option-USD').click();
    await expect(page.getByTestId('asset-tag-chip-USD')).toBeVisible();
    await expect(page.getByTestId('asset-tag-option-VWRA')).toBeVisible();
    await page.getByTestId('asset-tag-option-VWRA').click();
    await expect(page.getByTestId('asset-tag-chip-VWRA')).toBeVisible();
    await expect(page.getByTestId('asset-tag-chip-USD')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('asset-tag-popover')).toHaveCount(0);
    await expect(page.getByTestId('register-tbody').locator('.tx-asset-badge', { hasText: 'VWRA' }).first()).toBeVisible();
    await expect(page.getByTestId('register-tbody').locator('.tx-asset-badge', { hasText: 'USD' }).first()).toBeVisible();
    expect(Math.abs(numOf(await page.getByTestId('register-balance').innerText()) - ibkrTotalMinor / 100)).toBeLessThan(0.011);
    await page.getByTestId('asset-tag-remove-USD').click();
    await expect(page.getByTestId('asset-tag-chip-USD')).toHaveCount(0);
    await expect(page.getByTestId('asset-tag-chip-VWRA')).toBeVisible();
    await expect(page.getByTestId('register-balance')).toContainText('10');
    await page.getByTestId('asset-tag-clear').click();
    await expect(page.getByTestId('asset-tag-chip-VWRA')).toHaveCount(0);
    await expect(page.locator('.register-table tbody .tx-asset-badge', { hasText: 'USD' }).first()).toBeVisible();
    await expect(page.locator('.register-table tbody .tx-asset-badge', { hasText: 'VWRA' }).first()).toBeVisible();

    // Dedicated ASSET column: badges live in td.col-asset, DATE stays strictly YYYY-MM-DD, header/cell column counts match
    await expect(page.getByTestId('sort-col-asset')).toBeVisible();
    expect(await page.locator('.register-table tbody td.col-date .tx-asset-badge').count()).toBe(0);
    const dateCellTexts = await page.locator('.register-table tbody tr.tx-row td.col-date').allInnerTexts();
    expect(dateCellTexts.length).toBeGreaterThan(0);
    for (const t of dateCellTexts) expect(t.trim()).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    const colCounts = await page.evaluate(() => {
      const headCols = document.querySelectorAll('.register-table thead tr th').length;
      const rowCols = Array.from(document.querySelectorAll('.register-table tbody tr.tx-row')).map((r) => r.children.length);
      return { headCols, rowCols };
    });
    for (const n of colCounts.rowCols) expect(n).toBe(colCounts.headCols);

    // Edit Memo inline on the no-fee "Buy 10 VWRA" cash leg -> both legs & balances remain intact (#530)
    const cashTradeRow = page
      .locator('.register-table tbody tr.tx-row', { hasText: 'Buy 10 VWRA' })
      .filter({ has: page.locator('.tx-asset-badge', { hasText: 'USD' }) })
      .first();
    await expect(cashTradeRow).toBeVisible();
    await cashTradeRow.locator('td.col-memo').click();
    await expect(page.getByTestId('ie-memo')).toBeVisible();
    expect(await page.evaluate(() => document.querySelectorAll('input[type="date"]').length)).toBe(0);
    expect(await page.getByTestId('ie-date').inputValue()).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    await page.getByTestId('ie-memo').fill('Buy 10 VWRA (checked)');
    await page.getByTestId('ie-save-btn').click();
    await expect(page.getByTestId('register-tbody')).toContainText('Buy 10 VWRA (checked)');

    // Verify Quick-Add & Scheduled modal have zero native input[type="date"] and strict YYYY-MM-DD
    await page.getByTestId('add-tx-inline-btn').click();
    await expect(page.getByTestId('qa-date-input')).toBeVisible();
    expect(await page.evaluate(() => document.querySelectorAll('input[type="date"]').length)).toBe(0);
    expect(await page.getByTestId('qa-date-input').inputValue()).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    await page.getByTestId('qa-cancel-btn').click();

    await page.getByTestId('scheduled-tx-toggle-btn').click();
    await page.getByTestId('add-scheduled-btn').click();
    await expect(page.getByTestId('sched-date-input')).toBeVisible();
    expect(await page.evaluate(() => document.querySelectorAll('input[type="date"]').length)).toBe(0);
    expect(await page.getByTestId('sched-date-input').inputValue()).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    await page.locator('[data-modal-close]').first().click();
    await page.getByTestId('scheduled-tx-toggle-btn').click();

    await pickAsset('VWRA');
    await expect(page.getByTestId('register-balance')).toContainText('10');

    // 5. Per-position Reconcile on VWRA security position
    await page.getByTestId('reconcile-account-btn').click();
    await expect(page.getByTestId('reconcile-position-modal')).toBeVisible();
    await page.getByTestId('rec-pos-qty').fill('10');
    await page.getByTestId('rec-pos-submit-btn').click();
    await expect(page.getByTestId('reconcile-position-modal')).toHaveCount(0);

    // 6. Revalue to Market on on_budget VWRA position after price rises to 135.00
    const todayLocalISO = (() => {
      const d = new Date();
      return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
    })();
    await rpc(baseUrl, 'UpsertAssetPrice', budget.id, vwraAsset.id, todayLocalISO, 135_000_000, 0, 'USD');
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('sidebar-group-select').selectOption('account');
    await page.getByTestId(`sidebar-position-${vwraPos.id}`).click();
    await expect(page.getByTestId('revalue-market-btn')).toBeVisible();
    await page.getByTestId('revalue-market-btn').click();
    await expect(page.getByTestId('revalue-market-modal')).toBeVisible();
    await page.getByTestId('revalue-submit-btn').click();
    await expect(page.getByTestId('revalue-market-modal')).toHaveCount(0);

    // Edit Memo in place on the Revalue to Market row (no modal) -> shares & book value stay intact!
    const revalRow = page.locator('tr.tx-sec-row', { hasText: 'Mark-to-market revaluation' }).first();
    await expect(revalRow).toBeVisible();
    await revalRow.locator('td.col-memo').click();
    await expect(page.getByTestId('security-tx-modal')).toHaveCount(0);
    await expect(page.getByTestId('sec-ie-memo')).toBeVisible();
    await expect(page.getByTestId('sec-ie-units')).toBeDisabled();
    await page.getByTestId('sec-ie-memo').fill('Verified MTM note');
    await page.getByTestId('sec-ie-memo').press('Enter');
    await expect(page.getByTestId('sec-ie-memo')).toHaveCount(0);
    await expect(page.getByTestId('register-tbody')).toContainText('Verified MTM note');
    await expect(page.getByTestId('register-balance')).toContainText('10');

    // Contextual pen icon: on a position it opens Edit Asset (not Edit Account); update note and verify persistence
    await expect(page.getByTestId('edit-position-btn')).toHaveCount(0);
    await expect(page.getByTestId('edit-account-btn')).toHaveAttribute('aria-label', 'Edit Asset');
    await page.getByTestId('edit-account-btn').click();
    await expect(page.getByTestId('edit-position-modal')).toBeVisible();
    await expect(page.getByTestId('edit-position-modal')).toContainText('Edit Asset');
    await expect(page.getByTestId('edit-pos-delete-btn')).toHaveText('Delete Asset');
    await expect(page.getByTestId('edit-pos-on-budget')).toBeChecked();
    await page.getByTestId('edit-pos-note').fill('Core global equity');
    await page.getByTestId('edit-pos-save-btn').click();
    await expect(page.getByTestId('edit-position-modal')).toHaveCount(0);
    const posAfterEdit = (await rpc(baseUrl, 'GetPositions', budget.id)).find((p) => p.id === vwraPos.id);
    expect(posAfterEdit.note).toBe('Core global equity');
    await page.getByTestId('edit-account-btn').click();
    await expect(page.getByTestId('edit-pos-note')).toHaveValue('Core global equity');
    // Delete confirmation is gated on typing the asset code
    await page.getByTestId('edit-pos-delete-btn').click();
    await expect(page.getByTestId('edit-pos-delete-confirm-btn')).toBeDisabled();
    await page.getByTestId('edit-pos-delete-input').fill('vwr');
    await expect(page.getByTestId('edit-pos-delete-confirm-btn')).toBeDisabled();
    await page.locator('[data-modal-cancel]').first().click();
    await expect(page.getByTestId('edit-position-modal')).toHaveCount(0);

    // In-place Security Register row edit: add a standalone row via modal, then edit UNITS/VALUE/MEMO directly in the <tr>
    await page.getByTestId('add-tx-inline-btn').click();
    await expect(page.getByTestId('security-tx-modal')).toBeVisible();
    await page.getByTestId('stx-units').fill('2');
    await page.getByTestId('stx-price').fill('100');
    await page.getByTestId('stx-memo').fill('Inline edit target');
    await page.getByTestId('stx-submit-btn').click();
    await expect(page.getByTestId('security-tx-modal')).toHaveCount(0);
    const inlineRow = page.locator('tr.tx-sec-row', { hasText: 'Inline edit target' }).first();
    await expect(inlineRow).toBeVisible();
    await inlineRow.locator('td[data-sec-col="units"]').click();
    await expect(page.getByTestId('security-tx-modal')).toHaveCount(0);
    await expect(page.getByTestId('sec-ie-units')).toBeVisible();
    expect(await page.evaluate(() => document.querySelectorAll('input[type="date"]').length)).toBe(0);
    await expect(page.getByTestId('sec-ie-value')).toHaveValue('200.00');
    await page.getByTestId('sec-ie-units').fill('3');
    await expect(page.getByTestId('sec-ie-value')).toHaveValue('300.00');
    await page.getByTestId('sec-ie-memo').fill('Inline edited');
    await page.getByTestId('sec-ie-memo').press('Enter');
    await expect(page.getByTestId('sec-ie-units')).toHaveCount(0);
    await expect(page.getByTestId('register-tbody')).toContainText('Inline edited');
    await expect(page.getByTestId('register-balance')).toContainText('13');
    // Esc cancels without saving
    await page.locator('tr.tx-sec-row', { hasText: 'Inline edited' }).first().locator('td.col-memo').click();
    await page.getByTestId('sec-ie-memo').fill('Should not persist');
    await page.getByTestId('sec-ie-memo').press('Escape');
    await expect(page.getByTestId('sec-ie-memo')).toHaveCount(0);
    await expect(page.getByTestId('register-tbody')).not.toContainText('Should not persist');

    // Reconcile on a multi-position account (All view) routes through ReconcilePosition with an ASSET TO RECONCILE selector
    await page.getByTestId('asset-tag-clear').click();
    await expect(page.getByTestId('asset-tag-chip-VWRA')).toHaveCount(0);
    await page.getByTestId('reconcile-account-btn').click();
    await expect(page.getByTestId('reconcile-position-modal')).toBeVisible();
    await expect(page.getByTestId('reconcile-modal')).toHaveCount(0);
    const recOpts = await page.getByTestId('rec-pos-asset').locator('option').evaluateAll((os) => os.map((o) => o.textContent.trim()));
    expect(recOpts.length).toBe(2);
    expect(recOpts.some((t) => t.startsWith('USD'))).toBe(true);
    expect(recOpts.some((t) => t.startsWith('VWRA'))).toBe(true);
    await page.getByTestId('rec-pos-asset').selectOption({ value: usdPos.id });
    await expect(page.getByTestId('rec-pos-cleared')).toContainText('USD');
    await page.getByTestId('rec-pos-asset').selectOption({ value: vwraPos.id });
    await expect(page.getByTestId('rec-pos-cleared')).toContainText('VWRA');
    await page.getByTestId('rec-pos-submit-btn').click();
    await expect(page.getByTestId('reconcile-position-modal')).toHaveCount(0);
    await expect(page.getByTestId('rec-pos-error')).toHaveCount(0);

    // Verify Sidebar NET WORTH matches Assets TOTAL MARKET VALUE to the exact cent with on_budget VWRA
    await page.getByTestId('nav-assets').click();
    const assetsTotalText = (await page.getByTestId('assets-total-value').innerText()).trim();
    const sidebarNWText = (await page.getByTestId('sidebar-net-worth').innerText()).trim();
    expect(sidebarNWText).toBe(assetsTotalText);

    // Verify .assets-table column alignment invariant (th/td padding & textAlign match + >=12px VALUE->SOURCE gap)
    const tableMetrics = await page.evaluate(() => {
      const firstRow = document.querySelector('.assets-table tbody tr.asset-catalog-row');
      const table = firstRow?.closest('table');
      if (!table || !firstRow) return null;
      const ths = Array.from(table.querySelectorAll('thead th'));
      const tds = Array.from(firstRow.querySelectorAll('td'));
      const cols = ths.map((th, i) => {
        const td = tds[i];
        const thS = getComputedStyle(th);
        const tdS = getComputedStyle(td);
        return {
          i,
          thPL: thS.paddingLeft,
          tdPL: tdS.paddingLeft,
          thPR: thS.paddingRight,
          tdPR: tdS.paddingRight,
          thAlign: thS.textAlign,
          tdAlign: tdS.textAlign,
        };
      });
      const valEl = tds[5]?.querySelector('strong') || tds[5];
      const srcEl = tds[6]?.querySelector('.swiss-tag') || tds[6];
      const gapPx = (srcEl.getBoundingClientRect().left) - (valEl.getBoundingClientRect().right);
      return { cols, gapPx };
    });
    expect(tableMetrics).toBeTruthy();
    for (const c of tableMetrics.cols) {
      expect(c.tdPL).toBe(c.thPL);
      expect(c.tdPR).toBe(c.thPR);
      expect(c.tdAlign).toBe(c.thAlign);
    }
    expect(tableMetrics.gapPx).toBeGreaterThanOrEqual(12);

    // Verify Assets Price Snapshot modal uses RFC3339 custom date picker (0 native input[type="date"])
    await page.getByTestId('asset-row-VWRA').click();
    await expect(page.getByTestId('asset-price-date-input')).toBeVisible();
    expect(await page.evaluate(() => document.querySelectorAll('input[type="date"]').length)).toBe(0);
    expect(await page.getByTestId('asset-price-date-input').inputValue()).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    await page.locator('[data-modal-close]').first().click();

    // Verify Arbitrary Custom Asset Types (#553): create "Real Estate" directly in Assets, assign new asset, filter by it
    await page.getByTestId('assets-new-type-btn').click();
    await expect(page.getByTestId('asset-type-modal')).toBeVisible();
    await page.getByTestId('asset-type-name-input').fill('Real Estate');
    await page.getByTestId('asset-type-save-btn').click();
    await expect(page.getByTestId('asset-type-modal')).toHaveCount(0);
    await expect(page.getByTestId('assets-group-real-estate')).toBeVisible();

    await page.getByTestId('assets-new-btn').click();
    await expect(page.getByTestId('asset-editor-modal')).toBeVisible();
    await page.getByTestId('asset-code-input').fill('HOME');
    await page.getByTestId('asset-name-input').fill('Primary Residence');
    const reOptVal = await page
      .getByTestId('asset-class-select')
      .locator('option')
      .evaluateAll((opts) => opts.find((o) => o.textContent.trim() === 'Real Estate')?.value || '');
    expect(reOptVal).toBeTruthy();
    await page.getByTestId('asset-class-select').selectOption(reOptVal);
    await page.getByTestId('asset-unit-price-input').fill('500000');
    await page.getByTestId('asset-save-btn').click();
    await expect(page.getByTestId('asset-editor-modal')).toHaveCount(0);
    await expect(page.getByTestId('assets-group-real-estate').getByTestId('asset-row-HOME')).toBeVisible();

    await page.getByTestId('assets-type-filter').selectOption(reOptVal);
    await expect(page.getByTestId('assets-group-real-estate')).toBeVisible();
    await expect(page.getByTestId('assets-group-cash')).toHaveCount(0);
    await page.getByTestId('assets-type-filter').selectOption('all');

    // 7. Analytics -> Allocation: toggle in_allocation & link budget category to asset class (never duplicate warnings)
    await page.getByTestId('nav-reports').click();
    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('alloc-positions-card')).toBeVisible();
    await page.getByTestId(`alloc-pos-toggle-${vwraPos.id}`).uncheck();
    await expect(page.getByTestId('alloc-positions-card')).toContainText('1 OF 3 IN ALLOCATION');
    await page.getByTestId(`alloc-pos-toggle-${vwraPos.id}`).check();
    await expect(page.getByTestId('alloc-positions-card')).toContainText('2 OF 3 IN ALLOCATION');
    await page.getByTestId('alloc-link-cat-select').selectOption(firstCat.id);
    await page.getByTestId('alloc-link-class-select').selectOption(eqClass.id);
    await page.getByTestId('alloc-link-cat-btn').click();
    await expect(page.getByTestId(`alloc-linked-cat-${firstCat.id}`)).toBeVisible();
    expect(await page.getByTestId('alloc-warnings-banner').count()).toBeLessThanOrEqual(1);

    // Restore default sidebar grouping for clean state
    await page.getByTestId('sidebar-group-select').selectOption('account');
  });

  test('Starlark CodeMirror 6 coding pad: syntax highlighting, relative line numbers, default & Vim modes, full-screen, and persistence across Plugins', async ({ page }) => {
    const errors = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    const budget = await rpc(baseUrl, 'CreateBudget', 'Coding Pad Ledger', 'USD', true);
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // Reset editor preferences to clean defaults before testing
    await page.evaluate(() => {
      localStorage.removeItem('huey_editor_vim');
      localStorage.removeItem('huey_editor_relnum');
    });

    // 1. Navigate to Plugins -> Import Parsers and verify CodeMirror coding pad + syntax highlighting
    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('parsers-view')).toBeVisible();
    await expect(page.getByTestId('starlark-coding-pad')).toBeVisible();
    await expect(page.locator('.cm-starlark-pad .cm-editor')).toBeVisible();

    // Verify syntax highlighting tokens exist (keywords def/return, strings, comments, numbers, functions)
    const kwTexts = await page.locator('.cm-starlark-pad .cm-tok-kw').allTextContents();
    expect(kwTexts).toContain('def');
    expect(kwTexts).toContain('return');
    expect(await page.locator('.cm-starlark-pad .cm-tok-str').count()).toBeGreaterThan(0);
    expect(await page.locator('.cm-starlark-pad .cm-tok-fn').count()).toBeGreaterThan(0);

    // Verify Template chip sync on Import Parsers updates both CodeMirror DOM & hidden textarea
    await page.getByTestId('parser-tpl-pdf').click();
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/PDF/i);
    await expect(page.locator('.cm-starlark-pad .cm-content')).toContainText(/PDF/i);
    await page.getByTestId('parser-tpl-csv').click();
    await expect(page.locator('.cm-starlark-pad .cm-content')).toContainText('def parse');

    // Verify absolute line numbers visible by default (1, 2, 3, ...)
    const readGutterNums = async () =>
      page.locator('.cm-starlark-pad .cm-lineNumbers .cm-gutterElement').evaluateAll((els) =>
        els
          .filter((el) => el.style.visibility !== 'hidden' && el.getBoundingClientRect().height > 0)
          .map((el) => el.textContent.trim())
          .filter((t) => /^\d+$/.test(t))
      );
    const absNums = await readGutterNums();
    expect(absNums.slice(0, 5)).toEqual(['1', '2', '3', '4', '5']);

    // Verify Event Automations & Price Fetchers tabs mount the same coding pad, syntax tokens & template chip sync
    await page.getByTestId('plugins-type-select').selectOption('automations');
    await expect(page.getByTestId('automations-view')).toBeVisible();
    await expect(page.getByTestId('starlark-coding-pad')).toBeVisible();
    const hookKws = await page.locator('.cm-starlark-pad .cm-tok-kw').allTextContents();
    expect(hookKws).toContain('def');
    expect(hookKws).toContain('return');
    expect(await page.locator('.cm-starlark-pad .cm-tok-comment').count()).toBeGreaterThan(0);
    await page.getByTestId('hook-template-memo').click();
    await expect(page.getByTestId('hook-script-input')).toHaveValue(/amount/i);
    await expect(page.locator('.cm-starlark-pad .cm-content')).toContainText(/amount/i);

    await page.getByTestId('plugins-type-select').selectOption('price-fetchers');
    await expect(page.getByTestId('price-fetchers-view')).toBeVisible();
    await expect(page.getByTestId('starlark-coding-pad')).toBeVisible();
    const pfKws = await page.locator('.cm-starlark-pad .cm-tok-kw').allTextContents();
    expect(pfKws).toContain('def');
    expect(pfKws).toContain('return');
    expect(await page.locator('.cm-starlark-pad .cm-tok-str').count()).toBeGreaterThan(0);
    await page.getByTestId('pf-template-static').click();
    await expect(page.getByTestId('pf-script-input')).toHaveValue(/def fetch\(/);
    await expect(page.locator('.cm-starlark-pad .cm-content')).toContainText('def fetch(');
    expect(await page.locator('.cm-starlark-pad .cm-tok-comment').count()).toBeGreaterThan(0);

    // Switch back to Import Parsers
    await page.getByTestId('plugins-type-select').selectOption('parsers');
    await expect(page.getByTestId('starlark-coding-pad')).toBeVisible();

    // 2. Default Mode: fill a clean 5-line script via hidden textarea sync, then test normal typing, Tab (4 spaces), Enter, Backspace
    const baseScript = [
      'def parse(content, meta):',
      '    # sample comment 42',
      '    rows = []',
      '    total = 100',
      '    return rows',
    ].join('\n');
    await page.getByTestId('parser-script-input').fill(baseScript);
    await expect(page.locator('.cm-starlark-pad .cm-tok-comment')).toContainText('# sample comment 42');
    expect(await page.locator('.cm-starlark-pad .cm-tok-num').count()).toBeGreaterThan(0);

    // Click end of line 5 in Default mode, press Enter + Tab + type + Backspace
    await page.locator('.cm-starlark-pad .cm-line').nth(4).click();
    await page.keyboard.press('End');
    await page.keyboard.press('Enter');
    await page.keyboard.press('Tab');
    await page.keyboard.type('# indX');
    await page.keyboard.press('Backspace');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/    # ind$/);

    // Reset to clean 5-line script for deterministic gutter & Vim assertions
    await page.getByTestId('parser-script-input').fill(baseScript);

    // 3. Relative Line Numbers toggle + dynamic recalculation on ArrowDown/ArrowUp + persistence across reload + toggle back
    const relBtn = page.getByTestId('editor-relnum-toggle');
    await expect(relBtn).toHaveAttribute('aria-pressed', 'false');
    await page.locator('.cm-starlark-pad .cm-line').nth(0).click();
    await relBtn.click();
    await expect(relBtn).toHaveAttribute('aria-pressed', 'true');
    await expect(async () => {
      const nums = await readGutterNums();
      // Active line 1 shows '1', lines 2..5 show '1', '2', '3', '4'
      expect(nums.slice(0, 5)).toEqual(['1', '1', '2', '3', '4']);
    }).toPass();

    // Move cursor down in Default mode -> active line becomes 2: ['1', '2', '1', '2', '3']
    await page.keyboard.press('ArrowDown');
    await expect(async () => {
      const nums = await readGutterNums();
      expect(nums.slice(0, 5)).toEqual(['1', '2', '1', '2', '3']);
    }).toPass();

    // Move cursor back up -> active line becomes 1: ['1', '1', '2', '3', '4']
    await page.keyboard.press('ArrowUp');
    await expect(async () => {
      const nums = await readGutterNums();
      expect(nums.slice(0, 5)).toEqual(['1', '1', '2', '3', '4']);
    }).toPass();

    // Reload and confirm Rel # persisted
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('editor-relnum-toggle')).toHaveAttribute('aria-pressed', 'true');

    // Toggle Rel # back off -> absolute 1, 2, 3, 4, 5
    await page.getByTestId('editor-relnum-toggle').click();
    await expect(page.getByTestId('editor-relnum-toggle')).toHaveAttribute('aria-pressed', 'false');
    await expect(async () => {
      const nums = await readGutterNums();
      expect(nums.slice(0, 5)).toEqual(['1', '2', '3', '4', '5']);
    }).toPass();

    // 4. Full-Screen Mode (Default mode: Expand -> >80% viewport -> Escape exits when Vim is OFF)
    const fsBtn = page.getByTestId('editor-fullscreen-toggle');
    await expect(fsBtn).toHaveText('Expand');
    await fsBtn.click();
    await expect(fsBtn).toHaveText('Exit');
    await expect(page.getByTestId('starlark-coding-pad')).toHaveClass(/starlark-editor-fullscreen/);
    const fsBox = await page.getByTestId('starlark-coding-pad').boundingBox();
    expect(fsBox.width).toBeGreaterThan(1440 * 0.8);
    expect(fsBox.height).toBeGreaterThan(900 * 0.8);

    // Escape exits full-screen when Vim is OFF
    await page.keyboard.press('Escape');
    await expect(fsBtn).toHaveText('Expand');
    await expect(page.getByTestId('starlark-coding-pad')).not.toHaveClass(/starlark-editor-fullscreen/);

    // 5. Vim Mode: toggle ON, persists across reload, real Vim motions (j/k/h/l/w/0/$) + dynamic Rel #, i/a/o/Escape, x, dd/u, yy/p
    const vimBtn = page.getByTestId('editor-vim-toggle');
    await expect(vimBtn).toHaveAttribute('aria-pressed', 'false');
    await expect(page.getByTestId('editor-vim-mode')).toBeHidden();
    await vimBtn.click();
    await expect(vimBtn).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('editor-vim-mode')).toBeVisible();
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('NORMAL');

    // Reload and verify Vim mode persisted
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('editor-vim-toggle')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('NORMAL');

    // Load deterministic 5-line script & enable Rel # to test j/k dynamic relative line numbers
    await page.getByTestId('parser-script-input').fill(baseScript);
    await page.getByTestId('editor-relnum-toggle').click();
    await page.locator('.cm-starlark-pad .cm-line').nth(0).click();

    // Move down twice with 'j', 'j' -> active line becomes 3: gutter should be ['2', '1', '3', '1', '2']
    await page.keyboard.press('j');
    await page.keyboard.press('j');
    await expect(async () => {
      const nums = await readGutterNums();
      expect(nums.slice(0, 5)).toEqual(['2', '1', '3', '1', '2']);
    }).toPass();

    // Move down once more to line 4 ('    total = 100') to test 0, w, l, h, x, u, $, a, i
    await page.keyboard.press('j');
    await expect(async () => {
      const nums = await readGutterNums();
      expect(nums.slice(0, 5)).toEqual(['3', '2', '1', '4', '1']);
    }).toPass();

    // '0' -> start of line, 'w' -> 'total', 'l' -> 'o', 'h' -> back to 't', 'x' deletes 't', 'u' restores it
    await page.keyboard.press('0');
    await page.keyboard.press('w');
    await page.keyboard.press('l');
    await page.keyboard.press('h');
    await page.keyboard.press('x');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/    otal = 100/);
    await page.keyboard.press('u');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/    total = 100/);

    // '$' -> end of line, 'a' -> append in INSERT mode -> type '9' -> Escape -> NORMAL
    await page.keyboard.press('$');
    await page.keyboard.press('a');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('INSERT');
    await page.keyboard.type('9');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('NORMAL');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/    total = 1009/);

    // '0' -> 'w' -> 'i' -> insert before 'total' -> type 'my_' -> Escape -> NORMAL
    await page.keyboard.press('0');
    await page.keyboard.press('w');
    await page.keyboard.press('i');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('INSERT');
    await page.keyboard.type('my_');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('NORMAL');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/    my_total = 1009/);

    // Move up twice with 'k', 'k' -> active line becomes 2: gutter should be ['1', '2', '1', '2', '3']
    await page.keyboard.press('k');
    await page.keyboard.press('k');
    await expect(async () => {
      const nums = await readGutterNums();
      expect(nums.slice(0, 5)).toEqual(['1', '2', '1', '2', '3']);
    }).toPass();

    // 'o' opens line below in INSERT mode -> type text -> Escape returns to NORMAL
    await page.keyboard.press('o');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('INSERT');
    await page.keyboard.type('# vim-added-line');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('NORMAL');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/# vim-added-line/);

    // 'dd' deletes current line, 'u' undoes it
    await page.keyboard.press('d');
    await page.keyboard.press('d');
    await expect(page.getByTestId('parser-script-input')).not.toHaveValue(/# vim-added-line/);
    await page.keyboard.press('u');
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/# vim-added-line/);

    // 'yy' + 'p' duplicates the line
    await page.keyboard.press('y');
    await page.keyboard.press('y');
    await page.keyboard.press('p');
    await expect(async () => {
      const val = await page.getByTestId('parser-script-input').inputValue();
      const matches = val.match(/# vim-added-line/g) || [];
      expect(matches.length).toBe(2);
    }).toPass();

    // 6. Full-Screen Mode with Vim ON: Escape exits INSERT to NORMAL and does NOT exit full-screen!
    await page.getByTestId('editor-fullscreen-toggle').click();
    await expect(page.getByTestId('starlark-coding-pad')).toHaveClass(/starlark-editor-fullscreen/);
    await page.keyboard.press('o');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('INSERT');
    await page.keyboard.type('# fs-edit');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('editor-vim-mode')).toHaveText('NORMAL');
    // Still in full-screen!
    await expect(page.getByTestId('starlark-coding-pad')).toHaveClass(/starlark-editor-fullscreen/);
    // :set rnu turns relative line numbers ON; :set nu turns them OFF (syncing toolbar button + gutter)
    await page.keyboard.type(':set rnu');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('editor-relnum-toggle')).toHaveAttribute('aria-pressed', 'true');
    await page.keyboard.type(':set nu');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('editor-relnum-toggle')).toHaveAttribute('aria-pressed', 'false');

    // :q exits full-screen in Vim mode
    await page.keyboard.type(':q');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('starlark-coding-pad')).not.toHaveClass(/starlark-editor-fullscreen/);

    // 7. Re-enter Full-Screen: :w saves while STAYING in full-screen, then :x saves AND exits!
    await page.getByTestId('parser-name-input').fill('Vim Edited Parser');
    await page.getByTestId('editor-fullscreen-toggle').click();
    await expect(page.getByTestId('starlark-coding-pad')).toHaveClass(/starlark-editor-fullscreen/);
    await page.keyboard.type(':w');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('toast-root')).toContainText(/Saved Starlark parser/i);
    await expect(page.getByTestId('starlark-coding-pad')).toHaveClass(/starlark-editor-fullscreen/);

    await page.keyboard.type(':x');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('starlark-coding-pad')).not.toHaveClass(/starlark-editor-fullscreen/);

    const savedParsers = await rpc(baseUrl, 'ListImportParsers', budget.id);
    const saved = savedParsers.find((p) => p.name === 'Vim Edited Parser');
    expect(saved).toBeTruthy();
    expect(saved.script).toContain('# vim-added-line');
    expect(saved.script).toContain('my_total = 1009');
    expect(saved.script).toContain('# fs-edit');

    expect(errors).toEqual([]);

    // Clean up localStorage prefs so subsequent tests start cleanly
    await page.evaluate(() => {
      localStorage.removeItem('huey_editor_vim');
      localStorage.removeItem('huey_editor_relnum');
    });
  });

  test('Asset Allocation 5-Theme Harmonization updates --alloc-palette-0 and bar colors with zero console/page errors', async ({ page }) => {
    const errors = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    const vaultPath = path.join(tmpDir, 'alloc-5theme-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Alloc 5-Theme E2E', 'USD', true);
    const acc = await rpc(baseUrl, 'CreateAccount', budget.id, 'Brokerage', 'InvestmentAccount', 'USD', false, 0);
    const initAlloc = await rpc(baseUrl, 'GetAssetAllocation', budget.id, 0);
    const eqClass = initAlloc.classes.find((c) => c.name === 'Global Equities') || initAlloc.classes[0];
    await rpc(baseUrl, 'SaveInvestmentHolding', budget.id, '', acc.id, 'VT ETF', 'VT', eqClass.id, 'USD', 25000_00, false, '', 0, 0);

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    const expectedThemes = [
      { id: 'swiss', palette0: '#18181b' },
      { id: 'classic', palette0: '#1f5f8b' },
      { id: 'midnight', palette0: '#60a5fa' },
      { id: 'forest', palette0: '#1d4d38' },
      { id: 'silicon_valley', palette0: '#1a73e8' },
    ];

    const seenBarFills = new Set();

    for (const theme of expectedThemes) {
      await page.getByTestId('nav-vault').click();
      await expect(page.getByTestId('vault-view')).toBeVisible();
      await page.getByTestId(`theme-card-${theme.id}`).click();
      await expect(page.locator('html')).toHaveAttribute('data-theme', theme.id);

      await page.getByTestId('nav-reports').click();
      await page.getByTestId('reports-tab-allocation').click();
      await expect(page.getByTestId('allocation-view')).toBeVisible();
      await expect(page.getByTestId('alloc-stacked-svg')).toBeVisible();

      const palette0 = await page.evaluate(() =>
        getComputedStyle(document.documentElement).getPropertyValue('--alloc-palette-0').trim().toLowerCase()
      );
      expect(palette0).toBe(theme.palette0);

      // Verify rendered SVG composition bar segment resolves to the harmonized theme color
      const firstSegFill = await page
        .locator('[data-testid="alloc-stacked-svg"] rect[fill]')
        .evaluateAll((rects) => {
          const fills = rects
            .filter((r) => {
              const raw = (r.getAttribute('fill') || '').trim().toLowerCase();
              return raw && raw !== 'none' && !raw.startsWith('url(') && !raw.startsWith('var(--alloc-bar-bg');
            })
            .map((r) => getComputedStyle(r).fill.trim().toLowerCase())
            .filter((f) => f && f !== 'none');
          return fills[0] || '';
        });
      expect(firstSegFill).toBeTruthy();
      seenBarFills.add(firstSegFill);
    }

    // All 5 themes must produce distinct primary bar colors
    expect(seenBarFills.size).toBe(expectedThemes.length);
    expect(errors).toEqual([]);

    // Restore default swiss theme
    await page.getByTestId('nav-vault').click();
    await page.getByTestId('theme-card-swiss').click();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'swiss');
  });

  test('Settings Vault & Ledger Rename: updates sidebar, rejects path traversal, persists across reload, and keeps vault unlocked', async ({ page }) => {
    const pageErrors = [];
    const consoleErrors = [];
    page.on('pageerror', (err) => pageErrors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });

    const origVaultPath = path.join(tmpDir, 'vault-rename-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', origVaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Original Rename Ledger', 'USD', true);
    const accounts = await rpc(baseUrl, 'ListAccounts', budget.id);
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: accounts[0].id,
      date: '2026-04-10',
      amount: -42_500,
      payeeName: 'Post-Rename Coffee',
      categoryId: '',
      memo: 'Verify readable after rename',
      cleared: 'Cleared',
      flag: '',
    });

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await expect(page.locator('.sidebar-ledger-name')).toContainText('Original Rename Ledger');

    // 1. Navigate to Settings -> Rename Ledger
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-spec-card')).toBeVisible();
    await expect(page.getByTestId('vault-info-name')).toHaveText('vault-rename-e2e.huey.db');

    await page.getByTestId('ledger-rename-input').fill('Renamed Wealth Ledger');
    await page.getByTestId('ledger-rename-btn').click();
    await expect(page.locator('.sidebar-ledger-name')).toContainText('Renamed Wealth Ledger');

    // Reload and verify renamed ledger persisted (Settings view is restored automatically)
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.locator('.sidebar-ledger-name')).toContainText('Renamed Wealth Ledger');
    await expect(page.getByTestId('vault-spec-card')).toBeVisible();
    await expect(page.getByTestId('ledger-rename-input')).toHaveValue('Renamed Wealth Ledger');

    // 2. Rename Vault File: reject path traversal ('../evil') with inline error
    await page.getByTestId('vault-rename-input').fill('../evil');
    await page.getByTestId('vault-rename-btn').click();
    await expect(page.getByTestId('vault-rename-error')).toBeVisible();
    await expect(page.getByTestId('vault-rename-error')).not.toHaveText('');
    await expect(page.getByTestId('vault-info-name')).toHaveText('vault-rename-e2e.huey.db');

    // 3. Rename Vault File: valid new name updates vault-info-name, vault-info-path, and disk files
    await page.getByTestId('vault-rename-input').fill('my-renamed-vault');
    await page.getByTestId('vault-rename-btn').click();
    await expect(page.getByTestId('vault-rename-error')).toBeHidden();
    await expect(page.getByTestId('vault-info-name')).toHaveText('my-renamed-vault.huey.db');
    await expect(page.getByTestId('vault-info-path')).toContainText('my-renamed-vault.huey.db');

    const newVaultPath = path.join(tmpDir, 'my-renamed-vault.huey.db');
    expect(fs.existsSync(newVaultPath)).toBe(true);
    expect(fs.existsSync(`${newVaultPath}.salt`)).toBe(true);
    expect(fs.existsSync(origVaultPath)).toBe(false);

    // 4. Reload and verify renamed vault persists, stays unlocked, and data remains readable
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await expect(page.getByTestId('vault-spec-card')).toBeVisible();
    await expect(page.getByTestId('vault-info-name')).toHaveText('my-renamed-vault.huey.db');
    await expect(page.getByTestId('vault-info-path')).toContainText('my-renamed-vault.huey.db');

    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await expect(page.locator('[data-testid^="tx-row-"]').first()).toContainText('Post-Rename Coffee');

    expect(pageErrors).toEqual([]);
    // Only the intentional '../evil' HTTP 400 rejection may log a network error
    const unexpectedConsoleErrors = consoleErrors.filter((e) => !/status of 400 \(Bad Request\)/.test(e));
    expect(unexpectedConsoleErrors).toEqual([]);
  });

  test('Mark Category as Savings / Investing: Budget toggle, reload persistence, and live Analytics recalculation (including split tx)', async ({ page }) => {
    const errors = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    const vaultPath = path.join(tmpDir, 'savings-cat-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Savings Analytics E2E', 'USD', false);
    const checking = await rpc(baseUrl, 'CreateAccount', budget.id, 'Main Checking', 'Checking', 'USD', true, 0);

    const mcLiving = await rpc(baseUrl, 'CreateMasterCategory', budget.id, 'Living Expenses');
    const mcWealth = await rpc(baseUrl, 'CreateMasterCategory', budget.id, 'Wealth Building');
    const groceries = await rpc(baseUrl, 'CreateCategory', budget.id, mcLiving.id, 'Groceries');
    const investments = await rpc(baseUrl, 'CreateCategory', budget.id, mcWealth.id, 'Investments / SRS');

    // Seed income ($10,000), consumption ($1,500), direct savings ($2,000), and a split tx ($500 groceries + $500 savings)
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-05-01',
      amount: 10000_000,
      payeeName: 'Employer Payroll',
      categoryId: 'Category/__ImmediateIncome__',
      memo: 'Monthly salary',
      cleared: 'Cleared',
      flag: '',
    });
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-05-05',
      amount: -1500_000,
      payeeName: 'Whole Foods',
      categoryId: groceries.id,
      memo: 'Groceries',
      cleared: 'Cleared',
      flag: '',
    });
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-05-10',
      amount: -2000_000,
      payeeName: 'Vanguard ETF',
      categoryId: investments.id,
      memo: 'Monthly ETF contribution',
      cleared: 'Cleared',
      flag: '',
    });
    await rpc(baseUrl, 'SaveTransaction', {
      budgetId: budget.id,
      accountId: checking.id,
      date: '2026-05-15',
      amount: -1000_000,
      payeeName: 'Mixed Allocation',
      categoryId: 'Category/__Split__',
      memo: 'Split groceries + SRS',
      cleared: 'Cleared',
      flag: '',
      subTransactions: [
        { categoryId: groceries.id, amount: -500_000, memo: 'Groceries split' },
        { categoryId: investments.id, amount: -500_000, memo: 'SRS top-up split' },
      ],
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // Ensure Analytics opens on Cash Flow & All Dates
    await page.evaluate(() => {
      localStorage.removeItem('huey_reports_period');
      localStorage.removeItem('huey_reports_tab');
    });

    // 1. Open Analytics -> Cash Flow & Net Worth: verify baseline includes both Groceries ($2,000) and Investments ($2,500)
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-kpi-strip')).toBeVisible();
    await expect(page.getByTestId('report-total-income')).toContainText('10,000.00');
    await expect(page.getByTestId('report-total-expense')).toContainText('4,500.00');
    await expect(page.getByTestId('report-net-savings')).toContainText('5,500.00');
    await expect(page.getByTestId('report-savings-rate')).toContainText('55.0%');

    const spendingCard = page.getByTestId('category-spending-card');
    await expect(spendingCard).toContainText('2 GROUPS');
    await expect(spendingCard).toContainText('Living Expenses');
    await expect(spendingCard).toContainText('Wealth Building');

    // 2. Switch to Budget, mark "Investments / SRS" as Savings, verify badge appears and persists across reload
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId(`category-row-${investments.id}`).hover();
    await page.getByTestId(`cat-savings-toggle-${investments.id}`).click();
    await expect(page.getByTestId(`cat-savings-badge-${investments.id}`)).toBeVisible();
    await expect(page.getByTestId(`cat-savings-badge-${investments.id}`)).toHaveText('SAVINGS');
    await expect(page.getByTestId(`cat-savings-toggle-${investments.id}`)).toHaveCount(0);

    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await expect(page.getByTestId(`cat-savings-badge-${investments.id}`)).toBeVisible();

    // 3. Switch back to Analytics: Total Expense drops by exact $2,500 (direct $2,000 + split $500), Savings Rate jumps to 80.0%,
    //    and Spending by Master Category excludes Wealth Building
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-kpi-strip')).toBeVisible();
    await expect(page.getByTestId('report-total-income')).toContainText('10,000.00');
    await expect(page.getByTestId('report-total-expense')).toContainText('2,000.00');
    await expect(page.getByTestId('report-net-savings')).toContainText('8,000.00');
    await expect(page.getByTestId('report-savings-rate')).toContainText('80.0%');
    await expect(spendingCard).toContainText('1 GROUPS');
    await expect(spendingCard).toContainText('Living Expenses');
    await expect(spendingCard).not.toContainText('Wealth Building');

    // 4. Return to Budget, click SAVINGS badge to unmark, and verify Analytics restores baseline numbers
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId(`cat-savings-badge-${investments.id}`).click();
    await expect(page.getByTestId(`cat-savings-badge-${investments.id}`)).toHaveCount(0);

    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-kpi-strip')).toBeVisible();
    await expect(page.getByTestId('report-total-expense')).toContainText('4,500.00');
    await expect(page.getByTestId('report-net-savings')).toContainText('5,500.00');
    await expect(page.getByTestId('report-savings-rate')).toContainText('55.0%');
    await expect(spendingCard).toContainText('2 GROUPS');
    await expect(spendingCard).toContainText('Living Expenses');
    await expect(spendingCard).toContainText('Wealth Building');

    expect(errors).toEqual([]);
  });

  test('Per-Vault Sidebar Expand/Hide Persistence: scope sections and multi-asset account survive page reload', async ({ page }) => {
    const errors = [];
    page.on('pageerror', (err) => errors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(msg.text());
    });

    const vaultPath = path.join(tmpDir, 'sidebar-persist-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
    const budget = await rpc(baseUrl, 'CreateBudget', 'Sidebar Persist E2E', 'USD', true);
    const brokerage = await rpc(baseUrl, 'CreateAccount', budget.id, 'Global Brokerage', 'InvestmentAccount', 'USD', false, 0);
    const initAlloc = await rpc(baseUrl, 'GetAssetAllocation', budget.id, 0);
    const eqClass = initAlloc.classes.find((c) => c.name === 'Global Equities') || initAlloc.classes[0];
    await rpc(baseUrl, 'SaveInvestmentHolding', budget.id, '', brokerage.id, 'VT ETF', 'VT', eqClass.id, 'USD', 15000_00, false, '', 0, 0);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    const budgetScopeBtn = page.getByTestId('sidebar-scope-budget');
    const offBudgetScopeBtn = page.getByTestId('sidebar-scope-offbudget');
    const budgetScopeBody = page.locator('[data-testid="sidebar-scope-section-budget"] .sidebar-scope-body');
    const offBudgetScopeBody = page.locator('[data-testid="sidebar-scope-section-offbudget"] .sidebar-scope-body');
    const multiAccGroup = page.getByTestId(`sidebar-multi-account-${brokerage.id}`);
    const multiAccChev = multiAccGroup.locator('[data-toggle-acc-group]');
    const multiAccChildren = multiAccGroup.locator('.sidebar-pos-children');

    // Initial state: Budgeted, Off-Budget, and multi-asset Brokerage are all expanded
    await expect(budgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(offBudgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(budgetScopeBody).toBeVisible();
    await expect(offBudgetScopeBody).toBeVisible();
    await expect(multiAccChev).toHaveAttribute('aria-expanded', 'true');
    await expect(multiAccChildren).toBeVisible();

    // 1. Collapse multi-asset Brokerage and Budgeted scope section
    await multiAccChev.click();
    await expect(multiAccChev).toHaveAttribute('aria-expanded', 'false');
    await expect(multiAccChildren).toHaveCount(0);

    await budgetScopeBtn.click();
    await expect(budgetScopeBtn).toHaveAttribute('aria-expanded', 'false');
    await expect(budgetScopeBody).toHaveCount(0);

    // 2. Reload and verify exact collapsed/expanded state persisted
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await expect(budgetScopeBtn).toHaveAttribute('aria-expanded', 'false');
    await expect(budgetScopeBody).toHaveCount(0);
    await expect(offBudgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(offBudgetScopeBody).toBeVisible();
    await expect(multiAccChev).toHaveAttribute('aria-expanded', 'false');
    await expect(multiAccChildren).toHaveCount(0);

    // 3. Flip state: expand Budgeted, collapse Off-Budget, reload and verify
    await budgetScopeBtn.click();
    await expect(budgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await offBudgetScopeBtn.click();
    await expect(offBudgetScopeBtn).toHaveAttribute('aria-expanded', 'false');
    await expect(offBudgetScopeBody).toHaveCount(0);

    await page.reload({ waitUntil: 'networkidle' });
    await expect(budgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(budgetScopeBody).toBeVisible();
    await expect(offBudgetScopeBtn).toHaveAttribute('aria-expanded', 'false');
    await expect(offBudgetScopeBody).toHaveCount(0);

    // 4. Re-expand Off-Budget and Brokerage, reload and verify restored
    await offBudgetScopeBtn.click();
    await expect(offBudgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(multiAccChev).toHaveAttribute('aria-expanded', 'false');
    await multiAccChev.click();
    await expect(multiAccChev).toHaveAttribute('aria-expanded', 'true');
    await expect(multiAccChildren).toBeVisible();

    await page.reload({ waitUntil: 'networkidle' });
    await expect(budgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(offBudgetScopeBtn).toHaveAttribute('aria-expanded', 'true');
    await expect(multiAccChev).toHaveAttribute('aria-expanded', 'true');
    await expect(multiAccChildren).toBeVisible();

    expect(errors).toEqual([]);
  });
});
