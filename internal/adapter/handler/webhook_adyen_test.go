package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port/porttest"
	"github.com/recurso-dev/recurso/internal/service"
)

const testAdyenHMACKey = "44782DEF547AAA06C910C43932B1EB0C71FC68D9D0C057550C48EC2ACF6BA056"

func signAdyenItem(t *testing.T, item *adyenNotificationItem, hexKey string) {
	t.Helper()
	key, err := hex.DecodeString(hexKey)
	if err != nil {
		t.Fatalf("decode hex key: %v", err)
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
	if item.AdditionalData == nil {
		item.AdditionalData = map[string]string{}
	}
	item.AdditionalData["hmacSignature"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func postAdyen(t *testing.T, h *WebhookHandler, items ...adyenNotificationItem) *httptest.ResponseRecorder {
	t.Helper()
	var payload adyenWebhookPayload
	payload.Live = "false"
	for _, it := range items {
		payload.NotificationItems = append(payload.NotificationItems, struct {
			Item adyenNotificationItem `json:"NotificationRequestItem"`
		}{Item: it})
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/webhooks/adyen", h.HandleAdyen)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/adyen", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

type adyenInvoiceRepo struct {
	porttest.UnimplementedInvoiceRepository
	inv               *domain.Invoice
	updated           *domain.Invoice
	gatewayPaymentIDs []string
}

func (r *adyenInvoiceRepo) GetByIDPublic(_ context.Context, id uuid.UUID) (*domain.Invoice, error) {
	if r.inv != nil && r.inv.ID == id {
		cp := *r.inv
		return &cp, nil
	}
	return nil, nil
}

func (r *adyenInvoiceRepo) GetByID(_ context.Context, id uuid.UUID) (*domain.Invoice, error) {
	return r.GetByIDPublic(context.Background(), id)
}

func (r *adyenInvoiceRepo) Update(_ context.Context, inv *domain.Invoice) error {
	cp := *inv
	r.updated = &cp
	if r.inv != nil && r.inv.ID == inv.ID {
		r.inv = &cp
	}
	return nil
}

func (r *adyenInvoiceRepo) MarkPaid(_ context.Context, _, id uuid.UUID, _ time.Time) (bool, error) {
	if r.inv == nil || r.inv.ID != id || r.inv.Status == domain.InvoiceStatusPaid {
		return false, nil
	}
	r.inv.Status = domain.InvoiceStatusPaid
	return true, nil
}

func (r *adyenInvoiceRepo) SetGatewayPaymentID(_ context.Context, _, _ uuid.UUID, paymentID string) error {
	r.gatewayPaymentIDs = append(r.gatewayPaymentIDs, paymentID)
	return nil
}

type adyenDedup struct {
	seen map[string]bool
}

func (d *adyenDedup) WasProcessed(_ context.Context, gw, eventID string) (bool, error) {
	return d.seen[gw+":"+eventID], nil
}

func (d *adyenDedup) MarkProcessed(_ context.Context, gw, eventID, _ string) error {
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	d.seen[gw+":"+eventID] = true
	return nil
}

func newTestAdyenWebhookHandler(repo *adyenInvoiceRepo) *WebhookHandler {
	subSvc := service.NewSubscriptionService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	return &WebhookHandler{
		logger:      slog.Default(),
		subService:  subSvc,
		invoiceRepo: repo,
	}
}

func TestHandleAdyen_FailClosedWithoutKeyAndRejectsBadHMAC(t *testing.T) {
	repo := &adyenInvoiceRepo{}
	h := newTestAdyenWebhookHandler(repo)

	t.Setenv("ADYEN_HMAC_KEY", "")
	item := adyenNotificationItem{PspReference: "PSP_1", EventCode: "AUTHORISATION", Success: "true"}
	if w := postAdyen(t, h, item); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing key status = %d, want 503", w.Code)
	}

	t.Setenv("ADYEN_HMAC_KEY", testAdyenHMACKey)
	item.AdditionalData = map[string]string{"hmacSignature": "forged=="}
	if w := postAdyen(t, h, item); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad hmac status = %d, want 401", w.Code)
	}
}

func TestVerifyAdyenHMAC_EscapesColonsAndBackslashes(t *testing.T) {
	item := adyenNotificationItem{
		PspReference:        `PSP:1\2`,
		MerchantAccountCode: "Merchant:Co",
		MerchantReference:   "INV-1",
		EventCode:           "AUTHORISATION",
		Success:             "true",
	}
	item.Amount.Currency = "EUR"
	item.Amount.Value = 4200
	signAdyenItem(t, &item, testAdyenHMACKey)
	if !verifyAdyenHMAC(item, testAdyenHMACKey) {
		t.Fatal("expected escaped HMAC to verify")
	}
}

func TestHandleAdyen_AuthorisationSettlesAndDedupes(t *testing.T) {
	t.Setenv("ADYEN_HMAC_KEY", testAdyenHMACKey)
	inv := &domain.Invoice{
		ID:       uuid.New(),
		TenantID: uuid.New(),
		Status:   domain.InvoiceStatusOpen,
		Currency: "EUR",
		Total:    5000,
	}
	repo := &adyenInvoiceRepo{inv: inv}
	h := newTestAdyenWebhookHandler(repo)
	h.inboundDedup = &adyenDedup{seen: map[string]bool{}}

	item := adyenNotificationItem{
		PspReference:      "PSP_OK",
		MerchantReference: "INV-1",
		EventCode:         "AUTHORISATION",
		Success:           "true",
		AdditionalData:    map[string]string{"metadata.invoice_id": inv.ID.String()},
	}
	item.Amount.Currency = "EUR"
	item.Amount.Value = 5000
	signAdyenItem(t, &item, testAdyenHMACKey)

	if w := postAdyen(t, h, item); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "[accepted]") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if repo.inv.Status != domain.InvoiceStatusPaid {
		t.Fatalf("invoice status = %s, want paid", repo.inv.Status)
	}
	if len(repo.gatewayPaymentIDs) != 1 || repo.gatewayPaymentIDs[0] != "PSP_OK" {
		t.Fatalf("gatewayPaymentIDs = %v, want [PSP_OK]", repo.gatewayPaymentIDs)
	}

	// Second identical delivery is deduped (does not re-record payment id).
	if w := postAdyen(t, h, item); w.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d, want 200", w.Code)
	}
	if len(repo.gatewayPaymentIDs) != 1 {
		t.Fatalf("duplicate delivery re-ran settlement: %v", repo.gatewayPaymentIDs)
	}
}

func TestHandleAdyen_RefusesCurrencyOrAmountMismatch(t *testing.T) {
	t.Setenv("ADYEN_HMAC_KEY", testAdyenHMACKey)
	inv := &domain.Invoice{
		ID:       uuid.New(),
		TenantID: uuid.New(),
		Status:   domain.InvoiceStatusOpen,
		Currency: "EUR",
		Total:    5000,
	}
	repo := &adyenInvoiceRepo{inv: inv}
	h := newTestAdyenWebhookHandler(repo)

	badCur := adyenNotificationItem{
		PspReference:   "PSP_CUR",
		EventCode:      "AUTHORISATION",
		Success:        "true",
		AdditionalData: map[string]string{"metadata.invoice_id": inv.ID.String()},
	}
	badCur.Amount.Currency = "USD"
	badCur.Amount.Value = 5000
	signAdyenItem(t, &badCur, testAdyenHMACKey)
	postAdyen(t, h, badCur)
	if repo.inv.Status != domain.InvoiceStatusOpen {
		t.Fatalf("currency mismatch settled invoice: %s", repo.inv.Status)
	}

	shortAmt := badCur
	shortAmt.PspReference = "PSP_SHORT"
	shortAmt.Amount.Currency = "EUR"
	shortAmt.Amount.Value = 100
	signAdyenItem(t, &shortAmt, testAdyenHMACKey)
	postAdyen(t, h, shortAmt)
	if repo.inv.Status != domain.InvoiceStatusOpen {
		t.Fatalf("short payment settled invoice: %s", repo.inv.Status)
	}
}

func TestHandleAdyen_FailedAuthorisationMarksPastDueAndIgnoresPaid(t *testing.T) {
	t.Setenv("ADYEN_HMAC_KEY", testAdyenHMACKey)
	inv := &domain.Invoice{
		ID:       uuid.New(),
		TenantID: uuid.New(),
		Status:   domain.InvoiceStatusOpen,
		Currency: "EUR",
		Total:    5000,
	}
	repo := &adyenInvoiceRepo{inv: inv}
	h := newTestAdyenWebhookHandler(repo)

	fail := adyenNotificationItem{
		PspReference:   "PSP_FAIL",
		EventCode:      "AUTHORISATION",
		Success:        "false",
		Reason:         "Refused",
		AdditionalData: map[string]string{"metadata.invoice_id": inv.ID.String()},
	}
	fail.Amount.Currency = "EUR"
	fail.Amount.Value = 5000
	signAdyenItem(t, &fail, testAdyenHMACKey)
	if w := postAdyen(t, h, fail); w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if repo.inv.Status != domain.InvoiceStatusPastDue || repo.inv.LastPaymentError != "Refused" {
		t.Fatalf("got status=%s err=%q, want past_due/Refused", repo.inv.Status, repo.inv.LastPaymentError)
	}

	// Paid invoice must not be overwritten.
	repo.inv.Status = domain.InvoiceStatusPaid
	repo.updated = nil
	postAdyen(t, h, fail)
	if repo.updated != nil {
		t.Fatalf("failed event overwrote paid invoice: %+v", repo.updated)
	}
}
