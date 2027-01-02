package app

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/service"
)

// TestMissedRenewalOfAnUploadedApp takes one service through the features that
// touch it: ZIP upload, database engine, backups, renewal, alerts and restore.
func TestMissedRenewalOfAnUploadedApp(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	up := budi.upload(201, map[string]string{"index.html": "x"})
	app := backend("api-budi")
	app["source_type"], app["repo_or_image"], app["upload_id"] = "zip_app", "", up["id"]
	ids, order := budi.place(object{"package_id": 4, "database_package_id": 7, "database_engine": "postgresql", "app": app})
	id, path := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	budi.pay(order)
	admin.awaitStatus(id, "active")

	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := &backupEnv{env: e, admin: admin, client: budi, id: id, path: path, console: fmt.Sprintf("/admin/backups/%d", id), db: db}
	b.keep(14)
	e.exec.setData(appNode, "paid")
	b.night()
	saved := b.backups()
	if len(saved) != 1 {
		t.Fatalf("got backups %v", saved)
	}

	// Nobody pays the next term.
	e.endIn(budi, id, order, 6*dayM)
	e.renew()
	next := num(budi.renewal(id)["invoice_id"])
	e.endIn(budi, id, order, -4*dayM)
	// The database check can come first, and then locks the database.
	if err := e.app.Deployments.CheckDatabases(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := budi.want(200, "GET", path+"/database", nil); got["is_over_limit"] != true {
		t.Fatalf("unexpected database %v", got)
	}
	e.renew()
	admin.awaitStatus(id, "suspended")

	// It is down on purpose, so staff hears nothing.
	health := &fakeHealth{down: map[string]bool{"api-budi.heysite.cloud": true}}
	alerts := &service.Alerts{Store: e.store, Checker: health, Mail: e.app.Mail, SitesDomain: "heysite.cloud"}
	for range 4 {
		if err := alerts.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.mails(box, "tidak menjawab"); len(got) != 0 {
		t.Fatalf("a suspended service must not raise an alert: %v", got)
	}

	// Its data and its project stay, and it cannot be brought back unpaid.
	b.night()
	if got := b.backups(); len(got) != 1 {
		t.Fatalf("got backups %v", got)
	}
	budi.want(409, "POST", path+"/restore", object{"backup_id": saved[0]["id"]})
	budi.want(409, "POST", path+"/redeploy", nil)
	for range 7 {
		budi.upload(201, map[string]string{"index.html": "unused"})
	}

	// Staff moves it meanwhile, which does not start it.
	for _, node := range []int{1, 2} {
		admin.moved(id, node)
		admin.finished(id)
	}
	admin.awaitStatus(id, "suspended")

	budi.pay(next)
	admin.awaitStatus(id, "active")
	e.awaitWritable(budi, path+"/database")
	budi.want(202, "POST", path+"/redeploy", nil)
	admin.awaitStatus(id, "active")
	e.exec.setData(appNode, "broken")
	budi.want(202, "POST", path+"/restore", object{"backup_id": saved[0]["id"]})
	admin.awaitStatus(id, "active")
	if got := e.exec.getData(appNode); got != "paid" {
		t.Fatalf("the database holds %q: %s", got, b.clientLogs())
	}

	// The sale is one backend with a database, paid twice.
	kinds := admin.want(200, "GET", "/admin/analytics", nil)["order_kinds"].([]any)
	if len(kinds) != 1 || !strings.Contains(kinds[0].(object)["kind"].(string), "backend") {
		t.Fatalf("unexpected kinds %v", kinds)
	}
}

// The endpoints that arrived with renewals, backups, alerts and uploads.
func TestNewConsoleFeaturesNeedTheirPermission(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	for name, allowed := range map[string]string{"backups": "/admin/backups", "monitoring": "/admin/monitoring/incidents"} {
		mail := name + "@heycloud.id"
		admin.want(201, "POST", "/admin/admins", object{"name": name, "email": mail, "password": "staff-password-1", "permissions": []string{name}, "is_active": true})
		staff := e.login(mail, "staff-password-1")
		for _, path := range []string{"/admin/backups", "/admin/monitoring/incidents"} {
			want := 403
			if path == allowed {
				want = 200
			}
			if got, _, body := staff.do("GET", path, nil); got != want {
				t.Errorf("%s: GET %s got %d, want %d: %s", name, path, got, want, body)
			}
		}
	}
}

// TestStandaloneDatabaseGrows sells a database without a backend together with
// backups, and then upgrades it.
func TestStandaloneDatabaseGrows(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	order := alone("data-kasir", "postgresql")
	order["backup_addon_id"] = budi.addonID(7)
	ids, inv := budi.place(order)
	id, path := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	if got := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil); num(got["amount_idr"]) != 49_000+5_000 {
		t.Fatalf("unexpected invoice %v", got)
	}
	budi.pay(inv)
	node := admin.awaitStatus(id, "active")["node_ip"].(string)
	port := num(budi.connection(id)["port"])

	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := &backupEnv{env: e, admin: admin, client: budi, id: id, path: path, console: fmt.Sprintf("/admin/backups/%d", id), db: db}
	e.exec.setData(node, "saved")
	b.night()
	saved := b.backups()
	if len(saved) != 1 || num(b.plan()["days"]) != 7 {
		t.Fatalf("got backups %v and plan %v", saved, b.plan())
	}
	if status, _, _ := budi.do("GET", fmt.Sprintf("%s/backups/%d/download", path, num(saved[0]["id"])), nil); status != 200 {
		t.Fatalf("the download answers %d", status)
	}

	// It is no website and no application.
	if got := budi.want(200, "GET", path+"/upgrade", nil); got["blocked"] != "upgrade_unavailable" {
		t.Fatalf("got %v", got)
	}
	if got := budi.want(200, "GET", path+"/storage", nil); got["blocked"] != "storage_unused" {
		t.Fatalf("got %v", got)
	}
	budi.want(404, "GET", path+"/update", nil)

	_, options := budi.options(path + "/database")
	if len(options) != 2 || options[8]["has_room"] != true {
		t.Fatalf("unexpected options %v", options)
	}
	budi.pay(num(budi.upgrade(path+"/database", 8)["id"]))
	admin.awaitStatus(id, "active")
	d := budi.want(200, "GET", path, nil)
	view := d["database"].(object)
	if d["package_name"] != "Database Sedang" || view["package_name"] != "Database Sedang" || num(view["limit_mb"]) != 5120 {
		t.Fatalf("unexpected service %v", d)
	}
	site := e.exec.lastSite()
	if site.Database.RAMMB != 1024 || site.Database.Public == nil || site.Database.Public.Port != port {
		t.Fatalf("unexpected site %+v", site.Database)
	}

	// Restoring keeps it a database that is reachable at the same address.
	budi.want(202, "POST", path+"/restore", object{"backup_id": saved[0]["id"]})
	admin.awaitStatus(id, "active")
	if got := e.exec.lastSite().Database.Public; got == nil || got.Port != port {
		t.Fatalf("unexpected access %+v", got)
	}
	if got := b.plan(); num(got["days"]) != 7 || num(got["renewal_idr"]) != 99_000+5_000 {
		t.Fatalf("got %v", got)
	}
}

// TestAccountChangesWithTheSecondStep keeps a client signed in who changes the
// account, and asks for a code besides the password.
func TestAccountChangesWithTheSecondStep(t *testing.T) {
	e := newEnv(t)
	client := e.client("budi@example.com")
	client.turnOn("budi@example.com", oldPassword)
	if got := client.want(403, "PUT", "/account/password", object{"current_password": oldPassword, "password": "baru-456789"}); got["code"] != "two_step_code_required" {
		t.Fatalf("got %v", got)
	}
	client.want(204, "PUT", "/account/password", object{"current_password": oldPassword, "password": "baru-456789", "code": e.recoveryCode("budi@example.com")})
	client.want(200, "GET", "/auth/me", nil)
	client.want(204, "POST", "/account/sessions/end-others", nil)
	client.want(200, "GET", "/auth/me", nil)
	client.want(403, "POST", "/account/delete", object{"password": "baru-456789"})
	client.want(204, "POST", "/account/delete", object{"password": "baru-456789", "code": e.recoveryCode("budi@example.com")})
	var left int
	if e.row(&left, "SELECT COUNT(*) FROM two_step_logins"); left != 0 {
		t.Fatal("the second step of a deleted account must be gone")
	}
}
