package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

// --- Fakes for the renewal engine (Lago-parity A1) ---

type fakeRenewalSubRepo struct {
	claimed  []*domain.Subscription
	claimErr error
	updated  []*domain.Subscription
	updErr   error
}

func (f *fakeRenewalSubRepo) ClaimDueForRenewal(ctx context.Context, lease time.Duration, limit int) ([]*domain.Subscription, error) {
	return f.claimed, f.claimErr
}

func (f *fakeRenewalSubRepo) Update(ctx context.Context, sub *domain.Subscription) error {
	if f.updErr != nil {
		return f.updErr
	}
	cp := *sub
	f.updated = append(f.updated, &cp)
	return nil
}

type fakeRenewalInvoicer struct {
	invoice    *domain.Invoice
	invErr     error
	finalInv   *domain.Invoice
	finalErr   error
	generated  int
	finalCalls []time.Time
	seenPeriod [2]time.Time
	seenTenant uuid.UUID // tenant carried on the context GenerateInvoice was called with
}

func (f *fakeRenewalInvoicer) GenerateRenewalInvoice(ctx context.Context, sub *domain.Subscription) (*domain.Invoice, error) {
	f.generated++
	f.seenTenant, _ = ctx.Value(domain.TenantIDKey).(uuid.UUID)
	f.seenPeriod = [2]time.Time{sub.CurrentPeriodStart, sub.CurrentPeriodEnd}
	return f.invoice, f.invErr
}

func (f *fakeRenewalInvoicer) GenerateFinalUsageInvoice(ctx context.Context, sub *domain.Subscription, endedAt time.Time) (*domain.Invoice, error) {
	f.finalCalls = append(f.finalCalls, endedAt)
	return f.finalInv, f.finalErr
}

type fakeRenewalCharger struct {
	result  *port.PaymentResult
	err     error
	charges int
	amount  int64
	idemKey string
}

func (f *fakeRenewalCharger) ChargeSavedPaymentMethod(ctx context.Context, stripeCustomerID, paymentMethodID string, amount int64, currency, invoiceID, idempotencyKey string) (*port.PaymentResult, error) {
	f.charges++
	f.amount = amount
	f.idemKey = idempotencyKey
	return f.result, f.err
}

type fakeRenewalLookup struct {
	stripeID, methodID string
	connID             *uuid.UUID
}

func (f *fakeRenewalLookup) GetSavedPaymentMethod(ctx context.Context, customerID uuid.UUID) (string, string, *uuid.UUID, error) {
	return f.stripeID, f.methodID, f.connID, nil
}

type fakeRenewalSettler struct{ settled []uuid.UUID }

func (f *fakeRenewalSettler) MarkInvoicePaid(ctx context.Context, invoiceID uuid.UUID) (bool, error) {
	f.settled = append(f.settled, invoiceID)
	return true, nil
}

func renewalFixture() (*RenewalService, *fakeRenewalSubRepo, *fakeRenewalInvoicer, *domain.Subscription) {
	sub := &domain.Subscription{
		ID:                 uuid.New(),
		TenantID:           uuid.New(),
		CustomerID:         uuid.New(),
		PlanID:             uuid.New(),
		Status:             domain.SubscriptionStatusActive,
		CurrentPeriodStart: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		CurrentPeriodEnd:   time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	}
	subRepo := &fakeRenewalSubRepo{claimed: []*domain.Subscription{sub}}
	invoicer := &fakeRenewalInvoicer{invoice: &domain.Invoice{
		ID:         uuid.New(),
		CustomerID: sub.CustomerID,
		Status:     domain.InvoiceStatusOpen,
		Currency:   "INR",
		Total:      118000,
	}}
	planRepo := &mockPlanRepoForInvAmt{plan: &domain.Plan{
		ID:            sub.PlanID,
		IntervalUnit:  domain.IntervalMonth,
		IntervalCount: 1,
		Prices:        []domain.Price{{Amount: 100000, Currency: "INR"}},
	}}
	svc := NewRenewalService(subRepo, planRepo, invoicer)
	svc.now = func() time.Time { return time.Date(2026, 7, 1, 0, 5, 0, 0, time.UTC) }
	return svc, subRepo, invoicer, sub
}

func TestRenewSubscription_InvoicesThenAdvancesPeriod(t *testing.T) {
	svc, subRepo, invoicer, sub := renewalFixture()
	oldStart, oldEnd := sub.CurrentPeriodStart, sub.CurrentPeriodEnd

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The invoice must see the ELAPSED period (usage rated in arrears).
	if invoicer.generated != 1 {
		t.Fatalf("GenerateInvoice calls = %d, want 1", invoicer.generated)
	}
	if !invoicer.seenPeriod[0].Equal(oldStart) || !invoicer.seenPeriod[1].Equal(oldEnd) {
		t.Fatalf("invoice saw period %v–%v, want the un-advanced %v–%v",
			invoicer.seenPeriod[0], invoicer.seenPeriod[1], oldStart, oldEnd)
	}

	// Then the period advances: start = old end, end = +1 month.
	if len(subRepo.updated) != 1 {
		t.Fatalf("subscription updates = %d, want 1", len(subRepo.updated))
	}
	got := subRepo.updated[0]
	if !got.CurrentPeriodStart.Equal(oldEnd) {
		t.Fatalf("new period start = %v, want old end %v", got.CurrentPeriodStart, oldEnd)
	}
	wantEnd := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if !got.CurrentPeriodEnd.Equal(wantEnd) {
		t.Fatalf("new period end = %v, want %v", got.CurrentPeriodEnd, wantEnd)
	}
	if got.Status != domain.SubscriptionStatusActive {
		t.Fatalf("status = %q, want active", got.Status)
	}
}

func TestRenewSubscription_CancelAtPeriodEnd_ChargesFinalUsageInvoice(t *testing.T) {
	svc, subRepo, invoicer, sub := renewalFixture()
	sub.CancelAtPeriodEnd = true
	invoicer.finalInv = &domain.Invoice{
		ID: uuid.New(), CustomerID: sub.CustomerID, Status: domain.InvoiceStatusOpen, Currency: "USD", Total: 2000,
	}
	charger := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	settler := &fakeRenewalSettler{}
	svc.SetSavedMethodCharging(charger, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1"}, settler)

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if charger.charges != 1 || charger.amount != 2000 {
		t.Fatalf("charges = %d amount = %d, want one charge of 2000", charger.charges, charger.amount)
	}
	if len(settler.settled) != 1 || settler.settled[0] != invoicer.finalInv.ID {
		t.Fatalf("settled = %v, want the final invoice", settler.settled)
	}
	if len(subRepo.updated) != 1 || subRepo.updated[0].Status != domain.SubscriptionStatusCanceled {
		t.Fatalf("updates = %+v, want one canceled update", subRepo.updated)
	}
}

func TestRenewSubscription_CancelAtPeriodEnd_NoFinalInvoiceNoCharge(t *testing.T) {
	svc, _, _, sub := renewalFixture()
	sub.CancelAtPeriodEnd = true
	charger := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	svc.SetSavedMethodCharging(charger, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1"}, &fakeRenewalSettler{})

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if charger.charges != 0 {
		t.Fatalf("charges = %d, want 0 with no final invoice", charger.charges)
	}
}

// A failed cancellation write must not charge: the final invoice stays open and
// the retry only finishes the cancellation.
func TestRenewSubscription_CancelAtPeriodEnd_UpdateFailureDoesNotCharge(t *testing.T) {
	svc, subRepo, invoicer, sub := renewalFixture()
	sub.CancelAtPeriodEnd = true
	subRepo.updErr = errors.New("db down")
	invoicer.finalInv = &domain.Invoice{
		ID: uuid.New(), CustomerID: sub.CustomerID, Status: domain.InvoiceStatusOpen, Currency: "USD", Total: 2000,
	}
	charger := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	svc.SetSavedMethodCharging(charger, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1"}, &fakeRenewalSettler{})

	if err := svc.RenewSubscription(context.Background(), sub); err == nil {
		t.Fatal("want an error when the cancellation cannot be persisted")
	}
	if charger.charges != 0 {
		t.Fatalf("charges = %d, want 0 before the cancellation commits", charger.charges)
	}
}

func TestRenewSubscription_CancelAtPeriodEnd(t *testing.T) {
	svc, subRepo, invoicer, sub := renewalFixture()
	sub.CancelAtPeriodEnd = true
	periodEnd := sub.CurrentPeriodEnd

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Final usage invoice for the elapsed window, NO renewal invoice.
	if invoicer.generated != 0 {
		t.Fatalf("GenerateInvoice calls = %d, want 0 for period-end cancel", invoicer.generated)
	}
	if len(invoicer.finalCalls) != 1 || !invoicer.finalCalls[0].Equal(periodEnd) {
		t.Fatalf("final invoice calls = %v, want one at %v", invoicer.finalCalls, periodEnd)
	}

	if len(subRepo.updated) != 1 {
		t.Fatalf("subscription updates = %d, want 1", len(subRepo.updated))
	}
	got := subRepo.updated[0]
	if got.Status != domain.SubscriptionStatusCanceled || got.CanceledAt == nil || got.CancelAtPeriodEnd {
		t.Fatalf("expected canceled with CanceledAt set and flag cleared, got %+v", got)
	}
	// The period must NOT advance — service ended at period end.
	if !got.CurrentPeriodEnd.Equal(periodEnd) {
		t.Fatalf("period end moved to %v on cancellation, want unchanged %v", got.CurrentPeriodEnd, periodEnd)
	}
}

func TestRenewSubscription_InvoiceFailureLeavesPeriodUntouched(t *testing.T) {
	svc, subRepo, invoicer, sub := renewalFixture()
	invoicer.invErr = errors.New("db down")

	if err := svc.RenewSubscription(context.Background(), sub); err == nil {
		t.Fatal("expected error when invoice generation fails")
	}
	if len(subRepo.updated) != 0 {
		t.Fatal("period must not advance when the invoice failed (lease retries)")
	}
}

func TestRenewSubscription_PaymentSuccessSettles(t *testing.T) {
	svc, _, invoicer, sub := renewalFixture()
	charger := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	settler := &fakeRenewalSettler{}
	svc.SetSavedMethodCharging(charger, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1"}, settler)

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if charger.charges != 1 || charger.amount != invoicer.invoice.Total {
		t.Fatalf("charged %d times for %d, want once for %d", charger.charges, charger.amount, invoicer.invoice.Total)
	}
	// Idempotency key is invoice-derived so a crash re-run can't double-charge.
	if want := "renewal-" + invoicer.invoice.ID.String(); charger.idemKey != want {
		t.Fatalf("idempotency key = %q, want %q", charger.idemKey, want)
	}
	if len(settler.settled) != 1 || settler.settled[0] != invoicer.invoice.ID {
		t.Fatalf("settled = %v, want [%v]", settler.settled, invoicer.invoice.ID)
	}
}

type fakeChargerRouter struct {
	charger   SavedCardCharger
	gotConnID *uuid.UUID
	sawCall   bool
	err       error
}

func (f *fakeChargerRouter) ChargerFor(_ context.Context, connID *uuid.UUID) (SavedCardCharger, error) {
	f.sawCall = true
	f.gotConnID = connID
	return f.charger, f.err
}

// TestRenewSubscription_ChargesOnRecordedGateway proves B1 routing: when a
// charger router is wired, the renewal charges on the gateway the card was saved
// on (resolved from the saved-card connection id), NOT the platform charger.
func TestRenewSubscription_ChargesOnRecordedGateway(t *testing.T) {
	svc, _, _, sub := renewalFixture()
	platform := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	byo := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	connID := uuid.New()
	svc.SetSavedMethodCharging(platform, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1", connID: &connID}, &fakeRenewalSettler{})
	router := &fakeChargerRouter{charger: byo}
	svc.SetChargerRouter(router)

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !router.sawCall || router.gotConnID == nil || *router.gotConnID != connID {
		t.Fatalf("router should be consulted with the saved connection id %v, got %v", connID, router.gotConnID)
	}
	if byo.charges != 1 {
		t.Fatalf("BYO gateway should have been charged once, got %d", byo.charges)
	}
	if platform.charges != 0 {
		t.Fatalf("platform gateway must NOT be charged when a BYO connection is recorded, got %d", platform.charges)
	}
}

// TestRenewSubscription_UnresolvableGatewayLeavesInvoiceOpen: a router error
// (e.g. the connection is gone) leaves the invoice open for dunning, no charge.
func TestRenewSubscription_UnresolvableGatewayLeavesInvoiceOpen(t *testing.T) {
	svc, _, _, sub := renewalFixture()
	platform := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	settler := &fakeRenewalSettler{}
	connID := uuid.New()
	svc.SetSavedMethodCharging(platform, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1", connID: &connID}, settler)
	svc.SetChargerRouter(&fakeChargerRouter{err: errors.New("connection gone")})

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("an unresolvable gateway must not fail the renewal: %v", err)
	}
	if platform.charges != 0 {
		t.Fatal("must not fall back to the platform charger for a BYO-saved card")
	}
	if len(settler.settled) != 0 {
		t.Fatal("no settlement when the gateway couldn't be resolved")
	}
}

func TestRenewSubscription_PaymentDeclineLeavesInvoiceOpen(t *testing.T) {
	svc, subRepo, _, sub := renewalFixture()
	charger := &fakeRenewalCharger{result: &port.PaymentResult{Success: false, ErrorCode: "insufficient_funds"}}
	settler := &fakeRenewalSettler{}
	svc.SetSavedMethodCharging(charger, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1"}, settler)

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("a payment decline must not fail the renewal: %v", err)
	}
	if len(settler.settled) != 0 {
		t.Fatal("declined charge must not settle the invoice")
	}
	if len(subRepo.updated) != 1 {
		t.Fatal("period must still advance on payment decline (dunning owns recovery)")
	}
}

func TestRenewSubscription_NoSavedMethodNoCharge(t *testing.T) {
	svc, _, _, sub := renewalFixture()
	charger := &fakeRenewalCharger{}
	svc.SetSavedMethodCharging(charger, &fakeRenewalLookup{}, &fakeRenewalSettler{}) // empty lookup

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if charger.charges != 0 {
		t.Fatal("no saved method: gateway must not be called")
	}
}

func TestProcessDueRenewals_ContinuesPastFailures(t *testing.T) {
	svc, subRepo, invoicer, sub := renewalFixture()
	bad := *sub
	bad.ID = uuid.New()
	bad.PlanID = sub.PlanID
	subRepo.claimed = []*domain.Subscription{&bad, sub}

	// First renewal fails at invoice time, second succeeds.
	calls := 0
	invoicer.invErr = nil
	origInvoice := invoicer.invoice
	failer := &flakyInvoicer{inner: invoicer, failFirst: &calls, invoice: origInvoice}
	svc.invoicer = failer

	renewed, err := svc.ProcessDueRenewals(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if renewed != 1 {
		t.Fatalf("renewed = %d, want 1 (one failure skipped, one success)", renewed)
	}
}

type flakyInvoicer struct {
	inner     *fakeRenewalInvoicer
	failFirst *int
	invoice   *domain.Invoice
}

func (f *flakyInvoicer) GenerateRenewalInvoice(ctx context.Context, sub *domain.Subscription) (*domain.Invoice, error) {
	*f.failFirst++
	if *f.failFirst == 1 {
		return nil, errors.New("transient failure")
	}
	return f.invoice, nil
}

func (f *flakyInvoicer) GenerateFinalUsageInvoice(ctx context.Context, sub *domain.Subscription, endedAt time.Time) (*domain.Invoice, error) {
	return f.inner.GenerateFinalUsageInvoice(ctx, sub, endedAt)
}

func TestProcessDueRenewals_ClaimErrorAborts(t *testing.T) {
	svc, subRepo, _, _ := renewalFixture()
	subRepo.claimErr = errors.New("db down")
	if _, err := svc.ProcessDueRenewals(context.Background()); err == nil {
		t.Fatal("expected claim error to abort the sweep")
	}
}

// The sweep's own context names no tenant, but the renewal's plan and invoice
// lookups are tenant-scoped, so each subscription must be renewed on a context
// carrying that subscription's tenant. Regression: renewals failed with
// "tenant_id missing from context" when the scheduler ran them.
func TestProcessDueRenewals_CarriesSubscriptionTenant(t *testing.T) {
	svc, _, invoicer, sub := renewalFixture()

	renewed, err := svc.ProcessDueRenewals(context.Background())
	if err != nil || renewed != 1 {
		t.Fatalf("renewed = %d, err = %v; want 1, nil", renewed, err)
	}
	if invoicer.seenTenant != sub.TenantID {
		t.Fatalf("renewal ran on tenant %v, want the subscription's tenant %v", invoicer.seenTenant, sub.TenantID)
	}
}

type fakePaymentIDRecorder struct{ ids map[uuid.UUID]string }

func (f *fakePaymentIDRecorder) SetGatewayPaymentID(_ context.Context, _, invoiceID uuid.UUID, id string) error {
	f.ids[invoiceID] = id
	return nil
}

type failingSettler struct{}

func (failingSettler) MarkInvoicePaid(context.Context, uuid.UUID) (bool, error) {
	return false, errors.New("settlement down")
}

// The payment id must survive a failed settlement: the customer has paid, and a
// refund can only reach the gateway through this id.
func TestAttemptPayment_RecordsThePaymentIDRefundsNeed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		settler renewalSettler
		result  *port.PaymentResult
		want    string
	}{
		{"a successful charge", &fakeRenewalSettler{}, &port.PaymentResult{Success: true, PaymentID: "pi_1"}, "pi_1"},
		{"settlement fails after the charge", failingSettler{}, &port.PaymentResult{Success: true, PaymentID: "pi_1"}, "pi_1"},
		{"a decline has no payment to record", &fakeRenewalSettler{}, &port.PaymentResult{Success: false, ErrorCode: "card_declined"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _, _ := renewalFixture()
			rec := &fakePaymentIDRecorder{ids: map[uuid.UUID]string{}}
			svc.SetSavedMethodCharging(&fakeRenewalCharger{result: tc.result}, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1"}, tc.settler)
			svc.SetPaymentIDRecorder(rec)

			inv := &domain.Invoice{ID: uuid.New(), Status: domain.InvoiceStatusOpen, Currency: "USD", Total: 2000}
			svc.AttemptPayment(context.Background(), inv)

			if got := rec.ids[inv.ID]; got != tc.want {
				t.Errorf("recorded %q, want %q", got, tc.want)
			}
		})
	}
}

// A self-hosted install with only BYO Stripe keys has no platform charger; a
// card saved on the tenant's own account must still be charged on renewal.
func TestRenewSubscription_NoPlatformKey_ChargesBYOCard(t *testing.T) {
	svc, _, _, sub := renewalFixture()
	byo := &fakeRenewalCharger{result: &port.PaymentResult{Success: true}}
	connID := uuid.New()
	settler := &fakeRenewalSettler{}
	svc.SetSavedMethodCharging(nil, &fakeRenewalLookup{stripeID: "cus_1", methodID: "pm_1", connID: &connID}, settler)
	svc.SetChargerRouter(&fakeChargerRouter{charger: byo})

	if err := svc.RenewSubscription(context.Background(), sub); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if byo.charges != 1 || len(settler.settled) != 1 {
		t.Fatalf("BYO charges = %d, settled = %d, want 1 and 1", byo.charges, len(settler.settled))
	}
}
