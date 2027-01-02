package app

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/internal/payment"
)

func TestManualPayments(t *testing.T) {
	e := newEnvWith(t, func(a *App) { a.Billing.Gateway = payment.Manual{} })
	admin, budi := e.admin(), e.client("budi@example.com")
	if got := e.anonymous().want(200, "GET", "/payment-options", nil); got["online"] != false {
		t.Fatalf("unexpected options %v", got)
	}
	ids, order := budi.place(object{"package_id": 4, "app": backend("api-budi")})
	path := fmt.Sprintf("/invoices/%d", order)
	inv := budi.want(200, "POST", path+"/pay", nil)
	if !strings.Contains(inv["payment_url"].(string), "/dashboard/billing?manual_payment=1&invoice=HC-") || inv["payment_provider"] != "manual" {
		t.Fatalf("unexpected invoice %v", inv)
	}
	// The link must not stay once there is a gateway.
	if got := budi.want(200, "GET", path, nil); got["payment_url"] != nil || got["status"] != "unpaid" {
		t.Fatalf("unexpected invoice %v", got)
	}
	// Nobody but staff can confirm it.
	number := inv["invoice_number"].(string)
	if err := e.app.Billing.HandleNotification(t.Context(), "1", number); err == nil {
		t.Fatal("a notification must not count while there is no gateway")
	}
	budi.want(403, "POST", "/admin"+path+"/mark-paid", object{"note": "transfer"})
	admin.want(200, "POST", "/admin"+path+"/mark-paid", object{"note": "transfer"})
	admin.awaitStatus(ids[0], "active")

	// The same invoice page goes to the gateway once there is one.
	_, order = budi.place(object{"package_id": 4, "app": backend("api-kedua")})
	budi.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", order), nil)
	e.app.Billing.Gateway = &payment.MockGateway{WebURL: "http://localhost:3000"}
	if got := budi.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", order), nil); !strings.Contains(got["payment_url"].(string), "mock_payment=1") {
		t.Fatalf("unexpected invoice %v", got)
	}
	if got := e.anonymous().want(200, "GET", "/payment-options", nil); got["online"] != true {
		t.Fatalf("unexpected options %v", got)
	}
}
