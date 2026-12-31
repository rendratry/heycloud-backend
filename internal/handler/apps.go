package handler

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// ownApp returns the client's own backend. The environment and the database
// login stay between the client and their application, so no admin route
// returns them.
func (a *API) ownApp(r *http.Request) (repository.DeploymentRow, error) {
	d, err := a.ownDeployment(r)
	if err == nil && !d.IsApp() {
		err = domain.NotFound("backend")
	}
	return d, err
}

type appView struct {
	service.AppInput
	// Upload is null unless source_type is zip_app.
	Upload *uploadView `json:"upload"`
}

func (a *API) getApp(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	env, err := a.Deployments.Env(d.Deployment)
	if err != nil {
		return err
	}
	view := appView{AppInput: service.AppInput{Env: env, StorageFolders: append([]string{}, d.StorageFolders...),
		AppSource: service.AppSource{SourceType: d.TemplateType, RepoOrImage: d.RepoOrImage, ContainerPort: d.ContainerPort}}}
	if d.UploadID != nil {
		upload, err := a.Store.UploadByID(r.Context(), *d.UploadID)
		if err != nil {
			return err
		}
		view.UploadID, view.Upload = upload.ID, viewUpload(upload)
	}
	return ok(w, http.StatusOK, view)
}

func (a *API) updateApp(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	in, err := decode[service.AppInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.SaveApp(r.Context(), d.Deployment, in); err != nil {
		return err
	}
	return a.getApp(w, r)
}

func (a *API) redeploy(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	if err := a.Deployments.Redeploy(r.Context(), d.Deployment); err != nil {
		return err
	}
	if d, err = a.ownDeployment(r); err != nil {
		return err
	}
	return a.writeDeployment(w, r, http.StatusAccepted, d)
}

func (a *API) checkUpdate(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	check, err := a.Deployments.CheckUpdate(r.Context(), d.Deployment)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, check)
}

func (a *API) updateToLatest(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		UploadID int64 `json:"upload_id"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.Update(r.Context(), d.Deployment, in.UploadID); err != nil {
		return err
	}
	if d, err = a.ownDeployment(r); err != nil {
		return err
	}
	return a.writeDeployment(w, r, http.StatusAccepted, d)
}

type databaseDetail struct {
	databaseView
	// Login is null until the database is paid for.
	Login *domain.DatabaseLogin `json:"login"`
}

func (a *API) getDatabase(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	db, err := a.Store.DatabaseOf(r.Context(), d.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("database")
	}
	if err != nil {
		return err
	}
	views, err := a.views(r.Context(), []repository.DeploymentRow{d})
	if err != nil {
		return err
	}
	if views[0].Database == nil {
		return domain.NotFound("database")
	}
	view := databaseDetail{databaseView: *views[0].Database}
	if db.Status != domain.DatabasePendingPayment {
		password, err := a.Deployments.DatabasePassword(db.ClientDatabase)
		if err != nil {
			return err
		}
		login := domain.NewDatabaseLogin(db.Engine, password)
		view.Login = &login
	}
	return ok(w, http.StatusOK, view)
}

func (a *API) addDatabase(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownApp(r)
	if err != nil {
		return err
	}
	in, err := decode[service.DatabaseOrder](w, r)
	if err != nil {
		return err
	}
	inv, err := a.Billing.AddDatabase(r.Context(), d.Deployment, in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, inv)
}
