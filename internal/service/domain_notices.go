package service

import (
	"context"
	"fmt"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

const domainsPath = "/dashboard/domains"

// domainRegistered also asks for the confirmation that the registry wants.
func (m *Mail) domainRegistered(ctx context.Context, tx *repository.Store, d domain.SoldDomain) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("domain-registered:%d", d.ID), Message: mail.Message{Language: l, Greeting: u.Name,
		Subject: l.Pick("Domain "+d.Name+" sudah terdaftar", "Domain "+d.Name+" is registered"),
		Lines: []string{l.Pick("Domain ini terdaftar atas nama "+d.Contact.Name+". Kami menghubungkannya ke layanan Anda secara otomatis, biasanya selesai dalam beberapa jam.", "This domain is registered to "+d.Contact.Name+". We connect it to your service automatically, which usually takes a few hours."),
			l.Pick("Penting: registrar mengirim email verifikasi ke "+d.Contact.Email+". Klik tautan di dalamnya dalam 30 hari, karena domain yang tidak diverifikasi akan dinonaktifkan.", "Important: the registrar sends a verification email to "+d.Contact.Email+". Click the link in it within 30 days, because an unverified domain is suspended.")},
		Facts:  []mail.Fact{{Label: "Domain", Value: d.Name}, {Label: l.Pick("Berlaku sampai", "Valid until"), Value: l.Date(*d.ExpiresAt)}},
		Button: &mail.Button{Label: l.Pick("Lihat domain", "View domain"), URL: m.Link(domainsPath)},
	}})
}

// domainFailed is for a name that someone else took before it was registered.
func (m *Mail) domainFailed(ctx context.Context, tx *repository.Store, d domain.SoldDomain) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("domain-failed:%d", d.ID), Message: mail.Message{Language: l, Greeting: u.Name,
		Subject: l.Pick("Domain "+d.Name+" tidak bisa didaftarkan", "Domain "+d.Name+" could not be registered"),
		Lines: []string{l.Pick("Maaf, orang lain sudah mendaftarkan domain ini sebelum pembayaran Anda kami proses. Layanan Anda tetap berjalan di alamat gratisnya.", "Sorry, someone else registered this domain before we processed your payment. Your service keeps running at its free address."),
			l.Pick("Balas lewat tiket bantuan: kami kembalikan dananya atau daftarkan nama lain.", "Open a support ticket, and we refund you or register another name.")},
		Button: &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")},
	}})
}

// domainTrouble tells the superadmins. lost means that the client is owed
// money, otherwise the next attempts go on.
func (m *Mail) domainTrouble(ctx context.Context, tx *repository.Store, d domain.SoldDomain, reason string, lost bool) error {
	if !m.Enabled() {
		return nil
	}
	to, err := tx.SuperadminEmails(ctx)
	if err != nil {
		return err
	}
	line := "Kami terus mencoba. Periksa saldo deposit di registrar dan alamat IP yang diizinkan untuk API."
	if lost {
		line = "Nama ini sudah dimiliki orang lain. Kembalikan dana klien, atau sepakati nama lain."
	}
	for _, address := range to {
		err := m.Queue(ctx, tx, Email{To: address, Key: fmt.Sprintf("domain-trouble:%d:%t:%d:%s", d.ID, lost, d.UpdatedAt, address), Message: mail.Message{
			Subject: "Domain " + d.Name + " perlu diperiksa",
			Lines:   []string{"Registrar belum memproses domain yang sudah dibayar klien.", line},
			Facts:   []mail.Fact{{Label: "Domain", Value: d.Name}, {Label: "Alasan", Value: reason}},
			Button:  &mail.Button{Label: "Buka domain", URL: m.Link("/admin/domains")},
		}})
		if err != nil {
			return err
		}
	}
	return nil
}

// domainRenewalDue sends one email per stage: when the invoice is there, a week
// and a day before the end, and when the domain has ended.
func (m *Mail) domainRenewalDue(ctx context.Context, tx *repository.Store, d repository.UnpaidDomain) error {
	if !m.Enabled() {
		return nil
	}
	left := time.Until(time.UnixMilli(*d.ExpiresAt))
	stage := "month"
	switch {
	case left <= 0:
		stage = "ended"
	case left <= 24*time.Hour:
		stage = "day"
	case left <= 7*24*time.Hour:
		stage = "week"
	}
	key := fmt.Sprintf("domain-renewal:%d:%s", d.RenewalID, stage)
	if used, err := tx.EmailKeyUsed(ctx, key); err != nil || used || stage != "ended" && !d.IsOpen {
		return err
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	// The last two are about losing the domain, so they always go out.
	if !u.EmailReminders && (stage == "month" || stage == "week") {
		return nil
	}
	l := format.Language(u.Language)
	until := l.Date(*d.ExpiresAt)
	message := mail.Message{Language: l, Greeting: u.Name,
		Subject: l.Pick("Perpanjang domain "+d.Name+" sebelum "+until, "Renew domain "+d.Name+" before "+until),
		Lines: []string{l.Pick("Domain Anda berakhir pada "+until+". Bayar perpanjangannya supaya alamat ini tetap milik Anda.", "Your domain ends on "+until+". Pay the renewal to keep this address."),
			l.Pick("Domain yang berakhir berhenti membuka website Anda, dan setelah masa tenggang bisa dibeli orang lain.", "An ended domain no longer opens your website, and after a grace period anyone can buy it.")},
		Facts:  []mail.Fact{{Label: "Domain", Value: d.Name}, {Label: l.Pick("Nomor tagihan", "Invoice number"), Value: d.InvoiceNumber}, {Label: "Total", Value: l.Rupiah(d.AmountIDR)}},
		Button: &mail.Button{Label: l.Pick("Lihat dan bayar tagihan", "View and pay invoice"), URL: m.Link("/dashboard/billing?invoice=" + d.InvoiceNumber)},
	}
	if stage == "ended" {
		message.Subject = l.Pick("Domain "+d.Name+" sudah berakhir", "Domain "+d.Name+" has ended")
		message.Lines = []string{l.Pick("Masa berlaku domain ini habis pada "+until+" dan perpanjangannya belum dibayar. Website Anda tetap bisa dibuka lewat alamat gratisnya.", "This domain ended on "+until+" and its renewal was not paid. Your website still opens at its free address."),
			l.Pick("Kalau masih ingin memakai domain ini, segera hubungi kami. Domain biasanya masih bisa diselamatkan beberapa hari, kadang dengan biaya tambahan.", "If you still want this domain, contact us soon. It can usually be saved for some days, sometimes at an extra cost.")}
		message.Button = &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")}
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: key, Message: message})
}
