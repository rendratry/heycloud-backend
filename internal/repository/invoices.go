package repository

import (
	"context"
	"fmt"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

type InvoiceRow struct {
	domain.Invoice
	UserName         string `db:"user_name" json:"user_name"`
	UserEmail        string `db:"user_email" json:"user_email"`
	UserLanguage     string `db:"user_language" json:"-"`
	SiteName         string `db:"site_name" json:"site_name"`
	DeploymentStatus string `db:"deployment_status" json:"deployment_status"`
}

const invoiceRows = `SELECT i.*, IF(u.deleted_at IS NULL, u.name, COALESCE(i.buyer->>'$.name', u.name)) AS user_name,
	IF(u.deleted_at IS NULL, u.email, COALESCE(i.buyer->>'$.email', u.email)) AS user_email, u.language AS user_language, d.site_name, d.status AS deployment_status
	FROM invoices i
	JOIN users u ON u.id = i.user_id
	JOIN deployments d ON d.id = i.deployment_id`

// NextInvoiceNumber must run inside the transaction that creates the invoice.
func (s *Store) NextInvoiceNumber(ctx context.Context, year int) (string, error) {
	res, err := s.q.ExecContext(ctx, `INSERT INTO invoice_sequences (year, last_number) VALUES (?, LAST_INSERT_ID(1))
		ON DUPLICATE KEY UPDATE last_number = LAST_INSERT_ID(last_number + 1)`, year)
	if err != nil {
		return "", err
	}
	n, err := res.LastInsertId()
	return fmt.Sprintf("HC-%d-%04d", year, n), err
}

func (s *Store) CreateInvoice(ctx context.Context, i *domain.Invoice) (err error) {
	i.CreatedAt = Now()
	i.ID, err = s.insert(ctx, `INSERT INTO invoices
		(invoice_number, user_id, deployment_id, renewal_of, upgrade_of, domain_id, description, description_en, subtotal_idr, discount_idr, amount_idr, credit_idr, voucher_id, voucher_code,
		 billing_cycle, period_start, period_end, renewal_notice, status, payment_provider, due_at, created_at)
		VALUES (:invoice_number, :user_id, :deployment_id, :renewal_of, :upgrade_of, :domain_id, :description, :description_en, :subtotal_idr, :discount_idr, :amount_idr, :credit_idr, :voucher_id, :voucher_code,
		 :billing_cycle, :period_start, :period_end, :renewal_notice, :status, :payment_provider, :due_at, :created_at)`, i)
	return err
}

func (s *Store) InvoiceByID(ctx context.Context, id int64) (i domain.Invoice, err error) {
	return i, s.get(ctx, &i, `SELECT * FROM invoices WHERE id = ?`, id)
}

func (s *Store) InvoiceByNumber(ctx context.Context, number string) (i domain.Invoice, err error) {
	return i, s.get(ctx, &i, `SELECT * FROM invoices WHERE invoice_number = ?`, number)
}

func (s *Store) InvoiceRowByID(ctx context.Context, id int64) (i InvoiceRow, err error) {
	return i, s.get(ctx, &i, invoiceRows+` WHERE i.id = ?`, id)
}

type InvoiceFilter struct {
	UserID, DeploymentID, VoucherID int64
	Status                          string
	NewestPayment                   bool // instead of newest invoice
	Limit, Offset                   int
}

func (s *Store) InvoiceRows(ctx context.Context, f InvoiceFilter) ([]InvoiceRow, int, error) {
	where, args := " WHERE 1 = 1", []any{}
	if f.UserID != 0 {
		where, args = where+" AND i.user_id = ?", append(args, f.UserID)
	}
	if f.DeploymentID != 0 {
		// A bundle's invoices name one deployment but pay for all of them.
		where += " AND (i.deployment_id = ? OR " + orderOf + " = (SELECT x.invoice_id FROM deployments x WHERE x.id = ?))"
		args = append(args, f.DeploymentID, f.DeploymentID)
	}
	if f.VoucherID != 0 {
		where, args = where+" AND i.voucher_id = ?", append(args, f.VoucherID)
	}
	if f.Status != "" {
		where, args = where+" AND i.status = ?", append(args, f.Status)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*) FROM invoices i`+where, args...); err != nil {
		return nil, 0, err
	}
	order := ` ORDER BY i.id DESC`
	if f.NewestPayment {
		order = ` ORDER BY i.paid_at DESC, i.id DESC`
	}
	out := []InvoiceRow{}
	err := s.list(ctx, &out, invoiceRows+where+order+` LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	return out, total, err
}

// SavePaymentSession keeps the first session when two requests race. A session
// that is over is replaced.
func (s *Store) SavePaymentSession(ctx context.Context, id int64, reference, url string, expiresAt int64) error {
	_, err := s.exec(ctx, `UPDATE invoices SET payment_reference = ?, payment_url = ?, payment_expires_at = ?
		WHERE id = ? AND status = 'unpaid' AND (payment_url IS NULL OR payment_expires_at <= ?)`, reference, url, expiresAt, id, Now())
	return err
}

// MarkInvoicePaid returns false when the invoice was already paid. Expired and
// cancelled invoices still become paid, because the money has arrived.
func (s *Store) MarkInvoicePaid(ctx context.Context, id int64, provider, reference string, paidAt int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE invoices SET status = 'paid', payment_provider = ?, payment_reference = ?, paid_at = ?
		WHERE id = ? AND status <> 'paid'`, provider, reference, paidAt, id)
	if err != nil || n == 0 {
		return false, err
	}
	return true, s.keepBuyer(ctx, id)
}

// CloseInvoice moves an unpaid invoice to expired or cancelled.
func (s *Store) CloseInvoice(ctx context.Context, id int64, status string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE invoices SET status = ? WHERE id = ? AND status = 'unpaid'`, status, id)
	return n > 0, err
}

// OverdueInvoices lists what to close. Renewals stay open longer than orders.
func (s *Store) OverdueInvoices(ctx context.Context, ordersBefore, renewalsBefore int64) (out []domain.Invoice, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM invoices WHERE status = 'unpaid' AND due_at < IF(renewal_of IS NULL, ?, ?)
		ORDER BY due_at LIMIT 100`, ordersBefore, renewalsBefore)
}

// noDomainRenewal leaves out invoices for another year of a domain.
const noDomainRenewal = `NOT EXISTS (SELECT 1 FROM domains x WHERE x.id = invoices.domain_id AND x.invoice_id <> invoices.id)`

// CountUnpaidOrders leaves out renewals, which are not the client's own doing,
// and upgrades, of which a service has one at a time.
func (s *Store) CountUnpaidOrders(ctx context.Context, userID int64) (n int, err error) {
	return n, s.get(ctx, &n, `SELECT COUNT(*) FROM invoices WHERE user_id = ? AND status = 'unpaid' AND renewal_of IS NULL AND upgrade_of IS NULL AND `+noDomainRenewal, userID)
}

// AddCredit changes what the renewals of an order still have to give back.
func (s *Store) AddCredit(ctx context.Context, orderID, difference int64) error {
	_, err := s.exec(ctx, `UPDATE invoices SET credit_idr = GREATEST(0, CAST(credit_idr AS SIGNED) + ?) WHERE id = ?`, difference, orderID)
	return err
}
