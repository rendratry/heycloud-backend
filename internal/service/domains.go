package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	domainRecheck = time.Minute
	lookupTimeout = 8 * time.Second
)

// Resolver looks up public DNS. *net.Resolver implements it.
type Resolver interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// CleanDomain normalizes a custom domain, or tells why it cannot be used. Our
// own domains are refused: free addresses go through CheckSubdomain, and nobody
// gets a name below the company domain.
func CleanDomain(name, sitesDomain string) (string, error) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	_, err := publicsuffix.EffectiveTLDPlusOne(name)
	if err != nil || len(name) > 253 || !domainPattern.MatchString(name) ||
		within(name, sitesDomain) || within(name, domain.CompanyDomain) {
		return "", domain.E(domain.KindInvalid, "invalid_custom_domain", "custom_domain is not a valid domain name")
	}
	return name, nil
}

func within(name, zone string) bool { return name == zone || strings.HasSuffix(name, "."+zone) }

// DNSHost is the name to enter in the DNS settings of the registered domain:
// "www" for www.toko.co.id, and "@" for toko.co.id, where the DNS standard
// does not allow a CNAME.
func DNSHost(name string) string {
	zone, err := publicsuffix.EffectiveTLDPlusOne(name)
	if err != nil || zone == name {
		return "@"
	}
	return strings.TrimSuffix(name, "."+zone)
}

// subdomainFor picks the free subdomain of a site that was ordered with only a
// custom domain. The domain needs it as the target of its CNAME.
func (b *Billing) subdomainFor(ctx context.Context, customDomain string) (string, error) {
	base := strings.ReplaceAll(strings.TrimPrefix(customDomain, "www."), ".", "-")
	base = strings.Trim(base[:min(len(base), 50)], "-")
	if usesOurName(base) {
		base = "situs"
	}
	name := base
	for range 5 {
		got, err := b.CheckSubdomain(ctx, name)
		var known *domain.Error
		if !errors.As(err, &known) {
			return got, err
		}
		if known.Kind == domain.KindInvalid { // such as xn--
			base = "situs"
		}
		name = base + "-" + strings.ToLower(rand.Text()[:6])
	}
	return "", errors.New("no free subdomain found for " + customDomain)
}

var errDomainLocked = domain.E(domain.KindConflict, "invalid_state",
	"the domain cannot be changed while the deployment is queued, provisioning, suspended or cancelled")

// SetDomain adds, replaces or, with an empty name, removes the custom domain.
// The site keeps running on its subdomain meanwhile.
func (s *Deployments) SetDomain(ctx context.Context, d domain.Deployment, name string) error {
	if d.IsDatabase() {
		return domain.E(domain.KindConflict, "not_a_website", "a database is reached at its own address, without a custom domain")
	}
	var wanted *string
	if name != "" {
		clean, err := CleanDomain(name, s.SitesDomain)
		if err != nil {
			return err
		}
		// Both names of a domain that was bought here work anyway.
		if bare, www := strings.CutPrefix(clean, "www."); www {
			owned, err := s.Store.OwnsDomain(ctx, d.UserID, bare)
			if err != nil {
				return err
			}
			if owned {
				clean = bare
			}
		}
		wanted = &clean
	}
	if wanted == nil && d.CustomDomain == nil || wanted != nil && d.CustomDomain != nil && *wanted == *d.CustomDomain {
		return nil
	}
	ok, err := s.Store.SetDomain(ctx, d.ID, wanted)
	if repository.IsDuplicate(err) {
		ok, err = s.claimDomain(ctx, d, *wanted)
	}
	if err != nil {
		return err
	}
	if !ok {
		return errDomainLocked
	}
	log := s.logger(ctx, d.ID, d.NodeID, domain.ActionHealthCheck)
	if wanted == nil {
		log(domain.LevelInfo, "Domain "+*d.CustomDomain+" dilepas", true)
	} else {
		log(domain.LevelInfo, "Domain "+*wanted+" ditambahkan, menunggu pengaturan DNS", true)
	}
	s.wakeDomain(d.ID)
	return nil
}

// claimDomain takes a domain over from another deployment. A CNAME to this
// site's own subdomain proves that the client controls the domain, so nobody
// can block a domain by adding it first.
func (s *Deployments) claimDomain(ctx context.Context, d domain.Deployment, name string) (ok bool, err error) {
	owned, err := s.Store.OwnsDomain(ctx, d.UserID, name)
	if err != nil {
		return false, err
	}
	if !owned && (s.Resolver == nil || d.Subdomain == nil || !s.isAlias(ctx, name, *d.Subdomain+"."+s.SitesDomain)) {
		return false, domain.E(domain.KindConflict, "domain_taken", "another deployment uses this domain; point its CNAME at this site first to take it over")
	}
	var holder int64
	err = s.Store.InTx(ctx, func(tx *repository.Store) error {
		if holder, err = tx.ReleaseDomain(ctx, name); err != nil {
			return err
		}
		if ok, err = tx.SetDomain(ctx, d.ID, &name); err == nil && !ok {
			err = errDomainLocked // and give the domain back
		}
		return err
	})
	if err != nil {
		return false, err
	}
	if holder != 0 {
		s.logger(ctx, holder, nil, domain.ActionHealthCheck)(domain.LevelWarn,
			"Domain "+name+" dilepas karena DNS-nya sekarang mengarah ke layanan lain", true)
		s.wakeDomain(holder)
	}
	return true, nil
}

func (s *Deployments) isAlias(ctx context.Context, host, target string) bool {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	name, err := s.followCNAME(ctx, host)
	return err == nil && name == target
}

// followCNAME returns the last name of a chain, or the first one of ours. The
// resolver only reports one step at a time.
func (s *Deployments) followCNAME(ctx context.Context, host string) (string, error) {
	for range 8 {
		next, err := s.Resolver.LookupCNAME(ctx, host)
		if err != nil {
			return "", err
		}
		next = strings.ToLower(strings.TrimSuffix(next, "."))
		if next == host || strings.HasSuffix(next, "."+s.SitesDomain) {
			return next, nil
		}
		host = next
	}
	return "", errors.New("the CNAME chain is too long")
}

// lookUpDomain tells where a custom domain leads. An error means that DNS did
// not answer, which says nothing about the domain.
//
// nodeIPs are the servers that serve it: more than one while the site moves.
func (s *Deployments) lookUpDomain(ctx context.Context, host, target string, nodeIPs ...string) (string, error) {
	if s.Resolver == nil {
		return domain.DomainConnected, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	missing := func(err error) bool {
		var dnsErr *net.DNSError
		return errors.As(err, &dnsErr) && dnsErr.IsNotFound
	}
	name, err := s.followCNAME(ctx, host)
	if missing(err) {
		return domain.DomainMissing, nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case name == target:
		return domain.DomainConnected, nil
	case strings.HasSuffix(name, "."+s.SitesDomain):
		// Another client's site, even when it runs on the same node.
		return domain.DomainElsewhere, nil
	}
	// Bare domains use an A record, or a CNAME that their DNS provider
	// flattens into one. Every address must match, because a leftover one
	// would take some of the visitors and break the certificate.
	addresses, err := s.Resolver.LookupHost(ctx, host)
	if missing(err) {
		return domain.DomainMissing, nil
	}
	if err != nil {
		return "", err
	}
	serving := map[netip.Addr]bool{}
	for _, nodeIP := range nodeIPs {
		ip, err := netip.ParseAddr(nodeIP)
		if err != nil {
			return "", err
		}
		serving[ip.Unmap()] = true
	}
	for _, a := range addresses {
		if ip, err := netip.ParseAddr(a); err != nil || !serving[ip.Unmap()] {
			return domain.DomainElsewhere, nil
		}
	}
	return domain.DomainConnected, nil
}

// domainStateOf is lookUpDomain, with more proof for a name below a domain that
// another client uses here. Their wildcard record, or an old A record, leads to
// this node as well, so only the CNAME tells the two clients apart.
func (s *Deployments) domainStateOf(ctx context.Context, d domain.Deployment, nodeIPs ...string) (string, error) {
	target := *d.Subdomain + "." + s.SitesDomain
	state, err := s.lookUpDomain(ctx, *d.CustomDomain, target, nodeIPs...)
	if err != nil || state != domain.DomainConnected || s.Resolver == nil {
		return state, err
	}
	zone, err := publicsuffix.EffectiveTLDPlusOne(*d.CustomDomain)
	if err != nil {
		return state, nil // it is a public suffix itself, so nobody owns more of it
	}
	foreign, err := s.Store.ZoneUsedByOther(ctx, zone, d.UserID)
	if err != nil {
		return "", err
	}
	if foreign && !s.isAlias(ctx, *d.CustomDomain, target) {
		return domain.DomainElsewhere, nil
	}
	return state, nil
}

// CheckDomain looks the custom domain up and saves what it finds.
func (s *Deployments) CheckDomain(ctx context.Context, id int64) error {
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil {
		return orNotFound(err, "deployment")
	}
	if d.CustomDomain == nil || d.Status != domain.StatusActive || d.NodeID == nil {
		return domain.E(domain.KindConflict, "invalid_state", "only an active deployment with a custom domain can be checked")
	}
	if d.DomainState == domain.DomainConnected {
		return nil
	}
	if err := s.checkDomain(ctx, d); err != nil {
		slog.Warn("custom domain lookup failed", "deployment_id", id, "error", err)
		return domain.E(domain.KindUnavailable, "dns_unavailable", "DNS did not answer, try again shortly")
	}
	s.wakeDomain(id)
	return nil
}

func (s *Deployments) checkDomain(ctx context.Context, d domain.Deployment) error {
	node, err := s.Store.NodeByID(ctx, *d.NodeID)
	if err != nil {
		return err
	}
	serving := []string{node.IPAddress}
	if old, err := s.Store.RelayIP(ctx, d.ID); err != nil {
		return err
	} else if old != "" {
		serving = append(serving, old)
	}
	state, lookupErr := s.domainStateOf(ctx, d, serving...)
	if lookupErr != nil {
		state = d.DomainState
	}
	changed, err := s.Store.SetDomainState(ctx, d.ID, *d.CustomDomain, state)
	if err == nil && changed && state == domain.DomainConnected {
		s.logger(ctx, d.ID, d.NodeID, domain.ActionHealthCheck)(domain.LevelInfo, "Domain "+*d.CustomDomain+" sudah mengarah ke "+strings.ToLower(noun(d))+" ini", true)
	}
	return errors.Join(lookupErr, err)
}

func (s *Deployments) wakeDomain(id int64) {
	select {
	case s.jobs <- job{id: id, action: actionDomain}:
	default: // SyncDomains finds it
	}
}

// SyncDomains connects domains whose DNS became right, and retries nodes that
// still serve old hostnames.
func (s *Deployments) SyncDomains(ctx context.Context) error {
	ids, err := s.Store.DomainsToSync(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.syncDomain(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("custom domain of deployment %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Deployments) syncDomain(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	node, site, err := s.publishHosts(ctx, id)
	if err != nil || node == nil {
		return err
	}
	// The deployment is free for other work while the certificate is issued.
	log := s.logger(ctx, id, &node.ID, domain.ActionHealthCheck)
	if s.awaitSSL(ctx, node.IPAddress, site.Hosts) != domain.SSLActive {
		return nil // recheckSSL goes on
	}
	log(domain.LevelInfo, "Sertifikat SSL aktif", true)
	if err := s.Store.SetSSLStatus(ctx, id, domain.SSLActive); err != nil {
		return err
	}
	s.announce(ctx, id)
	return nil
}

// publishHosts gives the node the current hostnames. It returns the node only
// when a certificate has to follow.
func (s *Deployments) publishHosts(ctx context.Context, id int64) (*domain.Node, orchestrator.Site, error) {
	var site orchestrator.Site
	// A move takes long, and SyncDomains comes back.
	if moving, err := s.Store.IsMoving(ctx, id); err != nil || moving {
		return nil, site, err
	}
	defer lock(&s.locks, id)()
	d, err := s.Store.DeploymentByID(ctx, id)
	if err != nil || d.NodeID == nil {
		return nil, site, err
	}
	if d.Status == domain.StatusActive && d.CustomDomain != nil && d.DomainState != domain.DomainConnected {
		if err := s.checkDomain(ctx, d); err != nil {
			slog.Warn("custom domain lookup failed", "deployment_id", id, "error", err)
		}
		if d, err = s.Store.DeploymentByID(ctx, id); err != nil {
			return nil, site, err
		}
	}
	if !d.HostsStale || d.Status != domain.StatusActive && d.Status != domain.StatusSuspended {
		return nil, site, nil
	}
	pkg, err := s.Store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return nil, site, err
	}
	if site, err = s.site(ctx, d, pkg); err != nil {
		return nil, site, err
	}
	node, target, err := s.target(ctx, *d.NodeID)
	if err != nil {
		return nil, site, err
	}
	log := s.logger(ctx, id, d.NodeID, domain.ActionHealthCheck)
	if err := s.Executor.Configure(ctx, target, site, d.Status == domain.StatusSuspended, log); err != nil {
		return nil, site, err
	}
	if err := s.updateRelay(ctx, d, site, log); err != nil {
		return nil, site, err
	}
	if err := s.Store.HostsPublished(ctx, d); err != nil {
		return nil, site, err
	}
	if d.Status != domain.StatusActive || d.SSLStatus == domain.SSLActive {
		return nil, site, nil
	}
	return &node, site, nil
}

// recheckMovedDomain runs after a migration. A CNAME follows the site by
// itself, but an A record still leads to the old node.
func (s *Deployments) recheckMovedDomain(ctx context.Context, d domain.Deployment) {
	if d.CustomDomain == nil || d.DomainState != domain.DomainConnected {
		return
	}
	node, err := s.Store.NodeByID(ctx, *d.NodeID)
	if err != nil {
		slog.Error("cannot check the domain of a moved site", "deployment_id", d.ID, "error", err)
		return
	}
	state, err := s.domainStateOf(ctx, d, node.IPAddress)
	if err != nil || state == domain.DomainConnected {
		return
	}
	if _, err := s.Store.SetDomainState(ctx, d.ID, *d.CustomDomain, state); err != nil {
		slog.Error("cannot save the domain state", "deployment_id", d.ID, "error", err)
		return
	}
	s.logger(ctx, d.ID, d.NodeID, domain.ActionMigrate)(domain.LevelWarn,
		noun(d)+" pindah server. Jika domain Anda memakai A record, perbarui ke alamat IP yang baru.", true)
}
