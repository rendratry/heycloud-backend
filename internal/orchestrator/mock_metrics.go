package orchestrator

import (
	"context"
	"math"
	"time"
)

func (m MockExecutor) Setup(ctx context.Context, t Target, log SetupLog) error {
	return m.play(ctx, func(level, message string, _ bool) { log(level, message) },
		mockStep{message: "Menghubungkan ke server"},
		mockStep{message: "[mock] ssh handshake with " + t.User + "@" + t.IP + " ok"},
		mockStep{message: "Memeriksa server dan memasang Docker"},
		mockStep{message: "Memasang Caddy untuk HTTPS dan data pengunjung"},
		mockStep{message: "Memasang Prometheus, node-exporter, dan cAdvisor"},
		mockStep{message: "Memeriksa data monitoring"},
	)
}

// wave is a made-up load between 0 and 1: busy by day, quiet at night, and
// different for every seed. The same moment always gives the same value.
func wave(seed int64, at time.Time) float64 {
	hours := float64(at.Unix()) / 3600
	s := float64(seed)
	day := 0.5 + 0.5*math.Sin((hours+7-8)/24*2*math.Pi) // lowest at 02:00 in Jakarta
	ripple := 0.5 + 0.25*math.Sin(hours*5.1+s*1.7) + 0.25*math.Sin(hours*23+s*2.9)
	return 0.65*day + 0.35*ripple
}

func (MockExecutor) node(id int64, at time.Time) map[string]float64 {
	load, size := wave(id, at), float64(1+(id+1)%2)
	return map[string]float64{
		"cpu_percent": 8 + 55*load, "load1": 4 * size * (0.1 + 0.6*load),
		"ram_used_mb": 8192 * size * (0.35 + 0.25*load), "ram_total_mb": 8192 * size,
		"disk_used_gb": 37 * size, "disk_total_gb": 160 * size,
		"net_in_bytes_per_second": 90_000 * load, "net_out_bytes_per_second": 1_400_000 * load,
		"requests_per_minute": 420 * load,
	}
}

func (MockExecutor) site(id int64, at time.Time) map[string]float64 {
	load, size := wave(id*7, at), float64(1+id*5%7)
	return map[string]float64{
		"requests_ok": 14 * size * load, "requests_client_error": 0.6 * load, "requests_server_error": 0.15 * size * math.Max(0, load-0.7),
		"bytes_out_per_second": 21_000 * size * load, "p95_ms": 35 + 60*load + 12*size,
		"cpu_cores": 0.02 * size * load, "ram_mb": 14 + 9*size + 6*load,
	}
}

func mockSeries(r Range, at func(time.Time) map[string]float64) Series {
	end := time.Now().Truncate(r.Step)
	start := end.Add(-r.Length)
	out := Series{From: start.UnixMilli(), StepMS: r.Step.Milliseconds(), Values: map[string][]*float64{}}
	for t := start; !t.After(end); t = t.Add(r.Step) {
		for k, v := range at(t) {
			out.Values[k] = append(out.Values[k], &v)
		}
	}
	return out
}

func (m MockExecutor) NodeNow(_ context.Context, t Target) (NodeMetrics, error) {
	v := m.node(t.NodeID, time.Now())
	return NodeMetrics{CPUPercent: v["cpu_percent"], Load1: v["load1"], RAMUsedMB: v["ram_used_mb"], RAMTotalMB: v["ram_total_mb"],
		DiskUsedGB: v["disk_used_gb"], DiskTotalGB: v["disk_total_gb"], NetInBytes: v["net_in_bytes_per_second"],
		NetOutBytes: v["net_out_bytes_per_second"], RequestsPerMinute: v["requests_per_minute"], UptimeSeconds: 12 * 86400}, nil
}

func (m MockExecutor) NodeSeries(_ context.Context, t Target, r Range) (Series, error) {
	return mockSeries(r, func(at time.Time) map[string]float64 { return m.node(t.NodeID, at) }), nil
}

func (m MockExecutor) SitesUsage(_ context.Context, _ Target, sites []SiteRef, r Range) (map[int64]SiteUsage, error) {
	out := map[int64]SiteUsage{}
	for _, s := range sites {
		var u SiteUsage
		points := 0.0
		for t := time.Now().Add(-r.Length); t.Before(time.Now()); t = t.Add(r.Step) {
			v := m.site(s.ID, t)
			minutes := r.Step.Minutes()
			u.Requests += (v["requests_ok"] + v["requests_client_error"] + v["requests_server_error"]) * minutes
			u.Errors += v["requests_server_error"] * minutes
			u.BytesOut += v["bytes_out_per_second"] * r.Step.Seconds()
			u.CPUCores += v["cpu_cores"]
			u.RAMMB += v["ram_mb"]
			p95 := v["p95_ms"]
			u.P95MS = &p95
			points++
		}
		u.CPUCores, u.RAMMB = u.CPUCores/points, u.RAMMB/points
		u.CPULimit, u.RAMLimitMB = 0.25, 128
		out[s.ID] = u
	}
	return out, nil
}

func (m MockExecutor) SiteSeries(_ context.Context, _ Target, site SiteRef, r Range) (Series, error) {
	return mockSeries(r, func(at time.Time) map[string]float64 { return m.site(site.ID, at) }), nil
}
