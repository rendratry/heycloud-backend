package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (s *Store) CreatePackage(ctx context.Context, p *domain.Package) (err error) {
	p.CreatedAt = Now()
	p.ID, err = s.insert(ctx, `INSERT INTO packages
		(slug, name, description, price_monthly_idr, price_yearly_idr, features, target_node_tag, is_active, created_at)
		VALUES (:slug, :name, :description, :price_monthly_idr, :price_yearly_idr, :features, :target_node_tag, :is_active, :created_at)`, p)
	return err
}

func (s *Store) UpdatePackage(ctx context.Context, p *domain.Package) error {
	_, err := s.exec(ctx, `UPDATE packages SET slug = ?, name = ?, description = ?, price_monthly_idr = ?,
		price_yearly_idr = ?, features = ?, target_node_tag = ?, is_active = ? WHERE id = ?`,
		p.Slug, p.Name, p.Description, p.PriceMonthlyIDR, p.PriceYearlyIDR, p.Features, p.TargetNodeTag, p.IsActive, p.ID)
	return err
}

func (s *Store) PackageByID(ctx context.Context, id int64) (p domain.Package, err error) {
	return p, s.get(ctx, &p, `SELECT * FROM packages WHERE id = ?`, id)
}

func (s *Store) Packages(ctx context.Context, activeOnly bool) ([]domain.Package, error) {
	out := []domain.Package{}
	return out, s.list(ctx, &out, `SELECT * FROM packages WHERE is_active OR NOT ? ORDER BY price_monthly_idr, id`, activeOnly)
}
