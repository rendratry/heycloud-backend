package app

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func voucher(code string, extra object) object {
	o := object{"code": code, "discount_type": "percent", "discount_value": 10, "is_active": true}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func withVoucher(subdomain, code string) object {
	return object{"package_id": 1, "billing_cycle": "monthly", "voucher_code": code, "site": site(subdomain, 1)}
}

func TestVoucherOrder(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	v := admin.want(201, "POST", "/admin/vouchers", voucher(" hemat10 ", object{"max_uses": 2, "max_uses_per_user": 1}))
	path := fmt.Sprintf("/admin/vouchers/%d", num(v["id"]))
	if v["code"] != "HEMAT10" || v["status"] != "active" || num(v["uses"]) != 0 {
		t.Fatalf("unexpected voucher %v", v)
	}

	quote := budi.want(200, "POST", "/vouchers/check", object{"code": "hemat10", "package_id": 4, "database_package_id": 7, "billing_cycle": "monthly"})
	if num(quote["subtotal_idr"]) != 128_000 || num(quote["discount_idr"]) != 12_800 || num(quote["amount_idr"]) != 115_200 {
		t.Fatalf("unexpected quote %v", quote)
	}

	_, inv := budi.place(withVoucher("tokobudi", "Hemat10"))
	invoice := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	if num(invoice["subtotal_idr"]) != 49_000 || num(invoice["discount_idr"]) != 4_900 || num(invoice["amount_idr"]) != 44_100 || invoice["voucher_code"] != "HEMAT10" {
		t.Fatalf("unexpected invoice %v", invoice)
	}
	if got := budi.want(409, "POST", "/orders", withVoucher("tokobudi2", "HEMAT10")); got["code"] != "voucher_already_used" {
		t.Fatalf("unexpected error %v", got)
	}
	// A refused voucher leaves no order behind.
	if got := budi.want(200, "GET", "/subdomains/check?name=tokobudi2", nil); got["available"] != true {
		t.Fatalf("the refused order kept its address: %v", got)
	}

	// Cancelling gives the use back.
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", inv), nil)
	_, inv = budi.place(withVoucher("tokobudi", "HEMAT10"))
	budi.pay(inv)
	sari.place(withVoucher("tokosari", "HEMAT10"))
	if got := e.client("tono@example.com").want(409, "POST", "/orders", withVoucher("tokotono", "HEMAT10")); got["code"] != "voucher_used_up" {
		t.Fatalf("unexpected error %v", got)
	}
	v = admin.want(200, "GET", path, nil)
	if v["status"] != "used_up" || num(v["uses"]) != 2 || num(v["paid_uses"]) != 1 || num(v["discount_idr"]) != 4_900 {
		t.Fatalf("unexpected usage %v", v)
	}
	if n := num(admin.want(200, "GET", "/admin/overview", nil)["paid_revenue_idr"]); n != 44_100 {
		t.Fatalf("got revenue %d", n)
	}
	if _, list, _ := admin.do("GET", fmt.Sprintf("/admin/invoices?voucher_id=%d", num(v["id"])), nil); len(list["data"].([]any)) != 3 {
		t.Fatalf("unexpected orders %v", list)
	}

	// Changes leave placed orders alone, and used vouchers stay.
	admin.want(200, "PUT", path, voucher("HEMAT50", object{"discount_value": 50}))
	if got := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil); num(got["amount_idr"]) != 44_100 || got["voucher_code"] != "HEMAT10" {
		t.Fatalf("unexpected invoice %v", got)
	}
	if got := admin.want(409, "DELETE", path, nil); got["code"] != "voucher_in_use" {
		t.Fatalf("unexpected error %v", got)
	}
}

func TestFreeOrderSkipsPayment(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	admin.want(201, "POST", "/admin/vouchers", voucher("GRATIS", object{"discount_value": 100}))
	order := client.want(201, "POST", "/orders", withVoucher("tokobudi", "GRATIS"))
	invoice := order["invoice"].(object)
	if invoice["status"] != "paid" || invoice["payment_provider"] != "voucher" || num(invoice["amount_idr"]) != 0 {
		t.Fatalf("unexpected invoice %v", invoice)
	}
	admin.awaitStatus(num(order["deployments"].([]any)[0].(object)["id"]), "active")

	ids, inv := client.place(object{"package_id": 4, "app": backend("api-budi")})
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	got := client.want(201, "POST", fmt.Sprintf("/deployments/%d/database", ids[0]), object{"package_id": 7, "billing_cycle": "monthly", "voucher_code": "GRATIS"})
	if got["status"] != "paid" {
		t.Fatalf("unexpected invoice %v", got)
	}
	admin.awaitDatabase(ids[0], "active")
}

// The last use must go to exactly one of many simultaneous orders.
func TestVoucherLimitHoldsUnderLoad(t *testing.T) {
	e := newEnv(t)
	e.admin().want(201, "POST", "/admin/vouchers", voucher("REBUTAN", object{"max_uses": 2}))
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		client := e.client(fmt.Sprintf("klien%d@example.com", i))
		wg.Go(func() {
			status, body, text := client.do("POST", "/orders", withVoucher(fmt.Sprintf("toko-%d", i), "REBUTAN"))
			if status == 201 {
				won.Add(1)
			} else if status != 409 || body["error"].(object)["code"] != "voucher_used_up" {
				t.Errorf("got %d: %s", status, text)
			}
		})
	}
	wg.Wait()
	if won.Load() != 2 {
		t.Fatalf("%d orders got the voucher, want 2", won.Load())
	}
}

func TestVoucherAdmin(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	client.want(403, "GET", "/admin/vouchers", nil)
	e.anonymous().want(401, "POST", "/vouchers/check", object{})
	now := time.Now().UnixMilli()
	for _, c := range []struct {
		code string
		body object
	}{
		{"invalid_voucher_code", voucher("A B C", nil)},
		{"invalid_discount", voucher("AAA", object{"discount_value": 101})},
		{"invalid_discount", voucher("AAA", object{"discount_type": "fixed", "max_discount_idr": 5})},
		{"invalid_period", voucher("AAA", object{"starts_at": now, "ends_at": now})},
		{"validation_failed", voucher("AAA", object{"products": []string{"hosting"}})},
	} {
		if got := admin.want(422, "POST", "/admin/vouchers", c.body); got["code"] != c.code {
			t.Errorf("got %v, want %s", got["code"], c.code)
		}
	}
	for code, extra := range map[string]object{
		"AKTIF": {"note": "Promo Lebaran", "products": []string{"bundle"}, "billing_cycle": "yearly"}, "NANTI": {"starts_at": now + 1e6}, "LEWAT": {"ends_at": now - 1e6}, "MATI": {"is_active": false},
	} {
		admin.want(201, "POST", "/admin/vouchers", voucher(code, extra))
	}
	if got := admin.want(409, "POST", "/admin/vouchers", voucher("aktif", nil)); got["code"] != "voucher_code_taken" {
		t.Fatalf("unexpected error %v", got)
	}
	for query, want := range map[string]string{"status=active": "AKTIF", "status=scheduled": "NANTI", "status=expired": "LEWAT", "status=inactive": "MATI", "q=lebaran": "AKTIF"} {
		_, got, text := admin.do("GET", "/admin/vouchers?"+query, nil)
		list := got["data"].([]any)
		if query == "status=active" {
			list = list[:len(list)-1] // The voucher for new clients comes with the migrations.
		}
		if len(list) != 1 || list[0].(object)["code"] != want {
			t.Errorf("%s: %s", query, text)
		}
	}
	for code, want := range map[string]string{"AKTIF": "voucher_not_applicable", "NANTI": "voucher_invalid", "MATI": "voucher_invalid", "TIDAKADA": "voucher_invalid", "LEWAT": "voucher_expired"} {
		if got := client.want(409, "POST", "/vouchers/check", object{"code": code, "package_id": 1, "billing_cycle": "monthly"}); got["code"] != want {
			t.Errorf("%s: got %v, want %s", code, got["code"], want)
		}
	}
	_, list, _ := admin.do("GET", "/admin/vouchers?status=inactive", nil)
	path := fmt.Sprintf("/admin/vouchers/%d", num(list["data"].([]any)[0].(object)["id"]))
	admin.want(204, "DELETE", path, nil)
	admin.want(404, "PUT", path, voucher("MATI", nil))
}

func TestPaymentHistoryAndInvoicePDF(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	admin.want(201, "POST", "/admin/vouchers", voucher("GRATIS", object{"discount_value": 100}))
	_, first := budi.order("toko-satu")
	_, second := budi.order("toko-dua")
	_, open := budi.order("toko-tiga")
	budi.pay(second)
	time.Sleep(2 * time.Millisecond)
	budi.pay(first)
	time.Sleep(2 * time.Millisecond)
	_, free := budi.place(withVoucher("toko-empat", "GRATIS"))
	_, theirs := sari.order("toko-sari")
	sari.pay(theirs)

	status, list, text := budi.do("GET", "/invoices?status=paid&sort=paid_at", nil)
	if status != 200 {
		t.Fatal(text)
	}
	var got []int
	for _, row := range list["data"].([]any) {
		got = append(got, num(row.(object)["id"]))
	}
	if !slices.Equal(got, []int{free, first, second}) {
		t.Errorf("got payments %v, want %v", got, []int{free, first, second})
	}
	budi.want(422, "GET", "/invoices?sort=name", nil)

	for _, id := range []int{first, open, free} {
		number := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", id), nil)["invoice_number"].(string)
		res, err := budi.http.Get(fmt.Sprintf("%s/api/v1/invoices/%d/pdf", budi.url, id))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(body, []byte("%PDF-")) ||
			res.Header.Get("Content-Disposition") != `attachment; filename="Invoice-`+number+`.pdf"` {
			t.Errorf("invoice %d: got %d %v", id, res.StatusCode, res.Header)
		}
	}
	sari.want(404, "GET", fmt.Sprintf("/invoices/%d/pdf", first), nil)
	e.anonymous().want(401, "GET", fmt.Sprintf("/invoices/%d/pdf", first), nil)
}
