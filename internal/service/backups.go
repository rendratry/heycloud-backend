package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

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

// LateBefore is the limit for the age of the newest backup of a database.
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
	now := time.Now()
	err := s.Store.QueueDueBackups(ctx, lastBackupTime(now).UnixMilli())
	old, listErr := s.Store.OldBackups(ctx, now.AddDate(0, 0, -s.RetentionDays).UnixMilli())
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
	if ok, err := s.Store.CanBackUp(ctx, b.DatabaseID); err != nil || !ok {
		return false, err
	}
	d, err := s.Store.DeploymentByID(ctx, b.DeploymentID)
	if err != nil {
		return false, err
	}
	if err := s.backUp(ctx, d, b.NodeID, b.Backup); err != nil && ctx.Err() == nil {
		s.logger(ctx, d.ID, &b.NodeID, domain.ActionBackup)(domain.LevelWarn, "database backup failed: "+err.Error(), false)
	}
	return ctx.Err() == nil, nil
}

// backUp fills one backup record. The caller holds the data lock.
func (s *Deployments) backUp(ctx context.Context, d domain.Deployment, nodeID int64, b domain.Backup) error {
	folder := fmt.Sprint(d.ID)
	if d.Subdomain != nil {
		folder += "-" + *d.Subdomain
	}
	key := s.Backups.Key(folder, time.Now())
	if err := s.Store.BackupStarted(ctx, b.ID, key); err != nil {
		return err
	}
	timed, cancel := context.WithTimeout(ctx, backupTimeout)
	defer cancel()
	_, target, err := s.target(timed, nodeID)
	var size int64
	if err == nil {
		size, err = s.Backups.Save(timed, key, func(ctx context.Context, w io.Writer) error {
			return s.Executor.ExportDatabase(ctx, target, d.ID, w)
		})
	}
	// The outcome matters also when the process is shutting down.
	saved := context.WithoutCancel(ctx)
	if err == nil {
		if err = s.Store.BackupFinished(saved, b.ID, size); err == nil {
			return nil
		}
	}
	s.discard(ctx, key)
	if saveErr := s.Store.BackupFailed(saved, b.ID, err.Error()); saveErr != nil {
		slog.Error("cannot save a failed backup", "backup_id", b.ID, "error", saveErr)
	}
	return err
}

// installedDatabase returns the installed database of a deployment.
func installedDatabase(ctx context.Context, store *repository.Store, deploymentID int64) (repository.DatabaseRow, error) {
	db, err := store.DatabaseOf(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && db.Status != domain.DatabaseActive {
		return db, domain.NotFound("database")
	}
	return db, err
}

// ListBackups returns the backups of a deployment's database.
func (s *Deployments) ListBackups(ctx context.Context, deploymentID int64, readyOnly bool) ([]domain.Backup, error) {
	db, err := installedDatabase(ctx, s.Store, deploymentID)
	if err != nil {
		return nil, err
	}
	return s.Store.Backups(ctx, db.ID, readyOnly)
}

// RequestBackup queues a backup next to the daily ones.
func (s *Deployments) RequestBackup(ctx context.Context, deploymentID int64) error {
	if s.Backups == nil {
		return errBackupsOff
	}
	db, err := installedDatabase(ctx, s.Store, deploymentID)
	if err != nil {
		return err
	}
	if ok, err := s.Store.CanBackUp(ctx, db.ID); err != nil {
		return err
	} else if !ok {
		return domain.E(domain.KindConflict, "invalid_state", "the database is not running")
	}
	ok, err := s.Store.QueueManualBackup(ctx, db.ID)
	if err == nil && !ok {
		err = domain.E(domain.KindConflict, "backup_running", "a backup of this database is already waiting or running")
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

// Restore replaces a database with one of its backups, in the background. The
// request is stored, so it survives a restart of this process.
func (s *Deployments) Restore(ctx context.Context, deploymentID int64, in RestoreInput) error {
	if s.Backups == nil {
		return errBackupsOff
	}
	err := s.Store.InTx(ctx, func(tx *repository.Store) error {
		d, err := tx.LockDeployment(ctx, deploymentID)
		if err != nil {
			return orNotFound(err, "deployment")
		}
		db, err := installedDatabase(ctx, tx, deploymentID)
		if err != nil {
			return err
		}
		b, err := tx.BackupByID(ctx, in.BackupID)
		if err != nil {
			return orNotFound(err, "backup")
		}
		if b.DatabaseID != db.ID || b.Status != domain.BackupReady {
			return domain.NotFound("backup")
		}
		if d.Status != domain.StatusActive && d.Status != domain.StatusFailed {
			return domain.E(domain.KindConflict, "invalid_state", "the database of a %s deployment cannot be restored", d.Status)
		}
		request := domain.Restore{BackupID: b.ID, Redeploy: d.Status == domain.StatusFailed, WithoutCopy: in.WithoutCopy,
			// Choosing another backup does not repair a half replaced database.
			Importing: db.Restore != nil && db.Restore.Importing}
		if in.NodeID != nil {
			moved, err := changeNode(ctx, tx, d, *in.NodeID)
			if err != nil {
				return err
			}
			request.Redeploy = request.Redeploy || moved
		}
		if err := tx.SetRestore(ctx, db.ID, &request); err != nil {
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

// restore carries out the stored request as part of a provisioning run. It
// reports true when the backend runs again and nothing else is left to do.
// The caller holds the data lock.
func (s *Deployments) restore(parent context.Context, d domain.Deployment, db *repository.DatabaseRow, site *orchestrator.Site) (done bool, err error) {
	request := *db.Restore
	log := s.logger(parent, d.ID, d.NodeID, domain.ActionRestore)
	ctx, cancel := context.WithTimeout(parent, restoreTimeout)
	defer cancel()
	inPlace := *db.NodeID == *d.NodeID

	key, err := s.prepareRestore(ctx, d, db, request, log)
	if err != nil {
		// Elsewhere the old copy stays untouched, and a retry repeats the restore.
		if parent.Err() != nil || request.Importing || !inPlace {
			return false, err
		}
		log(domain.LevelError, err.Error(), false)
		if err := s.Store.SetRestore(parent, db.ID, nil); err != nil {
			return false, err
		}
		log(domain.LevelError, "Database belum dipulihkan karena cadangan tidak bisa disiapkan. Data Anda tidak berubah.", true)
		if request.Redeploy {
			return false, errors.New("the restore was cancelled before it changed anything")
		}
		_, err = s.Store.Transition(parent, d.ID, domain.StatusProvisioning, domain.StatusActive)
		return true, err
	}
	open := func(ctx context.Context) (io.ReadCloser, error) { return s.Backups.Open(ctx, key) }
	if !inPlace {
		site.MoveDatabaseFrom, site.RestoreDatabase = nil, open
		return false, nil
	}

	_, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return false, err
	}
	request.Importing = true
	if err := s.Store.SetRestore(ctx, db.ID, &request); err != nil {
		return false, err
	}
	log(domain.LevelInfo, "Memulihkan database dari cadangan", true)
	dump, err := open(ctx)
	if err != nil {
		return false, err
	}
	defer dump.Close()
	if err := s.Executor.ImportDatabase(ctx, target, d.ID, dump); err != nil {
		return false, fmt.Errorf("restore the database: %w", err)
	}
	if err := s.Store.SetRestore(ctx, db.ID, nil); err != nil {
		return false, err
	}
	log(domain.LevelInfo, "Database sudah dipulihkan", true)
	if request.Redeploy {
		return false, nil
	}
	if err := s.Executor.Restart(ctx, target, *site, log); err != nil {
		return false, err
	}
	if _, err := s.Store.Transition(ctx, d.ID, domain.StatusProvisioning, domain.StatusActive); err != nil {
		return false, err
	}
	log(domain.LevelInfo, noun(d)+" aktif kembali", true)
	return true, nil
}

// prepareRestore does everything that can fail before data is replaced: it
// reads the whole backup once and saves the current data.
func (s *Deployments) prepareRestore(ctx context.Context, d domain.Deployment, db *repository.DatabaseRow, request domain.Restore, log orchestrator.LogFunc) (key string, err error) {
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
	current := domain.Backup{DatabaseID: db.ID, Kind: domain.BackupBeforeRestore, Status: domain.BackupRunning}
	if err := s.Store.CreateBackup(ctx, &current); err != nil {
		return "", err
	}
	if err := s.backUp(ctx, d, *db.NodeID, current); err != nil {
		return "", fmt.Errorf("save the current data: %s", strings.TrimSpace(err.Error()))
	}
	return b.StorageKey, nil
}
