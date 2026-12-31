package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestStaffNeedsTheSecondStep(t *testing.T) {
	e := newEnv(t)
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

	// Clients have no second step.
	client := e.client("budi@example.com")
	client.want(404, "GET", "/auth/two-step", nil)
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
	root.want(404, "DELETE", "/admin/admins/1/two-step", nil)
	command := &service.TwoStep{Auth: &service.Auth{Store: e.store}}
	e.client("budi@example.com")
	for _, email := range []string{"budi@example.com", "nobody@example.com"} {
		if command.ResetByEmail(context.Background(), email) == nil {
			t.Fatalf("%s was accepted", email)
		}
	}
	if err := command.ResetByEmail(context.Background(), "Admin@heycloud.id"); err != nil {
		t.Fatal(err)
	}
	root.want(401, "GET", "/auth/me", nil)
	e.admin().want(200, "GET", "/admin/nodes", nil)
}
