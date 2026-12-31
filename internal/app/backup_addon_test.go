package app

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func (b *backupEnv) plan() object {
	b.t.Helper()
	return b.client.want(200, "GET", b.path+"/backups/addon", nil)
}

func (b *backupEnv) buy(addon int) object {
	b.t.Helper()
	return b.client.want(200, "POST", b.path+"/backups/addon", object{"addon_id": addon})
}

func backupSize(days, monthly int) object {
	return object{"kind": "database_backup", "amount": days, "price_monthly_idr": monthly, "price_yearly_idr": monthly * 10, "is_active": true}
}

// addonID finds the backup add-on for a number of days in the price list.
func (s *session) addonID(days int) int {
	s.t.Helper()
	_, out, text := s.do("GET", "/addons", nil)
	for _, v := range out["data"].([]any) {
		if a := v.(object); a["kind"] == "database_backup" && num(a["amount"]) == days {
			return num(a["id"])
		}
	}
	s.t.Fatalf("no backups for %d days in %s", days, text)
	return 0
}

func TestBuyBackupsLater(t *testing.T) {
	b := newBackupEnv(t)
	b.keep(0)
	var order int
	if err := b.db.QueryRow(`SELECT invoice_id FROM client_databases`).Scan(&order); err != nil {
		t.Fatal(err)
	}
	week := b.client.addonID(7)
	b.admin.want(201, "POST", "/admin/addons", backupSize(30, 15_000))
	month := b.client.addonID(30)

	b.endIn(b.client, b.id, order, 15*dayM)
	term := time.UnixMilli(expiry(b.client, b.id))
	total := int(term.Sub(term.AddDate(0, -1, 0)).Hours()+12) / 24
	p := b.plan()
	first := p["options"].([]any)[0].(object)
	credit := 10_000 - 5_000*15/total
	if num(p["days"]) != 0 || p["blocked"] != "" || num(p["renewal_idr"]) != 128_000 || num(first["days"]) != 7 ||
		num(first["price_idr"]) != 5_000 || num(first["amount_idr"]) != 10_000 || num(first["credit_idr"]) != credit {
		t.Fatalf("unexpected plan %v", p)
	}
	// Extra storage is not for sale here, nor is anything to other clients.
	if got := b.client.want(409, "POST", b.path+"/backups/addon", object{"addon_id": 1}); got["code"] != "addon_unavailable" {
		t.Fatalf("got %v", got)
	}
	b.env.client("sari@example.com").want(404, "POST", b.path+"/backups/addon", object{"addon_id": week})

	open := b.buy(month)
	inv := b.buy(week)
	if again := b.buy(week); again["id"] != inv["id"] {
		t.Fatal("an open purchase must be reused")
	}
	if got := b.client.want(200, "GET", fmt.Sprintf("/invoices/%d", num(open["id"])), nil); got["status"] != "cancelled" {
		t.Fatalf("got %v", got)
	}
	if inv["description"] != "Cadangan database 7 hari" || inv["description_en"] != "Database backups for 7 days" || num(inv["amount_idr"]) != 10_000 {
		t.Fatalf("got %v", inv)
	}
	b.night()
	if len(b.backups()) != 0 {
		t.Fatal("nothing is visible before the payment")
	}
	provisions := b.exec.count("provision@" + appNode)
	b.client.pay(num(inv["id"]))
	if got := b.client.want(200, "GET", b.path+"/backups", nil); num(got["database_days"]) != 7 || len(b.backups()) != 1 || b.exec.count("provision@"+appNode) != provisions {
		t.Fatalf("got %v", got)
	}

	// What was paid above the price comes off the next renewal, once.
	b.endIn(b.client, b.id, order, 6*dayM)
	b.renew()
	bill := b.client.want(200, "GET", fmt.Sprintf("/invoices/%d", num(b.client.renewal(b.id)["invoice_id"])), nil)
	if num(bill["subtotal_idr"]) != 133_000 || num(bill["discount_idr"]) != credit || num(bill["amount_idr"]) != 133_000-credit {
		t.Fatalf("got %v", bill)
	}
	if got := b.plan(); got["blocked"] != "renewal_first" {
		t.Fatalf("got %v", got)
	}
	b.client.pay(num(bill["id"]))
	b.endIn(b.client, b.id, order, 6*dayM)
	b.renew()
	open = b.client.want(200, "GET", fmt.Sprintf("/invoices/%d", num(b.client.renewal(b.id)["invoice_id"])), nil)
	if num(open["discount_idr"]) != 0 || num(open["amount_idr"]) != 133_000 {
		t.Fatalf("got %v", open)
	}

	// Stopping takes the price off, and the add-on runs to the end of its term.
	if got := b.client.want(200, "PUT", b.path+"/backups/addon/renewal", object{"renew": false}); got["ends"] != true || num(got["renewal_idr"]) != 128_000 {
		t.Fatalf("got %v", got)
	}
	last := num(b.client.renewal(b.id)["invoice_id"])
	b.client.pay(last)
	b.night()
	if got := b.plan(); num(got["days"]) != 7 || got["ends_at"] == nil || len(b.backups()) == 0 {
		t.Fatalf("the paid time is not over: %v", got)
	}
	b.sql(`UPDATE client_databases SET backup_ends_at = backup_ends_at - ?`, 7*dayM)
	b.night()
	if got := b.plan(); num(got["days"]) != 0 || got["ends_at"] != nil || len(b.backups()) != 0 {
		t.Fatalf("got %v", got)
	}
	b.client.want(409, "PUT", b.path+"/backups/addon/renewal", object{"renew": true})
}

func TestChooseMoreBackupDays(t *testing.T) {
	b := newBackupEnv(t)
	b.keep(0)
	b.admin.want(201, "POST", "/admin/addons", backupSize(30, 25_000))
	b.client.pay(num(b.buy(b.client.addonID(7))["id"]))
	p := b.plan()
	options := p["options"].([]any)
	if len(options) != 1 || num(options[0].(object)["days"]) != 30 || num(options[0].(object)["credit_idr"]) != 0 {
		t.Fatalf("only more days are offered: %v", p)
	}
	b.client.pay(num(b.buy(b.client.addonID(30))["id"]))
	if p = b.plan(); num(p["days"]) != 30 || num(p["price_idr"]) != 25_000 || num(p["renewal_idr"]) != 128_000+25_000 {
		t.Fatalf("the days replace each other: %v", p)
	}
}

func TestOrderWithBackups(t *testing.T) {
	e := newEnv(t)
	admin, budi := e.admin(), e.client("budi@example.com")
	week := budi.addonID(7)
	order := object{"package_id": 4, "database_package_id": 7, "backup_addon_id": week, "app": backend("api-budi")}
	ids, inv := budi.place(order)
	bill := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	if num(bill["amount_idr"]) != 79_000+49_000+5_000 || !strings.HasSuffix(bill["description"].(string), " + Cadangan database 7 hari") {
		t.Fatalf("got %v", bill)
	}
	budi.pay(inv)
	admin.awaitStatus(ids[0], "active")
	path := fmt.Sprintf("/deployments/%d/backups", ids[0])
	if got := budi.want(200, "GET", path, nil); num(got["database_days"]) != 7 {
		t.Fatalf("got %v", got)
	}
	if got := budi.want(200, "GET", path+"/addon", nil); num(got["renewal_idr"]) != 133_000 || num(got["price_idr"]) != 5_000 {
		t.Fatalf("got %v", got)
	}

	// Later, together with the database, and with its own term.
	ids, inv = budi.place(object{"package_id": 4, "app": backend("api-dua")})
	budi.pay(inv)
	admin.awaitStatus(ids[0], "active")
	added := budi.want(201, "POST", fmt.Sprintf("/deployments/%d/database", ids[0]), object{"package_id": 7, "billing_cycle": "yearly", "backup_addon_id": week})
	if num(added["amount_idr"]) != 490_000+50_000 {
		t.Fatalf("got %v", added)
	}
	budi.pay(num(added["id"]))
	if got := budi.want(200, "GET", fmt.Sprintf("/deployments/%d/backups/addon", ids[0]), nil); num(got["days"]) != 7 || got["billing_cycle"] != "yearly" || num(got["renewal_idr"]) != 540_000 {
		t.Fatalf("got %v", got)
	}

	order["billing_cycle"] = "monthly"
	order["app"] = backend("api-tiga")
	order["backup_addon_id"] = 1 // storage
	budi.want(409, "POST", "/orders", order)
	delete(order, "database_package_id")
	order["backup_addon_id"] = week
	budi.want(422, "POST", "/orders", order)
}
