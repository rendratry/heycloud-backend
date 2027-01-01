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

func TestNewUserVoucher(t *testing.T) {
	days := 14
	v := Voucher{DiscountType: DiscountPercent, DiscountValue: 100, IsActive: true, NewUserDays: &days, SmallestOnly: true,
		Products: StringList{ProductLandingPage, ProductBackend, ProductDatabase}}
	backend := OrderLine{Product: ProductBackend, PriceIDR: 79_000, Smallest: true}
	database := OrderLine{Product: ProductDatabase, PriceIDR: 49_000, Smallest: true}
	large := OrderLine{Product: ProductBackend, PriceIDR: 149_000}
	for name, c := range map[string]struct {
		lines []OrderLine
		want  int64
		code  string
	}{
		"one package":           {lines: []OrderLine{backend}, want: 79_000},
		"only one of two":       {lines: []OrderLine{database, backend}, want: 79_000},
		"the small one of two":  {lines: []OrderLine{large, database}, want: 49_000},
		"larger size":           {lines: []OrderLine{large}, code: "voucher_smallest_only"},
		"bundle":                {lines: []OrderLine{{Product: ProductBundle, PriceIDR: 149_000, Smallest: true}}, code: "voucher_not_applicable"},
		"add-ons are not free":  {lines: []OrderLine{database, {Product: "database_backup", AddonID: 1, PriceIDR: 15_000}}, want: 49_000},
		"a payable sum is left": {lines: []OrderLine{database, {Product: "database_backup", AddonID: 1, PriceIDR: 5_000}}, want: 44_000},
	} {
		got, err := v.Discount(c.lines, CycleMonthly, 100)
		var known *Error
		if errors.As(err, &known) != (c.code != "") || known != nil && known.Code != c.code || got != c.want {
			t.Errorf("%s: got %d, %v", name, got, err)
		}
	}
	end := 14 * day.Milliseconds()
	if v.ClaimUntil(0) != end || v.CheckNewUser(0, end) != nil || v.CheckNewUser(0, end+1) == nil {
		t.Error("the voucher must work for exactly 14 days")
	}
	if early := int64(5); (Voucher{NewUserDays: &days, EndsAt: &early}).ClaimUntil(0) != early {
		t.Error("the end of the voucher comes first")
	}
}
