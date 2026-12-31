package domain

import (
	"database/sql/driver"
	"encoding/json"
)

const (
	ContentDatabase = "database"
	ContentFiles    = "files"

	BackupScheduled = "scheduled"
	BackupManual    = "manual"
	// BackupBeforeRestore keeps what a restore is about to replace.
	BackupBeforeRestore = "before_restore"

	BackupQueued  = "queued"
	BackupRunning = "running"
	BackupReady   = "ready"
	BackupFailed  = "failed"
)

// Backup is one encrypted copy of the database or the files of a backend.
type Backup struct {
	ID           int64  `db:"id" json:"id"`
	DeploymentID int64  `db:"deployment_id" json:"-"`
	Content      string `db:"content" json:"content"`
	Kind         string `db:"kind" json:"kind"`
	Status       string `db:"status" json:"status"`
	StorageKey   string `db:"storage_key" json:"-"`
	SizeBytes    int64  `db:"size_bytes" json:"size_bytes"`
	Fingerprint  string `db:"fingerprint" json:"-"`
	// Error is for staff only.
	Error string `db:"error" json:"error"`
	// StartedAt is the state of the data that the backup holds.
	StartedAt  *int64 `db:"started_at" json:"started_at"`
	FinishedAt *int64 `db:"finished_at" json:"finished_at"`
	// UnchangedAt is when the files were last found to be the same as here, so
	// no new backup was made.
	UnchangedAt *int64 `db:"unchanged_at" json:"unchanged_at"`
	CreatedAt   int64  `db:"created_at" json:"created_at"`
}

// Restore is an accepted request to replace data with a backup.
type Restore struct {
	BackupID int64 `json:"backup_id"`
	// Redeploy installs the whole backend again, because it was not running or
	// moves to another node.
	Redeploy bool `json:"redeploy"`
	// WithoutCopy skips the backup of the current data.
	WithoutCopy bool `json:"without_copy"`
	// Importing means the current data is being replaced, so it is incomplete
	// until an import finishes.
	Importing bool `json:"importing"`
}

func (r Restore) Value() (driver.Value, error) {
	b, err := json.Marshal(r)
	return string(b), err
}

func (r *Restore) Scan(src any) error { return scanJSON(src, r) }
