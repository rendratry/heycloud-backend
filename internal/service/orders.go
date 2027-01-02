package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/payment"
	"github.com/rendratry/heycloud-backend/internal/registrar"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const (
	paymentWindow = 24 * time.Hour
	// closeGrace leaves time for payment notifications that arrive late.
	closeGrace       = 6 * time.Hour
	maxPendingOrders = 5
)

var wib = time.FixedZone("WIB", 7*3600)

// Billing turns orders into invoices and payments into deployments.
type Billing struct {
	Store       *repository.Store
	Gateway     payment.PaymentGateway
	Deployments *Deployments
	Mail        *Mail
	SitesDomain string
	WebURL      string

	// Registrar sells domains. DomainSales is false while it only simulates them
	// outside development.
	Registrar   registrar.Registrar
	DomainSales bool

	attempts  sync.Map // renewalAttempt -> time.Time
	domainsMu sync.Mutex
	zones     sync.Map // domain id -> *sync.Mutex, held while its records change
	// domainsDue asks to work on domains now.
	domainsDue chan struct{}
}

// Address is where a service is published.
type Address struct {
	SiteName     string `json:"site_name" validate:"required,min=2,max=120"`
	Subdomain    string `json:"subdomain" validate:"max=63"`
	CustomDomain string `json:"custom_domain" validate:"max=253"`
}

// SiteInput is a landing page, from the client's own code or from a template.
type SiteInput struct {
	Address
	Source     *AppSource `json:"source"`
	TemplateID int64      `json:"template_id" validate:"required_without=Source,excluded_with=Source"`
}

type AppOrder struct {
	Address
	AppSource
}

// OrderInput needs site for a landing page, app for a backend, both for a
// bundle, and database for a database.
type OrderInput struct {
	PackageID    int64  `json:"package_id" validate:"required"`
	BillingCycle string `json:"billing_cycle" validate:"required,oneof=monthly yearly"`
	// DatabasePackageID adds a database to a backend.
	DatabasePackageID int64 `json:"database_package_id"`
	// DatabaseEngine applies to every database in the order. Empty means MySQL.
	DatabaseEngine string     `json:"database_engine" validate:"omitempty,oneof=mysql mariadb postgresql valkey"`
	VoucherCode    string     `json:"voucher_code" validate:"max=40"`
	Site           *SiteInput `json:"site"`
	App            *AppOrder  `json:"app"`
	// BackupAddonID adds the backup add-on to the database of the order.
	BackupAddonID int64 `json:"backup_addon_id"`
	// Database is only for a database that is ordered without a backend.
	Database *DatabaseSite `json:"database"`
	// NewDomain is bought for the landing page, or for the backend without one.
	NewDomain *DomainPurchase `json:"new_domain"`
}

// Placed is a new order. The database of a backend is not listed by itself.
type Placed struct {
	DeploymentIDs []int64
	Invoice       domain.Invoice
}

var (
	subdomainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,61}[a-z0-9])$`)
	domainPattern    = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	imagePattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(?::\d{1,5}/[a-z0-9._-]+)?(?:/[a-z0-9._-]+)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)
	repoPattern      = regexp.MustCompile(`^https://(?:[a-z0-9-]+\.)+[a-z]{2,63}/[A-Za-z0-9_./~-]+$`)

	// Names that would impersonate Hey Cloud or collide with its own hosts.
	reservedSubdomains = []string{"www", "api", "admin", "app", "dashboard", "mail", "smtp", "imap", "ftp", "ns1", "ns2", "cdn",
		"static", "status", "blog", "docs", "help", "support", "bantuan", "billing", "pay", "payment", "bayar", "login", "masuk",
		"auth", "account", "akun", "secure", "staging", "dev", "test", "root", "console", "panel", "sso", "oauth",
		"signin", "sign-in", "register", "daftar", "verify", "verifikasi", "password", "security", "keamanan", "invoice", "tagihan", "pembayaran",
		"checkout", "ipaymu", "webmail", "email", "pop3", "autodiscover", "autoconfig", "mta-sts", "postmaster", "webmaster",
		"hostmaster", "abuse", "cpanel", "whm", "vpn", "ssh", "git", "ns3", "ns4", "dns", "node"}
)

// reservedName also refuses our own names inside another one, as in
// "heycloud-login": such an address asks for passwords in our name.
func reservedName(name string) bool {
	return slices.Contains(reservedSubdomains, name) || usesOurName(name)
}

// usesOurName finds the names of CompanyDomain and of the domain of free sites.
func usesOurName(name string) bool {
	plain := strings.ReplaceAll(name, "-", "")
	return strings.Contains(plain, "heycloud") || strings.Contains(plain, "heysite")
}

// publicHost tells whether a name can only belong to a server on the internet:
// not localhost, an IP address or a name such as metadata.google.internal.
func publicHost(host string) bool {
	if !domainPattern.MatchString(host) {
		return false
	}
	suffix, managed := publicsuffix.PublicSuffix(host)
	return managed || strings.Contains(suffix, ".")
}

// validImage accepts the name of a Docker image. The server itself fetches it,
// outside the firewall for containers, so its registry must be a public one.
func validImage(image string) bool {
	if !imagePattern.MatchString(image) {
		return false
	}
	// Docker's own rule for whether the first part is a registry.
	registry, _, more := strings.Cut(image, "/")
	if !more || !strings.ContainsAny(registry, ".:") && registry != "localhost" {
		return true
	}
	host, _, _ := strings.Cut(registry, ":")
	return publicHost(host)
}

// validRepository accepts the address of a public Git repository.
func validRepository(address string) bool {
	if !repoPattern.MatchString(address) {
		return false
	}
	host, _, _ := strings.Cut(strings.TrimPrefix(address, "https://"), "/")
	return publicHost(host)
}

// CheckSubdomain returns the normalized name, or why it cannot be used.
func (b *Billing) CheckSubdomain(ctx context.Context, name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !subdomainPattern.MatchString(name) || strings.HasPrefix(name, "xn--") {
		return name, domain.E(domain.KindInvalid, "invalid_subdomain", "subdomain must be 3 to 63 characters of a-z, 0-9 and hyphens")
	}
	if reservedName(name) || b.Deployments.UsedElsewhere(name) {
		return name, domain.E(domain.KindConflict, "subdomain_taken", "this subdomain is not available")
	}
	taken, err := b.Store.SubdomainTaken(ctx, name)
	if err == nil && taken {
		err = domain.E(domain.KindConflict, "subdomain_taken", "this subdomain is not available")
	}
	return name, err
}

func (b *Billing) newDeployment(ctx context.Context, userID, packageID int64, in Address) (*domain.Deployment, error) {
	d := &domain.Deployment{UserID: userID, PackageID: packageID, SiteName: strings.TrimSpace(in.SiteName),
		ContainerPort: 80, Status: domain.StatusPendingPayment, SSLStatus: domain.SSLPending}
	if in.Subdomain == "" && in.CustomDomain == "" {
		return nil, domain.E(domain.KindInvalid, "hostname_required", "choose a subdomain or a custom domain")
	}
	if in.Subdomain != "" {
		name, err := b.CheckSubdomain(ctx, in.Subdomain)
		if err != nil {
			return nil, err
		}
		d.Subdomain = &name
	}
	if in.CustomDomain != "" {
		name, err := CleanDomain(in.CustomDomain, b.SitesDomain)
		if err != nil {
			return nil, err
		}
		d.CustomDomain = &name
		if d.Subdomain == nil {
			target, err := b.subdomainFor(ctx, name)
			if err != nil {
				return nil, err
			}
			d.Subdomain = &target
		}
	}
	return d, nil
}

func (b *Billing) newSite(ctx context.Context, userID, packageID int64, in *SiteInput) (*domain.Deployment, error) {
	if in == nil {
		return nil, domain.E(domain.KindInvalid, "site_required", "this product needs site")
	}
	d, err := b.newDeployment(ctx, userID, packageID, in.Address)
	if err != nil {
		return nil, err
	}
	if in.Source != nil {
		return d, b.Deployments.setSource(ctx, d, true, *in.Source)
	}
	t, err := b.Store.SiteTemplateByID(ctx, in.TemplateID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !t.IsActive {
		return nil, domain.E(domain.KindConflict, "template_unavailable", "template_id is not an available template")
	}
	if err != nil {
		return nil, err
	}
	d.TemplateType, d.TemplateID = domain.TemplatePage, &t.ID
	return d, nil
}

func (b *Billing) newApp(ctx context.Context, userID, packageID int64, in *AppOrder) (*domain.Deployment, error) {
	if in == nil {
		return nil, domain.E(domain.KindInvalid, "app_required", "this product needs app")
	}
	d, err := b.newDeployment(ctx, userID, packageID, in.Address)
	if err != nil {
		return nil, err
	}
	return d, b.Deployments.setSource(ctx, d, false, in.AppSource)
}

// soldPackage returns a package that clients may order now.
func (b *Billing) soldPackage(ctx context.Context, id int64) (domain.Package, error) {
	pkg, err := b.Store.PackageByID(ctx, id)
	if err != nil {
		return pkg, orNotFound(err, "package")
	}
	if !pkg.IsActive {
		return pkg, domain.NotFound("package")
	}
	return pkg, nil
}

func (b *Billing) databasePackage(ctx context.Context, id int64) (domain.Package, error) {
	pkg, err := b.soldPackage(ctx, id)
	if err == nil && pkg.Product != domain.ProductDatabase {
		err = domain.E(domain.KindInvalid, "wrong_product", "the package is not a database")
	}
	return pkg, err
}

func price(pkg domain.Package, cycle string) int64 {
	if cycle == domain.CycleYearly {
		return pkg.PriceYearlyIDR
	}
	return pkg.PriceMonthlyIDR
}

func orderLine(pkg domain.Package, cycle string) domain.OrderLine {
	return domain.OrderLine{PackageID: pkg.ID, Product: pkg.Product, Name: pkg.Name, NameEN: pkg.NameEN, PriceIDR: price(pkg, cycle)}
}

func (b *Billing) checkOpenOrders(ctx context.Context, userID int64) error {
	open, err := b.Store.CountUnpaidOrders(ctx, userID)
	if err == nil && open >= maxPendingOrders {
		err = domain.E(domain.KindConflict, "too_many_pending_orders", "pay or wait out your %d open orders first", open)
	}
	return err
}

// draft is an order before it is saved.
type draft struct {
	site, app *domain.Deployment
	// alone is the deployment of a database without a backend.
	alone    *domain.Deployment
	database *domain.ClientDatabase
	lines    []domain.OrderLine
	// bought is a new domain. It is not in lines, because it is paid by the year
	// and no voucher covers it.
	bought *domain.SoldDomain
}

func (b *Billing) draftOrder(ctx context.Context, userID int64, in OrderInput) (o draft, err error) {
	pkg, err := b.soldPackage(ctx, in.PackageID)
	if err != nil {
		return o, err
	}
	o.lines = []domain.OrderLine{orderLine(pkg, in.BillingCycle)}
	if in.NewDomain != nil {
		if o.bought, err = b.buyForOrder(ctx, userID, pkg.Product, in); err != nil {
			return o, err
		}
	}
	if in.DatabasePackageID != 0 && pkg.Product != domain.ProductBackend {
		return o, domain.E(domain.KindInvalid, "wrong_product", "a database can only be added to a backend")
	}
	sitePackage, appPackage, databasePackage := pkg.ID, pkg.ID, in.DatabasePackageID
	switch pkg.Product {
	case domain.ProductDatabase:
		if o.alone, o.database, err = b.newPublicDatabase(ctx, userID, pkg.ID, in.DatabaseEngine, in.Database); err != nil {
			return o, err
		}
		o.lines, err = b.withBackups(ctx, o.lines, o.database, in.BackupAddonID, in.BillingCycle)
		return o, err
	case domain.ProductBundle:
		if pkg.Bundle == nil {
			return o, domain.NotFound("package")
		}
		sitePackage, appPackage, databasePackage = pkg.Bundle.LandingPageID, pkg.Bundle.BackendID, pkg.Bundle.DatabaseID
	}
	if pkg.Product != domain.ProductBackend {
		if o.site, err = b.newSite(ctx, userID, sitePackage, in.Site); err != nil {
			return o, err
		}
	}
	if pkg.Product != domain.ProductLandingPage {
		if o.app, err = b.newApp(ctx, userID, appPackage, in.App); err != nil {
			return o, err
		}
	}
	if databasePackage == 0 {
		if in.BackupAddonID != 0 {
			err = domain.E(domain.KindInvalid, "wrong_product", "backup_addon_id needs a database")
		}
		return o, err
	}
	if pkg.Product == domain.ProductBackend {
		add, err := b.databasePackage(ctx, databasePackage)
		if err != nil {
			return o, err
		}
		o.lines = append(o.lines, orderLine(add, in.BillingCycle))
	}
	if o.database, err = b.Deployments.newDatabase(databasePackage, in.DatabaseEngine); err != nil {
		return o, err
	}
	o.lines, err = b.withBackups(ctx, o.lines, o.database, in.BackupAddonID, in.BillingCycle)
	return o, err
}

func newInvoice(userID int64, cycle string, lines []domain.OrderLine) *domain.Invoice {
	inv := &domain.Invoice{UserID: userID, BillingCycle: cycle, Status: domain.InvoiceUnpaid, DueAt: time.Now().Add(paymentWindow).UnixMilli()}
	names, english := make([]string, len(lines)), make([]string, len(lines))
	for i, l := range lines {
		names[i], english[i] = l.Name, format.English.Pick(l.Name, l.NameEN)
		inv.SubtotalIDR += l.PriceIDR
	}
	inv.AmountIDR = inv.SubtotalIDR
	inv.Description, inv.DescriptionEN = strings.Join(names, " + "), strings.Join(english, " + ")
	return inv
}

// saveOrder saves the invoice of a new order and what it contains.
func (b *Billing) saveOrder(ctx context.Context, tx *repository.Store, inv *domain.Invoice, lines []domain.OrderLine) error {
	if err := b.saveInvoice(ctx, tx, inv); err != nil {
		return err
	}
	for _, l := range lines {
		item := domain.OrderItem{InvoiceID: inv.ID, Product: l.Product, Amount: l.Amount, Name: l.Name, NameEN: l.NameEN, PriceIDR: l.PriceIDR}
		if l.AddonID != 0 {
			item.AddonID = &l.AddonID
		} else {
			item.PackageID = &l.PackageID
		}
		if err := tx.CreateOrderItem(ctx, item); err != nil {
			return err
		}
	}
	return nil
}

func (b *Billing) saveInvoice(ctx context.Context, tx *repository.Store, inv *domain.Invoice) (err error) {
	inv.PaymentProvider = b.Gateway.Name()
	if inv.InvoiceNumber, err = tx.NextInvoiceNumber(ctx, time.Now().In(wib).Year()); err != nil {
		return err
	}
	return tx.CreateInvoice(ctx, inv)
}

// settleFree pays an invoice that a voucher covers completely, in the
// transaction that places the order. Wake the deployments after the commit.
func (b *Billing) settleFree(ctx context.Context, tx *repository.Store, inv *domain.Invoice) ([]int64, error) {
	if inv.AmountIDR > 0 {
		return nil, nil
	}
	queued, err := b.settleIn(ctx, tx, *inv, "voucher", *inv.VoucherCode)
	if err == nil {
		*inv, err = tx.InvoiceByID(ctx, inv.ID)
	}
	return queued, err
}

// PlaceOrder creates everything a package contains, and one invoice for it.
func (b *Billing) PlaceOrder(ctx context.Context, userID int64, in OrderInput) (Placed, error) {
	if err := b.checkOpenOrders(ctx, userID); err != nil {
		return Placed{}, err
	}
	o, err := b.draftOrder(ctx, userID, in)
	if err != nil {
		return Placed{}, err
	}
	charged := o.lines
	if o.bought != nil {
		charged = append(slices.Clone(o.lines), domainLine(*o.bought))
	}
	inv := newInvoice(userID, in.BillingCycle, charged)
	var placed Placed
	var queued []int64
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := redeemVoucher(ctx, tx, inv, in.VoucherCode, o.lines); err != nil {
			return err
		}
		for _, d := range []*domain.Deployment{o.site, o.app, o.alone} {
			if d == nil {
				continue
			}
			if err := tx.CreateDeployment(ctx, d); err != nil {
				return err
			}
			placed.DeploymentIDs = append(placed.DeploymentIDs, d.ID)
		}
		inv.DeploymentID = placed.DeploymentIDs[0]
		if err := b.saveOrder(ctx, tx, inv, o.lines); err != nil {
			return err
		}
		for _, id := range placed.DeploymentIDs {
			if err := tx.SetDeploymentInvoice(ctx, id, inv.ID); err != nil {
				return err
			}
		}
		if o.database != nil {
			owner := o.app
			if o.alone != nil {
				owner = o.alone
			}
			o.database.DeploymentID, o.database.InvoiceID = owner.ID, inv.ID
			if err := tx.CreateDatabase(ctx, o.database); err != nil {
				return err
			}
		}
		if o.bought != nil {
			o.bought.DeploymentID, o.bought.InvoiceID = placed.DeploymentIDs[0], inv.ID
			if err := tx.CreateDomain(ctx, o.bought); repository.IsDuplicate(err) {
				return errDomainUnavailable
			} else if err != nil {
				return err
			}
		}
		var err error
		if queued, err = b.settleFree(ctx, tx, inv); err != nil {
			return err
		}
		return b.Mail.orderPlaced(ctx, tx, *inv)
	})
	if repository.IsDuplicate(err) {
		return Placed{}, domain.E(domain.KindConflict, "hostname_taken", "this subdomain or domain is already in use")
	}
	if err != nil {
		return Placed{}, err
	}
	b.wake(queued)
	placed.Invoice = *inv
	return placed, nil
}

type DatabaseOrder struct {
	PackageID int64 `json:"package_id" validate:"required"`
	// Engine is MySQL when empty.
	Engine       string `json:"engine" validate:"omitempty,oneof=mysql mariadb postgresql valkey"`
	BillingCycle string `json:"billing_cycle" validate:"required,oneof=monthly yearly"`
	VoucherCode  string `json:"voucher_code" validate:"max=40"`
	// BackupAddonID adds the backup add-on.
	BackupAddonID int64 `json:"backup_addon_id"`
}

// AddDatabase orders a database for a backend that already runs.
func (b *Billing) AddDatabase(ctx context.Context, d domain.Deployment, in DatabaseOrder) (domain.Invoice, error) {
	if !d.IsApp() {
		return domain.Invoice{}, domain.E(domain.KindConflict, "not_an_app", "a database can only be added to a backend")
	}
	if d.Status != domain.StatusActive && d.Status != domain.StatusFailed {
		return domain.Invoice{}, domain.E(domain.KindConflict, "invalid_state", "a database cannot be added to a %s deployment", d.Status)
	}
	if err := b.checkOpenOrders(ctx, d.UserID); err != nil {
		return domain.Invoice{}, err
	}
	pkg, err := b.databasePackage(ctx, in.PackageID)
	if err != nil {
		return domain.Invoice{}, err
	}
	db, err := b.Deployments.newDatabase(pkg.ID, in.Engine)
	if err != nil {
		return domain.Invoice{}, err
	}
	lines, err := b.withBackups(ctx, []domain.OrderLine{orderLine(pkg, in.BillingCycle)}, db, in.BackupAddonID, in.BillingCycle)
	if err != nil {
		return domain.Invoice{}, err
	}
	inv := newInvoice(d.UserID, in.BillingCycle, lines)
	inv.DeploymentID = d.ID
	var queued []int64
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := redeemVoucher(ctx, tx, inv, in.VoucherCode, lines); err != nil {
			return err
		}
		if err := b.saveOrder(ctx, tx, inv, lines); err != nil {
			return err
		}
		db.DeploymentID, db.InvoiceID = d.ID, inv.ID
		if err := tx.CreateDatabase(ctx, db); err != nil {
			return err
		}
		var err error
		if queued, err = b.settleFree(ctx, tx, inv); err != nil {
			return err
		}
		return b.Mail.orderPlaced(ctx, tx, *inv)
	})
	if repository.IsDuplicate(err) {
		err = domain.E(domain.KindConflict, "database_exists", "this backend already has a database, or an unpaid order for one")
	}
	if err != nil {
		return domain.Invoice{}, err
	}
	b.wake(queued)
	return *inv, nil
}

// PaysOnline is false while staff confirms every payment by hand.
func (b *Billing) PaysOnline() bool {
	_, manual := b.Gateway.(payment.Manual)
	return !manual
}

// Pay returns the invoice with a payment URL, reusing an open session.
func (b *Billing) Pay(ctx context.Context, user domain.User, inv domain.Invoice) (domain.Invoice, error) {
	expires := time.UnixMilli(inv.DueAt)
	if inv.RenewalOf != nil {
		// A renewal can be paid late, so its payment page gets a time of its own.
		expires = time.Now().Add(paymentWindow)
	}
	remaining := time.Until(expires)
	if inv.Status != domain.InvoiceUnpaid || remaining <= 0 {
		return inv, domain.E(domain.KindConflict, "invoice_not_payable", "this invoice can no longer be paid")
	}
	if !b.PaysOnline() {
		// Our own page tells how to pay. It is not saved, so the next try goes to
		// the gateway once there is one.
		page := b.WebURL + "/dashboard/billing?manual_payment=1&invoice=" + inv.InvoiceNumber
		inv.PaymentURL, inv.PaymentExpiresAt = &page, nil
		return inv, nil
	}
	if inv.PaymentURL != nil && (inv.PaymentExpiresAt == nil || *inv.PaymentExpiresAt > repository.Now()) {
		return inv, nil
	}
	back := b.WebURL + "/dashboard/billing?invoice=" + inv.InvoiceNumber
	session, err := b.Gateway.CreateCheckout(ctx, payment.CheckoutRequest{
		InvoiceNumber: inv.InvoiceNumber, Description: "Hey Cloud " + inv.InvoiceNumber, AmountIDR: inv.AmountIDR,
		ExpiresHours: int((remaining + time.Hour - 1) / time.Hour),
		BuyerName:    user.Name, BuyerEmail: user.Email, BuyerPhone: user.Phone, ReturnURL: back, CancelURL: back,
	})
	if err != nil {
		return inv, upstream(err)
	}
	if err := b.Store.SavePaymentSession(ctx, inv.ID, session.Reference, session.URL, expires.UnixMilli()); err != nil {
		return inv, err
	}
	return b.Store.InvoiceByID(ctx, inv.ID)
}

// HandleNotification processes a webhook. The payload is only a hint: the paid
// state, amount and invoice number all come from asking the gateway, so a
// forged or replayed notification cannot mark anything as paid.
func (b *Billing) HandleNotification(ctx context.Context, transactionID, invoiceNumber string) error {
	if transactionID == "" || len(transactionID) > 100 || invoiceNumber == "" {
		return domain.E(domain.KindInvalid, "invalid_payload", "trx_id and reference_id are required")
	}
	inv, err := b.Store.InvoiceByNumber(ctx, invoiceNumber)
	if err != nil {
		return orNotFound(err, "invoice")
	}
	if inv.Status == domain.InvoicePaid {
		return nil
	}
	t, err := b.Gateway.Transaction(ctx, transactionID)
	if err == payment.ErrUnknownTransaction {
		return domain.E(domain.KindInvalid, "unknown_transaction", "the payment gateway does not know this transaction")
	}
	if err != nil {
		return upstream(err)
	}
	if t.InvoiceNumber != inv.InvoiceNumber {
		return domain.E(domain.KindInvalid, "transaction_mismatch", "the transaction belongs to another invoice")
	}
	if t.State != payment.StatePaid {
		return nil
	}
	if t.AmountIDR < inv.AmountIDR {
		return domain.E(domain.KindInvalid, "amount_mismatch", "the paid amount is lower than the invoice")
	}
	return b.settle(ctx, inv, b.Gateway.Name(), transactionID)
}

// MarkPaid is the superadmin override, for example for a bank transfer.
func (b *Billing) MarkPaid(ctx context.Context, id int64, note string) error {
	inv, err := b.Store.InvoiceByID(ctx, id)
	if err != nil {
		return orNotFound(err, "invoice")
	}
	if inv.Status != domain.InvoiceUnpaid {
		return domain.E(domain.KindConflict, "invalid_state", "a %s invoice cannot be marked as paid", inv.Status)
	}
	return b.settle(ctx, inv, "manual", note)
}

// settle marks the invoice paid and queues what it pays for exactly once.
func (b *Billing) settle(ctx context.Context, inv domain.Invoice, provider, reference string) error {
	var queued []int64
	err := b.Store.InTx(ctx, func(tx *repository.Store) (err error) {
		queued, err = b.settleIn(ctx, tx, inv, provider, reference)
		return err
	})
	if err == nil {
		b.wake(queued)
		b.wakeDomains()
		if inv.RenewalOf != nil {
			b.resumeRenewed(ctx)
		}
		if inv.RenewalOf != nil || inv.UpgradeOf != nil {
			b.Deployments.RecheckFiles()
		}
	}
	return err
}

func (b *Billing) wake(deployments []int64) {
	for _, id := range deployments {
		b.Deployments.wake(id)
	}
}

// settleIn returns the deployments to wake after the transaction commits.
func (b *Billing) settleIn(ctx context.Context, tx *repository.Store, inv domain.Invoice, provider, reference string) ([]int64, error) {
	now := time.Now()
	months := termMonths(inv.BillingCycle)
	expires := addMonths(now.In(wib), months).UnixMilli()
	if inv.RenewalOf != nil {
		return nil, b.settleRenewal(ctx, tx, inv, provider, reference, months)
	}
	if inv.UpgradeOf != nil {
		return b.settleUpgrade(ctx, tx, inv, provider, reference)
	}
	if inv.DomainID != nil {
		return nil, b.settleDomain(ctx, tx, inv, provider, reference)
	}
	var queued []int64
	first, err := tx.MarkInvoicePaid(ctx, inv.ID, provider, reference, now.UnixMilli())
	if err != nil || !first {
		return nil, err
	}
	note := func(id int64, level, message string, visible bool) error {
		return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: id, Action: domain.ActionProvision, Level: level, Message: message, IsClientVisible: visible})
	}
	deployments, err := tx.DeploymentsByInvoice(ctx, inv.ID)
	if err != nil {
		return nil, err
	}
	for _, d := range deployments {
		ok, err := tx.Transition(ctx, d.ID, domain.StatusPendingPayment, domain.StatusQueued)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		queued = append(queued, d.ID)
		if err := tx.SetExpiry(ctx, d.ID, expires); err != nil {
			return nil, err
		}
		if err := note(d.ID, domain.LevelInfo, "Pembayaran diterima, "+strings.ToLower(noun(d))+" masuk antrean", true); err != nil {
			return nil, err
		}
	}
	backend, err := tx.SettleDatabase(ctx, inv.ID, expires)
	if err != nil {
		return nil, err
	}
	tooLate := backend == 0 && len(queued) == 0
	if _, err := tx.MoveDomains(ctx, inv.ID, domain.DomainPendingPayment, domain.DomainRegistering); err != nil {
		return nil, err
	}
	if !tooLate {
		inv.PeriodStart, inv.PeriodEnd = new(now.UnixMilli()), &expires
		if err := tx.SetPeriod(ctx, inv.ID, *inv.PeriodStart, expires); err != nil {
			return nil, err
		}
	}
	if err := b.Mail.paymentReceived(ctx, tx, inv, provider, now, tooLate); err != nil {
		return nil, err
	}
	switch {
	case backend != 0 && !slices.Contains(queued, backend):
		if err := note(backend, domain.LevelInfo, "Pembayaran diterima, database sedang disiapkan", true); err != nil {
			return nil, err
		}
		// A busy or suspended backend gets its database when it is done.
		for _, from := range []domain.DeploymentStatus{domain.StatusActive, domain.StatusFailed} {
			ok, err := tx.Transition(ctx, backend, from, domain.StatusQueued)
			if err != nil {
				return nil, err
			}
			if ok {
				queued = append(queued, backend)
				break
			}
		}
	case tooLate:
		return nil, note(inv.DeploymentID, domain.LevelError,
			"payment for "+inv.InvoiceNumber+" arrived after the order was closed; refund it or place a new order for the client", false)
	}
	return queued, nil
}

// Cancel is the superadmin action for an unpaid invoice.
func (b *Billing) Cancel(ctx context.Context, id int64) error {
	inv, err := b.Store.InvoiceByID(ctx, id)
	if err != nil {
		return orNotFound(err, "invoice")
	}
	closed, err := b.closeOrder(ctx, inv, domain.InvoiceCancelled)
	if err == nil && !closed {
		return domain.E(domain.KindConflict, "invalid_state", "only unpaid invoices can be cancelled")
	}
	return err
}

func (b *Billing) closeOrder(ctx context.Context, inv domain.Invoice, status string) (closed bool, err error) {
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		if closed, err = tx.CloseInvoice(ctx, inv.ID, status); err != nil || !closed {
			return err
		}
		deployments, err := tx.DeploymentsByInvoice(ctx, inv.ID)
		if err != nil {
			return err
		}
		for _, d := range deployments {
			if d.Status != domain.StatusPendingPayment {
				continue
			}
			if d.NodeID != nil {
				if err := tx.ReleaseSlot(ctx, *d.NodeID); err != nil {
					return err
				}
			}
			if err := tx.ReleaseHostname(ctx, d.ID); err != nil {
				return err
			}
		}
		if _, err := tx.MoveDomains(ctx, inv.ID, domain.DomainPendingPayment, domain.DomainCancelled); err != nil {
			return err
		}
		return tx.CancelDatabase(ctx, inv.ID)
	})
	return closed, err
}

// ExpireOverdue closes orders and renewals that were never paid.
func (b *Billing) ExpireOverdue(ctx context.Context) error {
	overdue, err := b.Store.OverdueInvoices(ctx, time.Now().Add(-closeGrace).UnixMilli(), time.Now().Add(-domain.RenewalOpenFor).UnixMilli())
	if err != nil {
		return err
	}
	for _, inv := range overdue {
		if _, err := b.closeOrder(ctx, inv, domain.InvoiceExpired); err != nil {
			return err
		}
	}
	return nil
}

// Run closes overdue invoices and renews services until ctx is cancelled.
func (b *Billing) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { everyOr(ctx, 30*time.Second, b.domainsDue, b.SyncDomains) })
	every(ctx, 5*time.Minute, func(ctx context.Context) error {
		return errors.Join(b.ExpireOverdue(ctx), b.RenewServices(ctx), b.EndStorage(ctx), b.RemindOffers(ctx), b.RenewDomains(ctx))
	})
}

// addMonths keeps the day of month, clamped: 31 Jan + 1 month = 28 or 29 Feb.
func addMonths(t time.Time, months int) time.Time {
	out := t.AddDate(0, months, 0)
	if out.Day() != t.Day() {
		out = out.AddDate(0, 0, -out.Day())
	}
	return out
}

func upstream(err error) error {
	slog.Error("payment gateway failed", "error", err)
	return domain.E(domain.KindUpstream, "payment_gateway_error", "the payment gateway is not responding, try again shortly")
}
