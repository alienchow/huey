package vault

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"huey/internal/parser"
)

// EnvDisableLivePrices disables every network price refresh (live tickers and price plugins) when set to "1".
const EnvDisableLivePrices = "HUEY_DISABLE_LIVE_PRICES"

const (
	maxPriceWorkers        = 8
	priceRefreshTimeout    = 8 * time.Second
	maxStoredPriceErrBytes = 300
)

// QuoteProvider describes a built-in live ticker quote endpoint. URLTemplate must contain "{ticker}".
// The default is a Yahoo-style chart JSON endpoint: chart.result[0].meta.{regularMarketPrice,currency}.
type QuoteProvider struct {
	Name        string
	URLTemplate string
}

// DefaultQuoteProvider is the production live-ticker provider.
var DefaultQuoteProvider = QuoteProvider{
	Name:        "yahoo",
	URLTemplate: "https://query1.finance.yahoo.com/v8/finance/chart/{ticker}?range=1d&interval=1d",
}

// PriceRefreshDeps injects the HTTP client / provider (tests) and enables dry-runs.
type PriceRefreshDeps struct {
	Client   *http.Client
	Provider QuoteProvider
	DryRun   bool
}

// PriceRefreshItem reports the outcome for one holding.
type PriceRefreshItem struct {
	HoldingID string  `json:"holdingId"`
	Name      string  `json:"name"`
	Mode      string  `json:"mode"`
	Price     float64 `json:"price,omitempty"`
	Currency  string  `json:"currency,omitempty"`
	Updated   bool    `json:"updated"`
	Skipped   bool    `json:"skipped,omitempty"`
	Error     string  `json:"error,omitempty"`
}

// PriceRefreshResult summarizes a RefreshHoldingPrices run.
type PriceRefreshResult struct {
	Updated int                `json:"updated"`
	Failed  int                `json:"failed"`
	Skipped int                `json:"skipped"`
	DryRun  bool               `json:"dryRun"`
	Items   []PriceRefreshItem `json:"items"`
}

type refreshJob struct {
	holdingID string
	name      string
	mode      string
	ticker    string
	pluginID  string
	params    string
	currency  string
	script    string
}

func (j refreshJob) key() string {
	return strings.Join([]string{j.mode, strings.ToUpper(j.ticker), j.pluginID, j.params, strings.ToUpper(j.currency)}, "\x1f")
}

type quoteOutcome struct {
	quote *parser.PriceQuote
	err   error
}

// RefreshHoldingPrices refreshes live_ticker and price_plugin holdings (all, or one holdingID).
func (v *Vault) RefreshHoldingPrices(ctx context.Context, budgetID, holdingID string) (*PriceRefreshResult, error) {
	return v.RefreshHoldingPricesWith(ctx, budgetID, holdingID, PriceRefreshDeps{})
}

// RefreshHoldingPricesWith is RefreshHoldingPrices with injectable dependencies.
func (v *Vault) RefreshHoldingPricesWith(ctx context.Context, budgetID, holdingID string, deps PriceRefreshDeps) (*PriceRefreshResult, error) {
	budgetID = strings.TrimSpace(budgetID)
	holdingID = strings.TrimSpace(holdingID)
	if budgetID == "" {
		return nil, fmt.Errorf("budgetId is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !v.priceRefreshing.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("a price refresh is already running")
	}
	defer v.priceRefreshing.Store(false)

	res := &PriceRefreshResult{DryRun: deps.DryRun, Items: []PriceRefreshItem{}}

	// 1. Snapshot jobs under RLock.
	v.mu.RLock()
	if v.db == nil {
		v.mu.RUnlock()
		return nil, ErrVaultLocked
	}
	q := `
		SELECT a.id, a.name, a.valuation_mode, a.ticker, a.price_plugin_id, a.price_params_json, a.quote_currency,
		       COALESCE(p.script, '')
		FROM assets a
		LEFT JOIN price_fetchers p ON p.id = a.price_plugin_id AND p.budget_id = a.budget_id
		WHERE a.budget_id = ? AND a.kind = 'security' AND a.valuation_mode IN ('live_ticker', 'price_plugin')`
	args := []any{budgetID}
	if holdingID != "" {
		q += ` AND (a.id = ? OR a.id IN (SELECT asset_id FROM positions WHERE id = ? AND budget_id = ?))`
		args = append(args, holdingID, holdingID, budgetID)
	}
	q += ` ORDER BY a.name ASC, a.id ASC`
	rows, err := v.db.Query(q, args...)
	if err != nil {
		v.mu.RUnlock()
		return nil, err
	}
	defer rows.Close()
	var jobs []refreshJob
	for rows.Next() {
		var j refreshJob
		if err := rows.Scan(&j.holdingID, &j.name, &j.mode, &j.ticker, &j.pluginID, &j.params, &j.currency, &j.script); err != nil {
			rows.Close()
			v.mu.RUnlock()
			return nil, err
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		v.mu.RUnlock()
		return nil, err
	}
	rows.Close()
	v.mu.RUnlock()

	if holdingID != "" && len(jobs) == 0 {
		return nil, fmt.Errorf("holding not found or not priced by Live Ticker / Price Plugin")
	}
	if os.Getenv(EnvDisableLivePrices) == "1" {
		for _, j := range jobs {
			res.Skipped++
			res.Items = append(res.Items, PriceRefreshItem{HoldingID: j.holdingID, Name: j.name, Mode: j.mode, Skipped: true, Error: "live price refresh disabled (" + EnvDisableLivePrices + "=1)"})
		}
		return res, nil
	}

	// 2. Deduplicate and fan out across min(NumCPU, 8) workers, entirely outside v.mu.
	uniq := make(map[string]refreshJob)
	var order []string
	for _, j := range jobs {
		k := j.key()
		if _, ok := uniq[k]; !ok {
			uniq[k] = j
			order = append(order, k)
		}
	}
	provider := deps.Provider
	if provider.URLTemplate == "" {
		provider = DefaultQuoteProvider
	}
	outcomes := make(map[string]quoteOutcome, len(uniq))
	var omu sync.Mutex
	workers := runtime.NumCPU()
	if workers > maxPriceWorkers {
		workers = maxPriceWorkers
	}
	if workers > len(order) {
		workers = len(order)
	}
	if workers < 1 {
		workers = 1
	}
	jobCh := make(chan string, len(order))
	for _, k := range order {
		jobCh <- k
	}
	close(jobCh)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for k := range jobCh {
				j := uniq[k]
				quote, ferr := fetchQuote(ctx, j, provider, deps.Client)
				omu.Lock()
				outcomes[k] = quoteOutcome{quote: quote, err: ferr}
				omu.Unlock()
			}
		}()
	}
	wg.Wait()

	// 3. Commit all results atomically, re-verifying the holding is unchanged (TOCTOU) and recomputing
	// value_minor from the CURRENT units.
	now := time.Now().UTC().Format(time.RFC3339)
	if deps.DryRun {
		for _, j := range jobs {
			o := outcomes[j.key()]
			item := PriceRefreshItem{HoldingID: j.holdingID, Name: j.name, Mode: j.mode}
			if o.err != nil {
				item.Error = o.err.Error()
				res.Failed++
			} else {
				item.Price, item.Currency, item.Updated = o.quote.Price, o.quote.Currency, false
				res.Updated++
			}
			res.Items = append(res.Items, item)
		}
		return res, nil
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.db == nil {
		return nil, ErrVaultLocked
	}
	tx, err := v.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var baseCurrency string
	_ = tx.QueryRow(`SELECT currency_code FROM budgets WHERE id = ?`, budgetID).Scan(&baseCurrency)
	if baseCurrency == "" {
		baseCurrency = "USD"
	}

	today := time.Now().Format("2006-01-02")
	for _, j := range jobs {
		o := outcomes[j.key()]
		item := PriceRefreshItem{HoldingID: j.holdingID, Name: j.name, Mode: j.mode}

		var curMode, curTicker, curPlugin, curParams, curCur string
		if err := tx.QueryRow(`
			SELECT valuation_mode, ticker, price_plugin_id, price_params_json, quote_currency
			FROM assets WHERE id = ? AND budget_id = ?`, j.holdingID, budgetID).
			Scan(&curMode, &curTicker, &curPlugin, &curParams, &curCur); err != nil {
			item.Skipped, item.Error = true, "asset was removed during refresh"
			res.Skipped++
			res.Items = append(res.Items, item)
			continue
		}
		if curMode != j.mode || curTicker != j.ticker || curPlugin != j.pluginID || curParams != j.params || !strings.EqualFold(curCur, j.currency) {
			item.Skipped, item.Error = true, "asset changed during refresh; retry"
			res.Skipped++
			res.Items = append(res.Items, item)
			continue
		}

		if o.err != nil {
			msg := o.err.Error()
			if len(msg) > maxStoredPriceErrBytes {
				msg = msg[:maxStoredPriceErrBytes]
			}
			if _, err := tx.Exec(`UPDATE assets SET price_error = ? WHERE id = ? AND budget_id = ?`, msg, j.holdingID, budgetID); err != nil {
				return nil, err
			}
			item.Error = msg
			res.Failed++
			res.Items = append(res.Items, item)
			continue
		}

		quote := o.quote
		if quote.Currency != "" && curCur != "" && !strings.EqualFold(quote.Currency, curCur) {
			msg := fmt.Sprintf("quote currency %s does not match asset currency %s", quote.Currency, strings.ToUpper(curCur))
			if _, err := tx.Exec(`UPDATE assets SET price_error = ? WHERE id = ? AND budget_id = ?`, msg, j.holdingID, budgetID); err != nil {
				return nil, err
			}
			item.Error = msg
			res.Failed++
			res.Items = append(res.Items, item)
			continue
		}
		micros := int64(math.RoundToEven(quote.Price * 1e6))
		if micros <= 0 || micros > MaxMonetaryMilliunits {
			msg := "quote price out of range"
			_, _ = tx.Exec(`UPDATE assets SET price_error = ? WHERE id = ? AND budget_id = ?`, msg, j.holdingID, budgetID)
			item.Error = msg
			res.Failed++
			res.Items = append(res.Items, item)
			continue
		}
		pDec := DecimalFromInt64(micros, 6)
		if _, err := tx.Exec(`
			UPDATE assets
			SET unit_price_int = ?, unit_price_scale = ?, price_updated_at = ?, price_error = ''
			WHERE id = ? AND budget_id = ?`, pDec.IntString(), pDec.ScaleInt(), now, j.holdingID, budgetID); err != nil {
			return nil, err
		}
		src := "live"
		if j.mode == ValuationPricePlugin {
			src = "plugin"
		}
		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO asset_prices (asset_id, date, price_int, price_scale, rate_int, rate_scale, quote_currency, source, updated_at)
			VALUES (?, ?, ?, ?, '0', 0, ?, ?, ?)`, j.holdingID, today, pDec.IntString(), pDec.ScaleInt(), strings.ToUpper(curCur), src, now); err != nil {
			return nil, err
		}
		if err := EnsureFXRateTx(tx, curCur, baseCurrency); err != nil {
			return nil, err
		}
		item.Price, item.Currency, item.Updated = quote.Price, strings.ToUpper(curCur), true
		res.Updated++
		res.Items = append(res.Items, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	sort.SliceStable(res.Items, func(a, b int) bool { return res.Items[a].Name < res.Items[b].Name })
	return res, nil
}

func fetchQuote(parent context.Context, j refreshJob, provider QuoteProvider, client *http.Client) (*parser.PriceQuote, error) {
	switch j.mode {
	case ValuationLiveTicker:
		return fetchLiveTickerQuote(parent, provider, client, j.ticker)
	case ValuationPricePlugin:
		if strings.TrimSpace(j.script) == "" {
			return nil, fmt.Errorf("price fetcher not found")
		}
		params, err := parsePriceParams(j.params)
		if err != nil {
			return nil, err
		}
		return parser.RunPriceFetcher(parent, j.script, j.ticker, params, j.currency, parser.PriceFetchOptions{Client: client})
	}
	return nil, fmt.Errorf("unsupported valuation mode %q", j.mode)
}

// fetchLiveTickerQuote fetches a quote from the provider (SSRF-safe HTTPS client unless a client is injected).
func fetchLiveTickerQuote(parent context.Context, provider QuoteProvider, client *http.Client, ticker string) (*parser.PriceQuote, error) {
	ticker = strings.TrimSpace(ticker)
	if ticker == "" {
		return nil, fmt.Errorf("ticker is empty")
	}
	allowInsecure := client != nil
	if client == nil {
		client = parser.NewSafeHTTPClient()
	}
	ctx, cancel := context.WithTimeout(parent, priceRefreshTimeout)
	defer cancel()
	rawURL := strings.ReplaceAll(provider.URLTemplate, "{ticker}", url.PathEscape(ticker))
	body, err := parser.HTTPGetLimited(ctx, client, rawURL, nil, allowInsecure)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Chart struct {
			Result []struct {
				Meta struct {
					Price    float64 `json:"regularMarketPrice"`
					Currency string  `json:"currency"`
				} `json:"meta"`
			} `json:"result"`
			Error *struct {
				Description string `json:"description"`
			} `json:"error"`
		} `json:"chart"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return nil, fmt.Errorf("unrecognized quote response for %s", ticker)
	}
	if payload.Chart.Error != nil && payload.Chart.Error.Description != "" {
		return nil, fmt.Errorf("quote provider: %s", payload.Chart.Error.Description)
	}
	if len(payload.Chart.Result) == 0 {
		return nil, fmt.Errorf("no quote returned for %s", ticker)
	}
	m := payload.Chart.Result[0].Meta
	return parser.NormalizeQuote(m.Price, m.Currency)
}
