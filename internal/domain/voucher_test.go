package domain

import (
	"errors"
	"testing"
)

func TestVoucherDiscount(t *testing.T) {
	ptr := func(n int64) *int64 { return &n }
	yearly := CycleYearly
	lines := []OrderLine{{Product: ProductBackend, Name: "Backend", PriceIDR: 79_000}, {Product: ProductDatabase, Name: "Database", PriceIDR: 49_000}}
	for name, c := range map[string]struct {
		v    Voucher
		want int64
		code string
	}{
		"percent":              {v: Voucher{DiscountType: DiscountPercent, DiscountValue: 10}, want: 12_800},
		"percent, capped":      {v: Voucher{DiscountType: DiscountPercent, DiscountValue: 50, MaxDiscountIDR: ptr(20_000)}, want: 20_000},
		"percent, one product": {v: Voucher{DiscountType: DiscountPercent, DiscountValue: 100, Products: StringList{ProductDatabase}}, want: 49_000},
		"fixed":                {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 25_000}, want: 25_000},
		"fixed, one product":   {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 60_000, Products: StringList{ProductDatabase}}, want: 49_000},
		"fixed, above total":   {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 500_000}, want: 128_000},
		"leaves a payable sum": {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 127_500}, want: 118_000},
		"minimum met":          {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, MinOrderIDR: 128_000}, want: 1_000},
		"below minimum":        {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, MinOrderIDR: 128_001}, code: "voucher_min_order"},
		"other product":        {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, Products: StringList{ProductBundle}}, code: "voucher_not_applicable"},
		"other cycle":          {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, BillingCycle: &yearly}, code: "voucher_not_applicable"},
		"last moment":          {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, StartsAt: ptr(100), EndsAt: ptr(100)}, want: 1_000},
		"not started":          {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, StartsAt: ptr(101)}, code: "voucher_invalid"},
		"expired":              {v: Voucher{DiscountType: DiscountFixed, DiscountValue: 1_000, EndsAt: ptr(99)}, code: "voucher_expired"},
	} {
		c.v.IsActive = true
		got, err := c.v.Discount(lines, CycleMonthly, 100)
		var known *Error
		if errors.As(err, &known) != (c.code != "") || known != nil && known.Code != c.code || got != c.want {
			t.Errorf("%s: got %d, %v", name, got, err)
		}
	}
	if _, err := (Voucher{DiscountType: DiscountFixed, DiscountValue: 1}).Discount(lines, CycleMonthly, 100); err == nil {
		t.Error("an inactive voucher must not work")
	}
}
