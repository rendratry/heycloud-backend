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

// BackupOption is a number of days that a client can choose.
type BackupOption struct {
	AddonID int64 `json:"addon_id"`
	Days    int   `json:"days"`
	// PriceIDR is what every later term costs for it.
	PriceIDR int64 `json:"price_idr"`
	// AmountIDR is to be paid now, for the rest of the current term.
	AmountIDR int64 `json:"amount_idr"`
	// CreditIDR is the part of AmountIDR above the price, because the payment
	// gateway takes no smaller amount. The next renewal is that much cheaper.
	CreditIDR int64 `json:"credit_idr"`
}

// BackupPlan is the backup add-on of one database and how to get it.
type BackupPlan struct {
	Days     int   `json:"days"` // 0 without the add-on
	PriceIDR int64 `json:"price_idr"`
	// Ends means that the add-on stops at the end of the term.
	Ends   bool   `json:"ends"`
	EndsAt *int64 `json:"ends_at"`
	// RenewalIDR is what the whole order costs per term from the next one on.
	RenewalIDR   int64  `json:"renewal_idr"`
	BillingCycle string `json:"billing_cycle"`
	ExpiresAt    *int64 `json:"expires_at"`
	DaysLeft     int    `json:"days_left"`
	// Blocked is why nothing can be bought now, see domain.Upgrade* and
	// domain.Backups*. Empty when it can.
	Blocked string         `json:"blocked"`
	Options []BackupOption `json:"options"`
	// Invoice is the unpaid purchase, if there is one.
	Invoice *domain.Invoice `json:"invoice"`

	order domain.Invoice
}

func backupItem(days int, priceIDR int64) domain.OrderItem {
	return domain.OrderItem{Product: domain.ItemBackup, Amount: days, PriceIDR: priceIDR,
		Name: fmt.Sprintf("Cadangan database %d hari", days), NameEN: fmt.Sprintf("Database backups for %d days", days)}
}

func addonPrice(a domain.Addon, cycle string) int64 {
	if cycle == domain.CycleYearly {
		return a.PriceYearlyIDR
	}
	return a.PriceMonthlyIDR
}

// withBackups adds the add-on to a new order with a database. db is nil for a
// quote, and addonID 0 when the client does not want it.
func (b *Billing) withBackups(ctx context.Context, lines []domain.OrderLine, db *domain.ClientDatabase, addonID int64, cycle string) ([]domain.OrderLine, error) {
	if addonID == 0 {
		return lines, nil
	}
	if b.Deployments.Backups == nil {
		return nil, errBackupsOff
	}
	a, err := b.Store.AddonByID(ctx, addonID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!a.IsActive || a.Kind != domain.AddonBackup) {
		err = errAddonUnavailable
	}
	if err != nil {
		return nil, err
	}
	if db != nil {
		db.BackupDays = a.Amount
	}
	item := backupItem(a.Amount, addonPrice(a, cycle))
	return append(lines, domain.OrderLine{Product: item.Product, Name: item.Name, NameEN: item.NameEN, PriceIDR: item.PriceIDR, AddonID: a.ID, Amount: a.Amount}), nil
}

var errAddonUnavailable = domain.E(domain.KindConflict, "addon_unavailable", "this add-on is not sold")

func (b *Billing) backupPlan(ctx context.Context, store *repository.Store, d domain.Deployment) (p BackupPlan, err error) {
	p.Options = []BackupOption{}
	db, err := store.DatabaseOf(ctx, d.ID)
	if err != nil {
		return p, orNotFound(err, "database")
	}
	p.Days, p.EndsAt, p.ExpiresAt = db.BackupDays, db.BackupEndsAt, db.ExpiresAt
	if p.order, err = store.InvoiceByID(ctx, db.InvoiceID); err != nil {
		return p, err
	}
	p.BillingCycle = p.order.BillingCycle
	items, err := store.OrderItems(ctx, p.order.ID)
	if err != nil {
		return p, err
	}
	days := 0
	for _, i := range items[p.order.ID] {
		if i.Product == domain.ItemBackup {
			days, p.PriceIDR, p.Ends = i.Amount, i.PriceIDR, i.Ends
		}
	}
	renewed, err := store.RenewalItems(ctx, p.order.ID)
	if err != nil {
		return p, err
	}
	_, _, p.RenewalIDR = Recurring(renewed[p.order.ID])
	switch {
	case b.Deployments.Backups == nil:
		p.Blocked = domain.BackupsDisabled
	case db.Status != domain.DatabaseActive || db.ExpiresAt == nil || d.Status != domain.StatusActive && d.Status != domain.StatusFailed:
		p.Blocked = domain.UpgradeInvalidState
	case p.Ends:
		p.Blocked = domain.BackupsEnding
	}
	if p.Blocked != "" {
		return p, nil
	}
	term, err := currentTerm(ctx, store, p.order, *db.ExpiresAt)
	if err != nil {
		return p, err
	}
	_, p.DaysLeft = term.cost(0)
	if term.renewalFirst {
		p.Blocked = domain.UpgradeRenewalFirst
		return p, nil
	}
	if p.Invoice, err = openUpgrade(ctx, store, p.order.ID, domain.ItemBackup); err != nil {
		return p, err
	}
	addons, err := store.Addons(ctx, domain.AddonBackup, true)
	if err != nil {
		return p, err
	}
	for _, a := range addons {
		if a.Amount <= days {
			continue
		}
		o := BackupOption{AddonID: a.ID, Days: a.Amount, PriceIDR: addonPrice(a, p.BillingCycle)}
		difference := max(0, o.PriceIDR-p.PriceIDR)
		o.AmountIDR, _ = term.cost(difference)
		o.CreditIDR = term.credit(difference)
		p.Options = append(p.Options, o)
	}
	return p, nil
}

// BackupPlan shows the backup add-on of a deployment's database.
func (b *Billing) BackupPlan(ctx context.Context, d domain.Deployment) (BackupPlan, error) {
	return b.backupPlan(ctx, b.Store, d)
}

// BuyBackups invoices the add-on for the rest of the database's term. It returns
// the open invoice when the client asks for the same one again.
func (b *Billing) BuyBackups(ctx context.Context, d domain.Deployment, addonID int64) (domain.Invoice, error) {
	var inv domain.Invoice
	db, err := b.Store.DatabaseOf(ctx, d.ID)
	if err != nil {
		return inv, orNotFound(err, "database")
	}
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		// It must come first, see lockOrder.
		if _, err := tx.LockInvoice(ctx, db.InvoiceID); err != nil {
			return err
		}
		d, err := tx.DeploymentByID(ctx, d.ID)
		if err != nil {
			return err
		}
		p, err := b.backupPlan(ctx, tx, d)
		if err != nil {
			return err
		}
		if p.Blocked != "" {
			return backupPlanError(p.Blocked)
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
		i := slices.IndexFunc(p.Options, func(o BackupOption) bool { return o.AddonID == addonID })
		if i < 0 {
			return errAddonUnavailable
		}
		if _, err := tx.CancelUpgrades(ctx, p.order.ID, domain.ItemBackup); err != nil {
			return err
		}
		o := p.Options[i]
		item := backupItem(o.Days, o.PriceIDR)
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

func backupPlanError(code string) error {
	switch code {
	case domain.BackupsDisabled:
		return errBackupsOff
	case domain.BackupsEnding:
		return domain.E(domain.KindConflict, code, "the backup add-on ends with this term; keep it before choosing more days")
	}
	return upgradeError(code)
}

// RenewBackups decides whether the add-on is part of the next renewal. Without
// it, it stops at the end of the term that is paid.
func (b *Billing) RenewBackups(ctx context.Context, d domain.Deployment, keep bool) error {
	p, err := b.BackupPlan(ctx, d)
	if err != nil {
		return err
	}
	if p.PriceIDR == 0 {
		return domain.E(domain.KindConflict, "no_backup_addon", "this database has no backup add-on to renew")
	}
	return b.keepAddon(ctx, p.order.ID, domain.ItemBackup, keep)
}

// keepBackups gives the database of an order the days that were paid for. They
// replace what it had.
func keepBackups(ctx context.Context, tx *repository.Store, inv domain.Invoice, bought domain.OrderItem, _ []domain.OrderItem) error {
	order := *inv.UpgradeOf
	bought.InvoiceID = order
	if err := tx.SetOrderAddon(ctx, bought); err != nil {
		return err
	}
	if err := tx.SetBackupDays(ctx, order, bought.Amount, nil); err != nil {
		return err
	}
	if err := tx.AddCredit(ctx, order, inv.CreditIDR); err != nil {
		return err
	}
	return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: inv.DeploymentID, Action: domain.ActionBackup, Level: domain.LevelInfo,
		Message: fmt.Sprintf("Pembayaran diterima, cadangan database disimpan %d hari", bought.Amount), IsClientVisible: true})
}

// endBackups lets the add-on run until the end of the term before the paid one.
func endBackups(ctx context.Context, tx *repository.Store, orderID int64, days int, paid domain.Invoice) error {
	if err := tx.SetBackupDays(ctx, orderID, days, paid.PeriodStart); err != nil {
		return err
	}
	return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: paid.DeploymentID, Action: domain.ActionBackup, Level: domain.LevelInfo,
		Message: "Add-on cadangan database tidak diperpanjang, sesuai permintaan Anda", IsClientVisible: true})
}
