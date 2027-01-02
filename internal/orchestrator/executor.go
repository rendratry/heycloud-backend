// Package orchestrator deploys client sites onto VPS nodes.
package orchestrator

import (
	"context"
	"crypto/tls"
	"io"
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
	// Branch is empty for the default branch of the repository.
	Branch string
	// GitToken makes a short-lived token that reads the repository, nil for a
	// public one. It is only used by Provision and Update.
	GitToken func(ctx context.Context) (string, error)
	Port     int
	WhatsApp string
	// Page is the rendered index.html, empty when content comes from elsewhere.
	Page string
	// Photos are shown on Page, at /photos/<name>.
	Photos []Photo
	RAMMB  int
	CPU    float64
	// Env is set in the container next to PORT and the database login.
	Env      []EnvVar
	Database *Database
	// MoveDatabaseFrom is the node that still holds the data.
	MoveDatabaseFrom *Target
	// RestoreDatabase opens the backup that the database starts with.
	RestoreDatabase func(ctx context.Context) (io.ReadCloser, error)
	// Files is what the application may keep on disk, nil for nothing.
	Files *Files
	// MoveFilesFrom is the node that still holds the files.
	MoveFilesFrom *Target
	// RestoreFiles opens the backup that the application starts with.
	RestoreFiles func(ctx context.Context) (io.ReadCloser, error)
	// RelayFrom is the address of the server that the site moved away from, while
	// that one still forwards visitors.
	RelayFrom string
	// Project is the checked .tar.gz of a project from a ZIP, only for Provision and Update.
	Project io.Reader
}

type Photo struct {
	Name string
	Size int64
	Open func() (io.ReadCloser, error)
}

type EnvVar struct{ Key, Value string }

// Database is a private database server next to the site.
type Database struct {
	Engine       string
	Password     string
	RootPassword string
	RAMMB        int
	CPU          float64
	LimitMB      int
	// Public is only set for a database without a backend.
	Public *PublicAccess
}

// Files are the folders of an application that outlive its container.
type Files struct {
	LimitMB int
	// Folders start with "+" to be kept in any case, or with "?" to be kept when
	// the image has them. Relative ones are in the working folder of the image.
	Folders []string
}

type FilesUsage struct {
	DeploymentID int64
	UsedMB       int
	// Folders are the kept ones, as absolute paths in the container.
	Folders []string
}

type DatabaseLimit struct {
	DeploymentID int64
	LimitMB      int
}

type DatabaseUsage struct {
	DeploymentID int64
	UsedMB       int
	OverLimit    bool
}

// ClientError is a failure the client can solve. Its message is Indonesian.
type ClientError struct{ Message string }

func (e *ClientError) Error() string { return e.Message }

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

// Versions are commits of a Git repository or digests of a Docker image.
type Versions struct {
	// Current is empty when it is not known.
	Current string
	Latest  string
}

// LogFunc records one line. Lines with clientVisible set are shown to the
// client in Indonesian, or as raw "output" lines; the rest are for the superadmin.
type LogFunc func(level, message string, clientVisible bool)

// NodeExecutor runs deployment work on a node. Every method is idempotent, so
// interrupted work can be repeated.
type NodeExecutor interface {
	Probe(ctx context.Context, t Target) (NodeSpecs, error)
	Provision(ctx context.Context, t Target, s Site, log LogFunc) error
	// Update brings a running application to the newest version of its source
	// with the settings in s. The old version serves visitors until the new one
	// works, and stays when it does not.
	Update(ctx context.Context, t Target, s Site, log LogFunc) error
	// CheckUpdate looks up the newest version of a Docker image or Git repository.
	CheckUpdate(ctx context.Context, t Target, s Site) (Versions, error)
	Restart(ctx context.Context, t Target, s Site, log LogFunc) error
	Suspend(ctx context.Context, t Target, s Site, log LogFunc) error
	Unsuspend(ctx context.Context, t Target, s Site, log LogFunc) error
	// Configure publishes changed Hosts without touching the running site.
	Configure(ctx context.Context, t Target, s Site, suspended bool, log LogFunc) error
	Teardown(ctx context.Context, t Target, s Site, log LogFunc) error
	// CheckDatabases measures databases on one node and makes those over their
	// limit read-only. Databases that cannot be measured are left out.
	CheckDatabases(ctx context.Context, t Target, limits []DatabaseLimit) ([]DatabaseUsage, error)
	// ExportDatabase writes a gzipped dump while the application keeps running.
	ExportDatabase(ctx context.Context, t Target, deploymentID int64, w io.Writer) error
	// ImportDatabase stops the application and replaces its data with a dump
	// from ExportDatabase. Restart brings the application back.
	ImportDatabase(ctx context.Context, t Target, deploymentID int64, r io.Reader) error
	// CheckFiles measures the files of applications on one node. Those that
	// cannot be measured are left out.
	CheckFiles(ctx context.Context, t Target, deploymentIDs []int64) ([]FilesUsage, error)
	// LimitFiles changes how much an application may store while it runs. Files
	// above a lower limit stay.
	LimitFiles(ctx context.Context, t Target, deploymentID int64, limitMB int) error
	// FilesState returns a value that changes whenever the files do.
	FilesState(ctx context.Context, t Target, deploymentID int64) (string, error)
	// ExportFiles writes a .tar.gz while the application keeps running.
	ExportFiles(ctx context.Context, t Target, deploymentID int64, w io.Writer) error
	// ImportFiles stops the application and replaces its files with those from
	// ExportFiles. Restart brings the application back.
	ImportFiles(ctx context.Context, t Target, deploymentID int64, limitMB int, r io.Reader) error
	// ApplyAccess replaces the list of addresses that may reach a public
	// database, also while it is suspended.
	ApplyAccess(ctx context.Context, t Target, s Site, log LogFunc) error
	MoveExecutor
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
