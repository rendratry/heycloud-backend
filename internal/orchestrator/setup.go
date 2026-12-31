package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/rendratry/heycloud-backend/deploy/templates"
)

// SetupLog records one line of a node setup, for the superadmin.
type SetupLog func(level, message string)

// SetupError is a problem the superadmin can solve. Its message is Indonesian.
type SetupError struct{ Message string }

func (e *SetupError) Error() string { return e.Message }

var setupErrors = map[int]string{
	30: "User SSH bukan root dan tidak bisa memakai sudo tanpa password. Pakai root, atau aktifkan sudo tanpa password untuk user ini.",
	31: "Sistem operasi server tidak didukung untuk pemasangan otomatis. Pakai Ubuntu, Debian, Fedora, AlmaLinux, atau Rocky Linux.",
	32: "Port 80 atau 443 sudah dipakai program lain di server. Hentikan program di log ini, lalu siapkan ulang.",
	34: "Server tidak mendukung loop device atau ext4, yang dipakai untuk berkas aplikasi pelanggan. Pakai VPS dengan virtualisasi penuh (KVM), bukan OpenVZ atau LXC.",
	33: "Prometheus tidak berhasil dijalankan. Periksa log ini.",
}

// Setup installs everything a node needs to host and to be monitored. It can
// be repeated on a node in use, also to update it.
func (e SSHExecutor) Setup(ctx context.Context, t Target, log SetupLog) error {
	caddyfile, err := renderConfig("Caddyfile.tmpl", map[string]any{"Email": e.ACMEEmail})
	if err != nil {
		return err
	}
	line := func(text string) { log("info", text) }

	log("info", "Menghubungkan ke server")
	err = withNode(ctx, t, func(c *connection) error {
		log("info", "Memeriksa server dan memasang Docker")
		return c.script(ctx, line, "prepare")
	})
	if err != nil {
		return explainSetup(err)
	}
	// A new login, because a user added to the docker group needs one.
	err = withNode(ctx, t, func(c *connection) error {
		if err := c.upload(ctx, nodeRoot+"/caddy/Caddyfile", caddyfile); err != nil {
			return err
		}
		log("info", "Memasang Caddy untuk HTTPS dan data pengunjung")
		if err := c.script(ctx, line, "caddy"); err != nil {
			return err
		}
		log("info", "Memasang Prometheus, node-exporter, cAdvisor, dan penghitung pengunjung")
		for file, source := range map[string]string{"compose.yml": "monitoring-compose.yml", "prometheus.yml": "prometheus.yml", "visits.py": "visits.py"} {
			body, err := templates.FS.ReadFile(source)
			if err != nil {
				return err
			}
			if err := c.upload(ctx, nodeRoot+"/monitoring/"+file, string(body)); err != nil {
				return err
			}
		}
		if err := c.script(ctx, line, "monitoring"); err != nil {
			return err
		}
		log("info", "Memeriksa data monitoring")
		return awaitTargets(ctx, prometheus{c})
	})
	return explainSetup(err)
}

func explainSetup(err error) error {
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		if message, known := setupErrors[exit.ExitStatus()]; known {
			return &SetupError{message}
		}
		return &SetupError{fmt.Sprintf("Langkah ini gagal dengan kode %d. Penyebabnya ada di baris log sebelumnya.", exit.ExitStatus())}
	}
	return err
}

// awaitTargets waits until Prometheus has read every source once.
func awaitTargets(ctx context.Context, p prometheus) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		samples, err := p.now(ctx, "up")
		missing := []string{}
		for _, job := range []string{"server", "containers", "websites"} {
			up := false
			for _, s := range samples {
				up = up || s.Metric["job"] == job && s.last() == 1
			}
			if !up {
				missing = append(missing, job)
			}
		}
		if err == nil && len(missing) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("Prometheus cannot be read through SSH: %w", err)
			}
			return fmt.Errorf("Prometheus gets no data from: %s", strings.Join(missing, ", "))
		case <-time.After(3 * time.Second):
		}
	}
}
