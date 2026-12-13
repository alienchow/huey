-- name: ListPositionsWithMetaByBudget :many
SELECT p.id, p.budget_id, p.account_id, acc.name AS account_name, acc.account_type,
       p.asset_id, ast.code AS asset_code, ast.name AS asset_name, ast.kind AS asset_kind,
       ast.quote_currency, ast.precision, ast.unit_price_int, ast.unit_price_scale, ast.asset_class_id,
       p.on_budget, p.hidden, p.sortable_index, p.note
FROM positions p
JOIN accounts acc ON acc.id = p.account_id
JOIN assets ast ON ast.id = p.asset_id
WHERE p.budget_id = ?
ORDER BY acc.sortable_index ASC, lower(acc.name) ASC,
         CASE WHEN ast.kind = 'cash' THEN 0 ELSE 1 END ASC, p.sortable_index ASC, lower(ast.code) ASC;

-- name: GetPositionWithMetaByID :one
SELECT p.id, p.budget_id, p.account_id, acc.name AS account_name, acc.account_type,
       p.asset_id, ast.code AS asset_code, ast.name AS asset_name, ast.kind AS asset_kind,
       ast.quote_currency, ast.precision, ast.unit_price_int, ast.unit_price_scale, ast.asset_class_id,
       p.on_budget, p.hidden, p.sortable_index, p.note
FROM positions p
JOIN accounts acc ON acc.id = p.account_id
JOIN assets ast ON ast.id = p.asset_id
WHERE p.id = ? AND p.budget_id = ?;

-- name: ListPositionTxRowsByBudget :many
SELECT position_id, cleared, quantity_int, quantity_scale, base_amount_int, base_amount_scale
FROM transactions
WHERE budget_id = ? AND position_id != '';

-- name: ListPositionTxRowsByID :many
SELECT cleared, quantity_int, quantity_scale, base_amount_int, base_amount_scale
FROM transactions
WHERE budget_id = ? AND position_id = ?;

-- name: InsertPosition :exec
INSERT INTO positions (
    id, budget_id, account_id, asset_id, on_budget,
    hidden, sortable_index, note
) VALUES (?, ?, ?, ?, ?, 0, ?, ?);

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
