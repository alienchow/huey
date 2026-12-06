-- name: GetBudgetCurrency :one
SELECT currency_code FROM budgets WHERE id = ?;

-- name: GetAccountNameAndType :one
SELECT name, account_type FROM accounts WHERE id = ? AND budget_id = ?;

-- name: ListAccountsByBudget :many
SELECT id, budget_id, name, account_type, hidden, sortable_index, note
FROM accounts
WHERE budget_id = ?
ORDER BY hidden ASC, sortable_index ASC, name ASC;

-- name: UpdateAccountMetadata :exec
UPDATE accounts SET name = ?, account_type = ?, hidden = ?
WHERE id = ? AND budget_id = ?;

-- name: DeleteAccountByID :execresult
DELETE FROM accounts WHERE id = ? AND budget_id = ?;
