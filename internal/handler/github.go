package handler

import (
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/service"
)

const (
	githubFlowCookie = "hc_github_flow"
	// maxEvent is the largest webhook that GitHub sends.
	maxEvent = 25 << 20

	// The pages of the website that explain the outcome of a trip to GitHub.
	githubPage      = "/dashboard/github"
	adminGitHubPage = "/admin/github"
)

func (a *API) github() *service.GitHub { return a.Deployments.GitHub }

func (a *API) githubWebhook(w http.ResponseWriter, r *http.Request) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEvent))
	if err != nil {
		return domain.E(domain.KindInvalid, "invalid_body", "the event cannot be read")
	}
	if err := a.Deployments.GitHubEvent(r.Context(), r.Header.Get("X-GitHub-Event"), r.Header.Get("X-Hub-Signature-256"), body); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) githubConnection(w http.ResponseWriter, r *http.Request) error {
	connection, err := a.github().Connection(r.Context(), currentUser(r).ID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, connection)
}

func (a *API) githubDisconnect(w http.ResponseWriter, r *http.Request) error {
	if err := a.github().Disconnect(r.Context(), currentUser(r).ID); err != nil {
		return err
	}
	return a.githubConnection(w, r)
}

func (a *API) githubConnect(w http.ResponseWriter, r *http.Request) error {
	address, flow, err := a.github().BeginConnect(r.Context(), currentUser(r).ID)
	if err != nil {
		return err
	}
	a.setCookie(w, githubFlowCookie, flow, int(service.GitHubStepTTL/time.Second))
	redirect(w, r, address)
	return nil
}

func (a *API) githubCallback(w http.ResponseWriter, r *http.Request) error {
	query, flow := r.URL.Query(), a.cookieValue(r, githubFlowCookie)
	a.setCookie(w, githubFlowCookie, "", -1)
	outcome := "connected"
	if query.Get("error") == "access_denied" {
		outcome = "cancelled"
	} else {
		next, err := a.github().FinishConnect(r.Context(), currentUser(r).ID, flow, query.Get("state"), query.Get("code"))
		if err != nil {
			slog.WarnContext(r.Context(), "github account not connected", "request_id", requestID(r.Context()), "error", err)
			outcome = "failed"
		} else if next != "" {
			redirect(w, r, next)
			return nil
		}
	}
	redirect(w, r, a.Config.WebURL+githubPage+"?github="+outcome)
	return nil
}

func (a *API) githubInstall(w http.ResponseWriter, r *http.Request) error {
	address, err := a.github().InstallURL(r.Context())
	if err != nil {
		return err
	}
	redirect(w, r, address)
	return nil
}

// githubInstalled is where GitHub sends people who chose their repositories. It
// ignores the installation in the address, which anybody could make up.
func (a *API) githubInstalled(w http.ResponseWriter, r *http.Request) error {
	outcome := "connected"
	if r.URL.Query().Get("setup_action") == "request" {
		// A member asked an owner of the organization.
		outcome = "requested"
	}
	redirect(w, r, a.Config.WebURL+githubPage+"?github="+outcome)
	return nil
}

func (a *API) githubRepositories(w http.ResponseWriter, r *http.Request) error {
	list, err := a.github().Repositories(r.Context(), currentUser(r).ID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) githubBranches(w http.ResponseWriter, r *http.Request) error {
	list, err := a.github().Branches(r.Context(), currentUser(r).ID, r.URL.Query().Get("repository"))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) setAutoDeploy(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownCode(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Enabled bool `json:"enabled"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.SetAutoDeploy(r.Context(), d.Deployment, in.Enabled); err != nil {
		return err
	}
	return a.getDeployment(w, r)
}

func (a *API) adminGitHub(w http.ResponseWriter, r *http.Request) error {
	status, err := a.github().Status(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, status)
}

func (a *API) adminRegisterGitHub(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.GitHubRegisterInput](w, r)
	if err != nil {
		return err
	}
	form, flow, err := a.github().BeginRegistration(r.Context(), currentUser(r).ID, in)
	if err != nil {
		return err
	}
	a.setCookie(w, githubFlowCookie, flow, int(service.GitHubStepTTL/time.Second))
	return ok(w, http.StatusOK, form)
}

func (a *API) adminGitHubRegistered(w http.ResponseWriter, r *http.Request) error {
	query, flow, outcome := r.URL.Query(), a.cookieValue(r, githubFlowCookie), "registered"
	a.setCookie(w, githubFlowCookie, "", -1)
	if err := a.github().FinishRegistration(r.Context(), currentUser(r).ID, flow, query.Get("state"), query.Get("code")); err != nil {
		slog.ErrorContext(r.Context(), "github registration failed", "request_id", requestID(r.Context()), "error", err)
		outcome = "failed"
	}
	redirect(w, r, a.Config.WebURL+adminGitHubPage+"?github="+outcome)
	return nil
}

func (a *API) adminDeleteGitHub(w http.ResponseWriter, r *http.Request) error {
	if err := a.Store.DeleteGitHubApp(r.Context()); err != nil {
		return err
	}
	return a.adminGitHub(w, r)
}
