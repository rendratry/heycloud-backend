package handler

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/photo"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// photoWindow is enough for a large photo over a slow phone connection.
const photoWindow = 3 * time.Minute

func (a *API) listAddons(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.Addons(r.Context(), "", true)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) getStorage(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	p, err := a.Billing.StoragePlan(r.Context(), d.Deployment)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, p)
}

func (a *API) addStorage(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		AddonID int64 `json:"addon_id" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	inv, err := a.Billing.AddStorage(r.Context(), d.Deployment, in.AddonID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, inv)
}

func (a *API) keepStorage(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Renew *bool `json:"renew" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Billing.KeepStorage(r.Context(), d.Deployment, *in.Renew); err != nil {
		return err
	}
	return a.getStorage(w, r)
}

func (a *API) savePhoto(w http.ResponseWriter, r *http.Request) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "image/") {
		return domain.E(domain.KindInvalid, "invalid_photo", "send an image as the body")
	}
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	control, deadline := http.NewResponseController(w), time.Now().Add(photoWindow)
	if err := errors.Join(control.SetReadDeadline(deadline), control.SetWriteDeadline(deadline)); err != nil {
		return err
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, photo.MaxUpload))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return domain.E(domain.KindInvalid, "photo_too_large", "the photo is larger than %d MB", photo.MaxUpload>>20)
	}
	if err != nil {
		return domain.E(domain.KindInvalid, "upload_interrupted", "the upload stopped before the end")
	}
	value, err := a.Photos.Save(r.Context(), d.Deployment, d.Features, raw)
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, map[string]string{"value": value})
}

// getPhoto needs no session: the page is public, and the name cannot be guessed.
func (a *API) getPhoto(w http.ResponseWriter, r *http.Request) error {
	f, err := a.Photos.Open(chi.URLParam(r, "name"))
	if errors.Is(err, os.ErrNotExist) {
		return domain.NotFound("photo")
	}
	if err != nil {
		return err
	}
	defer f.Close()
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("Cache-Control", "private, max-age=86400, immutable")
	http.ServeContent(w, r, f.Name(), time.Time{}, f)
	return nil
}

// --- Admin -----------------------------------------------------------------

func (a *API) adminListAddons(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.Addons(r.Context(), "", false)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) saveAddon(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	in, err := decode[service.AddonInput](w, r)
	if err != nil {
		return err
	}
	saved, err := a.Billing.SaveAddon(r.Context(), id, in)
	if err != nil {
		return err
	}
	return ok(w, status, saved)
}

func (a *API) adminCreateAddon(w http.ResponseWriter, r *http.Request) error {
	return a.saveAddon(w, r, 0, http.StatusCreated)
}

func (a *API) adminUpdateAddon(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return a.saveAddon(w, r, id, http.StatusOK)
}
