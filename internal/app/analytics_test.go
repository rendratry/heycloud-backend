package app

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// backdate changes rows directly, to put them in the past.
func (e *env) backdate(query string, args ...any) {
	e.t.Helper()
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func TestAnalytics(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	e.client("tono@example.com")
	admin.want(201, "POST", "/admin/vouchers", voucher("HEMAT10", nil))
	admin.want(201, "POST", "/admin/vouchers", voucher("GRATIS", object{"discount_value": 100}))

	// Budi: a discounted page, a backend with database and a free page.
	_, inv := budi.place(withVoucher("tokobudi", "HEMAT10")) // 44,100
	budi.pay(inv)
	apps, inv := budi.place(object{"package_id": 4, "database_package_id": 7, "app": backend("api-budi")}) // 128,000
	budi.pay(inv)
	budi.place(withVoucher("gratis", "GRATIS"))
	// Sari: a bundle paid 40 days ago, an open order and a cancelled one.
	_, old := sari.place(object{"package_id": 10, "site": site("tokosari", 1), "app": backend("api-sari")}) // 149,000
	sari.pay(old)
	sari.order("tokosari2")
	_, cancelled := sari.order("tokosari3")
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", cancelled), nil)
	admin.awaitStatus(apps[0], "active")

	past := time.Now().AddDate(0, 0, -40).UnixMilli()
	e.backdate(`UPDATE invoices SET paid_at = ?, created_at = ? WHERE id = ?`, past, past, old)
	e.backdate(`UPDATE users SET created_at = ? WHERE email = 'sari@example.com'`, past)
	e.backdate(`UPDATE deployments SET expires_at = ? WHERE invoice_id = ?`, time.Now().AddDate(0, 0, -10).UnixMilli(), old)
	e.backdate(`UPDATE client_databases SET expires_at = ? WHERE invoice_id = ?`, time.Now().AddDate(0, 0, -10).UnixMilli(), old)

	r := admin.want(200, "GET", "/admin/analytics", nil)
	current, previous, now := r["current"].(object), r["previous"].(object), r["now"].(object)
	series := r["series"].([]any)
	if r["range"] != "30d" || len(series) != 30 {
		t.Fatalf("unexpected range %v with %d buckets", r["range"], len(series))
	}
	check := func(what string, got any, want int) {
		t.Helper()
		if num(got) != want {
			t.Errorf("%s: got %v, want %d", what, got, want)
		}
	}
	check("revenue", current["revenue_idr"], 172_100)
	check("paid orders", current["paid_orders"], 2)
	check("free orders", current["free_orders"], 1)
	check("discount", current["discount_idr"], 4_900+49_000)
	check("new customers", current["new_customers"], 2)
	check("placed and paid", current["placed"].(object)["paid"], 3)
	check("placed and open", current["placed"].(object)["unpaid"], 1)
	check("placed and cancelled", current["placed"].(object)["cancelled"], 1)
	check("previous revenue", previous["revenue_idr"], 149_000)
	check("previous customers", previous["new_customers"], 1)
	today, sum := series[29].(object), 0
	check("today", today["revenue_idr"], 172_100)
	check("customers today", today["new_customers"], 2)
	for _, b := range series {
		sum += num(b.(object)["previous_revenue_idr"])
	}
	check("sum of the previous line", float64(sum), 149_000)
	check("customers", now["customers"], 3)
	check("active customers", now["active_customers"], 2)
	// Sari's term is over, so only Budi's list prices count.
	check("monthly value", now["monthly_value_idr"], 49_000+128_000+49_000)
	check("unpaid", now["unpaid_idr"], 49_000)

	kinds := map[string]int{}
	for _, k := range r["order_kinds"].([]any) {
		kinds[k.(object)["kind"].(string)] = num(k.(object)["revenue_idr"])
	}
	if len(kinds) != 2 || kinds["landing_page"] != 44_100 || kinds["backend_database"] != 128_000 {
		t.Errorf("unexpected kinds %v", kinds)
	}
	if top := r["top_customers"].([]any); len(top) != 1 || num(top[0].(object)["paid_idr"]) != 172_100 {
		t.Errorf("unexpected top customers %v", top)
	}
	// The overdue bundle has three parts. Budi has weeks left.
	expiring := r["expiring"].([]any)
	if num(r["expiring_total"]) != 3 || len(expiring) != 3 || num(expiring[0].(object)["expires_at"]) > int(time.Now().UnixMilli()) {
		t.Errorf("unexpected expiring services %v", expiring)
	}

	r = admin.want(200, "GET", "/admin/analytics?range=90d", nil)
	check("90 day revenue", r["current"].(object)["revenue_idr"], 321_100)
	kinds = map[string]int{}
	for _, k := range r["order_kinds"].([]any) {
		kinds[k.(object)["kind"].(string)] = num(k.(object)["revenue_idr"])
	}
	if kinds["bundle"] != 149_000 {
		t.Errorf("unexpected kinds %v", kinds)
	}
	r = admin.want(200, "GET", "/admin/analytics?range=12m", nil)
	if r["unit"] != "month" || len(r["series"].([]any)) != 12 {
		t.Errorf("unexpected months %v", r["series"])
	}
	check("12 month revenue", r["current"].(object)["revenue_idr"], 321_100)

	admin.want(422, "GET", "/admin/analytics?range=1y", nil)
	budi.want(403, "GET", "/admin/analytics", nil)
}

func TestCustomers(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	e.client("tono_1@example.com")
	_, inv := budi.order("tokobudi")
	budi.pay(inv)
	budi.order("tokobudi2")
	_, inv = sari.order("tokosari")
	sari.pay(inv)
	e.backdate(`UPDATE deployments SET status = 'cancelled' WHERE subdomain = 'tokosari'`)

	list := func(query string) (names []string) {
		t.Helper()
		status, got, text := admin.do("GET", "/admin/customers?"+query, nil)
		if status != 200 || strings.Contains(text, "password") {
			t.Fatalf("%s: %d %s", query, status, text)
		}
		for _, c := range got["data"].([]any) {
			name, _, _ := strings.Cut(c.(object)["email"].(string), "@")
			names = append(names, name)
		}
		return names
	}
	for query, want := range map[string]string{
		"": "tono_1 sari budi", "status=active": "budi", "status=former": "sari", "status=lead": "tono_1",
		"q=SARI": "sari", "q=_": "tono_1", "q=%25": "", "sort=spending": "sari budi tono_1", "sort=last_paid": "sari budi tono_1",
	} {
		if got := strings.Join(list(query), " "); got != want {
			t.Errorf("%q: got %q, want %q", query, got, want)
		}
	}
	id := num(budi.want(200, "GET", "/auth/me", nil)["id"])
	c := admin.want(200, "GET", fmt.Sprintf("/admin/customers/%d", id), nil)
	if c["status"] != "active" || num(c["services"]) != 1 || num(c["paid_orders"]) != 1 || num(c["paid_idr"]) != 49_000 || num(c["unpaid_idr"]) != 49_000 {
		t.Fatalf("unexpected customer %v", c)
	}
	// Superadmins are not customers.
	admin.want(404, "GET", fmt.Sprintf("/admin/customers/%d", num(admin.want(200, "GET", "/auth/me", nil)["id"])), nil)
	admin.want(422, "GET", "/admin/customers?sort=name", nil)
	budi.want(403, "GET", "/admin/customers", nil)
}
