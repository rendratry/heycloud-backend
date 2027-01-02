package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func bundleColumns(p *domain.Package) {
	p.BundleLandingID, p.BundleBackendID, p.BundleDBID = nil, nil, nil
	if b := p.Bundle; b != nil {
		p.BundleLandingID, p.BundleBackendID, p.BundleDBID = &b.LandingPageID, &b.BackendID, &b.DatabaseID
	}
}

func readBundle(p *domain.Package) {
	if p.BundleLandingID != nil && p.BundleBackendID != nil && p.BundleDBID != nil {
		p.Bundle = &domain.Bundle{LandingPageID: *p.BundleLandingID, BackendID: *p.BundleBackendID, DatabaseID: *p.BundleDBID}
	}
}

func (s *Store) CreatePackage(ctx context.Context, p *domain.Package) (err error) {
	p.CreatedAt = Now()
	bundleColumns(p)
	p.ID, err = s.insert(ctx, `INSERT INTO packages
		(product, slug, name, name_en, description, description_en, price_monthly_idr, price_yearly_idr, features, target_node_tag,
		 bundle_landing_page_id, bundle_backend_id, bundle_database_id, is_active, created_at)
		VALUES (:product, :slug, :name, :name_en, :description, :description_en, :price_monthly_idr, :price_yearly_idr, :features, :target_node_tag,
		 :bundle_landing_page_id, :bundle_backend_id, :bundle_database_id, :is_active, :created_at)`, p)
	return err
}

// UpdatePackage leaves the product out: services were already sold as it. When
// it lowers the storage, existing services and databases keep what they had.
func (s *Store) UpdatePackage(ctx context.Context, p *domain.Package) error {
	return s.InTx(ctx, func(tx *Store) error { return tx.updatePackage(ctx, p) })
}

func (s *Store) updatePackage(ctx context.Context, p *domain.Package) error {
	bundleColumns(p)
	if _, err := s.exec(ctx, `UPDATE deployments d JOIN packages p ON p.id = d.package_id
		SET d.storage_gb = GREATEST(d.storage_gb, CAST(p.features->>'$.storage_gb' AS DECIMAL(9,3)))
		WHERE p.id = ? AND CAST(p.features->>'$.storage_gb' AS DECIMAL(9,3)) > ?`, p.ID, p.Features.StorageGB); err != nil {
		return err
	}
	if _, err := s.exec(ctx, `UPDATE client_databases b JOIN packages p ON p.id = b.package_id
		SET b.storage_gb = GREATEST(b.storage_gb, COALESCE(CAST(p.features->>'$.storage_gb' AS DECIMAL(9,3)), 0)) WHERE p.id = ?`, p.ID); err != nil {
		return err
	}
	_, err := s.exec(ctx, `UPDATE packages SET slug = ?, name = ?, name_en = ?, description = ?, description_en = ?, price_monthly_idr = ?,
		price_yearly_idr = ?, features = ?, target_node_tag = ?, bundle_landing_page_id = ?, bundle_backend_id = ?,
		bundle_database_id = ?, is_active = ? WHERE id = ?`,
		p.Slug, p.Name, p.NameEN, p.Description, p.DescriptionEN, p.PriceMonthlyIDR, p.PriceYearlyIDR, p.Features, p.TargetNodeTag,
		p.BundleLandingID, p.BundleBackendID, p.BundleDBID, p.IsActive, p.ID)
	return err
}

func (s *Store) PackageByID(ctx context.Context, id int64) (p domain.Package, err error) {
	err = s.get(ctx, &p, `SELECT * FROM packages WHERE id = ?`, id)
	readBundle(&p)
	return p, err
}

func (s *Store) Packages(ctx context.Context, activeOnly bool) ([]domain.Package, error) {
	out := []domain.Package{}
	err := s.list(ctx, &out, `SELECT * FROM packages WHERE is_active OR NOT ? ORDER BY product, price_monthly_idr, id`, activeOnly)
	for i := range out {
		readBundle(&out[i])
	}
	return out, err
}
