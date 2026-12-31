package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// retryAfter keeps an unreachable node from filling the log of its services.
const retryAfter = time.Hour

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
// the current one. The price is that of the order without its voucher and with
// its upgrades, so a later change to a package does not change what a client
// pays.
func (b *Billing) Renew(ctx context.Context, orderID int64) (inv domain.Invoice, err error) {
	err = b.Store.InTx(ctx, func(tx *repository.Store) error {
		inv, err = b.renewIn(ctx, tx, orderID, nil)
		return err
	})
	return inv, err
}

// renewIn is Renew inside a transaction. replaces is the renewal that was
// cancelled for this one, whose due date stays.
func (b *Billing) renewIn(ctx context.Context, tx *repository.Store, orderID int64, replaces *domain.Invoice) (domain.Invoice, error) {
	var inv domain.Invoice
	err := func() error {
		order, err := tx.LockInvoice(ctx, orderID)
		if err != nil {
			return orNotFound(err, "invoice")
		}
		term, err := tx.OrderTerm(ctx, orderID)
		if err != nil {
			return err
		}
		if term == nil || order.RenewalOf != nil || order.UpgradeOf != nil {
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
		items, err := tx.RenewalItems(ctx, orderID)
		if err != nil {
			return err
		}
		name, nameEN, price := Recurring(items[orderID])
		end := addMonths(time.UnixMilli(*term).In(wib), termMonths(order.BillingCycle)).UnixMilli()
		inv = domain.Invoice{UserID: order.UserID, DeploymentID: order.DeploymentID, RenewalOf: &order.ID, BillingCycle: order.BillingCycle,
			Description: shorten("Perpanjangan "+name, 255), DescriptionEN: shorten("Renewal of "+nameEN, 255), SubtotalIDR: price, AmountIDR: price,
			PeriodStart: term, PeriodEnd: &end, Status: domain.InvoiceUnpaid,
			DueAt: max(*term, now.Add(domain.RenewalMinNotice).UnixMilli())}
		if inv.DiscountIDR = min(order.CreditIDR, price-domain.MinPaymentIDR); inv.DiscountIDR > 0 {
			inv.AmountIDR -= inv.DiscountIDR
		} else {
			inv.DiscountIDR = 0
		}
		if replaces != nil {
			inv.DueAt = replaces.DueAt
		}
		if cutOff {
			// The service is suspended already, so there is nothing to warn about.
			inv.Notice = domain.NoticeCutOff
		}
		if err := b.saveInvoice(ctx, tx, &inv); err != nil {
			return err
		}
		if err := b.dropUpgrades(ctx, tx, order); err != nil {
			return err
		}
		return tx.AddLog(ctx, &domain.DeploymentLog{DeploymentID: order.DeploymentID, Action: domain.ActionHealthCheck, Level: domain.LevelInfo,
			Message: "Tagihan perpanjangan " + inv.InvoiceNumber + " terbit, jatuh tempo " + format.Date(inv.DueAt), IsClientVisible: true})
	}()
	return inv, err
}

// settleRenewal extends the order. The new term follows the old one, unless
// the service was cut off: then the client did not have it in between, so the
// term starts now.
func (b *Billing) settleRenewal(ctx context.Context, tx *repository.Store, inv domain.Invoice, provider, reference string, months int) error {
	// The same lock as Renew takes.
	order, err := tx.LockInvoice(ctx, *inv.RenewalOf)
	if err != nil {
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
		inv.PeriodStart, inv.PeriodEnd = nil, nil
		if err := b.Mail.paymentReceived(ctx, tx, inv, provider, now, true); err != nil {
			return err
		}
		return logEntry(domain.LevelError, "payment for "+inv.InvoiceNumber+" arrived, but there is nothing left to renew; refund it", false)
	}
	start := time.UnixMilli(*term)
	earlier, err := tx.UnpaidRenewals(ctx, []int64{*inv.RenewalOf})
	if err != nil {
		return err
	}
	for _, r := range earlier {
		// A replaced invoice was paid, so the one for the same term is settled too.
		if r.Status == domain.InvoiceUnpaid && r.PeriodStart != nil && *r.PeriodStart == *term {
			if _, err := tx.CloseInvoice(ctx, r.ID, domain.InvoiceCancelled); err != nil {
				return err
			}
		}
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
	if err := b.dropUpgrades(ctx, tx, order); err != nil {
		return err
	}
	if err := tx.AddCredit(ctx, order.ID, -inv.DiscountIDR); err != nil {
		return err
	}
	if err := endAddons(ctx, tx, order.ID, inv, *term); err != nil {
		return err
	}
	inv.PeriodStart, inv.PeriodEnd = new(start.UnixMilli()), &end
	if err := b.Mail.paymentReceived(ctx, tx, inv, provider, now, false); err != nil {
		return err
	}
	return logEntry(domain.LevelInfo, "Perpanjangan dibayar, berlaku sampai "+format.Date(end), true)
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
			if err != nil || !first {
				return err
			}
			covered, err := tx.DeploymentsByInvoice(ctx, *inv.RenewalOf)
			if err != nil {
				return err
			}
			return b.Mail.renewalDue(ctx, tx, inv, notice, len(covered) == 0)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("remind about %s: %w", inv.InvoiceNumber, err))
		}
	}
	return errors.Join(errs...)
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
	b.Deployments.recheckDatabases()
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
