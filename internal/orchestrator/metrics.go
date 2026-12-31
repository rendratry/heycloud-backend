package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// Range is a period that ends now, and the distance between its points.
type Range struct {
	Length, Step time.Duration
}

// Ranges are the periods the console offers. Prometheus keeps 15 days.
var Ranges = map[string]Range{
	"1h":  {time.Hour, 30 * time.Second},
	"6h":  {6 * time.Hour, 2 * time.Minute},
	"24h": {24 * time.Hour, 10 * time.Minute},
	"7d":  {7 * 24 * time.Hour, time.Hour},
}

// window is what each point averages over. Prometheus reads every 15 seconds
// and a rate needs a few readings.
func (r Range) window() string { return seconds(max(r.Step, time.Minute)) }

func seconds(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) + "s" }

// NodeMetrics is the state of one server right now.
type NodeMetrics struct {
	CPUPercent        float64 `json:"cpu_percent"`
	Load1             float64 `json:"load1"`
	RAMUsedMB         float64 `json:"ram_used_mb"`
	RAMTotalMB        float64 `json:"ram_total_mb"`
	DiskUsedGB        float64 `json:"disk_used_gb"`
	DiskTotalGB       float64 `json:"disk_total_gb"`
	NetInBytes        float64 `json:"net_in_bytes_per_second"`
	NetOutBytes       float64 `json:"net_out_bytes_per_second"`
	RequestsPerMinute float64 `json:"requests_per_minute"`
	UptimeSeconds     float64 `json:"uptime_seconds"`
}

// SiteUsage covers one site over a period. CPU and memory include its database.
type SiteUsage struct {
	Requests float64 `json:"requests"`
	// Errors are the responses with a 5xx status.
	Errors   float64 `json:"errors"`
	BytesOut float64 `json:"bytes_out"`
	// P95MS is nil without requests: 95% of them were answered within this time.
	P95MS *float64 `json:"p95_ms"`
	// CPUCores and RAMMB are averages, limits are what the package allows.
	CPUCores   float64 `json:"cpu_cores"`
	CPULimit   float64 `json:"cpu_limit"`
	RAMMB      float64 `json:"ram_mb"`
	RAMLimitMB float64 `json:"ram_limit_mb"`
}

// Series holds values at From, From+StepMS and so on. nil means no data.
type Series struct {
	From   int64                 `json:"from"`
	StepMS int64                 `json:"step_ms"`
	Values map[string][]*float64 `json:"values"`
}

// SiteRef names a site in the metrics: containers by id, requests by host.
type SiteRef struct {
	ID    int64
	Hosts []string
}

// Monitor sets up nodes and reads what they measured.
type Monitor interface {
	Setup(ctx context.Context, t Target, log SetupLog) error
	NodeNow(ctx context.Context, t Target) (NodeMetrics, error)
	NodeSeries(ctx context.Context, t Target, r Range) (Series, error)
	// SitesUsage has an entry for every site.
	SitesUsage(ctx context.Context, t Target, sites []SiteRef, r Range) (map[int64]SiteUsage, error)
	SiteSeries(ctx context.Context, t Target, site SiteRef, r Range) (Series, error)
	// ClientReport is what the client may see of their own site.
	ClientReport(ctx context.Context, t Target, site SiteRef, r Range) (ClientReport, error)
	// Visits returns the visitors of the last days, for all sites on the node.
	Visits(ctx context.Context, t Target) ([]domain.DayVisits, error)
}

// ClientReport has CPU and memory only as shares of what the package allows.
type ClientReport struct {
	Series
	Totals ClientTotals `json:"totals"`
}

// ClientTotals cover the whole period.
type ClientTotals struct {
	Requests float64 `json:"requests"`
	// Errors are the responses with a 5xx status.
	Errors   float64 `json:"errors"`
	BytesOut float64 `json:"bytes_out"`
	// P95MS is nil without requests: 95% of them were answered within this time.
	P95MS *float64 `json:"p95_ms"`
}

// ErrMonitoringUnavailable means the node answers but Prometheus on it does not.
var ErrMonitoringUnavailable = errors.New("Prometheus on this node does not answer; set the node up again")

// prometheus reads the Prometheus of a node through its SSH connection.
type prometheus struct{ c *connection }

type sample struct {
	Metric map[string]string    `json:"metric"`
	Value  [2]json.RawMessage   `json:"value"`
	Values [][2]json.RawMessage `json:"values"`
}

// number reads a [time, "value"] pair. NaN and infinity count as no data.
func number(pair [2]json.RawMessage) (at, value float64, ok bool) {
	var text string
	if json.Unmarshal(pair[0], &at) != nil || json.Unmarshal(pair[1], &text) != nil {
		return 0, 0, false
	}
	value, err := strconv.ParseFloat(text, 64)
	return at, value, err == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func (s sample) last() float64 {
	_, v, _ := number(s.Value)
	return v
}

func (p prometheus) query(ctx context.Context, path string, form url.Values) ([]sample, error) {
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(context.Context, string, string) (net.Conn, error) {
		return p.c.client.Dial("tcp", "127.0.0.1:19090")
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://prometheus/api/v1/"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w (%v)", ErrMonitoringUnavailable, err)
	}
	defer res.Body.Close()
	var body struct {
		Error string `json:"error"`
		Data  struct {
			Result []sample `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("read Prometheus: %w", err)
	}
	if body.Error != "" {
		return nil, fmt.Errorf("Prometheus: %s", body.Error)
	}
	return body.Data.Result, nil
}

func (p prometheus) now(ctx context.Context, query string) ([]sample, error) {
	return p.query(ctx, "query", url.Values{"query": {query}})
}

type metric struct{ key, query string }

// union asks for several metrics at once and labels each with its key.
func union(metrics []metric) string {
	parts := make([]string, len(metrics))
	for i, m := range metrics {
		parts[i] = fmt.Sprintf(`label_replace(%s, "m", %q, "", "")`, m.query, m.key)
	}
	return strings.Join(parts, " or ")
}

func (p prometheus) series(ctx context.Context, metrics []metric, r Range) (Series, error) {
	step := int64(r.Step.Seconds())
	end := time.Now().Unix() / step * step
	start := end - int64(r.Length.Seconds())
	out := Series{From: start * 1000, StepMS: step * 1000, Values: map[string][]*float64{}}
	points := int((end-start)/step) + 1
	for _, m := range metrics {
		out.Values[m.key] = make([]*float64, points)
	}
	result, err := p.query(ctx, "query_range", url.Values{"query": {union(metrics)},
		"start": {strconv.FormatInt(start, 10)}, "end": {strconv.FormatInt(end, 10)}, "step": {strconv.FormatInt(step, 10)}})
	if err != nil {
		return out, err
	}
	for _, s := range result {
		values := out.Values[s.Metric["m"]]
		for _, pair := range s.Values {
			at, v, ok := number(pair)
			if i := (int64(at) - start) / step; ok && i >= 0 && int(i) < len(values) {
				values[i] = &v
			}
		}
	}
	return out, nil
}

const (
	requestCount = "caddy_http_request_duration_seconds_count"
	// The checks of NetChecker are HEAD requests, not visitors.
	visitors = `method!="HEAD"`
	// Caddy answers http:// with a redirect. The visit itself is the next request.
	noRedirect = visitors + `,code!="308"`
	// orZero tells a quiet period from one that was not measured.
	orZero    = ` or 0 * max(up{job="websites"})`
	publicNet = `{device!~"lo|docker.*|br-.*|veth.*|ifb.*"}`
)

func nodeMetrics(window string) []metric {
	return []metric{
		{"cpu_percent", `100 * (1 - avg(rate(node_cpu_seconds_total{mode="idle"}[` + window + `])))`},
		{"load1", `sum(node_load1)`},
		{"ram_used_mb", `sum(node_memory_MemTotal_bytes - node_memory_MemAvailable_bytes) / 1048576`},
		{"ram_total_mb", `sum(node_memory_MemTotal_bytes) / 1048576`},
		{"disk_used_gb", `max(node_filesystem_size_bytes{mountpoint="/"} - node_filesystem_free_bytes{mountpoint="/"}) / 1073741824`},
		{"disk_total_gb", `max(node_filesystem_size_bytes{mountpoint="/"}) / 1073741824`},
		{"net_in_bytes_per_second", `sum(rate(node_network_receive_bytes_total` + publicNet + `[` + window + `]))`},
		{"net_out_bytes_per_second", `sum(rate(node_network_transmit_bytes_total` + publicNet + `[` + window + `]))`},
		{"requests_per_minute", `60 * sum(rate(` + requestCount + `{` + noRedirect + `}[` + window + `]))` + orZero},
	}
}

func (SSHExecutor) NodeNow(ctx context.Context, t Target) (n NodeMetrics, err error) {
	err = withNode(ctx, t, func(c *connection) error {
		metrics := append(nodeMetrics("2m"), metric{"uptime_seconds", `time() - max(node_boot_time_seconds)`})
		result, err := prometheus{c}.now(ctx, union(metrics))
		if err != nil {
			return err
		}
		values := map[string]float64{}
		for _, s := range result {
			values[s.Metric["m"]] = s.last()
		}
		if values["ram_total_mb"] == 0 {
			return errors.New("node-exporter on this node reports nothing; set the node up again")
		}
		// The keys are the JSON names of NodeMetrics.
		raw, err := json.Marshal(values)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &n)
	})
	return n, err
}

func (SSHExecutor) NodeSeries(ctx context.Context, t Target, r Range) (out Series, err error) {
	err = withNode(ctx, t, func(c *connection) error {
		out, err = prometheus{c}.series(ctx, nodeMetrics(r.window()), r)
		return err
	})
	return out, err
}

// byService labels containers with hc-site-<id> or hc-db-<id>. cAdvisor keeps the
// name a container was created with, and updates create it under another one.
func byService(query string) string {
	return `label_replace(` + query + `, "service", "$1", "name", "(hc-[a-z]+-[0-9]+).*")`
}

func (SSHExecutor) SitesUsage(ctx context.Context, t Target, sites []SiteRef, r Range) (map[int64]SiteUsage, error) {
	const containers = `{name=~"hc-(site|db)-[0-9]+(-.+)?"}`
	period := seconds(r.Length)
	out := map[int64]SiteUsage{}
	owner := map[string]int64{}
	for _, s := range sites {
		out[s.ID] = SiteUsage{}
		for _, h := range s.Hosts {
			owner[h] = s.ID
		}
		owner[fmt.Sprintf("hc-site-%d", s.ID)], owner[fmt.Sprintf("hc-db-%d", s.ID)] = s.ID, s.ID
	}
	// Adds up the containers of a service at each moment, and averages only the
	// time that it had one.
	average := func(metric string) string {
		return `avg_over_time(sum by (service) (` + byService(metric) + `)[` + period + `:` + seconds(r.Step) + `])`
	}
	query := union([]metric{
		{"requests", `sum by (host) (increase(` + requestCount + `{` + noRedirect + `}[` + period + `]))`},
		{"errors", `sum by (host) (increase(` + requestCount + `{` + visitors + `,code=~"5.."}[` + period + `]))`},
		{"bytes", `sum by (host) (increase(caddy_http_response_size_bytes_sum{` + visitors + `}[` + period + `]))`},
		{"p95", `1000 * histogram_quantile(0.95, sum by (host, le) (increase(caddy_http_request_duration_seconds_bucket{` + noRedirect + `}[` + period + `])))`},
		{"cpu", average(`rate(container_cpu_usage_seconds_total` + containers + `[` + r.window() + `])`)},
		{"cpu_limit", `max by (service) (` + byService(`container_spec_cpu_quota`+containers+` / container_spec_cpu_period`+containers) + `)`},
		{"ram", average(`container_memory_working_set_bytes`+containers) + ` / 1048576`},
		{"ram_limit", `max by (service) (` + byService(`container_spec_memory_limit_bytes`+containers) + `) / 1048576`},
	})
	err := withNode(ctx, t, func(c *connection) error {
		result, err := prometheus{c}.now(ctx, query)
		for _, s := range result {
			id, known := owner[s.Metric["host"]+s.Metric["service"]]
			_, v, ok := number(s.Value)
			if !known || !ok {
				continue
			}
			u := out[id]
			switch s.Metric["m"] {
			case "requests":
				u.Requests += v
			case "errors":
				u.Errors += v
			case "bytes":
				u.BytesOut += v
			case "p95":
				// A site with two addresses shows its slower one.
				if u.P95MS == nil || v > *u.P95MS {
					u.P95MS = &v
				}
			case "cpu":
				u.CPUCores += v
			case "cpu_limit":
				u.CPULimit += v
			case "ram":
				u.RAMMB += v
			case "ram_limit":
				u.RAMLimitMB += v
			}
			out[id] = u
		}
		return err
	})
	return out, err
}

func (s SiteRef) hostFilter() string {
	hosts := make([]string, len(s.Hosts))
	for i, h := range s.Hosts {
		hosts[i] = regexp.QuoteMeta(h)
	}
	return fmt.Sprintf("host=~%q", strings.Join(hosts, "|"))
}

func siteMetrics(site SiteRef, window string) []metric {
	host := site.hostFilter()
	containers := fmt.Sprintf(`{name=~"hc-(site|db)-%d(-.+)?"}`, site.ID)
	perMinute := func(code string) string {
		return `60 * sum(rate(` + requestCount + `{` + host + `,` + code + `}[` + window + `]))` + orZero
	}
	return []metric{
		{"requests_ok", perMinute(`code=~"[123]..",` + noRedirect)},
		{"requests_client_error", perMinute(`code=~"4..",` + visitors)},
		{"requests_server_error", perMinute(`code=~"5..",` + visitors)},
		{"bytes_out_per_second", `sum(rate(caddy_http_response_size_bytes_sum{` + host + `,` + visitors + `}[` + window + `]))` + orZero},
		{"p95_ms", `1000 * histogram_quantile(0.95, sum by (le) (rate(caddy_http_request_duration_seconds_bucket{` + host + `,` + noRedirect + `}[` + window + `])))`},
		{"cpu_cores", `sum(rate(container_cpu_usage_seconds_total` + containers + `[` + window + `]))`},
		{"ram_mb", `sum(container_memory_working_set_bytes` + containers + `) / 1048576`},
	}
}

func (SSHExecutor) SiteSeries(ctx context.Context, t Target, site SiteRef, r Range) (out Series, err error) {
	err = withNode(ctx, t, func(c *connection) error {
		out, err = prometheus{c}.series(ctx, siteMetrics(site, r.window()), r)
		return err
	})
	return out, err
}

func clientMetrics(site SiteRef, window string) []metric {
	metrics := []metric{}
	for _, m := range siteMetrics(site, window) {
		if m.key != "cpu_cores" && m.key != "ram_mb" {
			metrics = append(metrics, m)
		}
	}
	// An application and its database have limits of their own, so one of them
	// can be full while the other is idle.
	for prefix, container := range map[string]string{"": "site", "database_": "db"} {
		// The suffix is there while an update runs next to the old version.
		name := fmt.Sprintf(`{name=~"hc-%s-%d(-.+)?"}`, container, site.ID)
		metrics = append(metrics,
			metric{prefix + "cpu_percent", `clamp_max(100 * max(sum by (name) (rate(container_cpu_usage_seconds_total` + name + `[` + window + `])) / max by (name) (container_spec_cpu_quota` + name +
				` / container_spec_cpu_period` + name + `)), 100)`},
			metric{prefix + "ram_percent", `clamp_max(100 * max(max by (name) (container_memory_working_set_bytes` + name + `) / max by (name) (container_spec_memory_limit_bytes` + name + ` > 0)), 100)`},
		)
	}
	return metrics
}

func (SSHExecutor) ClientReport(ctx context.Context, t Target, site SiteRef, r Range) (out ClientReport, err error) {
	err = withNode(ctx, t, func(c *connection) error {
		out, err = prometheus{c}.clientReport(ctx, site, r)
		return err
	})
	return out, err
}

func (p prometheus) clientReport(ctx context.Context, site SiteRef, r Range) (out ClientReport, err error) {
	if out.Series, err = p.series(ctx, clientMetrics(site, r.window()), r); err != nil {
		return out, err
	}
	host, period := site.hostFilter(), seconds(r.Length)
	result, err := p.now(ctx, union([]metric{
		{"requests", `sum(increase(` + requestCount + `{` + host + `,` + noRedirect + `}[` + period + `]))`},
		{"errors", `sum(increase(` + requestCount + `{` + host + `,` + visitors + `,code=~"5.."}[` + period + `]))`},
		{"bytes", `sum(increase(caddy_http_response_size_bytes_sum{` + host + `,` + visitors + `}[` + period + `]))`},
		{"p95", `1000 * histogram_quantile(0.95, sum by (le) (increase(caddy_http_request_duration_seconds_bucket{` + host + `,` + noRedirect + `}[` + period + `])))`},
	}))
	for _, s := range result {
		_, v, ok := number(s.Value)
		if !ok {
			continue
		}
		switch s.Metric["m"] {
		case "requests":
			out.Totals.Requests = v
		case "errors":
			out.Totals.Errors = v
		case "bytes":
			out.Totals.BytesOut = v
		case "p95":
			out.Totals.P95MS = &v
		}
	}
	return out, err
}

func (SSHExecutor) Visits(ctx context.Context, t Target) (out []domain.DayVisits, err error) {
	err = withNode(ctx, t, func(c *connection) error {
		var report bytes.Buffer
		if err := c.pipe(ctx, nil, &report, "visits"); err != nil {
			return err
		}
		out, err = parseVisits(report.Bytes())
		return err
	})
	return out, err
}

// parseVisits reads the report of visits.py.
func parseVisits(report []byte) ([]domain.DayVisits, error) {
	var days map[int64]map[int64][2]int64
	if err := json.Unmarshal(report, &days); err != nil {
		return nil, fmt.Errorf("read visits: %w", err)
	}
	out := []domain.DayVisits{}
	for day, sites := range days {
		for id, counts := range sites {
			out = append(out, domain.DayVisits{DeploymentID: id, Day: day, Visitors: counts[0], PageViews: counts[1]})
		}
	}
	return out, nil
}
