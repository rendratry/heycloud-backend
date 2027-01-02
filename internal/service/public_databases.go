package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

// Databases without a backend. They are reached over the internet, encrypted,
// at <subdomain>:<port>, and only by the networks the client allows.

// Public ports. Servers and the firewalls in front of them must let these in.
// Outgoing connections of Linux start at 32768, so they never collide.
const (
	firstPublicPort = 20000
	lastPublicPort  = 29999
	// miningPort is blocked on every node, because miners use it.
	miningPort = 20128

	maxNetworks   = 50
	accessRecheck = time.Minute
	// actionAccess only exists in the job queue; its logs are health checks.
	actionAccess = "access"
)

type DatabaseSite struct {
	SiteName  string `json:"site_name" validate:"required,min=2,max=120"`
	Subdomain string `json:"subdomain" validate:"required,max=63"`
}

// newPublicDatabase drafts a database without a backend.
func (b *Billing) newPublicDatabase(ctx context.Context, userID, packageID int64, engine string, in *DatabaseSite) (*domain.Deployment, *domain.ClientDatabase, error) {
	if in == nil {
		return nil, nil, domain.E(domain.KindInvalid, "database_required", "this product needs database")
	}
	d, err := b.newDeployment(ctx, userID, packageID, Address{SiteName: in.SiteName, Subdomain: in.Subdomain})
	if err != nil {
		return nil, nil, err
	}
	d.TemplateType = domain.TemplateDatabase
	db, err := b.Deployments.newDatabase(packageID, engine)
	if err != nil {
		return nil, nil, err
	}
	ca, certificate, key, err := orchestrator.NewDatabaseTLS(*d.Subdomain + "." + b.SitesDomain)
	if err != nil {
		return nil, nil, err
	}
	if key, err = b.Deployments.Nodes.Cipher.Encrypt(key); err != nil {
		return nil, nil, err
	}
	db.TLSCA, db.TLSCertificate, db.EncryptedTLSKey = &ca, &certificate, &key
	port, err := b.freePort(ctx)
	db.PublicPort = &port
	return d, db, err
}

// freePort picks at random, so that a port says nothing about its neighbors.
func (b *Billing) freePort(ctx context.Context) (int, error) {
	for range 100 {
		port := firstPublicPort + rand.IntN(lastPublicPort-firstPublicPort+1)
		if port == miningPort {
			continue
		}
		if taken, err := b.Store.PublicPortTaken(ctx, port); err != nil || !taken {
			return port, err
		}
	}
	return 0, errors.New("no free public port for another database was found")
}

// publicAccess reads what the node needs to open a database.
func (s *Deployments) publicAccess(db domain.ClientDatabase) (*orchestrator.PublicAccess, error) {
	if db.PublicPort == nil || db.TLSCertificate == nil || db.EncryptedTLSKey == nil {
		return nil, fmt.Errorf("database %d has no public port or certificate", db.ID)
	}
	key, err := s.Nodes.Cipher.Decrypt(*db.EncryptedTLSKey)
	if err != nil {
		return nil, fmt.Errorf("read the key of the certificate: %w", err)
	}
	out := &orchestrator.PublicAccess{Port: *db.PublicPort, Open: db.AllowedNetworks == nil, Certificate: *db.TLSCertificate, Key: key}
	for _, n := range db.AllowedNetworks {
		out.Networks = append(out.Networks, n.CIDR)
	}
	return out, nil
}

// PublicLogin is what the client enters in their own programs.
func (s *Deployments) PublicLogin(d domain.Deployment, db domain.ClientDatabase, login domain.DatabaseLogin) domain.DatabaseLogin {
	return login.Public(db.Engine, Hosts(d, s.SitesDomain)[0], *db.PublicPort)
}

type AccessInput struct {
	// Open lets every address connect. The login and encryption stay required.
	Open     *bool            `json:"open" validate:"required"`
	Networks []domain.Network `json:"networks" validate:"max=50"`
}

// cleanNetworks normalizes what clients type: single addresses and ranges.
func cleanNetworks(in []domain.Network) (domain.NetworkList, error) {
	out := domain.NetworkList{}
	seen := map[string]bool{}
	for _, n := range in {
		text := strings.TrimSpace(n.CIDR)
		if !strings.Contains(text, "/") {
			text += "/32"
		}
		p, err := netip.ParsePrefix(text)
		if err != nil || !p.Addr().Is4() || p.Bits() < 8 {
			return nil, domain.E(domain.KindInvalid, "invalid_network", "%q is not an IPv4 address or a range from /8 to /32", n.CIDR)
		}
		p = p.Masked()
		if a := p.Addr(); !a.IsGlobalUnicast() || a.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(a) {
			return nil, domain.E(domain.KindInvalid, "private_network", "%s is a private address, which never reaches this database; use the public address", n.CIDR)
		}
		if seen[p.String()] {
			continue
		}
		seen[p.String()] = true
		note := []rune(strings.Join(strings.Fields(n.Note), " "))
		out = append(out, domain.Network{CIDR: p.String(), Note: string(note[:min(len(note), 60)])})
	}
	return out, nil
}

// SetAccess replaces the list of networks that may connect. The node gets it in
// the background.
func (s *Deployments) SetAccess(ctx context.Context, d domain.Deployment, in AccessInput) error {
	if !d.IsDatabase() {
		return domain.E(domain.KindConflict, "not_a_public_database", "only a database without a backend is reachable from outside")
	}
	var networks domain.NetworkList
	if !*in.Open {
		var err error
		if networks, err = cleanNetworks(in.Networks); err != nil {
			return err
		}
	}
	ok, err := s.Store.SetAllowedNetworks(ctx, d.ID, networks)
	if err != nil {
		return err
	}
	if !ok {
		return domain.NotFound("database")
	}
	message := "Akses diubah: hanya alamat IP di daftar yang boleh tersambung"
	switch {
	case *in.Open:
		message = "Akses diubah: semua alamat IP boleh tersambung"
	case len(networks) == 0:
		message = "Akses diubah: tidak ada alamat IP yang boleh tersambung"
	}
	s.logger(ctx, d.ID, d.NodeID, domain.ActionHealthCheck)(domain.LevelInfo, message, true)
	select {
	case s.jobs <- job{id: d.ID, action: actionAccess}:
	default: // SyncAccess finds it
	}
	return nil
}

// SyncAccess gives nodes the lists they do not have yet.
func (s *Deployments) SyncAccess(ctx context.Context) error {
	ids, err := s.Store.StaleAccess(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.applyAccess(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("access list of deployment %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// applyAccess leaves a deployment alone while a job works on it. That job
// brings the current list, or SyncAccess comes back.
func (s *Deployments) applyAccess(ctx context.Context, id int64) error {
	value, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	if !mu.TryLock() {
		return nil
	}
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	db, err := s.Store.DatabaseOf(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return err
	}
	// Before that, and after a move, provisioning brings the list.
	if db.Status != domain.DatabaseActive || db.AccessRevision == db.AppliedRevision || d.NodeID == nil || db.NodeID == nil || *db.NodeID != *d.NodeID {
		return nil
	}
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return err
	}
	site, err := s.site(ctx, d, pkg)
	if err != nil {
		return err
	}
	current, err := s.attachDatabase(ctx, d, &site)
	if err != nil || current == nil {
		return err
	}
	_, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return err
	}
	log := s.logger(ctx, id, d.NodeID, domain.ActionHealthCheck)
	if err := s.Executor.ApplyAccess(ctx, target, site, log); err != nil {
		return err
	}
	if err := s.updateRelay(ctx, d, site, log); err != nil {
		return err
	}
	if err := s.Store.AccessApplied(ctx, current.ID, current.AccessRevision); err != nil {
		return err
	}
	slog.Info("access list applied", "deployment_id", id, "revision", current.AccessRevision)
	return nil
}
