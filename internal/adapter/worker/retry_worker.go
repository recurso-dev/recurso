package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
	"github.com/recurso-dev/recurso/internal/service"
)

// RecoveryRecorder records recovered-revenue attribution when a retried
// payment succeeds. Implemented by service.DunningRecoveryService.
type RecoveryRecorder interface {
	RecordIfRecovered(ctx context.Context, inv *domain.Invoice) bool
}

// savedMethodCharger charges a customer's saved payment method off-session
// (ENG-5 Phase 2). Implemented by *gateway.StripeGateway; wired only when
// Stripe is configured.
type savedMethodCharger interface {
	ChargeSavedPaymentMethod(ctx context.Context, stripeCustomerID, paymentMethodID string, amount int64, currency, invoiceID, idempotencyKey string) (*port.PaymentResult, error)
}

// customerPaymentLookup resolves a customer's saved payment method. Implemented
// by *db.CustomerRepository.
type customerPaymentLookup interface {
	GetSavedPaymentMethod(ctx context.Context, customerID uuid.UUID) (stripeCustomerID, paymentMethodID string, gatewayConnectionID *uuid.UUID, err error)
}

// invoiceSettler marks an invoice paid through the ledger path (amount_paid,
// recovery attribution, ledger entry, rev-rec schedule) — the same idempotent
// method the checkout and payment webhooks use. Implemented by
// *service.SubscriptionService.
type invoiceSettler interface {
	MarkInvoicePaid(ctx context.Context, invoiceID uuid.UUID) (bool, error)
}

// nonPaymentCanceler ends a subscription dunning has given up on. Implemented
// by *service.SubscriptionService.
type nonPaymentCanceler interface {
	CancelForNonPayment(ctx context.Context, tenantID, subscriptionID uuid.UUID) error
}

// noChargeDuePaymentID marks an invoice settled with nothing left to charge; it
// is not a gateway payment, so it can't be refunded against.
const noChargeDuePaymentID = "no_charge_due"

// writeOffPoster posts the ledger reversal when dunning gives up on an invoice.
// Implemented by *service.LedgerService.
type writeOffPoster interface {
	RecordInvoiceWriteOff(ctx context.Context, invoice *domain.Invoice) error
}

// savedCardChargerRouter routes an off-session charge to the gateway a card was
// saved on (B1 autopay). Implemented by *service.SavedCardGatewayRouter.
type savedCardChargerRouter interface {
	ChargerFor(ctx context.Context, gatewayConnectionID *uuid.UUID) (service.SavedCardCharger, error)
}

type RetryWorker struct {
	invoiceRepo            port.InvoiceRepository
	retryService           *service.SmartRetryService
	gateway                port.PaymentGateway
	notifier               port.Notifier
	dunningCampaignService *service.DunningCampaignService
	recoveryRecorder       RecoveryRecorder
	savedCharger           savedMethodCharger
	customerLookup         customerPaymentLookup
	chargerRouter          savedCardChargerRouter
	settler                invoiceSettler
	writeOffLedger         writeOffPoster
	canceler               nonPaymentCanceler
}

func NewRetryWorker(
	invoiceRepo port.InvoiceRepository,
	retryService *service.SmartRetryService,
	gateway port.PaymentGateway,
	notifier port.Notifier,
) *RetryWorker {
	return &RetryWorker{
		invoiceRepo:  invoiceRepo,
		retryService: retryService,
		gateway:      gateway,
		notifier:     notifier,
	}
}

func (w *RetryWorker) SetDunningCampaignService(svc *service.DunningCampaignService) {
	w.dunningCampaignService = svc
}

func (w *RetryWorker) SetRecoveryRecorder(rr RecoveryRecorder) {
	w.recoveryRecorder = rr
}

// SetSettler routes successful retries through the ledger-posting
// MarkInvoicePaid instead of a bare status update, so recovered payments get
// amount_paid, a ledger entry, and a rev-rec schedule like every other payment.
func (w *RetryWorker) SetSettler(s invoiceSettler) {
	w.settler = s
}

// SetWriteOffLedger wires the ledger reversal posted when retries run out.
// Nil-safe: without it the status still flips, and reconciliation reports the
// missing write-off.
func (w *RetryWorker) SetWriteOffLedger(l writeOffPoster) { w.writeOffLedger = l }

// SetNonPaymentCanceler wires canceling the subscription when retries run out
// and its invoice is written off. Nil-safe.
func (w *RetryWorker) SetNonPaymentCanceler(c nonPaymentCanceler) { w.canceler = c }

// SetSavedMethodCharging wires off-session collection with the customer's saved
// card (ENG-5 Phase 2). When either dependency is nil, retries fall back to the
// interactive gateway path — behavior is unchanged for customers without a
// saved payment method.
func (w *RetryWorker) SetSavedMethodCharging(charger savedMethodCharger, lookup customerPaymentLookup) {
	w.savedCharger = charger
	w.customerLookup = lookup
}

// SetChargerRouter wires BYO-gateway routing (B1 autopay): the retry charges on
// the gateway the card was saved with. nil-safe — without it, the platform
// `savedCharger` is used.
func (w *RetryWorker) SetChargerRouter(router savedCardChargerRouter) {
	w.chargerRouter = router
}

// chargeInvoice attempts collection, preferring the customer's saved payment
// method (charged off-session) when one exists, and falling back to the
// interactive gateway retry otherwise.
func (w *RetryWorker) chargeInvoice(ctx context.Context, inv *domain.Invoice) (*port.PaymentResult, error) {
	// Collect only the OUTSTANDING balance — Total net of any wallet drain and
	// account credit already applied (mirrors renewal.go's amountDue). Charging
	// the full inv.Total here over-charged the customer's card by the wallet/
	// credit portion already settled at invoice generation.
	amountDue := inv.Total - inv.AmountPaid - inv.CreditApplied
	if amountDue <= 0 {
		// Fully covered by wallet/credit — nothing left to collect, so treat it as
		// paid rather than charging the card for an amount that isn't owed.
		return &port.PaymentResult{Success: true, PaymentID: noChargeDuePaymentID}, nil
	}

	if (w.savedCharger != nil || w.chargerRouter != nil) && w.customerLookup != nil {
		stripeCustomerID, paymentMethodID, connID, err := w.customerLookup.GetSavedPaymentMethod(ctx, inv.CustomerID)
		if err == nil && stripeCustomerID != "" && paymentMethodID != "" {
			// B1: charge on the gateway the card was saved on (BYO or platform).
			charger := w.savedCharger
			if w.chargerRouter != nil {
				c, rerr := w.chargerRouter.ChargerFor(ctx, connID)
				if rerr != nil || c == nil {
					// Can't reach the saved card's gateway; fall through to the
					// interactive retry path rather than charge the wrong account.
					slog.Warn("retry: could not resolve saved-card gateway; using interactive retry", "invoice_id", inv.ID, "error", rerr)
					return w.gateway.RetryPayment(ctx, inv.ID.String(), amountDue, inv.Currency)
				}
				charger = c
			}
			// Idempotent per attempt: a worker re-run for the same attempt won't
			// double-charge.
			key := fmt.Sprintf("retry-%s-%d", inv.ID, inv.RetryCount)
			return charger.ChargeSavedPaymentMethod(ctx, stripeCustomerID, paymentMethodID, amountDue, inv.Currency, inv.ID.String(), key)
		}
	}
	return w.gateway.RetryPayment(ctx, inv.ID.String(), amountDue, inv.Currency)
}

// Start runs the worker loop.
func (w *RetryWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second) // Poll every 10s for demo
	defer ticker.Stop()

	slog.Info("retry worker started")

	for {
		select {
		case <-ctx.Done():
			slog.Info("retry worker stopping")
			return
		case <-ticker.C:
			w.processRetries(ctx)
		}
	}
}

func (w *RetryWorker) processRetries(ctx context.Context) {
	// Atomically claim (lease) the due invoices so a second worker instance —
	// Cloud Run scales to many, and the Locker is a no-op without Redis — can't
	// pick up the same rows this cycle (ADR-003). The lease exceeds the poll
	// interval so a row can't lapse back to due while we're still charging it.
	invoices, err := w.invoiceRepo.ClaimDueForRetry(ctx, 10*time.Minute, 10)
	if err != nil {
		slog.Error("retry worker: failed to claim retry invoices", "error", err)
		return
	}

	if len(invoices) > 0 {
		slog.Info("retry worker: found invoices to retry", "count", len(invoices))
	}

	for _, inv := range invoices {
		w.processInvoice(ctx, inv)
	}
}

// writeOff gives up on an invoice the way the dunning scheduler and the manual
// action do: the status transition, then the ledger reversal for this caller
// only. Update runs first so the final attempt's retry count and error persist.
func (w *RetryWorker) writeOff(ctx context.Context, inv *domain.Invoice) {
	if err := w.invoiceRepo.Update(ctx, inv); err != nil {
		slog.Error("retry worker: failed to record final attempt", "invoice_id", inv.ID, "error", err)
		return
	}
	transitioned, err := w.invoiceRepo.MarkUncollectibleScoped(ctx, inv.TenantID, inv.ID)
	if err != nil {
		slog.Error("retry worker: failed to mark invoice uncollectible", "invoice_id", inv.ID, "error", err)
		return
	}
	if !transitioned {
		return
	}
	tenantCtx := context.WithValue(ctx, domain.TenantIDKey, inv.TenantID)
	full, err := w.invoiceRepo.GetByID(tenantCtx, inv.ID)
	if err != nil || full == nil {
		slog.Error("retry worker: write-off ledger reversal skipped: invoice lookup failed", "invoice_id", inv.ID, "error", err)
		return
	}
	if err := w.writeOffLedger.RecordInvoiceWriteOff(tenantCtx, full); err != nil {
		slog.Error("retry worker: write-off ledger reversal failed", "invoice_id", inv.ID, "error", err)
	}
	if w.canceler != nil && full.SubscriptionID != nil {
		if err := w.canceler.CancelForNonPayment(tenantCtx, inv.TenantID, *full.SubscriptionID); err != nil {
			slog.Error("retry worker: canceling subscription after write-off failed", "invoice_id", inv.ID, "error", err)
		}
	}
}

func (w *RetryWorker) processInvoice(ctx context.Context, inv *domain.Invoice) {
	slog.Info("retry worker: retrying invoice", "invoice_number", inv.InvoiceNumber, "attempt", inv.RetryCount+1)

	// 1. Attempt payment — via the customer's saved method (off-session) when
	// available, else the interactive gateway path.
	result, err := w.chargeInvoice(ctx, inv)
	if err != nil {
		// Infrastructure error (network, etc.) — schedule short retry, don't record outcome
		slog.Warn("retry worker: gateway infra error, scheduling 5min retry", "invoice_number", inv.InvoiceNumber, "error", err)
		shortRetry := time.Now().Add(5 * time.Minute)
		inv.NextRetryAt = &shortRetry
		if updateErr := w.invoiceRepo.Update(ctx, inv); updateErr != nil {
			slog.Error("retry worker: failed to update invoice", "invoice_id", inv.ID, "error", updateErr)
		}
		return
	}

	// 2. Record outcome for the PREVIOUS action (if one was tracked)
	if inv.DunningActionID != "" && inv.DunningContextKey != "" {
		outcome := "failure"
		reward := 0.0
		if result.Success {
			outcome = "success"
			reward = 1.0
		}

		historyErr := w.retryService.RecordOutcome(ctx, domain.DunningHistory{
			ID:            uuid.New(),
			TenantID:      inv.TenantID,
			InvoiceID:     inv.ID,
			ContextKey:    inv.DunningContextKey,
			ActionID:      inv.DunningActionID,
			RetryInterval: getDurationSeconds(inv.DunningActionID),
			Outcome:       outcome,
			Reward:        reward,
			CreatedAt:     time.Now(),
		})
		if historyErr != nil {
			slog.Error("retry worker: failed to record outcome", "invoice_number", inv.InvoiceNumber, "error", historyErr)
		} else {
			slog.Info("retry worker: recorded outcome", "outcome", outcome, "action_id", inv.DunningActionID, "context_key", inv.DunningContextKey)
		}
	}

	// 3. Handle result
	if result.Success {
		slog.Info("retry worker: payment succeeded", "invoice_number", inv.InvoiceNumber, "payment_id", result.PaymentID)
		// Refunds are issued against this id. Recorded here too because the
		// webhook that also records it can arrive late or not at all.
		if result.PaymentID != "" && result.PaymentID != noChargeDuePaymentID {
			if err := w.invoiceRepo.SetGatewayPaymentID(ctx, inv.TenantID, inv.ID, result.PaymentID); err != nil {
				slog.Error("retry worker: failed to record payment id", "invoice_id", inv.ID, "payment_id", result.PaymentID, "error", err)
			}
		}
		if w.settler != nil {
			// Settle through the ledger path — the same idempotent method the
			// checkout and payment webhooks use, so amount_paid, recovery
			// attribution, the ledger entry, and the rev-rec schedule all
			// happen here rather than in a racing webhook that would no-op on
			// an already-paid invoice. The worker's ctx carries no tenant, so
			// inject the invoice's own (same as the webhook handlers).
			tenantCtx := context.WithValue(ctx, domain.TenantIDKey, inv.TenantID)
			if _, err := w.settler.MarkInvoicePaid(tenantCtx, inv.ID); err != nil {
				// Leave dunning state untouched: the next poll retries and the
				// settle is idempotent, so nothing is lost or double-posted.
				slog.Error("retry worker: failed to settle invoice", "invoice_id", inv.ID, "error", err)
				return
			}
			// Re-read the settled row before clearing dunning state — Update
			// writes the full struct and would clobber paid_at/amount_paid.
			settled, err := w.invoiceRepo.GetByID(tenantCtx, inv.ID)
			if err != nil || settled == nil {
				slog.Error("retry worker: failed to reload settled invoice", "invoice_id", inv.ID, "error", err)
				return
			}
			settled.NextRetryAt = nil
			settled.DunningActionID = ""
			settled.DunningContextKey = ""
			settled.LastPaymentError = ""
			if updateErr := w.invoiceRepo.Update(ctx, settled); updateErr != nil {
				slog.Error("retry worker: failed to clear dunning state", "invoice_id", inv.ID, "error", updateErr)
			}
		} else {
			// No settler wired (tests / minimal setups): the legacy direct
			// update, which skips the ledger and rev-rec.
			now := time.Now()
			inv.Status = domain.InvoiceStatusPaid
			inv.PaidAt = &now
			inv.AmountPaid = inv.Total
			// Snapshot before dunning fields are cleared — recovery attribution
			// needs retry_count and the action that was in effect at payment time.
			recoverySnapshot := *inv
			inv.NextRetryAt = nil
			inv.DunningActionID = ""
			inv.DunningContextKey = ""
			inv.LastPaymentError = ""
			if updateErr := w.invoiceRepo.Update(ctx, inv); updateErr != nil {
				slog.Error("retry worker: failed to mark invoice as paid", "invoice_id", inv.ID, "error", updateErr)
			} else if w.recoveryRecorder != nil {
				// Recovered revenue attribution (idempotent, non-fatal)
				w.recoveryRecorder.RecordIfRecovered(ctx, &recoverySnapshot)
			}
		}

		// Mark dunning campaign as recovered
		if w.dunningCampaignService != nil {
			if err := w.dunningCampaignService.MarkRecovered(ctx, inv.ID); err != nil {
				slog.Error("retry worker: failed to mark dunning campaign recovered", "invoice_id", inv.ID, "error", err)
			}
		}
		return
	}

	// 4. Payment failed — decide next retry
	inv.RetryCount++
	errorCode := result.ErrorCode
	if errorCode == "" {
		errorCode = "GENERIC_FAILURE"
	}
	inv.LastPaymentError = errorCode

	decision := w.retryService.DecideRetry(ctx, inv, errorCode)
	if decision == nil {
		// Max retries reached
		slog.Warn("retry worker: max retries reached, marking uncollectible", "invoice_number", inv.InvoiceNumber)
		inv.NextRetryAt = nil
		inv.DunningActionID = ""
		inv.DunningContextKey = ""
		if w.writeOffLedger != nil {
			w.writeOff(ctx, inv)
			return
		}
		inv.Status = domain.InvoiceStatusUncollectible
		if updateErr := w.invoiceRepo.Update(ctx, inv); updateErr != nil {
			slog.Error("retry worker: failed to mark invoice uncollectible", "invoice_id", inv.ID, "error", updateErr)
		}
		return
	}

	// 5. Schedule next retry with RL decision tracking
	slog.Warn("retry worker: payment failed, scheduling next retry", "error_code", errorCode, "action_id", decision.Action.ID, "next_retry_at", decision.NextRetryAt)
	inv.NextRetryAt = &decision.NextRetryAt
	inv.Status = domain.InvoiceStatusPastDue
	inv.DunningActionID = decision.Action.ID
	inv.DunningContextKey = decision.ContextKey

	if updateErr := w.invoiceRepo.Update(ctx, inv); updateErr != nil {
		slog.Error("retry worker: failed to update invoice", "invoice_id", inv.ID, "error", updateErr)
	}
}

// getDurationSeconds maps action ID to its interval in seconds
func getDurationSeconds(actionID string) int64 {
	for _, a := range domain.DefaultDunningActions {
		if a.ID == actionID {
			return int64(a.Interval.Seconds())
		}
	}
	return 86400 // default 24h
}
