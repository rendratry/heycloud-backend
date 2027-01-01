package repository

import (
	"context"
)

// Totals sums up one period. Payments count by when they arrived, orders and
// customers by when they were created.
type Totals struct {
	RevenueIDR int64 `db:"revenue_idr" json:"revenue_idr"`
	// PaidOrders leaves out orders that a voucher made free.
	PaidOrders   int   `db:"paid_orders" json:"paid_orders"`
	FreeOrders   int   `db:"free_orders" json:"free_orders"`
	DiscountIDR  int64 `db:"discount_idr" json:"discount_idr"`
	NewCustomers int   `db:"new_customers" json:"new_customers"`
	// What became of the orders placed in this period, without renewals and upgrades.
	Placed PlacedOrders `db:"placed" json:"placed"`
}

type PlacedOrders struct {
	Paid      int `db:"paid" json:"paid"`
	Unpaid    int `db:"unpaid" json:"unpaid"`
	Expired   int `db:"expired" json:"expired"`
	Cancelled int `db:"cancelled" json:"cancelled"`
}

// Totals covers from up to, but not including, to.
func (s *Store) Totals(ctx context.Context, from, to int64) (t Totals, err error) {
	if err = s.get(ctx, &t, `SELECT CAST(COALESCE(SUM(amount_idr), 0) AS SIGNED) AS revenue_idr,
		CAST(COALESCE(SUM(amount_idr > 0), 0) AS SIGNED) AS paid_orders,
		CAST(COALESCE(SUM(amount_idr = 0), 0) AS SIGNED) AS free_orders,
		CAST(COALESCE(SUM(IF(voucher_id IS NULL, 0, discount_idr)), 0) AS SIGNED) AS discount_idr
		FROM invoices WHERE status = 'paid' AND paid_at >= ? AND paid_at < ?`, from, to); err != nil {
		return t, err
	}
	if err = s.get(ctx, &t.Placed, `SELECT CAST(COALESCE(SUM(status = 'paid'), 0) AS SIGNED) AS paid,
		CAST(COALESCE(SUM(status = 'unpaid'), 0) AS SIGNED) AS unpaid,
		CAST(COALESCE(SUM(status = 'expired'), 0) AS SIGNED) AS expired,
		CAST(COALESCE(SUM(status = 'cancelled'), 0) AS SIGNED) AS cancelled
		FROM invoices WHERE renewal_of IS NULL AND upgrade_of IS NULL AND `+noDomainRenewal+` AND created_at >= ? AND created_at < ?`, from, to); err != nil {
		return t, err
	}
	return t, s.get(ctx, &t.NewCustomers, `SELECT COUNT(*) FROM users WHERE role = 'client' AND created_at >= ? AND created_at < ?`, from, to)
}

// DayTotals is one calendar day, counted in days since 1970 in local time.
type DayTotals struct {
	Day        int64 `db:"day"`
	RevenueIDR int64 `db:"revenue_idr"`
	Count      int   `db:"n"`
}

const dayMS = 86_400_000

// RevenueByDay counts paying orders. offset is the zone's distance from UTC in
// milliseconds. Days without payments are left out.
func (s *Store) RevenueByDay(ctx context.Context, from, to, offset int64) (out []DayTotals, err error) {
	return out, s.list(ctx, &out, `SELECT (paid_at + ?) DIV ? AS day, CAST(SUM(amount_idr) AS SIGNED) AS revenue_idr, COUNT(*) AS n
		FROM invoices WHERE status = 'paid' AND amount_idr > 0 AND paid_at >= ? AND paid_at < ? GROUP BY day`, offset, dayMS, from, to)
}

func (s *Store) CustomersByDay(ctx context.Context, from, to, offset int64) (out []DayTotals, err error) {
	return out, s.list(ctx, &out, `SELECT (created_at + ?) DIV ? AS day, 0 AS revenue_idr, COUNT(*) AS n
		FROM users WHERE role = 'client' AND created_at >= ? AND created_at < ? GROUP BY day`, offset, dayMS, from, to)
}

type OrderKind struct {
	// Kind is a product, backend_database for both on one invoice, or domain for
	// an invoice without any service.
	Kind       string `db:"kind" json:"kind"`
	Orders     int    `db:"orders" json:"orders"`
	RevenueIDR int64  `db:"revenue_idr" json:"revenue_idr"`
}

// OrderKinds splits paid revenue by what was ordered. An invoice has no lines,
// so this looks at the services it paid for. Only a bundle pays for a website
// and an application at once.
func (s *Store) OrderKinds(ctx context.Context, from, to int64) ([]OrderKind, error) {
	out := []OrderKind{}
	return out, s.list(ctx, &out, `SELECT kind, COUNT(*) AS orders, CAST(SUM(amount_idr) AS SIGNED) AS revenue_idr
		FROM (SELECT x.amount_idr, CASE
				WHEN x.domain_id IS NOT NULL THEN 'domain'
				WHEN x.sites AND x.apps THEN 'bundle'
				WHEN x.sites THEN 'landing_page'
				WHEN x.apps AND x.dbs THEN 'backend_database'
				WHEN x.apps THEN 'backend'
				WHEN x.dbs THEN 'database'
				ELSE 'other' END AS kind
			FROM (SELECT i.amount_idr, i.domain_id,
				EXISTS (SELECT 1 FROM deployments d WHERE d.invoice_id = `+orderOf+` AND d.template_type NOT IN ('docker_app','git_app','zip_app','database')) AS sites,
				EXISTS (SELECT 1 FROM deployments d WHERE d.invoice_id = `+orderOf+` AND d.template_type IN ('docker_app','git_app','zip_app')) AS apps,
				EXISTS (SELECT 1 FROM client_databases c WHERE c.invoice_id = `+orderOf+`) AS dbs
				FROM invoices i WHERE i.status = 'paid' AND i.amount_idr > 0 AND i.paid_at >= ? AND i.paid_at < ?) x) k
		GROUP BY kind ORDER BY revenue_idr DESC, kind`, from, to)
}

type TopCustomer struct {
	ID      int64  `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	Email   string `db:"email" json:"email"`
	Orders  int    `db:"orders" json:"orders"`
	PaidIDR int64  `db:"paid_idr" json:"paid_idr"`
}

func (s *Store) TopCustomers(ctx context.Context, from, to int64, limit int) ([]TopCustomer, error) {
	out := []TopCustomer{}
	return out, s.list(ctx, &out, `SELECT u.id, u.name, u.email, COUNT(*) AS orders, CAST(SUM(i.amount_idr) AS SIGNED) AS paid_idr
		FROM invoices i JOIN users u ON u.id = i.user_id
		WHERE i.status = 'paid' AND i.amount_idr > 0 AND i.paid_at >= ? AND i.paid_at < ?
		GROUP BY u.id ORDER BY paid_idr DESC, u.id LIMIT ?`, from, to, limit)
}

// Standing is the state right now, whatever period is looked at.
type Standing struct {
	Customers       int `db:"customers" json:"customers"`
	ActiveCustomers int `db:"active_customers" json:"active_customers"`
	// MonthlyValueIDR is the undiscounted price of everything that runs, with
	// yearly terms spread over 12 months.
	MonthlyValueIDR int64 `db:"monthly_value_idr" json:"monthly_value_idr"`
	UnpaidOrders    int   `db:"unpaid_orders" json:"unpaid_orders"`
	UnpaidIDR       int64 `db:"unpaid_idr" json:"unpaid_idr"`
}

// Services that were paid for and still take up a place on a node.
const liveDeployment = `d.status NOT IN ('pending_payment','cancelled')`

func (s *Store) Standing(ctx context.Context, now int64) (o Standing, err error) {
	return o, s.get(ctx, &o, `SELECT
		(SELECT COUNT(*) FROM users WHERE role = 'client') AS customers,
		(SELECT COUNT(DISTINCT d.user_id) FROM deployments d JOIN users u ON u.id = d.user_id
			WHERE u.role = 'client' AND `+liveDeployment+`) AS active_customers,
		(SELECT CAST(COALESCE(SUM(IF(i.billing_cycle = 'yearly', ROUND(p.price_idr / 12), p.price_idr)), 0) AS SIGNED)
			FROM invoices i JOIN order_items p ON p.invoice_id = i.id WHERE i.status = 'paid' AND i.renewal_of IS NULL AND i.upgrade_of IS NULL AND (
				EXISTS (SELECT 1 FROM deployments d WHERE d.invoice_id = i.id AND `+liveDeployment+` AND d.status <> 'suspended' AND d.expires_at > ?)
				OR EXISTS (SELECT 1 FROM client_databases c WHERE c.invoice_id = i.id AND c.status IN ('queued','active') AND c.expires_at > ?)
			)) AS monthly_value_idr,
		(SELECT COUNT(*) FROM invoices WHERE status = 'unpaid') AS unpaid_orders,
		(SELECT CAST(COALESCE(SUM(amount_idr), 0) AS SIGNED) FROM invoices WHERE status = 'unpaid') AS unpaid_idr`, now, now)
}

type ExpiringService struct {
	DeploymentID  int64  `db:"deployment_id" json:"deployment_id"`
	SiteName      string `db:"site_name" json:"site_name"`
	PackageName   string `db:"package_name" json:"package_name"`
	PackageNameEN string `db:"package_name_en" json:"package_name_en"`
	UserID        int64  `db:"user_id" json:"user_id"`
	UserName      string `db:"user_name" json:"user_name"`
	ExpiresAt     int64  `db:"expires_at" json:"expires_at"`
}

// Expiring lists running services whose paid term ends before the given time,
// including terms that are over already. Soonest first.
func (s *Store) Expiring(ctx context.Context, before int64, limit int) ([]ExpiringService, int, error) {
	const from = ` FROM (
		SELECT d.id AS deployment_id, d.site_name, d.package_id, d.user_id, d.expires_at
			FROM deployments d WHERE d.status NOT IN ('pending_payment','cancelled','suspended') AND d.expires_at < ?
		UNION ALL
		SELECT d.id, d.site_name, c.package_id, d.user_id, c.expires_at
			FROM client_databases c JOIN deployments d ON d.id = c.deployment_id
			WHERE c.status IN ('queued','active') AND d.status <> 'suspended' AND d.template_type <> 'database' AND c.expires_at < ?) x`
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*)`+from, before, before); err != nil {
		return nil, 0, err
	}
	out := []ExpiringService{}
	err := s.list(ctx, &out, `SELECT x.deployment_id, x.site_name, p.name AS package_name, p.name_en AS package_name_en, x.user_id, u.name AS user_name, x.expires_at`+from+`
		JOIN packages p ON p.id = x.package_id JOIN users u ON u.id = x.user_id
		ORDER BY x.expires_at, x.deployment_id LIMIT ?`, before, before, limit)
	return out, total, err
}

// CustomerRow has no password hash, so it can go straight to the console.
type CustomerRow struct {
	ID             int64   `db:"id" json:"id"`
	Name           string  `db:"name" json:"name"`
	Email          string  `db:"email" json:"email"`
	Phone          string  `db:"phone" json:"phone"`
	AvatarKey      *string `db:"avatar_key" json:"avatar_key"`
	CreatedAt      int64   `db:"created_at" json:"created_at"`
	Services       int     `db:"services" json:"services"` // paid for and not cancelled
	PaidOrders     int     `db:"paid_orders" json:"paid_orders"`
	PaidIDR        int64   `db:"paid_idr" json:"paid_idr"`
	UnpaidIDR      int64   `db:"unpaid_idr" json:"unpaid_idr"`
	LastPaidAt     *int64  `db:"last_paid_at" json:"last_paid_at"`
	CustomerStatus string  `db:"status" json:"status"`
	HasTwoStep     bool    `db:"has_two_step" json:"has_two_step"`
}

// active: has a service. former: paid once, has none now. lead: never paid.
const customerRows = `SELECT r.*, CASE WHEN r.services > 0 THEN 'active' WHEN r.last_paid_at IS NOT NULL THEN 'former' ELSE 'lead' END AS status
	FROM (SELECT u.id, u.name, u.email, u.phone, u.avatar_key, u.created_at, COALESCE(s.services, 0) AS services,
		COALESCE(i.paid_orders, 0) AS paid_orders, COALESCE(i.paid_idr, 0) AS paid_idr, COALESCE(i.unpaid_idr, 0) AS unpaid_idr, i.last_paid_at,
		EXISTS (SELECT 1 FROM two_step_logins t WHERE t.user_id = u.id) AS has_two_step
		FROM users u
		LEFT JOIN (SELECT d.user_id, COUNT(*) AS services FROM deployments d WHERE ` + liveDeployment + ` GROUP BY d.user_id) s ON s.user_id = u.id
		LEFT JOIN (SELECT user_id, CAST(SUM(status = 'paid') AS SIGNED) AS paid_orders,
			CAST(SUM(IF(status = 'paid', amount_idr, 0)) AS SIGNED) AS paid_idr,
			CAST(SUM(IF(status = 'unpaid', amount_idr, 0)) AS SIGNED) AS unpaid_idr,
			MAX(IF(status = 'paid', paid_at, NULL)) AS last_paid_at
			FROM invoices GROUP BY user_id) i ON i.user_id = u.id
		WHERE u.role = 'client' AND u.deleted_at IS NULL) r`

type CustomerFilter struct {
	Query, Status, Sort string
	Limit, Offset       int
}

// CustomerSorts maps the names the API accepts to columns.
var CustomerSorts = map[string]string{
	"":          "x.id DESC",
	"newest":    "x.id DESC",
	"spending":  "x.paid_idr DESC, x.id DESC",
	"last_paid": "x.last_paid_at DESC, x.id DESC",
}

func (s *Store) CustomerRows(ctx context.Context, f CustomerFilter) ([]CustomerRow, int, error) {
	from, args := ` FROM (`+customerRows+`) x WHERE 1 = 1`, []any{}
	if f.Status != "" {
		from, args = from+" AND x.status = ?", append(args, f.Status)
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		from, args = from+" AND (x.name LIKE ? OR x.email LIKE ? OR x.phone LIKE ?)", append(args, like, like, like)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*)`+from, args...); err != nil {
		return nil, 0, err
	}
	out := []CustomerRow{}
	err := s.list(ctx, &out, `SELECT x.*`+from+` ORDER BY `+CustomerSorts[f.Sort]+` LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	return out, total, err
}

func (s *Store) CustomerRowByID(ctx context.Context, id int64) (c CustomerRow, err error) {
	return c, s.get(ctx, &c, `SELECT x.* FROM (`+customerRows+`) x WHERE x.id = ?`, id)
}
