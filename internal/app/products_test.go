package app

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

func TestBundleOrder(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 10, "site": site("tokobudi", 1), "app": backend("api-tokobudi")})
	if len(ids) != 2 {
		t.Fatalf("got deployments %v", ids)
	}
	invoice := client.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	if num(invoice["amount_idr"]) != 149_000 || invoice["description"] != "Paket Lengkap Kecil" {
		t.Fatalf("unexpected invoice %v", invoice)
	}
	// Both parts lead to the same invoice.
	for _, id := range ids {
		if _, list, _ := client.do("GET", fmt.Sprintf("/invoices?deployment_id=%d", id), nil); len(list["data"].([]any)) != 1 {
			t.Fatalf("deployment %d has no invoice: %v", id, list)
		}
	}
	client.want(200, "PUT", fmt.Sprintf("/deployments/%d/app", ids[1]), object{"source_type": "docker_app", "repo_or_image": "acme/api:2",
		"container_port": 8000, "env": []object{{"key": "API_KEY", "value": "s3cret$HOME"}}})

	client.pay(inv)
	page, app := admin.awaitStatus(ids[0], "active"), admin.awaitStatus(ids[1], "active")
	if page["package_name"] != "Landing Page Kecil" || page["database"] != nil || page["expires_at"] == nil {
		t.Fatalf("unexpected landing page %v", page)
	}
	db := app["database"].(object)
	if app["package_name"] != "Backend Kecil" || db["status"] != "active" || num(db["limit_mb"]) != 1024 || app["expires_at"] == nil || db["expires_at"] == nil {
		t.Fatalf("unexpected backend %v", app)
	}

	// The limits come from the packages inside the bundle, and the login that
	// the client sees is the one the application gets.
	client.want(202, "POST", fmt.Sprintf("/deployments/%d/redeploy", ids[1]), nil)
	admin.awaitStatus(ids[1], "active")
	got := e.exec.lastSite()
	path := fmt.Sprintf("/deployments/%d/database", ids[1])
	login := client.want(200, "GET", path, nil)["login"].(object)
	if got.Database == nil || got.Database.Password != login["password"] || got.Database.RootPassword == login["password"] ||
		got.RAMMB != 512 || got.Database.RAMMB != 512 || got.Port != 8000 || got.RepoOrImage != "acme/api:2" {
		t.Fatalf("unexpected site %+v", got)
	}
	if len(got.Env) != 1 || got.Env[0].Value != "s3cret$HOME" {
		t.Fatalf("unexpected environment %v", got.Env)
	}

	// Secrets stay with their owner, encrypted at rest.
	e.client("sari@example.com").want(404, "GET", path, nil)
	for _, p := range []string{"/admin/deployments", fmt.Sprintf("/admin/deployments/%d", ids[1]), fmt.Sprintf("/admin/deployments/%d/logs", ids[1])} {
		if _, _, body := admin.do("GET", p, nil); strings.Contains(body, login["password"].(string)) || strings.Contains(body, "s3cret") || strings.Contains(body, "v1:") {
			t.Fatalf("%s leaks a secret: %s", p, body)
		}
	}
	d, _ := e.store.DeploymentByID(t.Context(), int64(ids[1]))
	if d.EncryptedEnv == nil || !strings.HasPrefix(*d.EncryptedEnv, "v1:") {
		t.Fatal("the environment must be encrypted at rest")
	}
}

func TestDatabaseAddedLater(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 4, "app": backend("api-budi")})
	path := fmt.Sprintf("/deployments/%d/database", ids[0])
	order := object{"package_id": 7, "billing_cycle": "yearly"}
	client.want(409, "POST", path, order) // the backend is not paid yet
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	client.want(404, "GET", path, nil)

	// An abandoned order frees the backend for another one.
	first := client.want(201, "POST", path, order)
	if num(first["amount_idr"]) != 490_000 {
		t.Fatalf("unexpected invoice %v", first)
	}
	client.want(409, "POST", path, order)
	if got := client.want(200, "GET", path, nil); got["login"] != nil {
		t.Fatalf("an unpaid database has no login: %v", got)
	}
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", num(first["id"])), nil)
	client.want(404, "GET", path, nil)
	if d := admin.awaitStatus(ids[0], "active"); d["database"] != nil {
		t.Fatalf("cancelling a database must leave the backend alone: %v", d)
	}

	// Paying while suspended waits for the backend to return.
	second := client.want(201, "POST", path, order)
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", ids[0]), nil)
	admin.awaitStatus(ids[0], "suspended")
	client.pay(num(second["id"]))
	if d := admin.awaitStatus(ids[0], "suspended"); d["database"].(object)["status"] != "queued" {
		t.Fatalf("unexpected deployment %v", d)
	}
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/unsuspend", ids[0]), nil)
	admin.awaitDatabase(ids[0], "active")
	if e.exec.lastSite().Database == nil {
		t.Fatal("the backend must be deployed again with its database")
	}

	// Full databases are reported once, and recover.
	for _, c := range []struct {
		usedMB int
		over   bool
	}{{2000, true}, {2100, true}, {10, false}} {
		e.exec.mu.Lock()
		e.exec.usage = c.usedMB
		e.exec.mu.Unlock()
		if err := e.app.Deployments.CheckDatabases(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := client.want(200, "GET", path, nil); num(got["used_mb"]) != c.usedMB || got["is_over_limit"] != c.over {
			t.Fatalf("unexpected usage %v", got)
		}
	}
	if _, _, logs := client.do("GET", fmt.Sprintf("/deployments/%d/logs", ids[0]), nil); strings.Count(logs, "Database penuh") != 1 {
		t.Fatalf("unexpected logs %s", logs)
	}
}

func (s *session) awaitDatabase(id int, status string) {
	s.t.Helper()
	for range 100 {
		d := s.awaitStatus(id, "active")
		if db, _ := d["database"].(object); db != nil && db["status"] == status {
			return
		}
	}
	s.t.Fatalf("the database of %d never became %s", id, status)
}

// The data must follow the backend, and never be overwritten by an old copy.
func TestMigrationMovesDatabaseOnce(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	if got := client.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil); num(got["amount_idr"]) != 128_000 || got["description"] != "Backend Kecil + Database Kecil" {
		t.Fatalf("unexpected invoice %v", got)
	}
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	if e.exec.lastSite().MoveDatabaseFrom != nil {
		t.Fatal("a new database has nothing to move")
	}
	node, provision := fmt.Sprintf("/admin/deployments/%d/node", ids[0]), fmt.Sprintf("/admin/deployments/%d/provision", ids[0])

	// After a failure the old node still holds the data, so a retry moves it.
	e.exec.setFail(errors.New("docker is down"))
	admin.want(202, "POST", provision, nil)
	admin.awaitStatus(ids[0], "failed")
	admin.want(200, "PUT", node, object{"node_id": 1})
	admin.want(202, "POST", provision, nil)
	admin.awaitStatus(ids[0], "failed")
	e.exec.setFail(nil)
	admin.want(202, "POST", provision, nil)
	admin.awaitStatus(ids[0], "active")
	if from := e.exec.lastSite().MoveDatabaseFrom; from == nil || from.IP != "203.0.113.20" {
		t.Fatalf("the database must be moved from the old node, got %+v", from)
	}
	admin.want(202, "POST", provision, nil)
	admin.awaitStatus(ids[0], "active")
	if e.exec.lastSite().MoveDatabaseFrom != nil {
		t.Fatal("a finished move must not be repeated")
	}
}

func TestClientsLearnWhyTheirAppFails(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 4, "app": backend("api-budi")})
	path := fmt.Sprintf("/deployments/%d", ids[0])
	e.exec.setFail(&orchestrator.ClientError{Message: "Dockerfile tidak ditemukan"})
	client.pay(inv)
	admin.awaitStatus(ids[0], "failed")
	if _, _, logs := client.do("GET", path+"/logs", nil); !strings.Contains(logs, "Dockerfile tidak ditemukan") || strings.Contains(logs, "Tim Hey Cloud") {
		t.Fatalf("unexpected logs %s", logs)
	}
	e.exec.setFail(nil)
	good := object{"source_type": "git_app", "repo_or_image": "https://github.com/acme/api", "container_port": 8080, "env": []object{}}
	for _, key := range []string{"PORT", "1A", "A-B", "A\nB"} {
		bad := object{"source_type": "docker_app", "repo_or_image": "nginx", "container_port": 80, "env": []object{{"key": key, "value": "1"}}}
		if got := client.want(422, "PUT", path+"/app", bad); got["code"] != "invalid_env" {
			t.Fatalf("%q: unexpected error %v", key, got)
		}
	}
	e.client("sari@example.com").want(404, "PUT", path+"/app", good)
	client.want(200, "PUT", path+"/app", good)
	if d := admin.awaitStatus(ids[0], "active"); d["template_type"] != "git_app" {
		t.Fatalf("unexpected deployment %v", d)
	}
	// Websites have no application settings.
	page, _ := client.order("tokobudi")
	client.want(404, "GET", fmt.Sprintf("/deployments/%d/app", page), nil)
	client.want(404, "POST", fmt.Sprintf("/deployments/%d/redeploy", page), nil)
}

func TestPackageRules(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	in := func(product string, extra object) object {
		o := object{"product": product, "slug": "uji", "name": "Uji", "price_monthly_idr": 10_000, "price_yearly_idr": 100_000, "is_active": true,
			"features": object{"storage_gb": 0, "ram_mb": 512, "cpu": 1, "items": []string{}}}
		for k, v := range extra {
			o[k] = v
		}
		return o
	}
	for _, c := range []struct {
		code string
		body object
	}{
		{"storage_required", in("database", nil)},
		{"storage_required", in("landing_page", nil)},
		{"limits_too_low", in("backend", object{"features": object{"storage_gb": 1, "ram_mb": 0, "cpu": 1}})},
		{"invalid_bundle", in("bundle", nil)},
		{"invalid_bundle", in("bundle", object{"bundle": object{"landing_page_id": 4, "backend_id": 1, "database_id": 7}})},
		{"invalid_bundle", in("backend", object{"bundle": object{"landing_page_id": 1, "backend_id": 4, "database_id": 7}})},
	} {
		if got := admin.want(422, "POST", "/admin/packages", c.body); got["code"] != c.code {
			t.Errorf("got %v, want %s", got["code"], c.code)
		}
	}
	p := admin.want(201, "POST", "/admin/packages", in("bundle", object{"bundle": object{"landing_page_id": 1, "backend_id": 5, "database_id": 9}}))
	if num(p["bundle"].(object)["backend_id"]) != 5 {
		t.Fatalf("unexpected package %v", p)
	}
	if got := admin.want(409, "PUT", fmt.Sprintf("/admin/packages/%d", num(p["id"])), in("backend", nil)); got["code"] != "product_fixed" {
		t.Fatalf("unexpected error %v", got)
	}
}

func TestBundleExpiryClosesEveryPart(t *testing.T) {
	e := newEnv(t)
	client := e.client("budi@example.com")
	ids, inv := client.place(object{"package_id": 10, "site": site("tokobudi", 1), "app": backend("api-tokobudi")})
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE invoices SET due_at = 1 WHERE id = ?", inv); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Billing.ExpireOverdue(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if d := client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil); d["status"] != "cancelled" || d["database"] != nil {
			t.Fatalf("unexpected deployment %v", d)
		}
	}
}

func TestDatabaseEngines(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	login := func(id int) object {
		return client.want(200, "GET", fmt.Sprintf("/deployments/%d/database", id), nil)
	}

	// With a backend.
	ids, inv := client.place(object{"package_id": 4, "database_package_id": 7, "database_engine": "postgresql", "app": backend("api-budi")})
	client.pay(inv)
	d := admin.awaitStatus(ids[0], "active")
	if d["database"].(object)["engine"] != "postgresql" || e.exec.lastSite().Database.Engine != "postgresql" {
		t.Fatalf("unexpected backend %v", d)
	}
	if l := login(ids[0])["login"].(object); num(l["port"]) != 5432 || !strings.HasPrefix(l["url"].(string), "postgresql://app:") || len(l["env"].([]any)) != 6 {
		t.Fatalf("unexpected login %v", l)
	}

	// In a bundle. Valkey keeps its data in RAM, so RAM sets the limit.
	ids, inv = client.place(object{"package_id": 10, "database_engine": "valkey", "site": site("tokobudi", 1), "app": backend("api-toko")})
	client.pay(inv)
	d = admin.awaitStatus(ids[1], "active")
	if db := d["database"].(object); db["engine"] != "valkey" || num(db["limit_mb"]) != 256 {
		t.Fatalf("unexpected backend %v", d)
	}

	// Added later. Clients that send no engine get MySQL.
	ids, inv = client.place(object{"package_id": 4, "app": backend("api-lain")})
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	path := fmt.Sprintf("/deployments/%d/database", ids[0])
	client.want(422, "POST", path, object{"package_id": 7, "billing_cycle": "monthly", "engine": "oracle"})
	first := client.want(201, "POST", path, object{"package_id": 7, "billing_cycle": "monthly"})
	if got := login(ids[0]); got["engine"] != "mysql" {
		t.Fatalf("unexpected database %v", got)
	}
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", num(first["id"])), nil)
	client.want(201, "POST", path, object{"package_id": 7, "billing_cycle": "monthly", "engine": "mariadb"})
	if got := login(ids[0]); got["engine"] != "mariadb" {
		t.Fatalf("unexpected database %v", got)
	}
}
