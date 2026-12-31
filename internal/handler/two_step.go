package handler

import (
	"net/http"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// twoStepCookie proves the password, and nothing more, during the second step.
const twoStepCookie = "hc_two_step"

func (a *API) setTwoStepCookie(w http.ResponseWriter, token string) {
	a.setCookie(w, twoStepCookie, token, int(service.TwoStepTTL/time.Second))
}

// beginTwoStep answers a correct staff password. No session is opened yet.
func (a *API) beginTwoStep(w http.ResponseWriter, r *http.Request, u domain.User) error {
	token, stage, err := a.TwoStep.Begin(r.Context(), u)
	if err != nil {
		return err
	}
	a.setTwoStepCookie(w, token)
	return ok(w, http.StatusAccepted, map[string]service.Stage{"two_step": stage})
}

func (a *API) twoStepVerify(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.CodeInput](w, r)
	if err != nil {
		return err
	}
	u, session, err := a.TwoStep.Verify(r.Context(), a.cookieValue(r, twoStepCookie), in)
	if err != nil {
		return err
	}
	a.setCookie(w, twoStepCookie, "", -1)
	a.setSessionCookie(w, session)
	return ok(w, http.StatusOK, u)
}

func (a *API) twoStepSetup(w http.ResponseWriter, r *http.Request) error {
	setup, err := a.TwoStep.Setup(r.Context(), a.cookieValue(r, twoStepCookie))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, setup)
}

func (a *API) twoStepEnable(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.CodeInput](w, r)
	if err != nil {
		return err
	}
	u, codes, session, err := a.TwoStep.Enable(r.Context(), a.cookieValue(r, twoStepCookie), in)
	if err != nil {
		return err
	}
	a.setCookie(w, twoStepCookie, "", -1)
	a.setSessionCookie(w, session)
	return ok(w, http.StatusCreated, map[string]any{"user": u, "recovery_codes": codes})
}

func (a *API) twoStepStatus(w http.ResponseWriter, r *http.Request) error {
	status, err := a.TwoStep.Status(r.Context(), currentUser(r))
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, status)
}

func (a *API) twoStepRenewCodes(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.CodeInput](w, r)
	if err != nil {
		return err
	}
	codes, err := a.TwoStep.RenewCodes(r.Context(), currentUser(r), in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string][]string{"recovery_codes": codes})
}

func (a *API) twoStepReplace(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.CodeInput](w, r)
	if err != nil {
		return err
	}
	token, err := a.TwoStep.Replace(r.Context(), currentUser(r), in)
	if err != nil {
		return err
	}
	a.setTwoStepCookie(w, token)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) adminResetTwoStep(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	admin, err := a.Admins.Get(r.Context(), id)
	if err != nil {
		return err
	}
	if err := a.TwoStep.Reset(r.Context(), admin.User); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
