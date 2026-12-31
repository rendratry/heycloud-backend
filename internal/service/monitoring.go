package service

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	pollInterval = 30 * time.Second
	readTimeout  = 25 * time.Second
	// maxReads bounds how many nodes are read at the same time.
	maxReads = 20
)

// Monitoring reads what the nodes measure about themselves. History stays on
// each node; only the latest state is kept here, in memory.
type Monitoring struct {
	Store       *repository.Store
	Nodes       *Nodes
	Monitor     orchestrator.Monitor
	SitesDomain string

	mu           sync.Mutex
	states       map[int64]NodeState
	reports      map[reportKey]*report
	reportsSince time.Time
}

// NodeState is the result of the last reading.
type NodeState struct {
	NodeID int64 `json:"node_id"`
	// Metrics are the last known values, also while Error is set.
	Metrics    *orchestrator.NodeMetrics `json:"metrics"`
	MeasuredAt *int64                    `json:"measured_at"`
	// Error tells why the last reading failed.
	Error string `json:"error"`
}

func (s *Monitoring) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { every(ctx, visitsInterval, s.CollectVisits) })
	every(ctx, pollInterval, s.Poll)
	wg.Wait()
}

func monitored(n domain.Node) bool {
	return n.SetupStatus != domain.SetupNone && n.IsPrepared
}

// Poll reads every node once.
func (s *Monitoring) Poll(ctx context.Context) error {
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return err
	}
	eachNode(ctx, nodes, func(ctx context.Context, n domain.Node) {
		if !monitored(n) {
			return
		}
		var m orchestrator.NodeMetrics
		target, err := s.Nodes.Target(ctx, n)
		if err == nil {
			m, err = s.Monitor.NodeNow(ctx, target)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.states == nil {
			s.states = map[int64]NodeState{}
		}
		state := s.states[n.ID]
		state.NodeID, state.Error = n.ID, ""
		if err != nil {
			if state.Error = err.Error(); ctx.Err() == nil {
				slog.Warn("cannot read node metrics", "node_id", n.ID, "error", err)
			}
		} else {
			now := repository.Now()
			state.Metrics, state.MeasuredAt = &m, &now
		}
		s.states[n.ID] = state
	})
	return nil
}

func eachNode(ctx context.Context, nodes []domain.Node, fn func(context.Context, domain.Node)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxReads)
	for _, n := range nodes {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(ctx, readTimeout)
			defer cancel()
			fn(ctx, n)
		})
	}
	wg.Wait()
}

// States returns one entry per node, empty for nodes not read yet.
func (s *Monitoring) States(ctx context.Context) ([]NodeState, error) {
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]NodeState, len(nodes))
	for i, n := range nodes {
		if monitored(n) {
			out[i] = s.states[n.ID]
		}
		out[i].NodeID = n.ID
	}
	return out, nil
}

func period(name string) (orchestrator.Range, error) {
	if name == "" {
		name = "1h"
	}
	r, ok := orchestrator.Ranges[name]
	if !ok {
		return r, domain.E(domain.KindInvalid, "invalid_range", "range must be 1h, 6h, 24h or 7d")
	}
	return r, nil
}

func (s *Monitoring) target(ctx context.Context, n domain.Node) (orchestrator.Target, error) {
	if !monitored(n) {
		return orchestrator.Target{}, domain.E(domain.KindConflict, "not_monitored", "set this node up first")
	}
	return s.Nodes.Target(ctx, n)
}

func unreadable(err error) error {
	return domain.E(domain.KindUpstream, "monitoring_unavailable", "%s", err)
}

func (s *Monitoring) NodeSeries(ctx context.Context, id int64, name string) (orchestrator.Series, error) {
	var none orchestrator.Series
	r, err := period(name)
	if err != nil {
		return none, err
	}
	n, err := s.Nodes.Get(ctx, id)
	if err != nil {
		return none, err
	}
	target, err := s.target(ctx, n)
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	out, err := s.Monitor.NodeSeries(ctx, target, r)
	if err != nil {
		return none, unreadable(err)
	}
	return out, nil
}

func (s *Monitoring) ref(d repository.DeploymentRow) orchestrator.SiteRef {
	return orchestrator.SiteRef{ID: d.ID, Hosts: Hosts(d.Deployment, s.SitesDomain)}
}

func (s *Monitoring) SiteSeries(ctx context.Context, id int64, name string) (orchestrator.Series, error) {
	var none orchestrator.Series
	r, err := period(name)
	if err != nil {
		return none, err
	}
	d, err := s.Store.DeploymentRowByID(ctx, id)
	if err != nil {
		return none, orNotFound(err, "deployment")
	}
	if d.NodeID == nil {
		return none, domain.E(domain.KindConflict, "not_monitored", "this deployment is not on a node yet")
	}
	n, err := s.Nodes.Get(ctx, *d.NodeID)
	if err != nil {
		return none, err
	}
	target, err := s.target(ctx, n)
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	out, err := s.Monitor.SiteSeries(ctx, target, s.ref(d), r)
	if err != nil {
		return none, unreadable(err)
	}
	return out, nil
}

// SiteLoad is one row of the website list.
type SiteLoad struct {
	DeploymentID  int64                   `json:"deployment_id"`
	SiteName      string                  `json:"site_name"`
	Hostname      string                  `json:"hostname"`
	TemplateType  string                  `json:"template_type"`
	PackageName   string                  `json:"package_name"`
	PackageNameEN string                  `json:"package_name_en"`
	UserName      string                  `json:"user_name"`
	Status        domain.DeploymentStatus `json:"status"`
	NodeID        int64                   `json:"vps_node_id"`
	NodeName      string                  `json:"node_name"`
	// Usage is null when the node could not be read.
	Usage *orchestrator.SiteUsage `json:"usage"`
}

type SiteLoads struct {
	Sites []SiteLoad `json:"sites"`
	// FailedNodes are the ones whose sites have no usage.
	FailedNodes []string `json:"failed_nodes"`
}

// SiteLoads reads the traffic and load of every site, on one node or on all.
func (s *Monitoring) SiteLoads(ctx context.Context, nodeID int64, name string) (SiteLoads, error) {
	out := SiteLoads{Sites: []SiteLoad{}, FailedNodes: []string{}}
	r, err := period(name)
	if err != nil {
		return out, err
	}
	rows, err := s.Store.MonitoredSites(ctx, nodeID)
	if err != nil {
		return out, err
	}
	refs := map[int64][]orchestrator.SiteRef{}
	for _, d := range rows {
		refs[*d.NodeID] = append(refs[*d.NodeID], s.ref(d))
	}
	all, err := s.Store.Nodes(ctx)
	if err != nil {
		return out, err
	}
	nodes := []domain.Node{}
	for _, n := range all {
		if len(refs[n.ID]) > 0 {
			nodes = append(nodes, n)
		}
	}
	var mu sync.Mutex
	usage := map[int64]orchestrator.SiteUsage{}
	eachNode(ctx, nodes, func(ctx context.Context, n domain.Node) {
		var found map[int64]orchestrator.SiteUsage
		target, err := s.target(ctx, n)
		if err == nil {
			found, err = s.Monitor.SitesUsage(ctx, target, refs[n.ID], r)
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			out.FailedNodes = append(out.FailedNodes, n.Name)
			return
		}
		for id, u := range found {
			usage[id] = u
		}
	})
	for _, d := range rows {
		load := SiteLoad{DeploymentID: d.ID, SiteName: d.SiteName, TemplateType: d.TemplateType, PackageName: d.PackageName, PackageNameEN: d.PackageNameEN,
			UserName: d.UserName, Status: d.Status, NodeID: *d.NodeID, NodeName: *d.NodeName}
		if hosts := Hosts(d.Deployment, s.SitesDomain); len(hosts) > 0 {
			load.Hostname = hosts[0]
		}
		if u, ok := usage[d.ID]; ok {
			load.Usage = &u
		}
		out.Sites = append(out.Sites, load)
	}
	return out, nil
}
