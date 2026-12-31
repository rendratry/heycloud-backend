package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// Addons lists what is sold of one kind, or everything for "".
func (s *Store) Addons(ctx context.Context, kind string, activeOnly bool) ([]domain.Addon, error) {
	out := []domain.Addon{}
	return out, s.list(ctx, &out, `SELECT * FROM addons WHERE (? = '' OR kind = ?) AND (is_active OR NOT ?) ORDER BY kind, amount, price_monthly_idr, id`, kind, kind, activeOnly)
}

func (s *Store) AddonByID(ctx context.Context, id int64) (a domain.Addon, err error) {
	return a, s.get(ctx, &a, `SELECT * FROM addons WHERE id = ?`, id)
}

func (s *Store) CreateAddon(ctx context.Context, a *domain.Addon) (err error) {
	a.CreatedAt = Now()
	a.UpdatedAt = a.CreatedAt
	a.ID, err = s.insert(ctx, `INSERT INTO addons (kind, amount, price_monthly_idr, price_yearly_idr, is_active, created_at, updated_at)
		VALUES (:kind, :amount, :price_monthly_idr, :price_yearly_idr, :is_active, :created_at, :updated_at)`, a)
	return err
}

// UpdateAddon leaves the kind out: clients already bought it as that.
func (s *Store) UpdateAddon(ctx context.Context, a domain.Addon) error {
	_, err := s.exec(ctx, `UPDATE addons SET amount = ?, price_monthly_idr = ?, price_yearly_idr = ?, is_active = ?, updated_at = ? WHERE id = ?`,
		a.Amount, a.PriceMonthlyIDR, a.PriceYearlyIDR, a.IsActive, Now(), a.ID)
	return err
}

// SetOrderAddon stores all that an order has of one add-on.
func (s *Store) SetOrderAddon(ctx context.Context, i domain.OrderItem) error {
	_, err := s.exec(ctx, `INSERT INTO order_items (invoice_id, product, amount, name, name_en, price_idr) VALUES (?, ?, ?, ?, ?, ?) AS new
		ON DUPLICATE KEY UPDATE amount = new.amount, name = new.name, name_en = new.name_en, price_idr = new.price_idr`,
		i.InvoiceID, i.Product, i.Amount, i.Name, i.NameEN, i.PriceIDR)
	return err
}

// EndAddon decides whether an add-on leaves the order at the next renewal.
func (s *Store) EndAddon(ctx context.Context, orderID int64, product string, ends bool) error {
	_, err := s.exec(ctx, `UPDATE order_items SET ends = ? WHERE invoice_id = ? AND product = ?`, ends, orderID, product)
	return err
}

// RenewalItems is OrderItems without the add-ons that end.
func (s *Store) RenewalItems(ctx context.Context, orderIDs ...int64) (map[int64][]domain.OrderItem, error) {
	return s.orderItems(ctx, ` AND NOT ends`, orderIDs)
}

func (s *Store) DropEndedAddons(ctx context.Context, orderID int64) error {
	_, err := s.exec(ctx, `DELETE FROM order_items WHERE invoice_id = ? AND ends`, orderID)
	return err
}

// SetExtraStorage is about the website or the backend of an order.
func (s *Store) SetExtraStorage(ctx context.Context, orderID int64, product string, gb int) error {
	_, err := s.exec(ctx, `UPDATE deployments SET extra_storage_gb = ?, updated_at = ?
		WHERE invoice_id = ? AND (template_type IN ('docker_app','git_app','zip_app')) = ?`, gb, Now(), orderID, product == domain.ItemAppStorage)
	return err
}

// EndExtraStorage keeps what was paid for until the term is over.
func (s *Store) EndExtraStorage(ctx context.Context, orderID int64, product string, at int64) error {
	_, err := s.exec(ctx, `UPDATE deployments SET extra_storage_ends_at = ?, updated_at = ?
		WHERE invoice_id = ? AND (template_type IN ('docker_app','git_app','zip_app')) = ?`, at, Now(), orderID, product == domain.ItemAppStorage)
	return err
}

func (s *Store) EndedStorage(ctx context.Context, now int64) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT id FROM deployments WHERE extra_storage_ends_at <= ?`, now)
}

// DropExtraStorage reports whether there was any to drop.
func (s *Store) DropExtraStorage(ctx context.Context, id, now int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET extra_storage_gb = 0, extra_storage_ends_at = NULL, updated_at = ? WHERE id = ? AND extra_storage_ends_at <= ?`, now, id, now)
	return n > 0, err
}

func (s *Store) CreatePhoto(ctx context.Context, p domain.Photo) error {
	_, err := s.exec(ctx, `INSERT INTO site_photos (name, deployment_id, size_bytes, created_at) VALUES (?, ?, ?, ?)`, p.Name, p.DeploymentID, p.SizeBytes, Now())
	return err
}

func (s *Store) PhotosOf(ctx context.Context, deploymentID int64) (out []domain.Photo, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM site_photos WHERE deployment_id = ? ORDER BY created_at, name`, deploymentID)
}

func (s *Store) DeletePhotos(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	query, args, err := in(`DELETE FROM site_photos WHERE name IN (?)`, names)
	if err == nil {
		_, err = s.exec(ctx, query, args...)
	}
	return err
}

// SitesWithOldPhotos lists the services with photos from before a time.
func (s *Store) SitesWithOldPhotos(ctx context.Context, before int64) (ids []int64, err error) {
	return ids, s.list(ctx, &ids, `SELECT DISTINCT deployment_id FROM site_photos WHERE created_at < ?`, before)
}

func (s *Store) PhotoNames(ctx context.Context) (out []string, err error) {
	return out, s.list(ctx, &out, `SELECT name FROM site_photos`)
}
