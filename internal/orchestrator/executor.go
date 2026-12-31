// Package orchestrator deploys client sites onto VPS nodes.
package orchestrator

import (
	"context"
	"crypto/tls"
	"net"
	"time"
)

// Target is one node with its decrypted credential. Never log or serialize it.
type Target struct {
	NodeID     int64
	IP         string
	Port       int
	User       string
	AuthType   string
	Credential string
	// HostKey is the pinned key in authorized_keys format, empty before first contact.
	HostKey string
	// PinHostKey persists the key seen on first contact.
	PinHostKey func(key string) error
}

// Site is everything needed to render one deployment. Hosts, RepoOrImage and
// Port are validated when the order is created.
type Site struct {
	DeploymentID int64
	Name         string
	Hosts        []string
	Template     string
	RepoOrImage  string
	Port         int
	WhatsApp     string
	// Page is the rendered index.html, empty when content comes from elsewhere.
	Page  string
	RAMMB int
	CPU   float64
}

type NodeSpecs struct {
	CPUCores        int    `json:"cpu_cores"`
	RAMTotalMB      int    `json:"ram_total_mb"`
	RAMUsedMB       int    `json:"ram_used_mb"`
	DiskTotalGB     int    `json:"disk_total_gb"`
	DiskUsedGB      int    `json:"disk_used_gb"`
	DockerVersion   string `json:"docker_version"`
	DockerAvailable bool   `json:"docker_available"`
	// CaddyAvailable is false on a fresh node; the first deployment installs it.
	CaddyAvailable bool `json:"caddy_available"`
}

// LogFunc records one line. Lines with clientVisible set are shown to the
// client in Indonesian; the rest are for the superadmin.
type LogFunc func(level, message string, clientVisible bool)

// NodeExecutor runs deployment work on a node. Every method is idempotent, so
// interrupted work can be repeated.
type NodeExecutor interface {
	Probe(ctx context.Context, t Target) (NodeSpecs, error)
	Provision(ctx context.Context, t Target, s Site, log LogFunc) error
	Restart(ctx context.Context, t Target, s Site, log LogFunc) error
	Suspend(ctx context.Context, t Target, s Site, log LogFunc) error
	Unsuspend(ctx context.Context, t Target, s Site, log LogFunc) error
	Teardown(ctx context.Context, t Target, s Site, log LogFunc) error
	// CheckSSL reports whether the node serves a trusted certificate for host.
	CheckSSL(ctx context.Context, ip, host string) error
}

func checkTLS(ctx context.Context, addr, host string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}
