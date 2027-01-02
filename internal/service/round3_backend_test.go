package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
)

func TestLoginWithOAuth_BlocksMFAAndLockedAccounts(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(15 * time.Minute)
	userID := uuid.New()
	tenantID := uuid.New()

	cases := []struct {
		name    string
		user    *domain.User
		wantErr error
	}{
		{
			name:    "mfa enabled account blocked",
			user:    &domain.User{ID: userID, TenantID: tenantID, Email: "mfa@example.com", MFAEnabled: true},
			wantErr: ErrOAuthMFARequired,
		},
		{
			name:    "locked account blocked",
			user:    &domain.User{ID: userID, TenantID: tenantID, Email: "lock@example.com", LockedUntil: &future},
			wantErr: domain.ErrAccountLocked,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			users := newFakeUserRepo()
			_ = users.Create(context.Background(), tc.user)
			identities := newFakeOAuthIdentityRepo()
			svc := NewAuthService(users, newFakeSessionRepo(), nil, time.Hour)
			svc.ConfigureOAuth(identities)

			// Branch 2: unlinked email match must not bypass MFA/lockout or link.
			_, _, err := svc.LoginWithOAuth(context.Background(), "google", &OAuthUserInfo{
				ProviderUserID: "g-1",
				Email:          tc.user.Email,
				EmailVerified:  true,
			}, "test")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("branch 2 err = %v, want %v", err, tc.wantErr)
			}
			if len(identities.byProviderUID) != 0 {
				t.Fatalf("must not link OAuth identity onto MFA/locked account")
			}

			// Branch 1: already-linked identity must still enforce MFA/lockout.
			_ = identities.Create(context.Background(), &domain.OAuthIdentity{
				ID: uuid.New(), UserID: tc.user.ID, Provider: "google", ProviderUserID: "g-1", Email: tc.user.Email,
			})
			_, _, err = svc.LoginWithOAuth(context.Background(), "google", &OAuthUserInfo{
				ProviderUserID: "g-1",
				Email:          tc.user.Email,
				EmailVerified:  true,
			}, "test")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("branch 1 err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestEInvoiceIsEligible_AcceptsNormalizedIndiaCodes(t *testing.T) {
	svc := &EInvoiceService{}
	gstin := "29ABCDE1234F1Z5"
	for _, country := range []string{"India", "india", "IN", "in"} {
		c := &domain.Customer{
			BillingAddress: domain.BillingAddress{Country: country},
			GSTIN:          &gstin,
			TaxType:        "business",
		}
		if !svc.isEligible(c) {
			t.Errorf("isEligible(%q) = false, want true", country)
		}
	}
	us := &domain.Customer{
		BillingAddress: domain.BillingAddress{Country: "US"},
		GSTIN:          &gstin,
		TaxType:        "business",
	}
	if svc.isEligible(us) {
		t.Error("isEligible(US) = true, want false")
	}
}
