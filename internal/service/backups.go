package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/backup"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	backupHourWIB = 2
	backupTimeout = 2 * time.Hour
	// restoreTimeout covers reading the backup twice and importing it.
	restoreTimeout = 3 * time.Hour
	backupRecheck  = 5 * time.Minute
	backupWorkers  = 3
	// lateAfter leaves two hours for a night with many databases.
	lateAfter = 26 * time.Hour
)

var errBackupsOff = domain.E(domain.KindConflict, "backups_disabled", "no backup storage is configured")

// lastBackupTime is the latest 02:00 WIB before now.
func lastBackupTime(now time.Time) time.Time {
	now = now.In(wib)
	at := time.Date(now.Year(), now.Month(), now.Day(), backupHourWIB, 0, 0, 0, wib)
	if at.After(now) {
		at = at.AddDate(0, 0, -1)
	}
	return at
}

// LateBefore is the limit for the age of the newest backup.
func LateBefore() int64 { return time.Now().Add(-lateAfter).UnixMilli() }

func (s *Deployments) startBackups(ctx context.Context) error {
	interrupted, err := s.Store.RunningBackups(ctx)
	if err != nil {
		return err
	}
	for _, b := range interrupted {
		if err := s.Store.BackupFailed(ctx, b.ID, "interrupted by a server restart"); err != nil {
			return err
		}
	}
	s.wg.Go(func() {
		for _, b := range interrupted {
			s.discard(ctx, b.StorageKey)
		}
		every(ctx, backupRecheck, s.PlanBackups)
	})
	for range backupWorkers {
		s.wg.Go(func() {
			every(ctx, pickupInterval, func(ctx context.Context) error {
				for {
					if found, err := s.RunNextBackup(ctx); err != nil || !found {
						return err
					}
				}
			})
		})
	}
	return nil
}

// PlanBackups queues the daily backups and deletes the old ones.
func (s *Deployments) PlanBackups(ctx context.Context) error {
	if err := s.Store.EndBackupAddons(ctx); err != nil {
		return err
	}
	err := s.Store.QueueDueBackups(ctx, lastBackupTime(time.Now()).UnixMilli())
	old, listErr := s.Store.OldBackups(ctx, s.RetentionDays, s.FilesRetentionDays)
	for _, b := range old {
		if b.StorageKey != "" {
			if err := s.Backups.Delete(ctx, b.StorageKey); err != nil {
				return errors.Join(err, fmt.Errorf("delete an old backup: %w", err))
			}
		}
		if err := s.Store.DeleteBackup(ctx, b.ID); err != nil {
			return err
		}
	}
	return errors.Join(err, listErr)
}

func (s *Deployments) discard(ctx context.Context, key string) {
	if key == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := s.Backups.Delete(ctx, key); err != nil {
		slog.Warn("cannot delete an unfinished backup", "key", key, "error", err)
	}
}

// claimBackup picks a queued backup on a node that has none running, so that
// backups never load one server twice.
func (s *Deployments) claimBackup(ctx context.Context) (*repository.QueuedBackup, error) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	queued, err := s.Store.QueuedBackups(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range queued {
		if !s.backupNodes[b.NodeID] {
			if s.backupNodes == nil {
				s.backupNodes = map[int64]bool{}
			}
			s.backupNodes[b.NodeID] = true
			return &b, nil
		}
	}
	return nil, nil
}

// RunNextBackup reports false when nothing is left to do.
func (s *Deployments) RunNextBackup(ctx context.Context) (bool, error) {
	b, err := s.claimBackup(ctx)
	if err != nil || b == nil {
		return false, err
	}
	defer func() {
		s.backupMu.Lock()
		delete(s.backupNodes, b.NodeID)
		s.backupMu.Unlock()
	}()
	defer lock(&s.dataLocks, b.DeploymentID)()
	// A restore may have started before the lock was free.
	if ok, err := s.Store.CanBackUp(ctx, b.DeploymentID, b.Content); err != nil || !ok {
		return false, err
	}
	d, err := s.Store.DeploymentByID(ctx, b.DeploymentID)
	if err != nil {
		return false, err
	}
	if err := s.backUp(ctx, d, b.NodeID, b.Backup); err != nil && ctx.Err() == nil {
		s.logger(ctx, d.ID, &b.NodeID, domain.ActionBackup)(domain.LevelWarn, b.Content+" backup failed: "+err.Error(), false)
	}
	return ctx.Err() == nil, nil
}

// backUp fills one backup record, or drops a scheduled one when the files are
// still the same as in the latest backup. The caller holds the data lock.
func (s *Deployments) backUp(ctx context.Context, d domain.Deployment, nodeID int64, b domain.Backup) error {
	timed, cancel := context.WithTimeout(ctx, backupTimeout)
	defer cancel()
	_, target, err := s.target(timed, nodeID)
	state := ""
	if err == nil && b.Content == domain.ContentFiles {
		state, err = s.Executor.FilesState(timed, target, d.ID)
	}
	if err == nil && state != "" && b.Kind == domain.BackupScheduled {
		latest, err := s.Store.LatestBackup(ctx, d.ID, b.Content)
		if err == nil && latest.Fingerprint == state {
			return s.Store.BackupUnchanged(ctx, latest.ID, b.ID)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	folder := fmt.Sprint(d.ID)
	if d.Subdomain != nil {
		folder += "-" + *d.Subdomain
	}
	key := s.Backups.Key(b.Content, folder, time.Now())
	if err := s.Store.BackupStarted(ctx, b.ID, key); err != nil {
		return err
	}
	var size int64
	if err == nil {
		size, err = s.Backups.Save(timed, key, func(ctx context.Context, w io.Writer) error {
			if b.Content == domain.ContentFiles {
				return s.Executor.ExportFiles(ctx, target, d.ID, w)
			}
			return s.Executor.ExportDatabase(ctx, target, d.ID, w)
		})
	}
	// The outcome matters also when the process is shutting down.
	saved := context.WithoutCancel(ctx)
	if err == nil {
		if err = s.Store.BackupFinished(saved, b.ID, size, state); err == nil {
			return nil
		}
	}
	s.discard(ctx, key)
	if saveErr := s.Store.BackupFailed(saved, b.ID, err.Error()); saveErr != nil {
		slog.Error("cannot save a failed backup", "backup_id", b.ID, "error", saveErr)
	}
	return err
}

// protected is data of a deployment that can be restored: its installed
// database or its files.
type protected struct {
	content string
	nodeID  int64
	restore *domain.Restore
}

// protectedData lists what a deployment has. It is empty until the first
// deployment is done.
func protectedData(ctx context.Context, store *repository.Store, d domain.Deployment) (out []protected, err error) {
	db, err := store.DatabaseOf(ctx, d.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && db.Status == domain.DatabaseActive {
		out = append(out, protected{domain.ContentDatabase, *db.NodeID, db.Restore})
	}
	if d.FilesNodeID != nil {
		out = append(out, protected{domain.ContentFiles, *d.FilesNodeID, d.FilesRestore})
	}
	return out, nil
}

// ListBackups returns the backups of a deployment's database and files.
func (s *Deployments) ListBackups(ctx context.Context, deploymentID int64) ([]domain.Backup, error) {
	d, err := s.Store.DeploymentByID(ctx, deploymentID)
	if err != nil {
		return nil, orNotFound(err, "deployment")
	}
	data, err := protectedData(ctx, s.Store, d)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, domain.NotFound("database or files")
	}
	return s.Store.Backups(ctx, deploymentID)
}

// ClientBackups is what a client sees of their backups.
type ClientBackups struct {
	// DatabaseDays is how long the add-on keeps the backups of the database. 0
	// means that the client did not buy it, and null that there is no database.
	DatabaseDays *int
	Backups      []domain.Backup
}

func (s *Deployments) ClientBackups(ctx context.Context, d domain.Deployment) (out ClientBackups, err error) {
	db, err := s.Store.DatabaseOf(ctx, d.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if err == nil && db.Status == domain.DatabaseActive {
		out.DatabaseDays = &db.BackupDays
	} else if d.FilesNodeID == nil {
		return out, domain.NotFound("database or files")
	}
	out.Backups, err = s.Store.ClientBackups(ctx, d.ID, out.DatabaseDays != nil && *out.DatabaseDays > 0)
	return out, err
}

var errNoBackupAddOn = domain.E(domain.KindForbidden, "backup_addon_required", "backups of the database need the backup add-on")

// clientBackup returns one of ClientBackups.
func (s *Deployments) clientBackup(ctx context.Context, d domain.Deployment, id int64) (domain.Backup, repository.DatabaseRow, error) {
	var db repository.DatabaseRow
	b, err := s.Store.BackupByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (b.DeploymentID != d.ID || b.Status != domain.BackupReady) {
		err = domain.NotFound("backup")
	}
	if err != nil || b.Content != domain.ContentDatabase {
		return b, db, err
	}
	if db, err = s.Store.DatabaseOf(ctx, d.ID); err != nil {
		return b, db, orNotFound(err, "database")
	}
	if db.BackupDays == 0 {
		err = errNoBackupAddOn
	}
	return b, db, err
}

// RestoreForClient always keeps a copy of the current data. Only staff can skip
// that, or choose the node.
func (s *Deployments) RestoreForClient(ctx context.Context, d domain.Deployment, backupID int64) error {
	if s.Backups == nil {
		return errBackupsOff
	}
	if _, _, err := s.clientBackup(ctx, d, backupID); err != nil {
		return err
	}
	return s.Restore(ctx, d.ID, RestoreInput{BackupID: backupID})
}

// OpenBackup returns a dump of the database as a gzipped file, and a name for it.
// Reading fails at the point of the damage when the stored file is not complete.
func (s *Deployments) OpenBackup(ctx context.Context, d domain.Deployment, backupID int64) (name string, content io.ReadCloser, err error) {
	if s.Backups == nil {
		return "", nil, errBackupsOff
	}
	b, db, err := s.clientBackup(ctx, d, backupID)
	if err != nil {
		return "", nil, err
	}
	if b.Content != domain.ContentDatabase {
		return "", nil, domain.NotFound("backup")
	}
	extension := ".sql.gz"
	if db.Engine == domain.EngineValkey {
		extension = ".rdb.gz"
	}
	name = "database"
	if d.Subdomain != nil {
		name = *d.Subdomain
	}
	name += time.UnixMilli(*b.StartedAt).In(wib).Format("-2006-01-02-1504") + extension
	content, err = s.Backups.Open(ctx, b.StorageKey)
	if err == nil && (db.Engine == domain.EngineMySQL || db.Engine == domain.EngineMariaDB) {
		content = backup.Portable(content)
	}
	return name, content, err
}

// RequestBackup queues backups of everything a deployment has, next to the
// daily ones.
func (s *Deployments) RequestBackup(ctx context.Context, deploymentID int64) error {
	if s.Backups == nil {
		return errBackupsOff
	}
	if _, err := s.ListBackups(ctx, deploymentID); err != nil {
		return err
	}
	if ok, err := s.Store.CanBackUp(ctx, deploymentID, ""); err != nil {
		return err
	} else if !ok {
		return domain.E(domain.KindConflict, "invalid_state", "the backend is not running")
	}
	ok, err := s.Store.QueueManualBackups(ctx, deploymentID)
	if err == nil && !ok {
		err = domain.E(domain.KindConflict, "backup_running", "a backup of this backend is already waiting or running")
	}
	return err
}

type RestoreInput struct {
	BackupID int64 `json:"backup_id" validate:"required"`
	// NodeID installs the backend on another node, for when its own is lost.
	NodeID *int64 `json:"node_id"`
	// WithoutCopy skips the backup of the current data, for when it cannot be
	// read any more.
	WithoutCopy bool `json:"without_copy"`
}

// Restore replaces the database or the files of a backend with one of their
// backups, in the background. The request is stored, so it survives a restart
// of this process.
func (s *Deployments) Restore(ctx context.Context, deploymentID int64, in RestoreInput) error {
	if s.Backups == nil {
		return errBackupsOff
	}
	err := s.Store.InTx(ctx, func(tx *repository.Store) error {
		d, err := tx.LockDeployment(ctx, deploymentID)
		if err != nil {
			return orNotFound(err, "deployment")
		}
		all, err := protectedData(ctx, tx, d)
		if err != nil {
			return err
		}
		b, err := tx.BackupByID(ctx, in.BackupID)
		if err != nil {
			return orNotFound(err, "backup")
		}
		i := slices.IndexFunc(all, func(p protected) bool { return p.content == b.Content })
		if b.DeploymentID != d.ID || b.Status != domain.BackupReady || i < 0 {
			return domain.NotFound("backup")
		}
		if d.Status != domain.StatusActive && d.Status != domain.StatusFailed {
			return domain.E(domain.KindConflict, "invalid_state", "the data of a %s deployment cannot be restored", d.Status)
		}
		request := domain.Restore{BackupID: b.ID, Redeploy: d.Status == domain.StatusFailed, WithoutCopy: in.WithoutCopy,
			// Choosing another backup does not repair half replaced data.
			Importing: all[i].restore != nil && all[i].restore.Importing}
		if in.NodeID != nil {
			moved, err := changeNode(ctx, tx, d, *in.NodeID)
			if err != nil {
				return err
			}
			request.Redeploy = request.Redeploy || moved
			if in.WithoutCopy {
				if err := restoreRest(ctx, tx, d.ID, *in.NodeID, slices.Delete(all, i, i+1)); err != nil {
					return err
				}
			}
		}
		if err := tx.SetRestore(ctx, d.ID, b.Content, &request); err != nil {
			return err
		}
		_, err = tx.Transition(ctx, deploymentID, d.Status, domain.StatusQueued)
		return err
	})
	if err == nil {
		s.wake(deploymentID)
	}
	return err
}

// restoreRest prepares the other data of a backend whose node is lost. It comes
// from its latest backup too, because nobody can read it from the node.
func restoreRest(ctx context.Context, tx *repository.Store, deploymentID, nodeID int64, rest []protected) error {
	for _, p := range rest {
		if p.nodeID == nodeID || p.restore != nil && p.restore.WithoutCopy {
			continue
		}
		latest, err := tx.LatestBackup(ctx, deploymentID, p.content)
		if errors.Is(err, sql.ErrNoRows) {
			if p.content == domain.ContentDatabase {
				return domain.E(domain.KindConflict, "no_backup", "the database of this backend has no backup, so it cannot leave its node without a copy")
			}
			// Without files the application still works.
			if err := tx.ForgetFiles(ctx, deploymentID); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := tx.SetRestore(ctx, deploymentID, p.content, &domain.Restore{BackupID: latest.ID, Redeploy: true, WithoutCopy: true}); err != nil {
			return err
		}
	}
	return nil
}

// restoreAll carries out the stored requests as part of a provisioning run. It
// reports true when the backend runs again and nothing else is left to do.
// The caller holds the data lock.
func (s *Deployments) restoreAll(ctx context.Context, d domain.Deployment, db *repository.DatabaseRow, site *orchestrator.Site) (done bool, err error) {
	requests := []protected{}
	if db != nil && db.Restore != nil {
		requests = append(requests, protected{domain.ContentDatabase, *db.NodeID, db.Restore})
	}
	if d.FilesRestore != nil {
		requests = append(requests, protected{domain.ContentFiles, *d.FilesNodeID, d.FilesRestore})
	}
	redeploy, stopped := false, false
	for _, p := range requests {
		imported, err := s.restore(ctx, d, p, site)
		if err != nil {
			return false, err
		}
		stopped = stopped || imported
		redeploy = redeploy || p.restore.Redeploy || p.nodeID != *d.NodeID
	}
	if redeploy {
		return false, nil
	}
	log := s.logger(ctx, d.ID, d.NodeID, domain.ActionRestore)
	if stopped {
		timed, cancel := context.WithTimeout(ctx, actionTimeout)
		defer cancel()
		_, target, err := s.target(timed, *d.NodeID)
		if err != nil {
			return false, err
		}
		if err := s.Executor.Restart(timed, target, *site, log); err != nil {
			return false, err
		}
	}
	if _, err := s.Store.Transition(ctx, d.ID, domain.StatusProvisioning, domain.StatusActive); err != nil {
		return false, err
	}
	if stopped {
		log(domain.LevelInfo, noun(d)+" aktif kembali", true)
	}
	return true, nil
}

// restore replaces data in place and reports whether it did, which leaves the
// application stopped. For data that moves to another node it only tells the
// site where to get it.
func (s *Deployments) restore(parent context.Context, d domain.Deployment, p protected, site *orchestrator.Site) (imported bool, err error) {
	request := *p.restore
	subject := "database"
	if p.content == domain.ContentFiles {
		subject = "berkas aplikasi"
	}
	log := s.logger(parent, d.ID, d.NodeID, domain.ActionRestore)
	ctx, cancel := context.WithTimeout(parent, restoreTimeout)
	defer cancel()
	inPlace := p.nodeID == *d.NodeID

	key, err := s.prepareRestore(ctx, d, p, log)
	if err != nil {
		// Elsewhere the old copy stays untouched, and a retry repeats the restore.
		if parent.Err() != nil || request.Importing || !inPlace {
			return false, err
		}
		log(domain.LevelError, err.Error(), false)
		if err := s.Store.SetRestore(parent, d.ID, p.content, nil); err != nil {
			return false, err
		}
		log(domain.LevelError, upperFirst(subject)+" belum dipulihkan karena cadangan tidak bisa disiapkan. Data Anda tidak berubah.", true)
		if request.Redeploy {
			return false, errors.New("the restore was cancelled before it changed anything")
		}
		return false, nil
	}
	open := func(ctx context.Context) (io.ReadCloser, error) { return s.Backups.Open(ctx, key) }
	if !inPlace {
		if p.content == domain.ContentFiles {
			site.MoveFilesFrom, site.RestoreFiles = nil, open
		} else {
			site.MoveDatabaseFrom, site.RestoreDatabase = nil, open
		}
		return false, nil
	}

	_, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return false, err
	}
	request.Importing = true
	if err := s.Store.SetRestore(ctx, d.ID, p.content, &request); err != nil {
		return false, err
	}
	log(domain.LevelInfo, "Memulihkan "+subject+" dari cadangan", true)
	stored, err := open(ctx)
	if err != nil {
		return false, err
	}
	defer stored.Close()
	if p.content == domain.ContentFiles {
		err = s.Executor.ImportFiles(ctx, target, d.ID, site.Files.LimitMB, stored)
	} else {
		err = s.Executor.ImportDatabase(ctx, target, d.ID, stored)
	}
	if err != nil {
		return false, fmt.Errorf("restore the %s: %w", p.content, err)
	}
	if err := s.Store.SetRestore(ctx, d.ID, p.content, nil); err != nil {
		return false, err
	}
	log(domain.LevelInfo, upperFirst(subject)+" sudah dipulihkan", true)
	return true, nil
}

func upperFirst(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// prepareRestore does everything that can fail before data is replaced: it
// reads the whole backup once and saves the current data.
func (s *Deployments) prepareRestore(ctx context.Context, d domain.Deployment, p protected, log orchestrator.LogFunc) (key string, err error) {
	request := *p.restore
	if s.Backups == nil {
		return "", errBackupsOff
	}
	b, err := s.Store.BackupByID(ctx, request.BackupID)
	if err != nil {
		return "", err
	}
	log(domain.LevelInfo, fmt.Sprintf("Memeriksa cadangan tanggal %s WIB", time.UnixMilli(*b.StartedAt).In(wib).Format("02-01-2006 15.04")), true)
	if err := s.Backups.Verify(ctx, b.StorageKey); err != nil {
		return "", err
	}
	if request.WithoutCopy || request.Importing {
		return b.StorageKey, nil
	}
	log(domain.LevelInfo, "Menyimpan data saat ini sebelum diganti", true)
	current := domain.Backup{DeploymentID: d.ID, Content: p.content, Kind: domain.BackupBeforeRestore, Status: domain.BackupRunning}
	if err := s.Store.CreateBackup(ctx, &current); err != nil {
		return "", err
	}
	if err := s.backUp(ctx, d, p.nodeID, current); err != nil {
		return "", fmt.Errorf("save the current data: %s", strings.TrimSpace(err.Error()))
	}
	return b.StorageKey, nil
}
