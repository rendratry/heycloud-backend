package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/deploy/templates"
	"github.com/rendratry/heycloud-backend/internal/domain"
)

// MinerScanner finds sites that mine cryptocurrency, and blocks mining pools.
type MinerScanner interface {
	// ScanMiners returns the signals per deployment. It can return both signals
	// and an error, when only a part of the checks worked.
	ScanMiners(ctx context.Context, t Target, sites []SiteRef, pools map[netip.Addr]string) (map[int64]domain.MiningSignals, error)
}

const (
	// minAttempts keeps a single stray connection from being reported.
	minAttempts = 5

	busyPeriod = 6 * time.Hour
	// A site is busy when it averaged this share of its CPU limit,
	busyShare = 0.85
	// and spent this many seconds of CPU per request it answered.
	busyPerRequest = 10
)

func (SSHExecutor) ScanMiners(ctx context.Context, t Target, sites []SiteRef, pools map[netip.Addr]string) (map[int64]domain.MiningSignals, error) {
	out := map[int64]domain.MiningSignals{}
	err := withNode(ctx, t, func(c *connection) error {
		script, err := templates.FS.ReadFile("guard.sh")
		if err != nil {
			return err
		}
		if err := c.upload(ctx, nodeRoot+"/guard/guard.sh", string(script)); err != nil {
			return err
		}
		if len(pools) > 0 {
			addresses := ""
			for ip := range pools {
				addresses += ip.String() + "\n"
			}
			if err := c.upload(ctx, nodeRoot+"/guard/pools", addresses); err != nil {
				return err
			}
		}
		lines := []string{}
		scanErr := c.script(ctx, func(line string) { lines = append(lines, line) }, "guard")
		found, complete := parseGuard(lines, sites, pools)
		out = found
		if scanErr != nil || !complete {
			scanErr = fmt.Errorf("the miner scan stopped early (%v): %s", scanErr, strings.Join(lines[max(0, len(lines)-5):], "; "))
		}
		busy, busyErr := busySites(ctx, prometheus{c}, sites)
		for id, signal := range busy {
			out[id] = append(out[id], signal)
		}
		return errors.Join(scanErr, busyErr)
	})
	return out, err
}

// parseGuard reads the output of guard.sh. Other lines come from the tools it
// runs. A client's address leads back to the site through its subnet.
func parseGuard(lines []string, sites []SiteRef, pools map[netip.Addr]string) (out map[int64]domain.MiningSignals, complete bool) {
	out = map[int64]domain.MiningSignals{}
	byName, bySubnet := map[string]int64{}, map[netip.Prefix]int64{}
	for _, s := range sites {
		byName[fmt.Sprintf("hc-site-%d", s.ID)] = s.ID
		bySubnet[netip.MustParsePrefix(Site{DeploymentID: s.ID}.subnet())] = s.ID
	}
	for _, line := range lines {
		f := strings.Split(line, "\t")
		switch {
		case line == "done":
			complete = true
		case len(f) == 4 && f[0] == "hit":
			// An update runs the new version as "-next" beside the old one.
			if id, known := byName[strings.TrimSuffix(f[1], "-next")]; known {
				out[id] = out[id].Merge(domain.MiningSignals{{Kind: f[2], Detail: strings.TrimSpace(f[3])}})
			}
		case len(f) == 5 && f[0] == "net":
			from, err := netip.ParseAddr(f[1])
			packets, _ := strconv.Atoi(f[4])
			if err != nil {
				continue
			}
			subnet, _ := from.Prefix(28)
			id, known := bySubnet[subnet]
			if !known {
				continue
			}
			signal := domain.MiningSignal{Kind: f[2], Detail: f[3], Count: packets}
			if to, err := netip.ParseAddr(f[3]); err == nil {
				if name := pools[to]; name != "" {
					signal.Detail = name
				}
			}
			// Several addresses of one pool, or containers of one site, are one signal.
			if i := slices.IndexFunc(out[id], func(s domain.MiningSignal) bool { return s.Kind == signal.Kind && s.Detail == signal.Detail }); i >= 0 {
				out[id][i].Count += packets
			} else {
				out[id] = append(out[id], signal)
			}
		}
	}
	for id, signals := range out {
		signals = slices.DeleteFunc(signals, func(s domain.MiningSignal) bool {
			return (s.Kind == domain.MiningPool || s.Kind == domain.MiningPort) && s.Count < minAttempts
		})
		if out[id] = signals; len(signals) == 0 {
			delete(out, id)
		}
	}
	return out, complete
}

// busySites finds sites that used nearly all of their CPU for hours, without
// the visitors that would explain it. This also catches unknown and encrypted
// miners, but honest background work looks the same.
func busySites(ctx context.Context, p prometheus, sites []SiteRef) (map[int64]domain.MiningSignal, error) {
	// An update starts the new version as "-next" and renames it. cAdvisor can
	// keep the first name, so both count as the same site.
	const containers = `{name=~"hc-site-[0-9]+(-next)?"}`
	site := func(value string) string {
		return `label_replace(` + value + `, "name", "$1", "name", "(hc-site-[0-9]+)-next")`
	}
	period := seconds(busyPeriod)
	// Over the whole period at once: a container that started later has a low rate.
	cores := `sum by (name) (` + site(`rate(container_cpu_usage_seconds_total`+containers+`[`+period+`])`) + `)`
	result, err := p.now(ctx, union([]metric{
		{"cores", cores},
		{"limit", `max by (name) (` + site(`container_spec_cpu_quota`+containers+` / container_spec_cpu_period`+containers) + `)`},
		{"requests", `sum by (host) (increase(` + requestCount + `{` + noRedirect + `}[` + period + `]))`},
	}))
	if err != nil {
		return nil, err
	}
	values, requests := map[string]map[string]float64{}, map[string]float64{}
	for _, s := range result {
		_, v, ok := number(s.Value)
		if !ok {
			continue
		}
		if s.Metric["m"] == "requests" {
			requests[s.Metric["host"]] += v
			continue
		}
		name := s.Metric["name"]
		if values[name] == nil {
			values[name] = map[string]float64{}
		}
		values[name][s.Metric["m"]] = v
	}
	out := map[int64]domain.MiningSignal{}
	for _, s := range sites {
		v := values[fmt.Sprintf("hc-site-%d", s.ID)]
		answered := 0.0
		for _, h := range s.Hosts {
			answered += requests[h]
		}
		if share, busy := busyWithoutVisitors(v["cores"], v["limit"], answered); busy {
			out[s.ID] = domain.MiningSignal{Kind: domain.MiningCPU, Count: share}
		}
	}
	return out, nil
}

func busyWithoutVisitors(cores, limit, requests float64) (percent int, busy bool) {
	if limit <= 0 {
		return 0, false
	}
	share := cores / limit
	return min(100, int(share*100+0.5)), share >= busyShare && cores*busyPeriod.Seconds() >= busyPerRequest*requests
}

var mockMiner = regexp.MustCompile(`^(miner|busy)`)

// ScanMiners reports sites whose address starts with "miner" or "busy", so that
// the console can be tried without a server.
func (MockExecutor) ScanMiners(_ context.Context, _ Target, sites []SiteRef, _ map[netip.Addr]string) (map[int64]domain.MiningSignals, error) {
	out := map[int64]domain.MiningSignals{}
	for _, s := range sites {
		if len(s.Hosts) == 0 {
			continue
		}
		switch mockMiner.FindString(s.Hosts[0]) {
		case "miner":
			out[s.ID] = domain.MiningSignals{{Kind: domain.MiningProcess, Detail: "xmrig"}, {Kind: domain.MiningPool, Detail: "pool.supportxmr.com", Count: 148},
				{Kind: domain.MiningCPU, Count: 99}}
		case "busy":
			out[s.ID] = domain.MiningSignals{{Kind: domain.MiningCPU, Count: 97}}
		}
	}
	return out, nil
}
