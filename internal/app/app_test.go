package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/rendratry/heycloud-backend/internal/backup"
	"github.com/rendratry/heycloud-backend/internal/config"
	"github.com/rendratry/heycloud-backend/internal/crypto"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
	"github.com/rendratry/heycloud-backend/internal/service"
	"github.com/rendratry/heycloud-backend/migrations"
)

// fakeExecutor is instant and can be told to fail.
type fakeExecutor struct {
	orchestrator.MockExecutor
	mu   sync.Mutex
	fail error
	// failOnly limits fail to one call, such as "export@203.0.113.10".
	failOnly string
	calls    []string
	page     string // last page deployed
	site     orchestrator.Site
	usage    int           // MB reported for every database
	hold     chan struct{} // keeps setups from finishing
	updates  chan error    // when set, updates wait for their result here
	versions orchestrator.Versions
	data     map[string]string // node IP to the content of its database
	files    map[string]string // node IP to the files of its application
	filesMB  int               // reported for all files
	move     orchestrator.Move
	copying  chan struct{} // when set, the copy of a move waits for it to close
	pause    time.Duration // reported by the rehearsal of a move
}

func (f *fakeExecutor) record(name string, t orchestrator.Target) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+"@"+t.IP)
	if f.failOnly != "" && f.failOnly != name+"@"+t.IP {
		return nil
	}
	return f.fail
}

func (f *fakeExecutor) setFail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail, f.failOnly = err, ""
}

func (f *fakeExecutor) setFailOnly(call string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail, f.failOnly = err, call
}

func (f *fakeExecutor) count(call string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (f *fakeExecutor) Provision(ctx context.Context, t orchestrator.Target, s orchestrator.Site, log orchestrator.LogFunc) error {
	if t.Credential != "mock-credential" && t.Credential != "hunter2-secret" {
		return errors.New("credential was not decrypted")
	}
	if err := f.record("provision", t); err != nil {
		return err
	}
	if s.RestoreDatabase != nil {
		dump, err := s.RestoreDatabase(ctx)
		if err != nil {
			return err
		}
		defer dump.Close()
		if err := f.ImportDatabase(ctx, t, s.DeploymentID, dump); err != nil {
			return err
		}
	}
	if s.MoveFilesFrom != nil {
		if err := f.record("move-files", *s.MoveFilesFrom); err != nil {
			return err
		}
		f.setFiles(t.IP, f.getFiles(s.MoveFilesFrom.IP))
	}
	if s.RestoreFiles != nil {
		stored, err := s.RestoreFiles(ctx)
		if err != nil {
			return err
		}
		defer stored.Close()
		if err := f.ImportFiles(ctx, t, s.DeploymentID, s.Files.LimitMB, stored); err != nil {
			return err
		}
	}
	f.mu.Lock()
	f.page, f.site = s.Page, s
	f.mu.Unlock()
	return f.MockExecutor.Provision(ctx, t, s, log)
}

func (f *fakeExecutor) Update(ctx context.Context, t orchestrator.Target, s orchestrator.Site, log orchestrator.LogFunc) error {
	if err := f.record("update", t); err != nil {
		return err
	}
	f.mu.Lock()
	f.site = s
	updates := f.updates
	f.mu.Unlock()
	if updates != nil {
		select {
		case err := <-updates:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *fakeExecutor) CheckUpdate(_ context.Context, t orchestrator.Target, _ orchestrator.Site) (orchestrator.Versions, error) {
	return f.versions, f.record("check", t)
}

func (f *fakeExecutor) Unsuspend(ctx context.Context, t orchestrator.Target, s orchestrator.Site, log orchestrator.LogFunc) error {
	if err := f.record("unsuspend", t); err != nil {
		return err
	}
	return f.MockExecutor.Unsuspend(ctx, t, s, log)
}

func (f *fakeExecutor) Teardown(_ context.Context, t orchestrator.Target, _ orchestrator.Site, _ orchestrator.LogFunc) error {
	return f.record("teardown", t)
}

func (f *fakeExecutor) Configure(_ context.Context, t orchestrator.Target, s orchestrator.Site, _ bool, _ orchestrator.LogFunc) error {
	if err := f.record("configure", t); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.site = s
	return nil
}

func (f *fakeExecutor) ApplyAccess(_ context.Context, t orchestrator.Target, s orchestrator.Site, _ orchestrator.LogFunc) error {
	if err := f.record("access", t); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.site = s
	return nil
}

func (f *fakeExecutor) CheckDatabases(_ context.Context, _ orchestrator.Target, limits []orchestrator.DatabaseLimit) ([]orchestrator.DatabaseUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []orchestrator.DatabaseUsage{}
	for _, l := range limits {
		out = append(out, orchestrator.DatabaseUsage{DeploymentID: l.DeploymentID, UsedMB: f.usage, OverLimit: f.usage > l.LimitMB})
	}
	return out, nil
}

func (f *fakeExecutor) ExportDatabase(_ context.Context, t orchestrator.Target, _ int64, w io.Writer) error {
	if err := f.record("export", t); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	z := gzip.NewWriter(w)
	io.WriteString(z, f.data[t.IP]) //nolint:errcheck
	return z.Close()
}

func (f *fakeExecutor) ImportDatabase(_ context.Context, t orchestrator.Target, _ int64, r io.Reader) error {
	if err := f.record("import", t); err != nil {
		return err
	}
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	content, err := io.ReadAll(z)
	f.setData(t.IP, string(content))
	return err
}

func (f *fakeExecutor) Restart(_ context.Context, t orchestrator.Target, _ orchestrator.Site, _ orchestrator.LogFunc) error {
	return f.record("restart", t)
}

func (f *fakeExecutor) CheckFiles(_ context.Context, _ orchestrator.Target, ids []int64) ([]orchestrator.FilesUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []orchestrator.FilesUsage{}
	for _, id := range ids {
		out = append(out, orchestrator.FilesUsage{DeploymentID: id, UsedMB: f.filesMB, Folders: []string{"/data"}})
	}
	return out, nil
}

func (f *fakeExecutor) LimitFiles(_ context.Context, t orchestrator.Target, id int64, limitMB int) error {
	return f.record(fmt.Sprintf("limit-files:%d:%d", id, limitMB), t)
}

func (f *fakeExecutor) FilesState(_ context.Context, t orchestrator.Target, _ int64) (string, error) {
	return "state of " + f.getFiles(t.IP), f.record("files-state", t)
}

func (f *fakeExecutor) ExportFiles(_ context.Context, t orchestrator.Target, _ int64, w io.Writer) error {
	if err := f.record("export-files", t); err != nil {
		return err
	}
	z := gzip.NewWriter(w)
	io.WriteString(z, f.getFiles(t.IP)) //nolint:errcheck
	return z.Close()
}

func (f *fakeExecutor) ImportFiles(_ context.Context, t orchestrator.Target, _ int64, _ int, r io.Reader) error {
	if err := f.record("import-files", t); err != nil {
		return err
	}
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	content, err := io.ReadAll(z)
	f.setFiles(t.IP, string(content))
	return err
}

func (f *fakeExecutor) setFiles(ip, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]string{}
	}
	f.files[ip] = content
}

func (f *fakeExecutor) getFiles(ip string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[ip]
}

func (f *fakeExecutor) setData(ip, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data == nil {
		f.data = map[string]string{}
	}
	f.data[ip] = content
}

func (f *fakeExecutor) getData(ip string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data[ip]
}

func (f *fakeExecutor) lastSite() orchestrator.Site {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.site
}

type env struct {
	t     *testing.T
	url   string
	store *repository.Store
	exec  *fakeExecutor
	app   *App
	dsn   string
	// backups is the folder of the stored backups.
	backups string
	codes   map[string][]string // recovery codes of staff by email
	sold    []domain.Package    // the default catalogue, see useTestCatalogue
}

// newEnv runs the whole API on a throwaway database. TEST_DB_DSN needs the
// right to create databases.
func newEnv(t *testing.T) *env { return newEnvWith(t, func(*App) {}) }

func newEnvWith(t *testing.T, configure func(*App)) *env {
	t.Helper()
	base := os.Getenv("TEST_DB_DSN")
	if base == "" {
		t.Skip("TEST_DB_DSN is not set")
	}
	dsn, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatal(err)
	}
	dsn.DBName = ""
	admin, err := sql.Open("mysql", dsn.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("hc_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	dsn.DBName = name
	cfg := &config.Config{Env: "development", WebURL: "http://localhost:3000", SitesDomain: "heysite.cloud", AllowedOrigins: []string{"http://localhost:3000"},
		DBDSN: dsn.FormatDSN(), JWTSecret: bytes.Repeat([]byte("k"), 32), JWTTTL: time.Hour, EncryptionKey: bytes.Repeat([]byte{1}, 32),
		SuperadminName: "Admin", SuperadminEmail: "admin@heycloud.id", SuperadminPassword: "admin-password", OrchestratorMode: "mock", DeployWorkers: 3, UploadDir: t.TempDir(),
		BackupRetentionDays: 1, BackupFilesRetentionDays: 7, GoogleClientID: "test-client", GoogleClientSecret: "test-secret", GoogleRedirectURL: "http://localhost:3039" + config.GoogleCallbackPath}
	ctx, cancel := context.WithCancel(context.Background())
	if err := repository.Migrate(cfg.DBDSN, migrations.FS); err != nil {
		t.Fatal(err)
	}
	store, err := repository.Open(ctx, cfg.DBDSN)
	if err != nil {
		t.Fatal(err)
	}
	cipher, _ := crypto.New(cfg.EncryptionKey)
	if err := service.Seed(ctx, cfg, store, cipher); err != nil {
		t.Fatal(err)
	}
	sold, err := useTestCatalogue(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, store, cipher)
	if err != nil {
		t.Fatal(err)
	}
	backups := t.TempDir()
	a.Deployments.Backups, _ = backup.NewVault(backup.Dir(backups), cfg.EncryptionKey, "test")
	exec := &fakeExecutor{}
	a.Deployments.Executor, a.Nodes.Executor, a.Nodes.Monitor, a.Monitoring.Monitor = exec, exec, exec, exec
	configure(a)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(func() {
		srv.Close()
		cancel()
		a.Wait()
		store.Close()
		admin.Exec("DROP DATABASE " + name) //nolint:errcheck
		admin.Close()
	})
	return &env{t: t, url: srv.URL, store: store, exec: exec, app: a, dsn: cfg.DBDSN, backups: backups, codes: map[string][]string{}, sold: sold}
}

type session struct {
	*env
	http *http.Client
}

type object = map[string]any

func (e *env) anonymous() *session {
	jar, _ := cookiejar.New(nil)
	return &session{e, &http.Client{Jar: jar}}
}

func (e *env) admin() *session {
	return e.login("admin@heycloud.id", "admin-password")
}

func (e *env) client(email string) *session {
	s := e.anonymous()
	s.want(201, "POST", "/auth/register", object{"name": "Budi", "email": email, "phone": "081234567890", "password": "rahasia-123"})
	return s
}

func (s *session) do(method, path string, body any, headers ...string) (int, object, string) {
	s.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, s.url+"/api/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := s.http.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(res.Body)
	var out object
	json.Unmarshal(text, &out) //nolint:errcheck // some replies have no body
	return res.StatusCode, out, string(text)
}

// want returns the data object, or the error object for failures.
func (s *session) want(status int, method, path string, body any) object {
	s.t.Helper()
	got, out, text := s.do(method, path, body)
	if got != status {
		s.t.Fatalf("%s %s: got %d, want %d: %s", method, path, got, status, text)
	}
	if d, ok := out["data"].(object); ok {
		return d
	}
	if e, ok := out["error"].(object); ok {
		return e
	}
	return out
}

func (s *session) order(subdomain string) (deployment, invoice int) {
	s.t.Helper()
	ids, invoice := s.place(object{"package_id": 1, "site": site(subdomain, 1)})
	return ids[0], invoice
}

func site(subdomain string, template int) object {
	return object{"site_name": "Toko Budi", "subdomain": subdomain, "template_id": template}
}

func backend(subdomain string) object {
	return object{"site_name": "API Budi", "subdomain": subdomain, "source_type": "docker_app", "repo_or_image": "acme/api:1", "container_port": 3000}
}

func (s *session) place(order object) (deployments []int, invoice int) {
	s.t.Helper()
	order["billing_cycle"] = "monthly"
	d := s.want(201, "POST", "/orders", order)
	for _, v := range d["deployments"].([]any) {
		deployments = append(deployments, num(v.(object)["id"]))
	}
	return deployments, num(d["invoice"].(object)["id"])
}

func (s *session) pay(invoice int) {
	s.t.Helper()
	s.want(200, "POST", fmt.Sprintf("/dev/invoices/%d/simulate-payment", invoice), nil)
}

func (s *session) awaitStatus(id int, status string) object {
	s.t.Helper()
	var d object
	for range 100 {
		d = s.want(200, "GET", fmt.Sprintf("/admin/deployments/%d", id), nil)
		if d["status"] == status && (status != "active" || d["previous_node_id"] == nil) {
			return d
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.t.Fatalf("deployment %d stayed %v, want %s", id, d["status"], status)
	return nil
}

func num(v any) int { return int(v.(float64)) }

func (s *session) slots(node int) int {
	return num(s.want(200, "GET", fmt.Sprintf("/admin/nodes/%d", node), nil)["current_deployments"])
}

func TestOrderPayDeployFlow(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")

	paid := client.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", inv), nil)
	if !strings.Contains(paid["payment_url"].(string), "mock_payment=1") || paid["invoice_number"] != fmt.Sprintf("HC-%d-0001", time.Now().UTC().Add(7*time.Hour).Year()) {
		t.Fatalf("unexpected invoice %v", paid)
	}
	again := client.want(200, "POST", fmt.Sprintf("/invoices/%d/pay", inv), nil)
	if again["payment_reference"] != paid["payment_reference"] {
		t.Fatal("paying twice must reuse the session")
	}
	if got := client.want(200, "POST", fmt.Sprintf("/dev/invoices/%d/simulate-payment", inv), nil); got["status"] != "paid" {
		t.Fatalf("unexpected invoice %v", got)
	}
	d := admin.awaitStatus(id, "active")
	if d["node_name"] != "jkt-shared-01" || d["ssl_status"] != "active" || d["live_url"] != "https://tokobudi.heysite.cloud" || num(d["expires_at"]) == 0 {
		t.Fatalf("unexpected deployment %v", d)
	}
	if admin.slots(1) != 1 {
		t.Fatal("the node must hold one slot")
	}
	_, _, visible := client.do("GET", fmt.Sprintf("/deployments/%d/logs", id), nil)
	_, _, all := admin.do("GET", fmt.Sprintf("/admin/deployments/%d/logs", id), nil)
	if !strings.Contains(visible, "Website aktif") || strings.Contains(visible, "203.0.113") || !strings.Contains(all, "203.0.113.10") {
		t.Fatalf("infrastructure details must stay with the superadmin: %s", visible)
	}

	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/suspend", id), nil)
	admin.awaitStatus(id, "suspended")
	admin.want(409, "POST", fmt.Sprintf("/admin/deployments/%d/restart", id), nil)
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/unsuspend", id), nil)
	admin.awaitStatus(id, "active")

	client.want(200, "PATCH", fmt.Sprintf("/deployments/%d", id), object{"site_name": "Toko Budi Jaya"})
	admin.awaitStatus(id, "active")
	if n := num(admin.want(200, "GET", "/admin/overview", nil)["paid_revenue_idr"]); n != 49000 {
		t.Fatalf("got revenue %d", n)
	}
}

func TestWebhookCannotBeForgedOrReplayed(t *testing.T) {
	e := newEnv(t)
	admin, client, anyone := e.admin(), e.client("budi@example.com"), e.anonymous()
	id, inv := client.order("tokobudi")
	row, _ := e.store.InvoiceByID(t.Context(), int64(inv))
	mock := e.app.Billing.Gateway.(interface{ Pay(string, int64) string })
	hook := func(trx, ref string) int {
		status, _, _ := anyone.do("POST", "/webhooks/ipaymu", object{"trx_id": trx, "reference_id": ref, "status": "berhasil", "status_code": 1})
		return status
	}
	if got := hook("123", row.InvoiceNumber); got != 422 {
		t.Errorf("forged transaction: got %d", got)
	}
	if got := hook(mock.Pay("HC-OTHER", row.AmountIDR), row.InvoiceNumber); got != 422 {
		t.Errorf("transaction for another invoice: got %d", got)
	}
	if got := hook(mock.Pay(row.InvoiceNumber, 1), row.InvoiceNumber); got != 422 {
		t.Errorf("underpaid: got %d", got)
	}
	if got := hook("1", "HC-NONE"); got != 404 {
		t.Errorf("unknown invoice: got %d", got)
	}
	if d := client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil); d["status"] != "pending_payment" {
		t.Fatalf("nothing may be paid yet: %v", d)
	}

	trx := mock.Pay(row.InvoiceNumber, row.AmountIDR)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			// iPaymu's default content type.
			res, err := http.Post(e.url+"/api/v1/webhooks/ipaymu", "application/x-www-form-urlencoded", strings.NewReader("trx_id="+trx+"&reference_id="+row.InvoiceNumber))
			if err != nil || res.StatusCode != 200 {
				t.Errorf("got %v, %v", res, err)
			}
		})
	}
	wg.Wait()
	admin.awaitStatus(id, "active")
	if n := e.exec.count("provision@203.0.113.10"); n != 1 {
		t.Fatalf("provisioned %d times", n)
	}
}

func TestMigrationAndRevert(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")
	node := fmt.Sprintf("/admin/deployments/%d/node", id)

	// Choosing a node before payment overrides the package tag.
	admin.want(200, "PUT", node, object{"node_id": 2})
	admin.want(200, "PUT", node, object{"node_id": 1})
	admin.want(200, "PUT", node, object{"node_id": 2})
	if admin.slots(1) != 0 || admin.slots(2) != 1 {
		t.Fatal("unpaid moves must not leak slots")
	}
	admin.want(200, "POST", fmt.Sprintf("/admin/invoices/%d/mark-paid", inv), object{"note": "transfer BCA"})
	if d := admin.awaitStatus(id, "active"); num(d["vps_node_id"]) != 2 {
		t.Fatalf("override ignored: %v", d)
	}

	admin.moved(id, 1)
	admin.finished(id)
	if admin.slots(1) != 1 || admin.slots(2) != 0 || e.exec.count("teardown@203.0.113.20") != 1 {
		t.Fatal("the old node must be cleaned up and released")
	}

	// A service that is broken already is installed again on the other node. If
	// that fails, both slots are kept until it is reverted.
	e.exec.setFail(errors.New("docker is down"))
	provision := fmt.Sprintf("/admin/deployments/%d/provision", id)
	admin.want(202, "POST", provision, nil)
	admin.awaitStatus(id, "failed")
	admin.want(200, "PUT", node, object{"node_id": 2})
	admin.want(202, "POST", provision, nil)
	d := admin.awaitStatus(id, "failed")
	if num(d["previous_node_id"]) != 1 || admin.slots(1) != 1 || admin.slots(2) != 1 {
		t.Fatalf("unexpected state %v", d)
	}
	e.exec.setFail(nil)
	admin.want(200, "PUT", node, object{"node_id": 1})
	admin.want(202, "POST", provision, nil)
	admin.awaitStatus(id, "active")
	if admin.slots(1) != 1 || admin.slots(2) != 0 {
		t.Fatal("the revert must release the failed node")
	}
}

func TestRoutingRespectsCapacityAndTags(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	admin, client := e.admin(), e.client("budi@example.com")
	n, _ := e.store.NodeByID(ctx, 1)
	n.MaxDeployments = 1
	if err := e.store.UpdateNode(ctx, &n); err != nil {
		t.Fatal(err)
	}
	var wins int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if ok, err := e.store.ReserveSlot(ctx, 1); err != nil {
				t.Error(err)
			} else if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if n, _ = e.store.NodeByID(ctx, 1); wins != 1 || n.CurrentDeployments != 1 || n.Status != "full" {
		t.Fatalf("%d winners, node %+v", wins, n)
	}

	// Node 2 has room but not the tag, so the paid order fails visibly.
	id, inv := client.order("tokobudi")
	client.want(200, "POST", fmt.Sprintf("/dev/invoices/%d/simulate-payment", inv), nil)
	if d := admin.awaitStatus(id, "failed"); d["vps_node_id"] != nil {
		t.Fatalf("unexpected node %v", d)
	}
	if err := e.store.ReleaseSlot(ctx, 1); err != nil {
		t.Fatal(err)
	}
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", id), nil)
	admin.awaitStatus(id, "active")
}

func TestNodeCredentialsNeverLeak(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	in := object{"name": "fra-01", "provider": "Contabo", "region": "Germany", "ip_address": "198.51.100.7", "ssh_port": 22, "ssh_user": "root",
		"auth_type": "password", "ssh_credential": "hunter2-secret", "max_deployments": 5, "tags": []string{"eu"}}
	n := admin.want(201, "POST", "/admin/nodes", in)
	if n["has_credential"] != true || n["status"] != "active" {
		t.Fatalf("unexpected node %v", n)
	}
	row, _ := e.store.NodeByID(t.Context(), int64(num(n["id"])))
	if !strings.HasPrefix(row.EncryptedCredential, "v1:") {
		t.Fatal("the credential must be encrypted at rest")
	}
	path := fmt.Sprintf("/admin/nodes/%d", num(n["id"]))
	delete(in, "ssh_credential")
	in["status"] = "maintenance"
	if got := admin.want(200, "PUT", path, in); got["has_credential"] != true || got["status"] != "maintenance" {
		t.Fatalf("the credential must survive an update: %v", got)
	}
	in["auth_type"] = "ssh_key"
	admin.want(422, "PUT", path, in)
	for _, p := range []string{"/admin/nodes", path} {
		if _, _, body := admin.do("GET", p, nil); strings.Contains(body, "hunter2") || strings.Contains(body, row.EncryptedCredential) || strings.Contains(body, "encrypted") {
			t.Fatalf("credential leaked: %s", body)
		}
	}
	if got := admin.want(200, "POST", path+"/test", nil); got["ok"] != true {
		t.Fatalf("unexpected result %v", got)
	}
	admin.want(204, "DELETE", path, nil)
	admin.want(404, "GET", path, nil)
}

func TestAccessControl(t *testing.T) {
	e := newEnv(t)
	budi, sari, anyone := e.client("budi@example.com"), e.client("sari@example.com"), e.anonymous()
	id, inv := budi.order("tokobudi")

	anyone.want(401, "GET", "/auth/me", nil)
	anyone.want(401, "GET", "/admin/nodes", nil)
	budi.want(403, "GET", "/admin/nodes", nil)
	for _, p := range []string{"/deployments/%d", "/deployments/%d/logs"} {
		sari.want(404, "GET", fmt.Sprintf(p, id), nil)
	}
	sari.want(404, "PATCH", fmt.Sprintf("/deployments/%d", id), object{"site_name": "Punya Sari"})
	sari.want(404, "GET", fmt.Sprintf("/invoices/%d", inv), nil)
	sari.want(404, "POST", fmt.Sprintf("/invoices/%d/pay", inv), nil)
	sari.want(404, "POST", fmt.Sprintf("/dev/invoices/%d/simulate-payment", inv), nil)

	anyone.want(401, "POST", "/auth/login", object{"email": "budi@example.com", "password": "salah-salah"})
	anyone.want(401, "POST", "/auth/login", object{"email": "nobody@example.com", "password": "salah-salah"})
	anyone.want(409, "POST", "/auth/register", object{"name": "Budi", "email": "Budi@Example.com", "phone": "081234567890", "password": "rahasia-123"})
	// role is not a registration field.
	anyone.want(422, "POST", "/auth/register", object{"name": "Eve", "email": "eve@example.com", "phone": "081234567890", "password": "rahasia-123", "role": "superadmin"})

	// A client site on a sibling subdomain must not act for a signed-in user.
	status, _, body := budi.do("POST", "/orders", object{}, "Origin", "https://evil.heycloud.id", "Sec-Fetch-Site", "same-site")
	if status != 403 || !strings.Contains(body, "origin_not_allowed") {
		t.Fatalf("got %d %s", status, body)
	}
	if status, _, _ := budi.do("POST", "/orders", object{}, "Origin", "http://localhost:3000", "Sec-Fetch-Site", "same-site"); status != 422 {
		t.Fatalf("the frontend origin must pass, got %d", status)
	}
	budi.want(204, "POST", "/auth/logout", nil)
}

func TestOrderValidationAndExpiry(t *testing.T) {
	e := newEnv(t)
	client := e.client("budi@example.com")
	merge := func(base, extra object) object {
		for k, v := range extra {
			base[k] = v
		}
		return base
	}
	landing := func(extra object) object {
		return object{"package_id": 1, "billing_cycle": "monthly", "site": merge(object{"site_name": "Toko", "template_id": 1}, extra)}
	}
	app := func(extra object) object {
		return object{"package_id": 4, "billing_cycle": "monthly", "app": merge(backend("api-toko"), extra)}
	}
	for _, c := range []struct {
		status int
		code   string
		order  object
	}{
		{422, "hostname_required", landing(object{})},
		{422, "validation_failed", merge(landing(object{"subdomain": "tokoa"}), object{"billing_cycle": "weekly"})},
		{409, "subdomain_taken", landing(object{"subdomain": "admin"})},
		{422, "invalid_custom_domain", landing(object{"custom_domain": "admin.heycloud.id"})},
		{422, "invalid_custom_domain", landing(object{"custom_domain": "tokobudi.heysite.cloud"})},
		{409, "template_unavailable", landing(object{"subdomain": "tokoa", "template_id": 99})},
		{404, "not_found", merge(landing(object{"subdomain": "tokoa"}), object{"package_id": 99})},
		{422, "invalid_image", app(object{"repo_or_image": "nginx; reboot"})},
		{422, "invalid_repo", app(object{"source_type": "git_app", "repo_or_image": "file:///etc"})},
		{422, "app_required", merge(landing(object{"subdomain": "tokoa"}), object{"package_id": 4})},
		{422, "site_required", merge(app(nil), object{"package_id": 1})},
		{422, "app_required", merge(landing(object{"subdomain": "tokoa"}), object{"package_id": 10})},
		{422, "database_required", merge(app(nil), object{"package_id": 7})},
		{422, "wrong_product", merge(app(nil), object{"database_package_id": 5})},
		{422, "wrong_product", merge(landing(object{"subdomain": "tokoa"}), object{"database_package_id": 7})},
	} {
		if got := client.want(c.status, "POST", "/orders", c.order); got["code"] != c.code {
			t.Errorf("%v: got %v, want %s", c.order, got["code"], c.code)
		}
	}
	// A bundle whose two parts want the same address must leave nothing behind.
	client.want(409, "POST", "/orders", object{"package_id": 10, "billing_cycle": "monthly", "site": site("sama", 1), "app": backend("sama")})
	if got := client.want(200, "GET", "/subdomains/check?name=sama", nil); got["available"] != true {
		t.Fatal("a refused order must not hold its address")
	}

	id, inv := client.order("tokobudi")
	client.want(409, "POST", "/orders", landing(object{"subdomain": "TokoBudi"}))
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE invoices SET due_at = 1 WHERE id = ?", inv); err != nil {
		t.Fatal(err)
	}
	client.want(409, "POST", fmt.Sprintf("/invoices/%d/pay", inv), nil)
	if err := e.app.Billing.ExpireOverdue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d := client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil); d["status"] != "cancelled" {
		t.Fatalf("unexpected deployment %v", d)
	}
	client.order("tokobudi")
}

func TestInterruptedDeploymentResumes(t *testing.T) {
	e := newEnv(t)
	admin, client := e.admin(), e.client("budi@example.com")
	id, inv := client.order("tokobudi")
	client.want(200, "POST", fmt.Sprintf("/dev/invoices/%d/simulate-payment", inv), nil)
	admin.awaitStatus(id, "active")
	// Leave the row as a crashed process would, then recover as on startup.
	if _, err := e.store.Transition(t.Context(), int64(id), "active", "provisioning"); err != nil {
		t.Fatal(err)
	}
	if n, err := e.store.RequeueInterrupted(t.Context()); err != nil || n != 1 {
		t.Fatalf("got %d, %v", n, err)
	}
	if ids, _ := e.store.QueuedDeployments(t.Context()); len(ids) != 1 {
		t.Fatalf("got %v", ids)
	}
}

func (f *fakeExecutor) lastPage() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.page
}

func TestTemplates(t *testing.T) {
	e := newEnv(t)
	admin, budi, sari, anyone := e.admin(), e.client("budi@example.com"), e.client("sari@example.com"), e.anonymous()
	if _, list, _ := anyone.do("GET", "/templates", nil); len(list["data"].([]any)) != 9 {
		t.Fatalf("unexpected templates %v", list)
	}
	res, err := http.Get(e.url + "/api/v1/templates/2/preview")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Security-Policy"), "sandbox allow-scripts") {
		t.Fatalf("previews must be sandboxed: %d %v", res.StatusCode, res.Header)
	}

	// A template added in the console can be ordered, filled in and deployed.
	in := object{"name": "Undangan", "description": "", "html": "<h1>{{.site_name}}</h1><p>{{.title}}</p>", "sample_name": "Contoh",
		"fields": []object{{"key": "title", "label": "Judul", "type": "text"}}, "sample": object{"title": "Halo"}, "is_active": true}
	budi.want(403, "POST", "/admin/templates", in)
	id := num(admin.want(201, "POST", "/admin/templates", in)["id"])
	path := fmt.Sprintf("/admin/templates/%d", id)
	if got := admin.want(200, "POST", "/admin/templates/preview", object{"html": in["html"], "fields": in["fields"], "sample_name": "A", "sample": in["sample"]}); got["html"] != "<h1>A</h1><p>Halo</p>" {
		t.Fatalf("unexpected preview %v", got)
	}
	ids, inv := budi.place(object{"package_id": 1, "site": site("tokobudi", id)})
	content := fmt.Sprintf("/deployments/%d/content", ids[0])
	sari.want(404, "GET", content, nil)
	sari.want(404, "PUT", content, object{"content": object{"title": "x"}})
	budi.want(422, "PUT", content, object{"content": object{"title": 5}})
	budi.want(200, "PUT", content, object{"content": object{"title": "Buka <hari> ini"}})

	// A preview shows unsaved content, and saves nothing.
	draft := object{"content": object{"title": "Coba"}}
	if got := budi.want(200, "POST", content+"/preview", draft); got["html"] != "<h1>Toko Budi</h1><p>Coba</p>" {
		t.Fatalf("unexpected preview %v", got)
	}
	budi.want(422, "POST", content+"/preview", object{"content": object{"title": 5}})
	sari.want(404, "POST", content+"/preview", draft)
	if got := budi.want(200, "GET", content, nil)["content"].(object); got["title"] != "Buka <hari> ini" {
		t.Fatalf("a preview must not be saved: %v", got)
	}
	budi.want(200, "POST", fmt.Sprintf("/dev/invoices/%d/simulate-payment", inv), nil)
	if d := admin.awaitStatus(ids[0], "active"); d["template_name"] != "Undangan" {
		t.Fatalf("unexpected deployment %v", d)
	}
	if got := e.exec.lastPage(); got != "<h1>Toko Budi</h1><p>Buka &lt;hari&gt; ini</p>" {
		t.Fatalf("deployed %q", got)
	}
	budi.want(200, "PUT", content, object{"content": object{"title": "Tutup"}})
	admin.awaitStatus(ids[0], "active")
	if !strings.Contains(e.exec.lastPage(), "Tutup") {
		t.Fatal("new content must be republished")
	}

	// Editing must not break sites, and a used template stays.
	in["html"] = "{{.gone}}"
	if got := admin.want(422, "PUT", path, in); got["code"] != "invalid_template" {
		t.Fatalf("unexpected error %v", got)
	}
	if got := admin.want(409, "DELETE", path, nil); got["code"] != "template_in_use" {
		t.Fatalf("unexpected error %v", got)
	}
	in["html"], in["is_active"] = "<b>{{.site_name}}</b>", false
	admin.want(200, "PUT", path, in)
	anyone.want(404, "GET", fmt.Sprintf("/templates/%d/preview", id), nil)
	budi.want(409, "POST", "/orders", object{"package_id": 1, "billing_cycle": "monthly", "site": site("tokodua", id)})
	admin.want(202, "POST", fmt.Sprintf("/admin/deployments/%d/provision", ids[0]), nil)
	admin.awaitStatus(ids[0], "active")
	if e.exec.lastPage() != "<b>Toko Budi</b>" {
		t.Fatalf("deployed %q", e.exec.lastPage())
	}
	admin.want(204, "DELETE", "/admin/templates/3", nil)
	admin.want(404, "DELETE", "/admin/templates/3", nil)
}

// Sites ordered before templates were editable keep their page.
func TestLegacyPagesAreAdopted(t *testing.T) {
	e := newEnv(t)
	client := e.client("budi@example.com")
	id, _ := client.order("tokobudi")
	db, err := sql.Open("mysql", e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"UPDATE deployments SET template_id = NULL, content = NULL, template_type = 'product_catalog'", "DELETE FROM site_templates", "DELETE FROM seeded_templates"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	cipher, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	if err := service.Seed(t.Context(), &config.Config{OrchestratorMode: "mock"}, e.store, cipher); err != nil {
		t.Fatal(err)
	}
	if d := client.want(200, "GET", fmt.Sprintf("/deployments/%d", id), nil); d["template_type"] != "page" || d["template_name"] != "Katalog Produk + WhatsApp" {
		t.Fatalf("unexpected deployment %v", d)
	}
	client.want(200, "GET", fmt.Sprintf("/deployments/%d/content", id), nil)
}

// Installations from before the later built-in templates receive each of them
// once, and a template that staff deleted stays away.
func TestNewTemplatesAreAddedOnce(t *testing.T) {
	e := newEnv(t)
	down, _ := migrations.FS.ReadFile("000038_seeded_templates.down.sql")
	up, _ := migrations.FS.ReadFile("000038_seeded_templates.up.sql")
	create, fill, _ := strings.Cut(string(up), ";\n")
	e.backdate("DELETE FROM site_templates WHERE id > 3 OR id = 2")
	for _, q := range []string{string(down), create, fill} {
		if _, err := e.raw(q); err != nil {
			t.Fatalf("%v: %s", err, q)
		}
	}
	names := func() string {
		t.Helper()
		cipher, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
		if err := service.Seed(t.Context(), &config.Config{OrchestratorMode: "mock"}, e.store, cipher); err != nil {
			t.Fatal(err)
		}
		list, err := e.store.SiteTemplates(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, row := range list {
			out = append(out, row.Name)
		}
		return strings.Join(out, ", ")
	}
	want := "Company Profile UMKM, Kafe & Restoran, Undangan Pernikahan, Salon & Barbershop, Villa & Homestay, Perumahan & Properti, Kursus & Bimbel, Portofolio Kreatif"
	if got := names(); got != want {
		t.Fatalf("got %s", got)
	}
	e.backdate("DELETE FROM site_templates WHERE name = 'Kursus & Bimbel'")
	if got := names(); got != strings.Replace(want, ", Kursus & Bimbel", "", 1) {
		t.Fatalf("got %s", got)
	}
}

func TestDomainCheck(t *testing.T) {
	s := newEnv(t).anonymous()
	if got := s.want(200, "GET", "/domains/check?name=tokobudi", nil); len(got["results"].([]any)) != 5 || got["simulated"] != true || got["for_sale"] != true {
		t.Fatalf("unexpected %v", got)
	}
	s.want(200, "GET", "/domains/check?name=tokobudi.my.id", nil)
	s.want(422, "GET", "/domains/check?name=tokobudi.xyz", nil)
	s.want(422, "GET", "/domains/check?name=-bad-", nil)
	if got := s.want(200, "GET", "/subdomains/check?name=admin", nil); got["available"] != false {
		t.Fatalf("unexpected %v", got)
	}
}
