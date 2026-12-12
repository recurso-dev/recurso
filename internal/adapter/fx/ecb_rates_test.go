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

	p := NewECBRatesProvider()
	p.baseURL = srv.URL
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
