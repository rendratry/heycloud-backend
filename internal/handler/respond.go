package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-playground/validator/v10"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/projectzip"
)

const maxBody = 1 << 20

type errorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
	// Problems say why an uploaded project was refused.
	Problems []projectzip.Problem `json:"problems,omitempty"`
}

type pageMeta struct {
	Page    int `json:"page"`
	PerPage int `json:"per_page"`
	Total   int `json:"total"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body) //nolint:errcheck // the client is gone
}

func ok(w http.ResponseWriter, status int, data any) error {
	writeJSON(w, status, map[string]any{"data": data})
	return nil
}

func okPage(w http.ResponseWriter, data any, p page, total int) error {
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "meta": pageMeta{p.Page, p.PerPage, total}})
	return nil
}

var statusByKind = map[domain.ErrorKind]int{
	domain.KindInvalid:      http.StatusUnprocessableEntity,
	domain.KindUnauthorized: http.StatusUnauthorized,
	domain.KindForbidden:    http.StatusForbidden,
	domain.KindNotFound:     http.StatusNotFound,
	domain.KindConflict:     http.StatusConflict,
	domain.KindUpstream:     http.StatusBadGateway,
	domain.KindUnavailable:  http.StatusServiceUnavailable,
	domain.KindLimited:      http.StatusTooManyRequests,
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var known *domain.Error
	var invalid validator.ValidationErrors
	var rejected *projectzip.Rejected
	switch {
	case errors.As(err, &known):
		writeJSON(w, statusByKind[known.Kind], map[string]any{"error": errorBody{Code: known.Code, Message: known.Message}})
	case errors.As(err, &rejected):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": errorBody{Code: "project_rejected",
			Message: "the project did not pass the checks", Problems: rejected.Problems}})
	case errors.As(err, &invalid):
		fields := map[string]string{}
		for _, f := range invalid {
			_, name, _ := strings.Cut(f.Namespace(), ".")
			fields[name] = f.Tag()
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": errorBody{Code: "validation_failed", Message: "some fields are invalid", Fields: fields}})
	default:
		slog.ErrorContext(r.Context(), "request failed", "request_id", requestID(r.Context()), "path", r.URL.Path, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": errorBody{Code: "internal_error", Message: "something went wrong"}})
	}
}

// endpoint is a handler that reports failures by returning them.
type endpoint func(w http.ResponseWriter, r *http.Request) error

func (e endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := e(w, r); err != nil {
		writeError(w, r, err)
	}
}

var validate = func() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return name
	})
	return v
}()

// decode reads and validates a JSON body.
func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var in T
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return in, domain.E(domain.KindInvalid, "invalid_json", "request body is not valid: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return in, validate.Struct(in)
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		return 0, domain.NotFound("resource")
	}
	return id, nil
}

func queryInt(r *http.Request, key string) (int64, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, domain.E(domain.KindInvalid, "invalid_query", "%s must be a positive integer", key)
	}
	return n, nil
}

type page struct{ Page, PerPage int }

func (p page) offset() int { return (p.Page - 1) * p.PerPage }

func pagination(r *http.Request) (page, error) {
	n, err := queryInt(r, "page")
	if err != nil {
		return page{}, err
	}
	size, err := queryInt(r, "per_page")
	if err != nil {
		return page{}, err
	}
	if size == 0 {
		size = 20
	}
	return page{Page: int(min(max(n, 1), 1_000_000)), PerPage: int(min(size, 100))}, nil
}

type contextKey string

const (
	keyUser      contextKey = "user"
	keyRequestID contextKey = "request_id"
)

func currentUser(r *http.Request) domain.User {
	u, isUser := r.Context().Value(keyUser).(domain.User)
	if !isUser {
		panic(fmt.Sprintf("route %s is missing requireUser", r.URL.Path))
	}
	return u
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(keyRequestID).(string)
	return id
}
