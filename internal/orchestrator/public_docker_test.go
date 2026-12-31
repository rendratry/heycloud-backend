package orchestrator

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
)

// TestPublicDatabases connects to real databases without a backend, the way a
// client does from another computer. Set TEST_DOCKER=1 to run it.
func TestPublicDatabases(t *testing.T) {
	if os.Getenv("TEST_DOCKER") == "" {
		t.Skip("TEST_DOCKER is not set")
	}
	// The address of this machine, which the gate then sees as the visitor's.
	conn, err := net.Dial("udp", "192.0.2.1:9")
	if err != nil {
		t.Fatal(err)
	}
	me := conn.LocalAddr().(*net.UDPAddr).IP.String()
	conn.Close()

	const host = "toko.heycloud.id"
	mysql := func(client, verify, insecure string) func(l domain.DatabaseLogin, mode, user string) []string {
		return func(l domain.DatabaseLogin, mode, user string) []string {
			options := map[string]string{"verify": verify, "plain": insecure}[mode]
			return append(append([]string{client}, strings.Fields(options)...), "-h", l.Host, "-P", fmt.Sprint(l.Port), "-u", user, "-p"+l.Password, "-N", l.Name)
		}
	}
	for i, e := range []struct {
		engine, image string
		// client connects with the certificate checked, or without encryption.
		client               func(l domain.DatabaseLogin, mode, user string) []string
		admin                string
		create, read, change string
	}{
		{domain.EngineMySQL, "mysql:8.4", mysql("mysql", "--ssl-mode=VERIFY_IDENTITY --ssl-ca=/tls/ca.crt", "--ssl-mode=DISABLED --get-server-public-key"), "root",
			"CREATE TABLE t (body TEXT); INSERT INTO t VALUES ('kopi');", "SELECT body FROM t;", "UPDATE t SET body = 'teh';"},
		{domain.EngineMariaDB, "mariadb:11.8", mysql("mariadb", "--ssl-verify-server-cert --ssl-ca=/tls/ca.crt", "--skip-ssl"), "root",
			"CREATE TABLE t (body TEXT); INSERT INTO t VALUES ('kopi');", "SELECT body FROM t;", "UPDATE t SET body = 'teh';"},
		{domain.EnginePostgreSQL, "postgres:18", func(l domain.DatabaseLogin, mode, user string) []string {
			options := map[string]string{"verify": "sslmode=verify-full sslrootcert=/tls/ca.crt", "plain": "sslmode=disable"}[mode]
			return []string{"psql", "-qAt", "-v", "ON_ERROR_STOP=1", fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s %s", l.Host, l.Port, user, l.Password, l.Name, options)}
		}, "postgres", "CREATE TABLE t (body TEXT); INSERT INTO t VALUES ('kopi');", "SELECT body FROM t;", "UPDATE t SET body = 'teh';"},
		{domain.EngineValkey, "valkey/valkey:9", func(l domain.DatabaseLogin, mode, user string) []string {
			args := []string{"valkey-cli", "-e", "--no-auth-warning", "-h", l.Host, "-p", fmt.Sprint(l.Port), "--user", user, "-a", l.Password}
			if mode == "verify" {
				args = append(args, "--tls", "--cacert", "/tls/ca.crt", "--sni", l.Host)
			}
			return args
		}, "root", "SET t kopi", "GET t", "SET t teh"},
	} {
		t.Run(e.engine, func(t *testing.T) {
			t.Parallel()
			id := int64(991_000 + i)
			ca, certificate, key, err := NewDatabaseTLS(host)
			if err != nil {
				t.Fatal(err)
			}
			access := &PublicAccess{Port: 29_990 + i, Open: true, Certificate: certificate, Key: key}
			site := Site{DeploymentID: id, Template: domain.TemplateDatabase,
				Database: &Database{Engine: e.engine, Password: "PASSWORD234", RootPassword: "PASSWORD234", RAMMB: 512, CPU: 1, LimitMB: 24, Public: access}}
			root := t.TempDir()
			dir := fmt.Sprintf("%s/sites/%d", root, id)
			write := func(name, content string, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(dir+"/"+name[:max(strings.LastIndex(name, "/"), 0)], 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir+"/"+name, []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			compose, err := renderCompose(site)
			if err != nil {
				t.Fatal(err)
			}
			start, _ := templates.FS.ReadFile("db-start.sh")
			write("compose.yml", compose, 0o600)
			write("tls/db-start.sh", string(start), 0o644)
			write("tls/server.crt", certificate, 0o644)
			write("tls/server.key", key, 0o600)
			write("client/ca.crt", ca, 0o644)
			gate := func() {
				t.Helper()
				conf, err := renderGate(site)
				if err != nil {
					t.Fatal(err)
				}
				write("gate/nginx.conf", conf, 0o644)
			}
			gate()
			body, _ := templates.FS.ReadFile("node.sh")
			script := strings.Replace(string(body), "ROOT=/opt/heycloud", "ROOT="+root, 1)
			name := fmt.Sprint(id)
			node := func(stdin []byte, args ...string) []byte {
				t.Helper()
				cmd := exec.Command("sh", append([]string{"-c", script, "node.sh"}, args...)...)
				var out, stderr bytes.Buffer
				cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("%s: %v: %s %s", args[0], err, stderr.String(), out.String())
				}
				return out.Bytes()
			}
			t.Cleanup(func() {
				exec.Command("docker", "compose", "-f", dir+"/compose.yml", "down", "--volumes").Run() //nolint:errcheck
				exec.Command("docker", "network", "rm", "hc-net-"+name).Run()                          //nolint:errcheck
			})

			login := domain.NewDatabaseLogin(e.engine, site.Database.Password).Public(e.engine, host, access.Port)
			as := func(mode, user, statement string) (string, error) {
				args := append([]string{"run", "--rm", "-i", "--network", "host", "--add-host", host + ":" + me, "-v", dir + "/client:/tls:ro", "--entrypoint", "timeout", e.image, "15"},
					e.client(login, mode, user)...)
				cmd := exec.Command("docker", args...)
				cmd.Stdin = strings.NewReader(statement + "\n")
				out, err := cmd.CombinedOutput()
				// valkey-cli reports success for a lost connection.
				if err == nil && (bytes.Contains(out, []byte("I/O error")) || bytes.Contains(out, []byte("Could not connect"))) {
					err = errors.New("disconnected")
				}
				return string(out), err
			}
			works := func(statement, want string) {
				t.Helper()
				out, err := as("verify", login.User, statement)
				if err != nil || !strings.HasSuffix(strings.TrimSpace(out), want) {
					t.Fatalf("%s: got %q, %v, want %q", statement, out, err, want)
				}
			}
			refused := func(why, mode, user string) {
				t.Helper()
				if out, err := as(mode, user, e.read); err == nil {
					t.Fatalf("%s must be refused, got %q", why, out)
				} else {
					t.Logf("%s: %s", why, strings.TrimSpace(out))
				}
			}
			allow := func(open bool, networks ...string) {
				t.Helper()
				access.Open, access.Networks = open, networks
				gate()
				node(nil, "db-access", name)
				time.Sleep(time.Second)
			}

			node(nil, "db-provision", name, site.subnet())
			works(e.create, "")
			works(e.read, "kopi")
			refused("a connection without encryption", "plain", login.User)
			if e.engine != domain.EngineValkey { // Its administrator has a password of its own.
				refused("the administrator", "verify", e.admin)
			}

			allow(false, "203.0.113.0/24")
			refused("an address that is not on the list", "verify", login.User)
			allow(false, "203.0.113.0/24", me+"/32")
			works(e.read, "kopi")
			allow(false)
			refused("an empty list", "verify", login.User)

			// The list holds after a stop, and a change made meanwhile counts.
			node(nil, "suspend", name)
			allow(false, me+"/32")
			refused("a suspended database", "verify", login.User)
			node(nil, "unsuspend", name, "0")
			works(e.read, "kopi")

			dump := node(nil, "db-backup", name)
			works(e.change, "")
			node(dump, "db-restore", name)
			node(nil, "web-start", name)
			works(e.read, "kopi")
			node(nil, "restart", name, "0")
			works(e.read, "kopi")

			// A second installation, such as after a move, changes nothing.
			node(nil, "db-provision", name, site.subnet())
			works(e.read, "kopi")
			node(nil, "teardown", name)
			if out, _ := exec.Command("docker", "ps", "-aq", "--filter", "name=-"+name+"$").Output(); len(out) > 0 {
				t.Fatalf("containers left behind: %s", out)
			}
		})
	}
}
