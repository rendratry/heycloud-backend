package handler

import (
	"net/http"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
)

// uploadWindow replaces the server's timeouts, which are too short to send a
// large file over a phone connection.
const uploadWindow = 20 * time.Minute

type uploadView struct {
	domain.AppUpload
	// ManagesPort is false when the project itself has to listen on PORT.
	ManagesPort bool `json:"manages_port"`
}

func viewUpload(u domain.AppUpload) *uploadView {
	return &uploadView{u, projectzip.ManagesPort(u.Kind)}
}

func (a *API) uploadRules(w http.ResponseWriter, _ *http.Request) error {
	return ok(w, http.StatusOK, map[string]any{"enabled": a.Uploads.Enabled, "max_bytes": projectzip.MaxUpload})
}

// createUpload takes the ZIP as the request body.
func (a *API) createUpload(w http.ResponseWriter, r *http.Request) error {
	if r.Header.Get("Content-Type") != "application/zip" {
		return domain.E(domain.KindInvalid, "invalid_upload", "send the ZIP as the body, with Content-Type application/zip")
	}
	control, deadline := http.NewResponseController(w), time.Now().Add(uploadWindow)
	if err := control.SetReadDeadline(deadline); err != nil {
		return err
	}
	if err := control.SetWriteDeadline(deadline); err != nil {
		return err
	}
	upload, err := a.Uploads.Save(r.Context(), currentUser(r).ID, r.URL.Query().Get("name"), http.MaxBytesReader(w, r.Body, projectzip.MaxUpload))
	if err != nil {
		return err
	}
	return ok(w, http.StatusCreated, viewUpload(upload))
}
