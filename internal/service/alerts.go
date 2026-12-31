package service

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	healthInterval = time.Minute
	// confirmations is how many checks in a row must agree before an outage
	// starts or ends, so that a restart or a lost packet alerts nobody.
	confirmations = 3
	maxChecks     = 20
	endedShown    = 50
	// maxNamed bounds the lines of one email.
	maxNamed = 20
	// alertValidity ends delivery attempts, because old alerts confuse.
	alertValidity = 6 * time.Hour
)

// Alerts notices servers and websites that stop answering, and emails staff
// once when an outage starts and once when it ends.
type Alerts struct {
	Store       *repository.Store
	Checker     orchestrator.HealthChecker
	Mail        *Mail
	SitesDomain string
	// Recipients is empty when every superadmin gets the emails.
	Recipients []string

	// Only Check uses streaks. A restart forgets them, which delays an alert by
	// a few minutes. Open incidents are in the database.
	streaks map[subject]streak
}

// subject is a server or, with a deployment, a website on it.
type subject struct{ node, deployment int64 }

// streak counts equal results in a row.
type streak struct {
	down  bool
	count int
	since int64
}

func (s streak) confirmed(down bool) bool { return s.down == down && s.count >= confirmations }

// observation is what one round of checks found.
type observation struct {
	// results has nil for a subject that answers.
	results map[subject]error
	// paused subjects cannot be judged now, but keep an open incident.
	paused map[subject]bool
	names  map[subject]string
}

type outage struct {
	domain.Incident
	name string
}

func (s *Alerts) Run(ctx context.Context) { every(ctx, healthInterval, s.Check) }

// Check looks at everything once, then saves and reports what changed.
func (s *Alerts) Check(ctx context.Context) error {
	seen, err := s.observe(ctx)
	if err != nil || seen == nil {
		return err
	}
	open, err := s.Store.OpenIncidents(ctx)
	if err != nil {
		return err
	}

	now := repository.Now()
	streaks := make(map[subject]streak, len(seen.results))
	for key, failure := range seen.results {
		st := s.streaks[key]
		if st.count == 0 || st.down != (failure != nil) {
			st = streak{down: failure != nil, since: now}
		}
		st.count++
		streaks[key] = st
	}

	var started, recovered []outage
	var unwatched []int64
	isOpen := map[subject]bool{}
	for _, i := range open {
		key := subject{node: i.NodeID}
		if i.DeploymentID != nil {
			key.deployment = *i.DeploymentID
		}
		isOpen[key] = true
		if _, checked := seen.results[key]; !checked && !seen.paused[key] {
			unwatched = append(unwatched, i.ID)
		} else if st := streaks[key]; st.confirmed(false) {
			i.EndedAt = &st.since
			recovered = append(recovered, outage{i.Incident, seen.names[key]})
		}
	}
	for key, st := range streaks {
		if !st.confirmed(true) || isOpen[key] {
			continue
		}
		o := outage{domain.Incident{NodeID: key.node, Reason: seen.results[key].Error(), StartedAt: st.since}, seen.names[key]}
		if key.deployment != 0 {
			o.DeploymentID = &key.deployment
		}
		started = append(started, o)
	}
	slices.SortFunc(started, func(a, b outage) int {
		if server := a.DeploymentID == nil; server != (b.DeploymentID == nil) {
			if server {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.name, b.name)
	})

	if len(started)+len(recovered)+len(unwatched) > 0 {
		if err := s.save(ctx, started, recovered, unwatched, now); err != nil {
			// The old streaks make the next check find the same changes again.
			return err
		}
	}
	s.streaks = streaks
	return nil
}

// observe returns nil when this machine cannot judge anything.
func (s *Alerts) observe(ctx context.Context) (*observation, error) {
	all, err := s.Store.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	deployed, err := s.Store.MonitoredSites(ctx, 0)
	if err != nil {
		return nil, err
	}
	out := &observation{results: map[subject]error{}, paused: map[subject]bool{}, names: map[subject]string{}}
	var mu sync.Mutex
	check := func(key subject, fn func() error) func() {
		return func() {
			err := fn()
			mu.Lock()
			defer mu.Unlock()
			out.results[key] = err
		}
	}

	clients := map[int64]int{}
	for _, d := range deployed {
		if d.Status == domain.StatusActive {
			clients[*d.NodeID]++
		}
	}
	nodes := map[int64]domain.Node{}
	checks := []func(){}
	for _, n := range all {
		// Staff set maintenance and offline, and then expect no answer.
		if !n.IsPrepared || n.Status == domain.NodeMaintenance || n.Status == domain.NodeOffline {
			continue
		}
		key := subject{node: n.ID}
		nodes[n.ID] = n
		out.names[key] = fmt.Sprintf("Server %s (%d layanan klien)", n.Name, clients[n.ID])
		checks = append(checks, check(key, func() error { return s.Checker.Node(ctx, n.IPAddress, n.SSHPort) }))
	}
	inParallel(checks)
	ports, err := s.Store.PublicPorts(ctx)
	if err != nil {
		return nil, err
	}
	failed := false
	for _, failure := range out.results {
		failed = failed || failure != nil
	}
	if failed && !s.Checker.Online(ctx) {
		slog.Warn("outage checks skipped, because this server has no internet access itself")
		return nil, ctx.Err()
	}

	checks = nil
	for _, d := range deployed {
		n, watched := nodes[*d.NodeID]
		hosts := Hosts(d.Deployment, s.SitesDomain)
		if !watched || d.Status == domain.StatusSuspended || len(hosts) == 0 {
			continue
		}
		key := subject{n.ID, d.ID}
		out.names[key] = noun(d.Deployment) + " " + hosts[0]
		// The outage of a server covers its websites. Others are being deployed,
		// or wait for a first certificate.
		if out.results[subject{node: n.ID}] != nil || d.Status != domain.StatusActive || d.SSLStatus != domain.SSLActive {
			out.paused[key] = true
			continue
		}
		if d.IsDatabase() {
			if port, found := ports[d.ID]; found {
				checks = append(checks, check(key, func() error { return s.Checker.Port(ctx, n.IPAddress, port) }))
			}
			continue
		}
		checks = append(checks, check(key, func() error {
			for _, host := range hosts {
				err := s.Checker.Site(ctx, n.IPAddress, host)
				if err != nil && len(hosts) == 1 {
					return err
				}
				if err != nil {
					return fmt.Errorf("%s: %w", host, err)
				}
			}
			return nil
		}))
	}
	inParallel(checks)
	// A shutdown makes every running check fail.
	return out, ctx.Err()
}

func inParallel(checks []func()) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxChecks)
	for _, check := range checks {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			check()
		})
	}
	wg.Wait()
}

func (s *Alerts) save(ctx context.Context, started, recovered []outage, unwatched []int64, now int64) error {
	return s.Store.InTx(ctx, func(tx *repository.Store) error {
		for n := range started {
			if err := tx.CreateIncident(ctx, &started[n].Incident); err != nil {
				return err
			}
			slog.Warn("outage", "name", started[n].name, "reason", started[n].Reason)
		}
		for _, o := range recovered {
			if err := tx.EndIncident(ctx, o.ID, *o.EndedAt, true); err != nil {
				return err
			}
			slog.Info("outage ended", "name", o.name)
		}
		for _, id := range unwatched {
			if err := tx.EndIncident(ctx, id, now, false); err != nil {
				return err
			}
		}
		if len(started)+len(recovered) == 0 {
			return nil
		}
		subject, lines := summarize(started, recovered)
		return s.notify(ctx, tx, mail.Message{Subject: subject, Lines: lines})
	})
}

func summarize(started, recovered []outage) (subject string, lines []string) {
	switch {
	case len(started) == 1:
		subject = started[0].name + " tidak menjawab"
	case len(started) > 1:
		subject = fmt.Sprintf("%d gangguan baru: %s dan lainnya", len(started), started[0].name)
	case len(recovered) == 1:
		subject = recovered[0].name + " sudah pulih"
	default:
		subject = fmt.Sprintf("%d gangguan sudah pulih", len(recovered))
	}
	add := func(list []outage, line func(outage) string) {
		for n, o := range list {
			if n == maxNamed {
				lines = append(lines, fmt.Sprintf("Dan %d lainnya.", len(list)-maxNamed))
				break
			}
			lines = append(lines, line(o))
		}
	}
	add(started, func(o outage) string {
		return fmt.Sprintf("%s tidak menjawab sejak %s. %s.", o.name, format.DateTime(o.StartedAt), strings.TrimSuffix(o.Reason, "."))
	})
	add(recovered, func(o outage) string {
		return fmt.Sprintf("%s sudah pulih pada %s, setelah %s.", o.name, format.DateTime(*o.EndedAt), duration(*o.EndedAt-o.StartedAt))
	})
	return subject, lines
}

func duration(ms int64) string {
	minutes := max(1, int(time.Duration(ms)*time.Millisecond/time.Minute))
	days, hours, minutes := minutes/1440, minutes/60%24, minutes%60
	parts := []string{}
	for _, p := range []struct {
		n    int
		unit string
	}{{days, "hari"}, {hours, "jam"}, {minutes, "menit"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.unit))
		}
	}
	return strings.Join(parts, " ")
}

func (s *Alerts) recipients(ctx context.Context) ([]string, error) {
	if len(s.Recipients) > 0 {
		return s.Recipients, nil
	}
	return s.Store.SuperadminEmails(ctx)
}

// notify needs no dedupe keys, because the emails are saved together with the
// incidents they are about.
func (s *Alerts) notify(ctx context.Context, tx *repository.Store, m mail.Message) error {
	to, err := s.recipients(ctx)
	if err != nil {
		return err
	}
	if m.Button == nil {
		m.Button = &mail.Button{Label: "Buka monitoring", URL: s.Mail.Link("/admin/monitoring")}
	}
	for _, address := range to {
		if err := s.Mail.Queue(ctx, tx, Email{To: address, ValidFor: alertValidity, Message: m}); err != nil {
			return err
		}
	}
	return nil
}

// SendTest lets staff see that alerts reach them before they are needed.
func (s *Alerts) SendTest(ctx context.Context) ([]string, error) {
	if !s.Mail.Enabled() {
		return nil, domain.E(domain.KindUnavailable, "email_unavailable", "emails are not configured")
	}
	to, err := s.recipients(ctx)
	if err != nil {
		return nil, err
	}
	return to, s.Store.InTx(ctx, func(tx *repository.Store) error {
		return s.notify(ctx, tx, mail.Message{Subject: "Uji coba peringatan Hey Cloud",
			Lines: []string{"Email ini hanya uji coba. Peringatan saat server atau website tidak menjawab akan dikirim ke alamat ini."}})
	})
}

type AlertReport struct {
	Open  []repository.IncidentRow `json:"open"`
	Ended []repository.IncidentRow `json:"ended"`
	// Recipients get the emails, which only leave when EmailReady is set.
	Recipients []string `json:"recipients"`
	EmailReady bool     `json:"email_ready"`
}

func (s *Alerts) Report(ctx context.Context) (out AlertReport, err error) {
	out.EmailReady = s.Mail.Enabled()
	if out.Recipients, err = s.recipients(ctx); err != nil {
		return out, err
	}
	if out.Open, err = s.Store.OpenIncidents(ctx); err != nil {
		return out, err
	}
	out.Ended, err = s.Store.EndedIncidents(ctx, endedShown)
	return out, err
}
