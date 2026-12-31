package repository

import (
	"context"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// backupSubjects are all databases and files that can have backups. What can be
// backed up runs and is complete. The data of a failed backend is still there.
// A suspended one does not change, so its last backup stays current.
const backupSubjects = `(
	SELECT 'database' AS content, b.deployment_id, b.vps_node_id AS node_id, b.restore_request, b.created_at, b.backup_days,
		d.status IN ('active', 'failed') AND NOT COALESCE(b.restore_request->'$.importing' = TRUE, FALSE) AS can_back_up
	FROM client_databases b JOIN deployments d ON d.id = b.deployment_id WHERE b.status = 'active'
	UNION ALL
	SELECT 'files', d.id, d.files_node_id, d.files_restore, d.files_created_at, 0,
		d.status IN ('active', 'failed') AND NOT COALESCE(d.files_restore->'$.importing' = TRUE, FALSE)
	FROM deployments d WHERE d.files_node_id IS NOT NULL) x`

// ofSubject joins the backups k of a subject x.
const ofSubject = `k.deployment_id = x.deployment_id AND k.content = x.content`

// QueueDueBackups queues one scheduled backup for everything that has none
// since the time given. Failures are repeated half an hour apart, at most five
// times.
func (s *Store) QueueDueBackups(ctx context.Context, since int64) error {
	now := Now()
	_, err := s.exec(ctx, `INSERT INTO backups (deployment_id, content, kind, created_at)
		SELECT x.deployment_id, x.content, 'scheduled', ? FROM `+backupSubjects+`
		WHERE x.can_back_up AND NOT EXISTS (SELECT 1 FROM backups k WHERE `+ofSubject+` AND (k.status IN ('queued', 'running')
			OR k.unchanged_at >= ? OR k.kind = 'scheduled' AND k.created_at >= ? AND (k.status = 'ready' OR k.finished_at > ?)))
		AND (SELECT COUNT(*) FROM backups k WHERE `+ofSubject+` AND k.kind = 'scheduled'
			AND k.created_at >= ? AND k.status = 'failed') < 6`, now, since, since, now-30*60_000, since)
	return err
}

// QueueManualBackups backs up everything a deployment has. It reports false
// when all of it is already waiting or running.
func (s *Store) QueueManualBackups(ctx context.Context, deploymentID int64) (bool, error) {
	n, err := s.exec(ctx, `INSERT INTO backups (deployment_id, content, kind, created_at)
		SELECT x.deployment_id, x.content, 'manual', ? FROM `+backupSubjects+` WHERE x.deployment_id = ? AND x.can_back_up AND NOT EXISTS
			(SELECT 1 FROM backups k WHERE `+ofSubject+` AND k.status IN ('queued', 'running'))`, Now(), deploymentID)
	return n > 0, err
}

type QueuedBackup struct {
	domain.Backup
	NodeID int64 `db:"node_id"`
}

// QueuedBackups lists the backups that can run now, those people asked for first.
func (s *Store) QueuedBackups(ctx context.Context) (out []QueuedBackup, err error) {
	return out, s.list(ctx, &out, `SELECT k.*, x.node_id FROM backups k JOIN `+backupSubjects+` ON `+ofSubject+`
		WHERE k.status = 'queued' AND x.can_back_up ORDER BY k.kind = 'scheduled', k.id`)
}

// CanBackUp repeats the check of QueuedBackups for one deployment. Without
// content it asks for anything that can be backed up.
func (s *Store) CanBackUp(ctx context.Context, deploymentID int64, content string) (ok bool, err error) {
	return ok, s.get(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM `+backupSubjects+` WHERE x.deployment_id = ? AND ? IN ('', x.content) AND x.can_back_up)`,
		deploymentID, content)
}

func (s *Store) CreateBackup(ctx context.Context, b *domain.Backup) (err error) {
	b.CreatedAt = Now()
	b.ID, err = s.insert(ctx, `INSERT INTO backups (deployment_id, content, kind, status, created_at)
		VALUES (:deployment_id, :content, :kind, :status, :created_at)`, b)
	return err
}

// LatestBackup returns the newest regular backup that can be restored.
func (s *Store) LatestBackup(ctx context.Context, deploymentID int64, content string) (b domain.Backup, err error) {
	return b, s.get(ctx, &b, `SELECT * FROM backups WHERE deployment_id = ? AND content = ? AND status = 'ready' AND kind <> 'before_restore'
		ORDER BY id DESC LIMIT 1`, deploymentID, content)
}

// BackupUnchanged drops a queued backup because the latest one still holds the
// current files.
func (s *Store) BackupUnchanged(ctx context.Context, latestID, queuedID int64) error {
	return s.InTx(ctx, func(tx *Store) error {
		if _, err := tx.exec(ctx, `UPDATE backups SET unchanged_at = ? WHERE id = ?`, Now(), latestID); err != nil {
			return err
		}
		return tx.DeleteBackup(ctx, queuedID)
	})
}

func (s *Store) BackupStarted(ctx context.Context, id int64, key string) error {
	_, err := s.exec(ctx, `UPDATE backups SET status = 'running', storage_key = ?, started_at = ? WHERE id = ?`, key, Now(), id)
	return err
}

func (s *Store) BackupFinished(ctx context.Context, id, size int64, fingerprint string) error {
	_, err := s.exec(ctx, `UPDATE backups SET status = 'ready', size_bytes = ?, fingerprint = ?, finished_at = ? WHERE id = ?`, size, fingerprint, Now(), id)
	return err
}

func (s *Store) BackupFailed(ctx context.Context, id int64, message string) error {
	if r := []rune(message); len(r) > 1000 {
		message = string(r[:1000])
	}
	_, err := s.exec(ctx, `UPDATE backups SET status = 'failed', error = ?, finished_at = ? WHERE id = ?`, message, Now(), id)
	return err
}

// RunningBackups lists what a previous process did not finish.
func (s *Store) RunningBackups(ctx context.Context) (out []domain.Backup, err error) {
	return out, s.list(ctx, &out, `SELECT * FROM backups WHERE status = 'running'`)
}

func (s *Store) BackupByID(ctx context.Context, id int64) (b domain.Backup, err error) {
	return b, s.get(ctx, &b, `SELECT * FROM backups WHERE id = ?`, id)
}

// Backups lists the newest first.
func (s *Store) Backups(ctx context.Context, deploymentID int64) ([]domain.Backup, error) {
	out := []domain.Backup{}
	return out, s.list(ctx, &out, `SELECT * FROM backups WHERE deployment_id = ?
		ORDER BY COALESCE(started_at, created_at) DESC, id DESC LIMIT 200`, deploymentID)
}

// ClientBackups lists those that a client can restore, newest first. Backups of
// the database are only for clients with the add-on.
func (s *Store) ClientBackups(ctx context.Context, deploymentID int64, databases bool) ([]domain.Backup, error) {
	out := []domain.Backup{}
	return out, s.list(ctx, &out, `SELECT * FROM backups WHERE deployment_id = ? AND status = 'ready' AND (content <> 'database' OR ?)
		ORDER BY started_at DESC, id DESC LIMIT 200`, deploymentID, databases)
}

// OldBackups lists what can be deleted: backups whose state of the data ended
// more than the given days ago. Databases with the backup add-on keep theirs as
// long as was paid for. The newest regular one of everything stays, whatever its
// age, and so does one that is being restored.
func (s *Store) OldBackups(ctx context.Context, databaseDays, filesDays int) (out []domain.Backup, err error) {
	return out, s.list(ctx, &out, `SELECT k.* FROM backups k LEFT JOIN `+backupSubjects+` ON `+ofSubject+`
		WHERE GREATEST(k.created_at, COALESCE(k.unchanged_at, 0)) < ? - 86400000 * IF(k.content = 'files', ?, GREATEST(?, COALESCE(x.backup_days, 0))) AND k.status IN ('ready', 'failed')
		AND k.id <> COALESCE((SELECT MAX(n.id) FROM backups n WHERE n.deployment_id = k.deployment_id AND n.content = k.content
			AND n.status = 'ready' AND n.kind <> 'before_restore'), 0)
		AND k.id <> COALESCE(x.restore_request->'$.backup_id', 0)
		ORDER BY k.id LIMIT 200`, Now(), filesDays, databaseDays)
}

func (s *Store) DeleteBackup(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, `DELETE FROM backups WHERE id = ?`, id)
	return err
}

// SetRestore saves the request of a restore; nil ends it.
func (s *Store) SetRestore(ctx context.Context, deploymentID int64, content string, r *domain.Restore) error {
	query := `UPDATE client_databases SET restore_request = ?, updated_at = ? WHERE live_deployment_id = ?`
	if content == domain.ContentFiles {
		query = `UPDATE deployments SET files_restore = ?, updated_at = ? WHERE id = ?`
	}
	_, err := s.exec(ctx, query, r, Now(), deploymentID)
	return err
}

// DropRestore forgets a restore onto another node when the backend returns to
// the node that still holds its data.
func (s *Store) DropRestore(ctx context.Context, deploymentID, nodeID int64) error {
	_, err := s.exec(ctx, `UPDATE client_databases SET restore_request = NULL WHERE live_deployment_id = ? AND vps_node_id = ?
		AND restore_request->'$.importing' = FALSE`, deploymentID, nodeID)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `UPDATE deployments SET files_restore = NULL WHERE id = ? AND files_node_id = ?
		AND files_restore->'$.importing' = FALSE`, deploymentID, nodeID)
	return err
}

// ProtectedData is a database, or the files of a backend, with the state of its
// backups.
type ProtectedData struct {
	DeploymentID int64   `db:"deployment_id" json:"deployment_id"`
	Content      string  `db:"content" json:"content"`
	SiteName     string  `db:"site_name" json:"site_name"`
	Subdomain    *string `db:"subdomain" json:"-"`
	Status       string  `db:"status" json:"status"`
	UserName     string  `db:"user_name" json:"user_name"`
	UserEmail    string  `db:"user_email" json:"user_email"`
	NodeID       int64   `db:"vps_node_id" json:"vps_node_id"`
	NodeName     string  `db:"node_name" json:"node_name"`
	// BackupDays is what the client paid for. 0 means that only staff can use the
	// backups of the database. Files have no add-on.
	BackupDays int `db:"backup_days" json:"backup_days"`
	// LastBackupAt and LastSizeBytes describe the newest usable backup. It is
	// the last time that the backup was found to be current.
	LastBackupAt  *int64 `db:"last_backup_at" json:"last_backup_at"`
	LastSizeBytes *int64 `db:"last_size_bytes" json:"last_size_bytes"`
	// LastError is set when the attempt after it failed.
	LastError string `db:"last_error" json:"last_error"`
	IsBusy    bool   `db:"is_busy" json:"is_busy"`
	// IsLate means a daily backup is missing.
	IsLate bool `db:"is_late" json:"is_late"`
}

const protectedData = `SELECT x.deployment_id, x.content, d.site_name, d.subdomain, d.status, u.name AS user_name, u.email AS user_email,
	x.node_id AS vps_node_id, n.name AS node_name, x.backup_days, GREATEST(r.started_at, COALESCE(r.unchanged_at, 0)) AS last_backup_at, r.size_bytes AS last_size_bytes,
	COALESCE(f.error, '') AS last_error,
	EXISTS (SELECT 1 FROM backups k WHERE ` + ofSubject + ` AND k.status IN ('queued', 'running')) AS is_busy,
	d.status IN ('active', 'failed') AND COALESCE(GREATEST(r.started_at, COALESCE(r.unchanged_at, 0)), x.created_at) < ? AS is_late
	FROM ` + backupSubjects + `
	JOIN deployments d ON d.id = x.deployment_id
	JOIN users u ON u.id = d.user_id
	JOIN vps_nodes n ON n.id = x.node_id
	LEFT JOIN backups r ON r.id = (SELECT MAX(k.id) FROM backups k WHERE ` + ofSubject + `
		AND k.status = 'ready' AND k.kind <> 'before_restore')
	LEFT JOIN backups f ON f.id = (SELECT MAX(k.id) FROM backups k WHERE ` + ofSubject + `
		AND k.status = 'failed' AND k.kind <> 'before_restore' AND k.finished_at > COALESCE(GREATEST(r.started_at, COALESCE(r.unchanged_at, 0)), 0))`

// ProtectedData puts what needs attention first.
func (s *Store) ProtectedData(ctx context.Context, lateBefore int64, search string, limit, offset int) ([]ProtectedData, int, error) {
	from, args := `(`+protectedData+`) y`, []any{lateBefore}
	if search != "" {
		like := "%" + escapeLike(search) + "%"
		from += ` WHERE y.site_name LIKE ? OR y.subdomain LIKE ? OR y.user_name LIKE ? OR y.user_email LIKE ? OR y.node_name LIKE ?`
		args = append(args, like, like, like, like, like)
	}
	var total int
	if err := s.get(ctx, &total, `SELECT COUNT(*) FROM `+from, args...); err != nil {
		return nil, 0, err
	}
	out := []ProtectedData{}
	return out, total, s.list(ctx, &out, `SELECT * FROM `+from+` ORDER BY y.is_late DESC, y.last_error <> '' DESC, y.last_backup_at, y.deployment_id, y.content
		LIMIT ? OFFSET ?`, append(args, limit, offset)...)
}

type BackupTotals struct {
	Databases int `db:"databases" json:"databases"`
	// Files counts the backends that keep files.
	Files     int   `db:"files" json:"files"`
	Late      int   `db:"late" json:"late"`
	SizeBytes int64 `db:"size_bytes" json:"size_bytes"`
}

func (s *Store) BackupTotals(ctx context.Context, lateBefore int64) (t BackupTotals, err error) {
	return t, s.get(ctx, &t, `SELECT COALESCE(SUM(y.content = 'database'), 0) AS `+"`databases`"+`, COALESCE(SUM(y.content = 'files'), 0) AS files,
		COALESCE(SUM(y.is_late), 0) AS late, (SELECT COALESCE(SUM(size_bytes), 0) FROM backups WHERE status = 'ready') AS size_bytes
		FROM (`+protectedData+`) y`, lateBefore)
}
