package accounting

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port/porttest"
)

type recordingConnRepo struct {
	porttest.UnimplementedAccountingConnectionRepository
	updated *domain.AccountingConnection
}

func (r *recordingConnRepo) Update(_ context.Context, conn *domain.AccountingConnection) error {
	cp := *conn
	r.updated = &cp
	return nil
}

func TestRefreshAccessToken_RotatesAndPersists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "old-refresh" {
			t.Errorf("unexpected form: %v", r.Form)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`))
	}))
	defer srv.Close()

	cfg := &OAuthConfig{ClientID: "cid", ClientSecret: "csec", TokenURL: srv.URL}
	conn := &domain.AccountingConnection{AccessToken: "old-access", RefreshToken: "old-refresh"}
	repo := &recordingConnRepo{}

	if err := RefreshAccessToken(context.Background(), cfg, conn, repo); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.updated == nil {
		t.Fatal("expected refreshed connection to be persisted")
	}
	if repo.updated.AccessToken != "new-access" || repo.updated.RefreshToken != "new-refresh" {
		t.Fatalf("persisted tokens = (%q, %q), want (new-access, new-refresh)",
			repo.updated.AccessToken, repo.updated.RefreshToken)
	}
	if repo.updated.TokenExpiresAt == nil {
		t.Fatal("expected TokenExpiresAt to be set")
	}
}

func TestRefreshAccessToken_InvalidGrantReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"token expired"}`))
	}))
	defer srv.Close()

	cfg := &OAuthConfig{ClientID: "cid", ClientSecret: "csec", TokenURL: srv.URL}
	conn := &domain.AccountingConnection{AccessToken: "old", RefreshToken: "expired"}
	repo := &recordingConnRepo{}

	err := RefreshAccessToken(context.Background(), cfg, conn, repo)
	if err == nil {
		t.Fatal("expected error on invalid_grant")
	}
	if repo.updated != nil {
		t.Fatal("must not persist connection on refresh error")
	}
}

func TestExchangeCode_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "auth-123" {
			t.Errorf("unexpected form: %v", r.Form)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-1","refresh_token":"ref-1","expires_in":1800}`))
	}))
	defer srv.Close()

	cfg := &OAuthConfig{ClientID: "cid", ClientSecret: "csec", RedirectURL: "https://app.example/cb", TokenURL: srv.URL}
	tok, err := ExchangeCode(context.Background(), cfg, "auth-123")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok.AccessToken != "tok-1" || tok.RefreshToken != "ref-1" {
		t.Fatalf("unexpected token response: %+v", tok)
	}
}
