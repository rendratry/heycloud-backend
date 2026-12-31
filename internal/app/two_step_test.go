package app

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/service"
	"github.com/rendratry/heycloud-backend/internal/totp"
)

// login signs anyone in. Staff sets up the second step the first time, and
// later uses recovery codes, because an app's code works only once.
func (e *env) login(email, password string) *session {
	e.t.Helper()
	s := e.anonymous()
	switch s.password(email, password) {
	case "setup":
		s.enable(email, s.want(200, "GET", "/auth/two-step/setup", nil)["secret"].(string))
	case "verify":
		s.want(200, "POST", "/auth/two-step/verify", object{"code": e.recoveryCode(email)})
	}
	return s
}

// password returns the stage of the second step, or "" when there is none.
func (s *session) password(email, password string) string {
	s.t.Helper()
	status, out, text := s.do("POST", "/auth/login", object{"email": email, "password": password})
	if status != 200 && status != 202 {
		s.t.Fatalf("login of %s: got %d: %s", email, status, text)
	}
	stage, _ := out["data"].(object)["two_step"].(string)
	if (status == 202) != (stage != "") {
		s.t.Fatalf("status %d does not fit %s", status, text)
	}
	return stage
}

func (s *session) enable(email, secret string) {
	s.t.Helper()
	out := s.want(201, "POST", "/auth/two-step/enable", object{"code": appCode(secret, 0)})
	s.keepCodes(email, out)
}

func (s *session) keepCodes(email string, out object) {
	s.codes[email] = nil
	for _, c := range out["recovery_codes"].([]any) {
		s.codes[email] = append(s.codes[email], c.(string))
	}
}

func (e *env) recoveryCode(email string) string {
	e.t.Helper()
	if len(e.codes[email]) == 0 {
		e.t.Fatalf("no recovery codes left for %s", email)
	}
	code := e.codes[email][0]
	e.codes[email] = e.codes[email][1:]
	return code
}

func appCode(secret string, offset int64) string {
	code, _ := totp.Code(secret, totp.Period(time.Now())+offset)
	return code
}

func (s *session) refused(status int, code, method, path string, body any) {
	s.t.Helper()
	if got := s.want(status, method, path, body); got["code"] != code {
		s.t.Fatalf("%s %s: got %v, want %s", method, path, got, code)
	}
}

const rootEmail = "admin@heycloud.id"

// setupNotice is the email that the first login of staff sends.
const setupNotice = "Login dua langkah akun Anda sudah aktif"

func TestStaffNeedsTheSecondStep(t *testing.T) {
	e, box := newMailEnv(t)
	s := e.anonymous()
	if stage := s.password(rootEmail, "admin-password"); stage != "setup" {
		t.Fatalf("got stage %q", stage)
	}
	// The password alone opens nothing.
	s.want(401, "GET", "/auth/me", nil)
	s.want(401, "GET", "/admin/nodes", nil)
	s.want(401, "GET", "/auth/two-step", nil)
	s.refused(401, "two_step_expired", "POST", "/auth/two-step/verify", object{"code": "123456"})

	setup := s.want(200, "GET", "/auth/two-step/setup", nil)
	secret := setup["secret"].(string)
	if !strings.HasPrefix(setup["uri"].(string), "otpauth://totp/Hey%20Cloud:admin@heycloud.id?secret="+secret) {
		t.Fatalf("unexpected setup %v", setup)
	}
	other := e.anonymous()
	other.password(rootEmail, "admin-password")
	if other.want(200, "GET", "/auth/two-step/setup", nil)["secret"] == secret {
		t.Fatal("every setup needs a key of its own")
	}
	s.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/enable", object{"code": "12345"})
	s.enable(rootEmail, secret)
	if m := e.one(box, setupNotice); m.to != rootEmail {
		t.Fatalf("notice sent to %s", m.to)
	}
	s.want(200, "GET", "/admin/nodes", nil)
	if len(e.codes[rootEmail]) != 10 {
		t.Fatalf("got codes %v", e.codes)
	}
	// A setup that someone else had started cannot replace the finished one.
	otherSecret := other.want(200, "GET", "/auth/two-step/setup", nil)["secret"].(string)
	other.refused(401, "two_step_expired", "POST", "/auth/two-step/enable", object{"code": appCode(otherSecret, 0)})

	// The second login asks for a code. The one used for the setup is spent.
	s = e.anonymous()
	if stage := s.password(rootEmail, "admin-password"); stage != "verify" {
		t.Fatalf("got stage %q", stage)
	}
	s.refused(401, "two_step_expired", "GET", "/auth/two-step/setup", nil)
	s.want(401, "GET", "/admin/nodes", nil)
	row, _ := e.store.TwoStep(context.Background(), 1)
	spent, _ := totp.Code(secret, row.LastPeriod)
	s.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/verify", object{"code": spent})
	next, _ := totp.Code(secret, row.LastPeriod+1)
	s.want(200, "POST", "/auth/two-step/verify", object{"code": next[:3] + " " + next[3:]})
	s.want(200, "GET", "/admin/nodes", nil)

	// Staff cannot turn it off, and clients do not have to turn it on.
	s.refused(403, "two_step_mandatory", "POST", "/auth/two-step/disable", object{"code": e.recoveryCode(rootEmail)})
	client := e.client("budi@example.com")
	if got := client.want(200, "GET", "/auth/two-step", nil); got["enabled_at"] != nil || got["needs_password"] != true {
		t.Fatalf("unexpected status %v", got)
	}
	if e.anonymous().password("budi@example.com", "rahasia-123") != "" {
		t.Fatal("a client was asked for a code")
	}
}

func TestWrongCodesPauseTheLogin(t *testing.T) {
	e := newEnv(t)
	e.admin()
	s := e.anonymous()
	s.password(rootEmail, "admin-password")
	// At the same time, so that no attempt slips past the count.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { s.do("POST", "/auth/two-step/verify", object{"code": "AAAA-AAAA-AAAA-AAAA"}) })
	}
	wg.Wait()
	// Even a correct code has to wait, also after a new password login.
	s = e.anonymous()
	s.password(rootEmail, "admin-password")
	s.refused(403, "two_step_locked", "POST", "/auth/two-step/verify", object{"code": e.codes[rootEmail][0]})

	row, err := e.store.TwoStep(context.Background(), 1)
	if err != nil || time.Until(time.UnixMilli(row.LockedUntil)) < 14*time.Minute {
		t.Fatalf("unexpected row %+v %v", row, err)
	}
	row.LockedUntil = 0
	if err := e.store.UpdateTwoStep(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	s.want(200, "POST", "/auth/two-step/verify", object{"code": e.recoveryCode(rootEmail)})
}

func TestRecoveryCodesAndNewPhone(t *testing.T) {
	e := newEnv(t)
	first := e.admin()
	code := e.recoveryCode(rootEmail)
	s := e.anonymous()
	s.password(rootEmail, "admin-password")
	s.want(200, "POST", "/auth/two-step/verify", object{"code": strings.ToLower(code)})
	again := e.anonymous()
	again.password(rootEmail, "admin-password")
	again.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/verify", object{"code": code})
	if got := num(s.want(200, "GET", "/auth/two-step", nil)["recovery_codes_left"]); got != 9 {
		t.Fatalf("%d codes left", got)
	}

	// New codes need a code, and end the old ones.
	s.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/recovery-codes", object{"code": "000"})
	old := slices.Clone(e.codes[rootEmail])
	s.keepCodes(rootEmail, s.want(200, "POST", "/auth/two-step/recovery-codes", object{"code": e.recoveryCode(rootEmail)}))
	again.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/verify", object{"code": old[1]})

	// Another phone also needs a code. The old phone works until the new one does.
	s.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/replace", object{"code": "000"})
	s.want(204, "POST", "/auth/two-step/replace", object{"code": e.recoveryCode(rootEmail)})
	first.want(200, "GET", "/auth/me", nil)
	s.enable(rootEmail, s.want(200, "GET", "/auth/two-step/setup", nil)["secret"].(string))
	s.want(200, "GET", "/admin/nodes", nil)
	first.want(401, "GET", "/auth/me", nil)
}

func TestSecondStepReset(t *testing.T) {
	e := newEnv(t)
	root := e.admin()
	created := root.want(201, "POST", "/admin/admins", staff("sari@heycloud.id", nil, "orders"))
	path := fmt.Sprintf("/admin/admins/%d", num(created["id"]))
	listed := func() any {
		_, out, _ := root.do("GET", "/admin/admins", nil)
		return out["data"].([]any)[0].(object)["two_step_at"]
	}
	if created["two_step_at"] != nil || listed() != nil {
		t.Fatal("a new admin has no second step yet")
	}
	sari := e.login("sari@heycloud.id", "kata-sandi-sari")
	if listed() == nil {
		t.Fatal("the superadmin must see that it is set up")
	}

	// A new password, by the superadmin or by email, does not skip the step.
	root.want(200, "PUT", path, staff("sari@heycloud.id", object{"password": "kata-sandi-baru"}, "orders"))
	if stage := e.anonymous().password("sari@heycloud.id", "kata-sandi-baru"); stage != "verify" {
		t.Fatalf("got stage %q", stage)
	}
	sari = e.login("sari@heycloud.id", "kata-sandi-baru")
	sari.want(403, "DELETE", path+"/two-step", nil)

	root.want(204, "DELETE", path+"/two-step", nil)
	sari.want(401, "GET", "/auth/me", nil)
	if stage := e.anonymous().password("sari@heycloud.id", "kata-sandi-baru"); stage != "setup" {
		t.Fatalf("got stage %q", stage)
	}

	// Only the command on the server resets a superadmin.
	root.want(404, "POST", "/admin/customers/1/two-step-unlock", nil)
	root.want(404, "DELETE", "/admin/admins/1/two-step", nil)
	command := &service.TwoStep{Auth: &service.Auth{Store: e.store}}
	if command.ResetByEmail(context.Background(), "nobody@example.com") == nil {
		t.Fatal("an unknown address was accepted")
	}
	if err := command.ResetByEmail(context.Background(), "Admin@heycloud.id"); err != nil {
		t.Fatal(err)
	}
	root.want(401, "GET", "/auth/me", nil)
	e.admin().want(200, "GET", "/admin/nodes", nil)
}

const (
	budiEmail    = "budi@example.com"
	budiPassword = "rahasia-123"
)

// turnOn sets up the second step of a signed-in client.
func (s *session) turnOn(email, password string) {
	s.t.Helper()
	s.want(204, "POST", "/auth/two-step/start", object{"password": password})
	s.enable(email, s.want(200, "GET", "/auth/two-step/setup", nil)["secret"].(string))
}

func TestClientsMayUseTheSecondStep(t *testing.T) {
	e := newEnv(t)
	budi := e.client(budiEmail)
	other := e.login(budiEmail, budiPassword)
	budi.refused(422, "wrong_password", "POST", "/auth/two-step/start", object{"password": "salah-sekali"})
	budi.turnOn(budiEmail, budiPassword)
	budi.want(200, "GET", "/deployments", nil)
	other.want(401, "GET", "/auth/me", nil)
	budi.refused(409, "two_step_enabled", "POST", "/auth/two-step/start", object{"password": budiPassword})

	s := e.anonymous()
	if stage := s.password(budiEmail, budiPassword); stage != "verify" {
		t.Fatalf("got stage %q", stage)
	}
	s.want(401, "GET", "/auth/me", nil)
	s.want(200, "POST", "/auth/two-step/verify", object{"code": e.recoveryCode(budiEmail)})

	// Off again: this browser stays signed in, the other one does not.
	s.refused(422, "two_step_code_invalid", "POST", "/auth/two-step/disable", object{"code": "000"})
	s.want(204, "POST", "/auth/two-step/disable", object{"code": e.recoveryCode(budiEmail)})
	s.want(200, "GET", "/auth/me", nil)
	budi.want(401, "GET", "/auth/me", nil)
	if stage := e.anonymous().password(budiEmail, budiPassword); stage != "" {
		t.Fatalf("got stage %q", stage)
	}
}

func TestConfirmGuardsAccountChanges(t *testing.T) {
	e := newEnv(t)
	budi := e.client(budiEmail)
	auth := &service.Auth{Store: e.store}
	cipher, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	step := &service.TwoStep{Auth: auth, Cipher: cipher}
	u, _ := e.store.UserByEmail(t.Context(), budiEmail)
	if err := step.Confirm(t.Context(), u, ""); err != nil {
		t.Fatalf("an account without a second step: %v", err)
	}
	budi.turnOn(budiEmail, budiPassword)
	code := e.recoveryCode(budiEmail)
	for i, try := range []struct {
		code string
		ok   bool
	}{{"", false}, {"123", false}, {code, true}, {code, false}} {
		if err := step.Confirm(t.Context(), u, try.code); (err == nil) != try.ok {
			t.Errorf("try %d: %v", i, err)
		}
	}
}

func TestGoogleLoginNeedsTheSecondStep(t *testing.T) {
	e := newEnv(t)
	g := withGoogle(e)
	sari := e.anonymous()
	sari.google(g, "g-1", "sari@gmail.com")
	sari.want(201, "POST", "/auth/google/register", object{"name": "Sari", "phone": "081234567890"})
	if got := sari.want(200, "GET", "/auth/two-step", nil); got["needs_password"] != false {
		t.Fatalf("unexpected status %v", got)
	}
	sari.turnOn("sari@gmail.com", "")
	s := e.anonymous()
	if got := s.google(g, "g-1", "sari@gmail.com"); got != webLogin+"google=two_step&"+afterNext {
		t.Fatalf("sent to %s", got)
	}
	s.want(401, "GET", "/auth/me", nil)
	s.want(200, "POST", "/auth/two-step/verify", object{"code": e.recoveryCode("sari@gmail.com")})
	s.want(200, "GET", "/auth/me", nil)

	// Linking Google to an account takes the code as well.
	e.client(budiEmail).turnOn(budiEmail, budiPassword)
	s = e.anonymous()
	s.google(g, "g-2", budiEmail)
	s.password(budiEmail, budiPassword)
	if _, err := e.store.UserByGoogle(t.Context(), "g-2"); err == nil {
		t.Fatal("linked before the code")
	}
	s.want(200, "POST", "/auth/two-step/verify", object{"code": e.recoveryCode(budiEmail)})
	if _, err := e.store.UserByGoogle(t.Context(), "g-2"); err != nil {
		t.Fatalf("not linked: %v", err)
	}
}

func TestStaffUnlocksAClient(t *testing.T) {
	e, box := newMailEnv(t)
	root, budi := e.admin(), e.client(budiEmail)
	u, _ := e.store.UserByEmail(t.Context(), budiEmail)
	path := fmt.Sprintf("/admin/customers/%d", u.ID)
	root.refused(409, "two_step_off", "POST", path+"/two-step-unlock", nil)
	budi.turnOn(budiEmail, budiPassword)
	if root.want(200, "GET", path, nil)["has_two_step"] != true {
		t.Fatal("staff must see that it is on")
	}
	root.want(204, "POST", path+"/two-step-unlock", nil)
	root.want(204, "POST", path+"/two-step-unlock", nil)
	m := e.one(box, "Matikan login") // the second press within minutes sends nothing
	if m.to != budiEmail {
		t.Fatalf("sent to %s", m.to)
	}
	// Asking for the link changes nothing yet.
	if stage := e.anonymous().password(budiEmail, budiPassword); stage != "verify" {
		t.Fatalf("got stage %q", stage)
	}
	_, token, _ := strings.Cut(m.Button.URL, "http://localhost:3000/two-step/unlock#token=")
	anyone := e.anonymous()
	anyone.refused(401, "unlock_link_invalid", "POST", "/auth/two-step/unlock", object{"token": token + "x"})
	anyone.want(204, "POST", "/auth/two-step/unlock", object{"token": token})
	anyone.want(401, "GET", "/auth/me", nil)
	budi.want(401, "GET", "/auth/me", nil)
	budi = e.login(budiEmail, budiPassword)
	// A used link does not remove a later setup.
	budi.turnOn(budiEmail, budiPassword)
	anyone.refused(401, "unlock_link_invalid", "POST", "/auth/two-step/unlock", object{"token": token})

	e.app.Mail.Sender = nil
	root.refused(503, "email_unavailable", "POST", path+"/two-step-unlock", nil)
}
