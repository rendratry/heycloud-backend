package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

type MiningRow struct {
	domain.MiningCase
	SiteName         string                  `db:"site_name" json:"site_name"`
	TemplateType     string                  `db:"template_type" json:"template_type"`
	RepoOrImage      string                  `db:"repo_or_image" json:"repo_or_image"`
	DeploymentStatus domain.DeploymentStatus `db:"deployment_status" json:"deployment_status"`
	// StillSuspended is false once staff brought the service back.
	StillSuspended bool    `db:"still_suspended" json:"still_suspended"`
	UserID         int64   `db:"user_id" json:"user_id"`
	UserName       string  `db:"user_name" json:"user_name"`
	UserEmail      string  `db:"user_email" json:"user_email"`
	NodeName       *string `db:"node_name" json:"node_name"`
	ResolvedByName *string `db:"resolved_by_name" json:"resolved_by_name"`
}

const miningRows = `SELECT m.*, d.site_name, d.template_type, d.repo_or_image, d.status AS deployment_status,
	d.status = 'suspended' AND d.suspended_mining AS still_suspended,
	d.user_id, u.name AS user_name, u.email AS user_email, n.name AS node_name, r.name AS resolved_by_name
	FROM mining_cases m JOIN deployments d ON d.id = m.deployment_id JOIN users u ON u.id = d.user_id
	LEFT JOIN vps_nodes n ON n.id = d.vps_node_id LEFT JOIN users r ON r.id = m.resolved_by`

func (s *Store) OpenMiningCases(ctx context.Context) ([]MiningRow, error) {
	out := []MiningRow{}
	return out, s.list(ctx, &out, miningRows+` WHERE m.status = 'open' ORDER BY m.level = 'certain' DESC, m.detected_at DESC, m.id DESC`)
}

func (s *Store) ResolvedMiningCases(ctx context.Context, limit int) ([]MiningRow, error) {
	out := []MiningRow{}
	return out, s.list(ctx, &out, miningRows+` WHERE m.status <> 'open' ORDER BY m.resolved_at DESC, m.id DESC LIMIT ?`, limit)
}

func (s *Store) MiningCaseByID(ctx context.Context, id int64) (m MiningRow, err error) {
	return m, s.get(ctx, &m, miningRows+` WHERE m.id = ?`, id)
}

func (s *Store) CountOpenMiningCases(ctx context.Context) (n int, err error) {
	return n, s.get(ctx, &n, `SELECT COUNT(*) FROM mining_cases WHERE status = 'open'`)
}

// MiningCasesOf lists the open case of a deployment, and those that staff
// called safe since then.
func (s *Store) MiningCasesOf(ctx context.Context, deploymentID, safeSince int64) (out []domain.MiningCase, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM mining_cases WHERE deployment_id = ?
		AND (status = 'open' OR status = 'safe' AND resolved_at >= ?) ORDER BY id`, deploymentID, safeSince)
}

func (s *Store) CreateMiningCase(ctx context.Context, m *domain.MiningCase) (err error) {
	m.ID, err = s.insert(ctx, `INSERT INTO mining_cases (deployment_id, level, signals, detected_at, last_seen_at)
		VALUES (:deployment_id, :level, :signals, :detected_at, :last_seen_at)`, m)
	return err
}

func (s *Store) UpdateMiningCase(ctx context.Context, m domain.MiningCase) error {
	_, err := s.exec(ctx, `UPDATE mining_cases SET level = ?, signals = ?, last_seen_at = ? WHERE id = ? AND status = 'open'`,
		m.Level, m.Signals, m.LastSeenAt, m.ID)
	return err
}

// ResolveMiningCase returns false when it was not open anymore.
func (s *Store) ResolveMiningCase(ctx context.Context, id int64, status string, by int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE mining_cases SET status = ?, resolved_at = ?, resolved_by = ? WHERE id = ? AND status = 'open'`, status, Now(), by, id)
	return n > 0, err
}

// BlameMining turns another suspension into one for mining, so that a payment
// does not lift it.
func (s *Store) BlameMining(ctx context.Context, deploymentID int64) (bool, error) {
	n, err := s.exec(ctx, `UPDATE deployments SET suspended_unpaid = FALSE, suspended_mining = TRUE, updated_at = ? WHERE id = ? AND status = 'suspended'`,
		Now(), deploymentID)
	return n > 0, err
}
