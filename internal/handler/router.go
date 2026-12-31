// Package handler exposes the REST API.
package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/rendratry/heycloud-backend/internal/repository"
)

func New(store *repository.Store) http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		if err := store.Ping(req.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok")) //nolint:errcheck
	})
	return r
}
