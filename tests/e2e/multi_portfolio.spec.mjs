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

async function selectCustomOption(page, selectTestId, optionText) {
  const select = page.getByTestId(selectTestId);
  const trigger = select.locator('..').locator('.huey-select-trigger');
  await trigger.click();
  const popover = page.locator('.huey-select-popover');
  await expect(popover).toBeVisible();
  await popover.locator('.huey-select-option', { hasText: optionText }).first().click();
}

test.describe('Multi-Portfolio Asset Allocation & Tax-Location Rebalancing', () => {
  let tmpDir;
  let binPath;
  let serverProc;
  let baseUrl;
  let budgetId;
  let acc401kId;
  let accTaxableId;

  test.beforeAll(async () => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'huey-multi-portfolio-e2e-'));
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

    const vaultPath = path.join(tmpDir, 'multi-portfolio.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');

    const createdBudget = await rpc(baseUrl, 'CreateBudget', 'Household', 'USD', true);
    budgetId = createdBudget.id;

    // Seed two investment accounts: 401K (tax-advantaged) and Taxable IBKR
    const acc401k = await rpc(baseUrl, 'CreateAccount', budgetId, '401K', 'investment', 'USD', false, 0);
    const accTaxable = await rpc(baseUrl, 'CreateAccount', budgetId, 'Taxable IBKR', 'investment', 'USD', false, 0);
    acc401kId = acc401k.id;
    accTaxableId = accTaxable.id;

    // Create VWRA and ETH assets
    const vwra = await rpc(baseUrl, 'SaveAsset', {
      budgetId,
      code: 'VWRA',
      name: 'Vanguard FTSE All-World',
      kind: 'security',
      quoteCurrency: 'USD',
      precision: 4,
      unitPriceMicros: 120_000_000, // $120.00
    });
    const bnd = await rpc(baseUrl, 'SaveAsset', {
      budgetId,
      code: 'BND',
      name: 'Vanguard Total Bond',
      kind: 'security',
      quoteCurrency: 'USD',
      precision: 4,
      unitPriceMicros: 75_000_000, // $75.00
    });
    const eth = await rpc(baseUrl, 'SaveAsset', {
      budgetId,
      code: 'ETH',
      name: 'Ethereum',
      kind: 'security',
      quoteCurrency: 'USD',
      precision: 8,
      unitPriceMicros: 3_000_000_000, // $3,000.00
    });

    // Create positions across both accounts so VWRA is aggregated across 401K and Taxable IBKR
    const posVwra401k = await rpc(baseUrl, 'CreatePosition', {
      budgetId,
      accountId: acc401kId,
      assetId: vwra.id,
      onBudget: false,
      inAllocation: true,
    });
    const posVwraTaxable = await rpc(baseUrl, 'CreatePosition', {
      budgetId,
      accountId: accTaxableId,
      assetId: vwra.id,
      onBudget: false,
      inAllocation: true,
    });
    const posBndTaxable = await rpc(baseUrl, 'CreatePosition', {
      budgetId,
      accountId: accTaxableId,
      assetId: bnd.id,
      onBudget: false,
      inAllocation: true,
    });
    const posEthTaxable = await rpc(baseUrl, 'CreatePosition', {
      budgetId,
      accountId: accTaxableId,
      assetId: eth.id,
      onBudget: false,
      inAllocation: true,
    });

    // Seed balances via ReconcilePosition:
    // VWRA: 100 units in 401K + 100 units in Taxable = 200 total ($24,000)
    await rpc(baseUrl, 'ReconcilePosition', {
      budgetId,
      positionId: posVwra401k.id,
      statementDate: '2026-01-15',
      statementQuantityScaled: 1_000_000, // 100.0000 (precision 4)
      createAdjustmentIfDiff: true,
      memo: 'Seed 401K VWRA',
    });
    await rpc(baseUrl, 'ReconcilePosition', {
      budgetId,
      positionId: posVwraTaxable.id,
      statementDate: '2026-01-15',
      statementQuantityScaled: 1_000_000, // 100.0000
      createAdjustmentIfDiff: true,
      memo: 'Seed Taxable VWRA',
    });
    // BND: 100 units in Taxable ($7,500)
    await rpc(baseUrl, 'ReconcilePosition', {
      budgetId,
      positionId: posBndTaxable.id,
      statementDate: '2026-01-15',
      statementQuantityScaled: 1_000_000, // 100.0000
      createAdjustmentIfDiff: true,
      memo: 'Seed Taxable BND',
    });
    // ETH: 1.25000000 units in Taxable ($3,750)
    await rpc(baseUrl, 'ReconcilePosition', {
      budgetId,
      positionId: posEthTaxable.id,
      statementDate: '2026-01-15',
      statementQuantityScaled: 125_000_000, // 1.25000000 (precision 8)
      createAdjustmentIfDiff: true,
      memo: 'Seed Taxable ETH',
    });
  });

  test.afterAll(async () => {
    if (serverProc && !serverProc.killed) {
      serverProc.kill('SIGTERM');
    }
    if (tmpDir) {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });

  test('full multi-portfolio workflow: switcher, variables, hierarchical formulas, earmark cap, tax-location priority & 4-theme check', async ({ page }) => {
    const consoleErrors = [];
    const pageErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => {
      pageErrors.push(err.message);
    });

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByTestId('nav-assets').click();
    await page.getByTestId('assets-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();

    // Verify zero legacy preset age templates exist
    await expect(page.locator('[data-testid="alloc-preset-110"]')).toHaveCount(0);
    await expect(page.locator('[data-testid="alloc-preset-100"]')).toHaveCount(0);
    await expect(page.locator('[data-testid="alloc-preset-120"]')).toHaveCount(0);

    // 1. Create "Retirement" portfolio in USD
    await page.getByTestId('alloc-new-portfolio-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toBeVisible();
    await page.getByTestId('portfolio-name-input').fill('Retirement');
    await page.getByTestId('portfolio-save-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    // 2. Add Portfolio Variables: {age} = 40, {university} = 2040
    await expect(page.getByTestId('alloc-builtin-var-current_year')).toBeVisible();
    await expect(page.getByTestId('alloc-builtin-var-current_month')).toBeVisible();
    await expect(page.getByTestId('alloc-builtin-var-current_day')).toBeVisible();

    await page.getByTestId('alloc-add-var-btn').click();
    await page.getByTestId('var-name-input').fill('age');
    await page.getByTestId('var-value-input').fill('40');
    await page.getByTestId('var-save-btn').click();
    await expect(page.getByTestId('alloc-var-chip-age')).toContainText('{age}');
    await expect(page.getByTestId('alloc-var-chip-age')).toContainText('40');

    // 3. Add Asset Classes: Equities (120 - {age} = 80%) and Bonds (blank -> Auto-split 20%)
    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('class-name-input').fill('Equities');
    await page.getByTestId('class-formula-input').fill('120 - {age}');
    await page.getByTestId('class-save-btn').click();
    await expect(page.getByTestId('alloc-targets-table')).toContainText('Equities');
    await expect(page.getByTestId('alloc-targets-table')).toContainText('80.0%');

    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('class-name-input').fill('Bonds');
    await selectCustomOption(page, 'class-kind-select', 'Fixed');
    await page.getByTestId('class-formula-input').fill('');
    await page.getByTestId('class-save-btn').click();
    await expect(page.getByTestId('alloc-targets-table')).toContainText('Bonds');
    await expect(page.getByTestId('alloc-targets-table')).toContainText('Auto');
    await expect(page.getByTestId('alloc-target-sum')).toContainText('100.0%');

    // 4. Verify Aggregated Assets table & Expandable Per-Account Breakdown for VWRA
    await expect(page.getByTestId('alloc-agg-row-VWRA')).toBeVisible();
    await expect(page.getByTestId('alloc-agg-units-VWRA')).toContainText('200');
    await page.getByTestId('alloc-expand-asset-VWRA').click();
    await expect(page.getByTestId('alloc-asset-breakdown-VWRA')).toBeVisible();
    await expect(page.getByTestId('alloc-asset-breakdown-VWRA')).toContainText('401K');
    await expect(page.getByTestId('alloc-asset-breakdown-VWRA')).toContainText('Taxable IBKR');

    // 5. Earmark 60% of VWRA into Retirement -> Equities (within-class formula: 70)
    await page.getByTestId('alloc-earmark-btn-VWRA').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await selectCustomOption(page, 'earmark-class-select', 'Equities');
    await page.getByTestId('earmark-amount-input').fill('60');
    await page.getByTestId('earmark-formula-input').fill('70');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);
    await expect(page.getByTestId('alloc-agg-unmarked-VWRA')).toContainText('40.0%');

    // Earmark 100% of ETH into Retirement -> Equities (blank -> Auto-split 30% within Equities -> 24% effective)
    await page.getByTestId('alloc-earmark-btn-ETH').click();
    await selectCustomOption(page, 'earmark-class-select', 'Equities');
    await page.getByTestId('earmark-amount-input').fill('100');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-targets-table')).toContainText('eff. 24.0%');

    // Earmark 100% of BND into Retirement -> Bonds
    await page.getByTestId('alloc-earmark-btn-BND').click();
    await selectCustomOption(page, 'earmark-class-select', 'Bonds');
    await page.getByTestId('earmark-amount-input').fill('100');
    await page.getByTestId('earmark-save-btn').click();

    // 6. Create second portfolio "Kids Education" and enforce strict 100% unmarked cap on VWRA
    await page.getByTestId('alloc-new-portfolio-btn').click();
    await page.getByTestId('portfolio-name-input').fill('Kids Education');
    await page.getByTestId('portfolio-save-btn').click();

    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('class-name-input').fill('Core Equity');
    await page.getByTestId('class-formula-input').fill('100');
    await page.getByTestId('class-save-btn').click();

    // Attempt to earmark 50% of VWRA (only 40% unmarked remains) -> must fail with inline cap validation!
    await page.getByTestId('alloc-earmark-btn-VWRA').click();
    await selectCustomOption(page, 'earmark-class-select', 'Core Equity');
    await page.getByTestId('earmark-amount-input').fill('50');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('earmark-form-error')).toBeVisible();
    await expect(page.getByTestId('earmark-form-error')).toContainText('Exceeds');

    // Now earmark valid 40% -> succeeds and unmarked becomes 0.0%
    await page.getByTestId('earmark-amount-input').fill('40');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);
    await expect(page.getByTestId('alloc-agg-unmarked-VWRA')).toContainText('0.0%');

    // 7. Switch back to "Retirement" via custom_select dropdown & configure Tax-Location Priority
    await selectCustomOption(page, 'alloc-portfolio-select', 'Retirement');
    await expect(page.getByTestId('alloc-targets-table')).toContainText('Equities');

    // Open Tax-Location Priority for Bonds (currently held in Taxable IBKR; set 401K as #1 preferred!)
    const bondsRow = page.locator('tr.alloc-class-row', { hasText: 'Bonds' });
    await bondsRow.locator('[data-edit-priority-class]').click();
    await expect(page.getByTestId('alloc-priority-modal')).toBeVisible();
    await selectCustomOption(page, 'priority-add-account-select', '401K');
    await page.getByTestId('priority-add-btn').click();
    await selectCustomOption(page, 'priority-add-account-select', 'Taxable IBKR');
    await page.getByTestId('priority-add-btn').click();
    await page.getByTestId('priority-save-btn').click();
    await expect(page.getByTestId('alloc-priority-modal')).toHaveCount(0);

    // Verify tax-location priority strip & tax-location hints / rebalancing recommendations
    await expect(bondsRow).toContainText('401K');
    await expect(page.getByTestId('alloc-tax-hints')).toBeVisible();
    await expect(page.getByTestId('alloc-tax-hints')).toContainText('BND');
    await expect(page.getByTestId('alloc-tax-hints')).toContainText('401K');

    // Enter New Cash ($5,000) and verify class + asset rebalancing recommendations render
    await page.getByTestId('alloc-new-cash-input').fill('5000');
    await expect(page.getByTestId('alloc-rebalance-plan')).toContainText('5,000.00');
    await expect(page.getByTestId('alloc-class-recommendations')).toBeVisible();
    await expect(page.getByTestId('alloc-asset-recommendations')).toBeVisible();

    // 8. 4-Theme check (swiss, classic, midnight, forest) with zero console/page errors
    for (const theme of ['swiss', 'classic', 'midnight', 'forest']) {
      await page.evaluate((t) => {
        document.documentElement.setAttribute('data-theme', t);
      }, theme);
      await expect(page.getByTestId('allocation-view')).toBeVisible();
    }

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});

test.describe('Account-Scoped Earmarking, Liability Exclusion & 5-Theme Overflow Regression', () => {
  let tmpDir;
  let binPath;
  let serverProc;
  let baseUrl;
  let budgetId;
  let hdbValueId;
  let cpfOaId;
  let ocbcSrsId;
  let hdbMortgageId;
  let creditCardId;

  test.beforeAll(async () => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'huey-acct-earmark-e2e-'));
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

    const vaultPath = path.join(tmpDir, 'acct-earmark.huey.db');
    await rpc(baseUrl, 'CreateVault', vaultPath, 'e2e-pass-2026');

    const createdBudget = await rpc(baseUrl, 'CreateBudget', 'My Huey Vault', 'SGD', true);
    budgetId = createdBudget.id;

    // 1. Seed liability accounts (MUST be excluded from Aggregated Assets & SGD total) — milliunits (1000 = 1.00)
    const cc = await rpc(baseUrl, 'CreateAccount', budgetId, 'DBS Altitude', 'CreditCard', 'SGD', true, -2_500_000); // -2,500.00 SGD
    const mortgage = await rpc(baseUrl, 'CreateAccount', budgetId, 'HDB Mortgage', 'OtherLiability', 'SGD', false, -350_000_000); // -350,000.00 SGD
    creditCardId = cc.id;
    hdbMortgageId = mortgage.id;

    // 2. Seed positive SGD accounts summing to exact 649,089.51 SGD (milliunits)
    const hdbValue = await rpc(baseUrl, 'CreateAccount', budgetId, 'HDB Value', 'OtherAsset', 'SGD', false, 500_000_000); // 500,000.00 SGD
    const cpfOa = await rpc(baseUrl, 'CreateAccount', budgetId, 'CPF Ordinary', 'OtherAsset', 'SGD', false, 100_000_000); // 100,000.00 SGD
    const ocbcSrs = await rpc(baseUrl, 'CreateAccount', budgetId, 'OCBC SRS', 'OtherAsset', 'SGD', false, 49_089_510); // 49,089.51 SGD
    hdbValueId = hdbValue.id;
    cpfOaId = cpfOa.id;
    ocbcSrsId = ocbcSrs.id;

    // 3. Seed an 18-decimal crypto asset to stress-test modal summary banner & table wrapping across all 5 themes
    const cryptoAcc = await rpc(baseUrl, 'CreateAccount', budgetId, 'Hardware Cold Storage Vault', 'investment', 'SGD', false, 0);
    const weth = await rpc(baseUrl, 'SaveAsset', {
      budgetId,
      code: 'WETH',
      name: 'Wrapped Ether High Precision',
      kind: 'security',
      quoteCurrency: 'SGD',
      precision: 18,
      unitPriceDecimal: '4250.50',
    });
    const posWeth = await rpc(baseUrl, 'CreatePosition', {
      budgetId,
      accountId: cryptoAcc.id,
      assetId: weth.id,
      onBudget: false,
      inAllocation: true,
    });
    await rpc(baseUrl, 'ReconcilePosition', {
      budgetId,
      positionId: posWeth.id,
      statementDate: '2026-01-15',
      statementUnitsDecimal: '12.123456789012345678',
      createAdjustmentIfDiff: true,
      memo: 'Seed 18dp WETH',
    });
  });

  test.afterAll(async () => {
    if (serverProc && !serverProc.killed) {
      serverProc.kill('SIGTERM');
    }
    if (tmpDir) {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });

  test('liability exclusion, per-account earmarking, zero double-counting & 5-theme programmatic overflow gate', async ({ page }) => {
    const consoleErrors = [];
    const pageErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => {
      pageErrors.push(err.message);
    });

    await page.setViewportSize({ width: 1280, height: 860 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByTestId('nav-assets').click();
    await expect(page.getByTestId('assets-tab-bar')).toBeVisible();
    const assetsTabBox = await page.getByTestId('assets-tab-bar').boundingBox();
    const newAssetBtnBox = await page.getByTestId('assets-new-btn').boundingBox();
    expect(newAssetBtnBox.x).toBeLessThan(assetsTabBox.x);
    await page.getByTestId('assets-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();
    const allocTabBox = await page.getByTestId('assets-tab-bar').boundingBox();
    expect(Math.abs(allocTabBox.x - assetsTabBox.x)).toBeLessThanOrEqual(1.5);

    // ── A. Liability Exclusion ───────────────────────────────────────────────
    await expect(page.getByTestId('alloc-agg-row-SGD')).toBeVisible();
    await expect(page.getByTestId('alloc-agg-units-SGD')).toContainText('649,089.51');
    await page.getByTestId('alloc-expand-asset-SGD').click();
    const sgdBreakdown = page.getByTestId('alloc-asset-breakdown-SGD');
    await expect(sgdBreakdown).toBeVisible();

    // Positive accounts present
    await expect(sgdBreakdown).toContainText('HDB Value');
    await expect(sgdBreakdown).toContainText('CPF Ordinary');
    await expect(sgdBreakdown).toContainText('OCBC SRS');

    // Liabilities NEVER appear in Aggregated Assets or SGD breakdown
    await expect(page.getByTestId('alloc-aggregated-table')).not.toContainText('HDB Mortgage');
    await expect(page.getByTestId('alloc-aggregated-table')).not.toContainText('DBS Altitude');
    await expect(page.getByTestId(`alloc-breakdown-acc-${hdbMortgageId}`)).toHaveCount(0);
    await expect(page.getByTestId(`alloc-breakdown-acc-${creditCardId}`)).toHaveCount(0);

    // ── B. Create Real Estate & SG Retirement portfolios ─────────────────────
    await page.getByTestId('alloc-new-portfolio-btn').click();
    await page.getByTestId('portfolio-name-input').fill('Real Estate');
    await page.getByTestId('portfolio-save-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('class-name-input').fill('Property');
    await page.getByTestId('class-formula-input').fill('100');
    await page.getByTestId('class-save-btn').click();
    await expect(page.getByTestId('alloc-targets-table')).toContainText('Property');

    // ── C. Programmatic UI Overflow Regression Gate across ALL 5 themes ──────
    // Check SGD (649,089.51 SGD) AND 18dp WETH in Earmark modal across all 5 themes
    const ALL_THEMES = ['swiss', 'classic', 'midnight', 'forest', 'silicon_valley'];

    async function assertNoOverflowInModalAndPage(contextLabel) {
      const violations = await page.evaluate((label) => {
        const issues = [];
        const modal = document.querySelector('[data-testid="alloc-earmark-modal"]');
        if (modal) {
          const modalBody = modal.querySelector('.modal-body');
          const summary = modal.querySelector('[data-testid="earmark-cap-hint"]');
          for (const el of [modalBody, summary].filter(Boolean)) {
            if (el.scrollWidth > el.clientWidth + 1) {
              issues.push(`${label}: ${el.className} scrollWidth(${el.scrollWidth}) > clientWidth(${el.clientWidth})`);
            }
          }
          if (summary) {
            const pRect = summary.getBoundingClientRect();
            for (const child of summary.querySelectorAll('*')) {
              const cRect = child.getBoundingClientRect();
              if (cRect.width > 0 && cRect.right > pRect.right + 1) {
                issues.push(`${label}: summary child "${child.textContent?.slice(0, 40)}" right(${cRect.right.toFixed(1)}) > parent(${pRect.right.toFixed(1)})`);
              }
            }
          }
          if (modalBody) {
            const bRect = modalBody.getBoundingClientRect();
            for (const el of modalBody.querySelectorAll('.alloc-earmark-summary, .alloc-cap-hint, .inline-error, button, .huey-select-trigger')) {
              const r = el.getBoundingClientRect();
              if (r.width > 0 && r.right > bRect.right + 1) {
                issues.push(`${label}: modal child ${el.tagName}.${el.className} right(${r.right.toFixed(1)}) > modalBody(${bRect.right.toFixed(1)})`);
              }
            }
          }
        }
        // Check visible table cells and buttons in allocation view
        const allocView = document.querySelector('[data-testid="allocation-view"]');
        if (allocView) {
          for (const btn of allocView.querySelectorAll('button')) {
            const style = window.getComputedStyle(btn);
            if (style.display === 'none' || style.visibility === 'hidden') continue;
            if (btn.clientWidth > 0 && btn.scrollWidth > btn.clientWidth + 1) {
              issues.push(`${label}: button "${btn.textContent?.trim()}" scrollWidth(${btn.scrollWidth}) > clientWidth(${btn.clientWidth})`);
            }
          }
          for (const cell of allocView.querySelectorAll('table.alloc-agg-table td, table.alloc-agg-table th, table.alloc-sub-table td, table.alloc-sub-table th')) {
            const style = window.getComputedStyle(cell);
            if (style.display === 'none' || style.overflowX === 'hidden' || style.textOverflow === 'ellipsis') continue;
            if (cell.clientWidth > 0 && cell.scrollWidth > cell.clientWidth + 1) {
              issues.push(`${label}: cell "${cell.textContent?.trim().slice(0, 30)}" scrollWidth(${cell.scrollWidth}) > clientWidth(${cell.clientWidth})`);
            }
          }
          const targetsTable = allocView.querySelector('table.alloc-targets-table');
          const targetsWrap = targetsTable?.closest('.alloc-table-wrap');
          if (targetsTable && targetsWrap && targetsTable.scrollWidth > targetsWrap.clientWidth + 1) {
            issues.push(`${label}: targetsTable scrollWidth(${targetsTable.scrollWidth}) > targetsWrap clientWidth(${targetsWrap.clientWidth})`);
          }
          const aggTable = allocView.querySelector('table.alloc-agg-table');
          const aggWrap = aggTable?.closest('.alloc-table-wrap');
          if (aggTable && aggWrap && aggTable.scrollWidth > aggWrap.clientWidth + 1) {
            issues.push(`${label}: aggTable scrollWidth(${aggTable.scrollWidth}) > aggWrap clientWidth(${aggWrap.clientWidth})`);
          }
          // Verify no right-edge clipping of ACTIONS buttons inside Aggregated Assets card and single-line ON/OFF-BUDGET badges
          const aggCard = allocView.querySelector('[data-testid="alloc-aggregated-assets-card"]');
          if (aggCard) {
            const cardRect = aggCard.getBoundingClientRect();
            for (const btn of aggCard.querySelectorAll('td.col-actions button')) {
              const r = btn.getBoundingClientRect();
              if (r.width > 0 && r.right > cardRect.right + 1) {
                issues.push(`${label}: action button "${btn.textContent?.trim()}" right(${r.right.toFixed(1)}) > card(${cardRect.right.toFixed(1)})`);
              }
            }
            for (const badge of aggCard.querySelectorAll('.alloc-scope-badge')) {
              const r = badge.getBoundingClientRect();
              if (r.height > 20) {
                issues.push(`${label}: scope badge "${badge.textContent?.trim()}" wrapped (height=${r.height.toFixed(1)}px)`);
              }
            }
          }
        }
        return issues;
      }, contextLabel);
      expect(violations, `Overflow violations for ${contextLabel}`).toEqual([]);
    }

    // Open Earmark modal for SGD (649,089.51 SGD) and verify zero overflow across all 5 themes
    await page.getByTestId('alloc-earmark-btn-SGD').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('649,089.51');
    for (const theme of ALL_THEMES) {
      await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme);
      await assertNoOverflowInModalAndPage(`SGD-modal-${theme}`);
    }
    await page.locator('[data-modal-close]').first().click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // Expand AND earmark 50% of 18-decimal WETH so both 8-column .alloc-sub-table tables are covered by the 5-theme overflow gate
    await page.getByTestId('alloc-expand-asset-WETH').click();
    await expect(page.getByTestId('alloc-asset-breakdown-WETH')).toBeVisible();
    await page.getByTestId('alloc-earmark-btn-WETH').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('12.123456789012345678');
    await selectCustomOption(page, 'earmark-class-select', 'Property');
    await page.getByTestId('earmark-amount-input').fill('50');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // Re-open Earmark modal for 18-decimal WETH (with expanded Per-Account + Active Earmarks sub-tables visible!) and verify zero overflow across all 5 themes
    await page.getByTestId('alloc-earmark-btn-WETH').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('12.123456789012345678');
    for (const theme of ALL_THEMES) {
      await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme);
      await assertNoOverflowInModalAndPage(`WETH-18dp-expanded-modal-${theme}`);
    }
    await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'swiss'));
    await page.locator('[data-modal-close]').first().click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);
    // Clean up temporary WETH earmark before SGD portfolio total assertions
    await page.getByTestId('alloc-asset-breakdown-WETH').locator('[data-delete-earmark-global]').first().click();
    await page.getByTestId('alloc-expand-asset-WETH').click();

    // ── D. Account-Specific Earmarking & Zero Double-Counting ────────────────
    // 1) Click + Earmark directly on HDB Value account row -> pre-selected to HDB Value -> 100% into Real Estate
    await page.getByTestId(`alloc-earmark-acc-btn-SGD-${hdbValueId}`).click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await expect(page.getByTestId('earmark-account-select')).toHaveValue(hdbValueId);
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('HDB Value');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('500,000');
    await selectCustomOption(page, 'earmark-class-select', 'Property');
    await page.getByTestId('earmark-amount-input').fill('100');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // Verify HDB Value account badge in Targets & Rebalancing and per-account breakdown
    await expect(page.getByTestId('alloc-targets-table')).toContainText('HDB Value');
    await expect(page.getByTestId('alloc-total-portfolio')).toContainText('500,000.00');
    await expect(page.getByTestId(`alloc-breakdown-acc-earmarked-${hdbValueId}`)).toContainText('100.0%');
    await expect(page.getByTestId(`alloc-breakdown-acc-unmarked-${hdbValueId}`)).toContainText('0');

    // 2) Create "SG Retirement" portfolio with CPF & SRS + Cash Pool classes
    await page.getByTestId('alloc-new-portfolio-btn').click();
    await page.getByTestId('portfolio-name-input').fill('SG Retirement');
    await page.getByTestId('portfolio-save-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('class-name-input').fill('CPF & SRS');
    await page.getByTestId('class-formula-input').fill('70');
    await page.getByTestId('class-save-btn').click();

    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('class-name-input').fill('Cash Pool');
    await page.getByTestId('class-formula-input').fill('');
    await page.getByTestId('class-save-btn').click();

    // 3) Click + Earmark on CPF Ordinary -> 100% into SG Retirement -> CPF & SRS
    await page.getByTestId(`alloc-earmark-acc-btn-SGD-${cpfOaId}`).click();
    await expect(page.getByTestId('earmark-account-select')).toHaveValue(cpfOaId);
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('CPF Ordinary');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('100,000');
    await selectCustomOption(page, 'earmark-class-select', 'CPF & SRS');
    await page.getByTestId('earmark-amount-input').fill('100');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // 4) Odd-cent 50% + 50% = 100% regression on OCBC SRS (49,089.51 SGD) — must NOT be falsely blocked at 49.99%
    await page.getByTestId(`alloc-earmark-acc-btn-SGD-${ocbcSrsId}`).click();
    await expect(page.getByTestId('earmark-account-select')).toHaveValue(ocbcSrsId);
    await selectCustomOption(page, 'earmark-class-select', 'CPF & SRS');
    await page.getByTestId('earmark-amount-input').fill('50');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // Second 50% on odd-cent OCBC SRS into Cash Pool must show 50.00% available and save cleanly!
    await page.getByTestId(`alloc-earmark-acc-btn-SGD-${ocbcSrsId}`).click();
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('50.00%');
    await selectCustomOption(page, 'earmark-class-select', 'Cash Pool');
    await page.getByTestId('earmark-amount-input').fill('50');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);
    await expect(page.getByTestId(`alloc-breakdown-acc-earmarked-${ocbcSrsId}`)).toContainText('100.0%');

    // Remove the temporary second 50% OCBC SRS earmark and switch the first to 20,000 fixed units (leaving 29,089.51 unmarked)
    await page.locator('tr.alloc-asset-child-row', { hasText: 'OCBC SRS' }).last().locator('[data-delete-earmark]').click();
    await expect(page.locator('tr.alloc-asset-child-row', { hasText: 'OCBC SRS' })).toHaveCount(1);
    await page.locator('tr.alloc-asset-child-row', { hasText: 'OCBC SRS' }).first().locator('[data-edit-earmark]').click();
    await expect(page.getByTestId('earmark-account-select')).toHaveValue(ocbcSrsId);
    await selectCustomOption(page, 'earmark-mode-select', 'Fixed Units');
    await page.getByTestId('earmark-amount-input').fill('20000');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // Verify CPF Ordinary & OCBC SRS badges in Targets & Rebalancing and Active Earmarks
    await expect(page.getByTestId('alloc-targets-table')).toContainText('CPF Ordinary');
    await expect(page.getByTestId('alloc-targets-table')).toContainText('OCBC SRS');
    await expect(page.getByTestId('alloc-asset-breakdown-SGD')).toContainText('SGD · HDB Value');
    await expect(page.getByTestId('alloc-asset-breakdown-SGD')).toContainText('SGD · CPF Ordinary');
    await expect(page.getByTestId('alloc-asset-breakdown-SGD')).toContainText('SGD · OCBC SRS');

    // 5) Editing an existing account-scoped earmark pre-selects accountId & preserves it on save
    const ocbcRow = page.locator('tr.alloc-asset-child-row', { hasText: 'OCBC SRS' });
    await expect(ocbcRow).toBeVisible();
    await ocbcRow.locator('[data-edit-earmark]').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await expect(page.getByTestId('earmark-account-select')).toHaveValue(ocbcSrsId);
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('OCBC SRS');
    await page.getByTestId('earmark-amount-input').fill('20000');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);
    await expect(page.locator('tr.alloc-asset-child-row', { hasText: 'OCBC SRS' })).toBeVisible();

    // 6) Inline within-class formula save on an account-scoped earmark preserves accountId (never resets to All Accounts)
    const cpfRow = page.locator('tr.alloc-asset-child-row', { hasText: 'CPF Ordinary' });
    await expect(cpfRow).toBeVisible();
    const cpfFormulaInput = cpfRow.locator('[data-earmark-formula-input]');
    await cpfFormulaInput.fill('60');
    await cpfFormulaInput.press('Enter');
    await expect(page.locator('tr.alloc-asset-child-row', { hasText: 'CPF Ordinary' })).toContainText('60.0%');
    await expect(page.getByTestId('alloc-asset-breakdown-SGD')).toContainText('SGD · CPF Ordinary');

    // 7) CPF Ordinary (already 100% earmarked) disables its per-account + Earmark button, and selecting it manually in Earmark modal still rejects over-earmarking cleanly
    const cpfEarmarkBtn = page.getByTestId(`alloc-earmark-acc-btn-SGD-${cpfOaId}`);
    await expect(cpfEarmarkBtn).toBeDisabled();
    await expect(cpfEarmarkBtn).toHaveAttribute('title', '100% earmarked');

    await page.getByTestId('alloc-earmark-btn-SGD').click();
    await selectCustomOption(page, 'earmark-account-select', 'CPF Ordinary');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('0.00%');
    await selectCustomOption(page, 'earmark-class-select', 'Cash Pool');
    await page.getByTestId('earmark-amount-input').fill('10');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('earmark-form-error')).toBeVisible();
    await expect(page.getByTestId('earmark-form-error')).toContainText('Exceeds');
    await page.locator('[data-modal-close]').first().click();

    // 8) Dynamic #earmark-account-select switching recomputes TOTAL & AVAILABLE, and Stage 2 fixed headroom caps Stage 1
    await page.getByTestId('alloc-earmark-btn-SGD').click();
    await expect(page.getByTestId('earmark-account-select')).toHaveValue('');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('29,089.51');

    // Switch dropdown dynamically to OCBC SRS -> TOTAL recomputes to 49,089.51, AVAILABLE to 29,089.51
    await selectCustomOption(page, 'earmark-account-select', 'OCBC SRS');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('OCBC SRS');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('49,089.51');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('29,089.51');

    // Switch back to All Accounts (Unmarked Pool) -> save 15,000 fixed units into Cash Pool (leaving 14,089.51 headroom)
    await selectCustomOption(page, 'earmark-account-select', 'All Accounts (Unmarked Pool)');
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('29,089.51');
    await selectCustomOption(page, 'earmark-class-select', 'Cash Pool');
    await selectCustomOption(page, 'earmark-mode-select', 'Fixed Units');
    await page.getByTestId('earmark-amount-input').fill('30000');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('earmark-form-error')).toBeVisible();
    await expect(page.getByTestId('earmark-form-error')).toContainText('Exceeds');

    await page.getByTestId('earmark-amount-input').fill('15000');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // Now attempt to add a Stage 1 earmark on OCBC SRS for 20,000 fixed units (exceeds remaining 14,089.51 Stage 2 pool headroom!) -> rejected cleanly
    await page.getByTestId(`alloc-earmark-acc-btn-SGD-${ocbcSrsId}`).click();
    await expect(page.getByTestId('earmark-cap-hint')).toContainText('14,089.51');
    await selectCustomOption(page, 'earmark-class-select', 'Cash Pool');
    await selectCustomOption(page, 'earmark-mode-select', 'Fixed Units');
    await page.getByTestId('earmark-amount-input').fill('20000');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('earmark-form-error')).toBeVisible();
    await expect(page.getByTestId('earmark-form-error')).toContainText('Exceeds');

    // Earmark remaining 14,089.51 fixed units on OCBC SRS into Cash Pool -> SGD unmarked drops to 0.0%, SG Retirement = 100,000 + 20,000 + 15,000 + 14,089.51 = 149,089.51
    await page.getByTestId('earmark-amount-input').fill('14089.51');
    await page.getByTestId('earmark-save-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    await expect(page.getByTestId('alloc-agg-unmarked-SGD')).toContainText('0.0%');
    await expect(page.getByTestId('alloc-total-portfolio')).toContainText('149,089.51');

    // 9) Verify zero horizontal overflow on BOTH Targets & Rebalancing AND Aggregated Assets across all 5 themes with full realistic multi-account earmarks + 6-digit BUY/SELL deltas at 1280×860
    for (const theme of ALL_THEMES) {
      await page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme);
      await assertNoOverflowInModalAndPage(`realistic-multi-account-${theme}`);
    }
    await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'swiss'));

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });

  test('all Asset Allocation modals close cleanly via Cancel, ×, Escape, and backdrop without mutating state', async ({ page }) => {
    const consoleErrors = [];
    const pageErrors = [];
    page.on('console', (msg) => {
      if (msg.type() === 'error') consoleErrors.push(msg.text());
    });
    page.on('pageerror', (err) => {
      pageErrors.push(err.message);
    });

    // Ensure standalone execution works even without prior tests having run
    let beforePortfolios = await rpc(baseUrl, 'ListPortfolios');
    if (beforePortfolios.length === 0) {
      const seeded = await rpc(baseUrl, 'SavePortfolio', { id: '', name: 'Standalone Test Portfolio', baseCurrency: 'USD' });
      await rpc(baseUrl, 'SavePortfolioAssetClass', {
        id: '',
        portfolioId: seeded.id,
        name: 'Standalone Equities',
        color: '#2563EB',
        assetKind: 'variable',
        targetFormula: '100',
      });
      beforePortfolios = await rpc(baseUrl, 'ListPortfolios');
    }
    expect(beforePortfolios.length).toBeGreaterThan(0);

    await page.goto(baseUrl, { waitUntil: 'networkidle' });
    await page.getByTestId('nav-assets').click();
    await page.getByTestId('assets-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();

    const activePortfolioId = await page.getByTestId('alloc-portfolio-select').inputValue();
    const evalBefore = await rpc(baseUrl, 'EvaluatePortfolio', activePortfolioId, '0');

    // 1. Portfolio Create modal -> Cancel
    await page.getByTestId('alloc-new-portfolio-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toBeVisible();
    await page.getByTestId('portfolio-name-input').fill('Should Not Be Created');
    await page.getByTestId('portfolio-cancel-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    // 2. Portfolio Edit modal -> Cancel, ×, Escape, and backdrop-click
    await page.getByTestId('alloc-edit-portfolio-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toBeVisible();
    await page.getByTestId('portfolio-name-input').fill('Mutated Name Cancel');
    await page.getByTestId('portfolio-cancel-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    // × button
    await page.getByTestId('alloc-edit-portfolio-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toBeVisible();
    await page.getByTestId('portfolio-name-input').fill('Mutated Name X');
    await page.locator('[data-modal-close]').first().click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    // Escape key
    await page.getByTestId('alloc-edit-portfolio-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toBeVisible();
    await page.getByTestId('portfolio-name-input').fill('Mutated Name Esc');
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    // Backdrop click
    await page.getByTestId('alloc-edit-portfolio-btn').click();
    await expect(page.getByTestId('alloc-portfolio-modal')).toBeVisible();
    await page.getByTestId('portfolio-name-input').fill('Mutated Name Backdrop');
    await page.locator('[data-modal-backdrop]').click({ position: { x: 5, y: 5 } });
    await expect(page.getByTestId('alloc-portfolio-modal')).toHaveCount(0);

    const afterPortfolios = await rpc(baseUrl, 'ListPortfolios');
    expect(afterPortfolios).toEqual(beforePortfolios);

    // 3. Variable modal -> Cancel
    await page.getByTestId('alloc-add-var-btn').click();
    await expect(page.getByTestId('alloc-variable-modal')).toBeVisible();
    await page.getByTestId('var-name-input').fill('unsaved_var');
    await page.getByTestId('var-value-input').fill('999');
    await page.getByTestId('var-cancel-btn').click();
    await expect(page.getByTestId('alloc-variable-modal')).toHaveCount(0);
    await expect(page.locator('[data-testid="alloc-var-chip-unsaved_var"]')).toHaveCount(0);

    // 4. Asset Class modal -> Cancel
    await page.getByTestId('alloc-add-class-btn').click();
    await expect(page.getByTestId('alloc-class-modal')).toBeVisible();
    await page.getByTestId('class-name-input').fill('Unsaved Class');
    await page.getByTestId('class-cancel-btn').click();
    await expect(page.getByTestId('alloc-class-modal')).toHaveCount(0);
    await expect(page.getByTestId('alloc-targets-table')).not.toContainText('Unsaved Class');

    // 5. Earmark modal -> mutate input then Cancel -> verify EvaluatePortfolio unchanged
    const earmarkBtn = page.locator('[data-testid^="alloc-earmark-btn-"]:not([disabled])').first();
    await expect(earmarkBtn).toBeVisible();
    await earmarkBtn.click();
    await expect(page.getByTestId('alloc-earmark-modal')).toBeVisible();
    await page.getByTestId('earmark-amount-input').fill('12.34');
    await page.getByTestId('earmark-cancel-btn').click();
    await expect(page.getByTestId('alloc-earmark-modal')).toHaveCount(0);

    // 6. Account Priority modal -> add an account in modal then Cancel -> verify EvaluatePortfolio unchanged
    const prioBtn = page.locator('[data-edit-priority-class]').first();
    await expect(prioBtn).toBeVisible();
    await prioBtn.click();
    await expect(page.getByTestId('alloc-priority-modal')).toBeVisible();
    const prioSelectTrigger = page.getByTestId('priority-add-account-select').locator('..').locator('.huey-select-trigger');
    await prioSelectTrigger.click();
    await expect(page.locator('.huey-select-popover')).toBeVisible();
    await page.locator('.huey-select-popover .huey-select-option').nth(1).click();
    await page.getByTestId('priority-add-btn').click();
    await page.getByTestId('priority-cancel-btn').click();
    await expect(page.getByTestId('alloc-priority-modal')).toHaveCount(0);

    const evalAfter = await rpc(baseUrl, 'EvaluatePortfolio', activePortfolioId, '0');
    expect(evalAfter).toEqual(evalBefore);

    // 7. Sidebar "FX Rates" button from Asset Allocation switches directly to Assets tab
    await page.locator('#sidebar-fx-settings-btn').click();
    await expect(page.getByTestId('assets-tab-assets')).toHaveClass(/active/);

    // 8. Assets tab: Asset Detail modal Done button closes cleanly
    const firstAssetRow = page.locator('tr.asset-catalog-row[data-asset-id]').first();
    await expect(firstAssetRow).toBeVisible();
    await firstAssetRow.click();
    await expect(page.getByTestId('asset-detail-modal')).toBeVisible();
    await page.getByTestId('asset-detail-done-btn').click();
    await expect(page.getByTestId('asset-detail-modal')).toHaveCount(0);

    expect(consoleErrors).toEqual([]);
    expect(pageErrors).toEqual([]);
  });
});
