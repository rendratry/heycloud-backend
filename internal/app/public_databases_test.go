package app

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/service"
)

func alone(subdomain, engine string) object {
	return object{"package_id": 7, "database_engine": engine, "database": object{"site_name": "Data Kasir", "subdomain": subdomain}}
}

// connection waits until the node has the current access list.
func (s *session) connection(id int) object {
	s.t.Helper()
	var c object
	for range 100 {
		c = s.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil)["database"].(object)["connection"].(object)
		if c["applied"] == true {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return c
}

func TestDatabaseWithoutBackend(t *testing.T) {
	e := newEnv(t)
	admin, client, other := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")

	for _, order := range []object{
		{"package_id": 7, "billing_cycle": "monthly"},
		{"package_id": 7, "billing_cycle": "monthly", "database": object{"site_name": "Data", "subdomain": ""}},
		{"package_id": 7, "billing_cycle": "monthly", "database_package_id": 8, "database": object{"site_name": "Data", "subdomain": "data-kasir"}},
	} {
		client.want(422, "POST", "/orders", order)
	}
	ids, inv := client.place(alone("data-kasir", "postgresql"))
	id := ids[0]
	path := fmt.Sprintf("/deployments/%d", id)
	if d := client.want(200, "GET", path+"/database", nil); d["login"] != nil || d["status"] != "pending_payment" {
		t.Fatalf("unexpected unpaid database %v", d)
	}
	client.pay(inv)
	d := admin.awaitStatus(id, "active")
	if d["template_type"] != "database" || d["live_url"] != nil || d["ssl_status"] != "active" || d["renewal"] == nil || d["expires_at"] == nil {
		t.Fatalf("unexpected deployment %v", d)
	}
	if db := d["database"].(object); db["renewal"] != nil || db["status"] != "active" {
		t.Fatalf("the database must renew with its deployment: %v", db)
	}

	// The login works from outside, and its certificate belongs to the host.
	detail := client.want(200, "GET", path+"/database", nil)
	login, c := detail["login"].(object), detail["connection"].(object)
	port := num(c["port"])
	if c["host"] != "data-kasir.heysite.cloud" || port < 20000 || port > 29999 || c["open"] != true || c["applied"] != true {
		t.Fatalf("unexpected connection %v", c)
	}
	want := fmt.Sprintf("postgresql://app:%s@data-kasir.heysite.cloud:%d/app?sslmode=require", login["password"], port)
	if login["url"] != want || login["host"] != c["host"] || num(login["port"]) != port {
		t.Fatalf("unexpected login %v", login)
	}
	for _, v := range login["env"].([]any) {
		if text := v.(object)["value"].(string); strings.Contains(text, "5432") || text == "db" {
			t.Fatalf("the variables must not show the private address: %v", login["env"])
		}
	}
	public := e.exec.lastSite().Database.Public
	if public.Port != port || !public.Open {
		t.Fatalf("unexpected access %+v", public)
	}
	pair, err := tls.X509KeyPair([]byte(public.Certificate), []byte(public.Key))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(detail["ca_certificate"].(string)))
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "data-kasir.heysite.cloud"}); err != nil {
		t.Fatal(err)
	}
	if block, rest := pem.Decode([]byte(detail["ca_certificate"].(string))); block == nil || len(rest) > 0 {
		t.Fatal("the CA must be one certificate, without its key")
	}
	if _, _, body := admin.do("GET", fmt.Sprintf("/admin/deployments/%d", id), nil); strings.Contains(body, login["password"].(string)) || strings.Contains(body, "PRIVATE KEY") {
		t.Fatal("staff must not see the login")
	}

	// It is not a website or an application.
	client.want(404, "GET", path+"/app", nil)
	client.want(404, "POST", path+"/redeploy", nil)
	client.want(404, "POST", path+"/database", object{"package_id": 7, "billing_cycle": "monthly"})
	client.want(409, "PUT", path+"/domain", object{"custom_domain": "data.tokobudi.com"})
	client.want(409, "PUT", path+"/content", object{"content": object{}})
	other.want(404, "GET", path+"/database", nil)
	other.want(404, "PUT", path+"/database/access", object{"open": true})
	client.want(200, "GET", path+"/backups", nil)

	// A move keeps the port.
	admin.want(200, "PUT", fmt.Sprintf("/admin/deployments/%d/node", id), object{"node_id": 3 - num(d["vps_node_id"])})
	admin.awaitStatus(id, "active")
	if got := client.connection(id); num(got["port"]) != port {
		t.Fatalf("the port changed: %v", got)
	}

	kinds := admin.want(200, "GET", "/admin/analytics", nil)["order_kinds"].([]any)
	if len(kinds) != 1 || kinds[0].(object)["kind"] != "database" {
		t.Fatalf("unexpected analytics %v", kinds)
	}
}

func TestDatabaseAccessList(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ids, inv := client.place(alone("data-kasir", "mysql"))
	id := ids[0]
	path := fmt.Sprintf("/deployments/%d/database/access", id)
	// A list chosen before the payment is there from the first second.
	client.want(200, "PUT", path, object{"open": false, "networks": []object{{"cidr": "8.8.4.4", "note": "Kantor"}}})
	client.pay(inv)
	d := admin.awaitStatus(id, "active")
	if got := e.exec.lastSite().Database.Public; got.Open || fmt.Sprint(got.Networks) != "[8.8.4.4/32]" {
		t.Fatalf("unexpected access %+v", got)
	}
	if c := client.connection(id); c["applied"] != true {
		t.Fatalf("unexpected connection %v", c)
	}

	list := func(cidr string) object { return object{"open": false, "networks": []object{{"cidr": cidr}}} }
	for cidr, code := range map[string]string{"kantor": "invalid_network", "2001:db8::1": "invalid_network", "0.0.0.0/0": "invalid_network", "8.8.8.8/33": "invalid_network",
		"192.168.1.5": "private_network", "10.0.0.0/8": "private_network", "127.0.0.1": "private_network", "100.64.1.1": "private_network"} {
		if got := client.want(422, "PUT", path, list(cidr)); got["code"] != code {
			t.Errorf("%s: got %v, want %s", cidr, got["code"], code)
		}
	}
	client.want(422, "PUT", path, object{"networks": []object{}})

	client.want(200, "PUT", path, object{"open": false, "networks": []object{{"cidr": " 8.8.8.77/24 ", "note": " Kantor   pusat "}, {"cidr": "8.8.8.0/24"}, {"cidr": "1.1.1.1", "note": "Rumah"}}})
	c := client.connection(id)
	if got := fmt.Sprint(c["networks"]); got != "[map[cidr:8.8.8.0/24 note:Kantor pusat] map[cidr:1.1.1.1/32 note:Rumah]]" || c["applied"] != true {
		t.Fatalf("unexpected connection %v", c)
	}
	if got := e.exec.lastSite().Database.Public; got.Open || fmt.Sprint(got.Networks) != "[8.8.8.0/24 1.1.1.1/32]" {
		t.Fatalf("unexpected access %+v", got)
	}

	// A node that does not answer gets the list later, also while suspended.
	nodeIP := d["node_ip"].(string)
	e.exec.setFailOnly("access@"+nodeIP, errors.New("no route"))
	calls := e.exec.count("access@" + nodeIP)
	client.want(200, "PUT", path, object{"open": false, "networks": []object{}})
	for range 100 {
		if e.exec.count("access@"+nodeIP) > calls {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := client.want(200, "GET", fmt.Sprintf("/deployments/%d/database", id), nil)["connection"].(object); got["applied"] != false || got["open"] != false || len(got["networks"].([]any)) != 0 {
		t.Fatalf("unexpected connection %v", got)
	}
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", id), nil)
	admin.awaitStatus(id, "suspended")
	e.exec.setFail(nil)
	if err := e.app.Deployments.SyncAccess(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := client.connection(id); got["applied"] != true {
		t.Fatalf("unexpected connection %v", got)
	}
	if got := e.exec.lastSite().Database.Public; got.Open || len(got.Networks) != 0 {
		t.Fatalf("an empty list must keep everyone out: %+v", got)
	}

	app, inv := client.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")})
	client.pay(inv)
	admin.awaitStatus(app[0], "active")
	client.want(409, "PUT", fmt.Sprintf("/deployments/%d/database/access", app[0]), object{"open": true})
	if got := client.want(200, "GET", fmt.Sprintf("/deployments/%d/database", app[0]), nil); got["connection"] != nil || got["ca_certificate"] != nil || got["your_ip"] != nil {
		t.Fatalf("the database of a backend is private: %v", got)
	}
}

func TestUnpaidDatabaseWithoutBackend(t *testing.T) {
	e, box := newMailEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")

	// An order nobody pays gives its port and name back.
	_, unpaid := client.place(alone("data-kasir", "mysql"))
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", unpaid), nil)
	var ports int
	e.row(&ports, "SELECT COUNT(public_port) FROM client_databases")
	if ports != 0 {
		t.Fatal("a cancelled order must free its port")
	}

	ids, inv := client.place(alone("data-kasir", "mysql"))
	id := ids[0]
	client.pay(inv)
	d := admin.awaitStatus(id, "active")
	health := &fakeHealth{down: map[string]bool{}}
	alerts := &service.Alerts{Store: e.store, Checker: health, Mail: e.app.Mail, SitesDomain: "heysite.cloud"}
	nodeIP := d["node_ip"].(string)
	health.set(fmt.Sprintf("%s:%d", nodeIP, num(client.connection(id)["port"])), true)
	for range 4 {
		if err := alerts.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.mails(box, "Database data-kasir.heysite.cloud tidak menjawab"); len(got) != 1 {
		t.Fatalf("staff must hear about a database that is down, got %v", got)
	}

	e.endIn(client, id, inv, 6*dayM)
	e.renew()
	next := num(client.renewal(id)["invoice_id"])
	soon := admin.want(200, "GET", "/admin/analytics", nil)["expiring"].([]any)
	if len(soon) != 1 {
		t.Fatalf("one service must be listed once: %v", soon)
	}
	e.endIn(client, id, inv, -4*dayM)
	e.renew()
	admin.awaitStatus(id, "suspended")
	client.pay(next)
	admin.awaitStatus(id, "active")
	if r := client.renewal(id); r["cut_off_at"] != nil {
		t.Fatalf("unexpected renewal %v", r)
	}
}

func TestPackageStorageCanChange(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	resize := func(gb int) {
		t.Helper()
		admin.want(200, "PUT", "/admin/packages/7", object{"product": "database", "slug": "database-kecil", "name": "Database Kecil", "price_monthly_idr": 49_000,
			"price_yearly_idr": 490_000, "is_active": true, "features": object{"storage_gb": gb, "ram_mb": 512, "cpu": 0.5, "items": []string{}}})
	}
	limit := func(id int) int {
		t.Helper()
		return num(client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil)["database"].(object)["limit_mb"])
	}
	ids, inv := client.place(alone("lama", "mysql"))
	old := ids[0]
	client.pay(inv)
	admin.awaitStatus(old, "active")

	resize(3)
	if got := limit(old); got != 3072 {
		t.Fatalf("more storage must reach existing databases, got %d MB", got)
	}
	resize(2)
	ids, _ = client.place(alone("baru", "mysql"))
	if got := limit(old); got != 3072 {
		t.Fatalf("less storage must not touch existing databases, got %d MB", got)
	}
	if got := limit(ids[0]); got != 2048 {
		t.Fatalf("a new database gets the new size, got %d MB", got)
	}
}
