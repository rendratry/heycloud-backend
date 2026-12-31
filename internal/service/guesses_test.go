package service

import (
	"fmt"
	"testing"
	"time"
)

func TestGuesses(t *testing.T) {
	now := time.Now()
	g := guesses{now: func() time.Time { return now }}
	wrong := func(password, address string) bool { return g.begin(guessKeys("budi@example.com", password, address)) }
	for i := range maxGuesses {
		if !wrong("old", "198.51.100.1:1000") {
			t.Fatalf("attempt %d must be allowed", i)
		}
	}
	if wrong("old", "198.51.100.1:2000") {
		t.Error("the same address must have to wait, whatever its port")
	}
	if !wrong("old", "198.51.100.2:1") {
		t.Error("the owner must get in from elsewhere")
	}
	if !wrong("new", "198.51.100.1:1") {
		t.Error("a new password must start from zero")
	}
	now = now.Add(guessWindow)
	if !wrong("old", "198.51.100.1:1") {
		t.Error("the pause must end")
	}

	for i := range maxGuessesAnywhere - 1 {
		wrong("old", fmt.Sprintf("203.0.%d.%d:1", i/250, i%250))
	}
	if wrong("old", "198.51.100.77:1") {
		t.Error("an attack from many addresses must stop")
	}

	// The owner signs in often, and never fails.
	keys := guessKeys("siti@example.com", "x", "[2001:db8::1]:1")
	for range 3 * maxGuesses {
		if !g.begin(keys) {
			t.Fatal("right passwords must not count")
		}
		g.correct(keys)
	}
	if a, b := networkOf("[2001:db8::1]:1"), networkOf("[2001:db8::ffff]:2"); a != b {
		t.Errorf("one visitor has a whole /64: %s, %s", a, b)
	}
	now = now.Add(2 * guessWindow)
	wrong("old", "198.51.100.1:1")
	if len(g.counts) != 2 {
		t.Errorf("old counts must go away, there are %d", len(g.counts))
	}
}
