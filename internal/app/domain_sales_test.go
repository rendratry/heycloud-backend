package app

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/registrar"
)

func owner() object {
	return object{"name": "Budi Santoso", "organization": "", "email": "budi@example.com", "phone": "0812 3456 7890", "address": "Jl. Melati 5",
		"city": "Bandung", "province": "Jawa Barat", "postal_code": "40115"}
}

func purchase(name string) object { return object{"name": name, "contact": owner()} }

// awaitDomain returns the client's domain once it satisfies done.
func (s *session) awaitDomain(name string, done func(object) bool) object {
	s.t.Helper()
	var last any
	for range 200 {
		for _, d := range s.want(200, "GET", "/domains", nil)["data"].([]any) {
			if last = d; d.(object)["name"] == name && done(d.(object)) {
				return d.(object)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.t.Fatalf("domain %s did not get there: %v", name, last)
	return nil
}

func inStatus(status string) func(object) bool {
	return func(d object) bool { return d["status"] == status }
}

func (e *env) sync() {
	e.t.Helper()
	e.backdate(`UPDATE domains SET next_try_at = 0`)
	if err := e.app.Billing.SyncDomains(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) registrar() *registrar.Mock { return e.app.Billing.Registrar.(*registrar.Mock) }

func TestOrderWithNewDomain(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")

	found := budi.want(200, "GET", "/domains/check?name=tokobudi", nil)
	if found["for_sale"] != true || len(found["results"].([]any)) != 5 {
		t.Fatalf("unexpected search %v", found)
	}
	order := object{"package_id": 1, "new_domain": purchase("TokoBudi.com"), "site": object{"site_name": "Toko Budi", "subdomain": "toko-1", "template_id": 1}}
	ids, inv := budi.place(order)
	invoice := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	pkg := num(invoice["subtotal_idr"]) - 349000
	if pkg <= 0 || !strings.Contains(invoice["description"].(string), "Domain tokobudi.com (1 tahun)") {
		t.Fatalf("unexpected invoice %v", invoice)
	}
	// The name is held while the order is open.
	if got := sari.want(409, "POST", "/orders", merge(order, object{"billing_cycle": "monthly"})); got["code"] != "domain_unavailable" {
		t.Fatalf("got %v", got)
	}
	if got := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", ids[0]), nil)["coming_domain"].(object); got["name"] != "tokobudi.com" || got["status"] != "pending_payment" {
		t.Errorf("unexpected coming domain %v", got)
	}
	budi.pay(inv)
	admin.awaitStatus(ids[0], "active")
	budi.awaitDomain("tokobudi.com", inStatus("active"))
	e.sync()
	d := budi.awaitDomain("tokobudi.com", func(d object) bool { return d["service_id"] != nil })
	if num(d["service_id"]) != ids[0] {
		t.Fatalf("unexpected service %v", d)
	}
	e.sync()
	node := admin.want(200, "GET", fmt.Sprintf("/admin/deployments/%d", ids[0]), nil)["node_ip"]
	for _, host := range []string{"@", "www"} {
		if got := e.registrar().Record("tokobudi.com", host); got == "" || node != nil && got != node {
			t.Errorf("%s leads to %q, want %v", host, got, node)
		}
	}
	for range 100 {
		if got := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", ids[0]), nil); got["live_url"] == "https://tokobudi.com" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	got := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", ids[0]), nil)
	if got["live_url"] != "https://tokobudi.com" {
		t.Errorf("live at %v", got["live_url"])
	}
	if got["domain"].(object)["bought"] != true || got["coming_domain"] != nil || len(got["dns_records"].([]any)) != 0 {
		t.Errorf("unexpected domain %v, coming %v, records %v", got["domain"], got["coming_domain"], got["dns_records"])
	}
	// The service renews without the domain.
	if renewal := got["renewal"].(object); num(renewal["amount_idr"]) != pkg {
		t.Errorf("renewal %v, want %d", renewal, pkg)
	}
	if m := e.one(box, "tokobudi.com sudah terdaftar"); m.to != "budi@example.com" {
		t.Errorf("unexpected email %+v", m)
	}
	// Adding www to an own domain is the same address, and the domain can move.
	budi.want(200, "PUT", fmt.Sprintf("/deployments/%d/domain", ids[0]), object{"custom_domain": "www.tokobudi.com"})
	if got := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", ids[0]), nil); got["custom_domain"] != "tokobudi.com" {
		t.Errorf("domain became %v", got["custom_domain"])
	}
	sari.want(404, "POST", fmt.Sprintf("/domains/%d/renewal", num(d["id"])), nil)
}

func TestNewDomainRefusals(t *testing.T) {
	e := newEnv(t)
	budi := e.client("budi@example.com")
	base := object{"package_id": 1, "billing_cycle": "monthly", "site": object{"site_name": "Toko Budi", "subdomain": "toko-2", "template_id": 1}}
	broken := owner()
	broken["postal_code"] = "4"
	foreign := owner()
	foreign["phone"] = "+1 555 0100"
	for _, c := range []struct {
		status int
		code   string
		change object
	}{
		{409, "domain_unavailable", object{"new_domain": purchase("google.com")}},
		{409, "domain_unavailable", object{"new_domain": purchase("heycloud-login.com")}},
		{422, "unsupported_tld", object{"new_domain": purchase("tokobudi.xyz")}},
		{422, "invalid_domain", object{"new_domain": purchase("xn--tokobudi.com")}},
		{422, "validation_failed", object{"new_domain": object{"name": "tokobudi.com", "contact": broken}}},
		{422, "invalid_phone", object{"new_domain": object{"name": "tokobudi.com", "contact": foreign}}},
		{422, "domain_not_usable", object{"new_domain": purchase("tokobudi.com"), "site": object{"site_name": "Toko Budi", "subdomain": "toko-3", "template_id": 1, "custom_domain": "lain.com"}}},
		{422, "domain_not_usable", merge(alone("data-budi", "mysql"), object{"new_domain": purchase("tokobudi.com"), "site": nil})},
	} {
		if got := budi.want(c.status, "POST", "/orders", merge(base, c.change)); got["code"] != c.code {
			t.Errorf("%v: got %v, want %s", c.change, got["code"], c.code)
		}
	}
	e.app.Billing.DomainSales = false
	if got := budi.want(409, "POST", "/orders", merge(base, object{"new_domain": purchase("tokobudi.com")})); got["code"] != "domain_sales_off" {
		t.Errorf("got %v", got)
	}
}

func TestDomainKeepsItsPriceUnderVoucher(t *testing.T) {
	e := newEnv(t)
	s := e.newcomer("rara")
	e.verify("rara@example.com")
	got := s.want(201, "POST", "/orders", free(object{"package_id": 1, "new_domain": purchase("tokorara.com"), "site": object{"site_name": "Toko Rara", "subdomain": "toko-4", "template_id": 1}}))
	if inv := got["invoice"].(object); num(inv["amount_idr"]) != 349000 || inv["status"] != "unpaid" {
		t.Fatalf("unexpected invoice %v", inv)
	}
	// An order that is not paid gives the name back.
	id := num(got["invoice"].(object)["id"])
	e.admin().want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", id), nil)
	if list := s.want(200, "GET", "/domains", nil)["data"].([]any); len(list) != 0 {
		t.Errorf("domains %v", list)
	}
	e.client("budi@example.com").place(object{"package_id": 1, "new_domain": purchase("tokorara.com"), "site": object{"site_name": "Toko", "subdomain": "toko-5", "template_id": 1}})
}

func TestDomainForRunningServiceAndTrouble(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, inv := budi.order("toko-budi")
	budi.pay(inv)
	admin.awaitStatus(id, "active")

	var registered atomic.Int32
	var problem atomic.Value
	problem.Store("empty deposit")
	e.registrar().Fail = func(action, _ string) error {
		if action != "register" {
			return nil
		}
		registered.Add(1)
		switch p := problem.Load().(string); p {
		case "":
			return nil
		case "taken":
			return fmt.Errorf("422: %w", registrar.ErrTaken)
		default:
			return errors.New(p)
		}
	}
	buy := func(name string) {
		inv := budi.want(201, "POST", fmt.Sprintf("/deployments/%d/domain/purchase", id), purchase(name))
		if num(inv["amount_idr"]) != 349000 || inv["domain_id"] == nil {
			t.Fatalf("unexpected invoice %v", inv)
		}
		budi.pay(num(inv["id"]))
	}
	buy("tokobudi.com")
	for range 100 {
		if registered.Load() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.sync()
	e.sync()
	e.sync()
	e.one(box, "tokobudi.com perlu diperiksa")
	row := admin.want(200, "GET", "/admin/domains?status=trouble", nil)["data"].([]any)[0].(object)
	if row["last_error"] != "empty deposit" || row["status"] != "registering" {
		t.Fatalf("unexpected row %v", row)
	}
	problem.Store("")
	admin.want(200, "POST", fmt.Sprintf("/admin/domains/%d/retry", num(row["id"])), nil)
	budi.awaitDomain("tokobudi.com", func(d object) bool { return d["status"] == "active" && d["service_id"] != nil })
	// Nothing registers it a second time.
	before := registered.Load()
	e.sync()
	if registered.Load() != before {
		t.Error("registered again")
	}

	problem.Store("taken")
	buy("warungbudi.com")
	budi.awaitDomain("warungbudi.com", inStatus("failed"))
	e.one(box, "warungbudi.com tidak bisa didaftarkan")
	if got := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil); got["custom_domain"] != "tokobudi.com" {
		t.Errorf("the service lost its domain: %v", got["custom_domain"])
	}
	if got := budi.want(200, "GET", "/account", nil)["deletion_blockers"].(object); num(got["services"]) != 2 {
		t.Errorf("blockers %v", got)
	}
}

func TestDomainRenewal(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, inv := budi.place(object{"package_id": 1, "new_domain": purchase("tokobudi.com"), "site": object{"site_name": "Toko Budi", "subdomain": "toko-6", "template_id": 1}})
	budi.pay(inv)
	admin.awaitStatus(ids[0], "active")
	id := num(budi.awaitDomain("tokobudi.com", inStatus("active"))["id"])
	e.sync()

	ends := func(in time.Duration) int64 {
		at := time.Now().Add(in)
		e.backdate(`UPDATE domains SET expires_at = ?`, at.UnixMilli())
		e.backdate(`UPDATE invoices SET period_start = ?, due_at = ? WHERE domain_id = ? AND status = 'unpaid'`, at.UnixMilli(), at.UnixMilli(), id)
		r, err := e.registrar().Find(t.Context(), "tokobudi.com")
		if err != nil {
			t.Fatal(err)
		}
		// Renew is the only way to change the date of the mock.
		r.ExpiresAt = at.AddDate(-1, 0, 0)
		if err := e.registrar().Renew(t.Context(), "tokobudi.com", r); err != nil {
			t.Fatal(err)
		}
		return at.UnixMilli()
	}
	run := func() {
		t.Helper()
		if err := e.app.Billing.RenewDomains(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ends(40 * 24 * time.Hour)
	run()
	if got := e.mails(box, "Perpanjang domain"); len(got) != 0 {
		t.Fatalf("reminded too early: %v", got)
	}
	ends(29 * 24 * time.Hour)
	run()
	run()
	e.one(box, "Perpanjang domain")
	ends(20 * time.Hour)
	run()
	if got := e.mails(box, "Perpanjang domain"); len(got) != 2 {
		t.Fatalf("%d reminders, want 2", len(got))
	}
	before := budi.awaitDomain("tokobudi.com", inStatus("active"))
	renewal := budi.want(200, "POST", fmt.Sprintf("/domains/%d/renewal", id), nil)
	if num(renewal["id"]) != num(before["renewal_id"]) || num(renewal["amount_idr"]) != 349000 {
		t.Fatalf("unexpected renewal %v", renewal)
	}
	budi.pay(num(renewal["id"]))
	after := budi.awaitDomain("tokobudi.com", func(d object) bool {
		return d["renew_to"] == nil && d["expires_at"].(float64) > before["expires_at"].(float64)
	})
	if gained := time.Duration(after["expires_at"].(float64)-before["expires_at"].(float64)) * time.Millisecond; gained < 364*24*time.Hour || gained > 367*24*time.Hour {
		t.Errorf("renewed by %v", gained)
	}
	// The renewal of the service is not touched.
	e.sync()

	// Without a payment the client hears about the end, and later loses the name.
	ends(10 * 24 * time.Hour)
	run()
	ends(-time.Hour)
	run()
	e.one(box, "tokobudi.com sudah berakhir")
	budi.want(409, "POST", fmt.Sprintf("/domains/%d/renewal", id), nil)
	ends(-domain.DomainGrace - time.Hour)
	run()
	budi.awaitDomain("tokobudi.com", inStatus("expired"))
}

func TestDomainPrices(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	admin.want(200, "PUT", "/admin/domains/prices", object{"tld": ".Shop", "register_idr": 99000, "renew_idr": 700000, "is_active": true})
	admin.want(200, "PUT", "/admin/domains/prices", object{"tld": "com", "register_idr": 300000, "renew_idr": 310000, "is_active": false})
	admin.want(422, "PUT", "/admin/domains/prices", object{"tld": "a b", "register_idr": 300000, "renew_idr": 310000, "is_active": true})
	budi := e.client("budi@example.com")
	sold := []string{}
	for _, p := range budi.want(200, "GET", "/domains/prices", nil)["prices"].([]any) {
		sold = append(sold, p.(object)["tld"].(string))
	}
	if got := strings.Join(sold, " "); got != "id my.id biz.id web.id shop" {
		t.Errorf("sold: %s", got)
	}
	budi.want(403, "GET", "/admin/domains", nil)
}

// merge returns base with the changes; nil removes a key.
func merge(base, change object) object {
	out := object{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range change {
		if out[k] = v; v == nil {
			delete(out, k)
		}
	}
	return out
}

func TestDomainRecords(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	ids, inv := budi.place(object{"package_id": 1, "new_domain": purchase("tokobudi.com"), "site": object{"site_name": "Toko Budi", "subdomain": "toko-7", "template_id": 1}})
	id := num(budi.want(200, "GET", "/domains", nil)["data"].([]any)[0].(object)["id"])
	path := fmt.Sprintf("/domains/%d/records", id)
	if got := budi.want(409, "GET", path, nil); got["code"] != "domain_not_active" {
		t.Errorf("got %v", got)
	}
	budi.pay(inv)
	admin.awaitStatus(ids[0], "active")
	budi.awaitDomain("tokobudi.com", inStatus("active"))
	e.sync()
	budi.awaitDomain("tokobudi.com", func(d object) bool { return d["service_id"] != nil })
	e.sync()

	list := func(got object) map[string]object {
		out := map[string]object{}
		for _, r := range got["records"].([]any) {
			r := r.(object)
			out[fmt.Sprint(r["host"], " ", r["type"], " ", r["value"])] = r
		}
		return out
	}
	record := func(host, kind, value string) object {
		return object{"host": host, "type": kind, "value": value, "priority": 0}
	}
	ip := e.registrar().Record("tokobudi.com", "@")
	zone := list(budi.want(200, "GET", path, nil))
	if len(zone) != 2 || zone["@ A "+ip]["managed"] != true || zone["www A "+ip]["managed"] != true {
		t.Fatalf("unexpected zone %v", zone)
	}
	// The website's own records cannot be changed, replaced or joined.
	managed := fmt.Sprint(path, "/", zone["www A "+ip]["id"])
	budi.want(409, "DELETE", managed, nil)
	budi.want(409, "PUT", managed, record("www", "A", "9.9.9.9"))
	for _, r := range []object{record("@", "A", "9.9.9.9"), record("www", "CNAME", "x.net")} {
		if got := budi.want(409, "POST", path, r); got["code"] != "record_managed" {
			t.Errorf("%v: got %v", r, got)
		}
	}
	if got := budi.want(422, "POST", path, record("x", "A", "nope")); got["code"] != "invalid_record_ip" {
		t.Errorf("got %v", got)
	}
	budi.want(422, "POST", path, record("x", "NS", "ns1.x.net"))

	budi.want(200, "POST", path, record("@", "TXT", "one"))
	zone = list(budi.want(200, "POST", path, record("shop.tokobudi.com", "CNAME", "shops.example.net.")))
	shop := fmt.Sprint(path, "/", zone["shop CNAME shops.example.net"]["id"])
	// A change can keep the name, and another record cannot be moved onto the website.
	budi.want(409, "PUT", shop, record("www", "CNAME", "other.net"))
	budi.want(200, "PUT", shop, record("shop", "CNAME", "other.net"))
	budi.want(404, "DELETE", shop, nil)
	zone = list(budi.want(200, "PUT", fmt.Sprintf("/domains/%d/google-mail", id), object{"verification": ""}))
	if len(zone) != 6 || zone["@ MX smtp.google.com"] == nil || zone["@ TXT one"] == nil || zone["shop CNAME other.net"] == nil {
		t.Fatalf("unexpected zone %v", zone)
	}

	// Strangers see nothing.
	sari.want(404, "GET", path, nil)
	sari.want(404, "POST", path, record("x", "A", "9.9.9.9"))
	sari.want(404, "PUT", fmt.Sprintf("/domains/%d/google-mail", id), object{"verification": ""})

	// After a failed change the website's records are checked again, and a move
	// to another server leaves the client's records alone.
	e.registrar().Fail = func(action, _ string) error {
		if action == "records" {
			return errors.New("no answer")
		}
		return nil
	}
	budi.want(502, "POST", path, record("y", "A", "9.9.9.9"))
	e.registrar().Fail = nil
	e.backdate(`UPDATE vps_nodes SET ip_address = '203.0.113.99' WHERE id = (SELECT vps_node_id FROM deployments WHERE id = ?)`, ids[0])
	e.sync()
	zone = list(budi.want(200, "GET", path, nil))
	if len(zone) != 6 || zone["@ A 203.0.113.99"] == nil || zone["@ TXT one"] == nil || zone["@ MX smtp.google.com"] == nil {
		t.Errorf("unexpected zone after the move %v", zone)
	}
}

func TestDomainNameservers(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, inv := budi.place(object{"package_id": 1, "new_domain": purchase("tokobudi.com"), "site": object{"site_name": "Toko Budi", "subdomain": "toko-8", "template_id": 1}})
	budi.pay(inv)
	admin.awaitStatus(ids[0], "active")
	budi.awaitDomain("tokobudi.com", inStatus("active"))
	e.sync()
	id := num(budi.awaitDomain("tokobudi.com", func(d object) bool { return d["service_id"] != nil })["id"])
	e.sync()
	path, records := fmt.Sprintf("/domains/%d/nameservers", id), fmt.Sprintf("/domains/%d/records", id)
	text := object{"host": "@", "type": "TXT", "value": "one", "priority": 0}
	budi.want(200, "POST", records, text)

	current := func() string {
		r, err := e.registrar().Find(t.Context(), "tokobudi.com")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(r.Nameservers, " ")
	}
	home := current()
	cloudflare := object{"nameservers": []string{"ada.ns.cloudflare.com", "bob.ns.cloudflare.com"}}
	e.client("sari@example.com").want(404, "PUT", path, cloudflare)
	if got := budi.want(422, "PUT", path, object{"nameservers": []string{"ns1.x.net"}}); got["code"] != "nameserver_count" {
		t.Errorf("got %v", got)
	}
	// A refusal changes nothing, and neither does a missing answer.
	for problem, status := range map[error]int{registrar.ErrRefused: 422, errors.New("no answer"): 502} {
		e.registrar().Fail = func(string, string) error { return problem }
		budi.want(status, "PUT", path, cloudflare)
	}
	e.registrar().Fail = nil
	if current() != home {
		t.Fatalf("nameservers became %s", current())
	}

	for range 2 {
		zone := budi.want(200, "PUT", path, cloudflare)
		website := zone["website"].([]any)
		if len(zone["nameservers"].([]any)) != 2 || len(zone["records"].([]any)) != 0 || len(website) != 2 ||
			website[0].(object)["host"] != "@" || website[0].(object)["cname"] != "toko-8.heysite.cloud" || website[1].(object)["host"] != "www" || website[1].(object)["cname"] != "toko-8.heysite.cloud" {
			t.Fatalf("unexpected zone %v", zone)
		}
	}
	if current() != "ada.ns.cloudflare.com bob.ns.cloudflare.com" {
		t.Fatalf("nameservers are %s", current())
	}
	if got := budi.want(409, "POST", records, text); got["code"] != "dns_elsewhere" {
		t.Errorf("got %v", got)
	}
	// The service keeps the domain, and shows its records like for any other.
	site := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", ids[0]), nil)
	if site["domain"].(object)["bought"] != false || len(site["dns_records"].([]any)) != 2 || site["custom_domain"] != "tokobudi.com" {
		t.Errorf("unexpected service %v %v", site["domain"], site["dns_records"])
	}
	// Nothing is written at the registrar, until the DNS is back.
	e.backdate(`UPDATE vps_nodes SET ip_address = '203.0.113.98' WHERE id = (SELECT vps_node_id FROM deployments WHERE id = ?)`, ids[0])
	e.sync()
	if e.registrar().Record("tokobudi.com", "@") == "203.0.113.98" {
		t.Error("wrote records while the DNS is elsewhere")
	}
	budi.want(200, "PUT", path, object{"nameservers": []string{}})
	e.sync()
	zone := budi.want(200, "GET", records, nil)
	if current() != home || len(zone["nameservers"].([]any)) != 0 || len(zone["records"].([]any)) != 3 || e.registrar().Record("tokobudi.com", "@") != "203.0.113.98" {
		t.Errorf("unexpected way back: %s, %v", current(), zone)
	}
}
