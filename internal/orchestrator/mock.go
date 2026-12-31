package orchestrator

import (
	"context"
	"fmt"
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

func (m MockExecutor) Provision(ctx context.Context, t Target, s Site, log LogFunc) error {
	image := "nginx:alpine"
	if s.Template == "docker_app" {
		image = s.RepoOrImage
	}
	return m.play(ctx, log,
		mockStep{"Menghubungkan ke server", true},
		mockStep{fmt.Sprintf("[mock] ssh handshake with %s@%s:%d ok", t.User, t.IP, t.Port), false},
		mockStep{"Menyiapkan berkas website", true},
		mockStep{fmt.Sprintf("[mock] docker pull %s: image is up to date", image), false},
		mockStep{"Menjalankan website", true},
		mockStep{fmt.Sprintf("[mock] container hc-site-%d started, %d MB RAM, %.2f CPU", s.DeploymentID, s.RAMMB, s.CPU), false},
		mockStep{fmt.Sprintf("[mock] caddy reloaded for %v", s.Hosts), false},
	)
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

func (m MockExecutor) Teardown(ctx context.Context, t Target, s Site, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] container hc-site-%d removed from %s", s.DeploymentID, t.IP), false})
}

func (MockExecutor) CheckSSL(context.Context, string, string) error { return nil }
