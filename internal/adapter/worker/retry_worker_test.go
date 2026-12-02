package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
	"github.com/recurso-dev/recurso/internal/core/port/porttest"
	"github.com/recurso-dev/recurso/internal/service"
)

// --- Mock InvoiceRepository ---

type mockInvoiceRepo struct {
	porttest.UnimplementedInvoiceRepository
	invoices   []*domain.Invoice
	updated    []*domain.Invoice
	paymentIDs []string
}

func (m *mockInvoiceRepo) ClaimDueForRetry(ctx context.Context, lease time.Duration, limit int) ([]*domain.Invoice, error) {
	// The atomic claim leases the due rows; the mock hands back its fixture.
	return m.invoices, nil
}

func (m *mockInvoiceRepo) Update(ctx context.Context, inv *domain.Invoice) error {
	m.updated = append(m.updated, inv)
	return nil
}

func (m *mockInvoiceRepo) SetGatewayPaymentID(_ context.Context, _, _ uuid.UUID, id string) error {
	m.paymentIDs = append(m.paymentIDs, id)
	return nil
}

// Stubs for interface compliance
func (m *mockInvoiceRepo) ClaimFailedEInvoices(ctx context.Context, _, _ time.Time, _ int) ([]*domain.Invoice, error) {
	return m.GetFailedEInvoices(ctx)
}

// --- Mock PaymentGateway ---

type mockGateway struct {
	port.PaymentGateway
	result     *port.PaymentResult
	err        error
	calls      int
	lastAmount int64 // amount passed to the most recent RetryPayment
}

func (m *mockGateway) RetryPayment(ctx context.Context, invoiceID string, amount int64, currency string) (*port.PaymentResult, error) {
	m.calls++
	m.lastAmount = amount
	return m.result, m.err
}

func (m *mockGateway) CreateOrder(ctx context.Context, amount int64, currency string, receipt string, invoiceID string) (*port.PaymentOrder, error) {
	return nil, nil
}
func (m *mockGateway) VerifyPayment(ctx context.Context, orderID, paymentID, signature string) error {
	return nil
}
func (m *mockGateway) CreateSubscription(ctx context.Context, planID string, totalCount int, customerEmail string, startAt *int64, currency string) (string, error) {
	return "", nil
}
func (m *mockGateway) CreateMandate(ctx context.Context, customerEmail, customerContact, vpa string, maxAmount int64, frequency, _ string) (*port.MandateResult, error) {
	return nil, nil
}
func (m *mockGateway) ExecuteMandateDebit(ctx context.Context, req port.MandateDebitRequest) (*port.PaymentResult, error) {
	return nil, nil
}
func (m *mockGateway) RevokeMandate(ctx context.Context, customerID, tokenID, _ string) error {
	return nil
}
func (m *mockGateway) CreateVirtualAccount(ctx context.Context, customerID, invoiceID string, amount int64, description string) (*port.VirtualAccountResult, error) {
	return nil, nil
}
func (m *mockGateway) CancelSubscription(ctx context.Context, subscriptionID string) error {
	return nil
}

// --- Mock Notifier ---

type mockNotifier struct{}

func (m *mockNotifier) SendEmail(ctx context.Context, to string, subject string, body string) error {
	return nil
}

// --- Mock DunningRepository ---

type mockDunningRepo struct {
	weights map[string]domain.DunningWeight
	history []domain.DunningHistory
}

func (m *mockDunningRepo) GetWeights(ctx context.Context, contextKey string) ([]domain.DunningWeight, error) {
	var results []domain.DunningWeight
	for _, v := range m.weights {
		if v.ContextKey == contextKey {
			results = append(results, v)
		}
	}
	return results, nil
}

func (m *mockDunningRepo) ApplyOutcome(ctx context.Context, contextKey, actionID string, reward float64) error {
	key := contextKey + ":" + actionID
	w, ok := m.weights[key]
	if !ok {
		w = domain.DunningWeight{ContextKey: contextKey, ActionID: actionID}
	}
	w.SampleCount++
	w.AverageReward += (reward - w.AverageReward) / float64(w.SampleCount)
	m.weights[key] = w
	return nil
}

func (m *mockDunningRepo) RecordHistory(ctx context.Context, history domain.DunningHistory) error {
	m.history = append(m.history, history)
	return nil
}

// --- Mock RecoveryRecorder ---

type mockRecoveryRecorder struct {
	recorded []*domain.Invoice
}

func (m *mockRecoveryRecorder) RecordIfRecovered(ctx context.Context, inv *domain.Invoice) bool {
	m.recorded = append(m.recorded, inv)
	return true
}

// --- Tests ---

func TestRetryWorker_PaymentSuccess(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-001",
		Total:             10000,
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        2,
		DunningActionID:   "24h",
		DunningContextKey: "USD:insufficient_funds",
		DunningManagedBy:  "worker",
		NextRetryAt:       &now,
	}

	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{
		Success:   true,
		PaymentID: "pay_123",
	}}
	dunningRepo := &mockDunningRepo{weights: make(map[string]domain.DunningWeight)}
	retrySvc := service.NewSmartRetryService(dunningRepo)

	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})
	w.processRetries(context.Background())

	if len(repo.updated) != 1 {
		t.Fatalf("expected 1 update, got %d", len(repo.updated))
	}

	updated := repo.updated[0]
	if updated.Status != domain.InvoiceStatusPaid {
		t.Errorf("expected status=paid, got %s", updated.Status)
	}
	if updated.PaidAt == nil {
		t.Error("expected PaidAt to be set")
	}
	if updated.NextRetryAt != nil {
		t.Error("expected NextRetryAt to be nil")
	}

	// Check outcome was recorded
	if len(dunningRepo.history) != 1 {
		t.Fatalf("expected 1 history entry, got %d", len(dunningRepo.history))
	}
	if dunningRepo.history[0].Outcome != "success" {
		t.Errorf("expected outcome=success, got %s", dunningRepo.history[0].Outcome)
	}
	if dunningRepo.history[0].Reward != 1.0 {
		t.Errorf("expected reward=1.0, got %f", dunningRepo.history[0].Reward)
	}
}

// Regression: dunning retries must collect only the OUTSTANDING balance
// (Total − wallet/credit already applied), not the full invoice Total. Charging
// Total over-charged the customer's card by the wallet portion drained at
// invoice generation. Mirrors renewal.go's amountDue.
func TestRetryWorker_ChargesOutstandingNotTotal(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-WALLET",
		Total:             10000,
		AmountPaid:        3000, // wallet drained at invoice generation
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        1,
		DunningActionID:   "24h",
		DunningContextKey: "USD:insufficient_funds",
		DunningManagedBy:  "worker",
		NextRetryAt:       &now,
	}
	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{Success: true, PaymentID: "pay_x"}}
	retrySvc := service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)})
	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})

	w.processRetries(context.Background())

	if gw.lastAmount != 7000 {
		t.Errorf("retry charged %d, want 7000 (Total 10000 − wallet 3000); charging Total over-charges the customer", gw.lastAmount)
	}
}

// --- B1 PR2: saved-card BYO routing fakes ---

type fakeSavedCharger struct {
	name    string
	charges int
}

func (f *fakeSavedCharger) ChargeSavedPaymentMethod(_ context.Context, _, _ string, _ int64, _, _, _ string) (*port.PaymentResult, error) {
	f.charges++
	return &port.PaymentResult{Success: true, PaymentID: "pay_" + f.name}, nil
}

type fakeCustomerLookup struct{ connID *uuid.UUID }

func (f *fakeCustomerLookup) GetSavedPaymentMethod(_ context.Context, _ uuid.UUID) (string, string, *uuid.UUID, error) {
	return "cus_1", "pm_1", f.connID, nil
}

type fakeCardRouter struct {
	charger   service.SavedCardCharger
	gotConnID *uuid.UUID
	saw       bool
}

func (f *fakeCardRouter) ChargerFor(_ context.Context, connID *uuid.UUID) (service.SavedCardCharger, error) {
	f.saw = true
	f.gotConnID = connID
	return f.charger, nil
}

// TestRetryWorker_ChargesOnRecordedGateway proves B1 PR2: a dunning retry charges
// the saved card on its recorded gateway (via the router), not the platform
// saved-charger.
func TestRetryWorker_ChargesOnRecordedGateway(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID: uuid.New(), TenantID: uuid.New(), InvoiceNumber: "INV-R", Total: 10000, Currency: "USD",
		Status: domain.InvoiceStatusPastDue, RetryCount: 1, DunningActionID: "24h",
		DunningContextKey: "USD:insufficient_funds", DunningManagedBy: "worker", NextRetryAt: &now,
	}
	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{Success: true, PaymentID: "interactive"}}
	retrySvc := service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)})
	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})

	platform := &fakeSavedCharger{name: "platform"}
	byo := &fakeSavedCharger{name: "byo"}
	connID := uuid.New()
	w.SetSavedMethodCharging(platform, &fakeCustomerLookup{connID: &connID})
	router := &fakeCardRouter{charger: byo}
	w.SetChargerRouter(router)

	w.processRetries(context.Background())

	if !router.saw || router.gotConnID == nil || *router.gotConnID != connID {
		t.Fatalf("router should be consulted with the saved connection %v, got %v", connID, router.gotConnID)
	}
	if byo.charges != 1 {
		t.Fatalf("BYO gateway should be charged once, got %d", byo.charges)
	}
	if platform.charges != 0 || gw.calls != 0 {
		t.Fatalf("must not charge platform (%d) or interactive gateway (%d) when a BYO card is recorded", platform.charges, gw.calls)
	}
}

func TestRetryWorker_PaymentSuccess_RecordsRecoveryWithDunningSnapshot(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-005",
		Total:             10000,
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        2,
		DunningActionID:   "24h",
		DunningContextKey: "USD:insufficient_funds",
		NextRetryAt:       &now,
	}

	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{Success: true, PaymentID: "pay_456"}}
	retrySvc := service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)})
	recorder := &mockRecoveryRecorder{}

	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})
	w.SetRecoveryRecorder(recorder)
	w.processRetries(context.Background())

	if len(recorder.recorded) != 1 {
		t.Fatalf("expected 1 recovery recording, got %d", len(recorder.recorded))
	}
	snap := recorder.recorded[0]
	// The snapshot must retain the attribution fields that the paid update clears.
	if snap.RetryCount != 2 {
		t.Errorf("snapshot RetryCount = %d, want 2", snap.RetryCount)
	}
	if snap.DunningActionID != "24h" {
		t.Errorf("snapshot DunningActionID = %q, want 24h (pre-clear value)", snap.DunningActionID)
	}
	if snap.PaidAt == nil {
		t.Error("snapshot PaidAt should be set at payment time")
	}
	// The persisted invoice still has its dunning fields cleared.
	if len(repo.updated) != 1 || repo.updated[0].DunningActionID != "" {
		t.Error("stored invoice should have DunningActionID cleared")
	}
}

func TestRetryWorker_PaymentFailure_NoRecoveryRecorded(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-006",
		Total:             10000,
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        1,
		DunningActionID:   "1h",
		DunningContextKey: "USD:card_declined",
		NextRetryAt:       &now,
	}

	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{Success: false, ErrorCode: "card_declined"}}
	retrySvc := service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)})
	recorder := &mockRecoveryRecorder{}

	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})
	w.SetRecoveryRecorder(recorder)
	w.processRetries(context.Background())

	if len(recorder.recorded) != 0 {
		t.Fatalf("failed payment must not record a recovery, got %d", len(recorder.recorded))
	}
}

func TestRetryWorker_PaymentFailure(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-002",
		Total:             5000,
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        1,
		DunningActionID:   "1h",
		DunningContextKey: "USD:card_declined",
		DunningManagedBy:  "worker",
		NextRetryAt:       &now,
	}

	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{
		Success:   false,
		ErrorCode: "insufficient_funds",
		ErrorMsg:  "not enough balance",
	}}
	dunningRepo := &mockDunningRepo{weights: make(map[string]domain.DunningWeight)}
	retrySvc := service.NewSmartRetryService(dunningRepo)

	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})
	w.processRetries(context.Background())

	if len(repo.updated) != 1 {
		t.Fatalf("expected 1 update, got %d", len(repo.updated))
	}

	updated := repo.updated[0]
	if updated.Status != domain.InvoiceStatusPastDue {
		t.Errorf("expected status=past_due, got %s", updated.Status)
	}
	if updated.NextRetryAt == nil {
		t.Error("expected NextRetryAt to be set for next retry")
	}
	if updated.DunningActionID == "" {
		t.Error("expected DunningActionID to be set")
	}
	if updated.DunningContextKey == "" {
		t.Error("expected DunningContextKey to be set")
	}
	if updated.LastPaymentError != "insufficient_funds" {
		t.Errorf("expected LastPaymentError=insufficient_funds, got %s", updated.LastPaymentError)
	}
	if updated.RetryCount != 2 {
		t.Errorf("expected RetryCount=2, got %d", updated.RetryCount)
	}

	// Check failure outcome was recorded for previous action
	if len(dunningRepo.history) != 1 {
		t.Fatalf("expected 1 history entry, got %d", len(dunningRepo.history))
	}
	if dunningRepo.history[0].Outcome != "failure" {
		t.Errorf("expected outcome=failure, got %s", dunningRepo.history[0].Outcome)
	}
	if dunningRepo.history[0].Reward != 0.0 {
		t.Errorf("expected reward=0.0, got %f", dunningRepo.history[0].Reward)
	}
}

func TestRetryWorker_MaxRetries(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-003",
		Total:             2000,
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        9, // Will become 10 after increment → max reached
		DunningActionID:   "3d",
		DunningContextKey: "USD:card_expired",
		DunningManagedBy:  "worker",
		NextRetryAt:       &now,
	}

	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{
		Success:   false,
		ErrorCode: "card_expired",
	}}
	dunningRepo := &mockDunningRepo{weights: make(map[string]domain.DunningWeight)}
	retrySvc := service.NewSmartRetryService(dunningRepo)

	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})
	w.processRetries(context.Background())

	if len(repo.updated) != 1 {
		t.Fatalf("expected 1 update, got %d", len(repo.updated))
	}

	updated := repo.updated[0]
	if updated.Status != domain.InvoiceStatusUncollectible {
		t.Errorf("expected status=uncollectible, got %s", updated.Status)
	}
	if updated.NextRetryAt != nil {
		t.Error("expected NextRetryAt to be nil for uncollectible invoice")
	}
}

func TestRetryWorker_GatewayError(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		InvoiceNumber:     "INV-004",
		Total:             3000,
		Currency:          "USD",
		Status:            domain.InvoiceStatusPastDue,
		RetryCount:        1,
		DunningActionID:   "24h",
		DunningContextKey: "USD:network_error",
		DunningManagedBy:  "worker",
		NextRetryAt:       &now,
	}

	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{
		result: nil,
		err:    context.DeadlineExceeded, // Infra error
	}
	dunningRepo := &mockDunningRepo{weights: make(map[string]domain.DunningWeight)}
	retrySvc := service.NewSmartRetryService(dunningRepo)

	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})
	w.processRetries(context.Background())

	if len(repo.updated) != 1 {
		t.Fatalf("expected 1 update, got %d", len(repo.updated))
	}

	updated := repo.updated[0]
	// Should schedule a 5-minute retry, NOT record outcome
	if updated.NextRetryAt == nil {
		t.Error("expected NextRetryAt to be set for 5min retry")
	}
	if updated.NextRetryAt != nil {
		diff := time.Until(*updated.NextRetryAt)
		if diff < 4*time.Minute || diff > 6*time.Minute {
			t.Errorf("expected ~5min retry, got %v", diff)
		}
	}

	// No outcome should be recorded for infra errors
	if len(dunningRepo.history) != 0 {
		t.Errorf("expected 0 history entries for infra error, got %d", len(dunningRepo.history))
	}
}

// writeOffRepo is a mockInvoiceRepo whose give-up calls are observable. Its
// tenant-scoped read fails on a tenant-less context, like the real repository.
type writeOffRepo struct {
	mockInvoiceRepo
	marked       int
	transitioned bool
}

func (r *writeOffRepo) MarkUncollectibleScoped(_ context.Context, _, _ uuid.UUID) (bool, error) {
	r.marked++
	return r.transitioned, nil
}

func (r *writeOffRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.Invoice, error) {
	if _, ok := ctx.Value(domain.TenantIDKey).(uuid.UUID); !ok {
		return nil, errors.New("tenant_id missing from context")
	}
	return &domain.Invoice{ID: id, Status: domain.InvoiceStatusUncollectible}, nil
}

type recordingWriteOff struct{ posted []uuid.UUID }

func (l *recordingWriteOff) RecordInvoiceWriteOff(_ context.Context, inv *domain.Invoice) error {
	l.posted = append(l.posted, inv.ID)
	return nil
}

func TestRetryWorker_MaxRetries_PostsTheWriteOff(t *testing.T) {
	for _, tc := range []struct {
		name         string
		transitioned bool
		wantPosted   int
	}{
		{"this worker made the transition", true, 1},
		{"another path already wrote it off", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			inv := &domain.Invoice{
				ID: uuid.New(), TenantID: uuid.New(), InvoiceNumber: "INV-004", Total: 2000, Currency: "USD",
				Status: domain.InvoiceStatusPastDue, RetryCount: 9, DunningManagedBy: "worker", NextRetryAt: &now,
			}
			repo := &writeOffRepo{mockInvoiceRepo: mockInvoiceRepo{invoices: []*domain.Invoice{inv}}, transitioned: tc.transitioned}
			gw := &mockGateway{result: &port.PaymentResult{Success: false, ErrorCode: "card_declined"}}
			ledger := &recordingWriteOff{}

			w := NewRetryWorker(repo, service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)}), gw, &mockNotifier{})
			w.SetWriteOffLedger(ledger)
			w.processRetries(context.Background())

			if len(repo.updated) != 1 || repo.updated[0].RetryCount != 10 || repo.updated[0].LastPaymentError != "card_declined" {
				t.Fatalf("updates = %+v, want the final attempt recorded", repo.updated)
			}
			if repo.marked != 1 {
				t.Errorf("marked uncollectible %d times, want 1", repo.marked)
			}
			if len(ledger.posted) != tc.wantPosted {
				t.Errorf("posted %d write-offs, want %d", len(ledger.posted), tc.wantPosted)
			}
		})
	}
}

func TestRetryWorker_RecordsThePaymentIDRefundsNeed(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID: uuid.New(), TenantID: uuid.New(), InvoiceNumber: "INV-005", Total: 2000, Currency: "USD",
		Status: domain.InvoiceStatusPastDue, DunningManagedBy: "worker", NextRetryAt: &now,
	}
	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{Success: true, PaymentID: "pi_123"}}

	w := NewRetryWorker(repo, service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)}), gw, &mockNotifier{})
	w.processRetries(context.Background())

	if len(repo.paymentIDs) != 1 || repo.paymentIDs[0] != "pi_123" {
		t.Errorf("recorded payment ids = %v, want [pi_123]", repo.paymentIDs)
	}
}

func TestRetryWorker_NoChargeDueRecordsNoPaymentID(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID: uuid.New(), TenantID: uuid.New(), InvoiceNumber: "INV-006", Total: 2000, AmountPaid: 2000, Currency: "USD",
		Status: domain.InvoiceStatusPastDue, DunningManagedBy: "worker", NextRetryAt: &now,
	}
	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}

	w := NewRetryWorker(repo, service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)}), &mockGateway{}, &mockNotifier{})
	w.processRetries(context.Background())

	if len(repo.paymentIDs) != 0 {
		t.Errorf("recorded payment ids = %v, want none", repo.paymentIDs)
	}
}

type recordingCanceler struct{ canceled []uuid.UUID }

func (c *recordingCanceler) CancelForNonPayment(_ context.Context, _, subscriptionID uuid.UUID) error {
	c.canceled = append(c.canceled, subscriptionID)
	return nil
}

// subInvoiceRepo reads back an invoice with the subscription it belongs to.
type subInvoiceRepo struct {
	writeOffRepo
	subscriptionID *uuid.UUID
}

func (r *subInvoiceRepo) GetByID(_ context.Context, id uuid.UUID) (*domain.Invoice, error) {
	return &domain.Invoice{ID: id, SubscriptionID: r.subscriptionID}, nil
}

func TestRetryWorker_MaxRetries_CancelsTheSubscription(t *testing.T) {
	subID := uuid.New()
	for _, tc := range []struct {
		name         string
		subscription *uuid.UUID
		transitioned bool
		want         int
	}{
		{"a subscription invoice", &subID, true, 1},
		{"a one-off invoice has nothing to cancel", nil, true, 0},
		{"another path already wrote it off", &subID, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			inv := &domain.Invoice{
				ID: uuid.New(), TenantID: uuid.New(), InvoiceNumber: "INV-007", Total: 2000, Currency: "USD",
				Status: domain.InvoiceStatusPastDue, RetryCount: 9, DunningManagedBy: "worker", NextRetryAt: &now,
			}
			repo := &subInvoiceRepo{subscriptionID: tc.subscription}
			repo.invoices = []*domain.Invoice{inv}
			repo.transitioned = tc.transitioned
			gw := &mockGateway{result: &port.PaymentResult{Success: false, ErrorCode: "card_declined"}}
			canceler := &recordingCanceler{}

			w := NewRetryWorker(repo, service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)}), gw, &mockNotifier{})
			w.SetWriteOffLedger(&recordingWriteOff{})
			w.SetNonPaymentCanceler(canceler)
			w.processRetries(context.Background())

			if len(canceler.canceled) != tc.want {
				t.Errorf("canceled %v, want %d", canceler.canceled, tc.want)
			}
		})
	}
}

// A self-hosted install with only BYO Stripe keys has no platform saved-charger;
// a retry must still charge the card on the tenant's own account.
func TestRetryWorker_NoPlatformKey_ChargesBYOCard(t *testing.T) {
	now := time.Now()
	inv := &domain.Invoice{
		ID: uuid.New(), TenantID: uuid.New(), InvoiceNumber: "INV-B", Total: 10000, Currency: "USD",
		Status: domain.InvoiceStatusPastDue, RetryCount: 1, DunningActionID: "24h",
		DunningContextKey: "USD:insufficient_funds", DunningManagedBy: "worker", NextRetryAt: &now,
	}
	repo := &mockInvoiceRepo{invoices: []*domain.Invoice{inv}}
	gw := &mockGateway{result: &port.PaymentResult{Success: true, PaymentID: "interactive"}}
	retrySvc := service.NewSmartRetryService(&mockDunningRepo{weights: make(map[string]domain.DunningWeight)})
	w := NewRetryWorker(repo, retrySvc, gw, &mockNotifier{})

	byo := &fakeSavedCharger{name: "byo"}
	connID := uuid.New()
	w.SetSavedMethodCharging(nil, &fakeCustomerLookup{connID: &connID})
	w.SetChargerRouter(&fakeCardRouter{charger: byo})

	w.processRetries(context.Background())

	if byo.charges != 1 || gw.calls != 0 {
		t.Fatalf("BYO charges = %d, interactive calls = %d, want 1 and 0", byo.charges, gw.calls)
	}
}
