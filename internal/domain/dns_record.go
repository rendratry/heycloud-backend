package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

const (
	maxDNSRecords = 100
	maxTXT        = 1024

	// DNSTTL is short, so that a corrected mistake is gone after minutes.
	DNSTTL = 300
)

// DNSRecord is one record of a domain that was bought here.
type DNSRecord struct {
	// Host is relative to the domain, "@" for the domain itself.
	Host string `json:"host"`
	Type string `json:"type"`
	// Value has no final dot and no quotes.
	Value string `json:"value"`
	// Priority is only for MX.
	Priority int `json:"priority"`
	TTL      int `json:"ttl"`
}

// ID names a record by its content, because the registrar has no ids.
func (r DNSRecord) ID() string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %s %d %s", r.Host, r.Type, r.Priority, r.Value))
	return hex.EncodeToString(sum[:8])
}

func (r DNSRecord) same(o DNSRecord) bool { return r.ID() == o.ID() }

// IsAddress is true for records that decide which server visitors reach.
func (r DNSRecord) IsAddress() bool { return r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" }

func (r DNSRecord) isSPF() bool {
	return r.Type == "TXT" && (strings.EqualFold(r.Value, "v=spf1") || strings.HasPrefix(strings.ToLower(r.Value), "v=spf1 "))
}

// DNSRecordInput is a record as a client enters it.
type DNSRecordInput struct {
	Host     string `json:"host" validate:"max=253"`
	Type     string `json:"type" validate:"required,oneof=A AAAA CNAME MX TXT"`
	Value    string `json:"value" validate:"required,max=2000"`
	Priority int    `json:"priority" validate:"gte=0,lte=65535"`
}

var (
	// Names such as _dmarc and google._domainkey have an underscore.
	dnsHost     = regexp.MustCompile(`^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?(?:\.[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?)*$`)
	dnsTarget   = regexp.MustCompile(`^(?:[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	dnsTXT      = regexp.MustCompile(`^[ !#-\[\]-~]+$`)
	quotedPause = regexp.MustCompile(`"\s+"`)
)

// UnquoteTXT joins the parts of a TXT value as DNS tools write them.
func UnquoteTXT(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return value
	}
	return strings.ReplaceAll(quotedPause.ReplaceAllString(value[1:len(value)-1], ""), `\;`, ";")
}

// Record checks the input for the given domain.
func (in DNSRecordInput) Record(name string) (DNSRecord, error) {
	r := DNSRecord{Type: in.Type, TTL: DNSTTL, Value: strings.TrimSpace(in.Value)}
	// Other services often ask for the full name.
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(in.Host)), ".")
	if host == name {
		host = "@"
	}
	if host = strings.TrimSuffix(host, "."+name); host == "" {
		host = "@"
	}
	if host != "@" && (!dnsHost.MatchString(host) || len(host)+1+len(name) > 253) {
		return r, E(KindInvalid, "invalid_record_host", "host must be @ or a name such as mail or _dmarc")
	}
	r.Host = host
	full := name
	if host != "@" {
		full = host + "." + name
	}
	switch r.Type {
	case "A", "AAAA":
		ip, err := netip.ParseAddr(r.Value)
		if err != nil || ip.Zone() != "" || ip.Is4() != (r.Type == "A") || ip.Is4In6() {
			return r, E(KindInvalid, "invalid_record_ip", "value must be an address that fits the type %s", r.Type)
		}
		r.Value = ip.String()
	case "CNAME", "MX":
		r.Value = strings.TrimSuffix(strings.ToLower(r.Value), ".")
		if !dnsTarget.MatchString(r.Value) || len(r.Value) > 253 || r.Type == "CNAME" && r.Value == full {
			return r, E(KindInvalid, "invalid_record_target", "value must be another name such as mail.example.com")
		}
		if r.Type == "MX" {
			r.Priority = in.Priority
		}
	case "TXT":
		if r.Value = UnquoteTXT(r.Value); !dnsTXT.MatchString(r.Value) || len(r.Value) > maxTXT {
			return r, E(KindInvalid, "invalid_record_text", "value must be plain text of at most %d characters, without quotes inside", maxTXT)
		}
	}
	return r, nil
}

// Zone is every record of a domain.
type Zone []DNSRecord

// Add refuses records that would stop others from working.
func (z Zone) Add(r DNSRecord) (Zone, error) {
	if len(z) >= maxDNSRecords {
		return nil, E(KindConflict, "too_many_records", "a domain can have at most %d records", maxDNSRecords)
	}
	if r.Host == "@" && r.Type == "CNAME" {
		return nil, E(KindInvalid, "cname_at_root", "the domain itself cannot have a CNAME")
	}
	for _, have := range z {
		switch {
		case have.Host != r.Host:
		case have.same(r):
			return nil, E(KindConflict, "record_exists", "this record exists already")
		case have.Type == "CNAME" || r.Type == "CNAME":
			return nil, E(KindConflict, "cname_conflict", "a name with a CNAME cannot have any other record")
		case have.isSPF() && r.isSPF():
			return nil, E(KindConflict, "spf_exists", "a name can have only one SPF record, so change the existing one")
		}
	}
	return append(slices.Clone(z), r), nil
}

// Without returns the zone without the record with this id.
func (z Zone) Without(id string) (Zone, DNSRecord, bool) {
	i := slices.IndexFunc(z, func(r DNSRecord) bool { return r.ID() == id })
	if i < 0 {
		return z, DNSRecord{}, false
	}
	return slices.Delete(slices.Clone(z), i, i+1), z[i], true
}

// PointAt leads hosts to the given servers, and drops the addresses of the
// hosts in remove. Another address on the same name would take part of the
// visitors. All other records stay.
func (z Zone) PointAt(hosts map[string]string, remove []string) (out Zone, changed bool) {
	done := map[string]bool{}
	for _, r := range z {
		ip, wanted := hosts[r.Host]
		switch {
		case wanted && r.Type == "CNAME", r.IsAddress() && (wanted && (r.Value != ip || done[r.Host]) || !wanted && slices.Contains(remove, r.Host)):
			changed = true
			continue
		case wanted && r.IsAddress():
			done[r.Host] = true
		}
		out = append(out, r)
	}
	for host, ip := range hosts {
		if !done[host] {
			kind := "A"
			if strings.Contains(ip, ":") {
				kind = "AAAA"
			}
			out, changed = append(out, DNSRecord{Host: host, Type: kind, Value: ip, TTL: DNSTTL}), true
		}
	}
	return out, changed
}

// What Google Workspace asks for, see
// https://knowledge.workspace.google.com/admin/domains/set-up-mx-records-for-google-workspace
const (
	googleMX           = "smtp.google.com"
	googleSPF          = "include:_spf.google.com"
	googleVerification = "google-site-verification="
)

// WithGoogleMail sends the email of the domain to Google Workspace, in place of
// the mail service before. The verification code is optional.
func (z Zone) WithGoogleMail(verification string) (Zone, error) {
	if verification = UnquoteTXT(verification); verification != "" && (!strings.HasPrefix(verification, googleVerification) || !dnsTXT.MatchString(verification) || len(verification) > 255) {
		return nil, E(KindInvalid, "invalid_verification", "the code must start with %s", googleVerification)
	}
	var out Zone
	spf := false
	for _, r := range z {
		if r.Host == "@" && r.Type == "MX" {
			continue
		}
		if r.Host == "@" && r.isSPF() {
			if spf = true; !strings.Contains(strings.ToLower(r.Value), googleSPF) {
				r.Value = strings.TrimSpace(r.Value[:len("v=spf1")] + " " + googleSPF + r.Value[len("v=spf1"):])
			}
		}
		out = append(out, r)
	}
	wanted := Zone{{Host: "@", Type: "MX", Value: googleMX, Priority: 1, TTL: DNSTTL}}
	if !spf {
		wanted = append(wanted, DNSRecord{Host: "@", Type: "TXT", Value: "v=spf1 " + googleSPF + " ~all", TTL: DNSTTL})
	}
	if code := (DNSRecord{Host: "@", Type: "TXT", Value: verification, TTL: DNSTTL}); verification != "" && !slices.ContainsFunc(out, code.same) {
		wanted = append(wanted, code)
	}
	for _, r := range wanted {
		var err error
		if out, err = out.Add(r); err != nil {
			return nil, err
		}
	}
	return out, nil
}
