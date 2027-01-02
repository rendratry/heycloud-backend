package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// StorageOption is a size of extra storage that a service can add.
type StorageOption struct {
	AddonID   int64 `json:"addon_id"`
	StorageGB int   `json:"storage_gb"`
	// PriceIDR is what every later term costs for it.
	PriceIDR int64 `json:"price_idr"`
	// AmountIDR is what the rest of the current term costs, to pay now.
	AmountIDR int64 `json:"amount_idr"`
	// CreditIDR is the part of AmountIDR above the price, see BackupOption.
	CreditIDR int64 `json:"credit_idr"`
	// HasRoom is false when the disk of the server is too small.
	HasRoom bool `json:"has_room"`
}

// StoragePlan is the storage of one service and how to get more.
type StoragePlan struct {
	IncludedGB float64 `json:"included_gb"`
	ExtraGB    int     `json:"extra_gb"`
	ExtraIDR   int64   `json:"extra_price_idr"` // per term
	// ExtraEnds means that the extra storage stops at the end of the term.
	ExtraEnds bool `json:"extra_ends"`
	// ExtraEndsAt is set once the next term was paid without the extra storage.
	// It can no longer be kept then.
	ExtraEndsAt *int64 `json:"extra_ends_at"`
	// RenewalIDR is what the whole order costs per term from the next one on.
	RenewalIDR   int64  `json:"renewal_idr"`
	BillingCycle string `json:"billing_cycle"`
	ExpiresAt    *int64 `json:"expires_at"`
	DaysLeft     int    `json:"days_left"`
	// Blocked is why nothing can be bought now, see domain.Upgrade* and
	// domain.Storage*. Empty when it can.
	Blocked string          `json:"blocked"`
	Options []StorageOption `json:"options"`
	// Invoice is the unpaid purchase, if there is one.
	Invoice *domain.Invoice `json:"invoice"`

	order domain.Invoice
}

func storageItem(product string, gb int, priceIDR int64) domain.OrderItem {
	return domain.OrderItem{Product: product, Amount: gb, PriceIDR: priceIDR,
		Name: fmt.Sprintf("Penyimpanan tambahan %d GB", gb), NameEN: fmt.Sprintf("%d GB extra storage", gb)}
}

func (b *Billing) storagePlan(ctx context.Context, store *repository.Store, d domain.Deployment) (p StoragePlan, err error) {
	p.Options = []StorageOption{}
	pkg, err := store.PackageByID(ctx, d.PackageID)
	if err != nil {
		return p, err
	}
	p.IncludedGB, p.ExtraGB = d.IncludedStorageGB(pkg.Features), d.ExtraStorageGB
	if d.InvoiceID == nil {
		p.Blocked = domain.UpgradeUnavailable
		return p, nil
	}
	if p.order, err = store.InvoiceByID(ctx, *d.InvoiceID); err != nil {
		return p, err
	}
	items, err := store.OrderItems(ctx, p.order.ID)
	if err != nil {
		return p, err
	}
	product := d.StorageItem()
	for _, i := range items[p.order.ID] {
		if i.Product == product {
			p.ExtraIDR, p.ExtraEnds = i.PriceIDR, i.Ends
		}
	}
	renewed, err := store.RenewalItems(ctx, p.order.ID)
	if err != nil {
		return p, err
	}
	_, _, p.RenewalIDR = Recurring(renewed[p.order.ID])
	p.BillingCycle, p.ExpiresAt = p.order.BillingCycle, d.ExpiresAt
	if d.ExtraStorageEndsAt != nil {
		p.ExtraEnds, p.ExtraEndsAt = true, d.ExtraStorageEndsAt
	}
	usable := d.Status == domain.StatusActive || d.Status == domain.StatusFailed
	switch {
	case d.IsApp() && d.DeployedAt != nil && d.FilesNodeID == nil || !d.IsApp() && d.TemplateType != domain.TemplatePage:
		p.Blocked = domain.StorageUnused
	case !usable || d.ExpiresAt == nil:
		p.Blocked = domain.UpgradeInvalidState
	case p.ExtraEnds:
		p.Blocked = domain.StorageEnding
	}
	if p.Blocked != "" {
		return p, nil
	}
	term, err := currentTerm(ctx, store, p.order, *d.ExpiresAt)
	if err != nil {
		return p, err
	}
	_, p.DaysLeft = term.cost(0)
	if term.renewalFirst {
		p.Blocked = domain.UpgradeRenewalFirst
		return p, nil
	}
	if p.Invoice, err = openUpgrade(ctx, store, p.order.ID, product); err != nil {
		return p, err
	}

	addons, err := store.Addons(ctx, domain.AddonStorage, true)
	if err != nil {
		return p, err
	}
	diskGB, usedMB := 0, d.StorageMB(pkg.Features)
	if d.NodeID != nil {
		n, err := store.NodeByID(ctx, *d.NodeID)
		if err != nil {
			return p, err
		}
		diskGB = n.DiskGB
	}
	if db, err := store.DatabaseOf(ctx, d.ID); err == nil {
		usedMB += db.LimitMB()
	} else if !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	for _, a := range addons {
		o := StorageOption{AddonID: a.ID, StorageGB: a.Amount, PriceIDR: a.PriceMonthlyIDR, HasRoom: diskGB == 0 || usedMB+a.Amount*1024 <= diskGB*1024}
		if p.BillingCycle == domain.CycleYearly {
			o.PriceIDR = a.PriceYearlyIDR
		}
		o.AmountIDR, _ = term.cost(o.PriceIDR)
		o.CreditIDR = term.credit(o.PriceIDR)
		p.Options = append(p.Options, o)
	}
	return p, nil
}

// StoragePlan shows the storage of a service and what can be added.
func (b *Billing) StoragePlan(ctx context.Context, d domain.Deployment) (StoragePlan, error) {
	return b.storagePlan(ctx, b.Store, d)
}

// AddStorage invoices extra storage for the rest of the term. It returns the
// open invoice when the client asks for the same size again.
func (b *Billing) AddStorage(ctx context.Context, d domain.Deployment, addonID int64) (domain.Invoice, error) {
	var inv domain.Invoice
	if d.InvoiceID == nil {
		return inv, storageError(domain.UpgradeUnavailable)
	}
	err := b.Store.InTx(ctx, func(tx *repository.Store) error {
		d, err := lockOrder(ctx, tx, d)
		if err != nil {
			return err
		}
		p, err := b.storagePlan(ctx, tx, d)
		if err != nil {
			return err
		}
		if p.Blocked != "" {
			return storageError(p.Blocked)
		}
		if p.Invoice != nil {
			items, err := tx.OrderItems(ctx, p.Invoice.ID)
			if err != nil {
				return err
			}
			if same := items[p.Invoice.ID]; len(same) == 1 && same[0].AddonID != nil && *same[0].AddonID == addonID {
				inv = *p.Invoice
				return nil
			}
		}
		i := slices.IndexFunc(p.Options, func(o StorageOption) bool { return o.AddonID == addonID })
		if i < 0 {
			return domain.E(domain.KindConflict, "addon_unavailable", "addon_id is not sold")
		}
		o := p.Options[i]
		if !o.HasRoom {
			return domain.E(domain.KindConflict, "storage_no_room", "the server has no room for this much storage")
		}
		product := d.StorageItem()
		if _, err := tx.CancelUpgrades(ctx, p.order.ID, product); err != nil {
			return err
		}
		item := storageItem(product, o.StorageGB, o.PriceIDR)
		now := time.Now()
		inv = domain.Invoice{UserID: p.order.UserID, DeploymentID: d.ID, UpgradeOf: &p.order.ID, BillingCycle: p.BillingCycle,
			Description: item.Name, DescriptionEN: item.NameEN, SubtotalIDR: o.AmountIDR, AmountIDR: o.AmountIDR, CreditIDR: o.CreditIDR,
			PeriodStart: new(now.UnixMilli()), PeriodEnd: p.ExpiresAt, Status: domain.InvoiceUnpaid, DueAt: upgradeDue(now, *p.ExpiresAt, p.BillingCycle)}
		if err := b.saveInvoice(ctx, tx, &inv); err != nil {
			return err
		}
		item.InvoiceID, item.AddonID = inv.ID, &addonID
		if err := tx.CreateOrderItem(ctx, item); err != nil {
			return err
		}
		return b.Mail.orderPlaced(ctx, tx, inv)
	})
	return inv, err
}

// lockOrder makes payments, renewals and upgrades of the order wait. It must come
// first in the transaction, because MySQL then reads everything as it is after
// the lock.
func lockOrder(ctx context.Context, tx *repository.Store, d domain.Deployment) (domain.Deployment, error) {
	if _, err := tx.LockInvoice(ctx, *d.InvoiceID); err != nil {
		return d, err
	}
	return tx.DeploymentByID(ctx, d.ID)
}

func storageError(code string) error {
	switch code {
	case domain.StorageUnused:
		return domain.E(domain.KindConflict, code, "this service keeps no files")
	case domain.StorageEnding:
		return domain.E(domain.KindConflict, code, "the extra storage ends with this term; renew it before adding more")
	}
	return upgradeError(code)
}

// growStorage adds what was paid for to the service. The purchase item is on
// the invoice, and items are those of its order.
func growStorage(ctx context.Context, tx *repository.Store, inv domain.Invoice, bought domain.OrderItem, items []domain.OrderItem) error {
	gb, price := bought.Amount, bought.PriceIDR
	for _, i := range items {
		if i.Product == bought.Product {
			gb, price = gb+i.Amount, price+i.PriceIDR
		}
	}
	total := storageItem(bought.Product, gb, price)
	total.InvoiceID = *inv.UpgradeOf
	if err := tx.SetOrderAddon(ctx, total); err != nil {
		return err
	}
	if err := tx.SetExtraStorage(ctx, total.InvoiceID, total.Product, gb); err != nil {
		return err
	}
	return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: inv.DeploymentID, Action: domain.ActionProvision, Level: domain.LevelInfo,
		Message: fmt.Sprintf("Pembayaran diterima, penyimpanan ditambah %d GB", bought.Amount), IsClientVisible: true})
}

// KeepStorage decides whether the extra storage is renewed. A renewal that is
// not paid yet is replaced by one with the right amount.
func (b *Billing) KeepStorage(ctx context.Context, d domain.Deployment, keep bool) error {
	if d.InvoiceID == nil || d.ExtraStorageGB == 0 {
		return domain.E(domain.KindConflict, "no_extra_storage", "this service has no extra storage")
	}
	return b.keepAddon(ctx, *d.InvoiceID, d.StorageItem(), keep)
}

func (b *Billing) keepAddon(ctx context.Context, orderID int64, product string, keep bool) error {
	return b.Store.InTx(ctx, func(tx *repository.Store) error {
		// It must come first, see lockOrder.
		if _, err := tx.LockInvoice(ctx, orderID); err != nil {
			return err
		}
		items, err := tx.OrderItems(ctx, orderID)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(items[orderID], func(i domain.OrderItem) bool { return i.Product == product })
		if i < 0 {
			code := "no_extra_storage"
			if product == domain.ItemBackup {
				code = "no_backup_addon"
			}
			return domain.E(domain.KindConflict, code, "the add-on already left the order")
		}
		if items[orderID][i].Ends == !keep {
			return nil
		}
		if err := tx.EndAddon(ctx, orderID, product, !keep); err != nil {
			return err
		}
		// A purchase that is still open would bring back what was given up.
		if _, err := tx.CancelUpgrades(ctx, orderID, product); err != nil {
			return err
		}
		unpaid, err := tx.UnpaidRenewals(ctx, []int64{orderID})
		if err != nil {
			return err
		}
		i = slices.IndexFunc(unpaid, func(r domain.Invoice) bool { return r.Status == domain.InvoiceUnpaid })
		if i < 0 {
			return nil
		}
		if _, err := tx.CloseInvoice(ctx, unpaid[i].ID, domain.InvoiceCancelled); err != nil {
			return err
		}
		_, err = b.renewIn(ctx, tx, orderID, &unpaid[i])
		return err
	})
}

// endAddons drops the add-ons that a paid renewal left out. They last until the
// end of the term that was paid with them, at. When the client gave one up only
// after paying for it, it stays for one more term.
func endAddons(ctx context.Context, tx *repository.Store, orderID int64, paid domain.Invoice, at int64) error {
	all, err := tx.OrderItems(ctx, orderID)
	if err != nil {
		return err
	}
	ended := slices.DeleteFunc(slices.Clone(all[orderID]), func(i domain.OrderItem) bool { return !i.Ends })
	kept := slices.DeleteFunc(all[orderID], func(i domain.OrderItem) bool { return i.Ends })
	if _, _, price := Recurring(kept); len(ended) == 0 || paid.SubtotalIDR != price {
		return nil
	}
	if err := tx.DropEndedAddons(ctx, orderID); err != nil {
		return err
	}
	for _, i := range ended {
		if i.Product == domain.ItemBackup {
			if err := endBackups(ctx, tx, orderID, i.Amount, paid.DeploymentID, at); err != nil {
				return err
			}
			continue
		}
		if err := tx.EndExtraStorage(ctx, orderID, i.Product, at); err != nil {
			return err
		}
	}
	return nil
}

// EndStorage takes extra storage back whose last term is over.
func (b *Billing) EndStorage(ctx context.Context) error {
	now := repository.Now()
	ids, err := b.Store.EndedStorage(ctx, now)
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := b.Store.InTx(ctx, func(tx *repository.Store) error {
			first, err := tx.DropExtraStorage(ctx, id, now)
			if err != nil || !first {
				return err
			}
			return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: id, Action: domain.ActionHealthCheck, Level: domain.LevelInfo,
				Message: "Penyimpanan tambahan berakhir sesuai permintaan Anda", IsClientVisible: true})
		})
		if err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		b.Deployments.RecheckFiles()
	}
	return nil
}

type AddonInput struct {
	Kind            string `json:"kind" validate:"required,oneof=storage database_backup"`
	Amount          int    `json:"amount" validate:"required,gte=1,lte=10000"`
	PriceMonthlyIDR int64  `json:"price_monthly_idr" validate:"required,gte=1000,lte=1000000000"`
	PriceYearlyIDR  int64  `json:"price_yearly_idr" validate:"required,gte=1000,lte=10000000000"`
	IsActive        *bool  `json:"is_active" validate:"required"`
}

// SaveAddon creates a size when id is 0. What clients already bought keeps its
// size and price.
func (b *Billing) SaveAddon(ctx context.Context, id int64, in AddonInput) (domain.Addon, error) {
	a := domain.Addon{ID: id, Kind: in.Kind, Amount: in.Amount, PriceMonthlyIDR: in.PriceMonthlyIDR, PriceYearlyIDR: in.PriceYearlyIDR, IsActive: *in.IsActive}
	var err error
	if id == 0 {
		err = b.Store.CreateAddon(ctx, &a)
	} else {
		err = b.Store.UpdateAddon(ctx, a)
	}
	if err != nil {
		return a, err
	}
	a, err = b.Store.AddonByID(ctx, a.ID)
	return a, orNotFound(err, "add-on")
}
