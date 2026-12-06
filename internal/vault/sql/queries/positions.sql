-- name: ListPositionsWithMetaByBudget :many
SELECT p.id, p.budget_id, p.account_id, acc.name AS account_name, acc.account_type,
       p.asset_id, ast.code AS asset_code, ast.name AS asset_name, ast.kind AS asset_kind,
       ast.quote_currency, ast.precision, ast.unit_price_micros, ast.asset_class_id,
       p.on_budget, p.in_allocation, p.asset_class_override_id, p.hidden, p.sortable_index, p.note
FROM positions p
JOIN accounts acc ON acc.id = p.account_id
JOIN assets ast ON ast.id = p.asset_id
WHERE p.budget_id = ?
ORDER BY acc.sortable_index ASC, lower(acc.name) ASC,
         CASE WHEN ast.kind = 'cash' THEN 0 ELSE 1 END ASC, p.sortable_index ASC, lower(ast.code) ASC;

-- name: GetPositionWithMetaByID :one
SELECT p.id, p.budget_id, p.account_id, acc.name AS account_name, acc.account_type,
       p.asset_id, ast.code AS asset_code, ast.name AS asset_name, ast.kind AS asset_kind,
       ast.quote_currency, ast.precision, ast.unit_price_micros, ast.asset_class_id,
       p.on_budget, p.in_allocation, p.asset_class_override_id, p.hidden, p.sortable_index, p.note
FROM positions p
JOIN accounts acc ON acc.id = p.account_id
JOIN assets ast ON ast.id = p.asset_id
WHERE p.id = ? AND p.budget_id = ?;

-- name: GetPositionBalancesByBudget :many
SELECT position_id,
       CAST(COALESCE(SUM(quantity_scaled), 0) AS INTEGER) AS qty_scaled,
       CAST(COALESCE(SUM(CASE WHEN cleared IN ('Cleared', 'Reconciled') THEN quantity_scaled ELSE 0 END), 0) AS INTEGER) AS cleared_qty_scaled,
       CAST(COALESCE(SUM(CASE WHEN cleared NOT IN ('Cleared', 'Reconciled') THEN quantity_scaled ELSE 0 END), 0) AS INTEGER) AS uncleared_qty_scaled,
       CAST(COALESCE(SUM(base_amount_minor), 0) AS INTEGER) AS book_base_minor
FROM transactions
WHERE budget_id = ? AND position_id != ''
GROUP BY position_id;

-- name: GetPositionBalancesByID :one
SELECT CAST(COALESCE(SUM(quantity_scaled), 0) AS INTEGER) AS qty_scaled,
       CAST(COALESCE(SUM(CASE WHEN cleared IN ('Cleared', 'Reconciled') THEN quantity_scaled ELSE 0 END), 0) AS INTEGER) AS cleared_qty_scaled,
       CAST(COALESCE(SUM(CASE WHEN cleared NOT IN ('Cleared', 'Reconciled') THEN quantity_scaled ELSE 0 END), 0) AS INTEGER) AS uncleared_qty_scaled,
       CAST(COALESCE(SUM(base_amount_minor), 0) AS INTEGER) AS book_base_minor
FROM transactions
WHERE budget_id = ? AND position_id = ?;

-- name: InsertPosition :exec
INSERT INTO positions (
    id, budget_id, account_id, asset_id, on_budget, in_allocation,
    asset_class_override_id, hidden, sortable_index, note
) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?);

-- name: DeletePositionByID :exec
DELETE FROM positions WHERE id = ? AND budget_id = ?;

-- name: GetPositionOnBudget :one
SELECT on_budget FROM positions WHERE id = ? AND budget_id = ?;

-- name: GetNextPositionSortIndex :one
SELECT CAST(COALESCE(MAX(sortable_index), -1) + 1 AS INTEGER) FROM positions WHERE account_id = ?;

-- name: ListAccountPositionCodes :many
SELECT p.id, a.code
FROM positions p
JOIN assets a ON a.id = p.asset_id
WHERE p.budget_id = ? AND p.account_id = ?
ORDER BY p.sortable_index ASC, p.id ASC;
