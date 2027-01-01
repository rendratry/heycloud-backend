package registrar

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

type values = map[string]any

// fakeRNA answers like the examples in RNA.id's documentation.
type fakeRNA struct {
	t         *testing.T
	domains   []values
	customers []values
	contacts  []values
	records   []values
	available any
	// broken makes the next registration work without an answer.
	broken bool
	calls  []string
}

func (f *fakeRNA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if id, key, _ := r.BasicAuth(); id != "77" || key != "secret" {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"success":false,"message":"Unauthenticated."}`)
		return
	}
	if r.Method == http.MethodDelete {
		// Go does not read the form of a DELETE.
		r.Method = http.MethodPost
		defer func() { r.Method = http.MethodDelete }()
		r.ParseForm() //nolint:errcheck // a test
		r.Method = http.MethodDelete
	} else {
		r.ParseForm() //nolint:errcheck // a test
	}
	reply := func(v values) { json.NewEncoder(w).Encode(v) } //nolint:errcheck // a test
	page := func(all []values) {
		// One row per page, to see that every page is read.
		n := 0
		fmt.Sscan(r.Form.Get("page"), &n) //nolint:errcheck // a test
		rows := []values{}
		if n <= len(all) {
			rows = all[n-1 : n]
		}
		reply(values{"data": rows, "meta": values{"current_page": n, "last_page": max(1, len(all))}})
	}
	form := values{}
	for k := range r.PostForm {
		form[k] = r.PostForm.Get(k)
	}
	if r.Method != http.MethodGet {
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /account/balance":
		reply(values{"success": true, "data": values{"currency": "IDR", "balance": "300000.00"}})
	case "GET /domains/availability":
		reply(values{"success": true, "data": f.available, "message": "Success"})
	case "GET /domains":
		page(f.domains)
	case "GET /customers":
		page(f.customers)
	case "GET /customers/9/contacts":
		page(f.contacts)
	case "POST /customers":
		if len(r.PostForm.Get("password")) < 9 || r.PostForm.Get("password") != r.PostForm.Get("password_confirmation") {
			f.t.Error("bad password")
		}
		form["id"] = 9
		f.customers = append(f.customers, form)
		reply(values{"success": true, "data": form})
	case "POST /customers/9/contacts":
		form["id"] = 531
		f.contacts = append(f.contacts, form)
		reply(values{"success": true, "data": form})
	case "POST /domains":
		if form["customer_id"] != "9" || form["period"] != "1" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			reply(values{"success": false, "message": "The given data was invalid", "errors": values{"customer_id": []string{"The customer id is not exist."}}})
			return
		}
		f.domains = append(f.domains, values{"id": 269, "name": form["name"], "status": 1, "expired_at": "2027-04-13", "contact": form["registrant_contact_id"]})
		if f.broken {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		reply(values{"success": true, "data": values{"id": 269}})
	case "POST /domains/269/renew":
		if form["current_date"] != "2027-04-13" {
			f.t.Errorf("renewed from %v", form["current_date"])
		}
		reply(values{"success": true, "data": values{"id": 269}})
	case "GET /domains/269/dns":
		reply(values{"success": true, "data": f.records})
	case "POST /domains/269/dns":
		for i := range 2 {
			f.records = append(f.records, values{"name": form[fmt.Sprintf("records[%d][name]", i)], "type": form[fmt.Sprintf("records[%d][type]", i)], "content": form[fmt.Sprintf("records[%d][content]", i)]})
		}
		reply(values{"success": true, "data": ""})
	case "PUT /domains/269/dns":
		f.records = append(f.records, form)
		reply(values{"success": true, "data": ""})
	case "DELETE /domains/269/dns/record":
		kept := []values{}
		for _, have := range f.records {
			host := strings.TrimSuffix(strings.TrimSuffix(have["name"].(string), "tokobudi.com."), ".")
			if host == "" {
				host = "@"
			}
			if host != form["name"] || have["type"] != form["type"] || have["content"] != form["content"] {
				kept = append(kept, have)
			}
		}
		f.records = kept
		reply(values{"success": true, "data": ""})
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, r.URL)
	}
}

func fake(t *testing.T) (*fakeRNA, *RNA) {
	f := &fakeRNA{t: t, available: values{"name": "tokobudi.com", "available": 1, "message": "available", "is_premium_name": false}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client := NewRNA("77", "secret")
	client.BaseURL = server.URL
	return f, client
}

var budi = domain.Registrant{Name: "Budi Santoso", Email: "budi@example.com", Phone: "6281234567890", Address: "Jl. Melati 5", City: "Bandung", Province: "Jawa Barat", PostalCode: "40115"}

func TestRNAAvailability(t *testing.T) {
	f, c := fake(t)
	for _, tc := range []struct {
		answer any
		want   bool
	}{
		{values{"name": "tokobudi.com", "available": 1, "is_premium_name": false}, true},
		{[]values{{"name": "other.com", "available": 1}, {"name": "tokobudi.com", "available": true}}, true},
		{values{"name": "tokobudi.com", "available": 0}, false},
		{values{"name": "tokobudi.com", "available": 1, "is_premium_name": true, "premium_registration_price": 14510000}, false},
		{values{"name": "tokobudi.com", "available": 1, "is_limited_char": true}, false},
	} {
		f.available = tc.answer
		if got, err := c.Available(t.Context(), "tokobudi.com"); err != nil || got != tc.want {
			t.Errorf("%v: got %v, %v", tc.answer, got, err)
		}
	}
	f.available = []values{}
	if _, err := c.Available(t.Context(), "tokobudi.com"); err == nil {
		t.Error("an empty answer must not count as an answer")
	}
	if got, err := c.Balance(t.Context()); err != nil || got != "IDR 300000.00" {
		t.Errorf("balance %q, %v", got, err)
	}
	c.key = "wrong"
	if _, err := c.Available(t.Context(), "tokobudi.com"); err == nil || !strings.Contains(err.Error(), "RNA_API_KEY") {
		t.Errorf("got %v", err)
	}
}

func TestRNARegister(t *testing.T) {
	f, c := fake(t)
	f.domains = []values{{"id": 1, "name": "mytokobudi.com", "status": 1, "expired_at": "2027-01-01"}, {"id": 2, "name": "tokobudi.com", "status": 4, "expired_at": "2025-01-01"}}
	if _, err := c.Find(t.Context(), "tokobudi.com"); !errors.Is(err, ErrNotOurs) {
		t.Fatalf("got %v", err)
	}
	if err := c.Register(t.Context(), "tokobudi.com", budi); err != nil {
		t.Fatal(err)
	}
	r, err := c.Find(t.Context(), "tokobudi.com")
	if err != nil || r.Reference != "269" || !r.ExpiresAt.Equal(time.Date(2027, 4, 13, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v, %v", r, err)
	}
	if err := c.Renew(t.Context(), "tokobudi.com", r); err != nil {
		t.Fatal(err)
	}
	// The same owner is not entered twice, and other details get one contact.
	moved := budi
	moved.City = "Jakarta"
	for _, owner := range []domain.Registrant{budi, moved, moved} {
		if err := c.Register(t.Context(), "tokobudi.com", owner); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.customers) != 1 || len(f.contacts) != 1 || f.domains[len(f.domains)-1]["contact"] != "531" {
		t.Errorf("%d customers, %d contacts, %v", len(f.customers), len(f.contacts), f.domains)
	}
	// A pending or rejected registration is neither ours nor free to repeat.
	for _, status := range []int{0, 8} {
		f.domains = []values{{"id": 3, "name": "tokobudi.com", "status": status, "status_label": "x"}}
		if _, err := c.Find(t.Context(), "tokobudi.com"); err == nil || errors.Is(err, ErrNotOurs) {
			t.Errorf("status %d: got %v", status, err)
		}
	}
}

func TestRNATaken(t *testing.T) {
	f, c := fake(t)
	f.broken = true
	if err := c.Register(t.Context(), "tokobudi.com", budi); err == nil {
		t.Fatal("no answer must be an error")
	}
	// Our own registration may be why the name is gone.
	f.available = values{"name": "tokobudi.com", "available": 0}
	if err := c.Register(t.Context(), "tokobudi.com", budi); err == nil || errors.Is(err, ErrTaken) {
		t.Errorf("got %v", err)
	}
	f.available = values{"name": "lain.com", "available": 0}
	if err := c.Register(t.Context(), "lain.com", budi); !errors.Is(err, ErrTaken) {
		t.Errorf("got %v", err)
	}
}

func TestRNARecords(t *testing.T) {
	f, c := fake(t)
	current := Registration{Reference: "269"}
	set := func(hosts map[string]string, remove ...string) string {
		t.Helper()
		f.calls = nil
		if err := c.SetRecords(t.Context(), "tokobudi.com", current, hosts, remove); err != nil {
			t.Fatal(err)
		}
		return strings.Join(f.calls, ", ")
	}
	// A new domain has no zone yet.
	if got := set(map[string]string{"@": "1.1.1.1", "www": "1.1.1.1"}); got != "POST /domains/269/dns" {
		t.Errorf("calls: %s", got)
	}
	// Afterwards the API returns full names.
	f.records = []values{
		{"name": "tokobudi.com.", "type": "A", "content": "1.1.1.1"},
		{"name": "www.tokobudi.com.", "type": "CNAME", "content": "tokobudi.com."},
		{"name": "tokobudi.com.", "type": "MX", "content": "1 mail.example.com."},
		{"name": "blog.tokobudi.com.", "type": "A", "content": "9.9.9.9"},
		{"name": "old.tokobudi.com.", "type": "A", "content": "1.1.1.1"},
	}
	set(map[string]string{"@": "2.2.2.2", "www": "2.2.2.2"}, "old")
	got := map[string]bool{}
	for _, r := range f.records {
		got[fmt.Sprint(r["name"], " ", r["type"], " ", r["content"])] = true
	}
	for _, want := range []string{"@ A 2.2.2.2", "www A 2.2.2.2", "tokobudi.com. MX 1 mail.example.com.", "blog.tokobudi.com. A 9.9.9.9"} {
		if !got[want] {
			t.Errorf("%q is missing in %v", want, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("unexpected records %v", got)
	}
	f.records = []values{{"name": "tokobudi.com.", "type": "A", "content": "2.2.2.2"}}
	if calls := set(map[string]string{"@": "2.2.2.2"}); calls != "" {
		t.Errorf("nothing to change, but called %s", calls)
	}
}
