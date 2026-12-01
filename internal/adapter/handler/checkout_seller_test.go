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
)

type sellerTenants struct{ name string }

func (s sellerTenants) GetByID(_ context.Context, id uuid.UUID) (*domain.Tenant, error) {
	return &domain.Tenant{ID: id, Name: s.name}, nil
}

type sellerBranding struct{ b *domain.TenantInvoiceBranding }

func (s sellerBranding) GetByTenantID(context.Context, uuid.UUID) (*domain.TenantInvoiceBranding, error) {
	return s.b, nil
}

func showCheckoutSeller(t *testing.T, branding *domain.TenantInvoiceBranding) (name, logo string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	inv := &domain.Invoice{ID: uuid.New(), TenantID: uuid.New(), Status: domain.InvoiceStatusOpen, Currency: "USD", Total: 4900}
	h := NewCheckoutHandler(&checkoutInvoiceRepo{inv: inv}, &orderRecordingGateway{}, nil, nil, "")
	h.SetSeller(sellerTenants{name: "Acme Workspace"}, sellerBranding{b: branding})
	r := gin.New()
	r.GET("/checkout/:id", h.ShowCheckout)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/checkout/"+inv.ID.String(), nil))
	var body struct {
		Data struct {
			SellerName string `json:"seller_name"`
			SellerLogo string `json:"seller_logo"`
		} `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	return body.Data.SellerName, body.Data.SellerLogo
}

func TestShowCheckout_NamesSellerFromBranding(t *testing.T) {
	name, logo := showCheckoutSeller(t, &domain.TenantInvoiceBranding{CompanyName: "Acme Inc", LogoDataURL: "data:image/png;base64,AA=="})
	if name != "Acme Inc" || logo != "data:image/png;base64,AA==" {
		t.Errorf("seller = %q, %q, want the branding name and logo", name, logo)
	}
}

func TestShowCheckout_FallsBackToWorkspaceName(t *testing.T) {
	if name, logo := showCheckoutSeller(t, nil); name != "Acme Workspace" || logo != "" {
		t.Errorf("seller = %q, %q, want the workspace name and no logo", name, logo)
	}
}
