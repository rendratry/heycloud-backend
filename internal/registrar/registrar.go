// Package registrar checks, registers and renews domains, and manages their DNS.
package registrar

import (
	"context"
	"errors"
	"hash/fnv"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

var (
	// ErrNotOurs means that the domain is not in our account.
	ErrNotOurs = errors.New("registrar: the domain is not in this account")
	// ErrTaken means that someone else owns the name, so retrying is useless.
	ErrTaken = errors.New("registrar: the domain is already registered")
	// ErrRefused means that the registrar does not accept the given records or
	// nameservers.
	ErrRefused = errors.New("registrar: refused")
)

// DefaultNameservers are those of RNA.id.
var DefaultNameservers = []string{"ns1.rdash.id", "ns2.rdash.id"}

// Registration is a domain in our account.
type Registration struct {
	Reference string
	ExpiresAt time.Time
	// Nameservers are in lowercase.
	Nameservers []string
}

// Registrar registers names in our account on behalf of clients. Register and
// Renew spend money, and the caller never repeats them without Find.
type Registrar interface {
	// Simulated is true when results do not come from a real registry.
	Simulated() bool
	Available(ctx context.Context, name string) (bool, error)
	// Find returns ErrNotOurs for a name that is not in our account.
	Find(ctx context.Context, name string) (Registration, error)
	// Register takes the name for one year.
	Register(ctx context.Context, name string, owner domain.Registrant) error
	// Renew adds one year to a registration that Find returned.
	Renew(ctx context.Context, name string, current Registration) error
	// Records returns the DNS records of a domain, without NS and SOA.
	Records(ctx context.Context, name string, current Registration) (domain.Zone, error)
	// SetNameservers needs at least two.
	SetNameservers(ctx context.Context, name string, current Registration, nameservers []string) error
	// SaveRecords replaces all of them.
	SaveRecords(ctx context.Context, name string, current Registration, zone domain.Zone) error
}

// SplitDomain separates a lowercase name into label and extension.
func SplitDomain(name string) (label, tld string) {
	label, tld, _ = strings.Cut(name, ".")
	return label, tld
}

// Mock gives stable, made-up answers and forgets registrations on a restart.
type Mock struct {
	mu    sync.Mutex
	owned map[string]Registration
	zones map[string]domain.Zone
	// Fail, when set, is asked before every change.
	Fail func(action, name string) error
}

func (m *Mock) Simulated() bool { return true }

func (m *Mock) Available(_ context.Context, name string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ours := m.owned[name]; ours {
		return false, nil
	}
	label, _ := SplitDomain(name)
	h := fnv.New32a()
	h.Write([]byte(name)) //nolint:errcheck // never fails
	return len(label) > 3 && !slices.Contains([]string{"google", "tokopedia", "gojek", "shopee"}, label) && h.Sum32()%4 != 0, nil
}

func (m *Mock) Find(_ context.Context, name string) (Registration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ours := m.owned[name]
	if !ours {
		return r, ErrNotOurs
	}
	return r, nil
}

func (m *Mock) change(action, name string, fn func()) error {
	if m.Fail != nil {
		if err := m.Fail(action, name); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.owned == nil {
		m.owned, m.zones = map[string]Registration{}, map[string]domain.Zone{}
	}
	fn()
	return nil
}

func (m *Mock) Register(_ context.Context, name string, _ domain.Registrant) error {
	return m.change("register", name, func() {
		m.owned[name] = Registration{Reference: "mock-" + name, ExpiresAt: time.Now().AddDate(1, 0, 0), Nameservers: DefaultNameservers}
	})
}

func (m *Mock) Renew(_ context.Context, name string, current Registration) error {
	return m.change("renew", name, func() {
		current.ExpiresAt = current.ExpiresAt.AddDate(1, 0, 0)
		m.owned[name] = current
	})
}

func (m *Mock) Records(_ context.Context, name string, _ Registration) (domain.Zone, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.zones[name]), nil
}

func (m *Mock) SaveRecords(_ context.Context, name string, _ Registration, zone domain.Zone) error {
	return m.change("records", name, func() { m.zones[name] = slices.Clone(zone) })
}

func (m *Mock) SetNameservers(_ context.Context, name string, current Registration, nameservers []string) error {
	return m.change("nameservers", name, func() {
		current.Nameservers = nameservers
		m.owned[name] = current
	})
}

// Record returns where a host of a domain leads.
func (m *Mock) Record(name, host string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.zones[name] {
		if r.Host == host && r.IsAddress() {
			return r.Value
		}
	}
	return ""
}
