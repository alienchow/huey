package vault

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	EnvDisableLiveFX = "HUEY_DISABLE_LIVE_FX"
	EnvFXAPIURL      = "HUEY_FX_API_URL"

	defaultFXHTTPTimeout = 5 * time.Second
	maxFXResponseBytes   = 2 * 1024 * 1024 // 2 MiB safety cap
)

// FXProvider defines an online JSON FX endpoint template where %s is replaced with the validated 3-letter Base Currency.
type FXProvider struct {
	Name        string
	URLTemplate string
}

// DefaultFXProviders lists the no-key online FX providers in failover order.
func DefaultFXProviders() []FXProvider {
	if custom := strings.TrimSpace(os.Getenv(EnvFXAPIURL)); custom != "" {
		return []FXProvider{{Name: "custom", URLTemplate: custom}}
	}
	return []FXProvider{
		{Name: "open.er-api.com", URLTemplate: "https://open.er-api.com/v6/latest/%s"},
		{Name: "frankfurter.app", URLTemplate: "https://api.frankfurter.app/latest?from=%s"},
	}
}

type onlineFXPayload struct {
	Result   string             `json:"result"`
	BaseCode string             `json:"base_code"`
	Base     string             `json:"base"`
	Rates    map[string]float64 `json:"rates"`
}

func fetchOnlineRatesFromProvider(ctx context.Context, client *http.Client, provider FXProvider, baseCurrency string) (map[string]float64, error) {
	urlStr := provider.URLTemplate
	if strings.Contains(urlStr, "%s") {
		urlStr = fmt.Sprintf(urlStr, baseCurrency)
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultFXHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "HueyFinance/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned HTTP %d", provider.Name, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFXResponseBytes))
	if err != nil {
		return nil, err
	}

	var payload onlineFXPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("%s invalid JSON: %w", provider.Name, err)
	}
	if payload.Result != "" && !strings.EqualFold(payload.Result, "success") {
		return nil, fmt.Errorf("%s returned result=%q", provider.Name, payload.Result)
	}
	if len(payload.Rates) == 0 {
		return nil, fmt.Errorf("%s returned empty rates", provider.Name)
	}
	// Verify provider echoed our requested base currency if it included a base field.
	returnedBase := strings.TrimSpace(payload.BaseCode)
	if returnedBase == "" {
		returnedBase = strings.TrimSpace(payload.Base)
	}
	if returnedBase != "" && !strings.EqualFold(returnedBase, baseCurrency) {
		return nil, fmt.Errorf("%s returned base %q, want %q", provider.Name, returnedBase, baseCurrency)
	}

	// APIs return "1 BASE = apiRate CCY"; Huey stores rate_to_base = "1 CCY = rateToBase BASE" = 1 / apiRate.
	converted := make(map[string]float64, len(payload.Rates)+1)
	converted[baseCurrency] = 1.0
	for rawCC, apiRate := range payload.Rates {
		cc, err := NormalizeCurrencyCode(rawCC)
		if err != nil {
			continue
		}
		if cc == baseCurrency {
			converted[cc] = 1.0
			continue
		}
		if err := ValidateFXRate(apiRate); err != nil {
			continue
		}
		rateToBase := roundRate(1.0 / apiRate)
		if err := ValidateFXRate(rateToBase); err != nil {
			continue
		}
		converted[cc] = rateToBase
	}
	if len(converted) <= 1 {
		return nil, fmt.Errorf("%s returned no valid foreign rates", provider.Name)
	}
	return converted, nil
}

// RefreshLiveFXRates fetches live FX rates from DefaultFXProviders, caches them in the encrypted
// SQLite fx_rates table, and returns the updated FXRate slice.
// If all providers fail (e.g. offline), existing cached fx_rates are left untouched and an error is returned.
func (v *Vault) RefreshLiveFXRates(ctx context.Context) ([]FXRate, error) {
	client := &http.Client{Timeout: defaultFXHTTPTimeout}
	return v.RefreshLiveFXRatesWith(ctx, client, DefaultFXProviders())
}

// RefreshLiveFXRatesWith fetches live FX rates using an injectable HTTP client and provider list.
func (v *Vault) RefreshLiveFXRatesWith(ctx context.Context, client *http.Client, providers []FXProvider) ([]FXRate, error) {
	if client == nil {
		client = &http.Client{Timeout: defaultFXHTTPTimeout}
	}

	// Read base currency and tracked currency set under read lock before performing network I/O.
	v.mu.RLock()
	if v.db == nil {
		v.mu.RUnlock()
		return nil, ErrVaultLocked
	}
	baseCurrency := "USD"
	_ = v.db.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&baseCurrency)
	normBase, err := NormalizeCurrencyCode(baseCurrency)
	if err != nil {
		normBase = "USD"
	}

	tracked := make(map[string]bool)
	tracked[normBase] = true
	fxRowsCount := 0
	if rows, qerr := v.db.Query(`SELECT currency_code FROM fx_rates`); qerr == nil {
		defer rows.Close()
		for rows.Next() {
			var cc string
			if rows.Scan(&cc) == nil {
				if n, nerr := NormalizeCurrencyCode(cc); nerr == nil {
					tracked[n] = true
					fxRowsCount++
				}
			}
		}
		_ = rows.Err()
		rows.Close()
	}
	if fxRowsCount == 0 {
		for _, cc := range defaultSeedOrder {
			tracked[cc] = true
		}
	}
	if rows, qerr := v.db.Query(`SELECT DISTINCT quote_currency FROM assets WHERE quote_currency != ''`); qerr == nil {
		defer rows.Close()
		for rows.Next() {
			var cc string
			if rows.Scan(&cc) == nil {
				if n, nerr := NormalizeCurrencyCode(cc); nerr == nil {
					tracked[n] = true
				}
			}
		}
		_ = rows.Err()
		rows.Close()
	}
	v.mu.RUnlock()

	if len(providers) == 0 {
		return nil, fmt.Errorf("no FX providers configured; keeping cached rates")
	}

	// Try providers in order without holding the vault lock during network calls.
	var fetched map[string]float64
	var lastErr error
	for _, prov := range providers {
		rates, ferr := fetchOnlineRatesFromProvider(ctx, client, prov, normBase)
		if ferr == nil {
			fetched = rates
			break
		}
		lastErr = ferr
	}
	if fetched == nil {
		return nil, fmt.Errorf("offline or FX providers unavailable; keeping cached rates (%w)", lastErr)
	}

	// Re-acquire write lock and verify base currency did not change mid-flight before persisting.
	now := time.Now().UTC().Format(time.RFC3339)
	err = v.WithTx(func(tx *sql.Tx) error {
		curBase := "USD"
		_ = tx.QueryRow(`SELECT currency_code FROM budgets ORDER BY created_at ASC LIMIT 1`).Scan(&curBase)
		if curNorm, cerr := NormalizeCurrencyCode(curBase); cerr == nil && curNorm != normBase {
			// Base currency changed while request was in flight; discard stale response cleanly.
			return fmt.Errorf("base currency changed during FX refresh; retry")
		}

		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
			VALUES (?, '1', 0, ?)
		`, normBase, now); err != nil {
			return err
		}

		today := time.Now().Format("2006-01-02")
		_, _ = tx.Exec(`
			INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
			SELECT id, ?, '1000000', 6, '1', 0, ?, 'live', ?
			FROM assets
			WHERE kind = 'cash' AND upper(code) = ?
		`, today, normBase, now, normBase)

		for cc := range tracked {
			if cc == normBase {
				continue
			}
			rateToBase, ok := fetched[cc]
			if !ok {
				continue
			}
			if err := ValidateFXRate(rateToBase); err != nil {
				continue
			}
			rInt, rScale := rateToDB(rateToBase)
			if _, err := tx.Exec(`
				INSERT OR REPLACE INTO fx_rates (currency_code, rate_int, rate_scale, updated_at)
				VALUES (?, ?, ?, ?)
			`, cc, rInt, rScale, now); err != nil {
				return err
			}
			_, _ = tx.Exec(`
				INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
				SELECT id, ?, '1000000', 6, ?, ?, ?, 'live', ?
				FROM assets
				WHERE kind = 'cash' AND upper(code) = ?
			`, today, rInt, rScale, normBase, now, cc)
		}
		if latestRates, lerr := LoadFXRatesMap(tx, normBase); lerr == nil {
			if err := resetCanonicalFXFromRates(tx, tx, normBase, latestRates, fetched); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return v.ListFXRates()
}
