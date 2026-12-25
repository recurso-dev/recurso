package service

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

type qtMockQuoteRepo struct {
	port.QuoteRepository
	quote   *domain.Quote
	updated *domain.Quote
	deleted bool
}

func (m *qtMockQuoteRepo) GetByID(ctx context.Context, id, tenantID uuid.UUID) (*domain.Quote, error) {
	if m.quote == nil || m.quote.ID != id || m.quote.TenantID != tenantID {
		return nil, sql.ErrNoRows
	}
	return m.quote, nil
}

func (m *qtMockQuoteRepo) Delete(ctx context.Context, id, tenantID uuid.UUID) error {
	if m.quote == nil || m.quote.ID != id || m.quote.TenantID != tenantID {
		return sql.ErrNoRows
	}
	m.deleted = true
	return nil
}

func (m *qtMockQuoteRepo) Update(ctx context.Context, q *domain.Quote) error {
	m.updated = q
	return nil
}

func (m *qtMockQuoteRepo) ClaimForConversion(_ context.Context, id, tenantID, invoiceID uuid.UUID) (bool, error) {
	if m.quote == nil || m.quote.ID != id || m.quote.TenantID != tenantID {
		return false, sql.ErrNoRows
	}
	if m.quote.Status != domain.QuoteStatusAccepted || m.quote.InvoiceID != nil {
		return false, nil // lost the claim — already converting/converted
	}
	m.quote.InvoiceID = &invoiceID
	return true, nil
}

func (m *qtMockQuoteRepo) ReleaseConversion(_ context.Context, id, tenantID uuid.UUID) error {
	if m.quote != nil && m.quote.ID == id && m.quote.TenantID == tenantID {
		m.quote.InvoiceID = nil
	}
	return nil
}

type qtMockInvoiceRepo struct {
	port.InvoiceRepository
	created *domain.Invoice
}

func (m *qtMockInvoiceRepo) Create(ctx context.Context, inv *domain.Invoice) error {
	m.created = inv
	return nil
}

// qtMockLedger records the invoices posted to the ledger on conversion.
type qtMockLedger struct {
	posted []*domain.Invoice
}

func (m *qtMockLedger) RecordInvoice(_ context.Context, inv *domain.Invoice) error {
	m.posted = append(m.posted, inv)
	return nil
}

// TestQuoteConvertToInvoice_PostsLedgerLeg proves the converted invoice gets its
// double-entry Code-1 leg (AR → Revenue). Before the fix, ConvertToInvoice only
// called invoiceRepo.Create — no ledger poster wired — so the invoice existed
// with no originating AR/Revenue leg; its later payment then posted a cash leg
// (CR AR) with no matching debit, driving AR negative and never recognizing the
// sale. Every other invoice-creating flow posts this leg via RecordInvoice.
func TestQuoteConvertToInvoice_PostsLedgerLeg(t *testing.T) {
	quote := &domain.Quote{
		ID:          uuid.New(),
		TenantID:    uuid.New(),
		CustomerID:  uuid.New(),
		QuoteNumber: "Q-2",
		Status:      domain.QuoteStatusAccepted,
		Subtotal:    1000000,
		TaxAmount:   180000,
		Total:       1180000,
		Currency:    "INR",
	}
	qr := &qtMockQuoteRepo{quote: quote}
	ir := &qtMockInvoiceRepo{}
	led := &qtMockLedger{}
	svc := NewQuoteService(qr, ir)
	svc.SetLedgerPoster(led)

	inv, err := svc.ConvertToInvoice(context.Background(), quote.ID, quote.TenantID)
	if err != nil {
		t.Fatalf("ConvertToInvoice: %v", err)
	}
	if len(led.posted) != 1 {
		t.Fatalf("ledger legs posted = %d, want 1 (the converted invoice must post AR→Revenue)", len(led.posted))
	}
	if led.posted[0].ID != inv.ID {
		t.Errorf("posted invoice id = %s, want %s", led.posted[0].ID, inv.ID)
	}
	if led.posted[0].Total != 1180000 {
		t.Errorf("posted invoice Total = %d, want 1180000", led.posted[0].Total)
	}
	// A converted quote is a one-off (no subscription): RecordInvoice recognizes
	// revenue immediately rather than deferring it.
	if led.posted[0].SubscriptionID != nil {
		t.Error("converted invoice must have no subscription (one-off revenue)")
	}
}

// TestQuoteConvertToInvoice_ConvertTwiceRejected proves the ENG-184 fix: once a
// quote is converted (invoice_id stamped by the atomic claim), a second convert
// is refused — one quote can only ever produce one invoice.
func TestQuoteConvertToInvoice_ConvertTwiceRejected(t *testing.T) {
	quote := &domain.Quote{
		ID: uuid.New(), TenantID: uuid.New(), CustomerID: uuid.New(),
		QuoteNumber: "Q-CV", Status: domain.QuoteStatusAccepted, Total: 500000, Currency: "USD",
	}
	qr := &qtMockQuoteRepo{quote: quote}
	svc := NewQuoteService(qr, &qtMockInvoiceRepo{})

	if _, err := svc.ConvertToInvoice(context.Background(), quote.ID, quote.TenantID); err != nil {
		t.Fatalf("first convert: %v", err)
	}
	if _, err := svc.ConvertToInvoice(context.Background(), quote.ID, quote.TenantID); err != ErrCannotConvertQuote {
		t.Fatalf("second convert: err = %v, want ErrCannotConvertQuote", err)
	}
}

// TestQuoteConvertToInvoice_CarriesMoneyFields proves the ENG-144 fix: a
// converted quote's invoice carries the quote's Subtotal/Tax/Total, not $0.
func TestQuoteConvertToInvoice_CarriesMoneyFields(t *testing.T) {
	quote := &domain.Quote{
		ID:          uuid.New(),
		TenantID:    uuid.New(),
		CustomerID:  uuid.New(),
		QuoteNumber: "Q-1",
		Status:      domain.QuoteStatusAccepted, // convertible
		Subtotal:    1000000,
		TaxAmount:   180000,
		Total:       1180000,
		Currency:    "INR",
	}
	qr := &qtMockQuoteRepo{quote: quote}
	ir := &qtMockInvoiceRepo{}
	svc := NewQuoteService(qr, ir)

	if _, err := svc.ConvertToInvoice(context.Background(), quote.ID, quote.TenantID); err != nil {
		t.Fatalf("ConvertToInvoice: %v", err)
	}
	if ir.created == nil {
		t.Fatal("no invoice was created")
	}
	if ir.created.Total != 1180000 {
		t.Errorf("invoice Total = %d, want 1180000 (from the quote, not $0)", ir.created.Total)
	}
	if ir.created.Subtotal != 1000000 {
		t.Errorf("invoice Subtotal = %d, want 1000000", ir.created.Subtotal)
	}
	if ir.created.TaxAmount != 180000 {
		t.Errorf("invoice TaxAmount = %d, want 180000", ir.created.TaxAmount)
	}
}

// TestQuoteConvertToInvoice_CarriesDiscountLine verifies that a quote discount
// becomes an explicit negative invoice line so the itemized lines reconcile
// with Total - TaxAmount.
func TestQuoteConvertToInvoice_CarriesDiscountLine(t *testing.T) {
	quote := &domain.Quote{
		ID:          uuid.New(),
		TenantID:    uuid.New(),
		CustomerID:  uuid.New(),
		QuoteNumber: "Q-DISC",
		Status:      domain.QuoteStatusAccepted,
		LineItems: []domain.LineItem{
			{Description: "Onboarding", Quantity: 1, UnitPrice: 100000, Amount: 100000},
		},
		Subtotal:       100000,
		DiscountAmount: 20000,
		TaxAmount:      10000,
		Total:          90000,
		Currency:       "USD",
	}
	qr := &qtMockQuoteRepo{quote: quote}
	ir := &qtMockInvoiceRepo{}
	svc := NewQuoteService(qr, ir)

	inv, err := svc.ConvertToInvoice(context.Background(), quote.ID, quote.TenantID)
	if err != nil {
		t.Fatalf("ConvertToInvoice: %v", err)
	}
	if len(inv.LineItems) != 2 {
		t.Fatalf("line items = %d, want 2 (item + discount)", len(inv.LineItems))
	}
	var sum int64
	for _, li := range inv.LineItems {
		sum += li.Amount
	}
	if want := inv.Total - inv.TaxAmount; sum != want {
		t.Fatalf("sum(lines) = %d, want Total - TaxAmount = %d", sum, want)
	}
	if inv.LineItems[1].Description != "Discount" || inv.LineItems[1].Amount != -20000 {
		t.Fatalf("discount line = %+v, want Discount -20000", inv.LineItems[1])
	}
}

// TestQuoteConvertToInvoice_ZeroTotalSettlesImmediately ensures a 100%
// discounted quote does not create an open $0 invoice that dunning chases.
func TestQuoteConvertToInvoice_ZeroTotalSettlesImmediately(t *testing.T) {
	quote := &domain.Quote{
		ID:          uuid.New(),
		TenantID:    uuid.New(),
		CustomerID:  uuid.New(),
		QuoteNumber: "Q-FREE",
		Status:      domain.QuoteStatusAccepted,
		LineItems: []domain.LineItem{
			{Description: "Pilot", Quantity: 1, UnitPrice: 50000, Amount: 50000},
		},
		Subtotal:       50000,
		DiscountAmount: 50000,
		TaxAmount:      0,
		Total:          0,
		Currency:       "USD",
	}
	qr := &qtMockQuoteRepo{quote: quote}
	ir := &qtMockInvoiceRepo{}
	svc := NewQuoteService(qr, ir)

	inv, err := svc.ConvertToInvoice(context.Background(), quote.ID, quote.TenantID)
	if err != nil {
		t.Fatalf("ConvertToInvoice: %v", err)
	}
	if inv.Status != domain.InvoiceStatusPaid {
		t.Fatalf("zero-total invoice status = %s, want paid", inv.Status)
	}
}

// TestQuote_TenantIsolation proves ENG-160: none of the quote read/mutate paths
// touch a quote belonging to another tenant. A wrong tenant_id resolves to
// "not found" (sql.ErrNoRows) at every entry point, and no invoice/delete/update
// side effect fires.
// TestQuote_RejectsNegativeAmounts proves the ENG-180 guard: negative
// quantities/prices/tax/discount and a discount exceeding subtotal+tax are
// rejected, so a quote (and the invoice it converts to) can't have a negative
// total.
func TestQuote_RejectsNegativeAmounts(t *testing.T) {
	owner := uuid.New()
	quote := &domain.Quote{ID: uuid.New(), TenantID: owner, Status: domain.QuoteStatusDraft, Currency: "USD"}
	qr := &qtMockQuoteRepo{quote: quote}
	svc := NewQuoteService(qr, &qtMockInvoiceRepo{})

	bad := []domain.CreateQuoteRequest{
		{LineItems: []domain.LineItem{{Quantity: -1, UnitPrice: 100}}},
		{LineItems: []domain.LineItem{{Quantity: 1, UnitPrice: -100}}},
		{LineItems: []domain.LineItem{{Quantity: 1, UnitPrice: 100}}, TaxAmount: -5},
		{LineItems: []domain.LineItem{{Quantity: 1, UnitPrice: 100}}, DiscountAmount: 500}, // discount > subtotal+tax
	}
	for i, req := range bad {
		if _, err := svc.UpdateQuote(context.Background(), quote.ID, owner, req); err != ErrInvalidQuoteAmount {
			t.Errorf("case %d: err = %v, want ErrInvalidQuoteAmount", i, err)
		}
	}
	if qr.updated != nil {
		t.Error("an invalid quote must not be persisted")
	}
}

func TestQuote_TenantIsolation(t *testing.T) {
	owner := uuid.New()
	quote := &domain.Quote{
		ID:          uuid.New(),
		TenantID:    owner,
		CustomerID:  uuid.New(),
		QuoteNumber: "Q-ISO-1",
		Status:      domain.QuoteStatusSent, // accept/decline eligible
		Total:       500000,
		Currency:    "USD",
	}
	attacker := uuid.New()

	newSvc := func() (*QuoteService, *qtMockQuoteRepo, *qtMockInvoiceRepo) {
		qr := &qtMockQuoteRepo{quote: quote}
		ir := &qtMockInvoiceRepo{}
		return NewQuoteService(qr, ir), qr, ir
	}

	t.Run("GetQuote", func(t *testing.T) {
		svc, _, _ := newSvc()
		if _, err := svc.GetQuote(context.Background(), quote.ID, attacker); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant GetQuote: want sql.ErrNoRows, got %v", err)
		}
	})

	t.Run("UpdateQuote", func(t *testing.T) {
		svc, qr, _ := newSvc()
		if _, err := svc.UpdateQuote(context.Background(), quote.ID, attacker, domain.CreateQuoteRequest{}); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant UpdateQuote: want sql.ErrNoRows, got %v", err)
		}
		if qr.updated != nil {
			t.Error("cross-tenant UpdateQuote must not persist changes")
		}
	})

	t.Run("SendQuote", func(t *testing.T) {
		svc, qr, _ := newSvc()
		if _, err := svc.SendQuote(context.Background(), quote.ID, attacker); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant SendQuote: want sql.ErrNoRows, got %v", err)
		}
		if qr.updated != nil {
			t.Error("cross-tenant SendQuote must not persist changes")
		}
	})

	t.Run("AcceptQuote", func(t *testing.T) {
		svc, qr, _ := newSvc()
		if _, err := svc.AcceptQuote(context.Background(), quote.ID, attacker); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant AcceptQuote: want sql.ErrNoRows, got %v", err)
		}
		if qr.updated != nil {
			t.Error("cross-tenant AcceptQuote must not persist changes")
		}
	})

	t.Run("DeclineQuote", func(t *testing.T) {
		svc, qr, _ := newSvc()
		if _, err := svc.DeclineQuote(context.Background(), quote.ID, attacker); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant DeclineQuote: want sql.ErrNoRows, got %v", err)
		}
		if qr.updated != nil {
			t.Error("cross-tenant DeclineQuote must not persist changes")
		}
	})

	t.Run("ConvertToInvoice", func(t *testing.T) {
		svc, _, ir := newSvc()
		if _, err := svc.ConvertToInvoice(context.Background(), quote.ID, attacker); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant ConvertToInvoice: want sql.ErrNoRows, got %v", err)
		}
		if ir.created != nil {
			t.Error("cross-tenant ConvertToInvoice must not create an invoice")
		}
	})

	t.Run("DeleteQuote", func(t *testing.T) {
		draft := *quote
		draft.Status = domain.QuoteStatusDraft // editable → passes the IsEditable gate
		qr := &qtMockQuoteRepo{quote: &draft}
		svc := NewQuoteService(qr, &qtMockInvoiceRepo{})
		if err := svc.DeleteQuote(context.Background(), draft.ID, attacker); err != sql.ErrNoRows {
			t.Fatalf("cross-tenant DeleteQuote: want sql.ErrNoRows, got %v", err)
		}
		if qr.deleted {
			t.Error("cross-tenant DeleteQuote must not delete the quote")
		}
	})

	t.Run("OwnerStillWorks", func(t *testing.T) {
		svc, _, _ := newSvc()
		if _, err := svc.GetQuote(context.Background(), quote.ID, owner); err != nil {
			t.Fatalf("owner GetQuote should succeed, got %v", err)
		}
	})
}
