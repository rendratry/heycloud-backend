package service

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/registrar"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// RecordView is a record as the client sees it.
type RecordView struct {
	ID string `json:"id"`
	domain.DNSRecord
	// Managed records lead to the client's service. Only this API changes them.
	Managed bool `json:"managed"`
}

// ZoneView is the DNS of a bought domain.
type ZoneView struct {
	Domain string `json:"domain"`
	// Records are empty while the client uses other nameservers.
	Records []RecordView `json:"records"`
	// Nameservers are the client's own. Empty means that the DNS is managed here.
	Nameservers []string `json:"nameservers"`
	// Website is what the client has to set at other nameservers.
	Website   []WebsiteRecord `json:"website"`
	Simulated bool            `json:"simulated"`
}

// WebsiteRecord connects one name to a service. Either value is enough.
type WebsiteRecord struct {
	Host string `json:"host"`
	// CNAME follows the service to another server.
	CNAME string `json:"cname"`
	IP    string `json:"ip"`
}

// lockZone stops two changes of a zone from overwriting each other, because
// each one sends the whole zone. It returns the unlock.
func (b *Billing) lockZone(id int64) func() {
	lock, _ := b.zones.LoadOrStore(id, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

func (b *Billing) DomainZone(ctx context.Context, d domain.SoldDomain) (ZoneView, error) {
	return b.editZone(ctx, d, nil)
}

func (b *Billing) AddRecord(ctx context.Context, d domain.SoldDomain, in domain.DNSRecordInput) (ZoneView, error) {
	return b.editZone(ctx, d, func(zone domain.Zone, managed func(domain.DNSRecord) bool) (domain.Zone, error) {
		return addRecord(d, zone, managed, in)
	})
}

func (b *Billing) ChangeRecord(ctx context.Context, d domain.SoldDomain, id string, in domain.DNSRecordInput) (ZoneView, error) {
	return b.editZone(ctx, d, func(zone domain.Zone, managed func(domain.DNSRecord) bool) (domain.Zone, error) {
		rest, err := removeRecord(zone, managed, id)
		if err != nil {
			return nil, err
		}
		return addRecord(d, rest, managed, in)
	})
}

func (b *Billing) DeleteRecord(ctx context.Context, d domain.SoldDomain, id string) (ZoneView, error) {
	return b.editZone(ctx, d, func(zone domain.Zone, managed func(domain.DNSRecord) bool) (domain.Zone, error) {
		return removeRecord(zone, managed, id)
	})
}

// UseGoogleMail sets what Google Workspace needs to receive and send email.
func (b *Billing) UseGoogleMail(ctx context.Context, d domain.SoldDomain, verification string) (ZoneView, error) {
	return b.editZone(ctx, d, func(zone domain.Zone, _ func(domain.DNSRecord) bool) (domain.Zone, error) {
		return zone.WithGoogleMail(verification)
	})
}

func addRecord(d domain.SoldDomain, zone domain.Zone, managed func(domain.DNSRecord) bool, in domain.DNSRecordInput) (domain.Zone, error) {
	r, err := in.Record(d.Name)
	if err != nil {
		return nil, err
	}
	if managed(r) {
		return nil, errRecordManaged
	}
	return zone.Add(r)
}

func removeRecord(zone domain.Zone, managed func(domain.DNSRecord) bool, id string) (domain.Zone, error) {
	rest, old, found := zone.Without(id)
	if !found {
		return nil, domain.NotFound("record")
	}
	if managed(old) {
		return nil, errRecordManaged
	}
	return rest, nil
}

var errRecordManaged = domain.E(domain.KindConflict, "record_managed", "this name leads to a service here, so its address is set automatically")

// editZone reads the records at the registrar, and saves what change returns.
func (b *Billing) editZone(ctx context.Context, d domain.SoldDomain, change func(zone domain.Zone, managed func(domain.DNSRecord) bool) (domain.Zone, error)) (ZoneView, error) {
	if d.Status != domain.DomainActive {
		return ZoneView{}, domain.E(domain.KindConflict, "domain_not_active", "the domain is not registered, so it has no DNS records")
	}
	defer b.lockZone(d.ID)()
	hosts, err := b.Store.DomainHosts(ctx)
	if err != nil {
		return ZoneView{}, err
	}
	if d, err = b.Store.DomainByID(ctx, d.ID); err != nil {
		return ZoneView{}, err
	}
	if d.Nameservers != "" {
		if change != nil {
			return ZoneView{}, domain.E(domain.KindConflict, "dns_elsewhere", "the domain uses other nameservers, so its records are managed there")
		}
		return b.zoneView(d, hosts, nil), nil
	}
	website := websiteHosts(d, hosts)
	managed := func(r domain.DNSRecord) bool { return r.IsAddress() && website[r.Host] != "" }

	stepCtx, cancel := context.WithTimeout(ctx, registrarTimeout)
	defer cancel()
	r, err := b.Registrar.Find(stepCtx, d.Name)
	var zone domain.Zone
	if err == nil {
		zone, err = b.Registrar.Records(stepCtx, d.Name, r)
	}
	if err != nil {
		return ZoneView{}, recordsUnavailable(d, err)
	}
	if change != nil {
		if zone, err = change(zone, managed); err != nil {
			return ZoneView{}, err
		}
		err = b.Registrar.SaveRecords(stepCtx, d.Name, r, zone)
		if errors.Is(err, registrar.ErrRefused) {
			slog.Warn("records refused", "domain", d.Name, "error", err)
			return ZoneView{}, domain.E(domain.KindInvalid, "record_refused", "the registrar does not accept this record")
		}
		if err != nil {
			// The zone may be half written, so the next sync checks the website.
			return ZoneView{}, errors.Join(recordsUnavailable(d, err), b.Store.SaveDomainRecords(context.WithoutCancel(ctx), d.ID, ""))
		}
		slog.Info("domain records changed", "domain", d.Name, "user_id", d.UserID, "records", len(zone))
	}

	return b.zoneView(d, hosts, zone), nil
}

func (b *Billing) zoneView(d domain.SoldDomain, hosts []repository.DomainHost, zone domain.Zone) ZoneView {
	website := websiteHosts(d, hosts)
	view := ZoneView{Domain: d.Name, Records: make([]RecordView, len(zone)), Nameservers: splitList(d.Nameservers), Website: []WebsiteRecord{}, Simulated: b.Registrar.Simulated()}
	for i, r := range zone {
		view.Records[i] = RecordView{ID: r.ID(), DNSRecord: r, Managed: r.IsAddress() && website[r.Host] != ""}
	}
	slices.SortFunc(view.Records, func(x, y RecordView) int {
		// "@" sorts before letters, and the website comes first.
		if x.Managed != y.Managed {
			if x.Managed {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Host+" "+x.Type+" "+x.Value, y.Host+" "+y.Type+" "+y.Value)
	})
	for _, host := range slices.Sorted(maps.Keys(website)) {
		full := d.Name
		if host != "@" {
			full = host + "." + d.Name
		}
		// www follows the bare name, unless a service has it for itself.
		i := slices.IndexFunc(hosts, func(h repository.DomainHost) bool { return h.DomainID == d.ID && h.Host == full })
		if i < 0 {
			i = slices.IndexFunc(hosts, func(h repository.DomainHost) bool { return h.DomainID == d.ID && h.Host == d.Name })
		}
		record := WebsiteRecord{Host: host, IP: website[host]}
		if i >= 0 && hosts[i].Subdomain != "" {
			record.CNAME = hosts[i].Subdomain + "." + b.SitesDomain
		}
		view.Website = append(view.Website, record)
	}
	return view
}

// SetNameservers moves the DNS of a domain to the client's nameservers, or back
// here when there are none. The website keeps
// serving the domain, so it stays online when the records are there in time.
func (b *Billing) SetNameservers(ctx context.Context, d domain.SoldDomain, wanted []string) (ZoneView, error) {
	if d.Status != domain.DomainActive {
		return ZoneView{}, domain.E(domain.KindConflict, "domain_not_active", "the domain is not registered, so it has no DNS records")
	}
	if len(wanted) > 0 {
		var err error
		if wanted, err = domain.Nameservers(d.Name, wanted); err != nil {
			return ZoneView{}, err
		}
	}
	if err := b.moveNameservers(ctx, d.ID, wanted); err != nil {
		return ZoneView{}, err
	}
	b.wakeDomains()
	return b.DomainZone(ctx, d)
}

func (b *Billing) moveNameservers(ctx context.Context, id int64, wanted []string) error {
	defer b.lockZone(id)()
	d, err := b.Store.DomainByID(ctx, id)
	if err != nil {
		return err
	}
	stepCtx, cancel := context.WithTimeout(ctx, registrarTimeout)
	defer cancel()
	r, err := b.Registrar.Find(stepCtx, d.Name)
	if err != nil {
		return recordsUnavailable(d, err)
	}
	own := splitList(d.OwnNameservers)
	if len(own) == 0 {
		// Saved before the first change, which can work without an answer.
		if own = r.Nameservers; len(own) < 2 {
			own = registrar.DefaultNameservers
		}
		if err := b.Store.SetDomainNameservers(ctx, d.ID, d.Nameservers, strings.Join(own, ",")); err != nil {
			return err
		}
	}
	if len(wanted) == 0 {
		wanted = own
	}
	// An earlier attempt may have worked without an answer, and the registrar
	// refuses nameservers that are set already.
	if !domain.SameNameservers(r.Nameservers, wanted) {
		err := b.Registrar.SetNameservers(stepCtx, d.Name, r, wanted)
		if errors.Is(err, registrar.ErrRefused) {
			slog.Warn("nameservers refused", "domain", d.Name, "nameservers", wanted, "error", err)
			return domain.E(domain.KindInvalid, "nameservers_refused", "the registrar does not accept these nameservers")
		}
		if err != nil {
			return recordsUnavailable(d, err)
		}
	}
	custom := strings.Join(wanted, ",")
	if domain.SameNameservers(wanted, own) {
		custom = ""
	}
	slog.Info("domain nameservers changed", "domain", d.Name, "user_id", d.UserID, "nameservers", wanted)
	message := "Domain " + d.Name + " sekarang memakai nameserver lain: " + strings.Join(wanted, ", ")
	if custom == "" {
		message = "Domain " + d.Name + " kembali memakai nameserver Hey Cloud"
	}
	// The registrar has it already, so a closed browser must not stop this.
	saveCtx := context.WithoutCancel(ctx)
	return b.Store.InTx(saveCtx, func(tx *repository.Store) error {
		if err := tx.SetDomainNameservers(saveCtx, d.ID, custom, strings.Join(own, ",")); err != nil {
			return err
		}
		return b.domainLog(saveCtx, tx, d, domain.LevelInfo, message)
	})
}

func splitList(list string) []string {
	if list == "" {
		return []string{}
	}
	return strings.Split(list, ",")
}

func recordsUnavailable(d domain.SoldDomain, err error) error {
	slog.Error("domain records failed", "domain", d.Name, "error", err)
	return domain.E(domain.KindUpstream, "registrar_unavailable", "the domain registrar is not responding, try again shortly")
}
