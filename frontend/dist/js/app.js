/**
 * Huey Finance Main App Controller (`app.js`).
 * Manages lifecycle (Splash Screen -> Unlocked Shell -> Lock), single unified
 * multi-currency budget, Base Currency & FX rates, left rail navigation,
 * live native-currency sidebar account list, and legacy budget auto-detection prompt.
 */

import { api } from './api.js';
import { escapeHtml, escapeAttr, formatMoney, currentYearMonth, isNegativeCents } from './format.js';
import { showToast, openNewBudgetModal, openAccountModal } from './ui.js';
import { renderSplashScreen } from './splash.js';
import { renderYNABBanner, openYNABImportModal } from './ynab_modal.js';
import { createBudgetViewController } from './budget_view.js';
import { createAccountsViewController, closeActiveTxContextMenu, closeActiveAssetTagPopover } from './accounts_view.js';
import { createAssetsViewController, formatScaledUnits, formatMinorToBase, minorToMilliunits, currencyDecimalPlaces } from './assets_view.js';
import { createReportsViewController } from './reports_view.js';
import { createVaultViewController } from './vault_view.js';
import { createParsersViewController } from './parsers_view.js';
import { getTheme, initTheme, getMascotSrc } from './theme.js';
import { closeActivePayeeAutocomplete } from './payee_autocomplete.js';
import { initCustomSelects, closeActiveCustomSelect } from './custom_select.js';
import { initCustomDates, closeActiveCustomDate } from './custom_date.js';
import { initHueyAnimations, triggerHueyHop } from './huey_anim.js';

initTheme();
initCustomSelects();
initCustomDates();
initHueyAnimations();

const STORAGE_KEY_MONTH = 'huey_active_month';
const STORAGE_KEY_VIEW = 'huey_active_view';
const STORAGE_KEY_SIDEBAR_COLLAPSED = 'huey_sidebar_collapsed';
const STORAGE_KEY_SIDEBAR_GROUP_MODE = 'huey_sidebar_group_mode';
const STORAGE_KEY_SIDEBAR_GROUPS_PREFIX = 'huey_sidebar_groups_v1:';

function loadSidebarGroupCollapseState(budgetId) {
  const fallback = {
    scopes: new Set(['closed']),
    currencies: new Set(),
    accounts: new Set(),
    assets: new Set(),
  };
  if (!budgetId) return fallback;
  try {
    const raw = localStorage.getItem(STORAGE_KEY_SIDEBAR_GROUPS_PREFIX + budgetId);
    if (!raw) return fallback;
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object') return fallback;
    return {
      scopes: new Set(Array.isArray(parsed.scopes) ? parsed.scopes.map(String) : ['closed']),
      currencies: new Set(Array.isArray(parsed.currencies) ? parsed.currencies.map(String) : []),
      accounts: new Set(Array.isArray(parsed.accounts) ? parsed.accounts.map(String) : []),
      assets: new Set(Array.isArray(parsed.assets) ? parsed.assets.map(String) : []),
    };
  } catch {
    return fallback;
  }
}

function saveSidebarGroupCollapseState(budgetId) {
  if (!budgetId) return;
  try {
    localStorage.setItem(
      STORAGE_KEY_SIDEBAR_GROUPS_PREFIX + budgetId,
      JSON.stringify({
        scopes: Array.from(state.collapsedScopeGroups),
        currencies: Array.from(state.collapsedCurrencyGroups),
        accounts: Array.from(state.collapsedAccountGroups),
        assets: Array.from(state.collapsedAssetGroups),
      })
    );
  } catch {
    // ignore storage errors
  }
}

function applySavedSidebarGroupCollapseState(budgetId) {
  const saved = loadSidebarGroupCollapseState(budgetId);
  state.collapsedScopeGroups = saved.scopes;
  state.collapsedCurrencyGroups = saved.currencies;
  state.collapsedAccountGroups = saved.accounts;
  state.collapsedAssetGroups = saved.assets;
}

function loadSidebarGroupMode() {
  try {
    const v = localStorage.getItem(STORAGE_KEY_SIDEBAR_GROUP_MODE);
    if (v === 'asset') return 'asset';
  } catch {
    // ignore
  }
  return 'account';
}

function saveSidebarGroupMode(mode) {
  try {
    localStorage.setItem(STORAGE_KEY_SIDEBAR_GROUP_MODE, mode);
  } catch {
    // ignore
  }
}

function loadSidebarCollapsed() {
  try {
    return localStorage.getItem(STORAGE_KEY_SIDEBAR_COLLAPSED) === '1';
  } catch {
    return false;
  }
}

function saveSidebarCollapsed(collapsed) {
  try {
    localStorage.setItem(STORAGE_KEY_SIDEBAR_COLLAPSED, collapsed ? '1' : '0');
  } catch {
    // ignore storage errors
  }
}

const SIDEBAR_ICONS = {
  budget: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M19 7V4a1 1 0 0 0-1-1H5a2 2 0 0 0 0 4h15a1 1 0 0 1 1 1v4h-3a2 2 0 0 0 0 4h3a1 1 0 0 0 1-1v-2a1 1 0 0 0-1-1"/><path d="M3 5v14a2 2 0 0 0 2 2h15a1 1 0 0 0 1-1v-4"/></svg>`,
  accounts: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="3" x2="21" y1="22" y2="22"/><line x1="6" x2="6" y1="18" y2="11"/><line x1="10" x2="10" y1="18" y2="11"/><line x1="14" x2="14" y1="18" y2="11"/><line x1="18" x2="18" y1="18" y2="11"/><polygon points="12 2 20 7 4 7"/></svg>`,
  assets: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/></svg>`,
  reports: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="18" x2="18" y1="20" y2="10"/><line x1="12" x2="12" y1="20" y2="4"/><line x1="6" x2="6" y1="20" y2="14"/><line x1="2" x2="22" y1="20" y2="20"/></svg>`,
  settings: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/></svg>`,
  parsers: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 22v-5"/><path d="M9 8V2"/><path d="M15 8V2"/><path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z"/></svg>`,
  collapse: `<svg class="nav-svg nav-svg-sm" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m11 17-5-5 5-5"/><path d="m18 17-5-5 5-5"/></svg>`,
  expand: `<svg class="nav-svg nav-svg-sm" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 17 5-5-5-5"/><path d="m13 17 5-5-5-5"/></svg>`,
  lock: `<svg class="nav-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg>`,
};

const CURRENCY_ACCENT_MAP = {
  CHF: '#E12D1C', // Swiss Signal Red
  SGD: '#0F766E', // Precision Emerald
  USD: '#2563EB', // Zurich Cobalt
  EUR: '#4F46E5', // Indigo
  GBP: '#7C3AED', // Violet
  JPY: '#D97706', // Amber
  AUD: '#0284C7', // Sky
  CAD: '#DC2626', // Crimson
  HKD: '#DB2777', // Magenta
  NZD: '#059669', // Teal
  SEK: '#0369A1', // Nordic Blue
  NOK: '#1D4ED8', // Royal Blue
};

function getCurrencyAccent(ccy) {
  return CURRENCY_ACCENT_MAP[(ccy || '').toUpperCase()] || '#52525B';
}

const state = {
  startup: null,
  vaultInfo: null,
  budgets: [],
  activeBudgetId: '',
  activeView: 'budget', // 'budget' | 'accounts' | 'assets' | 'reports' | 'parsers' | 'vault'
  activeMonth: currentYearMonth(),
  selectedAccountId: null,
  selectedPositionId: null,
  selectedAssetId: null,
  focusAssetId: null,
  pendingRegisterFilter: null,
  accounts: [],
  positions: [],
  assets: [],
  categoryGroups: [],
  payees: [],
  fxRates: [],
  detectedYNAB: [],
  ynabBannerDismissed: false,
  sidebarCollapsed: loadSidebarCollapsed(),
  sidebarGroupMode: loadSidebarGroupMode(),
  refreshingSidebarPrices: false,
  collapsedScopeGroups: new Set(['closed']),
  collapsedCurrencyGroups: new Set(),
  collapsedAccountGroups: new Set(),
  collapsedAssetGroups: new Set(),
};

const budgetView = createBudgetViewController();
const accountsView = createAccountsViewController();
const assetsView = createAssetsViewController();
const reportsView = createReportsViewController();
const vaultView = createVaultViewController();
const parsersView = createParsersViewController();

let viewRenderSeq = 0;

// M10: Real-Time Live Vault Sync state (Wails event + HTTP-UAT 1000ms poll fallback)
let liveSyncActive = false;
let lastKnownChangeSeq = null;
let liveSyncPollTimer = null;
let liveSyncDebounceTimer = null;
let liveSyncRetryTimer = null;
let liveSyncPulseTimer = null;
let liveSyncPulsing = false;
let liveSyncInFlight = false;
let liveSyncPendingExternal = false;
let wailsEventUnsub = null;

function isUserActivelyEditing() {
  const modalRoot = document.getElementById('modal-root');
  if (modalRoot && modalRoot.children.length > 0) return true;
  if (document.querySelector('.modal-backdrop')) return true;
  const el = document.activeElement;
  if (!el || el === document.body) return false;
  const tag = (el.tagName || '').toUpperCase();
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
  if (el.isContentEditable) return true;
  return false;
}

function updateLiveSyncIndicatorDom() {
  const el = dom.sidebar?.querySelector('[data-testid="live-sync-indicator"]');
  if (!el) return;
  el.classList.toggle('is-pulsing', liveSyncPulsing);
  el.setAttribute('data-sync-seq', String(lastKnownChangeSeq ?? 0));
}

function pulseLiveSyncIndicator() {
  liveSyncPulsing = true;
  updateLiveSyncIndicatorDom();
  clearTimeout(liveSyncPulseTimer);
  liveSyncPulseTimer = setTimeout(() => {
    liveSyncPulsing = false;
    updateLiveSyncIndicatorDom();
  }, 2800);
}

function scheduleExternalSyncRetry() {
  if (liveSyncRetryTimer || !liveSyncActive) return;
  liveSyncRetryTimer = setTimeout(() => {
    liveSyncRetryTimer = null;
    if (!liveSyncActive || !liveSyncPendingExternal) return;
    if (isUserActivelyEditing() || liveSyncInFlight) {
      scheduleExternalSyncRetry();
      return;
    }
    flushExternalSyncRefresh();
  }, 600);
}

function scheduleExternalSync() {
  if (!liveSyncActive) return;
  clearTimeout(liveSyncDebounceTimer);
  liveSyncDebounceTimer = setTimeout(() => {
    liveSyncDebounceTimer = null;
    if (!liveSyncActive || !state.vaultInfo) return;
    if (isUserActivelyEditing() || liveSyncInFlight) {
      liveSyncPendingExternal = true;
      scheduleExternalSyncRetry();
      return;
    }
    flushExternalSyncRefresh();
  }, 250);
}

async function flushExternalSyncRefresh() {
  if (!liveSyncActive || !state.vaultInfo || liveSyncInFlight) return;
  if (isUserActivelyEditing()) {
    liveSyncPendingExternal = true;
    scheduleExternalSyncRetry();
    return;
  }

  liveSyncPendingExternal = false;
  liveSyncInFlight = true;

  const prevViewTop = dom.viewRoot?.scrollTop || 0;
  const prevViewLeft = dom.viewRoot?.scrollLeft || 0;

  try {
    await handleDataMutated();
    if (!liveSyncActive) return;
    pulseLiveSyncIndicator();
    requestAnimationFrame(() => {
      if (dom.viewRoot) {
        dom.viewRoot.scrollTop = prevViewTop;
        dom.viewRoot.scrollLeft = prevViewLeft;
      }
    });
  } catch {
    // non-fatal during background refresh
  } finally {
    liveSyncInFlight = false;
    if (liveSyncPendingExternal && liveSyncActive) {
      scheduleExternalSyncRetry();
    }
  }
}

async function pollVaultChangeSeq() {
  if (!liveSyncActive || !state.vaultInfo) return;
  try {
    const rawSeq = await api.getVaultChangeSeq();
    if (!liveSyncActive) return;
    const nextSeq = Number(rawSeq || 0);
    if (lastKnownChangeSeq === null) {
      lastKnownChangeSeq = nextSeq;
      updateLiveSyncIndicatorDom();
      return;
    }
    if (nextSeq > lastKnownChangeSeq) {
      lastKnownChangeSeq = nextSeq;
      scheduleExternalSync();
    } else if (liveSyncPendingExternal && !isUserActivelyEditing() && !liveSyncInFlight) {
      flushExternalSyncRefresh();
    }
  } catch {
    // ignore transient poll errors (e.g. vault locking)
  }
}

async function startLiveSync() {
  stopLiveSync();
  liveSyncActive = true;
  lastKnownChangeSeq = null;

  // Baseline sequence number so unlock itself doesn't trigger a redundant refresh
  try {
    const seq = await api.getVaultChangeSeq();
    if (!liveSyncActive) return;
    lastKnownChangeSeq = Number(seq || 0);
    updateLiveSyncIndicatorDom();
  } catch {
    lastKnownChangeSeq = 0;
  }

  const hasWailsEvents = typeof window !== 'undefined' && typeof window.runtime?.EventsOn === 'function';
  if (hasWailsEvents) {
    const cancel = window.runtime.EventsOn('vault:external-change', (seq) => {
      if (!liveSyncActive) return;
      const nextSeq = Number(seq || 0);
      if (lastKnownChangeSeq === null || nextSeq > lastKnownChangeSeq) {
        lastKnownChangeSeq = nextSeq > 0 ? nextSeq : (lastKnownChangeSeq || 0) + 1;
        scheduleExternalSync();
      }
    });
    wailsEventUnsub = typeof cancel === 'function' ? cancel : null;
  } else {
    liveSyncPollTimer = setInterval(pollVaultChangeSeq, 1000);
  }
}

function stopLiveSync() {
  liveSyncActive = false;
  lastKnownChangeSeq = null;
  liveSyncPendingExternal = false;
  liveSyncPulsing = false;
  clearInterval(liveSyncPollTimer);
  liveSyncPollTimer = null;
  clearTimeout(liveSyncDebounceTimer);
  liveSyncDebounceTimer = null;
  clearTimeout(liveSyncRetryTimer);
  liveSyncRetryTimer = null;
  clearTimeout(liveSyncPulseTimer);
  liveSyncPulseTimer = null;
  if (typeof wailsEventUnsub === 'function') {
    try { wailsEventUnsub(); } catch { /* ignore */ }
    wailsEventUnsub = null;
  } else if (typeof window !== 'undefined' && typeof window.runtime?.EventsOff === 'function') {
    try { window.runtime.EventsOff('vault:external-change'); } catch { /* ignore */ }
  }
}

const dom = {
  splashRoot: document.getElementById('splash-root'),
  shellRoot: document.getElementById('shell-root'),
  sidebar: document.getElementById('sidebar'),
  ynabBannerSlot: document.getElementById('ynab-banner-slot'),
  viewRoot: document.getElementById('view-root'),
};

function getActiveBudget() {
  return state.budgets.find((b) => b.id === state.activeBudgetId) || state.budgets[0] || null;
}

function saveSessionContext() {
  try {
    if (state.activeMonth) sessionStorage.setItem(STORAGE_KEY_MONTH, state.activeMonth);
    if (state.activeView) sessionStorage.setItem(STORAGE_KEY_VIEW, state.activeView);
  } catch {
    // ignore storage errors in restricted webviews
  }
}

function restoreSessionContext() {
  try {
    const savedMonth = sessionStorage.getItem(STORAGE_KEY_MONTH);
    const savedView = sessionStorage.getItem(STORAGE_KEY_VIEW);
    if (savedMonth && /^\d{4}-\d{2}$/.test(savedMonth)) state.activeMonth = savedMonth;
    if (['budget', 'accounts', 'assets', 'reports', 'vault', 'parsers'].includes(savedView)) state.activeView = savedView;
  } catch {
    // ignore
  }
}

async function boot() {
  try {
    const startup = await api.getStartupState();
    state.startup = startup || {};
    state.detectedYNAB = Array.isArray(startup?.detectedYNAB) ? startup.detectedYNAB : [];

    if (startup?.vaultUnlocked && startup?.vaultInfo) {
      restoreSessionContext();
      await enterUnlockedShell(startup.vaultInfo, { newlyCreated: false, restored: true });
    } else {
      showSplash();
    }
  } catch (err) {
    dom.splashRoot.innerHTML = `
      <div class="splash-fatal">
        <div class="micro-label">SYSTEM INITIALIZATION ERROR</div>
        <h2>Unable to connect to Huey Finance backend</h2>
        <p class="mono-text">${escapeHtml(err.message || String(err))}</p>
        <button type="button" class="btn btn-primary" id="retry-boot-btn">Retry</button>
      </div>
    `;
    dom.splashRoot.querySelector('#retry-boot-btn')?.addEventListener('click', boot);
  }
}

function showSplash() {
  stopLiveSync();
  parsersView.destroy?.();
  viewRenderSeq += 1;
  dom.shellRoot.classList.add('hidden');
  dom.splashRoot.classList.remove('hidden');
  renderSplashScreen(dom.splashRoot, {
    startup: state.startup,
    onUnlocked: async (vaultInfo, { newlyCreated }) => {
      await enterUnlockedShell(vaultInfo, { newlyCreated, restored: false });
    },
  });
}

async function enterUnlockedShell(vaultInfo, { newlyCreated = false, restored = false } = {}) {
  state.vaultInfo = vaultInfo;
  state.ynabBannerDismissed = false;

  dom.splashRoot.classList.add('hidden');
  dom.splashRoot.innerHTML = '';
  dom.shellRoot.classList.remove('hidden');

  await refreshYNABList();
  await loadBudgetsAndActiveData({ preferSaved: restored });
  renderShell();
  startLiveSync();
  if (!restored) {
    window.setTimeout(() => triggerHueyHop(), 140);
  }

  // Right after unlocking/creating a vault, if classic legacy budget files were auto-detected
  // and the vault has no budgets yet (or newly created with unimported legacy budget files),
  // open the guided legacy budget import modal automatically.
  const unimportedYNAB = state.detectedYNAB.filter((y) => !y.alreadyImported);
  if (!restored && unimportedYNAB.length > 0 && (newlyCreated || state.budgets.length === 0)) {
    openGuidedYNABModal();
  }
}

async function refreshYNABList() {
  try {
    const list = await api.detectYNAB4();
    const fresh = Array.isArray(list) ? list : [];
    const merged = [...fresh];
    for (const prev of state.detectedYNAB) {
      if (prev?.path && !merged.some((x) => x.path === prev.path)) {
        merged.push(prev);
      }
    }
    state.detectedYNAB = merged;
  } catch {
    // non-fatal
  }
}

function mergeDetectedYNAB(found) {
  const incoming = Array.isArray(found) ? found : [];
  const next = [...state.detectedYNAB];
  for (const item of incoming) {
    if (!item?.path) continue;
    const idx = next.findIndex((x) => x.path === item.path);
    if (idx >= 0) next[idx] = item;
    else next.unshift(item);
  }
  state.detectedYNAB = next;
  return next;
}

async function loadFXRates() {
  try {
    const rates = await api.listFXRates();
    state.fxRates = Array.isArray(rates) ? rates : [];
  } catch {
    state.fxRates = [];
  }
}

function localTodayISO() {
  const now = new Date();
  const y = now.getFullYear();
  const m = String(now.getMonth() + 1).padStart(2, '0');
  const d = String(now.getDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
}

async function loadBudgetsAndActiveData({ preferSaved = false } = {}) {
  const [budgets] = await Promise.all([
    api.listBudgets(),
    loadFXRates(),
  ]);
  state.budgets = Array.isArray(budgets) ? budgets : [];
  state.activeBudgetId = state.budgets[0]?.id || '';
  applySavedSidebarGroupCollapseState(state.activeBudgetId);

  const active = getActiveBudget();
  if (active) {
    try {
      const posted = await api.processDueScheduledTransactions(active.id, localTodayISO());
      if (posted > 0) {
        showToast(`Posted ${posted} due scheduled transaction${posted === 1 ? '' : 's'}`, 'info');
      }
    } catch {
      // non-fatal
    }
    if (!preferSaved || !/^\d{4}-\d{2}$/.test(state.activeMonth)) {
      state.activeMonth = active.latestMonth || currentYearMonth();
    }
    await loadActiveBudgetMetadata(active.id);
  } else {
    state.accounts = [];
    state.categoryGroups = [];
    state.payees = [];
    state.selectedAccountId = null;
  }

  saveSessionContext();
}

async function loadActiveBudgetMetadata(budgetId) {
  if (!budgetId) return;
  const [accounts, groups, payees, positions, assets] = await Promise.all([
    api.listAccounts(budgetId).catch(() => []),
    api.listCategoryGroups(budgetId).catch(() => []),
    api.listPayees(budgetId).catch(() => []),
    api.getPositions(budgetId).catch(() => []),
    api.getAssets(budgetId).catch(() => []),
  ]);
  state.accounts = Array.isArray(accounts) ? accounts : [];
  state.categoryGroups = Array.isArray(groups) ? groups : [];
  state.payees = Array.isArray(payees) ? payees : [];
  state.positions = Array.isArray(positions) ? positions : [];
  state.assets = Array.isArray(assets) ? assets : [];

  if (state.selectedAccountId && !state.accounts.some((a) => a.id === state.selectedAccountId)) {
    state.selectedAccountId = null;
  }
  if (state.selectedPositionId && !state.positions.some((p) => p.id === state.selectedPositionId)) {
    state.selectedPositionId = null;
  }
  if (state.selectedAssetId && !state.assets.some((a) => a.id === state.selectedAssetId)) {
    state.selectedAssetId = null;
  }
}

function renderShell() {
  renderSidebar();
  renderYNABBanner(dom.ynabBannerSlot, {
    detectedYNAB: state.detectedYNAB,
    dismissed: state.ynabBannerDismissed,
    onOpenModal: openGuidedYNABModal,
    onDismiss: () => {
      state.ynabBannerDismissed = true;
      renderYNABBanner(dom.ynabBannerSlot, {
        detectedYNAB: state.detectedYNAB,
        dismissed: true,
        onOpenModal: openGuidedYNABModal,
        onDismiss: () => {},
      });
    },
  });
  return renderActiveView();
}

function syncSidebarCollapsedState() {
  const collapsed = Boolean(state.sidebarCollapsed);
  dom.shellRoot.classList.toggle('sidebar-collapsed', collapsed);
  dom.sidebar.setAttribute('data-collapsed', collapsed ? 'true' : 'false');

  const toggleBtn = dom.sidebar.querySelector('#sidebar-toggle-btn');
  if (toggleBtn) {
    toggleBtn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
    toggleBtn.setAttribute('aria-label', collapsed ? 'Expand sidebar' : 'Collapse sidebar');
    toggleBtn.setAttribute('title', collapsed ? 'Expand sidebar' : 'Collapse sidebar');
  }

  const accNav = dom.sidebar.querySelector('[data-testid="nav-accounts"]');
  if (accNav) {
    const accActive = collapsed
      ? state.activeView === 'accounts'
      : (state.activeView === 'accounts' && !state.selectedAccountId);
    accNav.classList.toggle('active', accActive);
  }
}

function renderSidebar() {
  const prevScrollTop = dom.sidebar.querySelector('.sidebar-accounts-scroll')?.scrollTop || 0;
  const activeBudget = getActiveBudget();
  const baseCcy = (activeBudget?.currencyCode || 'USD').toUpperCase();

  const budgetAccounts = state.accounts.filter((a) => a.onBudget && !a.hidden);
  const offBudgetAccounts = state.accounts.filter((a) => !a.onBudget && !a.hidden);
  const closedAccounts = state.accounts.filter((a) => a.hidden);

  const openPosBaseByAccount = new Map();
  let totalOpenPositionsBaseMinor = 0;
  for (const p of state.positions) {
    if (p.hidden) continue;
    const mv = Number(p.marketValueBaseMinor || 0);
    totalOpenPositionsBaseMinor += mv;
    openPosBaseByAccount.set(p.accountId, (openPosBaseByAccount.get(p.accountId) || 0) + mv);
  }
  const baseDP = currencyDecimalPlaces(baseCcy);

  const accountEffectiveNative = (a) => {
    const accPos = state.positions.filter((p) => !p.hidden && p.accountId === a.id);
    if (accPos.some((p) => p.assetKind === 'security')) {
      const accBaseMinor = openPosBaseByAccount.get(a.id) || 0;
      const accCcy = (a.currencyCode || baseCcy).toUpperCase();
      if (accCcy === baseCcy) return minorToMilliunits(accBaseMinor, baseDP);
    }
    return a.hasMarketValue && typeof a.effectiveBalance === 'number' ? a.effectiveBalance : (a.balance || 0);
  };
  const accountEffectiveBase = (a) => {
    if (!a.hidden && openPosBaseByAccount.has(a.id)) {
      return minorToMilliunits(openPosBaseByAccount.get(a.id), baseDP);
    }
    if (a.hasMarketValue && typeof a.effectiveBalanceInBase === 'number') return a.effectiveBalanceInBase;
    return typeof a.balanceInBase === 'number' ? a.balanceInBase : (a.balance || 0);
  };

  const sumBase = (list) => list.reduce((sum, a) => sum + accountEffectiveBase(a), 0);

  const netWorthBase = state.positions.length > 0
    ? minorToMilliunits(totalOpenPositionsBaseMinor, baseDP)
    : sumBase(state.accounts);
  const distinctCcys = new Set(
    state.accounts.filter((a) => !a.hidden).map((a) => (a.currencyCode || baseCcy).toUpperCase())
  );
  const isMultiCcy = distinctCcys.size > 1 || (distinctCcys.size === 1 && !distinctCcys.has(baseCcy));

  const positionsByAccount = new Map();
  for (const p of state.positions) {
    if (p.hidden) continue;
    if (!positionsByAccount.has(p.accountId)) positionsByAccount.set(p.accountId, []);
    positionsByAccount.get(p.accountId).push(p);
  }

  const renderPositionChildRow = (p, labelOverride = '', { showMarketValue = false, showCurrency = true } = {}) => {
    const isPosSel = state.activeView === 'accounts' && state.selectedPositionId === p.id;
    const isCash = p.assetKind === 'cash';
    const nativeCcy = (isCash ? (p.assetCode || p.quoteCurrency || baseCcy) : (p.quoteCurrency || baseCcy)).toUpperCase();
    const nativeDP = isCash
      ? (p.precision ?? currencyDecimalPlaces(nativeCcy))
      : currencyDecimalPlaces(nativeCcy);
    const nativeMilli = isCash
      ? minorToMilliunits(p.quantityScaled || 0, nativeDP)
      : minorToMilliunits(p.marketValueQuoteMinor || 0, nativeDP);
    const displayBal = isCash
      ? formatMoney(nativeMilli, nativeCcy, { showCode: showCurrency })
      : (showMarketValue
          ? formatMoney(nativeMilli, nativeCcy, { showCode: showCurrency })
          : `${formatScaledUnits(p.quantityScaled, p.precision)}`);
    const baseApprox = nativeCcy !== baseCcy ? ` · ≈ ${formatMinorToBase(p.marketValueBaseMinor, baseCcy)}` : '';
    const subTitle = isCash
      ? `${p.accountName} · ${p.assetCode} (${formatMoney(nativeMilli, nativeCcy)}${baseApprox})`
      : `${p.accountName} · ${p.assetCode} (${formatMoney(nativeMilli, nativeCcy)}${baseApprox})`;
    return `
      <button
        type="button"
        class="sidebar-account-item sidebar-position-child ${isPosSel ? 'active' : ''}"
        data-sidebar-position="${escapeAttr(p.id)}"
        data-testid="sidebar-position-${escapeAttr(p.id)}"
        title="${escapeAttr(subTitle)}"
      >
        <span class="sidebar-account-name">
          ${labelOverride
            ? escapeHtml(labelOverride)
            : `<span class="sidebar-pos-code">${escapeHtml(isCash ? `${p.assetCode} Cash` : p.assetCode)}</span>`}
        </span>
        <span class="sidebar-account-bal tabular-num ${isNegativeCents(nativeMilli) ? 'text-red' : ''}">
          ${escapeHtml(displayBal)}
        </span>
      </button>
    `;
  };

  const openPositions = state.positions.filter((p) => !p.hidden);
  const onBudgetPositions = openPositions.filter((p) => Boolean(p.onBudget));
  const offBudgetPositions = openPositions.filter((p) => !p.onBudget);

  const renderByAccountScopeSection = ({ scopeKey, title, scopePositions, fallbackAccounts = [] }) => {
    const isScopeCollapsed = state.collapsedScopeGroups.has(scopeKey);
    const scopePrefix = scopeKey === 'budget' ? 'on' : 'off';

    // Group scoped positions by accountId
    const posByAcc = new Map();
    for (const p of scopePositions) {
      if (!posByAcc.has(p.accountId)) posByAcc.set(p.accountId, []);
      posByAcc.get(p.accountId).push(p);
    }

    // Include any open account in this scope (even if 0 positions edge-case)
    const accMap = new Map(state.accounts.map((a) => [a.id, a]));
    const accIds = new Set([...posByAcc.keys(), ...fallbackAccounts.map((a) => a.id)]);
    const scopedAccounts = [...accIds]
      .map((id) => accMap.get(id))
      .filter((a) => a && !a.hidden)
      .sort((x, y) => (x.sortableIndex || 0) - (y.sortableIndex || 0) || (x.name || '').localeCompare(y.name || ''));

    const scopeTotalBase = scopePositions.length > 0
      ? minorToMilliunits(scopePositions.reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0), baseDP)
      : sumBase(scopedAccounts);

    const rowsHtml = scopedAccounts.map((a) => {
      const ccy = (a.currencyCode || baseCcy).toUpperCase();
      const accent = getCurrencyAccent(ccy);
      const accScopePositions = posByAcc.get(a.id) || [];
      const accAllOpenPositions = positionsByAccount.get(a.id) || [];
      const hasSecInScope = accScopePositions.some((p) => p.assetKind === 'security');
      const isSplitOrMulti = accScopePositions.length > 1 || accAllOpenPositions.length > 1 || hasSecInScope;
      const isSelected = state.activeView === 'accounts' && state.selectedAccountId === a.id && !state.selectedPositionId && !state.selectedAssetId;
      const accScopeBaseMinor = accScopePositions.reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0);
      const effBal = (accScopePositions.length === 1 && accScopePositions[0].assetKind === 'cash')
        ? minorToMilliunits(accScopePositions[0].quantityScaled || 0, accScopePositions[0].precision ?? currencyDecimalPlaces(ccy))
        : accountEffectiveNative(a);
      const showMV = isSplitOrMulti ? hasSecInScope : Boolean(a.hasMarketValue || hasSecInScope);
      const balTitle = isSplitOrMulti
        ? `${title} subtotal in ${baseCcy}: ${formatMinorToBase(accScopeBaseMinor, baseCcy)}`
        : (a.hasMarketValue
            ? `Market Value: ${formatMoney(effBal, ccy)} · Ledger: ${formatMoney(a.balance, ccy)}`
            : '');

      if (isSplitOrMulti && accScopePositions.length > 0) {
        const toggleKey = `${scopePrefix}:${a.id}`;
        const isAccCollapsed = state.collapsedAccountGroups.has(toggleKey);
        return `
          <div class="sidebar-multi-account-group" data-testid="sidebar-multi-account-${escapeAttr(a.id)}">
            <div class="sidebar-account-item sidebar-account-nested sidebar-multi-account-row ${isSelected ? 'active' : ''}" style="${isSelected ? `border-left-color: ${accent};` : ''}">
              <button
                type="button"
                class="sidebar-acc-chev-btn"
                data-toggle-acc-group="${escapeAttr(toggleKey)}"
                aria-label="Toggle ${escapeAttr(a.name)} positions"
                aria-expanded="${!isAccCollapsed}"
              >${isAccCollapsed ? '▸' : '▾'}</button>
              <button
                type="button"
                class="sidebar-acc-main-btn"
                data-sidebar-account="${escapeAttr(a.id)}"
                data-testid="sidebar-account-${escapeAttr(a.id)}"
              >
                <span class="sidebar-account-name" title="${escapeAttr(a.name)}">${escapeHtml(a.name)}</span>
                <span class="sidebar-account-bal tabular-num ${accScopeBaseMinor < 0 ? 'text-red' : ''}" title="${escapeAttr(balTitle)}">
                  ${showMV ? '<span class="sidebar-mv-dot" aria-label="Market value">MV</span>' : ''}${escapeHtml(formatMinorToBase(accScopeBaseMinor, baseCcy))}
                </span>
              </button>
            </div>
            ${isAccCollapsed ? '' : `
              <div class="sidebar-pos-children">
                ${accScopePositions.map((p) => renderPositionChildRow(p, '', { showMarketValue: p.assetKind !== 'cash' })).join('')}
              </div>
            `}
          </div>
        `;
      }

      return `
        <button
          type="button"
          class="sidebar-account-item sidebar-account-nested ${isSelected ? 'active' : ''}"
          style="${isSelected ? `border-left-color: ${accent};` : ''}"
          data-sidebar-account="${escapeAttr(a.id)}"
          data-testid="sidebar-account-${escapeAttr(a.id)}"
        >
          <span class="sidebar-account-name" title="${escapeAttr(a.name)}">${escapeHtml(a.name)}</span>
          <span class="sidebar-account-bal tabular-num ${isNegativeCents(effBal) ? 'text-red' : ''}" ${balTitle ? `title="${escapeAttr(balTitle)}"` : ''}>
            ${showMV ? '<span class="sidebar-mv-dot" aria-label="Market value">MV</span>' : ''}${escapeHtml(formatMoney(effBal, ccy, { showCode: false }))}
          </span>
        </button>
      `;
    }).join('');

    return `
      <div class="sidebar-scope-section" data-testid="sidebar-scope-section-${escapeAttr(scopeKey)}">
        <button
          type="button"
          class="sidebar-scope-header"
          data-toggle-scope="${escapeAttr(scopeKey)}"
          data-testid="sidebar-scope-${escapeAttr(scopeKey)}"
          aria-expanded="${!isScopeCollapsed}"
        >
          <span class="sidebar-scope-left">
            <span class="sidebar-chevron">${isScopeCollapsed ? '▸' : '▾'}</span>
            <span class="sidebar-scope-title">${escapeHtml(title)}</span>
            <span class="sidebar-ccy-count">(${scopedAccounts.length})</span>
          </span>
          <span class="sidebar-scope-total tabular-num ${isNegativeCents(scopeTotalBase) ? 'text-red' : ''}" title="Total in Base Currency (${escapeAttr(baseCcy)})">
            ${escapeHtml(formatMoney(scopeTotalBase, baseCcy, { showCode: false }))}
          </span>
        </button>
        ${isScopeCollapsed ? '' : `
          <div class="sidebar-scope-body">
            ${rowsHtml || `<div class="sidebar-empty-hint">No accounts</div>`}
          </div>
        `}
      </div>
    `;
  };

  const renderByAssetScopeSection = ({ scopeKey, title, scopePositions }) => {
    const isScopeCollapsed = state.collapsedScopeGroups.has(scopeKey);
    const scopePrefix = scopeKey === 'budget' ? 'on' : 'off';

    const byAsset = new Map();
    for (const p of scopePositions) {
      if (!byAsset.has(p.assetId)) byAsset.set(p.assetId, []);
      byAsset.get(p.assetId).push(p);
    }
    const orderedAssets = state.assets
      .filter((a) => byAsset.has(a.id))
      .sort((a, b) => {
        if (a.kind !== b.kind) return a.kind === 'cash' ? -1 : 1;
        if (a.code === baseCcy) return -1;
        if (b.code === baseCcy) return 1;
        return a.code.localeCompare(b.code);
      });

    const scopeTotalBase = minorToMilliunits(
      scopePositions.reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0),
      baseDP
    );

    const groupsHtml = orderedAssets.map((a) => {
      const list = (byAsset.get(a.id) || []).sort((x, y) => (x.accountName || '').localeCompare(y.accountName || ''));
      const toggleKey = `${scopePrefix}:asset:${a.id}`;
      const isCollapsed = state.collapsedAssetGroups.has(toggleKey);
      const isAssetSel = state.activeView === 'accounts' && state.selectedAssetId === a.id && !state.selectedPositionId;
      const accent = getCurrencyAccent(a.kind === 'cash' ? a.code : a.quoteCurrency);
      const titleLabel = a.kind === 'cash' ? `${a.code} Cash` : a.code;
      const assetScopeBaseMinor = list.reduce((s, p) => s + Number(p.marketValueBaseMinor || 0), 0);
      let subtotalMilli = 0;
      let subtotalCcy = baseCcy;
      if (a.kind === 'cash') {
        subtotalCcy = (a.code || baseCcy).toUpperCase();
        const dp = currencyDecimalPlaces(subtotalCcy);
        const sumQtyScaled = list.reduce((s, p) => s + Number(p.quantityScaled || 0), 0);
        subtotalMilli = minorToMilliunits(sumQtyScaled, dp);
      } else {
        subtotalCcy = (a.quoteCurrency || baseCcy).toUpperCase();
        const quoteDP = currencyDecimalPlaces(subtotalCcy);
        const sumQuoteMinor = list.reduce((s, p) => s + Number(p.marketValueQuoteMinor || 0), 0);
        subtotalMilli = minorToMilliunits(sumQuoteMinor, quoteDP);
      }
      const subtotalText = formatMoney(subtotalMilli, subtotalCcy);
      const subtotalTitle = subtotalCcy !== baseCcy
        ? `≈ ${formatMinorToBase(assetScopeBaseMinor, baseCcy)}`
        : '';

      return `
        <div class="sidebar-ccy-section" data-testid="sidebar-asset-section-${escapeAttr(scopeKey)}-${escapeAttr(a.code)}">
          <div class="sidebar-ccy-header sidebar-asset-hdr ${isAssetSel ? 'active' : ''}">
            <button
              type="button"
              class="sidebar-acc-chev-btn"
              data-toggle-asset-group="${escapeAttr(toggleKey)}"
              data-testid="sidebar-asset-toggle-${escapeAttr(scopeKey)}-${escapeAttr(a.code)}"
              aria-expanded="${!isCollapsed}"
              aria-label="Toggle ${escapeAttr(titleLabel)}"
            >${isCollapsed ? '▸' : '▾'}</button>
            <button
              type="button"
              class="sidebar-asset-hdr-main"
              data-sidebar-asset="${escapeAttr(a.id)}"
              data-testid="sidebar-asset-group-${escapeAttr(scopeKey)}-${escapeAttr(a.code)}"
            >
              <span class="sidebar-ccy-header-left">
                <span class="ccy-dot" style="background: ${accent};" aria-hidden="true"></span>
                <span class="sidebar-ccy-code" title="${escapeAttr(titleLabel)}">${escapeHtml(titleLabel)}</span>
                <span class="sidebar-ccy-count">(${list.length})</span>
              </span>
              <span class="sidebar-ccy-subtotal tabular-num ${isNegativeCents(subtotalMilli) ? 'text-red' : ''}" ${subtotalTitle ? `title="${escapeAttr(subtotalTitle)}"` : ''}>
                ${escapeHtml(subtotalText)}
              </span>
            </button>
          </div>
          ${isCollapsed ? '' : `
            <div class="sidebar-ccy-list">
              ${list.map((p) => renderPositionChildRow(p, p.accountName, { showMarketValue: a.kind !== 'cash', showCurrency: false })).join('')}
            </div>
          `}
        </div>
      `;
    }).join('');

    return `
      <div class="sidebar-scope-section" data-testid="sidebar-scope-section-${escapeAttr(scopeKey)}">
        <button
          type="button"
          class="sidebar-scope-header"
          data-toggle-scope="${escapeAttr(scopeKey)}"
          data-testid="sidebar-scope-${escapeAttr(scopeKey)}"
          aria-expanded="${!isScopeCollapsed}"
        >
          <span class="sidebar-scope-left">
            <span class="sidebar-chevron">${isScopeCollapsed ? '▸' : '▾'}</span>
            <span class="sidebar-scope-title">${escapeHtml(title)}</span>
            <span class="sidebar-ccy-count">(${orderedAssets.length})</span>
          </span>
          <span class="sidebar-scope-total tabular-num ${isNegativeCents(scopeTotalBase) ? 'text-red' : ''}" title="Total in Base Currency (${escapeAttr(baseCcy)})">
            ${escapeHtml(formatMoney(scopeTotalBase, baseCcy, { showCode: false }))}
          </span>
        </button>
        ${isScopeCollapsed ? '' : `
          <div class="sidebar-scope-body">
            ${groupsHtml || `<div class="sidebar-empty-hint">No positions</div>`}
          </div>
        `}
      </div>
    `;
  };

  const renderByAccountView = () => `
    <div class="sidebar-account-flat-list" data-testid="sidebar-mode-account-list">
      ${renderByAccountScopeSection({ scopeKey: 'budget', title: 'Budgeted', scopePositions: onBudgetPositions, fallbackAccounts: budgetAccounts })}
      ${(offBudgetPositions.length > 0 || offBudgetAccounts.length > 0)
        ? renderByAccountScopeSection({ scopeKey: 'offbudget', title: 'Off-Budget', scopePositions: offBudgetPositions, fallbackAccounts: offBudgetAccounts })
        : ''}
    </div>
    ${closedAccounts.length > 0 ? renderScopeSection({ scopeKey: 'closed', title: 'Closed', accountsList: closedAccounts, isClosed: true }) : ''}
  `;

  const renderByAssetView = () => `
    <div class="sidebar-asset-group-list" data-testid="sidebar-mode-asset-list">
      ${renderByAssetScopeSection({ scopeKey: 'budget', title: 'Budgeted', scopePositions: onBudgetPositions })}
      ${offBudgetPositions.length > 0
        ? renderByAssetScopeSection({ scopeKey: 'offbudget', title: 'Off-Budget', scopePositions: offBudgetPositions })
        : ''}
    </div>
    ${closedAccounts.length > 0 ? renderScopeSection({ scopeKey: 'closed', title: 'Closed', accountsList: closedAccounts, isClosed: true }) : ''}
  `;

  const renderAccountRow = (a, ccy, accent, isClosed) => {
    const isSelected = state.activeView === 'accounts' && state.selectedAccountId === a.id && !state.selectedPositionId && !state.selectedAssetId;
    const effBal = accountEffectiveNative(a);
    return `
      <button
        type="button"
        class="sidebar-account-item sidebar-account-nested ${isClosed ? 'sidebar-account-closed' : ''} ${isSelected ? 'active' : ''}"
        style="${isSelected ? `border-left-color: ${accent};` : ''}"
        data-sidebar-account="${escapeAttr(a.id)}"
        data-testid="${isClosed ? 'sidebar-closed-account-' : 'sidebar-account-'}${escapeAttr(a.id)}"
      >
        <span class="sidebar-account-name" title="${escapeAttr(a.name)}">${escapeHtml(a.name)}</span>
        <span class="sidebar-account-bal tabular-num ${isNegativeCents(effBal) ? 'text-red' : ''}">
          ${escapeHtml(formatMoney(effBal, ccy, { showCode: false }))}
        </span>
      </button>
    `;
  };

  const renderScopeSection = ({ scopeKey, title, accountsList, isClosed = false }) => {
    const isScopeCollapsed = state.collapsedScopeGroups.has(scopeKey);
    const scopeTotalBase = sumBase(accountsList);

    // Group accounts within this scope by native currency (Base Currency first, then alphabetical)
    const ccyMap = new Map();
    for (const a of accountsList) {
      const ccy = (a.currencyCode || baseCcy).toUpperCase();
      if (!ccyMap.has(ccy)) ccyMap.set(ccy, []);
      ccyMap.get(ccy).push(a);
    }
    const ccyOrder = Array.from(ccyMap.keys()).sort((a, b) => {
      if (a === baseCcy) return -1;
      if (b === baseCcy) return 1;
      return a.localeCompare(b);
    });

    const nestedCurrenciesHtml = ccyOrder.map((ccy) => {
      const list = (ccyMap.get(ccy) || []).sort(
        (x, y) => (x.sortableIndex || 0) - (y.sortableIndex || 0) || (x.name || '').localeCompare(y.name || '')
      );
      const subtotalNative = list.reduce((sum, a) => sum + accountEffectiveNative(a), 0);
      const groupKey = `${scopeKey}:${ccy}`;
      const isCcyCollapsed = state.collapsedCurrencyGroups.has(groupKey);
      const accent = getCurrencyAccent(ccy);

      return `
        <div class="sidebar-ccy-section" data-testid="sidebar-ccy-section-${escapeAttr(scopeKey)}-${escapeAttr(ccy)}">
          <button
            type="button"
            class="sidebar-ccy-header"
            data-toggle-ccy-group="${escapeAttr(groupKey)}"
            data-testid="sidebar-ccy-group-${escapeAttr(scopeKey)}-${escapeAttr(ccy)}"
            aria-expanded="${!isCcyCollapsed}"
          >
            <span class="sidebar-ccy-header-left">
              <span class="sidebar-chevron">${isCcyCollapsed ? '▸' : '▾'}</span>
              <span class="ccy-dot" style="background: ${accent};" aria-hidden="true"></span>
              <span class="sidebar-ccy-code">${escapeHtml(ccy)}</span>
              <span class="sidebar-ccy-count">(${list.length})</span>
            </span>
            <span class="sidebar-ccy-subtotal tabular-num ${isNegativeCents(subtotalNative) ? 'text-red' : ''}">
              ${escapeHtml(formatMoney(subtotalNative, ccy, { showCode: false }))}
            </span>
          </button>
          ${isCcyCollapsed ? '' : `
            <div class="sidebar-ccy-list">
              ${list.map((a) => renderAccountRow(a, ccy, accent, isClosed)).join('')}
            </div>
          `}
        </div>
      `;
    }).join('');

    return `
      <div class="sidebar-scope-section ${isClosed ? 'sidebar-scope-closed' : ''}" data-testid="sidebar-scope-section-${escapeAttr(scopeKey)}">
        <button
          type="button"
          class="sidebar-scope-header"
          data-toggle-scope="${escapeAttr(scopeKey)}"
          data-testid="sidebar-scope-${escapeAttr(scopeKey)}"
          aria-expanded="${!isScopeCollapsed}"
        >
          <span class="sidebar-scope-left">
            <span class="sidebar-chevron">${isScopeCollapsed ? '▸' : '▾'}</span>
            <span class="sidebar-scope-title">${escapeHtml(title)}</span>
            <span class="sidebar-ccy-count">(${accountsList.length})</span>
          </span>
          <span class="sidebar-scope-total tabular-num ${isNegativeCents(scopeTotalBase) ? 'text-red' : ''}" title="Total in Base Currency (${escapeAttr(baseCcy)})">
            ${escapeHtml(formatMoney(scopeTotalBase, baseCcy, { showCode: false }))}
          </span>
        </button>
        ${isScopeCollapsed ? '' : `
          <div class="sidebar-scope-body">
            ${ccyOrder.length > 0 ? nestedCurrenciesHtml : `<div class="sidebar-empty-hint">No accounts</div>`}
          </div>
        `}
      </div>
    `;
  };

  const collapsed = Boolean(state.sidebarCollapsed);
  const accNavActive = collapsed
    ? state.activeView === 'accounts'
    : (state.activeView === 'accounts' && !state.selectedAccountId && !state.selectedPositionId && !state.selectedAssetId);

  dom.sidebar.innerHTML = `
    <!-- Brand Mark -->
    <div class="sidebar-brand">
      <div class="sidebar-brand-left">
        <img src="${escapeAttr(getMascotSrc())}" alt="Huey mascot" class="sidebar-mascot" data-huey-mascot data-testid="sidebar-mascot" />
        <div class="sidebar-brand-meta">
          <div class="sidebar-brand-name">HUEY FINANCE</div>
          <span
            class="live-sync-pill ${liveSyncPulsing ? 'is-pulsing' : ''}"
            id="live-sync-indicator"
            data-testid="live-sync-indicator"
            data-sync-seq="${escapeAttr(String(lastKnownChangeSeq ?? 0))}"
            title="Real-time encrypted vault sync active"
          ><span class="live-sync-dot" aria-hidden="true"></span>LIVE SYNC</span>
        </div>
      </div>
      <button
        type="button"
        class="sidebar-toggle-btn"
        id="sidebar-toggle-btn"
        data-testid="sidebar-toggle-btn"
        aria-label="${collapsed ? 'Expand sidebar' : 'Collapse sidebar'}"
        aria-expanded="${collapsed ? 'false' : 'true'}"
        title="${collapsed ? 'Expand sidebar' : 'Collapse sidebar'}"
      >${SIDEBAR_ICONS.collapse}</button>
    </div>

    <!-- Unified Multi-Currency Base Header -->
    <div class="sidebar-section sidebar-base-box" data-testid="sidebar-base-box">
      <div class="sidebar-section-head">
        <span class="micro-label">LEDGER</span>
        ${activeBudget
          ? `<button type="button" class="micro-link-btn" id="sidebar-fx-settings-btn" data-testid="sidebar-fx-btn">FX Rates</button>`
          : `<button type="button" class="micro-link-btn" id="sidebar-init-budget-btn" data-testid="sidebar-init-budget-btn">+ Start</button>`}
      </div>
      <div class="sidebar-base-row">
        <span class="sidebar-ledger-name" title="${escapeAttr(activeBudget?.name || 'Not initialized')}">
          ${escapeHtml(activeBudget ? activeBudget.name : 'No ledger initialized')}
        </span>
        ${activeBudget ? `<span class="currency-badge" style="background: ${getCurrencyAccent(baseCcy)};" data-testid="sidebar-base-currency">${escapeHtml(baseCcy)}</span>` : ''}
      </div>
    </div>

    <!-- Primary Navigation (persistent DOM across expanded & collapsed rail for smooth icon transitions) -->
    <nav class="sidebar-nav" aria-label="Primary navigation" data-testid="sidebar-nav">
      <button type="button" class="nav-item ${state.activeView === 'budget' ? 'active' : ''}" data-nav="budget" data-testid="nav-budget" title="Budget" aria-label="Budget">
        <span class="nav-icon">${SIDEBAR_ICONS.budget}</span>
        <span class="nav-label">Budget</span>
      </button>
      <button type="button" class="nav-item ${accNavActive ? 'active' : ''}" data-nav="accounts" data-testid="nav-accounts" title="Accounts" aria-label="Accounts">
        <span class="nav-icon">${SIDEBAR_ICONS.accounts}</span>
        <span class="nav-label">Accounts</span>
      </button>
      <button type="button" class="nav-item ${state.activeView === 'assets' ? 'active' : ''}" data-nav="assets" data-testid="nav-assets" title="Assets" aria-label="Assets">
        <span class="nav-icon">${SIDEBAR_ICONS.assets}</span>
        <span class="nav-label">Assets</span>
      </button>
      <button type="button" class="nav-item ${state.activeView === 'reports' ? 'active' : ''}" data-nav="reports" data-testid="nav-reports" title="Analytics" aria-label="Analytics">
        <span class="nav-icon">${SIDEBAR_ICONS.reports}</span>
        <span class="nav-label">Analytics</span>
      </button>
      <button type="button" class="nav-item ${state.activeView === 'parsers' ? 'active' : ''}" data-nav="parsers" data-testid="nav-parsers" title="Plugins" aria-label="Plugins">
        <span class="nav-icon">${SIDEBAR_ICONS.parsers}</span>
        <span class="nav-label">Plugins</span>
      </button>
    </nav>

    <!-- 2-Level Collapsible Hierarchy: Scope -> Currency -> Accounts -->
    <div class="sidebar-accounts-scroll" data-testid="sidebar-accounts">
      ${activeBudget ? `
        <div class="sidebar-accounts-topbar">
          <select
            id="sidebar-group-select"
            class="select sidebar-group-select"
            data-testid="sidebar-group-select"
            aria-label="Group accounts by"
          >
            <option value="account" ${state.sidebarGroupMode !== 'asset' ? 'selected' : ''}>By Account</option>
            <option value="asset" ${state.sidebarGroupMode === 'asset' ? 'selected' : ''}>By Asset</option>
          </select>
          <button type="button" class="micro-link-btn" id="sidebar-add-account-btn" data-testid="sidebar-add-account-btn">+ Add</button>
        </div>
        ${state.sidebarGroupMode === 'asset' ? renderByAssetView() : renderByAccountView()}
      ` : `
        <div class="sidebar-empty-hint" style="padding: 12px 16px;">Import legacy budget files or start a blank ledger to manage accounts.</div>
      `}
    </div>

    <!-- Net Worth & Lock Footer -->
    <div class="sidebar-footer">
      <div class="networth-box">
        <div class="networth-label-col">
          <div class="networth-label-row">
            <span class="micro-label">NET WORTH</span>
            ${activeBudget ? `
              <button
                type="button"
                class="sidebar-refresh-btn ${state.refreshingSidebarPrices ? 'is-spinning' : ''}"
                id="sidebar-refresh-prices-btn"
                data-testid="sidebar-refresh-prices-btn"
                title="Refresh Live Prices & FX"
                aria-label="Refresh Live Prices & FX"
                ${state.refreshingSidebarPrices ? 'disabled' : ''}
              ><svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/></svg></button>
            ` : ''}
          </div>
          ${isMultiCcy ? `<div class="networth-sub">Rolled up in ${escapeHtml(baseCcy)}</div>` : ''}
        </div>
        <span class="networth-val tabular-num ${isNegativeCents(netWorthBase) ? 'text-red' : ''}" data-testid="sidebar-net-worth">
          ${activeBudget ? escapeHtml(formatMoney(netWorthBase, baseCcy)) : '—'}
        </span>
      </div>
      <div class="sidebar-footer-actions">
        <button
          type="button"
          class="btn btn-secondary btn-sm sidebar-settings-btn ${state.activeView === 'vault' ? 'active' : ''}"
          data-nav="vault"
          data-testid="nav-vault"
          title="Settings"
          aria-label="Settings"
        >
          <span class="nav-icon">${SIDEBAR_ICONS.settings}</span>
        </button>
        <button type="button" class="btn btn-secondary btn-sm sidebar-lock-btn" id="sidebar-lock-vault-btn" data-testid="sidebar-lock-btn" title="Lock Vault" aria-label="Lock Vault">
          <span class="nav-icon">${SIDEBAR_ICONS.lock}</span>
          <span class="nav-label">Lock Vault</span>
        </button>
      </div>
    </div>
  `;

  syncSidebarCollapsedState();

  const nextScrollEl = dom.sidebar.querySelector('.sidebar-accounts-scroll');
  if (nextScrollEl && prevScrollTop > 0) {
    nextScrollEl.scrollTop = prevScrollTop;
  }

  bindSidebarEvents();
}

function bindSidebarEvents() {
  dom.sidebar.querySelector('#sidebar-toggle-btn')?.addEventListener('click', () => {
    state.sidebarCollapsed = !state.sidebarCollapsed;
    saveSidebarCollapsed(state.sidebarCollapsed);
    // Toggle in-place without replacing dom.sidebar.innerHTML so CSS transitions smoothly ease icons in both directions.
    syncSidebarCollapsedState();
  });

  dom.sidebar.querySelector('#sidebar-fx-settings-btn')?.addEventListener('click', () => {
    state.activeView = 'assets';
    state.forceAssetsTab = true;
    saveSessionContext();
    renderShell();
  });

  dom.sidebar.querySelector('#sidebar-init-budget-btn')?.addEventListener('click', requestNewBudget);

  dom.sidebar.querySelectorAll('[data-nav]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const target = btn.getAttribute('data-nav');
      const changed = target !== state.activeView || (target === 'accounts' && state.selectedAccountId !== null);
      state.activeView = target;
      if (target === 'accounts') {
        state.selectedAccountId = null;
        state.selectedPositionId = null;
        state.selectedAssetId = null;
        state.pendingRegisterFilter = { categoryId: '', month: '', search: '' };
      }
      if (changed) {
        dom.viewRoot.scrollTop = 0;
      }
      saveSessionContext();
      renderShell();
    });
  });

  dom.sidebar.querySelectorAll('[data-toggle-scope]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const scopeKey = btn.getAttribute('data-toggle-scope');
      if (!scopeKey) return;
      if (state.collapsedScopeGroups.has(scopeKey)) {
        state.collapsedScopeGroups.delete(scopeKey);
      } else {
        state.collapsedScopeGroups.add(scopeKey);
      }
      saveSidebarGroupCollapseState(state.activeBudgetId);
      renderSidebar();
    });
  });

  dom.sidebar.querySelectorAll('[data-toggle-ccy-group]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const key = btn.getAttribute('data-toggle-ccy-group');
      if (!key) return;
      if (state.collapsedCurrencyGroups.has(key)) {
        state.collapsedCurrencyGroups.delete(key);
      } else {
        state.collapsedCurrencyGroups.add(key);
      }
      saveSidebarGroupCollapseState(state.activeBudgetId);
      renderSidebar();
    });
  });

  dom.sidebar.querySelector('#sidebar-group-select')?.addEventListener('change', (e) => {
    const mode = e.target.value === 'asset' ? 'asset' : 'account';
    state.sidebarGroupMode = mode;
    saveSidebarGroupMode(mode);
    renderSidebar();
  });

  dom.sidebar.querySelector('#sidebar-refresh-prices-btn')?.addEventListener('click', async () => {
    const budget = getActiveBudget();
    if (!budget || state.refreshingSidebarPrices) return;
    state.refreshingSidebarPrices = true;
    renderSidebar();
    try {
      const res = await api.refreshAllPricesAndFX(budget.id);
      const updated = Number(res?.updatedCount || 0);
      showToast(`Refreshed ${updated} price${updated === 1 ? '' : 's'} & FX rates`, 'success');
      await handleDataMutated();
    } catch (err) {
      showToast(err.message || 'Price refresh failed', 'error');
    } finally {
      state.refreshingSidebarPrices = false;
      renderSidebar();
    }
  });

  dom.sidebar.querySelectorAll('[data-toggle-acc-group]').forEach((btn) => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const id = btn.getAttribute('data-toggle-acc-group');
      if (!id) return;
      if (state.collapsedAccountGroups.has(id)) state.collapsedAccountGroups.delete(id);
      else state.collapsedAccountGroups.add(id);
      saveSidebarGroupCollapseState(state.activeBudgetId);
      renderSidebar();
    });
  });

  dom.sidebar.querySelectorAll('[data-toggle-asset-group]').forEach((btn) => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const id = btn.getAttribute('data-toggle-asset-group');
      if (!id) return;
      if (state.collapsedAssetGroups.has(id)) state.collapsedAssetGroups.delete(id);
      else state.collapsedAssetGroups.add(id);
      saveSidebarGroupCollapseState(state.activeBudgetId);
      renderSidebar();
    });
  });

  dom.sidebar.querySelectorAll('[data-sidebar-account]').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.activeView = 'accounts';
      state.selectedAccountId = btn.getAttribute('data-sidebar-account');
      state.selectedPositionId = null;
      state.selectedAssetId = null;
      state.pendingRegisterFilter = { categoryId: '', month: '', search: '' };
      saveSessionContext();
      renderShell();
    });
  });

  dom.sidebar.querySelectorAll('[data-sidebar-position]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const posId = btn.getAttribute('data-sidebar-position');
      const pos = state.positions.find((p) => p.id === posId);
      state.activeView = 'accounts';
      state.selectedPositionId = posId;
      state.selectedAccountId = pos?.accountId || null;
      state.selectedAssetId = null;
      state.pendingRegisterFilter = { categoryId: '', month: '', search: '' };
      saveSessionContext();
      renderShell();
    });
  });

  dom.sidebar.querySelectorAll('[data-sidebar-asset]').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.activeView = 'accounts';
      state.selectedAssetId = btn.getAttribute('data-sidebar-asset');
      state.selectedAccountId = null;
      state.selectedPositionId = null;
      state.pendingRegisterFilter = { categoryId: '', month: '', search: '' };
      saveSessionContext();
      renderShell();
    });
  });

  dom.sidebar.querySelector('#sidebar-add-account-btn')?.addEventListener('click', () => {
    const budget = getActiveBudget();
    if (!budget) return;
    openAccountModal({
      account: null,
      currencyCode: budget.currencyCode,
      fxRates: state.fxRates,
      onSave: async (payload) => {
        await api.createAccount(
          budget.id,
          payload.name,
          payload.accountType,
          payload.currencyCode,
          payload.onBudget,
          payload.startingBalance
        );
        showToast(`Created ${payload.currencyCode} account "${payload.name}"`, 'success');
        await handleDataMutated();
      },
    });
  });

  dom.sidebar.querySelector('#sidebar-lock-vault-btn')?.addEventListener('click', handleLockVault);
}

window.addEventListener('huey:theme-change', (ev) => {
  const activeId = ev.detail?.theme || getTheme();
  document.querySelectorAll('[data-theme-pick]').forEach((card) => {
    const isAct = card.getAttribute('data-theme-pick') === activeId;
    card.classList.toggle('active', isAct);
    card.setAttribute('aria-pressed', isAct ? 'true' : 'false');
    const badge = card.querySelector('.theme-card-active-badge');
    if (badge) badge.classList.toggle('hidden', !isAct);
  });
});

function renderActiveView() {
  closeActivePayeeAutocomplete();
  closeActiveCustomSelect();
  closeActiveCustomDate();
  closeActiveTxContextMenu();
  closeActiveAssetTagPopover();
  viewRenderSeq += 1;
  const renderSeq = viewRenderSeq;
  const isStale = () => renderSeq !== viewRenderSeq;

  const budget = getActiveBudget();
  const ctx = {
    isStale,
    budget,
    budgets: state.budgets,
    activeBudgetId: state.activeBudgetId,
    vaultInfo: state.vaultInfo,
    month: state.activeMonth,
    selectedAccountId: state.selectedAccountId,
    selectedPositionId: state.selectedPositionId,
    selectedAssetId: state.selectedAssetId,
    focusAssetId: state.focusAssetId,
    clearFocusAsset: () => { state.focusAssetId = null; },
    consumeForceAssetsTab: () => {
      const v = Boolean(state.forceAssetsTab);
      state.forceAssetsTab = false;
      return v;
    },
    accounts: state.accounts,
    positions: state.positions,
    assets: state.assets,
    categoryGroups: state.categoryGroups,
    payees: state.payees,
    fxRates: state.fxRates,
    detectedYNAB: state.detectedYNAB,
    onChangeMonth: (nextMonth) => {
      state.activeMonth = nextMonth;
      saveSessionContext();
      renderActiveView();
    },
    onSelectAccount: (accId) => {
      state.selectedAccountId = accId;
      state.selectedPositionId = null;
      state.selectedAssetId = null;
      renderShell();
    },
    onSelectPosition: (posId) => {
      const pos = state.positions.find((p) => p.id === posId);
      state.activeView = 'accounts';
      state.selectedPositionId = posId || null;
      state.selectedAccountId = pos?.accountId || state.selectedAccountId;
      state.selectedAssetId = null;
      renderShell();
    },
    onSelectAssetGroup: (assetId) => {
      state.activeView = 'accounts';
      state.selectedAssetId = assetId || null;
      state.selectedAccountId = null;
      state.selectedPositionId = null;
      renderShell();
    },
    onNavigateToAsset: (assetId = null) => {
      state.activeView = 'assets';
      state.focusAssetId = assetId || null;
      state.forceAssetsTab = true;
      saveSessionContext();
      renderShell();
    },
    onNavigatePosition: (posId) => {
      const pos = state.positions.find((p) => p.id === posId);
      state.activeView = 'accounts';
      state.selectedPositionId = posId || null;
      state.selectedAccountId = pos?.accountId || null;
      state.selectedAssetId = null;
      saveSessionContext();
      renderShell();
    },
    onJumpToAccount: (accId, filters = null) => {
      state.activeView = 'accounts';
      state.selectedAccountId = accId || null;
      state.selectedPositionId = null;
      state.selectedAssetId = null;
      state.pendingRegisterFilter = filters
        ? {
            categoryId: filters.categoryId || '',
            month: filters.month || '',
            search: filters.search || '',
          }
        : null;
      saveSessionContext();
      renderShell();
    },
    consumePendingRegisterFilter: () => {
      const f = state.pendingRegisterFilter;
      state.pendingRegisterFilter = null;
      return f;
    },
    onDataMutated: handleDataMutated,
    onVaultRenamed: (nextInfo) => {
      if (nextInfo) state.vaultInfo = nextInfo;
      renderShell();
    },
    onFXChanged: async () => {
      await loadBudgetsAndActiveData({ preferSaved: true });
      renderShell();
    },
    onRequestNewBudget: requestNewBudget,
    onRequestYNABModal: openGuidedYNABModal,
    onLockVault: handleLockVault,
    onRefreshYNAB: refreshYNABList,
    onMergeYNAB: (found) => {
      mergeDetectedYNAB(found);
      renderShell();
    },
    onImportedBudget: async (importedBudget) => {
      if (importedBudget?.sourcePath) {
        state.detectedYNAB = state.detectedYNAB.map((x) =>
          x.path === importedBudget.sourcePath ? { ...x, alreadyImported: true } : x
        );
      }
      await refreshYNABList();
      await loadBudgetsAndActiveData({ preferSaved: false });
      state.activeView = 'budget';
      if (importedBudget?.latestMonth) {
        state.activeMonth = importedBudget.latestMonth;
      }
      saveSessionContext();
      renderShell();
    },
  };

  if (state.activeView !== 'parsers') {
    parsersView.destroy?.();
  }

  if (state.activeView === 'budget') {
    return budgetView.render(dom.viewRoot, ctx);
  } else if (state.activeView === 'accounts') {
    return accountsView.render(dom.viewRoot, ctx);
  } else if (state.activeView === 'assets') {
    return assetsView.render(dom.viewRoot, ctx);
  } else if (state.activeView === 'reports') {
    return reportsView.render(dom.viewRoot, ctx);
  } else if (state.activeView === 'vault') {
    return vaultView.render(dom.viewRoot, ctx);
  } else if (state.activeView === 'parsers') {
    return parsersView.render(dom.viewRoot, ctx);
  }
  return Promise.resolve();
}

async function handleDataMutated(options = {}) {
  const [budgets] = await Promise.all([
    api.listBudgets().catch(() => state.budgets),
    loadFXRates(),
  ]);
  if (Array.isArray(budgets)) {
    state.budgets = budgets;
    if (!state.activeBudgetId || !state.budgets.some((b) => b.id === state.activeBudgetId)) {
      state.activeBudgetId = state.budgets[0]?.id || '';
    }
  }
  const budget = getActiveBudget();
  if (budget) {
    await loadActiveBudgetMetadata(budget.id);
  }
  if (options && options.skipActiveView) {
    renderSidebar();
    return;
  }
  await renderShell();
}

function requestNewBudget() {
  openNewBudgetModal({
    onCreate: async ({ name, currencyCode, withDefaults }) => {
      const created = await api.createBudget(name, currencyCode, withDefaults);
      showToast(`Initialized unified budget "${created.name}" (Base: ${created.currencyCode})`, 'success');
      await loadBudgetsAndActiveData({ preferSaved: false });
      state.activeView = 'budget';
      saveSessionContext();
      renderShell();
    },
  });
}

function openGuidedYNABModal() {
  openYNABImportModal({
    detectedYNAB: state.detectedYNAB,
    onRefreshDetected: refreshYNABList,
    onMergeDetected: (found) => {
      mergeDetectedYNAB(found);
      renderYNABBanner(dom.ynabBannerSlot, {
        detectedYNAB: state.detectedYNAB,
        dismissed: state.ynabBannerDismissed,
        onOpenModal: openGuidedYNABModal,
        onDismiss: () => {
          state.ynabBannerDismissed = true;
          renderYNABBanner(dom.ynabBannerSlot, {
            detectedYNAB: state.detectedYNAB,
            dismissed: true,
            onOpenModal: openGuidedYNABModal,
            onDismiss: () => {},
          });
        },
      });
    },
    onStartBlank: requestNewBudget,
    onImported: async (importedBudget) => {
      if (importedBudget?.sourcePath) {
        state.detectedYNAB = state.detectedYNAB.map((x) =>
          x.path === importedBudget.sourcePath ? { ...x, alreadyImported: true } : x
        );
      }
      await refreshYNABList();
      await loadBudgetsAndActiveData({ preferSaved: false });
      state.activeView = 'budget';
      if (importedBudget?.latestMonth) {
        state.activeMonth = importedBudget.latestMonth;
      }
      saveSessionContext();
      renderShell();
    },
  });
}

async function handleLockVault() {
  closeActivePayeeAutocomplete();
  closeActiveCustomSelect();
  closeActiveCustomDate();
  closeActiveTxContextMenu();
  closeActiveAssetTagPopover();
  stopLiveSync();
  try {
    await api.lockVault();
  } catch (err) {
    showToast(err.message || 'Error locking vault', 'error');
    if (state.vaultInfo) startLiveSync();
    return;
  }

  state.vaultInfo = null;
  state.budgets = [];
  state.activeBudgetId = '';
  state.accounts = [];
  state.categoryGroups = [];
  state.payees = [];
  state.fxRates = [];
  state.selectedAccountId = null;
  state.selectedPositionId = null;
  state.selectedAssetId = null;
  state.positions = [];
  state.assets = [];
  state.collapsedScopeGroups = new Set(['closed']);
  state.collapsedCurrencyGroups.clear();
  state.collapsedAccountGroups.clear();
  state.collapsedAssetGroups.clear();
  try {
    sessionStorage.removeItem(STORAGE_KEY_MONTH);
    sessionStorage.removeItem(STORAGE_KEY_VIEW);
  } catch {
    // ignore
  }

  try {
    state.startup = await api.getStartupState();
    state.detectedYNAB = Array.isArray(state.startup?.detectedYNAB) ? state.startup.detectedYNAB : [];
  } catch {
    // fallback
  }

  showToast('Vault locked & encryption key cleared from memory', 'info');
  showSplash();
}

boot();
