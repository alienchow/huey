-- name: ListAssetsByBudget :many
SELECT a.id, a.budget_id, a.code, a.name, a.kind, a.quote_currency, a.precision,
       a.asset_class_id, COALESCE(ac.name, '') AS asset_class_name, a.ticker, a.valuation_mode,
       a.unit_price_int, a.unit_price_scale, a.price_plugin_id, a.price_params_json,
       a.price_updated_at, a.price_error, a.notes
FROM assets a
LEFT JOIN asset_classes ac ON ac.id = a.asset_class_id
WHERE a.budget_id = ?
ORDER BY CASE WHEN a.kind = 'cash' THEN 0 ELSE 1 END ASC, lower(a.code) ASC, a.id ASC;

-- name: ListAssetPositionCountsByBudget :many
SELECT p.asset_id,
       CAST(COUNT(DISTINCT p.id) AS INTEGER) AS pos_count
FROM positions p
WHERE p.budget_id = ? AND p.hidden = 0
GROUP BY p.asset_id;

-- name: ListAssetTransactionQuantitiesByBudget :many
SELECT p.asset_id, t.quantity_int, t.quantity_scale
FROM positions p
JOIN transactions t ON t.budget_id = p.budget_id AND t.position_id = p.id
WHERE p.budget_id = ? AND p.hidden = 0;

-- name: InsertAsset :exec
INSERT INTO assets (
    id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
    ticker, valuation_mode, unit_price_int, unit_price_scale, price_plugin_id, price_params_json,
    price_updated_at, price_error, notes
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?);

-- name: UpdateAsset :execresult
UPDATE assets
SET code = ?, name = ?, kind = ?, quote_currency = ?, precision = ?, asset_class_id = ?,
    ticker = ?, valuation_mode = ?, unit_price_int = ?, unit_price_scale = ?, price_plugin_id = ?,
    price_params_json = ?, price_updated_at = ?, price_error = '', notes = ?
WHERE id = ? AND budget_id = ?;

-- name: DeleteAssetByID :execresult
DELETE FROM assets WHERE id = ? AND budget_id = ?;

-- name: CountPositionsByAsset :one
SELECT CAST(COUNT(*) AS INTEGER) FROM positions WHERE budget_id = ? AND asset_id = ?;

-- name: CountTransactionsByAsset :one
SELECT CAST(COUNT(*) AS INTEGER)
FROM transactions t
JOIN positions p ON p.id = t.position_id AND t.budget_id = p.budget_id
WHERE p.budget_id = ? AND p.asset_id = ?;

-- name: GetAssetMutableMeta :one
SELECT kind, precision FROM assets WHERE id = ? AND budget_id = ?;

-- name: GetAssetKindAndQuote :one
SELECT kind, quote_currency FROM assets WHERE id = ? AND budget_id = ?;

-- name: GetAssetDetailForPosition :one
SELECT code, name, kind, quote_currency, precision, unit_price_int, unit_price_scale, asset_class_id
FROM assets WHERE id = ? AND budget_id = ?;

-- name: AssetExistsInBudget :one
SELECT 1 FROM assets WHERE id = ? AND budget_id = ?;

-- name: AssetClassExistsInBudget :one
SELECT 1 FROM asset_classes WHERE id = ? AND budget_id = ?;

-- name: PriceFetcherExistsInBudget :one
SELECT 1 FROM price_fetchers WHERE id = ? AND budget_id = ?;

-- name: FindCashAssetByCode :one
SELECT id FROM assets WHERE budget_id = ? AND kind = 'cash' AND upper(code) = upper(?) LIMIT 1;

-- name: UpdateAssetLivePrice :exec
UPDATE assets SET unit_price_int = ?, unit_price_scale = ?, price_updated_at = ?, price_error = '' WHERE id = ?;
