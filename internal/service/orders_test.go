package service

import (
	"testing"
	"time"
)

func TestAddMonthsClampsToMonthEnd(t *testing.T) {
	for _, c := range []struct{ from, want string }{
		{"2026-01-31", "2026-02-28"}, {"2028-01-31", "2028-02-29"}, {"2026-01-15", "2026-02-15"}, {"2026-12-31", "2027-01-31"},
	} {
		from, _ := time.Parse(time.DateOnly, c.from)
		if got := addMonths(from, 1).Format(time.DateOnly); got != c.want {
			t.Errorf("%s: got %s, want %s", c.from, got, c.want)
		}
	}
}

func TestInputPatterns(t *testing.T) {
	for _, c := range []struct {
		name  string
		match func(string) bool
		good  []string
		bad   []string
	}{
		{"image", imagePattern.MatchString,
			[]string{"nginx", "nginx:alpine", "ghcr.io/acme/app:1.2", "localhost:5000/app", "acme/app"},
			[]string{"", "nginx; rm -rf /", "$(id)", "-v/:/host", "nginx alpine", "${HOME}", "a\nb"}},
		{"repo", repoPattern.MatchString,
			[]string{"https://github.com/acme/site", "https://gitlab.com/a/b.git"},
			[]string{"http://github.com/a/b", "file:///etc", "https://user:pw@github.com/a/b", "https://127.0.0.1/a", "https://github.com/a b", "--upload-pack=x"}},
		{"domain", domainPattern.MatchString,
			[]string{"tokoku.id", "www.toko-ku.co.id"},
			[]string{"tokoku", "-a.id", "a..id", "toko.id {", "*.toko.id", "toko.id\n"}},
	} {
		for _, s := range c.good {
			if !c.match(s) {
				t.Errorf("%s must accept %q", c.name, s)
			}
		}
		for _, s := range c.bad {
			if c.match(s) {
				t.Errorf("%s must reject %q", c.name, s)
			}
		}
	}
}

func TestNormalizePhone(t *testing.T) {
	for _, in := range []string{"081234567890", "+62 812-3456-7890", "6281234567890"} {
		if got, ok := normalizePhone(in); !ok || got != "6281234567890" {
			t.Errorf("%q: got %q, %v", in, got, ok)
		}
	}
	if _, ok := normalizePhone("0211234567"); ok {
		t.Error("landlines have no WhatsApp and must be rejected")
	}
}
