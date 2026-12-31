package repository

import (
	"context"
	"slices"
	"strings"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// SaveVisits stores what a node counted. Counts never go down, so a node that
// lost its own does not erase the ones that are here. Services that no longer
// exist are skipped.
func (s *Store) SaveVisits(ctx context.Context, nodeID int64, visits []domain.DayVisits) error {
	for part := range slices.Chunk(visits, 500) {
		args := []any{nodeID}
		for _, v := range part {
			args = append(args, v.DeploymentID, v.Day, v.Visitors, v.PageViews)
		}
		rows := strings.TrimSuffix(strings.Repeat("ROW(?, ?, ?, ?), ", len(part)), ", ")
		if _, err := s.exec(ctx, `INSERT INTO site_visits (deployment_id, day, vps_node_id, visitors, page_views)
			SELECT d.id, v.day, ?, v.visitors, v.page_views
			FROM (VALUES `+rows+`) AS v (deployment_id, day, visitors, page_views) JOIN deployments d ON d.id = v.deployment_id
			ON DUPLICATE KEY UPDATE visitors = GREATEST(site_visits.visitors, v.visitors), page_views = GREATEST(site_visits.page_views, v.page_views)`, args...); err != nil {
			return err
		}
	}
	return nil
}

type VisitDay struct {
	Day       int64 `db:"day" json:"day"`
	Visitors  int64 `db:"visitors" json:"visitors"`
	PageViews int64 `db:"page_views" json:"page_views"`
}

// Visits lists the days from since on that had visitors, oldest first.
func (s *Store) Visits(ctx context.Context, deploymentID, since int64) ([]VisitDay, error) {
	out := []VisitDay{}
	return out, s.list(ctx, &out, `SELECT day, CAST(SUM(visitors) AS SIGNED) AS visitors, CAST(SUM(page_views) AS SIGNED) AS page_views
		FROM site_visits WHERE deployment_id = ? AND day >= ? GROUP BY day ORDER BY day`, deploymentID, since)
}
