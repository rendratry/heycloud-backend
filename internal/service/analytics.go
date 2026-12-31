package service

import (
	"context"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// Analytics answers how the business is doing. Days and months are WIB.
type Analytics struct {
	Store *repository.Store
}

const (
	topCustomers = 5
	// Monthly terms are short, so a longer warning would list every client.
	expiringWindow   = 7 * 24 * time.Hour
	expiringServices = 5
)

// Bucket is one day or month of the chart, next to the same one a period earlier.
type Bucket struct {
	Start              int64 `json:"start"`
	RevenueIDR         int64 `json:"revenue_idr"`
	PreviousRevenueIDR int64 `json:"previous_revenue_idr"`
	PaidOrders         int   `json:"paid_orders"`
	NewCustomers       int   `json:"new_customers"`
}

type Report struct {
	Range string `json:"range"`
	Unit  string `json:"unit"` // day or month
	From  int64  `json:"from"`
	To    int64  `json:"to"`
	// The previous period stops at the same point as the current one, so an
	// unfinished day or month is not compared with a whole one.
	PreviousFrom  int64                        `json:"previous_from"`
	PreviousTo    int64                        `json:"previous_to"`
	Current       repository.Totals            `json:"current"`
	Previous      repository.Totals            `json:"previous"`
	Series        []Bucket                     `json:"series"`
	OrderKinds    []repository.OrderKind       `json:"order_kinds"`
	TopCustomers  []repository.TopCustomer     `json:"top_customers"`
	Now           repository.Standing          `json:"now"`
	Expiring      []repository.ExpiringService `json:"expiring"`
	ExpiringTotal int                          `json:"expiring_total"`
}

// span is a chart range of n buckets that ends now.
type span struct {
	monthly  bool
	n        int
	from, to time.Time
}

var ranges = map[string]span{
	"7d": {n: 7}, "30d": {n: 30}, "90d": {n: 90}, "12m": {n: 12, monthly: true},
}

func newSpan(name string, now time.Time) (span, bool) {
	p, ok := ranges[name]
	now = now.In(wib)
	y, m, d := now.Date()
	p.to = now
	if p.monthly {
		p.from = time.Date(y, m-time.Month(p.n-1), 1, 0, 0, 0, 0, wib)
	} else {
		p.from = time.Date(y, m, d-p.n+1, 0, 0, 0, 0, wib)
	}
	return p, ok
}

func (p span) previous() span {
	if p.monthly {
		p.from, p.to = p.from.AddDate(0, -p.n, 0), addMonths(p.to, -p.n)
	} else {
		p.from, p.to = p.from.AddDate(0, 0, -p.n), p.to.AddDate(0, 0, -p.n)
	}
	return p
}

func (p span) start(i int) time.Time {
	if p.monthly {
		return p.from.AddDate(0, i, 0)
	}
	return p.from.AddDate(0, 0, i)
}

// index finds the bucket of a day that is counted from 1970.
func (p span) index(day int64) int {
	t := time.Unix(day*86_400, 0).UTC()
	if p.monthly {
		return (t.Year()-p.from.Year())*12 + int(t.Month()) - int(p.from.Month())
	}
	y, m, d := p.from.Date()
	return int(day - time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix()/86_400)
}

func (a *Analytics) Report(ctx context.Context, name string, now time.Time) (r Report, err error) {
	p, known := newSpan(name, now)
	if !known {
		return r, domain.E(domain.KindInvalid, "invalid_query", "range must be 7d, 30d, 90d or 12m")
	}
	before := p.previous()
	r = Report{Range: name, Unit: "day", From: p.from.UnixMilli(), To: p.to.UnixMilli(),
		PreviousFrom: before.from.UnixMilli(), PreviousTo: before.to.UnixMilli(), Series: make([]Bucket, p.n)}
	if p.monthly {
		r.Unit = "month"
	}
	for i := range r.Series {
		r.Series[i].Start = p.start(i).UnixMilli()
	}

	_, seconds := now.In(wib).Zone()
	offset := int64(seconds) * 1000
	days, err := a.Store.RevenueByDay(ctx, r.From, r.To, offset)
	if err != nil {
		return r, err
	}
	for _, d := range days {
		b := &r.Series[p.index(d.Day)]
		b.RevenueIDR += d.RevenueIDR
		b.PaidOrders += d.Count
	}
	if days, err = a.Store.RevenueByDay(ctx, r.PreviousFrom, r.PreviousTo, offset); err != nil {
		return r, err
	}
	for _, d := range days {
		r.Series[before.index(d.Day)].PreviousRevenueIDR += d.RevenueIDR
	}
	if days, err = a.Store.CustomersByDay(ctx, r.From, r.To, offset); err != nil {
		return r, err
	}
	for _, d := range days {
		r.Series[p.index(d.Day)].NewCustomers += d.Count
	}

	if r.Current, err = a.Store.Totals(ctx, r.From, r.To); err != nil {
		return r, err
	}
	if r.Previous, err = a.Store.Totals(ctx, r.PreviousFrom, r.PreviousTo); err != nil {
		return r, err
	}
	if r.OrderKinds, err = a.Store.OrderKinds(ctx, r.From, r.To); err != nil {
		return r, err
	}
	if r.TopCustomers, err = a.Store.TopCustomers(ctx, r.From, r.To, topCustomers); err != nil {
		return r, err
	}
	if r.Now, err = a.Store.Standing(ctx, r.To); err != nil {
		return r, err
	}
	r.Expiring, r.ExpiringTotal, err = a.Store.Expiring(ctx, now.Add(expiringWindow).UnixMilli(), expiringServices)
	return r, err
}
