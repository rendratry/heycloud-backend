package orchestrator

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
)

// TestEngines runs node.sh against real servers of every engine. Set
// TEST_DOCKER=1 on a machine with Docker to run it.
func TestEngines(t *testing.T) {
	if os.Getenv("TEST_DOCKER") == "" {
		t.Skip("TEST_DOCKER is not set")
	}
	sql := func(login domain.DatabaseLogin, client string) []string {
		return []string{client, "-h", login.Host, "-u", login.User, "-p" + login.Password, "-N", login.Name}
	}
	const (
		create    = "CREATE TABLE t (id INT PRIMARY KEY, body TEXT); INSERT INTO t VALUES (1, 'kopi susu');"
		read      = "SELECT body FROM t WHERE id = 1;"
		change    = "UPDATE t SET body = 'teh' WHERE id = 1;"
		insert    = "INSERT INTO t VALUES (2, 'gula');"
		empty     = "DELETE FROM t WHERE id >= 100;"
		fillMySQL = "SET SESSION cte_max_recursion_depth = 40000; INSERT INTO t WITH RECURSIVE n (i) AS (SELECT 100 UNION ALL SELECT i + 1 FROM n WHERE i < 30000) SELECT i, REPEAT('x', 1000) FROM n;"
	)
	for i, e := range []struct {
		engine string
		client func(domain.DatabaseLogin) []string
		// Client statements, sent on stdin.
		create, read, change, fill, insert, empty, escalate string
	}{
		{domain.EngineMySQL, func(l domain.DatabaseLogin) []string { return sql(l, "mysql") },
			create, read, change, fillMySQL, insert, empty, "CREATE USER other;"},
		{domain.EngineMariaDB, func(l domain.DatabaseLogin) []string { return sql(l, "mariadb") },
			create, read, change, strings.Replace(fillMySQL, "cte_max_recursion_depth", "max_recursive_iterations", 1), insert, empty, "CREATE USER other;"},
		{domain.EnginePostgreSQL, func(l domain.DatabaseLogin) []string { return []string{"psql", "-qAt", "-v", "ON_ERROR_STOP=1", l.URL} },
			"CREATE EXTENSION pgcrypto; CREATE SCHEMA toko; CREATE TABLE toko.s (id SERIAL);" + create, read, change,
			"INSERT INTO t SELECT i, repeat(md5(i::text), 32) FROM generate_series(100, 30000) i;", insert, empty, "CREATE ROLE other;"},
		{domain.EngineValkey, func(l domain.DatabaseLogin) []string {
			return []string{"valkey-cli", "--no-auth-warning", "-u", l.URL}
		},
			"SET t:1 'kopi susu'", "GET t:1", "SET t:1 teh",
			`EVAL "for i = 1, 40000 do redis.call('HSET', KEYS[1], i, string.rep('x', 1000)) end" 1 big`, "SET t:2 gula", "DEL big", "CONFIG SET maxmemory 0"},
	} {
		t.Run(e.engine, func(t *testing.T) {
			t.Parallel()
			id := int64(990_000 + i)
			const limitMB = 24
			site := Site{DeploymentID: id, Template: domain.TemplateDockerApp, RepoOrImage: "nginx:alpine", Port: 80, RAMMB: 64, CPU: 1,
				Database: &Database{Engine: e.engine, Password: "PASSWORD234", RootPassword: "ROOT567", RAMMB: 512, CPU: 1, LimitMB: limitMB}}
			compose, err := renderCompose(site)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			dir := fmt.Sprintf("%s/sites/%d", root, id)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/compose.yml", []byte(compose), 0o600); err != nil {
				t.Fatal(err)
			}
			body, _ := templates.FS.ReadFile("node.sh")
			script := strings.Replace(string(body), "ROOT=/opt/heycloud", "ROOT="+root, 1)
			node := func(stdin []byte, args ...string) ([]byte, error) {
				cmd := exec.Command("sh", append([]string{"-c", script, "node.sh"}, args...)...)
				var out, stderr bytes.Buffer
				cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &stderr
				err := cmd.Run()
				if err != nil {
					err = fmt.Errorf("%s: %w: %s", args[0], err, stderr.String())
				}
				return out.Bytes(), err
			}
			must := func(out []byte, err error) string {
				t.Helper()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return strings.TrimSpace(string(out))
			}
			name, network, container := fmt.Sprint(id), fmt.Sprintf("hc-net-%d", id), fmt.Sprintf("hc-db-%d", id)
			t.Cleanup(func() {
				exec.Command("docker", "compose", "-f", dir+"/compose.yml", "down", "--volumes").Run() //nolint:errcheck
				exec.Command("docker", "network", "rm", network).Run()                                 //nolint:errcheck
			})
			must(exec.Command("docker", "network", "create", "--subnet", site.subnet(), network).CombinedOutput())

			// The client's view: its own login, over the network.
			login := domain.NewDatabaseLogin(e.engine, site.Database.Password)
			as := func(statement string) ([]byte, error) {
				cmd := exec.Command("docker", append([]string{"exec", "-i", container}, e.client(login)...)...)
				cmd.Stdin = strings.NewReader(statement + "\n")
				out, err := cmd.CombinedOutput()
				// valkey-cli reports success for a refused command from stdin.
				if refused := bytes.Contains(out, []byte("NOPERM")) || bytes.Contains(out, []byte("OOM")); err == nil && refused {
					err = errors.New("refused")
				}
				return out, err
			}
			has := func(want string) {
				t.Helper()
				if got := must(as(e.read)); !strings.HasSuffix(got, want) {
					t.Fatalf("got %q, want %q", got, want)
				}
			}
			checkAt := func(limitMB, over int) {
				t.Helper()
				var out string
				for range 15 {
					out = must(node(nil, "db-check", fmt.Sprintf("%d:%d", id, limitMB)))
					var gotID, used, got int
					if n, _ := fmt.Sscanf(out[strings.LastIndex(out, "\n")+1:], "db %d %d %d", &gotID, &used, &got); n == 3 && got == over && (used > limitMB) == (over == 1) {
						return
					}
					time.Sleep(time.Second)
				}
				t.Fatalf("got %q, want over = %d", out, over)
			}

			check := func(over int) {
				t.Helper()
				checkAt(limitMB, over)
			}

			must(node(nil, "db-export", name)) // Starts the server.
			must(as(e.create))
			if out, err := as(e.escalate); err == nil {
				t.Fatalf("the client must not be an administrator: %s", out)
			}

			dump, err := node(nil, "db-backup", name)
			must(nil, err)
			must(as(e.change))
			has("teh")
			if e.engine == domain.EngineValkey {
				if _, err := node(dump[:len(dump)/2], "db-restore", name); err == nil {
					t.Fatal("a cut off dump must fail")
				}
				has("teh")
			}
			must(node(dump, "db-restore", name))
			has("kopi susu")

			check(0)
			as(e.fill) //nolint:errcheck // Valkey refuses the last part.
			check(1)
			if out, err := as(e.insert); err == nil {
				t.Fatalf("a full database must refuse new data: %s", out)
			}
			has("kopi susu")
			must(as(e.empty))
			check(0)
			must(as(e.insert))

			// An unpaid database gets a limit that nothing fits in.
			checkAt(-1, 1)
			if out, err := as(e.change); err == nil {
				t.Fatalf("an unpaid database must refuse changes: %s", out)
			}
			has("kopi susu")
			check(0)
			must(as(e.change))
			must(node(dump, "db-restore", name))

			// A restart keeps the data, and a second start changes nothing.
			must(exec.Command("docker", "restart", container).CombinedOutput())
			must(node(nil, "db-export", name))
			has("kopi susu")
		})
	}
}
