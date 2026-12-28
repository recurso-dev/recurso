package fx

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func newTestECBProvider(t *testing.T, status int, body string) (*ECBRatesProvider, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/latest" || r.URL.Query().Get("base") != "USD" {
			t.Errorf("unexpected request %s", r.URL.String())
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	p := NewECBRatesProvider(srv.URL + "/")
	return p, calls
}

func TestECBRates_CrossRateAndCache(t *testing.T) {
	p, calls := newTestECBProvider(t, http.StatusOK,
		`{"amount":1,"base":"USD","date":"2026-12-11","rates":{"EUR":0.92,"INR":88.0}}`)
	ctx := context.Background()

	rate, err := p.GetRate(ctx, "USD", "EUR")
	if err != nil || rate != 0.92 {
		t.Fatalf("USD->EUR = %v, %v; want 0.92", rate, err)
	}
	rate, err = p.GetRate(ctx, "EUR", "INR")
	if err != nil || math.Abs(rate-88.0/0.92) > 1e-9 {
		t.Fatalf("EUR->INR = %v, %v; want %v", rate, err, 88.0/0.92)
	}
	if _, err := p.GetRate(ctx, "USD", "NGN"); err == nil {
		t.Fatal("expected an error for a currency outside the ECB table")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("expected one HTTP call (cached), got %d", n)
	}
	if p.RateMetadata().AsOf.IsZero() {
		t.Fatal("AsOf should be set after a successful fetch")
	}

	rates, err := p.ListRates(ctx, "USD")
	if err != nil || len(rates) != 2 {
		t.Fatalf("ListRates(USD) = %v, %v; want 2 rates", rates, err)
	}
}

func TestECBRates_ErrorStatus(t *testing.T) {
	p, _ := newTestECBProvider(t, http.StatusBadRequest, `{"error":"bad"}`)

	if _, err := p.GetRate(context.Background(), "USD", "EUR"); err == nil {
		t.Fatal("expected an error on HTTP 400")
	}
	if !p.RateMetadata().AsOf.IsZero() {
		t.Fatal("AsOf should stay zero when no fetch succeeded")
	}
}

func TestECBRates_RejectsEmptyRates(t *testing.T) {
	p, _ := newTestECBProvider(t, http.StatusOK, `{"base":"USD","rates":{}}`)

	if _, err := p.GetRate(context.Background(), "USD", "EUR"); err == nil {
		t.Fatal("expected an error for an empty rates table")
	}
}

func TestECBRates_SkipsUnusableRates(t *testing.T) {
	p, _ := newTestECBProvider(t, http.StatusOK, `{"base":"USD","rates":{"EUR":0.92,"INR":0,"GBP":-0.7}}`)
	ctx := context.Background()

	if rate, err := p.GetRate(ctx, "USD", "EUR"); err != nil || rate != 0.92 {
		t.Fatalf("USD->EUR = %v, %v; want 0.92", rate, err)
	}
	for _, currency := range []string{"INR", "GBP"} {
		if _, err := p.GetRate(ctx, "USD", currency); err == nil {
			t.Errorf("USD->%s: expected an error for an unusable rate", currency)
		}
		if _, err := p.GetRate(ctx, currency, "USD"); err == nil {
			t.Errorf("%s->USD: expected an error for an unusable rate", currency)
		}
	}
}

func TestECBRates_RejectsTableWithoutUsableRates(t *testing.T) {
	p, _ := newTestECBProvider(t, http.StatusOK, `{"base":"USD","rates":{"EUR":0,"INR":-1}}`)

	if _, err := p.GetRate(context.Background(), "USD", "EUR"); err == nil {
		t.Fatal("expected an error when no rate is usable")
	}
	if !p.RateMetadata().AsOf.IsZero() {
		t.Fatal("AsOf should stay zero when the table is rejected")
	}
}

func TestUsableRates_DropsNonFinite(t *testing.T) {
	got := usableRates(map[string]float64{"EUR": 0.92, "A": math.NaN(), "B": math.Inf(1), "C": math.Inf(-1)})
	if len(got) != 1 || got["EUR"] != 0.92 {
		t.Fatalf("usableRates = %v; want only EUR", got)
	}
}

func TestNewECBRatesProvider_DefaultURL(t *testing.T) {
	if p := NewECBRatesProvider(" "); p.baseURL != DefaultECBRatesURL {
		t.Fatalf("baseURL = %q; want the default", p.baseURL)
	}
}
