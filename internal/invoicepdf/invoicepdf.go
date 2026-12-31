// Package invoicepdf draws an invoice as an A4 page.
package invoicepdf

import (
	"bytes"
	_ "embed"
	"strings"
	"time"

	"codeberg.org/go-pdf/fpdf"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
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

type Buyer = domain.Buyer

type Data struct {
	Seller   Seller
	Buyer    Buyer
	SiteName string
	Invoice  domain.Invoice
	Language format.Language
}

type color [3]int

// The colors of the website, see globals.css in the frontend.
var (
	ink     = color{26, 24, 20}
	muted   = color{87, 83, 74}
	line    = color{230, 228, 220}
	canvas  = color{250, 250, 246}
	brand   = color{255, 207, 0}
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

func status(l format.Language, inv domain.Invoice, now time.Time) (string, color) {
	switch inv.Status {
	case domain.InvoicePaid:
		return l.Pick("LUNAS", "PAID"), okTone
	case domain.InvoiceExpired:
		return l.Pick("KEDALUWARSA", "EXPIRED"), neutral
	case domain.InvoiceCancelled:
		return l.Pick("DIBATALKAN", "CANCELLED"), neutral
	}
	// Unpaid invoices stay "unpaid" for a few hours after the due date.
	if inv.DueAt <= now.UnixMilli() && inv.RenewalOf == nil {
		return l.Pick("LEWAT BATAS WAKTU", "PAST DUE"), neutral
	}
	return l.Pick("BELUM DIBAYAR", "UNPAID"), warn
}

func method(l format.Language, provider string) string {
	switch provider {
	case "ipaymu":
		return "iPaymu"
	case "manual":
		return l.Pick("Dikonfirmasi manual oleh Hey Cloud", "Confirmed manually by Hey Cloud")
	case "voucher":
		return l.Pick("Voucher, tanpa pembayaran", "Voucher, no payment")
	case "mock":
		return l.Pick("Simulasi, tidak ada uang yang berpindah", "Simulation, no money was moved")
	}
	return provider
}

type sheet struct {
	*fpdf.Fpdf
	l format.Language
}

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
	s.SetFillColor(ink[0], ink[1], ink[2])
	s.Circle(x+10*u, y+18*u, 5*u, "F")
	s.Circle(x+16.3*u, y+15.6*u, 7*u, "F")
	s.Circle(x+22.5*u, y+18.7*u, 4.3*u, "F")
	s.Rect(x+10*u, y+17*u, 12.5*u, 6*u, "F")
}

// Render draws the invoice. now decides whether an unpaid one is overdue.
func Render(d Data, now time.Time) ([]byte, error) {
	inv := d.Invoice
	l := d.Language
	s := sheet{fpdf.New("P", "mm", "A4", ""), l}
	s.AddUTF8FontFromBytes("jakarta", "", regular)
	s.AddUTF8FontFromBytes("jakarta", "B", bold)
	s.SetTitle("Invoice "+inv.InvoiceNumber, true)
	s.SetAuthor("Hey Cloud", true)
	s.SetLang(l.Pick("id-ID", "en-GB"))
	s.SetAutoPageBreak(false, 0)
	s.SetCellMargin(0)
	s.SetFooterFunc(func() {
		s.rule(footer)
		s.font("", 8, muted)
		s.at(left, footer+3, width, 4, l.Pick("Dokumen ini dibuat otomatis oleh sistem Hey Cloud.", "This document was created automatically by Hey Cloud."), "L")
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

	bottom := max(s.party(left, 48, l.Pick("Diterbitkan oleh", "Issued by"), sellerName(d.Seller), sellerLines(d.Seller)),
		s.party(columnB, 48, l.Pick("Ditagihkan kepada", "Billed to"), buyerName(l, d.Buyer), buyerLines(d.Buyer)))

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

func buyerName(l format.Language, b Buyer) string {
	for _, name := range []string{b.Company, b.Name} {
		if name = printable(name); name != "" {
			return name
		}
	}
	return l.Pick("Pelanggan Hey Cloud", "Hey Cloud customer")
}

func buyerLines(b Buyer) []string {
	out := []string{}
	if printable(b.Company) != "" {
		out = append(out, printable(b.Name))
	}
	out = append(out, printable(b.Address))
	if b.TaxID != "" {
		out = append(out, "NPWP/NIK "+b.TaxID)
	}
	return append(out, printable(b.Email))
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
	l := s.l
	label, tone := status(l, inv, now)
	facts := []struct {
		title, value string
		tone         color
	}{{l.Pick("Tanggal invoice", "Invoice date"), l.Date(inv.CreatedAt), ink}, {l.Pick("Batas pembayaran", "Pay before"), l.DateTime(inv.DueAt), ink}, {"Status", label, tone}}
	if inv.PaidAt != nil {
		facts[1].title, facts[1].value = l.Pick("Tanggal lunas", "Paid on"), l.DateTime(*inv.PaidAt)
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
	l := s.l
	inv := d.Invoice
	const nameWidth, periodX = 95.0, left + 100
	s.font("", 8.5, muted)
	s.at(left, y, nameWidth, 4, l.Pick("Layanan", "Service"), "L")
	s.at(periodX, y, 30, 4, l.Pick("Masa layanan", "Term"), "L")
	s.at(right-40, y, 40, 4, l.Pick("Harga", "Price"), "R")
	s.rule(y + 6.5)
	y += 10
	period := l.Pick("1 bulan", "1 month")
	if inv.BillingCycle == domain.CycleYearly {
		period = l.Pick("1 tahun", "1 year")
	}
	if inv.UpgradeOf != nil {
		period = "Sisa masa aktif"
	}
	s.font("", 9.5, ink)
	s.at(periodX, y, 30, 5, period, "L")
	s.at(right-40, y, 40, 5, l.Rupiah(inv.SubtotalIDR), "R")
	s.font("B", 9.5, ink)
	y = s.block(left, y, nameWidth, 5, printable(l.Pick(inv.Description, inv.DescriptionEN)))
	if site := printable(d.SiteName); site != "" {
		s.font("", 9, muted)
		y = s.block(left, y+0.6, nameWidth, 4.6, site)
	}
	if inv.PeriodStart != nil && inv.PeriodEnd != nil {
		s.font("", 9, muted)
		y = s.block(left, y+0.6, nameWidth, 4.6, l.Date(*inv.PeriodStart)+l.Pick(" sampai ", " to ")+l.Date(*inv.PeriodEnd))
	}
	s.rule(y + 4)
	return y + 4
}

func (s sheet) totals(y float64, inv domain.Invoice) float64 {
	l := s.l
	row := func(title, value string) {
		s.font("", 9.5, muted)
		s.at(columnB, y, 50, 6, title, "L")
		s.font("", 9.5, ink)
		s.at(right-40, y, 40, 6, value, "R")
		y += 6.5
	}
	if inv.DiscountIDR > 0 {
		row("Subtotal", l.Rupiah(inv.SubtotalIDR))
		title := l.Pick("Diskon voucher", "Voucher discount")
		if inv.RenewalOf != nil {
			title = l.Pick("Kelebihan bayar", "Paid in advance")
		}
		row(title, "-"+l.Rupiah(inv.DiscountIDR))
		if inv.VoucherCode != nil {
			// Codes have up to 32 characters, too many for the same line.
			s.font("", 8.5, muted)
			y = s.block(columnB, y-1.5, right-columnB, 4, printable(*inv.VoucherCode)) + 2
		}
	}
	s.font("B", 12, ink)
	s.at(columnB, y+1, 38, 7, "Total", "L")
	s.at(right-40, y+1, 40, 7, l.Rupiah(inv.AmountIDR), "R")
	return y + 8
}

func (s sheet) payment(y float64, inv domain.Invoice) {
	l := s.l
	s.font("B", 10.5, ink)
	s.at(left, y, width, 5, l.Pick("Pembayaran", "Payment"), "L")
	y += 8
	row := func(title, value string) {
		s.font("", 9, muted)
		s.at(left, y, 38, 4.8, title, "L")
		s.font("", 9, ink)
		y = s.block(left+38, y, width-38, 4.8, value) + 1
	}
	row(l.Pick("Metode", "Method"), method(l, inv.PaymentProvider))
	row(l.Pick("Diterima", "Received"), l.DateTime(*inv.PaidAt))
	row(l.Pick("Jumlah dibayar", "Amount paid"), l.Rupiah(inv.AmountIDR))
	// The other references are a voucher code and the note of an admin.
	if inv.PaymentReference != nil && inv.PaymentProvider == "ipaymu" {
		row(l.Pick("ID transaksi", "Transaction ID"), printable(*inv.PaymentReference))
	}
}
