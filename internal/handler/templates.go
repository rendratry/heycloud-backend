package handler

import (
	"net/http"
	"strings"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/service"
	"github.com/rendratry/heycloud-backend/internal/sitepage"
)

// templateView is what clients choose from.
type templateView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (a *API) listTemplates(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.SiteTemplates(r.Context(), true)
	if err != nil {
		return err
	}
	views := make([]templateView, len(list))
	for i, t := range list {
		views[i] = templateView{t.ID, t.Name, t.Description}
	}
	return ok(w, http.StatusOK, views)
}

// previewTemplate serves the sample page itself, for an iframe or a new tab.
func (a *API) previewTemplate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	t, err := a.Templates.Get(r.Context(), id)
	if err != nil {
		return err
	}
	if !t.IsActive {
		return domain.NotFound("template")
	}
	page, err := sitepage.Preview(t)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	// The sandbox gives the page an origin of its own, so its scripts cannot
	// use the session cookie of the API host.
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox; frame-ancestors "+
		strings.Join(a.Config.AllowedOrigins, " "))
	_, err = w.Write([]byte(page))
	return err
}

type contentView struct {
	Fields  domain.TemplateFields `json:"fields"`
	Content domain.Content        `json:"content"`
}

func (a *API) getContent(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	if d.TemplateID == nil {
		return domain.NotFound("content")
	}
	t, err := a.Templates.Get(r.Context(), *d.TemplateID)
	if err != nil {
		return err
	}
	content, _ := sitepage.Clean(t.Fields, d.Content)
	return ok(w, http.StatusOK, contentView{t.Fields, content})
}

func (a *API) updateContent(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Content domain.Content `json:"content" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	if err := a.Deployments.SaveContent(r.Context(), d.Deployment, in.Content); err != nil {
		return err
	}
	return a.getContent(w, r)
}

// previewContent renders unsaved content, exactly as the site would show it.
func (a *API) previewContent(w http.ResponseWriter, r *http.Request) error {
	d, err := a.ownDeployment(r)
	if err != nil {
		return err
	}
	in, err := decode[struct {
		Content domain.Content `json:"content" validate:"required"`
	}](w, r)
	if err != nil {
		return err
	}
	if d.TemplateID == nil {
		return domain.NotFound("content")
	}
	t, err := a.Templates.Get(r.Context(), *d.TemplateID)
	if err != nil {
		return err
	}
	if _, err := sitepage.Clean(t.Fields, in.Content); err != nil {
		return err
	}
	page, err := sitepage.Render(t, d.SiteName, currentUser(r).Phone, in.Content)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]string{"html": page})
}

// --- Admin -----------------------------------------------------------------

func (a *API) adminListTemplates(w http.ResponseWriter, r *http.Request) error {
	list, err := a.Store.SiteTemplates(r.Context(), false)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, list)
}

func (a *API) adminGetTemplate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	t, err := a.Templates.Get(r.Context(), id)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, t)
}

func (a *API) saveTemplate(w http.ResponseWriter, r *http.Request, id int64, status int) error {
	in, err := decode[service.TemplateInput](w, r)
	if err != nil {
		return err
	}
	t, err := a.Templates.Save(r.Context(), id, in)
	if err != nil {
		return err
	}
	return ok(w, status, t)
}

func (a *API) adminCreateTemplate(w http.ResponseWriter, r *http.Request) error {
	return a.saveTemplate(w, r, 0, http.StatusCreated)
}

func (a *API) adminUpdateTemplate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	return a.saveTemplate(w, r, id, http.StatusOK)
}

func (a *API) adminDeleteTemplate(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Templates.Delete(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) adminPreviewTemplate(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[service.DraftInput](w, r)
	if err != nil {
		return err
	}
	page, err := a.Templates.Preview(in)
	if err != nil {
		return err
	}
	return ok(w, http.StatusOK, map[string]string{"html": page})
}
