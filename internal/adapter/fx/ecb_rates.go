package fx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

// DefaultECBRatesURL serves the European Central Bank reference rates in the
// Frankfurter v1 response shape and needs no API key. Any host with the same
// shape works, for example https://api.frankfurter.dev/v1.
const DefaultECBRatesURL = "https://allratestoday.com/api/compat/frankfurter"

// ECBRatesProvider fetches the European Central Bank reference rates (about 30
// currencies, updated once per working day) with USD as the base. Cross-rates
// are calculated via USD, like OpenExchangeRatesProvider.
type ECBRatesProvider struct {
	baseURL string
	client  *http.Client

	mu        sync.RWMutex
	rates     map[string]float64 // currency -> rate relative to USD
	fetchedAt time.Time
	cacheTTL  time.Duration
}

// NewECBRatesProvider uses DefaultECBRatesURL when baseURL is empty.
func NewECBRatesProvider(baseURL string) *ECBRatesProvider {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = DefaultECBRatesURL
	}
	return &ECBRatesProvider{
		baseURL:  baseURL,
		client:   &http.Client{Timeout: 10 * time.Second},
		rates:    make(map[string]float64),
		cacheTTL: 1 * time.Hour,
	}
}

type ecbRatesResponse struct {
	Base  string             `json:"base"`
	Date  string             `json:"date"`
	Rates map[string]float64 `json:"rates"`
}

func (p *ECBRatesProvider) fetchRates(ctx context.Context) error {
	p.mu.RLock()
	if time.Since(p.fetchedAt) < p.cacheTTL && len(p.rates) > 0 {
		p.mu.RUnlock()
		return nil
	}
	p.mu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, "GET", p.baseURL+"/latest?base=USD", nil)
	if err != nil {
		return fmt.Errorf("failed to create ECB rates request: %w", err)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("ECB rates request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ECB rates error: status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("failed to read ECB rates response: %w", err)
	}

	var parsed ecbRatesResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("failed to parse ECB rates response: %w", err)
	}
	rates := usableRates(parsed.Rates)
	if parsed.Base != "USD" || len(rates) == 0 {
		return fmt.Errorf("unexpected ECB rates response (base %q, %d usable of %d rates)", parsed.Base, len(rates), len(parsed.Rates))
	}
	rates["USD"] = 1.0

	p.mu.Lock()
	p.rates = rates
	p.fetchedAt = time.Now()
	p.mu.Unlock()

	return nil
}

// usableRates drops zero, negative and non-finite entries, so a bad upstream
// value makes that currency unsupported instead of corrupting amounts.
func usableRates(in map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(in)+1)
	for currency, rate := range in {
		if rate > 0 && !math.IsInf(rate, 0) {
			out[currency] = rate
		}
	}
	return out
}

// RateMetadata reports rate provenance. AsOf is zero until the first
// successful fetch; callers should treat a zero AsOf as "not yet fetched".
func (p *ECBRatesProvider) RateMetadata() port.RateMetadata {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return port.RateMetadata{Source: "live", AsOf: p.fetchedAt}
}

func (p *ECBRatesProvider) GetRate(ctx context.Context, from, to string) (float64, error) {
	if from == to {
		return 1.0, nil
	}

	if err := p.fetchRates(ctx); err != nil {
		return 0, err
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	fromRate, okFrom := p.rates[from]
	toRate, okTo := p.rates[to]
	if !okFrom {
		return 0, fmt.Errorf("currency not supported: %s", from)
	}
	if !okTo {
		return 0, fmt.Errorf("currency not supported: %s", to)
	}

	return toRate / fromRate, nil
}

func (p *ECBRatesProvider) Convert(ctx context.Context, amount int64, from, to string) (int64, float64, error) {
	rate, err := p.GetRate(ctx, from, to)
	if err != nil {
		return 0, 0, err
	}
	return domain.ConvertMinorUnits(amount, rate, from, to), rate, nil
}

func (p *ECBRatesProvider) ListRates(ctx context.Context, baseCurrency string) ([]port.ExchangeRate, error) {
	if err := p.fetchRates(ctx); err != nil {
		return nil, err
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	baseRate, ok := p.rates[baseCurrency]
	if !ok {
		return nil, fmt.Errorf("base currency not supported: %s", baseCurrency)
	}

	var rates []port.ExchangeRate
	for currency, rate := range p.rates {
		if currency == baseCurrency {
			continue
		}
		rates = append(rates, port.ExchangeRate{
			From: baseCurrency,
			To:   currency,
			Rate: rate / baseRate,
		})
	}

	return rates, nil
}
