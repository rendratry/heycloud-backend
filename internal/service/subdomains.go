package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/dns"
	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
)

const (
	dnsRecheck = 5 * time.Minute
	dnsTimeout = 45 * time.Second
)

// pointSubdomain covers free subdomains only; clients manage custom domains.
// It reports whether the record is right now. A failure does not stop the
// deployment, because SyncDNS tries again.
func (s *Deployments) pointSubdomain(ctx context.Context, d domain.Deployment, node domain.Node, log orchestrator.LogFunc) bool {
	if d.Subdomain == nil {
		return true
	}
	host := *d.Subdomain + "." + s.SitesDomain
	if s.DNS == nil {
		log(domain.LevelWarn, fmt.Sprintf("DNS is not automated: create the A record %s -> %s yourself", host, node.IPAddress), false)
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	changed, err := s.DNS.Point(ctx, d.ID, host, node.IPAddress)
	if err != nil {
		log(domain.LevelError, fmt.Sprintf("DNS record %s -> %s failed: %v", host, node.IPAddress, err), false)
		return false
	}
	if changed {
		log(domain.LevelInfo, fmt.Sprintf("DNS record %s -> %s saved in Cloudflare", host, node.IPAddress), false)
		log(domain.LevelInfo, "Alamat "+host+" sudah diarahkan ke server", true)
	}
	return true
}

// SyncDNS repairs the records of live sites and removes those of names that no
// deployment holds any more.
func (s *Deployments) SyncDNS(ctx context.Context) error {
	records, err := s.DNS.Records(ctx)
	if err != nil {
		return fmt.Errorf("list DNS records: %w", err)
	}
	foreign := map[string]bool{}
	managed := map[string][]dns.Record{}
	for _, r := range records {
		label, ok := strings.CutSuffix(strings.ToLower(r.Name), "."+s.SitesDomain)
		if !ok || strings.Contains(label, ".") {
			continue
		}
		if _, own := s.DNS.Deployment(r); own {
			managed[label] = append(managed[label], r)
		} else {
			foreign[label] = true
		}
	}
	s.foreignNames.Store(&foreign)

	sites, err := s.Store.PublishedSubdomains(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, site := range sites {
		own := managed[site.Subdomain]
		if len(own) == 1 && s.DNS.Matches(own[0], site.ID, site.NodeIP) {
			continue
		}
		if err := s.repairDNS(ctx, site.ID); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", site.Subdomain, err))
		}
	}
	for label, own := range managed {
		for _, r := range own {
			if err := s.removeStaleDNS(ctx, label, r); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", label, err))
			}
		}
	}
	return errors.Join(errs...)
}

// repairDNS leaves a deployment alone while a job works on it.
func (s *Deployments) repairDNS(ctx context.Context, id int64) error {
	value, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	if !mu.TryLock() {
		return nil
	}
	defer mu.Unlock()
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return err
	}
	if d.NodeID == nil || d.Subdomain == nil || (d.Status != domain.StatusActive && d.Status != domain.StatusSuspended) {
		return nil
	}
	node, err := s.Store.NodeByID(ctx, *d.NodeID)
	if err != nil {
		return err
	}
	changed, err := s.DNS.Point(ctx, id, *d.Subdomain+"."+s.SitesDomain, node.IPAddress)
	if changed {
		s.logger(ctx, id, d.NodeID, domain.ActionHealthCheck)(domain.LevelInfo,
			fmt.Sprintf("DNS record %s.%s -> %s repaired in Cloudflare", *d.Subdomain, s.SitesDomain, node.IPAddress), false)
	}
	return err
}

func (s *Deployments) removeStaleDNS(ctx context.Context, label string, r dns.Record) error {
	held, err := s.Store.SubdomainTaken(ctx, label)
	if err != nil || held {
		return err
	}
	// An unknown deployment suggests an empty or restored database, and then
	// the site may well be live.
	id, _ := s.DNS.Deployment(r)
	if _, err := s.Store.DeploymentByID(ctx, id); errors.Is(err, sql.ErrNoRows) {
		slog.Warn("DNS record of an unknown deployment was left in place", "name", r.Name, "deployment_id", id)
		return nil
	} else if err != nil {
		return err
	}
	slog.Info("removing the DNS record of a released subdomain", "name", r.Name, "deployment_id", id)
	return s.DNS.Delete(ctx, r.ID)
}

// UsedElsewhere tells whether the zone has a record of our own services under
// this name, as of the last sync.
func (s *Deployments) UsedElsewhere(subdomain string) bool {
	names := s.foreignNames.Load()
	return names != nil && (*names)[subdomain]
}
