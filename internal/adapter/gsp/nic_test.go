package gsp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

func testRSAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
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
