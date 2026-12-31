package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

const hookSecret = "hook-secret"

// fakeGitHub has the private repository dapur/toko (ID 7), which an
// organization shares with the app. Only the account in reader may see it.
type fakeGitHub struct {
	mu        sync.Mutex
	key       *rsa.PrivateKey
	challenge string
	account   int // who signs in
	reader    int
	installed bool
	name      string // of repository 7
	head      string
	lifetime  int // of client tokens, in seconds
	refreshed int
	denied    bool // refuses refresh tokens
	revoked   []string
}

func (g *fakeGitHub) set(change func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change()
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := func(status int, body any) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body) //nolint:errcheck
	}
	missing := func() { answer(404, object{"message": "Not Found"}) }
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	byApp := func() bool {
		claims := jwt.RegisteredClaims{}
		_, err := jwt.ParseWithClaims(auth, &claims, func(*jwt.Token) (any, error) { return &g.key.PublicKey, nil }, jwt.WithValidMethods([]string{"RS256"}))
		return err == nil && claims.Issuer == "42"
	}
	repo := object{"id": 7, "full_name": g.name, "private": true, "default_branch": "main", "pushed_at": "2026-12-01T00:00:00Z"}
	client := auth == fmt.Sprintf("ghu_%d_%d", g.account, g.refreshed)
	switch path := r.URL.Path; {
	case path == "/app-manifests/good-code/conversions":
		raw := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(g.key)})
		answer(201, object{"id": 42, "slug": "hey-cloud", "name": "Hey Cloud", "owner": object{"login": "rendra"}, "client_id": "Iv1.test",
			"client_secret": "client-secret", "webhook_secret": hookSecret, "pem": string(raw)})
	case path == "/login/oauth/access_token":
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		refresh := r.FormValue("grant_type") == "refresh_token"
		switch {
		case r.FormValue("client_secret") != "client-secret", !refresh && base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
			answer(200, object{"error": "bad_verification_code"})
			return
		case refresh && (g.denied || r.FormValue("refresh_token") != fmt.Sprintf("ghr_%d", g.refreshed)):
			answer(200, object{"error": "bad_refresh_token"})
			return
		case refresh:
			g.refreshed++
		}
		answer(200, object{"access_token": fmt.Sprintf("ghu_%d_%d", g.account, g.refreshed), "refresh_token": fmt.Sprintf("ghr_%d", g.refreshed), "expires_in": g.lifetime})
	case path == "/applications/Iv1.test/token":
		var in struct {
			AccessToken string `json:"access_token"`
		}
		json.NewDecoder(r.Body).Decode(&in) //nolint:errcheck
		g.revoked = append(g.revoked, in.AccessToken)
		w.WriteHeader(204)
	case path == "/user" && client:
		answer(200, object{"id": g.account, "login": fmt.Sprintf("user-%d", g.account)})
	case path == "/user/installations" && client:
		list := []object{}
		if g.installed {
			list = append(list, object{"id": 900})
		}
		answer(200, object{"installations": list})
	case path == "/user/installations/900/repositories" && client:
		list := []object{}
		if g.account == g.reader {
			list = append(list, repo)
		}
		answer(200, object{"repositories": list})
	case path == "/repos/"+g.name+"/branches" && client && g.account == g.reader:
		answer(200, []object{{"name": "main"}, {"name": "fitur/baru"}})
	case path == "/repos/dapur/toko/installation" && byApp() && g.installed:
		answer(200, object{"id": 900})
	case path == "/app/installations/900/access_tokens" && byApp():
		var in struct {
			RepositoryIDs []int `json:"repository_ids"`
			Permissions   object
		}
		json.NewDecoder(r.Body).Decode(&in) //nolint:errcheck
		if len(in.RepositoryIDs) != 1 || in.RepositoryIDs[0] != 7 || in.Permissions["contents"] != "read" {
			answer(422, object{"message": "not accessible"})
			return
		}
		answer(201, object{"token": "ghs_repo", "repositories": []object{repo}})
	case strings.HasPrefix(path, "/user/") && auth == "ghs_repo":
		id := strings.TrimPrefix(path, "/user/")
		answer(200, json.RawMessage(fmt.Sprintf(`{"id":%s,"login":"user-%s"}`, id, id)))
	case strings.HasPrefix(path, "/repos/"+g.name+"/collaborators/") && auth == "ghs_repo":
		permission := "none"
		if strings.Contains(path, fmt.Sprintf("/user-%d/", g.reader)) {
			permission = "read"
		}
		answer(200, object{"permission": permission})
	case (path == "/repos/"+g.name+"/branches/main" || r.URL.EscapedPath() == "/repos/"+g.name+"/branches/fitur%2Fbaru") && auth == "ghs_repo":
		answer(200, object{"commit": object{"sha": g.head, "commit": object{"message": "Ganti warna\n\nPenjelasan panjang"}}})
	default:
		missing()
	}
}

func commit(n int) string { return fmt.Sprintf("%040d", n) }

func withGitHub(e *env) *fakeGitHub {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		e.t.Fatal(err)
	}
	g := &fakeGitHub{key: key, account: 1, reader: 1, name: "dapur/toko", head: commit(1), lifetime: 28800}
	srv := httptest.NewServer(g)
	e.t.Cleanup(srv.Close)
	service := e.app.Deployments.GitHub
	service.Client.APIURL, service.Client.WebURL, service.APIURL = srv.URL, srv.URL, "https://api.example.test"
	return g
}

func (s *session) registerGitHub() {
	s.t.Helper()
	form := s.want(200, "POST", "/admin/github", object{"organization": ""})
	target, _ := url.Parse(form["url"].(string))
	if got := s.visit("/admin/github/registered?code=good-code&state=" + target.Query().Get("state")).String(); got != "http://localhost:3000/admin/github?github=registered" {
		s.t.Fatal(got)
	}
}

func (s *session) connectGitHub(g *fakeGitHub) string {
	s.t.Helper()
	q := s.visit("/github/connect").Query()
	g.set(func() { g.challenge = q.Get("code_challenge") })
	return s.visit("/github/callback?code=x&state=" + q.Get("state")).String()
}

// hook sends a webhook the way GitHub does, without cookies or an origin.
func (e *env) hook(status int, secret, kind string, body object) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req, _ := http.NewRequest("POST", e.url+"/api/v1/webhooks/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", kind)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != status {
		e.t.Fatalf("%s: got %d, want %d", kind, res.StatusCode, status)
	}
}

func (e *env) push(g *fakeGitHub, branch string, n int) {
	e.t.Helper()
	g.set(func() { g.head = commit(n) })
	e.hook(204, hookSecret, "push", object{"ref": "refs/heads/" + branch, "after": commit(n), "repository": object{"id": 7}, "installation": object{"id": 900}})
}

func (s *session) awaitCommit(path string, n int) object {
	s.t.Helper()
	var d object
	for range 300 {
		d = s.want(200, "GET", path, nil)
		if d["github"].(object)["commit"] == commit(n) && d["update"].(object)["state"] == "none" && d["status"] == "active" {
			return d
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("commit %d was not deployed: %v %v", n, d["github"], d["update"])
	return nil
}

const repoURL = "https://github.com/dapur/toko"

func fromGitHub(branch string) object {
	return object{"source_type": "git_app", "repo_or_image": repoURL, "container_port": 3000, "github": object{"repo_id": 7, "branch": branch}}
}

func TestGitHubRegistration(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	if got := client.want(200, "GET", "/github", nil); got["enabled"] != false {
		t.Fatal(got)
	}
	client.want(409, "GET", "/github/connect", nil)
	e.hook(404, hookSecret, "ping", object{})
	if got := admin.want(409, "POST", "/admin/github", object{}); got["code"] != "github_needs_https" {
		t.Fatal(got)
	}
	withGitHub(e)
	client.want(403, "GET", "/admin/github", nil)
	client.want(403, "POST", "/admin/github", object{})
	admin.want(422, "POST", "/admin/github", object{"organization": "a/b"})
	form := admin.want(200, "POST", "/admin/github", object{"organization": "hey-cloud"})
	if !strings.Contains(form["url"].(string), "/organizations/hey-cloud/settings/apps/new?state=") {
		t.Fatal(form)
	}
	var manifest object
	json.Unmarshal([]byte(form["manifest"].(string)), &manifest) //nolint:errcheck
	if manifest["hook_attributes"].(object)["url"] != "https://api.example.test/api/v1/webhooks/github" || manifest["public"] != true ||
		fmt.Sprint(manifest["default_permissions"]) != "map[contents:read metadata:read]" {
		t.Fatal(manifest)
	}
	// Somebody else's state must not register their app.
	if got := admin.visit("/admin/github/registered?code=good-code&state=x").String(); !strings.HasSuffix(got, "github=failed") {
		t.Fatal(got)
	}
	admin.registerGitHub()
	status, _, text := admin.do("GET", "/admin/github", nil)
	if status != 200 || !strings.Contains(text, `"slug":"hey-cloud"`) || strings.Contains(text, "secret") || strings.Contains(text, "Iv1") {
		t.Fatal(text)
	}
	admin.want(409, "POST", "/admin/github", object{})
	e.hook(401, "wrong", "ping", object{})
	e.hook(204, hookSecret, "ping", object{})
	if got := admin.want(200, "GET", "/admin/github", nil); got["app"].(object)["last_event_at"] == nil {
		t.Fatal(got)
	}
	if got := admin.want(200, "DELETE", "/admin/github", nil); got["app"] != nil {
		t.Fatal(got)
	}
}

func TestGitHubConnect(t *testing.T) {
	e := newEnv(t)
	g := withGitHub(e)
	e.admin().registerGitHub()
	client := e.client("budi@example.com")
	client.want(409, "GET", "/github/repositories", nil)

	// Without repositories, GitHub asks for them next.
	if got := client.connectGitHub(g); !strings.HasSuffix(got, "/apps/hey-cloud/installations/new") {
		t.Fatal(got)
	}
	g.set(func() { g.installed = true })
	if got := client.visit("/github/installed?installation_id=1&setup_action=install").String(); got != "http://localhost:3000/dashboard/github?github=connected" {
		t.Fatal(got)
	}
	if got := client.want(200, "GET", "/github", nil); got["login"] != "user-1" {
		t.Fatal(got)
	}
	repos := client.want(200, "GET", "/github/repositories", nil)["data"].([]any)
	if len(repos) != 1 || repos[0].(object)["url"] != repoURL || repos[0].(object)["private"] != true {
		t.Fatal(repos)
	}
	branches := "/github/branches?repository=" + url.QueryEscape(repoURL)
	if got := client.want(200, "GET", branches, nil)["data"]; fmt.Sprint(got) != "[main fitur/baru]" {
		t.Fatal(got)
	}
	client.want(409, "GET", "/github/branches?repository="+url.QueryEscape("https://github.com/dapur/.."), nil)

	// The flow belongs to one client: another one cannot be tricked into it.
	other := e.client("sari@example.com")
	q := client.visit("/github/connect").Query()
	if got := other.visit("/github/callback?code=x&state=" + q.Get("state")).String(); !strings.HasSuffix(got, "github=failed") {
		t.Fatal(got)
	}

	// Old tokens are renewed, by one request at a time.
	g.set(func() { g.lifetime = 60 })
	client.connectGitHub(g)
	var wg sync.WaitGroup
	g.set(func() { g.lifetime = 28800 })
	for range 5 {
		wg.Go(func() {
			if status, _, text := client.do("GET", "/github/repositories", nil); status != 200 {
				t.Errorf("got %d: %s", status, text)
			}
		})
	}
	wg.Wait()
	if g.refreshed != 1 {
		t.Fatalf("refreshed %d times", g.refreshed)
	}
	g.set(func() { g.lifetime, g.denied = 60, true })
	client.connectGitHub(g)
	if got := client.want(409, "GET", "/github/repositories", nil); got["code"] != "github_expired" {
		t.Fatal(got)
	}

	if got := client.want(200, "DELETE", "/github", nil); got["login"] != nil || len(g.revoked) != 1 {
		t.Fatal(got, g.revoked)
	}
	g.set(func() { g.lifetime, g.denied = 28800, false })
	client.connectGitHub(g)
	e.hook(204, hookSecret, "github_app_authorization", object{"action": "revoked", "sender": object{"id": 1}})
	if got := client.want(200, "GET", "/github", nil); got["login"] != nil {
		t.Fatal(got)
	}
}

func TestDeployOnPush(t *testing.T) {
	e := newEnv(t)
	g := withGitHub(e)
	g.installed = true
	admin, client, member := e.admin(), e.client("budi@example.com"), e.client("sari@example.com")
	admin.registerGitHub()
	order := func(source object) object {
		app := backend("api-budi")
		for k, v := range source {
			app[k] = v
		}
		return object{"package_id": 4, "billing_cycle": "monthly", "app": app}
	}
	if got := client.want(409, "POST", "/orders", order(fromGitHub("main"))); got["code"] != "github_not_connected" {
		t.Fatal(got)
	}
	// A member of the organization who may not see this repository.
	g.set(func() { g.account = 2 })
	member.connectGitHub(g)
	if got := member.want(409, "POST", "/orders", order(fromGitHub("main"))); got["code"] != "github_no_access" {
		t.Fatal(got)
	}
	g.set(func() { g.account = 1 })
	client.connectGitHub(g)
	if got := client.want(409, "POST", "/orders", order(fromGitHub("hilang"))); got["code"] != "github_branch_missing" {
		t.Fatal(got)
	}
	ids, inv := client.place(order(fromGitHub("main")))
	path := fmt.Sprintf("/deployments/%d", ids[0])
	e.push(g, "main", 2) // unpaid
	client.pay(inv)
	admin.awaitStatus(ids[0], "active")
	d := client.awaitCommit(path, 2)
	if view := d["github"].(object); view["auto_deploy"] != true || view["commit_message"] != "Ganti warna" || view["branch"] != "main" {
		t.Fatal(view)
	}
	_, _, logs := client.do("GET", path+"/logs", nil)
	if !strings.Contains(logs, "Commit 0000000 di branch main: Ganti warna") {
		t.Fatal(logs)
	}
	site := e.exec.lastSite()
	token, err := site.GitToken(t.Context())
	if err != nil || token != "ghs_repo" || site.Branch != "main" || site.RepoOrImage != repoURL {
		t.Fatal(token, err, site.Branch, site.RepoOrImage)
	}
	node := fmt.Sprintf("update@%v", admin.want(200, "GET", "/admin"+path, nil)["node_ip"])

	e.push(g, "main", 3)
	client.awaitCommit(path, 3)
	// Other branches, tags, removed branches and repeated events change nothing.
	n := e.exec.count(node)
	e.push(g, "lain", 3)
	e.push(g, "main", 3)
	e.hook(204, hookSecret, "push", object{"ref": "refs/tags/main", "after": commit(9), "repository": object{"id": 7}})
	e.hook(204, hookSecret, "push", object{"ref": "refs/heads/main", "deleted": true, "after": commit(0), "repository": object{"id": 7}})
	e.hook(204, hookSecret, "push", object{"ref": "refs/heads/main", "after": commit(9), "repository": object{"id": 8}})
	e.hook(401, "wrong", "push", object{"ref": "refs/heads/main", "after": commit(9), "repository": object{"id": 7}})
	if got := client.want(200, "GET", path+"/update", nil); got["available"] != false || got["current_version"] != commit(3) {
		t.Fatal(got)
	}
	if got := e.exec.count(node); got != n {
		t.Fatalf("got %d updates, want %d", got, n)
	}

	// Pushes during an update are deployed together afterwards.
	updates := make(chan error)
	e.exec.mu.Lock()
	e.exec.updates = updates
	e.exec.mu.Unlock()
	e.push(g, "main", 4)
	for range 300 { // its commit is known once the node hears of it
		if e.exec.count(node) > n {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.push(g, "main", 5)
	e.push(g, "main", 6)
	updates <- nil
	awaitPushed(t, e, ids[0])
	// A push that fails keeps the old version, tells the client once and is not repeated.
	updates <- &orchestrator.ClientError{Message: "Aplikasi gagal dibangun. Periksa log di atas."}
	client.awaitUpdate(path, "failed")
	if n := pushMails(t, e); n != 1 {
		t.Fatalf("got %d emails", n)
	}
	time.Sleep(50 * time.Millisecond)
	if got := client.want(200, "GET", path, nil); got["github"].(object)["commit"] != commit(4) || got["update"].(object)["state"] != "failed" {
		t.Fatal(got)
	}
	e.exec.mu.Lock()
	e.exec.updates = nil
	e.exec.mu.Unlock()

	// Without automatic updates a client decides when.
	client.want(200, "PUT", path+"/auto-deploy", object{"enabled": false})
	member.want(404, "PUT", path+"/auto-deploy", object{"enabled": true})
	e.push(g, "main", 7)
	if got := client.want(200, "GET", path+"/update", nil); got["available"] != true || got["latest_version"] != commit(7) {
		t.Fatal(got)
	}
	client.want(202, "POST", path+"/update", object{})
	client.awaitCommit(path, 7)
	client.want(200, "PUT", path+"/auto-deploy", object{"enabled": true})

	// Another branch, with the same rules.
	settings := fromGitHub("fitur/baru")
	settings["env"] = []object{}
	client.want(200, "PUT", path+"/app", settings)
	client.awaitCommit(path, 7)
	if got := client.want(200, "GET", path+"/app", nil)["github"].(object); got["branch"] != "fitur/baru" || num(got["repo_id"]) != 7 {
		t.Fatal(got)
	}
	e.push(g, "main", 8)
	e.push(g, "fitur/baru", 9)
	client.awaitCommit(path, 9)

	// Whoever loses access at GitHub gets no new versions, but keeps the old one.
	g.set(func() { g.reader = 3 })
	e.push(g, "fitur/baru", 10)
	d = client.awaitUpdate(path, "failed")
	if d["status"] != "active" || !strings.Contains(d["update"].(object)["error"].(string), "tidak punya akses") {
		t.Fatal(d)
	}
	if got := client.want(409, "GET", path+"/update", nil); got["code"] != "github_no_access" {
		t.Fatal(got)
	}
	g.set(func() { g.reader = 1 })

	// A public address again: nothing of the account is left on the service.
	client.want(200, "PUT", path+"/app", object{"source_type": "git_app", "repo_or_image": repoURL, "container_port": 3000, "env": []object{}})
	if d := client.awaitUpdate(path, "none"); d["github"] != nil || e.exec.lastSite().GitToken != nil {
		t.Fatal(d["github"])
	}
	client.want(409, "PUT", path+"/auto-deploy", object{"enabled": true})
}

func awaitPushed(t *testing.T, e *env, id int) {
	t.Helper()
	for range 300 {
		// Picked up every 15 seconds in real life.
		if err := e.app.Deployments.DeployPushed(t.Context()); err != nil {
			t.Fatal(err)
		}
		d, err := e.store.DeploymentByID(t.Context(), int64(id))
		if err != nil {
			t.Fatal(err)
		}
		if d.UpdateState == domain.UpdateRunning && d.GitCommit != nil && *d.GitCommit == commit(4) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the pushes during the update were not deployed")
}

func pushMails(t *testing.T, e *env) (n int) {
	t.Helper()
	for range 100 {
		e.row(&n, `SELECT COUNT(*) FROM emails WHERE dedupe_key LIKE 'push-failed:%'`)
		if n > 0 {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
	return n
}

func TestLandingPageOnPush(t *testing.T) {
	e := newEnv(t)
	g := withGitHub(e)
	g.installed = true
	admin, client := e.admin(), e.client("budi@example.com")
	admin.registerGitHub()
	client.connectGitHub(g)
	ids, inv := client.place(object{"package_id": 1, "site": ownSite("toko", fromGitHub("main"))})
	path := fmt.Sprintf("/deployments/%d", ids[0])

	// The first installation fails, and the next push repairs it.
	e.exec.setFail(&orchestrator.ClientError{Message: "rusak"})
	client.pay(inv)
	admin.awaitStatus(ids[0], "failed")
	e.exec.setFail(nil)
	g.set(func() { g.name = "dapur/toko-baru" }) // renamed, GitHub redirects in real life
	e.push(g, "main", 2)
	d := client.awaitCommit(path, 2)
	if d["template_type"] != "git_site" || d["repo_or_image"] != "https://github.com/dapur/toko-baru" {
		t.Fatal(d)
	}
}
