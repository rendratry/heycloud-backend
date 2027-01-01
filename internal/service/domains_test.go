package service

import "testing"

func TestCleanDomain(t *testing.T) {
	for in, want := range map[string]string{
		" WWW.TokoBudi.com. ": "www.tokobudi.com", "tokobudi.co.id": "tokobudi.co.id",
		"co.id": "", "com": "", "https://tokobudi.com": "", "203.0.113.10": "", "*.tokobudi.com": "", "toko budi.com": "",
		"heycloud.id": "", "admin.heycloud.id": "", "heysite.cloud": "", "tokobudi.heysite.cloud": "", "tokobudi.com {": "", "myheycloud.id": "myheycloud.id",
	} {
		if got, err := CleanDomain(in, "heysite.cloud"); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
}

func TestDNSHost(t *testing.T) {
	for in, want := range map[string]string{
		"tokobudi.com": "@", "tokobudi.co.id": "@", "tokobudi.my.id": "@", "www.tokobudi.co.id": "www", "a.b.tokobudi.id": "a.b",
	} {
		if got := DNSHost(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}
