-- name: ListPortfolios :many
SELECT id, name, base_currency, sort_order, created_at
FROM portfolios
ORDER BY sort_order ASC, lower(name) ASC, id ASC;

-- name: GetPortfolioByID :one
SELECT id, name, base_currency, sort_order, created_at
FROM portfolios
WHERE id = ?;

-- name: GetNextPortfolioSortOrder :one
SELECT CAST(COALESCE(MAX(sort_order), -1) + 1 AS INTEGER) FROM portfolios;

-- name: InsertPortfolio :exec
INSERT INTO portfolios (id, name, base_currency, sort_order, created_at)
VALUES (?, ?, ?, ?, ?);

-- name: UpdatePortfolio :execresult
UPDATE portfolios
SET name = ?, base_currency = ?, sort_order = ?
WHERE id = ?;

-- name: DeletePortfolio :execresult
DELETE FROM portfolios WHERE id = ?;

-- name: ListPortfolioVariables :many
SELECT id, portfolio_id, name, value_int, value_scale, sort_order
FROM portfolio_variables
WHERE portfolio_id = ?
ORDER BY sort_order ASC, lower(name) ASC, id ASC;

-- name: GetPortfolioVariableByID :one
SELECT id, portfolio_id, name, value_int, value_scale, sort_order
FROM portfolio_variables
WHERE id = ? AND portfolio_id = ?;

-- name: GetNextPortfolioVarSortOrder :one
SELECT CAST(COALESCE(MAX(sort_order), -1) + 1 AS INTEGER) FROM portfolio_variables WHERE portfolio_id = ?;

-- name: InsertPortfolioVariable :exec
INSERT INTO portfolio_variables (id, portfolio_id, name, value_int, value_scale, sort_order)
VALUES (?, ?, ?, ?, ?, ?);

-- name: UpdatePortfolioVariable :execresult
UPDATE portfolio_variables
SET name = ?, value_int = ?, value_scale = ?, sort_order = ?
WHERE id = ? AND portfolio_id = ?;

-- name: DeletePortfolioVariable :execresult
DELETE FROM portfolio_variables WHERE id = ? AND portfolio_id = ?;

-- name: ListPortfolioAssetClasses :many
SELECT id, portfolio_id, name, color, asset_kind, target_formula, sort_order
FROM portfolio_asset_classes
WHERE portfolio_id = ?
ORDER BY sort_order ASC, lower(name) ASC, id ASC;

-- name: GetPortfolioAssetClassByID :one
SELECT id, portfolio_id, name, color, asset_kind, target_formula, sort_order
FROM portfolio_asset_classes
WHERE id = ? AND portfolio_id = ?;

-- name: GetNextPortfolioClassSortOrder :one
SELECT CAST(COALESCE(MAX(sort_order), -1) + 1 AS INTEGER) FROM portfolio_asset_classes WHERE portfolio_id = ?;

-- name: InsertPortfolioAssetClass :exec
INSERT INTO portfolio_asset_classes (id, portfolio_id, name, color, asset_kind, target_formula, sort_order)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdatePortfolioAssetClass :execresult
UPDATE portfolio_asset_classes
SET name = ?, color = ?, asset_kind = ?, target_formula = ?, sort_order = ?
WHERE id = ? AND portfolio_id = ?;

-- name: CountEarmarksByPortfolioClass :one
SELECT CAST(COUNT(*) AS INTEGER)
FROM portfolio_earmarks
WHERE portfolio_id = ? AND asset_class_id = ?;

-- name: DeletePortfolioAssetClass :execresult
DELETE FROM portfolio_asset_classes WHERE id = ? AND portfolio_id = ?;

-- name: ListAllPortfolioEarmarks :many
SELECT e.id, e.portfolio_id, p.name AS portfolio_name,
       e.asset_class_id, pac.name AS asset_class_name, pac.color AS asset_class_color,
       e.asset_code, e.account_id, CAST(COALESCE(acc.name, '') AS TEXT) AS account_name,
       e.mode, e.amount_int, e.amount_scale, e.currency_code,
       e.within_class_formula, e.sort_order
FROM portfolio_earmarks e
JOIN portfolios p ON p.id = e.portfolio_id
JOIN portfolio_asset_classes pac ON pac.id = e.asset_class_id
LEFT JOIN accounts acc ON acc.id = e.account_id
ORDER BY p.sort_order ASC, pac.sort_order ASC, e.sort_order ASC, e.asset_code ASC, e.account_id ASC, e.id ASC;

-- name: ListPortfolioEarmarksByPortfolio :many
SELECT e.id, e.portfolio_id, e.asset_class_id, e.asset_code, e.account_id,
       CAST(COALESCE(acc.name, '') AS TEXT) AS account_name,
       e.mode, e.amount_int, e.amount_scale,
       e.currency_code, e.within_class_formula, e.sort_order
FROM portfolio_earmarks e
LEFT JOIN accounts acc ON acc.id = e.account_id
WHERE e.portfolio_id = ?
ORDER BY e.sort_order ASC, e.asset_code ASC, e.account_id ASC, e.id ASC;

-- name: GetPortfolioEarmarkByID :one
SELECT id, portfolio_id, asset_class_id, asset_code, account_id, mode, amount_int, amount_scale,
       currency_code, within_class_formula, sort_order
FROM portfolio_earmarks
WHERE id = ? AND portfolio_id = ?;

-- name: ListPortfolioEarmarksByAssetCode :many
SELECT id, portfolio_id, asset_class_id, asset_code, account_id, mode, amount_int, amount_scale,
       currency_code, within_class_formula, sort_order
FROM portfolio_earmarks
WHERE asset_code = upper(?)
ORDER BY id ASC;

-- name: GetNextPortfolioEarmarkSortOrder :one
SELECT CAST(COALESCE(MAX(sort_order), -1) + 1 AS INTEGER)
FROM portfolio_earmarks
WHERE portfolio_id = ? AND asset_class_id = ?;

-- name: InsertPortfolioEarmark :exec
INSERT INTO portfolio_earmarks (
    id, portfolio_id, asset_class_id, asset_code, account_id, mode, amount_int, amount_scale,
    currency_code, within_class_formula, sort_order
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdatePortfolioEarmark :execresult
UPDATE portfolio_earmarks
SET asset_class_id = ?, asset_code = ?, account_id = ?, mode = ?, amount_int = ?, amount_scale = ?,
    currency_code = ?, within_class_formula = ?, sort_order = ?
WHERE id = ? AND portfolio_id = ?;

-- name: DeletePortfolioEarmark :execresult
DELETE FROM portfolio_earmarks WHERE id = ? AND portfolio_id = ?;

-- name: DeletePortfolioEarmarksByAccount :exec
DELETE FROM portfolio_earmarks WHERE account_id != '' AND account_id = ?;

-- name: DeletePortfolioEarmarksByBudget :exec
DELETE FROM portfolio_earmarks
WHERE account_id != '' AND account_id IN (SELECT id FROM accounts WHERE budget_id = ?);

-- name: ListPortfolioAccountPriorities :many
SELECT pap.id, pap.portfolio_id, pap.asset_class_id, pap.asset_code,
       pap.account_id, acc.name AS account_name, acc.budget_id, b.name AS budget_name,
       pap.priority_order
FROM portfolio_account_priorities pap
JOIN accounts acc ON acc.id = pap.account_id
JOIN budgets b ON b.id = acc.budget_id
WHERE pap.portfolio_id = ?
ORDER BY pap.asset_class_id ASC, pap.asset_code ASC, pap.priority_order ASC, pap.id ASC;

-- name: DeletePortfolioAccountPrioritiesForScope :exec
DELETE FROM portfolio_account_priorities
WHERE portfolio_id = ? AND asset_class_id = ? AND asset_code = upper(?);

-- name: InsertPortfolioAccountPriority :exec
INSERT INTO portfolio_account_priorities (id, portfolio_id, asset_class_id, asset_code, account_id, priority_order)
VALUES (?, ?, ?, ?, ?, ?);

-- name: AccountExistsGlobal :one
SELECT 1 FROM accounts WHERE id = ?;

-- name: GetAccountGlobalByID :one
SELECT id, budget_id, name, account_type, hidden
FROM accounts
WHERE id = ?;

-- name: ListAllAccountsGlobal :many
SELECT acc.id, acc.budget_id, b.name AS budget_name, acc.name, acc.account_type, acc.hidden
FROM accounts acc
JOIN budgets b ON b.id = acc.budget_id
WHERE acc.hidden = 0
ORDER BY b.created_at ASC, acc.sortable_index ASC, lower(acc.name) ASC;

-- name: ListAllVisiblePositionsGlobal :many
SELECT p.id AS position_id, p.budget_id, b.name AS budget_name, b.currency_code AS budget_currency,
       p.account_id, acc.name AS account_name, acc.account_type,
       p.on_budget, ast.id AS asset_id, upper(ast.code) AS asset_code, ast.name AS asset_name,
       ast.kind AS asset_kind, ast.quote_currency, ast.precision,
       ast.unit_price_int, ast.unit_price_scale
FROM positions p
JOIN accounts acc ON acc.id = p.account_id
JOIN budgets b ON b.id = p.budget_id
JOIN assets ast ON ast.id = p.asset_id
WHERE p.hidden = 0 AND acc.hidden = 0
ORDER BY upper(ast.code) ASC, b.created_at ASC, acc.sortable_index ASC, lower(acc.name) ASC, p.id ASC;

-- name: ListAllPositionTxQuantitiesGlobal :many
SELECT position_id, quantity_int, quantity_scale
FROM transactions
WHERE position_id != '';

-- name: ListFXRatesV20 :many
SELECT currency_code, rate_int, rate_scale, updated_at
FROM fx_rates
ORDER BY currency_code ASC;

-- name: GetDefaultBudgetCurrency :one
SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1;
