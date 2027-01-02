package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/recurso-dev/recurso/internal/adapter/tigerbeetle"
	"github.com/recurso-dev/recurso/internal/core/domain"
	"github.com/recurso-dev/recurso/internal/core/port"
)

// LedgerService orchestrates financial movements.
// Dual-write: always writes to PG (pgRepo), and to TigerBeetle (tbClient) if connected.
type LedgerService struct {
	tbClient *tigerbeetle.LedgerClient
	pgRepo   port.LedgerRepository
	// tenantLookup + reportingCurrency resolve the currency the read-only ledger
	// reports (trial balance, deferred rollforward, close pack) are labeled with,
	// so the UI formats minor-unit totals with the right exponent. Optional and
	// nil-safe: unset, reports fall back to reportingCurrency (default "USD").
	tenantLookup      TenantLookup
	reportingCurrency string
	// entities resolves a posting's legal entity (Multi-Entity Books) so each
	// entity keeps its own ledger + chart of accounts. Optional and nil-safe:
	// unset, every posting resolves to the tenant's primary ledger (LedgerID 1),
	// which is byte-identical to single-entity behavior.
	entities entityLedgerReader
	// recognized returns how much of an invoice's revenue has already been
	// recognized (moved Deferred → Recognized). The write-off split uses it to
	// expense the recognized portion as Bad Debt (code 26) rather than reverse
	// it from Deferred (accrual epic #466/#477). Optional and nil-safe: unset,
	// recognized is treated as 0, so a write-off reverses the full pre-tax from
	// Deferred — byte-identical to the pre-accrual behavior.
	recognized recognizedAmountReader
	// scheduleCanceller cancels an invoice's not-yet-recognized recognition
	// events when it is written off, so under accrual the reversed-out Deferred
	// isn't re-recognized by a stale schedule. Optional and nil-safe; a no-op
	// when the invoice has no schedule (the cash model).
	scheduleCanceller pendingEventCanceller
}

// recognizedAmountReader returns the recognized (earned) revenue for an invoice.
type recognizedAmountReader interface {
	SumRecognizedByInvoice(ctx context.Context, tenantID, invoiceID uuid.UUID) (int64, error)
}

// pendingEventCanceller cancels an invoice's pending recognition events.
type pendingEventCanceller interface {
	CancelPendingForInvoice(ctx context.Context, tenantID, invoiceID uuid.UUID) error
}

// entityLedgerReader is the slice of the entity repository the ledger needs.
type entityLedgerReader interface {
	GetByID(ctx context.Context, id, tenantID uuid.UUID) (*domain.Entity, error)
	GetPrimary(ctx context.Context, tenantID uuid.UUID) (*domain.Entity, error)
}

func NewLedgerService(tbClient *tigerbeetle.LedgerClient, pgRepo port.LedgerRepository) *LedgerService {
	return &LedgerService{tbClient: tbClient, pgRepo: pgRepo, reportingCurrency: "USD"}
}

// SetEntityReader wires per-entity ledger resolution (Multi-Entity Books).
// nil-safe: without it, postings use the primary ledger.
func (s *LedgerService) SetEntityReader(r entityLedgerReader) { s.entities = r }

// SetRecognizedReader wires the recognized-revenue lookup used by the write-off
// bad-debt split. nil-safe: without it, recognized is treated as 0.
func (s *LedgerService) SetRecognizedReader(r recognizedAmountReader) { s.recognized = r }

// SetScheduleCanceller wires the recognition-event canceller used on write-off.
// nil-safe: without it, pending events are not cancelled (fine under the cash
// model, where a written-off invoice has no schedule).
func (s *LedgerService) SetScheduleCanceller(c pendingEventCanceller) { s.scheduleCanceller = c }

// recognizedForInvoice returns the recognized (earned) pre-tax revenue for an
// invoice, capped at preTax, or 0 when no reader is wired / on error (fail safe:
// the write-off then reverses the full amount from Deferred, the pre-accrual
// behavior). A one-off invoice books Revenue directly at issuance (nothing sits
// in Deferred), so its whole pre-tax is treated as recognized → Bad Debt.
func (s *LedgerService) recognizedForInvoice(ctx context.Context, invoice *domain.Invoice, preTax int64) int64 {
	if invoice.SubscriptionID == nil {
		return preTax // one-off: revenue already recognized at issuance
	}
	if s.recognized == nil {
		return 0
	}
	r, err := s.recognized.SumRecognizedByInvoice(ctx, invoice.TenantID, invoice.ID)
	if err != nil {
		slog.WarnContext(ctx, "write-off: recognized-amount lookup failed; reversing full amount from Deferred",
			"invoice_id", invoice.ID, "error", err)
		return 0
	}
	if r < 0 {
		return 0
	}
	if r > preTax {
		return preTax
	}
	return r
}

// ledgerEntity is the resolved posting entity: its TigerBeetle ledger id and
// whether it's the tenant's primary (whose books stay byte-identical to today).
type ledgerEntity struct {
	ID       uuid.UUID
	LedgerID uint32
	Primary  bool
}

// arNamespace derives a stable AR sub-ledger account id per (entity, customer)
// for non-primary entities — the primary entity keeps using the customer id
// directly, so existing AR accounts are unchanged.
var arNamespace = uuid.MustParse("a5b0e1f2-0000-4000-8000-00000000a500")

// resolveEntity determines which entity (and ledger) a posting belongs to. A nil
// entityID, an unresolved id, or no wired reader all fall back to the primary
// ledger — so single-entity tenants and legacy callers are unchanged.
func (s *LedgerService) resolveEntity(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID) ledgerEntity {
	primary := ledgerEntity{LedgerID: 1, Primary: true}
	if s.entities == nil {
		return primary
	}
	if entityID != nil {
		if e, err := s.entities.GetByID(ctx, *entityID, tenantID); err == nil && e != nil {
			return ledgerEntity{ID: e.ID, LedgerID: uint32(e.TBLedgerID), Primary: e.IsPrimary}
		}
	}
	if e, err := s.entities.GetPrimary(ctx, tenantID); err == nil && e != nil {
		return ledgerEntity{ID: e.ID, LedgerID: uint32(e.TBLedgerID), Primary: e.IsPrimary}
	}
	return primary
}

// arAccountID is the AR sub-ledger account id for an (entity, customer). The
// primary entity uses the customer id directly (unchanged); other entities get
// a stable derived id so their receivables are isolated.
func (s *LedgerService) arAccountID(ent ledgerEntity, customerID uuid.UUID) uuid.UUID {
	if ent.Primary {
		return customerID
	}
	return uuid.NewSHA1(arNamespace, append(append([]byte{}, ent.ID[:]...), customerID[:]...))
}

// ensureEntityAR provisions the (entity, customer) AR account before a posting
// references it (idempotent). Primary entity → the legacy per-customer path.
func (s *LedgerService) ensureEntityAR(ctx context.Context, tenantID uuid.UUID, ent ledgerEntity, customerID uuid.UUID) {
	if ent.Primary {
		s.ensureCustomerAR(ctx, tenantID, customerID)
		return
	}
	if s.pgRepo == nil {
		return
	}
	entID := ent.ID
	_ = s.pgRepo.CreateAccount(ctx, &domain.LedgerAccount{
		ID:       s.arAccountID(ent, customerID),
		TenantID: tenantID,
		EntityID: &entID,
		Name:     "Accounts Receivable",
		Type:     domain.AccountTypeAsset,
		Code:     domain.AccountCodeAR,
		LedgerID: ent.LedgerID,
	})
}

// getOrCreateEntityAccount resolves a GL account for an entity, creating it on
// the entity's ledger when absent. The primary entity delegates to the legacy
// per-tenant path, so its accounts (and account ids) are byte-identical.
func (s *LedgerService) getOrCreateEntityAccount(ctx context.Context, tenantID uuid.UUID, ent ledgerEntity, code int, name string, accType domain.AccountType) (uuid.UUID, error) {
	if ent.Primary || ent.ID == uuid.Nil {
		return s.getOrCreateTenantAccount(ctx, tenantID, code, name, accType)
	}
	if s.pgRepo == nil {
		return uuid.Nil, fmt.Errorf("ledger repository not configured")
	}
	if acc, err := s.pgRepo.GetAccountByEntityAndCode(ctx, tenantID, ent.ID, code); err == nil && acc != nil {
		return acc.ID, nil
	}
	entID := ent.ID
	acc := &domain.LedgerAccount{
		ID:       uuid.New(),
		TenantID: tenantID,
		EntityID: &entID,
		Name:     name,
		Type:     accType,
		Code:     code,
		LedgerID: ent.LedgerID,
	}
	if err := s.pgRepo.CreateAccount(ctx, acc); err != nil {
		return uuid.Nil, fmt.Errorf("failed to provision %s account for entity %s: %w", name, ent.ID, err)
	}
	return acc.ID, nil
}

// SetReporting wires the reporting currency for the read-only ledger reports:
// per-tenant base currency via the lookup, with defaultCurrency (REPORTING_CURRENCY
// env, "USD") as the fallback. nil-safe / optional — mirrors the analytics and
// dunning-recovery reporting-currency wiring.
func (s *LedgerService) SetReporting(l TenantLookup, defaultCurrency string) {
	s.tenantLookup = l
	if defaultCurrency != "" {
		s.reportingCurrency = defaultCurrency
	}
}

// ReportingCurrency resolves the currency the ledger reports are labeled with:
// the tenant's base currency when available, else the configured default.
func (s *LedgerService) ReportingCurrency(ctx context.Context, tenantID uuid.UUID) string {
	if s.tenantLookup != nil && tenantID != uuid.Nil {
		if tenant, err := s.tenantLookup.GetByID(ctx, tenantID); err == nil && tenant != nil && tenant.BaseCurrency != "" {
			return tenant.BaseCurrency
		}
	}
	if s.reportingCurrency != "" {
		return s.reportingCurrency
	}
	return "USD"
}

// ledgerAmount converts a money amount to the ledger's unsigned representation.
// Negative amounts (e.g. a credit posted through the wrong path) must never
// wrap into huge uint64 postings.
func ledgerAmount(amount int64) (uint64, error) {
	if amount < 0 {
		return 0, fmt.Errorf("ledger amount must be non-negative, got %d", amount)
	}
	return uint64(amount), nil
}

// SetupTenantAccounts creates the standard chart of accounts for a new tenant.
func (s *LedgerService) SetupTenantAccounts(ctx context.Context, tenantID uuid.UUID) error {
	accounts := domain.TenantChartOfAccounts(tenantID)
	for _, acc := range accounts {
		// Write to PG
		if s.pgRepo != nil {
			if err := s.pgRepo.CreateAccount(ctx, acc); err != nil {
				return err
			}
		}
		// Write to TB
		if s.tbClient != nil {
			acc.UserData128 = domain.UUIDToUint128(tenantID)
			if err := s.tbClient.CreateAccounts(ctx, []*domain.LedgerAccount{acc}); err != nil {
				slog.WarnContext(ctx, "TB CreateAccounts failed (non-fatal)", "error", err)
			}
		}
	}
	return nil
}

// CreateCustomerAccounts creates the necessary sub-ledgers for a customer (AR).
func (s *LedgerService) CreateCustomerAccounts(ctx context.Context, customerID uuid.UUID) error {
	account := &domain.LedgerAccount{
		ID:          customerID,
		Name:        "Accounts Receivable",
		Type:        domain.AccountTypeAsset,
		Code:        domain.AccountCodeAR,
		LedgerID:    1,
		UserData128: domain.UUIDToUint128(customerID),
	}

	if s.pgRepo != nil {
		if err := s.pgRepo.CreateAccount(ctx, account); err != nil {
			slog.WarnContext(ctx, "PG CreateAccount failed", "error", err)
		}
	}

	if s.tbClient != nil {
		return s.tbClient.CreateAccounts(ctx, []*domain.LedgerAccount{account})
	}
	return nil
}

// ensureCustomerAR guarantees the customer's AR sub-ledger account exists
// before a posting references it. CreateAccount is ON CONFLICT DO NOTHING,
// so this is an idempotent no-op after the first call — and it self-heals
// customers created before AR provisioning was wired into every path.
func (s *LedgerService) ensureCustomerAR(ctx context.Context, tenantID, customerID uuid.UUID) {
	if s.pgRepo == nil {
		return
	}
	_ = s.pgRepo.CreateAccount(ctx, &domain.LedgerAccount{
		ID:       customerID,
		TenantID: tenantID,
		Name:     "Accounts Receivable",
		Type:     domain.AccountTypeAsset,
		Code:     domain.AccountCodeAR,
		LedgerID: 1,
	})
}

// getOrCreateTenantAccount resolves a tenant's account by code, creating it
// when absent. The old behavior fell back to hardcoded placeholder UUIDs,
// which can never satisfy the ledger_transactions FK — every posting for a
// tenant without a provisioned chart of accounts failed. Self-heals tenants
// registered before chart provisioning existed.
func (s *LedgerService) getOrCreateTenantAccount(ctx context.Context, tenantID uuid.UUID, code int, name string, accType domain.AccountType) (uuid.UUID, error) {
	if s.pgRepo == nil {
		return uuid.Nil, fmt.Errorf("ledger repository not configured")
	}
	if acc, err := s.pgRepo.GetAccountByTenantAndCode(ctx, tenantID, code); err == nil && acc != nil {
		return acc.ID, nil
	}
	acc := &domain.LedgerAccount{
		ID:       uuid.New(),
		TenantID: tenantID,
		Name:     name,
		Type:     accType,
		Code:     code,
		LedgerID: 1,
	}
	if err := s.pgRepo.CreateAccount(ctx, acc); err != nil {
		return uuid.Nil, fmt.Errorf("failed to provision %s account for tenant %s: %w", name, tenantID, err)
	}
	return acc.ID, nil
}

// RecordInvoice posts the invoice amount to the ledger.
// Debit: Customer AR (Asset)
// Credit: Revenue
func (s *LedgerService) RecordInvoice(ctx context.Context, invoice *domain.Invoice) error {
	// Reject invalid amounts up front (the per-leg guards below would otherwise
	// silently skip a negative total). tax must be within [0, total].
	if invoice.Total < 0 || invoice.TaxAmount < 0 || invoice.TaxAmount > invoice.Total {
		return fmt.Errorf("invoice %s: invalid amounts (total=%d tax=%d)", invoice.ID, invoice.Total, invoice.TaxAmount)
	}
	// Resolve the issuing entity (Multi-Entity Books) — the primary entity keeps
	// LedgerID 1 and the customer-id AR account, so its books are unchanged.
	ent := s.resolveEntity(ctx, invoice.TenantID, invoice.EntityID)
	s.ensureEntityAR(ctx, invoice.TenantID, ent, invoice.CustomerID)

	// A subscription invoice bills for a service delivered over the period, so
	// its revenue is DEFERRED (a liability) and recognized month-by-month by the
	// rev-rec scheduler (which drains Deferred → Recognized). A one-off invoice
	// is earned immediately, so it credits Revenue directly. Crediting Revenue
	// for subscriptions is what double-booked revenue against Recognized (ENG-140).
	var revenueAccountID uuid.UUID
	var err error
	if invoice.SubscriptionID != nil {
		revenueAccountID, err = s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeDeferredRevenue, "Deferred Revenue", domain.AccountTypeLiability)
	} else {
		revenueAccountID, err = s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeRevenue, "Revenue", domain.AccountTypeRevenue)
	}
	if err != nil {
		return fmt.Errorf("ledger write failed for invoice %s: %w", invoice.ID, err)
	}

	total, err := ledgerAmount(invoice.Total)
	if err != nil {
		return fmt.Errorf("invoice %s: %w", invoice.ID, err)
	}

	// Code-1: the whole invoice posts AR → Revenue/Deferred at the gross total.
	// The reconciler expects exactly one Code-1 per invoice summing to the total,
	// and uq_ledger_tx_reference_code enforces one row per (reference_id, code) —
	// so GST is handled as a separate reclassification below, not a 2nd Code-1.
	arID := s.arAccountID(ent, invoice.CustomerID)
	transfers := []*domain.LedgerTransaction{{
		ID: uuid.New(), DebitAccountID: arID, CreditAccountID: revenueAccountID,
		Amount: total, LedgerID: ent.LedgerID, Code: 1, ReferenceID: invoice.ID,
		Description: "Invoice " + invoice.InvoiceNumber, Timestamp: time.Now(),
	}}

	// Reclassify the collected GST out of revenue into Tax Payable — it's a
	// liability owed to the government, not revenue (ENG-159). Debit
	// Revenue/Deferred, credit Tax Payable, under a distinct code. Net effect:
	// Revenue = taxable value, Tax Payable = GST, AR = gross; trial balance holds.
	if invoice.TaxAmount > 0 {
		taxAccountID, terr := s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeTaxPayable, "Tax Payable", domain.AccountTypeLiability)
		if terr != nil {
			return fmt.Errorf("ledger write failed for invoice %s: %w", invoice.ID, terr)
		}
		taxAmt, aerr := ledgerAmount(invoice.TaxAmount)
		if aerr != nil {
			return fmt.Errorf("invoice %s: %w", invoice.ID, aerr)
		}
		transfers = append(transfers, &domain.LedgerTransaction{
			ID: uuid.New(), DebitAccountID: revenueAccountID, CreditAccountID: taxAccountID,
			Amount: taxAmt, LedgerID: ent.LedgerID, Code: domain.LedgerCodeOutputTax, ReferenceID: invoice.ID,
			Description: "GST on invoice " + invoice.InvoiceNumber, Timestamp: time.Now(),
		})
	}

	// Post both legs (AR→Revenue and, for GST, Revenue→Tax-Payable) atomically:
	// a failure after the first leg would otherwise commit gross revenue with no
	// tax reclassification. A failed write means the invoice has no ledger entry,
	// so surface it rather than losing it in a log line.
	if s.pgRepo != nil {
		if err := s.pgRepo.CreateTransactions(ctx, transfers); err != nil {
			slog.ErrorContext(ctx, "PG CreateTransactions failed", "error", err)
			return fmt.Errorf("ledger write failed for invoice %s: %w", invoice.ID, err)
		}
	}

	// Write to TB if connected
	if s.tbClient != nil {
		return s.tbClient.CreateTransfers(ctx, transfers)
	}
	return nil
}

// RecordPayment posts a payment to the ledger when an invoice is marked paid,
// with no prior non-cash settlement. See RecordPaymentWithSettled.
func (s *LedgerService) RecordPayment(ctx context.Context, invoice *domain.Invoice) error {
	return s.RecordPaymentWithSettled(ctx, invoice, 0)
}

// RecordPaymentWithSettled posts a payment to the ledger, booking the cash leg
// for the NET cash actually collected: Total − CreditApplied − TDS − alreadySettled.
//
// alreadySettled is the portion already relieved from AR by a non-cash channel
// that is NOT CreditApplied — today that is a prepaid wallet drain applied at
// invoice generation. That drain already credited AR (DR Customer-Credit / CR AR)
// and the money was booked as Cash back at wallet top-up (DR Cash / CR
// Customer-Credit); counting it again in this cash leg would double-book it as
// Cash and over-credit (drive negative) the customer's AR.
//
// Debit: Cash (Asset) — the net cash actually received
// Debit: TDS Receivable (Asset) — any portion the customer withheld at source
// Credit: Customer AR (Asset) — reduced by every leg
func (s *LedgerService) RecordPaymentWithSettled(ctx context.Context, invoice *domain.Invoice, alreadySettled int64) error {
	// Reject invalid amounts up front (a negative total is a caller bug, not a
	// zero-cash settlement) before the collected-amount short-circuit below.
	if invoice.Total < 0 || invoice.CreditApplied < 0 || invoice.TDSAmount < 0 || alreadySettled < 0 {
		return fmt.Errorf("invoice %s: invalid amounts (total=%d credit_applied=%d tds=%d already_settled=%d)",
			invoice.ID, invoice.Total, invoice.CreditApplied, invoice.TDSAmount, alreadySettled)
	}

	ent := s.resolveEntity(ctx, invoice.TenantID, invoice.EntityID)
	s.ensureEntityAR(ctx, invoice.TenantID, ent, invoice.CustomerID)
	arID := s.arAccountID(ent, invoice.CustomerID)
	var transfers []*domain.LedgerTransaction

	// Occurrence = completed settle→reverse cycles (the invoice's code-19
	// count): a re-collected returned invoice posts fresh legs instead of
	// having them swallowed by the (reference, code, occurrence) dedup, while a
	// same-cycle duplicate settle computes the same occurrence and still dedups
	// (docs/design-ledger-occurrence.md). First-time settles get 0 — unchanged.
	occurrence := uint16(0)
	if s.pgRepo != nil {
		n, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodePaymentReversal)
		if err != nil {
			return fmt.Errorf("ledger occurrence lookup failed for invoice %s: %w", invoice.ID, err)
		}
		occurrence = uint16(n)
	}

	// TDS leg: the customer withheld this portion and remits it to the
	// government against the seller's PAN. It settles AR but is recovered
	// against income tax, not from the customer — so it lands in TDS
	// Receivable, never in Cash (docs/spec_india_decisive.md P1).
	if invoice.TDSAmount > 0 {
		tdsAmount, err := ledgerAmount(invoice.TDSAmount)
		if err != nil {
			return fmt.Errorf("invoice %s: %w", invoice.ID, err)
		}
		tdsAccountID, err := s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeTDSReceivable, "TDS Receivable", domain.AccountTypeAsset)
		if err != nil {
			return fmt.Errorf("ledger write failed for TDS on invoice %s: %w", invoice.ID, err)
		}
		transfers = append(transfers, &domain.LedgerTransaction{
			ID:              uuid.New(),
			DebitAccountID:  tdsAccountID, // TDS Receivable
			CreditAccountID: arID,         // AR
			Amount:          tdsAmount,
			LedgerID:        ent.LedgerID,
			Code:            domain.LedgerCodeTDSReceivable,
			ReferenceID:     invoice.ID,
			Occurrence:      occurrence,
			Description:     "TDS deducted at source on " + invoice.InvoiceNumber,
			Timestamp:       time.Now(),
		})
	}

	// Post the CASH actually collected, not the gross Total. Account credit
	// was already relieved from AR by the credit-application posting (ENG-185),
	// and the TDS portion never arrives as cash — posting either here would
	// over-credit AR (drive it negative) and overstate Cash.
	collected := invoice.Total - invoice.CreditApplied - invoice.TDSAmount - alreadySettled
	if collected > 0 {
		amount, err := ledgerAmount(collected)
		if err != nil {
			return fmt.Errorf("invoice %s: %w", invoice.ID, err)
		}
		cashAccountID, err := s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeCash, "Cash", domain.AccountTypeAsset)
		if err != nil {
			return fmt.Errorf("ledger write failed for payment on invoice %s: %w", invoice.ID, err)
		}
		transfers = append(transfers, &domain.LedgerTransaction{
			ID:              uuid.New(),
			DebitAccountID:  cashAccountID, // Cash
			CreditAccountID: arID,          // AR
			Amount:          amount,
			LedgerID:        ent.LedgerID,
			Code:            3, // Payment
			ReferenceID:     invoice.ID,
			Occurrence:      occurrence,
			Description:     "Payment for " + invoice.InvoiceNumber,
			Timestamp:       time.Now(),
		})
	}

	if len(transfers) == 0 {
		// Fully covered by account credit — no legs to post.
		return nil
	}

	// Always write to PG; surface failures so callers can retry/reconcile.
	if s.pgRepo != nil {
		for _, transfer := range transfers {
			if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
				slog.ErrorContext(ctx, "PG CreateTransaction failed for payment", "error", err)
				return fmt.Errorf("ledger write failed for payment on invoice %s: %w", invoice.ID, err)
			}
		}
	}

	// Write to TB if connected
	if s.tbClient != nil {
		return s.tbClient.CreateTransfers(ctx, transfers)
	}
	return nil
}

// RecordPaymentReversal reverses a settled payment the bank later clawed back
// (an ACH return, Inc 3c): DR Accounts Receivable / CR Cash, so the cash is
// removed and the receivable reinstated (the invoice reopens for collection).
//
// It inverts the ACTUAL latest Code-3 cash leg — same amount, same two accounts
// swapped — rather than recomputing a figure from the invoice. That makes it
// exact by construction: a wallet-part-funded settlement (whose cash leg was
// net of the wallet drain) reverses only the net cash that was really posted,
// and a fully credit/wallet-covered invoice (no cash leg) reverses nothing.
//
// Occurrence: the reversal INHERITS the occurrence of the cash leg it inverts.
// A redelivered return in the same cycle finds the same latest cash leg,
// computes the same occurrence, and dedups on the (reference_id, code,
// occurrence) unique index; a genuine second return (after a re-collection)
// finds the re-settle leg at the next occurrence and posts its own reversal.
// (Deriving it from the code-19 count instead would be self-referential — a
// duplicate would count its predecessor and land at a higher occurrence.)
// docs/design-ledger-occurrence.md. Never fails the caller's business write
// (ADR-002): a broken posting is caught by reconciliation.
// RecordInvoiceWriteOff reverses an unpaid invoice's issuance posting when it
// is written off (marked uncollectible). Without it a write-off left AR
// carrying money that will never arrive and Deferred carrying revenue that
// will never be earned — both overstated forever (surfaced by the close pack's
// deferred tie-out). Legs mirror RecordInvoice in reverse:
//
//	DR Deferred (or Revenue, for a one-off invoice) / CR customer AR — pre-tax
//	DR Tax Payable / CR customer AR — the tax portion, when present
//
// Cycle-aware idempotent: a fresh write-off posts only when every prior one
// has been recovered (code 24), at occurrence = completed cycles; safe for
// both the manual mark-uncollectible action and the dunning scheduler's
// automatic write-off.
func (s *LedgerService) RecordInvoiceWriteOff(ctx context.Context, invoice *domain.Invoice) error {
	if s.pgRepo == nil {
		return nil
	}
	if invoice.Total <= 0 {
		return nil // nothing was ever posted
	}
	// Cycle-aware idempotency (docs/design-ledger-occurrence.md): an invoice
	// can be written off, paid after all (recovery, code 24), returned by the
	// bank, and written off AGAIN. A fresh write-off is due only when every
	// prior write-off has been recovered (counts equal); a same-cycle duplicate
	// sees counts unequal and no-ops. The pair posts at occurrence = completed
	// cycles, so legs are never silently swallowed by the (reference, code,
	// occurrence) dedup.
	nWO, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeInvoiceWriteOff)
	if err != nil {
		return fmt.Errorf("write-off lookup failed for invoice %s: %w", invoice.ID, err)
	}
	nBadDebtWO, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeBadDebtWriteOff)
	if err != nil {
		return fmt.Errorf("write-off lookup failed for invoice %s: %w", invoice.ID, err)
	}
	if nBadDebtWO > nWO {
		nWO = nBadDebtWO
	}
	nRec, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeWriteOffRecovery)
	if err != nil {
		return fmt.Errorf("write-off lookup failed for invoice %s: %w", invoice.ID, err)
	}
	nBadDebtRec, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeBadDebtRecovery)
	if err != nil {
		return fmt.Errorf("write-off lookup failed for invoice %s: %w", invoice.ID, err)
	}
	if nBadDebtRec > nRec {
		nRec = nBadDebtRec
	}
	if nWO != nRec {
		return nil // current cycle already written off (and not yet recovered)
	}
	occurrence := uint16(nWO)

	ent := s.resolveEntity(ctx, invoice.TenantID, invoice.EntityID)
	s.ensureEntityAR(ctx, invoice.TenantID, ent, invoice.CustomerID)
	arID := s.arAccountID(ent, invoice.CustomerID)

	// The still-DEFERRED portion of the write-off reverses out of Deferred
	// (subscription) or Revenue (one-off, though a one-off's revenue is already
	// recognized — see below). The RECOGNIZED portion cannot be un-deferred;
	// it is expensed as Bad Debt (#466/#477).
	var deferredAccountID uuid.UUID
	if invoice.SubscriptionID != nil {
		deferredAccountID, err = s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeDeferredRevenue, "Deferred Revenue", domain.AccountTypeLiability)
	} else {
		deferredAccountID, err = s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeRevenue, "Revenue", domain.AccountTypeRevenue)
	}
	if err != nil {
		return fmt.Errorf("write-off ledger failed for invoice %s: %w", invoice.ID, err)
	}

	preTax := invoice.Total - invoice.TaxAmount
	// Split pre-tax by what has already been recognized. Under the cash model a
	// subscription invoice being written off has no schedule → recognized 0 →
	// the whole pre-tax reverses from Deferred (byte-identical to before). Under
	// accrual, the recognized part is expensed as Bad Debt instead.
	recognized := s.recognizedForInvoice(ctx, invoice, preTax)
	deferred := preTax - recognized

	var transfers []*domain.LedgerTransaction
	if deferred > 0 {
		amt, aerr := ledgerAmount(deferred)
		if aerr != nil {
			return fmt.Errorf("invoice %s write-off: %w", invoice.ID, aerr)
		}
		transfers = append(transfers, &domain.LedgerTransaction{
			ID: uuid.New(), DebitAccountID: deferredAccountID, CreditAccountID: arID,
			Amount: amt, LedgerID: ent.LedgerID, Code: domain.LedgerCodeInvoiceWriteOff, ReferenceID: invoice.ID,
			Occurrence:  occurrence,
			Description: "Write-off (deferred portion) of invoice " + invoice.InvoiceNumber, Timestamp: time.Now(),
		})
	}
	if recognized > 0 {
		badDebtID, berr := s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeBadDebtExpense, "Bad Debt Expense", domain.AccountTypeExpense)
		if berr != nil {
			return fmt.Errorf("write-off ledger failed for invoice %s: %w", invoice.ID, berr)
		}
		amt, aerr := ledgerAmount(recognized)
		if aerr != nil {
			return fmt.Errorf("invoice %s write-off: %w", invoice.ID, aerr)
		}
		transfers = append(transfers, &domain.LedgerTransaction{
			ID: uuid.New(), DebitAccountID: badDebtID, CreditAccountID: arID,
			Amount: amt, LedgerID: ent.LedgerID, Code: domain.LedgerCodeBadDebtWriteOff, ReferenceID: invoice.ID,
			Occurrence:  occurrence,
			Description: "Write-off (bad debt on recognized revenue) of invoice " + invoice.InvoiceNumber, Timestamp: time.Now(),
		})
	}
	if invoice.TaxAmount > 0 {
		taxAccountID, terr := s.getOrCreateEntityAccount(ctx, invoice.TenantID, ent, domain.AccountCodeTaxPayable, "Tax Payable", domain.AccountTypeLiability)
		if terr != nil {
			return fmt.Errorf("write-off ledger failed for invoice %s: %w", invoice.ID, terr)
		}
		taxAmt, aerr := ledgerAmount(invoice.TaxAmount)
		if aerr != nil {
			return fmt.Errorf("invoice %s write-off: %w", invoice.ID, aerr)
		}
		transfers = append(transfers, &domain.LedgerTransaction{
			ID: uuid.New(), DebitAccountID: taxAccountID, CreditAccountID: arID,
			Amount: taxAmt, LedgerID: ent.LedgerID, Code: domain.LedgerCodeWriteOffTaxReversal, ReferenceID: invoice.ID,
			Occurrence:  occurrence,
			Description: "Tax reversal on write-off of invoice " + invoice.InvoiceNumber, Timestamp: time.Now(),
		})
	}
	if err := s.pgRepo.CreateTransactions(ctx, transfers); err != nil {
		return fmt.Errorf("write-off ledger failed for invoice %s: %w", invoice.ID, err)
	}
	// Cancel the schedule's not-yet-recognized events so the Deferred just
	// reversed out (code 22) isn't re-recognized by a stale schedule under
	// accrual. Best-effort and non-fatal: the ledger split above is already
	// committed, and a no-op under the cash model (no schedule). Skipped on a
	// repeat cycle (occurrence > 0) — its schedule was already canceled the
	// first time round.
	if s.scheduleCanceller != nil && occurrence == 0 {
		if cerr := s.scheduleCanceller.CancelPendingForInvoice(ctx, invoice.TenantID, invoice.ID); cerr != nil {
			slog.ErrorContext(ctx, "write-off: failed to cancel pending recognition events — review the schedule",
				"invoice_id", invoice.ID, "error", cerr)
		}
	}
	if s.tbClient != nil {
		return s.tbClient.CreateTransfers(ctx, transfers)
	}
	return nil
}

// RecordWriteOffRecovery re-establishes the books for a written-off invoice
// that the customer paid after all (a stale checkout link or a late bank
// transfer can still flip an uncollectible invoice to paid). It is the exact
// mirror of RecordInvoiceWriteOff:
//
//	DR customer AR / CR Deferred (or Revenue, for a one-off) — pre-tax (code 24)
//	DR customer AR / CR Tax Payable — the tax portion, when present (code 25)
//
// Only posts when an unrecovered code-22 write-off leg exists (cycle-aware,
// at occurrence = completed cycles). Must run BEFORE the payment's cash leg so code-3 settles a real
// receivable instead of driving AR negative — and so the recognition schedule
// the payment creates draws from a re-established Deferred balance.
func (s *LedgerService) RecordWriteOffRecovery(ctx context.Context, invoice *domain.Invoice) error {
	if s.pgRepo == nil {
		return nil
	}
	// Cycle-aware idempotency (docs/design-ledger-occurrence.md): a recovery
	// is due only when there is an unrecovered write-off (more code-22 legs
	// than code-24 legs). A redelivered webhook in the same cycle sees equal
	// counts and no-ops; a second write-off→pay cycle posts at occurrence 1.
	nWO, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeInvoiceWriteOff)
	if err != nil {
		return fmt.Errorf("write-off recovery lookup failed for invoice %s: %w", invoice.ID, err)
	}
	nBadDebtWO, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeBadDebtWriteOff)
	if err != nil {
		return fmt.Errorf("write-off recovery lookup failed for invoice %s: %w", invoice.ID, err)
	}
	if nBadDebtWO > nWO {
		nWO = nBadDebtWO
	}
	nRec, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeWriteOffRecovery)
	if err != nil {
		return fmt.Errorf("write-off recovery lookup failed for invoice %s: %w", invoice.ID, err)
	}
	nBadDebtRec, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeBadDebtRecovery)
	if err != nil {
		return fmt.Errorf("write-off recovery lookup failed for invoice %s: %w", invoice.ID, err)
	}
	if nBadDebtRec > nRec {
		nRec = nBadDebtRec
	}
	if nWO <= nRec {
		return nil // never written off, or the current cycle is already recovered
	}
	occurrence := uint16(nRec)

	// Recovery INVERTS the actual write-off legs of the current cycle rather
	// than recomputing a split — so it is exactly correct regardless of how the
	// write-off split recognized (code 26 → Bad Debt) vs deferred (code 22).
	// Each recovery leg swaps its source leg's debit/credit at the same amount:
	// 22→24 (re-establish Deferred), 26→27 (reverse Bad Debt Expense), 23→25
	// (re-establish Tax Payable). GetLatest returns the current cycle's leg.
	invert := func(sourceCode, recoveryCode uint16, desc string) (*domain.LedgerTransaction, error) {
		leg, gerr := s.pgRepo.GetLatestTransactionByReferenceAndCode(ctx, invoice.ID, sourceCode)
		if gerr != nil {
			return nil, gerr
		}
		if leg == nil {
			return nil, nil
		}
		return &domain.LedgerTransaction{
			ID: uuid.New(), DebitAccountID: leg.CreditAccountID, CreditAccountID: leg.DebitAccountID,
			Amount: leg.Amount, LedgerID: leg.LedgerID, Code: recoveryCode, ReferenceID: invoice.ID,
			Occurrence: occurrence, Description: desc + invoice.InvoiceNumber, Timestamp: time.Now(),
		}, nil
	}

	var transfers []*domain.LedgerTransaction
	for _, spec := range []struct {
		src, rec uint16
		desc     string
	}{
		{domain.LedgerCodeInvoiceWriteOff, domain.LedgerCodeWriteOffRecovery, "Write-off recovery (deferred) of invoice "},
		{domain.LedgerCodeBadDebtWriteOff, domain.LedgerCodeBadDebtRecovery, "Write-off recovery (bad debt reversed) of invoice "},
		{domain.LedgerCodeWriteOffTaxReversal, domain.LedgerCodeWriteOffRecoveryTax, "Tax re-established on recovery of invoice "},
	} {
		leg, ierr := invert(spec.src, spec.rec, spec.desc)
		if ierr != nil {
			return fmt.Errorf("write-off recovery lookup failed for invoice %s: %w", invoice.ID, ierr)
		}
		if leg != nil {
			transfers = append(transfers, leg)
		}
	}
	if len(transfers) == 0 {
		return nil // nothing to recover
	}
	if err := s.pgRepo.CreateTransactions(ctx, transfers); err != nil {
		return fmt.Errorf("write-off recovery failed for invoice %s: %w", invoice.ID, err)
	}
	if s.tbClient != nil {
		return s.tbClient.CreateTransfers(ctx, transfers)
	}
	return nil
}

func (s *LedgerService) RecordPaymentReversal(ctx context.Context, invoice *domain.Invoice) error {
	if s.pgRepo == nil {
		return nil // no PG ledger — nothing to invert or post
	}

	cashLeg, err := s.pgRepo.GetLatestTransactionByReferenceAndCode(ctx, invoice.ID, 3)
	if err != nil {
		return fmt.Errorf("ledger reversal lookup failed for invoice %s: %w", invoice.ID, err)
	}
	if cashLeg == nil {
		// No cash was ever collected (fully covered by account credit and/or a
		// wallet drain) — there is nothing to claw back.
		return nil
	}

	// Reversals invert the cash leg only. TDS is never cash (it is withheld by
	// the customer), and the TDS+reversal combination is unreachable today
	// (reversals are US-ACH/USD; TDS is India/INR) — warn if that assumption
	// ever breaks so the books can be reviewed (design non-goal).
	if n, err := s.pgRepo.CountTransactionsByReferenceAndCode(ctx, invoice.ID, domain.LedgerCodeTDSReceivable); err == nil && n > 0 {
		slog.WarnContext(ctx, "payment reversal on a TDS invoice — TDS legs are not reversed; review the books",
			"invoice_id", invoice.ID, "tds_legs", n)
	}

	transfer := &domain.LedgerTransaction{
		ID:              uuid.New(),
		DebitAccountID:  cashLeg.CreditAccountID, // Accounts Receivable — reinstated
		CreditAccountID: cashLeg.DebitAccountID,  // Cash — removed
		Amount:          cashLeg.Amount,
		LedgerID:        cashLeg.LedgerID,
		Code:            domain.LedgerCodePaymentReversal,
		ReferenceID:     invoice.ID,
		Occurrence:      cashLeg.Occurrence, // inherit the leg being inverted
		Description:     "ACH return / payment reversal for " + invoice.InvoiceNumber,
		Timestamp:       time.Now(),
	}
	if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
		return fmt.Errorf("ledger reversal write failed for invoice %s: %w", invoice.ID, err)
	}
	if s.tbClient != nil {
		return s.tbClient.CreateTransfers(ctx, []*domain.LedgerTransaction{transfer})
	}
	return nil
}

// LatestSettledCashAmount returns the amount of the most recent cash payment
// (code 3) posted for the invoice, or 0 if none exists (fully covered by
// wallet/credit). The reversal path uses it to reconstruct how much of a
// fully-paid invoice was settled by NON-cash means (a wallet drain, account
// credit, TDS): non-cash = Total − CreditApplied − TDSAmount − thisCashAmount.
// That non-cash portion was never clawed back by an ACH/card return, so it must
// stay recorded as paid when the invoice is reopened.
func (s *LedgerService) LatestSettledCashAmount(ctx context.Context, invoiceID uuid.UUID) (int64, error) {
	if s.pgRepo == nil {
		return 0, nil
	}
	cashLeg, err := s.pgRepo.GetLatestTransactionByReferenceAndCode(ctx, invoiceID, 3)
	if err != nil {
		return 0, err
	}
	if cashLeg == nil {
		return 0, nil
	}
	// Ledger amounts are stored as uint64 minor units; a cash leg is always a
	// positive, in-range money value, so the conversion is safe.
	return int64(cashLeg.Amount), nil
}

// RecordRefund posts a refund to the ledger.
// Debit: Refunds (Expense)
// Credit: Cash (Asset)
func (s *LedgerService) RecordRefund(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) error {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return fmt.Errorf("refund %s: %w", creditNoteID, err)
	}
	txID := uuid.New()
	ent := s.resolveEntity(ctx, tenantID, entityID)

	refundsAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeRefunds, "Refunds", domain.AccountTypeExpense)
	if err != nil {
		return fmt.Errorf("ledger write failed for refund on credit note %s: %w", creditNoteID, err)
	}
	cashAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCash, "Cash", domain.AccountTypeAsset)
	if err != nil {
		return fmt.Errorf("ledger write failed for refund on credit note %s: %w", creditNoteID, err)
	}

	transfer := &domain.LedgerTransaction{
		ID:              txID,
		DebitAccountID:  refundsAccountID,
		CreditAccountID: cashAccountID,
		Amount:          amt,
		LedgerID:        ent.LedgerID,
		Code:            4, // Refund
		ReferenceID:     creditNoteID,
		Description:     description,
		Timestamp:       time.Now(),
	}

	// Always write to PG; surface failures so callers can retry/reconcile.
	if s.pgRepo != nil {
		if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
			slog.ErrorContext(ctx, "PG CreateTransaction failed for refund", "error", err)
			return fmt.Errorf("ledger write failed for refund on credit note %s: %w", creditNoteID, err)
		}
	}

	// Write to TB if connected
	if s.tbClient != nil {
		return s.tbClient.CreateTransfers(ctx, []*domain.LedgerTransaction{transfer})
	}
	return nil
}

// RecordDeferredRefundReversal reverses still-deferred revenue when a refund is
// issued against a subscription invoice mid-period (ENG-147).
//
//	Debit:  Deferred Revenue (Liability)  — drain the unearned portion
//	Credit: Refunds (Expense)             — offset the DR Refunds/CR Cash refund
//
// so refunding money the customer never earned is not booked as a P&L expense
// and Deferred is not left overstated. referenceID is the credit note id; the
// distinct code (5) keeps this off the code-4 cash-refund idempotency key, so
// the two postings for one credit note never dedupe against each other.
func (s *LedgerService) RecordDeferredRefundReversal(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("deferred reversal %s: %w", creditNoteID, err)
	}
	txID := uuid.New()
	ent := s.resolveEntity(ctx, tenantID, entityID)

	deferredAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeDeferredRevenue, "Deferred Revenue", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	refundsAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeRefunds, "Refunds", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}

	transfer := &domain.LedgerTransaction{
		ID:              txID,
		DebitAccountID:  deferredAccountID,
		CreditAccountID: refundsAccountID,
		Amount:          amt,
		LedgerID:        ent.LedgerID,
		Code:            5, // Deferred-revenue reversal (distinct from code 4 cash refund)
		ReferenceID:     creditNoteID,
		Description:     description,
		Timestamp:       time.Now(),
	}

	if s.pgRepo != nil {
		if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
			slog.ErrorContext(ctx, "PG CreateTransaction failed for deferred reversal", "error", err)
			return uuid.Nil, fmt.Errorf("ledger write failed for deferred reversal on credit note %s: %w", creditNoteID, err)
		}
	}
	if s.tbClient != nil {
		if err := s.tbClient.CreateTransfers(ctx, []*domain.LedgerTransaction{transfer}); err != nil {
			return uuid.Nil, err
		}
	}
	return txID, nil
}

// RecordRefundTaxReversal reverses the GST portion of a refund out of Tax
// Payable (ENG-191b):
//
//	Debit:  Tax Payable (Liability) — we no longer owe the government this GST,
//	        because it was returned to the customer with the refund
//	Credit: Refunds (Expense)       — the tax portion is not our expense; it
//	        offsets the gross DR Refunds booked by RecordRefund
//
// This mirrors the invoice-time DR Revenue/Deferred → CR Tax Payable posting in
// reverse. taxAmount is the tax slice of the refund (proportional to the
// invoice's tax rate — see refundTaxPortion). referenceID is the credit note id;
// the distinct code keeps it idempotent and off the code-4/5 keys.
func (s *LedgerService) RecordRefundTaxReversal(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, taxAmount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(taxAmount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("refund tax reversal %s: %w", creditNoteID, err)
	}
	txID := uuid.New()
	ent := s.resolveEntity(ctx, tenantID, entityID)

	taxAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeTaxPayable, "Tax Payable", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	refundsAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeRefunds, "Refunds", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}

	transfer := &domain.LedgerTransaction{
		ID:              txID,
		DebitAccountID:  taxAccountID,
		CreditAccountID: refundsAccountID,
		Amount:          amt,
		LedgerID:        ent.LedgerID,
		Code:            domain.LedgerCodeRefundTaxReversal,
		ReferenceID:     creditNoteID,
		Description:     description,
		Timestamp:       time.Now(),
	}

	if s.pgRepo != nil {
		if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
			slog.ErrorContext(ctx, "PG CreateTransaction failed for refund tax reversal", "error", err)
			return uuid.Nil, fmt.Errorf("ledger write failed for refund tax reversal on credit note %s: %w", creditNoteID, err)
		}
	}
	if s.tbClient != nil {
		if err := s.tbClient.CreateTransfers(ctx, []*domain.LedgerTransaction{transfer}); err != nil {
			return uuid.Nil, err
		}
	}
	return txID, nil
}

// RecordDowngradeTaxReversal reverses the GST portion of a mid-period downgrade
// credit out of Tax Payable into the customer's account credit (ENG-191c):
//
//	Debit:  Tax Payable (Liability)    — the output GST on the reduced supply is
//	        no longer owed to the government
//	Credit: Customer Credit (Liability) — that tax is credited to the customer
//	        alongside the net (RecordDowngradeCredit posts the net portion), so
//	        the total account credit is the gross the customer originally paid
//
// Pairs with RecordDowngradeCredit (which posts DR Deferred / CR Customer Credit
// for the NET). Splitting the credit this way keeps Deferred draining only the
// net it holds (post-ENG-191) instead of going negative by the tax.
func (s *LedgerService) RecordDowngradeTaxReversal(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, taxAmount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(taxAmount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("downgrade tax reversal %s: %w", creditNoteID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	taxAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeTaxPayable, "Tax Payable", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, taxAccountID, creditAccountID, amt, domain.LedgerCodeDowngradeTaxReversal, creditNoteID, description)
}

// RecordDowngradeCredit books the deferred revenue freed by a mid-period plan
// downgrade as an account-credit liability (ENG-154).
//
//	Debit:  Deferred Revenue (Liability) — the over-deferred portion is no
//	        longer revenue we will earn from this subscription
//	Credit: Customer Credit (Liability)  — it is now credit we owe the customer
//
// referenceID is the downgrade credit note id; code 6 keeps it idempotent and
// attributable per (reference_id, code).
func (s *LedgerService) RecordDowngradeCredit(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("downgrade credit %s: %w", creditNoteID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	deferredAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeDeferredRevenue, "Deferred Revenue", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, deferredAccountID, creditAccountID, amt, domain.LedgerCodeDowngradeCredit, creditNoteID, description)
}

// RecordDowngradeRevenueReversal books the portion of a downgrade credit that
// corresponds to revenue ALREADY recognized (recognition ran ahead of the
// proration boundary, so Deferred no longer holds the full net credit). It
// reverses that portion out of Recognized Revenue rather than Deferred, so the
// Deferred liability is never debited below what its recognition schedule still
// holds — which would drive it wrong-sign (ENG-191d):
//
//	Debit:  Recognized Revenue (Income) — claw back the recognized-but-now-credited service
//	Credit: Customer Credit (Liability) — the credit we now owe the customer
//
// It pairs with RecordDowngradeCredit (DR Deferred, the still-unrecognized part);
// together the two debits sum to the net credit and the customer is credited the
// full net regardless of how much had already been recognized.
func (s *LedgerService) RecordDowngradeRevenueReversal(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("downgrade revenue reversal %s: %w", creditNoteID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	recognizedAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeRecognizedRevenue, "Recognized Revenue", domain.AccountTypeRevenue)
	if err != nil {
		return uuid.Nil, err
	}
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, recognizedAccountID, creditAccountID, amt, domain.LedgerCodeDowngradeRevenueReversal, creditNoteID, description)
}

// RecordAdjustmentCreditIssued books a manually-issued adjustment credit note as
// an account-credit liability (ENG-154).
//
//	Debit:  Credits & Adjustments (Expense) — the cost of the credit given
//	Credit: Customer Credit (Liability)     — the credit we now owe the customer
//
// This gives the later application (DR Customer-Credit / CR AR) an origin to draw
// down, keeping the ledger balanced regardless of where the credit came from.
// Downgrade credits are booked separately (DR Deferred) and don't pass here.
func (s *LedgerService) RecordAdjustmentCreditIssued(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("adjustment credit %s: %w", creditNoteID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	expenseAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCreditsIssued, "Credits & Adjustments", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, expenseAccountID, creditAccountID, amt, 8, creditNoteID, description)
}

// RecordCreditApplication books the settlement of an invoice by account credit
// when an adjustment credit note is applied at billing time (ENG-153/154).
//
//	Debit:  Customer Credit (Liability) — draw down the credit we owed
//	Credit: Customer AR (Asset)         — the customer owes that much less
//
// referenceID is the invoice the credit settled; code 7 posts once per invoice.
func (s *LedgerService) RecordCreditApplication(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, customerID uuid.UUID, referenceID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("credit application %s: %w", referenceID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	s.ensureEntityAR(ctx, tenantID, ent, customerID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	// AR is a per-(entity,customer) sub-ledger; the primary entity keeps using
	// the customer id directly so its books stay byte-identical.
	return s.postEntityTransfer(ctx, ent, creditAccountID, s.arAccountID(ent, customerID), amt, domain.LedgerCodeCreditApplication, referenceID, description)
}

// RecordWalletTopUp books money received into a prepaid wallet (B1):
//
//	Debit:  Cash (Asset)                — money in
//	Credit: Customer Credit (Liability) — stored value owed to the customer
//
// referenceID is the wallet transaction. Promotional (unpaid) top-ups must
// use RecordAdjustmentCreditIssued instead — no cash moved.
func (s *LedgerService) RecordWalletTopUp(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, walletTxID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet top-up %s: %w", walletTxID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	cashAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCash, "Cash", domain.AccountTypeAsset)
	if err != nil {
		return uuid.Nil, err
	}
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, cashAccountID, creditAccountID, amt, domain.LedgerCodeWalletTopUp, walletTxID, description)
}

// RecordWalletDrain books wallet balance settling an invoice (B1):
//
//	Debit:  Customer Credit (Liability) — stored value consumed
//	Credit: Customer AR (Asset)         — the customer owes that much less
//
// referenceID is the settled invoice.
func (s *LedgerService) RecordWalletDrain(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, customerID, invoiceID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet drain %s: %w", invoiceID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	s.ensureEntityAR(ctx, tenantID, ent, customerID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	// AR is a per-(entity,customer) sub-ledger; the primary entity keeps using
	// the customer id directly so its books stay byte-identical.
	return s.postEntityTransfer(ctx, ent, creditAccountID, s.arAccountID(ent, customerID), amt, domain.LedgerCodeWalletDrain, invoiceID, description)
}

// RecordWalletRefund books a wallet's paid balance returned to the customer on
// closure — the mirror of a paid top-up:
//
//	Debit:  Customer Credit (Liability) — the stored value we owed is discharged
//	Credit: Cash (Asset)                — money paid back out
//
// referenceID is the closing wallet transaction.
func (s *LedgerService) RecordWalletRefund(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, walletTxID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet refund %s: %w", walletTxID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	cashAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCash, "Cash", domain.AccountTypeAsset)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, creditAccountID, cashAccountID, amt, domain.LedgerCodeWalletRefund, walletTxID, description)
}

// RecordWalletForfeit books a wallet's promotional balance forfeited on closure
// (promotional credit is non-refundable):
//
//	Debit:  Customer Credit (Liability)      — the stored-value liability is discharged
//	Credit: Credits & Adjustments (Expense)  — reverses the original grant expense
//
// referenceID is the closing wallet transaction.
func (s *LedgerService) RecordWalletForfeit(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, walletTxID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet forfeit %s: %w", walletTxID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	expenseAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCreditsIssued, "Credits & Adjustments", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, creditAccountID, expenseAccountID, amt, domain.LedgerCodeWalletForfeit, walletTxID, description)
}

// RecordWalletExpiry books a wallet's promotional balance written off when it
// lapses (the expiry sweep), discharging the stored-value liability:
//
//	Debit:  Customer Credit (Liability)      — the liability we no longer owe
//	Credit: Credits & Adjustments (Expense)  — reverses the original grant expense
//
// Without this, expired promo credit shrinks the wallet but leaves Customer
// Credit overstated in the GL. referenceID is the expiry wallet transaction.
func (s *LedgerService) RecordWalletExpiry(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, walletTxID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("wallet expiry %s: %w", walletTxID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	expenseAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCreditsIssued, "Credits & Adjustments", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, creditAccountID, expenseAccountID, amt, domain.LedgerCodeWalletExpiry, walletTxID, description)
}

// RecordCreditExpiry writes off an account credit note whose dated balance has
// lapsed (ledger-backed credits inc 2), discharging the Customer-Credit liability:
//
//	Debit:  Customer Credit (Liability)      — the liability we no longer owe
//	Credit: Credits & Adjustments (Expense)  — reverses the original issuance
//
// referenceID is the credit note id, which makes the posting idempotent per
// (reference_id, code) — a note expires once, so a replay never double-posts.
func (s *LedgerService) RecordCreditExpiry(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("credit expiry %s: %w", creditNoteID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	expenseAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCreditsIssued, "Credits & Adjustments", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, creditAccountID, expenseAccountID, amt, domain.LedgerCodeCreditExpiry, creditNoteID, description)
}

// RecordCreditVoid reverses the unspent balance of an adjustment credit note
// that an operator voided: DR Customer Credit / CR Credits & Adjustments — the
// same legs as an expiry write-off, discharging the liability, but under a
// distinct code (20) so a manual void is auditable apart from an automatic
// lapse. Idempotent per (credit_note_id, code).
func (s *LedgerService) RecordCreditVoid(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, creditNoteID uuid.UUID, amount int64, description string) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, fmt.Errorf("credit void %s: %w", creditNoteID, err)
	}
	ent := s.resolveEntity(ctx, tenantID, entityID)
	creditAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCustomerCredit, "Customer Credit", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	expenseAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeCreditsIssued, "Credits & Adjustments", domain.AccountTypeExpense)
	if err != nil {
		return uuid.Nil, err
	}
	return s.postEntityTransfer(ctx, ent, creditAccountID, expenseAccountID, amt, domain.LedgerCodeCreditVoid, creditNoteID, description)
}

// postEntityTransfer writes a single ledger transfer (PG always; TigerBeetle
// when connected) on a specific entity's ledger, surfacing PG failures for
// retry/reconciliation. For the primary entity (LedgerID 1) the postings are
// byte-identical to the pre-multi-entity behavior, so single-entity tenants
// and the invariant harness are unaffected.
func (s *LedgerService) postEntityTransfer(ctx context.Context, ent ledgerEntity, debitAccountID, creditAccountID uuid.UUID, amount uint64, code uint16, referenceID uuid.UUID, description string) (uuid.UUID, error) {
	txID := uuid.New()
	transfer := &domain.LedgerTransaction{
		ID:              txID,
		DebitAccountID:  debitAccountID,
		CreditAccountID: creditAccountID,
		Amount:          amount,
		LedgerID:        ent.LedgerID,
		Code:            code,
		ReferenceID:     referenceID,
		Description:     description,
		Timestamp:       time.Now(),
	}
	if s.pgRepo != nil {
		if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
			slog.ErrorContext(ctx, "PG CreateTransaction failed", "code", code, "reference_id", referenceID, "error", err)
			return uuid.Nil, fmt.Errorf("ledger write failed (code %d, ref %s): %w", code, referenceID, err)
		}
	}
	if s.tbClient != nil {
		if err := s.tbClient.CreateTransfers(ctx, []*domain.LedgerTransaction{transfer}); err != nil {
			return uuid.Nil, err
		}
	}
	return txID, nil
}

// ListAccounts returns all ledger accounts for a tenant.
func (s *LedgerService) ListAccounts(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.LedgerAccount, error) {
	if s.pgRepo != nil {
		return s.pgRepo.GetAccountsByTenant(ctx, tenantID, limit, offset)
	}
	return nil, nil
}

// RecordRecognition moves funds from Deferred Revenue (Liability) to Recognized
// Revenue (Income) for a single recognition event. referenceID is the event's
// id, which makes the posting attributable in reconciliation and idempotent (the
// ENG-142 unique index on (reference_id, code) means a replayed event never
// double-posts).
func (s *LedgerService) RecordRecognition(ctx context.Context, tenantID uuid.UUID, entityID *uuid.UUID, amount int64, referenceID uuid.UUID) (uuid.UUID, error) {
	amt, err := ledgerAmount(amount)
	if err != nil {
		return uuid.Nil, err
	}
	txID := uuid.New()

	// Multi-Entity Books: recognition must drain the SAME entity's Deferred that
	// RecordInvoice credited at invoice time. A nil entityID resolves to the
	// primary entity, so single-entity tenants are byte-identical.
	ent := s.resolveEntity(ctx, tenantID, entityID)
	deferredAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeDeferredRevenue, "Deferred Revenue", domain.AccountTypeLiability)
	if err != nil {
		return uuid.Nil, err
	}
	recognizedAccountID, err := s.getOrCreateEntityAccount(ctx, tenantID, ent, domain.AccountCodeRecognizedRevenue, "Recognized Revenue", domain.AccountTypeRevenue)
	if err != nil {
		return uuid.Nil, err
	}

	transfer := &domain.LedgerTransaction{
		ID:              txID,
		DebitAccountID:  deferredAccountID,
		CreditAccountID: recognizedAccountID,
		Amount:          amt,
		LedgerID:        ent.LedgerID,
		Code:            2, // Revenue Recognition
		ReferenceID:     referenceID,
		Description:     "Revenue recognition",
		Timestamp:       time.Now(),
	}

	// Always write to PG; surface failures so callers can retry/reconcile.
	if s.pgRepo != nil {
		if err := s.pgRepo.CreateTransaction(ctx, transfer); err != nil {
			slog.ErrorContext(ctx, "PG CreateTransaction failed", "error", err)
			return uuid.Nil, fmt.Errorf("ledger write failed for revenue recognition: %w", err)
		}
	}

	// Write to TB if connected
	if s.tbClient != nil {
		if err := s.tbClient.CreateTransfers(ctx, []*domain.LedgerTransaction{transfer}); err != nil {
			return uuid.Nil, err
		}
	}
	return txID, nil
}

// GetEntries fetches ledger entries (transfers) for a given account.
// Prefers PG as source of truth; falls back to TB if PG is unavailable.
// GetEntries pages an account's postings. code=0 means every posting type.
// GetJournalEntriesByReference returns every posting referencing one source
// object (an invoice id), with account names — the per-invoice journal drill.
// PG-only (the read joins account names); nil pgRepo returns an empty journal.
func (s *LedgerService) GetJournalEntriesByReference(ctx context.Context, tenantID, referenceID uuid.UUID) ([]domain.GeneralLedgerRow, error) {
	if s.pgRepo == nil {
		return []domain.GeneralLedgerRow{}, nil
	}
	return s.pgRepo.GetJournalEntriesByReference(ctx, tenantID, referenceID)
}

// GetTransactionByID returns one posted transaction (a single journal entry) by
// its id, tenant-scoped. Postgres is the authority; nil when absent. Read-only.
func (s *LedgerService) GetTransactionByID(ctx context.Context, tenantID, txID uuid.UUID) (*domain.GeneralLedgerRow, error) {
	if s.pgRepo == nil {
		return nil, nil
	}
	return s.pgRepo.GetTransactionByID(ctx, tenantID, txID)
}

func (s *LedgerService) GetEntries(ctx context.Context, tenantID uuid.UUID, accountID uuid.UUID, code uint16, limit, offset int) ([]*domain.LedgerTransaction, error) {
	// PG is the authority when configured. A PG error is returned, NOT masked
	// by the TigerBeetle fallback below: TB's GetAccountTransfers is keyed by
	// account id alone (no tenant scoping), so falling back on error would let
	// a transient DB outage serve another tenant's transfers to a caller who
	// guessed an account UUID. The TB path is only for deployments with no PG
	// ledger at all.
	if s.pgRepo != nil {
		return s.pgRepo.GetTransactionsByAccount(ctx, tenantID, accountID, code, limit, offset)
	}

	// Fallback to TB
	if s.tbClient != nil {
		transfers, err := s.tbClient.GetAccountTransfers(ctx, accountID)
		if err != nil {
			return nil, err
		}

		var entries []*domain.LedgerTransaction
		for _, tx := range transfers {
			bi := tx.Amount.BigInt()
			entries = append(entries, &domain.LedgerTransaction{
				ID:              uuid.MustParse(tx.ID.String()),
				DebitAccountID:  uuid.MustParse(tx.DebitAccountID.String()),
				CreditAccountID: uuid.MustParse(tx.CreditAccountID.String()),
				Amount:          (&bi).Uint64(),
				LedgerID:        tx.Ledger,
				Code:            tx.Code,
			})
		}
		return entries, nil
	}

	return nil, nil
}
