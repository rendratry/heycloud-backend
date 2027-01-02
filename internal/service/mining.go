package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	miningInterval = 5 * time.Minute
	// A first scan also installs the firewall tool and reads every program.
	miningTimeout   = 4 * time.Minute
	resolvedShown   = 50
	poolLookupLimit = 10 * time.Second
)

// miningPools are the pools that CPU miners use. Bitcoin and others cannot be
// mined on a server's CPU. A name that is gone only fails to resolve.
var miningPools = strings.Fields(`
	pool.supportxmr.com
	gulf.moneroocean.stream eu.moneroocean.stream asia.moneroocean.stream
	pool.hashvault.pro
	xmr-eu1.nanopool.org xmr-us-east1.nanopool.org xmr-us-west1.nanopool.org xmr-asia1.nanopool.org
	xmr.2miners.com xmr.woolypooly.com xmr.kryptex.network
	rx.unmineable.com randomxmonero.auto.nicehash.com
	monero.herominers.com sg.monero.herominers.com de.monero.herominers.com`)

// sharedNetworks belong to Cloudflare (cloudflare.com/ips-v4). An address there
// also serves other websites, which clients must be able to reach.
var sharedNetworks = prefixes(`173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18 108.162.192.0/18
	190.93.240.0/20 188.114.96.0/20 197.234.240.0/22 198.41.128.0/17 162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22`)

func prefixes(list string) (out []netip.Prefix) {
	for p := range strings.FieldsSeq(list) {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

// AddressResolver is a *net.Resolver.
type AddressResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Mining finds services that mine cryptocurrency. It never suspends one by
// itself: honest work can look the same, so staff decides.
type Mining struct {
	Store       *repository.Store
	Nodes       *Nodes
	Deployments *Deployments
	Scanner     orchestrator.MinerScanner
	Alerts      *Alerts
	SitesDomain string
	// Resolver is nil when nodes are simulated.
	Resolver AddressResolver

	mu     sync.Mutex
	states map[int64]scanState
}

type scanState struct {
	scannedAt *int64
	problem   string
}

func (s *Mining) Run(ctx context.Context) { every(ctx, miningInterval, s.Check) }

func guarded(n domain.Node) bool { return n.IsPrepared && n.Status != domain.NodeOffline }

// Check scans every node once and reports what is new.
func (s *Mining) Check(ctx context.Context) error {
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return err
	}
	deployed, err := s.Store.MonitoredSites(ctx, 0)
	if err != nil {
		return err
	}
	sites, names := map[int64][]orchestrator.SiteRef{}, map[int64]string{}
	for _, d := range deployed {
		ref := orchestrator.SiteRef{ID: d.ID, Hosts: Hosts(d.Deployment, s.SitesDomain)}
		names[d.ID] = d.SiteName
		sites[*d.NodeID] = append(sites[*d.NodeID], ref)
	}
	pools := s.poolAddresses(ctx)

	var mu sync.Mutex
	found := map[int64]domain.MiningSignals{}
	scans := []func(){}
	for _, n := range nodes {
		if !guarded(n) {
			continue
		}
		scans = append(scans, func() {
			signals, err := s.scan(ctx, n, sites[n.ID], pools)
			if ctx.Err() != nil {
				return
			}
			s.remember(n.ID, err)
			mu.Lock()
			defer mu.Unlock()
			for id, l := range signals {
				found[id] = l
			}
		})
	}
	inParallel(scans)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.save(ctx, found, names)
}

func (s *Mining) scan(ctx context.Context, n domain.Node, sites []orchestrator.SiteRef, pools map[netip.Addr]string) (map[int64]domain.MiningSignals, error) {
	ctx, cancel := context.WithTimeout(ctx, miningTimeout)
	defer cancel()
	target, err := s.Nodes.Target(ctx, n)
	if err != nil {
		return nil, err
	}
	return s.Scanner.ScanMiners(ctx, target, sites, pools)
}

func (s *Mining) remember(nodeID int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states == nil {
		s.states = map[int64]scanState{}
	}
	state := s.states[nodeID]
	if state.problem = ""; err != nil {
		state.problem = err.Error()
		slog.Warn("cannot scan a node for miners", "node_id", nodeID, "error", err)
	} else {
		now := repository.Now()
		state.scannedAt = &now
	}
	s.states[nodeID] = state
}

func (s *Mining) poolAddresses(ctx context.Context) map[netip.Addr]string {
	if s.Resolver == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, poolLookupLimit)
	defer cancel()
	var mu sync.Mutex
	out := map[netip.Addr]string{}
	lookups := []func(){}
	for _, host := range miningPools {
		lookups = append(lookups, func() {
			addresses, err := s.Resolver.LookupNetIP(ctx, "ip4", host)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, a := range addresses {
				if a = a.Unmap(); blockable(a) {
					out[a] = host
				}
			}
		})
	}
	inParallel(lookups)
	return out
}

// blockable keeps a wrong answer from DNS from cutting clients off.
func blockable(a netip.Addr) bool {
	if !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range sharedNetworks {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

type miningNews struct {
	domain.MiningCase
	name string
}

func (s *Mining) save(ctx context.Context, found map[int64]domain.MiningSignals, names map[int64]string) error {
	return s.Store.InTx(ctx, func(tx *repository.Store) error {
		news := []miningNews{}
		for id, signals := range found {
			d, err := tx.LockDeployment(ctx, id)
			if err != nil {
				return err
			}
			// It was stopped while the scan ran.
			if d.Status == domain.StatusSuspended {
				continue
			}
			m, isNew, err := s.record(ctx, tx, id, signals)
			if err != nil {
				return err
			}
			if isNew {
				news = append(news, miningNews{m, names[id]})
				slog.Warn("possible crypto miner", "deployment_id", id, "level", m.Level)
			}
		}
		if len(news) == 0 {
			return nil
		}
		return s.Alerts.notify(ctx, tx, miningMessage(news, s.Alerts.Mail.Link("/admin/mining")))
	})
}

// record opens a case or updates the open one, and reports whether staff has
// to hear about it: once per case, and again when a suspicion becomes certain.
func (s *Mining) record(ctx context.Context, tx *repository.Store, id int64, signals domain.MiningSignals) (domain.MiningCase, bool, error) {
	now := repository.Now()
	earlier, err := tx.MiningCasesOf(ctx, id, now-domain.MiningSafeFor.Milliseconds())
	if err != nil {
		return domain.MiningCase{}, false, err
	}
	var open *domain.MiningCase
	for _, m := range earlier {
		if m.Status == domain.MiningOpen {
			open = &m
		} else {
			signals = signals.Except(m.Signals)
		}
	}
	if len(signals) == 0 {
		return domain.MiningCase{}, false, nil
	}
	if open == nil {
		m := domain.MiningCase{DeploymentID: id, Level: signals.Level(), Signals: signals, DetectedAt: now, LastSeenAt: now}
		return m, true, tx.CreateMiningCase(ctx, &m)
	}
	before := open.Level
	open.Signals = open.Signals.Merge(signals)
	if before != domain.MiningCertain {
		open.Level = open.Signals.Level()
	}
	open.LastSeenAt = now
	return *open, open.Level != before, tx.UpdateMiningCase(ctx, *open)
}

func miningMessage(news []miningNews, link string) mail.Message {
	m := mail.Message{Button: &mail.Button{Label: "Periksa di console", URL: link},
		Notes: []string{"Layanan tidak ditangguhkan otomatis. Lihat buktinya, lalu putuskan."}}
	if len(news) == 1 {
		m.Subject = news[0].name + " terdeteksi menambang kripto"
		if news[0].Level != domain.MiningCertain {
			m.Subject = news[0].name + " dicurigai menambang kripto"
		}
	} else {
		m.Subject = fmt.Sprintf("%d layanan dicurigai menambang kripto", len(news))
	}
	for n, c := range news {
		if n == maxNamed {
			m.Lines = append(m.Lines, fmt.Sprintf("Dan %d lainnya.", len(news)-maxNamed))
			break
		}
		reasons := []string{}
		for _, signal := range c.Signals {
			if text := describeSignal(signal); len(reasons) < 3 {
				reasons = append(reasons, text)
			}
		}
		m.Lines = append(m.Lines, c.name+": "+strings.Join(reasons, "; ")+".")
	}
	return m
}

func describeSignal(s domain.MiningSignal) string {
	switch s.Kind {
	case domain.MiningProcess:
		return "menjalankan program bernama " + s.Detail
	case domain.MiningCommand:
		return "program dijalankan dengan perintah mining " + s.Detail
	case domain.MiningSetting:
		return "environment variable berisi alamat pool " + s.Detail
	case domain.MiningProgram:
		return "program yang berjalan berisi kode mining " + s.Detail
	case domain.MiningPool:
		return "mencoba terhubung ke pool " + s.Detail
	case domain.MiningPort:
		return "mencoba terhubung ke port mining " + s.Detail
	default:
		return fmt.Sprintf("memakai %d%% CPU selama 6 jam tanpa pengunjung yang sebanding", s.Count)
	}
}

type MiningReport struct {
	Open     []repository.MiningRow `json:"open"`
	Resolved []repository.MiningRow `json:"resolved"`
	Nodes    []GuardedNode          `json:"nodes"`
}

// GuardedNode tells whether the guard works on a node.
type GuardedNode struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// ScannedAt is the last complete scan since the API started.
	ScannedAt *int64 `json:"scanned_at"`
	Problem   string `json:"problem"`
}

func (s *Mining) Report(ctx context.Context) (out MiningReport, err error) {
	if out.Open, err = s.Store.OpenMiningCases(ctx); err != nil {
		return out, err
	}
	if out.Resolved, err = s.Store.ResolvedMiningCases(ctx, resolvedShown); err != nil {
		return out, err
	}
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out.Nodes = []GuardedNode{}
	for _, n := range nodes {
		if guarded(n) {
			state := s.states[n.ID]
			out.Nodes = append(out.Nodes, GuardedNode{n.ID, n.Name, state.scannedAt, state.problem})
		}
	}
	return out, nil
}

func (s *Mining) openCase(ctx context.Context, id int64) (repository.MiningRow, error) {
	m, err := s.Store.MiningCaseByID(ctx, id)
	if err != nil {
		return m, orNotFound(err, "case")
	}
	if m.Status != domain.MiningOpen {
		return m, errDecided
	}
	return m, nil
}

var errDecided = domain.E(domain.KindConflict, "already_decided", "this case was already decided")

// Suspend stops the service in the background. The case closes once that
// worked, so an unreachable node leaves it open.
func (s *Mining) Suspend(ctx context.Context, id, by int64) error {
	m, err := s.openCase(ctx, id)
	if err != nil {
		return err
	}
	d, err := s.Store.DeploymentByID(ctx, m.DeploymentID)
	if err != nil {
		return err
	}
	switch {
	case d.Status == domain.StatusSuspended:
		return s.Store.InTx(ctx, func(tx *repository.Store) error {
			blamed, err := tx.BlameMining(ctx, d.ID)
			if err != nil {
				return err
			}
			first, err := tx.ResolveMiningCase(ctx, id, domain.MiningSuspended, by)
			if err != nil {
				return err
			}
			if !blamed || !first {
				return errDecided
			}
			return s.Deployments.Mail.suspendedForMining(ctx, tx, d)
		})
	case runs(d):
		if moving, err := s.Store.IsMoving(ctx, d.ID); err != nil {
			return err
		} else if moving {
			return errMoving
		}
		return s.Deployments.enqueue(job{id: d.ID, action: domain.ActionSuspend, miningCase: id, decidedBy: by})
	default:
		return domain.E(domain.KindConflict, "invalid_state", "wait until the current deployment finishes")
	}
}

// MarkSafe closes a case. The same signals open no new one for a while.
func (s *Mining) MarkSafe(ctx context.Context, id, by int64) error {
	if _, err := s.openCase(ctx, id); err != nil {
		return err
	}
	first, err := s.Store.ResolveMiningCase(ctx, id, domain.MiningSafe, by)
	if err == nil && !first {
		return errDecided
	}
	return err
}

// Restore brings back a service that was suspended for mining.
func (s *Mining) Restore(ctx context.Context, id, _ int64) error {
	m, err := s.Store.MiningCaseByID(ctx, id)
	if err != nil {
		return orNotFound(err, "case")
	}
	if m.Status != domain.MiningSuspended || !m.StillSuspended {
		return domain.E(domain.KindConflict, "invalid_state", "this service is not suspended for mining")
	}
	return s.Deployments.Request(ctx, m.DeploymentID, domain.ActionUnsuspend)
}
