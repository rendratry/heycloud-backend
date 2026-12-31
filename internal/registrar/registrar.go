// Package registrar abstracts domain availability, registration and DNS.
package registrar

import (
	"context"
	"hash/fnv"
	"slices"
	"strings"
)

type Availability struct {
	Domain         string `json:"domain"`
	Available      bool   `json:"available"`
	PriceYearlyIDR int64  `json:"price_yearly_idr"`
}

type Registrar interface {
	// Simulated is true when results do not come from a real registry.
	Simulated() bool
	CheckAvailability(ctx context.Context, domain string) (Availability, error)
	RegisterDomain(ctx context.Context, domain string, years int) error
	// UpdateDNS points an A record for host at ip.
	UpdateDNS(ctx context.Context, host, ip string) error
}

// SupportedTLDs is in display order.
var SupportedTLDs = []string{"id", "my.id", "com", "biz.id"}

// SplitDomain separates a lowercase name into label and supported TLD.
func SplitDomain(name string) (label, tld string, ok bool) {
	label, tld, found := strings.Cut(name, ".")
	return label, tld, found && slices.Contains(SupportedTLDs, tld)
}

var mockPrices = map[string]int64{"id": 250_000, "my.id": 15_000, "com": 185_000, "biz.id": 50_000}

// MockRegistrar gives stable, made-up answers.
type MockRegistrar struct{}

func (MockRegistrar) Simulated() bool { return true }

func (MockRegistrar) CheckAvailability(_ context.Context, domain string) (Availability, error) {
	label, tld, _ := SplitDomain(domain)
	h := fnv.New32a()
	h.Write([]byte(domain)) //nolint:errcheck // never fails
	taken := len(label) <= 3 || slices.Contains([]string{"google", "tokopedia", "heycloud", "gojek", "shopee"}, label) || h.Sum32()%4 == 0
	return Availability{Domain: domain, Available: !taken, PriceYearlyIDR: mockPrices[tld]}, nil
}

func (MockRegistrar) RegisterDomain(context.Context, string, int) error { return nil }
func (MockRegistrar) UpdateDNS(context.Context, string, string) error   { return nil }
