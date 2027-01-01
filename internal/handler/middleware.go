package handler

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httprate"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func trace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := rand.Text()
		w.Header().Set("X-Request-ID", id)
		r = r.WithContext(context.WithValue(r.Context(), keyRequestID, id))
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		start := time.Now()
		defer func() {
			p := recover()
			if p != nil && p != http.ErrAbortHandler {
				slog.Error("handler panicked", "request_id", id, "panic", p, "stack", string(debug.Stack()))
				if ww.Status() == 0 {
					writeJSON(ww, http.StatusInternalServerError, map[string]any{"error": errorBody{Code: "internal_error", Message: "something went wrong"}})
				}
			}
			slog.Info("request", "request_id", id, "method", r.Method, "path", r.URL.Path, "status", ww.Status(),
				"duration_ms", time.Since(start).Milliseconds(), "ip", r.RemoteAddr)
			if p == http.ErrAbortHandler {
				panic(p) // The server closes the connection, so the client sees that the answer is incomplete.
			}
		}()
		next.ServeHTTP(ww, r)
	})
}

// secureHeaders are for browsers. Handlers that send a page or an image replace
// the policy with their own.
func (a *API) secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		if a.secureCookies() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// realIP trusts the last X-Forwarded-For entry, the one our own proxy added.
func realIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if ip := net.ParseIP(strings.TrimSpace(forwarded[len(forwarded)-1])); ip != nil {
			r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
		}
		next.ServeHTTP(w, r)
	})
}

func limit(requests int, window time.Duration) func(http.Handler) http.Handler {
	return httprate.Limit(requests, window, httprate.WithKeyFuncs(httprate.KeyByIP),
		httprate.WithLimitHandler(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": errorBody{Code: "rate_limited", Message: "too many requests, try again shortly"}})
		}))
}

func (a *API) requireUser(next http.Handler) http.Handler {
	return endpoint(func(w http.ResponseWriter, r *http.Request) error {
		u, err := a.Auth.Authenticate(r.Context(), a.cookieValue(r, sessionCookie))
		if err != nil {
			return err
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyUser, u)))
		return nil
	})
}

// allow admits superadmins, and admins who were given one of the features.
func allow(features ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return endpoint(func(w http.ResponseWriter, r *http.Request) error {
			if !currentUser(r).Can(features...) {
				return domain.E(domain.KindForbidden, "forbidden", "you have no access to this feature")
			}
			next.ServeHTTP(w, r)
			return nil
		})
	}
}

func requireSuperadmin(next http.Handler) http.Handler {
	return endpoint(func(w http.ResponseWriter, r *http.Request) error {
		if currentUser(r).Role != domain.RoleSuperadmin {
			return domain.E(domain.KindForbidden, "forbidden", "superadmin access is required")
		}
		next.ServeHTTP(w, r)
		return nil
	})
}
