package orchestrator

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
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
	if s.MoveFilesFrom != nil {
		steps = append(steps, mockStep{"Memindahkan berkas aplikasi", true},
			mockStep{fmt.Sprintf("[mock] files copied from %s", s.MoveFilesFrom.IP), false})
	}
	if s.RestoreFiles != nil {
		steps = append(steps, mockStep{"Memulihkan berkas dari cadangan", true})
	}
	if s.Files != nil {
		steps = append(steps, mockStep{fmt.Sprintf("[mock] %d MB for files in %v", s.Files.LimitMB, s.Files.Folders), false})
	}
	if len(s.Photos) > 0 {
		steps = append(steps, mockStep{fmt.Sprintf("[mock] %d photos copied", len(s.Photos)), false})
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

func (m MockExecutor) Update(ctx context.Context, _ Target, s Site, log LogFunc) error {
	steps := []mockStep{{"Menyiapkan versi baru", true}}
	if source, _ := s.source(); source == "build" {
		steps = append(steps, mockStep{s.building(), true})
	}
	return m.play(ctx, log, append(steps,
		mockStep{fmt.Sprintf("[mock] container hc-site-%d-next started", s.DeploymentID), false},
		mockStep{stepCheck, true}, mockStep{stepSwitch, true},
		mockStep{fmt.Sprintf("[mock] container hc-site-%d replaced", s.DeploymentID), false})...)
}

// CheckUpdate finds a new version in every odd minute, to show both answers.
func (m MockExecutor) CheckUpdate(ctx context.Context, _ Target, s Site) (Versions, error) {
	version := func(n int64) string {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s %d", s.RepoOrImage, n))
		if domain.SourceOf(s.Template) == domain.TemplateDockerApp {
			return "sha256:" + hex.EncodeToString(sum[:])
		}
		return hex.EncodeToString(sum[:20])
	}
	minute := time.Now().Unix() / 60
	v := Versions{Current: version(minute / 2), Latest: version((minute + 1) / 2)}
	return v, m.play(ctx, func(string, string, bool) {}, mockStep{})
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

func (m MockExecutor) CheckFiles(_ context.Context, _ Target, deploymentIDs []int64) ([]FilesUsage, error) {
	out := []FilesUsage{}
	for _, id := range deploymentIDs {
		out = append(out, FilesUsage{DeploymentID: id, UsedMB: 48, Folders: []string{"/app/storage/app", domain.StorageDir}})
	}
	return out, nil
}

func (m MockExecutor) LimitFiles(context.Context, Target, int64, int) error { return nil }

func (m MockExecutor) FilesState(_ context.Context, _ Target, deploymentID int64) (string, error) {
	return fmt.Sprintf("simulated files of %d", deploymentID), nil
}

func (m MockExecutor) ExportFiles(_ context.Context, _ Target, deploymentID int64, w io.Writer) error {
	z := gzip.NewWriter(w)
	fmt.Fprintf(z, "simulated files of hc-site-%d\n", deploymentID) //nolint:errcheck // Close reports it
	return z.Close()
}

func (m MockExecutor) ImportFiles(_ context.Context, _ Target, _ int64, _ int, r io.Reader) error {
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

func (m MockExecutor) PrepareMove(ctx context.Context, v Move, log LogFunc) (MovePlan, error) {
	return MovePlan{Port: fmt.Sprint(v.port()), Status: "200", Pause: 3 * time.Second, SizeMB: 184}, m.play(ctx, log,
		mockStep{fmt.Sprintf("[mock] image, settings and certificates copied from %s to %s", v.From.IP, v.To.IP), false},
		mockStep{fmt.Sprintf("[mock] data copied for %s, database %t, files %t", v.Name, v.Database != nil, v.Files != nil), false})
}

func (m MockExecutor) SwitchMove(ctx context.Context, v Move, _ MovePlan, commit func() error, log LogFunc) error {
	v.paused(true)
	if err := m.play(ctx, log, mockStep{"[mock] last changes copied, both nodes have the same data", false}); err != nil {
		return err
	}
	return commit()
}

func (m MockExecutor) OpenMove(ctx context.Context, v Move, log LogFunc) error {
	v.paused(false)
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] %s forwards visitors to %s", v.From.IP, v.To.IP), false})
}

func (m MockExecutor) RevertMove(ctx context.Context, v Move, log LogFunc) error {
	return m.play(ctx, log, mockStep{"[mock] service started again on " + v.From.IP, false})
}

func (m MockExecutor) Relay(ctx context.Context, v Move, log LogFunc) error {
	return m.play(ctx, log, mockStep{fmt.Sprintf("[mock] %s forwards %v to %s", v.From.IP, v.Hosts, v.To.IP), false})
}

func (MockExecutor) CheckSSL(context.Context, string, string) error { return nil }
