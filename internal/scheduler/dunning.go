package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/adapter/email"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
	"github.com/recurso-dev/recurso/internal/service"
)

// DunningConfig holds dunning schedule configuration
type DunningConfig struct {
	RetryDays       []int // Days between retries (e.g., [1, 3, 7])
	CancelAfterDays int   // Mark uncollectible after N days
	MaxRetries      int   // Maximum retry attempts
}

// DefaultDunningConfig returns sensible defaults
func DefaultDunningConfig() DunningConfig {
	return DunningConfig{
		RetryDays:       []int{2, 3, 4}, // Retry on day 1, 3, 7 after due
		CancelAfterDays: 30,
		MaxRetries:      3,
	}
}

// InvoiceRepoForDunning interface for dunning scheduler
type InvoiceRepoForDunning interface {
	ClaimOverdueForDunning(ctx context.Context, lease time.Duration, limit int) ([]domain.OverdueInvoice, error)
	UpdateRetryInfo(ctx context.Context, invoiceID uuid.UUID, nextRetry time.Time, retryCount int) error
	UpdateRetryInfoWithDunning(ctx context.Context, invoiceID uuid.UUID, nextRetry time.Time, retryCount int, managedBy string) error
	MarkAsUncollectible(ctx context.Context, invoiceID uuid.UUID) error
}

// inFlightChecker reports whether an invoice has an in-flight (still-settling)
// payment attempt — e.g. an ACH debit in its multi-day `processing` window.
// Dunning skips such invoices so it neither re-charges nor emails a misleading
// "payment failed" while the money is on its way. Optional and nil-safe (Inc 3b).
type inFlightChecker interface {
	HasInFlightForInvoice(ctx context.Context, invoiceID uuid.UUID) (bool, error)
}

// DunningScheduler handles payment retry and dunning notifications
type DunningScheduler struct {
	invoiceRepo     InvoiceRepoForDunning
	writeOffLedger  writeOffPoster        // nil-safe; posts the ledger reversal on auto-write-off
	writeOffReader  writeOffInvoiceReader // nil-safe; loads the full invoice for the reversal
	notificationSvc *service.NotificationService
	locker          port.Locker
	config          DunningConfig
	portalBaseURL   string
	attempts        inFlightChecker    // nil-safe; skips dunning for a settling payment
	canceler        nonPaymentCanceler // nil-safe; ends the subscription on auto-write-off
	ticker          *time.Ticker
	done            chan bool
	stopOnce        sync.Once
}

// nonPaymentCanceler ends a subscription dunning has given up on. Satisfied by
// *service.SubscriptionService.
type nonPaymentCanceler interface {
	CancelForNonPayment(ctx context.Context, tenantID, subscriptionID uuid.UUID) error
}

// SetNonPaymentCanceler wires canceling the subscription when the scheduler
// writes off its invoice. Nil-safe.
func (s *DunningScheduler) SetNonPaymentCanceler(c nonPaymentCanceler) { s.canceler = c }

// SetPaymentAttempts wires the in-flight checker so dunning skips invoices with
// a settling payment (e.g. an ACH debit still processing). Nil-safe (Inc 3b).
func (s *DunningScheduler) SetPaymentAttempts(c inFlightChecker) { s.attempts = c }

// writeOffPoster is satisfied by *service.LedgerService.
type writeOffPoster interface {
	RecordInvoiceWriteOff(ctx context.Context, invoice *domain.Invoice) error
}

// writeOffInvoiceReader is satisfied by *db.InvoiceRepository.
type writeOffInvoiceReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Invoice, error)
}

// SetWriteOffLedger wires the ledger reversal posted when the scheduler
// auto-writes-off an invoice. Nil-safe: without it the status still flips and
// the close pack's unscheduled bucket keeps the gap visible.
func (s *DunningScheduler) SetWriteOffLedger(l writeOffPoster, r writeOffInvoiceReader) {
	s.writeOffLedger = l
	s.writeOffReader = r
}

// NewDunningScheduler creates a new dunning scheduler
func NewDunningScheduler(
	invoiceRepo InvoiceRepoForDunning,
	notificationSvc *service.NotificationService,
	locker port.Locker,
	config DunningConfig,
	portalBaseURL string,
) *DunningScheduler {
	return &DunningScheduler{
		invoiceRepo:     invoiceRepo,
		notificationSvc: notificationSvc,
		locker:          locker,
		config:          config,
		portalBaseURL:   portalBaseURL,
		done:            make(chan bool),
	}
}

// Start begins the dunning scheduler (runs every 6 hours)
func (s *DunningScheduler) Start() {
	s.ticker = time.NewTicker(6 * time.Hour)

	// Run immediately on start
	go s.processDunning()

	go func() {
		for {
			select {
			case <-s.done:
				return
			case <-s.ticker.C:
				s.processDunning()
			}
		}
	}()

	slog.Info("dunning scheduler started (runs every 6 hours)")
}

// Stop stops the scheduler
func (s *DunningScheduler) Stop() {
	s.stopOnce.Do(func() {
		if s.ticker != nil {
			s.ticker.Stop()
		}
		close(s.done)
		slog.Info("dunning scheduler stopped")
	})
}

// processDunning handles all overdue invoices
func (s *DunningScheduler) processDunning() {
	ctx := context.Background()

	// Distributed Lock: Prevent multiple instances from running this job
	lockKey := "scheduler:dunning"
	release, acquired, err := s.locker.Obtain(ctx, lockKey, 30*time.Minute)
	if err != nil {
		slog.Error("failed to obtain lock for dunning scheduler", "error", err)
		return
	}
	if !acquired {
		return // Lock held by another instance
	}
	defer func() {
		if err := release(ctx); err != nil {
			slog.Error("failed to release lock for dunning scheduler", "error", err)
		}
	}()

	// Claim, don't read: the lock above is best-effort (a no-op without Redis,
	// and its lease can lapse mid-sweep), and this was the one money-path
	// sweep without an atomic claim (ADR-003). Each batch leases its rows for
	// dunningClaimLease so a concurrent instance claims a disjoint set;
	// processInvoice then records the real next retry date (or marks the
	// invoice uncollectible), which supersedes the lease. Batches are bounded
	// so a huge backlog is worked across ticks rather than in one unbounded
	// pass.
	total := 0
	for batch := 0; batch < dunningMaxBatchesPerTick; batch++ {
		invoices, err := s.invoiceRepo.ClaimOverdueForDunning(ctx, dunningClaimLease, dunningClaimBatch)
		if err != nil {
			slog.Error("failed to claim overdue invoices", "error", err)
			return
		}
		if len(invoices) == 0 {
			break
		}
		slog.Info("processing overdue invoices for dunning", "count", len(invoices), "batch", batch+1)
		for _, invoice := range invoices {
			s.processInvoice(ctx, invoice)
		}
		total += len(invoices)
		if len(invoices) < dunningClaimBatch {
			break
		}
	}
	if total == 0 {
		slog.Info("no overdue invoices for dunning")
	}
}

const (
	// dunningClaimBatch bounds one claim; dunningMaxBatchesPerTick bounds a tick.
	dunningClaimBatch        = 50
	dunningMaxBatchesPerTick = 20
	// dunningClaimLease keeps a claimed invoice out of other instances' sweeps
	// long enough to email and reschedule it; a crash mid-way returns it to the
	// pool when the lease lapses.
	dunningClaimLease = 15 * time.Minute
	// unattemptedGrace is how long after its due date an invoice nothing tried
	// to charge waits before its first dunning email.
	unattemptedGrace = 24 * time.Hour
)

// processInvoice handles a single overdue invoice
func (s *DunningScheduler) processInvoice(ctx context.Context, invoice domain.OverdueInvoice) {
	// Skip an invoice whose payment is still settling (e.g. an ACH debit in its
	// multi-day `processing` window): don't re-charge it and don't email
	// "payment failed" while the money is on its way. It re-enters dunning only
	// if that attempt ultimately fails. Nil checker ⇒ unchanged behavior.
	if s.attempts != nil {
		inFlight, err := s.attempts.HasInFlightForInvoice(ctx, invoice.ID)
		if err != nil {
			// Fail closed: never advance dunning / write-off / cancel while we
			// cannot confirm whether a payment attempt is still settling.
			slog.Warn("skipping dunning — failed to check in-flight payment attempts",
				"invoice_number", invoice.InvoiceNumber, "invoice_id", invoice.ID, "error", err)
			return
		}
		if inFlight {
			slog.Info("skipping dunning — payment is settling (in-flight attempt)",
				"invoice_number", invoice.InvoiceNumber, "invoice_id", invoice.ID)
			return
		}
	}

	// With no saved card or mandate nothing has tried to collect, and the
	// customer has only just had the invoice email: give them a day to pay
	// before dunning starts, rather than a second email within hours.
	chargeAttempted := invoice.HasSavedCard || invoice.IsMandate
	if !chargeAttempted && time.Since(invoice.DueDate) < unattemptedGrace {
		if err := s.invoiceRepo.UpdateRetryInfo(ctx, invoice.ID, invoice.DueDate.Add(unattemptedGrace), invoice.RetryCount); err != nil {
			slog.Error("failed to defer dunning for unattempted invoice", "invoice_number", invoice.InvoiceNumber, "error", err)
		}
		return
	}

	daysOverdue := int(time.Since(invoice.DueDate).Hours() / 24)

	// Determine dunning level based on retry count
	level := invoice.RetryCount + 1
	if level > 3 {
		level = 3
	}

	// Check if we should mark as uncollectible
	if daysOverdue >= s.config.CancelAfterDays || invoice.RetryCount >= s.config.MaxRetries {
		if err := s.invoiceRepo.MarkAsUncollectible(ctx, invoice.ID); err != nil {
			slog.Error("failed to mark invoice as uncollectible", "invoice_number", invoice.InvoiceNumber, "error", err)
		} else {
			slog.Info("marked invoice as uncollectible", "invoice_number", invoice.InvoiceNumber, "days_overdue", daysOverdue)
			if s.writeOffLedger != nil && s.writeOffReader != nil {
				// The sweep's context names no tenant, but the invoice read is
				// tenant-scoped: carry the invoice's own tenant.
				tenantCtx := context.WithValue(ctx, domain.TenantIDKey, invoice.TenantID)
				if full, ferr := s.writeOffReader.GetByID(tenantCtx, invoice.ID); ferr != nil || full == nil {
					slog.Error("write-off ledger reversal skipped: invoice lookup failed", "invoice_number", invoice.InvoiceNumber, "error", ferr)
				} else {
					if lerr := s.writeOffLedger.RecordInvoiceWriteOff(tenantCtx, full); lerr != nil {
						slog.Error("write-off ledger reversal failed", "invoice_number", invoice.InvoiceNumber, "error", lerr)
					}
					if s.canceler != nil && full.SubscriptionID != nil {
						if cerr := s.canceler.CancelForNonPayment(tenantCtx, invoice.TenantID, *full.SubscriptionID); cerr != nil {
							slog.Error("canceling subscription after write-off failed", "invoice_number", invoice.InvoiceNumber, "error", cerr)
						}
					}
				}
			}
		}
		return
	}

	// Calculate next retry date
	nextRetryDays := s.getNextRetryDays(invoice.RetryCount)
	nextRetry := time.Now().AddDate(0, 0, nextRetryDays)

	// Send dunning email
	data := email.DunningEmailData{
		CustomerName:  invoice.CustomerName,
		CustomerEmail: invoice.CustomerEmail,
		InvoiceNumber: invoice.InvoiceNumber,
		Amount:        formatAmount(invoice.Amount, invoice.Currency),
		DaysOverdue:   daysOverdue,
		RetryCount:    invoice.RetryCount + 1,
		NextRetryDate: nextRetry.Format("January 2, 2006"),
		// Real SPA routes: hosted checkout pays the invoice; the portal login
		// (magic link) fronts the card-update flow. The previous /portal/pay and
		// /portal/payment-methods paths never existed.
		PayNowURL:        fmt.Sprintf("%s/checkout/%s", s.portalBaseURL, invoice.ID),
		UpdatePaymentURL: s.portalBaseURL + "/portal/login",
		ChargeAttempted:  chargeAttempted,
	}

	if err := s.notificationSvc.SendDunningEmail(ctx, level, data); err != nil {
		slog.Error("failed to send dunning email", "invoice_number", invoice.InvoiceNumber, "error", err)
	} else {
		slog.Info("sent dunning email", "level", level, "invoice_number", invoice.InvoiceNumber, "customer_email", invoice.CustomerEmail)
	}

	// Hand off to the RetryWorker for smart dunning — EXCEPT UPI-mandate invoices.
	// The worker's gateway retry (RetryPayment) can't collect a mandate: it just
	// creates a dangling order and never debits the mandate token (ENG-168). And
	// auto-retrying via the mandate itself is unsafe — Razorpay ignores the
	// idempotency header and captures async, so a re-attempt double-charges. So
	// keep mandate invoices on the scheduler's email-dunning path (the pay-now
	// link lets the customer settle interactively; the mandate charges the next
	// cycle) and let them escalate to uncollectible here like any other invoice.
	managedBy := "worker"
	if invoice.IsMandate {
		managedBy = "scheduler"
	}
	if err := s.invoiceRepo.UpdateRetryInfoWithDunning(ctx, invoice.ID, nextRetry, invoice.RetryCount+1, managedBy); err != nil {
		slog.Error("failed to update retry info for invoice", "invoice_number", invoice.InvoiceNumber, "error", err)
	} else if managedBy == "worker" {
		slog.Info("handed invoice to retry worker for smart dunning", "invoice_number", invoice.InvoiceNumber)
	} else {
		slog.Info("mandate invoice kept on email dunning (no gateway auto-retry)", "invoice_number", invoice.InvoiceNumber)
	}
}

// getNextRetryDays returns the number of days until next retry
func (s *DunningScheduler) getNextRetryDays(currentRetryCount int) int {
	if currentRetryCount < len(s.config.RetryDays) {
		return s.config.RetryDays[currentRetryCount]
	}
	// Default to last configured interval
	return s.config.RetryDays[len(s.config.RetryDays)-1]
}
