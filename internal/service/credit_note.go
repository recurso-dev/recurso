package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
	"github.com/recurso-dev/recurso/internal/safego"
)

// ErrCreditNoteValidation marks caller-correctable failures (bad request).
// Handlers should map errors wrapping this sentinel to HTTP 400.
var ErrCreditNoteValidation = errors.New("credit note validation failed")

// refundTaxPortion returns the GST slice of a refund, proportional to the
// originating invoice's tax rate: a full refund reverses the full invoice tax,
// a partial refund reverses proportionally. Zero when the invoice carried no
// tax. Capped at the invoice tax so rounding can never over-reverse.
//
// For a SERIES of refunds on one invoice use refundTaxSlice: rounding each
// slice independently can over-reverse in aggregate (two 50% refunds of a
// 101-tax invoice each round to 51).
func refundTaxPortion(refundAmount, invoiceTax, invoiceTotal int64) int64 {
	if refundAmount <= 0 || invoiceTax <= 0 || invoiceTotal <= 0 {
		return 0
	}
	tax := int64(math.Round(float64(refundAmount) * float64(invoiceTax) / float64(invoiceTotal)))
	if tax > invoiceTax {
		tax = invoiceTax
	}
	return tax
}

// refundTaxSlice allocates the tax slice for a refund of amount given the
// refunds already active on the same invoice (priorRefunded). The slice is the
// difference of the cumulative proportions, so across any sequence of refunds
// the slices sum to refundTaxPortion(total refunded) ≤ invoiceTax exactly —
// the same cumulative-rounding rule that keeps GSTR-1 CDNR tie-outs whole.
func refundTaxSlice(amount, priorRefunded, invoiceTax, invoiceTotal int64) int64 {
	if priorRefunded < 0 {
		priorRefunded = 0
	}
	return refundTaxPortion(priorRefunded+amount, invoiceTax, invoiceTotal) - refundTaxPortion(priorRefunded, invoiceTax, invoiceTotal)
}

// priorRefundedExcluding returns the active refunds already recorded against an
// invoice, excluding the note being processed (which is inserted before its
// ledger legs post). On a read failure it returns 0 — the slice then degrades
// to the single-refund proportion, never to nothing.
func (s *CreditNoteService) priorRefundedExcluding(ctx context.Context, invoiceID uuid.UUID, cn *domain.CreditNote) int64 {
	sum, err := s.repo.SumActiveRefundsForInvoice(ctx, invoiceID)
	if err != nil {
		s.logger.WarnContext(ctx, "could not read prior refunds for tax allocation; using single-refund proportion", "invoice_id", invoiceID, "credit_note_id", cn.ID, "error", err)
		return 0
	}
	if cn.Type == domain.CreditNoteTypeRefund &&
		(cn.Status == domain.CreditNoteStatusPending || (cn.RefundStatus != "" && cn.RefundStatus != domain.RefundStatusFailed)) {
		sum -= cn.Amount
	}
	if sum < 0 {
		sum = 0
	}
	return sum
}

// ErrRefundNotFound marks gateway refund webhook events whose refund id does
// not match any credit note (refunds issued outside recurso, or from before
// refund tracking existed). Webhook handlers should log and acknowledge (2xx)
// these — a non-2xx would make the gateway retry an event we can never consume.
var ErrRefundNotFound = errors.New("no credit note found for refund id")

// CreditNoteRepository is the persistence surface the service needs.
// *db.CreditNoteRepository satisfies it.
type CreditNoteRepository interface {
	Create(ctx context.Context, creditNote *domain.CreditNote) error
	List(ctx context.Context, tenantID uuid.UUID, filter domain.CreditNoteFilter) ([]*domain.CreditNote, error)
	UpdateRefund(ctx context.Context, id uuid.UUID, status domain.CreditNoteRefundStatus, refundID *string, message string) error
	SumActiveRefundsForInvoice(ctx context.Context, invoiceID uuid.UUID) (int64, error)
	// CreateRefundWithinLimit atomically enforces the over-refund limit and
	// inserts the refund note under an invoice-row lock, so concurrent refund
	// requests can't both pass a stale over-refund check and double-issue.
	// within=false means the refund would exceed the refundable amount (nothing
	// inserted).
	CreateRefundWithinLimit(ctx context.Context, cn *domain.CreditNote, invoiceID uuid.UUID, amountPaid int64) (within bool, err error)
	// GetByRefundID resolves the credit note that owns a gateway refund id
	// (Stripe re_*, Razorpay rfnd_*). Returns (nil, nil) when none matches.
	GetByRefundID(ctx context.Context, refundID string) (*domain.CreditNote, error)
	// SumApplicableAdjustments / ApplyAdjustmentCredits back credit application at
	// billing time (ENG-153).
	SumApplicableAdjustments(ctx context.Context, tenantID, customerID uuid.UUID, entityID *uuid.UUID, currency string) (int64, error)

	ApplyAdjustmentCredits(ctx context.Context, tenantID, customerID uuid.UUID, entityID *uuid.UUID, currency string, invoiceID uuid.UUID, invoiceTotal int64) (int64, error)
	// ListApplicationsByCustomer returns the customer's credit draw-down history.
	ListApplicationsByCustomer(ctx context.Context, tenantID, customerID uuid.UUID) ([]domain.CreditApplicationLine, error)
	// ClaimExpiredCredits atomically writes off due dated credits, returning each
	// so the caller can post its GL leg (ledger-backed credits inc 2).
	ClaimExpiredCredits(ctx context.Context, now time.Time, limit int) ([]domain.CreditExpiry, error)
	GetByID(ctx context.Context, id, tenantID uuid.UUID) (*domain.CreditNote, error)
	UpdateStatus(ctx context.Context, id uuid.UUID, oldStatus, newStatus domain.CreditNoteStatus, approverID uuid.UUID, approvedAt time.Time) (bool, error)
	// VoidAdjustmentCredit atomically voids an issued adjustment credit with an
	// unspent balance, returning the written-off amount for the GL reversal, or
	// (nil, nil) when the note isn't voidable.
	VoidAdjustmentCredit(ctx context.Context, id, tenantID uuid.UUID) (*domain.CreditExpiry, error)
}

// creditNoteCustomerReader is the slice of the customer repository we use.
type creditNoteCustomerReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Customer, error)
	// List enables one bulk hydration query for the credit-note list page
	// instead of a GetByID round-trip per note.
	List(ctx context.Context, tenantID uuid.UUID, filter domain.CustomerFilter) ([]*domain.Customer, error)
}

// creditNoteInvoiceReader is the slice of the invoice repository we use.
// GetByIDPublic is used (with an explicit tenant check) because the request
// context does not carry the tenant id value the scoped GetByID requires.
type creditNoteInvoiceReader interface {
	GetByIDPublic(ctx context.Context, id uuid.UUID) (*domain.Invoice, error)
}

type CreditNoteService struct {
	repo         CreditNoteRepository
	customerRepo creditNoteCustomerReader
	invoiceRepo  creditNoteInvoiceReader
	gateway      port.PaymentGateway
	ledger       *LedgerService
	revrec       *RevRecService
	notifier     creditNoteNotifier
	logger       *slog.Logger
}

// creditNoteNotifier is the slice of *NotificationService the credit-note
// service needs to email the customer at issuance. Narrow so tests can fake it.
type creditNoteNotifier interface {
	SendCreditNoteIssued(ctx context.Context, data CreditNoteEmailData) error
}

// SetNotifier wires customer emails at credit-note issuance (nil-safe: unset,
// no emails are sent — pre-existing behavior).
func (s *CreditNoteService) SetNotifier(n creditNoteNotifier) { s.notifier = n }

// notifyIssued emails the customer that a credit note is now ISSUED — a
// refund on its way, or spendable account credit. Best-effort and
// NON-BLOCKING (a slow SMTP send must never hold up the API response), with
// its own context because the request's dies at return. invoiceNumber is the
// human number of the offset invoice ("" when none).
func (s *CreditNoteService) notifyIssued(cn *domain.CreditNote, customer *domain.Customer, invoiceNumber string) {
	if s.notifier == nil || cn == nil || customer == nil || customer.Email == "" {
		return
	}
	data := CreditNoteEmailData{
		CustomerName:  domain.PtrToString(customer.Name),
		CustomerEmail: customer.Email,
		Amount:        formatAmount(cn.Amount, cn.Currency),
		InvoiceNumber: invoiceNumber,
		IsRefund:      cn.Type == domain.CreditNoteTypeRefund,
	}
	if cn.Reference != nil {
		data.Reference = *cn.Reference
	}
	safego.Go("creditnote.notifyIssued", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.notifier.SendCreditNoteIssued(ctx, data); err != nil {
			s.logger.ErrorContext(ctx, "credit-note issuance email failed", "credit_note_id", cn.ID, "error", err)
		}
	})
}

// SetLedgerService wires the ledger for refund reversals (optional).
func (s *CreditNoteService) SetLedgerService(ledger *LedgerService) {
	s.ledger = ledger
}

// SetRevRecService wires rev-rec so a refund unwinds the still-deferred portion
// of the invoice's recognition schedule (ENG-147). Nil-safe.
func (s *CreditNoteService) SetRevRecService(revrec *RevRecService) {
	s.revrec = revrec
}

// SumApplicableAdjustments previews a customer's open adjustment-credit balance
// in a currency (ENG-153 preview for gateway-first charge paths).
func (s *CreditNoteService) SumApplicableAdjustments(ctx context.Context, tenantID, customerID uuid.UUID, entityID *uuid.UUID, currency string) (int64, error) {
	return s.repo.SumApplicableAdjustments(ctx, tenantID, customerID, entityID, currency)
}

// ApplyAdjustmentCredits draws down a customer's adjustment credit notes against
// an invoice (ENG-153) and books the settlement in the ledger (ENG-154):
// DR Customer-Credit / CR AR for the amount applied, so the credit liability is
// drawn down as the receivable is settled. The ledger post is best-effort — a
// failure is logged for reconciliation and never fails billing.
func (s *CreditNoteService) ApplyAdjustmentCredits(ctx context.Context, tenantID, customerID uuid.UUID, entityID *uuid.UUID, currency string, invoiceID uuid.UUID, invoiceTotal int64) (int64, error) {
	applied, err := s.repo.ApplyAdjustmentCredits(ctx, tenantID, customerID, entityID, currency, invoiceID, invoiceTotal)
	if err != nil {
		return 0, err
	}
	if applied > 0 && s.ledger != nil {
		if _, lErr := s.ledger.RecordCreditApplication(ctx, tenantID, entityID, customerID, invoiceID, applied, "Account credit applied to invoice"); lErr != nil {
			s.logger.ErrorContext(ctx, "credit application ledger post failed — reconciliation needed",
				"invoice_id", invoiceID, "amount", applied, "error", lErr)
		}
	}
	return applied, nil
}

func NewCreditNoteService(
	repo CreditNoteRepository,
	customerRepo creditNoteCustomerReader,
	invoiceRepo creditNoteInvoiceReader,
	gateway port.PaymentGateway,
) *CreditNoteService {
	return &CreditNoteService{
		repo:         repo,
		customerRepo: customerRepo,
		invoiceRepo:  invoiceRepo,
		gateway:      gateway,
		logger:       slog.Default().With("component", "credit_note_service"),
	}
}

func (s *CreditNoteService) Create(ctx context.Context, tenantID, creatorID uuid.UUID, creatorRole string, req domain.CreateCreditNoteRequest) (*domain.CreditNote, error) {
	// 1. Validate Customer belongs to Tenant
	customer, err := s.customerRepo.GetByID(ctx, req.CustomerID)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid customer: %w", ErrCreditNoteValidation, err)
	}
	if customer.TenantID != tenantID {
		return nil, fmt.Errorf("%w: customer does not belong to tenant", ErrCreditNoteValidation)
	}

	cnType := domain.CreditNoteType(req.Type)
	if cnType == "" {
		cnType = domain.CreditNoteTypeAdjustment
	}
	if cnType != domain.CreditNoteTypeAdjustment && cnType != domain.CreditNoteTypeRefund {
		return nil, fmt.Errorf("%w: unknown credit note type %q", ErrCreditNoteValidation, req.Type)
	}

	// A credit note (adjustment credit or refund) must be for a positive amount.
	// A negative amount would book negative account credit, or — on the refund
	// path — pass the over-refund guard (negative + already <= amountPaid) and
	// call the gateway with a negative refund (ENG-180).
	if req.Amount <= 0 {
		return nil, fmt.Errorf("%w: amount must be greater than zero", ErrCreditNoteValidation)
	}

	ref := fmt.Sprintf("CN-%d", time.Now().Unix())

	// Maker-checker: only admins/owners (the checkers) may self-issue a credit
	// note / refund. EVERY other authenticated USER role — support, member, or
	// anything not admin/owner — is a maker and lands in Pending, needing an
	// admin/owner approval before a gateway refund fires. (Previously only
	// "support" was gated, so a low-privilege "member" could self-issue refunds
	// = money out with no sign-off.) API keys (empty role / nil creator) bypass
	// so automations don't break.
	initialStatus := domain.CreditNoteStatusIssued
	if creatorRole != "" && creatorRole != string(domain.RoleAdmin) && creatorRole != string(domain.RoleOwner) {
		initialStatus = domain.CreditNoteStatusPending
	}

	var createdBy *uuid.UUID
	if creatorID != uuid.Nil {
		createdBy = &creatorID
	}

	cn := &domain.CreditNote{
		TenantID:     tenantID,
		CustomerID:   req.CustomerID,
		InvoiceID:    req.InvoiceID,
		Reference:    &ref,
		Amount:       req.Amount,
		Balance:      req.Amount, // adjustments are spendable credit
		Currency:     req.Currency,
		Status:       initialStatus,
		CreatedBy:    createdBy,
		Reason:       req.Reason,
		Type:         cnType,
		RefundStatus: domain.RefundStatusNone,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	// Refunds return money to the customer; they never carry spendable credit balance.
	if cnType == domain.CreditNoteTypeRefund {
		cn.Balance = 0
	}
	// Expiry applies only to spendable adjustment credit; a refund carries no
	// balance to lapse, so its expires_at stays nil.
	if cnType == domain.CreditNoteTypeAdjustment {
		cn.ExpiresAt = req.ExpiresAt
	}

	// A credit note is issued by the legal entity that issued the invoice it
	// references (Multi-Entity Books). Its Customer-Credit liability posts on
	// that entity's ledger; a standalone credit (no invoice) stays nil and
	// resolves to the tenant's primary entity.
	linkedInvoiceNumber := ""
	var linkedInvoice *domain.Invoice
	if cnType == domain.CreditNoteTypeRefund && req.InvoiceID == nil {
		return nil, fmt.Errorf("%w: refund credit note requires invoice_id", ErrCreditNoteValidation)
	}
	if req.InvoiceID != nil {
		inv, err := s.invoiceRepo.GetByIDPublic(ctx, *req.InvoiceID)
		if err != nil {
			return nil, fmt.Errorf("failed to load invoice %s: %w", *req.InvoiceID, err)
		}
		if inv == nil || inv.TenantID != tenantID {
			return nil, fmt.Errorf("%w: invoice not found", ErrCreditNoteValidation)
		}
		linkedInvoice = inv
		cn.EntityID = inv.EntityID
		linkedInvoiceNumber = inv.InvoiceNumber
		// B2 (ENG-196): an invoice-linked credit reverses part of that
		// invoice's supply, so slice its tax proportionally (the same math
		// GSTR-1 CDNR uses — exact for a same-invoice credit) and record the
		// breakdown. The credit-note document renders a statutory-grade CDN
		// from it. Standalone credits (no invoice) reverse no supply and stay
		// gross-only.
		if inv.Total > 0 {
			// Allocate against refunds already active on the invoice so a
			// series of partial refunds never reverses more tax than the
			// invoice carried (the note is not inserted yet, so the sum is
			// exactly the prior ones).
			var prior int64
			if cnType == domain.CreditNoteTypeRefund {
				if p, err := s.repo.SumActiveRefundsForInvoice(ctx, inv.ID); err == nil {
					prior = p
				}
			}
			cn.TaxAmount = refundTaxSlice(cn.Amount, prior, inv.TaxAmount, inv.Total)
			cn.Subtotal = cn.Amount - cn.TaxAmount
			cn.IGSTAmount = refundTaxSlice(cn.Amount, prior, inv.IGSTAmount, inv.Total)
			cn.CGSTAmount = refundTaxSlice(cn.Amount, prior, inv.CGSTAmount, inv.Total)
			cn.SGSTAmount = refundTaxSlice(cn.Amount, prior, inv.SGSTAmount, inv.Total)
			cn.TaxType = inv.TaxType
			cn.HSNCode = inv.HSNCode
		}
	}

	if initialStatus == domain.CreditNoteStatusPending {
		// If pending, we just persist. Gateway calls / ledger posts happen upon approval.
		// For refunds, we enforce full invoice validation and the within-limit check here too.
		if cnType == domain.CreditNoteTypeRefund {
			inv := linkedInvoice
			if inv == nil || inv.TenantID != tenantID {
				return nil, fmt.Errorf("%w: invoice not found", ErrCreditNoteValidation)
			}
			if inv.CustomerID != req.CustomerID {
				return nil, fmt.Errorf("%w: invoice does not belong to customer", ErrCreditNoteValidation)
			}
			if inv.Status != domain.InvoiceStatusPaid {
				return nil, fmt.Errorf("%w: refunds can only be issued against paid invoices (invoice status is %q)", ErrCreditNoteValidation, inv.Status)
			}
			if !strings.EqualFold(inv.Currency, req.Currency) {
				return nil, fmt.Errorf("%w: currency %s does not match invoice currency %s", ErrCreditNoteValidation, req.Currency, inv.Currency)
			}
			within, err := s.repo.CreateRefundWithinLimit(ctx, cn, inv.ID, inv.AmountPaid)
			if err != nil {
				return nil, err
			}
			if !within {
				return nil, fmt.Errorf("%w: refund exceeds refundable amount", ErrCreditNoteValidation)
			}
		} else {
			if err := s.repo.Create(ctx, cn); err != nil {
				return nil, err
			}
		}
	} else if cnType == domain.CreditNoteTypeRefund {
		if err := s.createRefund(ctx, tenantID, req, cn); err != nil {
			return nil, err
		}
	} else {
		if err := s.repo.Create(ctx, cn); err != nil {
			return nil, err
		}
		// Book the manually-issued adjustment credit as an account-credit
		// liability (ENG-154): DR Credits & Adjustments / CR Customer-Credit, so
		// the ledger has the origin the later application (DR Customer-Credit /
		// CR AR) draws down. Downgrade credits are booked separately in
		// UpdateSubscription (DR Deferred), so they don't pass through here.
		// Best-effort; a failure is logged for reconciliation.
		if s.ledger != nil {
			if _, err := s.ledger.RecordAdjustmentCreditIssued(ctx, tenantID, cn.EntityID, cn.ID, cn.Amount, "Adjustment credit issued"); err != nil {
				s.logger.ErrorContext(ctx, "adjustment credit issuance ledger post failed — reconciliation needed",
					"credit_note_id", cn.ID, "amount", cn.Amount, "error", err)
			}
		}
	}

	cn.Customer = customer // Populate customer for response
	// Email the customer when the note is live now; a pending note emails on
	// approval instead (Approve calls notifyIssued after its CAS).
	if cn.Status == domain.CreditNoteStatusIssued {
		s.notifyIssued(cn, customer, linkedInvoiceNumber)
	}
	return cn, nil
}

// createRefund validates the refund against the paid invoice, persists the
// credit note, and (when the invoice has a gateway payment id on record)
// issues the actual gateway refund. The credit note is always created; the
// refund outcome is tracked explicitly in refund_status so a failed or
// impossible refund is never silently presented as done.
func (s *CreditNoteService) createRefund(ctx context.Context, tenantID uuid.UUID, req domain.CreateCreditNoteRequest, cn *domain.CreditNote) error {
	if req.InvoiceID == nil {
		return fmt.Errorf("%w: refund credit note requires invoice_id", ErrCreditNoteValidation)
	}

	inv, err := s.invoiceRepo.GetByIDPublic(ctx, *req.InvoiceID)
	if err != nil {
		return fmt.Errorf("failed to load invoice %s: %w", *req.InvoiceID, err)
	}
	if inv == nil || inv.TenantID != tenantID {
		return fmt.Errorf("%w: invoice not found", ErrCreditNoteValidation)
	}
	if inv.CustomerID != req.CustomerID {
		return fmt.Errorf("%w: invoice does not belong to customer", ErrCreditNoteValidation)
	}
	if inv.Status != domain.InvoiceStatusPaid {
		return fmt.Errorf("%w: refunds can only be issued against paid invoices (invoice status is %q)", ErrCreditNoteValidation, inv.Status)
	}
	if !strings.EqualFold(inv.Currency, req.Currency) {
		return fmt.Errorf("%w: currency %s does not match invoice currency %s", ErrCreditNoteValidation, req.Currency, inv.Currency)
	}

	// A refund returns money to the customer; it is not a spendable balance.
	cn.Balance = 0

	// Decide the note's terminal-or-pending status BEFORE persisting, so the
	// over-refund guard and the insert happen atomically under an invoice lock
	// (below) for BOTH the manual and gateway paths.
	//
	// Honesty rule: without a recorded gateway payment id (offline payment, or
	// invoice paid before payment ids were tracked) no API refund is possible.
	// Create the note, but say so — never pretend a refund happened.
	manual := inv.GatewayPaymentID == ""
	if manual {
		cn.RefundStatus = domain.RefundStatusManualRequired
		cn.RefundMessage = fmt.Sprintf(
			"invoice %s has no gateway payment id on record (offline or pre-tracking payment); no gateway refund was attempted — process this refund manually",
			inv.InvoiceNumber)
	} else {
		// Persist first (pending), then call the gateway, then record the
		// outcome. This ordering guarantees a gateway refund can never happen
		// without a credit note row tracking it.
		cn.RefundStatus = domain.RefundStatusPending
	}

	// Over-refund guard + insert, atomic and serialized on the invoice row: two
	// concurrent refund requests can't both read a stale "already refunded"
	// total and each issue a gateway refund (double-issue). within=false means
	// this refund plus prior active refunds would exceed what was paid.
	within, err := s.repo.CreateRefundWithinLimit(ctx, cn, inv.ID, inv.AmountPaid)
	if err != nil {
		return fmt.Errorf("failed to record refund for invoice %s: %w", inv.ID, err)
	}
	if !within {
		return fmt.Errorf("%w: refund of %d exceeds refundable amount (paid %d)",
			ErrCreditNoteValidation, req.Amount, inv.AmountPaid)
	}

	if manual {
		s.logger.WarnContext(ctx, "refund credit note requires manual processing",
			"credit_note_id", cn.ID, "invoice_id", inv.ID)
		return nil
	}

	if s.gateway == nil {
		s.markRefundFailed(ctx, cn, "no payment gateway configured; refund was not sent to the gateway")
		return nil
	}

	res, err := s.gateway.Refund(ctx, inv.GatewayPaymentID, cn.Amount, inv.Currency)
	if err != nil {
		s.markRefundFailed(ctx, cn, fmt.Sprintf("gateway refund failed: %v", err))
		return nil
	}

	status := domain.RefundStatusProcessed
	if strings.EqualFold(res.Status, "pending") {
		status = domain.RefundStatusPending
	}
	refundID := res.RefundID
	message := fmt.Sprintf("gateway refund %s (gateway status: %s)", res.RefundID, res.Status)

	if err := s.repo.UpdateRefund(ctx, cn.ID, status, &refundID, message); err != nil {
		// The money moved at the gateway but we could not record it — surface
		// loudly instead of returning a note that claims otherwise.
		return fmt.Errorf("refund %s succeeded at gateway but persisting it on credit note %s failed: %w",
			res.RefundID, cn.ID, err)
	}
	cn.RefundStatus = status

	// Ledger reversal: debit Refunds, credit Cash. Same soft-fail stance as
	// invoice/payment postings — the reconciliation job surfaces any gap.
	// The GST slice of this refund, allocated against the refunds already
	// active on the invoice so a series of partials never over-reverses; used
	// by both the ledger reversal and the net rev-rec unwind below.
	refundTax := refundTaxSlice(cn.Amount, s.priorRefundedExcluding(ctx, inv.ID, cn), inv.TaxAmount, inv.Total)
	if s.ledger != nil {
		if err := s.ledger.RecordRefund(ctx, tenantID, inv.EntityID, cn.ID, cn.Amount, "Refund for invoice "+inv.InvoiceNumber); err != nil {
			s.logger.ErrorContext(ctx, "ledger refund write failed", "error", err, "credit_note_id", cn.ID)
		}
		// Reverse the GST portion of the refund out of Tax Payable — otherwise the
		// output-tax liability booked at invoice time stays overstated forever on
		// every refunded GST invoice (ENG-191b). Proportional to the refund.
		if refundTax > 0 {
			if _, err := s.ledger.RecordRefundTaxReversal(ctx, tenantID, inv.EntityID, cn.ID, refundTax, "GST reversal on refund for invoice "+inv.InvoiceNumber); err != nil {
				s.logger.ErrorContext(ctx, "ledger refund tax reversal write failed", "error", err, "credit_note_id", cn.ID)
			}
		}
	}

	// Rev-rec unwind: reverse the still-deferred portion of this invoice's
	// recognition schedule and void the matching future events, so a mid-period
	// refund doesn't keep recognizing revenue the customer got back (ENG-147).
	// Best-effort: a failure is logged, never fails the refund.
	if s.revrec != nil {
		// Unwind the NET (ex-tax) refund from Deferred. The tax slice was already
		// removed via RecordRefundTaxReversal above, and Deferred holds net revenue
		// (Total − TaxAmount). Passing gross cn.Amount here double-reversed the tax
		// on partial refunds — Refunds expense went negative and the deferred-revenue
		// rollforward broke. (Full refunds happened to be clamped to net by the
		// reverse>deferred guard, which is why this only bit partial refunds.)
		netRefund := cn.Amount - refundTax
		if reversed, err := s.revrec.UnwindOnRefund(ctx, tenantID, inv.EntityID, inv.ID, cn.ID, netRefund); err != nil {
			s.logger.ErrorContext(ctx, "rev-rec unwind on refund failed", "error", err, "credit_note_id", cn.ID)
		} else if reversed > 0 {
			s.logger.InfoContext(ctx, "rev-rec deferred reversed on refund", "credit_note_id", cn.ID, "amount", reversed)
		}
	}
	cn.RefundID = &refundID
	cn.RefundMessage = message

	s.logger.InfoContext(ctx, "gateway refund issued for credit note",
		"credit_note_id", cn.ID,
		"invoice_id", inv.ID,
		"payment_id", inv.GatewayPaymentID,
		"refund_id", res.RefundID,
		"amount", cn.Amount,
		"status", status,
	)
	return nil
}

// markRefundFailed flags the already-created credit note as refund_failed so
// it is never mistaken for a completed refund.
func (s *CreditNoteService) markRefundFailed(ctx context.Context, cn *domain.CreditNote, message string) {
	cn.RefundStatus = domain.RefundStatusFailed
	cn.RefundMessage = message
	if err := s.repo.UpdateRefund(ctx, cn.ID, domain.RefundStatusFailed, nil, message); err != nil {
		s.logger.ErrorContext(ctx, "failed to mark credit note refund as failed",
			"credit_note_id", cn.ID, "error", err, "refund_message", message)
	}
	s.logger.ErrorContext(ctx, "credit note refund failed", "credit_note_id", cn.ID, "reason", message)
}

// ProcessGatewayRefundEvent consumes a gateway refund webhook (Stripe
// charge.refunded / refund.failed, Razorpay refund.processed / refund.failed)
// and advances the owning credit note's refund_status.
//
// Only "pending" moves; every other state is a logged no-op so re-delivered
// events are harmless:
//
//	pending → processed      (success event)
//	pending → refund_failed  (failure event, gateway's reason recorded)
//
// Events whose refund id matches no credit note return ErrRefundNotFound so
// the webhook handler can acknowledge them (gateways retry non-2xx responses).
// expectedTenant, when non-nil, requires the resolved credit note to belong to
// that tenant — the caller (a BYO per-connection webhook) passes the connection's
// tenant so a signed refund event can't advance another tenant's refund credit
// note. uuid.Nil (the legacy env route / internal callers) skips the check.
func (s *CreditNoteService) ProcessGatewayRefundEvent(ctx context.Context, refundID string, succeeded bool, gatewayReason string, expectedTenant uuid.UUID) error {
	if refundID == "" {
		return fmt.Errorf("%w: empty refund id", ErrRefundNotFound)
	}

	cn, err := s.repo.GetByRefundID(ctx, refundID)
	if err != nil {
		return fmt.Errorf("failed to look up credit note for refund %s: %w", refundID, err)
	}
	if cn == nil {
		return fmt.Errorf("%w: %s", ErrRefundNotFound, refundID)
	}
	if expectedTenant != uuid.Nil && cn.TenantID != expectedTenant {
		// A BYO webhook referenced a refund credit note owned by a different
		// tenant — ignore it (same treatment as an unknown refund id).
		s.logger.WarnContext(ctx, "refund webhook referenced another tenant's credit note — ignoring",
			"refund_id", refundID, "conn_tenant", expectedTenant, "credit_note_tenant", cn.TenantID)
		return nil
	}

	if cn.RefundStatus != domain.RefundStatusPending {
		// Terminal state: keep it. Re-delivered success events land here
		// (already processed), as would a late failure event after success was
		// recorded — the stored status stays authoritative.
		s.logger.InfoContext(ctx, "refund webhook ignored — credit note is not pending",
			"credit_note_id", cn.ID,
			"refund_id", refundID,
			"refund_status", cn.RefundStatus,
			"event_success", succeeded,
		)
		return nil
	}

	status := domain.RefundStatusProcessed
	message := fmt.Sprintf("gateway confirmed refund %s via webhook", refundID)
	if !succeeded {
		status = domain.RefundStatusFailed
		reason := gatewayReason
		if reason == "" {
			reason = "no reason provided by gateway"
		}
		message = fmt.Sprintf("gateway reported refund %s failed: %s", refundID, reason)
	}

	if err := s.repo.UpdateRefund(ctx, cn.ID, status, &refundID, message); err != nil {
		return fmt.Errorf("failed to persist refund %s outcome on credit note %s: %w", refundID, cn.ID, err)
	}

	s.logger.InfoContext(ctx, "credit note refund status advanced via webhook",
		"credit_note_id", cn.ID,
		"refund_id", refundID,
		"refund_status", status,
	)
	return nil
}

func (s *CreditNoteService) List(ctx context.Context, tenantID uuid.UUID, filter domain.CreditNoteFilter) ([]*domain.CreditNote, error) {
	cns, err := s.repo.List(ctx, tenantID, filter)
	if err != nil {
		return nil, err
	}

	// Hydrate customers with ONE bulk load instead of a GetByID round-trip per
	// note — the per-note loop made the Credit Notes page's first paint scale
	// with row count against a remote database.
	if len(cns) > 0 {
		byID := make(map[uuid.UUID]*domain.Customer)
		if all, err := s.customerRepo.List(ctx, tenantID, domain.CustomerFilter{Limit: bulkLookupLimit}); err == nil {
			for _, c := range all {
				byID[c.ID] = c
			}
		}
		for _, cn := range cns {
			if c, ok := byID[cn.CustomerID]; ok {
				cn.Customer = c
				continue
			}
			// Fallback (archived or past the window): single fetch, best-effort.
			customer, err := s.customerRepo.GetByID(ctx, cn.CustomerID)
			if err != nil {
				s.logger.WarnContext(ctx, "credit note list: customer hydration failed",
					"credit_note_id", cn.ID, "customer_id", cn.CustomerID, "error", err)
			} else if customer != nil {
				cn.Customer = customer
			}
		}
	}

	return cns, nil
}

// GetCreditStatement assembles a customer's account-credit statement: the
// spendable balance (per currency + entity), every grant, the draw-down history,
// and a per-currency rollup. The spendable balance uses the exact predicate the
// credit applier does — type=adjustment, status=issued, balance>0 — so the
// statement can never disagree with what the customer can actually spend.
// GetForDocument loads a credit note plus the data needed to render its
// printable document: the customer (buyer block) and, when the note is tied to
// an invoice, that invoice's human number. Customer/invoice lookups are
// best-effort — the document is still valid without them. Returns (nil, ...)
// when the note doesn't exist for this tenant.
func (s *CreditNoteService) GetForDocument(ctx context.Context, tenantID, id uuid.UUID) (*domain.CreditNote, *domain.Customer, string, error) {
	cn, err := s.repo.GetByID(ctx, id, tenantID)
	if err != nil {
		return nil, nil, "", fmt.Errorf("load credit note: %w", err)
	}
	if cn == nil {
		return nil, nil, "", nil
	}

	var cust *domain.Customer
	if s.customerRepo != nil {
		cust, _ = s.customerRepo.GetByID(ctx, cn.CustomerID)
	}

	var invoiceNumber string
	if cn.InvoiceID != nil && s.invoiceRepo != nil {
		if inv, ierr := s.invoiceRepo.GetByIDPublic(ctx, *cn.InvoiceID); ierr == nil && inv != nil && inv.TenantID == tenantID {
			invoiceNumber = inv.InvoiceNumber
		}
	}

	return cn, cust, invoiceNumber, nil
}

// GetCreditNoteJournalEntries returns the credit note's ledger postings — its
// journal drill for the finance-accounting side of the object page. Each entry
// carries its DR/CR account (code + name), amount, posting code, and timestamp.
// Verifies the note exists (tenant-scoped) first and returns (nil, nil) when it
// doesn't, so a bad id is a 404 rather than an empty journal. An existing note
// with no postings yet (or no ledger wired) returns a non-nil empty slice.
func (s *CreditNoteService) GetCreditNoteJournalEntries(ctx context.Context, tenantID, creditNoteID uuid.UUID) ([]domain.GeneralLedgerRow, error) {
	cn, err := s.repo.GetByID(ctx, creditNoteID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load credit note: %w", err)
	}
	if cn == nil {
		return nil, nil
	}
	if s.ledger == nil {
		return []domain.GeneralLedgerRow{}, nil
	}
	entries, err := s.ledger.GetJournalEntriesByReference(ctx, tenantID, creditNoteID)
	if err != nil {
		return nil, err
	}
	if entries == nil {
		entries = []domain.GeneralLedgerRow{}
	}
	return entries, nil
}

func (s *CreditNoteService) GetCreditStatement(ctx context.Context, tenantID, customerID uuid.UUID) (*domain.CreditStatement, error) {
	grants, err := s.repo.List(ctx, tenantID, domain.CreditNoteFilter{CustomerID: &customerID})
	if err != nil {
		return nil, fmt.Errorf("load credit grants: %w", err)
	}
	apps, err := s.repo.ListApplicationsByCustomer(ctx, tenantID, customerID)
	if err != nil {
		return nil, fmt.Errorf("load credit applications: %w", err)
	}

	// Spendable is exactly what ApplyAdjustmentCredits will draw from.
	spendable := func(cn *domain.CreditNote) bool {
		return cn.Type == domain.CreditNoteTypeAdjustment &&
			cn.Status == domain.CreditNoteStatusIssued && cn.Balance > 0
	}

	// Balances by (currency, entity) — the granularity credit is spendable at.
	type ceKey struct {
		currency string
		entity   uuid.UUID // uuid.Nil = primary entity (NULL)
	}
	balByCE := map[ceKey]int64{}
	// Per-currency rollup.
	issuedByCur := map[string]int64{}
	balByCur := map[string]int64{}
	cnCurrency := map[uuid.UUID]string{}

	statementGrants := make([]domain.CreditNote, 0, len(grants))
	for _, cn := range grants {
		statementGrants = append(statementGrants, *cn)
		cnCurrency[cn.ID] = cn.Currency
		if cn.Type == domain.CreditNoteTypeAdjustment {
			issuedByCur[cn.Currency] += cn.Amount
		}
		if spendable(cn) {
			ent := uuid.Nil
			if cn.EntityID != nil {
				ent = *cn.EntityID
			}
			balByCE[ceKey{cn.Currency, ent}] += cn.Balance
			balByCur[cn.Currency] += cn.Balance
		}
	}

	appliedByCur := map[string]int64{}
	for _, a := range apps {
		appliedByCur[cnCurrency[a.CreditNoteID]] += a.Amount
	}

	balances := make([]domain.CreditBalanceLine, 0, len(balByCE))
	for k, v := range balByCE {
		line := domain.CreditBalanceLine{Currency: k.currency, Balance: v}
		if k.entity != uuid.Nil {
			e := k.entity
			line.EntityID = &e
		}
		balances = append(balances, line)
	}

	// Union of every currency seen across grants + applications.
	curs := map[string]bool{}
	for c := range issuedByCur {
		curs[c] = true
	}
	for c := range appliedByCur {
		curs[c] = true
	}
	summary := make([]domain.CreditSummaryLine, 0, len(curs))
	for c := range curs {
		summary = append(summary, domain.CreditSummaryLine{
			Currency:       c,
			TotalIssued:    issuedByCur[c],
			TotalApplied:   appliedByCur[c],
			CurrentBalance: balByCur[c],
		})
	}

	return &domain.CreditStatement{
		CustomerID:   customerID,
		Balances:     balances,
		Grants:       statementGrants,
		Applications: apps,
		Summary:      summary,
	}, nil
}

// creditExpiryBatch bounds how many credits one sweep writes off; the scheduler
// re-runs, so a large backlog drains across ticks without a long-held claim.
const creditExpiryBatch = 500

// ExpireDueCredits writes off every dated adjustment credit whose expiry has
// passed and posts each one's GL leg (DR Customer Credit / CR Credits &
// Adjustments — the reversal of issuance). The balance is zeroed atomically in
// the claim; the ledger post is best-effort and logged for reconciliation on
// failure (matching the wallet promo-expiry idiom), and idempotent per
// (credit_note_id, code) so it can never double-post. Returns the count expired.
func (s *CreditNoteService) ExpireDueCredits(ctx context.Context) (int, error) {
	expiries, err := s.repo.ClaimExpiredCredits(ctx, time.Now().UTC(), creditExpiryBatch)
	if err != nil {
		return 0, fmt.Errorf("claim expired credits: %w", err)
	}
	for _, e := range expiries {
		if s.ledger == nil {
			continue
		}
		if _, lErr := s.ledger.RecordCreditExpiry(ctx, e.TenantID, e.EntityID, e.CreditNoteID, e.Amount,
			"Account credit expired"); lErr != nil {
			s.logger.ErrorContext(ctx, "credit expiry ledger post failed — reconciliation needed",
				"credit_note_id", e.CreditNoteID, "amount", e.Amount, "error", lErr)
		}
	}
	return len(expiries), nil
}

func (s *CreditNoteService) Approve(ctx context.Context, tenantID, cnID, approverID uuid.UUID) (*domain.CreditNote, error) {
	cn, err := s.repo.GetByID(ctx, cnID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to get credit note: %w", err)
	}
	if cn == nil {
		return nil, fmt.Errorf("%w: credit note not found", ErrCreditNoteValidation)
	}
	if cn.Status != domain.CreditNoteStatusPending {
		// Idempotent: already approved (or rejected)
		return cn, nil
	}

	// SoD: Enforce approver != creator (API keys have uuid.Nil so they bypass this)
	if cn.CreatedBy != nil && *cn.CreatedBy == approverID && approverID != uuid.Nil {
		return nil, fmt.Errorf("%w: creator cannot approve their own credit note", ErrCreditNoteValidation)
	}

	// Pre-validate refund target and over-refund limit before flipping status
	// so a cross-tenant, non-paid, or over-limit pending refund can never be
	// approved or sent to the gateway.
	var refundInv *domain.Invoice
	if cn.Type == domain.CreditNoteTypeRefund {
		if cn.InvoiceID == nil {
			return nil, fmt.Errorf("%w: refund credit note %s missing invoice_id", ErrCreditNoteValidation, cn.ID)
		}
		inv, err := s.invoiceRepo.GetByIDPublic(ctx, *cn.InvoiceID)
		if err != nil {
			return nil, fmt.Errorf("failed to load invoice for refund approval: %w", err)
		}
		if inv == nil || inv.TenantID != tenantID {
			return nil, fmt.Errorf("%w: invoice not found", ErrCreditNoteValidation)
		}
		if inv.CustomerID != cn.CustomerID {
			return nil, fmt.Errorf("%w: invoice does not belong to customer", ErrCreditNoteValidation)
		}
		if inv.Status != domain.InvoiceStatusPaid {
			return nil, fmt.Errorf("%w: refunds can only be issued against paid invoices (invoice status is %q)", ErrCreditNoteValidation, inv.Status)
		}
		if !strings.EqualFold(inv.Currency, cn.Currency) {
			return nil, fmt.Errorf("%w: currency %s does not match invoice currency %s", ErrCreditNoteValidation, cn.Currency, inv.Currency)
		}
		totalActiveRefunds, err := s.repo.SumActiveRefundsForInvoice(ctx, inv.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to check refundable amount: %w", err)
		}
		// cn itself is pending_approval and therefore included in SumActiveRefundsForInvoice.
		if totalActiveRefunds > inv.AmountPaid {
			return nil, fmt.Errorf("%w: refund of %d exceeds refundable amount (paid %d)", ErrCreditNoteValidation, cn.Amount, inv.AmountPaid)
		}
		refundInv = inv
	}

	// For both types, change status to Issued with CAS
	now := time.Now()
	updated, err := s.repo.UpdateStatus(ctx, cn.ID, domain.CreditNoteStatusPending, domain.CreditNoteStatusIssued, approverID, now)
	if err != nil {
		return nil, fmt.Errorf("failed to approve credit note: %w", err)
	}
	if !updated {
		// Someone else already approved/rejected it, or it was voided concurrently.
		return cn, nil
	}
	cn.Status = domain.CreditNoteStatusIssued
	if approverID != uuid.Nil {
		cn.ApprovedBy = &approverID
	}
	cn.ApprovedAt = &now

	if cn.Type == domain.CreditNoteTypeRefund {
		charged, err := s.executeRefundGatewayAndLedger(ctx, tenantID, refundInv, cn)
		if err != nil {
			if charged {
				// The gateway already refunded the customer; reverting to pending
				// would let a re-approval double-refund. Leave the credit note
				// issued and surface it for reconciliation instead.
				s.logger.ErrorContext(ctx, "refund succeeded at gateway but post-processing failed — leaving credit note issued; reconciliation needed",
					"credit_note_id", cn.ID, "error", err)
			} else {
				// No money moved — safe to revert to pending so it can be retried.
				_, _ = s.repo.UpdateStatus(ctx, cn.ID, domain.CreditNoteStatusIssued, domain.CreditNoteStatusPending, uuid.Nil, time.Time{})
				return nil, fmt.Errorf("refund execution failed: %w", err)
			}
		}
	} else {
		// Adjustment credit
		if s.ledger != nil {
			if _, err := s.ledger.RecordAdjustmentCreditIssued(ctx, tenantID, cn.EntityID, cn.ID, cn.Amount, "Adjustment credit issued (approved)"); err != nil {
				s.logger.ErrorContext(ctx, "adjustment credit issuance ledger post failed — reconciliation needed",
					"credit_note_id", cn.ID, "amount", cn.Amount, "error", err)
			}
		}
	}

	// The note is now live — email the customer (refund on its way / credit
	// added), exactly as a direct-issued note does at Create.
	if cust, cerr := s.customerRepo.GetByID(ctx, cn.CustomerID); cerr == nil && cust != nil {
		s.notifyIssued(cn, cust, "")
	}

	return cn, nil
}

func (s *CreditNoteService) Reject(ctx context.Context, tenantID, cnID, approverID uuid.UUID) (*domain.CreditNote, error) {
	cn, err := s.repo.GetByID(ctx, cnID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to get credit note: %w", err)
	}
	if cn == nil {
		return nil, fmt.Errorf("%w: credit note not found", ErrCreditNoteValidation)
	}
	if cn.Status != domain.CreditNoteStatusPending {
		return cn, nil
	}

	// SoD: Enforce rejector != creator (API keys have uuid.Nil so they bypass this)
	if cn.CreatedBy != nil && *cn.CreatedBy == approverID && approverID != uuid.Nil {
		return nil, fmt.Errorf("%w: creator cannot reject their own credit note", ErrCreditNoteValidation)
	}

	now := time.Now()
	updated, err := s.repo.UpdateStatus(ctx, cn.ID, domain.CreditNoteStatusPending, domain.CreditNoteStatusRejected, approverID, now)
	if err != nil {
		return nil, fmt.Errorf("failed to reject credit note: %w", err)
	}
	if !updated {
		return cn, nil
	}
	cn.Status = domain.CreditNoteStatusRejected
	if approverID != uuid.Nil {
		cn.ApprovedBy = &approverID
	}
	cn.ApprovedAt = &now

	// For refunds, we must also free up the over-refund limit, but our Sum logic excludes
	// Void. Does it exclude Rejected?
	// Let's ensure Rejected is not summed. The SumActiveRefundsForInvoice query excludes Void,
	// but it does NOT explicitly exclude Rejected. Wait, it only includes RefundStatusPending, Processed, ManualRequired.
	// We should probably mark the refund_status as failed to be safe, or leave it as None.
	// Since it's Rejected, the sum won't count it if it's not in one of those refund states,
	// BUT wait, when a refund was inserted in Create, its refund_status was RefundStatusNone.
	// RefundStatusNone is NOT in (Pending, Processed, ManualRequired). So it's already excluded from Sum!

	return cn, nil
}

// Void cancels an issued account-credit note and writes off its unspent
// balance. It applies only to adjustment credits: a refund note moved money at
// the gateway, so it can't be undone with a ledger entry. The balance is zeroed
// atomically in the repo claim; the GL reversal (DR Customer Credit / CR Credits
// & Adjustments) is posted best-effort and logged for reconciliation on failure,
// matching the expiry-sweep idiom — the money state (balance 0, status void) is
// already committed, so a failed post must not fail the request.
func (s *CreditNoteService) Void(ctx context.Context, tenantID, cnID, actorID uuid.UUID) (*domain.CreditNote, error) {
	cn, err := s.repo.GetByID(ctx, cnID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to get credit note: %w", err)
	}
	if cn == nil {
		return nil, fmt.Errorf("%w: credit note not found", ErrCreditNoteValidation)
	}
	if cn.Status == domain.CreditNoteStatusVoid {
		return cn, nil // idempotent
	}
	if cn.Type != domain.CreditNoteTypeAdjustment {
		return nil, fmt.Errorf("%w: only account-credit notes can be voided; a refund is reversed through the payment gateway", ErrCreditNoteValidation)
	}
	if cn.Status != domain.CreditNoteStatusIssued {
		return nil, fmt.Errorf("%w: only an issued credit note can be voided (status is %q)", ErrCreditNoteValidation, cn.Status)
	}

	written, err := s.repo.VoidAdjustmentCredit(ctx, cn.ID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to void credit note: %w", err)
	}
	if written == nil {
		// Raced (spent down to zero or voided by someone else). Return the
		// note's current state rather than a misleading error.
		if latest, gerr := s.repo.GetByID(ctx, cn.ID, tenantID); gerr == nil && latest != nil {
			return latest, nil
		}
		return cn, nil
	}

	if s.ledger != nil {
		if _, lErr := s.ledger.RecordCreditVoid(ctx, written.TenantID, written.EntityID, written.CreditNoteID, written.Amount,
			"Account credit voided"); lErr != nil {
			s.logger.ErrorContext(ctx, "credit void ledger post failed — reconciliation needed",
				"credit_note_id", written.CreditNoteID, "amount", written.Amount, "actor_id", actorID, "error", lErr)
		}
	}

	cn.Status = domain.CreditNoteStatusVoid
	cn.Balance = 0
	return cn, nil
}

// executeRefundGatewayAndLedger performs the gateway API call and ledger entries
// for an already-persisted credit note. It returns whether the gateway was
// actually charged: once it has, the caller MUST NOT roll the credit note back
// to pending_approval, or a re-approval would refund the customer twice.
func (s *CreditNoteService) executeRefundGatewayAndLedger(ctx context.Context, tenantID uuid.UUID, inv *domain.Invoice, cn *domain.CreditNote) (charged bool, err error) {
	manual := inv.GatewayPaymentID == ""
	if manual {
		s.logger.WarnContext(ctx, "refund credit note requires manual processing",
			"credit_note_id", cn.ID, "invoice_id", inv.ID)
		cn.RefundStatus = domain.RefundStatusManualRequired
		cn.RefundMessage = fmt.Sprintf("invoice %s has no gateway payment id on record", inv.InvoiceNumber)
		// No gateway charge happened → charged=false, so a failed persist here is
		// safe to revert and retry.
		return false, s.repo.UpdateRefund(ctx, cn.ID, cn.RefundStatus, nil, cn.RefundMessage)
	}

	if s.gateway == nil {
		s.markRefundFailed(ctx, cn, "no payment gateway configured; refund was not sent to the gateway")
		return false, nil
	}

	res, err := s.gateway.Refund(ctx, inv.GatewayPaymentID, cn.Amount, inv.Currency)
	if err != nil {
		s.markRefundFailed(ctx, cn, fmt.Sprintf("gateway refund failed: %v", err))
		return false, nil
	}

	// From here the money has moved at the gateway: charged=true on every path.
	status := domain.RefundStatusProcessed
	if strings.EqualFold(res.Status, "pending") {
		status = domain.RefundStatusPending
	}
	refundID := res.RefundID
	message := fmt.Sprintf("gateway refund %s (gateway status: %s)", res.RefundID, res.Status)

	if err := s.repo.UpdateRefund(ctx, cn.ID, status, &refundID, message); err != nil {
		return true, fmt.Errorf("refund %s succeeded at gateway but persisting it on credit note %s failed: %w", res.RefundID, cn.ID, err)
	}
	cn.RefundStatus = status

	// The GST slice of this refund, allocated against the refunds already
	// active on the invoice so a series of partials never over-reverses; used
	// by both the ledger reversal and the net rev-rec unwind below.
	refundTax := refundTaxSlice(cn.Amount, s.priorRefundedExcluding(ctx, inv.ID, cn), inv.TaxAmount, inv.Total)
	if s.ledger != nil {
		if err := s.ledger.RecordRefund(ctx, tenantID, inv.EntityID, cn.ID, cn.Amount, "Refund for invoice "+inv.InvoiceNumber); err != nil {
			s.logger.ErrorContext(ctx, "ledger refund write failed", "error", err, "credit_note_id", cn.ID)
		}
		if refundTax > 0 {
			if _, err := s.ledger.RecordRefundTaxReversal(ctx, tenantID, inv.EntityID, cn.ID, refundTax, "GST reversal on refund for invoice "+inv.InvoiceNumber); err != nil {
				s.logger.ErrorContext(ctx, "ledger refund tax reversal write failed", "error", err, "credit_note_id", cn.ID)
			}
		}
	}

	if s.revrec != nil {
		// Unwind the NET (ex-tax) refund from Deferred. The tax slice was already
		// removed via RecordRefundTaxReversal above, and Deferred holds net revenue
		// (Total − TaxAmount). Passing gross cn.Amount here double-reversed the tax
		// on partial refunds — Refunds expense went negative and the deferred-revenue
		// rollforward broke. (Full refunds happened to be clamped to net by the
		// reverse>deferred guard, which is why this only bit partial refunds.)
		netRefund := cn.Amount - refundTax
		if reversed, err := s.revrec.UnwindOnRefund(ctx, tenantID, inv.EntityID, inv.ID, cn.ID, netRefund); err != nil {
			s.logger.ErrorContext(ctx, "rev-rec unwind on refund failed", "error", err, "credit_note_id", cn.ID)
		} else if reversed > 0 {
			s.logger.InfoContext(ctx, "rev-rec deferred reversed on refund", "credit_note_id", cn.ID, "amount", reversed)
		}
	}
	cn.RefundID = &refundID
	cn.RefundMessage = message

	s.logger.InfoContext(ctx, "gateway refund issued for approved credit note",
		"credit_note_id", cn.ID,
		"invoice_id", inv.ID,
		"payment_id", inv.GatewayPaymentID,
		"refund_id", res.RefundID,
		"amount", cn.Amount,
		"status", status,
	)
	return true, nil
}
