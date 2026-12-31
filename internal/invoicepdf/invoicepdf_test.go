package invoicepdf

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
	"github.com/rendratry/heycloud-backend/internal/format"
)

func ptr[T any](v T) *T { return &v }

var created = time.Date(2026, 12, 31, 18, 30, 0, 0, time.UTC).UnixMilli() // 1 January in Jakarta

func sample() Data {
	return Data{
		Seller: Seller{Website: "heycloud.id"}, Buyer: Buyer{Name: "Budi Santoso", Email: "budi@example.com"}, SiteName: "Toko Budi",
		Invoice: domain.Invoice{InvoiceNumber: "HC-2027-0001", Description: "Backend Kecil + Database Kecil", BillingCycle: domain.CycleMonthly,
			SubtotalIDR: 128_000, DiscountIDR: 12_800, AmountIDR: 115_200, VoucherCode: ptr("HEMAT10"), Status: domain.InvoicePaid,
			PaymentProvider: "ipaymu", PaymentReference: ptr("4719"), CreatedAt: created, DueAt: created + 86_400_000, PaidAt: ptr(created + 60_000)},
	}
}

// Set INVOICE_PDF_DIR to look at the results.
func TestRender(t *testing.T) {
	full := sample()
	full.Seller = Seller{Name: strings.Repeat("Perusahaan Contoh ", 8), Address: strings.Repeat("Jalan Contoh Nomor 1, ", 14),
		NPWP: "00.000.000.0-000.000", Email: strings.Repeat("a", 60) + "@example.com", Phone: "0800 0000 0000", Website: "heycloud.id"}
	full.Buyer = Buyer{Name: strings.Repeat("W", 120), Email: strings.Repeat("w", 178) + "@example.com",
		Company: strings.Repeat("W", 120), Address: strings.Repeat("Jalan ", 50), TaxID: "1234567890123456"}
	full.SiteName = strings.Repeat("Toko ", 24)
	full.Invoice.Description = strings.Repeat("Paket ", 42)
	full.Invoice.VoucherCode = ptr(strings.Repeat("W", 32))
	full.Invoice.PaymentReference = ptr(strings.Repeat("9", 180))

	free := sample()
	free.Invoice.DiscountIDR, free.Invoice.AmountIDR, free.Invoice.PaymentProvider = 128_000, 0, "voucher"
	english := sample()
	english.Language, english.Invoice.DescriptionEN = format.English, "Small Backend + Small Database"
	unpaid := sample()
	unpaid.Buyer.Name = "店 🌸"
	unpaid.Invoice.Status, unpaid.Invoice.PaidAt, unpaid.Invoice.DiscountIDR, unpaid.Invoice.AmountIDR = domain.InvoiceUnpaid, nil, 0, 128_000

	for name, d := range map[string]Data{"paid": sample(), "longest": full, "free": free, "unpaid": unpaid, "english": english} {
		got, err := Render(d, time.UnixMilli(created))
		if err != nil || !bytes.HasPrefix(got, []byte("%PDF-")) {
			t.Fatalf("%s: %v", name, err)
		}
		if dir := os.Getenv("INVOICE_PDF_DIR"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, name+".pdf"), got, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestText(t *testing.T) {
	for _, c := range [][2]string{
		{format.Rupiah(0), "Rp\u00a00"}, {format.Rupiah(999), "Rp\u00a0999"}, {format.Rupiah(1_234_567), "Rp\u00a01.234.567"},
		{format.DateTime(created), "1 Januari 2027, 01.30 WIB"},
		{format.English.Rupiah(1_234_567), "Rp\u00a01,234,567"}, {format.English.DateTime(created), "1 January 2027, 01:30 WIB"}, {format.English.Date(created), "1 January 2027"},
		{format.Language("").Date(created), "1 Januari 2027"}, {format.English.Pick("Halo", ""), "Halo"},
		{printable("Toko 🌸 Ayu\nJosé"), "Toko Ayu José"},
	} {
		if c[0] != c[1] {
			t.Errorf("got %q, want %q", c[0], c[1])
		}
	}
	inv := sample().Invoice
	inv.Status = domain.InvoiceUnpaid
	for now, want := range map[int64]string{inv.DueAt - 1: "BELUM DIBAYAR", inv.DueAt: "LEWAT BATAS WAKTU"} {
		if got, _ := status(format.Indonesian, inv, time.UnixMilli(now)); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if got, _ := status(format.English, inv, time.UnixMilli(inv.DueAt)); got != "PAST DUE" {
		t.Errorf("got %s", got)
	}
}
