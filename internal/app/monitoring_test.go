package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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
	if site["hostname"] != "tokobudi.heycloud.id" || num(site["usage"].(object)["requests"]) == 0 {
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
