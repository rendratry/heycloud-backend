package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

// Provision stops the application before the new one starts. An update runs
// both side by side, and only switches once the new one works. The deployment
// stays active all the time; its update has a state of its own.

const (
	// actionUpdate only exists in the job queue; its logs count as provisioning.
	actionUpdate = "update"
	checkUpdate  = 25 * time.Second
)

var errUpdating = domain.E(domain.KindConflict, "update_running", "wait until the current update finishes")

func updatable(d domain.Deployment) error {
	switch {
	case d.Source() == "":
		return errNoSource
	case d.Status != domain.StatusActive:
		return domain.E(domain.KindConflict, "invalid_state", "a %s deployment cannot be updated", d.Status)
	case d.IsUpdating():
		return errUpdating
	}
	return nil
}

type UpdateCheck struct {
	Available bool `json:"available"`
	// Current is empty when it is not known. Then an update is offered.
	Current string `json:"current_version"`
	Latest  string `json:"latest_version"`
}

// CheckUpdate asks the Docker registry or the Git server for the newest version.
func (s *Deployments) CheckUpdate(ctx context.Context, d domain.Deployment) (UpdateCheck, error) {
	var out UpdateCheck
	if err := updatable(d); err != nil {
		return out, err
	}
	if d.Source() == domain.TemplateZipApp {
		return out, domain.E(domain.KindConflict, "no_update_check", "a ZIP has no newer version to look for, upload a new one")
	}
	ctx, cancel := context.WithTimeout(ctx, checkUpdate)
	defer cancel()
	if d.GitHubRepoID != nil {
		return s.checkRepository(ctx, d)
	}
	_, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return out, err
	}
	v, err := s.Executor.CheckUpdate(ctx, target, orchestrator.Site{DeploymentID: d.ID, Template: d.TemplateType, RepoOrImage: d.RepoOrImage})
	if clientCause(err) {
		return out, domain.E(domain.KindConflict, "source_unavailable", "the image or repository cannot be read")
	}
	if err != nil {
		slog.Error("cannot check for an update", "deployment_id", d.ID, "error", err)
		return out, domain.E(domain.KindUnavailable, "update_check_failed", "the newest version could not be looked up, try again shortly")
	}
	return UpdateCheck{Available: v.Current != v.Latest, Current: v.Current, Latest: v.Latest}, nil
}

// checkRepository compares the commit that runs with the newest one at GitHub.
func (s *Deployments) checkRepository(ctx context.Context, d domain.Deployment) (out UpdateCheck, err error) {
	next, err := s.GitHub.newest(ctx, d)
	if err != nil {
		return out, unreachable(err)
	}
	if d.GitCommit != nil {
		out.Current = *d.GitCommit
	}
	out.Latest = *next.GitCommit
	out.Available = out.Current != out.Latest
	return out, nil
}

// Update brings an application to its newest version. uploadID is the new
// project of an application that is made from a ZIP.
func (s *Deployments) Update(ctx context.Context, d domain.Deployment, uploadID int64) error {
	if err := updatable(d); err != nil {
		return err
	}
	var upload *int64
	if d.Source() == domain.TemplateZipApp {
		if uploadID == 0 {
			return domain.E(domain.KindInvalid, "upload_required", "upload_id is required for an application from a ZIP")
		}
		u, err := s.ownUpload(ctx, d, d.OwnSite(), uploadID)
		if err != nil {
			return err
		}
		upload = &u.ID
	}
	return s.queueUpdate(ctx, d.ID, upload)
}

func (s *Deployments) queueUpdate(ctx context.Context, id int64, upload *int64) error {
	ok, err := s.Store.QueueUpdate(ctx, id, upload)
	if err != nil {
		return err
	}
	if !ok {
		return domain.E(domain.KindConflict, "invalid_state", "the deployment changed, reload and try again")
	}
	s.wakeUpdate(id)
	return nil
}

// wakeUpdate may drop the request, because pickUpQueued finds it again.
func (s *Deployments) wakeUpdate(id int64) {
	select {
	case s.jobs <- job{id: id, action: actionUpdate}:
	default:
	}
}

// update runs with the lock of the deployment.
func (s *Deployments) update(parent context.Context, id int64) {
	// Claiming it clears the push.
	before, _ := s.Store.DeploymentByID(parent, id)
	// It may have been suspended, or updated, while the job waited.
	claimed, err := s.Store.ClaimUpdate(parent, id)
	if err != nil || !claimed {
		if err != nil {
			slog.Error("cannot claim update", "deployment_id", id, "error", err)
		}
		return
	}
	s.updating.Store(id, true)
	defer s.updating.Delete(id)
	d, err := s.runUpdate(parent, id)
	if err != nil {
		s.settleUpdate(parent, d, err)
		s.tellPushFailed(parent, before)
	}
	s.deployChanges(parent, id)
	// Whatever was asked for in the meantime had to wait. Requests from here on
	// wait for the lock, so none falls in between.
	s.updating.Delete(id)
	if d, err := s.Store.DeploymentByID(parent, id); err == nil && d.Status == domain.StatusQueued {
		s.wake(id)
	} else if err == nil && d.UpdateState == domain.UpdateQueued {
		s.wakeUpdate(id)
	}
}

func (s *Deployments) runUpdate(ctx context.Context, id int64) (domain.Deployment, error) {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return domain.Deployment{ID: id}, err
	}
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return d, err
	}
	_, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return d, err
	}
	next := d
	if d.UpdateUploadID != nil {
		upload, err := s.Store.UploadByID(ctx, *d.UpdateUploadID)
		if err != nil {
			return d, err
		}
		next.UploadID, next.RepoOrImage = &upload.ID, upload.FileName
	}
	site, err := s.site(ctx, next, pkg)
	if err != nil {
		return d, err
	}
	if next, err = s.attachRepository(ctx, next, &site); err != nil {
		return d, err
	}
	db, err := s.attachDatabase(ctx, next, &site)
	if err != nil {
		return d, err
	}
	if err := s.attachFiles(ctx, next, pkg, &site); err != nil {
		return d, err
	}
	if db != nil && (db.Status == domain.DatabaseQueued || db.Restore != nil || site.MoveDatabaseFrom != nil) ||
		d.FilesRestore != nil || site.MoveFilesFrom != nil || d.PreviousNodeID != nil || d.ResizedFrom != nil {
		return d, &orchestrator.ClientError{Message: "Layanan sedang diubah. Coba lagi setelah selesai."}
	}
	if next.UploadID != nil {
		project, err := s.Uploads.Open(ctx, *next.UploadID)
		if err != nil {
			return d, err
		}
		defer project.Close()
		site.Project = project
	}
	log := s.logger(ctx, id, d.NodeID, domain.ActionProvision)
	run, cancel := context.WithTimeout(ctx, provisionTimeout)
	defer cancel()
	log(domain.LevelInfo, "Pembaruan dimulai", true)
	logCommit(next, log)
	if err := s.Executor.Update(run, target, site, log); err != nil {
		return d, err
	}
	// The new version runs, so this must be saved even during a shutdown.
	ctx = context.WithoutCancel(ctx)
	if err := s.Store.FinishUpdate(ctx, next); err != nil {
		return d, err
	}
	s.saveCommit(ctx, next)
	if site.Files != nil {
		if err := s.Store.PlaceFiles(ctx, id, *d.NodeID, site.Files.LimitMB); err != nil {
			slog.Error("cannot save where the files are", "deployment_id", id, "error", err)
		}
		s.measureFiles(ctx, next, pkg)
	}
	if err := s.Store.HostsPublished(ctx, d); err != nil {
		slog.Error("cannot save the published hostnames", "deployment_id", id, "error", err)
	}
	log(domain.LevelInfo, noun(d)+" sudah diperbarui", true)
	return d, nil
}

// settleUpdate records a failed update, or puts it back in the queue when the
// process is shutting down. Either way the old version still runs.
func (s *Deployments) settleUpdate(ctx context.Context, d domain.Deployment, cause error) {
	log := s.logger(ctx, d.ID, d.NodeID, domain.ActionProvision)
	save := context.WithoutCancel(ctx)
	if ctx.Err() != nil {
		log(domain.LevelWarn, "update interrupted by a server restart, will resume", false)
		if err := s.Store.RequeueUpdate(save, d.ID); err != nil {
			slog.Error("cannot requeue update", "deployment_id", d.ID, "error", err)
		}
		return
	}
	reason := "Ada gangguan di sistem kami. Coba lagi beberapa saat lagi."
	var own *orchestrator.ClientError
	if errors.As(cause, &own) {
		reason = own.Message
	} else {
		log(domain.LevelError, fmt.Sprintf("update failed: %v", cause), false)
	}
	log(domain.LevelError, reason, true)
	log(domain.LevelWarn, "Pembaruan dibatalkan. Versi lama tetap berjalan.", true)
	if err := s.Store.FailUpdate(save, d.ID, reason); err != nil {
		slog.Error("cannot save update state", "deployment_id", d.ID, "error", err)
	}
}
