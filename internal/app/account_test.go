package app

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/service"
)

const oldPassword = "rahasia-123"

// signIn opens another session of the same client.
func (e *env) signIn(email, password string) *session {
	s := e.anonymous()
	s.want(200, "POST", "/auth/login", object{"email": email, "password": password})
	return s
}

// copySession is a second browser with the same cookie.
func (s *session) copySession() *session {
	at, _ := url.Parse(s.url)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(at, s.http.Jar.Cookies(at))
	return &session{s.env, &http.Client{Jar: jar}}
}

func (s *session) sendRaw(method, path, kind string, body []byte) (int, http.Header, []byte) {
	s.t.Helper()
	req, _ := http.NewRequest(method, s.url+"/api/v1"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", kind)
	res, err := s.http.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, out
}

func tokenIn(link string) string {
	_, token, _ := strings.Cut(link, "#token=")
	return token
}

func TestAccountProfileAndAvatar(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	admin.want(403, "GET", "/account", nil)
	e.anonymous().want(401, "GET", "/account", nil)

	id, inv := client.order("tokobudi")
	client.pay(inv)
	admin.awaitStatus(id, "active")
	client.want(422, "PUT", "/account/profile", object{"name": "  a ", "phone": "081234567890"})
	client.want(422, "PUT", "/account/profile", object{"name": "Budi", "phone": "021 555"})
	got := client.want(200, "PUT", "/account/profile", object{"name": " Budi Santoso ", "phone": "0899 8877 6655"})["user"].(object)
	if got["name"] != "Budi Santoso" || got["phone"] != "6289988776655" {
		t.Fatal(got)
	}
	// The landing page shows the number, so it is published again.
	for range 100 {
		if e.exec.lastSite().WhatsApp == "6289988776655" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if w := e.exec.lastSite().WhatsApp; w != "6289988776655" {
		t.Fatalf("the page still shows %s", w)
	}

	var photo bytes.Buffer
	jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 640, 480)), nil) //nolint:errcheck
	for name, bad := range map[string][]byte{"text": []byte("hello"), "too large": make([]byte, 6<<20)} {
		if status, _, _ := client.sendRaw("PUT", "/account/avatar", "image/jpeg", bad); status != 422 {
			t.Errorf("%s: got %d", name, status)
		}
	}
	if status, _, _ := client.sendRaw("PUT", "/account/avatar", "image/svg+xml", photo.Bytes()); status != 422 {
		t.Error("the type must be checked")
	}
	var keys []string
	for range 2 {
		if status, _, text := client.sendRaw("PUT", "/account/avatar", "image/jpeg", photo.Bytes()); status != 200 {
			t.Fatalf("%d: %s", status, text)
		}
		keys = append(keys, client.want(200, "GET", "/auth/me", nil)["avatar_key"].(string))
	}
	e.anonymous().want(404, "GET", "/avatars/"+keys[0], nil) // replaced
	status, header, raw := e.anonymous().sendRaw("GET", "/avatars/"+keys[1], "", nil)
	if status != 200 || header.Get("Content-Type") != "image/jpeg" || header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(status, header)
	}
	if c, err := jpeg.DecodeConfig(bytes.NewReader(raw)); err != nil || c.Width != 256 || c.Height != 256 {
		t.Fatal(c, err)
	}
	client.want(200, "DELETE", "/account/avatar", nil)
	e.anonymous().want(404, "GET", "/avatars/"+keys[1], nil)
	if me := client.want(200, "GET", "/auth/me", nil); me["avatar_key"] != nil {
		t.Fatal(me)
	}
}

func TestAccountPasswordAndSessions(t *testing.T) {
	e, box := newMailEnv(t)
	client := e.client("budi@example.com")
	other, stolen := e.signIn("budi@example.com", oldPassword), client.copySession()

	client.want(422, "PUT", "/account/password", object{"current_password": "wrong-password", "password": "baru-456789"})
	client.want(422, "PUT", "/account/password", object{"current_password": oldPassword, "password": "short"})
	client.want(204, "PUT", "/account/password", object{"current_password": oldPassword, "password": "baru-456789"})
	client.want(200, "GET", "/auth/me", nil)
	other.want(401, "GET", "/auth/me", nil)
	stolen.want(401, "GET", "/auth/me", nil)
	e.one(box, "sudah diganti")

	other = e.signIn("budi@example.com", "baru-456789")
	stolen = client.copySession()
	client.want(204, "POST", "/account/sessions/end-others", nil)
	client.want(200, "GET", "/auth/me", nil)
	other.want(401, "GET", "/auth/me", nil)
	stolen.want(401, "GET", "/auth/me", nil)
	e.signIn("budi@example.com", "baru-456789")
}

func TestAccountEmailChange(t *testing.T) {
	e, box := newMailEnv(t)
	e.client("sari@example.com")
	client := e.client("budi@example.com")
	reset := func() string {
		e.anonymous().want(204, "POST", "/auth/password/forgot", object{"email": "budi@example.com"})
		return tokenIn(e.one(box, "Atur ulang").Button.URL)
	}()

	client.want(422, "POST", "/account/email", object{"email": "baru@example.com", "password": "wrong-password"})
	client.want(422, "POST", "/account/email", object{"email": "Budi@example.com", "password": oldPassword})
	client.want(409, "POST", "/account/email", object{"email": "sari@example.com", "password": oldPassword})
	client.want(204, "POST", "/account/email", object{"email": "Baru@Example.com", "password": oldPassword})
	client.want(409, "POST", "/account/email", object{"email": "lagi@example.com", "password": oldPassword}) // too soon
	link := e.one(box, "Konfirmasi email")
	if link.to != "baru@example.com" || !strings.HasPrefix(link.Button.URL, "http://localhost:3000/confirm-email#token=") {
		t.Fatal(link)
	}
	if me := client.want(200, "GET", "/auth/me", nil); me["email"] != "budi@example.com" {
		t.Fatal("nothing changes before the link is used")
	}
	token := tokenIn(link.Button.URL)
	// A token of one kind must not pass for another.
	e.anonymous().want(401, "POST", "/auth/password/reset", object{"token": token, "password": "baru-456789"})
	e.anonymous().want(401, "POST", "/auth/email/confirm", object{"token": reset})
	e.anonymous().want(204, "POST", "/auth/email/confirm", object{"token": token})
	e.anonymous().want(401, "POST", "/auth/email/confirm", object{"token": token})
	client.want(401, "GET", "/auth/me", nil)
	e.signIn("baru@example.com", oldPassword)
	if old := e.one(box, "Email akun Hey Cloud Anda sudah diganti"); old.to != "budi@example.com" {
		t.Fatal(old)
	}
	// A reset link in the old mailbox is worth nothing any more.
	e.anonymous().want(401, "POST", "/auth/password/reset", object{"token": reset, "password": "baru-456789"})
}

func TestAccountGoogle(t *testing.T) {
	e := newEnv(t)
	g := withGoogle(e)
	client := e.client("budi@example.com")
	connect := func(s *session, subject, email string) string {
		q := s.visit("/auth/google/start?connect=1").Query()
		g.challenge, g.nonce = q.Get("code_challenge"), q.Get("nonce")
		g.claims = map[string]any{"sub": subject, "email": email, "name": "Budi"}
		return s.visit("/auth/google/callback?code=good-code&state=" + q.Get("state")).String()
	}
	const back = "http://localhost:3000/dashboard/settings?google="
	client.want(409, "POST", "/account/google", object{"password": oldPassword}) // no trip to Google yet
	if got := connect(client, "g-1", "budi.pribadi@gmail.com"); got != back+"connect" {
		t.Fatal(got)
	}
	client.want(422, "POST", "/account/google", object{"password": "wrong-password"})
	if a := client.want(200, "POST", "/account/google", object{"password": oldPassword}); a["google_linked"] != true {
		t.Fatal(a)
	}
	// Another address at Google signs in to the same account.
	again := e.anonymous()
	again.google(g, "g-1", "budi.pribadi@gmail.com")
	if me := again.want(200, "GET", "/auth/me", nil); me["email"] != "budi@example.com" {
		t.Fatal(me)
	}
	// Connecting never switches to the account that owns the Google ID.
	sari := e.client("sari@example.com")
	connect(sari, "g-1", "budi.pribadi@gmail.com")
	if me := sari.want(200, "GET", "/auth/me", nil); me["email"] != "sari@example.com" {
		t.Fatal(me)
	}
	if got := sari.want(409, "POST", "/account/google", object{"password": oldPassword}); got["code"] != "google_taken" {
		t.Fatal(got)
	}
	if a := client.want(200, "POST", "/account/google/disconnect", object{"password": oldPassword}); a["google_linked"] != false {
		t.Fatal(a)
	}

	// Without a password, Google is the only way in.
	only := e.anonymous()
	only.google(g, "g-2", "dewi@gmail.com")
	only.want(201, "POST", "/auth/google/register", object{"name": "Dewi", "phone": "081234567890"})
	if a := only.want(200, "GET", "/account", nil); a["has_password"] != false || a["google_linked"] != true {
		t.Fatal(a)
	}
	if got := only.want(409, "POST", "/account/google/disconnect", object{"password": "anything"}); got["code"] != "no_password" {
		t.Fatal(got)
	}
}

func TestAccountBillingDetails(t *testing.T) {
	e := newEnv(t)
	client := e.client("budi@example.com")
	_, first := client.order("satu")
	client.want(422, "PUT", "/account/billing", object{"company": "", "address": "", "tax_id": "123"})
	b := client.want(200, "PUT", "/account/billing", object{"company": "PT Budi", "address": "Jl. Mawar 1\nBandung", "tax_id": "01.234.567.8-901.000"})["billing"].(object)
	if b["company"] != "PT Budi" || b["address"] != "Jl. Mawar 1 Bandung" || b["tax_id"] != "012345678901000" {
		t.Fatal(b)
	}
	// An unpaid invoice follows the account, a paid one never changes again.
	client.pay(first)
	client.want(200, "PUT", "/account/billing", object{"company": "CV Lain", "address": "", "tax_id": ""})
	client.want(200, "PUT", "/account/profile", object{"name": "Nama Baru", "phone": "081234567890"})
	inv, err := e.store.InvoiceByID(t.Context(), int64(first))
	want := domain.Buyer{Name: "Budi", Email: "budi@example.com", Company: "PT Budi", Address: "Jl. Mawar 1 Bandung", TaxID: "012345678901000"}
	if err != nil || inv.Buyer == nil || *inv.Buyer != want {
		t.Fatal(inv.Buyer, err)
	}
	_, second := client.order("dua")
	if inv, err := e.store.InvoiceByID(t.Context(), int64(second)); err != nil || inv.Buyer != nil {
		t.Fatal(inv.Buyer, err)
	}
	if now, err := e.store.CurrentBuyer(t.Context(), inv.UserID); err != nil || now.Company != "CV Lain" || now.Name != "Nama Baru" {
		t.Fatal(now, err)
	}
	for _, id := range []int{first, second} {
		if status, _, pdf := client.sendRaw("GET", fmt.Sprintf("/invoices/%d/pdf", id), "", nil); status != 200 || !bytes.HasPrefix(pdf, []byte("%PDF")) {
			t.Fatal(status)
		}
	}
}

func TestAccountEmailChoices(t *testing.T) {
	e, box := newMailEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	ticket := num(client.want(201, "POST", "/tickets", object{"subject": "Halo", "category": "other", "message": "Tes"})["id"])
	answer := func() {
		admin.want(201, "POST", fmt.Sprintf("/admin/tickets/%d/messages", ticket), object{"message": "Siap"})
	}
	client.want(422, "PUT", "/account/emails", object{"email_tickets": false})
	client.want(200, "PUT", "/account/emails", object{"email_tickets": false, "email_reminders": false})
	answer()
	if n := len(e.mails(box, "Balasan tiket")); n != 0 {
		t.Fatal(n)
	}
	client.want(200, "PUT", "/account/emails", object{"email_tickets": true, "email_reminders": false})
	answer()
	e.one(box, "Balasan tiket")
}

func TestAccountDeletion(t *testing.T) {
	e, box := newMailEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	client.want(201, "POST", "/tickets", object{"subject": "Rahasia", "category": "other", "message": "Isi tiket"})
	id, inv := client.order("tokobudi")
	if got := client.want(409, "POST", "/account/delete", object{"password": oldPassword}); got["code"] != "account_in_use" {
		t.Fatal(got)
	}
	client.want(200, "PUT", "/account/billing", object{"company": "PT Budi", "address": "", "tax_id": ""})
	client.pay(inv)
	admin.awaitStatus(id, "active")
	if b := client.want(200, "GET", "/account", nil)["deletion_blockers"].(object); num(b["services"]) != 1 || num(b["unpaid_invoices"]) != 0 {
		t.Fatal(b)
	}
	client.want(409, "POST", "/account/delete", object{"password": oldPassword})

	status, header, raw := client.sendRaw("GET", "/account/export", "", nil)
	if status != 200 || !strings.Contains(header.Get("Content-Disposition"), "attachment") {
		t.Fatal(status, header)
	}
	for _, part := range []string{"budi@example.com", "PT Budi", "Isi tiket", "tokobudi", "HC-"} {
		if !strings.Contains(string(raw), part) {
			t.Errorf("the export lacks %q", part)
		}
	}
	if strings.Contains(string(raw), "203.0.113") || strings.Contains(string(raw), "$2a$") {
		t.Error("the export holds internals")
	}

	// The service has ended.
	if _, err := e.raw(`UPDATE deployments SET status = 'cancelled' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	client.want(422, "POST", "/account/delete", object{"password": "wrong-password"})
	other := e.signIn("budi@example.com", oldPassword)
	client.want(204, "POST", "/account/delete", object{"password": oldPassword})
	client.want(401, "GET", "/auth/me", nil)
	other.want(401, "GET", "/auth/me", nil)
	e.anonymous().want(401, "POST", "/auth/login", object{"email": "budi@example.com", "password": oldPassword})
	if m := e.one(box, "sudah dihapus"); m.to != "budi@example.com" {
		t.Fatal(m)
	}
	var left int
	e.row(&left, `SELECT (SELECT COUNT(*) FROM support_messages) + (SELECT COUNT(*) FROM billing_profiles)
		+ (SELECT COUNT(*) FROM users WHERE name = 'Budi' OR email = 'budi@example.com' OR phone = '6281234567890')`)
	if left != 0 {
		t.Fatalf("%d personal records are left", left)
	}
	// Staff still sees who paid, and the customer list no longer has the account.
	_, _, invoices := admin.do("GET", "/admin/invoices", nil)
	_, _, customers := admin.do("GET", "/admin/customers", nil)
	if !strings.Contains(invoices, "budi@example.com") || strings.Contains(customers, "Akun dihapus") {
		t.Fatal(invoices, customers)
	}
	e.client("budi@example.com") // the address is free again
}

func (e *env) raw(query string, args ...any) (sql.Result, error) {
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return db.Exec(query, args...)
}

func TestWrongPasswordsPauseTheLogin(t *testing.T) {
	e := newEnv(t)
	e.client("budi@example.com")
	auth, err := service.NewAuth(e.store, bytes.Repeat([]byte("k"), 32), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	login := func(password, address string) string {
		_, err := auth.Login(t.Context(), service.LoginInput{Email: "budi@example.com", Password: password}, address)
		var known *domain.Error
		if errors.As(err, &known) {
			return known.Code
		}
		return "ok"
	}
	for range 10 {
		if got := login("wrong-password", "198.51.100.1:1"); got != "invalid_credentials" {
			t.Fatalf("got %s", got)
		}
	}
	if got := login(oldPassword, "198.51.100.1:1"); got != "login_paused" {
		t.Errorf("got %s after ten wrong passwords", got)
	}
	if got := login(oldPassword, "198.51.100.2:1"); got != "ok" {
		t.Errorf("the owner must get in from elsewhere, got %s", got)
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	res, err := http.Get(e.url + "/api/v1/packages")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if h := res.Header; h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") != "default-src 'none'; frame-ancestors 'none'" ||
		h.Get("Strict-Transport-Security") != "" { // development has no https
		t.Errorf("got %v", h)
	}
}
