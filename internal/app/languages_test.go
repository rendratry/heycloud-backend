package app

import (
	"fmt"
	"io"
	"testing"

	"strings"
)

func TestLanguage(t *testing.T) {
	e, box := newMailEnv(t)
	budi := e.client("budi@example.com")
	if me := budi.want(200, "GET", "/auth/me", nil); me["language"] != "id" {
		t.Fatalf("unexpected %v", me)
	}
	budi.want(422, "PUT", "/auth/me/language", object{"language": "fr"})
	e.anonymous().want(401, "PUT", "/auth/me/language", object{"language": "en"})
	budi.want(204, "PUT", "/auth/me/language", object{"language": "en"})
	if me := budi.want(200, "GET", "/auth/me", nil); me["language"] != "en" {
		t.Fatalf("unexpected %v", me)
	}

	_, inv := budi.order("tokobudi")
	placed := e.one(box, "is waiting for payment")
	if facts := fmt.Sprint(placed.Facts); placed.Language != "en" || !strings.Contains(facts, "Small Landing Page") || !strings.Contains(facts, "Rp\u00a049,000") {
		t.Errorf("unexpected email %+v", placed)
	}
	budi.pay(inv)
	e.one(box, "Payment received for HC-")
	if got := budi.want(200, "GET", fmt.Sprintf("/invoices/%d", inv), nil); got["description"] != "Landing Page Kecil" || got["description_en"] != "Small Landing Page" {
		t.Errorf("unexpected invoice %v", got)
	}
	res, err := budi.http.Get(fmt.Sprintf("%s/api/v1/invoices/%d/pdf", budi.url, inv))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, _ := io.ReadAll(res.Body); res.StatusCode != 200 || !strings.Contains(string(body), "/Lang (en-GB)") {
		t.Errorf("want an English PDF, got %d", res.StatusCode)
	}

	// Someone who registers on an English page gets English emails at once.
	sari := e.anonymous()
	if u := sari.want(201, "POST", "/auth/register", object{"name": "Sari", "email": "sari@example.com", "phone": "081234567891", "password": "rahasia-123", "language": "en"}); u["language"] != "en" {
		t.Errorf("unexpected %v", u)
	}
}
