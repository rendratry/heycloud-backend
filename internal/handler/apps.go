package handler

import (
	"database/sql"
	"errors"
	"net/http"
	"net/netip"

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

// ownCode returns the client's own backend, or landing page from their own code.
func (a *API) ownCode(r *http.Request) (repository.DeploymentRow, error) {
	d, err := a.ownDeployment(r)
	if err == nil && d.Source() == "" {
		err = domain.NotFound("application")
	}
	return d, err
}

// ownWithDatabase returns the client's own backend, or database without one.
func (a *API) ownWithDatabase(r *http.Request) (repository.DeploymentRow, error) {
	d, err := a.ownDeployment(r)
	if err == nil && !d.IsApp() && !d.IsDatabase() {
		err = domain.NotFound("database")
	}
	return d, err
}

type appView struct {
	service.AppInput
	// Upload is null unless source_type is zip_app.
	Upload *uploadView `json:"upload"`
}

func (a *API) getApp(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownCode(r)
	if err != nil {
		return err
	}
	env, err := a.Deployments.Env(d.Deployment)
	if err != nil {
		return err
	}
	view := appView{AppInput: service.AppInput{Env: env, StorageFolders: append([]string{}, d.StorageFolders...),
		AppSource: service.AppSource{SourceType: d.Source(), RepoOrImage: d.RepoOrImage, ContainerPort: d.ContainerPort}}}
	if d.GitHubRepoID != nil {
		view.GitHub = &service.GitHubSource{RepoID: *d.GitHubRepoID, Branch: d.GitBranch}
	}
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
	d, err := a.ownCode(r)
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
	d, err := a.ownCode(r)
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
	d, err := a.ownCode(r)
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
	d, err := a.ownCode(r)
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

// publicIPv4 returns the address when the internet can see it, as a gate would.
func publicIPv4(remote string) *string {
	from, err := netip.ParseAddrPort(remote)
	if ip := from.Addr().Unmap(); err == nil && ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() {
		return new(ip.String())
	}
	return nil
}

type databaseDetail struct {
	databaseView
	// Login is null until the database is paid for.
	Login *domain.DatabaseLogin `json:"login"`
	// CACertificate proves that a server is this database. It is null for the
	// database of a backend.
	CACertificate *string `json:"ca_certificate"`
	// YourIP is the address this request came from, null unless it is a public
	// IPv4 address.
	YourIP *string `json:"your_ip"`
}

func (a *API) getDatabase(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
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
		if d.IsDatabase() {
			login = a.Deployments.PublicLogin(d.Deployment, db.ClientDatabase, login)
			view.CACertificate = db.TLSCA
		}
		view.Login = &login
	}
	if d.IsDatabase() {
		view.YourIP = publicIPv4(r.RemoteAddr)
	}
	return ok(w, http.StatusOK, view)
}

func (a *API) setDatabaseAccess(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownWithDatabase(r)
	if err != nil {
		return err
	}
	in, err := decode[service.AccessInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.SetAccess(r.Context(), d.Deployment, in); err != nil {
		return err
	}
	return a.getDatabase(w, r)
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
