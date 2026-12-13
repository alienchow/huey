/**
 * Huey Finance RPC Bridge (`api.js`).
 * Automatically detects Wails v2 runtime (`window.go.main.App`) for desktop WebView,
 * and falls back to the local `--http-uat` JSON-RPC bridge (`POST /api/<Method>`)
 * when running in browser / Playwright UAT.
 */

export function isWailsRuntime() {
  return Boolean(typeof window !== 'undefined' && window.go && window.go.main && window.go.main.App);
}

/**
 * Invoke a backend App RPC method by name with positional args.
 */
export async function callRPC(method, ...args) {
  if (isWailsRuntime()) {
    const fn = window.go.main.App[method];
    if (typeof fn !== 'function') {
      throw new Error(`Backend method "${method}" is not available on Wails runtime`);
    }
    try {
      return await fn(...args);
    } catch (err) {
      throw normalizeError(err);
    }
  }

  // HTTP UAT bridge (`--http-uat`)
  const resp = await fetch(`/api/${encodeURIComponent(method)}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ args }),
  });

  let payload = null;
  const contentType = resp.headers.get('content-type') || '';
  if (contentType.includes('application/json')) {
    payload = await resp.json();
  } else {
    const text = await resp.text();
    if (!resp.ok) {
      throw new Error(text || `RPC ${method} failed (${resp.status})`);
    }
    return text;
  }

  if (!resp.ok || (payload && payload.error)) {
    throw new Error((payload && payload.error) || `RPC ${method} failed (${resp.status})`);
  }
  return payload ? payload.result : null;
}

function normalizeError(err) {
  if (!err) return new Error('Unknown error');
  if (err instanceof Error) return err;
  if (typeof err === 'string') return new Error(err);
  if (typeof err === 'object' && err.message) return new Error(String(err.message));
  return new Error(String(err));
}

export const api = {
  // Startup & Vault Lifecycle
  getStartupState: () => callRPC('GetStartupState'),
  getVaultChangeSeq: () => callRPC('GetVaultChangeSeq'),
  detectVaults: () => callRPC('DetectVaults'),
  createVault: (filePath, password) => callRPC('CreateVault', filePath, password),
  unlockVault: (filePath, password) => callRPC('UnlockVault', filePath, password),
  lockVault: () => callRPC('LockVault'),
  getVaultInfo: () => callRPC('GetVaultInfo'),
  renameVault: (newName) => callRPC('RenameVault', newName),
  changeVaultPassword: (currentPassword, newPassword) =>
    callRPC('ChangeVaultPassword', currentPassword, newPassword),

  // Point-in-Time Vault Backup Snapshots
  listBackupSnapshots: () => callRPC('ListBackupSnapshots'),
  createBackupSnapshot: (label = '', auto = false) =>
    callRPC('CreateBackupSnapshot', label, auto),
  restoreBackupSnapshot: (snapshotID) =>
    callRPC('RestoreBackupSnapshot', snapshotID),
  deleteBackupSnapshot: (snapshotID) =>
    callRPC('DeleteBackupSnapshot', snapshotID),

  // Native File Dialogs
  browseVaultFile: () => callRPC('BrowseVaultFile'),
  browseNewVaultPath: () => callRPC('BrowseNewVaultPath'),
  browseYNABFolder: () => callRPC('BrowseYNABFolder'),

  // Legacy budget Detection & Import
  detectYNAB4: () => callRPC('DetectYNAB4'),
  previewYNAB4: (path) => callRPC('PreviewYNAB4', path),
  scanYNAB4Folder: (path) => callRPC('ScanYNAB4Folder', path),
  importYNAB4: (path, customName = '') => callRPC('ImportYNAB4', path, customName),

  // Budgets & Unified Multi-Currency FX
  listBudgets: () => callRPC('ListBudgets'),
  createBudget: (name, currencyCode, withDefaults = true) =>
    callRPC('CreateBudget', name, currencyCode, withDefaults),
  renameBudget: (budgetID, newName) => callRPC('RenameBudget', budgetID, newName),
  deleteBudget: (budgetID) => callRPC('DeleteBudget', budgetID),
  setBaseCurrency: (currencyCode) => callRPC('SetBaseCurrency', currencyCode),
  listFXRates: () => callRPC('ListFXRates'),
  setFXRate: (currencyCode, rateToBase) => callRPC('SetFXRate', currencyCode, rateToBase),
  refreshFXRates: () => callRPC('RefreshFXRates'),
  addCurrency: (budgetID, code, rate = 0) => callRPC('AddCurrency', budgetID, code, rate),
  removeCurrency: (budgetID, code) => callRPC('RemoveCurrency', budgetID, code),

  // Monthly Envelope Budget
  getBudgetMonth: (budgetID, month) => callRPC('GetBudgetMonth', budgetID, month),
  setCategoryBudget: (budgetID, month, categoryID, budgeted) =>
    callRPC('SetCategoryBudget', budgetID, month, categoryID, budgeted),
  setOverspendingHandling: (budgetID, month, categoryID, handling) =>
    callRPC('SetOverspendingHandling', budgetID, month, categoryID, handling),
  setCategoryTarget: (budgetID, categoryID, target) =>
    callRPC('SetCategoryTarget', budgetID, categoryID, target),
  setCategoryAutofill: (budgetID, categoryID, mode, target, avgMonths) =>
    callRPC('SetCategoryAutofill', budgetID, categoryID, mode, target, avgMonths),
  autoBudgetMonth: (budgetID, month) =>
    callRPC('AutoBudgetMonth', budgetID, month),

  // Accounts (per-account native currencyCode)
  listAccounts: (budgetID) => callRPC('ListAccounts', budgetID),
  createAccount: (budgetID, name, accountType, currencyCode, onBudget, startingBalance) =>
    callRPC('CreateAccount', budgetID, name, accountType, currencyCode, onBudget, startingBalance),
  updateAccount: (budgetID, accountID, name, accountType, currencyCode, onBudget, hidden) =>
    callRPC('UpdateAccount', budgetID, accountID, name, accountType, currencyCode, onBudget, hidden),
  deleteAccount: (budgetID, accountID) => callRPC('DeleteAccount', budgetID, accountID),

  // Categories & Payees
  listCategoryGroups: (budgetID) => callRPC('ListCategoryGroups', budgetID),
  createMasterCategory: (budgetID, name) => callRPC('CreateMasterCategory', budgetID, name),
  updateMasterCategory: (budgetID, masterCategoryID, name, hidden) =>
    callRPC('UpdateMasterCategory', budgetID, masterCategoryID, name, hidden),
  createCategory: (budgetID, masterCategoryID, name) =>
    callRPC('CreateCategory', budgetID, masterCategoryID, name),
  updateCategory: (budgetID, categoryID, name, hidden) =>
    callRPC('UpdateCategory', budgetID, categoryID, name, hidden),
  setCategorySavings: (budgetID, categoryID, isSavings) =>
    callRPC('SetCategorySavings', budgetID, categoryID, isSavings),
  mergeCategories: (budgetID, sourceCategoryID, targetCategoryID) =>
    callRPC('MergeCategories', budgetID, sourceCategoryID, targetCategoryID),
  deleteCategory: (budgetID, categoryID) => callRPC('DeleteCategory', budgetID, categoryID),
  moveCategory: (budgetID, categoryID, targetMasterCategoryID, targetIndex) =>
    callRPC('MoveCategory', budgetID, categoryID, targetMasterCategoryID, targetIndex),
  reorderMasterCategory: (budgetID, masterCategoryID, targetIndex) =>
    callRPC('ReorderMasterCategory', budgetID, masterCategoryID, targetIndex),
  listPayees: (budgetID) => callRPC('ListPayees', budgetID),

  // Transactions
  listTransactions: (budgetID, accountID = '', search = '', categoryID = '', limit = 200, offset = 0) =>
    callRPC('ListTransactions', budgetID, accountID, search, categoryID, limit, offset),
  saveTransaction: (req) => callRPC('SaveTransaction', req),
  updateTransactionFXRate: (txID, fxRate) => callRPC('UpdateTransactionFXRate', txID, fxRate),
  toggleCleared: (budgetID, txID) => callRPC('ToggleCleared', budgetID, txID),
  setTransactionFlag: (budgetID, txID, flag) => callRPC('SetTransactionFlag', budgetID, txID, flag),
  setSubTransactionFlag: (budgetID, subTxID, flag) => callRPC('SetSubTransactionFlag', budgetID, subTxID, flag),
  deleteTransaction: (budgetID, txID) => callRPC('DeleteTransaction', budgetID, txID),
  bulkUpdateTransactions: (budgetID, txIDs, patch) =>
    callRPC('BulkUpdateTransactions', budgetID, txIDs, patch),
  bulkDeleteTransactions: (budgetID, txIDs) =>
    callRPC('BulkDeleteTransactions', budgetID, txIDs),
  approveImportMatch: (budgetID, importedTxID) =>
    callRPC('ApproveImportMatch', budgetID, importedTxID),
  rejectImportMatch: (budgetID, importedTxID) =>
    callRPC('RejectImportMatch', budgetID, importedTxID),
  bulkApproveImportMatches: (budgetID, importedTxIDs) =>
    callRPC('BulkApproveImportMatches', budgetID, importedTxIDs),
  bulkRejectImportMatches: (budgetID, importedTxIDs) =>
    callRPC('BulkRejectImportMatches', budgetID, importedTxIDs),

  // Payee Manager
  listPayeesWithStats: (budgetID) => callRPC('ListPayeesWithStats', budgetID),
  renamePayee: (budgetID, payeeID, newName) =>
    callRPC('RenamePayee', budgetID, payeeID, newName),
  mergePayees: (budgetID, sourcePayeeIDs, targetPayeeID) =>
    callRPC('MergePayees', budgetID, sourcePayeeIDs, targetPayeeID),
  mergePayeesIntoName: (budgetID, sourcePayeeIDs, targetName) =>
    callRPC('MergePayeesIntoName', budgetID, sourcePayeeIDs, targetName),
  deleteUnusedPayee: (budgetID, payeeID) =>
    callRPC('DeleteUnusedPayee', budgetID, payeeID),

  // Scheduled Transactions
  reconcileAccount: (req) => callRPC('ReconcileAccount', req),
  listScheduledTransactions: (budgetID, accountID = '') =>
    callRPC('ListScheduledTransactions', budgetID, accountID),
  saveScheduledTransaction: (req) => callRPC('SaveScheduledTransaction', req),
  deleteScheduledTransaction: (budgetID, id) => callRPC('DeleteScheduledTransaction', budgetID, id),
  enterScheduledTransactionNow: (budgetID, id) =>
    callRPC('EnterScheduledTransactionNow', budgetID, id),
  processDueScheduledTransactions: (budgetID, asOfDate = '') =>
    callRPC('ProcessDueScheduledTransactions', budgetID, asOfDate),

  // Analytics / Reports
  getReport: (budgetID, startMonth = '', endMonth = '') =>
    callRPC('GetReport', budgetID, startMonth, endMonth),

  // Investment Asset Allocation & Rebalancing Planner (M8 + M9)
  getAssetAllocation: (budgetID, newCashMinor = 0) =>
    callRPC('GetAssetAllocation', budgetID, newCashMinor),
  saveAssetClass: (budgetID, id, name, color, targetPctBps, sortOrder, assetKind = 'variable', targetFormula = '') =>
    callRPC('SaveAssetClass', budgetID, id, name, color, targetPctBps, sortOrder, assetKind, targetFormula),
  deleteAssetClass: (budgetID, id) =>
    callRPC('DeleteAssetClass', budgetID, id),
  saveInvestmentHolding: (req) =>
    callRPC('SaveInvestmentHolding', req),
  deleteInvestmentHolding: (budgetID, id) =>
    callRPC('DeleteInvestmentHolding', budgetID, id),
  saveAllocationTargets: (budgetID, userAge, ageRule, targets, formulas = {}) =>
    callRPC('SaveAllocationTargets', budgetID, userAge, ageRule, targets, formulas),
  refreshHoldingPrices: (budgetID, holdingID = '') =>
    callRPC('RefreshHoldingPrices', budgetID, holdingID),
  setAccountAllocationMode: (budgetID, accountID, mode) =>
    callRPC('SetAccountAllocationMode', budgetID, accountID, mode),

  // Starlark Price Fetchers
  listPriceFetchers: (budgetID) =>
    callRPC('ListPriceFetchers', budgetID),
  savePriceFetcher: (budgetID, id, name, script) =>
    callRPC('SavePriceFetcher', budgetID, id, name, script),
  deletePriceFetcher: (budgetID, id) =>
    callRPC('DeletePriceFetcher', budgetID, id),
  testPriceFetcher: (script, ticker, paramsJSON, currency) =>
    callRPC('TestPriceFetcher', script, ticker, paramsJSON, currency),

  // Starlark Import Parser Plugins (M11)
  listImportParsers: (budgetID) =>
    callRPC('ListImportParsers', budgetID),
  saveImportParser: (budgetID, id, name, description, accountID, fileTypes, script) =>
    callRPC('SaveImportParser', budgetID, id, name, description, accountID, fileTypes, script),
  deleteImportParser: (budgetID, id) =>
    callRPC('DeleteImportParser', budgetID, id),
  previewImportParser: (budgetID, parserID, scriptOverride, accountID, filename, contentBase64) =>
    callRPC('PreviewImportParser', budgetID, parserID, scriptOverride, accountID, filename, contentBase64),
  executeImportParser: (budgetID, parserID, accountID, filename, contentBase64, skipDuplicates = true) =>
    callRPC('ExecuteImportParser', budgetID, parserID, accountID, filename, contentBase64, skipDuplicates),
  executeImportParserSelected: (budgetID, parserID, accountID, filename, contentBase64, skipDuplicates = true, selectedRowIndexes = []) =>
    callRPC('ExecuteImportParserSelected', budgetID, parserID, accountID, filename, contentBase64, skipDuplicates, selectedRowIndexes),

  // Event-Driven Starlark Automation Hooks
  listAutomationHooks: (budgetID) =>
    callRPC('ListAutomationHooks', budgetID),
  saveAutomationHook: (budgetID, id, name, eventType, script, enabled = true, priority = 100) =>
    callRPC('SaveAutomationHook', budgetID, id, name, eventType, script, enabled, priority),
  deleteAutomationHook: (budgetID, id) =>
    callRPC('DeleteAutomationHook', budgetID, id),
  toggleAutomationHook: (budgetID, id, enabled) =>
    callRPC('ToggleAutomationHook', budgetID, id, enabled),
  testAutomationHook: (budgetID, script, sampleTx) =>
    callRPC('TestAutomationHook', budgetID, script, sampleTx),
  exportStarlarkFile: (defaultFilename, content) =>
    callRPC('ExportStarlarkFile', defaultFilename, content),
  reorderPlugin: (budgetID, pluginType, pluginID, targetIndex) =>
    callRPC('ReorderPlugin', budgetID, pluginType, pluginID, targetIndex),
  sortPlugins: (budgetID, pluginType, direction) =>
    callRPC('SortPlugins', budgetID, pluginType, direction),

  // Multi-Asset Unified Ledger (Schema v18)
  getAssets: (budgetID) =>
    callRPC('GetAssets', budgetID),
  saveAsset: (req) =>
    callRPC('SaveAsset', req),
  deleteAsset: (budgetID, assetID) =>
    callRPC('DeleteAsset', budgetID, assetID),
  refreshAllPricesAndFX: (budgetID) =>
    callRPC('RefreshAllPricesAndFX', budgetID),
  getAssetPriceHistory: (budgetID, assetID, limit = 100) =>
    callRPC('GetAssetPriceHistory', budgetID, assetID, limit),
  upsertAssetPrice: (budgetID, assetID, date, priceMicros, rate, quoteCurrency) =>
    callRPC('UpsertAssetPrice', budgetID, assetID, date, priceMicros, rate, quoteCurrency),

  getPositions: (budgetID) =>
    callRPC('GetPositions', budgetID),
  createPosition: (req) =>
    callRPC('CreatePosition', req),
  updatePosition: (req) =>
    callRPC('UpdatePosition', req),
  deletePosition: (budgetID, positionID) =>
    callRPC('DeletePosition', budgetID, positionID),
  reconcilePosition: (req) =>
    callRPC('ReconcilePosition', req),
  revaluePositionToMarket: (budgetID, positionID, date, memo = '') =>
    callRPC('RevaluePositionToMarket', budgetID, positionID, date, memo),

  createTradeOrConvert: (req) =>
    callRPC('CreateTradeOrConvert', req),
  listTransactionsFiltered: (req) =>
    callRPC('ListTransactionsFiltered', req),
  setCategoryAllocationAssetClass: (budgetID, categoryID, assetClassID) =>
    callRPC('SetCategoryAllocationAssetClass', budgetID, categoryID, assetClassID),

  // Multi-Portfolio Asset Allocation (Schema v20)
  listPortfolios: () =>
    callRPC('ListPortfolios'),
  savePortfolio: (req) =>
    callRPC('SavePortfolio', req),
  deletePortfolio: (id) =>
    callRPC('DeletePortfolio', id),
  listPortfolioVariables: (portfolioID) =>
    callRPC('ListPortfolioVariables', portfolioID),
  savePortfolioVariable: (req) =>
    callRPC('SavePortfolioVariable', req),
  deletePortfolioVariable: (portfolioID, id) =>
    callRPC('DeletePortfolioVariable', portfolioID, id),
  listPortfolioAssetClasses: (portfolioID) =>
    callRPC('ListPortfolioAssetClasses', portfolioID),
  savePortfolioAssetClass: (req) =>
    callRPC('SavePortfolioAssetClass', req),
  deletePortfolioAssetClass: (portfolioID, id) =>
    callRPC('DeletePortfolioAssetClass', portfolioID, id),
  savePortfolioEarmark: (req) =>
    callRPC('SavePortfolioEarmark', req),
  deletePortfolioEarmark: (portfolioID, id) =>
    callRPC('DeletePortfolioEarmark', portfolioID, id),
  listPortfolioAccountPriorities: (portfolioID) =>
    callRPC('ListPortfolioAccountPriorities', portfolioID),
  setPortfolioAccountPriorities: (req) =>
    callRPC('SetPortfolioAccountPriorities', req),
  listAllAccountsGlobal: () =>
    callRPC('ListAllAccountsGlobal'),
  getAggregatedAssets: (baseCurrency = '') =>
    callRPC('GetAggregatedAssets', baseCurrency),
  evaluatePortfolio: (portfolioID, newCashDecimal = '0') =>
    callRPC('EvaluatePortfolio', portfolioID, newCashDecimal),
};
