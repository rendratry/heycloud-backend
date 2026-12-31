package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// orderOf is the order that an invoice i belongs to: itself, or the one that it
// renews or upgrades.
const orderOf = `COALESCE(i.renewal_of, i.upgrade_of, i.id)`

func (s *Store) CreateOrderItem(ctx context.Context, i domain.OrderItem) error {
	_, err := s.insert(ctx, `INSERT INTO order_items (invoice_id, product, package_id, replaces_id, addon_id, amount, name, name_en, price_idr)
		VALUES (:invoice_id, :product, :package_id, :replaces_id, :addon_id, :amount, :name, :name_en, :price_idr)`, i)
	return err
}

// OrderItems returns the packages and add-ons of each invoice, packages
// first.
func (s *Store) OrderItems(ctx context.Context, invoiceIDs ...int64) (map[int64][]domain.OrderItem, error) {
	return s.orderItems(ctx, "", invoiceIDs)
}

func (s *Store) orderItems(ctx context.Context, condition string, invoiceIDs []int64) (map[int64][]domain.OrderItem, error) {
	out := map[int64][]domain.OrderItem{}
	if len(invoiceIDs) == 0 {
		return out, nil
	}
	query, args, err := in(`SELECT * FROM order_items WHERE invoice_id IN (?)`+condition+` ORDER BY invoice_id, product, id`, invoiceIDs)
	if err != nil {
		return nil, err
	}
	var rows []domain.OrderItem
	if err := s.list(ctx, &rows, query, args...); err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.InvoiceID] = append(out[r.InvoiceID], r)
	}
	return out, nil
}

// ReplaceOrderItem gives an order the package of a paid upgrade.
func (s *Store) ReplaceOrderItem(ctx context.Context, orderID int64, to domain.OrderItem) error {
	_, err := s.exec(ctx, `UPDATE order_items SET package_id = ?, name = ?, name_en = ?, price_idr = ? WHERE invoice_id = ? AND product = ?`,
		to.PackageID, to.Name, to.NameEN, to.PriceIDR, orderID, to.Product)
	return err
}

// ItemTerm returns when the paid term of one product of an order ends, or nil
// when nothing of it is in use.
func (s *Store) ItemTerm(ctx context.Context, orderID int64, product string) (expiresAt *int64, err error) {
	if product == domain.ProductDatabase || product == domain.ItemBackup {
		return expiresAt, s.get(ctx, &expiresAt, `SELECT MAX(expires_at) FROM client_databases WHERE invoice_id = ? AND status IN ('queued','active')`, orderID)
	}
	return expiresAt, s.get(ctx, &expiresAt, `SELECT MAX(expires_at) FROM deployments WHERE invoice_id = ? AND status NOT IN ('pending_payment','cancelled')`, orderID)
}

// OpenUpgrade is an unpaid upgrade invoice and what it is for.
type OpenUpgrade struct {
	InvoiceID int64  `db:"invoice_id"`
	Product   string `db:"product"`
}

func (s *Store) OpenUpgrades(ctx context.Context, orderID int64) (out []OpenUpgrade, err error) {
	return out, s.list(ctx, &out, `SELECT i.id AS invoice_id, x.product FROM invoices i JOIN order_items x ON x.invoice_id = i.id
		WHERE i.upgrade_of = ? AND i.status = 'unpaid' ORDER BY i.id DESC`, orderID)
}

// CancelUpgrades closes the unpaid upgrades of an order, because their price no
// longer fits. An empty product means all of them.
func (s *Store) CancelUpgrades(ctx context.Context, orderID int64, product string) (int64, error) {
	return s.exec(ctx, `UPDATE invoices i JOIN order_items x ON x.invoice_id = i.id SET i.status = 'cancelled'
		WHERE i.upgrade_of = ? AND i.status = 'unpaid' AND (? = '' OR x.product = ?)`, orderID, product, product)
}

// ResizeDeployment changes the package and remembers which one still runs. Pass
// the current package when only the database changes. MySQL applies SET
// clauses left to right.
func (s *Store) ResizeDeployment(ctx context.Context, id, packageID int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET resized_from = COALESCE(resized_from, package_id), package_id = ?, updated_at = ? WHERE id = ?`,
		packageID, Now(), id)
	return err
}

func (s *Store) ResizeDatabase(ctx context.Context, id, packageID int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET package_id = ?, updated_at = ? WHERE id = ?`, packageID, Now(), id)
	return err
}

// SizeDeployed records that these packages run now, unless another upgrade was
// paid in the meantime. databasePackageID is 0 without a database.
func (s *Store) SizeDeployed(ctx context.Context, id, packageID, databasePackageID int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments d LEFT JOIN client_databases c ON c.live_deployment_id = d.id AND c.status <> 'pending_payment'
		SET d.resized_from = NULL WHERE d.id = ? AND d.package_id = ? AND COALESCE(c.package_id, 0) = ?`, id, packageID, databasePackageID)
	return n > 0, err
}
