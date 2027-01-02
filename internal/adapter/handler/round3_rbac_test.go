package handler

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestRound3RBAC_NonManagerRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tenantID := uuid.New()
	id := uuid.New().String()

	th := &TenantHandler{}
	eh := &EntityHandler{}
	gh := &GSTHandler{}
	eih := &EInvoiceHandler{}
	euh := &EUConfigHandler{}
	usth := &USTaxConfigHandler{}
	oh := &OrganizationHandler{}

	tests := []struct {
		name   string
		method string
		path   string
		fn     func(c *gin.Context)
	}{
		{"tenant update account", http.MethodPut, "/v1/account", th.UpdateAccount},
		{"entity create", http.MethodPost, "/v1/entities", eh.CreateEntity},
		{"entity update", http.MethodPut, "/v1/entities/" + id, eh.UpdateEntity},
		{"entity delete", http.MethodDelete, "/v1/entities/" + id, eh.DeleteEntity},
		{"gst update", http.MethodPut, "/v1/settings/gst", gh.UpdateConfig},
		{"einvoice retry", http.MethodPost, "/v1/invoices/" + id + "/einvoice/retry", eih.RetryEInvoice},
		{"einvoice cancel", http.MethodPost, "/v1/invoices/" + id + "/einvoice/cancel", eih.CancelEInvoice},
		{"irp update", http.MethodPut, "/v1/settings/irp", eih.UpdateIRPConfig},
		{"eu einvoice update", http.MethodPut, "/v1/settings/eu-einvoice", euh.UpdateEUConfig},
		{"us tax update", http.MethodPut, "/v1/settings/tax/us", usth.UpdateUSTaxConfig},
		{"org create", http.MethodPost, "/v1/organizations", oh.CreateOrganization},
		{"org add tenant", http.MethodPost, "/v1/organizations/" + id + "/tenants", oh.AddTenant},
		{"org update", http.MethodPut, "/v1/organizations/" + id, oh.UpdateOrganization},
		{"org delete", http.MethodDelete, "/v1/organizations/" + id, oh.DeleteOrganization},
		{"org remove tenant", http.MethodDelete, "/v1/organizations/" + id + "/tenants/" + id, oh.RemoveTenant},
	}

	for _, tc := range tests {
		for _, role := range []string{"member", "support"} {
			t.Run(tc.name+"/"+role, func(t *testing.T) {
				c, w := jsonCtx(tc.method, tc.path, "{}")
				c.Params = gin.Params{{Key: "id", Value: id}, {Key: "tenant_id", Value: id}}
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
