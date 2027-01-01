package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) DomainPrices(ctx context.Context, activeOnly bool) (out []domain.DomainPrice, err error) {
	out = []domain.DomainPrice{}
	return out, s.list(ctx, &out, `SELECT * FROM domain_prices WHERE is_active OR NOT ? ORDER BY position, tld`, activeOnly)
}

func (s *Store) DomainPrice(ctx context.Context, tld string) (p domain.DomainPrice, err error) {
	return p, s.get(ctx, &p, `SELECT * FROM domain_prices WHERE tld = ?`, tld)
}

// SaveDomainPrice adds the extension or changes its prices.
func (s *Store) SaveDomainPrice(ctx context.Context, p domain.DomainPrice) error {
	_, err := s.insert(ctx, `INSERT INTO domain_prices (tld, register_idr, renew_idr, is_active, position)
		SELECT :tld, :register_idr, :renew_idr, :is_active, COALESCE(MAX(position), 0) + 1 FROM domain_prices
		ON DUPLICATE KEY UPDATE register_idr = :register_idr, renew_idr = :renew_idr, is_active = :is_active`, p)
	return err
}

func (s *Store) CreateDomain(ctx context.Context, d *domain.SoldDomain) (err error) {
	d.CreatedAt = Now()
	d.UpdatedAt = d.CreatedAt
	d.ID, err = s.insert(ctx, `INSERT INTO domains (user_id, deployment_id, invoice_id, name, status, price_idr, contact, records, created_at, updated_at)
		VALUES (:user_id, :deployment_id, :invoice_id, :name, :status, :price_idr, :contact, '', :created_at, :updated_at)`, d)
	return err
}

// SetInvoiceDomain marks an invoice that pays for nothing but the domain.
func (s *Store) SetInvoiceDomain(ctx context.Context, invoiceID, domainID int64) error {
	_, err := s.exec(ctx, `UPDATE invoices SET domain_id = ? WHERE id = ?`, domainID, invoiceID)
	return err
}

// DomainRow adds who bought a domain and the service that uses it.
type DomainRow struct {
	domain.SoldDomain
	UserName  string `db:"user_name" json:"user_name"`
	UserEmail string `db:"user_email" json:"user_email"`
	// ServiceID and ServiceName are nil while no service uses the domain.
	ServiceID   *int64  `db:"service_id" json:"service_id"`
	ServiceName *string `db:"service_name" json:"service_name"`
	RenewIDR    *int64  `db:"renew_idr" json:"renew_idr"`
	// RenewalID is the open renewal invoice.
	RenewalID *int64 `db:"renewal_id" json:"renewal_id"`
}

const domainRows = `SELECT d.*, u.name AS user_name, u.email AS user_email, s.id AS service_id, s.site_name AS service_name, p.renew_idr,
	(SELECT MAX(i.id) FROM invoices i WHERE i.domain_id = d.id AND i.id <> d.invoice_id AND i.status = 'unpaid') AS renewal_id
	FROM domains d
	JOIN users u ON u.id = d.user_id
	LEFT JOIN deployments s ON s.custom_domain = d.live_name AND s.user_id = d.user_id
	LEFT JOIN domain_prices p ON p.tld = SUBSTRING(d.name, LOCATE('.', d.name) + 1)`

type DomainFilter struct {
	UserID        int64
	Status, Query string
	// Trouble lists what the registrar did not accept.
	Trouble       bool
	Limit, Offset int
}

func (s *Store) DomainRows(ctx context.Context, f DomainFilter) ([]DomainRow, int, error) {
	where, args := ` WHERE 1 = 1`, []any{}
	if f.UserID != 0 {
		// An order that was never paid says nothing to its client.
		where, args = where+` AND d.user_id = ? AND d.status <> 'cancelled'`, append(args, f.UserID)
	}
	if f.Status != "" {
		where, args = where+` AND d.status = ?`, append(args, f.Status)
	}
	if f.Trouble {
		where += ` AND (d.status = 'failed' OR d.last_error <> '' AND d.status IN ('registering','active'))`
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where, args = where+` AND (d.name LIKE ? OR u.email LIKE ? OR u.name LIKE ?)`, append(args, like, like, like)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*) FROM domains d JOIN users u ON u.id = d.user_id`+where, args...); err != nil {
		return nil, 0, err
	}
	out := []DomainRow{}
	return out, total, s.list(ctx, &out, domainRows+where+` ORDER BY d.id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
}

func (s *Store) DomainRowByID(ctx context.Context, id int64) (d DomainRow, err error) {
	return d, s.get(ctx, &d, domainRows+` WHERE d.id = ?`, id)
}

func (s *Store) DomainByID(ctx context.Context, id int64) (d domain.SoldDomain, err error) {
	return d, s.get(ctx, &d, `SELECT * FROM domains WHERE id = ?`, id)
}

// LockDomain must run inside InTx.
func (s *Store) LockDomain(ctx context.Context, id int64) (d domain.SoldDomain, err error) {
	return d, s.get(ctx, &d, `SELECT * FROM domains WHERE id = ? FOR UPDATE`, id)
}

// DomainTaken reports whether a client holds or is about to pay for the name.
func (s *Store) DomainTaken(ctx context.Context, name string) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM domains WHERE live_name = ?)`, name)
}

// OwnsDomain reports whether the client bought the name here.
func (s *Store) OwnsDomain(ctx context.Context, userID int64, name string) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM domains WHERE live_name = ? AND user_id = ? AND status = 'active')`, name, userID)
}

// MoveDomains changes the status of what an invoice bought.
func (s *Store) MoveDomains(ctx context.Context, invoiceID int64, from, to string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE domains SET status = ?, next_try_at = 0, updated_at = ? WHERE invoice_id = ? AND status = ?`, to, Now(), invoiceID, from)
	return n > 0, err
}

// DomainsToWork lists domains that wait for the registrar or for their service.
func (s *Store) DomainsToWork(ctx context.Context) (out []domain.SoldDomain, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM domains WHERE next_try_at <= ? AND (status = 'registering' OR status = 'active' AND (attach OR renew_to IS NOT NULL))
		ORDER BY next_try_at, id LIMIT 50`, Now())
}

// TryDomain plans the next attempt before this one starts, so that a crash does
// not repeat it at once.
func (s *Store) TryDomain(ctx context.Context, id, next int64) error {
	_, err := s.exec(ctx, `UPDATE domains SET attempts = attempts + 1, next_try_at = ? WHERE id = ?`, next, id)
	return err
}

func (s *Store) NoteDomainError(ctx context.Context, id int64, reason string) error {
	_, err := s.exec(ctx, `UPDATE domains SET last_error = LEFT(?, 500), updated_at = ? WHERE id = ?`, reason, Now(), id)
	return err
}

// RetryDomain makes the next attempt due now. A failed registration starts
// again, unless the name is held by another client by now.
func (s *Store) RetryDomain(ctx context.Context, id int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE domains SET status = IF(status = 'failed', 'registering', status), attempts = 0, next_try_at = 0, last_error = '', updated_at = ?
		WHERE id = ? AND status IN ('failed','registering','active')`, Now(), id)
	return n > 0, err
}

func (s *Store) FailDomain(ctx context.Context, id int64, reason string) (bool, error) {
	n, err := s.exec(ctx, `UPDATE domains SET status = 'failed', last_error = LEFT(?, 500), updated_at = ? WHERE id = ? AND status = 'registering'`, reason, Now(), id)
	return n > 0, err
}

func (s *Store) DomainRegistered(ctx context.Context, id int64, reference string, expiresAt int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE domains SET status = 'active', reference = ?, expires_at = ?, attempts = 0, next_try_at = 0, last_error = '', updated_at = ?
		WHERE id = ? AND status = 'registering'`, reference, expiresAt, Now(), id)
	return n > 0, err
}

func (s *Store) DomainAttached(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE domains SET attach = FALSE, attempts = 0, next_try_at = 0, updated_at = ? WHERE id = ?`, Now(), id)
	return err
}

// RenewDomain records a paid renewal for the registrar to carry out.
func (s *Store) RenewDomain(ctx context.Context, id, to int64) error {
	_, err := s.exec(ctx, `UPDATE domains SET renew_to = ?, attempts = 0, next_try_at = 0, updated_at = ? WHERE id = ?`, to, Now(), id)
	return err
}

func (s *Store) DomainRenewed(ctx context.Context, id, expiresAt int64) error {
	_, err := s.exec(ctx, `UPDATE domains SET expires_at = ?, renew_to = NULL, attempts = 0, next_try_at = 0, last_error = '', updated_at = ? WHERE id = ?`, expiresAt, Now(), id)
	return err
}

// DomainHost is a hostname of a service below a domain that its client bought.
type DomainHost struct {
	DomainID int64  `db:"domain_id"`
	Host     string `db:"host"`
	IP       string `db:"ip"`
	// Subdomain is the free address of the service, which a CNAME can lead to.
	Subdomain string `db:"subdomain"`
}

func (s *Store) DomainHosts(ctx context.Context) (out []DomainHost, err error) {
	return out, s.list(ctx, &out, `SELECT d.id AS domain_id, s.custom_domain AS host, n.ip_address AS ip, COALESCE(s.subdomain, '') AS subdomain
		FROM domains d
		JOIN deployments s ON s.user_id = d.user_id AND (s.custom_domain = d.name OR s.custom_domain LIKE CONCAT('%.', d.name))
		JOIN vps_nodes n ON n.id = s.vps_node_id
		WHERE d.status = 'active' ORDER BY d.id, s.custom_domain`)
}

func (s *Store) ActiveDomains(ctx context.Context) (out []domain.SoldDomain, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM domains WHERE status = 'active' ORDER BY id`)
}

func (s *Store) SaveDomainRecords(ctx context.Context, id int64, records string) error {
	_, err := s.exec(ctx, `UPDATE domains SET records = ?, attempts = 0, next_try_at = 0, last_error = '', updated_at = ? WHERE id = ?`, records, Now(), id)
	return err
}

// SetDomainNameservers forgets the records, so that the next sync writes those
// of the website again once the DNS is back here.
func (s *Store) SetDomainNameservers(ctx context.Context, id int64, nameservers, own string) error {
	_, err := s.exec(ctx, `UPDATE domains SET nameservers = ?, own_nameservers = ?, records = '', next_try_at = IF(attach OR renew_to IS NOT NULL, next_try_at, 0), updated_at = ? WHERE id = ?`, nameservers, own, Now(), id)
	return err
}

// DomainsToRenew lists domains that end before the given time and have no
// invoice for the next year yet.
func (s *Store) DomainsToRenew(ctx context.Context, now, before int64) (out []domain.SoldDomain, err error) {
	return out, s.list(ctx, &out, `SELECT d.* FROM domains d WHERE d.status = 'active' AND d.renew_to IS NULL AND d.expires_at > ? AND d.expires_at <= ?
		AND NOT EXISTS (SELECT 1 FROM invoices i WHERE i.domain_id = d.id AND i.id <> d.invoice_id AND i.period_start = d.expires_at) ORDER BY d.expires_at LIMIT 100`, now, before)
}

// OpenDomainRenewal returns the unpaid renewal invoices of a domain.
func (s *Store) OpenDomainRenewal(ctx context.Context, d domain.SoldDomain) (out []domain.Invoice, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM invoices WHERE domain_id = ? AND id <> ? AND status = 'unpaid' ORDER BY id DESC`, d.ID, d.InvoiceID)
}

// UnpaidDomain is a domain whose next year was invoiced and not paid.
type UnpaidDomain struct {
	domain.SoldDomain
	RenewalID     int64  `db:"renewal_id"`
	InvoiceNumber string `db:"invoice_number"`
	AmountIDR     int64  `db:"amount_idr"`
	IsOpen        bool   `db:"is_open"`
}

func (s *Store) UnpaidDomains(ctx context.Context) (out []UnpaidDomain, err error) {
	return out, s.list(ctx, &out, `SELECT d.*, i.id AS renewal_id, i.invoice_number, i.amount_idr, i.status = 'unpaid' AS is_open
		FROM domains d JOIN invoices i ON i.id = (SELECT MAX(x.id) FROM invoices x WHERE x.domain_id = d.id AND x.id <> d.invoice_id AND x.period_start = d.expires_at)
		WHERE d.status = 'active' AND d.renew_to IS NULL AND i.status <> 'paid' ORDER BY d.id`)
}

// EndedDomains lists names that nobody renewed.
func (s *Store) EndedDomains(ctx context.Context, before int64) (out []domain.SoldDomain, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM domains WHERE status = 'active' AND renew_to IS NULL AND expires_at < ?`, before)
}

func (s *Store) ExpireDomain(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `UPDATE domains SET status = 'expired', updated_at = ? WHERE id = ? AND status = 'active'`, Now(), id)
	return err
}

// RetryDomainSoon is for a domain that waits for its service.
func (s *Store) RetryDomainSoon(ctx context.Context, id, next int64) error {
	_, err := s.exec(ctx, `UPDATE domains SET attempts = 0, next_try_at = ? WHERE id = ?`, next, id)
	return err
}
