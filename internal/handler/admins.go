package handler

import (
	"net/http"

	"github.com/rendratry/heycloud-backend/internal/service"
)

func (a *API) adminListAdmins(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.Admins(r.Context())
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) saveAdmin(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	in, err := decode[service.AdminInput](w, r)
	if err != nil {
		return err
	}
	u, err := a.Admins.Save(r.Context(), id, in)
	if err != nil {
		return err
	}
	return ok(w, status, u)
}

func (a *API) adminCreateAdmin(w http.ResponseWriter, r *http.Request) error {
	return a.saveAdmin(w, r, 0, http.StatusCreated)
}

func (a *API) adminUpdateAdmin(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return a.saveAdmin(w, r, id, http.StatusOK)
}

func (a *API) adminDeleteAdmin(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Admins.Delete(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
