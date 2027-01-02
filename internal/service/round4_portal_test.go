package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

type portalMultiTenantCustomerRepo struct {
	port.CustomerRepository
	matches []*domain.Customer
}

func (m *portalMultiTenantCustomerRepo) FindByEmailAcrossTenants(_ context.Context, _ string) ([]*domain.Customer, error) {
	return m.matches, nil
}

func TestPortalRequestMagicLink_RejectsCrossTenantAmbiguity(t *testing.T) {
	custRepo := &portalMultiTenantCustomerRepo{
		matches: []*domain.Customer{
			{ID: uuid.New(), TenantID: uuid.New(), Email: "shared@example.com"},
			{ID: uuid.New(), TenantID: uuid.New(), Email: "shared@example.com"},
		},
	}
	svc := NewPortalService(custRepo, nil, nil, nil, nil, nil, nil, "")
	if _, err := svc.RequestMagicLink(context.Background(), "shared@example.com"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("ambiguous cross-tenant email err = %v, want ErrCustomerNotFound", err)
	}
}
