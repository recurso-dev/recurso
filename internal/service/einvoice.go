package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/adapter/db"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

// EInvoiceService handles e-invoice generation, retry, and cancellation.
type EInvoiceService struct {
	gspAdapter    port.GSPAdapter
	invoiceRepo   port.InvoiceRepository
	customerRepo  port.CustomerRepository
	irpConfigRepo *db.IRPConfigRepository
	gstConfigRepo *db.GSTConfigRepository
	logger        *slog.Logger
}

func NewEInvoiceService(
	gspAdapter port.GSPAdapter,
	invoiceRepo port.InvoiceRepository,
	customerRepo port.CustomerRepository,
	irpConfigRepo *db.IRPConfigRepository,
	gstConfigRepo *db.GSTConfigRepository,
) *EInvoiceService {
	return &EInvoiceService{
		gspAdapter:    gspAdapter,
		invoiceRepo:   invoiceRepo,
		customerRepo:  customerRepo,
		irpConfigRepo: irpConfigRepo,
		gstConfigRepo: gstConfigRepo,
		logger:        slog.Default().With("service", "einvoice"),
	}
}

// GenerateEInvoice checks eligibility and generates an e-invoice for the given invoice.
// Returns nil response if the invoice is not eligible for e-invoicing.
func (s *EInvoiceService) GenerateEInvoice(ctx context.Context, invoice *domain.Invoice) (*port.EInvoiceResponse, error) {
	// Callers include the background retry worker, whose context carries no
	// tenant — inject the invoice's own so the tenant-scoped customer read
	// works for every caller (tenant-context bug class).
	ctx = context.WithValue(ctx, domain.TenantIDKey, invoice.TenantID)

	// Idempotency: if this invoice already carries an IRN, it was issued at NIC —
	// do not call GenerateIRN again. Re-calling would return "Duplicate IRN",
	// which the error path below would wrongly record as a fresh FAILURE, leaving
	// the invoice stuck FAILED while a valid IRN exists (ENG-146).
	if invoice.IRN != "" {
		invoice.EInvoiceStatus = "GENERATED"
		invoice.EInvoiceErrorMessage = ""
		invoice.EInvoiceNextRetryAt = nil
		return &port.EInvoiceResponse{
			IRN:          invoice.IRN,
			AckNo:        invoice.AckNo,
			AckDate:      invoice.AckDate,
			SignedQRCode: invoice.SignedQRCode,
			Status:       "GENERATED",
		}, nil
	}

	// Fetch customer
	customer, err := s.customerRepo.GetByID(ctx, invoice.CustomerID)
	if err != nil {
		return nil, fmt.Errorf("failed to get customer: %w", err)
	}
	if customer == nil {
		return nil, fmt.Errorf("customer not found: %s", invoice.CustomerID)
	}

	// Check eligibility
	if !s.isEligible(customer) {
		invoice.EInvoiceStatus = "NA"
		return nil, nil
	}

	// Strict per-entity identity (Multi-Entity Books Inc 3b): a non-primary
	// entity must have its OWN GST registration to be e-invoiced — its IRN must
	// carry its own GSTIN, never the tenant default's. If it hasn't registered
	// one, skip (NA) and log for admin follow-up rather than mis-file under
	// another entity's GSTIN. The primary entity (nil) keeps using the tenant
	// default, so single-entity tenants are unaffected.
	if invoice.EntityID != nil && s.gstConfigRepo != nil {
		cfg, err := s.gstConfigRepo.GetByTenantEntity(ctx, invoice.TenantID, invoice.EntityID)
		if err != nil {
			return nil, fmt.Errorf("resolve entity GST config: %w", err)
		}
		if cfg == nil || cfg.GSTIN == "" {
			s.logger.WarnContext(ctx, "e-invoice skipped: issuing entity has no GST registration",
				"invoice_id", invoice.ID, "entity_id", *invoice.EntityID)
			invoice.EInvoiceStatus = "NA"
			return nil, nil
		}
	}

	// Build the e-invoice request
	req, err := s.buildRequest(ctx, invoice, customer)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to build e-invoice request", "error", err, "invoice_id", invoice.ID)
		invoice.EInvoiceStatus = "FAILED"
		invoice.EInvoiceErrorMessage = fmt.Sprintf("build request failed: %v", err)
		// UTC: the claim query reads e_invoice_next_retry_at in UTC, and the
		// column is timezone-naive, so the write must be UTC too (see the retry
		// worker) — a local-time write skews the due comparison by the UTC offset.
		now := time.Now().UTC().Add(5 * time.Minute)
		invoice.EInvoiceNextRetryAt = &now
		return nil, err
	}

	// Call GSP adapter
	resp, err := s.gspAdapter.GenerateIRNFull(ctx, req)
	if err != nil {
		s.logger.ErrorContext(ctx, "e-invoice generation failed", "error", err, "invoice_id", invoice.ID)
		invoice.EInvoiceStatus = "FAILED"
		invoice.EInvoiceErrorMessage = err.Error()
		// Schedule first retry
		now := time.Now().UTC().Add(5 * time.Minute)
		invoice.EInvoiceNextRetryAt = &now
		if resp != nil {
			invoice.EInvoiceErrorMessage = resp.ErrorMessage
		}
		return resp, err
	}

	// Update invoice with IRN data
	invoice.IRN = resp.IRN
	invoice.AckNo = resp.AckNo
	invoice.AckDate = resp.AckDate
	invoice.SignedQRCode = resp.SignedQRCode
	invoice.EInvoiceStatus = "GENERATED"
	invoice.EInvoiceErrorMessage = ""
	invoice.EInvoiceNextRetryAt = nil

	return resp, nil
}

// RetryFailedEInvoice retries e-invoice generation for a FAILED invoice.
func (s *EInvoiceService) RetryFailedEInvoice(ctx context.Context, invoiceID uuid.UUID) (*port.EInvoiceResponse, error) {
	invoice, err := s.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get invoice: %w", err)
	}
	if invoice == nil {
		return nil, fmt.Errorf("invoice not found: %s", invoiceID)
	}

	if invoice.EInvoiceStatus != "FAILED" {
		return nil, fmt.Errorf("invoice e-invoice status is %s, expected FAILED", invoice.EInvoiceStatus)
	}

	// Reset retry tracking for manual retry
	invoice.EInvoiceRetryCount++

	resp, err := s.GenerateEInvoice(ctx, invoice)
	if err != nil {
		// Update invoice with error state
		if updateErr := s.invoiceRepo.Update(ctx, invoice); updateErr != nil {
			s.logger.ErrorContext(ctx, "failed to update invoice after retry failure", "error", updateErr, "invoice_id", invoiceID)
		}
		return resp, err
	}

	// Success — persist
	if updateErr := s.invoiceRepo.Update(ctx, invoice); updateErr != nil {
		s.logger.ErrorContext(ctx, "failed to update invoice after retry success", "error", updateErr, "invoice_id", invoiceID)
		return resp, updateErr
	}

	return resp, nil
}

// CancelEInvoice cancels an IRN within the 24-hour window.
func (s *EInvoiceService) CancelEInvoice(ctx context.Context, invoiceID uuid.UUID, cancelCode int, reason string) error {
	invoice, err := s.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return fmt.Errorf("failed to get invoice: %w", err)
	}
	if invoice == nil {
		return fmt.Errorf("invoice not found: %s", invoiceID)
	}

	if invoice.EInvoiceStatus != "GENERATED" {
		return fmt.Errorf("cannot cancel e-invoice with status %s", invoice.EInvoiceStatus)
	}

	if invoice.IRN == "" {
		return fmt.Errorf("invoice has no IRN to cancel")
	}

	// Validate cancel code (1-4)
	if cancelCode < 1 || cancelCode > 4 {
		return fmt.Errorf("invalid cancel code %d, must be 1-4", cancelCode)
	}

	// Check 24-hour cancellation window using NIC AckDate when parseable,
	// falling back to invoice creation time.
	refTime := invoice.CreatedAt
	if invoice.AckDate != "" {
		for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "02/01/2006 15:04:05", "02-01-2006 15:04:05"} {
			if parsed, perr := time.Parse(layout, invoice.AckDate); perr == nil {
				refTime = parsed
				break
			}
		}
	}
	if time.Since(refTime) > 24*time.Hour {
		return fmt.Errorf("cancellation window (24 hours) has expired")
	}

	// Call GSP adapter (prefer tenant/entity-scoped cancellation when supported).
	if canceller, ok := s.gspAdapter.(port.IRNCanceller); ok {
		err = canceller.CancelIRNFull(ctx, &port.CancelIRNRequest{
			TenantID:   invoice.TenantID,
			EntityID:   invoice.EntityID,
			IRN:        invoice.IRN,
			CancelCode: cancelCode,
			Reason:     reason,
		})
	} else {
		err = s.gspAdapter.CancelIRN(ctx, invoice.IRN, reason)
	}
	if err != nil {
		return fmt.Errorf("failed to cancel IRN: %w", err)
	}

	// Update invoice
	invoice.EInvoiceStatus = "CANCELLED"
	invoice.EInvoiceErrorMessage = ""
	invoice.EInvoiceNextRetryAt = nil

	if err := s.invoiceRepo.Update(ctx, invoice); err != nil {
		return fmt.Errorf("failed to update invoice after cancellation: %w", err)
	}

	s.logger.InfoContext(ctx, "e-invoice cancelled", "invoice_id", invoiceID, "irn", invoice.IRN, "cancel_code", cancelCode)
	return nil
}

// GetEInvoiceStatus returns the e-invoice status details for an invoice.
func (s *EInvoiceService) GetEInvoiceStatus(ctx context.Context, invoiceID uuid.UUID) (map[string]interface{}, error) {
	invoice, err := s.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get invoice: %w", err)
	}
	if invoice == nil {
		return nil, fmt.Errorf("invoice not found: %s", invoiceID)
	}

	return map[string]interface{}{
		"invoice_id":       invoice.ID,
		"invoice_number":   invoice.InvoiceNumber,
		"e_invoice_status": invoice.EInvoiceStatus,
		"irn":              invoice.IRN,
		"ack_no":           invoice.AckNo,
		"ack_date":         invoice.AckDate,
		"signed_qr_code":   invoice.SignedQRCode,
		"retry_count":      invoice.EInvoiceRetryCount,
		"next_retry_at":    invoice.EInvoiceNextRetryAt,
		"error_message":    invoice.EInvoiceErrorMessage,
	}, nil
}

// isEligible checks whether a customer qualifies for e-invoicing.
func (s *EInvoiceService) isEligible(customer *domain.Customer) bool {
	// Must be India ("IN" / "India" / case-insensitive), B2B (has GSTIN), and business
	return normalizeCountry(customer.BillingAddress.Country) == "IN" &&
		domain.PtrToString(customer.GSTIN) != "" &&
		customer.TaxType == "business"
}

// buildRequest assembles an EInvoiceRequest from invoice and customer data.
func (s *EInvoiceService) buildRequest(ctx context.Context, invoice *domain.Invoice, customer *domain.Customer) (*port.EInvoiceRequest, error) {
	// Fetch tenant GST config for seller details
	var seller port.EInvoiceSeller
	if s.gstConfigRepo != nil {
		// Resolve the seller GSTIN for the invoice's issuing entity (Multi-Entity
		// Books Inc 3b): the primary entity uses the tenant default; a non-primary
		// entity uses its own registration.
		gstConfig, err := s.gstConfigRepo.GetByTenantEntity(ctx, invoice.TenantID, invoice.EntityID)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to get GST config", "error", err, "tenant_id", invoice.TenantID)
		}
		if gstConfig != nil {
			seller = port.EInvoiceSeller{
				GSTIN:     gstConfig.GSTIN,
				LegalName: gstConfig.LegalName,
				TradeName: gstConfig.TradeName,
				Address:   gstConfig.Address,
				// NIC requires the numeric GST state code; normalize in case the
				// config stored an abbreviation or full name.
				StateCode: normalizeINStateNumeric(gstConfig.StateCode),
			}
		}
	}

	// Build buyer from customer
	buyerStateCode := ""
	if customer.GSTIN != nil && len(*customer.GSTIN) >= 2 {
		buyerStateCode = (*customer.GSTIN)[:2]
	}
	if customer.PlaceOfSupply != nil {
		buyerStateCode = *customer.PlaceOfSupply
	}
	// PlaceOfSupply is commonly stored as a two-letter abbreviation ("TN") or a
	// full name, but the NIC INV-01 schema requires the numeric state code
	// ("33") for both Stcd and Pos — send that, not the raw value.
	buyerStateCode = normalizeINStateNumeric(buyerStateCode)

	buyer := port.EInvoiceBuyer{
		GSTIN:     domain.PtrToString(customer.GSTIN),
		LegalName: domain.PtrToString(customer.Name),
		Address:   customer.BillingAddress.Line1,
		Location:  customer.BillingAddress.City,
		PinCode:   customer.BillingAddress.Zip,
		StateCode: buyerStateCode,
		Place:     buyerStateCode,
	}

	// Build the item list from the invoice's real line items when present, so a
	// mixed-line invoice is reported to the IRP as its actual lines (each with
	// its own HSN and GST breakdown). Legacy invoices with no line items fall
	// back to a single synthetic line derived from the invoice totals.
	items := buildEInvoiceItems(invoice)

	return &port.EInvoiceRequest{
		Invoice: invoice,
		Seller:  seller,
		Buyer:   buyer,
		Items:   items,
	}, nil
}

// buildEInvoiceItems maps an invoice's persisted line items to e-invoice items.
// Each line carries its own HSN and per-line GST, so the IRP ItemList reflects
// the real invoice. When the invoice has no line items (legacy, pre-itemization)
// it falls back to a single synthetic line from the invoice totals — preserving
// the historical behaviour for those invoices.
func buildEInvoiceItems(invoice *domain.Invoice) []port.EInvoiceItem {
	if len(invoice.LineItems) > 0 {
		items := make([]port.EInvoiceItem, 0, len(invoice.LineItems))
		for i, li := range invoice.LineItems {
			hsn := li.HSNCode
			if hsn == "" {
				hsn = domain.DefaultSACCode
			}
			qty := float64(li.Quantity)
			if qty <= 0 {
				qty = 1
			}
			taxable := li.TaxableAmount
			if taxable == 0 {
				taxable = li.Amount // legacy lines wrote no taxable base
			}
			items = append(items, port.EInvoiceItem{
				SlNo:          i + 1,
				Description:   li.Description,
				HSNCode:       hsn,
				Quantity:      qty,
				Unit:          "NOS",
				UnitPrice:     li.UnitAmount,
				TotalAmount:   li.Amount,
				TaxableAmount: taxable,
				TaxRate:       li.TaxRate,
				IGSTAmount:    li.IGSTAmount,
				CGSTAmount:    li.CGSTAmount,
				SGSTAmount:    li.SGSTAmount,
			})
		}
		return items
	}

	// Legacy fallback: single synthetic line from the invoice totals.
	hsnCode := invoice.HSNCode
	if hsnCode == "" {
		hsnCode = domain.DefaultSACCode
	}
	return []port.EInvoiceItem{
		{
			SlNo:          1,
			Description:   "SaaS Subscription",
			HSNCode:       hsnCode,
			Quantity:      1,
			Unit:          "NOS",
			UnitPrice:     invoice.Subtotal,
			TotalAmount:   invoice.Subtotal,
			TaxableAmount: invoice.Subtotal,
			TaxRate:       domain.DefaultGSTRate,
			IGSTAmount:    invoice.IGSTAmount,
			CGSTAmount:    invoice.CGSTAmount,
			SGSTAmount:    invoice.SGSTAmount,
		},
	}
}
