package app

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newcomer is a client with a phone number of their own.
func (e *env) newcomer(name string) *session {
	s := e.anonymous()
	s.want(201, "POST", "/auth/register", object{"name": name, "email": name + "@example.com", "phone": fmt.Sprintf("0812%08d", phones.Add(1)), "password": "rahasia-123"})
	e.verify(name + "@example.com")
	return s
}

func (e *env) verify(email string) {
	e.t.Helper()
	e.backdate(`UPDATE users SET email_verified_at = 1 WHERE email = ?`, email)
}

var phones atomic.Int32

// claimUntil is 0 when there is no offer.
func (s *session) claimUntil() int64 {
	s.t.Helper()
	status, got, text := s.do("GET", "/vouchers/welcome", nil)
	if status != 200 {
		s.t.Fatal(text)
	}
	offer, found := got["data"].(object)
	if !found {
		return 0
	}
	if offer["code"] != "GRATIS1BULAN" {
		s.t.Fatalf("unexpected offer %v", offer)
	}
	return int64(offer["claim_until"].(float64))
}

func free(order object) object {
	order["voucher_code"], order["billing_cycle"] = "GRATIS1BULAN", "monthly"
	return order
}

func TestFirstMonthFree(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	if n := admin.claimUntil(); n != 0 {
		t.Fatal("staff got the offer")
	}
	for name, order := range map[string]object{
		"landing":  {"package_id": 1, "site": site("toko-landing", 1)},
		"backend":  {"package_id": 4, "app": backend("api-backend")},
		"database": alone("data-database", "postgresql"),
	} {
		client := e.newcomer(name)
		if left := time.UnixMilli(client.claimUntil()).Sub(time.Now()); left < 14*24*time.Hour-time.Minute || left > 14*24*time.Hour {
			t.Fatalf("%s: %v left to claim", name, left)
		}
		got := client.want(201, "POST", "/orders", free(order))
		invoice, id := got["invoice"].(object), num(got["deployments"].([]any)[0].(object)["id"])
		if invoice["status"] != "paid" || num(invoice["amount_idr"]) != 0 {
			t.Fatalf("%s: unexpected invoice %v", name, invoice)
		}
		admin.awaitStatus(id, "active")
		if client.claimUntil() != 0 {
			t.Errorf("%s: the offer is still there", name)
		}
		if got := client.want(409, "POST", "/orders", free(object{"package_id": 1, "site": site("lagi-"+name, 1)})); got["code"] != "voucher_already_used" {
			t.Errorf("%s: %v", name, got)
		}
		if name != "landing" {
			continue
		}
		// The next month costs the normal price.
		e.endIn(client, id, num(invoice["id"]), 5*dayM)
		e.renew()
		_, list, text := client.do("GET", "/invoices?status=unpaid", nil)
		if bills := list["data"].([]any); len(bills) != 1 || num(bills[0].(object)["amount_idr"]) != 49_000 {
			t.Errorf("unexpected renewal %s", text)
		}
	}

	tono := e.newcomer("tono")
	check := func(want string, extra object) {
		t.Helper()
		body := object{"code": "GRATIS1BULAN", "billing_cycle": "monthly"}
		for k, v := range extra {
			body[k] = v
		}
		if got := tono.want(409, "POST", "/vouchers/check", body); got["code"] != want {
			t.Errorf("%v: got %v, want %s", extra, got, want)
		}
	}
	check("voucher_smallest_only", object{"package_id": 5})
	check("voucher_not_applicable", object{"package_id": 10})
	check("voucher_not_applicable", object{"package_id": 1, "billing_cycle": "yearly"})
	quote := tono.want(200, "POST", "/vouchers/check", object{"code": "GRATIS1BULAN", "package_id": 4, "database_package_id": 7, "billing_cycle": "monthly"})
	if num(quote["discount_idr"]) != 79_000 || num(quote["amount_idr"]) != 49_000 {
		t.Errorf("unexpected quote %v", quote)
	}
	// The cheapest size on sale counts.
	e.backdate(`UPDATE packages SET is_active = FALSE WHERE id = 4`)
	tono.want(200, "POST", "/vouchers/check", object{"code": "GRATIS1BULAN", "package_id": 5, "billing_cycle": "monthly"})

	e.backdate(`UPDATE users SET created_at = created_at - ? WHERE email = 'tono@example.com'`, 14*dayM-60_000)
	if tono.claimUntil() == 0 {
		t.Error("the offer ended within 14 days")
	}
	e.backdate(`UPDATE users SET created_at = created_at - 60001 WHERE email = 'tono@example.com'`)
	if tono.claimUntil() != 0 {
		t.Error("the offer outlived 14 days")
	}
	check("voucher_new_users_only", object{"package_id": 1})
}

// A second account of the same person gets no second free month.
func TestFirstMonthFreeOncePerPerson(t *testing.T) {
	e := newEnv(t)
	order := func(s *session, name string) object {
		status, body, text := s.do("POST", "/orders", free(object{"package_id": 1, "site": site(name, 1)}))
		if status == 201 {
			return nil
		}
		if status != 409 {
			t.Fatal(text)
		}
		return body["error"].(object)
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 4 { // e.client always has the same phone number.
		s := e.client(fmt.Sprintf("akun%d@example.com", i))
		e.verify(fmt.Sprintf("akun%d@example.com", i))
		wg.Go(func() {
			if order(s, fmt.Sprintf("toko-%d", i)) == nil {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d accounts with one phone number got the month", won.Load())
	}

	// The email address on the invoice outlives the account.
	sari := e.newcomer("sari")
	if refused := order(sari, "toko-sari"); refused != nil {
		t.Fatal(refused)
	}
	e.backdate(`UPDATE users SET email = 'deleted@example.com', phone = '', deleted_at = 1 WHERE email = 'sari@example.com'`)
	again := e.newcomer("sari")
	if again.claimUntil() != 0 {
		t.Error("a deleted account gave a second offer")
	}
	if refused := order(again, "toko-sari2"); refused == nil || refused["code"] != "voucher_already_used" {
		t.Errorf("got %v", refused)
	}

	// Superadmins can stop the offer.
	budi, admin := e.newcomer("budi"), e.admin()
	_, list, _ := admin.do("GET", "/admin/vouchers?q=GRATIS1BULAN", nil)
	v := list["data"].([]any)[0].(object)
	if num(v["new_user_days"]) != 14 || v["smallest_only"] != true || num(v["uses"]) != 2 {
		t.Fatalf("unexpected voucher %v", v)
	}
	if budi.claimUntil() == 0 {
		t.Fatal("no offer")
	}
	path := fmt.Sprintf("/admin/vouchers/%d", num(v["id"]))
	admin.want(200, "PUT", path, voucher("GRATIS1BULAN", object{"new_user_days": 7, "max_uses": 2}))
	if budi.claimUntil() != 0 {
		t.Error("a used up voucher is offered")
	}
	admin.want(200, "PUT", path, voucher("GRATIS1BULAN", object{"new_user_days": 7, "is_active": false}))
	if budi.claimUntil() != 0 {
		t.Error("a stopped voucher is offered")
	}
}

func TestFirstMonthFreeNeedsConfirmedEmail(t *testing.T) {
	e, box := newMailEnv(t)
	budi := e.client("budi@example.com")
	confirmed := func(s *session) bool {
		t.Helper()
		return s.want(200, "GET", "/vouchers/welcome", nil)["email_verified"].(bool)
	}
	order := free(object{"package_id": 1, "site": site("toko-budi", 1)})
	if confirmed(budi) {
		t.Fatal("a new address counts as confirmed")
	}
	if got := budi.want(409, "POST", "/orders", order); got["code"] != "voucher_needs_email" {
		t.Fatalf("got %v", got)
	}
	if got := budi.want(409, "POST", "/vouchers/check", object{"code": "GRATIS1BULAN", "package_id": 1, "billing_cycle": "monthly"}); got["code"] != "voucher_needs_email" {
		t.Fatalf("got %v", got)
	}

	e.anonymous().want(401, "POST", "/account/email/verification", nil)
	budi.want(204, "POST", "/account/email/verification", nil)
	link := e.one(box, "Konfirmasi alamat email")
	_, token, found := strings.Cut(link.Button.URL, "/verify-email#token=")
	if !found || link.to != "budi@example.com" {
		t.Fatalf("unexpected email to %s: %v", link.to, link.Button)
	}
	e.anonymous().want(401, "POST", "/auth/email/verify", object{"token": token + "x"})
	// A link for one purpose does not work for the other.
	e.anonymous().want(401, "POST", "/auth/email/confirm", object{"token": token})
	e.anonymous().want(204, "POST", "/auth/email/verify", object{"token": token})
	e.anonymous().want(204, "POST", "/auth/email/verify", object{"token": token})
	if !confirmed(budi) {
		t.Fatal("the address is not confirmed")
	}
	if got := budi.want(409, "POST", "/account/email/verification", nil); got["code"] != "email_already_verified" {
		t.Fatalf("got %v", got)
	}
	if got := budi.want(201, "POST", "/orders", order); got["invoice"].(object)["status"] != "paid" {
		t.Fatalf("got %v", got)
	}

	// The link is for one address.
	sari := e.client("sari@example.com")
	e.backdate(`UPDATE users SET phone = '62899' WHERE email = 'sari@example.com'`)
	sari.want(204, "POST", "/account/email/verification", nil)
	_, token, _ = strings.Cut(e.mails(box, "Konfirmasi alamat email")[1].Button.URL, "#token=")
	e.backdate(`UPDATE users SET email = 'lain@example.com' WHERE email = 'sari@example.com'`)
	e.anonymous().want(401, "POST", "/auth/email/verify", object{"token": token})
	if confirmed(sari) {
		t.Fatal("an old link confirmed another address")
	}

	// A password reset proves the address too.
	e.anonymous().want(204, "POST", "/auth/password/forgot", object{"email": "lain@example.com"})
	_, token, _ = strings.Cut(e.one(box, "sandi").Button.URL, "#token=")
	e.anonymous().want(204, "POST", "/auth/password/reset", object{"token": token, "password": "rahasia-456"})
	if s := e.signIn("lain@example.com", "rahasia-456"); !confirmed(s) {
		t.Error("the reset did not confirm the address")
	}

	// So does Google, which only gives confirmed addresses.
	g, rara := withGoogle(e), e.anonymous()
	rara.google(g, "g-1", "rara@gmail.com")
	rara.want(201, "POST", "/auth/google/register", object{"name": "Rara", "phone": "081211112222"})
	if !confirmed(rara) {
		t.Error("Google did not confirm the address")
	}
}

// The price list only advertises the free month while it can still be claimed.
func TestPublicOffer(t *testing.T) {
	e := newEnv(t)
	offered := func() bool {
		t.Helper()
		status, got, text := e.anonymous().do("GET", "/vouchers/offer", nil)
		if status != 200 {
			t.Fatal(text)
		}
		offer, found := got["data"].(object)
		if found && (offer["new_user_days"].(float64) != 14 || offer["smallest_only"] != true || offer["code"] != "GRATIS1BULAN") {
			t.Fatalf("unexpected offer %v", offer)
		}
		return found
	}
	if !offered() {
		t.Fatal("no offer")
	}
	e.backdate(`UPDATE vouchers SET max_uses = 1 WHERE code = 'GRATIS1BULAN'`)
	if !offered() {
		t.Fatal("unused, but not offered")
	}
	e.newcomer("first").want(201, "POST", "/orders", free(object{"package_id": 1, "site": site("toko-first", 1)}))
	if offered() {
		t.Fatal("offered although used up")
	}
	e.backdate(`UPDATE vouchers SET max_uses = NULL, is_active = FALSE WHERE code = 'GRATIS1BULAN'`)
	if offered() {
		t.Fatal("offered although stopped")
	}
}
