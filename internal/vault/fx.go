package vault

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// defaultUSDPerUnit stores sensible baseline rates expressed as USD per 1 unit of currency.
var defaultUSDPerUnit = map[string]float64{
	"USD": 1.0,
	"CHF": 1.13,
	"SGD": 0.74,
	"EUR": 1.08,
	"GBP": 1.27,
	"JPY": 0.0065,
	"AUD": 0.65,
	"CAD": 0.72,
	"HKD": 0.128,
	"NZD": 0.60,
	"CNY": 0.14,
}

var defaultSeedOrder = []string{"USD", "CHF", "SGD", "EUR", "GBP", "JPY", "AUD", "CAD"}

// NormalizeCurrencyCode validates and uppercases a 3-letter ISO 4217 currency code.
func NormalizeCurrencyCode(code string) (string, error) {
	c := strings.ToUpper(strings.TrimSpace(code))
	if len(c) != 3 {
		return "", fmt.Errorf("invalid currency code %q: expected 3-letter ISO code", code)
	}
	for i := 0; i < 3; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return "", fmt.Errorf("invalid currency code %q: expected ASCII letters", code)
		}
	}
	return c, nil
}

// ValidateFXRate ensures an exchange rate is finite and strictly positive.
func ValidateFXRate(rate float64) error {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 || rate > 1e9 {
		return fmt.Errorf("invalid exchange rate %v: must be a positive finite number", rate)
	}
	return nil
}

// DefaultRateToBase computes a sensible baseline rate (1 currency = X baseCurrency).
func DefaultRateToBase(currency, baseCurrency string) float64 {
	c := strings.ToUpper(strings.TrimSpace(currency))
	b := strings.ToUpper(strings.TrimSpace(baseCurrency))
	if c == "" || b == "" || c == b {
		return 1.0
	}
	cUSD, okC := defaultUSDPerUnit[c]
	bUSD, okB := defaultUSDPerUnit[b]
	if okC && okB && bUSD > 0 {
		return roundRate(cUSD / bUSD)
	}
	return 1.0
}

func roundRate(r float64) float64 {
	if math.IsNaN(r) || math.IsInf(r, 0) || r <= 0 {
		return 1.0
	}
	if math.Abs(r-1.0) <= 1e-9 {
		return 1.0
	}
	return math.Round(r*1e6) / 1e6
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

type sqlQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func rateToDB(rate float64) (string, int) {
	d, err := DecimalFromFloat64Trimmed(rate, DefaultRateScale)
	if err != nil || d.Sign() <= 0 {
		return "1", 0
	}
	return d.IntString(), d.ScaleInt()
}

// LoadFXRatesDecimalMap reads all fx_rates as exact Decimals, guaranteeing rates[baseCurrency] == 1.
// Gracefully supports pre-v19 vaults (rate_to_base) during migration.
func LoadFXRatesDecimalMap(q sqlQuerier, baseCurrency string) (map[string]Decimal, error) {
	rates := make(map[string]Decimal)
	rows, err := q.Query(`SELECT currency_code, rate_int, rate_scale FROM fx_rates`)
	if err != nil {
		if strings.Contains(err.Error(), "no such column: rate_int") {
			// Pre-v19 legacy fallback during migration.
			lRows, lerr := q.Query(`SELECT currency_code, rate_to_base FROM fx_rates`)
			if lerr != nil {
				return nil, lerr
			}
			defer lRows.Close()
			for lRows.Next() {
				var cc string
				var r float64
				if err := lRows.Scan(&cc, &r); err != nil {
					return nil, err
				}
				if d, derr := DecimalFromFloat64Trimmed(r, DefaultRateScale); derr == nil && d.IsPos() {
					rates[strings.ToUpper(cc)] = d
				}
			}
			if err := lRows.Err(); err != nil {
				return nil, err
			}
			if baseCurrency != "" {
				rates[strings.ToUpper(baseCurrency)] = DecimalFromInt64(1, 0)
			}
			return rates, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cc, rInt string
		var rScale int
		if err := rows.Scan(&cc, &rInt, &rScale); err != nil {
			return nil, err
		}
		d, derr := DecimalFromIntScale(rInt, rScale)
		if derr == nil && d.IsPos() {
			rates[strings.ToUpper(cc)] = d
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if baseCurrency != "" {
		rates[strings.ToUpper(baseCurrency)] = DecimalFromInt64(1, 0)
	}
	return rates, nil
}

// liveRateForCurrencyDecimal returns the exact Decimal FX rate converting 1 unit of currency into baseCurrency.
func liveRateForCurrencyDecimal(rates map[string]Decimal, currency, baseCurrency string) Decimal {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	base := strings.ToUpper(strings.TrimSpace(baseCurrency))
	if cur == "" || base == "" || cur == base {
		return DecimalFromInt64(1, 0)
	}
	if r, ok := rates[cur]; ok && r.IsPos() {
		return r
	}
	fallback := DefaultRateToBase(cur, base)
	if fallback > 0 {
		if d, err := DecimalFromFloat64Trimmed(fallback, DefaultRateScale); err == nil && d.IsPos() {
			return d
		}
	}
	return DecimalFromInt64(1, 0)
}

func seedDefaultFXRatesDB(ex sqlExecer, baseCurrency string) error {
	base, err := NormalizeCurrencyCode(baseCurrency)
	if err != nil {
		base = "USD"
	}
	now := time.Now().UTC().Format(time.RFC3339)

	codes := append([]string{}, defaultSeedOrder...)
	foundBase := false
	for _, c := range codes {
		if c == base {
			foundBase = true
			break
		}
	}
	if !foundBase {
		codes = append(codes, base)
	}

	for _, c := range codes {
		rate := DefaultRateToBase(c, base)
		if c == base {
			rate = 1.0
		}
		rInt, rScale := rateToDB(rate)
		if _, err := ex.Exec(`
			INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
			VALUES (?, ?, ?, ?)
		`, c, rInt, rScale, now); err != nil {
			if strings.Contains(err.Error(), "no column named rate_int") {
				if _, lerr := ex.Exec(`
					INSERT OR REPLACE INTO fx_rates (currency_code, rate_to_base, updated_at)
					VALUES (?, ?, ?)
				`, c, rate, now); lerr != nil {
					return lerr
				}
				continue
			}
			return err
		}
	}
	return nil
}

// EnsureFXRateTx ensures a currency exists in fx_rates (without overwriting an existing custom rate).
func EnsureFXRateTx(tx *sql.Tx, currencyCode, baseCurrency string) error {
	c, err := NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return err
	}
	b, err := NormalizeCurrencyCode(baseCurrency)
	if err != nil {
		b = "USD"
	}
	rate := DefaultRateToBase(c, b)
	if c == b {
		rate = 1.0
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rInt, rScale := rateToDB(rate)
	_, err = tx.Exec(`
		INSERT OR IGNORE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
		VALUES (?, ?, ?, ?)
	`, c, rInt, rScale, now)
	return err
}

// SeedBaseFXRatesTx resets/normalizes the default FX rate table to baseCurrency (used on initial budget creation/import).
func SeedBaseFXRatesTx(tx *sql.Tx, baseCurrency string) error {
	_, _ = tx.Exec(`DELETE FROM _huey_meta WHERE key = ?`, metaKeyFXCanonicalUSD)
	return seedDefaultFXRatesDB(tx, baseCurrency)
}

// LoadFXRatesMap reads all fx_rates into a map, guaranteeing rates[baseCurrency] == 1.0.
func LoadFXRatesMap(q sqlQuerier, baseCurrency string) (map[string]float64, error) {
	decMap, err := LoadFXRatesDecimalMap(q, baseCurrency)
	if err != nil {
		return nil, err
	}
	rates := make(map[string]float64, len(decMap))
	for cc, d := range decMap {
		r := d.Float64()
		if ValidateFXRate(r) == nil {
			rates[cc] = r
		}
	}
	if baseCurrency != "" {
		rates[strings.ToUpper(baseCurrency)] = 1.0
	}
	return rates, nil
}

// NormalizeZero snaps sub-half-cent milliunit values (|milli| < 5, which render as -0.00 / 0.00)
// to exact 0 so floating-point or rounding noise is never treated as overspent (< 0).
func NormalizeZero(milli int64) int64 {
	if milli > -5 && milli < 5 {
		return 0
	}
	return milli
}

// CurrencyDecimalPlaces returns the ISO 4217 minor-unit decimal places for a currency code
// (e.g. 2 for USD/SGD/CHF/EUR/GBP, 0 for JPY/KRW/VND, 3 for KWD/BHD/OMR).
func CurrencyDecimalPlaces(currencyCode string) int {
	switch strings.ToUpper(strings.TrimSpace(currencyCode)) {
	case "JPY", "KRW", "VND", "CLP", "ISK", "PYG", "RWF", "UGX", "XAF", "XOF", "XPF":
		return 0
	case "BHD", "IQD", "JOD", "KWD", "LYD", "OMR", "TND":
		return 3
	default:
		return 2
	}
}

// MinorScaleToMilli returns the exact integer multiplier from currency minor units to wire milliunits (1000 = 1.00).
// dp=0 (JPY) => 1000; dp=1 => 100; dp=2 (USD/SGD/CHF) => 10; dp=3 (KWD) => 1.
func MinorScaleToMilli(dp int) int64 {
	switch dp {
	case 0:
		return 1000
	case 1:
		return 100
	case 3:
		return 1
	default:
		return 10
	}
}

// MilliToMinor converts wire milliunits (1000 = 1.00) to exact integer minor units at decimal_places dp
// using unbiased banker's rounding (e.g. $10.33 = 10330 milli => 1033 minor at dp=2; ¥500 = 500000 milli => 500 at dp=0).
func MilliToMinor(milli int64, dp int) int64 {
	scale := MinorScaleToMilli(dp)
	if scale == 1 {
		return milli
	}
	if milli%scale == 0 {
		return milli / scale
	}
	return int64(math.RoundToEven(float64(milli) / float64(scale)))
}

// MinorToMilli converts exact integer minor units at decimal_places dp into wire milliunits using pure integer arithmetic.
func MinorToMilli(minor int64, dp int) int64 {
	return minor * MinorScaleToMilli(dp)
}

// ConvertSplitMilliToMinor converts raw split sub-transaction wire milliunits into exact integer native minor units,
// absorbing any rounding remainder onto the largest-magnitude split line so sum(out) == parentNativeMinor.
func ConvertSplitMilliToMinor(parentNativeMinor int64, subMillis []int64, dp int) []int64 {
	out := make([]int64, len(subMillis))
	if len(subMillis) == 0 {
		return out
	}
	var sum int64
	for i, m := range subMillis {
		out[i] = MilliToMinor(m, dp)
		sum += out[i]
	}
	if diff := parentNativeMinor - sum; diff != 0 {
		targetIdx := len(out) - 1
		var maxAbs int64 = -1
		for i, m := range subMillis {
			absM := m
			if absM < 0 {
				absM = -absM
			}
			if absM > maxAbs {
				maxAbs = absM
				targetIdx = i
			}
		}
		out[targetIdx] += diff
	}
	return out
}

// ConvertMinorWithRate converts exact integer native minor units (at nativeDP) into frozen integer
// base-currency minor units (at baseDP) using point-in-time rate (1 native major unit = rate base major units).
func ConvertMinorWithRate(nativeMinor int64, nativeDP int, rate float64, baseDP int) int64 {
	if nativeMinor == 0 {
		return 0
	}
	if ValidateFXRate(rate) != nil {
		rate = 1.0
	}
	if math.Abs(rate-1.0) <= 1e-9 && nativeDP == baseDP {
		return nativeMinor
	}
	factor := rate
	if diff := baseDP - nativeDP; diff != 0 {
		factor *= math.Pow10(diff)
	}
	return int64(math.RoundToEven(float64(nativeMinor) * factor))
}

// ConvertSplitMinorWithRate converts split sub-transaction integer native minor units into frozen integer
// base-currency minor units, absorbing any 1-minor-unit rounding remainder onto the largest-magnitude split line
// so sum(out) == ConvertMinorWithRate(parentNativeMinor, nativeDP, rate, baseDP) identically.
func ConvertSplitMinorWithRate(parentNativeMinor int64, subNativeMinors []int64, nativeDP int, rate float64, baseDP int) []int64 {
	out := make([]int64, len(subNativeMinors))
	if len(subNativeMinors) == 0 {
		return out
	}
	parentBase := ConvertMinorWithRate(parentNativeMinor, nativeDP, rate, baseDP)
	var sumBase int64
	for i, a := range subNativeMinors {
		out[i] = ConvertMinorWithRate(a, nativeDP, rate, baseDP)
		sumBase += out[i]
	}
	if diff := parentBase - sumBase; diff != 0 {
		targetIdx := len(out) - 1
		var maxAbs int64 = -1
		for i, a := range subNativeMinors {
			absA := a
			if absA < 0 {
				absA = -absA
			}
			if absA > maxAbs {
				maxAbs = absA
				targetIdx = i
			}
		}
		out[targetIdx] += diff
	}
	return out
}

// SnapCents rounds milliunits (1000 = 1.00) to exact integer cents (multiple of 10 milliunits)
// using unbiased banker's rounding (round half to even) and normalizes sub-half-cent noise to exact 0.
func SnapCents(milli int64) int64 {
	if milli > -5 && milli < 5 {
		return 0
	}
	return int64(math.RoundToEven(float64(milli)/10.0)) * 10
}

// LookupRateToBaseTx returns the current rate_to_base (1 accCurrency = rate baseCurrency) inside a transaction.
func LookupRateToBaseTx(q sqlQuerier, accCurrency, baseCurrency string) float64 {
	c := strings.ToUpper(strings.TrimSpace(accCurrency))
	b := strings.ToUpper(strings.TrimSpace(baseCurrency))
	if c == "" || b == "" || c == b {
		return 1.0
	}
	var rInt string
	var rScale int
	if err := q.QueryRow(`SELECT rate_int, rate_scale FROM fx_rates WHERE upper(currency_code) = ?`, c).Scan(&rInt, &rScale); err == nil {
		if d, derr := DecimalFromIntScale(rInt, rScale); derr == nil && d.IsPos() {
			r := d.Float64()
			if ValidateFXRate(r) == nil {
				return r
			}
		}
	}
	return DefaultRateToBase(c, b)
}

// ConvertWithRateCents converts native currency milliunits using a frozen point-in-time rate_to_base,
// snapping all results (including 1.0 same-currency) to exact integer cents so sub-cent drift cannot occur.
func ConvertWithRateCents(amt int64, rate float64) int64 {
	if amt == 0 {
		return 0
	}
	if math.Abs(rate-1.0) <= 1e-9 {
		return SnapCents(amt)
	}
	if ValidateFXRate(rate) != nil {
		rate = 1.0
	}
	return SnapCents(int64(math.RoundToEven(float64(amt) * rate)))
}

// ConvertSplitWithRateCents converts split sub-transaction amounts using a frozen point-in-time rate_to_base,
// absorbing any rounding remainder onto the largest-magnitude split line so sum(out) == ConvertWithRateCents(parentAmt, rate).
func ConvertSplitWithRateCents(parentAmt int64, subAmts []int64, rate float64) []int64 {
	out := make([]int64, len(subAmts))
	if len(subAmts) == 0 {
		return out
	}
	parentBase := ConvertWithRateCents(parentAmt, rate)
	var sumBase int64
	for i, a := range subAmts {
		out[i] = ConvertWithRateCents(a, rate)
		sumBase += out[i]
	}
	if diff := parentBase - sumBase; diff != 0 {
		targetIdx := len(out) - 1
		var maxAbs int64 = -1
		for i, a := range subAmts {
			absA := a
			if absA < 0 {
				absA = -absA
			}
			if absA > maxAbs {
				maxAbs = absA
				targetIdx = i
			}
		}
		out[targetIdx] += diff
	}
	return out
}

// ConvertToBase converts native currency milliunits into Base Currency milliunits using live fx_rates
// (used for current Net Worth / account balance valuation), snapped to exact integer cents.
func ConvertToBase(amt int64, currency, baseCurrency string, rates map[string]float64) int64 {
	if amt == 0 {
		return 0
	}
	c := strings.ToUpper(strings.TrimSpace(currency))
	b := strings.ToUpper(strings.TrimSpace(baseCurrency))
	if c == "" || b == "" || c == b {
		return SnapCents(amt)
	}
	rate := rates[c]
	if err := ValidateFXRate(rate); err != nil {
		rate = DefaultRateToBase(c, b)
	}
	return SnapCents(int64(math.RoundToEven(float64(amt) * rate)))
}

// ConvertSplitToBase converts split sub-transaction amounts to Base Currency while guaranteeing
// that the sum of converted sub-amounts equals ConvertToBase(parentAmt) to the exact milliunit.
func ConvertSplitToBase(parentAmt int64, subAmts []int64, currency, baseCurrency string, rates map[string]float64) []int64 {
	out := make([]int64, len(subAmts))
	if len(subAmts) == 0 {
		return out
	}
	parentBase := ConvertToBase(parentAmt, currency, baseCurrency, rates)
	var sumBase int64
	for i, a := range subAmts {
		out[i] = ConvertToBase(a, currency, baseCurrency, rates)
		sumBase += out[i]
	}
	if diff := parentBase - sumBase; diff != 0 {
		// Absorb any 1-milliunit rounding drift on the largest-magnitude split line (or last).
		targetIdx := len(out) - 1
		var maxAbs int64 = -1
		for i, a := range subAmts {
			absA := a
			if absA < 0 {
				absA = -absA
			}
			if absA > maxAbs {
				maxAbs = absA
				targetIdx = i
			}
		}
		out[targetIdx] += diff
	}
	return out
}

// ListFXRates returns all configured currency exchange rates relative to the vault's Base Currency.
func (v *Vault) ListFXRates() ([]FXRate, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}

	baseCurrency := "USD"
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&baseCurrency)

	rows, err := v.db.Query(`SELECT currency_code, rate_int, rate_scale, updated_at FROM fx_rates ORDER BY currency_code ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]FXRate, 0)
	for rows.Next() {
		var r FXRate
		var rInt string
		var rScale int
		if err := rows.Scan(&r.CurrencyCode, &rInt, &rScale, &r.UpdatedAt); err != nil {
			return nil, err
		}
		d := MustDecimalFromDB(rInt, rScale)
		r.RateToBase = d.Float64()
		r.RateDecimal = d.TrimString()
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Put Base Currency first, then alphabetical.
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].CurrencyCode == baseCurrency && list[j].CurrencyCode != baseCurrency {
			return true
		}
		if list[j].CurrencyCode == baseCurrency && list[i].CurrencyCode != baseCurrency {
			return false
		}
		return list[i].CurrencyCode < list[j].CurrencyCode
	})
	return list, nil
}

// SetFXRate sets the exchange rate (1 currencyCode = rateToBase Base Currency).
func (v *Vault) SetFXRate(currencyCode string, rateToBase float64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	cc, err := NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return err
	}
	if err := ValidateFXRate(rateToBase); err != nil {
		return err
	}

	var baseCurrency string
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&baseCurrency)
	if baseCurrency != "" && strings.EqualFold(cc, baseCurrency) && math.Abs(rateToBase-1.0) > 1e-9 {
		return fmt.Errorf("base currency (%s) exchange rate must remain 1.0", baseCurrency)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	rInt, rScale := rateToDB(rateToBase)
	if _, err := v.db.Exec(`
		INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
		VALUES (?, ?, ?, ?)
	`, cc, rInt, rScale, now); err != nil {
		return err
	}
	// Record daily FX snapshot in asset_prices for all matching cash assets.
	if baseCurrency != "" {
		today := time.Now().Format("2006-01-02")
		_, _ = v.db.Exec(`
			INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
			SELECT id, ?, '1000000', 6, ?, ?, ?, 'manual', ?
			FROM assets
			WHERE kind = 'cash' AND upper(code) = ?
		`, today, rInt, rScale, strings.ToUpper(baseCurrency), now, cc)
	}
	return syncCanonicalFXRate(v.db, v.db, baseCurrency, cc, rateToBase)
}

// AddCurrency adds a tracked ISO 4217 currency to fx_rates (idempotent; if already present and rate == 0,
// keeps its existing rate; if new and rate == 0, defaults to 1.0; if rate > 0, stores rate and syncs
// canonical USD anchors).
func (v *Vault) AddCurrency(budgetID, code string, rate float64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	cc, err := NormalizeCurrencyCode(code)
	if err != nil {
		return err
	}
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
		return fmt.Errorf("invalid exchange rate: must be >= 0 and finite")
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var baseCurrency string
	budgetID = strings.TrimSpace(budgetID)
	if budgetID != "" {
		if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
			return fmt.Errorf("budget not found: %w", err)
		}
	} else {
		_ = tx.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&baseCurrency)
	}
	baseCurrency = strings.ToUpper(strings.TrimSpace(baseCurrency))
	if baseCurrency == "" {
		baseCurrency = "USD"
	}

	var existingRateInt string
	var existingRateScale int
	existsErr := tx.QueryRow(`SELECT rate_int, rate_scale FROM fx_rates WHERE upper(currency_code) = ?`, cc).Scan(&existingRateInt, &existingRateScale)
	alreadyExists := existsErr == nil
	existingRate := 0.0
	if alreadyExists {
		existingRate = MustDecimalFromDB(existingRateInt, existingRateScale).Float64()
	}

	effRate := rate
	if effRate == 0 {
		if cc == baseCurrency {
			effRate = 1.0
		} else if alreadyExists && ValidateFXRate(existingRate) == nil {
			effRate = existingRate
		} else {
			effRate = 1.0
		}
	}
	if cc == baseCurrency && math.Abs(effRate-1.0) > 1e-9 {
		return fmt.Errorf("base currency (%s) exchange rate must remain 1.0", baseCurrency)
	}
	if err := ValidateFXRate(effRate); err != nil {
		return err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	rInt, rScale := rateToDB(effRate)
	if _, err := tx.Exec(`
		INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
		VALUES (?, ?, ?, ?)
	`, cc, rInt, rScale, now); err != nil {
		return err
	}
	if err := syncCanonicalFXRate(tx, tx, baseCurrency, cc, effRate); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveCurrency removes an unused non-base currency from fx_rates and canonical USD anchors.
// Rejects removing the budget's active base currency or any currency still referenced by accounts or holdings.
func (v *Vault) RemoveCurrency(budgetID, code string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return ErrVaultLocked
	}
	cc, err := NormalizeCurrencyCode(code)
	if err != nil {
		return err
	}

	tx, err := v.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var baseCurrency string
	budgetID = strings.TrimSpace(budgetID)
	if budgetID != "" {
		if err := tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency); err != nil {
			return fmt.Errorf("budget not found: %w", err)
		}
	} else {
		_ = tx.QueryRow(`SELECT id, currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&budgetID, &baseCurrency)
	}
	baseCurrency = strings.ToUpper(strings.TrimSpace(baseCurrency))
	if baseCurrency != "" && strings.EqualFold(cc, baseCurrency) {
		return fmt.Errorf("cannot remove %s: it is the active base currency", cc)
	}

	var posCount int
	if budgetID != "" {
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM positions p
			JOIN assets a ON a.id = p.asset_id
			WHERE p.budget_id = ? AND a.kind = 'cash' AND upper(a.code) = ?
		`, budgetID, cc).Scan(&posCount); err != nil {
			return err
		}
	} else {
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM positions p
			JOIN assets a ON a.id = p.asset_id
			WHERE a.kind = 'cash' AND upper(a.code) = ?
		`, cc).Scan(&posCount); err != nil {
			return err
		}
	}
	if posCount > 0 {
		noun := "accounts"
		if posCount == 1 {
			noun = "account"
		}
		return fmt.Errorf("cannot remove %s: still used by %d %s", cc, posCount, noun)
	}

	var secCount int
	if budgetID != "" {
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM assets
			WHERE budget_id = ? AND kind = 'security' AND upper(quote_currency) = ?
		`, budgetID, cc).Scan(&secCount); err != nil {
			return err
		}
	} else {
		if err := tx.QueryRow(`
			SELECT COUNT(*) FROM assets
			WHERE kind = 'security' AND upper(quote_currency) = ?
		`, cc).Scan(&secCount); err != nil {
			return err
		}
	}
	if secCount > 0 {
		noun := "holdings"
		if secCount == 1 {
			noun = "holding"
		}
		return fmt.Errorf("cannot remove %s: still used by %d investment %s", cc, secCount, noun)
	}

	res, err := tx.Exec(`DELETE FROM fx_rates WHERE upper(currency_code) = ?`, cc)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("currency %s is not tracked", cc)
	}
	if err := deleteCanonicalFXRate(tx, tx, cc); err != nil {
		return err
	}
	return tx.Commit()
}

// SetBaseCurrency changes the unified budget's Base Currency, re-normalizing all FX rates
// so the new base currency equals 1.0 and converting stored monthly budget targets proportionally.
func (v *Vault) SetBaseCurrency(currencyCode string) (*Budget, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	newBase, err := NormalizeCurrencyCode(currencyCode)
	if err != nil {
		return nil, err
	}

	var curBase string
	if err := v.db.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&curBase); err == nil {
		curNorm := strings.ToUpper(strings.TrimSpace(curBase))
		if curNorm == "" {
			curNorm = "USD"
		}
		if curNorm != newBase {
			_, _ = v.createBackupSnapshotLocked("pre-base-currency-"+newBase, true)
		}
	}

	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var bud Budget
	if err := tx.QueryRow(`
		SELECT id, name, currency_code, currency_locale, date_locale, source_type, source_path, created_at
		FROM budgets ORDER BY created_at ASC LIMIT 1
	`).Scan(&bud.ID, &bud.Name, &bud.CurrencyCode, &bud.CurrencyLocale, &bud.DateLocale, &bud.SourceType, &bud.SourcePath, &bud.CreatedAt); err != nil {
		return nil, fmt.Errorf("no unified budget found: %w", err)
	}

	oldBase := strings.ToUpper(strings.TrimSpace(bud.CurrencyCode))
	if oldBase == "" {
		oldBase = "USD"
	}
	now := time.Now().UTC().Format(time.RFC3339)

	if oldBase != newBase {
		rates, err := LoadFXRatesMap(tx, oldBase)
		if err != nil {
			return nil, err
		}
		// Ensure oldBase and newBase are present before re-normalizing.
		if _, ok := rates[oldBase]; !ok {
			rates[oldBase] = 1.0
		}
		if _, ok := rates[newBase]; !ok || ValidateFXRate(rates[newBase]) != nil {
			rates[newBase] = DefaultRateToBase(newBase, oldBase)
		}

		// Load or initialize the high-precision USD-anchored canonical FX table so repeated
		// base-currency switches (e.g. SGD -> USD -> JPY -> SGD) never accumulate float64 drift.
		canon := loadOrInitCanonicalFX(tx, oldBase, rates)
		newBaseUSD, okNew := canon[newBase]
		if !okNew || ValidateFXRate(newBaseUSD) != nil {
			oldBaseUSD := canon[oldBase]
			if ValidateFXRate(oldBaseUSD) != nil {
				oldBaseUSD = 1.0
			}
			newBaseUSD = rates[newBase] * oldBaseUSD
			canon[newBase] = newBaseUSD
		}
		if err := saveMetaJSON(tx, metaKeyFXCanonicalUSD, canon); err != nil {
			return nil, err
		}

		for cc := range rates {
			ccUSD, okC := canon[cc]
			var normalized float64
			if cc == newBase {
				normalized = 1.0
			} else if okC && ValidateFXRate(ccUSD) == nil {
				normalized = roundRate(ccUSD / newBaseUSD)
			} else {
				normalized = DefaultRateToBase(cc, newBase)
			}
			nInt, nScale := rateToDB(normalized)
			if _, err := tx.Exec(`
				INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
				VALUES (?, ?, ?, ?)
			`, cc, nInt, nScale, now); err != nil {
				return nil, err
			}
		}

		oldDP := CurrencyDecimalPlaces(oldBase)
		newDP := CurrencyDecimalPlaces(newBase)
		bAnchor := loadBudgetAnchor(tx)

		// Convert monthly_budgets targets directly from each entry's canonical anchor currency to newBase
		// (exact restoration when returning to anchor currency; single-hop conversion otherwise).
		mbRows, err := tx.Query(`SELECT month, category_id, budgeted_int, budgeted_scale FROM monthly_budgets WHERE budget_id = ?`, bud.ID)
		if err != nil {
			return nil, err
		}
		defer mbRows.Close()
		type mbUpdate struct {
			month    string
			catID    string
			budMinor int64
		}
		var updates []mbUpdate
		for mbRows.Next() {
			var u mbUpdate
			var budInt string
			var rowDP int
			if err := mbRows.Scan(&u.month, &u.catID, &budInt, &rowDP); err != nil {
				mbRows.Close()
				return nil, err
			}
			if rowDP < 0 || rowDP > 3 {
				rowDP = oldDP
			}
			u.budMinor = MustDecimalFromDB(budInt, rowDP).Int64AtScale(rowDP)
			key := budgetAnchorKey(bud.ID, u.month, u.catID)
			anc, ok := bAnchor.Budgets[key]
			if !ok {
				anc = fxAnchorAmount{Currency: oldBase, Minor: u.budMinor, DP: rowDP}
				bAnchor.Budgets[key] = anc
			}
			u.budMinor = convertAnchorMinor(anc, newBase, newDP, canon)
			updates = append(updates, u)
		}
		if err := mbRows.Err(); err != nil {
			mbRows.Close()
			return nil, err
		}
		mbRows.Close()

		for _, u := range updates {
			if _, err := tx.Exec(`
				UPDATE monthly_budgets SET budgeted_int = ?, budgeted_scale = ?
				WHERE budget_id = ? AND month = ? AND category_id = ?
			`, DecimalFromInt64(u.budMinor, newDP).IntString(), newDP, bud.ID, u.month, u.catID); err != nil {
				return nil, err
			}
		}

		// Convert optional monthly category target amounts from each entry's canonical anchor currency to newBase.
		catRows, err := tx.Query(`SELECT id, target_amount_int, COALESCE(target_amount_scale, ?) FROM categories WHERE budget_id = ? AND target_amount_int IS NOT NULL`, oldDP, bud.ID)
		if err != nil {
			return nil, err
		}
		defer catRows.Close()
		type catTargetUpdate struct {
			catID       string
			targetMinor int64
		}
		var catTargetUpdates []catTargetUpdate
		for catRows.Next() {
			var u catTargetUpdate
			var tInt string
			var tScale int
			if err := catRows.Scan(&u.catID, &tInt, &tScale); err != nil {
				catRows.Close()
				return nil, err
			}
			u.targetMinor = MustDecimalFromDB(tInt, tScale).Int64AtScale(oldDP)
			key := targetAnchorKey(bud.ID, u.catID)
			anc, ok := bAnchor.Targets[key]
			if !ok {
				anc = fxAnchorAmount{Currency: oldBase, Minor: u.targetMinor, DP: oldDP}
				bAnchor.Targets[key] = anc
			}
			u.targetMinor = convertAnchorMinor(anc, newBase, newDP, canon)
			catTargetUpdates = append(catTargetUpdates, u)
		}
		if err := catRows.Err(); err != nil {
			catRows.Close()
			return nil, err
		}
		catRows.Close()

		for _, u := range catTargetUpdates {
			if _, err := tx.Exec(`
				UPDATE categories SET target_amount_int = ?, target_amount_scale = ?
				WHERE id = ? AND budget_id = ?
			`, DecimalFromInt64(u.targetMinor, newDP).IntString(), newDP, u.catID, bud.ID); err != nil {
				return nil, err
			}
		}
		if err := saveMetaJSON(tx, metaKeyFXBudgetAnchor, bAnchor); err != nil {
			return nil, err
		}

		// Re-scale frozen transaction fx_rates using {Base, Rate} per-tx anchors:
		//   - Native currency (accCur == newBase) ALWAYS gets exact fx_rate = 1.0 and base_amount = amount.
		//   - Returning to the anchor's Base restores exact historical anc.Rate (immune to intermediate FX refreshes).
		//   - Rebuilds the anchor map from live rows only so deleted transactions are GC'd automatically.
		oldTxAnchor := make(map[string]fxTxAnchorEntry)
		loadMetaJSON(tx, metaKeyFXTxAnchor, &oldTxAnchor)
		nextTxAnchor := make(map[string]fxTxAnchorEntry)

		txRows, err := tx.Query(`
			SELECT t.id, t.amount_int, t.amount_scale, t.base_amount_int, t.base_amount_scale,
			       t.fx_rate_int, t.fx_rate_scale, COALESCE(ast.kind, 'cash'), COALESCE(ast.quote_currency, '')
			FROM transactions t
			LEFT JOIN positions pos ON pos.id = t.position_id
			LEFT JOIN assets ast ON ast.id = pos.asset_id
			WHERE t.budget_id = ?
		`, bud.ID)
		if err != nil {
			return nil, err
		}
		defer txRows.Close()
		type txRescale struct {
			id        string
			amtMinor  int64
			dp        int
			newFX     float64
			baseMinor int64
		}
		var txUpdates []txRescale
		for txRows.Next() {
			var r txRescale
			var amtInt, baseInt, fxInt string
			var curBaseDP, fxScale int
			var assetKind, accCur string
			if err := txRows.Scan(&r.id, &amtInt, &r.dp, &baseInt, &curBaseDP, &fxInt, &fxScale, &assetKind, &accCur); err != nil {
				txRows.Close()
				return nil, err
			}
			r.amtMinor = MustDecimalFromDB(amtInt, r.dp).Int64AtScale(r.dp)
			curBaseMinor := MustDecimalFromDB(baseInt, curBaseDP).Int64AtScale(curBaseDP)
			oldFX := MustDecimalFromDB(fxInt, fxScale).Float64()
			if ValidateFXRate(oldFX) != nil {
				oldFX = 1.0
			}
			accCur = strings.ToUpper(strings.TrimSpace(accCur))
			if accCur == "" {
				accCur = oldBase
			}
			anc, hasAnc := oldTxAnchor[r.id]
			if !hasAnc || anc.Base == "" || ValidateFXRate(anc.Rate) != nil {
				anc = fxTxAnchorEntry{Base: oldBase, Rate: oldFX}
			}
			isSecurityTx := assetKind == AssetKindSecurity && r.amtMinor == 0
			if isSecurityTx && anc.BaseMinor == nil {
				bm := curBaseMinor
				anc.BaseMinor = &bm
				if curBaseDP >= 0 && curBaseDP <= 3 {
					anc.BaseDP = curBaseDP
				} else {
					anc.BaseDP = oldDP
				}
			}
			nextTxAnchor[r.id] = anc

			if accCur == newBase {
				r.newFX = 1.0
			} else if anc.Base == newBase {
				r.newFX = anc.Rate
			} else {
				ancBaseUSD, okA := canon[anc.Base]
				if !okA || ValidateFXRate(ancBaseUSD) != nil {
					ancBaseUSD = DefaultRateToBase(anc.Base, "USD")
				}
				r.newFX = roundRate(anc.Rate * ancBaseUSD / newBaseUSD)
			}

			if isSecurityTx && anc.BaseMinor != nil {
				if anc.Base == newBase {
					r.baseMinor = *anc.BaseMinor
				} else {
					ancBaseUSD, okA := canon[anc.Base]
					if !okA || ValidateFXRate(ancBaseUSD) != nil {
						ancBaseUSD = DefaultRateToBase(anc.Base, "USD")
					}
					r.baseMinor = ConvertMinorWithRate(*anc.BaseMinor, anc.BaseDP, roundRate(ancBaseUSD/newBaseUSD), newDP)
				}
			} else if accCur == newBase {
				r.baseMinor = r.amtMinor
			} else {
				r.baseMinor = ConvertMinorWithRate(r.amtMinor, r.dp, r.newFX, newDP)
			}
			txUpdates = append(txUpdates, r)
		}
		if err := txRows.Err(); err != nil {
			txRows.Close()
			return nil, err
		}
		txRows.Close()
		if err := saveMetaJSON(tx, metaKeyFXTxAnchor, nextTxAnchor); err != nil {
			return nil, err
		}

		txUpdStmt, err := tx.Prepare(`
			UPDATE transactions
			SET fx_rate_int = ?, fx_rate_scale = ?, base_amount_int = ?, base_amount_scale = ?
			WHERE id = ? AND budget_id = ?
		`)
		if err != nil {
			return nil, err
		}
		defer txUpdStmt.Close()
		for _, r := range txUpdates {
			fxInt, fxScale := rateToDB(r.newFX)
			if _, err := txUpdStmt.Exec(fxInt, fxScale, DecimalFromInt64(r.baseMinor, newDP).IntString(), newDP, r.id, bud.ID); err != nil {
				txUpdStmt.Close()
				return nil, err
			}
		}
		txUpdStmt.Close()

		// Recompute frozen base_amount on split sub_transactions preserving parent sum identity.
		type subRaw struct {
			id       string
			amtMinor int64
		}
		subByParent := make(map[string][]subRaw)
		sRows, err := tx.Query(`
			SELECT st.transaction_id, st.id, st.amount_int, st.amount_scale
			FROM sub_transactions st
			JOIN transactions t ON t.id = st.transaction_id
			WHERE t.budget_id = ?
			ORDER BY st.rowid ASC
		`, bud.ID)
		if err != nil {
			return nil, err
		}
		defer sRows.Close()
		for sRows.Next() {
			var pid, sid, amInt string
			var amScale int
			if err := sRows.Scan(&pid, &sid, &amInt, &amScale); err != nil {
				sRows.Close()
				return nil, err
			}
			subByParent[pid] = append(subByParent[pid], subRaw{id: sid, amtMinor: MustDecimalFromDB(amInt, amScale).Int64AtScale(amScale)})
		}
		if err := sRows.Err(); err != nil {
			sRows.Close()
			return nil, err
		}
		sRows.Close()

		if len(subByParent) > 0 {
			subUpdStmt, err := tx.Prepare(`UPDATE sub_transactions SET base_amount_int = ?, base_amount_scale = ? WHERE id = ?`)
			if err != nil {
				return nil, err
			}
			defer subUpdStmt.Close()
			for _, r := range txUpdates {
				subs := subByParent[r.id]
				if len(subs) == 0 {
					continue
				}
				raws := make([]int64, len(subs))
				for i, s := range subs {
					raws[i] = s.amtMinor
				}
				baseSubs := ConvertSplitMinorWithRate(r.amtMinor, raws, r.dp, r.newFX, newDP)
				for i, s := range subs {
					if _, err := subUpdStmt.Exec(DecimalFromInt64(baseSubs[i], newDP).IntString(), newDP, s.id); err != nil {
						subUpdStmt.Close()
						return nil, err
					}
				}
			}
			subUpdStmt.Close()
		}

		if _, err := tx.Exec(`UPDATE budgets SET currency_code = ? WHERE id = ?`, newBase, bud.ID); err != nil {
			return nil, err
		}
		bud.CurrencyCode = newBase
	} else {
		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
			VALUES (?, '1', 0, ?)
		`, newBase, now); err != nil {
			return nil, err
		}
	}

	_ = tx.QueryRow(`SELECT COALESCE(MAX(substr(date, 1, 7)), '') FROM transactions WHERE budget_id = ? AND length(date) >= 7`, bud.ID).Scan(&bud.LatestMonth)
	if bud.LatestMonth == "" {
		bud.LatestMonth = time.Now().Format("2006-01")
	}
	_ = tx.QueryRow(`SELECT COUNT(*) FROM transactions WHERE budget_id = ?`, bud.ID).Scan(&bud.TransactionCount)
	_ = tx.QueryRow(`SELECT COUNT(*) FROM accounts WHERE budget_id = ?`, bud.ID).Scan(&bud.AccountCount)

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &bud, nil
}

// ListImportedYNABSources returns all YNAB4 source paths previously imported into the vault.
func (v *Vault) ListImportedYNABSources() ([]string, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	seen := make(map[string]struct{})
	var paths []string

	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			paths = append(paths, p)
		}
	}

	rows, err := v.db.Query(`SELECT source_path FROM imported_ynab_sources`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err == nil {
				add(p)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	bRows, err := v.db.Query(`SELECT source_path FROM budgets WHERE source_path != ''`)
	if err == nil {
		defer bRows.Close()
		for bRows.Next() {
			var p string
			if err := bRows.Scan(&p); err == nil {
				add(p)
			}
		}
		if err := bRows.Err(); err != nil {
			return nil, err
		}
	}
	return paths, nil
}
