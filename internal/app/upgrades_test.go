package app

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/migrations"
)

func (s *session) options(path string) (object, map[int]object) {
	s.t.Helper()
	u := s.want(200, "GET", path+"/upgrade", nil)
	out := map[int]object{}
	for _, o := range u["options"].([]any) {
		out[num(o.(object)["package_id"])] = o.(object)
	}
	return u, out
}

func (s *session) upgrade(path string, packageID int) object {
	s.t.Helper()
	return s.want(200, "POST", path+"/upgrade", object{"package_id": packageID})
}

func TestUpgradeWebsite(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	admin.want(201, "POST", "/admin/vouchers", voucher("HEMAT10", nil))
	ids, order := budi.place(withVoucher("tokobudi", "HEMAT10"))
	id, path := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	if u, _ := budi.options(path); u["blocked"] != "invalid_state" {
		t.Fatalf("an unpaid order cannot be upgraded: %v", u)
	}
	budi.pay(order)
	admin.awaitStatus(id, "active")

	// The whole term is left, so the whole difference is due.
	u, options := budi.options(path)
	if u["blocked"] != "" || u["package_name"] != "Landing Page Kecil" || len(options) != 2 || options[2]["has_room"] != true ||
		num(options[2]["price_idr"]) != 99_000 || num(options[3]["price_idr"]) != 199_000 {
		t.Fatalf("unexpected options %v", u)
	}
	e.endIn(budi, id, order, 15*dayM)
	days := num(u["days_left"])
	u, options = budi.options(path)
	term := time.UnixMilli(expiry(budi, id))
	total := int(term.Sub(term.AddDate(0, -1, 0)).Hours()+12) / 24
	if num(u["days_left"]) != 15 || days < 28 || num(options[2]["amount_idr"]) != 50_000*15/total {
		t.Fatalf("unexpected price %v for a term of %d days", u, total)
	}
	sari.want(404, "GET", path+"/upgrade", nil)
	sari.want(404, "POST", path+"/upgrade", object{"package_id": 2})
	for _, other := range []int{1, 4, 11, 99} {
		if got := budi.want(409, "POST", path+"/upgrade", object{"package_id": other}); got["code"] != "not_an_upgrade" {
			t.Fatalf("unexpected error %v", got)
		}
	}

	// Asking twice gives one invoice, choosing another size replaces it.
	first := budi.upgrade(path, 3)
	if again := budi.upgrade(path, 3); num(again["id"]) != num(first["id"]) {
		t.Fatal("an open upgrade must be reused")
	}
	inv := budi.upgrade(path, 2)
	if got := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", num(first["id"])), nil); got["status"] != "cancelled" {
		t.Fatalf("unexpected invoice %v", got)
	}
	if num(inv["upgrade_of"]) != order || inv["voucher_id"] != nil || inv["description"] != "Upgrade Landing Page Kecil ke Landing Page Sedang" ||
		inv["period_end"] != u["expires_at"] {
		t.Fatalf("unexpected invoice %v", inv)
	}
	if u, _ := budi.options(path); num(u["invoice"].(object)["id"]) != num(inv["id"]) {
		t.Fatalf("the open invoice is missing: %v", u)
	}
	if got := e.exec.lastSite(); got.RAMMB != 128 {
		t.Fatal("nothing may change before the payment")
	}

	before := expiry(budi, id)
	budi.pay(num(inv["id"]))
	d := admin.awaitStatus(id, "active")
	if d["package_name"] != "Landing Page Sedang" || expiry(budi, id) != before || e.exec.lastSite().RAMMB != 256 || admin.slots(1) != 1 {
		t.Fatalf("unexpected deployment %v with %+v", d, e.exec.lastSite())
	}
	if status, _, pdf := budi.do("GET", fmt.Sprintf("/invoices/%d/pdf", num(inv["id"])), nil); status != 200 || !strings.HasPrefix(pdf, "%PDF") {
		t.Fatalf("got %d", status)
	}

	// Money for the replaced invoice changes nothing and is reported.
	admin.want(409, "POST", fmt.Sprintf("/admin/invoices/%d/mark-paid", num(first["id"])), object{"note": "transfer BCA"})
	row, _ := e.store.InvoiceByID(t.Context(), int64(num(first["id"])))
	trx := e.app.Billing.Gateway.(interface{ Pay(string, int64) string }).Pay(row.InvoiceNumber, row.AmountIDR)
	if err := e.app.Billing.HandleNotification(t.Context(), trx, row.InvoiceNumber); err != nil {
		t.Fatal(err)
	}
	if d := budi.want(200, "GET", path, nil); d["package_name"] != "Landing Page Sedang" || d["status"] != "active" {
		t.Fatalf("a late payment for a replaced upgrade must not apply: %v", d)
	}
	if _, _, logs := admin.do("GET", fmt.Sprintf("/admin/deployments/%d/logs", id), nil); !strings.Contains(logs, "refund it") {
		t.Fatal("staff must hear about the late payment")
	}
	if got := e.mails(box, "Pembayaran"); len(got) != 3 || !strings.Contains(got[1].Lines[0], "upgrade") || !strings.Contains(got[2].Lines[1], "mengembalikan") {
		t.Fatalf("unexpected mails %+v", got)
	}

	// The next term costs what the new package costs.
	if r := budi.renewal(id); num(r["amount_idr"]) != 99_000 || r["description"] != "Landing Page Sedang" {
		t.Fatalf("unexpected renewal %v", r)
	}
	e.endIn(budi, id, order, 6*dayM)
	if u, _ := budi.options(path); u["blocked"] != "renewal_first" {
		t.Fatalf("the renewal comes first: %v", u)
	}
	e.renew()
	next := num(budi.renewal(id)["invoice_id"])
	if got := budi.want(409, "POST", path+"/upgrade", object{"package_id": 3}); got["code"] != "renewal_first" {
		t.Fatalf("unexpected error %v", got)
	}
	budi.pay(next)
	if bill := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", next), nil); num(bill["amount_idr"]) != 99_000 {
		t.Fatalf("unexpected renewal %v", bill)
	}
	// Renewed early, so more than one term is left to pay for.
	if u, options := budi.options(path); num(u["days_left"]) < 33 || num(options[3]["amount_idr"]) <= 100_000 {
		t.Fatalf("unexpected options %v", u)
	}

	report := admin.want(200, "GET", "/admin/analytics", nil)
	if kinds := report["order_kinds"].([]any); len(kinds) != 1 || kinds[0].(object)["kind"] != "landing_page" {
		t.Errorf("unexpected kinds %v", kinds)
	}
	if now := report["now"].(object); num(now["monthly_value_idr"]) != 99_000 {
		t.Errorf("unexpected monthly value %v", now)
	}
	if placed := report["current"].(object)["placed"].(object); num(placed["paid"]) != 1 || num(placed["cancelled"]) != 0 {
		t.Errorf("upgrades are not orders: %v", placed)
	}
}

func TestRenewalReplacesOpenUpgrade(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, order := budi.order("tokobudi")
	path := fmt.Sprintf("/deployments/%d", id)
	budi.pay(order)
	admin.awaitStatus(id, "active")
	inv := budi.upgrade(path, 2)
	renewal := budi.want(200, "POST", path+"/renewal", nil)
	if got := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", num(inv["id"])), nil); got["status"] != "cancelled" || num(renewal["amount_idr"]) != 49_000 {
		t.Fatalf("got upgrade %v and renewal %v", got, renewal)
	}

	// A yearly term keeps its cycle, and the open invoice never outlives the
	// time before the renewal.
	budi.pay(num(renewal["id"]))
	e.endIn(budi, id, order, 10*dayM+5*hour)
	inv = budi.upgrade(path, 3)
	if due := int64(inv["due_at"].(float64)); due > time.Now().UnixMilli()+5*hour {
		t.Fatalf("due at %v", time.UnixMilli(due))
	}
	if num(inv["amount_idr"]) < 10_000 {
		t.Fatalf("unexpected invoice %v", inv)
	}
}

func TestUpgradeBackendAndDatabase(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, order := budi.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	id, path := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	database := path + "/database"
	budi.pay(order)
	admin.awaitStatus(id, "active")

	// The database is full. A bigger one is writable again.
	e.exec.mu.Lock()
	e.exec.usage = 2000
	e.exec.mu.Unlock()
	if err := e.app.Deployments.CheckDatabases(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := budi.want(200, "GET", database, nil); got["is_over_limit"] != true {
		t.Fatalf("unexpected database %v", got)
	}
	inv := budi.upgrade(database, 8)
	other := budi.upgrade(path, 5)
	budi.pay(num(inv["id"]))
	admin.awaitStatus(id, "active")
	e.awaitWritable(budi, database)
	if got := e.exec.lastSite(); got.RAMMB != 512 || got.Database.RAMMB != 1024 || got.Database.LimitMB != 5*1024 {
		t.Fatalf("unexpected site %+v", got)
	}

	// Paid while suspended: deployed once the service is back.
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", id), nil)
	admin.awaitStatus(id, "suspended")
	budi.pay(num(other["id"]))
	admin.awaitStatus(id, "suspended")
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/unsuspend", id), nil)
	for range 100 {
		if e.exec.lastSite().RAMMB == 1024 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	admin.awaitStatus(id, "active")
	if got := e.exec.lastSite(); got.RAMMB != 1024 || got.Database.RAMMB != 1024 {
		t.Fatalf("unexpected site %+v", got)
	}
	if r := budi.renewal(id); num(r["amount_idr"]) != 149_000+99_000 || r["description"] != "Backend Sedang + Database Sedang" {
		t.Fatalf("unexpected renewal %v", r)
	}
	// This is saved right after the service is active.
	for try := 0; ; try++ {
		d, err := e.store.DeploymentByID(t.Context(), int64(id))
		if err != nil {
			t.Fatal(err)
		}
		if d.ResizedFrom == nil {
			break
		}
		if try == 100 {
			t.Fatal("the upgrade is still marked as unfinished")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestUpgradeBundle(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, order := budi.place(object{"package_id": 10, "site": site("tokobudi", 1), "app": backend("api-budi")})
	budi.pay(order)
	for _, id := range ids {
		admin.awaitStatus(id, "active")
	}
	app := fmt.Sprintf("/deployments/%d", ids[1])
	if u, _ := budi.options(app + "/database"); u["blocked"] != "part_of_bundle" {
		t.Fatalf("unexpected options %v", u)
	}
	inv := budi.upgrade(app, 11)
	if num(inv["amount_idr"]) != 150_000 {
		t.Fatalf("unexpected invoice %v", inv)
	}
	budi.pay(num(inv["id"]))
	page, backend := admin.awaitStatus(ids[0], "active"), admin.awaitStatus(ids[1], "active")
	if page["package_name"] != "Landing Page Sedang" || backend["package_name"] != "Backend Sedang" || num(backend["database"].(object)["limit_mb"]) != 5*1024 {
		t.Fatalf("unexpected services %v and %v", page, backend)
	}
	if r := budi.renewal(ids[0]); num(r["amount_idr"]) != 299_000 || r["description"] != "Paket Lengkap Sedang" {
		t.Fatalf("unexpected renewal %v", r)
	}
}

// Docker refuses more CPU than a server has, so the service moves.
func TestUpgradeMovesToABiggerNode(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, order := budi.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	id, path := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	budi.pay(order)
	admin.awaitStatus(id, "active")
	e.backdate(`UPDATE vps_nodes SET cpu_cores = 1 WHERE id = 2`)
	if _, options := budi.options(path); options[5]["has_room"] != true || options[6]["has_room"] != false {
		t.Fatalf("unexpected options %v", options)
	}
	if got := budi.want(409, "POST", path+"/upgrade", object{"package_id": 6}); got["code"] != "upgrade_no_room" {
		t.Fatalf("unexpected error %v", got)
	}
	// Node 1 gets the tag, and with it becomes a place to go.
	e.backdate(`UPDATE vps_nodes SET tags = '["high-cpu"]' WHERE id = 1`)
	e.exec.setFailOnly("provision@203.0.113.10", errors.New("docker is down"))
	budi.pay(num(budi.upgrade(path, 6)["id"]))
	if d := admin.awaitStatus(id, "failed"); num(d["vps_node_id"]) != 1 || num(d["previous_node_id"]) != 2 {
		t.Fatalf("unexpected deployment %v", d)
	}
	e.exec.setFail(nil)
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", id), nil)
	admin.awaitStatus(id, "active")
	if got := e.exec.lastSite(); got.CPU != 2 || got.MoveDatabaseFrom == nil || admin.slots(1) != 1 || admin.slots(2) != 0 {
		t.Fatalf("unexpected site %+v", got)
	}
}

// Orders from before upgrades get the price of their packages.
func TestUpgradeMigrationKeepsOldOrders(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	bundle, _ := budi.place(object{"package_id": 10, "site": site("tokobudi", 1), "app": backend("api-budi")})
	pair, _ := budi.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-dua")})
	single, inv := budi.place(object{"package_id": 1, "site": site("toko-dua", 1)})
	budi.pay(inv)
	admin.awaitStatus(single[0], "active")
	renewal := budi.want(200, "POST", fmt.Sprintf("/deployments/%d/renewal", single[0]), nil)
	budi.pay(num(renewal["id"]))

	want := e.items()
	if len(want) != 4 {
		t.Fatalf("got items %v", want)
	}
	db, err := sql.Open("mysql", e.dsn+"?multiStatements=true")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, name := range []string{"000018_package_upgrades.down.sql", "000018_package_upgrades.up.sql"} {
		script, err := migrations.FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(script)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if got := e.items(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v (bundle %v, pair %v)", got, want, bundle, pair)
	}
}

func (e *env) items() (out []string) {
	e.t.Helper()
	for id := int64(1); id <= 4; id++ {
		items, err := e.store.OrderItems(e.t.Context(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		for _, i := range items[id] {
			out = append(out, fmt.Sprint(id, i.Product, *i.PackageID, i.Name, i.PriceIDR))
		}
	}
	return out
}
