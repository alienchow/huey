package vault

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const multiPortfolioSchemaDDL = `
CREATE TABLE IF NOT EXISTS portfolios (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	base_currency TEXT NOT NULL DEFAULT 'USD',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS portfolio_variables (
	id TEXT PRIMARY KEY,
	portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	value_int TEXT NOT NULL DEFAULT '0',
	value_scale INTEGER NOT NULL DEFAULT 0,
	sort_order INTEGER NOT NULL DEFAULT 0,
	UNIQUE(portfolio_id, name)
);
CREATE INDEX IF NOT EXISTS idx_portfolio_vars_portfolio ON portfolio_variables(portfolio_id);

CREATE TABLE IF NOT EXISTS portfolio_asset_classes (
	id TEXT PRIMARY KEY,
	portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	color TEXT NOT NULL DEFAULT '#18181B',
	asset_kind TEXT NOT NULL DEFAULT 'variable',
	target_formula TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_portfolio_classes_portfolio ON portfolio_asset_classes(portfolio_id);

CREATE TABLE IF NOT EXISTS portfolio_earmarks (
	id TEXT PRIMARY KEY,
	portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
	asset_class_id TEXT NOT NULL REFERENCES portfolio_asset_classes(id) ON DELETE CASCADE,
	asset_code TEXT NOT NULL,
	account_id TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT 'percent',
	amount_int TEXT NOT NULL DEFAULT '0',
	amount_scale INTEGER NOT NULL DEFAULT 0,
	currency_code TEXT NOT NULL DEFAULT '',
	within_class_formula TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	UNIQUE(portfolio_id, asset_class_id, asset_code, account_id)
);
CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_portfolio ON portfolio_earmarks(portfolio_id);
CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_code ON portfolio_earmarks(asset_code);
CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_account ON portfolio_earmarks(account_id, asset_code);

CREATE TABLE IF NOT EXISTS portfolio_account_priorities (
	id TEXT PRIMARY KEY,
	portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
	asset_class_id TEXT NOT NULL REFERENCES portfolio_asset_classes(id) ON DELETE CASCADE,
	asset_code TEXT NOT NULL DEFAULT '',
	account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	priority_order INTEGER NOT NULL DEFAULT 0,
	UNIQUE(portfolio_id, asset_class_id, asset_code, account_id)
);
CREATE INDEX IF NOT EXISTS idx_portfolio_priorities_lookup ON portfolio_account_priorities(portfolio_id, asset_class_id, asset_code, priority_order);
`

// MigrateV18ToV19 performs the interim v18 -> v19 migration:
//   - Adds *_int TEXT + *_scale INTEGER columns across all monetary/quantity/price/FX tables.
//   - Creates the 5 vault-global multi-portfolio tables.
//   - Losslessly backfills every row inside an atomic transaction and verifies zero-drift parity.
//   - Migrates legacy v18 single-portfolio allocation data (asset_classes, allocation_settings.user_age,
//     positions.in_allocation=1) into vault-global portfolios.
//   - Updates _huey_meta.schema_version = '19'.
func MigrateV18ToV19(db *sql.DB) error {
	// 1. Probe missing interim *_int + *_scale columns and legacy columns BEFORE db.Begin()
	// (single-connection pool cannot run schema probes on db while tx is open), then apply ALL DDL + DML atomically inside tx.
	type interimCol struct {
		table, col, def string
	}
	interimCols := []interimCol{
		{"fx_rates", "rate_int", "TEXT NOT NULL DEFAULT '1'"},
		{"fx_rates", "rate_scale", "INTEGER NOT NULL DEFAULT 0"},

		{"categories", "target_amount_int", "TEXT DEFAULT NULL"},
		{"categories", "target_amount_scale", "INTEGER DEFAULT NULL"},

		{"monthly_budgets", "budgeted_int", "TEXT NOT NULL DEFAULT '0'"},
		{"monthly_budgets", "budgeted_scale", "INTEGER NOT NULL DEFAULT 2"},

		{"transactions", "amount_int", "TEXT NOT NULL DEFAULT '0'"},
		{"transactions", "amount_scale", "INTEGER NOT NULL DEFAULT 2"},
		{"transactions", "quantity_int", "TEXT NOT NULL DEFAULT '0'"},
		{"transactions", "quantity_scale", "INTEGER NOT NULL DEFAULT 2"},
		{"transactions", "unit_price_int", "TEXT NOT NULL DEFAULT '0'"},
		{"transactions", "unit_price_scale", "INTEGER NOT NULL DEFAULT 6"},
		{"transactions", "base_amount_int", "TEXT NOT NULL DEFAULT '0'"},
		{"transactions", "base_amount_scale", "INTEGER NOT NULL DEFAULT 2"},
		{"transactions", "exchange_rate_int", "TEXT NOT NULL DEFAULT '1'"},
		{"transactions", "exchange_rate_scale", "INTEGER NOT NULL DEFAULT 0"},
		{"transactions", "fx_rate_int", "TEXT NOT NULL DEFAULT '1'"},
		{"transactions", "fx_rate_scale", "INTEGER NOT NULL DEFAULT 0"},

		{"sub_transactions", "amount_int", "TEXT NOT NULL DEFAULT '0'"},
		{"sub_transactions", "amount_scale", "INTEGER NOT NULL DEFAULT 2"},
		{"sub_transactions", "base_amount_int", "TEXT NOT NULL DEFAULT '0'"},
		{"sub_transactions", "base_amount_scale", "INTEGER NOT NULL DEFAULT 2"},
		{"sub_transactions", "exchange_rate_int", "TEXT NOT NULL DEFAULT '1'"},
		{"sub_transactions", "exchange_rate_scale", "INTEGER NOT NULL DEFAULT 0"},
		{"sub_transactions", "transfer_amount_int", "TEXT NOT NULL DEFAULT '0'"},
		{"sub_transactions", "transfer_amount_scale", "INTEGER NOT NULL DEFAULT 3"},

		{"scheduled_transactions", "amount_int", "TEXT NOT NULL DEFAULT '0'"},
		{"scheduled_transactions", "amount_scale", "INTEGER NOT NULL DEFAULT 3"},

		{"assets", "unit_price_int", "TEXT NOT NULL DEFAULT '0'"},
		{"assets", "unit_price_scale", "INTEGER NOT NULL DEFAULT 6"},

		{"asset_prices", "price_int", "TEXT NOT NULL DEFAULT '0'"},
		{"asset_prices", "price_scale", "INTEGER NOT NULL DEFAULT 6"},
		{"asset_prices", "rate_int", "TEXT NOT NULL DEFAULT '0'"},
		{"asset_prices", "rate_scale", "INTEGER NOT NULL DEFAULT 0"},
	}
	var missingInterim []interimCol
	for _, c := range interimCols {
		exists, err := columnExists(db, c.table, c.col)
		if err != nil {
			return fmt.Errorf("probe interim column %s.%s: %w", c.table, c.col, err)
		}
		if !exists {
			missingInterim = append(missingInterim, c)
		}
	}

	// Probe which legacy columns still exist (idempotent if already migrated or partially migrated).
	hasFXRateReal, _ := columnExists(db, "fx_rates", "rate_to_base")
	hasCatTargetMinor, _ := columnExists(db, "categories", "target_amount_minor")
	hasMBMinor, _ := columnExists(db, "monthly_budgets", "budgeted_minor")
	hasTxMinor, _ := columnExists(db, "transactions", "amount_minor")
	hasSubMinor, _ := columnExists(db, "sub_transactions", "amount_minor")
	hasSchedAmount, _ := columnExists(db, "scheduled_transactions", "amount")
	hasAssetMicros, _ := columnExists(db, "assets", "unit_price_micros")
	hasPriceMicros, _ := columnExists(db, "asset_prices", "price_micros")
	hasAllocSettings, _ := tableExists(db, "allocation_settings")
	hasPosInAlloc, _ := columnExists(db, "positions", "in_allocation")
	hasPosOverride, _ := columnExists(db, "positions", "asset_class_override_id")

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// 2. Atomically create multi-portfolio tables and add missing interim columns inside tx.
	if _, err := tx.Exec(multiPortfolioSchemaDDL); err != nil {
		return fmt.Errorf("create multi-portfolio tables: %w", err)
	}
	for _, c := range missingInterim {
		if _, err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" ADD COLUMN "%s" %s`, c.table, c.col, c.def)); err != nil {
			return fmt.Errorf("add interim column %s.%s: %w", c.table, c.col, err)
		}
	}

	// 3. Backfill fx_rates.
	if hasFXRateReal {
		type fxRow struct {
			code string
			rate float64
		}
		rows, err := tx.Query(`SELECT currency_code, rate_to_base FROM fx_rates`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []fxRow
		for rows.Next() {
			var r fxRow
			if err := rows.Scan(&r.code, &r.rate); err != nil {
				return err
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
		stmt, err := tx.Prepare(`UPDATE fx_rates SET rate_int = ?, rate_scale = ? WHERE currency_code = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range list {
			d, derr := DecimalFromFloat64Trimmed(r.rate, DefaultRateScale)
			if derr != nil || d.Sign() <= 0 {
				d = DecimalFromInt64(1, 0)
			}
			if _, err := stmt.Exec(d.IntString(), d.ScaleInt(), r.code); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	// 4. Backfill categories.target_amount_int / target_amount_scale.
	if hasCatTargetMinor {
		type catRow struct {
			id       string
			minor    sql.NullInt64
			currency string
		}
		rows, err := tx.Query(`
			SELECT c.id, c.target_amount_minor, COALESCE(b.currency_code, 'USD')
			FROM categories c
			LEFT JOIN budgets b ON b.id = c.budget_id
		`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []catRow
		for rows.Next() {
			var r catRow
			if err := rows.Scan(&r.id, &r.minor, &r.currency); err != nil {
				return err
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
		stmt, err := tx.Prepare(`UPDATE categories SET target_amount_int = ?, target_amount_scale = ? WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range list {
			if !r.minor.Valid {
				if _, err := stmt.Exec(nil, nil, r.id); err != nil {
					return err
				}
				continue
			}
			dp := CurrencyDecimalPlaces(r.currency)
			if _, err := stmt.Exec(strconv.FormatInt(r.minor.Int64, 10), dp, r.id); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	// 5. Backfill monthly_budgets.
	if hasMBMinor {
		if _, err := tx.Exec(`
			UPDATE monthly_budgets
			SET budgeted_int = CAST(budgeted_minor AS TEXT),
			    budgeted_scale = CASE
			        WHEN decimal_places < 0 THEN 0
			        WHEN decimal_places > 24 THEN 24
			        ELSE decimal_places
			    END
		`); err != nil {
			return fmt.Errorf("backfill monthly_budgets: %w", err)
		}
	}

	// 6. Backfill assets.unit_price_int / unit_price_scale.
	if hasAssetMicros {
		if _, err := tx.Exec(`
			UPDATE assets
			SET unit_price_int = CAST(unit_price_micros AS TEXT),
			    unit_price_scale = 6
		`); err != nil {
			return fmt.Errorf("backfill assets: %w", err)
		}
	}

	// 7. Backfill asset_prices.
	if hasPriceMicros {
		type apRow struct {
			assetID string
			date    string
			micros  int64
			rate    float64
		}
		rows, err := tx.Query(`SELECT asset_id, date, price_micros, rate FROM asset_prices`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []apRow
		for rows.Next() {
			var r apRow
			if err := rows.Scan(&r.assetID, &r.date, &r.micros, &r.rate); err != nil {
				return err
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
		stmt, err := tx.Prepare(`UPDATE asset_prices SET price_int = ?, price_scale = 6, rate_int = ?, rate_scale = ? WHERE asset_id = ? AND date = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range list {
			rd, derr := DecimalFromFloat64Trimmed(r.rate, DefaultRateScale)
			if derr != nil {
				rd = ZeroDecimal(0)
			}
			if _, err := stmt.Exec(strconv.FormatInt(r.micros, 10), rd.IntString(), rd.ScaleInt(), r.assetID, r.date); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	// 8. Backfill transactions.
	if hasTxMinor {
		// Load position -> asset precision map so quantity_scale is exact.
		posScale := make(map[string]int)
		posKind := make(map[string]string)
		pRows, err := tx.Query(`SELECT p.id, a.precision, a.kind FROM positions p JOIN assets a ON a.id = p.asset_id`)
		if err != nil {
			return err
		}
		defer pRows.Close()
		for pRows.Next() {
			var pid, kind string
			var prec int
			if err := pRows.Scan(&pid, &prec, &kind); err != nil {
				return err
			}
			posScale[pid] = clampScale(prec)
			posKind[pid] = kind
		}
		if err := pRows.Err(); err != nil {
			return err
		}
		_ = pRows.Close()

		type txRow struct {
			id           string
			positionID   string
			amountMinor  int64
			dp           int
			qtyScaled    int64
			unitMicros   int64
			baseMinor    int64
			baseDP       int
			exchangeRate float64
			fxRate       float64
		}
		rows, err := tx.Query(`
			SELECT id, position_id, amount_minor, decimal_places, quantity_scaled, unit_price_micros,
			       base_amount_minor, base_decimal_places, exchange_rate, fx_rate
			FROM transactions
		`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []txRow
		for rows.Next() {
			var r txRow
			if err := rows.Scan(&r.id, &r.positionID, &r.amountMinor, &r.dp, &r.qtyScaled, &r.unitMicros,
				&r.baseMinor, &r.baseDP, &r.exchangeRate, &r.fxRate); err != nil {
				return err
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()

		stmt, err := tx.Prepare(`
			UPDATE transactions
			SET amount_int = ?, amount_scale = ?,
			    quantity_int = ?, quantity_scale = ?,
			    unit_price_int = ?, unit_price_scale = 6,
			    base_amount_int = ?, base_amount_scale = ?,
			    exchange_rate_int = ?, exchange_rate_scale = ?,
			    fx_rate_int = ?, fx_rate_scale = ?
			WHERE id = ?
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range list {
			amtScale := clampScale(r.dp)
			baseScale := clampScale(r.baseDP)
			qScale := amtScale
			if ps, ok := posScale[r.positionID]; ok {
				qScale = ps
			}
			qty := r.qtyScaled
			if qty == 0 && r.amountMinor != 0 && posKind[r.positionID] == AssetKindCash {
				qty = r.amountMinor
				qScale = amtScale
			}
			exDec, err := DecimalFromFloat64Trimmed(r.exchangeRate, DefaultRateScale)
			if err != nil || exDec.Sign() <= 0 {
				exDec = DecimalFromInt64(1, 0)
			}
			fxDec, err := DecimalFromFloat64Trimmed(r.fxRate, DefaultRateScale)
			if err != nil || fxDec.Sign() <= 0 {
				fxDec = DecimalFromInt64(1, 0)
			}
			if _, err := stmt.Exec(
				strconv.FormatInt(r.amountMinor, 10), amtScale,
				strconv.FormatInt(qty, 10), qScale,
				strconv.FormatInt(r.unitMicros, 10),
				strconv.FormatInt(r.baseMinor, 10), baseScale,
				exDec.IntString(), exDec.ScaleInt(),
				fxDec.IntString(), fxDec.ScaleInt(),
				r.id,
			); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	// 9. Backfill sub_transactions.
	if hasSubMinor {
		type subRow struct {
			id           string
			amountMinor  int64
			dp           int
			baseMinor    int64
			baseDP       int
			exchangeRate float64
			transferAmt  int64
		}
		rows, err := tx.Query(`
			SELECT id, amount_minor, decimal_places, base_amount_minor, base_decimal_places, exchange_rate, transfer_amount
			FROM sub_transactions
		`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []subRow
		for rows.Next() {
			var r subRow
			if err := rows.Scan(&r.id, &r.amountMinor, &r.dp, &r.baseMinor, &r.baseDP, &r.exchangeRate, &r.transferAmt); err != nil {
				return err
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
		stmt, err := tx.Prepare(`
			UPDATE sub_transactions
			SET amount_int = ?, amount_scale = ?,
			    base_amount_int = ?, base_amount_scale = ?,
			    exchange_rate_int = ?, exchange_rate_scale = ?,
			    transfer_amount_int = ?, transfer_amount_scale = 3
			WHERE id = ?
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, r := range list {
			exDec, err := DecimalFromFloat64Trimmed(r.exchangeRate, DefaultRateScale)
			if err != nil || exDec.Sign() <= 0 {
				exDec = DecimalFromInt64(1, 0)
			}
			if _, err := stmt.Exec(
				strconv.FormatInt(r.amountMinor, 10), clampScale(r.dp),
				strconv.FormatInt(r.baseMinor, 10), clampScale(r.baseDP),
				exDec.IntString(), exDec.ScaleInt(),
				strconv.FormatInt(r.transferAmt, 10),
				r.id,
			); err != nil {
				return err
			}
		}
		_ = stmt.Close()
	}

	// 10. Backfill scheduled_transactions (legacy amount is milliunits = scale 3).
	if hasSchedAmount {
		if _, err := tx.Exec(`
			UPDATE scheduled_transactions
			SET amount_int = CAST(amount AS TEXT),
			    amount_scale = 3
		`); err != nil {
			return fmt.Errorf("backfill scheduled_transactions: %w", err)
		}
	}

	// 11. Parity verification invariants inside the transaction before migrating portfolios.
	if hasTxMinor {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM transactions
			WHERE CAST(amount_minor AS TEXT) != amount_int
			   OR CAST(base_amount_minor AS TEXT) != base_amount_int
			   OR CAST(unit_price_micros AS TEXT) != unit_price_int
			   OR (quantity_scaled != 0 AND CAST(quantity_scaled AS TEXT) != quantity_int)
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify transactions parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d transactions mismatched", mismatch)
		}
	}
	if hasMBMinor {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM monthly_budgets
			WHERE CAST(budgeted_minor AS TEXT) != budgeted_int
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify monthly_budgets parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d monthly_budgets mismatched", mismatch)
		}
	}
	if hasSubMinor {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM sub_transactions
			WHERE CAST(amount_minor AS TEXT) != amount_int OR CAST(base_amount_minor AS TEXT) != base_amount_int
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify sub_transactions parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d sub_transactions mismatched", mismatch)
		}
	}
	if hasCatTargetMinor {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM categories
			WHERE target_amount_minor IS NOT NULL AND CAST(target_amount_minor AS TEXT) != target_amount_int
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify categories parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d categories target mismatched", mismatch)
		}
	}
	if hasAssetMicros {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM assets
			WHERE CAST(unit_price_micros AS TEXT) != unit_price_int
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify assets parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d assets unit_price mismatched", mismatch)
		}
	}
	if hasPriceMicros {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM asset_prices
			WHERE CAST(price_micros AS TEXT) != price_int
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify asset_prices parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d asset_prices mismatched", mismatch)
		}
	}
	if hasSchedAmount {
		var mismatch int
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM scheduled_transactions
			WHERE CAST(amount AS TEXT) != amount_int
		`).Scan(&mismatch); err != nil {
			return fmt.Errorf("verify scheduled_transactions parity: %w", err)
		}
		if mismatch > 0 {
			return fmt.Errorf("v19 parity check failed: %d scheduled_transactions mismatched", mismatch)
		}
	}

	// 12. Migrate v18 single-portfolio allocation data into vault-global multi-portfolio tables (only if portfolios is empty).
	var existingPortfolios int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM portfolios`).Scan(&existingPortfolios)
	if existingPortfolios == 0 {
		if err := migrateLegacyAllocationToPortfoliosTx(tx, hasAllocSettings, hasPosInAlloc, hasPosOverride); err != nil {
			return fmt.Errorf("migrate legacy allocation to portfolios: %w", err)
		}
	}

	// 13. Record Schema v19 interim version.
	if _, err := tx.Exec(`INSERT OR REPLACE INTO _huey_meta (key, value) VALUES ('schema_version', '19')`); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateLegacyAllocationToPortfoliosTx(tx *sql.Tx, hasAllocSettings, hasPosInAlloc, hasPosOverride bool) error {
	type budgetInfo struct {
		id       string
		name     string
		currency string
	}
	bRows, err := tx.Query(`SELECT id, name, currency_code FROM budgets ORDER BY created_at ASC`)
	if err != nil {
		return err
	}
	defer bRows.Close()
	var budgets []budgetInfo
	for bRows.Next() {
		var b budgetInfo
		if err := bRows.Scan(&b.id, &b.name, &b.currency); err != nil {
			return err
		}
		if b.currency == "" {
			b.currency = "USD"
		}
		budgets = append(budgets, b)
	}
	if err := bRows.Err(); err != nil {
		return err
	}
	_ = bRows.Close()
	if len(budgets) == 0 {
		return nil
	}

	now := time.Now().UTC().Format(time.RFC3339)

	// Precompute exact per-position units from backfilled transactions (quantity_int, quantity_scale).
	posUnitsMap := make(map[string]Decimal)
	if hasPosInAlloc {
		qRows, err := tx.Query(`SELECT position_id, quantity_int, quantity_scale FROM transactions WHERE position_id != ''`)
		if err != nil {
			return err
		}
		defer qRows.Close()
		for qRows.Next() {
			var pid, qInt string
			var qScale int
			if err := qRows.Scan(&pid, &qInt, &qScale); err != nil {
				return err
			}
			d, err := DecimalFromIntScale(qInt, qScale)
			if err != nil {
				continue
			}
			if cur, ok := posUnitsMap[pid]; ok {
				posUnitsMap[pid] = cur.Add(d)
			} else {
				posUnitsMap[pid] = d
			}
		}
		if err := qRows.Err(); err != nil {
			return err
		}
		_ = qRows.Close()
	}

	// Pre-scan all non-hidden positions globally to detect whether an asset_code spans
	// multiple (budget, effective_class) buckets or has unallocated (in_allocation=0) positions.
	type codeBucketKey struct {
		budgetID string
		classID  string
		code     string
	}
	codeHasUnalloc := make(map[string]bool)
	codeBucketCount := make(map[string]int)
	if hasPosInAlloc {
		overrideCol := "''"
		if hasPosOverride {
			overrideCol = "p.asset_class_override_id"
		}
		gRows, err := tx.Query(fmt.Sprintf(`
			SELECT p.budget_id, upper(a.code), a.asset_class_id, %s, p.in_allocation
			FROM positions p
			JOIN assets a ON a.id = p.asset_id
			WHERE p.hidden = 0
		`, overrideCol))
		if err != nil {
			return err
		}
		defer gRows.Close()
		seenBuckets := make(map[codeBucketKey]bool)
		for gRows.Next() {
			var bid, code, cid, oid string
			var inAlloc int
			if err := gRows.Scan(&bid, &code, &cid, &oid, &inAlloc); err != nil {
				return err
			}
			code = strings.ToUpper(strings.TrimSpace(code))
			if code == "" {
				continue
			}
			if inAlloc == 0 {
				codeHasUnalloc[code] = true
				continue
			}
			effClass := strings.TrimSpace(oid)
			if effClass == "" {
				effClass = strings.TrimSpace(cid)
			}
			bk := codeBucketKey{budgetID: bid, classID: effClass, code: code}
			if !seenBuckets[bk] {
				seenBuckets[bk] = true
				codeBucketCount[code]++
			}
		}
		if err := gRows.Err(); err != nil {
			return err
		}
		_ = gRows.Close()
	}

	for bIdx, b := range budgets {
		// Load legacy asset_classes for this budget.
		type oldClass struct {
			id        string
			name      string
			color     string
			kind      string
			targetBps int64
			formula   string
			sortOrder int
		}
		var classes []oldClass
		cRows, err := tx.Query(`
			SELECT id, name, color, asset_kind, target_pct_bps, target_formula, sort_order
			FROM asset_classes
			WHERE budget_id = ?
			ORDER BY sort_order ASC, name ASC
		`, b.id)
		if err != nil {
			return err
		}
		defer cRows.Close()
		for cRows.Next() {
			var c oldClass
			if err := cRows.Scan(&c.id, &c.name, &c.color, &c.kind, &c.targetBps, &c.formula, &c.sortOrder); err != nil {
				return err
			}
			classes = append(classes, c)
		}
		if err := cRows.Err(); err != nil {
			return err
		}
		_ = cRows.Close()

		var userAge int
		if hasAllocSettings {
			_ = tx.QueryRow(`SELECT user_age FROM allocation_settings WHERE budget_id = ?`, b.id).Scan(&userAge)
		}

		// Collect positions with in_allocation=1 for this budget.
		type oldAllocPos struct {
			posID      string
			code       string
			classID    string
			overrideID string
		}
		var allocPositions []oldAllocPos
		if hasPosInAlloc {
			overrideCol := "''"
			if hasPosOverride {
				overrideCol = "p.asset_class_override_id"
			}
			pRows, err := tx.Query(fmt.Sprintf(`
				SELECT p.id, upper(a.code), a.asset_class_id, %s
				FROM positions p
				JOIN assets a ON a.id = p.asset_id
				WHERE p.budget_id = ? AND p.hidden = 0 AND p.in_allocation = 1
				ORDER BY p.sortable_index ASC, a.code ASC
			`, overrideCol), b.id)
			if err != nil {
				return err
			}
			defer pRows.Close()
			for pRows.Next() {
				var ap oldAllocPos
				if err := pRows.Scan(&ap.posID, &ap.code, &ap.classID, &ap.overrideID); err != nil {
					return err
				}
				allocPositions = append(allocPositions, ap)
			}
			if err := pRows.Err(); err != nil {
				return err
			}
			_ = pRows.Close()
		}

		if len(classes) == 0 && userAge == 0 && len(allocPositions) == 0 {
			continue
		}

		portfolioName := "Main Portfolio"
		if len(budgets) > 1 {
			portfolioName = strings.TrimSpace(b.name) + " Portfolio"
		}
		portfolioID := uuid.NewString()
		if _, err := tx.Exec(`
			INSERT INTO portfolios (id, name, base_currency, sort_order, created_at)
			VALUES (?, ?, ?, ?, ?)
		`, portfolioID, portfolioName, strings.ToUpper(b.currency), bIdx, now); err != nil {
			return err
		}

		if userAge > 0 {
			if _, err := tx.Exec(`
				INSERT INTO portfolio_variables (id, portfolio_id, name, value_int, value_scale, sort_order)
				VALUES (?, ?, 'age', ?, 0, 0)
			`, uuid.NewString(), portfolioID, strconv.Itoa(userAge)); err != nil {
				return err
			}
		}

		hasAnyFormula := false
		for _, c := range classes {
			if strings.TrimSpace(c.formula) != "" {
				hasAnyFormula = true
				break
			}
		}

		classIDMap := make(map[string]string, len(classes))
		firstClassID := ""
		for _, c := range classes {
			newClassID := uuid.NewString()
			classIDMap[c.id] = newClassID
			if firstClassID == "" {
				firstClassID = newClassID
			}
			formula := strings.TrimSpace(c.formula)
			if formula == "" {
				if c.targetBps > 0 {
					formula = DecimalFromInt64(c.targetBps, 2).TrimString()
				} else if !hasAnyFormula {
					// Preserve explicit 0% on non-formula legacy classes instead of turning them into auto-split remainder.
					formula = "0"
				}
			}
			if _, err := tx.Exec(`
				INSERT INTO portfolio_asset_classes (id, portfolio_id, name, color, asset_kind, target_formula, sort_order)
				VALUES (?, ?, ?, ?, ?, ?, ?)
			`, newClassID, portfolioID, c.name, c.color, c.kind, formula, c.sortOrder); err != nil {
				return err
			}
		}

		// Aggregate allocated units per (newCID, asset_code) so same-budget multi-class overrides
		// (e.g., SGD in Social Security + SGD in Cash) are preserved losslessly without double-counting.
		type classCodeKey struct {
			classID string
			code    string
		}
		type classCodeBucket struct {
			key   classCodeKey
			units Decimal
		}
		bucketIdx := make(map[classCodeKey]int)
		var buckets []classCodeBucket
		for _, ap := range allocPositions {
			code := strings.ToUpper(strings.TrimSpace(ap.code))
			if code == "" {
				continue
			}
			oldCID := strings.TrimSpace(ap.overrideID)
			if oldCID == "" {
				oldCID = strings.TrimSpace(ap.classID)
			}
			newCID := classIDMap[oldCID]
			if newCID == "" {
				newCID = firstClassID
			}
			if newCID == "" {
				continue
			}
			k := classCodeKey{classID: newCID, code: code}
			u := posUnitsMap[ap.posID]
			if idx, ok := bucketIdx[k]; ok {
				buckets[idx].units = buckets[idx].units.Add(u)
			} else {
				bucketIdx[k] = len(buckets)
				buckets = append(buckets, classCodeBucket{key: k, units: u})
			}
		}

		earmarkOrder := 0
		for _, bk := range buckets {
			code := bk.key.code
			useFixedUnits := codeBucketCount[code] > 1 || codeHasUnalloc[code]
			if useFixedUnits {
				if !bk.units.IsPos() {
					continue
				}
				u := bk.units.Normalize()
				if _, err := tx.Exec(`
					INSERT OR IGNORE INTO portfolio_earmarks (
						id, portfolio_id, asset_class_id, asset_code, mode, amount_int, amount_scale,
						currency_code, within_class_formula, sort_order
					) VALUES (?, ?, ?, ?, 'fixed_units', ?, ?, '', '', ?)
				`, uuid.NewString(), portfolioID, bk.key.classID, code, u.IntString(), u.Scale, earmarkOrder); err != nil {
					return err
				}
				earmarkOrder++
			} else {
				if _, err := tx.Exec(`
					INSERT OR IGNORE INTO portfolio_earmarks (
						id, portfolio_id, asset_class_id, asset_code, mode, amount_int, amount_scale,
						currency_code, within_class_formula, sort_order
					) VALUES (?, ?, ?, ?, 'percent', '100', 0, '', '', ?)
				`, uuid.NewString(), portfolioID, bk.key.classID, code, earmarkOrder); err != nil {
					return err
				}
				earmarkOrder++
			}
		}
	}
	return nil
}

// MigrateV19ToV20 performs the clean v19 -> v20 migration:
//   - Atomically rebuilds tables to drop all legacy INTEGER/REAL monetary/quantity/price/FX columns,
//     allocation_settings, positions.in_allocation, positions.asset_class_override_id,
//     and categories.allocation_asset_class_id.
//   - Recreates all indexes including v20 covering indexes.
//   - Updates _huey_meta.schema_version = '20'.
func MigrateV19ToV20(db *sql.DB) error {
	// Check if already clean v20 (legacy columns already dropped).
	hasFXReal, _ := columnExists(db, "fx_rates", "rate_to_base")
	hasCatMinor, _ := columnExists(db, "categories", "target_amount_minor")
	hasCatAlloc, _ := columnExists(db, "categories", "allocation_asset_class_id")
	hasMBMinor, _ := columnExists(db, "monthly_budgets", "budgeted_minor")
	hasTxMinor, _ := columnExists(db, "transactions", "amount_minor")
	hasSubMinor, _ := columnExists(db, "sub_transactions", "amount_minor")
	hasSchedAmt, _ := columnExists(db, "scheduled_transactions", "amount")
	hasAssetMicros, _ := columnExists(db, "assets", "unit_price_micros")
	hasPosInAlloc, _ := columnExists(db, "positions", "in_allocation")
	hasPosOverride, _ := columnExists(db, "positions", "asset_class_override_id")
	hasPriceMicros, _ := columnExists(db, "asset_prices", "price_micros")
	hasAllocSettings, _ := tableExists(db, "allocation_settings")

	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, _ = db.Exec(`PRAGMA foreign_keys = ON`)
	}()

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if hasFXReal {
		if _, err := tx.Exec(`
			CREATE TABLE fx_rates_v20 (
				currency_code TEXT PRIMARY KEY,
				rate_int TEXT NOT NULL DEFAULT '1',
				rate_scale INTEGER NOT NULL DEFAULT 0,
				updated_at TEXT NOT NULL
			);
			INSERT INTO fx_rates_v20 (currency_code, rate_int, rate_scale, updated_at)
			SELECT currency_code, rate_int, rate_scale, updated_at FROM fx_rates;
			DROP TABLE fx_rates;
			ALTER TABLE fx_rates_v20 RENAME TO fx_rates;
		`); err != nil {
			return fmt.Errorf("rebuild fx_rates: %w", err)
		}
	}

	if hasCatMinor || hasCatAlloc {
		if _, err := tx.Exec(`
			CREATE TABLE categories_v20 (
				id TEXT PRIMARY KEY,
				budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
				master_category_id TEXT NOT NULL REFERENCES master_categories(id) ON DELETE CASCADE,
				name TEXT NOT NULL,
				hidden BOOLEAN NOT NULL DEFAULT 0,
				sortable_index INTEGER NOT NULL DEFAULT 0,
				note TEXT NOT NULL DEFAULT '',
				target_amount_int TEXT DEFAULT NULL,
				target_amount_scale INTEGER DEFAULT NULL,
				autofill_mode TEXT NOT NULL DEFAULT '',
				autofill_avg_months INTEGER NOT NULL DEFAULT 0,
				is_savings INTEGER NOT NULL DEFAULT 0
			);
			INSERT INTO categories_v20 (
				id, budget_id, master_category_id, name, hidden, sortable_index, note,
				target_amount_int, target_amount_scale, autofill_mode, autofill_avg_months, is_savings
			)
			SELECT id, budget_id, master_category_id, name, hidden, sortable_index, note,
			       target_amount_int, target_amount_scale, autofill_mode, autofill_avg_months, is_savings
			FROM categories;
			DROP TABLE categories;
			ALTER TABLE categories_v20 RENAME TO categories;
			CREATE INDEX IF NOT EXISTS idx_cats_budget ON categories(budget_id);
		`); err != nil {
			return fmt.Errorf("rebuild categories: %w", err)
		}
	}

	if hasMBMinor {
		if _, err := tx.Exec(`
			CREATE TABLE monthly_budgets_v20 (
				budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
				month TEXT NOT NULL,
				category_id TEXT NOT NULL,
				budgeted_int TEXT NOT NULL DEFAULT '0',
				budgeted_scale INTEGER NOT NULL DEFAULT 2,
				overspending_handling TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (budget_id, month, category_id)
			);
			INSERT INTO monthly_budgets_v20 (
				budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling
			)
			SELECT budget_id, month, category_id, budgeted_int, budgeted_scale, overspending_handling
			FROM monthly_budgets;
			DROP TABLE monthly_budgets;
			ALTER TABLE monthly_budgets_v20 RENAME TO monthly_budgets;
			CREATE INDEX IF NOT EXISTS idx_monthly_budgets_lookup ON monthly_budgets(budget_id, month);
		`); err != nil {
			return fmt.Errorf("rebuild monthly_budgets: %w", err)
		}
	}

	if hasTxMinor {
		if _, err := tx.Exec(`
			CREATE TABLE transactions_v20 (
				id TEXT PRIMARY KEY,
				budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
				account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
				position_id TEXT NOT NULL DEFAULT '',
				date TEXT NOT NULL,
				amount_int TEXT NOT NULL DEFAULT '0',
				amount_scale INTEGER NOT NULL DEFAULT 2,
				quantity_int TEXT NOT NULL DEFAULT '0',
				quantity_scale INTEGER NOT NULL DEFAULT 2,
				unit_price_int TEXT NOT NULL DEFAULT '0',
				unit_price_scale INTEGER NOT NULL DEFAULT 6,
				base_amount_int TEXT NOT NULL DEFAULT '0',
				base_amount_scale INTEGER NOT NULL DEFAULT 2,
				payee_id TEXT NOT NULL DEFAULT '',
				category_id TEXT NOT NULL DEFAULT '',
				memo TEXT NOT NULL DEFAULT '',
				cleared TEXT NOT NULL DEFAULT 'Uncleared',
				flag TEXT NOT NULL DEFAULT '',
				transfer_account_id TEXT NOT NULL DEFAULT '',
				transfer_position_id TEXT NOT NULL DEFAULT '',
				transfer_transaction_id TEXT NOT NULL DEFAULT '',
				exchange_rate_int TEXT NOT NULL DEFAULT '1',
				exchange_rate_scale INTEGER NOT NULL DEFAULT 0,
				fx_rate_int TEXT NOT NULL DEFAULT '1',
				fx_rate_scale INTEGER NOT NULL DEFAULT 0,
				external_id TEXT NOT NULL DEFAULT '',
				matched_tx_id TEXT NOT NULL DEFAULT ''
			);
			INSERT INTO transactions_v20 (
				id, budget_id, account_id, position_id, date,
				amount_int, amount_scale, quantity_int, quantity_scale,
				unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
				payee_id, category_id, memo, cleared, flag,
				transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale,
				external_id, matched_tx_id
			)
			SELECT id, budget_id, account_id, position_id, date,
			       amount_int, amount_scale, quantity_int, quantity_scale,
			       unit_price_int, unit_price_scale, base_amount_int, base_amount_scale,
			       payee_id, category_id, memo, cleared, flag,
			       transfer_account_id, transfer_position_id, transfer_transaction_id,
			       exchange_rate_int, exchange_rate_scale, fx_rate_int, fx_rate_scale,
			       external_id, matched_tx_id
			FROM transactions;
			DROP TABLE transactions;
			ALTER TABLE transactions_v20 RENAME TO transactions;
			CREATE INDEX IF NOT EXISTS idx_tx_budget_date ON transactions(budget_id, date DESC);
			CREATE INDEX IF NOT EXISTS idx_tx_account_date ON transactions(account_id, date DESC);
			CREATE INDEX IF NOT EXISTS idx_tx_category ON transactions(budget_id, category_id);
		`); err != nil {
			return fmt.Errorf("rebuild transactions: %w", err)
		}
	}

	if hasSubMinor {
		if _, err := tx.Exec(`
			CREATE TABLE sub_transactions_v20 (
				id TEXT PRIMARY KEY,
				transaction_id TEXT NOT NULL REFERENCES transactions(id) ON DELETE CASCADE,
				category_id TEXT NOT NULL DEFAULT '',
				amount_int TEXT NOT NULL DEFAULT '0',
				amount_scale INTEGER NOT NULL DEFAULT 2,
				base_amount_int TEXT NOT NULL DEFAULT '0',
				base_amount_scale INTEGER NOT NULL DEFAULT 2,
				memo TEXT NOT NULL DEFAULT '',
				flag TEXT NOT NULL DEFAULT '',
				payee_id TEXT NOT NULL DEFAULT '',
				transfer_account_id TEXT NOT NULL DEFAULT '',
				transfer_position_id TEXT NOT NULL DEFAULT '',
				transfer_transaction_id TEXT NOT NULL DEFAULT '',
				exchange_rate_int TEXT NOT NULL DEFAULT '1',
				exchange_rate_scale INTEGER NOT NULL DEFAULT 0,
				transfer_amount_int TEXT NOT NULL DEFAULT '0',
				transfer_amount_scale INTEGER NOT NULL DEFAULT 3
			);
			INSERT INTO sub_transactions_v20 (
				id, transaction_id, category_id, amount_int, amount_scale,
				base_amount_int, base_amount_scale, memo, flag, payee_id,
				transfer_account_id, transfer_position_id, transfer_transaction_id,
				exchange_rate_int, exchange_rate_scale, transfer_amount_int, transfer_amount_scale
			)
			SELECT id, transaction_id, category_id, amount_int, amount_scale,
			       base_amount_int, base_amount_scale, memo, flag, payee_id,
			       transfer_account_id, transfer_position_id, transfer_transaction_id,
			       exchange_rate_int, exchange_rate_scale, transfer_amount_int, transfer_amount_scale
			FROM sub_transactions;
			DROP TABLE sub_transactions;
			ALTER TABLE sub_transactions_v20 RENAME TO sub_transactions;
			CREATE INDEX IF NOT EXISTS idx_subtx_tx ON sub_transactions(transaction_id);
		`); err != nil {
			return fmt.Errorf("rebuild sub_transactions: %w", err)
		}
	}

	if hasSchedAmt {
		if _, err := tx.Exec(`
			CREATE TABLE scheduled_transactions_v20 (
				id TEXT PRIMARY KEY,
				budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
				account_id TEXT NOT NULL,
				position_id TEXT NOT NULL DEFAULT '',
				date TEXT NOT NULL,
				frequency TEXT NOT NULL DEFAULT '',
				amount_int TEXT NOT NULL DEFAULT '0',
				amount_scale INTEGER NOT NULL DEFAULT 3,
				payee_id TEXT NOT NULL DEFAULT '',
				category_id TEXT NOT NULL DEFAULT '',
				memo TEXT NOT NULL DEFAULT ''
			);
			INSERT INTO scheduled_transactions_v20 (
				id, budget_id, account_id, position_id, date, frequency,
				amount_int, amount_scale, payee_id, category_id, memo
			)
			SELECT id, budget_id, account_id, position_id, date, frequency,
			       amount_int, amount_scale, payee_id, category_id, memo
			FROM scheduled_transactions;
			DROP TABLE scheduled_transactions;
			ALTER TABLE scheduled_transactions_v20 RENAME TO scheduled_transactions;
		`); err != nil {
			return fmt.Errorf("rebuild scheduled_transactions: %w", err)
		}
	}

	if hasAssetMicros {
		if _, err := tx.Exec(`
			CREATE TABLE assets_v20 (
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
				unit_price_int TEXT NOT NULL DEFAULT '0',
				unit_price_scale INTEGER NOT NULL DEFAULT 6,
				price_plugin_id TEXT NOT NULL DEFAULT '',
				price_params_json TEXT NOT NULL DEFAULT '',
				price_updated_at TEXT NOT NULL DEFAULT '',
				price_error TEXT NOT NULL DEFAULT '',
				notes TEXT NOT NULL DEFAULT '',
				UNIQUE(budget_id, code)
			);
			INSERT INTO assets_v20 (
				id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
				ticker, valuation_mode, unit_price_int, unit_price_scale,
				price_plugin_id, price_params_json, price_updated_at, price_error, notes
			)
			SELECT id, budget_id, code, name, kind, quote_currency, precision, asset_class_id,
			       ticker, valuation_mode, unit_price_int, unit_price_scale,
			       price_plugin_id, price_params_json, price_updated_at, price_error, notes
			FROM assets;
			DROP TABLE assets;
			ALTER TABLE assets_v20 RENAME TO assets;
			CREATE INDEX IF NOT EXISTS idx_assets_budget_kind ON assets(budget_id, kind);
		`); err != nil {
			return fmt.Errorf("rebuild assets: %w", err)
		}
	}

	if hasPosInAlloc || hasPosOverride {
		if _, err := tx.Exec(`
			CREATE TABLE positions_v20 (
				id TEXT PRIMARY KEY,
				budget_id TEXT NOT NULL REFERENCES budgets(id) ON DELETE CASCADE,
				account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
				asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
				on_budget INTEGER NOT NULL DEFAULT 0,
				hidden INTEGER NOT NULL DEFAULT 0,
				sortable_index INTEGER NOT NULL DEFAULT 0,
				note TEXT NOT NULL DEFAULT '',
				UNIQUE(account_id, asset_id)
			);
			INSERT INTO positions_v20 (
				id, budget_id, account_id, asset_id, on_budget, hidden, sortable_index, note
			)
			SELECT id, budget_id, account_id, asset_id, on_budget, hidden, sortable_index, note
			FROM positions;
			DROP TABLE positions;
			ALTER TABLE positions_v20 RENAME TO positions;
			CREATE INDEX IF NOT EXISTS idx_positions_budget_account ON positions(budget_id, account_id);
			CREATE INDEX IF NOT EXISTS idx_positions_budget_asset ON positions(budget_id, asset_id);
			CREATE INDEX IF NOT EXISTS idx_positions_budget_onbudget ON positions(budget_id, on_budget);
		`); err != nil {
			return fmt.Errorf("rebuild positions: %w", err)
		}
	}

	if hasPriceMicros {
		if _, err := tx.Exec(`
			CREATE TABLE asset_prices_v20 (
				asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
				date TEXT NOT NULL,
				price_int TEXT NOT NULL DEFAULT '0',
				price_scale INTEGER NOT NULL DEFAULT 6,
				rate_int TEXT NOT NULL DEFAULT '0',
				rate_scale INTEGER NOT NULL DEFAULT 0,
				quote_currency TEXT NOT NULL DEFAULT '',
				source TEXT NOT NULL DEFAULT 'manual',
				updated_at TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (asset_id, date)
			);
			INSERT INTO asset_prices_v20 (
				asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at
			)
			SELECT asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at
			FROM asset_prices;
			DROP TABLE asset_prices;
			ALTER TABLE asset_prices_v20 RENAME TO asset_prices;
			CREATE INDEX IF NOT EXISTS idx_asset_prices_asset_date ON asset_prices(asset_id, date DESC);
		`); err != nil {
			return fmt.Errorf("rebuild asset_prices: %w", err)
		}
	}

	if hasAllocSettings {
		if _, err := tx.Exec(`DROP TABLE IF EXISTS allocation_settings`); err != nil {
			return fmt.Errorf("drop allocation_settings: %w", err)
		}
	}

	if _, err := tx.Exec(`INSERT OR REPLACE INTO _huey_meta (key, value) VALUES ('schema_version', '20')`); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	// Re-enable foreign keys and verify referential integrity, then ensure v20 covering indexes.
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	fkRows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("v20 foreign_key_check: %w", err)
	}
	defer fkRows.Close()
	var fkViolations int
	for fkRows.Next() {
		fkViolations++
	}
	if err := fkRows.Err(); err != nil {
		return fmt.Errorf("v20 foreign_key_check: %w", err)
	}
	_ = fkRows.Close()
	if fkViolations > 0 {
		return fmt.Errorf("v20 migration failed foreign_key_check with %d violation(s)", fkViolations)
	}
	if err := execPostMigrationIndexes(db); err != nil {
		return err
	}
	return nil
}

// MigrateV20ToV21 atomically upgrades portfolio_earmarks to Schema v21 by adding account_id
// (defaulting existing v20 rows to ”), widening UNIQUE to (portfolio_id, asset_class_id, asset_code, account_id),
// adding idx_portfolio_earmarks_account, verifying PRAGMA foreign_key_check, and bumping schema_version to '21'.
func MigrateV20ToV21(db *sql.DB) error {
	hasAccCol, err := columnExists(db, "portfolio_earmarks", "account_id")
	if err != nil {
		return fmt.Errorf("v21 probe portfolio_earmarks.account_id: %w", err)
	}

	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, _ = db.Exec(`PRAGMA foreign_keys = ON`)
	}()

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if !hasAccCol {
		if _, err := tx.Exec(`
			CREATE TABLE portfolio_earmarks_v21 (
				id TEXT PRIMARY KEY,
				portfolio_id TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
				asset_class_id TEXT NOT NULL REFERENCES portfolio_asset_classes(id) ON DELETE CASCADE,
				asset_code TEXT NOT NULL,
				account_id TEXT NOT NULL DEFAULT '',
				mode TEXT NOT NULL DEFAULT 'percent',
				amount_int TEXT NOT NULL DEFAULT '0',
				amount_scale INTEGER NOT NULL DEFAULT 0,
				currency_code TEXT NOT NULL DEFAULT '',
				within_class_formula TEXT NOT NULL DEFAULT '',
				sort_order INTEGER NOT NULL DEFAULT 0,
				UNIQUE(portfolio_id, asset_class_id, asset_code, account_id)
			);
			INSERT INTO portfolio_earmarks_v21 (
				id, portfolio_id, asset_class_id, asset_code, account_id,
				mode, amount_int, amount_scale, currency_code, within_class_formula, sort_order
			)
			SELECT id, portfolio_id, asset_class_id, asset_code, '',
			       mode, amount_int, amount_scale, currency_code, within_class_formula, sort_order
			FROM portfolio_earmarks;
			DROP TABLE portfolio_earmarks;
			ALTER TABLE portfolio_earmarks_v21 RENAME TO portfolio_earmarks;
		`); err != nil {
			return fmt.Errorf("v21 rebuild portfolio_earmarks: %w", err)
		}
	}

	for _, idxDDL := range []string{
		`CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_portfolio ON portfolio_earmarks(portfolio_id)`,
		`CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_code ON portfolio_earmarks(asset_code)`,
		`CREATE INDEX IF NOT EXISTS idx_portfolio_earmarks_account ON portfolio_earmarks(account_id, asset_code)`,
	} {
		if _, err := tx.Exec(idxDDL); err != nil {
			return fmt.Errorf("v21 create index: %w", err)
		}
	}

	if _, err := tx.Exec(`INSERT OR REPLACE INTO _huey_meta (key, value) VALUES ('schema_version', '21')`); err != nil {
		return fmt.Errorf("v21 update schema_version: %w", err)
	}

	// Verify foreign-key integrity INSIDE the transaction before committing so any violation rolls back atomically.
	fkRows, err := tx.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("v21 foreign_key_check: %w", err)
	}
	defer fkRows.Close()
	var fkViolations int
	for fkRows.Next() {
		fkViolations++
	}
	if err := fkRows.Err(); err != nil {
		return fmt.Errorf("v21 foreign_key_check: %w", err)
	}
	_ = fkRows.Close()
	if fkViolations > 0 {
		return fmt.Errorf("v21 migration failed foreign_key_check with %d violation(s)", fkViolations)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("v21 commit: %w", err)
	}

	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	return execPostMigrationIndexes(db)
}

func (v *Vault) migrateToSchemaV20(currentSchema string) error {
	if currentSchema == "20" || currentSchema == SchemaVersion {
		return execPostMigrationIndexes(v.db)
	}
	if currentSchema != "19" {
		if err := MigrateV18ToV19(v.db); err != nil {
			return err
		}
	}
	return MigrateV19ToV20(v.db)
}
