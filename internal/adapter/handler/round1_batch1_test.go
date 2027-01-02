package handler

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

type mockRazorpayFailedInvoiceRepo struct {
	port.InvoiceRepository
	inv     *domain.Invoice
	updated bool
}

func (m *mockRazorpayFailedInvoiceRepo) GetByIDPublic(_ context.Context, _ uuid.UUID) (*domain.Invoice, error) {
	return m.inv, nil
}

func (m *mockRazorpayFailedInvoiceRepo) Update(_ context.Context, inv *domain.Invoice) error {
	m.updated = true
	m.inv = inv
	return nil
}

func TestHandleRazorpayPaymentFailed_IgnoresNilAndTerminalInvoices(t *testing.T) {
	gin.SetMode(gin.TestMode)
	invID := uuid.New()

	cases := []struct {
		name string
		inv  *domain.Invoice
	}{
		{name: "nil invoice", inv: nil},
		{name: "paid invoice", inv: &domain.Invoice{ID: invID, TenantID: uuid.New(), Status: domain.InvoiceStatusPaid}},
		{name: "void invoice", inv: &domain.Invoice{ID: invID, TenantID: uuid.New(), Status: domain.InvoiceStatusVoid}},
		{name: "uncollectible invoice", inv: &domain.Invoice{ID: invID, TenantID: uuid.New(), Status: domain.InvoiceStatusUncollectible}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &mockRazorpayFailedInvoiceRepo{inv: tc.inv}
			h := &WebhookHandler{logger: slog.Default(), invoiceRepo: repo}
			var ev RazorpayWebhookPayload
			ev.Payload.Payment.Entity.Notes.InvoiceID = invID.String()

			c, w := jsonCtx(http.MethodPost, "/webhooks/razorpay", "")
			h.handleRazorpayPaymentFailed(c, ev)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (ignored)", w.Code)
			}
			if repo.updated {
				t.Fatalf("must not mutate %s (status=%v)", tc.name, repo.inv.Status)
			}
		})
	}
}

func TestBatch1RBAC_NonManagerRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tenantID := uuid.New()
	id := uuid.New().String()

	wh := &WalletHandler{}
	ch := NewCollectionsHandler(nil, nil, nil)
	wmh := &WebhookManagementHandler{}

	tests := []struct {
		name   string
		method string
		path   string
		fn     func(c *gin.Context)
	}{
		{"wallet topup", http.MethodPost, "/v1/wallets/" + id + "/top-up", wh.TopUp},
		{"wallet auto-recharge", http.MethodPatch, "/v1/wallets/" + id + "/auto-recharge", wh.UpdateAutoRecharge},
		{"collections mark-uncollectible", http.MethodPost, "/v1/collections/invoices/" + id + "/mark-uncollectible", ch.MarkUncollectible},
		{"webhook create endpoint", http.MethodPost, "/v1/webhooks/endpoints", wmh.CreateEndpoint},
		{"webhook update status", http.MethodPatch, "/v1/webhooks/endpoints/" + id, wmh.UpdateEndpointStatus},
		{"webhook delete endpoint", http.MethodDelete, "/v1/webhooks/endpoints/" + id, wmh.DeleteEndpoint},
		{"webhook redeliver event", http.MethodPost, "/v1/events/" + id + "/redeliver", wmh.RedeliverEvent},
	}

	for _, tc := range tests {
		for _, role := range []string{"member", "support"} {
			t.Run(tc.name+"/"+role, func(t *testing.T) {
				c, w := jsonCtx(tc.method, tc.path, "{}")
				c.Params = gin.Params{{Key: "id", Value: id}}
				c.Set("tenant_id", tenantID)
				c.Set("user_role", role)
				tc.fn(c)
				if w.Code != http.StatusForbidden {
					t.Fatalf("role=%s status = %d, want 403", role, w.Code)
				}
			})
		}
	}
}
