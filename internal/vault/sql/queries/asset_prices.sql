-- name: ListAssetPricesAll :many
SELECT asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at
FROM asset_prices
WHERE asset_id = ?
ORDER BY date DESC;

-- name: ListAssetPricesLimit :many
SELECT asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at
FROM asset_prices
WHERE asset_id = ?
ORDER BY date DESC
LIMIT ?;

-- name: UpsertAssetPrice :exec
INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetMaxAssetPriceDate :one
SELECT CAST(COALESCE(MAX(date), '') AS TEXT) FROM asset_prices WHERE asset_id = ?;
