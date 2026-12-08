package parser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"go.starlark.net/starlark"
)

const (
	PriceFetchMaxSteps    uint64 = 500_000
	PriceFetchTimeout            = 5 * time.Second
	PriceFetchMaxBodySize        = 1 << 20 // 1 MiB
	PriceFetchMaxCalls           = 3
	PriceFetchMaxRedirect        = 3
	priceFetchMaxRegexIn         = 2 << 20 // 2 MiB
	priceFetchMaxMatches         = 10_000
)

// PriceQuote is the normalized result of a price fetch (price in major units of Currency).
type PriceQuote struct {
	Price    float64
	Currency string // 3-letter ISO code, upper-case ("" when the fetcher did not report one)
}

// PriceFetchOptions configures sandbox limits for Starlark price fetchers.
// When Client is nil a hardened SSRF-safe HTTPS-only client is used; an injected Client
// (tests) may reach loopback/plain-HTTP endpoints.
type PriceFetchOptions struct {
	MaxSteps uint64
	Timeout  time.Duration
	Client   *http.Client
}

var (
	forbiddenFetchHeaders = map[string]bool{
		"host": true, "cookie": true, "content-length": true, "connection": true,
		"transfer-encoding": true, "te": true, "upgrade": true, "trailer": true,
		"proxy-authorization": true, "proxy-authenticate": true, "keep-alive": true,
	}
	blockedCIDRs = mustParseCIDRs(
		"0.0.0.0/8",      // "this" network
		"100.64.0.0/10",  // CGNAT (Tailscale / ISP proxies)
		"192.0.0.0/24",   // IETF protocol assignments
		"198.18.0.0/15",  // benchmarking
		"240.0.0.0/4",    // reserved
		"64:ff9b::/96",   // NAT64
		"64:ff9b:1::/48", // local-use NAT64
		"2001::/32",      // Teredo
		"2002::/16",      // 6to4 (embeds arbitrary IPv4)
	)
)

func mustParseCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// IsBlockedIP reports whether ip must never be contacted by sandboxed network access
// (loopback, private, link-local/cloud-metadata, CGNAT, NAT64, multicast, unspecified, ...).
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if addr, ok := netIPUnmap(ip); ok {
		ip = addr
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	for _, n := range blockedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// netIPUnmap converts IPv4-mapped IPv6 (::ffff:a.b.c.d) to plain IPv4.
func netIPUnmap(ip net.IP) (net.IP, bool) {
	if len(ip) == net.IPv6len {
		if v4 := ip.To4(); v4 != nil {
			return v4, true
		}
	}
	return ip, false
}

// NewSafeHTTPClient returns an HTTP client whose DialContext resolves the host itself, rejects any
// blocked address, and dials the validated IP directly (immune to DNS rebinding). Proxies are ignored.
func NewSafeHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	tr := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   4 * time.Second,
		ResponseHeaderTimeout: 4 * time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       10 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", host, err)
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("resolve %s: no addresses", host)
			}
			for _, ia := range ips {
				if IsBlockedIP(ia.IP) {
					return nil, fmt.Errorf("blocked address for host %s", host)
				}
			}
			var lastErr error
			for _, ia := range ips {
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ia.IP.String(), port))
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			return nil, lastErr
		},
	}
	return &http.Client{Transport: tr, Timeout: PriceFetchTimeout + time.Second}
}

// RedactNetError strips URLs / query strings (API keys) from network errors.
func RedactNetError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		host := ""
		if u, perr := url.Parse(ue.URL); perr == nil {
			host = u.Hostname()
		}
		inner := ue.Err
		if errors.Is(inner, context.DeadlineExceeded) {
			return fmt.Errorf("request to %s timed out", host)
		}
		return fmt.Errorf("request to %s failed: %s", host, stripURLs(inner.Error()))
	}
	return errors.New(stripURLs(err.Error()))
}

var reURLish = regexp.MustCompile(`https?://[^\s"']+`)

func stripURLs(s string) string {
	return reURLish.ReplaceAllStringFunc(s, func(m string) string {
		if u, err := url.Parse(m); err == nil && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
		return "<url>"
	})
}

// HTTPGetLimited performs a sandboxed GET with scheme/redirect/size/header guards.
// allowInsecure (tests with injected clients) permits http:// and skips nothing else.
func HTTPGetLimited(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, allowInsecure bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("http_get: invalid url")
	}
	if u.User != nil {
		return "", fmt.Errorf("http_get: credentials in url are not allowed")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !allowInsecure {
			return "", fmt.Errorf("http_get: only https:// urls are allowed")
		}
	default:
		return "", fmt.Errorf("http_get: only https:// urls are allowed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", fmt.Errorf("http_get: invalid request")
	}
	req.Header.Set("User-Agent", "HueyFinance/1.0 price-fetcher")
	req.Header.Set("Accept", "application/json, text/html, text/plain, */*")
	for k, v := range headers {
		if forbiddenFetchHeaders[strings.ToLower(strings.TrimSpace(k))] {
			return "", fmt.Errorf("http_get: header %q is not allowed", k)
		}
		req.Header.Set(k, v)
	}

	c := *client
	origin := u.Host
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > PriceFetchMaxRedirect {
			return fmt.Errorf("too many redirects")
		}
		if !allowInsecure && !strings.EqualFold(r.URL.Scheme, "https") {
			return fmt.Errorf("redirect to non-https url blocked")
		}
		if r.URL.Host != origin {
			r.Header.Del("Authorization")
			r.Header.Del("Cookie")
		}
		return nil
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", RedactNetError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("http_get: %s returned status %d", u.Hostname(), resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, PriceFetchMaxBodySize+1))
	if err != nil {
		return "", RedactNetError(err)
	}
	if len(body) > PriceFetchMaxBodySize {
		return "", fmt.Errorf("http_get: response exceeds %d bytes", PriceFetchMaxBodySize)
	}
	return string(body), nil
}

// ValidatePriceFetcherScript checks syntax only.
func ValidatePriceFetcherScript(script string) error {
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("price fetcher script cannot be empty")
	}
	if _, err := starlarkFileOptions().Parse("price_fetcher.star", script, 0); err != nil {
		return fmt.Errorf("starlark syntax error: %w", err)
	}
	return nil
}

// NormalizeQuote validates a fetched price/currency pair, converting pence (GBp/GBX) to GBP.
func NormalizeQuote(price float64, currency string) (*PriceQuote, error) {
	if math.IsNaN(price) || math.IsInf(price, 0) || price <= 0 || price > 1e12 {
		return nil, fmt.Errorf("invalid price %v: must be a positive finite number", price)
	}
	cur := strings.TrimSpace(currency)
	switch cur {
	case "GBp", "GBX", "gbp.pence":
		price /= 100.0
		cur = "GBP"
	}
	cur = strings.ToUpper(cur)
	if cur != "" {
		if len(cur) != 3 {
			return nil, fmt.Errorf("invalid currency %q: expected 3-letter ISO code", currency)
		}
		for i := 0; i < 3; i++ {
			if cur[i] < 'A' || cur[i] > 'Z' {
				return nil, fmt.Errorf("invalid currency %q: expected 3-letter ISO code", currency)
			}
		}
	}
	return &PriceQuote{Price: price, Currency: cur}, nil
}

func buildPriceFetcherPredeclared(ctx context.Context, client *http.Client, allowInsecure bool, calls *int) starlark.StringDict {
	regexSearch := starlark.NewBuiltin("re_search", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var pat, s string
		if err := starlark.UnpackPositionalArgs(fn.Name(), args, kwargs, 2, &pat, &s); err != nil {
			return nil, err
		}
		if len(s) > priceFetchMaxRegexIn {
			return nil, fmt.Errorf("re_search input exceeds %d bytes", priceFetchMaxRegexIn)
		}
		re, err := compileSafeRegexp(pat)
		if err != nil {
			return nil, fmt.Errorf("re_search invalid pattern: %w", err)
		}
		m := re.FindStringSubmatch(s)
		if m == nil {
			return starlark.None, nil
		}
		out := make([]starlark.Value, len(m)-1)
		for i := 1; i < len(m); i++ {
			out[i-1] = starlark.String(m[i])
		}
		if len(out) == 0 {
			return starlark.NewList([]starlark.Value{starlark.String(m[0])}), nil
		}
		return starlark.NewList(out), nil
	})
	urlEncode := starlark.NewBuiltin("url_encode", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var s string
		if err := starlark.UnpackPositionalArgs(fn.Name(), args, kwargs, 1, &s); err != nil {
			return nil, err
		}
		return starlark.String(url.QueryEscape(s)), nil
	})
	httpGet := starlark.NewBuiltin("http_get", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var rawURL string
		var hdrs *starlark.Dict
		if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "url", &rawURL, "headers?", &hdrs); err != nil {
			return nil, err
		}
		*calls++
		if *calls > PriceFetchMaxCalls {
			return nil, fmt.Errorf("http_get: limit of %d calls per fetch exceeded", PriceFetchMaxCalls)
		}
		headers := map[string]string{}
		if hdrs != nil {
			for _, item := range hdrs.Items() {
				k, okK := starlark.AsString(item[0])
				v, okV := starlark.AsString(item[1])
				if !okK || !okV {
					return nil, fmt.Errorf("http_get: headers must be a dict of strings")
				}
				headers[k] = v
			}
		}
		body, err := HTTPGetLimited(ctx, client, rawURL, headers, allowInsecure)
		if err != nil {
			return nil, err
		}
		return starlark.String(body), nil
	})
	regexFind := starlark.NewBuiltin("regex_find", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var pat, s string
		if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "pat", &pat, "s", &s); err != nil {
			return nil, err
		}
		if len(s) > priceFetchMaxRegexIn {
			return nil, fmt.Errorf("regex_find input exceeds %d bytes", priceFetchMaxRegexIn)
		}
		re, err := compileSafeRegexp(pat)
		if err != nil {
			return nil, fmt.Errorf("regex_find invalid pattern: %w", err)
		}
		m := re.FindString(s)
		if m == "" && !re.MatchString(s) {
			return starlark.None, nil
		}
		return starlark.String(m), nil
	})
	regexFindAll := starlark.NewBuiltin("regex_findall", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var pat, s string
		if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "pat", &pat, "s", &s); err != nil {
			return nil, err
		}
		if len(s) > priceFetchMaxRegexIn {
			return nil, fmt.Errorf("regex_findall input exceeds %d bytes", priceFetchMaxRegexIn)
		}
		re, err := compileSafeRegexp(pat)
		if err != nil {
			return nil, fmt.Errorf("regex_findall invalid pattern: %w", err)
		}
		if re.NumSubexp() > 0 {
			matches := re.FindAllStringSubmatch(s, priceFetchMaxMatches)
			out := make([]starlark.Value, 0, len(matches))
			for _, m := range matches {
				groups := make([]starlark.Value, len(m)-1)
				for i := 1; i < len(m); i++ {
					groups[i-1] = starlark.String(m[i])
				}
				out = append(out, starlark.NewList(groups))
			}
			return starlark.NewList(out), nil
		}
		matches := re.FindAllString(s, priceFetchMaxMatches)
		out := make([]starlark.Value, len(matches))
		for i, m := range matches {
			out[i] = starlark.String(m)
		}
		return starlark.NewList(out), nil
	})
	regexSub := starlark.NewBuiltin("regex_sub", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var pat, repl, s string
		if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "pat", &pat, "repl", &repl, "s", &s); err != nil {
			return nil, err
		}
		if len(s) > priceFetchMaxRegexIn {
			return nil, fmt.Errorf("regex_sub input exceeds %d bytes", priceFetchMaxRegexIn)
		}
		re, err := compileSafeRegexp(pat)
		if err != nil {
			return nil, fmt.Errorf("regex_sub invalid pattern: %w", err)
		}
		return starlark.String(re.ReplaceAllString(s, repl)), nil
	})
	return starlark.StringDict{
		"http_get":      httpGet,
		"url_encode":    urlEncode,
		"json_parse":    starlark.NewBuiltin("json_parse", builtinJSONParse),
		"json_decode":   starlark.NewBuiltin("json_decode", builtinJSONParse),
		"html_text":     starlark.NewBuiltin("html_text", builtinHTMLText),
		"html_tables":   starlark.NewBuiltin("html_tables", builtinHTMLTables),
		"regex_find":    regexFind,
		"regex_findall": regexFindAll,
		"regex_sub":     regexSub,
		"re_search":     regexSearch,
		"parse_amount":  starlark.NewBuiltin("parse_amount", builtinParseAmount),
	}
}

// RunPriceFetcher executes a sandboxed Starlark price fetcher: `def fetch(ticker, params, currency):`
// returning {"price": <number>, "currency": "USD"}. Only (ticker, params, currency) are exposed to the
// script — never balances, units, or account names — so shared scripts cannot exfiltrate portfolio data.
func RunPriceFetcher(parent context.Context, script, ticker string, params map[string]any, currency string, opts PriceFetchOptions) (*PriceQuote, error) {
	if strings.TrimSpace(script) == "" {
		return nil, fmt.Errorf("price fetcher script is empty")
	}
	if opts.MaxSteps == 0 {
		opts.MaxSteps = PriceFetchMaxSteps
	}
	if opts.Timeout <= 0 {
		opts.Timeout = PriceFetchTimeout
	}
	allowInsecure := opts.Client != nil
	client := opts.Client
	if client == nil {
		client = NewSafeHTTPClient()
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, opts.Timeout)
	defer cancel()

	thread := &starlark.Thread{
		Name: "huey-starlark-price-fetcher",
		Load: func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
			return nil, fmt.Errorf("load(%q) is disabled in Huey price fetcher sandbox", module)
		},
	}
	thread.SetMaxExecutionSteps(opts.MaxSteps)
	stop := context.AfterFunc(ctx, func() { thread.Cancel("price fetch timed out or was cancelled") })
	defer stop()

	calls := 0
	predeclared := buildPriceFetcherPredeclared(ctx, client, allowInsecure, &calls)
	globals, err := starlark.ExecFileOptions(starlarkFileOptions(), thread, "price_fetcher.star", script, predeclared)
	if err != nil {
		return nil, redactStarlarkErr(err)
	}
	fnVal, ok := globals["fetch"]
	if !ok {
		return nil, fmt.Errorf("price fetcher must define: def fetch(ticker, params, currency):") //nolint:staticcheck // Python def syntax
	}
	fn, ok := fnVal.(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("'fetch' must be a callable function")
	}

	pv := goToStarlark(sanitizeJSONValue(params))
	if pd, isDict := pv.(*starlark.Dict); isDict {
		pd.Freeze()
	} else {
		pv = starlark.NewDict(0)
	}
	ret, err := starlark.Call(thread, fn, starlark.Tuple{starlark.String(ticker), pv, starlark.String(currency)}, nil)
	if err != nil {
		return nil, redactStarlarkErr(err)
	}
	switch rv := ret.(type) {
	case *starlark.Dict:
		priceV, found, _ := rv.Get(starlark.String("price"))
		if !found {
			return nil, fmt.Errorf("fetch() must return a dict with a \"price\" key")
		}
		price, perr := starlarkValueToFloat(priceV)
		if perr != nil {
			return nil, fmt.Errorf("fetch() price: %w", perr)
		}
		cur := ""
		if cv, cfound, _ := rv.Get(starlark.String("currency")); cfound && cv != starlark.None {
			s, isStr := starlark.AsString(cv)
			if !isStr {
				return nil, fmt.Errorf("fetch() currency must be a string")
			}
			cur = s
		}
		return NormalizeQuote(price, cur)
	case starlark.Float, starlark.Int:
		price, perr := starlarkValueToFloat(ret)
		if perr != nil {
			return nil, perr
		}
		return NormalizeQuote(price, "")
	default:
		return nil, fmt.Errorf("fetch() must return a dict {\"price\": ..., \"currency\": ...}, got %s", ret.Type())
	}
}

func redactStarlarkErr(err error) error {
	return errors.New(stripURLs(formatStarlarkErr(err).Error()))
}

// sanitizeJSONValue converts arbitrary decoded JSON params into types goToStarlark understands.
func sanitizeJSONValue(v any) any {
	switch x := v.(type) {
	case nil:
		return map[string]any{}
	default:
		return x
	}
}
