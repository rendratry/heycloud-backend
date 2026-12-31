package app

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/service"
)

// fakeScanner reports what a test puts in it.
type fakeScanner struct {
	found map[int64]domain.MiningSignals
	fail  error
}

func (f *fakeScanner) ScanMiners(_ context.Context, _ orchestrator.Target, sites []orchestrator.SiteRef, _ map[netip.Addr]string) (map[int64]domain.MiningSignals, error) {
	out := map[int64]domain.MiningSignals{}
	for _, s := range sites {
		if l := f.found[s.ID]; l != nil {
			out[s.ID] = l
		}
	}
	return out, f.fail
}

type miningEnv struct {
	*env
	box     *outbox
	scanner *fakeScanner
	mining  *service.Mining
	admin   *session
}

func newMiningEnv(t *testing.T) *miningEnv {
	e, box := newMailEnv(t)
	m := &miningEnv{env: e, box: box, scanner: &fakeScanner{found: map[int64]domain.MiningSignals{}}, admin: e.admin()}
	m.mining = &service.Mining{Store: e.store, Nodes: e.app.Nodes, Deployments: e.app.Deployments, Scanner: m.scanner, Alerts: e.app.Alerts, SitesDomain: "heycloud.id"}
	return m
}

func (m *miningEnv) scan(id int, signals ...domain.MiningSignal) {
	m.t.Helper()
	m.scanner.found[int64(id)] = signals
	if err := m.mining.Check(m.t.Context()); err != nil {
		m.t.Fatal(err)
	}
}

func (m *miningEnv) cases(list string) []any {
	m.t.Helper()
	return m.admin.want(200, "GET", "/admin/security/mining", nil)[list].([]any)
}

func (m *miningEnv) open() object {
	m.t.Helper()
	l := m.cases("open")
	if len(l) != 1 {
		m.t.Fatalf("want one open case, got %v", l)
	}
	return l[0].(object)
}

func (m *miningEnv) decide(status int, id any, action string) object {
	m.t.Helper()
	return m.admin.want(status, "POST", fmt.Sprintf("/admin/security/mining/%v/%s", id, action), nil)
}

func (m *miningEnv) deliver(client *session, name string) int {
	m.t.Helper()
	id, inv := client.order(name)
	client.pay(inv)
	m.admin.awaitStatus(id, "active")
	return id
}

var (
	full  = domain.MiningSignal{Kind: domain.MiningCPU, Count: 98}
	xmrig = domain.MiningSignal{Kind: domain.MiningProcess, Detail: "xmrig"}
)

func TestMiningIsSuspendedByStaffOnly(t *testing.T) {
	m := newMiningEnv(t)
	budi := m.client("budi@example.com")
	id := m.deliver(budi, "tokobudi")
	path := fmt.Sprintf("/deployments/%d", id)

	m.scan(id, full)
	m.scan(id, full)
	if c := m.open(); c["level"] != "suspected" || c["site_name"] == "" {
		t.Fatalf("unexpected case %v", c)
	}
	m.one(m.box, "dicurigai menambang") // once, not for every scan
	m.scan(id, full, xmrig)
	m.scan(id, xmrig)
	c := m.open()
	if c["level"] != "certain" || len(c["signals"].([]any)) != 2 {
		t.Fatalf("unexpected case %v", c)
	}
	if mail := m.one(m.box, "terdeteksi menambang"); mail.to != "admin@heycloud.id" || !strings.HasSuffix(mail.Button.URL, "/admin/security") {
		t.Fatalf("unexpected email %+v", mail)
	}
	if got := m.admin.want(200, "GET", "/admin/security/mining/summary", nil); num(got["count"]) != 1 {
		t.Fatalf("unexpected summary %v", got)
	}
	// Nothing happens until someone decides.
	m.admin.awaitStatus(id, "active")

	m.decide(409, c["id"], "restore")
	m.decide(202, c["id"], "suspend")
	m.admin.awaitStatus(id, "suspended")
	if d := budi.want(200, "GET", path, nil); d["suspended_mining"] != true || d["suspended_unpaid"] != false {
		t.Fatalf("unexpected deployment %v", d)
	}
	if mail := m.one(m.box, "ditangguhkan"); mail.to != "budi@example.com" {
		t.Fatalf("sent to %s", mail.to)
	}
	m.decide(409, c["id"], "suspend")
	m.decide(409, c["id"], "safe")
	if got := budi.want(409, "POST", path+"/renewal", nil); got["code"] != "suspended_mining" {
		t.Fatalf("unexpected %v", got)
	}
	// A scan that was already running changes nothing.
	m.scan(id, xmrig)
	if got := m.cases("open"); len(got) != 0 {
		t.Fatalf("a suspended service got a new case: %v", got)
	}

	m.decide(202, c["id"], "restore")
	m.admin.awaitStatus(id, "active")
	if d := budi.want(200, "GET", path, nil); d["suspended_mining"] != false {
		t.Fatalf("unexpected deployment %v", d)
	}
	m.scan(id, xmrig)
	if again := m.open(); again["id"] == c["id"] {
		t.Fatal("mining again must open a new case")
	}
}

func TestPayingDoesNotLiftAMiningSuspension(t *testing.T) {
	m := newMiningEnv(t)
	budi := m.client("budi@example.com")
	id, order := budi.order("tokobudi")
	budi.pay(order)
	m.admin.awaitStatus(id, "active")
	m.scan(id, xmrig)

	m.endIn(budi, id, order, 6*dayM)
	m.renew()
	next := num(budi.renewal(id)["invoice_id"])
	m.endIn(budi, id, order, -4*dayM)
	m.renew()
	m.admin.awaitStatus(id, "suspended")

	// It is already suspended for the missed renewal, so only the reason changes.
	m.decide(202, m.open()["id"], "suspend")
	budi.pay(next)
	m.renew()
	d := m.admin.awaitStatus(id, "suspended")
	if d["suspended_mining"] != true {
		t.Fatalf("unexpected deployment %v", d)
	}
}

func TestSafeSignalsAreNotReportedAgain(t *testing.T) {
	m := newMiningEnv(t)
	budi := m.client("budi@example.com")
	id := m.deliver(budi, "tokobudi")
	m.scan(id, full)
	m.decide(202, m.open()["id"], "safe")
	m.scan(id, domain.MiningSignal{Kind: domain.MiningCPU, Count: 91})
	if got := m.cases("open"); len(got) != 0 {
		t.Fatalf("a safe signal came back: %v", got)
	}
	// Something new does count.
	m.scan(id, full, xmrig)
	if c := m.open(); len(c["signals"].([]any)) != 1 || c["level"] != "certain" {
		t.Fatalf("unexpected case %v", c)
	}
	// After a month staff looks again.
	m.backdate(`UPDATE mining_cases SET status = 'safe', resolved_at = ?`, time.Now().UnixMilli()-31*dayM)
	m.scan(id, full)
	m.open()
}

func TestFailedScanIsShown(t *testing.T) {
	m := newMiningEnv(t)
	m.scanner.fail = errors.New("the firewall could not be set")
	if err := m.mining.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	report, err := m.mining.Report(t.Context())
	if err != nil || len(report.Nodes) == 0 || report.Nodes[0].Problem == "" || report.Nodes[0].ScannedAt != nil {
		t.Fatalf("unexpected report %+v: %v", report, err)
	}
}

func TestKnownMinersCannotBeOrdered(t *testing.T) {
	e := newEnv(t)
	budi := e.client("budi@example.com")
	app := backend("api-budi")
	app["repo_or_image"] = "someone/xmrig:latest"
	if got := budi.want(422, "POST", "/orders", object{"package_id": 4, "app": app, "billing_cycle": "monthly"}); got["code"] != "mining_not_allowed" {
		t.Fatalf("unexpected %v", got)
	}
}
