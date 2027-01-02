package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeResolver answers "name -> CNAME target" or "name -> IP address".
type fakeResolver struct {
	mu      sync.Mutex
	records map[string][]string
	down    bool
}

func (f *fakeResolver) set(name string, values ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records[name] = values
}

func (f *fakeResolver) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return "", &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
	}
	v := f.records[host]
	if len(v) == 0 {
		return "", &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	if net.ParseIP(v[0]) == nil {
		return v[0] + ".", nil
	}
	return host + ".", nil
}

func (f *fakeResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.records[host], nil
}

func newDomainEnv(t *testing.T) (*env, *fakeResolver) {
	f := &fakeResolver{records: map[string][]string{}}
	return newEnvWith(t, func(a *App) { a.Deployments.Resolver = f }), f
}

func (s *session) live(subdomain string) int {
	id, inv := s.order(subdomain)
	s.pay(inv)
	s.env.admin().awaitStatus(id, "active")
	return id
}

func (s *session) awaitHosts(want ...string) {
	s.t.Helper()
	var got []string
	for range 100 {
		if got = s.exec.lastSite().Hosts; slices.Equal(got, want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("the node serves %v, want %v", got, want)
}

func domainOf(d object) string {
	v, _ := d["domain"].(object)
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v %v", v["name"], v["state"])
}

func recordsOf(d object) string {
	out := []string{}
	for _, r := range d["dns_records"].([]any) {
		r := r.(object)
		out = append(out, fmt.Sprintf("%v %v %v", r["type"], r["host"], r["value"]))
	}
	return strings.Join(out, ", ")
}

func TestCustomDomainOnALiveSite(t *testing.T) {
	e, dns := newDomainEnv(t)
	client := e.client("budi@example.com")
	id := client.live("tokobudi")
	path := fmt.Sprintf("/deployments/%d/domain", id)

	client.want(409, "POST", path+"/check", nil)
	client.want(422, "PUT", path, object{"custom_domain": "co.id"})
	d := client.want(200, "PUT", path, object{"custom_domain": "WWW.TokoBudi.com"})
	if recordsOf(d) != "CNAME www tokobudi.heysite.cloud" || d["live_url"] != "https://tokobudi.heysite.cloud" {
		t.Fatalf("unexpected deployment %v", d)
	}
	if d = client.want(200, "POST", path+"/check", nil); domainOf(d) != "www.tokobudi.com missing" {
		t.Fatalf("got %s", domainOf(d))
	}
	// Another client's site on the same node has the same address.
	dns.set("www.tokobudi.com", "tokolain.heysite.cloud")
	if d = client.want(200, "POST", path+"/check", nil); domainOf(d) != "www.tokobudi.com elsewhere" {
		t.Fatalf("got %s", domainOf(d))
	}
	dns.set("www.tokobudi.com", "alias.tokobudi.com") // the same through a chain
	dns.set("alias.tokobudi.com", "tokolain.heysite.cloud")
	if d = client.want(200, "POST", path+"/check", nil); domainOf(d) != "www.tokobudi.com elsewhere" {
		t.Fatalf("got %s", domainOf(d))
	}
	dns.setDown(true)
	client.want(503, "POST", path+"/check", nil)
	dns.setDown(false)
	if hosts := e.exec.lastSite().Hosts; len(hosts) != 1 || e.exec.count("configure@203.0.113.10") != 0 {
		t.Fatalf("an unconnected domain must not reach the node: %v", hosts)
	}

	dns.set("alias.tokobudi.com", "tokobudi.heysite.cloud")
	d = client.want(200, "POST", path+"/check", nil)
	if domainOf(d) != "www.tokobudi.com connected" || d["live_url"] != "https://www.tokobudi.com" {
		t.Fatalf("unexpected deployment %v", d)
	}
	client.awaitHosts("www.tokobudi.com", "tokobudi.heysite.cloud")
	for i := 0; client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil)["ssl_status"] != "active"; i++ {
		if i == 100 {
			t.Fatal("no certificate")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.exec.count("provision@203.0.113.10"); n != 1 {
		t.Fatalf("a domain must not redeploy the site, got %d deployments", n)
	}

	// The site moves, and the CNAME follows without the client.
	admin := e.admin()
	admin.moved(id, 2)
	admin.finished(id)
	client.awaitHosts("www.tokobudi.com", "tokobudi.heysite.cloud")
	if d = client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil); domainOf(d) != "www.tokobudi.com connected" {
		t.Fatalf("got %s", domainOf(d))
	}

	d = client.want(200, "DELETE", path, nil)
	if domainOf(d) != "" || recordsOf(d) != "" || d["live_url"] != "https://tokobudi.heysite.cloud" {
		t.Fatalf("unexpected deployment %v", d)
	}
	client.awaitHosts("tokobudi.heysite.cloud")
	e.client("siti@example.com").want(404, "PUT", path, object{"custom_domain": "siti.com"})
}

func TestBareDomain(t *testing.T) {
	e, dns := newDomainEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	// Ordered with a domain only: the site still gets a subdomain to point at.
	ids, inv := client.place(object{"package_id": 1, "site": object{"site_name": "Toko Budi", "custom_domain": "tokobudi.co.id", "template_id": 1}})
	id, get := ids[0], fmt.Sprintf("/deployments/%d", ids[0])
	if d := client.want(200, "GET", get, nil); d["subdomain"] != "tokobudi-co-id" || recordsOf(d) != "CNAME @ tokobudi-co-id.heysite.cloud" {
		t.Fatalf("unexpected deployment %v", d)
	}
	dns.set("tokobudi.co.id", "203.0.113.10", "2001:db8::1") // a leftover AAAA record
	client.pay(inv)
	admin.awaitStatus(id, "active")
	if d := client.want(200, "POST", get+"/domain/check", nil); domainOf(d) != "tokobudi.co.id elsewhere" ||
		recordsOf(d) != "CNAME @ tokobudi-co-id.heysite.cloud, A @ 203.0.113.10" {
		t.Fatalf("unexpected deployment %v", d)
	}
	dns.set("tokobudi.co.id", "203.0.113.10")
	client.want(200, "POST", get+"/domain/check", nil)
	client.awaitHosts("tokobudi.co.id", "tokobudi-co-id.heysite.cloud")

	// An A record does not follow a move. The old node forwards visitors for as
	// long as it takes, and the client is told once.
	admin.moved(id, 2)
	check := func() object {
		t.Helper()
		e.backdate("UPDATE deployment_moves SET keep_until = 1")
		if err := e.app.Deployments.CheckRelays(t.Context()); err != nil {
			t.Fatal(err)
		}
		return admin.want(200, "GET", fmt.Sprintf("/admin/deployments/%d", id), nil)["move"].(object)
	}
	for range 2 {
		if m := check(); m["status"] != "relaying" || m["domain_on_old"] != true {
			t.Fatalf("unexpected move %v", m)
		}
	}
	if d := client.want(200, "GET", get, nil); domainOf(d) != "tokobudi.co.id connected" || !strings.Contains(recordsOf(d), "A @ 203.0.113.20") {
		t.Fatalf("unexpected deployment %v", d)
	}
	if _, _, logs := client.do("GET", get+"/logs", nil); strings.Count(logs, "perbarui ke alamat IP yang baru") != 1 {
		t.Fatalf("unexpected logs %s", logs)
	}
	dns.set("tokobudi.co.id", "203.0.113.20")
	if m := check(); m["status"] != "done" || m["domain_on_old"] != false {
		t.Fatalf("unexpected move %v", m)
	}

	// Staff can stop the forwarding earlier. Then the domain waits for the client.
	admin.moved(id, 1)
	admin.finished(id)
	dns.set("tokobudi.co.id", "203.0.113.20")
	client.awaitHosts("tokobudi-co-id.heysite.cloud")
	if d := client.want(200, "GET", get, nil); domainOf(d) != "tokobudi.co.id elsewhere" || !strings.Contains(recordsOf(d), "A @ 203.0.113.10") {
		t.Fatalf("unexpected deployment %v", d)
	}
}

func TestDomainTakeoverNeedsProof(t *testing.T) {
	e, dns := newDomainEnv(t)
	budi, siti := e.client("budi@example.com"), e.client("siti@example.com")
	squatter, owner := budi.live("squatter"), siti.live("tokositi")
	want := object{"custom_domain": "www.tokositi.com"}
	budi.want(200, "PUT", fmt.Sprintf("/deployments/%d/domain", squatter), want)
	path := fmt.Sprintf("/deployments/%d/domain", owner)
	if got := siti.want(409, "PUT", path, want); got["code"] != "domain_taken" {
		t.Fatalf("got %v", got)
	}
	dns.set("www.tokositi.com", "tokositi.heysite.cloud")
	siti.want(200, "PUT", path, want)
	siti.awaitHosts("www.tokositi.com", "tokositi.heysite.cloud")
	if d := budi.want(200, "GET", fmt.Sprintf("/deployments/%d", squatter), nil); d["custom_domain"] != nil {
		t.Fatalf("unexpected deployment %v", d)
	}
	if got := budi.want(409, "PUT", fmt.Sprintf("/deployments/%d/domain", squatter), want); got["code"] != "domain_taken" {
		t.Fatalf("got %v", got)
	}
}

// Both sites are on one node, where a wildcard record of the owner leads too.
func TestNamesBelowADomainNeedProof(t *testing.T) {
	e, dns := newDomainEnv(t)
	siti, budi := e.client("siti@example.com"), e.client("budi@example.com")
	owner, other := siti.live("tokositi"), budi.live("penipu")
	dns.set("tokositi.com", "203.0.113.10")
	siti.want(200, "PUT", fmt.Sprintf("/deployments/%d/domain", owner), object{"custom_domain": "tokositi.com"})
	siti.awaitHosts("tokositi.com", "tokositi.heysite.cloud")

	dns.set("login.tokositi.com", "203.0.113.10")
	path := fmt.Sprintf("/deployments/%d/domain", other)
	budi.want(200, "PUT", path, object{"custom_domain": "login.tokositi.com"})
	if d := budi.want(200, "POST", path+"/check", nil); domainOf(d) != "login.tokositi.com elsewhere" {
		t.Fatalf("a wildcard record must not be enough, got %s", domainOf(d))
	}
	// Siti's own second site needs no more proof than before.
	second := siti.live("tokositi-dua")
	dns.set("dua.tokositi.com", "203.0.113.10")
	siti.want(200, "PUT", fmt.Sprintf("/deployments/%d/domain", second), object{"custom_domain": "dua.tokositi.com"})
	siti.awaitHosts("dua.tokositi.com", "tokositi-dua.heysite.cloud")
	// Who can change the DNS may point it at any site.
	dns.set("login.tokositi.com", "penipu.heysite.cloud")
	budi.want(200, "POST", path+"/check", nil)
	budi.awaitHosts("login.tokositi.com", "penipu.heysite.cloud")
}

func TestDomainChangeSurvivesABrokenNode(t *testing.T) {
	e, dns := newDomainEnv(t)
	client := e.client("budi@example.com")
	id := client.live("tokobudi")
	path := fmt.Sprintf("/deployments/%d/domain", id)
	dns.set("www.tokobudi.com", "tokobudi.heysite.cloud")
	client.want(200, "PUT", path, object{"custom_domain": "www.tokobudi.com"})
	client.awaitHosts("www.tokobudi.com", "tokobudi.heysite.cloud")
	e.exec.setFail(errors.New("node is down"))
	client.want(200, "DELETE", path, nil)
	if err := e.app.Deployments.SyncDomains(t.Context()); err == nil {
		t.Fatal("expected an error")
	}
	e.exec.setFail(nil)
	if err := e.app.Deployments.SyncDomains(t.Context()); err != nil {
		t.Fatal(err)
	}
	client.awaitHosts("tokobudi.heysite.cloud")
	if ids, err := e.store.DomainsToSync(t.Context()); err != nil || len(ids) != 0 {
		t.Fatalf("nothing should be left to do: %v %v", ids, err)
	}
}
