package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/dns"
)

// fakeCloudflare imitates the DNS records API of one zone.
type fakeCloudflare struct {
	mu      sync.Mutex
	next    int
	records []object
	down    bool
	writes  int
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, result any, reason string) {
		w.WriteHeader(status)
		out := object{"success": reason == "", "errors": []object{}, "result": result}
		if reason != "" {
			out["errors"] = []object{{"code": 1000, "message": reason}}
		}
		json.NewEncoder(w).Encode(out) //nolint:errcheck
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/zones/zone1/dns_records")
	id = strings.TrimPrefix(id, "/")
	if f.down {
		reply(503, nil, "down")
		return
	}
	if !ok || r.Header.Get("Authorization") != "Bearer token" {
		reply(403, nil, "Authentication error")
		return
	}
	var body object
	if r.Method != http.MethodGet {
		f.writes++
		json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck
	}
	at := -1
	for i, rec := range f.records {
		if rec["id"] == id {
			at = i
		}
	}
	switch {
	case r.Method == http.MethodGet:
		q, found := r.URL.Query(), []object{}
		for _, rec := range f.records {
			if name := q.Get("name.exact"); name == "" || rec["name"] == name {
				found = append(found, rec)
			}
		}
		page, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("per_page"))
		from := min((page-1)*size, len(found))
		reply(200, found[from:min(from+size, len(found))], "")
	case r.Method == http.MethodPost:
		reply(200, f.add(body), "")
	case at < 0:
		reply(404, nil, "Record does not exist.")
	case r.Method == http.MethodPatch:
		for k, v := range body {
			f.records[at][k] = v
		}
		reply(200, f.records[at], "")
	case r.Method == http.MethodDelete:
		f.records = append(f.records[:at:at], f.records[at+1:]...)
		reply(200, object{"id": id}, "")
	}
}

func (f *fakeCloudflare) add(rec object) object {
	f.next++
	rec["id"] = fmt.Sprintf("rec%d", f.next)
	f.records = append(f.records, rec)
	return rec
}

func (f *fakeCloudflare) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// find returns "content|comment" of every record with this name.
func (f *fakeCloudflare) find(name string) (out []string) {
	f.with(func() {
		for _, r := range f.records {
			if r["name"] == name+".heysite.cloud" {
				comment, _ := r["comment"].(string)
				out = append(out, fmt.Sprintf("%v|%v", r["content"], strings.TrimSuffix(comment, " (automatic, do not edit)")))
			}
		}
	})
	return out
}

func newDNSEnv(t *testing.T) (*env, *fakeCloudflare) {
	f := &fakeCloudflare{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return newEnvWith(t, func(a *App) {
		a.Deployments.DNS = dns.NewCloudflare("token", "zone1", "production")
		a.Deployments.DNS.BaseURL = srv.URL
	}), f
}

func expectRecords(t *testing.T, f *fakeCloudflare, name string, want ...string) {
	t.Helper()
	if got := f.find(name); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s: got records %v, want %v", name, got, want)
	}
}

func TestDNSFollowsTheSite(t *testing.T) {
	e, f := newDNSEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")
	expectRecords(t, f, "tokobudi")
	client.pay(inv)
	admin.awaitStatus(id, "active")
	owner := fmt.Sprintf("|heycloud:production:%d", id)
	expectRecords(t, f, "tokobudi", "203.0.113.10"+owner)
	if r := f.records[0]; r["proxied"] != false || r["type"] != "A" {
		t.Fatalf("unexpected record %v", r)
	}
	_, _, visible := client.do("GET", fmt.Sprintf("/deployments/%d/logs", id), nil)
	if !strings.Contains(visible, "tokobudi.heysite.cloud sudah diarahkan") || strings.Contains(visible, "203.0.113") {
		t.Fatalf("unexpected client log %s", visible)
	}

	// A failed migration must leave visitors on the old node.
	node := fmt.Sprintf("/admin/deployments/%d/node", id)
	e.exec.setFail(errors.New("docker is down"))
	admin.want(200, "PUT", node, object{"node_id": 2})
	admin.awaitStatus(id, "failed")
	if err := e.app.Deployments.SyncDNS(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectRecords(t, f, "tokobudi", "203.0.113.10"+owner)
	e.exec.setFail(nil)
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", id), nil)
	admin.awaitStatus(id, "active")
	expectRecords(t, f, "tokobudi", "203.0.113.20"+owner)

	// Nothing to do means no writes.
	var before, after int
	f.with(func() { before = f.writes })
	err := e.app.Deployments.SyncDNS(t.Context())
	f.with(func() { after = f.writes })
	if err != nil || after != before {
		t.Fatalf("got %d writes, %v", after-before, err)
	}
}

func TestDNSRecoversFromAnOutage(t *testing.T) {
	e, f := newDNSEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")
	f.with(func() { f.down = true })
	client.pay(inv)
	admin.awaitStatus(id, "active")
	if _, _, all := admin.do("GET", fmt.Sprintf("/admin/deployments/%d/logs", id), nil); !strings.Contains(all, "HTTP 503") {
		t.Fatalf("the superadmin must see the failure: %s", all)
	}
	if e.app.Deployments.SyncDNS(t.Context()) == nil {
		t.Fatal("expected an error")
	}
	f.with(func() { f.down = false })
	if err := e.app.Deployments.SyncDNS(t.Context()); err != nil {
		t.Fatal(err)
	}
	owner := fmt.Sprintf("|heycloud:production:%d", id)
	expectRecords(t, f, "tokobudi", "203.0.113.10"+owner)

	// Somebody edits it, then a suspended site loses it.
	f.with(func() { f.records[0]["content"] = "198.51.100.1" })
	if err := e.app.Deployments.SyncDNS(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectRecords(t, f, "tokobudi", "203.0.113.10"+owner)
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", id), nil)
	admin.awaitStatus(id, "suspended")
	f.with(func() { f.records = nil })
	for range 50 { // the suspend job may still hold the deployment
		if err := e.app.Deployments.SyncDNS(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(f.find("tokobudi")) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	expectRecords(t, f, "tokobudi", "203.0.113.10"+owner)
}

func TestDNSLeavesOtherRecordsAlone(t *testing.T) {
	e, f := newDNSEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")
	manual, manualInv := client.order("manual")
	add := func(kind, name, content, comment string) {
		f.with(func() {
			f.add(object{"type": kind, "name": name + ".heysite.cloud", "content": content, "comment": comment})
		})
	}
	for i := range 1100 { // more than one page
		add("TXT", fmt.Sprintf("filler%d", i), "x", "")
	}
	add("CNAME", "tokobudi", "elsewhere.example", "")
	add("A", "manual", "203.0.113.10", "")
	add("A", "grafana", "198.51.100.9", "")
	add("A", "tokolain", "198.51.100.9", "heycloud:staging:1")
	add("A", "x.tokodalam", "198.51.100.9", fmt.Sprintf("heycloud:production:%d", id))
	add("A", "bekas", "203.0.113.10", fmt.Sprintf("heycloud:production:%d", id))
	add("A", "hilang", "203.0.113.10", "heycloud:production:9999")

	client.pay(inv)
	client.pay(manualInv)
	admin.awaitStatus(id, "active")
	admin.awaitStatus(manual, "active")
	if err := e.app.Deployments.SyncDNS(t.Context()); err == nil || !strings.Contains(err.Error(), "tokobudi: a DNS record") {
		t.Fatalf("expected a conflict, got %v", err)
	}
	expectRecords(t, f, "tokobudi", "elsewhere.example|")
	expectRecords(t, f, "manual", fmt.Sprintf("203.0.113.10|heycloud:production:%d", manual))
	expectRecords(t, f, "grafana", "198.51.100.9|")
	expectRecords(t, f, "tokolain", "198.51.100.9|heycloud:staging:1")
	expectRecords(t, f, "x.tokodalam", fmt.Sprintf("198.51.100.9|heycloud:production:%d", id))
	expectRecords(t, f, "bekas") // nobody holds this name any more
	expectRecords(t, f, "hilang", "203.0.113.10|heycloud:production:9999")

	for name, available := range map[string]bool{"grafana": false, "filler1099": false, "tokobaru": true} {
		if got := client.want(200, "GET", "/subdomains/check?name="+name, nil)["available"]; got != available {
			t.Errorf("%s: available is %v", name, got)
		}
	}
}
