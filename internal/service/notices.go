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

// addonsOnly tells the purchase of an add-on from an upgrade.
func addonsOnly(ctx context.Context, tx *repository.Store, inv domain.Invoice) (bool, error) {
	if inv.UpgradeOf == nil {
		return false, nil
	}
	items, err := tx.OrderItems(ctx, inv.ID)
	return len(items[inv.ID]) > 0 && items[inv.ID][0].IsAddon(), err
}

// orderPlaced asks for the payment. An order that a voucher covers has none.
func (m *Mail) orderPlaced(ctx context.Context, tx *repository.Store, inv domain.Invoice) error {
	if !m.Enabled() || inv.Status != domain.InvoiceUnpaid {
		return nil
	}
	u, err := tx.UserByID(ctx, inv.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	line, note := l.Pick("Pesanan Anda sudah kami terima. Layanan mulai disiapkan otomatis begitu pembayaran masuk.", "We have received your order. Setup starts automatically as soon as your payment arrives."),
		l.Pick("Pesanan yang tidak dibayar sampai batas waktu akan dibatalkan otomatis.", "Orders that are not paid in time are cancelled automatically.")
	extra, err := addonsOnly(ctx, tx, inv)
	if err != nil {
		return err
	}
	if extra {
		line = l.Pick("Tagihan tambahan Anda sudah siap. Tambahannya aktif otomatis begitu pembayaran masuk, tanpa layanan terputus.", "The invoice for your add-on is ready. The add-on is active as soon as your payment arrives, without interrupting the service.")
		note = l.Pick("Kalau tidak dibayar sampai batas waktu, tagihan ini dibatalkan otomatis dan layanan Anda tetap berjalan seperti sekarang.", "If it is not paid in time, this invoice is cancelled automatically and your service keeps running as it is.")
	} else if inv.UpgradeOf != nil {
		line = l.Pick("Tagihan upgrade Anda sudah siap. Paket baru dipasang otomatis begitu pembayaran masuk.", "Your upgrade invoice is ready. The new package is applied automatically as soon as your payment arrives.")
		note = l.Pick("Kalau tidak dibayar sampai batas waktu, upgrade dibatalkan otomatis dan layanan Anda tetap berjalan dengan paket sekarang.", "If it is not paid in time, the upgrade is cancelled automatically and your service keeps running on its current package.")
	}
	if inv.DomainID != nil {
		line = l.Pick("Tagihan domain Anda sudah siap. Domain didaftarkan otomatis begitu pembayaran masuk.", "The invoice for your domain is ready. The domain is registered automatically as soon as your payment arrives.")
		note = l.Pick("Selama belum dibayar, orang lain masih bisa mendaftarkan domain ini lebih dulu.", "Until it is paid, someone else can still register this domain first.")
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("order-placed:%d", inv.ID),
		ValidFor: time.Until(time.UnixMilli(inv.DueAt)), Message: mail.Message{Language: l,
			Subject: l.Pick("Tagihan "+inv.InvoiceNumber+" menunggu pembayaran", "Invoice "+inv.InvoiceNumber+" is waiting for payment"), Greeting: u.Name,
			Lines: []string{line},
			Facts: []mail.Fact{{Label: l.Pick("Nomor tagihan", "Invoice number"), Value: inv.InvoiceNumber}, {Label: l.Pick("Pesanan", "Order"), Value: l.Pick(inv.Description, inv.DescriptionEN)},
				{Label: "Total", Value: l.Rupiah(inv.AmountIDR)}, {Label: l.Pick("Bayar sebelum", "Pay before"), Value: l.DateTime(inv.DueAt)}},
			Button: &mail.Button{Label: l.Pick("Lihat dan bayar tagihan", "View and pay invoice"), URL: m.Link(invoicePath(inv))},
			Notes:  []string{note},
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
	l := format.Language(u.Language)
	message := mail.Message{Language: l,
		Subject: l.Pick("Pembayaran "+inv.InvoiceNumber+" diterima", "Payment received for "+inv.InvoiceNumber), Greeting: u.Name,
		Lines: []string{l.Pick("Terima kasih, pembayaran Anda sudah kami terima. Perkembangan layanan Anda bisa dilihat di dashboard.", "Thank you, we have received your payment. You can follow the progress of your service in the dashboard.")},
		Facts: []mail.Fact{{Label: l.Pick("Nomor tagihan", "Invoice number"), Value: inv.InvoiceNumber}, {Label: l.Pick("Pesanan", "Order"), Value: l.Pick(inv.Description, inv.DescriptionEN)},
			{Label: l.Pick("Jumlah dibayar", "Amount paid"), Value: l.Rupiah(inv.AmountIDR)}, {Label: l.Pick("Diterima", "Received"), Value: l.DateTime(at.UnixMilli())}},
		Button: &mail.Button{Label: l.Pick("Lihat tagihan dan unduh PDF", "View invoice and download PDF"), URL: m.Link(invoicePath(inv))},
	}
	if inv.PeriodStart != nil && inv.PeriodEnd != nil {
		message.Facts = append(message.Facts, mail.Fact{Label: l.Pick("Masa layanan", "Term"), Value: l.Date(*inv.PeriodStart) + l.Pick(" sampai ", " to ") + l.Date(*inv.PeriodEnd)})
	}
	extra, err := addonsOnly(ctx, tx, inv)
	if err != nil {
		return err
	}
	switch {
	case inv.DomainID != nil && !tooLate:
		message.Lines = []string{l.Pick("Terima kasih, pembayaran domain Anda sudah kami terima. Domain diproses otomatis dalam beberapa menit.", "Thank you, we have received your payment for the domain. It is processed automatically within a few minutes.")}
	case inv.DomainID != nil:
		message.Lines = []string{l.Pick("Pembayaran Anda sudah kami terima, tetapi tagihan domain ini sudah ditutup karena melewati batas waktu.", "We have received your payment, but this domain invoice was already closed because it was past due."),
			l.Pick("Hubungi kami lewat tiket bantuan, supaya kami bisa mengembalikan dana Anda.", "Please open a support ticket, so that we can refund you.")}
		message.Button = &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")}
	case extra && !tooLate:
		message.Lines = []string{l.Pick("Terima kasih, pembayaran Anda sudah kami terima. Tambahannya aktif dalam beberapa menit, tanpa layanan terputus.", "Thank you, we have received your payment. The add-on is active within a few minutes, without interrupting the service.")}
	case extra:
		message.Lines = []string{l.Pick("Pembayaran Anda sudah kami terima, tetapi tambahan ini sudah tidak berlaku karena masa aktif layanannya berubah. Layanan Anda tetap berjalan seperti sekarang.", "We have received your payment, but this add-on is no longer valid because the term of the service changed. Your service keeps running as it is."),
			l.Pick("Hubungi kami lewat tiket bantuan, supaya kami bisa mengembalikan dana Anda.", "Please open a support ticket, so that we can refund you.")}
		message.Button = &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")}
	case inv.UpgradeOf != nil && !tooLate:
		message.Lines = []string{l.Pick("Terima kasih, pembayaran upgrade Anda sudah kami terima. Paket baru sedang dipasang, dan layanan bisa terputus sebentar.", "Thank you, we have received your upgrade payment. The new package is being applied, and the service may be interrupted briefly.")}
	case inv.UpgradeOf != nil:
		message.Lines = []string{l.Pick("Pembayaran Anda sudah kami terima, tetapi upgrade ini sudah tidak berlaku karena paket atau masa aktif layanannya berubah. Layanan Anda tetap berjalan dengan paket sekarang.", "We have received your payment, but this upgrade is no longer valid because the package or term of the service changed. Your service keeps running on its current package."),
			l.Pick("Hubungi kami lewat tiket bantuan, supaya kami bisa mengembalikan dana Anda.", "Please open a support ticket, so that we can refund you.")}
		message.Button = &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")}
	case inv.RenewalOf != nil && !tooLate:
		message.Lines = []string{l.Pick("Terima kasih, pembayaran perpanjangan Anda sudah kami terima. Kalau layanannya sempat ditangguhkan, layanan aktif lagi otomatis dalam beberapa menit.", "Thank you, we have received your renewal payment. If the service was suspended, it comes back automatically within a few minutes.")}
	case provider == "voucher":
		message.Subject = l.Pick("Pesanan "+inv.InvoiceNumber+" diterima", "Order "+inv.InvoiceNumber+" received")
		message.Lines = []string{l.Pick("Pesanan Anda sudah kami terima. Voucher Anda menanggung seluruh biayanya, jadi tidak ada yang perlu dibayar.", "We have received your order. Your voucher covers the full price, so there is nothing to pay.")}
	case tooLate:
		message.Lines = []string{l.Pick("Pembayaran Anda sudah kami terima, tetapi pesanannya sudah ditutup karena melewati batas waktu. Layanannya belum aktif.", "We have received your payment, but the order was already closed because it was past due. The service is not active."),
			l.Pick("Hubungi kami lewat tiket bantuan, supaya kami bisa mengembalikan dana atau membuatkan pesanan baru.", "Please open a support ticket, so that we can refund you or create a new order.")}
		message.Button = &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")}
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("payment-received:%d", inv.ID), Message: message})
}

// renewalDue reminds of an unpaid renewal. databaseOnly is an add-on that
// becomes read-only instead of being suspended.
func (m *Mail) renewalDue(ctx context.Context, tx *repository.Store, inv repository.InvoiceRow, notice domain.RenewalNotice, databaseOnly bool) error {
	l := format.Language(inv.UserLanguage)
	end := l.Date(inv.DueAt + domain.RenewalGrace.Milliseconds())
	service, consequence := l.Pick("Layanan Anda", "Your service"), l.Pick("layanan ditangguhkan", "the service will be suspended")
	if databaseOnly {
		service, consequence = l.Pick("Database Anda", "Your database"), l.Pick("database hanya bisa dibaca", "the database will become read-only")
	}
	message := mail.Message{Language: l, Greeting: inv.UserName,
		Facts: []mail.Fact{{Label: l.Pick("Nomor tagihan", "Invoice number"), Value: inv.InvoiceNumber}, {Label: l.Pick("Layanan", "Service"), Value: inv.SiteName}, {Label: l.Pick("Tagihan", "Invoice"), Value: l.Pick(inv.Description, inv.DescriptionEN)},
			{Label: "Total", Value: l.Rupiah(inv.AmountIDR)}, {Label: l.Pick("Jatuh tempo", "Due"), Value: l.DateTime(inv.DueAt)}},
		Button: &mail.Button{Label: l.Pick("Lihat dan bayar tagihan", "View and pay invoice"), URL: m.Link(invoicePath(inv.Invoice))},
	}
	switch notice {
	case domain.NoticeCutOff:
		message.Subject = l.Pick("Layanan "+inv.SiteName+" ditangguhkan", inv.SiteName+" has been suspended")
		message.Lines = []string{l.Pick("Pembayaran perpanjangan belum kami terima, jadi layanan ini tidak bisa dibuka untuk sementara.", "We have not received your renewal payment, so this service is unavailable for now."),
			l.Pick("Data Anda tetap tersimpan. Layanan aktif lagi otomatis setelah tagihannya dibayar.", "Your data is kept. The service comes back automatically once the invoice is paid.")}
		if databaseOnly {
			message.Subject = l.Pick("Database "+inv.SiteName+" hanya bisa dibaca", "The database of "+inv.SiteName+" is read-only")
			message.Lines = []string{l.Pick("Pembayaran perpanjangan database belum kami terima, jadi datanya masih bisa dibaca, tetapi tidak bisa ditambah atau diubah.", "We have not received the renewal payment for the database, so its data can be read but not added to or changed."),
				l.Pick("Data Anda tetap tersimpan. Database bisa ditulis lagi otomatis setelah tagihannya dibayar.", "Your data is kept. The database becomes writable again automatically once the invoice is paid.")}
		}
	case domain.NoticeOverdue:
		message.Subject = l.Pick("Perpanjangan "+inv.SiteName+" jatuh tempo "+l.Date(inv.DueAt), "The renewal of "+inv.SiteName+" was due on "+l.Date(inv.DueAt))
		message.Lines = []string{l.Pick(service+" masih berjalan, tetapi tagihan perpanjangannya sudah jatuh tempo. Kalau belum dibayar sampai "+end+", "+consequence+".", service+" is still running, but its renewal invoice is overdue. If it is not paid by "+end+", "+consequence+".")}
	default:
		if u, err := tx.UserByID(ctx, inv.UserID); err != nil || !u.EmailReminders {
			return err
		}
		message.Subject = l.Pick("Perpanjang "+inv.SiteName+" sebelum "+l.Date(inv.DueAt), "Renew "+inv.SiteName+" before "+l.Date(inv.DueAt))
		message.Lines = []string{l.Pick("Masa aktif "+strings.ToLower(service[:1])+service[1:]+" segera berakhir. Bayar tagihan perpanjangannya supaya tetap berjalan.", "The term of "+strings.ToLower(service[:1])+service[1:]+" ends soon. Pay the renewal invoice to keep it running.")}
		message.Notes = []string{l.Pick("Kalau belum dibayar sampai "+end+", "+consequence+". Data Anda tidak dihapus.", "If it is not paid by "+end+", "+consequence+". Your data is not deleted.")}
	}
	return m.Queue(ctx, tx, Email{To: inv.UserEmail, Key: fmt.Sprintf("renewal:%d:%d", inv.ID, notice), Message: message})
}

func (m *Mail) suspendedForMining(ctx context.Context, tx *repository.Store, d domain.Deployment) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{Language: l,
		Subject: l.Pick("Layanan "+d.SiteName+" ditangguhkan", d.SiteName+" has been suspended"), Greeting: u.Name,
		Lines: []string{l.Pick("Kami menangguhkan layanan ini karena terdeteksi menambang kripto (mining). Menambang kripto dilarang di Hey Cloud, karena memperlambat layanan pelanggan lain di server yang sama.",
			"We have suspended this service because it was found mining cryptocurrency. Mining is not allowed on Hey Cloud, because it slows down other customers on the same server."),
			l.Pick("Data Anda tetap tersimpan. Aplikasi yang diretas juga bisa dipakai menambang tanpa sepengetahuan pemiliknya. Kalau itu yang terjadi, atau menurut Anda ini keliru, balas lewat tiket bantuan supaya kami periksa bersama.",
				"Your data is kept. A hacked app can also mine without its owner knowing. If that happened, or if you think this is a mistake, open a support ticket so that we can look into it together.")},
		Button: &mail.Button{Label: l.Pick("Buat tiket bantuan", "Open a support ticket"), URL: m.Link("/dashboard/support/new")},
		Notes: []string{l.Pick("Membayar tagihan tidak mengaktifkan layanan ini lagi. Tim kami yang mengaktifkannya setelah masalahnya selesai.",
			"Paying an invoice does not bring this service back. Our team does that once the problem is solved.")},
	}})
}

// serviceOnline is sent once per service, when it can be opened. hosts has the
// preferred address first.
func (m *Mail) serviceOnline(ctx context.Context, tx *repository.Store, d domain.Deployment, hosts []string) error {
	if !m.Enabled() || len(hosts) == 0 {
		return nil
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	page := fmt.Sprintf("/dashboard/services/%d", d.ID)
	message := mail.Message{Language: l, Greeting: u.Name,
		Subject: l.Pick(d.SiteName+" sudah online", d.SiteName+" is online"),
		Lines: []string{l.Pick("Layanan Anda sudah terpasang dan bisa dibuka siapa saja lewat alamat di bawah ini.", "Your service is deployed, and anyone can open it at the address below."),
			l.Pick("Di dashboard Anda bisa membagikannya lewat WhatsApp atau mengunduh kode QR untuk dicetak.", "In the dashboard you can share it on WhatsApp or download a QR code to print.")},
		Facts:  []mail.Fact{{Label: l.Pick("Alamat", "Address"), Value: "https://" + hosts[0]}},
		Button: &mail.Button{Label: l.Pick("Buka dan bagikan", "Open and share"), URL: m.Link(page)},
	}
	switch {
	case d.IsDatabase():
		message.Subject = l.Pick("Database "+d.SiteName+" siap dipakai", "Database "+d.SiteName+" is ready")
		message.Lines = []string{l.Pick("Database Anda sudah terpasang. Port, pengguna, dan password ada di dashboard.", "Your database is deployed. The port, user and password are in the dashboard.")}
		message.Facts[0].Value = hosts[0]
		message.Button.Label = l.Pick("Lihat data koneksi", "View connection details")
	case d.TemplateType == domain.TemplatePage && len(d.Content) == 0:
		message.Lines[1] = l.Pick("Halamannya baru berisi nama usaha Anda. Lengkapi isinya dulu sebelum dibagikan ke pelanggan.", "The page only shows your business name so far. Add your content before you share it with customers.")
		message.Button = &mail.Button{Label: l.Pick("Isi website", "Add content"), URL: m.Link(page + "/content")}
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("service-online:%d", d.ID), Message: message})
}

// offerEnding reminds a new client of a voucher that they did not use yet.
func (m *Mail) offerEnding(ctx context.Context, tx *repository.Store, u domain.User, voucherID int64, o WelcomeOffer) error {
	l := format.Language(u.Language)
	until := l.DateTime(o.ClaimUntil)
	subject, line := l.Pick("Voucher pengguna baru Anda segera berakhir", "Your voucher for new users ends soon"),
		l.Pick("Anda belum memakai voucher pengguna baru Anda. Voucher ini berlaku sampai "+until+".", "You have not used your voucher for new users yet. It is valid until "+until+".")
	if o.freeMonth() {
		subject = l.Pick("Bulan gratis Anda segera berakhir", "Your free month offer ends soon")
		line = l.Pick("Anda belum mengambil bulan pertama gratis di Hey Cloud. Pesan sebelum "+until+", dan bulan pertamanya tidak perlu dibayar.",
			"You have not claimed your free first month at Hey Cloud yet. Order before "+until+", and the first month costs nothing.")
	}
	lines := []string{line}
	if !o.EmailVerified {
		lines = append(lines, l.Pick("Sebelum memesan, konfirmasi dulu alamat email Anda di dashboard.", "Before you order, confirm your email address in the dashboard."))
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: offerEndingKey(voucherID, u.ID), ValidFor: time.Until(time.UnixMilli(o.ClaimUntil)), Message: mail.Message{Language: l,
		Subject: subject, Greeting: u.Name, Lines: lines,
		Button: &mail.Button{Label: l.Pick("Pilih layanan", "Choose a service"), URL: m.Link("/dashboard")},
		Notes: []string{l.Pick("Ini satu-satunya pengingat untuk voucher ini. Email pengingat bisa dimatikan di halaman pengaturan.",
			"This is the only reminder for this voucher. You can turn off reminder emails on the settings page.")},
	}})
}

// pushFailed is sent once per commit. The reason is in the log of the service.
func (m *Mail) pushFailed(ctx context.Context, tx *repository.Store, d domain.Deployment) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	state := l.Pick("Versi lama tetap berjalan, jadi pengunjung tidak terganggu.", "The old version keeps running, so visitors are not affected.")
	if d.Status != domain.StatusActive {
		state = l.Pick("Layanan ini belum berjalan dengan baik.", "This service is not running properly yet.")
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("push-failed:%d:%s", d.ID, *d.PushedCommit), Message: mail.Message{Language: l,
		Subject: l.Pick("Push terbaru untuk "+d.SiteName+" gagal dipasang", "Your latest push to "+d.SiteName+" could not be deployed"), Greeting: u.Name,
		Lines: []string{l.Pick("Kami mencoba memasang versi baru dari GitHub, tetapi belum berhasil. ", "We tried to deploy the new version from GitHub, but it did not work. ") + state,
			l.Pick("Penyebabnya ada di log layanan. Setelah diperbaiki, cukup push lagi.", "The log of the service shows the cause. Once it is fixed, simply push again.")},
		Facts:  []mail.Fact{{Label: "Commit", Value: fmt.Sprintf("%.7s", *d.PushedCommit)}, {Label: "Branch", Value: d.GitBranch}},
		Button: &mail.Button{Label: l.Pick("Lihat log", "View log"), URL: m.Link(fmt.Sprintf("/dashboard/services/%d", d.ID))},
	}})
}

func (m *Mail) ticketAnswered(ctx context.Context, tx *repository.Store, t domain.Ticket, answer domain.TicketMessage) error {
	if !m.Enabled() {
		return nil
	}
	u, err := tx.UserByID(ctx, t.UserID)
	if err != nil || !u.EmailTickets {
		return err
	}
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{Language: l,
		Subject: l.Pick("Balasan tiket: "+t.Subject, "Ticket reply: "+t.Subject), Greeting: u.Name,
		Lines:  []string{l.Pick("Tim Hey Cloud membalas tiket bantuan Anda:", "The Hey Cloud team replied to your support ticket:")},
		Quote:  answer.Body,
		Button: &mail.Button{Label: l.Pick("Buka tiket", "Open ticket"), URL: m.Link(fmt.Sprintf("/dashboard/support/%d", t.ID))},
		Notes:  []string{l.Pick("Balas lewat tiketnya, bukan ke email ini, supaya pesan Anda sampai ke tim kami.", "Please reply in the ticket, not to this email, so that your message reaches our team.")},
	}})
}

// The token is in the fragment, which browsers do not send to servers.
func (m *Mail) passwordReset(ctx context.Context, tx *repository.Store, u domain.User, token, key string) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Key: key, ValidFor: resetTTL, Message: mail.Message{Language: l,
		Subject: l.Pick("Atur ulang kata sandi Hey Cloud", "Reset your Hey Cloud password"), Greeting: u.Name,
		Lines:  []string{l.Pick("Kami menerima permintaan untuk mengatur ulang kata sandi akun Anda. Pilih kata sandi baru lewat tombol di bawah.", "We received a request to reset the password of your account. Choose a new password with the button below.")},
		Button: &mail.Button{Label: l.Pick("Pilih kata sandi baru", "Choose a new password"), URL: m.Link("/reset-password#token=" + token)},
		Notes:  []string{l.Pick("Tautan ini berlaku 1 jam dan hanya bisa dipakai sekali.", "This link is valid for 1 hour and works only once."), l.Pick("Tidak merasa memintanya? Abaikan email ini. Kata sandi Anda tidak berubah.", "Did you not ask for this? Ignore this email. Your password stays the same.")},
	}})
}

func (m *Mail) passwordChanged(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{Language: l,
		Subject: l.Pick("Kata sandi Hey Cloud Anda sudah diganti", "Your Hey Cloud password was changed"), Greeting: u.Name,
		Lines:  []string{l.Pick("Kata sandi akun Anda diganti pada "+l.DateTime(at.UnixMilli())+". Semua perangkat yang sebelumnya masuk sudah dikeluarkan.", "The password of your account was changed on "+l.DateTime(at.UnixMilli())+". All devices that were signed in have been signed out.")},
		Notes:  []string{l.Pick("Bukan Anda yang menggantinya? Segera atur ulang kata sandi Anda dan amankan akun email Anda.", "Was this not you? Reset your password right away and secure your email account.")},
		Button: &mail.Button{Label: l.Pick("Atur ulang kata sandi", "Reset password"), URL: m.Link("/forgot-password")},
	}})
}

func (m *Mail) twoStepEnabled(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{Language: l,
		Subject: l.Pick("Login dua langkah akun Anda sudah aktif", "Two-step login is now on for your account"), Greeting: u.Name,
		Lines: []string{l.Pick("Aplikasi authenticator dihubungkan ke akun Anda pada "+l.DateTime(at.UnixMilli())+". Mulai sekarang, setiap kali masuk Anda perlu kode dari aplikasi itu.",
			"An authenticator app was connected to your account on "+l.DateTime(at.UnixMilli())+". From now on you need a code from that app every time you sign in."),
			l.Pick("Simpan kode pemulihan Anda di tempat yang aman, terpisah dari ponsel.", "Keep your recovery codes in a safe place, away from your phone.")},
		Notes: []string{l.Pick("Bukan Anda yang melakukannya? Segera ganti kata sandi Anda dan hubungi kami.", "Was this not you? Change your password right away and contact us.")},
	}})
}

// twoStepLocked is sent at most once a day, however often it happens.
func (m *Mail) twoStepLocked(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("two-step-locked:%d:%s", u.ID, at.UTC().Format(time.DateOnly)), Message: mail.Message{Language: l,
		Subject: l.Pick("Kode login salah berkali-kali di akun Anda", "Repeated wrong login codes on your account"), Greeting: u.Name,
		Lines: []string{l.Pick("Pada "+l.DateTime(at.UnixMilli())+" kode login akun Anda salah 5 kali berturut-turut. Kode baru bisa dicoba lagi setelah 15 menit.",
			"On "+l.DateTime(at.UnixMilli())+" a wrong login code was entered 5 times in a row for your account. New codes can be tried after 15 minutes.")},
		Notes:  []string{l.Pick("Bukan Anda? Berarti orang lain bisa melewati langkah pertama login Anda. Segera ganti kata sandinya.", "Was this not you? Then someone else can get past the first step of your login. Change your password right away.")},
		Button: &mail.Button{Label: l.Pick("Ganti kata sandi", "Change password"), URL: m.Link("/forgot-password")},
	}})
}

func (m *Mail) twoStepRemoved(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	l := format.Language(u.Language)
	message := mail.Message{Language: l,
		Subject: l.Pick("Login dua langkah akun Anda dimatikan", "Two-step login was turned off for your account"), Greeting: u.Name,
		Lines: []string{l.Pick("Login dua langkah akun Anda dimatikan pada "+l.DateTime(at.UnixMilli())+". Masuk ke akun ini sekarang tidak memerlukan kode lagi.",
			"Two-step login of your account was turned off on "+l.DateTime(at.UnixMilli())+". Signing in no longer needs a code.")},
		Notes:  []string{l.Pick("Bukan Anda yang melakukannya? Segera ganti kata sandi Anda dan hubungi kami.", "Was this not you? Change your password right away and contact us.")},
		Button: &mail.Button{Label: l.Pick("Masuk", "Sign in"), URL: m.Link("/login")},
	}
	if u.Role != domain.RoleClient {
		message.Subject = l.Pick("Login dua langkah akun Anda diatur ulang", "Two-step login was reset on your account")
		message.Lines = []string{l.Pick("Login dua langkah akun admin Anda diatur ulang pada "+l.DateTime(at.UnixMilli())+". Masuk dengan kata sandi Anda, lalu hubungkan aplikasi authenticator lagi.",
			"Two-step login of your admin account was reset on "+l.DateTime(at.UnixMilli())+". Sign in with your password, then connect an authenticator app again.")}
		message.Notes = []string{l.Pick("Tidak memintanya? Segera hubungi superadmin.", "Did you not ask for this? Contact a superadmin right away.")}
	}
	return m.Queue(ctx, tx, Email{To: u.Email, Message: message})
}

// The token is in the fragment, as in passwordReset.
func (m *Mail) twoStepUnlock(ctx context.Context, tx *repository.Store, u domain.User, token, key string) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Key: key, ValidFor: unlockTTL, Message: mail.Message{Language: l,
		Subject: l.Pick("Matikan login dua langkah Hey Cloud", "Turn off Hey Cloud two-step login"), Greeting: u.Name,
		Lines: []string{l.Pick("Tim kami mengirim tautan ini karena ada permintaan bantuan: ponsel dan kode pemulihan akun Anda hilang.",
			"Our team sent this link because of a support request: the phone and recovery codes of your account are lost."),
			l.Pick("Tombol di bawah mematikan login dua langkah. Setelah itu Anda bisa masuk seperti biasa dan mengaktifkannya lagi dengan ponsel baru.",
				"The button below turns off two-step login. After that you can sign in as usual and turn it on again with a new phone.")},
		Button: &mail.Button{Label: l.Pick("Matikan login dua langkah", "Turn off two-step login"), URL: m.Link("/two-step/unlock#token=" + token)},
		Notes: []string{l.Pick("Tautan ini berlaku 24 jam dan hanya bisa dipakai sekali.", "This link is valid for 24 hours and works only once."),
			l.Pick("Tidak meminta bantuan ini? Jangan buka tautannya. Ganti kata sandi Anda dan beri tahu kami.", "Did you not ask for this? Do not open the link. Change your password and let us know.")},
	}})
}

// emailChange goes to the new address, to prove that it belongs to the client.
// The token is in the fragment, as in passwordReset.
func (m *Mail) emailChange(ctx context.Context, tx *repository.Store, u domain.User, to, token, key string) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: to, Key: key, ValidFor: resetTTL, Message: mail.Message{Language: l,
		Subject: l.Pick("Konfirmasi email baru Hey Cloud Anda", "Confirm your new Hey Cloud email address"), Greeting: u.Name,
		Lines: []string{l.Pick("Kami menerima permintaan untuk memakai alamat ini di akun Hey Cloud Anda. Tekan tombol di bawah untuk mengonfirmasinya.",
			"We received a request to use this address for your Hey Cloud account. Press the button below to confirm it.")},
		Button: &mail.Button{Label: l.Pick("Konfirmasi email", "Confirm email"), URL: m.Link("/confirm-email#token=" + token)},
		Notes: []string{l.Pick("Tautan ini berlaku 1 jam dan hanya bisa dipakai sekali.", "This link is valid for 1 hour and works only once."),
			l.Pick("Tidak merasa memintanya? Abaikan email ini.", "Did you not ask for this? Ignore this email.")},
	}})
}

// emailVerify goes to the address that the account already has.
func (m *Mail) emailVerify(ctx context.Context, tx *repository.Store, u domain.User, token, key string) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Key: key, ValidFor: emailVerifyTTL, Message: mail.Message{Language: l,
		Subject: l.Pick("Konfirmasi alamat email Anda", "Confirm your email address"), Greeting: u.Name,
		Lines: []string{l.Pick("Tekan tombol di bawah untuk mengonfirmasi bahwa alamat ini milik Anda. Setelah itu voucher pengguna baru bisa Anda pakai.",
			"Press the button below to confirm that this address is yours. After that you can use the voucher for new users.")},
		Button: &mail.Button{Label: l.Pick("Konfirmasi email", "Confirm email"), URL: m.Link("/verify-email#token=" + token)},
		Notes: []string{l.Pick("Tautan ini berlaku 24 jam.", "This link is valid for 24 hours."),
			l.Pick("Tidak merasa mendaftar di Hey Cloud? Abaikan email ini.", "Did you not sign up for Hey Cloud? Ignore this email.")},
	}})
}

// emailChanged goes to the old address, whose owner may not have asked for it.
func (m *Mail) emailChanged(ctx context.Context, tx *repository.Store, u domain.User, to string, at time.Time) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{Language: l,
		Subject: l.Pick("Email akun Hey Cloud Anda sudah diganti", "The email address of your Hey Cloud account was changed"), Greeting: u.Name,
		Lines: []string{l.Pick("Email akun Anda diganti menjadi "+to+" pada "+l.DateTime(at.UnixMilli())+". Pemberitahuan berikutnya kami kirim ke alamat itu.",
			"The email address of your account was changed to "+to+" on "+l.DateTime(at.UnixMilli())+". We send further messages to that address.")},
		Notes: []string{l.Pick("Bukan Anda yang menggantinya? Segera hubungi kami dari alamat email ini.", "Was this not you? Contact us right away from this email address.")},
	}})
}

func (m *Mail) accountDeleted(ctx context.Context, tx *repository.Store, u domain.User, at time.Time) error {
	l := format.Language(u.Language)
	return m.Queue(ctx, tx, Email{To: u.Email, Message: mail.Message{Language: l,
		Subject: l.Pick("Akun Hey Cloud Anda sudah dihapus", "Your Hey Cloud account was deleted"), Greeting: u.Name,
		Lines: []string{l.Pick("Akun Anda dihapus pada "+l.DateTime(at.UnixMilli())+", beserta foto, nomor WhatsApp, dan tiket bantuannya.",
			"Your account was deleted on "+l.DateTime(at.UnixMilli())+", along with its photo, WhatsApp number and support tickets."),
			l.Pick("Tagihan yang sudah dibayar tetap kami simpan karena diwajibkan oleh hukum.", "We keep the paid invoices because the law requires it.")},
		Notes: []string{l.Pick("Terima kasih sudah memakai Hey Cloud.", "Thank you for using Hey Cloud.")},
	}})
}

// domainOnOldServer asks for a new A record after a service moved. The old
// server forwards visitors meanwhile.
func (m *Mail) domainOnOldServer(ctx context.Context, tx *repository.Store, d domain.Deployment, moveID int64, address string) error {
	if !m.Enabled() || d.CustomDomain == nil {
		return nil
	}
	u, err := tx.UserByID(ctx, d.UserID)
	if err != nil {
		return err
	}
	l := format.Language(u.Language)
	name := *d.CustomDomain
	return m.Queue(ctx, tx, Email{To: u.Email, Key: fmt.Sprintf("move-domain:%d", moveID), Message: mail.Message{Language: l,
		Subject: l.Pick("Perbarui DNS domain "+name, "Update the DNS of "+name), Greeting: u.Name,
		Lines: []string{l.Pick("Kami memindahkan layanan ini ke server lain. Semua data ikut pindah dan website Anda tetap bisa dibuka.", "We moved this service to another server. All of its data moved along, and your website still opens."),
			l.Pick("Domain Anda masih mengarah ke server lama lewat A record. Ubah A record itu ke alamat IP di bawah, karena server lama tidak meneruskan pengunjung selamanya.", "Your domain still leads to the old server through an A record. Change that A record to the IP address below, because the old server will not forward visitors forever.")},
		Facts:  []mail.Fact{{Label: "Domain", Value: name}, {Label: l.Pick("Alamat IP baru", "New IP address"), Value: address}},
		Button: &mail.Button{Label: l.Pick("Lihat pengaturan domain", "View domain settings"), URL: m.Link(fmt.Sprintf("/dashboard/services/%d", d.ID))},
	}})
}
