package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestServiceOnlineEmail(t *testing.T) {
	e, box := newMailEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	// A page without content is no reason to invite customers yet.
	id, inv := budi.order("toko-budi")
	budi.pay(inv)
	admin.awaitStatus(id, "active")
	m := e.one(box, "sudah online")
	if m.to != "budi@example.com" || !strings.HasSuffix(m.Button.URL, fmt.Sprintf("/dashboard/services/%d/content", id)) || !strings.HasPrefix(m.Facts[0].Value, "https://toko-budi.") {
		t.Fatalf("unexpected email %+v", m)
	}
	apps, inv := budi.place(object{"package_id": 4, "app": backend("api-budi")})
	budi.pay(inv)
	admin.awaitStatus(apps[0], "active")
	if got := e.mails(box, "sudah online"); len(got) != 2 || !strings.HasSuffix(got[1].Button.URL, fmt.Sprintf("/dashboard/services/%d", apps[0])) {
		t.Fatalf("unexpected emails %+v", got)
	}
	// Later deployments are no news.
	budi.want(202, "POST", fmt.Sprintf("/deployments/%d/redeploy", apps[0]), nil)
	admin.awaitStatus(apps[0], "active")
	if got := e.mails(box, "sudah online"); len(got) != 2 {
		t.Fatalf("%d emails after another deployment, want 2", len(got))
	}
	data, inv := budi.place(alone("data-budi", "mysql"))
	budi.pay(inv)
	admin.awaitStatus(data[0], "active")
	if m := e.one(box, "siap dipakai"); strings.Contains(m.Facts[0].Value, "https://") {
		t.Errorf("unexpected address %v", m.Facts)
	}
}

func TestFreeMonthReminder(t *testing.T) {
	e, box := newMailEnv(t)
	remind := func() int {
		t.Helper()
		if err := e.app.Billing.RemindOffers(t.Context()); err != nil {
			t.Fatal(err)
		}
		return len(e.mails(box, "Bulan gratis"))
	}
	age := func(name string, ms int64) {
		e.backdate(`UPDATE users SET created_at = ROUND(UNIX_TIMESTAMP(NOW(3)) * 1000) - ? WHERE email = ?`, ms, name+"@example.com")
	}
	for _, name := range []string{"budi", "used", "off", "late"} {
		e.newcomer(name)
	}
	used := e.login("used@example.com", "rahasia-123")
	used.want(201, "POST", "/orders", free(object{"package_id": 1, "site": site("toko-used", 1)}))
	e.backdate(`UPDATE users SET email_reminders = FALSE WHERE email = 'off@example.com'`)
	for _, name := range []string{"budi", "used", "off"} {
		age(name, 11*dayM-hour)
	}
	age("late", 14*dayM+hour)
	if n := remind(); n != 0 {
		t.Fatalf("%d reminders, more than 3 days before the end", n)
	}
	for _, name := range []string{"budi", "used", "off"} {
		age(name, 11*dayM+hour)
	}
	remind()
	if n := remind(); n != 1 {
		t.Fatalf("%d reminders, want 1", n)
	}
	if m := e.one(box, "Bulan gratis"); m.to != "budi@example.com" || len(m.Lines) != 1 {
		t.Fatalf("unexpected email %+v", m)
	}
}
