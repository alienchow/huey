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
    const vaultPath = path.join(tmpDir, 'target-e2e.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');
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
    const acc = await rpc(baseUrl, 'CreateAccount', budget.id, 'Brokerage', 'InvestmentAccount', 'USD', false, 10000_000);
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

    await page.goto(baseUrl, { waitUntil: 'networkidle' });

    // 1. Analytics: anchored far-right toggle never jumps horizontally when switching tabs
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-kpi-strip')).toBeVisible();
    await expect(page.getByTestId('reports-timeframe-trigger')).toBeVisible();
    const tabBar = page.getByTestId('reports-tab-bar');
    const cashflowTabBox = await tabBar.boundingBox();
    const tfBox = await page.getByTestId('reports-timeframe-trigger').boundingBox();
    expect(tfBox.x).toBeLessThan(cashflowTabBox.x);

    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();
    await expect(page.getByTestId('reports-timeframe-trigger')).toHaveCount(0);
    const allocTabBox = await tabBar.boundingBox();
    expect(Math.abs(allocTabBox.x - cashflowTabBox.x)).toBeLessThanOrEqual(1.5);

    // Switch back to Cash Flow & test Timeframe Picker custom range (Feb 2026 – Mar 2026)
    await page.getByTestId('reports-tab-cashflow').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toBeVisible();
    await page.getByTestId('reports-timeframe-trigger').click();
    await expect(page.getByTestId('reports-tf-popover')).toBeVisible();
    await page.getByTestId('reports-tf-from-month').selectOption('02');
    await page.getByTestId('reports-tf-from-year').selectOption('2026');
    await page.getByTestId('reports-tf-through-month').selectOption('03');
    await page.getByTestId('reports-tf-through-year').selectOption('2026');
    await page.getByTestId('reports-tf-done').click();
    await expect(page.getByTestId('reports-timeframe-trigger')).toContainText('Feb 2026 – Mar 2026');
    await expect(page.getByTestId('reports-base-tag')).toContainText('USD BASE');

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

    // Multi-select both Corner Market & Corner Mart Inc -> Merge into brand-new free-text payee "Unified Corner"
    await page.getByTestId(`payee-select-${cm1.id}`).click();
    await page.getByTestId(`payee-select-${cm2.id}`).click();
    await expect(page.getByTestId('payee-merge-bar')).toBeVisible();
    await page.getByTestId('payee-merge-target-input').fill('Unified Corner');
    await page.getByTestId('payee-merge-submit-btn').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId(`payee-row-${cm1.id}`)).toHaveCount(0);
    await expect(page.getByTestId(`payee-row-${cm2.id}`)).toHaveCount(0);
    await expect(page.getByTestId('payees-table')).toContainText('Unified Corner');

    // 4. Plugins -> Event Automations: Test 7/11 Regex Template, Save Hook, and Verify Live Trigger
    await page.getByTestId('nav-parsers').click();
    await page.getByTestId('plugins-tab-automations').click();
    await expect(page.getByTestId('automations-view')).toBeVisible();

    await page.getByTestId('hook-template-711').click();
    await page.getByTestId('hook-test-btn').click();
    await expect(page.getByTestId('hook-test-result')).toContainText('MATCHED');
    await expect(page.getByTestId('hook-test-result')).toContainText('7/11');

    await page.getByTestId('hook-save-btn').click();
    await expect(page.getByTestId('hooks-list-card')).toContainText('7/11 Regex Payee Normalizer');

    // Fire hook live by creating a transaction with payee "SEVEN ELEVENT #99"
    await page.getByTestId('nav-accounts').click();
    await page.getByTestId('add-tx-inline-btn').click();
    await page.getByTestId('qa-payee-input').fill('SEVEN ELEVENT #99');
    await page.getByTestId('qa-outflow-input').fill('9.99');
    await page.getByTestId('qa-save-btn').click();
    await expect(page.getByTestId('register-tbody')).toContainText('7/11');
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
      'Vanguard Brokerage',
      'InvestmentAccount',
      'USD',
      false,
      10000000 // $10,000.00
    );

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    // 1. Plugins -> Price Fetchers tab: CRUD + Test Fetch
    await page.getByTestId('nav-parsers').click();
    await page.getByTestId('plugins-tab-price-fetchers').click();
    await expect(page.getByTestId('price-fetchers-view')).toBeVisible();
    await expect(page.getByTestId('price-fetchers-list-empty')).toBeVisible();

    await page.getByTestId('pf-template-vanguard').click();
    await expect(page.getByTestId('pf-name-input')).toHaveValue('Vanguard Institutional Fund 7503');
    // Use deterministic offline Starlark script so test never depends on external internet
    await page.getByTestId('pf-script-input').fill(
      'def fetch(ticker, params, currency):\n    m = re_search(r\'"navPrice"\\s*:\\s*([0-9]+\\.[0-9]+)\', \'{"navPrice": 123.4567}\')\n    return {"price": parse_amount(m[0]), "currency": currency or "USD"}\n'
    );
    await page.getByTestId('pf-test-btn').click();
    await expect(page.getByTestId('pf-test-result')).toContainText('QUOTE OK');
    await expect(page.getByTestId('pf-test-result')).toContainText('123.4567');

    await page.getByTestId('pf-save-btn').click();
    await expect(page.getByTestId('price-fetchers-list-card')).toContainText('Vanguard Institutional Fund 7503');

    // 2. Asset Allocation: Price Plugin holding + Refresh Prices -> Real-Time Net Worth & Sidebar MV
    await page.getByTestId('nav-reports').click();
    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();

    await page.getByTestId(`alloc-add-holding-${brokerage.id}`).click();
    await expect(page.getByTestId('alloc-holding-form')).toBeVisible();
    await page.getByTestId('holding-valuation-mode').selectOption('price_plugin');
    await page.getByTestId('holding-name-input').fill('Vanguard Fund 7503');
    await page.getByTestId('holding-ticker-input').fill('7503');
    await page.getByTestId('holding-units-input').fill('100');
    await page.getByTestId('holding-save-btn').click();
    await expect(page.getByTestId('alloc-holding-form')).toHaveCount(0);
    await expect(page.getByTestId('allocation-view')).toContainText('Vanguard Fund 7503');

    // Refresh Prices -> 100 * 123.4567 = $12,345.67
    await page.getByTestId('alloc-refresh-prices-btn').click();
    await expect(page.getByTestId(`alloc-account-card-${brokerage.id}`)).toContainText('123.4567');
    await expect(page.getByTestId(`alloc-account-card-${brokerage.id}`)).toContainText('12,345.67');

    // Sidebar displays Market Value (MV) for Holdings-Valued off-budget account
    const sidebarAcc = page.getByTestId(`sidebar-account-${brokerage.id}`);
    await expect(sidebarAcc).toContainText('MV');
    await expect(sidebarAcc).toContainText('12,345.67');

    // Register keeps ledger balance pure while showing additive MV badge
    await sidebarAcc.click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await expect(page.getByTestId('register-market-value-badge')).toContainText('12,345.67');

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
});
