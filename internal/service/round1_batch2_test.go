package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

type atomicDisputeRepo struct {
	mu      sync.Mutex
	dispute *domain.InvoiceDispute
}

func (r *atomicDisputeRepo) Create(context.Context, *domain.InvoiceDispute) error { return nil }
func (r *atomicDisputeRepo) GetByID(_ context.Context, id uuid.UUID) (*domain.InvoiceDispute, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dispute == nil || r.dispute.ID != id {
		return nil, domain.ErrDisputeNotFound
	}
	cp := *r.dispute
	return &cp, nil
}
func (r *atomicDisputeRepo) GetOpenByInvoiceID(context.Context, uuid.UUID) (*domain.InvoiceDispute, error) {
	return nil, nil
}
func (r *atomicDisputeRepo) UpdateReason(context.Context, uuid.UUID, uuid.UUID, string) error {
	return nil
}
func (r *atomicDisputeRepo) ListByCustomerID(context.Context, uuid.UUID) ([]*domain.InvoiceDispute, error) {
	return nil, nil
}
func (r *atomicDisputeRepo) ListByCustomerIDPaged(context.Context, uuid.UUID, int, int) ([]*domain.InvoiceDispute, error) {
	return nil, nil
}
func (r *atomicDisputeRepo) ListByTenant(context.Context, uuid.UUID, string, int, int) ([]*domain.InvoiceDispute, error) {
	return nil, nil
}
func (r *atomicDisputeRepo) Resolve(ctx context.Context, tenantID, id uuid.UUID, note string) error {
	return r.Close(ctx, tenantID, id, domain.DisputeStatusResolved, note)
}
func (r *atomicDisputeRepo) Close(_ context.Context, tenantID, id uuid.UUID, status domain.DisputeStatus, note string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dispute == nil || r.dispute.ID != id || r.dispute.TenantID != tenantID || r.dispute.Status != domain.DisputeStatusOpen {
		return domain.ErrDisputeNotFound
	}
	r.dispute.Status = status
	n := note
	r.dispute.Note = &n
	return nil
}

type countingCNRepo struct {
	mockCreditNoteRepo
	mu    sync.Mutex
	calls int
}

func (c *countingCNRepo) Create(ctx context.Context, cn *domain.CreditNote) error {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.mockCreditNoteRepo.Create(ctx, cn)
}

func TestDisputeResolveWithOutcome_ConcurrentDoubleCreditPrevented(t *testing.T) {
	tenantID := uuid.New()
	custID := uuid.New()
	invID := uuid.New()
	dispID := uuid.New()
	repo := &atomicDisputeRepo{
		dispute: &domain.InvoiceDispute{
			ID:         dispID,
			TenantID:   tenantID,
			InvoiceID:  invID,
			CustomerID: custID,
			Status:     domain.DisputeStatusOpen,
		},
	}
	inv := &domain.Invoice{ID: invID, TenantID: tenantID, CustomerID: custID, Total: 5000, AmountDue: 5000, Currency: "USD"}
	invRepo := &disputeMockInvoiceRepo{invoices: map[uuid.UUID]*domain.Invoice{invID: inv}}
	cnRepo := &countingCNRepo{}
	cnSvc := NewCreditNoteService(
		cnRepo,
		&mockCNCustomerRepo{customer: &domain.Customer{ID: custID, TenantID: tenantID}},
		&mockCNInvoiceRepo{inv: inv},
		nil,
	)

	svc := NewDisputeService(repo)
	svc.SetCreditIssuer(cnSvc, invRepo)

	var wg sync.WaitGroup
	var successes atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cn, err := svc.ResolveWithOutcome(context.Background(), tenantID, uuid.Nil, "", dispID, DisputeResolution{
				Accept:      true,
				IssueCredit: true,
			})
			if err == nil && cn != nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := successes.Load(); got != 1 {
		t.Fatalf("concurrent resolves succeeded = %d, want 1", got)
	}
	if got := cnRepo.calls; got != 1 {
		t.Fatalf("creditNotes.Create calls = %d, want 1", got)
	}
}

type mockSubRepoUpgrade struct {
	port.SubscriptionRepository
	sub *domain.Subscription
}

func (m *mockSubRepoUpgrade) GetByID(context.Context, uuid.UUID) (*domain.Subscription, error) {
	return m.sub, nil
}

type mockCustRepoUpgrade struct {
	port.CustomerRepository
	cust *domain.Customer
}

func (m *mockCustRepoUpgrade) GetByID(context.Context, uuid.UUID) (*domain.Customer, error) {
	return m.cust, nil
}

type mockPlanRepoPair struct {
	port.PlanRepository
	plans map[uuid.UUID]*domain.Plan
}

func (m *mockPlanRepoPair) GetByID(_ context.Context, id uuid.UUID) (*domain.Plan, error) {
	return m.plans[id], nil
}

func TestSubscriptionUpgrade_RejectsCrossCurrencyPlanChange(t *testing.T) {
	tenantID := uuid.New()
	custID := uuid.New()
	subID := uuid.New()
	oldPlanID := uuid.New()
	newPlanID := uuid.New()

	sub := &domain.Subscription{
		ID:         subID,
		TenantID:   tenantID,
		CustomerID: custID,
		PlanID:     oldPlanID,
		Status:     domain.SubscriptionStatusActive,
	}
	svc := &SubscriptionService{
		subRepo:      &mockSubRepoUpgrade{sub: sub},
		customerRepo: &mockCustRepoUpgrade{cust: &domain.Customer{ID: custID, TenantID: tenantID}},
		planRepo: &mockPlanRepoPair{plans: map[uuid.UUID]*domain.Plan{
			oldPlanID: {ID: oldPlanID, Prices: []domain.Price{{Amount: 10000, Currency: "INR"}}},
			newPlanID: {ID: newPlanID, Prices: []domain.Price{{Amount: 1000, Currency: "USD"}}},
		}},
	}

	if _, err := svc.PreviewPlanChange(context.Background(), tenantID, subID, newPlanID); err == nil {
		t.Fatal("PreviewPlanChange must reject cross-currency plan change")
	}
	if _, err := svc.UpdateSubscription(context.Background(), tenantID, subID, newPlanID); err == nil {
		t.Fatal("UpdateSubscription must reject cross-currency plan change")
	}
}
