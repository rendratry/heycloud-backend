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
)

// Registration is a domain in our account.
type Registration struct {
	Reference string
	ExpiresAt time.Time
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
	// SetRecords points hosts ("@", "www") at IPv4 addresses, and drops the A
	// records of the other hosts in remove. It leaves all other records alone.
	SetRecords(ctx context.Context, name string, current Registration, hosts map[string]string, remove []string) error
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
	// Records are the A records by name and host.
	Records map[string]map[string]string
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
		m.owned, m.Records = map[string]Registration{}, map[string]map[string]string{}
	}
	fn()
	return nil
}

func (m *Mock) Register(_ context.Context, name string, _ domain.Registrant) error {
	return m.change("register", name, func() {
		m.owned[name] = Registration{Reference: "mock-" + name, ExpiresAt: time.Now().AddDate(1, 0, 0)}
	})
}

func (m *Mock) Renew(_ context.Context, name string, current Registration) error {
	return m.change("renew", name, func() {
		m.owned[name] = Registration{Reference: current.Reference, ExpiresAt: current.ExpiresAt.AddDate(1, 0, 0)}
	})
}

func (m *Mock) SetRecords(_ context.Context, name string, _ Registration, hosts map[string]string, remove []string) error {
	return m.change("records", name, func() {
		if m.Records[name] == nil {
			m.Records[name] = map[string]string{}
		}
		for host, ip := range hosts {
			m.Records[name][host] = ip
		}
		for _, host := range remove {
			delete(m.Records[name], host)
		}
	})
}

// Record returns where a host of a domain leads.
func (m *Mock) Record(name, host string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Records[name][host]
}
