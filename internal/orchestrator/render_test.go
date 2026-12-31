package orchestrator

import (
	"net/netip"
	"strings"
	"testing"
)

func TestRenderedFiles(t *testing.T) {
	s := Site{DeploymentID: 42, Name: `<script>alert("x")</script>`, Hosts: []string{"toko.id", "toko.heycloud.id"},
		Template: "company_profile", WhatsApp: "628123456789", RAMMB: 256, CPU: 0.5}
	compose, err := renderCompose(s)
	if err != nil || !strings.Contains(compose, "mem_limit: 256m") || !strings.Contains(compose, `image: "nginx:alpine"`) {
		t.Fatalf("%v\n%s", err, compose)
	}
	conf, err := renderSiteCaddy(s, false)
	if err != nil || !strings.HasPrefix(conf, "toko.id, toko.heycloud.id {") || !strings.Contains(conf, "reverse_proxy hc-site-42:80") {
		t.Fatalf("%v\n%s", err, conf)
	}
	conf, _ = renderSiteCaddy(s, true)
	if strings.Contains(conf, "reverse_proxy") || !strings.Contains(conf, "503") {
		t.Fatalf("a suspended site must not be proxied:\n%s", conf)
	}
	html, err := renderPage(s)
	if err != nil || strings.Contains(html, "<script>") || !strings.Contains(html, "wa.me/628123456789") {
		t.Fatalf("%v\n%s", err, html)
	}
}

func TestSubnetsDoNotOverlap(t *testing.T) {
	seen := map[string]bool{}
	for id := int64(1); id <= 5000; id++ {
		p, err := netip.ParsePrefix(Site{DeploymentID: id}.subnet())
		if err != nil || p != p.Masked() || !netip.MustParsePrefix("10.64.0.0/10").Contains(p.Addr()) || seen[p.String()] {
			t.Fatalf("bad subnet %s for %d: %v", p, id, err)
		}
		seen[p.String()] = true
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote(`a'; rm -rf / #`); got != `'a'\''; rm -rf / #'` {
		t.Fatal(got)
	}
}
