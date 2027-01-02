package orchestrator

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// TestLiveMove moves real services between two servers while they are in use.
// testdata/movenodes/run.sh makes the servers and runs it.
func TestLiveMove(t *testing.T) {
	addresses := os.Getenv("TEST_MOVE_NODES")
	if addresses == "" {
		t.Skip("TEST_MOVE_NODES is not set")
	}
	key, err := os.ReadFile(os.Getenv("TEST_MOVE_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	image := os.Getenv("TEST_MOVE_IMAGE")
	a, b, _ := strings.Cut(addresses, ",")
	target := func(ip string) Target {
		return Target{IP: ip, Port: 22, User: "root", AuthType: domain.AuthSSHKey, Credential: string(key), PinHostKey: func(string) error { return nil }}
	}
	old, next := target(a), target(b)
	for _, ip := range []string{a, b} {
		if err := waitFor(ip, key); err != nil {
			t.Fatal(err)
		}
	}
	route, err := net.Dial("udp", net.JoinHostPort(a, "9"))
	if err != nil {
		t.Fatal(err)
	}
	me := route.LocalAddr().(*net.UDPAddr).IP.String()
	route.Close()
	e := SSHExecutor{}
	// Caddy signs names under .localhost itself. SSL_CERT_FILE has its root.
	root, err := os.ReadFile(os.Getenv("SSL_CERT_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(root)

	start := func(t *testing.T, s Site) Move {
		t.Helper()
		ctx := t.Context()
		log := func(level, message string, _ bool) { t.Logf("%s %s: %s", time.Now().Format("05.000"), level, message) }
		t.Cleanup(func() {
			if os.Getenv("TEST_MOVE_KEEP") != "" {
				return
			}
			for _, n := range []Target{old, next} {
				if err := e.Teardown(context.Background(), n, s, log); err != nil {
					t.Error(err)
				}
			}
		})
		if err := e.Provision(ctx, old, s, func(level, message string, _ bool) {
			if level == "error" {
				t.Log(message)
			}
		}); err != nil {
			t.Fatal(err)
		}
		return Move{Site: s, From: old, To: next}
	}
	move := func(t *testing.T, m Move, commit func() error) (time.Duration, error) {
		t.Helper()
		log := func(level, message string, _ bool) { t.Logf("%s %s: %s", time.Now().Format("05.000"), level, message) }
		var since time.Time
		var pause time.Duration
		m.Paused = func(waiting bool) {
			if waiting {
				since = time.Now()
			} else {
				pause = time.Since(since)
			}
		}
		plan, err := e.PrepareMove(t.Context(), m, log)
		if err != nil {
			return 0, err
		}
		t.Logf("plan: %+v", plan)
		if err := e.SwitchMove(t.Context(), m, plan, commit, log); err != nil {
			return 0, err
		}
		if err := e.OpenMove(t.Context(), m, log); err != nil {
			return 0, err
		}
		return pause, e.Relay(t.Context(), m, log)
	}
	committed := func() error { return nil }
	node := func(t *testing.T, n Target, command string) string {
		t.Helper()
		out, err := shell(n.IP, key, command)
		if err != nil {
			t.Fatalf("%s: %v: %s", command, err, out)
		}
		return strings.TrimSpace(out)
	}
	running := func(t *testing.T, n Target, container string) bool {
		out, _ := shell(n.IP, key, "docker inspect -f '{{.State.Running}}' "+container)
		return strings.TrimSpace(out) == "true"
	}
	app := func(id int64, host string) Site {
		return Site{DeploymentID: id, Name: "Move", Hosts: []string{host}, Template: domain.TemplateDockerApp, RepoOrImage: image, Port: 8080, RAMMB: 256, CPU: 1,
			Database: &Database{Engine: domain.EngineMySQL, Password: "PASSWORD234", RootPassword: "PASSWORD234", RAMMB: 768, CPU: 2, LimitMB: 1024},
			Files:    &Files{LimitMB: 256, Folders: []string{"+/data"}}}
	}
	count := func(t *testing.T, n Target, id int64) (rows, files int) {
		t.Helper()
		fmt.Sscan(node(t, n, fmt.Sprintf(`docker exec -e MYSQL_PWD=PASSWORD234 hc-db-%d mysql -uroot -N -e 'SELECT COUNT(*) FROM %s.orders'`, id, domain.NewDatabaseLogin(domain.EngineMySQL, "").Name)), &rows) //nolint:errcheck
		fmt.Sscan(node(t, n, fmt.Sprintf(`docker exec hc-site-%d sh -c 'ls /data | grep -c order'`, id)), &files)                                                                                                //nolint:errcheck
		return rows, files
	}

	t.Run("application in use", func(t *testing.T) {
		m := start(t, app(7001, "move.localhost"))
		visitors := traffic(t, roots, old.IP, "move.localhost", true)
		time.Sleep(2 * time.Second)
		pause, err := move(t, m, committed)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		stored, failed, longest := visitors()
		rows, files := count(t, next, 7001)
		t.Logf("pause %s, longest wait %s, %d orders accepted, %d rows, %d files", pause, longest, stored, rows, files)
		if failed != 0 || rows != stored || files != stored {
			t.Fatalf("%d requests failed; %d orders, %d rows, %d files", failed, stored, rows, files)
		}
		if running(t, old, "hc-site-7001") || running(t, old, "hc-db-7001") {
			t.Fatal("the service still runs on the old node")
		}
		for _, ip := range []string{old.IP, next.IP} {
			if body, err := get(roots, ip, "move.localhost"); err != nil || !strings.HasPrefix(body, "hello "+me) {
				t.Fatalf("through %s: %q, %v", ip, body, err)
			}
		}
		// Repeating the last steps changes nothing.
		for _, step := range []func(context.Context, Move, LogFunc) error{e.OpenMove, e.Relay} {
			if err := step(t.Context(), m, func(string, string, bool) {}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := get(roots, old.IP, "move.localhost"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("page", func(t *testing.T) {
		m := start(t, Site{DeploymentID: 7002, Hosts: []string{"page.localhost", "www.page.localhost"}, Template: domain.TemplatePage, Page: "hello page", RAMMB: 64, CPU: 0.5})
		visitors := traffic(t, roots, old.IP, "www.page.localhost", false)
		if _, err := move(t, m, committed); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		_, failed, longest := visitors()
		t.Logf("longest wait %s", longest)
		if failed != 0 || longest > time.Second {
			t.Fatalf("%d requests failed, the longest took %s", failed, longest)
		}
	})

	// Every move changes the Caddy that the other sites use too.
	t.Run("whole server", func(t *testing.T) {
		names := []string{"one.localhost", "two.localhost", "three.localhost"}
		moves := []Move{}
		stops := []func() (int, int, time.Duration){}
		for i, host := range names {
			moves = append(moves, start(t, Site{DeploymentID: int64(7020 + i), Hosts: []string{host}, Template: domain.TemplatePage, Page: "hello " + host, RAMMB: 64, CPU: 0.5}))
		}
		for _, host := range names {
			stops = append(stops, traffic(t, roots, old.IP, host, false))
		}
		for _, m := range moves {
			if _, err := move(t, m, committed); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Second)
		for i, stop := range stops {
			_, failed, longest := stop()
			t.Logf("%s: longest wait %s", names[i], longest)
			if failed != 0 || longest > time.Second {
				t.Errorf("%s: %d requests failed, the longest took %s", names[i], failed, longest)
			}
			if body, err := get(roots, next.IP, names[i]); err != nil || body != "hello "+names[i] {
				t.Errorf("%s on the new node: %q, %v", names[i], body, err)
			}
		}
	})

	t.Run("failure goes back", func(t *testing.T) {
		m := start(t, app(7003, "back.localhost"))
		visitors := traffic(t, roots, old.IP, "back.localhost", true)
		time.Sleep(time.Second)
		broken := errors.New("no database")
		if _, err := move(t, m, func() error { return broken }); !errors.Is(err, broken) {
			t.Fatal(err)
		}
		if err := e.RevertMove(t.Context(), m, func(string, string, bool) {}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		stored, failed, longest := visitors()
		rows, files := count(t, old, 7003)
		t.Logf("longest wait %s, %d orders", longest, stored)
		if failed != 0 || rows != stored || files != stored {
			t.Fatalf("%d requests failed; %d orders, %d rows, %d files", failed, stored, rows, files)
		}
		// And then it can move after all.
		if _, err := move(t, m, committed); err != nil {
			t.Fatal(err)
		}
		if rows, files := count(t, next, 7003); rows != stored || files != stored {
			t.Fatalf("%d orders, %d rows, %d files", stored, rows, files)
		}
	})

	t.Run("suspended", func(t *testing.T) {
		m := start(t, app(7004, "closed.localhost"))
		visitors := traffic(t, roots, old.IP, "closed.localhost", true)
		time.Sleep(time.Second)
		stored, _, _ := visitors()
		quiet := func(string, string, bool) {}
		if err := e.Suspend(t.Context(), old, m.Site, quiet); err != nil {
			t.Fatal(err)
		}
		m.Suspended = true
		if _, err := move(t, m, committed); err != nil {
			t.Fatal(err)
		}
		if running(t, next, "hc-site-7004") || running(t, next, "hc-db-7004") {
			t.Fatal("a suspended service runs")
		}
		if err := e.Unsuspend(t.Context(), next, m.Site, quiet); err != nil {
			t.Fatal(err)
		}
		if rows, files := count(t, next, 7004); stored == 0 || rows != stored || files != stored {
			t.Fatalf("%d orders, %d rows, %d files", stored, rows, files)
		}
		if _, err := get(roots, old.IP, "closed.localhost"); err != nil {
			t.Fatal(err)
		}
	})

	for i, engine := range []struct{ name, write, read string }{
		{domain.EngineMySQL, `MYSQL_PWD=PASSWORD234 mysql -uroot %s -e "CREATE TABLE t (b TEXT); INSERT INTO t VALUES ('kopi')"`, `MYSQL_PWD=PASSWORD234 mysql -uroot %s -N -e "SELECT b FROM t"`},
		{domain.EngineMariaDB, `MYSQL_PWD=PASSWORD234 mariadb -uroot %s -e "CREATE TABLE t (b TEXT); INSERT INTO t VALUES ('kopi')"`, `MYSQL_PWD=PASSWORD234 mariadb -uroot %s -N -e "SELECT b FROM t"`},
		{domain.EnginePostgreSQL, `psql -U postgres -d %s -qc "CREATE TABLE t (b TEXT); INSERT INTO t VALUES ('kopi')"`, `psql -U postgres -d %s -Atc "SELECT b FROM t"`},
		{domain.EngineValkey, `valkey-cli --no-auth-warning -a PASSWORD234 --user root SET t kopi; : %s`, `valkey-cli --no-auth-warning -a PASSWORD234 --user root GET t; : %s`},
	} {
		t.Run("database "+engine.name, func(t *testing.T) {
			id, host := int64(7010+i), "db.localhost"
			_, certificate, serverKey, err := NewDatabaseTLS(host)
			if err != nil {
				t.Fatal(err)
			}
			access := &PublicAccess{Port: 29_980 + i, Open: true, Certificate: certificate, Key: serverKey}
			m := start(t, Site{DeploymentID: id, Hosts: []string{host}, Template: domain.TemplateDatabase,
				Database: &Database{Engine: engine.name, Password: "PASSWORD234", RootPassword: "PASSWORD234", RAMMB: 768, CPU: 2, LimitMB: 512, Public: access}})
			name := domain.NewDatabaseLogin(engine.name, "").Name
			container := fmt.Sprintf("docker exec hc-db-%d sh -c ", id)
			node(t, old, container+shellQuote(fmt.Sprintf(engine.write, name)))
			pause, err := move(t, m, committed)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("pause %s", pause)
			if got := node(t, next, container+shellQuote(fmt.Sprintf(engine.read, name))); got != "kopi" {
				t.Fatalf("read %q", got)
			}
			if running(t, old, fmt.Sprintf("hc-db-%d", id)) {
				t.Fatal("the old database still runs")
			}
			// The gates of both nodes lead to the same server.
			for _, ip := range []string{old.IP, next.IP} {
				if !answers(engine.name, ip, access.Port) {
					t.Fatalf("no database behind %s", ip)
				}
			}
		})
	}
}

// answers tells whether a database, and not only its gate, takes connections.
func answers(engine, ip string, port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, fmt.Sprint(port)), 5*time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second)) //nolint:errcheck
	switch engine {
	case domain.EnginePostgreSQL:
		conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}) //nolint:errcheck // asks for TLS
	case domain.EngineValkey:
		secure := tls.Client(conn, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // only its answer counts
		if secure.Handshake() != nil {
			return false
		}
		secure.Write([]byte("PING\r\n")) //nolint:errcheck
		conn = secure
	}
	n, err := conn.Read(make([]byte, 64))
	return err == nil && n > 0
}

func client(roots *x509.CertPool, ip string) *http.Client {
	// Like a browser. Over HTTP/1.1 every reload of Caddy, also for a normal
	// deployment, may close an idle connection just when a request is sent on it.
	return &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip, "443"))
		},
	}}
}

func get(roots *x509.CertPool, ip, host string) (string, error) {
	res, err := client(roots, ip).Get("https://" + host + "/")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err == nil && res.StatusCode != http.StatusOK {
		err = errors.New(res.Status)
	}
	return string(body), err
}

// traffic reads pages and places orders without a break, until the returned
// function is called.
func traffic(t *testing.T, roots *x509.CertPool, ip, host string, orders bool) func() (stored, failed int, longest time.Duration) {
	var (
		wg               sync.WaitGroup
		mu               sync.Mutex
		stop             = make(chan struct{})
		next             atomic.Int64
		stored, failures int
		longest          time.Duration
	)
	for worker := range 8 {
		wg.Go(func() {
			c := client(roots, ip)
			for {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
				}
				url, method, body := "https://"+host+"/", http.MethodGet, ""
				if orders && worker%2 == 0 {
					url, method, body = url+fmt.Sprintf("orders/%d", next.Add(1)), http.MethodPost, strings.Repeat("kopi susu ", 20)
				}
				req, _ := http.NewRequest(method, url, strings.NewReader(body))
				began := time.Now()
				res, err := c.Do(req)
				answer := ""
				if err == nil {
					text, _ := io.ReadAll(res.Body)
					res.Body.Close()
					if answer = string(text); res.StatusCode != http.StatusOK {
						err = errors.New(res.Status)
					}
				}
				mu.Lock()
				longest = max(longest, time.Since(began))
				if err != nil {
					failures++
				}
				if err != nil && failures <= 5 {
					t.Logf("%s %s %s: %v %.200s", time.Now().Format("05.000"), method, url, err, answer)
				}
				if err == nil && method == http.MethodPost {
					stored++
				}
				mu.Unlock()
			}
		})
	}
	return func() (int, int, time.Duration) {
		close(stop)
		wg.Wait()
		return stored, failures, longest
	}
}

func shell(ip string, key []byte, command string) (string, error) {
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return "", err
	}
	c, err := ssh.Dial("tcp", net.JoinHostPort(ip, "22"), &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second}) //nolint:gosec // a container on this machine
	if err != nil {
		return "", err
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	out, err := s.CombinedOutput(command)
	return string(out), err
}

func waitFor(ip string, key []byte) (err error) {
	for range 30 {
		if _, err = shell(ip, key, "docker info"); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return err
}
