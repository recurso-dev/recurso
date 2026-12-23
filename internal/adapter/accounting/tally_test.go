package accounting

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

func TestTallyAdapter_AppendCreateAndUpdate(t *testing.T) {
	dir := t.TempDir()
	adapter := NewTallyAdapter(dir)
	ctx := context.Background()

	name := "Acme Pvt Ltd"
	cust := &domain.Customer{
		ID:    uuid.New(),
		Name:  &name,
		Email: "billing@acme.in",
	}

	if _, err := adapter.SyncCustomer(ctx, cust, ""); err != nil {
		t.Fatalf("SyncCustomer create: %v", err)
	}
	if _, err := adapter.SyncCustomer(ctx, cust, "tally-file.jsonl"); err != nil {
		t.Fatalf("SyncCustomer update: %v", err)
	}

	inv := &domain.Invoice{
		ID:            uuid.New(),
		CustomerID:    cust.ID,
		InvoiceNumber: "INV-100",
		Currency:      "INR",
		Subtotal:      10000,
		TaxAmount:     1800,
		Total:         11800,
		Status:        domain.InvoiceStatusOpen,
		DueDate:       time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
	}
	if _, err := adapter.SyncInvoice(ctx, inv, port.InvoiceSyncRefs{}, ""); err != nil {
		t.Fatalf("SyncInvoice: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 JSONL file, got %d", len(entries))
	}

	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL records, got %d", len(lines))
	}

	var r0, r1, r2 tallyRecord
	if err := json.Unmarshal([]byte(lines[0]), &r0); err != nil {
		t.Fatalf("unmarshal r0: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &r1); err != nil {
		t.Fatalf("unmarshal r1: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[2]), &r2); err != nil {
		t.Fatalf("unmarshal r2: %v", err)
	}

	if r0.Type != "customer" || r0.Action != "create" {
		t.Fatalf("r0 = (%s, %s), want (customer, create)", r0.Type, r0.Action)
	}
	if r1.Type != "customer" || r1.Action != "update" {
		t.Fatalf("r1 = (%s, %s), want (customer, update)", r1.Type, r1.Action)
	}
	if r2.Type != "invoice" || r2.Action != "create" {
		t.Fatalf("r2 = (%s, %s), want (invoice, create)", r2.Type, r2.Action)
	}
}
