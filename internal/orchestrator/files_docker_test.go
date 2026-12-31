package orchestrator

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
)

// fileNode is a node.sh with folders of its own and one application.
type fileNode struct {
	t    *testing.T
	root string
	id   string
	port string
}

func (n fileNode) run(stdin []byte, args ...string) (string, error) {
	body, _ := templates.FS.ReadFile("node.sh")
	script := strings.Replace(string(body), "ROOT=/opt/heycloud", "ROOT="+n.root, 1)
	// The test has no Caddy to configure, and must not change this machine.
	script = strings.NewReplacer("CADDY=heycloud-caddy\n", "CADDY=heycloud-caddy-test\n", "    activate_config\n", "", "    ensure_caddy\n", "", "    install_mount_unit\n", "").Replace(script)
	cmd := exec.Command("sh", append([]string{"-c", script, "node.sh"}, args...)...)
	var out, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &stderr
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", args[0], err, stderr.String())
	}
	return out.String(), err
}

func (n fileNode) must(out string, err error) string {
	n.t.Helper()
	if err != nil {
		n.t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(out)
}

func (n fileNode) build(dockerfile string) {
	n.t.Helper()
	cmd := exec.Command("docker", "build", "-q", "-t", "hc-app-"+n.id, "-")
	cmd.Stdin = strings.NewReader(dockerfile)
	out, err := cmd.CombinedOutput()
	n.must(string(out), err)
}

func (n fileNode) deploy(limitMB int, folders ...string) (string, error) {
	n.t.Helper()
	var id int64
	fmt.Sscan(n.id, &id) //nolint:errcheck
	compose, err := renderCompose(Site{DeploymentID: id, Template: domain.TemplateGitApp, Port: 80, RAMMB: 64, CPU: 1, Files: &Files{}})
	if err != nil {
		n.t.Fatal(err)
	}
	dir := n.root + "/sites/" + n.id
	os.MkdirAll(dir, 0o755) //nolint:errcheck
	if err := os.WriteFile(dir+"/compose.yml", []byte(compose), 0o600); err != nil {
		n.t.Fatal(err)
	}
	// "image" only pulls, and the image is here already.
	return n.run(nil, append([]string{"provision", n.id, "10.127.9.0/28", "80", "image", "", fmt.Sprint(limitMB)}, folders...)...)
}

func (n fileNode) in(script string) (string, error) {
	out, err := exec.Command("docker", "exec", "hc-site-"+n.id, "sh", "-c", script).CombinedOutput()
	return string(out), err
}

// TestKeptFiles runs node.sh against real containers and file systems. Set
// TEST_DOCKER=1 on a machine with Docker, as root, to run it.
func TestKeptFiles(t *testing.T) {
	if os.Getenv("TEST_DOCKER") == "" {
		t.Skip("TEST_DOCKER is not set")
	}
	if out, err := exec.Command("docker", "run", "-d", "--name", "heycloud-caddy-test", "caddy:2-alpine").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	n := fileNode{t: t, root: t.TempDir(), id: "990100"}
	other := fileNode{t: t, root: t.TempDir(), id: "990100"}
	// Waiting for the port goes through Caddy.
	os.MkdirAll(n.root+"/caddy/sites", 0o755) //nolint:errcheck
	t.Cleanup(func() {
		for _, node := range []fileNode{n, other} {
			node.run(nil, "teardown", n.id) //nolint:errcheck
		}
		exec.Command("docker", "rm", "-f", "heycloud-caddy-test").Run() //nolint:errcheck
	})

	version := func(v string) string {
		return `FROM caddy:2-alpine
WORKDIR /app
RUN mkdir -p uploads/sub && echo ` + v + ` >code && echo ` + v + ` >uploads/logo && echo ` + v + ` >uploads/sub/` + v + ` && ln -s logo uploads/link-` + v + ` && chown -R 1000:1000 uploads
VOLUME /var/lib/thing
USER 1000
CMD ["caddy", "file-server", "--listen", ":80"]
`
	}
	n.build(version("one"))
	n.must(n.deploy(64, "+/data", "+storage/app", "?uploads", "?media"))
	n.must(n.in("echo foto >uploads/foto && echo x >/data/x && echo y >storage/app/y && rm uploads/link-one && ln -s /etc uploads/evil && echo own >uploads/logo"))
	usage := n.must(n.run(nil, "files-check", n.id))
	if !strings.HasSuffix(usage, "/data /app/storage/app /app/uploads /var/lib/thing") {
		t.Fatalf("got %q", usage)
	}

	n.build(version("two"))
	n.must(n.deploy(64, "+/data", "+storage/app", "?uploads", "?media"))
	want := "two foto x y own two one"
	read := "echo $(cat code uploads/foto /data/x storage/app/y uploads/logo uploads/sub/two uploads/sub/one)"
	if got := n.must(n.in(read)); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	n.must(n.in("test $(stat -c %u uploads/sub/two) = 1000 && test -L uploads/link-two && test -L uploads/evil"))

	// Files, folders with code and folders of the system.
	for _, folder := range []string{"+code", "+/app", "+/app/."} {
		if out, err := n.deploy(64, folder); folder != "+/app/." && (err == nil || !strings.Contains(out, "@client")) {
			t.Fatalf("%s: got %v: %s", folder, err, out)
		}
	}
	n.must(n.deploy(64, "+/data", "+storage/app", "+uploads", "+/etc"))
	if usage = n.must(n.run(nil, "files-check", n.id)); strings.Contains(usage, "/etc") {
		t.Fatalf("got %q", usage)
	}
	// The link in uploads must not lead to the server.
	n.must(n.deploy(64, "+/data", "+storage/app", "+uploads", "+uploads/evil"))
	n.must(n.in("test ! -e uploads/evil/shadow || test ! -s uploads/evil/shadow"))
	if out := n.must(n.in("ls uploads/evil/")); strings.Contains(out, "docker") {
		t.Fatalf("the application sees the server: %s", out)
	}
	n.must(n.deploy(64, "+/data", "+storage/app", "+uploads"))

	// The limit is hard, and deleting works when it is reached.
	if out, err := n.in("dd if=/dev/zero of=/data/big bs=1M count=200"); err == nil || !strings.Contains(out, "No space") {
		t.Fatalf("got %v: %s", err, out)
	}
	n.must(n.in("rm /data/big"))
	if out, err := n.deploy(256, "+/data", "+storage/app", "+uploads"); strings.Contains(out, "Permission denied to resize") {
		os.Truncate(n.root+"/files/"+n.id+".img", 100<<20)                                           //nolint:errcheck
		exec.Command("sh", "-c", "losetup -c $(findmnt -no SOURCE "+n.root+"/files/"+n.id+")").Run() //nolint:errcheck
		t.Log("not tested: growing needs CAP_SYS_RESOURCE, which some cloud sandboxes take from root")
	} else {
		n.must(out, err)
		n.must(n.in("dd if=/dev/zero of=/data/big bs=1M count=200 && rm /data/big"))
	}

	// A backup, a restore, and the check for changes.
	state := n.must(n.run(nil, "files-state", n.id))
	saved, err := n.run(nil, "files-backup", n.id)
	n.must("", err)
	if again := n.must(n.run(nil, "files-state", n.id)); again != state {
		t.Fatal("nothing changed")
	}
	n.must(n.in("echo lain >uploads/foto; echo new >uploads/new"))
	if again := n.must(n.run(nil, "files-state", n.id)); again == state {
		t.Fatal("the files changed")
	}
	if _, err := n.run([]byte(saved[:len(saved)/2]), "files-import", n.id, "64"); err == nil {
		t.Fatal("a cut off backup must fail")
	}
	n.must(n.run([]byte(saved), "files-import", n.id, "64"))
	n.must(n.run(nil, "restart", n.id, "80"))
	if got := n.must(n.in(read)); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	n.must(n.in("test ! -e uploads/new && test $(stat -c %u uploads/foto) = 1000"))

	// The same files on another node.
	moved, err := n.run(nil, "files-export", n.id)
	n.must("", err)
	other.must(other.run([]byte(moved), "files-import", n.id, "64"))
	if got, _ := os.ReadFile(other.root + "/files/" + n.id + "/app%uploads/foto"); string(got) != "foto\n" {
		t.Fatalf("got %q", got)
	}

	// After a reboot the files come back before the application does.
	mountpoint := n.root + "/files/" + n.id
	exec.Command("umount", mountpoint).Run() //nolint:errcheck
	if out, err := exec.Command("docker", "start", "hc-site-"+n.id).CombinedOutput(); err == nil {
		t.Fatalf("an application must not start without its files: %s", out)
	}
	n.must(n.run(nil, "files-check", n.id))
	if got := n.must(n.in(read)); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	n.must(n.run(nil, "teardown", n.id))
	if left, _ := os.ReadDir(n.root + "/files"); len(left) != 1 { // the lock
		t.Fatalf("left %v", left)
	}
}
