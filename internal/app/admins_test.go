package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

func (e *env) login(email, password string) *session {
	s := e.anonymous()
	s.want(200, "POST", "/auth/login", object{"email": email, "password": password})
	return s
}

func staff(email string, extra object, features ...string) object {
	o := object{"name": "Sari", "email": email, "password": "kata-sandi-sari", "permissions": features, "is_active": true}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func TestAdminAccounts(t *testing.T) {
	e := newEnv(t)
	root := e.admin()
	created := root.want(201, "POST", "/admin/admins", staff("Sari@HeyCloud.id", nil, "orders", "vouchers"))
	path := fmt.Sprintf("/admin/admins/%d", num(created["id"]))
	if created["role"] != "admin" || created["email"] != "sari@heycloud.id" || created["is_active"] != true || created["password_hash"] != nil {
		t.Fatalf("unexpected admin %v", created)
	}
	sari := e.login("sari@heycloud.id", "kata-sandi-sari")
	if me := sari.want(200, "GET", "/auth/me", nil); fmt.Sprint(me["permissions"]) != "[orders vouchers]" {
		t.Fatalf("unexpected account %v", me)
	}
	sari.want(200, "GET", "/admin/invoices", nil)
	sari.want(200, "GET", "/admin/vouchers", nil)
	sari.want(403, "GET", "/admin/nodes", nil)
	sari.want(403, "GET", "/admin/overview", nil)

	// An admin cannot reach admin accounts, its own included.
	sari.want(403, "GET", "/admin/admins", nil)
	sari.want(403, "POST", "/admin/admins", staff("eve@heycloud.id", nil, "nodes"))
	sari.want(403, "PUT", path, staff("sari@heycloud.id", nil, "nodes"))

	for code, in := range map[string]object{
		"invalid_permission": staff("a@heycloud.id", nil, "admins"),
		"password_required":  staff("a@heycloud.id", object{"password": ""}, "orders"),
		"validation_failed":  staff("a@heycloud.id", object{"password": "short"}, "orders"),
	} {
		if got := root.want(422, "POST", "/admin/admins", in); got["code"] != code {
			t.Fatalf("got %v, want %s", got, code)
		}
	}
	root.want(422, "POST", "/admin/admins", staff("a@heycloud.id", object{"permissions": []string{}}))
	root.want(409, "POST", "/admin/admins", staff("admin@heycloud.id", nil, "orders"))

	// Clients and superadmins are not managed here.
	e.client("budi@example.com")
	for _, email := range []string{"admin@heycloud.id", "budi@example.com"} {
		u, err := e.store.UserByEmail(context.Background(), email)
		if err != nil {
			t.Fatal(err)
		}
		other := fmt.Sprintf("/admin/admins/%d", u.ID)
		root.want(404, "PUT", other, staff(email, nil, "orders"))
		root.want(404, "DELETE", other, nil)
	}

	// Changed features apply to the open session.
	root.want(200, "PUT", path, staff("sari@heycloud.id", object{"password": ""}, "nodes"))
	sari.want(200, "GET", "/admin/nodes", nil)
	sari.want(403, "GET", "/admin/invoices", nil)

	// A new password ends the open session.
	root.want(200, "PUT", path, staff("sari@heycloud.id", object{"password": "kata-sandi-baru"}, "nodes"))
	sari.want(401, "GET", "/admin/nodes", nil)
	sari = e.login("sari@heycloud.id", "kata-sandi-baru")

	// So does deactivating, and it blocks signing in.
	root.want(200, "PUT", path, staff("sari@heycloud.id", object{"password": "", "is_active": false}, "nodes"))
	sari.want(401, "GET", "/admin/nodes", nil)
	if got := sari.want(403, "POST", "/auth/login", object{"email": "sari@heycloud.id", "password": "kata-sandi-baru"}); got["code"] != "account_disabled" {
		t.Fatalf("unexpected error %v", got)
	}
	sari.want(401, "POST", "/auth/login", object{"email": "sari@heycloud.id", "password": "salah-sekali"})

	root.want(204, "DELETE", path, nil)
	root.want(404, "DELETE", path, nil)
}

// Every console route must belong to a feature or to superadmins. A new route
// that is open to all admins, or to clients, fails here.
func TestConsoleRoutesAreGuarded(t *testing.T) {
	e := newEnv(t)
	root, client := e.admin(), e.client("budi@example.com")
	created := root.want(201, "POST", "/admin/admins", staff("sari@heycloud.id", nil, "overview"))
	sari := e.login("sari@heycloud.id", "kata-sandi-sari")
	// Reads that a second feature needs to show its own page.
	shared := map[string][]string{
		"GET /nodes":            {"backups", "deployments", "monitoring", "nodes"},
		"GET /deployments/{id}": {"deployments", "monitoring"},
	}
	superadminOnly := []string{"/admins"}
	// The path does not name the feature here.
	named := map[string]string{"invoices": "orders", "analytics": "overview", "tickets": "support"}

	const prefix = "/api/v1/admin"
	call := func(path string) string { return "/admin" + strings.ReplaceAll(path, "{id}", "999999") }
	type consoleRoute struct{ method, path string }
	routes := []consoleRoute{}
	err := chi.Walk(e.app.Handler.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, prefix+"/") {
			return nil
		}
		routes = append(routes, consoleRoute{method, strings.TrimPrefix(route, prefix)})
		return nil
	})
	if err != nil || len(routes) < 40 {
		t.Fatalf("walked %d routes: %v", len(routes), err)
	}

	open := map[consoleRoute][]string{}
	for _, f := range domain.Features {
		root.want(200, "PUT", fmt.Sprintf("/admin/admins/%d", num(created["id"])), staff("sari@heycloud.id", object{"password": ""}, f))
		for _, route := range routes {
			if status, _, _ := sari.do(route.method, call(route.path), nil); status != 403 {
				open[route] = append(open[route], f)
			}
		}
	}
	for _, route := range routes {
		method, path := route.method, route.path
		first := strings.Split(path, "/")[1]
		want := shared[method+" "+path]
		if want == nil && !slices.Contains(superadminOnly, "/"+first) {
			if want = []string{first}; named[first] != "" {
				want = []string{named[first]}
			}
		}
		if status, _, text := client.do(method, call(path), nil); status != 403 {
			t.Errorf("%s %s: a client got %d: %s", method, path, status, text)
		}
		got := open[route]
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s %s: open to %v, want %v", method, path, got, want)
		}
	}
}
