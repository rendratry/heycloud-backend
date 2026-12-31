package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// canBackUp matches databases d that run and hold complete data. The database
// of a failed backend keeps running. A suspended one is stopped, so its last
// backup stays current.
const canBackUp = `b.status = 'active' AND d.status IN ('active', 'failed')
	AND NOT COALESCE(b.restore_request->'$.importing' = TRUE, FALSE)`

// QueueDueBackups queues one scheduled backup for every database that has none
// since the time given. Failures are repeated half an hour apart, at most five
// times.
func (s *Store) QueueDueBackups(ctx context.Context, since int64) error {
	now := Now()
	_, err := s.exec(ctx, `INSERT INTO database_backups (client_database_id, kind, created_at)
		SELECT b.id, 'scheduled', ? FROM client_databases b JOIN deployments d ON d.id = b.deployment_id
		WHERE `+canBackUp+` AND NOT EXISTS (SELECT 1 FROM database_backups k WHERE k.client_database_id = b.id AND (k.status IN ('queued', 'running')
			OR k.kind = 'scheduled' AND k.created_at >= ? AND (k.status = 'ready' OR k.finished_at > ?)))
		AND (SELECT COUNT(*) FROM database_backups k WHERE k.client_database_id = b.id AND k.kind = 'scheduled'
			AND k.created_at >= ? AND k.status = 'failed') < 6`, now, since, now-30*60_000, since)
	return err
}

// QueueManualBackup reports false when one is already waiting or running.
func (s *Store) QueueManualBackup(ctx context.Context, databaseID int64) (bool, error) {
	n, err := s.exec(ctx, `INSERT INTO database_backups (client_database_id, kind, created_at)
		SELECT id, 'manual', ? FROM client_databases b WHERE id = ? AND NOT EXISTS
			(SELECT 1 FROM database_backups k WHERE k.client_database_id = b.id AND k.status IN ('queued', 'running'))`, Now(), databaseID)
	return n > 0, err
}

type QueuedBackup struct {
	domain.Backup
	DeploymentID int64 `db:"deployment_id"`
	NodeID       int64 `db:"vps_node_id"`
}

// QueuedBackups lists the backups that can run now, those people asked for first.
func (s *Store) QueuedBackups(ctx context.Context) (out []QueuedBackup, err error) {
	return out, s.list(ctx, &out, `SELECT k.*, b.deployment_id, b.vps_node_id FROM database_backups k
		JOIN client_databases b ON b.id = k.client_database_id JOIN deployments d ON d.id = b.deployment_id
		WHERE k.status = 'queued' AND `+canBackUp+` ORDER BY k.kind = 'scheduled', k.id`)
}

// CanBackUp repeats the check of QueuedBackups for one database.
func (s *Store) CanBackUp(ctx context.Context, databaseID int64) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM client_databases b JOIN deployments d ON d.id = b.deployment_id
		WHERE b.id = ? AND `+canBackUp+`)`, databaseID)
}

func (s *Store) CreateBackup(ctx context.Context, b *domain.Backup) (err error) {
	b.CreatedAt = Now()
	b.ID, err = s.insert(ctx, `INSERT INTO database_backups (client_database_id, kind, status, created_at)
		VALUES (:client_database_id, :kind, :status, :created_at)`, b)
	return err
}

func (s *Store) BackupStarted(ctx context.Context, id int64, key string) error {
	_, err := s.exec(ctx, `UPDATE database_backups SET status = 'running', storage_key = ?, started_at = ? WHERE id = ?`, key, Now(), id)
	return err
}

func (s *Store) BackupFinished(ctx context.Context, id, size int64) error {
	_, err := s.exec(ctx, `UPDATE database_backups SET status = 'ready', size_bytes = ?, finished_at = ? WHERE id = ?`, size, Now(), id)
	return err
}

func (s *Store) BackupFailed(ctx context.Context, id int64, message string) error {
	if r := []rune(message); len(r) > 1000 {
		message = string(r[:1000])
	}
	_, err := s.exec(ctx, `UPDATE database_backups SET status = 'failed', error = ?, finished_at = ? WHERE id = ?`, message, Now(), id)
	return err
}

// RunningBackups lists what a previous process did not finish.
func (s *Store) RunningBackups(ctx context.Context) (out []domain.Backup, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM database_backups WHERE status = 'running'`)
}

func (s *Store) BackupByID(ctx context.Context, id int64) (b domain.Backup, err error) {
	return b, s.get(ctx, &b, `SELECT * FROM database_backups WHERE id = ?`, id)
}

// Backups lists the newest first. Clients only see those they can restore.
func (s *Store) Backups(ctx context.Context, databaseID int64, readyOnly bool) ([]domain.Backup, error) {
	out := []domain.Backup{}
	return out, s.list(ctx, &out, `SELECT * FROM database_backups WHERE client_database_id = ? AND (status = 'ready' OR NOT ?)
		ORDER BY COALESCE(started_at, created_at) DESC, id DESC LIMIT 200`, databaseID, readyOnly)
}

// OldBackups lists what can be deleted. The newest regular backup of every
// database stays, whatever its age, and so does one that is being restored.
func (s *Store) OldBackups(ctx context.Context, before int64) (out []domain.Backup, err error) {
	return out, s.list(ctx, &out, `SELECT k.* FROM database_backups k JOIN client_databases b ON b.id = k.client_database_id
		WHERE k.created_at < ? AND k.status IN ('ready', 'failed')
		AND k.id <> COALESCE((SELECT MAX(n.id) FROM database_backups n WHERE n.client_database_id = k.client_database_id
			AND n.status = 'ready' AND n.kind <> 'before_restore'), 0)
		AND k.id <> COALESCE(b.restore_request->'$.backup_id', 0)
		ORDER BY k.id LIMIT 200`, before)
}

func (s *Store) DeleteBackup(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `DELETE FROM database_backups WHERE id = ?`, id)
	return err
}

// SetRestore saves the request of a restore; nil ends it.
func (s *Store) SetRestore(ctx context.Context, databaseID int64, r *domain.Restore) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET restore_request = ?, updated_at = ? WHERE id = ?`, r, Now(), databaseID)
	return err
}

// DropRestore forgets a restore onto another node when the backend returns to
// the node that still holds its data.
func (s *Store) DropRestore(ctx context.Context, deploymentID, nodeID int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET restore_request = NULL WHERE live_deployment_id = ? AND vps_node_id = ?
		AND restore_request->'$.importing' = FALSE`, deploymentID, nodeID)
	return err
}

// ProtectedDatabase is a paid database with the state of its backups.
type ProtectedDatabase struct {
	DeploymentID int64   `db:"deployment_id" json:"deployment_id"`
	SiteName     string  `db:"site_name" json:"site_name"`
	Subdomain    *string `db:"subdomain" json:"-"`
	Status       string  `db:"status" json:"status"`
	UserName     string  `db:"user_name" json:"user_name"`
	UserEmail    string  `db:"user_email" json:"user_email"`
	NodeID       int64   `db:"vps_node_id" json:"vps_node_id"`
	NodeName     string  `db:"node_name" json:"node_name"`
	// LastBackupAt and LastSizeBytes describe the newest usable backup.
	LastBackupAt  *int64 `db:"last_backup_at" json:"last_backup_at"`
	LastSizeBytes *int64 `db:"last_size_bytes" json:"last_size_bytes"`
	// LastError is set when the attempt after it failed.
	LastError string `db:"last_error" json:"last_error"`
	IsBusy    bool   `db:"is_busy" json:"is_busy"`
	// IsLate means a daily backup is missing.
	IsLate bool `db:"is_late" json:"is_late"`
}

const protectedDatabases = `SELECT b.deployment_id, d.site_name, d.subdomain, d.status, u.name AS user_name, u.email AS user_email,
	b.vps_node_id, n.name AS node_name, r.started_at AS last_backup_at, r.size_bytes AS last_size_bytes, COALESCE(f.error, '') AS last_error,
	EXISTS (SELECT 1 FROM database_backups k WHERE k.client_database_id = b.id AND k.status IN ('queued', 'running')) AS is_busy,
	d.status IN ('active', 'failed') AND COALESCE(r.started_at, b.created_at) < ? AS is_late
	FROM client_databases b
	JOIN deployments d ON d.id = b.deployment_id
	JOIN users u ON u.id = d.user_id
	JOIN vps_nodes n ON n.id = b.vps_node_id
	LEFT JOIN database_backups r ON r.id = (SELECT MAX(k.id) FROM database_backups k WHERE k.client_database_id = b.id
		AND k.status = 'ready' AND k.kind <> 'before_restore')
	LEFT JOIN database_backups f ON f.id = (SELECT MAX(k.id) FROM database_backups k WHERE k.client_database_id = b.id
		AND k.status = 'failed' AND k.kind <> 'before_restore' AND k.finished_at > COALESCE(r.started_at, 0))
	WHERE b.status = 'active'`

// ProtectedDatabases puts the databases that need attention first.
func (s *Store) ProtectedDatabases(ctx context.Context, lateBefore int64, search string, limit, offset int) ([]ProtectedDatabase, int, error) {
	from, args := `(`+protectedDatabases+`) x`, []any{lateBefore}
	if search != "" {
		like := "%" + escapeLike(search) + "%"
		from += ` WHERE x.site_name LIKE ? OR x.subdomain LIKE ? OR x.user_name LIKE ? OR x.user_email LIKE ? OR x.node_name LIKE ?`
		args = append(args, like, like, like, like, like)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*) FROM `+from, args...); err != nil {
		return nil, 0, err
	}
	out := []ProtectedDatabase{}
	return out, total, s.list(ctx, &out, `SELECT * FROM `+from+` ORDER BY x.is_late DESC, x.last_error <> '' DESC, x.last_backup_at, x.deployment_id
		LIMIT ? OFFSET ?`, append(args, limit, offset)...)
}

type BackupTotals struct {
	Databases int   `db:"databases" json:"databases"`
	Late      int   `db:"late" json:"late"`
	SizeBytes int64 `db:"size_bytes" json:"size_bytes"`
}

func (s *Store) BackupTotals(ctx context.Context, lateBefore int64) (t BackupTotals, err error) {
	return t, s.get(ctx, &t, `SELECT COUNT(*) AS `+"`databases`"+`, COALESCE(SUM(x.is_late), 0) AS late,
		(SELECT COALESCE(SUM(size_bytes), 0) FROM database_backups WHERE status = 'ready') AS size_bytes FROM (`+protectedDatabases+`) x`, lateBefore)
}
