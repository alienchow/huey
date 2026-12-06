import { test, expect } from '@playwright/test';
import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import net from 'node:net';
import http from 'node:http';

const REPO_ROOT = path.resolve(import.meta.dirname, '..', '..');
const YNAB_DIR = path.join(REPO_ROOT, 'YNAB');
const SCREENSHOT_DIR =
  process.env.HUEY_SCREENSHOT_DIR ||
  process.env.SCREENSHOT_DIR ||
  path.join(os.tmpdir(), 'huey-uat-screenshots');

const OLD_PASSWORD = 'HueyVault!2026#Alpha';
const NEW_PASSWORD = 'HueyRekeyed!2026#Beta';
const WRONG_PASSWORD = 'TotallyWrongPassword!999';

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
  let lastErr = null;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseUrl}/healthz`);
      if (res.ok) {
        const body = await res.json();
        if (body.status === 'ok') return;
      }
    } catch (err) {
      lastErr = err;
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error(`Timed out waiting for ${baseUrl}/healthz: ${lastErr}`);
}

/**
 * Parse a formatted currency string like "CHF 1,234.56", "−CHF 42.50", "-42.50"
 * into integer cents for exact delta assertions.
 */
function parseDisplayedCents(raw) {
  const text = String(raw || '').trim();
  const isNeg =
    text.includes('-') ||
    text.includes('\u2212') ||
    (text.startsWith('(') && text.endsWith(')'));
  const cleaned = text.replace(/[^0-9.]/g, '');
  if (!cleaned) {
    throw new Error(`Could not parse numeric amount from "${raw}"`);
  }
  const num = Number.parseFloat(cleaned);
  if (!Number.isFinite(num)) {
    throw new Error(`Non-finite numeric amount from "${raw}"`);
  }
  const cents = Math.round(num * 100);
  return isNeg ? -cents : cents;
}

async function saveScreenshot(page, filename) {
  fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
  const outPath = path.join(SCREENSHOT_DIR, filename);
  await page.screenshot({ path: outPath, fullPage: false });
  return outPath;
}

/**
 * Assert no two X-axis tick <text> elements in an SVG horizontally overlap.
 */
async function assertNoSvgXAxisOverlap(svgLocator) {
  const overlaps = await svgLocator.evaluate((svg) => {
    const texts = [...svg.querySelectorAll('text')].filter((t) => {
      const anchor = t.getAttribute('text-anchor');
      return anchor === 'middle';
    });
    const boxes = texts
      .map((t) => {
        const b = t.getBoundingClientRect();
        return { text: t.textContent?.trim() || '', left: b.left, right: b.right, y: b.top };
      })
      .filter((b) => b.right > b.left);
    boxes.sort((a, b) => a.left - b.left);
    const bad = [];
    for (let i = 1; i < boxes.length; i++) {
      if (Math.abs(boxes[i].y - boxes[i - 1].y) < 10 && boxes[i].left < boxes[i - 1].right - 1) {
        bad.push(`${boxes[i - 1].text} overlaps ${boxes[i].text}`);
      }
    }
    return bad;
  });
  expect(overlaps, `SVG X-axis labels overlapped: ${overlaps.join(', ')}`).toEqual([]);
}

test.describe('Huey Finance — End-to-End Encrypted Desktop UAT (M1–M5)', () => {
  test.skip(!fs.existsSync(YNAB_DIR), 'Requires local ./YNAB fixture directory');

  let tmpRoot;
  let dataDir;
  let workspaceDir;
  let binPath;
  let cliBinPath;
  let serverProc;
  let baseUrl;
  let fxServer;
  let fxPort;
  let fxServerOffline = false;
  let serverLogs = [];

  test.beforeAll(async () => {
    tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'huey-uat-'));
    dataDir = path.join(tmpRoot, 'data');
    workspaceDir = path.join(tmpRoot, 'workspace');
    fs.mkdirSync(dataDir, { recursive: true });
    fs.mkdirSync(workspaceDir, { recursive: true });

    // Local deterministic mock FX server for M4 live FX + offline fallback tests
    fxPort = await findFreePort();
    fxServer = http.createServer((req, res) => {
      if (fxServerOffline) {
        res.writeHead(503, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: 'simulated offline' }));
        return;
      }
      const match = (req.url || '').match(/\/latest\/([A-Z]{3})/);
      const base = match ? match[1] : 'CHF';
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(
        JSON.stringify({
          result: 'success',
          base_code: base,
          rates: {
            [base]: 1.0,
            CHF: base === 'CHF' ? 1.0 : 0.88,
            SGD: base === 'SGD' ? 1.0 : 1.5, // 1 CHF = 1.50 SGD => 1 SGD = 0.666667 CHF
            USD: base === 'USD' ? 1.0 : 1.12,
            EUR: base === 'EUR' ? 1.0 : 1.04,
            GBP: base === 'GBP' ? 1.0 : 0.89,
            JPY: base === 'JPY' ? 1.0 : 172.0,
            AUD: base === 'AUD' ? 1.0 : 1.71,
            CAD: base === 'CAD' ? 1.0 : 1.55,
          },
        })
      );
    });
    await new Promise((resolve) => fxServer.listen(fxPort, '127.0.0.1', resolve));

    binPath = path.join(tmpRoot, 'huey-uat-bin');
    execFileSync('go', ['build', '-o', binPath, '.'], {
      cwd: REPO_ROOT,
      stdio: 'pipe',
    });

    cliBinPath = path.join(tmpRoot, 'huey-cli');
    execFileSync('go', ['build', '-o', cliBinPath, './cmd/huey-cli'], {
      cwd: REPO_ROOT,
      stdio: 'pipe',
    });

    const port = await findFreePort();
    const addr = `127.0.0.1:${port}`;
    baseUrl = `http://${addr}`;

    serverProc = spawn(binPath, ['--http-uat', addr], {
      cwd: REPO_ROOT,
      env: {
        ...process.env,
        HUEY_DATA_DIR: dataDir,
        HUEY_WORKSPACE_DIR: workspaceDir,
        HUEY_YNAB_DIR: YNAB_DIR,
        HUEY_DISABLE_LIVE_FX: '1',
        HUEY_FX_API_URL: `http://127.0.0.1:${fxPort}/latest/%s`,
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    serverProc.stdout.on('data', (d) => serverLogs.push(d.toString()));
    serverProc.stderr.on('data', (d) => serverLogs.push(d.toString()));

    await waitForHealthz(baseUrl);
  });

  test.afterAll(async () => {
    if (serverProc && !serverProc.killed) {
      serverProc.kill('SIGTERM');
      await new Promise((resolve) => {
        serverProc.once('exit', resolve);
        setTimeout(resolve, 3000);
      });
    }
    if (fxServer) {
      await new Promise((resolve) => fxServer.close(resolve));
    }
    if (tmpRoot && fs.existsSync(tmpRoot)) {
      fs.rmSync(tmpRoot, { recursive: true, force: true });
    }
  });

  test('Full M1–M5 lifecycle: Splash -> Vault -> Multi-Currency legacy budget -> Sidebar 2-Level & Scroll -> Budget -> In-Row Quick Add + FX + Inline Split + Scheduled -> All-Time Net Worth -> Live FX + Offline -> Rekey -> Disk Encryption', async ({
    page,
  }) => {
    const pageErrors = [];
    const consoleErrors = [];
    let allowExpectedRpcError = false;

    page.on('pageerror', (err) => pageErrors.push(err.message));
    page.on('console', (msg) => {
      if (msg.type() === 'error') {
        const txt = msg.text();
        if (allowExpectedRpcError && (txt.includes('status of 400') || txt.includes('status of 500'))) {
          return;
        }
        consoleErrors.push(txt);
      }
    });

    // =========================================================================
    // 1. SPLASH SCREEN (NO VAULT DETECTED) + VISUAL/FONT/MASCOT VERIFICATION
    // =========================================================================
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(baseUrl, { waitUntil: 'networkidle' });

    await expect(page.getByTestId('splash-screen')).toBeVisible();
    await expect(page.getByTestId('splash-create-branch')).toBeVisible();
    await expect(page.getByTestId('splash-unlock-branch')).toHaveCount(0);
    await expect(page.getByTestId('splash-title')).toContainText(/HUEY FINANCE/i);
    await expect(page.getByTestId('splash-cipher-badge')).toHaveCount(0);

    const mascotOk = await page.getByTestId('splash-mascot').evaluate((img) => {
      return img.complete && img.naturalWidth > 100 && img.naturalHeight > 100;
    });
    expect(mascotOk).toBe(true);

    const fontCheck = await page.evaluate(async () => {
      await document.fonts.ready;
      const loadedFamilies = [...document.fonts]
        .filter((f) => f.status === 'loaded')
        .map((f) => f.family.replace(/['"]/g, ''));
      const bodyFont = getComputedStyle(document.body).fontFamily;
      return { loadedFamilies, bodyFont };
    });
    expect(fontCheck.loadedFamilies).toContain('IBM Plex Sans');
    expect(fontCheck.bodyFont).toContain('IBM Plex Sans');

    await expect(page.getByTestId('splash-ynab-notice')).toBeVisible();
    await expect(page.getByTestId('splash-scan-steps')).not.toContainText(/CHECKING/i);

    await saveScreenshot(page, '01-splash-create.png');

    const vaultPathInput = page.getByTestId('create-vault-path-input');
    const vaultFilePath = await vaultPathInput.inputValue();
    expect(vaultFilePath.startsWith(dataDir)).toBe(true);

    // Password mismatch validation
    await page.getByTestId('create-password-input').fill(OLD_PASSWORD);
    await page.getByTestId('create-password-confirm-input').fill('Mismatch!2026');
    await page.getByTestId('create-vault-btn').click();
    await expect(page.getByTestId('create-error')).toBeVisible();

    // Create brand-new encrypted vault
    await page.getByTestId('create-password-confirm-input').fill(OLD_PASSWORD);
    await page.getByTestId('create-vault-btn').click();
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await expect(page.getByTestId('splash-screen')).toBeHidden();

    // =========================================================================
    // 2. LEGACY BUDGET AUTO-DETECTION & REAL IMPORT (CHF~DEFA788F.ynab4)
    // =========================================================================
    await expect(page.getByTestId('ynab-modal-list')).toBeVisible();
    const ynabItems = page.locator('[data-testid^="ynab-detected-item-"]');
    await expect(ynabItems).toHaveCount(3);

    const ynabListText = await page.getByTestId('ynab-modal-list').innerText();
    expect(ynabListText).toContain('CHF');
    expect(ynabListText).toContain('SGD');
    expect(ynabListText).toContain('USD');

    await saveScreenshot(page, '02-ynab4-detected.png');

    const chfItem = ynabItems.filter({ hasText: 'CHF' }).first();
    await chfItem.locator('button[data-testid^="ynab-import-btn-"]').click();

    await expect(page.getByTestId('modal-root')).toBeHidden({ timeout: 30_000 });
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await expect(page.getByTestId('budget-table')).toBeVisible();
    await expect(page.getByTestId('sidebar-base-currency')).toContainText('CHF');

    // Verify Collapsible Sidebar Hierarchy (By Account & By Asset under Budgeted / Off-Budget + Closed)
    await expect(page.getByTestId('sidebar-scope-budget')).toBeVisible();
    await expect(page.getByTestId('sidebar-mode-account-list')).toBeVisible();

    // Collapse & re-expand Budgeted scope in default By Account mode
    const sidebarAccounts = page.locator('[data-testid^="sidebar-account-"]');
    const initialActiveAccCount = await sidebarAccounts.count();
    expect(initialActiveAccCount).toBeGreaterThan(0);

    await page.getByTestId('sidebar-scope-budget').click();
    await expect(page.getByTestId('sidebar-scope-section-budget').locator('[data-testid^="sidebar-account-"]')).toHaveCount(0);
    await page.getByTestId('sidebar-scope-budget').click();
    await expect(sidebarAccounts).toHaveCount(initialActiveAccCount);

    // Switch to By Asset mode and verify CHF asset group collapse/expand under Budgeted, then restore By Account
    await page.getByTestId('sidebar-group-select').selectOption('asset');
    await expect(page.getByTestId('sidebar-asset-group-budget-CHF')).toBeVisible();
    await page.getByTestId('sidebar-asset-toggle-budget-CHF').click();
    await expect(page.getByTestId('sidebar-asset-section-budget-CHF').locator('[data-testid^="sidebar-position-"]')).toHaveCount(0);
    await page.getByTestId('sidebar-asset-toggle-budget-CHF').click();
    await expect(page.getByTestId('sidebar-asset-section-budget-CHF').locator('[data-testid^="sidebar-position-"]').first()).toBeVisible();
    await page.getByTestId('sidebar-group-select').selectOption('account');

    // Closed Accounts should be collapsed by default -> expand to reveal imported closed legacy budget accounts
    await expect(page.getByTestId('sidebar-scope-closed')).toBeVisible();
    await expect(page.locator('[data-testid^="sidebar-closed-account-"]')).toHaveCount(0);
    await page.getByTestId('sidebar-scope-closed').click();
    await expect(page.locator('[data-testid^="sidebar-closed-account-"]').first()).toBeVisible();
    await page.getByTestId('sidebar-scope-closed').click(); // collapse back

    const firstAccountName = (
      await sidebarAccounts.first().locator('.sidebar-account-name').innerText()
    ).trim();
    expect(firstAccountName.length).toBeGreaterThan(0);

    // =========================================================================
    // 3. M6 MULTI-MONTH legacy budget BUDGET LAYOUT, IN-PLACE EDIT, HIDE & MERGE
    // =========================================================================
    await page.getByTestId('month-latest-btn').click();
    await expect(page.getByTestId('month-ribbon')).toBeVisible();

    // Verify 3 side-by-side months at 1440x900
    await expect(page.getByTestId('budget-table')).toHaveAttribute('data-visible-months', '3');
    await expect(page.locator('[data-testid^="month-header-"]')).toHaveCount(3);

    // Verify dynamic ResizeObserver expands visible months on wide viewport (1920x900)
    await page.setViewportSize({ width: 1920, height: 900 });
    await expect(async () => {
      const cnt = Number.parseInt(
        (await page.getByTestId('budget-table').getAttribute('data-visible-months')) || '0',
        10
      );
      expect(cnt).toBeGreaterThanOrEqual(4);
    }).toPass();

    // Restore 1440x900 viewport -> back to 3 side-by-side months
    await page.setViewportSize({ width: 1440, height: 900 });
    await expect(page.getByTestId('budget-table')).toHaveAttribute('data-visible-months', '3');

    // Read focal month from active ribbon month button
    const getFocalMonth = async () => {
      return (
        (await page
          .locator('[data-testid^="ribbon-month-"].ribbon-month-active')
          .first()
          .getAttribute('data-ribbon-month')) || ''
      );
    };
    const latestMonthVal = await getFocalMonth();
    expect(latestMonthVal).toMatch(/^\d{4}-\d{2}$/);

    // Prev / Next month navigation
    await page.getByTestId('month-prev-btn').click();
    await expect(async () => {
      expect(await getFocalMonth()).not.toBe(latestMonthVal);
    }).toPass();
    await page.getByTestId('month-next-btn').click();
    await expect(async () => {
      expect(await getFocalMonth()).toBe(latestMonthVal);
    }).toPass();

    // M7: Verify legacy budget Leftmost Focal Month (column 0 is active focal month)
    const firstMonthHeader = page.locator('[data-testid^="month-header-"]').first();
    await expect(firstMonthHeader).toHaveAttribute('data-testid', `month-header-${latestMonthVal}`);
    await expect(firstMonthHeader).toContainText('ACTIVE');

    // M7: Verify zero "-0.00" or "−0.00" anywhere in Budget DOM
    const budgetText = await page.getByTestId('budget-view').innerText();
    expect(budgetText).not.toMatch(/[-\u2212](?:[A-Z]{3}\s+)?0\.00\b/);

    // Capture Screenshot 03: M7 Leftmost-Active 3-Month Side-by-Side legacy budget Budget Layout
    await saveScreenshot(page, '03-budget-view.png');

    // M7/#95: Full-Height Draggable Category Column Rail (drag along mid-tbody category rows below header!)
    const resizer = page.getByTestId('budget-cat-resizer');
    await expect(resizer).toBeVisible();
    const initialCatW = await page
      .getByTestId('budget-view')
      .evaluate((el) => parseFloat(getComputedStyle(el).getPropertyValue('--budget-cat-width')) || 240);
    const rBox = await resizer.boundingBox();
    expect(rBox).not.toBeNull();
    expect(rBox.height).toBeGreaterThan(400);
    const dragY = Math.min(rBox.y + 260, 720);
    await page.mouse.move(rBox.x + rBox.width / 2, dragY);
    await page.mouse.down();
    await page.mouse.move(rBox.x + rBox.width / 2 + 80, dragY, { steps: 6 });
    await page.mouse.up();
    const resizedCatW = await page
      .getByTestId('budget-view')
      .evaluate((el) => parseFloat(getComputedStyle(el).getPropertyValue('--budget-cat-width')) || 0);
    expect(resizedCatW).toBeGreaterThanOrEqual(initialCatW + 60);

    // M7: True SPA Scroll Preservation across inline Budgeted cell edit (no flash / no jump to top!)
    const budgetScrollBefore = await page.evaluate(() => {
      const el = document.querySelector('#view-root');
      if (!el) return 0;
      el.scrollTop = Math.min(200, Math.max(0, el.scrollHeight - el.clientHeight));
      return el.scrollTop;
    });
    if (budgetScrollBefore > 60) {
      const lowerCell = page
        .locator('[data-testid^="budgeted-cell-"]:not([data-testid*="-20"])')
        .nth(8);
      if ((await lowerCell.count()) > 0) {
        const lowerOrig = (parseDisplayedCents(await lowerCell.innerText()) / 100).toFixed(2);
        await lowerCell.click();
        await expect(page.locator('input.inline-budget-input')).toBeVisible();
        await page.locator('input.inline-budget-input').fill(lowerOrig);
        await page.locator('input.inline-budget-input').press('Enter');
        await expect(page.locator('input.inline-budget-input')).toHaveCount(0);
        const scrollAfterEdit = await page.evaluate(
          () => document.querySelector('#view-root')?.scrollTop || 0
        );
        expect(scrollAfterEdit).toBeGreaterThan(40);
      }
      await page.evaluate(() => {
        const el = document.querySelector('#view-root');
        if (el) el.scrollTop = 0;
      });
    }

    // Focal month Budgeted cell inline edit (+123.45, Enter saves, KPI deltas exact)
    const firstBudgetedBtn = page
      .locator('[data-testid^="budgeted-cell-"]:not([data-testid*="-20"])')
      .first();
    await expect(firstBudgetedBtn).toBeVisible();
    const targetBudgetedTestId = await firstBudgetedBtn.getAttribute('data-testid');

    const initialCellCents = parseDisplayedCents(await firstBudgetedBtn.innerText());
    const initialKpiBudgetedCents = parseDisplayedCents(
      await page.getByTestId('kpi-budgeted').innerText()
    );
    const initialKpiTbbCents = parseDisplayedCents(
      await page.getByTestId('kpi-tbb').innerText()
    );

    const deltaCents = 12345;
    const newCellCents = initialCellCents + deltaCents;
    await firstBudgetedBtn.click();
    const inlineInput = page.locator('input.inline-budget-input');
    await expect(inlineInput).toBeVisible();
    await inlineInput.fill((newCellCents / 100).toFixed(2));
    await inlineInput.press('Enter');

    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(targetBudgetedTestId).innerText())).toBe(
        newCellCents
      );
    }).toPass();
    expect(parseDisplayedCents(await page.getByTestId('kpi-budgeted').innerText())).toBe(
      initialKpiBudgetedCents + deltaCents
    );
    expect(parseDisplayedCents(await page.getByTestId('kpi-tbb').innerText())).toBe(
      initialKpiTbbCents - deltaCents
    );

    // Test Tab stepping to adjacent budgeted cell (then Escape to cancel)
    await page.getByTestId(targetBudgetedTestId).click();
    await expect(page.locator('input.inline-budget-input')).toBeVisible();
    await page.locator('input.inline-budget-input').press('Tab');
    await expect(page.locator('input.inline-budget-input')).toBeVisible();
    await page.locator('input.inline-budget-input').press('Escape');
    await expect(page.locator('input.inline-budget-input')).toHaveCount(0);

    // Test in-place Master Category rename (no modal!)
    const firstMasterName = page.locator('[data-testid^="master-name-"]').first();
    const origMasterText = (await firstMasterName.innerText()).trim();
    await firstMasterName.click();
    const masterRenameInput = page.locator('input.inline-name-input');
    await expect(masterRenameInput).toBeVisible();
    await masterRenameInput.fill(`${origMasterText} Edited`);
    await masterRenameInput.press('Enter');
    await expect(firstMasterName).toHaveText(`${origMasterText} Edited`);
    // Restore original master category name cleanly
    await firstMasterName.click();
    await page.locator('input.inline-name-input').fill(origMasterText);
    await page.locator('input.inline-name-input').press('Enter');
    await expect(firstMasterName).toHaveText(origMasterText);

    // Test Category in-place rename, Hide -> Hidden Drawer -> Unhide, and Inline Merge
    await page.getByTestId('add-category-btn').click();
    await page.getByTestId('add-category-name-input').fill('UAT Merge Src');
    await page.getByTestId('add-category-submit-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();

    await page.getByTestId('add-category-btn').click();
    await page.getByTestId('add-category-name-input').fill('UAT Merge Dst');
    await page.getByTestId('add-category-submit-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();

    const srcCatNameEl = page.locator('[data-testid^="cat-name-"]', { hasText: 'UAT Merge Src' }).first();
    await expect(srcCatNameEl).toBeVisible();
    const srcCatId = (await srcCatNameEl.getAttribute('data-testid')).replace('cat-name-', '');
    const dstCatNameEl = page.locator('[data-testid^="cat-name-"]', { hasText: 'UAT Merge Dst' }).first();
    await expect(dstCatNameEl).toBeVisible();
    const dstCatId = (await dstCatNameEl.getAttribute('data-testid')).replace('cat-name-', '');

    // In-place rename category (zero popup!)
    await srcCatNameEl.click();
    await page.locator('input.inline-name-input').fill('UAT Renamed Src');
    await page.locator('input.inline-name-input').press('Enter');
    await expect(page.getByTestId(`cat-name-${srcCatId}`)).toHaveText('UAT Renamed Src');

    // Budget 50.00 into Src and 25.00 into Dst
    await page.getByTestId(`budgeted-cell-${srcCatId}`).click();
    await page.locator('input.inline-budget-input').fill('50.00');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${srcCatId}`).innerText())).toBe(5000);
    }).toPass();

    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('25.00');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(2500);
    }).toPass();

    // Hide Src -> expand Hidden Categories -> Unhide Src
    await page.getByTestId(`category-row-${srcCatId}`).hover();
    await page.getByTestId(`archive-cat-${srcCatId}`).click();
    await expect(page.getByTestId(`category-row-${srcCatId}`)).toHaveCount(0);
    await page.getByTestId('hidden-categories-toggle').click();
    await expect(page.getByTestId(`hidden-cat-row-${srcCatId}`)).toBeVisible();
    await page.getByTestId(`unhide-cat-${srcCatId}`).click();
    await expect(page.getByTestId(`category-row-${srcCatId}`)).toBeVisible();

    // Merge Src (50.00) into Dst (25.00) -> Dst becomes 75.00 and Src disappears!
    await page.getByTestId(`category-row-${srcCatId}`).hover();
    await page.getByTestId(`merge-cat-${srcCatId}`).click();
    await expect(page.getByTestId(`inline-merge-row-${srcCatId}`)).toBeVisible();
    await page.getByTestId('inline-merge-target-select').selectOption(dstCatId);
    await page.getByTestId('inline-merge-confirm').click();
    await expect(page.getByTestId(`category-row-${srcCatId}`)).toHaveCount(0);
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(7500);
    }).toPass();

    // #86: Inline Mini-Calculator Tooltip on Budgeted Cells (on Dst = 75.00)
    // 1) Clickable calc-op-add without blur + relative "+0.75" -> 75.75
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    const calcInput = page.locator('input.inline-budget-input');
    await expect(calcInput).toBeVisible();
    await expect(page.getByTestId('budget-calc-tooltip')).toBeVisible();
    await page.getByTestId('calc-op-add').click();
    await expect(calcInput).toBeFocused();
    await calcInput.type('0.75');
    await expect(page.getByTestId('budget-calc-preview')).toContainText('75.75');
    await saveScreenshot(page, '11-budget-calc-tooltip.png');
    await calcInput.press('Enter');
    await expect(page.getByTestId('budget-calc-tooltip')).toHaveCount(0);
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(7575);
    }).toPass();

    // 2) Relative subtraction "-0.25" -> 75.50
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('-0.25');
    await expect(page.getByTestId('budget-calc-preview')).toContainText('75.50');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(7550);
    }).toPass();

    // 3) Parenthesized expression "(50+20)/2" -> 35.00
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('(50+20)/2');
    await expect(page.getByTestId('budget-calc-preview')).toContainText('35.00');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(3500);
    }).toPass();

    // 4) Division by zero "/0" blocks commit; Esc cancels cleanly back to 35.00
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('/0');
    await expect(page.getByTestId('budget-calc-preview')).toContainText(/Division by zero|Invalid/i);
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(page.locator('input.inline-budget-input')).toBeVisible(); // blocked bad commit!
    await page.locator('input.inline-budget-input').press('Escape');
    await expect(page.getByTestId('budget-calc-tooltip')).toHaveCount(0);
    expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(3500);

    // 5) Explicit absolute negative "=-50" -> -50.00, and unchanged negative no-op Enter stays -50.00
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('=-50');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(-5000);
    }).toPass();

    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(page.locator('input.inline-budget-input')).toHaveCount(0);
    expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(-5000);

    // #95/#99: Exact ±0.01 stepping around 0.00 with zero half-cent flopping
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('0.00');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(0);
    }).toPass();

    for (const [expr, expectedCents] of [
      ['-0.01', -1],
      ['+0.01', 0],
      ['+0.01', 1],
      ['-0.01', 0],
    ]) {
      await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
      await page.locator('input.inline-budget-input').fill(expr);
      await page.locator('input.inline-budget-input').press('Enter');
      await expect(async () => {
        expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(
          expectedCents
        );
      }).toPass();
    }

    // Restore Dst to 75.00 for reload persistence assertion
    await page.getByTestId(`budgeted-cell-${dstCatId}`).click();
    await page.locator('input.inline-budget-input').fill('75.00');
    await page.locator('input.inline-budget-input').press('Enter');
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(7500);
    }).toPass();

    // Reload browser page and verify persistence from encrypted SQLite vault + localStorage column width
    await page.reload({ waitUntil: 'networkidle' });
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId('month-latest-btn').click();

    const persistedCatW = await page
      .getByTestId('budget-view')
      .evaluate((el) => parseFloat(getComputedStyle(el).getPropertyValue('--budget-cat-width')) || 0);
    expect(persistedCatW).toBeGreaterThanOrEqual(initialCatW + 60);

    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(targetBudgetedTestId).innerText())).toBe(
        newCellCents
      );
      expect(parseDisplayedCents(await page.getByTestId(`budgeted-cell-${dstCatId}`).innerText())).toBe(
        7500
      );
    }).toPass();

    // =========================================================================
    // 4. M5 REGISTER BOTTOM BAR, IN-ROW QUICK ADD, FX, INLINE SPLIT & SCHEDULED
    // =========================================================================
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();

    await sidebarAccounts.first().click();
    await expect(page.getByTestId('register-account-title')).toContainText(firstAccountName);

    // Confirm old top "+ New Transaction" button is gone and M5 bottom bar is present
    await expect(page.getByTestId('new-transaction-btn')).toHaveCount(0);
    await expect(page.getByTestId('register-bottom-bar')).toBeVisible();
    await expect(page.getByTestId('bottom-balance-equation')).toBeVisible();
    await expect(page.getByTestId('add-tx-inline-btn')).toBeVisible();
    await expect(page.getByTestId('add-transfer-inline-btn')).toBeVisible();
    await expect(page.getByTestId('scheduled-tx-toggle-btn')).toBeVisible();

    const initialAccountBalanceCents = parseDisplayedCents(
      await page.getByTestId('register-balance').innerText()
    );
    const initialTxCount = Number.parseInt(
      (await page.getByTestId('register-tx-count').innerText()).replace(/[^0-9]/g, ''),
      10
    );
    expect(initialTxCount).toBeGreaterThan(0);

    await saveScreenshot(page, '04-accounts-register.png');

    // Search filter & reset
    await page.getByTestId('tx-search-input').fill('ZZZ_NONEXISTENT_QUERY_99999');
    await expect(page.getByTestId('register-empty-row')).toBeVisible();
    await page.getByTestId('tx-search-clear-btn').click();
    await expect(page.locator('[data-testid^="tx-row-"]').first()).toBeVisible();

    // 4a. M5 In-Row Quick Add: Outflow with XSS probe + U->C->R toggle + delete
    const xssPayee = 'UAT_SwissBakery_<img src=x onerror=window.__hueyXss=1>';
    const secretMemo = 'UAT_SECRET_MEMO_9941';

    await page.getByTestId('add-tx-inline-btn').click();
    await expect(page.getByTestId('tx-quick-add-row')).toBeVisible();
    await page.getByTestId('qa-date-input').fill(`${latestMonthVal}-15`);
    await page.getByTestId('qa-payee-input').fill(xssPayee);
    await page.getByTestId('qa-memo-input').fill(secretMemo);
    await page.getByTestId('qa-outflow-input').fill('42.50');
    await page.getByTestId('qa-save-btn').click();
    await expect(page.getByTestId('tx-quick-add-row')).toHaveCount(0);

    expect(await page.evaluate(() => Boolean(window.__hueyXss))).toBe(false);

    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents - 4250
      );
    }).toPass();

    await page.getByTestId('tx-search-input').fill(secretMemo);
    const createdRow = page.locator('[data-testid^="tx-row-"]');
    await expect(createdRow).toHaveCount(1);
    await expect(createdRow.first()).toContainText('UAT_SwissBakery_');

    const clearedBtn = createdRow.first().locator('[data-testid^="tx-cleared-"]');
    await expect(clearedBtn).toHaveText('U');
    await clearedBtn.click();
    await expect(clearedBtn).toHaveText('C');
    await clearedBtn.click();
    await expect(clearedBtn).toHaveAttribute('data-cleared-state', 'Reconciled');
    await expect(clearedBtn).toHaveAttribute('aria-label', 'Reconciled');
    await expect(clearedBtn.locator('svg')).toHaveCount(1);

    await createdRow.first().click();
    await page.locator('[data-testid^="tx-inline-drawer-"] [data-testid^="tx-delete-"]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();
    await page.getByTestId('tx-search-clear-btn').click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents
      );
    }).toPass();

    // 4b. M4.5 Click Transaction Row -> Inline Expandable Quick-Add Sub-Transactions Drawer
    await page.getByTestId('add-tx-inline-btn').click();
    await page.getByTestId('qa-date-input').fill(`${latestMonthVal}-16`);
    await page.getByTestId('qa-payee-input').fill('UAT Migros Receipt');
    await page.getByTestId('qa-memo-input').fill('UAT_INLINE_DRAWER_881');
    await page.getByTestId('qa-outflow-input').fill('12.70');
    await page.getByTestId('qa-save-btn').click();
    await expect(page.getByTestId('tx-quick-add-row')).toHaveCount(0);

    await page.getByTestId('tx-search-input').fill('UAT_INLINE_DRAWER_881');
    const drawerTxRow = page.locator('[data-testid^="tx-row-"]').first();
    await expect(drawerTxRow).toBeVisible();
    // Click payee text to enter inline edit, then click Split to open inline sub-transaction editor
    await drawerTxRow.getByText('UAT Migros Receipt').click();
    await page.getByTestId('ie-split-btn').click();
    await expect(page.getByTestId('tx-inline-split-editor')).toBeVisible();
    // #104: Same-currency (CHF in CHF base) transaction must NOT show FX override clutter
    await expect(page.getByTestId('tx-fx-override')).toHaveCount(0);

    const inlineCatVals = await page
      .getByTestId('inline-split-cat-0')
      .locator('option')
      .evaluateAll((opts) => opts.map((o) => o.value).filter((v) => v && !v.startsWith('Category/__')));
    expect(inlineCatVals.length).toBeGreaterThanOrEqual(3);

    await page.getByTestId('inline-split-add-line').click();
    await page.getByTestId('inline-split-cat-0').selectOption(inlineCatVals[0]);
    await page.getByTestId('inline-split-amount-0').fill('5.00');
    await page.getByTestId('inline-split-memo-0').fill('Groceries');

    await page.getByTestId('inline-split-cat-1').selectOption(inlineCatVals[1]);
    await page.getByTestId('inline-split-amount-1').fill('6.50');
    await page.getByTestId('inline-split-memo-1').fill('Household Supplies');

    await page.getByTestId('inline-split-cat-2').selectOption(inlineCatVals[2]);
    await page.getByTestId('inline-split-amount-2').fill('1.20');
    await page.getByTestId('inline-split-memo-2').fill('GST Tax');

    await expect(page.getByTestId('inline-split-remaining')).toContainText('0.00');
    await saveScreenshot(page, '08-inline-split-drawer.png');

    await page.getByTestId('inline-split-save').click();
    await expect(page.getByTestId('tx-inline-split-editor')).toHaveCount(0);

    // Verify 3 persisted sub-rows auto-expanded right below the row
    const savedSplitRow = page.locator('[data-testid^="tx-row-"]').first();
    await expect(page.locator('[data-testid^="tx-split-subrow-"]')).toHaveCount(3);

    // Delete split transaction & restore
    await savedSplitRow.click();
    await page.locator('[data-testid^="tx-inline-drawer-"] [data-testid^="tx-delete-"]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();
    await page.getByTestId('tx-search-clear-btn').click();

    // 4c. Create SGD Account + M5 Inline Cross-Currency FX Transfer + Broker Split
    await page.getByTestId('sidebar-add-account-btn').click();
    await page.getByTestId('account-name-input').fill('UAT SGD Checking');
    await page.getByTestId('account-type-select').selectOption('Checking');
    await page.getByTestId('account-currency-select').selectOption('SGD');
    await page.getByTestId('account-scope-select').selectOption('on');
    await page.getByTestId('account-balance-input').fill('0.00');
    await page.getByTestId('account-submit-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();

    await expect(page.getByTestId('sidebar-scope-section-budget')).toContainText('UAT SGD Checking');
    const sgdSidebarBtn = sidebarAccounts.filter({ hasText: 'UAT SGD Checking' }).first();
    await expect(sgdSidebarBtn).toBeVisible();

    // Standalone Cross-Currency FX Transfer via M5 bottom bar "Make a transfer" (100 CHF -> 155 SGD @ 1.55)
    await sidebarAccounts.first().click();
    await page.getByTestId('add-transfer-inline-btn').click();
    await expect(page.getByTestId('tx-quick-add-row')).toBeVisible();
    const sgdOptVal = await page
      .getByTestId('qa-transfer-account-select')
      .locator('option')
      .evaluateAll((opts) => {
        const m = opts.find((o) => o.textContent.includes('UAT SGD Checking'));
        return m ? m.value : '';
      });
    expect(sgdOptVal.length).toBeGreaterThan(0);
    await page.getByTestId('qa-transfer-account-select').selectOption(sgdOptVal);
    await expect(page.getByTestId('qa-fx-panel')).toBeVisible();
    await page.getByTestId('qa-date-input').fill(`${latestMonthVal}-17`);
    await page.getByTestId('qa-outflow-input').fill('100.00');
    await page.getByTestId('qa-fx-rate-input').fill('1.55');
    await expect(page.getByTestId('qa-fx-target-input')).toHaveValue('155.00');
    await page.getByTestId('qa-memo-input').fill('UAT_DIRECT_FX_TRANSFER');
    await page.getByTestId('qa-save-btn').click();
    await expect(page.getByTestId('tx-quick-add-row')).toHaveCount(0);

    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents - 10000
      );
    }).toPass();
    await sgdSidebarBtn.click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        15500
      );
    }).toPass();

    // Delete FX transfer & verify both legs restore
    await sidebarAccounts.first().click();
    await page.getByTestId('tx-search-input').fill('UAT_DIRECT_FX_TRANSFER');
    await page.locator('[data-testid^="tx-row-"]').first().click();
    await page.locator('[data-testid^="tx-inline-drawer-"] [data-testid^="tx-delete-"]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();
    await page.getByTestId('tx-search-clear-btn').click();

    // Cross-Currency Broker Split via In-Row Quick Add (-1000 CHF = -990 CHF -> +1504.80 SGD @ 1.52 + -10 CHF Wise Fee)
    await page.getByTestId('add-tx-inline-btn').click();
    await page.getByTestId('qa-date-input').fill(`${latestMonthVal}-18`);
    await page.getByTestId('qa-payee-input').fill('Wise Transfer');
    await page.getByTestId('qa-memo-input').fill('UAT_BROKER_FX_SPLIT');
    await page.getByTestId('qa-outflow-input').fill('1000.00');
    await page.getByTestId('qa-split-toggle').click();
    await expect(page.getByTestId('qa-split-panel')).toBeVisible();

    const qaSgdTransferOpt = await page
      .getByTestId('qa-split-kind-0')
      .locator('option')
      .evaluateAll((opts) => {
        const m = opts.find((o) => o.textContent.includes('UAT SGD Checking'));
        return m ? m.value : '';
      });
    expect(qaSgdTransferOpt).toContain('transfer:');
    await page.getByTestId('qa-split-kind-0').selectOption(qaSgdTransferOpt);
    await page.getByTestId('qa-split-amount-0').fill('990.00');
    await expect(page.getByTestId('qa-split-fx-0')).toBeVisible();
    await page.getByTestId('qa-split-fx-rate-0').fill('1.52');
    await expect(page.getByTestId('qa-split-fx-target-0')).toHaveValue('1504.80');

    await page.getByTestId('qa-split-cat-1').selectOption(inlineCatVals[0]);
    await page.getByTestId('qa-split-amount-1').fill('10.00');
    await page.getByTestId('qa-split-payee-1').fill('Wise');
    await page.getByTestId('qa-split-memo-1').fill('FX Broker Fee');
    await expect(page.getByTestId('qa-split-remaining')).toContainText('0.00');

    await page.getByTestId('qa-save-btn').click();
    await expect(page.getByTestId('tx-quick-add-row')).toHaveCount(0);

    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents - 100000
      );
    }).toPass();
    await sgdSidebarBtn.click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        150480
      );
    }).toPass();

    // Delete broker split & verify BOTH CHF and SGD restore cleanly
    await sidebarAccounts.first().click();
    await page.getByTestId('tx-search-input').fill('UAT_BROKER_FX_SPLIT');
    await page.locator('[data-testid^="tx-row-"]').first().click();
    await page.locator('[data-testid^="tx-inline-drawer-"] [data-testid^="tx-delete-"]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();
    await page.getByTestId('tx-search-clear-btn').click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents
      );
    }).toPass();

    // Delete temporary UAT SGD Checking account via Edit Account modal case-sensitive confirmation (#471)
    await sgdSidebarBtn.click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(0);
    }).toPass();
    await expect(page.getByTestId('delete-account-btn')).toHaveCount(0);
    await page.getByTestId('edit-account-btn').click();
    await page.getByTestId('delete-account-expand-btn').click();
    await expect(page.getByTestId('confirm-delete-account-btn')).toBeDisabled();
    await page.getByTestId('delete-account-confirm-input').fill('uat sgd checking');
    await expect(page.getByTestId('confirm-delete-account-btn')).toBeDisabled();
    await page.getByTestId('delete-account-confirm-input').fill('UAT SGD Checking');
    await expect(page.getByTestId('confirm-delete-account-btn')).toBeEnabled();
    await page.getByTestId('confirm-delete-account-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();

    // 4d. M5 Scheduled Transactions (+ Add Scheduled -> Enter Now -> Date Advances -> Cleanup)
    await sidebarAccounts.first().click();
    await page.getByTestId('scheduled-tx-toggle-btn').click();
    await expect(page.getByTestId('scheduled-tx-panel')).toBeVisible();

    await page.getByTestId('add-scheduled-btn').click();
    await page.getByTestId('sched-type-outflow').click();
    await page.getByTestId('sched-date-input').fill('2025-10-01');
    await page.getByTestId('sched-frequency-select').selectOption('Monthly');
    await page.getByTestId('sched-amount-input').fill('75.00');
    await page.getByTestId('sched-payee-input').fill('UAT_SCHED_RENT');
    await page.getByTestId('sched-memo-input').fill('UAT_SCHED_MEMO_55');
    await page.getByTestId('sched-submit-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();

    const schedRow = page.locator('[data-testid^="sched-row-"]').filter({ hasText: 'UAT_SCHED_RENT' }).first();
    await expect(schedRow).toBeVisible();
    await expect(schedRow).toContainText('2025-10-01');

    // Capture Screenshot 09: Register Bottom Bar + Scheduled Transactions Panel
    await saveScreenshot(page, '09-register-scheduled.png');

    // Click Enter Now -> balance drops by 75.00 CHF AND next scheduled date advances to 2025-11-01!
    await schedRow.locator('[data-testid^="sched-enter-"]').click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents - 7500
      );
    }).toPass();
    await expect(schedRow).toContainText('2025-11-01');

    // Delete scheduled item & entered transaction so balances return to baseline
    await schedRow.locator('[data-testid^="sched-delete-"]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();

    await page.getByTestId('tx-search-input').fill('UAT_SCHED_MEMO_55');
    await page.locator('[data-testid^="tx-row-"]').first().click();
    await page.locator('[data-testid^="tx-inline-drawer-"] [data-testid^="tx-delete-"]').click();
    await page.getByTestId('confirm-ok-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();
    await page.getByTestId('tx-search-clear-btn').click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        initialAccountBalanceCents
      );
    }).toPass();

    // =========================================================================
    // 5. MERGE SGD legacy budget (2015–2026) + SIDEBAR SCROLL PRESERVATION + M4 ANALYTICS
    // =========================================================================
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-view')).toBeVisible();

    const vaultSgdItem = page
      .locator('[data-testid^="vault-ynab-item-"]')
      .filter({ hasText: 'SGD' })
      .first();
    await expect(vaultSgdItem).toBeVisible();
    await vaultSgdItem.locator('button[data-testid^="vault-ynab-import-btn-"]').click();
    await expect(page.getByTestId('budget-view')).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId('sidebar-scope-budget')).toBeVisible();

    // M5 #58 Sidebar Scroll Preservation Test: expand closed accounts so sidebar overflows,
    // scroll down, click an account, and assert scrollTop does NOT snap back to 0!
    await page.getByTestId('sidebar-scope-closed').click();
    const scrollInfo = await page.evaluate(() => {
      const el = document.querySelector('.sidebar-accounts-scroll');
      if (!el) return { found: false, maxScroll: 0 };
      const maxScroll = el.scrollHeight - el.clientHeight;
      el.scrollTop = Math.min(180, maxScroll);
      return { found: true, maxScroll, setScroll: el.scrollTop };
    });
    expect(scrollInfo.found).toBe(true);
    expect(scrollInfo.maxScroll).toBeGreaterThan(50);

    // Click an account while scrolled down
    await page.locator('[data-testid^="sidebar-closed-account-"]').first().click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    const scrollAfterClick = await page.evaluate(() => {
      const el = document.querySelector('.sidebar-accounts-scroll');
      return el ? el.scrollTop : 0;
    });
    expect(scrollAfterClick).toBeGreaterThan(20);
    await page.getByTestId('sidebar-scope-closed').click(); // collapse closed accounts back

    // M4 Full All-Time Analytics (2015–2026, zero 24M cap) + Net Worth Over Time SVG Chart
    await page.getByTestId('nav-reports').click();
    await expect(page.getByTestId('reports-view')).toBeVisible();
    await page.getByTestId('reports-timeframe-trigger').click();
    await expect(page.getByTestId('reports-tf-popover')).toBeVisible();
    await page.getByTestId('reports-tf-preset-all').click();

    // Verify active preset button contrast inside popover
    const activeBtnColor = await page
      .getByTestId('reports-tf-preset-all')
      .evaluate((el) => getComputedStyle(el).color);
    expect(activeBtnColor).toBe('rgb(255, 255, 255)');
    await page.getByTestId('reports-tf-done').click();

    // Verify full 2015/2016–2026 range (NOT truncated to 24 months!)
    await expect(page.getByTestId('reports-view')).toContainText(/2015|2016/);

    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('report-total-income').innerText())).toBeGreaterThan(0);
      expect(parseDisplayedCents(await page.getByTestId('report-total-expense').innerText())).toBeGreaterThan(0);
    }).toPass();

    // Verify CHART 01: Net Worth Over Time SVG renders paths + zero tick overlap + interactive hover crosshair (#68)
    const nwSvg = page.getByTestId('net-worth-svg');
    await expect(nwSvg).toBeVisible();
    const nwPathCount = await nwSvg.locator('path').count();
    expect(nwPathCount).toBeGreaterThanOrEqual(2);
    await assertNoSvgXAxisOverlap(nwSvg);

    const nwBox = await nwSvg.boundingBox();
    expect(nwBox).not.toBeNull();
    await page.mouse.move(nwBox.x + nwBox.width * 0.55, nwBox.y + nwBox.height * 0.5);
    const hoverReadout = page.getByTestId('net-worth-hover-readout');
    await expect(hoverReadout).toBeVisible();
    await expect(hoverReadout).toContainText(/Net Worth/i);
    await expect(hoverReadout).toContainText(/On-Budget/i);

    // Capture Screenshot 05 while Net Worth hover crosshair + tooltip are active!
    await saveScreenshot(page, '05-analytics-reports.png');

    // Verify hover tooltip hides cleanly on mouseleave
    await page.mouse.move(10, 10);
    await expect(hoverReadout).toBeHidden();

    // Verify CHART 02: Income vs Expense SVG renders non-zero bars + zero tick overlap
    const ieSvg = page.getByTestId('income-expense-svg');
    await expect(ieSvg).toBeVisible();
    const nonZeroBarCount = await ieSvg.evaluate((svg) => {
      return [...svg.querySelectorAll('rect')].filter(
        (r) => Number.parseFloat(r.getAttribute('height') || '0') > 0
      ).length;
    });
    expect(nonZeroBarCount).toBeGreaterThan(0);
    await assertNoSvgXAxisOverlap(ieSvg);

    // =========================================================================
    // 5b. M8/M9 INVESTMENT ASSET ALLOCATION, UNITS × PRICE & FORMULA REBALANCING
    // =========================================================================
    await page.getByTestId('reports-tab-allocation').click();
    await expect(page.getByTestId('allocation-view')).toBeVisible();
    await expect(page.getByTestId('alloc-kpi-strip')).toBeVisible();
    await expect(page.getByTestId('alloc-fixed-variable-split')).toBeVisible();
    await expect(page.getByTestId('alloc-kind-summary')).toBeVisible();

    // Add a custom Fixed asset type ("T-Bills") with explicit "0" formula
    await page.getByTestId('alloc-add-class-btn').click();
    await page.getByTestId('asset-class-name-input').fill('T-Bills');
    await page.getByTestId('asset-class-kind-select').selectOption('fixed');
    await page.getByTestId('asset-class-target-input').fill('0');
    await page.getByTestId('asset-class-submit-btn').click();
    await expect(page.getByTestId('modal-root')).toBeHidden();
    await expect(page.getByTestId('alloc-targets-table')).toContainText('T-Bills');

    // M9: Add a multi-currency Units × Unit Price holding (USD GRAB: 2485 × $4.85 = $12,052.25)
    // Pick an off-budget account other than CPF Ordinary so CPF Ordinary stays dedicated to its 100% account_balance holding.
    const nonCpfCard = page
      .locator('[data-testid^="alloc-account-card-"]')
      .filter({ hasNotText: 'CPF Ordinary' })
      .first();
    await expect(nonCpfCard).toBeVisible();
    await nonCpfCard.locator('[data-testid^="alloc-add-holding-"]').click();
    await expect(page.getByTestId('alloc-holding-form')).toBeVisible();
    await page.getByTestId('holding-name-input').fill('Grab Holdings');
    await page.getByTestId('holding-ticker-input').fill('GRAB');
    const equitiesOpt = await page
      .getByTestId('holding-class-select')
      .locator('option')
      .evaluateAll((opts) => opts.find((o) => /Equities/i.test(o.textContent || ''))?.value || '');
    expect(equitiesOpt.length).toBeGreaterThan(0);
    await page.getByTestId('holding-class-select').selectOption(equitiesOpt);
    await page.getByTestId('holding-currency-select').selectOption('USD');
    await page.getByTestId('holding-units-input').fill('2485');
    await page.getByTestId('holding-unit-price-input').fill('4.85');
    await expect(page.getByTestId('holding-value-input')).toHaveValue('12052.25');
    await page.getByTestId('holding-save-btn').click();
    await expect(page.getByTestId('alloc-holding-form')).toHaveCount(0);
    await expect(page.getByTestId('allocation-view')).toContainText('GRAB');
    const grabHoldingRow = page.locator('tr.holding-row', { hasText: 'GRAB' }).first();
    await expect(grabHoldingRow.locator('[data-testid^="holding-units-"]')).toContainText('2,485');
    await expect(grabHoldingRow.locator('[data-testid^="holding-unit-price-"]')).toContainText('4.85');

    // Add a 100% account-balance-synced holding (CPF Ordinary -> Social Security / CPF)
    const cpfCard = page
      .locator('[data-testid^="alloc-account-card-"]')
      .filter({ hasText: 'CPF Ordinary' })
      .first();
    await expect(cpfCard).toBeVisible();
    await cpfCard.locator('[data-testid^="alloc-add-holding-"]').click();
    await expect(page.getByTestId('alloc-holding-form')).toBeVisible();
    await page.getByTestId('holding-valuation-mode').selectOption('account_balance');
    await page.getByTestId('holding-name-input').fill('CPF OA Balance');
    const cpfOpt = await page
      .getByTestId('holding-class-select')
      .locator('option')
      .evaluateAll((opts) => opts.find((o) => /CPF|Social Security/i.test(o.textContent || ''))?.value || '');
    expect(cpfOpt.length).toBeGreaterThan(0);
    await page.getByTestId('holding-class-select').selectOption(cpfOpt);
    await page.getByTestId('holding-save-btn').click();
    await expect(page.getByTestId('alloc-holding-form')).toHaveCount(0);
    await expect(cpfCard).toContainText(/Social Security|CPF/i);

    // Verify Total Portfolio > 0 and stacked SVG renders non-zero segments
    const allocTotalCents = parseDisplayedCents(
      await page.getByTestId('alloc-total-portfolio').innerText()
    );
    expect(allocTotalCents).toBeGreaterThan(1000000);
    const stackedSegs = await page.getByTestId('alloc-stacked-svg').locator('rect').count();
    expect(stackedSegs).toBeGreaterThan(0);

    // M9: Flexible Formula ("110 - age" + "0" + blank Auto-split) + dynamic Age 35 -> 45 shift
    await page.getByTestId('alloc-age-input').fill('35');
    await page.getByTestId(`alloc-formula-input-${equitiesOpt}`).fill('110 - age');
    // Set non-core classes to "0" so remaining 25% auto-splits cleanly across Bonds / CPF / Cash
    const formulaInputs = page.locator('[data-testid^="alloc-formula-input-"]');
    const fCount = await formulaInputs.count();
    for (let i = 0; i < fCount; i++) {
      const inp = formulaInputs.nth(i);
      const tid = (await inp.getAttribute('data-testid')) || '';
      const cid = tid.replace('alloc-formula-input-', '');
      if (cid === equitiesOpt) continue;
      const rowText = await page.getByTestId(`alloc-class-row-${cid}`).innerText();
      if (/Real Estate|Alternatives|T-Bills/i.test(rowText)) {
        await inp.fill('0');
      } else {
        await inp.fill('');
      }
    }

    // At age 35: Global Equities = 75.0%, blank rows show "Auto", total = 100.0%
    await expect(page.getByTestId(`alloc-target-eval-${equitiesOpt}`)).toContainText('75.0%');
    await expect(page.getByTestId(`alloc-target-eval-${cpfOpt}`)).toContainText(/Auto/i);
    await expect(page.getByTestId('alloc-target-sum')).toContainText('100.0%');

    // Change age 35 -> 45: Global Equities shifts live to 65.0%, total stays 100.0%
    await page.getByTestId('alloc-age-input').fill('45');
    await expect(page.getByTestId(`alloc-target-eval-${equitiesOpt}`)).toContainText('65.0%');
    await expect(page.getByTestId('alloc-target-sum')).toContainText('100.0%');

    // Save targets and wait for button to settle back to "Save Targets"
    await page.getByTestId('alloc-save-targets-btn').click();
    await expect(page.getByTestId('alloc-save-targets-btn')).toHaveText('Save Targets');

    // Fill New Cash = 5000 and wait for debounced INVEST CASH / rebalance actions to settle
    await page.getByTestId('alloc-new-cash-input').fill('5000');
    await expect(page.getByTestId('alloc-rebalance-plan')).toContainText(/INVEST CASH/i);
    await expect(page.locator('[data-testid^="rebal-action-"]').first()).toBeVisible();

    // Capture Screenshot 13: Settled M9 Asset Allocation, Formula Auto-Split & Rebalance Plan
    await saveScreenshot(page, '13-asset-allocation.png');

    // Switch back to Cash Flow & Net Worth tab cleanly
    await page.getByTestId('reports-tab-cashflow').click();
    await expect(page.getByTestId('net-worth-svg')).toBeVisible();

    // =========================================================================
    // 6. M7 FROZEN HISTORICAL FX VS LIVE NET WORTH + #73 OUTFLOW POPOVER + LOCK/REKEY
    // =========================================================================
    // First record historical Budget KPIs (CHF+SGD merged) AND test #73 Outflow Breakdown Popover
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await expect(page.getByTestId('month-header-2026-11')).toBeVisible();

    const preLiveFxTbbCents = parseDisplayedCents(await page.getByTestId('kpi-tbb').innerText());
    const preLiveFxBudgetedCents = parseDisplayedCents(
      await page.getByTestId('kpi-budgeted').innerText()
    );
    const preLiveFxNetWorthCents = parseDisplayedCents(
      await page.getByTestId('sidebar-net-worth').innerText()
    );

    // #73: Click a non-zero Outflows cell -> verify floating popover + Jump to Register
    const nonZeroOutflowBtn = page.locator('button[data-outflow-cell="1"]').first();
    await expect(nonZeroOutflowBtn).toBeVisible();
    await nonZeroOutflowBtn.click();
    const outflowPopover = page.getByTestId('outflow-detail-popover');
    await expect(outflowPopover).toBeVisible();
    await expect(page.getByTestId('outflow-popover-total')).toBeVisible();
    await expect(page.getByTestId('outflow-popover-row-0')).toBeVisible();
    await saveScreenshot(page, '10-budget-outflow-popover.png');

    // Click row / open register button to jump straight to that account's register
    await page.getByTestId('outflow-popover-open-register').first().click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();

    // #104: Subtle Frozen FX Override on a foreign-currency (SGD) transaction in CHF-base ledger
    const foreignTxRow = page.locator('[data-testid^="tx-row-"]').first();
    await expect(foreignTxRow).toBeVisible();
    await foreignTxRow.locator('td.col-date').click();
    await expect(page.getByTestId('tx-fx-override')).toBeVisible();
    const fxOverrideInput = page.getByTestId('tx-fx-override-input');
    const fxOverrideEquiv = page.getByTestId('tx-fx-override-equiv');
    const origEquivText = (await fxOverrideEquiv.innerText()).trim();
    const origFxRateStr = (await fxOverrideInput.inputValue()).trim();
    const nextFxRateStr = Math.abs(Number.parseFloat(origFxRateStr) - 0.7) < 0.001 ? '0.7200' : '0.7000';
    await fxOverrideInput.fill(nextFxRateStr);
    await expect(fxOverrideEquiv).not.toHaveText(origEquivText);
    await saveScreenshot(page, '12-tx-fx-override.png');
    await page.getByTestId('tx-fx-override-save').click();
    await expect(page.getByTestId('toast-root')).toContainText(/FX/i);

    // Re-capture post-override frozen Budget KPIs right before testing live FX refresh immunity
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    const frozenTbbBeforeLiveFX = parseDisplayedCents(await page.getByTestId('kpi-tbb').innerText());
    const frozenBudgetedBeforeLiveFX = parseDisplayedCents(
      await page.getByTestId('kpi-budgeted').innerText()
    );

    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-view')).toBeVisible();

    await expect(page.getByTestId('vault-info-name')).toBeVisible();
    await expect(page.getByTestId('vault-info-cipher')).toHaveCount(0);
    await expect(page.getByTestId('vault-info-path')).toContainText(dataDir);
    await expect(page.getByTestId('vault-fx-card')).toBeVisible();
    await expect(page.getByTestId('base-currency-select')).toHaveValue('CHF');
    await expect(page.getByTestId('settings-open-assets-btn')).toBeVisible();

    // Navigate from Settings directly to Assets for live FX refresh
    await page.getByTestId('settings-open-assets-btn').click();
    await expect(page.getByTestId('assets-view')).toBeVisible();

    // M4/M7 Live FX Refresh (mock online 200 OK -> SGD = 1 / 1.50 = 0.666667 -> CHF 0.6667)
    // Must update live Net Worth while leaving historical Budget TBB & Budgeted 100% UNCHANGED!
    fxServerOffline = false;
    await page.getByTestId('assets-refresh-all-btn').click();
    await expect(page.getByTestId('asset-row-SGD')).toContainText('CHF 0.6667');
    await expect(page.getByTestId('assets-refresh-all-btn')).toBeEnabled();
    await expect(page.getByTestId('assets-refresh-all-btn')).toHaveText('Refresh All Prices & FX');

    // Verify Net Worth updated with new live SGD FX rate
    await expect(async () => {
      const postLiveFxNetWorthCents = parseDisplayedCents(
        await page.getByTestId('sidebar-net-worth').innerText()
      );
      expect(postLiveFxNetWorthCents).not.toBe(preLiveFxNetWorthCents);
    }).toPass();

    // Verify historical Budget TBB & Budgeted did NOT shift by even 1 cent (frozen historical fx_rate!)
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('kpi-tbb').innerText())).toBe(
        frozenTbbBeforeLiveFX
      );
      expect(parseDisplayedCents(await page.getByTestId('kpi-budgeted').innerText())).toBe(
        frozenBudgetedBeforeLiveFX
      );
    }).toPass();

    // M4 Offline Fallback (mock 503 -> preserves cached 0.6667 without clobbering!)
    await page.getByTestId('nav-assets').click();
    await expect(page.getByTestId('assets-view')).toBeVisible();
    fxServerOffline = true;
    allowExpectedRpcError = true;
    await page.getByTestId('assets-refresh-all-btn').click();
    await expect(page.getByTestId('asset-row-SGD')).toContainText('CHF 0.6667');
    allowExpectedRpcError = false;
    fxServerOffline = false;

    // Base Currency switch in Settings (CHF -> USD -> CHF)
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-view')).toBeVisible();
    await page.getByTestId('base-currency-select').selectOption('USD');
    await page.getByTestId('base-currency-save-btn').click();
    await expect(page.getByTestId('sidebar-base-currency')).toContainText('USD');
    await expect(page.getByTestId('base-currency-save-btn')).toBeEnabled();
    await page.getByTestId('base-currency-select').selectOption('CHF');
    await page.getByTestId('base-currency-save-btn').click();
    await expect(page.getByTestId('sidebar-base-currency')).toContainText('CHF');
    await expect(page.getByTestId('base-currency-save-btn')).toBeEnabled();

    await saveScreenshot(page, '06-vault-security.png');

    // Lock Vault -> Splash Screen Branch A detects existing compatible vault
    await page.getByTestId('sidebar-lock-btn').click();
    await expect(page.getByTestId('splash-screen')).toBeVisible();
    await expect(page.getByTestId('splash-unlock-branch')).toBeVisible();
    await expect(page.getByTestId('detected-vault-card-0')).toBeVisible();
    await expect(page.getByTestId('splash-scan-steps')).not.toContainText(/CHECKING/i);

    await saveScreenshot(page, '07-splash-unlock.png');

    // Wrong password rejected
    allowExpectedRpcError = true;
    await page.getByTestId('unlock-password-input').fill(WRONG_PASSWORD);
    await page.getByTestId('unlock-vault-btn').click();
    await expect(page.getByTestId('unlock-error')).toBeVisible();
    allowExpectedRpcError = false;

    // Correct password unlocks cleanly
    await page.getByTestId('unlock-password-input').fill(OLD_PASSWORD);
    await page.getByTestId('unlock-vault-btn').click();
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId('month-latest-btn').click();
    const preRekeyCellCents = parseDisplayedCents(
      await page.getByTestId(targetBudgetedTestId).innerText()
    );

    // Re-key vault password (OLD_PASSWORD -> NEW_PASSWORD)
    await page.getByTestId('nav-vault').click();
    await expect(page.getByTestId('vault-view')).toBeVisible();
    await page.getByTestId('cp-current-input').fill(OLD_PASSWORD);
    await page.getByTestId('cp-new-input').fill(NEW_PASSWORD);
    await page.getByTestId('cp-confirm-input').fill(NEW_PASSWORD);
    await page.getByTestId('cp-submit-btn').click();
    await expect(page.getByTestId('cp-success')).toBeVisible();

    // Lock Vault -> old password rejected, new password unlocks with all data intact
    await page.getByTestId('sidebar-lock-btn').click();
    await expect(page.getByTestId('splash-unlock-branch')).toBeVisible();

    allowExpectedRpcError = true;
    await page.getByTestId('unlock-password-input').fill(OLD_PASSWORD);
    await page.getByTestId('unlock-vault-btn').click();
    await expect(page.getByTestId('unlock-error')).toBeVisible();
    allowExpectedRpcError = false;

    await page.getByTestId('unlock-password-input').fill(NEW_PASSWORD);
    await page.getByTestId('unlock-vault-btn').click();
    await expect(page.getByTestId('app-shell')).toBeVisible();
    await expect(page.getByTestId('sidebar-scope-section-budget')).toContainText('UOB One');
    await page.getByTestId('nav-budget').click();
    await expect(page.getByTestId('budget-view')).toBeVisible();
    await page.getByTestId('month-latest-btn').click();
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId(targetBudgetedTestId).innerText())).toBe(
        preRekeyCellCents
      );
    }).toPass();

    // =========================================================================
    // 6b. M10 AGENTIC HUEY-CLI + REAL-TIME LIVE VAULT SYNC (NO MANUAL RELOAD!)
    // =========================================================================
    const liveSyncBadge = page.getByTestId('live-sync-indicator');
    await expect(liveSyncBadge).toBeVisible();
    const seqBeforeBudgetCli = Number.parseInt(
      (await liveSyncBadge.getAttribute('data-sync-seq')) || '0',
      10
    );
    const focalMonthForCli = await getFocalMonth();
    const targetCatIdForCli = targetBudgetedTestId.replace('budgeted-cell-', '');

    // Invoke real huey-cli to add +25.00 to the category budget via HUEY_PASSPHRASE env
    const cliBudgetOut = execFileSync(
      cliBinPath,
      [
        '--vault',
        vaultFilePath,
        'budget',
        'set',
        '--month',
        focalMonthForCli,
        '--category',
        targetCatIdForCli,
        '--delta',
        '25.00',
      ],
      {
        cwd: REPO_ROOT,
        env: { ...process.env, HUEY_PASSPHRASE: NEW_PASSWORD },
        encoding: 'utf8',
      }
    );
    expect(JSON.parse(cliBudgetOut).ok).toBe(true);

    // Assert live DOM updates automatically (ZERO reload / ZERO click!)
    await expect(async () => {
      const seqNow = Number.parseInt(
        (await liveSyncBadge.getAttribute('data-sync-seq')) || '0',
        10
      );
      expect(seqNow).toBeGreaterThan(seqBeforeBudgetCli);
      expect(parseDisplayedCents(await page.getByTestId(targetBudgetedTestId).innerText())).toBe(
        preRekeyCellCents + 2500
      );
    }).toPass({ timeout: 10_000 });

    // Switch to first CHF account register and invoke huey-cli transactions add
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await page.locator('[data-testid^="sidebar-account-"]', { hasText: firstAccountName }).first().click();
    await expect(page.getByTestId('register-account-title')).toContainText(firstAccountName);
    const preCliAccBalCents = parseDisplayedCents(
      await page.getByTestId('register-balance').innerText()
    );
    const seqBeforeTxCli = Number.parseInt(
      (await liveSyncBadge.getAttribute('data-sync-seq')) || '0',
      10
    );

    const cliTxOut = execFileSync(
      cliBinPath,
      [
        '--vault',
        vaultFilePath,
        'transactions',
        'add',
        '--account',
        firstAccountName,
        '--amount',
        '-18.75',
        '--date',
        '2026-11-20',
        '--payee',
        'CLI_Agent_Coffee',
        '--memo',
        'M10_LIVE_SYNC_TX',
        '--cleared',
        'Cleared',
      ],
      {
        cwd: REPO_ROOT,
        env: { ...process.env, HUEY_PASSPHRASE: NEW_PASSWORD },
        encoding: 'utf8',
      }
    );
    expect(JSON.parse(cliTxOut).ok).toBe(true);

    // Assert live register auto-updates with exact -18.75 balance delta & new row (ZERO reload!)
    await expect(async () => {
      const seqNow = Number.parseInt(
        (await liveSyncBadge.getAttribute('data-sync-seq')) || '0',
        10
      );
      expect(seqNow).toBeGreaterThan(seqBeforeTxCli);
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        preCliAccBalCents - 1875
      );
    }).toPass({ timeout: 10_000 });
    await expect(page.getByTestId('register-tbody')).toContainText('CLI_Agent_Coffee');
    await expect(page.getByTestId('register-tbody')).toContainText('M10_LIVE_SYNC_TX');

    // Capture Screenshot 14: M10 Live Sync auto-updated register + LIVE SYNC indicator
    await saveScreenshot(page, '14-m10-live-sync.png');

    // =========================================================================
    // 6c. M11 STARLARK IMPORT PARSER PLUGINS (STUDIO, DRY-RUN, IMPORT, DUP, CLI)
    // =========================================================================
    const preM11AccBalCents = parseDisplayedCents(
      await page.getByTestId('register-balance').innerText()
    );

    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('parsers-view')).toBeVisible();
    await expect(page.getByTestId('parsers-list-empty')).toBeVisible();

    // Starter templates: HTML -> PDF -> CSV
    await page.getByTestId('parser-tpl-html').click();
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/html_tables/);
    await page.getByTestId('parser-tpl-pdf').click();
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/regex_findall/);
    await page.getByTestId('parser-tpl-csv').click();
    await expect(page.getByTestId('parser-script-input')).toHaveValue(/csv_parse_dicts/);

    // Select target account in editor & workbench matching firstAccountName
    const targetAccOptionVal = await page
      .getByTestId('workbench-account-select')
      .locator('option', { hasText: firstAccountName })
      .first()
      .getAttribute('value');
    expect(targetAccOptionVal).toBeTruthy();
    await page.getByTestId('parser-account-select').selectOption(targetAccOptionVal);
    await page.getByTestId('workbench-account-select').selectOption(targetAccOptionVal);

    const sampleCsvM11 = [
      'Date,Payee,Memo,Amount,ID',
      '2026-11-21,UAT_Starlark_Grocer,M11_STARLARK_MEMO_1,-42.50,EXT-M11-001',
      '2026-11-22,UAT_Starlark_Salary,M11_STARLARK_MEMO_2,150.00,EXT-M11-002',
    ].join('\n');
    await page.getByTestId('parser-raw-input').fill(sampleCsvM11);

    // Starlark syntax/runtime error handling in sandboxed Preview Parse
    await page.getByTestId('parser-script-input').fill('def parse(content, meta):\n    return 1 / 0\n');
    allowExpectedRpcError = true;
    await page.getByTestId('parser-preview-btn').click();
    await expect(page.getByTestId('parser-preview-errors')).toBeVisible();
    allowExpectedRpcError = false;

    // Restore CSV starter template, name & save the Starlark parser
    await page.getByTestId('parser-tpl-csv').click();
    await page.getByTestId('parser-name-input').fill('UAT_Swiss_CSV_Parser');
    await page.getByTestId('parser-desc-input').fill('M11 E2E Swiss CSV statement parser');
    await page.getByTestId('parser-account-select').selectOption(targetAccOptionVal);
    await page.getByTestId('parser-save-btn').click();
    await expect(page.locator('[data-testid^="parser-item-"]')).toHaveCount(1);
    await expect(page.locator('[data-testid^="parser-item-"]').first()).toContainText(
      'UAT_Swiss_CSV_Parser'
    );

    // Dry-run Preview Parse: 2 valid rows, 0 duplicates, ZERO DB writes before import!
    await page.getByTestId('parser-raw-input').fill(sampleCsvM11);
    await page.getByTestId('parser-preview-btn').click();
    await expect(page.getByTestId('parser-preview-results')).toBeVisible();
    await expect(page.getByTestId('parser-preview-count')).toHaveText('2');
    await expect(page.getByTestId('parser-preview-dups')).toHaveText('0');
    await expect(page.getByTestId('parser-preview-row-0')).toContainText('UAT_Starlark_Grocer');
    await expect(page.getByTestId('parser-preview-row-1')).toContainText('UAT_Starlark_Salary');

    // Verify ZERO DB writes after Preview Parse
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await page.locator('[data-testid^="sidebar-account-"]', { hasText: firstAccountName }).first().click();
    await expect(page.getByTestId('register-account-title')).toContainText(firstAccountName);
    expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
      preM11AccBalCents
    );
    await expect(page.getByTestId('register-tbody')).not.toContainText('UAT_Starlark_Grocer');

    // Return to Parsers view and commit via Import Transactions
    await page.getByTestId('nav-parsers').click();
    await expect(page.getByTestId('parsers-view')).toBeVisible();
    await page.getByTestId('workbench-account-select').selectOption(targetAccOptionVal);
    await page.getByTestId('parser-raw-input').fill(sampleCsvM11);
    await page.getByTestId('parser-preview-btn').click();
    await expect(page.getByTestId('parser-import-btn')).toBeEnabled();
    await page.getByTestId('parser-import-btn').click();

    await expect(page.getByTestId('parser-import-result')).toContainText(/Imported\s+2\s+transactions/i);
    // Preview clears immediately after import so no stale DUP rows linger
    await expect(page.locator('.parser-preview-wrap')).toHaveCount(0);
    // Re-previewing the same raw statement now detects both rows as DUP
    await page.getByTestId('parser-preview-btn').click();
    await expect(page.getByTestId('parser-preview-dups')).toHaveText('2');
    await expect(page.getByTestId('parser-dup-badge')).toHaveCount(2);

    // Capture Screenshot 15: Settled 1440x900 Starlark Parser Studio + Workbench preview table
    await saveScreenshot(page, '15-starlark-parsers.png');

    // Idempotency: re-importing with Skip duplicates checked imports 0 and skips 2
    await expect(page.getByTestId('parser-skip-dups')).toBeChecked();
    await page.getByTestId('parser-import-btn').click();
    await expect(page.getByTestId('parser-import-result')).toContainText(/Imported\s+0\s+transactions/i);
    await expect(page.getByTestId('parser-import-result')).toContainText(/Skipped\s+2\s+rows/i);

    // Verify register balances updated by exact +107.50 (-42.50 + 150.00 = +10750 cents)
    await page.getByTestId('nav-accounts').click();
    await expect(page.getByTestId('accounts-view')).toBeVisible();
    await page.locator('[data-testid^="sidebar-account-"]', { hasText: firstAccountName }).first().click();
    await expect(page.getByTestId('register-account-title')).toContainText(firstAccountName);
    await expect(async () => {
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        preM11AccBalCents + 10750
      );
    }).toPass();
    await expect(page.getByTestId('register-tbody')).toContainText('UAT_Starlark_Grocer');
    await expect(page.getByTestId('register-tbody')).toContainText('UAT_Starlark_Salary');

    // Test huey-cli import --type starlark (dry-run + live import with duplicate skip + live sync!)
    const cliCsvPath = path.join(tmpRoot, 'm11-cli-statement.csv');
    fs.writeFileSync(
      cliCsvPath,
      [
        'Date,Payee,Memo,Amount,ID',
        '2026-11-21,UAT_Starlark_Grocer,M11_STARLARK_MEMO_1,-42.50,EXT-M11-001',
        '2026-11-23,CLI_Starlark_Cafe,M11_CLI_STARLARK_MEMO,-12.25,EXT-M11-003',
      ].join('\n'),
      'utf8'
    );

    const cliStarlarkDryOut = execFileSync(
      cliBinPath,
      [
        '--vault',
        vaultFilePath,
        'import',
        '--type',
        'starlark',
        '--parser',
        'UAT_Swiss_CSV_Parser',
        '--account',
        firstAccountName,
        '-f',
        cliCsvPath,
        '--dry-run',
      ],
      {
        cwd: REPO_ROOT,
        env: { ...process.env, HUEY_PASSPHRASE: NEW_PASSWORD },
        encoding: 'utf8',
      }
    );
    const cliDryJson = JSON.parse(cliStarlarkDryOut);
    expect(cliDryJson.ok).toBe(true);
    expect(cliDryJson.data.dryRun).toBe(true);
    expect(cliDryJson.data.totalDuplicates).toBe(1);
    expect(cliDryJson.data.totalImported).toBe(0);

    const seqBeforeStarlarkCli = Number.parseInt(
      (await liveSyncBadge.getAttribute('data-sync-seq')) || '0',
      10
    );

    const cliStarlarkExecOut = execFileSync(
      cliBinPath,
      [
        '--vault',
        vaultFilePath,
        'import',
        '--type',
        'starlark',
        '--parser',
        'UAT_Swiss_CSV_Parser',
        '--account',
        firstAccountName,
        '-f',
        cliCsvPath,
      ],
      {
        cwd: REPO_ROOT,
        env: { ...process.env, HUEY_PASSPHRASE: NEW_PASSWORD },
        encoding: 'utf8',
      }
    );
    const cliExecJson = JSON.parse(cliStarlarkExecOut);
    expect(cliExecJson.ok).toBe(true);
    expect(cliExecJson.data.dryRun).toBe(false);
    expect(cliExecJson.data.totalImported).toBe(1);
    expect(cliExecJson.data.totalSkipped).toBe(1);

    // Assert live sync reflects the CLI Starlark import (-12.25 => +10750 - 1225 = +9525 cents)
    await expect(async () => {
      const seqNow = Number.parseInt(
        (await liveSyncBadge.getAttribute('data-sync-seq')) || '0',
        10
      );
      expect(seqNow).toBeGreaterThan(seqBeforeStarlarkCli);
      expect(parseDisplayedCents(await page.getByTestId('register-balance').innerText())).toBe(
        preM11AccBalCents + 9525
      );
    }).toPass({ timeout: 10_000 });
    await expect(page.getByTestId('register-tbody')).toContainText('CLI_Starlark_Cafe');
    await expect(page.getByTestId('register-tbody')).toContainText('M11_CLI_STARLARK_MEMO');

    // =========================================================================
    // 7. ENCRYPTION-AT-REST RAW DISK VERIFICATION
    // =========================================================================
    expect(fs.existsSync(vaultFilePath)).toBe(true);
    const stat = fs.statSync(vaultFilePath);
    expect(stat.size).toBeGreaterThan(0);
    expect(stat.size % 4096).toBe(0);
    expect(stat.mode & 0o777).toBe(0o600);

    const saltPath = `${vaultFilePath}.salt`;
    expect(fs.existsSync(saltPath)).toBe(true);
    const saltStat = fs.statSync(saltPath);
    expect(saltStat.mode & 0o777).toBe(0o600);
    expect(fs.readFileSync(saltPath, 'utf8').trim()).toMatch(/^[0-9a-f]{64}$/i);

    const rawBytes = fs.readFileSync(vaultFilePath);
    expect(rawBytes.subarray(0, 16).equals(Buffer.from('SQLite format 3\0', 'utf8'))).toBe(false);

    const forbiddenPlaintexts = [
      'SQLite format 3',
      'master_categories',
      'sub_transactions',
      'scheduled_transactions',
      'import_parsers',
      'ImmediateIncome',
      'UAT_SwissBakery',
      'UAT_SECRET_MEMO_9941',
      'UAT_INLINE_DRAWER_881',
      'UAT_BROKER_FX_SPLIT',
      'UAT_SCHED_RENT',
      'CLI_Agent_Coffee',
      'M10_LIVE_SYNC_TX',
      'UAT_Swiss_CSV_Parser',
      'UAT_Starlark_Grocer',
      'M11_STARLARK_MEMO_1',
      'CLI_Starlark_Cafe',
      'M11_CLI_STARLARK_MEMO',
      firstAccountName,
    ];
    for (const needle of forbiddenPlaintexts) {
      if (needle.length >= 4) {
        expect(
          rawBytes.includes(Buffer.from(needle, 'utf8')),
          `Encrypted vault on disk leaked plaintext "${needle}"`
        ).toBe(false);
      }
    }

    expect(pageErrors, `Unexpected page errors: ${pageErrors.join('; ')}`).toEqual([]);
    expect(consoleErrors, `Unexpected console errors: ${consoleErrors.join('; ')}`).toEqual([]);
  });
});
