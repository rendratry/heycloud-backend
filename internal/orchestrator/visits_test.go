package orchestrator

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/deploy/templates"
)

const phone = "Mozilla/5.0 (Linux; Android 15; CUBOT P80) AppleWebKit/537.36 Chrome/143.0 Mobile Safari/537.36"

type visit struct {
	site, ip, browser, kind, method string
	status                          int
	headers                         map[string]string
	at                              time.Time
}

// line is what Caddy writes for a visit.
func (v visit) line() string {
	asked := map[string][]string{"User-Agent": {v.browser}, "Accept": {"text/html,*/*"}}
	for k, h := range v.headers {
		asked[k] = []string{h}
	}
	b, _ := json.Marshal(map[string]any{
		"ts": float64(v.at.UnixMilli()) / 1000, "logger": "http.log.access.site-" + v.site, "status": v.status,
		"request":      map[string]any{"remote_ip": v.ip, "method": v.method, "headers": asked},
		"resp_headers": map[string]any{"Content-Type": []string{v.kind}},
	})
	return string(b) + "\n"
}

// TestVisits runs visits.py on logs with everything that must not count.
func TestVisits(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	logs, state := t.TempDir(), t.TempDir()
	body, _ := templates.FS.ReadFile("visits.py")
	script := filepath.Join(t.TempDir(), "visits.py")
	if err := os.WriteFile(script, body, 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(name string, lines ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(logs, name), []byte(strings.Join(lines, "")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// run counts what is logged, then stops like docker stop does.
	run := func() map[string]map[string][2]int {
		t.Helper()
		os.Remove(filepath.Join(state, "report.json"))
		cmd := exec.Command(python, script, logs, state)
		var output strings.Builder
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		for range 100 {
			if raw, err = os.ReadFile(filepath.Join(state, "report.json")); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		cmd.Process.Signal(syscall.SIGTERM) //nolint:errcheck
		if waitErr := cmd.Wait(); waitErr != nil || err != nil {
			t.Fatalf("%v %v %s", waitErr, err, output.String())
		}
		var out map[string]map[string][2]int
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if _, err := parseVisits(raw); err != nil {
			t.Fatal(err)
		}
		return out
	}

	wib := time.FixedZone("WIB", 7*3600)
	evening := time.Date(2026, 12, 30, 23, 59, 0, 0, wib)
	day := func(n int) string { return fmt.Sprint(time.Date(2026, 12, n, 0, 0, 0, 0, wib).UnixMilli()) }
	page := visit{site: "7", ip: "192.0.2.1", browser: phone, kind: "text/html; charset=utf-8", method: "GET", status: 200, at: evening}
	with := func(change func(*visit)) string {
		v := page
		change(&v)
		return v.line()
	}

	write("access-2026-12-30T23-00-00.000.log", page.line())
	write("access.log", page.line(), "not json\n", "{}\n",
		with(func(v *visit) { v.ip = "192.0.2.2" }),
		with(func(v *visit) { v.status, v.kind = 304, "" }),
		with(func(v *visit) { v.site = "8" }),
		with(func(v *visit) { v.headers = map[string]string{"Cf-Connecting-Ip": "198.51.100.9"} }),
		with(func(v *visit) { v.kind = "image/png" }),
		with(func(v *visit) { v.status = 404 }),
		with(func(v *visit) { v.method = "HEAD" }),
		with(func(v *visit) { v.browser = "curl/8.9" }),
		with(func(v *visit) { v.browser = "Mozilla/5.0 (compatible; Googlebot/2.1)" }),
		with(func(v *visit) { v.headers = map[string]string{"Sec-Purpose": "prefetch"} }),
	)
	got := run()
	if got[day(30)]["7"] != [2]int{3, 5} || got[day(30)]["8"] != [2]int{1, 1} {
		t.Fatalf("got %v", got)
	}
	left, _ := filepath.Glob(logs + "/*")
	if info, err := os.Stat(logs + "/access.log"); err != nil || info.Size() != 0 || len(left) != 1 {
		t.Fatalf("logs must be emptied, found %v", left)
	}
	saved, _ := os.ReadFile(state + "/state.json")
	if strings.Contains(string(saved), "192.0.2") {
		t.Fatal("an address was kept")
	}

	// The same visitor after a restart, and again on the next day.
	write("access.log", page.line(), with(func(v *visit) { v.at = evening.Add(2 * time.Minute) }))
	got = run()
	if got[day(30)]["7"] != [2]int{3, 6} || got[day(31)]["7"] != [2]int{1, 1} {
		t.Fatalf("got %v", got)
	}
	// Old days are dropped.
	write("access.log", with(func(v *visit) { v.at = evening.AddDate(0, 0, 8) }))
	if got = run(); len(got) != 2 || got[day(30)] != nil {
		t.Fatalf("got %v", got)
	}
}
