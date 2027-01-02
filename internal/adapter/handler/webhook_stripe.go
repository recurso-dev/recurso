package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/service"
	"github.com/stripe/stripe-go/v76"
	"github.com/stripe/stripe-go/v76/webhook"
)

// HandleStripe handles incoming Stripe webhook events.
func (h *WebhookHandler) HandleStripe(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		h.logger.Error("failed to read stripe webhook body", "error", err)
		respondError(c, http.StatusBadRequest, codeValidationFailed, "failed to read body")
		return
	}

	// 1. Verify Signature. Fail CLOSED: an unconfigured secret must REJECT the
	// webhook, never process it unverified — otherwise a forged
	// invoice.payment_succeeded / checkout.session.completed with a known
	// invoice_id would settle an invoice with no real payment on a misconfigured
	// deploy. (Razorpay fails closed the same way; this path previously fell open,
	// only logging a warning — ENG-175.)
	if h.stripeWebhookSecret == "" && c.Param("connID") == "" {
		h.logger.Error("STRIPE_WEBHOOK_SECRET not set — rejecting webhook (fail closed)", "ip", c.ClientIP())
		respondError(c, http.StatusServiceUnavailable, codeInternalError, "webhook verification not configured")
		return
	}
	// Per-connection route (:connID) verifies with that tenant's own webhook
	// secret; the legacy route uses the env secret.
	stripeSecret, ok := h.webhookSecretFor(c, domain.GatewayStripe, h.stripeWebhookSecret)
	if !ok {
		return
	}
	// IgnoreAPIVersionMismatch keeps HMAC verification but tolerates events
	// stamped with a different Stripe API version than the pinned stripe-go
	// release (accounts commonly emit an older default version) — Stripe's
	// recommended handling; without it every delivery 401s.
	event, err := webhook.ConstructEventWithOptions(body, c.GetHeader("Stripe-Signature"), stripeSecret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		h.logger.Warn("stripe webhook signature verification failed",
			"error", err,
			"ip", c.ClientIP(),
		)
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "invalid signature")
		return
	}

	h.logger.Info("stripe webhook received", "event_type", event.Type)
	ctx := c.Request.Context()

	// Idempotency: skip an event we've already fully processed. Stripe redelivers
	// on non-2xx and can deliver duplicates; without this a redelivery re-runs
	// non-idempotent side effects (the payment-failed email, the dunning bandit
	// outcome). Recorded only on success below, so a failed delivery still
	// retries (ENG-162).
	if h.alreadyProcessed(c, "stripe", event.ID) {
		return
	}

	var handlerErr error
	switch event.Type {
	case "payment_intent.succeeded":
		handlerErr = h.handlePaymentIntentSucceeded(ctx, event)
	case "payment_intent.processing":
		handlerErr = h.handlePaymentIntentProcessing(ctx, event)
	case "payment_intent.payment_failed":
		handlerErr = h.handlePaymentIntentPaymentFailed(ctx, event)
	case "invoice.payment_failed":
		handlerErr = h.handleInvoicePaymentFailed(ctx, event)
	case "customer.subscription.deleted":
		handlerErr = h.handleSubscriptionDeleted(ctx, event)
	case "charge.refunded":
		handlerErr = h.handleChargeRefunded(ctx, event)
	case "charge.refund.updated", "refund.updated", "refund.failed":
		handlerErr = h.handleStripeRefundUpdated(ctx, event)
	default:
		h.logger.Info("stripe webhook event ignored", "event_type", event.Type)
	}

	if handlerErr != nil {
		respondInternalError(c, handlerErr)
		return
	}

	// Processed cleanly — record it so a redelivery is ignored.
	h.markProcessed(ctx, "stripe", event.ID, string(event.Type))

	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *WebhookHandler) handlePaymentIntentSucceeded(ctx context.Context, event stripe.Event) error {
	var pi stripe.PaymentIntent
	if err := json.Unmarshal(event.Data.Raw, &pi); err != nil {
		h.logger.Error("failed to unmarshal payment intent", "error", err)
		return fmt.Errorf("failed to unmarshal payment intent: %w", err)
	}

	invoiceIDStr := pi.Metadata["invoice_id"]
	if invoiceIDStr == "" {
		h.logger.Info("stripe payment_intent.succeeded ignored — no invoice_id in metadata",
			"payment_intent_id", pi.ID,
		)
		return nil
	}

	invoiceID, err := uuid.Parse(invoiceIDStr)
	if err != nil {
		h.logger.Warn("invalid invoice_id in stripe metadata", "invoice_id", invoiceIDStr)
		return nil //nolint:nilerr // malformed metadata is not retryable; ack so Stripe stops redelivering
	}

	// MarkInvoicePaid reads the invoice through the tenant-scoped repository,
	// and webhook requests carry no tenant — load the invoice and inject its
	// own tenant id (same as the Razorpay handler).
	inv, err := h.invoiceRepo.GetByIDPublic(ctx, invoiceID)
	if err != nil {
		h.logger.Error("failed to load invoice for stripe payment webhook", "invoice_id", invoiceID, "error", err)
		return fmt.Errorf("failed to load invoice %s: %w", invoiceID, err)
	}
	if inv == nil {
		h.logger.Warn("stripe payment_intent.succeeded ignored — invoice not found", "invoice_id", invoiceID)
		return nil
	}
	if !invoiceBelongsToWebhookConn(ctx, inv) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's invoice — ignoring",
			"invoice_id", inv.ID, "conn_tenant", webhookConnTenant(ctx), "invoice_tenant", inv.TenantID)
		return nil
	}
	if pi.Currency != "" && inv.Currency != "" && !strings.EqualFold(string(pi.Currency), inv.Currency) {
		h.logger.Error("stripe payment currency mismatch — refusing to settle invoice",
			"invoice_id", inv.ID, "pi_id", pi.ID, "pi_currency", pi.Currency, "invoice_currency", inv.Currency)
		return nil
	}
	if expected := checkoutAmountDue(inv); expected > 0 && pi.AmountReceived > 0 && pi.AmountReceived < expected {
		h.logger.Error("stripe payment amount below invoice amount due — refusing to settle invoice",
			"invoice_id", inv.ID, "pi_id", pi.ID, "amount_received", pi.AmountReceived, "amount_due", expected)
		return nil
	}

	ctxWithTenant := context.WithValue(ctx, domain.TenantIDKey, inv.TenantID)
	transitioned, err := h.subService.MarkInvoicePaid(ctxWithTenant, invoiceID)
	if err != nil {
		h.logger.Error("failed to mark invoice paid via stripe webhook",
			"invoice_id", invoiceID,
			"error", err,
		)
		return fmt.Errorf("failed to mark invoice paid: %w", err)
	}

	h.logger.Info("invoice marked paid via stripe webhook", "invoice_id", invoiceID)

	// Persist the gateway payment id — refunds are issued against it.
	if h.invoiceRepo != nil && pi.ID != "" {
		if err := h.invoiceRepo.SetGatewayPaymentID(ctx, inv.TenantID, invoiceID, pi.ID); err != nil {
			h.logger.Error("failed to record gateway payment id",
				"invoice_id", invoiceID,
				"payment_id", pi.ID,
				"error", err,
			)
		}
	}

	// The buyer may never return to the checkout success page, so this is also
	// where a checkout's card gets saved. Save is a no-op for any other intent.
	h.checkoutAutopay.Save(ctxWithTenant, inv, pi.ID)

	// Record the dunning success only when THIS delivery performed the paid
	// transition, so a redelivered payment_intent.succeeded (or a second settler)
	// can't double-count the dunning bandit's reward (ENG-162).
	if transitioned {
		h.recordDunningSuccess(ctx, invoiceID)
	}

	// Settle the async payment attempt (ACH). Best-effort — the invoice is the
	// source of truth; a missing/failed attempt update must not fail the webhook.
	h.settleAttempt(ctx, pi.ID)
	return nil
}

// paymentAttemptStore is the ACH settlement-state persistence the Stripe webhook
// needs. *db.PaymentAttemptRepository satisfies it. Nil-safe via SetPaymentAttempts.
type paymentAttemptStore interface {
	Create(ctx context.Context, a *domain.PaymentAttempt) error
	GetByPaymentIntentID(ctx context.Context, paymentIntentID string) (*domain.PaymentAttempt, error)
	UpdateStatusByPaymentIntent(ctx context.Context, paymentIntentID string, status domain.PaymentAttemptStatus, failureCode string, settledAt *time.Time) error
}

// settleAttempt advances an existing attempt to succeeded (idempotent, best-effort).
func (h *WebhookHandler) settleAttempt(ctx context.Context, paymentIntentID string) {
	if h.paymentAttempts == nil || paymentIntentID == "" {
		return
	}
	existing, err := h.paymentAttempts.GetByPaymentIntentID(ctx, paymentIntentID)
	if err != nil || existing == nil {
		return
	}
	if !tenantBelongsToWebhookConn(ctx, existing.TenantID) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's payment attempt — ignoring settle",
			"payment_intent_id", paymentIntentID, "conn_tenant", webhookConnTenant(ctx), "attempt_tenant", existing.TenantID)
		return
	}
	now := time.Now().UTC()
	if err := h.paymentAttempts.UpdateStatusByPaymentIntent(ctx, paymentIntentID, domain.PaymentAttemptSucceeded, "", &now); err != nil {
		h.logger.Error("failed to settle payment attempt", "payment_intent_id", paymentIntentID, "error", err)
	}
}

// handlePaymentIntentProcessing records an ACH debit that has entered the
// multi-day `processing` window (payment_intent.processing). The invoice stays
// `open`; the attempt row is what makes the in-flight state visible (and stops
// dunning re-charging). Upsert-by-PaymentIntent keeps redeliveries idempotent.
func (h *WebhookHandler) handlePaymentIntentProcessing(ctx context.Context, event stripe.Event) error {
	if h.paymentAttempts == nil {
		return nil
	}
	var pi stripe.PaymentIntent
	if err := json.Unmarshal(event.Data.Raw, &pi); err != nil {
		return fmt.Errorf("failed to unmarshal payment intent: %w", err)
	}
	invoiceID, ok := parseInvoiceMetadata(h, pi)
	if !ok {
		return nil
	}
	inv, err := h.invoiceRepo.GetByIDPublic(ctx, invoiceID)
	if err != nil {
		return fmt.Errorf("failed to load invoice %s: %w", invoiceID, err)
	}
	if inv == nil {
		return nil
	}
	if !invoiceBelongsToWebhookConn(ctx, inv) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's invoice — ignoring",
			"invoice_id", inv.ID, "conn_tenant", webhookConnTenant(ctx), "invoice_tenant", inv.TenantID)
		return nil
	}
	if existing, _ := h.paymentAttempts.GetByPaymentIntentID(ctx, pi.ID); existing != nil {
		if !tenantBelongsToWebhookConn(ctx, existing.TenantID) {
			h.logger.Warn("BYO stripe webhook referenced another tenant's payment attempt — ignoring processing",
				"payment_intent_id", pi.ID, "conn_tenant", webhookConnTenant(ctx), "attempt_tenant", existing.TenantID)
			return nil
		}
		return h.paymentAttempts.UpdateStatusByPaymentIntent(ctx, pi.ID, domain.PaymentAttemptProcessing, "", nil)
	}
	return h.paymentAttempts.Create(ctx, &domain.PaymentAttempt{
		TenantID:               inv.TenantID,
		InvoiceID:              invoiceID,
		Gateway:                "stripe",
		Method:                 paymentMethodOfPI(pi),
		GatewayPaymentIntentID: pi.ID,
		Status:                 domain.PaymentAttemptProcessing,
		Amount:                 pi.Amount,
	})
}

// handlePaymentIntentPaymentFailed marks an ACH attempt failed (with its return
// code) when the debit fails at settlement time (days later). The invoice was
// never marked paid, so it simply stays open for dunning to resume.
func (h *WebhookHandler) handlePaymentIntentPaymentFailed(ctx context.Context, event stripe.Event) error {
	if h.paymentAttempts == nil {
		return nil
	}
	var pi stripe.PaymentIntent
	if err := json.Unmarshal(event.Data.Raw, &pi); err != nil {
		return fmt.Errorf("failed to unmarshal payment intent: %w", err)
	}
	if pi.ID == "" {
		return nil
	}
	existing, _ := h.paymentAttempts.GetByPaymentIntentID(ctx, pi.ID)
	if existing == nil {
		return nil // not an attempt we're tracking
	}
	if !tenantBelongsToWebhookConn(ctx, existing.TenantID) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's payment attempt — ignoring failure",
			"payment_intent_id", pi.ID, "conn_tenant", webhookConnTenant(ctx), "attempt_tenant", existing.TenantID)
		return nil
	}
	if h.invoiceRepo != nil {
		inv, err := h.invoiceRepo.GetByIDPublic(ctx, existing.InvoiceID)
		if err != nil {
			return fmt.Errorf("failed to load invoice %s: %w", existing.InvoiceID, err)
		}
		if inv != nil && !invoiceBelongsToWebhookConn(ctx, inv) {
			h.logger.Warn("BYO stripe webhook referenced another tenant's payment attempt — ignoring",
				"invoice_id", inv.ID, "conn_tenant", webhookConnTenant(ctx), "invoice_tenant", inv.TenantID)
			return nil
		}
	} else if webhookConnTenant(ctx) != uuid.Nil {
		// Fail closed on a BYO webhook if we cannot verify ownership.
		return nil
	}
	code := ""
	if pi.LastPaymentError != nil {
		code = string(pi.LastPaymentError.Code)
		if code == "" {
			code = string(pi.LastPaymentError.DeclineCode)
		}
	}
	return h.paymentAttempts.UpdateStatusByPaymentIntent(ctx, pi.ID, domain.PaymentAttemptFailed, code, nil)
}

// parseInvoiceMetadata pulls a valid invoice UUID out of a PaymentIntent's
// metadata, logging + returning false when absent/malformed.
func parseInvoiceMetadata(h *WebhookHandler, pi stripe.PaymentIntent) (uuid.UUID, bool) {
	s := pi.Metadata["invoice_id"]
	if s == "" {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s)
	if err != nil {
		h.logger.Warn("invalid invoice_id in stripe metadata", "invoice_id", s)
		return uuid.Nil, false
	}
	return id, true
}

// paymentMethodOfPI reports the payment method (e.g. "us_bank_account") a
// PaymentIntent used, from its declared method types.
func paymentMethodOfPI(pi stripe.PaymentIntent) string {
	if len(pi.PaymentMethodTypes) > 0 {
		return pi.PaymentMethodTypes[0]
	}
	return ""
}

func (h *WebhookHandler) handleInvoicePaymentFailed(ctx context.Context, event stripe.Event) error {
	var stripeInvoice stripe.Invoice
	if err := json.Unmarshal(event.Data.Raw, &stripeInvoice); err != nil {
		h.logger.Error("failed to unmarshal stripe invoice", "error", err)
		return fmt.Errorf("failed to unmarshal stripe invoice: %w", err)
	}

	invoiceIDStr := stripeInvoice.Metadata["invoice_id"]
	if invoiceIDStr == "" {
		h.logger.Info("stripe invoice.payment_failed ignored — no invoice_id in metadata",
			"stripe_invoice_id", stripeInvoice.ID,
		)
		return nil
	}

	invoiceID, err := uuid.Parse(invoiceIDStr)
	if err != nil {
		h.logger.Warn("invalid invoice_id in stripe invoice metadata", "invoice_id", invoiceIDStr)
		return nil //nolint:nilerr // malformed metadata is not retryable; ack so Stripe stops redelivering
	}

	inv, err := h.invoiceRepo.GetByIDPublic(ctx, invoiceID)
	if err != nil || inv == nil {
		h.logger.Error("failed to fetch invoice for payment failure",
			"invoice_id", invoiceID,
			"error", err,
		)
		return fmt.Errorf("failed to fetch invoice %s: %w", invoiceID, err)
	}
	if !invoiceBelongsToWebhookConn(ctx, inv) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's invoice — ignoring",
			"invoice_id", inv.ID, "conn_tenant", webhookConnTenant(ctx), "invoice_tenant", inv.TenantID)
		return nil
	}
	if inv.Status == domain.InvoiceStatusPaid || inv.Status == domain.InvoiceStatusVoid {
		h.logger.Info("stripe invoice.payment_failed ignored — invoice already settled or void",
			"invoice_id", inv.ID, "status", inv.Status)
		return nil
	}

	inv.Status = domain.InvoiceStatusPastDue
	inv.LastPaymentError = stripeInvoice.Metadata["error_message"]
	if inv.LastPaymentError == "" && stripeInvoice.LastFinalizationError != nil {
		inv.LastPaymentError = stripeInvoice.LastFinalizationError.Msg
	}

	if err := h.invoiceRepo.Update(ctx, inv); err != nil {
		h.logger.Error("failed to update invoice to past_due",
			"invoice_id", invoiceID,
			"error", err,
		)
		return fmt.Errorf("failed to update invoice to past_due: %w", err)
	}

	h.logger.Info("invoice marked past_due via stripe webhook", "invoice_id", invoiceID)
	h.recordDunningFailure(ctx, invoiceID)

	// Trigger dunning campaign
	if h.dunningCampaignService != nil {
		if err := h.dunningCampaignService.TriggerCampaign(ctx, invoiceID, "payment_failed"); err != nil {
			h.logger.Error("failed to trigger dunning campaign", "error", err, "invoice_id", invoiceID)
		}
	}

	// Send payment failed notification
	if h.notificationService != nil && h.customerRepo != nil {
		ctxWithTenant := context.WithValue(ctx, domain.TenantIDKey, inv.TenantID)
		customer, custErr := h.customerRepo.GetByID(ctxWithTenant, inv.CustomerID)
		if custErr != nil {
			h.logger.Error("failed to fetch customer for payment failed notification", "error", custErr, "customer_id", inv.CustomerID)
		} else if customer != nil {
			failureReason := inv.LastPaymentError
			if failureReason == "" {
				failureReason = "Payment was declined by your bank"
			}
			err := h.notificationService.SendPaymentFailed(ctxWithTenant, service.PaymentFailedData{
				CustomerName:  stringOrEmpty(customer.Name),
				CustomerEmail: customer.Email,
				InvoiceNumber: inv.InvoiceNumber,
				Amount:        formatInvoiceAmount(inv.Total, inv.Currency),
				FailureReason: failureReason,
			})
			if err != nil {
				h.logger.Error("failed to send payment failed notification", "error", err, "invoice_id", invoiceID)
			}
		}
	}

	return nil
}

func (h *WebhookHandler) handleSubscriptionDeleted(ctx context.Context, event stripe.Event) error {
	var stripeSub stripe.Subscription
	if err := json.Unmarshal(event.Data.Raw, &stripeSub); err != nil {
		h.logger.Error("failed to unmarshal stripe subscription", "error", err)
		return fmt.Errorf("failed to unmarshal stripe subscription: %w", err)
	}

	if h.subRepo == nil {
		h.logger.Error("subscription repository not available for stripe webhook")
		return fmt.Errorf("subscription repository not configured")
	}

	sub, err := h.subRepo.GetByStripeSubscriptionID(ctx, stripeSub.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// No local subscription maps to this Stripe id — it was created
			// outside Recurso, already removed, or never synced. There is nothing
			// to cancel, and retrying can't change that, so ACK (return nil → 200)
			// instead of erroring: a 500 here makes Stripe redeliver the same
			// deletion indefinitely.
			h.logger.Info("stripe subscription.deleted for unknown subscription; acking",
				"stripe_subscription_id", stripeSub.ID)
			return nil
		}
		h.logger.Error("failed to find subscription by stripe ID",
			"stripe_subscription_id", stripeSub.ID,
			"error", err,
		)
		return fmt.Errorf("failed to find subscription by stripe ID %s: %w", stripeSub.ID, err)
	}

	if sub == nil {
		return nil
	}
	if !tenantBelongsToWebhookConn(ctx, sub.TenantID) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's subscription — ignoring",
			"subscription_id", sub.ID, "stripe_subscription_id", stripeSub.ID,
			"conn_tenant", webhookConnTenant(ctx), "subscription_tenant", sub.TenantID)
		return nil
	}

	// Use Cancel with tenant context
	ctxWithTenant := context.WithValue(ctx, domain.TenantIDKey, sub.TenantID)
	_, err = h.subService.Cancel(ctxWithTenant, sub.TenantID, sub.ID, true, "stripe_webhook", "subscription deleted in Stripe")
	if err != nil {
		h.logger.Error("failed to cancel subscription via stripe webhook",
			"subscription_id", sub.ID,
			"stripe_subscription_id", stripeSub.ID,
			"error", err,
		)
		return fmt.Errorf("failed to cancel subscription: %w", err)
	}

	h.logger.Info("subscription canceled via stripe webhook",
		"subscription_id", sub.ID,
		"stripe_subscription_id", stripeSub.ID,
	)
	return nil
}

// handleChargeRefunded consumes Stripe charge.refunded. The event carries the
// charge with its refunds; each refund is applied to the credit note that
// owns it (pending → processed / refund_failed).
func (h *WebhookHandler) handleChargeRefunded(ctx context.Context, event stripe.Event) error {
	if h.creditNoteService == nil {
		h.logger.Info("credit note service not configured, ignoring charge.refunded")
		return nil
	}

	var ch stripe.Charge
	if err := json.Unmarshal(event.Data.Raw, &ch); err != nil {
		h.logger.Error("failed to unmarshal stripe charge", "error", err)
		return fmt.Errorf("failed to unmarshal stripe charge: %w", err)
	}

	if ch.Refunds == nil || len(ch.Refunds.Data) == 0 {
		h.logger.Info("stripe charge.refunded carried no refund objects", "charge_id", ch.ID)
		return nil
	}

	for _, ref := range ch.Refunds.Data {
		if ref == nil || ref.ID == "" {
			continue
		}
		if err := h.applyStripeRefund(ctx, ref); err != nil {
			return err
		}
	}
	return nil
}

// handleStripeRefundUpdated consumes refund-object events
// (charge.refund.updated, refund.updated, refund.failed) — these are how
// Stripe reports asynchronous refund failures after the initial submission.
func (h *WebhookHandler) handleStripeRefundUpdated(ctx context.Context, event stripe.Event) error {
	if h.creditNoteService == nil {
		h.logger.Info("credit note service not configured, ignoring stripe refund event", "event_type", event.Type)
		return nil
	}

	var ref stripe.Refund
	if err := json.Unmarshal(event.Data.Raw, &ref); err != nil {
		h.logger.Error("failed to unmarshal stripe refund", "error", err)
		return fmt.Errorf("failed to unmarshal stripe refund: %w", err)
	}
	if ref.ID == "" {
		h.logger.Info("stripe refund event carried no refund id", "event_type", event.Type)
		return nil
	}
	return h.applyStripeRefund(ctx, &ref)
}

// applyStripeRefund advances the credit note owning a Stripe refund based on
// the refund's reported status. Refunds still pending at the gateway are left
// alone; refund ids that match no credit note are logged and swallowed so the
// webhook is acknowledged (Stripe retries non-2xx responses indefinitely).
func (h *WebhookHandler) applyStripeRefund(ctx context.Context, ref *stripe.Refund) error {
	var succeeded bool
	reason := ""
	switch ref.Status {
	case stripe.RefundStatusSucceeded:
		succeeded = true
	case stripe.RefundStatusFailed, stripe.RefundStatusCanceled:
		reason = string(ref.FailureReason)
		if reason == "" {
			reason = fmt.Sprintf("stripe reported refund status %q", ref.Status)
		}
	default:
		// pending / requires_action — nothing to advance yet; a later event
		// will settle it.
		h.logger.Info("stripe refund not settled yet, leaving credit note pending",
			"refund_id", ref.ID, "refund_status", ref.Status)
		return nil
	}

	err := h.creditNoteService.ProcessGatewayRefundEvent(ctx, ref.ID, succeeded, reason, webhookConnTenant(ctx))
	if errors.Is(err, service.ErrRefundNotFound) {
		// No credit note owns this refund. A merchant-initiated refund always
		// has one; a succeeded refund with none is an involuntary bank claw-back
		// — an ACH return (Inc 3c). Reopen the invoice and reverse the settled
		// cash if we can tie it to a tracked ACH attempt.
		if succeeded {
			return h.handleACHReturn(ctx, ref)
		}
		h.logger.Info("stripe refund event ignored — no matching credit note", "refund_id", ref.ID)
		return nil
	}
	if err != nil {
		h.logger.Error("failed to process stripe refund event", "refund_id", ref.ID, "error", err)
	}
	return err
}

// handleACHReturn treats a succeeded refund that owns no credit note as an
// involuntary ACH return: the us_bank_account debit cleared and settled the
// invoice, then the bank clawed it back days later. It marks the settled
// attempt `returned` and reverses the settlement — the invoice reopens
// (paid → past_due) and the settlement cash leg is inverted (DR AR / CR Cash,
// ledger code 19). Both steps are idempotent: a redelivered return finds the
// attempt already returned and the invoice already reopened and no-ops, so the
// ledger reversal posts exactly once (guarded further by the
// (reference_id, code) unique index). Best-effort attribution — a refund we
// can't tie to a tracked ACH attempt (e.g. an unexpected card refund with no
// credit note) is logged and swallowed so Stripe's webhook is acknowledged.
func (h *WebhookHandler) handleACHReturn(ctx context.Context, ref *stripe.Refund) error {
	if h.paymentAttempts == nil || h.subService == nil {
		h.logger.Info("stripe refund with no credit note ignored — ACH return handling not configured", "refund_id", ref.ID)
		return nil
	}
	piID := ""
	if ref.PaymentIntent != nil {
		piID = ref.PaymentIntent.ID
	}
	if piID == "" {
		h.logger.Info("stripe refund with no credit note carried no payment intent — ignored", "refund_id", ref.ID)
		return nil
	}

	attempt, err := h.paymentAttempts.GetByPaymentIntentID(ctx, piID)
	if err != nil {
		h.logger.Error("failed to load payment attempt for ACH return", "payment_intent_id", piID, "error", err)
		return fmt.Errorf("load payment attempt for ACH return: %w", err)
	}
	if attempt == nil {
		// Cards settle synchronously and never create attempts, so a refund with
		// no credit note AND no attempt is nothing we track — swallow it.
		h.logger.Info("stripe refund with no credit note and no ACH attempt — ignored",
			"refund_id", ref.ID, "payment_intent_id", piID)
		return nil
	}
	if !tenantBelongsToWebhookConn(ctx, attempt.TenantID) {
		h.logger.Warn("BYO stripe webhook referenced another tenant's ACH return — ignoring",
			"refund_id", ref.ID, "payment_intent_id", piID,
			"conn_tenant", webhookConnTenant(ctx), "attempt_tenant", attempt.TenantID)
		return nil
	}

	// Classification guards (QA finding B): "succeeded refund with no credit
	// note" alone is too loose — a merchant refunding directly in the Stripe
	// Dashboard (bypassing Recurso's credit-note flow) produces the same
	// signature, and treating THAT as a bank return would reopen the invoice
	// and dun the customer for money the merchant deliberately gave back.
	// Every guard fails SAFE: skip the reopen (invoice stays paid; an operator
	// can reconcile a skipped genuine return by hand — the reverse mistake,
	// dunning a refunded customer, is not recoverable by us).

	// (1) Only bank debits can bounce after settling. An attempt on any other
	// method with a stray refund is not a return.
	if attempt.Method != "" && attempt.Method != "us_bank_account" {
		h.logger.Warn("refund with no credit note on a non-bank-debit attempt — not a bank return; ignoring",
			"refund_id", ref.ID, "payment_intent_id", piID, "method", attempt.Method)
		return nil
	}
	// (2) Merchant-initiated refunds carry a merchant-set reason; involuntary
	// bank returns are Stripe-initiated and don't. Books note: the merchant
	// refunded out-of-band, so no credit note exists — flag for review.
	switch ref.Reason {
	case stripe.RefundReasonRequestedByCustomer, stripe.RefundReasonDuplicate, stripe.RefundReasonFraudulent:
		h.logger.Warn("merchant-initiated refund with no credit note on an ACH invoice — NOT a bank return; invoice stays paid. Refund issued outside Recurso: books need a credit note for this refund",
			"refund_id", ref.ID, "payment_intent_id", piID, "invoice_id", attempt.InvoiceID, "reason", ref.Reason)
		return nil
	}
	// (3) A genuine ACH return is always for the FULL debited amount; a partial
	// refund can only be merchant-initiated.
	if attempt.Amount > 0 && ref.Amount > 0 && ref.Amount != attempt.Amount {
		h.logger.Warn("partial refund with no credit note on an ACH invoice — NOT a bank return (returns are always full); invoice stays paid",
			"refund_id", ref.ID, "payment_intent_id", piID, "invoice_id", attempt.InvoiceID,
			"refund_amount", ref.Amount, "attempt_amount", attempt.Amount)
		return nil
	}

	returnCode := string(ref.FailureReason)
	if returnCode == "" {
		returnCode = "ach_return"
	}

	// Mark the attempt returned first so dunning's in-flight guard sees a
	// settled-then-returned attempt (no longer in-flight) and re-collects.
	if err := h.paymentAttempts.UpdateStatusByPaymentIntent(ctx, piID, domain.PaymentAttemptReturned, returnCode, nil); err != nil {
		h.logger.Error("failed to mark payment attempt returned", "payment_intent_id", piID, "error", err)
		return fmt.Errorf("mark attempt returned: %w", err)
	}

	// Webhooks carry no tenant — inject the attempt's own (same pattern as the
	// settle path). ReverseSettledPayment is idempotent on the paid guard.
	ctxWithTenant := context.WithValue(ctx, domain.TenantIDKey, attempt.TenantID)
	reversed, err := h.subService.ReverseSettledPayment(ctxWithTenant, attempt.InvoiceID)
	if err != nil {
		h.logger.Error("failed to reverse settled payment for ACH return", "invoice_id", attempt.InvoiceID, "error", err)
		return fmt.Errorf("reverse settled payment: %w", err)
	}
	h.logger.Warn("ACH return processed — invoice reopened",
		"refund_id", ref.ID, "invoice_id", attempt.InvoiceID, "reversed", reversed, "return_code", returnCode)
	return nil
}
