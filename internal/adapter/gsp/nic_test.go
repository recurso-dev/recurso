package gsp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

type stubIRPConfigRepo struct {
	configs map[string]*domain.IRPConfig
}

func (s *stubIRPConfigRepo) GetByTenantEntity(_ context.Context, _ uuid.UUID, _ *uuid.UUID, env string) (*domain.IRPConfig, error) {
	return s.configs[env], nil
}

func testRSAKeyAndPEM(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return key, pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
}

func testRSAPEM(t *testing.T) []byte {
	_, keyPEM := testRSAKeyAndPEM(t)
	return keyPEM
}

func TestNewNICAdapter_BaseURLAndKeyValidation(t *testing.T) {
	keyPEM := testRSAPEM(t)

	sandbox, err := NewNICAdapter("sandbox", keyPEM, nil)
	if err != nil {
		t.Fatalf("sandbox adapter: %v", err)
	}
	if sandbox.baseURL != nicSandboxURL {
		t.Fatalf("sandbox baseURL = %q, want %q", sandbox.baseURL, nicSandboxURL)
	}

	prod, err := NewNICAdapter("production", keyPEM, nil)
	if err != nil {
		t.Fatalf("production adapter: %v", err)
	}
	if prod.baseURL != nicProductionURL {
		t.Fatalf("production baseURL = %q, want %q", prod.baseURL, nicProductionURL)
	}

	if _, err := NewNICAdapter("sandbox", []byte("not-a-pem"), nil); err == nil {
		t.Fatal("expected error for invalid PEM")
	}
}

func TestNICAdapter_GetIRNByDocDetails_ReturnsFailed(t *testing.T) {
	adapter, err := NewNICAdapter("sandbox", testRSAPEM(t), nil)
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	resp, err := adapter.GetIRNByDocDetails(context.Background(), "INV", "INV-1", "01/01/2026")
	if err == nil {
		t.Fatal("expected error from direct GetIRNByDocDetails")
	}
	if resp == nil || resp.Status != "FAILED" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestNICAdapter_CancelIRN_FailsClosed(t *testing.T) {
	adapter, err := NewNICAdapter("sandbox", testRSAPEM(t), nil)
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	if err := adapter.CancelIRN(context.Background(), "irn-123", "dup"); err == nil {
		t.Fatal("expected error from direct CancelIRN without tenant context")
	}
}

func TestNICAdapter_CancelIRNFull_SuccessAndValidation(t *testing.T) {
	key, keyPEM := testRSAKeyAndPEM(t)
	sek := []byte("0123456789abcdef0123456789abcdef")                    // 32 bytes AES-256
	encSEK, err := rsa.EncryptPKCS1v15(rand.Reader, &key.PublicKey, sek) //nolint:staticcheck // SA1019: mirrors NIC IRP protocol requirement (see crypto.go)
	if err != nil {
		t.Fatalf("encrypt SEK: %v", err)
	}

	var gotCancelPayload map[string]string
	var gotAuthToken, gotGSTIN string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/eivital/v1.04/auth":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Status": 1,
				"Data": map[string]string{
					"AuthToken": "tok-abc",
					"Sek":       base64.StdEncoding.EncodeToString(encSEK),
				},
			})
		case "/eicore/v1.03/Invoice/Cancel":
			gotAuthToken = r.Header.Get("AuthToken")
			gotGSTIN = r.Header.Get("Gstin")
			var reqBody struct {
				Data string `json:"Data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			plain, err := decryptResponse(reqBody.Data, sek)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := json.Unmarshal(plain, &gotCancelPayload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Status": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tenantID := uuid.New()
	adapter, err := NewNICAdapter("production", keyPEM, nil)
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	adapter.baseURL = srv.URL
	adapter.irpConfigRepo = &stubIRPConfigRepo{
		configs: map[string]*domain.IRPConfig{
			"production": {
				TenantID:     tenantID.String(),
				Environment:  "production",
				ClientID:     "cid",
				ClientSecret: "csec",
				Username:     "user",
				Password:     "pass",
				GSTIN:        "29ABCDE1234F1Z5",
				IsEnabled:    true,
			},
		},
	}

	// Validation checks before hitting network.
	if err := adapter.CancelIRNFull(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil request")
	}
	if err := adapter.CancelIRNFull(context.Background(), &port.CancelIRNRequest{TenantID: tenantID, IRN: "", CancelCode: 1}); err == nil {
		t.Fatal("expected error for empty IRN")
	}
	if err := adapter.CancelIRNFull(context.Background(), &port.CancelIRNRequest{TenantID: tenantID, IRN: "irn-1", CancelCode: 5}); err == nil {
		t.Fatal("expected error for out-of-range cancel code")
	}
	if err := adapter.CancelIRNFull(context.Background(), &port.CancelIRNRequest{TenantID: tenantID, IRN: "irn-1", CancelCode: 1, Reason: strings.Repeat("a", 101)}); err == nil {
		t.Fatal("expected error for reason > 100 chars")
	}

	if err := adapter.CancelIRNFull(context.Background(), &port.CancelIRNRequest{
		TenantID:   tenantID,
		IRN:        "irn-abc",
		CancelCode: 2,
		Reason:     " data entry mistake ",
	}); err != nil {
		t.Fatalf("CancelIRNFull: %v", err)
	}
	if gotAuthToken != "tok-abc" || gotGSTIN != "29ABCDE1234F1Z5" {
		t.Fatalf("unexpected headers: auth=%q gstin=%q", gotAuthToken, gotGSTIN)
	}
	if gotCancelPayload["Irn"] != "irn-abc" || gotCancelPayload["CnlRsn"] != "2" || gotCancelPayload["CnlRem"] != "data entry mistake" {
		t.Fatalf("unexpected cancel payload: %+v", gotCancelPayload)
	}
}

func TestNICAdapter_CancelIRNFull_APIError(t *testing.T) {
	key, keyPEM := testRSAKeyAndPEM(t)
	sek := []byte("0123456789abcdef0123456789abcdef")
	encSEK, err := rsa.EncryptPKCS1v15(rand.Reader, &key.PublicKey, sek) //nolint:staticcheck // SA1019: mirrors NIC IRP protocol requirement (see crypto.go)
	if err != nil {
		t.Fatalf("encrypt SEK: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/eivital/v1.04/auth" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Status": 1,
				"Data": map[string]string{
					"AuthToken": "tok-abc",
					"Sek":       base64.StdEncoding.EncodeToString(encSEK),
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 0,
			"ErrorDetails": []map[string]string{
				{"error_code": "9999", "error_message": "IRN cancellation window expired"},
			},
		})
	}))
	defer srv.Close()

	tenantID := uuid.New()
	adapter, err := NewNICAdapter("production", keyPEM, nil)
	if err != nil {
		t.Fatalf("new adapter: %v", err)
	}
	adapter.baseURL = srv.URL
	adapter.irpConfigRepo = &stubIRPConfigRepo{
		configs: map[string]*domain.IRPConfig{
			"production": {
				TenantID:     tenantID.String(),
				Environment:  "production",
				ClientID:     "cid",
				ClientSecret: "csec",
				Username:     "user",
				Password:     "pass",
				GSTIN:        "29ABCDE1234F1Z5",
				IsEnabled:    true,
			},
		},
	}

	err = adapter.CancelIRNFull(context.Background(), &port.CancelIRNRequest{
		TenantID:   tenantID,
		IRN:        "irn-old",
		CancelCode: 3,
		Reason:     "order cancelled",
	})
	if err == nil || !strings.Contains(err.Error(), "9999") || !strings.Contains(err.Error(), "window expired") {
		t.Fatalf("expected structured NIC error, got: %v", err)
	}
}
