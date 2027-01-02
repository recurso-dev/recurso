package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/recurso-dev/recurso/internal/core/domain"
)

type CreditNoteRepository struct {
	db *sqlx.DB
}

func NewCreditNoteRepository(db *sqlx.DB) *CreditNoteRepository {
	return &CreditNoteRepository{db: db}
}

// CreateRefundWithinLimit atomically enforces the over-refund limit and inserts
// the refund credit note in one transaction, serialized on the invoice row.
// Returns within=false (and inserts nothing) when the requested refund plus the
// invoice's already-active refunds would exceed what was paid.
//
// Why the lock: the plain SumActiveRefundsForInvoice + Create sequence is a
// read-then-write race — two concurrent refund requests for the same invoice
// both read a stale "already refunded" total, both pass the guard, both insert a
// pending note, and each then issues a gateway refund (double-issue). The
// SELECT ... FOR UPDATE on the invoice makes the second request block until the
// first commits, then observe its pending note in the sum and be rejected. The
// caller runs the external gateway refund AFTER this returns, so no network call
// happens inside the lock.
func (r *CreditNoteRepository) CreateRefundWithinLimit(ctx context.Context, cn *domain.CreditNote, invoiceID uuid.UUID, amountPaid int64) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin refund tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	// Serialize concurrent refunds for this invoice.
	var lockedID uuid.UUID
	if err := tx.GetContext(ctx, &lockedID,
		`SELECT id FROM invoices WHERE id = $1 FOR UPDATE`, invoiceID); err != nil {
		return false, fmt.Errorf("lock invoice %s for refund: %w", invoiceID, err)
	}

	// Sum active (non-void, non-rejected) refunds under the lock — includes any
	// pending_approval note a concurrent request committed before us. Mirrors
	// SumActiveRefundsForInvoice.
	var already int64
	if err := tx.GetContext(ctx, &already, `
		SELECT COALESCE(SUM(amount), 0) FROM credit_notes
		WHERE invoice_id = $1 AND type = $2 AND status NOT IN ($3, $4)
		  AND (status = $5 OR refund_status IN ($6, $7, $8))`,
		invoiceID, domain.CreditNoteTypeRefund,
		domain.CreditNoteStatusVoid, domain.CreditNoteStatusRejected,
		domain.CreditNoteStatusPending,
		domain.RefundStatusPending, domain.RefundStatusProcessed, domain.RefundStatusManualRequired,
	); err != nil {
		return false, fmt.Errorf("sum active refunds: %w", err)
	}
	if cn.Amount+already > amountPaid {
		return false, nil // over-refund; nothing inserted
	}

	// Insert within the same tx. Reuse the named binding from Create so the
	// column set can't drift.
	insert := `
		INSERT INTO credit_notes (
			tenant_id, customer_id, invoice_id, entity_id, reference, amount, balance,
			currency, status, created_by, reason, type, refund_status, refund_id,
			refund_message, expires_at, created_at, updated_at,
			subtotal, tax_amount, igst_amount, cgst_amount, sgst_amount, tax_type, hsn_code
		) VALUES (
			:tenant_id, :customer_id, :invoice_id, :entity_id, :reference, :amount, :balance,
			:currency, :status, :created_by, :reason, :type, :refund_status, :refund_id,
			:refund_message, :expires_at, :created_at, :updated_at,
			:subtotal, :tax_amount, :igst_amount, :cgst_amount, :sgst_amount, :tax_type, :hsn_code
		) RETURNING id`
	q, args, err := sqlx.Named(insert, cn)
	if err != nil {
		return false, fmt.Errorf("bind refund insert: %w", err)
	}
	q = tx.Rebind(q)
	if err := tx.QueryRowxContext(ctx, q, args...).Scan(&cn.ID); err != nil {
		return false, fmt.Errorf("insert refund credit note: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit refund tx: %w", err)
	}
	return true, nil
}

func (r *CreditNoteRepository) Create(ctx context.Context, creditNote *domain.CreditNote) error {
	query := `
		INSERT INTO credit_notes (
			tenant_id, customer_id, invoice_id, entity_id, reference, amount, balance,
			currency, status, created_by, reason, type, refund_status, refund_id,
			refund_message, expires_at, created_at, updated_at,
			subtotal, tax_amount, igst_amount, cgst_amount, sgst_amount, tax_type, hsn_code
		) VALUES (
			:tenant_id, :customer_id, :invoice_id, :entity_id, :reference, :amount, :balance,
			:currency, :status, :created_by, :reason, :type, :refund_status, :refund_id,
			:refund_message, :expires_at, :created_at, :updated_at,
			:subtotal, :tax_amount, :igst_amount, :cgst_amount, :sgst_amount, :tax_type, :hsn_code
		) RETURNING id`

	rows, err := r.db.NamedQueryContext(ctx, query, creditNote)
	if err != nil {
		return fmt.Errorf("failed to create credit note: %w", err)
	}
	defer func() { _ = rows.Close() }()

	if rows.Next() {
		return rows.Scan(&creditNote.ID)
	}
	return fmt.Errorf("failed to return id from create credit note")
}

// CreateWithTx inserts a credit note on an existing transaction so it commits
// atomically with a sibling write — e.g. the plan flip on a downgrade, so a
// failed flip can't leave a spendable credit without the downgrade (PHASE2 #1).
func (r *CreditNoteRepository) CreateWithTx(ctx context.Context, tx *sql.Tx, cn *domain.CreditNote) error {
	query := `
		INSERT INTO credit_notes (
			tenant_id, customer_id, invoice_id, entity_id, reference, amount, balance,
			currency, status, created_by, reason, type, refund_status, refund_id,
			refund_message, expires_at, created_at, updated_at,
			subtotal, tax_amount, igst_amount, cgst_amount, sgst_amount, tax_type, hsn_code
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25)
		RETURNING id`
	return tx.QueryRowContext(ctx, query,
		cn.TenantID, cn.CustomerID, cn.InvoiceID, cn.EntityID, cn.Reference, cn.Amount, cn.Balance,
		cn.Currency, cn.Status, cn.CreatedBy, cn.Reason, cn.Type, cn.RefundStatus, cn.RefundID,
		cn.RefundMessage, cn.ExpiresAt, cn.CreatedAt, cn.UpdatedAt,
		cn.Subtotal, cn.TaxAmount, cn.IGSTAmount, cn.CGSTAmount, cn.SGSTAmount, cn.TaxType, cn.HSNCode,
	).Scan(&cn.ID)
}

// UpdateRefund persists the outcome of a gateway refund attempt on a
// refund-type credit note.
func (r *CreditNoteRepository) UpdateRefund(ctx context.Context, id uuid.UUID, status domain.CreditNoteRefundStatus, refundID *string, message string) error {
	query := `
		UPDATE credit_notes
		SET refund_status = $1, refund_id = $2, refund_message = $3, updated_at = NOW()
		WHERE id = $4`

	res, err := r.db.ExecContext(ctx, query, status, refundID, message, id)
	if err != nil {
		return fmt.Errorf("failed to update credit note refund state: %w", err)
	}
	if rows, err := res.RowsAffected(); err == nil && rows == 0 {
		return fmt.Errorf("credit note %s not found", id)
	}
	return nil
}

// SumActiveRefundsForInvoice returns the total amount of refund-type credit
// notes already issued against an invoice (excluding voided notes and failed
// refunds). Used for the over-refund guard.
func (r *CreditNoteRepository) SumActiveRefundsForInvoice(ctx context.Context, invoiceID uuid.UUID) (int64, error) {
	query := `
		SELECT COALESCE(SUM(amount), 0)
		FROM credit_notes
		WHERE invoice_id = $1
		  AND type = $2
		  AND status NOT IN ($3, $4)
		  AND (status = $5 OR refund_status IN ($6, $7, $8))`

	var total int64
	err := r.db.GetContext(ctx, &total, query,
		invoiceID,
		domain.CreditNoteTypeRefund,
		domain.CreditNoteStatusVoid,
		domain.CreditNoteStatusRejected,
		domain.CreditNoteStatusPending,
		domain.RefundStatusPending, domain.RefundStatusProcessed, domain.RefundStatusManualRequired,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to sum refunds for invoice: %w", err)
	}
	return total, nil
}

// SumApplicableAdjustments returns the total spendable balance of a customer's
// open adjustment credit notes in the given currency (ENG-153). Read-only
// preview used to reduce a gateway charge before the invoice exists; the actual
// application (ApplyAdjustmentCredits) re-reads under a row lock.
func (r *CreditNoteRepository) SumApplicableAdjustments(ctx context.Context, tenantID, customerID uuid.UUID, entityID *uuid.UUID, currency string) (int64, error) {
	var total int64
	// entityID scopes the credit to its issuing entity (Multi-Entity Books): a
	// credit is spendable only on that entity's invoices. IS NOT DISTINCT FROM
	// matches NULL=NULL, so the primary entity (NULL) sums its own NULL credits
	// — byte-identical to the pre-entity behavior for single-entity tenants.
	err := r.db.GetContext(ctx, &total, `
		SELECT COALESCE(SUM(balance), 0)
		FROM credit_notes
		WHERE tenant_id = $1 AND customer_id = $2 AND currency = $3
		  AND entity_id IS NOT DISTINCT FROM $4
		  AND type = $5 AND status = $6 AND balance > 0`,
		tenantID, customerID, currency, entityID, domain.CreditNoteTypeAdjustment, domain.CreditNoteStatusIssued)
	if err != nil {
		return 0, fmt.Errorf("failed to sum applicable adjustment credits: %w", err)
	}
	return total, nil
}

// ApplyAdjustmentCredits applies a customer's open adjustment credit notes to an
// already-persisted invoice, up to invoiceTotal (ENG-153). It runs in one
// transaction: credit notes are locked oldest-first (FIFO), each is drawn down
// (balance decremented, flipped to 'used' at zero), an audit row is written to
// credit_note_applications, and the invoice's credit_applied is set (marking it
// paid when fully covered). Returns the total applied. The FOR UPDATE lock makes
// concurrent invoices for the same customer safe from double-spend.
func (r *CreditNoteRepository) ApplyAdjustmentCredits(ctx context.Context, tenantID, customerID uuid.UUID, entityID *uuid.UUID, currency string, invoiceID uuid.UUID, invoiceTotal int64) (int64, error) {
	if invoiceTotal <= 0 {
		return 0, nil
	}
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin credit-application tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after commit

	// Lock the target invoice and verify it is still unsettled before drawing
	// down any customer credit notes, so a paid/void/uncollectible invoice can
	// never consume spendable credits or be mutated.
	var invStatus string
	if err := tx.GetContext(ctx, &invStatus,
		`SELECT status FROM invoices WHERE id = $1 AND tenant_id = $2 FOR UPDATE`,
		invoiceID, tenantID); err != nil {
		return 0, fmt.Errorf("lock invoice %s for credit application: %w", invoiceID, err)
	}
	if invStatus != string(domain.InvoiceStatusDraft) && invStatus != string(domain.InvoiceStatusOpen) && invStatus != string(domain.InvoiceStatusPastDue) {
		return 0, nil
	}

	type applicable struct {
		ID      uuid.UUID `db:"id"`
		Balance int64     `db:"balance"`
	}
	var notes []applicable
	if err := tx.SelectContext(ctx, &notes, `
		SELECT id, balance FROM credit_notes
		WHERE tenant_id = $1 AND customer_id = $2 AND currency = $3
		  AND entity_id IS NOT DISTINCT FROM $4
		  AND type = $5 AND status = $6 AND balance > 0
		ORDER BY created_at ASC, id ASC
		FOR UPDATE`,
		tenantID, customerID, currency, entityID, domain.CreditNoteTypeAdjustment, domain.CreditNoteStatusIssued); err != nil {
		return 0, fmt.Errorf("lock applicable credit notes: %w", err)
	}

	var applied int64
	remaining := invoiceTotal
	for _, n := range notes {
		if remaining <= 0 {
			break
		}
		take := n.Balance
		if take > remaining {
			take = remaining
		}
		newBalance := n.Balance - take
		newStatus := domain.CreditNoteStatusIssued
		if newBalance == 0 {
			newStatus = domain.CreditNoteStatusUsed
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE credit_notes SET balance = $1, status = $2, updated_at = NOW() WHERE id = $3`,
			newBalance, newStatus, n.ID); err != nil {
			return 0, fmt.Errorf("draw down credit note %s: %w", n.ID, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO credit_note_applications (id, tenant_id, credit_note_id, invoice_id, amount, created_at)
			 VALUES ($1, $2, $3, $4, $5, NOW())`,
			uuid.New(), tenantID, n.ID, invoiceID, take); err != nil {
			return 0, fmt.Errorf("record credit application for %s: %w", n.ID, err)
		}
		applied += take
		remaining -= take
	}

	if applied > 0 {
		// Increment credit_applied (preserving any prior credit application on
		// the invoice) and, when the credit fully covers the invoice, mark it
		// paid (settled by credit, no cash). Guarded on unsettled statuses.
		if applied >= invoiceTotal {
			if _, err := tx.ExecContext(ctx,
				`UPDATE invoices SET credit_applied = credit_applied + $1, status = 'paid', paid_at = NOW(), updated_at = NOW()
				 WHERE id = $2 AND tenant_id = $3 AND status IN ('draft', 'open', 'past_due')`,
				applied, invoiceID, tenantID); err != nil {
				return 0, fmt.Errorf("mark invoice %s credit-paid: %w", invoiceID, err)
			}
		} else {
			if _, err := tx.ExecContext(ctx,
				`UPDATE invoices SET credit_applied = credit_applied + $1, updated_at = NOW()
				 WHERE id = $2 AND tenant_id = $3 AND status IN ('draft', 'open', 'past_due')`,
				applied, invoiceID, tenantID); err != nil {
				return 0, fmt.Errorf("set credit_applied on invoice %s: %w", invoiceID, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit credit-application tx: %w", err)
	}
	return applied, nil
}

// GetByRefundID resolves the credit note that owns a gateway refund id
// (Stripe re_*, Razorpay rfnd_*). Used by the refund webhook consumers.
// Returns (nil, nil) when no credit note tracks that refund id — callers
// treat those events as ignorable rather than an error.
func (r *CreditNoteRepository) GetByRefundID(ctx context.Context, refundID string) (*domain.CreditNote, error) {
	var cn domain.CreditNote
	err := r.db.GetContext(ctx, &cn, `SELECT * FROM credit_notes WHERE refund_id = $1`, refundID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get credit note by refund id: %w", err)
	}
	return &cn, nil
}

func (r *CreditNoteRepository) List(ctx context.Context, tenantID uuid.UUID, filter domain.CreditNoteFilter) ([]*domain.CreditNote, error) {
	query := `SELECT * FROM credit_notes WHERE tenant_id = $1`
	args := []interface{}{tenantID}
	argIdx := 2

	if filter.CustomerID != nil {
		query += fmt.Sprintf(" AND customer_id = $%d", argIdx)
		args = append(args, *filter.CustomerID)
		argIdx++
	}

	if filter.Status != nil {
		query += fmt.Sprintf(" AND status = $%d", argIdx)
		args = append(args, *filter.Status)
		argIdx++
	}

	query += ` ORDER BY created_at DESC`

	if filter.Limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", argIdx)
		args = append(args, filter.Limit)
		argIdx++
	}
	if filter.Offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", argIdx)
		args = append(args, filter.Offset)
	}

	var creditNotes []*domain.CreditNote
	err := r.db.SelectContext(ctx, &creditNotes, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list credit notes: %w", err)
	}

	// Fetch related customers if needed (For MVP we might skip JOINs in Repo and do simple fetches or allow Join later)
	// For listing in grid, we usually want Customer Name.
	// Since we are not doing a Join here, the Service layer or Client has to handle it, or we rely on 'Customer' field being nil.
	// Let's keep it simple.

	return creditNotes, nil
}

// ListApplicationsByCustomer returns a customer's credit draw-down history —
// each credit_note_applications row (which credit note settled which invoice for
// how much), joined to the invoice number, newest first. Scoped through the
// credit note's customer so it can't leak another customer's applications.
func (r *CreditNoteRepository) ListApplicationsByCustomer(ctx context.Context, tenantID, customerID uuid.UUID) ([]domain.CreditApplicationLine, error) {
	var lines []domain.CreditApplicationLine
	err := r.db.SelectContext(ctx, &lines, `
		SELECT a.credit_note_id AS credit_note_id,
		       a.invoice_id      AS invoice_id,
		       COALESCE(i.invoice_number, '') AS invoice_number,
		       cn.currency       AS currency,
		       a.amount          AS amount,
		       a.created_at      AS created_at
		FROM credit_note_applications a
		JOIN credit_notes cn ON cn.id = a.credit_note_id
		LEFT JOIN invoices i ON i.id = a.invoice_id
		WHERE a.tenant_id = $1 AND cn.customer_id = $2
		ORDER BY a.created_at DESC`,
		tenantID, customerID)
	if err != nil {
		return nil, fmt.Errorf("failed to list credit applications: %w", err)
	}
	return lines, nil
}

// ClaimExpiredCredits atomically writes off every spendable adjustment credit
// whose expires_at is due: it zeroes the balance and flips status to 'expired' in
// one statement, and returns each written-off amount (the pre-update balance) so
// the caller can post the GL leg. FOR UPDATE SKIP LOCKED is the claim primitive
// (ADR-003) — concurrent sweeps take disjoint sets and a note is claimed once
// (the status flip removes it from the predicate), so its ledger write-off can't
// double-post. `now` must be UTC to match the TIMESTAMPTZ comparison.
func (r *CreditNoteRepository) ClaimExpiredCredits(ctx context.Context, now time.Time, limit int) ([]domain.CreditExpiry, error) {
	rows, err := r.db.QueryContext(ctx, `
		WITH due AS (
			SELECT id, tenant_id, entity_id, balance, currency
			FROM credit_notes
			WHERE type = 'adjustment' AND status = 'issued' AND balance > 0
			  AND expires_at IS NOT NULL AND expires_at <= $1
			ORDER BY expires_at ASC
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE credit_notes c
		   SET balance = 0, status = 'expired', updated_at = NOW()
		  FROM due
		 WHERE c.id = due.id
		 RETURNING c.id, due.tenant_id, due.entity_id, due.balance, due.currency`,
		now.UTC(), limit)
	if err != nil {
		return nil, fmt.Errorf("failed to claim expired credits: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []domain.CreditExpiry
	for rows.Next() {
		var e domain.CreditExpiry
		var entityID sql.NullString
		if err := rows.Scan(&e.CreditNoteID, &e.TenantID, &entityID, &e.Amount, &e.Currency); err != nil {
			return nil, fmt.Errorf("failed to scan expired credit: %w", err)
		}
		if entityID.Valid {
			id, perr := uuid.Parse(entityID.String)
			if perr != nil {
				return nil, fmt.Errorf("parse entity id: %w", perr)
			}
			e.EntityID = &id
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// VoidAdjustmentCredit atomically voids a single issued adjustment credit note
// with an unspent balance: it flips status to 'void', zeroes the balance, and
// returns the amount written off (the pre-void balance) for the GL reversal.
// The WHERE guard makes this a no-op — returning (nil, nil) — for a note that
// is the wrong type/status, already spent, not this tenant's, or voided
// concurrently, so the caller never double-posts the reversal. Only the unspent
// balance is reversed; any already-applied portion is left as real revenue
// offset.
func (r *CreditNoteRepository) VoidAdjustmentCredit(ctx context.Context, id, tenantID uuid.UUID) (*domain.CreditExpiry, error) {
	var e domain.CreditExpiry
	var entityID sql.NullString
	err := r.db.QueryRowxContext(ctx, `
		WITH target AS (
			SELECT id, tenant_id, entity_id, balance, currency
			FROM credit_notes
			WHERE id = $1 AND tenant_id = $2
			  AND type = 'adjustment' AND status = 'issued' AND balance > 0
			FOR UPDATE
		)
		UPDATE credit_notes c
		   SET balance = 0, status = 'void', updated_at = NOW()
		  FROM target
		 WHERE c.id = target.id
		 RETURNING c.id, target.tenant_id, target.entity_id, target.balance, target.currency`,
		id, tenantID).Scan(&e.CreditNoteID, &e.TenantID, &entityID, &e.Amount, &e.Currency)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // not voidable (wrong type/status, no balance, or gone)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to void credit note: %w", err)
	}
	if entityID.Valid {
		eid, perr := uuid.Parse(entityID.String)
		if perr != nil {
			return nil, fmt.Errorf("parse entity id: %w", perr)
		}
		e.EntityID = &eid
	}
	return &e, nil
}

func (r *CreditNoteRepository) GetByID(ctx context.Context, id, tenantID uuid.UUID) (*domain.CreditNote, error) {
	var cn domain.CreditNote
	err := r.db.GetContext(ctx, &cn, `SELECT * FROM credit_notes WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // or domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get credit note: %w", err)
	}
	return &cn, nil
}

func (r *CreditNoteRepository) UpdateStatus(ctx context.Context, id uuid.UUID, oldStatus, newStatus domain.CreditNoteStatus, approverID uuid.UUID, approvedAt time.Time) (bool, error) {
	query := `
		UPDATE credit_notes
		SET status = $1, approved_by = $2, approved_at = $3, updated_at = NOW()
		WHERE id = $4 AND status = $5`

	var approver any
	if approverID != uuid.Nil {
		approver = approverID
	}
	var approvedAtVal any
	if !approvedAt.IsZero() {
		approvedAtVal = approvedAt
	}

	res, err := r.db.ExecContext(ctx, query, newStatus, approver, approvedAtVal, id, oldStatus)
	if err != nil {
		return false, fmt.Errorf("failed to update credit note status: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}
	return rows == 1, nil
}
