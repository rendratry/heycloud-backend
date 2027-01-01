package handler

import (
	"database/sql"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/rendratry/heycloud-backend/internal/avatar"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// settingsPage is where the website connects a Google account.
const settingsPage = "/dashboard/settings"

func requireClient(next http.Handler) http.Handler {
	return endpoint(func(w http.ResponseWriter, r *http.Request) error {
		if currentUser(r).Role != domain.RoleClient {
			return domain.E(domain.KindForbidden, "clients_only", "staff accounts have no account settings here")
		}
		next.ServeHTTP(w, r)
		return nil
	})
}

func (a *API) getAccount(w http.ResponseWriter, r *http.Request) error {
	account, err := a.Accounts.Get(r.Context(), currentUser(r).ID)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, account)
}

// accountChange decodes the input, applies it and returns the account.
func accountChange[T any](a *API, change func(r *http.Request, u domain.User, in T) error) endpoint {
	return func(w http.ResponseWriter, r *http.Request) error {
		in, err := decode[T](w, r)
		if err != nil {
			return err
		}
		if err := change(r, currentUser(r), in); err != nil {
			return err
		}
		return a.getAccount(w, r)
	}
}

func (a *API) saveAvatar(w http.ResponseWriter, r *http.Request) error {
	if kind := r.Header.Get("Content-Type"); kind != "image/jpeg" && kind != "image/png" {
		return domain.E(domain.KindInvalid, "invalid_avatar", "send a JPEG or PNG as the body")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, avatar.MaxUpload))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return domain.E(domain.KindInvalid, "avatar_too_large", "the photo is larger than %d MB", avatar.MaxUpload>>20)
	}
	if err != nil {
		return domain.E(domain.KindInvalid, "upload_interrupted", "the upload stopped before the end")
	}
	if err := a.Accounts.SaveAvatar(r.Context(), currentUser(r).ID, raw); err != nil {
		return err
	}
	return a.getAccount(w, r)
}

func (a *API) deleteAvatar(w http.ResponseWriter, r *http.Request) error {
	if err := a.Accounts.DeleteAvatar(r.Context(), currentUser(r).ID); err != nil {
		return err
	}
	return a.getAccount(w, r)
}

// getAvatar needs no session: the key cannot be guessed, and a new photo gets a
// new key.
func (a *API) getAvatar(w http.ResponseWriter, r *http.Request) error {
	raw, err := a.Store.AvatarByKey(r.Context(), chi.URLParam(r, "key"))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("avatar")
	}
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("Cache-Control", "private, max-age=86400, immutable")
	w.Write(raw) //nolint:errcheck // the client is gone
	return nil
}

// renewSession keeps this browser signed in after all sessions were ended.
func (a *API) renewSession(w http.ResponseWriter, r *http.Request) error {
	u, err := a.Store.UserByID(r.Context(), currentUser(r).ID)
	if err != nil {
		return err
	}
	token, err := a.Auth.RenewSession(r.Context(), u)
	if err != nil {
		return err
	}
	a.setSessionCookie(w, token)
	return nil
}

func (a *API) changePassword(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.ChangePasswordInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Accounts.ChangePassword(r.Context(), currentUser(r), in); err != nil {
		return err
	}
	if err := a.renewSession(w, r); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) endOtherSessions(w http.ResponseWriter, r *http.Request) error {
	if err := a.Accounts.EndSessions(r.Context(), currentUser(r).ID); err != nil {
		return err
	}
	if err := a.renewSession(w, r); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) requestEmail(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.ChangeEmailInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Accounts.RequestEmail(r.Context(), currentUser(r), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) confirmEmail(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.ConfirmEmailInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Accounts.ConfirmEmail(r.Context(), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) requestVerification(w http.ResponseWriter, r *http.Request) error {
	if err := a.Accounts.RequestVerification(r.Context(), currentUser(r)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) verifyEmail(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.ConfirmEmailInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Accounts.VerifyEmail(r.Context(), in); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) connectGoogle(w http.ResponseWriter, r *http.Request) error {
	p, err := a.googleProfile(r)
	if err != nil {
		var known *domain.Error
		if errors.As(err, &known) && known.Kind == domain.KindUnauthorized {
			// The session is fine, only the trip to Google is too long ago.
			return domain.E(domain.KindConflict, known.Code, "%s", known.Message)
		}
		return err
	}
	in, err := decode[service.PasswordInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Accounts.ConnectGoogle(r.Context(), currentUser(r), p, in); err != nil {
		return err
	}
	a.setCookie(w, googleProfileCookie, "", -1)
	return a.getAccount(w, r)
}

func (a *API) deleteAccount(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.PasswordInput](w, r)
	if err != nil {
		return err
	}
	if err := a.Accounts.Delete(r.Context(), currentUser(r), in); err != nil {
		return err
	}
	a.setCookie(w, sessionCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// exportLimit is far above what one client can have.
const exportLimit = 100_000

type exportedService struct {
	deploymentView
	Content domain.Content `json:"content"`
}

// exportAccount is a copy of the client's data for other systems to read. It
// leaves out secrets, and the content of databases, which have their own logins.
func (a *API) exportAccount(w http.ResponseWriter, r *http.Request) error {
	ctx, id := r.Context(), currentUser(r).ID
	account, err := a.Accounts.Get(ctx, id)
	if err != nil {
		return err
	}
	rows, _, err := a.Store.DeploymentRows(ctx, repository.DeploymentFilter{UserID: id, Limit: exportLimit})
	if err != nil {
		return err
	}
	views, err := a.views(ctx, rows)
	if err != nil {
		return err
	}
	services := make([]exportedService, len(views))
	for i, v := range views {
		services[i] = exportedService{v, rows[i].Content}
	}
	invoices, _, err := a.Store.InvoiceRows(ctx, repository.InvoiceFilter{UserID: id, Limit: exportLimit})
	if err != nil {
		return err
	}
	list, _, err := a.Store.TicketRows(ctx, repository.TicketFilter{UserID: id, Limit: exportLimit})
	if err != nil {
		return err
	}
	tickets := make([]service.TicketDetail, len(list))
	for i, t := range list {
		messages, err := a.Store.TicketMessages(ctx, t.ID)
		if err != nil {
			return err
		}
		for j := range messages {
			if messages[j].IsStaff {
				messages[j].AuthorName = "Hey Cloud"
			}
		}
		tickets[i] = service.TicketDetail{TicketRow: t, Messages: messages}
	}
	connection, err := a.Deployments.GitHub.Connection(ctx, id)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Disposition", `attachment; filename="data-heycloud.json"`)
	writeJSON(w, http.StatusOK, map[string]any{
		"exported_at": repository.Now(), "time_format": "Unix epoch milliseconds (UTC)",
		"account":  map[string]any{"user": account.User, "has_password": account.HasPassword, "google_linked": account.GoogleLinked, "github_login": connection.Login, "billing": account.Billing},
		"services": services, "invoices": invoices, "tickets": tickets,
	})
	return nil
}
