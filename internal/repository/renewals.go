package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// cutOff is true when the paid term of x (deployments or client_databases) is
// over and a renewal for exactly the next term has been due since before the
// placeholder's time. It also holds when that renewal was cancelled or
// expired. Without any renewal invoice nobody is cut off, because the client
// has not been warned.
func cutOff(x string) string {
	return `EXISTS (SELECT 1 FROM invoices r WHERE r.renewal_of = ` + x + `.invoice_id AND r.period_start = ` + x + `.expires_at AND r.due_at < ?)`
}

func graceStart() int64 { return Now() - domain.RenewalGrace.Milliseconds() }

type Renewable struct {
	OrderID   int64 `db:"order_id"`
	ExpiresAt int64 `db:"expires_at"`
}

// DueForRenewal lists orders whose term ends soon and that have no invoice for
// the next term. It leaves out services that were never delivered and those an
// admin suspended.
func (s *Store) DueForRenewal(ctx context.Context) (out []Renewable, err error) {
	now := Now()
	return out, s.list(ctx, &out, `SELECT DISTINCT i.id AS order_id, x.expires_at FROM (
			SELECT d.invoice_id, d.expires_at FROM deployments d
				WHERE d.status NOT IN ('pending_payment','cancelled') AND d.deployed_at IS NOT NULL AND (d.status <> 'suspended' OR d.suspended_unpaid)
			UNION ALL
			SELECT c.invoice_id, c.expires_at FROM client_databases c JOIN deployments d ON d.id = c.deployment_id
				WHERE c.status = 'active' AND d.status NOT IN ('suspended','cancelled')) x
		JOIN invoices i ON i.id = x.invoice_id
		WHERE x.expires_at <= ? + IF(i.billing_cycle = 'yearly', ?, ?)
			AND NOT EXISTS (SELECT 1 FROM invoices r WHERE r.renewal_of = i.id AND r.period_start = x.expires_at)
		ORDER BY x.expires_at, i.id LIMIT 200`,
		now, domain.RenewalLead(domain.CycleYearly).Milliseconds(), domain.RenewalLead(domain.CycleMonthly).Milliseconds())
}

// LockInvoice must run inside InTx.
func (s *Store) LockInvoice(ctx context.Context, id int64) (i domain.Invoice, err error) {
	return i, s.get(ctx, &i, `SELECT * FROM invoices WHERE id = ? FOR UPDATE`, id)
}

// OrderTerm returns when the paid term of an order's services ends, or nil
// when none of them can be renewed.
func (s *Store) OrderTerm(ctx context.Context, orderID int64) (expiresAt *int64, err error) {
	return expiresAt, s.get(ctx, &expiresAt, `SELECT MAX(x.expires_at) FROM (
		SELECT expires_at FROM deployments WHERE invoice_id = ? AND status NOT IN ('pending_payment','cancelled') AND deployed_at IS NOT NULL
		UNION ALL
		SELECT expires_at FROM client_databases WHERE invoice_id = ? AND status = 'active') x`, orderID, orderID)
}

// UnpaidRenewals lists the renewals of these orders that are not paid,
// whether they are still open or not. Newest first.
func (s *Store) UnpaidRenewals(ctx context.Context, orderIDs []int64) (out []domain.Invoice, err error) {
	if len(orderIDs) == 0 {
		return nil, nil
	}
	query, args, err := in(`SELECT * FROM invoices WHERE renewal_of IN (?) AND status <> 'paid' ORDER BY id DESC`, orderIDs)
	if err != nil {
		return nil, err
	}
	return out, s.list(ctx, &out, query, args...)
}

func (s *Store) InvoicesByID(ctx context.Context, ids []int64) (out []domain.Invoice, err error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query, args, err := in(`SELECT * FROM invoices WHERE id IN (?)`, ids)
	if err != nil {
		return nil, err
	}
	return out, s.list(ctx, &out, query, args...)
}

// OpenRenewals lists the unpaid renewals whose next notice may be due.
func (s *Store) OpenRenewals(ctx context.Context) (out []InvoiceRow, err error) {
	return out, s.list(ctx, &out, invoiceRows+` WHERE i.renewal_of IS NOT NULL AND i.status = 'unpaid' AND i.renewal_notice < ?
		ORDER BY i.id`, domain.NoticeCutOff)
}

// SetRenewalNotice returns false when another caller was first.
func (s *Store) SetRenewalNotice(ctx context.Context, id int64, from, to domain.RenewalNotice) (bool, error) {
	n, err := s.exec(ctx, `UPDATE invoices SET renewal_notice = ? WHERE id = ? AND renewal_notice = ? AND status = 'unpaid'`, to, id, from)
	return n > 0, err
}

func (s *Store) SetPeriod(ctx context.Context, invoiceID, start, end int64) error {
	_, err := s.exec(ctx, `UPDATE invoices SET period_start = ?, period_end = ? WHERE id = ?`, start, end, invoiceID)
	return err
}

// ExtendOrder gives every service of an order its new end date and reports
// whether there was any.
func (s *Store) ExtendOrder(ctx context.Context, orderID, expiresAt int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET expires_at = ? WHERE invoice_id = ? AND status NOT IN ('pending_payment','cancelled')`, expiresAt, orderID)
	if err != nil {
		return false, err
	}
	m, err := s.exec(ctx, `UPDATE client_databases SET expires_at = ? WHERE invoice_id = ? AND status IN ('queued','active')`, expiresAt, orderID)
	return n+m > 0, err
}

// IsCutOff reports whether the deployment's term and grace period are over.
func (s *Store) IsCutOff(ctx context.Context, id int64) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM deployments d WHERE d.id = ? AND `+cutOff("d")+`)`, id, graceStart())
}

// UnpaidDeployments lists what has to be suspended. A failed deployment counts
// too: its previous version may still be running.
func (s *Store) UnpaidDeployments(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT d.id FROM deployments d WHERE d.vps_node_id IS NOT NULL
		AND (d.status = 'active' OR d.status = 'failed' AND d.deployed_at IS NOT NULL) AND `+cutOff("d")+` ORDER BY d.expires_at`, graceStart())
}

// RenewedDeployments lists what was suspended for a renewal that is paid now.
func (s *Store) RenewedDeployments(ctx context.Context) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT d.id FROM deployments d
		WHERE d.status = 'suspended' AND d.suspended_unpaid AND NOT `+cutOff("d")+` ORDER BY d.id`, graceStart())
}

// Suspend records a finished suspension and its reason, if it has one.
func (s *Store) Suspend(ctx context.Context, id int64, from domain.DeploymentStatus, unpaid, mining bool) error {
	_, err := s.exec(ctx, `UPDATE deployments SET status = 'suspended', suspended_unpaid = ?, suspended_mining = ?, updated_at = ? WHERE id = ? AND status = ?`,
		unpaid, mining, Now(), id, from)
	return err
}

// Resume ends a suspension.
func (s *Store) Resume(ctx context.Context, id int64, to domain.DeploymentStatus) error {
	_, err := s.exec(ctx, `UPDATE deployments SET status = ?, suspended_unpaid = FALSE, suspended_mining = FALSE, updated_at = ? WHERE id = ? AND status = 'suspended'`,
		to, Now(), id)
	return err
}
