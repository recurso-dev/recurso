package service

import (
	"context"
	"testing"
	"time"

	"github.com/recurso-dev/recurso/internal/core/domain"
)

func TestExtractFeatures_VoidInvoiceNotCountedAsFailure(t *testing.T) {
	now := time.Now()
	customer := &domain.Customer{CreatedAt: now.Add(-120 * 24 * time.Hour)}
	invoices := []*domain.Invoice{
		{Status: domain.InvoiceStatusVoid, CreatedAt: now.Add(-10 * 24 * time.Hour)},
		{Status: domain.InvoiceStatusPastDue, CreatedAt: now.Add(-10 * 24 * time.Hour)},
		{Status: domain.InvoiceStatusUncollectible, CreatedAt: now.Add(-20 * 24 * time.Hour)},
		{Status: domain.InvoiceStatusPaid, CreatedAt: now.Add(-30 * 24 * time.Hour)},
	}

	features := ExtractFeatures(context.Background(), customer, invoices, nil, nil)
	if features.FailedInvoices90d != 2 {
		t.Fatalf("FailedInvoices90d = %d, want 2 (void must not count as failure)", features.FailedInvoices90d)
	}
	if features.PaymentFailureRate != 0.5 {
		t.Fatalf("PaymentFailureRate = %v, want 0.5", features.PaymentFailureRate)
	}
}
