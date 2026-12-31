package app

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// fakeGoogle answers token requests the way Google does.
type fakeGoogle struct {
	claims    jwt.MapClaims // merged over a valid ID token
	challenge string
	nonce     string
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
	if r.FormValue("code") != "good-code" || r.FormValue("client_secret") != "test-secret" ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(object{"error": "invalid_grant"}) //nolint:errcheck
		return
	}
	claims := jwt.MapClaims{"iss": "https://accounts.google.com", "aud": "test-client", "exp": time.Now().Add(time.Hour).Unix(),
		"nonce": g.nonce, "email_verified": true}
	for k, v := range g.claims {
		claims[k] = v
	}
	token, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("not checked"))
	json.NewEncoder(w).Encode(object{"id_token": token}) //nolint:errcheck
}

func withGoogle(e *env) *fakeGoogle {
	g := &fakeGoogle{}
	srv := httptest.NewServer(g)
	e.t.Cleanup(srv.Close)
	e.app.Google.TokenURL = srv.URL
	return g
}

// visit follows no redirects and returns the Location.
func (s *session) visit(path string) *url.URL {
	s.t.Helper()
	c := *s.http
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Get(s.url + "/api/v1" + path)
	if err != nil {
		s.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("GET %s: got %d, want a redirect", path, res.StatusCode)
	}
	to, _ := url.Parse(res.Header.Get("Location"))
	return to
}

func (s *session) startGoogle(g *fakeGoogle, next string) (state string) {
	s.t.Helper()
	q := s.visit("/auth/google/start?next=" + url.QueryEscape(next)).Query()
	g.challenge, g.nonce = q.Get("code_challenge"), q.Get("nonce")
	return q.Get("state")
}

// google runs the whole trip and returns where the website is opened.
func (s *session) google(g *fakeGoogle, subject, email string) string {
	s.t.Helper()
	g.claims = jwt.MapClaims{"sub": subject, "email": email, "name": "Sari Dewi"}
	state := s.startGoogle(g, "/dashboard/order?package=x")
	return s.visit("/auth/google/callback?code=good-code&state=" + state).String()
}

const (
	webLogin  = "http://localhost:3000/login?"
	afterNext = "next=%2Fdashboard%2Forder%3Fpackage%3Dx"
)

func TestGoogleNewClient(t *testing.T) {
	e := newEnv(t)
	g := withGoogle(e)
	s := e.anonymous()
	if got := s.google(g, "g-1", "Sari@Gmail.com"); got != "http://localhost:3000/register?google=new&"+afterNext {
		t.Fatal(got)
	}
	s.want(401, "GET", "/auth/me", nil) // no account yet
	if p := s.want(200, "GET", "/auth/google/pending", nil); p["email"] != "sari@gmail.com" || p["name"] != "Sari Dewi" {
		t.Fatal(p)
	}
	s.want(422, "POST", "/auth/google/register", object{"name": "Sari", "phone": "021 555"})
	s.want(422, "POST", "/auth/google/register", object{"name": "Sari", "phone": "081234567890", "email": "admin@heycloud.id"})
	u := s.want(201, "POST", "/auth/google/register", object{"name": "Sari", "phone": "081234567890"})
	if u["email"] != "sari@gmail.com" || u["role"] != "client" || u["phone"] != "6281234567890" {
		t.Fatal(u)
	}
	s.want(200, "GET", "/auth/me", nil)
	s.want(401, "POST", "/auth/google/register", object{"name": "Sari", "phone": "081234567890"}) // used up

	// The Google ID counts, also after the address changed at Google.
	again := e.anonymous()
	if got := again.google(g, "g-1", "sari.new@gmail.com"); got != webLogin+afterNext {
		t.Fatal(got)
	}
	if me := again.want(200, "GET", "/auth/me", nil); me["id"] != u["id"] {
		t.Fatal(me)
	}
	// The account has no password, and another Google ID cannot take it over.
	e.anonymous().want(401, "POST", "/auth/login", object{"email": "sari@gmail.com", "password": "anything-at-all"})
	if got := e.anonymous().google(g, "g-2", "sari@gmail.com"); !strings.HasPrefix(got, webLogin+"google=failed") {
		t.Fatal(got)
	}
}

func TestGoogleLinksOnlyWithPassword(t *testing.T) {
	e := newEnv(t)
	g := withGoogle(e)
	e.client("budi@gmail.com")
	e.client("lain@gmail.com")

	s := e.anonymous()
	link := webLogin + "google=link&" + afterNext
	if got := s.google(g, "g-1", "budi@gmail.com"); got != link {
		t.Fatal(got)
	}
	s.want(401, "GET", "/auth/me", nil)
	s.want(409, "POST", "/auth/google/register", object{"name": "Budi", "phone": "081234567890"})
	// Someone else's password login must not take the Google account.
	s.want(200, "POST", "/auth/login", object{"email": "lain@gmail.com", "password": "rahasia-123"})
	if got := e.anonymous().google(g, "g-1", "budi@gmail.com"); got != link {
		t.Fatal(got)
	}
	s.google(g, "g-1", "budi@gmail.com")
	s.want(200, "POST", "/auth/login", object{"email": "budi@gmail.com", "password": "rahasia-123"})
	fresh := e.anonymous()
	if got := fresh.google(g, "g-1", "budi@gmail.com"); got != webLogin+afterNext {
		t.Fatal(got)
	}
	if me := fresh.want(200, "GET", "/auth/me", nil); me["email"] != "budi@gmail.com" {
		t.Fatal(me)
	}
}

func TestGoogleRefusesStaffAndDisabled(t *testing.T) {
	e := newEnv(t)
	g := withGoogle(e)
	s := e.anonymous()
	if got := s.google(g, "g-1", "admin@heycloud.id"); got != webLogin+"google=staff&"+afterNext {
		t.Fatal(got)
	}
	s.want(401, "GET", "/auth/me", nil)
	s.want(401, "GET", "/auth/google/pending", nil)

	s.google(g, "g-2", "sari@gmail.com")
	s.want(201, "POST", "/auth/google/register", object{"name": "Sari", "phone": "081234567890"})
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	set := func(change string) {
		if _, err := db.Exec("UPDATE users SET " + change + " WHERE email = 'sari@gmail.com'"); err != nil {
			t.Fatal(err)
		}
	}
	// A linked client who becomes staff loses Google sign-in.
	set("role = 'admin'")
	if got := e.anonymous().google(g, "g-2", "sari@gmail.com"); got != webLogin+"google=staff&"+afterNext {
		t.Fatal(got)
	}
	set("role = 'client', is_active = FALSE")
	if got := e.anonymous().google(g, "g-2", "sari@gmail.com"); got != webLogin+"google=disabled&"+afterNext {
		t.Fatal(got)
	}
}

func TestGoogleRejectsBadCallbacks(t *testing.T) {
	e := newEnv(t)
	g := withGoogle(e)
	valid := jwt.MapClaims{"sub": "g-1", "email": "sari@gmail.com"}
	callback := func(s *session, query string) {
		t.Helper()
		if got := s.visit("/auth/google/callback?" + query).String(); !strings.HasPrefix(got, webLogin+"google=failed") {
			t.Errorf("%s: %s", query, got)
		}
		s.want(401, "GET", "/auth/google/pending", nil)
	}
	g.claims = valid
	// Another browser's state (login CSRF), and no flow at all.
	state := e.anonymous().startGoogle(g, "")
	callback(e.anonymous(), "code=good-code&state="+state)
	s := e.anonymous()
	s.startGoogle(g, "")
	callback(s, "code=good-code&state="+state)
	callback(s, "code=good-code&state=")
	callback(s, "code=stolen-code&state="+s.startGoogle(g, ""))
	for name, claims := range map[string]jwt.MapClaims{
		"audience": {"aud": "another-app"}, "issuer": {"iss": "https://evil.example"}, "nonce": {"nonce": "old"},
		"expired": {"exp": time.Now().Add(-time.Hour).Unix()}, "unverified": {"email_verified": false}, "no subject": {"sub": ""},
	} {
		t.Run(name, func(t *testing.T) {
			g.claims = jwt.MapClaims{"sub": "g-1", "email": "sari@gmail.com"}
			for k, v := range claims {
				g.claims[k] = v
			}
			callback(s, "code=good-code&state="+s.startGoogle(g, ""))
		})
	}
	s.startGoogle(g, "/dashboard")
	if got := s.visit("/auth/google/callback?error=access_denied&state=x").String(); got != webLogin+"google=cancelled&next=%2Fdashboard" {
		t.Error(got)
	}
	// Step tokens are signed with the session secret but are not sessions.
	g.claims = valid
	s.visit("/auth/google/callback?code=good-code&state=" + s.startGoogle(g, ""))
	base, _ := url.Parse(e.url)
	for _, c := range s.http.Jar.Cookies(base) {
		if status, _, _ := e.anonymous().do("GET", "/auth/me", nil, "Cookie", "hc_session="+c.Value); status != 401 {
			t.Errorf("%s opened a session", c.Name)
		}
	}
}
