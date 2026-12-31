package handler

import (
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// Both cookies are signed, short-lived and bound to the API host.
const (
	googleFlowCookie    = "hc_google_flow"
	googleProfileCookie = "hc_google_profile"
)

func (a *API) authProviders(w http.ResponseWriter, _ *http.Request) error {
	return ok(w, http.StatusOK, map[string]bool{"google": a.Google != nil, "password_reset": a.Passwords.Mail.Enabled()})
}

func (a *API) googleStart(w http.ResponseWriter, r *http.Request) error {
	if a.Google == nil {
		return domain.NotFound("route")
	}
	address, flow, err := a.Google.Begin(r.URL.Query().Get("next"), r.URL.Query().Get("connect") == "1")
	if err != nil {
		return err
	}
	a.setCookie(w, googleFlowCookie, flow, int(service.GoogleStepTTL/time.Second))
	redirect(w, r, address)
	return nil
}

// googleCallback always ends on the website, which explains the outcome and
// checks "next" before following it.
func (a *API) googleCallback(w http.ResponseWriter, r *http.Request) error {
	if a.Google == nil {
		return domain.NotFound("route")
	}
	query, flow := r.URL.Query(), a.cookieValue(r, googleFlowCookie)
	next, connect := a.Google.Next(flow)
	a.setCookie(w, googleFlowCookie, "", -1)
	a.setCookie(w, googleProfileCookie, "", -1)
	finish := func(page, outcome string) error {
		back := url.Values{}
		if outcome != "" {
			back.Set("google", outcome)
		}
		if next != "" {
			back.Set("next", next)
		}
		target := a.Config.WebURL + page
		if len(back) > 0 {
			target += "?" + back.Encode()
		}
		redirect(w, r, target)
		return nil
	}
	if connect {
		return a.googleConnected(w, r, flow)
	}
	failed := func(err error) error {
		slog.WarnContext(r.Context(), "google sign-in failed", "request_id", requestID(r.Context()), "error", err)
		return finish("/login", string(service.GoogleFailed))
	}

	if query.Get("error") == "access_denied" {
		return finish("/login", "cancelled")
	}
	profile, err := a.Google.Finish(r.Context(), flow, query.Get("state"), query.Get("code"))
	if err != nil {
		return failed(err)
	}
	u, outcome, err := a.Google.Resolve(r.Context(), profile)
	if err != nil {
		return failed(err)
	}
	switch outcome {
	case service.GoogleSignedIn:
		stage, err := a.beginTwoStep(w, r, u)
		if err != nil {
			return failed(err)
		}
		if stage != service.StageNone {
			return finish("/login", string(service.GoogleTwoStep))
		}
		if err := a.openSession(w, u); err != nil {
			return failed(err)
		}
		return finish("/login", "")
	case service.GoogleNew, service.GoogleLink:
		token, err := a.Google.SignProfile(profile)
		if err != nil {
			return failed(err)
		}
		a.setCookie(w, googleProfileCookie, token, int(service.GoogleStepTTL/time.Second))
		if outcome == service.GoogleNew {
			return finish("/register", string(outcome))
		}
	}
	return finish("/login", string(outcome))
}

// googleConnected ends a trip that started on the settings page. It never signs
// anyone in: the client confirms the link there with the password.
func (a *API) googleConnected(w http.ResponseWriter, r *http.Request, flow string) error {
	query, outcome := r.URL.Query(), "connect"
	if query.Get("error") == "access_denied" {
		outcome = "cancelled"
	} else {
		profile, err := a.Google.Finish(r.Context(), flow, query.Get("state"), query.Get("code"))
		var token string
		if err == nil {
			token, err = a.Google.SignProfile(profile)
		}
		if err != nil {
			slog.WarnContext(r.Context(), "google account not connected", "request_id", requestID(r.Context()), "error", err)
			outcome = string(service.GoogleFailed)
		} else {
			a.setCookie(w, googleProfileCookie, token, int(service.GoogleStepTTL/time.Second))
		}
	}
	redirect(w, r, a.Config.WebURL+settingsPage+"?google="+outcome)
	return nil
}

func (a *API) googleProfile(r *http.Request) (service.GoogleProfile, error) {
	if a.Google == nil {
		return service.GoogleProfile{}, domain.NotFound("route")
	}
	return a.Google.OpenProfile(a.cookieValue(r, googleProfileCookie))
}

// googlePending lets the website show whose account is being created or linked.
func (a *API) googlePending(w http.ResponseWriter, r *http.Request) error {
	p, err := a.googleProfile(r)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]string{"name": p.Name, "email": p.Email})
}

func (a *API) googleRegister(w http.ResponseWriter, r *http.Request) error {
	p, err := a.googleProfile(r)
	if err != nil {
		return err
	}
	in, err := decode[service.GoogleRegisterInput](w, r)
	if err != nil {
		return err
	}
	u, err := a.Google.Register(r.Context(), p, in)
	if err != nil {
		return err
	}
	a.setCookie(w, googleProfileCookie, "", -1)
	return a.startSession(w, http.StatusCreated, u)
}

// linkGoogle completes GoogleLink after a complete password login.
func (a *API) linkGoogle(w http.ResponseWriter, r *http.Request, u domain.User) error {
	p, err := a.googleProfile(r)
	if err != nil {
		return nil // nothing to link
	}
	if err := a.Google.Link(r.Context(), u, p); err != nil {
		return err
	}
	a.setCookie(w, googleProfileCookie, "", -1)
	return nil
}

func redirect(w http.ResponseWriter, r *http.Request, target string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target, http.StatusSeeOther)
}
