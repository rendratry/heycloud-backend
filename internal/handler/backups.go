package handler

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

type backupPolicy struct {
	// Enabled is false while no storage is configured, so nothing is backed up.
	Enabled       bool `json:"enabled"`
	RetentionDays int  `json:"retention_days"`
	// FilesRetentionDays applies to the files of backends.
	FilesRetentionDays int `json:"files_retention_days"`
}

func (a *API) policy() backupPolicy {
	return backupPolicy{a.Deployments.Backups != nil, a.Deployments.RetentionDays, a.Deployments.FilesRetentionDays}
}

func (a *API) backupPolicy(w http.ResponseWriter, _ *http.Request) error {
	return ok(w, http.StatusOK, a.policy())
}

type clientBackup struct {
	ID        int64  `json:"id"`
	Content   string `json:"content"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"size_bytes"`
	StartedAt *int64 `json:"started_at"`
	// UnchangedAt is set when the files were still the same at a later check.
	UnchangedAt *int64 `json:"unchanged_at"`
}

func (a *API) listBackups(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	backups, err := a.Deployments.ClientBackups(r.Context(), d.Deployment)
	if err != nil {
		return err
	}
	views := make([]clientBackup, len(backups.Backups))
	for i, b := range backups.Backups {
		views[i] = clientBackup{b.ID, b.Content, b.Kind, b.SizeBytes, b.StartedAt, b.UnchangedAt}
	}
	return ok(w, http.StatusOK, struct {
		backupPolicy
		// DatabaseDays is null without a database, and 0 without the add-on.
		DatabaseDays *int           `json:"database_days"`
		Backups      []clientBackup `json:"backups"`
	}{a.policy(), backups.DatabaseDays, views})
}

// restoreBackup always keeps a copy of the current data. Only staff can skip
// that, or choose the node.
func (a *API) restoreBackup(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		BackupID int64 `json:"backup_id" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.RestoreForClient(r.Context(), d.Deployment, in.BackupID); err != nil {
		return err
	}
	if d, err = a.ownDeployment(r); err != nil {
		return err
	}
	return a.writeDeployment(w, r, http.StatusAccepted, d)
}

// downloadTimeout is enough for the largest database on a slow connection.
const downloadTimeout = 3 * time.Hour

// downloadBackup streams the decrypted dump. The response has no length, so the
// browser reports a download that breaks off as failed.
func (a *API) downloadBackup(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "backup"), 10, 64)
	if err != nil {
		return domain.NotFound("backup")
	}
	ctx, cancel := context.WithTimeout(r.Context(), downloadTimeout)
	defer cancel()
	name, content, err := a.Deployments.OpenBackup(ctx, d.Deployment, id)
	if err != nil {
		return err
	}
	defer content.Close()
	// The server's own limit is meant for small answers.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTimeout)); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.Copy(w, content); err != nil {
		if r.Context().Err() == nil {
			slog.ErrorContext(ctx, "a backup download broke off", "request_id", requestID(ctx), "backup_id", id, "error", err)
		}
		panic(http.ErrAbortHandler)
	}
	return nil
}

func (a *API) backupPlan(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	p, err := a.Billing.BackupPlan(r.Context(), d.Deployment)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, p)
}

func (a *API) buyBackups(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		AddonID int64 `json:"addon_id" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	inv, err := a.Billing.BuyBackups(r.Context(), d.Deployment, in.AddonID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, inv)
}

func (a *API) keepBackups(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Renew *bool `json:"renew" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Billing.RenewBackups(r.Context(), d.Deployment, *in.Renew); err != nil {
		return err
	}
	return a.backupPlan(w, r)
}

// --- Console ---------------------------------------------------------------

func (a *API) adminListProtected(w http.ResponseWriter, r *http.Request) error {
	p, err := pagination(r)
	if err != nil {
		return err
	}
	rows, total, err := a.Store.ProtectedData(r.Context(), service.LateBefore(), strings.TrimSpace(r.URL.Query().Get("q")), p.PerPage, p.offset())
	if err != nil {
		return err
	}
	return okPage(w, rows, p, total)
}

func (a *API) adminBackupSummary(w http.ResponseWriter, r *http.Request) error {
	totals, err := a.Store.BackupTotals(r.Context(), service.LateBefore())
	if err != nil {
		return err
	}
	location := ""
	if b := a.Config.Backup; b.Bucket != "" {
		location = b.Endpoint + "/" + b.Bucket
	}
	return ok(w, http.StatusOK, struct {
		backupPolicy
		repository.BackupTotals
		// Simulated backups hold no real data.
		Simulated bool   `json:"simulated"`
		Location  string `json:"location"`
	}{a.policy(), totals, a.Config.OrchestratorMode == config.ModeMock, location})
}

// adminCheckStorage reports a storage that refuses the settings as a normal
// result, like the connection test of a node.
func (a *API) adminCheckStorage(w http.ResponseWriter, r *http.Request) error {
	if a.Deployments.Backups == nil {
		return domain.E(domain.KindConflict, "backups_disabled", "no backup storage is configured")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	message := ""
	if err := a.Deployments.Backups.Check(ctx); err != nil {
		message = err.Error()
	}
	return ok(w, http.StatusOK, map[string]any{"ok": message == "", "error": message})
}

func (a *API) adminListBackups(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	backups, err := a.Deployments.ListBackups(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, backups)
}

func (a *API) adminRunBackup(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Deployments.RequestBackup(r.Context(), id); err != nil {
		return err
	}
	return a.acceptedBackups(w, r, id)
}

func (a *API) adminRestoreBackup(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[service.RestoreInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.Restore(r.Context(), id, in); err != nil {
		return err
	}
	return a.acceptedBackups(w, r, id)
}

func (a *API) acceptedBackups(w http.ResponseWriter, r *http.Request, id int64) error {
	backups, err := a.Deployments.ListBackups(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusAccepted, backups)
}
