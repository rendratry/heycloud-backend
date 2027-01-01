package domain

import (
	"errors"
	"testing"
)

func code(err error) string {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestDNSRecordInput(t *testing.T) {
	for _, tc := range []struct {
		in   DNSRecordInput
		want DNSRecord
		code string
	}{
		{DNSRecordInput{"", "A", " 1.2.3.4 ", 5}, DNSRecord{Host: "@", Type: "A", Value: "1.2.3.4"}, ""},
		{DNSRecordInput{"TokoBudi.com.", "MX", "Mail.Example.com.", 5}, DNSRecord{Host: "@", Type: "MX", Value: "mail.example.com", Priority: 5}, ""},
		{DNSRecordInput{"google._domainkey.tokobudi.com", "TXT", `"v=DKIM1; p=AB" "CD"`, 0}, DNSRecord{Host: "google._domainkey", Type: "TXT", Value: "v=DKIM1; p=ABCD"}, ""},
		{DNSRecordInput{"s1._domainkey", "CNAME", "s1._domainkey.mail.net", 0}, DNSRecord{Host: "s1._domainkey", Type: "CNAME", Value: "s1._domainkey.mail.net"}, ""},
		{DNSRecordInput{"x", "AAAA", "2001:DB8::1", 0}, DNSRecord{Host: "x", Type: "AAAA", Value: "2001:db8::1"}, ""},
		{DNSRecordInput{"a b", "A", "1.2.3.4", 0}, DNSRecord{}, "invalid_record_host"},
		{DNSRecordInput{"-a", "A", "1.2.3.4", 0}, DNSRecord{}, "invalid_record_host"},
		{DNSRecordInput{"x", "A", "2001:db8::1", 0}, DNSRecord{}, "invalid_record_ip"},
		{DNSRecordInput{"x", "AAAA", "1.2.3.4", 0}, DNSRecord{}, "invalid_record_ip"},
		{DNSRecordInput{"x", "CNAME", "1.2.3.4", 0}, DNSRecord{}, "invalid_record_target"},
		{DNSRecordInput{"x", "CNAME", "x.tokobudi.com", 0}, DNSRecord{}, "invalid_record_target"},
		{DNSRecordInput{"@", "MX", "https://mail.net", 0}, DNSRecord{}, "invalid_record_target"},
		{DNSRecordInput{"@", "TXT", "a\nb", 0}, DNSRecord{}, "invalid_record_text"},
	} {
		got, err := tc.in.Record("tokobudi.com")
		if code(err) != tc.code || tc.code == "" && (err != nil || got.TTL != DNSTTL || got.ID() != tc.want.ID()) {
			t.Errorf("%+v: got %+v, %v", tc.in, got, err)
		}
	}
}

func TestZoneAdd(t *testing.T) {
	z := Zone{{Host: "@", Type: "TXT", Value: "v=spf1 -all"}, {Host: "blog", Type: "CNAME", Value: "x.net"}, {Host: "mail", Type: "A", Value: "1.1.1.1"}}
	for _, tc := range []struct {
		r    DNSRecord
		code string
	}{
		{DNSRecord{Host: "@", Type: "TXT", Value: "other"}, ""},
		{DNSRecord{Host: "mail", Type: "A", Value: "2.2.2.2"}, ""},
		{DNSRecord{Host: "mail", Type: "A", Value: "1.1.1.1"}, "record_exists"},
		{DNSRecord{Host: "@", Type: "CNAME", Value: "x.net"}, "cname_at_root"},
		{DNSRecord{Host: "mail", Type: "CNAME", Value: "x.net"}, "cname_conflict"},
		{DNSRecord{Host: "blog", Type: "TXT", Value: "x"}, "cname_conflict"},
		{DNSRecord{Host: "@", Type: "TXT", Value: "v=spf1 ~all"}, "spf_exists"},
	} {
		if got, err := z.Add(tc.r); code(err) != tc.code || err == nil && len(got) != 4 {
			t.Errorf("%+v: got %v, %v", tc.r, got, err)
		}
	}
}

func TestPointAt(t *testing.T) {
	z := Zone{{Host: "@", Type: "A", Value: "1.1.1.1"}, {Host: "www", Type: "CNAME", Value: "tokobudi.com"}, {Host: "@", Type: "MX", Value: "mail.net"},
		{Host: "blog", Type: "A", Value: "9.9.9.9"}, {Host: "old", Type: "A", Value: "1.1.1.1"}, {Host: "old", Type: "TXT", Value: "x"}}
	hosts := map[string]string{"@": "2.2.2.2", "www": "2.2.2.2"}
	got, changed := z.PointAt(hosts, []string{"old"})
	if !changed || len(got) != 5 {
		t.Fatalf("got %v", got)
	}
	for _, want := range []DNSRecord{{Host: "@", Type: "A", Value: "2.2.2.2"}, {Host: "www", Type: "A", Value: "2.2.2.2"}, z[2], z[3], z[5]} {
		if _, _, ok := got.Without(want.ID()); !ok {
			t.Errorf("%v is missing in %v", want, got)
		}
	}
	if _, changed := got.PointAt(hosts, []string{"old"}); changed {
		t.Error("changed a correct zone")
	}
}

func TestGoogleMail(t *testing.T) {
	z := Zone{{Host: "@", Type: "MX", Value: "old.net", Priority: 10}, {Host: "news", Type: "MX", Value: "old.net"}, {Host: "@", Type: "TXT", Value: "v=spf1 include:old.net -all"}, {Host: "@", Type: "A", Value: "1.1.1.1"}}
	for range 2 {
		var err error
		if z, err = z.WithGoogleMail("google-site-verification=abc"); err != nil {
			t.Fatal(err)
		}
	}
	if len(z) != 5 {
		t.Fatalf("got %v", z)
	}
	for _, want := range []DNSRecord{{Host: "@", Type: "MX", Value: "smtp.google.com", Priority: 1}, {Host: "@", Type: "TXT", Value: "v=spf1 include:_spf.google.com include:old.net -all"}, {Host: "@", Type: "TXT", Value: "google-site-verification=abc"}} {
		if _, _, ok := z.Without(want.ID()); !ok {
			t.Errorf("%v is missing in %v", want, z)
		}
	}
	if _, err := z.WithGoogleMail("abc"); code(err) != "invalid_verification" {
		t.Errorf("got %v", err)
	}
}

func TestNameservers(t *testing.T) {
	got, err := Nameservers("tokobudi.com", []string{" Ada.NS.cloudflare.com. ", "", "bob.ns.cloudflare.com", "ada.ns.cloudflare.com"})
	if err != nil || !SameNameservers(got, []string{"bob.ns.cloudflare.com", "ada.ns.cloudflare.com"}) {
		t.Errorf("got %v, %v", got, err)
	}
	for want, in := range map[string][]string{
		"nameserver_count":        {"ns1.x.net", "ns1.x.net"},
		"invalid_nameserver":      {"ns1.x.net", "1.2.3.4"},
		"nameserver_below_domain": {"ns1.tokobudi.com", "ns2.x.net"},
	} {
		if _, err := Nameservers("tokobudi.com", in); code(err) != want {
			t.Errorf("%v: got %v", in, err)
		}
	}
}
