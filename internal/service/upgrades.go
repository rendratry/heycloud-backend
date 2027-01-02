package service

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/orchestrator"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// minUpgradeWindow is the least time a client gets to pay an upgrade.
const minUpgradeWindow = time.Hour

// Recurring returns what an order's services are called and cost per term.
func Recurring(items []domain.OrderItem) (name, nameEN string, priceIDR int64) {
	names, english := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		names[i], english[i] = item.Name, format.English.Pick(item.Name, item.NameEN)
		priceIDR += item.PriceIDR
	}
	return strings.Join(names, " + "), strings.Join(english, " + "), priceIDR
}

// UpgradeOption is a bigger package of the same product.
type UpgradeOption struct {
	PackageID int64  `json:"package_id"`
	Name      string `json:"name"`
	NameEN    string `json:"name_en"`
	// PriceIDR is what every later term costs for this package.
	PriceIDR int64 `json:"price_idr"`
	// AmountIDR is what the rest of the current term costs, to pay now.
	AmountIDR int64 `json:"amount_idr"`
	// HasRoom is false when no server can take it at the moment.
	HasRoom bool `json:"has_room"`
}

// Upgrades is what a service can grow to.
type Upgrades struct {
	PackageName   string `json:"package_name"`
	PackageNameEN string `json:"package_name_en"`
	PriceIDR      int64  `json:"price_idr"` // of the current package, per term
	// RenewalIDR is what the whole order costs per term now. An order can hold a
	// backend and its database.
	RenewalIDR   int64  `json:"renewal_idr"`
	BillingCycle string `json:"billing_cycle"`
	ExpiresAt    *int64 `json:"expires_at"`
	DaysLeft     int    `json:"days_left"`
	// Blocked is why nothing can be upgraded now, see domain.Upgrade*. Empty
	// when it can.
	Blocked string          `json:"blocked"`
	Options []UpgradeOption `json:"options"`
	// Invoice is the unpaid upgrade, if there is one.
	Invoice *domain.Invoice `json:"invoice"`

	order domain.Invoice
	item  domain.OrderItem
}

// upgradeOptions looks at a deployment, or at its database. In a transaction
// it locks the order, like renewals do.
func (b *Billing) upgradeOptions(ctx context.Context, store *repository.Store, d domain.Deployment, database, lock bool) (u Upgrades, err error) {
	u.Options = []UpgradeOption{}
	orderID := d.InvoiceID
	usable := slices.Contains([]domain.DeploymentStatus{domain.StatusActive, domain.StatusFailed, domain.StatusQueued, domain.StatusProvisioning}, d.Status)
	db, err := store.DatabaseOf(ctx, d.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return u, err
	}
	if database {
		if err != nil {
			return u, domain.NotFound("database")
		}
		orderID, usable = &db.InvoiceID, usable && db.Status != domain.DatabasePendingPayment
	}
	if orderID == nil {
		u.Blocked = domain.UpgradeUnavailable
		return u, nil
	}
	read := store.InvoiceByID
	if lock {
		read = store.LockInvoice
	}
	if u.order, err = read(ctx, *orderID); err != nil {
		return u, err
	}
	items, err := store.OrderItems(ctx, *orderID)
	if err != nil {
		return u, err
	}
	i := slices.IndexFunc(items[*orderID], func(i domain.OrderItem) bool {
		return !i.IsAddon() && (i.Product == domain.ProductDatabase) == database
	})
	if i < 0 {
		u.Blocked = domain.UpgradeUnavailable
		if database {
			u.Blocked = domain.UpgradePartOfBundle
		}
		return u, nil
	}
	u.item, u.BillingCycle = items[*orderID][i], u.order.BillingCycle
	u.PackageName, u.PackageNameEN, u.PriceIDR = u.item.Name, u.item.NameEN, u.item.PriceIDR
	renewed, err := store.RenewalItems(ctx, *orderID)
	if err != nil {
		return u, err
	}
	_, _, u.RenewalIDR = Recurring(renewed[*orderID])
	if u.ExpiresAt, err = store.ItemTerm(ctx, *orderID, u.item.Product); err != nil {
		return u, err
	}
	switch {
	case !usable || u.ExpiresAt == nil:
		u.Blocked = domain.UpgradeInvalidState
		return u, nil
	case u.item.PackageID == nil:
		u.Blocked = domain.UpgradeUnavailable
		return u, nil
	}
	term, err := currentTerm(ctx, store, u.order, *u.ExpiresAt)
	if err != nil {
		return u, err
	}
	_, u.DaysLeft = term.cost(0)
	if term.renewalFirst {
		u.Blocked = domain.UpgradeRenewalFirst
		return u, nil
	}
	if u.Invoice, err = openUpgrade(ctx, store, *orderID, u.item.Product); err != nil {
		return u, err
	}

	catalogue, err := packagesByID(ctx, store)
	if err != nil {
		return u, err
	}
	current := parts(catalogue[*u.item.PackageID], catalogue)
	services := []domain.Deployment{d}
	if u.item.Product == domain.ProductBundle {
		if services, err = store.DeploymentsOfOrder(ctx, *orderID); err != nil {
			return u, err
		}
	}
	ids := make([]int64, len(services))
	for i, s := range services {
		ids[i] = s.ID
	}
	databases, err := store.DatabasesOf(ctx, ids)
	if err != nil {
		return u, err
	}
	nodes, err := store.Nodes(ctx)
	if err != nil {
		return u, err
	}
	for _, pkg := range catalogue {
		if !pkg.IsActive || pkg.Product != u.item.Product || price(pkg, u.BillingCycle) <= u.PriceIDR || !grows(current, parts(pkg, catalogue)) {
			continue
		}
		o := UpgradeOption{PackageID: pkg.ID, Name: pkg.Name, NameEN: pkg.NameEN, PriceIDR: price(pkg, u.BillingCycle), HasRoom: true}
		o.AmountIDR, _ = term.cost(o.PriceIDR - u.PriceIDR)
		for _, s := range services {
			to := catalogue[resized(pkg, s)]
			var data *domain.PackageFeatures
			if db, found := databases[s.ID]; found {
				data = &db.Features
			}
			switch {
			case s.IsDatabase():
				data = nil // It is the package itself.
			case pkg.Product == domain.ProductDatabase:
				data = &pkg.Features
			case pkg.Bundle != nil && s.IsApp():
				larger := catalogue[pkg.Bundle.DatabaseID].Features
				data = &larger
			}
			stays, moves := placement(nodes, s, catalogue[s.PackageID], to, data)
			o.HasRoom = o.HasRoom && (stays || len(moves) > 0)
		}
		u.Options = append(u.Options, o)
	}
	slices.SortFunc(u.Options, func(a, b UpgradeOption) int {
		return cmp.Or(cmp.Compare(a.PriceIDR, b.PriceIDR), cmp.Compare(a.PackageID, b.PackageID))
	})
	return u, nil
}

// paidTerm is the running term of an order, which upgrades and extra storage
// are priced for.
type paidTerm struct {
	start, end, now time.Time
	// renewalFirst means that the next term has to be paid first.
	renewalFirst bool
}

// cost returns what the rest of the term costs, and how many days that is.
func (t paidTerm) cost(difference int64) (int64, int) {
	return domain.UpgradeCost(difference, t.start, t.end, t.now)
}

// credit is how much cost asks above the price, see Invoice.CreditIDR.
func (t paidTerm) credit(difference int64) int64 {
	exact, _ := domain.ProratedCost(difference, t.start, t.end, t.now)
	amount, _ := t.cost(difference)
	return amount - exact
}

func currentTerm(ctx context.Context, store *repository.Store, order domain.Invoice, expiresAt int64) (paidTerm, error) {
	t := paidTerm{end: time.UnixMilli(expiresAt).In(wib), now: time.Now()}
	t.start = addMonths(t.end, -termMonths(order.BillingCycle))
	renewing, err := hasOpenRenewal(ctx, store, order.ID)
	t.renewalFirst = renewing || t.end.Add(-domain.RenewalLead(order.BillingCycle)).Sub(t.now) < minUpgradeWindow
	return t, err
}

func hasOpenRenewal(ctx context.Context, store *repository.Store, orderID int64) (bool, error) {
	unpaid, err := store.UnpaidRenewals(ctx, []int64{orderID})
	return slices.ContainsFunc(unpaid, func(r domain.Invoice) bool { return r.Status == domain.InvoiceUnpaid }), err
}

// upgradeDue is when an upgrade invoice has to be paid: within a day, and
// before the renewal is invoiced.
func upgradeDue(now time.Time, expiresAt int64, cycle string) int64 {
	return min(now.Add(paymentWindow).UnixMilli(), expiresAt-domain.RenewalLead(cycle).Milliseconds())
}

// openUpgrade returns the unpaid upgrade of one product of an order, or nil.
func openUpgrade(ctx context.Context, store *repository.Store, orderID int64, product string) (*domain.Invoice, error) {
	open, err := store.OpenUpgrades(ctx, orderID)
	if err != nil {
		return nil, err
	}
	for _, o := range open {
		if o.Product != product {
			continue
		}
		inv, err := store.InvoiceByID(ctx, o.InvoiceID)
		if err != nil {
			return nil, err
		}
		if inv.DueAt > repository.Now() {
			return &inv, nil
		}
	}
	return nil, nil
}

func packagesByID(ctx context.Context, store *repository.Store) (map[int64]domain.Package, error) {
	list, err := store.Packages(ctx, false)
	out := make(map[int64]domain.Package, len(list))
	for _, p := range list {
		out[p.ID] = p
	}
	return out, err
}

// parts returns the limits in a package. A bundle has those of its packages.
func parts(p domain.Package, all map[int64]domain.Package) []domain.PackageFeatures {
	if p.Bundle == nil {
		return []domain.PackageFeatures{p.Features}
	}
	return []domain.PackageFeatures{all[p.Bundle.LandingPageID].Features, all[p.Bundle.BackendID].Features, all[p.Bundle.DatabaseID].Features}
}

// grows reports whether no limit gets lower and at least one gets higher.
func grows(from, to []domain.PackageFeatures) bool {
	larger := false
	if len(from) != len(to) {
		return false
	}
	for i := range from {
		if !to[i].Covers(from[i]) {
			return false
		}
		larger = larger || !from[i].Covers(to[i])
	}
	return larger
}

// resized returns the package that a deployment has after an upgrade to pkg.
func resized(pkg domain.Package, d domain.Deployment) int64 {
	switch {
	case pkg.Product == domain.ProductDatabase && !d.IsDatabase():
		return d.PackageID
	case pkg.Bundle != nil && d.IsApp():
		return pkg.Bundle.BackendID
	case pkg.Bundle != nil:
		return pkg.Bundle.LandingPageID
	}
	return pkg.ID
}

// placement reports whether a resized service can stay on its node, and
// otherwise which nodes can take it, least loaded first. How many services share
// a node is up to max_deployments, but Docker refuses more CPU than a node has,
// and a service must fit in its memory and disk. A tag only matters when it
// changes, because an admin may have chosen another node on purpose.
func placement(nodes []domain.Node, d domain.Deployment, from, to domain.Package, database *domain.PackageFeatures) (stays bool, moves []int64) {
	ram, cpu, disk := to.Features.RAMMB, to.Features.CPU, d.StorageMB(to.Features)
	if database != nil {
		ram, cpu, disk = ram+database.RAMMB, max(cpu, database.CPU), disk+domain.StorageMB(database.StorageGB)
	}
	load := map[int64]float64{}
	for _, n := range nodes {
		// Specs are 0 until the first connection.
		fits := (n.RAMMB == 0 || ram <= n.RAMMB) && (n.CPUCores == 0 || cpu <= float64(n.CPUCores)) && (n.DiskGB == 0 || disk <= n.DiskGB*1024)
		tagged := to.TargetNodeTag == "" || n.Tags.Contains(to.TargetNodeTag)
		if d.NodeID != nil && n.ID == *d.NodeID {
			stays = fits && (tagged || to.TargetNodeTag == from.TargetNodeTag)
			continue
		}
		// An unfinished move has to end first.
		if fits && tagged && d.PreviousNodeID == nil && n.Status == domain.NodeActive && n.IsPrepared && n.CurrentDeployments < n.MaxDeployments {
			moves = append(moves, n.ID)
			load[n.ID] = float64(n.CurrentDeployments) / float64(n.MaxDeployments)
		}
	}
	slices.SortFunc(moves, func(a, b int64) int { return cmp.Or(cmp.Compare(load[a], load[b]), cmp.Compare(a, b)) })
	return stays, moves
}

// Upgrades lists the bigger packages for a deployment, or for its database.
func (b *Billing) Upgrades(ctx context.Context, d domain.Deployment, database bool) (Upgrades, error) {
	return b.upgradeOptions(ctx, b.Store, d, database, false)
}

func upgradeError(code string) error {
	switch code {
	case domain.UpgradeRenewalFirst:
		return domain.E(domain.KindConflict, code, "the term ends soon; pay its renewal first, then upgrade")
	case domain.UpgradePartOfBundle:
		return domain.E(domain.KindConflict, code, "this database is part of a bundle; upgrade the bundle")
	case domain.UpgradeUnavailable:
		return domain.E(domain.KindConflict, code, "this service cannot be upgraded")
	}
	return domain.E(domain.KindConflict, code, "only a running service can be upgraded")
}

// Upgrade invoices a bigger package for the rest of the term. It returns the
// open invoice when the client asks for the same package again.
func (b *Billing) Upgrade(ctx context.Context, d domain.Deployment, database bool, packageID int64) (domain.Invoice, error) {
	var inv domain.Invoice
	err := b.Store.InTx(ctx, func(tx *repository.Store) error {
		u, err := b.upgradeOptions(ctx, tx, d, database, true)
		if err != nil {
			return err
		}
		if u.Blocked != "" {
			return upgradeError(u.Blocked)
		}
		if u.Invoice != nil {
			items, err := tx.OrderItems(ctx, u.Invoice.ID)
			if err != nil {
				return err
			}
			if same := items[u.Invoice.ID]; len(same) == 1 && *same[0].PackageID == packageID {
				inv = *u.Invoice
				return nil
			}
		}
		i := slices.IndexFunc(u.Options, func(o UpgradeOption) bool { return o.PackageID == packageID })
		if i < 0 {
			return domain.E(domain.KindConflict, "not_an_upgrade", "package_id is not a bigger package of the same product")
		}
		to := u.Options[i]
		if !to.HasRoom {
			return domain.E(domain.KindConflict, "upgrade_no_room", "no server has room for this package at the moment")
		}
		if _, err := tx.CancelUpgrades(ctx, u.order.ID, u.item.Product); err != nil {
			return err
		}
		now := time.Now()
		inv = domain.Invoice{UserID: u.order.UserID, DeploymentID: d.ID, UpgradeOf: &u.order.ID, BillingCycle: u.BillingCycle,
			Description:   shorten("Upgrade "+u.item.Name+" ke "+to.Name, 255),
			DescriptionEN: shorten("Upgrade "+format.English.Pick(u.item.Name, u.item.NameEN)+" to "+format.English.Pick(to.Name, to.NameEN), 255), SubtotalIDR: to.AmountIDR, AmountIDR: to.AmountIDR,
			PeriodStart: new(now.UnixMilli()), PeriodEnd: u.ExpiresAt, Status: domain.InvoiceUnpaid, DueAt: upgradeDue(now, *u.ExpiresAt, u.BillingCycle)}
		if err := b.saveInvoice(ctx, tx, &inv); err != nil {
			return err
		}
		if err := tx.CreateOrderItem(ctx, domain.OrderItem{InvoiceID: inv.ID, Product: u.item.Product, PackageID: &to.PackageID,
			ReplacesID: u.item.PackageID, Name: to.Name, NameEN: to.NameEN, PriceIDR: to.PriceIDR}); err != nil {
			return err
		}
		return b.Mail.orderPlaced(ctx, tx, inv)
	})
	return inv, err
}

// dropUpgrades closes the open upgrades of an order that gets another term,
// because they were priced for the old one.
func (b *Billing) dropUpgrades(ctx context.Context, tx *repository.Store, order domain.Invoice) error {
	n, err := tx.CancelUpgrades(ctx, order.ID, "")
	if err != nil || n == 0 {
		return err
	}
	return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: order.DeploymentID, Action: domain.ActionHealthCheck, Level: domain.LevelInfo,
		Message: "Tagihan upgrade yang belum dibayar ditutup karena masa aktif diperpanjang. Anda bisa memilih upgrade lagi setelah perpanjangan lunas.", IsClientVisible: true})
}

// settleUpgrade gives the services of an order their new package and returns
// those to deploy again. Money for an upgrade whose price no longer fits, for
// example because the term changed, has to be refunded by staff.
func (b *Billing) settleUpgrade(ctx context.Context, tx *repository.Store, inv domain.Invoice, provider, reference string) ([]int64, error) {
	// The same lock as Renew and Upgrade take.
	order, err := tx.LockInvoice(ctx, *inv.UpgradeOf)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	first, err := tx.MarkInvoicePaid(ctx, inv.ID, provider, reference, now.UnixMilli())
	if err != nil || !first {
		return nil, err
	}
	items, err := tx.OrderItems(ctx, order.ID, inv.ID)
	if err != nil {
		return nil, err
	}
	target := items[inv.ID][0]
	stands, err := upgradeStands(ctx, tx, inv, target, items[order.ID])
	if err != nil {
		return nil, err
	}
	if !stands {
		inv.PeriodStart, inv.PeriodEnd = nil, nil
		if err := b.Mail.paymentReceived(ctx, tx, inv, provider, now, true); err != nil {
			return nil, err
		}
		return nil, tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: inv.DeploymentID, Action: domain.ActionProvision, Level: domain.LevelError,
			Message: "payment for " + inv.InvoiceNumber + " arrived, but this upgrade no longer applies; refund it"})
	}
	inv.PeriodStart = new(now.UnixMilli())
	if err := tx.SetPeriod(ctx, inv.ID, *inv.PeriodStart, *inv.PeriodEnd); err != nil {
		return nil, err
	}
	if _, err := tx.CancelUpgrades(ctx, order.ID, target.Product); err != nil {
		return nil, err
	}
	if target.IsAddon() {
		// The node gets the new limit without a deployment, see CheckFiles.
		apply := growStorage
		if target.Product == domain.ItemBackup {
			apply = keepBackups
		}
		if err := apply(ctx, tx, inv, target, items[order.ID]); err != nil {
			return nil, err
		}
		if err := tx.AddCredit(ctx, order.ID, inv.CreditIDR); err != nil {
			return nil, err
		}
		return nil, b.Mail.paymentReceived(ctx, tx, inv, provider, now, false)
	}
	if err := tx.ReplaceOrderItem(ctx, order.ID, target); err != nil {
		return nil, err
	}
	pkg, err := tx.PackageByID(ctx, *target.PackageID)
	if err != nil {
		return nil, err
	}
	queued, err := resizeServices(ctx, tx, order.ID, inv.DeploymentID, pkg)
	if err != nil {
		return nil, err
	}
	return queued, b.Mail.paymentReceived(ctx, tx, inv, provider, now, false)
}

// upgradeStands reports whether the order is still as it was when the upgrade
// was priced.
func upgradeStands(ctx context.Context, tx *repository.Store, inv domain.Invoice, target domain.OrderItem, items []domain.OrderItem) (bool, error) {
	if !target.IsAddon() {
		i := slices.IndexFunc(items, func(i domain.OrderItem) bool { return i.Product == target.Product })
		if i < 0 || items[i].PackageID == nil || target.ReplacesID == nil || *items[i].PackageID != *target.ReplacesID {
			return false, nil
		}
	}
	term, err := tx.ItemTerm(ctx, *inv.UpgradeOf, target.Product)
	if err != nil || term == nil || *term != *inv.PeriodEnd {
		return false, err
	}
	// An open renewal still has the old price.
	renewing, err := hasOpenRenewal(ctx, tx, *inv.UpgradeOf)
	return !renewing, err
}

func resizeServices(ctx context.Context, tx *repository.Store, orderID, deploymentID int64, pkg domain.Package) (queued []int64, err error) {
	var services []domain.Deployment
	if pkg.Product == domain.ProductDatabase {
		d, err := tx.LockDeployment(ctx, deploymentID)
		if err != nil {
			return nil, err
		}
		services = append(services, d)
	} else if services, err = tx.DeploymentsByInvoice(ctx, orderID); err != nil {
		return nil, err
	}
	databasePackage := pkg.ID
	if pkg.Bundle != nil {
		databasePackage = pkg.Bundle.DatabaseID
	}
	for _, d := range services {
		if d.Status == domain.StatusCancelled {
			continue
		}
		if err := tx.ResizeDeployment(ctx, d.ID, resized(pkg, d)); err != nil {
			return nil, err
		}
		if d.IsDatabase() || d.IsApp() && pkg.Product != domain.ProductBackend {
			db, err := tx.DatabaseOf(ctx, d.ID)
			if err != nil {
				return nil, err
			}
			// A bundle has its own database, whatever else was ordered.
			if db.InvoiceID == orderID {
				if err := tx.ResizeDatabase(ctx, db.ID, databasePackage); err != nil {
					return nil, err
				}
			}
		}
		message := "Pembayaran upgrade diterima, " + pkg.Name + " sedang dipasang"
		switch d.Status {
		case domain.StatusActive, domain.StatusFailed:
			ok, err := tx.Transition(ctx, d.ID, d.Status, domain.StatusQueued)
			if err != nil {
				return nil, err
			}
			if ok {
				queued = append(queued, d.ID)
			}
		case domain.StatusSuspended:
			message = "Pembayaran upgrade diterima, " + pkg.Name + " dipasang setelah layanan aktif lagi"
		}
		if err := tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: d.ID, Action: domain.ActionProvision, Level: domain.LevelInfo,
			Message: message, IsClientVisible: true}); err != nil {
			return nil, err
		}
	}
	return queued, nil
}

// makeRoom plans the move of an upgraded service whose node is too small for
// it. The deployment that follows carries it out.
func (s *Deployments) makeRoom(ctx context.Context, d domain.Deployment, pkg domain.Package) (domain.Deployment, error) {
	if d.PreviousNodeID != nil {
		return d, nil // It is moving already.
	}
	from, err := s.Store.PackageByID(ctx, *d.ResizedFrom)
	if err != nil {
		return d, err
	}
	var database *domain.PackageFeatures
	if db, err := s.Store.DatabaseOf(ctx, d.ID); err == nil && !d.IsDatabase() && db.Status != domain.DatabasePendingPayment {
		database = &db.Features
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	nodes, err := s.Store.Nodes(ctx)
	if err != nil {
		return d, err
	}
	stays, moves := placement(nodes, d, from, pkg, database)
	if stays {
		return d, nil
	}
	// The old node of an earlier move may be the one it goes to now.
	if err := s.endRelayOf(ctx, d.ID); err != nil {
		return d, err
	}
	for _, id := range moves {
		moved := false
		err := s.Store.InTx(ctx, func(tx *repository.Store) error {
			locked, err := tx.LockDeployment(ctx, d.ID)
			if err == nil {
				moved, err = changeNode(ctx, tx, locked, id)
			}
			return err
		})
		var full *domain.Error
		if errors.As(err, &full) {
			continue // Someone else took the last place.
		}
		if err != nil {
			return d, err
		}
		if moved {
			s.logger(ctx, d.ID, &id, domain.ActionMigrate)(domain.LevelInfo, "the node is too small for "+pkg.Name+", moving", false)
			return s.Store.DeploymentByID(ctx, d.ID)
		}
	}
	return d, errors.New("no node has room for " + pkg.Name + ": free or add one, then deploy again")
}

// sizeDeployed ends an upgrade.
func (s *Deployments) sizeDeployed(ctx context.Context, d domain.Deployment, db *repository.DatabaseRow, log orchestrator.LogFunc) error {
	var databasePackage int64
	if db != nil {
		databasePackage = db.PackageID
	}
	// False when the client paid for another upgrade in the meantime, which is
	// deployed next.
	done, err := s.Store.SizeDeployed(ctx, d.ID, d.PackageID, databasePackage)
	if err != nil || !done {
		return err
	}
	log(domain.LevelInfo, "Upgrade selesai", true)
	if db != nil {
		// A full database can be written to again.
		s.recheckDatabases()
	}
	return nil
}
