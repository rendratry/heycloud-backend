package domain

import (
	"slices"
	"strings"
)

// Nameservers checks the nameservers that a client enters for a domain.
func Nameservers(name string, in []string) ([]string, error) {
	var out []string
	for _, ns := range in {
		ns = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(ns)), ".")
		switch {
		case ns == "":
			continue
		case len(ns) > 253 || strings.Contains(ns, "_") || !dnsTarget.MatchString(ns):
			return nil, E(KindInvalid, "invalid_nameserver", "a nameserver must be a name such as ns1.example.com")
		case ns == name || strings.HasSuffix(ns, "."+name):
			return nil, E(KindInvalid, "nameserver_below_domain", "a nameserver cannot be below the domain itself")
		case !slices.Contains(out, ns):
			out = append(out, ns)
		}
	}
	if len(out) < 2 || len(out) > 4 {
		return nil, E(KindInvalid, "nameserver_count", "2 to 4 different nameservers are needed")
	}
	return out, nil
}

// SameNameservers ignores the order.
func SameNameservers(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
