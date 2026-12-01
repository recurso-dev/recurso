package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
	"github.com/recurso-dev/recurso/internal/service"
)

type byoOnlySetup struct{ intents int }

func (s *byoOnlySetup) EnsureStripeCustomer(context.Context, string, string, string) (string, error) {
	return "cus_byo", nil
}
func (s *byoOnlySetup) CreateSetupIntent(context.Context, string, map[string]string) (string, error) {
	s.intents++
	return "seti_secret", nil
}
func (s *byoOnlySetup) FinalizeSetupIntent(context.Context, string) (*port.SavedCard, error) {
	return nil, nil
}

func startCardSetup(t *testing.T, resolver paymentSetupResolver) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewPortalAPIHandler(service.NewPortalService(nil, nil, nil, nil, nil, nil, nil, ""))
	h.SetPaymentMethodSetup(&mandateTestCustomerStore{cust: &domain.Customer{ID: uuid.New(), TenantID: uuid.New(), Email: "c@example.com"}}, nil, "")
	if resolver != nil {
		h.SetPaymentSetupResolver(resolver)
	}
	c, w := newTestContext(http.MethodPost, "/portal/api/payment-method/setup-intent", "")
	c.Set("portal_customer_id", uuid.New())
	h.StartPaymentMethodSetup(c)
	return w
}

// A self-hosted install with only BYO Stripe keys has no platform setup, but a
// tenant with its own Stripe connection can still save a card.
func TestPortalCardSetup_NoPlatformKey_UsesTenantConnection(t *testing.T) {
	setup := &byoOnlySetup{}
	connID := uuid.New()
	got := startCardSetup(t, fakeAutopayResolver{setup: setup, connID: &connID})

	if got.Code != http.StatusOK || setup.intents != 1 {
		t.Fatalf("status = %d, intents = %d, want 200 and 1: %s", got.Code, setup.intents, got.Body.String())
	}
	var body struct {
		Data struct {
			PublishableKey string `json:"publishable_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || body.Data.PublishableKey != "pk" {
		t.Fatalf("publishable key = %q (%v), want the connection's", body.Data.PublishableKey, err)
	}
}

func TestPortalCardSetup_NoPlatformKeyNoConnection_Unavailable(t *testing.T) {
	got := startCardSetup(t, fakeAutopayResolver{})
	if got.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", got.Code, got.Body.String())
	}
}
