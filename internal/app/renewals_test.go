package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

func (e *env) renew() {
	e.t.Helper()
	if err := e.app.Billing.RenewServices(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

const (
	hour = int64(time.Hour / time.Millisecond)
	dayM = 24 * hour
)

// shift moves an order's term, and its unpaid renewals, by some time.
func (e *env) shift(order int, ms int64) {
	e.t.Helper()
	e.backdate(`UPDATE deployments SET expires_at = expires_at + ? WHERE invoice_id = ?`, ms, order)
	e.backdate(`UPDATE client_databases SET expires_at = expires_at + ? WHERE invoice_id = ?`, ms, order)
	e.backdate(`UPDATE invoices SET due_at = due_at + ?, period_start = period_start + ? WHERE renewal_of = ? AND status <> 'paid'`, ms, ms, order)
}

// endIn moves an order's term to end after the given time.
func (e *env) endIn(s *session, id, order int, ms int64) {
	e.t.Helper()
	e.shift(order, time.Now().UnixMilli()+ms-expiry(s, id))
}

func expiry(s *session, id int) int64 {
	return int64(s.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil)["expires_at"].(float64))
}

// awaitWritable waits for the check that a payment starts by itself.
func (e *env) awaitWritable(s *session, path string) {
	e.t.Helper()
	for range 100 {
		if s.want(200, "GET", path, nil)["is_over_limit"] == false {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatal("a paid database must be writable again at once")
}

func (s *session) renewal(id int) object {
	s.t.Helper()
	r, _ := s.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil)["renewal"].(object)
	return r
}

func TestRenewalCycle(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	admin.want(201, "POST", "/admin/vouchers", voucher("HEMAT10", nil))
	ids, order := budi.place(withVoucher("tokobudi", "HEMAT10"))
	id := ids[0]
	path := fmt.Sprintf("/deployments/%d", id)
	budi.want(409, "POST", path+"/renewal", nil) // not delivered yet
	budi.pay(order)
	admin.awaitStatus(id, "active")

	// Eleven days before the end nothing happens, nine days before there is one
	// invoice at the full price.
	e.endIn(budi, id, order, 11*dayM)
	e.renew()
	if r := budi.renewal(id); r["invoice_id"] != nil || num(r["amount_idr"]) != 49_000 {
		t.Fatalf("unexpected renewal %v", r)
	}
	e.endIn(budi, id, order, 9*dayM)
	e.renew()
	e.renew()
	r := budi.renewal(id)
	if r["invoice_id"] == nil || r["cut_off_at"] == nil {
		t.Fatalf("no renewal invoice: %v", r)
	}
	inv := num(r["invoice_id"])
	bill := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	if num(bill["renewal_of"]) != order || num(bill["amount_idr"]) != 49_000 || bill["voucher_id"] != nil || int64(bill["due_at"].(float64)) != expiry(budi, id) {
		t.Fatalf("unexpected invoice %v", bill)
	}
	if again := budi.want(200, "POST", path+"/renewal", nil); num(again["id"]) != inv {
		t.Fatalf("an open renewal must be reused: %v", again)
	}
	sari.want(404, "POST", path+"/renewal", nil)

	// Paying early keeps the days that are left.
	before := expiry(budi, id)
	budi.pay(inv)
	want := time.UnixMilli(before).AddDate(0, 1, 0)
	if got := time.UnixMilli(expiry(budi, id)); got.Before(want.AddDate(0, 0, -4)) || got.After(want) {
		t.Fatalf("got %v, want about %v", got, want)
	}
	budi.want(409, "POST", fmt.Sprintf("/invoices/%d/pay", inv), nil)

	// The next term is not paid: reminders, grace, suspension.
	e.endIn(budi, id, order, 9*dayM)
	e.renew()
	second := num(budi.renewal(id)["invoice_id"])
	for _, left := range []int64{4 * dayM, 12 * hour, -2 * dayM} {
		e.endIn(budi, id, order, left)
		e.renew()
		e.renew()
	}
	time.Sleep(100 * time.Millisecond)
	if d := budi.want(200, "GET", path, nil); d["status"] != "active" {
		t.Fatalf("the grace period must be kept: %v", d["status"])
	}
	// A late invoice opens a new payment page once the old one is over.
	first := budi.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", second), nil)["payment_url"]
	if same := budi.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", second), nil); same["payment_url"] != first {
		t.Fatal("an open payment page must be reused")
	}
	e.backdate(`UPDATE invoices SET payment_expires_at = 1, payment_url = 'https://old' WHERE id = ?`, second)
	if fresh := budi.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", second), nil); fresh["payment_url"] == "https://old" {
		t.Fatal("a payment page that is over must be replaced")
	}

	e.endIn(budi, id, order, -4*dayM)
	e.renew()
	if d := admin.awaitStatus(id, "suspended"); d["suspended_unpaid"] != true {
		t.Fatalf("unexpected deployment %v", d)
	}
	e.renew()
	reminders := 0
	for _, subject := range []string{"Perpanjang Toko Budi sebelum", "Perpanjangan Toko Budi jatuh tempo", "Layanan Toko Budi ditangguhkan"} {
		for _, m := range e.mails(box, subject) {
			reminders++
			if m.to != "budi@example.com" || !strings.Contains(m.Button.URL, "/dashboard/billing?invoice=HC-") {
				t.Errorf("unexpected mail %+v", m)
			}
		}
	}
	// One about the first renewal, five about the second.
	if reminders != 6 {
		t.Fatalf("got %d reminders", reminders)
	}

	// An admin cannot lift it without a payment. Paying does, and the client
	// does not pay for the days without service.
	if got := admin.want(409, "POST", fmt.Sprintf("/admin/deployments/%d/unsuspend", id), nil); got["code"] != "renewal_unpaid" {
		t.Fatalf("unexpected error %v", got)
	}
	budi.pay(second)
	admin.awaitStatus(id, "active")
	if end := time.UnixMilli(expiry(budi, id)); time.Until(end) < 27*24*time.Hour {
		t.Fatalf("a late payment must start the term now, got %v", end)
	}

	paid := e.mails(box, "diterima")
	if m := paid[len(paid)-1]; !strings.Contains(m.Lines[0], "perpanjangan") || m.Facts[len(m.Facts)-1].Label != "Masa layanan" {
		t.Errorf("unexpected confirmation %+v", m)
	}

	// The figures count the renewals as landing pages, and the order only once.
	report := admin.want(200, "GET", "/admin/analytics", nil)
	if kinds := report["order_kinds"].([]any); len(kinds) != 1 || kinds[0].(object)["kind"] != "landing_page" || num(kinds[0].(object)["revenue_idr"]) != 44_100+2*49_000 {
		t.Errorf("unexpected kinds %v", kinds)
	}
	if now := report["now"].(object); num(now["monthly_value_idr"]) != 49_000 {
		t.Errorf("unexpected monthly value %v", now)
	}
	if placed := report["current"].(object)["placed"].(object); num(placed["paid"]) != 1 {
		t.Errorf("renewals are not orders: %v", placed)
	}
}

func TestAdminSuspensionSurvivesPayment(t *testing.T) {
	e, _ := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, order := budi.order("tokobudi")
	budi.pay(order)
	admin.awaitStatus(id, "active")
	e.endIn(budi, id, order, 6*dayM)
	e.renew()
	inv := num(budi.renewal(id)["invoice_id"])
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", id), nil)
	if d := admin.awaitStatus(id, "suspended"); d["suspended_unpaid"] != false {
		t.Fatalf("unexpected deployment %v", d)
	}
	budi.pay(inv)
	e.renew()
	time.Sleep(200 * time.Millisecond)
	admin.awaitStatus(id, "suspended")
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/unsuspend", id), nil)
	admin.awaitStatus(id, "active")
}

// A service whose term ended long before renewals existed gets a warning first.
func TestOldServicesGetNoticeFirst(t *testing.T) {
	e, _ := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, order := budi.order("tokobudi")
	budi.pay(order)
	admin.awaitStatus(id, "active")
	e.endIn(budi, id, order, -60*dayM)
	e.renew()
	time.Sleep(100 * time.Millisecond)
	admin.awaitStatus(id, "active")
	inv := num(budi.renewal(id)["invoice_id"])
	bill := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	if left := int64(bill["due_at"].(float64)) - time.Now().UnixMilli(); left < 2*dayM {
		t.Fatalf("due in %d ms", left)
	}

	// Cancelling the invoice does not make the service free, and the client can
	// still ask for a new one.
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", inv), nil)
	e.backdate(`UPDATE invoices SET due_at = due_at - ? WHERE id = ?`, 7*dayM, inv)
	e.renew()
	admin.awaitStatus(id, "suspended")
	if r := budi.renewal(id); r["invoice_id"] != nil {
		t.Fatalf("a cancelled renewal must not come back by itself: %v", r)
	}
	fresh := budi.want(200, "POST", fmt.Sprintf("/deployments/%d/renewal", id), nil)
	e.renew()
	time.Sleep(100 * time.Millisecond)
	admin.awaitStatus(id, "suspended") // a new invoice alone changes nothing
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/mark-paid", num(fresh["id"])), object{"note": "transfer BCA"})
	admin.awaitStatus(id, "active")
	if end := time.UnixMilli(expiry(budi, id)); time.Until(end) < 27*24*time.Hour {
		t.Fatalf("unexpected end %v", end)
	}
}

func TestBundleRenewsAsOne(t *testing.T) {
	e, _ := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, order := budi.place(object{"package_id": 10, "site": site("tokobudi", 1), "app": backend("api-budi")})
	budi.pay(order)
	for _, id := range ids {
		admin.awaitStatus(id, "active")
	}
	e.endIn(budi, ids[0], order, 6*dayM)
	e.renew()
	inv := num(budi.renewal(ids[0])["invoice_id"])
	if other := num(budi.renewal(ids[1])["invoice_id"]); other != inv {
		t.Fatalf("got two renewals, %d and %d", inv, other)
	}
	db := budi.want(200, "GET", fmt.Sprintf("/deployments/%d/database", ids[1]), nil)
	if db["renewal"] != nil {
		t.Fatalf("the database is part of the bundle: %v", db)
	}
	status, list, _ := budi.do("GET", fmt.Sprintf("/invoices?deployment_id=%d", ids[1]), nil)
	if status != 200 || len(list["data"].([]any)) != 2 {
		t.Fatalf("both parts must list the renewal: %v", list)
	}
	// The application's last deployment failed, but its old version may run on.
	e.backdate(`UPDATE deployments SET status = 'failed' WHERE id = ?`, ids[1])
	e.endIn(budi, ids[0], order, -4*dayM)
	e.renew()
	for _, id := range ids {
		admin.awaitStatus(id, "suspended")
	}
	budi.pay(inv)
	for _, id := range ids {
		admin.awaitStatus(id, "active")
	}
	if a, b := expiry(budi, ids[0]), expiry(budi, ids[1]); a != b {
		t.Fatalf("the parts end at different times: %d and %d", a, b)
	}
}

func TestUnpaidDatabaseBecomesReadOnly(t *testing.T) {
	e, _ := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	ids, order := budi.place(object{"package_id": 4, "app": backend("api-budi")})
	budi.pay(order)
	admin.awaitStatus(ids[0], "active")
	path := fmt.Sprintf("/deployments/%d/database", ids[0])
	added := num(budi.want(201, "POST", path, object{"package_id": 7, "billing_cycle": "yearly"})["id"])
	budi.pay(added)
	admin.awaitDatabase(ids[0], "active")

	// The backend has weeks left, the database term is over.
	end := time.Now().UnixMilli() + 11*dayM
	e.backdate(`UPDATE client_databases SET expires_at = ? WHERE invoice_id = ?`, end, added)
	e.renew()
	if r := budi.want(200, "GET", path, nil)["renewal"].(object); r["invoice_id"] != nil {
		t.Fatalf("invoiced too early: %v", r)
	}
	e.shift(added, -2*dayM)
	e.renew()
	db := budi.want(200, "GET", path, nil)
	r := db["renewal"].(object)
	if num(r["amount_idr"]) != 490_000 || r["invoice_id"] == nil {
		t.Fatalf("yearly terms are invoiced 10 days ahead too: %v", r)
	}
	if budi.renewal(ids[0])["invoice_id"] != nil {
		t.Fatal("the backend is not due yet")
	}
	e.shift(added, -13*dayM)
	e.renew()
	check := func(want bool) {
		t.Helper()
		if err := e.app.Deployments.CheckDatabases(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := budi.want(200, "GET", path, nil); got["is_over_limit"] != want {
			t.Fatalf("got %v, want read-only %v", got, want)
		}
	}
	check(true)
	admin.awaitStatus(ids[0], "active")
	budi.pay(num(r["invoice_id"]))
	e.awaitWritable(budi, path)
	if _, _, logs := budi.do("GET", fmt.Sprintf("/deployments/%d/logs", ids[0]), nil); !strings.Contains(logs, "Database hanya bisa dibaca") {
		t.Fatalf("unexpected logs %s", logs)
	}
}

func TestBrokenAppReturnsAsFailed(t *testing.T) {
	e, _ := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, order := budi.order("tokobudi")
	budi.pay(order)
	admin.awaitStatus(id, "active")
	e.endIn(budi, id, order, 6*dayM)
	e.renew()
	inv := num(budi.renewal(id)["invoice_id"])
	e.endIn(budi, id, order, -4*dayM)
	e.renew()
	admin.awaitStatus(id, "suspended")
	e.exec.setFail(&orchestrator.ClientError{Message: "Aplikasi tidak merespons"})
	budi.pay(inv)
	admin.awaitStatus(id, "failed")
	e.exec.setFail(nil)
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", id), nil)
	admin.awaitStatus(id, "active")
}

// A client may ask for the invoice early. The emails still come at their times.
func TestEarlyRenewalKeepsReminders(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	id, order := budi.order("tokobudi")
	budi.pay(order)
	admin.awaitStatus(id, "active")
	budi.want(200, "POST", fmt.Sprintf("/deployments/%d/renewal", id), nil)
	for i, left := range []int64{20 * dayM, 10 * dayM, 5 * dayM, dayM, 0} {
		e.endIn(budi, id, order, left)
		e.renew()
		e.renew()
		if got := len(e.mails(box, "Perpanjang")); got != i {
			t.Fatalf("%d days before the end: got %d mails, want %d", left/dayM, got, i)
		}
	}
}
