package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// retryAfter keeps an unreachable node from filling the log of its services.
const retryAfter = time.Hour

// Mail is one email with a single button.
type Mail struct {
	// Key makes sure that an email is sent once.
	Key      string
	To, Name string
	Subject  string
	Heading  string
	Lines    []string
	Button   string
	URL      string
}

// Mailer queues an email in the transaction, so that it is sent only if what
// it reports was saved.
type Mailer interface {
	Queue(ctx context.Context, tx *repository.Store, m Mail) error
}

// RenewServices moves every service through the end of its term: invoice,
// reminders, suspension, and back once it is paid.
func (b *Billing) RenewServices(ctx context.Context) error {
	return errors.Join(b.issueRenewals(ctx), b.sendNotices(ctx), b.suspendUnpaid(ctx), b.retryRenewed(ctx))
}

func (b *Billing) issueRenewals(ctx context.Context) error {
	due, err := b.Store.DueForRenewal(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range due {
		if _, err := b.Renew(ctx, r.OrderID); err != nil {
			errs = append(errs, fmt.Errorf("renew order %d: %w", r.OrderID, err))
		}
	}
	return errors.Join(errs...)
}

// Renew returns the open renewal of an order, or creates one for the term after
// the current one. The price is that of the order without its voucher, so a
// later change to a package does not change what a client pays.
func (b *Billing) Renew(ctx context.Context, orderID int64) (domain.Invoice, error) {
	var inv domain.Invoice
	err := b.Store.InTx(ctx, func(tx *repository.Store) error {
		order, err := tx.LockInvoice(ctx, orderID)
		if err != nil {
			return orNotFound(err, "invoice")
		}
		term, err := tx.OrderTerm(ctx, orderID)
		if err != nil {
			return err
		}
		if term == nil || order.RenewalOf != nil {
			return domain.E(domain.KindConflict, "not_renewable", "only a service that has been delivered can be renewed")
		}
		earlier, err := tx.UnpaidRenewals(ctx, []int64{orderID})
		if err != nil {
			return err
		}
		now := time.Now()
		cutOff := false
		for _, r := range earlier {
			if r.Status == domain.InvoiceUnpaid {
				inv = r
				return nil
			}
			cutOff = cutOff || r.PeriodStart != nil && *r.PeriodStart == *term && domain.NoticeAt(r.DueAt, now.UnixMilli()) == domain.NoticeCutOff
		}
		end := addMonths(time.UnixMilli(*term).In(wib), termMonths(order.BillingCycle)).UnixMilli()
		inv = domain.Invoice{UserID: order.UserID, DeploymentID: order.DeploymentID, RenewalOf: &order.ID, BillingCycle: order.BillingCycle,
			Description: shorten("Perpanjangan "+order.Description, 255), SubtotalIDR: order.SubtotalIDR, AmountIDR: order.SubtotalIDR,
			PeriodStart: term, PeriodEnd: &end, Status: domain.InvoiceUnpaid,
			DueAt: max(*term, now.Add(domain.RenewalMinNotice).UnixMilli())}
		if cutOff {
			// The service is suspended already, so there is nothing to warn about.
			inv.Notice = domain.NoticeCutOff
		}
		if err := b.saveInvoice(ctx, tx, &inv); err != nil {
			return err
		}
		return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: order.DeploymentID, Action: domain.ActionHealthCheck, Level: domain.LevelInfo,
			Message: "Tagihan perpanjangan " + inv.InvoiceNumber + " terbit, jatuh tempo " + dateID(inv.DueAt), IsClientVisible: true})
	})
	return inv, err
}

// settleRenewal extends the order. The new term follows the old one, unless
// the service was cut off: then the client did not have it in between, so the
// term starts now.
func (b *Billing) settleRenewal(ctx context.Context, tx *repository.Store, inv domain.Invoice, provider, reference string, months int) error {
	// The same lock as Renew takes.
	if _, err := tx.LockInvoice(ctx, *inv.RenewalOf); err != nil {
		return err
	}
	now := time.Now()
	first, err := tx.MarkInvoicePaid(ctx, inv.ID, provider, reference, now.UnixMilli())
	if err != nil || !first {
		return err
	}
	logEntry := func(level, message string, visible bool) error {
		return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: inv.DeploymentID, Action: domain.ActionHealthCheck, Level: level, Message: message, IsClientVisible: visible})
	}
	term, err := tx.OrderTerm(ctx, *inv.RenewalOf)
	if err != nil {
		return err
	}
	if term == nil {
		return logEntry(domain.LevelError, "payment for "+inv.InvoiceNumber+" arrived, but there is nothing left to renew; refund it", false)
	}
	start := time.UnixMilli(*term)
	earlier, err := tx.UnpaidRenewals(ctx, []int64{*inv.RenewalOf})
	if err != nil {
		return err
	}
	for _, r := range append(earlier, inv) {
		if r.PeriodStart != nil && *r.PeriodStart == *term && domain.NoticeAt(r.DueAt, now.UnixMilli()) == domain.NoticeCutOff {
			start = now
		}
	}
	end := addMonths(start.In(wib), months).UnixMilli()
	if err := tx.SetPeriod(ctx, inv.ID, start.UnixMilli(), end); err != nil {
		return err
	}
	if _, err := tx.ExtendOrder(ctx, *inv.RenewalOf, end); err != nil {
		return err
	}
	return logEntry(domain.LevelInfo, "Perpanjangan dibayar, berlaku sampai "+dateID(end), true)
}

func (b *Billing) sendNotices(ctx context.Context) error {
	open, err := b.Store.OpenRenewals(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, inv := range open {
		notice := domain.NoticeAt(inv.DueAt, repository.Now())
		if notice <= inv.Notice {
			continue
		}
		err := b.Store.InTx(ctx, func(tx *repository.Store) error {
			first, err := tx.SetRenewalNotice(ctx, inv.ID, inv.Notice, notice)
			if err != nil || !first || b.Mailer == nil {
				return err
			}
			covered, err := tx.DeploymentsByInvoice(ctx, *inv.RenewalOf)
			if err != nil {
				return err
			}
			return b.Mailer.Queue(ctx, tx, renewalMail(inv, notice, len(covered) == 0, b.WebURL))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("remind about %s: %w", inv.InvoiceNumber, err))
		}
	}
	return errors.Join(errs...)
}

// renewalMail writes the reminder. databaseOnly is an add-on that becomes
// read-only instead of being suspended.
func renewalMail(inv repository.InvoiceRow, notice domain.RenewalNotice, databaseOnly bool, webURL string) Mail {
	end := inv.DueAt + domain.RenewalGrace.Milliseconds()
	consequence := "layanan ditangguhkan"
	if databaseOnly {
		consequence = "database hanya bisa dibaca"
	}
	m := Mail{Key: fmt.Sprintf("renewal-%d-%d", inv.ID, notice), To: inv.UserEmail, Name: inv.UserName,
		Button: "Bayar perpanjangan", URL: webURL + "/dashboard/billing?invoice=" + inv.InvoiceNumber}
	what := inv.Description + " untuk " + inv.SiteName
	switch notice {
	case domain.NoticeOverdue:
		m.Subject = "Perpanjangan " + inv.SiteName + " sudah jatuh tempo"
		m.Heading = "Tagihan perpanjangan sudah jatuh tempo"
		m.Lines = []string{"Layanan Anda masih berjalan. Kalau belum dibayar sampai " + dateID(end) + ", " + consequence + "."}
	case domain.NoticeCutOff:
		m.Subject = inv.SiteName + " ditangguhkan"
		m.Heading = "Layanan Anda ditangguhkan"
		m.Lines = []string{"Perpanjangan belum kami terima, jadi layanan ini tidak bisa dibuka untuk sementara. Data Anda tetap tersimpan, dan layanan aktif lagi otomatis setelah tagihan dibayar."}
		if databaseOnly {
			m.Subject = "Database " + inv.SiteName + " hanya bisa dibaca"
			m.Heading = "Database Anda hanya bisa dibaca"
			m.Lines = []string{"Perpanjangan database belum kami terima, jadi datanya tidak bisa ditambah atau diubah. Data Anda tetap tersimpan, dan database bisa ditulis lagi otomatis setelah tagihan dibayar."}
		}
	default:
		m.Subject = "Perpanjang " + inv.SiteName + " sebelum " + dateID(inv.DueAt)
		m.Heading = "Saatnya memperpanjang layanan"
		m.Lines = []string{"Bayar sebelum " + dateID(inv.DueAt) + " supaya layanan tetap berjalan."}
	}
	m.Lines = append([]string{what + ", " + rupiah(inv.AmountIDR) + ". Nomor tagihan " + inv.InvoiceNumber + "."}, m.Lines...)
	return m
}

type renewalAttempt struct {
	deploymentID int64
	action       string
}

// try starts an action unless the same one was started a short while ago.
func (b *Billing) try(ids []int64, action string) {
	for _, id := range ids {
		key := renewalAttempt{id, action}
		if last, tried := b.attempts.Load(key); tried && time.Since(last.(time.Time)) < retryAfter {
			continue
		}
		b.start(id, action)
	}
}

func (b *Billing) start(id int64, action string) {
	// A full queue is no attempt: the next run tries again.
	if b.Deployments.enqueue(job{id: id, action: action, unpaid: true}) == nil {
		b.attempts.Store(renewalAttempt{id, action}, time.Now())
	}
}

func (b *Billing) suspendUnpaid(ctx context.Context) error {
	ids, err := b.Store.UnpaidDeployments(ctx)
	b.try(ids, domain.ActionSuspend)
	return err
}

func (b *Billing) retryRenewed(ctx context.Context) error {
	ids, err := b.Store.RenewedDeployments(ctx)
	b.try(ids, domain.ActionUnsuspend)
	return err
}

// resumeRenewed brings services back right after a payment. If that fails,
// retryRenewed goes on.
func (b *Billing) resumeRenewed(ctx context.Context) {
	ids, err := b.Store.RenewedDeployments(ctx)
	if err != nil {
		slog.Error("cannot look up renewed services", "error", err)
	}
	for _, id := range ids {
		b.start(id, domain.ActionUnsuspend)
	}
}

func termMonths(cycle string) int {
	if cycle == domain.CycleYearly {
		return 12
	}
	return 1
}

func shorten(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}
	return s
}

var monthNames = [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

// dateID writes a date for clients, such as 5 Januari 2027.
func dateID(ms int64) string {
	t := time.UnixMilli(ms).In(wib)
	return fmt.Sprintf("%d %s %d", t.Day(), monthNames[t.Month()-1], t.Year())
}

// rupiah turns 150000 into "Rp150.000".
func rupiah(n int64) string {
	digits := fmt.Sprint(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "." + digits[i:]
	}
	return "Rp" + digits
}
