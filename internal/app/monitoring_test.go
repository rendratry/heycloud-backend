package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

func (f *fakeExecutor) Setup(ctx context.Context, t orchestrator.Target, log orchestrator.SetupLog) error {
	log("info", "installing on "+t.IP)
	f.mu.Lock()
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.record("setup", t)
}

func (f *fakeExecutor) NodeNow(ctx context.Context, t orchestrator.Target) (orchestrator.NodeMetrics, error) {
	if err := f.record("metrics", t); err != nil {
		return orchestrator.NodeMetrics{}, err
	}
	return f.MockExecutor.NodeNow(ctx, t)
}

func (f *fakeExecutor) SitesUsage(ctx context.Context, t orchestrator.Target, sites []orchestrator.SiteRef, r orchestrator.Range) (map[int64]orchestrator.SiteUsage, error) {
	if err := f.record("usage", t); err != nil {
		return nil, err
	}
	return f.MockExecutor.SitesUsage(ctx, t, sites, r)
}

func (f *fakeExecutor) ClientReport(ctx context.Context, t orchestrator.Target, site orchestrator.SiteRef, r orchestrator.Range) (orchestrator.ClientReport, error) {
	if err := f.record("report", t); err != nil {
		return orchestrator.ClientReport{}, err
	}
	return f.MockExecutor.ClientReport(ctx, t, site, r)
}

func (s *session) awaitSetup(path, status string) object {
	s.t.Helper()
	var n object
	for range 100 {
		if n = s.want(200, "GET", path, nil); n["setup_status"] == status {
			return n
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.t.Fatalf("setup stayed %v, want %s", n["setup_status"], status)
	return nil
}

func newNode(ip string) object {
	return object{"name": "sby-01", "provider": "Contabo", "region": "Surabaya", "ip_address": ip, "ssh_port": 22, "ssh_user": "root",
		"auth_type": "password", "ssh_credential": "hunter2-secret", "max_deployments": 5, "tags": []string{"umkm-shared"}}
}

func TestNewNodeIsSetUpBeforeItGetsSites(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	hold := make(chan struct{})
	e.exec.mu.Lock()
	e.exec.hold = hold
	e.exec.mu.Unlock()

	path := fmt.Sprintf("/admin/nodes/%d", num(admin.want(201, "POST", "/admin/nodes", newNode("203.0.113.40"))["id"]))
	n := admin.awaitSetup(path, "running")
	if n["is_prepared"] != false {
		t.Fatal("a node is not prepared before its setup finishes")
	}
	if got := admin.want(409, "POST", path+"/setup", nil); got["code"] != "setup_running" {
		t.Fatalf("got %v", got)
	}
	id, inv := client.order("tokobudi")
	admin.want(409, "PUT", fmt.Sprintf("/admin/deployments/%d/node", id), object{"node_id": n["id"]})
	client.pay(inv)
	if d := admin.awaitStatus(id, "active"); d["node_name"] != "jkt-shared-01" {
		t.Fatalf("placed on %v, which is not ready", d["node_name"])
	}

	// A changed address restarts the setup on the new server.
	moved := newNode("203.0.113.41")
	admin.want(200, "PUT", path, moved)
	for range 100 {
		_, _, logs := admin.do("GET", path+"/logs", nil)
		if strings.Contains(logs, "installing on 203.0.113.41") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(hold)
	if n = admin.awaitSetup(path, "ready"); n["is_prepared"] != true || num(n["cpu_cores"]) == 0 {
		t.Fatalf("unexpected node %v", n)
	}
	if e.exec.count("setup@203.0.113.40") != 0 || e.exec.count("setup@203.0.113.41") != 1 {
		t.Fatalf("unexpected calls %v", e.exec.calls)
	}
	client.want(403, "GET", path+"/logs", nil)

	// A failed repeat is reported but keeps the node in use.
	e.exec.setFail(errors.New("apt is broken"))
	admin.want(202, "POST", path+"/setup", nil)
	if n = admin.awaitSetup(path, "failed"); n["setup_error"] != "apt is broken" || n["is_prepared"] != true {
		t.Fatalf("unexpected node %v", n)
	}
	// Saving corrected details tries again.
	e.exec.setFail(nil)
	admin.want(200, "PUT", path, moved)
	admin.awaitSetup(path, "ready")
}

func TestMonitoring(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")
	client.pay(inv)
	admin.awaitStatus(id, "active")

	states := func() []any {
		_, out, _ := admin.do("GET", "/admin/monitoring/nodes", nil)
		return out["data"].([]any)
	}
	if err := e.app.Monitoring.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := states()[0].(object)
	if first["error"] != "" || num(first["metrics"].(object)["ram_total_mb"]) == 0 {
		t.Fatalf("unexpected state %v", first)
	}
	loads := admin.want(200, "GET", "/admin/monitoring/sites?range=24h", nil)
	site := loads["sites"].([]any)[0].(object)
	if site["hostname"] != "tokobudi.heysite.cloud" || num(site["usage"].(object)["requests"]) == 0 {
		t.Fatalf("unexpected site %v", site)
	}
	for _, p := range []string{"/admin/monitoring/nodes/1", fmt.Sprintf("/admin/monitoring/sites/%d", id)} {
		s := admin.want(200, "GET", p+"?range=6h", nil)
		for name, values := range s["values"].(object) {
			if n := len(values.([]any)); n != 181 {
				t.Errorf("%s %s has %d points", p, name, n)
			}
		}
		admin.want(422, "GET", p+"?range=9y", nil)
		client.want(403, "GET", p, nil)
	}

	// An unreachable node keeps its last values and does not hide the rest.
	e.exec.setFail(errors.New("connection refused"))
	if err := e.app.Monitoring.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first = states()[0].(object); first["error"] != "connection refused" || first["metrics"] == nil {
		t.Fatalf("unexpected state %v", first)
	}
	loads = admin.want(200, "GET", "/admin/monitoring/sites", nil)
	if loads["sites"].([]any)[0].(object)["usage"] != nil || loads["failed_nodes"].([]any)[0] != "jkt-shared-01" {
		t.Fatalf("unexpected loads %v", loads)
	}
}

func TestClientsSeeTheirOwnUsage(t *testing.T) {
	e := newEnv(t)
	admin, client, other := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	id, inv := client.order("tokobudi")
	usage, visits := fmt.Sprintf("/deployments/%d/usage", id), fmt.Sprintf("/deployments/%d/visits", id)
	if got := client.want(409, "GET", usage, nil); got["code"] != "service_not_installed" {
		t.Fatalf("got %v", got)
	}
	client.pay(inv)
	admin.awaitStatus(id, "active")

	report := client.want(200, "GET", usage+"?range=6h", nil)
	values := report["values"].(object)
	for _, key := range []string{"cpu_percent", "ram_percent", "requests_ok"} {
		if points, _ := values[key].([]any); len(points) != 181 {
			t.Errorf("%s has %d points", key, len(points))
		}
	}
	// Sizes in megabytes or cores, and a database that does not exist.
	for _, key := range []string{"cpu_cores", "ram_mb", "database_cpu_percent", "database_ram_percent"} {
		if values[key] != nil {
			t.Errorf("clients must not get %s", key)
		}
	}
	if num(report["totals"].(object)["requests"]) == 0 {
		t.Fatalf("unexpected totals %v", report["totals"])
	}
	client.want(422, "GET", usage+"?range=9y", nil)
	client.want(422, "GET", visits+"?days=8", nil)
	other.want(404, "GET", usage, nil)
	other.want(404, "GET", visits, nil)

	// Failures do not tell clients about the server.
	e.exec.setFail(errors.New("dial 203.0.113.10: connection refused"))
	got := client.want(502, "GET", usage+"?range=7d", nil)
	if got["code"] != "usage_unavailable" || strings.Contains(got["message"].(string), "203.0") {
		t.Fatalf("got %v", got)
	}
	e.exec.setFail(nil)

	// Two servers counted today, because the service moved. Lower counts and
	// services that do not exist change nothing.
	day := func(back int) int64 {
		wib := time.FixedZone("WIB", 7*3600)
		now := time.Now().In(wib)
		return time.Date(now.Year(), now.Month(), now.Day()-back, 0, 0, 0, 0, wib).UnixMilli()
	}
	save := func(node int64, visits ...domain.DayVisits) {
		t.Helper()
		if err := e.store.SaveVisits(t.Context(), node, visits); err != nil {
			t.Fatal(err)
		}
	}
	const counted = 1_000_000
	save(1, domain.DayVisits{DeploymentID: int64(id), Day: day(0), Visitors: counted, PageViews: counted + 5},
		domain.DayVisits{DeploymentID: int64(id), Day: day(10), Visitors: 4, PageViews: 6},
		domain.DayVisits{DeploymentID: 999_999, Day: day(0), Visitors: 1, PageViews: 1})
	save(1, domain.DayVisits{DeploymentID: int64(id), Day: day(0), Visitors: 3, PageViews: 3})
	save(99, domain.DayVisits{DeploymentID: int64(id), Day: day(0), Visitors: 2, PageViews: 2})
	_, body, _ := client.do("GET", visits+"?days=30", nil)
	days := body["data"].([]any)
	today, tenth, before := days[29].(object), days[19].(object), days[18].(object)
	if len(days) != 30 || num(today["visitors"]) != counted+2 || num(today["page_views"]) != counted+7 || int64(today["day"].(float64)) != day(0) {
		t.Fatalf("got %d days, today %v", len(days), today)
	}
	if num(tenth["visitors"]) != 4 || before["visitors"] != nil {
		t.Fatalf("got %v and %v", tenth, before)
	}

	// The collection saves what the servers report.
	if err := e.app.Monitoring.CollectVisits(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, body, _ = client.do("GET", visits+"?days=7", nil)
	if days = body["data"].([]any); len(days) != 7 || num(days[5].(object)["visitors"]) == 0 {
		t.Fatalf("got %v", days)
	}
}
