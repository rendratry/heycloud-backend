package orchestrator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rendratry/heycloud-backend/deploy/templates"
)

// TestGuardFirewall loads the rules of guard.sh and connects from containers.
// It needs root, nftables and TEST_DOCKER=1, because the rules apply to the
// whole machine while it runs.
func TestGuardFirewall(t *testing.T) {
	if os.Getenv("TEST_DOCKER") == "" || os.Getuid() != 0 {
		t.Skip("TEST_DOCKER is not set, or not root")
	}
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if exec.Command("nft", "list", "table", "inet", "heycloud_guard").Run() == nil {
		t.Skip("this machine is a node already")
	}
	const outside, network, inside = "hc-test-outside", "hc-test-guard", "10.127.255.224/28"
	cleanup := func() {
		exec.Command("docker", "rm", "-f", outside, outside+"-site").Run()     //nolint:errcheck
		exec.Command("docker", "network", "rm", network).Run()                 //nolint:errcheck
		exec.Command("ip", "link", "del", "hctest0").Run()                     //nolint:errcheck
		exec.Command("nft", "delete", "table", "inet", "heycloud_guard").Run() //nolint:errcheck
	}
	cleanup()
	t.Cleanup(cleanup)

	// Another machine, with addresses that a provider uses inside and a public one.
	addresses := []string{"169.254.169.254", "192.168.231.1", "10.200.0.1", "203.0.113.1"}
	serve := "for p in 22 25 53 80 587; do nc -lk -p $p -e echo hello & done; wait"
	run("docker", "run", "-d", "--name", outside, "--network", "none", "alpine:3", "sh", "-c", serve)
	pid := run("docker", "inspect", "-f", "{{.State.Pid}}", outside)
	run("ip", "link", "add", "hctest0", "type", "veth", "peer", "name", "eth0", "netns", pid)
	run("ip", "addr", "add", "203.0.113.2/32", "dev", "hctest0")
	run("ip", "link", "set", "hctest0", "up")
	enter := func(args ...string) { t.Helper(); run("nsenter", append([]string{"-t", pid, "-n", "ip"}, args...)...) }
	enter("link", "set", "eth0", "up")
	for _, a := range addresses {
		enter("addr", "add", a+"/32", "dev", "eth0")
		run("ip", "route", "add", a+"/32", "dev", "hctest0", "src", "203.0.113.2")
	}
	enter("route", "add", "203.0.113.2/32", "dev", "eth0")
	enter("route", "add", "default", "via", "203.0.113.2")

	run("docker", "network", "create", "--subnet", inside, network)
	run("docker", "run", "-d", "--name", outside+"-site", "-p", "20999:80", "alpine:3", "sh", "-c", "nc -lk -p 80 -e echo hello")
	host := exec.Command("docker", "run", "--rm", "--network", "host", "--name", outside+"-host", "alpine:3", "sh", "-c", "nc -lk -p 20998 -e echo hello & nc -lk -p 19998 -e echo hello & wait")
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		exec.Command("docker", "rm", "-f", outside+"-host").Run() //nolint:errcheck
		host.Wait()                                               //nolint:errcheck
	})

	targets := []string{}
	for _, a := range addresses {
		for _, port := range []string{"22", "25", "53", "80", "587"} {
			targets = append(targets, a+" "+port)
		}
	}
	// 203.0.113.2 is this machine: a service of its own, one that only answers
	// on the ports of databases, and a published website.
	targets = append(targets, "203.0.113.2 19998", "203.0.113.2 20998", "203.0.113.2 20999")
	reachable := func(network string) map[string]bool {
		t.Helper()
		script := ""
		for _, target := range targets {
			script += "[ \"$(nc -w 2 " + target + " </dev/null 2>/dev/null)\" = hello ] && echo " + target + ";"
		}
		out := map[string]bool{}
		for line := range strings.Lines(run("docker", "run", "--rm", "--network", network, "alpine:3", "sh", "-c", script+"true")) {
			out[strings.TrimSpace(line)] = true
		}
		return out
	}
	before := map[string]map[string]bool{network: reachable(network), "bridge": reachable("bridge")}
	for name, open := range before {
		for _, target := range targets {
			if !open[target] {
				t.Errorf("without rules %s must be reachable from %s, or this test proves nothing", target, name)
			}
		}
	}

	dir := t.TempDir()
	script, _ := templates.FS.ReadFile("guard.sh")
	for name, content := range map[string]string{"guard.sh": string(script), "containers": "", "pools": "203.0.113.77\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Twice, like every five minutes on a node.
	for range 2 {
		cmd := exec.Command("sh", "./guard.sh")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "done") {
			t.Fatalf("guard.sh: %v: %s", err, out)
		}
	}
	for name := range before {
		open := reachable(name)
		for _, target := range targets {
			address, port, _ := strings.Cut(target, " ")
			want := port == "53" || address == "203.0.113.1" && port != "25"
			switch port {
			case "20998", "20999":
				want = true
			case "19998": // Git and Caddy run on "bridge", and clients never do
				want = name == "bridge"
			}
			if open[target] != want {
				t.Errorf("%s from %s: reachable %v, want %v", target, name, open[target], want)
			}
		}
	}
}
