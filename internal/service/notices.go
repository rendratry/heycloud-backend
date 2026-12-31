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
	switch {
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
