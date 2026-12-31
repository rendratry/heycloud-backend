package service

import (
	"testing"
	"time"
)

func TestPeriods(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, wib)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	day := func(s string) int64 {
		v, _ := time.Parse("2006-01-02", s)
		return v.Unix() / 86_400
	}
	for _, c := range []struct {
		name, now, from, previousFrom, previousTo string
		inside                                    map[string]int
	}{
		{"7d", "2026-03-03 10:00", "2026-02-25 00:00", "2026-02-18 00:00", "2026-02-24 10:00", map[string]int{"2026-02-25": 0, "2026-03-01": 4, "2026-03-03": 6}},
		{"12m", "2026-03-31 10:00", "2025-04-01 00:00", "2024-04-01 00:00", "2025-03-31 10:00", map[string]int{"2025-04-30": 0, "2025-12-31": 8, "2026-01-01": 9, "2026-03-31": 11}},
		// 29 February has no counterpart a year earlier.
		{"12m", "2028-02-29 10:00", "2027-03-01 00:00", "2026-03-01 00:00", "2027-02-28 10:00", map[string]int{"2028-02-29": 11}},
	} {
		p, ok := newSpan(c.name, at(c.now).UTC())
		b := p.previous()
		if !ok || !p.from.Equal(at(c.from)) || !b.from.Equal(at(c.previousFrom)) || !b.to.Equal(at(c.previousTo)) {
			t.Errorf("%s at %s: got %v, %v to %v", c.name, c.now, p.from, b.from, b.to)
		}
		for d, want := range c.inside {
			if got := p.index(day(d)); got != want {
				t.Errorf("%s at %s: %s is in bucket %d, want %d", c.name, c.now, d, got, want)
			}
		}
	}
}
