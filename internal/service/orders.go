package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/payment"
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
	SitesDomain string
	WebURL      string
}

type OrderInput struct {
	PackageID     int64  `json:"package_id" validate:"required"`
	BillingCycle  string `json:"billing_cycle" validate:"required,oneof=monthly yearly"`
	SiteName      string `json:"site_name" validate:"required,min=2,max=120"`
	Subdomain     string `json:"subdomain" validate:"max=63"`
	CustomDomain  string `json:"custom_domain" validate:"max=253"`
	TemplateType  string `json:"template_type" validate:"required,oneof=page static_site docker_app"`
	TemplateID    int64  `json:"template_id"`
	RepoOrImage   string `json:"repo_or_image" validate:"max=300"`
	ContainerPort int    `json:"container_port" validate:"omitempty,gte=1,lte=65535"`
}

var (
	subdomainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,61}[a-z0-9])$`)
	domainPattern    = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	imagePattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(?::\d{1,5}/[a-z0-9._-]+)?(?:/[a-z0-9._-]+)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)
	repoPattern      = regexp.MustCompile(`^https://(?:[a-z0-9-]+\.)+[a-z]{2,63}/[A-Za-z0-9_./~-]+$`)

	// Names that would impersonate Hey Cloud or collide with its own hosts.
	reservedSubdomains = []string{"www", "api", "admin", "app", "dashboard", "mail", "smtp", "imap", "ftp", "ns1", "ns2", "cdn",
		"static", "status", "blog", "docs", "help", "support", "bantuan", "billing", "pay", "payment", "bayar", "login", "masuk",
		"auth", "account", "akun", "secure", "heycloud", "hey-cloud", "staging", "dev", "test"}
)

// CheckSubdomain returns the normalized name, or why it cannot be used.
func (b *Billing) CheckSubdomain(ctx context.Context, name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !subdomainPattern.MatchString(name) || strings.HasPrefix(name, "xn--") {
		return name, domain.E(domain.KindInvalid, "invalid_subdomain", "subdomain must be 3 to 63 characters of a-z, 0-9 and hyphens")
	}
	if slices.Contains(reservedSubdomains, name) {
		return name, domain.E(domain.KindConflict, "subdomain_taken", "this subdomain is not available")
	}
	taken, err := b.Store.SubdomainTaken(ctx, name)
	if err == nil && taken {
		err = domain.E(domain.KindConflict, "subdomain_taken", "this subdomain is not available")
	}
	return name, err
}

func (b *Billing) newDeployment(ctx context.Context, userID int64, in OrderInput) (*domain.Deployment, error) {
	d := &domain.Deployment{UserID: userID, PackageID: in.PackageID, SiteName: strings.TrimSpace(in.SiteName), TemplateType: in.TemplateType,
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
		name := strings.ToLower(strings.TrimSpace(in.CustomDomain))
		// Our own zone is only reachable through the subdomain field, which
		// enforces the reserved names.
		if !domainPattern.MatchString(name) || name == b.SitesDomain || strings.HasSuffix(name, "."+b.SitesDomain) {
			return nil, domain.E(domain.KindInvalid, "invalid_custom_domain", "custom_domain is not a valid domain name")
		}
		d.CustomDomain = &name
	}
	in.RepoOrImage = strings.TrimSpace(in.RepoOrImage)
	switch in.TemplateType {
	case domain.TemplatePage:
		t, err := b.Store.SiteTemplateByID(ctx, in.TemplateID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !t.IsActive {
			return nil, domain.E(domain.KindConflict, "template_unavailable", "template_id is not an available template")
		}
		if err != nil {
			return nil, err
		}
		d.TemplateID = &t.ID
	case domain.TemplateDockerApp:
		if !imagePattern.MatchString(in.RepoOrImage) {
			return nil, domain.E(domain.KindInvalid, "invalid_image", "repo_or_image must be a public Docker image such as nginx:alpine")
		}
		if in.ContainerPort != 0 {
			d.ContainerPort = in.ContainerPort
		}
		d.RepoOrImage = in.RepoOrImage
	case domain.TemplateStaticSite:
		if !repoPattern.MatchString(in.RepoOrImage) {
			return nil, domain.E(domain.KindInvalid, "invalid_repo", "repo_or_image must be a public https Git repository URL")
		}
		d.RepoOrImage = in.RepoOrImage
	}
	return d, nil
}

// PlaceOrder creates the deployment and its first invoice.
func (b *Billing) PlaceOrder(ctx context.Context, userID int64, in OrderInput) (domain.Deployment, domain.Invoice, error) {
	fail := func(err error) (domain.Deployment, domain.Invoice, error) {
		return domain.Deployment{}, domain.Invoice{}, err
	}
	pkg, err := b.Store.PackageByID(ctx, in.PackageID)
	if err != nil {
		return fail(orNotFound(err, "package"))
	}
	if !pkg.IsActive {
		return fail(domain.NotFound("package"))
	}
	pending, err := b.Store.CountPendingOrders(ctx, userID)
	if err != nil {
		return fail(err)
	}
	if pending >= maxPendingOrders {
		return fail(domain.E(domain.KindConflict, "too_many_pending_orders", "pay or wait out your %d open orders first", pending))
	}
	d, err := b.newDeployment(ctx, userID, in)
	if err != nil {
		return fail(err)
	}
	now := time.Now()
	inv := &domain.Invoice{UserID: userID, AmountIDR: pkg.PriceMonthlyIDR, BillingCycle: in.BillingCycle, Status: domain.InvoiceUnpaid,
		PaymentProvider: b.Gateway.Name(), DueAt: now.Add(paymentWindow).UnixMilli()}
	if in.BillingCycle == domain.CycleYearly {
		inv.AmountIDR = pkg.PriceYearlyIDR
	}
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		if err := tx.CreateDeployment(ctx, d); err != nil {
			return err
		}
		inv.DeploymentID = d.ID
		if inv.InvoiceNumber, err = tx.NextInvoiceNumber(ctx, now.In(wib).Year()); err != nil {
			return err
		}
		return tx.CreateInvoice(ctx, inv)
	})
	if repository.IsDuplicate(err) {
		return fail(domain.E(domain.KindConflict, "hostname_taken", "this subdomain or domain is already in use"))
	}
	if err != nil {
		return fail(err)
	}
	return *d, *inv, nil
}

// Pay returns the invoice with a payment URL, reusing an open session.
func (b *Billing) Pay(ctx context.Context, user domain.User, inv domain.Invoice) (domain.Invoice, error) {
	remaining := time.Until(time.UnixMilli(inv.DueAt))
	if inv.Status != domain.InvoiceUnpaid || remaining <= 0 {
		return inv, domain.E(domain.KindConflict, "invoice_not_payable", "this invoice can no longer be paid")
	}
	if inv.PaymentURL != nil {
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
	if err := b.Store.SavePaymentSession(ctx, inv.ID, session.Reference, session.URL); err != nil {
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

// settle marks the invoice paid and queues the deployment exactly once.
func (b *Billing) settle(ctx context.Context, inv domain.Invoice, provider, reference string) error {
	now := time.Now()
	queued := false
	err := b.Store.InTx(ctx, func(tx *repository.Store) error {
		first, err := tx.MarkInvoicePaid(ctx, inv.ID, provider, reference, now.UnixMilli())
		if err != nil || !first {
			return err
		}
		if queued, err = tx.Transition(ctx, inv.DeploymentID, domain.StatusPendingPayment, domain.StatusQueued); err != nil {
			return err
		}
		entry := domain.DeploymentLog{DeploymentID: inv.DeploymentID, Action: domain.ActionProvision, Level: domain.LevelInfo,
			Message: "Pembayaran diterima, website masuk antrean", IsClientVisible: true}
		if !queued {
			entry.Level, entry.IsClientVisible = domain.LevelError, false
			entry.Message = "payment for " + inv.InvoiceNumber + " arrived after the order was closed; refund it or place a new order for the client"
			return tx.AddLog(ctx, &entry)
		}
		months := 1
		if inv.BillingCycle == domain.CycleYearly {
			months = 12
		}
		if err := tx.SetExpiry(ctx, inv.DeploymentID, addMonths(now.In(wib), months).UnixMilli()); err != nil {
			return err
		}
		return tx.AddLog(ctx, &entry)
	})
	if err == nil && queued {
		b.Deployments.wake(inv.DeploymentID)
	}
	return err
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
		d, err := tx.LockDeployment(ctx, inv.DeploymentID)
		if err != nil || d.Status != domain.StatusPendingPayment {
			return err
		}
		if d.NodeID != nil {
			if err := tx.ReleaseSlot(ctx, *d.NodeID); err != nil {
				return err
			}
		}
		return tx.ReleaseHostname(ctx, d.ID)
	})
	return closed, err
}

// ExpireOverdue closes orders that were never paid.
func (b *Billing) ExpireOverdue(ctx context.Context) error {
	overdue, err := b.Store.OverdueInvoices(ctx, time.Now().Add(-closeGrace).UnixMilli())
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

// Run expires overdue orders until ctx is cancelled.
func (b *Billing) Run(ctx context.Context) { every(ctx, 5*time.Minute, b.ExpireOverdue) }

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
