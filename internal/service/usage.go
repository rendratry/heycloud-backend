package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	visitsInterval = 2 * time.Minute
	// reportAge is how long clients see the same reading. Every reading is an
	// SSH login on the node.
	reportAge = 30 * time.Second
	wibOffset = 7 * 3600 * 1000
	dayMS     = 24 * 3600 * 1000
)

// CollectVisits fetches the visitor counts of every node.
func (s *Monitoring) CollectVisits(ctx context.Context) error {
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return err
	}
	eachNode(ctx, nodes, func(ctx context.Context, n domain.Node) {
		if !monitored(n) {
			return
		}
		target, err := s.Nodes.Target(ctx, n)
		var visits []domain.DayVisits
		if err == nil {
			visits, err = s.Monitor.Visits(ctx, target)
		}
		if err == nil {
			err = s.Store.SaveVisits(ctx, n.ID, visits)
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("cannot collect visits", "node_id", n.ID, "error", err)
		}
	})
	return nil
}

func startOfDay(at int64) int64 { return (at+wibOffset)/dayMS*dayMS - wibOffset }

// VisitDay has no counts for days before the service was measured.
type VisitDay struct {
	Day       int64  `json:"day"`
	Visitors  *int64 `json:"visitors"`
	PageViews *int64 `json:"page_views"`
}

// Visits returns one entry per day in Jakarta, the last one is today.
func (s *Monitoring) Visits(ctx context.Context, d repository.DeploymentRow, period string) ([]VisitDay, error) {
	days := int64(30)
	if period != "" {
		n, err := strconv.ParseInt(period, 10, 64)
		if err != nil || n != 7 && n != 30 && n != 90 {
			return nil, domain.E(domain.KindInvalid, "invalid_range", "days must be 7, 30 or 90")
		}
		days = n
	}
	today := startOfDay(repository.Now())
	rows, err := s.Store.Visits(ctx, d.ID, today-(days-1)*dayMS)
	if err != nil {
		return nil, err
	}
	// Later installations of the same service do not reset the first one.
	first := today + dayMS
	if d.DeployedAt != nil {
		first = startOfDay(*d.DeployedAt)
	}
	counted := map[int64]repository.VisitDay{}
	for _, r := range rows {
		counted[r.Day] = r
		first = min(first, r.Day)
	}
	out := make([]VisitDay, days)
	for i := range out {
		day := today - (days-1-int64(i))*dayMS
		out[i].Day = day
		if day >= first {
			c := counted[day]
			out[i].Visitors, out[i].PageViews = &c.Visitors, &c.PageViews
		}
	}
	return out, nil
}

type reportKey struct {
	deploymentID int64
	period       string
}

// report is one reading. Requests for the same one wait for it.
type report struct {
	mu    sync.Mutex
	at    time.Time
	value orchestrator.ClientReport
}

// ClientReport returns the load of a service as its owner may see it. Errors
// do not say anything about the server.
func (s *Monitoring) ClientReport(ctx context.Context, d repository.DeploymentRow, name string) (orchestrator.ClientReport, error) {
	var none orchestrator.ClientReport
	if name == "" {
		name = "24h"
	}
	r, err := period(name)
	if err != nil {
		return none, err
	}
	if d.NodeID == nil || d.DeployedAt == nil {
		return none, domain.E(domain.KindConflict, "service_not_installed", "this service is not installed yet")
	}
	entry := s.reportFor(reportKey{d.ID, name})
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if time.Since(entry.at) < reportAge {
		return entry.value, nil
	}
	n, err := s.Nodes.Get(ctx, *d.NodeID)
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	target, err := s.target(ctx, n)
	var out orchestrator.ClientReport
	if err == nil {
		out, err = s.Monitor.ClientReport(ctx, target, s.ref(d), r)
	}
	if err != nil {
		slog.Warn("cannot read the load of a service", "deployment_id", d.ID, "node_id", n.ID, "error", err)
		return none, domain.E(domain.KindUpstream, "usage_unavailable", "the measurements cannot be read right now")
	}
	if _, err := s.Store.DatabaseOf(ctx, d.ID); errors.Is(err, sql.ErrNoRows) {
		delete(out.Values, "database_cpu_percent")
		delete(out.Values, "database_ram_percent")
	} else if err != nil {
		return none, err
	}
	entry.at, entry.value = time.Now(), out
	return out, nil
}

func (s *Monitoring) reportFor(key reportKey) *report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reports == nil || time.Since(s.reportsSince) > 10*time.Minute {
		// Starts over now and then, so that old readings do not pile up.
		s.reports, s.reportsSince = map[reportKey]*report{}, time.Now()
	}
	if s.reports[key] == nil {
		s.reports[key] = &report{}
	}
	return s.reports[key]
}
