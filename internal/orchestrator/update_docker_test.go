package orchestrator

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
)

// TestUpdateKeepsServing runs node.sh against real containers while a visitor
// keeps loading the page: no request may fail, whether the update works or not.
// Set TEST_DOCKER=1 on a machine with Docker, where nothing uses port 80.
func TestUpdateKeepsServing(t *testing.T) {
	if os.Getenv("TEST_DOCKER") == "" {
		t.Skip("TEST_DOCKER is not set")
	}
	const id = 990_200
	host := "update.localhost"
	// The rootless port would hide failures, so visitors go through Caddy.
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if exec.Command("docker", "inspect", "heycloud-caddy").Run() == nil {
		t.Skip("this machine is a node already")
	}
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		os.MkdirAll(root+path[:strings.LastIndex(path, "/")], 0o755) //nolint:errcheck
		if err := os.WriteFile(root+path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := templates.FS.ReadFile("node.sh")
	script := strings.Replace(string(body), "ROOT=/opt/heycloud", "ROOT="+root, 1)
	node := func(args ...string) (string, int) {
		cmd := exec.Command("sh", append([]string{"-c", script, "node.sh"}, args...)...)
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	// Versions of an app, under one tag like a client would publish them.
	const image = "hc-test-update"
	build := func(version, command string) {
		t.Helper()
		cmd := exec.Command("docker", "build", "-q", "-t", image, "-")
		cmd.Stdin = strings.NewReader("FROM nginx:alpine\nRUN echo " + version + " >/usr/share/nginx/html/index.html\n" + command)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %v: %s", err, out)
		}
	}
	s := Site{DeploymentID: id, Template: domain.TemplateGitApp, Port: 80, RAMMB: 64, CPU: 1, Hosts: []string{host}}
	dir := fmt.Sprintf("/sites/%d", id)
	conf, _ := renderSiteCaddy(s, false)
	conf = strings.Replace(conf, host, "http://"+host, 1) // no certificate here
	put := func(file string) {
		compose, err := renderCompose(s)
		if err != nil {
			t.Fatal(err)
		}
		write(dir+"/"+file, strings.Replace(compose, "hc-app-990200", image, 1))
		write(fmt.Sprintf("/caddy/sites/%d.caddy.new", id), conf)
	}
	caddyfile, _ := renderConfig("Caddyfile.tmpl", map[string]any{"Email": ""})
	write("/caddy/Caddyfile", caddyfile)
	t.Cleanup(func() {
		node("teardown", fmt.Sprint(id))
		exec.Command("docker", "rm", "-f", "heycloud-caddy").Run() //nolint:errcheck
		exec.Command("docker", "rmi", "-f", image).Run()           //nolint:errcheck
	})
	// The image is local, so the step that fetches it is left out.
	script = strings.Replace(script, `(fetch_app "$4" "$5")`, `echo "$VERSION" >"$DIR/version.new"`, 1)

	build("one", "")
	put("compose.yml")
	provision := strings.Replace(script, `fetch_app "$5" "$6"`, `echo one >"$DIR/version.new"`, 1)
	cmd := exec.Command("sh", "-c", provision, "node.sh", "provision", fmt.Sprint(id), s.subnet(), "80", "build", "", "64", "+/srv/files")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("provision: %v: %s", err, out)
	}

	get := func() (string, error) {
		req, _ := http.NewRequest("GET", "http://127.0.0.1/", nil)
		req.Host = host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		text, err := io.ReadAll(res.Body)
		if err == nil && res.StatusCode != 200 {
			err = fmt.Errorf("status %d", res.StatusCode)
		}
		return strings.TrimSpace(string(text)), err
	}
	// A Caddy that was just installed notices its first network within 5 seconds.
	for range 20 {
		if _, err := get(); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got, err := get(); err != nil || got != "one" {
		t.Fatalf("got %q, %v", got, err)
	}

	docker("exec", "hc-site-990200", "sh", "-c", "echo foto >/srv/files/kopi.txt")

	var requests, failures atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			requests.Add(1)
			if _, err := get(); err != nil {
				failures.Add(1)
				t.Errorf("a visitor got %v", err)
			}
		}
	}()
	for _, step := range []struct {
		version, command string
		code             int
		page, folder     string
	}{
		{"two", "", 0, "two", "+/srv/files"},
		{"errors", `RUN printf 'server { listen 80; return 500; }' >/etc/nginx/conf.d/default.conf`, 29, "two", "+/srv/files"},
		{"crash", `CMD ["sh", "-c", "nginx; sleep 3; exit 1"]`, 27, "two", "+/srv/files"},
		{"badfolder", `WORKDIR /srv/files`, 28, "two", "+/srv/files"},
		{"three", "", 0, "three", "+/srv/files"},
	} {
		os.Setenv("VERSION", step.version) //nolint:errcheck
		build(step.version, step.command)
		put("compose.new.yml")
		out, code := node("update", fmt.Sprint(id), "80", "build", "", host, "64", step.folder)
		if code != step.code {
			t.Fatalf("%s: got exit code %d, want %d:\n%s", step.version, code, step.code, out)
		}
		if got, err := get(); err != nil || got != step.page {
			t.Fatalf("%s: got %q, %v", step.version, got, err)
		}
		if got := docker("ps", "-a", "--filter", "name=hc-site-990200", "--format", "{{.Names}} {{.State}}"); got != "hc-site-990200 running" {
			t.Fatalf("%s: unexpected containers %q", step.version, got)
		}
		if kept, _ := os.ReadFile(root + dir + "/version"); strings.TrimSpace(string(kept)) != step.page {
			t.Fatalf("%s: version is %q", step.version, kept)
		}
		if got := docker("exec", "hc-site-990200", "cat", "/srv/files/kopi.txt"); got != "foto" {
			t.Fatalf("%s: a kept file is now %q", step.version, got)
		}
		if kept, _ := os.ReadFile(root + dir + "/files.yml"); !strings.Contains(string(kept), "/srv/files") {
			t.Fatalf("%s: the list of kept folders is %q", step.version, kept)
		}
		// Everything else on the node still finds the container.
		if step.code == 0 {
			if out, code := node("configure", fmt.Sprint(id)); code == 0 {
				t.Fatalf("no configuration was waiting: %s", out)
			}
		}
	}
	close(stop)
	<-done
	t.Logf("%d requests, %d failed", requests.Load(), failures.Load())

	if out, code := node("restart", fmt.Sprint(id), "80"); code != 0 {
		t.Fatalf("restart: %s", out)
	}
	put("compose.yml")
	cmd = exec.Command("sh", "-c", provision, "node.sh", "provision", fmt.Sprint(id), s.subnet(), "80", "build", "", "64", "+/srv/files")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("provision after an update: %v: %s", err, out)
	}
	if got := docker("ps", "-a", "--filter", "name=hc-site-990200", "--format", "{{.Names}} {{.State}}"); got != "hc-site-990200 running" {
		t.Fatalf("unexpected containers %q", got)
	}
}
