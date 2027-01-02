package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/registrar"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	registrarTimeout = 45 * time.Second
	// domainAlarm is the attempt after which staff hears about a problem.
	domainAlarm = 3
)

var (
	domainLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	tldPattern  = regexp.MustCompile(`^(?:[a-z]{2,10}\.)?[a-z]{2,10}$`)

	errDomainUnavailable = domain.E(domain.KindConflict, "domain_unavailable", "this domain is no longer available")
)

// Init must come before Run and the first payment.
func (b *Billing) Init() { b.domainsDue = make(chan struct{}, 1) }

// DomainPurchase is a new domain and its owner.
type DomainPurchase struct {
	Name    string            `json:"name" validate:"required,max=80"`
	Contact domain.Registrant `json:"contact" validate:"required"`
}

// DomainResult is one name in a search.
type DomainResult struct {
	Domain         string `json:"domain"`
	Available      bool   `json:"available"`
	PriceYearlyIDR int64  `json:"price_yearly_idr"`
	RenewYearlyIDR int64  `json:"renew_yearly_idr"`
}

// SearchDomains accepts "tokoku", for every extension on sale, or "tokoku.id".
func (b *Billing) SearchDomains(ctx context.Context, name string) ([]DomainResult, error) {
	prices, err := b.Store.DomainPrices(ctx, true)
	if err != nil {
		return nil, err
	}
	name = strings.ToLower(strings.TrimSpace(name))
	label, tld := registrar.SplitDomain(name)
	if tld != "" {
		sold := make([]string, len(prices))
		for i, p := range prices {
			sold[i] = "." + p.TLD
		}
		if prices = slices.DeleteFunc(prices, func(p domain.DomainPrice) bool { return p.TLD != tld }); len(prices) == 0 {
			return nil, domain.E(domain.KindInvalid, "unsupported_tld", "supported extensions: %s", strings.Join(sold, ", "))
		}
	}
	if !validDomainLabel(label) {
		return nil, domain.E(domain.KindInvalid, "invalid_domain", "the domain name is not valid")
	}
	out, errs := make([]DomainResult, len(prices)), make([]error, len(prices))
	checks := make([]func(), len(prices))
	for i, p := range prices {
		checks[i] = func() {
			out[i] = DomainResult{Domain: label + "." + p.TLD, PriceYearlyIDR: p.RegisterIDR, RenewYearlyIDR: p.RenewIDR}
			out[i].Available, errs[i] = b.domainFree(ctx, out[i].Domain)
		}
	}
	inParallel(checks)
	return out, errors.Join(errs...)
}

// validDomainLabel refuses encoded names too, which can look like others.
func validDomainLabel(label string) bool {
	return domainLabel.MatchString(label) && !(len(label) > 3 && label[2:4] == "--")
}

func (b *Billing) domainFree(ctx context.Context, name string) (bool, error) {
	if usesOurName(name) {
		return false, nil
	}
	if taken, err := b.Store.DomainTaken(ctx, name); err != nil || taken {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, registrarTimeout)
	defer cancel()
	free, err := b.Registrar.Available(ctx, name)
	if err != nil {
		slog.Error("domain check failed", "domain", name, "error", err)
		return false, domain.E(domain.KindUpstream, "registrar_unavailable", "the domain registrar is not responding, try again shortly")
	}
	return free, nil
}

// newDomain checks a purchase and prices it.
func (b *Billing) newDomain(ctx context.Context, userID int64, in DomainPurchase) (*domain.SoldDomain, error) {
	if !b.DomainSales {
		return nil, domain.E(domain.KindConflict, "domain_sales_off", "domains are not sold at the moment")
	}
	name := strings.ToLower(strings.TrimSpace(in.Name))
	label, tld := registrar.SplitDomain(name)
	if !validDomainLabel(label) {
		return nil, domain.E(domain.KindInvalid, "invalid_domain", "the domain name is not valid")
	}
	p, err := b.Store.DomainPrice(ctx, tld)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !p.IsActive {
		return nil, domain.E(domain.KindInvalid, "unsupported_tld", "this extension is not sold")
	}
	if err != nil {
		return nil, err
	}
	phone, ok := normalizePhone(in.Contact.Phone)
	if !ok {
		return nil, domain.E(domain.KindInvalid, "invalid_phone", "phone must be an Indonesian mobile number")
	}
	in.Contact.Phone = phone
	for _, field := range []*string{&in.Contact.Name, &in.Contact.Organization, &in.Contact.Address, &in.Contact.City, &in.Contact.Province} {
		*field = cleanName(*field)
	}
	free, err := b.domainFree(ctx, name)
	if err != nil {
		return nil, err
	}
	if !free {
		return nil, errDomainUnavailable
	}
	return &domain.SoldDomain{UserID: userID, Name: name, Status: domain.DomainPendingPayment, PriceIDR: p.RegisterIDR, Contact: in.Contact}, nil
}

// buyForOrder prepares the domain of a new order. The service starts on its
// free address, which it keeps.
func (b *Billing) buyForOrder(ctx context.Context, userID int64, product string, in OrderInput) (*domain.SoldDomain, error) {
	var address *Address
	switch {
	case product == domain.ProductDatabase:
	case product == domain.ProductBackend && in.App != nil:
		address = &in.App.Address
	case product != domain.ProductBackend && in.Site != nil:
		address = &in.Site.Address
	}
	if address == nil || address.CustomDomain != "" {
		return nil, domain.E(domain.KindInvalid, "domain_not_usable", "new_domain needs a landing page or backend without a custom_domain")
	}
	d, err := b.newDomain(ctx, userID, *in.NewDomain)
	if err != nil {
		return nil, err
	}
	if address.Subdomain == "" {
		address.Subdomain, err = b.subdomainFor(ctx, d.Name)
	}
	return d, err
}

func domainLine(d domain.SoldDomain) domain.OrderLine {
	return domain.OrderLine{Name: "Domain " + d.Name + " (1 tahun)", NameEN: "Domain " + d.Name + " (1 year)", PriceIDR: d.PriceIDR}
}

// BuyDomain orders a domain for a service that exists already.
func (b *Billing) BuyDomain(ctx context.Context, service domain.Deployment, in DomainPurchase) (domain.Invoice, error) {
	if service.IsDatabase() {
		return domain.Invoice{}, domain.E(domain.KindConflict, "not_a_website", "a database is reached at its own address, without a custom domain")
	}
	if !slices.Contains([]domain.DeploymentStatus{domain.StatusActive, domain.StatusFailed}, service.Status) {
		return domain.Invoice{}, errDomainLocked
	}
	if err := b.checkOpenOrders(ctx, service.UserID); err != nil {
		return domain.Invoice{}, err
	}
	d, err := b.newDomain(ctx, service.UserID, in)
	if err != nil {
		return domain.Invoice{}, err
	}
	inv := newInvoice(service.UserID, domain.CycleYearly, []domain.OrderLine{domainLine(*d)})
	inv.DeploymentID = service.ID
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := b.saveInvoice(ctx, tx, inv); err != nil {
			return err
		}
		d.DeploymentID, d.InvoiceID = service.ID, inv.ID
		if err := tx.CreateDomain(ctx, d); err != nil {
			return err
		}
		inv.DomainID = &d.ID
		if err := tx.SetInvoiceDomain(ctx, inv.ID, d.ID); err != nil {
			return err
		}
		return b.Mail.orderPlaced(ctx, tx, *inv)
	})
	if repository.IsDuplicate(err) {
		err = errDomainUnavailable
	}
	return *inv, err
}

// settleDomain handles the payment of an invoice that is only for a domain.
func (b *Billing) settleDomain(ctx context.Context, tx *repository.Store, inv domain.Invoice, provider, reference string) error {
	d, err := tx.LockDomain(ctx, *inv.DomainID)
	if err != nil {
		return err
	}
	now := time.Now()
	first, err := tx.MarkInvoicePaid(ctx, inv.ID, provider, reference, now.UnixMilli())
	if err != nil || !first {
		return err
	}
	accepted, start := false, now
	if d.InvoiceID == inv.ID {
		accepted, err = tx.MoveDomains(ctx, inv.ID, domain.DomainPendingPayment, domain.DomainRegistering)
	} else if d.Status == domain.DomainActive && d.RenewTo == nil && inv.PeriodStart != nil && d.ExpiresAt != nil && *inv.PeriodStart == *d.ExpiresAt {
		accepted, start = true, time.UnixMilli(*d.ExpiresAt)
		err = tx.RenewDomain(ctx, d.ID, addMonths(start.In(wib), 12).UnixMilli())
	}
	if err != nil {
		return err
	}
	level, message, visible := domain.LevelError, "payment for "+inv.InvoiceNumber+" arrived, but the domain "+d.Name+" can no longer be bought or renewed with it; refund it", false
	inv.PeriodStart, inv.PeriodEnd = nil, nil
	if accepted {
		level, message, visible = domain.LevelInfo, "Pembayaran domain "+d.Name+" diterima", true
		inv.PeriodStart, inv.PeriodEnd = new(start.UnixMilli()), new(addMonths(start.In(wib), 12).UnixMilli())
		if err := tx.SetPeriod(ctx, inv.ID, *inv.PeriodStart, *inv.PeriodEnd); err != nil {
			return err
		}
	}
	if err := b.Mail.paymentReceived(ctx, tx, inv, provider, now, !accepted); err != nil {
		return err
	}
	return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: inv.DeploymentID, Action: domain.ActionHealthCheck, Level: level, Message: message, IsClientVisible: visible})
}

func (b *Billing) wakeDomains() {
	select {
	case b.domainsDue <- struct{}{}:
	default:
	}
}

// SyncDomains registers and renews what was paid, and keeps the DNS records of
// bought domains at the servers of their services.
func (b *Billing) SyncDomains(ctx context.Context) error {
	b.domainsMu.Lock()
	defer b.domainsMu.Unlock()
	due, err := b.Store.DomainsToWork(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range due {
		errs = append(errs, b.work(ctx, d, b.advance))
	}
	return errors.Join(append(errs, b.syncRecords(ctx))...)
}

// work runs one step at the registrar, and notes what went wrong.
func (b *Billing) work(ctx context.Context, d domain.SoldDomain, step func(context.Context, domain.SoldDomain) error) error {
	if err := b.Store.TryDomain(ctx, d.ID, time.Now().Add(domain.DomainRetry(d.Attempts)).UnixMilli()); err != nil {
		return err
	}
	stepCtx, cancel := context.WithTimeout(ctx, registrarTimeout)
	err := step(stepCtx, d)
	cancel()
	if err == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	slog.Error("domain work failed", "domain", d.Name, "attempt", d.Attempts+1, "error", err)
	if err := b.Store.NoteDomainError(ctx, d.ID, err.Error()); err != nil {
		return err
	}
	if d.Attempts+1 == domainAlarm {
		return b.Mail.domainTrouble(ctx, b.Store, d, err.Error(), false)
	}
	return nil
}

func (b *Billing) advance(ctx context.Context, d domain.SoldDomain) error {
	switch {
	case d.Status == domain.DomainRegistering:
		return b.register(ctx, d)
	case d.RenewTo != nil:
		return b.carryOutRenewal(ctx, d)
	case d.Attach:
		return b.attach(ctx, d)
	}
	return nil
}

func (b *Billing) register(ctx context.Context, d domain.SoldDomain) error {
	// An earlier attempt may have worked without us hearing of it.
	r, err := b.Registrar.Find(ctx, d.Name)
	if errors.Is(err, registrar.ErrNotOurs) {
		if err = b.Registrar.Register(ctx, d.Name, d.Contact); err == nil {
			r, err = b.Registrar.Find(ctx, d.Name)
		}
	}
	if errors.Is(err, registrar.ErrTaken) {
		return b.Store.InTx(ctx, func(tx *repository.Store) error {
			first, err := tx.FailDomain(ctx, d.ID, registrar.ErrTaken.Error())
			if err != nil || !first {
				return err
			}
			if err := b.domainLog(ctx, tx, d, domain.LevelWarn, "Domain "+d.Name+" tidak bisa didaftarkan karena sudah dimiliki orang lain"); err != nil {
				return err
			}
			if err := b.Mail.domainFailed(ctx, tx, d); err != nil {
				return err
			}
			return b.Mail.domainTrouble(ctx, tx, d, registrar.ErrTaken.Error(), true)
		})
	}
	if err != nil {
		return err
	}
	d.ExpiresAt = new(r.ExpiresAt.UnixMilli())
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		first, err := tx.DomainRegistered(ctx, d.ID, r.Reference, *d.ExpiresAt)
		if err != nil || !first {
			return err
		}
		if err := b.domainLog(ctx, tx, d, domain.LevelInfo, "Domain "+d.Name+" sudah terdaftar atas nama Anda"); err != nil {
			return err
		}
		return b.Mail.domainRegistered(ctx, tx, d)
	})
	if err != nil {
		return err
	}
	return b.attach(ctx, d)
}

func (b *Billing) domainLog(ctx context.Context, tx *repository.Store, d domain.SoldDomain, level, message string) error {
	return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: d.DeploymentID, Action: domain.ActionHealthCheck, Level: level, Message: message, IsClientVisible: true})
}

// attach gives the domain to the service that it was bought for. A busy service
// gets it at a later attempt.
func (b *Billing) attach(ctx context.Context, d domain.SoldDomain) error {
	service, err := b.Store.DeploymentByID(ctx, d.DeploymentID)
	if err != nil {
		return err
	}
	switch service.Status {
	case domain.StatusQueued, domain.StatusProvisioning, domain.StatusSuspended:
		// Waiting is no failure, so the pauses stay short.
		return b.Store.RetryDomainSoon(ctx, d.ID, time.Now().Add(20*time.Second).UnixMilli())
	case domain.StatusCancelled:
		return b.Store.DomainAttached(ctx, d.ID)
	}
	if err := b.Deployments.SetDomain(ctx, service, d.Name); err != nil {
		return err
	}
	return b.Store.DomainAttached(ctx, d.ID)
}

func (b *Billing) carryOutRenewal(ctx context.Context, d domain.SoldDomain) error {
	r, err := b.Registrar.Find(ctx, d.Name)
	if err != nil {
		return err
	}
	// The registry's date can be a few hours off ours. An earlier attempt that
	// worked shows as a date about a year later.
	if renewed := time.UnixMilli(*d.ExpiresAt).AddDate(0, 6, 0); r.ExpiresAt.Before(renewed) {
		if err := b.Registrar.Renew(ctx, d.Name, r); err != nil {
			return err
		}
		if r, err = b.Registrar.Find(ctx, d.Name); err != nil {
			return err
		}
		if r.ExpiresAt.Before(renewed) {
			return errors.New("the registrar accepted the renewal, but still shows the old end date")
		}
	}
	return b.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.DomainRenewed(ctx, d.ID, r.ExpiresAt.UnixMilli()); err != nil {
			return err
		}
		return b.domainLog(ctx, tx, d, domain.LevelInfo, "Domain "+d.Name+" diperpanjang sampai "+format.Date(r.ExpiresAt.UnixMilli()))
	})
}

// syncRecords points bought domains at the servers of the services that use
// them, also after a service moved.
func (b *Billing) syncRecords(ctx context.Context) error {
	hosts, err := b.Store.DomainHosts(ctx)
	if err != nil {
		return err
	}
	active, err := b.Store.ActiveDomains(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range active {
		if d.Nameservers != "" {
			// Saving records could bring the registrar's nameservers back.
			continue
		}
		wanted := websiteHosts(d, hosts)
		if recordList(wanted) == d.Records || d.NextTryAt > repository.Now() {
			continue
		}
		errs = append(errs, b.work(ctx, d, func(ctx context.Context, d domain.SoldDomain) error {
			r, err := b.Registrar.Find(ctx, d.Name)
			if err != nil {
				return err
			}
			defer b.lockZone(d.ID)()
			if now, err := b.Store.DomainByID(ctx, d.ID); err != nil || now.Nameservers != "" {
				return err
			}
			zone, err := b.Registrar.Records(ctx, d.Name, r)
			if err != nil {
				return err
			}
			if zone, changed := zone.PointAt(wanted, leftOver(d.Records, wanted)); changed {
				if err := b.Registrar.SaveRecords(ctx, d.Name, r, zone); err != nil {
					return err
				}
			}
			return b.Store.SaveDomainRecords(ctx, d.ID, recordList(wanted))
		}))
	}
	return errors.Join(errs...)
}

// websiteHosts returns the servers that the hosts of a domain must lead to.
func websiteHosts(d domain.SoldDomain, hosts []repository.DomainHost) map[string]string {
	wanted := map[string]string{}
	for _, h := range hosts {
		if h.DomainID != d.ID {
			continue
		}
		if h.Host == d.Name {
			wanted["@"] = h.IP
			if _, own := wanted["www"]; !own {
				wanted["www"] = h.IP
			}
			continue
		}
		wanted[strings.TrimSuffix(h.Host, "."+d.Name)] = h.IP
	}
	return wanted
}

func recordList(hosts map[string]string) string {
	list := []string{}
	for _, host := range slices.Sorted(maps.Keys(hosts)) {
		list = append(list, host+"="+hosts[host])
	}
	return strings.Join(list, ",")
}

// leftOver returns the hosts that were set before and are not wanted any more.
func leftOver(before string, wanted map[string]string) (out []string) {
	for _, record := range strings.Split(before, ",") {
		host, _, _ := strings.Cut(record, "=")
		if _, keep := wanted[host]; host != "" && !keep {
			out = append(out, host)
		}
	}
	return out
}

// RenewDomains invoices the next year of domains, reminds of open invoices and
// gives up names that nobody renewed.
func (b *Billing) RenewDomains(ctx context.Context) error {
	now := time.Now()
	due, err := b.Store.DomainsToRenew(ctx, now.UnixMilli(), now.Add(domain.DomainRenewalLead).UnixMilli())
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range due {
		if _, err := b.RenewDomain(ctx, d.ID); err != nil {
			errs = append(errs, fmt.Errorf("renew domain %s: %w", d.Name, err))
		}
	}
	unpaid, err := b.Store.UnpaidDomains(ctx)
	if err != nil {
		return err
	}
	for _, d := range unpaid {
		if err := b.Mail.domainRenewalDue(ctx, b.Store, d); err != nil {
			errs = append(errs, err)
		}
	}
	ended, err := b.Store.EndedDomains(ctx, now.Add(-domain.DomainGrace).UnixMilli())
	if err != nil {
		return err
	}
	for _, d := range ended {
		if err := b.endDomain(ctx, d); err != nil {
			errs = append(errs, fmt.Errorf("end domain %s: %w", d.Name, err))
		}
	}
	return errors.Join(errs...)
}

// endDomain gives a name up, unless staff renewed it at the registrar.
func (b *Billing) endDomain(ctx context.Context, d domain.SoldDomain) error {
	ctx, cancel := context.WithTimeout(ctx, registrarTimeout)
	defer cancel()
	r, err := b.Registrar.Find(ctx, d.Name)
	if err != nil && !errors.Is(err, registrar.ErrNotOurs) {
		return err
	}
	if err == nil && r.ExpiresAt.After(time.Now()) {
		return b.Store.DomainRenewed(ctx, d.ID, r.ExpiresAt.UnixMilli())
	}
	return b.Store.ExpireDomain(ctx, d.ID)
}

// RenewDomain returns the open renewal of a domain, or creates one.
func (b *Billing) RenewDomain(ctx context.Context, id int64) (inv domain.Invoice, err error) {
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		d, err := tx.LockDomain(ctx, id)
		if err != nil {
			return orNotFound(err, "domain")
		}
		if d.Status != domain.DomainActive || d.RenewTo != nil || d.ExpiresAt == nil || *d.ExpiresAt <= repository.Now() {
			return domain.E(domain.KindConflict, "domain_not_renewable", "this domain cannot be renewed here now")
		}
		open, err := tx.OpenDomainRenewal(ctx, d)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			inv = open[0]
			return nil
		}
		_, tld := registrar.SplitDomain(d.Name)
		p, err := tx.DomainPrice(ctx, tld)
		if err != nil {
			return err
		}
		end := addMonths(time.UnixMilli(*d.ExpiresAt).In(wib), 12).UnixMilli()
		inv = domain.Invoice{UserID: d.UserID, DeploymentID: d.DeploymentID, DomainID: &d.ID, BillingCycle: domain.CycleYearly,
			Description: "Perpanjangan domain " + d.Name + " (1 tahun)", DescriptionEN: "Renewal of domain " + d.Name + " (1 year)",
			SubtotalIDR: p.RenewIDR, AmountIDR: p.RenewIDR, PeriodStart: d.ExpiresAt, PeriodEnd: &end, Status: domain.InvoiceUnpaid, DueAt: *d.ExpiresAt}
		return b.saveInvoice(ctx, tx, &inv)
	})
	return inv, err
}

// RetryDomain lets staff try again at once, for example after a deposit.
func (b *Billing) RetryDomain(ctx context.Context, id int64) error {
	ok, err := b.Store.RetryDomain(ctx, id)
	if repository.IsDuplicate(err) {
		return errDomainUnavailable
	}
	if err == nil && !ok {
		err = domain.E(domain.KindConflict, "invalid_state", "this domain is not waiting for the registrar")
	}
	if err == nil {
		b.wakeDomains()
	}
	return err
}

type DomainPriceInput struct {
	TLD         string `json:"tld" validate:"required,max=20"`
	RegisterIDR int64  `json:"register_idr" validate:"required,gte=10000,lte=1000000000"`
	RenewIDR    int64  `json:"renew_idr" validate:"required,gte=10000,lte=1000000000"`
	IsActive    *bool  `json:"is_active" validate:"required"`
}

// SaveDomainPrice adds an extension or changes its prices.
func (b *Billing) SaveDomainPrice(ctx context.Context, in DomainPriceInput) (domain.DomainPrice, error) {
	tld := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(in.TLD)), ".")
	if !tldPattern.MatchString(tld) {
		return domain.DomainPrice{}, domain.E(domain.KindInvalid, "invalid_tld", "tld must look like com or my.id")
	}
	if err := b.Store.SaveDomainPrice(ctx, domain.DomainPrice{TLD: tld, RegisterIDR: in.RegisterIDR, RenewIDR: in.RenewIDR, IsActive: *in.IsActive}); err != nil {
		return domain.DomainPrice{}, err
	}
	return b.Store.DomainPrice(ctx, tld)
}
