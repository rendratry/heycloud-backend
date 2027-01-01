package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/service"
)

// fakeHealth takes chosen addresses down.
type fakeHealth struct {
	mu      sync.Mutex
	down    map[string]bool
	offline bool
}

func (f *fakeHealth) set(name string, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down[name] = down
}

func (f *fakeHealth) check(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down[name] || f.offline {
		return errors.New("Tidak menjawab dalam 10 detik")
	}
	return nil
}

func (f *fakeHealth) Online(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.offline
}
func (f *fakeHealth) Node(_ context.Context, ip string, _ int) error { return f.check(ip) }
func (f *fakeHealth) Port(_ context.Context, ip string, port int) error {
	return f.check(fmt.Sprintf("%s:%d", ip, port))
}
func (f *fakeHealth) Site(_ context.Context, _, host string) error { return f.check(host) }

type outageEnv struct {
	*env
	health *fakeHealth
	box    *outbox
	seen   int
	last   sentMail
	alerts *service.Alerts
}

func newOutageEnv(t *testing.T) *outageEnv {
	e, box := newMailEnv(t)
	o := &outageEnv{env: e, health: &fakeHealth{down: map[string]bool{}}, box: box}
	o.restart()
	return o
}

// restart forgets what a new process would not know. The running app has its
// own Alerts, which finds everything up.
func (o *outageEnv) restart() {
	o.alerts = &service.Alerts{Store: o.store, Checker: o.health, Mail: o.app.Mail, SitesDomain: "heysite.cloud"}
}

// check runs some rounds and returns the subjects of the emails they sent.
func (o *outageEnv) check(rounds int) []string {
	o.t.Helper()
	for range rounds {
		if err := o.alerts.Check(o.t.Context()); err != nil {
			o.t.Fatal(err)
		}
	}
	subjects, n := []string{}, 0
	for _, m := range o.mails(o.box, "") {
		if m.to != "admin@heycloud.id" || m.Subject == setupNotice {
			continue // clients get emails about their orders
		}
		if n++; n > o.seen {
			subjects, o.last = append(subjects, m.Subject), m
		}
	}
	o.seen = n
	return subjects
}

func (o *outageEnv) want(got []string, want ...string) {
	o.t.Helper()
	if !slices.Equal(got, want) {
		o.t.Fatalf("got emails %q, want %q", got, want)
	}
}

func (o *outageEnv) site(admin, client *session, name string) (id int) {
	o.t.Helper()
	id, inv := client.order(name)
	client.pay(inv)
	admin.awaitStatus(id, "active")
	return id
}

func TestWebsiteOutage(t *testing.T) {
	o := newOutageEnv(t)
	admin, client := o.admin(), o.client("budi@example.com")
	id := o.site(admin, client, "tokobudi")
	o.site(admin, client, "tokositi")

	o.want(o.check(5))
	// A short interruption alerts nobody.
	o.health.set("tokobudi.heysite.cloud", true)
	o.want(o.check(2))
	o.health.set("tokobudi.heysite.cloud", false)
	o.want(o.check(1))
	o.health.set("tokobudi.heysite.cloud", true)
	o.want(o.check(2))

	o.want(o.check(1), "Website tokobudi.heysite.cloud tidak menjawab")
	if m := o.last; m.Button.URL != "http://localhost:3000/admin/monitoring" || !strings.Contains(m.Lines[0], "Tidak menjawab dalam 10 detik.") {
		t.Fatalf("unexpected email %+v", m)
	}
	// It is told once, also across a restart.
	o.want(o.check(5))
	o.restart()
	o.want(o.check(5))

	report := admin.want(200, "GET", "/admin/monitoring/incidents", nil)
	open := report["open"].([]any)
	if len(open) != 1 || num(open[0].(object)["deployment_id"]) != id || open[0].(object)["site_name"] != "Toko Budi" {
		t.Fatalf("unexpected report %v", report)
	}

	o.health.set("tokobudi.heysite.cloud", false)
	o.want(o.check(2))
	o.want(o.check(3), "Website tokobudi.heysite.cloud sudah pulih")
	report = admin.want(200, "GET", "/admin/monitoring/incidents", nil)
	ended := report["ended"].([]any)
	if len(report["open"].([]any)) != 0 || len(ended) != 1 || ended[0].(object)["is_recovered"] != true {
		t.Fatalf("unexpected report %v", report)
	}
	client.want(403, "GET", "/admin/monitoring/incidents", nil)

	if to := admin.want(202, "POST", "/admin/monitoring/alerts/test", nil)["recipients"].([]any); len(to) != 1 {
		t.Fatalf("unexpected recipients %v", to)
	}
	o.want(o.check(0), "Uji coba peringatan Hey Cloud")
}

func TestServerOutageCoversItsWebsites(t *testing.T) {
	o := newOutageEnv(t)
	admin, client := o.admin(), o.client("budi@example.com")
	hosts := []string{"satu.heysite.cloud", "dua.heysite.cloud"}
	id := 0
	for _, h := range hosts {
		id = o.site(admin, client, strings.TrimSuffix(h, ".heysite.cloud"))
	}
	node := num(admin.want(200, "GET", fmt.Sprintf("/admin/deployments/%d", id), nil)["vps_node_id"])
	path := fmt.Sprintf("/admin/nodes/%d", node)
	n := admin.want(200, "GET", path, nil)
	set := func(down bool) {
		o.health.set(n["ip_address"].(string), down)
		for _, h := range hosts {
			o.health.set(h, down)
		}
	}
	name := fmt.Sprintf("Server %s (2 layanan klien)", n["name"])

	set(true)
	o.want(o.check(6), name+" tidak menjawab")
	// The websites need a moment after the server is back.
	o.health.set(n["ip_address"].(string), false)
	o.want(o.check(2))
	set(false)
	o.want(o.check(5), name+" sudah pulih")

	// All websites failing on a reachable server make one email.
	for _, h := range hosts {
		o.health.set(h, true)
	}
	o.want(o.check(3), "2 gangguan baru: Website dua.heysite.cloud dan lainnya")
	if lines := o.last.Lines; len(lines) != 2 {
		t.Fatalf("unexpected lines %q", lines)
	}

	// Without internet access here, nothing can be said about others.
	o.health.offline = true
	o.want(o.check(5))
	o.health.offline = false

	// Maintenance is announced by staff, so it ends the outages quietly.
	update := object{"status": "maintenance", "ssh_credential": ""}
	for _, key := range []string{"name", "provider", "region", "ip_address", "ssh_port", "ssh_user", "auth_type", "max_deployments", "tags"} {
		update[key] = n[key]
	}
	admin.want(200, "PUT", path, update)
	o.want(o.check(4))
	report := admin.want(200, "GET", "/admin/monitoring/incidents", nil)
	if len(report["open"].([]any)) != 0 || report["ended"].([]any)[0].(object)["is_recovered"] != false {
		t.Fatalf("unexpected report %v", report)
	}
}

func TestSuspendedWebsitesAreNotWatched(t *testing.T) {
	o := newOutageEnv(t)
	admin, client := o.admin(), o.client("budi@example.com")
	id := o.site(admin, client, "tokobudi")
	o.health.set("tokobudi.heysite.cloud", true)
	o.want(o.check(3), "Website tokobudi.heysite.cloud tidak menjawab")
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", id), nil)
	admin.awaitStatus(id, "suspended")
	o.want(o.check(4))
	report := admin.want(200, "GET", "/admin/monitoring/incidents", nil)
	if len(report["open"].([]any)) != 0 {
		t.Fatalf("unexpected report %v", report)
	}
}
