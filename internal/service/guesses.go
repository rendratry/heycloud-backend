package service

import (
	"crypto/sha256"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

const (
	guessWindow = 15 * time.Minute
	// maxGuesses is per account and network, so nobody can lock the owner out
	// from elsewhere with a few wrong passwords.
	maxGuesses = 10
	// maxGuessesAnywhere stops an attack on one account from many networks. It
	// can keep the owner out as well, until they set a new password.
	maxGuessesAnywhere = 100
)

var errLoginPaused = domain.E(domain.KindLimited, "login_paused", "too many wrong passwords, try again in 15 minutes or reset the password")

// guesses counts wrong passwords in memory, as the API is one process. The zero
// value is ready to use.
type guesses struct {
	mu     sync.Mutex
	counts map[[32]byte]guessCount
	swept  time.Time
	now    func() time.Time // for tests
}

type guessCount struct {
	n     int
	until time.Time
}

type guessKey struct {
	key [32]byte
	max int
}

// guessKeys has the password's hash in it: a new password starts from zero. An
// unknown email is counted as well, or the answer would tell that it is unknown.
func guessKeys(email, passwordHash, address string) []guessKey {
	account := sha256.Sum256([]byte(email + "\x00" + passwordHash))
	return []guessKey{
		{sha256.Sum256(append(account[:], networkOf(address)...)), maxGuesses},
		{account, maxGuessesAnywhere},
	}
}

// networkOf is the address, or the /64 of IPv6 that one visitor usually has.
func networkOf(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	if ip = ip.Unmap(); ip.Is6() {
		prefix, _ := ip.Prefix(64)
		return prefix.String()
	}
	return ip.String()
}

// begin counts an attempt before the password is checked, so that parallel
// requests cannot pass the limit. It reports whether the attempt is allowed.
func (g *guesses) begin(keys []guessKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.time()
	if g.counts == nil {
		g.counts = map[[32]byte]guessCount{}
	}
	if now.Sub(g.swept) > time.Minute {
		for key, c := range g.counts {
			if !now.Before(c.until) {
				delete(g.counts, key)
			}
		}
		g.swept = now
	}
	for _, k := range keys {
		if c := g.counts[k.key]; c.n >= k.max && now.Before(c.until) {
			return false
		}
	}
	for _, k := range keys {
		c := g.counts[k.key]
		if !now.Before(c.until) {
			c = guessCount{until: now.Add(guessWindow)}
		}
		c.n++
		g.counts[k.key] = c
	}
	return true
}

// correct takes the attempt back, because the password was right.
func (g *guesses) correct(keys []guessKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range keys {
		if c, counted := g.counts[k.key]; counted && c.n > 0 {
			c.n--
			g.counts[k.key] = c
		}
	}
}

func (g *guesses) time() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}
