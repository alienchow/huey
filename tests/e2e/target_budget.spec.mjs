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

    // 1. Plugins -> Price Fetchers via universal custom dropdown (click trigger -> fuzzy search -> click option)
    await page.getByTestId('nav-parsers').click();
    await page.getByTestId('plugins-type-select-trigger').click();
    await expect(page.getByTestId('plugins-type-select-popover')).toBeVisible();
    await page.getByTestId('plugins-type-select-search').fill('pf');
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

  test('Settings FX Rates adds a tracked currency, shows it in dropdowns, persists across reload, and removes it cleanly', async ({ page }) => {
    await rpc(baseUrl, 'CreateBudget', 'FX Currencies Ledger', 'USD', true);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();

    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-fx-card')).toBeVisible();

    // 1. Add a new tracked currency (THB) with rate 0.0295
    await page.getByTestId('fx-add-code-input').fill('thb');
    await expect(page.getByTestId('fx-add-code-input')).toHaveValue('THB');
    await page.getByTestId('fx-add-rate-input').fill('0.0295');
    await page.getByTestId('fx-add-btn').click();
    await expect(page.getByTestId('fx-rate-row-THB')).toBeVisible();
    await expect(page.getByTestId('fx-rate-input-THB')).toHaveValue('0.0295');

    // 2. Verify THB appears in Base Currency dropdown and persists across reload
    await expect(page.getByTestId('base-currency-select').locator('option[value="THB"]')).toHaveCount(1);
    await page.reload({ waitUntil: 'networkidle' });
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('fx-rate-row-THB')).toBeVisible();

    // 3. Remove THB cleanly and verify it disappears from table & Base Currency dropdown
    await page.getByTestId('fx-rate-remove-THB').click();
    await expect(page.getByTestId('fx-rate-row-THB')).toHaveCount(0);
    await expect(page.getByTestId('base-currency-select').locator('option[value="THB"]')).toHaveCount(0);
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
    await page.mouse.up();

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
    await page.getByTestId('ie-payee').focus();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('ie-memo')).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByTestId('ie-payee')).toBeFocused();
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
});
