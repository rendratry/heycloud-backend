package service

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/registrar"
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
	Domain    string       `json:"domain"`
	Records   []RecordView `json:"records"`
	Simulated bool         `json:"simulated"`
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

	view := ZoneView{Domain: d.Name, Records: make([]RecordView, len(zone)), Simulated: b.Registrar.Simulated()}
	for i, r := range zone {
		view.Records[i] = RecordView{ID: r.ID(), DNSRecord: r, Managed: managed(r)}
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
	return view, nil
}

func recordsUnavailable(d domain.SoldDomain, err error) error {
	slog.Error("domain records failed", "domain", d.Name, "error", err)
	return domain.E(domain.KindUpstream, "registrar_unavailable", "the domain registrar is not responding, try again shortly")
}
