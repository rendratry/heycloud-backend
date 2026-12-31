// Package invoicepdf draws an invoice as an A4 page.
package invoicepdf

import (
	"bytes"
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"codeberg.org/go-pdf/fpdf"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

// Plus Jakarta Sans, the typeface of the website. License: fonts/OFL.txt.
var (
	//go:embed fonts/PlusJakartaSans-Regular.ttf
	regular []byte
	//go:embed fonts/PlusJakartaSans-Bold.ttf
	bold []byte
)

// Seller is the business that issues the invoice. Empty fields are left out.
type Seller struct {
	Name, Address, NPWP, Email, Phone string
	Website                           string
}

type Buyer struct{ Name, Email string }

type Data struct {
	Seller   Seller
	Buyer    Buyer
	SiteName string
	Invoice  domain.Invoice
}

type color [3]int

// The colors of the website, see globals.css in the frontend.
var (
	ink     = color{15, 23, 42}
	muted   = color{71, 85, 105}
	line    = color{226, 232, 240}
	canvas  = color{248, 250, 252}
	brand   = color{0, 82, 255}
	okTone  = color{4, 120, 87}
	warn    = color{180, 83, 9}
	neutral = muted
)

// Millimetres on A4.
const (
	left    = 20.0
	right   = 190.0
	width   = right - left
	columnB = 112.0
	footer  = 272.0

	paymentHeight = 55.0 // with the longest reference
)

var wib = time.FixedZone("WIB", 7*3600)

var months = [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

func date(ms int64) string {
	t := time.UnixMilli(ms).In(wib)
	return fmt.Sprintf("%d %s %d", t.Day(), months[t.Month()-1], t.Year())
}

func dateTime(ms int64) string {
	return date(ms) + time.UnixMilli(ms).In(wib).Format(", 15.04 WIB")
}

// rupiah turns 150000 into "Rp 150.000".
func rupiah(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "." + digits[i:]
	}
	return "Rp\u00a0" + digits
}

// printable drops what the typeface has no glyph for, such as emoji.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case r == 0xad || r == 0x149:
			return -1
		case r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0x17f, r >= 0x2018 && r <= 0x201a, r >= 0x201c && r <= 0x201e, r == 0x2013, r == 0x2014:
			return r
		}
		return -1
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func status(inv domain.Invoice, now time.Time) (string, color) {
	switch inv.Status {
	case domain.InvoicePaid:
		return "LUNAS", okTone
	case domain.InvoiceExpired:
		return "KEDALUWARSA", neutral
	case domain.InvoiceCancelled:
		return "DIBATALKAN", neutral
	}
	// Unpaid invoices stay "unpaid" for a few hours after the due date.
	if inv.DueAt <= now.UnixMilli() && inv.RenewalOf == nil {
		return "LEWAT BATAS WAKTU", neutral
	}
	return "BELUM DIBAYAR", warn
}

func method(provider string) string {
	switch provider {
	case "ipaymu":
		return "iPaymu"
	case "manual":
		return "Dikonfirmasi manual oleh Hey Cloud"
	case "voucher":
		return "Voucher, tanpa pembayaran"
	case "mock":
		return "Simulasi, tidak ada uang yang berpindah"
	}
	return provider
}

type sheet struct{ *fpdf.Fpdf }

func (s sheet) font(style string, size float64, c color) {
	s.SetFont("jakarta", style, size)
	s.SetTextColor(c[0], c[1], c[2])
}

func (s sheet) at(x, y, w, h float64, text, align string) {
	s.SetXY(x, y)
	s.CellFormat(w, h, text, "", 0, align, false, 0, "")
}

// block writes wrapped text and returns the y below it. Words that are wider
// than the block, such as long addresses, are broken.
func (s sheet) block(x, y, w, h float64, text string) float64 {
	s.SetXY(x, y)
	s.MultiCell(w, h, text, "", "L", false)
	return s.GetY()
}

func (s sheet) rule(y float64) {
	s.SetDrawColor(line[0], line[1], line[2])
	s.SetLineWidth(0.3)
	s.Line(left, y, right, y)
}

// logo repeats the mark in src/components/logo.tsx of the frontend.
func (s sheet) logo(x, y, size float64) {
	u := size / 32
	s.SetFillColor(brand[0], brand[1], brand[2])
	s.RoundedRect(x, y, size, size, 7*u, "1234", "F")
	s.SetFillColor(255, 255, 255)
	s.Circle(x+10*u, y+18*u, 5*u, "F")
	s.Circle(x+16.3*u, y+15.6*u, 7*u, "F")
	s.Circle(x+22.5*u, y+18.7*u, 4.3*u, "F")
	s.Rect(x+10*u, y+17*u, 12.5*u, 6*u, "F")
}

// Render draws the invoice. now decides whether an unpaid one is overdue.
func Render(d Data, now time.Time) ([]byte, error) {
	inv := d.Invoice
	s := sheet{fpdf.New("P", "mm", "A4", "")}
	s.AddUTF8FontFromBytes("jakarta", "", regular)
	s.AddUTF8FontFromBytes("jakarta", "B", bold)
	s.SetTitle("Invoice "+inv.InvoiceNumber, true)
	s.SetAuthor("Hey Cloud", true)
	s.SetLang("id-ID")
	s.SetAutoPageBreak(false, 0)
	s.SetCellMargin(0)
	s.SetFooterFunc(func() {
		s.rule(footer)
		s.font("", 8, muted)
		s.at(left, footer+3, width, 4, "Dokumen ini dibuat otomatis oleh sistem Hey Cloud.", "L")
		s.at(left, footer+3, width, 4, printable(d.Seller.Website), "R")
	})
	s.AddPage()

	s.logo(left, 20, 11)
	s.font("B", 16, ink)
	s.at(left+14, 20, 60, 11, "Hey Cloud", "L")
	s.font("B", 20, ink)
	s.at(columnB, 19, right-columnB, 8, "Invoice", "R")
	s.font("", 10, muted)
	s.at(columnB, 27.5, right-columnB, 5, inv.InvoiceNumber, "R")
	s.rule(40)

	bottom := max(s.party(left, 48, "Diterbitkan oleh", sellerName(d.Seller), sellerLines(d.Seller)),
		s.party(columnB, 48, "Ditagihkan kepada", buyerName(d.Buyer), []string{printable(d.Buyer.Email)}))

	y := s.facts(bottom+8, inv, now)
	y = s.items(y+10, d)
	y = s.totals(y+4, inv)
	if inv.PaidAt != nil {
		// Only the longest possible names and addresses need a second page.
		if y += 10; y+paymentHeight > footer {
			s.AddPage()
			y = 20
		}
		s.payment(y, inv)
	}

	var out bytes.Buffer
	err := s.Output(&out)
	return out.Bytes(), err
}

func sellerName(s Seller) string {
	if name := printable(s.Name); name != "" {
		return name
	}
	return "Hey Cloud"
}

func sellerLines(s Seller) []string {
	out := []string{printable(s.Address)}
	if s.NPWP != "" {
		out = append(out, "NPWP "+printable(s.NPWP))
	}
	return append(out, printable(s.Email), printable(s.Phone))
}

func buyerName(b Buyer) string {
	if name := printable(b.Name); name != "" {
		return name
	}
	return "Pelanggan Hey Cloud"
}

func (s sheet) party(x, y float64, title, name string, lines []string) float64 {
	const w = 78
	s.font("", 8.5, muted)
	s.at(x, y, w, 4, title, "L")
	s.font("B", 10.5, ink)
	y = s.block(x, y+6, w, 5.2, name)
	s.font("", 9, muted)
	for _, l := range lines {
		if l != "" {
			y = s.block(x, y+0.6, w, 4.6, l)
		}
	}
	return y
}

func (s sheet) facts(y float64, inv domain.Invoice, now time.Time) float64 {
	label, tone := status(inv, now)
	facts := []struct {
		title, value string
		tone         color
	}{{"Tanggal invoice", date(inv.CreatedAt), ink}, {"Batas pembayaran", dateTime(inv.DueAt), ink}, {"Status", label, tone}}
	if inv.PaidAt != nil {
		facts[1].title, facts[1].value = "Tanggal lunas", dateTime(*inv.PaidAt)
	}
	s.SetFillColor(canvas[0], canvas[1], canvas[2])
	s.RoundedRect(left, y, width, 18, 2, "1234", "F")
	for i, f := range facts {
		x := left + 6 + float64(i)*56
		s.font("", 8.5, muted)
		s.at(x, y+4, 50, 4, f.title, "L")
		s.font("B", 9.5, f.tone)
		s.at(x, y+9, 50, 5, f.value, "L")
	}
	return y + 18
}

func (s sheet) items(y float64, d Data) float64 {
	inv := d.Invoice
	const nameWidth, periodX = 95.0, left + 100
	s.font("", 8.5, muted)
	s.at(left, y, nameWidth, 4, "Layanan", "L")
	s.at(periodX, y, 30, 4, "Masa layanan", "L")
	s.at(right-40, y, 40, 4, "Harga", "R")
	s.rule(y + 6.5)
	y += 10
	period := "1 bulan"
	if inv.BillingCycle == domain.CycleYearly {
		period = "1 tahun"
	}
	s.font("", 9.5, ink)
	s.at(periodX, y, 30, 5, period, "L")
	s.at(right-40, y, 40, 5, rupiah(inv.SubtotalIDR), "R")
	s.font("B", 9.5, ink)
	y = s.block(left, y, nameWidth, 5, printable(inv.Description))
	if site := printable(d.SiteName); site != "" {
		s.font("", 9, muted)
		y = s.block(left, y+0.6, nameWidth, 4.6, site)
	}
	if inv.PeriodStart != nil && inv.PeriodEnd != nil {
		s.font("", 9, muted)
		y = s.block(left, y+0.6, nameWidth, 4.6, date(*inv.PeriodStart)+" sampai "+date(*inv.PeriodEnd))
	}
	s.rule(y + 4)
	return y + 4
}

func (s sheet) totals(y float64, inv domain.Invoice) float64 {
	row := func(title, value string) {
		s.font("", 9.5, muted)
		s.at(columnB, y, 50, 6, title, "L")
		s.font("", 9.5, ink)
		s.at(right-40, y, 40, 6, value, "R")
		y += 6.5
	}
	if inv.DiscountIDR > 0 {
		row("Subtotal", rupiah(inv.SubtotalIDR))
		row("Diskon voucher", "-"+rupiah(inv.DiscountIDR))
		if inv.VoucherCode != nil {
			// Codes have up to 32 characters, too many for the same line.
			s.font("", 8.5, muted)
			y = s.block(columnB, y-1.5, right-columnB, 4, printable(*inv.VoucherCode)) + 2
		}
	}
	s.font("B", 12, ink)
	s.at(columnB, y+1, 38, 7, "Total", "L")
	s.at(right-40, y+1, 40, 7, rupiah(inv.AmountIDR), "R")
	return y + 8
}

func (s sheet) payment(y float64, inv domain.Invoice) {
	s.font("B", 10.5, ink)
	s.at(left, y, width, 5, "Pembayaran", "L")
	y += 8
	row := func(title, value string) {
		s.font("", 9, muted)
		s.at(left, y, 38, 4.8, title, "L")
		s.font("", 9, ink)
		y = s.block(left+38, y, width-38, 4.8, value) + 1
	}
	row("Metode", method(inv.PaymentProvider))
	row("Diterima", dateTime(*inv.PaidAt))
	row("Jumlah dibayar", rupiah(inv.AmountIDR))
	// The other references are a voucher code and the note of an admin.
	if inv.PaymentReference != nil && inv.PaymentProvider == "ipaymu" {
		row("ID transaksi", printable(*inv.PaymentReference))
	}
}
