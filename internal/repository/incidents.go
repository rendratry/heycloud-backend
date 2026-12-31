package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

type IncidentRow struct {
	domain.Incident
	NodeName string  `db:"node_name" json:"node_name"`
	SiteName *string `db:"site_name" json:"site_name"`
}

const incidentRows = `SELECT i.*, n.name AS node_name, d.site_name
	FROM incidents i JOIN vps_nodes n ON n.id = i.vps_node_id LEFT JOIN deployments d ON d.id = i.deployment_id`

// OpenIncidents puts servers first, because they explain the websites.
func (s *Store) OpenIncidents(ctx context.Context) ([]IncidentRow, error) {
	out := []IncidentRow{}
	return out, s.list(ctx, &out, incidentRows+` WHERE i.ended_at IS NULL ORDER BY i.deployment_id IS NOT NULL, i.started_at, i.id`)
}

func (s *Store) EndedIncidents(ctx context.Context, limit int) ([]IncidentRow, error) {
	out := []IncidentRow{}
	return out, s.list(ctx, &out, incidentRows+` WHERE i.ended_at IS NOT NULL ORDER BY i.ended_at DESC, i.id DESC LIMIT ?`, limit)
}

func (s *Store) CreateIncident(ctx context.Context, i *domain.Incident) (err error) {
	i.ID, err = s.insert(ctx, `INSERT INTO incidents (vps_node_id, deployment_id, reason, started_at)
		VALUES (:vps_node_id, :deployment_id, :reason, :started_at)`, i)
	return err
}

func (s *Store) EndIncident(ctx context.Context, id, endedAt int64, recovered bool) error {
	_, err := s.exec(ctx, `UPDATE incidents SET ended_at = ?, is_recovered = ? WHERE id = ? AND ended_at IS NULL`, endedAt, recovered, id)
	return err
}

func (s *Store) SuperadminEmails(ctx context.Context) ([]string, error) {
	out := []string{}
	return out, s.list(ctx, &out, `SELECT email FROM users WHERE role = 'superadmin' AND is_active ORDER BY id`)
}
