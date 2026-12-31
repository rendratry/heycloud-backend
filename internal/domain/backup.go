package domain

import (
	"database/sql/driver"
	"encoding/json"
)

const (
	BackupScheduled = "scheduled"
	BackupManual    = "manual"
	// BackupBeforeRestore keeps what a restore is about to replace.
	BackupBeforeRestore = "before_restore"

	BackupQueued  = "queued"
	BackupRunning = "running"
	BackupReady   = "ready"
	BackupFailed  = "failed"
)

// Backup is one encrypted copy of a client's database.
type Backup struct {
	ID         int64  `db:"id" json:"id"`
	DatabaseID int64  `db:"client_database_id" json:"-"`
	Kind       string `db:"kind" json:"kind"`
	Status     string `db:"status" json:"status"`
	StorageKey string `db:"storage_key" json:"-"`
	SizeBytes  int64  `db:"size_bytes" json:"size_bytes"`
	// Error is for staff only.
	Error string `db:"error" json:"error"`
	// StartedAt is the state of the data that the backup holds.
	StartedAt  *int64 `db:"started_at" json:"started_at"`
	FinishedAt *int64 `db:"finished_at" json:"finished_at"`
	CreatedAt  int64  `db:"created_at" json:"created_at"`
}

// Restore is an accepted request to replace a database with a backup.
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
