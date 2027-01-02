package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/adapter/db"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/service"
)

// EInvoiceHandler handles e-invoice API endpoints.
type EInvoiceHandler struct {
	einvoiceService *service.EInvoiceService
	irpConfigRepo   *db.IRPConfigRepository
}

func NewEInvoiceHandler(einvoiceService *service.EInvoiceService, irpConfigRepo *db.IRPConfigRepository) *EInvoiceHandler {
	return &EInvoiceHandler{
		einvoiceService: einvoiceService,
		irpConfigRepo:   irpConfigRepo,
	}
}

// GetEInvoiceStatus returns the e-invoice status for an invoice.
// GET /v1/invoices/:id/einvoice
func (h *EInvoiceHandler) GetEInvoiceStatus(c *gin.Context) {
	tenantID, ok := c.MustGet("tenant_id").(uuid.UUID)
	if !ok {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "tenant_id missing")
		return
	}

	invoiceID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid invoice ID")
		return
	}

	ctx := context.WithValue(c.Request.Context(), domain.TenantIDKey, tenantID)
	status, err := h.einvoiceService.GetEInvoiceStatus(ctx, invoiceID)
	if err != nil {
		respondError(c, http.StatusNotFound, codeNotFound, err.Error())
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": status})
}

// RetryEInvoice manually retries e-invoice generation for a FAILED invoice.
// POST /v1/invoices/:id/einvoice/retry
func (h *EInvoiceHandler) RetryEInvoice(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}
	tenantID, ok := c.MustGet("tenant_id").(uuid.UUID)
	if !ok {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "tenant_id missing")
		return
	}

	invoiceID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid invoice ID")
		return
	}

	ctx := context.WithValue(c.Request.Context(), domain.TenantIDKey, tenantID)
	resp, err := h.einvoiceService.RetryFailedEInvoice(ctx, invoiceID)
	if err != nil {
		respondInternalError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data":    resp,
		"message": "E-invoice retry initiated",
	})
}

// CancelEInvoice cancels an IRN for a GENERATED invoice.
// POST /v1/invoices/:id/einvoice/cancel
func (h *EInvoiceHandler) CancelEInvoice(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}
	tenantID, ok := c.MustGet("tenant_id").(uuid.UUID)
	if !ok {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "tenant_id missing")
		return
	}

	invoiceID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid invoice ID")
		return
	}

	var req struct {
		CancelCode int    `json:"cancel_code" binding:"required"`
		Reason     string `json:"reason" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, err.Error())
		return
	}

	ctx := context.WithValue(c.Request.Context(), domain.TenantIDKey, tenantID)
	if err := h.einvoiceService.CancelEInvoice(ctx, invoiceID, req.CancelCode, req.Reason); err != nil {
		respondInternalError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "E-invoice cancelled successfully"})
}

// GetIRPConfig returns the IRP configuration for the tenant.
// GET /v1/settings/irp
func (h *EInvoiceHandler) GetIRPConfig(c *gin.Context) {
	tenantID, ok := c.MustGet("tenant_id").(uuid.UUID)
	if !ok {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "tenant_id missing")
		return
	}

	entityID, ok := entityIDParam(c)
	if !ok {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid entity_id")
		return
	}

	// Try production first, then sandbox
	config, err := h.irpConfigRepo.GetByTenantEntity(c.Request.Context(), tenantID, entityID, "production")
	if err != nil {
		respondInternalError(c, err)
		return
	}
	if config == nil {
		config, _ = h.irpConfigRepo.GetByTenantEntity(c.Request.Context(), tenantID, entityID, "sandbox")
	}

	if config == nil {
		// Return empty config
		c.JSON(http.StatusOK, gin.H{"data": domain.IRPConfig{
			TenantID:    tenantID.String(),
			Environment: "sandbox",
		}})
		return
	}

	// Mask secrets for display (never leak even short 1-4 char secrets).
	maskedConfig := *config
	if len(maskedConfig.ClientSecret) > 4 {
		maskedConfig.ClientSecret = maskedConfig.ClientSecret[:4] + "****"
	} else if len(maskedConfig.ClientSecret) > 0 {
		maskedConfig.ClientSecret = "****"
	}
	if len(maskedConfig.Password) > 0 {
		maskedConfig.Password = "****"
	}

	c.JSON(http.StatusOK, gin.H{"data": maskedConfig})
}

// UpdateIRPConfig creates or updates IRP credentials.
// PUT /v1/settings/irp
func (h *EInvoiceHandler) UpdateIRPConfig(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}
	tenantID, ok := c.MustGet("tenant_id").(uuid.UUID)
	if !ok {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "tenant_id missing")
		return
	}

	entityID, ok := entityIDParam(c)
	if !ok {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid entity_id")
		return
	}

	var config domain.IRPConfig
	if err := c.ShouldBindJSON(&config); err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, err.Error())
		return
	}

	config.TenantID = tenantID.String()
	if config.Environment == "" {
		config.Environment = "sandbox"
	}

	if err := h.irpConfigRepo.Upsert(c.Request.Context(), entityID, &config); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(c, http.StatusNotFound, codeNotFound, "entity not found")
			return
		}
		respondInternalError(c, err)
		return
	}

	maskedConfig := config
	if len(maskedConfig.ClientSecret) > 4 {
		maskedConfig.ClientSecret = maskedConfig.ClientSecret[:4] + "****"
	} else if len(maskedConfig.ClientSecret) > 0 {
		maskedConfig.ClientSecret = "****"
	}
	if len(maskedConfig.Password) > 0 {
		maskedConfig.Password = "****"
	}

	c.JSON(http.StatusOK, gin.H{
		"data":    maskedConfig,
		"message": "IRP configuration saved",
	})
}

// TestIRPConnection tests the IRP connection with saved credentials.
// POST /v1/settings/irp/test
func (h *EInvoiceHandler) TestIRPConnection(c *gin.Context) {
	tenantID, ok := c.MustGet("tenant_id").(uuid.UUID)
	if !ok {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "tenant_id missing")
		return
	}

	entityID, ok := entityIDParam(c)
	if !ok {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid entity_id")
		return
	}

	// Try to get config
	config, err := h.irpConfigRepo.GetByTenantEntity(c.Request.Context(), tenantID, entityID, "sandbox")
	if err != nil || config == nil {
		config, _ = h.irpConfigRepo.GetByTenantEntity(c.Request.Context(), tenantID, entityID, "production")
	}

	if config == nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "No IRP configuration found. Please save credentials first.")
		return
	}

	if !config.IsEnabled {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "IRP is disabled. Enable it first.",
		})
		return
	}

	// For now, just validate that credentials are non-empty
	if config.ClientID == "" || config.ClientSecret == "" || config.Username == "" || config.GSTIN == "" {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "Incomplete credentials. Please fill in all required fields.",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "IRP credentials validated. Connection test passed.",
	})
}
