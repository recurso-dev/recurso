package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/service"
)

// adyenWebhookPayload matches Adyen's standard JSON notification delivery shape.
type adyenWebhookPayload struct {
	Live              string `json:"live"`
	NotificationItems []struct {
		Item adyenNotificationItem `json:"NotificationRequestItem"`
	} `json:"notificationItems"`
}

type adyenNotificationItem struct {
	Amount struct {
		Currency string `json:"currency"`
		Value    int64  `json:"value"`
	} `json:"amount"`
	EventCode           string            `json:"eventCode"`
	EventDate           string            `json:"eventDate"`
	MerchantAccountCode string            `json:"merchantAccountCode"`
	MerchantReference   string            `json:"merchantReference"`
	OriginalReference   string            `json:"originalReference"`
	PspReference        string            `json:"pspReference"`
	Reason              string            `json:"reason"`
	Success             string            `json:"success"`
	AdditionalData      map[string]string `json:"additionalData"`
}

// escapeAdyenHMACField escapes backslashes and colons per Adyen's HMAC spec.
func escapeAdyenHMACField(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `:`, `\:`)
	return s
}

// verifyAdyenHMAC computes and compares the official Adyen HMAC-SHA256
// signature (base64) over the 8 canonical fields using a hex-encoded HMAC key.
func verifyAdyenHMAC(item adyenNotificationItem, hexKey string) bool {
	if hexKey == "" || item.AdditionalData == nil {
		return false
	}
	sig := item.AdditionalData["hmacSignature"]
	if sig == "" {
		return false
	}
	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) == 0 {
		return false
	}

	payload := strings.Join([]string{
		escapeAdyenHMACField(item.PspReference),
		escapeAdyenHMACField(item.OriginalReference),
		escapeAdyenHMACField(item.MerchantAccountCode),
		escapeAdyenHMACField(item.MerchantReference),
		escapeAdyenHMACField(strconv.FormatInt(item.Amount.Value, 10)),
		escapeAdyenHMACField(item.Amount.Currency),
		escapeAdyenHMACField(item.EventCode),
		escapeAdyenHMACField(item.Success),
	}, ":")

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(sig))
}

// HandleAdyen processes Adyen webhook notification batches (AUTHORISATION,
// CAPTURE, REFUND). Fails closed when ADYEN_HMAC_KEY is unset or invalid hex,
// and rejects the entire delivery if any item's HMAC signature fails.
// Registered at POST /webhooks/adyen (env-configured platform account).
func (h *WebhookHandler) HandleAdyen(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "failed to read request body")
		return
	}

	hmacKey := os.Getenv("ADYEN_HMAC_KEY")
	if hmacKey == "" {
		h.logger.Error("ADYEN_HMAC_KEY not set — rejecting webhook (fail closed)", "ip", c.ClientIP())
		respondError(c, http.StatusServiceUnavailable, codeInternalError, "webhook verification not configured")
		return
	}

	var payload adyenWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		respondError(c, http.StatusBadRequest, codeValidationFailed, "invalid webhook payload")
		return
	}

	// Verify every item's HMAC before mutating any state.
	for _, entry := range payload.NotificationItems {
		if !verifyAdyenHMAC(entry.Item, hmacKey) {
			h.logger.Warn("invalid Adyen webhook HMAC signature",
				"psp_reference", entry.Item.PspReference, "event_code", entry.Item.EventCode, "ip", c.ClientIP())
			respondError(c, http.StatusUnauthorized, codeUnauthorized, "invalid webhook signature")
			return
		}
	}

	failed := 0
	for _, entry := range payload.NotificationItems {
		item := entry.Item
		eventID := fmt.Sprintf("%s:%s:%s", item.PspReference, item.EventCode, item.Success)
		done, derr := h.eventProcessed(c, "adyen", eventID)
		if derr != nil {
			respondErrorStatus(c, http.StatusServiceUnavailable, "dedup store unavailable; retry")
			return
		}
		if done {
			continue
		}
		if err := h.handleAdyenItem(c.Request.Context(), item); err != nil {
			h.logger.Error("failed to handle Adyen notification item",
				"psp_reference", item.PspReference, "event_code", item.EventCode, "error", err)
			failed++
			continue
		}
		h.markProcessed(c.Request.Context(), "adyen", eventID, item.EventCode)
	}

	if failed > 0 {
		respondErrorStatus(c, http.StatusInternalServerError, fmt.Sprintf("%d event(s) failed; retry", failed))
		return
	}

	c.JSON(http.StatusOK, gin.H{"notificationResponse": "[accepted]"})
}

func (h *WebhookHandler) handleAdyenItem(ctx context.Context, item adyenNotificationItem) error {
	succeeded := strings.EqualFold(item.Success, "true")
	switch strings.ToUpper(item.EventCode) {
	case "AUTHORISATION":
		if succeeded {
			return h.settleAdyenInvoice(ctx, item)
		}
		return h.failAdyenInvoice(ctx, item)
	case "CAPTURE":
		if succeeded {
			return h.settleAdyenInvoice(ctx, item)
		}
		return nil
	case "REFUND":
		if h.creditNoteService == nil || item.PspReference == "" {
			return nil
		}
		return h.creditNoteService.ProcessGatewayRefundEvent(ctx, item.PspReference, succeeded, item.Reason, webhookConnTenant(ctx))
	default:
		h.logger.Info("adyen webhook event ignored", "event_code", item.EventCode, "psp_reference", item.PspReference)
		return nil
	}
}

func (h *WebhookHandler) settleAdyenInvoice(ctx context.Context, item adyenNotificationItem) error {
	invIDStr := item.AdditionalData["metadata.invoice_id"]
	if invIDStr == "" {
		h.logger.Info("adyen payment event ignored — no metadata.invoice_id", "psp_reference", item.PspReference)
		return nil
	}
	invID, err := uuid.Parse(invIDStr)
	if err != nil {
		h.logger.Warn("invalid metadata.invoice_id in adyen webhook", "invoice_id", invIDStr)
		return nil //nolint:nilerr // malformed metadata is not retryable
	}

	inv, err := h.invoiceRepo.GetByIDPublic(ctx, invID)
	if err != nil {
		return fmt.Errorf("failed to load invoice %s: %w", invID, err)
	}
	if inv == nil {
		h.logger.Warn("adyen settlement ignored — invoice not found", "invoice_id", invID)
		return nil
	}
	if item.Amount.Currency != "" && inv.Currency != "" && !strings.EqualFold(item.Amount.Currency, inv.Currency) {
		h.logger.Error("adyen payment currency mismatch — refusing to settle invoice",
			"invoice_id", inv.ID, "psp_reference", item.PspReference,
			"adyen_currency", item.Amount.Currency, "invoice_currency", inv.Currency)
		return nil
	}
	if expected := checkoutAmountDue(inv); expected > 0 && item.Amount.Value > 0 && item.Amount.Value < expected {
		h.logger.Error("adyen payment amount below invoice amount due — refusing to settle invoice",
			"invoice_id", inv.ID, "psp_reference", item.PspReference,
			"amount_value", item.Amount.Value, "amount_due", expected)
		return nil
	}

	ctxWithTenant := context.WithValue(ctx, domain.TenantIDKey, inv.TenantID)
	transitioned, err := h.subService.MarkInvoicePaid(ctxWithTenant, invID)
	if err != nil {
		return fmt.Errorf("failed to mark invoice paid: %w", err)
	}

	if h.invoiceRepo != nil && item.PspReference != "" {
		if err := h.invoiceRepo.SetGatewayPaymentID(ctx, inv.TenantID, invID, item.PspReference); err != nil {
			h.logger.Error("failed to record adyen gateway payment id",
				"invoice_id", invID, "psp_reference", item.PspReference, "error", err)
		}
	}
	if transitioned {
		h.recordDunningSuccess(ctx, invID)
	}
	return nil
}

func (h *WebhookHandler) failAdyenInvoice(ctx context.Context, item adyenNotificationItem) error {
	invIDStr := item.AdditionalData["metadata.invoice_id"]
	if invIDStr == "" {
		return nil
	}
	invID, err := uuid.Parse(invIDStr)
	if err != nil {
		h.logger.Warn("invalid metadata.invoice_id in adyen failed webhook", "invoice_id", invIDStr)
		return nil //nolint:nilerr // malformed metadata is not retryable
	}
	inv, err := h.invoiceRepo.GetByIDPublic(ctx, invID)
	if err != nil {
		return fmt.Errorf("failed to load invoice %s: %w", invID, err)
	}
	if inv == nil || inv.Status == domain.InvoiceStatusPaid || inv.Status == domain.InvoiceStatusVoid {
		return nil
	}
	inv.Status = domain.InvoiceStatusPastDue
	if item.Reason != "" {
		inv.LastPaymentError = item.Reason
	}
	if err := h.invoiceRepo.Update(ctx, inv); err != nil {
		return fmt.Errorf("failed to mark invoice past_due: %w", err)
	}
	h.recordDunningFailure(ctx, invID)
	if h.dunningCampaignService != nil {
		if err := h.dunningCampaignService.TriggerCampaign(ctx, invID, "payment_failed"); err != nil {
			h.logger.Error("failed to trigger dunning campaign", "error", err, "invoice_id", invID)
		}
	}
	if h.notificationService != nil && h.customerRepo != nil {
		ctxWithTenant := context.WithValue(ctx, domain.TenantIDKey, inv.TenantID)
		if customer, custErr := h.customerRepo.GetByID(ctxWithTenant, inv.CustomerID); custErr == nil && customer != nil {
			reason := inv.LastPaymentError
			if reason == "" {
				reason = "Payment was declined"
			}
			_ = h.notificationService.SendPaymentFailed(ctxWithTenant, service.PaymentFailedData{
				CustomerName:  stringOrEmpty(customer.Name),
				CustomerEmail: customer.Email,
				InvoiceNumber: inv.InvoiceNumber,
				Amount:        formatInvoiceAmount(inv.Total, inv.Currency),
				FailureReason: reason,
			})
		}
	}
	return nil
}

// eventProcessed checks whether an inbound event for the given gateway has
// already been processed. Lookup errors fail closed so the gateway retries.
func (h *WebhookHandler) eventProcessed(c *gin.Context, gatewayName, eventID string) (bool, error) {
	if h.inboundDedup == nil || eventID == "" {
		return false, nil
	}
	done, err := h.inboundDedup.WasProcessed(c.Request.Context(), gatewayName, eventID)
	if err != nil {
		h.logger.Error("webhook dedup check failed; deferring batch to gateway retry",
			"gateway", gatewayName, "event_id", eventID, "error", err)
		return false, err
	}
	return done, nil
}
