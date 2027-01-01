package orchestrator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/deploy/templates"
)

// A client's repository decides what lies in the folder that the Dockerfile
// goes to, so links in it must not lead the upload elsewhere.
func TestUploadReplacesLinks(t *testing.T) {
	root := t.TempDir()
	src, secret := filepath.Join(root, "src"), filepath.Join(root, "etc")
	for _, dir := range []string{src, secret} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(src, "Dockerfile")
	for name, prepare := range map[string]string{
		"nothing":            "",
		"a file":             "echo old >Dockerfile",
		"a link to a folder": "ln -s ../etc Dockerfile",
		"a link to a file":   "ln -s ../etc/passwd Dockerfile",
		// $$ is the process that runs the upload, as a repository could guess.
		"a link with the temporary name": "ln -s ../etc/passwd Dockerfile.$$",
	} {
		cmd := exec.Command("sh", "-c", "cd "+shellQuote(src)+" && rm -rf ./Dockerfile* && { "+prepare+"\n:; } && "+uploadCommand(src, path, "644"))
		cmd.Stdin = strings.NewReader("FROM scratch")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
		info, err := os.Lstat(path)
		content, _ := os.ReadFile(path)
		if err != nil || !info.Mode().IsRegular() || string(content) != "FROM scratch" {
			t.Errorf("%s: got %v, %q, %v", name, info, content, err)
		}
		if files, _ := os.ReadDir(secret); len(files) != 0 {
			t.Fatalf("%s: the upload wrote %s outside the folder", name, files[0].Name())
		}
	}
}

func TestMainFilesAreLimited(t *testing.T) {
	b := limitedBuffer{max: 10}
	if _, err := b.Write([]byte("12345678")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("901")); err == nil || b.Len() != 8 {
		t.Errorf("must refuse more than the limit, has %d bytes", b.Len())
	}
}

// TestCloneLimits needs TEST_DOCKER=1. The limit is 8 MB here instead of 1 GB.
func TestCloneLimits(t *testing.T) {
	if os.Getenv("TEST_DOCKER") == "" {
		t.Skip("TEST_DOCKER is not set")
	}
	root := t.TempDir()
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for repo, fill := range map[string]string{
		"small": "echo hello >index.html; for i in 1 2 3; do echo 'x' >next.config.$i; done; echo 'module.exports={}' >next.config.js",
		"file":  "head -c 20000000 /dev/urandom >big",
		// Small to download, and large once it is written out.
		"many": "for i in $(seq 40); do yes line$i | head -c 1000000 >f$i; done",
	} {
		run("sh", "-c", "mkdir -p "+root+"/git/"+repo+" && cd "+root+"/git/"+repo+" && git init -q && { "+fill+"; } && git add . && git -c user.name=t -c user.email=t@example.com commit -qm x")
	}
	// The clone runs in a container, so it needs an address of this machine.
	gateway := run("docker", "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", "bridge")
	server := exec.Command(run("git", "--exec-path")+"/git-daemon", "--export-all", "--base-path="+root+"/git", "--listen="+gateway, "--port=29418", "--reuseaddr")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		server.Process.Kill() //nolint:errcheck
		server.Wait()         //nolint:errcheck
	})
	time.Sleep(time.Second)
	address := "git://" + gateway + ":29418/"

	body, _ := templates.FS.ReadFile("node.sh")
	script := strings.NewReplacer("ROOT=/opt/heycloud", "ROOT="+root, "MAX_REPO_MB=1024", "MAX_REPO_MB=8").Replace(string(body))
	node := func(args ...string) (string, int) {
		cmd := exec.Command("sh", append([]string{"-c", script, "node.sh"}, args...)...)
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	run("mkdir", "-p", root+"/sites/990300")
	run("git", "-C", root+"/git/small", "branch", "fitur/baru")
	// Whatever happens, the token for the repository must not stay.
	token := root + "/sites/990300/git.env"
	fetch := func(source string) (string, int) {
		t.Helper()
		if err := os.WriteFile(token, []byte(gitEnv("secret")), 0o600); err != nil {
			t.Fatal(err)
		}
		out, code := node("fetch", "990300", source)
		if _, err := os.Stat(token); !os.IsNotExist(err) {
			t.Errorf("%s: the token must be gone", source)
		}
		if strings.Contains(out, "secret") {
			t.Errorf("%s: the log shows the token", source)
		}
		return out, code
	}
	if out, code := fetch(address + "small#fitur/baru"); code != 0 {
		t.Errorf("a branch: %d: %s", code, out)
	}
	if _, code := fetch(address + "small#missing"); code != 21 {
		t.Errorf("a missing branch: %d", code)
	}
	if out, code := node("fetch", "990300", address+"small"); code != 0 {
		t.Fatalf("a normal repository: %d: %s", code, out)
	}
	if out, code := node("main-files", "990300"); code != 0 || !strings.Contains(out, "module.exports") || strings.Contains(out, "\nx\n") {
		t.Errorf("only known settings of Next.js are read: %d", code)
	}
	for _, repo := range []string{"file", "many"} {
		out, code := fetch(address + repo)
		if code != 21 {
			t.Errorf("%s: a repository over the limit got %d: %s", repo, code, out)
		}
		if _, err := os.Stat(root + "/sites/990300/src"); !os.IsNotExist(err) {
			t.Errorf("%s: the files must be gone", repo)
		}
	}
	if out, code := node("update-check", "990300", "build", address+"small"); code != 0 || !strings.Contains(out, "latest=") {
		t.Errorf("update-check: %d: %s", code, out)
	}
}
