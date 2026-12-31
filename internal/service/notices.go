package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
	"github.com/rendratry/heycloud-backend/internal/mail"
	"github.com/rendratry/heycloud-backend/internal/repository"
)

// The emails that clients get. Each is queued in the transaction it reports.

func invoicePath(inv domain.Invoice) string { return "/dashboard/billing?invoice=" + inv.InvoiceNumber }

// orderPlaced asks for the payment. An order that a voucher covers has none.
func (m *Mail) orderPlaced(ctx context.Context, tx *repository.Store, inv domain.Invoice) error {
	if !m.Enabled() || inv.Status != domain.InvoiceUnpaid {
		return nil
	}
	u, err := tx.UserByID(ctx, inv.UserID)
	if err != nil {
		return err
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("order-placed:%d", inv.ID),
		ValidFor: time.Until(time.UnixMilli(inv.DueAt)), Message: mail.Message{
			Subject: "Tagihan " + inv.InvoiceNumber + " menunggu pembayaran", Greeting: u.Name,
			Lines: []string{"Pesanan Anda sudah kami terima. Layanan mulai disiapkan otomatis begitu pembayaran masuk."},
			Facts: []mail.Fact{{Label: "Nomor tagihan", Value: inv.InvoiceNumber}, {Label: "Pesanan", Value: inv.Description},
				{Label: "Total", Value: format.Rupiah(inv.AmountIDR)}, {Label: "Bayar sebelum", Value: format.DateTime(inv.DueAt)}},
			Button: &mail.Button{Label: "Lihat dan bayar tagihan", URL: m.Link(invoicePath(inv))},
			Notes:  []string{"Pesanan yang tidak dibayar sampai batas waktu akan dibatalkan otomatis."},
		}})
}

// paymentReceived confirms a payment. One that came too late paid for an order
// that no longer exists, which staff has to solve.
func (m *Mail) paymentReceived(ctx context.Context, tx *repository.Store, inv domain.Invoice, provider string, at time.Time, tooLate bool) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, inv.UserID)
	if err != nil {
		return err
	}
	message := mail.Message{
		Subject: "Pembayaran " + inv.InvoiceNumber + " diterima", Greeting: u.Name,
		Lines: []string{"Terima kasih, pembayaran Anda sudah kami terima. Perkembangan layanan Anda bisa dilihat di dashboard."},
		Facts: []mail.Fact{{Label: "Nomor tagihan", Value: inv.InvoiceNumber}, {Label: "Pesanan", Value: inv.Description},
			{Label: "Jumlah dibayar", Value: format.Rupiah(inv.AmountIDR)}, {Label: "Diterima", Value: format.DateTime(at.UnixMilli())}},
		Button: &mail.Button{Label: "Lihat tagihan dan unduh PDF", URL: m.Link(invoicePath(inv))},
	}
	if inv.PeriodStart != nil && inv.PeriodEnd != nil {
		message.Facts = append(message.Facts, mail.Fact{Label: "Masa layanan", Value: format.Date(*inv.PeriodStart) + " sampai " + format.Date(*inv.PeriodEnd)})
	}
	switch {
	case inv.RenewalOf != nil && !tooLate:
		message.Lines = []string{"Terima kasih, pembayaran perpanjangan Anda sudah kami terima. Kalau layanannya sempat ditangguhkan, layanan aktif lagi otomatis dalam beberapa menit."}
	case provider == "voucher":
		message.Subject = "Pesanan " + inv.InvoiceNumber + " diterima"
		message.Lines = []string{"Pesanan Anda sudah kami terima. Voucher Anda menanggung seluruh biayanya, jadi tidak ada yang perlu dibayar."}
	case tooLate:
		message.Lines = []string{"Pembayaran Anda sudah kami terima, tetapi pesanannya sudah ditutup karena melewati batas waktu. Layanannya belum aktif.",
			"Hubungi kami lewat tiket bantuan, supaya kami bisa mengembalikan dana atau membuatkan pesanan baru."}
		message.Button = &mail.Button{Label: "Buat tiket bantuan", URL: m.Link("/dashboard/support/new")}
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("payment-received:%d", inv.ID), Message: message})
}

// renewalDue reminds of an unpaid renewal. databaseOnly is an add-on that
// becomes read-only instead of being suspended.
func (m *Mail) renewalDue(ctx context.Context, tx *repository.Store, inv repository.InvoiceRow, notice domain.RenewalNotice, databaseOnly bool) error {
	end := format.Date(inv.DueAt + domain.RenewalGrace.Milliseconds())
	service, consequence := "Layanan Anda", "layanan ditangguhkan"
	if databaseOnly {
		service, consequence = "Database Anda", "database hanya bisa dibaca"
	}
	message := mail.Message{Greeting: inv.UserName,
		Facts: []mail.Fact{{Label: "Nomor tagihan", Value: inv.InvoiceNumber}, {Label: "Layanan", Value: inv.SiteName}, {Label: "Tagihan", Value: inv.Description},
			{Label: "Total", Value: format.Rupiah(inv.AmountIDR)}, {Label: "Jatuh tempo", Value: format.DateTime(inv.DueAt)}},
		Button: &mail.Button{Label: "Lihat dan bayar tagihan", URL: m.Link(invoicePath(inv.Invoice))},
	}
	switch notice {
	case domain.NoticeCutOff:
		message.Subject = "Layanan " + inv.SiteName + " ditangguhkan"
		message.Lines = []string{"Pembayaran perpanjangan belum kami terima, jadi layanan ini tidak bisa dibuka untuk sementara.",
			"Data Anda tetap tersimpan. Layanan aktif lagi otomatis setelah tagihannya dibayar."}
		if databaseOnly {
			message.Subject = "Database " + inv.SiteName + " hanya bisa dibaca"
			message.Lines = []string{"Pembayaran perpanjangan database belum kami terima, jadi datanya masih bisa dibaca, tetapi tidak bisa ditambah atau diubah.",
				"Data Anda tetap tersimpan. Database bisa ditulis lagi otomatis setelah tagihannya dibayar."}
		}
	case domain.NoticeOverdue:
		message.Subject = "Perpanjangan " + inv.SiteName + " lewat jatuh tempo"
		message.Lines = []string{service + " masih berjalan, tetapi tagihan perpanjangannya sudah jatuh tempo. Kalau belum dibayar sampai " + end + ", " + consequence + "."}
	default:
		message.Subject = "Perpanjang " + inv.SiteName + " sebelum " + format.Date(inv.DueAt)
		message.Lines = []string{"Masa aktif " + strings.ToLower(service[:1]) + service[1:] + " segera berakhir. Bayar tagihan perpanjangannya supaya tetap berjalan."}
		message.Notes = []string{"Kalau belum dibayar sampai " + end + ", " + consequence + ". Data Anda tidak dihapus."}
	}
	return m.Queue(ctx, tx, Email{To: inv.UserEmail, Key: fmt.Sprintf("renewal:%d:%d", inv.ID, notice), Message: message})
}

func (m *Mail) ticketAnswered(ctx context.Context, tx *repository.Store, t domain.Ticket, answer domain.TicketMessage) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, t.UserID)
	if err != nil {
		return err
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{
		Subject: "Balasan tiket: " + t.Subject, Greeting: u.Name,
		Lines:  []string{"Tim Hey Cloud membalas tiket bantuan Anda:"},
		Quote:  answer.Body,
		Button: &mail.Button{Label: "Buka tiket", URL: m.Link(fmt.Sprintf("/dashboard/support/%d", t.ID))},
		Notes:  []string{"Balas lewat tiketnya, bukan ke email ini, supaya pesan Anda sampai ke tim kami."},
	}})
}

// The token is in the fragment, which browsers do not send to servers.
func (m *Mail) passwordReset(ctx context.Context, tx *repository.Store, u domain.User, token, key string) error {
	return m.Queue(ctx, tx, Email{To: u.Email, Key: key, ValidFor: resetTTL, Message: mail.Message{
		Subject: "Atur ulang kata sandi Hey Cloud", Greeting: u.Name,
		Lines:  []string{"Kami menerima permintaan untuk mengatur ulang kata sandi akun Anda. Pilih kata sandi baru lewat tombol di bawah."},
		Button: &mail.Button{Label: "Pilih kata sandi baru", URL: m.Link("/reset-password#token=" + token)},
		Notes:  []string{"Tautan ini berlaku 1 jam dan hanya bisa dipakai sekali.", "Tidak merasa memintanya? Abaikan email ini. Kata sandi Anda tidak berubah."},
	}})
}

func (m *Mail) passwordChanged(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{
		Subject: "Kata sandi Hey Cloud Anda sudah diganti", Greeting: u.Name,
		Lines:  []string{"Kata sandi akun Anda diganti pada " + format.DateTime(at.UnixMilli()) + ". Semua perangkat yang sebelumnya masuk sudah dikeluarkan."},
		Notes:  []string{"Bukan Anda yang menggantinya? Segera atur ulang kata sandi Anda dan amankan akun email Anda."},
		Button: &mail.Button{Label: "Atur ulang kata sandi", URL: m.Link("/forgot-password")},
	}})
}

func (m *Mail) twoStepEnabled(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{
		Subject: "Login dua langkah akun Anda sudah aktif", Greeting: u.Name,
		Lines: []string{"Aplikasi authenticator dihubungkan ke akun Anda pada " + format.DateTime(at.UnixMilli()) + ". Mulai sekarang, setiap kali masuk Anda perlu kode dari aplikasi itu.",
			"Simpan kode pemulihan Anda di tempat yang aman, terpisah dari ponsel."},
		Notes: []string{"Bukan Anda yang melakukannya? Segera ganti kata sandi Anda dan hubungi kami."},
	}})
}

// twoStepLocked is sent at most once a day, however often it happens.
func (m *Mail) twoStepLocked(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("two-step-locked:%d:%s", u.ID, at.UTC().Format(time.DateOnly)), Message: mail.Message{
		Subject: "Kode login salah berkali-kali di akun Anda", Greeting: u.Name,
		Lines:  []string{"Pada " + format.DateTime(at.UnixMilli()) + " kode login akun Anda salah 5 kali berturut-turut. Kode baru bisa dicoba lagi setelah 15 menit."},
		Notes:  []string{"Bukan Anda? Berarti orang lain bisa melewati langkah pertama login Anda. Segera ganti kata sandinya."},
		Button: &mail.Button{Label: "Ganti kata sandi", URL: m.Link("/forgot-password")},
	}})
}

func (m *Mail) twoStepRemoved(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	message := mail.Message{
		Subject: "Login dua langkah akun Anda dimatikan", Greeting: u.Name,
		Lines:  []string{"Login dua langkah akun Anda dimatikan pada " + format.DateTime(at.UnixMilli()) + ". Masuk ke akun ini sekarang tidak memerlukan kode lagi."},
		Notes:  []string{"Bukan Anda yang melakukannya? Segera ganti kata sandi Anda dan hubungi kami."},
		Button: &mail.Button{Label: "Masuk", URL: m.Link("/login")},
	}
	if u.Role != domain.RoleClient {
		message.Subject = "Login dua langkah akun Anda diatur ulang"
		message.Lines = []string{"Login dua langkah akun admin Anda diatur ulang pada " + format.DateTime(at.UnixMilli()) + ". Masuk dengan kata sandi Anda, lalu hubungkan aplikasi authenticator lagi."}
		message.Notes = []string{"Tidak memintanya? Segera hubungi superadmin."}
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Message: message})
}

// The token is in the fragment, as in passwordReset.
func (m *Mail) twoStepUnlock(ctx context.Context, tx *repository.Store, u domain.User, token, key string) error {
	return m.Queue(ctx, tx, Email{To: u.Email, Key: key, ValidFor: unlockTTL, Message: mail.Message{
		Subject: "Matikan login dua langkah Hey Cloud", Greeting: u.Name,
		Lines: []string{"Tim kami mengirim tautan ini karena ada permintaan bantuan: ponsel dan kode pemulihan akun Anda hilang.",
			"Tombol di bawah mematikan login dua langkah. Setelah itu Anda bisa masuk seperti biasa dan mengaktifkannya lagi dengan ponsel baru."},
		Button: &mail.Button{Label: "Matikan login dua langkah", URL: m.Link("/two-step/unlock#token=" + token)},
		Notes:  []string{"Tautan ini berlaku 24 jam dan hanya bisa dipakai sekali.", "Tidak meminta bantuan ini? Jangan buka tautannya. Ganti kata sandi Anda dan beri tahu kami."},
	}})
}
