package domain

import (
	"testing"
	"time"
)

func TestUpgradeCost(t *testing.T) {
	at := func(month time.Month, d, h int) time.Time { return time.Date(2027, month, d, h, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		name       string
		start, end time.Time
		now        time.Time
		amount     int64
		days       int
	}{
		{"right after ordering", at(3, 1, 0), at(4, 1, 0), at(3, 1, 0).Add(time.Minute), 62_000, 31},
		{"halfway", at(3, 1, 0), at(4, 1, 0), at(3, 16, 0), 32_000, 16},
		{"a day that has begun counts", at(3, 1, 0), at(4, 1, 0), at(3, 16, 5), 32_000, 16},
		{"never below the smallest payment", at(3, 1, 0), at(4, 1, 0), at(3, 30, 0), MinPaymentIDR, 2},
		{"renewed early", at(4, 1, 0), at(5, 1, 0), at(3, 27, 0), 62_000 * 35 / 30, 35},
	} {
		if amount, days := UpgradeCost(62_000, c.start, c.end, c.now); amount != c.amount || days != c.days {
			t.Errorf("%s: got %d for %d days, want %d for %d", c.name, amount, days, c.amount, c.days)
		}
	}
}
