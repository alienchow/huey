package parser

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.5.5", "192.168.0.10", "169.254.169.254", "fe80::1",
		"0.0.0.0", "::", "100.64.0.1", "100.127.255.254", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "fc00::1", "224.0.0.1", "198.18.0.1", "2002:7f00:1::1",
	}
	for _, s := range blocked {
		if !IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("expected %s to be blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111", "100.63.255.255"} {
		if IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("expected %s to be allowed", s)
		}
	}
}

func TestSafeClientRefusesLoopbackAndPlainHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"price": 1}`))
	}))
	defer srv.Close()

	script := `
def fetch(ticker, params, currency):
    body = http_get(params["url"])
    return {"price": 1.0}
`
	// Default (non-injected) client must reject plain http:// before any dial.
	_, err := RunPriceFetcher(context.Background(), script, "X", map[string]any{"url": srv.URL}, "", PriceFetchOptions{})
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected https-only rejection, got %v", err)
	}
	// An https:// URL pointing at loopback must be refused by the dial-time IP guard.
	_, err = RunPriceFetcher(context.Background(), script, "X", map[string]any{"url": "https://127.0.0.1:1/quote?apikey=SECRET123"}, "", PriceFetchOptions{})
	if err == nil || !strings.Contains(err.Error(), "blocked address") {
		t.Fatalf("expected blocked address error, got %v", err)
	}
	if strings.Contains(err.Error(), "SECRET123") || strings.Contains(err.Error(), "apikey") {
		t.Fatalf("error leaked query string / API key: %v", err)
	}
}

func TestRunPriceFetcherHappyPathAndNormalization(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != "abc" {
			http.Error(w, "nope", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"nav": "14.2837", "ccy": "GBp"}`))
	}))
	defer srv.Close()

	script := `
def fetch(ticker, params, currency):
    body = http_get(params["base"] + "/q?id=" + url_encode(params["fund_id"]), headers={"X-Token": "abc"})
    d = json_decode(body)
    return {"price": float(d["nav"]), "currency": d["ccy"]}
`
	q, err := RunPriceFetcher(context.Background(), script, "FUND", map[string]any{"base": srv.URL, "fund_id": "7503"}, "GBP", PriceFetchOptions{Client: srv.Client()})
	if err != nil {
		t.Fatalf("RunPriceFetcher: %v", err)
	}
	if q.Currency != "GBP" || q.Price < 0.142836 || q.Price > 0.142838 {
		t.Fatalf("GBp pence not normalized to GBP major units: %+v", q)
	}

	// Plain number return + regex capture helpers.
	script2 := `
def fetch(ticker, params, currency):
    m = re_search(r"price=([0-9.]+)", "foo price=12.5 bar")
    return float(m[0])
`
	q2, err := RunPriceFetcher(context.Background(), script2, "X", nil, "USD", PriceFetchOptions{})
	if err != nil || q2.Price != 12.5 {
		t.Fatalf("number return: q=%+v err=%v", q2, err)
	}
}

func TestRunPriceFetcherSandboxLimits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", PriceFetchMaxBodySize+10)))
		case "/slow":
			time.Sleep(2 * time.Second)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	opts := PriceFetchOptions{Client: srv.Client(), Timeout: 700 * time.Millisecond}

	// Max 3 http_get calls.
	four := `
def fetch(ticker, params, currency):
    for i in range(4):
        http_get(params["u"])
    return 1.0
`
	if _, err := RunPriceFetcher(context.Background(), four, "X", map[string]any{"u": srv.URL + "/ok"}, "", opts); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected call-limit error, got %v", err)
	}
	// 1 MiB response cap.
	big := `
def fetch(ticker, params, currency):
    http_get(params["u"])
    return 1.0
`
	if _, err := RunPriceFetcher(context.Background(), big, "X", map[string]any{"u": srv.URL + "/big"}, "", opts); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected size-cap error, got %v", err)
	}
	// Wall-clock timeout aborts an in-flight socket promptly.
	start := time.Now()
	if _, err := RunPriceFetcher(context.Background(), big, "X", map[string]any{"u": srv.URL + "/slow"}, "", opts); err == nil {
		t.Fatalf("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("in-flight request not cancelled promptly: %v", elapsed)
	}
	// Infinite loop hits the step limit; load() is disabled.
	if _, err := RunPriceFetcher(context.Background(), "def fetch(t, p, c):\n    while True:\n        pass\n", "X", nil, "", PriceFetchOptions{MaxSteps: 10_000}); err == nil {
		t.Fatalf("expected step limit error")
	}
	if _, err := RunPriceFetcher(context.Background(), "load('x', 'y')\ndef fetch(t, p, c):\n    return 1.0\n", "X", nil, "", PriceFetchOptions{}); err == nil {
		t.Fatalf("expected load() to be disabled")
	}
	// Forbidden headers and hostile quotes.
	hdr := `
def fetch(ticker, params, currency):
    http_get(params["u"], headers={"Cookie": "a=b"})
    return 1.0
`
	if _, err := RunPriceFetcher(context.Background(), hdr, "X", map[string]any{"u": srv.URL}, "", opts); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("expected forbidden header error, got %v", err)
	}
	for _, bad := range []string{"-5", "0", "float('inf')"} {
		s := "def fetch(t, p, c):\n    return " + bad + "\n"
		if _, err := RunPriceFetcher(context.Background(), s, "X", nil, "", PriceFetchOptions{}); err == nil {
			t.Fatalf("expected invalid price error for %s", bad)
		}
	}
	if _, err := RunPriceFetcher(context.Background(), "def fetch(t, p, c):\n    return {'price': 1.0, 'currency': 'JP1'}\n", "X", nil, "", PriceFetchOptions{}); err == nil {
		t.Fatalf("expected invalid currency error")
	}
}
