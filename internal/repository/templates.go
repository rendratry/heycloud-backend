package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// SiteTemplateRow adds how many sites use the template.
type SiteTemplateRow struct {
	domain.SiteTemplate
	Sites int `db:"sites" json:"sites"`
}

func (s *Store) CreateSiteTemplate(ctx context.Context, t *domain.SiteTemplate) (err error) {
	t.CreatedAt = Now()
	t.UpdatedAt = t.CreatedAt
	t.ID, err = s.insert(ctx, `INSERT INTO site_templates
		(name, description, html, fields, sample_name, sample, is_active, created_at, updated_at)
		VALUES (:name, :description, :html, :fields, :sample_name, :sample, :is_active, :created_at, :updated_at)`, t)
	return err
}

func (s *Store) UpdateSiteTemplate(ctx context.Context, t *domain.SiteTemplate) error {
	_, err := s.exec(ctx, `UPDATE site_templates SET name = ?, description = ?, html = ?, fields = ?, sample_name = ?, sample = ?,
		is_active = ?, updated_at = ? WHERE id = ?`,
		t.Name, t.Description, t.HTML, t.Fields, t.SampleName, t.Sample, t.IsActive, Now(), t.ID)
	return err
}

func (s *Store) SiteTemplateByID(ctx context.Context, id int64) (t domain.SiteTemplate, err error) {
	return t, s.get(ctx, &t, `SELECT * FROM site_templates WHERE id = ?`, id)
}

// SiteTemplates leaves the HTML out, because lists do not need it.
func (s *Store) SiteTemplates(ctx context.Context, activeOnly bool) ([]SiteTemplateRow, error) {
	out := []SiteTemplateRow{}
	return out, s.list(ctx, &out, `SELECT t.id, t.name, t.description, t.fields, t.sample_name, t.sample, t.is_active, t.created_at, t.updated_at,
		(SELECT COUNT(*) FROM deployments d WHERE d.template_id = t.id AND d.status <> 'cancelled') AS sites
		FROM site_templates t WHERE t.is_active OR NOT ? ORDER BY t.id`, activeOnly)
}

// DeleteSiteTemplate fails with IsReferenced while a site uses the template.
// Cancelled orders never return, so they do not count.
func (s *Store) DeleteSiteTemplate(ctx context.Context, id int64) error {
	return s.InTx(ctx, func(tx *Store) error {
		if _, err := tx.exec(ctx, `UPDATE deployments SET template_id = NULL WHERE template_id = ? AND status = 'cancelled'`, id); err != nil {
			return err
		}
		_, err := tx.exec(ctx, `DELETE FROM site_templates WHERE id = ?`, id)
		return err
	})
}

// AdoptLegacyPages links sites ordered before templates lived in the database.
func (s *Store) AdoptLegacyPages(ctx context.Context, companyProfile, productCatalog int64) error {
	for legacy, id := range map[string]int64{"company_profile": companyProfile, "product_catalog": productCatalog} {
		if _, err := s.exec(ctx, `UPDATE deployments SET template_type = 'page', template_id = ? WHERE template_type = ?`, id, legacy); err != nil {
			return err
		}
	}
	return nil
}

// SeededTemplates lists the built-in templates this installation has received,
// including those that staff deleted since.
func (s *Store) SeededTemplates(ctx context.Context) ([]string, error) {
	out := []string{}
	return out, s.list(ctx, &out, `SELECT slug FROM seeded_templates`)
}

func (s *Store) MarkTemplateSeeded(ctx context.Context, slug string) error {
	_, err := s.exec(ctx, `INSERT INTO seeded_templates (slug, created_at) VALUES (?, ?)`, slug, Now())
	return err
}
