package vault

import (
	"database/sql"
	"encoding/json"
	"math"
	"strings"
)

const (
	metaKeyFXCanonicalUSD = "fx_canonical_usd_v1"
	metaKeyFXBudgetAnchor = "fx_budget_anchor_v1"
	metaKeyFXTxAnchor     = "fx_tx_anchor_v2"
)

type fxTxAnchorEntry struct {
	Base      string  `json:"base"`
	Rate      float64 `json:"rate"`
	BaseMinor *int64  `json:"baseMinor,omitempty"`
	BaseDP    int     `json:"baseDp,omitempty"`
}

type fxAnchorAmount struct {
	Currency string `json:"currency"`
	Minor    int64  `json:"minor"`
	DP       int    `json:"dp"`
}

type fxBudgetAnchor struct {
	Budgets map[string]fxAnchorAmount `json:"budgets"` // key: "budgetID|month|catID"
	Targets map[string]fxAnchorAmount `json:"targets"` // key: "budgetID|catID"
}

func budgetAnchorKey(budgetID, month, catID string) string {
	return budgetID + "|" + month + "|" + catID
}

func targetAnchorKey(budgetID, catID string) string {
	return budgetID + "|" + catID
}

func loadMetaJSON(q sqlQuerier, key string, dst any) bool {
	var raw string
	if err := q.QueryRow(`SELECT value FROM _huey_meta WHERE key = ?`, key).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return false
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}

func saveMetaJSON(ex sqlExecer, key string, src any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	_, err = ex.Exec(`INSERT OR REPLACE INTO _huey_meta (key, value) VALUES (?, ?)`, key, string(b))
	return err
}

// loadOrInitCanonicalFX loads the high-precision USD-anchored rate table (currency -> USD per 1 unit)
// from _huey_meta, initializing it from the current fx_rates table if absent, and ensuring every
// currency present in currentRates has a canonical entry.
func loadOrInitCanonicalFX(q sqlQuerier, currentBase string, currentRates map[string]float64) map[string]float64 {
	base := strings.ToUpper(strings.TrimSpace(currentBase))
	if base == "" {
		base = "USD"
	}
	canon := make(map[string]float64)
	loaded := loadMetaJSON(q, metaKeyFXCanonicalUSD, &canon)

	if !loaded || len(canon) == 0 {
		canon = make(map[string]float64, len(currentRates)+1)
		baseInUSD := 1.0
		if base != "USD" {
			if usdToBase, ok := currentRates["USD"]; ok && ValidateFXRate(usdToBase) == nil {
				baseInUSD = 1.0 / usdToBase
			} else if d, ok := defaultUSDPerUnit[base]; ok && d > 0 {
				baseInUSD = d
			}
		}
		canon[base] = baseInUSD
		canon["USD"] = 1.0
		for cc, r := range currentRates {
			u := strings.ToUpper(strings.TrimSpace(cc))
			if u == "" || ValidateFXRate(r) != nil {
				continue
			}
			switch u {
			case "USD":
				canon["USD"] = 1.0
			case base:
				canon[u] = baseInUSD
			default:
				canon[u] = r * baseInUSD
			}
		}
		return canon
	}

	// Ensure base and any newly-added currencies exist in canon.
	if _, ok := canon["USD"]; !ok || ValidateFXRate(canon["USD"]) != nil {
		canon["USD"] = 1.0
	}
	baseInUSD, ok := canon[base]
	if !ok || ValidateFXRate(baseInUSD) != nil {
		if base == "USD" {
			baseInUSD = 1.0
		} else if usdToBase, okU := currentRates["USD"]; okU && ValidateFXRate(usdToBase) == nil {
			baseInUSD = 1.0 / usdToBase
		} else if d, okD := defaultUSDPerUnit[base]; okD && d > 0 {
			baseInUSD = d
		} else {
			baseInUSD = 1.0
		}
		canon[base] = baseInUSD
	}
	for cc, r := range currentRates {
		u := strings.ToUpper(strings.TrimSpace(cc))
		if u == "" || ValidateFXRate(r) != nil {
			continue
		}
		if _, exists := canon[u]; !exists {
			canon[u] = r * baseInUSD
		}
	}
	return canon
}

// syncCanonicalFXRate updates a single currency's canonical USD-anchored rate when a user
// explicitly edits an FX rate via SetFXRate.
func syncCanonicalFXRate(q sqlQuerier, ex sqlExecer, baseCurrency, cc string, rateToBase float64) error {
	base := strings.ToUpper(strings.TrimSpace(baseCurrency))
	if base == "" {
		base = "USD"
	}
	code := strings.ToUpper(strings.TrimSpace(cc))
	if code == "" || ValidateFXRate(rateToBase) != nil {
		return nil //nolint:nilerr // intentional no-op on invalid input
	}
	currentRates, err := LoadFXRatesMap(q, base)
	if err != nil {
		return err
	}
	canon := loadOrInitCanonicalFX(q, base, currentRates)
	if code == "USD" && base != "USD" {
		// User changed how many `base` equal 1 USD: re-anchor baseInUSD = 1 / rateToBase and scale non-USD rates
		// so all other currencies keep their current `rate_to_base` in `base`.
		newBaseInUSD := 1.0 / rateToBase
		canon["USD"] = 1.0
		canon[base] = newBaseInUSD
		for other, r := range currentRates {
			u := strings.ToUpper(other)
			if u != "USD" && u != base && ValidateFXRate(r) == nil {
				canon[u] = r * newBaseInUSD
			}
		}
	} else {
		baseInUSD := canon[base]
		if ValidateFXRate(baseInUSD) != nil {
			baseInUSD = 1.0
		}
		canon[code] = rateToBase * baseInUSD
	}
	return saveMetaJSON(ex, metaKeyFXCanonicalUSD, canon)
}

// referencedAnchorCurrencies returns the set of uppercase currency codes still referenced
// in fx_budget_anchor_v1 (monthly budgets & category targets) or fx_tx_anchor_v2 (transactions).
func referencedAnchorCurrencies(q sqlQuerier) map[string]bool {
	refs := make(map[string]bool)
	ba := loadBudgetAnchor(q)
	for _, entry := range ba.Budgets {
		if c := strings.ToUpper(strings.TrimSpace(entry.Currency)); c != "" {
			refs[c] = true
		}
	}
	for _, entry := range ba.Targets {
		if c := strings.ToUpper(strings.TrimSpace(entry.Currency)); c != "" {
			refs[c] = true
		}
	}
	txAnchors := make(map[string]fxTxAnchorEntry)
	if loadMetaJSON(q, metaKeyFXTxAnchor, &txAnchors) {
		for _, entry := range txAnchors {
			if c := strings.ToUpper(strings.TrimSpace(entry.Base)); c != "" {
				refs[c] = true
			}
		}
	}
	return refs
}

// deleteCanonicalFXRate removes a tracked currency from the canonical USD-anchored table,
// retaining USD (the canonical pivot) and any currency still referenced by historical budget/tx anchors.
func deleteCanonicalFXRate(q sqlQuerier, ex sqlExecer, cc string) error {
	code := strings.ToUpper(strings.TrimSpace(cc))
	if code == "" || code == "USD" {
		return nil
	}
	canon := make(map[string]float64)
	if !loadMetaJSON(q, metaKeyFXCanonicalUSD, &canon) || len(canon) == 0 {
		return nil
	}
	if _, ok := canon[code]; !ok {
		return nil
	}
	if referencedAnchorCurrencies(q)[code] {
		return nil
	}
	delete(canon, code)
	return saveMetaJSON(ex, metaKeyFXCanonicalUSD, canon)
}

// resetCanonicalFXFromRates rebuilds the canonical USD-anchored table from a fresh live-FX refresh.
// Uses fetchedRates["USD"] first so removing USD from tracked fx_rates never corrupts baseInUSD,
// and preserves canonical entries for any currency still referenced in historical budget/tx anchors
// without re-inserting untracked currencies into fx_rates.
func resetCanonicalFXFromRates(q sqlQuerier, ex sqlExecer, baseCurrency string, rates, fetchedRates map[string]float64) error {
	base := strings.ToUpper(strings.TrimSpace(baseCurrency))
	if base == "" {
		base = "USD"
	}
	prevCanon := make(map[string]float64)
	loadMetaJSON(q, metaKeyFXCanonicalUSD, &prevCanon)

	baseInUSD := 1.0
	if base != "USD" {
		if usdToBase, ok := fetchedRates["USD"]; ok && ValidateFXRate(usdToBase) == nil {
			baseInUSD = 1.0 / usdToBase
		} else if usdToBase, ok := rates["USD"]; ok && ValidateFXRate(usdToBase) == nil {
			baseInUSD = 1.0 / usdToBase
		} else if prev, ok := prevCanon[base]; ok && ValidateFXRate(prev) == nil {
			baseInUSD = prev
		} else if d, ok := defaultUSDPerUnit[base]; ok && d > 0 {
			baseInUSD = d
		}
	}
	canon := make(map[string]float64, len(rates)+4)
	canon["USD"] = 1.0
	canon[base] = baseInUSD
	for cc, r := range rates {
		u := strings.ToUpper(strings.TrimSpace(cc))
		if u == "" || u == "USD" || u == base || ValidateFXRate(r) != nil {
			continue
		}
		canon[u] = r * baseInUSD
	}
	// Preserve (and refresh when fetched) canonical USD rates for any untracked currency still referenced by historical anchors.
	for refCC := range referencedAnchorCurrencies(q) {
		if refCC == "USD" || refCC == base {
			continue
		}
		if _, exists := canon[refCC]; exists {
			continue
		}
		if fr, ok := fetchedRates[refCC]; ok && ValidateFXRate(fr) == nil {
			canon[refCC] = fr * baseInUSD
		} else if pr, ok := prevCanon[refCC]; ok && ValidateFXRate(pr) == nil {
			canon[refCC] = pr
		}
	}
	return saveMetaJSON(ex, metaKeyFXCanonicalUSD, canon)
}

func loadBudgetAnchor(q sqlQuerier) fxBudgetAnchor {
	var a fxBudgetAnchor
	loadMetaJSON(q, metaKeyFXBudgetAnchor, &a)
	if a.Budgets == nil {
		a.Budgets = make(map[string]fxAnchorAmount)
	}
	if a.Targets == nil {
		a.Targets = make(map[string]fxAnchorAmount)
	}
	return a
}

// recordBudgetAnchor updates a single monthly budget entry in the canonical anchor when edited by the user.
func recordBudgetAnchor(q sqlQuerier, ex sqlExecer, budgetID, month, catID, currency string, minor int64, dp int) {
	var a fxBudgetAnchor
	if !loadMetaJSON(q, metaKeyFXBudgetAnchor, &a) {
		return // No anchor exists yet; will be lazily initialized on first SetBaseCurrency
	}
	if a.Budgets == nil {
		a.Budgets = make(map[string]fxAnchorAmount)
	}
	a.Budgets[budgetAnchorKey(budgetID, month, catID)] = fxAnchorAmount{
		Currency: strings.ToUpper(strings.TrimSpace(currency)),
		Minor:    minor,
		DP:       dp,
	}
	_ = saveMetaJSON(ex, metaKeyFXBudgetAnchor, a)
}

// recordTargetAnchor updates or deletes a single category target entry in the canonical anchor.
func recordTargetAnchor(q sqlQuerier, ex sqlExecer, budgetID, catID, currency string, minor *int64, dp int) {
	var a fxBudgetAnchor
	if !loadMetaJSON(q, metaKeyFXBudgetAnchor, &a) {
		return
	}
	if a.Targets == nil {
		a.Targets = make(map[string]fxAnchorAmount)
	}
	key := targetAnchorKey(budgetID, catID)
	if minor == nil {
		delete(a.Targets, key)
	} else {
		a.Targets[key] = fxAnchorAmount{
			Currency: strings.ToUpper(strings.TrimSpace(currency)),
			Minor:    *minor,
			DP:       dp,
		}
	}
	_ = saveMetaJSON(ex, metaKeyFXBudgetAnchor, a)
}

// clearTxFXAnchor removes a transaction's cached canonical FX anchor when its fx_rate is explicitly updated.
func clearTxFXAnchor(q sqlQuerier, ex sqlExecer, txID string) {
	clearTxFXAnchorIDs(q, ex, []string{txID})
}

func clearTxFXAnchorIDs(q sqlQuerier, ex sqlExecer, txIDs []string) {
	if len(txIDs) == 0 {
		return
	}
	var m map[string]fxTxAnchorEntry
	if !loadMetaJSON(q, metaKeyFXTxAnchor, &m) || len(m) == 0 {
		return
	}
	changed := false
	for _, id := range txIDs {
		if _, ok := m[id]; ok {
			delete(m, id)
			changed = true
		}
	}
	if changed {
		_ = saveMetaJSON(ex, metaKeyFXTxAnchor, m)
	}
}

// ClearFXBudgetAnchorsTx removes all cached budget/target FX anchors for budgetID (e.g. during YNAB4 import).
func ClearFXBudgetAnchorsTx(tx *sql.Tx, budgetID string) {
	var a fxBudgetAnchor
	if !loadMetaJSON(tx, metaKeyFXBudgetAnchor, &a) {
		return
	}
	prefix := budgetID + "|"
	changed := false
	for k := range a.Budgets {
		if strings.HasPrefix(k, prefix) {
			delete(a.Budgets, k)
			changed = true
		}
	}
	for k := range a.Targets {
		if strings.HasPrefix(k, prefix) {
			delete(a.Targets, k)
			changed = true
		}
	}
	if changed {
		_ = saveMetaJSON(tx, metaKeyFXBudgetAnchor, a)
	}
}

// deleteCategoryAnchorsTx purges all cached budget/target FX anchors for a deleted or merged-away category.
func deleteCategoryAnchorsTx(tx *sql.Tx, budgetID, catID string) {
	var a fxBudgetAnchor
	if !loadMetaJSON(tx, metaKeyFXBudgetAnchor, &a) {
		return
	}
	prefix := budgetID + "|"
	suffix := "|" + catID
	changed := false
	for k := range a.Budgets {
		if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, suffix) {
			delete(a.Budgets, k)
			changed = true
		}
	}
	tk := targetAnchorKey(budgetID, catID)
	if _, ok := a.Targets[tk]; ok {
		delete(a.Targets, tk)
		changed = true
	}
	if changed {
		_ = saveMetaJSON(tx, metaKeyFXBudgetAnchor, a)
	}
}

// reanchorCategoryBudgetsTx updates all monthly_budgets anchor entries for catID to their current DB values.
func reanchorCategoryBudgetsTx(tx *sql.Tx, budgetID, catID, baseCurrency string, baseDP int) {
	var a fxBudgetAnchor
	if !loadMetaJSON(tx, metaKeyFXBudgetAnchor, &a) {
		return
	}
	if a.Budgets == nil {
		a.Budgets = make(map[string]fxAnchorAmount)
	}
	rows, err := tx.Query(`SELECT month, budgeted_int, budgeted_scale FROM monthly_budgets WHERE budget_id = ? AND category_id = ?`, budgetID, catID)
	if err != nil {
		return
	}
	defer rows.Close()
	cur := strings.ToUpper(strings.TrimSpace(baseCurrency))
	for rows.Next() {
		var month, budInt string
		var budScale int
		if rows.Scan(&month, &budInt, &budScale) == nil {
			a.Budgets[budgetAnchorKey(budgetID, month, catID)] = fxAnchorAmount{
				Currency: cur,
				Minor:    MustDecimalFromDB(budInt, budScale).Int64AtScale(baseDP),
				DP:       baseDP,
			}
		}
	}
	if rows.Err() != nil {
		return
	}
	_ = saveMetaJSON(tx, metaKeyFXBudgetAnchor, a)
}

func convertAnchorMinor(anchor fxAnchorAmount, targetBase string, targetDP int, canon map[string]float64) int64 {
	srcCur := strings.ToUpper(strings.TrimSpace(anchor.Currency))
	dstCur := strings.ToUpper(strings.TrimSpace(targetBase))
	if srcCur == dstCur && anchor.DP == targetDP {
		return anchor.Minor
	}
	srcUSD, okS := canon[srcCur]
	dstUSD, okD := canon[dstCur]
	var rate float64
	if okS && okD && ValidateFXRate(srcUSD) == nil && ValidateFXRate(dstUSD) == nil {
		rate = srcUSD / dstUSD
	} else {
		rate = DefaultRateToBase(srcCur, dstCur)
	}
	if math.Abs(rate-1.0) <= 1e-9 && anchor.DP == targetDP {
		return anchor.Minor
	}
	return ConvertMinorWithRate(anchor.Minor, anchor.DP, rate, targetDP)
}

// ensureMetaAnchorTx is a small helper to update budget anchor inside an existing *sql.Tx.
func ensureMetaAnchorTx(tx *sql.Tx, budgetID, month, catID, currency string, minor int64, dp int) {
	recordBudgetAnchor(tx, tx, budgetID, month, catID, currency, minor, dp)
}
