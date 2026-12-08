-- Canonical Schema v18 DDL for sqlc code generation (mirrors internal/vault/vault.go:execSchema).

CREATE TABLE IF NOT EXISTS _huey_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS budgets (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	currency_code TEXT NOT NULL DEFAULT 'USD',
	currency_locale TEXT NOT NULL DEFAULT 'en_US',
	date_locale TEXT NOT NULL DEFAULT 'en_US',
	source_type TEXT NOT NULL DEFAULT 'native',
	source_path TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS fx_rates (
	currency_code TEXT PRIMARY KEY,
	rate_to_base REAL NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS imported_ynab_sources (
	source_path TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL DEFAULT '',
	currency_code TEXT NOT NULL DEFAULT 'USD',
	imported_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	account_type TEXT NOT NULL DEFAULT 'Checking',
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS master_categories (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS categories (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	master_category_id TEXT NOT NULL REFERENCES master_categories(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	hidden BOOLEAN NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT '',
	target_amount_minor INTEGER DEFAULT NULL,
	autofill_mode TEXT NOT NULL DEFAULT '',
	autofill_avg_months INTEGER NOT NULL DEFAULT 0,
	allocation_asset_class_id TEXT NOT NULL DEFAULT '',
	is_savings INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS payees (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	target_account_id TEXT NOT NULL DEFAULT '',
	target_position_id TEXT NOT NULL DEFAULT '',
	auto_fill_category_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS monthly_budgets (
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	month TEXT NOT NULL,
	category_id TEXT NOT NULL,
	budgeted INTEGER NOT NULL DEFAULT 0,
	budgeted_minor INTEGER NOT NULL DEFAULT 0,
	decimal_places INTEGER NOT NULL DEFAULT 2,
	overspending_handling TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (budget_id, month, category_id)
);

CREATE TABLE IF NOT EXISTS transactions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	position_id TEXT NOT NULL DEFAULT '',
	date TEXT NOT NULL,
	amount INTEGER NOT NULL DEFAULT 0,
	amount_minor INTEGER NOT NULL DEFAULT 0,
	decimal_places INTEGER NOT NULL DEFAULT 2,
	quantity_scaled INTEGER NOT NULL DEFAULT 0,
	unit_price_micros INTEGER NOT NULL DEFAULT 0,
	base_amount_minor INTEGER NOT NULL DEFAULT 0,
	base_decimal_places INTEGER NOT NULL DEFAULT 2,
	payee_id TEXT NOT NULL DEFAULT '',
	category_id TEXT NOT NULL DEFAULT '',
	memo TEXT NOT NULL DEFAULT '',
	cleared TEXT NOT NULL DEFAULT 'Uncleared',
	flag TEXT NOT NULL DEFAULT '',
	transfer_account_id TEXT NOT NULL DEFAULT '',
	transfer_position_id TEXT NOT NULL DEFAULT '',
	transfer_transaction_id TEXT NOT NULL DEFAULT '',
	exchange_rate REAL NOT NULL DEFAULT 1.0,
	fx_rate REAL NOT NULL DEFAULT 1.0,
	external_id TEXT NOT NULL DEFAULT '',
	matched_tx_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sub_transactions (
	id TEXT PRIMARY KEY,
	transaction_id TEXT NOT NULL REFERENCES transactions(id) ON DELETE CASCADE,
	category_id TEXT NOT NULL DEFAULT '',
	amount INTEGER NOT NULL DEFAULT 0,
	amount_minor INTEGER NOT NULL DEFAULT 0,
	decimal_places INTEGER NOT NULL DEFAULT 2,
	base_amount_minor INTEGER NOT NULL DEFAULT 0,
	base_decimal_places INTEGER NOT NULL DEFAULT 2,
	memo TEXT NOT NULL DEFAULT '',
	flag TEXT NOT NULL DEFAULT '',
	payee_id TEXT NOT NULL DEFAULT '',
	transfer_account_id TEXT NOT NULL DEFAULT '',
	transfer_position_id TEXT NOT NULL DEFAULT '',
	transfer_transaction_id TEXT NOT NULL DEFAULT '',
	exchange_rate REAL NOT NULL DEFAULT 1.0,
	transfer_amount INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS scheduled_transactions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL,
	position_id TEXT NOT NULL DEFAULT '',
	date TEXT NOT NULL,
	frequency TEXT NOT NULL DEFAULT '',
	amount INTEGER NOT NULL DEFAULT 0,
	payee_id TEXT NOT NULL DEFAULT '',
	category_id TEXT NOT NULL DEFAULT '',
	memo TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS asset_classes (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '#18181B',
	asset_kind TEXT NOT NULL DEFAULT 'variable',
	target_pct_bps INTEGER NOT NULL DEFAULT 0,
	target_formula TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS allocation_settings (
	budget_id TEXT PRIMARY KEY REFERENCES budgets(id) ON DELETE CASCADE,
	user_age INTEGER NOT NULL DEFAULT 0,
	age_rule TEXT NOT NULL DEFAULT 'custom'
);

CREATE TABLE IF NOT EXISTS assets (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	code TEXT NOT NULL,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'cash',
	quote_currency TEXT NOT NULL DEFAULT '',
	precision INTEGER NOT NULL DEFAULT 2,
	asset_class_id TEXT NOT NULL DEFAULT '',
	ticker TEXT NOT NULL DEFAULT '',
	valuation_mode TEXT NOT NULL DEFAULT 'manual',
	unit_price_micros INTEGER NOT NULL DEFAULT 0,
	price_plugin_id TEXT NOT NULL DEFAULT '',
	price_params_json TEXT NOT NULL DEFAULT '',
	price_updated_at TEXT NOT NULL DEFAULT '',
	price_error TEXT NOT NULL DEFAULT '',
	notes TEXT NOT NULL DEFAULT '',
	UNIQUE(budget_id, code)
);

CREATE TABLE IF NOT EXISTS positions (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	on_budget INTEGER NOT NULL DEFAULT 0,
	in_allocation INTEGER NOT NULL DEFAULT 1,
	asset_class_override_id TEXT NOT NULL DEFAULT '',
	hidden INTEGER NOT NULL DEFAULT 0,
	sortable_index INTEGER NOT NULL DEFAULT 0,
	note TEXT NOT NULL DEFAULT '',
	UNIQUE(account_id, asset_id)
);

CREATE TABLE IF NOT EXISTS asset_prices (
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	date TEXT NOT NULL,
	price_micros INTEGER NOT NULL DEFAULT 0,
	rate REAL NOT NULL DEFAULT 0,
	quote_currency TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'manual',
	updated_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (asset_id, date)
);

CREATE TABLE IF NOT EXISTS import_parsers (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	account_id TEXT NOT NULL DEFAULT '',
	position_id TEXT NOT NULL DEFAULT '',
	file_types TEXT NOT NULL DEFAULT 'csv,html,pdf',
	script TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS automation_hooks (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	event_type TEXT NOT NULL DEFAULT 'on_transaction_added',
	script TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	priority INTEGER NOT NULL DEFAULT 100,
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS price_fetchers (
	id TEXT PRIMARY KEY,
	budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	script TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
