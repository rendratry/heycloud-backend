package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
)

type sentMail struct {
	id, to string
	mail.Message
}

// outbox receives emails instead of a mail server, and can be told to fail.
type outbox struct {
	mu   sync.Mutex
	fail error
	sent []sentMail
}

func (o *outbox) Send(_ context.Context, id, to string, m mail.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fail != nil {
		return o.fail
	}
	o.sent = append(o.sent, sentMail{id, to, m})
	return nil
}

func (o *outbox) setFail(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fail = err
}

func newMailEnv(t *testing.T) (*env, *outbox) {
	o := &outbox{}
	return newEnvWith(t, func(a *App) { a.Mail.Sender = o }), o
}

// mails delivers what is queued and returns the emails with this in the subject.
func (e *env) mails(o *outbox, subject string) (out []sentMail) {
	e.t.Helper()
	if err := e.app.Mail.Deliver(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	// The background run may hold one that it claimed first.
	for range 100 {
		var busy int
		e.row(&busy, `SELECT COUNT(*) FROM emails WHERE status = 'queued' AND attempts > 0 AND last_error = ''`)
		if busy == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, m := range o.sent {
		if strings.Contains(m.Subject, subject) {
			out = append(out, m)
		}
	}
	return out
}

func (e *env) one(o *outbox, subject string) sentMail {
	e.t.Helper()
	found := e.mails(o, subject)
	if len(found) != 1 {
		e.t.Fatalf("want one email about %q, got %d", subject, len(found))
	}
	return found[0]
}

func TestPasswordReset(t *testing.T) {
	e, box := newMailEnv(t)
	client, anyone := e.client("budi@example.com"), e.anonymous()
	if got := anyone.want(200, "GET", "/auth/providers", nil); got["password_reset"] != true {
		t.Fatalf("unexpected %v", got)
	}

	anyone.want(204, "POST", "/auth/password/forgot", object{"email": "nobody@example.com"})
	anyone.want(204, "POST", "/auth/password/forgot", object{"email": "BUDI@example.com"})
	anyone.want(204, "POST", "/auth/password/forgot", object{"email": "budi@example.com"})
	m := e.one(box, "Atur ulang") // a second request within minutes sends nothing
	if m.to != "budi@example.com" {
		t.Fatalf("sent to %s", m.to)
	}
	_, token, _ := strings.Cut(m.Button.URL, "http://localhost:3000/reset-password#token=")

	var stored int
	e.row(&stored, `SELECT COUNT(*) FROM emails WHERE encrypted_content IS NOT NULL`)
	if stored != 0 {
		t.Error("the reset link must not stay in the database")
	}

	reset := func(token, password string) object { return object{"token": token, "password": password} }
	anyone.want(422, "POST", "/auth/password/reset", reset(token, "short"))
	if got := anyone.want(401, "POST", "/auth/password/reset", reset(token+"x", "sandi-baru-1")); got["code"] != "reset_link_invalid" {
		t.Errorf("unexpected %v", got)
	}
	client.want(200, "GET", "/auth/me", nil)
	anyone.want(204, "POST", "/auth/password/reset", reset(token, "sandi-baru-1"))
	anyone.want(401, "POST", "/auth/password/reset", reset(token, "sandi-baru-2"))
	client.want(401, "GET", "/auth/me", nil)
	anyone.want(401, "POST", "/auth/login", object{"email": "budi@example.com", "password": "rahasia-123"})
	anyone.want(200, "POST", "/auth/login", object{"email": "budi@example.com", "password": "sandi-baru-1"})
	e.one(box, "sudah diganti")
}

func TestResetTokensAreNotSessions(t *testing.T) {
	e, box := newMailEnv(t)
	e.client("budi@example.com")
	anyone := e.anonymous()
	anyone.want(204, "POST", "/auth/password/forgot", object{"email": "budi@example.com"})
	anyone.want(204, "POST", "/auth/password/forgot", object{"email": "admin@heycloud.id"})
	tokens := map[string]string{}
	for _, m := range e.mails(box, "Atur ulang") {
		_, tokens[m.to], _ = strings.Cut(m.Button.URL, "#token=")
	}
	status, _, _ := anyone.do("GET", "/auth/me", nil, "Cookie", "hc_session="+tokens["budi@example.com"])
	if status != 401 {
		t.Errorf("a reset link opened a session: %d", status)
	}
	if got := anyone.want(422, "POST", "/auth/password/reset", object{"token": tokens["admin@heycloud.id"], "password": "sebelas-11"}); got["code"] != "staff_password_too_short" {
		t.Errorf("unexpected %v", got)
	}
	anyone.want(204, "POST", "/auth/password/reset", object{"token": tokens["admin@heycloud.id"], "password": "dua-belas-12"})
}

func TestPasswordResetNeedsEmail(t *testing.T) {
	e := newEnvWith(t, func(a *App) { a.Mail.Sender = nil })
	anyone := e.anonymous()
	if got := anyone.want(200, "GET", "/auth/providers", nil); got["password_reset"] != false {
		t.Fatalf("unexpected %v", got)
	}
	anyone.want(503, "POST", "/auth/password/forgot", object{"email": "admin@heycloud.id"})
}

func TestBillingEmails(t *testing.T) {
	e, box := newMailEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	_, inv := client.order("tokobudi")
	placed := e.one(box, "menunggu pembayaran")
	if placed.to != "budi@example.com" || placed.Greeting != "Budi" || !strings.Contains(fmt.Sprint(placed.Facts), "Rp\u00a049.000") ||
		!strings.Contains(placed.Button.URL, "/dashboard/billing?invoice=HC-") {
		t.Errorf("unexpected email %+v", placed)
	}
	client.pay(inv)
	e.one(box, "Pembayaran HC-")

	// Money for an order that was closed in the meantime.
	_, late := client.order("tokolain")
	row, _ := e.store.InvoiceByID(t.Context(), int64(late))
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/cancel", late), nil)
	trx := e.app.Billing.Gateway.(interface{ Pay(string, int64) string }).Pay(row.InvoiceNumber, row.AmountIDR)
	for range 2 {
		e.anonymous().want(200, "POST", "/webhooks/ipaymu", object{"trx_id": trx, "reference_id": row.InvoiceNumber})
	}
	if m := e.one(box, "Pembayaran "+row.InvoiceNumber); !strings.Contains(m.Lines[0], "sudah ditutup") {
		t.Errorf("unexpected email %+v", m)
	}
}

func TestTicketReplyEmail(t *testing.T) {
	e, box := newMailEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id := num(client.want(201, "POST", "/tickets", object{"subject": "Website lambat", "category": "technical", "message": "Tolong"})["id"])
	client.want(201, "POST", fmt.Sprintf("/tickets/%d/messages", id), object{"message": "Halo?"})
	for _, m := range e.mails(box, "") {
		if m.Subject != setupNotice {
			t.Fatalf("a client's own messages sent %q to %s", m.Subject, m.to)
		}
	}
	admin.want(201, "POST", fmt.Sprintf("/admin/tickets/%d/messages", id), object{"message": "Sudah kami\nperbaiki"})
	m := e.one(box, "Balasan tiket: Website lambat")
	if m.to != "budi@example.com" || m.Quote != "Sudah kami\nperbaiki" || !strings.HasSuffix(m.Button.URL, fmt.Sprintf("/dashboard/support/%d", id)) {
		t.Errorf("unexpected email %+v", m)
	}
}

func TestEmailDelivery(t *testing.T) {
	e, box := newMailEnv(t)
	ctx := t.Context()
	queue := func(key string, m service.Email) {
		t.Helper()
		m.To, m.Key = "budi@example.com", key
		if err := e.app.Mail.Queue(ctx, e.store, m); err != nil {
			t.Fatal(err)
		}
	}
	status := func(key string) (s string) {
		e.row(&s, `SELECT status FROM emails WHERE dedupe_key = ?`, key)
		return s
	}
	about := func(subject string) service.Email { return service.Email{Message: mail.Message{Subject: subject}} }

	queue("once", about("Satu"))
	queue("once", about("Satu"))
	queue("long", about(strings.Repeat("é", 400)))
	e.one(box, "Satu")
	queue("once", about("Satu"))
	e.one(box, "Satu")

	// Nothing is sent for a change that is not saved.
	failed := errors.New("rolled back")
	if err := e.store.InTx(ctx, func(tx *repository.Store) error {
		e.app.Mail.Queue(ctx, tx, about("Batal")) //nolint:errcheck
		return failed
	}); err != failed {
		t.Fatal(err)
	}
	if n := len(e.mails(box, "Batal")); n != 0 {
		t.Errorf("sent %d", n)
	}

	box.setFail(errors.New("server is down"))
	queue("retry", about("Nanti"))
	if n := len(e.mails(box, "Nanti")); n != 0 || status("retry") != "queued" {
		t.Fatalf("%d sent, %s", n, status("retry"))
	}
	box.setFail(nil)
	e.mails(box, "Nanti")
	if status("retry") != "queued" {
		t.Error("a retry must wait")
	}
	e.backdate(`UPDATE emails SET next_attempt_at = 0 WHERE dedupe_key = 'retry'`)
	e.one(box, "Nanti")

	box.setFail(fmt.Errorf("%w: no such user", mail.ErrRejected))
	queue("rejected", about("Ditolak"))
	e.mails(box, "")
	if status("rejected") != "failed" {
		t.Error("a rejected recipient must not be tried again")
	}
	box.setFail(nil)
	expired := about("Kedaluwarsa")
	expired.ValidFor = time.Nanosecond
	queue("expired", expired)
	if n := len(e.mails(box, "Kedaluwarsa")); n != 0 || status("expired") != "failed" {
		t.Errorf("%d sent, %s", n, status("expired"))
	}
}

func (e *env) row(dst any, query string, args ...any) {
	e.t.Helper()
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(query, args...).Scan(dst); err != nil {
		e.t.Fatal(err)
	}
}
