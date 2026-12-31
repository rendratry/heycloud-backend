package orchestrator

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"time"
)

// MockExecutor simulates provisioning so the full flow runs without a VPS.
type MockExecutor struct {
	StepDelay time.Duration
}

type mockStep struct {
	message string
	visible bool
}

func (m MockExecutor) play(ctx context.Context, log LogFunc, steps ...mockStep) error {
	for _, s := range steps {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.StepDelay):
		}
		log("info", s.message, s.visible)
	}
	return nil
}

func (m MockExecutor) Probe(ctx context.Context, t Target) (NodeSpecs, error) {
	select {
	case <-ctx.Done():
		return NodeSpecs{}, ctx.Err()
	case <-time.After(m.StepDelay):
	}
	size := 1 + int((t.NodeID+1)%2)
	return NodeSpecs{
		CPUCores: 4 * size, RAMTotalMB: 8192 * size, RAMUsedMB: 2310 * size, DiskTotalGB: 160 * size, DiskUsedGB: 37 * size,
		DockerVersion: "mock", DockerAvailable: true, CaddyAvailable: true,
	}, nil
}

func (m MockExecutor) ApplyAccess(ctx context.Context, t Target, s Site, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] gate hc-gate-%d reloaded on %s: open %t, networks %v", s.DeploymentID, t.IP, s.Database.Public.Open, s.Database.Public.Networks), false})
}

func (m MockExecutor) Provision(ctx context.Context, t Target, s Site, log LogFunc) error {
	steps := []mockStep{
		{"Menghubungkan ke server", true},
		{fmt.Sprintf("[mock] ssh handshake with %s@%s:%d ok", t.User, t.IP, t.Port), false},
		{s.preparing(), true},
	}
	if s.MoveDatabaseFrom != nil {
		steps = append(steps, mockStep{"Memindahkan database", true},
			mockStep{fmt.Sprintf("[mock] database copied from %s", s.MoveDatabaseFrom.IP), false})
	}
	if s.Database != nil {
		steps = append(steps, mockStep{fmt.Sprintf("[mock] container hc-db-%d started, %s, %d MB RAM", s.DeploymentID, s.Database.Engine, s.Database.RAMMB), false})
	}
	if s.RestoreDatabase != nil {
		steps = append(steps, mockStep{"Memulihkan database dari cadangan", true})
	}
	if s.isDatabase() {
		return m.play(ctx, log, append(steps, mockStep{"Menjalankan database", true},
			mockStep{fmt.Sprintf("[mock] container hc-gate-%d started on port %d", s.DeploymentID, s.Database.Public.Port), false})...)
	}
	running := "Menjalankan website"
	if s.isApp() {
		running = "Menjalankan aplikasi"
	}
	if source, _ := s.source(); source == "build" {
		steps = append(steps, mockStep{s.building(), true}, mockStep{"[mock] built " + s.RepoOrImage, false})
	} else {
		steps = append(steps, mockStep{fmt.Sprintf("[mock] docker pull %s: image is up to date", s.image()), false})
	}
	return m.play(ctx, log, append(steps,
		mockStep{running, true},
		mockStep{fmt.Sprintf("[mock] container hc-site-%d started, %d MB RAM, %.2f CPU", s.DeploymentID, s.RAMMB, s.CPU), false},
		mockStep{fmt.Sprintf("[mock] caddy reloaded for %v", s.Hosts), false},
	)...)
}

func (m MockExecutor) CheckDatabases(_ context.Context, _ Target, limits []DatabaseLimit) ([]DatabaseUsage, error) {
	out := []DatabaseUsage{}
	for _, l := range limits {
		out = append(out, DatabaseUsage{DeploymentID: l.DeploymentID, UsedMB: 12, OverLimit: 12 > l.LimitMB})
	}
	return out, nil
}

func (m MockExecutor) ExportDatabase(_ context.Context, _ Target, deploymentID int64, w io.Writer) error {
	z := gzip.NewWriter(w)
	fmt.Fprintf(z, "-- simulated dump of hc-db-%d\n", deploymentID) //nolint:errcheck // Close reports it
	return z.Close()
}

func (m MockExecutor) ImportDatabase(_ context.Context, _ Target, _ int64, r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

func (m MockExecutor) Restart(ctx context.Context, _ Target, s Site, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] container hc-site-%d restarted", s.DeploymentID), false})
}

func (m MockExecutor) Suspend(ctx context.Context, _ Target, s Site, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] container hc-site-%d stopped, notice page published", s.DeploymentID), false})
}

func (m MockExecutor) Unsuspend(ctx context.Context, _ Target, s Site, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] container hc-site-%d started", s.DeploymentID), false})
}

func (m MockExecutor) Configure(ctx context.Context, _ Target, s Site, _ bool, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] caddy reloaded for %v", s.Hosts), false})
}

func (m MockExecutor) Teardown(ctx context.Context, t Target, s Site, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] container hc-site-%d removed from %s", s.DeploymentID, t.IP), false})
}

func (MockExecutor) CheckSSL(context.Context, string, string) error { return nil }
